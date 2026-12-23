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
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	actressapi "github.com/javinizer/javinizer-go/internal/api/actress"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	ws "github.com/javinizer/javinizer-go/internal/websocket"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func strPtr(v string) *string           { return &v }
func boolPtr(v bool) *bool              { return &v }
func strSlicePtr(v ...string) *[]string { s := append([]string{}, v...); return &s }
func deref[T any](p *T) T {
	var z T
	if p != nil {
		return *p
	}
	return z
}

func createTestDeps(t *testing.T, cfg *config.Config, configFile string) *core.APIDeps {
	return testkit.CreateTestDeps(t, cfg, configFile)
}

func newTestAPIDeps(jobRepo database.JobRepositoryInterface, opRepo database.BatchFileOperationRepositoryInterface) *core.APIDeps {
	return &core.APIDeps{Repos: database.Repositories{JobRepo: jobRepo, BatchFileOpRepo: opRepo}}
}

type stubJobRepo struct {
	database.JobRepositoryInterface
	list func(context.Context) ([]models.Job, error)
}

func (s *stubJobRepo) List(ctx context.Context) ([]models.Job, error) { return s.list(ctx) }

type stubBatchOpRepo struct {
	database.BatchFileOperationRepositoryInterface
	countByJobIDs         func(context.Context, []string) (map[string]int64, error)
	countRevertedByJobIDs func(context.Context, []string) (map[string]int64, error)
	countNoOpByJobIDs     func(context.Context, []string) (map[string]int64, error)
}

func (r *stubBatchOpRepo) CountByBatchJobIDs(ctx context.Context, ids []string) (map[string]int64, error) {
	return r.countByJobIDs(ctx, ids)
}
func (r *stubBatchOpRepo) CountRevertedByBatchJobIDs(ctx context.Context, ids []string) (map[string]int64, error) {
	return r.countRevertedByJobIDs(ctx, ids)
}
func (r *stubBatchOpRepo) CountNoOpByBatchJobIDs(ctx context.Context, ids []string) (map[string]int64, error) {
	return r.countNoOpByJobIDs(ctx, ids)
}

type stubProfileRepo struct {
	database.ProfileRepositoryInterface
	listCalls, findIDCalls atomic.Int32
	listFn                 func(context.Context) ([]models.Profile, error)
	findByIDFn             func(context.Context, string) (*models.Profile, error)
	findByIDOrSlugNameFn   func(context.Context, string) (*models.Profile, error)
}

func (r *stubProfileRepo) List(ctx context.Context) ([]models.Profile, error) {
	if r.listCalls.Add(1); r.listFn != nil {
		return r.listFn(ctx)
	}
	return r.ProfileRepositoryInterface.List(ctx)
}
func (r *stubProfileRepo) FindByID(ctx context.Context, id string) (*models.Profile, error) {
	if r.findIDCalls.Add(1); r.findByIDFn != nil {
		return r.findByIDFn(ctx, id)
	}
	return r.ProfileRepositoryInterface.FindByID(ctx, id)
}
func (r *stubProfileRepo) FindByIDOrSlugOrName(ctx context.Context, q string) (*models.Profile, error) {
	if r.findByIDOrSlugNameFn != nil {
		return r.findByIDOrSlugNameFn(ctx, q)
	}
	return r.ProfileRepositoryInterface.FindByIDOrSlugOrName(ctx, q)
}

type stubJobStore struct {
	worker.JobStoreInterface
	job             worker.BatchJobInterface
	getBatchJobFn   func(string) (worker.BatchJobInterface, bool)
	acquireRescrape func(string) (worker.ControlledJob, func(), error)
	deleteErr       error
	persistErr      error
}

func (s *stubJobStore) GetBatchJob(id string) (worker.BatchJobInterface, bool) {
	if s.getBatchJobFn != nil {
		return s.getBatchJobFn(id)
	}
	if s.job != nil && (s.JobStoreInterface == nil || id == s.job.GetID()) {
		return s.job, true
	}
	if s.JobStoreInterface != nil {
		return s.JobStoreInterface.GetBatchJob(id)
	}
	return nil, false
}
func (s *stubJobStore) AcquireExclusionAccess(string) (worker.BatchJobInterface, func(), error) {
	return s.job, func() {}, nil
}
func (s *stubJobStore) AcquireEditAccess(string) (worker.BatchJobInterface, func(), error) {
	return s.job, func() {}, nil
}
func (s *stubJobStore) AcquireRescrapeAccess(id string) (worker.ControlledJob, func(), error) {
	if s.acquireRescrape != nil {
		return s.acquireRescrape(id)
	}
	return s.JobStoreInterface.AcquireRescrapeAccess(id)
}
func (s *stubJobStore) DeleteJob(string) error      { return s.deleteErr }
func (s *stubJobStore) PersistJobByID(string) error { return s.persistErr }

