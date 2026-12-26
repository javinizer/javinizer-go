// Package xcity implements an image-only scraper that finds high-resolution package scans on xcity.jp.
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

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

const (
	scraperName       = "XCITY"
	searchGateText    = "JavaScript と Cookie を有効にしてください"
	defaultBaseURL    = "https://xcity.jp"
	defaultImageURL   = "https://fs.xcity.jp/imgsrc/"
	defaultPackageURL = "https://faws.xcity.jp/"

	minCoverWidth = 1000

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

type scraper struct {
	scraperutil.BaseScraper
	imageClient *resty.Client
	imageURL    string
	packageURL  string
}

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig, downloadProxy ...*models.ProxyConfig) *scraper {
	return &scraper{
		BaseScraper: scraperutil.NewHTMLBaseScraper("", defaultBaseURL, "ja,en-US;q=0.8,en;q=0.6", settings, globalProxy, globalFlareSolverr,
			// Search serves a gate page until its script has set this cookie.
			httpclient.WithCookies(map[string]string{"xcity_js": "1"})),
		imageClient: httpclient.NewImageClient(settings, globalProxy, downloadProxy...),
		imageURL:    defaultImageURL,
		packageURL:  defaultPackageURL,
	}
}

func (s *scraper) Name() string { return "xcity" }

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.Settings, "xcity.jp")
}

func (s *scraper) ImageOnly() bool { return true }

func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	detailURL, _, _, err := s.findDetail(ctx, id)
	return detailURL, err
}

func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.Enabled {
		return nil, fmt.Errorf("XCITY scraper is disabled")
	}
	detailURL, page, movieID, err := s.findDetail(ctx, id)
	if err != nil {
		return nil, err
	}

	result := &models.ScraperResult{Source: "xcity", SourceURL: detailURL, ID: movieID}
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

func (s *scraper) imageSource(kind, imagePath string) string {
	switch strings.ToLower(path.Ext(imagePath)) {
	case ".jpg", ".jpeg", ".png", ".webp":
		return s.imageURL + imagePath
	}
	return s.packageURL + kind + "/large/" + imagePath
}

func (s *scraper) dimensions(ctx context.Context, imageURL string) (width, height int, ok bool) {
	width, height, _, err := httpclient.ProbeImageSize(ctx, s.imageClient, imageURL)
	if err != nil {
		logging.Debugf("XCITY: cannot probe image %s: %v", imageURL, err)
		return 0, 0, false
	}
	return width, height, true
}

func (s *scraper) findDetail(ctx context.Context, id string) (detailURL, page, movieID string, err error) {
	label, number, ok := scraperutil.ParseLabelNumber(id)
	if !ok {
		return "", "", "", models.NewScraperNotFoundError(scraperName, fmt.Sprintf("unsupported movie ID %q for XCITY", id))
	}
	movieID = strings.ToUpper(label) + "-" + number

	searchURL := s.BaseURL + "/result_published/?genre=%2Fresult_published%2F&q=" + url.QueryEscape(label+number) + "&sg=main&num=30"
	results, err := s.get(ctx, searchURL, s.BaseURL+"/")
	if err != nil {
		return "", "", "", err
	}

	if strings.Contains(results, searchGateText) {
		return "", "", "", models.NewScraperChallengeError(scraperName, "XCITY rejected the search at its JavaScript and cookie check")
	}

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
		detailURL = s.BaseURL + link[1]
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

func sameProduct(hinban, label, number string) bool {
	m := idRegex.FindStringSubmatch(hinban)
	return m != nil && strings.EqualFold(m[1], label) &&
		strings.TrimLeft(m[2], "0") == strings.TrimLeft(number, "0")
}

func (s *scraper) get(ctx context.Context, pageURL, referer string) (string, error) {
	if err := s.RateLimiter.Wait(ctx); err != nil {
		return "", err
	}
	req := s.Client.R().SetContext(ctx)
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
