package e2emock_test

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraper/e2emock"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/require"
)

func TestRegisteredMockAcceptsSettingsWithoutBypassingGenericValidation(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	e2emock.Register(reg)
	settings := &models.ScraperSettings{Enabled: true, Language: " EN "}
	orig := settings.Clone()
	cfg := config.DefaultConfig(nil, nil)
	cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{e2emock.Name: settings}
	e2emock.ApplyToConfig(cfg)
	require.NoError(t, cfg.Scrapers.Finalize(reg))
	require.Equal(t, []string{e2emock.Name}, cfg.Scrapers.Priority)
	resolved := cfg.Scrapers.ResolvedSettings(e2emock.Name)
	require.True(t, resolved.Enabled)
	require.Equal(t, orig.Language, resolved.Language)
	require.NoError(t, config.ValidateScraperOverrides(cfg))
	require.Equal(t, orig, *settings)
	require.NotNil(t, reg.GetValidateFn(e2emock.Name))
	settings.RateLimit = -1
	require.ErrorContains(t, config.ValidateScraperOverrides(cfg), "e2emock: rate_limit must be non-negative")
	require.Equal(t, -1, settings.RateLimit)
	require.Equal(t, orig.Language, settings.Language)
}
