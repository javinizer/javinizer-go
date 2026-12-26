package mgstage

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

const (
	baseURL    = "https://www.mgstage.com"
	searchURL  = baseURL + "/search/cSearch.php?search_word=%s&type=top&page=1&list_cnt=120"
	productURL = baseURL + "/product/product_detail/%s/"
	sampleURL  = baseURL + "/sampleplayer/sampleRespons.php?pid=%s"
)

type scraper struct {
	scraperutil.BaseScraper
	productClient *resty.Client
	usingProxy    bool
}

var (
	mgstageURLIDRe       = regexp.MustCompile(`(?i)mgstage\.com/product/product_detail/([^/?#]+)/?`)
	mgstagePrefixedIDRe  = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(\d{2,4}[a-z]{2,8})[-_]?(\d{3,5}[a-z]?)(?:$|[^a-z0-9])`)
	mgstageIDPartsStrict = regexp.MustCompile(`(?i)^([a-z0-9]+)-([0-9]+[a-z]?)$`)
	mgstageCompactIDRe   = regexp.MustCompile(`^(\d{2,4}[A-Z]{2,8})(\d{3,5}[A-Z]?)$`)
	mgstageLettersOnlyRe = regexp.MustCompile(`^[A-Z]+$`)
	mgstageStarRe        = regexp.MustCompile(`star_(\d+)`)
	mgstageReviewRe      = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*\(\s*(\d+)\s*件`)
	mgstageVotesRe       = regexp.MustCompile(`(\d+)`)
	mgstageDigitsOnlyRe  = regexp.MustCompile(`^\d+$`)
	mgstageRuntimeRe     = regexp.MustCompile(`(\d+)\s*(?:min|分)`)
	mgstagePathIDRe      = regexp.MustCompile(`/product/product_detail/([^/]+)/`)
	mgstageTitleQuoteRe  = regexp.MustCompile(`「([^」]+)」`)
	mgstageSamplePIDRe   = regexp.MustCompile(`/sampleplayer\.html/([\w-]+)`)
	mgstageSampleISMRe   = regexp.MustCompile(`^(https://.+)\.ism/`)
)

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig) *scraper {
	newClient := func() *httpclient.ScraperClientResult {
		return httpclient.InitScraperClient(settings, globalProxy, globalFlareSolverr,
			httpclient.WithHeaders(httpclient.CombineHeaders(
				httpclient.StandardHTMLHeaders(),
				httpclient.UserAgentHeader(settings.UserAgent),
				map[string]string{"Accept-Language": "ja,en-US;q=0.7,en;q=0.3"},
			)),
			httpclient.WithCookies(map[string]string{"adc": "1"}),
		)
	}
	result := newClient()
	return &scraper{
		BaseScraper:   scraperutil.NewBaseScraper("", "", settings, result),
		productClient: newClient().Client.SetRedirectPolicy(httpclient.KeepRedirectResponse),
		usingProxy:    result.ProxyEnabled && strings.TrimSpace(result.ProxyProfile.URL) != "",
	}
}

func (s *scraper) Name() string { return "mgstage" }

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.Settings, "mgstage.com")
}

func (s *scraper) CanHandleURL(rawURL string) bool {
	return scraperutil.URLMatchesHost(rawURL, "mgstage.com")
}

func (s *scraper) ExtractIDFromURL(urlStr string) (string, error) {
	if id := scraperutil.FirstRegexGroup(urlStr, mgstageURLIDRe); id != "" {
		return strings.ToUpper(id), nil
	}
	return "", fmt.Errorf("failed to extract ID from MGStage URL")
}

func (s *scraper) fetchAndParseDetail(ctx context.Context, rawURL, expectedID string, mapStatus bool) (*models.ScraperResult, error) {
	if err := s.RateLimiter.Wait(ctx); err != nil {
		return nil, err
	}
	resp, err := s.Client.R().SetContext(ctx).Get(rawURL)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch data from MGStage: %w", err)
	}
	if status := resp.StatusCode(); status != http.StatusOK {
		if mapStatus {
			switch status {
			case http.StatusNotFound, http.StatusTooManyRequests, http.StatusForbidden, http.StatusUnavailableForLegalReasons:
				return nil, scraperutil.CheckHTTPStatus("MGStage", status)
			}
		}
		return nil, s.httpStatusError("detail", status)
	}

	doc, err := scraperutil.ParseHTMLDocument(resp.String(), "failed to parse HTML")
	if err != nil {
		return nil, err
	}

	result, err := s.parseHTML(doc, rawURL)
	if err != nil {
		return nil, err
	}
	if !mgstageIDsMatch(expectedID, result.ID) {
		return nil, models.NewScraperNotFoundError("MGStage", fmt.Sprintf("movie %s not found on MGStage", strings.TrimSpace(expectedID)))
	}
	result.TrailerURL = s.fetchTrailerURL(ctx, doc)
	return result, nil
}

