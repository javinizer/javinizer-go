package history

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type backupCandidateRepo struct {
	*p3OpRepo
	lookup    func(context.Context, string) ([]models.BatchFileOperation, error)
	fullScans int
	queries   int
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
			published := make(chan error, 1)
			go func() {
				published <- base.Create(ctx, &models.BatchFileOperation{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{shared}})})
			}()
			require.NoError(t, <-published)
		}
		return base.FindOperationsWithLedger(ctx)
	}
	err := NewReplacementSweeper(fs, repo).CleanupSuccessfulOperation(ctx, row.ID)
	require.ErrorContains(t, err, "retains backup cleanup intent")
	require.Equal(t, 2, repo.queries)
	require.Zero(t, repo.fullScans, "candidate-capable repository must not hydrate full historical operations")
	exists, err := fs.Stat(ledger.Replacements[0].Backup)
	require.Nil(t, exists)
	require.Error(t, err)
	require.Equal(t, "old synthetic metadata 1", string(mustRead2(t, fs, ledger.Replacements[1].Backup)))
	current, err := base.FindByID(ctx, row.ID)
	require.NoError(t, err)
	remaining, err := models.ParseGeneratedFiles(current.GeneratedFiles)
	require.NoError(t, err)
	require.Len(t, remaining.Replacements, 1)
}

func TestPruneAdmissionMissingRecordRetainsBackup(t *testing.T) {
	repo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	repo.On("FindByID", mock.Anything, uint(42)).Return((*models.BatchFileOperation)(nil), nil).Once()
	fs := afero.NewMemMapFs()
	const backup = "/library/poster.jpg.dlbak.0123456789abcdef"
	require.NoError(t, afero.WriteFile(fs, backup, []byte("recoverable original"), 0600))
	sweeper := NewReplacementSweeper(fs, repo)
	err := sweeper.markPruneCleanupPending(t.Context(), 42, models.ReplacementEntry{Destination: "/library/poster.jpg", Backup: backup})
	require.EqualError(t, err, "operation 42 missing during prune admission")
	body, err := afero.ReadFile(fs, backup)
	require.NoError(t, err)
	require.Equal(t, "recoverable original", string(body))
	repo.AssertNotCalled(t, "UpdateJournalInTx", mock.Anything, mock.Anything, mock.Anything)
}

func TestW11RestoreOSPath_SeamLegs(t *testing.T) {
	previous := fsutil.PathBackslashesAreSeparators
	t.Cleanup(func() { fsutil.PathBackslashesAreSeparators = previous })

	fsutil.PathBackslashesAreSeparators = true
	require.Equal(t, `D:\pool\W11\dest.jpg.dlbak.0123456789abcdef`,
		restoreOSPath("D:/pool/W11/dest.jpg.dlbak.0123456789abcdef"))
	require.Equal(t, `D:\pool\W11\dest.jpg`, restoreOSPath("D:/pool/W11/dest.jpg"))
	require.Equal(t, `D:\already\native\dest.jpg`, restoreOSPath(`D:\already\native\dest.jpg`),
		"already-native spellings are idempotent")
	require.Equal(t, `\\pool\share\W11\dest.jpg`, restoreOSPath("//pool/share/W11/dest.jpg"),
		"UNC slash spellings convert to the native UNC form")

	fsutil.PathBackslashesAreSeparators = false
	require.Equal(t, "/out/W11/dest.jpg.dlbak.0123456789abcdef",
		restoreOSPath("/out/W11/dest.jpg.dlbak.0123456789abcdef"))
	require.Equal(t, `/out/W11/lite\ral.jpg`, restoreOSPath(`/out/W11/lite\ral.jpg`),
		"POSIX literal-backslash names are never rewritten")
}

func TestW11SweepDanglingSymlinkDest_RetainsBackupAndJournal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs elevated privilege on Windows")
	}
	root := t.TempDir()
	fs := afero.NewOsFs()
	repo := newP3OpRepo()
	dest := filepath.Join(root, "poster.jpg")
	backup := dest + ".dlbak." + p3HexA

	target := filepath.Join(root, "purged-target.bin")
	require.NoError(t, os.Symlink(target, dest))
	require.NoError(t, os.WriteFile(backup, []byte("pre-crash-old-bytes"), 0o640))
	op := journalRow(t, repo, "job-1", "W11-DANGLING", dest, backup, 1, models.RevertStatusApplied)

	healed, err := NewReplacementSweeper(fs, repo).Sweep(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, healed, "a dangling symlink is a PRESENT directory entry, never the absent-dest restore")

	linkInfo, lerr := os.Lstat(dest)
	require.NoError(t, lerr, "the link object itself must survive the sweep")
	require.NotZero(t, linkInfo.Mode()&os.ModeSymlink, "dest stays the symlink object — restore never renamed over it")
	gotTarget, rlErr := os.Readlink(dest)
	require.NoError(t, rlErr)
	require.Equal(t, target, gotTarget)
	_, statErr := os.Stat(dest)
	require.ErrorIs(t, statErr, os.ErrNotExist, "nothing materialized behind the link")
	require.Equal(t, "pre-crash-old-bytes", string(mustRead2(t, fs, backup)),
		"the journaled backup was neither consumed nor overwritten")

	row, err := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Len(t, gf.Replacements, 1, "journal entry stays armed — no consumption on a present dest")
}

