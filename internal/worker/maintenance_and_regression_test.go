package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func TestHistoryAuditMatrix(t *testing.T) {
	for _, tc := range []struct {
		outcome  scrapeFileOutcome
		recorded map[string]bool
		wantRows int
		wantSt   models.HistoryStatus
	}{
		{scrapeFileOutcome{FilePath: "/in/a.mp4", MovieID: "A-1", Success: true, Result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "A-1"}, Status: scrape.StatusCompleted}}, nil, 1, models.HistoryStatusSuccess},
		{scrapeFileOutcome{FilePath: "/in/b.mp4", MovieID: "B-1", Success: true, Result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "B-1"}, Status: scrape.StatusCompleted}}, map[string]bool{"/in/b.mp4": true}, 0, ""},
		{scrapeFileOutcome{FilePath: "/in/c.mp4", MovieID: "C-1", Failed: true, ErrorMsg: "no results"}, nil, 1, models.HistoryStatusFailed},
		{scrapeFileOutcome{FilePath: "/in/d.mp4", MovieID: "D-1", Panic: true, PanicMsg: "boom"}, nil, 1, models.HistoryStatusFailed},
		{scrapeFileOutcome{FilePath: "/in/e.mp4", MovieID: "E-1", Failed: true, Cancelled: true, ErrorMsg: "c"}, nil, 0, ""},
		{scrapeFileOutcome{FilePath: "/in/f.mp4", MovieID: "F-1", Success: true, Cancelled: true}, nil, 0, ""},
		{scrapeFileOutcome{FilePath: "/in/g.mp4", MovieID: "G-1", Success: true, Result: &scrape.ScrapeResult{}}, nil, 0, ""},
		{scrapeFileOutcome{FilePath: "/in/h.mp4", MovieID: "H-1", Panic: true, Failed: true, PanicMsg: "panic", ErrorMsg: "err"}, nil, 1, models.HistoryStatusFailed},
		{scrapeFileOutcome{FilePath: "/in/i.mp4", MovieID: "I-1", Failed: true}, nil, 0, ""},
	} {
		repos := newHistoryTestDB(t).Repositories()
		trackScrapeResults(scrapePhaseInputs{JobID: "mj", HistoryRepo: repos.HistoryRepo}, []scrapeFileOutcome{tc.outcome}, tc.recorded)
		recs, err := repos.HistoryRepo.FindByBatchJobID(context.Background(), "mj")
		require.NoError(t, err)
		assert.Len(t, recs, tc.wantRows)
		if tc.wantRows == 1 {
			assert.True(t, recs[0].Status == tc.wantSt && recs[0].Operation == models.HistoryOpScrape && recs[0].OriginalPath == tc.outcome.FilePath)
		}
	}

	for _, tc := range []struct {
		err      error
		wantRows int
		wantSt   models.HistoryStatus
	}{{nil, 1, models.HistoryStatusSuccess}, {errors.New("fail"), 1, models.HistoryStatusFailed}, {context.Canceled, 0, ""}} {
		repos := newHistoryTestDB(t).Repositories()
		in := rescrapePhaseInputs{JobID: "rj", HistoryRepo: repos.HistoryRepo}
		if tc.err == nil {
			auditRescrapeSuccess(in, "R-1", "/in/r.mp4")
		} else {
			auditRescrapeFailure(in, "R-1", "/in/r.mp4", tc.err)
		}
		recs, err := repos.HistoryRepo.FindByBatchJobID(context.Background(), "rj")
		require.NoError(t, err)
		assert.Len(t, recs, tc.wantRows)
		if tc.wantRows == 1 {
			assert.Equal(t, tc.wantSt, recs[0].Status)
		}
	}

	failRepo := &stubHistoryRepo{createFn: func(context.Context, *models.History) error { return errors.New("db down") }}
	assert.NotPanics(t, func() {
		recordHistory(context.Background(), nil, models.History{MovieID: "N-1"})
		recordHistory(context.Background(), failRepo, models.History{MovieID: "E-1", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess})
	})
	assert.Equal(t, 1, failRepo.createCalls)
	assert.NotPanics(t, func() { auditRescrapeFailure(rescrapePhaseInputs{}, "T-1", "f.mp4", errors.New("fail")) })
	var rows []models.History
	rec := &stubHistoryRepo{createFn: func(_ context.Context, h *models.History) error { rows = append(rows, *h); return nil }}
	auditRescrapeFailure(rescrapePhaseInputs{HistoryRepo: rec}, "T-1", "f.mp4", errors.New("fail"))
	require.True(t, len(rows) == 1 && rows[0].Status == models.HistoryStatusFailed)

	repos := newHistoryTestDB(t).Repositories()
	outcomes := make([]scrapeFileOutcome, 10)
	for i := range outcomes {
		outcomes[i] = scrapeFileOutcome{FilePath: fmt.Sprintf("/in/f-%d.mp4", i), MovieID: fmt.Sprintf("M-%03d", i), Failed: true, ErrorMsg: "err"}
	}
	trackScrapeResults(scrapePhaseInputs{JobID: "race", HistoryRepo: repos.HistoryRepo}, outcomes, nil)
	recs, err := repos.HistoryRepo.FindByBatchJobID(context.Background(), "race")
	require.NoError(t, err)
	assert.Len(t, recs, 10)
}

func g1SeedCache(t *testing.T, fs afero.Fs, tempDir, sub, name string, size int, age time.Duration) string {
	t.Helper()
	p := filepath.Join(tempDir, "image-cache", sub, name)
	mustWriteFile(t, fs, p, string(make([]byte, size)))
	if age > 0 {
		past := time.Now().Add(-age)
		require.NoError(t, fs.Chtimes(p, past, past))
	}
	return p
}

func g1ExactStatFail(base afero.Fs, target string) *hookFS {
	return &hookFS{Fs: base, stat: func(b afero.Fs, n string) (os.FileInfo, error) {
		if n == target {
			return nil, errors.New("stat denied")
		}
		return b.Stat(n)
	}}
}

func g1ExactRemoveFail(base afero.Fs, target string) *hookFS {
	return &hookFS{Fs: base, remove: func(b afero.Fs, n string) error {
		if n == target {
			return errors.New("remove denied")
		}
		return b.Remove(n)
	}}
}

func TestCleanupStaleImageCache(t *testing.T) {
	const ttl = 168 * time.Hour
	fs0, dir0 := afero.NewMemMapFs(), t.TempDir()
	g1SeedCache(t, fs0, dir0, "ab", "x.jpg", 4, 0)
	n1, e1 := CleanupStaleImageCache(fs0, dir0, 0)
	n2, e2 := CleanupStaleImageCache(afero.NewMemMapFs(), t.TempDir(), ttl)
	assert.True(t, e1 == nil && n1 == 0 && e2 == nil && n2 == 0)
	_, err := CleanupStaleImageCache(newOpenFailExactFS(afero.NewMemMapFs(), filepath.Join(dir0, "image-cache"), errors.New("io")), dir0, ttl)
	require.ErrorContains(t, err, "read image-cache dir")

	for _, tc := range []struct {
		setup   func(*testing.T, afero.Fs, string) (afero.Fs, string)
		wantRem int
		wantExt bool
	}{
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			return fs, g1SeedCache(t, fs, d, ".tmp", "o", 7, 200*time.Hour)
		}, 1, false},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			return fs, g1SeedCache(t, fs, d, ".tmp", "f", 5, 0)
		}, 0, true},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			return fs, g1SeedCache(t, fs, d, "ab", "g.jpg", 5, 200*time.Hour)
		}, 0, true},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			p, sp := g1SeedCache(t, fs, d, "ab", "x.jpg", 3, 400*time.Hour), filepath.Join(d, "image-cache", "ab")
			return newOpenFailExactFS(fs, sp, &os.PathError{Op: "open", Path: sp, Err: os.ErrNotExist}), p
		}, 0, true},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			return newOpenFailExactFS(fs, filepath.Join(d, "image-cache", "cd"), errors.New("perm")), g1SeedCache(t, fs, d, "cd", "x.jpg", 3, 400*time.Hour)
		}, 0, true},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			p := filepath.Join(d, "image-cache", "ef", "nested")
			require.NoError(t, fs.MkdirAll(p, 0o755))
			return fs, p
		}, 0, true},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			p := g1SeedCache(t, fs, d, "ab", "x.jpg", 3, 400*time.Hour)
			return g1ExactStatFail(fs, p), p
		}, 0, true},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			p := g1SeedCache(t, fs, d, "ab", "x.jpg", 3, 400*time.Hour)
			return g1ExactRemoveFail(fs, p), p
		}, 0, true},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			p := g1SeedCache(t, fs, d, ".tmp", "o", 3, 400*time.Hour)
			return g1ExactStatFail(fs, p), p
		}, 0, true},
		{func(t *testing.T, fs afero.Fs, d string) (afero.Fs, string) {
			p := g1SeedCache(t, fs, d, ".tmp", "o", 3, 400*time.Hour)
			return g1ExactRemoveFail(fs, p), p
		}, 0, true},
	} {
		mem, dir := afero.NewMemMapFs(), t.TempDir()
		fs, target := tc.setup(t, mem, dir)
		n, err := CleanupStaleImageCache(fs, dir, ttl)
		ex, _ := afero.Exists(mem, target)
		assert.True(t, err == nil && n == tc.wantRem && ex == tc.wantExt)
	}

	mem, dir := afero.NewMemMapFs(), t.TempDir()
	exp, sDir, planted := g1SeedCache(t, mem, dir, "ab", "old.jpg", 3, 400*time.Hour), filepath.Join(dir, "image-cache", "ab"), false
	fs := &hookFS{Fs: mem, remove: func(b afero.Fs, n string) error {
		if n == sDir && !planted {
			planted = true
			if err := afero.WriteFile(b, filepath.Join(sDir, "fresh.jpg"), []byte("f"), 0o644); err != nil {
				return err
			}
		}
		return b.Remove(n)
	}}
	n, err := CleanupStaleImageCache(fs, dir, ttl)
	assert.True(t, err == nil && n == 1 && planted)
	mustStatOK(t, mem, filepath.Join(sDir, "fresh.jpg"))
	mustNotExist(t, mem, exp)
}

