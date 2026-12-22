package history

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func TestIndependentDirectoryUndoPublishSuccessor(t *testing.T) {
	root := t.TempDir()
	old := filepath.Join(root, "incoming")
	cur := filepath.Join(root, "ABC-123")
	base := afero.NewOsFs()
	require.NoError(t, base.Mkdir(cur, 0755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(cur, "poster.jpg"), []byte("owned poster"), 0644))
	info, e := base.Stat(cur)
	require.NoError(t, e)
	dev, ino, ok := fsutil.BoundObjectIdentity(base, cur, info)
	require.True(t, ok)
	saved := old + ".saved"
	swapped := false
	fs := &hookLstaterFS{hookFS: hookFS{
		Fs: base,
		onRename: func(a, b string) error {
			if err := base.Rename(a, b); err != nil {
				return err
			}
			if b == old && !swapped {
				swapped = true
				if err := base.Rename(b, saved); err != nil {
					return err
				}
				if err := base.MkdirAll(b, 0755); err != nil {
					return err
				}
				return afero.WriteFile(base, filepath.Join(b, "poster.jpg"), []byte("foreign poster"), 0644)
			}
			return nil
		},
	}}
	db, e := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(root, "db.sqlite"), LogLevel: "error"})
	require.NoError(t, e)
	defer db.Close()
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := database.NewBatchFileOperationRepository(db)
	move := &models.DirectoryMove{Original: old, Locations: []string{cur}, Device: dev, Inode: ino}
	op := &models.BatchFileOperation{BatchJobID: "directory-successor", MovieID: "ABC-123", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, OriginalPath: filepath.Join(old, "abc-123.mp4"), OriginalDirPath: old, InPlaceRenamed: true, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryResident: true, DirectoryMove: move, Delete: []string{filepath.Join(cur, "poster.jpg")}})}
	require.NoError(t, repo.Create(context.Background(), op))
	result, e := NewReverter(fs, repo).RevertBatch(context.Background(), op.BatchJobID)
	require.NoError(t, e)
	require.True(t, swapped, "injected post-publish successor must run")
	t.Logf("Undo %+v", result)
	body, e := afero.ReadFile(base, filepath.Join(old, "poster.jpg"))
	require.NoError(t, e, "Undo must not delete foreign successor poster")
	require.Equal(t, "foreign poster", string(body))
	require.Zero(t, result.Succeeded)
}

func TestIndependentResidentInterruptedDirectoryUndo(t *testing.T) {
	for _, after := range []bool{false, true} {
		t.Run(fmt.Sprint(after), func(t *testing.T) {
			root := t.TempDir()
			old := filepath.Join(root, "incoming")
			cur := filepath.Join(root, "ABC-123")
			base := afero.NewOsFs()
			require.NoError(t, base.Mkdir(cur, 0755))
			require.NoError(t, afero.WriteFile(base, filepath.Join(cur, "poster.jpg"), []byte("owned poster"), 0644))
			require.NoError(t, afero.WriteFile(base, filepath.Join(cur, "ABC-123.mp4"), []byte("resident"), 0644))
			primary, e := statResidentTestIdentity(t, base, filepath.Join(cur, "ABC-123.mp4"))
			require.NoError(t, e)
			info, e := statResidentTestIdentity(t, base, cur)
			require.NoError(t, e)
			dev, ino, ok := fsutil.BoundObjectIdentity(base, cur, info)
			require.True(t, ok)
			tripped := false
			fs := &hookLstaterFS{hookFS: hookFS{
				Fs: base,
				onRename: func(a, b string) error {
					err := base.Rename(a, b)
					if err == nil && !tripped && ((!after && a == cur) || (after && b == old)) {
						tripped = true
						panic("synthetic interrupted Undo directory rename")
					}
					return err
				},
			}}
			dsn := filepath.Join(root, "db.sqlite")
			open := func() *database.DB {
				db, e := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
				require.NoError(t, e)
				require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
				return db
			}
			db := open()
			repo := database.NewBatchFileOperationRepository(db)
			move := &models.DirectoryMove{Original: old, Locations: []string{cur}, Device: dev, Inode: ino}
			op := &models.BatchFileOperation{BatchJobID: "undo-crash", MovieID: "ABC-123", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, OriginalPath: filepath.Join(old, "abc-123-source.mp4"), OriginalDirPath: old, InPlaceRenamed: true, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryResident: true, DirectoryMove: move, Delete: []string{filepath.Join(cur, "poster.jpg")}})}
			require.NoError(t, repo.Create(context.Background(), op))
			func() {
				defer func() {
					if p := recover(); p != nil {
						t.Logf("crash %v", p)
					}
				}()
				_, e = NewReverter(fs, repo).RevertBatch(context.Background(), op.BatchJobID)
			}()
			require.True(t, tripped)
			require.NoError(t, db.Close())
			db = open()
			defer db.Close()
			repo = database.NewBatchFileOperationRepository(db)
			result, e := NewReverter(base, repo).RevertBatch(context.Background(), op.BatchJobID)
			require.NoError(t, e)
			require.Equal(t, 1, result.Succeeded)
			require.Zero(t, result.Failed)
			now, e := statResidentTestIdentity(t, base, old)
			require.NoError(t, e)
			require.True(t, sameResidentTestIdentity(info, now))
			now, e = statResidentTestIdentity(t, base, filepath.Join(old, "ABC-123.mp4"))
			require.NoError(t, e)
			require.True(t, sameResidentTestIdentity(primary, now))
			_, e = statResidentTestIdentity(t, base, filepath.Join(old, "abc-123-source.mp4"))
			require.True(t, os.IsNotExist(e))
			_, e = statResidentTestIdentity(t, base, filepath.Join(old, "poster.jpg"))
			require.True(t, os.IsNotExist(e))
		})
	}
}

