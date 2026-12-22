package batch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func seedProfileJob(t *testing.T, deps *core.APIDeps, fp, movieID, contentID, profileID string) (*worker.BatchJob, string) {
	t.Helper()
	seedFile(t, fp, "video")
	job := deps.JobStore.CreateJobBatch([]string{fp})
	require.NoError(t, job.Controller().SetProfileID(profileID))
	setJobResult(job, fp, &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: fp, MovieID: movieID}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: movieID, ContentID: contentID, Title: "Test Title"}, StartedAt: time.Now()})
	setJobStatus(job, models.JobStatusCompleted)
	require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
	return job, job.GetStatus().Results[fp].ResultID
}

func TestBatchScrape_WithProfileIDAndNotFound(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	r, deps, rt, src, dst := setupBatchProfileEnv(t)
	fp := seedFile(t, filepath.Join(src, "custom_888.mp4"), "video")
	pat := `(custom_\d+)`
	prof := seedProfileForBatch(t, deps, &profile.Profile{
		ID: "prof-scrape-1", Slug: "custom-scrape", Name: "Custom Scrape", DestinationDir: dst,
		Overrides: profile.ProfileOverrides{Matching: &profile.MatchingOverride{RegexEnabled: boolPtr(true), RegexPattern: &pat}},
	})
	assert.Equal(t, http.StatusNotFound, doJSON(t, r, http.MethodPost, "/api/v1/batch/scrape", contracts.BatchScrapeRequest{Files: []string{fp}, ProfileID: "missing-profile"}).Code)
	resp := postJSON[contracts.BatchScrapeResponse](t, r, "/api/v1/batch/scrape", contracts.BatchScrapeRequest{Files: []string{fp}, Destination: dst, ProfileID: "custom-scrape", SelectedScrapers: []string{"e2emock"}})
	require.NotEmpty(t, resp.JobID)
	job, ok := deps.JobStore.GetBatchJob(resp.JobID)
	require.True(t, ok)
	require.Eventually(t, func() bool {
		st := job.GetJobStatus()
		return st != models.JobStatusPending && st != models.JobStatusRunning
	}, 10*time.Second, 20*time.Millisecond)
	require.True(t, rt.WaitBackgroundTasks(10*time.Second))
	assert.Equal(t, prof.ID, job.GetProfileID())
	assert.Equal(t, "CUSTOM_888", job.GetStatus().Results[fp].FileMatchInfo.MovieID)
	persisted, err := deps.Repos.JobRepo.FindByID(context.Background(), resp.JobID)
	require.NoError(t, err)
	assert.Equal(t, prof.ID, persisted.ProfileID)
	full := mustUnmarshal[contracts.BatchJobResponse](t, doJSON(t, r, http.MethodGet, "/api/v1/batch/"+resp.JobID+"?include_data=true", nil))
	slim := mustUnmarshal[contracts.BatchJobResponseSlim](t, doJSON(t, r, http.MethodGet, "/api/v1/batch/"+resp.JobID, nil))
	assert.True(t, full.ProfileID == prof.ID && full.ProfileName == "Custom Scrape" && !full.ProfileMissing)
	assert.True(t, slim.ProfileID == prof.ID && slim.ProfileName == "Custom Scrape" && !slim.ProfileMissing)
}

