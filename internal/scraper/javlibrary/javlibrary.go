package javlibrary

import (
	"context"
	"fmt"
	htmltext "html"
	"math"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

var (
	supportedLanguages = []string{"en", "ja", "cn", "tw"}
	videoReviewOpenRe  = regexp.MustCompile(`(?i)<div\b[^>]*\s+id=(?:["']video_review["'][^>]*>|video_review(?:\s[^>]*>|>))`)
	divTagRe           = regexp.MustCompile(`(?i)<(/?)div\b[^>]*>`)
	scoreSpanRe        = regexp.MustCompile(`(?is)<span\b[^>]*\s+class=(?:["'](?:[^"']*\s)?score(?:\s[^"']*)?["'][^>]*>|score(?:\s[^>]*>|>))([^<]*)</span>`)
)

type scraper struct {
	scraperutil.BaseScraper
	flaresolverr *httpclient.FlareSolverr
	language     string
	cookies      scraperutil.CookieStore
}

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig) *scraper {
	result := httpclient.InitScraperClient(settings, globalProxy, globalFlareSolverr,
		httpclient.WithFlareSolverr(),
		httpclient.WithHeaders(httpclient.StandardHTMLHeaders()),
		httpclient.WithHeaders(httpclient.UserAgentHeader(settings.UserAgent)),
	)

	language := settings.Language
	if language == "" {
		language = "en"
	}
	if !isValidLanguage(language) {
		logging.Warnf("JavLibrary: unsupported language %q, falling back to 'en' (supported: %v)", language, supportedLanguages)
		language = "en"
	}

	base := scraperutil.NewBaseScraper("JavLibrary", "http://www.javlibrary.com", settings, result)
	base.Settings = settings.Clone()
	return &scraper{
		BaseScraper:  base,
		flaresolverr: result.FlareSolverr,
		language:     language,
	}
}

func (s *scraper) Name() string { return "javlibrary" }

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.Settings, "javlibrary.com", "c.impact.jp")
}

func (s *scraper) Close() error {
	if s.flaresolverr != nil {
		return s.flaresolverr.Close()
	}
	return nil
}

func (s *scraper) CanHandleURL(rawURL string) bool {
	return scraperutil.URLMatchesHost(rawURL, "javlibrary.com")
}

func (s *scraper) ExtractIDFromURL(urlStr string) (string, error) {
	u, err := url.Parse(urlStr)
	if err != nil {
		return "", fmt.Errorf("failed to parse URL: %w", err)
	}
	query := u.Query()
	if v := query.Get("v"); v != "" {
		return v, nil
	}
	if keyword := query.Get("keyword"); keyword != "" {
		return strings.ToUpper(keyword), nil
	}
	path := strings.Trim(u.Path, "/")
	parts := strings.Split(path, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		seg := parts[i]
		if seg == "" {
			continue
		}
		if hasHTMLExt(seg) {
			return pageIDFromURL(urlStr), nil
		}
		if ext := filepath.Ext(seg); ext != "" {
			seg = strings.TrimSuffix(seg, ext)
		}
		if len(seg) > 4 {
			return seg, nil
		}
	}
	return "", fmt.Errorf("failed to extract ID from URL")
}

func hasHTMLExt(p string) bool {
	lower := strings.ToLower(strings.TrimRight(p, "/"))
	return strings.HasSuffix(lower, ".html") || strings.HasSuffix(lower, ".htm")
}

func isDirectPageURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	return u.Query().Get("v") != "" || hasHTMLExt(u.Path)
}

func redactPageURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	u.User = nil
	u.Fragment = ""
	q := u.Query()
	for k := range q {
		if k != "v" {
			q.Del(k)
		}
	}
	if len(q) > 0 {
		u.RawQuery = q.Encode()
	} else {
		u.RawQuery = ""
	}
	return u.String()
}

func languageFromURL(rawURL string, fallback string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fallback
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) > 0 && isValidLanguage(parts[0]) {
		return parts[0]
	}
	return fallback
}

func pageIDFromURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	if v := u.Query().Get("v"); v != "" {
		return v
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := len(parts) - 1; i >= 0; i-- {
		seg := parts[i]
		if seg == "" {
			continue
		}
		if ext := filepath.Ext(seg); ext != "" {
			seg = strings.TrimSuffix(seg, ext)
		}
		if seg != "" {
			return seg
		}
	}
	return ""
}

func (s *scraper) ScrapeURL(ctx context.Context, rawURL string) (*models.ScraperResult, error) {
	if !s.CanHandleURL(rawURL) {
		return nil, models.NewScraperNotFoundError("JavLibrary", "URL not handled by JavLibrary scraper")
	}

	if !isDirectPageURL(rawURL) {
		return nil, models.NewScraperNotFoundError("JavLibrary", "URL is not a direct page; use search instead")
	}

	resultLanguage := languageFromURL(rawURL, s.language)

	html, err := s.fetchPageCtx(ctx, rawURL)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch JavLibrary page: %w", err)
	}

	if strings.Contains(html, `id="video_info"`) {
		movieID := pageIDFromURL(rawURL)
		return s.parseDetailPage(html, movieID, redactPageURL(rawURL), resultLanguage)
	}

	return nil, models.NewScraperNotFoundError("JavLibrary", "page does not contain video info")
}

func (s *scraper) GetURL(_ context.Context, id string) (string, error) {
	return s.keywordSearchURL(id), nil
}

func (s *scraper) keywordSearchURL(id string) string {
	return fmt.Sprintf("%s/%s/vl_searchbyid.php?keyword=%s", s.BaseURL, s.language, url.QueryEscape(id))
}

func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.Enabled {
		return nil, fmt.Errorf("JavLibrary scraper is disabled")
	}

	if s.CanHandleURL(id) && isDirectPageURL(id) {
		pageID := pageIDFromURL(id)
		html, err := s.fetchPageCtx(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch JavLibrary page: %w", err)
		}
		if !strings.Contains(html, `id="video_info"`) {
			return nil, models.NewScraperNotFoundError("JavLibrary", "page does not contain video info")
		}
		return s.parseDetailPage(html, pageID, redactPageURL(id), languageFromURL(id, s.language))
	}

	searchURL := s.keywordSearchURL(id)
	html, err := s.fetchPageCtx(ctx, searchURL)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch search page: %w", err)
	}

	if strings.Contains(html, `id="video_info"`) {
		logging.Debugf("JavLibrary: Search landed directly on detail page for %s", id)
		return s.parseSearchedPage(html, id, searchURL)
	}

	detailPath := s.extractMovieURLFromHTML(html, id)
	if detailPath == "" {
		return nil, models.NewScraperNotFoundError("JavLibrary", fmt.Sprintf("movie %s not found on JavLibrary", id))
	}

	detailURL := detailPath
	if !strings.HasPrefix(detailPath, "http") {
		trimmed := strings.TrimPrefix(detailPath, "/")
		if strings.HasPrefix(trimmed, s.language+"/") || strings.HasPrefix(trimmed, s.language+"?") {
			detailURL = s.BaseURL + "/" + trimmed
		} else {
			detailURL = s.BaseURL + "/" + s.language + "/" + trimmed
		}
	}

	logging.Debugf("JavLibrary: Fetching detail page: %s", detailURL)
	detailHTML, err := s.fetchPageCtx(ctx, detailURL)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch detail page: %w", err)
	}

	return s.parseSearchedPage(detailHTML, id, detailURL)
}

func (s *scraper) parseSearchedPage(html, id, pageURL string) (*models.ScraperResult, error) {
	result, err := s.parseDetailPage(html, id, pageURL, s.language)
	if err == nil && scraperutil.MovieIDsConflict(result.ID, id) {
		return nil, models.NewScraperNotFoundError("JavLibrary", fmt.Sprintf("movie %s not found on JavLibrary", id))
	}
	return result, err
}

func (s *scraper) fetchPageCtx(ctx context.Context, url string) (string, error) {
	var solver scraperutil.FlareSolverrResolver
	if s.flaresolverr != nil {
		solver = s.flaresolverr
	}
	return scraperutil.FetchSessionPage(ctx, url, scraperutil.SessionFetchOptions{
		DisplayName:  "JavLibrary",
		Client:       s.Client,
		Limiter:      s.RateLimiter,
		FlareSolverr: solver,
		Cookies:      &s.cookies,
		RedactURL:    redactPageURL,
		WrapRateLimitError: func(err error) error {
			return fmt.Errorf("JavLibrary: rate limit wait failed: %w", err)
		},
	})
}

