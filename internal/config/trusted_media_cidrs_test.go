package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTrustedMediaCIDRsValidationAndClone(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.TrustedMediaCIDRs = []string{"10.0.3.0/24", "198.18.0.0/15"}
	require.NoError(t, ValidateConfig(cfg))

	cloned := cfg.Clone()
	cloned.Scrapers.TrustedMediaCIDRs[0] = "10.9.9.0/24"
	assert.Equal(t, "10.0.3.0/24", cfg.Scrapers.TrustedMediaCIDRs[0])

	badCfg := DefaultConfig(nil, nil)
	badCfg.Scrapers.TrustedMediaCIDRs = []string{"127.0.0.0/8"}
	err := ValidateConfig(badCfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "scrapers.trusted_media_cidrs")
}
