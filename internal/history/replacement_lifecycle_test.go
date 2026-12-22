package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

type backupCandidateRepo struct {
	*p3OpRepo
	lookup             func(context.Context, string) ([]models.BatchFileOperation, error)
	fullScans, queries int
}

func (r *backupCandidateRepo) FindReplacementBackupCandidates(ctx context.Context, backup string) ([]models.BatchFileOperation, error) {
	r.queries++
	return r.lookup(ctx, backup)
}
func (r *backupCandidateRepo) FindOperationsWithLedger(ctx context.Context) ([]models.BatchFileOperation, error) {
	r.fullScans++
	return r.p3OpRepo.FindOperationsWithLedger(ctx)
}

func TestSuccessfulCleanupUsesFreshBackupCandidates(t *testing.T) {
	ctx := context.Background()
	fs, base, row, ledger := successCleanupFixture(t, 2)
	repo := &backupCandidateRepo{p3OpRepo: base}
	repo.lookup = func(ctx context.Context, backup string) ([]models.BatchFileOperation, error) {
		if repo.queries == 2 {
			shared := ledger.Replacements[1]
			shared.Destination = filepath.Join(t.TempDir(), "OTHER.nfo")
			shared.Backup = filepath.Dir(backup) + string(filepath.Separator) + "." + string(filepath.Separator) + filepath.Base(backup)
			ch := make(chan error, 1)
			go func() {
				ch <- base.Create(ctx, &models.BatchFileOperation{GeneratedFiles: singleRepLedger(shared)})
			}()
			require.NoError(t, <-ch)
		}
		return base.FindOperationsWithLedger(ctx)
	}
	err := NewReplacementSweeper(fs, repo).CleanupSuccessfulOperation(ctx, row.ID)
	require.ErrorContains(t, err, "retains backup cleanup intent")
	require.Equal(t, 2, repo.queries)
	require.Zero(t, repo.fullScans)
	statOrMissing(t, fs, ledger.Replacements[0].Backup, false)
	require.Equal(t, "old synthetic metadata 1", p3ReadFile(t, fs, ledger.Replacements[1].Backup))
	require.Len(t, readReplacements(t, base, row.ID), 1)
}

func TestPruneAdmissionMissingRecordRetainsBackup(t *testing.T) {
	var findCalls, txCalls int
	repo := &stubOpRepo{
		findByID: func(_ context.Context, id uint) (*models.BatchFileOperation, error) {
			findCalls++
			require.Equal(t, uint(42), id)
			return nil, nil
		},
		updateJournalInTx: func(context.Context, uint, database.JournalUpdateFn) error {
			txCalls++
			return nil
		},
	}
	fs, backup := afero.NewMemMapFs(), "/library/poster.jpg.dlbak.0123456789abcdef"
	require.NoError(t, afero.WriteFile(fs, backup, []byte("recoverable original"), 0600))
	require.EqualError(t, NewReplacementSweeper(fs, repo).markPruneCleanupPending(t.Context(), 42, models.ReplacementEntry{Destination: "/library/poster.jpg", Backup: backup}), "operation 42 missing during prune admission")
	require.Equal(t, "recoverable original", p3ReadFile(t, fs, backup))
	require.Equal(t, 1, findCalls)
	require.Zero(t, txCalls)
}

func TestW11RestoreOSPath_SeamLegs(t *testing.T) {
	prev := fsutil.PathBackslashesAreSeparators
	t.Cleanup(func() { fsutil.PathBackslashesAreSeparators = prev })
	fsutil.PathBackslashesAreSeparators = true
	for in, want := range map[string]string{
		"D:/pool/W11/dest.jpg.dlbak.0123456789abcdef": `D:\pool\W11\dest.jpg.dlbak.0123456789abcdef`,
		"D:/pool/W11/dest.jpg":                        `D:\pool\W11\dest.jpg`,
		`D:\already\native\dest.jpg`:                  `D:\already\native\dest.jpg`,
		"//pool/share/W11/dest.jpg":                   `\\pool\share\W11\dest.jpg`,
	} {
		require.Equal(t, want, restoreOSPath(in))
	}
	fsutil.PathBackslashesAreSeparators = false
	require.Equal(t, "/out/W11/dest.jpg.dlbak.0123456789abcdef", restoreOSPath("/out/W11/dest.jpg.dlbak.0123456789abcdef"))
	require.Equal(t, `/out/W11/lite\ral.jpg`, restoreOSPath(`/out/W11/lite\ral.jpg`))
}