func TestBatchJobProfileSwap_PreviewDisplayTitleCollisionAndDeletedFallback(t *testing.T) {
	r, deps, _, src, dst := setupBatchProfileEnv(t)
	mkProf := func(id, slug, name, tag string) *models.Profile {
		return seedProfileForBatch(t, deps, &profile.Profile{
			ID: id, Slug: slug, Name: name, DestinationDir: filepath.Join(dst, slug[len(slug)-1:]),
			Overrides: profile.ProfileOverrides{
				Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{DisplayTitle: strPtr("<ID> [" + tag + "-TITLE]"), FilenameTemplate: strPtr("<ID>." + strings.ToLower(tag) + ".nfo")}},
				Output:   &profile.OutputOverride{FolderFormat: strPtr("<ID> [" + tag + "]")},
			},
		})
	}
	profA, profB := mkProf("prof-a", "profile-a", "Profile A", "ALPHA"), mkProf("prof-b", "profile-b", "Profile B", "BETA")
	fp := filepath.Join(src, "IPX-555.mp4")
	job, rid := seedProfileJob(t, deps, fp, "IPX-555", "ipx00555", profA.ID)
	movie := job.GetStatus().Results[fp].Movie
	rawJob, ok := deps.JobStore.GetBatchJob(job.GetID())
	require.True(t, ok)

	setJobStatus(job, models.JobStatusRunning)
	assert.Equal(t, http.StatusConflict, doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{ProfileID: profB.ID}).Code)
	setJobStatus(job, models.JobStatusCompleted)
	assert.Equal(t, http.StatusNotFound, doJSON(t, r, http.MethodPatch, "/api/v1/batch/unknown-job/profile", contracts.UpdateJobProfileRequest{ProfileID: profB.ID}).Code)
	assert.Equal(t, http.StatusNotFound, doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{ProfileID: "does-not-exist"}).Code)

	checkPreview := func(folder, nfo, title string) {
		t.Helper()
		pr := postJSON[contracts.OrganizePreviewResponse](t, r, "/api/v1/batch/"+job.GetID()+"/results/"+rid+"/preview", contracts.OrganizePreviewRequest{Destination: dst})
		assert.True(t, pr.FolderName == folder && strings.Contains(pr.NFOPath, nfo))
		assert.Equal(t, title, postJSON[contracts.DisplayTitlePreviewResponse](t, r, "/api/v1/batch/"+job.GetID()+"/results/"+rid+"/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: contracts.MovieViewFromModel(movie)}).DisplayTitle)
		fw := doJSON(t, r, http.MethodGet, "/api/v1/batch/"+job.GetID()+"?include_data=true", nil)
		require.Equal(t, http.StatusOK, fw.Code)
		assert.Equal(t, title, mustUnmarshal[contracts.BatchJobResponse](t, fw).Results[fp].Movie.DisplayTitle)
	}
	checkPreview("IPX-555 [ALPHA]", "IPX-555.alpha.nfo", "IPX-555 [ALPHA-TITLE]")
	col := postJSON[contracts.VideoCollisionReviewResponse](t, r, "/api/v1/batch/"+job.GetID()+"/video-collisions", contracts.OrganizeRequest{Destination: dst})
	require.True(t, len(col.Items) == 1 && strings.Contains(col.Items[0].Destination, "IPX-555 [ALPHA]"))

	sw := doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{ProfileID: "profile-b"})
	require.Equal(t, http.StatusOK, sw.Code, sw.Body.String())
	swapResp := mustUnmarshal[contracts.UpdateJobProfileResponse](t, sw)
	assert.True(t, swapResp.ProfileID == profB.ID && swapResp.ProfileName == "Profile B" && swapResp.DestinationDir == filepath.Join(dst, "b") && rawJob.GetProfileID() == profB.ID)

	checkPreview("IPX-555 [BETA]", "IPX-555.beta.nfo", "IPX-555 [BETA-TITLE]")
	mw := doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/results/"+rid, contracts.UpdateMovieRequest{Movie: contracts.MovieViewFromModel(movie)})
	require.Equal(t, http.StatusOK, mw.Code)
	assert.Equal(t, "IPX-555 [BETA-TITLE]", mustUnmarshal[contracts.MovieResponse](t, mw).Movie.DisplayTitle)

	require.NoError(t, deps.Repos.ProfileRepo.Delete(context.Background(), profB.ID))
	fullMiss := mustUnmarshal[contracts.BatchJobResponse](t, doJSON(t, r, http.MethodGet, "/api/v1/batch/"+job.GetID()+"?include_data=true", nil))
	slimMiss := mustUnmarshal[contracts.BatchJobResponseSlim](t, doJSON(t, r, http.MethodGet, "/api/v1/batch/"+job.GetID(), nil))
	assert.True(t, fullMiss.ProfileMissing && slimMiss.ProfileMissing && fullMiss.ProfileName+slimMiss.ProfileName == "")
	checkPreview("IPX-555 [DEFAULT]", "IPX-555.default.nfo", "IPX-555 [DEFAULT-TITLE]")

	cw := doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{ProfileID: ""})
	require.Equal(t, http.StatusOK, cw.Code)
	cleared := mustUnmarshal[contracts.UpdateJobProfileResponse](t, cw)
	assert.Empty(t, cleared.ProfileID+cleared.ProfileName+cleared.DestinationDir)
	checkPreview("IPX-555 [DEFAULT]", "IPX-555.default.nfo", "IPX-555 [DEFAULT-TITLE]")
}

