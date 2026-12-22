package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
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
	"time"

	appversion "github.com/javinizer/javinizer-go/internal/version"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
	"golang.org/x/mod/semver"
)

type mockChecker struct {
	version *versionInfo
	err     error

	// ConditionalChecker probes — record what the service threaded in.
	gotIfNoneMatch string
	gotSkipLatest  bool
}

func (m *mockChecker) CheckLatestVersion(_ context.Context) (*versionInfo, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.version, nil
}

// SetIfNoneMatch implements ConditionalChecker.
func (m *mockChecker) SetIfNoneMatch(etag string) { m.gotIfNoneMatch = etag }

// SetSkipLatest implements ConditionalChecker.
func (m *mockChecker) SetSkipLatest(skip bool) { m.gotSkipLatest = skip }

func TestNewService(t *testing.T) {
	service := NewService(UpdateConfig{
		Enabled:                   true,
		VersionCheckIntervalHours: 24,
	})

	assert.NotNil(t, service)
	assert.True(t, service.enabled)
	assert.Equal(t, 24*time.Hour, service.interval)
	assert.Contains(t, service.statePath, "update_cache.json")
}

func TestService_GetStatus_Disabled(t *testing.T) {
	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "update_cache.json")

	// Override the state path for testing
	store := newStateStore(statePath, defaultCheckInterval)

	service := &Service{
		checker:   newGitHubChecker("javinizer/Javinizer"),
		store:     store,
		statePath: statePath,
		interval:  24 * time.Hour,
		enabled:   false,
	}

	status, err := service.GetStatus(context.Background())
	assert.NoError(t, err)
	assert.Equal(t, UpdateSourceDisabled, status.Source)
	assert.False(t, status.Available)
}

func TestService_ShouldCheck(t *testing.T) {
	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "update_cache.json")

	store := newStateStore(statePath, 24*time.Hour)
	service := &Service{
		store:    store,
		interval: 24 * time.Hour,
		enabled:  true,
	}

	// Test with nil state
	assert.True(t, service.ShouldCheck(nil))

	// Test with state from now (should not check)
	state := &updateState{
		CheckedAt: nowISO8601(),
	}
	setTestState(store, state)
	assert.False(t, service.ShouldCheck(state))

	// Test with old state (should check)
	state = &updateState{
		CheckedAt: time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339),
	}
	setTestState(store, state)
	assert.True(t, service.ShouldCheck(state))
}

// TestService_ForceCheck_StableOnlyConfig verifies the service honors the
// config-driven stableOnly flag when the latest release is a prerelease:
// with stableOnly=false (the default) the prerelease is surfaced as an
// available update; with stableOnly=true the version is still cached (for
// transparency) but Available is suppressed so the user isn't notified about a
// prerelease.
func TestService_ForceCheck_StableOnlyConfig(t *testing.T) {
	origVersion := appversion.Version
	defer func() { appversion.Version = origVersion }()
	appversion.Version = "v0.3.14-alpha"

	mkService := func(stableOnly bool) *Service {
		tmpDir := t.TempDir()
		statePath := filepath.Join(tmpDir, "update_cache.json")
		return &Service{
			checker: &mockChecker{
				version: &versionInfo{
					Version:    "v0.3.15-alpha",
					TagName:    "v0.3.15-alpha",
					Prerelease: true,
				},
			},
			store:      newStateStore(statePath, defaultCheckInterval),
			statePath:  statePath,
			interval:   24 * time.Hour,
			enabled:    true,
			stableOnly: stableOnly,
		}
	}

	t.Run("stableOnly=false surfaces prerelease update", func(t *testing.T) {
		svc := mkService(false)
		status, err := svc.ForceCheck(context.Background())
		require.NoError(t, err)
		require.NotNil(t, status)
		assert.Equal(t, "v0.3.15-alpha", status.Version)
		assert.True(t, status.Available, "prerelease should be offered when stableOnly=false")
		assert.True(t, status.Prerelease)
	})

	t.Run("stableOnly=true suppresses prerelease update", func(t *testing.T) {
		svc := mkService(true)
		status, err := svc.ForceCheck(context.Background())
		require.NoError(t, err)
		require.NotNil(t, status)
		assert.Equal(t, "v0.3.15-alpha", status.Version, "version still cached for transparency")
		assert.False(t, status.Available, "prerelease must NOT be offered when stableOnly=true")
		assert.True(t, status.Prerelease)
	})
}