func TestW11SweepSymlinkDest_RetainsBackupAndJournal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink privilege")
	}
	for _, tc := range []struct {
		name, movie, body string
		live, orphan      bool
	}{
		{"dangling", "W11-DANGLING", "pre-crash-old-bytes", false, false},
		{"to-existing", "W11-LINKPRESENT", "pre-crash-old-bytes", true, false},
		{"orphan-dangling", "W11-ORPHAN", "last-copy", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, fs, repo := t.TempDir(), afero.NewOsFs(), newP3OpRepo()
			dest, backup, target := filepath.Join(root, "poster.jpg"), filepath.Join(root, "poster.jpg.dlbak."+p3HexA), filepath.Join(root, "target.bin")
			if tc.live {
				mustWriteFile(t, fs, target, "user-bytes", 0o600)
			}
			require.NoError(t, os.Symlink(target, dest))
			mustWriteFile(t, fs, backup, tc.body, 0o640)
			var op *models.BatchFileOperation
			if tc.orphan {
				other := filepath.Join(root, "other.jpg")
				journalRow(t, repo, "job-1", "W11-ORPHAN-SIBLING", other, other+".dlbak."+p3HexC, 1, models.RevertStatusApplied)
			} else {
				op = journalRow(t, repo, "job-1", tc.movie, dest, backup, 1, models.RevertStatusApplied)
			}
			healed, err := NewReplacementSweeper(fs, repo).Sweep(context.Background())
			require.NoError(t, err)
			require.Zero(t, healed)
			info, err := os.Lstat(dest)
			require.NoError(t, err)
			require.NotZero(t, info.Mode()&os.ModeSymlink)
			if tc.live {
				require.Equal(t, "user-bytes", p3ReadFile(t, fs, target))
			} else {
				_, err = os.Stat(dest)
				require.ErrorIs(t, err, os.ErrNotExist)
			}
			require.Equal(t, tc.body, p3ReadFile(t, fs, backup))
			if op != nil {
				require.Len(t, readReplacements(t, repo, op.ID), 1)
			}
		})
	}
}

func TestReplacementOwnershipCovW8_AlreadyConsumedRemoveFailureIsRetained(t *testing.T) {
	dest, backup := "/out/W8-RACE/poster.jpg", "/out/W8-RACE/poster.jpg.dlbak."+p3HexC
	fs := &w8RemoveFs{Fs: afero.NewMemMapFs(), victim: backup, err: errors.New("already-consumed remove wedged"), fail: true}
	repo, ctx := newP3OpRepo(), context.Background()
	writeSweepFile(t, fs, backup, "old", 1)
	row := mustCreateOp(t, repo, &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "W8-RACE", OriginalPath: "/src/w8-race.mkv", OperationType: models.OperationTypeUpdate,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{filepath.Dir(dest)}}), RevertStatus: models.RevertStatusApplied,
	})
	info, err := fs.Stat(backup)
	require.NoError(t, err)
	require.Zero(t, NewReplacementSweeper(fs, repo).sweepOne(ctx, &replacementLedgerIndex{journaled: map[string]*models.BatchFileOperation{sweepSlash(backup): row}}, filepath.Dir(dest), info))
	require.Equal(t, "old", p3ReadFile(t, fs, backup))
	statOrMissing(t, fs, dest, true)
}

