package history

import (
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
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsCaseOnlySelfAlias_Edges(t *testing.T) {
	fs, dir := afero.NewMemMapFs(), t.TempDir()
	assert.False(t, isCaseOnlySelfAlias(fs, "/a/B.mp4", "/a/b.mp4", nil))
	dst, other := filepath.Join(dir, "b.mp4"), filepath.Join(dir, "other.mp4")
	require.NoError(t, os.WriteFile(dst, []byte("x"), 0o644))
	require.NoError(t, os.WriteFile(other, []byte("y"), 0o644))
	dstInfo, err := os.Lstat(dst)
	require.NoError(t, err)
	otherInfo, err := os.Lstat(other)
	require.NoError(t, err)
	assert.False(t, isCaseOnlySelfAlias(afero.NewMemMapFs(), filepath.Join(dir, "B.mp4"), dst, dstInfo))
	lstatWith := func(base afero.Fs, info os.FileInfo) *hookLstaterFS {
		return &hookLstaterFS{hookFS: hookFS{Fs: base}, onLstat: func(string) (os.FileInfo, bool, error) { return info, true, nil }}
	}
	assert.False(t, isCaseOnlySelfAlias(lstatWith(fs, otherInfo), "/a/B.mp4", "/a/b.mp4", dstInfo))
	mustWriteFile(t, fs, "/hl/ABC-123.mp4", "x", 0o644)
	mustWriteFile(t, fs, "/hl/abc-123.mp4", "x", 0o644)
	assert.False(t, isCaseOnlySelfAlias(lstatWith(fs, dstInfo), "/hl/ABC-123.mp4", "/hl/abc-123.mp4", dstInfo))
	mustWriteFile(t, fs, "/single/Sub/ABC-123.mp4", "x", 0o644)
	assert.True(t, isCaseOnlySelfAlias(lstatWith(fs, dstInfo), "/single/Sub/ABC-123.mp4", "/single/sub/abc-123.mp4", dstInfo))
	failReadDir := &hookFS{Fs: fs, onOpen: func(string) (afero.File, error) { return nil, errors.New("readdir failed") }}
	assert.False(t, isCaseOnlySelfAlias(lstatWith(failReadDir, dstInfo), "/single/Sub/ABC-123.mp4", "/single/sub/abc-123.mp4", dstInfo))
}

func TestRevertPrimaryFileFS_CaseOnlyRenameAndDanglingSymlink(t *testing.T) {
	ctx := context.Background()
	t.Run("dangling symlink", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX symlink test")
		}
		dir, fs := t.TempDir(), afero.NewOsFs()
		origPath, newPath := filepath.Join(dir, "src", "ABC-123.mp4"), filepath.Join(dir, "dst", "ABC-123.mp4")
		mustWriteFile(t, fs, newPath, "video", 0o644)
		require.NoError(t, os.MkdirAll(filepath.Dir(origPath), 0o755))
		require.NoError(t, os.Symlink(filepath.Join(dir, "missing-target"), origPath))
		var statusCalls int
		repo := &stubOpRepo{
			updateRevertStatus: func(_ context.Context, id uint, status models.RevertStatusEnum) error {
				statusCalls++
				assert.Equal(t, uint(1), id)
				assert.Equal(t, models.RevertStatusFailed, status)
				return nil
			},
		}
		op := &models.BatchFileOperation{ID: 1, MovieID: "ABC-123", OriginalPath: origPath, NewPath: newPath, OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied}
		res, err := revertPrimaryFileFS(ctx, fs, repo, op, func(string, string) {})
		require.NoError(t, err)
		assert.Equal(t, 1, statusCalls)
		assert.Equal(t, models.RevertReasonDestinationConflict, res.Reason)
		linkInfo, err := os.Lstat(origPath)
		require.NoError(t, err)
		assert.NotZero(t, linkInfo.Mode()&os.ModeSymlink)
	})
	t.Run("in-place rollback edges", func(t *testing.T) {
		curDir, origDir := "/lib/organized", "/lib/original"
		baseOp := models.BatchFileOperation{
			MovieID: "INP-1", OriginalPath: filepath.Join(origDir, "original.mkv"), NewPath: filepath.Join(curDir, "organized.mkv"),
			OperationType: models.OperationTypeMove, InPlaceRenamed: true, OriginalDirPath: origDir, RevertStatus: models.RevertStatusApplied,
		}
		for _, tc := range []struct {
			id   uint
			kind string
			want models.RevertReasonEnum
		}{
			{4, "conflict", models.RevertReasonDestinationConflict},
			{5, "mkdir", models.RevertReasonUnexpectedPathState},
			{6, "rename", models.RevertReasonUnexpectedPathState},
		} {
			base := afero.NewMemMapFs()
			mustWriteFile(t, base, filepath.Join(curDir, "organized.mkv"), "new", 0o644)
			var fs afero.Fs = base
			switch tc.kind {
			case "conflict":
				mustWriteFile(t, base, filepath.Join(curDir, "original.mkv"), "existing", 0o644)
			case "mkdir":
				fs = &hookFS{Fs: base, onMkdirAll: func(path string, perm os.FileMode) error {
					if filepath.Clean(path) == filepath.Clean(origDir) {
						return errors.New("mkdir failed")
					}
					return base.MkdirAll(path, perm)
				}}
			case "rename":
				failFirst, failSecond := filepath.Clean(filepath.Join(origDir, "organized.mkv")), filepath.Clean(origDir)
				fs = &hookFS{Fs: base, onRename: func(oldname, newname string) error {
					if clean := filepath.Clean(oldname); clean == failFirst || clean == failSecond {
						return errors.New("rename failed")
					}
					return base.Rename(oldname, newname)
				}}
			}
			var statusCalls int
			repo := &stubOpRepo{
				updateRevertStatus: func(_ context.Context, id uint, status models.RevertStatusEnum) error {
					statusCalls++
					assert.Equal(t, tc.id, id)
					assert.Equal(t, models.RevertStatusFailed, status)
					return nil
				},
			}
			op := baseOp
			op.ID = tc.id
			res, err := revertPrimaryFileFS(ctx, fs, repo, &op, func(string, string) {})
			require.NoError(t, err)
			assert.Equal(t, 1, statusCalls)
			assert.Equal(t, tc.want, res.Reason)
			if tc.kind != "rename" {
				statOrMissing(t, base, filepath.Join(curDir, "organized.mkv"), true)
			}
		}
	})
}