// fetchTrailerURL looks up the product's sample video. It is best effort: a failed lookup must not
// discard the scraped metadata. Related products on the page have sample buttons too, so only the
// one in the detail block is used. MGStage returns a streaming manifest; the MP4 sits beside it.
func (s *scraper) fetchTrailerURL(ctx context.Context, doc *goquery.Document) string {
	href := doc.Find(".detail_data .sample_movie_btn a").AttrOr("href", "")
	pid := scraperutil.FirstRegexGroup(href, mgstageSamplePIDRe)
	if pid == "" || s.RateLimiter.Wait(ctx) != nil {
		return ""
	}
	var sample struct {
		URL string `json:"url"`
	}
	resp, err := s.Client.R().SetContext(ctx).Get(fmt.Sprintf(sampleURL, pid))
	if err == nil {
		err = json.Unmarshal(resp.Body(), &sample)
	}
	if err != nil {
		logging.Debugf("MGStage: failed to look up sample video %s: %v", pid, err)
		return ""
	}
	if stream := scraperutil.FirstRegexGroup(sample.URL, mgstageSampleISMRe); stream != "" {
		return stream + ".mp4"
	}
	return ""
}

func (s *scraper) ScrapeURL(ctx context.Context, rawURL string) (*models.ScraperResult, error) {
	if !s.CanHandleURL(rawURL) {
		return nil, models.NewScraperNotFoundError("MGStage", "URL not handled by MGStage scraper")
	}
	id, err := s.ExtractIDFromURL(rawURL)
	if err != nil {
		return nil, fmt.Errorf("failed to extract ID from URL: %w", err)
	}
	return s.fetchAndParseDetail(ctx, rawURL, id, true)
}

func (s *scraper) ResolveSearchQuery(input string) (string, bool) {
	input = strings.TrimSpace(input)
	if input == "" {
		return "", false
	}
	if m := mgstageURLIDRe.FindStringSubmatch(input); len(m) > 1 {
		if normalized, ok := normalizeMGStageIDToken(m[1]); ok {
			return normalized, true
		}
		return strings.ToUpper(strings.TrimSpace(m[1])), true
	}
	if m := mgstagePrefixedIDRe.FindStringSubmatch(input); len(m) == 3 {
		if normalized, ok := normalizeMGStageIDToken(m[1] + "-" + m[2]); ok {
			return normalized, true
		}
	}
	return normalizeMGStageIDToken(input)
}

func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	foundURL, err := s.searchByID(ctx, id)
	if err == nil && foundURL != "" {
		return foundURL, nil
	}
	if err != nil {
		if se, ok := models.AsScraperError(err); !ok || se.Kind != models.ScraperErrorKindNotFound {
			return "", err
		}
	}

	if letterPrefix, number := splitMGStageID(id); letterPrefix != "" {
		for _, prefixedID := range expandMGStagePrefixes(letterPrefix, number) {
			directURL := fmt.Sprintf(productURL, prefixedID)
			ok, checkErr := s.checkDirectURLWithErr(ctx, directURL)
			if checkErr != nil {
				return "", checkErr
			}
			if ok {
				return directURL, nil
			}
		}
	}

	return "", models.NewScraperNotFoundError("MGStage", "movie not found on MGStage")
}

func (s *scraper) searchByID(ctx context.Context, id string) (string, error) {
	if err := s.RateLimiter.Wait(ctx); err != nil {
		return "", err
	}
	resp, err := s.Client.R().SetContext(ctx).Get(fmt.Sprintf(searchURL, url.QueryEscape(id)))
	if err != nil {
		return "", fmt.Errorf("failed to search MGStage: %w", err)
	}
	if resp.StatusCode() == http.StatusOK {
		if foundURL := s.findProductInSearchResults(resp.String(), id); foundURL != "" {
			return foundURL, nil
		}
	} else if resp.StatusCode() != http.StatusNotFound {
		return "", s.httpStatusError("search", resp.StatusCode())
	}

	directURL := fmt.Sprintf(productURL, id)
	ok, err := s.checkDirectURLWithErr(ctx, directURL)
	if err != nil {
		return "", err
	}
	if ok {
		return directURL, nil
	}
	return "", models.NewScraperNotFoundError("MGStage", "movie not found on MGStage")
}