// TestService_ForceCheck_NotModifiedWithoutCache verifies the edge case where
// a 304 arrives but there is no prior cached state to reuse: the service
// reports an error state rather than fabricating version data.
func TestService_ForceCheck_NotModifiedWithoutCache(t *testing.T) {
	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "update_cache.json")
	store := newStateStore(statePath, defaultCheckInterval) // empty cache

	chk := &mockChecker{err: ErrNotModified}
	svc := &Service{
		checker:   chk,
		store:     store,
		statePath: statePath,
		interval:  24 * time.Hour,
		enabled:   true,
	}

	status, err := svc.ForceCheck(context.Background())
	require.NoError(t, err)
	require.NotNil(t, status)
	assert.Equal(t, UpdateSourceError, status.Source)
	assert.Empty(t, status.Version, "no version fabricated from a 304 with no cache")
}

// TestService_ForceCheck_NotModifiedReEnablesWhenStableOnlyCleared verifies
// the inverse of the stableOnly re-evaluation: if a prerelease was cached with
// Available=false (because stableOnly was on) and the user later disables it,
// a 304 re-evaluates availability back to true.
func TestService_ForceCheck_NotModifiedReEnablesWhenStableOnlyCleared(t *testing.T) {
	origVersion := appversion.Version
	defer func() { appversion.Version = origVersion }()
	appversion.Version = "v0.3.14-alpha"

	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "update_cache.json")
	store := newStateStore(statePath, defaultCheckInterval)

	prior := &updateState{
		Version:    "v0.3.15-alpha",
		CheckedAt:  "2026-01-01T00:00:00Z",
		Available:  false, // suppressed under the old stableOnly=true policy
		Prerelease: true,
		Source:     UpdateSourceFresh,
		ETag:       `W/"deadbeef"`,
	}
	require.NoError(t, store.SaveState(prior))

	chk := &mockChecker{err: ErrNotModified}
	svc := &Service{
		checker:    chk,
		store:      store,
		statePath:  statePath,
		interval:   24 * time.Hour,
		enabled:    true,
		stableOnly: false, // user disabled stable-only since the prior check
	}

	status, err := svc.ForceCheck(context.Background())
	require.NoError(t, err)
	require.NotNil(t, status)
	assert.True(t, status.Available, "prerelease re-surfaced once stableOnly is cleared")
	assert.True(t, status.Prerelease)
}

func TestService_ForceCheck_DisabledCoverage(t *testing.T) {
	tmpDir := t.TempDir()
	svc := &Service{
		checker:   newGitHubChecker("javinizer/Javinizer"),
		store:     newStateStore(filepath.Join(tmpDir, "state.json"), defaultCheckInterval),
		statePath: filepath.Join(tmpDir, "state.json"),
		interval:  24 * time.Hour,
		enabled:   false,
	}

	status, err := svc.ForceCheck(context.Background())
	require.NoError(t, err)
	assert.Equal(t, UpdateSourceDisabled, status.Source)
}

func TestService_GetStatus_Empty(t *testing.T) {
	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "state.json")
	store := newStateStore(statePath, defaultCheckInterval)

	svc := &Service{
		checker:   newGitHubChecker("javinizer/Javinizer"),
		store:     store,
		statePath: statePath,
		interval:  24 * time.Hour,
		enabled:   true,
	}

	status, err := svc.GetStatus(context.Background())
	require.NoError(t, err)
	assert.Equal(t, UpdateSourceNone, status.Source)
}