func TestRevertFile_MissingPrimaryReplacementCleansArtifactsMovesSubtitlesAndRestoresNFO(t *testing.T) {
	baseFS, curDir, origDir := afero.NewMemMapFs(), "/lib/renamed", "/lib/original"
	newVideo, origVideo := filepath.Join(curDir, "ABC-200.mp4"), filepath.Join(origDir, "orig.mp4")
	generatedPoster, primaryBackup, blockedNFO := filepath.Join(curDir, "poster.jpg"), newVideo+".dlbak.f1e2d3c4", filepath.Join(origDir, "ABC-200.nfo")
	mustWriteFile(t, baseFS, primaryBackup, "prior-video", 0o644)
	mustWriteFile(t, baseFS, generatedPoster, "generated-poster", 0o644)
	fs := &hookFS{Fs: baseFS, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
		if filepath.Clean(name) == filepath.Clean(blockedNFO) && flag&(os.O_WRONLY|os.O_CREATE|os.O_TRUNC|os.O_RDWR) != 0 {
			return nil, errors.New("write denied")
		}
		return baseFS.OpenFile(name, flag, perm)
	}}
	store := newPermissionContractStore(t)
	op := mustCreateOp(t, store.repo, &models.BatchFileOperation{
		ID: 11, BatchJobID: "job-partial-2", MovieID: "ABC-200", OriginalPath: origVideo, NewPath: newVideo,
		OperationType: models.OperationTypeMove, InPlaceRenamed: true, OriginalDirPath: origDir,
		NFOPath: blockedNFO, NFOSnapshot: "<movie/>", RevertStatus: models.RevertStatusApplied,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Delete: []string{generatedPoster}, Replacements: []models.ReplacementEntry{{Destination: newVideo, Backup: primaryBackup}},
		}),
	})
	res, err := NewReverter(fs, store.repo).revertFile(context.Background(), op)
	require.NoError(t, err)
	assert.Equal(t, models.RevertOutcomeReverted, res.Outcome)
	assert.Contains(t, res.Error, "installed primary was missing")
	assert.Contains(t, res.Error, "NFO restore failed")
	statOrMissing(t, fs, generatedPoster, false)
}

type stubRevertJobRepo struct {
	database.JobRepositoryInterface
	latest            *models.Job
	firstErr, findErr error
	returnNil         bool
	cancelOnFind      context.CancelFunc
	updateCalls       int
}

