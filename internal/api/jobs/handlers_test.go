package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker"
)

func setupJobsDeps(t *testing.T, withReverter bool) (*core.APIDeps, afero.Fs) {
	t.Helper()
	cfg := &config.Config{
		Database: config.DatabaseConfig{Type: "sqlite", DSN: ":memory:"},
		Logging:  config.LoggingConfig{Level: "error"},
		Output:   config.OutputConfig{Operation: config.OutputOperationConfig{AllowRevert: true}},
	}
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Logging.Level})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	t.Cleanup(func() { _ = db.Close() })

	jobRepo := database.NewJobRepository(db)
	opRepo := database.NewBatchFileOperationRepository(db)
	deps := &core.APIDeps{
		Repos:    database.Repositories{JobRepo: jobRepo, BatchFileOpRepo: opRepo},
		JobStore: worker.NewJobStore(jobRepo, opRepo, nil, "data/temp", nil, nil),
	}
	var fs afero.Fs
	if withReverter {
		fs = afero.NewMemMapFs()
		deps.Reverter = history.NewReverter(fs, opRepo)
	}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	testkit.SetTestRuntime(deps, rt)
	return deps, fs
}

func newTestJobDeps(deps *core.APIDeps) JobDeps {
	return NewJobDeps(deps.Repos.JobRepo, deps.Repos.BatchFileOpRepo, deps.JobStore, deps.Reverter, deps.EventEmitter, testkit.GetTestRuntime(deps).GetAPIConfig().AllowRevert)
}

func doJobReq(method, route, target string, h gin.HandlerFunc) *httptest.ResponseRecorder {
	r := gin.New()
	r.Handle(method, route, h)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, target, nil))
	return w
}

type revertOpSpec struct {
	movieID, originalPath, newPath, content string
	seedFile                                bool
	revertStatus                            models.RevertStatusEnum
}

type revertJobOpts struct {
	status      models.JobStatus
	destination string
	startedAt   time.Time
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
		opts.startedAt = now.Add(-time.Hour)
	}
	jobID := uuid.New().String()
	var orgAt *time.Time
	if opts.status == models.JobStatusOrganized {
		orgAt = &now
	}
	require.NoError(t, deps.Repos.JobRepo.Create(context.Background(), &models.Job{
		ID: jobID, Status: opts.status, TotalFiles: len(opts.ops), Completed: len(opts.ops), Progress: 1.0,
		Destination: opts.destination, StartedAt: opts.startedAt, OrganizedAt: orgAt,
	}))
	for _, s := range opts.ops {
		orig := s.originalPath
		if orig == "" {
			orig = "/src/" + s.movieID + ".mp4"
		}
		np := s.newPath
		if np == "" {
			np = "/dest/" + s.movieID + "/" + s.movieID + ".mp4"
		}
		st := s.revertStatus
		if st == "" {
			st = models.RevertStatusApplied
		}
		if s.seedFile && fs != nil {
			c := s.content
			if c == "" {
				c = "test-content-" + s.movieID
			}
			require.NoError(t, fs.MkdirAll(filepath.Dir(orig), 0o777))
			require.NoError(t, fs.MkdirAll(filepath.Dir(np), 0o777))
			require.NoError(t, afero.WriteFile(fs, np, []byte(c), 0o666))
		}
		var revAt *time.Time
		if st == models.RevertStatusReverted {
			revAt = &now
		}
		require.NoError(t, deps.Repos.BatchFileOpRepo.Create(context.Background(), &models.BatchFileOperation{
			BatchJobID: jobID, MovieID: s.movieID, OriginalPath: orig, NewPath: np,
			OperationType: models.OperationTypeMove, RevertStatus: st, RevertedAt: revAt,
		}))
	}
	return jobID
}

func seedMixedJobs(t *testing.T, deps *core.APIDeps, withApply bool) {
	t.Helper()
	jobs := []*models.Job{
		{ID: "run-fx-1", Status: models.JobStatusRunning, Progress: 0.5, Files: "[]", Excluded: "{}", Results: `{"domain":{},"current_phase":"scrape"}`, FileMatchInfo: "{}"},
		{ID: "org-fx-1", Status: models.JobStatusOrganized, Progress: 1, Files: "[]", Excluded: "{}", Results: `{"domain":{}}`, FileMatchInfo: "{}"},
		{ID: "run-legacy-1", Status: models.JobStatusRunning, Progress: 0.1, Files: "[]", Excluded: "{}", Results: `{"domain":{}}`, FileMatchInfo: "{}"},
	}
	if withApply {
		jobs = append(jobs, &models.Job{ID: "run-apply-1", Status: models.JobStatusRunning, Progress: 0.9, Files: "[]", Excluded: "{}", Results: `{"domain":{},"current_phase":"apply"}`, FileMatchInfo: "{}", StartedAt: time.Now().Add(time.Hour)})
	}
	for _, j := range jobs {
		require.NoError(t, deps.Repos.JobRepo.Create(context.Background(), j))
	}
}

