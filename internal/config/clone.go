package config

import (
	"maps"
	"slices"

	"github.com/javinizer/javinizer-go/internal/models"
)

// Clone returns a deep copy of the Config.
// Note: maps.Clone is used for ProxyProfile maps — this is sufficient because
// models.ProxyProfile only contains value-type fields (no slices, maps, or pointers).
// Pointer, map, and slice fields are cloned so mutations to the copy do not affect the original.
func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}

	cp := *c

	// Deep-copy API.Security slice fields
	cp.API.Security.AllowedDirectories = slices.Clone(c.API.Security.AllowedDirectories)
	cp.API.Security.DeniedDirectories = slices.Clone(c.API.Security.DeniedDirectories)
	cp.API.Security.AllowedOrigins = slices.Clone(c.API.Security.AllowedOrigins)
	cp.API.Security.AllowedUNCServers = slices.Clone(c.API.Security.AllowedUNCServers)
	cp.API.Security.TrustedProxies = slices.Clone(c.API.Security.TrustedProxies)

	// Deep-copy Metadata slice and map fields
	cp.Metadata.IgnoreGenres = slices.Clone(c.Metadata.IgnoreGenres)
	cp.WebUI.Favorites.Genre = slices.Clone(c.WebUI.Favorites.Genre)
	cp.Metadata.RequiredFields = slices.Clone(c.Metadata.RequiredFields)
	cp.Metadata.Priority.Priority = slices.Clone(c.Metadata.Priority.Priority)
	cp.Metadata.Priority.Fields = deepCopyFieldsMap(c.Metadata.Priority.Fields)
	cp.Metadata.ActressDatabase.TrustedCollisionSources = slices.Clone(c.Metadata.ActressDatabase.TrustedCollisionSources)

	// Deep-copy OpenAICompatible.EnableThinking *bool pointer
	if c.Metadata.Translation.OpenAICompatible.EnableThinking != nil {
		v := *c.Metadata.Translation.OpenAICompatible.EnableThinking
		cp.Metadata.Translation.OpenAICompatible.EnableThinking = &v
	}

	// Deep-copy Completeness slice fields
	cp.Metadata.Completeness.Tiers.Essential.Fields = slices.Clone(c.Metadata.Completeness.Tiers.Essential.Fields)
	cp.Metadata.Completeness.Tiers.Important.Fields = slices.Clone(c.Metadata.Completeness.Tiers.Important.Fields)
	cp.Metadata.Completeness.Tiers.NiceToHave.Fields = slices.Clone(c.Metadata.Completeness.Tiers.NiceToHave.Fields)

	// Deep-copy NFO slice fields
	cp.Metadata.NFO.Extra.Tag = slices.Clone(c.Metadata.NFO.Extra.Tag)
	cp.Metadata.NFO.Extra.Credits = slices.Clone(c.Metadata.NFO.Extra.Credits)

	// Deep-copy Matching slice fields
	cp.Matching.Extensions = slices.Clone(c.Matching.Extensions)
	cp.Matching.ExcludePatterns = slices.Clone(c.Matching.ExcludePatterns)

	// Deep-copy Output slice fields
	cp.Output.Template.SubfolderFormat = slices.Clone(c.Output.Template.SubfolderFormat)
	cp.Output.Operation.SubtitleExtensions = slices.Clone(c.Output.Operation.SubtitleExtensions)

	// Deep-copy Scrapers reference-type fields
	cp.Scrapers.Priority = slices.Clone(c.Scrapers.Priority)
	cp.Scrapers.TrustedMediaCIDRs = slices.Clone(c.Scrapers.TrustedMediaCIDRs)
	cp.Scrapers.Proxy.Profiles = maps.Clone(c.Scrapers.Proxy.Profiles)
	cp.Output.Download.DownloadProxy.Profiles = maps.Clone(c.Output.Download.DownloadProxy.Profiles)

	if c.Scrapers.Overrides != nil {
		cp.Scrapers.Overrides = make(map[string]*models.ScraperSettings, len(c.Scrapers.Overrides))
		for k, v := range c.Scrapers.Overrides {
			if v == nil {
				cp.Scrapers.Overrides[k] = nil
				continue
			}
			cloned := v.Clone()
			cp.Scrapers.Overrides[k] = &cloned
		}
	}

	// Deep-copy Warnings (including nested Scrapers slices)
	if len(c.Warnings) > 0 {
		cp.Warnings = make([]ConfigWarning, len(c.Warnings))
		for i, w := range c.Warnings {
			cp.Warnings[i] = w
			if len(w.Scrapers) > 0 {
				cp.Warnings[i].Scrapers = make([]string, len(w.Scrapers))
				copy(cp.Warnings[i].Scrapers, w.Scrapers)
			}
		}
	}

	return &cp
}
