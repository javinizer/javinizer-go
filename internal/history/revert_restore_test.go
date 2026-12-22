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
	dstInfo, _ := os.Lstat(dst)
	otherInfo, _ := os.Lstat(other)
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
		repo := &stubOpRepo{updateRevertStatus: func(_ context.Context, id uint, status models.RevertStatusEnum) error {
			statusCalls++
			assert.True(t, id == 1 && status == models.RevertStatusFailed)
			return nil
		}}
		op := &models.BatchFileOperation{ID: 1, MovieID: "ABC-123", OriginalPath: origPath, NewPath: newPath, OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied}
		res, err := revertPrimaryFileFS(ctx, fs, repo, op, func(string, string) {})
		linkInfo, lerr := os.Lstat(origPath)
		require.True(t, err == nil && lerr == nil && statusCalls == 1 && res.Reason == models.RevertReasonDestinationConflict && linkInfo.Mode()&os.ModeSymlink != 0)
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
		}{{4, "conflict", models.RevertReasonDestinationConflict}, {5, "mkdir", models.RevertReasonUnexpectedPathState}, {6, "rename", models.RevertReasonUnexpectedPathState}} {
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
			repo := &stubOpRepo{updateRevertStatus: func(_ context.Context, id uint, status models.RevertStatusEnum) error {
				statusCalls++
				assert.True(t, id == tc.id && status == models.RevertStatusFailed)
				return nil
			}}
			op := baseOp
			op.ID = tc.id
			res, err := revertPrimaryFileFS(ctx, fs, repo, &op, func(string, string) {})
			require.True(t, err == nil && statusCalls == 1 && res.Reason == tc.want)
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
	require.True(t, err == nil && res.Outcome == models.RevertOutcomeReverted && strings.Contains(res.Error, "installed primary was missing") && strings.Contains(res.Error, "NFO restore failed"))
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
	markRepo, job := &stubRevertJobRepo{latest: &models.Job{ID: "job-1", Status: models.JobStatusOrganized}}, &models.Job{ID: "job-1", Status: models.JobStatusOrganized}
	require.NoError(t, MarkJobReverted(context.Background(), markRepo, job))
	assert.True(t, job.Status == models.JobStatusReverted && job.RevertedAt != nil && job.RevertedAt == markRepo.latest.RevertedAt)
	has, err := HasPendingRevertOperations(context.Background(), &stubRevertOpCountRepo{}, "job-1")
	require.True(t, err == nil && !has)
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
					if calls++; calls == 2 {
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
			entries := readReplacements(t, baseRepo, op.ID)
			require.True(t, err == nil && healed == 0 && p3ReadFile(t, base, dest) == tc.destWant && p3ReadFile(t, base, backup) == "old" && len(entries) == 1 && !entries[0].RestorePending)
			require.True(t, strings.Contains(logs.String(), tc.logA) && strings.Contains(logs.String(), tc.logB))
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
				require.True(t, restored[dest] && p3ReadFile(t, base, dest) == "w34 foreign dest" && strings.Contains(logs.String(), "no longer names the published restore object") && !strings.Contains(logs.String(), "restore undone, will retry"))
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
		row, rerr := repo.FindByID(ctx, op.ID)
		require.True(t, errors.Is(err, moveErr) && rerr == nil && p3ReadFile(t, base, dest) == "w34 foreign create" && p3ReadFile(t, base, backup) == "certified-old" && journalEntryRestorePending(row, sweepSlash(backup)) && strings.Contains(logs.String(), "this pending leg published nothing"))
	})
	t.Run("sweep-roots-and-seams", func(t *testing.T) {
		dest, backup := "/out/W34-SEAM/poster.jpg", "/out/W34-SEAM/poster.jpg.dlbak."+p3HexA
		ops := []models.BatchFileOperation{
			{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/out/W34-ROOTA"}, Replacements: []models.ReplacementEntry{{Destination: dest, Backup: backup, DestSeq: 1}}})},
			{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/out/W34-ROOTA", "/out/W34-ROOTB"}})},
		}
		require.Equal(t, []string{"/media/a", "/media/b"}, opSweepRoots(&models.BatchFileOperation{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Roots: []string{"/media/a", "", "/media/a/"}, Replacements: []models.ReplacementEntry{{Destination: "/media/b/poster.jpg"}, {Destination: "/media/a/fanart.jpg"}},
		})}))
		require.True(t, opSweepRoots(&models.BatchFileOperation{GeneratedFiles: `{"replacements":broken`}) == nil && opSweepRoots(&models.BatchFileOperation{}) == nil)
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
				base, writes := afero.NewMemMapFs(), []string{}
				fs := &hookFS{Fs: base, onOpenFile: func(p string, flag int, m os.FileMode) (afero.File, error) {
					if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC) != 0 {
						writes = append(writes, p)
					}
					return base.OpenFile(p, flag, m)
				}}
				op := &models.BatchFileOperation{OriginalPath: filepath.Join(dir, "movie.mp4"), NFOPath: filepath.Join(dir, "movie.nfo"), NFOSnapshot: "saved"}
				warning, result := restoreNFOFS(t.Context(), fs, nil, op, hard)
				wantDir, err := fsutil.CanonicalizePath(dir)
				require.True(t, err == nil && warning == "" && result == nil)
				want := fsutil.NormalizePath(filepath.Join(wantDir, "movie.nfo"))
				if filepath.IsAbs(dir) {
					want = filepath.Join(filepath.Clean(dir), "movie.nfo")
				}
				require.True(t, len(writes) == 1 && writes[0] == want && p3ReadFile(t, fs, want) == "saved")
			})
		}
	}
}

