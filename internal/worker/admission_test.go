package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	wfmocks "github.com/javinizer/javinizer-go/internal/mocks/workflow"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

// --- BeginPhase context-aware queued wait (codex r36 P2) ---

func TestBeginPhasePreCancelledCtxReturnsImmediately(t *testing.T) {
	b := newAdmissionBarrier()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := b.BeginPhase(ctx)
	assert.ErrorIs(t, err, context.Canceled)
	// pendingPhase must be drained — a fresh phase start is unblocked.
	p, err2 := b.BeginPhase(context.Background())
	require.NoError(t, err2)
	p.Fail()
}

func TestBeginPhaseCancelMidWaitDrainsPendingPhase(t *testing.T) {
	b := newAdmissionBarrier()
	rel, err := b.AdmitShared()
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := b.BeginPhase(ctx)
		done <- err
	}()
	// Wait until the queued phase is actually parked behind the shared lease
	// (pendingPhase blocks a second shared admission while registered).
	assert.Eventually(t, func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.pendingPhase == 1
	}, 2*time.Second, 5*time.Millisecond)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	b.mu.Lock()
	pending := b.pendingPhase
	b.mu.Unlock()
	assert.Zero(t, pending, "cancelled queued phase must deregister pendingPhase")
	// Shared admissions flow again even while the first lease is still held.
	rel2, err2 := b.AdmitShared()
	require.NoError(t, err2)
	rel2()
	rel()
}

func TestEditPhaseBusyErrorShapes(t *testing.T) {
	withPhase := &EditPhaseBusyError{JobID: "J1", Status: models.JobStatusRunning, Phase: "scrape"}
	assert.Contains(t, withPhase.Error(), "scrape phase in progress")
	bare := &EditPhaseBusyError{JobID: "J1", Status: models.JobStatusPending}
	assert.Contains(t, bare.Error(), "J1")
	assert.NotContains(t, bare.Error(), "phase in progress")
	require.ErrorIs(t, withPhase, ErrEditNotAdmitted)
	require.NotErrorIs(t, withPhase, ErrJobGone)
}

func TestAdmissionSharedRejectsGoneBarrier(t *testing.T) {
	b := newAdmissionBarrier()
	rel, err := b.AdmitExclusive()
	require.NoError(t, err)
	b.MarkGone()
	rel()
	_, err = b.AdmitShared()
	require.ErrorIs(t, err, ErrJobGone)
}

func TestAdmissionSharedWaitsBehindExclusiveAndSeesGone(t *testing.T) {
	b := newAdmissionBarrier()
	rel, ok := b.TryAdmitExclusive()
	require.True(t, ok)
	admitted := make(chan error, 1)
	go func() {
		_, err := b.AdmitShared()
		admitted <- err
	}()
	time.Sleep(40 * time.Millisecond)
	select {
	case <-admitted:
		t.Fatal("shared admission must wait behind the exclusive lease")
	default:
	}
	b.MarkGone()
	rel()
	require.ErrorIs(t, <-admitted, ErrJobGone, "waiters queued before the delete observe gone, not a lease")
}

func TestAdmissionExclusiveDrainsSharedLeases(t *testing.T) {
	b := newAdmissionBarrier()
	rs1, err := b.AdmitShared()
	require.NoError(t, err)
	rs2, err := b.AdmitShared()
	require.NoError(t, err)
	got := make(chan func(), 1)
	go func() {
		rel, _ := b.AdmitExclusive()
		got <- rel
	}()
	time.Sleep(40 * time.Millisecond)
	select {
	case <-got:
		t.Fatal("exclusive must block while shared leases are held")
	default:
	}
	rs1()
	select {
	case <-got:
		t.Fatal("exclusive must block while one shared lease remains")
	default:
	}
	rs2()
	(<-got)()
}

func TestAdmissionPollExclusiveWaitContract(t *testing.T) {
	b := newAdmissionBarrier()
	_, ok := b.PollExclusiveWait()
	assert.False(t, ok, "Poll without Enter is a contract bug")
	b.EnterExclusiveWait()
	sharedDone := make(chan error, 1)
	go func() {
		_, err := b.AdmitShared()
		sharedDone <- err
	}()
	time.Sleep(30 * time.Millisecond)
	select {
	case <-sharedDone:
		t.Fatal("shared admission parks behind a pending exclusive waiter")
	default:
	}
	rel, ok := b.PollExclusiveWait()
	require.True(t, ok, "the entered waiter claims the lease once no shared holds exist")
	rel()
	require.NoError(t, <-sharedDone)
}

