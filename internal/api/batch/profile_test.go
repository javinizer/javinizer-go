package batch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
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

func strPtrTest(v string) *string           { return &v }
func boolPtrTest(v bool) *bool              { return &v }
func strSlicePtrTest(v ...string) *[]string { s := append([]string{}, v...); return &s }

type countingProfileRepo struct {
	database.ProfileRepositoryInterface
	listCalls   atomic.Int32
	findIDCalls atomic.Int32
}

func (c *countingProfileRepo) List(ctx context.Context) ([]models.Profile, error) {
	c.listCalls.Add(1)
	return c.ProfileRepositoryInterface.List(ctx)
}

func (c *countingProfileRepo) FindByID(ctx context.Context, id string) (*models.Profile, error) {
	c.findIDCalls.Add(1)
	return c.ProfileRepositoryInterface.FindByID(ctx, id)
}

func setupBatchProfileEnv(t *testing.T) (*gin.Engine, *core.APIDeps, *core.APIRuntime, string, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	dstDir := filepath.Join(root, "dst")
	require.NoError(t, os.MkdirAll(srcDir, 0755))
	require.NoError(t, os.MkdirAll(dstDir, 0755))

	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = filepath.Join(root, "tmp")
	cfg.API.Security.AllowedDirectories = []string{root}
	cfg.Matching.RegexEnabled = true
	cfg.Matching.RegexPattern = `([A-Z]+-\d+)`
	cfg.Output.Template.FolderFormat = "<ID> [DEFAULT]"
	cfg.Output.Template.SubfolderFormat = []string{}
	cfg.Metadata.NFO.Format.FilenameTemplate = "<ID>.default.nfo"
	cfg.Metadata.NFO.Format.DisplayTitle = "<ID> [DEFAULT-TITLE]"

	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)

	router := gin.New()
	v1 := router.Group("/api/v1")
	RegisterRoutes(v1, rt)
	return router, deps, rt, srcDir, dstDir
}

func seedProfileForBatch(t *testing.T, deps *core.APIDeps, p *profile.Profile) *models.Profile {
	t.Helper()
	m, err := profile.EncodeModel(p)
	require.NoError(t, err)
	require.NoError(t, deps.Repos.ProfileRepo.Create(context.Background(), m))
	return m
}