func TestRevertBatchNFORestoreFailureRetainsVideoAndCanRetry(t *testing.T) {
	ctx, base, dir := context.Background(), afero.NewMemMapFs(), filepath.Join(t.TempDir(), "library")
	videoPath, nfoPath := filepath.Join(dir, "RESTORE-001.mp4"), filepath.Join(dir, "RESTORE-001.nfo")
	currentNFO, snapshot := "<movie><title>Updated</title></movie>", "<movie>\r\n<title>Original</title>\r\n</movie>\r\n"
	mustWriteFile(t, base, videoPath, "resident video", 0644)
	mustWriteFile(t, base, nfoPath, currentNFO, 0644)
	baseRepo, statuses := newP3OpRepo(), []models.RevertStatusEnum{}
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
	require.True(t, err == nil && result.Failed == 1 && result.Outcomes[0].Reason == models.RevertReasonNFORestoreFailed && readLedger(t, repo, op.ID).UndoStarted && p3ReadFile(t, base, nfoPath) == currentNFO)
	require.Equal(t, []models.RevertStatusEnum{models.RevertStatusFailed}, statuses)
	reject = false
	result, err = reverter.RevertBatch(ctx, op.BatchJobID)
	require.True(t, err == nil && result.Succeeded == 1 && writeAttempts == 2 && p3ReadFile(t, base, nfoPath) == snapshot)
	require.Equal(t, []models.RevertStatusEnum{models.RevertStatusFailed, models.RevertStatusReverted}, statuses)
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
		info, _ := lstatRestoreSource(fs, "/w31/poster.jpg")
		id := restoredDestIdentityFrom(info)
		require.True(t, !restoredDestIdentityFrom(nil).known && destStillNamesRestoredObject(fs, "/w31/poster.jpg", restoredDestIdentity{}) && destStillNamesRestoredObject(fs, "/w31/poster.jpg", id))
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
		require.True(t, err == nil && id.known && restoredDestStillOurs(fs, dest, id))
		foreign := filepath.Join(dir, "foreign-plant.jpg")
		mustWriteFile(t, fs, foreign, "foreign poster bytes!!", 0o644)
		require.NoError(t, os.Rename(foreign, dest))
		destInfo, _ := os.Lstat(dest)
		require.NoError(t, os.Chtimes(dest, destInfo.ModTime(), id.info.ModTime()))
		require.False(t, restoredDestStillOurs(fs, dest, id))
		id2, _ := copyRestoreBytesIdentityFacts(fs, backup, dest, nil)
		require.NoError(t, os.Remove(dest))
		require.False(t, restoredDestStillOurs(fs, dest, id2))
		id3, _ := copyRestoreBytesIdentityFacts(fs, backup, dest, nil)
		require.NoError(t, os.Remove(dest))
		require.NoError(t, os.Symlink(filepath.Join(dir, "nowhere"), dest))
		require.False(t, restoredDestStillOurs(fs, dest, id3))
	})
	t.Run("dest-swap-reverter-and-sweep", func(t *testing.T) {
		fs, repo := afero.NewOsFs(), newP3OpRepo()
		op, dest, backup := w25ArmedOpInDir(t, fs, repo, t.TempDir(), "W31A", []byte("new poster"), []byte("original poster"), "stamped")
		w31SwapRestoredDestSeam(t, false)
		restored, err := NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
		require.True(t, err != nil && restored[dest] && p3ReadFile(t, fs, backup) == "original poster")
		require.ErrorContains(t, err, "no longer names the restored object")
		restoredDestStillOurs = destStillNamesRestoredObject
		_, err = NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
		require.True(t, err == nil && len(readReplacements(t, repo, op.ID)) == 0)

		mfs, mrepo := afero.NewMemMapFs(), newP3OpRepo()
		mop, _, mbackup := w25SweepCrashOp(t, mfs, mrepo, "W31B", []byte("original bytes"), "stamped")
		w31SwapRestoredDestSeam(t, false)
		healed, err := NewReplacementSweeper(mfs, mrepo).Sweep(context.Background())
		require.True(t, err == nil && healed == 0 && p3ReadFile(t, mfs, mbackup) == "original bytes" && len(readReplacements(t, mrepo, mop.ID)) == 1)
		restoredDestStillOurs = destStillNamesRestoredObject
		healed, err = NewReplacementSweeper(mfs, mrepo).Sweep(context.Background())
		require.True(t, err == nil && healed == 0)
	})
	t.Run("content-qualifier", func(t *testing.T) {
		base, dest := afero.NewMemMapFs(), "/w36i/poster.jpg"
		mustWriteFile(t, base, dest, "actual bytes", 0o644)
		info, _ := lstatRestoreSource(base, dest)
		id := restoredDestIdentityFromContent(info, sha256.Sum256([]byte("actual bytes")))
		readFailFS := &hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			file, oerr := base.OpenFile(name, flag, perm)
			if oerr == nil && name == dest && flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE) == 0 {
				return &hookFile{File: file, onRead: func([]byte) (int, error) { return 0, errors.New("w36 read wedged") }}, nil
			}
			return file, oerr
		}}
		require.True(t, id.known && id.hashed && destStillNamesRestoredObject(base, dest, id) && destStillNamesRestoredObject(base, dest, restoredDestIdentity{}))
		require.False(t, destStillNamesRestoredObject(base, dest, restoredDestIdentityFromContent(info, sha256.Sum256([]byte("other bytes")))) || destStillNamesRestoredObject(readFailFS, dest, id) || destStillNamesRestoredObject(newW36DestOpenFailFS(base, dest, errors.New("w36 open wedged")), dest, id))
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
		pubInfo, _ := os.Lstat(dest)
		require.NoError(t, os.WriteFile(other, []byte("KLMNOPQRST"), 0o644))
		require.NoError(t, os.Chtimes(other, pubInfo.ModTime(), pubInfo.ModTime()))
		require.NoError(t, os.Rename(other, dest))
		require.ErrorContains(t, removeRestoredDestQuarantined(afero.NewOsFs(), dest, "w35", restoredDestIdentityFrom(pubInfo)), "dev/inode mismatch")
	})
	t.Run("substituted-longer", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX dev/inode identity")
		}
		base, dest := afero.NewOsFs(), filepath.Join(t.TempDir(), "poster.jpg")
		mustWriteFile(t, base, dest, "restored bytes", 0o640)
		pubInfo, _ := os.Lstat(dest)
		require.NoError(t, os.Remove(dest))
		mustWriteFile(t, base, dest, "foreign plant — much longer than before", 0o644)
		err := removeRestoredDestQuarantined(base, dest, "w35 unit", restoredDestIdentityFrom(pubInfo))
		require.True(t, err != nil && mustReadOSFile(t, dest) == "foreign plant — much longer than before")
		require.ErrorContains(t, err, "refused the undo unlink")
	})
	for _, tc := range []struct {
		name, body, want     string
		lstatSpoof, openFail bool
	}{
		{"content-mismatch", "KLMNOPQRST", "foreign bytes preserved", false, false},
		{"content-mismatch-after-id", "KLMNOPQRST", "occupant content no longer matches", true, false},
		{"hash-open-fail", "abcdefghij", "cannot bind restored destination", false, true},
		{"content-bound-ok", "abcdefghij", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, dest := afero.NewOsFs(), filepath.Join(t.TempDir(), "poster.jpg")
			mustWriteFile(t, base, dest, "abcdefghij", 0o640)
			pubInfo, _ := os.Lstat(dest)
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
			err := removeRestoredDestQuarantined(fs, dest, "w35 unit", id)
			if tc.want == "" {
				require.NoError(t, err)
				statOrMissing(t, base, dest, false)
			} else {
				require.True(t, err != nil && mustReadOSFile(t, dest) == tc.body)
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
	t.Run("substitution-before-move", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX rename-over semantics")
		}
		base, dest := afero.NewOsFs(), filepath.Join(t.TempDir(), "poster.jpg")
		mustWriteFile(t, base, dest, "restored bytes", 0o640)
		pubInfo, _ := os.Lstat(dest)
		fs := &hookFS{Fs: base, onRename: func(oldname, newname string) error {
			if strings.Contains(newname, backupQuarantineSuffix) && !strings.Contains(oldname, backupQuarantineSuffix) {
				require.NoError(t, os.Remove(dest))
				require.NoError(t, os.WriteFile(dest, []byte("foreign plant substituted before the move"), 0o644))
			}
			return base.Rename(oldname, newname)
		}}
		var refused *BackupRemovalRefusedError
		require.ErrorAs(t, removeRestoredDestQuarantined(fs, dest, "w35 unit", restoredDestIdentityFrom(pubInfo)), &refused)
		require.True(t, strings.Contains(refused.Reason, "foreign bytes preserved") && mustReadOSFile(t, dest) == "foreign plant substituted before the move")
	})
	t.Run("known-metadata-and-gates", func(t *testing.T) {
		base, dest := afero.NewMemMapFs(), "/w35k/poster.jpg"
		mustWriteFile(t, base, "/w35k/published", "restored bytes", 0o644)
		pubInfo, _ := base.Stat("/w35k/published")
		mustWriteFile(t, base, dest, "foreign plant — much longer", 0o644)
		require.ErrorContains(t, removeRestoredDestQuarantined(base, dest, "w35 unit", restoredDestIdentityFrom(pubInfo)), "no longer matches the published restore object")
		require.NoError(t, base.MkdirAll("/w35g1", 0o755))
		require.ErrorContains(t, removeRestoredDestQuarantined(base, "/w35g1/never-existed", "w35 unit", restoredDestIdentity{}), "cannot bind restored destination")
		link := filepath.Join(t.TempDir(), "link")
		require.NoError(t, os.Symlink("nowhere", link))
		linkInfo, _ := os.Lstat(link)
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
				require.True(t, err == nil && healed == 0)
				statOrMissing(t, fs, dest, false)
			} else {
				var refused *RestoreSourceRefusedError
				restored, err := NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
				require.ErrorAs(t, err, &refused)
				require.True(t, errors.Is(err, ErrRestoreSourceRefused) && len(restored) == 0 && mustReadOSFile(t, dest) == "current")
			}
			info, err := os.Lstat(backup)
			require.True(t, err == nil && info.Mode()&os.ModeSymlink != 0 && mustReadOSFile(t, victim) == "protected" && len(readReplacements(t, repo, op.ID)) == 1)
		}
	})
	t.Run("osfs-nofollow-flag", func(t *testing.T) {
		if restoreSourceNoFollow == 0 {
			t.Skip("no portable O_NOFOLLOW flag")
		}
		root, base := t.TempDir(), afero.NewOsFs()
		backup, dest, flags := filepath.Join(root, "backup.bin"), filepath.Join(root, "dest.bin"), 0
		mustWriteFile(t, base, backup, "old", 0o640)
		mustWriteFile(t, base, dest, "current", 0o644)
		fs := &hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if name == backup {
				flags = flag
			}
			return base.OpenFile(name, flag, perm)
		}}
		require.True(t, copyRestoreBytes(fs, backup, dest) == nil && flags&restoreSourceNoFollow != 0 && p3ReadFile(t, fs, dest) == "old")
	})
	t.Run("default-nofollow", func(t *testing.T) {
		fs, backup := afero.NewMemMapFs(), "/bk/poster.jpg.dlbak"
		mustWriteFile(t, fs, backup, "orig", 0o600)
		f, err := openRestoreSourceNoFollow(fs, backup)
		require.True(t, err == nil && f.Close() == nil)
		_, err = openRestoreSourceNoFollow(fs, "/bk/absent.dlbak")
		require.ErrorIs(t, err, os.ErrNotExist)
		_, err = openRestoreSourceNoFollow(&hookFS{Fs: fs, onOpenFile: func(string, int, os.FileMode) (afero.File, error) { return nil, fsutil.ErrOpenNoFollowSymlink }}, backup)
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
	require.True(t, errors.Is(copyRestoreBytes(fs, backup, dest), ErrRestoreSourceRefused) && p3ReadFile(t, fs, dest) == "current" && p3ReadFile(t, fs, backup) == "other")
	statOrMissing(t, fs, dest+".rstr.1", false)
}
