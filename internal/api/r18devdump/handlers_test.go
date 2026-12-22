package r18devdump

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
	ws "github.com/javinizer/javinizer-go/internal/websocket"
)

const (
	oneRowDump            = "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n"
	casingDump            = "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n1223bbspgS01_m\tBBSPGS-01\n\\.\n"
	fixtureWaitCeiling    = 60 * time.Second
	fixtureCleanupReserve = 5 * time.Second
	dumpTimeoutStackBytes = 32 << 10
)

var (
	errDumpWaitTimeout         = errors.New("dump wait budget exhausted")
	errDumpDoneMissing         = errors.New("accepted operation has no done channel")
	errDumpFinishedBeforeReady = errors.New("operation finished before fixture readiness")
)

func TestMain(m *testing.M) { gin.SetMode(gin.TestMode); os.Exit(m.Run()) }

func openRawDB(path string) (*sql.DB, error) { return sql.Open("sqlite3", path+"?mode=rwc") }

func newTestHandler(t *testing.T) (*dumpHandler, string) {
	t.Helper()
	dumpPath := filepath.Join(t.TempDir(), "r18dev_dump.db")
	cfg := &config.Config{}
	cfg.Metadata.R18DevDump.Path, cfg.Metadata.R18DevDump.Enabled = dumpPath, true
	rt := core.NewAPIRuntime(&core.APIDeps{CoreDeps: &commandutil.CoreDeps{}})
	rt.SetConfig(cfg)
	h := &dumpHandler{
		rt: rt, httpClient: &http.Client{}, removeFn: os.Remove,
		reloadFn: func(cfg *config.Config, lockHeld bool) error {
			if lockHeld {
				return rt.ReloadConfigLocked(cfg)
			}
			return rt.ReloadConfig(cfg)
		},
	}
	t.Cleanup(func() { shutdownTestHandler(h) })
	return h, dumpPath
}

func newTestHandlerWithHub(t *testing.T) (*dumpHandler, string, *ws.Hub) {
	t.Helper()
	h, dumpPath := newTestHandler(t)
	hub := ws.NewHub()
	ctx, cancel := context.WithCancel(context.Background())
	hubDone := make(chan struct{})
	t.Cleanup(func() { shutdownTestHandler(h); cancel(); <-hubDone })
	go func() { defer close(hubDone); hub.Run(ctx) }()
	h.rt.EnsureRuntime().SetWebSocketHubForTesting(hub)
	return h, dumpPath, hub
}

func shutdownTestHandler(h *dumpHandler) {
	h.rt.Shutdown()
	if old := h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(nil); old != nil {
		_ = old.Close()
	}
}

func buildTestDump(t *testing.T, path, contentID, dvdID string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	db, err := openRawDB(path)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS videos (content_id TEXT NOT NULL PRIMARY KEY, dvd_id TEXT, dvd_id_norm TEXT, title_en TEXT, title_ja TEXT, comment_en TEXT, comment_ja TEXT, runtime_mins INTEGER, release_date TEXT, sample_url TEXT, maker_id TEXT, label_id TEXT, series_id TEXT, jacket_full_url TEXT, jacket_thumb_url TEXT, gallery_full_first TEXT, gallery_full_last TEXT, gallery_thumb_first TEXT, gallery_thumb_last TEXT, site_id TEXT, service_code TEXT)`,
		`CREATE INDEX IF NOT EXISTS idx_videos_dvd_id_norm ON videos(dvd_id_norm)`,
		`CREATE TABLE IF NOT EXISTS dump_meta (key TEXT PRIMARY KEY, value TEXT)`,
	} {
		_, err = db.Exec(q)
		require.NoError(t, err)
	}
	_, err = db.Exec(`INSERT OR REPLACE INTO videos (content_id, dvd_id, dvd_id_norm) VALUES (?, ?, ?)`, contentID, dvdID, "ABF030")
	require.NoError(t, err)
}

func gzipped(body string) []byte {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	_, _ = gw.Write([]byte(body))
	_ = gw.Close()
	return buf.Bytes()
}

func setLatestURL(t *testing.T, url string) {
	t.Helper()
	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = url
	t.Cleanup(func() { r18devdump.LatestDumpURL = orig })
}

func newDumpTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	return newGzipDumpServer(t, oneRowDump, "/dumps/r18dotdev_dump_2026-04-28.sql.gz")
}

func newGzipDumpServer(t *testing.T, dump, dumpPath string) *httptest.Server {
	t.Helper()
	gz := gzipped(dump)
	mux := http.NewServeMux()
	mux.HandleFunc(dumpPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(gz)
	})
	mux.HandleFunc("/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dumpPath, http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func assertNoTmpFiles(t *testing.T, dumpPath string) {
	t.Helper()
	for _, sfx := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
		assert.NoFileExists(t, dumpPath+sfx)
	}
}

func assertNoUploadStages(t *testing.T, dumpPath string) {
	t.Helper()
	stages, err := filepath.Glob(filepath.Join(filepath.Dir(dumpPath), ".r18dev-dump-upload-*"))
	require.NoError(t, err)
	require.Empty(t, stages)
}

func mustSignal(t *testing.T, ch <-chan struct{}, d time.Duration, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatal(msg)
	}
}

func callHandler(ctx context.Context, h gin.HandlerFunc, method, target string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, target, nil).WithContext(ctx)
	h(c)
	return w
}

func dumpStatusRecorder(h *dumpHandler) *httptest.ResponseRecorder {
	return callHandler(context.Background(), h.getStatus, http.MethodGet, "/api/v1/r18dev/dump/status")
}

func clearDumpResponse(h *dumpHandler) *httptest.ResponseRecorder {
	return callHandler(context.Background(), h.clearDump, http.MethodDelete, "/api/v1/r18dev/dump")
}

func startShutdownTestDownload(h *dumpHandler, ctx context.Context, update bool) *httptest.ResponseRecorder {
	return callHandler(ctx, func(c *gin.Context) { h.startDownloadOrUpdate(c, update) }, http.MethodPost, "/dump")
}

func readDumpStatus(t *testing.T, h *dumpHandler) dumpStatusResponse {
	t.Helper()
	w := dumpStatusRecorder(h)
	require.Equal(t, http.StatusOK, w.Code)
	var s dumpStatusResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &s))
	return s
}

func handlerState(h *dumpHandler) (string, string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastError, h.lastErrorKind, h.running
}

func seedStatusError(h *dumpHandler, kind string) {
	h.mu.Lock()
	h.lastError, h.lastErrorKind = "previous failure", kind
	h.mu.Unlock()
}

func seedMatchingDump(t *testing.T, dumpPath, srcURL string) {
	t.Helper()
	buildTestDump(t, dumpPath, "118ipx00535", "IPX-535")
	db, err := openRawDB(dumpPath)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT OR REPLACE INTO dump_meta (key, value) VALUES (?, ?)`, "source_url", srcURL)
	require.NoError(t, err)
	_ = db.Close()
}

type atomicCloser struct {
	calls atomic.Int32
	fn    func()
}

func (c *atomicCloser) Close() error {
	c.calls.Add(1)
	if c.fn != nil {
		c.fn()
	}
	return nil
}

type rtFn func(*http.Request) (*http.Response, error)

func (f rtFn) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type readFn func([]byte) (int, error)

func (f readFn) Read(p []byte) (int, error) { return f(p) }

type writeFn func([]byte) (int, error)

func (f writeFn) Write(p []byte) (int, error) { return f(p) }

type delayedProbeEOF struct {
	io.Reader
	delay   time.Duration
	delayed bool
}

func (r *delayedProbeEOF) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n == 0 && err == io.EOF && !r.delayed {
		r.delayed = true
		time.Sleep(r.delay)
	}
	return n, err
}
func (*delayedProbeEOF) Close() error { return nil }

type stalledProbeBody struct{ ctx context.Context }

func (r *stalledProbeBody) Read([]byte) (int, error) { <-r.ctx.Done(); return 0, r.ctx.Err() }
func (*stalledProbeBody) Close() error               { return nil }

type shutdownBody struct {
	*bytes.Reader
	ctx context.Context
}

func (r *shutdownBody) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF {
		<-r.ctx.Done()
		return 0, r.ctx.Err()
	}
	return n, err
}

func fixtureWaitBudget(now, deadline time.Time, hasDeadline bool) time.Duration {
	if !hasDeadline {
		return fixtureWaitCeiling
	}
	if rem := deadline.Sub(now); rem > fixtureCleanupReserve {
		return min(fixtureWaitCeiling, rem-fixtureCleanupReserve)
	}
	return 0
}

func waitDumpDone(done <-chan struct{}, budget time.Duration) error {
	if done == nil {
		return errDumpDoneMissing
	}
	select {
	case <-done:
		return nil
	default:
	}
	if budget <= 0 {
		return errDumpWaitTimeout
	}
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		return errDumpWaitTimeout
	}
}

func waitDumpReady(done <-chan struct{}, budget time.Duration, ready func() bool) error {
	if done == nil {
		return errDumpDoneMissing
	}
	select {
	case <-done:
		return errDumpFinishedBeforeReady
	default:
	}
	if ready() {
		select {
		case <-done:
			return errDumpFinishedBeforeReady
		default:
			return nil
		}
	}
	if budget <= 0 {
		return errDumpWaitTimeout
	}
	timer, tick := time.NewTimer(budget), time.NewTicker(time.Millisecond)
	defer timer.Stop()
	defer tick.Stop()
	for {
		select {
		case <-done:
			return errDumpFinishedBeforeReady
		case <-timer.C:
			return errDumpWaitTimeout
		case <-tick.C:
			if ready() {
				select {
				case <-done:
					return errDumpFinishedBeforeReady
				default:
					return nil
				}
			}
		}
	}
}

func awaitDoneWith(t *testing.T, h *dumpHandler, budget time.Duration) {
	t.Helper()
	h.mu.Lock()
	done := h.done
	h.mu.Unlock()
	if err := waitDumpDone(done, budget); err != nil {
		t.Fatalf("fixture operation did not finish within %s: %v\n%s", budget, err, dumpTimeoutDiagnostics(h))
	}
}

func awaitFixtureDone(t *testing.T, h *dumpHandler) {
	t.Helper()
	dl, ok := t.Deadline()
	awaitDoneWith(t, h, fixtureWaitBudget(time.Now(), dl, ok))
}

func awaitFixtureReady(t *testing.T, h *dumpHandler, phase string, ready func() bool) {
	t.Helper()
	h.mu.Lock()
	done := h.done
	h.mu.Unlock()
	dl, ok := t.Deadline()
	budget := fixtureWaitBudget(time.Now(), dl, ok)
	if err := waitDumpReady(done, budget, ready); err != nil {
		t.Fatalf("fixture did not reach %s within %s: %v\n%s", phase, budget, err, dumpTimeoutDiagnostics(h))
	}
}

func dumpTimeoutDiagnostics(h *dumpHandler) string {
	state := "handler state unavailable (mutex held)"
	if h.mu.TryLock() {
		doneClosed := false
		select {
		case <-h.done:
			doneClosed = true
		default:
		}
		kind := h.lastErrorKind
		if len(kind) > 64 {
			kind = kind[:64] + "..."
		}
		state = fmt.Sprintf("running=%t done_present=%t done_closed=%t error_kind=%q", h.running, h.done != nil, doneClosed, kind)
		h.mu.Unlock()
	}
	stack := make([]byte, dumpTimeoutStackBytes)
	n := runtime.Stack(stack, true)
	return fmt.Sprintf("%s server_canceled=%t\ngoroutine stacks (bounded to %d bytes, truncated=%t):\n%s", state, h.rt.ServerCtx().Err() != nil, len(stack), n == len(stack), stack[:n])
}

type uploadReq struct {
	body          []byte
	contentType   string
	contentLength int64
}

func buildUploadBody(t *testing.T, data []byte, rawFilename string) uploadReq {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	hdr := textproto.MIMEHeader{}
	hdr.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, rawFilename))
	hdr.Set("Content-Type", "application/octet-stream")
	pw, err := mw.CreatePart(hdr)
	require.NoError(t, err)
	_, err = pw.Write(data)
	require.NoError(t, err)
	require.NoError(t, mw.Close())
	return uploadReq{body: buf.Bytes(), contentType: mw.FormDataContentType(), contentLength: int64(buf.Len())}
}

type uploadTestServer struct {
	srv    *httptest.Server
	client *http.Client
}

func newUploadSrv(t *testing.T, h *dumpHandler, h2 bool) *uploadTestServer {
	t.Helper()
	r := gin.New()
	r.POST("/api/v1/r18dev/dump/upload", h.startUpload)
	r.POST("/api/v1/r18dev/dump/update", h.startUpdate)
	r.POST("/api/v1/r18dev/dump/download", h.startDownload)
	r.DELETE("/api/v1/r18dev/dump", h.clearDump)
	var srv *httptest.Server
	if h2 {
		srv = httptest.NewUnstartedServer(r)
		srv.EnableHTTP2 = true
		srv.StartTLS()
	} else {
		srv = httptest.NewServer(r)
	}
	t.Cleanup(func() { h.rt.Shutdown(); srv.Close(); shutdownTestHandler(h) })
	return &uploadTestServer{srv: srv, client: srv.Client()}
}

