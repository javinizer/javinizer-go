package tokyohot

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/challengedetect"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

const defaultBaseURL = "https://www.tokyo-hot.com"

var (
	productDetailHrefRe = regexp.MustCompile(`^(?:https?://[^/]+)?/product/([^/?#]+)/?(?:[?#].*)?$`)
	productNumberRe     = regexp.MustCompile(`(?i)(?:作品番号|Product ID)\s*[:：]\s*([A-Za-z0-9_-]+)`)
	runtimeRegex        = regexp.MustCompile(`(\d{1,3})`)
	timeRuntimeRegex    = regexp.MustCompile(`(\d{1,2}):(\d{2}):(\d{2})`)
	dateRegex           = regexp.MustCompile(`(\d{4}/\d{2}/\d{2}|\d{4}-\d{2}-\d{2})`)
	tokyoHotURLIDRe     = regexp.MustCompile(`(?i)^https?://(?:www\.)?tokyo-hot\.com/product/([A-Za-z]{1,4})[-_]?(\d{2,5})(?:[A-Za-z])?(?:/?\?.*)?$`)
	tokyoHotShortIDRe   = regexp.MustCompile(`(?i)^([A-Za-z]{1,2})[-_]?(\d{2,5})$`)
)

// productIDLabels name the product ID field of a detail page.
var productIDLabels = []string{"Product ID", "品番", "商品番号"}

// scraper implements the TokyoHot scraper.
type scraper struct {
	client        *resty.Client
	enabled       bool
	baseURL       string
	language      string
	proxyOverride *models.ProxyConfig
	downloadProxy *models.ProxyConfig
	rateLimiter   *ratelimit.Limiter
	settings      models.ScraperSettings // stores the full settings for Config() method
}

// New creates a new TokyoHot scraper.
// newScraper creates a new TokyoHot scraper.
func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig) *scraper {
	result := httpclient.InitScraperClient(settings, globalProxy, globalFlareSolverr,
		httpclient.WithScraperHeaders(httpclient.CombineHeaders(
			httpclient.StandardHTMLHeaders(),
			httpclient.UserAgentHeader(settings.UserAgent),
			map[string]string{"Accept-Language": "ja,en-US;q=0.8,en;q=0.6,zh;q=0.5"},
		)),
	)
	client := result.Client

	base := strings.TrimSpace(settings.BaseURL)
	if base == "" {
		base = defaultBaseURL
	}
	base = strings.TrimRight(base, "/")

	lang := scraperutil.NormalizeLanguage(settings.Language)

	s := &scraper{
		client:        client,
		enabled:       settings.Enabled,
		baseURL:       base,
		language:      lang,
		proxyOverride: settings.Proxy,
		downloadProxy: settings.DownloadProxy,
		rateLimiter:   ratelimit.NewLimiter(time.Duration(settings.RateLimit) * time.Millisecond),
		settings:      *settings,
	}

	if result.ProxyEnabled && strings.TrimSpace(result.ProxyProfile.URL) != "" {
		logging.Infof("TokyoHot: Using proxy %s", httpclient.SanitizeProxyURL(result.ProxyProfile.URL))
	}

	return s
}

// Name returns the scraper identifier.
func (s *scraper) Name() string { return "tokyohot" }

// IsEnabled returns whether the scraper is enabled.
func (s *scraper) IsEnabled() bool { return s.enabled }

// Config returns the scraper's configuration
func (s *scraper) Config() *models.ScraperSettings {
	cloned := s.settings.Clone()
	return &cloned
}

// Close cleans up resources held by the scraper
func (s *scraper) Close() error {
	return nil
}

func (s *scraper) ResolveSearchQuery(input string) (string, bool) {
	input = strings.TrimSpace(input)
	if input == "" {
		return "", false
	}

	if scraperutil.IsHTTPURL(input) && s.CanHandleURL(input) {
		id, err := s.ExtractIDFromURL(input)
		if err == nil && id != "" {
			return id, true
		}
	}

	lower := strings.ToLower(input)
	if m := tokyoHotURLIDRe.FindStringSubmatch(lower); len(m) == 3 && m[1] != "" && m[2] != "" {
		return strings.ToUpper(m[1]) + "-" + m[2], true
	}
	if m := tokyoHotShortIDRe.FindStringSubmatch(lower); len(m) == 3 && m[1] != "" && m[2] != "" {
		return strings.ToUpper(m[1]) + "-" + m[2], true
	}

	return "", false
}