type wrapApplyJob struct {
	worker.BatchJobInterface
	startApplyFn func(context.Context, worker.ApplyPhaseConfig) error
}

func (w wrapApplyJob) StartApply(ctx context.Context, cfg worker.ApplyPhaseConfig) error {
	return w.startApplyFn(ctx, cfg)
}

type wrapStatusJob struct {
	worker.BatchJobInterface
	status *worker.BatchJobStatus
}

func (w wrapStatusJob) GetStatus() *worker.BatchJobStatus { return w.status }

type stubBatchJob struct {
	worker.BatchJobInterface
	id, profileID, tempDir string
	status                 *worker.BatchJobStatus
	statusFn               func() *worker.BatchJobStatus
	cancelFn               func()
	doneFn                 func() <-chan struct{}
	getFileResultFn        func(string) (*resultstore.MovieResult, string, bool)
	findMovieResultFn      func(string) (*resultstore.MovieResult, error)
	findFilePathsFn        func(string) []string
	getMovieResultFn       func(string) (*resultstore.MovieResult, error)
	withMovieEditLockFn    func(string, func(*worker.LockedMovieOps) error) error
	excludeFamilyFn        func(context.Context, string) error
	applyFieldOvrFn        func(context.Context, string, string, string) (*resultstore.MovieResult, *resultstore.ProvenanceData, map[string]uint64, error)
	startApplyFn           func(context.Context, worker.ApplyPhaseConfig) error
	waitFn                 func() error
	rescrapeFn             func(context.Context, worker.RescrapeCmd) (*worker.RescrapeResult, error)
	setProfileIDFn         func(string) error
	setWorkflowFn          func(workflow.WorkflowInterface)
}

func (s *stubBatchJob) GetID() string {
	if s.id != "" {
		return s.id
	}
	return "stub-job"
}
func (s *stubBatchJob) GetProfileID() string           { return s.profileID }
func (s *stubBatchJob) GetJobStatus() models.JobStatus { return models.JobStatusCompleted }
func (s *stubBatchJob) GetTempDir() string             { return s.tempDir }
func (s *stubBatchJob) GetStatus() *worker.BatchJobStatus {
	if s.statusFn != nil {
		return s.statusFn()
	}
	if s.status != nil {
		return s.status
	}
	return &worker.BatchJobStatus{}
}
func (s *stubBatchJob) GetProgressCounts() worker.JobProgressCounts {
	if s.status == nil {
		return worker.JobProgressCounts{}
	}
	return worker.JobProgressCounts{TotalFiles: s.status.TotalFiles, Completed: s.status.Completed, Failed: s.status.Failed, ApplyGeneration: s.status.ApplyGeneration}
}
func (s *stubBatchJob) Cancel() {
	if s.cancelFn != nil {
		s.cancelFn()
	}
}
func (s *stubBatchJob) Done() <-chan struct{} {
	if s.doneFn != nil {
		return s.doneFn()
	}
	return nil
}
func (s *stubBatchJob) GetFileResultByResultID(id string) (*resultstore.MovieResult, string, bool) {
	if s.getFileResultFn != nil {
		return s.getFileResultFn(id)
	}
	return nil, "", false
}
func (s *stubBatchJob) FindMovieResultForMovieID(id string) (*resultstore.MovieResult, error) {
	if s.findMovieResultFn != nil {
		return s.findMovieResultFn(id)
	}
	return nil, nil
}
func (s *stubBatchJob) FindFilePathsForMovieID(id string) []string {
	if s.findFilePathsFn != nil {
		return s.findFilePathsFn(id)
	}
	return nil
}
func (s *stubBatchJob) GetMovieResultsForMovieID(string) []*resultstore.MovieResult { return nil }
func (s *stubBatchJob) GetFileMatchInfosForMovieID(string) []models.FileMatchInfo   { return nil }
func (s *stubBatchJob) GetProvenance(string) *resultstore.ProvenanceData            { return nil }
func (s *stubBatchJob) GetMovieResult(fp string) (*resultstore.MovieResult, error) {
	if s.getMovieResultFn != nil {
		return s.getMovieResultFn(fp)
	}
	if s.status != nil {
		return s.status.Results[fp], nil
	}
	return nil, nil
}
func (s *stubBatchJob) WithMovieEditLock(id string, fn func(*worker.LockedMovieOps) error) error {
	if s.withMovieEditLockFn != nil {
		return s.withMovieEditLockFn(id, fn)
	}
	return fn(nil)
}
func (s *stubBatchJob) ExcludeMovieFamily(ctx context.Context, id string) error {
	if s.excludeFamilyFn != nil {
		return s.excludeFamilyFn(ctx, id)
	}
	return nil
}
func (s *stubBatchJob) ApplyFieldOverrideWithRevisions(ctx context.Context, rid, field, src string) (*resultstore.MovieResult, *resultstore.ProvenanceData, map[string]uint64, error) {
	if s.applyFieldOvrFn != nil {
		return s.applyFieldOvrFn(ctx, rid, field, src)
	}
	return nil, nil, nil, nil
}
func (s *stubBatchJob) StartApply(ctx context.Context, cfg worker.ApplyPhaseConfig) error {
	if s.startApplyFn != nil {
		return s.startApplyFn(ctx, cfg)
	}
	return nil
}
func (s *stubBatchJob) Wait() error {
	if s.waitFn != nil {
		return s.waitFn()
	}
	return nil
}
func (s *stubBatchJob) Rescrape(ctx context.Context, cmd worker.RescrapeCmd) (*worker.RescrapeResult, error) {
	if s.rescrapeFn != nil {
		return s.rescrapeFn(ctx, cmd)
	}
	return nil, nil
}
func (s *stubBatchJob) RescrapeDeferred(ctx context.Context, _ string, cmd worker.RescrapeCmd) (*worker.RescrapeResult, error) {
	if s.rescrapeFn != nil {
		return s.rescrapeFn(ctx, cmd)
	}
	return nil, nil
}
func (s *stubBatchJob) FinalizeRescrapes(string) {}
func (s *stubBatchJob) SetProfileID(id string) error {
	if s.setProfileIDFn != nil {
		return s.setProfileIDFn(id)
	}
	return nil
}
func (s *stubBatchJob) SetWorkflow(wf workflow.WorkflowInterface) {
	if s.setWorkflowFn != nil {
		s.setWorkflowFn(wf)
	}
}
func (s *stubBatchJob) SetOperationModeOverride(operationmode.OperationMode) error { return nil }
func (s *stubBatchJob) SetBatchCfg(worker.BatchJobConfig)                          {}
func (s *stubBatchJob) SetJobStatus(models.JobStatus)                              {}