func TestEvictImageCacheToSizeAndMissingPosters(t *testing.T) {
	for _, tc := range []struct {
		fs    afero.Fs
		limit int64
	}{{afero.NewMemMapFs(), 0}, {nil, 1024}, {afero.NewMemMapFs(), 1024}} {
		tot, rem, err := EvictImageCacheToSize(tc.fs, t.TempDir(), tc.limit)
		assert.True(t, err == nil && tot == 0 && rem == 0)
	}
	dir := t.TempDir()
	_, _, err := EvictImageCacheToSize(newOpenFailExactFS(afero.NewMemMapFs(), filepath.Join(dir, "image-cache"), errors.New("io")), dir, 1024)
	require.ErrorContains(t, err, "read image-cache dir")

	mem := afero.NewMemMapFs()
	old, mid, nw, part := g1SeedCache(t, mem, dir, "ab", "old.jpg", 400, 3*time.Hour), g1SeedCache(t, mem, dir, "ab", "mid.jpg", 400, 2*time.Hour), g1SeedCache(t, mem, dir, "cd", "new.jpg", 400, 0), g1SeedCache(t, mem, dir, ".tmp", "inflight", 4096, 0)
	require.NoError(t, mem.MkdirAll(filepath.Join(dir, "image-cache", "ab", "nested"), 0o755))
	tot, rem, err := EvictImageCacheToSize(mem, dir, 800)
	assert.True(t, err == nil && tot == 1200 && rem == 1)
	mustNotExist(t, mem, old)
	mustStatOK(t, mem, mid)
	mustStatOK(t, mem, nw)
	mustStatOK(t, mem, part)

	tot, rem, err = EvictImageCacheToSize(g1ExactRemoveFail(mem, mid), dir, 100)
	assert.True(t, err == nil && tot == 800 && rem == 1)
	mustStatOK(t, mem, mid)
	mustNotExist(t, mem, nw)
	tot, rem, err = EvictImageCacheToSize(mem, dir, 100, mid)
	assert.True(t, err == nil && tot == 400 && rem == 0)

	sp := filepath.Join(dir, "image-cache", "ab")
	for _, e := range []error{&os.PathError{Op: "open", Path: sp, Err: os.ErrNotExist}, errors.New("perm")} {
		tot, rem, err = EvictImageCacheToSize(newOpenFailExactFS(mem, sp, e), dir, 10)
		assert.True(t, err == nil && tot == 0 && rem == 0)
	}

	fsP := mkMemFS(t, map[string]string{filepath.Join("/tmp", "posters", "job-1", "ABP-731.jpg"): "x"})
	res := map[string]*resultstore.MovieResult{
		"/v/1.mp4": {Movie: &models.Movie{ID: "ABP-731", Poster: models.PosterState{CroppedPosterURL: "/api/v1/temp/posters/job-1/ABP-731.jpg?v=1"}}},
		"/v/2.mp4": {Movie: &models.Movie{ID: "ABP-980", Poster: models.PosterState{CroppedPosterURL: "/api/v1/temp/posters/job-1/ABP-980.jpg?v=2"}}},
	}
	ClearMissingTempPosters(fsP, "/tmp", "job-1", res)
	assert.True(t, res["/v/1.mp4"].Movie.Poster.CroppedPosterURL == "/api/v1/temp/posters/job-1/ABP-731.jpg?v=1" && res["/v/2.mp4"].Movie.Poster.CroppedPosterURL == "")
}

func TestPR260TimeoutsCollisionAndWritebackFence(t *testing.T) {
	for _, res := range []*scrape.ScrapeResult{nil, {Movie: &models.Movie{ID: "late"}}} {
		wf := &funcWorkflow{scrapeFn: func(ctx context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
			<-ctx.Done()
			return res, nil, nil
		}}
		got, _, err := executeSingleScrape(context.Background(), wf, "movie.mp4", scrape.ScrapeCmd{MovieID: "MOVIE"}, time.Millisecond, nil, true)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, scrape.StatusFailed, got.Status)
		assert.Equal(t, scrapeTimeoutMessage, got.Message)
	}

	in := makeInputs(nil)
	in.WF = &funcWorkflow{scrapeFn: func(ctx context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
		<-ctx.Done()
		return nil, nil, nil
	}}
	in.Concurrency.WorkerTimeout = time.Millisecond
	NewScrapePhase().Run(context.Background(), in, []string{"movie.mp4"}, ScrapePhaseConfig{})
	assert.Equal(t, models.JobStatusFailed, in.Updater.(*stubUpdater).getResult("movie.mp4").Status)

	colRepo := &stubCollisionRepo{
		countOpenByMovieBatchFn: func(context.Context, []string) (map[string]int64, error) {
			return nil, errors.New("db unavailable")
		},
	}
	awf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "clear"}}}
	ain := makeApplyInputs(awf)
	ain.CollisionRepo = colRepo
	ain.Results = map[string]*resultstore.MovieResult{
		"blocked.mp4": {Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "blocked", ContentID: "blocked"}},
		"clear.mp4":   {Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "clear"}},
	}
	var org, fail int
	NewApplyPhase().Run(context.Background(), ain, ApplyPhaseConfig{Destination: "/output", RetryFilePaths: []string{"blocked.mp4", "clear.mp4"}, OnPhaseComplete: func(o, f int) { org, fail = o, f }})
	assert.Equal(t, [3]int{1, 1, 1}, [3]int{awf.getApplyCalled(), org, fail})

	db := newActressEditTestDB(t)
	repo := db.Repositories().MovieRepo
	ctx := context.Background()
	mv := models.Movie{ContentID: "pr260-fca01-writeback", ID: "PR260-FCA01-WB", RenderGeneration: 5}
	require.NoError(t, db.Create(&mv).Error)
	results := map[string]*resultstore.MovieResult{"/incoming/fca01.mp4": {Movie: &mv, Revision: 7}}
	require.True(t, refreshApplyMovieIdentity(ctx, repo, results)[mv.ContentID])
	require.NoError(t, db.Where("content_id = ?", mv.ContentID).Delete(&models.Movie{}).Error)
	calls := 0
	afc := &ApplyFileContext{PublicationGeneration: mv.RenderGeneration, PersistedMovie: true}
	err := withApplyPublicationFence(ctx, applyPhaseInputs{MovieRepo: repo}, &mv, afc, func() error { calls++; return nil })
	require.ErrorIs(t, err, database.ErrNotFound)
	require.ErrorIs(t, err, errApplyPublicationFence)
	require.Zero(t, calls)
	afc.PersistedMovie = false
	require.NoError(t, withApplyPublicationFence(ctx, applyPhaseInputs{MovieRepo: repo}, &mv, afc, func() error { calls++; return nil }))
	require.Equal(t, 1, calls)
}

