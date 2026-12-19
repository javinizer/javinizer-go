package caribbeancom

import (
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// Register registers the Caribbeancom scraper with the given registrar.
func Register(reg scraperutil.ScraperRegistrar) {
	reg.Register(scraperutil.ScraperRegistration{
		Name:        "caribbeancom",
		Description: "Caribbeancom",
		Options: []models.ScraperOption{
			scraperutil.LanguageOption("ja",
				models.ScraperChoice{Value: "ja", Label: "Japanese"},
				models.ScraperChoice{Value: "en", Label: "English"},
			),
			scraperutil.RateLimitOption(),
			scraperutil.BaseURLOption("Caribbeancom base URL (leave default unless you need a mirror)", ""),
		},
		Defaults: models.ScraperSettings{
			Enabled:   false,
			Language:  "ja",
			RateLimit: 1000,
			BaseURL:   "https://www.caribbeancom.com",
		},
		Priority: 40,
		Constructor: func(deps scraperutil.ScraperDeps) (models.Scraper, error) {
			return newScraper(&deps.Settings, deps.GlobalProxy, deps.FlareSolverr), nil
		},
		ValidateFn: validateScraperSettings,
	})
}
