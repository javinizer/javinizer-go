package tokyohot

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/models"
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
	productIDLabels     = []string{"Product ID", "品番", "商品番号", "作品番号", "作品號碼"}
)

type scraper struct {
	scraperutil.BaseScraper
	language string
}

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig) *scraper {
	return &scraper{
		BaseScraper: scraperutil.NewHTMLBaseScraper("TokyoHot", defaultBaseURL, "ja,en-US;q=0.8,en;q=0.6,zh;q=0.5", settings, globalProxy, globalFlareSolverr),
		language:    scraperutil.NormalizeLanguage(settings.Language),
	}
}

func (s *scraper) Name() string { return "tokyohot" }

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.Settings, "tokyo-hot.com")
}

func (s *scraper) ResolveSearchQuery(input string) (string, bool) {
	input = strings.TrimSpace(input)
	if input == "" {
		return "", false
	}
	if scraperutil.IsHTTPURL(input) && s.CanHandleURL(input) {
		if id, err := s.ExtractIDFromURL(input); err == nil && id != "" {
			return id, true
		}
	}
	lower := strings.ToLower(input)
	for _, re := range []*regexp.Regexp{tokyoHotURLIDRe, tokyoHotShortIDRe} {
		if m := re.FindStringSubmatch(lower); len(m) == 3 && m[1] != "" && m[2] != "" {
			return strings.ToUpper(m[1]) + "-" + m[2], true
		}
	}
	return "", false
}

func (s *scraper) CanHandleURL(rawURL string) bool {
	return scraperutil.URLMatchesHost(rawURL, "tokyo-hot.com")
}

func (s *scraper) ExtractIDFromURL(urlStr string) (string, error) {
	u, err := url.Parse(urlStr)
	if err != nil {
		return "", fmt.Errorf("failed to parse URL: %w", err)
	}
	p := strings.Trim(u.Path, "/")
	if id, ok := strings.CutPrefix(p, "product/"); ok {
		if id = strings.TrimSuffix(id, "/"); id != "" {
			return strings.ToUpper(extractID(id)), nil
		}
	}
	parts := strings.Split(p, "/")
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
	id, _ := s.ExtractIDFromURL(rawURL)
	detailURL := s.applyLanguage(rawURL)
	doc, _, err := s.FetchDocument(ctx, detailURL, "TokyoHot", true)
	if err != nil {
		return nil, err
	}
	return parseDetailPage(doc, detailURL, id, s.language), nil
}

func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	id, err := scraperutil.TrimMovieID(id)
	if err != nil {
		return "", err
	}
	if scraperutil.IsHTTPURL(id) {
		return s.applyLanguage(id), nil
	}

	target := fmt.Sprintf("%s/product/?q=%s", s.BaseURL, url.QueryEscape(id))
	html, status, err := scraperutil.FetchHTML(ctx, s.RateLimiter, s.Client, target, "TokyoHot", true)
	if err != nil {
		return "", fmt.Errorf("failed to search TokyoHot: %w", err)
	}
	if status != 200 {
		return "", models.NewScraperStatusError("TokyoHot", status, fmt.Sprintf("TokyoHot search returned status code %d", status))
	}

	doc, err := scraperutil.ParseHTMLDocument(html, "failed to parse TokyoHot search page")
	if err != nil {
		return "", err
	}

	picker := scraperutil.NewMovieIDPicker(id)
	doc.Find("a[href*='/product/']").Each(func(_ int, a *goquery.Selection) {
		href := strings.TrimSpace(a.AttrOr("href", ""))
		m := productDetailHrefRe.FindStringSubmatch(href)
		if m == nil {
			return
		}
		picker.Offer(scraperutil.ResolveURL(s.BaseURL, href), m[1], scraperutil.FirstRegexGroup(a.Text(), productNumberRe))
	})

	found, ok := picker.Pick()
	if !ok {
		return "", models.NewScraperNotFoundError("TokyoHot", fmt.Sprintf("movie %s not found on TokyoHot", id))
	}
	return s.applyLanguage(found), nil
}

func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.Enabled {
		return nil, fmt.Errorf("TokyoHot scraper is disabled")
	}

	detailURL, err := s.GetURL(ctx, id)
	if err != nil {
		return nil, err
	}

	doc, _, err := s.FetchDetailDocument(ctx, detailURL, "TokyoHot", "", true)
	if err != nil {
		return nil, err
	}

	result := parseDetailPage(doc, detailURL, id, s.language)
	if pageID := detailPageID(doc, result); !scraperutil.IsHTTPURL(id) && scraperutil.MovieIDsConflict(pageID, id) {
		return nil, models.NewScraperNotFoundError("TokyoHot", fmt.Sprintf("TokyoHot page is %s, not %s", pageID, id))
	}
	return result, nil
}

func detailPageID(doc *goquery.Document, result *models.ScraperResult) string {
	if fields := strings.Fields(extractInfoDD(doc, productIDLabels)); len(fields) > 0 {
		return fields[0]
	}
	return result.ID
}

// ParseHTML parses a TokyoHot detail page from a goquery.Document.
func ParseHTML(doc *goquery.Document, sourceURL, language string) *models.ScraperResult {
	return parseDetailPage(doc, sourceURL, "", language)
}

