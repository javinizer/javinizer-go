package batch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

type countingProfileRepo struct {
	database.ProfileRepositoryInterface
	listCalls, findIDCalls atomic.Int32
}

func (c *countingProfileRepo) List(ctx context.Context) ([]models.Profile, error) {
	c.listCalls.Add(1)
	return c.ProfileRepositoryInterface.List(ctx)
}
func (c *countingProfileRepo) FindByID(ctx context.Context, id string) (*models.Profile, error) {
	c.findIDCalls.Add(1)
	return c.ProfileRepositoryInterface.FindByID(ctx, id)
}

type swapBeforeApplyJob struct {
	worker.BatchJobInterface
	onStartApply func() error
}

func (j *swapBeforeApplyJob) StartApply(ctx context.Context, cfg worker.ApplyPhaseConfig) error {
	if j.onStartApply != nil {
		if err := j.onStartApply(); err != nil {
			return err
		}
	}
	return j.BatchJobInterface.StartApply(ctx, cfg)
}

type profileErrControlledJob struct {
	*stubControlledJob
	setProfileIDErr error
}

func (p *profileErrControlledJob) SetProfileID(string) error { return p.setProfileIDErr }

type profileErrJobStore struct {
	worker.JobStoreInterface
	job worker.BatchJobInterface
}

func (s *profileErrJobStore) GetBatchJob(id string) (worker.BatchJobInterface, bool) {
	if id == s.job.GetID() {
		return s.job, true
	}
	return s.JobStoreInterface.GetBatchJob(id)
}

type faultBatchProfileRepo struct {
	database.ProfileRepositoryInterface
	listFn               func(context.Context) ([]models.Profile, error)
	findByIDFn           func(context.Context, string) (*models.Profile, error)
	findByIDOrSlugNameFn func(context.Context, string) (*models.Profile, error)
}

func (f *faultBatchProfileRepo) List(ctx context.Context) ([]models.Profile, error) {
	if f.listFn != nil {
		return f.listFn(ctx)
	}
	return f.ProfileRepositoryInterface.List(ctx)
}
func (f *faultBatchProfileRepo) FindByID(ctx context.Context, id string) (*models.Profile, error) {
	if f.findByIDFn != nil {
		return f.findByIDFn(ctx, id)
	}
	return f.ProfileRepositoryInterface.FindByID(ctx, id)
}
func (f *faultBatchProfileRepo) FindByIDOrSlugOrName(ctx context.Context, q string) (*models.Profile, error) {
	if f.findByIDOrSlugNameFn != nil {
		return f.findByIDOrSlugNameFn(ctx, q)
	}
	return f.ProfileRepositoryInterface.FindByIDOrSlugOrName(ctx, q)
}