func (r *stubRevertJobRepo) Update(_ context.Context, job *models.Job) error {
	r.updateCalls++
	if r.updateCalls == 1 && r.firstErr != nil {
		return r.firstErr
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
	cp := *r.latest
	return &cp, nil
}

type stubRevertOpCountRepo struct {
	database.BatchFileOperationRepositoryInterface
	appliedErr, failedErr error
}

func (r *stubRevertOpCountRepo) CountByBatchJobIDAndRevertStatus(_ context.Context, _ string, status models.RevertStatusEnum) (int64, error) {
	if status == models.RevertStatusApplied {
		return 0, r.appliedErr
	}
	if status == models.RevertStatusFailed {
		return 0, r.failedErr
	}
	return 0, nil
}

func TestPersistAndMarkJobRevertedEdges(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	repo := &stubRevertJobRepo{firstErr: database.ErrStaleEnvelopeGeneration, latest: &models.Job{ID: "revert-context", EnvelopeGeneration: 3}, cancelOnFind: cancel}
	require.ErrorIs(t, PersistRevertedStatus(ctx, repo, &models.Job{ID: "revert-context", Status: models.JobStatusReverted}), context.Canceled)
	require.Equal(t, 1, repo.updateCalls)
	errWant := errors.New("boom")
	require.ErrorIs(t, PersistRevertedStatus(context.Background(), &stubRevertJobRepo{firstErr: errWant}, &models.Job{ID: "e"}), errWant)
	require.ErrorIs(t, PersistRevertedStatus(context.Background(), &stubRevertJobRepo{firstErr: database.ErrStaleEnvelopeGeneration, findErr: errWant}, &models.Job{ID: "r"}), errWant)
	require.ErrorIs(t, PersistRevertedStatus(context.Background(), &stubRevertJobRepo{firstErr: database.ErrStaleEnvelopeGeneration, returnNil: true}, &models.Job{ID: "m"}), database.ErrNotFound)

	markRepo := &stubRevertJobRepo{latest: &models.Job{ID: "job-1", Status: models.JobStatusOrganized}}
	job := &models.Job{ID: "job-1", Status: models.JobStatusOrganized}
	require.NoError(t, MarkJobReverted(context.Background(), markRepo, job))
	assert.Equal(t, models.JobStatusReverted, job.Status)
	require.NotNil(t, job.RevertedAt)
	assert.Equal(t, job.RevertedAt, markRepo.latest.RevertedAt)

	has, err := HasPendingRevertOperations(context.Background(), &stubRevertOpCountRepo{}, "job-1")
	require.NoError(t, err)
	assert.False(t, has)
	_, err = HasPendingRevertOperations(context.Background(), &stubRevertOpCountRepo{appliedErr: errWant}, "job-1")
	require.ErrorIs(t, err, errWant)
	_, err = HasPendingRevertOperations(context.Background(), &stubRevertOpCountRepo{failedErr: errWant}, "job-1")
	require.ErrorIs(t, err, errWant)
}

func newW34QuarantineUnlinkWedge(base afero.Fs, backup, dest string, foreign []byte, err error) *hookFS {
	return &hookFS{Fs: base, onRemove: func(name string) error {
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
	}}
}

func TestW34UndoAndSweepLegs(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, destWant, logA, logB string
		txFailAt                   int
		useRemoveWedge             bool
		answers                    []bool
	}{
		{"sweep-undo", "w34 foreign swap-victim", "restore undo REFUSED", "journal entry left live", 2, false, []bool{true, false}},
		{"sweep-marker", "w34 dest plant", "failed to retain cleanup marker", "restore undo REFUSED", 3, true, []bool{true, true, false}},
		{"sweep-consume", "old", "w34 consumption transaction wedged", "restore undo REFUSED", 3, false, []bool{true, true, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, baseRepo := afero.NewMemMapFs(), newP3OpRepo()
			dest, backup := "/out/"+tc.name+"/poster.jpg", "/out/"+tc.name+"/poster.jpg.dlbak."+p3HexA
			writeSweepFile(t, base, backup, "old", time.Hour)
			op := journalRow(t, baseRepo, "job-w34", tc.name, dest, backup, 1, models.RevertStatusApplied)
			var repo database.BatchFileOperationRepositoryInterface
			if tc.name == "sweep-undo" {
				calls := 0
				repo = &hookJournalRepo{BatchFileOperationRepositoryInterface: baseRepo, onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
					calls++
					if calls == 2 {
						if werr := afero.WriteFile(base, dest, []byte("w34 foreign swap-victim"), 0o600); werr != nil {
							return werr
						}
						return errors.New("w34 journal read wedged")
					}
					return baseRepo.UpdateJournalInTx(ctx, id, fn)
				}}
			} else {
				repo = &w18TxFailRepo{p3OpRepo: baseRepo, fail: map[int]error{tc.txFailAt: errors.New("w34 consumption transaction wedged")}}
			}
			var fs afero.Fs = base
			if tc.useRemoveWedge {
				fs = newW34QuarantineUnlinkWedge(base, backup, dest, []byte("w34 dest plant"), errors.New("w34 quarantine unlink wedged"))
			}
			w32ScriptRestoredDestSeam(t, tc.answers...)
			logs := captureLogs(t)
			healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
			require.NoError(t, err)
			require.Zero(t, healed)
			require.Equal(t, tc.destWant, p3ReadFile(t, base, dest))
			require.Equal(t, "old", p3ReadFile(t, base, backup))
			entries := readReplacements(t, baseRepo, op.ID)
			require.Len(t, entries, 1)
			require.False(t, entries[0].RestorePending)
			require.Contains(t, logs.String(), tc.logA)
			require.Contains(t, logs.String(), tc.logB)
		})
	}
	for _, swap := range []bool{true, false} {
		name := map[bool]string{true: "reverter-retains-foreign", false: "reverter-undo-runs"}[swap]
		t.Run(name, func(t *testing.T) {
			base, repo := afero.NewMemMapFs(), newP3OpRepo()
			dest, backup := newW27ArmedReplacement(t, base, "W34-"+name)
			removeErr := errors.New("w34 backup remove wedged")
			var foreign []byte
			if swap {
				foreign = []byte("w34 foreign dest")
			}
			fs := newW34QuarantineUnlinkWedge(base, backup, map[bool]string{true: dest}[swap], foreign, removeErr)
			op := w27CreateArmedReplacementRow(t, repo, dest, backup)
			w32ScriptRestoredDestSeam(t, true, true, !swap)
			logs := captureLogs(t)
			restored, err := NewReverter(fs, newFailUpdateRepo(repo, errors.New("w34 marker update transient"), false)).restoreReplacementJournal(ctx, op)
			require.ErrorIs(t, err, removeErr)
			if swap {
				require.True(t, restored[dest])
				require.Equal(t, "w34 foreign dest", p3ReadFile(t, base, dest))
				require.Contains(t, logs.String(), "no longer names the published restore object")
				require.NotContains(t, logs.String(), "restore undone, will retry")
			} else {
				statOrMissing(t, base, dest, false)
				require.Contains(t, logs.String(), "restore undone, will retry")
			}
			require.Equal(t, "old", p3ReadFile(t, base, backup))
		})
	}
	t.Run("pending-leg-never-deletes-foreign", func(t *testing.T) {
		base, repo := afero.NewMemMapFs(), newP3OpRepo()
		dest, backup := "/out/W34-RV-PEND/poster.jpg", "/out/W34-RV-PEND/poster.jpg.dlbak."+p3HexA
		writeSweepFile(t, base, backup, "certified-old", time.Hour)
		op := mustCreateOp(t, repo, &models.BatchFileOperation{
			BatchJobID: "job-w34", MovieID: "W34-RV-PEND", OriginalPath: "/src/w34-rv-pend.mkv", OperationType: models.OperationTypeUpdate,
			GeneratedFiles: singleRepLedger(models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: 1, Installed: true, RestorePending: true}),
			RevertStatus:   models.RevertStatusApplied,
		})
		moveErr := errors.New("w34 quarantine move wedged")
		fs := &hookFS{Fs: base, onRename: func(oldname, newname string) error {
			if strings.HasPrefix(strings.ReplaceAll(newname, "\\", "/"), backup+backupQuarantineSuffix) {
				_ = afero.WriteFile(base, dest, []byte("w34 foreign create"), 0o600)
				return moveErr
			}
			return base.Rename(oldname, newname)
		}}
		logs := captureLogs(t)
		_, err := NewReverter(fs, newFailUpdateRepo(repo, errors.New("w34 marker update transient"), false)).restoreReplacementJournal(ctx, op)
		require.ErrorIs(t, err, moveErr)
		require.Equal(t, "w34 foreign create", p3ReadFile(t, base, dest))
		require.Equal(t, "certified-old", p3ReadFile(t, base, backup))
		row, err := repo.FindByID(ctx, op.ID)
		require.NoError(t, err)
		require.True(t, journalEntryRestorePending(row, sweepSlash(backup)))
		require.Contains(t, logs.String(), "this pending leg published nothing")
	})
	t.Run("sweep-roots-and-seams", func(t *testing.T) {
		dest, backup := "/out/W34-SEAM/poster.jpg", "/out/W34-SEAM/poster.jpg.dlbak."+p3HexA
		ops := []models.BatchFileOperation{
			{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/out/W34-ROOTA"}, Replacements: []models.ReplacementEntry{{Destination: dest, Backup: backup, DestSeq: 1}}})},
			{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/out/W34-ROOTA", "/out/W34-ROOTB"}})},
		}
		require.Equal(t, []string{"/media/a", "/media/b"}, opSweepRoots(&models.BatchFileOperation{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Roots:        []string{"/media/a", "", "/media/a/"},
			Replacements: []models.ReplacementEntry{{Destination: "/media/b/poster.jpg"}, {Destination: "/media/a/fanart.jpg"}},
		})}))
		require.Nil(t, opSweepRoots(&models.BatchFileOperation{GeneratedFiles: `{"replacements":broken`}))
		require.Nil(t, opSweepRoots(&models.BatchFileOperation{}))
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
		logs := captureLogs(t)
		(&Reverter{sweeper: &ReplacementSweeper{}}).sweepJournaledDestinations(ctx, ops)
		require.Equal(t, []string{dest}, gotDests)
		require.ElementsMatch(t, []string{"/out/W34-ROOTA", "/out/W34-ROOTB", "/out/W34-SEAM"}, gotRoots)
		require.Contains(t, logs.String(), "pre-revert replacement sweep failed: "+rootsErr.Error()+" (continuing with revert)")
	})
}