func doJSONReq(router *gin.Engine, method, path string, payload any) *httptest.ResponseRecorder {
	var bodyBytes []byte
	if payload != nil {
		bodyBytes, _ = json.Marshal(payload)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(bodyBytes))
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestBatchScrapeProfileSelection(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	router, deps, rt, srcDir, _ := setupBatchProfileEnv(t)
	p := seedProfileForBatch(t, deps, &profile.Profile{
		ID: "selection", Slug: "selection", Name: "Selection",
		SelectedScrapers: []string{"unavailable"},
		Overrides: profile.ProfileOverrides{
			Scrapers: &profile.ScrapersOverride{Priority: strSlicePtrTest("e2emock")},
			Metadata: &profile.MetadataOverride{Priority: &config.PriorityConfig{Fields: map[string][]string{
				"poster_url": {"__skip__"},
				"cover_url":  {"__skip__"},
			}}},
		},
	})
	for i, tc := range []struct {
		name      string
		selection []string
		wantMovie bool
	}{
		{"inherit", nil, false},
		{"clear", []string{}, true},
		{"override", []string{"e2emock"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(srcDir, fmt.Sprintf("GOOD-%03d.mp4", i+1))
			require.NoError(t, os.WriteFile(file, []byte("video"), 0600))
			body := map[string]any{"files": []string{file}, "profile_id": p.ID}
			if tc.selection != nil {
				body["selected_scrapers"] = tc.selection
			}
			w := doJSONReq(router, http.MethodPost, "/api/v1/batch/scrape", body)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var resp contracts.BatchScrapeResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			require.True(t, rt.WaitBackgroundTasks(10*time.Second))
			job, ok := deps.JobStore.GetBatchJob(resp.JobID)
			require.True(t, ok)
			result := job.GetStatus().Results[file]
			require.NotNil(t, result)
			require.Equal(t, tc.wantMovie, result.Movie != nil, result.Error)
			if tc.wantMovie {
				require.Empty(t, result.Movie.Poster.PosterURL)
				require.Empty(t, result.Movie.Poster.CoverURL)
			}
		})
	}
}

func TestBatchScrape_WithProfileIDAndNotFound(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	router, deps, rt, srcDir, dstDir := setupBatchProfileEnv(t)

	filePath := filepath.Join(srcDir, "custom_888.mp4")
	require.NoError(t, os.WriteFile(filePath, []byte("video"), 0600))

	regexPattern := `(custom_\d+)`
	profModel := seedProfileForBatch(t, deps, &profile.Profile{
		ID:             "prof-scrape-1",
		Slug:           "custom-scrape",
		Name:           "Custom Scrape",
		DestinationDir: dstDir,
		Overrides: profile.ProfileOverrides{
			Matching: &profile.MatchingOverride{
				RegexEnabled: boolPtrTest(true),
				RegexPattern: &regexPattern,
			},
		},
	})

	wMissing := doJSONReq(router, http.MethodPost, "/api/v1/batch/scrape", contracts.BatchScrapeRequest{
		Files:     []string{filePath},
		ProfileID: "missing-profile",
	})
	assert.Equal(t, http.StatusNotFound, wMissing.Code)

	wOK := doJSONReq(router, http.MethodPost, "/api/v1/batch/scrape", contracts.BatchScrapeRequest{
		Files:            []string{filePath},
		Destination:      dstDir,
		ProfileID:        "custom-scrape",
		SelectedScrapers: []string{"e2emock"},
	})
	require.Equal(t, http.StatusOK, wOK.Code, wOK.Body.String())

	var scrapeResp contracts.BatchScrapeResponse
	require.NoError(t, json.Unmarshal(wOK.Body.Bytes(), &scrapeResp))
	require.NotEmpty(t, scrapeResp.JobID)

	job, ok := deps.JobStore.GetBatchJob(scrapeResp.JobID)
	require.True(t, ok)
	require.Eventually(t, func() bool {
		st := job.GetJobStatus()
		return st != models.JobStatusPending && st != models.JobStatusRunning
	}, 10*time.Second, 20*time.Millisecond)
	require.True(t, rt.WaitBackgroundTasks(10*time.Second))
	assert.Equal(t, profModel.ID, job.GetProfileID())

	status := job.GetStatus()
	result, exists := status.Results[filePath]
	require.True(t, exists)
	assert.Equal(t, "CUSTOM_888", result.FileMatchInfo.MovieID)

	persisted, err := deps.Repos.JobRepo.FindByID(context.Background(), scrapeResp.JobID)
	require.NoError(t, err)
	assert.Equal(t, profModel.ID, persisted.ProfileID)

	wFull := doJSONReq(router, http.MethodGet, "/api/v1/batch/"+scrapeResp.JobID+"?include_data=true", nil)
	require.Equal(t, http.StatusOK, wFull.Code)
	var fullResp contracts.BatchJobResponse
	require.NoError(t, json.Unmarshal(wFull.Body.Bytes(), &fullResp))
	assert.Equal(t, profModel.ID, fullResp.ProfileID)
	assert.Equal(t, "Custom Scrape", fullResp.ProfileName)
	assert.False(t, fullResp.ProfileMissing)

	wSlim := doJSONReq(router, http.MethodGet, "/api/v1/batch/"+scrapeResp.JobID, nil)
	require.Equal(t, http.StatusOK, wSlim.Code)
	var slimResp contracts.BatchJobResponseSlim
	require.NoError(t, json.Unmarshal(wSlim.Body.Bytes(), &slimResp))
	assert.Equal(t, profModel.ID, slimResp.ProfileID)
	assert.Equal(t, "Custom Scrape", slimResp.ProfileName)
	assert.False(t, slimResp.ProfileMissing)

	_ = rt
}

func TestBatchJobProfileSwap_PreviewDisplayTitleCollisionAndDeletedFallback(t *testing.T) {
	router, deps, _, srcDir, dstDir := setupBatchProfileEnv(t)

	profA := seedProfileForBatch(t, deps, &profile.Profile{
		ID:             "prof-a",
		Slug:           "profile-a",
		Name:           "Profile A",
		DestinationDir: filepath.Join(dstDir, "a"),
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{
				NFO: &profile.NFOOverride{
					DisplayTitle:     strPtrTest("<ID> [ALPHA-TITLE]"),
					FilenameTemplate: strPtrTest("<ID>.alpha.nfo"),
				},
			},
			Output: &profile.OutputOverride{
				FolderFormat: strPtrTest("<ID> [ALPHA]"),
			},
		},
	})
	profB := seedProfileForBatch(t, deps, &profile.Profile{
		ID:             "prof-b",
		Slug:           "profile-b",
		Name:           "Profile B",
		DestinationDir: filepath.Join(dstDir, "b"),
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{
				NFO: &profile.NFOOverride{
					DisplayTitle:     strPtrTest("<ID> [BETA-TITLE]"),
					FilenameTemplate: strPtrTest("<ID>.beta.nfo"),
				},
			},
			Output: &profile.OutputOverride{
				FolderFormat: strPtrTest("<ID> [BETA]"),
			},
		},
	})

	filePath := filepath.Join(srcDir, "IPX-555.mp4")
	require.NoError(t, os.WriteFile(filePath, []byte("video"), 0600))
	job := deps.JobStore.CreateJobBatch([]string{filePath})
	require.NoError(t, job.Controller().SetProfileID(profA.ID))
	rawJob, ok := deps.JobStore.GetBatchJob(job.GetID())
	require.True(t, ok)

	movie := &models.Movie{
		ID:        "IPX-555",
		ContentID: "ipx00555",
		Title:     "Test Title",
		Maker:     "IdeaPocket",
	}
	setJobResult(job, filePath, &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: filePath, MovieID: "IPX-555"},
		Status:        models.JobStatusCompleted,
		Movie:         movie,
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusRunning)

	wRunning := doJSONReq(router, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{
		ProfileID: profB.ID,
	})
	assert.Equal(t, http.StatusConflict, wRunning.Code)

	setJobStatus(job, models.JobStatusCompleted)
	require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))

	resultID := job.GetStatus().Results[filePath].ResultID

	wMissingJob := doJSONReq(router, http.MethodPatch, "/api/v1/batch/unknown-job/profile", contracts.UpdateJobProfileRequest{ProfileID: profB.ID})
	assert.Equal(t, http.StatusNotFound, wMissingJob.Code)

	wMissingProf := doJSONReq(router, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{ProfileID: "does-not-exist"})
	assert.Equal(t, http.StatusNotFound, wMissingProf.Code)

	checkPreview := func(wantFolder, wantNFO, wantDisplayTitle string) {
		t.Helper()
		wPrev := doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/results/"+resultID+"/preview", contracts.OrganizePreviewRequest{
			Destination: dstDir,
		})
		require.Equal(t, http.StatusOK, wPrev.Code, wPrev.Body.String())
		var prevResp contracts.OrganizePreviewResponse
		require.NoError(t, json.Unmarshal(wPrev.Body.Bytes(), &prevResp))
		assert.Equal(t, wantFolder, prevResp.FolderName)
		assert.Contains(t, prevResp.NFOPath, wantNFO)

		wTitle := doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/results/"+resultID+"/display-title-preview", contracts.DisplayTitlePreviewRequest{
			Movie: contracts.MovieViewFromModel(movie),
		})
		require.Equal(t, http.StatusOK, wTitle.Code, wTitle.Body.String())
		var titleResp contracts.DisplayTitlePreviewResponse
		require.NoError(t, json.Unmarshal(wTitle.Body.Bytes(), &titleResp))
		assert.Equal(t, wantDisplayTitle, titleResp.DisplayTitle)

		wJobFull := doJSONReq(router, http.MethodGet, "/api/v1/batch/"+job.GetID()+"?include_data=true", nil)
		require.Equal(t, http.StatusOK, wJobFull.Code, wJobFull.Body.String())
		var jobFullResp contracts.BatchJobResponse
		require.NoError(t, json.Unmarshal(wJobFull.Body.Bytes(), &jobFullResp))
		require.Contains(t, jobFullResp.Results, filePath)
		require.NotNil(t, jobFullResp.Results[filePath].Movie)
		assert.Equal(t, wantDisplayTitle, jobFullResp.Results[filePath].Movie.DisplayTitle)
	}

	checkPreview("IPX-555 [ALPHA]", "IPX-555.alpha.nfo", "IPX-555 [ALPHA-TITLE]")

	wCollisionA := doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/video-collisions", contracts.OrganizeRequest{
		Destination: dstDir,
	})
	require.Equal(t, http.StatusOK, wCollisionA.Code, wCollisionA.Body.String())
	var colA contracts.VideoCollisionReviewResponse
	require.NoError(t, json.Unmarshal(wCollisionA.Body.Bytes(), &colA))
	require.Len(t, colA.Items, 1)
	assert.Contains(t, colA.Items[0].Destination, "IPX-555 [ALPHA]")

	wSwapB := doJSONReq(router, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{
		ProfileID: "profile-b",
	})
	require.Equal(t, http.StatusOK, wSwapB.Code, wSwapB.Body.String())
	var swapBResp contracts.UpdateJobProfileResponse
	require.NoError(t, json.Unmarshal(wSwapB.Body.Bytes(), &swapBResp))
	assert.Equal(t, job.GetID(), swapBResp.JobID)
	assert.Equal(t, profB.ID, swapBResp.ProfileID)
	assert.Equal(t, "Profile B", swapBResp.ProfileName)
	assert.Equal(t, filepath.Join(dstDir, "b"), swapBResp.DestinationDir)
	assert.Equal(t, profB.ID, rawJob.GetProfileID())

	checkPreview("IPX-555 [BETA]", "IPX-555.beta.nfo", "IPX-555 [BETA-TITLE]")

	wPatchMovie := doJSONReq(router, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/results/"+resultID, contracts.UpdateMovieRequest{
		Movie: contracts.MovieViewFromModel(movie),
	})
	require.Equal(t, http.StatusOK, wPatchMovie.Code, wPatchMovie.Body.String())
	var patchMovieResp contracts.MovieResponse
	require.NoError(t, json.Unmarshal(wPatchMovie.Body.Bytes(), &patchMovieResp))
	assert.Equal(t, "IPX-555 [BETA-TITLE]", patchMovieResp.Movie.DisplayTitle)

	require.NoError(t, deps.Repos.ProfileRepo.Delete(context.Background(), profB.ID))

	wMissingMeta := doJSONReq(router, http.MethodGet, "/api/v1/batch/"+job.GetID()+"?include_data=true", nil)
	require.Equal(t, http.StatusOK, wMissingMeta.Code)
	var missingMetaResp contracts.BatchJobResponse
	require.NoError(t, json.Unmarshal(wMissingMeta.Body.Bytes(), &missingMetaResp))
	assert.Equal(t, profB.ID, missingMetaResp.ProfileID)
	assert.Equal(t, "", missingMetaResp.ProfileName)
	assert.True(t, missingMetaResp.ProfileMissing)

	wMissingSlim := doJSONReq(router, http.MethodGet, "/api/v1/batch/"+job.GetID(), nil)
	require.Equal(t, http.StatusOK, wMissingSlim.Code)
	var missingSlimResp contracts.BatchJobResponseSlim
	require.NoError(t, json.Unmarshal(wMissingSlim.Body.Bytes(), &missingSlimResp))
	assert.Equal(t, profB.ID, missingSlimResp.ProfileID)
	assert.Equal(t, "", missingSlimResp.ProfileName)
	assert.True(t, missingSlimResp.ProfileMissing)

	checkPreview("IPX-555 [DEFAULT]", "IPX-555.default.nfo", "IPX-555 [DEFAULT-TITLE]")

	wClear := doJSONReq(router, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{
		ProfileID: "",
	})
	require.Equal(t, http.StatusOK, wClear.Code, wClear.Body.String())
	var clearResp contracts.UpdateJobProfileResponse
	require.NoError(t, json.Unmarshal(wClear.Body.Bytes(), &clearResp))
	assert.Equal(t, "", clearResp.ProfileID)
	assert.Equal(t, "", clearResp.ProfileName)
	assert.Equal(t, "", clearResp.DestinationDir)

	checkPreview("IPX-555 [DEFAULT]", "IPX-555.default.nfo", "IPX-555 [DEFAULT-TITLE]")
}