func newUploadHandler(t *testing.T) (*dumpHandler, string, *uploadTestServer) {
	t.Helper()
	h, p, _ := newTestHandlerWithHub(t)
	h.reloadFn = func(*config.Config, bool) error { return nil }
	return h, p, newUploadSrv(t, h, false)
}

func (s *uploadTestServer) doUpload(t *testing.T, r uploadReq) (int, string, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, s.srv.URL+"/api/v1/r18dev/dump/upload", bytes.NewReader(r.body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", r.contentType)
	req.ContentLength = r.contentLength
	if r.contentLength < 0 {
		req.TransferEncoding = []string{"chunked"}
	}
	resp, err := s.client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(b), resp.Header.Get("Connection")
}

func (s *uploadTestServer) doClear(t *testing.T) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodDelete, s.srv.URL+"/api/v1/r18dev/dump", nil)
	require.NoError(t, err)
	resp, err := s.client.Do(req)
	require.NoError(t, err)
	return resp
}

func validSidecarFixture(t *testing.T, sourceURL string) []byte {
	t.Helper()
	src := filepath.Join(t.TempDir(), "sidecar.db")
	_, err := r18devdump.Import(context.Background(), strings.NewReader(oneRowDump), src, r18devdump.ImportOptions{SourceURL: sourceURL, SourceDate: "2026-09-20"})
	require.NoError(t, err)
	data, err := os.ReadFile(src)
	require.NoError(t, err)
	return data
}

type deadlineRec struct {
	*httptest.ResponseRecorder
	writeErr error
}

func (*deadlineRec) SetReadDeadline(time.Time) error    { return nil }
func (r *deadlineRec) SetWriteDeadline(time.Time) error { return r.writeErr }

func stageRequest(t *testing.T, h *dumpHandler, pl uploadReq) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(&deadlineRec{ResponseRecorder: rec})
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/upload", bytes.NewReader(pl.body))
	c.Request.Header.Set("Content-Type", pl.contentType)
	h.startUpload(c)
	return rec
}

type stageFastReader struct{ io.Reader }

func (stageFastReader) WriteTo(io.Writer) (int64, error) { panic("WriterTo bypassed cancellation") }

type stageFastWriter struct{ io.Writer }

func (stageFastWriter) ReadFrom(io.Reader) (int64, error) { panic("ReaderFrom bypassed cancellation") }

type stageShutdownFile struct {
	*bytes.Reader
	entered, release chan struct{}
	closed           bool
}

func (f *stageShutdownFile) Read(p []byte) (int, error) {
	close(f.entered)
	<-f.release
	return f.Reader.Read(p)
}
func (f *stageShutdownFile) Close() error { f.closed = true; return nil }

type erroringFile struct{}

func (erroringFile) Read([]byte) (int, error)          { return 0, errors.New("spool read error") }
func (erroringFile) ReadAt([]byte, int64) (int, error) { return 0, errors.New("spool read error") }
func (erroringFile) Seek(int64, int) (int64, error)    { return 0, nil }
func (erroringFile) Close() error                      { return nil }

type gzipThenFsFail struct {
	chunks [][]byte
	err    error
}

func (r *gzipThenFsFail) Read(p []byte) (int, error) {
	if len(r.chunks) == 0 {
		return 0, r.err
	}
	c := r.chunks[0]
	r.chunks = r.chunks[1:]
	return copy(p, c), nil
}

type deadlineErrReader struct {
	n   int
	msg string
}

func (r *deadlineErrReader) Read(p []byte) (int, error) {
	if r.n > 0 {
		r.n--
		p[0] = 'x'
		return 1, nil
	}
	msg := r.msg
	if msg == "" {
		msg = "read"
	}
	return 0, fmt.Errorf("%s: %w", msg, os.ErrDeadlineExceeded)
}
func (*deadlineErrReader) Close() error { return nil }

func TestDumpBasicsRoutesAndHelpers(t *testing.T) {
	t.Run("status search guards", func(t *testing.T) {
		h, path := newTestHandler(t)
		db, err := openRawDB(path)
		require.NoError(t, err)
		_, err = db.Exec(`CREATE TABLE dump_meta (key TEXT PRIMARY KEY, value TEXT)`)
		require.NoError(t, err)
		require.NoError(t, db.Close())
		assert.False(t, readDumpStatus(t, h).Present)

		h2, _ := newTestHandler(t)
		assert.Equal(t, 503, callHandler(t.Context(), h2.search, "GET", "/search?q=ABF-030").Code)
		assert.Equal(t, 400, callHandler(t.Context(), h2.search, "GET", "/search").Code)
		h2.mu.Lock()
		h2.running = true
		h2.mu.Unlock()
		assert.Equal(t, 409, callHandler(t.Context(), h2.startDownload, "POST", "/download").Code)
		assert.Equal(t, 409, callHandler(t.Context(), h2.startUpdate, "POST", "/update").Code)
		assert.Equal(t, 503, callHandler(t.Context(), h2.search, "GET", "/search?q=ABF-030").Code)
	})
	t.Run("search edge cases", func(t *testing.T) {
		h, path := newTestHandler(t)
		db, err := openRawDB(path)
		require.NoError(t, err)
		_, err = db.Exec(`CREATE TABLE videos (content_id TEXT PRIMARY KEY, dvd_id TEXT)`)
		require.NoError(t, err)
		require.NoError(t, db.Close())
		assert.Equal(t, 404, callHandler(t.Context(), h.search, "GET", "/search?q=ABF-030").Code)

		h2, p2 := newTestHandler(t)
		buildTestDump(t, p2, "118abf030", "ABF-030")
		db2, err := openRawDB(p2)
		require.NoError(t, err)
		_, err = db2.Exec(`INSERT INTO videos (content_id, dvd_id, dvd_id_norm, release_date, service_code) VALUES ('lulu00441', NULL, '', '2026-07-03', 'digital')`)
		require.NoError(t, err)
		_ = db2.Close()
		for _, tc := range []struct {
			q, state, dvd string
			nilCID        bool
		}{{"lulu00441", "no_dvd_id", "", false}, {"%20118abf030%20", "mapped", "ABF-030", true}} {
			w := callHandler(t.Context(), h2.search, "GET", "/search?q="+tc.q)
			require.Equal(t, 200, w.Code)
			var resp map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			assert.Equal(t, tc.state, resp["state"])
			if tc.dvd != "" {
				assert.Equal(t, tc.dvd, resp["dvd_id"])
			}
			if tc.nilCID {
				assert.Nil(t, resp["content_id"])
			}
		}
	})
	t.Run("newDumpHandler and RegisterRoutes", func(t *testing.T) {
		cfg := &config.Config{}
		rt := core.NewAPIRuntime(&core.APIDeps{CoreDeps: &commandutil.CoreDeps{}})
		rt.SetConfig(cfg)
		h := newDumpHandler(rt)
		require.NotNil(t, h)
		_ = h.reloadFn(cfg, false)
		unlock := rt.LockReload()
		_ = h.reloadFn(cfg, true)
		unlock()
		r := gin.New()
		g := r.Group("/api/v1")
		RegisterRoutes(g, g, rt)
		paths := map[string]bool{}
		for _, route := range r.Routes() {
			paths[route.Method+" "+route.Path] = true
		}
		for _, want := range []string{"GET /api/v1/r18dev/dump/status", "POST /api/v1/r18dev/dump/download", "POST /api/v1/r18dev/dump/update", "GET /api/v1/r18dev/dump/search"} {
			assert.True(t, paths[want])
		}
	})
	t.Run("broadcast heartbeat helpers and finishDownload", func(t *testing.T) {
		h, _ := newTestHandler(t)
		for _, ph := range []string{"downloading", "done", "error"} {
			h.broadcastProgress(ph, 50, 100, "")
		}
		hh, _, _ := newTestHandlerWithHub(t)
		for _, ph := range []string{"downloading", "importing", "done", "error"} {
			hh.broadcastProgress(ph, 50, 100, "")
		}
		var calls []string
		hh.broadcastProgressFn = func(ph string, _, _ int64, _ string) { calls = append(calls, ph) }
		for _, ph := range []string{"downloading", "importing", "done", "error"} {
			hh.broadcastProgress(ph, 50, 100, "")
		}
		assert.Equal(t, []string{"downloading", "importing", "done", "error"}, calls)
		sc, id, ex := make(chan struct{}), make(chan struct{}), make(chan struct{})
		close(sc)
		go func() { hh.runImportHeartbeat(sc, id, time.Millisecond); close(ex) }()
		time.Sleep(20 * time.Millisecond)
		close(id)
		<-ex
		hh.runImportHeartbeat(make(chan struct{}), id, importHeartbeatInterval)
		var mu sync.Mutex
		var bc []string
		hh.broadcastProgressFn = func(ph string, _, _ int64, _ string) { mu.Lock(); bc = append(bc, ph); mu.Unlock() }
		for range 100 {
			a, b := make(chan struct{}), make(chan struct{})
			close(a)
			close(b)
			hh.runImportHeartbeat(a, b, importHeartbeatInterval)
		}
		assert.Empty(t, bc)
		_, err := fileSize("/nonexistent/path/that/does/not/exist.db")
		assert.Error(t, err)
		assert.Equal(t, commandutil.DefaultR18DevDumpPath, resolveDumpPath(&config.Config{}))
		for _, tc := range []struct {
			done, total int64
			want        float64
		}{{0, 0, -1}, {0, 100, 0}, {50, 100, 50}, {100, 100, 100}, {200, 100, 100}} {
			assert.Equal(t, tc.want, progressPercent(tc.done, tc.total))
		}
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				h.mu.Lock()
				h.running = true
				h.mu.Unlock()
				h.mu.Lock()
				h.running = false
				h.mu.Unlock()
			})
		}
		wg.Wait()
		var fbc []string
		fh := &dumpHandler{running: true, broadcastProgressFn: func(ph string, _, _ int64, _ string) { fbc = append(fbc, ph) }}
		assert.NotPanics(t, func() { fh.finishDownload(false, nil) })
		assert.Equal(t, "dump operation failed unexpectedly", fh.lastError)
		assert.Empty(t, fbc)
		fh.running = true
		fh.finishDownload(false, errors.New("network dropped"))
		assert.Equal(t, "network dropped", fh.lastError)
		fh.running = true
		fh.finishDownload(true, nil)
		assert.Empty(t, fh.lastError)
		assert.Equal(t, []string{"done"}, fbc)
	})
}

func TestDumpDownloadAndUpdateFlows(t *testing.T) {
	t.Run("full download and update unchanged", func(t *testing.T) {
		srv := newDumpTestServer(t)
		h, dumpPath, _ := newTestHandlerWithHub(t)
		h.httpClient, h.reloadFn = srv.Client(), func(*config.Config, bool) error { return nil }
		closer := &atomicCloser{}
		h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(closer)
		seedStatusError(h, "")
		setLatestURL(t, srv.URL+"/latest")
		require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
		le, _, _ := handlerState(h)
		assert.Empty(t, le)
		awaitFixtureDone(t, h)
		lastErr, _, running := handlerState(h)
		assert.True(t, !running && lastErr == "" && closer.calls.Load() == 1)
		assert.FileExists(t, dumpPath)

		hu, pu, _ := newTestHandlerWithHub(t)
		hu.httpClient = srv.Client()
		seedMatchingDump(t, pu, srv.URL+"/dumps/r18dotdev_dump_2026-04-28.sql.gz")
		called := false
		hu.reloadFn = func(*config.Config, bool) error { called = true; return errors.New("reload fail") }
		require.Equal(t, 202, callHandler(t.Context(), hu.startUpdate, "POST", "/update").Code)
		<-hu.done
		assert.True(t, called)
	})
	t.Run("fetch and body errors restore only when dump exists", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			fn   http.HandlerFunc
		}{
			{"status500", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }},
			{"badgzip", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/gzip")
				_, _ = w.Write([]byte("not gzip"))
			}},
		} {
			srv := httptest.NewServer(tc.fn)
			defer srv.Close()
			for _, withDump := range []bool{false, true} {
				h, dumpPath, _ := newTestHandlerWithHub(t)
				h.httpClient = srv.Client()
				called := false
				h.reloadFn = func(*config.Config, bool) error { called = true; return errors.New("restore fail") }
				if withDump {
					buildTestDump(t, dumpPath, "118ipx030", "ABF-030")
				}
				setLatestURL(t, srv.URL+"/latest")
				require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
				<-h.done
				lastErr, _, running := handlerState(h)
				assert.False(t, running)
				assert.NotEmpty(t, lastErr)
				assert.Equal(t, lastErr, readDumpStatus(t, h).LastError)
				assert.Equal(t, withDump, called)
			}
		}
	})
	t.Run("import rename reload failures and nil client", func(t *testing.T) {
		srv := newGzipDumpServer(t, oneRowDump, "/")
		setLatestURL(t, srv.URL)
		for _, mode := range []string{"import", "rename", "reload"} {
			h, dumpPath, _ := newTestHandlerWithHub(t)
			h.httpClient = srv.Client()
			restored := false
			h.reloadFn = func(*config.Config, bool) error {
				restored = true
				if mode == "import" {
					return nil
				}
				return errors.New("reload fail")
			}
			switch mode {
			case "import":
				buildTestDump(t, dumpPath, "118ipx030", "ABF-030")
				blocker := filepath.Join(t.TempDir(), "blocker")
				require.NoError(t, os.WriteFile(blocker, nil, 0o644))
				h.rt.Deps().CoreDeps.GetConfig().Metadata.R18DevDump.Path = filepath.Join(blocker, "sub", "r18dev_dump.db")
			case "rename":
				nonEmpty := filepath.Join(t.TempDir(), "r18dev_dump.db")
				require.NoError(t, os.MkdirAll(nonEmpty, 0o750))
				require.NoError(t, os.WriteFile(filepath.Join(nonEmpty, "sentinel"), []byte("x"), 0o644))
				h.rt.Deps().CoreDeps.GetConfig().Metadata.R18DevDump.Path = nonEmpty
			}
			require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
			<-h.done
			if mode == "import" {
				assert.FileExists(t, dumpPath)
				assert.NotEmpty(t, h.lastError)
			} else if mode == "rename" {
				assert.True(t, restored)
				assert.Contains(t, h.lastError, "rename tmp db")
			}
		}
		ds := newDumpTestServer(t)
		h, dumpPath, _ := newTestHandlerWithHub(t)
		h.httpClient, h.reloadFn = nil, func(*config.Config, bool) error { return nil }
		setLatestURL(t, ds.URL+"/latest")
		t.Setenv("JAVINIZER_R18DEV_DUMP_URL", ds.URL+"/latest")
		require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
		created := assert.Eventually(t, func() bool { _, err := os.Stat(dumpPath); return err == nil }, 60*time.Second, 100*time.Millisecond)
		<-h.done
		_ = os.Remove(dumpPath + ".tmp")
		require.True(t, created)
	})
}