func TestNFONativeRestoreAbsoluteAndVirtualCompatibility(t *testing.T) {
	for _, hard := range []bool{false, true} {
		for _, dir := range []string{t.TempDir(), "relative-nfo", filepath.Join(string(filepath.Separator), "virtual-nfo")} {
			t.Run(dir+map[bool]string{false: "/soft", true: "/hard"}[hard], func(t *testing.T) {
				base := afero.NewMemMapFs()
				var writes []string
				fs := &hookFS{Fs: base, onOpenFile: func(p string, flag int, m os.FileMode) (afero.File, error) {
					if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC) != 0 {
						writes = append(writes, p)
					}
					return base.OpenFile(p, flag, m)
				}}
				op := &models.BatchFileOperation{OriginalPath: filepath.Join(dir, "movie.mp4"), NFOPath: filepath.Join(dir, "movie.nfo"), NFOSnapshot: "saved"}
				warning, result := restoreNFOFS(t.Context(), fs, nil, op, hard)
				require.Empty(t, warning)
				require.Nil(t, result)
				wantDir, err := fsutil.CanonicalizePath(dir)
				require.NoError(t, err)
				want := fsutil.NormalizePath(filepath.Join(wantDir, "movie.nfo"))
				if filepath.IsAbs(dir) {
					want = filepath.Join(filepath.Clean(dir), "movie.nfo")
				}
				require.Equal(t, []string{want}, writes)
				require.Equal(t, "saved", p3ReadFile(t, fs, want))
			})
		}
	}
}

