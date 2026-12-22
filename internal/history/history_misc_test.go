package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func openTestSQLite(t *testing.T, dsn string) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}

func TestIndependentDirectoryUndoPublishSuccessor(t *testing.T) {
	root, base := t.TempDir(), afero.NewOsFs()
	old, cur := filepath.Join(root, "incoming"), filepath.Join(root, "ABC-123")
	mustWriteFile(t, base, filepath.Join(cur, "poster.jpg"), "owned poster", 0644)
	info, err := base.Stat(cur)
	require.NoError(t, err)
	dev, ino, ok := fsutil.BoundObjectIdentity(base, cur, info)
	require.True(t, ok)
	saved, swapped := old+".saved", false
	fs := &hookLstaterFS{hookFS: hookFS{Fs: base, onRename: func(a, b string) error {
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
	}}}
	db := openTestSQLite(t, filepath.Join(root, "db.sqlite"))
	defer db.Close()
	repo := database.NewBatchFileOperationRepository(db)
	op := mustCreateOp(t, repo, &models.BatchFileOperation{
		BatchJobID: "directory-successor", MovieID: "ABC-123", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
		OriginalPath: filepath.Join(old, "abc-123.mp4"), OriginalDirPath: old, InPlaceRenamed: true,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryResident: true, DirectoryMove: &models.DirectoryMove{Original: old, Locations: []string{cur}, Device: dev, Inode: ino}, Delete: []string{filepath.Join(cur, "poster.jpg")}}),
	})
	result, err := NewReverter(fs, repo).RevertBatch(context.Background(), op.BatchJobID)
	require.NoError(t, err)
	t.Logf("Undo %+v", result)
	require.True(t, swapped && result.Succeeded == 0 && p3ReadFile(t, base, filepath.Join(old, "poster.jpg")) == "foreign poster")
}

func TestIndependentResidentInterruptedDirectoryUndo(t *testing.T) {
	for _, after := range []bool{false, true} {
		t.Run(fmt.Sprint(after), func(t *testing.T) {
			root, base := t.TempDir(), afero.NewOsFs()
			old, cur := filepath.Join(root, "incoming"), filepath.Join(root, "ABC-123")
			mustWriteFile(t, base, filepath.Join(cur, "poster.jpg"), "owned poster", 0644)
			mustWriteFile(t, base, filepath.Join(cur, "ABC-123.mp4"), "resident", 0644)
			primary, err := statResidentTestIdentity(t, base, filepath.Join(cur, "ABC-123.mp4"))
			require.NoError(t, err)
			info, err := statResidentTestIdentity(t, base, cur)
			require.NoError(t, err)
			dev, ino, ok := fsutil.BoundObjectIdentity(base, cur, info)
			require.True(t, ok)
			tripped := false
			fs := &hookLstaterFS{hookFS: hookFS{Fs: base, onRename: func(a, b string) error {
				err := base.Rename(a, b)
				if err == nil && !tripped && ((!after && a == cur) || (after && b == old)) {
					tripped = true
					panic("synthetic interrupted Undo directory rename")
				}
				return err
			}}}
			dsn := filepath.Join(root, "db.sqlite")
			db := openTestSQLite(t, dsn)
			repo := database.NewBatchFileOperationRepository(db)
			op := mustCreateOp(t, repo, &models.BatchFileOperation{
				BatchJobID: "undo-crash", MovieID: "ABC-123", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
				OriginalPath: filepath.Join(old, "abc-123-source.mp4"), OriginalDirPath: old, InPlaceRenamed: true,
				GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryResident: true, DirectoryMove: &models.DirectoryMove{Original: old, Locations: []string{cur}, Device: dev, Inode: ino}, Delete: []string{filepath.Join(cur, "poster.jpg")}}),
			})
			func() {
				defer func() { _ = recover() }()
				_, _ = NewReverter(fs, repo).RevertBatch(context.Background(), op.BatchJobID)
			}()
			require.True(t, tripped)
			require.NoError(t, db.Close())
			db = openTestSQLite(t, dsn)
			defer db.Close()
			result, err := NewReverter(base, database.NewBatchFileOperationRepository(db)).RevertBatch(context.Background(), op.BatchJobID)
			require.True(t, err == nil && result.Succeeded == 1 && result.Failed == 0)
			now, err := statResidentTestIdentity(t, base, old)
			require.True(t, err == nil && sameResidentTestIdentity(info, now))
			now, err = statResidentTestIdentity(t, base, filepath.Join(old, "ABC-123.mp4"))
			require.True(t, err == nil && sameResidentTestIdentity(primary, now))
			statOrMissing(t, base, filepath.Join(old, "abc-123-source.mp4"), false)
			statOrMissing(t, base, filepath.Join(old, "poster.jpg"), false)
		})
	}
}

