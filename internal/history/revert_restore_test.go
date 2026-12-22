package history

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestIsCaseOnlySelfAlias_Edges(t *testing.T) {
	fs := afero.NewMemMapFs()
	assert.False(t, isCaseOnlySelfAlias(fs, "/a/B.mp4", "/a/b.mp4", nil))

	dir := t.TempDir()
	dst := filepath.Join(dir, "b.mp4")
	require.NoError(t, os.WriteFile(dst, []byte("x"), 0o644))
	dstInfo, err := os.Lstat(dst)
	require.NoError(t, err)
	assert.False(t, isCaseOnlySelfAlias(afero.NewMemMapFs(), filepath.Join(dir, "B.mp4"), dst, dstInfo))

	other := filepath.Join(dir, "other.mp4")
	require.NoError(t, os.WriteFile(other, []byte("y"), 0o644))
	otherInfo, err := os.Lstat(other)
	require.NoError(t, err)
	assert.False(t, isCaseOnlySelfAlias(&hookLstaterFS{hookFS: hookFS{Fs: fs}, onLstat: func(string) (os.FileInfo, bool, error) { return otherInfo, true, nil }}, "/a/B.mp4", "/a/b.mp4", dstInfo))

	require.NoError(t, fs.MkdirAll("/hl", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/hl/ABC-123.mp4", []byte("x"), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/hl/abc-123.mp4", []byte("x"), 0o644))
	assert.False(t, isCaseOnlySelfAlias(&hookLstaterFS{hookFS: hookFS{Fs: fs}, onLstat: func(string) (os.FileInfo, bool, error) { return dstInfo, true, nil }}, "/hl/ABC-123.mp4", "/hl/abc-123.mp4", dstInfo))

	require.NoError(t, fs.MkdirAll("/single/Sub", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/single/Sub/ABC-123.mp4", []byte("x"), 0o644))
	assert.True(t, isCaseOnlySelfAlias(&hookLstaterFS{hookFS: hookFS{Fs: fs}, onLstat: func(string) (os.FileInfo, bool, error) { return dstInfo, true, nil }}, "/single/Sub/ABC-123.mp4", "/single/sub/abc-123.mp4", dstInfo))

	failReadDir := &hookFS{Fs: fs, onOpen: func(string) (afero.File, error) { return nil, errors.New("readdir failed") }}
	assert.False(t, isCaseOnlySelfAlias(&hookLstaterFS{hookFS: hookFS{Fs: failReadDir}, onLstat: func(string) (os.FileInfo, bool, error) { return dstInfo, true, nil }}, "/single/Sub/ABC-123.mp4", "/single/sub/abc-123.mp4", dstInfo))
}

func TestRevertPrimaryFileFS_CaseOnlyRenameAndDanglingSymlink(t *testing.T) {
	ctx := context.Background()

	t.Run("dangling symlink at original path fails with destination conflict", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX symlink test")
		}
		dir := t.TempDir()
		srcDir := filepath.Join(dir, "src")
		dstDir := filepath.Join(dir, "dst")
		require.NoError(t, os.MkdirAll(srcDir, 0o755))
		require.NoError(t, os.MkdirAll(dstDir, 0o755))

		origPath := filepath.Join(srcDir, "ABC-123.mp4")
		newPath := filepath.Join(dstDir, "ABC-123.mp4")
		require.NoError(t, os.WriteFile(newPath, []byte("video"), 0o644))
		require.NoError(t, os.Symlink(filepath.Join(dir, "missing-target"), origPath))

		repo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
		repo.EXPECT().UpdateRevertStatus(mock.Anything, uint(1), models.RevertStatusFailed).Return(nil)
		op := &models.BatchFileOperation{
			ID:            1,
			MovieID:       "ABC-123",
			OriginalPath:  origPath,
			NewPath:       newPath,
			OperationType: models.OperationTypeMove,
			RevertStatus:  models.RevertStatusApplied,
		}

		res, err := revertPrimaryFileFS(ctx, afero.NewOsFs(), repo, op, func(string, string) {})
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, models.RevertReasonDestinationConflict, res.Reason)
		linkInfo, lerr := os.Lstat(origPath)
		require.NoError(t, lerr)
		assert.NotZero(t, linkInfo.Mode()&os.ModeSymlink)
	})

	t.Run("InPlaceRenamed file conflict and mkdir failure roll back directory rename", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		curDir := "/lib/organized"
		origDir := "/lib/original"
		require.NoError(t, fs.MkdirAll(curDir, 0o755))
		require.NoError(t, afero.WriteFile(fs, filepath.Join(curDir, "organized.mkv"), []byte("new"), 0o644))
		require.NoError(t, afero.WriteFile(fs, filepath.Join(curDir, "original.mkv"), []byte("existing"), 0o644))

		repo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
		repo.EXPECT().UpdateRevertStatus(mock.Anything, uint(4), models.RevertStatusFailed).Return(nil)
		op := &models.BatchFileOperation{
			ID:              4,
			MovieID:         "INP-1",
			OriginalPath:    filepath.Join(origDir, "original.mkv"),
			NewPath:         filepath.Join(curDir, "organized.mkv"),
			OperationType:   models.OperationTypeMove,
			InPlaceRenamed:  true,
			OriginalDirPath: origDir,
			RevertStatus:    models.RevertStatusApplied,
		}

		res, err := revertPrimaryFileFS(ctx, fs, repo, op, func(string, string) {})
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, models.RevertReasonDestinationConflict, res.Reason)
		_, statErr := fs.Stat(filepath.Join(curDir, "organized.mkv"))
		assert.NoError(t, statErr)

		base2 := afero.NewMemMapFs()
		fs2 := &hookFS{Fs: base2, onMkdirAll: func(path string, perm os.FileMode) error {
			if filepath.Clean(path) == filepath.Clean(origDir) {
				return errors.New("mkdir failed")
			}
			return base2.MkdirAll(path, perm)
		}}
		require.NoError(t, fs2.Fs.MkdirAll(curDir, 0o755))
		require.NoError(t, afero.WriteFile(fs2.Fs, filepath.Join(curDir, "organized.mkv"), []byte("new"), 0o644))
		repo2 := mocks.NewMockBatchFileOperationRepositoryInterface(t)
		repo2.EXPECT().UpdateRevertStatus(mock.Anything, uint(5), models.RevertStatusFailed).Return(nil)
		op2 := *op
		op2.ID = 5
		res, err = revertPrimaryFileFS(ctx, fs2, repo2, &op2, func(string, string) {})
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, models.RevertReasonUnexpectedPathState, res.Reason)
		_, statErr = fs2.Fs.Stat(filepath.Join(curDir, "organized.mkv"))
		assert.NoError(t, statErr)

		base3 := afero.NewMemMapFs()
		require.NoError(t, base3.MkdirAll(curDir, 0o755))
		require.NoError(t, afero.WriteFile(base3, filepath.Join(curDir, "organized.mkv"), []byte("new"), 0o644))
		failFirst := filepath.Join(origDir, "organized.mkv")
		failSecond := origDir
		fs3 := &hookFS{Fs: base3, onRename: func(oldname, newname string) error {
			cleanOld := filepath.Clean(oldname)
			if cleanOld == filepath.Clean(failFirst) || cleanOld == filepath.Clean(failSecond) {
				return errors.New("rename failed")
			}
			return base3.Rename(oldname, newname)
		}}
		repo3 := mocks.NewMockBatchFileOperationRepositoryInterface(t)
		repo3.EXPECT().UpdateRevertStatus(mock.Anything, uint(6), models.RevertStatusFailed).Return(nil)
		op3 := *op
		op3.ID = 6
		res, err = revertPrimaryFileFS(ctx, fs3, repo3, &op3, func(string, string) {})
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, models.RevertReasonUnexpectedPathState, res.Reason)
	})
}

