package scraperutil

import (
	"context"
	"fmt"
	"net/http"
	"sync"

	"github.com/go-resty/resty/v2"

	"github.com/javinizer/javinizer-go/internal/challengedetect"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
)

// FlareSolverrResolver resolves a URL through a challenge-solving browser proxy.
type FlareSolverrResolver interface {
	ResolveURLCtx(ctx context.Context, targetURL string) (string, []http.Cookie, error)
}

// CookieStore holds session cookies keyed by cookie name for concurrent reuse.
// The zero value is ready to use.
type CookieStore struct {
	mu      sync.Mutex
	cookies map[string]http.Cookie
}

// Store records non-empty-named cookies, replacing any prior cookie with the same name.
func (s *CookieStore) Store(cookies []http.Cookie) {
	if s == nil || len(cookies) == 0 {
		return
	}
	s.mu.Lock()
	if s.cookies == nil {
		s.cookies = make(map[string]http.Cookie, len(cookies))
	}
	for _, c := range cookies {
		if c.Name != "" {
			s.cookies[c.Name] = c
		}
	}
	s.mu.Unlock()
}

// Snapshot returns copies of all stored cookies, or nil when empty.
func (s *CookieStore) Snapshot() []*http.Cookie {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.cookies) == 0 {
		return nil
	}
	out := make([]*http.Cookie, 0, len(s.cookies))
	for _, c := range s.cookies {
		cc := c
		out = append(out, &cc)
	}
	return out
}

// SessionFetchOptions configures FetchSessionPage and ClassifySessionResponse.
type SessionFetchOptions struct {
	DisplayName        string
	Client             *resty.Client
	Limiter            *ratelimit.Limiter
	FlareSolverr       FlareSolverrResolver
	Cookies            *CookieStore
	ValidateURL        func(string) error
	RedactURL          func(string) string
	CheckBlocked       func(html string) error
	WrapDirectError    func(err error) error
	WrapRateLimitError func(err error) error
	DirectOnly         bool
}

// FetchSessionPage performs a rate-limited direct HTTP GET with stored session cookies,
// escalating to FlareSolverr when a challenge or non-200 response is returned and a solver
// is configured.
func FetchSessionPage(ctx context.Context, targetURL string, opts SessionFetchOptions) (string, error) {
	if opts.ValidateURL != nil {
		if err := opts.ValidateURL(targetURL); err != nil {
			return "", err
		}
	}
	if opts.Limiter != nil {
		if err := opts.Limiter.Wait(ctx); err != nil {
			if opts.WrapRateLimitError != nil {
				return "", opts.WrapRateLimitError(err)
			}
			return "", err
		}
	}

	logURL := targetURL
	if opts.RedactURL != nil {
		logURL = opts.RedactURL(targetURL)
	}

	req := opts.Client.R().SetContext(ctx)
	if cookies := opts.Cookies.Snapshot(); len(cookies) > 0 {
		req.SetCookies(cookies)
	}
	resp, err := req.Get(targetURL)
	if opts.DirectOnly {
		return ClassifySessionResponse(resp, err, opts)
	}

	if err == nil && resp != nil && resp.StatusCode() == http.StatusOK {
		html := resp.String()
		if opts.CheckBlocked != nil {
			if blockedErr := opts.CheckBlocked(html); blockedErr != nil {
				return "", blockedErr
			}
		}
		if !challengedetect.IsCloudflareChallengePage(html) {
			return html, nil
		}
		logging.Warnf("%s: Direct request returned Cloudflare challenge, escalating to FlareSolverr: %s", opts.DisplayName, logURL)
	} else if err == nil && resp != nil {
		logging.Debugf("%s: Direct request returned status %d for %s", opts.DisplayName, resp.StatusCode(), logURL)
	}

	if opts.FlareSolverr != nil {
		logging.Infof("%s: Using FlareSolverr for %s", opts.DisplayName, logURL)
		html, cookies, fsErr := opts.FlareSolverr.ResolveURLCtx(ctx, targetURL)
		if fsErr == nil {
			if opts.CheckBlocked != nil {
				if blockedErr := opts.CheckBlocked(html); blockedErr != nil {
					return "", blockedErr
				}
			}
			if challengedetect.IsCloudflareChallengePage(html) {
				return "", models.NewScraperChallengeError(
					opts.DisplayName,
					fmt.Sprintf("%s returned a Cloudflare challenge page (request blocked; check FlareSolverr/proxy configuration)", opts.DisplayName),
				)
			}
			opts.Cookies.Store(cookies)
			return html, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		logging.Warnf("%s: FlareSolverr failed, falling back to direct request result: %v", opts.DisplayName, fsErr)
	}

	return ClassifySessionResponse(resp, err, opts)
}

// ClassifySessionResponse translates a direct HTTP response or transport error into
// HTML or a structured scraper error.
func ClassifySessionResponse(resp *resty.Response, err error, opts SessionFetchOptions) (string, error) {
	if err != nil {
		if opts.WrapDirectError != nil {
			return "", opts.WrapDirectError(err)
		}
		return "", err
	}
	if resp.StatusCode() != http.StatusOK {
		return "", models.NewScraperStatusError(
			opts.DisplayName,
			resp.StatusCode(),
			fmt.Sprintf("%s returned status code %d", opts.DisplayName, resp.StatusCode()),
		)
	}

	html := resp.String()
	if opts.CheckBlocked != nil {
		if blockedErr := opts.CheckBlocked(html); blockedErr != nil {
			return "", blockedErr
		}
	}
	if challengedetect.IsCloudflareChallengePage(html) {
		return "", models.NewScraperChallengeError(
			opts.DisplayName,
			fmt.Sprintf("%s returned a Cloudflare challenge page (request blocked; enable FlareSolverr or adjust proxy/IP)", opts.DisplayName),
		)
	}
	return html, nil
}
