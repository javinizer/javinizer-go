package scraperutil

import (
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
)

func TestBaseScraper(t *testing.T) {
	dlProxy := &models.ProxyConfig{Enabled: true, Profile: "dl"}
	scrapeProxy := &models.ProxyConfig{Enabled: true, Profile: "scrape"}
	settings := models.ScraperSettings{
		Enabled:       true,
		BaseURL:       " https://mirror.example.com/// ",
		RateLimit:     25,
		Proxy:         scrapeProxy,
		DownloadProxy: dlProxy,
		Cookies:       map[string]string{"k": "v"},
	}
	client := resty.New()
	result := &httpclient.ScraperClientResult{
		Client:       client,
		ProxyEnabled: true,
		ProxyProfile: &models.ProxyProfile{URL: "http://user:pass@proxy.example.com:8080"},
	}

	base := NewBaseScraper("Example", "https://default.example.com", &settings, result)
	assert.True(t, base.IsEnabled())
	assert.Same(t, client, base.Client)
	assert.Equal(t, "https://mirror.example.com", base.BaseURL)
	require.NotNil(t, base.RateLimiter)
	assert.NoError(t, base.Close())
	assert.Same(t, dlProxy, base.Settings.DownloadProxy)
	assert.Same(t, scrapeProxy, base.Settings.Proxy)

	cfg := base.Config()
	require.NotNil(t, cfg)
	assert.Equal(t, "v", cfg.Cookies["k"])
	cfg.Cookies["k"] = "caller-mutated"
	assert.Equal(t, "v", base.Config().Cookies["k"])

	noLog := NewBaseScraper("", "", &models.ScraperSettings{}, &httpclient.ScraperClientResult{Client: client})
	assert.False(t, noLog.IsEnabled())
	assert.Equal(t, "", noLog.BaseURL)
}