func (s *scraper) findProductInSearchResults(html, id string) string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return ""
	}
	normalizedID := normalizeIDForSearch(id)
	var foundURL string
	doc.Find("a[href*='/product/product_detail/']").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		href, _ := sel.Attr("href")
		if hrefID := extractIDFromURL(href); hrefID != "" && normalizeIDForSearch(hrefID) == normalizedID {
			foundURL = scraperutil.ResolveURL(baseURL, href)
			return false
		}
		return true
	})
	return foundURL
}

func (s *scraper) checkDirectURLWithErr(ctx context.Context, directURL string) (bool, error) {
	if err := s.RateLimiter.Wait(ctx); err != nil {
		return false, err
	}
	client := s.productClient
	if client == nil {
		client = s.Client
	}
	resp, err := client.R().SetContext(ctx).Get(directURL)
	if err != nil {
		return false, fmt.Errorf("failed to check MGStage direct URL: %w", err)
	}
	status := resp.StatusCode()
	if status == http.StatusNotFound || (status >= 300 && status < 400) {
		return false, nil
	}
	if status != http.StatusOK {
		return false, s.httpStatusError("direct", status)
	}
	if resp.RawResponse != nil && resp.RawResponse.Request != nil {
		if !strings.Contains(resp.RawResponse.Request.URL.String(), "/product/product_detail/") {
			return false, nil
		}
	}

	doc, err := scraperutil.ParseHTMLDocument(resp.String(), "failed to parse MGStage HTML")
	if err != nil {
		return false, err
	}
	return extractTableValue(doc, "品番：") != "", nil
}

func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	detailURL, err := s.GetURL(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.fetchAndParseDetail(ctx, detailURL, id, false)
}

func (s *scraper) ParseHTML(doc *goquery.Document, sourceURL string) (*models.ScraperResult, error) {
	return s.parseHTML(doc, sourceURL)
}

func (s *scraper) parseHTML(doc *goquery.Document, sourceURL string) (*models.ScraperResult, error) {
	result := &models.ScraperResult{
		Source:           s.Name(),
		SourceURL:        sourceURL,
		Language:         "ja",
		ShouldCropPoster: true,
	}

	urlID := extractIDFromURL(sourceURL)
	result.ID = urlID
	tableID := extractTableValue(doc, "品番：")
	if tableID != "" {
		result.ID = tableID
	}
	result.ContentID = result.ID

	logging.Debugf("MGStage: Extracted ID=%s, ContentID=%s", result.ID, result.ContentID)

	title := cleanTitle(doc.Find("title").Text())
	result.Title = title
	result.OriginalTitle = title
	result.Description = extractDescription(doc)

	if dateStr := extractTableValue(doc, "配信開始日："); dateStr != "" {
		result.ReleaseDate = scraperutil.ParseDate(dateStr)
	}
	if runtimeStr := extractTableValue(doc, "収録時間："); runtimeStr != "" {
		if raw := scraperutil.FirstRegexGroup(runtimeStr, mgstageRuntimeRe); raw != "" {
			result.Runtime, _ = strconv.Atoi(raw)
		}
	}

	result.Maker = extractTableLinkValue(doc, "メーカー：")
	result.Label = extractTableLinkValue(doc, "レーベル：")
	result.Series = extractTableLinkValue(doc, "シリーズ：")
	result.Genres = extractGenres(doc)
	result.Actresses = extractActresses(doc)
	result.Rating = extractRating(doc)
	result.CoverURL = extractCoverURL(doc)
	result.PosterURL = result.CoverURL
	result.ScreenshotURL = extractScreenshots(doc)

	if !hasProductSignals(result, tableID) {
		lookupID := result.ID
		if lookupID == "" {
			lookupID = urlID
		}
		if lookupID == "" {
			lookupID = "unknown"
		}
		return nil, models.NewScraperNotFoundError("MGStage", fmt.Sprintf("movie %s not found on MGStage", lookupID))
	}

	return result, nil
}

func (s *scraper) httpStatusError(stage string, statusCode int) error {
	msg := fmt.Sprintf("MGStage %s returned status code %d", stage, statusCode)
	if statusCode == http.StatusForbidden {
		if s.usingProxy {
			msg += " (proxy likely blocked by MGStage; disable proxy for this scraper or use a different proxy)"
		} else {
			msg += " (access blocked by MGStage)"
		}
	}
	return models.NewScraperStatusError("MGStage", statusCode, msg)
}

