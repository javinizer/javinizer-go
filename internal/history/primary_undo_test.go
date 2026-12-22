package history

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

type primaryUndoFixture struct {
	t    *testing.T
	db   *database.DB
	repo *database.BatchFileOperationRepository
	path string
	op   *models.BatchFileOperation
	fs   afero.Fs
}

func newPrimaryUndoFixture(t *testing.T) *primaryUndoFixture {
	t.Helper()
	if err := primaryUndoDurabilitySupported(); err != nil {
		t.Skip(err)
	}
	root := t.TempDir()
	f := &primaryUndoFixture{t: t, path: filepath.Join(root, "history.sqlite"), fs: afero.NewOsFs()}
	f.open()
	require.NoError(t, f.db.AutoMigrate(&models.BatchFileOperation{}, &models.Job{}))
	source, original := filepath.Join(root, "library", "movie.mkv"), filepath.Join(root, "incoming", "movie.mkv")
	require.NoError(t, os.MkdirAll(filepath.Dir(source), 0755))
	require.NoError(t, os.MkdirAll(filepath.Dir(original), 0755))
	require.NoError(t, os.WriteFile(source, []byte("synthetic primary video"), 0600))
	stamp := time.Unix(1700000000, 0)
	require.NoError(t, os.Chtimes(source, stamp, stamp))
	f.op = mustCreateOp(t, f.repo, &models.BatchFileOperation{
		BatchJobID: "cross-volume-undo", MovieID: "SYNTH-001", OriginalPath: original, NewPath: source,
		OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{filepath.Dir(source)}}),
	})
	t.Cleanup(func() {
		if f.db != nil {
			require.NoError(t, f.db.Close())
		}
	})
	return f
}

func (f *primaryUndoFixture) open() {
	f.t.Helper()
	var err error
	f.db, err = database.New(&database.Config{Type: "sqlite", DSN: f.path, LogLevel: "silent"})
	require.NoError(f.t, err)
	f.repo = database.NewBatchFileOperationRepository(f.db)
}
func (f *primaryUndoFixture) reopen() {
	f.t.Helper()
	require.NoError(f.t, f.db.Close())
	f.open()
	f.reload()
}
func (f *primaryUndoFixture) reload() {
	f.t.Helper()
	var err error
	f.op, err = f.repo.FindByID(context.Background(), f.op.ID)
	require.NoError(f.t, err)
}
func (f *primaryUndoFixture) journal() *models.PrimaryUndo {
	f.t.Helper()
	f.reload()
	g, err := models.ParseGeneratedFiles(f.op.GeneratedFiles)
	require.NoError(f.t, err)
	return g.PrimaryUndo
}
func (f *primaryUndoFixture) pause(state string) *models.PrimaryUndo {
	f.t.Helper()
	bad := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: state, after: true}
	require.Error(f.t, beginPrimaryUndo(context.Background(), f.fs, bad, f.op))
	require.True(f.t, bad.fired)
	return f.journal()
}
func (f *primaryUndoFixture) resume() error {
	f.t.Helper()
	j := f.journal()
	require.NotNil(f.t, j)
	return resumePrimaryUndo(context.Background(), f.fs, f.repo, f.op, j)
}
func (f *primaryUndoFixture) success() {
	f.t.Helper()
	require.Equal(f.t, "synthetic primary video", mustReadOSFile(f.t, f.op.OriginalPath))
	require.NoFileExists(f.t, f.op.NewPath)
	require.Equal(f.t, "done", f.journal().State)
}
func requireFiles(t *testing.T, exist, absent []string) {
	t.Helper()
	for _, p := range exist {
		require.FileExists(t, p)
	}
	for _, p := range absent {
		require.NoFileExists(t, p)
	}
}
func (f *primaryUndoFixture) setLedger(fn func(*models.GeneratedFilesJSON)) {
	f.t.Helper()
	g, err := models.ParseGeneratedFiles(f.op.GeneratedFiles)
	require.NoError(f.t, err)
	fn(&g)
	f.op.GeneratedFiles = models.MarshalLedgerJSON(g)
	require.NoError(f.t, f.repo.Update(context.Background(), f.op))
}
func (f *primaryUndoFixture) seedOldJob(withHook bool) *database.JobRepository {
	f.t.Helper()
	old := time.Now().Add(-48 * time.Hour)
	jobs := database.NewJobRepository(f.db)
	require.NoError(f.t, jobs.Create(context.Background(), &models.Job{ID: f.op.BatchJobID, Status: models.JobStatusOrganized, StartedAt: old, OrganizedAt: &old}))
	if withHook {
		jobs.SetOrganizedJobPruneHook(NewReplacementSweeper(f.fs, f.repo).PruneOperationBackups)
	}
	return jobs
}

func savePrimaryUndoHooks(t *testing.T) func() {
	t.Helper()
	open, pub, rem, syncP, randR, prep := restoreOpenReplacementSource, primaryUndoPublish, primaryUndoRemove, primaryUndoSyncParent, primaryUndoRandom, primaryUndoPrepareStage
	restore := func() {
		restoreOpenReplacementSource, primaryUndoPublish, primaryUndoRemove, primaryUndoSyncParent, primaryUndoRandom, primaryUndoPrepareStage = open, pub, rem, syncP, randR, prep
	}
	t.Cleanup(restore)
	return restore
}

func waitForReadyFile(t *testing.T, path string, out *bytes.Buffer) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("subprocess not ready: %s", out.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func startPrimaryUndoHelper(t *testing.T, testName string, env ...string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+testName+"$", "-test.v")
	cmd.Env = append(os.Environ(), env...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd, &out
}

func waitForReleaseFile(path string) error {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		time.Sleep(5 * time.Millisecond)
	}
	return errors.New("release timeout")
}

type primaryUndoFaultRepo struct {
	database.BatchFileOperationRepositoryInterface
	state        string
	after, fired bool
	hook         func(*models.PrimaryUndo)
	onlyHook     bool
}

func (r *primaryUndoFaultRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	target := false
	err := r.BatchFileOperationRepositoryInterface.UpdateJournalInTx(ctx, id, func(op *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		next, persist, err := fn(op)
		if err == nil && next.PrimaryUndo != nil && next.PrimaryUndo.State == r.state && !r.fired {
			r.fired, target = true, true
			if r.hook != nil {
				r.hook(next.PrimaryUndo)
			}
			if !r.after && !r.onlyHook {
				return next, false, errors.New("synthetic SQLite journal failure")
			}
		}
		return next, persist, err
	})
	if err == nil && target && r.after && !r.onlyHook {
		return errors.New("synthetic lost commit acknowledgement")
	}
	return err
}

func TestPrimaryUndoCopyFirstPreservesModeAndTime(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	before, err := os.Stat(f.op.NewPath)
	require.NoError(t, err)
	require.NoError(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
	f.success()
	info, err := os.Stat(f.op.OriginalPath)
	require.True(t, err == nil && before.Mode().Perm() == info.Mode().Perm() && info.ModTime().Unix() == 1700000000)
	f.reopen()
	result, err := NewReverter(f.fs, f.repo).revertFile(context.Background(), f.op)
	require.True(t, err == nil && result.Outcome == models.RevertOutcomeReverted && f.op.RevertStatus == models.RevertStatusReverted)
}

func TestPrimaryUndoSQLiteFailuresReopenAndResume(t *testing.T) {
	for _, state := range []string{"planned", "copying", "sealed", "published", "unlinking", "done"} {
		for _, after := range []bool{false, true} {
			t.Run(state+map[bool]string{false: "/before", true: "/after"}[after], func(t *testing.T) {
				f := newPrimaryUndoFixture(t)
				bad := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: state, after: after}
				require.Error(t, beginPrimaryUndo(context.Background(), f.fs, bad, f.op))
				require.True(t, bad.fired)
				f.reopen()
				j := f.journal()
				switch {
				case state == "planned" && !after:
					require.Nil(t, j)
					require.NoError(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
				case state == "copying" && !after:
					require.ErrorContains(t, f.resume(), "manual recovery")
					require.FileExists(t, f.op.NewPath)
					require.NoFileExists(t, f.op.OriginalPath)
					return
				case j.State == "unlinking":
					require.ErrorContains(t, f.resume(), "manual recovery")
					require.Equal(t, "unlinking", f.journal().State)
					require.FileExists(t, f.op.OriginalPath)
					return
				default:
					require.NoError(t, f.resume())
				}
				f.success()
			})
		}
	}
}

func TestPrimaryUndoPublishAndRemoveCrashCuts(t *testing.T) {
	for _, cut := range []string{"before-publish", "after-publish", "before-take", "after-take", "before-remove", "after-remove"} {
		t.Run(cut, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			restore := savePrimaryUndoHooks(t)
			origPub, origRem := primaryUndoPublish, primaryUndoRemove
			primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
				kind := "publish"
				if strings.Contains(dst, ".undo-remove.") {
					kind = "take"
				}
				if cut == "before-"+kind {
					return errors.New("synthetic process cut")
				}
				err := origPub(fs, src, dst)
				if err == nil && cut == "after-"+kind {
					return errors.New("synthetic process cut after rename")
				}
				return err
			}
			primaryUndoRemove = func(fs afero.Fs, p string) error {
				if cut == "before-remove" {
					return errors.New("synthetic process cut")
				}
				err := origRem(fs, p)
				if err == nil && cut == "after-remove" {
					return errors.New("synthetic process cut after unlink")
				}
				return err
			}
			require.Error(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
			restore()
			f.reopen()
			if f.journal().State == "unlinking" {
				require.ErrorContains(t, f.resume(), "manual recovery")
				require.True(t, f.journal().State == "unlinking")
				require.FileExists(t, f.op.OriginalPath)
			} else {
				require.NoError(t, f.resume())
				f.success()
			}
		})
	}
}

func TestPrimaryUndoRefusesSameBytesForeignSuccessors(t *testing.T) {
	for _, where := range []string{"source", "stage", "destination", "cleanup"} {
		t.Run(where, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			restore := savePrimaryUndoHooks(t)
			state := map[string]string{"source": "sealed", "stage": "sealed", "destination": "published", "cleanup": "done"}[where]
			if where == "cleanup" {
				primaryUndoRemove = func(afero.Fs, string) error { return errors.New("stop at cleanup") }
				require.Error(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
				restore()
			} else {
				require.Error(t, beginPrimaryUndo(context.Background(), f.fs, &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: state, after: true}, f.op))
			}
			j := f.journal()
			path := map[string]string{"source": j.Source, "stage": j.Stage, "destination": j.Destination, "cleanup": j.Cleanup}[where]
			info, err := os.Stat(path)
			require.NoError(t, err)
			saved := path + ".owner"
			require.NoError(t, os.Rename(path, saved))
			require.NoError(t, os.WriteFile(path, []byte("synthetic primary video"), info.Mode().Perm()))
			require.NoError(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
			f.reopen()
			require.Error(t, f.resume())
			require.Equal(t, "synthetic primary video", mustReadOSFile(t, path))
			require.FileExists(t, saved)
			if where != "cleanup" {
				require.FileExists(t, j.Source)
			}
		})
	}
}

func TestPrimaryUndoPublishSubstitutionRetainsLibraryAndForeign(t *testing.T) {
	for _, kind := range []string{"stage", "target"} {
		t.Run(kind, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			restore := savePrimaryUndoHooks(t)
			pub := primaryUndoPublish
			var foreign string
			primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
				if !strings.Contains(dst, ".undo-remove.") {
					foreign = dst
					if kind == "stage" {
						require.NoError(t, os.Rename(src, src+".owner"))
						require.NoError(t, os.WriteFile(src, []byte("foreign payload"), 0600))
					} else {
						require.NoError(t, os.WriteFile(dst, []byte("foreign payload"), 0600))
					}
				}
				return pub(fs, src, dst)
			}
			require.Error(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
			restore()
			f.reopen()
			require.Error(t, f.resume())
			require.Equal(t, "foreign payload", mustReadOSFile(t, foreign))
			require.FileExists(t, f.op.NewPath)
		})
	}
}

