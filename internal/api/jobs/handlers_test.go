package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	mockpkg "github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker"
)

func TestListOperations(t *testing.T) {
	tests := []struct {
		name           string
		setupFn        func(*testing.T, *core.APIDeps) string // returns the job ID to use
		expectedStatus int
		validateFn     func(*testing.T, []byte)
	}{
		{
			name: "valid job with operations",
			setupFn: func(t *testing.T, deps *core.APIDeps) string {
				return seedJobsData(t, deps)
			},
			expectedStatus: http.StatusOK,
			validateFn: func(t *testing.T, body []byte) {
				var resp contracts.OperationListResponse
				require.NoError(t, json.Unmarshal(body, &resp))
				assert.Equal(t, models.JobStatusOrganized, resp.JobStatus)
				assert.Equal(t, int64(3), resp.Total)
				assert.Len(t, resp.Operations, 3)

				// Verify each contracts.OperationItem has required fields populated
				for _, op := range resp.Operations {
					assert.NotZero(t, op.ID, "operation ID should be non-zero")
					assert.NotEmpty(t, op.MovieID, "movie_id should be populated")
					assert.NotEmpty(t, op.OriginalPath, "original_path should be populated")
					assert.NotEmpty(t, op.NewPath, "new_path should be populated")
					assert.NotEmpty(t, op.OperationType, "operation_type should be populated")
					assert.NotEmpty(t, op.RevertStatus, "revert_status should be populated")
					assert.NotEmpty(t, op.CreatedAt, "created_at should be populated")
				}
			},
		},
		{
			name: "non-existent job",
			setupFn: func(t *testing.T, deps *core.APIDeps) string {
				return "nonexistent-id"
			},
			expectedStatus: http.StatusNotFound,
			validateFn: func(t *testing.T, body []byte) {
				var errResp contracts.ErrorResponse
				require.NoError(t, json.Unmarshal(body, &errResp))
				assert.Equal(t, "Job not found", errResp.Error)
			},
		},
		{
			name: "job with no operations",
			setupFn: func(t *testing.T, deps *core.APIDeps) string {
				job := createTestJob(t, deps, models.JobStatusOrganized)
				return job.ID
			},
			expectedStatus: http.StatusOK,
			validateFn: func(t *testing.T, body []byte) {
				var resp contracts.OperationListResponse
				require.NoError(t, json.Unmarshal(body, &resp))
				assert.Empty(t, resp.Operations)
				assert.Equal(t, int64(0), resp.Total)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deps, db := setupJobsTestDeps(t)
			defer func() { _ = db.Close() }()

			jobID := tt.setupFn(t, deps)

			router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id/operations", listOperations(newTestJobDeps(deps)))

			w := performRequest(router, http.MethodGet, "/api/v1/jobs/"+jobID+"/operations", nil)

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.validateFn != nil {
				tt.validateFn(t, w.Body.Bytes())
			}
		})
	}
}

func TestListJobs_EmptyDatabase(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	router := newTestRouter(http.MethodGet, "/api/v1/jobs", listJobs(newTestJobDeps(deps)))

	w := performRequest(router, http.MethodGet, "/api/v1/jobs", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp contracts.JobListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Empty(t, resp.Jobs)
}

func TestGetJob_WithOpAndRevertCounts(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	svc := newTestJobDeps(deps)
	jobID := seedJobsData(t, deps)

	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id", getJob(svc))

	w := performRequest(router, http.MethodGet, "/api/v1/jobs/"+jobID, nil)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp contracts.JobListItem
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, jobID, resp.ID)
	assert.Equal(t, int64(3), resp.OperationCount)
	assert.Equal(t, int64(1), resp.RevertedCount)
}

