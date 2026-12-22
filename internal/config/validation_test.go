package config

import (
	"encoding/json"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestValidateProxyProfileRef(t *testing.T) {
	profiles := map[string]models.ProxyProfile{
		"main": {URL: "http://proxy:8080"},
	}

	t.Run("nil proxy config is valid", func(t *testing.T) {
		assert.NoError(t, validateProxyProfileRef("test.proxy", nil, profiles))
	})

	t.Run("disabled proxy is valid", func(t *testing.T) {
		cfg := &models.ProxyConfig{Enabled: false}
		assert.NoError(t, validateProxyProfileRef("test.proxy", cfg, profiles))
	})

	t.Run("enabled with valid profile is valid", func(t *testing.T) {
		cfg := &models.ProxyConfig{Enabled: true, Profile: "main"}
		assert.NoError(t, validateProxyProfileRef("test.proxy", cfg, profiles))
	})

	t.Run("enabled with unknown profile returns error", func(t *testing.T) {
		cfg := &models.ProxyConfig{Enabled: true, Profile: "nonexistent"}
		err := validateProxyProfileRef("test.proxy", cfg, profiles)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "unknown profile")
	})

	t.Run("enabled with empty profile is valid (inherit mode)", func(t *testing.T) {
		cfg := &models.ProxyConfig{Enabled: true, Profile: ""}
		assert.NoError(t, validateProxyProfileRef("test.proxy", cfg, profiles))
	})
}

func TestValidateTranslationProviderExcludingCredentials_NilConfig(t *testing.T) {
	assert.NoError(t, validateTranslationProviderExcludingCredentials(nil))
}

func TestValidateTranslationProvider_NilConfig(t *testing.T) {
	assert.NoError(t, ValidateTranslationProvider(nil))
}

func TestValidateConfigExcludingTranslationCredentials_ProxyProfileError(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Proxy.Enabled = true
	cfg.Scrapers.Proxy.DefaultProfile = "missing"
	err := validateConfigExcludingTranslationCredentials(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "default_profile")
}

// validateFnTestResolver is a resolver whose GetValidateFn returns a real
// closure for a configured scraper name, so ValidateScraperOverrides can
// exercise the scraper-specific validation dispatch path.
type validateFnTestResolver struct {
	staticTestConfigResolver
	validateFns map[string]func(*models.ScraperSettings) error
}

func (r *validateFnTestResolver) GetValidateFn(name string) func(*models.ScraperSettings) error {
	if fn, ok := r.validateFns[name]; ok {
		return fn
	}
	return nil
}

func TestValidateScraperOverrides_NilConfig(t *testing.T) {
	assert.NoError(t, ValidateScraperOverrides(nil))
}

// assertError is a tiny helper to build a sentinel error inline.
func assertError(msg string) error {
	return &validationGapError{msg: msg}
}

type validationGapError struct{ msg string }

func (e *validationGapError) Error() string { return e.msg }

