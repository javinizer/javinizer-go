package aventertainment

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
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

const defaultBaseURL = "https://www.aventertainments.com"

var (
	tokenSplitRegex  = regexp.MustCompile(`[^\w-]+`)
	standardIDRegex  = regexp.MustCompile(`(?i)^([a-z0-9]*[a-z][a-z0-9]*[-_]\d{2,8}(?:[-_]?[a-z]{1,3})?)$`)
	multiPartIDRegex = regexp.MustCompile(`(?i)^([a-z0-9]*[a-z][a-z0-9]*[-_][a-z0-9]{1,8}[-_]\d{2,8}(?:[-_]?[a-z]{1,3})?)$`)
	compactIDRegex   = regexp.MustCompile(`(?i)^(\d{0,4}[a-z]{2,12}\d{2,8}[a-z]{0,3}|[a-z]\d{3,8})$`)
	onePondoRegex    = regexp.MustCompile(`(?i)^1pon[_-](\d{6})[_-](\d{3})$`)
	onePondoDateIDRe = regexp.MustCompile(`(?i)(?:^|[^0-9])(\d{6})[_-](\d{3})(?:[^0-9]|$)`)
	caribRegex       = regexp.MustCompile(`(?i)^carib(?:bean)?[_-](\d{6})[_-](\d{3})$`)
	runtimeClockRe   = regexp.MustCompile(`(\d{1,2}):(\d{2})(?::\d{2})?`)
	runtimeMinuteRe  = regexp.MustCompile(`(?i)(\d{1,3})\s*(?:min|minutes|分)`)
	runtimeLabelRe   = regexp.MustCompile(`(?is)(?:収録時間|再生時間|runtime|running\s*time)\s*</span>\s*<span class="value">\s*([^<]+)`)
	runtimeApxRe     = regexp.MustCompile(`(?is)Apx\.?\s*(\d{1,3})\s*Min`)
	runtimeDigitsRe  = regexp.MustCompile(`(\d{1,3})`)
	dateRegex        = regexp.MustCompile(`(\d{1,2}/\d{1,2}/\d{4}|\d{4}-\d{2}-\d{2}|\d{4}/\d{2}/\d{2})`)
)

// scraper implements the Aventertainment scraper.
type scraper struct {
	client      *resty.Client
	enabled     bool
	baseURL     string
	language    string
	scrapeBonus bool
	rateLimiter *ratelimit.Limiter
	settings    models.ScraperSettings
}

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig) *scraper {
	result := httpclient.InitScraperClient(settings, globalProxy, globalFlareSolverr,
		httpclient.WithHeaders(httpclient.CombineHeaders(
			httpclient.StandardHTMLHeaders(),
			httpclient.UserAgentHeader(settings.UserAgent),
			map[string]string{"Accept-Language": "en-US,en;q=0.9,ja;q=0.8"},
		)),
	)

	s := &scraper{
		client:      result.Client,
		enabled:     settings.Enabled,
		baseURL:     scraperutil.ResolveBaseURL(settings.BaseURL, defaultBaseURL),
		language:    scraperutil.NormalizeLanguage(settings.Language),
		scrapeBonus: settings.ScrapeBonusScreens,
		rateLimiter: ratelimit.NewLimiter(time.Duration(settings.RateLimit) * time.Millisecond),
		settings:    *settings,
	}

	if result.ProxyEnabled && strings.TrimSpace(result.ProxyProfile.URL) != "" {
		logging.Infof("AVEntertainment: Using proxy %s", httpclient.SanitizeProxyURL(result.ProxyProfile.URL))
	}

	return s
}

func (s *scraper) Name() string { return "aventertainment" }

func (s *scraper) IsEnabled() bool { return s.enabled }

func (s *scraper) Config() *models.ScraperSettings {
	cloned := s.settings.Clone()
	return &cloned
}

func (s *scraper) Close() error {
	return nil
}

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.settings, "aventertainments.com")
}

func (s *scraper) CanHandleURL(rawURL string) bool {
	return scraperutil.URLMatchesHost(rawURL, "aventertainments.com")
}

