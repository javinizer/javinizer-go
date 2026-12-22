package update

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	appversion "github.com/javinizer/javinizer-go/internal/version"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

type edgeChecker func(context.Context) (*versionInfo, error)

func (f edgeChecker) CheckLatestVersion(ctx context.Context) (*versionInfo, error) { return f(ctx) }

type mockChecker struct {
	version        *versionInfo
	err            error
	gotIfNoneMatch string
	gotSkipLatest  bool
}

func (m *mockChecker) CheckLatestVersion(_ context.Context) (*versionInfo, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.version, nil
}
func (m *mockChecker) SetIfNoneMatch(etag string) { m.gotIfNoneMatch = etag }
func (m *mockChecker) SetSkipLatest(skip bool)    { m.gotSkipLatest = skip }

type countingChecker struct {
	mu      sync.Mutex
	calls   int
	version *versionInfo
}

func (c *countingChecker) CheckLatestVersion(_ context.Context) (*versionInfo, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	if c.version == nil {
		return &versionInfo{Version: "v0.0.0", TagName: "v0.0.0"}, nil
	}
	return c.version, nil
}

func (c *countingChecker) callsCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func newTestService(t *testing.T, enabled, stableOnly bool, chk Checker) (*Service, string) {
	t.Helper()
	statePath := filepath.Join(t.TempDir(), "update_cache.json")
	svc := NewServiceWithOptions(UpdateConfig{
		Enabled:                   enabled,
		VersionCheckIntervalHours: 24,
		StableOnly:                stableOnly,
	}, ServiceOptions{Checker: chk, StatePath: statePath})
	t.Cleanup(svc.Wait)
	return svc, statePath
}

func TestService_BasicsAndShouldCheck(t *testing.T) {
	svc := NewService(UpdateConfig{Enabled: true, VersionCheckIntervalHours: 24})
	assert.True(t, svc.enabled)
	assert.Equal(t, 24*time.Hour, svc.interval)
	assert.Contains(t, svc.statePath, "update_cache.json")

	disabled, _ := newTestService(t, false, false, &mockChecker{})
	st, err := disabled.GetStatus(context.Background())
	require.NoError(t, err)
	assert.Equal(t, UpdateSourceDisabled, st.Source)
	st, err = disabled.ForceCheck(context.Background())
	require.NoError(t, err)
	assert.Equal(t, UpdateSourceDisabled, st.Source)

	enabled, _ := newTestService(t, true, false, &mockChecker{})
	st, err = enabled.GetStatus(context.Background())
	require.NoError(t, err)
	assert.Equal(t, UpdateSourceNone, st.Source)

	assert.True(t, enabled.ShouldCheck(nil))
	nowState := &updateState{CheckedAt: nowISO8601()}
	setTestState(enabled.store, nowState)
	assert.False(t, enabled.ShouldCheck(nowState))
	oldState := &updateState{CheckedAt: time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)}
	setTestState(enabled.store, oldState)
	assert.True(t, enabled.ShouldCheck(oldState))

	chk := &countingChecker{version: &versionInfo{Version: "v9.9.9", TagName: "v9.9.9"}}
	injected, statePath := newTestService(t, true, false, chk)
	assert.Equal(t, statePath, injected.statePath)
	st, err = injected.ForceCheck(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "v9.9.9", st.Version)
	assert.Equal(t, 1, chk.callsCount())
	_, err = os.Stat(statePath)
	assert.NoError(t, err)
}

func TestService_ForceCheck_StableOnlyAndNotModified(t *testing.T) {
	origVersion := appversion.Version
	t.Cleanup(func() { appversion.Version = origVersion })
	appversion.Version = "v0.3.14-alpha"

	for _, stableOnly := range []bool{false, true} {
		svc, _ := newTestService(t, true, stableOnly, &mockChecker{
			version: &versionInfo{Version: "v0.3.15-alpha", TagName: "v0.3.15-alpha", Prerelease: true},
		})
		st, err := svc.ForceCheck(context.Background())
		require.NoError(t, err)
		assert.Equal(t, "v0.3.15-alpha", st.Version)
		assert.Equal(t, !stableOnly, st.Available)
		assert.True(t, st.Prerelease)
	}

	svcNoCache, _ := newTestService(t, true, false, &mockChecker{err: ErrNotModified})
	st, err := svcNoCache.ForceCheck(context.Background())
	require.NoError(t, err)
	assert.Equal(t, UpdateSourceError, st.Source)
	assert.Empty(t, st.Version)

	svcReEnable, _ := newTestService(t, true, false, &mockChecker{err: ErrNotModified})
	require.NoError(t, svcReEnable.store.SaveState(&updateState{
		Version: "v0.3.15-alpha", CheckedAt: "2026-01-01T00:00:00Z",
		Available: false, Prerelease: true, Source: UpdateSourceFresh, ETag: `W/"deadbeef"`,
	}))
	st, err = svcReEnable.ForceCheck(context.Background())
	require.NoError(t, err)
	assert.True(t, st.Available)
	assert.True(t, st.Prerelease)
}

