package caribbeancom

import (
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func validateScraperSettings(ss *models.ScraperSettings) error {
	if err := scraperutil.ValidateLanguage("caribbeancom", ss.Language, "ja", "en"); err != nil {
		return err
	}
	return config.ValidateHTTPBaseURL("caribbeancom.base_url", ss.BaseURL)
}