func TestListJobsUseCase_BatchProfileEnrichmentWithoutNPlusOne(t *testing.T) {
	router, deps, _, srcDir, dstDir := setupBatchProfileEnv(t)

	prof := seedProfileForBatch(t, deps, &profile.Profile{
		ID:   "prof-list",
		Slug: "list-profile",
		Name: "List Profile",
	})
	spyRepo := &countingProfileRepo{ProfileRepositoryInterface: deps.Repos.ProfileRepo}
	deps.Repos.ProfileRepo = spyRepo

	j1 := deps.JobStore.CreateJob([]string{filepath.Join(srcDir, "A-001.mp4")}, &worker.JobConfig{ProfileID: prof.ID, Destination: dstDir})
	j2 := deps.JobStore.CreateJob([]string{filepath.Join(srcDir, "A-002.mp4")}, &worker.JobConfig{ProfileID: "deleted-prof", Destination: dstDir})
	j3 := deps.JobStore.CreateJob([]string{filepath.Join(srcDir, "A-003.mp4")}, &worker.JobConfig{ProfileID: "", Destination: dstDir})
	for _, j := range []worker.BatchJobInterface{j1, j2, j3} {
		j.SetJobStatus(models.JobStatusCompleted)
		require.NoError(t, deps.JobStore.PersistJobByID(j.GetID()))
	}

	wList := doJSONReq(router, http.MethodGet, "/api/v1/batch?limit=50&offset=0", nil)
	require.Equal(t, http.StatusOK, wList.Code, wList.Body.String())

	var listResp contracts.BatchJobListResponse
	require.NoError(t, json.Unmarshal(wList.Body.Bytes(), &listResp))
	require.Equal(t, 3, listResp.Total)
	assert.Equal(t, int32(1), spyRepo.listCalls.Load())
	assert.Equal(t, int32(0), spyRepo.findIDCalls.Load())

	byID := make(map[string]contracts.BatchJobResponse, len(listResp.Jobs))
	for _, item := range listResp.Jobs {
		byID[item.ID] = item
	}
	assert.Equal(t, prof.ID, byID[j1.GetID()].ProfileID)
	assert.Equal(t, "List Profile", byID[j1.GetID()].ProfileName)
	assert.False(t, byID[j1.GetID()].ProfileMissing)

	assert.Equal(t, "deleted-prof", byID[j2.GetID()].ProfileID)
	assert.Equal(t, "", byID[j2.GetID()].ProfileName)
	assert.True(t, byID[j2.GetID()].ProfileMissing)

	assert.Equal(t, "", byID[j3.GetID()].ProfileID)
	assert.Equal(t, "", byID[j3.GetID()].ProfileName)
	assert.False(t, byID[j3.GetID()].ProfileMissing)
}

