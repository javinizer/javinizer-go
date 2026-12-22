package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/videocollision"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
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
	job.Controller().SetWorkflow(noopWorkflow{})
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
	repo := &hookJobRepo{
		findByIDFn: func(_ context.Context, id string) (*models.Job, error) {
			if id == "JOB-L1" {
				return &models.Job{ID: "JOB-L1", Status: models.JobStatusCompleted, CompletedAt: &old}, nil
			}
			return nil, database.ErrNotFound
		},
		listFn: func(context.Context) ([]models.Job, error) { return []models.Job{}, nil },
	}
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
	r := g2RepoRow(nil, database.ErrNotFound)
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

type generationFenceApplyPhase func(context.Context, applyPhaseInputs, ApplyPhaseConfig)

func (f generationFenceApplyPhase) Run(ctx context.Context, inputs applyPhaseInputs, cfg ApplyPhaseConfig) {
	f(ctx, inputs, cfg)
}

const g1SkippedFencePath = "/source/IPX-777.mp4"

type g1SkippedFenceFixture struct {
	store                      resultstore.Store
	movie                      *models.Movie
	afc                        *ApplyFileContext
	inputs                     applyPhaseInputs
	cfg                        ApplyPhaseConfig
	skipped, failed, organized int
	failureMessage             string
}

func g1NewSkippedFenceFixture(t *testing.T) *g1SkippedFenceFixture {
	t.Helper()
	mv := &models.Movie{ID: "IPX-777", Title: "Reviewed title", Poster: models.PosterState{PosterURL: "https://same.example/p.jpg"}}
	st := resultstore.New(1, []string{g1SkippedFencePath})
	st.UpdateFileResult(g1SkippedFencePath, &resultstore.MovieResult{
		ResultID: "res-378", FileMatchInfo: models.FileMatchInfo{Path: g1SkippedFencePath, MovieID: mv.ID},
		Movie: mv, Status: models.JobStatusFailed, Error: "prior collision", ErrorCode: "VIDEO_COLLISION_STALE",
		VideoCollision: &videocollision.ConflictError{Code: "VIDEO_COLLISION_STALE"},
	})
	st.SetProvenance(g1SkippedFencePath, &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "user"}})
	before, _ := st.GetMovieResult(g1SkippedFencePath)
	f := &g1SkippedFenceFixture{store: st, movie: mv, inputs: makeApplyInputs(nil)}
	f.inputs.Updater, f.inputs.HistoryRepo = st, &stubHistoryRepo{createFn: func(_ context.Context, h *models.History) error {
		t.Errorf("unexpected history write: %+v", h)
		return nil
	}}
	f.afc = &ApplyFileContext{FilePath: g1SkippedFencePath, Movie: mv, MovieResult: before, Match: before.FileMatchInfo, reviewBaseline: mv.Clone()}
	f.cfg = ApplyPhaseConfig{
		OnFileSkipped: func(string) { f.skipped++ }, OnFileOrganized: func(string) { f.organized++ },
		OnFileFailed: func(_ string, m string) { f.failed++; f.failureMessage = m },
	}
	return f
}
func (f *g1SkippedFenceFixture) run(t *testing.T) applyFileOutcome {
	t.Helper()
	return interpretApplyResult(g1SkippedFencePath, f.movie, time.Now(), time.Minute, f.inputs, f.cfg, t.Context(), f.afc, &workflow.ApplyResult{Movie: f.movie, VideoOutcome: "skipped"}, nil)
}
func (f *g1SkippedFenceFixture) assertFenced(t *testing.T, out applyFileOutcome, before map[string]*resultstore.MovieResult, prov *resultstore.ProvenanceData) {
	t.Helper()
	require.True(t, out.Failed && !out.Success && !out.Cancelled && f.skipped == 0 && f.organized == 0)
	require.Contains(t, out.ErrorMsg, "persist skipped Apply receipt: ")
	if f.cfg.OnFileFailed != nil {
		require.True(t, f.failed == 1 && f.failureMessage == out.ErrorMsg)
	} else {
		require.Zero(t, f.failed)
	}
	require.Equal(t, before, f.store.CloneResults())
	require.Equal(t, prov, f.store.GetProvenance(g1SkippedFencePath))
	require.Empty(t, f.inputs.Broadcaster.(*stubBroadcaster).events)
	if hr, ok := f.inputs.HistoryRepo.(*stubHistoryRepo); ok {
		require.Zero(t, hr.createCalls)
	}
}

type g1SkippedFenceUpdater struct {
	resultstore.Store
	atomicCalls int
	beforeWrite func()
}

func (u *g1SkippedFenceUpdater) AtomicUpdateFileResultWithProvenance(p string, up func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	u.atomicCalls++
	if u.beforeWrite != nil {
		u.beforeWrite()
	}
	return u.Store.AtomicUpdateFileResultWithProvenance(p, up)
}

type g1PausedApplyWF struct {
	stubApplyWorkflow
	entered chan struct{}
	resume  <-chan struct{}
}

func (s *g1PausedApplyWF) Apply(_ context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	s.mu.Lock()
	s.applyCalled++
	s.lastCmd = cmd
	res, err := s.applyResult, s.applyErr
	s.mu.Unlock()
	close(s.entered)
	<-s.resume
	return res, err
}

func TestPromoteWitnessFencing(t *testing.T) {
	pe := newEditorForStore(resultstore.New(1, []string{"/f/a.mp4"}))
	assert.False(t, pe.family().isPromoteWitnessUnresolved("PI-1"))
	fs, dir := afero.NewMemMapFs(), "/tmp/posters/JOB-9"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	assert.False(t, pe.family().isPromoteWitnessUnresolved("PI-1") || pe.family().isPromoteWitnessUnresolved(""))
	peErr := newEditorForStore(resultstore.New(1, []string{"/f/a.mp4"}))
	peErr.attachEnv(&posterEditEnv{fs: newOpenFailSuffixFS(fs, dir, "open wedged"), tempDir: "/tmp", jobID: "JOB-9"})
	assert.True(t, peErr.family().isPromoteWitnessUnresolved("PI-1"))
	for _, wf := range []struct{ file, body string }{
		{".promote-PI-1.json", `{}`}, {".crop-PI-1.crop-x.json", `{"poster_id":"PI-1"}`}, {".rekey-PI-1.json", `{"old_id":"PI-1"}`},
	} {
		p := newEditorForStore(resultstore.New(1, []string{"/f/a.mp4"}))
		p.attachEnv(&posterEditEnv{fs: mkMemFS(t, map[string]string{filepath.Join(dir, wf.file): wf.body}), tempDir: "/tmp", jobID: "JOB-9"})
		assert.True(t, p.family().isPromoteWitnessUnresolved("PI-1"))
	}

	for _, failApply := range []bool{false, true} {
		st := resultstore.New(1, []string{"/f/a.mp4"})
		st.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{ResultID: "r", Status: models.JobStatusRunning, Revision: 5, Movie: &models.Movie{ID: "OK-1", Title: "live"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "OK-1"}})
		before, _ := st.GetMovieResult("/f/a.mp4")
		in := minimalApplyInputs(t, st, true)
		in.Family = &movieFamily{store: st, promoteWitness: func(id string) bool { return id == "OK-1" }}
		var res *workflow.ApplyResult
		var aErr error
		if failApply {
			aErr = errors.New("wedged")
		} else {
			res = &workflow.ApplyResult{Movie: &models.Movie{ID: "OK-1", Title: "scraped"}}
		}
		out := interpretApplyResult("/f/a.mp4", &models.Movie{ID: "OK-1"}, time.Now(), time.Minute, in, ApplyPhaseConfig{}, context.Background(), &ApplyFileContext{FilePath: "/f/a.mp4", Match: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "OK-1"}}, res, aErr)
		fin, _ := st.GetMovieResult("/f/a.mp4")
		assert.True(t, out.Failed == failApply && out.Success != failApply && fin.Revision == before.Revision && fin.Movie.Title == "live")
	}

	for _, tc := range []struct {
		fmiID, mvID, fenceID string
		checkOnce            bool
	}{
		{"PAN-9", "PAN-9", "PAN-9", false}, {"", "PAN-10", "PAN-10", false}, {"ABC123", "ABC-123", "ABC-123", false}, {"DUP-1", "DUP-1", "NONE", true},
	} {
		st := resultstore.New(1, []string{"/f/a.mp4"})
		st.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{ResultID: "r", Status: models.JobStatusRunning, Movie: &models.Movie{ID: tc.mvID, Title: "live"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: tc.fmiID}})
		before, _ := st.GetMovieResult("/f/a.mp4")
		calls, out := 0, &applyFileOutcome{}
		rc := recoveryContext{filePath: "/f/a.mp4", fmi: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: tc.fmiID}, movie: &models.Movie{ID: tc.mvID}, updater: st, family: &movieFamily{store: st, promoteWitness: func(id string) bool { calls++; return id == tc.fenceID }}}
		func() { defer withFileRecovery(rc, out)(); panic("boom") }()
		fin, _ := st.GetMovieResult("/f/a.mp4")
		assert.True(t, out.Failed && (!tc.checkOnce || calls == 1) && (tc.fenceID == "NONE" || fin.Revision == before.Revision))
	}
}

func TestStartApplyGenerationFence(t *testing.T) {
	mkJob := func(gen uint64, st models.JobStatus) *BatchJob {
		j := newBatchJob(nil)
		j.Controller().SetWorkflow(&stubApplyWorkflow{})
		j.lifecycle.Status, j.lifecycle.applyGeneration = st, gen
		return j
	}
	for _, status := range []models.JobStatus{models.JobStatusCompleted, models.JobStatusRunning} {
		for _, stale := range []uint64{0, 18, 20} {
			video := filepath.Join(t.TempDir(), "s.mp4")
			require.NoError(t, os.WriteFile(video, []byte("s"), 0o600))
			job := mkJob(19, status)
			job.cfg = jobConfig{destination: "orig", tempDir: "ot", operationMode: operationmode.OperationModeInPlace}
			bLC, bCfg := job.lifecycle.StatusSnapshot(), job.cfg
			var pCalls, persists atomic.Int32
			job.deps.PersistFn = func() error { persists.Add(1); return nil }
			job.applyPhase = generationFenceApplyPhase(func(_ context.Context, in applyPhaseInputs, _ ApplyPhaseConfig) {
				pCalls.Add(1)
				in.Lifecycle.MarkCompleted()
			})
			exp, rec, upd := stale, uint64(0), true
			require.ErrorIs(t, job.Controller().StartApply(context.Background(), ApplyPhaseConfig{
				ExpectedApplyGeneration: &exp, ApplyGenerationRef: &rec, Destination: "bad", TempDir: "bad", Update: &upd,
				OperationModeOverride: operationmode.OperationModeOrganize, GenerateNFO: true, Download: true, RetryFilePaths: []string{video},
			}), ErrApplyGenerationMismatch)
			assert.True(t, job.lifecycle.StatusSnapshot() == bLC && job.cfg == bCfg && atomic.LoadUint64(&rec)+uint64(pCalls.Load()+persists.Load()) == 0)
		}
	}

	for _, tc := range []struct {
		gen  uint64
		with bool
	}{{17, true}, {0, true}, {17, false}} {
		job := mkJob(tc.gen, models.JobStatusCompleted)
		job.applyPhase = generationFenceApplyPhase(func(_ context.Context, in applyPhaseInputs, _ ApplyPhaseConfig) { in.Lifecycle.MarkCompleted() })
		var rec uint64
		cfg := ApplyPhaseConfig{ApplyGenerationRef: &rec, Destination: "admitted"}
		if tc.with {
			g := tc.gen
			cfg.ExpectedApplyGeneration = &g
		}
		require.NoError(t, job.Controller().StartApply(context.Background(), cfg))
		require.NoError(t, job.Controller().Wait())
		assert.Equal(t, tc.gen+1, atomic.LoadUint64(&rec))
	}

	job := mkJob(23, models.JobStatusCompleted)
	exp := uint64(23)
	var calls atomic.Int32
	ent, rel := make(chan string, 2), make(chan struct{})
	job.applyPhase = generationFenceApplyPhase(func(_ context.Context, in applyPhaseInputs, c ApplyPhaseConfig) {
		calls.Add(1)
		ent <- c.Destination
		<-rel
		in.Lifecycle.MarkCompleted()
	})
	type lr struct {
		i   int
		err error
	}
	resCh, start := make(chan lr, 2), make(chan struct{})
	dests := []string{"d1", "d2"}
	var recs [2]uint64
	for i := range dests {
		go func() {
			<-start
			resCh <- lr{i, job.Controller().StartApply(context.Background(), ApplyPhaseConfig{ExpectedApplyGeneration: &exp, ApplyGenerationRef: &recs[i], Destination: dests[i]})}
		}()
	}
	close(start)
	winner := -1
	for range dests {
		if r := <-resCh; r.err == nil {
			require.Equal(t, -1, winner)
			winner = r.i
		} else {
			require.ErrorIs(t, r.err, ErrApplyGenerationMismatch)
			assert.Zero(t, atomic.LoadUint64(&recs[r.i]))
		}
	}
	assert.True(t, atomic.LoadUint64(&recs[winner]) == 24 && <-ent == dests[winner])
	close(rel)
	require.NoError(t, job.Controller().Wait())
	require.ErrorIs(t, job.Controller().StartApply(context.Background(), ApplyPhaseConfig{ExpectedApplyGeneration: &exp, Destination: "stale"}), ErrApplyGenerationMismatch)
	assert.Equal(t, int32(1), calls.Load())

	j1, j2 := mkJob(30, models.JobStatusCompleted), mkJob(30, models.JobStatusCompleted)
	e30 := uint64(30)
	j1.lifecycle.mu.Lock()
	e1, errCh := make(chan struct{}), make(chan error, 1)
	go func() {
		close(e1)
		_, _, err := j1.controller.markStarted(models.JobStatusCompleted, JobPhaseApply, func() {}, &e30)
		errCh <- err
	}()
	<-e1
	j1.lifecycle.applyGeneration = 31
	j1.lifecycle.mu.Unlock()
	require.ErrorIs(t, <-errCh, ErrApplyGenerationMismatch)

	j2.lifecycle.mu.Lock()
	e2, gCh := make(chan struct{}), make(chan uint64, 1)
	go func() {
		close(e2)
		_, g, err := j2.controller.markStarted(models.JobStatusCompleted, JobPhaseApply, func() {})
		require.NoError(t, err)
		gCh <- g
	}()
	<-e2
	j2.lifecycle.applyGeneration = 38
	j2.lifecycle.mu.Unlock()
	assert.Equal(t, uint64(39), <-gCh)

	for _, fail := range []bool{false, true} {
		jp := mkJob(62, models.JobStatusCompleted)
		var rec uint64
		var persists atomic.Int32
		pEnt, pRel := make(chan struct{}), make(chan struct{})
		jp.deps.PersistFn = func() error {
			if persists.Add(1) == 1 {
				close(pEnt)
				<-pRel
				if fail {
					return errors.New("entry persist refused")
				}
			}
			return nil
		}
		jp.applyPhase = generationFenceApplyPhase(func(_ context.Context, in applyPhaseInputs, c ApplyPhaseConfig) {
			assert.Equal(t, uint64(63), atomic.LoadUint64(c.ApplyGenerationRef))
			in.Lifecycle.MarkCompleted()
		})
		rc := make(chan error, 1)
		go func() {
			rc <- jp.Controller().StartApply(context.Background(), ApplyPhaseConfig{ApplyGenerationRef: &rec})
		}()
		<-pEnt
		assert.Zero(t, atomic.LoadUint64(&rec))
		close(pRel)
		err := <-rc
		if fail {
			require.ErrorContains(t, err, "entry persist refused")
			assert.Equal(t, uint64(62), jp.lifecycle.StatusSnapshot().ApplyGeneration)
			require.ErrorContains(t, jp.Controller().Wait(), "failed")
		} else {
			require.NoError(t, err)
			require.NoError(t, jp.Controller().Wait())
			assert.Equal(t, uint64(63), atomic.LoadUint64(&rec))
		}
	}

	for _, kind := range []string{"before", "canceled", "expired", "queued-cancel", "queued-delete"} {
		jc := mkJob(7, models.JobStatusCompleted)
		var rec uint64
		jc.applyPhase = generationFenceApplyPhase(func(_ context.Context, in applyPhaseInputs, _ ApplyPhaseConfig) { in.Lifecycle.MarkCompleted() })
		ctx := context.Background()
		switch kind {
		case "before":
			jc.lifecycle.cancelled = true
		case "canceled":
			var c context.CancelFunc
			ctx, c = context.WithCancel(ctx)
			c()
		case "expired":
			var c context.CancelFunc
			ctx, c = context.WithDeadline(ctx, time.Unix(0, 0))
			defer c()
		}
		queued := kind == "queued-cancel" || kind == "queued-delete"
		if queued {
			r, _ := jc.admission.AdmitShared()
			defer r()
		}
		rc := make(chan error, 1)
		go func() { rc <- jc.Controller().StartApply(ctx, ApplyPhaseConfig{ApplyGenerationRef: &rec}) }()
		if queued {
			require.Eventually(t, func() bool {
				jc.admission.mu.Lock()
				defer jc.admission.mu.Unlock()
				return jc.admission.pendingPhase == 1
			}, 3*time.Second, time.Millisecond)
			if kind == "queued-cancel" {
				jc.lifecycle.Cancel()
			} else {
				jc.admission.MarkGone()
			}
		}
		err := <-rc
		if kind == "queued-delete" {
			require.ErrorIs(t, err, ErrJobGone)
		} else {
			require.NoError(t, err)
		}
		assert.True(t, atomic.LoadUint64(&rec) == 0 && jc.lifecycle.StatusSnapshot().ApplyGeneration == 7)
	}
}

