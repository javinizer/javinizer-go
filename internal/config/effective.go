package config

import "github.com/javinizer/javinizer-go/internal/models"

// WithScraperDefaults returns a deep copy in which every scraper the
// finalized resolver knows carries its resolved settings in Scrapers.Overrides.
func (c *Config) WithScraperDefaults() *Config {
	cp := c.Clone()
	if cp == nil || cp.Scrapers.resolver == nil {
		return cp
	}
	if cp.Scrapers.Overrides == nil {
		cp.Scrapers.Overrides = make(map[string]*models.ScraperSettings)
	}
	for name := range cp.Scrapers.resolver.GetAllDefaults() {
		resolved := cp.Scrapers.ResolvedSettings(name)
		cp.Scrapers.Overrides[name] = &resolved
	}
	return cp
}
