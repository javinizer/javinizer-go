package fc2

import (
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// Register registers the FC2 scraper with the given scraper registrar.
func Register(reg scraperutil.ScraperRegistrar) {
	reg.Register(scraperutil.ScraperRegistration{
		Name:        "fc2",
		Description: "FC2",
		Options: []models.ScraperOption{
			scraperutil.RateLimitOption(),
			scraperutil.BaseURLOption("FC2 base URL", ""),
		},
		Defaults: models.ScraperSettings{
			Enabled:   false,
			RateLimit: 1000,
			BaseURL:   "https://adult.contents.fc2.com",
		},
		Priority: 35,
		Constructor: func(deps scraperutil.ScraperDeps) (models.Scraper, error) {
			return newScraper(&deps.Settings, deps.GlobalProxy, deps.FlareSolverr), nil
		},
		ValidateFn: func(ss *models.ScraperSettings) error {
			return config.ValidateHTTPBaseURL("fc2.base_url", ss.BaseURL)
		},
	})
}
