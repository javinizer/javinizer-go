package aventertainment

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

const defaultBaseURL = "https://www.aventertainments.com"

var (
	itemTagRe         = regexp.MustCompile(`(?is)<span class="tag-title">\s*([^<]+?)\s*</span>`)
	trailerURLRe      = regexp.MustCompile(`https?://[^"'\s<>]+\.m3u8`)
	downloadPrefixRe  = regexp.MustCompile(`(?i)^DL([a-z0-9].*)$`)
	tokenSplitRegex   = regexp.MustCompile(`[^\w-]+`)
	standardIDRegex   = regexp.MustCompile(`(?i)^([a-z0-9]*[a-z][a-z0-9]*[-_]\d{2,8}(?:[-_]?[a-z]{1,3})?)$`)
	multiPartIDRegex  = regexp.MustCompile(`(?i)^([a-z0-9]*[a-z][a-z0-9]*[-_][a-z0-9]{1,8}[-_]\d{2,8}(?:[-_]?[a-z]{1,3})?)$`)
	compactIDRegex    = regexp.MustCompile(`(?i)^(\d{0,4}[a-z]{2,12}\d{2,8}[a-z]{0,3}|[a-z]\d{3,8})$`)
	onePondoRegex     = regexp.MustCompile(`(?i)^1pon[_-](\d{6})[_-](\d{3})$`)
	onePondoDateIDRe  = regexp.MustCompile(`(?i)(?:^|[^0-9])(\d{6})[_-](\d{3})(?:[^0-9]|$)`)
	caribRegex        = regexp.MustCompile(`(?i)^carib(?:bean)?[_-](\d{6})[_-](\d{3})$`)
	runtimeClockRe    = regexp.MustCompile(`(\d{1,2}):(\d{2})(?::\d{2})?`)
	runtimeMinuteRe   = regexp.MustCompile(`(?i)(\d{1,3})\s*(?:min|minutes|分)`)
	runtimeLabelRe    = regexp.MustCompile(`(?is)(?:収録時間|再生時間|runtime|running\s*time)\s*</span>\s*<span class="value">\s*([^<]+)`)
	runtimeApxRe      = regexp.MustCompile(`(?is)Apx\.?\s*(\d{1,3})\s*Min`)
	runtimeDigitsRe   = regexp.MustCompile(`(\d{1,3})`)
	dateRegex         = regexp.MustCompile(`(\d{1,2}/\d{1,2}/\d{4}|\d{4}-\d{2}-\d{2}|\d{4}/\d{2}/\d{2})`)
	screenshotLargeRe = regexp.MustCompile(`(?is)href='([^']+/vodimages/screenshot/large/[^']+\.(?:jpg|webp))'`)
	bonusAttrRe       = regexp.MustCompile(`(?is)(?:href|src|data-src|data-original)=['"]([^'"]+/vodimages/gallery/large/[A-Za-z0-9_-]+/\d{2,4}\.(?:jpg|jpeg|png|webp))['"]`)
	bonusPathRe       = regexp.MustCompile(`(?i)/vodimages/gallery/large/[a-z0-9_-]+/\d{2,4}\.(jpg|jpeg|png|webp)$`)
	ppvLangJaRe       = regexp.MustCompile(`/ppv/(\d+)/1/1/new_detail`)
	ppvLangEnRe       = regexp.MustCompile(`/ppv/(\d+)/2/1/new_detail`)
	infoLabelReplacer = strings.NewReplacer(" ", "", "\u3000", "", ":", "", "：", "", "-", "", "_", "", "#", "")

	candidateIDPatterns = []*regexp.Regexp{
		itemTagRe,
		regexp.MustCompile(`(?is)item_no=([A-Za-z0-9_-]+)`),
		regexp.MustCompile(`(?is)vodimages/(?:x?large|screenshot/large|gallery/large)/([A-Za-z0-9_-]+)`),
		regexp.MustCompile(`(?is)(?:Product\s*ID|品番|品號|识别码|識別碼)\s*[:：]?\s*([A-Za-z0-9_-]+)`),
	}
	dateHTMLPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?is)(?:発売日|配信日|release(?:\s*date)?)\s*</span>\s*<span class="value">\s*([^<]+)`),
		regexp.MustCompile(`(?is)<span class="value">\s*(\d{1,2}/\d{1,2}/\d{4}|\d{4}/\d{2}/\d{2}|\d{4}-\d{2}-\d{2})`),
		regexp.MustCompile(`(?is)(\d{1,2}/\d{1,2}/\d{4}|\d{4}/\d{2}/\d{2}|\d{4}-\d{2}-\d{2})`),
	}
	makerHTMLPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?is)<span class="title">\s*Studio\s*</span>\s*<span class="value">\s*<a[^>]*>([^<]+)</a>`),
		regexp.MustCompile(`(?is)<span class="title">\s*スタジオ\s*</span>\s*<span class="value">\s*<a[^>]*>([^<]+)</a>`),
		regexp.MustCompile(`(?is)/ppv/studio\?[^"']*["'][^>]*>\s*([^<]+)\s*</a>`),
		regexp.MustCompile(`(?is)studio_products\.aspx\?StudioID=.*?>([^<]+)</a>`),
		regexp.MustCompile(`(?is)ppv_studioproducts.*?>([^<]+)</a>`),
	}
	posterHTMLPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?is)vodimages/xlarge/[A-Za-z0-9._-]+\.(?:jpg|webp)`),
		regexp.MustCompile(`(?is)<meta property="og:image" content="([^"]+)"`),
	}
	coverHTMLPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?is)class='lightbox'\s+href='([^']+/vodimages/gallery/large/[^']+\.(?:jpg|webp))'`),
		regexp.MustCompile(`(?is)vodimages/gallery/large/[A-Za-z0-9._/-]+\.(?:jpg|webp)`),
		regexp.MustCompile(`(?is)vodimages/xlarge/[A-Za-z0-9._/-]+\.(?:jpg|webp)`),
		regexp.MustCompile(`(?is)<meta property="og:image" content="([^"]+)"`),
	}
)