type authorityLookupRepo struct {
	database.MovieRepositoryInterface
	findByContentID func(context.Context, string) (*models.Movie, error)
	findByID        func(context.Context, string) (*models.Movie, error)
}

func (r authorityLookupRepo) FindByContentID(ctx context.Context, id string) (*models.Movie, error) {
	return r.findByContentID(ctx, id)
}
func (r authorityLookupRepo) FindByID(ctx context.Context, id string) (*models.Movie, error) {
	return r.findByID(ctx, id)
}

type authorityProjectionRepo struct {
	authorityLookupRepo
	findProjection func(context.Context, []string, []string) (*database.AuthoritativeMovieProjection, error)
}

func (r authorityProjectionRepo) FindAuthoritativeProjections(ctx context.Context, c, k []string) (*database.AuthoritativeMovieProjection, error) {
	return r.findProjection(ctx, c, k)
}

type brokenFS struct {
	afero.Fs
	openFn       func(string) (afero.File, error)
	statFn       func(string) (os.FileInfo, error)
	failOpen     func(string) bool
	failRemove   func(string) bool
	failMkdirAll func(string) bool
	failRenameAt map[int]bool
	renameCalls  int
}

func (b *brokenFS) MkdirAll(n string, p os.FileMode) error {
	if b.failMkdirAll != nil && b.failMkdirAll(n) {
		return errors.New("mkdir wedged")
	}
	return b.Fs.MkdirAll(n, p)
}
func (b *brokenFS) Open(n string) (afero.File, error) {
	if b.openFn != nil {
		if f, err := b.openFn(n); f != nil || err != nil {
			return f, err
		}
	}
	if b.failOpen != nil && b.failOpen(n) {
		return nil, errors.New("open wedged")
	}
	return b.Fs.Open(n)
}
func (b *brokenFS) Stat(n string) (os.FileInfo, error) {
	if b.statFn != nil {
		return b.statFn(n)
	}
	return b.Fs.Stat(n)
}
func (b *brokenFS) Remove(n string) error {
	if b.failRemove != nil && b.failRemove(n) {
		return errors.New("remove wedged")
	}
	return b.Fs.Remove(n)
}
func (b *brokenFS) Rename(o, n string) error {
	b.renameCalls++
	if b.failRenameAt[b.renameCalls] {
		return errors.New("rename wedged")
	}
	return b.Fs.Rename(o, n)
}

type noPosterStubScraper struct{ name string }

func (s *noPosterStubScraper) Name() string {
	if s.name != "" {
		return s.name
	}
	return "stub-no-poster"
}
func (s *noPosterStubScraper) Search(_ context.Context, id string) (*models.ScraperResult, error) {
	d, _ := time.Parse("2006-01-02", "2024-01-15")
	return &models.ScraperResult{Source: s.Name(), ID: id, ContentID: id, Title: "Rescrape Edge Test", OriginalTitle: "Rescrape Edge Test", ReleaseDate: &d, Actresses: []models.ActressInfo{{FirstName: "Edge", LastName: "Case"}}, Genres: []string{"Test"}}, nil
}
func (s *noPosterStubScraper) GetURL(_ context.Context, id string) (string, error) {
	return "https://example.invalid/" + id, nil
}
func (s *noPosterStubScraper) IsEnabled() bool { return true }
func (s *noPosterStubScraper) Close() error    { return nil }
func (s *noPosterStubScraper) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true}
}