func TestAdmissionCancelExclusiveWaitUnderflowIsSafe(t *testing.T) {
	b := newAdmissionBarrier()
	b.CancelExclusiveWait()
}

func TestPhaseEntryWaitsThenDowngrades(t *testing.T) {
	b := newAdmissionBarrier()
	rel, err := b.AdmitShared()
	require.NoError(t, err)
	started := make(chan *phaseEntry, 1)
	go func() {
		p, _ := b.BeginPhase(context.Background())
		started <- p
	}()
	time.Sleep(40 * time.Millisecond)
	select {
	case <-started:
		t.Fatal("phase start parks behind a held shared lease")
	default:
	}
	rel()
	p := <-started
	phaseRel := p.Downgrade()
	r2, err := b.AdmitShared()
	require.NoError(t, err, "after the phase downgrade, edits share the lease")
	r2()
	phaseRel()
}

func TestBeginPhaseGoneWhileQueued(t *testing.T) {
	b := newAdmissionBarrier()
	rel, err := b.AdmitShared()
	require.NoError(t, err)
	started := make(chan error, 1)
	go func() {
		_, err := b.BeginPhase(context.Background())
		started <- err
	}()
	time.Sleep(40 * time.Millisecond)
	b.MarkGone()
	rel()
	require.ErrorIs(t, <-started, ErrJobGone)
}

func TestPhaseEntryFailReleasesLease(t *testing.T) {
	b := newAdmissionBarrier()
	p, err := b.BeginPhase(context.Background())
	require.NoError(t, err)
	p.Fail()
	rel, ok := b.TryAdmitExclusive()
	require.True(t, ok, "Fail releases the start-window lease")
	rel()
}

func TestTombstoneRegistryLifecycleAndExpiry(t *testing.T) {
	tr := newTombstoneRegistry(40 * time.Millisecond)
	tr.Mark("JOB-X")
	assert.True(t, tr.Contains("JOB-X"))
	tr.Unmark("JOB-X")
	assert.False(t, tr.Contains("JOB-X"))
	tr.Mark("JOB-Y")
	time.Sleep(60 * time.Millisecond)
	assert.False(t, tr.Contains("JOB-Y"), "expired tombstones are swept lazily")
	assert.False(t, tr.Contains("JOB-NEVER"))
}

func TestNewTombstoneRegistryDefaultTTL(t *testing.T) {
	tr := newTombstoneRegistry(0)
	assert.Equal(t, defaultTombstoneTTL, tr.ttl)
}

func TestKeyedMutexCaseFolding(t *testing.T) {
	rg := newKeyedMutexRegistry()
	rel1 := rg.Acquire("abc-1 ")
	acquired := make(chan func(), 1)
	go func() { acquired <- rg.Acquire(" ABC-1") }()
	select {
	case <-time.After(30 * time.Millisecond):
	case rel2 := <-acquired:
		rel2()
		t.Fatal("case variants of a key must contend on the same mutex")
	}
	rel1()
	(<-acquired)()
}