func requireSuccessfulCleanupFiles(t *testing.T, fs afero.Fs, entry models.ReplacementEntry) {
	t.Helper()
	require.Equal(t, "old synthetic metadata 0", p3ReadFile(t, fs, entry.Backup))
	require.Equal(t, "new synthetic metadata", p3ReadFile(t, fs, entry.Destination))
}

func successCleanupFixture(t *testing.T, count int) (afero.Fs, *p3OpRepo, *models.BatchFileOperation, models.GeneratedFilesJSON) {
	t.Helper()
	fs, repo, dir, disabled := afero.NewOsFs(), newP3OpRepo(), t.TempDir(), false
	ledger := models.GeneratedFilesJSON{UndoRetention: &disabled, ApplyTerminal: &models.ApplyTerminal{Outcome: "success", Fingerprint: "synthetic-committed"}}
	for i := range count {
		dest := filepath.Join(dir, fmt.Sprintf("TEST-%d.nfo", i))
		backup := dest + ".dlbak." + p3HexA
		body := []byte(fmt.Sprintf("old synthetic metadata %d", i))
		mustWriteFile(t, fs, dest, "new synthetic metadata", 0644)
		require.NoError(t, afero.WriteFile(fs, backup, body, 0644))
		info, err := fs.Stat(backup)
		require.NoError(t, err)
		ledger.Replacements = append(ledger.Replacements, models.ReplacementEntry{
			Destination: dest, Backup: backup, DestSeq: int64(i + 1), Installed: true,
			BackupSize: info.Size(), BackupModUnix: info.ModTime().Unix(), BackupSHA256: sha256HexOf(body),
		})
	}
	return fs, repo, mustCreateOp(t, repo, &models.BatchFileOperation{
		BatchJobID: "synthetic-cleanup", MovieID: "TEST-001", OperationType: models.OperationTypeUpdate,
		RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(ledger),
	}), ledger
}

func TestSuccessfulCleanupSafetyRepositoryUnavailable(t *testing.T) {
	for name, sweeper := range map[string]*ReplacementSweeper{"nil sweeper": nil, "nil repository": NewReplacementSweeper(afero.NewMemMapFs(), nil)} {
		t.Run(name, func(t *testing.T) {
			require.ErrorContains(t, sweeper.CleanupSuccessfulOperation(t.Context(), 1), "repository unavailable")
		})
	}
}

func TestSuccessfulCleanupSafetyReadFailureRetainsPendingIntent(t *testing.T) {
	for _, readAt := range []int{1, 2} {
		for _, fault := range []string{"error", "missing", "malformed"} {
			t.Run(fmt.Sprintf("%s/%d", fault, readAt), func(t *testing.T) {
				fs, base, row, ledger := successCleanupFixture(t, 1)
				ledger.Replacements[0].SetRestorePending(models.RestorePendingKindPrune)
				row.GeneratedFiles = models.MarshalLedgerJSON(ledger)
				require.NoError(t, base.Update(t.Context(), row))
				readErr, reads := errors.New("cleanup journal read failed"), 0
				repo := &hookJournalRepo{BatchFileOperationRepositoryInterface: base, onFindByID: func(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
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
				}}
				err := NewReplacementSweeper(fs, repo).CleanupSuccessfulOperation(t.Context(), row.ID)
				require.Error(t, err)
				if fault == "error" {
					require.ErrorIs(t, err, readErr)
				} else if fault == "missing" {
					require.ErrorContains(t, err, map[int]string{1: "missing", 2: "disappeared during cleanup"}[readAt])
				} else {
					var syntaxErr *json.SyntaxError
					require.ErrorAs(t, err, &syntaxErr)
				}
				current, err := base.FindByID(t.Context(), row.ID)
				require.True(t, err == nil && reads == readAt && *row == *current)
				requireSuccessfulCleanupFiles(t, fs, ledger.Replacements[0])
			})
		}
	}
}