func TestDumpLocksClearAndConcurrency(t *testing.T) {
	t.Run("clear dump cases", func(t *testing.T) {
		h, path := newTestHandler(t)
		buildTestDump(t, path, "118abf030", "ABF-030")
		h.mu.Lock()
		h.running, h.done = true, make(chan struct{})
		h.mu.Unlock()
		defer close(h.done)
		assert.Equal(t, 409, clearDumpResponse(h).Code)
		assert.FileExists(t, path)

		h2, p2 := newTestHandler(t)
		buildTestDump(t, p2, "118abf030", "ABF-030")
		h2.reloadFn = func(*config.Config, bool) error { return errors.New("reload fail") }
		assert.Equal(t, 200, clearDumpResponse(h2).Code)
		assert.NoFileExists(t, p2)

		h3, p3 := newTestHandler(t)
		buildTestDump(t, p3, "118abf030", "ABF-030")
		h3.removeFn = func(p string) error {
			if p == p3 {
				return errors.New("delete fail")
			}
			return os.Remove(p)
		}
		h3.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(&atomicCloser{})
		called := false
		h3.reloadFn = func(_ *config.Config, lockHeld bool) error {
			called = true
			assert.True(t, lockHeld)
			return errors.New("restore fail")
		}
		assert.Equal(t, 500, clearDumpResponse(h3).Code)
		assert.True(t, called)

		for _, tc := range []struct {
			name   string
			status int
			setup  func(*testing.T, *dumpHandler, string)
		}{
			{"missing", 404, func(*testing.T, *dumpHandler, string) {}},
			{"invalid", 400, func(t *testing.T, _ *dumpHandler, p string) {
				require.NoError(t, os.WriteFile(p, []byte("bad"), 0o600))
			}},
			{"delete err", 500, func(t *testing.T, h *dumpHandler, p string) {
				buildTestDump(t, p, "118abf030", "ABF-030")
				h.removeFn = func(string) error { return errors.New("fail") }
			}},
			{"conflict", 409, func(t *testing.T, h *dumpHandler, p string) {
				buildTestDump(t, p, "118abf030", "ABF-030")
				require.True(t, h.tryAcquireDumpOp())
				t.Cleanup(h.releaseDumpOp)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				hc, pc := newTestHandler(t)
				hc.reloadFn = func(*config.Config, bool) error { return nil }
				tc.setup(t, hc, pc)
				seedStatusError(hc, "import")
				require.Equal(t, tc.status, clearDumpResponse(hc).Code)
				after := readDumpStatus(t, hc)
				assert.Equal(t, "previous failure", after.LastError)
				assert.Equal(t, "import", after.LastErrorKind)
				assert.Equal(t, tc.status == 409, after.Running)
			})
		}
	})
	t.Run("readers and clear locking", func(t *testing.T) {
		for _, op := range []string{"status", "search"} {
			h, p := newTestHandler(t)
			buildTestDump(t, p, "118abf030", "ABF-030")
			h.dumpMu.Lock()
			locked, done := true, make(chan struct{})
			var w *httptest.ResponseRecorder
			go func() {
				if op == "status" {
					w = dumpStatusRecorder(h)
				} else {
					w = callHandler(t.Context(), h.search, "GET", "/search?q=ABF-030")
				}
				close(done)
			}()
			defer func() {
				if locked {
					h.dumpMu.Unlock()
				}
				<-done
			}()
			select {
			case <-done:
				t.Fatalf("%s did not wait for dumpMu", op)
			case <-time.After(100 * time.Millisecond):
			}
			h.dumpMu.Unlock()
			locked = false
			mustSignal(t, done, 2*time.Second, op+" did not resume")
			require.Equal(t, 200, w.Code)
		}
		h, p := newTestHandler(t)
		buildTestDump(t, p, "118abf030", "ABF-030")
		h.dumpMu.RLock()
		locked, done := true, make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- clearDumpResponse(h) }()
		defer func() {
			if locked {
				h.dumpMu.RUnlock()
			}
		}()
		select {
		case <-done:
			t.Fatal("clear completed while reader held lock")
		case <-time.After(100 * time.Millisecond):
		}
		h.dumpMu.RUnlock()
		locked = false
		require.Equal(t, 200, (<-done).Code)
		assert.NoFileExists(t, p)

		hc, pc := newTestHandler(t)
		buildTestDump(t, pc, "118abf030", "ABF-030")
		seedStatusError(hc, "import")
		entered, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		hc.reloadFn = func(*config.Config, bool) error { close(entered); <-release; return nil }
		clearDone := make(chan *httptest.ResponseRecorder, 1)
		go func() { clearDone <- clearDumpResponse(hc) }()
		<-entered
		during := readDumpStatus(t, hc)
		require.True(t, during.Running && during.LastError == "previous failure")
		require.Equal(t, 409, clearDumpResponse(hc).Code)
		const readers = 8
		start, errs := make(chan struct{}), make(chan error, readers)
		var wg sync.WaitGroup
		for range readers {
			wg.Go(func() {
				<-start
				for range 100 {
					w := dumpStatusRecorder(hc)
					var s dumpStatusResponse
					if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
						errs <- err
						return
					}
					old := s.LastError == "previous failure" && s.LastErrorKind == "import"
					cur := s.LastError == "" && s.LastErrorKind == ""
					if w.Code != 200 || (!old && !cur) {
						errs <- fmt.Errorf("inconsistent: %d %s", w.Code, w.Body.String())
						return
					}
				}
				errs <- nil
			})
		}
		close(start)
		unblock()
		require.Equal(t, 200, (<-clearDone).Code)
		for range readers {
			require.NoError(t, <-errs)
		}
		wg.Wait()
		after := readDumpStatus(t, hc)
		assert.True(t, !after.Running && !after.Present && after.LastError == "")
	})
	t.Run("publish holds reload lock import does not and cancel on swap", func(t *testing.T) {
		srv := newDumpTestServer(t)
		h, p, _ := newTestHandlerWithHub(t)
		h.httpClient = srv.Client()
		pubStart, pubRel := make(chan bool, 1), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(pubRel) })
		defer unblock()
		h.reloadFn = func(_ *config.Config, lockHeld bool) error { pubStart <- lockHeld; <-pubRel; return nil }
		closer := &atomicCloser{}
		h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(closer)
		setLatestURL(t, srv.URL+"/latest")
		require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
		require.True(t, <-pubStart)
		assert.EqualValues(t, 1, closer.calls.Load())
		assert.FileExists(t, p)
		snapDone := make(chan struct{})
		go func() { _ = h.rt.GetAPIConfig(); close(snapDone) }()
		select {
		case <-snapDone:
			t.Fatal("snapshot bypassed reload lock")
		case <-time.After(100 * time.Millisecond):
		}
		unblock()
		<-h.done
		<-snapDone

		impStart, proceed := make(chan struct{}), make(chan struct{})
		relImp := sync.OnceFunc(func() { close(proceed) })
		defer relImp()
		slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/gzip")
			gw := gzip.NewWriter(w)
			_, _ = gw.Write([]byte("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n"))
			_ = gw.Flush()
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(impStart)
			<-proceed
			_, _ = gw.Write([]byte("\\.\n"))
			_ = gw.Close()
		}))
		defer slowSrv.Close()
		h2, p2, _ := newTestHandlerWithHub(t)
		h2.httpClient = slowSrv.Client()
		setLatestURL(t, slowSrv.URL+"/dumps/r18dotdev_dump_2026-04-28.sql.gz")
		require.Equal(t, 202, callHandler(t.Context(), h2.startDownload, "POST", "/download").Code)
		<-impStart
		require.Eventually(t, func() bool { _, err := os.Stat(p2 + ".tmp"); return err == nil }, 3*time.Second, 50*time.Millisecond)
		time.Sleep(150 * time.Millisecond)
		done := make(chan error, 1)
		go func() { done <- h2.rt.ReloadConfig(h2.rt.Deps().CoreDeps.GetConfig()) }()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(2 * time.Second):
			t.Fatal("ReloadConfig blocked during import stream")
		}
		relImp()
		<-h2.done
		if old := h2.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(nil); old != nil {
			_ = old.Close()
		}

		hc, _, _ := newTestHandlerWithHub(t)
		hc.httpClient = srv.Client()
		setLatestURL(t, srv.URL+"/latest")
		unlock := hc.rt.LockReload()
		locked := true
		defer func() {
			if locked {
				unlock()
			}
		}()
		require.Equal(t, 202, callHandler(t.Context(), hc.startDownload, "POST", "/download").Code)
		require.Eventually(t, func() bool {
			if hc.dumpMu.TryLock() {
				hc.dumpMu.Unlock()
				return false
			}
			return true
		}, 5*time.Second, 5*time.Millisecond)
		sdDone := make(chan struct{})
		go func() { hc.rt.Shutdown(); close(sdDone) }()
		require.Eventually(t, func() bool { return hc.rt.ServerCtx().Err() != nil }, 5*time.Second, 5*time.Millisecond)
		unlock()
		locked = false
		mustSignal(t, sdDone, 5*time.Second, "shutdown did not finish")
		assert.Contains(t, hc.lastError, "context canceled")
	})
}

func TestStartDownload_StallsAndSteady(t *testing.T) {
	for _, tc := range []struct {
		name, wantErr string
		sendBody      bool
	}{
		{"body stall", "parse dump:", true},
		{"headers stall", "fetch dump:", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reqCh, rel := make(chan struct{}), make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.sendBody {
					w.Header().Set("Content-Type", "application/gzip")
					gw := gzip.NewWriter(w)
					_, _ = gw.Write([]byte("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n"))
					_ = gw.Flush()
					if f, ok := w.(http.Flusher); ok {
						f.Flush()
					}
				}
				close(reqCh)
				select {
				case <-r.Context().Done():
				case <-rel:
				}
			}))
			defer srv.Close()
			defer close(rel)
			h, dumpPath, _ := newTestHandlerWithHub(t)
			h.httpClient, h.reloadFn, h.stallTimeout = srv.Client(), func(*config.Config, bool) error { return nil }, 100*time.Millisecond
			t.Setenv("JAVINIZER_R18DEV_DUMP_URL", srv.URL+"/dump.sql.gz")
			require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
			mustSignal(t, reqCh, 5*time.Second, "request never arrived")
			mustSignal(t, h.done, 10*time.Second, "stalled download must abort promptly")
			lastErr, _, running := handlerState(h)
			assert.False(t, running)
			assert.Contains(t, lastErr, "download stalled (no data received for 100ms)")
			assert.Contains(t, lastErr, tc.wantErr)
			assert.NoFileExists(t, dumpPath)
			assertNoTmpFiles(t, dumpPath)
		})
	}
	t.Run("slow but steady succeeds", func(t *testing.T) {
		var body strings.Builder
		body.WriteString("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n")
		for i := range 20 {
			fmt.Fprintf(&body, "content%03d\tDVD-%03d\n", i, i)
		}
		body.WriteString("\\.\n")
		durCh := make(chan time.Duration, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			w.Header().Set("Content-Type", "application/gzip")
			gw := gzip.NewWriter(w)
			flusher, _ := w.(http.Flusher)
			for _, line := range strings.SplitAfter(body.String(), "\n") {
				if line == "" {
					continue
				}
				_, _ = gw.Write([]byte(line))
				_ = gw.Flush()
				if flusher != nil {
					flusher.Flush()
				}
				select {
				case <-r.Context().Done():
					return
				case <-time.After(120 * time.Millisecond):
				}
			}
			_ = gw.Close()
			durCh <- time.Since(start)
		}))
		defer srv.Close()
		h, dumpPath, _ := newTestHandlerWithHub(t)
		h.httpClient, h.reloadFn, h.stallTimeout = srv.Client(), func(*config.Config, bool) error { return nil }, time.Second
		t.Setenv("JAVINIZER_R18DEV_DUMP_URL", srv.URL+"/dump.sql.gz")
		require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
		mustSignal(t, h.done, 10*time.Second, "slow-but-steady download should complete")
		lastErr, _, _ := handlerState(h)
		assert.Empty(t, lastErr)
		require.FileExists(t, dumpPath)
		assert.Greater(t, <-durCh, 2*h.stallTimeout)
		store, err := r18devdump.Open(dumpPath)
		require.NoError(t, err)
		defer func() { _ = store.Close() }()
		stats, err := store.Stats(context.Background())
		require.NoError(t, err)
		assert.Equal(t, int64(20), stats.RowCount)
	})
	t.Run("complete chunked dump survives stalled EOF probe", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Range") != "" {
				<-r.Context().Done()
				return
			}
			w.Header().Set("ETag", `"stable-complete-object"`)
			w.Header().Set("Content-Type", "application/gzip")
			w.(http.Flusher).Flush()
			gz := gzip.NewWriter(w)
			_, _ = gz.Write([]byte(oneRowDump))
			_ = gz.Close()
		}))
		defer srv.Close()
		defer srv.CloseClientConnections()
		h, path := newTestHandler(t)
		h.stallTimeout, h.eofProbeHeaderTimeout = 100*time.Millisecond, 400*time.Millisecond
		h.httpClient, h.reloadFn = srv.Client(), func(*config.Config, bool) error { return nil }
		t.Setenv("JAVINIZER_R18DEV_DUMP_URL", srv.URL+"/complete.sql.gz")
		require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
		mustSignal(t, h.done, 20*time.Second, "download did not finish")
		lastErr, _, _ := handlerState(h)
		require.Empty(t, lastErr)
		store, err := r18devdump.Open(path)
		require.NoError(t, err)
		defer func() { _ = store.Close() }()
		stats, err := store.Stats(context.Background())
		require.NoError(t, err)
		require.EqualValues(t, 1, stats.RowCount)
	})
}

