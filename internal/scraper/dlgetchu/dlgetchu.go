package dlgetchu

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

const defaultBaseURL = "http://dl.getchu.com"

var (
	itemIDRegex             = regexp.MustCompile(`(?i)(?:作品ID[:：]\s*|id=|/item)(\d{4,})|^(\d{4,})$`)
	descriptionRegex        = regexp.MustCompile(`(?is)作品内容</td>(.*?)</td>`)
	releaseDateRegex        = regexp.MustCompile(`(\d{4}/\d{2}/\d{2})`)
	labeledRuntimeRegex     = regexp.MustCompile(`(?:収録|再生)時間\s*】?\s*[:：]?\s*約?\s*(?:([0-9０-９]{1,3})\s*分|(\d{1,2}(?::\d{2}){1,2}))`)
	runtimeRegex            = regexp.MustCompile(`([０-９\s]{1,3})分`)
	makerRegex              = regexp.MustCompile(`(?is)dojin_circle_detail\.php\?id=\d+[^>]*>([^<]+)</a>`)
	genreRegex              = regexp.MustCompile(`(?is)genre_id=\d+[^>]*>([^<]+)</a>`)
	coverRegex              = regexp.MustCompile(`(?i)(/data/item_img/[^\"']+/\d+top\.jpg)`)
	screenshotRegex         = regexp.MustCompile(`(?i)"(/data/item_img/[^\"']+\.(?:jpg|jpeg|webp))"\s+class="highslide"`)
	titleTokenRegex         = regexp.MustCompile(`[A-Za-z0-9]+(?:[-_][A-Za-z0-9]+)*`)
	fullWidthDigitsReplacer = strings.NewReplacer(
		"０", "0", "１", "1", "２", "2", "３", "3", "４", "4",
		"５", "5", "６", "6", "７", "7", "８", "8", "９", "9",
	)
)

type scraper struct {
	scraperutil.BaseScraper
}

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig) *scraper {
	return &scraper{
		BaseScraper: scraperutil.NewHTMLBaseScraper("DLgetchu", defaultBaseURL, "ja,en-US;q=0.8,en;q=0.6", settings, globalProxy, globalFlareSolverr),
	}
}

func (s *scraper) Name() string { return "dlgetchu" }

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.Settings, "dl.getchu.com", "getchu.com")
}

func (s *scraper) CanHandleURL(rawURL string) bool {
	return scraperutil.URLMatchesHost(rawURL, "dl.getchu.com", "getchu.com")
}

func (s *scraper) ExtractIDFromURL(urlStr string) (string, error) {
	if id := extractNumericID(urlStr); id != "" {
		return id, nil
	}
	u, err := url.Parse(urlStr)
	if err != nil {
		return "", fmt.Errorf("failed to parse URL: %w", err)
	}
	if strings.Contains(u.Path, "/i/item") {
		if path := strings.TrimSuffix(strings.TrimPrefix(u.Path, "/i/item"), "/"); path != "" {
			return path, nil
		}
	}
	return "", fmt.Errorf("failed to extract ID from DLgetchu URL")
}

func (s *scraper) ScrapeURL(ctx context.Context, rawURL string) (*models.ScraperResult, error) {
	if !s.CanHandleURL(rawURL) {
		return nil, models.NewScraperNotFoundError("DLgetchu", "URL not handled by DLgetchu scraper")
	}

	id, _ := s.ExtractIDFromURL(rawURL)
	doc, html, err := s.FetchDocument(ctx, rawURL, "DLgetchu", true)
	if err != nil {
		return nil, err
	}

	return parseDetailPage(doc, html, rawURL, id), nil
}

func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	id, err := scraperutil.TrimMovieID(id)
	if err != nil {
		return "", err
	}
	if scraperutil.IsHTTPURL(id) {
		return id, nil
	}

	var lastErr error
	if numericID := extractNumericID(id); numericID != "" {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		candidate := fmt.Sprintf("%s/i/item%s", s.BaseURL, numericID)
		_, status, err := scraperutil.FetchHTML(ctx, s.RateLimiter, s.Client, candidate, "DLgetchu", true)
		if err == nil && status == http.StatusOK {
			return candidate, nil
		}
		abort, probeErr := scraperutil.ClassifyProbeError(ctx, "DLgetchu", status, err)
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
	searchURL := fmt.Sprintf("%s/search/search_list.php?search_keyword=%s&action=search", s.BaseURL, url.QueryEscape(id))
	html, status, err := scraperutil.FetchHTML(ctx, s.RateLimiter, s.Client, searchURL, "DLgetchu", true)
	if err != nil || status != http.StatusOK {
		if _, probeErr := scraperutil.ClassifyProbeError(ctx, "DLgetchu", status, err); probeErr != nil {
			return "", probeErr
		}
		if lastErr != nil {
			return "", lastErr
		}
	} else {
		doc, err := scraperutil.ParseHTMLDocument(html, "failed to parse DLgetchu search page")
		if err != nil {
			return "", err
		}
		if itemID, ok := pickSearchResult(doc, id); ok {
			return fmt.Sprintf("%s/i/item%s", s.BaseURL, itemID), nil
		}
	}

	return "", models.NewScraperNotFoundError(
		"DLgetchu",
		fmt.Sprintf("movie %s not found on DLgetchu (this scraper may require a direct DLgetchu URL)", id),
	)
}

