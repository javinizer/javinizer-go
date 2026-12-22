package worker

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"sync"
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

func TestRescrapeSingleConvertsLateSuccessToTimeoutPR260(t *testing.T) {
	for _, result := range []*scrape.ScrapeResult{nil, {Movie: &models.Movie{ID: "late"}}} {
		wf := &funcWorkflow{scrapeFn: func(ctx context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
			<-ctx.Done()
			return result, nil, nil
		}}
		inputs := makeRescrapeInputs(wf)
		inputs.Concurrency.WorkerTimeout = time.Millisecond
		got, _, err := executeSingleScrape(context.Background(), inputs.WF, "movie.mp4", scrape.ScrapeCmd{MovieID: "MOVIE"}, inputs.Concurrency.WorkerTimeout, nil, true)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.NotNil(t, got)
		assert.Equal(t, scrape.StatusFailed, got.Status)
		assert.Equal(t, scrapeTimeoutMessage, got.Message)
	}
}

func TestScrapePhaseConvertsNilLateSuccessToTimeoutPR260(t *testing.T) {
	inputs := makeInputs(nil)
	inputs.WF = &funcWorkflow{scrapeFn: func(ctx context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
		<-ctx.Done()
		return nil, nil, nil
	}}
	inputs.Concurrency.WorkerTimeout = time.Millisecond
	NewScrapePhase().Run(context.Background(), inputs, []string{"movie.mp4"}, ScrapePhaseConfig{})
	result := inputs.Updater.(*stubUpdater).getResult("movie.mp4")
	require.NotNil(t, result)
	assert.Equal(t, models.JobStatusFailed, result.Status)
}

func TestApplyPhaseCollisionLookupFailureCountsRetryBlockedFilePR260(t *testing.T) {
	repo := mocks.NewMockCreditCollisionRepositoryInterface(t)
	repo.EXPECT().CountOpenByMovieBatch(mock.Anything, mock.Anything).Return(nil, errors.New("database unavailable"))
	wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "clear"}}}
	inputs := makeApplyInputs(wf)
	inputs.CollisionRepo = repo
	inputs.Results = map[string]*resultstore.MovieResult{
		"blocked.mp4": {Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "blocked", ContentID: "blocked"}},
		"clear.mp4":   {Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "clear"}},
	}
	var organized, failed int
	NewApplyPhase().Run(context.Background(), inputs, ApplyPhaseConfig{
		Destination:    "/output",
		RetryFilePaths: []string{"blocked.mp4", "clear.mp4"},
		OnPhaseComplete: func(org, fail int) {
			organized, failed = org, fail
		},
	})
	assert.Equal(t, 1, wf.getApplyCalled())
	assert.Equal(t, 1, organized)
	assert.Equal(t, 1, failed)
}

func TestPR260FCA01WritebackLostKnownMovieDoesNotPublish(t *testing.T) {
	db := newActressEditTestDB(t)
	repo := db.Repositories().MovieRepo
	ctx := context.Background()
	movie := models.Movie{ContentID: "pr260-fca01-writeback", ID: "PR260-FCA01-WB", RenderGeneration: 5}
	require.NoError(t, db.Create(&movie).Error)
	persisted, err := repo.FindByID(ctx, movie.ID)
	require.NoError(t, err)
	require.NotNil(t, persisted)
	results := map[string]*resultstore.MovieResult{"/incoming/fca01.mp4": {Movie: &movie}}
	known := refreshApplyMovieIdentity(ctx, repo, results)
	require.True(t, known[movie.ContentID], "successful repository refresh claims prior authority")
	require.NoError(t, db.Where("content_id = ?", movie.ContentID).Delete(&models.Movie{}).Error)
	calls := 0
	results["/incoming/fca01.mp4"].Revision = 7
	before := results["/incoming/fca01.mp4"].Revision
	inputs := applyPhaseInputs{MovieRepo: repo}
	afc := &ApplyFileContext{PublicationGeneration: movie.RenderGeneration, PersistedMovie: true}
	err = withApplyPublicationFence(ctx, inputs, &movie, afc, func() error { calls++; results["/incoming/fca01.mp4"].Revision++; return nil })
	require.ErrorIs(t, err, database.ErrNotFound)
	require.Equal(t, before, results["/incoming/fca01.mp4"].Revision, "lost authority must not create a fresh result revision")
	require.True(t, errors.Is(err, errApplyPublicationFence))
	require.Zero(t, calls)
	afc.PersistedMovie = false
	require.NoError(t, withApplyPublicationFence(ctx, inputs, &movie, afc, func() error { calls++; return nil }))
	require.Equal(t, 1, calls, "legitimately unpersisted ContentID keeps legacy behavior")
}