func TestW11SweepSymlinkDestToExistingFile_RetainsBackupAndJournal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs elevated privilege on Windows")
	}
	root := t.TempDir()
	fs := afero.NewOsFs()
	repo := newP3OpRepo()
	dest := filepath.Join(root, "poster.jpg")
	backup := dest + ".dlbak." + p3HexA
	victim := filepath.Join(root, "victim.bin")

	require.NoError(t, os.WriteFile(victim, []byte("user-bytes"), 0o600))
	require.NoError(t, os.Symlink(victim, dest))
	require.NoError(t, os.WriteFile(backup, []byte("pre-crash-old-bytes"), 0o640))
	op := journalRow(t, repo, "job-1", "W11-LINKPRESENT", dest, backup, 1, models.RevertStatusApplied)

	healed, err := NewReplacementSweeper(fs, repo).Sweep(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, healed, "present-dest posture: armed entries are retained, never auto-restored")

	linkInfo, lerr := os.Lstat(dest)
	require.NoError(t, lerr)
	require.NotZero(t, linkInfo.Mode()&os.ModeSymlink, "the link object is untouched")
	require.Equal(t, "user-bytes", string(mustRead2(t, fs, victim)), "the link target is untouched")
	require.Equal(t, "pre-crash-old-bytes", string(mustRead2(t, fs, backup)), "backup retained")

	row, err := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Len(t, gf.Replacements, 1, "journal entry stays armed")
}

func TestW11SweepUnjournaledOrphan_DanglingSymlinkDestRetained(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs elevated privilege on Windows")
	}
	root := t.TempDir()
	fs := afero.NewOsFs()
	repo := newP3OpRepo()
	dest := filepath.Join(root, "poster.jpg")
	backup := dest + ".dlbak." + p3HexA

	target := filepath.Join(root, "gone.bin")
	require.NoError(t, os.Symlink(target, dest))
	require.NoError(t, os.WriteFile(backup, []byte("last-copy"), 0o640))
	other := filepath.Join(root, "other.jpg")
	journalRow(t, repo, "job-1", "W11-ORPHAN-SIBLING", other, other+".dlbak."+p3HexC, 1, models.RevertStatusApplied)

	healed, err := NewReplacementSweeper(fs, repo).Sweep(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, healed,
		"orphan leg: the dangling symlink is a present destination — entry retained, never restored over")

	linkInfo, lerr := os.Lstat(dest)
	require.NoError(t, lerr)
	require.NotZero(t, linkInfo.Mode()&os.ModeSymlink,
		"the link object survives — copyRestoreBytes never replaced an unjournaled directory entry")
	_, statErr := os.Stat(dest)
	require.ErrorIs(t, statErr, os.ErrNotExist, "no restore materialized anything behind the link")
	require.Equal(t, "last-copy", string(mustRead2(t, fs, backup)), "orphan marker file retained for inspection")
}

func TestReplacementOwnershipCovW8_AlreadyConsumedRemoveFailureIsRetained(t *testing.T) {
	base := afero.NewMemMapFs()
	fs := &w8RemoveFs{Fs: base, err: errors.New("already-consumed remove wedged"), fail: true}
	repo := newP3OpRepo()
	ctx := context.Background()
	dest := "/out/W8-RACE/poster.jpg"
	backup := dest + ".dlbak." + p3HexC
	require.NoError(t, fs.MkdirAll(filepath.Dir(dest), config.DirPerm))
	writeSweepFile(t, fs, backup, "old", 1)
	fs.victim = backup
	row := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "W8-RACE", OriginalPath: "/src/w8-race.mkv",
		OperationType:  models.OperationTypeUpdate,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{filepath.Dir(dest)}}),
		RevertStatus:   models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, row))
	info, err := fs.Stat(backup)
	require.NoError(t, err)
	idx := &replacementLedgerIndex{journaled: map[string]*models.BatchFileOperation{sweepSlash(backup): row}}

	got := NewReplacementSweeper(fs, repo).sweepOne(ctx, idx, filepath.Dir(dest), info)
	require.Equal(t, 0, got)
	require.Equal(t, "old", string(mustRead2(t, fs, backup)))
	_, err = fs.Stat(dest)
	require.NoError(t, err)
}

