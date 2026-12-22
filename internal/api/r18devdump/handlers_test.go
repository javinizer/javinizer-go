package r18devdump

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
	cfg.Metadata.R18DevDump.Path = dumpPath
	cfg.Metadata.R18DevDump.Enabled = true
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
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS videos (content_id TEXT NOT NULL PRIMARY KEY, dvd_id TEXT, dvd_id_norm TEXT, title_en TEXT, title_ja TEXT, comment_en TEXT, comment_ja TEXT, runtime_mins INTEGER, release_date TEXT, sample_url TEXT, maker_id TEXT, label_id TEXT, series_id TEXT, jacket_full_url TEXT, jacket_thumb_url TEXT, gallery_full_first TEXT, gallery_full_last TEXT, gallery_thumb_first TEXT, gallery_thumb_last TEXT, site_id TEXT, service_code TEXT)`)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS idx_videos_dvd_id_norm ON videos(dvd_id_norm)`)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS dump_meta (key TEXT PRIMARY KEY, value TEXT)`)
	require.NoError(t, err)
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
	gz := gzipped("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n")
	mux := http.NewServeMux()
	mux.HandleFunc("/dumps/r18dotdev_dump_2026-04-28.sql.gz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(gz)
	})
	mux.HandleFunc("/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dumps/r18dotdev_dump_2026-04-28.sql.gz", http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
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

func seedMatchingDump(t *testing.T, dumpPath, srcURL string) {
	t.Helper()
	buildTestDump(t, dumpPath, "118ipx00535", "IPX-535")
	db, err := openRawDB(dumpPath)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT OR REPLACE INTO dump_meta (key, value) VALUES (?, ?)`, "source_url", srcURL)
	require.NoError(t, err)
	_ = db.Close()
}

type fakeCloser struct{ closed bool }

func (f *fakeCloser) Close() error { f.closed = true; return nil }

type probeTestTransport func(*http.Request) (*http.Response, error)

