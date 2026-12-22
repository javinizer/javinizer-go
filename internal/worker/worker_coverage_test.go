package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/mocks"
	wfmocks "github.com/javinizer/javinizer-go/internal/mocks/workflow"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

// ReconcileRekeyWitnesses with nil fs returns 0.
func TestReconcileRekeyWitnessesNilFs(t *testing.T) {
	cl := &TempDirCleaner{fs: nil, tempDir: "/tmp", jobRepo: nil}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}

// ReconcileRekeyWitnesses with a corrupt rekey witness skips it.
func TestReconcileRekeyWitnessesCorruptRekeyWitness(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JC"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-OLD.json"), []byte("{bad"), 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JC").Return(nil, database.ErrNotFound).Maybe()
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	// corrupt witness left in place
	_, wErr := fs.Stat(filepath.Join(dir, ".rekey-OLD.json"))
	assert.NoError(t, wErr)
}

// reconcilePromoteWitness: corrupt witness left in place.
func TestReconcilePromoteCorruptWitness(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-PI-1.json"), []byte("{bad"), 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}

// reconcilePromoteWitness: job lookup error returns 0.
func TestReconcilePromoteJobLookupError(t *testing.T) {
	fs, dir := witnessFixture(t)
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(nil, errors.New("db down"))
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}

// reconcileCropWitness: corrupt witness left in place.
func TestReconcileCropCorruptWitness(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-stage-x.json"), []byte("{bad"), 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}

// reconcileCropWitness: job lookup error returns 0.
func TestReconcileCropJobLookupError(t *testing.T) {
	fs, dir := witnessFixture(t)
	witness, _ := json.Marshal(poster.CropWitness{PosterID: "CP-1", ResultID: "res-c", StageID: "stage-x", CroppedURL: "https://x"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-stage-x.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(nil, errors.New("db down"))
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}

// markStarted returns context.Canceled when the lifecycle was cancelled
// before the claim.
func TestMarkStartedCancelledBeforeClaim(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	job.lifecycle.cancelled = true
	job.lifecycle.Status = models.JobStatusPending
	err := job.Controller().StartScrape(context.Background(), nil, ScrapePhaseConfig{})
	require.NoError(t, err, "cancelled-before-claim returns nil")
	assert.Equal(t, models.JobStatusPending, job.lifecycle.GetJobStatus(), "claim refused — status unchanged")
}

func TestRekeyBlockedByPromoteWitness(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	fs := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-SSNI-R1.json"), []byte("{}"), 0o644))
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	var conflict *EditAdmissionConflictError
	require.ErrorAs(t, m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"}), &conflict)
	assert.Contains(t, conflict.Message, "promote")
}

func TestRekeyBlockedByCropWitness(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	fs := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-SSNI-R1.crop-x.json"), []byte(`{"poster_id":"SSNI-R1"}`), 0o644))
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	var conflict *EditAdmissionConflictError
	require.ErrorAs(t, m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"}), &conflict)
	assert.Contains(t, conflict.Message, "crop")
}

func TestRekeyWitnessRenameFailure(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	base := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "SSNI-R1-full.jpg"), []byte("x"), 0o644))
	fs := newRenameFailAllFS(base, "rename blocked")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "witness rename")
}

func TestRekeyCommitRollbackIncompleteKeepsWitness(t *testing.T) {
	store, base, dir := familyRelocationSetup(t)
	fs := newSeqRenameFailFS(base, map[int]bool{4: true})
	committer := NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JOB-9", newKeyedMutexRegistry())
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9", committer: committer, envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
		return &models.Job{}, nil
	}})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.ErrorContains(t, err, "tx wedged")
	_, wErr := base.Stat(filepath.Join(dir, ".rekey-SSNI-R1.json"))
	assert.NoError(t, wErr, "witness kept when rollback incomplete")
}

func TestStartScrapeGoneMidWait(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	rel, err := job.admission.AdmitShared()
	require.NoError(t, err)
	go func() {
		time.Sleep(50 * time.Millisecond)
		job.admission.MarkGone()
	}()
	err = job.Controller().StartScrape(context.Background(), nil, ScrapePhaseConfig{})
	require.ErrorIs(t, err, ErrJobGone)
	rel()
}

func TestStartApplyGoneMidWait(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.lifecycle.Status = models.JobStatusCompleted
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	rel, err := job.admission.AdmitShared()
	require.NoError(t, err)
	go func() {
		time.Sleep(50 * time.Millisecond)
		job.admission.MarkGone()
	}()
	err = job.Controller().StartApply(context.Background(), ApplyPhaseConfig{})
	require.ErrorIs(t, err, ErrJobGone)
	rel()
}

func TestStartScrapeCancelledMidWait(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	rel, err := job.admission.AdmitShared()
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- job.Controller().StartScrape(ctx, nil, ScrapePhaseConfig{}) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	require.NoError(t, <-done)
	rel()
}

func TestStartApplyCancelledMidWait(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.lifecycle.Status = models.JobStatusCompleted
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	rel, err := job.admission.AdmitShared()
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- job.Controller().StartApply(ctx, ApplyPhaseConfig{}) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	require.NoError(t, <-done)
	rel()
}

// --- r55 coverage: error-path branches ---

// witness check non-IsNotExist stat error (rekey path)
func TestRekeyWitnessCheckStatError(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	base := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "SSNI-R1-full.jpg"), []byte("x"), 0o644))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".rekey-SSNI-R1.json"), []byte("{\"old_id\":\"UNREL-1\",\"new_id\":\"UNREL-2\"}"), 0o644))
	fs := newOpenFailSuffixFS(base, ".rekey-SSNI-R1.json", "open wedged")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "witness check")
}

// promote/crop witness check non-IsNotExist stat error
func TestRekeyPromoteWitnessCheckStatError(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	base := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "SSNI-R1-full.jpg"), []byte("x"), 0o644))
	// codex cloud P1 reseat: pending witnesses are content-scanned now —
	// wedge the witness READ; the probe must still fail closed.
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".promote-SSNI-R1.json"), []byte("{}"), 0o644))
	fs := newOpenFailSuffixFS(base, ".promote-SSNI-R1.json", "open wedged")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "witness check")
}

// rekey destination stat non-IsNotExist error
func TestRekeyDstStatNonNotExistError(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	base := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "SSNI-R1-full.jpg"), []byte("x"), 0o644))
	fs := newStatFailSuffixFS(base, "SSNI-N9-full.jpg", os.ErrPermission)
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "target stat")
}

// rekey commit-failure rollback complete: witness removed
func TestRekeyCommitRollbackCompleteRemovesWitness(t *testing.T) {
	store, base, dir := familyRelocationSetup(t)
	committer := NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JOB-9", newKeyedMutexRegistry())
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: base, tempDir: "/tmp", jobID: "JOB-9", committer: committer, envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
		return &models.Job{}, nil
	}})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.ErrorContains(t, err, "tx wedged")
	_, wErr := base.Stat(filepath.Join(dir, ".rekey-SSNI-R1.json"))
	assert.Error(t, wErr, "witness swept after complete rollback")
}

