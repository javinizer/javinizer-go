package javlibrary

import (
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// Register registers the JavLibrary scraper with the given registrar.
func Register(reg scraperutil.ScraperRegistrar) {
	reg.Register(scraperutil.ScraperRegistration{
		Name:        "javlibrary",
		Description: "JavLibrary",
		Options: []models.ScraperOption{
			scraperutil.LanguageOption("ja",
				models.ScraperChoice{Value: "en", Label: "English"},
				models.ScraperChoice{Value: "ja", Label: "Japanese"},
				models.ScraperChoice{Value: "cn", Label: "Chinese (Simplified)"},
				models.ScraperChoice{Value: "tw", Label: "Chinese (Traditional)"},
			),
			scraperutil.RateLimitOption(),
			scraperutil.BaseURLOption("JavLibrary base URL (leave default unless you need a mirror)", ""),
			{
				Key:         "use_flaresolverr",
				Label:       "Use FlareSolverr",
				Description: "Route requests through FlareSolverr to bypass Cloudflare protection",
				Type:        "boolean",
			},
		},
		Defaults: models.ScraperSettings{
			Enabled:   false,
			Language:  "en",
			RateLimit: 1000,
			BaseURL:   "http://www.javlibrary.com",
		},
		Priority: 80,
		Constructor: func(deps scraperutil.ScraperDeps) (models.Scraper, error) {
			return newScraper(&deps.Settings, deps.GlobalProxy, deps.FlareSolverr), nil
		},
		ValidateFn: validateScraperSettings,
	})
}
