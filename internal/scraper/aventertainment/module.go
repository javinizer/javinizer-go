package aventertainment

import (
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// Register registers the AV Entertainment scraper with the given registrar.
func Register(reg scraperutil.ScraperRegistrar) {
	reg.Register(scraperutil.ScraperRegistration{
		Name:        "aventertainment",
		Description: "AV Entertainment",
		Options: []models.ScraperOption{
			scraperutil.LanguageOption("en",
				models.ScraperChoice{Value: "en", Label: "English"},
				models.ScraperChoice{Value: "ja", Label: "Japanese"},
			),
			scraperutil.RateLimitOption(),
			scraperutil.BaseURLOption("AV Entertainment base URL", ""),
			{
				Key:         "scrape_bonus_screens",
				Label:       "Scrape bonus screenshots",
				Description: "Append bonus image files to screenshots",
				Type:        "boolean",
			},
		},
		Defaults: models.ScraperSettings{
			Enabled:   false,
			Language:  "en",
			RateLimit: 1000,
			BaseURL:   "https://www.aventertainments.com",
		},
		Priority: 45,
		Constructor: func(deps scraperutil.ScraperDeps) (models.Scraper, error) {
			return newScraper(&deps.Settings, deps.GlobalProxy, deps.FlareSolverr), nil
		},
		ValidateFn: validateScraperSettings,
	})
}
