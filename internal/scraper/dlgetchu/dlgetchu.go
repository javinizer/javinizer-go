package dlgetchu

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

const defaultBaseURL = "http://dl.getchu.com"

var (
	itemIDRegex      = regexp.MustCompile(`(?i)(?:作品ID[:：]\s*|id=|/item)(\d{4,})|^(\d{4,})$`)
	descriptionRegex = regexp.MustCompile(`(?is)作品内容</td>(.*?)</td>`)
	releaseDateRegex = regexp.MustCompile(`(\d{4}/\d{2}/\d{2})`)
	runtimeRegex     = regexp.MustCompile(`([０-９\s]{1,3})分`)
	makerRegex       = regexp.MustCompile(`(?is)dojin_circle_detail\.php\?id=\d+[^>]*>([^<]+)</a>`)
	genreRegex       = regexp.MustCompile(`(?is)genre_id=\d+[^>]*>([^<]+)</a>`)
	coverRegex       = regexp.MustCompile(`(?i)(/data/item_img/[^\"']+/\d+top\.jpg)`)
	screenshotRegex  = regexp.MustCompile(`(?i)"(/data/item_img/[^\"']+\.(?:jpg|jpeg|webp))"\s+class="highslide"`)
	titleTokenRegex  = regexp.MustCompile(`[A-Za-z0-9]+(?:[-_][A-Za-z0-9]+)*`)
	stripTagsRegex   = regexp.MustCompile(`(?s)<[^>]*>`)
)

// scraper implements the DLgetchu scraper.
type scraper struct {
	client      *resty.Client
	enabled     bool
	baseURL     string
	rateLimiter *ratelimit.Limiter
	settings    models.ScraperSettings
}

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig) *scraper {
	result := httpclient.InitScraperClient(settings, globalProxy, globalFlareSolverr,
		httpclient.WithHeaders(httpclient.CombineHeaders(
			httpclient.StandardHTMLHeaders(),
			httpclient.UserAgentHeader(settings.UserAgent),
			map[string]string{"Accept-Language": "ja,en-US;q=0.8,en;q=0.6"},
		)),
	)

	s := &scraper{
		client:      result.Client,
		enabled:     settings.Enabled,
		baseURL:     scraperutil.ResolveBaseURL(settings.BaseURL, defaultBaseURL),
		rateLimiter: ratelimit.NewLimiter(time.Duration(settings.RateLimit) * time.Millisecond),
		settings:    *settings,
	}

	if result.ProxyEnabled && strings.TrimSpace(result.ProxyProfile.URL) != "" {
		logging.Infof("DLgetchu: Using proxy %s", httpclient.SanitizeProxyURL(result.ProxyProfile.URL))
	}

	return s
}

func (s *scraper) Name() string { return "dlgetchu" }

func (s *scraper) IsEnabled() bool { return s.enabled }

func (s *scraper) Config() *models.ScraperSettings {
	cloned := s.settings.Clone()
	return &cloned
}

func (s *scraper) Close() error {
	return nil
}

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.settings, "dl.getchu.com", "getchu.com")
}

func (s *scraper) CanHandleURL(rawURL string) bool {
	return scraperutil.URLMatchesHost(rawURL, "dl.getchu.com", "getchu.com")
}

func (s *scraper) ExtractIDFromURL(urlStr string) (string, error) {
	if m := itemIDRegex.FindStringSubmatch(urlStr); len(m) > 1 {
		if m[1] == "" {
			m[1] = m[2]
		}
		return strings.TrimSpace(m[1]), nil
	}
	u, err := url.Parse(urlStr)
	if err != nil {
		return "", fmt.Errorf("failed to parse URL: %w", err)
	}
	if strings.Contains(u.Path, "/i/item") {
		path := strings.TrimPrefix(u.Path, "/i/item")
		path = strings.TrimSuffix(path, "/")
		if path != "" {
			return path, nil
		}
	}
	return "", fmt.Errorf("failed to extract ID from DLgetchu URL")
}

func (s *scraper) ScrapeURL(ctx context.Context, rawURL string) (*models.ScraperResult, error) {
	if !s.CanHandleURL(rawURL) {
		return nil, models.NewScraperNotFoundError("DLgetchu", "URL not handled by DLgetchu scraper")
	}

	id, err := s.ExtractIDFromURL(rawURL)
	if err != nil {
		id = ""
	}

	html, status, err := s.fetchPageCtx(ctx, rawURL)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch DLgetchu detail page: %w", err)
	}
	if err := scraperutil.CheckHTTPStatus("DLgetchu", status); err != nil {
		return nil, err
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return nil, fmt.Errorf("failed to parse DLgetchu detail page: %w", err)
	}

	return parseDetailPage(doc, html, rawURL, id), nil
}