func TestRevertFile_MissingPrimaryReplacementCleansArtifactsMovesSubtitlesAndRestoresNFO(t *testing.T) {
	ctx := context.Background()

	t.Run("in-place renamed missing primary combines NFO warning and does not remap cleanup dir", func(t *testing.T) {
		baseFS := afero.NewMemMapFs()
		curDir := "/lib/renamed"
		origDir := "/lib/original"
		newVideo := filepath.Join(curDir, "ABC-200.mp4")
		origVideo := filepath.Join(origDir, "orig.mp4")
		generatedPoster := filepath.Join(curDir, "poster.jpg")
		primaryBackup := newVideo + ".dlbak.f1e2d3c4"
		blockedNFO := filepath.Join(origDir, "ABC-200.nfo")

		require.NoError(t, baseFS.MkdirAll(curDir, 0o755))
		require.NoError(t, afero.WriteFile(baseFS, primaryBackup, []byte("prior-video"), 0o644))
		require.NoError(t, afero.WriteFile(baseFS, generatedPoster, []byte("generated-poster"), 0o644))
		fs := &hookFS{Fs: baseFS, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if filepath.Clean(name) == filepath.Clean(blockedNFO) && flag&(os.O_WRONLY|os.O_CREATE|os.O_TRUNC|os.O_RDWR) != 0 {
				return nil, errors.New("write denied")
			}
			return baseFS.OpenFile(name, flag, perm)
		}}

		ledger := models.GeneratedFilesJSON{
			Delete: []string{generatedPoster},
			Replacements: []models.ReplacementEntry{
				{Destination: newVideo, Backup: primaryBackup},
			},
		}
		op := &models.BatchFileOperation{
			ID:              11,
			BatchJobID:      "job-partial-2",
			MovieID:         "ABC-200",
			OriginalPath:    origVideo,
			NewPath:         newVideo,
			OperationType:   models.OperationTypeMove,
			InPlaceRenamed:  true,
			OriginalDirPath: origDir,
			NFOPath:         blockedNFO,
			NFOSnapshot:     "<movie/>",
			GeneratedFiles:  models.MarshalLedgerJSON(ledger),
			RevertStatus:    models.RevertStatusApplied,
		}

		store := newPermissionContractStore(t)
		require.NoError(t, store.repo.Create(ctx, op))

		res, err := NewReverter(fs, store.repo).revertFile(ctx, op)
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, models.RevertOutcomeReverted, res.Outcome)
		assert.Contains(t, res.Error, "installed primary was missing")
		assert.Contains(t, res.Error, "NFO restore failed")

		_, posterErr := fs.Stat(generatedPoster)
		assert.True(t, os.IsNotExist(posterErr))
	})
}

type stubRevertJobRepo struct {
	database.JobRepositoryInterface
	latest           *models.Job
	firstErr         error
	findErr          error
	secondErr        error
	staleUpdateCount int
	returnNil        bool
	cancelOnFind     context.CancelFunc
	updateCalls      int
}

func (r *stubRevertJobRepo) Update(_ context.Context, job *models.Job) error {
	r.updateCalls++
	if r.staleUpdateCount > 0 {
		r.staleUpdateCount--
		return database.ErrStaleEnvelopeGeneration
	}
	switch r.updateCalls {
	case 1:
		if r.firstErr != nil {
			return r.firstErr
		}
	case 2:
		if r.secondErr != nil {
			return r.secondErr
		}
	}
	if r.latest != nil {
		*r.latest = *job
	}
	return nil
}

func (r *stubRevertJobRepo) FindByID(_ context.Context, _ string) (*models.Job, error) {
	if r.cancelOnFind != nil {
		r.cancelOnFind()
		r.cancelOnFind = nil
	}
	if r.findErr != nil {
		return nil, r.findErr
	}
	if r.returnNil || r.latest == nil {
		return nil, nil
	}
	latest := *r.latest
	return &latest, nil
}

type stubRevertOpCountRepo struct {
	database.BatchFileOperationRepositoryInterface
	appliedCount int64
	appliedErr   error
	failedCount  int64
	failedErr    error
}

func (r *stubRevertOpCountRepo) CountByBatchJobIDAndRevertStatus(_ context.Context, _ string, status models.RevertStatusEnum) (int64, error) {
	switch status {
	case models.RevertStatusApplied:
		return r.appliedCount, r.appliedErr
	case models.RevertStatusFailed:
		return r.failedCount, r.failedErr
	default:
		return 0, nil
	}
}

func TestPersistRevertedStatusStopsWhenContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	repo := &stubRevertJobRepo{
		firstErr:     database.ErrStaleEnvelopeGeneration,
		latest:       &models.Job{ID: "revert-context", EnvelopeGeneration: 3},
		cancelOnFind: cancel,
	}

	err := PersistRevertedStatus(ctx, repo, &models.Job{ID: "revert-context", Status: models.JobStatusReverted})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, repo.updateCalls)
}

func TestPersistRevertedStatusBranches(t *testing.T) {
	t.Run("non-stale failure", func(t *testing.T) {
		errWant := errors.New("write failed")
		repo := &stubRevertJobRepo{firstErr: errWant}
		require.ErrorIs(t, PersistRevertedStatus(context.Background(), repo, &models.Job{ID: "error"}), errWant)
		require.Equal(t, 1, repo.updateCalls)
	})
	t.Run("reload failure", func(t *testing.T) {
		errWant := errors.New("reload failed")
		repo := &stubRevertJobRepo{firstErr: database.ErrStaleEnvelopeGeneration, findErr: errWant}
		require.ErrorIs(t, PersistRevertedStatus(context.Background(), repo, &models.Job{ID: "reload-error"}), errWant)
	})
	t.Run("missing reload", func(t *testing.T) {
		repo := &stubRevertJobRepo{firstErr: database.ErrStaleEnvelopeGeneration, returnNil: true}
		require.ErrorIs(t, PersistRevertedStatus(context.Background(), repo, &models.Job{ID: "missing"}), database.ErrNotFound)
	})
}

func TestMarkJobReverted(t *testing.T) {
	repo := &stubRevertJobRepo{latest: &models.Job{ID: "job-1", Status: models.JobStatusOrganized}}
	job := &models.Job{ID: "job-1", Status: models.JobStatusOrganized}

	require.NoError(t, MarkJobReverted(context.Background(), repo, job))
	assert.Equal(t, models.JobStatusReverted, job.Status)
	require.NotNil(t, job.RevertedAt)
	assert.Equal(t, models.JobStatusReverted, repo.latest.Status)
	assert.Equal(t, job.RevertedAt, repo.latest.RevertedAt)
}

func TestHasPendingRevertOperations(t *testing.T) {
	ctx := context.Background()

	t.Run("none pending", func(t *testing.T) {
		has, err := HasPendingRevertOperations(ctx, &stubRevertOpCountRepo{}, "job-1")
		require.NoError(t, err)
		assert.False(t, has)
	})
	t.Run("applied count error", func(t *testing.T) {
		wantErr := errors.New("applied count failed")
		_, err := HasPendingRevertOperations(ctx, &stubRevertOpCountRepo{appliedErr: wantErr}, "job-1")
		require.ErrorIs(t, err, wantErr)
	})
	t.Run("failed count error", func(t *testing.T) {
		wantErr := errors.New("failed count failed")
		_, err := HasPendingRevertOperations(ctx, &stubRevertOpCountRepo{failedErr: wantErr}, "job-1")
		require.ErrorIs(t, err, wantErr)
	})
}