func requireSuccessfulCleanupFiles(t *testing.T, fs afero.Fs, entry models.ReplacementEntry) {
	t.Helper()
	require.Equal(t, "old synthetic metadata 0", string(mustRead2(t, fs, entry.Backup)))
	require.Equal(t, "new synthetic metadata", string(mustRead2(t, fs, entry.Destination)))
}

func TestSuccessfulCleanupSafetyRepositoryUnavailable(t *testing.T) {
	for name, sweeper := range map[string]*ReplacementSweeper{
		"nil sweeper":    nil,
		"nil repository": NewReplacementSweeper(afero.NewMemMapFs(), nil),
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorContains(t, sweeper.CleanupSuccessfulOperation(t.Context(), 1), "repository unavailable")
		})
	}
}

func TestSuccessfulCleanupSafetyReadFailureRetainsPendingIntent(t *testing.T) {
	for _, readAt := range []int{1, 2} {
		for _, fault := range []string{"error", "missing", "malformed"} {
			name := fault + "/initial"
			if readAt == 2 {
				name = fault + "/final"
			}
			t.Run(name, func(t *testing.T) {
				fs, base, row, ledger := successCleanupFixture(t, 1)
				ledger.Replacements[0].SetRestorePending(models.RestorePendingKindPrune)
				row.GeneratedFiles = models.MarshalLedgerJSON(ledger)
				require.NoError(t, base.Update(t.Context(), row))
				readErr := errors.New("cleanup journal read failed")
				reads := 0
				repo := &hookJournalRepo{
					BatchFileOperationRepositoryInterface: base,
					onFindByID: func(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
						reads++
						if reads == readAt {
							switch fault {
							case "error":
								return nil, readErr
							case "missing":
								return nil, nil
							case "malformed":
								return &models.BatchFileOperation{ID: id, GeneratedFiles: `{"replacements":broken`}, nil
							}
						}
						return base.FindByID(ctx, id)
					},
				}
				err := NewReplacementSweeper(fs, repo).CleanupSuccessfulOperation(t.Context(), row.ID)
				require.Error(t, err)
				if fault == "error" {
					require.ErrorIs(t, err, readErr)
				} else if fault == "missing" && readAt == 1 {
					require.ErrorContains(t, err, "missing")
				} else if fault == "missing" {
					require.ErrorContains(t, err, "disappeared during cleanup")
				} else {
					var syntaxErr *json.SyntaxError
					require.ErrorAs(t, err, &syntaxErr)
				}
				require.Equal(t, readAt, reads)
				current, err := base.FindByID(t.Context(), row.ID)
				require.NoError(t, err)
				require.Equal(t, *row, *current, "read failures must not discard the audit row or durable intent")
				requireSuccessfulCleanupFiles(t, fs, ledger.Replacements[0])
			})
		}
	}
}

