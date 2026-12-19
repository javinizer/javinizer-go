package javbus

import (
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// validateScraperSettings performs scraper-specific validation for javbus.
// The framework calls ScraperSettings.Validate(name) as a base check first
// (which trims and lowercases Language), so this function only checks
// scraper-specific constraints.
func validateScraperSettings(ss *models.ScraperSettings) error {
	if err := scraperutil.ValidateLanguage("javbus", ss.Language, "en", "ja", "zh"); err != nil {
		return err
	}
	return config.ValidateScraperBaseURL("javbus.base_url", ss.BaseURL, []string{
		"www.javbus.com", "javbus.com", "www.javbus.org", "javbus.org",
		"www.javbus0.com", "javbus0.com",
	})
}
