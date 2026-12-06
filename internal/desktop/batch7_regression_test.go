package desktop

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
)

func TestReverseProxy_RewritesValidatedDesktopWebviewOrigin(t *testing.T) {
	var seenOrigin, seenHost string
	var seenOrigins []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHost = r.Host
		seenOrigin = r.Header.Get("Origin")
		seenOrigins = append([]string(nil), r.Header.Values("Origin")...)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	handler := newReverseProxyHandler(upstream.URL, nil)

	rewrittenOrigins := []string{
		"wails://wails",
		"wails://wails.localhost:34115",
		"http://wails.localhost",
		"https://wails.localhost:34115",
		"http://localhost:5174",
		"http://127.0.0.1:8765",
		"http://[::1]:8765",
	}
	for _, origin := range rewrittenOrigins {
		t.Run("rewrites_"+origin, func(t *testing.T) {
			seenOrigin, seenHost, seenOrigins = "", "", nil
			req := httptest.NewRequest(http.MethodPost, "/api/v1/actress-name-sync/sync", nil)
			req.Header.Set("Origin", origin)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, upstream.URL, seenOrigin)
			assert.Equal(t, upstream.Listener.Addr().String(), seenHost)
		})
	}

	untouchedOrigins := []string{
		"https://evil.example",
		"ftp://localhost:8765",
		"http://localhost/path",
		"http://user@localhost:8765",
		"http://localhost?q=1",
		"http://localhost#frag",
		"not-a-valid-origin",
		"://bad",
	}
	for _, origin := range untouchedOrigins {
		t.Run("preserves_"+origin, func(t *testing.T) {
			seenOrigin, seenHost, seenOrigins = "", "", nil
			req := httptest.NewRequest(http.MethodPost, "/api/v1/actress-name-sync/sync", nil)
			req.Header.Set("Origin", origin)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, origin, seenOrigin)
		})
	}

	t.Run("does not rewrite multiple Origin headers", func(t *testing.T) {
		seenOrigin, seenHost, seenOrigins = "", "", nil
		req := httptest.NewRequest(http.MethodPost, "/api/v1/actress-name-sync/sync", nil)
		req.Header.Add("Origin", "wails://wails")
		req.Header.Add("Origin", "https://evil.example")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, []string{"wails://wails", "https://evil.example"}, seenOrigins)
	})
}

func TestStartServer_NoReadWriteTimeoutsAndPreservesDiskConfigOnPortFallback(t *testing.T) {
	origListen := listenFn
	t.Cleanup(func() { listenFn = origListen })

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	diskDB := filepath.Join(tmpDir, "disk.db")
	initialCfg := config.DefaultConfig([]string{"r18dev"}, nil)
	initialCfg.Server.Host = "localhost"
	initialCfg.Server.Port = 19090
	initialCfg.Database.DSN = diskDB
	initialCfg.Logging.Level = "info"
	initialCfg.System.TempDir = tmpDir
	initialCfg.System.VersionCheckEnabled = false
	require.NoError(t, config.Save(initialCfg, configPath))

	t.Setenv("JAVINIZER_DB", ":memory:")
	t.Setenv("LOG_LEVEL", "debug")

	fallbackLn, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = fallbackLn.Close() }()

	listenFn = func(ctx context.Context, port int) (net.Listener, error) {
		if port == 19090 {
			return nil, errors.New("port busy")
		}
		return fallbackLn, nil
	}

	inst, err := StartServer(context.Background(), configPath)
	require.NoError(t, err)
	defer func() { _ = inst.Shutdown() }()

	assert.Zero(t, inst.srv.ReadTimeout)
	assert.Zero(t, inst.srv.WriteTimeout)
	assert.Equal(t, 10*time.Second, inst.srv.ReadHeaderTimeout)
	assert.Equal(t, 120*time.Second, inst.srv.IdleTimeout)

	persisted, err := config.Load(configPath)
	require.NoError(t, err)
	assert.Equal(t, fallbackLn.Addr().(*net.TCPAddr).Port, persisted.Server.Port)
	assert.Equal(t, "localhost", persisted.Server.Host)
	assert.Equal(t, diskDB, persisted.Database.DSN)
	assert.Equal(t, "info", persisted.Logging.Level)
}
