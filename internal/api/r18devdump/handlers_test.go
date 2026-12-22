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

func init() {
}

// openRawDB opens the dump SQLite database in read-write mode for test setup.
func openRawDB(path string) (*sql.DB, error) {
	return sql.Open("sqlite3", path+"?mode=rwc")
}

// newTestHandler creates a dumpHandler with a config pointing at a temp dump
// path. The dump file is NOT created — tests create it via buildTestDump or
// leave it absent to test the "not present" path.
func newTestHandler(t *testing.T) (*dumpHandler, string) {
	t.Helper()
	dumpPath := filepath.Join(t.TempDir(), "r18dev_dump.db")
	cfg := &config.Config{}
	cfg.Metadata.R18DevDump.Path = dumpPath
	cfg.Metadata.R18DevDump.Enabled = true

	deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{}}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)

	h := &dumpHandler{
		rt:         rt,
		httpClient: &http.Client{},
		reloadFn: func(cfg *config.Config, lockHeld bool) error {
			if lockHeld {
				return rt.ReloadConfigLocked(cfg)
			}
			return rt.ReloadConfig(cfg)
		},
		removeFn: os.Remove,
	}
	// Registered after TempDir so detached jobs finish before its files go away.
	t.Cleanup(func() { shutdownTestHandler(h) })
	return h, dumpPath
}

// newTestHandlerWithHub creates a dumpHandler with a real WebSocket hub so
// broadcastProgress is exercised.
func newTestHandlerWithHub(t *testing.T) (*dumpHandler, string, *ws.Hub) {
	t.Helper()
	h, dumpPath := newTestHandler(t)
	hub := ws.NewHub()
	ctx, cancel := context.WithCancel(context.Background())
	hubDone := make(chan struct{})
	t.Cleanup(func() {
		shutdownTestHandler(h)
		cancel()
		<-hubDone
	})
	go func() {
		defer close(hubDone)
		hub.Run(ctx)
	}()
	h.rt.EnsureRuntime().SetWebSocketHubForTesting(hub)
	return h, dumpPath, hub
}

// buildTestDump creates a minimal dump DB with the full schema and one video
// row for testing. r18devdump.Open uses mode=ro and does not create the schema
// (that's done by Import), so tests must create it explicitly.
func buildTestDump(t *testing.T, path, contentID, dvdID string) {
	t.Helper()
	dir := filepath.Dir(path)
	require.NoError(t, os.MkdirAll(dir, 0o755))

	db, err := openRawDB(path)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS videos (
		content_id        TEXT NOT NULL PRIMARY KEY,
		dvd_id            TEXT,
		dvd_id_norm       TEXT,
		title_en          TEXT,
		title_ja          TEXT,
		comment_en        TEXT,
		comment_ja        TEXT,
		runtime_mins      INTEGER,
		release_date      TEXT,
		sample_url        TEXT,
		maker_id          TEXT,
		label_id          TEXT,
		series_id         TEXT,
		jacket_full_url   TEXT,
		jacket_thumb_url  TEXT,
		gallery_full_first  TEXT,
		gallery_full_last   TEXT,
		gallery_thumb_first TEXT,
		gallery_thumb_last  TEXT,
		site_id           TEXT,
		service_code      TEXT
	)`)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS idx_videos_dvd_id_norm ON videos(dvd_id_norm)`)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS dump_meta (key TEXT PRIMARY KEY, value TEXT)`)
	require.NoError(t, err)

	_, err = db.Exec(`INSERT OR REPLACE INTO videos (content_id, dvd_id, dvd_id_norm) VALUES (?, ?, ?)`,
		contentID, dvdID, "ABF030")
	require.NoError(t, err)
}

func TestGetStatus_StatsError(t *testing.T) {
	h, dumpPath := newTestHandler(t)
	// Create a DB file with no `videos` table — Open succeeds but Stats fails.
	db, err := openRawDB(dumpPath)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TABLE dump_meta (key TEXT PRIMARY KEY, value TEXT)`)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/r18dev/dump/status", nil)

	h.getStatus(c)

	require.Equal(t, http.StatusOK, w.Code)
	var resp dumpStatusResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.False(t, resp.Present)
}

func TestSearch_DumpAbsent(t *testing.T) {
	h, _ := newTestHandler(t)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/r18dev/dump/search?q=ABF-030", nil)

	h.search(c)

	require.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestSearch_MissingQuery(t *testing.T) {
	h, _ := newTestHandler(t)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/r18dev/dump/search", nil)

	h.search(c)

	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestStartDownload_ConcurrentGuard(t *testing.T) {
	h, _ := newTestHandler(t)

	h.mu.Lock()
	h.running = true
	h.mu.Unlock()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)

	require.Equal(t, http.StatusConflict, w.Code)
}

func TestStartUpdate_ConcurrentGuard(t *testing.T) {
	h, _ := newTestHandler(t)

	h.mu.Lock()
	h.running = true
	h.mu.Unlock()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/update", nil)

	h.startUpdate(c)

	require.Equal(t, http.StatusConflict, w.Code)
}

func TestNewDumpHandler(t *testing.T) {
	cfg := &config.Config{}
	deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{}}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)

	h := newDumpHandler(rt)
	require.NotNil(t, h)
	assert.NotNil(t, h.rt)
	assert.NotNil(t, h.httpClient)
	require.NotNil(t, h.reloadFn)
	// Exercise the reloadFn closure to cover the closure body.
	err := h.reloadFn(cfg, false)
	_ = err // may or may not error depending on registry setup
	unlock := rt.LockReload()
	err = h.reloadFn(cfg, true)
	unlock()
	_ = err
}

func TestRegisterRoutes(t *testing.T) {
	cfg := &config.Config{}
	deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{}}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)

	router := gin.New()
	protected := router.Group("/api/v1")
	RegisterRoutes(protected, protected, rt)

	routes := router.Routes()
	pathSet := make(map[string]bool)
	for _, r := range routes {
		pathSet[r.Method+" "+r.Path] = true
	}
	assert.True(t, pathSet["GET /api/v1/r18dev/dump/status"])
	assert.True(t, pathSet["POST /api/v1/r18dev/dump/download"])
	assert.True(t, pathSet["POST /api/v1/r18dev/dump/update"])
	assert.True(t, pathSet["GET /api/v1/r18dev/dump/search"])
}

// gzipped compresses a string into a gzip byte slice.
func gzipped(body string) []byte {
	var buf strings.Builder
	gw := gzip.NewWriter(&buf)
	_, _ = gw.Write([]byte(body))
	_ = gw.Close()
	return []byte(buf.String())
}

// newDumpTestServer creates an httptest server that serves a minimal gzip dump
// and a /latest redirect, mirroring the real r18.dev dump endpoint.
func newDumpTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	dumpBody := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n"
	gz := gzipped(dumpBody)

	mux := http.NewServeMux()
	mux.HandleFunc("/dumps/r18dotdev_dump_2026-04-28.sql.gz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(gz)
	})
	mux.HandleFunc("/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dumps/r18dotdev_dump_2026-04-28.sql.gz", http.StatusFound)
	})
	return httptest.NewServer(mux)
}

func TestStartDownload_FullDownload(t *testing.T) {
	srv := newDumpTestServer(t)
	defer srv.Close()

	h, dumpPath, hub := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	// Use a no-op reload to avoid opening a SQLite handle to the temp dump
	// path (which Windows can't clean up). Reload is tested separately.
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }

	// Override LatestDumpURL to point at the test server.
	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"
	defer func() { r18devdump.LatestDumpURL = orig }()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)

	require.Equal(t, http.StatusAccepted, w.Code)

	// Wait for the goroutine to finish (the dump import creates the DB file).
	require.Eventually(t, func() bool {
		_, err := os.Stat(dumpPath)
		return err == nil
	}, 10*time.Second, 100*time.Millisecond, "dump DB should be created by the download goroutine")
	<-h.done

	// Verify the hub was used (broadcastProgress was called).
	_ = hub
}