func TestBatchHandlers_UseProfileSnapshotOnRescrapeUpdateOrganize(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	router, deps, rt, srcDir, dstDir := setupBatchProfileEnv(t)

	enabled := true
	prof := seedProfileForBatch(t, deps, &profile.Profile{
		ID:   "prof-apply",
		Slug: "apply-profile",
		Name: "Apply Profile",
		Overrides: profile.ProfileOverrides{
			Scrapers: &profile.ScrapersOverride{
				Priority: strSlicePtrTest("e2emock"),
				Overrides: map[string]*profile.ScraperSettingsOverride{
					"e2emock": {Enabled: &enabled},
				},
			},
			Metadata: &profile.MetadataOverride{
				NFO: &profile.NFOOverride{
					DisplayTitle:     strPtrTest("<ID> [E2E-PROF]"),
					FilenameTemplate: strPtrTest("<ID>.prof.nfo"),
				},
			},
			Output: &profile.OutputOverride{
				FolderFormat: strPtrTest("<ID> [APPLIED]"),
			},
		},
	})

	filePath := filepath.Join(srcDir, "GOOD-777.mp4")
	require.NoError(t, os.WriteFile(filePath, []byte("video"), 0600))
	job := deps.JobStore.CreateJobBatch([]string{filePath})
	require.NoError(t, job.Controller().SetProfileID(prof.ID))
	movie := &models.Movie{
		ID:        "GOOD-777",
		ContentID: "good00777",
		Title:     "Apply Movie",
	}
	setJobResult(job, filePath, &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: filePath, MovieID: "GOOD-777"},
		Status:        models.JobStatusCompleted,
		Movie:         movie,
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)
	require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
	resultID := job.GetStatus().Results[filePath].ResultID

	wRescrape := doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/results/"+resultID+"/rescrape", contracts.BatchRescrapeRequest{
		SelectedScrapers: []string{"e2emock"},
		Force:            true,
	})
	require.Equal(t, http.StatusOK, wRescrape.Code, wRescrape.Body.String())

	wBulk := doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/movies/batch-rescrape", contracts.BulkRescrapeRequest{
		MovieIDs:         []string{"GOOD-777"},
		SelectedScrapers: []string{"e2emock"},
		Force:            true,
	})
	require.Equal(t, http.StatusOK, wBulk.Code, wBulk.Body.String())
	var bulkResp contracts.BulkRescrapeResponse
	require.NoError(t, json.Unmarshal(wBulk.Body.Bytes(), &bulkResp))
	require.NotNil(t, bulkResp.Job)
	assert.Equal(t, prof.ID, bulkResp.Job.ProfileID)
	assert.Equal(t, "Apply Profile", bulkResp.Job.ProfileName)
	assert.False(t, bulkResp.Job.ProfileMissing)

	wUpdate := doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/update", contracts.UpdateRequest{
		SkipDownload:   true,
		ForceOverwrite: true,
	})
	require.Equal(t, http.StatusOK, wUpdate.Code, wUpdate.Body.String())
	live, ok := deps.JobStore.GetBatchJob(job.GetID())
	require.True(t, ok)
	require.NoError(t, live.Wait())
	_, err := os.Stat(filepath.Join(srcDir, "GOOD-777.prof.nfo"))
	require.NoError(t, err)

	wOrganize := doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/organize", contracts.OrganizeRequest{
		Destination:  dstDir,
		CopyOnly:     true,
		SkipNFO:      true,
		SkipDownload: true,
	})
	require.Equal(t, http.StatusOK, wOrganize.Code, wOrganize.Body.String())
	require.NoError(t, live.Wait())

	expectedDest := filepath.Join(dstDir, "GOOD-777 [APPLIED]", "GOOD-777.mp4")
	_, err = os.Stat(expectedDest)
	require.NoError(t, err)
	require.True(t, rt.WaitBackgroundTasks(10*time.Second))
}

