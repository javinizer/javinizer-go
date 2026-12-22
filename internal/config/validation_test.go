package config

import (
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperconfig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

type validateFnTestResolver struct {
	staticTestConfigResolver
	validateFns map[string]func(*models.ScraperSettings) error
}

func (r *validateFnTestResolver) GetValidateFn(name string) func(*models.ScraperSettings) error {
	return r.validateFns[name]
}

func assertValidationParity(t *testing.T, cfg *Config, structuralError, runtimeError string) {
	t.Helper()
	before := cfg.Clone()
	for _, entry := range []struct {
		name     string
		validate func(*Config) error
		want     string
	}{
		{"persistence", validateConfigExcludingTranslationCredentials, structuralError},
		{"runtime", ValidateConfig, runtimeError},
	} {
		err := entry.validate(cfg)
		if entry.want == "" {
			require.NoError(t, err, entry.name)
		} else {
			require.EqualError(t, err, entry.want, entry.name)
		}
		assert.Equal(t, before, cfg, "%s validation must not mutate its input", entry.name)
	}
}

func TestValidationParity(t *testing.T) {
	cases := []struct {
		name       string
		invalidate func(*Config)
		message    string
	}{
		{"database type", func(c *Config) { c.Database.Type = "postgres" }, "database.type must be 'sqlite' (currently only sqlite is supported)"},
		{"database dsn", func(c *Config) { c.Database.DSN = " " }, "database.dsn is required"},
		{"scraper timeout", func(c *Config) { c.Scrapers.TimeoutSeconds = 0 }, "scrapers.timeout_seconds must be between 1 and 300"},
		{"request timeout", func(c *Config) { c.Scrapers.RequestTimeoutSeconds = 601 }, "scrapers.request_timeout_seconds must be between 1 and 600"},
		{"flaresolverr", func(c *Config) { c.Scrapers.FlareSolverr.Enabled = true; c.Scrapers.FlareSolverr.URL = "" }, "scrapers.flaresolverr.url is required when flaresolverr is enabled"},
		{"browser", func(c *Config) { c.Scrapers.Browser.Enabled = true; c.Scrapers.Browser.Timeout = 0 }, "scrapers.browser.timeout must be between 1 and 300 seconds"},
		{"referer", func(c *Config) { c.Scrapers.Referer = "ftp://example.test" }, "scrapers.referer must be a valid http(s) URL with a host"},
		{"workers", func(c *Config) { c.Performance.MaxWorkers = 0 }, "performance.max_workers must be between 1 and 100"},
		{"worker timeout", func(c *Config) { c.Performance.WorkerTimeout = 9 }, "performance.worker_timeout must be between 10 and 3600"},
		{"update interval", func(c *Config) { c.Performance.UpdateInterval = 9 }, "performance.update_interval must be between 10 and 5000"},
		{"version interval", func(c *Config) { c.System.VersionCheckIntervalHours = 169 }, "system.version_check_interval_hours must be between 1 and 168 (1 week), or 0 for default"},
		{"cache ttl range", func(c *Config) { c.System.ImageCacheTTLHours = -1 }, "system.image_cache_ttl_hours must be between 0 and 87600 (10 years)"},
		{"cache quota", func(c *Config) { c.System.ImageCacheMaxSizeMB = -1 }, "system.image_cache_max_size_mb must be >= 0 (0 disables the quota)"},
		{"log size", func(c *Config) { c.Logging.MaxSizeMB = -1 }, "logging.max_size_mb must be >= 0"},
		{"log backups", func(c *Config) { c.Logging.MaxBackups = -1 }, "logging.max_backups must be >= 0"},
		{"log age", func(c *Config) { c.Logging.MaxAgeDays = -1 }, "logging.max_age_days must be >= 0"},
		{"review view", func(c *Config) { c.WebUI.DefaultReviewView = "invalid" }, "webui.default_review_view must be one of: detail, grid-poster, grid-cover"},
		{"ui language", func(c *Config) { c.UI.Language = "!" }, `ui.language must be "auto" or a valid BCP 47 tag (e.g. "en", "ja", "zh-Hans", "pt-BR"): language: tag is not well-formed`},
		{"operation mode", func(c *Config) { c.Output.Operation.OperationMode = "invalid" }, `output.operation_mode is invalid: invalid operation mode "invalid" (expected one of: organize, in-place, in-place-norenamefolder, metadata-artwork, preview)`},
		{"scraper override", func(c *Config) { c.Scrapers.Overrides = map[string]*models.ScraperSettings{"r18dev": nil} }, "r18dev: config is nil"},
		{"proxy", func(c *Config) { c.Scrapers.Proxy.Enabled = true; c.Scrapers.Proxy.DefaultProfile = "missing" }, `scrapers.proxy.default_profile references unknown profile "missing"`},
		{"translation", func(c *Config) { c.Metadata.Translation.Enabled = true; c.Metadata.Translation.TimeoutSeconds = 4 }, "metadata.translation.timeout_seconds must be between 5 and 300"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, multiple := range []bool{false, true} {
				cfg := DefaultConfig(nil, nil)
				tc.invalidate(cfg)
				if multiple {
					for _, later := range cases[i+1:] {
						later.invalidate(cfg)
					}
				}
				assertValidationParity(t, cfg, tc.message, tc.message)
			}
		})
	}
	cfgCache := DefaultConfig(nil, nil)
	cfgCache.System.ImageCacheEnabled, cfgCache.System.ImageCacheTTLHours, cfgCache.System.ImageCacheMaxSizeMB = true, 0, -1
	assertValidationParity(t, cfgCache, "system.image_cache_ttl_hours must be >= 1 when image caching is enabled", "system.image_cache_ttl_hours must be >= 1 when image caching is enabled")

	cfgDef := DefaultConfig(nil, nil)
	cfgDef.Database.Type, cfgDef.Scrapers.Referer, cfgDef.Scrapers.Overrides, cfgDef.Output.Operation.OperationMode, cfgDef.System.VersionCheckIntervalHours, cfgDef.WebUI.DefaultReviewView, cfgDef.UI.Language = " ", "", nil, "", 0, "", ""
	assertValidationParity(t, cfgDef, "", "")
	assert.Nil(t, cfgDef.Scrapers.Overrides)

	t.Run("translation", func(t *testing.T) {
		for _, tc := range []struct {
			name            string
			setup           func(*TranslationConfig)
			structuralError string
			runtimeError    string
		}{
			{"disabled skips", func(c *TranslationConfig) { c.Enabled = false; c.Provider = "invalid"; c.TimeoutSeconds = 301 }, "", ""},
			{"default missing key", func(c *TranslationConfig) { c.Provider = " "; c.TimeoutSeconds = 0; c.OpenAI.BaseURL = " " }, "", "metadata.translation.openai.api_key is required when provider=openai"},
			{"timeout before provider", func(c *TranslationConfig) { c.Provider = "invalid"; c.TimeoutSeconds = 4 }, "metadata.translation.timeout_seconds must be between 5 and 300", ""},
			{"unknown provider", func(c *TranslationConfig) { c.Provider = "invalid" }, "metadata.translation.provider must be one of: openai, openai-compatible, anthropic, deepl, google", ""},
			{"openai bad url", func(c *TranslationConfig) { c.OpenAI.BaseURL = "ftp://example.test" }, "metadata.translation.openai.base_url must be a valid http(s) URL", ""},
			{"openai malformed url", func(c *TranslationConfig) { c.OpenAI.BaseURL = "http://%" }, "metadata.translation.openai.base_url must be a valid http(s) URL", ""},
			{"openai key whitespace", func(c *TranslationConfig) { c.OpenAI.APIKey = " \t " }, "", "metadata.translation.openai.api_key is required when provider=openai"},
			{"openai normalized", func(c *TranslationConfig) {
				c.Provider = " OpenAI "
				c.OpenAI.APIKey = "key"
				c.OpenAI.BaseURL = ""
				c.TimeoutSeconds = -1
			}, "", ""},
			{"deepl key", func(c *TranslationConfig) { c.Provider = " DeePL "; c.DeepL.Mode = "" }, "", "metadata.translation.deepl.api_key is required when provider=deepl"},
			{"deepl mode", func(c *TranslationConfig) { c.Provider = "deepl"; c.DeepL.Mode = "bad"; c.DeepL.BaseURL = "bad" }, "metadata.translation.deepl.mode must be either 'free' or 'pro'", ""},
			{"deepl url", func(c *TranslationConfig) { c.Provider = "deepl"; c.DeepL.BaseURL = "bad" }, "metadata.translation.deepl.base_url must be a valid http(s) URL", ""},
			{"deepl pro", func(c *TranslationConfig) {
				c.Provider = "deepl"
				c.DeepL.Mode = " PRO "
				c.DeepL.APIKey = "key"
				c.DeepL.BaseURL = " https://example.test "
			}, "", ""},
			{"google default free", func(c *TranslationConfig) { c.Provider = "google"; c.Google.Mode = "" }, "", ""},
			{"google free", func(c *TranslationConfig) { c.Provider = " GOOGLE "; c.Google.Mode = " FREE " }, "", ""},
			{"google paid key", func(c *TranslationConfig) { c.Provider = " GOOGLE "; c.Google.Mode = " PAID "; c.Google.APIKey = " " }, "", "metadata.translation.google.api_key is required when provider=google and mode=paid"},
			{"google paid ok", func(c *TranslationConfig) {
				c.Provider = "google"
				c.Google.Mode = "paid"
				c.Google.APIKey = "key"
				c.Google.BaseURL = "https://example.test"
			}, "", ""},
			{"google mode", func(c *TranslationConfig) { c.Provider = "google"; c.Google.Mode = "bad"; c.Google.BaseURL = "bad" }, "metadata.translation.google.mode must be either 'free' or 'paid'", ""},
			{"google url", func(c *TranslationConfig) { c.Provider = "google"; c.Google.Mode = "paid"; c.Google.BaseURL = "bad" }, "metadata.translation.google.base_url must be a valid http(s) URL", ""},
			{"compat url req", func(c *TranslationConfig) {
				c.Provider = "openai-compatible"
				c.OpenAICompatible.BaseURL = " "
				c.OpenAICompatible.Model = ""
				c.OpenAICompatible.BackendType = "bad"
			}, "metadata.translation.openai_compatible.base_url is required when provider=openai-compatible", ""},
			{"compat url bad", func(c *TranslationConfig) {
				c.Provider = "openai-compatible"
				c.OpenAICompatible.BaseURL = "bad"
				c.OpenAICompatible.Model = ""
			}, "metadata.translation.openai_compatible.base_url must be a valid http(s) URL", ""},
			{"compat model req", func(c *TranslationConfig) {
				c.Provider = "openai-compatible"
				c.OpenAICompatible.BaseURL = "http://localhost:11434/v1"
				c.OpenAICompatible.Model = " "
				c.OpenAICompatible.BackendType = "bad"
			}, "metadata.translation.openai_compatible.model is required when provider=openai-compatible", ""},
			{"compat backend", func(c *TranslationConfig) {
				c.Provider = "openai-compatible"
				c.OpenAICompatible.BaseURL = "http://localhost:11434/v1"
				c.OpenAICompatible.Model = "m"
				c.OpenAICompatible.BackendType = "bad"
			}, "metadata.translation.openai_compatible.backend_type must be one of: auto, vllm, ollama, llama.cpp, other", ""},
			{"compat ok", func(c *TranslationConfig) {
				c.Provider = " OPENAI-COMPATIBLE "
				c.OpenAICompatible.BaseURL = "http://localhost:11434/v1"
				c.OpenAICompatible.Model = "m"
				c.OpenAICompatible.BackendType = "auto"
			}, "", ""},
			{"anthropic url req", func(c *TranslationConfig) {
				c.Provider = "anthropic"
				c.Anthropic.BaseURL = " "
				c.Anthropic.Model = ""
			}, "metadata.translation.anthropic.base_url is required when provider=anthropic", ""},
			{"anthropic url bad", func(c *TranslationConfig) {
				c.Provider = "anthropic"
				c.Anthropic.BaseURL = "bad"
				c.Anthropic.Model = ""
			}, "metadata.translation.anthropic.base_url must be a valid http(s) URL", ""},
			{"anthropic model", func(c *TranslationConfig) { c.Provider = "anthropic"; c.Anthropic.Model = " " }, "metadata.translation.anthropic.model is required when provider=anthropic", ""},
			{"anthropic key req", func(c *TranslationConfig) { c.Provider = " ANTHROPIC "; c.Anthropic.APIKey = " " }, "", "metadata.translation.anthropic.api_key is required when provider=anthropic"},
			{"anthropic ok", func(c *TranslationConfig) { c.Provider = "anthropic"; c.Anthropic.APIKey = "key" }, "", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := DefaultConfig(nil, nil)
				cfg.Metadata.Translation.Enabled = true
				tc.setup(&cfg.Metadata.Translation)
				rtErr := tc.runtimeError
				if tc.structuralError != "" {
					rtErr = tc.structuralError
				}
				assertValidationParity(t, cfg, tc.structuralError, rtErr)
				if tc.structuralError == "" {
					assert.Equal(t, rtErr, errStr(ValidateTranslationProvider(cfg)))
					assert.NoError(t, validateTranslationProviderExcludingCredentials(cfg))
				} else {
					assert.EqualError(t, validateTranslationProviderExcludingCredentials(cfg), tc.structuralError)
					assert.EqualError(t, ValidateTranslationProvider(cfg), rtErr)
				}
			})
		}
	})

	t.Run("persistence then runtime env", func(t *testing.T) {
		for _, tc := range []struct{ provider, mode, keyEnv, missingKey string }{
			{"openai", "", "OPENAI_API_KEY", "metadata.translation.openai.api_key is required when provider=openai"},
			{"deepl", "", "DEEPL_API_KEY", "metadata.translation.deepl.api_key is required when provider=deepl"},
			{"google", "paid", "GOOGLE_TRANSLATE_API_KEY", "metadata.translation.google.api_key is required when provider=google and mode=paid"},
			{"anthropic", "", "ANTHROPIC_API_KEY", "metadata.translation.anthropic.api_key is required when provider=anthropic"},
		} {
			cfg := DefaultConfig(nil, nil)
			cfg.Scrapers.Priority = []string{"r18dev"}
			cfg.Database.Type, cfg.Scrapers.Referer = " SQLITE ", ""
			cfg.Metadata.Translation.Enabled, cfg.Metadata.Translation.Provider, cfg.Metadata.Translation.TimeoutSeconds, cfg.Metadata.Translation.Google.Mode = true, " "+tc.provider+" ", 0, models.GoogleMode(tc.mode)
			changed, err := PrepareForPersistence(cfg)
			require.NoError(t, err)
			assert.True(t, changed)
			assert.Equal(t, "sqlite", cfg.Database.Type)
			assert.Equal(t, dmmBaseURL, cfg.Scrapers.Referer)
			assert.Equal(t, tc.provider, cfg.Metadata.Translation.Provider)
			assert.Equal(t, 60, cfg.Metadata.Translation.TimeoutSeconds)
			changed, err = PrepareForPersistence(cfg)
			require.NoError(t, err)
			assert.False(t, changed)
			_, err = PrepareRuntime(cfg)
			require.EqualError(t, err, "invalid configuration: "+tc.missingKey)
			ApplyEnvironmentOverrides(cfg, func(k string) string {
				if k == tc.keyEnv {
					return " env-key "
				}
				return ""
			})
			changed, err = PrepareRuntime(cfg)
			require.NoError(t, err)
			assert.False(t, changed)
		}
	})
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestValidationHelpersAndNilGuards(t *testing.T) {
	assert.NoError(t, validateTranslationProviderExcludingCredentials(nil))
	assert.NoError(t, ValidateTranslationProvider(nil))
	assert.NoError(t, ValidateScraperOverrides(nil))
	assert.NoError(t, validateProxyProfileConfig(nil))
	assert.NoError(t, validateProxyProfileRef("test.proxy", nil, nil))
	assert.NoError(t, validateProxyProfileRef("test.proxy", &models.ProxyConfig{Enabled: false}, nil))
	assert.NoError(t, validateProxyProfileRef("test.proxy", &models.ProxyConfig{Enabled: true, Profile: "main"}, map[string]models.ProxyProfile{"main": {URL: "http://p:8080"}}))
	assert.NoError(t, validateProxyProfileRef("test.proxy", &models.ProxyConfig{Enabled: true}, map[string]models.ProxyProfile{"main": {URL: "http://p:8080"}}))
	assert.ErrorContains(t, validateProxyProfileRef("test.proxy", &models.ProxyConfig{Enabled: true, Profile: "nonexistent"}, map[string]models.ProxyProfile{"main": {URL: "http://p:8080"}}), "unknown profile")

	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Proxy.Enabled, cfg.Scrapers.Proxy.DefaultProfile = true, ""
	assert.ErrorContains(t, validateProxyProfileConfig(cfg), "default_profile is required")
	cfg.Scrapers.Proxy.DefaultProfile = "missing"
	assert.ErrorContains(t, validateProxyProfileConfig(cfg), "references unknown profile")
	assert.ErrorContains(t, validateConfigExcludingTranslationCredentials(cfg), "default_profile")
	cfg.Scrapers.Proxy.DefaultProfile = "main"
	assert.NoError(t, validateProxyProfileConfig(cfg))
	cfg.Output.Download.DownloadTimeout = -1
	assert.ErrorContains(t, validateProxyProfileConfig(cfg), "download_timeout must be >= 0")

	for _, tc := range []struct {
		name  string
		setup func(*Config)
	}{
		{"scraper_proxy", func(c *Config) {
			c.Scrapers.Overrides["dmm"] = &models.ScraperSettings{Enabled: true, Proxy: &models.ProxyConfig{Enabled: true, Profile: "x"}}
		}},
		{"scraper_download_proxy", func(c *Config) {
			c.Scrapers.Overrides["dmm"] = &models.ScraperSettings{Enabled: true, DownloadProxy: &models.ProxyConfig{Enabled: true, Profile: "x"}}
		}},
		{"download_proxy", func(c *Config) { c.Output.Download.DownloadProxy = models.ProxyConfig{Enabled: true, Profile: "x"} }},
	} {
		c := DefaultConfig(nil, nil)
		tc.setup(c)
		assert.ErrorContains(t, validateProxyProfileConfig(c), "references unknown profile", tc.name)
	}
	for _, fn := range []func(*Config){
		func(c *Config) {
			c.Scrapers.Overrides["dmm"] = &models.ScraperSettings{Enabled: true, Proxy: &models.ProxyConfig{Enabled: true, Profile: "main"}}
		},
		func(c *Config) {
			c.Scrapers.Overrides["dmm"] = &models.ScraperSettings{Enabled: true, DownloadProxy: &models.ProxyConfig{Enabled: true, Profile: "main"}}
		},
	} {
		c := DefaultConfig(nil, nil)
		fn(c)
		assert.NoError(t, c.validateScraperProxyProfiles())
	}
	cNil := DefaultConfig(nil, nil)
	cNil.Scrapers.Overrides = nil
	assert.NoError(t, validateProxyProfileConfig(cNil))

	for _, lang := range []string{"auto", "AUTO", "Auto", "", "en", "ja", "zh-Hans", "zh-Hant", "pt-BR", "de-DE", "fr", "ko"} {
		c := DefaultConfig(nil, nil)
		c.UI.Language = lang
		assert.NoError(t, c.Validate(), lang)
	}

	sentinel := errors.New("scraper-specific failure")
	resolver := &validateFnTestResolver{
		staticTestConfigResolver: staticTestConfigResolver{registered: map[string]bool{"r18dev": true}, defaults: map[string]models.ScraperSettings{"r18dev": {Enabled: true, Language: "en"}}},
		validateFns:              map[string]func(*models.ScraperSettings) error{"r18dev": func(*models.ScraperSettings) error { return sentinel }},
	}
	cVal := DefaultConfig(nil, nil)
	cVal.Scrapers.resolver = resolver
	require.NoError(t, yaml.Unmarshal([]byte("scrapers:\n    r18dev:\n        rate_limit: 500\n"), cVal))
	cVal.Scrapers.Normalize()
	assert.Equal(t, sentinel, ValidateScraperOverrides(cVal))

	cNilOvr := DefaultConfig(nil, nil)
	require.NoError(t, cNilOvr.Scrapers.Finalize(NewTestScraperConfigResolverInterface()))
	cNilOvr.Scrapers.Priority = []string{"r18dev"}
	cNilOvr.Scrapers.Overrides["r18dev"] = nil
	_, err := PrepareForPersistence(cNilOvr)
	require.ErrorContains(t, err, "config is nil")

	cBad := DefaultConfig(nil, nil)
	cBad.Scrapers.resolver = newEnabledResolver()
	require.NoError(t, yaml.Unmarshal([]byte("scrapers:\n    r18dev:\n        rate_limit: -1\n"), cBad))
	cBad.Scrapers.Normalize()
	cBad.Database.Type, cBad.Database.DSN, cBad.Scrapers.Priority = "sqlite", ":memory:", []string{"r18dev"}
	_, err = PrepareForPersistence(cBad)
	require.ErrorContains(t, err, "rate_limit")
}