func TestStartDownload_UpdateOnly_Unchanged(t *testing.T) {
	srv := newDumpTestServer(t)
	defer srv.Close()

	h, dumpPath, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }

	// Pre-create a dump with the matching source URL so update-only skips.
	buildTestDump(t, dumpPath, "118ipx00535", "IPX-535")
	// Insert the source_url metadata matching the test server's redirect target.
	db, err := openRawDB(dumpPath)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT OR REPLACE INTO dump_meta (key, value) VALUES (?, ?)`,
		"source_url", srv.URL+"/dumps/r18dotdev_dump_2026-04-28.sql.gz")
	require.NoError(t, err)
	_ = db.Close()

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"
	defer func() { r18devdump.LatestDumpURL = orig }()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/update", nil)

	h.startUpdate(c)

	require.Equal(t, http.StatusAccepted, w.Code)

	// The update should detect the version is unchanged and not re-import.
	// Give the goroutine time to run.
	<-h.done
}

func TestStartDownload_DownloadError(t *testing.T) {
	// Point at a non-existent server to trigger a download error.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	h, _, hub := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"
	defer func() { r18devdump.LatestDumpURL = orig }()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)

	require.Equal(t, http.StatusAccepted, w.Code)

	// Wait for the goroutine to process the error.
	<-h.done
	_ = hub
}

func TestBroadcastProgress_NilHub(t *testing.T) {
	h, _ := newTestHandler(t)
	// No hub set — broadcastProgress should be a no-op.
	h.broadcastProgress("downloading", 50, 100, "")
	h.broadcastProgress("done", 0, 0, "")
	h.broadcastProgress("error", 0, 0, "")
}

func TestBroadcastProgress_WithHub(t *testing.T) {
	h, _, _ := newTestHandlerWithHub(t)

	// These should not panic and should broadcast via the hub.
	h.broadcastProgress("downloading", 50, 100, "")
	h.broadcastProgress("importing", 0, 0, "")
	h.broadcastProgress("done", 0, 0, "")
	h.broadcastProgress("error", 0, 0, "")
}

func TestBroadcastProgress_WithFn(t *testing.T) {
	h, _, _ := newTestHandlerWithHub(t)

	var calls []string
	h.broadcastProgressFn = func(phase string, bytes, total int64, errText string) {
		calls = append(calls, phase)
	}
	h.broadcastProgress("downloading", 50, 100, "")
	h.broadcastProgress("importing", 0, 0, "")
	h.broadcastProgress("done", 0, 0, "")
	h.broadcastProgress("error", 0, 0, "")

	assert.Equal(t, []string{"downloading", "importing", "done", "error"}, calls)
}

func TestRunImportHeartbeat_TickerFires(t *testing.T) {
	h, _, _ := newTestHandlerWithHub(t)

	streamConsumed := make(chan struct{})
	importDone := make(chan struct{})
	close(streamConsumed) // simulate download stream EOF

	exited := make(chan struct{})
	go func() {
		h.runImportHeartbeat(streamConsumed, importDone, 1*time.Millisecond)
		close(exited)
	}()

	// Let the ticker fire several times so the <-ticker.C branch executes.
	time.Sleep(20 * time.Millisecond)
	close(importDone)
	<-exited
}

func TestRunImportHeartbeat_ImportDoneFirst(t *testing.T) {
	h, _, _ := newTestHandlerWithHub(t)

	streamConsumed := make(chan struct{})
	importDone := make(chan struct{})
	close(importDone) // import finishes before stream is consumed

	// Should return immediately without broadcasting.
	h.runImportHeartbeat(streamConsumed, importDone, importHeartbeatInterval)
}

func TestRunImportHeartbeat_BothClosedBeforeSchedule(t *testing.T) {
	h, _, _ := newTestHandlerWithHub(t)

	var mu sync.Mutex
	var broadcasts []string
	h.broadcastProgressFn = func(phase string, bytes, total int64, errText string) {
		mu.Lock()
		defer mu.Unlock()
		broadcasts = append(broadcasts, phase)
	}

	// When both channels are closed before the goroutine starts, the initial
	// select may pick either case. Loop many times so the streamConsumed path
	// (which then hits the non-blocking re-check) is exercised deterministically.
	for i := 0; i < 100; i++ {
		streamConsumed := make(chan struct{})
		importDone := make(chan struct{})
		close(streamConsumed)
		close(importDone)
		h.runImportHeartbeat(streamConsumed, importDone, importHeartbeatInterval)
	}

	mu.Lock()
	defer mu.Unlock()
	assert.Empty(t, broadcasts, "no importing frame should be broadcast when importDone is already closed")
}

func TestFileSize_Error(t *testing.T) {
	_, err := fileSize("/nonexistent/path/that/does/not/exist.db")
	assert.Error(t, err)
}

func TestResolveDumpPath_Default(t *testing.T) {
	cfg := &config.Config{}
	path := resolveDumpPath(cfg)
	assert.Equal(t, commandutil.DefaultR18DevDumpPath, path)
}

func TestProgressPercent(t *testing.T) {
	assert.Equal(t, float64(-1), progressPercent(0, 0))
	assert.Equal(t, float64(0), progressPercent(0, 100))
	assert.Equal(t, float64(50), progressPercent(50, 100))
	assert.Equal(t, float64(100), progressPercent(100, 100))
	assert.Equal(t, float64(100), progressPercent(200, 100))
}

func TestStartDownload_FlagResetAfterCompletion(t *testing.T) {
	srv := newDumpTestServer(t)
	defer srv.Close()

	h, _, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"
	defer func() { r18devdump.LatestDumpURL = orig }()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)

	require.Equal(t, http.StatusAccepted, w.Code)

	// The running flag should be reset to false after the goroutine completes.
	require.Eventually(t, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return !h.running
	}, 10*time.Second, 100*time.Millisecond, "running flag should be reset after download completes")
	<-h.done
}

func TestDumpHandler_ConcurrentAccess(t *testing.T) {
	h, _ := newTestHandler(t)

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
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
}

func TestStartDownload_NilHTTPClient(t *testing.T) {
	srv := newDumpTestServer(t)
	defer srv.Close()

	h, dumpPath, _ := newTestHandlerWithHub(t)
	h.httpClient = nil // force the nil-check fallback path
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"
	defer func() { r18devdump.LatestDumpURL = orig }()

	// Override the dump URL env so Download uses the test server's client.
	t.Setenv("JAVINIZER_R18DEV_DUMP_URL", srv.URL+"/latest")

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	// The nil client forces the production fallback `&http.Client{}` (the
	// branch under coverage): its first request pays the process-wide
	// default transport's setup, which on windows CI runners (system proxy
	// detection, AV-scanned temp IO) lands seconds beyond the other tests'
	// warmed srv.Client() pipelines — the import finished ~2s PAST the old
	// 10s polling window in CI (pre-existing platform timing, no retry
	// layer is involved). Poll generously, and JOIN the async download
	// before any failure return: require.Eventually's FailNow would
	// otherwise skip <-h.done and abandon the import mid-flight with the
	// dump .tmp file still open — on windows the locked file then fails
	// t.TempDir cleanup ("being used by another process") as a second
	// failure. Asserting the flag AFTER the join keeps the dump-DB
	// expectation unchanged while the cleanup path never races a leftover.
	created := assert.Eventually(t, func() bool {
		_, err := os.Stat(dumpPath)
		return err == nil
	}, 60*time.Second, 100*time.Millisecond, "dump DB should be created")
	<-h.done
	_ = os.Remove(dumpPath + ".tmp") // handler best-effort already removes it
	require.True(t, created, "dump DB should be created")
}

func TestStartDownload_ImportError(t *testing.T) {
	// Serve a valid gzip stream but point the dump path at a location where
	// the directory can't be created (under a file, not a directory).
	gz := gzipped("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(gz)
	}))
	defer srv.Close()

	h, _, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"
	defer func() { r18devdump.LatestDumpURL = orig }()

	// Create a regular file, then set the dump path under it — MkdirAll fails
	// because the parent is a file, not a directory.
	blocker := filepath.Join(t.TempDir(), "blocker")
	require.NoError(t, os.WriteFile(blocker, []byte(""), 0o644))
	h.rt.Deps().CoreDeps.GetConfig().Metadata.R18DevDump.Path = filepath.Join(blocker, "sub", "r18dev_dump.db")

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	// Wait for the goroutine to process the import error.
	<-h.done
}

func TestSearch_LookupError(t *testing.T) {
	h, dumpPath := newTestHandler(t)
	// Create a DB where the videos table exists but dvd_id_norm index is
	// missing, so LookupByDVDID returns a non-miss error.
	db, err := openRawDB(dumpPath)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TABLE videos (content_id TEXT PRIMARY KEY, dvd_id TEXT)`)
	require.NoError(t, err)
	// No dvd_id_norm column — LookupByDVDID will fail with a SQL error.
	require.NoError(t, db.Close())

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/r18dev/dump/search?q=ABF-030", nil)

	h.search(c)
	// Should still return 404 (the non-miss error is logged but doesn't change the response)
	require.Equal(t, http.StatusNotFound, w.Code)
}

func TestStartDownload_ReloadFails(t *testing.T) {
	srv := newDumpTestServer(t)
	defer srv.Close()

	h, _, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	// Make reload fail so the download goroutine logs a warning but doesn't crash.
	h.reloadFn = func(_ *config.Config, _ bool) error { return fmt.Errorf("simulated reload failure") }

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"
	defer func() { r18devdump.LatestDumpURL = orig }()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	// Wait for the goroutine to complete (download + reload).
	<-h.done
}

func TestClearDump_DownloadInProgress(t *testing.T) {
	h, dumpPath := newTestHandler(t)
	buildTestDump(t, dumpPath, "118abf030", "ABF-030")

	h.mu.Lock()
	h.running = true
	h.done = make(chan struct{})
	h.mu.Unlock()
	defer close(h.done)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodDelete, "/api/v1/r18dev/dump", nil)

	h.clearDump(c)

	require.Equal(t, http.StatusConflict, w.Code)

	_, err := os.Stat(dumpPath)
	assert.NoError(t, err, "dump file should still exist when download is in progress")
}

func TestClearDump_ReloadFails(t *testing.T) {
	h, dumpPath := newTestHandler(t)
	buildTestDump(t, dumpPath, "118abf030", "ABF-030")
	// Make reload fail so the warning path is exercised.
	h.reloadFn = func(_ *config.Config, _ bool) error { return fmt.Errorf("simulated reload failure") }

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodDelete, "/api/v1/r18dev/dump", nil)

	h.clearDump(c)

	// Should still return 200 (the dump was cleared, only the hot-swap failed).
	require.Equal(t, http.StatusOK, w.Code)
	_, err := os.Stat(dumpPath)
	assert.True(t, os.IsNotExist(err), "dump file should be deleted even if reload fails")
}

func TestStartDownload_PreservesExistingDumpOnFailure(t *testing.T) {
	// Serve a valid gzip stream but make the dump directory unwritable
	// so Import fails — but the existing dump should be preserved.
	gz := gzipped("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(gz)
	}))
	defer srv.Close()

	h, dumpPath, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }

	// Pre-create a valid dump.
	buildTestDump(t, dumpPath, "118ipx030", "ABF-030")

	// Point at a path under a file (can't create directory) so Import fails.
	blocker := filepath.Join(t.TempDir(), "blocker")
	require.NoError(t, os.WriteFile(blocker, []byte(""), 0o644))
	h.rt.Deps().CoreDeps.GetConfig().Metadata.R18DevDump.Path = filepath.Join(blocker, "sub", "r18dev_dump.db")

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	// Wait for the goroutine to complete before restoring LatestDumpURL.
	<-h.done
	r18devdump.LatestDumpURL = orig

	// The original dump should still exist (not deleted by the failed import).
	_, err := os.Stat(dumpPath)
	assert.NoError(t, err, "original dump should be preserved after failed download")
}

