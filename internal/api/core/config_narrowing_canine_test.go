package core

import (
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
