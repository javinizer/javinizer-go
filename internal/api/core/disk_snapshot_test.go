package core

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiskConfigSnapshot_NotSetReturnsNil(t *testing.T) {
	rt := NewAPIRuntime(&APIDeps{})
	assert.Nil(t, rt.DiskConfigSnapshot())
}

func TestDiskConfigSnapshot_AfterSetInitialConfigsReturnsClone(t *testing.T) {
	rt := NewAPIRuntime(&APIDeps{})
	cfg := config.DefaultConfig(nil, nil)
	rt.SetInitialConfigs(cfg, cfg.Clone())

	snap := rt.DiskConfigSnapshot()
	require.NotNil(t, snap)
	assert.Equal(t, cfg.ConfigVersion, snap.ConfigVersion)

	// Mutating the returned snapshot must not affect the stored one.
	snap.ConfigVersion = 9999
	snap2 := rt.DiskConfigSnapshot()
	require.NotNil(t, snap2)
	assert.NotEqual(t, 9999, snap2.ConfigVersion)
}

func TestSetInitialConfigs_NilDiskCfgSetsSnapshotNil(t *testing.T) {
	rt := NewAPIRuntime(&APIDeps{})
	rt.SetInitialConfigs(nil, nil)
	assert.Nil(t, rt.DiskConfigSnapshot())
}

func TestSetInitialConfigs_NilDepsSkipsConfigPublish(t *testing.T) {
	deps := &APIDeps{}
	rt := NewAPIRuntime(deps)
	disk := config.DefaultConfig(nil, nil)
	rt.SetInitialConfigs(nil, disk)
	snap := rt.DiskConfigSnapshot()
	require.NotNil(t, snap)
}

func TestPublishPersistedConfigAndSparseSaveContext(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	reg.Register(scraperutil.ScraperRegistration{
		Name:     "r18dev",
		Defaults: models.ScraperSettings{Enabled: true},
	})
	rt := NewAPIRuntime(&APIDeps{
		CoreDeps: &commandutil.CoreDeps{ScraperRegistry: reg},
	})
	diskCfg := config.DefaultConfig(nil, nil)
	diskCfg.Logging.Level = "info"
	r18Override := &models.ScraperSettings{RateLimit: 500}
	r18Override.SetEnabledPresence(false)
	diskCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"r18dev": r18Override,
	}
	runtimeCfg := diskCfg.Clone()
	runtimeCfg.Logging.Level = "debug"

	rt.PublishPersistedConfig(runtimeCfg, diskCfg)

	published := rt.Deps().CoreDeps.GetConfig()
	assert.Equal(t, "debug", published.Logging.Level)
	assert.True(t, published.Scrapers.ResolvedSettings("r18dev").Enabled)
	assert.Equal(t, 500, published.Scrapers.ResolvedSettings("r18dev").RateLimit)
	assert.Equal(t, "info", rt.DiskConfigSnapshot().Logging.Level)

	sparseCtx, err := rt.SparseSaveContext()
	require.NoError(t, err)
	assert.True(t, sparseCtx.KnownScraperNames["r18dev"])

	reg.Register(scraperutil.ScraperRegistration{Name: "proxy"})
	_, err = rt.SparseSaveContext()
	require.Error(t, err)
}

func TestPublishPersistedConfig_WithoutRegistry(t *testing.T) {
	rt := NewAPIRuntime(&APIDeps{
		CoreDeps: &commandutil.CoreDeps{},
	})
	diskCfg := config.DefaultConfig(nil, nil)
	runtimeCfg := diskCfg.Clone()

	rt.PublishPersistedConfig(runtimeCfg, diskCfg)
	assert.NotNil(t, rt.Deps().CoreDeps.GetConfig())

	sparseCtx, err := rt.SparseSaveContext()
	require.NoError(t, err)
	assert.Empty(t, sparseCtx.KnownScraperNames)
}
