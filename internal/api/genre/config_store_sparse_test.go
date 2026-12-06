package genre

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func TestRuntimeGenreConfigStore_PersistsSparseWithoutEnvLeaks(t *testing.T) {
	t.Setenv("LOG_LEVEL", "debug")

	diskCfg := config.DefaultConfig(nil, nil)
	diskCfg.Logging.Level = "info"
	diskCfg.Metadata.IgnoreGenres = []string{"Sample"}
	runtimeCfg := diskCfg.Clone()
	config.ApplyEnvironmentOverrides(runtimeCfg)

	rt := core.NewAPIRuntime(&core.APIDeps{})
	rt.SetConfig(runtimeCfg)
	rt.SetInitialConfigs(runtimeCfg, diskCfg)
	rt.EnsureRuntime()

	configFile := filepath.Join(t.TempDir(), "config.yaml")
	store := NewRuntimeGenreConfigStore(rt, configFile)

	require.NoError(t, store.SetIgnoreGenres(context.Background(), []string{"VR"}))

	raw, err := os.ReadFile(configFile)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "VR")
	assert.NotContains(t, string(raw), "level: debug", "env override must not leak into persisted config.yaml")

	assert.Equal(t, "debug", rt.Deps().CoreDeps.GetConfig().Logging.Level)
	assert.Equal(t, []string{"VR"}, rt.Deps().CoreDeps.GetConfig().Metadata.IgnoreGenres)
	assert.Equal(t, "info", rt.DiskConfigSnapshot().Logging.Level)
	assert.Equal(t, []string{"VR"}, rt.DiskConfigSnapshot().Metadata.IgnoreGenres)
}

func TestRuntimeGenreConfigStore_SparseSaveContextError(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	reg.Register(scraperutil.ScraperRegistration{Name: "proxy"})

	rt := core.NewAPIRuntime(&core.APIDeps{
		CoreDeps: &commandutil.CoreDeps{ScraperRegistry: reg},
	})
	rt.SetConfig(newTestConfig())
	rt.EnsureRuntime()

	store := NewRuntimeGenreConfigStore(rt, filepath.Join(t.TempDir(), "config.yaml"))
	err := store.SetIgnoreGenres(context.Background(), []string{"VR"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to prepare genre config save")
}

func TestRuntimeGenreConfigStore_PreservesFinalizedSparseScraperDefaults(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte("config_version: 3\nscrapers:\n  r18dev:\n    rate_limit: 500\n"), 0o644))

	diskCfg, err := config.Load(configFile)
	require.NoError(t, err)

	reg := scraperutil.NewScraperRegistry()
	reg.Register(scraperutil.ScraperRegistration{
		Name:     "r18dev",
		Defaults: models.ScraperSettings{Enabled: true, RateLimit: 1000},
	})

	runtimeCfg := diskCfg.Clone()
	require.NoError(t, runtimeCfg.Scrapers.Finalize(reg))

	rt := core.NewAPIRuntime(&core.APIDeps{
		CoreDeps: &commandutil.CoreDeps{ScraperRegistry: reg},
	})
	rt.SetInitialConfigs(runtimeCfg, diskCfg)
	rt.EnsureRuntime()

	store := NewRuntimeGenreConfigStore(rt, configFile)
	require.NoError(t, store.SetIgnoreGenres(context.Background(), []string{"VR"}))

	published := rt.Deps().CoreDeps.GetConfig()
	assert.True(t, published.Scrapers.ResolvedSettings("r18dev").Enabled)
	assert.Equal(t, 500, published.Scrapers.ResolvedSettings("r18dev").RateLimit)

	encoded, err := json.Marshal(&published.Scrapers)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	r18dev, ok := decoded["r18dev"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, true, r18dev["enabled"])

	raw, err := os.ReadFile(configFile)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "enabled: false")
}