func TestBatchScrape_WithProfileIDAndNotFound(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	r, deps, rt, src, dst := setupBatchProfileEnv(t)
	fp := filepath.Join(src, "custom_888.mp4")
	require.NoError(t, os.WriteFile(fp, []byte("video"), 0o600))
	pat := `(custom_\d+)`
	prof := seedProfileForBatch(t, deps, &profile.Profile{
		ID: "prof-scrape-1", Slug: "custom-scrape", Name: "Custom Scrape", DestinationDir: dst,
		Overrides: profile.ProfileOverrides{Matching: &profile.MatchingOverride{RegexEnabled: boolPtr(true), RegexPattern: &pat}},
	})
	assert.Equal(t, http.StatusNotFound, doJSON(t, r, http.MethodPost, "/api/v1/batch/scrape", contracts.BatchScrapeRequest{Files: []string{fp}, ProfileID: "missing-profile"}).Code)

	w := doJSON(t, r, http.MethodPost, "/api/v1/batch/scrape", contracts.BatchScrapeRequest{Files: []string{fp}, Destination: dst, ProfileID: "custom-scrape", SelectedScrapers: []string{"e2emock"}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	resp := mustUnmarshal[contracts.BatchScrapeResponse](t, w)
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
	assert.Equal(t, prof.ID, full.ProfileID)
	assert.Equal(t, "Custom Scrape", full.ProfileName)
	assert.False(t, full.ProfileMissing)
	assert.Equal(t, prof.ID, slim.ProfileID)
	assert.Equal(t, "Custom Scrape", slim.ProfileName)
	assert.False(t, slim.ProfileMissing)
}

func TestBatchJobProfileSwap_PreviewDisplayTitleCollisionAndDeletedFallback(t *testing.T) {
	r, deps, _, src, dst := setupBatchProfileEnv(t)
	profA := seedProfileForBatch(t, deps, &profile.Profile{
		ID: "prof-a", Slug: "profile-a", Name: "Profile A", DestinationDir: filepath.Join(dst, "a"),
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{DisplayTitle: strPtr("<ID> [ALPHA-TITLE]"), FilenameTemplate: strPtr("<ID>.alpha.nfo")}},
			Output:   &profile.OutputOverride{FolderFormat: strPtr("<ID> [ALPHA]")},
		},
	})
	profB := seedProfileForBatch(t, deps, &profile.Profile{
		ID: "prof-b", Slug: "profile-b", Name: "Profile B", DestinationDir: filepath.Join(dst, "b"),
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{DisplayTitle: strPtr("<ID> [BETA-TITLE]"), FilenameTemplate: strPtr("<ID>.beta.nfo")}},
			Output:   &profile.OutputOverride{FolderFormat: strPtr("<ID> [BETA]")},
		},
	})
	fp := filepath.Join(src, "IPX-555.mp4")
	require.NoError(t, os.WriteFile(fp, []byte("video"), 0o600))
	job := deps.JobStore.CreateJobBatch([]string{fp})
	require.NoError(t, job.Controller().SetProfileID(profA.ID))
	rawJob, ok := deps.JobStore.GetBatchJob(job.GetID())
	require.True(t, ok)
	movie := &models.Movie{ID: "IPX-555", ContentID: "ipx00555", Title: "Test Title", Maker: "IdeaPocket"}
	setJobResult(job, fp, &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: fp, MovieID: "IPX-555"}, Status: models.JobStatusCompleted, Movie: movie, StartedAt: time.Now()})
	setJobStatus(job, models.JobStatusRunning)
	assert.Equal(t, http.StatusConflict, doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{ProfileID: profB.ID}).Code)
	setJobStatus(job, models.JobStatusCompleted)
	require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
	rid := job.GetStatus().Results[fp].ResultID

	assert.Equal(t, http.StatusNotFound, doJSON(t, r, http.MethodPatch, "/api/v1/batch/unknown-job/profile", contracts.UpdateJobProfileRequest{ProfileID: profB.ID}).Code)
	assert.Equal(t, http.StatusNotFound, doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{ProfileID: "does-not-exist"}).Code)

	checkPreview := func(folder, nfo, title string) {
		t.Helper()
		pw := doJSON(t, r, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/results/"+rid+"/preview", contracts.OrganizePreviewRequest{Destination: dst})
		require.Equal(t, http.StatusOK, pw.Code, pw.Body.String())
		pr := mustUnmarshal[contracts.OrganizePreviewResponse](t, pw)
		assert.Equal(t, folder, pr.FolderName)
		assert.Contains(t, pr.NFOPath, nfo)
		tw := doJSON(t, r, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/results/"+rid+"/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: contracts.MovieViewFromModel(movie)})
		require.Equal(t, http.StatusOK, tw.Code, tw.Body.String())
		assert.Equal(t, title, mustUnmarshal[contracts.DisplayTitlePreviewResponse](t, tw).DisplayTitle)
		fw := doJSON(t, r, http.MethodGet, "/api/v1/batch/"+job.GetID()+"?include_data=true", nil)
		require.Equal(t, http.StatusOK, fw.Code, fw.Body.String())
		assert.Equal(t, title, mustUnmarshal[contracts.BatchJobResponse](t, fw).Results[fp].Movie.DisplayTitle)
	}

	checkPreview("IPX-555 [ALPHA]", "IPX-555.alpha.nfo", "IPX-555 [ALPHA-TITLE]")
	colW := doJSON(t, r, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/video-collisions", contracts.OrganizeRequest{Destination: dst})
	require.Equal(t, http.StatusOK, colW.Code, colW.Body.String())
	col := mustUnmarshal[contracts.VideoCollisionReviewResponse](t, colW)
	require.Len(t, col.Items, 1)
	assert.Contains(t, col.Items[0].Destination, "IPX-555 [ALPHA]")

	sw := doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{ProfileID: "profile-b"})
	require.Equal(t, http.StatusOK, sw.Code, sw.Body.String())
	swapResp := mustUnmarshal[contracts.UpdateJobProfileResponse](t, sw)
	assert.Equal(t, profB.ID, swapResp.ProfileID)
	assert.Equal(t, "Profile B", swapResp.ProfileName)
	assert.Equal(t, filepath.Join(dst, "b"), swapResp.DestinationDir)
	assert.Equal(t, profB.ID, rawJob.GetProfileID())

	checkPreview("IPX-555 [BETA]", "IPX-555.beta.nfo", "IPX-555 [BETA-TITLE]")
	mw := doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/results/"+rid, contracts.UpdateMovieRequest{Movie: contracts.MovieViewFromModel(movie)})
	require.Equal(t, http.StatusOK, mw.Code, mw.Body.String())
	assert.Equal(t, "IPX-555 [BETA-TITLE]", mustUnmarshal[contracts.MovieResponse](t, mw).Movie.DisplayTitle)

	require.NoError(t, deps.Repos.ProfileRepo.Delete(context.Background(), profB.ID))
	fullMiss := mustUnmarshal[contracts.BatchJobResponse](t, doJSON(t, r, http.MethodGet, "/api/v1/batch/"+job.GetID()+"?include_data=true", nil))
	slimMiss := mustUnmarshal[contracts.BatchJobResponseSlim](t, doJSON(t, r, http.MethodGet, "/api/v1/batch/"+job.GetID(), nil))
	assert.True(t, fullMiss.ProfileMissing && slimMiss.ProfileMissing)
	assert.Empty(t, fullMiss.ProfileName+slimMiss.ProfileName)
	checkPreview("IPX-555 [DEFAULT]", "IPX-555.default.nfo", "IPX-555 [DEFAULT-TITLE]")

	cw := doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{ProfileID: ""})
	require.Equal(t, http.StatusOK, cw.Code, cw.Body.String())
	cleared := mustUnmarshal[contracts.UpdateJobProfileResponse](t, cw)
	assert.Empty(t, cleared.ProfileID+cleared.ProfileName+cleared.DestinationDir)
	checkPreview("IPX-555 [DEFAULT]", "IPX-555.default.nfo", "IPX-555 [DEFAULT-TITLE]")
}