func TestListAndGetJobsAndOperations(t *testing.T) {
	deps, _ := setupJobsDeps(t, false)
	svc := newTestJobDeps(deps)

	w := doJobReq(http.MethodGet, "/api/v1/jobs", "/api/v1/jobs", listJobs(svc))
	require.Equal(t, http.StatusOK, w.Code)
	var empty contracts.JobListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &empty))
	assert.Empty(t, empty.Jobs)

	assert.Equal(t, http.StatusNotFound, doJobReq(http.MethodGet, "/api/v1/jobs/:id", "/api/v1/jobs/nonexistent", getJob(svc)).Code)

	orgID := seedRevertJob(t, deps, nil, revertJobOpts{
		ops: []revertOpSpec{
			{movieID: "ABC-001"},
			{movieID: "ABC-002"},
			{movieID: "ABC-003", revertStatus: models.RevertStatusReverted},
		},
	})
	emptyJobID := seedRevertJob(t, deps, nil, revertJobOpts{})

	w = doJobReq(http.MethodGet, "/api/v1/jobs/:id", "/api/v1/jobs/"+orgID, getJob(svc))
	require.Equal(t, http.StatusOK, w.Code)
	var item contracts.JobListItem
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &item))
	assert.Equal(t, orgID, item.ID)
	assert.Equal(t, int64(3), item.OperationCount)
	assert.Equal(t, int64(1), item.RevertedCount)

	for _, tc := range []struct {
		name, id string
		code     int
		total    int64
	}{
		{"valid with ops", orgID, http.StatusOK, 3},
		{"not found", "nonexistent-id", http.StatusNotFound, 0},
		{"no ops", emptyJobID, http.StatusOK, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := doJobReq(http.MethodGet, "/api/v1/jobs/:id/operations", "/api/v1/jobs/"+tc.id+"/operations", listOperations(svc))
			require.Equal(t, tc.code, w.Code)
			if tc.code != http.StatusOK {
				var errResp contracts.ErrorResponse
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &errResp))
				assert.Equal(t, "Job not found", errResp.Error)
				return
			}
			var resp contracts.OperationListResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			assert.Equal(t, tc.total, resp.Total)
			assert.Len(t, resp.Operations, int(tc.total))
			for _, op := range resp.Operations {
				assert.NotZero(t, op.ID)
				assert.NotEmpty(t, op.MovieID)
				assert.NotEmpty(t, op.OriginalPath)
				assert.NotEmpty(t, op.NewPath)
				assert.NotEmpty(t, op.OperationType)
				assert.NotEmpty(t, op.RevertStatus)
				assert.NotEmpty(t, op.CreatedAt)
			}
		})
	}
}

type legacyRepo struct {
	database.JobRepositoryInterface
}
type sqlErrRepo struct{ legacyRepo }

func (sqlErrRepo) ListByStatus(context.Context, string, int) ([]models.Job, error) {
	return nil, errors.New("sql boom")
}

type phaseErrRepo struct{ legacyRepo }

func (phaseErrRepo) ListByStatusAndPhase(context.Context, string, string, int) ([]models.Job, error) {
	return nil, errors.New("phase sql boom")
}

type stubJobRepo struct {
	database.JobRepositoryInterface
	findByID    func(context.Context, string) (*models.Job, error)
	list        func(context.Context) ([]models.Job, error)
	updateCalls int
}

func (r *stubJobRepo) FindByID(ctx context.Context, id string) (*models.Job, error) {
	return r.findByID(ctx, id)
}
func (r *stubJobRepo) List(ctx context.Context) ([]models.Job, error) {
	return r.list(ctx)
}
func (r *stubJobRepo) Update(context.Context, *models.Job) error {
	r.updateCalls++
	return nil
}

