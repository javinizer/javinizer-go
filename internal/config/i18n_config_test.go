package config_test

import (
	"testing"

	config "github.com/javinizer/javinizer-go/internal/config"
)

func TestUIConfig_ValidateAcceptsValidBCP47(t *testing.T) {
	cases := []string{
		"auto", "AUTO", "Auto",
		"", // empty treated as auto
		"en", "ja", "zh-Hans", "zh-Hant", "pt-BR",
		"de-DE", "fr", "ko",
	}
	for _, c := range cases {
		cfg := config.DefaultConfig(nil, nil)
		cfg.UI.Language = c
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate rejected valid ui.language %q: %v", c, err)
		}
	}
}
