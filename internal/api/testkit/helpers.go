package testkit

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/stretchr/testify/require"
)

// MockScraperWithResults implements Scraper and returns predefined results
type MockScraperWithResults struct {
	name    string
	enabled bool
	result  *models.ScraperResult
	err     error
}

// Name returns the mock scraper's configured name.
func (m *MockScraperWithResults) Name() string {
	return m.name
}

// Search returns the scraper's predefined result, echoing id into the result ID.
func (m *MockScraperWithResults) Search(_ context.Context, id string) (*models.ScraperResult, error) {
	if m.err != nil {
		return nil, m.err
	}
	result := *m.result
	result.ID = id
	return &result, nil
}

// GetURL returns an empty URL, satisfying the Scraper interface for tests.
func (m *MockScraperWithResults) GetURL(_ context.Context, id string) (string, error) {
	return "", nil
}

// IsEnabled reports whether the mock scraper is enabled.
func (m *MockScraperWithResults) IsEnabled() bool {
	return m.enabled
}

// Config returns an empty ScraperSettings, satisfying the Scraper interface for tests.
func (m *MockScraperWithResults) Config() *models.ScraperSettings {
	return &models.ScraperSettings{}
}

// Close is a no-op, satisfying the Scraper interface for tests.
func (m *MockScraperWithResults) Close() error {
	return nil
}

// NewMockScraperWithResults creates a new mock scraper with predefined results
func NewMockScraperWithResults(name string, enabled bool, result *models.ScraperResult, err error) *MockScraperWithResults {
	return &MockScraperWithResults{
		name:    name,
		enabled: enabled,
		result:  result,
		err:     err,
	}
}

// NewMockMovieRepo creates a migrated in-memory repository owned by t.
func NewMockMovieRepo(t *testing.T) *database.MovieRepository {
	t.Helper()
	return database.NewMovieRepository(newMockDB(t))
}

// NewMockActressRepo creates a migrated in-memory repository owned by t.
func NewMockActressRepo(t *testing.T) *database.ActressRepository {
	t.Helper()
	return database.NewActressRepository(newMockDB(t))
}

func newMockDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}

// NoOpAuth is a test-only commandutil.AuthProvider that bypasses authentication.
type NoOpAuth struct{}

// SessionTTL returns a fixed one-hour TTL.
func (NoOpAuth) SessionTTL() time.Duration { return time.Hour }

// PersistentSessionTTL returns a fixed 30-day TTL.
func (NoOpAuth) PersistentSessionTTL() time.Duration { return 30 * 24 * time.Hour }

// IsInitialized always reports true.
func (NoOpAuth) IsInitialized() bool { return true }

// AuthenticateSession always succeeds with a placeholder username.
func (NoOpAuth) AuthenticateSession(string) (string, error) { return "test", nil }

// Setup is a no-op that always succeeds.
func (NoOpAuth) Setup(string, string) error { return nil }

// Login always succeeds and returns a placeholder session ID.
func (NoOpAuth) Login(string, string, bool) (string, error) { return "test-session", nil }

// Logout is a no-op.
func (NoOpAuth) Logout(string) {}

// ValidateToken always succeeds and returns a placeholder token ID.
func (NoOpAuth) ValidateToken(context.Context, string) (string, error) { return "test-token", nil }

// UpdateTokenLastUsed is a no-op that always succeeds.
func (NoOpAuth) UpdateTokenLastUsed(context.Context, string) error { return nil }

// GetEnv always returns the empty string.
func (NoOpAuth) GetEnv(string) string { return "" }

// IsDisabled reports that authentication is bypassed.
func (NoOpAuth) IsDisabled() bool { return true }

// CreateTestDeps creates minimal *core.APIDeps for testing.
func CreateTestDeps(t *testing.T, cfg *config.Config, configFile string) *core.APIDeps {
	t.Helper()

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	dbCfg := &database.Config{
		Type: "sqlite",
		DSN:  dbPath + "?_journal_mode=WAL&_busy_timeout=10000",
	}

	db, err := database.New(dbCfg)
	if err != nil {
		t.Fatalf("Failed to create test database: %v", err)
	}

	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Logf("Warning: failed to close test database: %v", err)
		}
		waitForFileRelease(t, dbPath)
	})

	if err := db.RunMigrationsOnStartup(context.Background()); err != nil {
		t.Fatalf("Failed to migrate test database: %v", err)
	}

	registry := scraperutil.NewScraperRegistry()

	repos := db.Repositories()

	jobStore := worker.NewJobStore(repos.JobRepo, repos.BatchFileOpRepo, repos.MovieRepo, cfg.System.TempDir, nil, nil, worker.WithActressRepo(repos.ActressRepo), worker.WithHistoryRepo(repos.HistoryRepo), worker.WithEditTransactor(db))

	deps := &core.APIDeps{
		CoreDeps: &commandutil.CoreDeps{
			ScraperRegistry: registry,
			DB:              db,
		},
		ConfigFile: configFile,
		Repos:      repos,
		JobStore:   jobStore,
	}

	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	rt.EnsureRuntime()

	rtState := rt.GetRuntime()
	rtState.ResetWebSocketHub()
	rtState.SetWebSocketUpgraderForTesting(websocket.Upgrader{
		CheckOrigin: func(_ *http.Request) bool { return true },
	})

	runtimeMap.Store(deps, rt)

	t.Cleanup(func() {
		if rtState != nil {
			rtState.Shutdown()
		}
		drainBackgroundTasks(t, rt, backgroundTaskDrainBudget)
		runtimeMap.Delete(deps)
	})

	return deps
}