func (s *scraper) ParseHTMLRaw(html, id, sourceURL, language string) (*models.ScraperResult, error) {
	return s.parseDetailPage(html, id, sourceURL, language)
}

func (s *scraper) ParseHTML(doc *goquery.Document, sourceURL string) (*models.ScraperResult, error) {
	html, err := doc.Html()
	if err != nil {
		return nil, fmt.Errorf("javlibrary: failed to render document to HTML: %w", err)
	}
	id := ""
	if u, parseErr := url.Parse(sourceURL); parseErr == nil {
		id = extractIDFromURL(u)
	}
	return s.ParseHTMLRaw(html, id, sourceURL, s.language)
}

func extractIDFromURL(u *url.URL) string {
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] != "" {
			return parts[i]
		}
	}
	return ""
}

func (s *scraper) parseDetailPage(html string, id string, sourceURL string, language string) (*models.ScraperResult, error) {
	canonicalID := s.extractVideoID(html)
	if canonicalID == "" {
		canonicalID = id
	}

	result := &models.ScraperResult{
		Source:    s.Name(),
		SourceURL: sourceURL,
		Language:  language,
		ID:        canonicalID,
		ContentID: canonicalID,
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		logging.Warnf("javlibrary: failed to parse HTML document: %v", err)
	}

	result.Title = s.extractTitle(html, id)

	result.ReleaseDate = s.extractReleaseDate(html)
	result.Runtime = s.extractRuntime(html)
	result.Director = s.extractField(doc, "video_director")
	result.Maker = s.extractField(doc, "video_maker")
	result.Label = s.extractField(doc, "video_label")
	result.Series = s.extractSeries(doc)
	result.Genres = s.extractGenres(html)
	result.Actresses, result.CastNameEvidence = s.extractActressesWithEvidence(html)
	result.CastNameProvenance = castNameProvenance(result.Actresses, result.CastNameEvidence)

	result.Description = s.extractDescription(html)

	result.Rating = s.extractRating(html, doc)

	result.CoverURL = imageutil.NormalizeDMMScreenshotURL(s.extractCoverURL(html))
	result.CoverURL = imageutil.UpgradeCoverResolution(result.CoverURL)
	result.CoverURL = imageutil.UpgradeDMMCoverCDN(result.CoverURL)

	rawScreenshots := s.extractScreenshotURLs(html)
	normalizedScreenshots := make([]string, 0, len(rawScreenshots))
	for _, ss := range rawScreenshots {
		normalizedScreenshots = append(normalizedScreenshots, imageutil.NormalizeDMMScreenshotURL(ss))
	}
	result.ScreenshotURL = normalizedScreenshots
	result.TrailerURL = s.extractTrailerURL(html)

	if result.CoverURL != "" && len(result.ScreenshotURL) > 0 {
		filtered := make([]string, 0, len(result.ScreenshotURL))
		for _, ss := range result.ScreenshotURL {
			if ss == result.CoverURL {
				continue
			}
			posterVariant := strings.Replace(result.CoverURL, "pl.jpg", "ps.jpg", 1)
			if ss == posterVariant {
				continue
			}
			filtered = append(filtered, ss)
		}
		result.ScreenshotURL = filtered
	}

	if result.CoverURL != "" {
		posterURL, shouldCrop := imageutil.GetOptimalPosterURL(result.CoverURL, s.Client.GetClient())
		result.ShouldCropPoster = shouldCrop
		if shouldCrop {
			result.PosterURL = result.CoverURL
		} else {
			result.PosterURL = posterURL
		}
	}

	return result, nil
}

func (s *scraper) extractTitle(html string, id string) string {
	re := regexp.MustCompile(`<title>([^<]+)</title>`)
	matches := re.FindStringSubmatch(html)
	if len(matches) < 2 {
		return ""
	}
	title := strings.TrimSpace(matches[1])

	if idx := strings.LastIndex(title, " - JAVLibrary"); idx > 0 {
		title = title[:idx]
	}

	code := s.extractVideoID(html)
	if code == "" {
		code = id
	}
	for _, prefix := range []string{code + " ", "[" + code + "] "} {
		title = strings.TrimPrefix(title, prefix)
	}

	return strings.TrimSpace(title)
}

