package jav321

import (
	"context"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

const defaultBaseURL = "https://jp.jav321.com"

var (
	idHyphenRegex    = regexp.MustCompile(`(?i)\b([A-Za-z0-9]*[A-Za-z][A-Za-z0-9]*-\d+[A-Za-z]*)\b`)
	leadingIDRegex   = regexp.MustCompile(`(?i)^[A-Za-z0-9]*[A-Za-z][A-Za-z0-9]*-\d+[A-Za-z]*(?:\s+|$)`)
	trailingIDRegex  = regexp.MustCompile(`(?i)(?:^|\s+)[A-Za-z0-9]*[A-Za-z][A-Za-z0-9]*-\d+[A-Za-z]*$`)
	runtimeRegex     = regexp.MustCompile(`(\d+)\s*(?:minutes|min|分)?`)
	releaseDateRegex = regexp.MustCompile(`(\d{4}-\d{2}-\d{2})`)
	linkRegex        = regexp.MustCompile(`(?is)<a[^>]*>(.*?)</a>`)
	idLabels         = []string{"品番", "識別碼", "识别码", "ID"}
)

type scraper struct {
	scraperutil.BaseScraper
}

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig) *scraper {
	return &scraper{
		BaseScraper: scraperutil.NewHTMLBaseScraper("Jav321", defaultBaseURL, "ja,en-US;q=0.8,en;q=0.6", settings, globalProxy, globalFlareSolverr),
	}
}

func (s *scraper) Name() string { return "jav321" }

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.Settings, "jav321.com")
}

func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	id, err := scraperutil.TrimMovieID(id)
	if err != nil {
		return "", err
	}
	if scraperutil.IsHTTPURL(id) {
		return id, nil
	}

	if err := s.RateLimiter.Wait(ctx); err != nil {
		return "", err
	}
	resp, err := s.Client.R().SetContext(ctx).SetFormData(map[string]string{"sn": id}).Post(s.BaseURL + "/search")
	if err != nil {
		return "", fmt.Errorf("failed to search Jav321: %w", err)
	}
	if resp.StatusCode() < 200 || resp.StatusCode() >= 400 {
		return "", models.NewScraperStatusError("Jav321", resp.StatusCode(), fmt.Sprintf("Jav321 search returned status code %d", resp.StatusCode()))
	}

	if raw := resp.RawResponse; raw != nil && raw.Request != nil && raw.Request.URL != nil {
		if finalURL := raw.Request.URL.String(); strings.Contains(finalURL, "/video/") {
			if pathID := videoIDFromPath(raw.Request.URL.Path); scraperutil.MovieIDsConflict(pathID, id) {
				return "", models.NewScraperNotFoundError("Jav321", fmt.Sprintf("Jav321 search for %s redirected to %s", id, pathID))
			}
			return finalURL, nil
		}
	}

	doc, err := scraperutil.ParseHTMLDocument(resp.String(), "failed to parse Jav321 search page")
	if err != nil {
		return "", err
	}

	picker := scraperutil.NewMovieIDPicker(id)
	doc.Find("a[href*='/video/']").Each(func(_ int, a *goquery.Selection) {
		href := strings.TrimSpace(a.AttrOr("href", ""))
		if href == "" {
			return
		}
		cand := extractID(scraperutil.CleanString(a.Parent().Text()))
		if cand == "" {
			cand = scraperutil.ExtractHyphenOrCompactID(a.Text())
		}
		pathID := ""
		if u, err := url.Parse(href); err == nil {
			pathID = videoIDFromPath(u.Path)
		}
		picker.Offer(scraperutil.ResolveURL(s.BaseURL, href), cand, pathID)
	})

	if found, ok := picker.Pick(); ok {
		return found, nil
	}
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
	if sn := u.Query().Get("sn"); sn != "" {
		return strings.ToUpper(sn), nil
	}
	return "", fmt.Errorf("failed to extract ID from URL")
}

func videoIDFromPath(path string) string {
	if id, ok := strings.CutPrefix(strings.Trim(path, "/"), "video/"); ok {
		return strings.ToUpper(id)
	}
	return ""
}

func isASCIIDigit(b byte) bool { return b >= '0' && b <= '9' }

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

	var id string
	if u, err := url.Parse(rawURL); err == nil {
		id = videoIDFromPath(u.Path)
	}
	if id == "" {
		return nil, models.NewScraperNotFoundError("Jav321", "URL is not a direct video page")
	}

	doc, _, err := s.FetchDocument(ctx, rawURL, "Jav321", true)
	if err != nil {
		return nil, err
	}

	return parseDetailPage(doc, rawURL, id), nil
}

func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.Enabled {
		return nil, fmt.Errorf("Jav321 scraper is disabled")
	}

	detailURL, err := s.GetURL(ctx, id)
	if err != nil {
		return nil, err
	}

	doc, _, err := s.FetchDetailDocument(ctx, detailURL, "Jav321", "", true)
	if err != nil {
		return nil, err
	}

	result := parseDetailPage(doc, detailURL, id)
	if pageID := detailPageID(doc, result); !scraperutil.IsHTTPURL(id) && scraperutil.MovieIDsConflict(pageID, id) {
		return nil, models.NewScraperNotFoundError("Jav321", fmt.Sprintf("Jav321 page is %s, not %s", pageID, id))
	}
	return result, nil
}

