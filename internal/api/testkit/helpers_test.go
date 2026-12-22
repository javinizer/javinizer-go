package testkit

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
)

func TestMockScrapersAndRepos(t *testing.T) {
	s := NewMockScraperWithResults("mock", true, &models.ScraperResult{Title: "Test Movie", Source: "mock"}, nil)
	assert.Equal(t, "mock", s.Name())
	assert.True(t, s.IsEnabled())
	sr, err := s.Search(context.Background(), "TEST-001")
	require.NoError(t, err)
	assert.Equal(t, "TEST-001", sr.ID)
	assert.Equal(t, "Test Movie", sr.Title)
	u, err := s.GetURL(context.Background(), "TEST-001")
	assert.NoError(t, err)
	assert.Empty(t, u)
	assert.NotNil(t, s.Config())
	assert.NoError(t, s.Close())

	_, err = NewMockScraperWithResults("err", true, nil, assert.AnError).Search(context.Background(), "TEST-001")
	assert.Error(t, err)
	assert.NotNil(t, NewMockMovieRepo(t))
	assert.NotNil(t, NewMockActressRepo(t))
	InitTestWebSocket(t, core.NewRuntimeState())
	CleanupServerHub(t, (*core.APIRuntime)(nil))
}

func TestNoOpAuth_InterfaceMethods(t *testing.T) {
	a := NoOpAuth{}
	ctx := context.Background()
	assert.Equal(t, time.Hour, a.SessionTTL())
	assert.Equal(t, 30*24*time.Hour, a.PersistentSessionTTL())
	assert.True(t, a.IsInitialized())
	assert.True(t, a.IsDisabled())
	u, err := a.AuthenticateSession("s")
	assert.NoError(t, err)
	assert.NotEmpty(t, u)
	assert.NoError(t, a.Setup("u", "p"))
	sid, err := a.Login("u", "p", false)
	assert.NoError(t, err)
	assert.NotEmpty(t, sid)
	a.Logout("s")
	tid, err := a.ValidateToken(ctx, "h")
	assert.NoError(t, err)
	assert.NotEmpty(t, tid)
	assert.NoError(t, a.UpdateTokenLastUsed(ctx, "id"))
	assert.Empty(t, a.GetEnv("ANY_KEY"))
}

func TestCleanupAndClosePaths(t *testing.T) {
	deps := CreateTestDeps(t, config.DefaultConfig(nil, nil), "")
	sqlDB, err := deps.CoreDeps.DB.DB.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())
	deps.CoreDeps.DB.DB.Config.ConnPool = nil
	if deps.CoreDeps.DB.DB.Statement != nil {
		deps.CoreDeps.DB.DB.Statement.ConnPool = nil
	}

	manual := &core.APIDeps{}
	rt := GetTestRuntime(manual)
	ctx := rt.ServerCtx()
	done := rt.TrackBackgroundTask()
	joined := make(chan struct{})
	go func() { defer done(); <-ctx.Done(); close(joined) }()
	CleanupServerHub(t, rt)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	select {
	case <-joined:
	default:
		t.Fatal("cleanup returned before tracked work finished")
	}
	_, exists := runtimeMap.Load(manual)
	require.False(t, exists)
	CleanupServerHub(t, rt)

	other := &core.APIDeps{}
	old := core.NewAPIRuntime(other)
	repl := GetTestRuntime(other)
	CleanupServerHub(t, old)
	stored, exists := runtimeMap.Load(other)
	require.True(t, exists)
	require.Same(t, repl, stored)
	CleanupServerHub(t, repl)
}

func TestDrainBackgroundTasks(t *testing.T) {
	drainBackgroundTasks(t, nil, time.Second)
	rt := GetTestRuntime(CreateTestDeps(t, config.DefaultConfig(nil, nil), ""))

	start := time.Now()
	drainBackgroundTasks(t, rt, 5*time.Second)
	assert.Less(t, time.Since(start), 500*time.Millisecond)

	release, drained := make(chan struct{}), make(chan struct{})
	done := rt.TrackBackgroundTask()
	go func() { <-release; done() }()
	go func() { drainBackgroundTasks(t, rt, 10*time.Second); close(drained) }()
	select {
	case <-drained:
		t.Fatal("drain returned early")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-drained:
	case <-time.After(5 * time.Second):
		t.Fatal("drain timed out")
	}

	stuckDone := rt.TrackBackgroundTask()
	defer stuckDone()
	const budget = 300 * time.Millisecond
	start = time.Now()
	drainBackgroundTasks(t, rt, budget)
	elapsed := time.Since(start)
	assert.GreaterOrEqual(t, elapsed, budget-100*time.Millisecond)
	assert.Less(t, elapsed, 3*time.Second)
}