func TestSuccessfulCleanupSafetyAdmissionAndPending(t *testing.T) {
	for _, change := range []string{"malformed", "undo-enabled", "undo-started", "reverted", "ownership-sequence", "backup", "destination"} {
		t.Run("admit/"+change, func(t *testing.T) {
			fs, base, row, ledger := successCleanupFixture(t, 1)
			original, admitted, wantError := ledger.Replacements[0], false, "not eligible for successful backup cleanup"
			repo := &hookJournalRepo{BatchFileOperationRepositoryInterface: base, onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
				if !admitted {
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
				return base.UpdateJournalInTx(ctx, id, fn)
			}}
			err := NewReplacementSweeper(fs, repo).CleanupSuccessfulOperation(t.Context(), row.ID)
			require.True(t, admitted && err != nil)
			if change == "malformed" {
				var syntaxErr *json.SyntaxError
				require.ErrorAs(t, err, &syntaxErr)
			} else {
				require.ErrorContains(t, err, wantError)
			}
			current, err := base.FindByID(t.Context(), row.ID)
			require.True(t, err == nil && *row == *current)
			requireSuccessfulCleanupFiles(t, fs, original)
		})
	}
	for _, kind := range []string{models.RestorePendingKindClean, models.RestorePendingKindRearmRefused, models.RestorePendingKindPrune} {
		t.Run("pending/"+kind, func(t *testing.T) {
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
			requireSuccessfulCleanupFiles(t, fs, ledger.Replacements[0])
		})
	}
	t.Run("scan cancel keeps earlier failure", func(t *testing.T) {
		fs, base, first, firstLedger := successCleanupFixture(t, 1)
		_, _, second, secondLedger := successCleanupFixture(t, 1)
		require.NoError(t, base.Create(t.Context(), second))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		readErr, reads := errors.New("first cleanup journal unavailable"), 0
		err := NewReplacementSweeper(fs, &hookJournalRepo{BatchFileOperationRepositoryInterface: base, onFindByID: func(_ context.Context, id uint) (*models.BatchFileOperation, error) {
			reads++
			require.Equal(t, first.ID, id)
			cancel()
			return nil, readErr
		}}).cleanupSuccessfulOperations(ctx)
		require.True(t, errors.Is(err, readErr) && errors.Is(err, context.Canceled) && reads == 1)
		requireSuccessfulCleanupFiles(t, fs, firstLedger.Replacements[0])
		requireSuccessfulCleanupFiles(t, fs, secondLedger.Replacements[0])
	})
}