func (s *scraper) ExtractIDFromURL(urlStr string) (string, error) {
	u, err := url.Parse(urlStr)
	if err != nil {
		return "", fmt.Errorf("failed to parse URL: %w", err)
	}
	if itemNo := u.Query().Get("item_no"); itemNo != "" {
		return extractID(itemNo), nil
	}
	path := strings.Trim(u.Path, "/")
	parts := strings.Split(path, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] != "" && len(parts[i]) > 3 {
			if extracted := extractID(parts[i]); extracted != "" {
				return extracted, nil
			}
			if _, err := strconv.Atoi(parts[i]); err == nil {
				return parts[i], nil
			}
		}
	}
	return "", fmt.Errorf("failed to extract ID from AVEntertainment URL")
}

func (s *scraper) ScrapeURL(ctx context.Context, rawURL string) (*models.ScraperResult, error) {
	if !s.CanHandleURL(rawURL) {
		return nil, models.NewScraperNotFoundError("AVEntertainment", "URL not handled by AVEntertainment scraper")
	}

	id, err := s.ExtractIDFromURL(rawURL)
	if err != nil {
		logging.Debugf("AVEntertainment: URL ID extraction failed, falling back to HTML parsing: %v", err)
		id = ""
	}

	detailURL := s.applyLanguage(rawURL)
	html, status, err := scraperutil.FetchHTML(ctx, s.rateLimiter, s.client, detailURL, "AVEntertainment", true)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch AVEntertainment detail page: %w", err)
	}
	if err := scraperutil.CheckHTTPStatus("AVEntertainment", status); err != nil {
		return nil, err
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return nil, fmt.Errorf("failed to parse AVEntertainment detail page: %w", err)
	}

	return parseDetailPage(doc, html, detailURL, id, s.language, s.scrapeBonus), nil
}

func (s *scraper) ResolveSearchQuery(input string) (string, bool) {
	norm := normalizeResolverInput(input)
	if norm == "" {
		return "", false
	}

	// OnePondo style IDs (example: 1pon_020326_001)
	if m := onePondoRegex.FindStringSubmatch(norm); len(m) == 3 {
		return "1pon_" + m[1] + "_" + m[2], true
	}

	// Caribbeancom style IDs (example: carib_020326_001)
	if m := caribRegex.FindStringSubmatch(norm); len(m) == 3 {
		return "carib_" + m[1] + "_" + m[2], true
	}

	// Flexible 1Pondo/Caribbean style date IDs embedded in filenames
	// (examples: 050419_844-1pon-1080p, 021226_001-carib-720p).
	if idx := onePondoDateIDRe.FindStringSubmatchIndex(norm); len(idx) == 6 {
		datePart := norm[idx[2]:idx[3]]
		seqPart := norm[idx[4]:idx[5]]
		if strings.Contains(norm, "carib") {
			return "carib_" + datePart + "_" + seqPart, true
		}
		if strings.Contains(norm, "1pon") || strings.Contains(norm, "1pondo") {
			return "1pon_" + datePart + "_" + seqPart, true
		}
		if idx[2] == 0 {
			return "1pon_" + datePart + "_" + seqPart, true
		}
	}

	return "", false
}

func classifyAVEProbeError(ctx context.Context, status int, err error) (abort bool, probeErr error) {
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
		return true, scraperutil.CheckHTTPStatus("AVEntertainment", status)
	}
	if status != http.StatusOK && status != http.StatusNotFound {
		return false, scraperutil.CheckHTTPStatus("AVEntertainment", status)
	}
	return false, nil
}

