package libredmm

import (
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// Register registers the LibreDMM scraper with the given scraper registrar.
func Register(reg scraperutil.ScraperRegistrar) {
	reg.Register(scraperutil.ScraperRegistration{
		Name:        "libredmm",
		Description: "LibreDMM (Fanza, MGStage, SOD, FC2)",
		Options: append([]models.ScraperOption{
			scraperutil.RateLimitOption(),
			scraperutil.BaseURLOption("LibreDMM base URL (aggregates Fanza, MGStage, SOD, FC2 sources)", ""),
		}, scraperutil.PlaceholderOptions("File size threshold in KB for detecting placeholder screenshots. Files smaller than this are checked against known placeholder hashes.")...),
		Defaults: models.ScraperSettings{
			Enabled:   false,
			RateLimit: 1000,
			BaseURL:   "https://www.libredmm.com",
		},
		Priority: 95,
		Constructor: func(deps scraperutil.ScraperDeps) (models.Scraper, error) {
			return newScraper(&deps.Settings, deps.GlobalProxy, deps.FlareSolverr, deps.DownloadProxy), nil
		},
		ValidateFn: func(ss *models.ScraperSettings) error {
			return config.ValidateHTTPBaseURL("libredmm.base_url", ss.BaseURL)
		},
	})
}