func TestDbFileReleased(t *testing.T) {
	tmp := t.TempDir()
	assert.True(t, dbFileReleased(filepath.Join(tmp, "absent.db")))

	dbPath := filepath.Join(tmp, "test.db")
	require.NoError(t, os.WriteFile(dbPath, []byte("x"), 0o644))
	origRename := renameFunc
	t.Cleanup(func() { renameFunc = origRename })
	call := 0
	renameFunc = func(oldpath, newpath string) error {
		call++
		if call == 1 {
			return origRename(oldpath, newpath)
		}
		return os.ErrPermission
	}
	assert.False(t, dbFileReleased(dbPath))
	assert.NoFileExists(t, dbPath+".release-probe")

	tmp2 := t.TempDir()
	db2 := filepath.Join(tmp2, "test.db")
	probe := db2 + ".release-probe"
	require.NoError(t, os.Mkdir(probe, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(probe, "contents"), []byte("x"), 0o644))
	t.Cleanup(func() { _ = os.RemoveAll(probe) })
	assert.False(t, dbFileReleased(db2))

	tmp3 := t.TempDir()
	db3 := filepath.Join(tmp3, "test.db")
	probe3 := db3 + ".release-probe"
	require.NoError(t, os.WriteFile(probe3, []byte("x"), 0o644))
	require.NoError(t, os.Chmod(tmp3, 0o600))
	t.Cleanup(func() { _ = os.Chmod(tmp3, 0o755) })
	if _, err := os.Stat(probe3); err == nil {
		t.Skip("stat succeeds despite non-executable parent")
	}
	assert.False(t, dbFileReleased(db3))
}

func TestAllSidecarsRemovedAndWaitTimeout(t *testing.T) {
	tmp := t.TempDir()
	wal, shm := filepath.Join(tmp, "test.db-wal"), filepath.Join(tmp, "test.db-shm")
	assert.True(t, allSidecarsRemoved([]string{wal, shm}))
	require.NoError(t, os.WriteFile(wal, []byte("w"), 0o644))
	require.NoError(t, os.WriteFile(shm, []byte("s"), 0o644))
	assert.True(t, allSidecarsRemoved([]string{wal, shm}))
	for _, p := range []string{wal, shm} {
		_, err := os.Stat(p)
		assert.True(t, os.IsNotExist(err))
	}

	dir := filepath.Join(tmp, "dir.db-wal")
	require.NoError(t, os.Mkdir(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "contents"), []byte("x"), 0o644))
	assert.False(t, allSidecarsRemoved([]string{dir}))

	dbPath := filepath.Join(tmp, "locked.db")
	require.NoError(t, os.WriteFile(dbPath, []byte("x"), 0o644))
	origDeadline, origPoll, origRename := waitForFileReleaseDeadline, waitForFileReleasePollInterval, renameFunc
	t.Cleanup(func() {
		waitForFileReleaseDeadline, waitForFileReleasePollInterval, renameFunc = origDeadline, origPoll, origRename
	})
	waitForFileReleaseDeadline, waitForFileReleasePollInterval = 30*time.Millisecond, 50*time.Millisecond
	renameFunc = func(string, string) error { return os.ErrPermission }
	start := time.Now()
	waitForFileRelease(t, dbPath)
	elapsed := time.Since(start)
	assert.GreaterOrEqual(t, elapsed, 20*time.Millisecond)
	assert.Less(t, elapsed, 500*time.Millisecond)
}

func TestGetTestRuntimeInitializesManuallyConfiguredDeps(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{t.TempDir()}
	cfg.API.Security.MaxFilesPerScan = 42
	cfg.API.Security.ScanTimeoutSeconds = 17
	deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{}}
	deps.CoreDeps.SetConfig(cfg)
	rt := GetTestRuntime(deps)
	t.Cleanup(func() { CleanupTestRuntime(t, deps) })
	require.NotNil(t, rt.GetRuntime())
	require.Same(t, deps, rt.Deps())
	require.Equal(t, cfg.API.Security.AllowedDirectories, rt.GetAPIConfig().SecurityConfig().AllowedDirectories)
	require.Equal(t, 42, rt.GetAPIConfig().ScannerConfig().MaxFilesPerScan)
	require.Equal(t, 17, rt.GetAPIConfig().ScannerConfig().ScanTimeoutSeconds)
	require.Same(t, rt, GetTestRuntime(deps))
}