// GetURL resolves a detail page URL from movie ID.
func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("movie ID cannot be empty")
	}
	if scraperutil.IsHTTPURL(id) {
		return s.applyLanguage(id), nil
	}

	searchEndpoints := []string{
		fmt.Sprintf("/ppv/search?keyword=%s&searchby=keyword", url.QueryEscape(id)),
		fmt.Sprintf("/ppv/search?keyword=%s", url.QueryEscape(id)),
	}

	candidateSet := map[string]struct{}{}
	candidateOrder := make([]string, 0, 8)
	hadOK := false
	var lastErr error
	for _, endpoint := range searchEndpoints {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		searchURL := s.applyLanguage(s.baseURL + endpoint)
		html, status, err := scraperutil.FetchHTML(ctx, s.rateLimiter, s.client, searchURL, "AVEntertainment", true)
		if err != nil || status != http.StatusOK {
			abort, probeErr := classifyAVEProbeError(ctx, status, err)
			if abort {
				return "", probeErr
			}
			if probeErr != nil {
				lastErr = probeErr
			}
			continue
		}
		hadOK = true
		links := extractDetailLinks(html, s.baseURL)
		for _, link := range links {
			if _, exists := candidateSet[link]; exists {
				continue
			}
			candidateSet[link] = struct{}{}
			candidateOrder = append(candidateOrder, link)
		}
	}

	if len(candidateOrder) == 0 {
		if !hadOK && lastErr != nil {
			return "", lastErr
		}
		return "", models.NewScraperNotFoundError("AVEntertainment", fmt.Sprintf("movie %s not found on AVEntertainment", id))
	}

	// Compare in extractID's spelling so 1pon_020326_001 meets 1PON-020326-001.
	want := extractID(id)
	if want == "" {
		want = id
	}
	picker := scraperutil.NewMovieIDPicker(want)
	maxInspect := min(len(candidateOrder), 12)

	inspectedOK := false
	var inspectErr error
	for i := 0; i < maxInspect; i++ {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		candidate := candidateOrder[i]
		html, status, err := scraperutil.FetchHTML(ctx, s.rateLimiter, s.client, candidate, "AVEntertainment", true)
		if err != nil || status != http.StatusOK {
			abort, probeErr := classifyAVEProbeError(ctx, status, err)
			if abort {
				return "", probeErr
			}
			if probeErr != nil {
				inspectErr = probeErr
			}
			continue
		}
		inspectedOK = true
		candidateID := extractCandidateID(html)
		if candidateID == "" {
			candidateID = extractID(candidate)
		}
		if scraperutil.MatchMovieID(candidateID, want) == scraperutil.MovieIDExact {
			return s.applyLanguage(candidate), nil
		}
		picker.Offer(candidate, candidateID)
	}

	if found, ok := picker.Pick(); ok {
		return s.applyLanguage(found), nil
	}
	if !inspectedOK && inspectErr != nil {
		return "", inspectErr
	}
	return "", models.NewScraperNotFoundError("AVEntertainment", fmt.Sprintf("movie %s not found on AVEntertainment", id))
}

// Search scrapes metadata for an ID.
func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.enabled {
		return nil, fmt.Errorf("AVEntertainment scraper is disabled")
	}

	detailURL, err := s.GetURL(ctx, id)
	if err != nil {
		return nil, err
	}

	html, status, err := scraperutil.FetchHTML(ctx, s.rateLimiter, s.client, detailURL, "AVEntertainment", true)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch AVEntertainment detail page: %w", err)
	}
	if status != 200 {
		return nil, models.NewScraperStatusError("AVEntertainment", status, fmt.Sprintf("AVEntertainment returned status code %d", status))
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return nil, fmt.Errorf("failed to parse AVEntertainment detail page: %w", err)
	}

	return parseDetailPage(doc, html, detailURL, id, s.language, s.scrapeBonus), nil
}

// ParseHTML parses an AV Entertainment detail page from a goquery.Document and the
// original raw HTML string. This is the documented parsing seam for testing.
func ParseHTML(doc *goquery.Document, html, sourceURL, language string, scrapeBonus bool) *models.ScraperResult {
	return parseDetailPage(doc, html, sourceURL, "", language, scrapeBonus)
}

// ParseHTML implements the models.HTMLParser interface. It renders the document
// back to HTML for the internal parser (which uses both DOM and regex-based
// extraction) and delegates to the package-level ParseHTML with the scraper's
// configured language and scrapeBonus settings.
func (s *scraper) ParseHTML(doc *goquery.Document, sourceURL string) (*models.ScraperResult, error) {
	html, err := doc.Html()
	if err != nil {
		return nil, fmt.Errorf("aventertainment: failed to render document to HTML: %w", err)
	}
	return ParseHTML(doc, html, sourceURL, s.language, s.scrapeBonus), nil
}