type pr260PublicationSequenceWorkflow struct {
	*stubApplyWorkflow
	mu       sync.Mutex
	attempts int
}

func (w *pr260PublicationSequenceWorkflow) Apply(_ context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.attempts++
	if w.attempts == 1 {
		return &workflow.ApplyResult{Movie: cmd.Movie, FailedStep: "artifact_publication", PrePublication: true},
			errors.Join(errors.New("artifact publication failed"), database.ErrApplyPublicationStale)
	}
	return &workflow.ApplyResult{Movie: cmd.Movie}, nil
}

func TestPR260PublicationStaleWorkerOutcomeAndFreshRetry(t *testing.T) {
	db := newActressEditTestDB(t)
	path := "/incoming/PR260-STALE.mp4"
	movie := &models.Movie{ContentID: "pr260-stale-worker", ID: "PR260-STALE", RenderGeneration: 4}
	require.NoError(t, db.Create(movie).Error)
	wf := &pr260PublicationSequenceWorkflow{stubApplyWorkflow: &stubApplyWorkflow{}}
	repos := db.Repositories()
	deps := NewBatchJobDeps(wf, nil, nil, BatchJobConfig{MaxWorkers: 1, NFOEnabled: true})
	deps.MovieRepo = repos.MovieRepo
	deps.PublicationFence = repos.MovieRepo.(database.ApplyPublicationFencer)
	deps.HistoryRepo = repos.HistoryRepo
	store := NewInMemoryJobStore(WithHistoryRepo(repos.HistoryRepo))
	job := store.CreateJobBatch([]string{path}, &JobConfig{BatchJobDeps: deps})
	job.Results().UpdateFileResult(path, &resultstore.MovieResult{
		ResultID:       "stale-result",
		FileMatchInfo:  models.FileMatchInfo{Path: path, MovieID: movie.ID},
		Movie:          movie.Clone(),
		PersistedMovie: true,
		Status:         models.JobStatusCompleted,
	})
	job.Lifecycle().MarkCompleted()
	sub := job.Subscribe()
	defer sub.Close()

	organized := 0
	var first *ApplyFileResult
	cfg := ApplyPhaseConfig{
		Destination:     "/library",
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		OnFileOrganized: func(string) { organized++ },
		PostApplyFunc: func(_ context.Context, _ *ApplyFileContext, got *ApplyFileResult) {
			if first == nil {
				first = got
			}
		},
	}
	require.NoError(t, job.Controller().StartApply(context.Background(), cfg))
	require.NoError(t, job.Controller().Wait())

	require.NotNil(t, first)
	require.ErrorIs(t, first.Err, database.ErrApplyPublicationStale)
	require.NotNil(t, first.Result)
	require.Equal(t, "artifact_publication", first.Result.FailedStep)
	require.True(t, first.Result.PrePublication)
	require.Zero(t, organized)
	require.Equal(t, models.JobStatusCompleted, job.GetStatus().Status)
	failed, err := job.Results().GetMovieResult(path)
	require.NoError(t, err)
	require.Equal(t, models.JobStatusFailed, failed.Status)
	require.True(t, failed.PersistedMovie)
drainEvents:
	for {
		select {
		case event := <-sub.Events():
			require.NotEqual(t, StepComplete, event.Step)
		default:
			break drainEvents
		}
	}
	var successHistory int64
	require.NoError(t, db.Model(&models.History{}).
		Where("movie_id = ? AND status = ?", movie.ID, models.HistoryStatusSuccess).
		Count(&successHistory).Error)
	require.Zero(t, successHistory)

	cfg.RetryFilePaths = []string{path}
	require.NoError(t, job.Controller().StartApply(context.Background(), cfg))
	require.NoError(t, job.Controller().Wait())
	require.Equal(t, 1, organized)
	require.Equal(t, models.JobStatusOrganized, job.GetStatus().Status)
	refreshed, err := job.Results().GetMovieResult(path)
	require.NoError(t, err)
	require.Equal(t, models.JobStatusCompleted, refreshed.Status)
}