func (f probeTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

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
	rem := deadline.Sub(now)
	if rem <= fixtureCleanupReserve {
		return 0
	}
	return min(fixtureWaitCeiling, rem-fixtureCleanupReserve)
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
	timer := time.NewTimer(budget)
	defer timer.Stop()
	tick := time.NewTicker(time.Millisecond)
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

func awaitFixtureDone(t *testing.T, h *dumpHandler) {
	t.Helper()
	h.mu.Lock()
	done := h.done
	h.mu.Unlock()
	dl, ok := t.Deadline()
	budget := fixtureWaitBudget(time.Now(), dl, ok)
	if err := waitDumpDone(done, budget); err != nil {
		t.Fatalf("fixture operation did not finish within %s: %v\n%s", budget, err, dumpTimeoutDiagnostics(h))
	}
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

		w := callHandler(t.Context(), h2.search, "GET", "/search?q=lulu00441")
		require.Equal(t, 200, w.Code)
		var resp map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, "no_dvd_id", resp["state"])

		w = callHandler(t.Context(), h2.search, "GET", "/search?q=%20118abf030%20")
		require.Equal(t, 200, w.Code)
		resp = nil
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, "mapped", resp["state"])
		assert.Equal(t, "ABF-030", resp["dvd_id"])
		assert.Nil(t, resp["content_id"])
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
		for _, rt := range r.Routes() {
			paths[rt.Method+" "+rt.Path] = true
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
		assert.Equal(t, float64(-1), progressPercent(0, 0))
		assert.Equal(t, float64(0), progressPercent(0, 100))
		assert.Equal(t, float64(50), progressPercent(50, 100))
		assert.Equal(t, float64(100), progressPercent(100, 100))
		assert.Equal(t, float64(100), progressPercent(200, 100))

		var wg sync.WaitGroup
		for range 10 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				h.mu.Lock()
				h.running = true
				h.mu.Unlock()
				h.mu.Lock()
				h.running = false
				h.mu.Unlock()
			}()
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
	t.Run("full download closes handle resets flag clears error", func(t *testing.T) {
		srv := newDumpTestServer(t)
		h, dumpPath, _ := newTestHandlerWithHub(t)
		h.httpClient = srv.Client()
		h.reloadFn = func(*config.Config, bool) error { return nil }
		closer := &fakeCloser{}
		h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(closer)
		h.mu.Lock()
		h.lastError = "previous failure"
		h.mu.Unlock()
		setLatestURL(t, srv.URL+"/latest")
		require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
		h.mu.Lock()
		assert.Empty(t, h.lastError)
		h.mu.Unlock()
		awaitFixtureDone(t, h)
		lastErr, _, running := handlerState(h)
		assert.False(t, running)
		assert.Empty(t, lastErr)
		assert.True(t, closer.closed)
		assert.FileExists(t, dumpPath)
	})
	t.Run("update unchanged reloads and warns on reload error", func(t *testing.T) {
		srv := newDumpTestServer(t)
		h, dumpPath, _ := newTestHandlerWithHub(t)
		h.httpClient = srv.Client()
		seedMatchingDump(t, dumpPath, srv.URL+"/dumps/r18dotdev_dump_2026-04-28.sql.gz")
		called := false
		h.reloadFn = func(*config.Config, bool) error { called = true; return errors.New("reload fail") }
		setLatestURL(t, srv.URL+"/latest")
		require.Equal(t, 202, callHandler(t.Context(), h.startUpdate, "POST", "/update").Code)
		<-h.done
		assert.True(t, called)
	})
	t.Run("download 500 error sets lastError and restores only if dump exists", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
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
	})
	t.Run("invalid body skips restore when missing and restores when present", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write([]byte("not gzip"))
		}))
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
			assert.Equal(t, withDump, called)
		}
	})
	t.Run("import error preserves existing dump and reload fail after import", func(t *testing.T) {
		gz := gzipped("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(gz)
		}))
		defer srv.Close()
		setLatestURL(t, srv.URL+"/latest")

		h, dumpPath, _ := newTestHandlerWithHub(t)
		h.httpClient = srv.Client()
		h.reloadFn = func(*config.Config, bool) error { return nil }
		buildTestDump(t, dumpPath, "118ipx030", "ABF-030")
		blocker := filepath.Join(t.TempDir(), "blocker")
		require.NoError(t, os.WriteFile(blocker, nil, 0o644))
		h.rt.Deps().CoreDeps.GetConfig().Metadata.R18DevDump.Path = filepath.Join(blocker, "sub", "r18dev_dump.db")
		require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
		<-h.done
		assert.FileExists(t, dumpPath)
		assert.NotEmpty(t, h.lastError)

		h2, _, _ := newTestHandlerWithHub(t)
		h2.httpClient = srv.Client()
		nonEmpty := filepath.Join(t.TempDir(), "r18dev_dump.db")
		require.NoError(t, os.MkdirAll(nonEmpty, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(nonEmpty, "sentinel"), []byte("x"), 0o644))
		h2.rt.Deps().CoreDeps.GetConfig().Metadata.R18DevDump.Path = nonEmpty
		restored := false
		h2.reloadFn = func(*config.Config, bool) error { restored = true; return errors.New("restore fail") }
		require.Equal(t, 202, callHandler(t.Context(), h2.startDownload, "POST", "/download").Code)
		<-h2.done
		assert.True(t, restored)
		assert.Contains(t, h2.lastError, "rename tmp db")

		h3, _, _ := newTestHandlerWithHub(t)
		h3.httpClient = srv.Client()
		h3.reloadFn = func(*config.Config, bool) error { return errors.New("reload fail") }
		require.Equal(t, 202, callHandler(t.Context(), h3.startDownload, "POST", "/download").Code)
		<-h3.done
	})
	t.Run("nil http client fallback", func(t *testing.T) {
		srv := newDumpTestServer(t)
		h, dumpPath, _ := newTestHandlerWithHub(t)
		h.httpClient = nil
		h.reloadFn = func(*config.Config, bool) error { return nil }
		setLatestURL(t, srv.URL+"/latest")
		t.Setenv("JAVINIZER_R18DEV_DUMP_URL", srv.URL+"/latest")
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
		h.running = true
		h.done = make(chan struct{})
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
		h3.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(&fakeCloser{})
		called := false
		h3.reloadFn = func(_ *config.Config, lockHeld bool) error {
			called = true
			assert.True(t, lockHeld)
			return errors.New("restore fail")
		}
		assert.Equal(t, 500, clearDumpResponse(h3).Code)
		assert.True(t, called)
	})
	t.Run("clear failure preserves persisted error", func(t *testing.T) {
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
				h, p := newTestHandler(t)
				h.reloadFn = func(*config.Config, bool) error { return nil }
				tc.setup(t, h, p)
				seedStatusError(h, "import")
				require.Equal(t, tc.status, clearDumpResponse(h).Code)
				after := readDumpStatus(t, h)
				assert.Equal(t, "previous failure", after.LastError)
				assert.Equal(t, "import", after.LastErrorKind)
				assert.Equal(t, tc.status == 409, after.Running)
			})
		}
	})
	t.Run("readers wait for mutation and clear waits for reader", func(t *testing.T) {
		for _, op := range []string{"status", "search"} {
			h, p := newTestHandler(t)
			buildTestDump(t, p, "118abf030", "ABF-030")
			h.dumpMu.Lock()
			locked := true
			done := make(chan struct{})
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
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatalf("%s did not resume", op)
			}
			require.Equal(t, 200, w.Code)
		}
		h, p := newTestHandler(t)
		buildTestDump(t, p, "118abf030", "ABF-030")
		h.dumpMu.RLock()
		locked := true
		done := make(chan *httptest.ResponseRecorder, 1)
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
	})
	t.Run("clear concurrent status keeps error pair consistent", func(t *testing.T) {
		h, p := newTestHandler(t)
		buildTestDump(t, p, "118abf030", "ABF-030")
		seedStatusError(h, "import")
		entered, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		h.reloadFn = func(*config.Config, bool) error { close(entered); <-release; return nil }
		clearDone := make(chan *httptest.ResponseRecorder, 1)
		go func() { clearDone <- clearDumpResponse(h) }()
		<-entered
		during := readDumpStatus(t, h)
		require.True(t, during.Running)
		require.Equal(t, "previous failure", during.LastError)
		require.Equal(t, 409, clearDumpResponse(h).Code)
		const readers = 8
		start := make(chan struct{})
		errs := make(chan error, readers)
		var wg sync.WaitGroup
		for range readers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for range 100 {
					w := dumpStatusRecorder(h)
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
			}()
		}
		close(start)
		unblock()
		require.Equal(t, 200, (<-clearDone).Code)
		for range readers {
			require.NoError(t, <-errs)
		}
		wg.Wait()
		after := readDumpStatus(t, h)
		assert.False(t, after.Running)
		assert.False(t, after.Present)
		assert.Empty(t, after.LastError)
	})
	t.Run("publish holds reload lock and import does not", func(t *testing.T) {
		srv := newDumpTestServer(t)
		h, p, _ := newTestHandlerWithHub(t)
		h.httpClient = srv.Client()
		pubStart, pubRel := make(chan bool, 1), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(pubRel) })
		defer unblock()
		h.reloadFn = func(_ *config.Config, lockHeld bool) error { pubStart <- lockHeld; <-pubRel; return nil }
		closer := &fakeCloser{}
		h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(closer)
		setLatestURL(t, srv.URL+"/latest")
		require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
		require.True(t, <-pubStart)
		assert.True(t, closer.closed)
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
	})
	t.Run("canceled while waiting for swap lock", func(t *testing.T) {
		srv := newDumpTestServer(t)
		h, _, _ := newTestHandlerWithHub(t)
		h.httpClient = srv.Client()
		setLatestURL(t, srv.URL+"/latest")
		unlock := h.rt.LockReload()
		locked := true
		defer func() {
			if locked {
				unlock()
			}
		}()
		require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
		require.Eventually(t, func() bool {
			if h.dumpMu.TryLock() {
				h.dumpMu.Unlock()
				return false
			}
			return true
		}, 5*time.Second, 5*time.Millisecond)
		sdDone := make(chan struct{})
		go func() { h.rt.Shutdown(); close(sdDone) }()
		require.Eventually(t, func() bool { return h.rt.ServerCtx().Err() != nil }, 5*time.Second, 5*time.Millisecond)
		unlock()
		locked = false
		select {
		case <-sdDone:
		case <-time.After(5 * time.Second):
			t.Fatal("shutdown did not finish")
		}
		assert.Contains(t, h.lastError, "context canceled")
	})
}