type scraper struct {
	scraperutil.BaseScraper
	language    string
	scrapeBonus bool
}

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig) *scraper {
	return &scraper{
		BaseScraper: scraperutil.NewHTMLBaseScraper("AVEntertainment", defaultBaseURL, "en-US,en;q=0.9,ja;q=0.8", settings, globalProxy, globalFlareSolverr),
		language:    scraperutil.NormalizeLanguage(settings.Language),
		scrapeBonus: settings.ScrapeBonusScreens,
	}
}

func (s *scraper) Name() string { return "aventertainment" }

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.Settings, "aventertainments.com")
}

func (s *scraper) CanHandleURL(rawURL string) bool {
	return scraperutil.URLMatchesHost(rawURL, "aventertainments.com")
}

func (s *scraper) ExtractIDFromURL(urlStr string) (string, error) {
	u, err := url.Parse(urlStr)
	if err != nil {
		return "", fmt.Errorf("failed to parse URL: %w", err)
	}
	if itemNo := u.Query().Get("item_no"); itemNo != "" {
		return extractID(itemNo), nil
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if len(parts[i]) > 3 {
			if extracted := extractID(parts[i]); extracted != "" {
				return extracted, nil
			}
			if _, err := strconv.Atoi(parts[i]); err == nil {
				return parts[i], nil
			}
		}
	}
	return "", fmt.Errorf("failed to extract ID from AVEntertainment URL")
}

func (s *scraper) ScrapeURL(ctx context.Context, rawURL string) (*models.ScraperResult, error) {
	if !s.CanHandleURL(rawURL) {
		return nil, models.NewScraperNotFoundError("AVEntertainment", "URL not handled by AVEntertainment scraper")
	}

	id, err := s.ExtractIDFromURL(rawURL)
	if err != nil {
		logging.Debugf("AVEntertainment: URL ID extraction failed, falling back to HTML parsing: %v", err)
		id = ""
	}

	detailURL := s.applyLanguage(rawURL)
	doc, html, err := s.FetchDocument(ctx, detailURL, "AVEntertainment", true)
	if err != nil {
		return nil, err
	}

	return parseDetailPage(doc, html, detailURL, id, s.language, s.scrapeBonus), nil
}