// newTestJobDeps creates a JobDeps from the test deps.
func newTestJobDeps(deps *core.APIDeps) JobDeps {
	return NewJobDeps(
		deps.Repos.JobRepo,
		deps.Repos.BatchFileOpRepo,
		deps.JobStore,
		deps.Reverter,
		deps.EventEmitter,
		testkit.GetTestRuntime(deps).GetAPIConfig().AllowRevert,
	)
}

// setupJobsTestDeps creates in-memory SQLite DB and core.APIDeps for jobs handler tests.
// It sets up JobStore (needed by revert handlers) but NOT Reverter (set separately via setupJobsTestDepsWithReverter).
// Caller must defer db.Close().
func setupJobsTestDeps(t *testing.T) (*core.APIDeps, *database.DB) {
	t.Helper()

	cfg := &config.Config{
		Database: config.DatabaseConfig{
			Type: "sqlite",
			DSN:  ":memory:",
		},
		Logging: config.LoggingConfig{
			Level: "error",
		},
		Output: config.OutputConfig{
			Operation: config.OutputOperationConfig{
				AllowRevert: true, // Enable revert for handler tests
			},
		},
	}

	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))

	jobRepo := database.NewJobRepository(db)
	batchFileOpRepo := database.NewBatchFileOperationRepository(db)

	// JobStore is needed by revert handlers (PersistJobByID call)
	jobStore := worker.NewJobStore(jobRepo, batchFileOpRepo, nil, "data/temp", nil, nil)

	deps := &core.APIDeps{
		Repos: database.Repositories{
			JobRepo:         jobRepo,
			BatchFileOpRepo: batchFileOpRepo,
		},
		JobStore: jobStore,
	}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	testkit.SetTestRuntime(deps, rt)

	return deps, db
}

// seedJobsData creates 3 Job records (organized, completed, reverted) and
// associated BatchFileOperation records for the organized job (3 ops: 2 pending, 1 reverted).
// Returns the organized job ID for use in tests.
func seedJobsData(t *testing.T, deps *core.APIDeps) string {
	t.Helper()

	now := time.Now()
	oneHourAgo := now.Add(-1 * time.Hour)
	twoHoursAgo := now.Add(-2 * time.Hour)

	// Job 1: organized (the one with operations)
	organizedJobID := uuid.New().String()
	organizedJob := &models.Job{
		ID:          organizedJobID,
		Status:      models.JobStatusOrganized,
		TotalFiles:  3,
		Completed:   3,
		Failed:      0,
		Progress:    1.0,
		Destination: "/dest/organized",
		StartedAt:   twoHoursAgo,
		OrganizedAt: &oneHourAgo,
	}
	require.NoError(t, deps.Repos.JobRepo.Create(context.Background(), organizedJob))

	// BatchFileOperations for the organized job
	ops := []*models.BatchFileOperation{
		{
			BatchJobID:    organizedJobID,
			MovieID:       "ABC-001",
			OriginalPath:  "/src/ABC-001.mp4",
			NewPath:       "/dest/ABC-001.mp4",
			OperationType: models.OperationTypeMove,
			RevertStatus:  models.RevertStatusApplied,
		},
		{
			BatchJobID:    organizedJobID,
			MovieID:       "ABC-002",
			OriginalPath:  "/src/ABC-002.mp4",
			NewPath:       "/dest/ABC-002.mp4",
			OperationType: models.OperationTypeMove,
			RevertStatus:  models.RevertStatusApplied,
		},
		{
			BatchJobID:    organizedJobID,
			MovieID:       "ABC-003",
			OriginalPath:  "/src/ABC-003.mp4",
			NewPath:       "/dest/ABC-003.mp4",
			OperationType: models.OperationTypeMove,
			RevertStatus:  models.RevertStatusReverted,
			RevertedAt:    &now,
		},
	}
	for _, op := range ops {
		require.NoError(t, deps.Repos.BatchFileOpRepo.Create(context.Background(), op))
	}

	// Job 2: completed (no operations)
	completedJobID := uuid.New().String()
	completedJob := &models.Job{
		ID:          completedJobID,
		Status:      models.JobStatusCompleted,
		TotalFiles:  5,
		Completed:   4,
		Failed:      1,
		Progress:    0.8,
		Destination: "/dest/completed",
		StartedAt:   oneHourAgo,
		CompletedAt: &now,
	}
	require.NoError(t, deps.Repos.JobRepo.Create(context.Background(), completedJob))

	// Job 3: reverted
	revertedJobID := uuid.New().String()
	revertedJob := &models.Job{
		ID:          revertedJobID,
		Status:      models.JobStatusReverted,
		TotalFiles:  2,
		Completed:   2,
		Failed:      0,
		Progress:    1.0,
		Destination: "/dest/reverted",
		StartedAt:   twoHoursAgo,
		RevertedAt:  &now,
	}
	require.NoError(t, deps.Repos.JobRepo.Create(context.Background(), revertedJob))

	return organizedJobID
}

