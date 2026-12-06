package translation

import "github.com/javinizer/javinizer-go/internal/config"

// Config is the translation configuration used by the translation package.
type Config = config.TranslationConfig

// ConfigFromApp returns the application translation config for the translation package.
//
// Config-bridge reads: cfg.Metadata.Translation.Enabled, cfg.Metadata.Translation.Provider,
// cfg.Metadata.Translation.SourceLanguage, cfg.Metadata.Translation.TargetLanguage,
// cfg.Metadata.Translation.TimeoutSeconds, cfg.Metadata.Translation.ApplyToPrimary,
// cfg.Metadata.Translation.OverwriteExistingTarget, cfg.Metadata.Translation.Fields,
// cfg.Metadata.Translation.OpenAI, cfg.Metadata.Translation.DeepL,
// cfg.Metadata.Translation.Google, cfg.Metadata.Translation.OpenAICompatible,
// cfg.Metadata.Translation.Anthropic
func ConfigFromApp(cfg config.TranslationConfig) Config {
	return cfg
}
