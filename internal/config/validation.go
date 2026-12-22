package config

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/text/language"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/ssrf"
)

func validateUILanguage(lang string) error {
	lang = strings.TrimSpace(lang)
	if lang == "" || strings.EqualFold(lang, "auto") {
		return nil
	}
	if _, err := language.Parse(lang); err != nil {
		return fmt.Errorf("ui.language must be %q or a valid BCP 47 tag (e.g. %q, %q, %q, %q): %w", "auto", "en", "ja", "zh-Hans", "pt-BR", err)
	}
	return nil
}

// ConfigWarning represents a non-blocking validation warning about a potentially misconfigured setting.
type ConfigWarning struct {
	Field    string   `json:"field"`
	Scrapers []string `json:"scrapers"`
	Message  string   `json:"message"`
}

// ValidatePriorityOverrides checks per-field metadata priority overrides and returns warnings when an override points exclusively at scrapers that are all disabled.
func ValidatePriorityOverrides(cfg *Config) []ConfigWarning {
	if cfg == nil || cfg.Metadata.Priority.Fields == nil {
		return nil
	}

	var fields []string
	for field := range cfg.Metadata.Priority.Fields {
		fields = append(fields, field)
	}
	sort.Strings(fields)

	var warnings []ConfigWarning
	for _, field := range fields {
		scrapers := cfg.Metadata.Priority.Fields[field]
		if len(scrapers) == 0 {
			continue
		}
		if len(scrapers) == 1 && scrapers[0] == "__skip__" {
			continue
		}

		var unqueryable []string
		hasQueryable := false
		for _, name := range scrapers {
			settings, ok := cfg.Scrapers.Overrides[name]
			if !ok || settings == nil {
				continue
			}
			if settings.EffectiveEnabled(cfg.Scrapers.defaultEnabled(name)) && scraperInPriority(cfg.Scrapers.Priority, name) {
				hasQueryable = true
			} else {
				unqueryable = append(unqueryable, name)
			}
		}

		if !hasQueryable && len(unqueryable) > 0 {
			var reasons []string
			for _, name := range unqueryable {
				settings := cfg.Scrapers.Overrides[name]
				if settings != nil && !settings.EffectiveEnabled(cfg.Scrapers.defaultEnabled(name)) {
					reasons = append(reasons, fmt.Sprintf("%s is disabled", name))
				} else {
					reasons = append(reasons, fmt.Sprintf("%s is not in scrapers.priority", name))
				}
			}
			warnings = append(warnings, ConfigWarning{
				Field:    field,
				Scrapers: unqueryable,
				Message:  fmt.Sprintf("metadata.priority.%s is set to [%s] but all listed scrapers are unqueryable (%s) — this field will be empty", field, strings.Join(scrapers, ", "), strings.Join(reasons, ", ")),
			})
		}
	}
	return warnings
}

func validateHTTPBaseURL(path, raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("%s must be a valid http(s) URL", path)
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("%s must be a valid http(s) URL", path)
	}
	return nil
}

func validateProxyProfileConfig(c *Config) error {
	if c == nil {
		return nil
	}

	if c.Scrapers.Overrides == nil {
		c.Scrapers.Normalize()
	}

	profiles := c.Scrapers.Proxy.Profiles

	if c.Scrapers.Proxy.Enabled && c.Scrapers.Proxy.DefaultProfile == "" {
		return fmt.Errorf("scrapers.proxy.default_profile is required when scrapers.proxy.enabled is true")
	}

	if c.Scrapers.Proxy.DefaultProfile != "" {
		if _, ok := profiles[c.Scrapers.Proxy.DefaultProfile]; !ok {
			return fmt.Errorf("scrapers.proxy.default_profile references unknown profile %q", c.Scrapers.Proxy.DefaultProfile)
		}
	}

	if err := c.validateScraperProxyProfiles(); err != nil {
		return err
	}

	if c.Output.Download.DownloadTimeout < 0 {
		return fmt.Errorf("output.download_timeout must be >= 0 (0 = no idle timeout, rely on worker context)")
	}
	if err := validateProxyProfileRef("output.download_proxy", &c.Output.Download.DownloadProxy, profiles); err != nil {
		return err
	}

	return nil
}