func TestListJobs_SQLAndFallbackFilters(t *testing.T) {
	deps, _ := setupJobsDeps(t, false)
	seedMixedJobs(t, deps, true)
	svc := newTestJobDeps(deps)
	h := listJobs(svc)

	w := doJobReq(http.MethodGet, "/api/v1/jobs", "/api/v1/jobs?status=running&phase=scrape&limit=1", h)
	require.Equal(t, http.StatusOK, w.Code)
	var resp contracts.JobListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Jobs, 1)
	assert.Equal(t, "run-legacy-1", resp.Jobs[0].ID)

	w = doJobReq(http.MethodGet, "/api/v1/jobs", "/api/v1/jobs?status=running&phase=scrape", h)
	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Jobs, 2)
	for _, it := range resp.Jobs {
		assert.NotEqual(t, "run-apply-1", it.ID)
	}

	w = doJobReq(http.MethodGet, "/api/v1/jobs", "/api/v1/jobs?limit=1", h)
	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Jobs, 1)
	assert.Equal(t, "run-apply-1", resp.Jobs[0].ID)

	fallbackSvc := svc
	fallbackSvc.JobRepo = legacyRepo{svc.JobRepo}
	unbounded, err := fallbackSvc.ListJobsWithStatsByStatusAndPhase(context.Background(), "running", "scrape", 0)
	require.NoError(t, err)
	require.Len(t, unbounded, 2)
	limited, err := fallbackSvc.ListJobsWithStatsByStatusAndPhase(context.Background(), "running", "scrape", 1)
	require.NoError(t, err)
	assert.Len(t, limited, 1)
	applyOnly, err := fallbackSvc.ListJobsWithStatsByStatusAndPhase(context.Background(), "running", "apply", 0)
	require.NoError(t, err)
	require.Len(t, applyOnly, 1)
	assert.Equal(t, "run-apply-1", applyOnly[0].Job.ID)

	limOnly, err := fallbackSvc.ListJobsWithStatsByStatus(context.Background(), "", 1)
	require.NoError(t, err)
	require.Len(t, limOnly, 1)
	all, err := fallbackSvc.ListJobsWithStatsByStatus(context.Background(), "", 0)
	require.NoError(t, err)
	assert.Len(t, all, 4)

	errSvc := svc
	errSvc.JobRepo = sqlErrRepo{}
	_, err = errSvc.ListJobsWithStatsByStatus(context.Background(), "running", 0)
	require.ErrorContains(t, err, "sql boom")

	errSvc.JobRepo = &stubJobRepo{list: func(context.Context) ([]models.Job, error) { return nil, errors.New("legacy list fail") }}
	_, err = errSvc.ListJobsWithStatsByStatusAndPhase(context.Background(), "running", "scrape", 1)
	require.ErrorContains(t, err, "legacy list fail")

	errSvc.JobRepo = phaseErrRepo{}
	assert.Equal(t, http.StatusInternalServerError, doJobReq(http.MethodGet, "/api/v1/jobs", "/api/v1/jobs?status=running&phase=scrape&limit=1", listJobs(errSvc)).Code)
}

type noopErrJobRepo struct {
	database.JobRepositoryInterface
}

func (noopErrJobRepo) FindByID(context.Context, string) (*models.Job, error) {
	return &models.Job{ID: "job-err", StartedAt: time.Now()}, nil
}
func (noopErrJobRepo) List(context.Context) ([]models.Job, error) {
	return []models.Job{{ID: "job-err", StartedAt: time.Now()}}, nil
}

type noopErrOpRepo struct {
	database.BatchFileOperationRepositoryInterface
}

func (noopErrOpRepo) CountByBatchJobID(context.Context, string) (int64, error) { return 2, nil }
func (noopErrOpRepo) CountByBatchJobIDAndRevertStatus(context.Context, string, models.RevertStatusEnum) (int64, error) {
	return 1, nil
}
func (noopErrOpRepo) CountByBatchJobIDs(context.Context, []string) (map[string]int64, error) {
	return map[string]int64{"job-err": 2}, nil
}
func (noopErrOpRepo) CountRevertedByBatchJobIDs(context.Context, []string) (map[string]int64, error) {
	return map[string]int64{}, nil
}
func (noopErrOpRepo) CountNoOpByBatchJobIDs(context.Context, []string) (map[string]int64, error) {
	return nil, errors.New("w241 outage")
}

type stubBatchOpRepo struct {
	database.BatchFileOperationRepositoryInterface
	countByJobID           func(context.Context, string) (int64, error)
	countByJobIDAndStatus  func(context.Context, string, models.RevertStatusEnum) (int64, error)
	countByJobIDs          func(context.Context, []string) (map[string]int64, error)
	countRevertedByJobIDs  func(context.Context, []string) (map[string]int64, error)
	countNoOpByJobIDsCalls int
	findByBatchJobID       func(context.Context, string) ([]models.BatchFileOperation, error)
}

