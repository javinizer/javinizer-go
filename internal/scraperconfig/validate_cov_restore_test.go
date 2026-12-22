package scraperconfig

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFlareSolverrAndBrowserConfigValidate(t *testing.T) {
	t.Parallel()

	assert.NoError(t, (&FlareSolverrConfig{Enabled: false}).Validate("fs"))
	for _, tc := range []struct {
		name string
		cfg  FlareSolverrConfig
		err  string
	}{
		{"missing url", FlareSolverrConfig{Enabled: true, Timeout: 30, MaxRetries: 1, SessionTTL: 60}, "fs.url"},
		{"bad timeout", FlareSolverrConfig{Enabled: true, URL: "http://x", Timeout: 0, MaxRetries: 1, SessionTTL: 60}, "fs.timeout"},
		{"bad retries", FlareSolverrConfig{Enabled: true, URL: "http://x", Timeout: 30, MaxRetries: 11, SessionTTL: 60}, "fs.max_retries"},
		{"bad ttl", FlareSolverrConfig{Enabled: true, URL: "http://x", Timeout: 30, MaxRetries: 1, SessionTTL: 10}, "fs.session_ttl"},
		{"valid", FlareSolverrConfig{Enabled: true, URL: "http://x", Timeout: 30, MaxRetries: 1, SessionTTL: 60}, ""},
	} {
		t.Run("flaresolverr_"+tc.name, func(t *testing.T) {
			err := tc.cfg.Validate("fs")
			if tc.err == "" {
				assert.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.err)
			}
		})
	}

	validBrowser := BrowserConfig{Enabled: true, Timeout: 30, MaxRetries: 1, WindowWidth: 1280, WindowHeight: 720, SlowMo: 10}
	assert.NoError(t, (&BrowserConfig{Enabled: false}).Validate("br"))
	assert.NoError(t, validBrowser.Validate("br"))
	for _, tc := range []struct {
		name string
		mod  func(*BrowserConfig)
		err  string
	}{
		{"bad timeout", func(c *BrowserConfig) { c.Timeout = 0 }, "br.timeout"},
		{"bad retries", func(c *BrowserConfig) { c.MaxRetries = 11 }, "br.max_retries"},
		{"bad width", func(c *BrowserConfig) { c.WindowWidth = 100 }, "br.window_width"},
		{"bad height", func(c *BrowserConfig) { c.WindowHeight = 100 }, "br.window_height"},
		{"bad slowmo", func(c *BrowserConfig) { c.SlowMo = 6000 }, "br.slow_mo"},
		{"missing binary", func(c *BrowserConfig) { c.BinaryPath = filepath.Join(t.TempDir(), "missing") }, "br.binary_path"},
	} {
		t.Run("browser_"+tc.name, func(t *testing.T) {
			cfg := validBrowser
			tc.mod(&cfg)
			err := cfg.Validate("br")
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.err)
		})
	}
}
