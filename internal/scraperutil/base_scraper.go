package scraperutil

import (
	"strings"
	"time"

	"github.com/go-resty/resty/v2"

	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
)

// BaseScraper holds shared client, configuration, and lifecycle state embedded by HTTP scrapers.
type BaseScraper struct {
	Client      *resty.Client
	Enabled     bool
	BaseURL     string
	RateLimiter *ratelimit.Limiter
	Settings    models.ScraperSettings
}

// NewBaseScraper initializes a BaseScraper and logs proxy usage when displayName is non-empty.
func NewBaseScraper(
	displayName, defaultBaseURL string,
	settings *models.ScraperSettings,
	result *httpclient.ScraperClientResult,
) BaseScraper {
	if displayName != "" && result.ProxyEnabled && result.ProxyProfile != nil && strings.TrimSpace(result.ProxyProfile.URL) != "" {
		logging.Infof("%s: Using proxy %s", displayName, httpclient.SanitizeProxyURL(result.ProxyProfile.URL))
	}
	return BaseScraper{
		Client:      result.Client,
		Enabled:     settings.Enabled,
		BaseURL:     ResolveBaseURL(settings.BaseURL, defaultBaseURL),
		RateLimiter: ratelimit.NewLimiter(time.Duration(settings.RateLimit) * time.Millisecond),
		Settings:    *settings,
	}
}

// IsEnabled reports whether the scraper is enabled.
func (b *BaseScraper) IsEnabled() bool { return b.Enabled }

// Config returns a cloned copy of the scraper's settings.
func (b *BaseScraper) Config() *models.ScraperSettings {
	cloned := b.Settings.Clone()
	return &cloned
}

// Close releases resources held by the scraper.
func (b *BaseScraper) Close() error { return nil }