func (r *stubBatchOpRepo) CountByBatchJobID(ctx context.Context, id string) (int64, error) {
	return r.countByJobID(ctx, id)
}
func (r *stubBatchOpRepo) CountByBatchJobIDAndRevertStatus(ctx context.Context, id string, status models.RevertStatusEnum) (int64, error) {
	return r.countByJobIDAndStatus(ctx, id, status)
}
func (r *stubBatchOpRepo) CountByBatchJobIDs(ctx context.Context, ids []string) (map[string]int64, error) {
	return r.countByJobIDs(ctx, ids)
}
func (r *stubBatchOpRepo) CountRevertedByBatchJobIDs(ctx context.Context, ids []string) (map[string]int64, error) {
	return r.countRevertedByJobIDs(ctx, ids)
}
func (r *stubBatchOpRepo) CountNoOpByBatchJobIDs(context.Context, []string) (map[string]int64, error) {
	r.countNoOpByJobIDsCalls++
	return nil, errors.New("unexpected CountNoOpByBatchJobIDs call")
}
func (r *stubBatchOpRepo) FindByBatchJobID(ctx context.Context, id string) ([]models.BatchFileOperation, error) {
	return r.findByBatchJobID(ctx, id)
}

func TestJobStats_RepositoryBoundaryFailures(t *testing.T) {
	deps := NewJobDeps(noopErrJobRepo{}, noopErrOpRepo{}, nil, nil, nil, false)
	got, err := deps.GetJobWithStats(context.Background(), "job-err")
	require.ErrorContains(t, err, "w241 outage")
	assert.Nil(t, got)
	listed, err := deps.ListJobsWithStatsByStatus(context.Background(), "", 0)
	require.ErrorContains(t, err, "w241 outage")
	assert.Nil(t, listed)

	for _, single := range []bool{true, false} {
		for _, stage := range []string{"operations", "reverted"} {
			t.Run(stage, func(t *testing.T) {
				repo := &stubJobRepo{
					findByID: func(_ context.Context, id string) (*models.Job, error) {
						assert.Equal(t, "job", id)
						return &models.Job{ID: "job"}, nil
					},
					list: func(context.Context) ([]models.Job, error) {
						return []models.Job{{ID: "job"}}, nil
					},
				}
				var countCalls, revertedCalls int
				failure := errors.New("count repository unavailable")
				var countErr error
				if stage == "operations" {
					countErr = failure
				}
				ops := &stubBatchOpRepo{
					countByJobID: func(_ context.Context, id string) (int64, error) {
						countCalls++
						assert.Equal(t, "job", id)
						return 4, countErr
					},
					countByJobIDAndStatus: func(_ context.Context, id string, status models.RevertStatusEnum) (int64, error) {
						revertedCalls++
						assert.Equal(t, "job", id)
						assert.Equal(t, models.RevertStatusReverted, status)
						return 0, failure
					},
					countByJobIDs: func(_ context.Context, ids []string) (map[string]int64, error) {
						countCalls++
						assert.Equal(t, []string{"job"}, ids)
						return map[string]int64{"job": 4}, countErr
					},
					countRevertedByJobIDs: func(_ context.Context, ids []string) (map[string]int64, error) {
						revertedCalls++
						assert.Equal(t, []string{"job"}, ids)
						return nil, failure
					},
				}
				d := JobDeps{JobRepo: repo, BatchFileOpRepo: ops}
				if single {
					res, err := d.GetJobWithStats(t.Context(), "job")
					require.ErrorIs(t, err, failure)
					require.Nil(t, res)
				} else {
					res, err := d.ListJobsWithStatsByStatus(t.Context(), "", 0)
					require.ErrorIs(t, err, failure)
					require.Nil(t, res)
				}
				assert.Equal(t, 1, countCalls)
				wantReverted := 0
				if stage == "reverted" {
					wantReverted = 1
				}
				assert.Equal(t, wantReverted, revertedCalls)
				assert.Zero(t, ops.countNoOpByJobIDsCalls)
			})
		}
	}

	repo := &stubJobRepo{
		findByID: func(_ context.Context, id string) (*models.Job, error) {
			assert.Equal(t, "job", id)
			return &models.Job{ID: "job"}, nil
		},
	}
	var findCalls int
	ops := &stubBatchOpRepo{
		findByBatchJobID: func(_ context.Context, id string) ([]models.BatchFileOperation, error) {
			findCalls++
			assert.Equal(t, "job", id)
			return nil, errors.New("private database detail")
		},
	}
	rec := doJobReq(http.MethodGet, "/jobs/:id/operations", "/jobs/job/operations", listOperations(JobDeps{JobRepo: repo, BatchFileOpRepo: ops}))
	assert.Equal(t, 1, findCalls)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Contains(t, rec.Body.String(), "Failed to retrieve operations")
	require.NotContains(t, rec.Body.String(), "private database detail")

	for _, tc := range []struct {
		name, method, route, path string
		build                     func(JobDeps) gin.HandlerFunc
	}{
		{"get", http.MethodGet, "/jobs/:id", "/jobs/job", getJob},
		{"operations", http.MethodGet, "/jobs/:id/operations", "/jobs/job/operations", listOperations},
		{"batch revert", http.MethodPost, "/jobs/:id/revert", "/jobs/job/revert", revertBatch},
		{"operation revert", http.MethodPost, "/jobs/:id/operations/:movieId/revert", "/jobs/job/operations/movie/revert", revertOperation},
		{"revert check", http.MethodGet, "/jobs/:id/revert-check", "/jobs/job/revert-check", revertCheck},
	} {
		t.Run("repo err "+tc.name, func(t *testing.T) {
			r := &stubJobRepo{
				findByID: func(_ context.Context, id string) (*models.Job, error) {
					assert.Equal(t, "job", id)
					return nil, errors.New("database unavailable")
				},
			}
			assert.Equal(t, http.StatusInternalServerError, doJobReq(tc.method, tc.route, tc.path, tc.build(JobDeps{JobRepo: r, AllowRevert: true})).Code)
		})
	}
}