// ResolveDownloadProxyForHost declares TokyoHot-owned media hosts for downloader proxy routing.
func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return nil, nil, false
	}
	if host == "tokyo-hot.com" || strings.HasSuffix(host, ".tokyo-hot.com") {
		return s.settings.DownloadProxy, s.settings.Proxy, true
	}
	return nil, nil, false
}

// GetURL finds the TokyoHot detail URL for an ID.
func (s *scraper) CanHandleURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "tokyo-hot.com" || strings.HasSuffix(host, ".tokyo-hot.com")
}

func (s *scraper) ExtractIDFromURL(urlStr string) (string, error) {
	u, err := url.Parse(urlStr)
	if err != nil {
		return "", fmt.Errorf("failed to parse URL: %w", err)
	}
	path := strings.Trim(u.Path, "/")
	if strings.HasPrefix(path, "product/") {
		id := strings.TrimPrefix(path, "product/")
		id = strings.TrimSuffix(id, "/")
		if id != "" {
			return strings.ToUpper(extractID(id)), nil
		}
	}
	parts := strings.Split(path, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] != "" {
			if extracted := extractID(parts[i]); extracted != "" {
				return strings.ToUpper(extracted), nil
			}
		}
	}
	return "", fmt.Errorf("failed to extract ID from TokyoHot URL")
}

func (s *scraper) ScrapeURL(ctx context.Context, rawURL string) (*models.ScraperResult, error) {
	if !s.CanHandleURL(rawURL) {
		return nil, models.NewScraperNotFoundError("TokyoHot", "URL not handled by TokyoHot scraper")
	}

	id, err := s.ExtractIDFromURL(rawURL)
	if err != nil {
		id = ""
	}

	detailURL := s.applyLanguage(rawURL)
	html, status, err := s.fetchPageCtx(ctx, detailURL)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch TokyoHot detail page: %w", err)
	}
	if status == 404 {
		return nil, models.NewScraperNotFoundError("TokyoHot", "page not found")
	}
	if status == 429 {
		return nil, models.NewScraperStatusError("TokyoHot", http.StatusTooManyRequests, "rate limited")
	}
	if status == 403 || status == 451 {
		return nil, models.NewScraperStatusError("TokyoHot", status, "access blocked")
	}
	if status != 200 {
		return nil, models.NewScraperStatusError("TokyoHot", status, fmt.Sprintf("TokyoHot returned status code %d", status))
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return nil, fmt.Errorf("failed to parse TokyoHot detail page: %w", err)
	}

	return parseDetailPage(doc, detailURL, id, s.language), nil
}

func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	return s.getURLCtx(ctx, id)
}

func (s *scraper) getURLCtx(ctx context.Context, id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("movie ID cannot be empty")
	}
	if scraperutil.IsHTTPURL(id) {
		return s.applyLanguage(id), nil
	}

	target := fmt.Sprintf("%s/product/?q=%s", s.baseURL, url.QueryEscape(id))
	html, status, err := s.fetchPageCtx(ctx, target)
	if err != nil {
		return "", fmt.Errorf("failed to search TokyoHot: %w", err)
	}
	if status != 200 {
		return "", models.NewScraperStatusError("TokyoHot", status, fmt.Sprintf("TokyoHot search returned status code %d", status))
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return "", fmt.Errorf("failed to parse TokyoHot search page: %w", err)
	}

	// Only product detail links count: the page also links /product/?...
	// filters, including a "clear search" chip whose text is the query.
	// A card names its title by its link (/product/n1234/) and by its
	// product number ("作品番号: n1234"); its free text is not used, since
	// titles carry tokens like "part12".
	picker := scraperutil.NewMovieIDPicker(id)
	doc.Find("a[href*='/product/']").Each(func(_ int, a *goquery.Selection) {
		href := strings.TrimSpace(a.AttrOr("href", ""))
		m := productDetailHrefRe.FindStringSubmatch(href)
		if m == nil {
			return
		}
		number := ""
		if n := productNumberRe.FindStringSubmatch(a.Text()); n != nil {
			number = n[1]
		}
		picker.Offer(scraperutil.ResolveURL(s.baseURL, href), m[1], number)
	})

	// A lone result that does not carry the requested ID is another title
	// (BKS-016 used to resolve to an unrelated product), so it is not taken.
	found, ok := picker.Pick()
	if !ok {
		return "", models.NewScraperNotFoundError("TokyoHot", fmt.Sprintf("movie %s not found on TokyoHot", id))
	}

	return s.applyLanguage(found), nil
}