func TestReplacementOwnershipCovW8_PendingHelperLegs(t *testing.T) {
	backup := "/out/W8-HELP/p.jpg.dlbak." + p3HexA
	row := &models.BatchFileOperation{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
		Replacements: []models.ReplacementEntry{{Backup: backup, RestorePending: true}},
	})}
	require.True(t, journalEntryRestorePending(row, sweepSlash(backup)))
	require.False(t, journalEntryRestorePending(row, sweepSlash("/out/W8-HELP/other.dlbak."+p3HexA)))
	require.False(t, journalEntryRestorePending(&models.BatchFileOperation{GeneratedFiles: `{"replacements":broken`}, sweepSlash(backup)))

	gf := models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{
		{Backup: "/out/W8-HELP/other.dlbak." + p3HexB},
		{Backup: backup},
	}}
	require.True(t, markReplacementRestorePendingKind(&gf, sweepSlash(backup), models.RestorePendingKindClean))
	require.False(t, markReplacementRestorePendingKind(&gf, sweepSlash(backup), models.RestorePendingKindClean), "identical re-mark is a no-op")
	require.False(t, markReplacementRestorePendingKind(&gf, sweepSlash("/out/W8-HELP/missing.dlbak."+p3HexA), models.RestorePendingKindClean))

	repo := newP3OpRepo()
	live := &models.BatchFileOperation{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
		Replacements: []models.ReplacementEntry{{Backup: backup}},
	})}
	require.NoError(t, repo.Create(context.Background(), live))
	require.NoError(t, markReplacementEntryRestorePendingKind(context.Background(), repo, live.ID, sweepSlash(backup), models.RestorePendingKindClean))
	require.NoError(t, markReplacementEntryRestorePendingKind(context.Background(), repo, live.ID, sweepSlash(backup), models.RestorePendingKindClean))
	gone := &rowGoneRepo2{p3OpRepo: repo, goneID: live.ID}
	require.Error(t, markReplacementEntryRestorePendingKind(context.Background(), gone, live.ID, sweepSlash(backup), models.RestorePendingKindClean))
	nilRepo := &hookJournalRepo{
		BatchFileOperationRepositoryInterface: repo,
		onUpdateJournalInTx: func(context.Context, uint, database.JournalUpdateFn) error {
			return fmt.Errorf("owner row missing: %w", database.ErrNotFound)
		},
	}
	require.Error(t, markReplacementEntryRestorePendingKind(context.Background(), nilRepo, live.ID, sweepSlash(backup), models.RestorePendingKindClean))
	broken := *live
	broken.GeneratedFiles = `{"replacements":broken`
	require.NoError(t, repo.Update(context.Background(), &broken))
	require.Error(t, markReplacementEntryRestorePendingKind(context.Background(), repo, live.ID, sweepSlash(backup), models.RestorePendingKindClean))

	updateRepo := &failingUpdateRepo{p3OpRepo: newP3OpRepo(), updateErr: errors.New("marker update wedged")}
	updateRow := &models.BatchFileOperation{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
		Replacements: []models.ReplacementEntry{{Backup: backup}},
	})}
	require.NoError(t, updateRepo.Create(context.Background(), updateRow))
	require.Error(t, markReplacementEntryRestorePendingKind(context.Background(), updateRepo, updateRow.ID, sweepSlash(backup), models.RestorePendingKindClean))

	zero := &ReplacementSweeper{}
	zero.rememberPendingRemoval("w8-zero")
	require.True(t, zero.hasPendingRemoval("w8-zero"))
}

func TestReplacementOwnershipCovW8_RearmHelperLegs(t *testing.T) {
	base := afero.NewMemMapFs()
	fs := newPathNormalizingChmodFS(base)
	dest := "/out/W8-REARM/dest.jpg"
	backup := "/out/W8-REARM/dest.jpg.dlbak." + p3HexA
	require.NoError(t, fs.MkdirAll(filepath.Dir(dest), config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("old"), config.FilePerm))
	info, err := fs.Stat(dest)
	require.NoError(t, err)
	require.NoError(t, rearmReplacementBackup(fs, dest, backup, nil))
	require.NoError(t, rearmReplacementBackup(fs, dest, backup+".b", info))
	require.Error(t, rearmReplacementBackup(afero.NewReadOnlyFs(base), dest, backup+".c", info))
}

func TestReplacementOwnershipCovW8_ReverterWarningLegs(t *testing.T) {

	t.Run("backup re-arm failure", func(t *testing.T) {
		base := afero.NewMemMapFs()
		fs := newW8RearmFailFS(base)
		repo := &failingUpdateRepo{p3OpRepo: newP3OpRepo(), updateErr: errors.New("consume update failed")}
		f := &p3Fixture{fs: fs, repo: repo.p3OpRepo}
		op, _ := f.addAppliedOp(t, "job-1", "W8-REARM-ERR", false, "new", p3Replacement{seq: 1, backupBytes: "old"})
		_, err := NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
		require.Error(t, err)
	})
}

