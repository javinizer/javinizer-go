package update

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/version"
)

func TestService_GetStatus_RecomputesAvailableAfterUpgradeAndPolicyToggle(t *testing.T) {
	origVersion := version.Version
	t.Cleanup(func() { version.Version = origVersion })

	t.Run("clears stale available after upgrading to cached version", func(t *testing.T) {
		version.Version = "v2.0.0"
		statePath := filepath.Join(t.TempDir(), "state.json")
		store := newStateStore(statePath, 24*time.Hour)
		require.NoError(t, store.SaveState(&updateState{
			Version:   "v2.0.0",
			CheckedAt: time.Now().UTC().Format(time.RFC3339),
			Available: true,
			Source:    UpdateSourceFresh,
		}))

		svc := NewServiceWithOptions(UpdateConfig{Enabled: true, VersionCheckIntervalHours: 24}, ServiceOptions{StatePath: statePath})
		t.Cleanup(svc.Wait)
		got, err := svc.GetStatus(context.Background())
		require.NoError(t, err)
		assert.False(t, got.Available)
	})

	t.Run("honors stable_only toggle on cached prerelease", func(t *testing.T) {
		version.Version = "v1.0.0"
		statePath := filepath.Join(t.TempDir(), "state.json")
		store := newStateStore(statePath, 24*time.Hour)
		require.NoError(t, store.SaveState(&updateState{
			Version:    "v2.0.0-rc1",
			CheckedAt:  time.Now().UTC().Format(time.RFC3339),
			Available:  true,
			Prerelease: true,
			Source:     UpdateSourceFresh,
		}))

		stableSvc := NewServiceWithOptions(UpdateConfig{Enabled: true, VersionCheckIntervalHours: 24, StableOnly: true}, ServiceOptions{StatePath: statePath})
		t.Cleanup(stableSvc.Wait)
		got, err := stableSvc.GetStatus(context.Background())
		require.NoError(t, err)
		assert.False(t, got.Available)

		preSvc := NewServiceWithOptions(UpdateConfig{Enabled: true, VersionCheckIntervalHours: 24, StableOnly: false}, ServiceOptions{StatePath: statePath})
		t.Cleanup(preSvc.Wait)
		gotPre, err := preSvc.GetStatus(context.Background())
		require.NoError(t, err)
		assert.True(t, gotPre.Available)
	})

	t.Run("empty cached version is never available", func(t *testing.T) {
		version.Version = "v1.0.0"
		statePath := filepath.Join(t.TempDir(), "state.json")
		store := newStateStore(statePath, 24*time.Hour)
		require.NoError(t, store.SaveState(&updateState{
			Version:   "",
			CheckedAt: time.Now().UTC().Format(time.RFC3339),
			Available: true,
			Source:    UpdateSourceFresh,
		}))

		svc := NewServiceWithOptions(UpdateConfig{Enabled: true, VersionCheckIntervalHours: 24}, ServiceOptions{StatePath: statePath})
		t.Cleanup(svc.Wait)
		got, err := svc.GetStatus(context.Background())
		require.NoError(t, err)
		assert.False(t, got.Available)
	})

	t.Run("force check error fallback recomputes available", func(t *testing.T) {
		version.Version = "v2.0.0"
		statePath := filepath.Join(t.TempDir(), "state.json")
		store := newStateStore(statePath, 24*time.Hour)
		require.NoError(t, store.SaveState(&updateState{
			Version:   "v2.0.0",
			CheckedAt: time.Now().UTC().Format(time.RFC3339),
			Available: true,
			Source:    UpdateSourceFresh,
		}))

		svc := NewServiceWithOptions(
			UpdateConfig{Enabled: true, VersionCheckIntervalHours: 24},
			ServiceOptions{StatePath: statePath, Checker: &failingStubChecker{err: errors.New("network down")}},
		)
		got, err := svc.ForceCheck(context.Background())
		require.NoError(t, err)
		assert.False(t, got.Available)
		assert.Equal(t, UpdateSourceCached, got.Source)
	})
}

type failingStubChecker struct{ err error }

func (c *failingStubChecker) CheckLatestVersion(context.Context) (*VersionInfo, error) {
	return nil, c.err
}

func TestGitHubChecker_FiltersDraftsAndReadsPrereleaseFlag(t *testing.T) {
	t.Run("getRecentReleaseInfos skips drafts and empty entries and honors prerelease json flag", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", `"etag-1"`)
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"tag_name": "v9.9.9", "name": "Draft Release", "draft": true, "prerelease": false},
				{"tag_name": "", "name": "", "draft": false, "prerelease": false},
				{"tag_name": "v2.0.0", "name": "Unlabeled RC", "draft": false, "prerelease": true, "published_at": "2026-01-01T00:00:00Z"},
				{"tag_name": "", "name": "v1.9.0", "draft": false, "prerelease": false},
			})
		}))
		defer srv.Close()

		chk := newGitHubCheckerWithBaseURL("owner/repo", srv.URL)
		infos, etag, err := chk.getRecentReleaseInfos(context.Background(), 10)
		require.NoError(t, err)
		assert.Equal(t, `"etag-1"`, etag)
		require.Len(t, infos, 2)
		assert.Equal(t, "v2.0.0", infos[0].Version)
		assert.Equal(t, "v2.0.0", infos[0].TagName)
		assert.True(t, infos[0].Prerelease)
		assert.Equal(t, "v1.9.0", infos[1].Version)
		assert.Equal(t, "v1.9.0", infos[1].TagName)
		assert.False(t, infos[1].Prerelease)
	})

	t.Run("checkForUpdateWithChecker skips prerelease-flagged non-hyphen tag when stable only", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/repos/owner/repo/releases/latest" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"tag_name": "v3.0.0", "draft": true, "prerelease": false},
				{"tag_name": "v2.0.0", "draft": false, "prerelease": true},
				{"tag_name": "v1.5.0", "draft": false, "prerelease": false},
			})
		}))
		defer srv.Close()

		chk := newGitHubCheckerWithBaseURL("owner/repo", srv.URL)
		info, available, err := checkForUpdateWithChecker(context.Background(), "v1.0.0", false, chk)
		require.NoError(t, err)
		assert.True(t, available)
		require.NotNil(t, info)
		assert.Equal(t, "v1.5.0", info.Version)
		assert.False(t, info.Prerelease)
	})
}