// rekey commit success: witness removed
func TestRekeyCommitSuccessRemovesWitness(t *testing.T) {
	store, fs, dir := familyRelocationSetup(t)
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	require.NoError(t, m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"}))
	_, wErr := fs.Stat(filepath.Join(dir, ".rekey-SSNI-R1.json"))
	assert.Error(t, wErr, "witness swept after commit success")
}

// FS helper: blocks WriteFile by blocking Create
// promote reconcile: orphaned dir (NotFound) for promote witness
func TestReconcilePromoteOrphanedDir(t *testing.T) {
	fs, dir := witnessFixture(t)
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(nil, database.ErrNotFound)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	_, wErr := fs.Stat(filepath.Join(dir, ".promote-PI-1.json"))
	assert.NoError(t, wErr, "orphaned: witness left for staleness sweep")
}

// crop reconcile: orphaned dir
func TestReconcileCropOrphanedDir(t *testing.T) {
	fs, dir := witnessFixture(t)
	witness, _ := json.Marshal(poster.CropWitness{PosterID: "CP-1", ResultID: "res-c", StageID: "stage-x", CroppedURL: "https://x"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-stage-x.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(nil, database.ErrNotFound)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}

// crop reconcile: corrupt crop witness (missing fields)
func TestReconcileCropWitnessMissingFields(t *testing.T) {
	fs, dir := witnessFixture(t)
	witness, _ := json.Marshal(poster.CropWitness{PosterID: "CP-1"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-stage-x.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}

// promote reconcile: corrupt promote witness (missing fields)
func TestReconcilePromoteWitnessMissingFields(t *testing.T) {
	fs, dir := witnessFixture(t)
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}

// rekey reconcile: job lookup error
func TestReconcileRekeyJobLookupError(t *testing.T) {
	fs, dir := witnessFixture(t)
	witness, _ := json.Marshal(poster.RekeyWitness{OldID: "OLD", NewID: "NEW", PrevRevision: 0})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-OLD.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(nil, errors.New("db down"))
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}

// rekey reconcile: stat error on newPath
func TestReconcileRekeyNewPathStatError(t *testing.T) {
	base, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "NEW-full.jpg"), []byte("new"), 0o644))
	witness, _ := json.Marshal(poster.RekeyWitness{OldID: "OLD", NewID: "NEW", PrevRevision: 0})
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".rekey-OLD.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowRev(t, "OLD", 0), nil)
	fs := newStatFailSuffixFS(base, "NEW-full.jpg", os.ErrPermission)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "stat error -> reversal not clean -> witness survives")
}

// rekey reconcile: old bytes still there (no reversal needed)
func TestReconcileRekeyOldBytesStillThere(t *testing.T) {
	base, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "NEW-full.jpg"), []byte("new"), 0o644))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "OLD-full.jpg"), []byte("old"), 0o644))
	witness, _ := json.Marshal(poster.RekeyWitness{OldID: "OLD", NewID: "NEW", PrevRevision: 0})
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".rekey-OLD.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowRev(t, "OLD", 0), nil)
	cl := &TempDirCleaner{fs: base, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "old bytes still there -> nothing to reverse")
}

// admission.go: ctx == nil fallback
func TestBeginPhaseNilCtx(t *testing.T) {
	b := newAdmissionBarrier()
	p, err := b.BeginPhase(nil)
	require.NoError(t, err)
	p.Fail()
}

// job_controller.go: StartScrape abort persist failure
func TestStartScrapeAbortPersistFailure(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	job.deps.PersistFn = func() error { return errors.New("disk wedged") }
	rel, err := job.admission.AdmitShared()
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- job.Controller().StartScrape(ctx, nil, ScrapePhaseConfig{}) }()
	assert.Eventually(t, func() bool {
		job.admission.mu.Lock()
		defer job.admission.mu.Unlock()
		return job.admission.pendingPhase == 1
	}, 2*time.Second, 5*time.Millisecond)
	cancel()
	require.NoError(t, <-done)
	rel()
}

// job_controller.go: StartApply abort persist failure
func TestStartApplyAbortPersistFailure(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.lifecycle.Status = models.JobStatusCompleted
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	job.deps.PersistFn = func() error { return errors.New("disk wedged") }
	rel, err := job.admission.AdmitShared()
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- job.Controller().StartApply(ctx, ApplyPhaseConfig{}) }()
	assert.Eventually(t, func() bool {
		job.admission.mu.Lock()
		defer job.admission.mu.Unlock()
		return job.admission.pendingPhase == 1
	}, 2*time.Second, 5*time.Millisecond)
	cancel()
	require.NoError(t, <-done)
	rel()
}

// temp_dir_cleaner.go: rekey reconcile old-path stat non-IsNotExist error
func TestReconcileRekeyOldPathStatError(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-W1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "NEW-full.jpg"), []byte("new"), 0o644))
	witness, _ := json.Marshal(poster.RekeyWitness{OldID: "OLD", NewID: "NEW", PrevRevision: 0})
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".rekey-OLD.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowRev(t, "OLD", 0), nil)
	fs := newStatFailSuffixFS(base, "OLD-full.jpg", os.ErrPermission)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "stat error -> not clean -> witness survives")
}

// temp_dir_cleaner.go: rekey witness sweep non-IsNotExist error (witness already gone)
func TestReconcileRekeyWitnessSweepError(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-W1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	witness, _ := json.Marshal(poster.RekeyWitness{OldID: "OLD", NewID: "NEW", PrevRevision: 0})
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".rekey-OLD.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowRev(t, "NEW", 1), nil)
	// failRemoveFS blocks Remove — witness sweep will log but not fail
	fs := newRemoveFailAllFS(base, "remove blocked")
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	// committed: no reversal needed; witness sweep fails but that's just a warn
	assert.Equal(t, 0, n)
}

// temp_dir_cleaner.go: promote reconcile canon stat non-IsNotExist
func TestReconcilePromoteCanonStatNonNotExist(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-W1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "PI-1-full.jpg"), []byte("x"), 0o644))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "PI-1-full.jpg.bak"), []byte("old"), 0o644))
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1", PrevRevision: 0, OldSHA: map[string]string{"full": poster.SHA256Hex([]byte("old"))}})
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowPosterRev(t, "https://old", 0), nil)
	fs := newStatFailSuffixFS(base, "PI-1-full.jpg", os.ErrPermission)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "canon stat error -> clean=false -> witness survives")
}

// temp_dir_cleaner.go: promote reconcile bak stat non-IsNotExist
func TestReconcilePromoteBakStatNonNotExist(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-W1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "PI-1-full.jpg"), []byte("new"), 0o644))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "PI-1-full.jpg.bak"), []byte("old"), 0o644))
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1", PrevRevision: 0, OldSHA: map[string]string{"full": poster.SHA256Hex([]byte("old"))}})
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowPosterRev(t, "https://old", 0), nil)
	fs := newStatFailSuffixFS(base, ".bak", os.ErrPermission)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "bak stat error -> clean=false")
}

// temp_dir_cleaner.go: promote reconcile witness sweep error (non-IsNotExist)
func TestReconcilePromoteWitnessSweepError(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-W1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "PI-1.jpg"), []byte("new"), 0o644))
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1", PrevRevision: 0})
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowPosterRev(t, "https://x", 1), nil)
	fs := newRemoveFailAllFS(base, "remove blocked")
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}

// temp_dir_cleaner.go: crop reconcile witness sweep error
func TestReconcileCropWitnessSweepError(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-W1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	witness, _ := json.Marshal(poster.CropWitness{PosterID: "CP-1", ResultID: "res-c1", StageID: "stage-x", CroppedURL: cropWitnessFixtureURL, PrevRevision: 0})
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".crop-stage-x.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(cropWitnessJobRow(t, "https://old", 0), nil)
	fs := newRemoveFailAllFS(base, "remove blocked")
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}

// temp_dir_cleaner.go: StartStaleTempCleanup reconcile error + cleanup paths
func TestStartStaleTempCleanupReconcileError(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/tmp/posters", []byte("x"), 0o644)) // force ReadDir error
	repo := mocks.NewMockJobRepositoryInterface(t)
	cl := &TempDirCleaner{fs: base, tempDir: "/tmp", jobRepo: repo}
	stop := cl.StartStaleTempCleanup()
	time.Sleep(300 * time.Millisecond)
	close(stop)
}

// poster_editor.go: crop witness ReadDir error (rerr != nil → continue)
func TestRekeyCropWitnessReadDirError(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	base := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "SSNI-R1-full.jpg"), []byte("x"), 0o644))
	// Write a crop witness with ReadFile-unreadable content (empty dir as a file)
	require.NoError(t, base.MkdirAll(filepath.Join(dir, ".crop-SSNI-R1.crop-x.json"), 0o755))
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: base, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	// The ReadDir will find the .crop-* dir entry; ReadFile will fail → continue
	// The rekey should proceed (not blocked by the unreadable crop witness)
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.NoError(t, err, "unreadable crop witness is skipped, not blocking")
}

