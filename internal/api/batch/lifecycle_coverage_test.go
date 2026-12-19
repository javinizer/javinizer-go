package batch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/testkit"

	workermocks "github.com/javinizer/javinizer-go/internal/mocks/worker"
)

func TestListBatchJobs_PersistedWithOpCounts(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/IPX-535.mp4"})
	setJobResult(job, "/path/to/IPX-535.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535.mp4", MovieID: "IPX-535"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "IPX-535", Title: "Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)
	deps.JobStore.PersistJob(job)

	router := gin.New()
	router.GET("/batch", listBatchJobs(testkit.GetTestRuntime(deps)))

	req := httptest.NewRequest("GET", "/batch", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, 200, w.Code)
	var resp contracts.BatchJobListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Jobs, 1)
	assert.Equal(t, job.GetID(), resp.Jobs[0].ID)
	assert.Equal(t, int64(0), resp.Jobs[0].OperationCount)
}

func TestListBatchJobs_MultiplePersistedJobs(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job1 := createJobWithWF(deps, cfg, []string{"/path/to/A-001.mp4"})
	setJobStatus(job1, models.JobStatusCompleted)
	deps.JobStore.PersistJob(job1)

	job2 := createJobWithWF(deps, cfg, []string{"/path/to/B-002.mp4"})
	setJobStatus(job2, models.JobStatusCompleted)
	deps.JobStore.PersistJob(job2)

	router := gin.New()
	router.GET("/batch", listBatchJobs(testkit.GetTestRuntime(deps)))

	req := httptest.NewRequest("GET", "/batch", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, 200, w.Code)
	var resp contracts.BatchJobListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Len(t, resp.Jobs, 2)
}

func TestListBatchJobs_ExcludedDataPersisted(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := deps.JobStore.CreateJobBatch([]string{"/path/to/IPX-700.mp4"})
	excludeFile(job, "/path/to/IPX-700.mp4")
	deps.JobStore.PersistJob(job)

	router := gin.New()
	router.GET("/batch", listBatchJobs(testkit.GetTestRuntime(deps)))

	req := httptest.NewRequest("GET", "/batch", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, 200, w.Code)
	var resp contracts.BatchJobListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Jobs, 1)
	// Excluded is deferred in listing — use GET /batch/{id} for excluded details
	assert.Equal(t, 1, resp.Total)
}

func TestListBatchJobs_ResultsParsedInPersistedJob(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	job := deps.JobStore.CreateJobBatch([]string{"/path/to/IPX-800.mp4"})
	setJobResult(job, "/path/to/IPX-800.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-800.mp4", MovieID: "IPX-800"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "IPX-800", Title: "Results Test"},
		StartedAt:     time.Now(),
	})
	setJobStatus(job, models.JobStatusCompleted)
	deps.JobStore.PersistJob(job)

	router := gin.New()
	router.GET("/batch", listBatchJobs(testkit.GetTestRuntime(deps)))

	req := httptest.NewRequest("GET", "/batch", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, 200, w.Code)
	var resp contracts.BatchJobListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Jobs, 1)
	// Results are deferred in listing — use GET /batch/{id}?include_data=true for full results
	assert.Equal(t, 1, resp.Total)
	assert.Equal(t, models.JobStatusCompleted, resp.Jobs[0].Status)
}

func TestCancelBatchJob_TerminalStatuses(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	tests := []struct {
		name   string
		status models.JobStatus
	}{
		{"already organized", models.JobStatusOrganized},
		{"already failed", models.JobStatusFailed},
		{"already cancelled", models.JobStatusCancelled},
		{"already reverted", models.JobStatusReverted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
			setJobStatus(job, tt.status)

			router := gin.New()
			router.POST("/batch/:id/cancel", cancelBatchJob(testkit.GetTestRuntime(deps)))

			req := httptest.NewRequest("POST", "/batch/"+job.GetID()+"/cancel", nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			assert.Equal(t, 400, w.Code)
			assert.Contains(t, w.Body.String(), "already")
		})
	}
}

func TestCleanupJobTempPosters_RemovesDir(t *testing.T) {
	fs := afero.NewMemMapFs()
	jobID := "test-job-cleanup"
	tempDir := "/tmp/testposters"
	posterDir := tempDir + "/posters/" + jobID
	require.NoError(t, fs.MkdirAll(posterDir, 0755))

	cleanupJobTempPosters(fs, jobID, tempDir)

	exists, _ := afero.DirExists(fs, posterDir)
	assert.False(t, exists)
}

