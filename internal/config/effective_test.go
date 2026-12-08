package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

type stubResolver struct {
	defaults map[string]models.ScraperSettings
}

func (s stubResolver) GetAllDefaults() map[string]models.ScraperSettings { return s.defaults }
func (s stubResolver) GetValidateFn(string) func(*models.ScraperSettings) error {
	return nil
}
func (s stubResolver) IsRegistered(name string) bool { _, ok := s.defaults[name]; return ok }

func TestWithScraperDefaults(t *testing.T) {
	t.Run("without a resolver it is a plain copy", func(t *testing.T) {
		cfg := DefaultConfig(nil, nil)
		got := cfg.WithScraperDefaults()
		require.NotSame(t, cfg, got)
		assert.Equal(t, cfg.Scrapers.Overrides, got.Scrapers.Overrides)
	})

	t.Run("a finalized config with no user overrides gets every registered scraper", func(t *testing.T) {
		cfg := DefaultConfig(nil, nil)
		cfg.Scrapers.Overrides = nil
		require.NoError(t, cfg.Scrapers.Finalize(stubResolver{defaults: map[string]models.ScraperSettings{
			"alpha": {Enabled: true, Language: "en"},
		}}))

		got := cfg.WithScraperDefaults()

		require.NotNil(t, got.Scrapers.Overrides["alpha"])
		assert.Equal(t, "en", got.Scrapers.Overrides["alpha"].Language)
		assert.Empty(t, cfg.Scrapers.Overrides, "the original stays untouched")
	})

	t.Run("fills every registered scraper without touching the original", func(t *testing.T) {
		cfg := DefaultConfig(nil, nil)
		cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"alpha": {Language: "ja"}}
		require.NoError(t, cfg.Scrapers.Finalize(stubResolver{defaults: map[string]models.ScraperSettings{
			"alpha": {Enabled: true, Language: "en", RateLimit: 5},
			"beta":  {Enabled: true, Language: "en"},
		}}))

		got := cfg.WithScraperDefaults()

		require.NotNil(t, got.Scrapers.Overrides["alpha"])
		assert.Equal(t, "ja", got.Scrapers.Overrides["alpha"].Language, "override wins over the default")
		assert.Equal(t, 5, got.Scrapers.Overrides["alpha"].RateLimit, "default fills the unset field")
		require.NotNil(t, got.Scrapers.Overrides["beta"])
		assert.Equal(t, "en", got.Scrapers.Overrides["beta"].Language)
		assert.Len(t, cfg.Scrapers.Overrides, 1, "original keeps only the user's override")
	})

	t.Run("nil config", func(t *testing.T) {
		var cfg *Config
		assert.Nil(t, cfg.WithScraperDefaults())
	})
}
