package caribbeancom

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

const defaultBaseURL = "https://www.caribbeancom.com"

var (
	movieIDTokenRegex  = regexp.MustCompile(`(?i)(?:^|[^0-9])(\d{6})[-_](\d{2,3})(?:[^0-9]|$)`)
	movieIDFromPageRe  = regexp.MustCompile(`(?i)/moviepages/(\d{6}[-_]\d{3})/`)
	otherStudioRegex   = regexp.MustCompile(`(?i)1pon|10mu|paco|caribpr|muramura`)
	movieIDFromJSONRe  = regexp.MustCompile(`(?i)"movie_id"\s*:\s*"(\d{6}-\d{3})"`)
	movieNullJSONRe    = regexp.MustCompile(`(?i)var\s+Movie\s*=\s*null`)
	trailerURLJSONRe   = regexp.MustCompile(`(?i)"sample_flash_url"\s*:\s*"([^"]+)"`)
	trailerURLAssignRe = regexp.MustCompile(`(?i)sample_flash_url\s*=\s*['"]([^'"]+)['"]`)
	coverImagePathRe   = regexp.MustCompile(`(?i)(/moviepages/\d{6}-\d{3}/images/l(?:_l)?\.jpg)`)
	runtimeISORegex    = regexp.MustCompile(`(?i)T(?:(\d{1,2})H)?(?:(\d{1,2})M)?(?:(\d{1,2})S)?`)
	runtimeMinuteRegex = regexp.MustCompile(`(?i)(\d{1,3})\s*(?:min|minutes|分)`)
	dateYMDRegex       = regexp.MustCompile(`(\d{4}[/-]\d{1,2}[/-]\d{1,2}|\d{1,2}[/-]\d{1,2}[/-]\d{4})`)
)

type scraper struct {
	scraperutil.BaseScraper
	language string
}

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig) *scraper {
	return &scraper{
		BaseScraper: scraperutil.NewHTMLBaseScraper("Caribbeancom", defaultBaseURL, "ja,en-US;q=0.8,en;q=0.6", settings, globalProxy, globalFlareSolverr),
		language:    normalizeLanguage(settings.Language),
	}
}

func (s *scraper) Name() string { return "caribbeancom" }

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.Settings, "caribbeancom.com")
}

func (s *scraper) CanHandleURL(rawURL string) bool {
	return scraperutil.URLMatchesHost(rawURL, "caribbeancom.com")
}

func (s *scraper) ExtractIDFromURL(urlStr string) (string, error) {
	if m := movieIDFromPageRe.FindStringSubmatch(urlStr); len(m) > 1 {
		return normalizeMovieID(m[1]), nil
	}
	return "", fmt.Errorf("failed to extract ID from Caribbeancom URL")
}

func (s *scraper) ScrapeURL(ctx context.Context, rawURL string) (*models.ScraperResult, error) {
	if !s.CanHandleURL(rawURL) {
		return nil, models.NewScraperNotFoundError("Caribbeancom", "URL not handled by Caribbeancom scraper")
	}

	id, err := s.ExtractIDFromURL(rawURL)
	if err != nil {
		return nil, fmt.Errorf("failed to extract ID from URL: %w", err)
	}

	detailURL := s.applyLanguage(rawURL)
	doc, html, err := s.FetchDocument(ctx, detailURL, "Caribbeancom", true)
	if err != nil {
		return nil, err
	}

	if !isMovieDetailPage(doc, html) {
		return nil, models.NewScraperNotFoundError("Caribbeancom", fmt.Sprintf("movie %s not found on Caribbeancom", id))
	}

	return parseDetailPage(doc, html, detailURL, id, s.language), nil
}

func (s *scraper) ResolveSearchQuery(input string) (string, bool) {
	input = strings.TrimSpace(strings.ToLower(input))
	if input == "" {
		return "", false
	}

	if m := movieIDFromPageRe.FindStringSubmatch(input); len(m) > 1 {
		return normalizeMovieID(m[1]), true
	}
	if otherStudioRegex.MatchString(input) {
		return "", false
	}
	if m := movieIDTokenRegex.FindStringSubmatch(input); len(m) == 3 {
		return normalizeMovieID(m[1] + "-" + m[2]), true
	}
	return "", false
}