func TestReplacementOwnershipCovW8_RetryPendingRemovalLegs(t *testing.T) {
	ctx := context.Background()
	makePending := func(t *testing.T, repo *p3OpRepo, dest, backup string, status models.RevertStatusEnum) *models.BatchFileOperation {
		t.Helper()
		raw := models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: dest, Backup: backup, RestorePending: true}}})
		op := &models.BatchFileOperation{BatchJobID: "job-1", MovieID: "W8-RETRY", GeneratedFiles: raw, RevertStatus: status}
		require.NoError(t, repo.Create(ctx, op))
		return op
	}

	t.Run("reverted owner", func(t *testing.T) {
		repo := newP3OpRepo()
		op := makePending(t, repo, "/out/W8-R2/dest.jpg", "/out/W8-R2/dest.jpg.dlbak."+p3HexA, models.RevertStatusReverted)
		require.False(t, NewReplacementSweeper(afero.NewMemMapFs(), repo).retryPendingRemoval(ctx, op.ID, "backup", "dest", "backup"))
	})

	t.Run("malformed journal", func(t *testing.T) {
		repo := newP3OpRepo()
		op := &models.BatchFileOperation{GeneratedFiles: `{"replacements":broken`, RevertStatus: models.RevertStatusApplied}
		require.NoError(t, repo.Create(ctx, op))
		require.False(t, NewReplacementSweeper(afero.NewMemMapFs(), repo).retryPendingRemoval(ctx, op.ID, "backup", "dest", "backup"))
	})

	t.Run("already consumed removes backup", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		repo := newP3OpRepo()
		dest, backup := "/out/W8-R4/dest.jpg", "/out/W8-R4/dest.jpg.dlbak."+p3HexA
		require.NoError(t, fs.MkdirAll(filepath.Dir(dest), config.DirPerm))
		require.NoError(t, afero.WriteFile(fs, dest, []byte("old"), config.FilePerm))
		require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), config.FilePerm))
		op := &models.BatchFileOperation{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{filepath.Dir(dest)}}), RevertStatus: models.RevertStatusApplied}
		require.NoError(t, repo.Create(ctx, op))
		require.True(t, NewReplacementSweeper(fs, repo).retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
	})

	t.Run("already consumed remove failure", func(t *testing.T) {
		fs := &w8RemoveFs{Fs: afero.NewMemMapFs(), err: errors.New("retry remove failed"), fail: true}
		repo := newP3OpRepo()
		dest, backup := "/out/W8-R5/dest.jpg", "/out/W8-R5/dest.jpg.dlbak."+p3HexA
		require.NoError(t, fs.MkdirAll(filepath.Dir(dest), config.DirPerm))
		require.NoError(t, afero.WriteFile(fs, dest, []byte("old"), config.FilePerm))
		require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), config.FilePerm))
		fs.victim = backup
		op := &models.BatchFileOperation{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{filepath.Dir(dest)}}), RevertStatus: models.RevertStatusApplied}
		require.NoError(t, repo.Create(ctx, op))
		require.False(t, NewReplacementSweeper(fs, repo).retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
	})

	t.Run("non-pending entry is retained", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		repo := newP3OpRepo()
		dest, backup := "/out/W8-R6/dest.jpg", "/out/W8-R6/dest.jpg.dlbak."+p3HexA
		require.NoError(t, fs.MkdirAll(filepath.Dir(dest), config.DirPerm))
		require.NoError(t, afero.WriteFile(fs, dest, []byte("old"), config.FilePerm))
		require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), config.FilePerm))
		op := &models.BatchFileOperation{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: dest, Backup: backup}}}), RevertStatus: models.RevertStatusApplied}
		require.NoError(t, repo.Create(ctx, op))
		require.False(t, NewReplacementSweeper(fs, repo).retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
	})

	t.Run("retry remove failure", func(t *testing.T) {
		fs := &w8RemoveFs{Fs: afero.NewMemMapFs(), err: errors.New("retry remove wedged"), fail: true}
		repo := newP3OpRepo()
		dest, backup := "/out/W8-R7/dest.jpg", "/out/W8-R7/dest.jpg.dlbak."+p3HexA
		require.NoError(t, fs.MkdirAll(filepath.Dir(dest), config.DirPerm))
		require.NoError(t, afero.WriteFile(fs, dest, []byte("old"), config.FilePerm))
		require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), config.FilePerm))
		fs.victim = backup
		op := makePending(t, repo, dest, backup, models.RevertStatusApplied)
		require.False(t, NewReplacementSweeper(fs, repo).retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
	})

	t.Run("pending cleanup re-arm failure", func(t *testing.T) {
		fs := newW8RearmFailFS(afero.NewMemMapFs())
		base := newP3OpRepo()
		repo := &flakySweepRepo{p3OpRepo: base, fail: true}
		dest, backup := "/out/W8-R9/dest.jpg", "/out/W8-R9/dest.jpg.dlbak."+p3HexA
		require.NoError(t, fs.MkdirAll(filepath.Dir(dest), config.DirPerm))
		require.NoError(t, afero.WriteFile(fs, dest, []byte("old"), config.FilePerm))
		require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), config.FilePerm))
		op := makePending(t, base, dest, backup, models.RevertStatusApplied)
		require.False(t, NewReplacementSweeper(fs, repo).retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
	})

	t.Run("keeps concurrent entries during retry", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		repo := newP3OpRepo()
		dest, other, backup := "/out/W8-R11/dest.jpg", "/out/W8-R11/other.jpg", "/out/W8-R11/dest.jpg.dlbak."+p3HexA
		require.NoError(t, fs.MkdirAll(filepath.Dir(dest), config.DirPerm))
		require.NoError(t, afero.WriteFile(fs, dest, []byte("old"), config.FilePerm))
		require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), config.FilePerm))
		op := &models.BatchFileOperation{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{
			{Destination: other, Backup: other + ".dlbak." + p3HexB},
			{Destination: dest, Backup: backup, RestorePending: true},
		}}), RevertStatus: models.RevertStatusApplied}
		require.NoError(t, repo.Create(ctx, op))
		require.True(t, NewReplacementSweeper(fs, repo).retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
	})
}