// createTestJob is a minimal helper to create a single job with given status and no operations.
func createTestJob(t *testing.T, deps *core.APIDeps, status models.JobStatus) *models.Job {
	t.Helper()

	job := &models.Job{
		ID:          uuid.New().String(),
		Status:      status,
		TotalFiles:  0,
		Completed:   0,
		Failed:      0,
		Progress:    0,
		Destination: "/dest/test",
		StartedAt:   time.Now(),
	}
	require.NoError(t, deps.Repos.JobRepo.Create(context.Background(), job))
	return job
}

// setupJobsTestDepsWithReverter extends setupJobsTestDeps by also creating a Reverter
// backed by an in-memory filesystem. This is needed for revert endpoint tests.
func setupJobsTestDepsWithReverter(t *testing.T) (*core.APIDeps, *database.DB, afero.Fs) {
	t.Helper()

	deps, db := setupJobsTestDeps(t)

	memFs := afero.NewMemMapFs()
	reverter := history.NewReverter(memFs, deps.Repos.BatchFileOpRepo)
	deps.Reverter = reverter

	return deps, db, memFs
}

// seedRevertableJob creates an organized job with move-type BatchFileOperation records
// and seeds the files into the MemMapFs so the Reverter can find and move them.
// Returns the job ID.
func seedRevertableJob(t *testing.T, deps *core.APIDeps, fs afero.Fs, movieIDs []string) string {
	t.Helper()

	jobID := uuid.New().String()
	now := time.Now()
	oneHourAgo := now.Add(-1 * time.Hour)

	job := &models.Job{
		ID:          jobID,
		Status:      models.JobStatusOrganized,
		TotalFiles:  len(movieIDs),
		Completed:   len(movieIDs),
		Failed:      0,
		Progress:    1.0,
		Destination: "/dest",
		StartedAt:   oneHourAgo,
		OrganizedAt: &now,
	}
	require.NoError(t, deps.Repos.JobRepo.Create(context.Background(), job))

	// Create operations + seed files in MemMapFs
	for i, movieID := range movieIDs {
		srcDir := filepath.Dir("/src/" + movieID + ".mp4")
		dstDir := filepath.Dir("/dest/" + movieID + "/" + movieID + ".mp4")

		require.NoError(t, fs.MkdirAll(srcDir, 0777))
		require.NoError(t, fs.MkdirAll(dstDir, 0777))

		// The Reverter moves from NewPath back to OriginalPath.
		// So we need the file at NewPath in MemMapFs.
		dstPath := "/dest/" + movieID + "/" + movieID + ".mp4"
		require.NoError(t, afero.WriteFile(fs, dstPath, []byte("test-content-"+movieID), 0666))

		op := &models.BatchFileOperation{
			BatchJobID:    jobID,
			MovieID:       movieID,
			OriginalPath:  "/src/" + movieID + ".mp4",
			NewPath:       dstPath,
			OperationType: models.OperationTypeMove,
			RevertStatus:  models.RevertStatusApplied,
		}
		require.NoError(t, deps.Repos.BatchFileOpRepo.Create(context.Background(), op))

		// Avoid unused variable warning for i
		_ = i
	}

	return jobID
}

