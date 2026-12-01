// Package xcity implements an image-only scraper that finds high-resolution
// package scans on xcity.jp. It returns a result only when the scans are large
// enough to improve on the usual sources, so callers can rank it first for
// cover_url and poster_url and fall through to the next source otherwise.
package xcity

import (
	"context"
	"fmt"
	"image"
	_ "image/jpeg" // register the JPEG decoder for image.DecodeConfig
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
)

const (
	scraperName     = "XCITY"
	defaultBaseURL  = "https://xcity.jp"
	defaultImageURL = "https://fs.xcity.jp/imgsrc/"

	// minCoverWidth is the smallest spread scan width accepted as a cover.
	// Legacy DMM covers are 800 px wide, so only real upgrades qualify.
	minCoverWidth = 1000

	// maxDimensionReadBytes bounds how much of an image is read to learn
	// its size; JPEG headers sit at the start of the file.
	maxDimensionReadBytes = 512 * 1024
)

var (
	idRegex     = regexp.MustCompile(`^([A-Za-z]+)-?(\d+)$`)
	detailRegex = regexp.MustCompile(`href="(/avod/detail/\?id=\d+)"`)
	hinbanRegex = regexp.MustCompile(`<span id="hinban">\s*([^<]*?)\s*</span>`)
	frontRegex  = regexp.MustCompile(`//faws\.xcity\.jp/package/[a-z]+/(image/[^"'\s]+)`)
	spreadRegex = regexp.MustCompile(`//faws\.xcity\.jp/package-b/[a-z]+/(image/[^"'\s]+)`)
)

// scraper implements the XCITY image scraper.
type scraper struct {
	client      *resty.Client
	enabled     bool
	baseURL     string
	imageURL    string
	rateLimiter *ratelimit.Limiter
	settings    models.ScraperSettings
}

