package system

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func TestConfigUpdateService_ValidateAndApply_PreserveRedactedSecrets(t *testing.T) {
	oldCfg := config.DefaultConfig(nil, nil)
	oldCfg.Database.DSN = "real-dsn-value"
	oldCfg.Metadata.Translation.OpenAI.APIKey = "real-openai-key"
	oldCfg.Metadata.Translation.DeepL.APIKey = "real-deepl-key"
	oldCfg.Metadata.Translation.Google.APIKey = "real-google-key"
	oldCfg.Metadata.Translation.OpenAICompatible.APIKey = "real-oai-key"
	oldCfg.Metadata.Translation.Anthropic.APIKey = "real-anthropic-key"

	newCfg := config.DefaultConfig(nil, nil)
	// Simulate what the frontend sends back after GET /config redacts values
	newCfg.Database.DSN = models.RedactedValue
	newCfg.Metadata.Translation.OpenAI.APIKey = models.RedactedValue
	newCfg.Metadata.Translation.DeepL.APIKey = models.RedactedValue
	newCfg.Metadata.Translation.Google.APIKey = models.RedactedValue
	newCfg.Metadata.Translation.OpenAICompatible.APIKey = models.RedactedValue
	newCfg.Metadata.Translation.Anthropic.APIKey = models.RedactedValue

	tempConfigFile := t.TempDir() + "/config.yaml"
	require.NoError(t, config.Save(oldCfg, tempConfigFile))
	deps := createTestDeps(t, oldCfg, tempConfigFile)
	svc := NewConfigUpdateService(testkit.GetTestRuntime(deps), tempConfigFile)

	err := svc.ValidateAndApply(oldCfg, newCfg, nil)
	require.NoError(t, err)

	savedCfg := deps.CoreDeps.GetConfig()
	assert.Equal(t, "real-dsn-value", savedCfg.Database.DSN)
	assert.Equal(t, "real-openai-key", savedCfg.Metadata.Translation.OpenAI.APIKey)
	assert.Equal(t, "real-deepl-key", savedCfg.Metadata.Translation.DeepL.APIKey)
	assert.Equal(t, "real-google-key", savedCfg.Metadata.Translation.Google.APIKey)
	assert.Equal(t, "real-oai-key", savedCfg.Metadata.Translation.OpenAICompatible.APIKey)
	assert.Equal(t, "real-anthropic-key", savedCfg.Metadata.Translation.Anthropic.APIKey)
}

func TestMapConfigErrorToHTTP(t *testing.T) {
	tests := []struct {
		name         string
		err          error
		expectedCode int
		expectedMsg  string
	}{
		{
			name:         "validation error maps to 400",
			err:          &validationError{message: "bad config"},
			expectedCode: 400,
			expectedMsg:  "bad config",
		},
		{
			name:         "persist error maps to 500",
			err:          &persistError{message: "disk full"},
			expectedCode: 500,
			expectedMsg:  "disk full",
		},
		{
			name:         "reload error maps to 500",
			err:          &reloadError{originalErr: errors.New("boom"), message: "reload failed"},
			expectedCode: 500,
			expectedMsg:  "reload failed",
		},
		{
			name:         "rollback error maps to 500",
			err:          &rollbackError{rollbackErr: errors.New("rb"), originalErr: errors.New("orig"), message: "critical"},
			expectedCode: 500,
			expectedMsg:  "critical",
		},
		{
			name:         "nil error returns 0",
			err:          nil,
			expectedCode: 0,
			expectedMsg:  "",
		},
		{
			name:         "unknown error maps to 500",
			err:          errors.New("something unexpected"),
			expectedCode: 500,
			expectedMsg:  "something unexpected",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, msg := mapConfigErrorToHTTP(tt.err)
			assert.Equal(t, tt.expectedCode, code)
			assert.Equal(t, tt.expectedMsg, msg)
		})
	}
}

func TestConfigUpdateService_PreserveRedactedProxyProfiles(t *testing.T) {
	oldCfg := config.DefaultConfig(nil, nil)
	oldCfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{
		"main": {Username: "real-user", Password: "real-pass", URL: "http://proxy.example.com:8080"},
	}

	newCfg := config.DefaultConfig(nil, nil)
	newCfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{
		"main": {Username: models.RedactedValue, Password: models.RedactedValue, URL: "http://proxy.example.com:8080"},
	}

	tempConfigFile := t.TempDir() + "/config.yaml"
	require.NoError(t, config.Save(oldCfg, tempConfigFile))
	deps := createTestDeps(t, oldCfg, tempConfigFile)
	svc := NewConfigUpdateService(testkit.GetTestRuntime(deps), tempConfigFile)

	err := svc.ValidateAndApply(oldCfg, newCfg, nil)
	require.NoError(t, err)

	savedCfg := deps.CoreDeps.GetConfig()
	assert.Equal(t, "real-user", savedCfg.Scrapers.Proxy.Profiles["main"].Username)
	assert.Equal(t, "real-pass", savedCfg.Scrapers.Proxy.Profiles["main"].Password)
}

