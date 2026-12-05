package avchannel

import (
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
)

// validateScraperSettings performs scraper-specific validation for avchannel.
func validateScraperSettings(ss *models.ScraperSettings) error {
	return config.ValidateScraperBaseURL("avchannel.base_url", ss.BaseURL, []string{
		"www.av-channel.com", "av-channel.com",
	})
}