func (s *scraper) ResolveSearchQuery(input string) (string, bool) {
	norm := normalizeResolverInput(input)
	if norm == "" {
		return "", false
	}

	if m := onePondoRegex.FindStringSubmatch(norm); len(m) == 3 {
		return "1pon_" + m[1] + "_" + m[2], true
	}
	if m := caribRegex.FindStringSubmatch(norm); len(m) == 3 {
		return "carib_" + m[1] + "_" + m[2], true
	}
	if idx := onePondoDateIDRe.FindStringSubmatchIndex(norm); len(idx) == 6 {
		datePart, seqPart := norm[idx[2]:idx[3]], norm[idx[4]:idx[5]]
		if strings.Contains(norm, "carib") {
			return "carib_" + datePart + "_" + seqPart, true
		}
		if strings.Contains(norm, "1pon") || strings.Contains(norm, "1pondo") || idx[2] == 0 {
			return "1pon_" + datePart + "_" + seqPart, true
		}
	}

	return "", false
}

func (s *scraper) probeHTML(ctx context.Context, targetURL string) (string, bool, bool, error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", false, true, ctxErr
	}
	html, status, err := scraperutil.FetchHTML(ctx, s.RateLimiter, s.Client, targetURL, "AVEntertainment", true)
	if err != nil || status != http.StatusOK {
		abort, probeErr := scraperutil.ClassifyProbeError(ctx, "AVEntertainment", status, err)
		return "", false, abort, probeErr
	}
	return html, true, false, nil
}

func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	id, err := scraperutil.TrimMovieID(id)
	if err != nil {
		return "", err
	}
	if scraperutil.IsHTTPURL(id) {
		return s.applyLanguage(id), nil
	}

	searchEndpoints := []string{
		fmt.Sprintf("/ppv/search?keyword=%s&searchby=keyword", url.QueryEscape(id)),
		fmt.Sprintf("/ppv/search?keyword=%s", url.QueryEscape(id)),
	}

	candidateSet := map[string]struct{}{}
	candidateOrder := make([]string, 0, 8)
	hadOK := false
	var lastErr error
	for _, endpoint := range searchEndpoints {
		html, ok, abort, probeErr := s.probeHTML(ctx, s.applyLanguage(s.BaseURL+endpoint))
		if abort {
			return "", probeErr
		}
		if !ok {
			if probeErr != nil {
				lastErr = probeErr
			}
			continue
		}
		hadOK = true
		for _, link := range extractDetailLinks(html, s.BaseURL) {
			if _, exists := candidateSet[link]; !exists {
				candidateSet[link] = struct{}{}
				candidateOrder = append(candidateOrder, link)
			}
		}
	}

	if len(candidateOrder) == 0 {
		if !hadOK && lastErr != nil {
			return "", lastErr
		}
		return "", models.NewScraperNotFoundError("AVEntertainment", fmt.Sprintf("movie %s not found on AVEntertainment", id))
	}

	want := extractID(id)
	if want == "" {
		want = id
	}
	picker := scraperutil.NewMovieIDPicker(want)
	maxInspect := min(len(candidateOrder), 12)

	inspectedOK := false
	var inspectErr error
	for i := 0; i < maxInspect; i++ {
		candidate := candidateOrder[i]
		html, ok, abort, probeErr := s.probeHTML(ctx, candidate)
		if abort {
			return "", probeErr
		}
		if !ok {
			if probeErr != nil {
				inspectErr = probeErr
			}
			continue
		}
		inspectedOK = true
		candidateID := extractCandidateID(html)
		if candidateID == "" {
			candidateID = extractID(candidate)
		}
		if scraperutil.MatchMovieID(candidateID, want) == scraperutil.MovieIDExact {
			return s.applyLanguage(candidate), nil
		}
		picker.Offer(candidate, candidateID)
	}

	if found, ok := picker.Pick(); ok {
		return s.applyLanguage(found), nil
	}
	if !inspectedOK && inspectErr != nil {
		return "", inspectErr
	}
	return "", models.NewScraperNotFoundError("AVEntertainment", fmt.Sprintf("movie %s not found on AVEntertainment", id))
}

