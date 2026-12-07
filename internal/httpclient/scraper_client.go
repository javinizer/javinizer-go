package httpclient

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperconfig"
	"github.com/javinizer/javinizer-go/internal/timeout"
)

// DefaultTimeout and DefaultRetryCount define the default HTTP client timeout and retry count for scrapers.
const (
	DefaultTimeout    = 30 * time.Second
	DefaultRetryCount = 3
)

// ScraperClientResult bundles a configured scraper HTTP client with optional FlareSolverr and resolved proxy state.
type ScraperClientResult struct {
	Client       *resty.Client
	FlareSolverr *FlareSolverr
	ProxyProfile *models.ProxyProfile
	ProxyEnabled bool
}

// ScraperOption configures a scraper HTTP client at construction.
type ScraperOption func(*scraperClientConfig)

type scraperClientConfig struct {
	headers           map[string]string
	cookies           map[string]string
	allowFlareSolverr bool
}

// WithHeaders returns a ScraperOption that merges headers into the client's request defaults.
func WithHeaders(headers map[string]string) ScraperOption {
	return func(c *scraperClientConfig) {
		if c.headers == nil {
			c.headers = make(map[string]string)
		}
		for k, v := range headers {
			c.headers[k] = v
		}
	}
}

// WithCookies returns a ScraperOption that sets cookies sent with each scraper request.
func WithCookies(cookies map[string]string) ScraperOption {
	return func(c *scraperClientConfig) {
		c.cookies = cookies
	}
}

// WithFlareSolverr opts the scraper client into FlareSolverr when both scraper and global FlareSolverr settings are enabled.
func WithFlareSolverr() ScraperOption {
	return func(c *scraperClientConfig) {
		c.allowFlareSolverr = true
	}
}

func applyScraperOptions(opts []ScraperOption) scraperClientConfig {
	cfg := scraperClientConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

func resolveScraperTimeoutAndRetries(settings *models.ScraperSettings) (time.Duration, int) {
	reqTimeout := DefaultTimeout
	retryCount := DefaultRetryCount
	if settings == nil {
		return reqTimeout, retryCount
	}
	if settings.Timeout > 0 {
		resolved := timeout.FromConfig("scrapers.timeout_seconds", settings.Timeout, DefaultTimeout)
		logging.Debugf("HTTPClient: scraper per-request timeout=%s", resolved)
		reqTimeout = resolved.Duration
	}
	if settings.RetryCount > 0 || settings.HasExplicitRetryCount() {
		retryCount = settings.RetryCount
	}
	return reqTimeout, retryCount
}

func applyScraperClientDefaults(client *resty.Client, headers, cookies map[string]string) {
	for k, v := range headers {
		client.SetHeader(k, v)
	}
	if len(cookies) > 0 {
		if cookieHeader := buildCookieHeader(cookies); cookieHeader != "" {
			if existing := client.Header.Get("Cookie"); existing != "" {
				cookieHeader = existing + "; " + cookieHeader
			}
			client.SetHeader("Cookie", cookieHeader)
		}
	}
}

func buildCookieHeader(cookies map[string]string) string {
	parts := make([]string, 0, len(cookies))
	for name, value := range cookies {
		if !isValidCookieName(name) {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s=%s", name, sanitizeCookieValue(value)))
	}
	return strings.Join(parts, "; ")
}

func isValidCookieName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if !isTokenChar(r) {
			return false
		}
	}
	return true
}

func isTokenChar(r rune) bool {
	return (r >= 'A' && r <= 'Z') ||
		(r >= 'a' && r <= 'z') ||
		(r >= '0' && r <= '9') ||
		r == '-' || r == '_' ||
		r == '!' || r == '#' || r == '$' || r == '%' || r == '&' || r == '\'' ||
		r == '*' || r == '+' || r == '.' || r == '^' || r == '`' || r == '|' || r == '~'
}

func sanitizeCookieValue(value string) string {
	return strings.Map(func(r rune) rune {
		if r == ';' || r == '"' || r == '\\' || r == '\r' || r == '\n' || unicode.IsControl(r) {
			return -1
		}
		return r
	}, value)
}

// BuildScraperClient builds a configured scraper HTTP client and returns an error if proxy configuration is invalid.
func BuildScraperClient(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig, opts ...ScraperOption) (*ScraperClientResult, error) {
	cfg := applyScraperOptions(opts)
	reqTimeout, retryCount := resolveScraperTimeoutAndRetries(settings)

	globalProxyVal := models.ProxyConfig{}
	if globalProxy != nil {
		globalProxyVal = *globalProxy
	}
	var scraperProxy *models.ProxyConfig
	if settings != nil {
		scraperProxy = settings.Proxy
	}

	proxyEnabled := scraperconfig.ResolveScraperProxyMode(globalProxyVal, scraperProxy) != scraperconfig.ScraperProxyModeDirect
	proxyProfile := models.ResolveScraperProxy(globalProxyVal, scraperProxy)

	var client *resty.Client
	var fs *FlareSolverr
	var err error

	if cfg.allowFlareSolverr && settings != nil && settings.UseFlareSolverr && globalFlareSolverr.Enabled {
		fsResult, fsErr := NewRestyClientWithFlareSolverr(proxyProfile, globalFlareSolverr, reqTimeout, retryCount)
		if fsErr != nil {
			logging.Warnf("BuildScraperClient: FlareSolverr creation failed, falling back: %v", fsErr)
			client, err = NewRestyClient(proxyProfile, reqTimeout, retryCount)
		} else {
			client = fsResult.Client
			fs = fsResult.FlareSolverr
		}
	} else {
		client, err = NewRestyClient(proxyProfile, reqTimeout, retryCount)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP client: %w", err)
	}

	applyScraperClientDefaults(client, cfg.headers, cfg.cookies)

	return &ScraperClientResult{
		Client:       client,
		FlareSolverr: fs,
		ProxyProfile: proxyProfile,
		ProxyEnabled: proxyEnabled,
	}, nil
}

// InitScraperClient builds a scraper HTTP client from scraper and global settings, falling back to an explicit no-proxy client on proxy configuration errors.
func InitScraperClient(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig, opts ...ScraperOption) *ScraperClientResult {
	result, err := BuildScraperClient(settings, globalProxy, globalFlareSolverr, opts...)
	if err != nil {
		logging.Errorf("InitScraperClient: Failed to create HTTP client: %v, using no-proxy fallback", err)
		cfg := applyScraperOptions(opts)
		reqTimeout, retryCount := resolveScraperTimeoutAndRetries(settings)
		client := NewRestyClientNoProxy(reqTimeout, retryCount)
		applyScraperClientDefaults(client, cfg.headers, cfg.cookies)
		return &ScraperClientResult{Client: client}
	}

	if result.ProxyEnabled && result.ProxyProfile != nil && result.ProxyProfile.URL != "" {
		logging.Infof("InitScraperClient: Using proxy %s", SanitizeProxyURL(result.ProxyProfile.URL))
	}

	return result
}