func parseDetailPage(doc *goquery.Document, sourceURL, fallbackID, language string) *models.ScraperResult {
	result := &models.ScraperResult{
		Source:           "tokyohot",
		SourceURL:        sourceURL,
		Language:         language,
		ShouldCropPoster: true,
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
			result.ReleaseDate = scraperutil.ParseDate(m[1])
		}
	}

	if runtimeRaw := extractInfoDD(doc, []string{"収録時間", "再生時間", "Length", "Runtime", "Duration"}); runtimeRaw != "" {
		if timeRuntimeRegex.MatchString(runtimeRaw) {
			if mins, ok := scraperutil.ParseClockMinutes(runtimeRaw, false, true); ok {
				result.Runtime = mins
			}
		} else if m := runtimeRegex.FindStringSubmatch(runtimeRaw); len(m) > 1 {
			if v, err := strconv.Atoi(m[1]); err == nil {
				result.Runtime = v
			}
		}
	}

	result.Maker = extractInfoLinkValue(doc, []string{"メーカー", "Maker", "Studio"})
	result.Label = extractInfoLinkValue(doc, []string{"レーベル", "Label"})
	result.Series = extractInfoLinkValue(doc, []string{"シリーズ", "Series", "系列", "Theme"})
	result.Description = scraperutil.CleanString(doc.Find("div.sentence").First().Text())
	result.Actresses = extractActresses(doc)
	result.Genres = extractGenres(doc)
	result.CoverURL = extractCoverURL(doc, sourceURL)
	result.PosterURL = result.CoverURL
	result.ScreenshotURL = extractScreenshotURLs(doc, sourceURL)
	result.TrailerURL = extractTrailerURL(doc, sourceURL)
	scraperutil.EnsureTitle(result)

	return result
}

func findInfoDD(doc *goquery.Document, labels []string) *goquery.Selection {
	var found *goquery.Selection
	doc.Find("dl.info").EachWithBreak(func(_ int, dl *goquery.Selection) bool {
		dl.Find("dt").EachWithBreak(func(i int, dt *goquery.Selection) bool {
			if !scraperutil.LabelContainsAny(dt.Text(), labels...) {
				return true
			}
			found = dl.Find("dd").Eq(i)
			return false
		})
		return found == nil
	})
	return found
}

func extractInfoDD(doc *goquery.Document, labels []string) string {
	if dd := findInfoDD(doc, labels); dd != nil {
		return scraperutil.CleanString(dd.Text())
	}
	return ""
}

func extractInfoLinkValue(doc *goquery.Document, labels []string) string {
	dd := findInfoDD(doc, labels)
	if dd == nil {
		return ""
	}
	if link := scraperutil.CleanString(dd.Find("a").First().Text()); link != "" {
		return link
	}
	return scraperutil.CleanString(dd.Text())
}

func extractActresses(doc *goquery.Document) []models.ActressInfo {
	raw := extractInfoDD(doc, []string{"Model", "出演者", "女優"})
	if raw == "" {
		raw = scraperutil.CleanString(doc.Find("dl.info dd a[href*='actress'], dl.info dd a[href*='model']").First().Text())
	}
	names := scraperutil.DedupeCleanStrings(splitNames(raw))
	out := make([]models.ActressInfo, 0, len(names))
	for _, name := range names {
		if scraperutil.HasJapanese(name) {
			out = append(out, models.ActressInfo{JapaneseName: name})
		} else {
			out = append(out, models.ActressInfo{FirstName: name})
		}
	}
	return out
}

func extractGenres(doc *goquery.Document) []string {
	raw := extractInfoDD(doc, []string{"Play", "プレイ内容", "玩法內容", "ジャンル", "Genre"})
	combined := append(splitNames(raw), scraperutil.CollectTexts(doc.Selection, "dl.info a[href*='type=genre'], dl.info a[href*='genre']")...)
	return scraperutil.DedupeCleanStrings(combined)
}

func extractCoverURL(doc *goquery.Document, base string) string {
	return scraperutil.FirstResolvedURL(doc, base,
		scraperutil.AttrSelector{Selector: "a[href*='/jacket/']", Attr: "href"},
		scraperutil.AttrSelector{Selector: "img[src*='jacket']", Attr: "src"},
		scraperutil.AttrSelector{Selector: "video[poster]", Attr: "poster"},
		scraperutil.AttrSelector{Selector: "dl8-video[poster]", Attr: "poster"},
		scraperutil.AttrSelector{Selector: "[data-sample-player][data-poster]", Attr: "data-poster"},
		scraperutil.AttrSelector{Selector: "meta[property='og:image']", Attr: "content"},
	)
}

func extractScreenshotURLs(doc *goquery.Document, base string) []string {
	aURLs := scraperutil.CollectResolvedURLs(doc.Selection, base, "div.scap a[href], a[rel='cap'][href]", "href", nil)
	imgURLs := scraperutil.CollectResolvedURLs(doc.Selection, base, "img[src*='vcap'][src*='.jpg']", "src", nil)
	return scraperutil.DedupeStrings(append(aURLs, imgURLs...))
}

func extractTrailerURL(doc *goquery.Document, base string) string {
	return scraperutil.FirstResolvedURL(doc, base,
		scraperutil.AttrSelector{Selector: "video source[src$='.mp4']", Attr: "src"},
		scraperutil.AttrSelector{Selector: "source[src$='.mp4']", Attr: "src"},
		scraperutil.AttrSelector{Selector: "[data-sample-player][data-mp4-src]", Attr: "data-mp4-src"},
	)
}

func splitNames(raw string) []string {
	if raw == "" {
		return nil
	}
	return scraperutil.SplitDelimited(raw, func(r rune) bool {
		return r == ',' || r == '、' || r == '/' || r == '／' || r == '|' || unicode.IsSpace(r)
	})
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

func extractID(v string) string { return scraperutil.ExtractHyphenOrCompactID(v) }