func TestBatchProfile_PosterCropFromURLAndCancelUseProfileSnapshot(t *testing.T) {
	router, deps, _, srcDir, _ := setupBatchProfileEnv(t)

	profTempDir := deps.CoreDeps.GetConfig().System.TempDir
	maxPosterHeight := 200
	prof := seedProfileForBatch(t, deps, &profile.Profile{
		ID:   "prof-poster",
		Slug: "poster-profile",
		Name: "Poster Profile",
		Overrides: profile.ProfileOverrides{
			Output: &profile.OutputOverride{
				MaxPosterHeight: &maxPosterHeight,
			},
		},
	})

	filePath := filepath.Join(srcDir, "CROP-101.mp4")
	require.NoError(t, os.WriteFile(filePath, []byte("video"), 0600))
	job := deps.JobStore.CreateJobBatch([]string{filePath})
	require.NoError(t, job.Controller().SetProfileID(prof.ID))
	setJobResult(job, filePath, &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: filePath, MovieID: "CROP-101"},
		Status:        models.JobStatusCompleted,
		Movie: &models.Movie{
			ID:        "CROP-101",
			ContentID: "crop00101",
			Title:     "Poster Crop Movie",
		},
		StartedAt: time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)
	require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
	resultID := job.GetStatus().Results[filePath].ResultID

	fullPosterPath := filepath.Join(profTempDir, "posters", job.GetID(), "CROP-101-full.jpg")
	require.NoError(t, os.MkdirAll(filepath.Dir(fullPosterPath), 0755))
	img := image.NewRGBA(image.Rect(0, 0, 800, 600))
	for y := 0; y < 600; y++ {
		for x := 0; x < 800; x++ {
			img.Set(x, y, color.RGBA{R: 100, G: 120, B: 140, A: 255})
		}
	}
	f, err := os.Create(fullPosterPath)
	require.NoError(t, err)
	require.NoError(t, jpeg.Encode(f, img, &jpeg.Options{Quality: 90}))
	require.NoError(t, f.Close())

	wCrop := doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/results/"+resultID+"/poster-crop", contracts.PosterCropRequest{
		X: 100, Y: 50, Width: 300, Height: 450,
	})
	require.Equal(t, http.StatusOK, wCrop.Code, wCrop.Body.String())
	croppedPath := filepath.Join(profTempDir, "posters", job.GetID(), "CROP-101.jpg")
	cf, err := os.Open(croppedPath)
	require.NoError(t, err)
	cfgImg, err := jpeg.DecodeConfig(cf)
	_ = cf.Close()
	require.NoError(t, err)
	assert.Equal(t, 200, cfgImg.Height)

	wFromURL := doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/results/"+resultID+"/poster-from-url", contracts.PosterFromURLRequest{
		URL: "http://127.0.0.1:9/blocked.jpg",
	})
	assert.Equal(t, http.StatusBadRequest, wFromURL.Code)

	runningJob := deps.JobStore.CreateJobBatch([]string{filepath.Join(srcDir, "CANCEL-1.mp4")})
	require.NoError(t, runningJob.Controller().SetProfileID(prof.ID))
	runningPosterDir := filepath.Join(profTempDir, "posters", runningJob.GetID())
	require.NoError(t, os.MkdirAll(runningPosterDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(runningPosterDir, "tmp.jpg"), []byte("img"), 0600))
	setJobStatus(runningJob, models.JobStatusRunning)

	wCancel := doJSONReq(router, http.MethodPost, "/api/v1/batch/"+runningJob.GetID()+"/cancel", nil)
	require.Equal(t, http.StatusOK, wCancel.Code, wCancel.Body.String())
	require.Eventually(t, func() bool {
		_, statErr := os.Stat(runningPosterDir)
		return os.IsNotExist(statErr)
	}, 3*time.Second, 20*time.Millisecond)
}