func normalizeIDForSearch(id string) string {
	return strings.ReplaceAll(strings.ToLower(id), "-", "")
}

func splitMGStageID(id string) (letter, number string) {
	if m := mgstageIDPartsStrict.FindStringSubmatch(strings.ToUpper(id)); len(m) == 3 && mgstageLettersOnlyRe.MatchString(m[1]) {
		return m[1], m[2]
	}
	return "", ""
}

func expandMGStagePrefixes(letter, number string) []string {
	commonPrefixes := []string{"200", "259", "300", "326", "100", "400", "500"}
	candidates := make([]string, 0, len(commonPrefixes))
	for _, prefix := range commonPrefixes {
		candidates = append(candidates, prefix+letter+"-"+number)
	}
	return candidates
}

func normalizeMGStageIDToken(token string) (string, bool) {
	token = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(token), "_", "-"))
	if token == "" {
		return "", false
	}
	if !strings.Contains(token, "-") {
		if m := mgstageCompactIDRe.FindStringSubmatch(token); len(m) == 3 {
			token = m[1] + "-" + m[2]
		}
	}
	if m := mgstageIDPartsStrict.FindStringSubmatch(token); len(m) == 3 {
		return m[1] + "-" + m[2], true
	}
	return "", false
}

func extractIDFromURL(rawURL string) string {
	return strings.ToUpper(scraperutil.FirstRegexGroup(rawURL, mgstagePathIDRe))
}

func forEachTableCell(doc *goquery.Document, headerText string, fn func(td *goquery.Selection, detailData bool) bool) {
	stopped := false
	doc.Find("tr").EachWithBreak(func(_ int, row *goquery.Selection) bool {
		if strings.Contains(row.Find("th").First().Text(), headerText) {
			if !fn(row.Find("td").First(), false) {
				stopped = true
				return false
			}
		}
		return true
	})
	if stopped {
		return
	}
	doc.Find(".detail_data th").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		if strings.Contains(sel.Text(), headerText) {
			if next := sel.Next(); next.Is("td") {
				return fn(next, true)
			}
		}
		return true
	})
}

func extractTableValue(doc *goquery.Document, headerText string) string {
	var value string
	forEachTableCell(doc, headerText, func(td *goquery.Selection, _ bool) bool {
		value = scraperutil.CleanString(td.Text())
		return value == ""
	})
	return value
}

func extractTableLinkValue(doc *goquery.Document, headerText string) string {
	var value string
	forEachTableCell(doc, headerText, func(td *goquery.Selection, _ bool) bool {
		value = scraperutil.CleanString(td.Find("a").First().Text())
		return value == ""
	})
	return value
}

func extractGenres(doc *goquery.Document) []string {
	genres := make([]string, 0)
	seen := make(map[string]bool)
	add := func(v string) {
		if v = scraperutil.CleanString(v); v != "" && !seen[v] {
			seen[v] = true
			genres = append(genres, v)
		}
	}
	forEachTableCell(doc, "ジャンル：", func(td *goquery.Selection, detailData bool) bool {
		td.Find("a").Each(func(_ int, link *goquery.Selection) { add(link.Text()) })
		if detailData && len(genres) == 0 {
			add(td.Text())
		}
		return true
	})
	return genres
}

func extractActresses(doc *goquery.Document) []models.ActressInfo {
	actresses := make([]models.ActressInfo, 0)
	seen := make(map[string]bool)
	add := func(raw string) {
		if name := scraperutil.StripPerformerProfile(raw); name != "" && !seen[name] {
			seen[name] = true
			actresses = append(actresses, createActressInfo(name))
		}
	}
	forEachTableCell(doc, "出演：", func(td *goquery.Selection, _ bool) bool {
		links := td.Find("a")
		links.Each(func(_ int, link *goquery.Selection) { add(link.Text()) })
		// Amateur titles credit the performer as plain text instead of a link.
		if text := td.Text(); links.Length() == 0 && scraperutil.HasJapanese(text) {
			add(text)
		}
		return true
	})
	return actresses
}

func createActressInfo(name string) models.ActressInfo {
	return scraperutil.ActressFromNameParts(name, false, true)
}

