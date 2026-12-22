package javbus

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/challengedetect"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

const defaultBaseURL = "https://www.javbus.com"

var (
	titleRegex   = regexp.MustCompile(`(?i)^([a-z0-9_-]+)\s+(.*?)\s*-\s*javbus`)
	runtimeRegex = regexp.MustCompile(`(\d+)`)
)

type scraper struct {
	scraperutil.BaseScraper
	language string
}

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig) *scraper {
	return &scraper{
		BaseScraper: scraperutil.NewHTMLBaseScraper("JavBus", defaultBaseURL, "ja,en-US;q=0.8,en;q=0.6,zh;q=0.5", settings, globalProxy, globalFlareSolverr,
			httpclient.WithCookies(map[string]string{
				"age":      "verified",
				"dv":       "1",
				"existmag": "mag",
			}),
		),
		language: normalizeLanguage(settings.Language),
	}
}

func (s *scraper) Name() string { return "javbus" }

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.Settings, "javbus.com", "javbus.org")
}

func (s *scraper) CanHandleURL(rawURL string) bool {
	return scraperutil.URLMatchesHost(rawURL, "javbus.com", "javbus.org")
}

func (s *scraper) ExtractIDFromURL(urlStr string) (string, error) {
	u, err := url.Parse(urlStr)
	if err != nil {
		return "", fmt.Errorf("failed to parse URL: %w", err)
	}
	p := strings.Trim(u.Path, "/")
	if p == "" {
		return "", fmt.Errorf("URL has no path, not a detail page")
	}
	var candidates []string
	for _, seg := range strings.Split(p, "/") {
		switch seg {
		case "", "en", "ja", "zh", "cn", "tw":
		default:
			candidates = append(candidates, seg)
		}
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("URL has no ID path segment, not a detail page")
	}
	if len(candidates) > 1 {
		return "", fmt.Errorf("URL has multiple path segments (%v), not a detail page", candidates)
	}
	return strings.ToUpper(candidates[0]), nil
}

func (s *scraper) ScrapeURL(ctx context.Context, rawURL string) (*models.ScraperResult, error) {
	if !s.CanHandleURL(rawURL) {
		return nil, models.NewScraperNotFoundError("JavBus", "URL not handled by JavBus scraper")
	}

	detailURL := s.applyLanguageToURL(rawURL)
	html, status, err := s.fetchPageCtx(ctx, detailURL)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch JavBus detail page: %w", err)
	}
	if err := scraperutil.CheckHTTPStatus("JavBus", status); err != nil {
		return nil, err
	}

	doc, err := scraperutil.ParseHTMLDocument(html, "failed to parse JavBus detail page")
	if err != nil {
		return nil, err
	}

	id, _ := s.ExtractIDFromURL(rawURL)
	return s.parseDetailPage(doc, detailURL, id)
}

func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("movie ID cannot be empty")
	}
	if scraperutil.IsHTTPURL(id) {
		return s.applyLanguageToURL(id), nil
	}

	searchHosts := []string{s.BaseURL}
	if strings.Contains(s.BaseURL, "javbus.com") && !strings.Contains(s.BaseURL, "javbus.org") {
		searchHosts = append(searchHosts, "https://www.javbus.org")
	}

	searchPaths := []string{
		fmt.Sprintf("/search/%s&type=0&parent=uc", url.PathEscape(id)),
		fmt.Sprintf("/uncensored/search/%s&type=0&parent=uc", url.PathEscape(id)),
	}

	hadOK := false
	var lastErr error
	for _, host := range searchHosts {
		for _, p := range searchPaths {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return "", ctxErr
			}
			html, status, err := s.fetchPageCtx(ctx, strings.TrimRight(host, "/")+p)
			if err != nil || status != http.StatusOK {
				abort, probeErr := scraperutil.ClassifyProbeError(ctx, "JavBus", status, err)
				if abort {
					return "", probeErr
				}
				if probeErr != nil {
					lastErr = probeErr
				}
				continue
			}
			hadOK = true

			if detail := s.findDetailURL(html, host, id); detail != "" {
				return s.applyLanguageToURL(detail), nil
			}
		}
	}

	if !hadOK && lastErr != nil {
		return "", lastErr
	}
	return "", models.NewScraperNotFoundError("JavBus", fmt.Sprintf("movie %s not found on JavBus", id))
}