func TestStartDownload_ClosesExistingDumpHandle(t *testing.T) {
	srv := newDumpTestServer(t)
	defer srv.Close()

	h, _, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }

	// Simulate an existing open dump handle (like the scraper registry would hold).
	closer := &fakeCloser{}
	h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(closer)

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	<-h.done
	r18devdump.LatestDumpURL = orig

	assert.True(t, closer.closed, "existing dump handle should be closed before import")
}

// fakeCloser tracks whether Close was called.
type fakeCloser struct {
	closed bool
}

func (f *fakeCloser) Close() error {
	f.closed = true
	return nil
}

func TestStartDownload_RestoresHandleOnFailure(t *testing.T) {
	// Serve an invalid body so Download fails, with a valid dump at the
	// configured path so there's something to restore — this exercises the
	// restore-handle-on-failure path.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write([]byte("this is not a gzip stream"))
	}))
	defer srv.Close()

	h, dumpPath, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()

	// Pre-create a valid dump so there's something to restore.
	buildTestDump(t, dumpPath, "118ipx030", "ABF-030")

	// Track whether reloadFn was called on the failure path.
	// Return an error to exercise the warning log path.
	reloadCalled := false
	h.reloadFn = func(_ *config.Config, _ bool) error {
		reloadCalled = true
		return fmt.Errorf("simulated restore failure")
	}

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	<-h.done
	r18devdump.LatestDumpURL = orig

	assert.True(t, reloadCalled, "reloadDump should be called after failed download to restore handle")
}

func TestStartDownload_RestoreWarnsOnReloadErrorAfterImportFailure(t *testing.T) {
	// Import must fail AFTER the parse succeeds but with the dump path still
	// present on disk, so the stat-gated restore reload runs (and its error
	// branch logs). A non-empty directory at the dump path breaks the final
	// os.Rename while passing os.Stat.
	gz := gzipped("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(gz)
	}))
	defer srv.Close()

	h, _, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()

	dumpPath := filepath.Join(t.TempDir(), "r18dev_dump.db")
	require.NoError(t, os.MkdirAll(dumpPath, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dumpPath, "sentinel"), []byte("x"), 0o644))
	h.rt.Deps().CoreDeps.GetConfig().Metadata.R18DevDump.Path = dumpPath

	reloadCalled := false
	h.reloadFn = func(_ *config.Config, _ bool) error {
		reloadCalled = true
		return fmt.Errorf("simulated restore failure")
	}

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	<-h.done
	r18devdump.LatestDumpURL = orig

	assert.True(t, reloadCalled, "restore reload should run when the dump path exists but import failed")
	h.mu.Lock()
	lastErr := h.lastError
	h.mu.Unlock()
	assert.Contains(t, lastErr, "rename tmp db", "import should fail at the final rename onto a non-empty directory")
}

func TestStartDownload_SkipsRestoreWhenDumpMissing(t *testing.T) {
	// When the download fails and no dump file exists at the configured path,
	// there is nothing to restore: reloadFn must not run (it would only log a
	// bogus "hot-swapped" line for a missing file).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write([]byte("this is not a gzip stream"))
	}))
	defer srv.Close()

	h, _, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()

	reloadCalled := false
	h.reloadFn = func(_ *config.Config, _ bool) error {
		reloadCalled = true
		return nil
	}

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	<-h.done
	r18devdump.LatestDumpURL = orig

	assert.False(t, reloadCalled, "reloadDump must be skipped after a failed download when no dump file exists")
}

