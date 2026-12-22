package httpclient_test

import (
	"context"

	"github.com/go-resty/resty/v2"
	httpclient "github.com/javinizer/javinizer-go/internal/httpclient"
)

// This file demonstrates the FlareSolverr integration pattern for scrapers
// It is in the httpclient_test package so it will only be built when tests are run

// ExampleScraper demonstrates how a scraper can use FlareSolverr
// This pattern should be used by scrapers that need to bypass Cloudflare protection
type ExampleScraper struct {
	client       *resty.Client
	flaresolverr *httpclient.FlareSolverr // May be nil if not enabled
	enabled      bool
}

// fetchPage demonstrates the pattern for fetching a page with optional FlareSolverr
func (s *ExampleScraper) fetchPage(url string) (string, error) {
	// Try FlareSolverr if available and enabled
	if s.flaresolverr != nil {
		html, cookies, err := s.flaresolverr.ResolveURLCtx(context.Background(), url)
		if err == nil {
			// Apply cookies to the client for subsequent requests
			for _, c := range cookies {
				s.client.SetCookie(&c)
			}
			return html, nil
		}
		// Log warning and fall back to direct request
		// In production, use the actual logging package
		_ = err // Placeholder for logging
	}

	// Fallback to direct HTTP request
	resp, err := s.client.R().Get(url)
	if err != nil {
		return "", err
	}
	return string(resp.Body()), nil
}

// Example with session persistence for multi-page scraping
func (s *ExampleScraper) fetchMultiplePages(urls []string) (map[string]string, error) {
	results := make(map[string]string)

	if s.flaresolverr != nil {
		for _, url := range urls {
			html, cookies, err := s.flaresolverr.ResolveURLCtx(context.Background(), url)
			if err != nil {
				return nil, err
			}
			results[url] = html

			for _, c := range cookies {
				s.client.SetCookie(&c)
			}
		}
		return results, nil
	}

	// Fallback to direct requests
	return s.fetchMultiplePagesDirect(urls)
}

// fetchMultiplePagesDirect fetches multiple pages without FlareSolverr
func (s *ExampleScraper) fetchMultiplePagesDirect(urls []string) (map[string]string, error) {
	results := make(map[string]string)
	for _, url := range urls {
		resp, err := s.client.R().Get(url)
		if err != nil {
			return nil, err
		}
		results[url] = string(resp.Body())
	}
	return results, nil
}