func (s *scraper) extractCoverURL(html string) string {
	re := regexp.MustCompile(`id="video_jacket_img"[^>]*src="([^"]+)"`)
	matches := re.FindStringSubmatch(html)
	if len(matches) > 1 {
		return matches[1]
	}

	re = regexp.MustCompile(`id="video_jacket"[^>]*href="([^"]+)"`)
	matches = re.FindStringSubmatch(html)
	if len(matches) > 1 {
		url := matches[1]
		if strings.HasPrefix(url, "//") {
			url = "https:" + url
		}
		return url
	}

	return ""
}

func (s *scraper) extractReleaseDate(html string) *time.Time {
	re := regexp.MustCompile(`id="video_date"[^>]*>[\s\S]*?class="text">(\d{4}-\d{2}-\d{2})<`)
	matches := re.FindStringSubmatch(html)
	if len(matches) > 1 {
		t, err := time.Parse("2006-01-02", matches[1])
		if err == nil {
			return &t
		}
	}

	re = regexp.MustCompile(`Release Date:[\s\S]*?(\d{4}-\d{2}-\d{2})`)
	matches = re.FindStringSubmatch(html)
	if len(matches) > 1 {
		t, err := time.Parse("2006-01-02", matches[1])
		if err == nil {
			return &t
		}
	}
	return nil
}

func (s *scraper) extractRuntime(html string) int {
	re := regexp.MustCompile(`id="video_length"[^>]*>[\s\S]*?class="text">(\d+)<`)
	matches := re.FindStringSubmatch(html)
	if len(matches) > 1 {
		val, err := strconv.Atoi(matches[1])
		if err == nil {
			return val
		}
	}

	re = regexp.MustCompile(`(?:Length|Duration):[^0-9]*(\d+)\s*min`)
	matches = re.FindStringSubmatch(html)
	if len(matches) > 1 {
		val, err := strconv.Atoi(matches[1])
		if err == nil {
			return val
		}
	}
	return 0
}

func (s *scraper) extractVideoID(html string) string {
	pattern := `id="video_id"[\s\S]*?</div>`
	re := regexp.MustCompile(pattern)
	vidBlock := re.FindString(html)
	if vidBlock == "" {
		return ""
	}
	codeRe := regexp.MustCompile(`<td\s+class="text">([^<]+)</td>`)
	m := codeRe.FindStringSubmatch(vidBlock)
	if len(m) > 1 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func (s *scraper) extractField(doc *goquery.Document, divID string) string {
	if doc == nil {
		return ""
	}
	return strings.TrimSpace(doc.Find("#" + divID).First().Find("a").First().Text())
}

func (s *scraper) extractGenres(html string) []string {
	re := regexp.MustCompile(`class="genre"[^>]*><a[^>]*>([^<]+)</a>`)
	matches := re.FindAllStringSubmatch(html, -1)

	var genres []string
	seen := make(map[string]bool)
	for _, m := range matches {
		if len(m) > 1 {
			genre := strings.TrimSpace(m[1])
			if genre != "" && !seen[genre] {
				genres = append(genres, genre)
				seen[genre] = true
			}
		}
	}
	return genres
}

func (s *scraper) extractActressesWithEvidence(html string) ([]models.ActressInfo, []models.CastNameEvidence) {
	re := regexp.MustCompile(`class="star"[^>]*><a([^>]*)>([^<]+)</a>`)
	matches := re.FindAllStringSubmatch(html, -1)

	var actresses []models.ActressInfo
	var evidence []models.CastNameEvidence
	seen := make(map[string]bool)
	for _, m := range matches {
		if len(m) > 2 {
			name := strings.TrimSpace(htmltext.UnescapeString(m[2]))
			override, overridden := s.castNameOverride(m[1], name)
			key := name
			if overridden {
				key += "\x00" + override.FirstName + "\x00" + override.LastName
			}
			if name != "" && !seen[key] {
				seen[key] = true
				evidence = append(evidence, models.CastNameEvidence{SourceID: castSourceID(m[1]), DisplayName: name, ManualOverride: overridden})
				if strings.ContainsFunc(name, func(r rune) bool {
					return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana)
				}) {
					actresses = append(actresses, models.ActressInfo{JapaneseName: name})
					continue
				}
				if overridden {
					actresses = append(actresses, override)
					continue
				}
				parts := strings.Fields(name)
				firstName := ""
				lastName := ""
				if len(parts) > 0 {
					firstName = parts[0]
				}
				if len(parts) > 1 {
					lastName = strings.Join(parts[1:], " ")
				}
				actresses = append(actresses, models.ActressInfo{
					FirstName: firstName,
					LastName:  lastName,
				})
			}
		}
	}
	return actresses, evidence
}

