package config

import (
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSaveSparse_ProxyProfilesRoundTripPreservesDefaultEmptyProfiles(t *testing.T) {
	t.Parallel()

	t.Run("adding custom profile keeps empty default main profile loadable", func(t *testing.T) {
		t.Parallel()
		fs := afero.NewMemMapFs()
		cs := NewConfigStorage(fs, func(string) (func(), error) { return func() {}, nil })
		cfgPath := filepath.Join("/cfg", "config.yaml")

		cfg := DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy.Profiles["work"] = models.ProxyProfile{URL: "http://127.0.0.1:8080"}

		require.NoError(t, cs.SaveSparse(cfg, cfgPath, SparseSaveContext{}))

		loaded, err := cs.Load(cfgPath)
		require.NoError(t, err)
		_, err = Prepare(loaded)
		require.NoError(t, err, "reloaded config must pass Prepare without unknown default_profile error")
		assert.Contains(t, loaded.Scrapers.Proxy.Profiles, "main")
		assert.Contains(t, loaded.Scrapers.Proxy.Profiles, "backup")
		assert.Equal(t, "http://127.0.0.1:8080", loaded.Scrapers.Proxy.Profiles["work"].URL)
	})

	t.Run("deleting backup while keeping empty default main preserves main", func(t *testing.T) {
		t.Parallel()
		fs := afero.NewMemMapFs()
		cs := NewConfigStorage(fs, func(string) (func(), error) { return func() {}, nil })
		cfgPath := filepath.Join("/cfg", "config.yaml")

		cfg := DefaultConfig(nil, nil)
		delete(cfg.Scrapers.Proxy.Profiles, "backup")

		require.NoError(t, cs.SaveSparse(cfg, cfgPath, SparseSaveContext{}))

		loaded, err := cs.Load(cfgPath)
		require.NoError(t, err)
		_, err = Prepare(loaded)
		require.NoError(t, err)
		assert.Contains(t, loaded.Scrapers.Proxy.Profiles, "main")
		assert.NotContains(t, loaded.Scrapers.Proxy.Profiles, "backup")
	})

	t.Run("clearing all profiles persists empty map instead of resurrecting defaults", func(t *testing.T) {
		t.Parallel()
		fs := afero.NewMemMapFs()
		cs := NewConfigStorage(fs, func(string) (func(), error) { return func() {}, nil })
		cfgPath := filepath.Join("/cfg", "config.yaml")

		cfg := DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy.DefaultProfile = ""
		cfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{}

		require.NoError(t, cs.SaveSparse(cfg, cfgPath, SparseSaveContext{}))

		loaded, err := cs.Load(cfgPath)
		require.NoError(t, err)
		assert.Empty(t, loaded.Scrapers.Proxy.Profiles)
	})
}
