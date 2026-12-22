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

func TestAdmissionBarrierContracts(t *testing.T) {
	b := newAdmissionBarrier()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := b.BeginPhase(ctx)
	assert.ErrorIs(t, err, context.Canceled)
	p, err := b.BeginPhase(context.Background())
	require.NoError(t, err)
	p.Fail()
	rel, ok := b.TryAdmitExclusive()
	require.True(t, ok)
	rel()

	relS, err := b.AdmitShared()
	require.NoError(t, err)
	ctx2, cancel2 := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := b.BeginPhase(ctx2); done <- err }()
	assert.Eventually(t, func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.pendingPhase == 1 }, 2*time.Second, 5*time.Millisecond)
	cancel2()
	require.ErrorIs(t, <-done, context.Canceled)
	r2, err := b.AdmitShared()
	require.NoError(t, err)
	r2()

	started := make(chan *phaseEntry, 1)
	go func() { pe, err := b.BeginPhase(context.Background()); require.NoError(t, err); started <- pe }()
	assert.Eventually(t, func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.pendingPhase == 1 }, 2*time.Second, 5*time.Millisecond)
	_, ok = b.TryAdmitExclusive()
	require.False(t, ok)
	relS()
	pRel := (<-started).Downgrade()
	r3, err := b.AdmitShared()
	require.NoError(t, err)
	r3()
	pRel()
	ex, ok := b.TryAdmitExclusive()
	require.True(t, ok)
	ex()

	b2 := newAdmissionBarrier()
	r, _ := b2.AdmitShared()
	goneCh := make(chan error, 1)
	go func() { _, err := b2.BeginPhase(context.Background()); goneCh <- err }()
	time.Sleep(20 * time.Millisecond)
	b2.MarkGone()
	r()
	require.ErrorIs(t, <-goneCh, ErrJobGone)

	b3 := newAdmissionBarrier()
	ex3, ok := b3.TryAdmitExclusive()
	require.True(t, ok)
	adm := make(chan error, 1)
	go func() { _, err := b3.AdmitShared(); adm <- err }()
	g1BlockCheck(t, adm, 20*time.Millisecond)
	b3.MarkGone()
	ex3()
	require.ErrorIs(t, <-adm, ErrJobGone)
	_, err = b3.AdmitShared()
	require.ErrorIs(t, err, ErrJobGone)

	b4 := newAdmissionBarrier()
	rs1, _ := b4.AdmitShared()
	rs2, _ := b4.AdmitShared()
	got := make(chan func(), 1)
	go func() { r, _ := b4.AdmitExclusive(); got <- r }()
	time.Sleep(20 * time.Millisecond)
	rs1()
	select {
	case <-got:
		t.Fatal("exclusive crossed second shared")
	default:
	}
	rs2()
	(<-got)()

	b5 := newAdmissionBarrier()
	b5.CancelExclusiveWait()
	_, ok = b5.PollExclusiveWait()
	assert.False(t, ok)
	b5.EnterExclusiveWait()
	sDone := make(chan error, 1)
	go func() { _, err := b5.AdmitShared(); sDone <- err }()
	g1BlockCheck(t, sDone, 20*time.Millisecond)
	pRel5, ok := b5.PollExclusiveWait()
	require.True(t, ok)
	pRel5()
	require.NoError(t, <-sDone)

	wp := &EditPhaseBusyError{JobID: "J1", Status: models.JobStatusRunning, Phase: "scrape"}
	assert.Contains(t, wp.Error(), "scrape phase in progress")
	require.ErrorIs(t, wp, ErrEditNotAdmitted)
	require.NotErrorIs(t, wp, ErrJobGone)
	bare := &EditPhaseBusyError{JobID: "J1", Status: models.JobStatusPending}
	assert.True(t, strings.Contains(bare.Error(), "J1") && !strings.Contains(bare.Error(), "phase in progress"))

	assert.Equal(t, defaultTombstoneTTL, newTombstoneRegistry(0).ttl)
	tr := newTombstoneRegistry(25 * time.Millisecond)
	tr.Mark("X")
	assert.True(t, tr.Contains("X"))
	tr.Unmark("X")
	tr.Mark("Y")
	time.Sleep(40 * time.Millisecond)
	assert.False(t, tr.Contains("X") || tr.Contains("Y") || tr.Contains("NEVER"))

	rg := newKeyedMutexRegistry()
	rk1 := rg.Acquire("abc-1 ")
	acq := make(chan func(), 1)
	go func() { acq <- rg.Acquire(" ABC-1") }()
	select {
	case <-time.After(20 * time.Millisecond):
	case rk2 := <-acq:
		rk2()
		t.Fatal("case variants did not contend")
	}
	rk1()
	(<-acq)()
}

