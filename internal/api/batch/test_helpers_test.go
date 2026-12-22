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
	"go.uber.org/goleak"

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

func newTestAPIDeps(t *testing.T, jobRepo database.JobRepositoryInterface, opRepo database.BatchFileOperationRepositoryInterface) *core.APIDeps {
	t.Helper()
	return &core.APIDeps{Repos: database.Repositories{JobRepo: jobRepo, BatchFileOpRepo: opRepo}}
}

type stubJobRepo struct {
	database.JobRepositoryInterface
	list func(context.Context) ([]models.Job, error)
}

func (r *stubJobRepo) List(ctx context.Context) ([]models.Job, error) {
	return r.list(ctx)
}

type stubBatchJob struct {
	worker.BatchJobInterface
	id                  string
	profileID           string
	tempDir             string
	statusFn            func() *worker.BatchJobStatus
	cancelFn            func()
	doneFn              func() <-chan struct{}
	getFileResultFn     func(string) (*resultstore.MovieResult, string, bool)
	findMovieResultFn   func(string) (*resultstore.MovieResult, error)
	findFilePathsFn     func(string) []string
	getMovieResultFn    func(string) (*resultstore.MovieResult, error)
	withMovieEditLockFn func(string, func(*worker.LockedMovieOps) error) error
	excludeFamilyFn     func(context.Context, string) error
	applyFieldOvrFn     func(context.Context, string, string, string) (*resultstore.MovieResult, *resultstore.ProvenanceData, map[string]uint64, error)
	startApplyFn        func(context.Context, worker.ApplyPhaseConfig) error
	waitFn              func() error
}

