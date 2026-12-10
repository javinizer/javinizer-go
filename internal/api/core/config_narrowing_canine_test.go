package core

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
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