func TestReplacementOwnershipCovW8_HelpersAndReverter(t *testing.T) {
	backup := "/out/W8-HELP/p.jpg.dlbak." + p3HexA
	row := &models.BatchFileOperation{GeneratedFiles: singleRepLedger(models.ReplacementEntry{Backup: backup, RestorePending: true})}
	require.True(t, journalEntryRestorePending(row, sweepSlash(backup)))
	require.False(t, journalEntryRestorePending(row, sweepSlash("/out/W8-HELP/other.dlbak."+p3HexA)))
	require.False(t, journalEntryRestorePending(&models.BatchFileOperation{GeneratedFiles: `{"replacements":broken`}, sweepSlash(backup)))
	gf := models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Backup: "/out/W8-HELP/other.dlbak." + p3HexB}, {Backup: backup}}}
	require.True(t, markReplacementRestorePendingKind(&gf, sweepSlash(backup), models.RestorePendingKindClean))
	require.False(t, markReplacementRestorePendingKind(&gf, sweepSlash(backup), models.RestorePendingKindClean))
	require.False(t, markReplacementRestorePendingKind(&gf, sweepSlash("/out/W8-HELP/missing.dlbak."+p3HexA), models.RestorePendingKindClean))
	repo, ctx := newP3OpRepo(), context.Background()
	live := mustCreateOp(t, repo, &models.BatchFileOperation{GeneratedFiles: singleRepLedger(models.ReplacementEntry{Backup: backup})})
	require.NoError(t, markReplacementEntryRestorePendingKind(ctx, repo, live.ID, sweepSlash(backup), models.RestorePendingKindClean))
	require.NoError(t, markReplacementEntryRestorePendingKind(ctx, repo, live.ID, sweepSlash(backup), models.RestorePendingKindClean))
	require.Error(t, markReplacementEntryRestorePendingKind(ctx, newGoneRepo(repo, live.ID, errors.New("office vacated"), fmt.Errorf("owner row missing: %w", database.ErrNotFound)), live.ID, sweepSlash(backup), models.RestorePendingKindClean))
	require.Error(t, markReplacementEntryRestorePendingKind(ctx, &hookJournalRepo{BatchFileOperationRepositoryInterface: repo, onUpdateJournalInTx: func(context.Context, uint, database.JournalUpdateFn) error {
		return fmt.Errorf("owner row missing: %w", database.ErrNotFound)
	}}, live.ID, sweepSlash(backup), models.RestorePendingKindClean))
	broken := *live
	broken.GeneratedFiles = `{"replacements":broken`
	require.NoError(t, repo.Update(ctx, &broken))
	require.Error(t, markReplacementEntryRestorePendingKind(ctx, repo, live.ID, sweepSlash(backup), models.RestorePendingKindClean))
	base2 := newP3OpRepo()
	updateRow := mustCreateOp(t, base2, &models.BatchFileOperation{GeneratedFiles: singleRepLedger(models.ReplacementEntry{Backup: backup})})
	require.Error(t, markReplacementEntryRestorePendingKind(ctx, newFailUpdateRepo(base2, errors.New("marker update wedged"), false), updateRow.ID, sweepSlash(backup), models.RestorePendingKindClean))
	zero := &ReplacementSweeper{}
	zero.rememberPendingRemoval("w8-zero")
	require.True(t, zero.hasPendingRemoval("w8-zero"))

	base := afero.NewMemMapFs()
	fs := &hookFS{Fs: base, onChmod: func(name string, mode os.FileMode) error { return base.Chmod(filepath.FromSlash(name), mode) }}
	dest, rb := "/out/W8-REARM/dest.jpg", "/out/W8-REARM/dest.jpg.dlbak."+p3HexA
	mustWriteFile(t, fs, dest, "old", config.FilePerm)
	info, err := fs.Stat(dest)
	require.NoError(t, err)
	require.NoError(t, rearmReplacementBackup(fs, dest, rb, nil))
	require.NoError(t, rearmReplacementBackup(fs, dest, rb+".b", info))
	require.Error(t, rearmReplacementBackup(afero.NewReadOnlyFs(base), dest, rb+".c", info))

	rfs, rbase := newW8RearmFailFS(afero.NewMemMapFs()), newP3OpRepo()
	op, _ := (&p3Fixture{fs: rfs, repo: rbase}).addAppliedOp(t, "job-1", "W8-REARM-ERR", false, "new", p3Replacement{seq: 1, backupBytes: "old"})
	_, err = NewReverter(rfs, newFailUpdateRepo(rbase, errors.New("consume update failed"), false)).restoreReplacementJournal(ctx, op)
	require.Error(t, err)
}