func TestSuccessfulCleanupSafetyAdmissionRechecksCurrentJournal(t *testing.T) {
	for _, change := range []string{"malformed", "undo-enabled", "undo-started", "reverted", "ownership-sequence", "backup", "destination"} {
		t.Run(change, func(t *testing.T) {
			fs, base, row, ledger := successCleanupFixture(t, 1)
			original := ledger.Replacements[0]
			var beforeTx func()
			repo := &hookJournalRepo{
				BatchFileOperationRepositoryInterface: base,
				onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
					if beforeTx != nil {
						before := beforeTx
						beforeTx = nil
						before()
					}
					return base.UpdateJournalInTx(ctx, id, fn)
				},
			}
			admitted := false
			wantError := "not eligible for successful backup cleanup"
			beforeTx = func() {
				admitted = true
				switch change {
				case "undo-enabled":
					enabled := true
					ledger.UndoRetention = &enabled
				case "undo-started":
					ledger.UndoStarted = true
				case "reverted":
					row.RevertStatus = models.RevertStatusReverted
				case "ownership-sequence":
					ledger.Replacements[0].DestSeq++
					wantError = "replacement changed before cleanup"
				case "backup":
					ledger.Replacements[0].Backup += ".quarantine"
					wantError = "no longer owns backup"
				case "destination":
					ledger.Replacements[0].Destination += ".other"
					wantError = "no longer owns backup"
				}
				row.GeneratedFiles = models.MarshalLedgerJSON(ledger)
				if change == "malformed" {
					row.GeneratedFiles = `{"replacements":broken`
				}
				require.NoError(t, base.Update(t.Context(), row))
			}
			err := NewReplacementSweeper(fs, repo).CleanupSuccessfulOperation(t.Context(), row.ID)
			require.True(t, admitted, "test must reach the transaction after the initial eligible snapshot")
			require.Error(t, err)
			if change != "malformed" {
				require.ErrorContains(t, err, wantError)
			} else {
				var syntaxErr *json.SyntaxError
				require.ErrorAs(t, err, &syntaxErr)
			}
			current, err := base.FindByID(t.Context(), row.ID)
			require.NoError(t, err)
			require.Equal(t, *row, *current, "cleanup must not overwrite the competing journal/status")
			requireSuccessfulCleanupFiles(t, fs, original)
		})
	}
}

func TestSuccessfulCleanupSafetyPendingAdmissionRequiresExactMaintenanceIntent(t *testing.T) {
	for _, kind := range []string{models.RestorePendingKindClean, models.RestorePendingKindRearmRefused, models.RestorePendingKindPrune} {
		t.Run(kind, func(t *testing.T) {
			fs, repo, row, ledger := successCleanupFixture(t, 1)
			ledger.Replacements[0].SetRestorePending(kind)
			row.GeneratedFiles = models.MarshalLedgerJSON(ledger)
			require.NoError(t, repo.Update(t.Context(), row))
			err := NewReplacementSweeper(fs, repo).markSuccessfulCleanupPending(t.Context(), row.ID, ledger.Replacements[0])
			if kind == models.RestorePendingKindPrune {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "conflicting cleanup intent")
			}
			current, err := repo.FindByID(t.Context(), row.ID)
			require.NoError(t, err)
			require.Equal(t, *row, *current, "admission must preserve the exact durable intent")
			requireSuccessfulCleanupFiles(t, fs, ledger.Replacements[0])
		})
	}
}

func TestSuccessfulCleanupSafetyScanCancellationKeepsEarlierFailure(t *testing.T) {
	fs, base, first, firstLedger := successCleanupFixture(t, 1)
	_, _, second, secondLedger := successCleanupFixture(t, 1)
	require.NoError(t, base.Create(t.Context(), second))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	readErr := errors.New("first cleanup journal unavailable")
	reads := 0
	repo := &hookJournalRepo{
		BatchFileOperationRepositoryInterface: base,
		onFindByID: func(_ context.Context, id uint) (*models.BatchFileOperation, error) {
			reads++
			require.Equal(t, first.ID, id, "cancellation must stop before starting the next operation")
			cancel()
			return nil, readErr
		},
	}
	err := NewReplacementSweeper(fs, repo).cleanupSuccessfulOperations(ctx)
	require.ErrorIs(t, err, readErr)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, reads)
	for _, row := range []*models.BatchFileOperation{first, second} {
		current, err := base.FindByID(t.Context(), row.ID)
		require.NoError(t, err)
		require.Equal(t, *row, *current)
	}
	requireSuccessfulCleanupFiles(t, fs, firstLedger.Replacements[0])
	requireSuccessfulCleanupFiles(t, fs, secondLedger.Replacements[0])
}