func TestInterpretSkippedVideoFencing(t *testing.T) {
	for _, withCB := range []bool{false, true} {
		f := g1NewSkippedFenceFixture(t)
		before, prov := f.store.CloneResults(), f.store.GetProvenance(g1SkippedFencePath)
		fs, dir := witnessFixture(t)
		w, _ := json.Marshal(poster.PromoteWitness{PosterID: f.movie.ID, URL: f.movie.Poster.PosterURL, ResultID: before[g1SkippedFencePath].ResultID, PrevRevision: before[g1SkippedFencePath].Revision, OldSHA: map[string]string{"crop": poster.SHA256Hex([]byte("old"))}})
		mustWriteFile(t, fs, filepath.Join(dir, ".promote-"+f.movie.ID+".json"), string(w))
		mustWriteFile(t, fs, filepath.Join(dir, f.movie.ID+".jpg"), "uncommitted")
		mustWriteFile(t, fs, filepath.Join(dir, f.movie.ID+".jpg.bak"), "old")
		ed := newEditorForStore(f.store)
		ed.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-W1"})
		f.inputs.Family = ed.family()
		upd := &g1SkippedFenceUpdater{Store: f.store}
		f.inputs.Updater = upd
		if !withCB {
			f.cfg.OnFileFailed = nil
		}
		f.assertFenced(t, f.run(t), before, prov)
		require.Zero(t, upd.atomicCalls)
		raw, _ := json.Marshal(f.store.CloneResults())
		repo := &hookJobRepo{
			findByIDFn: func(_ context.Context, id string) (*models.Job, error) {
				assert.Equal(t, "JOB-W1", id)
				return &models.Job{Results: string(raw)}, nil
			},
		}
		n, err := (&TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}).ReconcileRekeyWitnesses(t.Context())
		got, _ := afero.ReadFile(fs, filepath.Join(dir, f.movie.ID+".jpg"))
		require.True(t, err == nil && n == 1 && string(got) == "old")
	}

	for _, cbOnly := range []bool{false, true} {
		for _, nilMv := range []bool{false, true} {
			f := g1NewSkippedFenceFixture(t)
			rk := f.store.CloneResults()[g1SkippedFencePath]
			rk.Movie.ID = "NEW-378"
			if nilMv {
				rk.Movie, rk.FileMatchInfo.MovieID = nil, "NEW-378"
			}
			f.store.UpdateFileResult(g1SkippedFencePath, rk)
			before, prov := f.store.CloneResults(), f.store.GetProvenance(g1SkippedFencePath)
			upd, inv := &g1SkippedFenceUpdater{Store: f.store}, &callbackOnlyUpdater{inner: f.store}
			f.inputs.Updater = upd
			if cbOnly {
				f.inputs.Updater = inv
			}
			f.assertFenced(t, f.run(t), before, prov)
			require.True(t, upd.atomicCalls == 0 && (!cbOnly || inv.calls == 1))
		}
	}

	fC := g1NewSkippedFenceFixture(t)
	ent, rkDone := make(chan struct{}), make(chan struct{})
	var beforeC map[string]*resultstore.MovieResult
	var provC *resultstore.ProvenanceData
	go func() {
		<-ent
		c := fC.store.CloneResults()[g1SkippedFencePath]
		c.Movie.ID, c.Movie.Title = "NEW-378", "Concurrent"
		fC.store.UpdateFileResult(g1SkippedFencePath, c)
		fC.store.SetProvenance(g1SkippedFencePath, &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "c"}})
		beforeC, provC = fC.store.CloneResults(), fC.store.GetProvenance(g1SkippedFencePath)
		close(rkDone)
	}()
	fC.inputs.Updater = &g1SkippedFenceUpdater{Store: fC.store, beforeWrite: func() { close(ent); <-rkDone }}
	fC.assertFenced(t, fC.run(t), beforeC, provC)

	for _, heldKey := range []string{"Z", "_"} {
		f := g1NewSkippedFenceFixture(t)
		f.movie.ID = "_"
		cur := f.store.CloneResults()[g1SkippedFencePath]
		cur.Movie.ID, cur.FileMatchInfo.MovieID = "_", "z"
		f.store.UpdateFileResult(g1SkippedFencePath, cur)
		f.afc.MovieResult, f.afc.Match.MovieID = cur.Clone(), "_"
		before, prov := f.store.CloneResults(), f.store.GetProvenance(g1SkippedFencePath)
		reg := newKeyedMutexRegistry()
		rel := reg.Acquire(heldKey)
		req, probed := make(chan []string, 1), make(chan struct{}, 1)
		wPend := false
		f.inputs.Family = &movieFamily{store: f.store, locker: lockerFunc(func(ids []string) func() { req <- append([]string(nil), ids...); return reg.AcquireMany(ids) }), promoteWitness: func(string) bool { probed <- struct{}{}; return wPend }}
		f.inputs.Updater = &g1SkippedFenceUpdater{Store: f.store}
		done := make(chan applyFileOutcome, 1)
		go func() { done <- f.run(t) }()
		require.ElementsMatch(t, []string{"z", "_"}, <-req)
		select {
		case <-probed:
			t.Fatal("probed outside lock")
		case <-done:
			t.Fatal("wrote through lock")
		case <-time.After(20 * time.Millisecond):
		}
		wPend = true
		rel()
		f.assertFenced(t, <-done, before, prov)
		reg.AcquireMany([]string{"_", "z"})()
	}

	fL := g1NewSkippedFenceFixture(t)
	reg := newKeyedMutexRegistry()
	fL.inputs.Family = &movieFamily{store: fL.store, locker: reg, promoteWitness: func(string) bool { return false }}
	entL, pubL := make(chan struct{}), make(chan struct{})
	fL.inputs.Updater = &g1SkippedFenceUpdater{Store: fL.store, beforeWrite: func() { close(entL); <-pubL }}
	hist := &stubHistoryRepo{
		createFn: func(_ context.Context, h *models.History) error {
			assert.Equal(t, models.HistoryStatusSkipped, h.Status)
			return nil
		},
	}
	t.Cleanup(func() { assert.Equal(t, 1, hist.createCalls) })
	fL.inputs.HistoryRepo = hist
	doneL := make(chan applyFileOutcome, 1)
	go func() { doneL <- fL.run(t) }()
	<-entL
	edDone := make(chan struct{})
	go func() { reg.AcquireMany([]string{fL.movie.ID})(); close(edDone) }()
	select {
	case <-edDone:
		t.Fatal("edit crossed lock")
	case <-time.After(20 * time.Millisecond):
	}
	close(pubL)
	require.True(t, (<-doneL).Success && fL.skipped == 1)
	<-edDone
}