type pr260EchoApplyWorkflow struct {
	*stubApplyWorkflow
	mu   sync.Mutex
	seen map[string]*models.Movie
	prov map[string]bool
}

func (w *pr260EchoApplyWorkflow) Apply(_ context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	w.mu.Lock()
	w.seen[cmd.Movie.ContentID] = cmd.Movie.Clone()
	w.prov[cmd.Movie.ContentID] = cmd.PersistedMovie
	w.mu.Unlock()
	return &workflow.ApplyResult{Movie: cmd.Movie.Clone()}, nil
}

func TestPR260ApplyRefreshUsesAuthoritativeContentKeys(t *testing.T) {
	db := newActressEditTestDB(t)
	repo := db.Repositories().MovieRepo
	seed := func(contentID, secondaryID, actressName, creditedName string, generation int64) models.Movie {
		t.Helper()
		actress := models.Actress{FirstName: actressName, Verified: true, Origin: "user"}
		require.NoError(t, db.Create(&actress).Error)
		movie := models.Movie{ContentID: contentID, ID: secondaryID, Title: contentID, RenderGeneration: generation}
		require.NoError(t, db.Create(&movie).Error)
		require.NoError(t, db.Model(&movie).Association("Actresses").Replace([]models.Actress{actress}))
		require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: contentID, ActressID: actress.ID, CreditedName: creditedName, Origin: "user"}).Error)
		return movie
	}
	seed("content-a", "DUP-1", "Alpha", "Alpha Credit", 11)
	seed("content-b", "DUP-1", "Beta", "Beta Credit", 22)
	deleted := seed("content-deleted", "GONE-1", "Gone", "Gone Credit", 33)
	require.NoError(t, db.Where("content_id = ?", deleted.ContentID).Delete(&models.Movie{}).Error)
	seed("content-empty-id", "", "Empty", "Empty Credit", 44)

	wf := &pr260EchoApplyWorkflow{stubApplyWorkflow: &stubApplyWorkflow{}, seen: map[string]*models.Movie{}, prov: map[string]bool{}}
	inputs := makeApplyInputs(wf)
	inputs.MovieRepo = repo
	updater := newStubUpdater()
	inputs.Updater = updater
	contentIDs := []string{"content-a", "content-b", "content-empty-id", "content-deleted"}
	for _, contentID := range contentIDs {
		path := "/incoming/" + contentID + ".mp4"
		id := "DUP-1"
		if contentID == "content-empty-id" {
			id = ""
		} else if contentID == "content-deleted" {
			id = "GONE-1"
		}
		row := &resultstore.MovieResult{
			ResultID:       "result-" + contentID,
			FileMatchInfo:  models.FileMatchInfo{Path: path, MovieID: id},
			Movie:          &models.Movie{ContentID: contentID, ID: id, Actresses: []models.Actress{{FirstName: "stale"}}, Credits: []models.MovieCredit{{CreditedName: "stale"}}},
			PersistedMovie: contentID == "content-deleted",
			Status:         models.JobStatusCompleted,
		}
		inputs.Results[path] = row
		updater.results[path] = row
	}
	NewApplyPhase().Run(context.Background(), inputs, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{Skip: true}})

	for _, tc := range []struct {
		contentID string
		actress   string
		credit    string
		gen       int64
	}{
		{"content-a", "Alpha", "Alpha Credit", 11},
		{"content-b", "Beta", "Beta Credit", 22},
		{"content-empty-id", "Empty", "Empty Credit", 44},
	} {
		got := wf.seen[tc.contentID]
		require.NotNil(t, got)
		require.Equal(t, tc.gen, got.RenderGeneration)
		require.Len(t, got.Actresses, 1)
		require.Equal(t, tc.actress, got.Actresses[0].FirstName)
		require.Len(t, got.Credits, 1)
		require.Equal(t, tc.credit, got.Credits[0].CreditedName)
		require.True(t, wf.prov[tc.contentID])
	}
	require.True(t, wf.prov["content-deleted"], "prior persisted provenance must fail closed after deletion")
	keys := make([]string, 0, len(wf.seen))
	for key := range wf.seen {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	sort.Strings(contentIDs)
	require.Equal(t, contentIDs, keys)
}

