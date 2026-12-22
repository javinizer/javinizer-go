package worker

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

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

	colRepo := mocks.NewMockCreditCollisionRepositoryInterface(t)
	colRepo.EXPECT().CountOpenByMovieBatch(mock.Anything, mock.Anything).Return(nil, errors.New("db unavailable"))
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

	repo := mocks.NewMockMovieRepositoryInterface(t)
	repo.EXPECT().FindByContentID(ctx, "cast-nil-row").Return(nil, nil)
	var conflict *EditAdmissionConflictError
	require.ErrorAs(t, validateActressEdit(ctx, database.EditUnit{Movies: repo}, &models.Movie{ID: "cast-nil-row"}, &ActressEditGuard{KnownPersisted: true}), &conflict)
	repo.EXPECT().FindByContentID(ctx, "new-cast-row").Return(nil, nil)
	require.NoError(t, validateActressEdit(ctx, database.EditUnit{Movies: repo}, &models.Movie{ID: "new-cast-row"}, &ActressEditGuard{KnownPersisted: false}))

	fault := errors.New("cast read failed")
	repo.EXPECT().FindByContentID(ctx, "cache-read-failure").Return(nil, fault)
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