func TestPostApplyWriteBackAndPR260Fences(t *testing.T) {
	const path = "/f/wb.mp4"
	base := func() *models.Movie {
		return &models.Movie{ID: "WB-1", Title: "base", Poster: models.PosterState{PosterURL: "https://s/p.jpg"}}
	}
	seed := func() resultstore.Store {
		st := resultstore.New(1, []string{path})
		st.UpdateFileResult(path, &resultstore.MovieResult{
			ResultID: "r", Status: models.JobStatusRunning,
			Movie:         &models.Movie{ID: "WB-1", Title: "user-edit", Poster: models.PosterState{PosterURL: "https://s/p.jpg", CroppedPosterURL: "wb-c.jpg", PosterCropBounds: &models.CropBounds{X: 0.1, Y: 0.1, Width: 0.5, Height: 0.5}}},
			FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: "WB-1"},
		})
		return st
	}
	check := func(st resultstore.Store, wantSt models.JobStatus) {
		fin, _ := st.GetMovieResult(path)
		assert.True(t, fin.Status == wantSt && fin.Movie.Title == "user-edit" && fin.Movie.Poster.PosterCropBounds.Width == 0.5)
	}
	s1, s2, s3 := seed(), seed(), seed()
	afcWB := &ApplyFileContext{FilePath: path, Match: models.FileMatchInfo{Path: path, MovieID: "WB-1"}}
	interpretApplyResult(path, base(), time.Now(), time.Minute, minimalApplyInputs(t, s1, true), ApplyPhaseConfig{}, context.Background(), afcWB, &workflow.ApplyResult{Movie: base()}, nil)
	check(s1, models.JobStatusRunning)
	assert.True(t, interpretApplyResult(path, base(), time.Now(), time.Minute, minimalApplyInputs(t, s2, true), ApplyPhaseConfig{}, context.Background(), afcWB, nil, errors.New("w")).Failed)
	check(s2, models.JobStatusFailed)
	outP := &applyFileOutcome{}
	func() {
		defer withFileRecovery(recoveryContext{filePath: path, fmi: afcWB.Match, movie: base(), updater: s3}, outP)()
		panic("boom")
	}()
	assert.True(t, outP.Failed)
	check(s3, models.JobStatusFailed)

	f := &models.Movie{ID: "A-1", Title: "phase", OriginalTitle: "orig", Director: "dir-a", SourceName: "freeze"}
	pOut, live := f.Clone(), f.Clone()
	pOut.Director = "dir-stale"
	live.OriginalTitle, live.OriginalFileName, live.RatingWarning, live.SourceName, live.SourceURL = "orig-u", "ren.mkv", "R18", "dmm", "https://dmm/x"
	live.Translations = []models.MovieTranslation{{Language: "en", Title: "En"}}
	out := mergeLiveReviewEdits(f, pOut, live)
	assert.True(t, out.OriginalTitle == "orig-u" && out.Director == "dir-stale" && out.OriginalFileName == "ren.mkv" && out.RatingWarning == "R18" && out.SourceName == "dmm" && out.SourceURL == "https://dmm/x" && len(out.Translations) == 1)

	fr := &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "a", "director": "b"}, ActressSources: map[string]string{"A": "s"}, ScraperResults: []*models.ScraperResult{{Source: "dmm", Title: "old"}}}
	lv := &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "u"}, ActressSources: map[string]string{"A": "u"}, ScraperResults: []*models.ScraperResult{{Source: "dmm", Title: "old"}}}
	assert.Equal(t, map[string]string{"title": "u", "director": "b"}, mergeWriteBackProvenance(fr, lv).FieldSources)
	lv.ScraperResults = []*models.ScraperResult{{Source: "r18dev", Title: "new"}}
	assert.Equal(t, "r18dev", mergeWriteBackProvenance(fr, lv).ScraperResults[0].Source)
	assert.True(t, mergeWriteBackProvenance(&resultstore.ProvenanceData{}, &resultstore.ProvenanceData{}).FieldSources == nil && mergeWriteBackProvenance(nil, nil) == nil && mergeWriteBackProvenance(fr, nil).FieldSources["title"] == "a" && mergeWriteBackProvenance(nil, lv).FieldSources["title"] == "u")

	db := newActressEditTestDB(t)
	repos, ctx := db.Repositories(), context.Background()
	const fp, cid, mid = "/src/pr260.mp4", "pr260-race", "PR260-RACE"
	srcA, tgtA := models.Actress{FirstName: "Src", LastName: "ID", Verified: true, Origin: "scrape"}, models.Actress{FirstName: "Can", LastName: "ID", Verified: true, Origin: "user"}
	require.NoError(t, db.Create(&srcA).Error)
	require.NoError(t, db.Create(&tgtA).Error)
	mv := models.Movie{ContentID: cid, ID: mid, Title: "Persisted"}
	require.NoError(t, db.Create(&mv).Error)
	cr := models.MovieCredit{MovieContentID: cid, ActressID: srcA.ID, CreditedName: "Src ID", Origin: "scrape"}
	require.NoError(t, db.Create(&cr).Error)
	require.NoError(t, db.Model(&mv).Association("Actresses").Replace([]models.Actress{srcA}))
	col := models.CreditCollision{CreditID: cr.ID, MovieContentID: cid, Field: models.CreditFieldCreditedName, ReportedValue: "Src ID", CanonicalValue: "Can ID", Status: models.CollisionStatusOpen, Occurrences: 1}
	require.NoError(t, db.Create(&col).Error)

	old := &models.Movie{ID: mid, ContentID: cid, Title: "Stale", Actresses: []models.Actress{srcA}, Credits: []models.MovieCredit{{MovieContentID: cid, ActressID: srcA.ID, CreditedName: "Src ID", Actress: &srcA}}}
	st := resultstore.New(1, []string{fp})
	st.UpdateFileResult(fp, &resultstore.MovieResult{ResultID: "r", Revision: 1, Status: models.JobStatusCompleted, Movie: old.Clone(), FileMatchInfo: models.FileMatchInfo{Path: fp, MovieID: mid}})
	ent, resCh := make(chan struct{}), make(chan struct{})
	wf := &g1PausedApplyWF{stubApplyWorkflow: stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: old.Clone()}}, entered: ent, resume: resCh}
	in := makeApplyInputs(wf)
	in.Updater, in.MovieRepo = st, repos.MovieRepo
	in.Results[fp] = &resultstore.MovieResult{ResultID: "r", Revision: 1, Status: models.JobStatusCompleted, Movie: old.Clone(), FileMatchInfo: models.FileMatchInfo{Path: fp, MovieID: mid}}
	done := make(chan struct{})
	go func() { NewApplyPhase().Run(ctx, in, ApplyPhaseConfig{Destination: "/out"}); close(done) }()
	<-ent
	_, err := database.NewCollisionService(db).Resolve(ctx, col.ID, models.CollisionResolutionReassign, tgtA.ID)
	require.NoError(t, err)
	close(resCh)
	<-done
	fin, _ := st.GetMovieResult(fp)
	assert.True(t, fin.Revision == 1 && fin.Movie.Actresses[0].ID == srcA.ID)

	fencer := repos.MovieRepo.(database.ApplyPublicationFencer)
	mv2 := models.Movie{ContentID: "fc", ID: "FC", Title: "FC"}
	require.NoError(t, db.Create(&mv2).Error)
	cbErr := errors.New("cb fail")
	require.ErrorIs(t, fencer.WithApplyPublicationFence(ctx, "fc", 0, func(*models.Movie) error { return cbErr }), cbErr)
	cCtx, cancel := context.WithCancel(ctx)
	require.ErrorIs(t, fencer.WithApplyPublicationFence(cCtx, "fc", 0, func(*models.Movie) error { cancel(); return context.Canceled }), context.Canceled)
	wfW := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &mv2}}
	inW := makeApplyInputs(wfW)
	inW.MovieRepo = repos.MovieRepo
	inW.Results["/s/fc.mp4"] = &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/s/fc.mp4", MovieID: mv2.ID}, Status: models.JobStatusCompleted, Movie: &mv2}
	NewApplyPhase().Run(ctx, inW, ApplyPhaseConfig{Destination: "/out", OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}})
	require.Same(t, fencer, wfW.getLastCmd().PublicationFence)
	require.Same(t, fencer, NewBatchJobFactory(nil, nil, nil, nil, BatchJobConfig{}, nil, fencer).(*batchJobFactory).buildJobConfig(BatchJobOptions{}).PublicationFence)
}

func rescrapeLifecycleShim(jobID models.JobID, fs afero.Fs, store resultstore.Store) rescrapeLifecycle {
	return rescrapeLifecycle{
		inputs: rescrapePhaseInputs{Fs: fs, TempDir: "/tmp", JobID: jobID, ResultMap: store},
		lookup: &resultstore.FileLookupResult{FilePath: "/f/a.mp4", OldMovieID: "ORIG-1"},
	}
}

func g2WitnessLifecycle(t *testing.T, movieID string, files map[string]string) (afero.Fs, models.JobID, string, resultstore.Store, rescrapeLifecycle) {
	t.Helper()
	fs, jobID := afero.NewMemMapFs(), models.NewJobID()
	dir := mkPosterDir(t, fs, "/tmp", jobID.String(), files)
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-a", movieID, "")
	return fs, jobID, dir, store, rescrapeLifecycleShim(jobID, fs, store)
}

func TestRescrapeWitnessFencing(t *testing.T) {
	var cfe *EditAdmissionConflictError
	fs, jobID := afero.NewMemMapFs(), models.NewJobID()
	dir := mkPosterDir(t, fs, "/tmp", jobID.String(), map[string]string{".promote-ABC-001.json": "{}", "ABC-001.jpg": "canon"})
	store := resultstore.New(1, []string{"f1.mp4"})
	seedFamilyResult(store, "f1.mp4", "res-1", "ABC-001", "")
	res, err := NewRescrapePhase().Rescrape(context.Background(), rescrapePhaseInputs{
		WF:        &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "ABC-001"}, Status: scrape.StatusCompleted}},
		ResultMap: store, JobID: jobID, Fs: fs, TempDir: "/tmp",
	}, RescrapeCmd{MovieID: "ABC-001", FilePath: "f1.mp4"})
	require.ErrorAs(t, err, &cfe)
	assert.Nil(t, res)
	b, _ := afero.ReadFile(fs, filepath.Join(dir, "ABC-001.jpg"))
	assert.Equal(t, "canon", string(b))

	st2 := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(st2, "/f/a.mp4", "res-1", "CAN-1", "")
	mkPosterDir(t, fs, "/tmp", "JOB-RS", map[string]string{".promote-CAN-1.json": "{}"})
	fam := newMovieFamily(st2, newKeyedMutexRegistry(), fs, "/tmp", "JOB-RS")
	cur, _ := st2.GetMovieResult("/f/a.mp4")
	inc := &resultstore.MovieResult{ResultID: "res-1", Movie: &models.Movie{ID: "INC-1"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "INC-1"}}
	_, err = fam.CommitRescrape("/f/a.mp4", inc, cur.Revision, nil, nil, nil)
	require.ErrorAs(t, err, &cfe)
	seedFamilyResult(st2, "/f/b.mp4", "res-2", "CAN-1", "")
	sib, _ := st2.GetMovieResult("/f/b.mp4")
	before := st2.SnapshotData()
	_, err = fam.CommitRescrape("/f/a.mp4", inc, cur.Revision, map[string]uint64{"/f/b.mp4": sib.Revision}, nil, nil)
	require.ErrorAs(t, err, &cfe)
	require.Equal(t, before, st2.SnapshotData())

	fs3, _, dir3, _, lc3 := g2WitnessLifecycle(t, "ORIG-1", map[string]string{"PI-1.jpg": "canon", "FNC-1.jpg": "witness-era"})
	lc3.lookup.OldMovieID = "PI-1"
	fenceErr := &EditAdmissionConflictError{Message: "poster PI-1 promote witness unresolved"}
	_, err = withRescrapeStatus(lc3, func(*posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
		return nil, &resultstore.MovieResult{Movie: &models.Movie{ID: "PI-1"}}, fenceErr
	})
	require.ErrorIs(t, err, fenceErr)
	mustStatOK(t, fs3, filepath.Join(dir3, "PI-1.jpg"))

	parked := parkCanonicalPosterPair(fs3, dir3, "FNC-1", 0)
	mustWriteFile(t, fs3, filepath.Join(dir3, "FNC-1.jpg"), "gen-bytes")
	_, err = withRescrapeStatus(lc3, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
		tx.parked = parked
		return nil, &resultstore.MovieResult{Movie: &models.Movie{ID: "FNC-1"}}, &EditAdmissionConflictError{Message: "poster FNC-1 promote witness unresolved"}
	})
	require.Error(t, err)
	b, _ = afero.ReadFile(fs3, filepath.Join(dir3, "FNC-1.jpg"))
	assert.Equal(t, "gen-bytes", string(b))
	mustStatOK(t, fs3, parked.cropBak)
}

