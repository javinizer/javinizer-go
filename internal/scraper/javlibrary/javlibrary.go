package javlibrary

import (
	"context"
	"fmt"
	htmltext "html"
	"math"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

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
	titleTagRe         = regexp.MustCompile(`<title>([^<]+)</title>`)
	coverImgRe         = regexp.MustCompile(`id="video_jacket_img"[^>]*src="([^"]+)"`)
	coverHrefRe        = regexp.MustCompile(`id="video_jacket"[^>]*href="([^"]+)"`)
	releaseDateRe1     = regexp.MustCompile(`id="video_date"[^>]*>[\s\S]*?class="text">(\d{4}-\d{2}-\d{2})<`)
	releaseDateRe2     = regexp.MustCompile(`Release Date:[\s\S]*?(\d{4}-\d{2}-\d{2})`)
	runtimeRe1         = regexp.MustCompile(`id="video_length"[^>]*>[\s\S]*?class="text">(\d+)<`)
	runtimeRe2         = regexp.MustCompile(`(?:Length|Duration):[^0-9]*(\d+)\s*min`)
	videoIDBlockRe     = regexp.MustCompile(`id="video_id"[\s\S]*?</div>`)
	videoIDTextRe      = regexp.MustCompile(`<td\s+class="text">([^<]+)</td>`)
	genreAnchorRe      = regexp.MustCompile(`class="genre"[^>]*><a[^>]*>([^<]+)</a>`)
	starAnchorRe       = regexp.MustCompile(`class="star"[^>]*><a([^>]*)>([^<]+)</a>`)
	metaDescRe         = regexp.MustCompile(`(?i)<meta[^>]*name=["']description["'][^>]*content=["']([^"']+)["']`)
	reviewCellRe       = regexp.MustCompile(`id="video_review"[^>]*>[\s\S]*?class="text"[^>]*>([\s\S]*?)</td>`)
	reviewDivRe        = regexp.MustCompile(`id="video_review"[^>]*>([\s\S]*?)</div>`)
	reVideoThumbDiv    = regexp.MustCompile(`<div[^>]*class="video"[^>]*>[\s\S]*?<div class="id">([^<]+)</div>`)
	reVideoThumbID     = regexp.MustCompile(`id="vid_([a-zA-Z0-9]+)"`)
	reLegacyHrefLang   = regexp.MustCompile(`href="(/?(?:en|ja|cn|tw)/\?v=[a-zA-Z0-9]+)"`)
	reLegacyHrefQuery  = regexp.MustCompile(`href="(\?v=[a-zA-Z0-9]+)"`)

	trailerURLPatterns = []*regexp.Regexp{
		regexp.MustCompile(`src="([^"]*sample[^"]*\.mp4[^"]*)"`),
		regexp.MustCompile(`<video[^>]*src="([^"]+)"[^>]*>[^<]*sample`),
		regexp.MustCompile(`href="([^"]*sample_movie[^"]*\.mp4[^"]*)"`),
		regexp.MustCompile(`href="([^"]*\.mp4[^"]*)"`),
	}

	screenshotURLPatterns = []*regexp.Regexp{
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
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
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
	return err == nil && (u.Query().Get("v") != "" || hasHTMLExt(u.Path))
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
	u.RawQuery = q.Encode()
	return u.String()
}

func languageFromURL(rawURL, fallback string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fallback
	}
	if parts := strings.Split(strings.Trim(u.Path, "/"), "/"); len(parts) > 0 && isValidLanguage(parts[0]) {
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
		seg := strings.TrimSuffix(parts[i], filepath.Ext(parts[i]))
		if seg != "" {
			return seg
		}
	}
	return ""
}

func (s *scraper) scrapeDirectPage(ctx context.Context, rawURL string) (*models.ScraperResult, error) {
	html, err := s.fetchPageCtx(ctx, rawURL)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch JavLibrary page: %w", err)
	}
	if !strings.Contains(html, `id="video_info"`) {
		return nil, models.NewScraperNotFoundError("JavLibrary", "page does not contain video info")
	}
	return s.parseDetailPage(html, pageIDFromURL(rawURL), redactPageURL(rawURL), languageFromURL(rawURL, s.language))
}

