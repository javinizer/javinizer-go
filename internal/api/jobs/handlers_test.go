package jobs

import (
	"context"
	"encoding/json"
	"errors"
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

func decodeJSON[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
	return v
}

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
	jobRepo, opRepo := database.NewJobRepository(db), database.NewBatchFileOperationRepository(db)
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
		orig, np, st := s.originalPath, s.newPath, s.revertStatus
		if orig == "" {
			orig = "/src/" + s.movieID + ".mp4"
		}
		if np == "" {
			np = "/dest/" + s.movieID + "/" + s.movieID + ".mp4"
		}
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
	updateErr   error
	updateCalls int
}

func (r *stubJobRepo) FindByID(ctx context.Context, id string) (*models.Job, error) {
	return r.findByID(ctx, id)
}
func (r *stubJobRepo) List(ctx context.Context) ([]models.Job, error) { return r.list(ctx) }
func (r *stubJobRepo) Update(context.Context, *models.Job) error {
	r.updateCalls++
	return r.updateErr
}

type stubBatchOpRepo struct {
	database.BatchFileOperationRepositoryInterface
	countByJobID          func(context.Context, string) (int64, error)
	countByJobIDAndStatus func(context.Context, string, models.RevertStatusEnum) (int64, error)
	countByJobIDs         func(context.Context, []string) (map[string]int64, error)
	countRevertedByJobIDs func(context.Context, []string) (map[string]int64, error)
	countNoOpErr          error
	countNoOpCalls        int
	findByBatchJobID      func(context.Context, string) ([]models.BatchFileOperation, error)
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
	r.countNoOpCalls++
	if r.countNoOpErr != nil {
		return nil, r.countNoOpErr
	}
	return nil, errors.New("unexpected CountNoOpByBatchJobIDs call")
}
func (r *stubBatchOpRepo) FindByBatchJobID(ctx context.Context, id string) ([]models.BatchFileOperation, error) {
	return r.findByBatchJobID(ctx, id)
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

type captureEventEmitter struct {
	severity models.EventSeverity
	fields   map[string]any
}

func (*captureEventEmitter) EmitScraperEvent(context.Context, string, string, models.EventSeverity, map[string]any) error {
	return nil
}
func (e *captureEventEmitter) EmitOrganizeEvent(_ context.Context, _, _ string, severity models.EventSeverity, fields map[string]any) error {
	e.severity, e.fields = severity, fields
	return nil
}
func (*captureEventEmitter) EmitSystemEvent(context.Context, string, string, models.EventSeverity, map[string]any) error {
	return nil
}
func (*captureEventEmitter) Stats() (int64, int64) { return 0, 0 }

func TestListAndGetJobsAndOperations(t *testing.T) {
	deps, _ := setupJobsDeps(t, false)
	svc := newTestJobDeps(deps)
	assert.Empty(t, decodeJSON[contracts.JobListResponse](t, doJobReq("GET", "/api/v1/jobs", "/api/v1/jobs", listJobs(svc))).Jobs)
	assert.Equal(t, 404, doJobReq("GET", "/api/v1/jobs/:id", "/api/v1/jobs/nonexistent", getJob(svc)).Code)

	orgID := seedRevertJob(t, deps, nil, revertJobOpts{ops: []revertOpSpec{
		{movieID: "ABC-001"}, {movieID: "ABC-002"}, {movieID: "ABC-003", revertStatus: models.RevertStatusReverted},
	}})
	emptyJobID := seedRevertJob(t, deps, nil, revertJobOpts{})

	item := decodeJSON[contracts.JobListItem](t, doJobReq("GET", "/api/v1/jobs/:id", "/api/v1/jobs/"+orgID, getJob(svc)))
	assert.Equal(t, orgID, item.ID)
	assert.Equal(t, int64(3), item.OperationCount)
	assert.Equal(t, int64(1), item.RevertedCount)

	for _, tc := range []struct {
		id    string
		code  int
		total int64
	}{{orgID, 200, 3}, {"nonexistent-id", 404, 0}, {emptyJobID, 200, 0}} {
		w := doJobReq("GET", "/api/v1/jobs/:id/operations", "/api/v1/jobs/"+tc.id+"/operations", listOperations(svc))
		require.Equal(t, tc.code, w.Code)
		if tc.code != 200 {
			assert.Equal(t, "Job not found", decodeJSON[contracts.ErrorResponse](t, w).Error)
			continue
		}
		resp := decodeJSON[contracts.OperationListResponse](t, w)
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
	}
}

func TestListJobs_SQLAndFallbackFilters(t *testing.T) {
	deps, _ := setupJobsDeps(t, false)
	for _, j := range []*models.Job{
		{ID: "run-fx-1", Status: models.JobStatusRunning, Progress: 0.5, Files: "[]", Excluded: "{}", Results: `{"domain":{},"current_phase":"scrape"}`, FileMatchInfo: "{}"},
		{ID: "org-fx-1", Status: models.JobStatusOrganized, Progress: 1, Files: "[]", Excluded: "{}", Results: `{"domain":{}}`, FileMatchInfo: "{}"},
		{ID: "run-legacy-1", Status: models.JobStatusRunning, Progress: 0.1, Files: "[]", Excluded: "{}", Results: `{"domain":{}}`, FileMatchInfo: "{}"},
		{ID: "run-apply-1", Status: models.JobStatusRunning, Progress: 0.9, Files: "[]", Excluded: "{}", Results: `{"domain":{},"current_phase":"apply"}`, FileMatchInfo: "{}", StartedAt: time.Now().Add(time.Hour)},
	} {
		require.NoError(t, deps.Repos.JobRepo.Create(context.Background(), j))
	}
	svc := newTestJobDeps(deps)
	h := listJobs(svc)
	resp := decodeJSON[contracts.JobListResponse](t, doJobReq("GET", "/api/v1/jobs", "/api/v1/jobs?status=running&phase=scrape&limit=1", h))
	require.Len(t, resp.Jobs, 1)
	assert.Equal(t, "run-legacy-1", resp.Jobs[0].ID)
	resp = decodeJSON[contracts.JobListResponse](t, doJobReq("GET", "/api/v1/jobs", "/api/v1/jobs?status=running&phase=scrape", h))
	require.Len(t, resp.Jobs, 2)
	for _, it := range resp.Jobs {
		assert.NotEqual(t, "run-apply-1", it.ID)
	}
	resp = decodeJSON[contracts.JobListResponse](t, doJobReq("GET", "/api/v1/jobs", "/api/v1/jobs?limit=1", h))
	require.Len(t, resp.Jobs, 1)
	assert.Equal(t, "run-apply-1", resp.Jobs[0].ID)

	fb := svc
	fb.JobRepo = legacyRepo{svc.JobRepo}
	for _, tc := range []struct {
		status, phase string
		limit, want   int
	}{{"running", "scrape", 0, 2}, {"running", "scrape", 1, 1}, {"running", "apply", 0, 1}} {
		got, err := fb.ListJobsWithStatsByStatusAndPhase(context.Background(), tc.status, tc.phase, tc.limit)
		require.NoError(t, err)
		assert.Len(t, got, tc.want)
		if tc.phase == "apply" {
			assert.Equal(t, "run-apply-1", got[0].Job.ID)
		}
	}
	got, err := fb.ListJobsWithStatsByStatus(context.Background(), "", 1)
	require.NoError(t, err)
	assert.Len(t, got, 1)
	got, err = fb.ListJobsWithStatsByStatus(context.Background(), "", 0)
	require.NoError(t, err)
	assert.Len(t, got, 4)

	errSvc := svc
	errSvc.JobRepo = sqlErrRepo{}
	_, err = errSvc.ListJobsWithStatsByStatus(context.Background(), "running", 0)
	require.ErrorContains(t, err, "sql boom")
	errSvc.JobRepo = &stubJobRepo{list: func(context.Context) ([]models.Job, error) { return nil, errors.New("legacy list fail") }}
	_, err = errSvc.ListJobsWithStatsByStatusAndPhase(context.Background(), "running", "scrape", 1)
	require.ErrorContains(t, err, "legacy list fail")
	errSvc.JobRepo = phaseErrRepo{}
	assert.Equal(t, 500, doJobReq("GET", "/api/v1/jobs", "/api/v1/jobs?status=running&phase=scrape&limit=1", listJobs(errSvc)).Code)
}

func TestJobStats_RepositoryBoundaryFailures(t *testing.T) {
	noopRepo := &stubJobRepo{
		findByID: func(context.Context, string) (*models.Job, error) {
			return &models.Job{ID: "job-err", StartedAt: time.Now()}, nil
		},
		list: func(context.Context) ([]models.Job, error) {
			return []models.Job{{ID: "job-err", StartedAt: time.Now()}}, nil
		},
	}
	noopOps := &stubBatchOpRepo{
		countByJobID:          func(context.Context, string) (int64, error) { return 2, nil },
		countByJobIDAndStatus: func(context.Context, string, models.RevertStatusEnum) (int64, error) { return 1, nil },
		countByJobIDs:         func(context.Context, []string) (map[string]int64, error) { return map[string]int64{"job-err": 2}, nil },
		countRevertedByJobIDs: func(context.Context, []string) (map[string]int64, error) { return map[string]int64{}, nil },
		countNoOpErr:          errors.New("w241 outage"),
	}
	deps := NewJobDeps(noopRepo, noopOps, nil, nil, nil, false)
	_, err := deps.GetJobWithStats(context.Background(), "job-err")
	require.ErrorContains(t, err, "w241 outage")
	_, err = deps.ListJobsWithStatsByStatus(context.Background(), "", 0)
	require.ErrorContains(t, err, "w241 outage")

	for _, single := range []bool{true, false} {
		for _, stage := range []string{"operations", "reverted"} {
			t.Run(stage, func(t *testing.T) {
				repo := &stubJobRepo{
					findByID: func(_ context.Context, id string) (*models.Job, error) {
						assert.Equal(t, "job", id)
						return &models.Job{ID: "job"}, nil
					},
					list: func(context.Context) ([]models.Job, error) { return []models.Job{{ID: "job"}}, nil },
				}
				var countCalls, revertedCalls int
				failure := errors.New("count repository unavailable")
				var countErr error
				if stage == "operations" {
					countErr = failure
				}
				ops := &stubBatchOpRepo{
					countByJobID: func(context.Context, string) (int64, error) { countCalls++; return 4, countErr },
					countByJobIDAndStatus: func(context.Context, string, models.RevertStatusEnum) (int64, error) {
						revertedCalls++
						return 0, failure
					},
					countByJobIDs: func(context.Context, []string) (map[string]int64, error) {
						countCalls++
						return map[string]int64{"job": 4}, countErr
					},
					countRevertedByJobIDs: func(context.Context, []string) (map[string]int64, error) { revertedCalls++; return nil, failure },
				}
				d := JobDeps{JobRepo: repo, BatchFileOpRepo: ops}
				if single {
					_, err = d.GetJobWithStats(t.Context(), "job")
				} else {
					_, err = d.ListJobsWithStatsByStatus(t.Context(), "", 0)
				}
				require.ErrorIs(t, err, failure)
				assert.Equal(t, 1, countCalls)
				wantRev := 0
				if stage == "reverted" {
					wantRev = 1
				}
				assert.Equal(t, wantRev, revertedCalls)
				assert.Zero(t, ops.countNoOpCalls)
			})
		}
	}

	repo := &stubJobRepo{findByID: func(context.Context, string) (*models.Job, error) { return &models.Job{ID: "job"}, nil }}
	findCalls := 0
	ops := &stubBatchOpRepo{findByBatchJobID: func(context.Context, string) ([]models.BatchFileOperation, error) {
		findCalls++
		return nil, errors.New("private database detail")
	}}
	rec := doJobReq("GET", "/jobs/:id/operations", "/jobs/job/operations", listOperations(JobDeps{JobRepo: repo, BatchFileOpRepo: ops}))
	assert.Equal(t, 1, findCalls)
	require.Equal(t, 500, rec.Code)
	require.Contains(t, rec.Body.String(), "Failed to retrieve operations")
	require.NotContains(t, rec.Body.String(), "private database detail")

	for _, tc := range []struct {
		method, route, path string
		build               func(JobDeps) gin.HandlerFunc
	}{
		{"GET", "/jobs/:id", "/jobs/job", getJob},
		{"GET", "/jobs/:id/operations", "/jobs/job/operations", listOperations},
		{"POST", "/jobs/:id/revert", "/jobs/job/revert", revertBatch},
		{"POST", "/jobs/:id/operations/:movieId/revert", "/jobs/job/operations/movie/revert", revertOperation},
		{"GET", "/jobs/:id/revert-check", "/jobs/job/revert-check", revertCheck},
	} {
		r := &stubJobRepo{findByID: func(context.Context, string) (*models.Job, error) { return nil, errors.New("database unavailable") }}
		assert.Equal(t, 500, doJobReq(tc.method, tc.route, tc.path, tc.build(JobDeps{JobRepo: r, AllowRevert: true})).Code)
	}
}

func TestRevertHandlers_FlowsAndStatusChecks(t *testing.T) {
	deps, fs := setupJobsDeps(t, true)
	svc := newTestJobDeps(deps)
	disabled := svc
	disabled.AllowRevert = false
	for _, tc := range []struct {
		d                   JobDeps
		m, route, path, sub string
		code                int
	}{
		{disabled, "POST", "/api/v1/jobs/:id/revert", "/api/v1/jobs/some/revert", "Revert is disabled", 403},
		{disabled, "POST", "/api/v1/jobs/:id/operations/:movieId/revert", "/api/v1/jobs/some/operations/ABC-001/revert", "", 403},
		{svc, "POST", "/api/v1/jobs/:id/revert", "/api/v1/jobs/missing/revert", "Job not found", 404},
		{svc, "POST", "/api/v1/jobs/:id/operations/:movieId/revert", "/api/v1/jobs/missing/operations/ABC-001/revert", "", 404},
	} {
		h := revertBatch(tc.d)
		if tc.sub == "" {
			h = revertOperation(tc.d)
		}
		w := doJobReq(tc.m, tc.route, tc.path, h)
		assert.Equal(t, tc.code, w.Code)
		if tc.sub != "" {
			assert.Contains(t, w.Body.String(), tc.sub)
		}
	}
	completedID := seedRevertJob(t, deps, nil, revertJobOpts{status: models.JobStatusCompleted})
	assert.Contains(t, doJobReq("POST", "/api/v1/jobs/:id/revert", "/api/v1/jobs/"+completedID+"/revert", revertBatch(svc)).Body.String(), "not in organized status")
	assert.Contains(t, doJobReq("POST", "/api/v1/jobs/:id/operations/:movieId/revert", "/api/v1/jobs/"+completedID+"/operations/ABC-001/revert", revertOperation(svc)).Body.String(), "not in a revertible status")

	revID := seedRevertJob(t, deps, fs, revertJobOpts{ops: []revertOpSpec{{movieID: "ABC-001", seedFile: true}}})
	require.Equal(t, 200, doJobReq("POST", "/api/v1/jobs/:id/revert", "/api/v1/jobs/"+revID+"/revert", revertBatch(svc)).Code)
	w := doJobReq("POST", "/api/v1/jobs/:id/revert", "/api/v1/jobs/"+revID+"/revert", revertBatch(svc))
	assert.Equal(t, 409, w.Code)
	assert.Contains(t, w.Body.String(), "already reverted")

	partialID := seedRevertJob(t, deps, fs, revertJobOpts{ops: []revertOpSpec{{movieID: "PART-001", seedFile: true, content: "test-content-1"}, {movieID: "PART-002"}}})
	revResp := decodeJSON[contracts.RevertResultResponse](t, doJobReq("POST", "/api/v1/jobs/:id/revert", "/api/v1/jobs/"+partialID+"/revert", revertBatch(svc)))
	assert.Equal(t, 2, revResp.Total)
	assert.GreaterOrEqual(t, revResp.Succeeded, 1)
	assert.Equal(t, models.JobStatusOrganized, revResp.Status)

	for _, id := range []string{
		seedRevertJob(t, deps, nil, revertJobOpts{startedAt: time.Now().Add(-2 * time.Hour)}),
		seedRevertJob(t, deps, nil, revertJobOpts{destination: "/dest/organized", startedAt: time.Now().Add(-2 * time.Hour), ops: []revertOpSpec{{movieID: "ABC-001", newPath: "/dest/ABC-001.mp4"}}}),
	} {
		chk := decodeJSON[contracts.RevertCheckResponse](t, doJobReq("GET", "/api/v1/jobs/:id/revert-check", "/api/v1/jobs/"+id+"/revert-check", revertCheck(svc)))
		assert.Equal(t, id, chk.JobID)
		assert.Empty(t, chk.OverlappingBatches)
	}
}

func TestRevertBackendAndPersistenceErrors(t *testing.T) {
	for _, single := range []bool{false, true} {
		for _, tc := range []struct {
			name string
			err  error
			code int
		}{
			{"already reverted", history.ErrBatchAlreadyReverted, 409},
			{"no operations", history.ErrNoOperationsFound, 404},
			{"backend failure", errors.New("private reverter failure"), 500},
		} {
			t.Run(tc.name, func(t *testing.T) {
				job := &models.Job{ID: "job", Status: models.JobStatusOrganized}
				repo := &stubJobRepo{findByID: func(context.Context, string) (*models.Job, error) { return job, nil }}
				rev := &stubReverter{err: tc.err}
				d := JobDeps{JobRepo: repo, Reverter: rev, AllowRevert: true}
				var rec *httptest.ResponseRecorder
				if single {
					rec = doJobReq("POST", "/jobs/:id/operations/:movieId/revert", "/jobs/job/operations/MOV-001/revert", revertOperation(d))
				} else {
					rec = doJobReq("POST", "/jobs/:id/revert", "/jobs/job/revert", revertBatch(d))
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
			repo := &stubJobRepo{findByID: func(context.Context, string) (*models.Job, error) { return job, nil }}
			failure := errors.New("private count failure")
			var appliedErr error
			if failedStatus == models.RevertStatusApplied {
				appliedErr = failure
			}
			var appliedCalls, failedCalls int
			ops := &stubBatchOpRepo{countByJobIDAndStatus: func(_ context.Context, _ string, status models.RevertStatusEnum) (int64, error) {
				if status == models.RevertStatusApplied {
					appliedCalls++
					return 0, appliedErr
				}
				failedCalls++
				return 0, failure
			}}
			rev := &stubReverter{}
			rec := doJobReq("POST", "/jobs/:id/operations/:movieId/revert", "/jobs/job/operations/MOV-001/revert", revertOperation(JobDeps{JobRepo: repo, BatchFileOpRepo: ops, Reverter: rev, AllowRevert: true}))
			assert.Equal(t, 1, appliedCalls)
			wantFailed := 0
			if failedStatus == models.RevertStatusFailed {
				wantFailed = 1
			}
			assert.Equal(t, wantFailed, failedCalls)
			require.Equal(t, 500, rec.Code)
			require.Contains(t, rec.Body.String(), "Failed to verify revert completion")
			require.NotContains(t, rec.Body.String(), "private count failure")
			require.Equal(t, 1, rev.calls)
			assert.Zero(t, repo.updateCalls)
		})
	}
	zeroOps := &stubBatchOpRepo{countByJobIDAndStatus: func(context.Context, string, models.RevertStatusEnum) (int64, error) { return 0, nil }}
	for _, single := range []bool{false, true} {
		store := worker.NewInMemoryJobStore()
		liveID := store.CreateJobBatch(nil).ID.String()
		okRepo := &stubJobRepo{findByID: func(context.Context, string) (*models.Job, error) {
			j := models.Job{ID: liveID, Status: models.JobStatusOrganized}
			return &j, nil
		}}
		failRepo := &stubJobRepo{findByID: func(context.Context, string) (*models.Job, error) {
			j := models.Job{ID: "p6-fail", Status: models.JobStatusOrganized}
			return &j, nil
		}, updateErr: errors.New("status update wedged")}
		okDeps := NewJobDeps(okRepo, zeroOps, store, &stubReverter{}, nil, true)
		failDeps := NewJobDeps(failRepo, zeroOps, nil, &stubReverter{}, nil, true)
		route, okPath, failPath, build := "/api/v1/jobs/:id/revert", "/api/v1/jobs/"+liveID+"/revert", "/api/v1/jobs/p6-fail/revert", revertBatch
		if single {
			route, okPath, failPath, build = "/api/v1/jobs/:id/operations/:movieId/revert", "/api/v1/jobs/"+liveID+"/operations/MOV-001/revert", "/api/v1/jobs/p6-fail/operations/MOV-001/revert", revertOperation
		}
		require.Equal(t, 200, doJobReq("POST", route, okPath, build(okDeps)).Code)
		require.Equal(t, 500, doJobReq("POST", route, failPath, build(failDeps)).Code)
		_, ok := store.GetJobForControl(liveID)
		require.True(t, ok)
	}
}

func TestRevertCheck_FailuresAndFiltering(t *testing.T) {
	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, stage := range []string{"target operations", "job list", "later operations"} {
		t.Run(stage, func(t *testing.T) {
			failure := errors.New("private database detail")
			var targetErr, listErr error
			if stage == "target operations" {
				targetErr = failure
			} else if stage == "job list" {
				listErr = failure
			}
			repo := &stubJobRepo{
				findByID: func(context.Context, string) (*models.Job, error) {
					return &models.Job{ID: "target", Status: models.JobStatusOrganized, StartedAt: now}, nil
				},
				list: func(context.Context) ([]models.Job, error) {
					return []models.Job{{ID: "later", StartedAt: now.Add(time.Hour)}}, listErr
				},
			}
			var targetCalls, laterCalls int
			ops := &stubBatchOpRepo{findByBatchJobID: func(_ context.Context, id string) ([]models.BatchFileOperation, error) {
				if id == "target" {
					targetCalls++
					return []models.BatchFileOperation{{OriginalPath: "/original", NewPath: "/shared", RevertStatus: models.RevertStatusApplied}}, targetErr
				}
				laterCalls++
				return nil, failure
			}}
			rec := doJobReq("GET", "/jobs/:id/revert-check", "/jobs/target/revert-check", revertCheck(JobDeps{JobRepo: repo, BatchFileOpRepo: ops, AllowRevert: true}))
			assert.Equal(t, 1, targetCalls)
			wantLater := 0
			if stage == "later operations" {
				wantLater = 1
			}
			assert.Equal(t, wantLater, laterCalls)
			require.Equal(t, 500, rec.Code)
			require.NotContains(t, rec.Body.String(), "private database detail")
			require.NotContains(t, rec.Body.String(), "overlapping_batches")
		})
	}
	target := models.Job{ID: "b", StartedAt: now, Status: models.JobStatusOrganized}
	repo := &stubJobRepo{
		findByID: func(context.Context, string) (*models.Job, error) { return &target, nil },
		list: func(context.Context) ([]models.Job, error) {
			return []models.Job{target, {ID: "older", StartedAt: now.Add(-time.Hour)}, {ID: "a", StartedAt: now}, {ID: "reverted", StartedAt: now.Add(time.Hour), Status: models.JobStatusReverted}, {ID: "c", StartedAt: now}}, nil
		},
	}
	var bCalls, cCalls int
	ops := &stubBatchOpRepo{findByBatchJobID: func(_ context.Context, id string) ([]models.BatchFileOperation, error) {
		switch id {
		case "b":
			bCalls++
			return []models.BatchFileOperation{{OriginalPath: "/original", NewPath: "/shared", RevertStatus: models.RevertStatusApplied}, {OriginalPath: "/ignored", NewPath: "/ignored-new", RevertStatus: models.RevertStatusReverted}}, nil
		case "c":
			cCalls++
			return []models.BatchFileOperation{{OriginalPath: "/shared", NewPath: "/new", RevertStatus: models.RevertStatusApplied}, {OriginalPath: "/shared", NewPath: "/old", RevertStatus: models.RevertStatusReverted}, {OriginalPath: "/ignored", NewPath: "/other", RevertStatus: models.RevertStatusApplied}}, nil
		default:
			t.Fatalf("unexpected FindByBatchJobID(%q)", id)
			return nil, nil
		}
	}}
	res := decodeJSON[contracts.RevertCheckResponse](t, doJobReq("GET", "/jobs/:id/revert-check", "/jobs/b/revert-check", revertCheck(JobDeps{JobRepo: repo, BatchFileOpRepo: ops, AllowRevert: true})))
	assert.Equal(t, []int{1, 1}, []int{bCalls, cCalls})
	require.Len(t, res.OverlappingBatches, 1)
	assert.Equal(t, "c", res.OverlappingBatches[0].JobID)
	assert.Equal(t, 1, res.OverlappingBatches[0].OperationCount)
}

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
	allowed, findCalls := false, 0
	jobRepo := &stubJobRepo{findByID: func(context.Context, string) (*models.Job, error) { findCalls++; return nil, database.ErrNotFound }}
	deps := NewJobDeps(jobRepo, nil, nil, nil, nil, false)
	deps.AllowRevertFn = func() bool { return allowed }
	h := revertCheck(deps)
	assert.Equal(t, 403, doJobReq("GET", "/jobs/:id/revert-check", "/jobs/job-1/revert-check", h).Code)
	allowed = true
	assert.Equal(t, 404, doJobReq("GET", "/jobs/:id/revert-check", "/jobs/job-1/revert-check", h).Code)
	assert.Equal(t, 1, findCalls)
	dbDeps, _ := setupJobsDeps(t, false)
	g := gin.New().Group("/api/v1")
	assert.NotPanics(t, func() { RegisterRoutes(g, g, newTestJobDeps(dbDeps)) })
}
