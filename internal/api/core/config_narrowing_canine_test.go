package core

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPIConfig_MatcherConfig_CanineFieldsPropagated(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Matching.RegexEnabled = true
	cfg.Matching.RegexPattern = `^([A-Z]+-\d+)`
	cfg.Matching.Strategy = "canine"
	cfg.Matching.CanineModelPath = "/models/canine_int8.safetensors"

	apiCfg := ConfigFromAppConfig(cfg)
	narrow := apiCfg.MatcherConfig()
	require.NotNil(t, narrow)
	assert.True(t, narrow.RegexEnabled)
	assert.Equal(t, `^([A-Z]+-\d+)`, narrow.RegexPattern)
	assert.Equal(t, "canine", narrow.Strategy)
	assert.Equal(t, "/models/canine_int8.safetensors", narrow.CanineModelPath)
}

func TestAPIRuntime_ReloadConfig_RejectsMissingOrCorruptCanineModel(t *testing.T) {
	baseCfg := config.DefaultConfig(nil, nil)
	rt := newHotReloadRaceRuntime(t, baseCfg)

	missingCfg := config.DefaultConfig(nil, nil)
	missingCfg.Matching.Strategy = "canine"
	missingCfg.Matching.CanineModelPath = filepath.Join(t.TempDir(), "missing.safetensors")

	err := rt.ReloadConfig(missingCfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid matcher config")
	assert.Equal(t, "regex", rt.GetAPIConfig().MatcherConfig().Strategy)

	corruptPath := filepath.Join(t.TempDir(), "corrupt.safetensors")
	require.NoError(t, os.WriteFile(corruptPath, []byte("not-a-safetensors"), 0600))
	corruptCfg := config.DefaultConfig(nil, nil)
	corruptCfg.Matching.Strategy = "canine"
	corruptCfg.Matching.CanineModelPath = corruptPath

	err = rt.ReloadConfig(corruptCfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid matcher config")
	assert.Equal(t, "regex", rt.GetAPIConfig().MatcherConfig().Strategy)
}

func TestBootstrapAPI_RejectsMissingOrCorruptCanineModel(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = ":memory:"
	cfg.System.TempDir = t.TempDir()
	cfg.System.VersionCheckEnabled = false
	cfg.Matching.Strategy = "canine"
	cfg.Matching.CanineModelPath = filepath.Join(t.TempDir(), "missing.safetensors")

	deps, rt, err := BootstrapAPI(cfg, "", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid matcher config")
	assert.Nil(t, deps)
	assert.Nil(t, rt)

	corruptPath := filepath.Join(t.TempDir(), "corrupt.safetensors")
	require.NoError(t, os.WriteFile(corruptPath, []byte("not-a-safetensors"), 0600))
	cfg.Matching.CanineModelPath = corruptPath

	deps, rt, err = BootstrapAPIWithOpts(cfg, "", nil, &commandutil.DependenciesOptions{
		ScraperRegistry: scraperutil.NewScraperRegistry(),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid matcher config")
	assert.Nil(t, deps)
	assert.Nil(t, rt)
}

func TestSnapshotForProfile_AndStrictMatcher_RejectMissingCanineModel(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Matching.Strategy = "canine"
	cfg.Matching.CanineModelPath = filepath.Join(t.TempDir(), "missing.safetensors")

	_, err := newMatcherFromAPIConfigStrict(ConfigFromAppConfig(cfg))
	require.Error(t, err)

	rt, repo, _ := setupProfileRuntime(t, cfg)
	goodDisplay := "<ID>"
	createTestProfile(t, repo, &profile.Profile{
		ID:   "prof-canine-missing",
		Slug: "canine-missing",
		Name: "Canine Missing",
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{
				NFO: &profile.NFOOverride{DisplayTitle: &goodDisplay},
			},
		},
	})

	snap, err := rt.SnapshotForProfile(context.Background(), "prof-canine-missing")
	require.NoError(t, err)
	wf, wfErr := snap.WorkflowFactory()
	assert.Nil(t, wf)
	assert.Error(t, wfErr)
	assert.Nil(t, snap.BatchJobFactory())
}