func (s *scraper) ScrapeURL(ctx context.Context, rawURL string) (*models.ScraperResult, error) {
	if !s.CanHandleURL(rawURL) {
		return nil, models.NewScraperNotFoundError("JavLibrary", "URL not handled by JavLibrary scraper")
	}
	if !isDirectPageURL(rawURL) {
		return nil, models.NewScraperNotFoundError("JavLibrary", "URL is not a direct page; use search instead")
	}
	return s.scrapeDirectPage(ctx, rawURL)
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
		return s.scrapeDirectPage(ctx, id)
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

func (s *scraper) fetchPageCtx(ctx context.Context, targetURL string) (string, error) {
	var solver scraperutil.FlareSolverrResolver
	if s.flaresolverr != nil {
		solver = s.flaresolverr
	}
	return scraperutil.FetchSessionPage(ctx, targetURL, scraperutil.SessionFetchOptions{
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

func (s *scraper) parseDetailPage(html, id, sourceURL, language string) (*models.ScraperResult, error) {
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
	result.CoverURL = scraperutil.NormalizeDMMCoverURL(s.extractCoverURL(html))

	rawScreenshots := s.extractScreenshotURLs(html)
	posterVariant := strings.Replace(result.CoverURL, "pl.jpg", "ps.jpg", 1)
	filtered := make([]string, 0, len(rawScreenshots))
	for _, ss := range rawScreenshots {
		ss = imageutil.NormalizeDMMScreenshotURL(ss)
		if result.CoverURL != "" && (ss == result.CoverURL || ss == posterVariant) {
			continue
		}
		filtered = append(filtered, ss)
	}
	result.ScreenshotURL = filtered
	result.TrailerURL = s.extractTrailerURL(html)

	if result.CoverURL != "" {
		scraperutil.ResolveOptimalPoster(result, s.Client.GetClient())
	}

	return result, nil
}

func (s *scraper) extractTitle(html, id string) string {
	title := strings.TrimSpace(scraperutil.FirstRegexGroup(html, titleTagRe))
	if title == "" {
		return ""
	}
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
	if u := scraperutil.FirstRegexGroup(html, coverImgRe); u != "" {
		return u
	}
	if u := scraperutil.FirstRegexGroup(html, coverHrefRe); u != "" {
		if strings.HasPrefix(u, "//") {
			u = "https:" + u
		}
		return u
	}
	return ""
}

func (s *scraper) extractReleaseDate(html string) *time.Time {
	if raw := scraperutil.FirstRegexGroup(html, releaseDateRe1, releaseDateRe2); raw != "" {
		return scraperutil.ParseDate(raw)
	}
	return nil
}

func (s *scraper) extractRuntime(html string) int {
	if raw := scraperutil.FirstRegexGroup(html, runtimeRe1, runtimeRe2); raw != "" {
		if val, err := strconv.Atoi(raw); err == nil {
			return val
		}
	}
	return 0
}

func (s *scraper) extractVideoID(html string) string {
	vidBlock := videoIDBlockRe.FindString(html)
	if vidBlock == "" {
		return ""
	}
	return strings.TrimSpace(scraperutil.FirstRegexGroup(vidBlock, videoIDTextRe))
}

func (s *scraper) extractField(doc *goquery.Document, divID string) string {
	if doc == nil {
		return ""
	}
	return strings.TrimSpace(doc.Find("#" + divID).First().Find("a").First().Text())
}

func (s *scraper) extractGenres(html string) []string {
	var genres []string
	seen := make(map[string]bool)
	for _, m := range genreAnchorRe.FindAllStringSubmatch(html, -1) {
		if genre := strings.TrimSpace(m[1]); genre != "" && !seen[genre] {
			genres = append(genres, genre)
			seen[genre] = true
		}
	}
	return genres
}

func (s *scraper) extractActressesWithEvidence(html string) ([]models.ActressInfo, []models.CastNameEvidence) {
	var actresses []models.ActressInfo
	var evidence []models.CastNameEvidence
	seen := make(map[string]bool)

	for _, m := range starAnchorRe.FindAllStringSubmatch(html, -1) {
		name := strings.TrimSpace(htmltext.UnescapeString(m[2]))
		override, overridden := s.castNameOverride(m[1], name)
		key := name
		if overridden {
			key += "\x00" + override.FirstName + "\x00" + override.LastName
		}
		if name == "" || seen[key] {
			continue
		}
		seen[key] = true
		evidence = append(evidence, models.CastNameEvidence{SourceID: castSourceID(m[1]), DisplayName: name, ManualOverride: overridden})
		if scraperutil.HasJapanese(name) {
			actresses = append(actresses, models.ActressInfo{JapaneseName: name})
		} else if overridden {
			actresses = append(actresses, override)
		} else {
			actresses = append(actresses, scraperutil.ActressFromName(name))
		}
	}
	return actresses, evidence
}

func (s *scraper) extractDescription(html string) string {
	if desc := strings.TrimSpace(scraperutil.FirstRegexGroup(html, metaDescRe)); desc != "" {
		return desc
	}
	if desc := strings.TrimSpace(scraperutil.FirstRegexGroup(html, reviewCellRe)); len(desc) >= 20 && !strings.Contains(desc, "star-rating-control") {
		return desc
	}
	if raw := scraperutil.FirstRegexGroup(html, reviewDivRe); raw != "" {
		text := scraperutil.CleanString(scraperutil.StripTags(raw))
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
	if raw := scraperutil.FirstRegexGroup(extractVideoReviewSection(html), scoreSpanRe); raw != "" {
		return parseRatingScore(raw)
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
	s := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(raw), "("), ")"))
	if s == "" {
		return nil
	}
	score, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(score) || math.IsInf(score, 0) || score <= 0 || score > 10 {
		return nil
	}
	return &models.Rating{Score: score}
}

func (s *scraper) extractScreenshotURLs(html string) []string {
	var screenshotURLs []string
	seen := make(map[string]bool)
	for _, re := range screenshotURLPatterns {
		for _, m := range re.FindAllStringSubmatch(html, -1) {
			u := m[1]
			if u == "" || seen[u] || scraperutil.ContainsAny(u, "redirect.php", "redirect%", "loading", "blank", "placeholder", "icon", "head2.jpg", "pl.jpg", "ps.jpg") {
				continue
			}
			seen[u] = true
			screenshotURLs = append(screenshotURLs, u)
		}
	}
	return screenshotURLs
}

func (s *scraper) extractTrailerURL(html string) string {
	return scraperutil.FirstRegexGroup(html, trailerURLPatterns...)
}

func (s *scraper) extractMovieURLFromHTML(html, searchID string) string {
	picker := scraperutil.NewMovieIDPicker(searchID)
	offered := false
	for _, m := range reVideoThumbDiv.FindAllStringSubmatch(html, -1) {
		if vid := scraperutil.FirstRegexGroup(m[0], reVideoThumbID); vid != "" {
			picker.Offer("?v="+vid, m[1])
			offered = true
		}
	}
	if offered {
		detailPath, _ := picker.Pick()
		return detailPath
	}
	return scraperutil.FirstRegexGroup(html, reLegacyHrefLang, reLegacyHrefQuery)
}

func isValidLanguage(lang string) bool {
	return slices.Contains(supportedLanguages, lang)
}