// poster_editor: witness sweep failure (failRemoveFS on env.fs)
func TestRekeyWitnessSweepFailureOnSuccess(t *testing.T) {
	store, base, dir := familyRelocationSetup(t)
	_ = dir
	fs := newRemoveFailAllFS(base, "remove blocked")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	require.NoError(t, m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"}))
	// Witness sweep failed but commit succeeded — witness file may remain
	// (failRemoveFS blocks Remove) but the save itself is fine
}

// poster_editor: commit-failure rollback witness sweep failure
func TestRekeyCommitRollbackWitnessSweepFailure(t *testing.T) {
	store, base, dir := familyRelocationSetup(t)
	committer := NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JOB-9", newKeyedMutexRegistry())
	fs := newRemoveFailAllFS(base, "remove blocked")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9", committer: committer, envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
		return &models.Job{}, nil
	}})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.ErrorContains(t, err, "tx wedged")
	// rollback succeeded (Rename works), but witness Remove failed (failRemoveFS)
	// → witness survives (rollbackComplete=true but Remove fails)
	_, wErr := base.Stat(filepath.Join(dir, ".rekey-SSNI-R1.json"))
	assert.NoError(t, wErr, "witness kept when sweep fails")
}

// promote reconcile: canon read fails (need Open to fail on specific file)
// Use a wrapper that fails Open for canon files
func TestReconcilePromoteCanonReadFail(t *testing.T) {
	base, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "PI-1.jpg"), []byte("new"), 0o644))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "PI-1.jpg.bak"), []byte("old"), 0o644))
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1", PrevRevision: 0, OldSHA: map[string]string{"crop": poster.SHA256Hex([]byte("old"))}})
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowPosterRev(t, "https://old", 0), nil)
	_ = dir
	// Open fails on PI-1.jpg → afero.ReadFile fails → clean=false → witness survives
	fs := newOpenFailSuffixFS(base, "PI-1.jpg", "open blocked")
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "canon read fail -> clean=false -> witness survives")
}

// promote reconcile: canon remove fails (failRemoveFS blocks Remove for canon)
func TestReconcilePromoteCanonRemoveFail(t *testing.T) {
	base, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "PI-1.jpg"), []byte("new-uncommitted"), 0o644))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "PI-1.jpg.bak"), []byte("old"), 0o644))
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1", PrevRevision: 0, OldSHA: map[string]string{"crop": poster.SHA256Hex([]byte("old"))}})
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowPosterRev(t, "https://old", 0), nil)
	fs := newRemoveFailAllFS(base, "remove blocked")
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "canon remove fail -> clean=false -> witness survives")
}

// promote reconcile: bak rename fails (noRenameFs blocks rename of bak→canon)
func TestReconcilePromoteBakRenameFail(t *testing.T) {
	base, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "PI-1.jpg"), []byte("new"), 0o644))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "PI-1.jpg.bak"), []byte("old"), 0o644))
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1", PrevRevision: 0, OldSHA: map[string]string{"crop": poster.SHA256Hex([]byte("old"))}})
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowPosterRev(t, "https://old", 0), nil)
	fs := newRenameFailAllFS(base, "rename blocked")
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "bak rename fail -> clean=false")
}

// promote reconcile: uncommitted, no bak, oldSHA non-empty, canon hash mismatch, remove fails
func TestReconcilePromoteNoBakHashMismatchRemoveFail(t *testing.T) {
	base, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "PI-1-full.jpg"), []byte("new-uncommitted"), 0o644))
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1", PrevRevision: 0, OldSHA: map[string]string{"full": poster.SHA256Hex([]byte("old-full"))}})
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowPosterRev(t, "https://old", 0), nil)
	fs := newRemoveFailAllFS(base, "remove blocked")
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "remove fail -> clean=false")
}

// promote reconcile: uncommitted, no bak, oldSHA non-empty, canon read fails
func TestReconcilePromoteNoBakCanonReadFail(t *testing.T) {
	base, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "PI-1-full.jpg"), []byte("new-uncommitted"), 0o644))
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1", PrevRevision: 0, OldSHA: map[string]string{"full": poster.SHA256Hex([]byte("old-full"))}})
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowPosterRev(t, "https://old", 0), nil)
	fs := newOpenFailSuffixFS(base, "PI-1-full.jpg", "open blocked")
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "canon read fail -> clean=false")
}

// promote reconcile: uncommitted, no bak, oldSHA empty, canon remove fails
func TestReconcilePromoteNoBakOldSHAEmptyRemoveFail(t *testing.T) {
	base, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "PI-1-full.jpg"), []byte("new"), 0o644))
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1", PrevRevision: 0, OldSHA: map[string]string{}})
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowPosterRev(t, "https://old", 0), nil)
	fs := newRemoveFailAllFS(base, "remove blocked")
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "remove fail -> clean=false")
}

// temp_dir_cleaner.go: crop witness ReadFile rerr (line 276-277)
// A crop witness file that can't be read (directory instead of file)
func TestReconcileRekeyCropWitnessReadFail(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-W1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	// Create a directory where the rekey witness file would be to force ReadFile error
	require.NoError(t, base.MkdirAll(filepath.Join(dir, ".rekey-OLD.json"), 0o755))
	repo := mocks.NewMockJobRepositoryInterface(t)
	cl := &TempDirCleaner{fs: base, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "unreadable rekey witness skipped")
}

// temp_dir_cleaner.go: StartStaleTempCleanup with n>0 (reconcile succeeds)
func TestStartStaleTempCleanupReconcileSuccess(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-S"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "NEW-full.jpg"), []byte("new"), 0o644))
	witness, _ := json.Marshal(poster.RekeyWitness{OldID: "OLD", NewID: "NEW", PrevRevision: 0})
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".rekey-OLD.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-S").Return(witnessJobRowRev(t, "OLD", 0), nil)
	cl := &TempDirCleaner{fs: base, tempDir: "/tmp", jobRepo: repo}
	stop := cl.StartStaleTempCleanup()
	time.Sleep(300 * time.Millisecond)
	close(stop)
}

// poster_editor: witness sweep error on failed relocation (failRemoveFS blocks Remove of witness)
func TestRekeyWitnessSweepErrorOnFailedRelocation(t *testing.T) {
	store, base, _ := familyRelocationSetup(t)
	// failCreateForNameFS blocks Create for the .tmp witness file → witness write fails
	// But we need the witness to SUCCEED first, then have Remove fail.
	// Use failRemoveFS which blocks Remove but allows Create
	fs := newRemoveFailAllFS(base, "remove blocked")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	// Use seqRenameFailFS to fail on forward rename (call 2) so relocation fails
	// and rollback succeeds, then witness sweep fails (failRemoveFS)
	// Actually, failRemoveFS doesn't block Rename, so relocation succeeds.
	// The witness is written, relocation succeeds, commit succeeds.
	// On success: witness sweep → failRemoveFS blocks Remove → Warnf
	require.NoError(t, m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"}))
}

// poster_editor: crop witness ReadFile error (ReadDir finds file but ReadFile fails)
func TestRekeyCropWitnessContentReadError(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	base := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "SSNI-R1-full.jpg"), []byte("x"), 0o644))
	// Write a crop witness that exists but Open fails for it
	cropPath := filepath.Join(dir, ".crop-SSNI-R1.crop-x.json")
	require.NoError(t, afero.WriteFile(base, cropPath, []byte("not-json"), 0o644))
	fs := newOpenFailSuffixFS(base, ".crop-SSNI-R1.crop-x.json", "open blocked")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	// codex P2 fail-closed: ReadDir finds the crop witness but ReadFile
	// fails → the rekey must be REJECTED, not admitted — an admitted rekey
	// would orphan the staged bytes of a committed-but-unpromoted crop.
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.Error(t, err, "unreadable crop witness must reject the rekey")
	assert.Contains(t, err.Error(), "crop witness scan")
}

