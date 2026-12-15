package profile

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"strings"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperconfig"
)

var forbiddenScraperExtraKeys = map[string]struct{}{
	"proxy":          {},
	"download_proxy": {},
	"api_key":        {},
	"base_url":       {},
	"user_agent":     {},
	"cookies":        {},
}

func isForbiddenScraperExtraKey(key string) bool {
	_, forbidden := forbiddenScraperExtraKeys[strings.ToLower(strings.TrimSpace(key))]
	return forbidden
}

// ApplyProfile returns a cloned config with the profile's overrides applied.
func ApplyProfile(base *config.Config, p *Profile) (*config.Config, error) {
	if base == nil {
		return nil, fmt.Errorf("base config is required")
	}
	cloned := base.Clone()
	if p == nil {
		return cloned, nil
	}

	if err := applyScrapersOverride(&cloned.Scrapers, p.Overrides.Scrapers); err != nil {
		return nil, err
	}
	applyMetadataOverride(&cloned.Metadata, p.Overrides.Metadata)
	applyMatchingOverride(&cloned.Matching, p.Overrides.Matching)
	applyOutputOverride(&cloned.Output, p.Overrides.Output)

	cloned.Scrapers.Normalize()
	if err := config.ValidateConfig(cloned); err != nil {
		return nil, fmt.Errorf("invalid merged config for profile %q: %w", p.Slug, err)
	}
	return cloned, nil
}

func applyScrapersOverride(dst *config.ScrapersConfig, src *ScrapersOverride) error {
	if src == nil {
		return nil
	}
	if src.Priority != nil && len(*src.Priority) > 0 {
		dst.Priority = cloneStringSlice(*src.Priority)
	}
	if src.ScrapeActress != nil {
		dst.ScrapeActress = *src.ScrapeActress
	}
	if len(src.Overrides) == 0 {
		return nil
	}
	if dst.Overrides == nil {
		dst.Overrides = make(map[string]*models.ScraperSettings, len(src.Overrides))
	}
	for name, ov := range src.Overrides {
		if ov == nil {
			continue
		}
		var target models.ScraperSettings
		if existing := dst.Overrides[name]; existing != nil {
			target = existing.Clone()
		} else {
			target.SetEnabledPresence(false)
		}
		if err := applyScraperSettingsOverride(name, &target, ov); err != nil {
			return err
		}
		dst.Overrides[name] = &target
	}
	return nil
}

func applyScraperSettingsOverride(name string, target *models.ScraperSettings, ov *ScraperSettingsOverride) error {
	if ov.Enabled != nil {
		target.Enabled = *ov.Enabled
		target.SetEnabledPresence(true)
	}
	if ov.Language != nil {
		target.Language = *ov.Language
	}
	if len(ov.Extra) == 0 {
		return nil
	}
	return applyScraperExtra(name, target, ov.Extra)
}

func applyScraperExtra(name string, target *models.ScraperSettings, extra map[string]any) error {
	for rawKey, val := range extra {
		key := strings.ToLower(strings.TrimSpace(rawKey))
		if isForbiddenScraperExtraKey(key) {
			return fmt.Errorf("scrapers.overrides.%s.extra cannot override %q", name, key)
		}
		switch key {
		case "timeout":
			v, err := toInt(val)
			if err != nil {
				return fmt.Errorf("scrapers.overrides.%s.extra.timeout: %w", name, err)
			}
			target.Timeout = v
		case "rate_limit":
			v, err := toInt(val)
			if err != nil {
				return fmt.Errorf("scrapers.overrides.%s.extra.rate_limit: %w", name, err)
			}
			target.RateLimit = v
		case "retry_count":
			v, err := toInt(val)
			if err != nil {
				return fmt.Errorf("scrapers.overrides.%s.extra.retry_count: %w", name, err)
			}
			target.RetryCount = v
		case "placeholder_threshold":
			v, err := toInt(val)
			if err != nil {
				return fmt.Errorf("scrapers.overrides.%s.extra.placeholder_threshold: %w", name, err)
			}
			target.PlaceholderThresholdKB = v
		case "use_flaresolverr":
			v, err := toBool(val)
			if err != nil {
				return fmt.Errorf("scrapers.overrides.%s.extra.use_flaresolverr: %w", name, err)
			}
			target.UseFlareSolverr = v
		case "use_browser":
			v, err := toBool(val)
			if err != nil {
				return fmt.Errorf("scrapers.overrides.%s.extra.use_browser: %w", name, err)
			}
			target.UseBrowser = v
		case "scrape_bonus_screens":
			v, err := toBool(val)
			if err != nil {
				return fmt.Errorf("scrapers.overrides.%s.extra.scrape_bonus_screens: %w", name, err)
			}
			target.ScrapeBonusScreens = v
		case "fallback_only":
			v, err := toBool(val)
			if err != nil {
				return fmt.Errorf("scrapers.overrides.%s.extra.fallback_only: %w", name, err)
			}
			target.FallbackOnly = v
		case "actress_thumb_from_db":
			v, err := toBool(val)
			if err != nil {
				return fmt.Errorf("scrapers.overrides.%s.extra.actress_thumb_from_db: %w", name, err)
			}
			target.ActressThumbFromDB = v
		case "scrape_actress":
			if val == nil {
				target.ScrapeActress = nil
				continue
			}
			v, err := toBool(val)
			if err != nil {
				return fmt.Errorf("scrapers.overrides.%s.extra.scrape_actress: %w", name, err)
			}
			target.ScrapeActress = &v
		case "respect_retry_after":
			if val == nil {
				target.RespectRetryAfter = nil
				continue
			}
			v, err := toBool(val)
			if err != nil {
				return fmt.Errorf("scrapers.overrides.%s.extra.respect_retry_after: %w", name, err)
			}
			target.RespectRetryAfter = &v
		case "extra_placeholder_hashes":
			v, err := toStringSlice(val)
			if err != nil {
				return fmt.Errorf("scrapers.overrides.%s.extra.extra_placeholder_hashes: %w", name, err)
			}
			target.ExtraPlaceholderHashes = v
		case "actress_name_overrides":
			v, err := toActressNameOverrides(val)
			if err != nil {
				return fmt.Errorf("scrapers.overrides.%s.extra.actress_name_overrides: %w", name, err)
			}
			target.ActressNameOverrides = v
		}
	}
	return nil
}

