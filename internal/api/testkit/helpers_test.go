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

func TestMockScraperWithResults_Search(t *testing.T) {
	result := &models.ScraperResult{Title: "Test Movie", Source: "mock"}
	scraper := NewMockScraperWithResults("mock", true, result, nil)

	assert.Equal(t, "mock", scraper.Name())
	assert.True(t, scraper.IsEnabled())

	sr, err := scraper.Search(context.Background(), "TEST-001")
	require.NoError(t, err)
	assert.Equal(t, "TEST-001", sr.ID)
	assert.Equal(t, "Test Movie", sr.Title)
}

func TestMockScraperWithResults_SearchError(t *testing.T) {
	scraper := NewMockScraperWithResults("err", true, nil, assert.AnError)
	_, err := scraper.Search(context.Background(), "TEST-001")
	assert.Error(t, err)
}

func TestMockScraperWithResults_GetURL(t *testing.T) {
	scraper := NewMockScraperWithResults("mock", true, nil, nil)
	url, err := scraper.GetURL(context.Background(), "TEST-001")
	assert.NoError(t, err)
	assert.Empty(t, url)
}

func TestMockScraperWithResults_Config(t *testing.T) {
	scraper := NewMockScraperWithResults("mock", true, nil, nil)
	cfg := scraper.Config()
	assert.NotNil(t, cfg)
}

func TestMockScraperWithResults_Close(t *testing.T) {
	scraper := NewMockScraperWithResults("mock", true, nil, nil)
	assert.NoError(t, scraper.Close())
}

func TestNewMockMovieRepo(t *testing.T) {
	repo := NewMockMovieRepo(t)
	assert.NotNil(t, repo)
}

func TestNewMockActressRepo(t *testing.T) {
	repo := NewMockActressRepo(t)
	assert.NotNil(t, repo)
}

func TestInitTestWebSocket(t *testing.T) {
	rt := core.NewRuntimeState()
	InitTestWebSocket(t, rt)
}

func TestCleanupServerHub_NilDeps(t *testing.T) {
	// Should not panic
	CleanupServerHub(t, (*core.APIRuntime)(nil))
}

func TestNoOpAuth_InterfaceMethods(t *testing.T) {
	auth := NoOpAuth{}

	assert.Equal(t, time.Hour, auth.SessionTTL())
	assert.Equal(t, 30*24*time.Hour, auth.PersistentSessionTTL())
	assert.True(t, auth.IsInitialized())

	username, err := auth.AuthenticateSession("any-session")
	assert.NoError(t, err)
	assert.NotEmpty(t, username)

	assert.NoError(t, auth.Setup("user", "pass"))

	sessionID, err := auth.Login("user", "pass", false)
	assert.NoError(t, err)
	assert.NotEmpty(t, sessionID)

	auth.Logout("any-session")

	ctx := context.Background()
	tokenID, err := auth.ValidateToken(ctx, "any-hash")
	assert.NoError(t, err)
	assert.NotEmpty(t, tokenID)

	assert.NoError(t, auth.UpdateTokenLastUsed(ctx, "any-id"))
	assert.Empty(t, auth.GetEnv("ANY_KEY"))
	assert.True(t, auth.IsDisabled())
}

func TestCreateTestDeps_CleanupCloseErrorLogsWarning(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	deps := CreateTestDeps(t, cfg, "")
	sqlDB, err := deps.CoreDeps.DB.DB.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())
	deps.CoreDeps.DB.DB.Config.ConnPool = nil
	if deps.CoreDeps.DB.DB.Statement != nil {
		deps.CoreDeps.DB.DB.Statement.ConnPool = nil
	}
}

func TestCleanupServerHubReleasesManualRuntime(t *testing.T) {
	deps := &core.APIDeps{}
	rt := GetTestRuntime(deps)
	ctx := rt.ServerCtx()
	done := rt.TrackBackgroundTask()
	joined := make(chan struct{})
	go func() {
		defer done()
		<-ctx.Done()
		close(joined)
	}()
	CleanupServerHub(t, rt)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	select {
	case <-joined:
	default:
		t.Fatal("cleanup returned before tracked work finished")
	}
	_, exists := runtimeMap.Load(deps)
	require.False(t, exists, "manual runtime must not remain globally reachable")
	CleanupServerHub(t, rt) // idempotent
}

func TestCleanupServerHubPreservesReplacement(t *testing.T) {
	deps := &core.APIDeps{}
	old := core.NewAPIRuntime(deps) // no runtime state is also valid
	replacement := GetTestRuntime(deps)
	CleanupServerHub(t, old)
	stored, exists := runtimeMap.Load(deps)
	require.True(t, exists)
	require.Same(t, replacement, stored)
	CleanupServerHub(t, replacement)
}