func TestCleanupJobTempPosters_NonexistentDir(t *testing.T) {
	fs := afero.NewMemMapFs()
	cleanupJobTempPosters(fs, "no-such-job", "/tmp/nonexistent")
}

func TestProcessBulkRescrapeMovie_Error(t *testing.T) {
	ctx := context.Background()
	job := &stubControlledJob{rescrapeErr: fmt.Errorf("scrape error")}

	result := processBulkRescrapeMovie(ctx, "batch-test", "ABC-123", job, &contracts.BatchRescrapeRequest{})

	assert.Equal(t, models.RescrapeStatusFailed, result.Status)
	assert.Contains(t, result.Error, "Rescrape failed")
}

func TestProcessBulkRescrapeMovie_BadMergePreset(t *testing.T) {
	mockJob := workermocks.NewMockBatchJobInterface(t)
	out := processBulkRescrapeMovie(context.Background(), "batch-test", "MV-BM", mockJob, &contracts.BatchRescrapeRequest{Preset: "bogus"})
	require.Equal(t, models.RescrapeStatusFailed, out.Status)
	assert.Contains(t, out.Error, "invalid merge options")
}

func TestProcessBulkRescrapeMovie_GoneStatus(t *testing.T) {
	ctx := context.Background()
	job := &stubControlledJob{rescrapeResult: &worker.RescrapeResult{Status: models.RescrapeStatusGone}}

	result := processBulkRescrapeMovie(ctx, "batch-test", "ABC-123", job, &contracts.BatchRescrapeRequest{})

	assert.Equal(t, models.RescrapeStatusFailed, result.Status)
	assert.Contains(t, result.Error, "deleted during rescrape")
}

func TestProcessBulkRescrapeMovie_ConflictStatus(t *testing.T) {
	ctx := context.Background()
	job := &stubControlledJob{rescrapeResult: &worker.RescrapeResult{Status: models.RescrapeStatusConflict}}

	result := processBulkRescrapeMovie(ctx, "batch-test", "ABC-123", job, &contracts.BatchRescrapeRequest{})

	assert.Equal(t, models.RescrapeStatusFailed, result.Status)
	assert.Contains(t, result.Error, "Concurrent rescrape conflict")
}

func TestProcessBulkRescrapeMovie_FailedStatus(t *testing.T) {
	ctx := context.Background()
	job := &stubControlledJob{rescrapeResult: &worker.RescrapeResult{Status: models.RescrapeStatusFailed, Error: "no scraper results"}}

	result := processBulkRescrapeMovie(ctx, "batch-test", "ABC-123", job, &contracts.BatchRescrapeRequest{})

	assert.Equal(t, models.RescrapeStatusFailed, result.Status)
	assert.Equal(t, "no scraper results", result.Error)
}

func TestProcessBulkRescrapeMovie_SuccessStatus(t *testing.T) {
	ctx := context.Background()
	movie := &models.Movie{ID: "ABC-123", Title: "Test Movie"}
	job := &stubControlledJob{rescrapeResult: &worker.RescrapeResult{Status: models.RescrapeStatusSuccess, Movie: movie}}

	result := processBulkRescrapeMovie(ctx, "batch-test", "ABC-123", job, &contracts.BatchRescrapeRequest{})

	assert.Equal(t, models.RescrapeStatusSuccess, result.Status)
	assert.Equal(t, "ABC-123", result.Movie.ID)
}

// stubControlledJob implements worker.BatchJobInterface for processBulkRescrapeMovie tests.
type stubControlledJob struct {
	rescrapeResult *worker.RescrapeResult
	rescrapeErr    error
	status         *worker.BatchJobStatus // optional; nil by default preserves prior behavior
}