func TestPR260ResidualCachedCastFallback(t *testing.T) {
	const path = "/f/cached.mp4"
	store := resultstore.New(1, []string{path})
	old := &models.Movie{ID: "CACHE-1", ContentID: "cache-1", Title: "baseline", Actresses: []models.Actress{{ID: 7, FirstName: "Persisted"}}}
	store.UpdateFileResult(path, &resultstore.MovieResult{ResultID: "cached-result", Status: models.JobStatusCompleted, Movie: old, FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: old.ID}})
	pe := NewPosterEditor(store, nil) // valid legacy in-memory editor with no repository
	incoming := &models.Movie{ID: old.ID, ContentID: old.ContentID, Title: "review", Actresses: []models.Actress{{ID: 8, FirstName: "Stale"}}}
	_, _, err := pe.UpdateMovieFamilyWithEcho(context.Background(), old.ID, "cached-result", incoming, FamilySaveOptions{PreserveCachedActresses: true})
	require.NoError(t, err)
	result, _, ok := store.GetFileResultByResultID("cached-result")
	require.True(t, ok)
	require.NotNil(t, result.Movie)
	require.Equal(t, "review", result.Movie.Title)
	require.Len(t, result.Movie.Actresses, 1)
	require.Equal(t, uint(7), result.Movie.Actresses[0].ID)
	require.Equal(t, uint(7), incoming.Actresses[0].ID)
}

func TestPR260ResidualNilMovieReadRejectsPersistedCastEdit(t *testing.T) {
	repo := mocks.NewMockMovieRepositoryInterface(t)
	ctx := context.Background()
	repo.EXPECT().FindByContentID(ctx, "cast-nil-row").Return(nil, nil)
	edit := &models.Movie{ID: "cast-nil-row", Title: "not committed"}
	err := validateActressEdit(ctx, database.EditUnit{Movies: repo}, edit, &ActressEditGuard{KnownPersisted: true})
	var conflict *EditAdmissionConflictError
	require.ErrorAs(t, err, &conflict)
	require.ErrorContains(t, err, "persisted movie missing")
	require.Equal(t, "not committed", edit.Title)
}

func TestPR260ResidualNilReadAllowsNeverPersistedReview(t *testing.T) {
	ctx := context.Background()
	repo := mocks.NewMockMovieRepositoryInterface(t)
	repo.EXPECT().FindByContentID(ctx, "new-cast-row").Return(nil, nil)
	edit := &models.Movie{ID: "new-cast-row", Title: "fresh"}
	require.NoError(t, validateActressEdit(ctx, database.EditUnit{Movies: repo}, edit, &ActressEditGuard{KnownPersisted: false}))
	require.Equal(t, "fresh", edit.Title)
}

func TestPR260ResidualCachedCastReadFailureDoesNotPublish(t *testing.T) {
	ctx := context.Background()
	repo := mocks.NewMockMovieRepositoryInterface(t)
	fault := errors.New("repository cast read failed")
	repo.EXPECT().FindByContentID(ctx, "cache-read-failure").Return(nil, fault)
	const path = "/f/read-failure.mp4"
	store := resultstore.New(1, []string{path})
	baseline := &models.Movie{ID: "CACHE-ERR", ContentID: "cache-read-failure", Title: "baseline", Actresses: []models.Actress{{ID: 7}}}
	store.UpdateFileResult(path, &resultstore.MovieResult{ResultID: "read-failure-result", Status: models.JobStatusCompleted, Movie: baseline, FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: baseline.ID}})
	incoming := &models.Movie{ID: baseline.ID, ContentID: baseline.ContentID, Title: "unpublished", Actresses: []models.Actress{{ID: 8}}}
	pe := NewPosterEditor(store, repo)
	_, _, err := pe.UpdateMovieFamilyWithEcho(ctx, baseline.ID, "read-failure-result", incoming, FamilySaveOptions{PreserveCachedActresses: true})
	require.ErrorIs(t, err, fault)
	stored, _, ok := store.GetFileResultByResultID("read-failure-result")
	require.True(t, ok)
	require.Equal(t, baseline.ContentID, stored.Movie.ContentID)
	require.Equal(t, baseline.ID, stored.Movie.ID)
	require.Equal(t, "baseline", stored.Movie.Title)
	require.Equal(t, uint(7), stored.Movie.Actresses[0].ID)
	require.Equal(t, "unpublished", incoming.Title)
}

