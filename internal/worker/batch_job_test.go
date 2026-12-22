package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func (job *BatchJob) SetResultDirect(filePath string, result *resultstore.MovieResult) {
	job.results.ReplaceResultRaw(filePath, result)
}

func TestBatchJobLifecycleAndConfig(t *testing.T) {
	for _, tc := range []struct {
		st      models.JobStatus
		deleted bool
		want    bool
	}{
		{models.JobStatusPending, false, true}, {models.JobStatusCompleted, false, true},
		{models.JobStatusPending, true, false}, {models.JobStatusRunning, false, false},
		{models.JobStatusOrganized, false, false}, {models.JobStatusFailed, false, false},
		{models.JobStatusCancelled, false, false}, {models.JobStatusReverted, false, false},
	} {
		job := NewJobStore(nil, nil, nil, "", nil, nil).CreateJobBatch([]string{"f1.mp4"})
		job.lifecycle.Status, job.lifecycle.deleted = tc.st, tc.deleted
		assert.Equal(t, tc.want, job.lifecycle.IsJobActive())
	}

	wf := &stubWorkflow{scrapeResult: makeScrapeResult("TEST-001")}
	jM := newBatchJob([]string{"f1.mp4"}, &JobConfig{BatchJobDeps: BatchJobDeps{WF: wf, BatchCfg: BatchJobConfig{MaxWorkers: 1}}})
	m, err := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, err)
	jM.deps.Matcher = m
	assert.NotNil(t, jM.controller.buildScrapeInputs(wf, jM.deps.BatchCfg, nil).Matcher)
	assert.Error(t, jM.controller.SetOperationModeOverride("invalid"))
	for _, md := range []operationmode.OperationMode{operationmode.OperationModeOrganize, operationmode.OperationModeInPlace, ""} {
		assert.NoError(t, jM.controller.SetOperationModeOverride(md))
	}
	assert.Equal(t, operationmode.OperationModeOrganize, jM.GetOperationModeOverride())

	jNoWF := NewJobStore(nil, nil, nil, "", nil, nil).CreateJobBatch([]string{"f1.mp4"})
	jNoWF.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	jNoWF.lifecycle.MarkCompleted()
	require.ErrorContains(t, jNoWF.Controller().StartApply(context.Background(), ApplyPhaseConfig{}), "workflow not configured")

	bPtr := func(v bool) *bool { return &v }
	for _, tc := range []struct {
		initUpd  bool
		cfg      ApplyPhaseConfig
		wantUpd  bool
		wantDest string
		wantTmp  string
	}{
		{true, ApplyPhaseConfig{Destination: "/out"}, true, "/out", ""},
		{false, ApplyPhaseConfig{Destination: "/out"}, false, "/out", ""},
		{false, ApplyPhaseConfig{Destination: "/out", Update: bPtr(true)}, true, "/out", ""},
		{true, ApplyPhaseConfig{Destination: "/out", Update: bPtr(false)}, false, "/out", ""},
		{false, ApplyPhaseConfig{OperationModeOverride: operationmode.OperationModeMetadataArtwork, TempDir: "/tmp/t"}, false, "", "/tmp/t"},
		{false, ApplyPhaseConfig{Destination: "/some/dest"}, false, "/some/dest", ""},
	} {
		wfA := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "T-1"}}}
		job := newBatchJob([]string{"f1.mp4"}, &JobConfig{BatchJobDeps: BatchJobDeps{WF: wfA, BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 5 * time.Second}}})
		job.cfg.update = tc.initUpd
		job.SetResultDirect("f1.mp4", g1MR("f1.mp4", "T-1"))
		job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
		job.lifecycle.MarkCompleted()
		require.NoError(t, job.Controller().StartApply(context.Background(), tc.cfg))
		assert.Equal(t, tc.wantUpd, job.cfg.update)
		if tc.wantDest != "" {
			assert.Equal(t, tc.wantDest, job.GetDestination())
		}
		if tc.wantTmp != "" {
			assert.Equal(t, tc.wantTmp, job.GetTempDir())
		}
		_ = job.Controller().Wait()
	}

	jFail, jCan, jOk := newBatchJob(nil), newBatchJob(nil), newBatchJob(nil)
	jFail.lifecycle.MarkFailed()
	jCan.lifecycle.MarkCancelled()
	jOk.lifecycle.MarkCompleted()
	require.ErrorContains(t, jFail.Controller().Wait(), "failed")
	require.ErrorContains(t, jCan.Controller().Wait(), "cancelled")
	require.NoError(t, jOk.Controller().Wait())

	jEx, jDone, stBare := newBatchJob([]string{"/a.mp4"}), newBatchJob([]string{"f1.mp4"}), resultstore.New(1, []string{"/o.mp4"})
	excludeFile(jEx, "/a.mp4")
	jDone.results.UpdateFileResult("f1.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "f1.mp4"}, Status: models.JobStatusCompleted})
	jDone.lifecycle.MarkCompleted()
	excludeFile(jDone, "f1.mp4")
	NewPosterEditor(stBare, nil).ExcludeFile("/o.mp4")
	assert.True(t, jEx.lifecycle.GetJobStatus() == models.JobStatusCancelled && jDone.lifecycle.GetJobStatus() == models.JobStatusCompleted && stBare.IsAllExcluded())

	require.ErrorContains(t, newStandaloneJobFromBatchJob(newBatchJob([]string{"/a.mp4"})).Run(context.Background()), "cannot run")
	_ = newStandaloneJobFromBatchJob(newBatchJob([]string{"f1.mp4"}, &JobConfig{BatchJobDeps: BatchJobDeps{WF: &stubWorkflow{}, BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 5 * time.Second, NFOEnabled: true}}})).Run(context.Background())
	sj := newStandaloneJobFromBatchJob(newBatchJob([]string{"f1.mp4"}, &JobConfig{BatchJobDeps: BatchJobDeps{WF: wf, BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 5 * time.Second, NFOEnabled: true}}}))
	sj.SetRunOptions(ScrapePhaseConfig{SelectedScrapers: []string{"r18dev"}}, ApplyPhaseConfig{Destination: "/out"})
	require.NoError(t, sj.Run(context.Background()))
	assert.Same(t, jM.TemplateEngine(), jM.TemplateEngine())

	tmpDir := t.TempDir()
	store := NewJobStore(nil, nil, nil, tmpDir, nil, nil)
	iface := store.CreateJob([]string{"f1.mp4", "f2.mp4"})
	assert.True(t, iface.GetID() != "" && iface.GetStatus().TotalFiles == 2 && len(iface.GetResults()) == 0 && len(iface.FindFilePathsForMovieID("x")) == 0)
	_, _, found := iface.GetFileResultByResultID("x")
	assert.False(t, found)
	iface.Cancel()
	assert.Equal(t, models.JobStatusCancelled, iface.GetJobStatus())

	raw := store.CreateJobBatch([]string{"/t/T-1.mp4"})
	var bji BatchJobInterface = raw
	assert.Equal(t, tmpDir, bji.GetTempDir())
	raw.Results().SetFileMatchInfo("/t/T-1.mp4", models.FileMatchInfo{Path: "/t/T-1.mp4", MovieID: "T-1"})
	raw.Results().UpdateFileResult("/t/T-1.mp4", &resultstore.MovieResult{ResultID: "r1", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "T-1", ContentID: "t1"}, FileMatchInfo: models.FileMatchInfo{Path: "/t/T-1.mp4", MovieID: "T-1"}})
	raw.Results().SetProvenance("/t/T-1.mp4", &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "r18dev"}})
	fm, err := bji.FindMovieResultForMovieID("T-1")
	require.NoError(t, err)
	assert.True(t, fm.Movie.ID == "T-1" && len(bji.GetMovieResultsForMovieID("T-1")) == 1 && len(bji.GetFileMatchInfosForMovieID("T-1")) == 1 && bji.GetProvenance("/t/T-1.mp4").FieldSources["title"] == "r18dev" && bji.Done() != nil)
	bji.MarkReverted()
	assert.Equal(t, models.JobStatusReverted, bji.GetJobStatus())

	jRecon := store.CreateJobBatch(nil)
	jRecon.results.LoadResultsRaw(map[string]*resultstore.MovieResult{"/p/f1.mp4": {FileMatchInfo: models.FileMatchInfo{Path: "/p/f1.mp4", MovieID: "ABC-001"}, Revision: 1, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ABC-001"}}}, nil)
	jRecon.results.RebuildIndexes()
	res, err := jRecon.Controller().Rescrape(context.Background(), RescrapeCmd{MovieID: "ABC-001"})
	require.NoError(t, err)
	assert.True(t, res.Status == models.RescrapeStatusFailed && strings.Contains(res.Error, "workflow not configured"))
	mr, prov := scrapeResultToMovieResult(models.FileMatchInfo{Path: "t.mp4", MovieID: "T"}, nil, nil, false)
	assert.Nil(t, mr)
	assert.Nil(t, prov)
}

func TestBatchJobPosterWitnessesAndConcurrency(t *testing.T) {
	ctx := context.Background()
	jq := NewJobStore(nil, nil, nil, t.TempDir(), nil, nil)
	job := jq.CreateJobBatch([]string{"/t/1.mp4", "/t/2.mp4"})
	job.SetResultDirect("/t/1.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/t/1.mp4", MovieID: "A-1"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "A-1", Poster: models.PosterState{PosterURL: "orig.jpg", CroppedPosterURL: "oc.jpg", ShouldCropPoster: true}}})
	job.SetResultDirect("/t/2.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/t/2.mp4", MovieID: "A-1"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "A-1", Poster: models.PosterState{PosterURL: "orig.jpg", ShouldCropPoster: true}}})
	require.NoError(t, job.posterEditor.UpdatePosterFromURL(ctx, "A-1", "p1.jpg", "c1.jpg"))
	require.NoError(t, job.posterEditor.UpdatePosterFromURL(ctx, "A-1", "p2.jpg", "c2.jpg"))
	r1 := job.snap().Results["/t/1.mp4"]
	assert.True(t, r1.Movie.Poster.OriginalPosterURL == "orig.jpg" && r1.Movie.Poster.PosterURL == "p2.jpg" && !r1.Movie.Poster.ShouldCropPoster && *r1.Movie.Poster.OriginalShouldCropPoster && job.snap().Results["/t/2.mp4"].Movie.Poster.PosterURL == "p2.jpg")

	jNil := jq.CreateJobBatch([]string{"/t/n.mp4"})
	jNil.SetResultDirect("/t/n.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/t/n.mp4", MovieID: "N-1"}, Status: models.JobStatusCompleted})
	require.ErrorIs(t, jNil.posterEditor.UpdatePosterFromURL(ctx, "N-1", "p.jpg", "c.jpg"), ErrMovieFamilyEmpty)
	require.ErrorIs(t, jNil.posterEditor.UpdatePosterCrop("N-1", "c.jpg", nil, false), ErrMovieFamilyEmpty)

	st := resultstore.New(1, []string{"/t/p.mp4"})
	st.UpdateFileResult("/t/p.mp4", &resultstore.MovieResult{ResultID: "rp", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "PCA-1", ContentID: "pca1"}, FileMatchInfo: models.FileMatchInfo{Path: "/t/p.mp4", MovieID: "PCA-1"}})
	repo := mocks.NewMockMovieRepositoryInterface(t)
	cached := []models.Actress{{ID: 7, FirstName: "Cached", LastName: "Actor"}}
	repo.EXPECT().FindByContentID(ctx, "pca1").Return(&models.Movie{ID: "PCA-1", ContentID: "pca1", Actresses: cached}, nil)
	repo.EXPECT().Upsert(ctx, &models.Movie{ID: "PCA-1", ContentID: "pca1", Title: "After", Actresses: cached}).Return(nil, nil)
	require.NoError(t, NewPosterEditor(st, repo).UpdateMovieFamily(ctx, "PCA-1", "rp", &models.Movie{ID: "PCA-1", Title: "After"}, FamilySaveOptions{PreserveCachedActresses: true}))
	gotP, _ := st.GetMovieResult("/t/p.mp4")
	assert.Equal(t, cached, gotP.Movie.Actresses)

	base := mkMemFS(t, map[string]string{"/tmp/posters/JT/.promote-AAA-1.json": `{"poster_id":"AAA-1"}`, "/tmp/posters/JT/.promote-ZZZ-9.json": `{"poster_id":"ZZZ-9"}`})
	fsT := &hookFS{Fs: base, open: func(b afero.Fs, n string) (afero.File, error) {
		if filepath.Base(n) == ".promote-AAA-1.json" {
			return nil, &os.PathError{Op: "open", Path: n, Err: os.ErrNotExist}
		}
		return b.Open(n)
	}}
	h1, err := poster.HasPendingPromoteWitness(fsT, "/tmp/posters/JT", "ZZZ-9")
	require.NoError(t, err)
	h2, err := poster.HasPendingPromoteWitness(fsT, "/tmp/posters/JT", "OTHER")
	require.NoError(t, err)
	assert.True(t, h1 && !h2)

	stMk := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(stMk, "/f/a.mp4", "r1", "OLD-MK", "")
	peMk := newEditorForStore(stMk)
	peMk.attachEnv(&posterEditEnv{fs: &hookFS{Fs: afero.NewMemMapFs(), mkdirAll: func(b afero.Fs, p string, perm os.FileMode) error {
		if strings.Contains(p, "posters") {
			return errors.New("mkdir denied")
		}
		return b.MkdirAll(p, perm)
	}}, tempDir: "/tmp", jobID: "JMK"})
	require.ErrorContains(t, (&LockedMovieOps{pe: peMk, movieID: "OLD-MK"}).UpdateMovieFamily(ctx, &models.Movie{ID: "NEW-MK"}), "mkdir denied")

	dir := filepath.Join("/tmp", "posters", "JEVF")
	b2 := mkMemFS(t, map[string]string{filepath.Join(dir, "OLD-EV-1-full.jpg"): "full", filepath.Join(dir, "OLD-EV-1.jpg"): "crop"})
	stEv := resultstore.New(1, []string{"/f/a.mp4"})
	stEv.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{ResultID: "re", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "OLD-EV-1", Poster: models.PosterState{PosterURL: "old", CroppedPosterURL: "/api/v1/temp/posters/JEVF/OLD-EV-1.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "OLD-EV-1"}})
	peEv := newEditorForStore(stEv)
	peEv.attachEnv(&posterEditEnv{fs: newWriteOpenFailSuffixFS(b2, ".evict-NEW-EV-1.json.tmp", "blocked"), tempDir: "/tmp", jobID: "JEVF"})
	require.ErrorContains(t, (&LockedMovieOps{pe: peEv, movieID: "OLD-EV-1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "NEW-EV-1", Poster: models.PosterState{PosterURL: "new"}}), "stale poster eviction witness")
	mustStatOK(t, b2, filepath.Join(dir, "OLD-EV-1.jpg"))
	mustNotExist(t, b2, filepath.Join(dir, "NEW-EV-1.jpg"))
	rollbackRelocatedPosterPair(nil, nil, "")

	evPayload, _ := json.Marshal(poster.EvictWitness{OldID: "MixedCase-1", NewSourceURL: "https://new/p.jpg"})
	b3 := mkMemFS(t, map[string]string{
		"/tmp/posters/JB/.evict-mixedcase-1.json": string(evPayload), "/tmp/posters/JB/MIXEDCASE-1.jpg.dlbak": "ev",
		"/tmp/posters/JB/.evict-bad%ZZ.json": "{bad", "/tmp/posters/JB/BAD%ZZ.jpg.dlbak": "bad",
		"/tmp/posters/JB/.promote-case-2.json": `{"poster_id":"Case-2"}`, "/tmp/posters/JB/CASE-2.jpg.dlbak": "pr",
	})
	assert.Zero(t, (&TempDirCleaner{fs: b3}).reconcileParkedPosterBackups(ctx, "JB", "/tmp/posters/JB"))
	mustNotExist(t, b3, "/tmp/posters/JB/MIXEDCASE-1.jpg")
	mustStatOK(t, b3, "/tmp/posters/JB/MIXEDCASE-1.jpg.dlbak")

	jDoneRace := NewJobStore(nil, nil, nil, "", nil, nil, WithSkipStartupRecovery()).CreateJobBatch([]string{"/f/a.mp4"})
	jDoneRace.lifecycle.MarkCompleted()
	started, rel, stop := make(chan struct{}), make(chan struct{}), make(chan struct{})
	jDoneRace.applyPhase = generationFenceApplyPhase(func(_ context.Context, in applyPhaseInputs, _ ApplyPhaseConfig) {
		close(started)
		<-rel
		in.Lifecycle.MarkOrganized()
	})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = jDoneRace.lifecycle.Done()
				}
			}
		}()
	}
	require.NoError(t, jDoneRace.controller.StartApply(ctx, ApplyPhaseConfig{Workflow: &funcWorkflow{}}))
	<-started
	close(rel)
	require.NoError(t, jDoneRace.controller.Wait())
	close(stop)
	wg.Wait()

	for _, pErr := range []error{nil, errors.New("cancel persist failed")} {
		jPM := NewJobStore(nil, nil, nil, "", nil, nil, WithSkipStartupRecovery()).CreateJobBatch([]string{"/v/A.mp4"}, &JobConfig{ProfileID: "prof-a"})
		jPM.lifecycle.MarkCompleted()
		pS, pR := make(chan struct{}), make(chan struct{})
		var calls int
		var mu sync.Mutex
		jPM.mu.Lock()
		jPM.deps.PersistFn = func() error {
			mu.Lock()
			calls++
			c := calls
			mu.Unlock()
			if c == 1 {
				close(pS)
				<-pR
				return errors.New("set profile failed")
			}
			return pErr
		}
		jPM.mu.Unlock()
		swCh, apCh := make(chan error, 1), make(chan error, 1)
		go func() { swCh <- jPM.controller.SetProfileID("prof-b") }()
		<-pS
		exp := "prof-b"
		go func() {
			apCh <- jPM.controller.StartApply(ctx, ApplyPhaseConfig{ExpectedProfileID: &exp, Workflow: &funcWorkflow{}})
		}()
		require.Eventually(t, func() bool {
			jPM.admission.mu.Lock()
			defer jPM.admission.mu.Unlock()
			return jPM.admission.pendingPhase > 0
		}, 2*time.Second, 5*time.Millisecond)
		jPM.lifecycle.mu.Lock()
		jPM.lifecycle.cancelled, jPM.lifecycle.Status, jPM.lifecycle.CompletedAt = true, models.JobStatusCancelled, nowTimePtr()
		jPM.lifecycle.closeDoneIfOpen()
		jPM.lifecycle.mu.Unlock()
		close(pR)
		require.Error(t, <-swCh)
		require.ErrorIs(t, <-apCh, ErrApplyProfileMismatch)
		require.ErrorContains(t, jPM.controller.Wait(), "cancelled")
		assert.Equal(t, models.JobStatusCancelled, jPM.lifecycle.StatusSnapshot().Status)
	}

	cCtx, cCan := context.WithCancel(ctx)
	stF := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
	lcF := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
	mRepo, hRepo := mocks.NewMockMovieRepositoryInterface(t), mocks.NewMockHistoryRepositoryInterface(t)
	NewScrapePhase().Run(cCtx, scrapePhaseInputs{
		JobID: "jf1", Updater: stF, Lifecycle: lcF, Broadcaster: &stubBroadcaster{}, MovieRepo: mRepo, HistoryRepo: hRepo,
		Concurrency: concurrencyConfig{MaxWorkers: 1},
		WF: &funcWorkflow{scrapeFn: func(_ context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
			if cmd.MovieID == "FRC-1" {
				cCan()
				return &scrape.ScrapeResult{Movie: &models.Movie{ID: "FRC-1", ContentID: "frc1"}, Status: scrape.StatusCompleted}, &workflow.OrchestrationMeta{}, nil
			}
			return nil, nil, context.Canceled
		}},
		FileMatchInfo: map[string]models.FileMatchInfo{"/f/a.mp4": {Path: "/f/a.mp4", MovieID: "FRC-1"}, "/f/b.mp4": {Path: "/f/b.mp4", MovieID: "FRC-2"}},
	}, []string{"/f/a.mp4", "/f/b.mp4"}, ScrapePhaseConfig{Force: true})
	rA, _ := stF.GetMovieResult("/f/a.mp4")
	assert.True(t, lcF.GetJobStatus() == models.JobStatusCancelled && rA.Status == models.JobStatusCancelled && rA.Movie == nil)
	hRepo.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)

	stF2 := resultstore.New(2, []string{"/f/c.mp4", "/f/d.mp4"})
	stF2.UpdateFileResult("/f/c.mp4", &resultstore.MovieResult{Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "/f/c.mp4", MovieID: "FRC-3"}})
	stF2.UpdateFileResult("/f/d.mp4", &resultstore.MovieResult{Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "/f/d.mp4", MovieID: "FRC-4"}})
	mRepo2, hRepo2 := mocks.NewMockMovieRepositoryInterface(t), mocks.NewMockHistoryRepositoryInterface(t)
	inF2 := scrapePhaseInputs{JobID: "jf2", Updater: stF2, Broadcaster: &stubBroadcaster{}, MovieRepo: mRepo2, HistoryRepo: hRepo2}
	assert.True(t, persistScrapeOutcome(cCtx, scrapeFileOutcome{FilePath: "/f/c.mp4", MovieID: "FRC-3", Success: true, WithheldMovie: true, Result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "FRC-3", ContentID: "frc3"}, Status: scrape.StatusCompleted}}, inF2, nil))
	mRepo2.EXPECT().UpsertWithTranslations(mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil, context.Canceled).Once()
	assert.True(t, persistScrapeOutcome(ctx, scrapeFileOutcome{FilePath: "/f/d.mp4", MovieID: "FRC-4", Success: true, WithheldMovie: true, Result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "FRC-4", ContentID: "frc4"}, Status: scrape.StatusCompleted}}, inF2, nil))
	rC, _ := stF2.GetMovieResult("/f/c.mp4")
	rD, _ := stF2.GetMovieResult("/f/d.mp4")
	assert.True(t, rC.Status == models.JobStatusCancelled && rD.Status == models.JobStatusCancelled)
	hRepo2.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
}
