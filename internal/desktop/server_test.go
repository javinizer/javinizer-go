package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apicore "github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

func newTestConfig(tmpDir string, port int, dsn string) *config.Config {
	cfg := config.DefaultConfig([]string{"r18dev"}, nil)
	cfg.Database.DSN, cfg.Database.Type = dsn, "sqlite"
	cfg.Server.Host, cfg.Server.Port = "localhost", port
	cfg.System.TempDir, cfg.System.VersionCheckEnabled = tmpDir, false
	return cfg
}

func writeMinimalConfig(t *testing.T, port int, dsn string) string {
	t.Helper()
	tmpDir := t.TempDir()
	p := filepath.Join(tmpDir, "config.yaml")
	content := fmt.Sprintf("config_version: 3\ndatabase:\n  dsn: %q\n  type: sqlite\nserver:\n  host: localhost\n  port: %d\nsystem:\n  temp_dir: %q\n", dsn, port, tmpDir)
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
	return p
}

func writeTestConfig(t *testing.T, port int, dsn string) string {
	t.Helper()
	p := writeMinimalConfig(t, port, dsn)
	cfg, err := config.Load(p)
	require.NoError(t, err)
	cfg.System.VersionCheckEnabled = false
	require.NoError(t, config.Save(cfg, p))
	return p
}

func waitDone(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("Done() did not close within 5s")
	}
}

func TestServerInstance_UnitAndLifecycle(t *testing.T) {
	inst := &ServerInstance{}
	assert.NoError(t, inst.Shutdown())
	assert.Nil(t, inst.Deps())
	deps := &apicore.APIDeps{}
	inst.deps = deps
	assert.Same(t, deps, inst.Deps())

	if testing.Short() {
		t.Skip("skipping integration tests in short mode")
	}

	t.Run("BaseURL Done and idempotent Shutdown", func(t *testing.T) {
		t.Setenv("JAVINIZER_DB", ":memory:")
		inst, err := StartServer(context.Background(), writeMinimalConfig(t, 8080, ":memory:"))
		require.NoError(t, err)
		u, err := url.Parse(inst.BaseURL())
		require.NoError(t, err)
		assert.Equal(t, "127.0.0.1", u.Hostname())
		assert.NotContains(t, []string{"", "0"}, u.Port())
		select {
		case <-inst.Done():
			t.Fatal("Done() closed before Shutdown")
		default:
		}
		require.NoError(t, inst.Shutdown())
		require.NoError(t, inst.Shutdown())
		assert.Nil(t, inst.Deps())
		waitDone(t, inst.Done())
	})

	t.Run("missing config creates defaults", func(t *testing.T) {
		t.Setenv("JAVINIZER_DB", ":memory:")
		inst, err := StartServer(context.Background(), filepath.Join(t.TempDir(), "nonexistent", "config.yaml"))
		require.NoError(t, err)
		defer func() { _ = inst.Shutdown() }()
		assert.NotEmpty(t, inst.BaseURL())
	})

	t.Run("context cancel triggers shutdown", func(t *testing.T) {
		t.Setenv("JAVINIZER_DB", ":memory:")
		ctx, cancel := context.WithCancel(context.Background())
		inst, err := StartServer(ctx, writeMinimalConfig(t, 8080, ":memory:"))
		require.NoError(t, err)
		cancel()
		waitDone(t, inst.Done())
	})

	t.Run("external listener close triggers Serve error", func(t *testing.T) {
		t.Setenv("JAVINIZER_DB", ":memory:")
		inst, err := StartServer(context.Background(), writeMinimalConfig(t, 8080, ":memory:"))
		require.NoError(t, err)
		defer func() { _ = inst.Shutdown() }()
		_ = inst.listener.Close()
		waitDone(t, inst.Done())
	})
}

