package httpclient

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
)

func TestBuildScraperClient_BasicConfig(t *testing.T) {
	cfg := &models.ScraperSettings{
		Enabled:    true,
		Timeout:    30,
		RetryCount: 3,
	}

	res, err := BuildScraperClient(cfg, nil, models.FlareSolverrConfig{})
	assert.NoError(t, err)
	assert.NotNil(t, res)
	assert.NotNil(t, res.Client)
}

func TestBuildScraperClient_WithHeaders(t *testing.T) {
	cfg := &models.ScraperSettings{
		Enabled:    true,
		Timeout:    30,
		RetryCount: 3,
	}

	res, err := BuildScraperClient(cfg, nil, models.FlareSolverrConfig{},
		WithHeaders(map[string]string{"X-Custom": "test"}),
	)
	assert.NoError(t, err)
	assert.NotNil(t, res)
	assert.Equal(t, "test", res.Client.Header.Get("X-Custom"))
}

func TestBuildScraperClient_WithCookies(t *testing.T) {
	cfg := &models.ScraperSettings{
		Enabled:    true,
		Timeout:    30,
		RetryCount: 3,
	}

	res, err := BuildScraperClient(cfg, nil, models.FlareSolverrConfig{},
		WithCookies(map[string]string{"session": "abc123"}),
	)
	assert.NoError(t, err)
	assert.NotNil(t, res)
	assert.Equal(t, "session=abc123", res.Client.Header.Get("Cookie"))
}

func TestInitScraperClient_BasicConfig(t *testing.T) {
	settings := &models.ScraperSettings{
		Enabled:    true,
		Timeout:    30,
		RetryCount: 3,
	}

	result := InitScraperClient(settings, nil, models.FlareSolverrConfig{})
	assert.NotNil(t, result)
	assert.NotNil(t, result.Client)
	assert.False(t, result.ProxyEnabled)
}

func TestInitScraperClient_WithProxy(t *testing.T) {
	settings := &models.ScraperSettings{
		Enabled:    true,
		Timeout:    30,
		RetryCount: 3,
		Proxy: &models.ProxyConfig{
			Enabled: true,
			Profile: "test",
			Profiles: map[string]models.ProxyProfile{
				"test": {URL: "http://proxy:8080"},
			},
		},
	}

	result := InitScraperClient(settings, nil, models.FlareSolverrConfig{})
	assert.NotNil(t, result)
	assert.NotNil(t, result.Client)
	// No global proxy configured: the resolver's circuit breaker forces Direct
	// mode for every scraper, so the flag must report no proxy even when the
	// scraper carries its own enabled proxy override.
	assert.False(t, result.ProxyEnabled)
}

func TestInitScraperClient_WithGlobalProxy(t *testing.T) {
	settings := &models.ScraperSettings{
		Enabled:    true,
		Timeout:    30,
		RetryCount: 3,
	}

	globalProxy := &models.ProxyConfig{
		Enabled: true,
		Profile: "test",
		Profiles: map[string]models.ProxyProfile{
			"test": {URL: "http://global-proxy:8080"},
		},
	}

	result := InitScraperClient(settings, globalProxy, models.FlareSolverrConfig{})
	assert.NotNil(t, result)
	assert.NotNil(t, result.Client)
	assert.True(t, result.ProxyEnabled)
}