type rescrapeUpsertStubRepo struct {
	failingPersistRepo
	upsert func(context.Context, *models.Movie) (*models.Movie, error)
}

func (r rescrapeUpsertStubRepo) Upsert(ctx context.Context, m *models.Movie) (*models.Movie, error) {
	return r.upsert(ctx, m)
}

func TestReconcileParkedPosterBackups_TimestampedDLBakRestoresSweepsAndRespectsWitness(t *testing.T) {
	fs := afero.NewMemMapFs()
	tempDir := t.TempDir()
	jobID := "job-dlbak-repro"
	dir := filepath.Join(tempDir, "posters", jobID)
	require.NoError(t, fs.MkdirAll(dir, 0o755))

	missingBak := filepath.Join(dir, "IPX-123-full.jpg.1733520000000000000-1.dlbak")
	require.NoError(t, afero.WriteFile(fs, missingBak, []byte("restored-full"), 0o644))

	existingCanon := filepath.Join(dir, "IPX-124.jpg")
	existingBak := filepath.Join(dir, "IPX-124.jpg.1733520000000000000-2.dlbak")
	require.NoError(t, afero.WriteFile(fs, existingCanon, []byte("fresh-crop"), 0o644))
	require.NoError(t, afero.WriteFile(fs, existingBak, []byte("stale-crop"), 0o644))

	witnessPath := filepath.Join(dir, ".promote-IPX-125.json")
	witnessedBak := filepath.Join(dir, "IPX-125-full.jpg.1733520000000000000-3.dlbak")
	require.NoError(t, afero.WriteFile(fs, witnessPath, []byte(`{"poster_id":"IPX-125"}`), 0o644))
	require.NoError(t, afero.WriteFile(fs, witnessedBak, []byte("witnessed-full"), 0o644))

	dottedBak := filepath.Join(dir, "ABC.123-full.jpg.1733520000000000000-4.dlbak")
	require.NoError(t, afero.WriteFile(fs, dottedBak, []byte("dotted-full"), 0o644))

	nonJpgBak := filepath.Join(dir, "notes.txt.dlbak")
	badTagNoDash := filepath.Join(dir, "BAD-1.jpg.nodash.dlbak")
	badTagNonDigit := filepath.Join(dir, "BAD-2.jpg.123-abc.dlbak")
	require.NoError(t, afero.WriteFile(fs, nonJpgBak, []byte("ignore"), 0o644))
	require.NoError(t, afero.WriteFile(fs, badTagNoDash, []byte("ignore"), 0o644))
	require.NoError(t, afero.WriteFile(fs, badTagNonDigit, []byte("ignore"), 0o644))

	cleaner := &TempDirCleaner{fs: fs, tempDir: tempDir}
	cleaner.reconcileParkedPosterBackups(context.Background(), jobID, dir)

	gotRestored, err := afero.ReadFile(fs, filepath.Join(dir, "IPX-123-full.jpg"))
	require.NoError(t, err, "timestamped .dlbak must restore missing canonical -full.jpg")
	assert.Equal(t, "restored-full", string(gotRestored))
	_, err = fs.Stat(missingBak)
	assert.Error(t, err)

	gotFresh, err := afero.ReadFile(fs, existingCanon)
	require.NoError(t, err)
	assert.Equal(t, "fresh-crop", string(gotFresh))
	_, err = fs.Stat(existingBak)
	assert.Error(t, err, "timestamped .dlbak must be deleted when canonical exists")
	_, err = fs.Stat(filepath.Join(dir, "IPX-124.jpg.1733520000000000000-2"))
	assert.Error(t, err, "must not rename stale backup into timestamped orphan")

	_, err = fs.Stat(witnessedBak)
	assert.NoError(t, err, "witnessed poster must keep timestamped .dlbak fenced")
	_, err = fs.Stat(filepath.Join(dir, "IPX-125-full.jpg"))
	assert.Error(t, err, "witnessed poster must not be restored outside witness arbitrator")

	gotDotted, err := afero.ReadFile(fs, filepath.Join(dir, "ABC.123-full.jpg"))
	require.NoError(t, err, "dotted poster ID timestamped .dlbak must restore canonical")
	assert.Equal(t, "dotted-full", string(gotDotted))

	for _, ignored := range []string{nonJpgBak, badTagNoDash, badTagNonDigit} {
		_, err = fs.Stat(ignored)
		assert.NoError(t, err, "non-poster or malformed .dlbak %s must be left untouched", ignored)
	}
}