func newPathNormalizingChmodFS(base afero.Fs) *hookFS {
	return &hookFS{
		Fs: base,
		onChmod: func(name string, mode os.FileMode) error {
			return base.Chmod(filepath.FromSlash(name), mode)
		},
	}
}

func requireLogPathContains(t *testing.T, logs, path string) {
	t.Helper()
	normalizedLogs := filepath.ToSlash(strings.ReplaceAll(logs, `\\`, `\`))
	require.Contains(t, normalizedLogs, filepath.ToSlash(path))
}

func newW8RearmFailFS(base afero.Fs) *hookFS {
	return &hookFS{
		Fs: base,
		onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if strings.Contains(name, rearmStagingSuffix+".") {
				return nil, errors.New("re-arm temp open wedged")
			}
			return base.OpenFile(name, flag, perm)
		},
	}
}

type w8RemoveFs struct {
	afero.Fs
	victim   string
	err      error
	fail     bool
	notExist bool
}

func (f *w8RemoveFs) Remove(name string) error {
	normName := strings.ReplaceAll(name, "\\", "/")
	if f.fail && (normName == f.victim || strings.HasPrefix(normName, f.victim+backupQuarantineSuffix)) {
		if f.notExist {
			_ = f.Fs.Remove(name)
			return os.ErrNotExist
		}
		return f.err
	}
	return f.Fs.Remove(name)
}

func TestReplacementPendingCovW9_ConcurrentSweepsSynchronizePendingState(t *testing.T) {
	fs := &w8RemoveFs{Fs: afero.NewOsFs(), err: errors.New("backup remove wedged"), fail: true}
	repo := newP3OpRepo()
	ctx := context.Background()
	dest := filepath.ToSlash(filepath.Join(t.TempDir(), "poster.jpg"))
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, fs.MkdirAll(filepath.Dir(dest), config.DirPerm))
	writeSweepFile(t, fs, backup, "old", time.Hour)
	fs.victim = backup
	op := journalRow(t, repo, "job-1", "W9-RACE", dest, backup, 1, models.RevertStatusApplied)
	s := NewReplacementSweeper(fs, repo)

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Sweep(ctx)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	require.Equal(t, "old", string(mustRead2(t, fs, dest)))
	require.Equal(t, "old", string(mustRead2(t, fs, backup)))
	row, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.True(t, journalEntryRestorePending(row, sweepSlash(backup)))

	fs.fail = false
	healed, err := s.Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, healed)
	_, err = fs.Stat(backup)
	require.ErrorIs(t, err, os.ErrNotExist)
	row, err = repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Empty(t, gf.Replacements)
}

func newW9MalformedSecondCallRepo(base *p3OpRepo, at int) *hookJournalRepo {
	calls := 0
	if at == 0 {
		at = 2
	}
	return &hookJournalRepo{
		BatchFileOperationRepositoryInterface: base,
		onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
			calls++
			if calls == at {
				_, _, err := fn(&models.BatchFileOperation{ID: id, GeneratedFiles: "{\"replacements\":broken"})
				return err
			}
			return base.UpdateJournalInTx(ctx, id, fn)
		},
	}
}

func TestReplacementPendingCovW9_ConsumeMergeMalformedLedgerRearmsAndUndoes(t *testing.T) {
	base := afero.NewMemMapFs()
	baseRepo := newP3OpRepo()
	repo := newW9MalformedSecondCallRepo(baseRepo, 0)
	ctx := context.Background()
	dest := "/out/W9-MALCONSUME/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(filepath.Dir(dest), config.DirPerm))
	writeSweepFile(t, base, backup, "old", time.Hour)
	journalRow(t, baseRepo, "job-1", "W9-MALCONSUME", dest, backup, 1, models.RevertStatusApplied)

	s := NewReplacementSweeper(base, repo)
	healed, err := s.Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, healed)
	exists, err := afero.Exists(base, dest)
	require.NoError(t, err)
	require.False(t, exists, "failed consumption undoes the restored destination")
	require.Equal(t, "old", string(mustRead2(t, base, backup)), "backup re-armed for the retry")
}

func TestReplacementPendingCovW9_RetryConsumeMalformedLedgerRearms(t *testing.T) {
	base := afero.NewMemMapFs()
	baseRepo := newP3OpRepo()
	repo := newW9MalformedSecondCallRepo(baseRepo, 0)
	ctx := context.Background()
	dest := "/out/W9-RETRYMAL/dest.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(filepath.Dir(dest), config.DirPerm))
	require.NoError(t, afero.WriteFile(base, dest, []byte("new"), config.FilePerm))
	require.NoError(t, afero.WriteFile(base, backup, []byte("old"), config.FilePerm))
	op := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "W9-RETRYMAL", OriginalPath: "/src/w9-retrymal.mkv",
		OperationType: models.OperationTypeUpdate,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{
			Destination: dest, Backup: backup, DestSeq: 1, RestorePending: true,
		}}}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, baseRepo.Create(ctx, op))

	s := NewReplacementSweeper(base, repo)
	require.False(t, s.retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
	require.Equal(t, "new", string(mustRead2(t, base, backup)), "backup re-armed from the restored destination after the failed consume")
	require.True(t, s.hasPendingRemoval(sweepSlash(backup)), "pending fallback re-armed")
	row, err := baseRepo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.True(t, journalEntryRestorePending(row, sweepSlash(backup)), "base row untouched by the broken merge")
}

func requirePruneAdmissionFilesUnchanged(t *testing.T, fs afero.Fs, dest, backup string) {
	t.Helper()
	require.Equal(t, "organized", string(mustRead2(t, fs, dest)))
	require.Equal(t, "old backup", string(mustRead2(t, fs, backup)))
	entries, err := afero.ReadDir(fs, filepath.Dir(dest))
	require.NoError(t, err)
	require.Len(t, entries, 2, "admission failure must not quarantine bytes or strand a busy marker")
	release, err := fsutil.AcquireReplacementBusy(fs, dest)
	require.NoError(t, err, "failed admission must release its destination claim")
	require.NotNil(t, release)
	release()
}

func TestPruneOperationBackupsRejectsFreshMalformedCandidateLedger(t *testing.T) {
	fs := afero.NewOsFs()
	repo := newP3OpRepo()
	dest := filepath.Join(t.TempDir(), "poster.jpg")
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, afero.WriteFile(fs, dest, []byte("organized"), 0644))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("old backup"), 0644))
	op := installedPruneCandidate(t, repo, "prune-malformed-admission", "PRUNE-MALFORMED", dest, backup)
	candidate := *op
	op.GeneratedFiles = `{"replacements":broken`
	require.NoError(t, repo.Update(t.Context(), op))
	before, err := repo.FindByID(t.Context(), op.ID)
	require.NoError(t, err)

	err = NewReplacementSweeper(fs, repo).PruneOperationBackups(t.Context(), []models.BatchFileOperation{candidate})
	var parseErr *json.SyntaxError
	require.ErrorAs(t, err, &parseErr)
	require.ErrorContains(t, err, "operation 1 backup")
	requirePruneAdmissionFilesUnchanged(t, fs, dest, backup)
	after, err := repo.FindByID(t.Context(), op.ID)
	require.NoError(t, err)
	require.Equal(t, before, after, "failed fresh-ledger admission must not mutate journal or status")
}

func TestPruneOperationBackupsAdmissionTransactionFailureCanRetry(t *testing.T) {
	fs := afero.NewOsFs()
	base := newP3OpRepo()
	dest := filepath.Join(t.TempDir(), "poster.jpg")
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, afero.WriteFile(fs, dest, []byte("organized"), 0644))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("old backup"), 0644))
	op := installedPruneCandidate(t, base, "prune-admission-tx", "PRUNE-TX", dest, backup)
	before, err := base.FindByID(t.Context(), op.ID)
	require.NoError(t, err)
	admissionErr := errors.New("prune Undo admission transaction unavailable")
	repo := &w18TxFailRepo{p3OpRepo: base, fail: map[int]error{1: admissionErr}}
	sweeper := NewReplacementSweeper(fs, repo)

	err = sweeper.PruneOperationBackups(t.Context(), []models.BatchFileOperation{*op})
	require.ErrorIs(t, err, admissionErr)
	require.Equal(t, 1, repo.calls, "admission failure must stop before the pending-cleanup transaction")
	requirePruneAdmissionFilesUnchanged(t, fs, dest, backup)
	after, err := base.FindByID(t.Context(), op.ID)
	require.NoError(t, err)
	require.Equal(t, before, after, "failed admission must not start Undo or mark cleanup pending")

	require.NoError(t, NewReplacementSweeper(fs, repo).PruneOperationBackups(t.Context(), []models.BatchFileOperation{*op}))
	require.NoFileExists(t, backup)
	require.Equal(t, "organized", string(mustRead2(t, fs, dest)))
	require.Empty(t, requireLedgerReplacements(t, base, op.ID))
	after, err = base.FindByID(t.Context(), op.ID)
	require.NoError(t, err)
	require.Equal(t, before.RevertStatus, after.RevertStatus, "pruning backups does not rewrite operation status")
	release, err := fsutil.AcquireReplacementBusy(fs, dest)
	require.NoError(t, err)
	require.NotNil(t, release)
	release()
}

func w10RearmSeam(t *testing.T, fn func(fsys afero.Fs, path string) (afero.File, error)) {
	t.Helper()
	prev := restoreOpenReplacementSource
	restoreOpenReplacementSource = fn
	t.Cleanup(func() { restoreOpenReplacementSource = prev })
}

func w10RearmFixture(t *testing.T, fs afero.Fs, dest string) os.FileInfo {
	t.Helper()
	require.NoError(t, fs.MkdirAll(filepath.Dir(dest), config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("current-bytes"), 0o640))
	info, err := lstatRestoreSource(fs, dest)
	require.NoError(t, err)
	require.NotNil(t, info)
	return info
}

func TestW10RearmReplacementBackup_SymlinkDestinationRefusedOnOsFs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs elevated privilege on Windows")
	}

	root := t.TempDir()
	fs := afero.NewOsFs()
	dest := filepath.Join(root, "poster.jpg")
	backup := dest + ".dlbak.0123456789abcdef"
	victim := filepath.Join(root, "victim.bin")
	require.NoError(t, os.WriteFile(victim, []byte("protected-bytes"), 0o600))
	require.NoError(t, os.Symlink(victim, dest))

	t.Run("pre-existing backup is not overwritten with target bytes", func(t *testing.T) {
		require.NoError(t, os.WriteFile(backup, []byte("prior-bytes"), 0o600))
		err := rearmReplacementBackup(fs, dest, backup, nil)
		require.Error(t, err)
		require.ErrorIs(t, err, ErrRestoreSourceRefused)
		got, readErr := os.ReadFile(backup)
		require.NoError(t, readErr)
		require.Equal(t, "prior-bytes", string(got), "the armed backup kept its original bytes")
	})
}

func TestW10RearmReplacementBackup_RegularFileUnchanged(t *testing.T) {
	fs := afero.NewMemMapFs()
	dest := "/out/W10-REARM/dest.jpg"
	backup := dest + ".dlbak.0123456789abcdef"
	modTime := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	info := w10RearmFixture(t, fs, dest)
	require.NoError(t, fs.Chtimes(dest, modTime, modTime))

	var openedPath string
	var openedFs afero.Fs
	w10RearmSeam(t, func(fsys afero.Fs, path string) (afero.File, error) {
		openedFs, openedPath = fsys, path
		return openRestoreSourceNoFollow(fsys, path)
	})

	require.NoError(t, rearmReplacementBackup(fs, dest, backup, info))
	require.Equal(t, dest, openedPath, "the destination opens through the installed no-follow seam")
	require.Same(t, fs, openedFs, "the caller's filesystem threads to the seam")

	got, err := afero.ReadFile(fs, backup)
	require.NoError(t, err)
	require.Equal(t, "current-bytes", string(got), "backup recreated with the destination's bytes")
	rearmed, err := fs.Stat(backup)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o640), rearmed.Mode().Perm(), "captured permission bits restored")
	require.True(t, rearmed.ModTime().Equal(modTime), "captured mtime restored")

	backup2 := backup + ".1"
	require.NoError(t, rearmReplacementBackup(fs, dest, backup2, nil))
	got2, err := afero.ReadFile(fs, backup2)
	require.NoError(t, err)
	require.Equal(t, "current-bytes", string(got2))

	require.NoError(t, rearmReplacementBackup(fs, "/out/W10-REARM/same", "/out/W10-REARM/same", info))
	_, statErr := fs.Stat("/out/W10-REARM/same")
	require.ErrorIs(t, statErr, os.ErrNotExist, "the no-op must not create anything")
}

func primaryReplacementOperation(t *testing.T, fs afero.Fs, repo *p3OpRepo, withInstalled bool, withBackup bool) *models.BatchFileOperation {
	t.Helper()
	newPath, original, backup := "/dst/movie.mkv", "/src/movie.mkv", "/dst/movie.mkv.dlbak.primary"
	require.NoError(t, fs.MkdirAll("/dst", config.DirPerm))
	require.NoError(t, fs.MkdirAll("/src", config.DirPerm))
	if withInstalled {
		require.NoError(t, afero.WriteFile(fs, newPath, []byte("installed"), config.FilePerm))
	}
	if withBackup {
		require.NoError(t, afero.WriteFile(fs, backup, []byte("prior"), config.FilePerm))
	}
	gf := models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: newPath, Backup: backup, DestSeq: 1}}}
	op := &models.BatchFileOperation{BatchJobID: "primary-replacement", MovieID: "MOVIE", OriginalPath: original, NewPath: newPath, OperationType: models.OperationTypeMove, GeneratedFiles: models.MarshalLedgerJSON(gf), RevertStatus: models.RevertStatusApplied}
	require.NoError(t, repo.Create(t.Context(), op))
	return op
}

func TestMissingInstalledPrimaryKeepsJournalWhenRestoreFails(t *testing.T) {
	fs, repo := afero.NewMemMapFs(), newP3OpRepo()
	op := primaryReplacementOperation(t, fs, repo, false, false)
	result, err := NewReverter(fs, repo).revertFile(t.Context(), op)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
	stored, findErr := repo.FindByID(t.Context(), op.ID)
	require.NoError(t, findErr)
	require.Equal(t, models.RevertStatusApplied, stored.RevertStatus)
}

func TestMissingInstalledPrimarySurfacesStatusPersistenceFailure(t *testing.T) {
	fs, baseRepo := afero.NewMemMapFs(), newP3OpRepo()
	op := primaryReplacementOperation(t, fs, baseRepo, false, true)
	repo := &hookJournalRepo{
		BatchFileOperationRepositoryInterface: baseRepo,
		onUpdateRevertStatus: func(context.Context, uint, models.RevertStatusEnum) error {
			return errors.New("status unavailable")
		},
	}
	result, err := NewReverter(fs, repo).revertFile(t.Context(), op)
	require.Nil(t, result)
	require.ErrorContains(t, err, "status unavailable")
	require.Equal(t, "prior", p3ReadFile(t, fs, op.NewPath))
}

func TestMoveBackFailureToRestoreReplacementIsRetryable(t *testing.T) {
	fs, repo := afero.NewMemMapFs(), newP3OpRepo()
	op := primaryReplacementOperation(t, fs, repo, true, false)
	result, err := NewReverter(fs, repo).revertFile(t.Context(), op)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
	require.Equal(t, "installed", p3ReadFile(t, fs, op.OriginalPath))
}

func TestReplacementJournalMalformedDataDoesNotClaimPrimary(t *testing.T) {
	op := &models.BatchFileOperation{GeneratedFiles: "{"}
	require.False(t, replacementJournalContainsDestination(op, "/dest"))
}

func TestInstalledDestinationVerificationPropagatesReadFailures(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/dest", []byte("installed"), 0o644))
	info, err := base.Stat("/dest")
	require.NoError(t, err)
	entry := models.ReplacementEntry{InstalledSize: info.Size(), InstalledSHA256: "unused"}

	t.Run("read", func(t *testing.T) {
		sentinel := errors.New("read failed")
		fs := &hookFS{Fs: base, onOpen: func(name string) (afero.File, error) {
			f, openErr := base.Open(name)
			return &hookFile{File: f, onRead: func([]byte) (int, error) { return 0, sentinel }}, openErr
		}}
		_, err := installedDestinationMatches(fs, "/dest", info, entry)
		require.ErrorIs(t, err, sentinel)
	})
	t.Run("close", func(t *testing.T) {
		sentinel := errors.New("close failed")
		fs := &hookFS{Fs: base, onOpen: func(name string) (afero.File, error) {
			f, openErr := base.Open(name)
			return &hookFile{
				File:    f,
				onRead:  func([]byte) (int, error) { return 0, io.EOF },
				onClose: func() error { _ = f.Close(); return sentinel },
			}, openErr
		}}
		_, err := installedDestinationMatches(fs, "/dest", info, entry)
		require.ErrorIs(t, err, sentinel)
	})
}

type readlinkFailureFS struct {
	afero.Fs
	err error
}

func (f *readlinkFailureFS) ReadlinkIfPossible(string) (string, error) { return "", f.err }
func (f *readlinkFailureFS) SymlinkIfPossible(oldname, newname string) error {
	if linker, ok := f.Fs.(afero.Linker); ok {
		return linker.SymlinkIfPossible(oldname, newname)
	}
	return afero.ErrNoSymlink
}

func TestInstalledSymlinkVerificationRequiresReadableTarget(t *testing.T) {
	dir := t.TempDir()
	target, link := dir+"/target", dir+"/link"
	require.NoError(t, os.WriteFile(target, []byte("target"), 0o644))
	require.NoError(t, os.Symlink(target, link))
	base := afero.NewOsFs()
	info, err := os.Lstat(link)
	require.NoError(t, err)
	sum := sha256.Sum256([]byte(target))
	entry := models.ReplacementEntry{InstalledSize: int64(len(target)), InstalledSHA256: hex.EncodeToString(sum[:])}

	_, err = installedDestinationMatches(&hookFS{Fs: base}, link, info, entry)
	require.ErrorContains(t, err, "cannot read symlink")
	sentinel := errors.New("readlink failed")
	_, err = installedDestinationMatches(&readlinkFailureFS{Fs: base, err: sentinel}, link, info, entry)
	require.ErrorIs(t, err, sentinel)
}

func TestRevertPreservesJournalWhenInstalledDestinationCannotBeVerified(t *testing.T) {
	fixture := newP3Fixture()
	op, dest := fixture.addAppliedOp(t, "verify-fault", "VERIFY", false, "installed", p3Replacement{seq: 1, backupBytes: "prior"})
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.NoError(t, err)
	sum := sha256.Sum256([]byte("installed"))
	gf.Replacements[0].Installed = true
	gf.Replacements[0].InstalledSize = int64(len("installed"))
	gf.Replacements[0].InstalledSHA256 = hex.EncodeToString(sum[:])
	op.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, fixture.repo.Update(t.Context(), op))
	sentinel := errors.New("verification read failed")
	fs := &hookFS{Fs: fixture.fs, onOpen: func(name string) (afero.File, error) {
		if name == dest {
			return nil, sentinel
		}
		return fixture.fs.Open(name)
	}}
	result, err := NewReverter(fs, fixture.repo).revertFile(t.Context(), op)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
	require.Contains(t, result.Error, sentinel.Error())
	require.Equal(t, "installed", p3ReadFile(t, fixture.fs, dest))
}