var runtimeMap sync.Map

// GetTestRuntime returns the APIRuntime associated with the given APIDeps.
func GetTestRuntime(deps *core.APIDeps) *core.APIRuntime {
	if deps != nil && deps.Auth == nil {
		deps.Auth = NoOpAuth{}
	}
	val, ok := runtimeMap.Load(deps)
	if ok {
		return val.(*core.APIRuntime)
	}

	rt := core.NewAPIRuntime(deps)
	rt.EnsureRuntime()
	if deps.CoreDeps != nil && deps.CoreDeps.HasConfig() {
		rt.SetConfig(deps.CoreDeps.GetConfig())
	}
	runtimeMap.Store(deps, rt)
	return rt
}

// SetTestRuntime associates an APIRuntime with the given APIDeps.
func SetTestRuntime(deps *core.APIDeps, rt *core.APIRuntime) {
	runtimeMap.Store(deps, rt)
}

var wsTestMu sync.Mutex

// InitTestWebSocket initializes the given runtime's websocket state for tests.
func InitTestWebSocket(t *testing.T, runtime *core.RuntimeState) {
	t.Helper()

	wsTestMu.Lock()
	defer wsTestMu.Unlock()

	runtime.ResetWebSocketHub()
	runtime.SetWebSocketUpgraderForTesting(websocket.Upgrader{
		CheckOrigin: func(_ *http.Request) bool { return true },
	})

	t.Cleanup(func() {
		runtime.Shutdown()
	})
}

// CleanupTestRuntime releases an existing association without creating a runtime.
func CleanupTestRuntime(t *testing.T, deps *core.APIDeps) {
	t.Helper()
	if value, ok := runtimeMap.Load(deps); ok {
		CleanupServerHub(t, value.(*core.APIRuntime))
	}
}

// CleanupServerHub gracefully shuts down websocket runtime for the given APIRuntime.
func CleanupServerHub(t *testing.T, rt *core.APIRuntime) {
	t.Helper()
	if rt == nil {
		return
	}
	rtState := rt.GetRuntime()
	if rtState != nil {
		rtState.Shutdown()
		drainBackgroundTasks(t, rt, backgroundTaskDrainBudget)
	} else {
		rt.Shutdown()
	}
	runtimeMap.CompareAndDelete(rt.Deps(), rt)
}

var (
	waitForFileReleaseDeadline     = 2 * time.Second
	waitForFileReleasePollInterval = 20 * time.Millisecond
)

func waitForFileRelease(t *testing.T, dbPath string) {
	t.Helper()
	deadline := time.Now().Add(waitForFileReleaseDeadline)
	sidecars := []string{dbPath + "-wal", dbPath + "-shm"}
	for time.Now().Before(deadline) {
		if dbFileReleased(dbPath) && allSidecarsRemoved(sidecars) {
			return
		}
		remaining := time.Until(deadline)
		sleep := waitForFileReleasePollInterval
		if sleep > remaining {
			sleep = remaining
		}
		time.Sleep(sleep)
	}
	t.Logf("waitForFileRelease: DB file still locked after %s; teardown RemoveAll may fail on Windows", waitForFileReleaseDeadline)
}

var renameFunc = os.Rename

func dbFileReleased(dbPath string) bool {
	probe := dbPath + ".release-probe"
	if _, err := os.Stat(probe); err == nil {
		if err := os.Remove(probe); err != nil {
			return false
		}
	} else if !os.IsNotExist(err) {
		return false
	}
	if _, err := os.Stat(dbPath); err != nil && os.IsNotExist(err) {
		return true
	}
	if err := renameFunc(dbPath, probe); err != nil {
		return false
	}
	if err := renameFunc(probe, dbPath); err != nil {
		_ = os.Remove(probe)
		return false
	}
	return true
}

func allSidecarsRemoved(sidecars []string) bool {
	for _, p := range sidecars {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return false
		}
	}
	return true
}

const backgroundTaskDrainBudget = 30 * time.Second

func drainBackgroundTasks(t *testing.T, rt *core.APIRuntime, budget time.Duration) {
	t.Helper()
	if rt == nil {
		return
	}
	rt.Shutdown()
	if !rt.WaitBackgroundTasks(budget) {
		t.Logf("drainBackgroundTasks: tracked background task(s) still running after %s; proceeding with teardown", budget)
	}
}