func extractRating(doc *goquery.Document) *models.Rating {
	if m := mgstageReviewRe.FindStringSubmatch(doc.Find("td.review").First().Text()); m != nil {
		score, _ := strconv.ParseFloat(m[1], 64)
		votes, _ := strconv.Atoi(m[2])
		if score == 0 {
			return nil
		}
		return &models.Rating{Score: score * 2, Votes: votes}
	}

	var rating float64
	doc.Find(".star_, [class*='star']").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		if raw := scraperutil.FirstRegexGroup(sel.AttrOr("class", ""), mgstageStarRe); raw != "" {
			if val, err := strconv.ParseFloat(raw, 64); err == nil {
				rating = val / 5.0
				return false
			}
		}
		return true
	})

	var votes int
	doc.Find(".review_cnt, .evaluator_cnt").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		if raw := scraperutil.FirstRegexGroup(sel.Text(), mgstageVotesRe); raw != "" {
			votes, _ = strconv.Atoi(raw)
			return false
		}
		return true
	})

	if rating > 0 || votes > 0 {
		return &models.Rating{Score: rating, Votes: votes}
	}
	return nil
}

func extractCoverURL(doc *goquery.Document) string {
	var coverURL string
	doc.Find("a.link_magnify, a.enlarge, a[href*='jacket']").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		if href, ok := sel.Attr("href"); ok && scraperutil.ContainsAny(href, ".jpg", ".png") {
			coverURL = href
		}
		return coverURL == ""
	})
	if coverURL == "" {
		if src, ok := doc.Find("img[src*='jacket'], img[src*='cover']").First().Attr("src"); ok {
			coverURL = strings.Replace(src, "ps.", "pl.", 1)
		}
	}
	if coverURL != "" {
		return scraperutil.ResolveURL(baseURL, coverURL)
	}
	return ""
}

func extractScreenshots(doc *goquery.Document) []string {
	screenshots := make([]string, 0)
	doc.Find("a.sample_image, a[href*='sample'], a[href*='screenshot']").Each(func(_ int, sel *goquery.Selection) {
		if href, ok := sel.Attr("href"); ok && scraperutil.ContainsAny(href, ".jpg", ".png") {
			screenshots = append(screenshots, scraperutil.ResolveURL(baseURL, href))
		}
	})
	return screenshots
}

func extractDescription(doc *goquery.Document) string {
	if doc == nil {
		return ""
	}
	if text := scraperutil.FirstText(doc, "p.txt.introduction", "#introduction .txt.introduction", "#introduction dd"); text != "" {
		return text
	}
	for _, selector := range []string{"meta[property='og:description']", "meta[name='Description']"} {
		if text := scraperutil.CleanString(doc.Find(selector).First().AttrOr("content", "")); text != "" && !isGenericMGStageDescription(text) {
			return text
		}
	}
	return ""
}

func cleanTitle(title string) string {
	if quoted := scraperutil.FirstRegexGroup(title, mgstageTitleQuoteRe); quoted != "" {
		return scraperutil.CleanString(quoted)
	}
	for _, sep := range []string{"：", ":", "|", "｜"} {
		if idx := strings.Index(title, sep); idx > 0 {
			title = title[:idx]
		}
	}
	title = strings.TrimSuffix(strings.TrimSuffix(title, " - MGStage"), "- MGStage")
	cleaned := scraperutil.CleanString(title)
	if isGenericMGStageTitle(cleaned) {
		return ""
	}
	return cleaned
}

func hasProductSignals(result *models.ScraperResult, tableID string) bool {
	if result == nil {
		return false
	}
	return tableID != "" || result.Runtime > 0 || result.ReleaseDate != nil ||
		result.Maker != "" || result.Label != "" || result.Series != "" ||
		len(result.Genres) > 0 || len(result.Actresses) > 0 ||
		result.CoverURL != "" || result.PosterURL != "" || len(result.ScreenshotURL) > 0
}

func mgstageIDsMatch(requestedID, parsedID string) bool {
	requested := normalizeIDForSearch(strings.TrimSpace(requestedID))
	parsed := normalizeIDForSearch(strings.TrimSpace(parsedID))
	if requested == "" || parsed == "" {
		return false
	}
	if requested == parsed {
		return true
	}
	if strings.HasSuffix(parsed, requested) {
		return mgstageDigitsOnlyRe.MatchString(parsed[:len(parsed)-len(requested)])
	}
	return false
}

func isGenericMGStageTitle(title string) bool {
	title = scraperutil.CleanString(title)
	return title != "" && (title == "エロ動画・アダルトビデオ -MGS動画＜プレステージ グループ＞" ||
		(strings.Contains(title, "MGS動画") && strings.Contains(title, "エロ動画・アダルトビデオ")))
}

func isGenericMGStageDescription(description string) bool {
	description = scraperutil.CleanString(description)
	return description != "" && strings.Contains(description, "MGS動画") &&
		scraperutil.ContainsAny(description, "エロ動画", "アダルトビデオ")
}