func TestConfigUpdateService_PreserveRedactedScraperOverrideAPIKey(t *testing.T) {
	oldCfg := config.DefaultConfig(nil, nil)
	oldCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"javstash": {APIKey: "real-javstash-key"},
	}

	newCfg := config.DefaultConfig(nil, nil)
	newCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"javstash": {APIKey: models.RedactedValue},
	}

	tempConfigFile := t.TempDir() + "/config.yaml"
	require.NoError(t, config.Save(oldCfg, tempConfigFile))
	deps := createTestDeps(t, oldCfg, tempConfigFile)
	svc := NewConfigUpdateService(testkit.GetTestRuntime(deps), tempConfigFile)

	err := svc.ValidateAndApply(oldCfg, newCfg, nil)
	require.NoError(t, err)

	savedCfg := deps.CoreDeps.GetConfig()
	assert.Equal(t, "real-javstash-key", savedCfg.Scrapers.Overrides["javstash"].APIKey)
}

func TestValidateProxySaveConfigFlareSolverrTokens(t *testing.T) {
	old := config.DefaultConfig(nil, nil)
	deps := newTestDeps(old)
	deps.TokenStore = core.NewTokenStore()
	t.Cleanup(func() { core.CloseTokenStore(deps.TokenStore) })
	next := config.DefaultConfig(nil, nil)
	next.Scrapers.FlareSolverr.Enabled = true
	next.Scrapers.FlareSolverr.URL = "http://127.0.0.1:8191/new"
	hash, err := core.HashProxyConfig(next.Scrapers.FlareSolverr)
	require.NoError(t, err)
	token, _, err := deps.TokenStore.Create("flaresolverr", hash)
	require.NoError(t, err)
	wrongScope, _, err := deps.TokenStore.Create("global", hash)
	require.NoError(t, err)
	for _, tc := range []struct{ name, token, want string }{
		{"missing", "", "no test verification token"},
		{"unknown", "unknown", "invalid or expired"},
		{"wrong scope", wrongScope, "invalid or expired"},
		{"valid", token, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateProxySaveConfig(deps, next, map[string]string{"flaresolverr": tc.token})
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
	next.Scrapers.FlareSolverr.Timeout++
	require.ErrorContains(t, validateProxySaveConfig(deps, next, map[string]string{"flaresolverr": token}), "invalid or expired")
}

func TestValidateProxySaveConfigLegacyProfileNormalization(t *testing.T) {
	old := config.DefaultConfig(nil, nil)
	old.Scrapers.Proxy = models.ProxyConfig{Enabled: true, Profile: "primary"}
	deps := newTestDeps(old)
	deps.TokenStore = core.NewTokenStore()
	t.Cleanup(func() { core.CloseTokenStore(deps.TokenStore) })
	next := config.DefaultConfig(nil, nil)
	next.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "primary"}
	require.NoError(t, validateProxySaveConfig(deps, next, nil), "equivalent legacy profile should not require another token")
	next.Scrapers.Proxy = models.ProxyConfig{Enabled: true, Profile: "replacement"}
	require.ErrorContains(t, validateProxySaveConfig(deps, next, nil), "no test verification token")
	require.Equal(t, "primary", old.Scrapers.Proxy.Profile, "normalization must not mutate the live configuration")
	require.Equal(t, "replacement", next.Scrapers.Proxy.Profile, "normalization must not mutate the submitted configuration")
}

func TestReloadComponentsFallbackAndFailures(t *testing.T) {
	t.Run("missing runtime is initialized", func(t *testing.T) {
		deps := newTestDeps(config.DefaultConfig(nil, nil))
		next := config.DefaultConfig(nil, nil)
		require.NoError(t, reloadComponents(nil, deps, next))
		require.Same(t, next, deps.CoreDeps.GetConfig())
	})
	t.Run("invalid configuration is not published", func(t *testing.T) {
		old := config.DefaultConfig(nil, nil)
		deps := newTestDeps(old)
		rt := core.NewAPIRuntime(deps)
		require.ErrorContains(t, reloadComponents(rt, deps, nil), "config is nil")
		require.Same(t, old, deps.CoreDeps.GetConfig())
	})
	t.Run("logger error does not undo reload", func(t *testing.T) {
		deps := newTestDeps(config.DefaultConfig(nil, nil))
		rt := core.NewAPIRuntime(deps)
		next := config.DefaultConfig(nil, nil)
		next.Logging.Level = "not-a-log-level"
		require.NoError(t, reloadComponents(rt, deps, next))
		require.Same(t, next, deps.CoreDeps.GetConfig())
	})
}

func TestPreserveRedactedSecrets_OverrideLoop_PatchGaps(t *testing.T) {
	t.Run("nil old override entry is skipped leaving new redacted values untouched", func(t *testing.T) {
		old := config.DefaultConfig(nil, nil)
		old.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": nil,
		}

		newCfg := config.DefaultConfig(nil, nil)
		newCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": {
				APIKey: models.RedactedValue,
				Proxy: &models.ProxyConfig{
					Profiles: map[string]models.ProxyProfile{
						"main": {Username: models.RedactedValue, Password: models.RedactedValue},
					},
				},
				DownloadProxy: &models.ProxyConfig{
					Profiles: map[string]models.ProxyProfile{
						"main": {Username: models.RedactedValue, Password: models.RedactedValue},
					},
				},
			},
		}

		preserveRedactedSecrets(old, newCfg)

		override := newCfg.Scrapers.Overrides["javstash"]
		assert.Equal(t, models.RedactedValue, override.APIKey)
		assert.Equal(t, models.RedactedValue, override.Proxy.Profiles["main"].Username)
		assert.Equal(t, models.RedactedValue, override.Proxy.Profiles["main"].Password)
		assert.Equal(t, models.RedactedValue, override.DownloadProxy.Profiles["main"].Username)
		assert.Equal(t, models.RedactedValue, override.DownloadProxy.Profiles["main"].Password)
	})

	t.Run("redacted scraper override proxy profile credentials are restored from old", func(t *testing.T) {
		old := config.DefaultConfig(nil, nil)
		old.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": {
				Proxy: &models.ProxyConfig{
					Profiles: map[string]models.ProxyProfile{
						"main": {URL: "http://old-proxy:8080", Username: "old-user", Password: "old-pass"},
					},
				},
			},
		}

		newCfg := config.DefaultConfig(nil, nil)
		newCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": {
				Proxy: &models.ProxyConfig{
					Profiles: map[string]models.ProxyProfile{
						"main": {URL: "http://new-proxy:8080", Username: models.RedactedValue, Password: models.RedactedValue},
					},
				},
			},
		}

		preserveRedactedSecrets(old, newCfg)

		profile := newCfg.Scrapers.Overrides["javstash"].Proxy.Profiles["main"]
		assert.Equal(t, "http://new-proxy:8080", profile.URL)
		assert.Equal(t, "old-user", profile.Username)
		assert.Equal(t, "old-pass", profile.Password)
	})

	t.Run("redacted scraper override download proxy profile credentials are restored from old", func(t *testing.T) {
		old := config.DefaultConfig(nil, nil)
		old.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": {
				DownloadProxy: &models.ProxyConfig{
					Profiles: map[string]models.ProxyProfile{
						"dl": {URL: "http://old-dl:9090", Username: "dl-user", Password: "dl-pass"},
					},
				},
			},
		}

		newCfg := config.DefaultConfig(nil, nil)
		newCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": {
				DownloadProxy: &models.ProxyConfig{
					Profiles: map[string]models.ProxyProfile{
						"dl": {URL: "http://new-dl:9090", Username: models.RedactedValue, Password: models.RedactedValue},
					},
				},
			},
		}

		preserveRedactedSecrets(old, newCfg)

		profile := newCfg.Scrapers.Overrides["javstash"].DownloadProxy.Profiles["dl"]
		assert.Equal(t, "http://new-dl:9090", profile.URL)
		assert.Equal(t, "dl-user", profile.Username)
		assert.Equal(t, "dl-pass", profile.Password)
	})

	t.Run("only one side carrying a ProxyConfig skips proxy profile preservation", func(t *testing.T) {
		old := config.DefaultConfig(nil, nil)
		old.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": {},
		}
		newCfg := config.DefaultConfig(nil, nil)
		newCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": {
				Proxy: &models.ProxyConfig{
					Profiles: map[string]models.ProxyProfile{
						"main": {Username: models.RedactedValue, Password: models.RedactedValue},
					},
				},
			},
		}

		preserveRedactedSecrets(old, newCfg)

		profile := newCfg.Scrapers.Overrides["javstash"].Proxy.Profiles["main"]
		assert.Equal(t, models.RedactedValue, profile.Username)
		assert.Equal(t, models.RedactedValue, profile.Password)
	})

	t.Run("only one side carrying a DownloadProxy skips download profile preservation", func(t *testing.T) {
		old := config.DefaultConfig(nil, nil)
		old.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": {},
		}
		newCfg := config.DefaultConfig(nil, nil)
		newCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": {
				DownloadProxy: &models.ProxyConfig{
					Profiles: map[string]models.ProxyProfile{
						"dl": {Username: models.RedactedValue, Password: models.RedactedValue},
					},
				},
			},
		}

		preserveRedactedSecrets(old, newCfg)

		profile := newCfg.Scrapers.Overrides["javstash"].DownloadProxy.Profiles["dl"]
		assert.Equal(t, models.RedactedValue, profile.Username)
		assert.Equal(t, models.RedactedValue, profile.Password)
	})

	t.Run("full override block restores proxy, download proxy, and APIKey together", func(t *testing.T) {
		old := config.DefaultConfig(nil, nil)
		old.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": {
				APIKey: "real-api-key",
				Proxy: &models.ProxyConfig{
					Profiles: map[string]models.ProxyProfile{
						"main": {URL: "http://old:8080", Username: "u", Password: "p"},
					},
				},
				DownloadProxy: &models.ProxyConfig{
					Profiles: map[string]models.ProxyProfile{
						"dl": {URL: "http://old-dl:9090", Username: "du", Password: "dp"},
					},
				},
			},
		}

		newCfg := config.DefaultConfig(nil, nil)
		newCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": {
				APIKey: models.RedactedValue,
				Proxy: &models.ProxyConfig{
					Profiles: map[string]models.ProxyProfile{
						"main": {URL: "http://new:8080", Username: models.RedactedValue, Password: models.RedactedValue},
					},
				},
				DownloadProxy: &models.ProxyConfig{
					Profiles: map[string]models.ProxyProfile{
						"dl": {URL: "http://new-dl:9090", Username: models.RedactedValue, Password: models.RedactedValue},
					},
				},
			},
		}

		preserveRedactedSecrets(old, newCfg)

		override := newCfg.Scrapers.Overrides["javstash"]
		assert.Equal(t, "real-api-key", override.APIKey)
		assert.Equal(t, "u", override.Proxy.Profiles["main"].Username)
		assert.Equal(t, "p", override.Proxy.Profiles["main"].Password)
		assert.Equal(t, "http://new:8080", override.Proxy.Profiles["main"].URL)
		assert.Equal(t, "du", override.DownloadProxy.Profiles["dl"].Username)
		assert.Equal(t, "dp", override.DownloadProxy.Profiles["dl"].Password)
		assert.Equal(t, "http://new-dl:9090", override.DownloadProxy.Profiles["dl"].URL)
	})

	t.Run("override present in old but absent from new is not created", func(t *testing.T) {
		old := config.DefaultConfig(nil, nil)
		old.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": {APIKey: "real-api-key"},
		}
		newCfg := config.DefaultConfig(nil, nil)
		newCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{}

		preserveRedactedSecrets(old, newCfg)

		_, ok := newCfg.Scrapers.UserOverride("javstash")
		assert.False(t, ok)
	})
}

func TestConfigUpdateService_SparseContextCollision_ProxyNameRegistered(t *testing.T) {
	oldCfg := config.DefaultConfig(nil, nil)
	newCfg := config.DefaultConfig(nil, nil)
	newCfg.Server.Host = "0.0.0.0"

	tempConfigFile := t.TempDir() + "/config.yaml"
	require.NoError(t, config.Save(oldCfg, tempConfigFile))
	deps := createTestDeps(t, oldCfg, tempConfigFile)

	deps.CoreDeps.ScraperRegistry.Register(scraperutil.ScraperRegistration{Name: "proxy"})

	svc := NewConfigUpdateService(testkit.GetTestRuntime(deps), tempConfigFile)
	svc.saveSparse = func(*config.Config, string, config.SparseSaveContext) error {
		t.Fatal("saveSparse must not be invoked when sparse context building fails")
		return nil
	}

	err := svc.ValidateAndApply(oldCfg, newCfg, nil)
	require.Error(t, err)

	var valErr *validationError
	assert.ErrorAs(t, err, &valErr)
	assert.Contains(t, err.Error(), "collides with static config key")
}
