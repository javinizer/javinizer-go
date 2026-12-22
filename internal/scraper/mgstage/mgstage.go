package mgstage

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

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
	mgstageVotesRe       = regexp.MustCompile(`(\d+)`)
	mgstageDigitsOnlyRe  = regexp.MustCompile(`^\d+$`)
)

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig) *scraper {
	newClient := func() *httpclient.ScraperClientResult {
		return httpclient.InitScraperClient(settings, globalProxy, globalFlareSolverr,
			httpclient.WithHeaders(httpclient.CombineHeaders(
				httpclient.StandardHTMLHeaders(),
				httpclient.UserAgentHeader(settings.UserAgent),
				map[string]string{"Accept-Language": "ja,en-US;q=0.7,en;q=0.3"},
			)),
			httpclient.WithCookies(map[string]string{
				"adc": "1",
			}),
		)
	}
	result := newClient()
	usingProxy := result.ProxyEnabled && strings.TrimSpace(result.ProxyProfile.URL) != ""

	return &scraper{
		BaseScraper:   scraperutil.NewBaseScraper("", "", settings, result),
		productClient: newClient().Client.SetRedirectPolicy(httpclient.KeepRedirectResponse),
		usingProxy:    usingProxy,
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
	if m := mgstageURLIDRe.FindStringSubmatch(urlStr); len(m) > 1 {
		return strings.ToUpper(m[1]), nil
	}
	return "", fmt.Errorf("failed to extract ID from MGStage URL")
}

func (s *scraper) ScrapeURL(ctx context.Context, rawURL string) (*models.ScraperResult, error) {
	if !s.CanHandleURL(rawURL) {
		return nil, models.NewScraperNotFoundError("MGStage", "URL not handled by MGStage scraper")
	}

	id, err := s.ExtractIDFromURL(rawURL)
	if err != nil {
		return nil, fmt.Errorf("failed to extract ID from URL: %w", err)
	}

	if err := s.RateLimiter.Wait(ctx); err != nil {
		return nil, err
	}
	resp, err := s.Client.R().SetContext(ctx).Get(rawURL)

	if err != nil {
		return nil, fmt.Errorf("failed to fetch data from MGStage: %w", err)
	}
	if resp.StatusCode() == 404 {
		return nil, models.NewScraperNotFoundError("MGStage", "page not found")
	}
	if resp.StatusCode() == 429 {
		return nil, models.NewScraperStatusError("MGStage", http.StatusTooManyRequests, "rate limited")
	}
	if resp.StatusCode() == 403 || resp.StatusCode() == 451 {
		return nil, models.NewScraperStatusError("MGStage", resp.StatusCode(), "access blocked")
	}
	if resp.StatusCode() != 200 {
		return nil, s.httpStatusError("detail", resp.StatusCode())
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(resp.String()))
	if err != nil {
		return nil, fmt.Errorf("failed to parse HTML: %w", err)
	}

	result, err := s.parseHTML(doc, rawURL)
	if err != nil {
		return nil, err
	}

	if !mgstageIDsMatch(id, result.ID) {
		return nil, models.NewScraperNotFoundError("MGStage", fmt.Sprintf("movie %s not found on MGStage", id))
	}

	return result, nil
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

	if normalized, ok := normalizeMGStageIDToken(input); ok {
		return normalized, true
	}

	return "", false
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

	letterPrefix, number := splitMGStageID(id)
	if letterPrefix != "" {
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
	searchReqURL := fmt.Sprintf(searchURL, url.QueryEscape(id))

	if err := s.RateLimiter.Wait(ctx); err != nil {
		return "", err
	}

	resp, err := s.Client.R().SetContext(ctx).Get(searchReqURL)
	if err != nil {
		return "", fmt.Errorf("failed to search MGStage: %w", err)
	}

	if resp.StatusCode() == http.StatusOK {
		foundURL := s.findProductInSearchResults(resp.String(), id)
		if foundURL != "" {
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

func (s *scraper) findProductInSearchResults(html string, id string) string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return ""
	}

	normalizedID := normalizeIDForSearch(id)
	var foundURL string

	doc.Find("a[href*='/product/product_detail/']").Each(func(i int, sel *goquery.Selection) {
		if foundURL != "" {
			return
		}

		href, _ := sel.Attr("href")

		hrefID := extractIDFromURL(href)
		if hrefID != "" && normalizeIDForSearch(hrefID) == normalizedID {
			if strings.HasPrefix(href, "/") {
				foundURL = baseURL + href
			} else {
				foundURL = href
			}
		}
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
		finalURL := resp.RawResponse.Request.URL.String()
		if !strings.Contains(finalURL, "/product/product_detail/") {
			return false, nil
		}
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(resp.String()))
	if err != nil {
		return false, fmt.Errorf("failed to parse MGStage HTML: %w", err)
	}

	return extractTableValue(doc, "品番：") != "", nil
}

func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	url, err := s.GetURL(ctx, id)
	if err != nil {
		return nil, err
	}

	if err := s.RateLimiter.Wait(ctx); err != nil {
		return nil, err
	}

	resp, err := s.Client.R().SetContext(ctx).Get(url)

	if err != nil {
		return nil, fmt.Errorf("failed to fetch data from MGStage: %w", err)
	}

	if resp.StatusCode() != 200 {
		return nil, s.httpStatusError("detail", resp.StatusCode())
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(resp.String()))
	if err != nil {
		return nil, fmt.Errorf("failed to parse HTML: %w", err)
	}

	result, err := s.parseHTML(doc, url)
	if err != nil {
		return nil, err
	}

	if !mgstageIDsMatch(id, result.ID) {
		return nil, models.NewScraperNotFoundError("MGStage", fmt.Sprintf("movie %s not found on MGStage", strings.TrimSpace(id)))
	}

	return result, nil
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

	title := doc.Find("title").Text()
	title = cleanTitle(title)
	result.Title = title
	result.OriginalTitle = title

	result.Description = extractDescription(doc)

	dateStr := extractTableValue(doc, "配信開始日：")
	if dateStr != "" {
		t, err := time.Parse("2006/01/02", dateStr)
		if err == nil {
			result.ReleaseDate = &t
		}
	}

	runtimeStr := extractTableValue(doc, "収録時間：")
	if runtimeStr != "" {
		re := regexp.MustCompile(`(\d+)\s*(?:min|分)`)
		matches := re.FindStringSubmatch(runtimeStr)
		if len(matches) > 1 {
			runtime, _ := strconv.Atoi(matches[1])
			result.Runtime = runtime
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

	result.TrailerURL = extractTrailerURL(doc, s.Client)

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
	if statusCode == 403 {
		if s.usingProxy {
			msg += " (proxy likely blocked by MGStage; disable proxy for this scraper or use a different proxy)"
		} else {
			msg += " (access blocked by MGStage)"
		}
	}
	return models.NewScraperStatusError("MGStage", statusCode, msg)
}

func normalizeIDForSearch(id string) string {
	id = strings.ToLower(id)
	id = strings.ReplaceAll(id, "-", "")
	return id
}

func splitMGStageID(id string) (letter, number string) {
	m := mgstageIDPartsStrict.FindStringSubmatch(strings.ToUpper(id))
	if len(m) == 3 {
		prefix := m[1]
		num := m[2]
		if mgstageLettersOnlyRe.MatchString(prefix) {
			return prefix, num
		}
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
	token = strings.TrimSpace(token)
	if token == "" {
		return "", false
	}

	token = strings.ReplaceAll(token, "_", "-")
	token = strings.ToUpper(token)

	if !strings.Contains(token, "-") {
		compact := strings.ReplaceAll(token, "-", "")
		m := mgstageCompactIDRe.FindStringSubmatch(compact)
		if len(m) == 3 {
			token = m[1] + "-" + m[2]
		}
	}

	if m := mgstageIDPartsStrict.FindStringSubmatch(token); len(m) == 3 {
		return m[1] + "-" + m[2], true
	}

	return "", false
}

func extractIDFromURL(url string) string {
	re := regexp.MustCompile(`/product/product_detail/([^/]+)/`)
	matches := re.FindStringSubmatch(url)
	if len(matches) > 1 {
		return strings.ToUpper(matches[1])
	}
	return ""
}

func extractTableValue(doc *goquery.Document, headerText string) string {
	var value string

	doc.Find("tr").Each(func(i int, row *goquery.Selection) {
		if value != "" {
			return
		}

		th := row.Find("th").First()
		if strings.Contains(th.Text(), headerText) {
			td := row.Find("td").First()
			value = scraperutil.CleanString(td.Text())
		}
	})

	if value == "" {
		doc.Find(".detail_data th, .detail_data td").Each(func(i int, sel *goquery.Selection) {
			if value != "" {
				return
			}

			if sel.Is("th") && strings.Contains(sel.Text(), headerText) {
				next := sel.Next()
				if next.Is("td") {
					value = scraperutil.CleanString(next.Text())
				}
			}
		})
	}

	return value
}

func extractTableLinkValue(doc *goquery.Document, headerText string) string {
	var value string

	doc.Find("tr").Each(func(i int, row *goquery.Selection) {
		if value != "" {
			return
		}

		th := row.Find("th").First()
		if strings.Contains(th.Text(), headerText) {
			link := row.Find("td a").First()
			value = scraperutil.CleanString(link.Text())
		}
	})

	if value == "" {
		doc.Find(".detail_data th").Each(func(i int, sel *goquery.Selection) {
			if value != "" {
				return
			}

			if strings.Contains(sel.Text(), headerText) {
				next := sel.Next()
				if next.Is("td") {
					link := next.Find("a").First()
					value = scraperutil.CleanString(link.Text())
				}
			}
		})
	}

	return value
}

func extractGenres(doc *goquery.Document) []string {
	genres := make([]string, 0)
	seen := make(map[string]bool)

	doc.Find("tr").Each(func(i int, row *goquery.Selection) {
		th := row.Find("th").First()
		if strings.Contains(th.Text(), "ジャンル：") {
			row.Find("td a").Each(func(j int, link *goquery.Selection) {
				genre := scraperutil.CleanString(link.Text())
				if genre != "" && !seen[genre] {
					seen[genre] = true
					genres = append(genres, genre)
				}
			})
		}
	})

	doc.Find(".detail_data th").Each(func(i int, sel *goquery.Selection) {
		if strings.Contains(sel.Text(), "ジャンル：") {
			next := sel.Next()
			if next.Is("td") {
				next.Find("a").Each(func(j int, link *goquery.Selection) {
					genre := scraperutil.CleanString(link.Text())
					if genre != "" && !seen[genre] {
						seen[genre] = true
						genres = append(genres, genre)
					}
				})
				if len(genres) == 0 {
					text := scraperutil.CleanString(next.Text())
					if text != "" && !seen[text] {
						seen[text] = true
						genres = append(genres, text)
					}
				}
			}
		}
	})

	return genres
}

func extractActresses(doc *goquery.Document) []models.ActressInfo {
	actresses := make([]models.ActressInfo, 0)
	seen := make(map[string]bool)

	doc.Find("tr").Each(func(i int, row *goquery.Selection) {
		th := row.Find("th").First()
		if strings.Contains(th.Text(), "出演：") {
			row.Find("td a").Each(func(j int, link *goquery.Selection) {
				name := scraperutil.CleanString(link.Text())
				if name == "" || seen[name] {
					return
				}
				seen[name] = true
				actresses = append(actresses, createActressInfo(name))
			})
		}
	})

	doc.Find(".detail_data th").Each(func(i int, sel *goquery.Selection) {
		if strings.Contains(sel.Text(), "出演：") {
			next := sel.Next()
			if next.Is("td") {
				next.Find("a").Each(func(j int, link *goquery.Selection) {
					name := scraperutil.CleanString(link.Text())
					if name == "" || seen[name] {
						return
					}
					seen[name] = true
					actresses = append(actresses, createActressInfo(name))
				})
			}
		}
	})

	return actresses
}

func createActressInfo(name string) models.ActressInfo {
	isJapanese := regexp.MustCompile(`\p{Han}|\p{Hiragana}|\p{Katakana}`).MatchString(name)

	actress := models.ActressInfo{}
	if isJapanese {
		actress.JapaneseName = name
	} else {
		parts := strings.Fields(name)
		if len(parts) >= 2 {
			actress.LastName = parts[0]
			actress.FirstName = parts[1]
		} else if len(parts) == 1 {
			actress.FirstName = parts[0]
		}
	}

	return actress
}

func extractRating(doc *goquery.Document) *models.Rating {
	var rating float64

	doc.Find(".star_, [class*='star']").EachWithBreak(func(i int, sel *goquery.Selection) bool {
		class, _ := sel.Attr("class")
		matches := mgstageStarRe.FindStringSubmatch(class)
		if len(matches) > 1 {
			if val, err := strconv.ParseFloat(matches[1], 64); err == nil {
				rating = val / 5.0
				return false
			}
		}
		return true
	})

	var votes int
	doc.Find(".review_cnt, .evaluator_cnt").EachWithBreak(func(i int, sel *goquery.Selection) bool {
		text := sel.Text()
		matches := mgstageVotesRe.FindStringSubmatch(text)
		if len(matches) > 1 {
			votes, _ = strconv.Atoi(matches[1])
			return false
		}
		return true
	})

	if rating > 0 || votes > 0 {
		return &models.Rating{
			Score: rating,
			Votes: votes,
		}
	}

	return nil
}

func extractCoverURL(doc *goquery.Document) string {
	var coverURL string

	doc.Find("a.link_magnify, a.enlarge, a[href*='jacket']").Each(func(i int, sel *goquery.Selection) {
		if coverURL != "" {
			return
		}

		href, exists := sel.Attr("href")
		if exists && (strings.Contains(href, ".jpg") || strings.Contains(href, ".png")) {
			coverURL = href
		}
	})

	if coverURL == "" {
		doc.Find("img[src*='jacket'], img[src*='cover']").Each(func(i int, sel *goquery.Selection) {
			if coverURL != "" {
				return
			}

			src, exists := sel.Attr("src")
			if exists {
				src = strings.Replace(src, "ps.", "pl.", 1)
				coverURL = src
			}
		})
	}

	if coverURL != "" {
		coverURL = scraperutil.ResolveURL(baseURL, coverURL)
	}

	return coverURL
}

func extractScreenshots(doc *goquery.Document) []string {
	screenshots := make([]string, 0)

	doc.Find("a.sample_image, a[href*='sample'], a[href*='screenshot']").Each(func(i int, sel *goquery.Selection) {
		href, exists := sel.Attr("href")
		if !exists {
			return
		}

		if strings.Contains(href, ".jpg") || strings.Contains(href, ".png") {
			screenshots = append(screenshots, scraperutil.ResolveURL(baseURL, href))
		}
	})

	return screenshots
}

func extractTrailerURL(doc *goquery.Document, client *resty.Client) string {
	var trailerID string

	doc.Find("iframe, a[href*='sample'], a[href*='trailer']").Each(func(i int, sel *goquery.Selection) {
		if trailerID != "" {
			return
		}

		src, exists := sel.Attr("src")
		if !exists {
			src, exists = sel.Attr("href")
		}

		if !exists {
			return
		}

		re := regexp.MustCompile(`(?:video|sample)[=/]([a-zA-Z0-9_-]+)`)
		matches := re.FindStringSubmatch(src)
		if len(matches) > 1 {
			trailerID = matches[1]
		}
	})

	if trailerID == "" {
		return ""
	}

	return ""
}

func extractDescription(doc *goquery.Document) string {
	if doc == nil {
		return ""
	}

	selectors := []string{
		"p.txt.introduction",
		"#introduction .txt.introduction",
		"#introduction dd",
	}

	for _, selector := range selectors {
		text := scraperutil.CleanString(doc.Find(selector).First().Text())
		if text != "" {
			return text
		}
	}

	for _, selector := range []string{"meta[property='og:description']", "meta[name='Description']"} {
		content, exists := doc.Find(selector).First().Attr("content")
		if !exists {
			continue
		}
		text := scraperutil.CleanString(content)
		if text != "" && !isGenericMGStageDescription(text) {
			return text
		}
	}

	return ""
}

func cleanTitle(title string) string {
	re := regexp.MustCompile(`「([^」]+)」`)
	matches := re.FindStringSubmatch(title)
	if len(matches) > 1 {
		return scraperutil.CleanString(matches[1])
	}

	if idx := strings.Index(title, "："); idx > 0 {
		title = title[:idx]
	}

	if idx := strings.Index(title, ":"); idx > 0 {
		title = title[:idx]
	}

	title = strings.Split(title, "|")[0]
	title = strings.Split(title, "｜")[0]

	title = strings.TrimSuffix(title, " - MGStage")
	title = strings.TrimSuffix(title, "- MGStage")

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

	if tableID != "" {
		return true
	}

	if result.Runtime > 0 || result.ReleaseDate != nil {
		return true
	}
	if result.Maker != "" || result.Label != "" || result.Series != "" {
		return true
	}
	if len(result.Genres) > 0 || len(result.Actresses) > 0 {
		return true
	}
	if result.CoverURL != "" || result.PosterURL != "" || len(result.ScreenshotURL) > 0 {
		return true
	}

	return false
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
		prefix := parsed[:len(parsed)-len(requested)]
		if mgstageDigitsOnlyRe.MatchString(prefix) {
			return true
		}
	}
	return false
}

func isGenericMGStageTitle(title string) bool {
	title = scraperutil.CleanString(title)
	if title == "" {
		return false
	}

	if title == "エロ動画・アダルトビデオ -MGS動画＜プレステージ グループ＞" {
		return true
	}

	return strings.Contains(title, "MGS動画") && strings.Contains(title, "エロ動画・アダルトビデオ")
}

func isGenericMGStageDescription(description string) bool {
	description = scraperutil.CleanString(description)
	if description == "" {
		return false
	}

	return strings.Contains(description, "MGS動画") &&
		(strings.Contains(description, "エロ動画") || strings.Contains(description, "アダルトビデオ"))
}