func TestStartServer_ErrorPaths(t *testing.T) {
	t.Run("invalid YAML", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(p, []byte("::: bad yaml [[[\n  : x"), 0o644))
		_, err := StartServer(context.Background(), p)
		require.Error(t, err)
	})

	t.Run("listen and prepare failures", func(t *testing.T) {
		origListen, origLoad := listenFn, loadConfigFn
		t.Cleanup(func() { listenFn, loadConfigFn = origListen, origLoad })

		listenFn = func(context.Context, int) (net.Listener, error) { return nil, errors.New("listen fail") }
		loadConfigFn = func(string) (*config.Config, error) { return &config.Config{}, nil }
		_, err := StartServer(context.Background(), filepath.Join(t.TempDir(), "unused.yaml"))
		require.Error(t, err)

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = ln.Close() }()
		listenFn = func(context.Context, int) (net.Listener, error) { return ln, nil }
		loadConfigFn = func(string) (*config.Config, error) {
			return &config.Config{ConfigVersion: config.CurrentConfigVersion + 1}, nil
		}
		_, err = StartServer(context.Background(), filepath.Join(t.TempDir(), "unused.yaml"))
		require.Error(t, err)
	})

	if testing.Short() {
		return
	}

	t.Run("corrupt credentials and invalid DB path", func(t *testing.T) {
		t.Setenv("JAVINIZER_DB", ":memory:")
		configPath := writeTestConfig(t, 8080, ":memory:")
		require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(configPath), "auth.credentials.json"), []byte("::: bad json"), 0o600))
		_, err := StartServer(context.Background(), configPath)
		require.Error(t, err)

		t.Setenv("JAVINIZER_DB", "")
		blocker, err := os.CreateTemp(t.TempDir(), "blocker")
		require.NoError(t, err)
		defer func() { _ = blocker.Close() }()
		_, err = StartServer(context.Background(), writeTestConfig(t, 8080, filepath.Join(blocker.Name(), "sub", "javinizer.db")))
		require.Error(t, err)
	})
}

func TestStartServer_PortSelectionAndTimeouts(t *testing.T) {
	t.Run("reuses configured port when available", func(t *testing.T) {
		origListen, origLoad := listenFn, loadConfigFn
		t.Cleanup(func() { listenFn, loadConfigFn = origListen, origLoad })
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = ln.Close() }()
		requestedPort := 0
		listenFn = func(_ context.Context, port int) (net.Listener, error) { requestedPort = port; return ln, nil }
		loadConfigFn = func(string) (*config.Config, error) { return newTestConfig(t.TempDir(), 9090, ":memory:"), nil }
		inst, err := StartServer(context.Background(), filepath.Join(t.TempDir(), "config.yaml"))
		require.NoError(t, err)
		defer func() { _ = inst.Shutdown() }()
		assert.Equal(t, 9090, requestedPort)
	})

	t.Run("fallback preserves disk config and sets timeouts", func(t *testing.T) {
		origListen := listenFn
		t.Cleanup(func() { listenFn = origListen })
		tmpDir := t.TempDir()
		diskDB := filepath.Join(tmpDir, "disk.db")
		configPath := filepath.Join(tmpDir, "config.yaml")
		cfg := newTestConfig(tmpDir, 19090, diskDB)
		cfg.Logging.Level = "info"
		require.NoError(t, config.Save(cfg, configPath))

		t.Setenv("JAVINIZER_DB", ":memory:")
		t.Setenv("LOG_LEVEL", "debug")

		fallbackLn, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = fallbackLn.Close() }()
		calls := 0
		listenFn = func(_ context.Context, port int) (net.Listener, error) {
			calls++
			if port == 19090 {
				return nil, errors.New("port busy")
			}
			return fallbackLn, nil
		}

		inst, err := StartServer(context.Background(), configPath)
		require.NoError(t, err)
		defer func() { _ = inst.Shutdown() }()

		assert.GreaterOrEqual(t, calls, 2)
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
	})
}