func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	id, err := scraperutil.TrimMovieID(id)
	if err != nil {
		return "", err
	}
	if scraperutil.IsHTTPURL(id) {
		return s.applyLanguage(id), nil
	}

	if normalized, ok := s.ResolveSearchQuery(id); ok {
		return s.buildMoviePageURL(normalized), nil
	}

	return "", models.NewScraperNotFoundError(
		"Caribbeancom",
		fmt.Sprintf("movie %s does not match Caribbeancom ID format", id),
	)
}

func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.Enabled {
		return nil, fmt.Errorf("caribbeancom scraper is disabled")
	}

	detailURL, err := s.GetURL(ctx, id)
	if err != nil {
		return nil, err
	}

	doc, html, err := s.FetchDetailDocument(ctx, detailURL, "Caribbeancom", id, true)
	if err != nil {
		return nil, err
	}

	if !isMovieDetailPage(doc, html) {
		return nil, models.NewScraperNotFoundError("Caribbeancom", fmt.Sprintf("movie %s not found on Caribbeancom", id))
	}

	return parseDetailPage(doc, html, detailURL, id, s.language), nil
}

func isMovieDetailPage(doc *goquery.Document, html string) bool {
	if doc.Find(".error404-wrap, .error404-content").Length() > 0 || movieNullJSONRe.MatchString(html) {
		return false
	}
	if movieIDFromJSONRe.MatchString(html) {
		return true
	}
	return doc.Find("#moviepages, .movie-info, h1[itemprop='name']").Length() > 0
}

// ParseHTML parses a Caribbeancom detail page from a goquery.Document and the original raw HTML string.
func ParseHTML(doc *goquery.Document, html, sourceURL, language string) *models.ScraperResult {
	return parseDetailPage(doc, html, sourceURL, "", language)
}

func parseDetailPage(doc *goquery.Document, html, sourceURL, fallbackID, language string) *models.ScraperResult {
	result := &models.ScraperResult{
		Source:           "caribbeancom",
		SourceURL:        sourceURL,
		Language:         language,
		ShouldCropPoster: true,
	}

	resolvedID := extractMovieID(html, sourceURL, fallbackID)
	result.ID = strings.ToUpper(normalizeMovieID(resolvedID))
	result.ContentID = result.ID

	title := stripSiteSuffix(scraperutil.FirstValue(doc,
		scraperutil.AttrSelector{Selector: "h1[itemprop='name']"},
		scraperutil.AttrSelector{Selector: "meta[property='og:title']", Attr: "content"},
		scraperutil.AttrSelector{Selector: "title"},
	))
	result.Title = title
	result.OriginalTitle = title

	result.Description = scraperutil.FirstValue(doc,
		scraperutil.AttrSelector{Selector: "p[itemprop='description']"},
		scraperutil.AttrSelector{Selector: "meta[name='description']", Attr: "content"},
	)

	runtimeRaw := extractSpecValue(doc, []string{"再生時間", "Duration", "Runtime", "Length"})
	if runtimeRaw == "" {
		runtimeRaw = scraperutil.CleanString(doc.Find("span[itemprop='duration']").First().AttrOr("content", ""))
	}
	result.Runtime = parseRuntime(runtimeRaw)

	releaseRaw := extractSpecValue(doc, []string{"配信日", "公開日", "Release Date", "Date"})
	if t := parseReleaseDate(releaseRaw); t != nil {
		result.ReleaseDate = t
	} else {
		result.ReleaseDate = parseReleaseDateFromID(result.ID)
	}

	result.Actresses = extractActresses(doc)
	result.Genres = extractGenres(doc)
	result.Rating = extractRating(doc)

	coverURL := extractCoverURL(doc, html, sourceURL, result.ID)
	result.CoverURL = coverURL
	result.PosterURL = coverURL
	result.ScreenshotURL = extractScreenshots(doc, sourceURL)
	result.TrailerURL = extractTrailerURL(html, sourceURL)
	scraperutil.EnsureTitle(result)

	return result
}