func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.Enabled {
		return nil, fmt.Errorf("AVEntertainment scraper is disabled")
	}

	detailURL, err := s.GetURL(ctx, id)
	if err != nil {
		return nil, err
	}

	doc, html, err := s.FetchDetailDocument(ctx, detailURL, "AVEntertainment", "", true)
	if err != nil {
		return nil, err
	}

	return parseDetailPage(doc, html, detailURL, id, s.language, s.scrapeBonus), nil
}

// ParseHTML parses an AV Entertainment detail page from a goquery.Document and the original raw HTML string.
func ParseHTML(doc *goquery.Document, html, sourceURL, language string, scrapeBonus bool) *models.ScraperResult {
	return parseDetailPage(doc, html, sourceURL, "", language, scrapeBonus)
}

func (s *scraper) ParseHTML(doc *goquery.Document, sourceURL string) (*models.ScraperResult, error) {
	html, err := doc.Html()
	if err != nil {
		return nil, fmt.Errorf("aventertainment: failed to render document to HTML: %w", err)
	}
	return ParseHTML(doc, html, sourceURL, s.language, s.scrapeBonus), nil
}

func parseDetailPage(doc *goquery.Document, html, sourceURL, fallbackID, language string, scrapeBonus bool) *models.ScraperResult {
	result := &models.ScraperResult{
		Source:           "aventertainment",
		SourceURL:        sourceURL,
		Language:         language,
		ShouldCropPoster: true,
	}

	detail := extractDetailInfo(doc)

	id := extractID(detail.ProductID)
	if id == "" {
		id = extractID(stripDownloadPrefix(doc.Find("span.tag-title").First().Text()))
	}
	if id == "" {
		id = extractCandidateID(html)
	}
	if id == "" {
		id = extractID(sourceURL)
	}
	if id == "" {
		id = strings.TrimSpace(fallbackID)
	}
	result.ID = strings.ToUpper(strings.ReplaceAll(id, "_", "-"))
	result.ContentID = result.ID

	title := scraperutil.CleanString(detail.Title)
	if title == "" {
		title = scraperutil.FirstValue(doc,
			scraperutil.AttrSelector{Selector: ".section-title h1, .section-title h2, .section-title h3"},
			scraperutil.AttrSelector{Selector: "title"},
			scraperutil.AttrSelector{Selector: "meta[property='og:title']", Attr: "content"},
		)
	}
	result.Title = stripSiteSuffix(title)
	result.OriginalTitle = result.Title

	dateRaw := scraperutil.CleanString(detail.ReleaseDateRaw)
	if dateRaw == "" {
		dateRaw = findDate(html)
	}
	if dateRaw != "" {
		result.ReleaseDate = parseDate(dateRaw)
	}

	runtimeRaw := scraperutil.CleanString(detail.RuntimeRaw)
	if runtimeRaw == "" {
		runtimeRaw = findRuntime(html)
	}
	if runtimeRaw != "" {
		result.Runtime = parseRuntime(runtimeRaw)
	}

	result.Maker = scraperutil.CleanString(detail.Studio)
	if result.Maker == "" {
		result.Maker = scraperutil.CleanString(findMaker(html))
	}
	result.Series = detail.Series
	result.Description = extractDescription(doc)
	result.Genres = detail.Categories
	if len(result.Genres) == 0 {
		result.Genres = extractGenres(doc.Selection)
	}
	result.Actresses = detail.Actresses
	if len(result.Actresses) == 0 {
		result.Actresses = extractActresses(doc.Selection)
	}

	posterURL := extractPosterURL(doc, html, sourceURL)
	if posterURL == "" {
		posterURL = extractCoverURL(doc, html, sourceURL)
	}
	result.PosterURL = posterURL
	result.CoverURL = posterURL
	result.ScreenshotURL = extractScreenshotURLs(doc, html, sourceURL, scrapeBonus)
	result.TrailerURL = trailerURLRe.FindString(html)
	scraperutil.EnsureTitle(result)

	return result
}