func TestSuccessfulBackupCleanupMatrix(t *testing.T) {
	ctx := context.Background()
	t.Run("mixed pending busy restart", func(t *testing.T) {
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
		statOrMissing(t, fs, first.Backup, false)
		statOrMissing(t, fs, second.Backup, true)
		release()
		_, err = NewReplacementSweeper(fs, repo).Sweep(ctx)
		require.NoError(t, err)
		statOrMissing(t, fs, second.Backup, false)
		remaining := readLedger(t, repo, row.ID)
		require.True(t, len(remaining.Replacements) == 0 && !remaining.UndoStarted)
	})
	for _, kind := range []string{"legacy", "enabled", "failed-terminal", "failed-status", "incomplete", "publication-pending", "undo-started", "malformed"} {
		t.Run("ineligible/"+kind, func(t *testing.T) {
			fs, repo, row, ledger := successCleanupFixture(t, 1)
			switch kind {
			case "legacy":
				ledger.UndoRetention = nil
			case "enabled":
				e := true
				ledger.UndoRetention = &e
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
			require.Equal(t, kind == "malformed", err != nil)
			requireSuccessfulCleanupFiles(t, fs, ledger.Replacements[0])
		})
	}
	for _, pending := range []bool{false, true} {
		for _, fault := range []string{"missing-digest", "short-digest", "nonhex-digest", "missing-stamp", "negative-size"} {
			t.Run(fmt.Sprintf("proof/%t/%s", pending, fault), func(t *testing.T) {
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
				require.ErrorContains(t, NewReplacementSweeper(fs, repo).CleanupSuccessfulOperation(ctx, row.ID), "ownership proof unavailable")
				_, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
				require.NoError(t, err)
				requireSuccessfulCleanupFiles(t, fs, *entry)
				if !pending {
					require.Error(t, NewReplacementSweeper(fs, repo).markSuccessfulCleanupPending(ctx, row.ID, *entry))
				}
			})
		}
		t.Run(fmt.Sprintf("explicit-prune/%t", pending), func(t *testing.T) {
			fs, repo, row, ledger := successCleanupFixture(t, 1)
			if pending {
				ledger.Replacements[0].SetRestorePending(models.RestorePendingKindPrune)
				row.GeneratedFiles = models.MarshalLedgerJSON(ledger)
				require.NoError(t, repo.Update(t.Context(), row))
			}
			require.NoError(t, NewReplacementSweeper(fs, repo).PruneOperationBackups(t.Context(), []models.BatchFileOperation{*row}))
			statOrMissing(t, fs, ledger.Replacements[0].Backup, false)
			final := readLedger(t, repo, row.ID)
			require.True(t, len(final.Replacements) == 0 && !final.UndoStarted)
		})
	}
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
func (f *undoAdmissionNoMutationFS) Remove(path string) error    { return f.refuse("remove", path) }
func (f *undoAdmissionNoMutationFS) RemoveAll(path string) error { return f.refuse("remove-all", path) }
func (f *undoAdmissionNoMutationFS) Rename(from, to string) error {
	return f.refuse("rename", from+"->"+to)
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
			tree[path] = "dir"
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
	return &hookJournalRepo{BatchFileOperationRepositoryInterface: base, onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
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
	}}, &calls, &persist
}

func TestUndoAdmissionBoundaries(t *testing.T) {
	t.Run("malformed ledger", func(t *testing.T) {
		base := afero.NewMemMapFs()
		createTestFile(t, base, "/library/movie.mp4", "owned primary")
		createTestFile(t, base, "/library/generated.nfo", "generated metadata")
		before, fs := undoAdmissionTree(t, base), &undoAdmissionNoMutationFS{Fs: base}
		repo, calls, persist := newUndoAdmissionBoundaryRepo(newP3OpRepo(), nil)
		op := mustCreateOp(t, repo, &models.BatchFileOperation{BatchJobID: "m", MovieID: "BAD-001", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, OriginalPath: "/incoming/movie.mp4", NewPath: "/library/movie.mp4", GeneratedFiles: `{"delete":broken`})
		result, err := NewReverter(fs, repo).revertFile(t.Context(), op)
		require.True(t, err == nil && result.Outcome == models.RevertOutcomeFailed && *calls == 1 && len(*persist) == 1 && !(*persist)[0] && len(fs.mutations) == 0)
		require.Equal(t, before, undoAdmissionTree(t, base))
	})
	for _, terminal := range []models.RevertStatusEnum{models.RevertStatusReverted, models.RevertStatusNoOp} {
		t.Run("terminal/"+string(terminal), func(t *testing.T) {
			base, inner := afero.NewMemMapFs(), newP3OpRepo()
			dest, backup := "/library/poster.jpg", "/library/poster.jpg.dlbak."+p3HexA
			createTestFile(t, base, backup, "last recoverable original")
			before, fs := undoAdmissionTree(t, base), &undoAdmissionNoMutationFS{Fs: base}
			op := journalRow(t, inner, "t", "TERM-002", dest, backup, 1, models.RevertStatusApplied)
			terminalRow := *op
			terminalRow.RevertStatus = terminal
			repo, calls, persist := newUndoAdmissionBoundaryRepo(inner, func() { require.NoError(t, inner.Update(t.Context(), &terminalRow)) })
			require.False(t, NewReplacementSweeper(fs, repo).restoreAndConsume(t.Context(), op, backup, dest, sweepSlash(backup), nil))
			require.True(t, *calls == 1 && len(*persist) == 1 && !(*persist)[0] && len(fs.mutations) == 0)
			require.Equal(t, before, undoAdmissionTree(t, base))
		})
	}
	for _, kind := range []string{models.RestorePendingKindClean, models.RestorePendingKindRearmRefused, models.RestorePendingKindPrune} {
		t.Run("pending/"+kind, func(t *testing.T) {
			base := afero.NewMemMapFs()
			dest, backup := "/library/poster.jpg", "/library/poster.jpg.dlbak."+p3HexA
			createTestFile(t, base, dest, "retained destination")
			createTestFile(t, base, backup, "retained backup occupant")
			before, fs := undoAdmissionTree(t, base), &undoAdmissionNoMutationFS{Fs: base}
			repo, calls, persist := newUndoAdmissionBoundaryRepo(newP3OpRepo(), nil)
			entry := models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: 1, Installed: true}
			require.True(t, entry.SetRestorePending(kind))
			op := mustCreateOp(t, repo, &models.BatchFileOperation{BatchJobID: "h", MovieID: "HELD-001", RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PublicationPending: true, Replacements: []models.ReplacementEntry{entry}})})
			sweeper := NewReplacementSweeper(fs, repo)
			sweeper.rememberPendingRemovalKind(sweepSlash(backup), kind)
			ctx := t.Context()
			if kind == models.RestorePendingKindPrune {
				ctx = database.WithPruneMaintenance(ctx)
			}
			require.False(t, sweeper.retryPendingRemovalClaimed(ctx, op.ID, backup, dest, sweepSlash(backup), nil))
			require.True(t, *calls == 1 && len(*persist) == 1 && !(*persist)[0] && len(fs.mutations) == 0)
			require.Equal(t, before, undoAdmissionTree(t, base))
		})
	}
}