func TestBatchProfile_SwapSyncsWorkerBatchConfigAndErrorPaths(t *testing.T) {
	gin.SetMode(gin.TestMode)
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	dstDir := filepath.Join(root, "dst")
	require.NoError(t, os.MkdirAll(srcDir, 0755))
	require.NoError(t, os.MkdirAll(dstDir, 0755))

	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = filepath.Join(root, "tmp")
	cfg.API.Security.AllowedDirectories = []string{root}
	cfg.Metadata.NFO.Feature.Enabled = false
	cfg.Output.Template.SubfolderFormat = []string{}

	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	router := gin.New()
	v1 := router.Group("/api/v1")
	RegisterRoutes(v1, rt)

	nfoFalse := false
	nfoTrue := true
	profOff := seedProfileForBatch(t, deps, &profile.Profile{
		ID:   "prof-nfo-off",
		Slug: "nfo-off",
		Name: "NFO Off",
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{
				NFO: &profile.NFOOverride{Enabled: &nfoFalse, FilenameTemplate: strPtrTest("<ID>.off.nfo")},
			},
		},
	})
	profOn := seedProfileForBatch(t, deps, &profile.Profile{
		ID:   "prof-nfo-on",
		Slug: "nfo-on",
		Name: "NFO On",
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{
				NFO: &profile.NFOOverride{Enabled: &nfoTrue, FilenameTemplate: strPtrTest("<ID>.on.nfo")},
			},
		},
	})

	filePath := filepath.Join(srcDir, "SWAP-111.mp4")
	require.NoError(t, os.WriteFile(filePath, []byte("video"), 0600))
	job := deps.JobStore.CreateJobBatch([]string{filePath})
	require.NoError(t, job.Controller().SetProfileID(profOff.ID))
	job.Controller().SetBatchCfg(worker.BatchJobConfig{MaxWorkers: 1, NFOEnabled: false})
	setJobResult(job, filePath, &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: filePath, MovieID: "SWAP-111"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "SWAP-111", ContentID: "swap00111", Title: "Swap Movie"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)
	require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))

	wSwap := doJSONReq(router, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{
		ProfileID: profOn.ID,
	})
	require.Equal(t, http.StatusOK, wSwap.Code, wSwap.Body.String())

	wUpdate := doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/update", contracts.UpdateRequest{
		SkipDownload:   true,
		ForceOverwrite: true,
	})
	require.Equal(t, http.StatusOK, wUpdate.Code, wUpdate.Body.String())
	live, ok := deps.JobStore.GetBatchJob(job.GetID())
	require.True(t, ok)
	require.NoError(t, live.Wait())
	_, err := os.Stat(filepath.Join(srcDir, "SWAP-111.on.nfo"))
	require.NoError(t, err)

	reqBad := httptest.NewRequest(http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", bytes.NewBufferString("{bad"))
	reqBad.Header.Set("Content-Type", "application/json")
	wBad := httptest.NewRecorder()
	router.ServeHTTP(wBad, reqBad)
	assert.Equal(t, http.StatusBadRequest, wBad.Code)

	require.NoError(t, deps.Repos.ProfileRepo.Create(context.Background(), &models.Profile{
		ID:        "prof-corrupt-batch",
		Slug:      "corrupt-batch",
		Name:      "Corrupt Batch",
		Overrides: "{bad",
	}))
	wCorrupt := doJSONReq(router, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{
		ProfileID: "prof-corrupt-batch",
	})
	assert.Equal(t, http.StatusBadRequest, wCorrupt.Code)

	dbErr := errors.New("profile repo error")
	faultRepo := &faultBatchProfileRepo{
		ProfileRepositoryInterface: deps.Repos.ProfileRepo,
		findByIDFn:                 func(context.Context, string) (*models.Profile, error) { return nil, dbErr },
		findByIDOrSlugNameFn:       func(context.Context, string) (*models.Profile, error) { return nil, dbErr },
		listFn:                     func(context.Context) ([]models.Profile, error) { return nil, dbErr },
	}
	origRepo := deps.Repos.ProfileRepo
	deps.Repos.ProfileRepo = faultRepo

	enrichBatchJobResponse(context.Background(), nil, nil)
	enrichBatchJobSlimResponse(context.Background(), nil, nil)
	name, missing := resolveJobProfileMeta(context.Background(), nil, job.GetID(), profOn.ID)
	assert.Equal(t, "", name)
	assert.True(t, missing)
	name, missing = resolveJobProfileMeta(context.Background(), deps, job.GetID(), profOn.ID)
	assert.Equal(t, "", name)
	assert.False(t, missing)

	listOut, listErr := ListJobsUseCase(context.Background(), deps, ListJobsInput{Limit: 10})
	require.NoError(t, listErr)
	require.NotEmpty(t, listOut.Jobs)
	assert.False(t, listOut.Jobs[0].ProfileMissing)

	assert.Equal(t, http.StatusInternalServerError, doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/organize", contracts.OrganizeRequest{Destination: dstDir}).Code)
	assert.Equal(t, http.StatusInternalServerError, doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/update", contracts.UpdateRequest{}).Code)
	assert.Equal(t, http.StatusInternalServerError, doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/video-collisions", contracts.OrganizeRequest{Destination: dstDir}).Code)
	resultID := job.GetStatus().Results[filePath].ResultID
	assert.Equal(t, http.StatusInternalServerError, doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/results/"+resultID+"/preview", contracts.OrganizePreviewRequest{Destination: dstDir}).Code)
	assert.Equal(t, http.StatusInternalServerError, doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/results/"+resultID+"/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: contracts.MovieViewFromModel(&models.Movie{ID: "SWAP-111", Title: "T"})}).Code)
	assert.Equal(t, http.StatusInternalServerError, doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/results/"+resultID+"/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"r18dev"}}).Code)
	assert.Equal(t, http.StatusInternalServerError, doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/movies/batch-rescrape", contracts.BulkRescrapeRequest{MovieIDs: []string{"SWAP-111"}, SelectedScrapers: []string{"r18dev"}}).Code)
	assert.Equal(t, http.StatusInternalServerError, doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/results/"+resultID+"/poster-crop", contracts.PosterCropRequest{X: 0, Y: 0, Width: 10, Height: 10}).Code)
	assert.Equal(t, http.StatusInternalServerError, doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/results/"+resultID+"/poster-from-url", contracts.PosterFromURLRequest{URL: "http://127.0.0.1:9/x.jpg"}).Code)
	assert.Equal(t, http.StatusBadRequest, doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/cancel", nil).Code)
	assert.Equal(t, http.StatusOK, doJSONReq(router, http.MethodGet, "/api/v1/batch/"+job.GetID()+"?include_data=true", nil).Code)
	assert.Equal(t, http.StatusOK, doJSONReq(router, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/results/"+resultID, contracts.UpdateMovieRequest{
		Movie: contracts.MovieViewFromModel(&models.Movie{ID: "SWAP-111", ContentID: "swap00111", Title: "Swap Movie"}),
	}).Code)

	deps.Repos.ProfileRepo = origRepo

	nilStoreSnap, err := snapshotForJobID(context.Background(), core.NewAPIRuntime(&core.APIDeps{CoreDeps: deps.CoreDeps}), job.GetID())
	require.NoError(t, err)
	require.NotNil(t, nilStoreSnap)

	nilRepo := &faultBatchProfileRepo{
		ProfileRepositoryInterface: origRepo,
		findByIDFn:                 func(context.Context, string) (*models.Profile, error) { return nil, nil },
	}
	deps.Repos.ProfileRepo = nilRepo
	name, missing = resolveJobProfileMeta(context.Background(), deps, job.GetID(), profOn.ID)
	assert.Equal(t, "", name)
	assert.True(t, missing)

	var lookupCount atomic.Int32
	deps.Repos.ProfileRepo = &faultBatchProfileRepo{
		ProfileRepositoryInterface: origRepo,
		findByIDOrSlugNameFn: func(ctx context.Context, q string) (*models.Profile, error) {
			if lookupCount.Add(1) == 2 {
				return nil, gorm.ErrRecordNotFound
			}
			return origRepo.FindByIDOrSlugOrName(ctx, q)
		},
	}
	wPinned := doJSONReq(router, http.MethodPost, "/api/v1/batch/scrape", contracts.BatchScrapeRequest{
		Files:            []string{filePath},
		ProfileID:        profOn.ID,
		SelectedScrapers: []string{"unavailable"},
	})
	require.Equal(t, http.StatusOK, wPinned.Code, wPinned.Body.String())
	require.True(t, rt.WaitBackgroundTasks(10*time.Second))
	assert.Equal(t, int32(1), lookupCount.Load())

	deps.Repos.ProfileRepo = origRepo

	wCorruptScrape := doJSONReq(router, http.MethodPost, "/api/v1/batch/scrape", contracts.BatchScrapeRequest{
		Files:     []string{filePath},
		ProfileID: "prof-corrupt-batch",
	})
	assert.Equal(t, http.StatusBadRequest, wCorruptScrape.Code)

	_, err = StartScrapeUseCase(context.Background(), rt, StartScrapeInput{
		Files:     []string{filePath},
		ProfileID: "does-not-exist",
	})
	require.ErrorIs(t, err, core.ErrProfileNotFound)

	badRegexEnabled := true
	badRegex := `(unclosed[`
	profBadRegex := seedProfileForBatch(t, deps, &profile.Profile{
		ID:   "prof-bad-regex-batch",
		Slug: "bad-regex-batch",
		Name: "Bad Regex Batch",
		Overrides: profile.ProfileOverrides{
			Matching: &profile.MatchingOverride{
				RegexEnabled: &badRegexEnabled,
				RegexPattern: &badRegex,
			},
		},
	})
	require.NoError(t, job.Controller().SetProfileID(profBadRegex.ID))
	assert.Equal(t, http.StatusOK, doJSONReq(router, http.MethodGet, "/api/v1/batch/"+job.GetID()+"?include_data=true", nil).Code)

	require.NoError(t, job.Controller().SetProfileID(""))
	statusCopy := job.GetStatus()
	projectJobDisplayTitles(context.Background(), rt, statusCopy, &contracts.BatchJobResponse{
		Results: map[string]*contracts.BatchFileResult{},
	})

	setJobStatus(job, models.JobStatusOrganized)
	require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
	assert.Equal(t, http.StatusOK, doJSONReq(router, http.MethodGet, "/api/v1/batch/"+job.GetID()+"?include_data=true", nil).Code)

	origJobStore := deps.JobStore
	stubJob := &profileErrControlledJob{stubControlledJob: &stubControlledJob{}}
	deps.JobStore = &profileErrJobStore{JobStoreInterface: origJobStore, job: stubJob}

	stubJob.setProfileIDErr = worker.ErrJobGone
	wGone := doJSONReq(router, http.MethodPatch, "/api/v1/batch/stub-job/profile", contracts.UpdateJobProfileRequest{
		ProfileID: "",
	})
	assert.Equal(t, http.StatusConflict, wGone.Code)

	stubJob.setProfileIDErr = worker.ErrProfileUpdateNotAllowed
	wLocked := doJSONReq(router, http.MethodPatch, "/api/v1/batch/stub-job/profile", contracts.UpdateJobProfileRequest{
		ProfileID: "",
	})
	assert.Equal(t, http.StatusConflict, wLocked.Code)

	stubJob.setProfileIDErr = errors.New("persist error")
	wPersistErr := doJSONReq(router, http.MethodPatch, "/api/v1/batch/stub-job/profile", contracts.UpdateJobProfileRequest{
		ProfileID: "",
	})
	assert.Equal(t, http.StatusInternalServerError, wPersistErr.Code)

	deps.JobStore = origJobStore
	require.True(t, rt.WaitBackgroundTasks(10*time.Second))
}

func TestBatchProfile_CancelSucceedsWhenProfileBecomesInvalid(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := config.DefaultConfig(nil, nil)
	cfg.Metadata.Translation.Enabled = true
	cfg.Metadata.Translation.Provider = "openai"
	cfg.Metadata.Translation.OpenAI.APIKey = "sk-test-initial"
	cfg.Metadata.Translation.OpenAI.Model = "gpt-4o-mini"

	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	router := gin.New()
	v1 := router.Group("/api/v1")
	RegisterRoutes(v1, rt)

	trEnabled := true
	trProvider := "openai"
	prof := seedProfileForBatch(t, deps, &profile.Profile{
		ID:   "prof-openai-running",
		Slug: "openai-running",
		Name: "OpenAI Running",
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{
				Translation: &profile.TranslationOverride{
					Enabled:  &trEnabled,
					Provider: &trProvider,
				},
			},
		},
	})

	job := deps.JobStore.CreateJobBatch([]string{"/incoming/CANCEL-001.mp4"})
	require.NoError(t, job.Controller().SetProfileID(prof.ID))
	setJobStatus(job, models.JobStatusRunning)

	reloadedCfg := cfg.Clone()
	reloadedCfg.Metadata.Translation.Enabled = false
	reloadedCfg.Metadata.Translation.OpenAI.APIKey = ""
	rt.ReplaceReloadable(reloadedCfg, rt.Snapshot().Registry())

	_, invalidErr := rt.SnapshotForProfile(context.Background(), prof.ID)
	require.Error(t, invalidErr)

	w := doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+"/cancel", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, models.JobStatusCancelled, job.GetStatus().Status)
}

func TestBatchProfile_SwapRejectedForOrganizedAndRevertedJobs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := config.DefaultConfig(nil, nil)
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	router := gin.New()
	v1 := router.Group("/api/v1")
	RegisterRoutes(v1, rt)

	profA := seedProfileForBatch(t, deps, &profile.Profile{ID: "prof-lock-a", Slug: "lock-a", Name: "Lock A"})
	profB := seedProfileForBatch(t, deps, &profile.Profile{ID: "prof-lock-b", Slug: "lock-b", Name: "Lock B"})

	for _, finalStatus := range []models.JobStatus{models.JobStatusOrganized, models.JobStatusReverted} {
		t.Run(string(finalStatus), func(t *testing.T) {
			job := deps.JobStore.CreateJobBatch([]string{"/incoming/LOCK-001.mp4"})
			require.NoError(t, job.Controller().SetProfileID(profA.ID))
			setJobStatus(job, finalStatus)
			require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))

			w := doJSONReq(router, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{
				ProfileID: profB.ID,
			})
			require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
			assert.Equal(t, profA.ID, job.GetProfileID())
		})
	}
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