// poster_editor: rekey witness write failure (OpenFile for .tmp blocked)
func TestRekeyWitnessWriteOpenFileFail(t *testing.T) {
	store, base, _ := familyRelocationSetup(t)
	fs := newWriteOpenFailSuffixFS(base, ".rekey-SSNI-R1.json.tmp", "write blocked")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "witness write")
}

// poster_editor: witness sweep error (failRemoveFS blocks Remove of witness on success)
func TestRekeyWitnessSweepRemoveErrorOnSuccess(t *testing.T) {
	store, base, _ := familyRelocationSetup(t)
	fs := newRemoveFailAllFS(base, "remove blocked")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	require.NoError(t, m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"}))
	// Witness written, relocation succeeded, commit succeeded.
	// Witness sweep fails (failRemoveFS blocks Remove) → Warnf
}

// poster_editor: witness sweep error on failed-rollback (failedErr path)
func TestRekeyWitnessSweepRemoveErrorOnFailedRelocation(t *testing.T) {
	store, base, _ := familyRelocationSetup(t)
	// failWriteOpenFS blocks the witness .tmp write → relocation fails before rename
	// Actually we need relocation to SUCCEED (witness written, files renamed)
	// then have the witness Remove fail. Use failRemoveFS which blocks Remove.
	// But failRemoveFS also blocks cleanupStagedPosterPair which calls Remove.
	// In the success path: witness is written (WriteFile via OpenFile works since
	// failRemoveFS doesn't block OpenFile), relocation renames work (Rename not blocked),
	// commit succeeds, witness sweep Remove fails → Warnf.
	fs := newRemoveFailAllFS(base, "remove blocked")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	require.NoError(t, m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"}))
}

func TestRekeyWitnessSweepErrorInFailedRelocationRollback(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	baseFS := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, baseFS.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(baseFS, filepath.Join(dir, "SSNI-R1-full.jpg"), []byte("x"), 0o644))
	seqFS := newSeqRenameFailFS(baseFS, map[int]bool{2: true})
	fs := newRemoveFailSuffixFS(seqFS, ".rekey-SSNI-R1.json", "remove blocked")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.Error(t, err, "forward rename fails")
}

func TestReconcilePromoteWitnessSweepErrorAfterBakSweepSuccess(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1.jpg"), []byte("new"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1-full.jpg.bak"), []byte("old"), 0o644))
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1", PrevRevision: 0})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowPosterRev(t, "https://x", 1), nil)
	failFs := newRemoveFailSuffixFS(fs, ".promote-PI-1.json", "remove blocked")
	cl := &TempDirCleaner{fs: failFs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	_, fbErr := fs.Stat(filepath.Join(dir, "PI-1-full.jpg.bak"))
	assert.Error(t, fbErr, "bak swept")
}

func TestReconcileCropSweepErrorsAfterPromoteSuccess(t *testing.T) {
	base, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "stage-x.jpg"), []byte("new"), 0o644))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "stage-x-full.jpg"), []byte("full"), 0o644))
	witness, _ := json.Marshal(poster.CropWitness{PosterID: "CP-1", ResultID: "res-c1", StageID: "stage-x", CroppedURL: cropWitnessFixtureURL, PrevRevision: 0})
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".crop-stage-x.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(cropWitnessJobRow(t, cropWitnessFixtureURL, 1), nil)
	failFs := newRemoveFailAllFS(base, "remove blocked")
	cl := &TempDirCleaner{fs: failFs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, n, "promote succeeded despite Remove failures")
}

func TestReconcileRekeyWitnessReadFileError(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-W1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".rekey-OLD.json"), []byte("{}"), 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	fs := newOpenFailSuffixFS(base, filepath.Join("/tmp/posters/JOB-W1", ".rekey-OLD.json"), "open blocked")
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "unreadable rekey witness skipped")
}

func TestReconcileRekeyReadDirJobDirError(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/tmp/posters/JOB-FAIL", 0o755))
	require.NoError(t, afero.WriteFile(base, "/tmp/posters/JOB-FAIL/.rekey-OLD.json", []byte("{}"), 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	fs := newOpenFailExactFS(base, "/tmp/posters/JOB-FAIL", errors.New("open blocked"))
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "ReadDir error on job dir")
}

func TestNewJobStoreReconcileFindError(t *testing.T) {
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, mock.Anything).Return(nil, errors.New("db down")).Maybe()
	repo.EXPECT().List(mock.Anything).Return([]models.Job{}, nil)
	fs := afero.NewMemMapFs()
	// Put a FILE where the posters dir should be to force ReadDir error
	afero.WriteFile(fs, "/tmp/posters", []byte("x"), 0o644)
	s := NewJobStore(repo, nil, nil, "/tmp", nil, fs)
	require.NotNil(t, s)
}

func TestJobStore_CleanupStaleTempDirs(t *testing.T) {
	t.Run("returns 0 when fs is nil", func(t *testing.T) {
		jq := &JobStore{fs: nil}
		count, err := jq.CleanupStaleTempDirs(context.Background())
		assert.NoError(t, err)
		assert.Equal(t, 0, count)
	})

	t.Run("returns 0 when posters dir does not exist", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		jq := &JobStore{fs: fs, tempDir: "/tmp"}
		count, err := jq.CleanupStaleTempDirs(context.Background())
		assert.NoError(t, err)
		assert.Equal(t, 0, count)
	})

	t.Run("returns 0 when posters dir is empty", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		fs.MkdirAll("/tmp/posters", 0755)
		jq := &JobStore{fs: fs, tempDir: "/tmp"}
		count, err := jq.CleanupStaleTempDirs(context.Background())
		assert.NoError(t, err)
		assert.Equal(t, 0, count)
	})

	t.Run("removes orphaned directories when job not in database", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		fs.MkdirAll("/tmp/posters/orphaned-job", 0755)
		// Create a file in the orphaned dir to make it non-empty
		afero.WriteFile(fs, "/tmp/posters/orphaned-job/poster.jpg", []byte("data"), 0644)

		mockRepo := mocks.NewMockJobRepositoryInterface(t)
		mockRepo.On("FindByID", mock.Anything, "orphaned-job").Return(nil, nil).Once()

		jq := &JobStore{
			fs:      fs,
			tempDir: "/tmp",
			jobRepo: mockRepo,
		}
		count, err := jq.CleanupStaleTempDirs(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 1, count)

		exists, _ := afero.Exists(fs, "/tmp/posters/orphaned-job")
		assert.False(t, exists, "orphaned directory should be removed")
		mockRepo.AssertExpectations(t)
	})

	t.Run("removes terminal directories older than 24h", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		fs.MkdirAll("/tmp/posters/old-job", 0755)
		afero.WriteFile(fs, "/tmp/posters/old-job/poster.jpg", []byte("data"), 0644)

		oldTime := time.Now().Add(-48 * time.Hour)
		mockRepo := mocks.NewMockJobRepositoryInterface(t)
		mockRepo.On("FindByID", mock.Anything, "old-job").Return(&models.Job{
			ID:          "old-job",
			Status:      models.JobStatusOrganized,
			OrganizedAt: &oldTime,
		}, nil).Once()

		jq := &JobStore{
			fs:      fs,
			tempDir: "/tmp",
			jobRepo: mockRepo,
		}
		count, err := jq.CleanupStaleTempDirs(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 1, count)
		mockRepo.AssertExpectations(t)
	})

	t.Run("keeps recent terminal directories", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		fs.MkdirAll("/tmp/posters/recent-job", 0755)
		afero.WriteFile(fs, "/tmp/posters/recent-job/poster.jpg", []byte("data"), 0644)

		recentTime := time.Now().Add(-1 * time.Hour)
		mockRepo := mocks.NewMockJobRepositoryInterface(t)
		mockRepo.On("FindByID", mock.Anything, "recent-job").Return(&models.Job{
			ID:          "recent-job",
			Status:      models.JobStatusOrganized,
			OrganizedAt: &recentTime,
		}, nil).Once()

		jq := &JobStore{
			fs:      fs,
			tempDir: "/tmp",
			jobRepo: mockRepo,
		}
		count, err := jq.CleanupStaleTempDirs(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 0, count)
		mockRepo.AssertExpectations(t)
	})

	t.Run("keeps non-terminal directories", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		fs.MkdirAll("/tmp/posters/running-job", 0755)

		mockRepo := mocks.NewMockJobRepositoryInterface(t)
		mockRepo.On("FindByID", mock.Anything, "running-job").Return(&models.Job{
			ID:     "running-job",
			Status: models.JobStatusRunning,
		}, nil).Once()

		jq := &JobStore{
			fs:      fs,
			tempDir: "/tmp",
			jobRepo: mockRepo,
		}
		count, err := jq.CleanupStaleTempDirs(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 0, count)
		mockRepo.AssertExpectations(t)
	})

	t.Run("skips non-directory entries", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		fs.MkdirAll("/tmp/posters", 0755)
		afero.WriteFile(fs, "/tmp/posters/somefile.txt", []byte("data"), 0644)

		jq := &JobStore{fs: fs, tempDir: "/tmp"}
		count, err := jq.CleanupStaleTempDirs(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 0, count)
	})

	t.Run("no job repo: removes old directories as heuristic", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		fs.MkdirAll("/tmp/posters/old-dir", 0755)
		afero.WriteFile(fs, "/tmp/posters/old-dir/poster.jpg", []byte("data"), 0644)
		fs.Chtimes("/tmp/posters/old-dir", time.Now().Add(-48*time.Hour), time.Now().Add(-48*time.Hour))

		jq := &JobStore{
			fs:      fs,
			tempDir: "/tmp",
		}
		count, err := jq.CleanupStaleTempDirs(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 1, count)
	})
}