type evidenceBatchSource struct {
	noPosterStubScraper
	calls atomic.Int32
}

func (s *evidenceBatchSource) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	s.calls.Add(1)
	return s.noPosterStubScraper.Search(ctx, id)
}

func seedFile(t *testing.T, path, content string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func sampleJob(id string, started time.Time) models.Job {
	return models.Job{ID: id, Status: models.JobStatusCompleted, TotalFiles: 3, Completed: 3, Progress: 1.0, Destination: "/dest/" + id, StartedAt: started}
}

func badRegexConfig() *config.Config {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Matching.RegexEnabled, cfg.Matching.RegexPattern = true, "(unclosed["
	cfg.API.Security.AllowedDirectories = []string{"/output", "/path"}
	cfg.Output.Operation.OperationMode = "organize"
	return cfg
}

func newDisplayTitlePreviewConfig(tmpl string) *config.Config {
	return &config.Config{
		Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}},
		Metadata: config.MetadataConfig{NFO: config.NFOConfig{Format: config.NFOFormatConfig{DisplayTitle: tmpl}}},
	}
}

func setJobResult(job *worker.BatchJob, filePath string, result *resultstore.MovieResult) {
	if result.ResultID == "" {
		result.ResultID = result.FileMatchInfo.MovieID
	}
	job.Results().UpdateFileResult(filePath, result)
}

func setJobStatus(job *worker.BatchJob, status models.JobStatus) {
	job.Controller().SetJobStatus(status)
}

func setJobDeleted(job *worker.BatchJob, deleted bool) {
	job.Lifecycle().SetDeleted(deleted)
}

func seedCompletedJob(deps *core.APIDeps, cfg *config.Config, path, movieID, title string) *worker.BatchJob {
	job := createJobWithWF(deps, cfg, []string{path})
	addMovieResult(job, path, movieID, title)
	setJobStatus(job, models.JobStatusCompleted)
	return job
}

func seedEvidenceJob(t *testing.T, deps *core.APIDeps, cfg *config.Config, file string) (*worker.BatchJob, *resultstore.MovieResult, *models.Job) {
	t.Helper()
	job := createJobWithWF(deps, cfg, []string{file})
	setJobStatus(job, models.JobStatusCompleted)
	setJobResult(job, file, &resultstore.MovieResult{ResultID: "stable", Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: file, MovieID: "EVIDENCE-001"}, Movie: &models.Movie{ID: "EVIDENCE-001", Title: "committed"}})
	require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
	res, _, ok := job.Results().GetFileResultByResultID("stable")
	require.True(t, ok)
	row, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
	require.NoError(t, err)
	return job, res, row
}

func addMovieResult(job *worker.BatchJob, path, movieID, title string) *resultstore.MovieResult {
	res := &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movieID},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: movieID, Title: title},
		StartedAt:     time.Now(),
	}
	setJobResult(job, path, res)
	return res
}

func createJobWithWF(deps *core.APIDeps, cfg *config.Config, files []string, plans ...*applyplan.Plan) *worker.BatchJob {
	fc, _ := workflow.NewFactoryConfigFromRepos(cfg, deps.CoreDeps.ScraperRegistry, deps.CoreDeps.DB.Repositories())
	factory, err := workflow.NewWorkflowFactory(fc)
	if err != nil {
		panic(fmt.Sprintf("createJobWithWF: factory: %v", err))
	}
	wf, err := factory.NewWorkflow("")
	if err != nil {
		panic(fmt.Sprintf("createJobWithWF: workflow: %v", err))
	}
	var plan *applyplan.Plan
	if len(plans) > 0 {
		plan = plans[0]
	}
	return deps.JobStore.CreateJobBatch(files, &worker.JobConfig{
		ApplyPlan: plan,
		BatchJobDeps: worker.BatchJobDeps{
			WF: wf, BatchCfg: worker.BatchJobConfig{MaxWorkers: cfg.Performance.MaxWorkers, WorkerTimeout: time.Duration(cfg.Performance.WorkerTimeout) * time.Second, ScraperPriority: cfg.Scrapers.Priority, NFOEnabled: cfg.Metadata.NFO.Feature.Enabled},
		},
	})
}