func TestPrimaryUndoLegacyOccupiedOriginalDoesNotAdoptBytes(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	require.NoError(t, os.WriteFile(f.op.OriginalPath, []byte("synthetic primary video"), 0600))
	result, err := revertPrimaryFileFS(context.Background(), f.fs, f.repo, f.op, func(string, string) {})
	require.True(t, err == nil && result.Reason == models.RevertReasonDestinationConflict && f.journal() == nil)
	requireFiles(t, []string{f.op.OriginalPath, f.op.NewPath}, nil)
}

func TestPrimaryUndoCompletedPublishErrorNeedsSealedIdentity(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	savePrimaryUndoHooks(t)
	pub := primaryUndoPublish
	primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
		err := pub(fs, src, dst)
		if err == nil && !strings.Contains(dst, ".undo-remove.") {
			return fsutil.ErrPublishCompleted
		}
		return err
	}
	require.NoError(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
	f.success()
}

func TestPrimaryUndoNativeCrossVolumeReverter(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	second := os.Getenv("JAVINIZER_TEST_SECOND_VOLUME")
	if second == "" {
		var err error
		second, err = os.Getwd()
		require.NoError(t, err)
	}
	other, err := os.MkdirTemp(second, "primary-undo-native-")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.RemoveAll(other)) })
	source := filepath.Join(other, "library", "movie.mkv")
	mustWriteFile(t, f.fs, source, "synthetic primary video", 0600)
	openID := func(p string) models.PrimaryUndoIdentity {
		fh, err := os.Open(p)
		require.NoError(t, err)
		defer fh.Close()
		id, _, err := primaryUndoIdentity(fh)
		require.NoError(t, err)
		return id
	}
	aID, bID := openID(source), openID(f.op.NewPath)
	if aID.Device == bID.Device {
		t.Skip("JAVINIZER_TEST_SECOND_VOLUME required on different volume")
	}
	require.NoError(t, os.Remove(f.op.NewPath))
	f.op.NewPath = source
	require.NoError(t, f.repo.UpdateNonJournalFields(context.Background(), f.op))
	result, err := NewReverter(f.fs, f.repo).revertFile(context.Background(), f.op)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeReverted, result.Outcome, result.Error)
	f.success()
	j := f.journal()
	require.Equal(t, aID, j.SourceIdentity)
	restoredID := openID(f.op.OriginalPath)
	require.True(t, primaryUndoSameObject(j.StageIdentity, restoredID))
	require.Equal(t, bID.Device, restoredID.Device)
	require.Equal(t, aID.Mode, restoredID.Mode)
}

func TestPrimaryUndoRealSQLiteFaultRetainsSealedSource(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	require.NoError(t, f.db.Exec(`CREATE TRIGGER fail_primary_undo_publish BEFORE UPDATE OF generated_files ON batch_file_operations WHEN NEW.generated_files LIKE '%"state":"published"%' BEGIN SELECT RAISE(ABORT, 'synthetic disk write failure'); END`).Error)
	require.ErrorContains(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op), "synthetic disk write failure")
	requireFiles(t, []string{f.op.OriginalPath, f.op.NewPath}, nil)
	require.Equal(t, "sealed", f.journal().State)
	require.NoError(t, f.db.Exec(`DROP TRIGGER fail_primary_undo_publish`).Error)
	f.reopen()
	require.NoError(t, f.resume())
	f.success()
}

func TestPrimaryUndoInterruptedCleanupRetainsTerminal(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	restore := savePrimaryUndoHooks(t)
	primaryUndoRemove = func(afero.Fs, string) error { return errors.New("retain first cleanup terminal") }
	require.Error(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
	first := f.journal().Cleanup
	require.FileExists(t, first)
	restore()
	f.reopen()
	require.ErrorContains(t, f.resume(), "manual recovery")
	require.Equal(t, first, f.journal().Cleanup)
	requireFiles(t, []string{first, f.op.OriginalPath}, nil)
}

func TestPrimaryUndoPostProofDestinationSwapRetainsLibrary(t *testing.T) {
	for _, when := range []string{"journal", "take"} {
		t.Run(when, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			savePrimaryUndoHooks(t)
			swap := func() {
				require.NoError(t, os.Rename(f.op.OriginalPath, f.op.OriginalPath+".owner"))
				require.NoError(t, os.WriteFile(f.op.OriginalPath, []byte("foreign new destination"), 0600))
			}
			var repo database.BatchFileOperationRepositoryInterface = f.repo
			pub := primaryUndoPublish
			if when == "journal" {
				repo = &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "unlinking", after: true, hook: func(*models.PrimaryUndo) { swap() }}
			} else {
				primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
					err := pub(fs, src, dst)
					if err == nil && strings.Contains(dst, ".undo-remove.") {
						swap()
					}
					return err
				}
			}
			require.Error(t, beginPrimaryUndo(context.Background(), f.fs, repo, f.op))
			j := f.journal()
			if when == "journal" {
				require.FileExists(t, j.Source)
			} else {
				require.FileExists(t, j.Cleanup)
			}
			require.Equal(t, "foreign new destination", mustReadOSFile(t, j.Destination))
			require.FileExists(t, j.Destination+".owner")
		})
	}
}

func TestPrimaryUndoSealedCopyDoesNotAcceptMissingLibraryBeforeCleanup(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	f.pause("published")
	require.NoError(t, os.Rename(f.op.NewPath, f.op.NewPath+".external"))
	f.reopen()
	require.Error(t, f.resume())
	requireFiles(t, []string{f.op.OriginalPath, f.op.NewPath + ".external"}, nil)
	require.Equal(t, "published", f.journal().State)
}

func TestPrimaryUndoDanglingOriginalOccupantRetained(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	mustSymlink(t, "does-not-exist", f.op.OriginalPath)
	require.Error(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
	target, err := os.Readlink(f.op.OriginalPath)
	require.True(t, err == nil && target == "does-not-exist" && f.journal() == nil)
	require.FileExists(t, f.op.NewPath)
}

type primaryUndoBlockingFile struct {
	afero.File
	entered chan struct{}
	resume  <-chan struct{}
	once    *sync.Once
}

func (f *primaryUndoBlockingFile) Read(p []byte) (int, error) {
	f.once.Do(func() { close(f.entered); <-f.resume })
	return f.File.Read(p)
}
func (f *primaryUndoBlockingFile) Fd() uintptr { return f.File.(interface{ Fd() uintptr }).Fd() }

func TestPrimaryUndoStreamingDoesNotHoldSQLiteWriter(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	other, err := database.New(&database.Config{Type: "sqlite", DSN: f.path, LogLevel: "silent"})
	require.NoError(t, err)
	defer other.Close()
	otherRepo := database.NewBatchFileOperationRepository(other)
	savePrimaryUndoHooks(t)
	entered, release, origOpen := make(chan struct{}), make(chan struct{}), restoreOpenReplacementSource
	var once sync.Once
	restoreOpenReplacementSource = func(fs afero.Fs, path string) (afero.File, error) {
		file, err := origOpen(fs, path)
		if err == nil && path == f.op.NewPath {
			return &primaryUndoBlockingFile{File: file, entered: entered, resume: release, once: &once}, nil
		}
		return file, err
	}
	done := make(chan error, 1)
	go func() { done <- beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op) }()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = otherRepo.UpdateJournalInTx(ctx, f.op.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		ledger, e := models.ParseGeneratedFiles(current.GeneratedFiles)
		ledger.Roots = append(ledger.Roots, "unrelated-concurrent-root")
		return ledger, true, e
	})
	close(release)
	require.True(t, err == nil && <-done == nil)
	f.success()
	ledger, err := models.ParseGeneratedFiles(f.op.GeneratedFiles)
	require.True(t, err == nil)
	require.Contains(t, ledger.Roots, "unrelated-concurrent-root")
}

func TestPrimaryUndoPruneFenceAndTerminalStatusPreventAdmission(t *testing.T) {
	for _, kind := range []string{"pruning", "terminal"} {
		t.Run(kind, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			if kind == "pruning" {
				require.NoError(t, f.db.Create(&models.Job{ID: f.op.BatchJobID, Status: models.JobStatus("pruning")}).Error)
			} else {
				require.NoError(t, f.repo.UpdateRevertStatus(context.Background(), f.op.ID, models.RevertStatusReverted))
			}
			require.Error(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
			requireFiles(t, []string{f.op.NewPath}, []string{f.op.OriginalPath})
			require.Nil(t, f.journal())
		})
	}
}

func TestPrimaryUndoCancellationBoundariesRetainRecovery(t *testing.T) {
	for _, cut := range []string{"before-copy", "before-metadata", "before-publish", "after-publish", "after-publish-error", "after-take-error", "destination-hash", "source-hash", "after-claim-source-hash", "before-take", "claimed-hash", "before-unlink", "after-unlink"} {
		t.Run(cut, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			state := "published"
			if cut == "before-copy" || cut == "before-metadata" {
				state = "planned"
			} else if cut == "before-publish" || cut == "after-publish" || cut == "after-publish-error" {
				state = "sealed"
			}
			j := f.pause(state)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			restore := savePrimaryUndoHooks(t)
			open, pub, rem, syncP := restoreOpenReplacementSource, primaryUndoPublish, primaryUndoRemove, primaryUndoSyncParent
			fired, canceledSyncs, opens := false, 0, map[string]int{}
			stop := func() { fired = true; cancel() }
			restoreOpenReplacementSource = func(fs afero.Fs, path string) (afero.File, error) {
				file, err := open(fs, path)
				if err != nil {
					return nil, err
				}
				opens[path]++
				at := opens[path]
				if cut == "before-copy" && path == j.Source {
					stop()
				}
				return &primaryUndoFaultFile{File: file, fail: func(op string, n int) error {
					claim := strings.Contains(path, ".undo-remove.")
					if !fired && ((cut == "before-metadata" && path == j.Source && op == "stat" && n == 5) ||
						(cut == "before-publish" && path == j.Stage && at == 1 && op == "close") ||
						(cut == "destination-hash" && path == j.Destination && op == "read") ||
						(cut == "source-hash" && path == j.Source && op == "read") ||
						(cut == "after-claim-source-hash" && path == j.Source && at == 3 && op == "read") ||
						(cut == "before-take" && path == j.Source && at == 3 && op == "close") ||
						(cut == "claimed-hash" && claim && op == "read") ||
						(cut == "before-unlink" && claim && at == 3 && op == "close")) {
						stop()
					}
					return nil
				}}, nil
			}
			primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
				err := pub(fs, src, dst)
				if err == nil && src == j.Stage && (cut == "after-publish" || cut == "after-publish-error") {
					stop()
				}
				if err == nil && ((cut == "after-publish-error" && src == j.Stage) || (cut == "after-take-error" && src == j.Source)) {
					stop()
					return fsutil.ErrPublishCompleted
				}
				return err
			}
			primaryUndoRemove = func(fs afero.Fs, p string) error {
				err := rem(fs, p)
				if err == nil && cut == "after-unlink" {
					stop()
				}
				return err
			}
			primaryUndoSyncParent = func(p string) error {
				if ctx.Err() != nil {
					canceledSyncs++
				}
				return syncP(p)
			}
			err := resumePrimaryUndo(ctx, f.fs, f.repo, f.op, j)
			require.True(t, fired, cut)
			require.ErrorIs(t, err, context.Canceled)
			if cut == "after-take-error" {
				require.ErrorIs(t, err, fsutil.ErrPublishCompleted)
			}
			if cut == "after-publish" || cut == "after-publish-error" || cut == "after-take-error" || cut == "claimed-hash" || cut == "before-unlink" || cut == "after-unlink" {
				require.Positive(t, canceledSyncs)
			}
			restore()
			f.reopen()
			saved, beforeRetry := f.journal(), f.op.GeneratedFiles
			if saved.State == "unlinking" {
				require.Equal(t, "synthetic primary video", mustReadOSFile(t, saved.Destination))
				switch cut {
				case "claimed-hash", "before-unlink", "after-take-error":
					require.Equal(t, "synthetic primary video", mustReadOSFile(t, saved.Cleanup))
					require.NoFileExists(t, saved.Source)
				case "after-unlink":
					requireFiles(t, nil, []string{saved.Source, saved.Cleanup})
				default:
					requireFiles(t, []string{saved.Source}, []string{saved.Cleanup})
				}
				require.ErrorContains(t, f.resume(), "manual recovery")
				f.reload()
				require.Equal(t, beforeRetry, f.op.GeneratedFiles)
			} else {
				require.FileExists(t, saved.Source)
				if cut == "before-copy" || cut == "before-metadata" || cut == "before-publish" {
					require.NoFileExists(t, saved.Destination)
				}
				require.NoError(t, f.resume())
				f.success()
			}
		})
	}
}