func TestEOFProbe_PreservesNearlySpentPayloadBudget(t *testing.T) {
	payload := gzipped("complete member\n")
	for _, adoptBody := range []bool{false, true} {
		t.Run(fmt.Sprint("adopt=", adoptBody), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				watchdog := newStallWatchdog(5 * time.Second)
				defer watchdog.Stop()
				go watchdog.run(ctx, cancel)
				probes := 0
				client := &http.Client{Transport: rtFn(func(req *http.Request) (*http.Response, error) {
					if req.Header.Get("Range") == "" {
						return &http.Response{StatusCode: 200, ContentLength: -1, Request: req, Header: http.Header{"Etag": {`"stable-v1"`}}, Body: &delayedProbeEOF{Reader: bytes.NewReader(payload), delay: 4 * time.Second}}, nil
					}
					probes++
					if !adoptBody {
						<-req.Context().Done()
						return nil, req.Context().Err()
					}
					sz := len(payload)
					return &http.Response{StatusCode: 206, Request: req, Header: http.Header{"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", sz, sz+19, sz+20)}}, Body: &stalledProbeBody{ctx: req.Context()}}, nil
				})}
				start := time.Now()
				var got []byte
				_, err := r18devdump.DownloadWithOptions(ctx, client, "", func(int64, int64) { watchdog.Ping() }, func(r io.Reader, _ r18devdump.DownloadResult) error {
					var readErr error
					got, readErr = io.ReadAll(&eofDetectReader{r: watchdog.reader(r), onEOF: watchdog.Stop})
					return readErr
				}, r18devdump.DownloadOptions{OnEOFProbeStart: watchdog.Pause, OnEOFProbeDone: watchdog.Resume})
				require.Equal(t, 1, probes)
				if adoptBody {
					require.ErrorIs(t, err, context.Canceled)
					require.True(t, watchdog.Fired())
					require.Equal(t, 5*time.Second, time.Since(start))
				} else {
					require.NoError(t, err)
					require.False(t, watchdog.Fired())
					require.Equal(t, "complete member\n", string(got))
					require.Greater(t, time.Since(start), 5*time.Second)
				}
			})
		})
	}
}

func TestDumpShutdownAndRetryLifecycle(t *testing.T) {
	t.Run("cancels and joins after request ends", func(t *testing.T) {
		for _, update := range []bool{false, true} {
			h, _ := newTestHandler(t)
			h.stallTimeout = time.Hour
			started, canceled, release := make(chan context.Context, 1), make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			t.Cleanup(func() { unblock(); h.rt.Shutdown() })
			h.httpClient = &http.Client{Transport: rtFn(func(req *http.Request) (*http.Response, error) {
				started <- req.Context()
				<-req.Context().Done()
				close(canceled)
				<-release
				return nil, req.Context().Err()
			})}
			t.Setenv("JAVINIZER_R18DEV_DUMP_URL", "https://offline.invalid/dump.sql.gz")
			reqCtx, cancelReq := context.WithCancel(context.Background())
			defer cancelReq()
			require.Equal(t, 202, startShutdownTestDownload(h, reqCtx, update).Code)
			wCtx := <-started
			cancelReq()
			require.NoError(t, wCtx.Err())
			_, hasDL := wCtx.Deadline()
			require.False(t, hasDL)
			require.False(t, h.rt.WaitBackgroundTasks(time.Millisecond))
			require.Equal(t, 409, startShutdownTestDownload(h, context.Background(), update).Code)
			sdDone := make(chan struct{})
			go func() { h.rt.Shutdown(); close(sdDone) }()
			<-canceled
			select {
			case <-sdDone:
				t.Fatal("shutdown returned early")
			default:
			}
			unblock()
			<-sdDone
			require.True(t, h.rt.WaitBackgroundTasks(time.Second))
			require.Contains(t, h.lastError, "context canceled")
			require.Equal(t, 503, startShutdownTestDownload(h, context.Background(), update).Code)
		}
	})
	t.Run("rejects before launch stall retry and synthetic import shutdown", func(t *testing.T) {
		h, _ := newTestHandler(t)
		h.rt.Shutdown()
		h.httpClient = &http.Client{Transport: rtFn(func(*http.Request) (*http.Response, error) { t.Error("launched"); return nil, errors.New("bad") })}
		require.Equal(t, 503, startShutdownTestDownload(h, context.Background(), false).Code)
		require.Nil(t, h.done)

		hs, _ := newTestHandler(t)
		defer hs.rt.Shutdown()
		hs.stallTimeout = 10 * time.Millisecond
		t.Setenv("JAVINIZER_R18DEV_DUMP_URL", "https://offline.invalid/dump.sql.gz")
		hs.httpClient = &http.Client{Transport: rtFn(func(req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		})}
		for range 2 {
			require.Equal(t, 202, startShutdownTestDownload(hs, context.Background(), false).Code)
			<-hs.done
			require.True(t, hs.rt.WaitBackgroundTasks(time.Second))
			require.Contains(t, hs.lastError, "download stalled")
			require.NoError(t, hs.rt.ServerCtx().Err())
		}

		hi, path := newTestHandler(t)
		hi.stallTimeout = time.Hour
		t.Cleanup(hi.rt.Shutdown)
		var pref bytes.Buffer
		gw := gzip.NewWriter(&pref)
		_, _ = gw.Write([]byte("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n"))
		_ = gw.Flush()
		hi.httpClient = &http.Client{Transport: rtFn(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(&shutdownBody{Reader: bytes.NewReader(pref.Bytes()), ctx: req.Context()}), ContentLength: -1, Request: req}, nil
		})}
		t.Setenv("JAVINIZER_R18DEV_DUMP_URL", "https://offline.invalid/dump.sql.gz")
		require.Equal(t, 202, startShutdownTestDownload(hi, context.Background(), false).Code)
		require.Eventually(t, func() bool { _, err := os.Stat(path + ".tmp"); return err == nil }, 5*time.Second, time.Millisecond)
		hi.rt.Shutdown()
		require.Contains(t, hi.lastError, "context canceled")
		assert.NoFileExists(t, path)
		assertNoTmpFiles(t, path)

		hok, pok := newTestHandler(t)
		defer hok.rt.Shutdown()
		hok.reloadFn = func(*config.Config, bool) error { return nil }
		pl := gzipped("COPY public.derived_video (content_id, dvd_id) FROM stdin;\nsynthetic001\tTEST-001\n\\.\n")
		hok.httpClient = &http.Client{Transport: rtFn(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(pl)), ContentLength: int64(len(pl)), Request: req}, nil
		})}
		for range 2 {
			require.Equal(t, 202, startShutdownTestDownload(hok, context.Background(), false).Code)
			awaitFixtureDone(t, hok)
			require.True(t, hok.lastError == "")
			require.FileExists(t, pok)
		}
	})
}

func TestFixtureWaitsAndHarness(t *testing.T) {
	t.Run("done and readiness waits", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			done := make(chan struct{})
			go func() { time.Sleep(6 * time.Second); close(done) }()
			start := time.Now()
			require.NoError(t, waitDumpDone(done, fixtureWaitBudget(start, time.Time{}, false)))
			require.Equal(t, 6*time.Second, time.Since(start))
			require.ErrorIs(t, waitDumpDone(make(chan struct{}), fixtureWaitBudget(start, time.Time{}, false)), errDumpWaitTimeout)
			dl := time.Now().Add(15 * time.Second)
			require.ErrorIs(t, waitDumpDone(make(chan struct{}), fixtureWaitBudget(time.Now(), dl, true)), errDumpWaitTimeout)
			require.Equal(t, 5*time.Second, time.Until(dl))
			d2 := make(chan struct{})
			go func() { time.Sleep(6 * time.Second); close(d2) }()
			defer func() { <-d2 }()
			require.ErrorIs(t, waitDumpDone(d2, 5*time.Second), errDumpWaitTimeout)
			closed := make(chan struct{})
			close(closed)
			require.NoError(t, waitDumpDone(closed, 0))
			require.ErrorIs(t, waitDumpDone(make(chan struct{}), -time.Second), errDumpWaitTimeout)
			require.ErrorIs(t, waitDumpDone(nil, time.Minute), errDumpDoneMissing)

			rs := time.Now()
			require.NoError(t, waitDumpReady(make(chan struct{}), fixtureWaitCeiling, func() bool { return time.Since(rs) >= 6*time.Second }))
			polls := 0
			require.ErrorIs(t, waitDumpReady(make(chan struct{}), fixtureWaitCeiling, func() bool { polls++; return false }), errDumpWaitTimeout)
			require.Greater(t, polls, 1)
			d3 := make(chan struct{})
			go func() { time.Sleep(2 * time.Second); close(d3) }()
			require.ErrorIs(t, waitDumpReady(d3, fixtureWaitCeiling, func() bool { return false }), errDumpFinishedBeforeReady)
			for _, poll := range []bool{false, true} {
				d4, first := make(chan struct{}), true
				require.ErrorIs(t, waitDumpReady(d4, fixtureWaitCeiling, func() bool {
					if poll && first {
						first = false
						return false
					}
					close(d4)
					return true
				}), errDumpFinishedBeforeReady)
			}
			require.ErrorIs(t, waitDumpReady(make(chan struct{}), 0, func() bool { return false }), errDumpWaitTimeout)
			require.NoError(t, waitDumpReady(make(chan struct{}), 0, func() bool { return true }))
			require.ErrorIs(t, waitDumpReady(nil, fixtureWaitCeiling, func() bool { return true }), errDumpDoneMissing)
			require.ErrorIs(t, waitDumpReady(closed, fixtureWaitCeiling, func() bool { return true }), errDumpFinishedBeforeReady)
		})
	})
	t.Run("harness shutdown joins and diagnostics bounded", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h, _ := newTestHandler(t)
			cl := make(chan struct{})
			h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(&atomicCloser{fn: func() { close(cl) }})
			td := h.rt.TrackServerTask()
			canceled, rel, exited, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(rel) })
			t.Cleanup(unblock)
			go func() { defer td(); defer close(exited); <-h.rt.ServerCtx().Done(); close(canceled); <-rel }()
			go func() { shutdownTestHandler(h); close(stopped) }()
			synctest.Wait()
			<-canceled
			select {
			case <-stopped:
				t.Fatal("returned early")
			case <-cl:
				t.Fatal("closed early")
			default:
			}
			unblock()
			synctest.Wait()
			<-exited
			<-stopped
			<-cl
			shutdownTestHandler(h)
		})
		for _, mode := range []string{"handler", "hub", "http1", "http2"} {
			t.Run("early/"+mode, func(t *testing.T) {
				var h *dumpHandler
				path := filepath.Join(t.TempDir(), "dump.db")
				t.Run("child", func(t *testing.T) {
					if mode == "handler" {
						h, _ = newTestHandler(t)
					} else {
						h, _, _ = newTestHandlerWithHub(t)
					}
					cfg := h.rt.Deps().CoreDeps.GetConfig().Clone()
					cfg.Metadata.R18DevDump.Path = path
					h.rt.SetConfig(cfg)
					started := make(chan struct{})
					h.broadcastProgressFn = func(ph string, _, _ int64, _ string) {
						if ph == "importing" {
							close(started)
							<-h.rt.ServerCtx().Done()
						}
					}
					pl := buildUploadBody(t, []byte("synthetic invalid upload"), "synthetic.db")
					var status int
					switch mode {
					case "http1":
						status, _, _ = newUploadSrv(t, h, false).doUpload(t, pl)
					case "http2":
						status, _, _ = newUploadSrv(t, h, true).doUpload(t, pl)
					default:
						status = stageRequest(t, h, pl).Code
					}
					require.Equal(t, 202, status)
					<-started
				})
				require.ErrorIs(t, h.rt.ServerCtx().Err(), context.Canceled)
				require.NoFileExists(t, path)
				assertNoUploadStages(t, path)
			})
		}
		h, _ := newTestHandler(t)
		h.running, h.done, h.lastError, h.lastErrorKind = true, make(chan struct{}), "secret payload", kindImport
		d := dumpTimeoutDiagnostics(h)
		require.Contains(t, d, "running=true done_present=true done_closed=false")
		require.NotContains(t, d, h.lastError)
		h.mu.Lock()
		require.Contains(t, dumpTimeoutDiagnostics(h), "mutex held")
		h.mu.Unlock()
		close(h.done)
		h.rt.Shutdown()
		require.Contains(t, dumpTimeoutDiagnostics(h), "done_closed=true")
	})
}

