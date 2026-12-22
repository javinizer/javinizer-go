package translation

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
)

type fieldsConfig = config.TranslationFieldsConfig
type openAIConfig = config.OpenAITranslationConfig
type deepLConfig = config.DeepLTranslationConfig
type googleConfig = config.GoogleTranslationConfig
type openAICompatibleConfig = config.OpenAICompatibleTranslationConfig
type anthropicConfig = config.AnthropicTranslationConfig

func TestReplaceActressName(t *testing.T) {
	assert.NotPanics(t, func() { replaceActressName(nil, "Test") })

	tests := []struct {
		name       string
		actress    models.Actress
		translated string
		expected   models.Actress
	}{
		{"japanese name", models.Actress{JapaneseName: "田中香"}, "Yui Tanaka", models.Actress{JapaneseName: "Yui Tanaka"}},
		{"first and last", models.Actress{FirstName: "Yui", LastName: "Tanaka"}, "Yui Tanaka", models.Actress{FirstName: "Yui Tanaka"}},
		{"empty translated", models.Actress{JapaneseName: "田中香"}, "", models.Actress{JapaneseName: "田中香"}},
		{"empty actress", models.Actress{}, "Test Name", models.Actress{JapaneseName: "Test Name"}},
		{"only first name", models.Actress{FirstName: "Yui"}, "New Name", models.Actress{FirstName: "New Name"}},
		{"only last name", models.Actress{LastName: "Tanaka"}, "New Name", models.Actress{FirstName: "New Name"}},
		{"trimmed whitespace", models.Actress{FirstName: "Yui", LastName: "Tanaka"}, "  New Name  ", models.Actress{FirstName: "New Name"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := tt.actress
			replaceActressName(&a, tt.translated)
			assert.Equal(t, tt.expected.JapaneseName, a.JapaneseName)
			assert.Equal(t, tt.expected.FirstName, a.FirstName)
			assert.Equal(t, tt.expected.LastName, a.LastName)
		})
	}
}

func TestParseGoogleFreeResponse(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
		wantErr  bool
	}{
		{"valid", `[[["Hello world",null,"en",null,null,null,"gtx"]]]`, "Hello world", false},
		{"multiple segments", `[[["Hello ",null,"en",null,null,null,"gtx"],["world",null,"en",null,null,null,"gtx"]]]`, "Hello world", false},
		{"non-array root", `{"not":"array"}`, "", true},
		{"empty array", `[]`, "", true},
		{"invalid json", `not json`, "", true},
		{"segments not array", `[["not", "nested", "array"]]`, "", true},
		{"unicode", `[[["こんにちは世界",null,"en",null,null,null,"gtx"]]]`, "こんにちは世界", false},
		{"empty segment", `[[["",null,"en",null,null,null,"gtx"]]]`, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseGoogleFreeResponse([]byte(tt.input))
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.expected, got)
		})
	}
}