func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	return s.getURLCtx(ctx, id)
}

func classifyDLGetchuProbeError(ctx context.Context, status int, err error) (abort bool, probeErr error) {
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return true, err
		}
		if se, ok := models.AsScraperError(err); ok && (se.Kind == models.ScraperErrorKindBlocked || se.Kind == models.ScraperErrorKindRateLimited) {
			return true, err
		}
		return false, err
	}
	if status == http.StatusForbidden || status == http.StatusUnavailableForLegalReasons || status == http.StatusTooManyRequests {
		return true, scraperutil.CheckHTTPStatus("DLgetchu", status)
	}
	if status != http.StatusOK && status != http.StatusNotFound {
		return false, scraperutil.CheckHTTPStatus("DLgetchu", status)
	}
	return false, nil
}

func (s *scraper) getURLCtx(ctx context.Context, id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("movie ID cannot be empty")
	}
	if scraperutil.IsHTTPURL(id) {
		return id, nil
	}

	var lastErr error

	if numericID := extractNumericID(id); numericID != "" {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		candidate := fmt.Sprintf("%s/i/item%s", s.baseURL, numericID)
		_, status, err := s.fetchPageCtx(ctx, candidate)
		if err == nil && status == http.StatusOK {
			return candidate, nil
		}
		abort, probeErr := classifyDLGetchuProbeError(ctx, status, err)
		if abort {
			return "", probeErr
		}
		if probeErr != nil {
			lastErr = probeErr
		}
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	// The section pages (/, /gcosin/, /gcosl/) ignore search_keyword and
	// list new arrivals, so only search_list.php searches.
	searchURL := fmt.Sprintf("%s/search/search_list.php?search_keyword=%s&action=search", s.baseURL, url.QueryEscape(id))
	html, status, err := s.fetchPageCtx(ctx, searchURL)
	if err != nil || status != http.StatusOK {
		if _, probeErr := classifyDLGetchuProbeError(ctx, status, err); probeErr != nil {
			return "", probeErr
		}
		if lastErr != nil {
			return "", lastErr
		}
	} else {
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
		if err != nil {
			return "", fmt.Errorf("failed to parse DLgetchu search page: %w", err)
		}
		if itemID, ok := pickSearchResult(doc, id); ok {
			return fmt.Sprintf("%s/i/item%s", s.baseURL, itemID), nil
		}
	}

	return "", models.NewScraperNotFoundError(
		"DLgetchu",
		fmt.Sprintf("movie %s not found on DLgetchu (this scraper may require a direct DLgetchu URL)", id),
	)
}

// Search scrapes metadata from DLgetchu.
func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.enabled {
		return nil, fmt.Errorf("DLgetchu scraper is disabled")
	}

	detailURL, err := s.getURLCtx(ctx, id)
	if err != nil {
		return nil, err
	}

	html, status, err := s.fetchPageCtx(ctx, detailURL)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch DLgetchu detail page: %w", err)
	}
	if status != 200 {
		return nil, models.NewScraperStatusError("DLgetchu", status, fmt.Sprintf("DLgetchu returned status code %d", status))
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return nil, fmt.Errorf("failed to parse DLgetchu detail page: %w", err)
	}

	return parseDetailPage(doc, html, detailURL, id), nil
}

// ParseHTML parses a DL.Getchu detail page from a goquery.Document and the
// original raw HTML string. The raw HTML is needed because some extraction
// functions use regex on the source string rather than DOM queries.
// This is the documented parsing seam for testing.
func ParseHTML(doc *goquery.Document, html, sourceURL string) *models.ScraperResult {
	return parseDetailPage(doc, html, sourceURL, "")
}