func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.Enabled {
		return nil, fmt.Errorf("JavBus scraper is disabled")
	}

	detailURL, err := s.GetURL(ctx, id)
	if err != nil {
		return nil, err
	}

	html, status, err := s.fetchPageCtx(ctx, detailURL)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch JavBus detail page: %w", err)
	}
	if status != http.StatusOK {
		return nil, models.NewScraperStatusError("JavBus", status, fmt.Sprintf("JavBus returned status code %d", status))
	}

	doc, err := scraperutil.ParseHTMLDocument(html, "failed to parse JavBus detail page")
	if err != nil {
		return nil, err
	}

	result, err := s.parseDetailPage(doc, detailURL, id)
	if err == nil && !scraperutil.IsHTTPURL(id) && scraperutil.MovieIDsConflict(result.ID, id) {
		return nil, models.NewScraperNotFoundError("JavBus", fmt.Sprintf("JavBus page is %s, not %s", result.ID, id))
	}
	return result, err
}

func (s *scraper) ParseHTML(doc *goquery.Document, sourceURL string) (*models.ScraperResult, error) {
	return s.parseDetailPage(doc, sourceURL, "")
}

func (s *scraper) parseDetailPage(doc *goquery.Document, sourceURL, fallbackID string) (*models.ScraperResult, error) {
	result := &models.ScraperResult{
		Source:    s.Name(),
		SourceURL: sourceURL,
		Language:  s.language,
	}

	titleText := scraperutil.CleanString(doc.Find("title").First().Text())
	if m := titleRegex.FindStringSubmatch(strings.ToLower(titleText)); len(m) >= 3 {
		result.ID = strings.ToUpper(strings.TrimSpace(m[1]))
		result.Title = strings.TrimSuffix(scraperutil.CleanString(strings.TrimSpace(titleText[len(m[1]):])), " - JavBus")
	}

	if result.ID == "" {
		result.ID = strings.ToUpper(extractInfoValue(doc, []string{"品番", "識別碼", "识别码", "id"}))
	}
	if result.ID == "" {
		result.ID = strings.ToUpper(strings.TrimSpace(fallbackID))
	}
	result.ContentID = result.ID

	if result.Title == "" {
		result.Title = scraperutil.FirstValue(doc,
			scraperutil.AttrSelector{Selector: "h3"},
			scraperutil.AttrSelector{Selector: "a.bigImage img", Attr: "title"},
		)
		if result.Title == "" {
			result.Title = result.ID
		}
	}
	result.OriginalTitle = result.Title

	if rawDate := extractInfoValue(doc, []string{"発売日", "發行日期", "发行日期", "date"}); rawDate != "" {
		result.ReleaseDate = scraperutil.ParseDate(rawDate)
	}
	if rawRuntime := extractInfoValue(doc, []string{"収録時間", "長度", "长度", "runtime", "length"}); rawRuntime != "" {
		if m := runtimeRegex.FindStringSubmatch(rawRuntime); len(m) > 1 {
			if v, err := strconv.Atoi(m[1]); err == nil {
				result.Runtime = v
			}
		}
	}

	result.Director = extractInfoLinkValue(doc, []string{"監督", "導演", "导演", "director"})
	result.Maker = extractInfoLinkValue(doc, []string{"メーカー", "製作商", "制作商", "maker", "studio"})
	result.Label = extractInfoLinkValue(doc, []string{"レーベル", "發行商", "发行商", "label"})
	result.Series = extractInfoLinkValue(doc, []string{"シリーズ", "系列", "series"})
	result.Description = extractDescription(doc)
	result.Actresses = extractActresses(doc, sourceURL)
	result.Genres = extractGenres(doc)

	result.CoverURL = scraperutil.NormalizeDMMCoverURL(extractCoverURL(doc, sourceURL))
	if result.CoverURL != "" {
		scraperutil.ResolveOptimalPoster(result, s.Client.GetClient())
	} else {
		result.ShouldCropPoster = true
	}
	result.ScreenshotURL = extractScreenshotURLs(doc, sourceURL)
	result.TrailerURL = extractTrailerURL(doc)

	return result, nil
}

