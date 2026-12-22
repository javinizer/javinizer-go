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
	source := filepath.Join(root, "library", "movie.mkv")
	original := filepath.Join(root, "incoming", "movie.mkv")
	require.NoError(t, os.MkdirAll(filepath.Dir(source), 0755))
	require.NoError(t, os.MkdirAll(filepath.Dir(original), 0755))
	require.NoError(t, os.WriteFile(source, []byte("synthetic primary video"), 0600))
	stamp := time.Unix(1700000000, 0)
	require.NoError(t, os.Chtimes(source, stamp, stamp))
	f.op = &models.BatchFileOperation{BatchJobID: "cross-volume-undo", MovieID: "SYNTH-001", OriginalPath: original, NewPath: source, OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{filepath.Dir(source)}})}
	require.NoError(t, f.repo.Create(context.Background(), f.op))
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
	g, e := models.ParseGeneratedFiles(f.op.GeneratedFiles)
	require.NoError(f.t, e)
	return g.PrimaryUndo
}
func (f *primaryUndoFixture) resume() error {
	f.t.Helper()
	j := f.journal()
	require.NotNil(f.t, j)
	return resumePrimaryUndo(context.Background(), f.fs, f.repo, f.op, j)
}
func (f *primaryUndoFixture) success() {
	f.t.Helper()
	got, e := os.ReadFile(f.op.OriginalPath)
	require.NoError(f.t, e)
	require.Equal(f.t, "synthetic primary video", string(got))
	require.NoFileExists(f.t, f.op.NewPath)
	require.Equal(f.t, "done", f.journal().State)
}

type primaryUndoFaultRepo struct {
	database.BatchFileOperationRepositoryInterface
	state    string
	after    bool
	fired    bool
	hook     func(*models.PrimaryUndo)
	onlyHook bool
}

