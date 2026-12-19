package avchannel

import (
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// Register registers the AV Channel cover scraper with the given registrar.
func Register(reg scraperutil.ScraperRegistrar) {
	reg.Register(scraperutil.ScraperRegistration{
		Name:        "avchannel",
		Description: "AV Channel (high-res covers)",
		Options: []models.ScraperOption{
			scraperutil.BaseURLOption("AV Channel base URL", defaultBaseURL),
			scraperutil.DefaultRateLimitOption(1000, 60000),
		},
		Defaults: models.ScraperSettings{
			Enabled:   false,
			BaseURL:   defaultBaseURL,
			RateLimit: 1000,
		},
		Priority: 5,
		Constructor: func(deps scraperutil.ScraperDeps) (models.Scraper, error) {
			return newScraper(&deps.Settings, deps.GlobalProxy, deps.FlareSolverr, deps.DownloadProxy), nil
		},
		ValidateFn: validateScraperSettings,
	})
}
