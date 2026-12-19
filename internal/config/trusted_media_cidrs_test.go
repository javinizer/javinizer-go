package config

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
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

func TestTrustedMediaCIDRsYAMLRoundTrip(t *testing.T) {
	var parsed ScrapersConfig
	require.NoError(t, yaml.Unmarshal([]byte("trusted_media_cidrs:\n  - 10.0.3.0/24\n  - 198.18.0.0/15\n"), &parsed))
	assert.Equal(t, []string{"10.0.3.0/24", "198.18.0.0/15"}, parsed.TrustedMediaCIDRs)

	encoded, err := yaml.Marshal(&parsed)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), "trusted_media_cidrs:")
	assert.Contains(t, string(encoded), "10.0.3.0/24")

	var reloaded ScrapersConfig
	require.NoError(t, yaml.Unmarshal(encoded, &reloaded))
	assert.Equal(t, []string{"10.0.3.0/24", "198.18.0.0/15"}, reloaded.TrustedMediaCIDRs)

	require.NoError(t, yaml.Unmarshal([]byte("trusted_media_cidrs: null\n"), &parsed))
	assert.Nil(t, parsed.TrustedMediaCIDRs)

	emptyEncoded, err := yaml.Marshal(&parsed)
	require.NoError(t, err)
	assert.Contains(t, string(emptyEncoded), "trusted_media_cidrs:")

	err = yaml.Unmarshal([]byte("trusted_media_cidrs: 10.0.3.0/24\n"), &parsed)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "trusted_media_cidrs must be an array of strings")
}

func TestTrustedMediaCIDRsJSONRoundTrip(t *testing.T) {
	var parsed ScrapersConfig
	require.NoError(t, json.Unmarshal([]byte(`{"trusted_media_cidrs":["10.0.3.0/24","198.18.0.0/15"]}`), &parsed))
	assert.Equal(t, []string{"10.0.3.0/24", "198.18.0.0/15"}, parsed.TrustedMediaCIDRs)

	encoded, err := json.Marshal(&parsed)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"trusted_media_cidrs":["10.0.3.0/24","198.18.0.0/15"]`)

	var reloaded ScrapersConfig
	require.NoError(t, json.Unmarshal(encoded, &reloaded))
	assert.Equal(t, []string{"10.0.3.0/24", "198.18.0.0/15"}, reloaded.TrustedMediaCIDRs)

	empty := ScrapersConfig{}
	emptyEncoded, err := json.Marshal(&empty)
	require.NoError(t, err)
	assert.Contains(t, string(emptyEncoded), `"trusted_media_cidrs":null`)

	err = json.Unmarshal([]byte(`{"trusted_media_cidrs":"10.0.3.0/24"}`), &parsed)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "trusted_media_cidrs must be an array of strings")
}

func TestTrustedMediaCIDRsSaveSparseClear(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	storage := NewConfigStorage(nil, nil)
	ctx, err := BuildSparseSaveContextWithScrapers(nil, nil)
	require.NoError(t, err)

	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.TrustedMediaCIDRs = []string{"10.0.3.0/24"}
	require.NoError(t, storage.SaveSparse(cfg, cfgPath, ctx))

	loaded, err := Load(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, []string{"10.0.3.0/24"}, loaded.Scrapers.TrustedMediaCIDRs)

	cfg.Scrapers.TrustedMediaCIDRs = nil
	require.NoError(t, storage.SaveSparse(cfg, cfgPath, ctx))

	cleared, err := Load(cfgPath)
	require.NoError(t, err)
	assert.Empty(t, cleared.Scrapers.TrustedMediaCIDRs)
}