func TestStartDownload_StallAborts(t *testing.T) {
	blocked, rel := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		gw := gzip.NewWriter(w)
		_, _ = gw.Write([]byte("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n"))
		_ = gw.Flush()
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(blocked)
		select {
		case <-r.Context().Done():
		case <-rel:
		}
	}))
	defer srv.Close()
	defer close(rel)
	h, dumpPath, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	h.reloadFn = func(*config.Config, bool) error { return nil }
	h.stallTimeout = 100 * time.Millisecond
	t.Setenv("JAVINIZER_R18DEV_DUMP_URL", srv.URL+"/dump.sql.gz")
	require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
	select {
	case <-blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("server never received request")
	}
	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		t.Fatal("stalled download must abort promptly")
	}
	lastErr, _, running := handlerState(h)
	assert.False(t, running)
	assert.Contains(t, lastErr, "download stalled (no data received for 100ms)")
	assert.Contains(t, lastErr, "parse dump:")
	assert.NoFileExists(t, dumpPath)
	for _, sfx := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
		assert.NoFileExists(t, dumpPath+sfx)
	}
}

func TestStartDownload_SlowButSteadySucceeds(t *testing.T) {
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
	h.httpClient = srv.Client()
	h.reloadFn = func(*config.Config, bool) error { return nil }
	h.stallTimeout = time.Second
	t.Setenv("JAVINIZER_R18DEV_DUMP_URL", srv.URL+"/dump.sql.gz")
	require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		t.Fatal("slow-but-steady download should complete")
	}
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
}