func testStartScrape(ctx context.Context, job *worker.BatchJob, cfg *config.Config, db *database.DB, registry *scraperutil.ScraperRegistry, selectedScrapers []string, strict, force bool) error {
	fc, _ := workflow.NewFactoryConfigFromRepos(cfg, registry, db.Repositories())
	factory, err := workflow.NewWorkflowFactory(fc)
	if err != nil {
		return err
	}
	wf, err := factory.NewWorkflow("")
	if err != nil {
		return err
	}
	job.Controller().SetWorkflow(wf)
	job.Controller().SetBatchCfg(worker.BatchJobConfig{
		MaxWorkers: cfg.Performance.MaxWorkers, WorkerTimeout: time.Duration(cfg.Performance.WorkerTimeout) * time.Second,
		ScraperPriority: cfg.Scrapers.Priority, NFOEnabled: cfg.Metadata.NFO.Feature.Enabled,
	})
	if err := job.Controller().StartScrape(ctx, job.Results().GetFiles(), worker.ScrapePhaseConfig{SelectedScrapers: selectedScrapers, Strict: strict, Force: force}); err != nil {
		return err
	}
	return job.Controller().Wait()
}

func newTestRouter(method, path string, handler gin.HandlerFunc) *gin.Engine {
	r := gin.New()
	r.Handle(method, path, handler)
	return r
}

func newGinCtx(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	return c, w
}

func performRequest(router http.Handler, method, target string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func doJSONCtx(t *testing.T, router http.Handler, ctx context.Context, method, path string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	var buf *bytes.Buffer
	switch v := payload.(type) {
	case nil:
		buf = bytes.NewBuffer(nil)
	case string:
		buf = bytes.NewBufferString(v)
	default:
		b, err := json.Marshal(v)
		require.NoError(t, err)
		buf = bytes.NewBuffer(b)
	}
	req := httptest.NewRequest(method, path, buf).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func doJSON(t *testing.T, router http.Handler, method, path string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	return doJSONCtx(t, router, context.Background(), method, path, payload)
}

func mustUnmarshal[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), "body: %s", w.Body.String())
	return out
}

func postJSON[T any](t *testing.T, router http.Handler, path string, payload any) T {
	t.Helper()
	w := doJSON(t, router, http.MethodPost, path, payload)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	return mustUnmarshal[T](t, w)
}

func assertStatusContains(t *testing.T, w *httptest.ResponseRecorder, want int, subs ...string) {
	t.Helper()
	require.Equal(t, want, w.Code, w.Body.String())
	for _, s := range subs {
		require.Contains(t, w.Body.String(), s)
	}
}

func makeBatchJobStatus(t *testing.T, jsonStr string) *worker.BatchJobStatus {
	t.Helper()
	var s worker.BatchJobStatus
	require.NoError(t, json.Unmarshal([]byte(jsonStr), &s))
	return &s
}

func statusWithPlan(t *testing.T, plan *applyplan.Plan) *worker.BatchJobStatus {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"apply_plan": plan})
	require.NoError(t, err)
	var s worker.BatchJobStatus
	require.NoError(t, json.Unmarshal(payload, &s))
	return &s
}

func previewTableSnapshot(t *testing.T, db *database.DB) string {
	t.Helper()
	var tables []string
	require.NoError(t, db.Raw("SELECT name FROM sqlite_master WHERE type='table' ORDER BY name").Scan(&tables).Error)
	out := map[string]any{}
	for _, table := range tables {
		var rows []map[string]any
		require.NoError(t, db.Raw(fmt.Sprintf("SELECT * FROM %q ORDER BY rowid", table)).Find(&rows).Error)
		out[table] = rows
	}
	data, err := json.Marshal(out)
	require.NoError(t, err)
	return string(data)
}

func writeJPEGColor(t *testing.T, path string, w, h int, c color.RGBA) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, jpeg.Encode(f, img, &jpeg.Options{Quality: 90}))
	require.NoError(t, f.Close())
}

func writeJPEG(t *testing.T, path string, w, h int) {
	t.Helper()
	writeJPEGColor(t, path, w, h, color.RGBA{R: 120, G: 90, B: 40, A: 255})
}

func chdirTemp(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	orig, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(dir))
	t.Cleanup(func() { _ = os.Chdir(orig) })
	return dir
}

func seedImgServer(t *testing.T) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_ = jpeg.Encode(w, image.NewRGBA(image.Rect(0, 0, 64, 96)), &jpeg.Options{Quality: 90})
	}))
	t.Cleanup(ts.Close)
	return ts
}

func waitSignal(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
	}
}

func registerCreateJobBarrier(t *testing.T, db *gorm.DB, name string) (chan struct{}, func()) {
	t.Helper()
	entered, resume := make(chan struct{}), make(chan struct{})
	var blocked atomic.Bool
	var once sync.Once
	release := func() { once.Do(func() { close(resume) }) }
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "jobs" && blocked.CompareAndSwap(false, true) {
			close(entered)
			<-resume
		}
	}))
	t.Cleanup(func() { release(); _ = db.Callback().Create().Remove(name) })
	return entered, release
}