func TestDrainBackgroundTasks_NoTasksReturnsImmediately(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	deps := CreateTestDeps(t, cfg, "")

	start := time.Now()
	drainBackgroundTasks(t, GetTestRuntime(deps), 5*time.Second)
	assert.Less(t, time.Since(start), 500*time.Millisecond,
		"drain must not wait when no background task is tracked")
}

func TestDrainBackgroundTasks_WaitsForTrackedTask(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	deps := CreateTestDeps(t, cfg, "")
	rt := GetTestRuntime(deps)

	release := make(chan struct{})
	done := rt.TrackBackgroundTask()
	go func() {
		<-release
		done()
	}()

	drained := make(chan struct{})
	go func() {
		drainBackgroundTasks(t, rt, 10*time.Second)
		close(drained)
	}()

	select {
	case <-drained:
		t.Fatal("drain returned while the tracked task was still held")
	case <-time.After(100 * time.Millisecond):
	}

	close(release)
	select {
	case <-drained:
	case <-time.After(5 * time.Second):
		t.Fatal("drain did not return after the tracked task released")
	}
}

func TestDrainBackgroundTasks_BudgetExpiryDoesNotHang(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	deps := CreateTestDeps(t, cfg, "")
	rt := GetTestRuntime(deps)

	done := rt.TrackBackgroundTask()
	// Release after the measurement (defers run before cleanups), so
	// CreateTestDeps' own teardown drain is not held open by this test.
	defer done()

	const budget = 300 * time.Millisecond
	start := time.Now()
	drainBackgroundTasks(t, rt, budget)
	elapsed := time.Since(start)
	assert.GreaterOrEqual(t, elapsed, budget-100*time.Millisecond,
		"drain should keep waiting until the budget expires for a stuck task")
	assert.Less(t, elapsed, 3*time.Second,
		"drain must give up shortly after the budget, not hang forever")
}

func TestDrainBackgroundTasks_NilRuntime(t *testing.T) {
	// Defensive: GetTestRuntime on nil deps can return nil.
	drainBackgroundTasks(t, nil, time.Second)
}

func TestDbFileReleased_ReturnsTrueWhenFileAbsent(t *testing.T) {
	// No file exists at this path → there is nothing to unlock, so
	// dbFileReleased reports released so waitForFileRelease can return
	// immediately instead of spinning until the deadline.
	tmp := t.TempDir()
	absent := filepath.Join(tmp, "does-not-exist.db")
	assert.True(t, dbFileReleased(absent), "expected dbFileReleased=true when the DB file is absent")
}

func TestDbFileReleased_ReturnsFalseWhenRestoreFails(t *testing.T) {
	// The rename-back (restore) inside dbFileReleased is impossible to fail
	// deterministically in a single-threaded test without a seam: both renames
	// happen inside the function and nothing can obstruct the restore between
	// them. Inject a renameFunc whose second call (the restore) fails, so the
	// restore-failure branch — clean up the stranded probe + report not-released
	// — is exercised rather than left as an uncovered defensive guard.
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "test.db")
	require.NoError(t, os.WriteFile(dbPath, []byte("x"), 0o644))

	origRename := renameFunc
	t.Cleanup(func() { renameFunc = origRename })
	call := 0
	renameFunc = func(oldpath, newpath string) error {
		call++
		if call == 1 {
			return origRename(oldpath, newpath) // probe rename succeeds
		}
		return os.ErrPermission // restore fails
	}

	assert.False(t, dbFileReleased(dbPath), "expected false when the rename-back restore fails")
	assert.NoFileExists(t, dbPath+".release-probe", "stranded probe should be cleaned up after restore failure")
}

func TestDbFileReleased_ReturnsFalseWhenStrandedProbeCannotBeRemoved(t *testing.T) {
	// If the stranded probe cannot be removed (e.g. it's a non-empty dir),
	// dbFileReleased must report not-released so the caller keeps polling
	// rather than returning true while the probe lingers.
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "test.db")
	probe := dbPath + ".release-probe"
	require.NoError(t, os.Mkdir(probe, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(probe, "contents"), []byte("x"), 0o644))
	t.Cleanup(func() { _ = os.RemoveAll(probe) })

	assert.False(t, dbFileReleased(dbPath), "expected false when the stranded probe cannot be removed")
}

func TestDbFileReleased_ReturnsFalseWhenProbeStatErrors(t *testing.T) {
	// If os.Stat(probe) returns a non-IsNotExist error (e.g. EACCES when the
	// parent dir lacks execute permission), dbFileReleased must report
	// not-released so polling continues rather than falling through to the
	// absent-DB fast path and returning true while the probe may linger.
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "test.db")
	probe := dbPath + ".release-probe"
	require.NoError(t, os.WriteFile(probe, []byte("x"), 0o644))
	// Make the parent dir non-executable so stat of the probe returns EACCES.
	require.NoError(t, os.Chmod(tmp, 0o600))
	t.Cleanup(func() { _ = os.Chmod(tmp, 0o755) })

	// If the platform (e.g. root) still allows stat despite the missing x bit,
	// the branch this test targets is unreachable — skip rather than fail.
	if _, err := os.Stat(probe); err == nil {
		t.Skip("stat succeeds despite non-executable parent on this platform/root")
	}

	assert.False(t, dbFileReleased(dbPath), "expected false when the probe stat returns a non-IsNotExist error")
}