func TestJobStore_setDepsFromConfig(t *testing.T) {
	t.Run("nil config does nothing", func(t *testing.T) {
		job := &BatchJob{deps: BatchJobDeps{}}
		job.controller = newJobController(job)
		job.controller.setDepsFromConfig(nil)
		assert.Nil(t, job.deps.WF)
	})

	t.Run("sets all deps from config", func(t *testing.T) {
		job := &BatchJob{deps: BatchJobDeps{}}
		job.controller = newJobController(job)
		wf := &stubWorkflow{}
		matcher := &stubMatcher{result: "ABC-001"}
		mockEmitter := mocks.NewMockEventEmitter(t)
		persistFn := func() error { return nil }

		cfg := &JobConfig{
			BatchJobDeps: BatchJobDeps{
				WF:        wf,
				Matcher:   matcher,
				BatchCfg:  BatchJobConfig{MaxWorkers: 3},
				Emitter:   mockEmitter,
				PersistFn: persistFn,
			},
		}
		job.controller.setDepsFromConfig(cfg)
		assert.Equal(t, wf, job.deps.WF)
		assert.Equal(t, matcher, job.deps.Matcher)
		assert.Equal(t, 3, job.deps.BatchCfg.MaxWorkers)
		assert.Equal(t, mockEmitter, job.deps.Emitter)
		assert.NotNil(t, job.deps.PersistFn)
	})

	t.Run("replaces BatchCfg when new config has fields", func(t *testing.T) {
		job := &BatchJob{deps: BatchJobDeps{
			BatchCfg: BatchJobConfig{MaxWorkers: 5},
		}}
		job.controller = newJobController(job)
		cfg := &JobConfig{
			BatchJobDeps: BatchJobDeps{
				BatchCfg: BatchJobConfig{WorkerTimeout: 10 * time.Second},
			},
		}
		// setDepsFromConfig replaces entire BatchCfg when any new field is non-zero
		job.controller.setDepsFromConfig(cfg)
		assert.Equal(t, 10*time.Second, job.deps.BatchCfg.WorkerTimeout, "new WorkerTimeout should be set")
	})
}

func TestJobStore_loadFromDatabase(t *testing.T) {
	t.Run("loads jobs on NewJobStore", func(t *testing.T) {
		mockRepo := mocks.NewMockJobRepositoryInterface(t)
		now := time.Now()
		jobs := []models.Job{
			{
				ID:         "loaded-job-1",
				Status:     models.JobStatusCompleted,
				TotalFiles: 2,
				Completed:  2,
				Progress:   100,
				StartedAt:  now,
			},
		}
		mockRepo.On("List", mock.Anything).Return(jobs, nil).Once()

		jq := NewJobStore(mockRepo, nil, nil, "", nil, nil)

		status, ok := jq.GetJob("loaded-job-1")
		require.True(t, ok)
		assert.Equal(t, models.JobStatusCompleted, status.Status)
		assert.Equal(t, 2, status.TotalFiles)
		mockRepo.AssertExpectations(t)
	})

	t.Run("handles List error gracefully", func(t *testing.T) {
		mockRepo := mocks.NewMockJobRepositoryInterface(t)
		mockRepo.On("List", mock.Anything).Return(nil, fmt.Errorf("db error")).Once()

		jq := NewJobStore(mockRepo, nil, nil, "", nil, nil)
		// Should not panic — jobs map should be empty
		jobs := jq.ListJobs()
		assert.Empty(t, jobs)
		mockRepo.AssertExpectations(t)
	})
}

func TestJobStore_DeleteJob_ErrorPaths(t *testing.T) {
	t.Run("returns error for already deleted job", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.lifecycle.deleted = true

		err := jq.DeleteJob(job.ID.String())
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "job was deleted")
	})

	t.Run("returns error for running job", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.lifecycle.Status = models.JobStatusRunning

		err := jq.DeleteJob(job.ID.String())
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "cannot delete running job")
	})

	t.Run("deletes pending job by cancelling it first", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		err := jq.DeleteJob(job.ID.String())
		require.NoError(t, err)

		_, ok := jq.GetJob(job.ID.String())
		assert.False(t, ok, "job should be removed from store")
	})

	t.Run("removes temp poster directory", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		tempDir := t.TempDir()
		posterDir := filepath.Join(tempDir, "posters")
		os.MkdirAll(filepath.Join(posterDir, "test-id"), 0755)

		jq := NewJobStore(nil, nil, nil, tempDir, nil, fs)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		jobID := job.ID

		// Create the poster directory for this job
		fs.MkdirAll(filepath.Join(posterDir, jobID.String()), 0755)

		err := jq.DeleteJob(jobID.String())
		require.NoError(t, err)

		exists, _ := afero.Exists(fs, filepath.Join(posterDir, jobID.String()))
		assert.False(t, exists, "poster directory should be removed")
	})

	t.Run("handles database deletion failure", func(t *testing.T) {
		mockRepo := mocks.NewMockJobRepositoryInterface(t)
		mockRepo.On("List", mock.Anything).Return([]models.Job{}, nil).Once()
		mockRepo.On("Upsert", mock.Anything, mock.AnythingOfType("*models.Job")).Return(nil).Once() // CreateJob calls Upsert
		mockRepo.On("Delete", mock.Anything, mock.AnythingOfType("string")).Return(fmt.Errorf("db error")).Once()

		jq := NewJobStore(mockRepo, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})

		err := jq.DeleteJob(job.ID.String())
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "database deletion failed")
		mockRepo.AssertExpectations(t)
	})
}

func TestBatchJob_IsDeleted(t *testing.T) {
	t.Run("returns false for active job", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		assert.False(t, job.lifecycle.IsDeleted())
	})

	t.Run("returns true after SetDeleted", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		job.lifecycle.SetDeleted(true)
		assert.True(t, job.lifecycle.IsDeleted())
	})
}

