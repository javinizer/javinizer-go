package jav321

import (
	"context"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

const (
	defaultBaseURL = "https://jp.jav321.com"
)

var (
	idHyphenRegex    = regexp.MustCompile(`(?i)\b([A-Za-z0-9]*[A-Za-z][A-Za-z0-9]*-\d+[A-Za-z]*)\b`)
	idCompactRegex   = regexp.MustCompile(`(?i)\b([A-Za-z]+\d+[A-Za-z]*)\b`)
	leadingIDRegex   = regexp.MustCompile(`(?i)^[A-Za-z0-9]*[A-Za-z][A-Za-z0-9]*-\d+[A-Za-z]*(?:\s+|$)`)
	trailingIDRegex  = regexp.MustCompile(`(?i)(?:^|\s+)[A-Za-z0-9]*[A-Za-z][A-Za-z0-9]*-\d+[A-Za-z]*$`)
	runtimeRegex     = regexp.MustCompile(`(\d+)\s*(?:minutes|min|分)?`)
	releaseDateRegex = regexp.MustCompile(`(\d{4}-\d{2}-\d{2})`)
	stripTagsRegex   = regexp.MustCompile(`(?s)<[^>]*>`)
	linkRegex        = regexp.MustCompile(`(?is)<a[^>]*>(.*?)</a>`)
)

// idLabels name the ID field of a detail page.
var idLabels = []string{"品番", "識別碼", "识别码", "ID"}

// scraper implements the Jav321 scraper.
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
		logging.Infof("Jav321: Using proxy %s", httpclient.SanitizeProxyURL(result.ProxyProfile.URL))
	}

	return s
}

func (s *scraper) Name() string { return "jav321" }

func (s *scraper) IsEnabled() bool { return s.enabled }

func (s *scraper) Config() *models.ScraperSettings {
	cloned := s.settings.Clone()
	return &cloned
}

func (s *scraper) Close() error {
	return nil
}

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.settings, "jav321.com")
}

// GetURL returns the detail page URL for an ID.
func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	return s.getURLCtx(ctx, id)
}

func (s *scraper) getURLCtx(ctx context.Context, id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("movie ID cannot be empty")
	}
	if scraperutil.IsHTTPURL(id) {
		return id, nil
	}

	searchURL := s.baseURL + "/search"
	if err := s.rateLimiter.Wait(ctx); err != nil {
		return "", err
	}
	resp, err := s.client.R().SetContext(ctx).SetFormData(map[string]string{"sn": id}).Post(searchURL)
	if err != nil {
		return "", fmt.Errorf("failed to search Jav321: %w", err)
	}
	if resp.StatusCode() < 200 || resp.StatusCode() >= 400 {
		return "", models.NewScraperStatusError(
			"Jav321",
			resp.StatusCode(),
			fmt.Sprintf("Jav321 search returned status code %d", resp.StatusCode()),
		)
	}

	if raw := resp.RawResponse; raw != nil && raw.Request != nil && raw.Request.URL != nil {
		finalURL := raw.Request.URL.String()
		if strings.Contains(finalURL, "/video/") {
			// The search jumps straight to the nearest title; it must be
			// the requested one.
			if pathID := videoIDFromPath(raw.Request.URL.Path); scraperutil.MovieIDsConflict(pathID, id) {
				return "", models.NewScraperNotFoundError("Jav321", fmt.Sprintf("Jav321 search for %s redirected to %s", id, pathID))
			}
			return finalURL, nil
		}
	}

	html := resp.String()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return "", fmt.Errorf("failed to parse Jav321 search page: %w", err)
	}

	picker := scraperutil.NewMovieIDPicker(id)
	doc.Find("a[href*='/video/']").Each(func(_ int, a *goquery.Selection) {
		href := strings.TrimSpace(a.AttrOr("href", ""))
		if href == "" {
			return
		}
		text := scraperutil.CleanString(a.Parent().Text())
		cand := extractID(text)
		if cand == "" {
			cand = extractID(a.Text())
		}
		pathID := ""
		if u, err := url.Parse(href); err == nil {
			pathID = videoIDFromPath(u.Path)
		}
		picker.Offer(scraperutil.ResolveURL(s.baseURL, href), cand, pathID)
	})

	if found, ok := picker.Pick(); ok {
		return found, nil
	}
	// A lone result that does not carry the requested ID is another title:
	// searches are fuzzy, so it is not taken on trust.
	return "", models.NewScraperNotFoundError("Jav321", fmt.Sprintf("movie %s not found on Jav321", id))
}

