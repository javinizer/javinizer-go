package httpclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
	"golang.org/x/net/proxy"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
)

var socks5Dialer = proxy.SOCKS5

// SanitizeProxyURL removes credentials from proxy URL for safe logging
func SanitizeProxyURL(proxyURL string) string {
	u, err := url.Parse(normalizeProxyURL(proxyURL))
	if err != nil {
		return proxyURL // Return as-is if unparseable
	}
	if u.User != nil {
		// Replace user info with [REDACTED]
		u.User = url.User("[REDACTED]")
	}
	return u.String()
}

func normalizeProxyURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, "://") {
		return trimmed
	}
	// Allow host:port inputs by defaulting to HTTP proxy scheme.
	return "http://" + trimmed
}

// newDirectTransport preserves the default transport's safety timeouts while
// enforcing config-only proxy behavior. Cloning without proxy configuration
// cannot return a configuration error.
func newDirectTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return transport
}

func resolveProxyAuth(parsedProxyURL *url.URL, proxyProfile *models.ProxyProfile) (string, string, bool) {
	username := proxyProfile.Username
	password := proxyProfile.Password
	if parsedProxyURL.User != nil {
		if username == "" {
			username = parsedProxyURL.User.Username()
		}
		if password == "" {
			if p, ok := parsedProxyURL.User.Password(); ok {
				password = p
			}
		}
	}
	if username != "" || password != "" {
		return username, password, true
	}
	return "", "", false
}

// NewTransport creates an http.Transport with optional proxy support
func NewTransport(proxyProfile *models.ProxyProfile) (*http.Transport, error) {
	return newTransport(proxyProfile, proxy.Direct)
}

// NewSSRFSafeTransport creates an SSRF-hardened http.Transport with optional proxy support.
// Proxy host connections allow public IPs plus allowedProxyCIDRs; target dials over SOCKS5
// and direct connections remain strictly public.
func NewSSRFSafeTransport(proxyProfile *models.ProxyProfile, allowedProxyCIDRs []*net.IPNet, dialBudget time.Duration) (*http.Transport, error) {
	forward := ssrf.NewPinnedDialer(allowedProxyCIDRs, dialBudget)
	transport, err := newTransport(proxyProfile, forward)
	if err != nil {
		return nil, err
	}
	if transport.Proxy != nil {
		ssrf.WrapTransportWithAllowedCIDRs(transport, allowedProxyCIDRs, dialBudget)
	} else {
		ssrf.WrapTransportWithSSRFCheck(transport, dialBudget)
	}
	return transport, nil
}

// NewProxyHostSSRFSafeTransport creates an http.Transport for an explicit proxy
// profile that enforces SSRF checks on the proxy endpoint itself while
// delegating target hostname DNS resolution to the proxy.
func NewProxyHostSSRFSafeTransport(proxyProfile *models.ProxyProfile, allowedProxyCIDRs []*net.IPNet, dialBudget time.Duration) (*http.Transport, error) {
	if proxyProfile == nil || strings.TrimSpace(proxyProfile.URL) == "" {
		return NewSSRFSafeTransport(nil, allowedProxyCIDRs, dialBudget)
	}
	forward := ssrf.NewPinnedDialer(allowedProxyCIDRs, dialBudget)
	transport, err := newTransport(proxyProfile, forward)
	if err != nil {
		return nil, err
	}
	if transport.Proxy != nil {
		ssrf.WrapTransportWithAllowedCIDRs(transport, allowedProxyCIDRs, dialBudget)
	}
	return transport, nil
}

func newTransport(proxyProfile *models.ProxyProfile, forward proxy.Dialer) (*http.Transport, error) {
	if proxyProfile != nil && proxyProfile.URL != "" {
		logging.Debugf("HTTPClient: Creating transport with proxy: %s", SanitizeProxyURL(proxyProfile.URL))
	} else {
		logging.Debugf("HTTPClient: Creating transport without proxy")
	}

	transport := newDirectTransport()

	if proxyProfile != nil && proxyProfile.URL != "" {
		parsedProxyURL, err := url.Parse(normalizeProxyURL(proxyProfile.URL))
		if err != nil {
			return nil, fmt.Errorf("invalid proxy URL: %w", err)
		}

		username, password, hasAuth := resolveProxyAuth(parsedProxyURL, proxyProfile)
		if proxyProfile.Username != "" && proxyProfile.Password != "" {
			parsedProxyURL.User = url.UserPassword(proxyProfile.Username, proxyProfile.Password)
		}

		if strings.EqualFold(parsedProxyURL.Scheme, "socks5") || strings.EqualFold(parsedProxyURL.Scheme, "socks5h") {
			var auth *proxy.Auth
			if hasAuth {
				auth = &proxy.Auth{
					User:     username,
					Password: password,
				}
			}
			dialer, err := socks5Dialer("tcp", parsedProxyURL.Host, auth, forward)
			if err != nil {
				return nil, fmt.Errorf("failed to create SOCKS5 dialer: %w", err)
			}
			if contextDialer, ok := dialer.(proxy.ContextDialer); ok {
				transport.DialContext = contextDialer.DialContext
			} else {
				transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
					return dialer.Dial(network, addr)
				}
			}
			transport.Proxy = nil
		} else {
			transport.Proxy = http.ProxyURL(parsedProxyURL)
		}
	}

	return transport, nil
}