func parseDetailPage(doc *goquery.Document, html, sourceURL, fallbackID string) *models.ScraperResult {
	result := &models.ScraperResult{
		Source:    "dlgetchu",
		SourceURL: sourceURL,
		Language:  "ja",
	}

	result.ID = extractNumericID(html)
	if result.ID == "" {
		result.ID = extractNumericID(sourceURL)
	}
	if result.ID == "" {
		result.ID = extractNumericID(fallbackID)
	}
	if result.ID == "" {
		result.ID = strings.TrimSpace(fallbackID)
	}
	result.ContentID = result.ID

	title := scraperutil.CleanString(doc.Find("meta[property='og:title']").AttrOr("content", ""))
	if title == "" {
		title = scraperutil.CleanString(doc.Find("title").First().Text())
	}
	result.Title = title
	result.OriginalTitle = title

	if m := releaseDateRegex.FindStringSubmatch(html); len(m) > 1 {
		raw := strings.ReplaceAll(m[1], "/", "-")
		if t, err := time.Parse("2006-01-02", raw); err == nil {
			result.ReleaseDate = &t
		}
	}

	if m := runtimeRegex.FindStringSubmatch(html); len(m) > 1 {
		raw := normalizeFullWidthDigits(m[1])
		if v, err := strconv.Atoi(strings.TrimSpace(strings.ReplaceAll(raw, " ", ""))); err == nil {
			result.Runtime = v
		}
	}

	if m := descriptionRegex.FindStringSubmatch(html); len(m) > 1 {
		result.Description = scraperutil.CleanString(stripTags(m[1]))
	}
	if result.Description == "" {
		result.Description = scraperutil.CleanString(doc.Find("meta[name='description']").AttrOr("content", ""))
	}

	if m := makerRegex.FindStringSubmatch(html); len(m) > 1 {
		result.Maker = scraperutil.CleanString(stripTags(m[1]))
	}

	result.Genres = extractGenres(html)

	if m := coverRegex.FindStringSubmatch(html); len(m) > 1 {
		result.CoverURL = scraperutil.ResolveURL(sourceURL, m[1])
	}
	result.PosterURL = result.CoverURL
	result.ScreenshotURL = extractScreenshots(html, sourceURL)
	result.ShouldCropPoster = true

	if result.Title == "" {
		result.Title = result.ID
		result.OriginalTitle = result.ID
	}

	return result
}

func extractGenres(html string) []string {
	seen := map[string]bool{}
	out := make([]string, 0)
	for _, m := range genreRegex.FindAllStringSubmatch(html, -1) {
		g := scraperutil.CleanString(stripTags(m[1]))
		if g == "" || seen[g] {
			continue
		}
		seen[g] = true
		out = append(out, g)
	}
	return out
}

func extractScreenshots(html, base string) []string {
	seen := map[string]bool{}
	out := make([]string, 0)
	for _, m := range screenshotRegex.FindAllStringSubmatch(html, -1) {
		u := scraperutil.ResolveURL(base, m[1])
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		out = append(out, u)
	}
	return out
}

// pickSearchResult returns the item ID of the search result that names id,
// by its item ID or by an ID in its title. Only the 検索結果 box is read: the
// page also links rankings and pickups for other titles.
func pickSearchResult(doc *goquery.Document, id string) (string, bool) {
	picker := scraperutil.NewMovieIDPicker(id)
	doc.Find("td.waku_title_pro").FilterFunction(func(_ int, title *goquery.Selection) bool {
		return strings.Contains(title.Text(), "検索結果")
	}).Closest("table").Find("td.waku_main a[href*='/i/item']").Each(func(_ int, a *goquery.Selection) {
		itemID := extractNumericID(a.AttrOr("href", ""))
		if itemID == "" {
			return
		}
		picker.Offer(itemID, append(titleTokenRegex.FindAllString(a.Text(), -1), itemID)...)
	})
	return picker.Pick()
}

func extractNumericID(v string) string {
	if m := itemIDRegex.FindStringSubmatch(v); len(m) > 1 {
		if m[1] == "" {
			m[1] = m[2]
		}
		return strings.TrimSpace(m[1])
	}
	return ""
}

func normalizeFullWidthDigits(v string) string {
	replacer := strings.NewReplacer(
		"０", "0",
		"１", "1",
		"２", "2",
		"３", "3",
		"４", "4",
		"５", "5",
		"６", "6",
		"７", "7",
		"８", "8",
		"９", "9",
	)
	return replacer.Replace(v)
}

func (s *scraper) fetchPageCtx(ctx context.Context, targetURL string) (string, int, error) {
	return scraperutil.FetchHTML(ctx, s.rateLimiter, s.client, targetURL, "DLgetchu", true)
}

func stripTags(v string) string {
	return stripTagsRegex.ReplaceAllString(v, "")
}