func TestPrimaryUndoCanceledEntryDoesNotRotateOrOpen(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	j := f.pause("copying")
	before := f.op.GeneratedFiles
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, resumePrimaryUndo(ctx, nil, nil, f.op, j), context.Canceled)
	require.ErrorIs(t, copyPrimaryUndo(ctx, nil, nil, nil, nil), context.Canceled)
	require.ErrorIs(t, beginPrimaryUndo(ctx, nil, nil, nil), context.Canceled)
	require.Equal(t, before, f.op.GeneratedFiles)
	require.Empty(t, j.SupersededStages)
	f.reopen()
	require.NoError(t, f.resume())
	f.success()
}

func TestPrimaryUndoSupersededCancellationRetainsClaims(t *testing.T) {
	for _, cut := range []string{"destination-hash", "before-take", "after-take", "after-take-error", "before-unlink", "after-unlink"} {
		t.Run(cut, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			j := f.pause("copying")
			stopAfterRemoval := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "primary_removed", after: true}
			require.Error(t, resumePrimaryUndo(context.Background(), f.fs, stopAfterRemoval, f.op, j))
			require.True(t, stopAfterRemoval.fired)
			j = f.journal()
			require.Len(t, j.SupersededStages, 1)
			stage := j.SupersededStages[0]
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			restore := savePrimaryUndoHooks(t)
			open, pub, rem, syncP := restoreOpenReplacementSource, primaryUndoPublish, primaryUndoRemove, primaryUndoSyncParent
			fired, canceledSyncs, destOpens := false, 0, 0
			stop := func() { fired = true; cancel() }
			restoreOpenReplacementSource = func(fs afero.Fs, path string) (afero.File, error) {
				file, err := open(fs, path)
				if err != nil {
					return nil, err
				}
				if path == j.Destination {
					destOpens++
				}
				at := destOpens
				return &primaryUndoFaultFile{File: file, fail: func(op string, _ int) error {
					if !fired && path == j.Destination &&
						((cut == "destination-hash" && op == "read") ||
							(cut == "before-take" && at == 3 && op == "close") ||
							(cut == "before-unlink" && at == 5 && op == "close")) {
						stop()
					}
					return nil
				}}, nil
			}
			primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
				err := pub(fs, src, dst)
				if err == nil && src == stage.Path && (cut == "after-take" || cut == "after-take-error") {
					stop()
					if cut == "after-take-error" {
						return fsutil.ErrPublishCompleted
					}
				}
				return err
			}
			primaryUndoRemove = func(fs afero.Fs, p string) error {
				err := rem(fs, p)
				if err == nil && cut == "after-unlink" {
					stop()
				}
				return err
			}
			primaryUndoSyncParent = func(p string) error {
				if ctx.Err() != nil {
					canceledSyncs++
				}
				return syncP(p)
			}
			err := resumePrimaryUndo(ctx, f.fs, f.repo, f.op, j)
			require.True(t, fired)
			require.ErrorIs(t, err, context.Canceled)
			if cut == "after-take-error" {
				require.ErrorIs(t, err, fsutil.ErrPublishCompleted)
			}
			if cut == "after-take" || cut == "after-take-error" || cut == "before-unlink" || cut == "after-unlink" {
				require.Positive(t, canceledSyncs)
			}
			restore()
			f.reopen()
			saved := f.journal()
			require.Equal(t, "primary_removed", saved.State)
			require.Len(t, saved.SupersededStages, 1)
			require.Equal(t, "synthetic primary video", mustReadOSFile(t, saved.Destination))
			require.NoFileExists(t, saved.Source)
			stage = saved.SupersededStages[0]
			if cut == "destination-hash" {
				require.Empty(t, stage.Cleanup)
				require.FileExists(t, stage.Path)
				require.NoError(t, f.resume())
				f.success()
				return
			}
			require.NotEmpty(t, stage.Cleanup)
			if cut == "before-take" {
				require.FileExists(t, stage.Path)
				require.NoFileExists(t, stage.Cleanup)
			} else {
				require.NoFileExists(t, stage.Path)
				if cut == "after-unlink" {
					require.NoFileExists(t, stage.Cleanup)
				} else {
					require.FileExists(t, stage.Cleanup)
				}
			}
			beforeRetry := f.op.GeneratedFiles
			require.ErrorContains(t, f.resume(), "manual recovery")
			f.reload()
			require.Equal(t, beforeRetry, f.op.GeneratedFiles)
		})
	}
}

func TestPrimaryUndoCleanupTakeRestampedMutationRetained(t *testing.T) {
	for _, timing := range []string{"before-take", "after-take", "claimed-hash", "final-witness"} {
		t.Run(timing, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			info, err := os.Stat(f.op.NewPath)
			require.NoError(t, err)
			mutated := bytes.Repeat([]byte("x"), int(info.Size()))
			writer, err := os.OpenFile(f.op.NewPath, os.O_RDWR, 0)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, writer.Close()) })
			change := func(path string) {
				n, err := writer.WriteAt(mutated, 0)
				require.NoError(t, err)
				require.Equal(t, len(mutated), n)
				require.NoError(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
			}
			savePrimaryUndoHooks(t)
			pub, open := primaryUndoPublish, restoreOpenReplacementSource
			fired, changed, claim, claimOpens := false, false, "", 0
			primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
				if src != f.op.NewPath || !strings.Contains(dst, ".undo-remove.") {
					return pub(fs, src, dst)
				}
				fired, claim = true, dst
				if timing == "before-take" {
					change(src)
					changed = true
				}
				err := pub(fs, src, dst)
				if err == nil && timing == "after-take" {
					change(dst)
					changed = true
				}
				return err
			}
			restoreOpenReplacementSource = func(fs afero.Fs, path string) (afero.File, error) {
				file, err := open(fs, path)
				if err != nil || claim == "" || path != claim {
					return file, err
				}
				claimOpens++
				if timing == "final-witness" && claimOpens == 3 {
					change(claim)
					changed = true
				}
				if timing == "claimed-hash" {
					return &primaryUndoFaultFile{File: file, afterRead: func() {
						if !changed {
							change(claim)
							changed = true
						}
					}}, nil
				}
				return file, nil
			}
			require.Error(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
			require.True(t, fired && changed)
			f.reopen()
			j, beforeRetry := f.journal(), f.op.GeneratedFiles
			require.Equal(t, "unlinking", j.State)
			require.Equal(t, mutated, []byte(mustReadOSFile(t, j.Cleanup)))
			require.NoFileExists(t, j.Source)
			require.Equal(t, "synthetic primary video", mustReadOSFile(t, j.Destination))
			require.ErrorContains(t, f.resume(), "manual recovery")
			f.reload()
			require.Equal(t, beforeRetry, f.op.GeneratedFiles)
			require.Equal(t, mutated, []byte(mustReadOSFile(t, j.Cleanup)))
		})
	}
}

func TestPrimaryUndoCompositionUnprovenPublicationPrecedesResume(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	j := f.pause("published")
	sidecar := filepath.Join(filepath.Dir(j.Source), "unproven.jpg")
	require.NoError(t, os.WriteFile(sidecar, []byte("unproven synthetic sidecar"), 0600))
	f.setLedger(func(l *models.GeneratedFilesJSON) {
		l.PlannedDeletes = append(l.PlannedDeletes, models.DeleteEntry{Path: sidecar, RecoveryUnproven: true})
	})
	before := f.op.GeneratedFiles
	sourceInfo, err := os.Stat(j.Source)
	require.NoError(t, err)
	result, err := NewReverter(f.fs, f.repo).revertFile(context.Background(), f.op)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
	require.Contains(t, result.Error, "manual recovery")
	f.reload()
	requireOnlyUndoAdmissionChanged(t, before, f.op.GeneratedFiles)
	require.Equal(t, models.RevertStatusApplied, f.op.RevertStatus)
	after, err := os.Stat(j.Source)
	require.NoError(t, err)
	require.True(t, os.SameFile(sourceInfo, after))
	for _, p := range []string{j.Source, j.Destination} {
		require.Equal(t, "synthetic primary video", mustReadOSFile(t, p))
	}
	require.Equal(t, "unproven synthetic sidecar", mustReadOSFile(t, sidecar))
	claims, err := filepath.Glob(j.Source + ".undo-remove.*")
	require.NoError(t, err)
	require.Empty(t, claims)
	require.NoError(t, os.Remove(sidecar))
	result, err = NewReverter(f.fs, f.repo).revertFile(context.Background(), f.op)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeReverted, result.Outcome, result.Error)
	f.success()
}

func TestPrimaryUndoCompositionContradictoryResidentOwnershipRefuses(t *testing.T) {
	for _, state := range []string{"copying", "published"} {
		t.Run(state, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			j := f.pause(state)
			f.setLedger(func(l *models.GeneratedFilesJSON) { l.PrimaryResident = true })
			before := f.op.GeneratedFiles
			sourceInfo, err := os.Stat(j.Source)
			require.NoError(t, err)
			result, err := NewReverter(f.fs, f.repo).revertFile(context.Background(), f.op)
			require.NoError(t, err)
			require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
			require.Contains(t, result.Error, "conflicting resident")
			f.reload()
			requireOnlyUndoAdmissionChanged(t, before, f.op.GeneratedFiles)
			require.Equal(t, models.RevertStatusApplied, f.op.RevertStatus)
			after, err := os.Stat(j.Source)
			require.NoError(t, err)
			require.True(t, os.SameFile(sourceInfo, after))
			require.Equal(t, "synthetic primary video", mustReadOSFile(t, j.Source))
			if state == "copying" {
				require.FileExists(t, j.Stage)
				require.NoFileExists(t, j.Destination)
			} else {
				require.FileExists(t, j.Destination)
			}
			claims, err := filepath.Glob(j.Source + ".undo-remove.*")
			require.NoError(t, err)
			require.Empty(t, claims)
		})
	}
}

func TestPrimaryUndoCompositionFreshResidentClaimBlocksJournalCAS(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	j := f.pause("published")
	stale := *f.op
	f.setLedger(func(l *models.GeneratedFilesJSON) { l.PrimaryResident = true })
	before := f.op.GeneratedFiles
	require.ErrorContains(t, primaryUndoState(context.Background(), f.repo, &stale, j, "unlinking"), "conflicting resident")
	f.reload()
	require.Equal(t, before, f.op.GeneratedFiles)
	require.FileExists(t, j.Source)
	require.FileExists(t, j.Destination)
}

