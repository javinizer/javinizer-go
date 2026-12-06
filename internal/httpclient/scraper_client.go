package httpclient

import (
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperconfig"
)

// ScraperHTTPClientOption configures a scraper HTTP client at construction.
type ScraperHTTPClientOption func(*scraperHTTPConfig)

type scraperHTTPConfig struct {
	headers   map[string]string
	cookies   map[string]string
	withProxy bool
}

// WithScraperHeaders returns an option that merges the given HTTP headers into a scraper client's request defaults.
func WithScraperHeaders(headers map[string]string) ScraperHTTPClientOption {
	return func(c *scraperHTTPConfig) {
		if c.headers == nil {
			c.headers = make(map[string]string)
		}
		for k, v := range headers {
			c.headers[k] = v
		}
	}
}

// WithScraperCookies returns an option that sets the cookies sent with each scraper request.
func WithScraperCookies(cookies map[string]string) ScraperHTTPClientOption {
	return func(c *scraperHTTPConfig) {
		c.cookies = cookies
	}
}

// WithProxyProfile returns an option that enables proxy support on the scraper client.
func WithProxyProfile() ScraperHTTPClientOption {
	return func(c *scraperHTTPConfig) {
		c.withProxy = true
	}
}

func newScraperHTTPClient(cfg *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig, opts ...ScraperHTTPClientOption) (*resty.Client, error) {
	httpOpts := &scraperHTTPConfig{}
	for _, opt := range opts {
		opt(httpOpts)
	}

	var scraperOpts []ScraperOption
	if len(httpOpts.headers) > 0 {
		scraperOpts = append(scraperOpts, WithHeaders(httpOpts.headers))
	}
	if len(httpOpts.cookies) > 0 {
		scraperOpts = append(scraperOpts, withCookies(httpOpts.cookies))
	}

	builder := FromScraperSettings(cfg, globalProxy, globalFlareSolverr, scraperOpts...)

	if httpOpts.withProxy {
		client, _, err := builder.BuildWithProxy()
		return client, err
	}

	return builder.BuildClient()
}

// ScraperClientResult bundles a configured scraper HTTP client with its resolved proxy state.
type ScraperClientResult struct {
	Client       *resty.Client
	FlareSolverr *FlareSolverr
	ProxyProfile *models.ProxyProfile
	ProxyEnabled bool
}

// NewFallbackScraperClient creates a no-proxy scraper client with default timeout/retry fallbacks and configured headers and cookies.
func NewFallbackScraperClient(settings *models.ScraperSettings, opts ...ScraperHTTPClientOption) *resty.Client {
	timeout := DefaultTimeout
	retryCount := DefaultRetryCount
	if settings != nil {
		if settings.Timeout > 0 {
			timeout = time.Duration(settings.Timeout) * time.Second
		}
		if settings.RetryCount > 0 || settings.HasExplicitRetryCount() {
			retryCount = settings.RetryCount
		}
	}

	client := NewRestyClientNoProxy(timeout, retryCount)

	httpOpts := &scraperHTTPConfig{}
	for _, opt := range opts {
		opt(httpOpts)
	}
	for k, v := range httpOpts.headers {
		client.SetHeader(k, v)
	}
	if len(httpOpts.cookies) > 0 {
		if cookieHeader := (&ScraperClientBuilder{}).buildCookieHeader(httpOpts.cookies); cookieHeader != "" {
			if existing := client.Header.Get("Cookie"); existing != "" {
				cookieHeader = existing + "; " + cookieHeader
			}
			client.SetHeader("Cookie", cookieHeader)
		}
	}
	return client
}

// InitScraperClient builds a scraper HTTP client from scraper and global proxy settings, applying the given options.
func InitScraperClient(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig, opts ...ScraperHTTPClientOption) *ScraperClientResult {
	// Preserve decoded numeric presence instead of reconstructing a literal,
	// which would turn an explicit retry_count: 0 back into an omitted value.
	scraperCfg := settings.Clone()
	// Retain this helper's existing opt-in behavior: settings cookies and
	// FlareSolverr are not forwarded here; callers supply cookie options.
	scraperCfg.Cookies = nil
	scraperCfg.UseFlareSolverr = false

	globalProxyVal := models.ProxyConfig{}
	if globalProxy != nil {
		globalProxyVal = *globalProxy
	}

	proxyEnabled := scraperconfig.ResolveScraperProxyMode(globalProxyVal, settings.Proxy) != scraperconfig.ScraperProxyModeDirect

	proxyConfig := models.ResolveScraperProxy(globalProxyVal, settings.Proxy)

	allOpts := append([]ScraperHTTPClientOption{WithProxyProfile()}, opts...)

	client, err := newScraperHTTPClient(&scraperCfg, globalProxy, globalFlareSolverr, allOpts...)
	if err != nil {
		logging.Errorf("InitScraperClient: Failed to create HTTP client: %v, using no-proxy fallback", err)
		client = NewFallbackScraperClient(settings, opts...)
		proxyEnabled = false
		proxyConfig = nil
	}

	if proxyEnabled && proxyConfig.URL != "" {
		logging.Infof("InitScraperClient: Using proxy %s", SanitizeProxyURL(proxyConfig.URL))
	}

	return &ScraperClientResult{
		Client:       client,
		ProxyProfile: proxyConfig,
		ProxyEnabled: proxyEnabled,
	}
}