func newW34FailJournalTxRepo(base *p3OpRepo, failAt int, err error, fs afero.Fs, dest string, foreign []byte) *hookJournalRepo {
	calls := 0
	return &hookJournalRepo{
		BatchFileOperationRepositoryInterface: base,
		onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
			calls++
			if calls == failAt {
				if fs != nil && dest != "" {
					if werr := afero.WriteFile(fs, dest, foreign, 0o600); werr != nil {
						return werr
					}
				}
				return err
			}
			return base.UpdateJournalInTx(ctx, id, fn)
		},
	}
}

func newW34QuarantineUnlinkWedge(base afero.Fs, backup, dest string, foreign []byte, err error) *hookFS {
	return &hookFS{
		Fs: base,
		onRemove: func(name string) error {
			norm := strings.ReplaceAll(name, "\\", "/")
			if norm == backup || strings.HasPrefix(norm, backup+backupQuarantineSuffix) {
				if norm != backup {
					if info, serr := base.Stat(name); serr != nil || info.Size() == 0 {
						return base.Remove(name)
					}
				}
				if dest != "" {
					_ = afero.WriteFile(base, dest, foreign, 0o600)
				}
				return err
			}
			return base.Remove(name)
		},
	}
}

func newW34QuarantineMoveWedge(base afero.Fs, backup, dest string, foreign []byte, err error) *hookFS {
	return &hookFS{
		Fs: base,
		onRename: func(oldname, newname string) error {
			norm := strings.ReplaceAll(newname, "\\", "/")
			if strings.HasPrefix(norm, backup+backupQuarantineSuffix) {
				if dest != "" {
					_ = afero.WriteFile(base, dest, foreign, 0o600)
				}
				return err
			}
			return base.Rename(oldname, newname)
		},
	}
}

func TestSweepW34_UndoRestoreRefusedAfterForeignDestSwap(t *testing.T) {
	base := afero.NewMemMapFs()
	ctx := context.Background()
	dir := "/out/W34-UNDO"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(dir, 0o755))
	writeSweepFile(t, base, backup, "old", time.Hour)
	baseRepo := newP3OpRepo()
	op := journalRow(t, baseRepo, "job-w34", "W34-UNDO", dest, backup, 1, models.RevertStatusApplied)

	readErr := errors.New("w34 journal read wedged")
	repo := newW34FailJournalTxRepo(baseRepo, 2, readErr, base, dest, []byte("w34 foreign swap-victim"))
	w32ScriptRestoredDestSeam(t, true, false)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	healed, err := NewReplacementSweeper(base, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, healed, "the refused undo heals nothing")

	require.Equal(t, "w34 foreign swap-victim", string(mustRead2(t, base, dest)),
		"the identity-bound undo NEVER deletes the foreign occupant (pre-wave-34 the pathname unlink removed it)")
	require.Equal(t, "old", string(mustRead2(t, base, backup)), "the backup stays for the retry")
	row, rerr := baseRepo.FindByID(ctx, op.ID)
	require.NoError(t, rerr)
	require.Len(t, w25JournalEntries(t, baseRepo, op.ID), 1, "the journal entry stays live")
	require.NotEqual(t, models.RevertStatusReverted, row.RevertStatus)

	out := logs.String()
	require.Contains(t, out, "restore undo REFUSED", "the refusal names itself")
	require.Contains(t, out, "journal entry left live")
}

func TestSweepW34_MarkerFailureUndoRefusedAfterDestDivergence(t *testing.T) {
	base := afero.NewMemMapFs()
	ctx := context.Background()
	dir := "/out/W34-MARK"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexB
	require.NoError(t, base.MkdirAll(dir, 0o755))
	writeSweepFile(t, base, backup, "old", time.Hour)
	baseRepo := newP3OpRepo()
	op := journalRow(t, baseRepo, "job-w34", "W34-MARK", dest, backup, 1, models.RevertStatusApplied)

	markErr := errors.New("w34 marker persist wedged")
	repo := &w18TxFailRepo{p3OpRepo: baseRepo, fail: map[int]error{3: markErr}}
	removeErr := errors.New("w34 quarantine unlink wedged")
	fs := newW34QuarantineUnlinkWedge(base, backup, dest, []byte("w34 dest plant"), removeErr)
	w32ScriptRestoredDestSeam(t, true, true, false)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, healed)

	require.Equal(t, "w34 dest plant", string(mustRead2(t, base, dest)),
		"the diverged destination is retained — the undo never unlinks a foreign object")
	require.Equal(t, "old", string(mustRead2(t, base, backup)),
		"the wedged quarantine unlink compensated the verified object back onto the journaled name")
	entries := w25JournalEntries(t, baseRepo, op.ID)
	require.Len(t, entries, 1)
	require.False(t, entries[0].RestorePending, "the failed marker persist leaves the entry armed")

	out := logs.String()
	require.Contains(t, out, "failed to retain cleanup marker", "the persistence failure still surfaces")
	require.Contains(t, out, "restore undo REFUSED")
}

func TestSweepW34_ConsumptionFailureUndoRefusedAfterDestDivergence(t *testing.T) {
	base := afero.NewMemMapFs()
	ctx := context.Background()
	dir := "/out/W34-CONSUME"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(dir, 0o755))
	writeSweepFile(t, base, backup, "old", time.Hour)
	baseRepo := newP3OpRepo()
	op := journalRow(t, baseRepo, "job-w34", "W34-CONSUME", dest, backup, 1, models.RevertStatusApplied)

	consumeErr := errors.New("w34 consumption transaction wedged")
	repo := &w18TxFailRepo{p3OpRepo: baseRepo, fail: map[int]error{3: consumeErr}}
	w32ScriptRestoredDestSeam(t, true, true, false)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	healed, err := NewReplacementSweeper(base, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, healed)

	require.Equal(t, "old", string(mustRead2(t, base, dest)),
		"the restored destination is retained — the pathname unlink never ran against a diverged identity")
	require.Equal(t, "old", string(mustRead2(t, base, backup)),
		"the SUCCEEDED re-arm already re-established the backup before the refused undo")
	entries := w25JournalEntries(t, baseRepo, op.ID)
	require.Len(t, entries, 1)
	require.False(t, entries[0].RestorePending, "no marker: the entry stays armed for the retry")

	out := logs.String()
	require.Contains(t, out, consumeErr.Error())
	require.Contains(t, out, "restore undo REFUSED")
	require.Contains(t, out, "re-armed backup retained")
}

func TestRestoreReplacementJournalW34_UndoRetainsForeignDestAfterSwap(t *testing.T) {
	base := afero.NewMemMapFs()
	dest, backup := newW27ArmedReplacement(t, base, "W34-RV-SWAP")
	removeErr := errors.New("w34 backup remove wedged")
	fs := newW34QuarantineUnlinkWedge(base, backup, dest, []byte("w34 foreign dest"), removeErr)
	repo := newP3OpRepo()
	op := w27CreateArmedReplacementRow(t, repo, dest, backup)
	markerErr := errors.New("w34 marker update transient")
	failingRepo := &failingUpdateRepo{p3OpRepo: repo, updateErr: markerErr}
	w32ScriptRestoredDestSeam(t, true, true, false)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	restored, err := NewReverter(fs, failingRepo).restoreReplacementJournal(context.Background(), op)
	require.ErrorIs(t, err, removeErr)
	require.True(t, restored[dest])
	require.Equal(t, "w34 foreign dest", string(mustRead2(t, base, dest)),
		"the foreign occupant survives — the undo is bound to the published identity, not the pre-copy Lstat")
	require.Equal(t, "old", string(mustRead2(t, base, backup)),
		"the verified object is back at the journaled name for the retry")

	row, ferr := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, ferr)
	gf, gerr := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, gerr)
	require.Len(t, gf.Replacements, 1, "the entry stays armed")
	require.False(t, gf.Replacements[0].RestorePending)

	out := logs.String()
	require.Contains(t, out, "cleanup marker persistence failed")
	require.Contains(t, out, "no longer names the published restore object")
	require.NotContains(t, out, "restore undone, will retry", "no undo ran against the foreign occupant")
}