func TestReplacementOwnershipCovW8_RetryPendingRemovalLegs(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, mode string
		want       bool
	}{
		{"reverted", "reverted", false},
		{"malformed", "malformed", false},
		{"consumed-ok", "consumed", true},
		{"consumed-rm-fail", "consumed-fail", false},
		{"non-pending", "non-pending", false},
		{"retry-rm-fail", "retry-fail", false},
		{"pending-rearm-fail", "rearm-fail", false},
		{"keeps-concurrent", "concurrent", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fs afero.Fs = afero.NewMemMapFs()
			base := newP3OpRepo()
			var repo database.BatchFileOperationRepositoryInterface = base
			dir := "/out/W8-" + tc.name
			dest, backup := dir+"/dest.jpg", dir+"/dest.jpg.dlbak."+p3HexA
			if tc.mode != "reverted" && tc.mode != "malformed" {
				if tc.mode == "rearm-fail" {
					fs = newW8RearmFailFS(fs)
				}
				mustWriteFile(t, fs, dest, "old", config.FilePerm)
				mustWriteFile(t, fs, backup, "old", config.FilePerm)
				if tc.mode == "consumed-fail" || tc.mode == "retry-fail" {
					fs = &w8RemoveFs{Fs: fs, victim: backup, err: errors.New("rm failed"), fail: true}
				}
			}
			var op *models.BatchFileOperation
			switch tc.mode {
			case "reverted":
				op = w19PendingSweepRow(t, base, tc.name, dest, backup, true, "")
				op.RevertStatus = models.RevertStatusReverted
				require.NoError(t, base.Update(ctx, op))
			case "malformed":
				op = mustCreateOp(t, base, &models.BatchFileOperation{GeneratedFiles: `{"replacements":broken`, RevertStatus: models.RevertStatusApplied})
			case "consumed", "consumed-fail":
				op = mustCreateOp(t, base, &models.BatchFileOperation{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{dir}}), RevertStatus: models.RevertStatusApplied})
			case "non-pending":
				op = w19PendingSweepRow(t, base, tc.name, dest, backup, false, "")
			case "concurrent":
				other := dir + "/other.jpg"
				op = mustCreateOp(t, base, &models.BatchFileOperation{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{
					{Destination: other, Backup: other + ".dlbak." + p3HexB},
					{Destination: dest, Backup: backup, RestorePending: true},
				}}), RevertStatus: models.RevertStatusApplied})
			case "rearm-fail":
				op = w19PendingSweepRow(t, base, tc.name, dest, backup, true, "")
				repo = &w18TxFailRepo{p3OpRepo: base, fail: map[int]error{2: errors.New("transient outage"), 3: errors.New("marker outage")}}
			default:
				op = w19PendingSweepRow(t, base, tc.name, dest, backup, true, "")
			}
			require.Equal(t, tc.want, NewReplacementSweeper(fs, repo).retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
		})
	}
}

type w8RemoveFs struct {
	afero.Fs
	victim         string
	err            error
	fail, notExist bool
}

func (f *w8RemoveFs) Remove(name string) error {
	norm := strings.ReplaceAll(name, "\\", "/")
	if f.fail && (norm == f.victim || strings.HasPrefix(norm, f.victim+backupQuarantineSuffix)) {
		if f.notExist {
			_ = f.Fs.Remove(name)
			return os.ErrNotExist
		}
		return f.err
	}
	return f.Fs.Remove(name)
}