func TestRevertHandlers_FlowsAndStatusChecks(t *testing.T) {
	deps, fs := setupJobsDeps(t, true)
	svc := newTestJobDeps(deps)

	disabled := svc
	disabled.AllowRevert = false
	w := doJobReq(http.MethodPost, "/api/v1/jobs/:id/revert", "/api/v1/jobs/some/revert", revertBatch(disabled))
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), "Revert is disabled")
	assert.Equal(t, http.StatusForbidden, doJobReq(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", "/api/v1/jobs/some/operations/ABC-001/revert", revertOperation(disabled)).Code)

	w = doJobReq(http.MethodPost, "/api/v1/jobs/:id/revert", "/api/v1/jobs/missing/revert", revertBatch(svc))
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Contains(t, w.Body.String(), "Job not found")
	assert.Equal(t, http.StatusNotFound, doJobReq(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", "/api/v1/jobs/missing/operations/ABC-001/revert", revertOperation(svc)).Code)

	completedID := seedRevertJob(t, deps, nil, revertJobOpts{status: models.JobStatusCompleted})
	w = doJobReq(http.MethodPost, "/api/v1/jobs/:id/revert", "/api/v1/jobs/"+completedID+"/revert", revertBatch(svc))
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "not in organized status")
	w = doJobReq(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", "/api/v1/jobs/"+completedID+"/operations/ABC-001/revert", revertOperation(svc))
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "not in a revertible status")

	revID := seedRevertJob(t, deps, fs, revertJobOpts{ops: []revertOpSpec{{movieID: "ABC-001", seedFile: true}}})
	require.Equal(t, http.StatusOK, doJobReq(http.MethodPost, "/api/v1/jobs/:id/revert", "/api/v1/jobs/"+revID+"/revert", revertBatch(svc)).Code)
	w = doJobReq(http.MethodPost, "/api/v1/jobs/:id/revert", "/api/v1/jobs/"+revID+"/revert", revertBatch(svc))
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), "already reverted")

	partialID := seedRevertJob(t, deps, fs, revertJobOpts{ops: []revertOpSpec{{movieID: "PART-001", seedFile: true, content: "test-content-1"}, {movieID: "PART-002"}}})
	w = doJobReq(http.MethodPost, "/api/v1/jobs/:id/revert", "/api/v1/jobs/"+partialID+"/revert", revertBatch(svc))
	require.Equal(t, http.StatusOK, w.Code)
	var revResp contracts.RevertResultResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &revResp))
	assert.Equal(t, 2, revResp.Total)
	assert.GreaterOrEqual(t, revResp.Succeeded, 1)
	assert.Equal(t, models.JobStatusOrganized, revResp.Status)

	for _, id := range []string{
		seedRevertJob(t, deps, nil, revertJobOpts{startedAt: time.Now().Add(-2 * time.Hour)}),
		seedRevertJob(t, deps, nil, revertJobOpts{destination: "/dest/organized", startedAt: time.Now().Add(-2 * time.Hour), ops: []revertOpSpec{{movieID: "ABC-001", newPath: "/dest/ABC-001.mp4"}}}),
	} {
		w = doJobReq(http.MethodGet, "/api/v1/jobs/:id/revert-check", "/api/v1/jobs/"+id+"/revert-check", revertCheck(svc))
		require.Equal(t, http.StatusOK, w.Code)
		var chk contracts.RevertCheckResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &chk))
		assert.Equal(t, id, chk.JobID)
		assert.Empty(t, chk.OverlappingBatches)
	}
}

