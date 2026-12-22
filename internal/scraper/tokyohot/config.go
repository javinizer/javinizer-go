package tokyohot

import (
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func validateScraperSettings(ss *models.ScraperSettings) error {
	if err := scraperutil.ValidateLanguage("tokyohot", ss.Language, "en", "ja", "zh"); err != nil {
		return err
	}
	return config.ValidateHTTPBaseURL("tokyohot.base_url", ss.BaseURL)
}