func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.Enabled {
		return nil, fmt.Errorf("DLgetchu scraper is disabled")
	}

	detailURL, err := s.GetURL(ctx, id)
	if err != nil {
		return nil, err
	}

	doc, html, err := s.FetchDetailDocument(ctx, detailURL, "DLgetchu", "", true)
	if err != nil {
		return nil, err
	}

	return parseDetailPage(doc, html, detailURL, id), nil
}

// ParseHTML parses a DL.Getchu detail page from a goquery.Document and the original raw HTML string.
func ParseHTML(doc *goquery.Document, html, sourceURL string) *models.ScraperResult {
	return parseDetailPage(doc, html, sourceURL, "")
}

func parseDetailPage(doc *goquery.Document, html, sourceURL, fallbackID string) *models.ScraperResult {
	result := &models.ScraperResult{
		Source:           "dlgetchu",
		SourceURL:        sourceURL,
		Language:         "ja",
		ShouldCropPoster: true,
	}

	for _, candidate := range []string{extractNumericID(html), extractNumericID(sourceURL), extractNumericID(fallbackID), strings.TrimSpace(fallbackID)} {
		if candidate != "" {
			result.ID = candidate
			break
		}
	}
	result.ContentID = result.ID

	title := scraperutil.FirstValue(doc,
		scraperutil.AttrSelector{Selector: "meta[property='og:title']", Attr: "content"},
		scraperutil.AttrSelector{Selector: "title"},
	)
	result.Title = title
	result.OriginalTitle = title

	if m := releaseDateRegex.FindStringSubmatch(html); len(m) > 1 {
		result.ReleaseDate = scraperutil.ParseDate(m[1])
	}

	result.Runtime = parseRuntime(html)

	if m := descriptionRegex.FindStringSubmatch(html); len(m) > 1 {
		result.Description = scraperutil.CleanString(scraperutil.StripTags(m[1]))
	}
	if result.Description == "" {
		result.Description = scraperutil.CleanString(doc.Find("meta[name='description']").AttrOr("content", ""))
	}

	if m := makerRegex.FindStringSubmatch(html); len(m) > 1 {
		result.Maker = scraperutil.CleanString(scraperutil.StripTags(m[1]))
	}

	result.Genres = extractGenres(html)
	if m := coverRegex.FindStringSubmatch(html); len(m) > 1 {
		result.CoverURL = scraperutil.ResolveURL(sourceURL, m[1])
	}
	result.PosterURL = result.CoverURL
	result.ScreenshotURL = extractScreenshots(html, sourceURL)
	scraperutil.EnsureTitle(result)

	return result
}

func extractGenres(html string) []string {
	return scraperutil.CollectRegexGroups(genreRegex, html, func(s string) string {
		return scraperutil.CleanString(scraperutil.StripTags(s))
	})
}

func extractScreenshots(html, base string) []string {
	return scraperutil.CollectRegexGroups(screenshotRegex, html, func(s string) string {
		return scraperutil.ResolveURL(base, s)
	})
}

// pickSearchResult returns the item that best names id. Every item is a separate work, so a tie is not a match.
func pickSearchResult(doc *goquery.Document, id string) (string, bool) {
	grades := make(map[string]scraperutil.MovieIDMatch)
	doc.Find("td.waku_title_pro").FilterFunction(func(_ int, title *goquery.Selection) bool {
		return strings.Contains(title.Text(), "検索結果")
	}).Closest("table").Find("td.waku_main a[href*='/i/item']").Each(func(_ int, a *goquery.Selection) {
		itemID := extractNumericID(a.AttrOr("href", ""))
		if itemID == "" {
			return
		}
		for _, name := range append(titleTokenRegex.FindAllString(a.Text(), -1), itemID) {
			grades[itemID] = max(grades[itemID], scraperutil.MatchMovieID(name, id))
		}
	})
	best, picked := scraperutil.MovieIDPrefixMissing-1, ""
	for itemID, grade := range grades {
		switch {
		case grade > best:
			best, picked = grade, itemID
		case grade == best:
			picked = ""
		}
	}
	return picked, picked != ""
}

func extractNumericID(v string) string {
	if m := itemIDRegex.FindStringSubmatch(v); len(m) > 2 {
		if m[1] != "" {
			return strings.TrimSpace(m[1])
		}
		return strings.TrimSpace(m[2])
	}
	return ""
}

// parseRuntime prefers the uploader's labeled runtime, which is written as minutes or as a clock.
// Without a label only full-width minutes count, because plots mention unrelated durations.
func parseRuntime(html string) int {
	m := labeledRuntimeRegex.FindStringSubmatch(html)
	if m == nil {
		m = runtimeRegex.FindStringSubmatch(html)
	}
	if len(m) == 0 {
		return 0
	}
	if m[1] == "" {
		minutes, _ := scraperutil.ParseClockMinutes(m[2], true, true)
		return minutes
	}
	minutes, _ := strconv.Atoi(strings.ReplaceAll(fullWidthDigitsReplacer.Replace(strings.TrimSpace(m[1])), " ", ""))
	return minutes
}