type revertOpSpec struct {
	movieID      string
	originalPath string
	newPath      string
	seedFile     bool
	content      string
	revertStatus models.RevertStatusEnum
}

type revertJobOpts struct {
	status      models.JobStatus
	totalFiles  int
	completed   int
	destination string
	startedAt   time.Time
	organizedAt *time.Time
	revertedAt  *time.Time
	ops         []revertOpSpec
}

func seedRevertJob(t *testing.T, deps *core.APIDeps, fs afero.Fs, opts revertJobOpts) string {
	t.Helper()

	now := time.Now()
	if opts.status == "" {
		opts.status = models.JobStatusOrganized
	}
	if opts.destination == "" {
		opts.destination = "/dest"
	}
	if opts.startedAt.IsZero() {
		opts.startedAt = now.Add(-1 * time.Hour)
	}
	if opts.totalFiles == 0 && len(opts.ops) > 0 {
		opts.totalFiles = len(opts.ops)
		opts.completed = len(opts.ops)
	}
	organizedAt := opts.organizedAt
	if organizedAt == nil && opts.status == models.JobStatusOrganized {
		organizedAt = &now
	}

	jobID := uuid.New().String()
	job := &models.Job{
		ID:          jobID,
		Status:      opts.status,
		TotalFiles:  opts.totalFiles,
		Completed:   opts.completed,
		Failed:      0,
		Progress:    1.0,
		Destination: opts.destination,
		StartedAt:   opts.startedAt,
		OrganizedAt: organizedAt,
		RevertedAt:  opts.revertedAt,
	}
	require.NoError(t, deps.Repos.JobRepo.Create(context.Background(), job))

	for _, spec := range opts.ops {
		origPath := spec.originalPath
		if origPath == "" {
			origPath = "/src/" + spec.movieID + ".mp4"
		}
		newPath := spec.newPath
		if newPath == "" {
			newPath = "/dest/" + spec.movieID + "/" + spec.movieID + ".mp4"
		}
		status := spec.revertStatus
		if status == "" {
			status = models.RevertStatusApplied
		}
		if spec.seedFile && fs != nil {
			content := spec.content
			if content == "" {
				content = "test-content-" + spec.movieID
			}
			require.NoError(t, fs.MkdirAll(filepath.Dir(origPath), 0777))
			require.NoError(t, fs.MkdirAll(filepath.Dir(newPath), 0777))
			require.NoError(t, afero.WriteFile(fs, newPath, []byte(content), 0666))
		}
		op := &models.BatchFileOperation{
			BatchJobID:    jobID,
			MovieID:       spec.movieID,
			OriginalPath:  origPath,
			NewPath:       newPath,
			OperationType: models.OperationTypeMove,
			RevertStatus:  status,
		}
		require.NoError(t, deps.Repos.BatchFileOpRepo.Create(context.Background(), op))
	}

	return jobID
}

func newTestRouter(method, path string, handler gin.HandlerFunc) *gin.Engine {
	router := gin.New()
	router.Handle(method, path, handler)
	return router
}