func parseDetailPage(doc *goquery.Document, html, sourceURL, fallbackID, language string, scrapeBonus bool) *models.ScraperResult {
	result := &models.ScraperResult{
		Source:    "aventertainment",
		SourceURL: sourceURL,
		Language:  language,
	}

	detail := extractDetailInfo(doc)

	id := extractID(detail.ProductID)
	if id == "" {
		id = extractID(scraperutil.CleanString(doc.Find("span.tag-title").First().Text()))
	}
	if id == "" {
		id = extractCandidateID(html)
	}
	if id == "" {
		id = extractID(sourceURL)
	}
	if id == "" {
		id = strings.TrimSpace(fallbackID)
	}
	result.ID = strings.ToUpper(strings.ReplaceAll(id, "_", "-"))
	result.ContentID = result.ID

	title := scraperutil.CleanString(detail.Title)
	if title == "" {
		title = scraperutil.CleanString(doc.Find(".section-title h1, .section-title h2, .section-title h3").First().Text())
	}
	if title == "" {
		title = scraperutil.CleanString(doc.Find("title").First().Text())
	}
	if title == "" {
		title = scraperutil.CleanString(doc.Find("meta[property='og:title']").AttrOr("content", ""))
	}
	result.Title = stripSiteSuffix(title)
	result.OriginalTitle = result.Title

	dateRaw := scraperutil.CleanString(detail.ReleaseDateRaw)
	if dateRaw == "" {
		dateRaw = findDate(html)
	}
	if dateRaw != "" {
		if t := parseDate(dateRaw); t != nil {
			result.ReleaseDate = t
		}
	}

	runtimeRaw := scraperutil.CleanString(detail.RuntimeRaw)
	if runtimeRaw == "" {
		runtimeRaw = findRuntime(html)
	}
	if runtimeRaw != "" {
		result.Runtime = parseRuntime(runtimeRaw)
	}

	result.Maker = scraperutil.CleanString(detail.Studio)
	if result.Maker == "" {
		result.Maker = scraperutil.CleanString(findMaker(html))
	}
	result.Description = extractDescription(doc)
	result.Genres = detail.Categories
	if len(result.Genres) == 0 {
		result.Genres = extractGenres(doc.Selection)
	}
	result.Actresses = detail.Actresses
	if len(result.Actresses) == 0 {
		result.Actresses = extractActresses(doc.Selection)
	}

	posterURL := extractPosterURL(doc, html, sourceURL)
	if posterURL == "" {
		posterURL = extractCoverURL(doc, html, sourceURL)
	}

	result.PosterURL = posterURL
	// AVEntertainment cover/fanart should use the same original source image
	// used before poster cropping.
	result.CoverURL = posterURL
	result.ScreenshotURL = extractScreenshotURLs(doc, html, sourceURL, scrapeBonus)
	result.ShouldCropPoster = true

	if result.Title == "" {
		result.Title = result.ID
		result.OriginalTitle = result.ID
	}

	return result
}

func extractDetailLinks(html, base string) []string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return nil
	}

	set := map[string]struct{}{}
	out := make([]string, 0, 8)
	doc.Find("a[href]").Each(func(_ int, a *goquery.Selection) {
		href := strings.TrimSpace(a.AttrOr("href", ""))
		if href == "" {
			return
		}
		if !strings.Contains(href, "/ppv/detail") && !strings.Contains(href, "new_detail") && !strings.Contains(href, "product_lists") {
			return
		}
		full := scraperutil.ResolveURL(base, href)
		if _, ok := set[full]; ok {
			return
		}
		set[full] = struct{}{}
		out = append(out, full)
	})

	return out
}

func extractCandidateID(html string) string {
	patterns := []*regexp.Regexp{
		regexp.MustCompile(`(?is)<span class="tag-title">\s*([^<]+?)\s*</span>`),
		regexp.MustCompile(`(?is)item_no=([A-Za-z0-9_-]+)`),
		regexp.MustCompile(`(?is)vodimages/(?:x?large|screenshot/large|gallery/large)/([A-Za-z0-9_-]+)`),
		regexp.MustCompile(`(?is)(?:Product\s*ID|品番|品號|识别码|識別碼)\s*[:：]?\s*([A-Za-z0-9_-]+)`),
	}
	for _, re := range patterns {
		if m := re.FindStringSubmatch(html); len(m) > 1 {
			if id := extractID(scraperutil.CleanString(m[1])); id != "" {
				return id
			}
		}
	}
	return ""
}