func TestPR260PublicationStaleAndAuthoritativeKeys(t *testing.T) {
	t.Run("publication stale worker outcome and fresh retry", func(t *testing.T) {
		db := newActressEditTestDB(t)
		path := "/incoming/PR260-STALE.mp4"
		mv := &models.Movie{ContentID: "pr260-stale-worker", ID: "PR260-STALE", RenderGeneration: 4}
		require.NoError(t, db.Create(mv).Error)
		var attempts atomic.Int32
		wf := &funcWorkflow{applyFn: func(_ context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
			if attempts.Add(1) == 1 {
				return &workflow.ApplyResult{Movie: cmd.Movie, FailedStep: "artifact_publication", PrePublication: true},
					errors.Join(errors.New("artifact publication failed"), database.ErrApplyPublicationStale)
			}
			return &workflow.ApplyResult{Movie: cmd.Movie}, nil
		}}
		repos := db.Repositories()
		deps := NewBatchJobDeps(wf, nil, nil, BatchJobConfig{MaxWorkers: 1, NFOEnabled: true})
		deps.MovieRepo, deps.PublicationFence, deps.HistoryRepo = repos.MovieRepo, repos.MovieRepo.(database.ApplyPublicationFencer), repos.HistoryRepo
		job := NewInMemoryJobStore(WithHistoryRepo(repos.HistoryRepo)).CreateJobBatch([]string{path}, &JobConfig{BatchJobDeps: deps})
		job.Results().UpdateFileResult(path, &resultstore.MovieResult{ResultID: "stale-result", FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: mv.ID}, Movie: mv.Clone(), PersistedMovie: true, Status: models.JobStatusCompleted})
		job.Lifecycle().MarkCompleted()
		sub := job.Subscribe()
		defer sub.Close()

		organized := 0
		var first *ApplyFileResult
		cfg := ApplyPhaseConfig{
			Destination: "/library", OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
			OnFileOrganized: func(string) { organized++ },
			PostApplyFunc: func(_ context.Context, _ *ApplyFileContext, got *ApplyFileResult) {
				if first == nil {
					first = got
				}
			},
		}
		require.NoError(t, job.Controller().StartApply(context.Background(), cfg))
		require.NoError(t, job.Controller().Wait())
		require.ErrorIs(t, first.Err, database.ErrApplyPublicationStale)
		require.Equal(t, models.JobStatusCompleted, job.GetStatus().Status)
		failed, _ := job.Results().GetMovieResult(path)
		require.Equal(t, models.JobStatusFailed, failed.Status)
		for {
			select {
			case ev := <-sub.Events():
				require.NotEqual(t, StepComplete, ev.Step)
			default:
				goto drained
			}
		}
	drained:
		var successHist int64
		require.NoError(t, db.Model(&models.History{}).Where("movie_id = ? AND status = ?", mv.ID, models.HistoryStatusSuccess).Count(&successHist).Error)
		require.Zero(t, successHist)

		cfg.RetryFilePaths = []string{path}
		require.NoError(t, job.Controller().StartApply(context.Background(), cfg))
		require.NoError(t, job.Controller().Wait())
		require.Equal(t, 1, organized)
		require.Equal(t, models.JobStatusOrganized, job.GetStatus().Status)
	})

	t.Run("apply refresh uses authoritative content keys", func(t *testing.T) {
		db := newActressEditTestDB(t)
		seed := func(cid, id, aName, credit string, gen int64) {
			act := models.Actress{FirstName: aName, Verified: true, Origin: "user"}
			require.NoError(t, db.Create(&act).Error)
			m := models.Movie{ContentID: cid, ID: id, Title: cid, RenderGeneration: gen}
			require.NoError(t, db.Create(&m).Error)
			require.NoError(t, db.Model(&m).Association("Actresses").Replace([]models.Actress{act}))
			require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: cid, ActressID: act.ID, CreditedName: credit, Origin: "user"}).Error)
		}
		seed("content-a", "DUP-1", "Alpha", "Alpha Credit", 11)
		seed("content-b", "DUP-1", "Beta", "Beta Credit", 22)
		seed("content-deleted", "GONE-1", "Gone", "Gone Credit", 33)
		require.NoError(t, db.Where("content_id = ?", "content-deleted").Delete(&models.Movie{}).Error)
		seed("content-empty-id", "", "Empty", "Empty Credit", 44)

		var mu sync.Mutex
		seen, prov := map[string]*models.Movie{}, map[string]bool{}
		wf := &funcWorkflow{applyFn: func(_ context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
			mu.Lock()
			seen[cmd.Movie.ContentID], prov[cmd.Movie.ContentID] = cmd.Movie.Clone(), cmd.PersistedMovie
			mu.Unlock()
			return &workflow.ApplyResult{Movie: cmd.Movie.Clone()}, nil
		}}
		in := makeApplyInputs(wf)
		in.MovieRepo, in.Updater = db.Repositories().MovieRepo, newStubUpdater()
		ids := map[string]string{"content-a": "DUP-1", "content-b": "DUP-1", "content-empty-id": "", "content-deleted": "GONE-1"}
		for cid, id := range ids {
			p := "/incoming/" + cid + ".mp4"
			row := &resultstore.MovieResult{
				ResultID: "r-" + cid, FileMatchInfo: models.FileMatchInfo{Path: p, MovieID: id},
				Movie:          &models.Movie{ContentID: cid, ID: id, Actresses: []models.Actress{{FirstName: "stale"}}, Credits: []models.MovieCredit{{CreditedName: "stale"}}},
				PersistedMovie: cid == "content-deleted", Status: models.JobStatusCompleted,
			}
			in.Results[p] = row
			in.Updater.(*stubUpdater).results[p] = row
		}
		NewApplyPhase().Run(context.Background(), in, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{Skip: true}})
		for _, tc := range []struct {
			cid, a, c string
			gen       int64
		}{{"content-a", "Alpha", "Alpha Credit", 11}, {"content-b", "Beta", "Beta Credit", 22}, {"content-empty-id", "Empty", "Empty Credit", 44}} {
			got := seen[tc.cid]
			require.Equal(t, tc.gen, got.RenderGeneration)
			require.Equal(t, tc.a, got.Actresses[0].FirstName)
			require.Equal(t, tc.c, got.Credits[0].CreditedName)
			require.True(t, prov[tc.cid])
		}
		require.True(t, prov["content-deleted"])
		keys := make([]string, 0, len(seen))
		for k := range seen {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		require.Equal(t, []string{"content-a", "content-b", "content-deleted", "content-empty-id"}, keys)
	})
}

func TestPR260ResidualCastGuardsAndDLBak(t *testing.T) {
	ctx := context.Background()
	st := resultstore.New(1, []string{"/f/c.mp4"})
	old := &models.Movie{ID: "CACHE-1", ContentID: "cache-1", Title: "baseline", Actresses: []models.Actress{{ID: 7, FirstName: "Persisted"}}}
	st.UpdateFileResult("/f/c.mp4", &resultstore.MovieResult{ResultID: "cached-result", Status: models.JobStatusCompleted, Movie: old, FileMatchInfo: models.FileMatchInfo{Path: "/f/c.mp4", MovieID: old.ID}})
	inc := &models.Movie{ID: old.ID, ContentID: old.ContentID, Title: "review", Actresses: []models.Actress{{ID: 8, FirstName: "Stale"}}}
	_, _, err := NewPosterEditor(st, nil).UpdateMovieFamilyWithEcho(ctx, old.ID, "cached-result", inc, FamilySaveOptions{PreserveCachedActresses: true})
	require.NoError(t, err)
	assert.Equal(t, uint(7), inc.Actresses[0].ID)

	fault := errors.New("cast read failed")
	repo := &stubMovieRepo{
		findByContentIDFn: func(_ context.Context, id string) (*models.Movie, error) {
			if id == "cache-read-failure" {
				return nil, fault
			}
			assert.Contains(t, []string{"cast-nil-row", "new-cast-row"}, id)
			return nil, nil
		},
	}
	var conflict *EditAdmissionConflictError
	require.ErrorAs(t, validateActressEdit(ctx, database.EditUnit{Movies: repo}, &models.Movie{ID: "cast-nil-row"}, &ActressEditGuard{KnownPersisted: true}), &conflict)
	require.NoError(t, validateActressEdit(ctx, database.EditUnit{Movies: repo}, &models.Movie{ID: "new-cast-row"}, &ActressEditGuard{KnownPersisted: false}))

	st2 := resultstore.New(1, []string{"/f/r.mp4"})
	base := &models.Movie{ID: "CACHE-ERR", ContentID: "cache-read-failure", Title: "baseline", Actresses: []models.Actress{{ID: 7}}}
	st2.UpdateFileResult("/f/r.mp4", &resultstore.MovieResult{ResultID: "rf-res", Status: models.JobStatusCompleted, Movie: base, FileMatchInfo: models.FileMatchInfo{Path: "/f/r.mp4", MovieID: base.ID}})
	_, _, err = NewPosterEditor(st2, repo).UpdateMovieFamilyWithEcho(ctx, base.ID, "rf-res", &models.Movie{ID: base.ID, ContentID: base.ContentID, Title: "unpub", Actresses: []models.Actress{{ID: 8}}}, FamilySaveOptions{PreserveCachedActresses: true})
	require.ErrorIs(t, err, fault)
	stored, _, _ := st2.GetFileResultByResultID("rf-res")
	assert.Equal(t, "baseline", stored.Movie.Title)

	fs, tempDir, jobID := afero.NewMemMapFs(), t.TempDir(), "job-dlbak-repro"
	dir := mkPosterDir(t, fs, tempDir, jobID, map[string]string{
		"IPX-123-full.jpg.1733520000000000000-1.dlbak": "restored-full",
		"IPX-124.jpg": "fresh-crop",
		"IPX-124.jpg.1733520000000000000-2.dlbak":      "stale-crop",
		".promote-IPX-125.json":                        `{"poster_id":"IPX-125"}`,
		"IPX-125-full.jpg.1733520000000000000-3.dlbak": "witnessed-full",
		"ABC.123-full.jpg.1733520000000000000-4.dlbak": "dotted-full",
		"notes.txt.dlbak":                              "ignore", "BAD-1.jpg.nodash.dlbak": "ignore", "BAD-2.jpg.123-abc.dlbak": "ignore",
	})
	(&TempDirCleaner{fs: fs, tempDir: tempDir}).reconcileParkedPosterBackups(ctx, jobID, dir)
	for _, want := range [][2]string{{"IPX-123-full.jpg", "restored-full"}, {"IPX-124.jpg", "fresh-crop"}, {"ABC.123-full.jpg", "dotted-full"}} {
		b, rerr := afero.ReadFile(fs, filepath.Join(dir, want[0]))
		require.NoError(t, rerr)
		assert.Equal(t, want[1], string(b))
	}
	for _, gone := range []string{"IPX-123-full.jpg.1733520000000000000-1.dlbak", "IPX-124.jpg.1733520000000000000-2.dlbak", "IPX-125-full.jpg"} {
		mustNotExist(t, fs, filepath.Join(dir, gone))
	}
	for _, kept := range []string{"IPX-125-full.jpg.1733520000000000000-3.dlbak", "notes.txt.dlbak", "BAD-1.jpg.nodash.dlbak", "BAD-2.jpg.123-abc.dlbak"} {
		mustStatOK(t, fs, filepath.Join(dir, kept))
	}
}