func TestRestoreReplacementJournalW34_UndoRunsWhenDestStillOurs(t *testing.T) {
	base := afero.NewMemMapFs()
	dest, backup := newW27ArmedReplacement(t, base, "W34-RV-UNDO")
	removeErr := errors.New("w34 backup remove wedged")
	fs := newW34QuarantineUnlinkWedge(base, backup, "", nil, removeErr)
	repo := newP3OpRepo()
	op := w27CreateArmedReplacementRow(t, repo, dest, backup)
	failingRepo := &failingUpdateRepo{p3OpRepo: repo, updateErr: errors.New("w34 marker update transient")}
	w32ScriptRestoredDestSeam(t, true, true, true)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	_, err := NewReverter(fs, failingRepo).restoreReplacementJournal(context.Background(), op)
	require.ErrorIs(t, err, removeErr)
	exists, eerr := afero.Exists(base, dest)
	require.NoError(t, eerr)
	require.False(t, exists, "an identity-matched undo reproduces the proven-absent pre-restore state")
	require.Equal(t, "old", string(mustRead2(t, base, backup)), "the backup survives for the retry")
	require.Contains(t, logs.String(), "restore undone, will retry")
}

func TestRestoreReplacementJournalW34_PendingLegNeverDeletesForeignOccupant(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/W34-RV-PEND/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll("/out/W34-RV-PEND", 0o755))
	writeSweepFile(t, base, backup, "certified-old", time.Hour)
	repo := newP3OpRepo()
	op := &models.BatchFileOperation{
		BatchJobID: "job-w34", MovieID: "W34-RV-PEND", OriginalPath: "/src/w34-rv-pend.mkv",
		OperationType: models.OperationTypeUpdate,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Replacements: []models.ReplacementEntry{{
				Destination: dest, Backup: backup, DestSeq: 1,
				Installed: true, RestorePending: true,
			}},
		}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(context.Background(), op))

	moveErr := errors.New("w34 quarantine move wedged")
	fs := newW34QuarantineMoveWedge(base, backup, dest, []byte("w34 foreign create"), moveErr)
	markerErr := errors.New("w34 marker update transient")
	failingRepo := &failingUpdateRepo{p3OpRepo: repo, updateErr: markerErr}

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	_, err := NewReverter(fs, failingRepo).restoreReplacementJournal(context.Background(), op)
	require.ErrorIs(t, err, moveErr)
	require.Equal(t, "w34 foreign create", string(mustRead2(t, base, dest)),
		"the foreign create survives — a pending leg never published this pass, so nothing licenses an unlink")
	require.Equal(t, "certified-old", string(mustRead2(t, base, backup)),
		"the wedged quarantine move never relocated the backup")
	row, ferr := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, ferr)
	require.True(t, journalEntryRestorePending(row, sweepSlash(backup)),
		"the durable pending entry is unchanged (the marker persistence failed)")

	out := logs.String()
	require.Contains(t, out, "this pending leg published nothing")
	require.NotContains(t, out, "restore undone, will retry")
}

func TestOpSweepRootsW34(t *testing.T) {
	op := &models.BatchFileOperation{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
		Roots: []string{"/media/a", "", "/media/a/"},
		Replacements: []models.ReplacementEntry{
			{Destination: "/media/b/poster.jpg", Backup: "/media/b/poster.jpg.dlbak." + p3HexA},
			{Destination: "/media/a/fanart.jpg", Backup: "/media/a/fanart.jpg.dlbak." + p3HexB},
		},
	})}
	require.Equal(t, []string{"/media/a", "/media/b"}, opSweepRoots(op),
		"roots ∪ replacement destination directories, cleaned and deduped")

	require.Nil(t, opSweepRoots(&models.BatchFileOperation{GeneratedFiles: `{"replacements":broken`}),
		"an unparseable ledger contributes nothing (the destination collection skips it too)")
	require.Nil(t, opSweepRoots(&models.BatchFileOperation{}), "no ledger, no roots")
}

func TestSweepJournaledDestinationsW34_SeamLegs(t *testing.T) {
	ctx := context.Background()

	t.Run("roots receive the unioned dirs and their failure surfaces", func(t *testing.T) {
		dest := "/out/W34-SEAM/poster.jpg"
		backup := dest + ".dlbak." + p3HexA
		ops := []models.BatchFileOperation{
			{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
				Roots:        []string{"/out/W34-ROOTA"},
				Replacements: []models.ReplacementEntry{{Destination: dest, Backup: backup, DestSeq: 1}},
			})},
			{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
				Roots: []string{"/out/W34-ROOTA", "/out/W34-ROOTB"},
			})},
		}
		var gotDests, gotRoots []string
		rootsErr := errors.New("w34 roots wedged")
		prevD, prevR := reverterSweepDestinations, reverterSweepRoots
		reverterSweepDestinations = func(context.Context, *ReplacementSweeper, []string) (int, error) {
			gotDests = []string{dest}
			return 0, nil
		}
		reverterSweepRoots = func(_ context.Context, _ *ReplacementSweeper, dirs []string) (int, error) {
			gotRoots = append([]string(nil), dirs...)
			return 0, rootsErr
		}
		t.Cleanup(func() { reverterSweepDestinations, reverterSweepRoots = prevD, prevR })

		var logs bytes.Buffer
		restoreLog := logging.SetOutput(&logs)
		defer restoreLog()

		r := &Reverter{sweeper: &ReplacementSweeper{}}
		r.sweepJournaledDestinations(ctx, ops)
		require.Equal(t, []string{dest}, gotDests, "the destination set is exactly the journaled one (unchanged)")
		require.ElementsMatch(t, []string{"/out/W34-ROOTA", "/out/W34-ROOTB", "/out/W34-SEAM"}, gotRoots,
			"the roots seam receives roots ∪ replacement dirs, deduped across ops")
		require.Contains(t, logs.String(), "pre-revert replacement sweep failed: "+rootsErr.Error()+" (continuing with revert)")
	})

}

func newNFORestoreMutationProbe() (*hookFS, *[]string, *[]string) {
	base := afero.NewMemMapFs()
	var mkdirs, writes []string
	return &hookFS{
		Fs: base,
		onMkdirAll: func(p string, m os.FileMode) error {
			mkdirs = append(mkdirs, p)
			return base.MkdirAll(p, m)
		},
		onOpenFile: func(p string, flag int, m os.FileMode) (afero.File, error) {
			if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC) != 0 {
				writes = append(writes, p)
			}
			return base.OpenFile(p, flag, m)
		},
	}, &mkdirs, &writes
}

func TestNFONativeRestoreAbsoluteAndVirtualCompatibility(t *testing.T) {
	for _, hard := range []bool{false, true} {
		for _, dir := range []string{t.TempDir(), "relative-nfo", filepath.Join(string(filepath.Separator), "virtual-nfo")} {
			t.Run(dir+map[bool]string{false: "/soft", true: "/hard"}[hard], func(t *testing.T) {
				fs, _, writes := newNFORestoreMutationProbe()
				nfoPath := filepath.Join(dir, "movie.nfo")
				op := &models.BatchFileOperation{OriginalPath: filepath.Join(dir, "movie.mp4"), NFOPath: nfoPath, NFOSnapshot: "saved"}
				warning, result := restoreNFOFS(t.Context(), fs, nil, op, hard)
				require.Empty(t, warning)
				require.Nil(t, result)
				wantDir, err := fsutil.CanonicalizePath(dir)
				require.NoError(t, err)
				want := fsutil.NormalizePath(filepath.Join(wantDir, "movie.nfo"))
				if filepath.IsAbs(dir) {
					want = filepath.Join(filepath.Clean(dir), "movie.nfo")
				}
				require.Equal(t, []string{want}, *writes)
				data, err := afero.ReadFile(fs, want)
				require.NoError(t, err)
				require.Equal(t, "saved", string(data))
			})
		}
	}
}