func TestReplacementPendingCovW9_ConcurrentSweepsSynchronizePendingState(t *testing.T) {
	dest := filepath.ToSlash(filepath.Join(t.TempDir(), "poster.jpg"))
	backup := dest + ".dlbak." + p3HexA
	fs := &w8RemoveFs{Fs: afero.NewOsFs(), victim: backup, err: errors.New("backup remove wedged"), fail: true}
	repo, ctx := newP3OpRepo(), context.Background()
	writeSweepFile(t, fs, backup, "old", time.Hour)
	op := journalRow(t, repo, "job-1", "W9-RACE", dest, backup, 1, models.RevertStatusApplied)
	s := NewReplacementSweeper(fs, repo)
	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := s.Sweep(ctx); errs <- err }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.Equal(t, "old", p3ReadFile(t, fs, dest))
	require.Equal(t, "old", p3ReadFile(t, fs, backup))
	row, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.True(t, journalEntryRestorePending(row, sweepSlash(backup)))
	fs.fail = false
	healed, err := s.Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, healed)
	statOrMissing(t, fs, backup, false)
	require.Empty(t, readReplacements(t, repo, op.ID))
}

func newW9MalformedSecondCallRepo(base *p3OpRepo) *hookJournalRepo {
	calls := 0
	return &hookJournalRepo{BatchFileOperationRepositoryInterface: base, onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
		calls++
		if calls == 2 {
			_, _, err := fn(&models.BatchFileOperation{ID: id, GeneratedFiles: `{"replacements":broken`})
			return err
		}
		return base.UpdateJournalInTx(ctx, id, fn)
	}}
}