func TestStartDownload_HeadersStallAborts(t *testing.T) {
	reqCh, rel := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(reqCh)
		select {
		case <-r.Context().Done():
		case <-rel:
		}
	}))
	defer srv.Close()
	defer close(rel)
	h, dumpPath, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	h.stallTimeout = 100 * time.Millisecond
	t.Setenv("JAVINIZER_R18DEV_DUMP_URL", srv.URL+"/dump.sql.gz")
	require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
	select {
	case <-reqCh:
	case <-time.After(5 * time.Second):
		t.Fatal("request never arrived")
	}
	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		t.Fatal("headers stall must abort")
	}
	lastErr, _, running := handlerState(h)
	assert.False(t, running)
	assert.Contains(t, lastErr, "download stalled (no data received for 100ms)")
	assert.Contains(t, lastErr, "fetch dump:")
	assert.NoFileExists(t, dumpPath)
}

func TestStartDownload_CompleteChunkedDumpSurvivesStalledEOFProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			<-r.Context().Done()
			return
		}
		w.Header().Set("ETag", `"stable-complete-object"`)
		w.Header().Set("Content-Type", "application/gzip")
		w.(http.Flusher).Flush()
		gz := gzip.NewWriter(w)
		_, _ = gz.Write([]byte("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n"))
		_ = gz.Close()
	}))
	defer srv.Close()
	defer srv.CloseClientConnections()
	h, path := newTestHandler(t)
	h.stallTimeout = 100 * time.Millisecond
	h.eofProbeHeaderTimeout = 400 * time.Millisecond
	h.httpClient = srv.Client()
	h.reloadFn = func(*config.Config, bool) error { return nil }
	t.Setenv("JAVINIZER_R18DEV_DUMP_URL", srv.URL+"/complete.sql.gz")
	require.Equal(t, 202, callHandler(t.Context(), h.startDownload, "POST", "/download").Code)
	select {
	case <-h.done:
	case <-time.After(20 * time.Second):
		t.Fatal("download did not finish")
	}
	lastErr, _, _ := handlerState(h)
	require.Empty(t, lastErr)
	store, err := r18devdump.Open(path)
	require.NoError(t, err)
	defer store.Close()
	stats, err := store.Stats(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 1, stats.RowCount)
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
				client := &http.Client{Transport: probeTestTransport(func(req *http.Request) (*http.Response, error) {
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
			h.httpClient = &http.Client{Transport: probeTestTransport(func(req *http.Request) (*http.Response, error) {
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
		h.httpClient = &http.Client{Transport: probeTestTransport(func(*http.Request) (*http.Response, error) { t.Error("launched"); return nil, errors.New("bad") })}
		require.Equal(t, 503, startShutdownTestDownload(h, context.Background(), false).Code)
		require.Nil(t, h.done)

		hs, _ := newTestHandler(t)
		defer hs.rt.Shutdown()
		hs.stallTimeout = 10 * time.Millisecond
		t.Setenv("JAVINIZER_R18DEV_DUMP_URL", "https://offline.invalid/dump.sql.gz")
		hs.httpClient = &http.Client{Transport: probeTestTransport(func(req *http.Request) (*http.Response, error) {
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
		hi.httpClient = &http.Client{Transport: probeTestTransport(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(&shutdownBody{Reader: bytes.NewReader(pref.Bytes()), ctx: req.Context()}), ContentLength: -1, Request: req}, nil
		})}
		t.Setenv("JAVINIZER_R18DEV_DUMP_URL", "https://offline.invalid/dump.sql.gz")
		require.Equal(t, 202, startShutdownTestDownload(hi, context.Background(), false).Code)
		require.Eventually(t, func() bool { _, err := os.Stat(path + ".tmp"); return err == nil }, 5*time.Second, time.Millisecond)
		hi.rt.Shutdown()
		require.Contains(t, hi.lastError, "context canceled")
		require.NoFileExists(t, path)
		for _, sfx := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
			require.NoFileExists(t, path+sfx)
		}

		hok, pok := newTestHandler(t)
		defer hok.rt.Shutdown()
		hok.reloadFn = func(*config.Config, bool) error { return nil }
		pl := gzipped("COPY public.derived_video (content_id, dvd_id) FROM stdin;\nsynthetic001\tTEST-001\n\\.\n")
		hok.httpClient = &http.Client{Transport: probeTestTransport(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(pl)), ContentLength: int64(len(pl)), Request: req}, nil
		})}
		for range 2 {
			require.Equal(t, 202, startShutdownTestDownload(hok, context.Background(), false).Code)
			awaitFixtureDone(t, hok)
			require.Empty(t, hok.lastError)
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
			h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(closerFunc(func() { close(cl) }))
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
						status, _, _ = newUploadTestServer(t, h).doUpload(t, pl)
					case "http2":
						status, _, _ = newUploadTestServerH2(t, h).doUpload(t, pl)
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

type closerFunc func()

func (f closerFunc) Close() error { f(); return nil }

func assertCasingInstalled(t *testing.T, h *dumpHandler, path string) {
	t.Helper()
	awaitFixtureDone(t, h)
	lastErr, kind, _ := handlerState(h)
	assert.Empty(t, lastErr)
	assert.Empty(t, kind)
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
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(data)
		}))
		defer srv.Close()
		h, p := newTestHandler(t)
		h.httpClient = srv.Client()
		h.reloadFn = func(*config.Config, bool) error { return nil }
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
		comp := gzBytes(t, serviceVariantAPIDump())
		const dp = "/dumps/r18dotdev_dump_2026-10-20.sql.gz"
		mux := http.NewServeMux()
		mux.HandleFunc("/latest", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, dp, http.StatusFound) })
		mux.HandleFunc(dp, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(comp)
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()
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
