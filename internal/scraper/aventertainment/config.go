package aventertainment

import (
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func validateScraperSettings(ss *models.ScraperSettings) error {
	if err := scraperutil.ValidateLanguage("aventertainment", ss.Language, "en", "ja"); err != nil {
		return err
	}
	return config.ValidateHTTPBaseURL("aventertainment.base_url", ss.BaseURL)
}