func TestListJobsUseCase_BatchProfileEnrichmentWithoutNPlusOne(t *testing.T) {
	r, deps, _, src, dst := setupBatchProfileEnv(t)
	prof := seedProfileForBatch(t, deps, &profile.Profile{ID: "prof-list", Slug: "list-profile", Name: "List Profile"})
	spy := &stubProfileRepo{ProfileRepositoryInterface: deps.Repos.ProfileRepo}
	deps.Repos.ProfileRepo = spy
	j1 := deps.JobStore.CreateJob([]string{filepath.Join(src, "A-001.mp4")}, &worker.JobConfig{ProfileID: prof.ID, Destination: dst})
	j2 := deps.JobStore.CreateJob([]string{filepath.Join(src, "A-002.mp4")}, &worker.JobConfig{ProfileID: "deleted-prof", Destination: dst})
	j3 := deps.JobStore.CreateJob([]string{filepath.Join(src, "A-003.mp4")}, &worker.JobConfig{ProfileID: "", Destination: dst})
	for _, j := range []worker.BatchJobInterface{j1, j2, j3} {
		j.SetJobStatus(models.JobStatusCompleted)
		require.NoError(t, deps.JobStore.PersistJobByID(j.GetID()))
	}
	w := doJSON(t, r, http.MethodGet, "/api/v1/batch?limit=50&offset=0", nil)
	require.Equal(t, http.StatusOK, w.Code)
	list := mustUnmarshal[contracts.BatchJobListResponse](t, w)
	require.True(t, list.Total == 3 && spy.listCalls.Load() == 1 && spy.findIDCalls.Load() == 0)
	byID := make(map[string]contracts.BatchJobResponse, len(list.Jobs))
	for _, it := range list.Jobs {
		byID[it.ID] = it
	}
	assert.True(t, byID[j1.GetID()].ProfileName == "List Profile" && !byID[j1.GetID()].ProfileMissing && byID[j2.GetID()].ProfileMissing && !byID[j3.GetID()].ProfileMissing)
}