func detailPageID(doc *goquery.Document, result *models.ScraperResult) string {
	htmlText, _ := doc.Html()
	if fields := strings.Fields(extractLabeledValue(htmlText, idLabels)); len(fields) > 0 {
		return fields[0]
	}
	return result.ID
}

// ParseHTML parses a JAV321 detail page from a goquery.Document.
func ParseHTML(doc *goquery.Document, sourceURL string) *models.ScraperResult {
	return parseDetailPage(doc, sourceURL, "")
}

func parseDetailPage(doc *goquery.Document, sourceURL, fallbackID string) *models.ScraperResult {
	result := &models.ScraperResult{
		Source:           "jav321",
		SourceURL:        sourceURL,
		Language:         "ja",
		ShouldCropPoster: true,
	}

	htmlText, _ := doc.Html()
	heading := doc.Find(".panel-heading h3").First()
	rawHeading := scraperutil.CleanString(heading.Text())
	// The nested <small> repeats the ID and cast after the title.
	titleNode := heading.Clone()
	titleNode.Find("small").Remove()
	titleText := scraperutil.CleanString(titleNode.Text())

	if id := extractLabeledValue(htmlText, idLabels); id != "" {
		result.ID = strings.ToUpper(scraperutil.ExtractHyphenOrCompactID(id))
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

	if titleText != "" {
		result.Title = stripTitleID(titleText, result.ID)
		if pageID != "" && pageID != result.ID {
			result.Title = stripTitleID(result.Title, pageID)
		}
		result.OriginalTitle = result.Title
	}
	if result.Title == "" {
		result.Title = stripTrailingSiteName(scraperutil.FirstValue(doc,
			scraperutil.AttrSelector{Selector: "meta[property='og:title']", Attr: "content"},
			scraperutil.AttrSelector{Selector: "title"},
		))
		result.OriginalTitle = result.Title
	}
	if result.ID == "" {
		result.ID = preferPrefixedVideoPathID(sourceURL, extractHyphenID(result.Title))
		result.ContentID = result.ID
	}

	if dateRaw := extractLabeledValue(htmlText, []string{"発売日", "配信開始日", "日期", "date"}); dateRaw != "" {
		if m := releaseDateRegex.FindStringSubmatch(dateRaw); len(m) > 1 {
			result.ReleaseDate = scraperutil.ParseDate(m[1])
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
	result.Rating = extractRating(htmlText)
	result.Genres = extractGenres(doc)
	result.Actresses = extractActresses(htmlText)
	result.CoverURL = extractCoverURL(doc, sourceURL)
	result.PosterURL = result.CoverURL
	result.ScreenshotURL = extractScreenshotURLs(doc, sourceURL)
	result.TrailerURL = extractTrailerURL(doc, sourceURL)
	scraperutil.EnsureTitle(result)

	return result
}

func extractLabeledSection(htmlText, label, endPattern string) string {
	re := regexp.MustCompile(`(?is)<b>\s*` + regexp.QuoteMeta(label) + `\s*</b>\s*:\s*(.*?)` + endPattern)
	if m := re.FindStringSubmatch(htmlText); len(m) > 1 {
		return m[1]
	}
	return ""
}

func extractLabeledValue(htmlText string, labels []string) string {
	for _, label := range labels {
		if section := extractLabeledSection(htmlText, label, `<br`); section != "" {
			return scraperutil.CleanString(scraperutil.StripTags(section))
		}
	}
	return ""
}

func extractLabeledAnchorValue(htmlText string, labels []string) string {
	for _, label := range labels {
		if section := extractLabeledSection(htmlText, label, `(?:<br|</div>|</p>|$)`); section != "" {
			if a := linkRegex.FindStringSubmatch(section); len(a) > 1 {
				return scraperutil.CleanString(scraperutil.StripTags(a[1]))
			}
		}
	}
	return ""
}

func extractRating(htmlText string) *models.Rating {
	score, err := strconv.ParseFloat(extractLabeledValue(htmlText, []string{"平均評価"}), 64)
	if err != nil || score <= 0 {
		return nil
	}
	return &models.Rating{Score: score * 2}
}

func extractDescription(doc *goquery.Document, htmlText string) string {
	plot := doc.Find(".panel-body > .row > .col-md-12").FilterFunction(func(_ int, s *goquery.Selection) bool {
		return s.Find("a, img, ins, script, video").Length() == 0 && isUsableDescription(s.Text())
	}).First()
	for _, candidate := range []string{
		scraperutil.CleanString(plot.Text()),
		scraperutil.CleanString(doc.Find("meta[name='description']").AttrOr("content", "")),
		scraperutil.CleanString(doc.Find("meta[property='og:description']").AttrOr("content", "")),
		extractLabeledValue(htmlText, []string{"説明", "介紹", "介绍", "内容", "description"}),
	} {
		if isUsableDescription(candidate) {
			return candidate
		}
	}
	return ""
}

func isUsableDescription(v string) bool {
	v = scraperutil.CleanString(v)
	if len(v) < 20 {
		return false
	}
	return !scraperutil.ContainsAny(strings.ToLower(v),
		"adsbyjuicy", "adzone", "juicyads", "jads.js", "adxadserv",
		"window.ads", "videojs(", "$(document", "function(", "push({'adzone'",
	)
}

func extractGenres(doc *goquery.Document) []string {
	return scraperutil.CollectTexts(doc.Selection, "a[href*='/genre/']")
}

func extractActresses(htmlText string) []models.ActressInfo {
	seen := map[string]bool{}
	out := make([]models.ActressInfo, 0)

	labels := []string{"出演者", "女優", "女优", "演員", "演员", "actress", "actor"}
	names := extractLabeledAnchorValues(htmlText, labels)
	if len(names) == 0 {
		if raw := extractLabeledValue(htmlText, labels); raw != "" {
			names = splitValues(html.UnescapeString(raw))
		}
	}

	for _, rawName := range names {
		name := scraperutil.StripPerformerProfile(rawName)
		if name == "" || seen[name] || len(name) > 80 {
			continue
		}
		seen[name] = true
		if scraperutil.HasJapanese(name) {
			name = strings.NewReplacer("（", "(", "）", ")").Replace(name)
		}
		out = append(out, scraperutil.ActressFromName(name))
	}

	return out
}

func extractLabeledAnchorValues(htmlText string, labels []string) []string {
	seen := map[string]bool{}
	values := make([]string, 0)
	add := func(raw string) {
		if v := scraperutil.CleanString(raw); v != "" && !seen[v] {
			seen[v] = true
			values = append(values, v)
		}
	}

	for _, label := range labels {
		section := extractLabeledSection(htmlText, label, `<br`)
		if section == "" {
			continue
		}
		for _, match := range linkRegex.FindAllStringSubmatch(section, -1) {
			add(html.UnescapeString(scraperutil.StripTags(match[1])))
		}
		if len(values) == 0 {
			for _, v := range splitValues(scraperutil.StripPerformerProfile(html.UnescapeString(scraperutil.StripTags(section)))) {
				add(v)
			}
		}
	}

	return values
}

func splitValues(raw string) []string {
	return scraperutil.SplitDelimited(raw, func(r rune) bool {
		return r == ',' || r == '、' || r == '/' || r == '|' || r == '・' || r == '&' || unicode.IsSpace(r)
	})
}

func extractCoverURL(doc *goquery.Document, base string) string {
	return scraperutil.FirstResolvedURL(doc, base,
		scraperutil.AttrSelector{Selector: "a[href*='/snapshot/'] img[src]", Attr: "src"},
		scraperutil.AttrSelector{Selector: "meta[property='og:image']", Attr: "content"},
	)
}

func extractScreenshotURLs(doc *goquery.Document, base string) []string {
	if urls := scraperutil.CollectResolvedURLs(doc.Selection, base, "a[href*='/snapshot/'] img[src]", "src", nil); len(urls) > 0 {
		return urls
	}
	return scraperutil.CollectResolvedURLs(doc.Selection, base, "a[href*='/snapshot/']", "href", nil)
}

// extractTrailerURL returns the page's sample video. JAV321 still links DMM samples on
// awscc3001.r18.com, which no longer serves them; DMM hosts the same paths on cc3001.dmm.co.jp.
func extractTrailerURL(doc *goquery.Document, base string) string {
	trailerURL := scraperutil.FirstResolvedURL(doc, base, scraperutil.AttrSelector{Selector: "video source[src]", Attr: "src"})
	return strings.Replace(trailerURL, "://awscc3001.r18.com/", "://cc3001.dmm.co.jp/", 1)
}

func extractHyphenID(v string) string {
	if m := idHyphenRegex.FindStringSubmatch(strings.TrimSpace(v)); len(m) > 1 {
		return strings.ToUpper(m[1])
	}
	return ""
}

func extractID(v string) string { return scraperutil.ExtractHyphenOrCompactID(v) }

func stripTrailingID(title string) string {
	title = leadingIDRegex.ReplaceAllString(scraperutil.CleanString(title), "")
	return scraperutil.CleanString(trailingIDRegex.ReplaceAllString(title, ""))
}

func stripTitleID(title, movieID string) string {
	title = stripTrailingID(title)
	movieID = strings.TrimSpace(movieID)
	if movieID == "" {
		return title
	}
	idPat := regexp.QuoteMeta(movieID)
	title = regexp.MustCompile(`(?i)^`+idPat+`(?:\s+|$)`).ReplaceAllString(title, "")
	title = regexp.MustCompile(`(?i)(?:^|\s+)`+idPat+`$`).ReplaceAllString(title, "")
	return scraperutil.CleanString(title)
}

func stripTrailingSiteName(v string) string {
	return scraperutil.StripSiteSuffixes(v, " - JAV321", " | JAV321", " - Jav321")
}
