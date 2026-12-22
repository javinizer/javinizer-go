package r18dev

import (
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func validateScraperSettings(ss *models.ScraperSettings) error {
	return scraperutil.ValidateLanguage("r18dev", ss.Language, "en", "ja")
}