type stubReverter struct {
	err   error
	calls int
}

func (r *stubReverter) RevertBatch(context.Context, string) (*history.RevertBatchResult, error) {
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	return &history.RevertBatchResult{Total: 1, Succeeded: 1}, nil
}
func (r *stubReverter) RevertScrape(ctx context.Context, jobID, _ string) (*history.RevertBatchResult, error) {
	return r.RevertBatch(ctx, jobID)
}

type statusPersistJobRepo struct {
	database.JobRepositoryInterface
	job       *models.Job
	updateErr error
}

func (r *statusPersistJobRepo) FindByID(context.Context, string) (*models.Job, error) {
	j := *r.job
	return &j, nil
}
func (r *statusPersistJobRepo) Update(context.Context, *models.Job) error { return r.updateErr }

type zeroOpRepo struct {
	database.BatchFileOperationRepositoryInterface
}

func (zeroOpRepo) CountByBatchJobIDAndRevertStatus(context.Context, string, models.RevertStatusEnum) (int64, error) {
	return 0, nil
}

func TestRevertBackendAndPersistenceErrors(t *testing.T) {
	for _, single := range []bool{false, true} {
		for _, tc := range []struct {
			name string
			err  error
			code int
		}{
			{"already reverted", history.ErrBatchAlreadyReverted, http.StatusConflict},
			{"no operations", history.ErrNoOperationsFound, http.StatusNotFound},
			{"backend failure", errors.New("private reverter failure"), http.StatusInternalServerError},
		} {
			t.Run(tc.name, func(t *testing.T) {
				job := &models.Job{ID: "job", Status: models.JobStatusOrganized}
				repo := &stubJobRepo{
					findByID: func(_ context.Context, id string) (*models.Job, error) {
						assert.Equal(t, "job", id)
						return job, nil
					},
				}
				rev := &stubReverter{err: tc.err}
				d := JobDeps{JobRepo: repo, Reverter: rev, AllowRevert: true}
				var rec *httptest.ResponseRecorder
				if single {
					rec = doJobReq(http.MethodPost, "/jobs/:id/operations/:movieId/revert", "/jobs/job/operations/MOV-001/revert", revertOperation(d))
				} else {
					rec = doJobReq(http.MethodPost, "/jobs/:id/revert", "/jobs/job/revert", revertBatch(d))
				}
				require.Equal(t, tc.code, rec.Code)
				require.Equal(t, 1, rev.calls)
				require.Equal(t, models.JobStatusOrganized, job.Status)
				require.Nil(t, job.RevertedAt)
				require.NotContains(t, rec.Body.String(), "private reverter failure")
				assert.Zero(t, repo.updateCalls)
			})
		}
	}

	for _, failedStatus := range []models.RevertStatusEnum{models.RevertStatusApplied, models.RevertStatusFailed} {
		t.Run("completion count "+string(failedStatus), func(t *testing.T) {
			job := &models.Job{ID: "job", Status: models.JobStatusOrganized}
			repo := &stubJobRepo{
				findByID: func(_ context.Context, id string) (*models.Job, error) {
					assert.Equal(t, "job", id)
					return job, nil
				},
			}
			failure := errors.New("private count failure")
			var appliedErr error
			if failedStatus == models.RevertStatusApplied {
				appliedErr = failure
			}
			var appliedCalls, failedCalls int
			ops := &stubBatchOpRepo{
				countByJobIDAndStatus: func(_ context.Context, id string, status models.RevertStatusEnum) (int64, error) {
					assert.Equal(t, "job", id)
					switch status {
					case models.RevertStatusApplied:
						appliedCalls++
						return 0, appliedErr
					case models.RevertStatusFailed:
						failedCalls++
						if failedStatus != models.RevertStatusFailed {
							t.Fatalf("unexpected status query %q", status)
						}
						return 0, failure
					default:
						t.Fatalf("unexpected status query %q", status)
						return 0, nil
					}
				},
			}
			rev := &stubReverter{}
			rec := doJobReq(http.MethodPost, "/jobs/:id/operations/:movieId/revert", "/jobs/job/operations/MOV-001/revert", revertOperation(JobDeps{JobRepo: repo, BatchFileOpRepo: ops, Reverter: rev, AllowRevert: true}))
			assert.Equal(t, 1, appliedCalls)
			wantFailed := 0
			if failedStatus == models.RevertStatusFailed {
				wantFailed = 1
			}
			assert.Equal(t, wantFailed, failedCalls)
			require.Equal(t, http.StatusInternalServerError, rec.Code)
			require.Contains(t, rec.Body.String(), "Failed to verify revert completion")
			require.NotContains(t, rec.Body.String(), "private count failure")
			require.Equal(t, 1, rev.calls)
			require.Equal(t, models.JobStatusOrganized, job.Status)
			assert.Zero(t, repo.updateCalls)
		})
	}

	for _, single := range []bool{false, true} {
		store := worker.NewInMemoryJobStore()
		liveID := store.CreateJobBatch(nil).ID.String()
		okRepo := &statusPersistJobRepo{job: &models.Job{ID: liveID, Status: models.JobStatusOrganized}}
		failRepo := &statusPersistJobRepo{job: &models.Job{ID: "p6-fail", Status: models.JobStatusOrganized}, updateErr: errors.New("status update wedged")}
		okDeps := NewJobDeps(okRepo, zeroOpRepo{}, store, &stubReverter{}, nil, true)
		failDeps := NewJobDeps(failRepo, zeroOpRepo{}, nil, &stubReverter{}, nil, true)
		if single {
			require.Equal(t, http.StatusOK, doJobReq(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", "/api/v1/jobs/"+liveID+"/operations/MOV-001/revert", revertOperation(okDeps)).Code)
			require.Equal(t, http.StatusInternalServerError, doJobReq(http.MethodPost, "/api/v1/jobs/:id/operations/:movieId/revert", "/api/v1/jobs/p6-fail/operations/MOV-001/revert", revertOperation(failDeps)).Code)
		} else {
			require.Equal(t, http.StatusOK, doJobReq(http.MethodPost, "/api/v1/jobs/:id/revert", "/api/v1/jobs/"+liveID+"/revert", revertBatch(okDeps)).Code)
			require.Equal(t, http.StatusInternalServerError, doJobReq(http.MethodPost, "/api/v1/jobs/:id/revert", "/api/v1/jobs/p6-fail/revert", revertBatch(failDeps)).Code)
		}
		_, ok := store.GetJobForControl(liveID)
		require.True(t, ok)
	}
}

func TestRevertCheck_FailuresAndFiltering(t *testing.T) {
	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, stage := range []string{"target operations", "job list", "later operations"} {
		t.Run(stage, func(t *testing.T) {
			job := &models.Job{ID: "target", Status: models.JobStatusOrganized, StartedAt: now}
			failure := errors.New("private database detail")
			var targetErr, listErr error
			if stage == "target operations" {
				targetErr = failure
			}
			if stage == "job list" {
				listErr = failure
			}
			repo := &stubJobRepo{
				findByID: func(_ context.Context, id string) (*models.Job, error) {
					assert.Equal(t, "target", id)
					return job, nil
				},
				list: func(context.Context) ([]models.Job, error) {
					return []models.Job{{ID: "later", StartedAt: now.Add(time.Hour)}}, listErr
				},
			}
			var targetCalls, laterCalls int
			ops := &stubBatchOpRepo{
				findByBatchJobID: func(_ context.Context, id string) ([]models.BatchFileOperation, error) {
					switch id {
					case "target":
						targetCalls++
						return []models.BatchFileOperation{{OriginalPath: "/original", NewPath: "/shared", RevertStatus: models.RevertStatusApplied}}, targetErr
					case "later":
						laterCalls++
						if stage != "later operations" {
							t.Fatalf("unexpected FindByBatchJobID(%q)", id)
						}
						return nil, failure
					default:
						t.Fatalf("unexpected FindByBatchJobID(%q)", id)
						return nil, nil
					}
				},
			}
			rec := doJobReq(http.MethodGet, "/jobs/:id/revert-check", "/jobs/target/revert-check", revertCheck(JobDeps{JobRepo: repo, BatchFileOpRepo: ops, AllowRevert: true}))
			assert.Equal(t, 1, targetCalls)
			wantLater := 0
			if stage == "later operations" {
				wantLater = 1
			}
			assert.Equal(t, wantLater, laterCalls)
			require.Equal(t, http.StatusInternalServerError, rec.Code)
			require.NotContains(t, rec.Body.String(), "private database detail")
			require.NotContains(t, rec.Body.String(), "overlapping_batches")
			assert.Zero(t, repo.updateCalls)
		})
	}

	target := models.Job{ID: "b", StartedAt: now, Status: models.JobStatusOrganized}
	repo := &stubJobRepo{
		findByID: func(_ context.Context, id string) (*models.Job, error) {
			assert.Equal(t, "b", id)
			return &target, nil
		},
		list: func(context.Context) ([]models.Job, error) {
			return []models.Job{
				target,
				{ID: "older", StartedAt: now.Add(-time.Hour)},
				{ID: "a", StartedAt: now},
				{ID: "reverted", StartedAt: now.Add(time.Hour), Status: models.JobStatusReverted},
				{ID: "c", StartedAt: now},
			}, nil
		},
	}
	var bCalls, cCalls int
	ops := &stubBatchOpRepo{
		findByBatchJobID: func(_ context.Context, id string) ([]models.BatchFileOperation, error) {
			switch id {
			case "b":
				bCalls++
				return []models.BatchFileOperation{
					{OriginalPath: "/original", NewPath: "/shared", RevertStatus: models.RevertStatusApplied},
					{OriginalPath: "/ignored", NewPath: "/ignored-new", RevertStatus: models.RevertStatusReverted},
				}, nil
			case "c":
				cCalls++
				return []models.BatchFileOperation{
					{OriginalPath: "/shared", NewPath: "/new", RevertStatus: models.RevertStatusApplied},
					{OriginalPath: "/shared", NewPath: "/old", RevertStatus: models.RevertStatusReverted},
					{OriginalPath: "/ignored", NewPath: "/other", RevertStatus: models.RevertStatusApplied},
				}, nil
			default:
				t.Fatalf("unexpected FindByBatchJobID(%q)", id)
				return nil, nil
			}
		},
	}
	rec := doJobReq(http.MethodGet, "/jobs/:id/revert-check", "/jobs/b/revert-check", revertCheck(JobDeps{JobRepo: repo, BatchFileOpRepo: ops, AllowRevert: true}))
	assert.Equal(t, 1, bCalls)
	assert.Equal(t, 1, cCalls)
	require.Equal(t, http.StatusOK, rec.Code)
	var result contracts.RevertCheckResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
	require.Len(t, result.OverlappingBatches, 1)
	require.Equal(t, "c", result.OverlappingBatches[0].JobID)
	require.Equal(t, 1, result.OverlappingBatches[0].OperationCount)
}

type captureEventEmitter struct {
	severity models.EventSeverity
	fields   map[string]any
}

func (e *captureEventEmitter) EmitScraperEvent(context.Context, string, string, models.EventSeverity, map[string]any) error {
	return nil
}
func (e *captureEventEmitter) EmitOrganizeEvent(_ context.Context, _, _ string, severity models.EventSeverity, fields map[string]any) error {
	e.severity, e.fields = severity, fields
	return nil
}
func (e *captureEventEmitter) EmitSystemEvent(context.Context, string, string, models.EventSeverity, map[string]any) error {
	return nil
}
func (e *captureEventEmitter) Stats() (int64, int64) { return 0, 0 }

func TestEmitRevertEvent_HotReloadAndRegisterRoutes(t *testing.T) {
	for _, tc := range []struct {
		res  *history.RevertBatchResult
		want models.EventSeverity
	}{
		{&history.RevertBatchResult{Total: 2, Succeeded: 2}, models.SeverityInfo},
		{&history.RevertBatchResult{Total: 2, Succeeded: 1, Failed: 1}, models.SeverityWarn},
		{&history.RevertBatchResult{Total: 2, Failed: 2}, models.SeverityError},
	} {
		em := &captureEventEmitter{}
		emitRevertEvent(context.Background(), em, "msg", "job-1", tc.res, map[string]any{"movie_id": "M1"})
		assert.Equal(t, tc.want, em.severity)
		assert.Equal(t, "M1", em.fields["movie_id"])
		assert.Equal(t, "job-1", em.fields["job_id"])
	}

	allowed := false
	findCalls := 0
	jobRepo := &stubJobRepo{
		findByID: func(_ context.Context, id string) (*models.Job, error) {
			findCalls++
			assert.Equal(t, "job-1", id)
			return nil, database.ErrNotFound
		},
	}
	deps := NewJobDeps(jobRepo, nil, nil, nil, nil, false)
	deps.AllowRevertFn = func() bool { return allowed }
	h := revertCheck(deps)
	assert.Equal(t, http.StatusForbidden, doJobReq(http.MethodGet, "/jobs/:id/revert-check", "/jobs/job-1/revert-check", h).Code)
	allowed = true
	assert.Equal(t, http.StatusNotFound, doJobReq(http.MethodGet, "/jobs/:id/revert-check", "/jobs/job-1/revert-check", h).Code)
	assert.Equal(t, 1, findCalls)

	dbDeps, _ := setupJobsDeps(t, false)
	g := gin.New().Group("/api/v1")
	assert.NotPanics(t, func() { RegisterRoutes(g, g, newTestJobDeps(dbDeps)) })
}