type g2UpsertMovieRepo struct {
	failingPersistRepo
	upsert func(context.Context, *models.Movie) (*models.Movie, error)
}

func (r g2UpsertMovieRepo) Upsert(ctx context.Context, m *models.Movie) (*models.Movie, error) {
	return r.upsert(ctx, m)
}

func TestApplyPhase_PreservesManualPosterCropAndRescrapeMergeWithMovieRepo(t *testing.T) {
	ctx := context.Background()

	t.Run("manual crop and UpdatePosterFromURL survive DB-backed apply", func(t *testing.T) {
		repos := newActressEditTestDB(t).Repositories()
		saved, err := repos.MovieRepo.Upsert(ctx, &models.Movie{
			ContentID: "crop-apply-001", ID: "CROP-001", Title: "Crop Title",
			Poster: models.PosterState{PosterURL: "https://e.invalid/f.jpg", CoverURL: "https://e.invalid/f.jpg", CroppedPosterURL: "/api/v1/temp/posters/job1/CROP-001.jpg", ShouldCropPoster: true},
		})
		require.NoError(t, err)
		cropped := saved.Clone()
		origS := true
		cropped.Poster.CroppedPosterURL, cropped.Poster.ShouldCropPoster, cropped.Poster.PosterCropSourceFull = "/api/v1/temp/posters/job1/CROP-001.jpg?v=2", false, true
		cropped.Poster.PosterCropBounds = &models.CropBounds{X: 0.1, Y: 0.2, Width: 0.4, Height: 0.7}
		cropped.Poster.OriginalCroppedPosterURL, cropped.Poster.OriginalShouldCropPoster = "/api/v1/temp/posters/job1/CROP-001.jpg", &origS

		const fp = "/incoming/CROP-001.mp4"
		wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: cropped.Clone()}}
		in := makeApplyInputs(wf)
		in.MovieRepo = repos.MovieRepo
		row := &resultstore.MovieResult{Status: models.JobStatusCompleted, Movie: cropped, FileMatchInfo: models.FileMatchInfo{Path: fp, Name: "CROP-001.mp4", MovieID: "CROP-001"}}
		in.Results[fp] = row
		in.Updater.UpdateFileResult(fp, row)
		NewApplyPhase().Run(ctx, in, ApplyPhaseConfig{Destination: t.TempDir()})
		cmd := wf.getLastCmd()
		assert.True(t, !cmd.Movie.Poster.ShouldCropPoster && cmd.Movie.Poster.PosterCropSourceFull && cmd.Movie.Poster.PosterCropBounds.X == 0.1)

		savedU, err := repos.MovieRepo.Upsert(ctx, &models.Movie{ContentID: "url-apply-001", ID: "URL-001", Title: "URL", Poster: models.PosterState{PosterURL: "https://e.invalid/old.jpg", ShouldCropPoster: true}})
		require.NoError(t, err)
		st := resultstore.New(1, []string{"/incoming/URL-001.mp4"})
		st.UpdateFileResult("/incoming/URL-001.mp4", &resultstore.MovieResult{Status: models.JobStatusCompleted, Movie: savedU.Clone(), FileMatchInfo: models.FileMatchInfo{Path: "/incoming/URL-001.mp4", MovieID: "URL-001"}})
		require.NoError(t, NewPosterEditor(st, repos.MovieRepo).WithMovieEditLock("URL-001", func(m *LockedMovieOps) error {
			return m.UpdatePosterFromURL(ctx, "https://e.invalid/custom.jpg", "/api/v1/temp/posters/job1/URL-001.jpg?v=3")
		}))
		pU, _ := repos.MovieRepo.FindByContentID(ctx, "url-apply-001")
		assert.False(t, pU.Poster.ShouldCropPoster)
	})

	t.Run("merged rescrape survives apply and fences unauthorized commit", func(t *testing.T) {
		repos := newActressEditTestDB(t).Repositories()
		id := models.Actress{FirstName: "Canonical", LastName: "Actress", Verified: true, Origin: "user"}
		require.NoError(t, repos.ActressRepo.Create(ctx, &id))
		saved, err := repos.MovieRepo.Upsert(ctx, &models.Movie{
			ContentID: "rescrape-merge-001", ID: "RSM-001", Title: "Scraped",
			Poster:    models.PosterState{PosterURL: "https://e.invalid/new.jpg", CoverURL: "https://e.invalid/cov.jpg"},
			Actresses: []models.Actress{id}, Credits: []models.MovieCredit{{MovieContentID: "rescrape-merge-001", ActressID: id.ID, CreditedName: "Canonical Actress", Actress: &id}},
		})
		require.NoError(t, err)
		ex := saved.Clone()
		ex.Title, ex.Poster.PosterURL, ex.Actresses = "Curated", "https://e.invalid/old.jpg", []models.Actress{{FirstName: "Imported"}}
		const fp = "/incoming/RSM-001.mp4"
		st := resultstore.New(1, []string{fp})
		st.UpdateFileResult(fp, &resultstore.MovieResult{Status: models.JobStatusCompleted, Movie: ex, FileMatchInfo: models.FileMatchInfo{Path: fp, MovieID: "RSM-001"}})
		out, err := NewRescrapePhase().Rescrape(ctx, rescrapePhaseInputs{
			WF: &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: saved.Clone(), Status: scrape.StatusCompleted}}, ResultMap: st, JobID: models.NewJobID(), MovieRepo: repos.MovieRepo,
		}, RescrapeCmd{MovieID: "RSM-001", FilePath: fp, MergeEnabled: true, Merge: workflow.MergeOptions{ScalarStrategy: nfo.PreferNFO}})
		require.NoError(t, err)
		require.Equal(t, models.RescrapeStatusSuccess, out.Status)
		after, _ := st.GetMovieResult(fp)
		awf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: after.Movie.Clone()}}
		ain := makeApplyInputs(awf)
		ain.MovieRepo, ain.Updater, ain.Results[fp] = repos.MovieRepo, st, after.Clone()
		NewApplyPhase().Run(ctx, ain, ApplyPhaseConfig{Destination: t.TempDir()})
		rc, ok := awf.getLastCmd().Movie.RenderingCredits()
		assert.True(t, ok && len(rc) == 2 && awf.getLastCmd().Movie.Title == "Curated")

		for _, tc := range []struct {
			wrap, bump bool
			wantSt     models.RescrapeStatus
			wantTitle  string
		}{
			{true, false, models.RescrapeStatusSuccess, "Curated"},
			{true, true, models.RescrapeStatusConflict, "Canonical"},
			{false, true, models.RescrapeStatusConflict, "Canonical"},
		} {
			r2 := newActressEditTestDB(t).Repositories()
			s2, _ := r2.MovieRepo.Upsert(ctx, &models.Movie{ContentID: "rf-001", ID: "RSF-001", Title: "Canonical", Poster: models.PosterState{PosterURL: "https://e.invalid/new.jpg"}})
			e2 := s2.Clone()
			e2.Title, e2.Poster.PosterURL = "Curated", "https://e.invalid/old.jpg"
			st2 := resultstore.New(1, []string{"/incoming/RSF-001.mp4"})
			st2.UpdateFileResult("/incoming/RSF-001.mp4", &resultstore.MovieResult{Status: models.JobStatusCompleted, Movie: e2, FileMatchInfo: models.FileMatchInfo{Path: "/incoming/RSF-001.mp4", MovieID: "RSF-001"}})
			var fam *movieFamily
			if tc.wrap {
				fam = newMovieFamily(st2, newKeyedMutexRegistry(), nil, "", "")
			}
			wf2 := &funcWorkflow{scrapeFn: func(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
				if tc.bump {
					_ = st2.AtomicUpdateFileResult("/incoming/RSF-001.mp4", func(c *resultstore.MovieResult) (*resultstore.MovieResult, error) {
						c.Movie.Title = "Winner"
						return c, nil
					})
				}
				return &scrape.ScrapeResult{Movie: s2.Clone(), Status: scrape.StatusCompleted}, nil, nil
			}}
			o2, err := NewRescrapePhase().Rescrape(ctx, rescrapePhaseInputs{WF: wf2, ResultMap: st2, Family: fam, JobID: models.NewJobID(), MovieRepo: r2.MovieRepo}, RescrapeCmd{MovieID: "RSF-001", FilePath: "/incoming/RSF-001.mp4", MergeEnabled: true, Merge: workflow.MergeOptions{ScalarStrategy: nfo.PreferNFO}})
			require.NoError(t, err)
			require.Equal(t, tc.wantSt, o2.Status)
			p2, _ := r2.MovieRepo.FindByContentID(ctx, "rf-001")
			assert.Equal(t, tc.wantTitle, p2.Title)
		}

		mv := &models.Movie{ContentID: "err-m", ID: "EM-1", Title: "T", RenderGeneration: 3}
		persistMergedRescrapeMovie(ctx, g2UpsertMovieRepo{upsert: func(context.Context, *models.Movie) (*models.Movie, error) { return nil, errors.New("boom") }}, mv, nil, nil)
		persistMergedRescrapeMovie(ctx, g2UpsertMovieRepo{upsert: func(context.Context, *models.Movie) (*models.Movie, error) { return nil, nil }}, mv, nil, nil)
		assert.Equal(t, int64(3), mv.RenderGeneration)
	})
}