func successCleanupFixture(t *testing.T, count int) (afero.Fs, *p3OpRepo, *models.BatchFileOperation, models.GeneratedFilesJSON) {
	t.Helper()
	fs := afero.NewOsFs()
	repo := newP3OpRepo()
	dir := t.TempDir()
	disabled := false
	ledger := models.GeneratedFilesJSON{UndoRetention: &disabled, ApplyTerminal: &models.ApplyTerminal{Outcome: "success", Fingerprint: "synthetic-committed"}}
	for i := 0; i < count; i++ {
		dest := filepath.Join(dir, fmt.Sprintf("TEST-%d.nfo", i))
		backup := dest + ".dlbak." + p3HexA
		body := []byte(fmt.Sprintf("old synthetic metadata %d", i))
		require.NoError(t, afero.WriteFile(fs, dest, []byte("new synthetic metadata"), 0644))
		require.NoError(t, afero.WriteFile(fs, backup, body, 0644))
		info, err := fs.Stat(backup)
		require.NoError(t, err)
		ledger.Replacements = append(ledger.Replacements, models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: int64(i + 1), Installed: true, BackupSize: info.Size(), BackupModUnix: info.ModTime().Unix(), BackupSHA256: fmt.Sprintf("%x", sha256.Sum256(body))})
	}
	row := &models.BatchFileOperation{BatchJobID: "synthetic-cleanup", MovieID: "TEST-001", OperationType: models.OperationTypeUpdate, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(ledger)}
	require.NoError(t, repo.Create(context.Background(), row))
	return fs, repo, row, ledger
}

func TestSuccessfulBackupCleanupMixedPendingBusyRestart(t *testing.T) {
	ctx := context.Background()
	fs, repo, row, ledger := successCleanupFixture(t, 2)
	first, second := ledger.Replacements[0], ledger.Replacements[1]
	ledger.Replacements[0].SetRestorePending(models.RestorePendingKindPrune)
	row.GeneratedFiles = models.MarshalLedgerJSON(ledger)
	require.NoError(t, repo.Update(ctx, row))
	release, err := fsutil.AcquireReplacementBusy(fs, second.Destination)
	require.NoError(t, err)
	t.Cleanup(release)
	_, err = NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.NoError(t, err)
	_, err = fs.Stat(first.Backup)
	require.True(t, os.IsNotExist(err))
	_, err = fs.Stat(second.Backup)
	require.NoError(t, err)
	current, err := repo.FindByID(ctx, row.ID)
	require.NoError(t, err)
	remaining, err := models.ParseGeneratedFiles(current.GeneratedFiles)
	require.NoError(t, err)
	require.False(t, remaining.UndoStarted, "maintenance retry must not poison later cleanup as user Undo")
	require.Len(t, remaining.Replacements, 1)
	require.Equal(t, second.Backup, remaining.Replacements[0].Backup)
	require.False(t, remaining.Replacements[0].RestorePending)
	release()
	_, err = NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.NoError(t, err)
	_, err = fs.Stat(second.Backup)
	require.True(t, os.IsNotExist(err))
	current, err = repo.FindByID(ctx, row.ID)
	require.NoError(t, err)
	remaining, err = models.ParseGeneratedFiles(current.GeneratedFiles)
	require.NoError(t, err)
	require.Empty(t, remaining.Replacements)
	require.False(t, remaining.UndoStarted)
	for _, entry := range ledger.Replacements {
		require.Equal(t, "new synthetic metadata", string(mustRead2(t, fs, entry.Destination)))
	}
}