func applyMetadataOverride(dst *config.MetadataConfig, src *MetadataOverride) {
	if src == nil {
		return
	}
	if src.Priority != nil {
		if src.Priority.Priority != nil {
			dst.Priority.Priority = cloneStringSlice(src.Priority.Priority)
		}
		if src.Priority.Fields != nil {
			if dst.Priority.Fields == nil {
				dst.Priority.Fields = make(map[string][]string, len(src.Priority.Fields))
			}
			for field, order := range src.Priority.Fields {
				dst.Priority.Fields[field] = cloneStringSlice(order)
			}
		}
	}
	if src.NFO != nil {
		applyNFOOverride(&dst.NFO, src.NFO)
	}
	if src.IgnoreGenres != nil {
		dst.IgnoreGenres = cloneStringSlice(*src.IgnoreGenres)
	}
	if src.RequiredFields != nil {
		dst.RequiredFields = cloneStringSlice(*src.RequiredFields)
	}
	if src.Translation != nil {
		applyTranslationOverride(&dst.Translation, src.Translation)
	}
	if src.ActressDatabase != nil {
		setIfNonNil(&dst.ActressDatabase.Enabled, src.ActressDatabase.Enabled)
		setIfNonNil(&dst.ActressDatabase.AutoAdd, src.ActressDatabase.AutoAdd)
		setIfNonNil(&dst.ActressDatabase.ConvertAlias, src.ActressDatabase.ConvertAlias)
		setIfNonNil(&dst.ActressDatabase.CollisionPolicy, src.ActressDatabase.CollisionPolicy)
	}
	if src.GenreReplacement != nil {
		setIfNonNil(&dst.GenreReplacement.Enabled, src.GenreReplacement.Enabled)
		setIfNonNil(&dst.GenreReplacement.AutoAdd, src.GenreReplacement.AutoAdd)
	}
	if src.WordReplacement != nil {
		setIfNonNil(&dst.WordReplacement.Enabled, src.WordReplacement.Enabled)
	}
	if src.TagDatabase != nil {
		setIfNonNil(&dst.TagDatabase.Enabled, src.TagDatabase.Enabled)
	}
}