type primaryUndoReaderFunc func([]byte) (int, error)
type primaryUndoWriterFunc func([]byte) (int, error)
type primaryUndoNoFastReader struct{ io.Reader }
type primaryUndoNoFastWriter struct{ io.Writer }

func (f primaryUndoReaderFunc) Read(p []byte) (int, error)        { return f(p) }
func (f primaryUndoWriterFunc) Write(p []byte) (int, error)       { return f(p) }
func (primaryUndoNoFastReader) WriteTo(io.Writer) (int64, error)  { panic("WriterTo bypass") }
func (primaryUndoNoFastWriter) ReadFrom(io.Reader) (int64, error) { panic("ReaderFrom bypass") }

func TestPrimaryUndoContextStreamingBoundsAndErrors(t *testing.T) {
	for _, phase := range []string{"normal", "before-read", "after-read", "after-write", "eof", "read-error", "write-error", "short-write"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			payload := bytes.Repeat([]byte("x"), primaryUndoCopyChunk*3)
			source, reads, writes, fault := bytes.NewReader(payload), 0, 0, errors.New("synthetic underlying I/O error")
			var destination bytes.Buffer
			reader := primaryUndoReaderFunc(func(p []byte) (int, error) {
				require.NoError(t, ctx.Err())
				require.LessOrEqual(t, len(p), primaryUndoCopyChunk)
				reads++
				if phase == "eof" || phase == "read-error" {
					cancel()
					if phase == "eof" {
						return 0, io.EOF
					}
					return 0, fault
				}
				n, err := source.Read(p)
				if phase == "after-read" {
					cancel()
				}
				return n, err
			})
			writer := primaryUndoWriterFunc(func(p []byte) (int, error) {
				require.NoError(t, ctx.Err())
				writes++
				if phase == "short-write" {
					return 0, nil
				}
				if phase == "write-error" {
					cancel()
					return 0, fault
				}
				n, err := destination.Write(p)
				if phase == "after-write" {
					cancel()
				}
				return n, err
			})
			if phase == "before-read" {
				cancel()
			}
			n, err := primaryUndoCopyContext(ctx, primaryUndoNoFastWriter{writer}, primaryUndoNoFastReader{reader})
			switch phase {
			case "normal":
				require.NoError(t, err)
				require.Equal(t, int64(len(payload)), n)
				require.Equal(t, payload, destination.Bytes())
			case "short-write":
				require.ErrorIs(t, err, io.ErrShortWrite)
			default:
				require.ErrorIs(t, err, context.Canceled)
				require.LessOrEqual(t, reads, 1)
				require.LessOrEqual(t, writes, 1)
				if phase == "read-error" || phase == "write-error" {
					require.ErrorIs(t, err, fault)
				}
				if phase != "after-write" {
					require.Zero(t, destination.Len())
				}
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n, err := (primaryUndoContextWriter{ctx: ctx, dst: io.Discard}).Write([]byte("must not write"))
	require.Zero(t, n)
	require.ErrorIs(t, err, context.Canceled)
}

func TestPrimaryUndoCanceledMutationStillSyncsAndPreservesErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	original, syncFailure, calls := errors.New("original failure"), errors.New("sync failure"), 0
	savePrimaryUndoHooks(t)
	primaryUndoSyncParent = func(p string) error { require.Equal(t, "synthetic-mutated-path", p); calls++; return syncFailure }
	require.NoError(t, primaryUndoCanceledMutation(ctx, "", nil))
	require.Same(t, original, primaryUndoCanceledMutation(ctx, "", original))
	require.Same(t, original, primaryUndoCanceledMutation(ctx, "synthetic-mutated-path", original))
	cancel()
	require.ErrorIs(t, primaryUndoCanceledMutation(ctx, "", nil), context.Canceled)
	err := primaryUndoCanceledMutation(ctx, "", original)
	require.ErrorIs(t, err, original)
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, calls)
	err = primaryUndoCanceledMutation(ctx, "synthetic-mutated-path", original)
	require.ErrorIs(t, err, original)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, err, syncFailure)
	require.Equal(t, 1, calls)
}

func TestPrimaryUndoLateHandleStatFailuresRetainData(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		failAt      int
		useSource   bool
	}{
		{"hash-identity", "sealed", 3, false},
		{"hash-witness", "sealed", 4, false},
		{"copy-identity", "planned", 4, true},
		{"copy-witness", "planned", 5, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			j := f.pause(tc.state)
			savePrimaryUndoHooks(t)
			open, target, fired := restoreOpenReplacementSource, j.Stage, false
			if tc.useSource {
				target = j.Source
			}
			restoreOpenReplacementSource = func(fs afero.Fs, path string) (afero.File, error) {
				file, err := open(fs, path)
				if err != nil || path != target {
					return file, err
				}
				return &primaryUndoFaultFile{File: file, fail: func(op string, n int) error {
					if op == "stat" && n == tc.failAt {
						fired = true
						return errPrimaryUndoFault
					}
					return nil
				}}, nil
			}
			var err error
			if tc.state == "sealed" {
				err = primaryUndoVerify(context.Background(), f.fs, j.Stage, j.StageIdentity, j.SHA256)
			} else {
				err = copyPrimaryUndo(context.Background(), f.fs, f.repo, f.op, j)
			}
			require.ErrorIs(t, err, errPrimaryUndoFault)
			require.True(t, fired)
			require.FileExists(t, j.Source)
			require.NoFileExists(t, j.Destination)
			require.Equal(t, "synthetic primary video", mustReadOSFile(t, j.Source))
		})
	}
}

func TestPrimaryUndoNamedWitnessRestampRefusesStage(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	j := f.pause("sealed")
	info, err := os.Stat(j.Stage)
	require.NoError(t, err)
	replacement := []byte("new media bytes!!!!!!!!")
	require.Equal(t, int64(len(replacement)), info.Size())
	savePrimaryUndoHooks(t)
	open, opens, mutations := restoreOpenReplacementSource, 0, 0
	restoreOpenReplacementSource = func(fs afero.Fs, path string) (afero.File, error) {
		file, err := open(fs, path)
		if err != nil || path != j.Stage {
			return file, err
		}
		opens++
		if opens != 2 {
			return file, nil
		}
		return &primaryUndoFaultFile{File: file, fail: func(op string, n int) error {
			if op == "stat" && n == 2 {
				time.Sleep(time.Millisecond)
				require.NoError(t, os.WriteFile(j.Stage, replacement, info.Mode().Perm()))
				require.NoError(t, os.Chtimes(j.Stage, info.ModTime(), info.ModTime()))
				mutations++
			}
			return nil
		}}, nil
	}
	require.ErrorContains(t, primaryUndoVerify(context.Background(), f.fs, j.Stage, j.StageIdentity, j.SHA256), "after hashing")
	require.Equal(t, 1, mutations)
	require.FileExists(t, j.Source)
	require.NoFileExists(t, j.Destination)
	require.Equal(t, string(replacement), mustReadOSFile(t, j.Stage))
}

func TestPrimaryUndoResumeGenerationRefusalPreservesJournal(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	j := f.pause("copying")
	before := f.op.GeneratedFiles
	savePrimaryUndoHooks(t)
	primaryUndoRandom = strings.NewReader("")
	require.Error(t, resumePrimaryUndo(context.Background(), f.fs, f.repo, f.op, j))
	f.reload()
	require.Equal(t, before, f.op.GeneratedFiles)
	require.FileExists(t, j.Source)
	require.FileExists(t, j.Stage)
}

func TestPrimaryUndoSupersededCleanupProofFailuresKeepClaims(t *testing.T) {
	for _, fault := range []string{"open", "close", "token", "terminal-open", "terminal-close", "destination-witness"} {
		t.Run(fault, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			j := f.pause("copying")
			stop := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "primary_removed", after: true}
			require.Error(t, resumePrimaryUndo(context.Background(), f.fs, stop, f.op, j))
			require.True(t, stop.fired)
			j = f.journal()
			stage := j.SupersededStages[0]
			savePrimaryUndoHooks(t)
			open, pub := restoreOpenReplacementSource, primaryUndoPublish
			restoreOpenReplacementSource = func(fs afero.Fs, path string) (afero.File, error) {
				initial, terminal := path == stage.Path, strings.HasPrefix(path, stage.Path+".undo-remove.")
				if (fault == "open" && initial) || (fault == "terminal-open" && terminal) {
					return nil, errPrimaryUndoFault
				}
				file, err := open(fs, path)
				if err != nil {
					return nil, err
				}
				if (fault == "close" && initial) || (fault == "terminal-close" && terminal) {
					return &primaryUndoFaultFile{File: file, fail: func(op string, _ int) error {
						if op == "close" {
							return errPrimaryUndoFault
						}
						return nil
					}}, nil
				}
				return file, nil
			}
			if fault == "token" {
				primaryUndoRandom = strings.NewReader("")
			}
			if fault == "destination-witness" {
				info, err := os.Stat(j.Destination)
				require.NoError(t, err)
				primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
					err := pub(fs, src, dst)
					if err == nil {
						time.Sleep(time.Millisecond)
						require.NoError(t, os.WriteFile(j.Destination, []byte("new media bytes!!!!!!!!"), info.Mode().Perm()))
						require.NoError(t, os.Chtimes(j.Destination, info.ModTime(), info.ModTime()))
					}
					return err
				}
			}
			require.Error(t, cleanupSupersededPrimaryUndo(context.Background(), f.fs, f.repo, f.op, j))
			saved := f.journal()
			require.Len(t, saved.SupersededStages, 1)
			require.Equal(t, "primary_removed", saved.State)
			require.True(t, models.PrimaryUndoNeedsRetention(*f.op))
			if strings.HasPrefix(fault, "terminal-") || fault == "destination-witness" {
				require.FileExists(t, saved.SupersededStages[0].Cleanup)
			} else {
				require.FileExists(t, stage.Path)
			}
			expected := "synthetic primary video"
			if fault == "destination-witness" {
				expected = "new media bytes!!!!!!!!"
			}
			require.Equal(t, expected, mustReadOSFile(t, j.Destination))
		})
	}
}

func TestPrimaryUndoWeakMutationWitnessRefused(t *testing.T) {
	file, err := afero.NewMemMapFs().Create("synthetic-weak-witness")
	require.NoError(t, err)
	defer file.Close()
	_, err = primaryUndoObserveChange(file)
	require.ErrorContains(t, err, "native mutation witness")
}

func TestPrimaryUndoReverterAdmissionFailurePreservesPrimary(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	renamed, cleaned := false, false
	fs := &hookFS{Fs: f.fs, onRename: func(source, dest string) error {
		renamed = true
		return &os.LinkError{Op: "rename", Old: source, New: dest, Err: syscall.EXDEV}
	}}
	fault := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "planned"}
	result, err := revertPrimaryFileFS(context.Background(), fs, fault, f.op, func(string, string) { cleaned = true })
	require.True(t, err == nil && result.Outcome == models.RevertOutcomeFailed && renamed && fault.fired && !cleaned && f.journal() == nil)
	requireFiles(t, []string{f.op.NewPath}, []string{f.op.OriginalPath})
}