func (s *scraper) extractDescription(html string) string {
	re := regexp.MustCompile(`(?i)<meta[^>]*name=["']description["'][^>]*content=["']([^"']+)["']`)
	matches := re.FindStringSubmatch(html)
	if len(matches) > 1 {
		return strings.TrimSpace(matches[1])
	}
	re = regexp.MustCompile(`id="video_review"[^>]*>[\s\S]*?class="text"[^>]*>([\s\S]*?)</td>`)
	matches = re.FindStringSubmatch(html)
	if len(matches) > 1 {
		desc := strings.TrimSpace(matches[1])
		if len(desc) >= 20 && !strings.Contains(desc, "star-rating-control") {
			return desc
		}
	}
	re = regexp.MustCompile(`id="video_review"[^>]*>([\s\S]*?)</div>`)
	matches = re.FindStringSubmatch(html)
	if len(matches) > 1 {
		text := strings.TrimSpace(matches[1])
		text = regexp.MustCompile(`<[^>]+>`).ReplaceAllString(text, " ")
		text = regexp.MustCompile(`\s+`).ReplaceAllString(text, " ")
		if len(text) > 50 && !strings.Contains(text, "star-rating-control") {
			return text
		}
	}
	return ""
}

func (s *scraper) extractSeries(doc *goquery.Document) string {
	return s.extractField(doc, "video_series")
}

func (s *scraper) extractRating(html string, doc *goquery.Document) *models.Rating {
	if doc != nil {
		if sel := doc.Find("#video_review span.score").First(); sel.Length() > 0 {
			return parseRatingScore(sel.Text())
		}
		if sel := doc.Find("#video_rating span.num").First(); sel.Length() > 0 {
			return parseRatingScore(sel.Text())
		}
		return nil
	}

	section := extractVideoReviewSection(html)
	if m := scoreSpanRe.FindStringSubmatch(section); len(m) >= 2 {
		return parseRatingScore(m[1])
	}
	return nil
}

func extractVideoReviewSection(html string) string {
	loc := videoReviewOpenRe.FindStringIndex(html)
	if loc == nil {
		return ""
	}
	rest := html[loc[1]:]
	depth := 1
	for _, m := range divTagRe.FindAllStringSubmatchIndex(rest, -1) {
		if rest[m[2]:m[3]] == "/" {
			depth--
			if depth == 0 {
				return rest[:m[0]]
			}
		} else {
			depth++
		}
	}
	return rest
}

func parseRatingScore(raw string) *models.Rating {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "(")
	s = strings.TrimSuffix(s, ")")
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	score, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(score) || math.IsInf(score, 0) || score <= 0 || score > 10 {
		return nil
	}
	return &models.Rating{Score: score}
}