func assertCasingInstalled(t *testing.T, h *dumpHandler, path string) {
	t.Helper()
	awaitFixtureDone(t, h)
	lastErr, kind, _ := handlerState(h)
	assert.True(t, lastErr == "" && kind == "")
	store, err := r18devdump.Open(path)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	cid, err := store.LookupByDVDID(context.Background(), "BBSPGS-01")
	require.NoError(t, err)
	assert.Equal(t, "1223bbspgS01_m", cid)
	for _, q := range []string{"1223bbspgS01_m", "1223bbspgs01_m"} {
		dvd, err := store.LookupByContentID(context.Background(), q)
		require.NoError(t, err)
		assert.Equal(t, "BBSPGS-01", dvd)
	}
}

func serviceVariantAPIDump() string {
	var b strings.Builder
	b.WriteString("COPY public.derived_video (content_id, dvd_id, service_code, title_en) FROM stdin;\n")
	for i := 1; i <= 33; i++ {
		fmt.Fprintf(&b, "118ipx%05d\tIPX-%03d\tdigital\tDigital %d\n", i, i, i)
	}
	for i := 1; i <= 7; i++ {
		fmt.Fprintf(&b, "118ipx%05d\tRENTAL-%03d\trental\tRental %d\n", i, i, i)
	}
	b.WriteString("\\.\n")
	return b.String()
}

func TestDumpCasingAndServiceVariants(t *testing.T) {
	t.Run("casing download and uploads", func(t *testing.T) {
		data := gzipped(casingDump)
		srv := newGzipDumpServer(t, casingDump, "/r18dotdev_dump_2026-10-20.sql.gz")
		h, p := newTestHandler(t)
		h.httpClient, h.reloadFn = srv.Client(), func(*config.Config, bool) error { return nil }
		setLatestURL(t, srv.URL+"/r18dotdev_dump_2026-10-20.sql.gz")
		require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
		assertCasingInstalled(t, h, p)
		for _, sidecar := range []bool{false, true} {
			hu, pu, us := newUploadHandler(t)
			body, fn := data, "r18dotdev_dump_2026-10-20.sql.gz"
			if sidecar {
				src := filepath.Join(t.TempDir(), "src.db")
				_, err := r18devdump.Import(context.Background(), strings.NewReader(casingDump), src, r18devdump.ImportOptions{SourceURL: "https://example.invalid/s.sql.gz"})
				require.NoError(t, err)
				body, err = os.ReadFile(src)
				require.NoError(t, err)
				fn = "copied.db"
			}
			code, _, _ := us.doUpload(t, buildUploadBody(t, body, fn))
			require.Equal(t, 202, code)
			assertCasingInstalled(t, hu, pu)
		}
	})
	t.Run("download preserves service variants", func(t *testing.T) {
		h, path, _ := newUploadHandler(t)
		t.Cleanup(h.rt.Shutdown)
		const dp = "/dumps/r18dotdev_dump_2026-10-20.sql.gz"
		srv := newGzipDumpServer(t, serviceVariantAPIDump(), dp)
		h.httpClient = srv.Client()
		setLatestURL(t, srv.URL+"/latest")
		var done atomic.Int32
		h.broadcastProgressFn = func(ph string, _, _ int64, _ string) {
			if ph == "done" {
				done.Add(1)
			}
		}
		require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
		awaitFixtureDone(t, h)
		s := readDumpStatus(t, h)
		require.True(t, s.Present)
		assert.EqualValues(t, 40, s.RowCount)
		assert.Equal(t, srv.URL+dp, s.SourceURL)
		assert.Equal(t, "2026-10-20", s.SourceDate)
		assert.EqualValues(t, 1, done.Load())
		store, err := r18devdump.Open(path)
		require.NoError(t, err)
		defer func() { _ = store.Close() }()
		for i := 1; i <= 7; i++ {
			cid := fmt.Sprintf("118ipx%05d", i)
			_, err := store.LookupByContentID(context.Background(), cid)
			assert.ErrorIs(t, err, models.ErrDumpMiss)
			for _, id := range []string{cid, fmt.Sprintf("IPX-%03d", i), fmt.Sprintf("RENTAL-%03d", i)} {
				_, err := store.MatchByDisplayID(context.Background(), id)
				assert.ErrorIs(t, err, models.ErrDumpMiss)
				_, err = store.LookupMovie(context.Background(), id)
				assert.ErrorIs(t, err, models.ErrDumpMiss)
			}
			_, err = store.LookupByDVDID(context.Background(), fmt.Sprintf("IPX-%03d", i))
			assert.ErrorIs(t, err, models.ErrDumpMiss)
		}
		dvd, err := store.LookupByContentID(context.Background(), "118ipx00033")
		require.NoError(t, err)
		assert.Equal(t, "IPX-033", dvd)
	})
}