func TestValidateBaseURLAndDomainPolicies(t *testing.T) {
	for _, tc := range []struct {
		raw, diagnostic string
		parseError      bool
	}{
		{" ", "must be a valid HTTP or HTTPS URL", false},
		{"ftp://example.com", "must be a valid HTTP or HTTPS URL", false},
		{"http://", "must be a valid HTTP or HTTPS URL with a host", false},
		{"http:///path", "must be a valid HTTP or HTTPS URL with a host", false},
		{"https://example.com:bad", "must be a valid URL:", true},
		{"https://example.com/%zz", "must be a valid URL:", true},
		{"https://example.com\n/path", "must be a valid URL:", true},
	} {
		g := ValidateHTTPBaseURL("scrapers.sample.base_url", tc.raw)
		s := ValidateScraperBaseURL("scrapers.sample.base_url", tc.raw, []string{"example.com"})
		require.ErrorContains(t, g, "scrapers.sample.base_url "+tc.diagnostic)
		require.EqualError(t, s, g.Error())
		var gp, sp *url.Error
		require.Equal(t, tc.parseError, errors.As(g, &gp))
		require.Equal(t, tc.parseError, errors.As(s, &sp))
	}
	require.NoError(t, ValidateScraperBaseURL("source", "", nil))
	for _, raw := range []string{"https://EXAMPLE.COM", " \thttps://example.com:8443/base?q=1#part\n", "http://user:pass@example.com/path"} {
		require.NoError(t, ValidateScraperBaseURL("source", raw, []string{" EXAMPLE.com "}))
	}
	for _, raw := range []string{"https://example.com.evil.invalid", "https://example.com@evil.invalid", "https://evil.invalid/?host=example.com"} {
		require.NoError(t, ValidateHTTPBaseURL("source", raw))
		require.ErrorContains(t, ValidateScraperBaseURL("source", raw, []string{"example.com"}), "not in the allowed list")
	}
	require.ErrorContains(t, ValidateScraperBaseURL("source", "https://example.com", nil), "not in the allowed list")

	t.Run("server port logging and regex", func(t *testing.T) {
		for _, tc := range []struct {
			port    int
			wantErr bool
		}{{-1, true}, {0, false}, {1, false}, {8765, false}, {65535, false}, {65536, true}} {
			c := DefaultConfig(nil, nil)
			c.Server.Port = tc.port
			if tc.wantErr {
				require.ErrorContains(t, ValidateConfig(c), "server.port")
			} else {
				require.NoError(t, ValidateConfig(c))
			}
		}
		for _, lvl := range []string{"", "trace", "debug", "info", "warn", "warning", "error", "fatal", "panic", "INFO", "Warn"} {
			c := DefaultConfig(nil, nil)
			c.Logging.Level = lvl
			require.NoError(t, ValidateConfig(c))
		}
		for _, lvl := range []string{"verbose", "not-a-log-level", " info ", "   "} {
			c := DefaultConfig(nil, nil)
			c.Logging.Level = lvl
			require.ErrorContains(t, ValidateConfig(c), "logging.level")
		}
		for _, f := range []string{"", "text", "json", "TEXT", "JSON"} {
			c := DefaultConfig(nil, nil)
			c.Logging.Format = f
			require.NoError(t, ValidateConfig(c))
		}
		for _, f := range []string{"yaml", "xml", " text "} {
			c := DefaultConfig(nil, nil)
			c.Logging.Format = f
			require.ErrorContains(t, ValidateConfig(c), "logging.format")
		}
		c := DefaultConfig(nil, nil)
		c.Matching.RegexEnabled, c.Matching.RegexPattern = false, "[unclosed"
		require.NoError(t, ValidateConfig(c))
		c.Matching.RegexEnabled, c.Matching.RegexPattern = true, ""
		require.NoError(t, ValidateConfig(c))
		c.Matching.RegexPattern = `([A-Z]+-\d+)`
		require.NoError(t, ValidateConfig(c))
		c.Matching.RegexPattern = "[unclosed"
		require.ErrorContains(t, ValidateConfig(c), "file_matching.regex_pattern")
	})

	t.Run("image cap and poster fallback", func(t *testing.T) {
		d := DefaultConfig(nil, nil).Output.MediaFormat
		assert.Equal(t, 0, d.MaxImageWidth+d.MaxImageHeight+d.MaxImageSizeKB)
		assert.Equal(t, 85, d.ImageQuality)
		for _, tc := range []struct {
			w, h, kb, q int
			wantErr     string
		}{
			{3000, 3000, 0, 95, ""}, {-1, 0, 0, 85, "output.max_image_width"}, {0, -1, 0, 85, "output.max_image_width"},
			{3000, 0, 0, 0, "output.image_quality"}, {0, 0, 0, 0, ""}, {0, 0, 1024, 85, ""},
			{0, 0, 1024, 100, ""}, {0, 0, 1024, 1, ""}, {0, 0, -1, 85, "max_image_size_kb"},
			{0, 0, 1024, 0, "output.image_quality"}, {0, 0, 1024, 101, "output.image_quality"},
		} {
			c := DefaultConfig(nil, nil)
			c.Output.MediaFormat.MaxImageWidth, c.Output.MediaFormat.MaxImageHeight, c.Output.MediaFormat.MaxImageSizeKB, c.Output.MediaFormat.ImageQuality = tc.w, tc.h, tc.kb, tc.q
			if tc.wantErr != "" {
				require.ErrorContains(t, c.Validate(), tc.wantErr)
			} else {
				require.NoError(t, c.Validate())
			}
		}
		assert.Equal(t, "legacy", DefaultConfig(nil, nil).Output.MediaFormat.PosterFallbackMode)
		for _, m := range []string{"", "legacy", "center", "fit", "invalid", "CENTER"} {
			c := DefaultConfig(nil, nil)
			c.Output.MediaFormat.PosterFallbackMode = m
			for _, fn := range []func() error{c.Validate, func() error { return validateConfigExcludingTranslationCredentials(c) }} {
				if m == "invalid" || m == "CENTER" {
					require.ErrorContains(t, fn(), "output.poster_fallback_mode")
				} else {
					require.NoError(t, fn())
				}
			}
		}
		for _, m := range []string{"center", "fit"} {
			for _, h := range []int{-1, 0, 1, 2, 3, 500} {
				c := DefaultConfig(nil, nil)
				c.Output.MediaFormat.PosterFallbackMode, c.Output.MediaFormat.MaxPosterHeight = m, h
				if h != 0 && h < 3 {
					require.ErrorContains(t, c.Validate(), "output.max_poster_height")
				} else {
					require.NoError(t, c.Validate())
				}
			}
		}
	})
}