func performRequest(router http.Handler, method, target string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestGetJob_NotFound_Uncovered(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	svc := newTestJobDeps(deps)

	router := newTestRouter(http.MethodGet, "/api/v1/jobs/:id", getJob(svc))

	w := performRequest(router, http.MethodGet, "/api/v1/jobs/nonexistent", nil)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func seedStatusMixedJobs(t *testing.T, deps *core.APIDeps) {
	t.Helper()
	running := &models.Job{ID: "run-fx-1", Status: models.JobStatusRunning, Progress: 0.5, Files: "[]", Excluded: "{}", Results: `{"domain":{},"current_phase":"scrape"}`, FileMatchInfo: "{}"}
	require.NoError(t, deps.Repos.JobRepo.Create(context.Background(), running))
	organized := &models.Job{ID: "org-fx-1", Status: models.JobStatusOrganized, Progress: 1, Files: "[]", Excluded: "{}", Results: `{"domain":{}}`, FileMatchInfo: "{}"}
	require.NoError(t, deps.Repos.JobRepo.Create(context.Background(), organized))

	// legacy envelope with no current_phase exercises the decode-miss path in
	// listJobs (phase stays empty; the frontend treats missing as scrape-eligible)
	legacy := &models.Job{ID: "run-legacy-1", Status: models.JobStatusRunning, Progress: 0.1, Files: "[]", Excluded: "{}", Results: `{"domain":{}}`, FileMatchInfo: "{}"}
	require.NoError(t, deps.Repos.JobRepo.Create(context.Background(), legacy))
}

// legacyRepo embeds the interface, hiding the concrete ListByStatus from the
// static method set — exercises the in-memory fallback inside the filtered
// service path.
type legacyRepo struct {
	database.JobRepositoryInterface
}

// sqlErrRepo exposes the seam ListByStatus but errors, exercising the
// SQL-filter error branch.
type sqlErrRepo struct{ legacyRepo }

func (sqlErrRepo) ListByStatus(context.Context, string, int) ([]models.Job, error) {
	return nil, errors.New("sql boom")
}

// TestListJobsWithStatsByStatus_SQLFilterErr: a failing seam propagates its
// error instead of falling back silently.
func TestListJobsWithStatsByStatus_SQLFilterErr(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	svc := newTestJobDeps(deps)
	svc.JobRepo = sqlErrRepo{}
	_, err := svc.ListJobsWithStatsByStatus(context.Background(), "running", 0)
	require.Error(t, err)
	require.Contains(t, err.Error(), "sql boom")
}

// seedPhaseApplyJob adds a running apply-phase job whose StartedAt is NEWER
// than the scrape fixture so an unfiltered LIMIT 1 would return it — proving
// the phase predicate lives in SQL, ahead of the row cap (codex P2, PR #255).
func seedPhaseApplyJob(t *testing.T, deps *core.APIDeps) {
	t.Helper()
	apply := &models.Job{ID: "run-apply-1", Status: models.JobStatusRunning, Progress: 0.9, Files: "[]", Excluded: "{}", Results: `{"domain":{},"current_phase":"apply"}`, FileMatchInfo: "{}", StartedAt: time.Now().Add(time.Hour)}
	require.NoError(t, deps.Repos.JobRepo.Create(context.Background(), apply))
}

// phaseErrRepo exposes the phase seam but errors, exercising the SQL-filter
// error branch of ListJobsWithStatsByStatusAndPhase.
type phaseErrRepo struct{ legacyRepo }

func (phaseErrRepo) ListByStatusAndPhase(context.Context, string, string, int) ([]models.Job, error) {
	return nil, errors.New("phase sql boom")
}

// TestListJobs_SQLFilteredPhasePath: status+phase+limit all reach SQL — the
// apply-phase job is newer than the scrape job yet LIMIT 1 still returns the
// scrape row.
func TestListJobs_SQLFilteredPhasePath(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()
	seedStatusMixedJobs(t, deps)
	seedPhaseApplyJob(t, deps)

	router := newTestRouter(http.MethodGet, "/api/v1/jobs", listJobs(newTestJobDeps(deps)))

	w := performRequest(router, http.MethodGet, "/api/v1/jobs?status=running&phase=scrape&limit=1", nil)
	require.Equal(t, http.StatusOK, w.Code)

	var resp contracts.JobListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Jobs, 1)
	// run-apply-1 is the NEWEST running job yet must lose to any scrape-
	// eligible row; both fixtures carry zero StartedAt, so the id-DESC
	// tie-break makes run-legacy-1 the deterministic winner.
	assert.Equal(t, "run-legacy-1", resp.Jobs[0].ID)
	assert.NotEqual(t, "run-apply-1", resp.Jobs[0].ID)

	unbounded := httptest.NewRequest(http.MethodGet, "/api/v1/jobs?status=running&phase=scrape", nil)
	unboundedW := httptest.NewRecorder()
	router.ServeHTTP(unboundedW, unbounded)
	require.Equal(t, http.StatusOK, unboundedW.Code)
	var ub contracts.JobListResponse
	require.NoError(t, json.Unmarshal(unboundedW.Body.Bytes(), &ub))
	require.Len(t, ub.Jobs, 2)
	for _, item := range ub.Jobs {
		assert.NotEqual(t, "run-apply-1", item.ID)
	}
}

// TestListJobsWithStatsByStatusAndPhase_FallbackPath: repos without the
// phase seam decode the envelope in memory over the unbounded status-filtered
// set, then cap — apply-phase rows are excluded without hiding scrape rows.
func TestListJobsWithStatsByStatusAndPhase_FallbackPath(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()
	seedStatusMixedJobs(t, deps)
	seedPhaseApplyJob(t, deps)

	svc := newTestJobDeps(deps)
	svc.JobRepo = legacyRepo{svc.JobRepo}

	unbounded, err := svc.ListJobsWithStatsByStatusAndPhase(context.Background(), "running", "scrape", 0)
	require.NoError(t, err)
	require.Len(t, unbounded, 2)
	for _, stat := range unbounded {
		assert.NotEqual(t, "run-apply-1", stat.Job.ID)
	}

	limited, err := svc.ListJobsWithStatsByStatusAndPhase(context.Background(), "running", "scrape", 1)
	require.NoError(t, err)
	assert.Len(t, limited, 1)

	// Exact-match rule for non-scrape phases: run-apply-1 alone qualifies;
	// the two legacy/scrape fixture rows are excluded.
	applyOnly, err := svc.ListJobsWithStatsByStatusAndPhase(context.Background(), "running", "apply", 0)
	require.NoError(t, err)
	require.Len(t, applyOnly, 1)
	assert.Equal(t, "run-apply-1", applyOnly[0].Job.ID)
}

// TestListJobsWithStatsByStatusAndPhase_FallbackListErr: with no phase seam
// on the repo, the fallback's unbounded status listing error propagates.
func TestListJobsWithStatsByStatusAndPhase_FallbackListErr(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	mockRepo := mocks.NewMockJobRepositoryInterface(t)
	mockRepo.EXPECT().List(mockpkg.Anything).Return(nil, errors.New("legacy list fail"))

	svc := newTestJobDeps(deps)
	svc.JobRepo = mockRepo
	_, err := svc.ListJobsWithStatsByStatusAndPhase(context.Background(), "running", "scrape", 1)
	require.Error(t, err)
	require.Contains(t, err.Error(), "legacy list fail")
}

// TestListJobs_SQLBoundedLimitOnlyPath: ?limit without a status must grade
// into ListByStatus("", limit) so the SQL query itself is bounded, keeping
// full-history materialization off the wire even when no status/phase
// predicate applies (codex P2, PR #255).
func TestListJobs_SQLBoundedLimitOnlyPath(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()
	seedStatusMixedJobs(t, deps)
	seedPhaseApplyJob(t, deps)

	router := newTestRouter(http.MethodGet, "/api/v1/jobs", listJobs(newTestJobDeps(deps)))

	w := performRequest(router, http.MethodGet, "/api/v1/jobs?limit=1", nil)
	require.Equal(t, http.StatusOK, w.Code)

	var resp contracts.JobListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Jobs, 1)
	// newest first: the apply fixture is started in the future
	assert.Equal(t, "run-apply-1", resp.Jobs[0].ID)
}