func TestWithRescrapeStatus_CloseoutArbitration(t *testing.T) {
	t.Run("err-path, orphans, failed-gen, unreadable canon, unusual status", func(t *testing.T) {
		fs, jobID, dir, _, lc := g2WitnessLifecycle(t, "ORIG-1", map[string]string{"NEW-77.jpg": "ours", "REF-1.jpg": "orig-bytes"})
		_, err := withRescrapeStatus(lc, func(*posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			return nil, &resultstore.MovieResult{Movie: &models.Movie{ID: "NEW-77"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, errors.New("net")
		})
		require.Error(t, err)
		mustNotExist(t, fs, filepath.Join(dir, "NEW-77.jpg"))

		_, err = withRescrapeStatus(lc, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.preExistedPair, tx.parked = true, parkCanonicalPosterPair(fs, dir, "REF-1", 0)
			mustWriteFile(t, fs, filepath.Join(dir, "REF-1.jpg"), "loser-bytes")
			tx.genSHA = map[string]string{"REF-1.jpg": poster.SHA256Hex([]byte("loser-bytes"))}
			return nil, &resultstore.MovieResult{Movie: &models.Movie{ID: "REF-1"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, errors.New("cancel")
		})
		require.Error(t, err)
		b, _ := afero.ReadFile(fs, filepath.Join(dir, "REF-1.jpg"))
		assert.Equal(t, "orig-bytes", string(b))

		fsO, jidO, dirO, _, lcO := g2WitnessLifecycle(t, "NEW-9", map[string]string{"OLD-9-full.jpg": "x", "OLD-9.jpg": "sibling-live", "OLD-9.jpg.rsbak.a1.b2": "parked"})
		lcO.lookup.OldMovieID = "OLD-9"
		out, mr := &RescrapeResult{Status: models.RescrapeStatusSuccess, OrphanedMovieIDs: []string{"OLD-9"}}, &resultstore.MovieResult{Movie: &models.Movie{ID: "NEW-9"}}
		_, _ = withRescrapeStatus(lcO, func(*posterTx) (*RescrapeResult, *resultstore.MovieResult, error) { return out, mr, nil })
		mustStatOK(t, fsO, filepath.Join(dirO, "OLD-9.jpg"))
		require.NoError(t, fsO.Remove(filepath.Join(dirO, "OLD-9.jpg.rsbak.a1.b2")))
		_, _ = withRescrapeStatus(lcO, func(*posterTx) (*RescrapeResult, *resultstore.MovieResult, error) { return out, mr, nil })
		mustNotExist(t, fsO, filepath.Join(dirO, "OLD-9.jpg"))

		mustWriteFile(t, fsO, filepath.Join(dirO, "OLD-9-full.jpg"), "x")
		st2 := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
		seedFamilyResult(st2, "/f/a.mp4", "res-a", "NEW-9", "")
		seedFamilyResult(st2, "/f/b.mp4", "res-b", "OLD-9", "")
		lc2 := rescrapeLifecycleShim(jidO, fsO, st2)
		lc2.lookup.OldMovieID = "NEW-9"
		_, _ = withRescrapeStatus(lc2, func(*posterTx) (*RescrapeResult, *resultstore.MovieResult, error) { return out, mr, nil })
		mustStatOK(t, fsO, filepath.Join(dirO, "OLD-9-full.jpg"))
		lcErr := lcO
		lcErr.inputs.Fs = newOpenFailExactFS(fsO, dirO, errors.New("open wedged"))
		_, _ = withRescrapeStatus(lcErr, func(*posterTx) (*RescrapeResult, *resultstore.MovieResult, error) { return out, mr, nil })
		mustStatOK(t, fsO, filepath.Join(dirO, "OLD-9-full.jpg"))

		fsR, _, dirR, _, lcR := g2WitnessLifecycle(t, "RF-1", map[string]string{"RF-1.jpg": "committed-orig", "UPI-1.jpg": "pre-op", "PEND-1.jpg": "pre-op"})
		p1 := parkCanonicalPosterPair(fsR, dirR, "RF-1", 0)
		genErr := "download wedged"
		_, _ = withRescrapeStatus(lcR, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.parked, tx.preExistedPair = p1, true
			return &RescrapeResult{Status: models.RescrapeStatusSuccess}, &resultstore.MovieResult{Movie: &models.Movie{ID: "RF-1"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true, PosterError: &genErr}}, nil
		})
		b, _ = afero.ReadFile(fsR, filepath.Join(dirR, "RF-1.jpg"))
		assert.Equal(t, "committed-orig", string(b))

		p2 := parkCanonicalPosterPair(fsR, dirR, "RF-1", 0)
		mustWriteFile(t, fsR, filepath.Join(dirR, "RF-1.jpg"), "fresh-bytes")
		_, _ = withRescrapeStatus(lcR, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.parked, tx.preExistedPair = p2, true
			return &RescrapeResult{Status: models.RescrapeStatusSuccess}, &resultstore.MovieResult{Movie: &models.Movie{ID: "RF-1"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, nil
		})
		b, _ = afero.ReadFile(fsR, filepath.Join(dirR, "RF-1.jpg"))
		assert.Equal(t, "fresh-bytes", string(b))

		pUpi := parkCanonicalPosterPair(fsR, dirR, "UPI-1", 0)
		mustWriteFile(t, fsR, filepath.Join(dirR, "UPI-1.jpg"), "ours-gen")
		lcW := lcR
		lcW.inputs.Fs = newOpenFailSuffixFS(fsR, "UPI-1.jpg", "read wedged")
		_, _ = withRescrapeStatus(lcW, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.parked, tx.preExistedPair, tx.genSHA = pUpi, true, map[string]string{"UPI-1.jpg": poster.SHA256Hex([]byte("ours-gen"))}
			return &RescrapeResult{Status: models.RescrapeStatusConflict}, &resultstore.MovieResult{Movie: &models.Movie{ID: "UPI-1"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, nil
		})
		mustStatOK(t, fsR, pUpi.cropBak)

		pPend := parkCanonicalPosterPair(fsR, dirR, "PEND-1", 0)
		mustWriteFile(t, fsR, filepath.Join(dirR, "PEND-1.jpg"), "gen-bytes")
		_, _ = withRescrapeStatus(lcR, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.parked = pPend
			return &RescrapeResult{Status: "pending"}, &resultstore.MovieResult{Movie: &models.Movie{ID: "PEND-1"}}, nil
		})
		b, _ = afero.ReadFile(fsR, filepath.Join(dirR, "PEND-1.jpg"))
		assert.Equal(t, "pre-op", string(b))
		_ = jobID
	})

	t.Run("fingerprint-gated own-leg delete, vanished leg, remove-fail", func(t *testing.T) {
		fs, _, dir, _, lc := g2WitnessLifecycle(t, "ORIG-1", map[string]string{"GATE-1-full.jpg": "our-full", "SWPD-9-full.jpg": "mine-full"})
		mineSHA := poster.SHA256Hex([]byte("our-full"))
		_, _ = withRescrapeStatus(lc, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.genSHA = map[string]string{"GATE-1-full.jpg": mineSHA}
			return &RescrapeResult{Status: models.RescrapeStatusConflict}, &resultstore.MovieResult{Movie: &models.Movie{ID: "GATE-1"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, nil
		})
		mustNotExist(t, fs, filepath.Join(dir, "GATE-1-full.jpg"))

		mustWriteFile(t, fs, filepath.Join(dir, "GATE-1-full.jpg"), "sibling-full")
		_, _ = withRescrapeStatus(lc, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.genSHA = map[string]string{"GATE-1-full.jpg": mineSHA}
			return &RescrapeResult{Status: models.RescrapeStatusConflict}, &resultstore.MovieResult{Movie: &models.Movie{ID: "GATE-1"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, nil
		})
		b, _ := afero.ReadFile(fs, filepath.Join(dir, "GATE-1-full.jpg"))
		assert.Equal(t, "sibling-full", string(b))

		_, _ = withRescrapeStatus(lc, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.genSHA = map[string]string{"SWPR-9.jpg": "deadbeef"}
			return &RescrapeResult{Status: models.RescrapeStatusConflict}, &resultstore.MovieResult{Movie: &models.Movie{ID: "SWPR-9"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, nil
		})

		lcRm := lc
		lcRm.inputs.Fs = newRemoveFailSuffixFS(fs, "-full.jpg", "remove blocked")
		_, _ = withRescrapeStatus(lcRm, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.genSHA = map[string]string{"SWPD-9-full.jpg": poster.SHA256Hex([]byte("mine-full"))}
			return &RescrapeResult{Status: models.RescrapeStatusConflict}, &resultstore.MovieResult{Movie: &models.Movie{ID: "SWPD-9"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, nil
		})
		mustStatOK(t, fs, filepath.Join(dir, "SWPD-9-full.jpg"))
	})
}

func TestRescrapeMarkersFencesAndOrphanPaths(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := mkPosterDir(t, fs, "/tmp", "JIF", nil)
	b := parkCanonicalPosterPair(fs, dir, "PI-4", 0)
	hit, err := poster.HasParkedRescrapeConflict(fs, dir, "PI-4")
	require.NoError(t, err)
	assert.True(t, hit)
	b.restore(nil)
	mustNotExist(t, fs, b.markerPath)

	b2 := parkCanonicalPosterPair(fs, dir, "PI-5", 0)
	assert.GreaterOrEqual(t, (&TempDirCleaner{fs: fs, tempDir: "/tmp"}).reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir), 1)
	mustNotExist(t, fs, b2.markerPath)

	wfs, wdir := witnessFixture(t)
	mustWriteFile(t, wfs, filepath.Join(wdir, ".inflight-PI-W.a1.b2"), "{}")
	assert.Equal(t, 0, (&TempDirCleaner{fs: newRemoveFailAllFS(wfs, "rm fail"), tempDir: "/tmp"}).reconcileParkedPosterBackups(context.Background(), "JOB-W1", wdir))

	mkPosterDir(t, fs, "/tmp", "JIF-X", map[string]string{".inflight-PI-1.abc123.df": "{}"})
	mkPosterDir(t, fs, "/tmp", "JOB-PK", map[string]string{"PI-1.jpg.rsbak.a1.b2": "parked"})
	jpf := mkPosterDir(t, fs, "/tmp", "JPF", map[string]string{".promote-abx-1.json": `{"poster_id":"abx-1","url":"https://x","result_id":"res-1"}`, ".promote-abx-2.json": `{}`})
	mkPosterDir(t, fs, "/tmp", "JPA", map[string]string{".promote-abx-8.json": `{"poster_id":"abx-8","url":"https://x","result_id":"res-1"}`})

	var cfe *EditAdmissionConflictError
	require.ErrorAs(t, posterWitnessConflict(fs, "/tmp", "JIF-X", "PI-1"), &cfe)
	require.ErrorAs(t, posterWitnessConflict(fs, "/tmp", "JOB-PK", "PI-1"), &cfe)
	require.NoError(t, posterWitnessConflict(fs, "/tmp", "JOB-PK", "OTHER-1"))
	require.ErrorAs(t, posterWitnessConflictCore(fs, "/tmp", "JPA", "ABX-8"), &cfe)
	for _, tc := range []struct {
		dir, id string
		want    bool
	}{{jpf, "ABX-1", true}, {jpf, "ABX-2", true}, {jpf, "ZZZ-9", false}, {"/tmp/posters/NOPE", "ABX-1", false}} {
		h, e := poster.HasPendingPromoteWitness(fs, tc.dir, tc.id)
		require.NoError(t, e)
		assert.Equal(t, tc.want, h)
	}
	assert.Len(t, OrphanedPosterPaths([]string{"../victim", "safe-1", "with/slash"}, "NEW-1", "/tmp", models.NewJobID(), nil), 2)
	assert.Empty(t, OrphanedPosterPaths([]string{"sAmE"}, "SAME", "/tmp", models.NewJobID(), nil))
}

type g2FlipErrCtx struct {
	context.Context
	errs, when int64
	err        error
}

func (c *g2FlipErrCtx) Err() error {
	if atomic.AddInt64(&c.errs, 1) >= c.when {
		return c.err
	}
	return c.Context.Err()
}

func TestRescrapePosterBackupTeardownAndParkGuards(t *testing.T) {
	fs, jobID := afero.NewMemMapFs(), models.NewJobID()
	pdir := mkPosterDir(t, fs, "/tmp", jobID.String(), nil)
	st := resultstore.New(1, []string{"f1.mp4"})
	seedFamilyResult(st, "f1.mp4", "res-1", "GEN-9", "")
	_, err := NewRescrapePhase().Rescrape(context.Background(), rescrapePhaseInputs{
		WF:        &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "GEN-9"}, Status: scrape.StatusCompleted}},
		ResultMap: st, JobID: jobID, Fs: fs, TempDir: "/tmp",
		PosterGen: funcPosterGen{fn: func(context.Context, string, *models.Movie) error {
			mustWriteFile(t, fs, filepath.Join(pdir, "GEN-9-full.jpg"), "gen-full")
			mustWriteFile(t, fs, filepath.Join(pdir, "GEN-9.jpg"), "gen-crop")
			return nil
		}},
	}, RescrapeCmd{MovieID: "GEN-9", FilePath: "f1.mp4"})
	require.NoError(t, err)
	mustStatOK(t, fs, filepath.Join(pdir, "GEN-9.jpg"))

	_, err = NewRescrapePhase().Rescrape(&g2FlipErrCtx{Context: context.Background(), when: 2, err: context.Canceled}, rescrapePhaseInputs{
		WF:        &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "CX-9"}, Status: scrape.StatusCompleted}},
		ResultMap: st, JobID: jobID, Fs: fs, TempDir: "/tmp",
		PosterGen: funcPosterGen{fn: func(context.Context, string, *models.Movie) error {
			mustWriteFile(t, fs, filepath.Join(pdir, "CX-9-full.jpg"), "cf")
			return nil
		}},
	}, RescrapeCmd{MovieID: "CX-9", FilePath: "f1.mp4"})
	require.ErrorIs(t, err, context.Canceled)

	mustWriteFile(t, fs, filepath.Join(pdir, "FPR-1-full.jpg"), "committed-full")
	mustWriteFile(t, fs, filepath.Join(pdir, "FPR-1.jpg"), "committed-crop")
	_, err = NewRescrapePhase().Rescrape(context.Background(), rescrapePhaseInputs{
		WF:        &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "FPR-1"}, Status: scrape.StatusCompleted}},
		ResultMap: st, JobID: jobID, Fs: newOpenFailSuffixFS(fs, "FPR-1.jpg", "read wedged"), TempDir: "/tmp",
		PosterGen: funcPosterGen{fn: func(context.Context, string, *models.Movie) error {
			mustWriteFile(t, fs, filepath.Join(pdir, "FPR-1-full.jpg"), "gen-full")
			mustWriteFile(t, fs, filepath.Join(pdir, "FPR-1.jpg"), "gen-crop")
			return nil
		}},
	}, RescrapeCmd{MovieID: "FPR-1", FilePath: "f1.mp4"})
	require.ErrorContains(t, err, "poster fingerprint capture")
	c, _ := afero.ReadFile(fs, filepath.Join(pdir, "FPR-1.jpg"))
	assert.Equal(t, "committed-crop", string(c))

	base, jid2, dir2, st2, _ := g2WitnessLifecycle(t, "ORIG-C", map[string]string{"CT-1-full.jpg": "cf", "CT-1.jpg": "cc"})
	b := parkCanonicalPosterPair(base, dir2, "CT-1", 3)
	wedge := newCreateWedgeFS(base, ".commit-")
	b.fs = wedge
	var teardown func()
	lc := rescrapeLifecycleShim(jid2, wedge, st2)
	lc.inputs.onPosterTeardown = func(fn func()) { teardown = fn }
	_, err = withRescrapeStatus(lc, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
		tx.parked = b
		return &RescrapeResult{Status: models.RescrapeStatusSuccess}, &resultstore.MovieResult{Movie: &models.Movie{ID: "CT-1"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, nil
	})
	require.NoError(t, err)
	teardown()
	mustNotExist(t, base, filepath.Join(dir2, "CT-1.jpg.rsbak."+b.nonce))

	teardown = nil
	_, _ = withRescrapeStatus(lc, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
		tx.parked = &rescrapePosterBackup{}
		return &RescrapeResult{Status: models.RescrapeStatusSuccess}, &resultstore.MovieResult{Movie: &models.Movie{ID: "LG-1"}}, nil
	})
	assert.Nil(t, teardown)

	reg := newKeyedMutexRegistry()
	pst := resultstore.New(1, []string{"f1.mp4"})
	seedFamilyResult(pst, "f1.mp4", "res-1", "PAN-1", "")
	memFS, jidP := afero.NewMemMapFs(), models.NewJobID()
	assert.Panics(t, func() {
		_, _ = NewRescrapePhase().Rescrape(context.Background(), rescrapePhaseInputs{
			WF:        &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "PAN-1"}, Status: scrape.StatusCompleted}},
			ResultMap: pst, JobID: jidP, Family: newMovieFamily(pst, reg, memFS, "/tmp", jidP.String()), Fs: memFS, TempDir: "/tmp",
			PosterGen: funcPosterGen{fn: func(context.Context, string, *models.Movie) error { panic("boom") }},
		}, RescrapeCmd{MovieID: "PAN-1", FilePath: "f1.mp4"})
	})
	done := make(chan struct{})
	go func() { rel := reg.Acquire("PAN-1"); rel(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("key leaked")
	}

	jdw := mkPosterDir(t, base, "/tmp", "JDW", map[string]string{"CV-9.jpg": "winner", "CV-9.jpg.rsbak.a1.b2": "preop"})
	(&rescrapePosterBackup{fs: newRemoveFailAllFS(base, "rm"), full: filepath.Join(jdw, "CV-9-full.jpg"), crop: filepath.Join(jdw, "CV-9.jpg"), cropBak: filepath.Join(jdw, "CV-9.jpg.rsbak.a1.b2"), hadCrop: true}).restore(func(string) (bool, bool) { return false, false })
	mustStatOK(t, base, filepath.Join(jdw, "CV-9.jpg.rsbak.a1.b2"))

	jsc := mkPosterDir(t, base, "/tmp", "J-SC", nil)
	bSC := parkCanonicalPosterPair(base, jsc, "SC-1", 2)
	mustWriteFile(t, base, bSC.commitPath, `{"poster_id":"SC-1","crop_sha":"x"}`)
	bSC.fs = newOpenFailExactFS(base, jsc, errors.New("wedged"))
	bSC.discard()
	mustStatOK(t, base, bSC.commitPath)

	jret := mkPosterDir(t, base, "/tmp", "J-RET", map[string]string{"RET-1.jpg.rsbak.a9.c9": "rival"})
	bRet := parkCanonicalPosterPair(base, jret, "RET-1", 3)
	mustWriteFile(t, base, bRet.commitPath, `{"poster_id":"RET-1"}`)
	bRet.discard()
	mustStatOK(t, base, bRet.commitPath)
	require.NoError(t, base.Remove(filepath.Join(jret, "RET-1.jpg.rsbak.a9.c9")))
	bRet.discard()
	mustNotExist(t, base, bRet.commitPath)

	jmo := mkPosterDir(t, base, "/tmp", "J-MO", map[string]string{".inflight-MO-1.a1.b2": ""})
	mp := filepath.Join(jmo, ".inflight-MO-1.a1.b2")
	(&rescrapePosterBackup{fs: base, markerPath: mp}).discard()
	(&rescrapePosterBackup{fs: base, commitPath: filepath.Join(jmo, ".commit-MO-1.a1.b2"), markerPath: mp}).discard()
	(&rescrapePosterBackup{fs: base}).discard()
	(&rescrapePosterBackup{fs: base, markerPath: "/t/marker"}).restore(nil)

	jdw2 := mkPosterDir(t, base, "/tmp", "J-DW", nil)
	bDW := parkCanonicalPosterPair(base, jdw2, "DW-1", 2)
	mustWriteFile(t, base, bDW.commitPath, `{"poster_id":"DW-1"}`)
	mustWriteFile(t, base, bDW.fullBak, "f")
	mustWriteFile(t, base, bDW.cropBak, "c")
	bDW.fs = newRemoveFailExactOrSuffixFS(base, filepath.ToSlash(bDW.fullBak), "rm")
	bDW.discard()
	mustStatOK(t, base, bDW.markerPath)

	parkCanonicalPosterPair(nil, "/x", "A-1", 0).restore(nil)
	parkCanonicalPosterPair(nil, "/x", "A-1", 0).discard()
	parkCanonicalPosterPair(base, "", "", 0).restore(nil)
	parkCanonicalPosterPair(base, "", "", 0).discard()
	require.ErrorContains(t, parkCanonicalPosterPair(newCreateWedgeFS(base, ".inflight-"), mkPosterDir(t, base, "/tmp", "JM", nil), "MK-1", 0).parkErr, "in-flight marker write")
	require.ErrorContains(t, parkCanonicalPosterPair(&hookFS{Fs: base, mkdirAll: func(afero.Fs, string, os.FileMode) error { return errors.New("mk") }}, "/tmp/posters/JMD", "MK-2", 0).parkErr, "poster backup dir")
	bStat := parkCanonicalPosterPair(newStatFailSuffixFS(base, "PA-9-full.jpg", os.ErrPermission), mkPosterDir(t, base, "/tmp", "J1", nil), "PA-9", 0)
	assert.True(t, bStat.hadFull && bStat.parkErr != nil)
	j2 := mkPosterDir(t, base, "/tmp", "J2", map[string]string{"PA-9-full.jpg": "f", "PA-9.jpg": "c"})
	bRn := parkCanonicalPosterPair(newSeqRenameFailFS(base, map[int]bool{1: true}), j2, "PA-9", 0)
	assert.True(t, !bRn.hadFull && bRn.hadCrop)
	(&rescrapePosterBackup{fs: base, full: filepath.Join(j2, "ZZ-1-full.jpg"), crop: filepath.Join(j2, "ZZ-1.jpg"), hadFull: true}).restore(nil)
	bPark := parkCanonicalPosterPair(base, mkPosterDir(t, base, "/tmp", "J3", map[string]string{"PA-9-full.jpg": "live"}), "PA-9", 0)
	bPark.fs = newSeqRenameFailFS(base, map[int]bool{1: true})
	bPark.restore(nil)
	mustStatOK(t, base, bPark.fullBak)
	bDisc := parkCanonicalPosterPair(base, mkPosterDir(t, base, "/tmp", "J4", map[string]string{"PA-9.jpg": "c"}), "PA-9", 0)
	bDisc.discard()
	mustNotExist(t, base, bDisc.cropBak)
	j5 := mkPosterDir(t, base, "/tmp", "J5", map[string]string{"PA-9.jpg": "first"})
	b1 := parkCanonicalPosterPair(base, j5, "PA-9", 0)
	mustWriteFile(t, base, filepath.Join(j5, "PA-9.jpg"), "second")
	b2 := parkCanonicalPosterPair(base, j5, "PA-9", 0)
	assert.NotEqual(t, b1.cropBak, b2.cropBak)
	b1.restore(nil)
	g1, _ := afero.ReadFile(base, filepath.Join(j5, "PA-9.jpg"))
	assert.Equal(t, "first", string(g1))
}