func TestValidatePriorityOverridesAndCIDRsAndOffline(t *testing.T) {
	newOvr := func(o map[string]*scraperconfig.ScraperSettings) *Config {
		return &Config{Scrapers: ScrapersConfig{Overrides: o}, Metadata: MetadataConfig{Priority: PriorityConfig{Fields: map[string][]string{}}}}
	}
	t.Run("priority overrides", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			ovr  map[string]*scraperconfig.ScraperSettings
			prio []string
			fld  string
			vals []string
			want int
		}{
			{"skip sentinel", map[string]*scraperconfig.ScraperSettings{"dmm": {Enabled: false}}, nil, "series", []string{"__skip__"}, 0},
			{"empty override", map[string]*scraperconfig.ScraperSettings{"dmm": {Enabled: false}}, nil, "title", []string{}, 0},
			{"enabled scraper", map[string]*scraperconfig.ScraperSettings{"r18dev": {Enabled: true}}, nil, "title", []string{"r18dev"}, 0},
			{"unknown scraper", map[string]*scraperconfig.ScraperSettings{"dmm": {Enabled: false}}, nil, "content_id", []string{"unknownscraper"}, 0},
			{"enabled not in priority", map[string]*scraperconfig.ScraperSettings{"dmm": {Enabled: true}, "r18dev": {Enabled: true}}, []string{"r18dev"}, "content_id", []string{"dmm"}, 1},
		} {
			c := newOvr(tc.ovr)
			c.Scrapers.Priority = tc.prio
			c.Metadata.Priority.Fields[tc.fld] = tc.vals
			assert.Len(t, ValidatePriorityOverrides(c), tc.want, tc.name)
		}
		c := newOvr(map[string]*scraperconfig.ScraperSettings{"dmm": {Enabled: false}})
		c.Metadata.Priority.Fields["content_id"] = []string{"dmm"}
		c.Database.Type, c.Database.DSN, c.Scrapers.TimeoutSeconds, c.Scrapers.RequestTimeoutSeconds = "sqlite", "/tmp/test.db", 30, 60
		c.Scrapers.Priority = []string{"r18dev"}
		c.Scrapers.Overrides["r18dev"] = &scraperconfig.ScraperSettings{Enabled: true}
		c.Performance.MaxWorkers, c.Performance.WorkerTimeout, c.Performance.UpdateInterval = 5, 300, 100
		require.NoError(t, c.Validate())
		require.Len(t, c.Warnings, 1)
		assert.Equal(t, "content_id", c.Redact().Warnings[0].Field)

		co := newOvr(map[string]*scraperconfig.ScraperSettings{"r18dev": {Enabled: false}})
		co.Scrapers.Overrides["r18dev"].SetEnabledPresence(false)
		co.Scrapers.resolver = newEnabledResolver()
		co.Scrapers.Priority = []string{"r18dev"}
		co.Metadata.Priority.Fields["content_id"] = []string{"r18dev"}
		assert.Empty(t, ValidatePriorityOverrides(co))
	})

	t.Run("trusted media CIDRs", func(t *testing.T) {
		cfg := DefaultConfig(nil, nil)
		cfg.Scrapers.TrustedMediaCIDRs = []string{"10.0.3.0/24", "198.18.0.0/15"}
		require.NoError(t, ValidateConfig(cfg))
		cl := cfg.Clone()
		cl.Scrapers.TrustedMediaCIDRs[0] = "10.9.9.0/24"
		assert.Equal(t, "10.0.3.0/24", cfg.Scrapers.TrustedMediaCIDRs[0])
		cfg.Scrapers.TrustedMediaCIDRs = []string{"127.0.0.0/8"}
		assert.ErrorContains(t, ValidateConfig(cfg), "scrapers.trusted_media_cidrs")

		var sc ScrapersConfig
		require.NoError(t, yaml.Unmarshal([]byte("trusted_media_cidrs:\n  - 10.0.3.0/24\n  - 198.18.0.0/15\n"), &sc))
		enc, err := yaml.Marshal(&sc)
		require.NoError(t, err)
		var rsc ScrapersConfig
		require.NoError(t, yaml.Unmarshal(enc, &rsc))
		assert.Equal(t, []string{"10.0.3.0/24", "198.18.0.0/15"}, rsc.TrustedMediaCIDRs)
		require.NoError(t, yaml.Unmarshal([]byte("trusted_media_cidrs: null\n"), &sc))
		assert.Nil(t, sc.TrustedMediaCIDRs)
		emptyYAML, err := yaml.Marshal(&sc)
		require.NoError(t, err)
		assert.Contains(t, string(emptyYAML), "trusted_media_cidrs:")
		assert.ErrorContains(t, yaml.Unmarshal([]byte("trusted_media_cidrs: 10.0.3.0/24\n"), &sc), "trusted_media_cidrs must be an array of strings")

		require.NoError(t, json.Unmarshal([]byte(`{"trusted_media_cidrs":["10.0.3.0/24","198.18.0.0/15"]}`), &sc))
		jenc, err := json.Marshal(&sc)
		require.NoError(t, err)
		assert.Contains(t, string(jenc), `"trusted_media_cidrs":["10.0.3.0/24","198.18.0.0/15"]`)
		emptyJSON, err := json.Marshal(&ScrapersConfig{})
		require.NoError(t, err)
		assert.Contains(t, string(emptyJSON), `"trusted_media_cidrs":null`)
		assert.ErrorContains(t, json.Unmarshal([]byte(`{"trusted_media_cidrs":"10.0.3.0/24"}`), &sc), "trusted_media_cidrs must be an array of strings")

		cfgPath := filepath.Join(t.TempDir(), "config.yaml")
		st := NewConfigStorage(nil, nil)
		ctx, err := BuildSparseSaveContextWithScrapers(nil, nil)
		require.NoError(t, err)
		c := DefaultConfig(nil, nil)
		c.Scrapers.TrustedMediaCIDRs = []string{"10.0.3.0/24"}
		require.NoError(t, st.SaveSparse(c, cfgPath, ctx))
		loaded, err := Load(cfgPath)
		require.NoError(t, err)
		assert.Equal(t, []string{"10.0.3.0/24"}, loaded.Scrapers.TrustedMediaCIDRs)
		c.Scrapers.TrustedMediaCIDRs = nil
		require.NoError(t, st.SaveSparse(c, cfgPath, ctx))
		cleared, err := Load(cfgPath)
		require.NoError(t, err)
		assert.Empty(t, cleared.Scrapers.TrustedMediaCIDRs)
	})

	t.Run("offline scrape evidence and name sync", func(t *testing.T) {
		want := OfflineScrapeEvidenceConfig{MaxAgeHours: 168}
		require.Equal(t, want, DefaultConfig(nil, nil).Metadata.OfflineScrapeEvidence)
		for _, data := range []string{"config_version: 3\n", "metadata:\n  offline_scrape_evidence:\n    enabled: false\n"} {
			cfg, err := decodeConfig([]byte(data))
			require.NoError(t, err)
			require.Equal(t, want, cfg.Metadata.OfflineScrapeEvidence)
		}
		ex, err := Load(filepath.Join("..", "..", "configs", "config.yaml.example"))
		require.NoError(t, err)
		require.Equal(t, want, ex.Metadata.OfflineScrapeEvidence)
		ce := DefaultConfig(nil, nil)
		ce.Metadata.OfflineScrapeEvidence.Enabled, ce.Metadata.OfflineScrapeEvidence.ArtifactDirectory, ce.Metadata.ActressDatabase.Enabled = true, filepath.Join(t.TempDir(), "not-provisioned"), false
		require.NoError(t, ValidateConfig(ce))
		ce.Metadata.OfflineScrapeEvidence = OfflineScrapeEvidenceConfig{}
		require.NoError(t, ValidateConfig(ce))
		require.Equal(t, want, ce.Metadata.OfflineScrapeEvidence.Effective())
		for _, age := range []float64{0, -1, 0.5, 8760.1, math.NaN(), math.Inf(1), math.Inf(-1)} {
			c := DefaultConfig(nil, nil)
			c.Metadata.OfflineScrapeEvidence.MaxAgeHours, c.Metadata.OfflineScrapeEvidence.ArtifactDirectory = age, "unused"
			require.ErrorContains(t, ValidateConfig(c), "offline_scrape_evidence.max_age_hours")
			require.ErrorContains(t, validateConfigExcludingTranslationCredentials(c), "offline_scrape_evidence.max_age_hours")
		}
		for _, p := range []string{"", " ", "relative", ".", t.TempDir() + string(filepath.Separator), t.TempDir() + "\x00"} {
			oc := defaultOfflineScrapeEvidenceConfig()
			oc.Enabled, oc.ArtifactDirectory = true, p
			require.ErrorContains(t, ValidateOfflineScrapeEvidence(oc), "artifact_directory")
		}
		for _, age := range []float64{1, 1.5, 168, 8760} {
			require.NoError(t, ValidateOfflineScrapeEvidence(OfflineScrapeEvidenceConfig{MaxAgeHours: age}))
		}
		for _, v := range []string{".nan", ".inf", "-.inf"} {
			cfg, err := decodeConfig([]byte("metadata:\n  offline_scrape_evidence:\n    max_age_hours: " + v + "\n"))
			require.NoError(t, err)
			require.ErrorContains(t, ValidateConfig(cfg), "offline_scrape_evidence.max_age_hours")
		}

		for _, tc := range []struct {
			field string
			edit  func(*OfflineNameSyncConfig)
		}{
			{"max_age_hours", func(c *OfflineNameSyncConfig) { c.MaxAgeHours = 0 }},
			{"max_age_hours", func(c *OfflineNameSyncConfig) { c.MaxAgeHours = -1 }},
			{"max_age_hours", func(c *OfflineNameSyncConfig) { c.MaxAgeHours = 0.5 }},
			{"max_age_hours", func(c *OfflineNameSyncConfig) { c.MaxAgeHours = 8760.01 }},
			{"max_age_hours", func(c *OfflineNameSyncConfig) { c.MaxAgeHours = math.NaN() }},
			{"max_age_hours", func(c *OfflineNameSyncConfig) { c.MaxAgeHours = math.Inf(1) }},
			{"max_age_hours", func(c *OfflineNameSyncConfig) { c.MaxAgeHours = math.Inf(-1) }},
			{"max_queued_jobs", func(c *OfflineNameSyncConfig) { c.MaxQueuedJobs = 0 }},
			{"max_queued_jobs", func(c *OfflineNameSyncConfig) { c.MaxQueuedJobs = -1 }},
			{"max_queued_jobs", func(c *OfflineNameSyncConfig) { c.MaxQueuedJobs = 33 }},
			{"max_queued_tasks", func(c *OfflineNameSyncConfig) { c.MaxQueuedTasks = 0 }},
			{"max_queued_tasks", func(c *OfflineNameSyncConfig) { c.MaxQueuedTasks = -1 }},
			{"max_queued_tasks", func(c *OfflineNameSyncConfig) { c.MaxQueuedTasks = 8193 }},
		} {
			c := DefaultConfig(nil, nil)
			tc.edit(&c.Metadata.ActressDatabase.OfflineNameSync)
			require.ErrorContains(t, ValidateConfig(c), "offline_name_sync."+tc.field)
			require.ErrorContains(t, validateConfigExcludingTranslationCredentials(c), "offline_name_sync."+tc.field)
		}
		for _, age := range []float64{1, 1.5, 168, 8760} {
			for _, jobs := range []int{1, 32} {
				for _, tasks := range []int{1, 8192} {
					ac := DefaultConfig(nil, nil).Metadata.ActressDatabase
					ac.OfflineNameSync.MaxAgeHours, ac.OfflineNameSync.MaxQueuedJobs, ac.OfflineNameSync.MaxQueuedTasks = age, jobs, tasks
					require.NoError(t, ValidateOfflineNameSync(ac))
				}
			}
		}
		ac := DefaultConfig(nil, nil).Metadata.ActressDatabase
		root := t.TempDir()
		ac.OfflineNameSync.Enabled, ac.OfflineNameSync.ArtifactDirectory = true, filepath.Join(root, "not-provisioned")
		require.NoError(t, ValidateOfflineNameSync(ac))
		for _, p := range []string{"", " ", "relative", ".", root + string(filepath.Separator), root + string(filepath.Separator) + "..", root + "\x00"} {
			ac.OfflineNameSync.ArtifactDirectory = p
			require.ErrorContains(t, ValidateOfflineNameSync(ac), "artifact_directory")
		}
		ac.OfflineNameSync.ArtifactDirectory, ac.Enabled = root, false
		require.ErrorContains(t, ValidateOfflineNameSync(ac), "requires metadata.actress_database.enabled")
		ac.OfflineNameSync.Enabled, ac.OfflineNameSync.ArtifactDirectory = false, ""
		require.NoError(t, ValidateOfflineNameSync(ac))
	})
}