func TestSuccessfulBackupCleanupRetainsIneligibleRecovery(t *testing.T) {
	for _, kind := range []string{"legacy", "enabled", "failed-terminal", "failed-status", "incomplete", "publication-pending", "undo-started", "malformed"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			fs, repo, row, ledger := successCleanupFixture(t, 1)
			entry := ledger.Replacements[0]
			switch kind {
			case "legacy":
				ledger.UndoRetention = nil
			case "enabled":
				enabled := true
				ledger.UndoRetention = &enabled
			case "failed-terminal":
				ledger.ApplyTerminal.Outcome = "failure"
			case "failed-status":
				row.RevertStatus = models.RevertStatusFailed
			case "incomplete":
				ledger.ApplyTerminal = nil
			case "publication-pending":
				ledger.PublicationPending = true
			case "undo-started":
				ledger.UndoStarted = true
			}
			row.GeneratedFiles = models.MarshalLedgerJSON(ledger)
			if kind == "malformed" {
				row.GeneratedFiles = `{"undo_retention":false,"replacements":broken`
			}
			require.NoError(t, repo.Update(ctx, row))
			err := NewReplacementSweeper(fs, repo).CleanupSuccessfulOperation(ctx, row.ID)
			if kind == "malformed" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			current, err := repo.FindByID(ctx, row.ID)
			require.NoError(t, err)
			require.Equal(t, row.GeneratedFiles, current.GeneratedFiles)
			require.Equal(t, "old synthetic metadata 0", string(mustRead2(t, fs, entry.Backup)))
			require.Equal(t, "new synthetic metadata", string(mustRead2(t, fs, entry.Destination)))
		})
	}
}

func TestSuccessfulBackupCleanupMissingProofRetainedAcrossRestart(t *testing.T) {
	for _, pending := range []bool{false, true} {
		for _, fault := range []string{"missing-digest", "short-digest", "nonhex-digest", "missing-stamp", "negative-size"} {
			t.Run(fmt.Sprintf("pending=%t/%s", pending, fault), func(t *testing.T) {
				ctx := context.Background()
				fs, repo, row, ledger := successCleanupFixture(t, 1)
				entry := &ledger.Replacements[0]
				switch fault {
				case "missing-digest":
					entry.BackupSHA256 = ""
				case "short-digest":
					entry.BackupSHA256 = "0123456789abcdef"
				case "nonhex-digest":
					entry.BackupSHA256 = "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"
				case "missing-stamp":
					entry.BackupModUnix = 0
				case "negative-size":
					entry.BackupSize = -1
				}
				if pending {
					entry.SetRestorePending(models.RestorePendingKindPrune)
				}
				row.GeneratedFiles = models.MarshalLedgerJSON(ledger)
				require.NoError(t, repo.Update(ctx, row))
				require.False(t, successfulCleanupProof(*entry))
				err := NewReplacementSweeper(fs, repo).CleanupSuccessfulOperation(ctx, row.ID)
				require.ErrorContains(t, err, "ownership proof unavailable")
				_, err = NewReplacementSweeper(fs, repo).Sweep(ctx)
				require.NoError(t, err)
				current, err := repo.FindByID(ctx, row.ID)
				require.NoError(t, err)
				require.Equal(t, row.GeneratedFiles, current.GeneratedFiles)
				require.Equal(t, "old synthetic metadata 0", string(mustRead2(t, fs, entry.Backup)))
				require.Equal(t, "new synthetic metadata", string(mustRead2(t, fs, entry.Destination)))
				if !pending {
					err = NewReplacementSweeper(fs, repo).markSuccessfulCleanupPending(ctx, row.ID, *entry)
					require.Error(t, err)
					current, err = repo.FindByID(ctx, row.ID)
					require.NoError(t, err)
					require.Equal(t, row.GeneratedFiles, current.GeneratedFiles)
				}
			})
		}
	}
}

func TestSuccessfulBackupCleanupExplicitHistoryPrune(t *testing.T) {
	for _, pending := range []bool{false, true} {
		t.Run(fmt.Sprint(pending), func(t *testing.T) {
			fs, repo, row, ledger := successCleanupFixture(t, 1)
			if pending {
				ledger.Replacements[0].SetRestorePending(models.RestorePendingKindPrune)
				row.GeneratedFiles = models.MarshalLedgerJSON(ledger)
				require.NoError(t, repo.Update(t.Context(), row))
			}
			require.NoError(t, NewReplacementSweeper(fs, repo).PruneOperationBackups(t.Context(), []models.BatchFileOperation{*row}))
			_, err := fs.Stat(ledger.Replacements[0].Backup)
			require.True(t, os.IsNotExist(err))
			current, err := repo.FindByID(t.Context(), row.ID)
			require.NoError(t, err)
			final, err := models.ParseGeneratedFiles(current.GeneratedFiles)
			require.NoError(t, err)
			require.Empty(t, final.Replacements)
			require.False(t, final.UndoStarted)
			require.Equal(t, "new synthetic metadata", string(mustRead2(t, fs, ledger.Replacements[0].Destination)))
		})
	}
}