func (s *scraper) CanHandleURL(rawURL string) bool {
	return scraperutil.URLMatchesHost(rawURL, "jav321.com")
}

func (s *scraper) ExtractIDFromURL(urlStr string) (string, error) {
	u, err := url.Parse(urlStr)
	if err != nil {
		return "", fmt.Errorf("failed to parse URL: %w", err)
	}
	if id := videoIDFromPath(u.Path); id != "" {
		return id, nil
	}
	// Search URL: /search?sn=IPX-123 — extract the sn value as the ID so
	// ParseInput/resolveScrapeInput sets MovieID correctly for the Search
	// fallback path.
	if sn := u.Query().Get("sn"); sn != "" {
		return strings.ToUpper(sn), nil
	}
	return "", fmt.Errorf("failed to extract ID from URL")
}

// videoIDFromPath reads the ID from an already-decoded URL path.
func videoIDFromPath(path string) string {
	id, ok := strings.CutPrefix(strings.Trim(path, "/"), "video/")
	if !ok {
		return ""
	}
	return strings.ToUpper(id)
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func preferPrefixedVideoPathID(sourceURL, pageID string) string {
	if pageID == "" || isASCIIDigit(pageID[0]) {
		return pageID
	}
	u, err := url.Parse(sourceURL)
	if err != nil {
		return pageID
	}
	pathID := videoIDFromPath(u.Path)
	if pathID == "" || !strings.Contains(pathID, "-") || !isASCIIDigit(pathID[0]) {
		return pageID
	}
	if scraperutil.MatchMovieID(pathID, pageID) == scraperutil.MovieIDPrefixMissing {
		return pathID
	}
	return pageID
}

func (s *scraper) ScrapeURL(ctx context.Context, rawURL string) (*models.ScraperResult, error) {
	if !s.CanHandleURL(rawURL) {
		return nil, models.NewScraperNotFoundError("Jav321", "URL not handled by Jav321 scraper")
	}

	// Only /video/ paths are direct detail pages. Search URLs (e.g.
	// /search?sn=IPX-123) are not directly scrapable; return NotFound so the
	// caller falls back to keyword Search with the extracted ID.
	var id string
	if u, err := url.Parse(rawURL); err == nil {
		id = videoIDFromPath(u.Path)
	}
	if id == "" {
		return nil, models.NewScraperNotFoundError("Jav321", "URL is not a direct video page")
	}

	html, status, err := s.fetchPageCtx(ctx, rawURL)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch Jav321 detail page: %w", err)
	}
	if err := scraperutil.CheckHTTPStatus("Jav321", status); err != nil {
		return nil, err
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return nil, fmt.Errorf("failed to parse Jav321 detail page: %w", err)
	}

	return parseDetailPage(doc, rawURL, id), nil
}

// Search searches and extracts metadata with context support.
func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.enabled {
		return nil, fmt.Errorf("Jav321 scraper is disabled")
	}

	detailURL, err := s.getURLCtx(ctx, id)
	if err != nil {
		return nil, err
	}

	html, status, err := s.fetchPageCtx(ctx, detailURL)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch Jav321 detail page: %w", err)
	}
	if status != 200 {
		return nil, models.NewScraperStatusError("Jav321", status, fmt.Sprintf("Jav321 returned status code %d", status))
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return nil, fmt.Errorf("failed to parse Jav321 detail page: %w", err)
	}

	result := parseDetailPage(doc, detailURL, id)
	// The search can redirect straight to a detail page, so check that the
	// page is the requested title.
	if pageID := detailPageID(doc, result); !scraperutil.IsHTTPURL(id) && scraperutil.MovieIDsConflict(pageID, id) {
		return nil, models.NewScraperNotFoundError("Jav321", fmt.Sprintf("Jav321 page is %s, not %s", pageID, id))
	}
	return result, nil
}