func extractDetailLinks(html, base string) []string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return nil
	}
	return scraperutil.CollectResolvedURLs(doc.Selection, base, "a[href]", "href", func(raw, _ string) bool {
		return scraperutil.ContainsAny(raw, "/ppv/detail", "new_detail", "product_lists")
	})
}

func extractCandidateID(html string) string {
	for _, re := range candidateIDPatterns {
		if m := re.FindStringSubmatch(html); len(m) > 1 {
			raw := scraperutil.CleanString(m[1])
			if re == itemTagRe {
				raw = stripDownloadPrefix(raw)
			}
			if id := extractID(raw); id != "" {
				return id
			}
		}
	}
	return ""
}

// stripDownloadPrefix removes the "DL" that AV Entertainment puts straight in front of the real ID
// in a download's item number, as in "DLSMBD-115".
func stripDownloadPrefix(item string) string {
	item = scraperutil.CleanString(item)
	if bare := scraperutil.FirstRegexGroup(item, downloadPrefixRe); extractID(bare) != "" {
		return bare
	}
	return item
}

func findDate(html string) string {
	return scraperutil.FirstRegexGroup(html, dateHTMLPatterns...)
}

func parseDate(raw string) *time.Time {
	if token := dateRegex.FindString(raw); token != "" {
		raw = token
	}
	return scraperutil.ParseDate(strings.ReplaceAll(raw, "/", "-"))
}

func findRuntime(html string) string {
	for _, re := range []*regexp.Regexp{runtimeLabelRe, runtimeClockRe, runtimeMinuteRe, runtimeApxRe} {
		if m := re.FindStringSubmatch(html); len(m) > 1 {
			return m[0]
		}
	}
	return ""
}

func parseRuntime(raw string) int {
	raw = scraperutil.CleanString(raw)
	if mins, ok := scraperutil.ParseClockMinutes(raw, false, false); ok {
		return mins
	}
	if match := scraperutil.FirstRegexGroup(raw, runtimeMinuteRe, runtimeDigitsRe); match != "" {
		if v, err := strconv.Atoi(match); err == nil {
			return v
		}
	}
	return 0
}

func findMaker(html string) string {
	return scraperutil.FirstRegexGroup(html, makerHTMLPatterns...)
}

func extractDescription(doc *goquery.Document) string {
	if block := doc.Find(".product-description").First(); block.Length() > 0 {
		clone := block.Clone()
		clone.Find("script,style,a[data-toggle='collapse'],a[data-target],.text-black a").Remove()
		// The site prints "--" when a title has no description.
		if v := scraperutil.CleanString(clone.Text()); v == "--" {
			return ""
		} else if v != "" {
			return v
		}
	}

	return scraperutil.FirstValue(doc,
		scraperutil.AttrSelector{Selector: ".product-detail .description"},
		scraperutil.AttrSelector{Selector: ".value-description"},
		scraperutil.AttrSelector{Selector: "meta[name='description']", Attr: "content"},
	)
}

func extractGenres(scope *goquery.Selection) []string {
	return scraperutil.CollectTexts(scope, ".value-category a, a[href*='cat_id'], a[href*='dept']")
}

type detailInfo struct {
	Title          string
	ProductID      string
	Studio         string
	Series         string
	ReleaseDateRaw string
	RuntimeRaw     string
	Categories     []string
	Actresses      []models.ActressInfo
}