func findDate(html string) string {
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`(?is)(?:発売日|配信日|release(?:\s*date)?)\s*</span>\s*<span class="value">\s*([^<]+)`),
		regexp.MustCompile(`(?is)<span class="value">\s*(\d{1,2}/\d{1,2}/\d{4}|\d{4}/\d{2}/\d{2}|\d{4}-\d{2}-\d{2})`),
		regexp.MustCompile(`(?is)(\d{1,2}/\d{1,2}/\d{4}|\d{4}/\d{2}/\d{2}|\d{4}-\d{2}-\d{2})`),
	} {
		if m := re.FindStringSubmatch(html); len(m) > 1 {
			return m[1]
		}
	}
	return ""
}

func parseDate(raw string) *time.Time {
	if token := dateRegex.FindString(raw); token != "" {
		raw = token
	}
	raw = strings.ReplaceAll(raw, "/", "-")
	return scraperutil.ParseDate(raw)
}

func findRuntime(html string) string {
	for _, re := range []*regexp.Regexp{
		runtimeLabelRe,
		runtimeClockRe,
		runtimeMinuteRe,
		runtimeApxRe,
	} {
		if m := re.FindStringSubmatch(html); len(m) > 1 {
			return m[0]
		}
	}
	return ""
}

func parseRuntime(raw string) int {
	raw = scraperutil.CleanString(raw)
	if m := runtimeClockRe.FindStringSubmatch(raw); len(m) >= 3 {
		h, _ := strconv.Atoi(m[1])
		min, _ := strconv.Atoi(m[2])
		return h*60 + min
	}
	if m := runtimeMinuteRe.FindStringSubmatch(raw); len(m) >= 2 {
		if v, err := strconv.Atoi(m[1]); err == nil {
			return v
		}
	}
	if m := runtimeDigitsRe.FindStringSubmatch(raw); len(m) >= 2 {
		if v, err := strconv.Atoi(m[1]); err == nil {
			return v
		}
	}
	return 0
}

func findMaker(html string) string {
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`(?is)<span class="title">\s*Studio\s*</span>\s*<span class="value">\s*<a[^>]*>([^<]+)</a>`),
		regexp.MustCompile(`(?is)<span class="title">\s*スタジオ\s*</span>\s*<span class="value">\s*<a[^>]*>([^<]+)</a>`),
		regexp.MustCompile(`(?is)/ppv/studio\?[^"']*["'][^>]*>\s*([^<]+)\s*</a>`),
		regexp.MustCompile(`(?is)studio_products\.aspx\?StudioID=.*?>([^<]+)</a>`),
		regexp.MustCompile(`(?is)ppv_studioproducts.*?>([^<]+)</a>`),
	} {
		if m := re.FindStringSubmatch(html); len(m) > 1 {
			return m[1]
		}
	}
	return ""
}

func extractDescription(doc *goquery.Document) string {
	if block := doc.Find(".product-description").First(); block.Length() > 0 {
		clone := block.Clone()
		clone.Find("script,style").Remove()
		clone.Find("a[data-toggle='collapse'], a[data-target], .text-black a").Each(func(_ int, a *goquery.Selection) {
			a.Remove()
		})
		if v := scraperutil.CleanString(clone.Text()); v != "" {
			return v
		}
	}

	for _, sel := range []string{".product-detail .description", ".value-description", "meta[name='description']"} {
		node := doc.Find(sel).First()
		if node.Length() == 0 {
			continue
		}
		if strings.HasPrefix(sel, "meta") {
			if v := scraperutil.CleanString(node.AttrOr("content", "")); v != "" {
				return v
			}
			continue
		}
		if v := scraperutil.CleanString(node.Text()); v != "" {
			return v
		}
	}
	return ""
}

func extractGenres(scope *goquery.Selection) []string {
	if scope == nil {
		return nil
	}

	seen := map[string]bool{}
	genres := make([]string, 0)

	scope.Find(".value-category a, a[href*='cat_id'], a[href*='dept']").Each(func(_ int, a *goquery.Selection) {
		v := scraperutil.CleanString(a.Text())
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		genres = append(genres, v)
	})

	return genres
}