func TestRevertBatchNFORestoreFailureRetainsVideoAndCanRetry(t *testing.T) {
	ctx, base, dir := context.Background(), afero.NewMemMapFs(), filepath.Join(t.TempDir(), "library")
	videoPath, nfoPath := filepath.Join(dir, "RESTORE-001.mp4"), filepath.Join(dir, "RESTORE-001.nfo")
	videoBytes, currentNFO, snapshot := "resident video", "<movie><title>Updated</title></movie>", "<movie>\r\n<title>Original</title>\r\n</movie>\r\n"
	mustWriteFile(t, base, videoPath, videoBytes, 0644)
	mustWriteFile(t, base, nfoPath, currentNFO, 0644)
	baseRepo := newP3OpRepo()
	var statuses []models.RevertStatusEnum
	repo := &hookJournalRepo{BatchFileOperationRepositoryInterface: baseRepo, onUpdateRevertStatus: func(ctx context.Context, id uint, status models.RevertStatusEnum) error {
		statuses = append(statuses, status)
		return baseRepo.UpdateRevertStatus(ctx, id, status)
	}}
	retainUndo := true
	op := mustCreateOp(t, repo, &models.BatchFileOperation{
		BatchJobID: "nfo-restore-retry", MovieID: "RESTORE-001", OriginalPath: videoPath, NewPath: videoPath,
		OperationType: models.OperationTypeUpdate, NFOSnapshot: snapshot, NFOPath: nfoPath, RevertStatus: models.RevertStatusApplied,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{UndoRetention: &retainUndo, Roots: []string{dir}}),
	})
	reject, writeAttempts := true, 0
	fs := &hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
		if filepath.Clean(name) == nfoPath && flag&(os.O_WRONLY|os.O_RDWR) != 0 {
			writeAttempts++
			if reject {
				return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrPermission}
			}
		}
		return base.OpenFile(name, flag, perm)
	}}
	reverter := NewReverter(fs, repo)
	result, err := reverter.RevertBatch(ctx, op.BatchJobID)
	require.NoError(t, err)
	require.Equal(t, 1, result.Failed)
	require.Equal(t, models.RevertReasonNFORestoreFailed, result.Outcomes[0].Reason)
	require.Equal(t, []models.RevertStatusEnum{models.RevertStatusFailed}, statuses)
	require.True(t, readLedger(t, repo, op.ID).UndoStarted)
	require.Equal(t, currentNFO, p3ReadFile(t, base, nfoPath))
	reject = false
	result, err = reverter.RevertBatch(ctx, op.BatchJobID)
	require.NoError(t, err)
	require.Equal(t, 1, result.Succeeded)
	require.Equal(t, 2, writeAttempts)
	require.Equal(t, []models.RevertStatusEnum{models.RevertStatusFailed, models.RevertStatusReverted}, statuses)
	require.Equal(t, snapshot, p3ReadFile(t, base, nfoPath))
}

func w31SwapRestoredDestSeam(t *testing.T, answer bool) {
	t.Helper()
	prev := restoredDestStillOurs
	restoredDestStillOurs = func(afero.Fs, string, restoredDestIdentity) bool { return answer }
	t.Cleanup(func() { restoredDestStillOurs = prev })
}

func newW35DestLstatFS(base afero.Fs, dest string, info os.FileInfo) *hookLstaterFS {
	return &hookLstaterFS{hookFS: hookFS{Fs: base}, onLstat: func(name string) (os.FileInfo, bool, error) {
		if name == dest {
			return info, false, nil
		}
		if ls, ok := base.(afero.Lstater); ok {
			fi, _, err := ls.LstatIfPossible(name)
			return fi, false, err
		}
		fi, err := base.Stat(name)
		return fi, false, err
	}}
}

func newW36DestOpenFailFS(base afero.Fs, dest string, err error) *hookFS {
	return &hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
		if name == dest && flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE) == 0 {
			return nil, err
		}
		return base.OpenFile(name, flag, perm)
	}}
}

