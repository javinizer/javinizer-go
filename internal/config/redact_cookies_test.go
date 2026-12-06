package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func TestConfigRedact_ScraperCookies(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"javlibrary": {
			Cookies: map[string]string{
				"cf_clearance": "secret-clearance-token",
				"session_id":   "secret-session",
				"empty_cookie": "",
			},
		},
	}

	redacted := cfg.Redact()
	require.NotNil(t, redacted)

	got := redacted.Scrapers.Overrides["javlibrary"].Cookies
	assert.Equal(t, models.RedactedValue, got["cf_clearance"])
	assert.Equal(t, models.RedactedValue, got["session_id"])
	assert.Equal(t, "", got["empty_cookie"])

	assert.Equal(t, "secret-clearance-token", cfg.Scrapers.Overrides["javlibrary"].Cookies["cf_clearance"])
	assert.Equal(t, "secret-session", cfg.Scrapers.Overrides["javlibrary"].Cookies["session_id"])
}
