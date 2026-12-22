package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
	"github.com/javinizer/javinizer-go/internal/videocollision"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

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