func TestRestoredDestIdentityW31AndW36(t *testing.T) {
	t.Run("unit", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		mustWriteFile(t, fs, "/w31/poster.jpg", "restored bytes", 0o644)
		info, err := lstatRestoreSource(fs, "/w31/poster.jpg")
		require.NoError(t, err)
		id := restoredDestIdentityFrom(info)
		require.False(t, restoredDestIdentityFrom(nil).known)
		require.True(t, destStillNamesRestoredObject(fs, "/w31/poster.jpg", restoredDestIdentity{}))
		require.True(t, destStillNamesRestoredObject(fs, "/w31/poster.jpg", id))
		require.NoError(t, fs.Remove("/w31/poster.jpg"))
		mustWriteFile(t, fs, "/w31/poster.jpg", "restored bytes LONGER foreign plant", 0o644)
		require.False(t, destStillNamesRestoredObject(fs, "/w31/poster.jpg", id))
		require.NoError(t, fs.Remove("/w31/poster.jpg"))
		require.False(t, destStillNamesRestoredObject(fs, "/w31/poster.jpg", id))
		require.NoError(t, fs.Mkdir("/w31/poster.jpg", 0o755))
		require.False(t, destStillNamesRestoredObject(fs, "/w31/poster.jpg", id))
	})
	t.Run("os-identity", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX inode identity")
		}
		fs, dir := afero.NewOsFs(), t.TempDir()
		dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak.0123456789abcdef")
		mustWriteFile(t, fs, backup, "original poster bytes", 0o644)
		stamp := time.Date(2021, 2, 3, 4, 5, 6, 0, time.UTC)
		require.NoError(t, os.Chtimes(backup, stamp, stamp))
		id, err := copyRestoreBytesIdentityFacts(fs, backup, dest, nil)
		require.NoError(t, err)
		require.True(t, id.known && restoredDestStillOurs(fs, dest, id))
		foreign := filepath.Join(dir, "foreign-plant.jpg")
		mustWriteFile(t, fs, foreign, "foreign poster bytes!!", 0o644)
		require.NoError(t, os.Rename(foreign, dest))
		destInfo, err := os.Lstat(dest)
		require.NoError(t, err)
		require.NoError(t, os.Chtimes(dest, destInfo.ModTime(), id.info.ModTime()))
		require.False(t, restoredDestStillOurs(fs, dest, id))
		id2, err := copyRestoreBytesIdentityFacts(fs, backup, dest, nil)
		require.NoError(t, err)
		require.NoError(t, os.Remove(dest))
		require.False(t, restoredDestStillOurs(fs, dest, id2))
		id3, err := copyRestoreBytesIdentityFacts(fs, backup, dest, nil)
		require.NoError(t, err)
		require.NoError(t, os.Remove(dest))
		require.NoError(t, os.Symlink(filepath.Join(dir, "nowhere"), dest))
		require.False(t, restoredDestStillOurs(fs, dest, id3))
	})
	t.Run("dest-swap-reverter-and-sweep", func(t *testing.T) {
		fs, repo := afero.NewOsFs(), newP3OpRepo()
		op, dest, backup := w25ArmedOpInDir(t, fs, repo, t.TempDir(), "W31A", []byte("new poster"), []byte("original poster"), "stamped")
		w31SwapRestoredDestSeam(t, false)
		restored, err := NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
		require.ErrorContains(t, err, "no longer names the restored object")
		require.True(t, restored[dest])
		require.Equal(t, "original poster", p3ReadFile(t, fs, backup))
		restoredDestStillOurs = destStillNamesRestoredObject
		_, err = NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
		require.NoError(t, err)
		require.Empty(t, readReplacements(t, repo, op.ID))

		mfs, mrepo := afero.NewMemMapFs(), newP3OpRepo()
		mop, _, mbackup := w25SweepCrashOp(t, mfs, mrepo, "W31B", []byte("original bytes"), "stamped")
		w31SwapRestoredDestSeam(t, false)
		healed, err := NewReplacementSweeper(mfs, mrepo).Sweep(context.Background())
		require.NoError(t, err)
		require.Zero(t, healed)
		require.Equal(t, "original bytes", p3ReadFile(t, mfs, mbackup))
		require.Len(t, readReplacements(t, mrepo, mop.ID), 1)
		restoredDestStillOurs = destStillNamesRestoredObject
		healed, err = NewReplacementSweeper(mfs, mrepo).Sweep(context.Background())
		require.NoError(t, err)
		require.Zero(t, healed)
	})
	t.Run("content-qualifier", func(t *testing.T) {
		base, dest := afero.NewMemMapFs(), "/w36i/poster.jpg"
		mustWriteFile(t, base, dest, "actual bytes", 0o644)
		info, err := lstatRestoreSource(base, dest)
		require.NoError(t, err)
		id := restoredDestIdentityFromContent(info, sha256.Sum256([]byte("actual bytes")))
		require.True(t, id.known && id.hashed && destStillNamesRestoredObject(base, dest, id))
		require.False(t, destStillNamesRestoredObject(base, dest, restoredDestIdentityFromContent(info, sha256.Sum256([]byte("other bytes")))))
		readFailFS := &hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			file, oerr := base.OpenFile(name, flag, perm)
			if oerr == nil && name == dest && flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE) == 0 {
				return &hookFile{File: file, onRead: func([]byte) (int, error) { return 0, errors.New("w36 read wedged") }}, nil
			}
			return file, oerr
		}}
		require.False(t, destStillNamesRestoredObject(readFailFS, dest, id))
		require.False(t, destStillNamesRestoredObject(newW36DestOpenFailFS(base, dest, errors.New("w36 open wedged")), dest, id))
		require.True(t, destStillNamesRestoredObject(base, dest, restoredDestIdentity{}))
	})
}