func TestService_GetStatus_StaleTriggersBg(t *testing.T) {
	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "state.json")
	store := newStateStore(statePath, defaultCheckInterval)
	// Set old state that is stale
	oldTime := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	setTestState(store, &updateState{Version: "v0.9.0", CheckedAt: oldTime, Source: UpdateSourceCached})

	chk := &countingChecker{version: &versionInfo{Version: "v9.9.9", TagName: "v9.9.9"}}
	svc := &Service{
		checker:   chk,
		store:     store,
		statePath: statePath,
		interval:  24 * time.Hour,
		enabled:   true,
	}

	t.Cleanup(svc.Wait)
	status, err := svc.GetStatus(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "v0.9.0", status.Version)
	assert.Equal(t, oldTime, status.CheckedAt)
	assert.Equal(t, UpdateSourceCached, status.Source)
	// Background check triggered — wait for it to finish so t.TempDir cleanup
	// does not race with a still-running background write.
	svc.Wait()
	assert.Equal(t, 1, chk.callsCount())
	fresh, err := newStateStore(statePath, defaultCheckInterval).LoadState()
	require.NoError(t, err)
	require.NotNil(t, fresh)
	assert.Equal(t, "v9.9.9", fresh.Version)
	assert.Equal(t, UpdateSourceFresh, fresh.Source)
	assert.True(t, fresh.Available)
	assert.NotEmpty(t, fresh.CheckedAt)
	assert.NotEqual(t, oldTime, fresh.CheckedAt)
	assert.Empty(t, fresh.Error)
}

func TestService_StartBgCheck_Cancel(t *testing.T) {
	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "state.json")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		release := map[string]any{"tag_name": "v1.0.0", "prerelease": false}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(release)
	}))
	defer server.Close()

	svc := &Service{
		checker:   newGitHubCheckerWithBaseURL("javinizer/Javinizer", server.URL),
		store:     newStateStore(statePath, defaultCheckInterval),
		statePath: statePath,
		interval:  24 * time.Hour,
		enabled:   true,
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := svc.StartBackgroundCheck(ctx, 50*time.Millisecond)
	time.Sleep(120 * time.Millisecond)
	cancel()
	// Join before returning: t.TempDir cleanup must not race the ticker
	// goroutine's state-store writes (Windows unlinkat flake).
	<-done
}

func TestCompareVersionsAcceptedLegacyTags(t *testing.T) {
	for _, tc := range []struct {
		name, current, latest string
		want                  int
	}{
		{"numeric suffix increases", "v1.2.3beta", "v1.2.10beta", -1},
		{"numeric suffix decreases", "v1.2.10beta", "v1.2.3beta", 1},
		{"legacy prerelease precedes stable", "v1.2.3-01", "v1.2.3", -1},
		{"stable follows legacy prerelease", "v1.2.3", "v1.2.3-01", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.False(t, semver.IsValid(tc.current) && semver.IsValid(tc.latest))
			require.Equal(t, tc.want, CompareVersions(tc.current, tc.latest))
		})
	}
}

func TestPrereleaseCheckerRateLimitReturnsNoRelease(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/repos/fixture/repo/releases?per_page=1", r.URL.RequestURI())
				w.WriteHeader(status)
				// Even a parseable release must not escape a rate-limit response.
				_, _ = io.WriteString(w, `[{"tag_name":"v2.0.0-rc1"}]`)
			}))
			defer server.Close()
			checker := newGitHubCheckerWithBaseURL("fixture/repo", server.URL)
			checker.SetPreRelease(true)

			latest, err := checker.CheckLatestVersion(context.Background())
			require.EqualError(t, err, fmt.Sprintf("prerelease release lookup failed: rate limited by GitHub API (status: %d)", status))
			require.Nil(t, latest)
			require.EqualValues(t, 1, requests.Load(), "must not retry or fall back to stable releases")
		})
	}
}

