package scraperutil

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOptionBuilders(t *testing.T) {
	rl := RateLimitOption()
	assert.Equal(t, "rate_limit", rl.Key)
	assert.Equal(t, "Rate Limit", rl.Label)
	assert.Equal(t, "Delay between requests in milliseconds to avoid rate limiting", rl.Description)
	assert.Equal(t, "number", rl.Type)
	assert.Nil(t, rl.Default)
	require.NotNil(t, rl.Min)
	assert.Equal(t, 0, *rl.Min)
	require.NotNil(t, rl.Max)
	assert.Equal(t, 5000, *rl.Max)
	assert.Equal(t, "ms", rl.Unit)

	drl := DefaultRateLimitOption(1000, 60000)
	assert.Equal(t, "rate_limit", drl.Key)
	assert.Equal(t, "Delay between requests in milliseconds", drl.Description)
	assert.Equal(t, 1000, drl.Default)
	assert.Equal(t, 0, *drl.Min)
	assert.Equal(t, 60000, *drl.Max)
	assert.Equal(t, "ms", drl.Unit)

	base := BaseURLOption("Example base URL", "")
	assert.Equal(t, "base_url", base.Key)
	assert.Equal(t, "Base URL", base.Label)
	assert.Equal(t, "Example base URL", base.Description)
	assert.Equal(t, "string", base.Type)
	assert.Nil(t, base.Default)

	baseDefault := BaseURLOption("Example base URL", "https://example.com")
	assert.Equal(t, "https://example.com", baseDefault.Default)

	lang := LanguageOption("en",
		models.ScraperChoice{Value: "en", Label: "English"},
		models.ScraperChoice{Value: "ja", Label: "Japanese"},
	)
	assert.Equal(t, "language", lang.Key)
	assert.Equal(t, "Language", lang.Label)
	assert.Equal(t, "Language for metadata fields", lang.Description)
	assert.Equal(t, "select", lang.Type)
	assert.Equal(t, "en", lang.Default)
	assert.Len(t, lang.Choices, 2)
}

func TestValidateLanguage(t *testing.T) {
	require.NoError(t, ValidateLanguage("s", "", "en", "ja"))
	require.NoError(t, ValidateLanguage("s", "en", "en", "ja"))
	require.NoError(t, ValidateLanguage("s", "ja", "en", "ja"))
	assert.EqualError(t, ValidateLanguage("aventertainment", "fr", "en", "ja"), "aventertainment: language must be 'en' or 'ja', got \"fr\"")
	assert.EqualError(t, ValidateLanguage("javbus", "fr", "en", "ja", "zh"), "javbus: language must be 'en', 'ja', or 'zh', got \"fr\"")
	assert.EqualError(t, ValidateLanguage("javlibrary", "fr", "en", "ja", "cn", "tw"), "javlibrary: language must be 'en', 'ja', 'cn', or 'tw', got \"fr\"")
}