func extractDetailInfo(doc *goquery.Document) detailInfo {
	info := detailInfo{
		Title: scraperutil.CleanString(doc.Find(".section-title h1, .section-title h2, .section-title h3").First().Text()),
	}

	doc.Find(".product-info-block-rev .single-info").Each(func(_ int, row *goquery.Selection) {
		label := normalizeInfoLabel(row.Find(".title").First().Text())
		value := scraperutil.CleanString(row.Find(".value").First().Text())

		switch {
		case label == "item" || scraperutil.ContainsAny(label, "商品番号", "品番", "productid", "itemno", "item#"):
			if info.ProductID == "" {
				if tagID := scraperutil.CleanString(row.Find(".tag-title").First().Text()); tagID != "" {
					info.ProductID = stripDownloadPrefix(tagID)
				} else if value != "" {
					info.ProductID = value
				}
			}
		case scraperutil.ContainsAny(label, "主演女優", "女優", "actress", "starring"):
			if len(info.Actresses) == 0 {
				info.Actresses = extractActresses(row)
			}
		case scraperutil.ContainsAny(label, "スタジオ", "studio"):
			if info.Studio == "" {
				info.Studio = scraperutil.CleanString(row.Find(".value a, .value").First().Text())
			}
		case scraperutil.ContainsAny(label, "シリーズ", "series"):
			if info.Series == "" {
				info.Series = scraperutil.CleanString(row.Find(".value a, .value").First().Text())
			}
		case scraperutil.ContainsAny(label, "カテゴリ", "category", "categories"):
			if len(info.Categories) == 0 {
				info.Categories = extractGenres(row)
			}
		case label == "date" || scraperutil.ContainsAny(label, "発売日", "配信日", "releasedate", "release"):
			if info.ReleaseDateRaw == "" {
				info.ReleaseDateRaw = value
			}
		case scraperutil.ContainsAny(label, "収録時間", "再生時間", "runtime", "runningtime", "playtime", "length"):
			if info.RuntimeRaw == "" {
				info.RuntimeRaw = value
			}
		}
	})

	return info
}

func normalizeInfoLabel(v string) string {
	return infoLabelReplacer.Replace(strings.ToLower(scraperutil.CleanString(v)))
}

func extractActresses(scope *goquery.Selection) []models.ActressInfo {
	if scope == nil {
		return nil
	}
	names := scraperutil.CollectTexts(scope, "a[href*='ppv_actressdetail'], a[href*='ppv_ActressDetail'], a[href*='/ppv/idoldetail']")
	out := make([]models.ActressInfo, 0, len(names))
	for _, name := range names {
		out = append(out, scraperutil.ActressFromName(name))
	}
	return out
}

func extractImageOrRegex(doc *goquery.Document, html, base, selector, attr string, patterns []*regexp.Regexp) string {
	if v := scraperutil.CleanString(doc.Find(selector).First().AttrOr(attr, "")); v != "" {
		return scraperutil.ResolveURL(base, v)
	}
	if match := scraperutil.FirstRegexMatch(html, patterns...); match != "" {
		return scraperutil.ResolveURL(base, scraperutil.CleanString(match))
	}
	return ""
}

func extractPosterURL(doc *goquery.Document, html, base string) string {
	return extractImageOrRegex(doc, html, base, "#PlayerCover img", "src", posterHTMLPatterns)
}

func extractCoverURL(doc *goquery.Document, html, base string) string {
	return extractImageOrRegex(doc, html, base, "a.lightbox[href*='/vodimages/gallery/large/']", "href", coverHTMLPatterns)
}

func extractScreenshotURLs(doc *goquery.Document, html, base string, scrapeBonus bool) []string {
	seen := map[string]bool{}
	out := make([]string, 0)
	add := func(raw string) {
		u := scraperutil.ResolveURL(base, scraperutil.CleanString(raw))
		if u == "" || seen[u] {
			return
		}
		seen[u] = true
		out = append(out, u)
	}

	doc.Find("a.lightbox[href]").Each(func(_ int, a *goquery.Selection) {
		if href := a.AttrOr("href", ""); strings.Contains(href, "/vodimages/screenshot/") {
			add(href)
		}
	})

	if len(out) == 0 {
		for _, m := range screenshotLargeRe.FindAllStringSubmatch(html, -1) {
			add(m[1])
		}
	}

	if scrapeBonus {
		doc.Find("a[href], img[src], img[data-src], img[data-original]").Each(func(_ int, sel *goquery.Selection) {
			for _, attr := range []string{"href", "src", "data-src", "data-original"} {
				if raw := scraperutil.CleanString(sel.AttrOr(attr, "")); isAVEBonusScreenshotURL(raw) {
					add(raw)
				}
			}
		})
		for _, m := range bonusAttrRe.FindAllStringSubmatch(html, -1) {
			if isAVEBonusScreenshotURL(m[1]) {
				add(m[1])
			}
		}
	}

	return out
}

func isAVEBonusScreenshotURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	p := raw
	if parsed, err := url.Parse(raw); err == nil && parsed.Path != "" {
		p = parsed.Path
	}
	return bonusPathRe.MatchString(strings.ToLower(p))
}

func (s *scraper) applyLanguage(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}

	if strings.Contains(u.Path, "/ppv/") {
		if s.language == "ja" {
			u.Path = ppvLangJaRe.ReplaceAllString(u.Path, `/ppv/$1/2/1/new_detail`)
		} else {
			u.Path = ppvLangEnRe.ReplaceAllString(u.Path, `/ppv/$1/1/1/new_detail`)
		}
	}

	langNum, culture := "1", "en-US"
	if s.language == "ja" {
		langNum, culture = "2", "ja-JP"
	}
	q := u.Query()
	q.Set("lang", langNum)
	q.Set("culture", culture)
	if !q.Has("v") {
		q.Set("v", "1")
	}
	if q.Has("languageID") {
		q.Set("languageID", langNum)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func matchIDToken(token string) string {
	if m := onePondoRegex.FindStringSubmatch(token); len(m) == 3 {
		return strings.ToUpper("1pon-" + m[1] + "-" + m[2])
	}
	if m := caribRegex.FindStringSubmatch(token); len(m) == 3 {
		return strings.ToUpper("carib-" + m[1] + "-" + m[2])
	}
	if m := standardIDRegex.FindStringSubmatch(token); len(m) > 1 {
		return strings.ToUpper(strings.ReplaceAll(m[1], "_", "-"))
	}
	if m := multiPartIDRegex.FindStringSubmatch(token); len(m) > 1 {
		return strings.ToUpper(strings.ReplaceAll(m[1], "_", "-"))
	}
	if m := compactIDRegex.FindStringSubmatch(token); len(m) > 1 {
		return strings.ToUpper(m[1])
	}
	if m := onePondoDateIDRe.FindStringSubmatch(token); len(m) == 3 {
		if strings.Contains(token, "carib") {
			return strings.ToUpper("carib-" + m[1] + "-" + m[2])
		}
		if strings.Contains(token, "1pon") {
			return strings.ToUpper("1pon-" + m[1] + "-" + m[2])
		}
	}
	return ""
}

func extractID(v string) string {
	normalizeToken := func(token string) string {
		token = strings.Trim(strings.TrimSpace(strings.ToLower(token)), "[](){}<>\"'`.,;:/\\?&=#")
		token = strings.Trim(token, "_-")
		if token == "" {
			return ""
		}
		for _, prefix := range []string{"dl-", "dl_", "st-", "st_"} {
			if strings.HasPrefix(token, prefix) {
				if tail := strings.Trim(token[len(prefix):], "_-"); matchIDToken(tail) != "" {
					token = tail
				}
				break
			}
		}
		return token
	}

	if raw := normalizeToken(v); raw != "" {
		if id := matchIDToken(raw); id != "" {
			return id
		}
	}

	for _, token := range tokenSplitRegex.Split(v, -1) {
		if token = normalizeToken(token); token != "" {
			if id := matchIDToken(token); id != "" {
				return id
			}
		}
	}
	return ""
}

func stripSiteSuffix(v string) string {
	return scraperutil.StripSiteSuffixes(v,
		" - AV Entertainment",
		" | AV Entertainment",
		" - AVEntertainment",
		" | AV ENTERTAINMENT PAY-PER-VIEW",
		" | AVエンターテインメント ペイパービュー",
		" | AVエンターテインメント",
	)
}

func normalizeResolverInput(input string) string {
	input = strings.TrimSpace(input)
	if input == "" {
		return ""
	}
	base := path.Base(strings.ReplaceAll(input, "\\", "/"))
	if ext := path.Ext(base); ext != "" {
		base = strings.TrimSuffix(base, ext)
	}
	return strings.ToLower(strings.TrimSpace(base))
}
