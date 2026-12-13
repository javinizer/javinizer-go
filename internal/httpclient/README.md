# HTTP Client Package

## Overview

Use `BuildScraperClient` when the caller must handle client construction errors.
`InitScraperClient` logs an error and falls back to a direct connection if
construction fails. Neither function requires a proxy to be present. If a scraper
must use a proxy, check the resolved profile before sending a request.

## Usage Examples

### Simple Scrapers (No ProxyProfile needed)

This example returns the configured Resty client. The caller supplies non-nil
scraper settings for the user agent.

```go
package example

import (
	"github.com/go-resty/resty/v2"

	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
)

func NewHTTPClient(cfg *models.ScraperSettings, globalProxy *models.ProxyConfig) (*resty.Client, error) {
	result, err := httpclient.BuildScraperClient(cfg, globalProxy, models.FlareSolverrConfig{},
		httpclient.WithHeaders(httpclient.StandardHTMLHeaders()),
		httpclient.WithHeaders(httpclient.UserAgentHeader(cfg.UserAgent)),
	)
	if err != nil {
		return nil, err
	}
	return result.Client, nil
}
```

### FlareSolverr Scrapers (Browser bypass)

To opt in, pass the global `models.FlareSolverrConfig` and `WithFlareSolverr()`.
The scraper's `UseFlareSolverr` and the global `Enabled` fields must both be true.
If FlareSolverr initialization fails, the factory tries a plain Resty client with
this same proxy profile. Check `result.FlareSolverr` before use.

### Browser Scrapers (Need ProxyProfile)

Keep the `*httpclient.ScraperClientResult` instead of returning only `result.Client`.
`result.ProxyProfile` is a `*models.ProxyProfile`. `result.ProxyEnabled` reports
the selected mode, not whether the profile contains a usable URL. Check for a
nil profile or an empty `URL` before passing it to browser automation.

## Header Presets

| Preset | Description |
|--------|-------------|
| `StandardHTMLHeaders()` | Standard browser headers for HTML pages |
| `JSONAPIHeaders()` | Headers for JSON API requests |
| `DMMHeaders()` | DMM-specific headers with cookies |
| `R18DevHeaders()` | R18Dev API headers |
| `RefererHeader(url)` | Creates a Referer header |
| `UserAgentHeader(ua)` | User-Agent header with default fallback |

### Combining Headers

Later maps replace earlier values for the same key.

```go
headers := httpclient.CombineHeaders(
	httpclient.StandardHTMLHeaders(),
	httpclient.UserAgentHeader("custom-agent"),
	httpclient.RefererHeader("https://example.com"),
)
```

### Merging Cookies

`WithCookies` appends cookies to an existing `Cookie` header. Supply one map.
A later `WithCookies` replaces the earlier map. The client skips invalid names,
strips unsafe characters from values, and does not guarantee map order.

```go
opts := []httpclient.ScraperOption{
	httpclient.WithHeaders(httpclient.DMMHeaders()),
	httpclient.WithCookies(map[string]string{"session": "abc123"}),
}
```

## Functional Options

| `ScraperOption` | Effect |
|--------|-------------|
| `WithHeaders(m)` | Merge request headers. |
| `WithCookies(m)` | Set the cookie map. |
| `WithFlareSolverr()` | Allow FlareSolverr when both settings enable it. |

Set `Timeout` in seconds and `RetryCount` on `models.ScraperSettings`.
The factory defaults to 30 seconds per request and three retries. An explicitly
configured zero retry count disables retries. The factory's retry condition
covers non-timeout failures before a response arrives, not HTTP error statuses.

## Builder Methods

The package exports functions rather than a chainable builder. Both scraper
functions take settings, a global proxy pointer, global FlareSolverr settings,
and optional `ScraperOption` values.

| Function | Returns |
|--------|---------|
| `BuildScraperClient` | `(*ScraperClientResult, error)` |
| `InitScraperClient` | `*ScraperClientResult` with direct fallback |
| `NewRestyClient(profile, timeout, retries)` | `(*resty.Client, error)` |
| `NewRestyClientNoProxy(timeout, retries)` | `*resty.Client` |
| `NewHTTPClient(profile, timeout)` | `(*http.Client, error)` |
| `NewRestyClientWithFlareSolverr(profile, cfg, timeout, retries)` | `(*ScraperClientResult, error)` |

## FlareSolverr Usage

Use `ResolveURLCtx` for a request that requires FlareSolverr. It returns the
HTML, cookies, and an error. This example owns the client for one call. If a
scraper reuses the client, close FlareSolverr when the scraper shuts down.

```go
package example

import (
	"context"
	"errors"

	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
)

func Resolve(ctx context.Context, cfg *models.ScraperSettings, proxy *models.ProxyConfig, fs models.FlareSolverrConfig, target string) (string, error) {
	result, err := httpclient.BuildScraperClient(cfg, proxy, fs, httpclient.WithFlareSolverr())
	if err != nil {
		return "", err
	}
	if result.FlareSolverr == nil {
		return "", errors.New("FlareSolverr unavailable")
	}
	defer result.FlareSolverr.Close()
	html, _, err := result.FlareSolverr.ResolveURLCtx(ctx, target)
	return html, err
}
```

## Proxy Support

`NewTransport` supports HTTP, HTTPS, SOCKS5, and SOCKS5h proxy URLs and proxy
credentials. A bare `host:port` uses HTTP. Direct transports ignore environment
proxy variables.

- If the global proxy is disabled, all scrapers connect directly.
- If the global proxy is enabled, a nil scraper override inherits the global
  profile. A disabled override selects a direct connection.
- An enabled override selects a named global profile. A missing or unknown name
  falls back to the global profile. A matching profile inherits missing URL and
  credential fields from the global profile.

Ordinary scraper clients do not apply the [SSRF checks](../ssrf/README.md).
`NewSSRFSafeTransport` checks dial endpoints. For HTTP and HTTPS proxies, the
media proxy and proxy test also pin the target through `internal/ssrf`.

## Migration Guide

### Before (Duplicated Code)

A manually constructed `resty.New()` client needs its own timeout, retry,
transport, and header configuration.

### After (Using Factory)

Use the [simple scraper example](#simple-scrapers-no-proxyprofile-needed) for
explicit error handling. Use `InitScraperClient` only if a direct fallback is
acceptable. Pass header and cookie options at construction.

## Architecture

- [scraper_client.go](scraper_client.go) resolves settings and applies options.
- [factory.go](factory.go) constructs transports, HTTP clients, and Resty clients.
- [presets.go](presets.go) defines header maps.
- [flaresolverr.go](flaresolverr.go) manages requests and sessions.
- [image_probe.go](image_probe.go) selects the image client and probes dimensions.

## Testing

```bash
go test ./internal/httpclient/...
go test -race ./internal/httpclient/...
```