func applyNFOOverride(dst *config.NFOConfig, src *NFOOverride) {
	setIfNonNil(&dst.Feature.Enabled, src.Enabled)
	setIfNonNil(&dst.Feature.PerFile, src.PerFile)
	setIfNonNil(&dst.Feature.IncludeFanart, src.IncludeFanart)
	setIfNonNil(&dst.Feature.IncludeTrailer, src.IncludeTrailer)
	setIfNonNil(&dst.Feature.IncludeStreamDetails, src.IncludeStreamDetails)
	setIfNonNil(&dst.Feature.IncludeOriginalPath, src.IncludeOriginalPath)
	setIfNonNil(&dst.Feature.ActressAsTag, src.ActressAsTag)
	setIfNonNil(&dst.Feature.AddGenericRole, src.AddGenericRole)
	setIfNonNil(&dst.Feature.AltNameRole, src.AltNameRole)
	setIfNonNil(&dst.Feature.UseCreditedName, src.UseCreditedName)
	setIfNonNil(&dst.Feature.IncludeActressImages, src.IncludeActressImages)

	setIfNonNil(&dst.Format.DisplayTitle, src.DisplayTitle)
	setIfNonNil(&dst.Format.FilenameTemplate, src.FilenameTemplate)
	setIfNonNil(&dst.Format.FirstNameOrder, src.FirstNameOrder)
	setIfNonNil(&dst.Format.ActressLanguageJA, src.ActressLanguageJA)
	setIfNonNil(&dst.Format.RatingSource, src.RatingSource)
	setIfNonNil(&dst.Format.Tagline, src.Tagline)
	setIfNonNil(&dst.Format.UnknownActressMode, src.UnknownActressMode)
	setIfNonNil(&dst.Format.UnknownActressText, src.UnknownActressText)

	if src.Tag != nil {
		dst.Extra.Tag = cloneStringSlice(*src.Tag)
	}
	if src.Credits != nil {
		dst.Extra.Credits = cloneStringSlice(*src.Credits)
	}
}

func applyTranslationOverride(dst *config.TranslationConfig, src *TranslationOverride) {
	setIfNonNil(&dst.Enabled, src.Enabled)
	setIfNonNil(&dst.Provider, src.Provider)
	setIfNonNil(&dst.SourceLanguage, src.SourceLanguage)
	setIfNonNil(&dst.TargetLanguage, src.TargetLanguage)
	setIfNonNil(&dst.ApplyToPrimary, src.ApplyToPrimary)
	setIfNonNil(&dst.OverwriteExistingTarget, src.OverwriteExistingTarget)
	if src.Fields != nil {
		setIfNonNil(&dst.Fields.Title, src.Fields.Title)
		setIfNonNil(&dst.Fields.OriginalTitle, src.Fields.OriginalTitle)
		setIfNonNil(&dst.Fields.Description, src.Fields.Description)
		setIfNonNil(&dst.Fields.Director, src.Fields.Director)
		setIfNonNil(&dst.Fields.Maker, src.Fields.Maker)
		setIfNonNil(&dst.Fields.Label, src.Fields.Label)
		setIfNonNil(&dst.Fields.Series, src.Fields.Series)
		setIfNonNil(&dst.Fields.Genres, src.Fields.Genres)
		setIfNonNil(&dst.Fields.Actresses, src.Fields.Actresses)
	}
}

func applyMatchingOverride(dst *config.MatchingConfig, src *MatchingOverride) {
	if src == nil {
		return
	}
	if src.Extensions != nil {
		dst.Extensions = cloneStringSlice(*src.Extensions)
	}
	setIfNonNil(&dst.MinSizeMB, src.MinSizeMB)
	if src.ExcludePatterns != nil {
		dst.ExcludePatterns = cloneStringSlice(*src.ExcludePatterns)
	}
	setIfNonNil(&dst.RegexEnabled, src.RegexEnabled)
	setIfNonNil(&dst.RegexPattern, src.RegexPattern)
}

