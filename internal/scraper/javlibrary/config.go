package javlibrary

import (
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// validateScraperSettings performs scraper-specific validation for javlibrary.
// The framework calls ScraperSettings.Validate(name) as a base check first
// (which trims and lowercases Language), so this function only checks
// scraper-specific constraints.
func validateScraperSettings(ss *models.ScraperSettings) error {
	if err := scraperutil.ValidateLanguage("javlibrary", ss.Language, "en", "ja", "cn", "tw"); err != nil {
		return err
	}
	return config.ValidateScraperBaseURL("javlibrary.base_url", ss.BaseURL, []string{
		"www.javlibrary.com", "javlibrary.com", "www.javlibrary.org", "javlibrary.org",
		"www.javlibrary.jp", "javlibrary.jp",
	})
}