func setupTestDB(t *testing.T) (*database.DB, func()) {
	t.Helper()

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	cfg := &config.Config{
		Database: config.DatabaseConfig{
			Type: "sqlite",
			DSN:  dbPath,
		},
	}

	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err, "Failed to create test database")

	err = db.RunMigrationsOnStartup(context.Background())
	require.NoError(t, err, "Failed to run migrations")

	cleanup := func() {
		_ = db.Close()
		_ = os.RemoveAll(tmpDir)
	}

	return db, cleanup
}

type undoAdmissionNoMutationFS struct {
	afero.Fs
	mutations []string
}

func (f *undoAdmissionNoMutationFS) refuse(action, path string) error {
	f.mutations = append(f.mutations, action+":"+path)
	return os.ErrPermission
}
func (f *undoAdmissionNoMutationFS) Create(path string) (afero.File, error) {
	return nil, f.refuse("create", path)
}
func (f *undoAdmissionNoMutationFS) OpenFile(path string, flag int, mode os.FileMode) (afero.File, error) {
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_APPEND|os.O_CREATE|os.O_TRUNC) != 0 {
		return nil, f.refuse("open-write", path)
	}
	return f.Fs.OpenFile(path, flag, mode)
}
func (f *undoAdmissionNoMutationFS) Mkdir(path string, _ os.FileMode) error {
	return f.refuse("mkdir", path)
}
func (f *undoAdmissionNoMutationFS) MkdirAll(path string, _ os.FileMode) error {
	return f.refuse("mkdir-all", path)
}
func (f *undoAdmissionNoMutationFS) Remove(path string) error {
	return f.refuse("remove", path)
}
func (f *undoAdmissionNoMutationFS) RemoveAll(path string) error {
	return f.refuse("remove-all", path)
}
func (f *undoAdmissionNoMutationFS) Rename(from, to string) error {
	return f.refuse("rename", from+" -> "+to)
}
func (f *undoAdmissionNoMutationFS) Chmod(path string, _ os.FileMode) error {
	return f.refuse("chmod", path)
}
func (f *undoAdmissionNoMutationFS) Chown(path string, _, _ int) error {
	return f.refuse("chown", path)
}
func (f *undoAdmissionNoMutationFS) Chtimes(path string, _, _ time.Time) error {
	return f.refuse("chtimes", path)
}

func undoAdmissionTree(t *testing.T, fs afero.Fs) map[string]string {
	t.Helper()
	tree := make(map[string]string)
	require.NoError(t, afero.Walk(fs, "/", func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			tree[path] = "directory"
			return nil
		}
		body, err := afero.ReadFile(fs, path)
		if err == nil {
			tree[path] = info.Mode().String() + ":" + string(body)
		}
		return err
	}))
	return tree
}

func newUndoAdmissionBoundaryRepo(base *p3OpRepo, beforeTx func()) (*hookJournalRepo, *int, *[]bool) {
	calls := 0
	var persist []bool
	return &hookJournalRepo{
		BatchFileOperationRepositoryInterface: base,
		onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
			calls++
			if beforeTx != nil {
				hook := beforeTx
				beforeTx = nil
				hook()
			}
			return base.UpdateJournalInTx(ctx, id, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
				next, p, err := fn(current)
				persist = append(persist, p)
				return next, p, err
			})
		},
	}, &calls, &persist
}

func TestUndoAdmissionMalformedLedgerRefusesBeforeMutation(t *testing.T) {
	base := afero.NewMemMapFs()
	createTestFile(t, base, "/library/movie.mp4", "owned primary")
	createTestFile(t, base, "/library/generated.nfo", "generated metadata")
	before := undoAdmissionTree(t, base)
	fs := &undoAdmissionNoMutationFS{Fs: base}
	repo, calls, persist := newUndoAdmissionBoundaryRepo(newP3OpRepo(), nil)
	op := &models.BatchFileOperation{BatchJobID: "malformed-admission", MovieID: "BAD-001", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, OriginalPath: "/incoming/movie.mp4", NewPath: "/library/movie.mp4", GeneratedFiles: `{"delete":broken`}
	require.NoError(t, repo.Create(t.Context(), op))
	beforeRow := *op
	_, parseErr := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.Error(t, parseErr)

	result, err := NewReverter(fs, repo).revertFile(t.Context(), op)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
	require.Equal(t, parseErr.Error(), result.Error)
	require.Equal(t, 1, *calls)
	require.Equal(t, []bool{false}, *persist)
	stored, err := repo.FindByID(t.Context(), op.ID)
	require.NoError(t, err)
	require.Equal(t, beforeRow, *stored, "malformed admission must not rewrite history")
	require.Empty(t, fs.mutations)
	require.Equal(t, before, undoAdmissionTree(t, base))
}