func TestUpgradeCheckOnlyUsesRealCheckerWithoutMutatingInstall(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	for _, tc := range []struct {
		name, current, latest, requestURI, response, output string
		prerelease, upToDate                                bool
	}{
		{
			name: "new stable release", current: "v1.0.0", latest: "v2.0.0",
			requestURI: "/repos/fixture/repo/releases/latest",
			response:   `{"tag_name":"v2.0.0","name":"Ignored display name","prerelease":false}`,
			output:     "Update available: v2.0.0 (current: v1.0.0)\n",
		},
		{
			name: "already current", current: "v2.0.0", latest: "v2.0.0", upToDate: true,
			requestURI: "/repos/fixture/repo/releases/latest",
			response:   `{"tag_name":"v2.0.0","prerelease":false}`,
			output:     "Already up to date: v2.0.0\n",
		},
		{
			name: "prerelease opt in", current: "v2.0.0", latest: "v3.0.0-rc1", prerelease: true,
			requestURI: "/repos/fixture/repo/releases?per_page=1",
			response:   `[{"tag_name":"v3.0.0-rc1","prerelease":true}]`,
			output:     "Update available: v3.0.0-rc1 (current: v2.0.0)\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "javinizer")
			require.NoError(t, os.WriteFile(target, []byte("preserve installed fixture"), 0o600))
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, tc.requestURI, r.URL.RequestURI())
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.response)
			}))
			defer server.Close()
			downloads := &rejectedDownloadTransport{}
			var out bytes.Buffer
			result, err := Upgrade(context.Background(), UpgradeOptions{
				CurrentVersion: tc.current, CheckOnly: true, PreRelease: tc.prerelease,
				Repo: "fixture/repo", APIBaseURL: server.URL, Checker: nil,
				DownloadBaseURL: "https://downloads.invalid", HTTPClient: &http.Client{Transport: downloads},
				ExePath: target, Out: &out,
			})
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, tc.current, result.CurrentVersion)
			require.Equal(t, tc.latest, result.LatestVersion)
			require.Equal(t, tc.latest, result.TagName)
			require.Equal(t, tc.upToDate, result.UpToDate)
			require.False(t, result.Upgraded)
			require.False(t, result.Handoff)
			require.Empty(t, result.AssetName)
			require.Equal(t, tc.output, out.String())
			require.EqualValues(t, 1, requests.Load())
			require.Zero(t, downloads.calls.Load(), "check-only must not request checksums or executable bytes")
			retained, err := os.ReadFile(target)
			require.NoError(t, err)
			require.Equal(t, "preserve installed fixture", string(retained))
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Len(t, entries, 1, "check-only must not create staging files or backups")
		})
	}
}