// newScraper creates a new XCITY scraper.
func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig) *scraper {
	result := httpclient.InitScraperClient(settings, globalProxy, globalFlareSolverr,
		httpclient.WithScraperHeaders(httpclient.CombineHeaders(
			httpclient.StandardHTMLHeaders(),
			httpclient.UserAgentHeader(settings.UserAgent),
			map[string]string{"Accept-Language": "ja,en-US;q=0.8,en;q=0.6"},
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
func (s *scraper) Name() string { return "xcity" }

// IsEnabled returns whether the scraper is enabled.
func (s *scraper) IsEnabled() bool { return s.enabled }

// Config returns the scraper's configuration.
func (s *scraper) Config() *models.ScraperSettings {
	cloned := s.settings.Clone()
	return &cloned
}

// Close cleans up resources held by the scraper.
func (s *scraper) Close() error { return nil }

// ImageOnly marks this scraper as an artwork-only source (models.ImageOnlyScraper).
func (s *scraper) ImageOnly() bool { return true }

// ResolveDownloadProxyForHost declares XCITY-owned media hosts for downloader proxy routing.
func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "xcity.jp" || strings.HasSuffix(host, ".xcity.jp") {
		return s.settings.DownloadProxy, s.settings.Proxy, true
	}
	return nil, nil, false
}

// GetURL returns the detail page URL for an ID.
func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	detailURL, _, _, err := s.findDetail(ctx, id)
	return detailURL, err
}

// Search returns the high-resolution cover and poster for an ID.
func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	detailURL, page, movieID, err := s.findDetail(ctx, id)
	if err != nil {
		return nil, err
	}

	result := &models.ScraperResult{Source: "xcity", SourceURL: detailURL, ID: movieID}
	if m := spreadRegex.FindStringSubmatch(page); m != nil {
		if w, _, ok := s.dimensions(ctx, s.imageURL+m[1]); ok && w >= minCoverWidth {
			result.CoverURL = s.imageURL + m[1]
		}
	}
	if m := frontRegex.FindStringSubmatch(page); m != nil {
		if w, h, ok := s.dimensions(ctx, s.imageURL+m[1]); ok && w >= imageutil.MinPosterWidth && h >= imageutil.MinPosterHeight {
			result.PosterURL = s.imageURL + m[1]
		}
	}
	if result.PosterURL == "" && result.CoverURL != "" {
		result.PosterURL = result.CoverURL
		result.ShouldCropPoster = true
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if result.PosterURL == "" {
		return nil, models.NewScraperNotFoundError(scraperName, fmt.Sprintf("no high-resolution images for %s on XCITY", movieID))
	}
	return result, nil
}

// dimensions reports an image's size; ok is false when it cannot be read.
func (s *scraper) dimensions(ctx context.Context, imageURL string) (width, height int, ok bool) {
	if ctx.Err() != nil {
		return 0, 0, false
	}
	// Image probes are requests to XCITY too; honor the configured delay.
	if err := s.rateLimiter.Wait(ctx); err != nil {
		return 0, 0, false
	}
	// Bound to ctx so a cancelled scrape aborts a stalled CDN probe.
	resp, err := s.client.R().SetContext(ctx).SetDoNotParseResponse(true).Get(imageURL)
	if err != nil {
		logging.Debugf("XCITY: cannot fetch image %s: %v", imageURL, err)
		return 0, 0, false
	}
	defer func() { _ = httpclient.DrainAndClose(resp.RawBody()) }()
	if resp.StatusCode() != http.StatusOK {
		logging.Debugf("XCITY: image %s returned status %d", imageURL, resp.StatusCode())
		return 0, 0, false
	}
	cfg, _, err := image.DecodeConfig(io.LimitReader(resp.RawBody(), maxDimensionReadBytes))
	if err != nil {
		logging.Debugf("XCITY: cannot read image %s: %v", imageURL, err)
		return 0, 0, false
	}
	return cfg.Width, cfg.Height, true
}

// findDetail searches for id and returns the matching detail page URL, its
// HTML and the canonical movie ID (for example "STAR-835").
func (s *scraper) findDetail(ctx context.Context, id string) (detailURL, page, movieID string, err error) {
	m := idRegex.FindStringSubmatch(strings.TrimSpace(id))
	if m == nil {
		return "", "", "", models.NewScraperNotFoundError(scraperName, fmt.Sprintf("unsupported movie ID %q for XCITY", id))
	}
	label, number := strings.ToLower(m[1]), m[2]
	movieID = strings.ToUpper(label) + "-" + number

	searchURL := s.baseURL + "/result_published/?genre=%2Fresult_published%2F&q=" + url.QueryEscape(label+number) + "&sg=main&num=30"
	results, err := s.get(ctx, searchURL, s.baseURL+"/")
	if err != nil {
		return "", "", "", err
	}

	seen := map[string]bool{}
	for _, link := range detailRegex.FindAllStringSubmatch(results, -1) {
		if seen[link[1]] {
			continue
		}
		seen[link[1]] = true
		detailURL = s.baseURL + link[1]
		page, err = s.get(ctx, detailURL, "")
		if err != nil {
			return "", "", "", err
		}
		if h := hinbanRegex.FindStringSubmatch(page); h != nil && sameProduct(h[1], label, number) {
			return detailURL, page, movieID, nil
		}
	}
	return "", "", "", models.NewScraperNotFoundError(scraperName, fmt.Sprintf("movie %s not found on XCITY", movieID))
}

// sameProduct reports whether an XCITY product code names label+number,
// ignoring case, a hyphen and zero padding.
func sameProduct(hinban, label, number string) bool {
	m := idRegex.FindStringSubmatch(hinban)
	return m != nil && strings.EqualFold(m[1], label) &&
		strings.TrimLeft(m[2], "0") == strings.TrimLeft(number, "0")
}

// get fetches a page after waiting for the rate limiter.
func (s *scraper) get(ctx context.Context, pageURL, referer string) (string, error) {
	if err := s.rateLimiter.Wait(ctx); err != nil {
		return "", err
	}
	req := s.client.R().SetContext(ctx)
	if referer != "" {
		req.SetHeader("Referer", referer)
	}
	resp, err := req.Get(pageURL)
	if err != nil {
		return "", fmt.Errorf("failed to fetch %s: %w", pageURL, err)
	}
	if resp.StatusCode() < 200 || resp.StatusCode() >= 300 {
		return "", models.NewScraperStatusError(scraperName, resp.StatusCode(),
			fmt.Sprintf("XCITY returned status code %d for %s", resp.StatusCode(), pageURL))
	}
	return resp.String(), nil
}
