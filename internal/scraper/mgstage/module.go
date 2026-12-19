package mgstage

import (
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// Register registers the MGStage scraper with the given scraper registrar.
func Register(reg scraperutil.ScraperRegistrar) {
	reg.Register(scraperutil.ScraperRegistration{
		Name:        "mgstage",
		Description: "MGStage",
		Options: []models.ScraperOption{
			scraperutil.RateLimitOption(),
			{
				Key:         "fallback_only",
				Label:       "Fallback Only",
				Description: "Query MGStage only when no other scraper found the title, skipping its prefix guessing for titles other sources already have.",
				Type:        "boolean",
			},
		},
		Defaults: models.ScraperSettings{
			Enabled:   false,
			RateLimit: 1000,
		},
		Priority: 55,
		Constructor: func(deps scraperutil.ScraperDeps) (models.Scraper, error) {
			return newScraper(&deps.Settings, deps.GlobalProxy, deps.FlareSolverr), nil
		},
	})
}
