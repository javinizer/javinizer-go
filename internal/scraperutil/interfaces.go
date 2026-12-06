package scraperutil

import (
	"github.com/javinizer/javinizer-go/internal/models"
)

// ScraperRegistrar registers scraper definitions with a ScraperRegistry.
type ScraperRegistrar interface {
	Register(reg ScraperRegistration)
}

// ScraperListerInterface exposes read-only scraper options and instances.
type ScraperListerInterface interface {
	GetOptions(name string) (ScraperOptionsProvider, bool)
	GetAllInstances() []models.Scraper
	GetEnabledInstances() []models.Scraper
}
