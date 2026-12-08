package config

// WithScraperDefaults returns a deep copy in which every scraper the
// finalized resolver knows carries its resolved settings in Scrapers.Overrides.
func (c *Config) WithScraperDefaults() *Config {
	cp := c.Clone()
	if cp == nil || cp.Scrapers.resolver == nil {
		return cp
	}
	for name := range cp.Scrapers.resolver.GetAllDefaults() {
		resolved := cp.Scrapers.ResolvedSettings(name)
		cp.Scrapers.Overrides[name] = &resolved
	}
	return cp
}