func TestScrapersConfigUnmarshalJSON_InvalidJSON(t *testing.T) {
	var sc ScrapersConfig
	// A JSON array is a valid JSON value but cannot decode into a map, so it
	// reaches the inner json.Unmarshal(data, &raw) call and fails there.
	err := json.Unmarshal([]byte("[]"), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to unmarshal scrapers config")
}

func TestScrapersConfigUnmarshalJSON_UserAgentWrongType(t *testing.T) {
	var sc ScrapersConfig
	err := json.Unmarshal([]byte(`{"user_agent": 123}`), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "user_agent must be a string")
}

func TestScrapersConfigUnmarshalJSON_RefererWrongType(t *testing.T) {
	var sc ScrapersConfig
	err := json.Unmarshal([]byte(`{"referer": 123}`), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "referer must be a string")
}

func TestScrapersConfigUnmarshalJSON_TimeoutSecondsWrongType(t *testing.T) {
	var sc ScrapersConfig
	err := json.Unmarshal([]byte(`{"timeout_seconds": "nope"}`), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "timeout_seconds must be an integer")
}

func TestScrapersConfigUnmarshalJSON_RequestTimeoutSecondsWrongType(t *testing.T) {
	var sc ScrapersConfig
	err := json.Unmarshal([]byte(`{"request_timeout_seconds": "nope"}`), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "request_timeout_seconds must be an integer")
}

func TestScrapersConfigUnmarshalJSON_PriorityWrongType(t *testing.T) {
	var sc ScrapersConfig
	err := json.Unmarshal([]byte(`{"priority": "not-an-array"}`), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "priority must be an array of strings")
}

func TestScrapersConfigUnmarshalJSON_ProxyWrongType(t *testing.T) {
	var sc ScrapersConfig
	err := json.Unmarshal([]byte(`{"proxy": "not-an-object"}`), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to unmarshal proxy")
}

func TestScrapersConfigUnmarshalJSON_FlareSolverrWrongType(t *testing.T) {
	var sc ScrapersConfig
	err := json.Unmarshal([]byte(`{"flaresolverr": "not-an-object"}`), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to unmarshal flaresolverr")
}

func TestScrapersConfigUnmarshalJSON_ScrapeActressWrongType(t *testing.T) {
	var sc ScrapersConfig
	err := json.Unmarshal([]byte(`{"scrape_actress": "not-a-bool"}`), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "scrape_actress must be a boolean")
}

func TestScrapersConfigUnmarshalJSON_BrowserWrongType(t *testing.T) {
	var sc ScrapersConfig
	err := json.Unmarshal([]byte(`{"browser": "not-an-object"}`), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to unmarshal browser")
}

func TestScrapersConfigUnmarshalJSON_UnknownScraperWithResolver(t *testing.T) {
	var sc ScrapersConfig
	sc.resolver = &staticTestConfigResolver{registered: map[string]bool{"r18dev": true}}
	err := json.Unmarshal([]byte(`{"mystery_scraper": {"enabled": true}}`), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown scraper")
}

func TestScrapersConfigUnmarshalJSON_NullAndEmptyObjectScraperSkipped(t *testing.T) {
	var sc ScrapersConfig
	require.NoError(t, json.Unmarshal([]byte(`{"r18dev": null, "dmm": {}}`), &sc))
	assert.Empty(t, sc.Overrides)
}

func TestScrapersConfigUnmarshalJSON_AliasPathScraperRawDecodeError(t *testing.T) {
	var sc ScrapersConfig
	// rawVal contains the "request_delay" substring so the alias path is taken,
	// but the value is a JSON string (not an object) so decoding into the
	// map[string]json.RawMessage fails at the first alias-path decode.
	err := json.Unmarshal([]byte(`{"r18dev": "request_delay"}`), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to decode config for scraper")
}

func loadScraperCfgForValidation(t *testing.T, src string, resolver models.ScraperConfigResolverInterface) *Config {
	t.Helper()
	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.resolver = resolver
	require.NoError(t, yaml.Unmarshal([]byte(src), cfg))
	cfg.Scrapers.Normalize()
	return cfg
}

func TestValidateScraperOverrides_ResolverAware_ScraperSpecificOmittedEnabledRunsValidateFn(t *testing.T) {
	sentinel := assertError("scraper-specific failure")
	resolver := &validateFnTestResolver{
		staticTestConfigResolver: staticTestConfigResolver{
			registered: map[string]bool{"r18dev": true},
			defaults:   map[string]models.ScraperSettings{"r18dev": {Enabled: true, Language: "en"}},
		},
		validateFns: map[string]func(*models.ScraperSettings) error{
			"r18dev": func(*models.ScraperSettings) error { return sentinel },
		},
	}
	cfg := loadScraperCfgForValidation(t, "scrapers:\n    r18dev:\n        rate_limit: 500\n", resolver)
	err := ValidateScraperOverrides(cfg)
	require.Error(t, err)
	assert.Equal(t, sentinel, err)
}

func TestPrepareForPersistence_NilScraperOverrideFails(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Finalize(NewTestScraperConfigResolverInterface())
	cfg.Scrapers.Priority = []string{"r18dev"}
	cfg.Scrapers.Overrides["r18dev"] = nil
	_, err := PrepareForPersistence(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "config is nil")
}

func TestPrepareForPersistence_InvalidEffectiveScraperFails(t *testing.T) {
	cfg := loadScraperCfgForValidation(t, "scrapers:\n    r18dev:\n        rate_limit: -1\n", newEnabledResolver())
	cfg.Database.Type = "sqlite"
	cfg.Database.DSN = ":memory:"
	cfg.Scrapers.Priority = []string{"r18dev"}
	_, err := PrepareForPersistence(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rate_limit")
}