type detailInfo struct {
	Title          string
	ProductID      string
	Studio         string
	ReleaseDateRaw string
	RuntimeRaw     string
	Categories     []string
	Actresses      []models.ActressInfo
}

func extractDetailInfo(doc *goquery.Document) detailInfo {
	info := detailInfo{
		Title: scraperutil.CleanString(doc.Find(".section-title h1, .section-title h2, .section-title h3").First().Text()),
	}

	doc.Find(".product-info-block-rev .single-info").Each(func(_ int, row *goquery.Selection) {
		label := normalizeInfoLabel(row.Find(".title").First().Text())
		value := scraperutil.CleanString(row.Find(".value").First().Text())

		switch {
		case isProductIDLabel(label):
			if info.ProductID == "" {
				if tagID := scraperutil.CleanString(row.Find(".tag-title").First().Text()); tagID != "" {
					info.ProductID = tagID
				} else if value != "" {
					info.ProductID = value
				}
			}
		case isActressLabel(label):
			if len(info.Actresses) == 0 {
				info.Actresses = extractActresses(row)
			}
		case isStudioLabel(label):
			if info.Studio == "" {
				info.Studio = scraperutil.CleanString(row.Find(".value a, .value").First().Text())
			}
		case isCategoryLabel(label):
			if len(info.Categories) == 0 {
				info.Categories = extractGenres(row)
			}
		case isReleaseDateLabel(label):
			if info.ReleaseDateRaw == "" {
				info.ReleaseDateRaw = value
			}
		case isRuntimeLabel(label):
			if info.RuntimeRaw == "" {
				info.RuntimeRaw = value
			}
		}
	})

	return info
}

func normalizeInfoLabel(v string) string {
	v = strings.ToLower(scraperutil.CleanString(v))
	replacer := strings.NewReplacer(" ", "", "\u3000", "", ":", "", "：", "", "-", "", "_", "", "#", "")
	return replacer.Replace(v)
}

func isProductIDLabel(label string) bool {
	return strings.Contains(label, "商品番号") ||
		strings.Contains(label, "品番") ||
		strings.Contains(label, "productid") ||
		strings.Contains(label, "itemno") ||
		strings.Contains(label, "item#") ||
		label == "item"
}

func isActressLabel(label string) bool {
	return strings.Contains(label, "主演女優") ||
		strings.Contains(label, "女優") ||
		strings.Contains(label, "actress") ||
		strings.Contains(label, "starring")
}

func isStudioLabel(label string) bool {
	return strings.Contains(label, "スタジオ") || strings.Contains(label, "studio")
}

func isCategoryLabel(label string) bool {
	return strings.Contains(label, "カテゴリ") || strings.Contains(label, "category") || strings.Contains(label, "categories")
}

func isReleaseDateLabel(label string) bool {
	return strings.Contains(label, "発売日") ||
		strings.Contains(label, "配信日") ||
		strings.Contains(label, "releasedate") ||
		strings.Contains(label, "release") ||
		label == "date"
}

func isRuntimeLabel(label string) bool {
	return strings.Contains(label, "収録時間") ||
		strings.Contains(label, "再生時間") ||
		strings.Contains(label, "runtime") ||
		strings.Contains(label, "runningtime") ||
		strings.Contains(label, "playtime") ||
		strings.Contains(label, "length")
}

func extractActresses(scope *goquery.Selection) []models.ActressInfo {
	if scope == nil {
		return nil
	}

	seen := map[string]bool{}
	out := make([]models.ActressInfo, 0)
	scope.Find("a[href*='ppv_actressdetail'], a[href*='ppv_ActressDetail'], a[href*='/ppv/idoldetail']").Each(func(_ int, a *goquery.Selection) {
		name := scraperutil.CleanString(a.Text())
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		info := models.ActressInfo{}
		if scraperutil.HasJapanese(name) {
			info.JapaneseName = name
		} else {
			// CleanString and the empty-name guard guarantee at least one field.
			parts := strings.Fields(name)
			info.FirstName = parts[0]
			info.LastName = strings.Join(parts[1:], " ")
		}
		out = append(out, info)
	})
	return out
}