func TestAdmissionRescrapeApplyAndTempDirCleanup(t *testing.T) {
	ctx := context.Background()
	st := resultstore.New(1, []string{"/f/c.mp4"})
	seedFamilyResult(st, "/f/c.mp4", "res-c", "CR-1", "")
	cur, _ := st.GetMovieResult("/f/c.mp4")
	in := &resultstore.MovieResult{ResultID: "res-c", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "CR-1"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/c.mp4", MovieID: "CR-1"}}
	out, err := (&rescrapePhase{}).CompleteRescrape(rescrapePhaseInputs{ResultMap: st, Lifecycle: &JobLifecycle{Status: models.JobStatusCompleted, done: make(chan struct{})}}, "/f/c.mp4", in, cur.Revision, "CR-1", "CR-1", &resultstore.ProvenanceData{FieldSources: map[string]string{"studio": "dmm"}})
	require.NoError(t, err)
	assert.True(t, out.Status == models.RescrapeStatusSuccess && st.GetProvenance("/f/c.mp4").FieldSources["studio"] == "dmm")

	job := newBatchJob([]string{"/f/a.mp4"})
	job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
	job.lifecycle.Status = models.JobStatusCompleted
	persists := 0
	job.deps.PersistFn = func() error { persists++; return nil }
	rel, _ := job.admission.AdmitShared()
	aCtx, aCan := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- job.Controller().StartApply(aCtx, ApplyPhaseConfig{}) }()
	assert.Eventually(t, func() bool {
		job.admission.mu.Lock()
		defer job.admission.mu.Unlock()
		return job.admission.pendingPhase == 1
	}, 2*time.Second, 5*time.Millisecond)
	aCan()
	require.NoError(t, <-done)
	assert.True(t, job.lifecycle.GetJobStatus() == models.JobStatusCancelled && job.lifecycle.CurrentPhase() == "" && persists >= 1)
	require.ErrorContains(t, job.Controller().Wait(), "cancelled")
	rel()

	var locked [][]string
	fam := newMovieFamily(nil, lockerFunc(func(keys []string) func() { locked = append(locked, keys); return func() {} }), nil, "", "")
	for _, tc := range []struct{ in, want []string }{
		{[]string{"AL-1", "CAN-1"}, []string{"AL-1", "CAN-1"}}, {[]string{"SAME-1", "same-1"}, []string{"SAME-1"}},
		{[]string{"", "CAN-2"}, []string{"CAN-2"}}, {[]string{"AL-2", " "}, []string{"AL-2"}},
	} {
		locked = nil
		_ = fam.WithIDs(tc.in, nil, false, func() error { return nil })
		assert.Equal(t, [][]string{tc.want}, locked)
	}
	assert.NotPanics(t, func() { _ = (*movieFamily)(nil).WithIDs([]string{"A", "B"}, nil, false, func() error { return nil }) })

	reg := newKeyedMutexRegistry()
	hold := reg.Acquire("Z")
	doneF := make(chan struct{})
	go func() {
		_ = newMovieFamily(nil, reg, nil, "", "").WithIDs([]string{"Z", "_"}, nil, false, func() error { return nil })
		close(doneF)
	}()
	select {
	case <-doneF:
		t.Fatal("crossed held alias key")
	case <-time.After(60 * time.Millisecond):
	}
	hold()
	g1WaitCh(t, doneF)

	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-L1"
	mk := func() { mustWriteFile(t, fs, dir+"/poster.jpg", "staged") }
	old := time.Now().Add(-48 * time.Hour)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-L1").Return(&models.Job{ID: "JOB-L1", Status: models.JobStatusCompleted, CompletedAt: &old}, nil).Maybe()
	repo.EXPECT().List(mock.Anything).Return([]models.Job{}, nil).Maybe()
	store, barrier := NewJobStore(repo, nil, nil, "/tmp", nil, fs), newAdmissionBarrier()
	store.jobs["JOB-L1"] = &BatchJob{admission: barrier}
	sweep := func(want int) { n, err := store.CleanupStaleTempDirs(ctx); require.True(t, err == nil && n == want) }

	mk()
	relE, _ := barrier.AdmitShared()
	sweep(0)
	relE()
	sweep(1)
	mustNotExist(t, fs, dir)
	mk()
	entry, _ := barrier.BeginPhase(ctx)
	sweep(0)
	pRel := entry.Downgrade()
	sweep(0)
	pRel()
	exRel, _ := barrier.AdmitExclusive()
	sweep(0)
	exRel()
	sweep(1)

	fsFail := &hookFS{Fs: afero.NewMemMapFs(), remove: func(b afero.Fs, name string) error {
		if strings.HasPrefix(strings.ReplaceAll(name, "\\", "/"), "/out/posters/STALEDIR") {
			return errors.New("remove wedged")
		}
		return b.Remove(name)
	}}
	mustWriteFile(t, fsFail, "/out/posters/STALEDIR/x", "x")
	r := mocks.NewMockJobRepositoryInterface(t)
	r.EXPECT().FindByID(mock.Anything, "STALEDIR").Return(nil, database.ErrNotFound)
	e, _ := fsFail.Stat("/out/posters/STALEDIR")
	require.False(t, (&TempDirCleaner{fs: fsFail, tempDir: "/out", jobRepo: r}).processStaleJobDir(ctx, "/out/posters", "STALEDIR", e))

	var refused string
	var attempts []string
	refFS := &hookFS{Fs: afero.NewMemMapFs(), remove: func(b afero.Fs, p string) error {
		attempts = append(attempts, p)
		if p == refused {
			return &os.PathError{Op: "remove", Path: p, Err: os.ErrPermission}
		}
		return b.Remove(p)
	}}
	pDir := filepath.Join("temp", "posters")
	pRef, pRem, pKeep, pMiss := filepath.Join(pDir, "prot.jpg"), filepath.Join(pDir, "obs.jpg"), filepath.Join(pDir, "keep.jpg"), filepath.Join(pDir, "miss.jpg")
	refused = pRef
	for _, p := range []string{pRef, pRem, pKeep} {
		mustWriteFile(t, refFS, p, p)
	}
	CleanupPosterPaths(refFS, []string{pRef, pMiss, pRem})
	require.Equal(t, []string{pRef, pRem}, attempts)
	mustStatOK(t, refFS, pRef)
	mustStatOK(t, refFS, pKeep)
	mustNotExist(t, refFS, pRem)

	attempts, j1, j2 := nil, models.NewJobID().String(), models.NewJobID().String()
	jDir := filepath.Join("temp", "posters", j1)
	jRef, jOther := filepath.Join(jDir, "poster.jpg"), filepath.Join("temp", "posters", j2, "poster.jpg")
	refused = jRef
	mustWriteFile(t, refFS, jRef, jRef)
	mustWriteFile(t, refFS, jOther, jOther)
	cleaner := NewTempDirCleaner(refFS, "temp", nil)
	cleaner.CleanJobTempDir(j1)
	require.Equal(t, []string{jRef}, attempts)
	refused = ""
	cleaner.CleanJobTempDir(j1)
	mustNotExist(t, refFS, jDir)
	mustStatOK(t, refFS, jOther)
}