func TestBatchJob_SetDeleted(t *testing.T) {
	job := newBatchJob([]string{"file1.mp4"})
	assert.False(t, job.lifecycle.deleted)
	job.lifecycle.SetDeleted(true)
	assert.True(t, job.lifecycle.deleted)
	job.lifecycle.SetDeleted(false)
	assert.False(t, job.lifecycle.deleted)
}

func TestBatchJob_TemplateEngine(t *testing.T) {
	t.Run("returns injected engine when set", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		eng := job.TemplateEngine()
		assert.NotNil(t, eng)
	})

	t.Run("creates default engine when nil", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		job.templateEngine = nil
		eng := job.TemplateEngine()
		assert.NotNil(t, eng)
	})
}

func TestBatchJob_Subscribe(t *testing.T) {
	t.Run("receives events from broadcaster", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		sub := job.Subscribe()
		defer sub.Close()

		job.SendJobEvent(JobEvent{JobID: job.ID, Message: "test event"})

		select {
		case evt := <-sub.Events():
			assert.Equal(t, job.ID, evt.JobID)
			assert.Equal(t, "test event", evt.Message)
		case <-time.After(time.Second):
			t.Fatal("should have received event")
		}
	})

	t.Run("returns closed channel when broadcaster is nil", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		job.batchJobEventSource.eventBroadcaster = nil
		sub := job.Subscribe()
		_, ok := <-sub.Events()
		assert.False(t, ok, "channel should be closed when broadcaster is nil")
	})
}

func TestBatchJob_SendJobEvent(t *testing.T) {
	t.Run("sends event to broadcaster", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		sub := job.Subscribe()
		defer sub.Close()

		job.SendJobEvent(JobEvent{JobID: job.ID, Step: StepScrape})

		select {
		case evt := <-sub.Events():
			assert.Equal(t, StepScrape, evt.Step)
		case <-time.After(time.Second):
			t.Fatal("should have received event")
		}
	})

	t.Run("no-op when broadcaster is nil", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		job.batchJobEventSource.eventBroadcaster = nil
		assert.NotPanics(t, func() {
			job.SendJobEvent(JobEvent{JobID: job.ID})
		})
	})
}

func TestBatchJob_CloseEventBroadcaster(t *testing.T) {
	t.Run("closes broadcaster and subscribers", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		sub := job.Subscribe()

		job.CloseEventBroadcaster()

		_, ok := <-sub.Events()
		assert.False(t, ok, "subscriber channel should be closed after broadcaster close")
	})

	t.Run("no-op when broadcaster is nil", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		job.batchJobEventSource.eventBroadcaster = nil
		assert.NotPanics(t, func() {
			job.CloseEventBroadcaster()
		})
	})
}

func TestBatchJob_Wait(t *testing.T) {
	t.Run("returns nil for completed job", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		go func() {
			time.Sleep(10 * time.Millisecond)
			job.lifecycle.MarkCompleted()
		}()
		err := job.Controller().Wait()
		assert.NoError(t, err)
	})

	t.Run("returns error for failed job", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		go func() {
			time.Sleep(10 * time.Millisecond)
			job.lifecycle.MarkFailed()
		}()
		err := job.Controller().Wait()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed")
	})

	t.Run("returns error for cancelled job", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		go func() {
			time.Sleep(10 * time.Millisecond)
			job.lifecycle.MarkCancelled()
		}()
		err := job.Controller().Wait()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "cancelled")
	})
}

func TestBatchJob_MarkGuardedTransitions(t *testing.T) {
	t.Run("MarkCompleted is no-op when already Organized", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		job.controller.SetJobStatus(models.JobStatusOrganized)
		job.lifecycle.MarkCompleted()
		assert.Equal(t, models.JobStatusOrganized, job.lifecycle.GetJobStatus())
	})

	t.Run("MarkCompleted is no-op when already Reverted", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		job.controller.SetJobStatus(models.JobStatusReverted)
		job.lifecycle.MarkCompleted()
		assert.Equal(t, models.JobStatusReverted, job.lifecycle.GetJobStatus())
	})

	t.Run("MarkFailed is no-op when already Completed", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		job.controller.SetJobStatus(models.JobStatusCompleted)
		job.lifecycle.MarkFailed()
		assert.Equal(t, models.JobStatusCompleted, job.lifecycle.GetJobStatus())
	})

	t.Run("MarkCancelled is no-op when already Organized", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		job.controller.SetJobStatus(models.JobStatusOrganized)
		job.lifecycle.MarkCancelled()
		assert.Equal(t, models.JobStatusOrganized, job.lifecycle.GetJobStatus())
	})

	t.Run("MarkOrganized is no-op when already Organized", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		job.controller.SetJobStatus(models.JobStatusOrganized)
		job.lifecycle.MarkOrganized()
		assert.Equal(t, models.JobStatusOrganized, job.lifecycle.GetJobStatus())
	})

	t.Run("MarkOrganized is no-op when already Reverted", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		job.controller.SetJobStatus(models.JobStatusReverted)
		job.lifecycle.MarkOrganized()
		assert.Equal(t, models.JobStatusReverted, job.lifecycle.GetJobStatus())
	})

	t.Run("MarkReverted is no-op when already Reverted", func(t *testing.T) {
		job := newBatchJob([]string{"file1.mp4"})
		job.controller.SetJobStatus(models.JobStatusReverted)
		job.lifecycle.MarkReverted()
		assert.Equal(t, models.JobStatusReverted, job.lifecycle.GetJobStatus())
	})
}

// ---------------------------------------------------------------------------
// result_tracker.go: GetProvenance, UpdateMovie, GetResults, setFileMatchInfo,
// cloneResults, updateProgressFromCounters, recalculateProgress, MarkExcluded,

// TestResultTracker_setFileMatchInfo, TestResultTracker_recalculateProgress,
// TestResultTracker_recalculateProgress_SkipsExcluded, and TestResultTracker_cloneResults
// moved to the resultstore package (they construct resultTrackerState directly
// and assert on internal state fields).

func TestJobEventBroadcaster_SendWithFullBuffer(t *testing.T) {
	t.Run("drops oldest event when buffer is full", func(t *testing.T) {
		b := newJobEventBroadcaster()
		defer b.Close()

		// Create subscriber with small buffer
		ch := make(chan JobEvent, 2)
		b.mu.Lock()
		b.subscribers = append(b.subscribers, ch)
		b.mu.Unlock()

		// Fill buffer beyond capacity
		for i := 0; i < 5; i++ {
			b.Send(JobEvent{JobID: models.MustJobID(fmt.Sprintf("j%d", i))})
		}

		// Should be able to read at least some events
		eventCount := 0
		for {
			select {
			case <-ch:
				eventCount++
			default:
				goto done
			}
		}
	done:
		assert.Greater(t, eventCount, 0, "should receive some events even when buffer overflows")
	})
}

func TestJobStore_PersistJobByID_NotFound(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	// Should not panic for nonexistent job
	jq.PersistJobByID("nonexistent-id")
}

func TestResultTracker_ConcurrentMarkExcluded(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	files := make([]string, 100)
	for i := 0; i < 100; i++ {
		files[i] = fmt.Sprintf("file%d.mp4", i)
	}
	job := jq.CreateJobBatch(files)

	for _, f := range files {
		job.results.UpdateFileResult(f, &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: f},
			Status:        models.JobStatusCompleted,
		})
	}

	// Concurrently exclude files
	var wg sync.WaitGroup
	for _, f := range files {
		wg.Add(1)
		go func(fp string) {
			defer wg.Done()
			job.results.MarkExcluded(fp)
		}(f)
	}
	wg.Wait()

	// All files should be excluded
	for _, f := range files {
		assert.True(t, job.snap().Excluded[f], "file %s should be excluded", f)
	}
}