var screenshotURLPatterns = []*regexp.Regexp{
	regexp.MustCompile(`data-src="([^"]+\.jpg[^"]*)"`),
	regexp.MustCompile(`src="([^"]*sample[^"]*\.jpg[^"]*)"`),
	regexp.MustCompile(`src="([^"]*jp-\d+\.jpg[^"]*)"`),
	regexp.MustCompile(`src="([^"]*pic\d+\.jpg[^"]*)"`),
	regexp.MustCompile(`src="([^"]*c\.impact\.jp[^"]*\/(\d+)\.jpg[^"]*)"`),
	regexp.MustCompile(`src="([^"]*impact\.jp[^"]*\d{2,}\.jpg[^"]*)"`),
	regexp.MustCompile(`src="([^"]*\/(\d+)\.jpg[^"]*)"`),
	regexp.MustCompile(`id="video_gallery"[^>]*>[\s\S]*?href="([^"]*\.jpg[^"]*)"`),
	regexp.MustCompile(`href="([^"]*sample[^"]*\.jpg[^"]*)"`),
	regexp.MustCompile(`href="([^"]*jp-\d+\.jpg[^"]*)"`),
	regexp.MustCompile(`href="([^"]*impact\.jp[^"]*\.jpg[^"]*)"`),
	regexp.MustCompile(`href="([^"]*\/(\d+)\.jpg[^"]*)"`),
}

func (s *scraper) extractScreenshotURLs(html string) []string {
	var screenshotURLs []string
	seen := make(map[string]bool)

	addURL := func(url string) {
		if url == "" || seen[url] {
			return
		}
		if strings.Contains(url, "redirect.php") || strings.Contains(url, "redirect%") {
			return
		}
		if strings.Contains(url, "loading") || strings.Contains(url, "blank") ||
			strings.Contains(url, "placeholder") || strings.Contains(url, "icon") ||
			strings.Contains(url, "head2.jpg") {
			return
		}
		if strings.Contains(url, "pl.jpg") || strings.Contains(url, "ps.jpg") {
			return
		}
		seen[url] = true
		screenshotURLs = append(screenshotURLs, url)
	}

	for _, re := range screenshotURLPatterns {
		for _, m := range re.FindAllStringSubmatch(html, -1) {
			if len(m) > 1 {
				addURL(m[1])
			}
		}
	}

	return screenshotURLs
}

func (s *scraper) extractTrailerURL(html string) string {
	re := regexp.MustCompile(`src="([^"]*sample[^"]*\.mp4[^"]*)"`)
	matches := re.FindStringSubmatch(html)
	if len(matches) > 1 {
		return matches[1]
	}

	re = regexp.MustCompile(`<video[^>]*src="([^"]+)"[^>]*>[^<]*sample`)
	matches = re.FindStringSubmatch(html)
	if len(matches) > 1 {
		return matches[1]
	}

	re = regexp.MustCompile(`href="([^"]*sample_movie[^"]*\.mp4[^"]*)"`)
	matches = re.FindStringSubmatch(html)
	if len(matches) > 1 {
		return matches[1]
	}

	re = regexp.MustCompile(`href="([^"]*\.mp4[^"]*)"`)
	matches = re.FindStringSubmatch(html)
	if len(matches) > 1 {
		return matches[1]
	}

	return ""
}

var reVideoThumbDiv = regexp.MustCompile(`<div[^>]*class="video"[^>]*>[\s\S]*?<div class="id">([^<]+)</div>`)
var reVideoThumbID = regexp.MustCompile(`id="vid_([a-zA-Z0-9]+)"`)
var reLegacyHrefLang = regexp.MustCompile(`href="(/?(?:en|ja|cn|tw)/\?v=[a-zA-Z0-9]+)"`)
var reLegacyHrefQuery = regexp.MustCompile(`href="(\?v=[a-zA-Z0-9]+)"`)

func (s *scraper) extractMovieURLFromHTML(html string, searchID string) string {
	matches := reVideoThumbDiv.FindAllStringSubmatch(html, -1)
	picker := scraperutil.NewMovieIDPicker(searchID)
	offered := false
	for _, m := range matches {
		if vidMatch := reVideoThumbID.FindStringSubmatch(m[0]); len(vidMatch) > 1 {
			picker.Offer("?v="+vidMatch[1], m[1])
			offered = true
		}
	}
	if offered {
		detailPath, _ := picker.Pick()
		return detailPath
	}

	matches2 := reLegacyHrefLang.FindStringSubmatch(html)
	if len(matches2) > 1 {
		return matches2[1]
	}

	matches2 = reLegacyHrefQuery.FindStringSubmatch(html)
	if len(matches2) > 1 {
		return matches2[1]
	}
	return ""
}

func isValidLanguage(lang string) bool {
	for _, l := range supportedLanguages {
		if l == lang {
			return true
		}
	}
	return false
}
