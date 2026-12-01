// Package avchannel looks up high-resolution landscape covers on av-channel.com.
// It is an image-only source: results carry only cover/poster URLs.
package avchannel

import (
	"context"
	"fmt"
	"image"
	_ "image/jpeg" // register JPEG decoder for image.DecodeConfig
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
)

const (
	defaultBaseURL  = "https://www.av-channel.com"
	defaultImageURL = "https://img2.av-channel.com"
	sourceName      = "AVChannel"

	// minCoverWidth is the smallest pac_a width worth returning; legacy DMM covers are 800px wide.
	minCoverWidth = 1000
	// maxDimensionReadBytes bounds how much of an image is read to decode its header.
	maxDimensionReadBytes = 512 * 1024
)

var (
	idRegex   = regexp.MustCompile(`^([a-z]+)-?(\d+)$`)
	linkRegex = regexp.MustCompile(`href="/c/([A-Za-z0-9-]+)/"`)
)

type scraper struct {
	client      *resty.Client
	enabled     bool
	baseURL     string
	imageURL    string
	rateLimiter *ratelimit.Limiter
	settings    models.ScraperSettings
}

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig) *scraper {
	result := httpclient.InitScraperClient(settings, globalProxy, globalFlareSolverr,
		httpclient.WithScraperHeaders(httpclient.CombineHeaders(
			httpclient.StandardHTMLHeaders(),
			httpclient.UserAgentHeader(settings.UserAgent),
		)),
	)
	base := strings.TrimRight(strings.TrimSpace(settings.BaseURL), "/")
	if base == "" {
		base = defaultBaseURL
	}
	return &scraper{
		client:      result.Client,
		enabled:     settings.Enabled,
		baseURL:     base,
		imageURL:    defaultImageURL,
		rateLimiter: ratelimit.NewLimiter(time.Duration(settings.RateLimit) * time.Millisecond),
		settings:    *settings,
	}
}

// Name returns the scraper identifier.
func (s *scraper) Name() string { return "avchannel" }

// IsEnabled returns whether the scraper is enabled.
func (s *scraper) IsEnabled() bool { return s.enabled }

// Config returns a copy of the scraper's configuration.
func (s *scraper) Config() *models.ScraperSettings {
	cloned := s.settings.Clone()
	return &cloned
}

// Close releases resources held by the scraper.
func (s *scraper) Close() error { return nil }

// ResolveDownloadProxyForHost routes downloads from AV Channel hosts (including
// the img2.av-channel.com media host) through this scraper's proxy settings.
func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "av-channel.com" || strings.HasSuffix(host, ".av-channel.com") {
		return s.settings.DownloadProxy, s.settings.Proxy, true
	}
	return nil, nil, false
}

// ImageOnly marks this scraper as an artwork-only source (models.ImageOnlyScraper).
func (s *scraper) ImageOnly() bool { return true }

// GetURL returns the AV Channel detail page URL for an ID.
func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	_, siteID, err := s.findSiteID(ctx, id)
	if err != nil {
		return "", err
	}
	return s.detailURL(siteID), nil
}

// Search returns the pac_a landscape cover when it is larger than legacy DMM covers.
func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.enabled {
		return nil, fmt.Errorf("AVChannel scraper is disabled")
	}
	displayID, siteID, err := s.findSiteID(ctx, id)
	if err != nil {
		return nil, err
	}

	coverURL := fmt.Sprintf("%s/pict/%s/%s/P/pac_a.jpg", s.imageURL, siteID[:1], siteID)
	width, err := s.imageWidth(ctx, coverURL)
	if err != nil {
		return nil, err
	}
	if width < minCoverWidth {
		return nil, models.NewScraperNotFoundError(sourceName, fmt.Sprintf("AVChannel cover for %s is only %dpx wide", displayID, width))
	}

	return &models.ScraperResult{
		Source:           "avchannel",
		SourceURL:        s.detailURL(siteID),
		ID:               displayID,
		CoverURL:         coverURL,
		PosterURL:        coverURL,
		ShouldCropPoster: true,
	}, nil
}

func (s *scraper) detailURL(siteID string) string {
	return s.baseURL + "/c/" + siteID + "/"
}

// findSiteID searches AV Channel and returns the normalized requested ID and the site's spelling of it.
func (s *scraper) findSiteID(ctx context.Context, id string) (displayID, siteID string, err error) {
	letters, number, ok := parseID(id)
	if !ok {
		return "", "", models.NewScraperNotFoundError(sourceName, fmt.Sprintf("unsupported movie ID %q", id))
	}
	displayID = strings.ToUpper(letters) + "-" + number
	want := idKey(letters, number)

	searchURL := s.baseURL + "/keyword/?searchKeyword=" + url.QueryEscape(displayID)
	body, err := s.get(ctx, searchURL)
	if err != nil {
		return "", "", err
	}
	for _, m := range linkRegex.FindAllStringSubmatch(body, -1) {
		if l, n, ok := parseID(m[1]); ok && idKey(l, n) == want {
			return displayID, strings.ToUpper(m[1]), nil
		}
	}
	return "", "", models.NewScraperNotFoundError(sourceName, fmt.Sprintf("movie %s not found on AVChannel", displayID))
}

func (s *scraper) get(ctx context.Context, rawURL string) (string, error) {
	if err := s.rateLimiter.Wait(ctx); err != nil {
		return "", err
	}
	resp, err := s.client.R().SetContext(ctx).Get(rawURL)
	if err != nil {
		return "", fmt.Errorf("failed to fetch AVChannel search page: %w", err)
	}
	if resp.StatusCode() != http.StatusOK {
		return "", models.NewScraperStatusError(sourceName, resp.StatusCode(), fmt.Sprintf("AVChannel search returned status code %d", resp.StatusCode()))
	}
	return resp.String(), nil
}

// imageWidth fetches an image and decodes its width. A 404 (served with a
// placeholder body) is reported as not found, so status is checked first.
func (s *scraper) imageWidth(ctx context.Context, rawURL string) (int, error) {
	if err := s.rateLimiter.Wait(ctx); err != nil {
		return 0, err
	}
	resp, err := s.client.R().SetContext(ctx).SetDoNotParseResponse(true).Get(rawURL)
	if err != nil {
		return 0, fmt.Errorf("failed to fetch AVChannel cover: %w", err)
	}
	defer func() { _ = httpclient.DrainAndClose(resp.RawBody()) }()

	switch resp.StatusCode() {
	case http.StatusOK:
	case http.StatusNotFound:
		return 0, models.NewScraperNotFoundError(sourceName, "AVChannel cover not found")
	default:
		return 0, models.NewScraperStatusError(sourceName, resp.StatusCode(), fmt.Sprintf("AVChannel cover returned status code %d", resp.StatusCode()))
	}

	cfg, _, err := image.DecodeConfig(io.LimitReader(resp.RawBody(), maxDimensionReadBytes))
	if err != nil {
		return 0, fmt.Errorf("failed to decode AVChannel cover: %w", err)
	}
	return cfg.Width, nil
}

// parseID splits an ID such as "STAR-835" or "kmds00078" into letters and digits.
func parseID(id string) (letters, number string, ok bool) {
	m := idRegex.FindStringSubmatch(strings.ToLower(strings.TrimSpace(id)))
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// idKey ignores case and zero padding so "KMDS-00078" matches "KMDS-078".
func idKey(letters, number string) string {
	return letters + "-" + strings.TrimLeft(number, "0")
}