// Search searches TokyoHot and extracts metadata.
func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.enabled {
		return nil, fmt.Errorf("TokyoHot scraper is disabled")
	}

	detailURL, err := s.getURLCtx(ctx, id)
	if err != nil {
		return nil, err
	}

	html, status, err := s.fetchPageCtx(ctx, detailURL)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch TokyoHot detail page: %w", err)
	}
	if status != 200 {
		return nil, models.NewScraperStatusError("TokyoHot", status, fmt.Sprintf("TokyoHot returned status code %d", status))
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return nil, fmt.Errorf("failed to parse TokyoHot detail page: %w", err)
	}

	result := parseDetailPage(doc, detailURL, id, s.language)
	if pageID := detailPageID(doc, result); !scraperutil.IsHTTPURL(id) && scraperutil.MovieIDsConflict(pageID, id) {
		return nil, models.NewScraperNotFoundError("TokyoHot", fmt.Sprintf("TokyoHot page is %s, not %s", pageID, id))
	}
	return result, nil
}

// detailPageID is the ID a detail page states: the labeled ID in full
// (extractID cuts IPX-535HD to IPX-535H), else the parsed one.
func detailPageID(doc *goquery.Document, result *models.ScraperResult) string {
	if fields := strings.Fields(extractInfoDD(doc, productIDLabels)); len(fields) > 0 {
		return fields[0]
	}
	return result.ID
}

// ParseHTML parses a TokyoHot detail page from a goquery.Document.
// This is the documented parsing seam for testing.
func ParseHTML(doc *goquery.Document, sourceURL, language string) *models.ScraperResult {
	return parseDetailPage(doc, sourceURL, "", language)
}

func parseDetailPage(doc *goquery.Document, sourceURL, fallbackID, language string) *models.ScraperResult {
	result := &models.ScraperResult{
		Source:    "tokyohot",
		SourceURL: sourceURL,
		Language:  language,
	}

	title := scraperutil.CleanString(doc.Find("title").First().Text())
	if idx := strings.Index(title, "|"); idx > 0 {
		title = scraperutil.CleanString(title[:idx])
	}
	result.Title = title
	result.OriginalTitle = title

	if id := extractInfoDD(doc, productIDLabels); id != "" {
		result.ID = strings.ToUpper(extractID(id))
	}
	if result.ID == "" {
		result.ID = strings.ToUpper(extractID(sourceURL))
	}
	if result.ID == "" {
		result.ID = strings.ToUpper(strings.TrimSpace(fallbackID))
	}
	result.ContentID = result.ID

	if dateRaw := extractInfoDD(doc, []string{"配信開始日", "配信日", "Release", "販売日"}); dateRaw != "" {
		if m := dateRegex.FindStringSubmatch(dateRaw); len(m) > 1 {
			raw := strings.ReplaceAll(m[1], "/", "-")
			if t, err := time.Parse("2006-01-02", raw); err == nil {
				result.ReleaseDate = &t
			}
		}
	}

	if runtimeRaw := extractInfoDD(doc, []string{"収録時間", "再生時間", "Length", "Runtime"}); runtimeRaw != "" {
		if m := timeRuntimeRegex.FindStringSubmatch(runtimeRaw); len(m) == 4 {
			h, _ := strconv.Atoi(m[1])
			min, _ := strconv.Atoi(m[2])
			sec, _ := strconv.Atoi(m[3])
			result.Runtime = h*60 + min
			if sec >= 30 {
				result.Runtime += 1
			}
		} else if m := runtimeRegex.FindStringSubmatch(runtimeRaw); len(m) > 1 {
			if v, err := strconv.Atoi(m[1]); err == nil {
				result.Runtime = v
			}
		}
	}

	result.Maker = extractInfoLinkValue(doc, []string{"メーカー", "Maker", "Studio"})
	result.Series = extractInfoLinkValue(doc, []string{"シリーズ", "Series", "Genre"})
	result.Description = scraperutil.CleanString(doc.Find("div.sentence").First().Text())

	result.Actresses = extractActresses(doc)
	result.Genres = extractGenres(doc)

	result.CoverURL = extractCoverURL(doc, sourceURL)
	result.PosterURL = result.CoverURL
	result.ScreenshotURL = extractScreenshotURLs(doc, sourceURL)
	result.TrailerURL = extractTrailerURL(doc, sourceURL)
	result.ShouldCropPoster = true

	if result.Title == "" {
		result.Title = result.ID
		result.OriginalTitle = result.ID
	}

	return result
}

