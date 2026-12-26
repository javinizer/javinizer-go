package fc2

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

const defaultBaseURL = "https://adult.contents.fc2.com"

var (
	articleURLRegex   = regexp.MustCompile(`(?i)contents\.fc2\.com/article/(\d{5,10})`)
	fc2IDRegex        = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])fc2[\s_-]*(?:ppv[\s_-]*)?(\d{5,10})(?:$|[^a-z0-9])`)
	ppvIDRegex        = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])ppv[\s_-]*(\d{5,10})(?:$|[^a-z0-9])`)
	digitsOnlyRegex   = regexp.MustCompile(`^\d{5,10}$`)
	idPrefixRegex     = regexp.MustCompile(`(?i)^fc2[\s_-]*(?:ppv[\s_-]*)?\d+\s*[-:：]?\s*`)
	runtimeClockRegex = regexp.MustCompile(`^(\d{1,2}):(\d{2})(?::(\d{2}))?$`)
	runtimeMinRegex   = regexp.MustCompile(`(\d{1,4})\s*(?:minutes|min|分)?`)
	releaseDateRegex  = regexp.MustCompile(`(\d{4})[/-](\d{1,2})[/-](\d{1,2})`)
	playerTagRegex    = regexp.MustCompile(`(?i)<FC2_VideoPlayer[^>]*>`)
	productIDRegex    = regexp.MustCompile(`(?i)商品ID\s*:\s*FC2\s*PPV\s*(\d{5,10})`)
)

type scraper struct {
	scraperutil.BaseScraper
}

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig) *scraper {
	return &scraper{
		BaseScraper: scraperutil.NewHTMLBaseScraper("FC2", defaultBaseURL, "ja,en-US;q=0.8,en;q=0.6", settings, globalProxy, globalFlareSolverr),
	}
}

func (s *scraper) Name() string { return "fc2" }

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.Settings, "fc2.com")
}

func (s *scraper) CanHandleURL(rawURL string) bool {
	return scraperutil.URLMatchesHost(rawURL, "fc2.com")
}

func (s *scraper) ExtractIDFromURL(urlStr string) (string, error) {
	if m := articleURLRegex.FindStringSubmatch(urlStr); len(m) > 1 {
		return canonicalFC2ID(m[1]), nil
	}
	return "", fmt.Errorf("failed to extract ID from FC2 URL")
}

func (s *scraper) ScrapeURL(ctx context.Context, rawURL string) (*models.ScraperResult, error) {
	if !s.CanHandleURL(rawURL) {
		return nil, models.NewScraperNotFoundError("FC2", "URL not handled by FC2 scraper")
	}

	articleID := extractArticleID(rawURL)
	if articleID == "" {
		return nil, models.NewScraperNotFoundError("FC2", "failed to extract article ID from URL")
	}

	doc, html, err := s.FetchDocument(ctx, rawURL, "FC2", false)
	if err != nil {
		return nil, err
	}
	if isFC2NotFoundPage(html) {
		return nil, models.NewScraperNotFoundError("FC2", "page not found")
	}

	articleID = resolveDetailArticleID(html, rawURL, articleID)
	result := parseIdentifiedDetailPage(doc, rawURL, articleID)
	result.TrailerURL = s.fetchTrailerURL(ctx, doc, articleID)
	return result, nil
}

func (s *scraper) ResolveSearchQuery(input string) (string, bool) {
	if articleID := extractArticleID(input); articleID != "" {
		return canonicalFC2ID(articleID), true
	}
	return "", false
}

func (s *scraper) GetURL(_ context.Context, id string) (string, error) {
	id, err := scraperutil.TrimMovieID(id)
	if err != nil {
		return "", err
	}
	articleID := extractArticleID(id)
	if articleID == "" {
		return "", models.NewScraperNotFoundError("FC2", fmt.Sprintf("movie %s does not match FC2 ID format", id))
	}
	return s.buildArticleURL(articleID), nil
}

func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.Enabled {
		return nil, fmt.Errorf("FC2 scraper is disabled")
	}

	expectedArticleID := extractArticleID(id)
	if expectedArticleID == "" {
		return nil, models.NewScraperNotFoundError("FC2", fmt.Sprintf("movie %s does not match FC2 ID format", id))
	}

	detailURL := s.buildArticleURL(expectedArticleID)
	doc, html, err := s.FetchDetailDocument(ctx, detailURL, "FC2", id, false)
	if err != nil {
		return nil, err
	}
	if isFC2NotFoundPage(html) {
		return nil, models.NewScraperNotFoundError("FC2", fmt.Sprintf("movie %s not found on FC2", id))
	}

	result := parseIdentifiedDetailPage(doc, detailURL, resolveDetailArticleID(html, detailURL, expectedArticleID))
	if actualArticleID := extractArticleID(result.ID); actualArticleID != "" && expectedArticleID != actualArticleID {
		return nil, models.NewScraperNotFoundError("FC2", fmt.Sprintf("movie %s not found on FC2", id))
	}
	result.TrailerURL = s.fetchTrailerURL(ctx, doc, expectedArticleID)

	return result, nil
}