func TestApplyPhase_PreservesManualPosterCropAndRescrapeMergeWithMovieRepo(t *testing.T) {
	ctx := context.Background()

	t.Run("manual poster crop survives DB-backed apply", func(t *testing.T) {
		db := newActressEditTestDB(t)
		repos := db.Repositories()

		initial := &models.Movie{
			ContentID: "crop-apply-001",
			ID:        "CROP-001",
			Title:     "Crop Title",
			Poster: models.PosterState{
				PosterURL:        "https://example.invalid/full.jpg",
				CoverURL:         "https://example.invalid/full.jpg",
				CroppedPosterURL: "/api/v1/temp/posters/job1/CROP-001.jpg",
				ShouldCropPoster: true,
			},
		}
		saved, err := repos.MovieRepo.Upsert(ctx, initial)
		require.NoError(t, err)

		cropped := saved.Clone()
		cropped.Poster.CroppedPosterURL = "/api/v1/temp/posters/job1/CROP-001.jpg?v=2"
		cropped.Poster.ShouldCropPoster = false
		cropped.Poster.PosterCropSourceFull = true
		cropped.Poster.PosterCropBounds = &models.CropBounds{
			X:      0.1,
			Y:      0.2,
			Width:  0.4,
			Height: 0.7,
		}
		cropped.Poster.OriginalCroppedPosterURL = "/api/v1/temp/posters/job1/CROP-001.jpg"
		origShould := true
		cropped.Poster.OriginalShouldCropPoster = &origShould

		const filePath = "/incoming/CROP-001.mp4"
		wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: cropped.Clone()}}
		inputs := makeApplyInputs(wf)
		inputs.MovieRepo = repos.MovieRepo
		row := &resultstore.MovieResult{
			Status:        models.JobStatusCompleted,
			Movie:         cropped,
			FileMatchInfo: models.FileMatchInfo{Path: filePath, Name: "CROP-001.mp4", MovieID: "CROP-001"},
		}
		inputs.Results[filePath] = row
		inputs.Updater.UpdateFileResult(filePath, row)

		NewApplyPhase().Run(ctx, inputs, ApplyPhaseConfig{Destination: t.TempDir()})

		cmd := wf.getLastCmd()
		require.NotNil(t, cmd.Movie)
		assert.False(t, cmd.Movie.Poster.ShouldCropPoster)
		assert.True(t, cmd.Movie.Poster.PosterCropSourceFull)
		require.NotNil(t, cmd.Movie.Poster.PosterCropBounds)
		assert.Equal(t, 0.1, cmd.Movie.Poster.PosterCropBounds.X)
		assert.Equal(t, "/api/v1/temp/posters/job1/CROP-001.jpg?v=2", cmd.Movie.Poster.CroppedPosterURL)
	})

	t.Run("UpdatePosterFromURL clears ShouldCropPoster in DB so apply preserves false", func(t *testing.T) {
		db := newActressEditTestDB(t)
		repos := db.Repositories()

		initial := &models.Movie{
			ContentID: "url-apply-001",
			ID:        "URL-001",
			Title:     "URL Poster Title",
			Poster: models.PosterState{
				PosterURL:        "https://example.invalid/old.jpg",
				ShouldCropPoster: true,
			},
		}
		saved, err := repos.MovieRepo.Upsert(ctx, initial)
		require.NoError(t, err)

		const filePath = "/incoming/URL-001.mp4"
		store := resultstore.New(1, []string{filePath})
		store.UpdateFileResult(filePath, &resultstore.MovieResult{
			Status:        models.JobStatusCompleted,
			Movie:         saved.Clone(),
			FileMatchInfo: models.FileMatchInfo{Path: filePath, Name: "URL-001.mp4", MovieID: "URL-001"},
		})
		pe := NewPosterEditor(store, repos.MovieRepo)
		require.NoError(t, pe.WithMovieEditLock("URL-001", func(m *LockedMovieOps) error {
			return m.UpdatePosterFromURL(ctx, "https://example.invalid/custom.jpg", "/api/v1/temp/posters/job1/URL-001.jpg?v=3")
		}))

		persisted, err := repos.MovieRepo.FindByContentID(ctx, "url-apply-001")
		require.NoError(t, err)
		assert.False(t, persisted.Poster.ShouldCropPoster, "DB row must clear ShouldCropPoster when poster URL is replaced")
	})

	t.Run("merged rescrape survives DB-backed apply", func(t *testing.T) {
		db := newActressEditTestDB(t)
		repos := db.Repositories()

		identity := models.Actress{FirstName: "Canonical", LastName: "Actress", Verified: true, Origin: "user"}
		require.NoError(t, repos.ActressRepo.Create(ctx, &identity))

		scraped := &models.Movie{
			ContentID: "rescrape-merge-001",
			ID:        "RSM-001",
			Title:     "Scraped Title",
			Poster: models.PosterState{
				PosterURL: "https://example.invalid/new-poster.jpg",
				CoverURL:  "https://example.invalid/new-cover.jpg",
			},
			Actresses: []models.Actress{identity},
			Credits:   []models.MovieCredit{{MovieContentID: "rescrape-merge-001", ActressID: identity.ID, CreditedName: "Canonical Actress", Actress: &identity}},
		}
		savedScraped, err := repos.MovieRepo.Upsert(ctx, scraped)
		require.NoError(t, err)

		existing := savedScraped.Clone()
		existing.Title = "Curated Review Title"
		existing.Poster.PosterURL = "https://example.invalid/old-poster.jpg"
		existing.Actresses = []models.Actress{{FirstName: "Imported", LastName: "Display"}}

		const filePath = "/incoming/RSM-001.mp4"
		store := resultstore.New(1, []string{filePath})
		store.UpdateFileResult(filePath, &resultstore.MovieResult{
			Status:        models.JobStatusCompleted,
			Movie:         existing,
			FileMatchInfo: models.FileMatchInfo{Path: filePath, Name: "RSM-001.mp4", MovieID: "RSM-001"},
		})

		rescrapeWF := &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: savedScraped.Clone(), Status: scrape.StatusCompleted}}
		rescrapeInputs := rescrapePhaseInputs{
			WF:        rescrapeWF,
			ResultMap: store,
			JobID:     models.NewJobID(),
			MovieRepo: repos.MovieRepo,
		}
		outcome, err := NewRescrapePhase().Rescrape(ctx, rescrapeInputs, RescrapeCmd{
			MovieID:      "RSM-001",
			FilePath:     filePath,
			MergeEnabled: true,
			Merge:        workflow.MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: false},
		})
		require.NoError(t, err)
		require.Equal(t, models.RescrapeStatusSuccess, outcome.Status)

		afterRescrape, err := store.GetMovieResult(filePath)
		require.NoError(t, err)

		applyWF := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: afterRescrape.Movie.Clone()}}
		applyInputs := makeApplyInputs(applyWF)
		applyInputs.MovieRepo = repos.MovieRepo
		applyInputs.Updater = store
		applyInputs.Results[filePath] = afterRescrape.Clone()

		NewApplyPhase().Run(ctx, applyInputs, ApplyPhaseConfig{Destination: t.TempDir()})

		cmd := applyWF.getLastCmd()
		require.NotNil(t, cmd.Movie)
		assert.Equal(t, "Curated Review Title", cmd.Movie.Title)
		assert.Equal(t, "https://example.invalid/new-poster.jpg", cmd.Movie.Poster.PosterURL)
		renderCredits, present := cmd.Movie.RenderingCredits()
		assert.True(t, present, "merged rescrape RenderingCredits projection must survive pre-apply DB refresh")
		require.Len(t, renderCredits, 2)
		assert.Equal(t, "Canonical", renderCredits[0].Actress.FirstName)
		assert.Equal(t, "Imported", renderCredits[1].Actress.FirstName)
	})

	t.Run("merged rescrape through familyKeyedResultMap persists only on authorized commit", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			wrapFamily  bool
			bumpRev     bool
			wantStatus  models.RescrapeStatus
			wantDBTitle string
		}{
			{
				name:        "family-locked authorized commit persists merged title",
				wrapFamily:  true,
				bumpRev:     false,
				wantStatus:  models.RescrapeStatusSuccess,
				wantDBTitle: "Curated Review Title",
			},
			{
				name:        "family-locked stale revision conflict does not overwrite DB",
				wrapFamily:  true,
				bumpRev:     true,
				wantStatus:  models.RescrapeStatusConflict,
				wantDBTitle: "Canonical DB Title",
			},
			{
				name:        "raw store stale revision conflict does not overwrite DB",
				wrapFamily:  false,
				bumpRev:     true,
				wantStatus:  models.RescrapeStatusConflict,
				wantDBTitle: "Canonical DB Title",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db := newActressEditTestDB(t)
				repos := db.Repositories()

				scraped := &models.Movie{
					ContentID: "rescrape-fence-001",
					ID:        "RSF-001",
					Title:     "Canonical DB Title",
					Poster:    models.PosterState{PosterURL: "https://example.invalid/new.jpg"},
				}
				savedScraped, err := repos.MovieRepo.Upsert(ctx, scraped)
				require.NoError(t, err)

				existing := savedScraped.Clone()
				existing.Title = "Curated Review Title"
				existing.Poster.PosterURL = "https://example.invalid/old.jpg"

				const filePath = "/incoming/RSF-001.mp4"
				store := resultstore.New(1, []string{filePath})
				store.UpdateFileResult(filePath, &resultstore.MovieResult{
					Status:        models.JobStatusCompleted,
					Movie:         existing,
					FileMatchInfo: models.FileMatchInfo{Path: filePath, Name: "RSF-001.mp4", MovieID: "RSF-001"},
				})

				var fam *movieFamily
				if tc.wrapFamily {
					fam = newMovieFamily(store, newKeyedMutexRegistry(), nil, "", "")
				}

				wf := &funcWorkflow{scrapeFn: func(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
					if tc.bumpRev {
						_ = store.AtomicUpdateFileResult(filePath, func(cur *resultstore.MovieResult) (*resultstore.MovieResult, error) {
							cur.Movie.Title = "Concurrent Winner Edit"
							return cur, nil
						})
					}
					return &scrape.ScrapeResult{Movie: savedScraped.Clone(), Status: scrape.StatusCompleted}, nil, nil
				}}

				outcome, err := NewRescrapePhase().Rescrape(ctx, rescrapePhaseInputs{
					WF:        wf,
					ResultMap: store,
					Family:    fam,
					JobID:     models.NewJobID(),
					MovieRepo: repos.MovieRepo,
				}, RescrapeCmd{
					MovieID:      "RSF-001",
					FilePath:     filePath,
					MergeEnabled: true,
					Merge:        workflow.MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: false},
				})
				require.NoError(t, err)
				require.Equal(t, tc.wantStatus, outcome.Status)

				persisted, err := repos.MovieRepo.FindByContentID(ctx, "rescrape-fence-001")
				require.NoError(t, err)
				assert.Equal(t, tc.wantDBTitle, persisted.Title)
			})
		}
	})

	t.Run("persistMergedRescrapeMovie handles upsert error and nil return without panicking", func(t *testing.T) {
		mv := &models.Movie{ContentID: "err-merge-001", ID: "EM-001", Title: "Title", RenderGeneration: 3}
		errRepo := rescrapeUpsertStubRepo{upsert: func(context.Context, *models.Movie) (*models.Movie, error) {
			return nil, errors.New("upsert boom")
		}}
		persistMergedRescrapeMovie(ctx, errRepo, mv, nil, nil)
		assert.Equal(t, int64(3), mv.RenderGeneration)

		nilRepo := rescrapeUpsertStubRepo{upsert: func(context.Context, *models.Movie) (*models.Movie, error) { return nil, nil }}
		persistMergedRescrapeMovie(ctx, nilRepo, mv, nil, nil)
		assert.Equal(t, int64(3), mv.RenderGeneration)
	})
}
