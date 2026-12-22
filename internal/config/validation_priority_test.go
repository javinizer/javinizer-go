package config

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/scraperconfig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newConfigWithOverrides(overrides map[string]*scraperconfig.ScraperSettings) *Config {
	return &Config{
		Scrapers: ScrapersConfig{
			Overrides: overrides,
		},
		Metadata: MetadataConfig{
			Priority: PriorityConfig{
				Fields: make(map[string][]string),
			},
		},
	}
}

func scraperSettings(enabled bool) *scraperconfig.ScraperSettings {
	return &scraperconfig.ScraperSettings{Enabled: enabled}
}

func TestValidatePriorityOverrides_SkipSentinel(t *testing.T) {
	cfg := newConfigWithOverrides(map[string]*scraperconfig.ScraperSettings{
		"dmm": scraperSettings(false),
	})
	cfg.Metadata.Priority.Fields["series"] = []string{"__skip__"}

	warnings := ValidatePriorityOverrides(cfg)
	assert.Empty(t, warnings, "__skip__ should not generate a warning")
}

func TestValidatePriorityOverrides_EmptyOverride(t *testing.T) {
	cfg := newConfigWithOverrides(map[string]*scraperconfig.ScraperSettings{
		"dmm": scraperSettings(false),
	})
	cfg.Metadata.Priority.Fields["title"] = []string{}

	warnings := ValidatePriorityOverrides(cfg)
	assert.Empty(t, warnings, "empty override inherits global, should not warn")
}

func TestValidatePriorityOverrides_EnabledScraper(t *testing.T) {
	cfg := newConfigWithOverrides(map[string]*scraperconfig.ScraperSettings{
		"r18dev": scraperSettings(true),
	})
	cfg.Metadata.Priority.Fields["title"] = []string{"r18dev"}

	warnings := ValidatePriorityOverrides(cfg)
	assert.Empty(t, warnings, "enabled scraper should not generate a warning")
}

func TestValidatePriorityOverrides_UnknownScraper(t *testing.T) {
	cfg := newConfigWithOverrides(map[string]*scraperconfig.ScraperSettings{
		"dmm": scraperSettings(false),
	})
	cfg.Metadata.Priority.Fields["content_id"] = []string{"unknownscraper"}

	warnings := ValidatePriorityOverrides(cfg)
	assert.Empty(t, warnings, "unknown scrapers should be skipped, no warning")
}

func TestValidatePriorityOverrides_SurvivesRedact(t *testing.T) {
	cfg := newConfigWithOverrides(map[string]*scraperconfig.ScraperSettings{
		"dmm": scraperSettings(false),
	})
	cfg.Metadata.Priority.Fields["content_id"] = []string{"dmm"}
	cfg.Warnings = ValidatePriorityOverrides(cfg)
	require.Len(t, cfg.Warnings, 1)

	redacted := cfg.Redact()
	require.Len(t, redacted.Warnings, 1, "warnings should survive Redact (which calls Clone)")
	assert.Equal(t, "content_id", redacted.Warnings[0].Field)
}

func TestValidate_SetsWarningsOnOriginal(t *testing.T) {
	cfg := newConfigWithOverrides(map[string]*scraperconfig.ScraperSettings{
		"dmm": scraperSettings(false),
	})
	cfg.Metadata.Priority.Fields["content_id"] = []string{"dmm"}
	cfg.Database.Type = "sqlite"
	cfg.Database.DSN = "/tmp/test.db"
	cfg.Scrapers.TimeoutSeconds = 30
	cfg.Scrapers.RequestTimeoutSeconds = 60
	cfg.Scrapers.Priority = []string{"r18dev"}
	cfg.Scrapers.Overrides["r18dev"] = scraperSettings(true)
	cfg.Performance.MaxWorkers = 5
	cfg.Performance.WorkerTimeout = 300
	cfg.Performance.UpdateInterval = 100

	err := cfg.Validate()
	require.NoError(t, err)
	require.Len(t, cfg.Warnings, 1, "Validate should set Warnings on the original config")
	assert.Equal(t, "content_id", cfg.Warnings[0].Field)
}

func TestValidatePriorityOverrides_EnabledButNotInPriority(t *testing.T) {
	cfg := newConfigWithOverrides(map[string]*scraperconfig.ScraperSettings{
		"dmm":    scraperSettings(true),
		"r18dev": scraperSettings(true),
	})
	cfg.Scrapers.Priority = []string{"r18dev"} // DMM not in priority
	cfg.Metadata.Priority.Fields["content_id"] = []string{"dmm"}

	warnings := ValidatePriorityOverrides(cfg)
	require.Len(t, warnings, 1, "enabled scraper not in priority list should warn")
	assert.Equal(t, "content_id", warnings[0].Field)
	assert.Contains(t, warnings[0].Scrapers, "dmm")
}

func TestValidatePriorityOverrides_DecodedOmittedEnabledNotFlaggedDisabled(t *testing.T) {
	cfg := newConfigWithOverrides(map[string]*scraperconfig.ScraperSettings{
		"r18dev": {Enabled: false},
	})
	cfg.Scrapers.Overrides["r18dev"].SetEnabledPresence(false)
	cfg.Scrapers.resolver = &staticTestConfigResolver{
		registered: map[string]bool{"r18dev": true},
		defaults:   map[string]scraperconfig.ScraperSettings{"r18dev": {Enabled: true}},
	}
	cfg.Scrapers.Priority = []string{"r18dev"}
	cfg.Metadata.Priority.Fields["content_id"] = []string{"r18dev"}

	warnings := ValidatePriorityOverrides(cfg)
	assert.Empty(t, warnings, "omitted-enabled default-true scraper must not be flagged disabled")
}
