package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
)

// UnmarshalJSON implements custom JSON unmarshaling for ScrapersConfig.
func (s *ScrapersConfig) UnmarshalJSON(data []byte) error {
	s.Overrides = make(map[string]*models.ScraperSettings)

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("failed to unmarshal scrapers config: %w", err)
	}

	staticFields := map[string]struct {
		dst    any
		errFmt string
	}{
		"user_agent":              {&s.UserAgent, "user_agent must be a string: %w"},
		"referer":                 {&s.Referer, "referer must be a string: %w"},
		"timeout_seconds":         {&s.TimeoutSeconds, "timeout_seconds must be an integer: %w"},
		"request_timeout_seconds": {&s.RequestTimeoutSeconds, "request_timeout_seconds must be an integer: %w"},
		priorityKey:               {&s.Priority, "priority must be an array of strings: %w"},
		"proxy":                   {&s.Proxy, "failed to unmarshal proxy: %w"},
		"flaresolverr":            {&s.FlareSolverr, "failed to unmarshal flaresolverr: %w"},
		"scrape_actress":          {&s.ScrapeActress, "scrape_actress must be a boolean: %w"},
		"browser":                 {&s.Browser, "failed to unmarshal browser: %w"},
		"trusted_media_cidrs":     {&s.TrustedMediaCIDRs, "trusted_media_cidrs must be an array of strings: %w"},
	}

	for key, rawVal := range raw {
		if field, ok := staticFields[key]; ok {
			if err := json.Unmarshal(rawVal, field.dst); err != nil {
				return fmt.Errorf(field.errFmt, err)
			}
			continue
		}
		trimmed := bytes.TrimSpace(rawVal)
		if bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}")) {
			continue
		}

		if s.resolver != nil && !s.resolver.IsRegistered(key) {
			return fmt.Errorf("unknown scraper %q", key)
		}

		var ss models.ScraperSettings

		var scraperRaw map[string]json.RawMessage
		if err := json.Unmarshal(rawVal, &scraperRaw); err != nil {
			return fmt.Errorf("failed to decode config for scraper %q: %w", key, err)
		}

		for k := range scraperRaw {
			if !scraperSettingsYAMLKeys[strings.ToLower(k)] {
				return fmt.Errorf("unknown field %q in scraper %q", k, key)
			}
		}
		if err := json.Unmarshal(rawVal, &ss); err != nil {
			return fmt.Errorf("failed to decode config for scraper %q: %w", key, err)
		}
		_, explicitEnabled := scraperRaw["enabled"]
		ss.SetEnabledPresence(explicitEnabled)

		s.Overrides[key] = &ss
	}

	return nil
}

func (s *ScrapersConfig) marshalScrapersMap(effective bool) map[string]any {
	m := make(map[string]any)

	m["user_agent"] = s.UserAgent
	m["referer"] = s.Referer
	m["timeout_seconds"] = s.TimeoutSeconds
	m["request_timeout_seconds"] = s.RequestTimeoutSeconds
	m[priorityKey] = s.Priority
	m["proxy"] = s.Proxy
	m["flaresolverr"] = s.FlareSolverr
	m["scrape_actress"] = s.ScrapeActress
	m["browser"] = s.Browser
	m["trusted_media_cidrs"] = s.TrustedMediaCIDRs

	var defaults map[string]models.ScraperSettings
	if effective && s.resolver != nil {
		defaults = s.resolver.GetAllDefaults()
	}
	for name, settings := range s.Overrides {
		if settings == nil {
			continue
		}
		if effective {
			m[name] = s.effectiveOverrideForMarshal(name, settings, defaults)
		} else {
			m[name] = settings
		}
	}
	return m
}

func (s *ScrapersConfig) effectiveOverrideForMarshal(name string, settings *models.ScraperSettings, defaults map[string]models.ScraperSettings) *models.ScraperSettings {
	if settings == nil {
		return nil
	}
	if defaults == nil {
		return settings
	}
	def, ok := defaults[name]
	if !ok {
		return settings
	}
	resolved := settings.Clone()
	resolved.MergeEnabledDefault(def)
	return &resolved
}

// MarshalJSON implements custom JSON marshaling for ScrapersConfig.
func (s *ScrapersConfig) MarshalJSON() ([]byte, error) {
	return json.Marshal(s.marshalScrapersMap(true))
}

// MarshalYAML serializes scrapers with full unified ScraperSettings.
func (s *ScrapersConfig) MarshalYAML() (interface{}, error) {
	return s.marshalScrapersMap(false), nil
}