func extractInfoDD(doc *goquery.Document, labels []string) string {
	labelMatch := func(label string) bool {
		label = strings.ToLower(scraperutil.CleanString(strings.TrimSuffix(label, ":")))
		for _, needle := range labels {
			if strings.Contains(label, strings.ToLower(needle)) {
				return true
			}
		}
		return false
	}

	var value string
	doc.Find("dl.info").EachWithBreak(func(_ int, dl *goquery.Selection) bool {
		dts := dl.Find("dt")
		dts.EachWithBreak(func(i int, dt *goquery.Selection) bool {
			if !labelMatch(dt.Text()) {
				return true
			}
			dd := dl.Find("dd").Eq(i)
			value = scraperutil.CleanString(dd.Text())
			return false
		})
		return value == ""
	})
	return value
}

func extractInfoLinkValue(doc *goquery.Document, labels []string) string {
	labelMatch := func(label string) bool {
		label = strings.ToLower(scraperutil.CleanString(strings.TrimSuffix(label, ":")))
		for _, needle := range labels {
			if strings.Contains(label, strings.ToLower(needle)) {
				return true
			}
		}
		return false
	}

	var value string
	doc.Find("dl.info").EachWithBreak(func(_ int, dl *goquery.Selection) bool {
		dts := dl.Find("dt")
		dts.EachWithBreak(func(i int, dt *goquery.Selection) bool {
			if !labelMatch(dt.Text()) {
				return true
			}
			dd := dl.Find("dd").Eq(i)
			link := scraperutil.CleanString(dd.Find("a").First().Text())
			if link == "" {
				link = scraperutil.CleanString(dd.Text())
			}
			value = link
			return false
		})
		return value == ""
	})
	return value
}

func extractActresses(doc *goquery.Document) []models.ActressInfo {
	seen := map[string]bool{}
	out := make([]models.ActressInfo, 0)

	raw := extractInfoDD(doc, []string{"Model", "出演者", "女優"})
	if raw == "" {
		raw = scraperutil.CleanString(doc.Find("dl.info dd a[href*='actress'], dl.info dd a[href*='model']").First().Text())
	}

	if raw != "" {
		for _, name := range splitNames(raw) {
			name = scraperutil.CleanString(name)
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			info := models.ActressInfo{}
			if scraperutil.HasJapanese(name) {
				info.JapaneseName = name
			} else {
				// splitNames already separates every Unicode whitespace character.
				info.FirstName = name
			}
			out = append(out, info)
		}
	}

	return out
}

func extractGenres(doc *goquery.Document) []string {
	seen := map[string]bool{}
	genres := make([]string, 0)

	raw := extractInfoDD(doc, []string{"Play", "プレイ内容", "玩法內容", "ジャンル", "Genre"})
	for _, g := range splitNames(raw) {
		g = scraperutil.CleanString(g)
		if g == "" || seen[g] {
			continue
		}
		seen[g] = true
		genres = append(genres, g)
	}

	doc.Find("dl.info a[href*='type=genre'], dl.info a[href*='genre']").Each(func(_ int, a *goquery.Selection) {
		g := scraperutil.CleanString(a.Text())
		if g == "" || seen[g] {
			return
		}
		seen[g] = true
		genres = append(genres, g)
	})

	return genres
}