func TestPrimaryUndoDirectoryCompositionContradictionsSurviveReopen(t *testing.T) {
	for _, state := range []string{"copying", "published", "done"} {
		for _, resident := range []bool{false, true} {
			for _, withHook := range []bool{false, true} {
				t.Run(state+map[bool]string{false: "/no-resident", true: "/resident"}[resident]+map[bool]string{false: "/no-hook", true: "/hook"}[withHook], func(t *testing.T) {
					f := newPrimaryUndoFixture(t)
					pauseState := state
					if state == "done" {
						pauseState = "published"
					}
					j := f.pause(pauseState)
					if state == "done" {
						require.NoError(t, f.resume())
						j = f.journal()
					}
					f.setLedger(func(l *models.GeneratedFilesJSON) {
						l.PrimaryResident = resident
						l.DirectoryMove = &models.DirectoryMove{Original: filepath.Join(filepath.Dir(j.Destination), "missing-original"), Locations: []string{filepath.Join(filepath.Dir(j.Source), "missing-current")}}
					})
					before, contents, identities := f.op.GeneratedFiles, map[string][]byte{}, map[string]os.FileInfo{}
					for _, p := range []string{j.Source, j.Stage, j.Destination} {
						info, err := os.Stat(p)
						if os.IsNotExist(err) {
							continue
						}
						require.NoError(t, err)
						identities[p] = info
						contents[p], err = os.ReadFile(p)
						require.NoError(t, err)
					}
					f.reopen()
					result, err := NewReverter(f.fs, f.repo).revertFile(context.Background(), f.op)
					require.NoError(t, err)
					require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
					require.Contains(t, result.Error, "conflicting resident")
					require.Contains(t, result.Error, "manual recovery")
					require.NoError(t, f.seedOldJob(withHook).DeleteOrganizedOlderThan(context.Background(), time.Now().Add(-24*time.Hour)))
					f.reopen()
					requireOnlyUndoAdmissionChanged(t, before, f.op.GeneratedFiles)
					require.Equal(t, models.RevertStatusApplied, f.op.RevertStatus)
					job, err := database.NewJobRepository(f.db).FindByID(context.Background(), f.op.BatchJobID)
					require.NoError(t, err)
					require.Equal(t, models.JobStatusOrganized, job.Status)
					for _, p := range []string{j.Source, j.Stage, j.Destination} {
						info, err := os.Stat(p)
						if identities[p] == nil {
							require.True(t, os.IsNotExist(err), p)
							continue
						}
						require.NoError(t, err)
						require.True(t, os.SameFile(identities[p], info), p)
						require.Equal(t, string(contents[p]), mustReadOSFile(t, p), p)
					}
					claims, err := filepath.Glob(j.Source + ".undo-remove.*")
					require.NoError(t, err)
					require.Empty(t, claims)
				})
			}
		}
	}
}

func TestPrimaryUndoDirectoryCompositionFreshClaimBlocksCAS(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	j := f.pause("published")
	stale := *f.op
	f.setLedger(func(l *models.GeneratedFilesJSON) {
		l.DirectoryMove = &models.DirectoryMove{Original: "synthetic-directory-claim"}
	})
	before := f.op.GeneratedFiles
	f.reopen()
	require.ErrorContains(t, primaryUndoState(context.Background(), f.repo, &stale, j, "unlinking"), "conflicting resident")
	f.reopen()
	require.Equal(t, before, f.op.GeneratedFiles)
	require.Equal(t, models.RevertStatusApplied, f.op.RevertStatus)
	for _, p := range []string{j.Source, j.Destination} {
		require.Equal(t, "synthetic primary video", mustReadOSFile(t, p))
	}
}

var errPrimaryUndoFault = errors.New("synthetic primary Undo fault")

type primaryUndoFaultFile struct {
	afero.File
	fail      func(string, int) error
	calls     map[string]int
	afterRead func()
}

func (f *primaryUndoFaultFile) fault(op string) error {
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[op]++
	if f.fail != nil {
		return f.fail(op, f.calls[op])
	}
	return nil
}
func (f *primaryUndoFaultFile) Stat() (os.FileInfo, error) {
	if e := f.fault("stat"); e != nil {
		return nil, e
	}
	return f.File.Stat()
}
func (f *primaryUndoFaultFile) Read(p []byte) (int, error) {
	if e := f.fault("read"); e != nil {
		return 0, e
	}
	n, e := f.File.Read(p)
	if f.afterRead != nil {
		f.afterRead()
	}
	return n, e
}
func (f *primaryUndoFaultFile) Write(p []byte) (int, error) {
	if e := f.fault("write"); e != nil {
		return 0, e
	}
	return f.File.Write(p)
}
func (f *primaryUndoFaultFile) Truncate(n int64) error {
	if e := f.fault("truncate"); e != nil {
		return e
	}
	return f.File.Truncate(n)
}
func (f *primaryUndoFaultFile) Close() error {
	fault := f.fault("close")
	err := f.File.Close()
	if fault != nil {
		return fault
	}
	return err
}
func (f *primaryUndoFaultFile) Fd() uintptr { return f.File.(interface{ Fd() uintptr }).Fd() }

type primaryUndoFaultFS struct {
	afero.Fs
	open  func(string, int, afero.File) (afero.File, error)
	lstat func(string) error
}

func (f *primaryUndoFaultFS) OpenFile(p string, flags int, mode os.FileMode) (afero.File, error) {
	file, err := f.Fs.OpenFile(p, flags, mode)
	if err != nil {
		return nil, err
	}
	if f.open != nil {
		wrapped, err := f.open(p, flags, file)
		if err != nil {
			file.Close()
		}
		return wrapped, err
	}
	return file, nil
}
func (f *primaryUndoFaultFS) LstatIfPossible(p string) (os.FileInfo, bool, error) {
	if f.lstat != nil {
		if err := f.lstat(p); err != nil {
			return nil, true, err
		}
	}
	return f.Fs.(afero.Lstater).LstatIfPossible(p)
}

func installPrimaryUndoMetadataUnwrap(t *testing.T) {
	t.Helper()
	old := primaryUndoPrepareStage
	t.Cleanup(func() { primaryUndoPrepareStage = old })
	primaryUndoPrepareStage = func(_ afero.Fs, file afero.File, info os.FileInfo) error {
		if wrapped, ok := file.(*primaryUndoFaultFile); ok {
			file = wrapped.File
		}
		return fsutil.SyncStagedMetadata(afero.NewOsFs(), file, info)
	}
}

func TestPrimaryUndoIdentityAdmissionRefusals(t *testing.T) {
	file, err := afero.NewMemMapFs().Create("weak")
	require.NoError(t, err)
	defer file.Close()
	_, _, err = primaryUndoIdentity(file)
	require.ErrorContains(t, err, "strong")
	_, _, err = primaryUndoIdentity(&primaryUndoFaultFile{File: file, fail: func(string, int) error { return errPrimaryUndoFault }})
	require.ErrorIs(t, err, errPrimaryUndoFault)
	dir, err := afero.NewOsFs().Open(t.TempDir())
	require.NoError(t, err)
	defer dir.Close()
	_, _, err = primaryUndoIdentity(dir)
	require.ErrorContains(t, err, "regular")
	f := newPrimaryUndoFixture(t)
	id := models.PrimaryUndoIdentity{Strong: true}
	_, err = primaryUndoOpenPinned(f.fs, t.TempDir(), id, true)
	require.ErrorContains(t, err, "regular")
	savePrimaryUndoHooks(t)
	restoreOpenReplacementSource = func(afero.Fs, string) (afero.File, error) { return nil, errPrimaryUndoFault }
	_, err = primaryUndoOpenPinned(f.fs, f.op.NewPath, id, true)
	require.ErrorIs(t, err, errPrimaryUndoFault)
	require.ErrorIs(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op), errPrimaryUndoFault)
}

func TestPrimaryUndoDigestFaults(t *testing.T) {
	for _, fault := range []string{"read", "post-read-stat", "changed-content", "post-read-name", "final-close"} {
		t.Run(fault, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			j := f.pause("sealed")
			savePrimaryUndoHooks(t)
			open, calls := restoreOpenReplacementSource, 0
			restoreOpenReplacementSource = func(fs afero.Fs, p string) (afero.File, error) {
				file, err := open(fs, p)
				if err != nil {
					return nil, err
				}
				calls++
				if fault == "post-read-name" && calls == 2 {
					file.Close()
					return nil, errPrimaryUndoFault
				}
				at := calls
				return &primaryUndoFaultFile{File: file, fail: func(op string, n int) error {
					if fault == "read" && op == "read" || fault == "post-read-stat" && op == "stat" && n == 2 || fault == "final-close" && at == 2 && op == "close" {
						return errPrimaryUndoFault
					}
					return nil
				}}, nil
			}
			digest := j.SHA256
			if fault == "changed-content" {
				digest = "wrong"
			}
			require.Error(t, primaryUndoVerify(context.Background(), f.fs, j.Stage, j.StageIdentity, digest))
			require.FileExists(t, j.Source)
			require.FileExists(t, j.Stage)
		})
	}
}

func TestPrimaryUndoJournalAndShapeRefusals(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	f.op.InPlaceRenamed = true
	require.Error(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
	f.op.InPlaceRenamed = false
	restore := savePrimaryUndoHooks(t)
	primaryUndoRandom = bytes.NewReader(nil)
	require.Error(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
	restore()
	require.NoError(t, f.db.Model(&models.BatchFileOperation{}).Where("id = ?", f.op.ID).Update("generated_files", "{bad").Error)
	next := &models.PrimaryUndo{State: "planned"}
	require.Error(t, primaryUndoWrite(context.Background(), f.repo, f.op, nil, next))
	require.NoError(t, f.db.Model(&models.BatchFileOperation{}).Where("id = ?", f.op.ID).Update("generated_files", "{}").Error)
	require.ErrorContains(t, primaryUndoWrite(context.Background(), f.repo, f.op, next, next), "concurrently")
	j := f.pause("sealed")
	for _, change := range []func(*models.PrimaryUndo){
		func(j *models.PrimaryUndo) { j.Token = "bad" },
		func(j *models.PrimaryUndo) { j.Cleanup = "foreign" },
		func(j *models.PrimaryUndo) { j.Cleanup = j.Source + ".undo-remove." + strings.Repeat("x", 32) },
	} {
		cp := *j
		change(&cp)
		require.Error(t, validatePrimaryUndo(f.op, &cp))
		require.Error(t, resumePrimaryUndo(context.Background(), f.fs, f.repo, f.op, &cp))
	}
	cp := *j
	cp.State = "unknown"
	require.ErrorContains(t, resumePrimaryUndo(context.Background(), f.fs, f.repo, f.op, &cp), "unknown")
	require.Error(t, cleanupPrimaryUndo(context.Background(), f.fs, f.repo, f.op, &cp))
}

func TestPrimaryUndoCopyBoundaryFaults(t *testing.T) {
	for _, tc := range []struct {
		name, state, target, op string
		at                      int
	}{
		{"source-second-stat", "planned", "source", "stat", 2},
		{"new-stage-stat", "planned", "stage", "stat", 1},
		{"stage-write", "planned", "stage", "write", 1},
		{"source-read", "planned", "source", "read", 1},
		{"source-postcopy-stat", "planned", "source", "stat", 3},
		{"stage-postcopy-stat", "planned", "stage", "stat", 2},
		{"stage-close", "planned", "stage", "close", 1},
		{"resume-truncate", "copying", "stage", "truncate", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			j := f.pause(tc.state)
			installPrimaryUndoMetadataUnwrap(t)
			fs := &primaryUndoFaultFS{Fs: f.fs, open: func(p string, _ int, file afero.File) (afero.File, error) {
				if (tc.target == "source" && p != j.Source) || (tc.target == "stage" && p != j.Stage) {
					return file, nil
				}
				return &primaryUndoFaultFile{File: file, fail: func(op string, n int) error {
					if op == tc.op && n == tc.at {
						return errPrimaryUndoFault
					}
					return nil
				}}, nil
			}}
			require.Error(t, copyPrimaryUndo(context.Background(), fs, f.repo, f.op, j))
			require.FileExists(t, j.Source)
			require.NoFileExists(t, j.Destination)
		})
	}
}

func TestPrimaryUndoSyncFailuresRetainRecoverability(t *testing.T) {
	for _, at := range []int{1, 2, 3} {
		t.Run(string(rune('0'+at)), func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			savePrimaryUndoHooks(t)
			old, calls := primaryUndoSyncParent, 0
			primaryUndoSyncParent = func(p string) error {
				calls++
				if calls == at {
					return errPrimaryUndoFault
				}
				return old(p)
			}
			require.ErrorIs(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op), errPrimaryUndoFault)
			j := f.journal()
			require.NotNil(t, j)
			if at < 3 {
				require.FileExists(t, j.Source)
			} else {
				require.FileExists(t, j.Destination)
			}
		})
	}
}

