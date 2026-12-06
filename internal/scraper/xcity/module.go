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
			{
				Key:         "base_url",
				Label:       "Base URL",
				Description: "XCITY base URL",
				Type:        "string",
				Default:     defaultBaseURL,
			},
			{
				Key:         "rate_limit",
				Label:       "Rate Limit",
				Description: "Delay between requests in milliseconds",
				Type:        "number",
				Default:     1000,
				Min:         scraperutil.IntPtr(0),
				Max:         scraperutil.IntPtr(60000),
				Unit:        "ms",
			},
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