func (r *primaryUndoFaultRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	target := false
	err := r.BatchFileOperationRepositoryInterface.UpdateJournalInTx(ctx, id, func(op *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		next, persist, err := fn(op)
		if err == nil && next.PrimaryUndo != nil && next.PrimaryUndo.State == r.state && !r.fired {
			r.fired = true
			target = true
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
	info, e := os.Stat(f.op.OriginalPath)
	require.NoError(t, e)
	require.Equal(t, before.Mode().Perm(), info.Mode().Perm())
	require.Equal(t, int64(1700000000), info.ModTime().Unix())
	f.reopen()
	result, e := NewReverter(f.fs, f.repo).revertFile(context.Background(), f.op)
	require.NoError(t, e)
	require.Equal(t, models.RevertOutcomeReverted, result.Outcome)
	require.Equal(t, models.RevertStatusReverted, f.op.RevertStatus)
}

func TestPrimaryUndoSQLiteFailuresReopenAndResume(t *testing.T) {
	for _, state := range []string{"planned", "copying", "sealed", "published", "unlinking", "done"} {
		for _, after := range []bool{false, true} {
			name := state + "/before"
			if after {
				name = state + "/after"
			}
			t.Run(name, func(t *testing.T) {
				f := newPrimaryUndoFixture(t)
				bad := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: state, after: after}
				require.Error(t, beginPrimaryUndo(context.Background(), f.fs, bad, f.op))
				require.True(t, bad.fired)
				f.reopen()
				j := f.journal()
				if state == "planned" && !after {
					require.Nil(t, j)
					require.NoError(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
				} else if state == "copying" && !after {
					require.ErrorContains(t, f.resume(), "manual recovery")
					require.FileExists(t, f.op.NewPath)
					require.NoFileExists(t, f.op.OriginalPath)
					return
				} else if j.State == "unlinking" {
					require.ErrorContains(t, f.resume(), "manual recovery")
					require.Equal(t, "unlinking", f.journal().State)
					require.FileExists(t, f.op.OriginalPath)
					return
				} else {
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
			originalPublish, originalRemove := primaryUndoPublish, primaryUndoRemove
			t.Cleanup(func() { primaryUndoPublish = originalPublish; primaryUndoRemove = originalRemove })
			primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
				kind := "publish"
				if strings.Contains(dst, ".undo-remove.") {
					kind = "take"
				}
				if cut == "before-"+kind {
					return errors.New("synthetic process cut")
				}
				err := originalPublish(fs, src, dst)
				if err == nil && cut == "after-"+kind {
					return errors.New("synthetic process cut after rename")
				}
				return err
			}
			primaryUndoRemove = func(fs afero.Fs, p string) error {
				if cut == "before-remove" {
					return errors.New("synthetic process cut")
				}
				err := originalRemove(fs, p)
				if err == nil && cut == "after-remove" {
					return errors.New("synthetic process cut after unlink")
				}
				return err
			}
			require.Error(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
			primaryUndoPublish, primaryUndoRemove = originalPublish, originalRemove
			f.reopen()
			if f.journal().State == "unlinking" {
				require.ErrorContains(t, f.resume(), "manual recovery")
				require.Equal(t, "unlinking", f.journal().State)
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
			state := "sealed"
			if where == "destination" {
				state = "published"
			}
			if where == "cleanup" {
				state = "done"
			}
			originalRemove := primaryUndoRemove
			t.Cleanup(func() { primaryUndoRemove = originalRemove })
			var err error
			if where == "cleanup" {
				primaryUndoRemove = func(afero.Fs, string) error { return errors.New("stop at cleanup") }
				err = beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op)
				primaryUndoRemove = originalRemove
			} else {
				bad := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: state, after: true}
				err = beginPrimaryUndo(context.Background(), f.fs, bad, f.op)
			}
			require.Error(t, err)
			j := f.journal()
			path := j.Source
			switch where {
			case "stage":
				path = j.Stage
			case "destination":
				path = j.Destination
			case "cleanup":
				path = j.Cleanup
			}
			originalInfo, e := os.Stat(path)
			require.NoError(t, e)
			saved := path + ".owner"
			require.NoError(t, os.Rename(path, saved))
			require.NoError(t, os.WriteFile(path, []byte("synthetic primary video"), originalInfo.Mode().Perm()))
			require.NoError(t, os.Chtimes(path, originalInfo.ModTime(), originalInfo.ModTime()))
			f.reopen()
			require.Error(t, f.resume())
			got, e := os.ReadFile(path)
			require.NoError(t, e)
			require.Equal(t, "synthetic primary video", string(got))
			require.FileExists(t, saved, "the actual owned object survives")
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
			publish := primaryUndoPublish
			t.Cleanup(func() { primaryUndoPublish = publish })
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
				return publish(fs, src, dst)
			}
			require.Error(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
			primaryUndoPublish = publish
			f.reopen()
			require.Error(t, f.resume())
			got, e := os.ReadFile(foreign)
			require.NoError(t, e)
			require.Equal(t, "foreign payload", string(got))
			require.FileExists(t, f.op.NewPath)
		})
	}
}

func TestPrimaryUndoLegacyOccupiedOriginalDoesNotAdoptBytes(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	require.NoError(t, os.WriteFile(f.op.OriginalPath, []byte("synthetic primary video"), 0600))
	result, err := revertPrimaryFileFS(context.Background(), f.fs, f.repo, f.op, func(string, string) {})
	require.NoError(t, err)
	require.Equal(t, models.RevertReasonDestinationConflict, result.Reason)
	require.Nil(t, f.journal())
	require.FileExists(t, f.op.OriginalPath)
	require.FileExists(t, f.op.NewPath)
}

func TestPrimaryUndoCompletedPublishErrorNeedsSealedIdentity(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	publish := primaryUndoPublish
	t.Cleanup(func() { primaryUndoPublish = publish })
	primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
		err := publish(fs, src, dst)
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
	require.NoError(t, os.MkdirAll(filepath.Dir(source), 0755))
	require.NoError(t, os.WriteFile(source, []byte("synthetic primary video"), 0600))
	a, err := os.Open(source)
	require.NoError(t, err)
	aID, _, err := primaryUndoIdentity(a)
	require.NoError(t, err)
	require.NoError(t, a.Close())
	b, err := os.Open(f.op.NewPath)
	require.NoError(t, err)
	bID, _, err := primaryUndoIdentity(b)
	require.NoError(t, err)
	require.NoError(t, b.Close())
	if aID.Device == bID.Device {
		t.Skip("native cross-volume gate needs JAVINIZER_TEST_SECOND_VOLUME on a different volume")
	}
	t.Logf("native cross-volume source device=%d inode=%d, destination device=%d", aID.Device, aID.Inode, bID.Device)
	require.NoError(t, os.Remove(f.op.NewPath))
	f.op.NewPath = source
	require.NoError(t, f.repo.UpdateNonJournalFields(context.Background(), f.op))
	result, err := NewReverter(f.fs, f.repo).revertFile(context.Background(), f.op)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeReverted, result.Outcome, result.Error)
	f.success()
	journal := f.journal()
	require.Equal(t, aID, journal.SourceIdentity, "durable source proof must match the admitted native object")
	restored, err := os.Open(f.op.OriginalPath)
	require.NoError(t, err)
	restoredID, _, err := primaryUndoIdentity(restored)
	require.NoError(t, err)
	require.NoError(t, restored.Close())
	require.True(t, primaryUndoSameObject(journal.StageIdentity, restoredID), "restored file must be the journal-owned published stage")
	require.Equal(t, bID.Device, restoredID.Device)
	require.Equal(t, aID.Mode, restoredID.Mode)
	t.Logf("native restored device=%d inode=%d; admitted source consumed only after owned publication", restoredID.Device, restoredID.Inode)
}

func TestPrimaryUndoRealSQLiteFaultRetainsSealedSource(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	require.NoError(t, f.db.Exec(`CREATE TRIGGER fail_primary_undo_publish BEFORE UPDATE OF generated_files ON batch_file_operations WHEN NEW.generated_files LIKE '%"state":"published"%' BEGIN SELECT RAISE(ABORT, 'synthetic disk write failure'); END`).Error)
	require.ErrorContains(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op), "synthetic disk write failure")
	require.FileExists(t, f.op.OriginalPath)
	require.FileExists(t, f.op.NewPath)
	require.Equal(t, "sealed", f.journal().State)
	require.NoError(t, f.db.Exec(`DROP TRIGGER fail_primary_undo_publish`).Error)
	f.reopen()
	require.NoError(t, f.resume())
	f.success()
}

func TestPrimaryUndoInterruptedCleanupRetainsTerminal(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	remove := primaryUndoRemove
	t.Cleanup(func() { primaryUndoRemove = remove })
	primaryUndoRemove = func(afero.Fs, string) error { return errors.New("retain first cleanup terminal") }
	require.Error(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
	first := f.journal().Cleanup
	require.FileExists(t, first)
	primaryUndoRemove = remove
	f.reopen()
	require.ErrorContains(t, f.resume(), "manual recovery")
	require.Equal(t, first, f.journal().Cleanup, "a restart must retain the original claim and its ownership")
	require.FileExists(t, first)
	require.FileExists(t, f.op.OriginalPath)
}

func TestPrimaryUndoPostProofDestinationSwapRetainsLibrary(t *testing.T) {
	for _, when := range []string{"journal", "take"} {
		t.Run(when, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			swap := func() {
				require.NoError(t, os.Rename(f.op.OriginalPath, f.op.OriginalPath+".owner"))
				require.NoError(t, os.WriteFile(f.op.OriginalPath, []byte("foreign new destination"), 0600))
			}
			var repo database.BatchFileOperationRepositoryInterface = f.repo
			publish := primaryUndoPublish
			t.Cleanup(func() { primaryUndoPublish = publish })
			if when == "journal" {
				repo = &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "unlinking", after: true, hook: func(*models.PrimaryUndo) { swap() }}
			} else {
				primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
					err := publish(fs, src, dst)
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
			got, e := os.ReadFile(j.Destination)
			require.NoError(t, e)
			require.Equal(t, "foreign new destination", string(got))
			require.FileExists(t, j.Destination+".owner")
		})
	}
}

func TestPrimaryUndoSealedCopyDoesNotAcceptMissingLibraryBeforeCleanup(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	bad := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "published", after: true}
	require.Error(t, beginPrimaryUndo(context.Background(), f.fs, bad, f.op))
	require.NoError(t, os.Rename(f.op.NewPath, f.op.NewPath+".external"))
	f.reopen()
	require.Error(t, f.resume())
	require.FileExists(t, f.op.OriginalPath)
	require.FileExists(t, f.op.NewPath+".external")
	require.Equal(t, "published", f.journal().State)
}

func TestPrimaryUndoDanglingOriginalOccupantRetained(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	if err := os.Symlink("does-not-exist", f.op.OriginalPath); err != nil {
		t.Skipf("symlink privilege unavailable: %v", err)
	}
	require.Error(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
	target, err := os.Readlink(f.op.OriginalPath)
	require.NoError(t, err)
	require.Equal(t, "does-not-exist", target)
	require.Nil(t, f.journal())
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
	entered, release := make(chan struct{}), make(chan struct{})
	originalOpen := restoreOpenReplacementSource
	var once sync.Once
	t.Cleanup(func() { restoreOpenReplacementSource = originalOpen })
	restoreOpenReplacementSource = func(fs afero.Fs, path string) (afero.File, error) {
		file, err := originalOpen(fs, path)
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
	require.NoError(t, err, "the streaming copy must not hold BEGIN IMMEDIATE")
	require.NoError(t, <-done)
	f.success()
	ledger, e := models.ParseGeneratedFiles(f.op.GeneratedFiles)
	require.NoError(t, e)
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
			require.FileExists(t, f.op.NewPath)
			require.NoFileExists(t, f.op.OriginalPath)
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
			open, publish, remove, syncParent := restoreOpenReplacementSource, primaryUndoPublish, primaryUndoRemove, primaryUndoSyncParent
			restore := func() {
				restoreOpenReplacementSource, primaryUndoPublish, primaryUndoRemove, primaryUndoSyncParent = open, publish, remove, syncParent
			}
			t.Cleanup(restore)
			fired, canceledSyncs := false, 0
			stop := func() { fired = true; cancel() }
			opens := map[string]int{}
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
				return &primaryUndoFaultFile{File: file, fail: func(operation string, n int) error {
					if fired {
						return nil
					}
					claim := strings.Contains(path, ".undo-remove.")
					if (cut == "before-metadata" && path == j.Source && operation == "stat" && n == 5) ||
						(cut == "before-publish" && path == j.Stage && at == 1 && operation == "close") ||
						(cut == "destination-hash" && path == j.Destination && operation == "read") ||
						(cut == "source-hash" && path == j.Source && operation == "read") ||
						(cut == "after-claim-source-hash" && path == j.Source && at == 3 && operation == "read") ||
						(cut == "before-take" && path == j.Source && at == 3 && operation == "close") ||
						(cut == "claimed-hash" && claim && operation == "read") ||
						(cut == "before-unlink" && claim && at == 3 && operation == "close") {
						stop()
					}
					return nil
				}}, nil
			}
			primaryUndoPublish = func(fs afero.Fs, source, destination string) error {
				err := publish(fs, source, destination)
				if err == nil && source == j.Stage && (cut == "after-publish" || cut == "after-publish-error") {
					stop()
				}
				if err == nil && ((cut == "after-publish-error" && source == j.Stage) || (cut == "after-take-error" && source == j.Source)) {
					stop()
					return fsutil.ErrPublishCompleted
				}
				return err
			}
			primaryUndoRemove = func(fs afero.Fs, path string) error {
				err := remove(fs, path)
				if err == nil && cut == "after-unlink" {
					stop()
				}
				return err
			}
			primaryUndoSyncParent = func(path string) error {
				if ctx.Err() != nil {
					canceledSyncs++
				}
				return syncParent(path)
			}
			err := resumePrimaryUndo(ctx, f.fs, f.repo, f.op, j)
			require.True(t, fired, cut)
			require.ErrorIs(t, err, context.Canceled)
			if cut == "after-take-error" {
				require.ErrorIs(t, err, fsutil.ErrPublishCompleted)
			}
			if cut == "after-publish" || cut == "after-publish-error" || cut == "after-take-error" || cut == "claimed-hash" || cut == "before-unlink" || cut == "after-unlink" {
				require.Positive(t, canceledSyncs, "completed namespace mutations still need their sync tail")
			}
			restore()
			f.reopen()
			saved := f.journal()
			beforeRetry := f.op.GeneratedFiles
			if saved.State == "unlinking" {
				got, err := os.ReadFile(saved.Destination)
				require.NoError(t, err)
				require.Equal(t, "synthetic primary video", string(got))
				if cut == "claimed-hash" || cut == "before-unlink" || cut == "after-take-error" {
					got, err = os.ReadFile(saved.Cleanup)
					require.NoError(t, err)
					require.Equal(t, "synthetic primary video", string(got))
					require.NoFileExists(t, saved.Source)
				} else if cut == "after-unlink" {
					require.NoFileExists(t, saved.Source)
					require.NoFileExists(t, saved.Cleanup)
				} else {
					require.FileExists(t, saved.Source)
					require.NoFileExists(t, saved.Cleanup)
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
			open, publish, remove, syncParent := restoreOpenReplacementSource, primaryUndoPublish, primaryUndoRemove, primaryUndoSyncParent
			restore := func() {
				restoreOpenReplacementSource, primaryUndoPublish, primaryUndoRemove, primaryUndoSyncParent = open, publish, remove, syncParent
			}
			t.Cleanup(restore)
			fired, canceledSyncs, destinationOpens := false, 0, 0
			stop := func() { fired = true; cancel() }
			restoreOpenReplacementSource = func(fs afero.Fs, path string) (afero.File, error) {
				file, err := open(fs, path)
				if err != nil {
					return nil, err
				}
				if path == j.Destination {
					destinationOpens++
				}
				at := destinationOpens
				return &primaryUndoFaultFile{File: file, fail: func(operation string, _ int) error {
					if !fired && path == j.Destination &&
						((cut == "destination-hash" && operation == "read") ||
							(cut == "before-take" && at == 3 && operation == "close") ||
							(cut == "before-unlink" && at == 5 && operation == "close")) {
						stop()
					}
					return nil
				}}, nil
			}
			primaryUndoPublish = func(fs afero.Fs, source, destination string) error {
				err := publish(fs, source, destination)
				if err == nil && source == stage.Path && (cut == "after-take" || cut == "after-take-error") {
					stop()
					if cut == "after-take-error" {
						return fsutil.ErrPublishCompleted
					}
				}
				return err
			}
			primaryUndoRemove = func(fs afero.Fs, path string) error {
				err := remove(fs, path)
				if err == nil && cut == "after-unlink" {
					stop()
				}
				return err
			}
			primaryUndoSyncParent = func(path string) error {
				if ctx.Err() != nil {
					canceledSyncs++
				}
				return syncParent(path)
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
			got, err := os.ReadFile(saved.Destination)
			require.NoError(t, err)
			require.Equal(t, "synthetic primary video", string(got))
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
			publish := primaryUndoPublish
			t.Cleanup(func() { primaryUndoPublish = publish })
			fired, changed := false, false
			claim := ""
			primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
				if src != f.op.NewPath || !strings.Contains(dst, ".undo-remove.") {
					return publish(fs, src, dst)
				}
				fired = true
				claim = dst
				if timing == "before-take" {
					change(src)
					changed = true
				}
				err := publish(fs, src, dst)
				if err == nil && timing == "after-take" {
					change(dst)
					changed = true
				}
				return err
			}
			open := restoreOpenReplacementSource
			t.Cleanup(func() { restoreOpenReplacementSource = open })
			claimOpens := 0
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
			err = beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op)
			require.True(t, fired)
			require.True(t, changed)
			require.Error(t, err, "an edit during the cleanup take must survive")
			f.reopen()
			j := f.journal()
			require.Equal(t, "unlinking", j.State)
			beforeRetry := f.op.GeneratedFiles
			got, err := os.ReadFile(j.Cleanup)
			require.NoError(t, err)
			require.Equal(t, mutated, got)
			require.NoFileExists(t, j.Source)
			got, err = os.ReadFile(j.Destination)
			require.NoError(t, err)
			require.Equal(t, "synthetic primary video", string(got))
			require.ErrorContains(t, f.resume(), "manual recovery")
			f.reload()
			require.Equal(t, beforeRetry, f.op.GeneratedFiles)
			got, err = os.ReadFile(j.Cleanup)
			require.NoError(t, err)
			require.Equal(t, mutated, got)
		})
	}
}