func TestUploadCoreAndValidationFlows(t *testing.T) {
	t.Run("h2 happy path", func(t *testing.T) {
		h, p, _ := newTestHandlerWithHub(t)
		h.reloadFn = func(*config.Config, bool) error { return nil }
		code, body, _ := newUploadSrv(t, h, true).doUpload(t, buildUploadBody(t, gzipped(oneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
		require.Equal(t, 202, code, body)
		awaitFixtureDone(t, h)
		le, k, _ := handlerState(h)
		assert.True(t, le == "" && k == "")
		st, err := r18devdump.Open(p)
		require.NoError(t, err)
		defer func() { _ = st.Close() }()
		_, err = st.Stats(context.Background())
		require.NoError(t, err)
	})
	t.Run("envelope failures", func(t *testing.T) {
		mk := func(fn func(*multipart.Writer)) uploadReq {
			var buf bytes.Buffer
			mw := multipart.NewWriter(&buf)
			fn(mw)
			_ = mw.Close()
			return uploadReq{body: buf.Bytes(), contentType: mw.FormDataContentType(), contentLength: int64(buf.Len())}
		}
		for _, tc := range []struct {
			name string
			req  func() uploadReq
		}{
			{"no file", func() uploadReq { return mk(func(mw *multipart.Writer) { _ = mw.WriteField("other", "x") }) }},
			{"two files", func() uploadReq {
				return mk(func(mw *multipart.Writer) {
					for _, n := range []string{"a.gz", "b.gz"} {
						pw, _ := mw.CreateFormFile("file", n)
						_, _ = pw.Write([]byte("data"))
					}
				})
			}},
			{"empty file", func() uploadReq {
				return mk(func(mw *multipart.Writer) { pw, _ := mw.CreateFormFile("file", "e.gz"); _, _ = pw.Write(nil) })
			}},
			{"wrong field", func() uploadReq {
				return mk(func(mw *multipart.Writer) {
					pw, _ := mw.CreateFormFile("notfile", "d.gz")
					_, _ = pw.Write([]byte("data"))
				})
			}},
			{"bad boundary", func() uploadReq {
				r := mk(func(mw *multipart.Writer) {
					pw, _ := mw.CreateFormFile("file", "x.gz")
					_, _ = pw.Write([]byte("data"))
				})
				r.contentType = strings.Replace(r.contentType, "boundary=", "boundary=broken-", 1)
				return r
			}},
			{"no filename", func() uploadReq {
				return mk(func(mw *multipart.Writer) {
					hdr := textproto.MIMEHeader{}
					hdr.Set("Content-Disposition", `form-data; name="file"`)
					hdr.Set("Content-Type", "application/octet-stream")
					pw, _ := mw.CreatePart(hdr)
					_, _ = pw.Write([]byte("data"))
				})
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, p, srv := newUploadHandler(t)
				seedStatusError(h, "import")
				code, _, _ := srv.doUpload(t, tc.req())
				assert.Equal(t, 400, code)
				le, k, run := handlerState(h)
				assert.True(t, le == "previous failure" && k == "import" && !run)
				assert.NoFileExists(t, p+".upload")
			})
		}
	})
	t.Run("chunked overflow and missing parent dir", func(t *testing.T) {
		h, _, srv := newUploadHandler(t)
		h.uploadMaxBytes = 100
		req := buildUploadBody(t, bytes.Repeat([]byte("x"), 5000), "big.gz")
		req.contentLength = -1
		code, _, _ := srv.doUpload(t, req)
		assert.Equal(t, 413, code)
		_, _, run := handlerState(h)
		assert.False(t, run)

		h2, _, _ := newTestHandlerWithHub(t)
		h2.reloadFn = func(*config.Config, bool) error { return nil }
		nested := filepath.Join(t.TempDir(), "data", "r18dev", "r18dev_dump.db")
		cfg := &config.Config{}
		cfg.Metadata.R18DevDump.Path, cfg.Metadata.R18DevDump.Enabled = nested, true
		h2.rt.SetConfig(cfg)
		code, body, _ := newUploadSrv(t, h2, false).doUpload(t, buildUploadBody(t, gzipped(oneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
		require.Equal(t, 202, code, body)
		awaitFixtureDone(t, h2)
		assert.FileExists(t, nested)
	})
	t.Run("payload validation matrix", func(t *testing.T) {
		gz := gzipped(oneRowDump)
		for _, tc := range []struct {
			name, fn, wantKind, wantSub, wantURL, wantDate string
			data                                           func(*testing.T) []byte
		}{
			{"invalid sidecar", "dump.db", "validation", "", "", "", func(t *testing.T) []byte {
				b := validSidecarFixture(t, "https://example/x.sql.gz")
				return b[:len(b)/2]
			}},
			{"url filename", "https://x/dumps/r18dotdev_dump_2026-09-20.sql.gz", "validation", "URL", "", "", func(*testing.T) []byte { return gz }},
			{"traversal basename", `..\evil_r18dotdev_dump_2026-09-20.sql.gz`, "", "", "evil_r18dotdev_dump_2026-09-20.sql.gz", "2026-09-20", func(*testing.T) []byte { return gz }},
			{"malformed date", "r18dotdev_dump_2026-13-99.sql.gz", "", "", "r18dotdev_dump_2026-13-99.sql.gz", "", func(*testing.T) []byte { return gz }},
			{"broken gzip", "broken.sql.gz", "validation", "gzip", "", "", func(*testing.T) []byte { return []byte{0x1f, 0x8b, 0x00, 0x01, 0x02} }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, p, srv := newUploadHandler(t)
				if tc.name == "invalid sidecar" {
					buildTestDump(t, p, "118ipx00535", "IPX-535")
				}
				code, _, _ := srv.doUpload(t, buildUploadBody(t, tc.data(t), tc.fn))
				require.Equal(t, 202, code)
				awaitFixtureDone(t, h)
				le, k, _ := handlerState(h)
				assert.Equal(t, tc.wantKind, k)
				if tc.wantSub != "" {
					assert.Contains(t, le, tc.wantSub)
				}
				if tc.wantKind == "" {
					st, err := r18devdump.Open(p)
					require.NoError(t, err)
					defer func() { _ = st.Close() }()
					stats, err := st.Stats(context.Background())
					require.NoError(t, err)
					assert.Equal(t, tc.wantURL, stats.SourceURL)
					assert.Equal(t, tc.wantDate, stats.SourceDate)
				} else if tc.name == "invalid sidecar" {
					assert.FileExists(t, p)
				}
			})
		}
		h, p, srv := newUploadHandler(t)
		h.reloadFn = func(*config.Config, bool) error { return errors.New("reload fail") }
		code, _, _ := srv.doUpload(t, buildUploadBody(t, validSidecarFixture(t, "https://example/new.sql.gz"), "new.db"))
		require.Equal(t, 202, code)
		awaitFixtureDone(t, h)
		le, k, _ := handlerState(h)
		assert.Equal(t, "reload", k)
		assert.Contains(t, le, "reload")
		assert.FileExists(t, p)
	})
	t.Run("duplicate service tuple preserves working dump", func(t *testing.T) {
		for _, tc := range []struct{ name, block string }{
			{"digital", "COPY public.derived_video (content_id, dvd_id, service_code) FROM stdin;\n118ipx00001\tOTHER-001\tdigital\n\\.\n"},
			{"null legacy", "COPY public.derived_video (content_id, dvd_id, service_code) FROM stdin;\nlegacy00001\tLEGACY-001\t\\N\nlegacy00001\tOTHER-001\t\\N\n\\.\n"},
			{"omitted legacy", "COPY public.derived_video (content_id, dvd_id) FROM stdin;\nlegacy00001\tLEGACY-001\nlegacy00001\tOTHER-001\n\\.\n"},
			{"empty service", "COPY public.derived_video (content_id, dvd_id, service_code) FROM stdin;\nlegacy00001\tLEGACY-001\t\nlegacy00001\tOTHER-001\t\n\\.\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, p, srv := newUploadHandler(t)
				buildTestDump(t, p, "old00001", "OLD-001")
				before, err := os.ReadFile(p)
				require.NoError(t, err)
				old, err := r18devdump.Open(p)
				require.NoError(t, err)
				t.Cleanup(func() { _ = old.Close() })
				h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(old)
				var completed atomic.Int32
				h.broadcastProgressFn = func(ph string, _, _ int64, _ string) {
					if ph == "done" {
						completed.Add(1)
					}
				}
				code, body, _ := srv.doUpload(t, buildUploadBody(t, gzipped(serviceVariantAPIDump()+tc.block), "invalid.sql.gz"))
				require.Equal(t, 202, code, body)
				awaitFixtureDone(t, h)
				s := readDumpStatus(t, h)
				assert.Equal(t, kindValidation, s.LastErrorKind)
				assert.Contains(t, s.LastError, r18devdump.ErrDumpInvalid.Error())
				assert.Zero(t, completed.Load())
				after, err := os.ReadFile(p)
				require.NoError(t, err)
				assert.Equal(t, before, after)
				assert.Same(t, old, h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(old))
				assertNoUploadStages(t, p)
			})
		}
	})
}

func TestUploadDeadlinesStallsAndGuards(t *testing.T) {
	t.Run("inbound stall h1 and h2", func(t *testing.T) {
		for _, h2 := range []bool{false, true} {
			t.Run(fmt.Sprint("h2=", h2), func(t *testing.T) {
				h, _, _ := newTestHandlerWithHub(t)
				h.reloadFn, h.stallTimeout = func(*config.Config, bool) error { return nil }, 100*time.Millisecond
				seedStatusError(h, "import")
				srv := newUploadSrv(t, h, h2)
				var buf bytes.Buffer
				mw := multipart.NewWriter(&buf)
				hdr := textproto.MIMEHeader{}
				hdr.Set("Content-Disposition", `form-data; name="file"; filename="slow.gz"`)
				hdr.Set("Content-Type", "application/octet-stream")
				pw, err := mw.CreatePart(hdr)
				require.NoError(t, err)
				_, _ = pw.Write([]byte("partial"))
				pr, pipeW := io.Pipe()
				req, err := http.NewRequest(http.MethodPost, srv.srv.URL+"/api/v1/r18dev/dump/upload", pr)
				require.NoError(t, err)
				req.Header.Set("Content-Type", mw.FormDataContentType())
				req.ContentLength = -1
				if !h2 {
					req.TransferEncoding = []string{"chunked"}
				}
				go func() {
					_, _ = pipeW.Write(buf.Bytes())
					time.Sleep(400 * time.Millisecond)
					_, _ = pipeW.Write([]byte("more"))
					_ = pipeW.Close()
				}()
				resp, err := srv.client.Do(req)
				require.NoError(t, err)
				b, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				assert.Equal(t, 408, resp.StatusCode)
				assert.Contains(t, string(b), ErrReceiveStalled.Error())
				if !h2 {
					assert.True(t, resp.Close)
					le, k, run := handlerState(h)
					assert.True(t, le == "previous failure" && k == "import" && !run)
					code, _, _ := srv.doUpload(t, buildUploadBody(t, gzipped(oneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
					require.Equal(t, 202, code)
					awaitFixtureDone(t, h)
					le, k, _ = handlerState(h)
					assert.True(t, le == "" && k == "")
				}
			})
		}
	})
	t.Run("desktop deadline lift and mutual exclusion", func(t *testing.T) {
		h, p, _ := newTestHandlerWithHub(t)
		h.reloadFn = func(*config.Config, bool) error { return nil }
		r := gin.New()
		r.POST("/api/v1/r18dev/dump/upload", h.startUpload)
		srv := &http.Server{Handler: r, ReadTimeout: 300 * time.Millisecond, WriteTimeout: 300 * time.Millisecond}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		go func() { _ = srv.Serve(ln) }()
		t.Cleanup(func() { _ = srv.Close() })
		data := buildUploadBody(t, gzipped(oneRowDump), "r18dotdev_dump_2026-09-20.sql.gz")
		pr, pw := io.Pipe()
		req, err := http.NewRequest("POST", "http://"+ln.Addr().String()+"/api/v1/r18dev/dump/upload", pr)
		require.NoError(t, err)
		req.Header.Set("Content-Type", data.contentType)
		req.ContentLength = -1
		req.TransferEncoding = []string{"chunked"}
		go func() {
			chunk := len(data.body) / 10
			for i := 0; i < len(data.body); i += chunk {
				if _, err := pw.Write(data.body[i:min(i+chunk, len(data.body))]); err != nil {
					return
				}
				time.Sleep(80 * time.Millisecond)
			}
			_ = pw.Close()
		}()
		resp, err := (&http.Client{}).Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		assert.Equal(t, 202, resp.StatusCode)
		awaitFixtureDone(t, h)
		assert.FileExists(t, p)

		hm, pm, sm := newUploadHandler(t)
		buildTestDump(t, pm, "118ipx00535", "IPX-535")
		rel, ent := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(rel) })
		defer unblock()
		var once sync.Once
		hm.reloadFn = func(*config.Config, bool) error { once.Do(func() { close(ent) }); <-rel; return nil }
		done := make(chan *http.Response, 1)
		go func() { done <- sm.doClear(t) }()
		<-ent
		code, _, _ := sm.doUpload(t, buildUploadBody(t, gzipped(oneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
		assert.Equal(t, 409, code)
		unblock()
		cr := <-done
		_ = cr.Body.Close()
		assert.Equal(t, 200, cr.StatusCode)

		rel2 := make(chan struct{})
		unblock2 := sync.OnceFunc(func() { close(rel2) })
		defer unblock2()
		hm.reloadFn = func(*config.Config, bool) error { <-rel2; return nil }
		code, _, _ = sm.doUpload(t, buildUploadBody(t, validSidecarFixture(t, "https://example/x.sql.gz"), "new.db"))
		require.Equal(t, 202, code)
		require.Eventually(t, func() bool { _, _, run := handlerState(hm); return run }, 2*time.Second, 10*time.Millisecond)
		cr2 := sm.doClear(t)
		_ = cr2.Body.Close()
		assert.Equal(t, 409, cr2.StatusCode)
		unblock2()
		awaitFixtureDone(t, hm)
	})
	t.Run("deadline writers timeout 408 and openPart errors", func(t *testing.T) {
		h, _, _ := newTestHandlerWithHub(t)
		h.reloadFn = func(*config.Config, bool) error { return nil }
		seedStatusError(h, "import")
		req := buildUploadBody(t, gzipped(oneRowDump), "r18dotdev_dump_2026-09-20.sql.gz")
		for _, rw := range []func(*httptest.ResponseRecorder) http.ResponseWriter{
			func(w *httptest.ResponseRecorder) http.ResponseWriter { return w },
			func(w *httptest.ResponseRecorder) http.ResponseWriter {
				return &deadlineRec{ResponseRecorder: w, writeErr: errors.New("unsupported")}
			},
		} {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rw(w))
			c.Request = httptest.NewRequest("POST", "/api/v1/r18dev/dump/upload", bytes.NewReader(req.body))
			c.Request.Header.Set("Content-Type", req.contentType)
			c.Request.ContentLength = req.contentLength
			h.startUpload(c)
			assert.Equal(t, 500, w.Code)
			_, _, run := handlerState(h)
			assert.False(t, run)
		}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(&deadlineRec{ResponseRecorder: w})
		c.Request = httptest.NewRequest("POST", "/api/v1/r18dev/dump/upload", &deadlineErrReader{n: 1})
		c.Request.Header.Set("Content-Type", "multipart/form-data; boundary=zzz")
		c.Request.ContentLength = -1
		h.startUpload(c)
		assert.True(t, w.Code == 408 && w.Header().Get("Connection") == "close")
		assert.Contains(t, w.Body.String(), ErrReceiveTimeout.Error())

		ho, _, so := newUploadHandler(t)
		seedStatusError(ho, "import")
		for _, tc := range []struct {
			fn   func(*multipart.FileHeader) (multipart.File, error)
			want string
		}{
			{func(*multipart.FileHeader) (multipart.File, error) { return nil, errors.New("spool vanished") }, "stage upload"},
			{func(*multipart.FileHeader) (multipart.File, error) { panic("boom") }, "internal error during receive"},
		} {
			ho.openPartFn = tc.fn
			code, body, _ := so.doUpload(t, req)
			assert.Equal(t, 500, code)
			assert.Contains(t, body, tc.want)
		}
		le, k, run := handlerState(ho)
		assert.True(t, le == "previous failure" && k == "import" && !run)
		ho.openPartFn = nil
		code, _, _ := so.doUpload(t, req)
		assert.Equal(t, 202, code)
		awaitFixtureDone(t, ho)

		h2, p2, _ := newTestHandlerWithHub(t)
		h2.reloadFn = func(*config.Config, bool) error { return nil }
		h2.mu.Lock()
		h2.running, h2.done = true, make(chan struct{})
		done := h2.done
		h2.mu.Unlock()
		h2.runUploadJob(context.Background(), p2, p2+".upload", provenanceCapture{}, done)
		le, k, run = handlerState(h2)
		assert.True(t, k == "staging" && !run)
		assert.Contains(t, le, "staged")
	})
}

func TestProvenanceTokenAndDateAwareUpdate(t *testing.T) {
	for _, tc := range []struct {
		raw, want string
		err       bool
	}{
		{"r18dotdev_dump_2026-09-20.sql.gz", "r18dotdev_dump_2026-09-20.sql.gz", false},
		{`..\evil.sql.gz`, "evil.sql.gz", false}, {"/abs/path.sql.gz", "path.sql.gz", false},
		{"https://x/dumps/y.sql.gz", "", true}, {`\\`, "", true}, {"..", "", true}, {"/", "", true}, {"", "", true},
		{"データ.sql.gz", "データ.sql.gz", false}, {strings.Repeat("a", 300), "", true}, {"ok\x00name.sql.gz", "ok.name.sql.gz", false},
	} {
		got, err := captureProvenance(tc.raw).token()
		if tc.err {
			assert.Error(t, err)
		} else {
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		}
	}
	gz := gzipped(oneRowDump)
	for _, targetDate := range []string{"2026-09-20", "2026-09-21"} {
		t.Run("update/"+targetDate, func(t *testing.T) {
			h, p, srv := newUploadHandler(t)
			ds := newGzipDumpServer(t, oneRowDump, "/dumps/r18dotdev_dump_"+targetDate+".sql.gz")
			setLatestURL(t, ds.URL+"/latest")
			code, _, _ := srv.doUpload(t, buildUploadBody(t, gz, "r18dotdev_dump_2026-09-20.sql.gz"))
			require.Equal(t, 202, code)
			awaitFixtureDone(t, h)
			s1, err := r18devdump.Open(p)
			require.NoError(t, err)
			st1, err := s1.Stats(context.Background())
			require.NoError(t, err)
			require.NoError(t, s1.Close())
			resp, err := srv.client.Post(srv.srv.URL+"/api/v1/r18dev/dump/update", "application/json", nil)
			require.NoError(t, err)
			_ = resp.Body.Close()
			awaitFixtureDone(t, h)
			s2, err := r18devdump.Open(p)
			require.NoError(t, err)
			defer func() { _ = s2.Close() }()
			st2, err := s2.Stats(context.Background())
			require.NoError(t, err)
			if targetDate == "2026-09-20" {
				assert.Equal(t, st1.ImportedAt, st2.ImportedAt)
				assert.Equal(t, "r18dotdev_dump_2026-09-20.sql.gz", st2.SourceURL)
			} else {
				assert.Contains(t, st2.SourceURL, "r18dotdev_dump_2026-09-21.sql.gz")
				assert.Equal(t, "2026-09-21", st2.SourceDate)
			}
		})
	}
}

func TestUploadStageReceiveHelpersAndFsFault(t *testing.T) {
	t.Run("multipart spool create failure and mkdir blocked", func(t *testing.T) {
		h, p := newTestHandler(t)
		t.Cleanup(h.rt.Shutdown)
		buildTestDump(t, p, "118ipx00535", "IPX-535")
		orig, err := os.ReadFile(p)
		require.NoError(t, err)
		seedStatusError(h, kindImport)
		h.uploadMaxMemory = 1
		srv := newUploadSrv(t, h, false)
		blocked := filepath.Join(t.TempDir(), "not-a-directory")
		require.NoError(t, os.WriteFile(blocked, []byte("keep"), 0o600))
		for _, k := range []string{"TMPDIR", "TMP", "TEMP"} {
			t.Setenv(k, blocked)
		}
		code, body, _ := srv.doUpload(t, buildUploadBody(t, bytes.Repeat([]byte("x"), 4096), "synthetic.db"))
		require.Equal(t, 500, code)
		require.Contains(t, body, "stage upload")
		after, err := os.ReadFile(p)
		require.NoError(t, err)
		assert.Equal(t, orig, after)
		assertNoUploadStages(t, p)

		h2, _, _ := newTestHandlerWithHub(t)
		h2.reloadFn = func(*config.Config, bool) error { return nil }
		bp := filepath.Join(t.TempDir(), "blocker")
		require.NoError(t, os.WriteFile(bp, []byte("file"), 0o600))
		cfg := &config.Config{}
		cfg.Metadata.R18DevDump.Path, cfg.Metadata.R18DevDump.Enabled = filepath.Join(bp, "sub", "r18dev_dump.db"), true
		h2.rt.SetConfig(cfg)
		code, body, _ = newUploadSrv(t, h2, false).doUpload(t, buildUploadBody(t, gzipped(oneRowDump), "r18dotdev_dump_2026-09-20.sql.gz"))
		assert.Equal(t, 500, code)
		assert.Contains(t, body, "stage upload")
	})
	t.Run("copyUploadStage cooperative cancellation", func(t *testing.T) {
		var dst bytes.Buffer
		n, err := copyUploadStage(context.Background(), stageFastWriter{&dst}, stageFastReader{bytes.NewBufferString("tiny")})
		require.NoError(t, err)
		require.EqualValues(t, 4, n)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = copyUploadStage(ctx, io.Discard, readFn(func([]byte) (int, error) { t.Fatal("read after cancel"); return 0, nil }))
		require.ErrorIs(t, err, context.Canceled)
		c1, cancel1 := context.WithCancel(context.Background())
		defer cancel1()
		_, err = copyUploadStage(c1, writeFn(func([]byte) (int, error) { t.Fatal("write after cancel"); return 0, nil }), readFn(func(p []byte) (int, error) { cancel1(); return copy(p, "tiny"), io.EOF }))
		require.ErrorIs(t, err, context.Canceled)
		c2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		reads := 0
		n, err = copyUploadStage(c2, writeFn(func(p []byte) (int, error) { cancel2(); return len(p), nil }), readFn(func(p []byte) (int, error) { reads++; return copy(p, "tiny"), nil }))
		require.ErrorIs(t, err, context.Canceled)
		require.True(t, reads == 1 && n == 4)
		c3, cancel3 := context.WithCancel(context.Background())
		defer cancel3()
		_, err = copyUploadStage(c3, writeFn(func(p []byte) (int, error) { cancel3(); return len(p), nil }), readFn(func(p []byte) (int, error) { return copy(p, "tiny"), io.EOF }))
		require.ErrorIs(t, err, context.Canceled)
		fault := errors.New("write fail")
		_, err = copyUploadStage(context.Background(), writeFn(func([]byte) (int, error) { return 0, fault }), bytes.NewBufferString("tiny"))
		require.ErrorIs(t, err, fault)
	})
	t.Run("fs fault mid import and receiveWrapper helpers", func(t *testing.T) {
		h, p, _ := newTestHandlerWithHub(t)
		h.reloadFn = func(*config.Config, bool) error { return nil }
		full := gzipped(oneRowDump)
		fsFault := &atomic.Bool{}
		br := bufio.NewReader(&fsTagReader{inner: &gzipThenFsFail{chunks: [][]byte{full[:len(full)/2]}, err: errors.New("disk read")}, failed: fsFault})
		var kind string
		var failErr error
		ok := false
		h.runRawDumpJob(context.Background(), br, p, provenanceCapture{raw: "r18dotdev_dump_2026-09-20.sql.gz"}, fsFault, &kind, &failErr, &ok)
		assert.True(t, !ok && kind == "staging" && fsFault.Load())
		assert.ErrorContains(t, failErr, "staged file read failed")

		buf := make([]byte, 4)
		lw := newReceiveWrapper(&deadlineErrReader{n: 1, msg: "late"}, nil, nil)
		_, err := lw.Read(buf)
		require.NoError(t, err)
		require.Equal(t, dispStaging, lw.classify(nil))
		_, err = lw.Read(buf)
		assert.NotErrorIs(t, err, ErrReceiveTimeout)
		assert.NotErrorIs(t, err, ErrReceiveStalled)
		assert.ErrorContains(t, err, "late")

		w1 := newReceiveWrapper(&deadlineErrReader{n: 1}, nil, nil)
		_, err = w1.Read(buf)
		assert.NoError(t, err)
		_, err = w1.Read(buf)
		assert.ErrorIs(t, err, ErrReceiveTimeout)
		assert.Equal(t, dispServerTimeout, w1.classify(fmt.Errorf("parse: %w", err)))

		w2 := newReceiveWrapper(&deadlineErrReader{n: 0}, nil, nil)
		w2.onStall(func() {})
		_, err = w2.Read(buf)
		assert.ErrorIs(t, err, ErrReceiveStalled)
		assert.Equal(t, dispStalled, w2.classify(fmt.Errorf("parse: %w", err)))
		assert.NoError(t, w2.Close())
		w3 := newReceiveWrapper(io.NopCloser(strings.NewReader("x")), nil, nil)
		w3.state.Store(99)
		assert.Equal(t, dispServerTimeout, w3.classify(errors.New("x")))

		for _, tc := range []struct{ val, want string }{
			{"\x80\x81garbage", ""}, {`form-data; name="file"`, ""}, {`form-data; name="file"; filename="ok.sql.gz"`, "ok.sql.gz"},
		} {
			hdr := textproto.MIMEHeader{}
			hdr.Set("Content-Disposition", tc.val)
			assert.Equal(t, tc.want, rawFilenameParam(&multipart.FileHeader{Header: hdr}))
		}
		assert.Equal(t, dumpStallTimeout, (&dumpHandler{}).receiveStallTimeout())
		assert.Equal(t, time.Second, (&dumpHandler{stallTimeout: time.Second}).receiveStallTimeout())
	})
}

func TestUploadShutdownStageAndInstallLifecycle(t *testing.T) {
	t.Run("shutdown rejects interrupts receive and joins job", func(t *testing.T) {
		h, p, srv := newUploadHandler(t)
		h.rt.Shutdown()
		code, body, _ := srv.doUpload(t, buildUploadBody(t, []byte("x"), "dump.db"))
		require.Equal(t, 503, code)
		require.Contains(t, body, "server is shutting down")
		require.NoFileExists(t, p+".upload")

		hr, pr, sr := newUploadHandler(t)
		hr.stallTimeout = time.Hour
		reading := make(chan struct{})
		var rOnce sync.Once
		hr.broadcastProgressFn = func(ph string, _, _ int64, _ string) {
			if ph == "downloading" {
				rOnce.Do(func() { close(reading) })
			}
		}
		conn, err := net.Dial("tcp", sr.srv.Listener.Addr().String())
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		_, err = fmt.Fprintf(conn, "POST /api/v1/r18dev/dump/upload HTTP/1.1\r\nHost: localhost\r\nContent-Type: multipart/form-data; boundary=s\r\nContent-Length: 10000\r\n\r\n--s\r\n")
		require.NoError(t, err)
		<-reading
		stopped := make(chan struct{})
		go func() { hr.rt.Shutdown(); close(stopped) }()
		mustSignal(t, stopped, 5*time.Second, "shutdown did not join receive")
		assertNoUploadStages(t, pr)

		for _, sd := range []bool{false, true} {
			hj, pj, sj := newUploadHandler(t)
			started, rel := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(rel) })
			defer func() { unblock(); hj.rt.Shutdown() }()
			hj.broadcastProgressFn = func(ph string, _, _ int64, _ string) {
				if ph == "importing" {
					close(started)
					<-rel
				}
			}
			pl := buildUploadBody(t, gzipped(oneRowDump), "synthetic.sql.gz")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, "POST", sj.srv.URL+"/api/v1/r18dev/dump/upload", bytes.NewReader(pl.body))
			require.NoError(t, err)
			req.Header.Set("Content-Type", pl.contentType)
			resp, err := sj.client.Do(req)
			require.NoError(t, err)
			require.Equal(t, 202, resp.StatusCode)
			_ = resp.Body.Close()
			<-started
			cancel()
			st := make(chan struct{})
			if sd {
				go func() { hj.rt.Shutdown(); close(st) }()
				require.Eventually(t, func() bool { return hj.rt.ServerCtx().Err() != nil }, time.Second, time.Millisecond)
			}
			unblock()
			if sd {
				awaitDoneWith(t, hj, 5*time.Second)
				<-st
				require.Contains(t, hj.lastError, "context canceled")
				require.NoFileExists(t, pj)
			} else {
				awaitFixtureDone(t, hj)
				require.Empty(t, hj.lastError)
				require.FileExists(t, pj)
			}
			assertNoUploadStages(t, pj)
		}
	})
	t.Run("shutdown during stage cleans and joins", func(t *testing.T) {
		h, p := newTestHandler(t)
		src := &stageShutdownFile{Reader: bytes.NewReader([]byte("synthetic")), entered: make(chan struct{}), release: make(chan struct{})}
		unblock := sync.OnceFunc(func() { close(src.release) })
		t.Cleanup(func() { unblock(); h.rt.Shutdown() })
		h.openPartFn = func(*multipart.FileHeader) (multipart.File, error) { return src, nil }
		respCh := make(chan *httptest.ResponseRecorder, 1)
		pl := buildUploadBody(t, []byte("synthetic"), "synthetic.db")
		go func() { respCh <- stageRequest(t, h, pl) }()
		<-src.entered
		stages, err := filepath.Glob(filepath.Join(filepath.Dir(p), ".r18dev-dump-upload-*"))
		require.NoError(t, err)
		require.Len(t, stages, 1)
		if runtime.GOOS != "windows" {
			info, err := os.Stat(stages[0])
			require.NoError(t, err)
			require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		}
		stopped := make(chan struct{})
		go func() { h.rt.Shutdown(); close(stopped) }()
		require.Eventually(t, func() bool { return h.rt.ServerCtx().Err() != nil }, time.Second, time.Millisecond)
		unblock()
		<-stopped
		rec := <-respCh
		require.Equal(t, 500, rec.Code)
		require.Contains(t, rec.Body.String(), "stage upload: context canceled")
		require.True(t, src.closed && h.done == nil)
		assertNoUploadStages(t, p)
	})
	t.Run("install lock wait server lifecycle", func(t *testing.T) {
		for _, format := range []string{"sidecar", "raw"} {
			for _, outcome := range []string{"healthy", "request canceled", "server shutdown"} {
				t.Run(format+"/"+outcome, func(t *testing.T) {
					h, p := newTestHandler(t)
					require.NoError(t, os.WriteFile(p, validSidecarFixture(t, "synthetic-old"), 0o600))
					before, err := os.ReadFile(p)
					require.NoError(t, err)
					old := &atomicCloser{}
					h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(old)
					var reloads, completed atomic.Int32
					h.reloadFn = func(*config.Config, bool) error { reloads.Add(1); return nil }
					h.broadcastProgressFn = func(ph string, _, _ int64, _ string) {
						if ph == "done" {
							completed.Add(1)
						}
					}
					unlock := h.rt.LockReload()
					var once sync.Once
					release := func() { once.Do(unlock) }
					t.Cleanup(func() { release(); h.rt.Shutdown() })
					pl := buildUploadBody(t, validSidecarFixture(t, "synthetic-new"), "synthetic.db")
					if format == "raw" {
						pl = buildUploadBody(t, gzipped(oneRowDump), "synthetic.sql.gz")
					}
					reqCtx, cancelReq := context.WithCancel(t.Context())
					defer cancelReq()
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(&deadlineRec{ResponseRecorder: rec})
					c.Request = httptest.NewRequest("POST", "/api/v1/r18dev/dump/upload", bytes.NewReader(pl.body)).WithContext(reqCtx)
					c.Request.Header.Set("Content-Type", pl.contentType)
					h.startUpload(c)
					require.Equal(t, 202, rec.Code)
					awaitFixtureReady(t, h, "install lock", func() bool {
						if h.dumpMu.TryLock() {
							h.dumpMu.Unlock()
							return false
						}
						return true
					})
					sdDone := make(chan struct{})
					switch outcome {
					case "request canceled":
						cancelReq()
					case "server shutdown":
						go func() { h.rt.Shutdown(); close(sdDone) }()
						require.Eventually(t, func() bool { return h.rt.ServerCtx().Err() != nil }, time.Second, time.Millisecond)
					}
					release()
					if outcome == "server shutdown" {
						awaitDoneWith(t, h, 5*time.Second)
						<-sdDone
					} else {
						awaitFixtureDone(t, h)
					}
					after, err := os.ReadFile(p)
					require.NoError(t, err)
					le, k, run := handlerState(h)
					require.False(t, run)
					if outcome == "server shutdown" {
						require.True(t, bytes.Equal(before, after) && old.calls.Load() == 0)
						require.Contains(t, le, context.Canceled.Error())
						require.Equal(t, map[string]string{"sidecar": kindStaging, "raw": kindImport}[format], k)
					} else {
						require.True(t, !bytes.Equal(before, after) && old.calls.Load() == 1 && reloads.Load() == 1 && completed.Load() == 1)
					}
					assertNoUploadStages(t, p)
					require.NoError(t, h.rt.WithReloadLock(func() error { return nil }))
				})
			}
		}
	})
	t.Run("install failure recovery and stage preservation", func(t *testing.T) {
		for _, outcome := range []string{"import failure", "reload failure", "rename failure"} {
			t.Run(outcome, func(t *testing.T) {
				h, p := newTestHandler(t)
				t.Cleanup(h.rt.Shutdown)
				require.NoError(t, os.WriteFile(p, validSidecarFixture(t, "old"), 0o600))
				before, err := os.ReadFile(p)
				require.NoError(t, err)
				h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(&atomicCloser{})
				h.reloadFn = func(*config.Config, bool) error { return errors.New("reload fail") }
				pl, wantKind := buildUploadBody(t, gzipped(oneRowDump), "s.sql.gz"), kindReload
				if outcome == "import failure" {
					pl, wantKind = buildUploadBody(t, gzipped("<html>bad</html>"), "s.sql.gz"), kindValidation
				} else if outcome == "rename failure" {
					pl, wantKind = buildUploadBody(t, validSidecarFixture(t, "new"), "s.db"), kindStaging
					h.renameFn = func(string, string) error { return errors.New("rename fail") }
				}
				require.Equal(t, 202, stageRequest(t, h, pl).Code)
				awaitFixtureDone(t, h)
				_, k, _ := handlerState(h)
				require.Equal(t, wantKind, k)
				after, err := os.ReadFile(p)
				require.NoError(t, err)
				require.Equal(t, outcome != "reload failure", bytes.Equal(before, after))
				assertNoUploadStages(t, p)
			})
		}
		for _, occ := range []string{"regular", "symlink", "hardlink", "directory"} {
			t.Run("occupant/"+occ, func(t *testing.T) {
				h, p := newTestHandler(t)
				t.Cleanup(h.rt.Shutdown)
				buildTestDump(t, p, "118ipx00535", "IPX-535")
				orig, err := os.ReadFile(p)
				require.NoError(t, err)
				leg, want := p+".upload", []byte("unowned")
				switch occ {
				case "regular":
					require.NoError(t, os.WriteFile(leg, want, 0o600))
				case "symlink":
					if err := os.Symlink(p, leg); err != nil {
						if runtime.GOOS == "windows" {
							t.Skipf("symlink unavailable: %v", err)
						}
						require.NoError(t, err)
					}
					want = orig
				case "hardlink":
					require.NoError(t, os.Link(p, leg))
					want = orig
				case "directory":
					require.NoError(t, os.Mkdir(leg, 0o700))
					require.NoError(t, os.WriteFile(filepath.Join(leg, "keep"), want, 0o600))
				}
				require.Equal(t, 202, stageRequest(t, h, buildUploadBody(t, []byte("bad"), "junk.db")).Code)
				awaitFixtureDone(t, h)
				keep := leg
				if occ == "directory" {
					keep = filepath.Join(leg, "keep")
				}
				got, err := os.ReadFile(keep)
				require.NoError(t, err)
				assert.Equal(t, want, got)
				assertNoUploadStages(t, p)
			})
		}
		hp, pp := newTestHandler(t)
		t.Cleanup(hp.rt.Shutdown)
		require.NoError(t, os.WriteFile(pp+".upload", []byte("keep"), 0o600))
		hp.uploadMaxBytes = 1
		require.Equal(t, 413, stageRequest(t, hp, buildUploadBody(t, []byte("oversized"), "junk.db")).Code)
		assertNoUploadStages(t, pp)
		for _, occ := range []string{"raw success", "sidecar success", "rename failure", "copy failure", "mkdir failure", "create failure"} {
			t.Run("owned/"+occ, func(t *testing.T) {
				h, p := newTestHandler(t)
				t.Cleanup(h.rt.Shutdown)
				h.reloadFn = func(*config.Config, bool) error { return nil }
				pl := buildUploadBody(t, gzipped(oneRowDump), "s.sql.gz")
				switch occ {
				case "sidecar success", "rename failure":
					pl = buildUploadBody(t, validSidecarFixture(t, "s"), "s.db")
					if occ == "rename failure" {
						h.renameFn = func(string, string) error { return errors.New("fail") }
					}
				case "copy failure":
					h.openPartFn = func(*multipart.FileHeader) (multipart.File, error) { return erroringFile{}, nil }
				case "mkdir failure":
					bl := filepath.Join(t.TempDir(), "blocker")
					require.NoError(t, os.WriteFile(bl, []byte("k"), 0o600))
					p = filepath.Join(bl, "dump.db")
					cfg := &config.Config{}
					cfg.Metadata.R18DevDump.Path = p
					h.rt.SetConfig(cfg)
				case "create failure":
					if runtime.GOOS == "windows" || os.Geteuid() == 0 {
						t.Skip("requires POSIX perms")
					}
					require.NoError(t, os.Chmod(filepath.Dir(p), 0o500))
					t.Cleanup(func() { _ = os.Chmod(filepath.Dir(p), 0o700) })
				}
				rec := stageRequest(t, h, pl)
				if occ == "copy failure" || occ == "mkdir failure" || occ == "create failure" {
					require.Equal(t, 500, rec.Code)
				} else {
					require.Equal(t, 202, rec.Code)
					awaitFixtureDone(t, h)
				}
				assertNoUploadStages(t, p)
			})
		}
	})
}

func TestStallWatchdog_TimersAndStop(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
	}{{"fires", 60 * time.Millisecond}, {"sub-tick clamp", time.Nanosecond}} {
		t.Run(tc.name, func(t *testing.T) {
			fired := make(chan struct{})
			w := newStallWatchdog(tc.timeout)
			go w.run(context.Background(), func() { close(fired) })
			mustSignal(t, fired, 2*time.Second, "watchdog should fire")
			assert.True(t, w.Fired())
		})
	}
	t.Run("ping keeps alive and stop prevents fire", func(t *testing.T) {
		w := newStallWatchdog(80 * time.Millisecond)
		fired := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go w.run(ctx, func() { close(fired) })
		for dl := time.Now().Add(300 * time.Millisecond); time.Now().Before(dl); {
			w.Ping()
			time.Sleep(10 * time.Millisecond)
		}
		w.Stop()
		w.Stop()
		select {
		case <-fired:
			t.Fatal("watchdog fired despite pings/stop")
		case <-time.After(200 * time.Millisecond):
		}
		assert.False(t, w.Fired())
	})
	t.Run("context cancel", func(t *testing.T) {
		w := newStallWatchdog(5 * time.Second)
		fired, done := make(chan struct{}), make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		go func() { w.run(ctx, func() { close(fired) }); close(done) }()
		cancel()
		mustSignal(t, done, time.Second, "run should return on cancel")
		assert.False(t, w.Fired())
	})
	for _, tc := range []struct {
		name string
		prep func(*stallWatchdog)
		want bool
	}{
		{"stop wins over elapsed", func(w *stallWatchdog) { w.Stop() }, false},
		{"fire succeeds when elapsed", func(*stallWatchdog) {}, true},
		{"completed ping suppresses fire", func(w *stallWatchdog) { w.Ping() }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newStallWatchdog(time.Millisecond)
			time.Sleep(5 * time.Millisecond)
			tc.prep(w)
			fired := false
			assert.Equal(t, tc.want, w.tryFire(time.Now(), func() { fired = true }))
			assert.True(t, fired == tc.want && w.Fired() == tc.want)
		})
	}
	t.Run("stop disarms immediately before deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const timeout = 50 * time.Millisecond
			w := newStallWatchdog(timeout)
			fired, done := make(chan struct{}), make(chan struct{})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() { w.run(ctx, func() { close(fired) }); close(done) }()
			synctest.Wait()
			time.Sleep(timeout - time.Nanosecond)
			synctest.Wait()
			require.False(t, w.Fired())
			w.Stop()
			synctest.Wait()
			select {
			case <-done:
			default:
				t.Fatal("Stop must wake watchdog without waiting")
			}
			time.Sleep(200 * time.Millisecond)
			synctest.Wait()
			select {
			case <-fired:
				t.Fatal("stop just before deadline must disarm")
			default:
			}
			require.False(t, w.tryFire(time.Now(), func() { t.Error("Stop must suppress tick") }) || w.Fired())
		})
	})
}