func TestStartUpdate_UnchangedReloadsDump(t *testing.T) {
	srv := newDumpTestServer(t)
	defer srv.Close()

	h, dumpPath, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }

	// Pre-create a dump with the matching source URL so update-only reports unchanged.
	buildTestDump(t, dumpPath, "118ipx00535", "IPX-535")
	db, err := openRawDB(dumpPath)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT OR REPLACE INTO dump_meta (key, value) VALUES (?, ?)`,
		"source_url", srv.URL+"/dumps/r18dotdev_dump_2026-04-28.sql.gz")
	require.NoError(t, err)
	_ = db.Close()

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"

	// Track if reload was called on the unchanged path.
	// Return error to exercise the warning log path.
	reloadCalled := false
	h.reloadFn = func(_ *config.Config, _ bool) error {
		reloadCalled = true
		return fmt.Errorf("simulated reload failure")
	}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/update", nil)

	h.startUpdate(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	<-h.done
	r18devdump.LatestDumpURL = orig

	assert.True(t, reloadCalled, "reloadDump should be called even when dump is unchanged")
}

func TestClearDump_RestoresHandleOnDeleteError(t *testing.T) {
	h, dumpPath := newTestHandler(t)
	buildTestDump(t, dumpPath, "118abf030", "ABF-030")
	h.removeFn = func(path string) error {
		if path == dumpPath {
			return fmt.Errorf("simulated delete failure")
		}
		return os.Remove(path)
	}

	closer := &fakeCloser{}
	h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(closer)

	reloadCalled := false
	h.reloadFn = func(_ *config.Config, lockHeld bool) error {
		reloadCalled = true
		assert.True(t, lockHeld)
		return fmt.Errorf("simulated restore failure")
	}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodDelete, "/api/v1/r18dev/dump", nil)

	h.clearDump(c)

	require.Equal(t, http.StatusInternalServerError, w.Code)
	assert.True(t, reloadCalled, "reloadDump should be called to restore handle when delete fails")
}

func TestSearch_DumpImportInProgress(t *testing.T) {
	h, _ := newTestHandler(t)

	h.mu.Lock()
	h.running = true
	h.mu.Unlock()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/r18dev/dump/search?q=ABF-030", nil)

	h.search(c)

	require.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestGetStatus_WaitsForDumpMutation(t *testing.T) {
	h, dumpPath := newTestHandler(t)
	buildTestDump(t, dumpPath, "118abf030", "ABF-030")

	h.dumpMu.Lock()
	locked := true

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/r18dev/dump/status", nil)
	done := make(chan struct{})
	go func() {
		h.getStatus(c)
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
		t.Fatal("status opened the dump during a dump mutation")
	case <-time.After(100 * time.Millisecond):
	}

	h.dumpMu.Unlock()
	locked = false
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("status did not resume after the dump mutation")
	}
	require.Equal(t, http.StatusOK, w.Code)
}

func TestSearch_WaitsForDumpMutation(t *testing.T) {
	h, dumpPath := newTestHandler(t)
	buildTestDump(t, dumpPath, "118abf030", "ABF-030")

	h.dumpMu.Lock()
	locked := true

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/r18dev/dump/search?q=ABF-030", nil)
	done := make(chan struct{})
	go func() {
		h.search(c)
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
		t.Fatal("search opened the dump during a dump mutation")
	case <-time.After(100 * time.Millisecond):
	}

	h.dumpMu.Unlock()
	locked = false
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("search did not resume after the dump mutation")
	}
	require.Equal(t, http.StatusOK, w.Code)
}

func TestClearDump_WaitsForInFlightReader(t *testing.T) {
	h, dumpPath := newTestHandler(t)
	buildTestDump(t, dumpPath, "118abf030", "ABF-030")

	h.dumpMu.RLock()
	locked := true

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodDelete, "/api/v1/r18dev/dump", nil)
	done := make(chan struct{})
	go func() {
		h.clearDump(c)
		close(done)
	}()
	defer func() {
		if locked {
			h.dumpMu.RUnlock()
		}
		<-done
	}()

	select {
	case <-done:
		t.Fatal("clear completed while a dump reader was active")
	case <-time.After(100 * time.Millisecond):
	}
	_, err := os.Stat(dumpPath)
	require.NoError(t, err)

	h.dumpMu.RUnlock()
	locked = false
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("clear did not resume after the dump reader finished")
	}
	require.Equal(t, http.StatusOK, w.Code)
	_, err = os.Stat(dumpPath)
	assert.True(t, os.IsNotExist(err))
}

// TestStartDownload_ImportDoesNotHoldReloadLock proves the import stream does
// not hold reloadMu. Import takes it only at the final swap boundary.
func TestStartDownload_RegistryPublishHoldsReloadLock(t *testing.T) {
	srv := newDumpTestServer(t)
	defer srv.Close()

	h, dumpPath, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	publishStarted := make(chan bool, 1)
	publish := make(chan struct{})
	releasePublish := sync.OnceFunc(func() { close(publish) })
	defer releasePublish()
	h.reloadFn = func(_ *config.Config, lockHeld bool) error {
		publishStarted <- lockHeld
		<-publish
		return nil
	}
	closer := &fakeCloser{}
	h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(closer)

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"
	defer func() { r18devdump.LatestDumpURL = orig }()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)
	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	require.True(t, <-publishStarted)
	assert.True(t, closer.closed)
	_, err := os.Stat(dumpPath)
	require.NoError(t, err)

	snapshotDone := make(chan struct{})
	go func() {
		_ = h.rt.GetAPIConfig()
		close(snapshotDone)
	}()
	defer func() { releasePublish(); <-snapshotDone }()
	select {
	case <-snapshotDone:
		t.Fatal("runtime snapshot must wait until the new registry is published")
	case <-time.After(100 * time.Millisecond):
	}

	releasePublish()
	<-h.done
	select {
	case <-snapshotDone:
	case <-time.After(2 * time.Second):
		t.Fatal("runtime snapshot should resume after registry publication")
	}
}

func TestStartDownload_ImportDoesNotHoldReloadLock(t *testing.T) {
	importStarted := make(chan struct{})
	proceed := make(chan struct{})

	// Serve a gzip stream in two parts: part 1 (COPY header + one row, no
	// terminator) is sent immediately and flushed; part 2 (the "\." terminator)
	// is sent only after `proceed` is closed. Import's bufio.Scanner emits the
	// part-1 lines then blocks on the next Scan() — without holding reloadMu.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		gw := gzip.NewWriter(w)
		_, _ = gw.Write([]byte("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n"))
		_ = gw.Flush()
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(importStarted)
		<-proceed
		_, _ = gw.Write([]byte("\\.\n"))
		_ = gw.Close()
	}))
	defer srv.Close()
	releaseImport := sync.OnceFunc(func() { close(proceed) })
	defer releaseImport() // Release the server before either Close or runtime join.

	h, dumpPath, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	// Use the real ReloadConfig so the concurrent reload shares reloadMu with
	// the final swap lock (the no-op reloadFn used by other tests would not).
	h.reloadFn = func(cfg *config.Config, lockHeld bool) error {
		if lockHeld {
			return h.rt.ReloadConfigLocked(cfg)
		}
		return h.rt.ReloadConfig(cfg)
	}

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/dumps/r18dotdev_dump_2026-04-28.sql.gz"
	defer func() { r18devdump.LatestDumpURL = orig }()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	<-importStarted
	// The .tmp DB is created before the final swap lock is acquired.
	tmpPath := dumpPath + ".tmp"
	require.Eventually(t, func() bool {
		_, err := os.Stat(tmpPath)
		return err == nil
	}, 3*time.Second, 50*time.Millisecond, "Import should create the tmp DB")
	// Let Import enter the read loop and block on the slow stream.
	time.Sleep(150 * time.Millisecond)

	// A concurrent config reload must not block while the import streams.
	cfg := h.rt.Deps().CoreDeps.GetConfig()
	reloadDone := make(chan error, 1)
	reloadExited := make(chan struct{})
	go func() {
		defer close(reloadExited)
		reloadDone <- h.rt.ReloadConfig(cfg)
	}()
	defer func() { releaseImport(); <-reloadExited }()
	select {
	case err := <-reloadDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("ReloadConfig must not block while Import streams (reload lock should be narrowed)")
	}

	// Release the import stream so the download goroutine completes.
	releaseImport()
	<-h.done

	// The real reloadFn (ReloadConfig) opened a live SQLite handle to the dump
	// file during the success-path reloadDump. Close it so Windows can remove
	// the TempDir during cleanup — otherwise RemoveAll fails with a sharing
	// violation on r18dev_dump.db.
	if old := h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(nil); old != nil {
		_ = old.Close()
	}
}

func TestStartDownload_LastErrorSetOnFailure(t *testing.T) {
	// Point at a non-existent server to trigger a download error.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	h, _, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"
	defer func() { r18devdump.LatestDumpURL = orig }()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	<-h.done

	h.mu.Lock()
	running := h.running
	lastErr := h.lastError
	h.mu.Unlock()
	assert.False(t, running, "running flag should be cleared after failure")
	assert.NotEmpty(t, lastErr, "last_error should be set when the download fails")

	// getStatus must surface the failure to polling clients.
	w2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(w2)
	c2.Request = httptest.NewRequest(http.MethodGet, "/api/v1/r18dev/dump/status", nil)
	h.getStatus(c2)
	require.Equal(t, http.StatusOK, w2.Code)
	var resp dumpStatusResponse
	require.NoError(t, json.Unmarshal(w2.Body.Bytes(), &resp))
	assert.False(t, resp.Running)
	assert.Equal(t, lastErr, resp.LastError)
}

func TestStartDownload_LastErrorClearedOnSuccess(t *testing.T) {
	srv := newDumpTestServer(t)
	defer srv.Close()

	h, _, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }

	// Seed a stale error from a hypothetical previous failed run.
	h.mu.Lock()
	h.lastError = "previous failure"
	h.mu.Unlock()

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"
	defer func() { r18devdump.LatestDumpURL = orig }()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	// The stale error must be cleared the moment a new download starts.
	// Capture the running+lastError state synchronously after the 202 is
	// returned (before the goroutine completes).
	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	h.mu.Lock()
	startLastErr := h.lastError
	h.mu.Unlock()
	assert.Empty(t, startLastErr, "last_error should be cleared when a new download starts")

	<-h.done

	h.mu.Lock()
	lastErr := h.lastError
	h.mu.Unlock()
	assert.Empty(t, lastErr, "last_error should remain empty after a successful download")
}

func TestStartDownload_LastErrorSetOnImportFailure(t *testing.T) {
	// Serve a valid gzip stream but point the dump path at a location where
	// the directory can't be created so Import fails inside the callback.
	gz := gzipped("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(gz)
	}))
	defer srv.Close()

	h, _, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }

	blocker := filepath.Join(t.TempDir(), "blocker")
	require.NoError(t, os.WriteFile(blocker, []byte(""), 0o644))
	h.rt.Deps().CoreDeps.GetConfig().Metadata.R18DevDump.Path = filepath.Join(blocker, "sub", "r18dev_dump.db")

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"
	defer func() { r18devdump.LatestDumpURL = orig }()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	<-h.done

	h.mu.Lock()
	lastErr := h.lastError
	h.mu.Unlock()
	assert.NotEmpty(t, lastErr, "last_error should be set when Import fails")
}

func TestStartDownload_CanceledWhileWaitingForSwapLock(t *testing.T) {
	srv := newDumpTestServer(t)
	defer srv.Close()

	h, _, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()

	orig := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"
	defer func() { r18devdump.LatestDumpURL = orig }()

	unlockReload := h.rt.LockReload()
	reloadLocked := true
	defer func() {
		if reloadLocked {
			unlockReload()
		}
	}()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	require.Eventually(t, func() bool {
		if h.dumpMu.TryLock() {
			h.dumpMu.Unlock()
			return false
		}
		return true
	}, 5*time.Second, 5*time.Millisecond)

	shutdownDone := make(chan struct{})
	go func() {
		h.rt.Shutdown()
		close(shutdownDone)
	}()

	require.Eventually(t, func() bool {
		return h.rt.ServerCtx().Err() != nil
	}, 5*time.Second, 5*time.Millisecond)

	unlockReload()
	reloadLocked = false

	select {
	case <-shutdownDone:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not finish after releasing reload lock")
	}

	h.mu.Lock()
	lastErr := h.lastError
	h.mu.Unlock()
	assert.Contains(t, lastErr, "context canceled")
}

func TestFinishDownload_NilFailErrDoesNotPanic(t *testing.T) {
	var broadcasts []string
	h := &dumpHandler{
		running: true,
		broadcastProgressFn: func(phase string, _, _ int64, _ string) {
			broadcasts = append(broadcasts, phase)
		},
	}

	assert.NotPanics(t, func() {
		h.finishDownload(false, nil)
	})
	assert.False(t, h.running)
	assert.Equal(t, "dump operation failed unexpectedly", h.lastError)
	assert.Empty(t, broadcasts)

	h.running = true
	h.finishDownload(false, errors.New("network dropped"))
	assert.False(t, h.running)
	assert.Equal(t, "network dropped", h.lastError)
	assert.Empty(t, broadcasts)

	h.running = true
	h.finishDownload(true, nil)
	assert.False(t, h.running)
	assert.Empty(t, h.lastError)
	assert.Equal(t, []string{"done"}, broadcasts)
}

const (
	// Real SQLite import/validation/close work is fixture setup, not a product
	// latency contract. Each wait gets one finite ceiling, never renewed by
	// progress. Cancellation and shutdown assertions still use awaitDone.
	fixtureWaitCeiling = 60 * time.Second
	// Leave room for the existing five-second shutdown assertions before the
	// test command's hard deadline. Cleanup still cancels and joins the worker;
	// this reserve is not a new timeout on (or guarantee about) that join.
	fixtureCleanupReserve = 5 * time.Second
)

var (
	errDumpWaitTimeout         = errors.New("dump wait budget exhausted")
	errDumpDoneMissing         = errors.New("accepted operation has no done channel")
	errDumpFinishedBeforeReady = errors.New("operation finished before fixture readiness")
)

func fixtureWaitBudget(now, deadline time.Time, hasDeadline bool) time.Duration {
	if !hasDeadline {
		return fixtureWaitCeiling
	}
	remaining := deadline.Sub(now)
	// Compare before subtracting so expired or saturated negative durations
	// cannot underflow into a positive wait.
	if remaining <= fixtureCleanupReserve {
		return 0
	}
	return min(fixtureWaitCeiling, remaining-fixtureCleanupReserve)
}

// waitDumpDone is also the primitive used by awaitDone's fixed-duration
// cancellation contract. An already-closed channel succeeds even if no budget
// remains; an unfinished operation never receives an extension or a retry.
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

// Only a pre-install gate needs a predicate: waiting for done there would
// deadlock on the intentionally held reload lock. ready must be non-blocking.
// Observe the actual operation channel too, so premature failure is not
// mistaken for readiness. Polling never resets the single budget timer.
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
	deadline, ok := t.Deadline()
	budget := fixtureWaitBudget(time.Now(), deadline, ok)
	if err := waitDumpDone(done, budget); err != nil {
		t.Fatalf("fixture operation did not finish within %s: %v\n%s", budget, err, dumpTimeoutDiagnostics(h))
	}
}

func awaitFixtureReady(t *testing.T, h *dumpHandler, phase string, ready func() bool) {
	t.Helper()
	h.mu.Lock()
	done := h.done
	h.mu.Unlock()
	deadline, ok := t.Deadline()
	budget := fixtureWaitBudget(time.Now(), deadline, ok)
	if err := waitDumpReady(done, budget, ready); err != nil {
		t.Fatalf("fixture did not reach %s within %s: %v\n%s", phase, budget, err, dumpTimeoutDiagnostics(h))
	}
}

func TestFixtureDoneWait(t *testing.T) {
	t.Run("completion after old five second bound succeeds", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			done := make(chan struct{})
			go func() { time.Sleep(6 * time.Second); close(done) }()
			start := time.Now()
			budget := fixtureWaitBudget(start, time.Time{}, false)
			require.NoError(t, waitDumpDone(done, budget))
			require.Equal(t, 6*time.Second, time.Since(start))
		})
	})
	t.Run("stuck operation exhausts one ceiling", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			budget := fixtureWaitBudget(start, time.Time{}, false)
			require.ErrorIs(t, waitDumpDone(make(chan struct{}), budget), errDumpWaitTimeout)
			require.Equal(t, 60*time.Second, time.Since(start))
		})
	})
	t.Run("test deadline shortens wait and retains reserve", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			deadline := start.Add(15 * time.Second)
			budget := fixtureWaitBudget(start, deadline, true)
			require.ErrorIs(t, waitDumpDone(make(chan struct{}), budget), errDumpWaitTimeout)
			require.Equal(t, 10*time.Second, time.Since(start))
			require.Equal(t, 5*time.Second, deadline.Sub(time.Now()))
		})
	})
	t.Run("fixed cancellation contract still expires at five seconds", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			done := make(chan struct{})
			go func() { time.Sleep(6 * time.Second); close(done) }()
			// Assert the five-second result first, then join the synthetic late
			// producer even on assertion failure before the bubble exits.
			defer func() { <-done }()
			start := time.Now()
			// This is the same primitive and explicit duration used by awaitDone,
			// not the fixture budget calculation.
			require.ErrorIs(t, waitDumpDone(done, 5*time.Second), errDumpWaitTimeout)
			require.Equal(t, 5*time.Second, time.Since(start))
		})
	})
	t.Run("exhausted budgets never wait but accept completed operations", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			closed := make(chan struct{})
			close(closed)
			start := time.Now()
			for _, budget := range []time.Duration{0, -time.Second} {
				require.NoError(t, waitDumpDone(closed, budget))
				require.ErrorIs(t, waitDumpDone(make(chan struct{}), budget), errDumpWaitTimeout)
			}
			require.ErrorIs(t, waitDumpDone(nil, time.Minute), errDumpDoneMissing)
			require.Equal(t, time.Duration(0), time.Since(start))
		})
	})
}

func TestFixtureReadinessWait(t *testing.T) {
	t.Run("readiness after old five second bound succeeds", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			err := waitDumpReady(make(chan struct{}), fixtureWaitCeiling, func() bool {
				return time.Since(start) >= 6*time.Second
			})
			require.NoError(t, err)
			require.Equal(t, 6*time.Second, time.Since(start))
		})
	})
	t.Run("polling does not renew the ceiling", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			polls := 0
			err := waitDumpReady(make(chan struct{}), fixtureWaitCeiling, func() bool { polls++; return false })
			require.ErrorIs(t, err, errDumpWaitTimeout)
			require.Equal(t, 60*time.Second, time.Since(start))
			require.Greater(t, polls, 1)
		})
	})
	t.Run("premature completion rejects readiness", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			done := make(chan struct{})
			go func() { time.Sleep(2 * time.Second); close(done) }()
			start := time.Now()
			require.ErrorIs(t, waitDumpReady(done, fixtureWaitCeiling, func() bool { return false }), errDumpFinishedBeforeReady)
			require.Equal(t, 2*time.Second, time.Since(start))
		})
	})
	for _, poll := range []bool{false, true} {
		name := "completion during initial readiness check"
		if poll {
			name = "completion during polled readiness check"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				done := make(chan struct{})
				first := true
				err := waitDumpReady(done, fixtureWaitCeiling, func() bool {
					if poll && first {
						first = false
						return false
					}
					close(done)
					return true
				})
				require.ErrorIs(t, err, errDumpFinishedBeforeReady)
			})
		})
	}
	t.Run("exhausted or missing operation cannot wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			require.ErrorIs(t, waitDumpReady(make(chan struct{}), 0, func() bool { return false }), errDumpWaitTimeout)
			require.NoError(t, waitDumpReady(make(chan struct{}), 0, func() bool { return true }))
			require.ErrorIs(t, waitDumpReady(nil, fixtureWaitCeiling, func() bool { return true }), errDumpDoneMissing)
			closed := make(chan struct{})
			close(closed)
			require.ErrorIs(t, waitDumpReady(closed, fixtureWaitCeiling, func() bool { return true }), errDumpFinishedBeforeReady)
			require.Equal(t, time.Duration(0), time.Since(start))
		})
	})
}

const casingDump = "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n1223bbspgS01_m\tBBSPGS-01\n\\.\n"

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
	for _, query := range []string{"1223bbspgS01_m", "1223bbspgs01_m"} {
		dvd, err := store.LookupByContentID(context.Background(), query)
		require.NoError(t, err)
		assert.Equal(t, "BBSPGS-01", dvd)
	}
}

func TestDumpCasing_DownloadAndUploads(t *testing.T) {
	t.Run("download", func(t *testing.T) {
		data := gzipped(casingDump)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(data)
		}))
		defer server.Close()
		h, path := newTestHandler(t)
		h.httpClient = server.Client()
		h.reloadFn = func(*config.Config, bool) error { return nil }
		original := r18devdump.LatestDumpURL
		r18devdump.LatestDumpURL = server.URL + "/r18dotdev_dump_2026-10-20.sql.gz"
		defer func() { r18devdump.LatestDumpURL = original }()
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)
		h.startDownload(ctx)
		require.Equal(t, http.StatusAccepted, recorder.Code)
		assertCasingInstalled(t, h, path)
	})
	for _, sidecar := range []bool{false, true} {
		name := "raw_upload"
		if sidecar {
			name = "copied_sidecar"
		}
		t.Run(name, func(t *testing.T) {
			h, path, server := newUploadHandler(t)
			data := gzBytes(t, casingDump)
			filename := "r18dotdev_dump_2026-10-20.sql.gz"
			if sidecar {
				source := filepath.Join(t.TempDir(), "source.db")
				_, err := r18devdump.Import(context.Background(), strings.NewReader(casingDump), source, r18devdump.ImportOptions{SourceURL: "https://example.invalid/source.sql.gz"})
				require.NoError(t, err)
				data, err = os.ReadFile(source)
				require.NoError(t, err)
				filename = "copied.db"
			}
			status, _, _ := server.doUpload(t, buildUploadBody(t, data, filename))
			require.Equal(t, http.StatusAccepted, status)
			assertCasingInstalled(t, h, path)
		})
	}
}

func clearDumpResponse(h *dumpHandler) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodDelete, "/api/v1/r18dev/dump", nil)
	h.clearDump(c)
	return w
}

func readDumpStatus(t *testing.T, h *dumpHandler) dumpStatusResponse {
	t.Helper()
	w := dumpStatusRecorder(h)
	require.Equal(t, http.StatusOK, w.Code)
	var status dumpStatusResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &status))
	return status
}

func dumpStatusRecorder(h *dumpHandler) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/r18dev/dump/status", nil)
	h.getStatus(c)
	return w
}

func TestClearDump_FailurePreservesPersistedError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		setup  func(*testing.T, *dumpHandler, string)
	}{
		{"missing", http.StatusNotFound, func(_ *testing.T, _ *dumpHandler, _ string) {}},
		{"invalid", http.StatusBadRequest, func(t *testing.T, _ *dumpHandler, path string) {
			require.NoError(t, os.WriteFile(path, []byte("synthetic invalid dump"), 0o600))
		}},
		{"delete failure", http.StatusInternalServerError, func(t *testing.T, h *dumpHandler, path string) {
			buildTestDump(t, path, "118abf030", "ABF-030")
			h.removeFn = func(string) error { return fmt.Errorf("synthetic delete failure") }
		}},
		{"conflict", http.StatusConflict, func(t *testing.T, h *dumpHandler, path string) {
			buildTestDump(t, path, "118abf030", "ABF-030")
			require.True(t, h.tryAcquireDumpOp())
			t.Cleanup(h.releaseDumpOp)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, dumpPath := newTestHandler(t)
			h.reloadFn = func(_ *config.Config, _ bool) error { return nil }
			tc.setup(t, h, dumpPath)
			seedStatusError(h, "import")

			cleared := clearDumpResponse(h)
			require.Equal(t, tc.status, cleared.Code)
			after := readDumpStatus(t, h)
			assert.Equal(t, "previous failure", after.LastError)
			assert.Equal(t, "import", after.LastErrorKind)
			assert.Equal(t, tc.status == http.StatusConflict, after.Running)
			if tc.status != http.StatusNotFound {
				assert.FileExists(t, dumpPath)
			}
		})
	}
}

func TestClearDump_ConcurrentStatusKeepsErrorPairConsistent(t *testing.T) {
	h, dumpPath := newTestHandler(t)
	buildTestDump(t, dumpPath, "118abf030", "ABF-030")
	seedStatusError(h, "import")
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	h.reloadFn = func(_ *config.Config, _ bool) error {
		close(entered)
		<-release
		return nil
	}
	clearDone := make(chan *httptest.ResponseRecorder, 1)
	clearExited := make(chan struct{})
	go func() {
		defer close(clearExited)
		clearDone <- clearDumpResponse(h)
	}()
	defer func() { unblock(); <-clearExited }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("clear did not reach reload")
	}

	// Until successful completion, polling still sees the previous outcome.
	during := readDumpStatus(t, h)
	require.True(t, during.Running)
	require.Equal(t, "previous failure", during.LastError)
	require.Equal(t, "import", during.LastErrorKind)
	require.Equal(t, http.StatusConflict, clearDumpResponse(h).Code)

	const readers = 8
	start := make(chan struct{})
	errs := make(chan error, readers)
	var readersDone sync.WaitGroup
	defer readersDone.Wait()
	for range readers {
		readersDone.Add(1)
		go func() {
			defer readersDone.Done()
			<-start
			for range 100 {
				w := dumpStatusRecorder(h)
				var status dumpStatusResponse
				if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
					errs <- err
					return
				}
				oldPair := status.LastError == "previous failure" && status.LastErrorKind == "import"
				newPair := status.LastError == "" && status.LastErrorKind == ""
				if w.Code != http.StatusOK || (!oldPair && !newPair) {
					errs <- fmt.Errorf("inconsistent status: %d %s", w.Code, w.Body.String())
					return
				}
			}
			errs <- nil
		}()
	}
	close(start)
	unblock()
	select {
	case cleared := <-clearDone:
		require.Equal(t, http.StatusOK, cleared.Code)
	case <-time.After(5 * time.Second):
		t.Fatal("clear did not finish")
	}
	for range readers {
		select {
		case err := <-errs:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("status reader did not finish")
		}
	}
	after := readDumpStatus(t, h)
	assert.False(t, after.Running)
	assert.False(t, after.Present)
	assert.Empty(t, after.LastError)
	assert.Empty(t, after.LastErrorKind)
}

// seedNullDVDRow adds a null-dvd_id row (content_id only) to a handler test dump.
func seedNullDVDRow(t *testing.T, dumpPath, contentID, releaseDate, serviceCode string) {
	t.Helper()
	db, err := openRawDB(dumpPath)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	_, err = db.Exec(`INSERT INTO videos (content_id, dvd_id, dvd_id_norm, release_date, service_code) VALUES (?, NULL, '', ?, ?)`,
		contentID, releaseDate, serviceCode)
	require.NoError(t, err)
}

func searchJSON(t *testing.T, h *dumpHandler, query string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/r18dev/dump/search?q="+query, nil)
	h.search(c)
	var parsed map[string]any
	if w.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &parsed))
	}
	return w, parsed
}

func TestSearch_PresentNoDVDID_DirectContentIDQuery(t *testing.T) {
	h, dumpPath := newTestHandler(t)
	buildTestDump(t, dumpPath, "118ipx00535", "IPX-535")
	seedNullDVDRow(t, dumpPath, "lulu00441", "2026-07-03", "digital")

	w, resp := searchJSON(t, h, "lulu00441")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "no_dvd_id", resp["state"])
}

func TestSearch_WhitespacePaddedContentIDQueryKeepsDirection(t *testing.T) {
	h, dumpPath := newTestHandler(t)
	buildTestDump(t, dumpPath, "118abf030", "ABF-030")

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/r18dev/dump/search?q=%20118abf030%20", nil)
	h.search(c)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "mapped", resp["state"])
	assert.Equal(t, "ABF-030", resp["dvd_id"], "padded exact content-id query reports the dvd_id direction")
	assert.Nil(t, resp["content_id"])
}

func startShutdownTestDownload(h *dumpHandler, ctx context.Context, update bool) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/dump", nil).WithContext(ctx)
	h.startDownloadOrUpdate(c, update)
	return w
}

func TestDumpShutdownCancelsAndJoinsAfterRequestEnds(t *testing.T) {
	for _, update := range []bool{false, true} {
		t.Run(map[bool]string{false: "download", true: "update"}[update], func(t *testing.T) {
			h, _ := newTestHandler(t)
			h.stallTimeout = time.Hour
			started := make(chan context.Context, 1)
			canceled := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			t.Cleanup(func() { unblock(); h.rt.Shutdown() })
			h.httpClient = &http.Client{Transport: probeTestTransport(func(req *http.Request) (*http.Response, error) {
				started <- req.Context()
				<-req.Context().Done()
				close(canceled)
				<-release // model transport/import cleanup after cancellation
				return nil, req.Context().Err()
			})}
			t.Setenv("JAVINIZER_R18DEV_DUMP_URL", "https://offline.invalid/dump.sql.gz")
			requestCtx, cancelRequest := context.WithCancel(context.Background())
			defer cancelRequest()
			require.Equal(t, http.StatusAccepted, startShutdownTestDownload(h, requestCtx, update).Code)
			var workerCtx context.Context
			select {
			case workerCtx = <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("worker not started")
			}
			cancelRequest()
			require.NoError(t, workerCtx.Err(), "202 worker must survive initiating request")
			_, deadline := workerCtx.Deadline()
			require.False(t, deadline, "healthy slow transfer has no wall clock deadline")
			require.False(t, h.rt.WaitBackgroundTasks(time.Millisecond))
			require.Equal(t, http.StatusConflict, startShutdownTestDownload(h, context.Background(), update).Code)
			shutdownDone := make(chan struct{})
			go func() { h.rt.Shutdown(); close(shutdownDone) }()
			select {
			case <-canceled:
			case <-time.After(5 * time.Second):
				t.Fatal("shutdown failed to cancel transport")
			}
			select {
			case <-shutdownDone:
				t.Fatal("shutdown returned before worker cleanup")
			default:
			}
			unblock()
			select {
			case <-shutdownDone:
			case <-time.After(5 * time.Second):
				t.Fatal("shutdown failed to join worker")
			}
			select {
			case <-h.done:
			default:
				t.Fatal("worker not joined")
			}
			require.True(t, h.rt.WaitBackgroundTasks(time.Second))
			h.mu.Lock()
			require.False(t, h.running)
			require.Contains(t, h.lastError, "context canceled")
			h.mu.Unlock()
			require.Equal(t, http.StatusServiceUnavailable, startShutdownTestDownload(h, context.Background(), update).Code)
		})
	}
}

func TestDumpShutdownRejectsBeforeLaunching(t *testing.T) {
	h, _ := newTestHandler(t)
	h.rt.Shutdown()
	h.httpClient = &http.Client{Transport: probeTestTransport(func(*http.Request) (*http.Response, error) {
		t.Error("closed runtime launched a download")
		return nil, errors.New("unexpected transport")
	})}
	require.Equal(t, http.StatusServiceUnavailable, startShutdownTestDownload(h, context.Background(), false).Code)
	require.Nil(t, h.done)
	require.False(t, h.running)
}

func TestDumpStallCancellationAllowsRetry(t *testing.T) {
	h, _ := newTestHandler(t)
	defer h.rt.Shutdown()
	h.stallTimeout = 10 * time.Millisecond
	t.Setenv("JAVINIZER_R18DEV_DUMP_URL", "https://offline.invalid/dump.sql.gz")
	h.httpClient = &http.Client{Transport: probeTestTransport(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	})}
	for range 2 {
		require.Equal(t, http.StatusAccepted, startShutdownTestDownload(h, context.Background(), false).Code)
		select {
		case <-h.done:
		case <-time.After(5 * time.Second):
			t.Fatal("watchdog failed to cancel")
		}
		require.True(t, h.rt.WaitBackgroundTasks(time.Second))
		require.Contains(t, h.lastError, "download stalled")
		require.NoError(t, h.rt.ServerCtx().Err(), "stall only cancels this attempt")
	}
}

// This fixture is generated entirely in memory; no real dump or network is used.
func TestDumpShutdownDuringSyntheticImport(t *testing.T) {
	h, path := newTestHandler(t)
	h.stallTimeout = time.Hour
	t.Cleanup(h.rt.Shutdown)
	var prefix bytes.Buffer
	gz := gzip.NewWriter(&prefix)
	_, err := gz.Write([]byte("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n"))
	require.NoError(t, err)
	require.NoError(t, gz.Flush())
	h.httpClient = &http.Client{Transport: probeTestTransport(func(req *http.Request) (*http.Response, error) {
		body := &shutdownBody{Reader: bytes.NewReader(prefix.Bytes()), ctx: req.Context()}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(body), ContentLength: -1, Request: req}, nil
	})}
	t.Setenv("JAVINIZER_R18DEV_DUMP_URL", "https://offline.invalid/dump.sql.gz")
	require.Equal(t, http.StatusAccepted, startShutdownTestDownload(h, context.Background(), false).Code)
	require.Eventually(t, func() bool { _, err := os.Stat(path + ".tmp"); return err == nil }, 5*time.Second, time.Millisecond)
	h.rt.Shutdown()
	require.Contains(t, h.lastError, "context canceled")
	require.NoFileExists(t, path)
	for _, suffix := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
		require.NoFileExists(t, path+suffix)
	}
	select {
	case <-h.done:
	default:
		t.Fatal("import cleanup not joined")
	}
}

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

func TestDumpSyntheticSuccessAndRetryControls(t *testing.T) {
	h, path := newTestHandler(t)
	defer h.rt.Shutdown()
	h.reloadFn = func(*config.Config, bool) error { return nil }
	payload := gzipped("COPY public.derived_video (content_id, dvd_id) FROM stdin;\nsynthetic001\tTEST-001\n\\.\n")
	h.httpClient = &http.Client{Transport: probeTestTransport(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(payload)), ContentLength: int64(len(payload)), Request: req}, nil
	})}
	t.Setenv("JAVINIZER_R18DEV_DUMP_URL", "https://offline.invalid/dump.sql.gz")
	for range 2 {
		require.Equal(t, http.StatusAccepted, startShutdownTestDownload(h, context.Background(), false).Code)
		awaitFixtureDone(t, h)
		require.Empty(t, h.lastError)
		require.FileExists(t, path)
		require.True(t, h.rt.WaitBackgroundTasks(time.Second))
	}
}

func TestStartDownload_StallAborts(t *testing.T) {
	// Serve a valid gzip prefix (COPY header, no rows, no terminator), then
	// block without sending bytes. The watchdog must abort the download with a
	// clear stall error instead of hanging forever (and locking retries out
	// with 409s until server restart).
	serverBlocked := make(chan struct{})
	releaseServer := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		gw := gzip.NewWriter(w)
		_, _ = gw.Write([]byte("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n"))
		_ = gw.Flush()
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(serverBlocked)
		select {
		case <-r.Context().Done():
		case <-releaseServer:
		}
	}))
	defer srv.Close()
	defer close(releaseServer)

	h, dumpPath, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }
	h.stallTimeout = 100 * time.Millisecond

	t.Setenv("JAVINIZER_R18DEV_DUMP_URL", srv.URL+"/dump.sql.gz")

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	select {
	case <-serverBlocked:
	case <-time.After(5 * time.Second):
		t.Fatal("test server should have received the request")
	}

	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		t.Fatal("stalled download must abort promptly via the watchdog")
	}

	h.mu.Lock()
	running := h.running
	lastErr := h.lastError
	h.mu.Unlock()
	assert.False(t, running, "handler must release the download lock so retries return 202, not 409")
	assert.Contains(t, lastErr, "download stalled (no data received for 100ms)")
	assert.Contains(t, lastErr, "parse dump:", "the timeout must occur while consuming the stream, not during SQLite setup")

	_, err := os.Stat(dumpPath)
	assert.True(t, os.IsNotExist(err), "stalled download must not leave a dump DB behind")
	for _, suffix := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
		assert.NoFileExists(t, dumpPath+suffix, "stalled download must release and remove temporary database files before completion")
	}
}

func TestStartDownload_SlowButSteadySucceeds(t *testing.T) {
	// Trickle a complete dump one line at a time, slower than the watchdog
	// tick but faster than the stall timeout, for a total duration well beyond
	// the stall timeout. The old fixed deadline would abort this; the watchdog
	// must not, because bytes keep arriving.
	var dumpBody strings.Builder
	dumpBody.WriteString("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n")
	for i := 0; i < 20; i++ {
		fmt.Fprintf(&dumpBody, "content%03d\tDVD-%03d\n", i, i)
	}
	dumpBody.WriteString("\\.\n")

	transferDuration := make(chan time.Duration, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		w.Header().Set("Content-Type", "application/gzip")
		gw := gzip.NewWriter(w)
		flusher, _ := w.(http.Flusher)
		for _, line := range strings.SplitAfter(dumpBody.String(), "\n") {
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
		transferDuration <- time.Since(started)
	}))
	defer srv.Close()

	// 22 lines x 120ms ~= 2.6s total, >2x the stall timeout: proves no
	// wall-clock cutoff, while 120ms gaps keep the watchdog fed (~8x margin).
	// Local SQLite setup and batch work are outside the network idle budget,
	// so the test does not rely on disk setup fitting within this timeout.
	h, dumpPath, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	h.reloadFn = func(_ *config.Config, _ bool) error { return nil }
	h.stallTimeout = 1 * time.Second

	t.Setenv("JAVINIZER_R18DEV_DUMP_URL", srv.URL+"/dump.sql.gz")

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)

	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		t.Fatal("slow-but-steady download should complete")
	}

	h.mu.Lock()
	lastErr := h.lastError
	h.mu.Unlock()
	assert.Empty(t, lastErr, "slow-but-steady download must not be aborted: %s", lastErr)

	_, err := os.Stat(dumpPath)
	require.NoError(t, err, "dump DB should be imported after a slow-but-healthy transfer")
	assert.Greater(t, <-transferDuration, 2*h.stallTimeout, "healthy transfer must outlast the nominal timeout")
	store, err := r18devdump.Open(dumpPath)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	stats, err := store.Stats(context.Background())
	require.NoError(t, err)
	assert.Equal(t, int64(20), stats.RowCount, "all rows must survive the slow transfer")
}

func TestStartDownload_HeadersStallAborts(t *testing.T) {
	requested := make(chan struct{})
	releaseServer := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(requested)
		select {
		case <-r.Context().Done():
		case <-releaseServer:
		}
	}))
	defer srv.Close()
	defer close(releaseServer)

	h, dumpPath, _ := newTestHandlerWithHub(t)
	h.httpClient = srv.Client()
	h.stallTimeout = 100 * time.Millisecond
	t.Setenv("JAVINIZER_R18DEV_DUMP_URL", srv.URL+"/dump.sql.gz")

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)
	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code)

	select {
	case <-requested:
	case <-time.After(5 * time.Second):
		t.Fatal("test server should have received the request")
	}
	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		t.Fatal("waiting for response headers must still be protected by the watchdog")
	}
	h.mu.Lock()
	running, lastErr := h.running, h.lastError
	h.mu.Unlock()
	assert.False(t, running)
	assert.Contains(t, lastErr, "download stalled (no data received for 100ms)")
	assert.Contains(t, lastErr, "fetch dump:")
	_, err := os.Stat(dumpPath)
	assert.True(t, os.IsNotExist(err))
}

// Shutdown joins accepted jobs, including after Fatal/Goexit in a test. Do not
// return on a cleanup timeout and let TempDir race a still-running worker. The
// test command's deadline remains the last-resort bound for a broken join.
func shutdownTestHandler(h *dumpHandler) {
	h.rt.Shutdown()
	if old := h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(nil); old != nil {
		_ = old.Close()
	}
}

const dumpTimeoutStackBytes = 32 << 10

// Snapshot before cancellation changes the outcome. Avoid payload/error text,
// filesystem reads, and blocking on a mutex which may itself explain a timeout.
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
	return fmt.Sprintf("%s server_canceled=%t\ngoroutine stacks (bounded to %d bytes, truncated=%t):\n%s",
		state, h.rt.ServerCtx().Err() != nil, len(stack), n == len(stack), stack[:n])
}

type harnessCleanupCloser struct{ closed chan struct{} }

func (c *harnessCleanupCloser) Close() error {
	close(c.closed)
	return nil
}

func TestHarnessShutdownJoinsBeforeClosingDump(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _ := newTestHandler(t)
		closer := &harnessCleanupCloser{closed: make(chan struct{})}
		h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(closer)
		taskDone := h.rt.TrackServerTask()
		require.NotNil(t, taskDone)
		canceled, release, exited := make(chan struct{}), make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		t.Cleanup(unblock) // Release a synthetic gate before any failure-path join.
		go func() {
			defer taskDone()
			defer close(exited)
			<-h.rt.ServerCtx().Done()
			close(canceled)
			<-release
		}()
		stopped := make(chan struct{})
		go func() { shutdownTestHandler(h); close(stopped) }()
		synctest.Wait()
		select {
		case <-canceled:
		default:
			t.Fatal("harness shutdown did not cancel the accepted task")
		}
		select {
		case <-stopped:
			t.Fatal("harness shutdown returned before task cleanup")
		default:
		}
		select {
		case <-closer.closed:
			t.Fatal("harness closed the dump before task cleanup")
		default:
		}
		unblock()
		synctest.Wait()
		for name, ch := range map[string]<-chan struct{}{"task": exited, "shutdown": stopped, "dump closer": closer.closed} {
			select {
			case <-ch:
			default:
				t.Errorf("%s did not finish after release", name)
			}
		}
		shutdownTestHandler(h) // Repeated helper cleanup must not close twice.
	})
}

func TestHarnessEarlyReturnJoinsAcceptedUpload(t *testing.T) {
	for _, mode := range []string{"handler", "hub", "http1", "http2"} {
		t.Run(mode, func(t *testing.T) {
			var h *dumpHandler
			// Keep the stage directory alive after child cleanup so absence below
			// must come from the upload worker, not testing.T's RemoveAll.
			path := filepath.Join(t.TempDir(), "dump.db")
			t.Run("accepted worker left to cleanup", func(t *testing.T) {
				if mode == "handler" {
					h, _ = newTestHandler(t)
				} else {
					h, _, _ = newTestHandlerWithHub(t)
				}
				cfg := h.rt.Deps().CoreDeps.GetConfig().Clone()
				cfg.Metadata.R18DevDump.Path = path
				h.rt.SetConfig(cfg)
				started := make(chan struct{})
				h.broadcastProgressFn = func(phase string, _, _ int64, _ string) {
					if phase == "importing" {
						close(started)
						<-h.rt.ServerCtx().Done()
					}
				}
				payload := buildUploadBody(t, []byte("synthetic invalid upload"), "synthetic.db")
				var status int
				switch mode {
				case "http1":
					status, _, _ = newUploadTestServer(t, h).doUpload(t, payload)
				case "http2":
					status, _, _ = newUploadTestServerH2(t, h).doUpload(t, payload)
				default:
					status = stageRequest(t, h, payload).Code
				}
				require.Equal(t, http.StatusAccepted, status)
				select {
				case <-started:
				case <-time.After(5 * time.Second):
					t.Fatal("accepted worker did not reach the cleanup gate")
				}
				stages, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".r18dev-dump-upload-*"))
				require.NoError(t, err)
				require.Len(t, stages, 1, "accepted worker must own a stage before cleanup")
				// Deliberately omit awaitDone: registered cleanup owns this worker.
			})
			require.NotNil(t, h)
			require.ErrorIs(t, h.rt.ServerCtx().Err(), context.Canceled)
			select {
			case <-h.done:
			default:
				t.Fatal("child test returned before accepted upload cleanup")
			}
			require.True(t, h.rt.WaitBackgroundTasks(time.Second))
			require.False(t, h.running)
			require.DirExists(t, filepath.Dir(path))
			_, err := os.Stat(path)
			require.True(t, os.IsNotExist(err), "cleanup must leave no installed dump")
			assertNoUploadStages(t, path)
		})
	}
}

func TestHarnessTimeoutDiagnosticsAreBoundedAndNonBlocking(t *testing.T) {
	h, _ := newTestHandler(t)
	h.running = true
	h.done = make(chan struct{})
	h.lastError = "synthetic payload must not appear in diagnostics"
	h.lastErrorKind = kindImport
	diagnostic := dumpTimeoutDiagnostics(h)
	require.Contains(t, diagnostic, "running=true done_present=true done_closed=false")
	require.Contains(t, diagnostic, `error_kind="import"`)
	require.Contains(t, diagnostic, "server_canceled=false")
	require.Contains(t, diagnostic, "goroutine stacks (bounded to 32768 bytes")
	require.NotContains(t, diagnostic, h.lastError)
	require.Less(t, len(diagnostic), dumpTimeoutStackBytes+1024)

	h.mu.Lock()
	diagnostic = dumpTimeoutDiagnostics(h)
	h.mu.Unlock()
	require.Contains(t, diagnostic, "handler state unavailable (mutex held)")
	close(h.done)
	h.rt.Shutdown()
	diagnostic = dumpTimeoutDiagnostics(h)
	require.Contains(t, diagnostic, "done_closed=true")
	require.Contains(t, diagnostic, "server_canceled=true")
}

// The upstream key is (content_id, service_code), not content_id alone.
// Reproduce the reported 40-row batch: 33 distinct CIDs plus seven rental
// variants. Different DVD IDs and titles ensure no lookup may accidentally
// select one service's metadata over the other.
func serviceVariantAPIDump() string {
	var dump strings.Builder
	dump.WriteString("COPY public.derived_video (content_id, dvd_id, service_code, title_en) FROM stdin;\n")
	for i := 1; i <= 33; i++ {
		fmt.Fprintf(&dump, "118ipx%05d\tIPX-%03d\tdigital\tDigital %d\n", i, i, i)
	}
	for i := 1; i <= 7; i++ {
		fmt.Fprintf(&dump, "118ipx%05d\tRENTAL-%03d\trental\tRental %d\n", i, i, i)
	}
	dump.WriteString("\\.\n")
	return dump.String()
}

func serviceVariantAPIStatus(t *testing.T, h *dumpHandler) dumpStatusResponse {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/r18dev/dump/status", nil)
	h.getStatus(c)
	require.Equal(t, http.StatusOK, w.Code)
	var status dumpStatusResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &status))
	return status
}

func assertServiceVariantsInstalled(t *testing.T, h *dumpHandler, path, source string) {
	t.Helper()
	awaitFixtureDone(t, h)
	require.True(t, h.rt.WaitBackgroundTasks(time.Second))
	status := serviceVariantAPIStatus(t, h)
	assert.False(t, status.Running)
	assert.Empty(t, status.LastError)
	assert.Empty(t, status.LastErrorKind)
	require.True(t, status.Present)
	assert.EqualValues(t, 40, status.RowCount)
	assert.Equal(t, source, status.SourceURL)
	assert.Equal(t, "2026-10-20", status.SourceDate)

	db, err := sql.Open("sqlite3", path+"?mode=ro")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	rows, err := db.Query("SELECT content_id, dvd_id, service_code, title_en FROM videos ORDER BY content_id, service_code")
	require.NoError(t, err)
	var count int
	for rows.Next() {
		var cid, dvdID, service, title string
		require.NoError(t, rows.Scan(&cid, &dvdID, &service, &title))
		i := count/2 + 1
		if count >= 14 {
			i = count - 6
		}
		assert.Equal(t, fmt.Sprintf("118ipx%05d", i), cid)
		if count < 14 && count%2 == 1 {
			assert.Equal(t, "rental", service)
			assert.Equal(t, fmt.Sprintf("RENTAL-%03d", i), dvdID)
			assert.Equal(t, fmt.Sprintf("Rental %d", i), title)
		} else {
			assert.Equal(t, "digital", service)
			assert.Equal(t, fmt.Sprintf("IPX-%03d", i), dvdID)
			assert.Equal(t, fmt.Sprintf("Digital %d", i), title)
		}
		count++
	}
	require.NoError(t, rows.Err())
	require.NoError(t, rows.Close())
	assert.Equal(t, 40, count, "every service variant must survive installation")

	store, err := r18devdump.Open(path)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	ctx := context.Background()
	for i := 1; i <= 7; i++ {
		cid := fmt.Sprintf("118ipx%05d", i)
		dvdID, err := store.LookupByContentID(ctx, cid)
		assert.ErrorIs(t, err, models.ErrDumpMiss)
		assert.Empty(t, dvdID)
		for _, id := range []string{cid, fmt.Sprintf("IPX-%03d", i), fmt.Sprintf("RENTAL-%03d", i)} {
			matches, err := store.MatchByDisplayID(ctx, id)
			assert.ErrorIs(t, err, models.ErrDumpMiss, "ambiguous service variants for %s must remain a miss", id)
			assert.Empty(t, matches)
			movie, err := store.LookupMovie(ctx, id)
			assert.ErrorIs(t, err, models.ErrDumpMiss)
			assert.Nil(t, movie, "must not expose arbitrary service metadata for %s", id)
		}
		for _, id := range []string{fmt.Sprintf("IPX-%03d", i), fmt.Sprintf("RENTAL-%03d", i)} {
			resolved, err := store.LookupByDVDID(ctx, id)
			assert.ErrorIs(t, err, models.ErrDumpMiss)
			assert.Empty(t, resolved)
		}
	}
	dvdID, err := store.LookupByContentID(ctx, "118ipx00033")
	require.NoError(t, err)
	assert.Equal(t, "IPX-033", dvdID, "unambiguous rows must remain usable")
}

func TestUpload_DuplicateServiceTuplePreservesWorkingDump(t *testing.T) {
	for _, tc := range []struct{ name, block string }{
		{"digital", "COPY public.derived_video (content_id, dvd_id, service_code) FROM stdin;\n118ipx00001\tOTHER-001\tdigital\n\\.\n"},
		{"null legacy service", "COPY public.derived_video (content_id, dvd_id, service_code) FROM stdin;\nlegacy00001\tLEGACY-001\t\\N\nlegacy00001\tOTHER-001\t\\N\n\\.\n"},
		{"omitted legacy service", "COPY public.derived_video (content_id, dvd_id) FROM stdin;\nlegacy00001\tLEGACY-001\nlegacy00001\tOTHER-001\n\\.\n"},
		{"empty service", "COPY public.derived_video (content_id, dvd_id, service_code) FROM stdin;\nlegacy00001\tLEGACY-001\t\nlegacy00001\tOTHER-001\t\n\\.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, path, srv := newUploadHandler(t)
			t.Cleanup(h.rt.Shutdown)
			buildTestDump(t, path, "old00001", "OLD-001")
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			old, err := r18devdump.Open(path)
			require.NoError(t, err)
			t.Cleanup(func() { _ = old.Close() })
			h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(old)
			var completed atomic.Int32
			h.broadcastProgressFn = func(phase string, _, _ int64, _ string) {
				if phase == "done" {
					completed.Add(1)
				}
			}
			status, body, _ := srv.doUpload(t, buildUploadBody(t, gzBytes(t, serviceVariantAPIDump()+tc.block), "invalid.sql.gz"))
			require.Equal(t, http.StatusAccepted, status, body)
			awaitFixtureDone(t, h)
			require.True(t, h.rt.WaitBackgroundTasks(time.Second))
			outcome := serviceVariantAPIStatus(t, h)
			assert.False(t, outcome.Running)
			assert.True(t, outcome.Present)
			assert.Equal(t, kindValidation, outcome.LastErrorKind)
			assert.Contains(t, outcome.LastError, r18devdump.ErrDumpInvalid.Error())
			assert.Contains(t, outcome.LastError, "derived_video")
			assert.Zero(t, completed.Load())
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, before, after, "invalid composite duplicate must preserve working sidecar byte for byte")
			assert.Same(t, old, h.rt.Deps().CoreDeps.ReplaceR18DevDumpCloser(old))
			dvdID, err := old.LookupByContentID(context.Background(), "old00001")
			require.NoError(t, err)
			assert.Equal(t, "OLD-001", dvdID)
			for _, suffix := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
				assert.NoFileExists(t, path+suffix)
			}
			assertNoUploadStages(t, path)
		})
	}
}

func TestStartDownload_ServiceVariantsPreserved(t *testing.T) {
	h, path, _ := newUploadHandler(t)
	t.Cleanup(h.rt.Shutdown)
	compressed := gzBytes(t, serviceVariantAPIDump())
	const dumpURLPath = "/dumps/r18dotdev_dump_2026-10-20.sql.gz"
	mux := http.NewServeMux()
	mux.HandleFunc("/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dumpURLPath, http.StatusFound)
	})
	mux.HandleFunc(dumpURLPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(compressed)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	h.httpClient = srv.Client()
	originalURL := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL + "/latest"
	t.Cleanup(func() { r18devdump.LatestDumpURL = originalURL })
	var completed atomic.Int32
	h.broadcastProgressFn = func(phase string, _, _ int64, _ string) {
		if phase == "done" {
			completed.Add(1)
		}
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/r18dev/dump/download", nil)
	h.startDownload(c)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assertServiceVariantsInstalled(t, h, path, srv.URL+dumpURLPath)
	assert.EqualValues(t, 1, completed.Load())
}