func (s *stubBatchJob) GetID() string        { return s.id }
func (s *stubBatchJob) GetProfileID() string { return s.profileID }
func (s *stubBatchJob) GetTempDir() string   { return s.tempDir }
func (s *stubBatchJob) GetStatus() *worker.BatchJobStatus {
	if s.statusFn != nil {
		return s.statusFn()
	}
	return &worker.BatchJobStatus{}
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
func (s *stubBatchJob) GetMovieResult(fp string) (*resultstore.MovieResult, error) {
	if s.getMovieResultFn != nil {
		return s.getMovieResultFn(fp)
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

func performJSONRequest(router http.Handler, method, target string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func doJSON(t *testing.T, router http.Handler, method, path string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	var buf *bytes.Buffer
	if payload == nil {
		buf = bytes.NewBuffer(nil)
	} else if s, ok := payload.(string); ok {
		buf = bytes.NewBufferString(s)
	} else {
		b, err := json.Marshal(payload)
		require.NoError(t, err)
		buf = bytes.NewBuffer(b)
	}
	return performJSONRequest(router, method, path, buf)
}

func mustUnmarshal[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), "body: %s", w.Body.String())
	return out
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

func writeEvidenceFixture(t *testing.T, content string) (string, string, *config.Config, *core.APIDeps, *evidenceBatchSource) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "EVIDENCE-001.mp4")
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = t.TempDir()
	cfg.API.Security.AllowedDirectories = []string{dir}
	cfg.Scrapers.Priority = []string{"stub-no-poster"}
	deps := createTestDeps(t, cfg, "")
	src := &evidenceBatchSource{}
	deps.CoreDeps.GetRegistry().RegisterInstance(src)
	return dir, file, cfg, deps, src
}

type websocketDialFunc func(string, http.Header) (*websocket.Conn, *http.Response, error)
type websocketUpgradeFunc func(http.ResponseWriter, *http.Request, http.Header) (*websocket.Conn, error)

type testWSConnOptions struct {
	dial            websocketDialFunc
	upgrade         websocketUpgradeFunc
	resultGate      <-chan struct{}
	acceptTimeout   time.Duration
	shutdownStarted chan<- struct{}
	handlerDone     chan<- struct{}
}

type testWSConnResult struct {
	conn *websocket.Conn
	err  error
}

type testWSConnections struct {
	serverConn, clientConn *websocket.Conn
	server                 *httptest.Server
	stop                   chan struct{}
	result                 <-chan testWSConnResult
	shutdownStarted        chan<- struct{}
	closeOnce              sync.Once
	handlerMu              sync.Mutex
	handlerStopping        bool
	handlerWG              sync.WaitGroup
	handlerErr             error
}

func (c *testWSConnections) beginHandler() bool {
	c.handlerMu.Lock()
	defer c.handlerMu.Unlock()
	if c.handlerStopping {
		return false
	}
	c.handlerWG.Add(1)
	return true
}

func (c *testWSConnections) publishHandlerResult(ch chan<- testWSConnResult, v testWSConnResult) {
	c.handlerMu.Lock()
	defer c.handlerMu.Unlock()
	if c.handlerStopping {
		if v.conn != nil {
			_ = v.conn.Close()
		}
		return
	}
	select {
	case ch <- v:
	default:
		if v.conn != nil {
			_ = v.conn.Close()
		}
	}
}

func (c *testWSConnections) Close() {
	c.closeOnce.Do(func() {
		c.handlerMu.Lock()
		close(c.stop)
		c.handlerStopping = true
		c.handlerMu.Unlock()
		if c.shutdownStarted != nil {
			c.shutdownStarted <- struct{}{}
		}
		if c.clientConn != nil {
			_ = c.clientConn.Close()
		}
		if c.serverConn != nil {
			_ = c.serverConn.Close()
		}
		c.server.Close()
		c.handlerWG.Wait()
		select {
		case r := <-c.result:
			if r.conn != nil && r.conn != c.serverConn {
				_ = r.conn.Close()
			}
			c.handlerErr = r.err
		default:
		}
	})
}

func newTestWSConn() (*testWSConnections, error) {
	return newTestWSConnWithOptions(testWSConnOptions{})
}

func newTestWSConnWithOptions(opt testWSConnOptions) (*testWSConnections, error) {
	if opt.acceptTimeout == 0 {
		opt.acceptTimeout = 2 * time.Second
	}
	if opt.dial == nil {
		opt.dial = websocket.DefaultDialer.Dial
	}
	if opt.upgrade == nil {
		up := websocket.Upgrader{ReadBufferSize: 1024, WriteBufferSize: 1024}
		opt.upgrade = up.Upgrade
	}
	resultCh := make(chan testWSConnResult, 1)
	c := &testWSConnections{stop: make(chan struct{}), result: resultCh, shutdownStarted: opt.shutdownStarted}
	c.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !c.beginHandler() {
			return
		}
		defer c.handlerWG.Done()
		if opt.handlerDone != nil {
			defer func() { opt.handlerDone <- struct{}{} }()
		}
		conn, err := opt.upgrade(w, r, nil)
		if err == nil && opt.resultGate != nil {
			<-opt.resultGate
		}
		c.publishHandlerResult(resultCh, testWSConnResult{conn: conn, err: err})
	}))
	clientConn, _, err := opt.dial("ws"+strings.TrimPrefix(c.server.URL, "http"), nil)
	c.clientConn = clientConn
	if err != nil {
		c.Close()
		if c.handlerErr != nil {
			return nil, fmt.Errorf("upgrade websocket: %w", c.handlerErr)
		}
		return nil, fmt.Errorf("dial websocket: %w", err)
	}
	timer := time.NewTimer(opt.acceptTimeout)
	defer timer.Stop()
	select {
	case r := <-resultCh:
		if r.err != nil {
			c.Close()
			return nil, fmt.Errorf("upgrade websocket: %w", r.err)
		}
		c.serverConn = r.conn
		return c, nil
	case <-timer.C:
		c.Close()
		return nil, fmt.Errorf("timeout waiting for server-side websocket connection after %v", opt.acceptTimeout)
	}
}

type websocketMessageReader interface {
	ReadMessage() (int, []byte, error)
}

func readUntilMessage(reader websocketMessageReader, marker string) ([]byte, error) {
	for {
		_, data, err := reader.ReadMessage()
		if err != nil {
			return nil, err
		}
		var msg ws.ProgressMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return nil, fmt.Errorf("decode websocket progress message: %w", err)
		}
		if msg.JobID == "" {
			return nil, fmt.Errorf("decode websocket progress message: missing job_id")
		}
		if msg.JobID == marker {
			return data, nil
		}
	}
}

func registerClientOnHub(hub *ws.Hub, serverConn, clientConn *websocket.Conn) (<-chan struct{}, error) {
	const probeID = "__probe_ready__"
	client := ws.NewClient(serverConn)
	hub.Register(client)
	done := make(chan struct{})
	go func() { defer close(done); client.WritePump() }()
	if err := clientConn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return done, fmt.Errorf("set probe read deadline: %w", err)
	}
	probe := &ws.ProgressMessage{JobID: probeID, Status: ws.ProgressStatusPending}
	stop, senderDone, probeErr := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		defer close(senderDone)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			if err := hub.BroadcastProgress(probe); err != nil {
				probeErr <- err
				return
			}
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
		}
	}()
	_, readErr := readUntilMessage(clientConn, probeID)
	close(stop)
	<-senderDone
	select {
	case err := <-probeErr:
		return done, fmt.Errorf("probe broadcast failed: %w", err)
	default:
	}
	if readErr != nil {
		return done, fmt.Errorf("hub registration probe failed: %w", readErr)
	}
	return done, nil
}