func TestReconcileWitnesses_ErrorAndSweepPaths(t *testing.T) {
	ctx := context.Background()
	n, err := (&TempDirCleaner{}).ReconcileRekeyWitnesses(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, n)

	cropURL := "/api/v1/temp/posters/JOB-W1/CP-1.jpg?v=777"
	oldSHA := poster.SHA256Hex([]byte("old"))
	oldFullSHA := poster.SHA256Hex([]byte("old-full"))
	pFull := g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1", OldSHA: map[string]string{"full": oldFullSHA}})
	pCrop := g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1", OldSHA: map[string]string{"crop": oldSHA}})
	pEmpty := g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1", OldSHA: map[string]string{}})
	pNoSHA := g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1"})
	rWit := g2JSON(poster.RekeyWitness{OldID: "OLD", NewID: "NEW"})
	cWit := g2JSON(poster.CropWitness{PosterID: "CP-1", ResultID: "res-c1", StageID: "stage-x", CroppedURL: cropURL})

	for _, tc := range []struct {
		name   string
		files  map[string]string
		mkDir  string
		row    *models.Job
		rowErr error
		wrap   func(afero.Fs) afero.Fs
		wantN  int
	}{
		{"corrupt rekey", map[string]string{".rekey-OLD.json": "{bad"}, "", nil, database.ErrNotFound, nil, 0},
		{"corrupt promote", map[string]string{".promote-PI-1.json": "{bad"}, "", nil, nil, nil, 0},
		{"promote lookup err", map[string]string{".promote-PI-1.json": pNoSHA}, "", nil, errors.New("db down"), nil, 0},
		{"promote orphaned", map[string]string{".promote-PI-1.json": pNoSHA}, "", nil, database.ErrNotFound, nil, 0},
		{"promote missing fields", map[string]string{".promote-PI-1.json": g2JSON(poster.PromoteWitness{PosterID: "PI-1"})}, "", nil, nil, nil, 0},
		{"corrupt crop", map[string]string{".crop-stage-x.json": "{bad"}, "", nil, nil, nil, 0},
		{"crop lookup err", map[string]string{".crop-stage-x.json": cWit}, "", nil, errors.New("db down"), nil, 0},
		{"crop orphaned", map[string]string{".crop-stage-x.json": cWit}, "", nil, database.ErrNotFound, nil, 0},
		{"crop missing fields", map[string]string{".crop-stage-x.json": g2JSON(poster.CropWitness{PosterID: "CP-1"})}, "", nil, nil, nil, 0},
		{"rekey lookup err", map[string]string{".rekey-OLD.json": rWit}, "", nil, errors.New("db down"), nil, 0},
		{"rekey new stat err", map[string]string{"NEW-full.jpg": "n", ".rekey-OLD.json": rWit}, "", witnessJobRowRev(t, "OLD", 0), nil, func(b afero.Fs) afero.Fs { return newStatFailSuffixFS(b, "NEW-full.jpg", os.ErrPermission) }, 0},
		{"rekey old bytes still there", map[string]string{"NEW-full.jpg": "n", "OLD-full.jpg": "o", ".rekey-OLD.json": rWit}, "", witnessJobRowRev(t, "OLD", 0), nil, nil, 0},
		{"rekey old stat err", map[string]string{"NEW-full.jpg": "n", ".rekey-OLD.json": rWit}, "", witnessJobRowRev(t, "OLD", 0), nil, func(b afero.Fs) afero.Fs { return newStatFailSuffixFS(b, "OLD-full.jpg", os.ErrPermission) }, 0},
		{"rekey sweep err", map[string]string{".rekey-OLD.json": rWit}, "", witnessJobRowRev(t, "NEW", 1), nil, func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, 0},
		{"promote canon stat err", map[string]string{"PI-1-full.jpg": "x", "PI-1-full.jpg.bak": "old", ".promote-PI-1.json": pFull}, "", witnessJobRowPosterRev(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newStatFailSuffixFS(b, "PI-1-full.jpg", os.ErrPermission) }, 0},
		{"promote bak stat err", map[string]string{"PI-1-full.jpg": "n", "PI-1-full.jpg.bak": "old", ".promote-PI-1.json": pFull}, "", witnessJobRowPosterRev(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newStatFailSuffixFS(b, ".bak", os.ErrPermission) }, 0},
		{"promote sweep err", map[string]string{"PI-1.jpg": "n", ".promote-PI-1.json": pNoSHA}, "", witnessJobRowPosterRev(t, "https://x", 1), nil, func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, 0},
		{"promote sweep err after bak", map[string]string{"PI-1.jpg": "n", "PI-1-full.jpg.bak": "o", ".promote-PI-1.json": pNoSHA}, "", witnessJobRowPosterRev(t, "https://x", 1), nil, func(b afero.Fs) afero.Fs { return newRemoveFailSuffixFS(b, ".promote-PI-1.json", "rm") }, 0},
		{"promote canon read fail", map[string]string{"PI-1.jpg": "n", "PI-1.jpg.bak": "old", ".promote-PI-1.json": pCrop}, "", witnessJobRowPosterRev(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newOpenFailSuffixFS(b, "PI-1.jpg", "open") }, 0},
		{"promote canon rm fail", map[string]string{"PI-1.jpg": "n", "PI-1.jpg.bak": "old", ".promote-PI-1.json": pCrop}, "", witnessJobRowPosterRev(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, 0},
		{"promote bak rename fail", map[string]string{"PI-1.jpg": "n", "PI-1.jpg.bak": "old", ".promote-PI-1.json": pCrop}, "", witnessJobRowPosterRev(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newRenameFailAllFS(b, "rn") }, 0},
		{"promote no-bak mismatch rm fail", map[string]string{"PI-1-full.jpg": "n", ".promote-PI-1.json": pFull}, "", witnessJobRowPosterRev(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, 0},
		{"promote no-bak canon read fail", map[string]string{"PI-1-full.jpg": "n", ".promote-PI-1.json": pFull}, "", witnessJobRowPosterRev(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newOpenFailSuffixFS(b, "PI-1-full.jpg", "open") }, 0},
		{"promote no-bak empty sha rm fail", map[string]string{"PI-1-full.jpg": "n", ".promote-PI-1.json": pEmpty}, "", witnessJobRowPosterRev(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, 0},
		{"crop sweep err", map[string]string{".crop-stage-x.json": cWit}, "", cropWitnessJobRow(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, 0},
		{"crop sweep err after promote", map[string]string{"stage-x.jpg": "n", "stage-x-full.jpg": "f", ".crop-stage-x.json": cWit}, "", cropWitnessJobRow(t, cropURL, 1), nil, func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, 1},
		{"rekey dir-as-witness", nil, ".rekey-OLD.json", nil, nil, nil, 0},
		{"rekey read fail", map[string]string{".rekey-OLD.json": "{}"}, "", nil, nil, func(b afero.Fs) afero.Fs { return newOpenFailSuffixFS(b, ".rekey-OLD.json", "open") }, 0},
		{"job dir read fail", map[string]string{".rekey-OLD.json": "{}"}, "", nil, nil, func(b afero.Fs) afero.Fs { return newOpenFailExactFS(b, "/tmp/posters/JOB-W1", errors.New("open")) }, 0},
		{"non-dir entry in posters root", map[string]string{"../stray.txt": "x"}, "", nil, nil, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs, dir := witnessFixture(t)
			for k, v := range tc.files {
				mustWriteFile(t, fs, filepath.Join(dir, k), v)
			}
			if tc.mkDir != "" {
				require.NoError(t, fs.MkdirAll(filepath.Join(dir, tc.mkDir), 0o755))
			}
			useFS := fs
			if tc.wrap != nil {
				useFS = tc.wrap(fs)
			}
			n, rerr := (&TempDirCleaner{fs: useFS, tempDir: "/tmp", jobRepo: g2RepoRow(tc.row, tc.rowErr)}).ReconcileRekeyWitnesses(ctx)
			require.NoError(t, rerr)
			assert.Equal(t, tc.wantN, n)
		})
	}

	t.Run("StartStaleTempCleanup reconcile error/success and NewJobStore bad posters dir", func(t *testing.T) {
		fsErr := afero.NewMemMapFs()
		mustWriteFile(t, fsErr, "/tmp/posters", "x")
		s1 := (&TempDirCleaner{fs: fsErr, tempDir: "/tmp", jobRepo: g2RepoRow(nil, errors.New("db down"))}).StartStaleTempCleanup()
		time.Sleep(60 * time.Millisecond)
		close(s1)
		require.NotNil(t, NewJobStore(g2RepoRow(nil, errors.New("db down")), nil, nil, "/tmp", nil, fsErr))

		fsOK := afero.NewMemMapFs()
		mkPosterDir(t, fsOK, "/tmp", "JOB-S", map[string]string{"NEW-full.jpg": "new", ".rekey-OLD.json": rWit})
		s2 := (&TempDirCleaner{fs: fsOK, tempDir: "/tmp", jobRepo: g2RepoRow(witnessJobRowRev(t, "OLD", 0), nil)}).StartStaleTempCleanup()
		require.Eventually(t, func() bool { _, e := fsOK.Stat("/tmp/posters/JOB-S/OLD-full.jpg"); return e == nil }, 2*time.Second, 10*time.Millisecond)
		close(s2)
	})
}

func TestRekeyAndPhaseWaitErrorPaths(t *testing.T) {
	ctx := context.Background()

	t.Run("rekey witnesses, stat/write/rename/sweep failures", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			extra     map[string]string
			mkDir     string
			wrap      func(afero.Fs) afero.Fs
			failTx    bool
			wantSub   string
			wantWKeep bool
		}{
			{"blocked by promote", map[string]string{".promote-SSNI-R1.json": "{}"}, "", nil, false, "promote", false},
			{"blocked by crop", map[string]string{".crop-SSNI-R1.crop-x.json": `{"poster_id":"SSNI-R1"}`}, "", nil, false, "crop", false},
			{"witness rename fail", nil, "", func(b afero.Fs) afero.Fs { return newRenameFailAllFS(b, "rn") }, false, "witness rename", false},
			{"rollback incomplete keeps witness", nil, "", func(b afero.Fs) afero.Fs { return newSeqRenameFailFS(b, map[int]bool{4: true}) }, true, "tx wedged", true},
			{"rollback complete removes witness", nil, "", nil, true, "tx wedged", false},
			{"rollback witness sweep fail", nil, "", func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, true, "tx wedged", true},
			{"rekey witness read fail", map[string]string{".rekey-SSNI-R1.json": `{"old_id":"U1","new_id":"U2"}`}, "", func(b afero.Fs) afero.Fs { return newOpenFailSuffixFS(b, ".rekey-SSNI-R1.json", "open") }, false, "witness check", false},
			{"promote witness read fail", map[string]string{".promote-SSNI-R1.json": "{}"}, "", func(b afero.Fs) afero.Fs { return newOpenFailSuffixFS(b, ".promote-SSNI-R1.json", "open") }, false, "witness check", false},
			{"dst stat fail", nil, "", func(b afero.Fs) afero.Fs { return newStatFailSuffixFS(b, "SSNI-N9-full.jpg", os.ErrPermission) }, false, "target stat", false},
			{"crop witness content read fail", map[string]string{".crop-SSNI-R1.crop-x.json": "bad"}, "", func(b afero.Fs) afero.Fs { return newOpenFailSuffixFS(b, ".crop-SSNI-R1.crop-x.json", "open") }, false, "crop witness scan", false},
			{"witness write fail", nil, "", func(b afero.Fs) afero.Fs { return newWriteOpenFailSuffixFS(b, ".rekey-SSNI-R1.json.tmp", "w") }, false, "witness write", false},
			{"forward rename fail + sweep fail", nil, "", func(b afero.Fs) afero.Fs {
				return newRemoveFailSuffixFS(newSeqRenameFailFS(b, map[int]bool{2: true}), ".rekey-SSNI-R1.json", "rm")
			}, false, "SSNI-R1", false},
			{"crop dir-entry skipped (ok)", nil, ".crop-SSNI-R1.crop-x.json", nil, false, "", false},
			{"success sweep fail (ok)", nil, "", func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, false, "", true},
			{"success removes witness (ok)", nil, "", nil, false, "", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st, base, dir := familyRelocationSetup(t)
				for k, v := range tc.extra {
					mustWriteFile(t, base, filepath.Join(dir, k), v)
				}
				if tc.mkDir != "" {
					require.NoError(t, base.MkdirAll(filepath.Join(dir, tc.mkDir), 0o755))
				}
				useFS := base
				if tc.wrap != nil {
					useFS = tc.wrap(base)
				}
				env := &posterEditEnv{fs: useFS, tempDir: "/tmp", jobID: "JOB-9"}
				if tc.failTx {
					env.committer = NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JOB-9", newKeyedMutexRegistry())
					env.envelope = func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
						return &models.Job{}, nil
					}
				}
				pe := newEditorForStore(st)
				pe.attachEnv(env)
				err := (&LockedMovieOps{pe: pe, movieID: "SSNI-R1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"})
				if tc.wantSub != "" {
					require.ErrorContains(t, err, tc.wantSub)
				} else {
					require.NoError(t, err)
				}
				if tc.wantWKeep {
					mustStatOK(t, base, filepath.Join(dir, ".rekey-SSNI-R1.json"))
				}
			})
		}
	})

	t.Run("phase mid-wait gone/cancel/abort-persist and BeginPhase nil ctx", func(t *testing.T) {
		p, err := newAdmissionBarrier().BeginPhase(nil)
		require.NoError(t, err)
		p.Fail()

		j0 := newBatchJob([]string{"/f/a.mp4"})
		j0.Controller().SetWorkflow(noopWorkflow{})
		j0.lifecycle.cancelled = true
		require.NoError(t, j0.Controller().StartScrape(ctx, nil, ScrapePhaseConfig{}))
		assert.Equal(t, models.JobStatusPending, j0.lifecycle.GetJobStatus())

		for _, isApply := range []bool{false, true} {
			for _, mode := range []string{"gone", "cancel", "abortPersist"} {
				job := newBatchJob([]string{"/f/a.mp4"})
				job.Controller().SetWorkflow(noopWorkflow{})
				if isApply {
					job.lifecycle.Status = models.JobStatusCompleted
				}
				if mode == "abortPersist" {
					job.deps.PersistFn = func() error { return errors.New("disk wedged") }
				}
				rel, err := job.admission.AdmitShared()
				require.NoError(t, err)
				cctx, cancel := context.WithCancel(ctx)
				defer cancel()
				done := make(chan error, 1)
				go func() {
					if isApply {
						done <- job.Controller().StartApply(cctx, ApplyPhaseConfig{})
					} else {
						done <- job.Controller().StartScrape(cctx, nil, ScrapePhaseConfig{})
					}
				}()
				require.Eventually(t, func() bool {
					job.admission.mu.Lock()
					defer job.admission.mu.Unlock()
					return job.admission.pendingPhase == 1
				}, 2*time.Second, 5*time.Millisecond)
				if mode == "gone" {
					job.admission.MarkGone()
					require.ErrorIs(t, <-done, ErrJobGone)
				} else {
					cancel()
					require.NoError(t, <-done)
				}
				rel()
			}
		}
	})
}