func TestRestoredDestQuarantineW35W36(t *testing.T) {
	t.Run("dev-inode-mismatch", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX dev/inode identity")
		}
		dir := t.TempDir()
		dest, other := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "other.jpg")
		require.NoError(t, os.WriteFile(dest, []byte("abcdefghij"), 0o644))
		pubInfo, err := os.Lstat(dest)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(other, []byte("KLMNOPQRST"), 0o644))
		require.NoError(t, os.Chtimes(other, pubInfo.ModTime(), pubInfo.ModTime()))
		require.NoError(t, os.Rename(other, dest))
		require.ErrorContains(t, removeRestoredDestQuarantined(afero.NewOsFs(), dest, "w35", restoredDestIdentityFrom(pubInfo)), "dev/inode mismatch")
	})
	t.Run("substituted-longer", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX dev/inode identity")
		}
		base, tmp := afero.NewOsFs(), t.TempDir()
		dest := filepath.Join(tmp, "poster.jpg")
		mustWriteFile(t, base, dest, "restored bytes", 0o640)
		pubInfo, err := os.Lstat(dest)
		require.NoError(t, err)
		require.NoError(t, os.Remove(dest))
		mustWriteFile(t, base, dest, "foreign plant — much longer than before", 0o644)
		err = removeRestoredDestQuarantined(base, dest, "w35 unit", restoredDestIdentityFrom(pubInfo))
		require.ErrorContains(t, err, "refused the undo unlink")
		require.Equal(t, "foreign plant — much longer than before", mustReadOSFile(t, dest))
	})
	for _, tc := range []struct {
		name, body, want string
		lstatSpoof       bool
		openFail         bool
	}{
		{"content-mismatch", "KLMNOPQRST", "foreign bytes preserved", false, false},
		{"content-mismatch-after-id", "KLMNOPQRST", "occupant content no longer matches", true, false},
		{"hash-open-fail", "abcdefghij", "cannot bind restored destination", false, true},
		{"content-bound-ok", "abcdefghij", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, tmp := afero.NewOsFs(), t.TempDir()
			dest := filepath.Join(tmp, "poster.jpg")
			mustWriteFile(t, base, dest, "abcdefghij", 0o640)
			pubInfo, err := os.Lstat(dest)
			require.NoError(t, err)
			id := restoredDestIdentityFromContent(pubInfo, sha256.Sum256([]byte("abcdefghij")))
			var fs afero.Fs = base
			if tc.body != "abcdefghij" {
				require.NoError(t, os.Remove(dest))
				mustWriteFile(t, base, dest, tc.body, 0o644)
				require.NoError(t, os.Chtimes(dest, pubInfo.ModTime(), pubInfo.ModTime()))
			}
			if tc.lstatSpoof {
				fs = newW35DestLstatFS(base, dest, pubInfo)
			} else if tc.openFail {
				fs = newW36DestOpenFailFS(base, dest, errors.New("w36 dest open wedged"))
			}
			err = removeRestoredDestQuarantined(fs, dest, "w35 unit", id)
			if tc.want == "" {
				require.NoError(t, err)
				statOrMissing(t, base, dest, false)
			} else {
				require.ErrorContains(t, err, tc.want)
				require.Equal(t, tc.body, mustReadOSFile(t, dest))
			}
		})
	}
	t.Run("substitution-before-move", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX rename-over semantics")
		}
		base, tmp := afero.NewOsFs(), t.TempDir()
		dest := filepath.Join(tmp, "poster.jpg")
		mustWriteFile(t, base, dest, "restored bytes", 0o640)
		pubInfo, err := os.Lstat(dest)
		require.NoError(t, err)
		fs := &hookFS{Fs: base, onRename: func(oldname, newname string) error {
			if strings.Contains(newname, backupQuarantineSuffix) && !strings.Contains(oldname, backupQuarantineSuffix) {
				require.NoError(t, os.Remove(dest))
				require.NoError(t, os.WriteFile(dest, []byte("foreign plant substituted before the move"), 0o644))
			}
			return base.Rename(oldname, newname)
		}}
		var refused *BackupRemovalRefusedError
		require.ErrorAs(t, removeRestoredDestQuarantined(fs, dest, "w35 unit", restoredDestIdentityFrom(pubInfo)), &refused)
		require.Contains(t, refused.Reason, "foreign bytes preserved")
		require.Equal(t, "foreign plant substituted before the move", mustReadOSFile(t, dest))
	})
	t.Run("known-metadata-and-gates", func(t *testing.T) {
		base, dest := afero.NewMemMapFs(), "/w35k/poster.jpg"
		mustWriteFile(t, base, "/w35k/published", "restored bytes", 0o644)
		pubInfo, err := base.Stat("/w35k/published")
		require.NoError(t, err)
		mustWriteFile(t, base, dest, "foreign plant — much longer", 0o644)
		require.ErrorContains(t, removeRestoredDestQuarantined(base, dest, "w35 unit", restoredDestIdentityFrom(pubInfo)), "no longer matches the published restore object")
		require.NoError(t, base.MkdirAll("/w35g1", 0o755))
		require.ErrorContains(t, removeRestoredDestQuarantined(base, "/w35g1/never-existed", "w35 unit", restoredDestIdentity{}), "cannot bind restored destination")
		link := filepath.Join(t.TempDir(), "link")
		require.NoError(t, os.Symlink("nowhere", link))
		linkInfo, err := os.Lstat(link)
		require.NoError(t, err)
		require.ErrorContains(t, removeRestoredDestQuarantined(newW35DestLstatFS(base, dest, linkInfo), dest, "w35 unit", restoredDestIdentity{}), "no longer addresses the published regular file")
		require.Empty(t, w26DirQuarNames(t, base, "/w35k"))
	})
}