// CompleteRescape publishes provenance through the fallback setter path when
// the ResultMap is the bare store (no keyed wrapper).
func TestCompleteRescapePublishesProvenance(t *testing.T) {
	store := resultstore.New(1, []string{"/f/c.mp4"})
	seedFamilyResult(store, "/f/c.mp4", "res-c", "CR-1", "")
	cur, err := store.GetMovieResult("/f/c.mp4")
	require.NoError(t, err)
	phase := &rescrapePhase{}
	prov := &resultstore.ProvenanceData{FieldSources: map[string]string{"studio": "dmm"}}
	in := &resultstore.MovieResult{ResultID: "res-c", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "CR-1"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/c.mp4", MovieID: "CR-1"}}
	outcome, err := phase.CompleteRescrape(rescrapePhaseInputs{ResultMap: store, Lifecycle: &JobLifecycle{Status: models.JobStatusCompleted, done: make(chan struct{})}}, "/f/c.mp4", in, cur.Revision, "CR-1", "CR-1", prov)
	require.NoError(t, err)
	require.Equal(t, models.RescrapeStatusSuccess, outcome.Status)
	require.NotNil(t, store.GetProvenance("/f/c.mp4"), "bare-store fallback publishes provenance after commit")
	assert.Equal(t, map[string]string{"studio": "dmm"}, store.GetProvenance("/f/c.mp4").FieldSources)
}

// --- claimed-but-aborted queued launches (codex r45/r46) ---

// A launch cancelled WHILE QUEUED (claim ran, BeginPhase parked on a live
// shared lease) terminates coherently: Cancelled, marker CLEARED before the
// persist, phaseDone closed so Wait() joins, and pendingPhase drained.
func TestStartApplyAbortedQueuedLaunchIsCancelledAndPersists(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	job.lifecycle.Status = models.JobStatusCompleted
	persists := 0
	job.deps.PersistFn = func() error { persists++; return nil }
	rel, err := job.admission.AdmitShared()
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- job.Controller().StartApply(ctx, ApplyPhaseConfig{}) }()
	assert.Eventually(t, func() bool {
		job.admission.mu.Lock()
		defer job.admission.mu.Unlock()
		return job.admission.pendingPhase == 1
	}, 2*time.Second, 5*time.Millisecond, "launch parked in the phase queue")
	cancel()
	require.NoError(t, <-done, "aborted launch reports success to the caller")
	assert.Equal(t, models.JobStatusCancelled, job.lifecycle.GetJobStatus())
	assert.Equal(t, "", job.lifecycle.CurrentPhase(), "marker cleared pre-persist (row stays edit-admissible)")
	assert.GreaterOrEqual(t, persists, 1, "terminal cancellation persisted without a phase goroutine")
	job.admission.mu.Lock()
	pending := job.admission.pendingPhase
	job.admission.mu.Unlock()
	assert.Zero(t, pending, "pendingPhase drained on abort")
	require.ErrorContains(t, job.Controller().Wait(), "cancelled")
	rel()
}

func TestApplyFamilyLockKeyMatrix(t *testing.T) {
	locked := [][]string{}
	fam := newMovieFamily(nil, lockerFunc(func(keys []string) func() {
		locked = append(locked, keys)
		return func() {}
	}), nil, "", "")

	_ = fam.WithIDs([]string{"AL-1", "CAN-1"}, nil, false, func() error { return nil })
	assert.Equal(t, [][]string{{"AL-1", "CAN-1"}}, locked)

	locked = [][]string{}
	_ = fam.WithIDs([]string{"SAME-1", "same-1"}, nil, false, func() error { return nil })
	assert.Equal(t, [][]string{{"SAME-1"}}, locked)

	locked = [][]string{}
	_ = fam.WithIDs([]string{"", "CAN-2"}, nil, false, func() error { return nil })
	assert.Equal(t, [][]string{{"CAN-2"}}, locked)

	locked = [][]string{}
	_ = fam.WithIDs([]string{"AL-2", " "}, nil, false, func() error { return nil })
	assert.Equal(t, [][]string{{"AL-2"}}, locked)

	assert.NotPanics(t, func() {
		_ = (*movieFamily)(nil).WithIDs([]string{"A", "B"}, nil, false, func() error { return nil })
	})
}

func TestApplyFamilyLockSharesRegistryTotalOrder(t *testing.T) {
	reg := newKeyedMutexRegistry()
	fam := newMovieFamily(nil, reg, nil, "", "")
	holdEdit := reg.Acquire("Z")
	done := make(chan struct{})
	go func() {
		_ = fam.WithIDs([]string{"Z", "_"}, nil, false, func() error { return nil })
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("apply write-back dispatched while the edit held the alias key")
	case <-time.After(150 * time.Millisecond):
	}
	holdEdit()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("apply write-back deadlocked against the released edit key")
	}
}