func extractPosterURL(doc *goquery.Document, html, base string) string {
	if v := scraperutil.CleanString(doc.Find("#PlayerCover img").First().AttrOr("src", "")); v != "" {
		return scraperutil.ResolveURL(base, v)
	}
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`(?is)vodimages/xlarge/[A-Za-z0-9._-]+\.(?:jpg|webp)`),
		regexp.MustCompile(`(?is)<meta property="og:image" content="([^"]+)"`),
	} {
		if m := re.FindStringSubmatch(html); len(m) > 1 {
			return scraperutil.ResolveURL(base, scraperutil.CleanString(m[1]))
		}
		if m := re.FindString(html); m != "" {
			return scraperutil.ResolveURL(base, scraperutil.CleanString(m))
		}
	}
	return ""
}

func extractCoverURL(doc *goquery.Document, html, base string) string {
	if v := scraperutil.CleanString(doc.Find("a.lightbox[href*='/vodimages/gallery/large/']").First().AttrOr("href", "")); v != "" {
		return scraperutil.ResolveURL(base, v)
	}
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`(?is)class='lightbox'\s+href='([^']+/vodimages/gallery/large/[^']+\.(?:jpg|webp))'`),
		regexp.MustCompile(`(?is)vodimages/gallery/large/[A-Za-z0-9._/-]+\.(?:jpg|webp)`),
		regexp.MustCompile(`(?is)vodimages/xlarge/[A-Za-z0-9._/-]+\.(?:jpg|webp)`),
		regexp.MustCompile(`(?is)<meta property="og:image" content="([^"]+)"`),
	} {
		if m := re.FindStringSubmatch(html); len(m) > 1 {
			return scraperutil.ResolveURL(base, scraperutil.CleanString(m[1]))
		}
		if m := re.FindString(html); m != "" {
			return scraperutil.ResolveURL(base, scraperutil.CleanString(m))
		}
	}
	return ""
}

func extractScreenshotURLs(doc *goquery.Document, html, base string, scrapeBonus bool) []string {
	seen := map[string]bool{}
	out := make([]string, 0)
	add := func(raw string) {
		u := scraperutil.ResolveURL(base, scraperutil.CleanString(raw))
		if u == "" || seen[u] {
			return
		}
		seen[u] = true
		out = append(out, u)
	}

	doc.Find("a.lightbox[href]").Each(func(_ int, a *goquery.Selection) {
		href := a.AttrOr("href", "")
		if strings.Contains(href, "/vodimages/screenshot/") {
			add(href)
		}
	})

	if len(out) == 0 {
		re := regexp.MustCompile(`(?is)href='([^']+/vodimages/screenshot/large/[^']+\.(?:jpg|webp))'`)
		for _, m := range re.FindAllStringSubmatch(html, -1) {
			if len(m) > 1 {
				add(m[1])
			}
		}
	}

	if scrapeBonus {
		doc.Find("a[href], img[src], img[data-src], img[data-original]").Each(func(_ int, sel *goquery.Selection) {
			for _, attr := range []string{"href", "src", "data-src", "data-original"} {
				raw := scraperutil.CleanString(sel.AttrOr(attr, ""))
				if !isAVEBonusScreenshotURL(raw) {
					continue
				}
				add(raw)
			}
		})

		// Some bonus images are injected in page scripts and not present as DOM nodes.
		re := regexp.MustCompile(`(?is)(?:href|src|data-src|data-original)=['"]([^'"]+/vodimages/gallery/large/[A-Za-z0-9_-]+/\d{2,4}\.(?:jpg|jpeg|png|webp))['"]`)
		for _, m := range re.FindAllStringSubmatch(html, -1) {
			if len(m) > 1 && isAVEBonusScreenshotURL(m[1]) {
				add(m[1])
			}
		}
	}

	return out
}

func isAVEBonusScreenshotURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}

	path := raw
	if parsed, err := url.Parse(raw); err == nil && parsed.Path != "" {
		path = parsed.Path
	}

	path = strings.ToLower(path)
	// Bonus screenshots are gallery "extra file" images with numbered file names:
	// /vodimages/gallery/large/<content_id>/<nnn>.webp
	re := regexp.MustCompile(`(?i)/vodimages/gallery/large/[a-z0-9_-]+/\d{2,4}\.(jpg|jpeg|png|webp)$`)
	return re.MatchString(path)
}

