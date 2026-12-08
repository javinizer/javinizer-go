package commandutil

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/profile"
)

func effectiveConfigBase(t *testing.T) *config.Config {
	t.Helper()
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "false")
	return config.DefaultConfig(nil, nil)
}

func scraperOverride(name string, ov *profile.ScraperSettingsOverride) profile.ProfileOverrides {
	return profile.ProfileOverrides{Scrapers: &profile.ScrapersOverride{
		Overrides: map[string]*profile.ScraperSettingsOverride{name: ov},
	}}
}

func TestResolveEffectiveConfig_AcceptsAndRejects(t *testing.T) {
	cases := []struct {
		name      string
		overrides profile.ProfileOverrides
		flags     func(*config.Config)
		wantErr   string
	}{
		{name: "no overrides"},
		{
			name:      "valid scraper override",
			overrides: scraperOverride("r18dev", &profile.ScraperSettingsOverride{Extra: map[string]any{"rate_limit": 250}}),
		},
		{
			name: "translation enabled without credentials",
			overrides: profile.ProfileOverrides{Metadata: &profile.MetadataOverride{
				Translation: &profile.TranslationOverride{Enabled: boolPtrTest(true), Provider: strPtrTest("openai")},
			}},
			wantErr: "metadata.translation.openai.api_key is required",
		},
		{
			name:      "enabled scraper fails its own validator",
			overrides: scraperOverride("javbus", &profile.ScraperSettingsOverride{Enabled: boolPtrTest(true), Language: strPtrTest("fr")}),
			wantErr:   "javbus: language must be",
		},
		{
			name:      "disabled scraper skips its own validator",
			overrides: scraperOverride("javbus", &profile.ScraperSettingsOverride{Enabled: boolPtrTest(false), Language: strPtrTest("fr")}),
		},
		{
			name:      "forbidden scraper extra key",
			overrides: scraperOverride("dmm", &profile.ScraperSettingsOverride{Extra: map[string]any{"api_key": "x"}}),
			wantErr:   "cannot override",
		},
		{
			name:    "flag overrides run before validation",
			flags:   func(c *config.Config) { c.Scrapers.Priority = nil },
			wantErr: "scrapers.priority must list at least one scraper",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := effectiveConfigBase(t)
			p := &profile.Profile{ID: "p", Slug: "p", Name: "P", Overrides: tc.overrides}
			cfg, reg, err := ResolveEffectiveConfig(base, p, tc.flags, "invalid configuration")
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				assert.Nil(t, cfg)
				assert.Nil(t, reg)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, cfg)
			require.NotNil(t, reg)
		})
	}
}

func TestResolveEffectiveConfig_NilProfileStillPreparesAndFinalizes(t *testing.T) {
	base := effectiveConfigBase(t)
	want := !base.Output.Download.DownloadExtrafanart
	cfg, reg, err := ResolveEffectiveConfig(base, nil, func(c *config.Config) { c.Output.Download.DownloadExtrafanart = want }, "ctx")
	require.NoError(t, err)
	assert.Equal(t, want, cfg.Output.Download.DownloadExtrafanart)
	assert.NotEqual(t, want, base.Output.Download.DownloadExtrafanart, "base must not be mutated")
	assert.True(t, reg.IsRegistered("r18dev"))
	assert.NotEqual(t, base.Scrapers.ResolvedSettings("r18dev"), cfg.Scrapers.ResolvedSettings("r18dev"),
		"an unfinalized base has no scraper defaults, the effective config does")

	_, _, err = ResolveEffectiveConfig(base, nil, func(c *config.Config) { c.Scrapers.Priority = nil }, "ctx")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ctx: ")
}

func TestEffectiveConfigSteps_AreIdempotent(t *testing.T) {
	render := func(t *testing.T, cfg *config.Config) string {
		t.Helper()
		out, err := yaml.Marshal(cfg.WithScraperDefaults())
		require.NoError(t, err)
		return string(out)
	}

	t.Run("config.Prepare twice changes nothing the second time", func(t *testing.T) {
		cfg := effectiveConfigBase(t)
		_, err := config.Prepare(cfg)
		require.NoError(t, err)
		first := render(t, cfg)

		changed, err := config.Prepare(cfg)
		require.NoError(t, err)
		assert.False(t, changed)
		assert.Equal(t, first, render(t, cfg))
	})

	t.Run("FinalizeAndValidateScrapers against a second registry", func(t *testing.T) {
		cfg := effectiveConfigBase(t)
		_, err := config.Prepare(cfg)
		require.NoError(t, err)
		require.NoError(t, FinalizeAndValidateScrapers(cfg, NewRegisteredScraperRegistry(nil)))
		first := render(t, cfg)
		firstWarnings := append([]config.ConfigWarning(nil), cfg.Warnings...)

		require.NoError(t, FinalizeAndValidateScrapers(cfg, NewRegisteredScraperRegistry(nil)))
		assert.Equal(t, first, render(t, cfg))
		assert.Equal(t, firstWarnings, cfg.Warnings)
	})

	t.Run("recipe output fed back through the recipe", func(t *testing.T) {
		p := &profile.Profile{ID: "p", Slug: "p", Name: "P",
			Overrides: scraperOverride("r18dev", &profile.ScraperSettingsOverride{Extra: map[string]any{"rate_limit": 250}})}
		once, _, err := ResolveEffectiveConfig(effectiveConfigBase(t), p, nil, "ctx")
		require.NoError(t, err)
		twice, _, err := ResolveEffectiveConfig(once, p, nil, "ctx")
		require.NoError(t, err)
		assert.Equal(t, render(t, once), render(t, twice))
		assert.Equal(t, once.Warnings, twice.Warnings)
	})
}
