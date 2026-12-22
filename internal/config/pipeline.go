package config

import (
	"fmt"
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
)

func normalizeField(value *string, defaultValue string, toLower bool) bool {
	if value == nil {
		return false
	}
	normalized := strings.TrimSpace(*value)
	if normalized == "" {
		normalized = defaultValue
	}
	if toLower {
		normalized = strings.ToLower(normalized)
	}
	if *value == normalized {
		return false
	}
	*value = normalized
	return true
}

func normalizeTranslationMode[T ~string](value *T, defaultValue T) bool {
	if value == nil {
		return false
	}
	normalized := T(strings.ToLower(strings.TrimSpace(string(*value))))
	if normalized == "" {
		normalized = defaultValue
	}
	if *value == normalized {
		return false
	}
	*value = normalized
	return true
}

func normalizeTranslationConfig(t *TranslationConfig) bool {
	if t == nil {
		return false
	}

	changed := false
	changed = normalizeField(&t.Provider, translationProviderOpenAI, true) || changed
	changed = normalizeField(&t.SourceLanguage, "auto", false) || changed
	changed = normalizeField(&t.TargetLanguage, "ja", false) || changed
	changed = normalizeField(&t.OpenAI.BaseURL, "https://api.openai.com/v1", false) || changed
	changed = normalizeField(&t.OpenAI.Model, "gpt-4o-mini", false) || changed
	changed = normalizeTranslationMode(&t.DeepL.Mode, models.DeepLModeFree) || changed
	changed = normalizeTranslationMode(&t.Google.Mode, models.GoogleModeFree) || changed

	if t.TimeoutSeconds <= 0 {
		t.TimeoutSeconds = 60
		changed = true
	}

	return changed
}

func normalize(cfg *Config) bool {
	if cfg == nil {
		return false
	}

	cfg.Scrapers.Normalize()

	changed := false
	for _, sc := range cfg.Scrapers.Overrides {
		if sc == nil {
			continue
		}
		if normalized := strings.ToLower(strings.TrimSpace(sc.Language)); normalized != sc.Language {
			sc.Language = normalized
			changed = true
		}
	}
	changed = normalizeField(&cfg.Database.Type, "sqlite", true) || changed

	if strings.TrimSpace(cfg.Logging.Output) == "" {
		cfg.Logging.Output = DefaultConfig(nil, nil).Logging.Output
		changed = true
	}

	if strings.TrimSpace(cfg.Scrapers.Referer) == "" {
		cfg.Scrapers.Referer = dmmBaseURL
		changed = true
	}

	changed = normalizeTranslationConfig(&cfg.Metadata.Translation) || changed

	defaultDelim := ", "
	if cfg.Output.Template.LegacyDelimiter != "" && cfg.Output.Template.ActressDelimiter == defaultDelim && cfg.Output.Template.LegacyDelimiter != defaultDelim {
		cfg.Output.Template.ActressDelimiter = cfg.Output.Template.LegacyDelimiter
		cfg.Output.Template.LegacyDelimiter = ""
		changed = true
	}

	if cfg.Output.Operation.OperationMode == "" {
		cfg.Output.Operation.OperationMode = operationmode.OperationModeOrganize
		changed = true
	}

	return changed
}

// PrepareForPersistence runs normalization and structural validation excluding translation credentials.
func PrepareForPersistence(cfg *Config) (bool, error) {
	if cfg == nil {
		return false, nil
	}

	if cfg.ConfigVersion > CurrentConfigVersion {
		return false, fmt.Errorf(
			"config version %d is newer than supported version %d; please update Javinizer",
			cfg.ConfigVersion,
			CurrentConfigVersion,
		)
	}

	normalized := normalize(cfg)

	if len(cfg.Scrapers.Priority) == 0 {
		return normalized, fmt.Errorf("scrapers.priority must list at least one scraper (it is empty — set it to a scraper name or remove the key to use the default order)")
	}

	if err := validateConfigExcludingTranslationCredentials(cfg); err != nil {
		return normalized, fmt.Errorf("invalid configuration: %w", err)
	}

	return normalized, nil
}

// PrepareRuntime runs full validation including translation credentials on the post-env config.
func PrepareRuntime(cfg *Config) (bool, error) {
	if cfg == nil {
		return false, nil
	}
	if err := cfg.Validate(); err != nil {
		return false, fmt.Errorf("invalid configuration: %w", err)
	}
	return false, nil
}

// Prepare runs both PrepareForPersistence and PrepareRuntime, then recomputes warnings.
func Prepare(cfg *Config) (bool, error) {
	if cfg == nil {
		return false, nil
	}
	persistenceChanged, err := PrepareForPersistence(cfg)
	if err != nil {
		return persistenceChanged, err
	}
	runtimeChanged, err := PrepareRuntime(cfg)
	changed := persistenceChanged || runtimeChanged
	if err != nil {
		return changed, err
	}
	cfg.RecomputeWarnings()
	return changed, nil
}
