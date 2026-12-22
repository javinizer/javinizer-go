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

func TestStateStore_ShouldCheckAndErrors(t *testing.T) {
	store := newStateStore(filepath.Join(t.TempDir(), "update_cache.json"), 24*time.Hour)
	assert.True(t, store.ShouldCheck())
	for _, tc := range []struct {
		checkedAt string
		want      bool
	}{
		{nowISO8601(), false},
		{time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339), true},
		{"not-a-timestamp", true},
	} {
		setTestState(store, &updateState{CheckedAt: tc.checkedAt})
		assert.Equal(t, tc.want, store.ShouldCheck(), tc.checkedAt)
	}

	badJSON := filepath.Join(t.TempDir(), "bad.json")
	require.NoError(t, os.WriteFile(badJSON, []byte(`{not-json`), 0o644))
	st, err := loadStateFromFile(afero.NewOsFs(), badJSON)
	assert.Error(t, err)
	assert.Nil(t, st)

	dirPath := filepath.Join(t.TempDir(), "as-dir")
	require.NoError(t, os.Mkdir(dirPath, 0o755))
	st, err = newStateStore(dirPath, defaultCheckInterval).LoadState()
	require.Error(t, err)
	assert.Nil(t, st)
	require.Error(t, saveStateToFile(afero.NewOsFs(), dirPath, &updateState{Version: "v1.0.0"}))
	_, statErr := os.Stat(dirPath + ".tmp")
	assert.True(t, os.IsNotExist(statErr))

	parentFile := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(parentFile, []byte("keep"), 0o600))
	require.Error(t, saveStateToFile(afero.NewOsFs(), filepath.Join(parentFile, "state.json"), &updateState{Version: "v1.0.0"}))

	calls := 0
	svc := NewServiceWithOptions(UpdateConfig{Enabled: true}, ServiceOptions{
		Checker:   edgeChecker(func(context.Context) (*versionInfo, error) { calls++; return nil, os.ErrPermission }),
		StatePath: filepath.Join(parentFile, "state.json"),
	})
	status, err := svc.GetStatus(context.Background())
	require.NoError(t, err)
	assert.Zero(t, calls)
	assert.Equal(t, UpdateSourceError, status.Source)
	assert.NotEmpty(t, status.Error)
	assert.False(t, status.Available)
	data, err := os.ReadFile(parentFile)
	require.NoError(t, err)
	assert.Equal(t, "keep", string(data))
}

func TestStateStore_ConcurrentAccess(t *testing.T) {
	store := newStateStore(filepath.Join(t.TempDir(), "update_cache.json"), defaultCheckInterval)
	setTestState(store, &updateState{Version: "v1.6.0", CheckedAt: nowISO8601()})
	done := make(chan struct{}, 50)
	for range 50 {
		go func() {
			_, _ = store.LoadState()
			if s := getTestState(store); s != nil {
				_ = s.Version
			}
			done <- struct{}{}
		}()
	}
	for range 50 {
		<-done
	}
	assert.Equal(t, "v1.6.0", getTestState(store).Version)
}

func TestStatePersistencePathsKeepIdenticalFormat(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state *updateState
	}{
		{"nil", nil},
		{"empty", &updateState{}},
		{"complete", &updateState{Version: "v2.0.0", CheckedAt: "2026-11-18T00:00:00Z", Available: true, Prerelease: true, Source: UpdateSourceFresh, Error: "quoted \"error\"\nwith 日本語", ETag: `W/"release"`, NoStableLatest: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			storePath := filepath.Join("store", "state.json")
			helperPath := filepath.Join("helper", "state.json")
			store := newStateStoreWithFs(storePath, defaultCheckInterval, fs)
			require.NoError(t, store.SaveState(tc.state))
			require.NoError(t, saveStateToFile(fs, helperPath, tc.state))
			sb, err := afero.ReadFile(fs, storePath)
			require.NoError(t, err)
			hb, err := afero.ReadFile(fs, helperPath)
			require.NoError(t, err)
			require.Equal(t, hb, sb)
			var decoded *updateState
			require.NoError(t, json.Unmarshal(sb, &decoded))
			require.Equal(t, tc.state, decoded)
			require.Equal(t, tc.state, getTestState(store))
			for _, p := range []string{storePath, helperPath} {
				_, err := fs.Stat(p + ".tmp")
				require.True(t, os.IsNotExist(err))
			}
		})
	}
}