func (s *scraper) fetchPageCtx(ctx context.Context, targetURL string) (string, int, error) {
	if err := s.RateLimiter.Wait(ctx); err != nil {
		return "", 0, err
	}

	resp, err := s.Client.R().SetContext(ctx).Get(targetURL)
	if err != nil {
		return "", 0, err
	}
	html := resp.String()
	if raw := resp.RawResponse; raw != nil && raw.Request != nil && raw.Request.URL != nil {
		if strings.Contains(strings.ToLower(raw.Request.URL.Path), "/doc/driver-verify") {
			return "", resp.StatusCode(), models.NewScraperChallengeError("JavBus", "JavBus returned a driver verification challenge page (request blocked; adjust proxy/IP)")
		}
	}
	if resp.StatusCode() == http.StatusOK && isJavbusChallengePage(html) {
		return "", resp.StatusCode(), models.NewScraperChallengeError("JavBus", "JavBus returned a driver verification challenge page (request blocked; adjust proxy/IP)")
	}
	if resp.StatusCode() == http.StatusOK && challengedetect.IsCloudflareChallengePage(html) {
		return "", resp.StatusCode(), models.NewScraperChallengeError("JavBus", "JavBus returned a Cloudflare challenge page (request blocked; adjust proxy/IP or cookies)")
	}
	return html, resp.StatusCode(), nil
}

func (s *scraper) findDetailURL(html, base, id string) string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return ""
	}

	picker := scraperutil.NewMovieIDPicker(id)
	doc.Find("a.movie-box[href]").Each(func(_ int, sel *goquery.Selection) {
		href, ok := sel.Attr("href")
		if !ok || href == "" {
			return
		}
		candidateID := scraperutil.CleanString(sel.Find("date").First().Text())
		pathID := ""
		if u, err := url.Parse(href); err == nil {
			pathID = path.Base(strings.TrimRight(u.Path, "/"))
		}
		picker.Offer(scraperutil.ResolveURL(base, href), candidateID, pathID)
	})
	found, _ := picker.Pick()
	return found
}

func extractInfoParagraph(doc *goquery.Document, labels []string, preferLink bool) string {
	var value string
	doc.Find("#info p, .info p").EachWithBreak(func(_ int, p *goquery.Selection) bool {
		header := scraperutil.CleanString(p.Find("span.header").First().Text())
		if !scraperutil.LabelContainsAny(header, labels...) {
			if preferLink {
				return true
			}
			parts := strings.SplitN(scraperutil.CleanString(p.Text()), ":", 2)
			if len(parts) < 2 || !scraperutil.LabelContainsAny(parts[0], labels...) {
				return true
			}
		}
		if preferLink {
			if link := scraperutil.CleanString(p.Find("a").First().Text()); link != "" {
				value = link
				return false
			}
		}
		text := strings.TrimSpace(strings.TrimPrefix(scraperutil.CleanString(p.Text()), header))
		value = scraperutil.CleanString(strings.TrimLeft(text, ":： "))
		return false
	})
	return value
}

func extractInfoValue(doc *goquery.Document, labels []string) string {
	return extractInfoParagraph(doc, labels, false)
}

func extractInfoLinkValue(doc *goquery.Document, labels []string) string {
	return extractInfoParagraph(doc, labels, true)
}

func extractActresses(doc *goquery.Document, base string) []models.ActressInfo {
	seen := map[string]bool{}
	actresses := make([]models.ActressInfo, 0)

	appendName := func(name, thumb string) {
		name = scraperutil.CleanString(name)
		if isInvalidActressName(name) || seen[name] {
			return
		}
		seen[name] = true
		info := scraperutil.ActressFromName(name)
		if thumb = scraperutil.CleanString(thumb); thumb != "" {
			info.ThumbURL = scraperutil.ResolveURL(base, thumb)
		}
		actresses = append(actresses, info)
	}

	doc.Find("#star-div a[href*='/star/'], #avatar-waterfall a[href*='/star/'], .star-show a[href*='/star/'], .star-name a[href*='/star/']").Each(func(_ int, a *goquery.Selection) {
		name := a.Find("img").AttrOr("title", "")
		if name == "" {
			name = a.AttrOr("title", "")
		}
		if name == "" {
			name = a.Text()
		}
		appendName(name, a.Find("img").AttrOr("src", ""))
	})
	doc.Find("#info a[href*='/star/'], .info a[href*='/star/']").Each(func(_ int, a *goquery.Selection) {
		appendName(a.Text(), "")
	})

	return actresses
}