func TestPrimaryUndoOtherCopyRefusals(t *testing.T) {
	for _, kind := range []string{"changed-source", "metadata", "resume-missing-stage", "initial-weak-source"} {
		t.Run(kind, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			if kind == "initial-weak-source" {
				fs := afero.NewMemMapFs()
				mustWriteFile(t, fs, "/library/movie", "x", 0600)
				f.op.NewPath, f.op.OriginalPath = "/library/movie", "/incoming/movie"
				require.ErrorContains(t, beginPrimaryUndo(context.Background(), fs, f.repo, f.op), "strong")
				return
			}
			state := "planned"
			if kind == "resume-missing-stage" {
				state = "copying"
			}
			j := f.pause(state)
			if kind == "resume-missing-stage" {
				require.NoError(t, os.Remove(j.Stage))
				require.Error(t, copyPrimaryUndo(context.Background(), f.fs, f.repo, f.op, j))
				return
			}
			savePrimaryUndoHooks(t)
			if kind == "metadata" {
				primaryUndoPrepareStage = func(afero.Fs, afero.File, os.FileInfo) error { return errPrimaryUndoFault }
				require.ErrorIs(t, copyPrimaryUndo(context.Background(), f.fs, f.repo, f.op, j), errPrimaryUndoFault)
				return
			}
			old, changed := restoreOpenReplacementSource, false
			restoreOpenReplacementSource = func(fs afero.Fs, p string) (afero.File, error) {
				file, err := old(fs, p)
				if err != nil {
					return nil, err
				}
				return &primaryUndoFaultFile{File: file, afterRead: func() {
					if !changed {
						changed = true
						require.NoError(t, os.Chtimes(p, time.Unix(1800000000, 0), time.Unix(1800000000, 0)))
					}
				}}, nil
			}
			require.ErrorContains(t, copyPrimaryUndo(context.Background(), f.fs, f.repo, f.op, j), "source changed")
		})
	}
}

func TestPrimaryUndoPublishedRecoveryRefusals(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	j := f.pause("sealed")
	require.NoError(t, os.Link(j.Stage, j.Destination))
	require.ErrorContains(t, resumePrimaryUndo(context.Background(), f.fs, f.repo, f.op, j), "stage remains")
	requireFiles(t, []string{j.Source, j.Stage, j.Destination}, nil)
}

func TestPrimaryUndoRemainingResumeRefusals(t *testing.T) {
	t.Run("occupied-copy-destination", func(t *testing.T) {
		f := newPrimaryUndoFixture(t)
		j := f.pause("planned")
		require.NoError(t, os.WriteFile(j.Destination, []byte("foreign"), 0600))
		require.Error(t, resumePrimaryUndo(context.Background(), f.fs, f.repo, f.op, j))
	})
	t.Run("sealed-indeterminate-destination", func(t *testing.T) {
		f := newPrimaryUndoFixture(t)
		j := f.pause("sealed")
		fs := &primaryUndoFaultFS{Fs: f.fs, lstat: func(p string) error {
			if p == j.Destination {
				return errPrimaryUndoFault
			}
			return nil
		}}
		require.ErrorIs(t, resumePrimaryUndo(context.Background(), fs, f.repo, f.op, j), errPrimaryUndoFault)
	})
	t.Run("copy-source-unreadable", func(t *testing.T) {
		f := newPrimaryUndoFixture(t)
		j := f.pause("planned")
		require.NoError(t, os.Remove(j.Source))
		require.Error(t, copyPrimaryUndo(context.Background(), f.fs, f.repo, f.op, j))
	})
}

func TestPrimaryUndoCleanupRecoveryRefusals(t *testing.T) {
	for _, kind := range []string{"source-reappeared-after-cleanup", "sync-retry", "both-endpoints", "invalid-state", "source-reappeared-before-cleanup", "entropy"} {
		t.Run(kind, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			j := f.pause("published")
			savePrimaryUndoHooks(t)
			switch kind {
			case "source-reappeared-after-cleanup", "sync-retry":
				j.State, j.CleanupFrom, j.Cleanup = "unlinking", j.Source+".undo-remove."+strings.Repeat("a", 32), j.Source+".undo-remove."+strings.Repeat("b", 32)
				if kind == "sync-retry" {
					require.NoError(t, os.Remove(j.Source))
					primaryUndoSyncParent = func(string) error { return errPrimaryUndoFault }
				}
			case "both-endpoints":
				j.State, j.CleanupFrom, j.Cleanup = "unlinking", j.Source, j.Source+".undo-remove."+strings.Repeat("a", 32)
				require.NoError(t, os.WriteFile(j.Cleanup, []byte("foreign"), 0600))
			case "invalid-state":
				j.State = "invalid"
			case "source-reappeared-before-cleanup":
				j.State, j.CleanupFrom, j.Cleanup = "unlinking", j.Source+".undo-remove."+strings.Repeat("a", 32), j.Source+".undo-remove."+strings.Repeat("b", 32)
				require.NoError(t, os.Rename(j.Source, j.Cleanup))
				require.NoError(t, os.WriteFile(j.Source, []byte("foreign"), 0600))
			case "entropy":
				primaryUndoRandom = bytes.NewReader(nil)
			}
			require.Error(t, cleanupPrimaryUndo(context.Background(), f.fs, f.repo, f.op, j))
			require.FileExists(t, j.Destination)
		})
	}
}

func TestPrimaryUndoFinalTakeRefusesForeignMutations(t *testing.T) {
	for _, kind := range []string{"destination-after-journal", "terminal-substitute", "terminal-close", "destination-close", "source-reoccupied"} {
		t.Run(kind, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			j := f.pause("published")
			savePrimaryUndoHooks(t)
			var repo database.BatchFileOperationRepositoryInterface = f.repo
			pub, open := primaryUndoPublish, restoreOpenReplacementSource
			if kind == "destination-after-journal" {
				repo = &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "unlinking", onlyHook: true, hook: func(*models.PrimaryUndo) {
					require.NoError(t, os.Rename(j.Destination, j.Destination+".owner"))
					require.NoError(t, os.WriteFile(j.Destination, []byte("foreign"), 0600))
				}}
			}
			if kind == "terminal-substitute" || kind == "source-reoccupied" {
				primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
					if err := pub(fs, src, dst); err != nil {
						return err
					}
					if kind == "terminal-substitute" {
						require.NoError(t, os.Rename(dst, dst+".owner"))
						require.NoError(t, os.WriteFile(dst, []byte("foreign"), 0600))
					} else {
						require.NoError(t, os.WriteFile(src, []byte("foreign"), 0600))
					}
					return nil
				}
			}
			if kind == "terminal-close" || kind == "destination-close" {
				destOpens := 0
				restoreOpenReplacementSource = func(fs afero.Fs, path string) (afero.File, error) {
					file, err := open(fs, path)
					if err != nil {
						return nil, err
					}
					if path == j.Destination {
						destOpens++
					}
					if (kind == "terminal-close" && strings.Contains(path, ".undo-remove.")) || (kind == "destination-close" && path == j.Destination && destOpens == 5) {
						return &primaryUndoFaultFile{File: file, fail: func(op string, _ int) error {
							if op == "close" {
								return errPrimaryUndoFault
							}
							return nil
						}}, nil
					}
					return file, nil
				}
			}
			require.Error(t, cleanupPrimaryUndo(context.Background(), f.fs, repo, f.op, j))
			if kind == "destination-after-journal" {
				require.FileExists(t, j.Source)
			} else {
				require.FileExists(t, j.Cleanup)
			}
		})
	}
}

func TestPrimaryUndoPOSIXSyncMissingParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses write-through moves")
	}
	require.Error(t, primaryUndoSyncDir(filepath.Join(t.TempDir(), "missing", "file")))
}

func TestPrimaryUndoSupersededClaimCrashCutsRetainOwnership(t *testing.T) {
	for _, cut := range []string{"before-claim", "after-claim", "before-take", "after-take", "before-remove", "after-remove", "after-sync", "before-pop", "destination-after-claim"} {
		t.Run(cut, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			j := f.pause("copying")
			stop := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "primary_removed", after: true}
			require.Error(t, resumePrimaryUndo(context.Background(), f.fs, stop, f.op, j))
			require.True(t, stop.fired)
			j = f.journal()
			var repo database.BatchFileOperationRepositoryInterface = f.repo
			fault := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "primary_removed"}
			restore := savePrimaryUndoHooks(t)
			pub, rem := primaryUndoPublish, primaryUndoRemove
			switch cut {
			case "before-claim", "after-claim":
				fault.after, repo = cut == "after-claim", fault
			case "destination-after-claim":
				fault.onlyHook, repo = true, fault
				fault.hook = func(*models.PrimaryUndo) {
					require.NoError(t, os.Rename(j.Destination, j.Destination+".owner"))
					require.NoError(t, os.WriteFile(j.Destination, []byte("foreign"), 0600))
				}
			case "before-take", "after-take":
				primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
					if cut == "before-take" {
						return errPrimaryUndoFault
					}
					if err := pub(fs, src, dst); err != nil {
						return err
					}
					return errPrimaryUndoFault
				}
			case "before-remove", "after-remove":
				primaryUndoRemove = func(fs afero.Fs, p string) error {
					if cut == "before-remove" {
						return errPrimaryUndoFault
					}
					if err := rem(fs, p); err != nil {
						return err
					}
					return errPrimaryUndoFault
				}
			case "after-sync":
				primaryUndoSyncParent = func(string) error { return errPrimaryUndoFault }
			case "before-pop":
				fault.fired, repo = true, fault
				primaryUndoRemove = func(fs afero.Fs, p string) error { err := rem(fs, p); fault.fired = false; return err }
			}
			require.Error(t, cleanupSupersededPrimaryUndo(context.Background(), f.fs, repo, f.op, j))
			saved := f.journal()
			require.Equal(t, "primary_removed", saved.State)
			require.Len(t, saved.SupersededStages, 1)
			require.True(t, models.PrimaryUndoNeedsRetention(*f.op))
			if cut == "destination-after-claim" {
				require.Equal(t, "foreign", mustReadOSFile(t, j.Destination))
				require.FileExists(t, j.Destination+".owner")
			} else {
				require.Equal(t, "synthetic primary video", mustReadOSFile(t, j.Destination))
			}
			restore()
			if saved.SupersededStages[0].Cleanup != "" {
				before := f.op.GeneratedFiles
				require.Error(t, f.resume())
				require.Equal(t, before, f.op.GeneratedFiles)
			} else {
				require.NoError(t, f.resume())
				f.success()
			}
		})
	}
}

