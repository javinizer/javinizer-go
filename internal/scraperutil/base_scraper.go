package scraperutil

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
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

// NewHTMLBaseScraper builds a standard HTML HTTP client and initializes a BaseScraper.
func NewHTMLBaseScraper(
	displayName, defaultBaseURL, acceptLanguage string,
	settings *models.ScraperSettings,
	globalProxy *models.ProxyConfig,
	globalFlareSolverr models.FlareSolverrConfig,
	extraOpts ...httpclient.ScraperOption,
) BaseScraper {
	headerMaps := []map[string]string{
		httpclient.StandardHTMLHeaders(),
		httpclient.UserAgentHeader(settings.UserAgent),
	}
	if acceptLanguage != "" {
		headerMaps = append(headerMaps, map[string]string{"Accept-Language": acceptLanguage})
	}
	opts := make([]httpclient.ScraperOption, 0, len(extraOpts)+1)
	opts = append(opts, httpclient.WithHeaders(httpclient.CombineHeaders(headerMaps...)))
	opts = append(opts, extraOpts...)
	result := httpclient.InitScraperClient(settings, globalProxy, globalFlareSolverr, opts...)
	return NewBaseScraper(displayName, defaultBaseURL, settings, result)
}

// NewOptionalImageClient returns an image HTTP client when a download proxy is configured, or nil otherwise.
func NewOptionalImageClient(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, downloadProxy ...*models.ProxyConfig) *resty.Client {
	if (len(downloadProxy) > 0 && downloadProxy[0] != nil) || (settings != nil && settings.DownloadProxy != nil) {
		return httpclient.NewImageClient(settings, globalProxy, downloadProxy...)
	}
	return nil
}

// FetchDocument fetches HTML, checks HTTP status via CheckHTTPStatus, and parses the document.
func (b *BaseScraper) FetchDocument(ctx context.Context, targetURL, displayName string, checkChallenge bool) (*goquery.Document, string, error) {
	return FetchDocument(ctx, b.RateLimiter, b.Client, targetURL, displayName, checkChallenge)
}

// FetchDetailDocument fetches a detail page, verifies HTTP 200 (optionally mapping 404 to a not-found error when notFoundID is non-empty), and parses the document.
func (b *BaseScraper) FetchDetailDocument(ctx context.Context, targetURL, displayName, notFoundID string, checkChallenge bool) (*goquery.Document, string, error) {
	html, status, err := FetchHTML(ctx, b.RateLimiter, b.Client, targetURL, displayName, checkChallenge)
	if err != nil {
		return nil, "", fmt.Errorf("failed to fetch %s detail page: %w", displayName, err)
	}
	if status == http.StatusNotFound && notFoundID != "" {
		return nil, "", models.NewScraperNotFoundError(displayName, fmt.Sprintf("movie %s not found on %s", notFoundID, displayName))
	}
	if status != http.StatusOK {
		return nil, "", models.NewScraperStatusError(displayName, status, fmt.Sprintf("%s returned status code %d", displayName, status))
	}
	doc, err := ParseHTMLDocument(html, fmt.Sprintf("failed to parse %s detail page", displayName))
	if err != nil {
		return nil, "", err
	}
	return doc, html, nil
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