func TestUpgradeFinalRenameFailurePreservesTargetAndCleansStaging(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix replacement rejects a file renamed over a directory; Windows has a separate backup flow")
	}
	asset, err := AssetName(runtime.GOOS, runtime.GOARCH)
	require.NoError(t, err)
	dir := t.TempDir()
	target := filepath.Join(dir, "javinizer")
	require.NoError(t, os.Mkdir(target, 0o700))
	sentinel := filepath.Join(target, "keep.txt")
	require.NoError(t, os.WriteFile(sentinel, []byte("preserve existing directory"), 0o600))
	// Upgrade resolves the target before replacement, including symlinks in
	// the temporary root. Keep the raw input but compare canonical paths.
	canonicalTarget, err := filepath.EvalSymlinks(target)
	require.NoError(t, err)
	payload := "verified fixture payload; never executed\n"
	checksum := fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(payload)), asset)
	var requested []string
	client := &http.Client{Transport: edgeTransport(func(r *http.Request) (*http.Response, error) {
		requested = append(requested, r.URL.String())
		var body string
		switch r.URL.String() {
		case "https://downloads.invalid/fixture/repo/releases/download/v2.0.0/checksums.txt":
			body = checksum
		case "https://downloads.invalid/fixture/repo/releases/download/v2.0.0/" + asset:
			body = payload
		default:
			return nil, fmt.Errorf("unexpected fixture download: %s", r.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	var out bytes.Buffer
	result, err := Upgrade(context.Background(), UpgradeOptions{
		CurrentVersion: "v1.0.0", Repo: "fixture/repo", Checker: &stubChecker{version: "v2.0.0"},
		DownloadBaseURL: "https://downloads.invalid", HTTPClient: client, ExePath: target, Out: &out,
	})
	require.ErrorContains(t, err, "replace binary")
	var renameErr *os.LinkError
	require.ErrorAs(t, err, &renameErr)
	require.Equal(t, "rename", renameErr.Op)
	require.Equal(t, canonicalTarget, renameErr.New)
	require.Equal(t, filepath.Dir(canonicalTarget), filepath.Dir(renameErr.Old))
	require.True(t, strings.HasPrefix(filepath.Base(renameErr.Old), ".javinizer-upgrade-"))
	require.NoFileExists(t, renameErr.Old, "failed install must remove its verified staging file")
	require.NotNil(t, result)
	require.False(t, result.Upgraded)
	require.False(t, result.UpToDate)
	require.False(t, result.Handoff)
	require.Equal(t, "v2.0.0", result.LatestVersion)
	require.Equal(t, asset, result.AssetName)
	require.Equal(t, []string{
		"https://downloads.invalid/fixture/repo/releases/download/v2.0.0/checksums.txt",
		"https://downloads.invalid/fixture/repo/releases/download/v2.0.0/" + asset,
	}, requested)
	require.Contains(t, out.String(), "Installing...\n", "download, checksum verification and chmod must precede the rename failure")
	require.NotContains(t, out.String(), "Upgraded to")
	retained, err := os.ReadFile(sentinel)
	require.NoError(t, err)
	require.Equal(t, "preserve existing directory", string(retained))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "no staging file or backup should remain")
	require.Equal(t, "javinizer", entries[0].Name())
	require.True(t, entries[0].IsDir())
}

// countingChecker is a stub update.Checker that records how many times the
// latest version was queried. It returns a fixed version immediately and never
// touches the network, so tests depending on it are hermetic.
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

// newStubService builds a hermetic service backed by a countingChecker and a
// temp-dir cache path, so tests neither hit the network nor write to the real
// data directory.
func newStubService(t *testing.T, enabled bool) (*Service, *countingChecker) {
	t.Helper()
	chk := &countingChecker{}
	svc := NewServiceWithOptions(UpdateConfig{
		Enabled:                   enabled,
		VersionCheckIntervalHours: 24,
	}, ServiceOptions{
		Checker:   chk,
		StatePath: filepath.Join(t.TempDir(), "update_cache.json"),
	})
	return svc, chk
}

// TestNewServiceWithOptions_InjectsCheckerAndStatePath verifies the injected
// checker is actually used by ForceCheck and that state is written to the
// overridden temp-dir path (not the real data directory).
func TestNewServiceWithOptions_InjectsCheckerAndStatePath(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "update_cache.json")
	chk := &countingChecker{version: &versionInfo{Version: "v9.9.9", TagName: "v9.9.9"}}
	svc := NewServiceWithOptions(UpdateConfig{Enabled: true, VersionCheckIntervalHours: 24}, ServiceOptions{
		Checker:   chk,
		StatePath: statePath,
	})

	assert.Equal(t, statePath, svc.statePath)

	state, err := svc.ForceCheck(context.Background())
	require.NoError(t, err)
	require.NotNil(t, state)
	assert.Equal(t, "v9.9.9", state.Version)
	assert.Equal(t, 1, chk.callsCount(), "injected checker must be used")

	// State must be persisted to the overridden temp path, proving tests do
	// not touch the real on-disk cache.
	_, err = os.Stat(statePath)
	assert.NoError(t, err, "update cache written to temp StatePath")
}

// TestService_StartBackgroundCheck_StubTickerFiresOnInterval covers AC (b): the
// background ticker queries the stub on each tick. StartBackgroundCheck does
// not fire an immediate check, so every observed call corresponds to a tick.
func TestService_StartBackgroundCheck_StubTickerFiresOnInterval(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	svc, chk := newStubService(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := svc.StartBackgroundCheck(ctx, 30*time.Millisecond)

	require.Eventually(t, func() bool { return chk.callsCount() >= 3 }, 2*time.Second, 10*time.Millisecond,
		"background ticker must fire multiple times on interval")

	// Join before return so goleak sees the goroutine deterministically exited
	// and t.TempDir cleanup cannot race an in-flight state write.
	cancel()
	<-done
}

// TestService_StartBackgroundCheck_StubDisabledNoCalls covers AC (d): when the
// service is disabled, StartBackgroundCheck starts no goroutine and never
// queries the checker.
func TestService_StartBackgroundCheck_StubDisabledNoCalls(t *testing.T) {
	svc, chk := newStubService(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := svc.StartBackgroundCheck(ctx, 20*time.Millisecond)

	time.Sleep(120 * time.Millisecond)
	assert.Equal(t, 0, chk.callsCount(),
		"disabled service must not start the background checker")

	// A disabled service returns an already-closed done channel; the join must
	// not block (otherwise this test hangs until the go test timeout).
	<-done
}