func TestRevertBatchNFORestoreFailureRetainsVideoAndCanRetry(t *testing.T) {
	ctx := context.Background()
	base := afero.NewMemMapFs()
	dir := filepath.Join(t.TempDir(), "library")
	require.NoError(t, base.MkdirAll(dir, 0755))
	videoPath := filepath.Join(dir, "RESTORE-001.mp4")
	nfoPath := filepath.Join(dir, "RESTORE-001.nfo")
	videoBytes := []byte("resident video: must never be moved or deleted by metadata Undo")
	currentNFO := []byte("<movie><title>Updated metadata</title></movie>")
	snapshot := "<movie>\r\n<title>Original &amp; retained</title>\r\n</movie>\r\n"
	require.NoError(t, afero.WriteFile(base, videoPath, videoBytes, 0644))
	require.NoError(t, afero.WriteFile(base, nfoPath, currentNFO, 0644))
	baseRepo := newP3OpRepo()
	var statuses []models.RevertStatusEnum
	repo := &hookJournalRepo{
		BatchFileOperationRepositoryInterface: baseRepo,
		onUpdateRevertStatus: func(ctx context.Context, id uint, status models.RevertStatusEnum) error {
			statuses = append(statuses, status)
			return baseRepo.UpdateRevertStatus(ctx, id, status)
		},
	}
	retainUndo := true
	op := &models.BatchFileOperation{
		BatchJobID:     "nfo-restore-retry",
		MovieID:        "RESTORE-001",
		OriginalPath:   videoPath,
		NewPath:        videoPath,
		OperationType:  models.OperationTypeUpdate,
		NFOSnapshot:    snapshot,
		NFOPath:        nfoPath,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{UndoRetention: &retainUndo, Roots: []string{dir}}),
		RevertStatus:   models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))
	reject := true
	writeAttempts := 0
	fs := &hookFS{
		Fs: base,
		onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if filepath.Clean(name) == nfoPath && flag&(os.O_WRONLY|os.O_RDWR) != 0 {
				writeAttempts++
				if reject {
					return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrPermission}
				}
			}
			return base.OpenFile(name, flag, perm)
		},
	}
	reverter := NewReverter(fs, repo)

	result, err := reverter.RevertBatch(ctx, op.BatchJobID)
	require.NoError(t, err, "the batch reports a per-file restore failure rather than a batch lookup error")
	require.NotNil(t, result)
	require.Equal(t, 1, result.Total)
	require.Zero(t, result.Succeeded)
	require.Zero(t, result.Skipped)
	require.Equal(t, 1, result.Failed)
	require.Len(t, result.Outcomes, 1)
	require.Equal(t, op.ID, result.Outcomes[0].OperationID)
	require.Equal(t, models.RevertOutcomeFailed, result.Outcomes[0].Outcome)
	require.Equal(t, models.RevertReasonNFORestoreFailed, result.Outcomes[0].Reason)
	require.Contains(t, result.Outcomes[0].Error, "failed to restore NFO")
	require.Equal(t, 1, writeAttempts)
	require.Equal(t, []models.RevertStatusEnum{models.RevertStatusFailed}, statuses, "a failed restore must never mark the operation reverted")
	row, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.Equal(t, models.RevertStatusFailed, row.RevertStatus)
	require.Equal(t, snapshot, row.NFOSnapshot)
	require.Equal(t, nfoPath, row.NFOPath)
	ledger, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.True(t, ledger.UndoStarted, "the failed attempt must keep publication fenced while Undo remains retryable")
	for path, want := range map[string][]byte{videoPath: videoBytes, nfoPath: currentNFO} {
		got, err := afero.ReadFile(base, path)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}

	reject = false
	result, err = reverter.RevertBatch(ctx, op.BatchJobID)
	require.NoError(t, err)
	require.Equal(t, 1, result.Total)
	require.Equal(t, 1, result.Succeeded)
	require.Zero(t, result.Failed)
	require.Zero(t, result.Skipped)
	require.Len(t, result.Outcomes, 1)
	require.Equal(t, models.RevertOutcomeReverted, result.Outcomes[0].Outcome)
	require.Empty(t, result.Outcomes[0].Reason)
	require.Empty(t, result.Outcomes[0].Error)
	require.Equal(t, 2, writeAttempts)
	require.Equal(t, []models.RevertStatusEnum{models.RevertStatusFailed, models.RevertStatusReverted}, statuses)
	row, err = repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.Equal(t, models.RevertStatusReverted, row.RevertStatus)
	for path, want := range map[string][]byte{videoPath: videoBytes, nfoPath: []byte(snapshot)} {
		got, err := afero.ReadFile(base, path)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
}

func w31SwapRestoredDestSeam(t *testing.T, answer bool) {
	t.Helper()
	prev := restoredDestStillOurs
	restoredDestStillOurs = func(afero.Fs, string, restoredDestIdentity) bool { return answer }
	t.Cleanup(func() { restoredDestStillOurs = prev })
}

func TestRestoredDestIdentityW31_UnitLegs(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/w31", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/w31/poster.jpg", []byte("restored bytes"), 0o644))
	info, err := lstatRestoreSource(fs, "/w31/poster.jpg")
	require.NoError(t, err)
	id := restoredDestIdentityFrom(info)

	require.False(t, restoredDestIdentityFrom(nil).known, "a nil publish answer carries no provable identity")
	require.True(t, id.known)
	require.True(t, destStillNamesRestoredObject(fs, "/w31/poster.jpg", restoredDestIdentity{}),
		"an unknown identity skips the check (documented virtual-leg residual)")
	require.True(t, destStillNamesRestoredObject(fs, "/w31/poster.jpg", id),
		"the untouched destination still names the published object")

	require.NoError(t, fs.Remove("/w31/poster.jpg"))
	require.NoError(t, afero.WriteFile(fs, "/w31/poster.jpg", []byte("restored bytes LONGER foreign plant"), 0o644))
	require.False(t, destStillNamesRestoredObject(fs, "/w31/poster.jpg", id),
		"a swapped (resized) destination object never matches")

	require.NoError(t, fs.Remove("/w31/poster.jpg"))
	require.False(t, destStillNamesRestoredObject(fs, "/w31/poster.jpg", id), "a deleted destination never matches")

	require.NoError(t, fs.Mkdir("/w31/poster.jpg", 0o755))
	require.False(t, destStillNamesRestoredObject(fs, "/w31/poster.jpg", id),
		"a directory occupant never names the published object")
}

