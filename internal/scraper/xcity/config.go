package xcity

import (
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
)

// validateScraperSettings performs scraper-specific validation for xcity.
func validateScraperSettings(ss *models.ScraperSettings) error {
	return config.ValidateScraperBaseURL("xcity.base_url", ss.BaseURL, []string{"xcity.jp", "www.xcity.jp"})
}