// fetchTrailerURL looks up the MP4 behind the page's sample player; the page itself links only an
// HTML embed. FC2 signs the video URL, so it stops working after a while. The lookup is best effort:
// a failure must not discard the scraped metadata.
func (s *scraper) fetchTrailerURL(ctx context.Context, doc *goquery.Document, articleID string) string {
	if doc.Find("meta[property='og:video']").AttrOr("content", "") == "" || s.RateLimiter.Wait(ctx) != nil {
		return ""
	}
	var sample struct {
		Path string `json:"path"`
	}
	target := fmt.Sprintf("%s/api/v2/videos/%s/sample", s.BaseURL, articleID)
	resp, err := s.Client.R().SetContext(ctx).
		SetHeader("User-Agent", httpclient.ResolveMediaUserAgent(defaultBaseURL, "")).
		Get(target)
	if err == nil {
		err = json.Unmarshal(resp.Body(), &sample)
	}
	if err != nil {
		logging.Debugf("FC2: failed to look up sample video for %s: %v", articleID, err)
		return ""
	}
	if !scraperutil.IsHTTPURL(sample.Path) {
		return ""
	}
	return sample.Path
}

// ParseHTML parses an FC2 detail page from a goquery.Document and the original raw HTML string.
func ParseHTML(doc *goquery.Document, html, sourceURL string) *models.ScraperResult {
	return parseDetailPage(doc, html, sourceURL, "")
}

func parseDetailPage(doc *goquery.Document, html, sourceURL, fallbackArticleID string) *models.ScraperResult {
	articleID := resolveDetailArticleID(html, sourceURL, fallbackArticleID)
	if articleID == "" {
		return nil
	}
	return parseIdentifiedDetailPage(doc, sourceURL, articleID)
}

func resolveDetailArticleID(html, sourceURL, fallbackArticleID string) string {
	articleID := strings.TrimSpace(fallbackArticleID)
	if id := extractArticleID(sourceURL); id != "" {
		articleID = id
	}
	if id := extractProductIDFromHTML(html); id != "" {
		articleID = id
	}
	return articleID
}

func parseIdentifiedDetailPage(doc *goquery.Document, sourceURL, articleID string) *models.ScraperResult {
	id := canonicalFC2ID(articleID)
	result := &models.ScraperResult{
		Source:    "fc2",
		SourceURL: sourceURL,
		Language:  "ja",
		ID:        id,
		ContentID: id,
	}

	fullTitle := stripSiteSuffix(scraperutil.FirstValue(doc,
		scraperutil.AttrSelector{Selector: "meta[property='og:title']", Attr: "content"},
		scraperutil.AttrSelector{Selector: "title"},
	))
	result.Title = stripFC2IDPrefix(fullTitle)
	if result.Title == "" {
		result.Title = fullTitle
	}
	if result.Title == "" {
		result.Title = result.ID
	}
	result.OriginalTitle = result.Title

	// Sellers' embedded player tags arrive in the summary as escaped markup.
	result.Description = scraperutil.CleanString(playerTagRegex.ReplaceAllString(html.UnescapeString(stripFC2IDPrefix(scraperutil.FirstValue(doc,
		scraperutil.AttrSelector{Selector: "meta[property='og:description']", Attr: "content"},
		scraperutil.AttrSelector{Selector: "meta[name='description']", Attr: "content"},
	))), ""))
	result.ReleaseDate = parseReleaseDate(extractInfoValue(doc, "販売日"))
	result.Runtime = parseRuntime(scraperutil.CleanString(doc.Find(".items_article_MainitemThumb .items_article_info").First().Text()))
	result.Maker = scraperutil.CleanString(doc.Find(".items_article_headerInfo a[href*='/users/']").First().Text())
	result.Genres = extractTags(doc)

	coverURL := normalizeURL(doc.Find("meta[property='og:image']").AttrOr("content", ""), sourceURL)
	if coverURL == "" {
		coverURL = normalizeURL(doc.Find(".items_article_MainitemThumb img").First().AttrOr("src", ""), sourceURL)
	}
	result.CoverURL = coverURL
	result.PosterURL = coverURL
	result.ScreenshotURL = extractScreenshotURLs(doc, sourceURL)
	result.Rating = extractRating(doc)

	return result
}