// detailPageID is the ID a detail page states: the labeled ID in full
// (extractID cuts T28-623 to T28 and IPX-535HD to IPX-535H), else the
// parsed one.
func detailPageID(doc *goquery.Document, result *models.ScraperResult) string {
	htmlText, _ := doc.Html()
	if fields := strings.Fields(extractLabeledValue(htmlText, idLabels)); len(fields) > 0 {
		return fields[0]
	}
	return result.ID
}

// ParseHTML parses a JAV321 detail page from a goquery.Document.
// This is the documented parsing seam for testing.
func ParseHTML(doc *goquery.Document, sourceURL string) *models.ScraperResult {
	return parseDetailPage(doc, sourceURL, "")
}

func parseDetailPage(doc *goquery.Document, sourceURL, fallbackID string) *models.ScraperResult {
	result := &models.ScraperResult{
		Source:    "jav321",
		SourceURL: sourceURL,
		Language:  "ja",
	}

	htmlText, _ := doc.Html()
	rawHeading := scraperutil.CleanString(doc.Find(".panel-heading h3").First().Text())

	if id := extractLabeledValue(htmlText, idLabels); id != "" {
		result.ID = strings.ToUpper(extractID(id))
	}
	if result.ID == "" {
		result.ID = extractHyphenID(rawHeading)
	}
	if result.ID == "" {
		result.ID = strings.ToUpper(strings.TrimSpace(fallbackID))
	}
	pageID := result.ID
	result.ID = preferPrefixedVideoPathID(sourceURL, result.ID)
	result.ContentID = result.ID

	if rawHeading != "" {
		result.Title = stripTitleID(rawHeading, result.ID)
		if pageID != "" && pageID != result.ID {
			result.Title = stripTitleID(result.Title, pageID)
		}
		result.OriginalTitle = result.Title
	}
	if result.Title == "" {
		title := scraperutil.CleanString(doc.Find("meta[property='og:title']").AttrOr("content", ""))
		if title == "" {
			title = scraperutil.CleanString(doc.Find("title").First().Text())
		}
		result.Title = stripTrailingSiteName(title)
		result.OriginalTitle = result.Title
	}
	if result.ID == "" {
		result.ID = preferPrefixedVideoPathID(sourceURL, extractHyphenID(result.Title))
		result.ContentID = result.ID
	}

	if dateRaw := extractLabeledValue(htmlText, []string{"発売日", "配信開始日", "日期", "date"}); dateRaw != "" {
		if m := releaseDateRegex.FindStringSubmatch(dateRaw); len(m) > 1 {
			if t, err := time.Parse("2006-01-02", m[1]); err == nil {
				result.ReleaseDate = &t
			}
		}
	}

	if runtimeRaw := extractLabeledValue(htmlText, []string{"収録時間", "長度", "长度", "length", "runtime"}); runtimeRaw != "" {
		if m := runtimeRegex.FindStringSubmatch(runtimeRaw); len(m) > 1 {
			if v, err := strconv.Atoi(m[1]); err == nil {
				result.Runtime = v
			}
		}
	}

	result.Maker = extractLabeledAnchorValue(htmlText, []string{"メーカー", "片商", "maker", "studio"})
	result.Series = extractLabeledAnchorValue(htmlText, []string{"シリーズ", "系列", "series"})
	result.Description = extractDescription(doc, htmlText)

	result.Genres = extractGenres(doc)
	result.Actresses = extractActresses(htmlText)

	result.CoverURL = extractCoverURL(doc, sourceURL)
	result.PosterURL = result.CoverURL
	result.ScreenshotURL = extractScreenshotURLs(doc, sourceURL)
	result.ShouldCropPoster = true

	if result.Title == "" {
		result.Title = result.ID
		result.OriginalTitle = result.ID
	}

	return result
}