func TestBatchHandlers_UseProfileSnapshotOnRescrapeUpdateOrganize(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	r, deps, rt, src, dst := setupBatchProfileEnv(t)
	enabled := true
	prof := seedProfileForBatch(t, deps, &profile.Profile{
		ID: "prof-apply", Slug: "apply-profile", Name: "Apply Profile",
		Overrides: profile.ProfileOverrides{
			Scrapers: &profile.ScrapersOverride{Priority: strSlicePtr("e2emock"), Overrides: map[string]*profile.ScraperSettingsOverride{"e2emock": {Enabled: &enabled}}},
			Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{DisplayTitle: strPtr("<ID> [E2E-PROF]"), FilenameTemplate: strPtr("<ID>.prof.nfo")}},
			Output:   &profile.OutputOverride{FolderFormat: strPtr("<ID> [APPLIED]")},
		},
	})
	fp := filepath.Join(src, "GOOD-777.mp4")
	job, rid := seedProfileJob(t, deps, fp, "GOOD-777", "good00777", prof.ID)
	require.Equal(t, http.StatusOK, doJSON(t, r, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/results/"+rid+"/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"e2emock"}, Force: true}).Code)
	bulk := postJSON[contracts.BulkRescrapeResponse](t, r, "/api/v1/batch/"+job.GetID()+"/movies/batch-rescrape", contracts.BulkRescrapeRequest{MovieIDs: []string{"GOOD-777"}, SelectedScrapers: []string{"e2emock"}, Force: true})
	require.True(t, bulk.Job != nil && bulk.Job.ProfileID == prof.ID && bulk.Job.ProfileName == "Apply Profile" && !bulk.Job.ProfileMissing)
	require.Equal(t, http.StatusOK, doJSON(t, r, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/update", contracts.UpdateRequest{SkipDownload: true, ForceOverwrite: true}).Code)
	live, ok := deps.JobStore.GetBatchJob(job.GetID())
	require.True(t, ok)
	require.NoError(t, live.Wait())
	require.FileExists(t, filepath.Join(src, "GOOD-777.prof.nfo"))
	require.Equal(t, http.StatusOK, doJSON(t, r, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/organize", contracts.OrganizeRequest{Destination: dst, CopyOnly: true, SkipNFO: true, SkipDownload: true}).Code)
	require.NoError(t, live.Wait())
	require.FileExists(t, filepath.Join(dst, "GOOD-777 [APPLIED]", "GOOD-777.mp4"))
	require.True(t, rt.WaitBackgroundTasks(10*time.Second))
}

func TestBatchProfile_SwapSyncsWorkerBatchConfigAndErrorPaths(t *testing.T) {
	r, deps, rt, src, dst := setupBatchProfileEnv(t)
	nfoOff, nfoOn := false, true
	profOff := seedProfileForBatch(t, deps, &profile.Profile{ID: "prof-nfo-off", Slug: "nfo-off", Name: "NFO Off", Overrides: profile.ProfileOverrides{Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{Enabled: &nfoOff, FilenameTemplate: strPtr("<ID>.off.nfo")}}}})
	profOn := seedProfileForBatch(t, deps, &profile.Profile{ID: "prof-nfo-on", Slug: "nfo-on", Name: "NFO On", Overrides: profile.ProfileOverrides{Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{Enabled: &nfoOn, FilenameTemplate: strPtr("<ID>.on.nfo")}}}})
	fp := filepath.Join(src, "SWAP-111.mp4")
	job, rid := seedProfileJob(t, deps, fp, "SWAP-111", "swap00111", profOff.ID)
	job.Controller().SetBatchCfg(worker.BatchJobConfig{MaxWorkers: 1, NFOEnabled: false})
	require.Equal(t, http.StatusOK, doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{ProfileID: profOn.ID}).Code)
	require.Equal(t, http.StatusOK, doJSON(t, r, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/update", contracts.UpdateRequest{SkipDownload: true, ForceOverwrite: true}).Code)
	live, ok := deps.JobStore.GetBatchJob(job.GetID())
	require.True(t, ok)
	require.NoError(t, live.Wait())
	require.FileExists(t, filepath.Join(src, "SWAP-111.on.nfo"))
	assert.Equal(t, http.StatusBadRequest, doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", "{bad").Code)
	require.NoError(t, deps.Repos.ProfileRepo.Create(context.Background(), &models.Profile{ID: "prof-corrupt-batch", Slug: "corrupt-batch", Name: "Corrupt Batch", Overrides: "{bad"}))
	assert.Equal(t, http.StatusBadRequest, doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{ProfileID: "prof-corrupt-batch"}).Code)

	origRepo, dbErr := deps.Repos.ProfileRepo, errors.New("profile repo error")
	deps.Repos.ProfileRepo = &stubProfileRepo{
		ProfileRepositoryInterface: origRepo,
		findByIDFn:                 func(context.Context, string) (*models.Profile, error) { return nil, dbErr },
		findByIDOrSlugNameFn:       func(context.Context, string) (*models.Profile, error) { return nil, dbErr },
		listFn:                     func(context.Context) ([]models.Profile, error) { return nil, dbErr },
	}
	enrichBatchJobResponse(context.Background(), nil, nil)
	enrichBatchJobSlimResponse(context.Background(), nil, nil)
	name, missing := resolveJobProfileMeta(context.Background(), nil, job.GetID(), profOn.ID)
	assert.True(t, name == "" && missing)
	name, missing = resolveJobProfileMeta(context.Background(), deps, job.GetID(), profOn.ID)
	assert.True(t, name == "" && !missing)
	listOut, err := ListJobsUseCase(context.Background(), deps, ListJobsInput{Limit: 10})
	require.NoError(t, err)
	assert.False(t, listOut.Jobs[0].ProfileMissing)

	base := "/api/v1/batch/" + job.GetID()
	for _, tc := range []struct {
		method, path string
		body         any
		want         int
	}{
		{http.MethodPost, base + "/organize", contracts.OrganizeRequest{Destination: dst}, 500},
		{http.MethodPost, base + "/update", contracts.UpdateRequest{}, 500},
		{http.MethodPost, base + "/video-collisions", contracts.OrganizeRequest{Destination: dst}, 500},
		{http.MethodPost, base + "/results/" + rid + "/preview", contracts.OrganizePreviewRequest{Destination: dst}, 500},
		{http.MethodPost, base + "/results/" + rid + "/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: contracts.MovieViewFromModel(&models.Movie{ID: "SWAP-111", Title: "T"})}, 500},
		{http.MethodPost, base + "/results/" + rid + "/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"r18dev"}}, 500},
		{http.MethodPost, base + "/movies/batch-rescrape", contracts.BulkRescrapeRequest{MovieIDs: []string{"SWAP-111"}, SelectedScrapers: []string{"r18dev"}}, 500},
		{http.MethodPost, base + "/results/" + rid + "/poster-crop", contracts.PosterCropRequest{Width: 10, Height: 10}, 500},
		{http.MethodPost, base + "/results/" + rid + "/poster-from-url", contracts.PosterFromURLRequest{URL: "http://127.0.0.1:9/x.jpg"}, 500},
		{http.MethodPost, base + "/cancel", nil, 400},
		{http.MethodGet, base + "?include_data=true", nil, 200},
		{http.MethodPatch, base + "/results/" + rid, contracts.UpdateMovieRequest{Movie: contracts.MovieViewFromModel(&models.Movie{ID: "SWAP-111", ContentID: "swap00111", Title: "Swap Movie"})}, 200},
	} {
		assert.Equal(t, tc.want, doJSON(t, r, tc.method, tc.path, tc.body).Code, tc.path)
	}

	deps.Repos.ProfileRepo = origRepo
	nilStoreSnap, err := snapshotForJobID(context.Background(), core.NewAPIRuntime(&core.APIDeps{CoreDeps: deps.CoreDeps}), job.GetID())
	require.True(t, err == nil && nilStoreSnap != nil)
	deps.Repos.ProfileRepo = &stubProfileRepo{ProfileRepositoryInterface: origRepo, findByIDFn: func(context.Context, string) (*models.Profile, error) { return nil, nil }}
	name, missing = resolveJobProfileMeta(context.Background(), deps, job.GetID(), profOn.ID)
	assert.True(t, name == "" && missing)

	var lookups atomic.Int32
	deps.Repos.ProfileRepo = &stubProfileRepo{
		ProfileRepositoryInterface: origRepo,
		findByIDOrSlugNameFn: func(ctx context.Context, q string) (*models.Profile, error) {
			if lookups.Add(1) == 2 {
				return nil, gorm.ErrRecordNotFound
			}
			return origRepo.FindByIDOrSlugOrName(ctx, q)
		},
	}
	require.Equal(t, http.StatusOK, doJSON(t, r, http.MethodPost, "/api/v1/batch/scrape", contracts.BatchScrapeRequest{Files: []string{fp}, ProfileID: profOn.ID, SelectedScrapers: []string{"unavailable"}}).Code)
	require.True(t, rt.WaitBackgroundTasks(10*time.Second))
	assert.Equal(t, int32(1), lookups.Load())

	deps.Repos.ProfileRepo = origRepo
	assert.Equal(t, http.StatusBadRequest, doJSON(t, r, http.MethodPost, "/api/v1/batch/scrape", contracts.BatchScrapeRequest{Files: []string{fp}, ProfileID: "prof-corrupt-batch"}).Code)
	_, err = StartScrapeUseCase(context.Background(), rt, StartScrapeInput{Files: []string{fp}, ProfileID: "does-not-exist"})
	require.ErrorIs(t, err, core.ErrProfileNotFound)

	badPat := `(unclosed[`
	profBad := seedProfileForBatch(t, deps, &profile.Profile{ID: "prof-bad-regex-batch", Slug: "bad-regex-batch", Name: "Bad Regex Batch", Overrides: profile.ProfileOverrides{Matching: &profile.MatchingOverride{RegexEnabled: boolPtr(true), RegexPattern: &badPat}}})
	require.NoError(t, job.Controller().SetProfileID(profBad.ID))
	assert.Equal(t, http.StatusOK, doJSON(t, r, http.MethodGet, base+"?include_data=true", nil).Code)
	require.NoError(t, job.Controller().SetProfileID(""))
	projectJobDisplayTitles(context.Background(), rt, job.GetStatus(), &contracts.BatchJobResponse{Results: map[string]*contracts.BatchFileResult{}})
	setJobStatus(job, models.JobStatusOrganized)
	require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
	assert.Equal(t, http.StatusOK, doJSON(t, r, http.MethodGet, base+"?include_data=true", nil).Code)

	origStore := deps.JobStore
	stubJob := &stubBatchJob{}
	deps.JobStore = &stubJobStore{JobStoreInterface: origStore, job: stubJob}
	for _, tc := range []struct {
		err  error
		want int
	}{{worker.ErrJobGone, 409}, {worker.ErrProfileUpdateNotAllowed, 409}, {errors.New("persist error"), 500}} {
		stubJob.setProfileIDFn = func(string) error { return tc.err }
		assert.Equal(t, tc.want, doJSON(t, r, http.MethodPatch, "/api/v1/batch/stub-job/profile", contracts.UpdateJobProfileRequest{}).Code)
	}
	deps.JobStore = origStore
	require.True(t, rt.WaitBackgroundTasks(10*time.Second))
}

func TestBatchProfile_ApplyRejectsOverlappingProfileSwap(t *testing.T) {
	nilSnap, nilPID, err := snapshotForJobWithProfileID(context.Background(), testkit.GetTestRuntime(createTestDeps(t, config.DefaultConfig(nil, nil), "")), nil)
	require.True(t, err == nil && nilSnap != nil && nilPID == "")
	for _, tc := range []struct {
		name, endpoint string
		body           func(string) any
	}{
		{"organize", "/organize", func(d string) any {
			return contracts.OrganizeRequest{Destination: d, CopyOnly: true, SkipDownload: true}
		}},
		{"update", "/update", func(string) any { return contracts.UpdateRequest{SkipDownload: true, ForceOverwrite: true} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, deps, _, src, dst := setupBatchProfileEnv(t)
			profA := seedProfileForBatch(t, deps, &profile.Profile{ID: "prof-overlap-a", Slug: "overlap-a", Name: "Overlap A", Overrides: profile.ProfileOverrides{Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{FilenameTemplate: strPtr("<ID>.a.nfo")}}}})
			profB := seedProfileForBatch(t, deps, &profile.Profile{ID: "prof-overlap-b", Slug: "overlap-b", Name: "Overlap B", Overrides: profile.ProfileOverrides{Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{FilenameTemplate: strPtr("<ID>.b.nfo")}}}})
			fp := filepath.Join(src, "OVERLAP-001.mp4")
			job, _ := seedProfileJob(t, deps, fp, "OVERLAP-001", "overlap001", profA.ID)
			origStore := deps.JobStore
			realJob, ok := origStore.GetBatchJob(job.GetID())
			require.True(t, ok)
			deps.JobStore = &stubJobStore{JobStoreInterface: origStore, job: wrapApplyJob{
				BatchJobInterface: realJob,
				startApplyFn: func(ctx context.Context, cfg worker.ApplyPhaseConfig) error {
					w := doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{ProfileID: profB.ID})
					if w.Code != http.StatusOK {
						return fmt.Errorf("unexpected swap status %d: %s", w.Code, w.Body.String())
					}
					return realJob.StartApply(ctx, cfg)
				},
			}}
			t.Cleanup(func() { deps.JobStore = origStore })
			w := doJSON(t, r, http.MethodPost, "/api/v1/batch/"+job.GetID()+tc.endpoint, tc.body(dst))
			require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
			assert.Equal(t, "APPLY_PROFILE_MISMATCH", mustUnmarshal[contracts.ErrorResponse](t, w).Code)
			assert.True(t, job.GetProfileID() == profB.ID && job.GetStatus().Status == models.JobStatusCompleted)
			assert.NoFileExists(t, filepath.Join(src, "OVERLAP-001.a.nfo"))
			assert.NoFileExists(t, filepath.Join(dst, "OVERLAP-001.a.nfo"))
		})
	}
}