func TestRestoredDestIdentityW31_OSIdentityLegs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("inode identity assertions are POSIX-shaped; Windows coverage runs through the size/mtime legs")
	}
	fs := afero.NewOsFs()
	dir := t.TempDir()
	dest := filepath.Join(dir, "poster.jpg")
	backup := dest + ".dlbak.0123456789abcdef"
	require.NoError(t, os.WriteFile(backup, []byte("original poster bytes"), 0o644))
	require.NoError(t, os.Chtimes(backup, fixedW31Time(), fixedW31Time()))

	id, err := copyRestoreBytesIdentityFacts(fs, backup, dest, nil)
	require.NoError(t, err)
	require.True(t, id.known, "the OsFs publish reports a proven destination identity")
	require.True(t, restoredDestStillOurs(fs, dest, id), "the untouched destination verifies")

	foreign := filepath.Join(dir, "foreign-plant.jpg")
	require.NoError(t, os.WriteFile(foreign, []byte("foreign poster bytes!!"), 0o644))
	require.NoError(t, os.Rename(foreign, dest))
	destInfo, lerr := os.Lstat(dest)
	require.NoError(t, lerr)
	require.NoError(t, os.Chtimes(dest, destInfo.ModTime(), id.info.ModTime()))
	require.False(t, restoredDestStillOurs(fs, dest, id),
		"a same-size re-mtimed foreign inode mismatches via dev/inode")

	id2, err := copyRestoreBytesIdentityFacts(fs, backup, dest, nil)
	require.NoError(t, err)
	require.NoError(t, os.Remove(dest))
	require.False(t, restoredDestStillOurs(fs, dest, id2), "a vanished destination never matches")

	id3, err := copyRestoreBytesIdentityFacts(fs, backup, dest, nil)
	require.NoError(t, err)
	require.NoError(t, os.Remove(dest))
	require.NoError(t, os.Symlink(filepath.Join(dir, "nowhere"), dest))
	require.False(t, restoredDestStillOurs(fs, dest, id3), "a symlink occupant never matches")
}

func fixedW31Time() (t time.Time) {
	return time.Date(2021, 2, 3, 4, 5, 6, 0, time.UTC)
}

func TestRestoreReplacementJournalW31_DestSwapRefusesRemovalAndConsumption(t *testing.T) {
	fs := afero.NewOsFs()
	repo := newP3OpRepo()
	op, dest, backup := w25ArmedOpInDir(t, fs, repo, t.TempDir(), "W31A", []byte("new poster"), []byte("original poster"), "stamped")

	w31SwapRestoredDestSeam(t, false)

	restored, err := NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
	require.Error(t, err)
	require.Contains(t, err.Error(), "no longer names the restored object")
	require.True(t, restored[dest], "the restored path stays protected from the delete-list cleanup")

	require.Equal(t, "original poster", string(mustRead2(t, fs, backup)),
		"the backup — the only remaining copy of the pre-replacement bytes — is retained")
	require.Equal(t, "original poster", string(mustRead2(t, fs, dest)), "the published restore is never removed")

	entries := w25JournalEntries(t, repo, op.ID)
	require.Len(t, entries, 1, "the journal entry was not consumed")
	require.False(t, entries[0].RestorePending,
		"no restore-pending marker: that marker certifies destination bytes that are unproven now")

	restoredDestStillOurs = destStillNamesRestoredObject
	restored2, err2 := NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
	require.NoError(t, err2)
	require.True(t, restored2[dest])
	exists, _ := afero.Exists(fs, backup)
	require.False(t, exists, "the retry consumed the backup with the entry")
	require.Empty(t, w25JournalEntries(t, repo, op.ID))
}

func TestSweepW31_DestSwapRefusesRemovalAndConsumption(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dest, backup := w25SweepCrashOp(t, fs, repo, "W31B", []byte("original bytes"), "stamped")

	w31SwapRestoredDestSeam(t, false)

	healed, err := NewReplacementSweeper(fs, repo).Sweep(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, healed, "the refusal heals nothing")

	require.Equal(t, "original bytes", string(mustRead2(t, fs, backup)), "the backup is retained")
	require.Equal(t, "original bytes", string(mustRead2(t, fs, dest)),
		"the published restore stays (nothing deletes the destination either)")

	entries := w25JournalEntries(t, repo, op.ID)
	require.Len(t, entries, 1, "the journal entry was not consumed")
	require.False(t, entries[0].RestorePending, "no durable restore-pending marker was persisted")

	restoredDestStillOurs = destStillNamesRestoredObject
	healed2, err2 := NewReplacementSweeper(fs, repo).Sweep(context.Background())
	require.NoError(t, err2)
	require.Equal(t, 0, healed2)
	require.Equal(t, "original bytes", string(mustRead2(t, fs, backup)))
	require.Len(t, w25JournalEntries(t, repo, op.ID), 1)
}

func TestRestoredDestIdentityW36_ContentQualifierLegs(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/w36i", 0o755))
	dest := "/w36i/poster.jpg"
	require.NoError(t, afero.WriteFile(base, dest, []byte("actual bytes"), 0o644))
	info, err := lstatRestoreSource(base, dest)
	require.NoError(t, err)

	id := restoredDestIdentityFromContent(info, sha256.Sum256([]byte("actual bytes")))
	require.True(t, id.known, "a MemMapFs publish stat still carries the (hashless) identity facts")
	require.True(t, id.hashed, "the published-bytes digest rides the identity")
	require.True(t, destStillNamesRestoredObject(base, dest, id),
		"the untouched destination verifies — content equal")

	other := restoredDestIdentityFromContent(info, sha256.Sum256([]byte("other bytes")))
	require.False(t, destStillNamesRestoredObject(base, dest, other),
		"content mismatch answers false — the inode/metadata equivalence is no longer enough")

	readErr := errors.New("w36 read wedged")
	readFailFS := &hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
		file, oerr := base.OpenFile(name, flag, perm)
		if oerr != nil {
			return nil, oerr
		}
		if name == dest && flag&os.O_WRONLY == 0 && flag&os.O_RDWR == 0 && flag&os.O_CREATE == 0 {
			return &hookFile{File: file, onRead: func([]byte) (int, error) { return 0, readErr }}, nil
		}
		return file, nil
	}}
	require.False(t, destStillNamesRestoredObject(readFailFS, dest, id),
		"a hash read failure answers false (fail closed)")
	require.False(t, destStillNamesRestoredObject(newW36DestOpenFailFS(base, dest, errors.New("w36 open wedged")), dest, id),
		"a hash open failure answers false (fail closed)")

	require.True(t, destStillNamesRestoredObject(base, dest, restoredDestIdentity{}),
		"the documented virtual-leg skip (no provable identity) is unchanged")
}

func newW35DestLstatFS(base afero.Fs, dest string, info os.FileInfo) *hookLstaterFS {
	return &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			if name == dest {
				return info, false, nil
			}
			if ls, ok := base.(afero.Lstater); ok {
				fi, _, err := ls.LstatIfPossible(name)
				return fi, false, err
			}
			fi, err := base.Stat(name)
			return fi, false, err
		},
	}
}

func TestRestoredDestQuarantineW35_SubstitutedDestRefusedForeignSurvives(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("dev/inode identity and rename-over semantics are POSIX-shaped")
	}
	base := afero.NewOsFs()
	tmp := t.TempDir()
	dest := tmp + "/poster.jpg"
	require.NoError(t, os.WriteFile(dest, []byte("restored bytes"), 0o640))
	pubInfo, err := os.Lstat(dest)
	require.NoError(t, err)
	id := restoredDestIdentityFrom(pubInfo)

	require.NoError(t, os.Remove(dest))
	require.NoError(t, os.WriteFile(dest, []byte("foreign plant — much longer than before"), 0o644))

	err = removeRestoredDestQuarantined(base, dest, "w35 unit", id)
	require.Error(t, err)
	require.Contains(t, err.Error(), "refused the undo unlink")
	require.Contains(t, err.Error(), "foreign bytes preserved")
	got, rerr := os.ReadFile(dest)
	require.NoError(t, rerr)
	require.Equal(t, "foreign plant — much longer than before", string(got),
		"the pre-wave-35 pathname unlink would have destroyed the foreign bytes")
	entries, derr := os.ReadDir(tmp)
	require.NoError(t, derr)
	require.Len(t, entries, 1, "nothing was quarantined or removed besides the refusal itself")
}