func TestRestoreSourceW22_SymlinkAndNoFollowLegs(t *testing.T) {
	t.Run("explicit-and-sweep-symlink", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink privilege")
		}
		for _, sweep := range []bool{false, true} {
			root, fs, repo := t.TempDir(), afero.NewOsFs(), newP3OpRepo()
			dest, backup, victim := filepath.Join(root, "poster.jpg"), filepath.Join(root, "poster.jpg.dlbak."+p3HexA), filepath.Join(root, "victim.bin")
			if !sweep {
				mustWriteFile(t, fs, dest, "current", 0o644)
			}
			mustWriteFile(t, fs, victim, "protected", 0o644)
			require.NoError(t, os.Symlink(victim, backup))
			op := journalRow(t, repo, "job-w22", "W22", dest, backup, 1, models.RevertStatusApplied)
			if sweep {
				healed, err := NewReplacementSweeper(fs, repo).Sweep(context.Background())
				require.NoError(t, err)
				require.Zero(t, healed)
				statOrMissing(t, fs, dest, false)
			} else {
				var refused *RestoreSourceRefusedError
				restored, err := NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
				require.ErrorAs(t, err, &refused)
				require.ErrorIs(t, err, ErrRestoreSourceRefused)
				require.Empty(t, restored)
				require.Equal(t, "current", mustReadOSFile(t, dest))
			}
			info, err := os.Lstat(backup)
			require.NoError(t, err)
			require.NotZero(t, info.Mode()&os.ModeSymlink)
			require.Equal(t, "protected", mustReadOSFile(t, victim))
			require.Len(t, readReplacements(t, repo, op.ID), 1)
		}
	})
	t.Run("osfs-nofollow-flag", func(t *testing.T) {
		if restoreSourceNoFollow == 0 {
			t.Skip("no portable O_NOFOLLOW flag")
		}
		root, base := t.TempDir(), afero.NewOsFs()
		backup, dest := filepath.Join(root, "backup.bin"), filepath.Join(root, "dest.bin")
		mustWriteFile(t, base, backup, "old", 0o640)
		mustWriteFile(t, base, dest, "current", 0o644)
		flags := 0
		fs := &hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if name == backup {
				flags = flag
			}
			return base.OpenFile(name, flag, perm)
		}}
		require.NoError(t, copyRestoreBytes(fs, backup, dest))
		require.NotZero(t, flags&restoreSourceNoFollow)
		require.Equal(t, "old", p3ReadFile(t, fs, dest))
	})
	t.Run("default-nofollow", func(t *testing.T) {
		fs, backup := afero.NewMemMapFs(), "/bk/poster.jpg.dlbak"
		mustWriteFile(t, fs, backup, "orig", 0o600)
		f, err := openRestoreSourceNoFollow(fs, backup)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		_, err = openRestoreSourceNoFollow(fs, "/bk/absent.dlbak")
		require.ErrorIs(t, err, os.ErrNotExist)
		symlinkFs := &hookFS{Fs: fs, onOpenFile: func(string, int, os.FileMode) (afero.File, error) { return nil, fsutil.ErrOpenNoFollowSymlink }}
		_, err = openRestoreSourceNoFollow(symlinkFs, backup)
		require.ErrorIs(t, err, ErrRestoreSourceRefused)
	})
}

func TestRestoreSourceW22_IdentitySwapRefused(t *testing.T) {
	root, base := t.TempDir(), afero.NewOsFs()
	backup, replacement, dest := filepath.Join(root, "backup.bin"), filepath.Join(root, "replacement.bin"), filepath.Join(root, "dest.bin")
	mustWriteFile(t, base, backup, "old", 0o640)
	mustWriteFile(t, base, replacement, "other", 0o640)
	mustWriteFile(t, base, dest, "current", 0o644)
	sourceInfo, err := lstatRestoreSource(base, backup)
	require.NoError(t, err)
	if _, _, ok := restoreSourceIdentity(sourceInfo); !ok {
		t.Skip("no stable Dev/Ino identity")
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
	require.ErrorIs(t, copyRestoreBytes(fs, backup, dest), ErrRestoreSourceRefused)
	require.Equal(t, "current", p3ReadFile(t, fs, dest))
	require.Equal(t, "other", p3ReadFile(t, fs, backup))
	statOrMissing(t, fs, dest+".rstr.1", false)
}