type g2NilEntryAccessor struct{ resultstore.Store }

func (n g2NilEntryAccessor) SnapshotData() resultstore.ResultSnapshot {
	sd := n.Store.SnapshotData()
	sd.Results["/f/nil.mp4"] = nil
	return sd
}

func TestOwnershipAndUsagePredicates(t *testing.T) {
	assert.False(t, anyResultUsesMovieID(nil, "X-1") || anyResultUsesMovieID(resultstore.New(0, nil), ""))
	st := resultstore.New(1, []string{"/f/x.mp4"})
	st.UpdateFileResult("/f/x.mp4", &resultstore.MovieResult{ResultID: "res-x", Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "/f/x.mp4", MovieID: "AL-1"}})
	assert.True(t, anyResultUsesMovieID(st, "AL-1") && !anyResultUsesMovieID(st, "UNRELATED-1"))
	st2 := resultstore.New(1, []string{"/f/x.mp4"})
	seedFamilyResult(st2, "/f/x.mp4", "res-x", "PI-1", "")
	assert.True(t, anyResultUsesMovieID(g2NilEntryAccessor{st2}, "PI-1") && !anyResultUsesMovieID(g2NilEntryAccessor{st2}, "OTHER-1"))

	fs, jobID := afero.NewMemMapFs(), models.NewJobID()
	mk := func(ids ...string) rescrapePhaseInputs {
		paths := make([]string, len(ids))
		for i := range ids {
			paths[i] = fmt.Sprintf("/f/%d.mp4", i)
		}
		s := resultstore.New(len(ids), paths)
		for i, id := range ids {
			seedFamilyResult(s, paths[i], fmt.Sprintf("res-%d", i), id, "")
		}
		return rescrapePhaseInputs{Fs: fs, TempDir: "/tmp", JobID: jobID, ResultMap: s}
	}
	mr := func(id string) *resultstore.MovieResult {
		return &resultstore.MovieResult{Movie: &models.Movie{ID: id}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}
	}
	assert.False(t, newPosterTx(mk("PI-1", "OTHER-9"), nil).ownsPosterLegs(mr("PI-1"), "PI-1"))
	assert.False(t, newPosterTx(mk("ORIG-1", "PI-2"), nil).ownsPosterLegs(mr("PI-2"), "PI-2"))
	free := mk("ORIG-1", "OTHER-9")
	assert.True(t, newPosterTx(free, nil).ownsPosterLegs(mr("NEW-77"), "NEW-77"))
	genErr := "wedged"
	bad := mr("NEW-77")
	bad.PosterError = &genErr
	assert.False(t, newPosterTx(free, nil).ownsPosterLegs(bad, "NEW-77"))
	pre := newPosterTx(free, nil)
	pre.preExistedPair = true
	assert.False(t, pre.ownsPosterLegs(mr("NEW-77"), "NEW-77"))
	assert.False(t, newPosterTx(free, nil).ownsPosterLegs(mr("NEW-77"), "") || (*posterTx)(nil).ownsPosterLegs(mr("NEW-77"), "NEW-77") || newPosterTx(free, nil).ownsPosterLegs(nil, "NEW-77") || newPosterTx(free, nil).ownsPosterLegs(&resultstore.MovieResult{}, "NEW-77"))
}

func witnessFixture(t *testing.T) (afero.Fs, string) {
	t.Helper()
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-W1"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	return fs, dir
}

func jobRowWithResult(t *testing.T, path, resID, movieID string, rev uint64, poster models.PosterState) *models.Job {
	t.Helper()
	p, err := json.Marshal(map[string]*resultstore.MovieResult{
		path: {ResultID: resID, Revision: rev, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: movieID, Poster: poster}, FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movieID}},
	})
	require.NoError(t, err)
	return &models.Job{Results: string(p)}
}

func witnessJobRowRev(t *testing.T, movieID string, rev uint64) *models.Job {
	return jobRowWithResult(t, "/f/a.mp4", "res-1", movieID, rev, models.PosterState{})
}

func witnessJobRowPosterRev(t *testing.T, posterURL string, rev uint64) *models.Job {
	return jobRowWithResult(t, "/f/a.mp4", "res-1", "PI-1", rev, models.PosterState{PosterURL: posterURL})
}

func g2JSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func g2CorruptRow(t *testing.T, jobID string) *models.Job {
	t.Helper()
	j, err := jobpersist.Encode(jobpersist.Snapshot{ID: jobID, Status: models.JobStatusCompleted, Files: []string{"/f/a.mp4"}})
	require.NoError(t, err)
	j.Results = `{"domain": {"/f/a.mp4": {`
	return j
}

func g2EvictRow(t *testing.T, id, url string) *models.Job {
	return jobRowWithResult(t, "/f/ev.mp4", "res-ev", id, 0, models.PosterState{PosterURL: url})
}