func TestPrimaryUndoCompositionUnprovenPublicationPrecedesResume(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	j := f.pause("published")
	sidecar := filepath.Join(filepath.Dir(j.Source), "unproven.jpg")
	require.NoError(t, os.WriteFile(sidecar, []byte("unproven synthetic sidecar"), 0600))
	ledger, err := models.ParseGeneratedFiles(f.op.GeneratedFiles)
	require.NoError(t, err)
	ledger.PlannedDeletes = append(ledger.PlannedDeletes, models.DeleteEntry{Path: sidecar, RecoveryUnproven: true})
	f.op.GeneratedFiles = models.MarshalLedgerJSON(ledger)
	require.NoError(t, f.repo.Update(context.Background(), f.op))
	f.reload()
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
	for _, path := range []string{j.Source, j.Destination} {
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, "synthetic primary video", string(got))
	}
	got, err := os.ReadFile(sidecar)
	require.NoError(t, err)
	require.Equal(t, "unproven synthetic sidecar", string(got))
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
			ledger, err := models.ParseGeneratedFiles(f.op.GeneratedFiles)
			require.NoError(t, err)
			ledger.PrimaryResident = true
			f.op.GeneratedFiles = models.MarshalLedgerJSON(ledger)
			require.NoError(t, f.repo.Update(context.Background(), f.op))
			f.reload()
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
			got, err := os.ReadFile(j.Source)
			require.NoError(t, err)
			require.Equal(t, "synthetic primary video", string(got))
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
	ledger, err := models.ParseGeneratedFiles(f.op.GeneratedFiles)
	require.NoError(t, err)
	ledger.PrimaryResident = true
	f.op.GeneratedFiles = models.MarshalLedgerJSON(ledger)
	require.NoError(t, f.repo.Update(context.Background(), f.op))
	before := f.op.GeneratedFiles
	require.ErrorContains(t, primaryUndoState(context.Background(), f.repo, &stale, j, "unlinking"), "conflicting resident")
	f.reload()
	require.Equal(t, before, f.op.GeneratedFiles)
	require.FileExists(t, j.Source)
	require.FileExists(t, j.Destination)
}

type primaryUndoReaderFunc func([]byte) (int, error)

func (f primaryUndoReaderFunc) Read(p []byte) (int, error) { return f(p) }

type primaryUndoWriterFunc func([]byte) (int, error)

func (f primaryUndoWriterFunc) Write(p []byte) (int, error) { return f(p) }

type primaryUndoNoFastReader struct{ io.Reader }

func (primaryUndoNoFastReader) WriteTo(io.Writer) (int64, error) { panic("WriterTo bypass") }

type primaryUndoNoFastWriter struct{ io.Writer }

func (primaryUndoNoFastWriter) ReadFrom(io.Reader) (int64, error) { panic("ReaderFrom bypass") }

