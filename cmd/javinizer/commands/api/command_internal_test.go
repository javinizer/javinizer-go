package api

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	apicore "github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func init() { scraper.RegisterAll(scraperutil.NewScraperRegistry()) }

func lifecycleConfig(t *testing.T) (string, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	path, cfg := testutil.CreateTestConfig(t, func(c *config.Config) {
		c.Database.DSN, c.System.TempDir, c.System.VersionCheckEnabled, c.Logging.Output = filepath.Join(dir, "database.sqlite"), filepath.Join(dir, "temp"), false, "stdout"
		c.Server.Host, c.Server.Port = "127.0.0.1", 0
	})
	t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
	t.Setenv("JAVINIZER_TEMP_DIR", cfg.System.TempDir)
	t.Setenv("JAVINIZER_E2E_AUTH", "false")
	return path, cfg
}

func occupyPort(t *testing.T) (net.Listener, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	return ln, ln.Addr().(*net.TCPAddr).Port
}

func TestRun_E2EAuthRateLimitDisabled(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	tmpDir := t.TempDir()
	cfgPath, _ := testutil.CreateTestConfig(t, func(c *config.Config) {
		c.Database.DSN, c.Server.Host, c.Server.Port, c.System.TempDir = ":memory:", "localhost", 8080, tmpDir
	})
	t.Setenv("JAVINIZER_E2E_AUTH", "true")
	deps, _, err := Run(NewCommand(), cfgPath, "", 0)
	require.True(t, err == nil && deps != nil)
	defer func() { _ = deps.CoreDeps.DB.Close() }()
}

func TestAPIRun_ErrorsAndCanceledLifetime(t *testing.T) {
	t.Run("nil command context and bind error", func(t *testing.T) {
		tmpDir := t.TempDir()
		_, port := occupyPort(t)
		cfgPath, _ := testutil.CreateTestConfig(t, func(c *config.Config) {
			c.Database.DSN, c.System.TempDir, c.System.VersionCheckEnabled, c.Server.Host, c.Server.Port = ":memory:", tmpDir, false, "127.0.0.1", port
		})
		require.Error(t, run(&cobra.Command{Use: "web"}, cfgPath, "127.0.0.1", port))
	})
	t.Run("initialization failure", func(t *testing.T) {
		cmd := NewCommand()
		cmd.Flags().String("config", testutil.InvalidConfigPath(t), "")
		cmd.SetArgs(nil)
		require.ErrorContains(t, cmd.ExecuteContext(context.Background()), "failed to initialize API dependencies: failed to load config:")
	})
	t.Run("malformed auth state", func(t *testing.T) {
		path, _ := lifecycleConfig(t)
		require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(path), "auth.credentials.json"), []byte("{}"), 0o600))
		deps, rt, err := Run(NewCommand(), path, "", 0)
		require.True(t, deps == nil && rt == nil)
		require.EqualError(t, err, "failed to initialize authentication: invalid auth credential file: username is required")
	})
	t.Run("bootstrap failure", func(t *testing.T) {
		path, cfg := lifecycleConfig(t)
		blocker := filepath.Join(filepath.Dir(path), "not-a-directory")
		require.NoError(t, os.WriteFile(blocker, []byte("fixture"), 0o600))
		t.Setenv("JAVINIZER_DB", filepath.Join(blocker, "database.sqlite"))
		deps, rt, err := Run(NewCommand(), path, "", 0)
		require.True(t, deps == nil && rt == nil)
		require.ErrorContains(t, err, "failed to create database directory:")
		var pathErr *os.PathError
		require.True(t, errors.As(err, &pathErr) && pathErr.Path == blocker)
		_, err = os.Stat(cfg.Database.DSN)
		require.ErrorIs(t, err, os.ErrNotExist)
	})
	t.Run("canceled lifetime returns cleanly", func(t *testing.T) {
		path, _ := lifecycleConfig(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		cmd := NewCommand()
		cmd.SetContext(ctx)
		require.NoError(t, run(cmd, path, "", 0))
	})
	t.Run("reports listen failure", func(t *testing.T) {
		path, _ := lifecycleConfig(t)
		ln, port := occupyPort(t)
		cmd := NewCommand()
		cmd.SetContext(context.Background())
		err := run(cmd, path, "127.0.0.1", port)
		require.ErrorContains(t, err, "failed to start server: listen tcp")
		var opErr *net.OpError
		require.True(t, errors.As(err, &opErr) && opErr.Op == "listen" && opErr.Addr.String() == ln.Addr().String())
	})
}