func extractRating(doc *goquery.Document) *models.Rating {
	var rating *models.Rating
	doc.Find("script[type='application/ld+json']").EachWithBreak(func(_ int, script *goquery.Selection) bool {
		raw := strings.TrimSpace(script.Text())
		if raw == "" {
			return true
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			return true
		}
		agg, ok := payload["aggregateRating"].(map[string]any)
		if !ok {
			return true
		}
		score := toFloat64(agg["ratingValue"])
		votes := toInt(agg["reviewCount"])
		if score <= 0 && votes == 0 {
			return true
		}
		best := toFloat64(agg["bestRating"])
		if best <= 0 {
			best = 5 // schema.org default
		}
		rating = &models.Rating{Score: score * 10 / best, Votes: votes}
		return false
	})
	return rating
}

func toFloat64(v any) float64 { return scraperutil.AnyToFloat64(v) }

func toInt(v any) int { return scraperutil.AnyToInt(v) }

func extractInfoValue(doc *goquery.Document, label string) string {
	label = strings.TrimSpace(label)
	if label == "" {
		return ""
	}
	var value string
	doc.Find(".items_article_softDevice p").EachWithBreak(func(_ int, p *goquery.Selection) bool {
		text := scraperutil.CleanString(p.Text())
		if !strings.Contains(text, label) {
			return true
		}
		if _, after, ok := strings.Cut(text, ":"); ok {
			value = scraperutil.CleanString(after)
		} else if _, after, ok := strings.Cut(text, "："); ok {
			value = scraperutil.CleanString(after)
		}
		if value == "" {
			value = text
		}
		return false
	})
	return value
}

func extractTags(doc *goquery.Document) []string {
	return scraperutil.CollectTexts(doc.Selection, ".items_article_TagArea a.tagTag")
}

func extractScreenshotURLs(doc *goquery.Document, sourceURL string) []string {
	seen := map[string]bool{}
	urls := make([]string, 0)
	doc.Find(".items_article_SampleImagesArea a[href], .items_article_SampleImages a[href]").Each(func(_ int, a *goquery.Selection) {
		if href := normalizeURL(a.AttrOr("href", ""), sourceURL); href != "" && !seen[href] {
			seen[href] = true
			urls = append(urls, href)
		}
	})
	return urls
}

func parseReleaseDate(raw string) *time.Time {
	matches := releaseDateRegex.FindStringSubmatch(strings.TrimSpace(raw))
	if len(matches) != 4 {
		return nil
	}
	year, _ := strconv.Atoi(matches[1])
	month, _ := strconv.Atoi(matches[2])
	day, _ := strconv.Atoi(matches[3])
	if year > 0 && month >= 1 && month <= 12 && day >= 1 && day <= 31 {
		t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
		return &t
	}
	return nil
}

func parseRuntime(raw string) int {
	raw = scraperutil.CleanString(raw)
	if raw == "" {
		return 0
	}
	if runtimeClockRegex.MatchString(raw) {
		if total, ok := scraperutil.ParseClockMinutes(raw, true, true); ok {
			return total
		}
	}
	if m := runtimeMinRegex.FindStringSubmatch(raw); len(m) > 1 {
		minutes, _ := strconv.Atoi(m[1])
		return minutes
	}
	return 0
}

func isFC2NotFoundPage(html string) bool {
	content := strings.ToLower(html)
	return scraperutil.ContainsAny(content, "お探しの商品が見つかりませんでした", "this page may have been deleted")
}

func extractArticleID(input string) string {
	input = strings.TrimSpace(input)
	if input == "" {
		return ""
	}
	if id := scraperutil.FirstRegexGroup(input, articleURLRegex, fc2IDRegex, ppvIDRegex); id != "" {
		return id
	}
	if digitsOnlyRegex.MatchString(input) {
		return input
	}
	return ""
}

func extractProductIDFromHTML(html string) string {
	return scraperutil.FirstRegexGroup(html, productIDRegex)
}

func canonicalFC2ID(articleID string) string {
	return "FC2-PPV-" + strings.TrimSpace(articleID)
}

func stripFC2IDPrefix(value string) string {
	return strings.TrimSpace(idPrefixRegex.ReplaceAllString(strings.TrimSpace(value), ""))
}

func stripSiteSuffix(title string) string {
	title = scraperutil.CleanString(title)
	for _, sep := range []string{"|", "｜"} {
		if idx := strings.LastIndex(title, sep); idx > 0 {
			if strings.Contains(strings.ToLower(strings.TrimSpace(title[idx+len(sep):])), "fc2") {
				return scraperutil.CleanString(title[:idx])
			}
		}
	}
	return title
}

func normalizeURL(raw, sourceURL string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "//") {
		return "https:" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if parsed.IsAbs() {
		return parsed.String()
	}
	base, err := url.Parse(sourceURL)
	if err != nil {
		return ""
	}
	return base.ResolveReference(parsed).String()
}

func (s *scraper) buildArticleURL(articleID string) string {
	return fmt.Sprintf("%s/article/%s/", s.BaseURL, strings.TrimSpace(articleID))
}