func TestListJobsUseCase_BatchProfileEnrichmentWithoutNPlusOne(t *testing.T) {
	r, deps, _, src, dst := setupBatchProfileEnv(t)
	prof := seedProfileForBatch(t, deps, &profile.Profile{ID: "prof-list", Slug: "list-profile", Name: "List Profile"})
	spy := &countingProfileRepo{ProfileRepositoryInterface: deps.Repos.ProfileRepo}
	deps.Repos.ProfileRepo = spy
	j1 := deps.JobStore.CreateJob([]string{filepath.Join(src, "A-001.mp4")}, &worker.JobConfig{ProfileID: prof.ID, Destination: dst})
	j2 := deps.JobStore.CreateJob([]string{filepath.Join(src, "A-002.mp4")}, &worker.JobConfig{ProfileID: "deleted-prof", Destination: dst})
	j3 := deps.JobStore.CreateJob([]string{filepath.Join(src, "A-003.mp4")}, &worker.JobConfig{ProfileID: "", Destination: dst})
	for _, j := range []worker.BatchJobInterface{j1, j2, j3} {
		j.SetJobStatus(models.JobStatusCompleted)
		require.NoError(t, deps.JobStore.PersistJobByID(j.GetID()))
	}
	w := doJSON(t, r, http.MethodGet, "/api/v1/batch?limit=50&offset=0", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	list := mustUnmarshal[contracts.BatchJobListResponse](t, w)
	require.Equal(t, 3, list.Total)
	assert.Equal(t, int32(1), spy.listCalls.Load())
	assert.Zero(t, spy.findIDCalls.Load())
	byID := make(map[string]contracts.BatchJobResponse, len(list.Jobs))
	for _, it := range list.Jobs {
		byID[it.ID] = it
	}
	assert.Equal(t, "List Profile", byID[j1.GetID()].ProfileName)
	assert.False(t, byID[j1.GetID()].ProfileMissing)
	assert.True(t, byID[j2.GetID()].ProfileMissing)
	assert.False(t, byID[j3.GetID()].ProfileMissing)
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
	require.NoError(t, os.WriteFile(fp, []byte("video"), 0o600))
	job := deps.JobStore.CreateJobBatch([]string{fp})
	require.NoError(t, job.Controller().SetProfileID(prof.ID))
	setJobResult(job, fp, &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: fp, MovieID: "GOOD-777"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "GOOD-777", ContentID: "good00777", Title: "Apply Movie"}, StartedAt: time.Now()})
	setJobStatus(job, models.JobStatusCompleted)
	require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
	rid := job.GetStatus().Results[fp].ResultID

	require.Equal(t, http.StatusOK, doJSON(t, r, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/results/"+rid+"/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"e2emock"}, Force: true}).Code)
	bw := doJSON(t, r, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/movies/batch-rescrape", contracts.BulkRescrapeRequest{MovieIDs: []string{"GOOD-777"}, SelectedScrapers: []string{"e2emock"}, Force: true})
	require.Equal(t, http.StatusOK, bw.Code, bw.Body.String())
	bulk := mustUnmarshal[contracts.BulkRescrapeResponse](t, bw)
	require.NotNil(t, bulk.Job)
	assert.Equal(t, prof.ID, bulk.Job.ProfileID)
	assert.Equal(t, "Apply Profile", bulk.Job.ProfileName)
	assert.False(t, bulk.Job.ProfileMissing)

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
	root := t.TempDir()
	src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
	require.NoError(t, os.MkdirAll(src, 0o755))
	require.NoError(t, os.MkdirAll(dst, 0o755))
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = filepath.Join(root, "tmp")
	cfg.API.Security.AllowedDirectories = []string{root}
	cfg.Metadata.NFO.Feature.Enabled = false
	cfg.Output.Template.SubfolderFormat = []string{}
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	r := gin.New()
	RegisterRoutes(r.Group("/api/v1"), rt)
	nfoOff, nfoOn := false, true
	profOff := seedProfileForBatch(t, deps, &profile.Profile{ID: "prof-nfo-off", Slug: "nfo-off", Name: "NFO Off", Overrides: profile.ProfileOverrides{Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{Enabled: &nfoOff, FilenameTemplate: strPtr("<ID>.off.nfo")}}}})
	profOn := seedProfileForBatch(t, deps, &profile.Profile{ID: "prof-nfo-on", Slug: "nfo-on", Name: "NFO On", Overrides: profile.ProfileOverrides{Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{Enabled: &nfoOn, FilenameTemplate: strPtr("<ID>.on.nfo")}}}})
	fp := filepath.Join(src, "SWAP-111.mp4")
	require.NoError(t, os.WriteFile(fp, []byte("video"), 0o600))
	job := deps.JobStore.CreateJobBatch([]string{fp})
	require.NoError(t, job.Controller().SetProfileID(profOff.ID))
	job.Controller().SetBatchCfg(worker.BatchJobConfig{MaxWorkers: 1, NFOEnabled: false})
	setJobResult(job, fp, &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: fp, MovieID: "SWAP-111"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "SWAP-111", ContentID: "swap00111", Title: "Swap Movie"}, StartedAt: time.Now()})
	setJobStatus(job, models.JobStatusCompleted)
	require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))

	require.Equal(t, http.StatusOK, doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{ProfileID: profOn.ID}).Code)
	require.Equal(t, http.StatusOK, doJSON(t, r, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/update", contracts.UpdateRequest{SkipDownload: true, ForceOverwrite: true}).Code)
	live, ok := deps.JobStore.GetBatchJob(job.GetID())
	require.True(t, ok)
	require.NoError(t, live.Wait())
	require.FileExists(t, filepath.Join(src, "SWAP-111.on.nfo"))
	assert.Equal(t, http.StatusBadRequest, doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", "{bad").Code)
	require.NoError(t, deps.Repos.ProfileRepo.Create(context.Background(), &models.Profile{ID: "prof-corrupt-batch", Slug: "corrupt-batch", Name: "Corrupt Batch", Overrides: "{bad"}))
	assert.Equal(t, http.StatusBadRequest, doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{ProfileID: "prof-corrupt-batch"}).Code)

	origRepo := deps.Repos.ProfileRepo
	dbErr := errors.New("profile repo error")
	deps.Repos.ProfileRepo = &faultBatchProfileRepo{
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

	rid := job.GetStatus().Results[fp].ResultID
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
	require.NoError(t, err)
	require.NotNil(t, nilStoreSnap)

	deps.Repos.ProfileRepo = &faultBatchProfileRepo{ProfileRepositoryInterface: origRepo, findByIDFn: func(context.Context, string) (*models.Profile, error) { return nil, nil }}
	name, missing = resolveJobProfileMeta(context.Background(), deps, job.GetID(), profOn.ID)
	assert.True(t, name == "" && missing)

	var lookups atomic.Int32
	deps.Repos.ProfileRepo = &faultBatchProfileRepo{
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
	stubJob := &profileErrControlledJob{stubControlledJob: &stubControlledJob{}}
	deps.JobStore = &profileErrJobStore{JobStoreInterface: origStore, job: stubJob}
	for _, tc := range []struct {
		err  error
		want int
	}{{worker.ErrJobGone, 409}, {worker.ErrProfileUpdateNotAllowed, 409}, {errors.New("persist error"), 500}} {
		stubJob.setProfileIDErr = tc.err
		assert.Equal(t, tc.want, doJSON(t, r, http.MethodPatch, "/api/v1/batch/stub-job/profile", contracts.UpdateJobProfileRequest{}).Code)
	}
	deps.JobStore = origStore
	require.True(t, rt.WaitBackgroundTasks(10*time.Second))
}

func TestBatchProfile_ApplyRejectsOverlappingProfileSwap(t *testing.T) {
	nilSnap, nilPID, err := snapshotForJobWithProfileID(context.Background(), testkit.GetTestRuntime(createTestDeps(t, config.DefaultConfig(nil, nil), "")), nil)
	require.NoError(t, err)
	require.NotNil(t, nilSnap)
	assert.Empty(t, nilPID)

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
			require.NoError(t, os.WriteFile(fp, []byte("video"), 0o600))
			job := deps.JobStore.CreateJobBatch([]string{fp})
			require.NoError(t, job.Controller().SetProfileID(profA.ID))
			setJobResult(job, fp, &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: fp, MovieID: "OVERLAP-001"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "OVERLAP-001", ContentID: "overlap001", Title: "Overlap Movie"}, StartedAt: time.Now()})
			setJobStatus(job, models.JobStatusCompleted)
			require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
			origStore := deps.JobStore
			realJob, ok := origStore.GetBatchJob(job.GetID())
			require.True(t, ok)
			deps.JobStore = &profileErrJobStore{JobStoreInterface: origStore, job: &swapBeforeApplyJob{
				BatchJobInterface: realJob,
				onStartApply: func() error {
					w := doJSON(t, r, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{ProfileID: profB.ID})
					if w.Code != http.StatusOK {
						return fmt.Errorf("unexpected swap status %d: %s", w.Code, w.Body.String())
					}
					return nil
				},
			}}
			t.Cleanup(func() { deps.JobStore = origStore })
			w := doJSON(t, r, http.MethodPost, "/api/v1/batch/"+job.GetID()+tc.endpoint, tc.body(dst))
			require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
			assert.Equal(t, "APPLY_PROFILE_MISMATCH", mustUnmarshal[contracts.ErrorResponse](t, w).Code)
			assert.Equal(t, profB.ID, job.GetProfileID())
			assert.Equal(t, models.JobStatusCompleted, job.GetStatus().Status)
			assert.NoFileExists(t, filepath.Join(src, "OVERLAP-001.a.nfo"))
			assert.NoFileExists(t, filepath.Join(dst, "OVERLAP-001.a.nfo"))
		})
	}
}
