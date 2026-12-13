package scraper

import (
	"slices"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
)

// ScraperRegistryConfigFromApp constructs a ScraperRegistryConfig from the
// application config at the factory boundary. This is the only function in
// the scraper package that imports *config.Config — the registry itself
// never sees the god-pointer.
//
// names and defaults come from the scraper registry (scraperutil cannot be
// imported here without an import cycle), so each registered scraper is
// resolved by merging the user override over the module defaults.
//
// Config-bridge reads: cfg.Scrapers.Overrides, cfg.Scrapers.Proxy,
// cfg.Scrapers.FlareSolverr, cfg.Scrapers.Browser,
// cfg.Scrapers.TimeoutSeconds, cfg.Scrapers.ScrapeActress,
// cfg.Output.Download.DownloadProxy, cfg.Metadata.RequiredFields,
// cfg.Metadata.R18DevDump.LookupStrategy, cfg.Metadata.R18DevDump.MaxAgeDays
func ScraperRegistryConfigFromApp(cfg *config.Config, names []string, defaults map[string]models.ScraperSettings) ScraperRegistryConfig {
	overrides := make(map[string]models.ScraperSettings, len(names))
	for _, name := range names {
		var resolved models.ScraperSettings
		if override := cfg.Scrapers.Overrides[name]; override != nil {
			resolved = override.Clone()
			if def, ok := defaults[name]; ok {
				resolved.MergeDefaultsFrom(def)
				resolved.MergeEnabledDefault(def)
			}
		} else if def, ok := defaults[name]; ok {
			resolved = def.Clone()
		}
		// A scraper without its own timeout uses the global one.
		if resolved.Timeout == 0 {
			resolved.Timeout = cfg.Scrapers.TimeoutSeconds
		}
		overrides[name] = resolved
	}
	// The downloader routes every download through the global download proxy
	// when it resolves to one; scrapers that check media URLs follow it.
	var downloadProxy *models.ProxyConfig
	if dp := cfg.Output.Download.DownloadProxy; dp.Enabled {
		if p := models.ResolveScraperProxy(cfg.Scrapers.Proxy, &dp); p != nil && p.URL != "" {
			downloadProxy = &dp
		}
	}
	return ScraperRegistryConfig{
		Overrides:            overrides,
		DownloadProxy:        downloadProxy,
		GlobalProxy:          cfg.Scrapers.Proxy,
		FlareSolverr:         cfg.Scrapers.FlareSolverr,
		Browser:              cfg.Scrapers.Browser,
		ScrapeActress:        cfg.Scrapers.ScrapeActress,
		R18DevDumpStrategy:   cfg.Metadata.R18DevDump.LookupStrategy,
		R18DevDumpMaxAgeDays: cfg.Metadata.R18DevDump.MaxAgeDays,
		RequiredFields:       slices.Clone(cfg.Metadata.RequiredFields),
	}
}
