// Package xcity implements an image-only scraper that finds high-resolution
// package scans on xcity.jp. It returns a result only when the scans are large
// enough to improve on the usual sources, so callers can rank it first for
// cover_url and poster_url and fall through to the next source otherwise.
package xcity

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

const (
	scraperName     = "XCITY"
	defaultBaseURL  = "https://xcity.jp"
	defaultImageURL = "https://fs.xcity.jp/imgsrc/"
	// defaultPackageURL hosts the page's own renditions of package scans.
	defaultPackageURL = "https://faws.xcity.jp/"

	// minCoverWidth is the smallest spread scan width accepted as a cover.
	// Legacy DMM covers are 800 px wide, so only real upgrades qualify.
	minCoverWidth = 1000

	// maxDetailPages bounds the detail pages fetched per search; an exact
	// product-code query lists the title within the first few results.
	maxDetailPages = 3
)

var (
	idRegex           = regexp.MustCompile(`^([A-Za-z]+)-?(\d+)$`)
	searchResultRegex = regexp.MustCompile(`(?s)<div id="searchResult">(.*?)</div>`)
	detailRegex       = regexp.MustCompile(`href="(/avod/detail/\?id=\d+)"`)
	hinbanRegex       = regexp.MustCompile(`<span id="hinban">\s*([^<]*?)\s*</span>`)
	frontRegex        = regexp.MustCompile(`//faws\.xcity\.jp/package/[a-z]+/(image/[^"'\s]+)`)
	spreadRegex       = regexp.MustCompile(`//faws\.xcity\.jp/package-b/[a-z]+/(image/[^"'\s]+)`)
)

// scraper implements the XCITY image scraper.
type scraper struct {
	client      *resty.Client
	imageClient *resty.Client // image probes, routed like downloads
	enabled     bool
	baseURL     string
	imageURL    string
	packageURL  string
	rateLimiter *ratelimit.Limiter
	settings    models.ScraperSettings
}

// newScraper creates a new XCITY scraper.
func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig, downloadProxy ...*models.ProxyConfig) *scraper {
	result := httpclient.InitScraperClient(settings, globalProxy, globalFlareSolverr,
		httpclient.WithScraperHeaders(httpclient.CombineHeaders(
			httpclient.StandardHTMLHeaders(),
			httpclient.UserAgentHeader(settings.UserAgent),
			map[string]string{"Accept-Language": "ja,en-US;q=0.8,en;q=0.6"},
		)),
	)

	return &scraper{
		client:      result.Client,
		imageClient: httpclient.NewImageClient(settings, globalProxy, downloadProxy...),
		enabled:     settings.Enabled,
		baseURL:     scraperutil.ResolveBaseURL(settings.BaseURL, defaultBaseURL),
		imageURL:    defaultImageURL,
		packageURL:  defaultPackageURL,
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
	return scraperutil.ResolveDownloadProxyForHost(host, &s.settings, "xcity.jp")
}

// GetURL returns the detail page URL for an ID.
func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	detailURL, _, _, err := s.findDetail(ctx, id)
	return detailURL, err
}

// Search returns the high-resolution cover and poster for an ID.
func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.enabled {
		return nil, fmt.Errorf("XCITY scraper is disabled")
	}
	detailURL, page, movieID, err := s.findDetail(ctx, id)
	if err != nil {
		return nil, err
	}

	result := &models.ScraperResult{Source: "xcity", SourceURL: detailURL, ID: movieID}
	// Probe both scans concurrently; they live on the image host, not the
	// page host the rate limiter protects.
	var wg sync.WaitGroup
	if m := spreadRegex.FindStringSubmatch(page); m != nil {
		wg.Go(func() {
			src := s.imageSource("package-b", m[1])
			if w, _, ok := s.dimensions(ctx, src); ok && w >= minCoverWidth {
				result.CoverURL = src
			}
		})
	}
	if m := frontRegex.FindStringSubmatch(page); m != nil {
		wg.Go(func() {
			src := s.imageSource("package", m[1])
			if w, h, ok := s.dimensions(ctx, src); ok && w >= imageutil.MinPosterWidth && h >= imageutil.MinPosterHeight {
				result.PosterURL = src
			}
		})
	}
	wg.Wait()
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

// imageSource returns the URL to fetch for a package scan path. Full-size
// originals come from imgsrc, but older titles name their files without an
// image extension (b_1424419721_1.100), which imgsrc serves as text/plain and
// the downloader rightly refuses; for those, use the large rendition on the
// package host (kind "package" or "package-b"), served as image/jpeg.
func (s *scraper) imageSource(kind, imagePath string) string {
	switch strings.ToLower(path.Ext(imagePath)) {
	case ".jpg", ".jpeg", ".png", ".webp":
		return s.imageURL + imagePath
	}
	return s.packageURL + kind + "/large/" + imagePath
}

// dimensions reports an image's size; ok is false when it cannot be read.
func (s *scraper) dimensions(ctx context.Context, imageURL string) (width, height int, ok bool) {
	width, height, _, err := httpclient.ProbeImageSize(ctx, s.imageClient, imageURL)
	if err != nil {
		logging.Debugf("XCITY: cannot probe image %s: %v", imageURL, err)
		return 0, 0, false
	}
	return width, height, true
}

// findDetail searches for id and returns the matching detail page URL, its
// HTML and the canonical movie ID (for example "STAR-835"). id may also be a
// DMM content ID such as "1star00835".
func (s *scraper) findDetail(ctx context.Context, id string) (detailURL, page, movieID string, err error) {
	label, number, ok := scraperutil.ParseLabelNumber(id)
	if !ok {
		return "", "", "", models.NewScraperNotFoundError(scraperName, fmt.Sprintf("unsupported movie ID %q for XCITY", id))
	}
	movieID = strings.ToUpper(label) + "-" + number

	searchURL := s.baseURL + "/result_published/?genre=%2Fresult_published%2F&q=" + url.QueryEscape(label+number) + "&sg=main&num=30"
	results, err := s.get(ctx, searchURL, s.baseURL+"/")
	if err != nil {
		return "", "", "", err
	}

	// Only the result list: other page areas may link unrelated titles.
	var listing string
	if m := searchResultRegex.FindStringSubmatch(results); m != nil {
		listing = m[1]
	}
	seen := map[string]bool{}
	failed := 0
	var lastErr error
	for _, link := range detailRegex.FindAllStringSubmatch(listing, -1) {
		if seen[link[1]] {
			continue
		}
		if len(seen) == maxDetailPages {
			break
		}
		seen[link[1]] = true
		detailURL = s.baseURL + link[1]
		page, err = s.get(ctx, detailURL, "")
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return "", "", "", err
			}
			failed++
			lastErr = err
			continue
		}
		if h := hinbanRegex.FindStringSubmatch(page); h != nil && sameProduct(h[1], label, number) {
			return detailURL, page, movieID, nil
		}
	}
	if failed > 0 && failed == len(seen) {
		return "", "", "", lastErr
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
