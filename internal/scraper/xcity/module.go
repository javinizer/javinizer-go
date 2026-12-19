package xcity

import (
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// Register registers the XCITY image scraper with the given registrar.
func Register(reg scraperutil.ScraperRegistrar) {
	reg.Register(scraperutil.ScraperRegistration{
		Name:        "xcity",
		Description: "XCITY (high-res images)",
		Options: []models.ScraperOption{
			scraperutil.BaseURLOption("XCITY base URL", defaultBaseURL),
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
