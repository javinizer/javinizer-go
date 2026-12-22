// Package scraper serves as the container directory for individual source scraper plugin implementations — one sub-package per website (r18dev, dmm, javbus, javlibrary, javdb, mgstage, fc2, jav321, javstash, aventertainment, caribbeancom, dlgetchu, libredmm, tokyohot, plus the image-only sources xcity and avchannel).
package scraper

import (
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// ScraperRegistryConfig carries the narrow set of fields the scraper registry needs from the application config.
type ScraperRegistryConfig struct {
	Overrides            map[string]models.ScraperSettings
	GlobalProxy          models.ProxyConfig
	DownloadProxy        *models.ProxyConfig
	FlareSolverr         models.FlareSolverrConfig
	Browser              models.BrowserConfig
	ScrapeActress        bool
	R18DevDumpStrategy   string
	R18DevDumpMaxAgeDays int
	RequiredFields       []string
}

// PopulateScraperRegistry populates a scraperutil.ScraperRegistry with scraper instances by building ScraperDeps from ScraperRegistryConfig and calling constructors from registration metadata.
func PopulateScraperRegistry(reg *scraperutil.ScraperRegistry, cfg ScraperRegistryConfig, contentIDRepo models.ContentIDMappingRepositoryInterface, r18DevDump models.R18DevDumpLookup, actressLookup models.ActressDMMIDLookup) *scraperutil.ScraperRegistry {
	depsMap := make(map[string]scraperutil.ScraperDeps, len(cfg.Overrides))
	for name, settings := range cfg.Overrides {
		deps := scraperutil.ScraperDeps{
			Settings:      settings,
			GlobalProxy:   &cfg.GlobalProxy,
			DownloadProxy: cfg.DownloadProxy,
			FlareSolverr:  cfg.FlareSolverr,
			ScrapeActress: cfg.ScrapeActress,
			Browser:       cfg.Browser,
		}
		if contentIDRepo != nil {
			deps.ContentIDRepo = contentIDRepo
		}
		if r18DevDump != nil {
			deps.R18DevDump = r18DevDump
			deps.R18DevDumpStrategy = cfg.R18DevDumpStrategy
			deps.R18DevDumpMaxAgeDays = cfg.R18DevDumpMaxAgeDays
			deps.RequiredFields = cfg.RequiredFields
		}
		if actressLookup != nil {
			deps.ActressLookup = actressLookup
		}
		depsMap[name] = deps
	}

	_ = reg.InitInstances(depsMap)
	return reg
}

// NewDefaultScraperRegistryFrom initializes scrapers in an existing registry from the provided config.
func NewDefaultScraperRegistryFrom(reg *scraperutil.ScraperRegistry, cfg ScraperRegistryConfig, contentIDRepo models.ContentIDMappingRepositoryInterface, r18DevDump models.R18DevDumpLookup, actressLookup models.ActressDMMIDLookup) (*scraperutil.ScraperRegistry, error) {
	return PopulateScraperRegistry(reg, cfg, contentIDRepo, r18DevDump, actressLookup), nil
}