// TestListJobsWithStatsByStatus_LimitWithoutStatusFallback: legacy doubles
// without the seam still honor limit-only caps via in-memory truncation.
func TestListJobsWithStatsByStatus_LimitOnlyFallback(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()
	seedStatusMixedJobs(t, deps)

	svc := newTestJobDeps(deps)
	svc.JobRepo = legacyRepo{svc.JobRepo}

	limited, err := svc.ListJobsWithStatsByStatus(context.Background(), "", 1)
	require.NoError(t, err)
	require.Len(t, limited, 1)

	unbounded, err := svc.ListJobsWithStatsByStatus(context.Background(), "", 0)
	require.NoError(t, err)
	assert.Len(t, unbounded, 3)
}

// TestListJobs_HandlerPhaseSQLFilterErr500: handler surfaces a failing phase
// seam as 500 when the phase param is present.
func TestListJobs_HandlerPhaseSQLFilterErr500(t *testing.T) {
	deps, db := setupJobsTestDeps(t)
	defer func() { _ = db.Close() }()

	svc := newTestJobDeps(deps)
	svc.JobRepo = phaseErrRepo{}
	router := newTestRouter(http.MethodGet, "/api/v1/jobs", listJobs(svc))

	w := performRequest(router, http.MethodGet, "/api/v1/jobs?status=running&phase=scrape&limit=1", nil)
	require.Equal(t, http.StatusInternalServerError, w.Code)
}

