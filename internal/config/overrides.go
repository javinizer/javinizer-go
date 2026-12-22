package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ApplyEnvironmentOverrides applies environment variable overrides to config.
func ApplyEnvironmentOverrides(cfg *Config, envLookup ...func(key string) string) {
	lookup := os.Getenv
	if len(envLookup) > 0 && envLookup[0] != nil {
		lookup = envLookup[0]
	}

	stringOverrides := []struct {
		key   string
		dst   *string
		trim  bool
		lower bool
	}{
		{"LOG_LEVEL", &cfg.Logging.Level, false, true},
		{"UMASK", &cfg.System.Umask, false, false},
		{"JAVINIZER_TEMP_DIR", &cfg.System.TempDir, false, false},
		{"JAVINIZER_DB", &cfg.Database.DSN, false, false},
		{"JAVINIZER_R18DEV_DUMP_PATH", &cfg.Metadata.R18DevDump.Path, false, false},
		{"TRANSLATION_PROVIDER", &cfg.Metadata.Translation.Provider, true, true},
		{"TRANSLATION_SOURCE_LANGUAGE", &cfg.Metadata.Translation.SourceLanguage, true, false},
		{"TRANSLATION_TARGET_LANGUAGE", &cfg.Metadata.Translation.TargetLanguage, true, false},
		{"OPENAI_API_KEY", &cfg.Metadata.Translation.OpenAI.APIKey, true, false},
		{"OPENAI_BASE_URL", &cfg.Metadata.Translation.OpenAI.BaseURL, true, false},
		{"OPENAI_MODEL", &cfg.Metadata.Translation.OpenAI.Model, true, false},
		{"DEEPL_API_KEY", &cfg.Metadata.Translation.DeepL.APIKey, true, false},
		{"GOOGLE_TRANSLATE_API_KEY", &cfg.Metadata.Translation.Google.APIKey, true, false},
		{"OPENAI_COMPATIBLE_API_KEY", &cfg.Metadata.Translation.OpenAICompatible.APIKey, true, false},
		{"ANTHROPIC_API_KEY", &cfg.Metadata.Translation.Anthropic.APIKey, true, false},
		{"METADATA_TRANSLATION_PROVIDER", &cfg.Metadata.Translation.Provider, true, true},
		{"METADATA_TRANSLATION_SOURCE_LANGUAGE", &cfg.Metadata.Translation.SourceLanguage, true, false},
		{"METADATA_TRANSLATION_TARGET_LANGUAGE", &cfg.Metadata.Translation.TargetLanguage, true, false},
	}
	for _, ov := range stringOverrides {
		if v := lookup(ov.key); v != "" {
			if ov.trim {
				v = strings.TrimSpace(v)
			}
			if ov.lower {
				v = strings.ToLower(v)
			}
			*ov.dst = v
		}
	}

	if envLogDir := lookup("JAVINIZER_LOG_DIR"); envLogDir != "" {
		outputs := strings.Split(cfg.Logging.Output, ",")
		newOutputs := make([]string, 0, len(outputs))
		for _, output := range outputs {
			output = strings.TrimSpace(output)
			if output != "stdout" && output != "stderr" && output != "" {
				newOutputs = append(newOutputs, filepath.ToSlash(filepath.Join(envLogDir, filepath.Base(output))))
			} else {
				newOutputs = append(newOutputs, output)
			}
		}
		cfg.Logging.Output = strings.Join(newOutputs, ",")
	}

	if timeout := lookup("METADATA_TRANSLATION_TIMEOUT_SECONDS"); timeout != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(timeout)); err == nil && n > 0 {
			cfg.Metadata.Translation.TimeoutSeconds = n
		}
	}
	if applyPrimary := lookup("METADATA_TRANSLATION_APPLY_TO_PRIMARY"); applyPrimary != "" {
		cfg.Metadata.Translation.ApplyToPrimary = applyPrimary == "true"
	}
	if overwrite := lookup("METADATA_TRANSLATION_OVERWRITE_EXISTING_TARGET"); overwrite != "" {
		cfg.Metadata.Translation.OverwriteExistingTarget = overwrite == "true"
	}
}