func TestStartServerContinuesAfterPortPersistenceFailure(t *testing.T) {
	configPath := writeTestConfig(t, 0, ":memory:")
	t.Setenv("JAVINIZER_DB", ":memory:")

	logPath := filepath.Join(t.TempDir(), "server.log")
	logFile, err := os.Create(logPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = logFile.Close() })
	t.Cleanup(logging.SetOutput(logFile))

	origListen := listenFn
	t.Cleanup(func() { listenFn = origListen })
	savedPath, markerPath := configPath+".saved", filepath.Join(configPath, "keep.txt")
	var original []byte
	listenCalls := 0
	listenFn = func(ctx context.Context, port int) (net.Listener, error) {
		listenCalls++
		require.Zero(t, port)
		ln, err := origListen(ctx, port)
		if err != nil {
			return nil, err
		}
		t.Cleanup(func() { _ = ln.Close() })
		original = readFile(t, configPath)
		require.NoError(t, os.Rename(configPath, savedPath))
		require.NoError(t, os.Mkdir(configPath, 0o700))
		require.NoError(t, os.WriteFile(markerPath, []byte("preserve this directory"), 0o600))
		return ln, nil
	}

	inst, err := StartServer(t.Context(), configPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = inst.Shutdown() })
	require.Equal(t, 1, listenCalls)
	port := inst.listener.Addr().(*net.TCPAddr).Port
	require.Positive(t, port)
	require.Equal(t, fmt.Sprintf("http://127.0.0.1:%d", port), inst.BaseURL())
	require.Equal(t, port, inst.Deps().CoreDeps.GetConfig().Server.Port)

	client := &http.Client{Timeout: 5 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	resp, err := client.Get(inst.BaseURL() + "/health")
	require.NoError(t, err)
	var health struct {
		Status string `json:"status"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&health))
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "ok", health.Status)
	require.NoError(t, inst.Shutdown())
	require.Nil(t, inst.Deps())
	waitDone(t, inst.Done())

	logged := string(readFile(t, logPath))
	require.Contains(t, logged, fmt.Sprintf("desktop: failed to persist port %d to config", port))
	require.Contains(t, logged, "failed to read config file")
	require.Equal(t, original, readFile(t, savedPath))
	require.Equal(t, "preserve this directory", string(readFile(t, markerPath)))
	temps, err := filepath.Glob(filepath.Join(filepath.Dir(configPath), ".config.yaml.tmp-*"))
	require.NoError(t, err)
	require.Empty(t, temps)
	_, err = os.Stat(configPath + ".lock")
	require.ErrorIs(t, err, os.ErrNotExist)

	require.NoError(t, os.Remove(markerPath))
	require.NoError(t, os.Remove(configPath))
	require.NoError(t, os.Rename(savedPath, configPath))
	listenFn = origListen
	recovered, err := StartServer(t.Context(), configPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = recovered.Shutdown() })
	persisted, err := config.Load(configPath)
	require.NoError(t, err)
	require.Equal(t, recovered.listener.Addr().(*net.TCPAddr).Port, persisted.Server.Port)
	require.NoError(t, recovered.Shutdown())
}

type shutdownErrorListener struct {
	net.Listener
	err error
}

func (l *shutdownErrorListener) Close() error { _ = l.Listener.Close(); return l.err }

type shutdownCountingScraper struct {
	models.Scraper
	closes atomic.Int32
}

func (s *shutdownCountingScraper) Name() string { return "shutdown-contract" }
func (s *shutdownCountingScraper) Close() error { s.closes.Add(1); return nil }

func TestServerShutdownListenerFailureCancelsRuntimeButRetainsDependencies(t *testing.T) {
	configPath := writeTestConfig(t, 8080, ":memory:")
	t.Setenv("JAVINIZER_DB", ":memory:")

	want := errors.New("listener cleanup failed")
	origListen := listenFn
	t.Cleanup(func() { listenFn = origListen })
	listenFn = func(ctx context.Context, _ int) (net.Listener, error) {
		ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		return &shutdownErrorListener{Listener: ln, err: want}, nil
	}
	inst, err := StartServer(context.Background(), configPath)
	require.NoError(t, err)
	deps, rt := inst.Deps(), inst.rt
	t.Cleanup(func() { _ = inst.Shutdown(); _ = deps.CoreDeps.Close() })
	scraper := &shutdownCountingScraper{}
	deps.CoreDeps.GetRegistry().RegisterInstance(scraper)
	runtimeCtx := rt.ServerCtx()

	resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(inst.BaseURL() + "/api/v1/health")
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	require.ErrorIs(t, inst.Shutdown(), want)
	require.ErrorIs(t, runtimeCtx.Err(), context.Canceled)
	require.Same(t, deps, inst.Deps())
	require.Zero(t, scraper.closes.Load())
	require.ErrorIs(t, inst.Shutdown(), want)
	require.Zero(t, scraper.closes.Load())
	waitDone(t, inst.Done())
	require.NoError(t, deps.CoreDeps.Close())
	require.EqualValues(t, 1, scraper.closes.Load())
}