// w241ErrJobRepo satisfies JobRepositoryInterface via embedding, overriding
// only the reads the stats service performs.
type w241ErrJobRepo struct {
	database.JobRepositoryInterface
}

func (w241ErrJobRepo) FindByID(context.Context, string) (*models.Job, error) {
	return &models.Job{ID: "job-err", StartedAt: time.Now()}, nil
}

func (w241ErrJobRepo) List(context.Context) ([]models.Job, error) {
	return []models.Job{{ID: "job-err", StartedAt: time.Now()}}, nil
}

// w241ErrOpRepo fails exactly the noop count fetch — the F2 aggregation leg.
type w241ErrOpRepo struct {
	database.BatchFileOperationRepositoryInterface
}

func (w241ErrOpRepo) CountByBatchJobID(context.Context, string) (int64, error) {
	return 2, nil
}

func (w241ErrOpRepo) CountByBatchJobIDAndRevertStatus(context.Context, string, models.RevertStatusEnum) (int64, error) {
	return 1, nil
}

func (w241ErrOpRepo) CountByBatchJobIDs(context.Context, []string) (map[string]int64, error) {
	return map[string]int64{"job-err": 2}, nil
}

func (w241ErrOpRepo) CountRevertedByBatchJobIDs(context.Context, []string) (map[string]int64, error) {
	return map[string]int64{}, nil
}

func (w241ErrOpRepo) CountNoOpByBatchJobIDs(context.Context, []string) (map[string]int64, error) {
	return nil, errors.New("w241 outage")
}

func TestJobStatsW241_NoopCountErrorPropagates(t *testing.T) {
	deps := NewJobDeps(w241ErrJobRepo{}, w241ErrOpRepo{}, nil, nil, nil, false)

	got, err := deps.GetJobWithStats(context.Background(), "job-err")
	require.ErrorContains(t, err, "w241 outage")
	assert.Nil(t, got)

	listed, err := deps.ListJobsWithStatsByStatus(context.Background(), "", 0)
	require.ErrorContains(t, err, "w241 outage")
	assert.Nil(t, listed)
}

func TestRegisterRoutes(t *testing.T) {
	r := gin.New()
	protected := r.Group("/api/v1")

	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:"})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	t.Cleanup(func() { _ = db.Close() })

	repos := db.Repositories()
	deps := NewJobDeps(repos.JobRepo, repos.BatchFileOpRepo, nil, nil, nil, false)

	assert.NotPanics(t, func() {
		RegisterRoutes(protected, protected, deps)
	})
}