func isInvalidActressName(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || name == "出演者" || name == "演員" || name == "演员" {
		return true
	}
	lower := strings.ToLower(name)
	return scraperutil.ContainsAny(lower, "<", ">", "click to enlarge") ||
		scraperutil.ContainsAny(name, "画像を拡大", "点击放大", "點擊放大")
}

func extractGenres(doc *goquery.Document) []string {
	a := scraperutil.CollectTexts(doc.Selection, "#genre-toggle a")
	b := scraperutil.CollectTexts(doc.Selection, "#info a[href*='/genre/'], .info a[href*='/genre/']")
	return scraperutil.DedupeCleanStrings(append(a, b...))
}

func extractCoverURL(doc *goquery.Document, base string) string {
	specs := []scraperutil.AttrSelector{
		{Selector: "a.bigImage[href]", Attr: "href"},
		{Selector: "a.bigImage img[src]", Attr: "src"},
		{Selector: "a.bigImage img[data-src]", Attr: "data-src"},
		{Selector: "a.bigImage img[data-original]", Attr: "data-original"},
		{Selector: "#cover img[src]", Attr: "src"},
		{Selector: "#cover img[data-src]", Attr: "data-src"},
		{Selector: "#cover img[data-original]", Attr: "data-original"},
	}
	for _, spec := range specs {
		raw := scraperutil.CleanString(doc.Find(spec.Selector).First().AttrOr(spec.Attr, ""))
		if raw == "" {
			continue
		}
		if u := scraperutil.ResolveURL(base, raw); isLikelyImageURL(u) {
			return u
		}
	}
	return ""
}

func extractScreenshotURLs(doc *goquery.Document, base string) []string {
	seen := map[string]bool{}
	list := make([]string, 0)
	add := func(raw string) {
		if raw = scraperutil.CleanString(raw); raw == "" {
			return
		}
		if u := imageutil.NormalizeDMMScreenshotURL(scraperutil.ResolveURL(base, raw)); u != "" && !seen[u] && isLikelyImageURL(u) {
			seen[u] = true
			list = append(list, u)
		}
	}

	doc.Find("a.sample-box[href], #sample-waterfall a[href]").Each(func(_ int, a *goquery.Selection) {
		add(a.AttrOr("href", ""))
	})
	if len(list) == 0 {
		for _, attr := range []string{"src", "data-src", "data-original"} {
			sel := fmt.Sprintf("a.sample-box img[%s], #sample-waterfall img[%s], .photo-frame img[%s]", attr, attr, attr)
			doc.Find(sel).Each(func(_ int, img *goquery.Selection) {
				add(img.AttrOr(attr, ""))
			})
		}
	}

	return list
}

func extractTrailerURL(doc *goquery.Document) string {
	return scraperutil.CleanString(doc.Find("video source[src]").First().AttrOr("src", ""))
}

func extractDescription(doc *goquery.Document) string {
	return scraperutil.FirstValue(doc,
		scraperutil.AttrSelector{Selector: "meta[name='description']", Attr: "content"},
		scraperutil.AttrSelector{Selector: "meta[property='og:description']", Attr: "content"},
	)
}

func normalizeLanguage(lang string) string {
	return scraperutil.NormalizeLanguageDefault(lang, "zh")
}

func (s *scraper) applyLanguageToURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) > 0 {
		switch parts[0] {
		case "en", "ja", "zh", "cn", "tw":
			parts = parts[1:]
		}
	}
	if s.language == "en" || s.language == "ja" {
		parts = append([]string{s.language}, parts...)
	}
	u.Path = "/" + strings.Join(parts, "/")
	return u.String()
}

func isLikelyImageURL(raw string) bool {
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch strings.ToLower(path.Ext(u.Path)) {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif", ".bmp", ".avif":
		return true
	default:
		return false
	}
}

func isJavbusChallengePage(html string) bool {
	lower := strings.ToLower(strings.TrimSpace(html))
	if lower == "" {
		return false
	}
	return scraperutil.ContainsAny(lower, "/doc/driver-verify", "age verification javbus", "driver verification", "driver-verify?referer=")
}