func (s *stubControlledJob) GetID() string                     { return "stub-job" }
func (s *stubControlledJob) GetProfileID() string              { return "" }
func (s *stubControlledJob) GetJobStatus() models.JobStatus    { return models.JobStatusCompleted }
func (s *stubControlledJob) GetStatus() *worker.BatchJobStatus { return s.status }
func (s *stubControlledJob) GetProgressCounts() worker.JobProgressCounts {
	if s.status == nil {
		return worker.JobProgressCounts{}
	}
	return worker.JobProgressCounts{
		TotalFiles:      s.status.TotalFiles,
		Completed:       s.status.Completed,
		Failed:          s.status.Failed,
		ApplyGeneration: s.status.ApplyGeneration,
	}
}
func (s *stubControlledJob) GetTempDir() string {
	if s.status != nil {
		return s.status.TempDir
	}
	return ""
}
func (s *stubControlledJob) MarkPersistedMovie(string, string, uint64) {}
func (s *stubControlledJob) GetMovieResult(fp string) (*resultstore.MovieResult, error) {
	if s.status != nil {
		return s.status.Results[fp], nil
	}
	return nil, nil
}
func (s *stubControlledJob) Subscribe() worker.JobEventSubscriber { return nil }
func (s *stubControlledJob) GetCurrentPhase() string              { return "" }
func (s *stubControlledJob) UpdateMovieFamily(context.Context, string, string, *models.Movie, worker.FamilySaveOptions) error {
	return nil
}
func (s *stubControlledJob) UpdateMovieFamilyWithEcho(context.Context, string, string, *models.Movie, worker.FamilySaveOptions) (*uint64, map[string]uint64, error) {
	return nil, nil, nil
}
func (s *stubControlledJob) ExcludeMovieFamily(context.Context, string) error { return nil }
func (s *stubControlledJob) WithMovieEditLock(_ string, fn func(*worker.LockedMovieOps) error) error {
	return fn(&worker.LockedMovieOps{})
}
func (s *stubControlledJob) FindFilePathsForMovieID(string) []string { return nil }
func (s *stubControlledJob) FindMovieResultForMovieID(string) (*resultstore.MovieResult, error) {
	return nil, nil
}
func (s *stubControlledJob) GetMovieResultsForMovieID(string) []*resultstore.MovieResult { return nil }
func (s *stubControlledJob) GetFileMatchInfosForMovieID(string) []models.FileMatchInfo   { return nil }
func (s *stubControlledJob) GetFileResultByResultID(string) (*resultstore.MovieResult, string, bool) {
	return nil, "", false
}
func (s *stubControlledJob) StartScrape(context.Context, []string, worker.ScrapePhaseConfig) error {
	return nil
}
func (s *stubControlledJob) StartApply(context.Context, worker.ApplyPhaseConfig) error { return nil }
func (s *stubControlledJob) Wait() error                                               { return nil }
func (s *stubControlledJob) Rescrape(_ context.Context, _ worker.RescrapeCmd) (*worker.RescrapeResult, error) {
	return s.rescrapeResult, s.rescrapeErr
}
func (s *stubControlledJob) RescrapeDeferred(_ context.Context, _ string, _ worker.RescrapeCmd) (*worker.RescrapeResult, error) {
	return s.rescrapeResult, s.rescrapeErr
}
func (s *stubControlledJob) FinalizeRescrapes(string)                                   {}
func (s *stubControlledJob) Cancel()                                                    {}
func (s *stubControlledJob) MarkReverted()                                              {}
func (s *stubControlledJob) Done() <-chan struct{}                                      { return nil }
func (s *stubControlledJob) SetWorkflow(workflow.WorkflowInterface)                     {} // Per DEEP-1: now on PhaseController
func (s *stubControlledJob) SetBatchCfg(worker.BatchJobConfig)                          {}
func (s *stubControlledJob) SetJobStatus(models.JobStatus)                              {}
func (s *stubControlledJob) SetOperationModeOverride(operationmode.OperationMode) error { return nil }
func (s *stubControlledJob) SetProfileID(string) error                                  { return nil }
func (s *stubControlledJob) SetPersistError(string)                                     {}
func (s *stubControlledJob) GetResults() []resultstore.MovieResult                      { return nil }

// JobEditor methods (required by BatchJobInterface)
func (s *stubControlledJob) UpdateMovie(context.Context, string, *models.Movie) error { return nil }
func (s *stubControlledJob) ExcludeFile(string)                                       {}
func (s *stubControlledJob) UpdatePosterCrop(string, string, *models.CropBounds, bool) error {
	return nil
}
func (s *stubControlledJob) UpdatePosterFromURL(context.Context, string, string, string) error {
	return nil
}
func (s *stubControlledJob) ApplyFieldOverride(context.Context, string, string, string) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
	return nil, nil, nil
}
func (s *stubControlledJob) ApplyFieldOverrideWithRevisions(context.Context, string, string, string) (*resultstore.MovieResult, *resultstore.ProvenanceData, map[string]uint64, error) {
	return nil, nil, nil, nil
}
func (s *stubControlledJob) GetProvenance(string) *resultstore.ProvenanceData { return nil }