func extractLabeledValue(html string, labels []string) string {
	for _, label := range labels {
		// Dynamic pattern: label is a runtime parameter, cannot pre-compile
		re := regexp.MustCompile(`(?is)<b>\s*` + regexp.QuoteMeta(label) + `\s*</b>\s*:\s*(.*?)<br`)
		if m := re.FindStringSubmatch(html); len(m) > 1 {
			return scraperutil.CleanString(stripTags(m[1]))
		}
	}
	return ""
}

func extractLabeledAnchorValue(html string, labels []string) string {
	for _, label := range labels {
		re := regexp.MustCompile(`(?is)<b>\s*` + regexp.QuoteMeta(label) + `\s*</b>\s*:\s*(.*?)(?:<br|</div>|</p>|$)`)
		if m := re.FindStringSubmatch(html); len(m) > 1 {
			if a := linkRegex.FindStringSubmatch(m[1]); len(a) > 1 {
				return scraperutil.CleanString(stripTags(a[1]))
			}
		}
	}
	return ""
}

func extractDescription(doc *goquery.Document, html string) string {
	candidates := []string{
		scraperutil.CleanString(doc.Find("meta[name='description']").AttrOr("content", "")),
		scraperutil.CleanString(doc.Find("meta[property='og:description']").AttrOr("content", "")),
		extractLabeledValue(html, []string{"説明", "介紹", "介绍", "内容", "description"}),
	}

	for _, candidate := range candidates {
		if isUsableDescription(candidate) {
			return candidate
		}
	}

	return ""
}

func isUsableDescription(v string) bool {
	v = scraperutil.CleanString(v)
	if v == "" {
		return false
	}
	if len(v) < 20 {
		return false
	}

	lower := strings.ToLower(v)
	badMarkers := []string{
		"adsbyjuicy",
		"adzone",
		"juicyads",
		"jads.js",
		"adxadserv",
		"window.ads",
		"videojs(",
		"$(document",
		"function(",
		"push({'adzone'",
	}
	for _, marker := range badMarkers {
		if strings.Contains(lower, marker) {
			return false
		}
	}

	return true
}

func extractGenres(doc *goquery.Document) []string {
	seen := map[string]bool{}
	genres := make([]string, 0)
	doc.Find("a[href*='/genre/']").Each(func(_ int, a *goquery.Selection) {
		v := scraperutil.CleanString(a.Text())
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		genres = append(genres, v)
	})
	return genres
}

func extractActresses(htmlText string) []models.ActressInfo {
	seen := map[string]bool{}
	out := make([]models.ActressInfo, 0)

	names := extractLabeledAnchorValues(htmlText, []string{"出演者", "女優", "女优", "演員", "演员", "actress", "actor"})
	if len(names) == 0 {
		if raw := extractLabeledValue(htmlText, []string{"出演者", "女優", "女优", "演員", "演员", "actress", "actor"}); raw != "" {
			names = splitValues(html.UnescapeString(raw))
		}
	}

	for _, rawName := range names {
		name := scraperutil.CleanString(rawName)
		if name == "" || seen[name] || len(name) > 80 {
			continue
		}
		seen[name] = true

		info := models.ActressInfo{}
		if scraperutil.HasJapanese(name) {
			name = strings.ReplaceAll(name, "（", "(")
			info.JapaneseName = strings.ReplaceAll(name, "）", ")")
		} else {
			// CleanString and the empty-name guard guarantee at least one field.
			parts := strings.Fields(name)
			info.FirstName = parts[0]
			info.LastName = strings.Join(parts[1:], " ")
		}
		out = append(out, info)
	}

	return out
}