func TestStallWatchdog_PauseAndAtomicity(t *testing.T) {
	t.Run("pause preserves idle budget and ping resets", func(t *testing.T) {
		const timeout = time.Hour
		w := newStallWatchdog(timeout)
		w.last = time.Now().Add(-timeout / 2)
		w.Pause()
		idle := w.idle
		w.Pause()
		require.Equal(t, idle, w.idle)
		require.False(t, w.tryFire(time.Now().Add(10*timeout), func() { t.Error("paused") }))
		w.Resume()
		last := w.last
		w.Resume()
		require.Equal(t, last, w.last)
		require.GreaterOrEqual(t, time.Since(last), timeout/2)
		require.False(t, w.tryFire(last.Add(timeout-time.Nanosecond), func() { t.Error("budget remains") }))
		require.True(t, w.tryFire(last.Add(timeout), func() {}))

		w2 := newStallWatchdog(timeout)
		w2.last = time.Now().Add(-2 * timeout)
		w2.Pause()
		w2.Ping()
		require.True(t, w2.idle == 0 && !w2.tryFire(time.Now().Add(10*timeout), func() { t.Error("ping resets") }))
		w2.Resume()
		require.Less(t, time.Since(w2.last), timeout)
	})
	t.Run("atomic stop pause resume and fire", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			iters   int
			timeout time.Duration
			op      func(*stallWatchdog)
		}{
			{"stop+fire+ping", 2000, time.Nanosecond, func(w *stallWatchdog) { w.Ping() }},
			{"pause+resume+fire", 1000, time.Hour, func(w *stallWatchdog) { w.Pause(); w.Resume() }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				for range tc.iters {
					w := newStallWatchdog(tc.timeout)
					if tc.timeout == time.Hour {
						w.last = time.Now().Add(-2 * time.Hour)
					} else {
						time.Sleep(time.Millisecond)
					}
					var wg sync.WaitGroup
					var fires atomic.Int32
					wg.Go(w.Stop)
					wg.Go(func() { w.tryFire(time.Now(), func() { fires.Add(1) }) })
					wg.Go(func() { tc.op(w) })
					wg.Wait()
					require.LessOrEqual(t, fires.Load(), int32(1))
					require.Equal(t, fires.Load() == 1, w.Fired())
					require.False(t, w.tryFire(time.Now().Add(10*time.Hour), func() { fires.Add(1) }))
				}
			})
		}
	})
}