// codex P3 R6-5: a cleanup-exclusive grab must never cut in front of a QUEUED
// phase start — newly-admitted-or-queued intent blocks it.
func TestTryAdmitExclusive_RespectsQueuedPhase(t *testing.T) {
	b := newAdmissionBarrier()
	ctx := context.Background()

	// Held shared lease; queued phase parks behind it.
	releaseShared, err := b.AdmitShared()
	require.NoError(t, err)
	phaseDone := make(chan *phaseEntry, 1)
	go func() {
		entry, err := b.BeginPhase(ctx)
		if err == nil {
			phaseDone <- entry
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		b.mu.Lock()
		pending := b.pendingPhase
		b.mu.Unlock()
		if pending > 0 {
			break
		}
		require.True(t, time.Now().Before(deadline), "phase never queued")
		time.Sleep(5 * time.Millisecond)
	}

	_, ok := b.TryAdmitExclusive()
	require.False(t, ok, "queued phase must block a cleanup-exclusive grab")

	releaseShared()
	var entry *phaseEntry
	select {
	case entry = <-phaseDone:
	case <-time.After(2 * time.Second):
		t.Fatal("queued phase did not start after the shared lease released")
	}
	releasePhase := entry.Downgrade()
	releasePhase()

	// Nothing held or queued now — the grab succeeds.
	releaseEx, ok := b.TryAdmitExclusive()
	require.True(t, ok)
	releaseEx()
}

// P3: CleanupStaleTempDirs must respect the admission lease — a job whose
// temp poster dir is mid-surgery (in-flight edit, queued phase start,
// delete-drain) is skipped; when the operation completes OR is cancelled
// (lease released either way), the next sweep takes the dir.
func TestCleanupStaleTempDirs_RespectsAdmissionLease(t *testing.T) {
	fs := afero.NewMemMapFs()
	tempDir := "/tmp"
	jobID := "JOB-LEASE-1"
	dir := tempDir + "/posters/" + jobID
	mkDir := func() {
		require.NoError(t, fs.MkdirAll(dir, 0o755))
		require.NoError(t, afero.WriteFile(fs, dir+"/poster.jpg", []byte("staged"), 0o644))
	}

	old := time.Now().Add(-48 * time.Hour)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, jobID).
		Return(&models.Job{ID: jobID, Status: models.JobStatusCompleted, CompletedAt: &old}, nil).Maybe()

	barrier := newAdmissionBarrier()
	store := &JobStore{
		jobs:    map[models.JobID]*BatchJob{models.JobID(jobID): {admission: barrier}},
		jobRepo: repo,
		tempDir: tempDir,
		fs:      fs,
	}
	ctx := context.Background()

	// 1. In-flight edit (shared lease) blocks the sweep.
	mkDir()
	releaseEdit, err := barrier.AdmitShared()
	require.NoError(t, err)
	n, err := store.CleanupStaleTempDirs(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, n, "sweep must skip a dir whose job holds an edit lease")
	exists, _ := afero.Exists(fs, dir+"/poster.jpg")
	require.True(t, exists)

	// 2. Cancelling/completing the in-flight edit orders the same way: the
	// release makes the dir sweepable again.
	releaseEdit()
	n, err = store.CleanupStaleTempDirs(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n, "released edit lease restores sweepability")
	exists, _ = afero.Exists(fs, dir)
	require.False(t, exists)

	// 3. A queued phase start (waits behind nothing here but holds
	// pendingPhase/exclusive) blocks the sweep until it downgrades.
	mkDir()
	entry, err := barrier.BeginPhase(ctx)
	require.NoError(t, err)
	n, err = store.CleanupStaleTempDirs(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, n, "queued/held phase start must block the sweep")
	releasePhase := entry.Downgrade() // phase window committed → shared lease held for the phase
	n, err = store.CleanupStaleTempDirs(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, n, "phase-hold (downgraded shared lease) still blocks")
	releasePhase()

	// 4. Exclusive delete-drain blocks; releasing it sweeps.
	releaseDel, err := barrier.AdmitExclusive()
	require.NoError(t, err)
	n, err = store.CleanupStaleTempDirs(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, n, "exclusive delete-drain blocks the sweep")
	releaseDel()
	n, err = store.CleanupStaleTempDirs(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n, "all leases released — sweep proceeds")
}