func (c *Config) validateScraperProxyProfiles() error {
	c.Scrapers.Normalize()

	for name, sc := range c.Scrapers.Overrides {
		path := "scrapers." + name

		if sc.Proxy != nil {
			if err := validateProxyProfileRef(path+".proxy", sc.Proxy, c.Scrapers.Proxy.Profiles); err != nil {
				return err
			}
		}

		if sc.DownloadProxy != nil {
			if err := validateProxyProfileRef(path+".download_proxy", sc.DownloadProxy, c.Scrapers.Proxy.Profiles); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateProxyProfileRef(path string, proxyCfg *models.ProxyConfig, profiles map[string]models.ProxyProfile) error {
	if proxyCfg == nil {
		return nil
	}

	if proxyCfg.Enabled && proxyCfg.Profile != "" {
		if _, ok := profiles[proxyCfg.Profile]; !ok {
			return fmt.Errorf("%s.profile references unknown profile %q", path, proxyCfg.Profile)
		}
	}
	return nil
}

// ValidateProxyProfiles validates proxy profile configuration including global and per-scraper proxy settings.
func ValidateProxyProfiles(c *Config) error {
	return validateProxyProfileConfig(c)
}

// ValidateScraperOverrides validates per-scraper overrides against their effective (resolved) settings, so sparse overrides — including those omitting `enabled` — are validated as the runtime will see them.
func ValidateScraperOverrides(c *Config) error {
	if c == nil {
		return nil
	}

	if c.Scrapers.Overrides == nil {
		return nil
	}

	for name, sc := range c.Scrapers.Overrides {
		if sc == nil {
			return fmt.Errorf("%s: config is nil", name)
		}
		resolved := c.Scrapers.ResolvedSettings(name)
		if err := resolved.Validate(name); err != nil {
			return err
		}
		if !resolved.Enabled {
			continue
		}
		if validateFn := c.Scrapers.getValidateFn(name); validateFn != nil {
			if err := validateFn(&resolved); err != nil {
				return err
			}
		}
	}

	return nil
}

func validateTranslationProviderExcludingCredentials(c *Config) error {
	if c == nil {
		return nil
	}
	t := c.Metadata.Translation

	provider := strings.ToLower(strings.TrimSpace(t.Provider))
	if provider == "" {
		provider = translationProviderOpenAI
	}

	timeoutSeconds := t.TimeoutSeconds
	if timeoutSeconds <= 0 {
		timeoutSeconds = 60
	}

	openAIBaseURL := strings.TrimSpace(t.OpenAI.BaseURL)
	if openAIBaseURL == "" {
		openAIBaseURL = "https://api.openai.com/v1"
	}

	deepLMode := models.DeepLMode(strings.ToLower(strings.TrimSpace(string(t.DeepL.Mode))))
	if deepLMode == "" {
		deepLMode = models.DeepLModeFree
	}

	googleMode := models.GoogleMode(strings.ToLower(strings.TrimSpace(string(t.Google.Mode))))
	if googleMode == "" {
		googleMode = models.GoogleModeFree
	}

	if !t.Enabled {
		return nil
	}

	if timeoutSeconds < 5 || timeoutSeconds > 300 {
		return fmt.Errorf("metadata.translation.timeout_seconds must be between 5 and 300")
	}

	switch provider {
	case translationProviderOpenAI:
		if err := validateHTTPBaseURL("metadata.translation.openai.base_url", openAIBaseURL); err != nil {
			return err
		}
	case "deepl":
		if deepLMode != models.DeepLModeFree && deepLMode != models.DeepLModePro {
			return fmt.Errorf("metadata.translation.deepl.mode must be either 'free' or 'pro'")
		}
		if strings.TrimSpace(t.DeepL.BaseURL) != "" {
			if err := validateHTTPBaseURL("metadata.translation.deepl.base_url", t.DeepL.BaseURL); err != nil {
				return err
			}
		}
	case "google":
		if googleMode != models.GoogleModeFree && googleMode != models.GoogleModePaid {
			return fmt.Errorf("metadata.translation.google.mode must be either 'free' or 'paid'")
		}
		if strings.TrimSpace(t.Google.BaseURL) != "" {
			if err := validateHTTPBaseURL("metadata.translation.google.base_url", t.Google.BaseURL); err != nil {
				return err
			}
		}
	case "openai-compatible":
		if strings.TrimSpace(t.OpenAICompatible.BaseURL) == "" {
			return fmt.Errorf("metadata.translation.openai_compatible.base_url is required when provider=openai-compatible")
		}
		if err := validateHTTPBaseURL("metadata.translation.openai_compatible.base_url", t.OpenAICompatible.BaseURL); err != nil {
			return err
		}
		if strings.TrimSpace(t.OpenAICompatible.Model) == "" {
			return fmt.Errorf("metadata.translation.openai_compatible.model is required when provider=openai-compatible")
		}
		switch t.OpenAICompatible.NormalizedBackendType() {
		case "", "vllm", "ollama", "llama.cpp", "other":
		default:
			return fmt.Errorf("metadata.translation.openai_compatible.backend_type must be one of: auto, vllm, ollama, llama.cpp, other")
		}
	case "anthropic":
		if strings.TrimSpace(t.Anthropic.BaseURL) == "" {
			return fmt.Errorf("metadata.translation.anthropic.base_url is required when provider=anthropic")
		}
		if err := validateHTTPBaseURL("metadata.translation.anthropic.base_url", t.Anthropic.BaseURL); err != nil {
			return err
		}
		if strings.TrimSpace(t.Anthropic.Model) == "" {
			return fmt.Errorf("metadata.translation.anthropic.model is required when provider=anthropic")
		}
	default:
		return fmt.Errorf("metadata.translation.provider must be one of: openai, openai-compatible, anthropic, deepl, google")
	}

	return nil
}

const dbTypeSQLite = "sqlite"

func validateConfigExcludingTranslationCredentials(cfg *Config) error {
	cfg = cfg.Clone()
	if err := validateConfigStructure(cfg); err != nil {
		return err
	}
	return validateTranslationProviderExcludingCredentials(cfg)
}

func validateConfigStructure(cfg *Config) error {

	dbType := strings.ToLower(strings.TrimSpace(cfg.Database.Type))
	if dbType == "" {
		dbType = dbTypeSQLite
	}
	if dbType != dbTypeSQLite {
		return fmt.Errorf("database.type must be 'sqlite' (currently only sqlite is supported)")
	}

	if strings.TrimSpace(cfg.Database.DSN) == "" {
		return fmt.Errorf("database.dsn is required")
	}

	if cfg.Scrapers.TimeoutSeconds < 1 || cfg.Scrapers.TimeoutSeconds > 300 {
		return fmt.Errorf("scrapers.timeout_seconds must be between 1 and 300")
	}
	if cfg.Scrapers.RequestTimeoutSeconds < 1 || cfg.Scrapers.RequestTimeoutSeconds > 600 {
		return fmt.Errorf("scrapers.request_timeout_seconds must be between 1 and 600")
	}

	if err := cfg.Scrapers.FlareSolverr.Validate("scrapers.flaresolverr"); err != nil {
		return err
	}

	if err := cfg.Scrapers.Browser.Validate("scrapers.browser"); err != nil {
		return err
	}
	if err := ssrf.ValidateConfigTrustedMediaCIDRs(cfg.Scrapers.TrustedMediaCIDRs); err != nil {
		return fmt.Errorf("scrapers.trusted_media_cidrs: %w", err)
	}

	referer := strings.TrimSpace(cfg.Scrapers.Referer)
	if referer == "" {
		referer = dmmBaseURL
	}
	u, err := url.Parse(referer)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("scrapers.referer must be a valid http(s) URL with a host")
	}

	if cfg.Performance.MaxWorkers < 1 || cfg.Performance.MaxWorkers > 100 {
		return fmt.Errorf("performance.max_workers must be between 1 and 100")
	}
	if cfg.Performance.WorkerTimeout < 10 || cfg.Performance.WorkerTimeout > 3600 {
		return fmt.Errorf("performance.worker_timeout must be between 10 and 3600")
	}
	if cfg.Performance.UpdateInterval < 10 || cfg.Performance.UpdateInterval > 5000 {
		return fmt.Errorf("performance.update_interval must be between 10 and 5000")
	}

	if cfg.System.VersionCheckIntervalHours != 0 && (cfg.System.VersionCheckIntervalHours < 1 || cfg.System.VersionCheckIntervalHours > 168) {
		return fmt.Errorf("system.version_check_interval_hours must be between 1 and 168 (1 week), or 0 for default")
	}
	if cfg.System.ImageCacheTTLHours < 0 || cfg.System.ImageCacheTTLHours > 87600 {
		return fmt.Errorf("system.image_cache_ttl_hours must be between 0 and 87600 (10 years)")
	}
	if cfg.System.ImageCacheEnabled && cfg.System.ImageCacheTTLHours < 1 {
		return fmt.Errorf("system.image_cache_ttl_hours must be >= 1 when image caching is enabled")
	}
	if cfg.System.ImageCacheMaxSizeMB < 0 {
		return fmt.Errorf("system.image_cache_max_size_mb must be >= 0 (0 disables the quota)")
	}

	if cfg.Server.Port < 0 || cfg.Server.Port > 65535 {
		return fmt.Errorf("server.port must be between 0 and 65535")
	}

	if cfg.Matching.RegexEnabled && cfg.Matching.RegexPattern != "" {
		if _, err := regexp.Compile(cfg.Matching.RegexPattern); err != nil {
			return fmt.Errorf("file_matching.regex_pattern is invalid: %w", err)
		}
	}

	if cfg.Logging.Level != "" {
		switch strings.ToLower(cfg.Logging.Level) {
		case "panic", "fatal", "error", "warn", "warning", "info", "debug", "trace":
		default:
			return fmt.Errorf("logging.level must be one of: trace, debug, info, warn, warning, error, fatal, panic")
		}
	}
	switch strings.ToLower(cfg.Logging.Format) {
	case "", "text", "json":
	default:
		return fmt.Errorf("logging.format must be one of: text, json")
	}

	if cfg.Logging.MaxSizeMB < 0 {
		return fmt.Errorf("logging.max_size_mb must be >= 0")
	}
	if cfg.Logging.MaxBackups < 0 {
		return fmt.Errorf("logging.max_backups must be >= 0")
	}
	if cfg.Logging.MaxAgeDays < 0 {
		return fmt.Errorf("logging.max_age_days must be >= 0")
	}

	if v := cfg.WebUI.DefaultReviewView; v != "" {
		switch v {
		case "detail", "grid-poster", "grid-cover":
		default:
			return fmt.Errorf("webui.default_review_view must be one of: detail, grid-poster, grid-cover")
		}
	}

	if err := validateUILanguage(cfg.UI.Language); err != nil {
		return err
	}

	if rawMode := strings.TrimSpace(string(cfg.Output.Operation.OperationMode)); rawMode != "" {
		if _, err := operationmode.ParseOperationMode(rawMode); err != nil {
			return fmt.Errorf("output.operation_mode is invalid: %w", err)
		}
	}

	switch cfg.Output.Template.ActressSortOrder {
	case "", "original", "alphabetical_asc", "alphabetical_desc":
	default:
		return fmt.Errorf("output.actress_sort_order must be one of: original, alphabetical_asc, alphabetical_desc")
	}

	mf := cfg.Output.MediaFormat
	if mf.MaxImageWidth < 0 || mf.MaxImageHeight < 0 || mf.MaxImageSizeKB < 0 {
		return fmt.Errorf("output.max_image_width, max_image_height and max_image_size_kb must be 0 (no limit) or positive")
	}
	if limited := mf.MaxImageWidth > 0 || mf.MaxImageHeight > 0 || mf.MaxImageSizeKB > 0; limited && (mf.ImageQuality < 1 || mf.ImageQuality > 100) {
		return fmt.Errorf("output.image_quality must be between 1 and 100 when an image limit is set")
	}

	switch cfg.Output.MediaFormat.PosterFallbackMode {
	case "", "legacy":
	case "center", "fit":
		if height := cfg.Output.MediaFormat.MaxPosterHeight; height != 0 && height < 3 {
			return fmt.Errorf("output.max_poster_height must be 0 or >= 3 for center or fit poster fallback")
		}
	default:
		return fmt.Errorf("output.poster_fallback_mode must be one of: legacy, center, fit")
	}

	dump := cfg.Metadata.R18DevDump
	switch dump.LookupStrategy {
	case "", "balanced", "legacy":
	default:
		return fmt.Errorf("metadata.r18dev_dump.lookup_strategy must be balanced or legacy")
	}
	if dump.MaxAgeDays < 0 {
		return fmt.Errorf("metadata.r18dev_dump.max_age_days must be non-negative")
	}

	if err := ValidateOfflineScrapeEvidence(cfg.Metadata.OfflineScrapeEvidence); err != nil {
		return err
	}
	if err := ValidateOfflineNameSync(cfg.Metadata.ActressDatabase); err != nil {
		return err
	}
	if err := ValidateScraperOverrides(cfg); err != nil {
		return err
	}
	if err := ValidateProxyProfiles(cfg); err != nil {
		return err
	}
	return nil
}

// ValidateTranslationProvider validates cross-field translation provider configuration including API keys.
func ValidateTranslationProvider(c *Config) error {
	if c == nil {
		return nil
	}
	return validateTranslationProviderInternal(c)
}

func validateTranslationProviderInternal(c *Config) error {
	if err := validateTranslationProviderExcludingCredentials(c); err != nil {
		return err
	}
	return validateTranslationCredentials(c)
}

func validateTranslationCredentials(c *Config) error {
	t := c.Metadata.Translation
	if !t.Enabled {
		return nil
	}

	provider := strings.ToLower(strings.TrimSpace(t.Provider))
	if provider == "" {
		provider = translationProviderOpenAI
	}
	googleMode := models.GoogleMode(strings.ToLower(strings.TrimSpace(string(t.Google.Mode))))

	switch provider {
	case translationProviderOpenAI:
		if strings.TrimSpace(t.OpenAI.APIKey) == "" {
			return fmt.Errorf("metadata.translation.openai.api_key is required when provider=openai")
		}
	case "deepl":
		if strings.TrimSpace(t.DeepL.APIKey) == "" {
			return fmt.Errorf("metadata.translation.deepl.api_key is required when provider=deepl")
		}
	case "google": //nolint:goconst // provider key literal kept inline for readability
		if googleMode == models.GoogleModePaid && strings.TrimSpace(t.Google.APIKey) == "" {
			return fmt.Errorf("metadata.translation.google.api_key is required when provider=google and mode=paid")
		}
	case "openai-compatible":
	case "anthropic":
		if strings.TrimSpace(t.Anthropic.APIKey) == "" {
			return fmt.Errorf("metadata.translation.anthropic.api_key is required when provider=anthropic")
		}
	}

	return nil
}

func scraperInPriority(priority []string, name string) bool {
	if len(priority) == 0 {
		return true
	}
	for _, p := range priority {
		if p == name {
			return true
		}
	}
	return false
}
