package jav321

import (
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// Register registers the jav321 scraper with the given registrar.
func Register(reg scraperutil.ScraperRegistrar) {
	reg.Register(scraperutil.ScraperRegistration{
		Name:        "jav321",
		Description: "Jav321",
		Options: []models.ScraperOption{
			scraperutil.RateLimitOption(),
			scraperutil.BaseURLOption("Jav321 base URL", ""),
			{
				Key:         "use_flaresolverr",
				Label:       "Use FlareSolverr",
				Description: "Route requests through FlareSolverr to bypass Cloudflare protection",
				Type:        "boolean",
			},
		},
		Defaults: models.ScraperSettings{
			Enabled:   false,
			Language:  "ja",
			RateLimit: 1000,
			BaseURL:   "https://jp.jav321.com",
		},
		Priority: 65,
		Constructor: func(deps scraperutil.ScraperDeps) (models.Scraper, error) {
			return newScraper(&deps.Settings, deps.GlobalProxy, deps.FlareSolverr), nil
		},
		ValidateFn: func(ss *models.ScraperSettings) error {
			return config.ValidateHTTPBaseURL("jav321.base_url", ss.BaseURL)
		},
	})
}