func TestBatchProfile_ApplyRejectsOverlappingProfileSwap(t *testing.T) {
	gin.SetMode(gin.TestMode)
	nilSnap, nilProfileID, err := snapshotForJobWithProfileID(context.Background(), testkit.GetTestRuntime(createTestDeps(t, config.DefaultConfig(nil, nil), "")), nil)
	require.NoError(t, err)
	require.NotNil(t, nilSnap)
	assert.Equal(t, "", nilProfileID)

	for _, tc := range []struct {
		name     string
		endpoint string
		body     func(dstDir string) any
	}{
		{
			name:     "organize",
			endpoint: "/organize",
			body: func(dstDir string) any {
				return contracts.OrganizeRequest{Destination: dstDir, CopyOnly: true, SkipDownload: true}
			},
		},
		{
			name:     "update",
			endpoint: "/update",
			body: func(string) any {
				return contracts.UpdateRequest{SkipDownload: true, ForceOverwrite: true}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srcDir := t.TempDir()
			dstDir := t.TempDir()
			cfg := config.DefaultConfig(nil, nil)
			cfg.API.Security.AllowedDirectories = []string{srcDir, dstDir}
			cfg.Metadata.NFO.Feature.Enabled = true
			deps := createTestDeps(t, cfg, "")
			rt := testkit.GetTestRuntime(deps)
			router := gin.New()
			v1 := router.Group("/api/v1")
			RegisterRoutes(v1, rt)

			profA := seedProfileForBatch(t, deps, &profile.Profile{
				ID:   "prof-overlap-a",
				Slug: "overlap-a",
				Name: "Overlap A",
				Overrides: profile.ProfileOverrides{
					Metadata: &profile.MetadataOverride{
						NFO: &profile.NFOOverride{FilenameTemplate: strPtrTest("<ID>.a.nfo")},
					},
				},
			})
			profB := seedProfileForBatch(t, deps, &profile.Profile{
				ID:   "prof-overlap-b",
				Slug: "overlap-b",
				Name: "Overlap B",
				Overrides: profile.ProfileOverrides{
					Metadata: &profile.MetadataOverride{
						NFO: &profile.NFOOverride{FilenameTemplate: strPtrTest("<ID>.b.nfo")},
					},
				},
			})

			filePath := filepath.Join(srcDir, "OVERLAP-001.mp4")
			require.NoError(t, os.WriteFile(filePath, []byte("video"), 0600))
			job := deps.JobStore.CreateJobBatch([]string{filePath})
			require.NoError(t, job.Controller().SetProfileID(profA.ID))
			setJobResult(job, filePath, &resultstore.MovieResult{
				FileMatchInfo: models.FileMatchInfo{Path: filePath, MovieID: "OVERLAP-001"},
				Status:        models.JobStatusCompleted,
				Movie:         &models.Movie{ID: "OVERLAP-001", ContentID: "overlap001", Title: "Overlap Movie"},
				StartedAt:     time.Now(),
			})
			setJobStatus(job, models.JobStatusCompleted)
			require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))

			origJobStore := deps.JobStore
			realJob, ok := origJobStore.GetBatchJob(job.GetID())
			require.True(t, ok)
			wrappedJob := &swapBeforeApplyJob{
				BatchJobInterface: realJob,
				onStartApply: func() error {
					wSwap := doJSONReq(router, http.MethodPatch, "/api/v1/batch/"+job.GetID()+"/profile", contracts.UpdateJobProfileRequest{
						ProfileID: profB.ID,
					})
					if wSwap.Code != http.StatusOK {
						return fmt.Errorf("unexpected swap status %d: %s", wSwap.Code, wSwap.Body.String())
					}
					return nil
				},
			}
			deps.JobStore = &profileErrJobStore{JobStoreInterface: origJobStore, job: wrappedJob}
			t.Cleanup(func() { deps.JobStore = origJobStore })

			wApply := doJSONReq(router, http.MethodPost, "/api/v1/batch/"+job.GetID()+tc.endpoint, tc.body(dstDir))
			require.Equal(t, http.StatusConflict, wApply.Code, wApply.Body.String())
			var errResp contracts.ErrorResponse
			require.NoError(t, json.Unmarshal(wApply.Body.Bytes(), &errResp))
			assert.Equal(t, "APPLY_PROFILE_MISMATCH", errResp.Code)
			assert.Equal(t, profB.ID, job.GetProfileID())
			assert.Equal(t, models.JobStatusCompleted, job.GetStatus().Status)
			_, statErr := os.Stat(filepath.Join(srcDir, "OVERLAP-001.a.nfo"))
			assert.True(t, os.IsNotExist(statErr))
			_, dstStatErr := os.Stat(filepath.Join(dstDir, "OVERLAP-001.a.nfo"))
			assert.True(t, os.IsNotExist(dstStatErr))
		})
	}
}

type profileErrControlledJob struct {
	*stubControlledJob
	setProfileIDErr error
}

func (p *profileErrControlledJob) SetProfileID(string) error {
	return p.setProfileIDErr
}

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