func setupWSHub(t *testing.T) (*core.APIRuntime, *testWSConnections) {
	t.Helper()
	rt := core.NewAPIRuntime(&core.APIDeps{})
	rt.Runtime = core.NewRuntimeState()
	hub := rt.Runtime.ResetWebSocketHub()
	conns, err := newTestWSConn()
	require.NoError(t, err)
	t.Cleanup(conns.Close)
	done, err := registerClientOnHub(hub, conns.serverConn, conns.clientConn)
	require.NoError(t, err)
	t.Cleanup(func() {
		rt.Runtime.Shutdown()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("timeout waiting for websocket WritePump shutdown")
		}
	})
	return rt, conns
}

func TestNewTestWSConnLifecycle(t *testing.T) {
	t.Run("dial failure cleans up", func(t *testing.T) {
		defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
		conns, err := newTestWSConnWithOptions(testWSConnOptions{
			dial: func(string, http.Header) (*websocket.Conn, *http.Response, error) {
				return nil, nil, errors.New("injected dial failure")
			},
		})
		require.Nil(t, conns)
		require.ErrorContains(t, err, "dial websocket: injected dial failure")
	})
	t.Run("upgrade failure cleans up", func(t *testing.T) {
		defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
		conns, err := newTestWSConnWithOptions(testWSConnOptions{
			upgrade: func(http.ResponseWriter, *http.Request, http.Header) (*websocket.Conn, error) {
				return nil, errors.New("injected upgrade failure")
			},
		})
		require.Nil(t, conns)
		require.ErrorContains(t, err, "upgrade websocket: injected upgrade failure")
	})
	t.Run("accept timeout joins late handoff", func(t *testing.T) {
		defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
		gate, upgraded, shutdown, done := make(chan struct{}), make(chan *websocket.Conn, 1), make(chan struct{}, 1), make(chan struct{}, 1)
		up := websocket.Upgrader{ReadBufferSize: 1024, WriteBufferSize: 1024}
		type res struct {
			c   *testWSConnections
			err error
		}
		out := make(chan res, 1)
		go func() {
			c, err := newTestWSConnWithOptions(testWSConnOptions{
				upgrade: func(w http.ResponseWriter, r *http.Request, h http.Header) (*websocket.Conn, error) {
					conn, err := up.Upgrade(w, r, h)
					if err == nil {
						upgraded <- conn
					}
					return conn, err
				},
				resultGate: gate, acceptTimeout: 10 * time.Millisecond, shutdownStarted: shutdown, handlerDone: done,
			})
			out <- res{c, err}
		}()
		serverConn := <-upgraded
		<-shutdown
		select {
		case r := <-out:
			t.Fatalf("returned before gated handler exited: %v %v", r.c, r.err)
		case <-time.After(50 * time.Millisecond):
		}
		close(gate)
		r := <-out
		require.Nil(t, r.c)
		require.ErrorContains(t, r.err, "timeout waiting for server-side websocket connection")
		select {
		case <-done:
		default:
			t.Fatal("Close returned before upgraded handler completed")
		}
		require.Error(t, serverConn.WriteMessage(websocket.TextMessage, []byte("late")))
	})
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
	cfg.Output.Template.FolderFormat = "<ID> [DEFAULT]"
	cfg.Output.Template.SubfolderFormat = []string{}
	cfg.Metadata.NFO.Format.FilenameTemplate = "<ID>.default.nfo"
	cfg.Metadata.NFO.Format.DisplayTitle = "<ID> [DEFAULT-TITLE]"
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	r := gin.New()
	RegisterRoutes(r.Group("/api/v1"), rt)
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

type noPosterStubScraper struct{}

func (s *noPosterStubScraper) Name() string { return "stub-no-poster" }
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

type brokenFS struct {
	afero.Fs
	failOpen, failStat, failRemove, failOpenFile, failMkdirAll func(string) bool
	failRenameAt                                               map[int]bool
	renameCalls                                                int
}

func (b *brokenFS) MkdirAll(n string, p os.FileMode) error {
	if b.failMkdirAll != nil && b.failMkdirAll(n) {
		return errors.New("mkdir wedged")
	}
	return b.Fs.MkdirAll(n, p)
}
func (b *brokenFS) Open(n string) (afero.File, error) {
	if b.failOpen != nil && b.failOpen(n) {
		return nil, errors.New("open wedged")
	}
	return b.Fs.Open(n)
}
func (b *brokenFS) OpenFile(n string, f int, p os.FileMode) (afero.File, error) {
	if b.failOpenFile != nil && b.failOpenFile(n) {
		return nil, errors.New("openfile wedged")
	}
	return b.Fs.OpenFile(n, f, p)
}
func (b *brokenFS) Stat(n string) (os.FileInfo, error) {
	if b.failStat != nil && b.failStat(n) {
		return nil, errors.New("stat wedged")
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

type excludeEdgeStore struct {
	worker.JobStoreInterface
	job        worker.BatchJobInterface
	deleteErr  error
	persistErr error
}

func (s *excludeEdgeStore) GetBatchJob(string) (worker.BatchJobInterface, bool) { return s.job, true }
func (s *excludeEdgeStore) AcquireExclusionAccess(string) (worker.BatchJobInterface, func(), error) {
	return s.job, func() {}, nil
}
func (s *excludeEdgeStore) AcquireEditAccess(string) (worker.BatchJobInterface, func(), error) {
	return s.job, func() {}, nil
}
func (s *excludeEdgeStore) DeleteJob(string) error      { return s.deleteErr }
func (s *excludeEdgeStore) PersistJobByID(string) error { return s.persistErr }

type cropErrorJobStore struct {
	worker.JobStoreInterface
	job worker.BatchJobInterface
}

func (s *cropErrorJobStore) GetBatchJob(string) (worker.BatchJobInterface, bool) { return s.job, true }
func (s *cropErrorJobStore) PersistJobByID(string) error                         { return nil }
func (s *cropErrorJobStore) AcquireEditAccess(string) (worker.BatchJobInterface, func(), error) {
	return s.job, func() {}, nil
}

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

type stubControlledJob struct {
	rescrapeResult *worker.RescrapeResult
	rescrapeErr    error
	status         *worker.BatchJobStatus
}

func (s *stubControlledJob) GetID() string                     { return "stub-job" }
func (s *stubControlledJob) GetProfileID() string              { return "" }
func (s *stubControlledJob) GetJobStatus() models.JobStatus    { return models.JobStatusCompleted }
func (s *stubControlledJob) GetStatus() *worker.BatchJobStatus { return s.status }
func (s *stubControlledJob) GetProgressCounts() worker.JobProgressCounts {
	if s.status == nil {
		return worker.JobProgressCounts{}
	}
	return worker.JobProgressCounts{TotalFiles: s.status.TotalFiles, Completed: s.status.Completed, Failed: s.status.Failed, ApplyGeneration: s.status.ApplyGeneration}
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
func (s *stubControlledJob) Rescrape(context.Context, worker.RescrapeCmd) (*worker.RescrapeResult, error) {
	return s.rescrapeResult, s.rescrapeErr
}
func (s *stubControlledJob) RescrapeDeferred(context.Context, string, worker.RescrapeCmd) (*worker.RescrapeResult, error) {
	return s.rescrapeResult, s.rescrapeErr
}
func (s *stubControlledJob) FinalizeRescrapes(string)                                   {}
func (s *stubControlledJob) Cancel()                                                    {}
func (s *stubControlledJob) MarkReverted()                                              {}
func (s *stubControlledJob) Done() <-chan struct{}                                      { return nil }
func (s *stubControlledJob) SetWorkflow(workflow.WorkflowInterface)                     {}
func (s *stubControlledJob) SetBatchCfg(worker.BatchJobConfig)                          {}
func (s *stubControlledJob) SetJobStatus(models.JobStatus)                              {}
func (s *stubControlledJob) SetOperationModeOverride(operationmode.OperationMode) error { return nil }
func (s *stubControlledJob) SetProfileID(string) error                                  { return nil }
func (s *stubControlledJob) SetPersistError(string)                                     {}
func (s *stubControlledJob) GetResults() []resultstore.MovieResult                      { return nil }
func (s *stubControlledJob) UpdateMovie(context.Context, string, *models.Movie) error   { return nil }
func (s *stubControlledJob) ExcludeFile(string)                                         {}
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