func TestRestoredDestQuarantineW35_SubstitutedDestContentMismatchRefused(t *testing.T) {
	base := afero.NewOsFs()
	tmp := t.TempDir()
	dest := tmp + "/poster.jpg"
	published := []byte("abcdefghij")
	require.NoError(t, os.WriteFile(dest, published, 0o640))
	pubInfo, err := os.Lstat(dest)
	require.NoError(t, err)
	id := restoredDestIdentityFromContent(pubInfo, sha256.Sum256(published))

	require.NoError(t, os.Remove(dest))
	require.NoError(t, os.WriteFile(dest, []byte("KLMNOPQRST"), 0o644))
	require.NoError(t, os.Chtimes(dest, pubInfo.ModTime(), pubInfo.ModTime()))

	err = removeRestoredDestQuarantined(base, dest, "w35 unit", id)
	require.Error(t, err)
	require.Contains(t, err.Error(), "refused the undo unlink of restored destination")
	require.Contains(t, err.Error(), "foreign bytes preserved")
	got, rerr := os.ReadFile(dest)
	require.NoError(t, rerr)
	require.Equal(t, "KLMNOPQRST", string(got), "the foreign plant survives the refused undo")
	entries, derr := os.ReadDir(tmp)
	require.NoError(t, derr)
	require.Len(t, entries, 1, "nothing was quarantined or removed besides the refusal itself")
}

func TestRestoredDestQuarantineW35_HashOpenFailureBindsNothing(t *testing.T) {
	base := afero.NewOsFs()
	tmp := t.TempDir()
	dest := tmp + "/poster.jpg"
	published := []byte("abcdefghij")
	require.NoError(t, os.WriteFile(dest, published, 0o640))
	pubInfo, err := os.Lstat(dest)
	require.NoError(t, err)
	id := restoredDestIdentityFromContent(pubInfo, sha256.Sum256(published))

	sentinel := errors.New("w36 dest open wedged")
	fs := newW36DestOpenFailFS(base, dest, sentinel)
	err = removeRestoredDestQuarantined(fs, dest, "w35 unit", id)
	require.Error(t, err)
	require.ErrorIs(t, err, sentinel)
	require.Contains(t, err.Error(), "cannot bind restored destination")
	require.Equal(t, "abcdefghij", string(mustRead2(t, base, dest)), "indeterminate content binds nothing")
	entries, derr := os.ReadDir(tmp)
	require.NoError(t, derr)
	require.Len(t, entries, 1, "nothing was claimed, moved, or removed")
}

func TestRestoredDestQuarantineW35_ContentBoundPlainUnlink(t *testing.T) {
	base := afero.NewOsFs()
	tmp := t.TempDir()
	dest := tmp + "/poster.jpg"
	published := []byte("restored bytes")
	require.NoError(t, os.WriteFile(dest, published, 0o640))
	pubInfo, err := os.Lstat(dest)
	require.NoError(t, err)
	id := restoredDestIdentityFromContent(pubInfo, sha256.Sum256(published))

	require.NoError(t, removeRestoredDestQuarantined(base, dest, "w35 unit", id))
	_, serr := os.Lstat(dest)
	require.ErrorIs(t, serr, os.ErrNotExist)
	entries, derr := os.ReadDir(tmp)
	require.NoError(t, derr)
	require.Empty(t, entries, "the quarantined verified object was unlinked")
}

func TestRestoredDestQuarantineW36_ContentMismatchAfterIdentityMatchRefused(t *testing.T) {
	base := afero.NewOsFs()
	tmp := t.TempDir()
	dest := tmp + "/poster.jpg"
	published := []byte("abcdefghij")
	require.NoError(t, os.WriteFile(dest, published, 0o640))
	pubInfo, err := os.Lstat(dest)
	require.NoError(t, err)
	id := restoredDestIdentityFromContent(pubInfo, sha256.Sum256(published))

	require.NoError(t, os.Remove(dest))
	require.NoError(t, os.WriteFile(dest, []byte("KLMNOPQRST"), 0o644))
	require.NoError(t, os.Chtimes(dest, pubInfo.ModTime(), pubInfo.ModTime()))
	fs := newW35DestLstatFS(base, dest, pubInfo)

	err = removeRestoredDestQuarantined(fs, dest, "w35 unit", id)
	require.Error(t, err)
	require.Contains(t, err.Error(), "occupant content no longer matches the published restore bytes")
	got, rerr := os.ReadFile(dest)
	require.NoError(t, rerr)
	require.Equal(t, "KLMNOPQRST", string(got), "the foreign plant survives the refused undo")
	entries, derr := os.ReadDir(tmp)
	require.NoError(t, derr)
	require.Len(t, entries, 1, "nothing was claimed, moved, or removed besides the refusal itself")
}

func newW36DestOpenFailFS(base afero.Fs, dest string, err error) *hookFS {
	return &hookFS{
		Fs: base,
		onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if name == dest && flag&os.O_WRONLY == 0 && flag&os.O_RDWR == 0 && flag&os.O_CREATE == 0 {
				return nil, err
			}
			return base.OpenFile(name, flag, perm)
		},
	}
}

func TestRestoredDestQuarantineW35_SubstitutionBeforeMoveRefusesAndPreserves(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("rename-over semantics are POSIX-shaped")
	}
	base := afero.NewOsFs()
	tmp := t.TempDir()
	dest := tmp + "/poster.jpg"
	require.NoError(t, os.WriteFile(dest, []byte("restored bytes"), 0o640))
	pubInfo, err := os.Lstat(dest)
	require.NoError(t, err)

	fs := newW26RenameHookFS(base, func() {
		require.NoError(t, os.Remove(dest))
		require.NoError(t, os.WriteFile(dest, []byte("foreign plant substituted before the move"), 0o644))
	}, nil)

	err = removeRestoredDestQuarantined(fs, dest, "w35 unit", restoredDestIdentityFrom(pubInfo))
	require.Error(t, err)
	var refused *BackupRemovalRefusedError
	require.ErrorAs(t, err, &refused,
		"typed proven-foreign refusal on every platform (the dev/inode vs metadata identity leg depends on whether the runner's filesystem reused the substituted inode)")
	require.Contains(t, refused.Reason, "the verified object")
	require.Contains(t, refused.Reason, "foreign bytes preserved")
	got, rerr := os.ReadFile(dest)
	require.NoError(t, rerr)
	require.Equal(t, "foreign plant substituted before the move", string(got),
		"the compensation put the plant back NO-REPLACE — foreign bytes kept")
	entries, derr := os.ReadDir(tmp)
	require.NoError(t, derr)
	require.Len(t, entries, 1, "the quarantine name is consumed by the compensation")
}

func TestRestoredDestQuarantineW35_KnownIdentityMetadataMismatchRefused(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/w35k", 0o755))
	dest := "/w35k/poster.jpg"
	require.NoError(t, afero.WriteFile(base, "/w35k/published", []byte("restored bytes"), 0o644))
	pubInfo, err := base.Stat("/w35k/published")
	require.NoError(t, err)
	id := restoredDestIdentityFrom(pubInfo)
	require.NoError(t, afero.WriteFile(base, dest, []byte("foreign plant — much longer"), 0o644))

	err = removeRestoredDestQuarantined(base, dest, "w35 unit", id)
	require.Error(t, err)
	require.Contains(t, err.Error(), "no longer matches the published restore object")
	require.Equal(t, "foreign plant — much longer", string(mustRead2(t, base, dest)),
		"the substituted occupant survives the refused undo")
	require.Empty(t, w26DirQuarNames(t, base, "/w35k"))
}

