package tokyohot

import (
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// Register registers the TokyoHot scraper with the given registrar.
func Register(reg scraperutil.ScraperRegistrar) {
	reg.Register(scraperutil.ScraperRegistration{
		Name:        "tokyohot",
		Description: "Tokyo-Hot",
		Options: []models.ScraperOption{
			scraperutil.LanguageOption("ja",
				models.ScraperChoice{Value: "ja", Label: "Japanese"},
				models.ScraperChoice{Value: "en", Label: "English"},
				models.ScraperChoice{Value: "zh", Label: "Chinese"},
			),
			scraperutil.RateLimitOption(),
			scraperutil.BaseURLOption("TokyoHot base URL (leave default unless you need a mirror)", ""),
		},
		Defaults: models.ScraperSettings{
			Enabled:   false,
			Language:  "ja",
			RateLimit: 1000,
			BaseURL:   "https://www.tokyo-hot.com",
		},
		Priority: 50,
		Constructor: func(deps scraperutil.ScraperDeps) (models.Scraper, error) {
			return newScraper(&deps.Settings, deps.GlobalProxy, deps.FlareSolverr), nil
		},
		ValidateFn: validateScraperSettings,
	})
}