func extractMovieID(html, sourceURL, fallbackID string) string {
	if m := movieIDFromJSONRe.FindStringSubmatch(html); len(m) > 1 {
		return normalizeMovieID(m[1])
	}
	if m := movieIDFromPageRe.FindStringSubmatch(sourceURL); len(m) > 1 {
		return normalizeMovieID(m[1])
	}
	if m := movieIDTokenRegex.FindStringSubmatch(fallbackID); len(m) == 3 {
		return normalizeMovieID(m[1] + "-" + m[2])
	}
	return strings.TrimSpace(strings.ToUpper(strings.ReplaceAll(fallbackID, "_", "-")))
}

func extractSpecValue(doc *goquery.Document, labels []string) string {
	var value string
	doc.Find("li.movie-spec, li.movie-detail__spec").EachWithBreak(func(_ int, li *goquery.Selection) bool {
		if !scraperutil.LabelContainsAny(li.Find("span.spec-title").First().Text(), labels...) {
			return true
		}
		value = scraperutil.CleanString(li.Find("span.spec-content").First().Text())
		if value == "" {
			value = scraperutil.CleanString(li.Text())
		}
		return false
	})
	return value
}

func collectSpecTexts(root *goquery.Selection, labelKeys []string, itemSelector string) []string {
	seen := map[string]bool{}
	out := make([]string, 0)
	root.Find("li.movie-spec, li.movie-detail__spec").Each(func(_ int, li *goquery.Selection) {
		if !scraperutil.LabelContainsAny(li.Find("span.spec-title").First().Text(), labelKeys...) {
			return
		}
		li.Find(itemSelector).Each(func(_ int, n *goquery.Selection) {
			if v := scraperutil.CleanString(n.Text()); v != "" && !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		})
	})
	return out
}

func extractActresses(doc *goquery.Document) []models.ActressInfo {
	names := collectSpecTexts(selectMovieInfoRoot(doc), []string{"出演", "starring"}, "a[itemprop='actor'] span[itemprop='name'], a.spec__tag span[itemprop='name'], a.spec-item, a.spec__tag, a")
	out := make([]models.ActressInfo, 0, len(names))
	for _, name := range names {
		out = append(out, models.ActressInfo{JapaneseName: name})
	}
	return out
}

func selectMovieInfoRoot(doc *goquery.Document) *goquery.Selection {
	for _, selector := range []string{"#moviepages .movie-info.section", "#moviepages .movie-info", ".movie-info.section", ".movie-info"} {
		if sel := doc.Find(selector).First(); sel.Length() > 0 {
			return sel
		}
	}
	return doc.Selection
}

// extractRating converts the page's one to five stars to the shared ten-point scale.
func extractRating(doc *goquery.Document) *models.Rating {
	stars := strings.Count(selectMovieInfoRoot(doc).Find(".meta-rating").First().Text(), "★")
	if stars == 0 {
		return nil
	}
	return &models.Rating{Score: float64(stars * 2)}
}

func extractGenres(doc *goquery.Document) []string {
	return collectSpecTexts(doc.Selection, []string{"タグ", "tags"}, "a")
}

func extractCoverURL(doc *goquery.Document, html, sourceURL, movieID string) string {
	if og := scraperutil.CleanString(doc.Find("meta[property='og:image']").AttrOr("content", "")); og != "" {
		return scraperutil.ResolveURL(sourceURL, og)
	}
	if m := coverImagePathRe.FindStringSubmatch(html); len(m) > 1 {
		return scraperutil.ResolveURL(sourceURL, m[1])
	}
	if movieID != "" {
		return scraperutil.ResolveURL(sourceURL, "/moviepages/"+strings.ToLower(movieID)+"/images/l_l.jpg")
	}
	return ""
}

func extractScreenshots(doc *goquery.Document, sourceURL string) []string {
	seen := map[string]bool{}
	out := make([]string, 0)
	doc.Find("a.fancy-gallery, a.gallery-item, a.gallery-image-wrap").Each(func(_ int, a *goquery.Selection) {
		href := scraperutil.CleanString(a.AttrOr("href", ""))
		isSample := strings.TrimSpace(a.AttrOr("data-is_sample", ""))
		if href == "" || (isSample != "" && isSample != "1") {
			return
		}
		if full := scraperutil.ResolveURL(sourceURL, href); full != "" && !seen[full] {
			seen[full] = true
			out = append(out, full)
		}
	})
	return out
}