func (s *scraper) applyLanguage(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}

	if strings.Contains(u.Path, "/ppv/") {
		if s.language == "ja" {
			u.Path = regexp.MustCompile(`/ppv/(\d+)/1/1/new_detail`).ReplaceAllString(u.Path, `/ppv/$1/2/1/new_detail`)
		} else {
			u.Path = regexp.MustCompile(`/ppv/(\d+)/2/1/new_detail`).ReplaceAllString(u.Path, `/ppv/$1/1/1/new_detail`)
		}
	}

	q := u.Query()
	if s.language == "ja" {
		q.Set("lang", "2")
		q.Set("culture", "ja-JP")
	} else {
		q.Set("lang", "1")
		q.Set("culture", "en-US")
	}
	if !q.Has("v") {
		q.Set("v", "1")
	}
	if q.Has("languageID") {
		if s.language == "ja" {
			q.Set("languageID", "2")
		} else {
			q.Set("languageID", "1")
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func matchIDToken(token string) string {
	if m := onePondoRegex.FindStringSubmatch(token); len(m) == 3 {
		return strings.ToUpper("1pon-" + m[1] + "-" + m[2])
	}
	if m := caribRegex.FindStringSubmatch(token); len(m) == 3 {
		return strings.ToUpper("carib-" + m[1] + "-" + m[2])
	}
	if m := standardIDRegex.FindStringSubmatch(token); len(m) > 1 {
		return strings.ToUpper(strings.ReplaceAll(m[1], "_", "-"))
	}
	if m := multiPartIDRegex.FindStringSubmatch(token); len(m) > 1 {
		return strings.ToUpper(strings.ReplaceAll(m[1], "_", "-"))
	}
	if m := compactIDRegex.FindStringSubmatch(token); len(m) > 1 {
		return strings.ToUpper(m[1])
	}
	if m := onePondoDateIDRe.FindStringSubmatch(token); len(m) == 3 {
		if strings.Contains(token, "carib") {
			return strings.ToUpper("carib-" + m[1] + "-" + m[2])
		}
		if strings.Contains(token, "1pon") {
			return strings.ToUpper("1pon-" + m[1] + "-" + m[2])
		}
	}
	return ""
}

func extractID(v string) string {
	normalizeToken := func(token string) string {
		token = strings.TrimSpace(strings.ToLower(token))
		token = strings.Trim(token, "[](){}<>\"'`.,;:/\\?&=#")
		token = strings.Trim(token, "_-")
		if token == "" {
			return ""
		}
		for _, prefix := range []string{"dl-", "dl_", "st-", "st_"} {
			if strings.HasPrefix(token, prefix) {
				tail := strings.Trim(token[len(prefix):], "_-")
				if matchIDToken(tail) != "" {
					token = tail
				}
				break
			}
		}
		return token
	}

	if raw := normalizeToken(v); raw != "" {
		if id := matchIDToken(raw); id != "" {
			return id
		}
	}

	for _, token := range tokenSplitRegex.Split(v, -1) {
		token = normalizeToken(token)
		if token == "" {
			continue
		}
		if id := matchIDToken(token); id != "" {
			return id
		}
	}
	return ""
}

func stripSiteSuffix(v string) string {
	v = scraperutil.CleanString(v)
	for _, suffix := range []string{
		" - AV Entertainment",
		" | AV Entertainment",
		" - AVEntertainment",
		" | AV ENTERTAINMENT PAY-PER-VIEW",
		" | AVエンターテインメント ペイパービュー",
		" | AVエンターテインメント",
	} {
		if len(v) >= len(suffix) && strings.EqualFold(v[len(v)-len(suffix):], suffix) {
			v = strings.TrimSpace(v[:len(v)-len(suffix)])
		}
	}
	return scraperutil.CleanString(v)
}

func normalizeResolverInput(input string) string {
	input = strings.TrimSpace(input)
	if input == "" {
		return ""
	}

	// Allow passing full paths/filenames; resolver operates on basename without extension.
	input = strings.ReplaceAll(input, "\\", "/")
	base := path.Base(input)
	ext := path.Ext(base)
	if ext != "" {
		base = strings.TrimSuffix(base, ext)
	}

	return strings.ToLower(strings.TrimSpace(base))
}