func TestService_GetStatus_RecomputesAvailableAfterUpgradeAndPolicyToggle(t *testing.T) {
	origVersion := appversion.Version
	t.Cleanup(func() { appversion.Version = origVersion })

	now := time.Now().UTC().Format(time.RFC3339)
	for _, tc := range []struct {
		name       string
		curVer     string
		cached     updateState
		stableOnly bool
		forceErr   bool
		wantAvail  bool
		wantSource UpdateSource
	}{
		{"clears stale after upgrade", "v2.0.0", updateState{Version: "v2.0.0", CheckedAt: now, Available: true, Source: UpdateSourceFresh}, false, false, false, UpdateSourceFresh},
		{"stable_only hides prerelease", "v1.0.0", updateState{Version: "v2.0.0-rc1", CheckedAt: now, Available: true, Prerelease: true, Source: UpdateSourceFresh}, true, false, false, UpdateSourceFresh},
		{"prerelease allowed when stable_only false", "v1.0.0", updateState{Version: "v2.0.0-rc1", CheckedAt: now, Available: true, Prerelease: true, Source: UpdateSourceFresh}, false, false, true, UpdateSourceFresh},
		{"empty cached version never available", "v1.0.0", updateState{Version: "", CheckedAt: now, Available: true, Source: UpdateSourceFresh}, false, false, false, UpdateSourceFresh},
		{"force check error fallback recomputes", "v2.0.0", updateState{Version: "v2.0.0", CheckedAt: now, Available: true, Source: UpdateSourceFresh}, false, true, false, UpdateSourceCached},
	} {
		t.Run(tc.name, func(t *testing.T) {
			appversion.Version = tc.curVer
			var chk Checker
			if tc.forceErr {
				chk = edgeChecker(func(context.Context) (*versionInfo, error) { return nil, errors.New("network down") })
			}
			svc, statePath := newTestService(t, true, tc.stableOnly, chk)
			require.NoError(t, newStateStore(statePath, 24*time.Hour).SaveState(&tc.cached))
			var (
				got *updateState
				err error
			)
			if tc.forceErr {
				got, err = svc.ForceCheck(context.Background())
			} else {
				got, err = svc.GetStatus(context.Background())
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantAvail, got.Available)
			assert.Equal(t, tc.wantSource, got.Source)
		})
	}
}

func TestService_StaleRefreshAndPublicationFailure(t *testing.T) {
	chk := &countingChecker{version: &versionInfo{Version: "v9.9.9", TagName: "v9.9.9"}}
	svc, statePath := newTestService(t, true, false, chk)
	oldTime := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	setTestState(svc.store, &updateState{Version: "v0.9.0", CheckedAt: oldTime, Source: UpdateSourceCached})

	status, err := svc.GetStatus(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "v0.9.0", status.Version)
	assert.Equal(t, UpdateSourceCached, status.Source)

	svc.Wait()
	assert.Equal(t, 1, chk.callsCount())
	fresh, err := newStateStore(statePath, defaultCheckInterval).LoadState()
	require.NoError(t, err)
	assert.Equal(t, "v9.9.9", fresh.Version)
	assert.Equal(t, UpdateSourceFresh, fresh.Source)
	assert.True(t, fresh.Available)

	svc2, path2 := newTestService(t, true, false, edgeChecker(func(context.Context) (*versionInfo, error) {
		return &versionInfo{Version: "v99.0.0"}, nil
	}))
	old := &updateState{Version: "v1.0.0", Source: UpdateSourceCached}
	require.NoError(t, svc2.store.SaveState(old))
	before, err := os.ReadFile(path2)
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(path2+".tmp", 0o700))
	got, err := svc2.ForceCheck(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "v99.0.0", got.Version)
	after, err := os.ReadFile(path2)
	require.NoError(t, err)
	assert.Equal(t, before, after)
	assert.Equal(t, old, getTestState(svc2.store))
}