func TestUpdateMovie_BackupCoverOriginal(t *testing.T) {
	t.Run("snapshots existing cover when cover changes", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ABC-001"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "ABC-001", Poster: models.PosterState{CoverURL: "original-cover.jpg"}},
		})

		ej, ok := jq.GetBatchJob(job.ID.String())
		require.True(t, ok)

		updated := &models.Movie{ID: "ABC-001", Poster: models.PosterState{CoverURL: "new-cover.jpg"}}
		err := ej.UpdateMovie(context.Background(), "file1.mp4", updated)
		require.NoError(t, err)

		result, _ := job.results.GetMovieResult("file1.mp4")
		assert.Equal(t, "new-cover.jpg", result.Movie.Poster.CoverURL)
		assert.Equal(t, "original-cover.jpg", result.Movie.Poster.OriginalCoverURL,
			"changing the cover should snapshot the prior cover as the original")
	})

	t.Run("does not snapshot when cover unchanged", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ABC-001"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "ABC-001", Poster: models.PosterState{CoverURL: "cover.jpg"}},
		})

		ej, ok := jq.GetBatchJob(job.ID.String())
		require.True(t, ok)

		// Edit an unrelated field (Title); cover stays the same.
		updated := &models.Movie{ID: "ABC-001", Title: "Renamed", Poster: models.PosterState{CoverURL: "cover.jpg"}}
		err := ej.UpdateMovie(context.Background(), "file1.mp4", updated)
		require.NoError(t, err)

		result, _ := job.results.GetMovieResult("file1.mp4")
		assert.Equal(t, "", result.Movie.Poster.OriginalCoverURL,
			"editing a non-cover field must not capture an original cover snapshot")
	})

	t.Run("carries forward existing original across subsequent edits", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ABC-001"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "ABC-001", Poster: models.PosterState{CoverURL: "original-cover.jpg"}},
		})

		ej, ok := jq.GetBatchJob(job.ID.String())
		require.True(t, ok)

		// First change: snapshot the original.
		require.NoError(t, ej.UpdateMovie(context.Background(), "file1.mp4",
			&models.Movie{ID: "ABC-001", Poster: models.PosterState{CoverURL: "cover-1.jpg"}}))

		// Second change: the incoming movie carries no OriginalCoverURL (as if
		// reloaded from a client that round-trips only the edited fields), but
		// the in-memory state still holds the captured original.
		require.NoError(t, ej.UpdateMovie(context.Background(), "file1.mp4",
			&models.Movie{ID: "ABC-001", Poster: models.PosterState{CoverURL: "cover-2.jpg"}}))

		result, _ := job.results.GetMovieResult("file1.mp4")
		assert.Equal(t, "cover-2.jpg", result.Movie.Poster.CoverURL)
		assert.Equal(t, "original-cover.jpg", result.Movie.Poster.OriginalCoverURL,
			"the original snapshot from the first change must survive subsequent edits")
	})

	t.Run("preserves already-captured original from existing state", func(t *testing.T) {
		jq := NewJobStore(nil, nil, nil, "", nil, nil)
		job := jq.CreateJobBatch([]string{"file1.mp4"})
		// Simulate a restart: the persisted movie already carries an original.
		job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "ABC-001"},
			Status:        models.JobStatusCompleted,
			Movie: &models.Movie{ID: "ABC-001", Poster: models.PosterState{
				CoverURL:         "current-cover.jpg",
				OriginalCoverURL: "scraped-cover.jpg",
			}},
		})

		ej, ok := jq.GetBatchJob(job.ID.String())
		require.True(t, ok)

		// A client edit that drops OriginalCoverURL from the payload must not
		// erase the persisted original.
		require.NoError(t, ej.UpdateMovie(context.Background(), "file1.mp4",
			&models.Movie{ID: "ABC-001", Poster: models.PosterState{CoverURL: "new-cover.jpg"}}))

		result, _ := job.results.GetMovieResult("file1.mp4")
		assert.Equal(t, "new-cover.jpg", result.Movie.Poster.CoverURL)
		assert.Equal(t, "scraped-cover.jpg", result.Movie.Poster.OriginalCoverURL,
			"an original captured before a restart must be carried forward, not overwritten")
	})
}

func TestJobStore_CreateJob_MarkPersistedMovie(t *testing.T) {
	store := NewInMemoryJobStore()
	created := store.CreateJob([]string{"/path/IPX-001.mp4"})
	store.mu.RLock()
	job, ok := store.jobs[models.JobID(created.GetID())]
	store.mu.RUnlock()
	require.True(t, ok)

	job.Results().UpdateFileResult("/path/IPX-001.mp4", &resultstore.MovieResult{
		ResultID: "res-1",
		Status:   models.JobStatusCompleted,
	})
	marker, ok := created.(interface{ MarkPersistedMovie(string, string, uint64) })
	require.True(t, ok)
	marker.MarkPersistedMovie("/path/IPX-001.mp4", "res-1", 1)

	got, err := created.GetMovieResult("/path/IPX-001.mp4")
	require.NoError(t, err)
	assert.True(t, got.PersistedMovie)
}

func TestBatchJob_Lifecycle(t *testing.T) {
	job := newBatchJob([]string{"file1.mp4"})
	lc := job.Lifecycle()
	require.NotNil(t, lc)
	assert.Same(t, job.lifecycle, lc)
}

func TestBatchJobFactory_CreateJob_WFOverride(t *testing.T) {
	defaultWF := &funcWorkflow{}
	overrideWF := &funcWorkflow{}
	m := &miss3StubMatcher{}
	pg := funcPosterGen{}
	batchCfg := BatchJobConfig{MaxWorkers: 4}

	store := NewInMemoryJobStore()
	factory := NewBatchJobFactory(store, defaultWF, m, pg, batchCfg, nil)

	job := factory.CreateJob([]string{"file1.mp4"}, BatchJobOptions{
		WF: overrideWF,
	})
	require.NotNil(t, job)
}

func TestStandaloneJob_UpdatePosterCrop(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
		Status: models.JobStatusCompleted,
		Movie: &models.Movie{
			ID: "UPC-001",
			Poster: models.PosterState{
				PosterURL:        "https://example.com/poster.jpg",
				ShouldCropPoster: true,
			},
		},
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "UPC-001"},
	})

	ej, ok := jq.GetBatchJob(job.ID.String())
	require.True(t, ok)
	err := ej.UpdatePosterCrop("UPC-001", "https://example.com/cropped.jpg", nil, false)
	require.NoError(t, err)

	result, _ := job.results.GetMovieResult("file1.mp4")
	assert.Equal(t, "https://example.com/cropped.jpg", result.Movie.Poster.CroppedPosterURL)
}

func TestStandaloneJob_UpdatePosterFromURL(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
		Status: models.JobStatusCompleted,
		Movie: &models.Movie{
			ID: "UPU-001",
			Poster: models.PosterState{
				PosterURL:        "https://example.com/old.jpg",
				ShouldCropPoster: true,
			},
		},
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "UPU-001"},
	})

	ej, ok := jq.GetBatchJob(job.ID.String())
	require.True(t, ok)
	err := ej.UpdatePosterFromURL(context.TODO(), "UPU-001", "https://example.com/new.jpg", "https://example.com/new-cropped.jpg")
	require.NoError(t, err)

	result, _ := job.results.GetMovieResult("file1.mp4")
	assert.Equal(t, "https://example.com/new.jpg", result.Movie.Poster.PosterURL)
}

func TestBatchJobInterface_SetOperationModeOverride(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})

	bj, ok := jq.GetBatchJob(job.ID.String())
	require.True(t, ok)

	err := bj.SetOperationModeOverride("organize")
	require.NoError(t, err)
	assert.Equal(t, "organize", string(job.GetOperationModeOverride()))
}

func TestBatchJobInterface_SetPersistError(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	job := jq.CreateJobBatch([]string{"file1.mp4"})

	bj, ok := jq.GetBatchJob(job.ID.String())
	require.True(t, ok)

	bj.SetPersistError("test error")
	assert.Equal(t, "test error", job.GetPersistError())
}

