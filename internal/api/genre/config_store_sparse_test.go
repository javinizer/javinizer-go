package genre

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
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