func TestPrimaryUndoGenerationValidationAndCASRefusals(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	j := f.pause("copying")
	require.True(t, primaryUndoStagePath(j, j.Stage))
	require.True(t, primaryUndoStagePath(j, j.Stage+"."+strings.Repeat("a", 32)))
	require.False(t, primaryUndoStagePath(j, "foreign"))
	require.False(t, primaryUndoStagePath(j, j.Stage+".bad"))
	for _, change := range []func(*models.PrimaryUndoStage){
		func(s *models.PrimaryUndoStage) { s.Path = j.Stage },
		func(s *models.PrimaryUndoStage) { s.Path = "foreign" },
		func(s *models.PrimaryUndoStage) { s.Identity.Strong = false },
		func(s *models.PrimaryUndoStage) { s.Cleanup = "foreign" },
		func(s *models.PrimaryUndoStage) { s.Cleanup = s.Path + ".undo-remove." + strings.Repeat("x", 32) },
	} {
		cp := clonePrimaryUndo(j)
		stage := models.PrimaryUndoStage{Path: j.Stage + "." + strings.Repeat("a", 32), Identity: j.StageIdentity}
		change(&stage)
		cp.SupersededStages = []models.PrimaryUndoStage{stage}
		require.Error(t, validatePrimaryUndo(f.op, &cp))
	}
	cp := clonePrimaryUndo(j)
	cp.SupersededStages = []models.PrimaryUndoStage{{Path: j.Stage + "." + strings.Repeat("a", 32), Identity: j.StageIdentity}}
	require.NoError(t, validatePrimaryUndo(f.op, &cp))
	cp.SupersededStages[0].CleanupFrom = cp.SupersededStages[0].Path
	cp.SupersededStages[0].Cleanup = cp.SupersededStages[0].Path + ".undo-remove." + strings.Repeat("b", 32)
	require.NoError(t, validatePrimaryUndo(f.op, &cp))
	before := f.op.GeneratedFiles
	cp = clonePrimaryUndo(j)
	cp.StageIdentity.Strong = false
	require.Error(t, rotatePrimaryUndoStage(context.Background(), f.repo, f.op, &cp))
	restore := savePrimaryUndoHooks(t)
	primaryUndoRandom = strings.NewReader("")
	require.Error(t, rotatePrimaryUndoStage(context.Background(), f.repo, f.op, j))
	restore()
	cp = clonePrimaryUndo(j)
	cp.State = "stale"
	require.Error(t, rotatePrimaryUndoStage(context.Background(), f.repo, f.op, &cp))
	require.Equal(t, before, f.op.GeneratedFiles)
	require.FileExists(t, j.Source)
	require.FileExists(t, j.Stage)
}

func TestPrimaryUndoNeverReopensSupersededStageWritable(t *testing.T) {
	installPrimaryUndoMetadataUnwrap(t)
	f := newPrimaryUndoFixture(t)
	j := f.pause("copying")
	oldStage := j.Stage
	fs := &primaryUndoFaultFS{Fs: f.fs, open: func(p string, flags int, file afero.File) (afero.File, error) {
		if p == oldStage && flags&(os.O_WRONLY|os.O_RDWR|os.O_TRUNC) != 0 {
			return nil, errors.New("old generation opened writable")
		}
		return file, nil
	}}
	require.NoError(t, resumePrimaryUndo(context.Background(), fs, f.repo, f.op, j))
	f.success()
	require.NotEqual(t, oldStage, f.journal().Stage)
}

func TestPrimaryUndoPreservesPrivateReadOnlyExecutableModes(t *testing.T) {
	for _, mode := range []os.FileMode{0600, 0400, 0700, 0750, 0000} {
		t.Run(mode.String(), func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			require.NoError(t, os.Chmod(f.op.NewPath, mode))
			if probe, readErr := os.Open(f.op.NewPath); readErr != nil {
				require.Error(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
				requireFiles(t, []string{f.op.NewPath}, []string{f.op.OriginalPath})
				return
			} else if probe != nil {
				require.NoError(t, probe.Close())
			}
			require.NoError(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
			info, err := os.Stat(f.op.OriginalPath)
			require.True(t, err == nil && info.Mode().Perm() == mode)
			require.NoFileExists(t, f.op.NewPath)
		})
	}
}

type primaryUndoParentNamespaceFS struct {
	afero.Fs
	created, renamedSource, renamedDestination string
}

func (f *primaryUndoParentNamespaceFS) Stat(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
func (f *primaryUndoParentNamespaceFS) MkdirAll(p string, _ os.FileMode) error {
	f.created = p
	return nil
}
func (f *primaryUndoParentNamespaceFS) Rename(src, dst string) error {
	f.renamedSource, f.renamedDestination = src, dst
	return nil
}

func primaryUndoCheckParentNamespace(t *testing.T, destination, wantParent string) {
	t.Helper()
	fs := &primaryUndoParentNamespaceFS{Fs: afero.NewMemMapFs()}
	op := &models.BatchFileOperation{OperationType: models.OperationTypeMove, NewPath: "synthetic-library-source", OriginalPath: destination}
	result, err := revertPrimaryFileFS(context.Background(), fs, newP3OpRepo(), op, func(string, string) {})
	require.NoError(t, err)
	require.Nil(t, result)
	require.Equal(t, wantParent, fs.created)
	require.Equal(t, op.NewPath, fs.renamedSource)
	require.Equal(t, destination, fs.renamedDestination)
	require.Empty(t, op.GeneratedFiles)
}

func TestPrimaryUndoParentNamespacePreservesRelativeAndVirtualPaths(t *testing.T) {
	for _, dst := range []string{filepath.Join("relative", "incoming", "movie.mkv"), filepath.Join(string(filepath.Separator), "virtual", "incoming", "movie.mkv")} {
		t.Run(dst, func(t *testing.T) {
			want, err := fsutil.CanonicalizePath(filepath.Dir(dst))
			require.NoError(t, err)
			primaryUndoCheckParentNamespace(t, dst, want)
		})
	}
	parent := filepath.Join(t.TempDir(), "incoming")
	primaryUndoCheckParentNamespace(t, filepath.Join(parent, "movie.mkv"), parent)
}

func TestPrimaryUndoPlatformAdmissionPolicy(t *testing.T) {
	for _, goos := range []string{"linux", "darwin", "dragonfly", "freebsd", "netbsd", "openbsd"} {
		t.Run(goos, func(t *testing.T) { require.NoError(t, primaryUndoDurabilitySupportedOn(goos)) })
	}
	for _, goos := range []string{"solaris", "illumos", "aix", "windows", "android", "ios", "js", "plan9", "wasip1", "", "future-os"} {
		t.Run("refuse-"+goos, func(t *testing.T) {
			err := primaryUndoDurabilitySupportedOn(goos)
			require.ErrorContains(t, err, "manual recovery")
			require.ErrorContains(t, err, "retain source, stage, and history")
		})
	}
}

func TestPrimaryUndoUnsupportedPlatformSameVolumeBypassesPolicy(t *testing.T) {
	if primaryUndoDurabilitySupported() == nil {
		t.Skip("admitted platform")
	}
	root := t.TempDir()
	src, dst := filepath.Join(root, "source.mkv"), filepath.Join(root, "incoming", "original.mkv")
	require.NoError(t, os.WriteFile(src, []byte("synthetic same-volume source"), 0600))
	op := &models.BatchFileOperation{OperationType: models.OperationTypeMove, NewPath: src, OriginalPath: dst}
	result, err := revertPrimaryFileFS(context.Background(), afero.NewOsFs(), newP3OpRepo(), op, func(string, string) {})
	require.NoError(t, err)
	require.Nil(t, result)
	require.Empty(t, op.GeneratedFiles)
	require.NoFileExists(t, src)
	require.Equal(t, "synthetic same-volume source", mustReadOSFile(t, dst))
}

func TestPrimaryUndoUnsupportedPlatformRefusesBeforeIO(t *testing.T) {
	if primaryUndoDurabilitySupported() == nil {
		if os.Getenv("JAVINIZER_TEST_EXPECT_UNSUPPORTED_PRIMARY_UNDO") == "1" {
			t.Fatal("expected unsupported-platform admission refusal")
		}
		t.Skip("admitted platform")
	}
	root := t.TempDir()
	src, dst := filepath.Join(root, "source.mkv"), filepath.Join(root, "original.mkv")
	stage := dst + ".undo.previous"
	require.NoError(t, os.WriteFile(src, []byte("synthetic retained source"), 0600))
	require.NoError(t, os.WriteFile(stage, []byte("synthetic previous stage"), 0600))
	j := &models.PrimaryUndo{State: "copying", Source: src, Destination: dst, Stage: stage}
	op := &models.BatchFileOperation{OperationType: models.OperationTypeMove, NewPath: src, OriginalPath: dst, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryUndo: j})}
	before := op.GeneratedFiles
	for range 2 {
		require.ErrorContains(t, beginPrimaryUndo(context.Background(), nil, nil, op), "manual recovery")
		require.ErrorContains(t, resumePrimaryUndo(context.Background(), nil, nil, op, j), "manual recovery")
		require.Equal(t, before, op.GeneratedFiles)
		require.Empty(t, j.SupersededStages)
		require.Equal(t, "copying", j.State)
	}
	require.Equal(t, "synthetic retained source", mustReadOSFile(t, src))
	require.Equal(t, "synthetic previous stage", mustReadOSFile(t, stage))
	require.NoFileExists(t, dst)
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Len(t, entries, 2)
}

func TestReviewPrimaryUndoReadOnlyStageRetry(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	require.NoError(t, os.Chmod(f.op.NewPath, 0400))
	bad := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "sealed"}
	require.Error(t, beginPrimaryUndo(context.Background(), f.fs, bad, f.op))
	require.True(t, bad.fired)
	f.reopen()
	require.Equal(t, "copying", f.journal().State)
	require.NoError(t, f.resume())
	f.success()
}

func TestReviewPrimaryUndoRetentionMustKeepRecoveryJournal(t *testing.T) {
	for _, withHook := range []bool{false, true} {
		t.Run(fmt.Sprint(withHook), func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			jobs := f.seedOldJob(false)
			j := f.pause("copying")
			if withHook {
				jobs.SetOrganizedJobPruneHook(NewReplacementSweeper(f.fs, f.repo).PruneOperationBackups)
			}
			require.NoError(t, jobs.DeleteOrganizedOlderThan(context.Background(), time.Now().Add(-24*time.Hour)))
			f.reload()
			require.FileExists(t, j.Stage)
			var job models.Job
			require.NoError(t, f.db.Where("id = ?", f.op.BatchJobID).First(&job).Error)
			require.Equal(t, models.JobStatusOrganized, job.Status)
			f.reopen()
			require.NoError(t, f.resume())
			f.success()
		})
	}
}

func TestReviewPrimaryUndoRestampedSourceChangeAfterHash(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	j := f.pause("published")
	info, err := os.Stat(j.Source)
	require.NoError(t, err)
	replacement := []byte("new media bytes!!!!!!!!")
	repo := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "unlinking", onlyHook: true, hook: func(*models.PrimaryUndo) {
		require.NoError(t, os.WriteFile(j.Source, replacement, info.Mode().Perm()))
		require.NoError(t, os.Chtimes(j.Source, info.ModTime(), info.ModTime()))
	}}
	require.Error(t, cleanupPrimaryUndo(context.Background(), f.fs, repo, f.op, j))
	require.Equal(t, string(replacement), mustReadOSFile(t, j.Source))
}

type reviewPausedProducer struct {
	afero.File
	ready, release string
	once           sync.Once
}

func (f *reviewPausedProducer) Fd() uintptr { return f.File.(interface{ Fd() uintptr }).Fd() }
func (f *reviewPausedProducer) Write(p []byte) (int, error) {
	var gateErr error
	f.once.Do(func() {
		if gateErr = os.WriteFile(f.ready, []byte("ready"), 0600); gateErr == nil {
			gateErr = waitForReleaseFile(f.release)
		}
	})
	if gateErr != nil {
		return 0, gateErr
	}
	return f.File.Write(p)
}