func TestWebCommandReportsShutdownDeadline(t *testing.T) {
	if testing.Short() {
		t.Skip("exercises the production 10-second graceful shutdown deadline")
	}
	path, _ := lifecycleConfig(t)
	t.Setenv("JAVINIZER_SETUP_SECRET", "fixture-bootstrap-secret")
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr, port := reserved.Addr().String(), reserved.Addr().(*net.TCPAddr).Port
	require.NoError(t, reserved.Close())
	ctx, cancel := context.WithCancel(context.Background())
	cmd := NewCommand()
	cmd.SetContext(ctx)
	result := make(chan error, 1)
	go func() { result <- run(cmd, path, "127.0.0.1", port) }()
	var conn net.Conn
	returned := false
	t.Cleanup(func() {
		cancel()
		if conn != nil {
			_ = conn.Close()
		}
		if !returned {
			select {
			case <-result:
			case <-time.After(15 * time.Second):
				t.Error("API command did not terminate during cleanup")
			}
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if conn, err = net.DialTimeout("tcp", addr, 100*time.Millisecond); err == nil {
			break
		}
		select {
		case runErr := <-result:
			returned = true
			t.Fatalf("server stopped before accepting requests: %v", runErr)
		default:
		}
		time.Sleep(10 * time.Millisecond)
	}
	require.NoError(t, err, "server must become available before the bounded startup deadline")
	require.NoError(t, conn.SetDeadline(time.Now().Add(20*time.Second)))
	_, err = fmt.Fprintf(conn, "POST /api/v1/auth/setup HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: 1048576\r\nExpect: 100-continue\r\nX-Setup-Secret: fixture-bootstrap-secret\r\nConnection: close\r\n\r\n", addr)
	require.NoError(t, err)
	reader := bufio.NewReader(conn)
	interim, err := http.ReadResponse(reader, nil)
	require.True(t, err == nil && interim.StatusCode == http.StatusContinue)
	require.NoError(t, interim.Body.Close())
	cancel()
	select {
	case err = <-result:
		returned = true
	case <-time.After(15 * time.Second):
		t.Fatal("shutdown did not observe its 10-second deadline")
	}
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.EqualError(t, err, "failed to shut down server: context deadline exceeded")
	tcp, ok := conn.(*net.TCPConn)
	require.True(t, ok)
	require.NoError(t, tcp.CloseWrite())
	resp, err := http.ReadResponse(reader, nil)
	require.True(t, err == nil && resp.StatusCode == http.StatusBadRequest)
	require.NoError(t, resp.Body.Close())
}

func TestCloseServerRuntimeRetainsDependenciesUntilDrain(t *testing.T) {
	for _, tc := range []struct {
		name, warning string
		drained       bool
		wait          time.Duration
	}{
		{name: "HTTP not drained"},
		{name: "background drain timed out", drained: true, wait: 10 * time.Second, warning: "API cleanup failed: background tasks did not drain; dependencies remain open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			defer logging.SetOutput(&output)()
			synctest.Test(t, func(t *testing.T) {
				db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:"})
				require.NoError(t, err)
				t.Cleanup(func() { require.NoError(t, db.Close()) })
				sqlDB, err := db.DB.DB()
				require.NoError(t, err)
				rt := apicore.NewAPIRuntime(&apicore.APIDeps{CoreDeps: &commandutil.CoreDeps{DB: db}})
				rt.EnsureRuntime()
				complete := sync.OnceFunc(rt.TrackBackgroundTask())
				defer complete()
				started := time.Now()
				closeServerRuntime(rt, tc.drained)
				require.True(t, time.Since(started) == tc.wait && errors.Is(rt.ServerCtx().Err(), context.Canceled))
				if tc.warning == "" {
					require.Empty(t, output.String())
				} else {
					require.Contains(t, output.String(), tc.warning)
				}
				require.NoError(t, sqlDB.Ping(), "tracked work can still use SQLite")
				complete()
				output.Reset()
				closeServerRuntime(rt, true)
				require.Empty(t, output.String())
				require.ErrorContains(t, sqlDB.Ping(), "database is closed")
			})
		})
	}
}
