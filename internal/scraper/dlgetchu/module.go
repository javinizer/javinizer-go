package dlgetchu

import (
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// Register registers the DLGetchu scraper with the given registrar.
func Register(reg scraperutil.ScraperRegistrar) {
	reg.Register(scraperutil.ScraperRegistration{
		Name:        "dlgetchu",
		Description: "DLGetchu",
		Options: []models.ScraperOption{
			scraperutil.RateLimitOption(),
			scraperutil.BaseURLOption("DLGetchu base URL", ""),
		},
		Defaults: models.ScraperSettings{
			Enabled:   false,
			RateLimit: 1000,
			BaseURL:   "http://dl.getchu.com",
		},
		Priority: 40,
		Constructor: func(deps scraperutil.ScraperDeps) (models.Scraper, error) {
			return newScraper(&deps.Settings, deps.GlobalProxy, deps.FlareSolverr), nil
		},
		ValidateFn: func(ss *models.ScraperSettings) error {
			return config.ValidateHTTPBaseURL("dlgetchu.base_url", ss.BaseURL)
		},
	})
}