func registerJobSaveFail(t *testing.T, db *gorm.DB, name string, err error) (*atomic.Int32, func()) {
	t.Helper()
	var failed atomic.Int32
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register(name, func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*models.Job); tx.Statement.Table == "jobs" && ok {
			failed.Add(1)
			_ = tx.AddError(err)
		}
	}))
	remove := func() { _ = db.Callback().Update().Remove(name) }
	t.Cleanup(remove)
	return &failed, remove
}

func writeEvidenceFixture(t *testing.T, content string) (string, string, *config.Config, *core.APIDeps, *evidenceBatchSource) {
	t.Helper()
	dir := t.TempDir()
	file := seedFile(t, filepath.Join(dir, "EVIDENCE-001.mp4"), content)
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = t.TempDir()
	cfg.API.Security.AllowedDirectories = []string{dir}
	cfg.Scrapers.Priority = []string{"stub-no-poster"}
	deps := createTestDeps(t, cfg, "")
	src := &evidenceBatchSource{}
	deps.CoreDeps.GetRegistry().RegisterInstance(src)
	return dir, file, cfg, deps, src
}

type testWSConnections struct {
	serverConn, clientConn *websocket.Conn
	server                 *httptest.Server
	closeOnce              sync.Once
	wg                     sync.WaitGroup
}

func (c *testWSConnections) Close() {
	c.closeOnce.Do(func() {
		if c.clientConn != nil {
			_ = c.clientConn.Close()
		}
		if c.serverConn != nil {
			_ = c.serverConn.Close()
		}
		c.server.Close()
		c.wg.Wait()
	})
}

func readUntilMessage(conn *websocket.Conn, marker string) ([]byte, error) {
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return nil, err
		}
		var msg ws.ProgressMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return nil, err
		}
		if msg.JobID == marker {
			return data, nil
		}
	}
}

func readWSProgress(t *testing.T, conn *websocket.Conn, jobID string) ws.ProgressMessage {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Second)))
	data, err := readUntilMessage(conn, jobID)
	require.NoError(t, err)
	var msg ws.ProgressMessage
	require.NoError(t, json.Unmarshal(data, &msg))
	return msg
}

func setupWSHub(t *testing.T) (*core.APIRuntime, *testWSConnections) {
	t.Helper()
	rt := core.NewAPIRuntime(&core.APIDeps{})
	rt.Runtime = core.NewRuntimeState()
	hub := rt.Runtime.ResetWebSocketHub()
	up := websocket.Upgrader{ReadBufferSize: 1024, WriteBufferSize: 1024}
	srvCh := make(chan *websocket.Conn, 1)
	conns := &testWSConnections{}
	conns.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conns.wg.Add(1)
		defer conns.wg.Done()
		conn, err := up.Upgrade(w, r, nil)
		if err == nil {
			srvCh <- conn
		}
	}))
	clientConn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(conns.server.URL, "http"), nil)
	require.NoError(t, err)
	conns.clientConn = clientConn
	conns.serverConn = <-srvCh
	t.Cleanup(conns.Close)

	client := ws.NewClient(conns.serverConn)
	hub.Register(client)
	done := make(chan struct{})
	go func() { defer close(done); client.WritePump() }()
	const probeID = "__probe_ready__"
	stop, senderDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(senderDone)
		tk := time.NewTicker(20 * time.Millisecond)
		defer tk.Stop()
		for {
			if hub.BroadcastProgress(&ws.ProgressMessage{JobID: probeID, Status: ws.ProgressStatusPending}) != nil {
				return
			}
			select {
			case <-stop:
				return
			case <-tk.C:
			}
		}
	}()
	require.NoError(t, conns.clientConn.SetReadDeadline(time.Now().Add(2*time.Second)))
	_, err = readUntilMessage(conns.clientConn, probeID)
	close(stop)
	<-senderDone
	require.NoError(t, err)
	t.Cleanup(func() {
		rt.Runtime.Shutdown()
		waitSignal(t, done, "websocket WritePump shutdown")
	})
	return rt, conns
}

func setupBatchProfileEnv(t *testing.T) (*gin.Engine, *core.APIDeps, *core.APIRuntime, string, string) {
	t.Helper()
	root := t.TempDir()
	src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
	require.NoError(t, os.MkdirAll(src, 0o755))
	require.NoError(t, os.MkdirAll(dst, 0o755))
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = filepath.Join(root, "tmp")
	cfg.API.Security.AllowedDirectories = []string{root}
	cfg.Matching.RegexEnabled, cfg.Matching.RegexPattern = true, `([A-Z]+-\d+)`
	cfg.Output.Template.FolderFormat, cfg.Output.Template.SubfolderFormat = "<ID> [DEFAULT]", []string{}
	cfg.Metadata.NFO.Format.FilenameTemplate, cfg.Metadata.NFO.Format.DisplayTitle = "<ID>.default.nfo", "<ID> [DEFAULT-TITLE]"
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	r := gin.New()
	g := r.Group("/api/v1")
	RegisterRoutes(g, g, rt)
	return r, deps, rt, src, dst
}

