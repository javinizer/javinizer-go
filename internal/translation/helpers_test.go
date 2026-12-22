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

// =============================================================================
// normalizeProvider tests
// =============================================================================

// =============================================================================
// normalizeLanguage tests
// =============================================================================

// =============================================================================
// actressDisplayTitle tests
// =============================================================================

// =============================================================================
// replaceActressName tests
// =============================================================================

func TestReplaceActressName(t *testing.T) {
	tests := []struct {
		name       string
		actress    *models.Actress
		translated string
		expected   models.Actress
	}{
		{
			name: "japanese name replacement",
			actress: &models.Actress{
				JapaneseName: "田中香",
			},
			translated: "Yui Tanaka",
			expected: models.Actress{
				JapaneseName: "Yui Tanaka",
			},
		},
		{
			name: "first last name replacement - keep visible",
			actress: &models.Actress{
				FirstName: "Yui",
				LastName:  "Tanaka",
			},
			translated: "Yui Tanaka",
			expected: models.Actress{
				JapaneseName: "",
				FirstName:    "Yui Tanaka",
				LastName:     "",
			},
		},
		{
			name: "empty translated - no change",
			actress: &models.Actress{
				JapaneseName: "田中香",
			},
			translated: "",
			expected: models.Actress{
				JapaneseName: "田中香",
			},
		},
		{
			name:       "empty actress - sets japanese name from translated",
			actress:    &models.Actress{},
			translated: "Test Name",
			expected: models.Actress{
				JapaneseName: "Test Name",
			},
		},
		{
			name: "only first name set - replace in first name",
			actress: &models.Actress{
				FirstName: "Yui",
			},
			translated: "New Name",
			expected: models.Actress{
				JapaneseName: "",
				FirstName:    "New Name",
				LastName:     "",
			},
		},
		{
			name: "only last name set - replace in first name",
			actress: &models.Actress{
				LastName: "Tanaka",
			},
			translated: "New Name",
			expected: models.Actress{
				JapaneseName: "",
				FirstName:    "New Name",
				LastName:     "",
			},
		},
		{
			name: "whitespace in translated - trimmed",
			actress: &models.Actress{
				FirstName: "Yui",
				LastName:  "Tanaka",
			},
			translated: "  New Name  ",
			expected: models.Actress{
				JapaneseName: "",
				FirstName:    "New Name",
				LastName:     "",
			},
		},
	}

	// Test nil actress directly for nil-safety branch
	t.Run("nil actress direct", func(t *testing.T) {
		assert.NotPanics(t, func() {
			replaceActressName(nil, "Test")
		})
	})

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Make a copy for comparison
			actressCopy := &models.Actress{}
			if tt.actress != nil {
				*actressCopy = *tt.actress
			}

			replaceActressName(actressCopy, tt.translated)

			assert.Equal(t, tt.expected.JapaneseName, actressCopy.JapaneseName)
			assert.Equal(t, tt.expected.FirstName, actressCopy.FirstName)
			assert.Equal(t, tt.expected.LastName, actressCopy.LastName)
		})
	}
}

// =============================================================================
// parseStringArrayPayload tests
// =============================================================================

// =============================================================================
// parseGoogleFreeResponse tests
// =============================================================================

func TestParseGoogleFreeResponse(t *testing.T) {
	tests := []struct {
		name     string
		input    []byte
		expected string
		wantErr  bool
	}{
		{
			name:     "valid response",
			input:    []byte(`[[["Hello world",null,"en",null,null,null,"gtx"]]]`),
			expected: "Hello world",
			wantErr:  false,
		},
		{
			name:     "multiple segments",
			input:    []byte(`[[["Hello ",null,"en",null,null,null,"gtx"],["world",null,"en",null,null,null,"gtx"]]]`),
			expected: "Hello world",
			wantErr:  false,
		},
		{
			name:     "invalid top level structure",
			input:    []byte(`{"not":"array"}`),
			expected: "",
			wantErr:  true,
		},
		{
			name:     "empty array",
			input:    []byte(`[]`),
			expected: "",
			wantErr:  true,
		},
		{
			name:     "invalid json",
			input:    []byte(`not json`),
			expected: "",
			wantErr:  true,
		},
		{
			name:     "segments not array",
			input:    []byte(`[["not", "nested", "array"]]`),
			expected: "",
			wantErr:  true,
		},
		{
			name:     "unicode content",
			input:    []byte(`[[["こんにちは世界",null,"en",null,null,null,"gtx"]]]`),
			expected: "こんにちは世界",
			wantErr:  false,
		},
		{
			name:     "empty string in segment",
			input:    []byte(`[[["",null,"en",null,null,null,"gtx"]]]`),
			expected: "", // Empty string is valid JSON, gets added to parts, joins to empty string
			wantErr:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseGoogleFreeResponse(tt.input)

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected, got)
		})
	}
}