func TestJobStore_CleanupLoadDeleteAndDepsCoverage(t *testing.T) {
	ctx := context.Background()
	oldT, recT := time.Now().Add(-48*time.Hour), time.Now().Add(-1*time.Hour)

	t.Run("CleanupStaleTempDirs matrix", func(t *testing.T) {
		c, err := (&JobStore{}).CleanupStaleTempDirs(ctx)
		require.NoError(t, err)
		assert.Equal(t, 0, c)

		for _, tc := range []struct {
			name    string
			setup   func(afero.Fs)
			repo    database.JobRepositoryInterface
			wantCnt int
		}{
			{"missing posters dir", func(afero.Fs) {}, nil, 0},
			{"empty posters dir", func(f afero.Fs) { _ = f.MkdirAll("/tmp/posters", 0o755) }, nil, 0},
			{"skips file", func(f afero.Fs) { mustWriteFile(t, f, "/tmp/posters/f.txt", "d") }, nil, 0},
			{"orphaned removed", func(f afero.Fs) { mustWriteFile(t, f, "/tmp/posters/orph/p.jpg", "d") }, g2RepoRow(nil, nil), 1},
			{"old terminal removed", func(f afero.Fs) { mustWriteFile(t, f, "/tmp/posters/old/p.jpg", "d") }, g2RepoRow(&models.Job{ID: "old", Status: models.JobStatusOrganized, OrganizedAt: &oldT}, nil), 1},
			{"recent terminal kept", func(f afero.Fs) { mustWriteFile(t, f, "/tmp/posters/rec/p.jpg", "d") }, g2RepoRow(&models.Job{ID: "rec", Status: models.JobStatusOrganized, OrganizedAt: &recT}, nil), 0},
			{"running kept", func(f afero.Fs) { _ = f.MkdirAll("/tmp/posters/run", 0o755) }, g2RepoRow(&models.Job{ID: "run", Status: models.JobStatusRunning}, nil), 0},
			{"no repo old heuristic", func(f afero.Fs) {
				mustWriteFile(t, f, "/tmp/posters/old/p.jpg", "d")
				_ = f.Chtimes("/tmp/posters/old", oldT, oldT)
			}, nil, 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fs := afero.NewMemMapFs()
				tc.setup(fs)
				got, err := (&JobStore{fs: fs, tempDir: "/tmp", jobRepo: tc.repo}).CleanupStaleTempDirs(ctx)
				require.NoError(t, err)
				assert.Equal(t, tc.wantCnt, got)
			})
		}
		NewTempDirCleaner(nil, "/tmp", nil).CleanJobTempDir("../../../etc/passwd")
	})

	t.Run("setDepsFromConfig, loadFromDatabase, DeleteJob errors, PersistJobByID, persistence", func(t *testing.T) {
		job := &BatchJob{}
		job.controller = newJobController(job)
		job.controller.setDepsFromConfig(nil)
		assert.Nil(t, job.deps.WF)
		wf, m, em := &stubWorkflow{}, &stubMatcher{result: "ABC-001"}, &stubEventEmitter{}
		job.controller.setDepsFromConfig(&JobConfig{BatchJobDeps: BatchJobDeps{WF: wf, Matcher: m, BatchCfg: BatchJobConfig{MaxWorkers: 3}, Emitter: em, PersistFn: func() error { return nil }}})
		assert.Equal(t, 3, job.deps.BatchCfg.MaxWorkers)
		job.controller.setDepsFromConfig(&JobConfig{BatchJobDeps: BatchJobDeps{BatchCfg: BatchJobConfig{WorkerTimeout: 10 * time.Second}}})
		assert.Equal(t, 10*time.Second, job.deps.BatchCfg.WorkerTimeout)

		jqLoaded := NewJobStore(&hookJobRepo{listFn: func(context.Context) ([]models.Job, error) {
			return []models.Job{{ID: "loaded-1", Status: models.JobStatusCompleted, TotalFiles: 2, Completed: 2, Progress: 100, StartedAt: time.Now()}}, nil
		}}, nil, nil, "", nil, nil)
		st, ok := jqLoaded.GetJob("loaded-1")
		require.True(t, ok && st.TotalFiles == 2)
		jqErr := NewJobStore(&hookJobRepo{listFn: func(context.Context) ([]models.Job, error) { return nil, fmt.Errorf("db error") }}, nil, nil, "", nil, nil)
		assert.Empty(t, jqErr.ListJobs())

		jq := freshStore(t)
		jq.PersistJobByID("missing")
		require.ErrorContains(t, jq.DeleteJob("nonexistent"), "not found")
		jDel := jq.CreateJobBatch([]string{"f.mp4"})
		jDel.lifecycle.deleted = true
		require.ErrorContains(t, jq.DeleteJob(jDel.ID.String()), "job was deleted")
		jRun := jq.CreateJobBatch([]string{"f.mp4"})
		jRun.lifecycle.Status = models.JobStatusRunning
		require.ErrorContains(t, jq.DeleteJob(jRun.ID.String()), "cannot delete running job")
		jPend := jq.CreateJobBatch([]string{"f.mp4"})
		require.NoError(t, jq.DeleteJob(jPend.ID.String()))

		fs, tmp := afero.NewMemMapFs(), t.TempDir()
		jqFS := NewJobStore(nil, nil, nil, tmp, nil, fs)
		jTmp := jqFS.CreateJobBatch([]string{"f.mp4"})
		pDir := filepath.Join(tmp, "posters", jTmp.ID.String())
		require.NoError(t, fs.MkdirAll(pDir, 0o755))
		require.NoError(t, jqFS.DeleteJob(jTmp.ID.String()))
		mustNotExist(t, fs, pDir)

		jqFailDel := NewJobStore(&hookJobRepo{deleteFn: func(context.Context, string) error { return fmt.Errorf("db err") }}, nil, nil, "", nil, nil)
		jFD := jqFailDel.CreateJobBatch([]string{"f.mp4"})
		require.ErrorContains(t, jqFailDel.DeleteJob(jFD.ID.String()), "database deletion failed")

		noopP := NewNoopJobPersistence()
		jobs, err := noopP.LoadJobs(ctx)
		require.NoError(t, err)
		assert.Nil(t, jobs)
		require.NoError(t, noopP.UpsertJob(&models.Job{ID: "t"}))
		require.NoError(t, (&dbJobPersistence{}).UpsertJob(&models.Job{ID: "t"}))
	})
}

