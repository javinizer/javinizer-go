package avchannel

import (
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
)

func validateScraperSettings(ss *models.ScraperSettings) error {
	return config.ValidateScraperBaseURL("avchannel.base_url", ss.BaseURL, []string{
		"www.av-channel.com", "av-channel.com",
	})
}