func extractLabeledAnchorValues(htmlText string, labels []string) []string {
	seen := map[string]bool{}
	values := make([]string, 0)

	for _, label := range labels {
		// Dynamic pattern: label is a runtime parameter, cannot pre-compile
		re := regexp.MustCompile(`(?is)<b>\s*` + regexp.QuoteMeta(label) + `\s*</b>\s*:\s*(.*?)<br`)
		m := re.FindStringSubmatch(htmlText)
		if len(m) <= 1 {
			continue
		}

		section := m[1]
		matches := linkRegex.FindAllStringSubmatch(section, -1)
		for _, match := range matches {
			// linkRegex has one capture, including for empty anchor text.
			// Decode after stripping markup so escaped literal tags remain name text.
			v := scraperutil.CleanString(html.UnescapeString(stripTags(match[1])))
			if v == "" || seen[v] {
				continue
			}
			seen[v] = true
			values = append(values, v)
		}

		if len(values) == 0 {
			// Split decoded text, not entity spellings such as "&amp;".
			for _, v := range splitValues(html.UnescapeString(stripTags(section))) {
				v = scraperutil.CleanString(v)
				if v == "" || seen[v] {
					continue
				}
				seen[v] = true
				values = append(values, v)
			}
		}
	}

	return values
}

func splitValues(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case ',', '、', '/', '|', '・', '&':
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

func extractCoverURL(doc *goquery.Document, base string) string {
	selectors := []string{
		"a[href*='/snapshot/'] img[src]",
		"meta[property='og:image']",
	}
	for _, sel := range selectors {
		node := doc.Find(sel).First()
		if node.Length() == 0 {
			continue
		}
		attr := "src"
		if strings.HasPrefix(sel, "meta") {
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
	urls := make([]string, 0)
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
		urls = append(urls, u)
	}

	doc.Find("a[href*='/snapshot/'] img[src]").Each(func(_ int, img *goquery.Selection) {
		add(img.AttrOr("src", ""))
	})

	if len(urls) == 0 {
		doc.Find("a[href*='/snapshot/']").Each(func(_ int, a *goquery.Selection) {
			add(a.AttrOr("href", ""))
		})
	}

	return urls
}

func (s *scraper) fetchPageCtx(ctx context.Context, targetURL string) (string, int, error) {
	return scraperutil.FetchHTML(ctx, s.rateLimiter, s.client, targetURL, "Jav321", true)
}

func extractHyphenID(v string) string {
	v = strings.TrimSpace(v)
	if m := idHyphenRegex.FindStringSubmatch(v); len(m) > 1 {
		return strings.ToUpper(m[1])
	}
	return ""
}

func extractID(v string) string {
	v = strings.TrimSpace(v)
	if u := scraperutil.ParseHTTPURL(v); u != nil {
		v = u.Path
	}
	if m := idHyphenRegex.FindStringSubmatch(v); len(m) > 1 {
		return strings.ToUpper(m[1])
	}
	if m := idCompactRegex.FindStringSubmatch(v); len(m) > 1 {
		return strings.ToUpper(m[1])
	}
	return ""
}

func stripTrailingID(title string) string {
	title = scraperutil.CleanString(title)
	title = leadingIDRegex.ReplaceAllString(title, "")
	title = trailingIDRegex.ReplaceAllString(title, "")
	return scraperutil.CleanString(title)
}

func stripTitleID(title, movieID string) string {
	title = stripTrailingID(title)
	movieID = strings.TrimSpace(movieID)
	if movieID == "" {
		return title
	}
	idPat := regexp.QuoteMeta(movieID)
	leadRe := regexp.MustCompile(`(?i)^` + idPat + `(?:\s+|$)`)
	trailRe := regexp.MustCompile(`(?i)(?:^|\s+)` + idPat + `$`)
	title = leadRe.ReplaceAllString(title, "")
	title = trailRe.ReplaceAllString(title, "")
	return scraperutil.CleanString(title)
}

func stripTrailingSiteName(v string) string {
	v = scraperutil.CleanString(v)
	for _, suffix := range []string{" - JAV321", " | JAV321", " - Jav321"} {
		v = strings.TrimSuffix(v, suffix)
	}
	return scraperutil.CleanString(v)
}

func stripTags(v string) string {
	return stripTagsRegex.ReplaceAllString(v, "")
}
