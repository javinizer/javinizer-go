package javbus

import (
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// Register registers the JavBus scraper with the given registrar.
func Register(reg scraperutil.ScraperRegistrar) {
	reg.Register(scraperutil.ScraperRegistration{
		Name:        "javbus",
		Description: "JavBus",
		Options: []models.ScraperOption{
			scraperutil.LanguageOption("ja",
				models.ScraperChoice{Value: "ja", Label: "Japanese"},
				models.ScraperChoice{Value: "en", Label: "English"},
				models.ScraperChoice{Value: "zh", Label: "Chinese"},
			),
			scraperutil.RateLimitOption(),
			scraperutil.BaseURLOption("JavBus base URL (leave default unless you need a mirror)", ""),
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
			BaseURL:   "https://www.javbus.com",
		},
		Priority: 70,
		Constructor: func(deps scraperutil.ScraperDeps) (models.Scraper, error) {
			return newScraper(&deps.Settings, deps.GlobalProxy, deps.FlareSolverr), nil
		},
		ValidateFn: validateScraperSettings,
	})
}