func TestService_BackgroundLifecycle(t *testing.T) {
	t.Run("ticker fires on interval without leak", func(t *testing.T) {
		defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
		chk := &countingChecker{}
		svc, _ := newTestService(t, true, false, chk)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := svc.StartBackgroundCheck(ctx, 30*time.Millisecond)
		require.Eventually(t, func() bool { return chk.callsCount() >= 3 }, 2*time.Second, 10*time.Millisecond)
		cancel()
		<-done
	})

	t.Run("disabled no calls", func(t *testing.T) {
		chk := &countingChecker{}
		svc, _ := newTestService(t, false, false, chk)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		<-svc.StartBackgroundCheck(ctx, 20*time.Millisecond)
		assert.Zero(t, chk.callsCount())
	})

	t.Run("panic closes join", func(t *testing.T) {
		svc, statePath := newTestService(t, true, false, edgeChecker(func(context.Context) (*versionInfo, error) {
			panic("offline checker failure")
		}))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		select {
		case <-svc.StartBackgroundCheck(ctx, time.Nanosecond):
		case <-time.After(5 * time.Second):
			t.Fatal("panic recovery did not close join")
		}
		require.NoFileExists(t, statePath)
	})

	t.Run("cancellation joins without cache", func(t *testing.T) {
		entered := make(chan struct{})
		finished := make(chan struct{})
		svc, statePath := newTestService(t, true, false, edgeChecker(func(ctx context.Context) (*versionInfo, error) {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		}))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() { defer close(finished); svc.BackgroundCheck(ctx) }()
		<-entered
		cancel()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Fatal("cancelled check did not finish")
		}
		require.NoFileExists(t, statePath)
	})

	t.Run("nonpositive interval cancels cleanly", func(t *testing.T) {
		svc, _ := newTestService(t, true, false, edgeChecker(func(context.Context) (*versionInfo, error) {
			t.Error("unexpected check")
			return nil, os.ErrPermission
		}))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		select {
		case <-svc.StartBackgroundCheck(ctx, 0):
		case <-time.After(5 * time.Second):
			t.Fatal("cancelled ticker did not stop")
		}
	})

	t.Run("http server background check cancel", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v1.0.0", "prerelease": false})
		}))
		defer srv.Close()
		svc, _ := newTestService(t, true, false, newGitHubCheckerWithBaseURL("javinizer/Javinizer", srv.URL))
		ctx, cancel := context.WithCancel(context.Background())
		done := svc.StartBackgroundCheck(ctx, 50*time.Millisecond)
		time.Sleep(80 * time.Millisecond)
		cancel()
		<-done
	})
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

func TestStateStore_ShouldCheckErrorsAndConcurrency(t *testing.T) {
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
	assert.True(t, err != nil && st == nil)

	dirPath := filepath.Join(t.TempDir(), "as-dir")
	require.NoError(t, os.Mkdir(dirPath, 0o755))
	st, err = newStateStore(dirPath, defaultCheckInterval).LoadState()
	require.True(t, err != nil && st == nil)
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
	assert.True(t, calls == 0 && status.Source == UpdateSourceError && status.Error != "" && !status.Available)
	data, err := os.ReadFile(parentFile)
	require.NoError(t, err)
	assert.Equal(t, "keep", string(data))

	cstore := newStateStore(filepath.Join(t.TempDir(), "update_cache.json"), defaultCheckInterval)
	setTestState(cstore, &updateState{Version: "v1.6.0", CheckedAt: nowISO8601()})
	done := make(chan struct{}, 50)
	for range 50 {
		go func() {
			_, _ = cstore.LoadState()
			if s := getTestState(cstore); s != nil {
				_ = s.Version
			}
			done <- struct{}{}
		}()
	}
	for range 50 {
		<-done
	}
	assert.Equal(t, "v1.6.0", getTestState(cstore).Version)

	for _, tc := range []struct {
		name  string
		state *updateState
	}{
		{"nil", nil},
		{"empty", &updateState{}},
		{"complete", &updateState{Version: "v2.0.0", CheckedAt: "2026-11-18T00:00:00Z", Available: true, Prerelease: true, Source: UpdateSourceFresh, Error: "quoted \"error\"\nwith 日本語", ETag: `W/"release"`, NoStableLatest: true}},
	} {
		t.Run("format_"+tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			sp, hp := filepath.Join("store", "state.json"), filepath.Join("helper", "state.json")
			s := newStateStoreWithFs(sp, defaultCheckInterval, fs)
			require.NoError(t, s.SaveState(tc.state))
			require.NoError(t, saveStateToFile(fs, hp, tc.state))
			sb, err := afero.ReadFile(fs, sp)
			require.NoError(t, err)
			hb, err := afero.ReadFile(fs, hp)
			require.NoError(t, err)
			require.Equal(t, hb, sb)
			var decoded *updateState
			require.NoError(t, json.Unmarshal(sb, &decoded))
			require.True(t, assert.ObjectsAreEqual(tc.state, decoded) && assert.ObjectsAreEqual(tc.state, getTestState(s)))
			for _, p := range []string{sp, hp} {
				_, err := fs.Stat(p + ".tmp")
				require.True(t, os.IsNotExist(err))
			}
		})
	}
}