func seedProfileForBatch(t *testing.T, deps *core.APIDeps, p *profile.Profile) *models.Profile {
	t.Helper()
	m, err := profile.EncodeModel(p)
	require.NoError(t, err)
	require.NoError(t, deps.Repos.ProfileRepo.Create(context.Background(), m))
	return m
}

func cropJobFixture(t *testing.T, movieID string) (*core.APIDeps, *worker.BatchJob, *gin.Engine) {
	t.Helper()
	chdirTemp(t)
	deps := createTestDeps(t, &config.Config{System: config.SystemConfig{TempDir: "data/temp"}}, "")
	path := "/path/to/" + movieID + ".mp4"
	job := deps.JobStore.CreateJobBatch([]string{path})
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	setJobResult(job, path, &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movieID},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: movieID, Title: "Crop Subject", Poster: models.PosterState{PosterURL: "https://cdn.example/poster.jpg", CoverURL: "https://cdn.example/cover.jpg", ShouldCropPoster: true}},
		StartedAt:     time.Now(),
	})
	writeJPEGColor(t, filepath.Join("data/temp/posters", job.GetID(), movieID+"-full.jpg"), 1000, 600, color.RGBA{R: 120, G: 80, B: 40, A: 255})
	r := gin.New()
	rt := testkit.GetTestRuntime(deps)
	r.POST("/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(rt))
	r.PATCH("/batch/:id/results/:resultId", updateBatchMovie(rt))
	r.POST("/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(rt))
	return deps, job, r
}

func postCrop(t *testing.T, router *gin.Engine, job *worker.BatchJob, resultID string, body contracts.PosterCropRequest) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, router, http.MethodPost, "/batch/"+job.GetID()+"/results/"+resultID+"/poster-crop", body)
}

func postFromURLRequest(t *testing.T, router *gin.Engine, job *worker.BatchJob, resultID, url string) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, router, http.MethodPost, "/batch/"+job.GetID()+"/results/"+resultID+"/poster-from-url", contracts.PosterFromURLRequest{URL: url})
}

func storedMovie(t *testing.T, deps *core.APIDeps, job *worker.BatchJob, filePath string) *models.Movie {
	t.Helper()
	ej, ok := deps.JobStore.GetBatchJob(job.GetID())
	require.True(t, ok)
	res, err := ej.GetMovieResult(filePath)
	require.NoError(t, err)
	require.NotNil(t, res.Movie)
	return res.Movie
}

func fromURLFixtureRealJob(t *testing.T, movieID string) (*core.APIDeps, *worker.BatchJob, *gin.Engine, *httptest.Server) {
	t.Helper()
	deps := createTestDeps(t, &config.Config{System: config.SystemConfig{TempDir: "data/temp"}}, "")
	path := "/path/to/" + movieID + ".mp4"
	job := deps.JobStore.CreateJobBatch([]string{path})
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	ts := seedImgServer(t)
	job.Results().UpdateFileResult(path, &resultstore.MovieResult{
		ResultID: movieID, FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movieID},
		Movie: &models.Movie{ID: movieID}, Status: models.JobStatusCompleted,
	})
	rt := testkit.GetTestRuntime(deps)
	rt.GetRuntime().GetPosterManager(func() poster.PosterManagerInterface {
		return poster.NewPosterManager(deps.GetFs(), "data/temp", &http.Client{}, 0).WithSSRFCheck(func(string) error { return nil })
	})
	return deps, job, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(rt)), ts
}

func newEditHardeningRouter(t *testing.T, cfg *config.Config) (*core.APIDeps, *worker.BatchJob, *gin.Engine) {
	t.Helper()
	deps := createTestDeps(t, cfg, "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/AAA-100.mp4"})
	addMovieResult(job, "/path/to/AAA-100.mp4", "AAA-100", "orig")
	rt := testkit.GetTestRuntime(deps)
	r := gin.New()
	r.PATCH("/batch/:id/results/:resultId", updateBatchMovie(rt))
	r.POST("/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(rt))
	r.POST("/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(rt))
	r.POST("/batch/:id/results/:resultId/field-override", overrideBatchMovieField(rt))
	r.POST("/batch/:id/results/:resultId/exclude", excludeBatchMovie(rt))
	r.POST("/batch/:id/movies/batch-exclude", batchExcludeMovies(rt))
	return deps, job, r
}

func setupOverrideJob(t *testing.T) (*core.APIDeps, *worker.BatchJob, string) {
	t.Helper()
	deps := createTestDeps(t, &config.Config{}, "")
	fp := "/path/to/IPX-535.mp4"
	job := deps.JobStore.CreateJobBatch([]string{fp})
	setJobResult(job, fp, &resultstore.MovieResult{
		ResultID: "IPX-535", FileMatchInfo: models.FileMatchInfo{Path: fp, MovieID: "IPX-535"},
		Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "IPX-535", ContentID: "IPX-535", Title: "Aggregated", Maker: "AggregatedMaker"}, StartedAt: time.Now(),
	})
	job.Results().SetProvenance(fp, &resultstore.ProvenanceData{
		FieldSources:   map[string]string{"maker": "r18dev"},
		ScraperResults: []*models.ScraperResult{{Source: "r18dev", Maker: "R18Maker", Title: "R18Title"}, {Source: "dmm", Maker: "DMMMaker", Title: "DMMTitle"}},
	})
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	return deps, job, "IPX-535"
}