func TestPrimaryUndoContextStreamingBoundsAndErrors(t *testing.T) {
	for _, phase := range []string{"normal", "before-read", "after-read", "after-write", "eof", "read-error", "write-error", "short-write"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			payload := bytes.Repeat([]byte("x"), primaryUndoCopyChunk*3)
			source := bytes.NewReader(payload)
			var destination bytes.Buffer
			reads, writes := 0, 0
			fault := errors.New("synthetic underlying I/O error")
			reader := primaryUndoReaderFunc(func(p []byte) (int, error) {
				require.NoError(t, ctx.Err(), "no additional read after cancellation")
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
				require.NoError(t, ctx.Err(), "no write started after cancellation")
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
	original := errors.New("original failure")
	syncFailure := errors.New("sync failure")
	syncParent := primaryUndoSyncParent
	t.Cleanup(func() { primaryUndoSyncParent = syncParent })
	calls := 0
	primaryUndoSyncParent = func(path string) error {
		require.Equal(t, "synthetic-mutated-path", path)
		calls++
		return syncFailure
	}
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
	for _, phase := range []string{"hash-identity", "hash-witness", "copy-identity", "copy-witness"} {
		t.Run(phase, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			state := "sealed"
			if strings.HasPrefix(phase, "copy") {
				state = "planned"
			}
			j := f.pause(state)
			open := restoreOpenReplacementSource
			t.Cleanup(func() { restoreOpenReplacementSource = open })
			target, failAt := j.Stage, 3
			switch phase {
			case "hash-witness":
				failAt = 4
			case "copy-identity":
				target = j.Source
				failAt = 4
			case "copy-witness":
				target = j.Source
				failAt = 5
			}
			fired := false
			restoreOpenReplacementSource = func(fs afero.Fs, path string) (afero.File, error) {
				file, err := open(fs, path)
				if err != nil {
					return nil, err
				}
				if path != target {
					return file, nil
				}
				return &primaryUndoFaultFile{File: file, fail: func(op string, n int) error {
					if op == "stat" && n == failAt {
						fired = true
						return errPrimaryUndoFault
					}
					return nil
				}}, nil
			}
			var err error
			if state == "sealed" {
				err = primaryUndoVerify(context.Background(), f.fs, j.Stage, j.StageIdentity, j.SHA256)
			} else {
				err = copyPrimaryUndo(context.Background(), f.fs, f.repo, f.op, j)
			}
			require.ErrorIs(t, err, errPrimaryUndoFault)
			require.True(t, fired)
			require.FileExists(t, j.Source)
			require.NoFileExists(t, j.Destination)
			bytes, err := os.ReadFile(j.Source)
			require.NoError(t, err)
			require.Equal(t, "synthetic primary video", string(bytes))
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
	open := restoreOpenReplacementSource
	t.Cleanup(func() { restoreOpenReplacementSource = open })
	opens, mutations := 0, 0
	restoreOpenReplacementSource = func(fs afero.Fs, path string) (afero.File, error) {
		file, err := open(fs, path)
		if err != nil {
			return nil, err
		}
		if path != j.Stage {
			return file, nil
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
	got, err := os.ReadFile(j.Stage)
	require.NoError(t, err)
	require.Equal(t, replacement, got)
}

func TestPrimaryUndoResumeGenerationRefusalPreservesJournal(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	j := f.pause("copying")
	before := f.op.GeneratedFiles
	random := primaryUndoRandom
	t.Cleanup(func() { primaryUndoRandom = random })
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
			require.Len(t, j.SupersededStages, 1)
			stage := j.SupersededStages[0]
			open, publish, random := restoreOpenReplacementSource, primaryUndoPublish, primaryUndoRandom
			t.Cleanup(func() { restoreOpenReplacementSource = open; primaryUndoPublish = publish; primaryUndoRandom = random })
			restoreOpenReplacementSource = func(fs afero.Fs, path string) (afero.File, error) {
				initial := path == stage.Path
				terminal := strings.HasPrefix(path, stage.Path+".undo-remove.")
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
					err := publish(fs, src, dst)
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
			got, err := os.ReadFile(j.Destination)
			require.NoError(t, err)
			require.Equal(t, expected, string(got))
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
	renamed := false
	fs := &hookFS{Fs: f.fs, onRename: func(source, dest string) error {
		renamed = true
		return &os.LinkError{Op: "rename", Old: source, New: dest, Err: syscall.EXDEV}
	}}
	fault := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "planned"}
	cleaned := false
	result, err := revertPrimaryFileFS(context.Background(), fs, fault, f.op, func(string, string) { cleaned = true })
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
	require.True(t, renamed)
	require.True(t, fault.fired)
	require.False(t, cleaned)
	require.FileExists(t, f.op.NewPath)
	require.NoFileExists(t, f.op.OriginalPath)
	require.Nil(t, f.journal())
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
					ledger, err := models.ParseGeneratedFiles(f.op.GeneratedFiles)
					require.NoError(t, err)
					ledger.PrimaryResident = resident
					ledger.DirectoryMove = &models.DirectoryMove{Original: filepath.Join(filepath.Dir(j.Destination), "missing-original"), Locations: []string{filepath.Join(filepath.Dir(j.Source), "missing-current")}}
					f.op.GeneratedFiles = models.MarshalLedgerJSON(ledger)
					require.NoError(t, f.repo.Update(context.Background(), f.op))
					before := f.op.GeneratedFiles
					contents := make(map[string][]byte)
					identities := make(map[string]os.FileInfo)
					for _, path := range []string{j.Source, j.Stage, j.Destination} {
						info, err := os.Stat(path)
						if os.IsNotExist(err) {
							continue
						}
						require.NoError(t, err)
						identities[path] = info
						contents[path], err = os.ReadFile(path)
						require.NoError(t, err)
					}
					f.reopen()
					result, err := NewReverter(f.fs, f.repo).revertFile(context.Background(), f.op)
					require.NoError(t, err)
					require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
					require.Contains(t, result.Error, "conflicting resident")
					require.Contains(t, result.Error, "manual recovery")
					old := time.Now().Add(-48 * time.Hour)
					jobs := database.NewJobRepository(f.db)
					require.NoError(t, jobs.Create(context.Background(), &models.Job{ID: f.op.BatchJobID, Status: models.JobStatusOrganized, StartedAt: old, OrganizedAt: &old}))
					if withHook {
						jobs.SetOrganizedJobPruneHook(NewReplacementSweeper(f.fs, f.repo).PruneOperationBackups)
					}
					require.NoError(t, jobs.DeleteOrganizedOlderThan(context.Background(), time.Now().Add(-24*time.Hour)))
					f.reopen()
					requireOnlyUndoAdmissionChanged(t, before, f.op.GeneratedFiles)
					require.Equal(t, models.RevertStatusApplied, f.op.RevertStatus)
					job, err := database.NewJobRepository(f.db).FindByID(context.Background(), f.op.BatchJobID)
					require.NoError(t, err)
					require.Equal(t, models.JobStatusOrganized, job.Status)
					for _, path := range []string{j.Source, j.Stage, j.Destination} {
						info, err := os.Stat(path)
						if identities[path] == nil {
							require.True(t, os.IsNotExist(err), path)
							continue
						}
						require.NoError(t, err)
						require.True(t, os.SameFile(identities[path], info), path)
						got, err := os.ReadFile(path)
						require.NoError(t, err)
						require.Equal(t, contents[path], got, path)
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
	ledger, err := models.ParseGeneratedFiles(f.op.GeneratedFiles)
	require.NoError(t, err)
	ledger.DirectoryMove = &models.DirectoryMove{Original: "synthetic-directory-claim"}
	f.op.GeneratedFiles = models.MarshalLedgerJSON(ledger)
	require.NoError(t, f.repo.Update(context.Background(), f.op))
	before := f.op.GeneratedFiles
	f.reopen()
	require.ErrorContains(t, primaryUndoState(context.Background(), f.repo, &stale, j, "unlinking"), "conflicting resident")
	f.reopen()
	require.Equal(t, before, f.op.GeneratedFiles)
	require.Equal(t, models.RevertStatusApplied, f.op.RevertStatus)
	for _, path := range []string{j.Source, j.Destination} {
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, "synthetic primary video", string(got))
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

func (f *primaryUndoFixture) pause(state string) *models.PrimaryUndo {
	f.t.Helper()
	bad := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: state, after: true}
	require.Error(f.t, beginPrimaryUndo(context.Background(), f.fs, bad, f.op))
	require.True(f.t, bad.fired)
	return f.journal()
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
	fs := afero.NewMemMapFs()
	file, e := fs.Create("weak")
	require.NoError(t, e)
	defer file.Close()
	_, _, e = primaryUndoIdentity(file)
	require.ErrorContains(t, e, "strong")
	wrapped := &primaryUndoFaultFile{File: file, fail: func(string, int) error { return errPrimaryUndoFault }}
	_, _, e = primaryUndoIdentity(wrapped)
	require.ErrorIs(t, e, errPrimaryUndoFault)
	dir, e := afero.NewOsFs().Open(t.TempDir())
	require.NoError(t, e)
	defer dir.Close()
	_, _, e = primaryUndoIdentity(dir)
	require.ErrorContains(t, e, "regular")
	f := newPrimaryUndoFixture(t)
	id := models.PrimaryUndoIdentity{Strong: true}
	_, e = primaryUndoOpenPinned(f.fs, t.TempDir(), id, true)
	require.ErrorContains(t, e, "regular")
	opener := restoreOpenReplacementSource
	t.Cleanup(func() { restoreOpenReplacementSource = opener })
	restoreOpenReplacementSource = func(afero.Fs, string) (afero.File, error) { return nil, errPrimaryUndoFault }
	_, e = primaryUndoOpenPinned(f.fs, f.op.NewPath, id, true)
	require.ErrorIs(t, e, errPrimaryUndoFault)
	require.ErrorIs(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op), errPrimaryUndoFault)
}

func TestPrimaryUndoDigestFaults(t *testing.T) {
	for _, fault := range []string{"read", "post-read-stat", "changed-content", "post-read-name", "final-close"} {
		t.Run(fault, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			j := f.pause("sealed")
			open := restoreOpenReplacementSource
			t.Cleanup(func() { restoreOpenReplacementSource = open })
			calls := 0
			restoreOpenReplacementSource = func(fs afero.Fs, p string) (afero.File, error) {
				file, e := open(fs, p)
				if e != nil {
					return nil, e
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
	random := primaryUndoRandom
	t.Cleanup(func() { primaryUndoRandom = random })
	primaryUndoRandom = bytes.NewReader(nil)
	require.Error(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
	primaryUndoRandom = random
	require.NoError(t, f.db.Model(&models.BatchFileOperation{}).Where("id = ?", f.op.ID).Update("generated_files", "{bad").Error)
	next := &models.PrimaryUndo{State: "planned"}
	require.Error(t, primaryUndoWrite(context.Background(), f.repo, f.op, nil, next))
	require.NoError(t, f.db.Model(&models.BatchFileOperation{}).Where("id = ?", f.op.ID).Update("generated_files", "{}").Error)
	require.ErrorContains(t, primaryUndoWrite(context.Background(), f.repo, f.op, next, next), "concurrently")
	j := f.pause("sealed")
	for _, change := range []func(*models.PrimaryUndo){func(j *models.PrimaryUndo) { j.Token = "bad" }, func(j *models.PrimaryUndo) { j.Cleanup = "foreign" }, func(j *models.PrimaryUndo) { j.Cleanup = j.Source + ".undo-remove." + strings.Repeat("x", 32) }} {
		copy := *j
		change(&copy)
		require.Error(t, validatePrimaryUndo(f.op, &copy))
		require.Error(t, resumePrimaryUndo(context.Background(), f.fs, f.repo, f.op, &copy))
	}
	copy := *j
	copy.State = "unknown"
	require.ErrorContains(t, resumePrimaryUndo(context.Background(), f.fs, f.repo, f.op, &copy), "unknown")
	require.ErrorContains(t, cleanupPrimaryUndo(context.Background(), f.fs, f.repo, f.op, &copy), "")
}

func TestPrimaryUndoCopyBoundaryFaults(t *testing.T) {
	cases := []struct {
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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			j := f.pause(tc.state)
			installPrimaryUndoMetadataUnwrap(t)
			fs := &primaryUndoFaultFS{Fs: f.fs, open: func(p string, _ int, file afero.File) (afero.File, error) {
				target := ""
				if p == j.Source {
					target = "source"
				}
				if p == j.Stage {
					target = "stage"
				}
				if target != tc.target {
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
			old := primaryUndoSyncParent
			t.Cleanup(func() { primaryUndoSyncParent = old })
			calls := 0
			primaryUndoSyncParent = func(path string) error {
				calls++
				if calls == at {
					return errPrimaryUndoFault
				}
				return old(path)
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
				require.NoError(t, fs.MkdirAll("/library", 0755))
				require.NoError(t, afero.WriteFile(fs, "/library/movie", []byte("x"), 0600))
				f.op.NewPath = "/library/movie"
				f.op.OriginalPath = "/incoming/movie"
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
			if kind == "metadata" {
				old := primaryUndoPrepareStage
				t.Cleanup(func() { primaryUndoPrepareStage = old })
				primaryUndoPrepareStage = func(afero.Fs, afero.File, os.FileInfo) error { return errPrimaryUndoFault }
				require.ErrorIs(t, copyPrimaryUndo(context.Background(), f.fs, f.repo, f.op, j), errPrimaryUndoFault)
				return
			}
			old := restoreOpenReplacementSource
			t.Cleanup(func() { restoreOpenReplacementSource = old })
			changed := false
			restoreOpenReplacementSource = func(fs afero.Fs, p string) (afero.File, error) {
				file, e := old(fs, p)
				if e != nil {
					return nil, e
				}
				return &primaryUndoFaultFile{File: file, afterRead: func() {
					if !changed {
						changed = true
						require.NoError(t, os.Chtimes(p, junkTime, junkTime))
					}
				}}, nil
			}
			require.ErrorContains(t, copyPrimaryUndo(context.Background(), f.fs, f.repo, f.op, j), "source changed")
		})
	}
}

var junkTime = func() time.Time { return time.Unix(1800000000, 0) }()

func TestPrimaryUndoPublishedRecoveryRefusals(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	j := f.pause("sealed")
	require.NoError(t, os.Link(j.Stage, j.Destination))
	require.ErrorContains(t, resumePrimaryUndo(context.Background(), f.fs, f.repo, f.op, j), "stage remains")
	require.FileExists(t, j.Source)
	require.FileExists(t, j.Stage)
	require.FileExists(t, j.Destination)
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
			switch kind {
			case "source-reappeared-after-cleanup", "sync-retry":
				j.State = "unlinking"
				j.CleanupFrom = j.Source + ".undo-remove." + strings.Repeat("a", 32)
				j.Cleanup = j.Source + ".undo-remove." + strings.Repeat("b", 32)
				if kind == "sync-retry" {
					require.NoError(t, os.Remove(j.Source))
					old := primaryUndoSyncParent
					t.Cleanup(func() { primaryUndoSyncParent = old })
					primaryUndoSyncParent = func(string) error { return errPrimaryUndoFault }
				}
			case "both-endpoints":
				j.State = "unlinking"
				j.CleanupFrom = j.Source
				j.Cleanup = j.Source + ".undo-remove." + strings.Repeat("a", 32)
				require.NoError(t, os.WriteFile(j.Cleanup, []byte("foreign"), 0600))
			case "invalid-state":
				j.State = "invalid"
			case "source-reappeared-before-cleanup":
				j.State = "unlinking"
				j.CleanupFrom = j.Source + ".undo-remove." + strings.Repeat("a", 32)
				j.Cleanup = j.Source + ".undo-remove." + strings.Repeat("b", 32)
				require.NoError(t, os.Rename(j.Source, j.Cleanup))
				require.NoError(t, os.WriteFile(j.Source, []byte("foreign"), 0600))
			case "entropy":
				old := primaryUndoRandom
				t.Cleanup(func() { primaryUndoRandom = old })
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
			repo := database.BatchFileOperationRepositoryInterface(f.repo)
			publish := primaryUndoPublish
			open := restoreOpenReplacementSource
			t.Cleanup(func() { primaryUndoPublish = publish; restoreOpenReplacementSource = open })
			if kind == "destination-after-journal" {
				repo = &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "unlinking", onlyHook: true, hook: func(*models.PrimaryUndo) {
					require.NoError(t, os.Rename(j.Destination, j.Destination+".owner"))
					require.NoError(t, os.WriteFile(j.Destination, []byte("foreign"), 0600))
				}}
			}
			if kind == "terminal-substitute" || kind == "source-reoccupied" {
				primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
					err := publish(fs, src, dst)
					if err != nil {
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
					file, e := open(fs, path)
					if e != nil {
						return nil, e
					}
					if path == j.Destination {
						destOpens++
					}
					fail := (kind == "terminal-close" && strings.Contains(path, ".undo-remove.")) || (kind == "destination-close" && path == j.Destination && destOpens == 5)
					if !fail {
						return file, nil
					}
					return &primaryUndoFaultFile{File: file, fail: func(op string, _ int) error {
						if op == "close" {
							return errPrimaryUndoFault
						}
						return nil
					}}, nil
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
		t.Skip("Windows uses write-through moves instead of directory fsync")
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
			require.Len(t, j.SupersededStages, 1)
			var repo database.BatchFileOperationRepositoryInterface = f.repo
			fault := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "primary_removed"}
			publish, remove, syncParent := primaryUndoPublish, primaryUndoRemove, primaryUndoSyncParent
			t.Cleanup(func() { primaryUndoPublish = publish; primaryUndoRemove = remove; primaryUndoSyncParent = syncParent })
			switch cut {
			case "before-claim", "after-claim":
				fault.after = cut == "after-claim"
				repo = fault
			case "destination-after-claim":
				fault.onlyHook = true
				fault.hook = func(*models.PrimaryUndo) {
					require.NoError(t, os.Rename(j.Destination, j.Destination+".owner"))
					require.NoError(t, os.WriteFile(j.Destination, []byte("foreign"), 0600))
				}
				repo = fault
			case "before-take", "after-take":
				primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
					if cut == "before-take" {
						return errPrimaryUndoFault
					}
					if err := publish(fs, src, dst); err != nil {
						return err
					}
					return errPrimaryUndoFault
				}
			case "before-remove", "after-remove":
				primaryUndoRemove = func(fs afero.Fs, path string) error {
					if cut == "before-remove" {
						return errPrimaryUndoFault
					}
					if err := remove(fs, path); err != nil {
						return err
					}
					return errPrimaryUndoFault
				}
			case "after-sync":
				primaryUndoSyncParent = func(string) error { return errPrimaryUndoFault }
			case "before-pop":
				fault.fired = true
				repo = fault
				primaryUndoRemove = func(fs afero.Fs, path string) error { err := remove(fs, path); fault.fired = false; return err }
			}
			require.Error(t, cleanupSupersededPrimaryUndo(context.Background(), f.fs, repo, f.op, j))
			saved := f.journal()
			require.Equal(t, "primary_removed", saved.State)
			require.Len(t, saved.SupersededStages, 1)
			require.True(t, models.PrimaryUndoNeedsRetention(*f.op))
			if cut == "destination-after-claim" {
				got, err := os.ReadFile(j.Destination)
				require.NoError(t, err)
				require.Equal(t, "foreign", string(got))
				require.FileExists(t, j.Destination+".owner")
			} else {
				got, err := os.ReadFile(j.Destination)
				require.NoError(t, err)
				require.Equal(t, "synthetic primary video", string(got))
			}
			primaryUndoPublish, primaryUndoRemove, primaryUndoSyncParent = publish, remove, syncParent
			if saved.SupersededStages[0].Cleanup != "" {
				before := f.op.GeneratedFiles
				require.Error(t, f.resume())
				require.Equal(t, before, f.op.GeneratedFiles, "interrupted claim ownership must not be superseded")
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
		func(s *models.PrimaryUndoStage) { s.Path = j.Stage }, func(s *models.PrimaryUndoStage) { s.Path = "foreign" }, func(s *models.PrimaryUndoStage) { s.Identity.Strong = false },
		func(s *models.PrimaryUndoStage) { s.Cleanup = "foreign" }, func(s *models.PrimaryUndoStage) { s.Cleanup = s.Path + ".undo-remove." + strings.Repeat("x", 32) },
	} {
		copy := clonePrimaryUndo(j)
		stage := models.PrimaryUndoStage{Path: j.Stage + "." + strings.Repeat("a", 32), Identity: j.StageIdentity}
		change(&stage)
		copy.SupersededStages = []models.PrimaryUndoStage{stage}
		require.Error(t, validatePrimaryUndo(f.op, &copy))
	}
	copy := clonePrimaryUndo(j)
	copy.SupersededStages = []models.PrimaryUndoStage{{Path: j.Stage + "." + strings.Repeat("a", 32), Identity: j.StageIdentity}}
	require.NoError(t, validatePrimaryUndo(f.op, &copy))
	copy.SupersededStages[0].CleanupFrom = copy.SupersededStages[0].Path
	copy.SupersededStages[0].Cleanup = copy.SupersededStages[0].Path + ".undo-remove." + strings.Repeat("b", 32)
	require.NoError(t, validatePrimaryUndo(f.op, &copy))
	before := f.op.GeneratedFiles
	copy = clonePrimaryUndo(j)
	copy.StageIdentity.Strong = false
	require.Error(t, rotatePrimaryUndoStage(context.Background(), f.repo, f.op, &copy))
	random := primaryUndoRandom
	t.Cleanup(func() { primaryUndoRandom = random })
	primaryUndoRandom = strings.NewReader("")
	require.Error(t, rotatePrimaryUndoStage(context.Background(), f.repo, f.op, j))
	primaryUndoRandom = random
	copy = clonePrimaryUndo(j)
	copy.State = "stale"
	require.Error(t, rotatePrimaryUndoStage(context.Background(), f.repo, f.op, &copy))
	require.Equal(t, before, f.op.GeneratedFiles)
	require.FileExists(t, j.Source)
	require.FileExists(t, j.Stage)
}

func TestPrimaryUndoNeverReopensSupersededStageWritable(t *testing.T) {
	installPrimaryUndoMetadataUnwrap(t)
	f := newPrimaryUndoFixture(t)
	j := f.pause("copying")
	oldStage := j.Stage
	fs := &primaryUndoFaultFS{Fs: f.fs, open: func(path string, flags int, file afero.File) (afero.File, error) {
		if path == oldStage && flags&(os.O_WRONLY|os.O_RDWR|os.O_TRUNC) != 0 {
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
			probe, readErr := os.Open(f.op.NewPath)
			if probe != nil {
				require.NoError(t, probe.Close())
			}
			err := beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op)
			if readErr != nil {
				require.Error(t, err)
				require.FileExists(t, f.op.NewPath)
				require.NoFileExists(t, f.op.OriginalPath)
				return
			}
			require.NoError(t, err)
			info, err := os.Stat(f.op.OriginalPath)
			require.NoError(t, err)
			require.Equal(t, mode, info.Mode().Perm())
			require.NoFileExists(t, f.op.NewPath)
		})
	}
}

type primaryUndoParentNamespaceFS struct {
	afero.Fs
	created, renamedSource, renamedDestination string
}

func (f *primaryUndoParentNamespaceFS) Stat(string) (os.FileInfo, error) {
	return nil, os.ErrNotExist
}
func (f *primaryUndoParentNamespaceFS) MkdirAll(path string, _ os.FileMode) error {
	f.created = path
	return nil
}
func (f *primaryUndoParentNamespaceFS) Rename(source, destination string) error {
	f.renamedSource, f.renamedDestination = source, destination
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
	require.Empty(t, op.GeneratedFiles, "same-volume namespace selection must not enter EXDEV recovery")
}

func TestPrimaryUndoParentNamespacePreservesRelativeAndVirtualPaths(t *testing.T) {
	for _, destination := range []string{filepath.Join("relative", "incoming", "movie.mkv"), filepath.Join(string(filepath.Separator), "virtual", "incoming", "movie.mkv")} {
		t.Run(destination, func(t *testing.T) {
			want, err := fsutil.CanonicalizePath(filepath.Dir(destination))
			require.NoError(t, err)
			primaryUndoCheckParentNamespace(t, destination, want)
		})
	}
	parent := filepath.Join(t.TempDir(), "incoming")
	primaryUndoCheckParentNamespace(t, filepath.Join(parent, "movie.mkv"), parent)
}

func TestPrimaryUndoPlatformAdmissionPolicy(t *testing.T) {
	for _, goos := range []string{"linux", "darwin", "dragonfly", "freebsd", "netbsd", "openbsd"} {
		t.Run(goos, func(t *testing.T) {
			require.NoError(t, primaryUndoDurabilitySupportedOn(goos))
		})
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
		t.Skip("this host has an admitted primary Undo platform policy")
	}
	root := t.TempDir()
	source := filepath.Join(root, "source.mkv")
	destination := filepath.Join(root, "incoming", "original.mkv")
	require.NoError(t, os.WriteFile(source, []byte("synthetic same-volume source"), 0600))
	op := &models.BatchFileOperation{OperationType: models.OperationTypeMove, NewPath: source, OriginalPath: destination}
	result, err := revertPrimaryFileFS(context.Background(), afero.NewOsFs(), newP3OpRepo(), op, func(string, string) {})
	require.NoError(t, err)
	require.Nil(t, result)
	require.Empty(t, op.GeneratedFiles)
	require.NoFileExists(t, source)
	got, err := os.ReadFile(destination)
	require.NoError(t, err)
	require.Equal(t, "synthetic same-volume source", string(got))
}

func TestPrimaryUndoUnsupportedPlatformRefusesBeforeIO(t *testing.T) {
	if primaryUndoDurabilitySupported() == nil {
		if os.Getenv("JAVINIZER_TEST_EXPECT_UNSUPPORTED_PRIMARY_UNDO") == "1" {
			t.Fatal("expected unsupported-platform admission refusal, but the runtime gate admitted it")
		}
		t.Skip("this host has an admitted primary Undo platform policy")
	}
	root := t.TempDir()
	source := filepath.Join(root, "source.mkv")
	destination := filepath.Join(root, "original.mkv")
	stage := destination + ".undo.previous"
	require.NoError(t, os.WriteFile(source, []byte("synthetic retained source"), 0600))
	require.NoError(t, os.WriteFile(stage, []byte("synthetic previous stage"), 0600))
	j := &models.PrimaryUndo{State: "copying", Source: source, Destination: destination, Stage: stage}
	op := &models.BatchFileOperation{OperationType: models.OperationTypeMove, NewPath: source, OriginalPath: destination, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryUndo: j})}
	before := op.GeneratedFiles
	for attempt := 0; attempt < 2; attempt++ {
		require.ErrorContains(t, beginPrimaryUndo(context.Background(), nil, nil, op), "manual recovery")
		require.ErrorContains(t, resumePrimaryUndo(context.Background(), nil, nil, op, j), "manual recovery")
		require.Equal(t, before, op.GeneratedFiles)
		require.Empty(t, j.SupersededStages)
		require.Equal(t, "copying", j.State)
	}
	got, err := os.ReadFile(source)
	require.NoError(t, err)
	require.Equal(t, "synthetic retained source", string(got))
	got, err = os.ReadFile(stage)
	require.NoError(t, err)
	require.Equal(t, "synthetic previous stage", string(got))
	require.NoFileExists(t, destination)
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Len(t, entries, 2, "refused retries must not create additional stage generations")
}

func TestReviewPrimaryUndoReadOnlyStageRetry(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	require.NoError(t, os.Chmod(f.op.NewPath, 0400))
	bad := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "sealed", after: false}
	require.Error(t, beginPrimaryUndo(context.Background(), f.fs, bad, f.op))
	require.True(t, bad.fired)
	f.reopen()
	require.Equal(t, "copying", f.journal().State)
	require.NoError(t, f.resume(), "a failed sealed commit must be retryable for ordinary read-only media")
	f.success()
}

func TestReviewPrimaryUndoRetentionMustKeepRecoveryJournal(t *testing.T) {
	for _, withHook := range []bool{false, true} {
		t.Run(fmt.Sprint(withHook), func(t *testing.T) {
			f := newPrimaryUndoFixture(t)
			old := time.Now().Add(-48 * time.Hour)
			jobs := database.NewJobRepository(f.db)
			require.NoError(t, jobs.Create(context.Background(), &models.Job{ID: f.op.BatchJobID, Status: models.JobStatusOrganized, StartedAt: old, OrganizedAt: &old}))
			j := f.pause("copying")
			if withHook {
				jobs.SetOrganizedJobPruneHook(NewReplacementSweeper(f.fs, f.repo).PruneOperationBackups)
			}
			require.NoError(t, jobs.DeleteOrganizedOlderThan(context.Background(), time.Now().Add(-24*time.Hour)))
			f.reload()
			require.FileExists(t, j.Stage)
			var job models.Job
			require.NoError(t, f.db.Where("id = ?", f.op.BatchJobID).First(&job).Error)
			require.Equal(t, models.JobStatusOrganized, job.Status, "a skipped recovery must not retain the pruning fence")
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
	require.Equal(t, int64(len(replacement)), info.Size())
	repo := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "unlinking", onlyHook: true, hook: func(*models.PrimaryUndo) {
		require.NoError(t, os.WriteFile(j.Source, replacement, info.Mode().Perm()))
		require.NoError(t, os.Chtimes(j.Source, info.ModTime(), info.ModTime()))
	}}
	err = cleanupPrimaryUndo(context.Background(), f.fs, repo, f.op, j)
	require.Error(t, err, "changed source payload during journal round trip must not be consumed on old hash")
	got, err := os.ReadFile(j.Source)
	require.NoError(t, err)
	require.Equal(t, replacement, got)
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
		if gateErr = os.WriteFile(f.ready, []byte("ready"), 0600); gateErr != nil {
			return
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(f.release); err == nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		gateErr = errors.New("release timeout")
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
	fs := &primaryUndoFaultFS{Fs: afero.NewOsFs(), open: func(path string, flags int, file afero.File) (afero.File, error) {
		if strings.HasPrefix(path, op.OriginalPath+".undo.") && flags&os.O_RDWR != 0 {
			return &reviewPausedProducer{File: file, ready: os.Getenv("REVIEW_READY"), release: os.Getenv("REVIEW_RELEASE")}, nil
		}
		return file, nil
	}}
	result, err := NewReverter(fs, repo).revertFile(context.Background(), op)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, models.RevertOutcomeFailed, result.Outcome, "stale producer must not seal after a newer generation completes")
}
func TestReviewPrimaryUndoSeparateStaleProducer(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	j := f.pause("planned")
	ready, release := filepath.Join(t.TempDir(), "ready"), filepath.Join(t.TempDir(), "release")
	cmd := exec.Command(os.Args[0], "-test.run=^TestReviewPrimaryUndoSeparateProducerHelper$", "-test.v")
	cmd.Env = append(os.Environ(), "REVIEW_PRIMARY_UNDO_DB="+f.path, "REVIEW_READY="+ready, "REVIEW_RELEASE="+release)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	require.NoError(t, cmd.Start())
	defer func() { _ = cmd.Process.Kill() }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("producer not ready: %s", out.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	result, err := NewReverter(f.fs, f.repo).revertFile(context.Background(), f.op)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeReverted, result.Outcome)
	require.NoError(t, os.WriteFile(release, []byte("go"), 0600))
	require.NoError(t, cmd.Wait(), out.String())
	got, err := os.ReadFile(j.Destination)
	require.NoError(t, err)
	require.Equal(t, "synthetic primary video", string(got))
	require.NoFileExists(t, j.Source)
	f.reload()
	require.Equal(t, models.RevertStatusReverted, f.op.RevertStatus, "losing stale producer must not regress completed status")
}

func TestReviewPrimaryUndoDestinationRestampedDuringFinalSourceHash(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	j := f.pause("published")
	info, err := os.Stat(j.Destination)
	require.NoError(t, err)
	foreign := []byte("new media bytes!!!!!!!!")
	require.Equal(t, info.Size(), int64(len(foreign)))
	armed, changed := false, false
	repo := &primaryUndoFaultRepo{BatchFileOperationRepositoryInterface: f.repo, state: "unlinking", onlyHook: true, hook: func(*models.PrimaryUndo) { armed = true }}
	open := restoreOpenReplacementSource
	t.Cleanup(func() { restoreOpenReplacementSource = open })
	restoreOpenReplacementSource = func(fs afero.Fs, path string) (afero.File, error) {
		file, err := open(fs, path)
		if err != nil {
			return nil, err
		}
		if armed && path == j.Source {
			return &primaryUndoFaultFile{File: file, fail: func(op string, _ int) error {
				if op == "read" && !changed {
					changed = true
					require.NoError(t, os.WriteFile(j.Destination, foreign, info.Mode().Perm()))
					require.NoError(t, os.Chtimes(j.Destination, info.ModTime(), info.ModTime()))
				}
				return nil
			}}, nil
		}
		return file, nil
	}
	require.Error(t, cleanupPrimaryUndo(context.Background(), f.fs, repo, f.op, j))
	require.True(t, changed)
	got, err := os.ReadFile(j.Destination)
	require.NoError(t, err)
	require.Equal(t, foreign, got)
	got, err = os.ReadFile(j.Cleanup)
	require.NoError(t, err)
	require.Equal(t, "synthetic primary video", string(got))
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
	publish := primaryUndoPublish
	primaryUndoPublish = func(fs afero.Fs, src, dst string) error {
		if src == op.NewPath {
			if err := os.WriteFile(os.Getenv("PRIMARY_UNDO_CLAIM_READY"), []byte("ready"), 0600); err != nil {
				return err
			}
			deadline := time.Now().Add(10 * time.Second)
			for {
				if _, err := os.Stat(os.Getenv("PRIMARY_UNDO_CLAIM_RELEASE")); err == nil {
					break
				}
				if time.Now().After(deadline) {
					return errors.New("claim release timeout")
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		return publish(fs, src, dst)
	}
	primaryUndoRemove = func(afero.Fs, string) error { return errors.New("synthetic process interruption before claim removal") }
	result, err := NewReverter(afero.NewOsFs(), repo).revertFile(context.Background(), op)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
}

func TestReviewPrimaryUndoSeparateCleanupClaimRetainsEndpoints(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	f.pause("published")
	ready, release := filepath.Join(t.TempDir(), "ready"), filepath.Join(t.TempDir(), "release")
	cmd := exec.Command(os.Args[0], "-test.run=^TestReviewPrimaryUndoCleanupClaimProcessHelper$", "-test.v")
	cmd.Env = append(os.Environ(), "PRIMARY_UNDO_CLAIM_DB="+f.path, "PRIMARY_UNDO_CLAIM_READY="+ready, "PRIMARY_UNDO_CLAIM_RELEASE="+release)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	require.NoError(t, cmd.Start())
	defer func() { _ = cmd.Process.Kill() }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("claim producer not ready: %s", out.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	j := f.journal()
	require.Equal(t, "unlinking", j.State)
	before := f.op.GeneratedFiles
	result, err := NewReverter(f.fs, f.repo).revertFile(context.Background(), f.op)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
	require.Contains(t, result.Error, "manual recovery")
	f.reload()
	require.Equal(t, before, f.op.GeneratedFiles, "a resumer must not supersede the delayed process's claim")
	require.FileExists(t, j.Source)
	require.NoError(t, os.WriteFile(release, []byte("go"), 0600))
	require.NoError(t, cmd.Wait(), out.String())
	got, err := os.ReadFile(j.Cleanup)
	require.NoError(t, err)
	require.Equal(t, "synthetic primary video", string(got))
	got, err = os.ReadFile(j.Destination)
	require.NoError(t, err)
	require.Equal(t, "synthetic primary video", string(got))
	require.NoFileExists(t, j.Source)
	f.reopen()
	require.ErrorContains(t, f.resume(), "manual recovery")
	require.Equal(t, before, f.op.GeneratedFiles)
	got, err = os.ReadFile(j.Cleanup)
	require.NoError(t, err)
	require.Equal(t, "synthetic primary video", string(got))
}

func TestReviewPrimaryUndoPruneClaimWinsAdmission(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	old := time.Now().Add(-48 * time.Hour)
	jobs := database.NewJobRepository(f.db)
	require.NoError(t, jobs.Create(context.Background(), &models.Job{ID: f.op.BatchJobID, Status: models.JobStatusOrganized, StartedAt: old, OrganizedAt: &old}))
	claimed, release := make(chan struct{}), make(chan struct{})
	jobs.SetOrganizedJobPruneHook(func(context.Context, []models.BatchFileOperation) error { close(claimed); <-release; return nil })
	done := make(chan error, 1)
	go func() { done <- jobs.DeleteOrganizedOlderThan(context.Background(), time.Now().Add(-24*time.Hour)) }()
	<-claimed
	err := beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op)
	require.Error(t, err)
	require.FileExists(t, f.op.NewPath)
	require.NoFileExists(t, f.op.OriginalPath)
	stages, err := filepath.Glob(f.op.OriginalPath + ".undo.*")
	require.NoError(t, err)
	require.Empty(t, stages, "a failed admission must not create a stage")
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
			got, err := os.ReadFile(f.op.NewPath)
			require.NoError(t, err)
			require.Equal(t, "synthetic primary video", string(got))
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
			require.Equal(t, "done", j.State)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			open, syncParent := restoreOpenReplacementSource, primaryUndoSyncParent
			t.Cleanup(func() { restoreOpenReplacementSource, primaryUndoSyncParent = open, syncParent })
			primaryUndoSyncParent = func(string) error {
				t.Error("terminal verification must not sync an unmodified namespace")
				return nil
			}
			failure := errors.New("synthetic terminal verification failure")
			opens, closes := 0, 0
			restoreOpenReplacementSource = func(fs afero.Fs, path string) (afero.File, error) {
				file, err := open(fs, path)
				if err != nil || path != j.Destination {
					return file, err
				}
				opens++
				at := opens
				return &primaryUndoFaultFile{File: file, fail: func(operation string, _ int) error {
					if operation == "close" {
						closes++
						if at == 1 {
							cancel()
						}
					}
					if (fault == "read" && operation == "read") ||
						(fault == "named-close" && at == 2 && operation == "close") {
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
			require.Equal(t, opens, closes, "all verification pins must still close")
			f.success()
		})
	}
}

func TestPrimaryUndoTerminalCloseCancellationBlocksMetadata(t *testing.T) {
	f := newPrimaryUndoFixture(t)
	require.NoError(t, beginPrimaryUndo(context.Background(), f.fs, f.repo, f.op))
	require.Equal(t, "done", f.journal().State)
	artifact := filepath.Join(filepath.Dir(f.op.NewPath), "generated.nfo")
	nfoPath := filepath.Join(filepath.Dir(f.op.OriginalPath), "movie.nfo")
	require.NoError(t, os.WriteFile(artifact, []byte("generated metadata"), 0600))
	require.NoError(t, os.WriteFile(nfoPath, []byte("new metadata"), 0600))
	ledger, err := models.ParseGeneratedFiles(f.op.GeneratedFiles)
	require.NoError(t, err)
	ledger.Delete = append(ledger.Delete, artifact)
	f.op.GeneratedFiles = models.MarshalLedgerJSON(ledger)
	f.op.NFOPath, f.op.NFOSnapshot = nfoPath, "saved metadata"
	require.NoError(t, f.repo.Update(context.Background(), f.op))
	f.reopen()
	beforeLedger, beforeStatus := f.op.GeneratedFiles, f.op.RevertStatus
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	open := restoreOpenReplacementSource
	t.Cleanup(func() { restoreOpenReplacementSource = open })
	opens, closes := 0, 0
	restoreOpenReplacementSource = func(fs afero.Fs, path string) (afero.File, error) {
		file, err := open(fs, path)
		if err != nil || path != f.op.OriginalPath {
			return file, err
		}
		opens++
		if opens != 1 {
			return file, nil
		}
		return &primaryUndoFaultFile{File: file, fail: func(operation string, _ int) error {
			if operation == "close" {
				closes++
				cancel()
			}
			return nil
		}}, nil
	}
	result, err := NewReverter(f.fs, f.repo).revertFile(ctx, f.op)
	require.Equal(t, 1, closes, "cancel only from the terminal verification pin's deferred Close")
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeFailed, result.Outcome)
	require.Contains(t, result.Error, context.Canceled.Error())
	artifactBody, err := os.ReadFile(artifact)
	require.NoError(t, err, "cancellation must prevent generated-file removal")
	require.Equal(t, "generated metadata", string(artifactBody))
	nfoBody, err := os.ReadFile(nfoPath)
	require.NoError(t, err)
	require.Equal(t, "new metadata", string(nfoBody), "cancellation must prevent NFO snapshot restoration")
	restoreOpenReplacementSource = open
	f.reopen()
	require.Equal(t, beforeStatus, f.op.RevertStatus)
	requireOnlyUndoAdmissionChanged(t, beforeLedger, f.op.GeneratedFiles)
	f.success()

	result, err = NewReverter(f.fs, f.repo).revertFile(context.Background(), f.op)
	require.NoError(t, err)
	require.Equal(t, models.RevertOutcomeReverted, result.Outcome)
	require.NoFileExists(t, artifact)
	nfoBody, err = os.ReadFile(nfoPath)
	require.NoError(t, err)
	require.Equal(t, "saved metadata", string(nfoBody))
	f.success()
}