func extractTrailerURL(html, sourceURL string) string {
	candidate := scraperutil.FirstRegexGroup(html, trailerURLJSONRe, trailerURLAssignRe)
	if candidate == "" {
		return ""
	}
	candidate = strings.NewReplacer(`\/`, `/`, `\u0026`, "&").Replace(candidate)
	return scraperutil.ResolveURL(sourceURL, candidate)
}

func parseRuntime(raw string) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if m := runtimeISORegex.FindStringSubmatch(raw); len(m) == 4 {
		total := atoiSafe(m[1])*60 + atoiSafe(m[2])
		if atoiSafe(m[3]) >= 30 {
			total++
		}
		if total > 0 {
			return total
		}
	}
	if total, ok := scraperutil.ParseClockMinutes(raw, false, true); ok && total > 0 {
		return total
	}
	if m := runtimeMinuteRegex.FindStringSubmatch(raw); len(m) > 1 {
		return atoiSafe(m[1])
	}
	return atoiSafe(raw)
}

func parseReleaseDate(raw string) *time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if m := dateYMDRegex.FindStringSubmatch(raw); len(m) > 1 {
		raw = m[1]
	}
	raw = strings.ReplaceAll(raw, "/", "-")
	if t := scraperutil.ParseDate(raw); t != nil {
		return t
	}
	if t, err := time.Parse("2006-1-2", raw); err == nil {
		return &t
	}
	return nil
}

func parseReleaseDateFromID(id string) *time.Time {
	m := movieIDTokenRegex.FindStringSubmatch(normalizeMovieID(id))
	if len(m) != 3 {
		return nil
	}
	dateToken := m[1]
	month, day, year := atoiSafe(dateToken[0:2]), atoiSafe(dateToken[2:4]), 2000+atoiSafe(dateToken[4:6])
	if month < 1 || month > 12 || day < 1 || day > 31 {
		return nil
	}
	t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	if t.Year() != year || int(t.Month()) != month || t.Day() != day {
		return nil
	}
	return &t
}

func atoiSafe(v string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(v))
	return n
}

func normalizeMovieID(v string) string {
	v = strings.TrimSpace(strings.ToLower(v))
	if m := movieIDTokenRegex.FindStringSubmatch(v); len(m) == 3 {
		suffix := m[2]
		if len(suffix) == 2 {
			suffix = "0" + suffix
		}
		return m[1] + "-" + suffix
	}
	return strings.ReplaceAll(v, "_", "-")
}

func stripSiteSuffix(v string) string {
	v = scraperutil.CleanString(v)
	for _, suffix := range []string{"| 無修正アダルト動画 カリビアンコム", "| Caribbeancom"} {
		if idx := strings.Index(v, suffix); idx >= 0 {
			v = strings.TrimSpace(v[:idx])
		}
	}
	return strings.TrimSpace(v)
}

func normalizeLanguage(v string) string {
	if strings.ToLower(strings.TrimSpace(v)) == "en" {
		return "en"
	}
	return "ja"
}

func (s *scraper) buildMoviePageURL(movieID string) string {
	rawURL := strings.TrimRight(s.BaseURL, "/") + "/moviepages/" + normalizeMovieID(movieID) + "/index.html"
	return s.applyLanguage(rawURL)
}

func (s *scraper) applyLanguage(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" || !scraperutil.MatchesHostSuffix(u.Hostname(), "caribbeancom.com") {
		return rawURL
	}

	host := "www.caribbeancom.com"
	if s.language == "en" {
		host = "en.caribbeancom.com"
		if !strings.HasPrefix(u.Path, "/eng/") && strings.HasPrefix(u.Path, "/moviepages/") {
			u.Path = "/eng" + u.Path
		}
	} else {
		u.Path = strings.TrimPrefix(u.Path, "/eng")
		if u.Path == "" {
			u.Path = "/"
		}
	}

	if port := u.Port(); port != "" {
		u.Host = host + ":" + port
	} else {
		u.Host = host
	}
	return u.String()
}