func TestReplacementPendingCovW9_MalformedLedgerRearms(t *testing.T) {
	ctx := context.Background()
	t.Run("sweep consume", func(t *testing.T) {
		base, baseRepo := afero.NewMemMapFs(), newP3OpRepo()
		dest, backup := "/out/W9-MALCONSUME/poster.jpg", "/out/W9-MALCONSUME/poster.jpg.dlbak."+p3HexA
		writeSweepFile(t, base, backup, "old", time.Hour)
		journalRow(t, baseRepo, "job-1", "W9-MALCONSUME", dest, backup, 1, models.RevertStatusApplied)
		healed, err := NewReplacementSweeper(base, newW9MalformedSecondCallRepo(baseRepo)).Sweep(ctx)
		require.NoError(t, err)
		require.Zero(t, healed)
		statOrMissing(t, base, dest, false)
		require.Equal(t, "old", p3ReadFile(t, base, backup))
	})
	t.Run("retry consume", func(t *testing.T) {
		base, baseRepo := afero.NewMemMapFs(), newP3OpRepo()
		dest, backup := "/out/W9-RETRYMAL/dest.jpg", "/out/W9-RETRYMAL/dest.jpg.dlbak."+p3HexA
		mustWriteFile(t, base, dest, "new", config.FilePerm)
		mustWriteFile(t, base, backup, "old", config.FilePerm)
		op := w19PendingSweepRow(t, baseRepo, "W9-RETRYMAL", dest, backup, true, "")
		s := NewReplacementSweeper(base, newW9MalformedSecondCallRepo(baseRepo))
		require.False(t, s.retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
		require.Equal(t, "new", p3ReadFile(t, base, backup))
		require.True(t, s.hasPendingRemoval(sweepSlash(backup)))
		row, err := baseRepo.FindByID(ctx, op.ID)
		require.NoError(t, err)
		require.True(t, journalEntryRestorePending(row, sweepSlash(backup)))
	})
}

func requirePruneAdmissionFilesUnchanged(t *testing.T, fs afero.Fs, dest, backup string) {
	t.Helper()
	require.Equal(t, "organized", p3ReadFile(t, fs, dest))
	require.Equal(t, "old backup", p3ReadFile(t, fs, backup))
	require.Len(t, dirNames(t, fs, filepath.Dir(dest)), 2)
	release, err := fsutil.AcquireReplacementBusy(fs, dest)
	require.NoError(t, err)
	release()
}

func TestPruneOperationBackupsAdmissionEdges(t *testing.T) {
	t.Run("malformed candidate", func(t *testing.T) {
		fs, repo := afero.NewOsFs(), newP3OpRepo()
		dest := filepath.Join(t.TempDir(), "poster.jpg")
		backup := dest + ".dlbak." + p3HexA
		mustWriteFile(t, fs, dest, "organized", 0644)
		mustWriteFile(t, fs, backup, "old backup", 0644)
		op := installedPruneCandidate(t, repo, "prune-malformed-admission", "PRUNE-MALFORMED", dest, backup)
		candidate := *op
		op.GeneratedFiles = `{"replacements":broken`
		require.NoError(t, repo.Update(t.Context(), op))
		before, err := repo.FindByID(t.Context(), op.ID)
		require.NoError(t, err)
		var parseErr *json.SyntaxError
		err = NewReplacementSweeper(fs, repo).PruneOperationBackups(t.Context(), []models.BatchFileOperation{candidate})
		require.ErrorAs(t, err, &parseErr)
		require.ErrorContains(t, err, "operation 1 backup")
		requirePruneAdmissionFilesUnchanged(t, fs, dest, backup)
		after, err := repo.FindByID(t.Context(), op.ID)
		require.NoError(t, err)
		require.Equal(t, before, after)
	})
	t.Run("tx failure retries", func(t *testing.T) {
		fs, base := afero.NewOsFs(), newP3OpRepo()
		dest := filepath.Join(t.TempDir(), "poster.jpg")
		backup := dest + ".dlbak." + p3HexA
		mustWriteFile(t, fs, dest, "organized", 0644)
		mustWriteFile(t, fs, backup, "old backup", 0644)
		op := installedPruneCandidate(t, base, "prune-admission-tx", "PRUNE-TX", dest, backup)
		before, err := base.FindByID(t.Context(), op.ID)
		require.NoError(t, err)
		admissionErr := errors.New("prune Undo admission transaction unavailable")
		repo := &w18TxFailRepo{p3OpRepo: base, fail: map[int]error{1: admissionErr}}
		require.ErrorIs(t, NewReplacementSweeper(fs, repo).PruneOperationBackups(t.Context(), []models.BatchFileOperation{*op}), admissionErr)
		require.Equal(t, 1, repo.calls)
		requirePruneAdmissionFilesUnchanged(t, fs, dest, backup)
		after, err := base.FindByID(t.Context(), op.ID)
		require.NoError(t, err)
		require.Equal(t, before, after)
		require.NoError(t, NewReplacementSweeper(fs, repo).PruneOperationBackups(t.Context(), []models.BatchFileOperation{*op}))
		require.NoFileExists(t, backup)
		require.Equal(t, "organized", p3ReadFile(t, fs, dest))
		require.Empty(t, readReplacements(t, base, op.ID))
		after, err = base.FindByID(t.Context(), op.ID)
		require.NoError(t, err)
		require.Equal(t, before.RevertStatus, after.RevertStatus)
	})
}

func TestW10RearmReplacementBackup_SymlinkDestinationRefusedOnOsFs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink privilege")
	}
	root, fs := t.TempDir(), afero.NewOsFs()
	dest, backup, victim := filepath.Join(root, "poster.jpg"), filepath.Join(root, "poster.jpg.dlbak.0123456789abcdef"), filepath.Join(root, "victim.bin")
	mustWriteFile(t, fs, victim, "protected-bytes", 0o600)
	require.NoError(t, os.Symlink(victim, dest))
	mustWriteFile(t, fs, backup, "prior-bytes", 0o600)
	require.ErrorIs(t, rearmReplacementBackup(fs, dest, backup, nil), ErrRestoreSourceRefused)
	require.Equal(t, "prior-bytes", mustReadOSFile(t, backup))
}