func TestRestoredDestQuarantineW35_GateLegsRemoveNothing(t *testing.T) {
	t.Run("absent destination is indeterminate", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, fs.MkdirAll("/w35g1", 0o755))
		err := removeRestoredDestQuarantined(fs, "/w35g1/never-existed", "w35 unit", restoredDestIdentity{})
		require.Error(t, err)
		require.Contains(t, err.Error(), "cannot bind restored destination")
	})

	t.Run("symlink occupant is refused untouched", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/w35g2", 0o755))
		dest := "/w35g2/poster.jpg"
		require.NoError(t, afero.WriteFile(base, dest, []byte("real bytes"), 0o644))
		linkRoot := t.TempDir()
		require.NoError(t, os.Symlink("nowhere", linkRoot+"/link"))
		linkInfo, lerr := os.Lstat(linkRoot + "/link")
		require.NoError(t, lerr)
		fs := newW35DestLstatFS(base, dest, linkInfo)

		err := removeRestoredDestQuarantined(fs, dest, "w35 unit", restoredDestIdentity{})
		require.Error(t, err)
		require.Contains(t, err.Error(), "no longer addresses the published regular file")
		require.Equal(t, "real bytes", string(mustRead2(t, base, dest)), "the occupant is untouched")
		require.Empty(t, w26DirQuarNames(t, base, "/w35g2"))
	})
}

func TestRestoreSourceW22_ExplicitSymlinkRefusedAndJournalRetained(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs elevated privilege on Windows")
	}

	root := t.TempDir()
	fs := afero.NewOsFs()
	dest := filepath.Join(root, "poster.jpg")
	backup := dest + ".dlbak." + p3HexA
	victim := filepath.Join(root, "victim.bin")
	require.NoError(t, os.WriteFile(dest, []byte("current"), 0o644))
	require.NoError(t, os.WriteFile(victim, []byte("protected"), 0o644))
	require.NoError(t, os.Symlink(victim, backup))

	repo := newP3OpRepo()
	op := journalRow(t, repo, "job-w22-explicit", "W22-EXPLICIT", dest, backup, 1, models.RevertStatusApplied)
	restored, err := NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
	var refused *RestoreSourceRefusedError
	require.ErrorAs(t, err, &refused)
	require.ErrorIs(t, err, ErrRestoreSourceRefused)
	require.Empty(t, restored)

	got, readErr := os.ReadFile(dest)
	require.NoError(t, readErr)
	require.Equal(t, "current", string(got))
	info, statErr := os.Lstat(backup)
	require.NoError(t, statErr)
	require.NotZero(t, info.Mode()&os.ModeSymlink)
	victimBytes, readErr := os.ReadFile(victim)
	require.NoError(t, readErr)
	require.Equal(t, "protected", string(victimBytes))

	row, findErr := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, findErr)
	gf, parseErr := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, parseErr)
	require.Len(t, gf.Replacements, 1, "refused restore leaves the entry armed")
}

func TestRestoreSourceW22_SweepSymlinkRefusedAndJournalRetained(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs elevated privilege on Windows")
	}

	root := t.TempDir()
	fs := afero.NewOsFs()
	dest := filepath.Join(root, "poster.jpg")
	backup := dest + ".dlbak." + p3HexB
	victim := filepath.Join(root, "victim.bin")
	require.NoError(t, os.WriteFile(victim, []byte("protected"), 0o644))
	require.NoError(t, os.Symlink(victim, backup))

	repo := newP3OpRepo()
	op := journalRow(t, repo, "job-w22-sweep", "W22-SWEEP", dest, backup, 1, models.RevertStatusApplied)
	healed, err := NewReplacementSweeper(fs, repo).Sweep(context.Background())
	require.NoError(t, err)
	require.Zero(t, healed)

	_, statErr := os.Stat(dest)
	require.ErrorIs(t, statErr, os.ErrNotExist)
	victimBytes, readErr := os.ReadFile(victim)
	require.NoError(t, readErr)
	require.Equal(t, "protected", string(victimBytes))
	info, statErr := os.Lstat(backup)
	require.NoError(t, statErr)
	require.NotZero(t, info.Mode()&os.ModeSymlink)

	row, findErr := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, findErr)
	gf, parseErr := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, parseErr)
	require.Len(t, gf.Replacements, 1, "sweep refusal leaves the entry armed")
}

func TestRestoreSourceW22_OsFsNoFollowFlagAndIdentityCheck(t *testing.T) {
	if restoreSourceNoFollow == 0 {
		t.Skip("target has no portable O_NOFOLLOW flag")
	}

	root := t.TempDir()
	backup := filepath.Join(root, "backup.bin")
	dest := filepath.Join(root, "dest.bin")
	require.NoError(t, os.WriteFile(backup, []byte("old"), 0o640))
	require.NoError(t, os.WriteFile(dest, []byte("current"), 0o644))
	base := afero.NewOsFs()
	flags := 0
	fs := &hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
		if name == backup {
			flags = flag
		}
		return base.OpenFile(name, flag, perm)
	}}
	require.NoError(t, copyRestoreBytes(fs, backup, dest))
	require.NotZero(t, flags&restoreSourceNoFollow)
	require.Equal(t, "old", string(mustRead2(t, fs, dest)))
}

func TestRestoreSourceW22_IdentitySwapRefused(t *testing.T) {
	root := t.TempDir()
	backup := filepath.Join(root, "backup.bin")
	replacement := filepath.Join(root, "replacement.bin")
	dest := filepath.Join(root, "dest.bin")
	require.NoError(t, os.WriteFile(backup, []byte("old"), 0o640))
	require.NoError(t, os.WriteFile(replacement, []byte("other"), 0o640))
	require.NoError(t, os.WriteFile(dest, []byte("current"), 0o644))

	base := afero.NewOsFs()
	sourceInfo, sourceStatErr := lstatRestoreSource(base, backup)
	require.NoError(t, sourceStatErr)
	if _, _, ok := restoreSourceIdentity(sourceInfo); !ok {
		t.Skip("filesystem does not expose a stable Dev/Ino identity")
	}

	swapped := false
	fs := &hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
		if name == backup && !swapped {
			swapped = true
			if err := base.Rename(backup, backup+".old"); err != nil {
				return nil, err
			}
			if err := base.Rename(replacement, backup); err != nil {
				return nil, err
			}
		}
		return base.OpenFile(name, flag, perm)
	}}

	err := copyRestoreBytes(fs, backup, dest)
	require.Error(t, err)
	require.ErrorIs(t, err, ErrRestoreSourceRefused)
	require.Equal(t, "current", string(mustRead2(t, fs, dest)))
	require.Equal(t, "other", string(mustRead2(t, fs, backup)))
	_, statErr := fs.Stat(dest + ".rstr.1")
	require.True(t, errors.Is(statErr, os.ErrNotExist))
}

func TestW9OpenRestoreSourceNoFollowDefault(t *testing.T) {
	fs := afero.NewMemMapFs()
	backup := "/bk/poster.jpg.dlbak"
	require.NoError(t, fs.MkdirAll("/bk", 0o755))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("orig"), 0o600))

	f, err := openRestoreSourceNoFollow(fs, backup)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	_, err = openRestoreSourceNoFollow(fs, "/bk/absent.dlbak")
	require.True(t, errors.Is(err, os.ErrNotExist), "plain open errors surface unchanged, got %v", err)

	symlinkFs := &hookFS{Fs: fs, onOpenFile: func(string, int, os.FileMode) (afero.File, error) { return nil, fsutil.ErrOpenNoFollowSymlink }}
	_, err = openRestoreSourceNoFollow(symlinkFs, backup)
	require.True(t, errors.Is(err, ErrRestoreSourceRefused))
}