// NewHTTPClient creates a standard http.Client with proxy support
func NewHTTPClient(proxyProfile *models.ProxyProfile, timeout time.Duration) (*http.Client, error) {
	transport, err := NewTransport(proxyProfile)
	if err != nil {
		return nil, err
	}

	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
	}, nil
}

// NewRestyClient creates a resty.Client with proxy support
func NewRestyClient(proxyProfile *models.ProxyProfile, timeout time.Duration, retries int) (*resty.Client, error) {
	if proxyProfile != nil && proxyProfile.URL != "" {
		logging.Debugf("HTTPClient: Creating Resty client with proxy: %s", SanitizeProxyURL(proxyProfile.URL))
	} else {
		logging.Debugf("HTTPClient: Creating Resty client without proxy")
	}

	transport, err := NewTransport(proxyProfile)
	if err != nil {
		return nil, err
	}

	client := resty.New()
	client.SetTimeout(timeout)
	client.SetRetryCount(retries)
	client.AddRetryCondition(retryFailedBeforeResponse)
	client.SetTransport(transport)

	return client, nil
}

// NewRestyClientNoProxy creates a resty.Client that explicitly bypasses
// environment proxy variables by using a no-proxy transport.
func NewRestyClientNoProxy(timeout time.Duration, retries int) *resty.Client {
	client := resty.New()
	client.SetTimeout(timeout)
	client.SetRetryCount(retries)
	client.AddRetryCondition(retryFailedBeforeResponse)

	logging.Debugf("HTTPClient: Creating transport without proxy")
	client.SetTransport(newDirectTransport())
	return client
}

// retryFailedBeforeResponse retries a request whose connection failed before
// any response arrived, unless it timed out: a timed-out attempt already used
// the whole timeout, so retrying would multiply the wait. Resty passes a nil
// response for its own pre-request errors and a response with RawResponse set
// when response middleware such as SetResult parsing fails; neither is retried.
func retryFailedBeforeResponse(resp *resty.Response, err error) bool {
	var netErr net.Error
	timedOut := errors.As(err, &netErr) && netErr.Timeout()
	return err != nil && resp != nil && resp.RawResponse == nil && !timedOut
}

// NewRestyClientWithFlareSolverr creates a resty.Client with optional FlareSolverr support
// Note: FlareSolverr config is passed separately since it's at ScrapersConfig.FlareSolverr (top-level),
// not inside ProxyConfig (which only holds proxy settings).
// Per N-8: returns *ScraperClientResult instead of 3-value tuple.
func NewRestyClientWithFlareSolverr(proxyProfile *models.ProxyProfile, flaresolverrCfg models.FlareSolverrConfig, timeout time.Duration, retries int) (*ScraperClientResult, error) {
	client, err := NewRestyClient(proxyProfile, timeout, retries)
	if err != nil {
		return nil, err
	}

	// If no flaresolverr config or disabled, return plain client
	if !flaresolverrCfg.Enabled {
		return &ScraperClientResult{
			Client:       client,
			FlareSolverr: nil,
		}, nil
	}

	// If FlareSolverr is enabled, create a client
	fs, err := newFlareSolverr(&flaresolverrCfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create FlareSolverr client: %w", err)
	}
	fs.requestProxy = buildFlareSolverrRequestProxy(proxyProfile)
	if fs.requestProxy != nil {
		logging.Infof("FlareSolverr request proxy enabled: %s", SanitizeProxyURL(fs.requestProxy.URL))
	}
	logging.Infof("FlareSolverr enabled at %s", flaresolverrCfg.URL)

	return &ScraperClientResult{
		Client:       client,
		FlareSolverr: fs,
	}, nil
}