func TestJobLifecycle_Done_ChannelClosedOnCompleted(t *testing.T) {
	lc := &JobLifecycle{
		Status: models.JobStatusPending,
		done:   make(chan struct{}),
	}

	select {
	case <-lc.Done():
		t.Fatal("Done channel should not be closed before completion")
	default:
	}

	lc.MarkCompleted()

	select {
	case <-lc.Done():
		// Expected
	default:
		t.Fatal("Done channel should be closed after MarkCompleted")
	}
}

func TestJobLifecycle_Done_ChannelClosedOnFailed(t *testing.T) {
	lc := &JobLifecycle{
		Status: models.JobStatusPending,
		done:   make(chan struct{}),
	}

	lc.MarkFailed()
	select {
	case <-lc.Done():
		// Expected
	default:
		t.Fatal("Done channel should be closed after MarkFailed")
	}
}

func TestJobLifecycle_Done_ChannelClosedOnCancelled(t *testing.T) {
	lc := &JobLifecycle{
		Status: models.JobStatusPending,
		done:   make(chan struct{}),
	}

	lc.MarkCancelled()
	select {
	case <-lc.Done():
		// Expected
	default:
		t.Fatal("Done channel should be closed after MarkCancelled")
	}
}

func TestJobLifecycle_StatusSnapshot(t *testing.T) {
	lc := &JobLifecycle{
		Status: models.JobStatusCompleted,
		done:   make(chan struct{}),
	}
	lc.CompletedAt = nowTimePtr()

	snap := lc.StatusSnapshot()
	assert.Equal(t, models.JobStatusCompleted, snap.Status)
	assert.NotNil(t, snap.CompletedAt)
	assert.False(t, snap.IsDeleted)
}

func TestJobLifecycle_StatusSnapshot_WithDeleted(t *testing.T) {
	lc := &JobLifecycle{
		Status:  models.JobStatusPending,
		done:    make(chan struct{}),
		deleted: true,
	}

	snap := lc.StatusSnapshot()
	assert.True(t, snap.IsDeleted)
}

func TestJobLifecycle_StatusSnapshot_ClonesTimestamps(t *testing.T) {
	lc := &JobLifecycle{
		Status:      models.JobStatusOrganized,
		done:        make(chan struct{}),
		OrganizedAt: nowTimePtr(),
	}

	snap := lc.StatusSnapshot()
	require.NotNil(t, snap.OrganizedAt)

	originalTime := *lc.OrganizedAt
	newTime := originalTime.Add(time.Hour)
	snap.OrganizedAt = &newTime

	assert.Equal(t, originalTime, *lc.OrganizedAt, "snapshot should not share pointer with lifecycle")
}

func TestNoopJobPersistence_LoadJobs(t *testing.T) {
	p := NewNoopJobPersistence()
	jobs, err := p.LoadJobs(context.Background())
	assert.NoError(t, err)
	assert.Nil(t, jobs)
}

func TestNoopJobPersistence_UpsertJob(t *testing.T) {
	p := NewNoopJobPersistence()
	err := p.UpsertJob(&models.Job{ID: "test"})
	assert.NoError(t, err)
}

func TestDBJobPersistence_UpsertJob_NilRepo(t *testing.T) {
	p := &dbJobPersistence{jobRepo: nil}
	err := p.UpsertJob(&models.Job{ID: "test"})
	assert.NoError(t, err)
}

func TestTempDirCleaner_CleanJobTempDir_InvalidJobID(t *testing.T) {
	cleaner := NewTempDirCleaner(nil, "/tmp", nil)
	cleaner.CleanJobTempDir("../../../etc/passwd")
}

func TestNewBatchJob_WithPartialConfig(t *testing.T) {
	update := true
	job := newBatchJob([]string{"file1.mp4"}, &JobConfig{
		Destination:           "/output",
		OperationModeOverride: "organize",
		Update:                &update,
	})
	assert.Equal(t, "/output", job.cfg.destination)
	assert.Equal(t, "organize", string(job.cfg.operationMode))
	assert.True(t, job.cfg.update)
}

type miss3StubMatcher struct{}

func (s *miss3StubMatcher) MatchString(_ string) string                           { return "" }
func (s *miss3StubMatcher) Match(_ []models.FileMatchInfo) []matcher.MatchResult  { return nil }
func (s *miss3StubMatcher) MatchFile(_ models.FileMatchInfo) *matcher.MatchResult { return nil }

func TestJobStore_DeleteJob_NotFoundUncovered(t *testing.T) {
	jq := NewJobStore(nil, nil, nil, "", nil, nil)
	err := jq.DeleteJob("nonexistent")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestBatchJob_MarkOrganized_FromCompletedUncovered(t *testing.T) {
	job := newBatchJob([]string{"file1.mp4"})
	job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	job.lifecycle.MarkCompleted()
	job.lifecycle.MarkOrganized()
	assert.Equal(t, models.JobStatusOrganized, job.lifecycle.GetJobStatus())
	require.NotNil(t, job.lifecycle.OrganizedAt)
}

func TestBatchJob_Cancel_AlreadyCompletedUncovered(t *testing.T) {
	job := newBatchJob([]string{"file1.mp4"})
	job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	job.lifecycle.MarkCompleted()
	job.lifecycle.Cancel()
	assert.Equal(t, models.JobStatusCompleted, job.lifecycle.GetJobStatus(), "cancel should not change completed status")
}

func TestBatchJob_IsGone_DeletedUncovered(t *testing.T) {
	job := newBatchJob([]string{"file1.mp4"})
	job.lifecycle.deleted = true
	assert.True(t, job.results.IsGone())
}

func TestBatchJob_IsGone_RunningUncovered(t *testing.T) {
	job := newBatchJob([]string{"file1.mp4"})
	job.lifecycle.Status = models.JobStatusRunning
	assert.True(t, job.results.IsGone())
}

func TestBatchJob_IsGone_PendingUncovered(t *testing.T) {
	job := newBatchJob([]string{"file1.mp4"})
	assert.False(t, job.results.IsGone())
}

// TestResultTracker_CloneProvenanceLockedUncovered and
// TestResultTracker_CloneFileMatchInfoUncovered moved to the resultstore
// package (they construct resultTrackerState directly and assert on internal
// state fields).

func TestJobEventBroadcaster_SubscribeAfterCloseUncovered(t *testing.T) {
	b := newJobEventBroadcaster()
	b.Close()
	sub := b.Subscribe()
	_, ok := <-sub.Events()
	assert.False(t, ok, "subscriber should have closed channel after broadcaster close")
}

// --- result_parse.go uncovered ---
// (ParseJobResultsJSON tests moved to internal/worker/jobpersist)

func TestJobLifecycle_SetCancelFuncUncovered(t *testing.T) {
	lc := &JobLifecycle{Status: models.JobStatusPending, done: make(chan struct{})}
	called := false
	lc.CancelFunc = func() { called = true }
	lc.cancelAndMarkCancelled()
	assert.True(t, called)
}

func TestJobLifecycle_CancelAndMarkCancelled_AlreadyCompletedUncovered(t *testing.T) {
	lc := &JobLifecycle{Status: models.JobStatusCompleted, done: make(chan struct{})}
	called := false
	lc.CancelFunc = func() { called = true }
	lc.cancelAndMarkCancelled()
	assert.True(t, called, "cancelFunc should still be called for terminal states")
	assert.Equal(t, models.JobStatusCompleted, lc.Status, "status should not change from completed to cancelled")
}

func TestJobLifecycle_MarkDeletedUncovered(t *testing.T) {
	lc := &JobLifecycle{Status: models.JobStatusPending, done: make(chan struct{})}
	lc.markDeleted()
	assert.True(t, lc.deleted)
}

func TestJobLifecycle_CloseDoneLocked_DoubleCloseSafeUncovered(t *testing.T) {
	lc := &JobLifecycle{Status: models.JobStatusPending, done: make(chan struct{})}
	lc.closeDoneIfOpen()
	assert.NotPanics(t, func() { lc.closeDoneIfOpen() })
}