func TestUndoAdmissionTerminalTransactionStopsSweepRestore(t *testing.T) {
	for _, terminal := range []models.RevertStatusEnum{models.RevertStatusReverted, models.RevertStatusNoOp} {
		t.Run(string(terminal), func(t *testing.T) {
			base := afero.NewMemMapFs()
			inner := newP3OpRepo()
			dest := "/library/poster.jpg"
			backup := dest + ".dlbak." + p3HexA
			createTestFile(t, base, backup, "last recoverable original")
			before := undoAdmissionTree(t, base)
			fs := &undoAdmissionNoMutationFS{Fs: base}
			op := journalRow(t, inner, "terminal-sweep", "TERM-002", dest, backup, 1, models.RevertStatusApplied)
			terminalRow := *op
			terminalRow.RevertStatus = terminal
			repo, calls, persist := newUndoAdmissionBoundaryRepo(inner, func() {
				require.NoError(t, inner.Update(t.Context(), &terminalRow))
			})

			require.False(t, NewReplacementSweeper(fs, repo).restoreAndConsume(t.Context(), op, backup, dest, sweepSlash(backup), nil))
			require.Equal(t, 1, *calls, "the terminal transition must occur at atomic admission")
			require.Equal(t, []bool{false}, *persist)
			stored, err := inner.FindByID(t.Context(), op.ID)
			require.NoError(t, err)
			require.Equal(t, terminalRow, *stored, "refusal preserves the terminal row and recoverable inverse")
			require.Empty(t, fs.mutations)
			require.Equal(t, before, undoAdmissionTree(t, base), "the missing destination must stay absent and the backup stay intact")
		})
	}
}

func TestUndoAdmissionPendingRetryRefusesBeforeCleanup(t *testing.T) {
	for _, kind := range []string{models.RestorePendingKindClean, models.RestorePendingKindRearmRefused, models.RestorePendingKindPrune} {
		t.Run(kind, func(t *testing.T) {
			base := afero.NewMemMapFs()
			dest := "/library/poster.jpg"
			backup := dest + ".dlbak." + p3HexA
			createTestFile(t, base, dest, "retained destination")
			createTestFile(t, base, backup, "retained backup occupant")
			before := undoAdmissionTree(t, base)
			fs := &undoAdmissionNoMutationFS{Fs: base}
			repo, calls, persist := newUndoAdmissionBoundaryRepo(newP3OpRepo(), nil)
			entry := models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: 1, Installed: true}
			require.True(t, entry.SetRestorePending(kind))
			op := &models.BatchFileOperation{BatchJobID: "held-pending-retry", MovieID: "HELD-001", RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PublicationPending: true, Replacements: []models.ReplacementEntry{entry}})}
			require.NoError(t, repo.Create(t.Context(), op))
			beforeRow := *op
			sweeper := NewReplacementSweeper(fs, repo)
			sweeper.rememberPendingRemovalKind(sweepSlash(backup), kind)
			ctx := t.Context()
			if kind == models.RestorePendingKindPrune {
				ctx = database.WithPruneMaintenance(ctx)
			}

			require.False(t, sweeper.retryPendingRemovalClaimed(ctx, op.ID, backup, dest, sweepSlash(backup), nil))
			require.Equal(t, 1, *calls)
			require.Equal(t, []bool{false}, *persist)
			stored, err := repo.FindByID(t.Context(), op.ID)
			require.NoError(t, err)
			require.Equal(t, beforeRow, *stored, "pending publication must retain the exact ledger without admitting Undo")
			remembered, ok := sweeper.pendingRemovalKind(sweepSlash(backup))
			require.True(t, ok)
			require.Equal(t, kind, remembered, "refusal must retain in-process recovery ownership")
			require.Empty(t, fs.mutations)
			require.Equal(t, before, undoAdmissionTree(t, base))
		})
	}
}