// The failing-removal leg of processStaleJobDir: error → dir keeps existing.
func TestProcessStaleJobDir_RemoveFail(t *testing.T) {
	base := afero.NewMemMapFs()
	fs := &hookFS{
		Fs: base,
		remove: func(b afero.Fs, name string) error {
			if strings.HasPrefix(strings.ReplaceAll(name, "\\", "/"), "/out/posters/STALEDIR") {
				return errors.New("remove wedged")
			}
			return b.Remove(name)
		},
	}
	require.NoError(t, fs.MkdirAll("/out/posters/STALEDIR", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/out/posters/STALEDIR/x", []byte("x"), 0o644))

	r := mocks.NewMockJobRepositoryInterface(t)
	r.EXPECT().FindByID(mock.Anything, "STALEDIR").Return(nil, database.ErrNotFound)

	e, ferr := fs.Stat("/out/posters/STALEDIR")
	require.NoError(t, ferr)
	cleaner := &TempDirCleaner{fs: fs, tempDir: "/out", jobRepo: r}
	res := cleaner.processStaleJobDir(context.Background(), "/out/posters", "STALEDIR", e)
	require.False(t, res, "removal failure must not report the dir as cleaned")
}

func newCleanupRefusalFS(base afero.Fs) (*hookFS, *string, *[]string) {
	var refused string
	var attempts []string
	return &hookFS{
		Fs: base,
		remove: func(b afero.Fs, path string) error {
			attempts = append(attempts, path)
			if path == refused {
				return &os.PathError{Op: "remove", Path: path, Err: os.ErrPermission}
			}
			return b.Remove(path)
		},
	}, &refused, &attempts
}

func TestCleanupPosterPathsContinuesAfterRemovalRefusal(t *testing.T) {
	fs, refusedPath, attempts := newCleanupRefusalFS(afero.NewMemMapFs())
	dir := filepath.Join("temp", "posters")
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	refused := filepath.Join(dir, "protected.jpg")
	removable := filepath.Join(dir, "obsolete.jpg")
	unrelated := filepath.Join(dir, "keep.jpg")
	missing := filepath.Join(dir, "absent.jpg")
	*refusedPath = refused
	for _, path := range []string{refused, removable, unrelated} {
		require.NoError(t, afero.WriteFile(fs, path, []byte(path), 0o644))
	}

	CleanupPosterPaths(fs, []string{refused, missing, removable})

	require.Equal(t, []string{refused, removable}, *attempts)
	for _, path := range []string{refused, unrelated} {
		bytes, err := afero.ReadFile(fs, path)
		require.NoError(t, err)
		require.Equal(t, []byte(path), bytes)
	}
	_, err := fs.Stat(removable)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = fs.Stat(missing)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestCleanJobTempDirRemovalRefusalPreservesOtherJobs(t *testing.T) {
	fs, refusedPath, attempts := newCleanupRefusalFS(afero.NewMemMapFs())
	jobID, otherJobID := models.NewJobID(), models.NewJobID()
	jobDir := filepath.Join("temp", "posters", jobID.String())
	refused := filepath.Join(jobDir, "poster.jpg")
	unrelated := filepath.Join("temp", "posters", otherJobID.String(), "poster.jpg")
	*refusedPath = refused
	for _, path := range []string{refused, unrelated} {
		require.NoError(t, fs.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, afero.WriteFile(fs, path, []byte(path), 0o644))
	}
	cleaner := NewTempDirCleaner(fs, "temp", nil)
	cleaner.CleanJobTempDir(jobID.String())

	require.Equal(t, []string{refused}, *attempts)
	for _, path := range []string{refused, unrelated} {
		bytes, err := afero.ReadFile(fs, path)
		require.NoError(t, err)
		require.Equal(t, []byte(path), bytes)
	}
	// A later cleanup can recover from the transient refusal without touching
	// the neighboring job. No permissions or platform-specific chmod needed.
	*refusedPath = ""
	cleaner.CleanJobTempDir(jobID.String())
	_, err := fs.Stat(jobDir)
	require.ErrorIs(t, err, os.ErrNotExist)
	bytes, err := afero.ReadFile(fs, unrelated)
	require.NoError(t, err)
	require.Equal(t, []byte(unrelated), bytes)
}

// codex P3 R2-2: NewJobStore's EAGERLY built temp cleaner must carry the
// admission probe — otherwise production stores never respect edit leases.
func TestNewJobStore_CleanerCarriesAdmissionProbe(t *testing.T) {
	fs := afero.NewMemMapFs()
	tempDir := "/tmp"
	jobID := "JOB-EAGER-1"
	dir := tempDir + "/posters/" + jobID
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, dir+"/poster.jpg", []byte("staged"), 0o644))

	old := time.Now().Add(-48 * time.Hour)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, jobID).
		Return(&models.Job{ID: jobID, Status: models.JobStatusCompleted, CompletedAt: &old}, nil).Maybe()
	repo.EXPECT().List(mock.Anything).Return([]models.Job{}, nil).Maybe()

	store := NewJobStore(repo, nil, nil, tempDir, nil, fs)
	barrier := newAdmissionBarrier()
	store.jobs[models.JobID(jobID)] = &BatchJob{admission: barrier}

	release, err := barrier.AdmitShared()
	require.NoError(t, err)
	n, err := store.CleanupStaleTempDirs(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, n, "eagerly-constructed cleaner must respect the edit lease")

	release()
	n, err = store.CleanupStaleTempDirs(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, n)
}
