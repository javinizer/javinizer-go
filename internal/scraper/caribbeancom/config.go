package caribbeancom

import (
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// validateScraperSettings performs scraper-specific validation for caribbeancom.
// The framework calls ScraperSettings.Validate(name) as a base check first
// (which trims and lowercases Language), so this function only checks
// scraper-specific constraints.
func validateScraperSettings(ss *models.ScraperSettings) error {
	if err := scraperutil.ValidateLanguage("caribbeancom", ss.Language, "ja", "en"); err != nil {
		return err
	}
	return config.ValidateHTTPBaseURL("caribbeancom.base_url", ss.BaseURL)
}