func applyOutputOverride(dst *config.OutputConfig, src *OutputOverride) {
	if src == nil {
		return
	}
	setIfNonNil(&dst.Template.FolderFormat, src.FolderFormat)
	setIfNonNil(&dst.Template.FileFormat, src.FileFormat)
	if src.SubfolderFormat != nil {
		dst.Template.SubfolderFormat = cloneStringSlice(*src.SubfolderFormat)
	}
	setIfNonNil(&dst.Template.ActressDelimiter, src.ActressDelimiter)
	setIfNonNil(&dst.Template.ActressSortOrder, src.ActressSortOrder)
	setIfNonNil(&dst.Template.MaxTitleLength, src.MaxTitleLength)
	setIfNonNil(&dst.Template.MaxPathLength, src.MaxPathLength)
	setIfNonNil(&dst.Template.FirstNameOrder, src.FirstNameOrder)
	setIfNonNil(&dst.Template.ActressLanguageJA, src.ActressLanguageJA)

	setIfNonNil(&dst.Operation.OperationMode, src.OperationMode)
	setIfNonNil(&dst.Operation.RenameFile, src.RenameFile)
	setIfNonNil(&dst.Operation.AllowRevert, src.AllowRevert)
	setIfNonNil(&dst.Operation.GroupActress, src.GroupActress)
	setIfNonNil(&dst.Operation.GroupActressMin, src.GroupActressMin)
	setIfNonNil(&dst.Operation.GroupActressName, src.GroupActressName)
	setIfNonNil(&dst.Operation.GroupUnknownActressName, src.GroupUnknownActressName)
	setIfNonNil(&dst.Operation.MoveSubtitles, src.MoveSubtitles)
	setIfNonNil(&dst.Operation.MoveFiles, src.MoveFiles)
	if src.SubtitleExtensions != nil {
		dst.Operation.SubtitleExtensions = cloneStringSlice(*src.SubtitleExtensions)
	}

	setIfNonNil(&dst.MediaFormat.PosterFallbackMode, src.PosterFallbackMode)
	setIfNonNil(&dst.MediaFormat.PosterFormat, src.PosterFormat)
	setIfNonNil(&dst.MediaFormat.MaxPosterHeight, src.MaxPosterHeight)
	setIfNonNil(&dst.MediaFormat.FanartFormat, src.FanartFormat)
	setIfNonNil(&dst.MediaFormat.TrailerFormat, src.TrailerFormat)
	setIfNonNil(&dst.MediaFormat.ScreenshotFormat, src.ScreenshotFormat)
	setIfNonNil(&dst.MediaFormat.ScreenshotFolder, src.ScreenshotFolder)
	setIfNonNil(&dst.MediaFormat.ScreenshotPadding, src.ScreenshotPadding)
	setIfNonNil(&dst.MediaFormat.ActressFolder, src.ActressFolder)
	setIfNonNil(&dst.MediaFormat.ActressFormat, src.ActressFormat)

	setIfNonNil(&dst.Download.DownloadCover, src.DownloadCover)
	setIfNonNil(&dst.Download.DownloadPoster, src.DownloadPoster)
	setIfNonNil(&dst.Download.DownloadExtrafanart, src.DownloadExtrafanart)
	setIfNonNil(&dst.Download.DownloadTrailer, src.DownloadTrailer)
	setIfNonNil(&dst.Download.DownloadActress, src.DownloadActress)
	setIfNonNil(&dst.Download.DownloadTimeout, src.DownloadTimeout)
}

func setIfNonNil[T any](dst *T, src *T) {
	if src != nil {
		*dst = *src
	}
}

func cloneStringSlice(s []string) []string {
	if s == nil {
		return nil
	}
	out := make([]string, len(s))
	copy(out, s)
	return out
}

func toInt(val any) (int, error) {
	switch v := val.(type) {
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case uint:
		return int(v), nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v < float64(math.MinInt) || v > float64(math.MaxInt) || (v > 0 && uint64(v) > math.MaxInt) || math.Trunc(v) != v {
			return 0, fmt.Errorf("expected integer, got %v", v)
		}
		return int(v), nil
	case json.Number:
		i, err := v.Int64()
		if err != nil {
			return 0, err
		}
		return int(i), nil
	default:
		return 0, fmt.Errorf("expected integer, got %T", val)
	}
}

func toBool(val any) (bool, error) {
	switch v := val.(type) {
	case bool:
		return v, nil
	case *bool:
		if v == nil {
			return false, fmt.Errorf("expected boolean, got nil")
		}
		return *v, nil
	default:
		return false, fmt.Errorf("expected boolean, got %T", val)
	}
}

func toStringSlice(val any) ([]string, error) {
	if val == nil {
		return nil, nil
	}
	switch v := val.(type) {
	case []string:
		return cloneStringSlice(v), nil
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("expected string element, got %T", item)
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("expected string slice, got %T", val)
	}
}

func toActressNameOverrides(val any) (scraperconfig.ActressNameOverrides, error) {
	if val == nil {
		return nil, nil
	}
	switch v := val.(type) {
	case scraperconfig.ActressNameOverrides:
		return maps.Clone(v), nil
	case map[string]scraperconfig.ActressNameOverride:
		return maps.Clone(v), nil
	case map[string]any:
		out := make(scraperconfig.ActressNameOverrides, len(v))
		for k, raw := range v {
			switch item := raw.(type) {
			case scraperconfig.ActressNameOverride:
				out[k] = item
			case map[string]any:
				sourceName, _ := item["source_name"].(string)
				firstName, _ := item["first_name"].(string)
				lastName, _ := item["last_name"].(string)
				if sourceName == "" && firstName == "" && lastName == "" {
					return nil, fmt.Errorf("expected actress_name_overrides entry fields for %q", k)
				}
				out[k] = scraperconfig.ActressNameOverride{
					SourceName: sourceName,
					FirstName:  firstName,
					LastName:   lastName,
				}
			default:
				return nil, fmt.Errorf("expected actress_name_overrides entry object, got %T", raw)
			}
		}
		return out, nil
	default:
		return nil, fmt.Errorf("expected map of actress_name_override entries, got %T", val)
	}
}