func extractCoverURL(doc *goquery.Document, base string) string {
	// The full-size jacket is linked, not shown (an <img> list_image on the
	// page is a recommended product's thumbnail, so it is never used); the
	// player poster is this title's own 820x462 frame.
	patterns := []string{
		"a[href*='/jacket/']",
		"img[src*='jacket']",
		"video[poster]",
		"dl8-video[poster]",
		"[data-sample-player][data-poster]",
		"meta[property='og:image']",
	}

	for _, sel := range patterns {
		node := doc.Find(sel).First()
		if node.Length() == 0 {
			continue
		}
		attr := "src"
		switch {
		case strings.HasPrefix(sel, "a["):
			attr = "href"
		case strings.Contains(sel, "data-poster"):
			attr = "data-poster"
		case strings.Contains(sel, "poster"):
			attr = "poster"
		case strings.HasPrefix(sel, "meta"):
			attr = "content"
		}
		raw := scraperutil.CleanString(node.AttrOr(attr, ""))
		if raw != "" {
			return scraperutil.ResolveURL(base, raw)
		}
	}

	return ""
}

func extractScreenshotURLs(doc *goquery.Document, base string) []string {
	seen := map[string]bool{}
	out := make([]string, 0)
	add := func(raw string) {
		raw = scraperutil.CleanString(raw)
		if raw == "" {
			return
		}
		u := scraperutil.ResolveURL(base, raw)
		if u == "" || seen[u] {
			return
		}
		seen[u] = true
		out = append(out, u)
	}

	doc.Find("div.scap a[href], a[rel='cap'][href]").Each(func(_ int, a *goquery.Selection) {
		add(a.AttrOr("href", ""))
	})
	doc.Find("img[src*='vcap'][src*='.jpg']").Each(func(_ int, img *goquery.Selection) {
		add(img.AttrOr("src", ""))
	})

	return out
}

func extractTrailerURL(doc *goquery.Document, base string) string {
	if src := scraperutil.CleanString(doc.Find("video source[src$='.mp4']").First().AttrOr("src", "")); src != "" {
		return scraperutil.ResolveURL(base, src)
	}
	if src := scraperutil.CleanString(doc.Find("source[src$='.mp4']").First().AttrOr("src", "")); src != "" {
		return scraperutil.ResolveURL(base, src)
	}
	return ""
}

func splitNames(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case ',', '、', '/', '／', '|':
			return true
		default:
			return unicode.IsSpace(r)
		}
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = scraperutil.CleanString(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (s *scraper) applyLanguage(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	q := u.Query()
	switch s.language {
	case "ja":
		q.Set("lang", "ja")
	case "zh":
		q.Set("lang", "zh-TW")
	default:
		q.Set("lang", "en")
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (s *scraper) fetchPageCtx(ctx context.Context, targetURL string) (string, int, error) {
	if err := s.rateLimiter.Wait(ctx); err != nil {
		return "", 0, err
	}

	resp, err := s.client.R().SetContext(ctx).Get(targetURL)
	if err != nil {
		return "", 0, err
	}
	html := resp.String()
	if resp.StatusCode() == 200 && challengedetect.IsCloudflareChallengePage(html) {
		return "", resp.StatusCode(), models.NewScraperChallengeError(
			"TokyoHot",
			"TokyoHot returned a Cloudflare challenge page (request blocked; adjust proxy/IP)",
		)
	}
	return html, resp.StatusCode(), nil
}

func extractID(v string) string {
	m := regexp.MustCompile(`([A-Za-z]+-?\d+[A-Za-z]?)`).FindStringSubmatch(v)
	if len(m) > 1 {
		return strings.ToUpper(strings.ReplaceAll(m[1], "_", "-"))
	}
	return ""
}