func TestW10RearmReplacementBackup_RegularFileUnchanged(t *testing.T) {
	fs := afero.NewMemMapFs()
	dest, backup := "/out/W10-REARM/dest.jpg", "/out/W10-REARM/dest.jpg.dlbak.0123456789abcdef"
	modTime := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	mustWriteFile(t, fs, dest, "current-bytes", 0o640)
	info, err := lstatRestoreSource(fs, dest)
	require.NoError(t, err)
	require.NoError(t, fs.Chtimes(dest, modTime, modTime))
	var openedPath string
	var openedFs afero.Fs
	prev := restoreOpenReplacementSource
	restoreOpenReplacementSource = func(fsys afero.Fs, path string) (afero.File, error) {
		openedFs, openedPath = fsys, path
		return openRestoreSourceNoFollow(fsys, path)
	}
	t.Cleanup(func() { restoreOpenReplacementSource = prev })
	require.NoError(t, rearmReplacementBackup(fs, dest, backup, info))
	require.Equal(t, dest, openedPath)
	require.Same(t, fs, openedFs)
	require.Equal(t, "current-bytes", p3ReadFile(t, fs, backup))
	rearmed, err := fs.Stat(backup)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o640), rearmed.Mode().Perm())
	require.True(t, rearmed.ModTime().Equal(modTime))
	require.NoError(t, rearmReplacementBackup(fs, dest, backup+".1", nil))
	require.Equal(t, "current-bytes", p3ReadFile(t, fs, backup+".1"))
	require.NoError(t, rearmReplacementBackup(fs, "/out/W10-REARM/same", "/out/W10-REARM/same", info))
	statOrMissing(t, fs, "/out/W10-REARM/same", false)
}

func primaryReplacementOperation(t *testing.T, fs afero.Fs, repo *p3OpRepo, withInstalled, withBackup bool) *models.BatchFileOperation {
	t.Helper()
	newPath, original, backup := "/dst/movie.mkv", "/src/movie.mkv", "/dst/movie.mkv.dlbak.primary"
	require.NoError(t, fs.MkdirAll("/dst", config.DirPerm))
	require.NoError(t, fs.MkdirAll("/src", config.DirPerm))
	if withInstalled {
		mustWriteFile(t, fs, newPath, "installed", config.FilePerm)
	}
	if withBackup {
		mustWriteFile(t, fs, backup, "prior", config.FilePerm)
	}
	return mustCreateOp(t, repo, &models.BatchFileOperation{
		BatchJobID: "primary-replacement", MovieID: "MOVIE", OriginalPath: original, NewPath: newPath, OperationType: models.OperationTypeMove,
		GeneratedFiles: singleRepLedger(models.ReplacementEntry{Destination: newPath, Backup: backup, DestSeq: 1}), RevertStatus: models.RevertStatusApplied,
	})
}