type suppressionWireBatch struct {
	Results map[string]struct {
		Movie    *contracts.MovieView `json:"movie"`
		Revision uint64               `json:"revision"`
		ResultID string               `json:"result_id"`
	} `json:"results"`
}

type suppressionFixture struct {
	deps    *core.APIDeps
	router  *gin.Engine
	job     *worker.BatchJob
	movie   models.Movie
	actress models.Actress
	credit  models.MovieCredit
	paths   []string
}

func newSuppressionFixtureWithConfig(t *testing.T, parts int, cfg *config.Config) *suppressionFixture {
	t.Helper()
	cfg.System.TempDir = t.TempDir()
	f := &suppressionFixture{deps: createTestDeps(t, cfg, "")}
	f.actress = models.Actress{FirstName: "Canonical", LastName: "Name", Verified: true, Origin: "user"}
	require.NoError(t, f.deps.Repos.DB.Create(&f.actress).Error)
	f.movie = models.Movie{ID: "SUPPRESS-API", ContentID: "suppress-api", Title: "Before", DisplayTitle: "Before"}
	require.NoError(t, f.deps.Repos.DB.Create(&f.movie).Error)
	require.NoError(t, f.deps.Repos.DB.Exec("INSERT INTO movie_actresses(movie_content_id,actress_id) VALUES(?,?)", f.movie.ContentID, f.actress.ID).Error)
	f.credit = models.MovieCredit{MovieContentID: f.movie.ContentID, ActressID: f.actress.ID, CreditedName: "Reported", Origin: "user", OverrideName: "Saved override", UserOverride: true, OrderPinned: true, OrderIndex: 3}
	require.NoError(t, f.deps.Repos.DB.Create(&f.credit).Error)
	before := f.stored(t)
	for i := 0; i < parts; i++ {
		f.paths = append(f.paths, fmt.Sprintf("synthetic-%d.mp4", i))
	}
	f.job = f.deps.JobStore.CreateJobBatch(f.paths)
	f.job.Controller().SetJobStatus(models.JobStatusCompleted)
	for i, p := range f.paths {
		setJobResult(f.job, p, &resultstore.MovieResult{ResultID: fmt.Sprintf("suppression-result-%d", i), Revision: 1, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: p, MovieID: f.movie.ID}, Movie: before.Clone(), PersistedMovie: true})
	}
	rt := testkit.GetTestRuntime(f.deps)
	f.router = gin.New()
	f.router.GET("/batch/:id", getBatchJob(rt))
	f.router.PATCH("/batch/:id/results/:resultId", updateBatchMovie(rt))
	root := f.router.Group("/")
	actressapi.RegisterRoutes(root, root, actressapi.NewActressDeps(f.deps.Repos.ContentRepos, f.deps.Repos.TranslationRepos))
	return f
}

func (f *suppressionFixture) read(t *testing.T) suppressionWireBatch {
	t.Helper()
	r := doJSON(t, f.router, http.MethodGet, "/batch/"+f.job.GetID()+"?include_data=true", nil)
	require.Equal(t, http.StatusOK, r.Code, r.Body.String())
	out := mustUnmarshal[suppressionWireBatch](t, r)
	require.Equal(t, f.movie.ContentID, out.Results[f.paths[0]].Movie.Code)
	return out
}

func (f *suppressionFixture) suppress(t *testing.T) {
	t.Helper()
	r := doJSON(t, f.router, http.MethodPost, fmt.Sprintf("/actresses/credits/%d/suppress", f.credit.ID), map[string]bool{"suppressed": true})
	require.Equal(t, http.StatusOK, r.Code, r.Body.String())
}

func (f *suppressionFixture) patch(t *testing.T, req contracts.UpdateMovieRequest, want int) *contracts.MovieResponse {
	t.Helper()
	r := doJSON(t, f.router, http.MethodPatch, "/batch/"+f.job.GetID()+"/results/suppression-result-0", req)
	require.Equal(t, want, r.Code, r.Body.String())
	if want != http.StatusOK {
		return nil
	}
	out := mustUnmarshal[contracts.MovieResponse](t, r)
	return &out
}

func (f *suppressionFixture) stored(t *testing.T) *models.Movie {
	t.Helper()
	m, err := f.deps.Repos.MovieRepo.FindByContentID(t.Context(), f.movie.ContentID)
	require.NoError(t, err)
	return m
}