func TestReviewPrimaryUndoSeparateProducerHelper(t *testing.T) {
	path := os.Getenv("REVIEW_PRIMARY_UNDO_DB")
	if path == "" {
		t.Skip("subprocess only")
	}
	db, err := database.New(&database.Config{Type: "sqlite", DSN: path, LogLevel: "silent"})
	require.NoError(t, err)
	defer db.Close()
	repo := database.NewBatchFileOperationRepository(db)
	op, err := repo.FindByID(context.Background(), 1)
	require.NoError(t, err)
	primaryUndoPrepareStage = func(_ afero.Fs, file afero.File, info os.FileInfo) error {
		if f, ok := file.(*reviewPausedProducer); ok {
			file = f.File
		}
		return fsutil.SyncStagedMetadata(afero.NewOsFs(), file, info)
	}
	fs := &primaryUndoFaultFS{Fs: afero.NewOsFs(), open: func(p string, flags int, file afero.File) (afero.File, error) {
		if strings.HasPrefix(p, op.OriginalPath+".undo.") && flags&os.O_RDWR != 0 {
			return &reviewPausedProducer{File: file, ready: os.Getenv("REVIEW_READY"), release: os.Getenv("REVIEW_RELEASE")}, nil
		}
		return file, nil
	}}
	result, err := NewReverter(fs, repo).revertFile(context.Background(), op)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
}

func TestReviewPrimaryUndoSeparateStaleProducer(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	j := f.pause("planned")
	ready, release := filepath.Join(t.TempDir(), "ready"), filepath.Join(t.TempDir(), "release")
	cmd, out := startPrimaryUndoHelper(t, "TestReviewPrimaryUndoSeparateProducerHelper", "REVIEW_PRIMARY_UNDO_DB="+f.path, "REVIEW_READY="+ready, "REVIEW_RELEASE="+release)
	waitForReadyFile(t, ready, out)
	result, err := NewReverter(f.fs, f.repo).revertFile(context.Background(), f.op)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeReverted, result.Outcome)
	require.NoError(t, os.WriteFile(release, []byte("go"), 0600))
	require.NoError(t, cmd.Wait(), out.String())
	require.Equal(t, "synthetic primary video", mustReadOSFile(t, j.Destination))
	require.NoFileExists(t, j.Source)
	f.reload()
	require.Equal(t, models.RevertStatusReverted, f.op.RevertStatus)
}

func TestReviewPrimaryUndoDestinationRestampedDuringFinalSourceHash(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	j := f.pause("published")
	info, err := os.Stat(j.Destination)
	require.NoError(t, err)
	foreign := []byte("new media bytes!!!!!!!!")
	armed, changed := false, false
	repo := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "unlinking", onlyHook: true, hook: func(*models.PrimaryUndo) { armed = true }}
	savePrimaryUndoHooks(t)
	open := restoreOpenReplacementSource
	restoreOpenReplacementSource = func(fs afero.Fs, p string) (afero.File, error) {
		file, err := open(fs, p)
		if err != nil || !armed || p != j.Source {
			return file, err
		}
		return &primaryUndoFaultFile{File: file, fail: func(op string, _ int) error {
			if op == "read" && !changed {
				changed = true
				require.NoError(t, os.WriteFile(j.Destination, foreign, info.Mode().Perm()))
				require.NoError(t, os.Chtimes(j.Destination, info.ModTime(), info.ModTime()))
			}
			return nil
		}}, nil
	}
	require.Error(t, cleanupPrimaryUndo(context.Background(), f.fs, repo, f.op, j))
	require.True(t, changed)
	require.Equal(t, string(foreign), mustReadOSFile(t, j.Destination))
	require.Equal(t, "synthetic primary video", mustReadOSFile(t, j.Cleanup))
	require.Equal(t, "unlinking", f.journal().State)
}

func TestReviewPrimaryUndoCleanupClaimProcessHelper(t *testing.T) {
	path := os.Getenv("PRIMARY_UNDO_CLAIM_DB")
	if path == "" {
		t.Skip("subprocess only")
	}
	db, err := database.New(&database.Config{Type: "sqlite", DSN: path, LogLevel: "silent"})
	require.NoError(t, err)
	defer db.Close()
	repo := database.NewBatchFileOperationRepository(db)
	op, err := repo.FindByID(context.Background(), 1)
	require.NoError(t, err)
	pub := primaryUndoPublish
	primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
		if src == op.NewPath {
			if err := os.WriteFile(os.Getenv("PRIMARY_UNDO_CLAIM_READY"), []byte("ready"), 0600); err != nil {
				return err
			}
			if err := waitForReleaseFile(os.Getenv("PRIMARY_UNDO_CLAIM_RELEASE")); err != nil {
				return err
			}
		}
		return pub(fs, src, dst)
	}
	primaryUndoRemove = func(afero.Fs, string) error { return errors.New("synthetic process interruption") }
	result, err := NewReverter(afero.NewOsFs(), repo).revertFile(context.Background(), op)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
}

func TestReviewPrimaryUndoSeparateCleanupClaimRetainsEndpoints(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	f.pause("published")
	ready, release := filepath.Join(t.TempDir(), "ready"), filepath.Join(t.TempDir(), "release")
	cmd, out := startPrimaryUndoHelper(t, "TestReviewPrimaryUndoCleanupClaimProcessHelper", "PRIMARY_UNDO_CLAIM_DB="+f.path, "PRIMARY_UNDO_CLAIM_READY="+ready, "PRIMARY_UNDO_CLAIM_RELEASE="+release)
	waitForReadyFile(t, ready, out)
	j := f.journal()
	require.Equal(t, "unlinking", j.State)
	before := f.op.GeneratedFiles
	result, err := NewReverter(f.fs, f.repo).revertFile(context.Background(), f.op)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
	require.Contains(t, result.Error, "manual recovery")
	f.reload()
	require.Equal(t, before, f.op.GeneratedFiles)
	require.FileExists(t, j.Source)
	require.NoError(t, os.WriteFile(release, []byte("go"), 0600))
	require.NoError(t, cmd.Wait(), out.String())
	require.Equal(t, "synthetic primary video", mustReadOSFile(t, j.Cleanup))
	require.Equal(t, "synthetic primary video", mustReadOSFile(t, j.Destination))
	require.NoFileExists(t, j.Source)
	f.reopen()
	require.ErrorContains(t, f.resume(), "manual recovery")
	require.Equal(t, before, f.op.GeneratedFiles)
	require.Equal(t, "synthetic primary video", mustReadOSFile(t, j.Cleanup))
}

func TestReviewPrimaryUndoPruneClaimWinsAdmission(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	jobs := f.seedOldJob(false)
	claimed, release := make(chan struct{}), make(chan struct{})
	jobs.SetOrganizedJobPruneHook(func(context.Context, []models.BatchFileOperation) error { close(claimed); <-release; return nil })
	done := make(chan error, 1)
	go func() { done <- jobs.DeleteOrganizedOlderThan(context.Background(), time.Now().Add(-24*time.Hour)) }()
	<-claimed
	require.Error(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
	requireFiles(t, []string{f.op.NewPath}, []string{f.op.OriginalPath})
	stages, err := filepath.Glob(f.op.OriginalPath + ".undo.*")
	require.True(t, err == nil && len(stages) == 0)
	close(release)
	require.NoError(t, <-done)
	require.FileExists(t, f.op.NewPath)
}

func TestReviewPrimaryUndoUnmetJournalDurabilityRetainsSource(t *testing.T) {
	for _, admitted := range []bool{false, true} {
		t.Run(fmt.Sprint(admitted), func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			if admitted {
				f.pause("published")
			}
			sqlDB, err := f.db.DB.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			require.NoError(t, f.db.Exec("PRAGMA journal_mode=DELETE").Error)
			if admitted {
				err = f.resume()
			} else {
				err = beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op)
			}
			require.ErrorContains(t, err, "requires SQLite WAL")
			require.Equal(t, "synthetic primary video", mustReadOSFile(t, f.op.NewPath))
			if admitted {
				require.Equal(t, "published", f.journal().State)
				require.FileExists(t, f.op.OriginalPath)
			} else {
				require.Nil(t, f.journal())
				require.NoFileExists(t, f.op.OriginalPath)
			}
		})
	}
}

func TestPrimaryUndoTerminalCloseCancellationPreservesErrors(t *testing.T) {
	for _, fault := range []string{"none", "read", "named-close"} {
		t.Run(fault, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			require.NoError(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
			j := f.journal()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			savePrimaryUndoHooks(t)
			open := restoreOpenReplacementSource
			primaryUndoSyncParent = func(string) error { t.Error("unexpected sync"); return nil }
			failure, opens, closes := errors.New("synthetic terminal verification failure"), 0, 0
			restoreOpenReplacementSource = func(fs afero.Fs, p string) (afero.File, error) {
				file, err := open(fs, p)
				if err != nil || p != j.Destination {
					return file, err
				}
				opens++
				at := opens
				return &primaryUndoFaultFile{File: file, fail: func(op string, _ int) error {
					if op == "close" {
						closes++
						if at == 1 {
							cancel()
						}
					}
					if (fault == "read" && op == "read") || (fault == "named-close" && at == 2 && op == "close") {
						return failure
					}
					return nil
				}}, nil
			}
			err := resumePrimaryUndo(ctx, f.fs, f.repo, f.op, j)
			require.ErrorIs(t, ctx.Err(), context.Canceled)
			require.ErrorIs(t, err, context.Canceled)
			if fault != "none" {
				require.ErrorIs(t, err, failure)
			}
			require.Equal(t, opens, closes)
			f.success()
		})
	}
}

func TestPrimaryUndoTerminalCloseCancellationBlocksMetadata(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	require.NoError(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
	artifact, nfoPath := filepath.Join(filepath.Dir(f.op.NewPath), "generated.nfo"), filepath.Join(filepath.Dir(f.op.OriginalPath), "movie.nfo")
	require.NoError(t, os.WriteFile(artifact, []byte("generated metadata"), 0600))
	require.NoError(t, os.WriteFile(nfoPath, []byte("new metadata"), 0600))
	f.setLedger(func(l *models.GeneratedFilesJSON) { l.Delete = append(l.Delete, artifact) })
	f.op.NFOPath, f.op.NFOSnapshot = nfoPath, "saved metadata"
	require.NoError(t, f.repo.Update(context.Background(), f.op))
	f.reopen()
	beforeLedger, beforeStatus := f.op.GeneratedFiles, f.op.RevertStatus
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	restore := savePrimaryUndoHooks(t)
	open, opens, closes := restoreOpenReplacementSource, 0, 0
	restoreOpenReplacementSource = func(fs afero.Fs, p string) (afero.File, error) {
		file, err := open(fs, p)
		if err != nil || p != f.op.OriginalPath {
			return file, err
		}
		opens++
		if opens != 1 {
			return file, nil
		}
		return &primaryUndoFaultFile{File: file, fail: func(op string, _ int) error {
			if op == "close" {
				closes++
				cancel()
			}
			return nil
		}}, nil
	}
	result, err := NewReverter(f.fs, f.repo).revertFile(ctx, f.op)
	require.Equal(t, 1, closes)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
	require.Contains(t, result.Error, context.Canceled.Error())
	require.Equal(t, "generated metadata", mustReadOSFile(t, artifact))
	require.Equal(t, "new metadata", mustReadOSFile(t, nfoPath))
	restore()
	f.reopen()
	require.Equal(t, beforeStatus, f.op.RevertStatus)
	requireOnlyUndoAdmissionChanged(t, beforeLedger, f.op.GeneratedFiles)
	f.success()
	result, err = NewReverter(f.fs, f.repo).revertFile(context.Background(), f.op)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeReverted, result.Outcome)
	require.NoFileExists(t, artifact)
	require.Equal(t, "saved metadata", mustReadOSFile(t, nfoPath))
	f.success()
}