func TestStallWatchdogReader_Contracts(t *testing.T) {
	const timeout = time.Hour
	t.Run("local work and progress", func(t *testing.T) {
		w, reads := newStallWatchdog(timeout), 0
		r := w.reader(readFn(func(p []byte) (int, error) {
			require.False(t, w.paused)
			w.last = w.last.Add(-timeout / 2)
			require.False(t, w.tryFire(time.Now(), func() { t.Error("healthy read has budget") }))
			w.Ping()
			reads++
			p[0] = byte(reads)
			return 1, nil
		}))
		buf := make([]byte, 1)
		for i := range 4 {
			require.True(t, w.paused && !w.tryFire(time.Now().Add(10*timeout), func() { t.Error("local work paused") }))
			n, err := r.Read(buf)
			require.True(t, err == nil && n == 1 && buf[0] == byte(i+1))
		}
		require.False(t, w.Fired())
	})
	t.Run("empty reads exhaust budget", func(t *testing.T) {
		w := newStallWatchdog(timeout)
		r := w.reader(readFn(func([]byte) (int, error) { w.last = w.last.Add(-timeout / 3); return 0, nil }))
		buf := make([]byte, 1)
		for i := range 3 {
			n, err := r.Read(buf)
			require.True(t, err == nil && n == 0 && w.paused)
			require.Equal(t, i == 2, w.tryFire(time.Now(), func() {}))
		}
		require.True(t, w.Fired())
	})
	t.Run("blocked read cancels", func(t *testing.T) {
		w := newStallWatchdog(timeout)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		reading, done := make(chan struct{}), make(chan error, 1)
		r := w.reader(readFn(func([]byte) (int, error) { close(reading); <-ctx.Done(); return 0, ctx.Err() }))
		go func() { _, err := r.Read(make([]byte, 1)); done <- err }()
		<-reading
		w.mu.Lock()
		dl := w.last.Add(timeout)
		w.mu.Unlock()
		require.True(t, w.tryFire(dl, cancel))
		require.ErrorIs(t, <-done, context.Canceled)
		require.True(t, w.Fired())
	})
	t.Run("stopped cannot rearm and EOF disarms tail", func(t *testing.T) {
		for _, fire := range []bool{false, true} {
			w := newStallWatchdog(timeout)
			if fire {
				require.True(t, w.tryFire(w.last.Add(w.timeout), func() {}))
			} else {
				w.Stop()
			}
			_, err := w.reader(readFn(func([]byte) (int, error) { return 0, io.EOF })).Read(make([]byte, 1))
			require.ErrorIs(t, err, io.EOF)
			w.Ping()
			require.False(t, w.tryFire(time.Now().Add(10*timeout), func() { t.Error("terminal watchdog rearmed") }))
			require.Equal(t, fire, w.Fired())
		}
		w := newStallWatchdog(timeout)
		r := &eofDetectReader{r: w.reader(readFn(func(p []byte) (int, error) { w.Ping(); p[0] = 'x'; return 1, io.EOF })), onEOF: w.Stop}
		buf := make([]byte, 1)
		n, err := r.Read(buf)
		require.True(t, n == 1 && errors.Is(err, io.EOF) && buf[0] == 'x')
		w.Resume()
		require.False(t, w.tryFire(time.Now().Add(10*timeout), func() { t.Error("EOF must disarm") }) || w.Fired())
	})
}