func TestAllSidecarsRemoved_ReturnsTrueWhenAllAbsent(t *testing.T) {
	tmp := t.TempDir()
	// No sidecar files exist → all considered removed.
	sidecars := []string{
		filepath.Join(tmp, "test.db-wal"),
		filepath.Join(tmp, "test.db-shm"),
	}
	assert.True(t, allSidecarsRemoved(sidecars))
}

func TestAllSidecarsRemoved_RemovesExistingSidecars(t *testing.T) {
	tmp := t.TempDir()
	wal := filepath.Join(tmp, "test.db-wal")
	shm := filepath.Join(tmp, "test.db-shm")
	require.NoError(t, os.WriteFile(wal, []byte("w"), 0o644))
	require.NoError(t, os.WriteFile(shm, []byte("s"), 0o644))

	assert.True(t, allSidecarsRemoved([]string{wal, shm}))

	// Sidecars should be gone after the call.
	for _, p := range []string{wal, shm} {
		_, err := os.Stat(p)
		assert.True(t, os.IsNotExist(err), "expected %s to be removed", p)
	}
}

func TestAllSidecarsRemoved_ReturnsFalseWhenRemoveFails(t *testing.T) {
	// A non-empty directory cannot be removed by os.Remove (it requires
	// RemoveAll), so it produces a non-IsNotExist error → allSidecarsRemoved
	// returns false so waitForFileRelease keeps polling instead of returning
	// early and reintroducing the RemoveAll flake.
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "test.db-wal")
	require.NoError(t, os.Mkdir(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "contents"), []byte("x"), 0o644))

	assert.False(t, allSidecarsRemoved([]string{dir}), "expected false when a sidecar cannot be removed")
}

func TestWaitForFileRelease_LogsOnTimeoutWhenNeverReleased(t *testing.T) {
	// Cover the timeout/log path: dbFileReleased never returns true, so the
	// loop runs until the deadline and the final t.Logf fires. Shorten the
	// deadline so the test stays fast.
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "test.db")
	require.NoError(t, os.WriteFile(dbPath, []byte("x"), 0o644))

	origDeadline := waitForFileReleaseDeadline
	origPoll := waitForFileReleasePollInterval
	origRename := renameFunc
	t.Cleanup(func() {
		waitForFileReleaseDeadline = origDeadline
		waitForFileReleasePollInterval = origPoll
		renameFunc = origRename
	})
	waitForFileReleaseDeadline = 30 * time.Millisecond
	waitForFileReleasePollInterval = 50 * time.Millisecond // > deadline so the cap branch (sleep > remaining) is hit on entry

	renameFunc = func(string, string) error { return os.ErrPermission } // always locked

	start := time.Now()
	waitForFileRelease(t, dbPath)
	elapsed := time.Since(start)

	// Should have polled past the deadline (covers the sleep + remaining cap
	// branches) and then logged. Allow a small buffer over the deadline.
	assert.GreaterOrEqual(t, elapsed, 20*time.Millisecond, "should have polled until the deadline, took %v", elapsed)
	assert.Less(t, elapsed, 500*time.Millisecond, "should not run far past the deadline, took %v", elapsed)
}

func TestGetTestRuntimeInitializesManuallyConfiguredDeps(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{t.TempDir()}
	cfg.API.Security.MaxFilesPerScan = 42
	cfg.API.Security.ScanTimeoutSeconds = 17
	deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{}}
	deps.CoreDeps.SetConfig(cfg)

	// Manual dependencies have no runtime association yet. The fallback must
	// copy their config into the API snapshot, not leave zero-value security
	// and scan settings behind.
	rt := GetTestRuntime(deps)
	t.Cleanup(func() { CleanupTestRuntime(t, deps) })
	require.NotNil(t, rt.GetRuntime())
	require.Same(t, deps, rt.Deps())
	require.Equal(t, cfg.API.Security.AllowedDirectories, rt.GetAPIConfig().SecurityConfig().AllowedDirectories)
	require.Equal(t, cfg.API.Security.MaxFilesPerScan, rt.GetAPIConfig().ScannerConfig().MaxFilesPerScan)
	require.Equal(t, cfg.API.Security.ScanTimeoutSeconds, rt.GetAPIConfig().ScannerConfig().ScanTimeoutSeconds)
	require.Same(t, rt, GetTestRuntime(deps), "subsequent lookups reuse the initialized runtime")
}