func TestReconcileRekeyWitnesses_Matrix(t *testing.T) {
	ctx := context.Background()
	n0, _ := (&TempDirCleaner{}).ReconcileRekeyWitnesses(ctx)
	assert.Equal(t, 0, n0)
	n1, _ := (&TempDirCleaner{fs: afero.NewMemMapFs()}).ReconcileRekeyWitnesses(ctx)
	assert.Equal(t, 0, n1)

	sibRow := &models.Job{Results: g2JSON(map[string]*resultstore.MovieResult{
		"/f/a.mp4": {ResultID: "res-a", Revision: 0, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "abc-123"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "abc-123"}},
		"/f/b.mp4": {ResultID: "res-b", Revision: 5, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ABC-123"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "ABC-123"}},
	})}
	nilRow := &models.Job{Results: g2JSON(map[string]*resultstore.MovieResult{
		"/f/nilrow.mp4":   nil,
		"/f/nilmovie.mp4": {ResultID: "res-n", Revision: 3, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "/f/nilmovie.mp4"}},
	})}
	pinEnv, err := jobpersist.Encode(jobpersist.Snapshot{ID: "JOB-W1", Status: models.JobStatusCompleted, Files: []string{"/f/a.mp4"}, Results: map[string]*resultstore.MovieResult{
		"/f/a.mp4": {ResultID: "res-a", Revision: 1, Movie: &models.Movie{ID: "NEW-9"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "NEW-9"}},
		"/f/b.mp4": {ResultID: "res-b", Revision: 0, Movie: &models.Movie{ID: "OLD-9"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "OLD-9"}},
	}})
	require.NoError(t, err)

	for _, tc := range []struct {
		name      string
		files     map[string]string
		row       *models.Job
		rowErr    error
		wrap      func(afero.Fs) afero.Fs
		wantN     int
		wantExist []string
		wantGone  []string
	}{
		{"pre-commit reverses", map[string]string{"NEW-9-full.jpg": "full", "NEW-9.jpg": "crop", ".rekey-OLD-9.json": g2JSON(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9"})}, witnessJobRowRev(t, "OLD-9", 0), nil, nil, 2, []string{"OLD-9-full.jpg", "OLD-9.jpg"}, []string{".rekey-OLD-9.json"}},
		{"committed keeps", map[string]string{"NEW-9.jpg": "crop", ".rekey-OLD-9.json": g2JSON(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9"})}, witnessJobRowRev(t, "NEW-9", 1), nil, nil, 0, []string{"NEW-9.jpg"}, []string{".rekey-OLD-9.json"}},
		{"case-only crash reverses", map[string]string{"ABC-123.jpg": "crop", ".rekey-abc-123.json": g2JSON(poster.RekeyWitness{OldID: "abc-123", NewID: "ABC-123"})}, witnessJobRowRev(t, "abc-123", 0), nil, nil, 1, []string{"abc-123.jpg"}, []string{".rekey-abc-123.json"}},
		{"orphaned job untouched", map[string]string{"NEW-9.jpg": "crop", ".rekey-OLD-9.json": g2JSON(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9"})}, nil, database.ErrNotFound, nil, 0, []string{".rekey-OLD-9.json"}, nil},
		{"corrupt witness skipped", map[string]string{".rekey-OLD-9.json": "{not json"}, nil, nil, nil, 0, []string{".rekey-OLD-9.json"}, nil},
		{"case-folded sibling reverses", map[string]string{"ABC-123.jpg": "new", "ABC-123.jpg.bak": "old", ".rekey-abc-123.json": g2JSON(poster.RekeyWitness{OldID: "abc-123", NewID: "ABC-123"})}, sibRow, nil, nil, 1, []string{"abc-123.jpg"}, []string{".rekey-abc-123.json"}},
		{"reversal failure retains", map[string]string{"NEW-9.jpg": "crop", ".rekey-OLD-9.json": g2JSON(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9"})}, witnessJobRowRev(t, "OLD-9", 0), nil, func(b afero.Fs) afero.Fs { return newRenameFailAllFS(b, "rn") }, 0, []string{".rekey-OLD-9.json"}, nil},
		{"skips nil rows", map[string]string{".rekey-nil.json": g2JSON(poster.RekeyWitness{OldID: "OLD-N", NewID: "NEW-N"})}, nilRow, nil, nil, 0, nil, []string{".rekey-nil.json"}},
		{"pinned result ignores sibling", map[string]string{"NEW-9-full.jpg": "nf", "NEW-9.jpg": "nc", "OLD-9.jpg": "oc", ".rekey-OLD-9.json": g2JSON(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9", ResultID: "res-a"})}, pinEnv, nil, nil, 0, []string{"NEW-9.jpg"}, []string{".rekey-OLD-9.json"}},
		{"decode failure keeps witness", map[string]string{"NEW-9-full.jpg": "f", "NEW-9.jpg": "c", ".rekey-OLD-9.json": g2JSON(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9"})}, g2CorruptRow(t, "JOB-W1"), nil, nil, 0, []string{"NEW-9-full.jpg", ".rekey-OLD-9.json"}, nil},
		{"unsafe rekey ID kept", map[string]string{".rekey-x1.json": g2JSON(poster.RekeyWitness{OldID: "../evil", NewID: "NEW-1"})}, nil, nil, nil, 0, []string{".rekey-x1.json"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs, dir := witnessFixture(t)
			for k, v := range tc.files {
				mustWriteFile(t, fs, filepath.Join(dir, k), v)
			}
			useFS := fs
			if tc.wrap != nil {
				useFS = tc.wrap(fs)
			}
			var repo database.JobRepositoryInterface = g2RepoRow(tc.row, tc.rowErr)
			if tc.name == "corrupt witness skipped" || tc.name == "unsafe rekey ID kept" {
				repo = &hookJobRepo{}
			}
			n, rerr := (&TempDirCleaner{fs: useFS, tempDir: "/tmp", jobRepo: repo}).ReconcileRekeyWitnesses(ctx)
			require.NoError(t, rerr)
			assert.Equal(t, tc.wantN, n)
			for _, p := range tc.wantExist {
				mustStatOK(t, fs, filepath.Join(dir, p))
			}
			for _, p := range tc.wantGone {
				mustNotExist(t, fs, filepath.Join(dir, p))
			}
		})
	}

	t.Run("NewJobStore reconciles witnesses at startup and clean rekey sweeps witness", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		dir := mkPosterDir(t, fs, "/tmp", "JOB-W2", map[string]string{"NEW-22.jpg": "crop", ".rekey-OLD-22.json": g2JSON(poster.RekeyWitness{OldID: "OLD-22", NewID: "NEW-22"})})
		require.NotNil(t, NewJobStore(g2RepoRow(witnessJobRowRev(t, "OLD-22", 0), nil), nil, nil, "/tmp", nil, fs))
		mustStatOK(t, fs, filepath.Join(dir, "OLD-22.jpg"))
		mustNotExist(t, fs, filepath.Join(dir, ".rekey-OLD-22.json"))

		st, fs2, dir2 := familyRelocationSetup(t)
		pe := newEditorForStore(st)
		pe.attachEnv(&posterEditEnv{fs: fs2, tempDir: "/tmp", jobID: "JOB-9"})
		require.NoError(t, (&LockedMovieOps{pe: pe, movieID: "SSNI-R1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}))
		mustNotExist(t, fs2, filepath.Join(dir2, ".rekey-SSNI-R1.json"))
	})
}

func TestPosterWitnessFences_Matrix(t *testing.T) {
	ctx := context.Background()
	var cfe *EditAdmissionConflictError

	assert.NoError(t, posterWitnessFence(nil, "SSNI-R1"))
	assert.NoError(t, posterWitnessFence(&posterEditEnv{}, "SSNI-R1"))
	assert.NoError(t, posterWitnessFence(&posterEditEnv{fs: afero.NewMemMapFs(), tempDir: "/tmp", jobID: "J"}, ""))

	for _, tc := range []struct {
		name    string
		movieID string
		wFile   string
		wBody   string
		call    func(*LockedMovieOps) error
		wantSub string
	}{
		{"unresolved rekey fences rekey", "SSNI-R1", ".rekey-SSNI-R1.json", g2JSON(poster.RekeyWitness{OldID: "SSNI-R1", NewID: "SSNI-OLD-NEW"}), func(m *LockedMovieOps) error { return m.UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-NEW2"}) }, ""},
		{"unresolved rekey fences same-ID", "SSNI-R1", ".rekey-SSNI-R1.json", g2JSON(poster.RekeyWitness{OldID: "SSNI-R1", NewID: "SSNI-OLD-NEW"}), func(m *LockedMovieOps) error { return m.UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-R1"}) }, ""},
		{"escaped promote fences rekey", "AB 12", ".promote-AB%2012.json", "{}", func(m *LockedMovieOps) error { return m.UpdateMovieFamily(ctx, &models.Movie{ID: "AB 13"}) }, "promote witness unresolved"},
		{"promote fences whole patch", "SSNI-R1", ".promote-SSNI-R1.json", "{}", func(m *LockedMovieOps) error {
			return m.UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-R1", Title: "r"})
		}, "promote witness unresolved"},
		{"crop fences whole patch", "SSNI-R1", ".crop-SSNI-R1.crop-1.json", `{"poster_id":"SSNI-R1"}`, func(m *LockedMovieOps) error {
			return m.UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-R1", Title: "r"})
		}, "crop witness unresolved"},
		{"promote fences field override", "SSNI-R1", ".promote-SSNI-R1.json", "{}", func(m *LockedMovieOps) error { _, _, e := m.ApplyFieldOverride(ctx, "res-1", "title", "dmm"); return e }, "promote witness unresolved"},
		{"crop fences field override", "SSNI-R1", ".crop-SSNI-R1.crop-9.json", `{"poster_id":"SSNI-R1"}`, func(m *LockedMovieOps) error { _, _, e := m.ApplyFieldOverride(ctx, "res-1", "title", "dmm"); return e }, "crop witness unresolved"},
		{"promote fences single save", "SSNI-R1", ".promote-SSNI-R1.json", "{}", func(m *LockedMovieOps) error {
			return m.updateMovieSingleLocked(ctx, "/f/a.mp4", &models.Movie{ID: "SSNI-R1", Title: "x"})
		}, "promote witness unresolved"},
		{"stored rekey fences single save", "SSNI-R1", ".rekey-OLD-9.json", `{"old_id":"SSNI-R1","new_id":"ELSE-9"}`, func(m *LockedMovieOps) error {
			return m.updateMovieSingleLocked(ctx, "/f/a.mp4", &models.Movie{ID: "SSNI-NEW-9", Title: "x"})
		}, "rekey witness unresolved"},
		{"dest pending witness fences rekey", "SSNI-R1", ".rekey-OTHER-X.json", g2JSON(poster.RekeyWitness{OldID: "OTHER-X", NewID: "SSNI-N9"}), func(m *LockedMovieOps) error { return m.UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}) }, "destination"},
		{"dest parked backup fences rekey", "SSNI-R1", "SSNI-N9.jpg.rsbak.a1.b2", "litter", func(m *LockedMovieOps) error { return m.UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}) }, "in-flight rescrape"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := resultstore.New(1, []string{"/f/a.mp4"})
			seedFamilyResult(st, "/f/a.mp4", "res-1", tc.movieID, "")
			fs := afero.NewMemMapFs()
			mkPosterDir(t, fs, "/tmp", "JOB-9", map[string]string{tc.wFile: tc.wBody})
			pe := newEditorForStore(st)
			pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
			err := tc.call(&LockedMovieOps{pe: pe, movieID: tc.movieID})
			require.ErrorAs(t, err, &cfe)
			if tc.wantSub != "" {
				assert.Contains(t, err.Error(), tc.wantSub)
			}
		})
	}

	t.Run("scan wedges, NewID match, rekey ID edges, park traversal & park failure", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		jxp := mkPosterDir(t, fs, "/tmp", "JXP", nil)
		require.ErrorContains(t, posterWitnessConflict(newOpenFailAfterNFS(fs, jxp, 4), "/tmp", "JXP", "PI-1"), "backup-scan")
		require.NoError(t, posterWitnessConflictCore(newOpenFailAfterNFS(fs, jxp, 4), "/tmp", "JXP", "PI-1"))

		mkPosterDir(t, fs, "/tmp", "JOB-N", map[string]string{".rekey-OLD-7.json": `{"old_id":"OLD-7","new_id":"NEW-7"}`})
		require.ErrorAs(t, posterWitnessConflict(fs, "/tmp", "JOB-N", "NEW-7"), &cfe)
		require.NoError(t, posterWitnessConflict(fs, "/tmp", "JOB-N", "UNRELATED-7"))

		hit, err := poster.HasPendingRekeyWitness(fs, "/no/such/dir", "X-1")
		require.NoError(t, err)
		assert.False(t, hit)
		je := mkPosterDir(t, fs, "/tmp", "JE", map[string]string{".rekey-x.json": "{corrupt"})
		hit, err = poster.HasPendingRekeyWitness(fs, je, "X-1")
		require.NoError(t, err)
		assert.False(t, hit)

		jb := mkPosterDir(t, fs, "/tmp", "JB", nil)
		require.ErrorContains(t, posterWitnessFence(&posterEditEnv{fs: newOpenFailAfterNFS(fs, jb, 2), tempDir: "/tmp", jobID: "JB"}, "PI-1"), "crop witness scan")
		j9 := mkPosterDir(t, fs, "/tmp", "JOB-9", map[string]string{".rekey-SSNI-R1.json": `{"old_id":"SSNI-R1"}`})
		require.ErrorContains(t, posterWitnessFence(&posterEditEnv{fs: newOpenFailSuffixFS(fs, ".rekey-SSNI-R1.json", "open"), tempDir: "/tmp", jobID: "JOB-9"}, "SSNI-R1"), "rekey witness check")

		st := resultstore.New(1, []string{"/f/a.mp4"})
		seedFamilyResult(st, "/f/a.mp4", "res-1", "SSNI-R1", "")
		pe := newEditorForStore(st)
		pe.attachEnv(&posterEditEnv{fs: newOpenFailSuffixFS(fs, "JOB-9", "open"), tempDir: "/tmp", jobID: "JOB-9"})
		require.ErrorContains(t, (&LockedMovieOps{pe: pe, movieID: "SSNI-R1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}), "witness scan")

		jw := mkPosterDir(t, fs, "/tmp", "JOB-W", map[string]string{".rekey-x.json": "{}"})
		pe.attachEnv(&posterEditEnv{fs: newOpenFailSuffixFS(fs, ".rekey-x.json", "open"), tempDir: "/tmp", jobID: "JOB-W"})
		require.ErrorContains(t, (&LockedMovieOps{pe: pe, movieID: "SSNI-R1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}), "witness scan")
		_ = jw

		jdw := mkPosterDir(t, fs, "/tmp", "JOB-DW", map[string]string{".rekey-x.json": `{"old_id":"U1","new_id":"U2"}`})
		pe.attachEnv(&posterEditEnv{fs: newOpenFailAfterNFS(fs, jdw, 5), tempDir: "/tmp", jobID: "JOB-DW"})
		require.ErrorContains(t, (&LockedMovieOps{pe: pe, movieID: "SSNI-R1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}), "destination check")

		_ = j9
		stRel, fsRel, dirRel := familyRelocationSetup(t)
		peRel := newEditorForStore(stRel)
		peRel.attachEnv(&posterEditEnv{fs: newOpenFailAfterNFS(fsRel, dirRel, 6), tempDir: "/tmp", jobID: "JOB-9"})
		require.ErrorContains(t, (&LockedMovieOps{pe: peRel, movieID: "SSNI-R1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}), "backup-scan")

		b := parkCanonicalPosterPair(fs, "/tmp/posters/JOB-X", "../escape", 0)
		assert.False(t, b.hadFull || b.hadCrop)

		pfStore := resultstore.New(1, []string{"/f/a.mp4"})
		seedFamilyResult(pfStore, "/f/a.mp4", "res-1", "PF-9", "")
		pfFS, pfJobID := afero.NewMemMapFs(), models.NewJobID()
		pfDir := mkPosterDir(t, pfFS, "/tmp", pfJobID.String(), map[string]string{"PF-9.jpg": "committed"})
		wedgedPF := newSeqRenameFailFS(pfFS, map[int]bool{1: true})
		_, err = NewRescrapePhase().Rescrape(ctx, rescrapePhaseInputs{
			WF:        &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "PF-9"}, Status: scrape.StatusCompleted}},
			ResultMap: pfStore, JobID: pfJobID, PosterGen: funcPosterGen{}, Fs: wedgedPF, TempDir: "/tmp",
			Family: newMovieFamily(pfStore, lockerFunc(func([]string) func() { return func() {} }), wedgedPF, "/tmp", pfJobID.String()),
		}, RescrapeCmd{MovieID: "PF-9", FilePath: "/f/a.mp4"})
		require.ErrorContains(t, err, "backup park")
		got, _ := afero.ReadFile(pfFS, filepath.Join(pfDir, "PF-9.jpg"))
		assert.Equal(t, "committed", string(got))
	})
}

type g2FamilyGrowLookup struct {
	resultstore.Store
	extraPath   string
	extraResult *resultstore.MovieResult
}

func (l *g2FamilyGrowLookup) FindFilePathsForMovieID(id string) []string {
	return append(l.Store.FindFilePathsForMovieID(id), l.extraPath)
}
func (l *g2FamilyGrowLookup) GetMovieResult(fp string) (*resultstore.MovieResult, error) {
	if fp == l.extraPath {
		return l.extraResult, nil
	}
	return l.Store.GetMovieResult(fp)
}

type g2FamIDClearedLookup struct {
	resultstore.Store
	clearID string
}

func (l g2FamIDClearedLookup) GetFileResultByResultID(id string) (*resultstore.MovieResult, string, bool) {
	r, fp, ok := l.Store.GetFileResultByResultID(id)
	if !ok || r == nil || id != l.clearID {
		return r, fp, ok
	}
	c := r.Clone()
	c.FileMatchInfo.MovieID = ""
	return c, fp, ok
}

func TestFamilyMembershipRekeyPinAndSiblingGuards(t *testing.T) {
	ctx := context.Background()

	t.Run("JobEditor WithEcho, echo fallback, moved family, grown family, ID-less row", func(t *testing.T) {
		st := resultstore.New(1, []string{"/f/a.mp4"})
		seedFamilyResult(st, "/f/a.mp4", "res-1", "JEDO-1", "")
		ed := &BatchJob{results: st, lifecycle: &JobLifecycle{Status: models.JobStatusCompleted, done: make(chan struct{})}, posterEditor: NewPosterEditor(st, nil)}
		rev, fam, err := ed.UpdateMovieFamilyWithEcho(ctx, "JEDO-1", "res-1", &models.Movie{ID: "JEDO-1", Title: "echo"}, FamilySaveOptions{})
		require.NoError(t, err)
		live, _ := st.GetMovieResult("/f/a.mp4")
		assert.Equal(t, live.Revision, *rev)
		assert.Len(t, fam, 1)

		st2 := resultstore.New(1, []string{"/f/e.mp4"})
		seedFamilyResult(st2, "/f/e.mp4", "res-e2", "FALL-2", "")
		pe2 := NewPosterEditor(g2FamIDClearedLookup{Store: st2, clearID: "res-e2"}, nil)
		pe2.attachEnv(&posterEditEnv{fs: afero.NewMemMapFs(), tempDir: "/tmp", jobID: "JOB-F2"})
		r2, f2, err := pe2.UpdateMovieFamilyWithEcho(ctx, "FALL-2", "res-e2", &models.Movie{ID: "FALL-2", Title: "fallback"}, FamilySaveOptions{})
		require.NoError(t, err)
		require.NotNil(t, r2)
		assert.Contains(t, f2, "res-e2")

		var cfe *EditAdmissionConflictError
		fl := &flipFMLookup{Store: flipStore(t), byCall: map[int]string{1: "NEWB-1"}}
		peM := NewPosterEditor(fl, nil)
		peM.attachEnv(&posterEditEnv{fs: afero.NewMemMapFs(), tempDir: "/tmp", jobID: "JOB-MV"})
		require.ErrorAs(t, peM.UpdateMovieFamily(ctx, "PING-1", "res-flip", &models.Movie{ID: "PING-1", Title: "moved"}, FamilySaveOptions{}), &cfe)

		base := flipStore(t)
		cur, _, _ := base.GetFileResultByResultID("res-flip")
		peG := NewPosterEditor(&g2FamilyGrowLookup{Store: base, extraPath: "/f/ghost.mp4", extraResult: &resultstore.MovieResult{ResultID: "res-ghost", Revision: 9, Movie: &models.Movie{ID: "PING-1"}}}, nil)
		peG.attachEnv(&posterEditEnv{fs: afero.NewMemMapFs(), tempDir: "/tmp", jobID: "JOB-GM"})
		require.ErrorAs(t, peG.UpdateMovieFamily(ctx, "PING-1", "res-flip", &models.Movie{ID: "PING-1", Title: "save"}, FamilySaveOptions{ExpectedResultRevisions: map[string]uint64{"res-flip": cur.Revision}}), &cfe)

		baseI := flipStore(t)
		curI, _, _ := baseI.GetFileResultByResultID("res-flip")
		revI := curI.Revision
		peI := NewPosterEditor(&g2FamilyGrowLookup{Store: baseI, extraPath: "/f/idlest.mp4", extraResult: &resultstore.MovieResult{}}, nil)
		peI.attachEnv(&posterEditEnv{fs: afero.NewMemMapFs(), tempDir: "/tmp", jobID: "JOB-IDL"})
		require.NoError(t, peI.UpdateMovieFamily(ctx, "PING-1", "res-flip", &models.Movie{ID: "PING-1", Title: "save"}, FamilySaveOptions{ExpectedResultRevision: &revI}))
	})

	t.Run("rekey pin, sibling co-ownership, zero-legs fail sweeps witness", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			oldID  string
			newID  string
			addBad bool
			wantID string
		}{
			{"skips movieless part", "MIX-9", "MIX-N9", true, "res-ok"},
			{"pins initiating result", "SSNI-R7", "SSNI-N7", false, "res-ok"},
		} {
			st := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
			if tc.addBad {
				st.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{ResultID: "res-bad", Status: models.JobStatusFailed, Revision: 1, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: tc.oldID}})
			}
			seedFamilyResult(st, "/f/b.mp4", tc.wantID, tc.oldID, "")
			cur, _ := st.GetMovieResult("/f/b.mp4")
			base := afero.NewMemMapFs()
			dir := mkPosterDir(t, base, "/tmp", "JOB-PN", map[string]string{tc.oldID + ".jpg": "x"})
			pe := newEditorForStore(st)
			pe.attachEnv(&posterEditEnv{
				fs: newSeqRenameFailFS(base, map[int]bool{3: true}), tempDir: "/tmp", jobID: "JOB-PN",
				committer: NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JOB-PN", newKeyedMutexRegistry()),
				envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
					return &models.Job{}, nil
				},
			})
			require.Error(t, (&LockedMovieOps{pe: pe, movieID: tc.oldID}).UpdateMovieFamily(ctx, &models.Movie{ID: tc.newID}))
			data, err := afero.ReadFile(base, filepath.Join(dir, ".rekey-"+tc.oldID+".json"))
			require.NoError(t, err)
			var w poster.RekeyWitness
			require.NoError(t, json.Unmarshal(data, &w))
			assert.Equal(t, tc.wantID, w.ResultID)
			assert.Equal(t, cur.Revision, w.PrevRevision)
		}

		stSib := resultstore.New(5, []string{"/f/a.mp4", "/f/b.mp4", "/f/c.mp4", "/f/d.mp4", "/f/e.mp4"})
		seedFamilyResult(stSib, "/f/a.mp4", "res-a", "SHAR-1", "")
		stSib.UpdateFileResult("/f/b.mp4", &resultstore.MovieResult{ResultID: "res-b", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "SHAR-1"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "sibling-alias"}})
		stSib.SetFileMatchInfo("/f/b.mp4", models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "sibling-alias"})
		stSib.UpdateFileResult("/f/c.mp4", &resultstore.MovieResult{ResultID: "res-c", Status: models.JobStatusRunning, FileMatchInfo: models.FileMatchInfo{Path: "/f/c.mp4", MovieID: "OTHER-9"}})
		seedFamilyResult(stSib, "/f/d.mp4", "res-d", "UNREL-5", "")
		stSib.UpdateFileResult("/f/e.mp4", &resultstore.MovieResult{ResultID: "res-e", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "SHAR-1"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/e.mp4"}})
		peSib := newEditorForStore(stSib)
		peSib.attachEnv(&posterEditEnv{fs: afero.NewMemMapFs(), tempDir: "/tmp", jobID: "JOB-9"})
		require.ErrorContains(t, (&LockedMovieOps{pe: peSib, movieID: "SHAR-1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "TGT-1"}), "shared with family")

		stZ := resultstore.New(1, []string{"/f/a.mp4"})
		seedFamilyResult(stZ, "/f/a.mp4", "res-1", "SSNI-R1", "")
		fsZ := afero.NewMemMapFs()
		dirZ := mkPosterDir(t, fsZ, "/tmp", "JOB-9", nil)
		peZ := newEditorForStore(stZ)
		peZ.attachEnv(&posterEditEnv{
			fs: fsZ, tempDir: "/tmp", jobID: "JOB-9",
			committer: NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JOB-9", newKeyedMutexRegistry()),
			envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
				return &models.Job{}, nil
			},
		})
		mZ := &LockedMovieOps{pe: peZ, movieID: "SSNI-R1"}
		require.ErrorContains(t, mZ.UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}), "tx wedged")
		mustNotExist(t, fsZ, filepath.Join(dirZ, ".rekey-SSNI-R1.json"))
		require.ErrorContains(t, mZ.UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}), "tx wedged")
	})
}

func TestReconcileEvictWitness_Matrix(t *testing.T) {
	ctx := context.Background()

	t.Run("pending probe, conflict core, write/sweep wedges", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		dir := mkPosterDir(t, fs, "/tmp", "J-PE", nil)
		hit, err := poster.HasPendingEvictWitness(fs, dir, "PE-1")
		require.NoError(t, err)
		assert.False(t, hit)

		mustWriteFile(t, fs, filepath.Join(dir, ".evict-pe-1.json"), g2JSON(poster.EvictWitness{OldID: "pe-1", NewSourceURL: "https://n/y.jpg"}))
		mustWriteFile(t, fs, filepath.Join(dir, ".evict-LG-9.json"), "{}")
		hit, err = poster.HasPendingEvictWitness(fs, dir, "PE-1")
		require.NoError(t, err)
		assert.True(t, hit)
		hit, err = poster.HasPendingEvictWitness(fs, dir, "OTH-9")
		require.NoError(t, err)
		assert.False(t, hit)
		hit, err = poster.HasPendingEvictWitness(fs, dir, "LG-9")
		require.NoError(t, err)
		assert.True(t, hit)

		_, err = poster.HasPendingEvictWitness(newOpenFailSuffixFS(fs, ".evict-pe-1.json", "open"), dir, "PE-1")
		require.ErrorContains(t, err, "eviction witness scan")
		_, err = poster.HasPendingEvictWitness(newOpenFailSuffixFS(fs, dir, "open"), dir, "PE-1")
		require.ErrorContains(t, err, "eviction witness scan")

		var cfe *EditAdmissionConflictError
		require.ErrorAs(t, posterWitnessConflictCore(fs, "/tmp", "J-PE", "PE-1"), &cfe)
		require.ErrorContains(t, posterWitnessConflictCore(newOpenFailSuffixFS(fs, ".evict-pe-1.json", "open"), "/tmp", "J-PE", "PE-1"), "poster eviction witness check")

		wp := filepath.Join(dir, ".evict-pe-1.json")
		rmWedge := newRemoveFailExactOrSuffixFS(fs, ".evict-pe-1.json", "rm")
		sweepEvictionWitness(rmWedge, wp)
		mustStatOK(t, fs, wp)
		st := resultstore.New(1, []string{"/f/a.mp4"})
		seedFamilyResult(st, "/f/a.mp4", "res-x", "PE-1", "")
		pe := newEditorForStore(st)
		pe.attachEnv(&posterEditEnv{fs: rmWedge, tempDir: "/tmp", jobID: "J-PE"})
		(&LockedMovieOps{pe: pe, movieID: "PE-1"}).evictStalePosterPair("PE-1", wp)
		mustStatOK(t, fs, wp)

		_, err = writeEvictWitness(&hookFS{Fs: fs, mkdirAll: func(afero.Fs, string, os.FileMode) error { return errors.New("mk") }}, "/tmp/posters/J-MW", "MW-1", "https://n/x.jpg", "")
		require.ErrorContains(t, err, "evict witness dir")
		_, err = writeEvictWitness(newCreateWedgeFS(fs, ".evict-"), dir, "EV-8", "https://new/q.jpg", "")
		require.Error(t, err)
	})

	t.Run("reconcileEvictWitness outcomes and router", func(t *testing.T) {
		nilMovRow := &models.Job{Results: g2JSON(map[string]*resultstore.MovieResult{
			"/f/no-movie.mp4": {ResultID: "res-nm", Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "/f/no-movie.mp4", MovieID: "EV-M"}},
			"/f/ev.mp4":       {ResultID: "res-ev", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "EV-4", Poster: models.PosterState{PosterURL: "https://old/s.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/ev.mp4", MovieID: "EV-4"}},
		})}
		scopedUncomm := &models.Job{Results: g2JSON(map[string]*resultstore.MovieResult{
			"/f/sibling.mp4": {ResultID: "res-sib", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "MW-9", Poster: models.PosterState{PosterURL: "https://new/x.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/sibling.mp4", MovieID: "MW-9"}},
			"/f/own-row.mp4": {ResultID: "res-own", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "MW-9", Poster: models.PosterState{PosterURL: "https://old/s.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/own-row.mp4", MovieID: "MW-9"}},
		})}
		scopedComm := &models.Job{Results: g2JSON(map[string]*resultstore.MovieResult{
			"/f/own-row.mp4": {ResultID: "res-own", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "MC-2", Poster: models.PosterState{PosterURL: "https://new/x.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/own-row.mp4", MovieID: "MC-2"}},
		})}
		legacyAlias := &models.Job{Results: g2JSON(map[string]*resultstore.MovieResult{
			"/f/leg.mp4": {ResultID: "res-leg", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "", Poster: models.PosterState{PosterURL: "https://new/l.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/leg.mp4", MovieID: "LEG-9"}},
		})}

		for _, tc := range []struct {
			name    string
			id      string
			wBody   string
			row     *models.Job
			rowErr  error
			nilRepo bool
			wrap    func(afero.Fs) afero.Fs
			wantN   int
			wantLeg bool
			wantWit bool
		}{
			{"committed evicts", "EV-1", g2JSON(poster.EvictWitness{OldID: "EV-1", NewSourceURL: "https://new/x.jpg"}), g2EvictRow(t, "EV-1", "https://new/x.jpg"), nil, false, nil, 1, false, false},
			{"uncommitted sweeps only", "EV-9", g2JSON(poster.EvictWitness{OldID: "EV-9", NewSourceURL: "https://new/x.jpg"}), g2EvictRow(t, "EV-9", "https://old/s.jpg"), nil, false, nil, 1, true, false},
			{"leg remove wedge retains", "EV-2", g2JSON(poster.EvictWitness{OldID: "EV-2", NewSourceURL: "https://new/y.jpg"}), g2EvictRow(t, "EV-2", "https://new/y.jpg"), nil, false, func(b afero.Fs) afero.Fs { return newRemoveFailSuffixFS(b, "EV-2.jpg", "rm") }, 0, true, true},
			{"undecodable results kept", "EV-3", g2JSON(poster.EvictWitness{OldID: "EV-3", NewSourceURL: "https://new/z.jpg"}), &models.Job{Results: "{bad"}, nil, false, nil, 0, true, true},
			{"nil movie skipped", "EV-4", g2JSON(poster.EvictWitness{OldID: "EV-4", NewSourceURL: "https://new/n.jpg"}), nilMovRow, nil, false, nil, 1, true, false},
			{"sweep err retains", "EV-5", g2JSON(poster.EvictWitness{OldID: "EV-5", NewSourceURL: "https://new/s.jpg"}), g2EvictRow(t, "EV-5", "https://new/s.jpg"), nil, false, func(b afero.Fs) afero.Fs { return newRemoveFailSuffixFS(b, ".evict-EV-5.json", "rm") }, 0, false, true},
			{"unsafe ID kept", "EV-U", g2JSON(poster.EvictWitness{OldID: "../evil", NewSourceURL: "https://x/z.jpg"}), nil, nil, false, nil, 0, true, true},
			{"corrupt kept", "EV-C", "{bad", nil, nil, true, nil, 0, true, true},
			{"nil repo kept", "ENR-1", g2JSON(poster.EvictWitness{OldID: "ENR-1", NewSourceURL: "https://n/x.jpg"}), nil, nil, true, nil, 0, true, true},
			{"repo error kept", "ERE-1", g2JSON(poster.EvictWitness{OldID: "ERE-1", NewSourceURL: "https://n/x.jpg"}), nil, assert.AnError, false, nil, 0, true, true},
			{"scoped sibling ignored", "MW-9", g2JSON(poster.EvictWitness{OldID: "MW-9", NewSourceURL: "https://new/x.jpg", FilePath: "/f/own-row.mp4"}), scopedUncomm, nil, false, nil, 1, true, false},
			{"scoped own row evicts", "MC-2", g2JSON(poster.EvictWitness{OldID: "MC-2", NewSourceURL: "https://new/x.jpg", FilePath: "/f/own-row.mp4"}), scopedComm, nil, false, nil, 1, false, false},
			{"legacy empty ID alias evicts", "LEG-9", g2JSON(poster.EvictWitness{OldID: "LEG-9", NewSourceURL: "https://new/l.jpg", FilePath: "/f/leg.mp4"}), legacyAlias, nil, false, nil, 1, false, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fs := afero.NewMemMapFs()
				dir := mkPosterDir(t, fs, "/tmp", "J-EV", map[string]string{tc.id + ".jpg": "c", tc.id + "-full.jpg": "f", ".evict-" + tc.id + ".json": tc.wBody})
				wp := filepath.Join(dir, ".evict-"+tc.id+".json")
				useFS := fs
				if tc.wrap != nil {
					useFS = tc.wrap(fs)
				}
				var repo database.JobRepositoryInterface
				if !tc.nilRepo {
					if tc.name == "unsafe ID kept" {
						repo = &hookJobRepo{}
					} else {
						repo = g2RepoRow(tc.row, tc.rowErr)
					}
				}
				assert.Equal(t, tc.wantN, (&TempDirCleaner{fs: useFS, tempDir: "/tmp", jobRepo: repo}).reconcileEvictWitness(ctx, dir, "JOB-W1", wp))
				if tc.wantLeg {
					mustStatOK(t, fs, filepath.Join(dir, tc.id+".jpg"))
				} else {
					mustNotExist(t, fs, filepath.Join(dir, tc.id+".jpg"))
				}
				if tc.wantWit {
					mustStatOK(t, fs, wp)
				} else {
					mustNotExist(t, fs, wp)
				}
			})
		}

		fsR := afero.NewMemMapFs()
		dirR := mkPosterDir(t, fsR, "/tmp", "J-RT", map[string]string{"EVT-1-full.jpg": "of", "EVT-1.jpg": "oc", ".evict-EVT-1.json": g2JSON(poster.EvictWitness{OldID: "EVT-1", NewSourceURL: "https://final/z.jpg"})})
		_, err := (&TempDirCleaner{fs: fsR, tempDir: "/tmp", jobRepo: g2RepoRow(g2EvictRow(t, "EVT-1", "https://final/z.jpg"), nil)}).ReconcileRekeyWitnesses(ctx)
		require.NoError(t, err)
		mustNotExist(t, fsR, filepath.Join(dirR, "EVT-1.jpg"))
		mustNotExist(t, fsR, filepath.Join(dirR, ".evict-EVT-1.json"))
	})
}

func TestReconcilePromoteCropAndParkedBelts(t *testing.T) {
	ctx := context.Background()
	lc := &JobLifecycle{Status: models.JobStatusCompleted, done: make(chan struct{})}
	lc.Cancel()
	assert.False(t, lc.cancelled)

	otherRow := &models.Job{Results: g2JSON(map[string]*resultstore.MovieResult{
		"/f/a.mp4": {ResultID: "res-other", Revision: 9, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ZZ-9", Poster: models.PosterState{PosterURL: "https://shared/p.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "ZZ-9"}},
		"/f/b.mp4": {ResultID: "res-target", Revision: 0, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "PI-1", Poster: models.PosterState{PosterURL: "https://old/p.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "PI-1"}},
	})}

	for _, tc := range []struct {
		name      string
		files     map[string]string
		row       *models.Job
		zeroMock  bool
		wantN     int
		wantCrop  string
		wantWit   string
		witExists bool
	}{
		{"promote restores bak", map[string]string{"PI-1.jpg": "new", "PI-1.jpg.bak": "old", ".promote-PI-1.json": g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://new/p.jpg", ResultID: "res-1", OldSHA: map[string]string{"crop": poster.SHA256Hex([]byte("old"))}})}, witnessJobRowPosterRev(t, "https://old/p.jpg", 0), false, 1, "old", ".promote-PI-1.json", false},
		{"promote committed keeps", map[string]string{"PI-1.jpg": "new", ".promote-PI-1.json": g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://new/p.jpg", ResultID: "res-1", PrevRevision: 1})}, witnessJobRowPosterRev(t, "https://new/p.jpg", 2), false, 0, "new", ".promote-PI-1.json", false},
		{"promote same-URL refresh reverses", map[string]string{"PI-1.jpg": "new", "PI-1.jpg.bak": "old", ".promote-PI-1.json": g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://same/p.jpg", ResultID: "res-1", PrevRevision: 5, OldSHA: map[string]string{"crop": poster.SHA256Hex([]byte("old"))}})}, witnessJobRowPosterRev(t, "https://same/p.jpg", 5), false, 1, "old", ".promote-PI-1.json", false},
		{"promote other result reverses", map[string]string{"PI-1.jpg": "new", "PI-1.jpg.bak": "old", ".promote-PI-1.json": g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://shared/p.jpg", ResultID: "res-target", OldSHA: map[string]string{"crop": poster.SHA256Hex([]byte("old"))}})}, otherRow, false, 1, "old", ".promote-PI-1.json", false},
		{"promote idempotent restored full", map[string]string{"PI-1-full.jpg": "old-full", "PI-1.jpg": "new", "PI-1.jpg.bak": "old-crop", ".promote-PI-1.json": g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://new/p.jpg", ResultID: "res-1", OldSHA: map[string]string{"full": poster.SHA256Hex([]byte("old-full")), "crop": poster.SHA256Hex([]byte("old-crop"))}})}, witnessJobRowPosterRev(t, "https://old/p.jpg", 0), false, 1, "old-crop", ".promote-PI-1.json", false},
		{"promote decode failure keeps", map[string]string{"PI-1.jpg": "new", ".promote-PI-1.json": g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x/p.jpg", ResultID: "res-1"})}, g2CorruptRow(t, "JOB-W1"), false, 0, "new", ".promote-PI-1.json", true},
		{"crop decode failure keeps", map[string]string{"PI-1.crop-9.jpg": "st", ".crop-PI-1.crop-9.json": g2JSON(poster.CropWitness{PosterID: "PI-1", ResultID: "res-1", StageID: "PI-1.crop-9", CroppedURL: "/x/PI-1.jpg"})}, g2CorruptRow(t, "JOB-W1"), false, 0, "", ".crop-PI-1.crop-9.json", true},
		{"promote unsafe ID kept", map[string]string{".promote-x1.json": g2JSON(poster.PromoteWitness{PosterID: "../evil", URL: "https://x/p.jpg", ResultID: "res-1"})}, nil, true, 0, "", ".promote-x1.json", true},
		{"crop unsafe stage ID kept", map[string]string{".crop-x1.json": g2JSON(poster.CropWitness{PosterID: "CP-1", ResultID: "res-c1", StageID: "../evil", CroppedURL: "https://x/c.jpg"})}, nil, true, 0, "", ".crop-x1.json", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs, dir := witnessFixture(t)
			for k, v := range tc.files {
				mustWriteFile(t, fs, filepath.Join(dir, k), v)
			}
			var repo database.JobRepositoryInterface = g2RepoRow(tc.row, nil)
			if tc.zeroMock {
				repo = &hookJobRepo{}
			}
			n, err := (&TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}).ReconcileRekeyWitnesses(ctx)
			require.NoError(t, err)
			assert.Equal(t, tc.wantN, n)
			if tc.wantCrop != "" {
				b, _ := afero.ReadFile(fs, filepath.Join(dir, "PI-1.jpg"))
				assert.Equal(t, tc.wantCrop, string(b))
			}
			if tc.witExists {
				mustStatOK(t, fs, filepath.Join(dir, tc.wantWit))
			} else {
				mustNotExist(t, fs, filepath.Join(dir, tc.wantWit))
			}
		})
	}

	t.Run("folded stack unwinds newest first, belts, warns, basic parked", func(t *testing.T) {
		mem := afero.NewMemMapFs()
		dir := mkPosterDir(t, mem, "/tmp", "J-FG", map[string]string{"fp-1.jpg": "opB-gen", "FP-1.jpg.rsbak.1000.1": "orig", "fp-1.jpg.rsbak.2000.1": "opA-gen"})
		g2SeedSentinel(t, mem, dir, "FP-1", "1000.1", 4)
		g2SeedSentinel(t, mem, dir, "fp-1", "2000.1", 4)
		var order []string
		tracker := &hookFS{Fs: mem, rename: func(b afero.Fs, o, n string) error { order = append(order, filepath.Base(n)); return b.Rename(o, n) }}
		(&TempDirCleaner{fs: tracker, tempDir: "/tmp", jobRepo: g2RepoRow(arbJobRow(t, "FP-1", 4), nil)}).reconcileParkedPosterBackups(ctx, "JOB-W1", dir)
		assert.Equal(t, []string{"fp-1.jpg", "FP-1.jpg"}, order)

		b1, d1 := witnessFixture(t)
		mustWriteFile(t, b1, filepath.Join(d1, "WP-1.jpg"), "live")
		mustWriteFile(t, b1, filepath.Join(d1, "WP-1.jpg.rsbak.a1.b2"), "stale")
		assert.Equal(t, 0, (&TempDirCleaner{fs: newRemoveFailAllFS(b1, "rm"), tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", d1))
		assert.Equal(t, 0, (&TempDirCleaner{fs: newStatFailSuffixFS(b1, "WP-1.jpg", os.ErrPermission), tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", d1))

		b2, d2 := witnessFixture(t)
		mustWriteFile(t, b2, filepath.Join(d2, "WP-2-full.jpg.rsbak.a1.b2"), "c")
		assert.Equal(t, 0, (&TempDirCleaner{fs: newSeqRenameFailFS(b2, map[int]bool{1: true}), tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", d2))

		b3, d3 := witnessFixture(t)
		mustWriteFile(t, b3, filepath.Join(d3, "PI-1.jpg"), "cur")
		mustWriteFile(t, b3, filepath.Join(d3, "PI-1.jpg.rsbak.a1.b2"), "stale")
		mustWriteFile(t, b3, filepath.Join(d3, ".promote-PI-1.json"), "{}")
		mustWriteFile(t, b3, filepath.Join(d3, "PI-9.jpg.rsbak.a1.b2"), "stale")
		mustWriteFile(t, b3, filepath.Join(d3, ".crop-PI-9.crop-x.json"), `{"poster_id":"PI-9"}`)
		assert.Equal(t, 0, (&TempDirCleaner{fs: b3, tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", d3))
		require.NoError(t, b3.Remove(filepath.Join(d3, ".crop-PI-9.crop-x.json")))
		mustWriteFile(t, b3, filepath.Join(d3, ".crop-PI-9.crop-y.json"), "{corrupt")
		assert.Equal(t, 1, (&TempDirCleaner{fs: b3, tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", d3))

		b4, d4 := witnessFixture(t)
		for k, v := range map[string]string{
			".promote-%zz.json": "{}", ".crop-x.json": "not-json", ".crop-y.json": `{"poster_id":""}`,
			"%zz.jpg.rsbak.a1.b2": "stale", "OTHER-1.jpg.rsbak.a1.b2": "r", "RD-1.jpg.rsbak.a1.b2": "r",
		} {
			mustWriteFile(t, b4, filepath.Join(d4, k), v)
		}
		assert.Equal(t, 2, (&TempDirCleaner{fs: b4, tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", d4))
		(&TempDirCleaner{fs: newOpenFailSuffixFS(b4, ".crop-y.json", "open"), tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", d4)
		mustStatOK(t, b4, filepath.Join(d4, "%zz.jpg.rsbak.a1.b2"))

		b5, d5 := witnessFixture(t)
		for k, v := range map[string]string{"RK-1.jpg.rsbak.a1.b2": "cc", "RK-2.jpg": "live", "RK-2.jpg.rsbak.a1.b2": "stale", "RK-3-full.jpg.dlbak": "cf", "README.txt": "x"} {
			mustWriteFile(t, b5, filepath.Join(d5, k), v)
		}
		assert.Equal(t, 2, (&TempDirCleaner{fs: b5, tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", d5))
		assert.Equal(t, 0, (&TempDirCleaner{fs: b5, tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", "/nonexistent"))
	})
}