func TestBatchJobLifecycleEventsAndInterfacesCoverage(t *testing.T) {
	t.Run("deleted, TemplateEngine, partial config, broadcaster, Wait, Mark guards, Lifecycle", func(t *testing.T) {
		upd := true
		job := newBatchJob([]string{"file1.mp4"}, &JobConfig{Destination: "/output", OperationModeOverride: "organize", Update: &upd})
		assert.Equal(t, "/output", job.cfg.destination)
		assert.True(t, job.cfg.update)
		assert.Same(t, job.lifecycle, job.Lifecycle())
		assert.False(t, job.lifecycle.IsDeleted())
		job.lifecycle.SetDeleted(true)
		assert.True(t, job.lifecycle.IsDeleted())
		job.lifecycle.SetDeleted(false)
		assert.NotNil(t, job.TemplateEngine())
		job.templateEngine = nil
		assert.NotNil(t, job.TemplateEngine())

		sub := job.Subscribe()
		job.SendJobEvent(JobEvent{JobID: job.ID, Step: StepScrape, Message: "hi"})
		assert.Equal(t, StepScrape, (<-sub.Events()).Step)
		job.CloseEventBroadcaster()
		_, ok := <-sub.Events()
		assert.False(t, ok)

		job.batchJobEventSource.eventBroadcaster = nil
		_, ok = <-job.Subscribe().Events()
		assert.False(t, ok)
		assert.NotPanics(t, func() { job.SendJobEvent(JobEvent{}); job.CloseEventBroadcaster() })

		b := newJobEventBroadcaster()
		ch := make(chan JobEvent, 2)
		b.mu.Lock()
		b.subscribers = append(b.subscribers, ch)
		b.mu.Unlock()
		for i := range 5 {
			b.Send(JobEvent{JobID: models.MustJobID(fmt.Sprintf("j%d", i))})
		}
		assert.NotEmpty(t, ch)
		b.Close()
		_, ok = <-b.Subscribe().Events()
		assert.False(t, ok)

		for _, tc := range []struct {
			fn      func(*JobLifecycle)
			wantErr string
		}{
			{(*JobLifecycle).MarkCompleted, ""},
			{(*JobLifecycle).MarkFailed, "failed"},
			{(*JobLifecycle).MarkCancelled, "cancelled"},
		} {
			j := newBatchJob([]string{"f.mp4"})
			go func() { time.Sleep(5 * time.Millisecond); tc.fn(j.lifecycle) }()
			err := j.Controller().Wait()
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
		}

		for _, tc := range []struct {
			start models.JobStatus
			op    func(*JobLifecycle)
			want  models.JobStatus
		}{
			{models.JobStatusOrganized, (*JobLifecycle).MarkCompleted, models.JobStatusOrganized},
			{models.JobStatusReverted, (*JobLifecycle).MarkCompleted, models.JobStatusReverted},
			{models.JobStatusCompleted, (*JobLifecycle).MarkFailed, models.JobStatusCompleted},
			{models.JobStatusOrganized, (*JobLifecycle).MarkCancelled, models.JobStatusOrganized},
			{models.JobStatusOrganized, (*JobLifecycle).MarkOrganized, models.JobStatusOrganized},
			{models.JobStatusReverted, (*JobLifecycle).MarkOrganized, models.JobStatusReverted},
			{models.JobStatusReverted, (*JobLifecycle).MarkReverted, models.JobStatusReverted},
			{models.JobStatusCompleted, (*JobLifecycle).Cancel, models.JobStatusCompleted},
		} {
			j := newBatchJob([]string{"f.mp4"})
			j.controller.SetJobStatus(tc.start)
			tc.op(j.lifecycle)
			assert.Equal(t, tc.want, j.lifecycle.GetJobStatus())
		}

		jOrg := newBatchJob([]string{"f.mp4"})
		jOrg.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
		jOrg.lifecycle.MarkCompleted()
		jOrg.lifecycle.MarkOrganized()
		assert.Equal(t, models.JobStatusOrganized, jOrg.lifecycle.GetJobStatus())
		require.NotNil(t, jOrg.lifecycle.OrganizedAt)

		jGone := newBatchJob([]string{"f.mp4"})
		assert.False(t, jGone.results.IsGone())
		jGone.lifecycle.Status = models.JobStatusRunning
		assert.True(t, jGone.results.IsGone())
		jGone.lifecycle.Status = models.JobStatusPending
		jGone.lifecycle.deleted = true
		assert.True(t, jGone.results.IsGone())

		for _, fn := range []func(*JobLifecycle){(*JobLifecycle).MarkCompleted, (*JobLifecycle).MarkFailed, (*JobLifecycle).MarkCancelled} {
			lc := &JobLifecycle{Status: models.JobStatusPending, done: make(chan struct{})}
			fn(lc)
			<-lc.Done()
		}
		lcSnap := &JobLifecycle{Status: models.JobStatusOrganized, done: make(chan struct{}), CompletedAt: nowTimePtr(), OrganizedAt: nowTimePtr(), deleted: true}
		snap := lcSnap.StatusSnapshot()
		assert.True(t, snap.IsDeleted && snap.CompletedAt != nil && snap.OrganizedAt != nil)
		origOrg := *lcSnap.OrganizedAt
		later := origOrg.Add(time.Hour)
		snap.OrganizedAt = &later
		assert.Equal(t, origOrg, *lcSnap.OrganizedAt)

		called := 0
		for _, st := range []models.JobStatus{models.JobStatusPending, models.JobStatusCompleted} {
			lc := &JobLifecycle{Status: st, done: make(chan struct{}), CancelFunc: func() { called++ }}
			lc.cancelAndMarkCancelled()
			lc.markDeleted()
			lc.closeDoneIfOpen()
			lc.closeDoneIfOpen()
			assert.True(t, lc.deleted)
		}
		assert.Equal(t, 2, called)
	})

	t.Run("concurrent MarkExcluded, BackupCoverOriginal, MarkPersistedMovie, interface setters, WF override", func(t *testing.T) {
		jq := freshStore(t)
		files := make([]string, 50)
		for i := range files {
			files[i] = fmt.Sprintf("file%d.mp4", i)
		}
		jEx := jq.CreateJobBatch(files)
		for _, f := range files {
			jEx.results.UpdateFileResult(f, &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: f}, Status: models.JobStatusCompleted})
		}
		var wg sync.WaitGroup
		for _, f := range files {
			wg.Add(1)
			go func(fp string) { defer wg.Done(); jEx.results.MarkExcluded(fp) }(f)
		}
		wg.Wait()
		for _, f := range files {
			assert.True(t, jEx.snap().Excluded[f])
		}

		for _, tc := range []struct {
			name      string
			initCover string
			initOrig  string
			edits     []*models.Movie
			wantCover string
			wantOrig  string
		}{
			{"snapshots on change", "orig.jpg", "", []*models.Movie{{ID: "A", Poster: models.PosterState{CoverURL: "new.jpg"}}}, "new.jpg", "orig.jpg"},
			{"unchanged cover no snapshot", "c.jpg", "", []*models.Movie{{ID: "A", Title: "r", Poster: models.PosterState{CoverURL: "c.jpg"}}}, "c.jpg", ""},
			{"carries across edits", "orig.jpg", "", []*models.Movie{{ID: "A", Poster: models.PosterState{CoverURL: "c1.jpg"}}, {ID: "A", Poster: models.PosterState{CoverURL: "c2.jpg"}}}, "c2.jpg", "orig.jpg"},
			{"preserves pre-restart orig", "cur.jpg", "scraped.jpg", []*models.Movie{{ID: "A", Poster: models.PosterState{CoverURL: "new.jpg"}}}, "new.jpg", "scraped.jpg"},
		} {
			j := jq.CreateJobBatch([]string{"f.mp4"})
			j.results.UpdateFileResult("f.mp4", &resultstore.MovieResult{
				FileMatchInfo: models.FileMatchInfo{Path: "f.mp4", MovieID: "A"}, Status: models.JobStatusCompleted,
				Movie: &models.Movie{ID: "A", Poster: models.PosterState{CoverURL: tc.initCover, OriginalCoverURL: tc.initOrig}},
			})
			ej, _ := jq.GetBatchJob(j.ID.String())
			for _, ed := range tc.edits {
				require.NoError(t, ej.UpdateMovie(context.Background(), "f.mp4", ed))
			}
			r, _ := j.results.GetMovieResult("f.mp4")
			assert.Equal(t, tc.wantCover, r.Movie.Poster.CoverURL, tc.name)
			assert.Equal(t, tc.wantOrig, r.Movie.Poster.OriginalCoverURL, tc.name)
		}

		store := NewInMemoryJobStore()
		created := store.CreateJob([]string{"/path/IPX-001.mp4"})
		store.jobs[models.JobID(created.GetID())].Results().UpdateFileResult("/path/IPX-001.mp4", &resultstore.MovieResult{ResultID: "res-1", Status: models.JobStatusCompleted})
		created.(interface{ MarkPersistedMovie(string, string, uint64) }).MarkPersistedMovie("/path/IPX-001.mp4", "res-1", 1)
		got, err := created.GetMovieResult("/path/IPX-001.mp4")
		require.NoError(t, err)
		assert.True(t, got.PersistedMovie)

		factory := NewBatchJobFactory(store, &funcWorkflow{}, &stubMatcher{}, funcPosterGen{}, BatchJobConfig{MaxWorkers: 4}, nil)
		require.NotNil(t, factory.CreateJob([]string{"f.mp4"}, BatchJobOptions{WF: &funcWorkflow{}}))

		jUI := jq.CreateJobBatch([]string{"file1.mp4"})
		jUI.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "UPC-001", Poster: models.PosterState{PosterURL: "https://example.com/old.jpg", ShouldCropPoster: true}},
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "UPC-001"},
		})
		bj, _ := jq.GetBatchJob(jUI.ID.String())
		require.NoError(t, bj.UpdatePosterCrop("UPC-001", "https://example.com/cropped.jpg", nil, false))
		require.NoError(t, bj.UpdatePosterFromURL(context.TODO(), "UPC-001", "https://example.com/new.jpg", "https://example.com/new-c.jpg"))
		require.NoError(t, bj.SetOperationModeOverride("organize"))
		bj.SetPersistError("test error")
		rUI, _ := jUI.results.GetMovieResult("file1.mp4")
		assert.Equal(t, "https://example.com/new.jpg", rUI.Movie.Poster.PosterURL)
		assert.Equal(t, "organize", string(jUI.GetOperationModeOverride()))
		assert.Equal(t, "test error", jUI.GetPersistError())

		mj := &hookJobRepo{
			deleteFn: func(_ context.Context, id string) error {
				assert.Equal(t, "del-1", id)
				return nil
			},
		}
		require.NoError(t, mj.Delete(context.Background(), "del-1"))
	})
}

func TestDedupHelpers_EdgeCases(t *testing.T) {
	assert.Equal(t, "", effectiveFamilyMovieID(nil))
	assert.Equal(t, "", effectiveFamilyMovieID(&resultstore.MovieResult{}))
	assert.Equal(t, "ABC-123", effectiveFamilyMovieID(&resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{MovieID: " ABC-123 "}}))
	assert.Equal(t, "DEF-456", effectiveFamilyMovieID(&resultstore.MovieResult{Movie: &models.Movie{ID: " DEF-456 "}}))
	assert.Equal(t, "", extractTailNonce("nodot"))
	assert.Equal(t, "", extractTailNonce("one.dot"))
	assert.Equal(t, "a.b", extractTailNonce("prefix.a.b"))
	have, p, c, sc := capturePosterBaseline(nil, &models.Movie{})
	assert.True(t, !have && p == "" && c == "" && !sc)
}
