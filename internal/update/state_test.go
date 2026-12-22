package update

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStateStore_ShouldCheck(t *testing.T) {
	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "update_cache.json")

	store := newStateStore(statePath, 24*time.Hour)
	assert.True(t, store.ShouldCheck(), "should check when no state exists")

	// Test with fresh state (within interval)
	state := &updateState{
		CheckedAt: nowISO8601(),
	}
	setTestState(store, state)
	assert.False(t, store.ShouldCheck(), "should not check within interval")

	// Test with old state (past interval)
	state = &updateState{
		CheckedAt: time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339),
	}
	setTestState(store, state)
	assert.True(t, store.ShouldCheck(), "should check when past interval")

	// Test with invalid timestamp (should fail open and re-check)
	state = &updateState{
		CheckedAt: "not-a-timestamp",
	}
	setTestState(store, state)
	assert.True(t, store.ShouldCheck(), "should check when timestamp is invalid")
}

func TestLoadStateFromFile_InvalidJSON(t *testing.T) {
	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "update_cache.json")

	require.NoError(t, os.WriteFile(statePath, []byte(`{not-json`), 0644))

	state, err := loadStateFromFile(afero.NewOsFs(), statePath)
	assert.Error(t, err)
	assert.Nil(t, state)
}

func TestStateStore_ConcurrentAccess(t *testing.T) {
	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "update_cache.json")

	store := newStateStore(statePath, defaultCheckInterval)

	// Pre-populate with a state to test concurrent access
	state := &updateState{
		Version:   "v1.6.0",
		CheckedAt: nowISO8601(),
	}
	setTestState(store, state)

	done := make(chan bool, 100)
	for i := 0; i < 100; i++ {
		go func() {
			_, _ = store.LoadState()
			s := getTestState(store)
			if s != nil {
				_ = s.Version
				_ = s.CheckedAt
			}
			done <- true
		}()
	}

	for i := 0; i < 100; i++ {
		<-done
	}

	// Verify no race conditions - state should still be accessible
	s := getTestState(store)
	assert.NotNil(t, s)
	assert.Equal(t, "v1.6.0", s.Version)
}

func TestStateStore_LoadState_PathIsDirectory(t *testing.T) {
	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "update_cache.json")
	require.NoError(t, os.Mkdir(statePath, 0o755))

	store := newStateStore(statePath, defaultCheckInterval)
	state, err := store.LoadState()
	require.Error(t, err)
	assert.Nil(t, state)
}

func TestSaveStateToFile_MkdirAllFailure(t *testing.T) {
	tmpDir := t.TempDir()
	parentAsFile := filepath.Join(tmpDir, "not-a-directory")
	require.NoError(t, os.WriteFile(parentAsFile, []byte("x"), 0o644))

	err := saveStateToFile(afero.NewOsFs(), filepath.Join(parentAsFile, "update_cache.json"), &updateState{Version: "v1.0.0"})
	require.Error(t, err)
}

func TestSaveStateToFile_RenameFailureCleansTempFile(t *testing.T) {
	tmpDir := t.TempDir()
	targetDir := filepath.Join(tmpDir, "as-directory")
	require.NoError(t, os.Mkdir(targetDir, 0o755))

	err := saveStateToFile(afero.NewOsFs(), targetDir, &updateState{Version: "v1.0.0"})
	require.Error(t, err)

	_, statErr := os.Stat(targetDir + ".tmp")
	assert.True(t, os.IsNotExist(statErr))
}

func setTestState(s *stateStore, state *updateState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	copied := *state
	s.state = &copied
}

func getTestState(s *stateStore) *updateState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.state == nil {
		return nil
	}
	copied := *s.state
	return &copied
}

type cacheFailureChecker struct{ calls int }

func (c *cacheFailureChecker) CheckLatestVersion(context.Context) (*versionInfo, error) {
	c.calls++
	return nil, os.ErrPermission
}

func TestStatusBlockedCacheParentReturnsErrorStateWithoutChecking(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "not-a-directory")
	require.NoError(t, os.WriteFile(parent, []byte("keep"), 0600))
	// GetStatus must remain a cache-only read on storage failure.
	checker := &cacheFailureChecker{}
	service := NewServiceWithOptions(UpdateConfig{Enabled: true}, ServiceOptions{
		Checker: checker, StatePath: filepath.Join(parent, "state.json"),
	})
	state, err := service.GetStatus(context.Background())
	require.NoError(t, err)
	require.Zero(t, checker.calls)
	require.NotNil(t, state)
	require.Equal(t, UpdateSourceError, state.Source)
	require.NotEmpty(t, state.Error)
	require.Empty(t, state.Version)
	require.False(t, state.Available)
	contents, err := os.ReadFile(parent)
	require.NoError(t, err)
	require.Equal(t, "keep", string(contents))
}

func TestStatePersistencePathsKeepIdenticalFormat(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state *updateState
	}{
		{name: "nil"},
		{name: "empty", state: &updateState{}},
		{name: "complete", state: &updateState{Version: "v2.0.0", CheckedAt: "2026-11-18T00:00:00Z", Available: true, Prerelease: true, Source: UpdateSourceFresh, Error: "quoted \"error\"\nwith 日本語", ETag: "W/\"release\"", NoStableLatest: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			storePath := filepath.Join("store", "state.json")
			helperPath := filepath.Join("helper", "state.json")
			store := newStateStoreWithFs(storePath, defaultCheckInterval, fs)
			require.NoError(t, store.SaveState(tc.state))
			require.NoError(t, saveStateToFile(fs, helperPath, tc.state))
			storeBytes, err := afero.ReadFile(fs, storePath)
			require.NoError(t, err)
			helperBytes, err := afero.ReadFile(fs, helperPath)
			require.NoError(t, err)
			require.Equal(t, helperBytes, storeBytes)
			var decoded *updateState
			require.NoError(t, json.Unmarshal(storeBytes, &decoded))
			require.Equal(t, tc.state, decoded)
			require.Equal(t, tc.state, getTestState(store))
			for _, path := range []string{storePath, helperPath} {
				_, err := fs.Stat(path + ".tmp")
				require.True(t, os.IsNotExist(err))
			}
		})
	}
}