func TestPrimaryReplacementAndInstalledVerificationEdges(t *testing.T) {
	t.Run("missing installed primary keeps journal", func(t *testing.T) {
		fs, repo := afero.NewMemMapFs(), newP3OpRepo()
		op := primaryReplacementOperation(t, fs, repo, false, false)
		result, err := NewReverter(fs, repo).revertFile(t.Context(), op)
		require.NoError(t, err)
		require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
		stored, err := repo.FindByID(t.Context(), op.ID)
		require.NoError(t, err)
		require.Equal(t, models.RevertStatusApplied, stored.RevertStatus)
	})
	t.Run("missing installed primary status err", func(t *testing.T) {
		fs, baseRepo := afero.NewMemMapFs(), newP3OpRepo()
		op := primaryReplacementOperation(t, fs, baseRepo, false, true)
		repo := &hookJournalRepo{BatchFileOperationRepositoryInterface: baseRepo, onUpdateRevertStatus: func(context.Context, uint, models.RevertStatusEnum) error {
			return errors.New("status unavailable")
		}}
		result, err := NewReverter(fs, repo).revertFile(t.Context(), op)
		require.Nil(t, result)
		require.ErrorContains(t, err, "status unavailable")
		require.Equal(t, "prior", p3ReadFile(t, fs, op.NewPath))
	})
	t.Run("move back restore retryable", func(t *testing.T) {
		fs, repo := afero.NewMemMapFs(), newP3OpRepo()
		op := primaryReplacementOperation(t, fs, repo, true, false)
		result, err := NewReverter(fs, repo).revertFile(t.Context(), op)
		require.NoError(t, err)
		require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
		require.Equal(t, "installed", p3ReadFile(t, fs, op.OriginalPath))
	})
	require.False(t, replacementJournalContainsDestination(&models.BatchFileOperation{GeneratedFiles: "{"}, "/dest"))
	t.Run("read and close failures", func(t *testing.T) {
		base := afero.NewMemMapFs()
		mustWriteFile(t, base, "/dest", "installed", 0o644)
		info, err := base.Stat("/dest")
		require.NoError(t, err)
		entry := models.ReplacementEntry{InstalledSize: info.Size(), InstalledSHA256: "unused"}
		for _, closeFail := range []bool{false, true} {
			sentinel := errors.New("io failed")
			fs := &hookFS{Fs: base, onOpen: func(name string) (afero.File, error) {
				f, err := base.Open(name)
				if closeFail {
					return &hookFile{File: f, onRead: func([]byte) (int, error) { return 0, io.EOF }, onClose: func() error { _ = f.Close(); return sentinel }}, err
				}
				return &hookFile{File: f, onRead: func([]byte) (int, error) { return 0, sentinel }}, err
			}}
			_, err := installedDestinationMatches(fs, "/dest", info, entry)
			require.ErrorIs(t, err, sentinel)
		}
	})
	t.Run("symlink verification", func(t *testing.T) {
		dir := t.TempDir()
		target, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
		require.NoError(t, os.WriteFile(target, []byte("target"), 0o644))
		require.NoError(t, os.Symlink(target, link))
		base := afero.NewOsFs()
		info, err := os.Lstat(link)
		require.NoError(t, err)
		entry := models.ReplacementEntry{InstalledSize: int64(len("target")), InstalledSHA256: sha256HexOf([]byte("target"))}
		_, err = installedDestinationMatches(&hookFS{Fs: base}, link, info, entry)
		require.ErrorContains(t, err, "cannot read symlink")
		sentinel := errors.New("readlink failed")
		_, err = installedDestinationMatches(&hookLinkReaderFS{hookLstaterFS: hookLstaterFS{hookFS: hookFS{Fs: base}}, onReadlink: func(string) (string, error) { return "", sentinel }}, link, info, entry)
		require.ErrorIs(t, err, sentinel)
	})
	t.Run("revert preserves journal when verify read fails", func(t *testing.T) {
		f := newP3Fixture()
		op, dest := f.addAppliedOp(t, "verify-fault", "VERIFY", false, "installed", p3Replacement{seq: 1, backupBytes: "prior"})
		gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
		require.NoError(t, err)
		gf.Replacements[0].Installed, gf.Replacements[0].InstalledSize, gf.Replacements[0].InstalledSHA256 = true, int64(len("installed")), sha256HexOf([]byte("installed"))
		op.GeneratedFiles = models.MarshalLedgerJSON(gf)
		require.NoError(t, f.repo.Update(t.Context(), op))
		sentinel := errors.New("verification read failed")
		result, err := NewReverter(&hookFS{Fs: f.fs, onOpen: func(name string) (afero.File, error) {
			if name == dest {
				return nil, sentinel
			}
			return f.fs.Open(name)
		}}, f.repo).revertFile(t.Context(), op)
		require.NoError(t, err)
		require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
		require.Contains(t, result.Error, sentinel.Error())
		require.Equal(t, "installed", p3ReadFile(t, f.fs, dest))
	})
}
