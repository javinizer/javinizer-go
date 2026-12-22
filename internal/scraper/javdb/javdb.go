package javdb

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/remasterid"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"golang.org/x/net/html"
)

const (
	defaultBaseURL = "https://javdb.com"
	searchPath     = "/search?q=%s&f=all"
)

var (
	errCountryRestricted = errors.New("JavDB restricts access from the country of this connection")

	nonAlphaNumRegex          = regexp.MustCompile(`[^A-Za-z0-9]+`)
	runtimeRegex              = regexp.MustCompile(`(\d+)`)
	ratingRegex               = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)`)
	votesRegex                = regexp.MustCompile(`([0-9][0-9,]*)`)
	javdbVideoPathRegex       = regexp.MustCompile(`/v/([A-Za-z0-9]+)`)
	remasterCompactSplitRegex = regexp.MustCompile(`^(\d*)(T28|[A-Z]+)(\d+)$`)
)

type scraper struct {
	scraperutil.BaseScraper
	flaresolverr *httpclient.FlareSolverr
	cookies      scraperutil.CookieStore
}

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig) *scraper {
	result := httpclient.InitScraperClient(settings, globalProxy, globalFlareSolverr,
		httpclient.WithFlareSolverr(),
		httpclient.WithHeaders(httpclient.StandardHTMLHeaders()),
		httpclient.WithHeaders(httpclient.UserAgentHeader(settings.UserAgent)),
	)

	base := scraperutil.NewBaseScraper("JavDB", defaultBaseURL, settings, result)
	base.Settings = settings.Clone()
	s := &scraper{
		BaseScraper:  base,
		flaresolverr: result.FlareSolverr,
	}

	if settings.UseFlareSolverr && result.FlareSolverr == nil {
		logging.Warn("JavDB: use_flaresolverr=true but no FlareSolverr client is configured")
	}

	return s
}

func (s *scraper) Name() string { return "javdb" }

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.Settings, "jdbstatic.com", "javdb.com")
}

func (s *scraper) Close() error {
	if s.flaresolverr != nil {
		return s.flaresolverr.Close()
	}
	return nil
}

func (s *scraper) CanHandleURL(rawURL string) bool {
	baseURL := s.BaseURL
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	if parsedBase, err := url.Parse(baseURL); err == nil {
		baseURL = parsedBase.Hostname()
	}
	return scraperutil.URLMatchesHost(rawURL, baseURL)
}

func (s *scraper) ExtractIDFromURL(urlStr string) (string, error) {
	u, err := url.Parse(urlStr)
	if err != nil {
		return "", fmt.Errorf("failed to parse JavDB URL: %w", err)
	}
	matches := javdbVideoPathRegex.FindStringSubmatch(u.Path)
	if len(matches) > 1 {
		return matches[1], nil
	}

	return "", fmt.Errorf("failed to extract ID from JavDB URL")
}

func (s *scraper) ScrapeURL(ctx context.Context, urlStr string) (*models.ScraperResult, error) {
	if !s.CanHandleURL(urlStr) {
		return nil, models.NewScraperNotFoundError("JavDB", "URL not handled by JavDB scraper")
	}

	if !s.Enabled {
		return nil, fmt.Errorf("JavDB scraper is disabled")
	}

	videoID, err := s.ExtractIDFromURL(urlStr)
	if err != nil {
		logging.Debugf("JavDB ScrapeURL: Failed to extract ID from URL: %v", err)
		videoID = ""
	}

	html, err := s.fetchPageCtx(ctx, urlStr)
	if err != nil {
		if scraperErr, ok := models.AsScraperError(err); ok {
			return nil, scraperErr
		}
		return nil, fmt.Errorf("failed to fetch JavDB page: %w", err)
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return nil, fmt.Errorf("failed to parse JavDB HTML: %w", err)
	}

	result := s.parseDetailPage(doc, urlStr, videoID)

	if !hasDetailMetadata(result, videoID) {
		logging.Warnf("JavDB ScrapeURL: Parsed sparse detail response, retrying via direct request")
		retryHTML, err := s.fetchPageDirectCtx(ctx, urlStr)
		if err != nil {
			return nil, fmt.Errorf("parsed sparse detail page and direct retry failed: %w", err)
		}
		retryDoc, err := goquery.NewDocumentFromReader(strings.NewReader(retryHTML))
		if err != nil {
			return nil, fmt.Errorf("failed to parse retried detail page HTML: %w", err)
		}
		result = s.parseDetailPage(retryDoc, urlStr, videoID)
		if !hasDetailMetadata(result, videoID) {
			return nil, models.NewScraperNotFoundError("JavDB", fmt.Sprintf("non-detail content for %s", urlStr))
		}
	}

	logging.Debugf("JavDB ScrapeURL: Successfully scraped %s (ID=%s, Title=%s)", scraperutil.RedactSourceURL(urlStr), result.ID, result.Title)
	return result, nil
}

func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	_ = ctx
	if strings.TrimSpace(id) == "" {
		return "", fmt.Errorf("movie ID cannot be empty")
	}
	return fmt.Sprintf(s.BaseURL+searchPath, url.QueryEscape(strings.TrimSpace(id))), nil
}

func isJavDBVideoCode(id string) bool {
	if len(id) < 3 || len(id) > 12 {
		return false
	}
	for _, c := range id {
		if !unicode.IsLetter(c) && !unicode.IsDigit(c) {
			return false
		}
	}
	return true
}

func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.Enabled {
		return nil, fmt.Errorf("JavDB scraper is disabled")
	}

	cleanID := strings.TrimSpace(id)
	if isJavDBVideoCode(cleanID) && remasterMarkerSuffix(cleanID) == "" {
		directURL := fmt.Sprintf("%s/v/%s", s.BaseURL, cleanID)
		logging.Debugf("JavDB: ID '%s' looks like video code, trying direct URL: %s", cleanID, directURL)

		html, err := s.fetchPageCtx(ctx, directURL)
		if errors.Is(err, errCountryRestricted) {
			return nil, err
		}
		if err == nil {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
			if err == nil {
				result := s.parseDetailPage(doc, directURL, cleanID)
				if hasDetailMetadata(result, cleanID) {
					logging.Debugf("JavDB: Found movie via direct URL: %s", directURL)
					return result, nil
				}
			}
		}
		logging.Debugf("JavDB: Direct URL lookup failed for '%s', falling back to search", cleanID)
	}

	detailURL, selectedID, err := s.findDetailSelectionCtx(ctx, id)
	if err != nil {
		return nil, err
	}

	html, err := s.fetchPageCtx(ctx, detailURL)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch detail page: %w", err)
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return nil, fmt.Errorf("failed to parse detail page HTML: %w", err)
	}

	result := s.parseDetailPage(doc, detailURL, selectedID)

	if !detailIdentityMatchesQuery(result, selectedID) {
		return nil, models.NewScraperNotFoundError("JavDB", fmt.Sprintf("JavDB page for %s publishes a different release", id))
	}
	if hasDetailMetadata(result, selectedID) {
		return result, nil
	}

	logging.Warnf("JavDB: Parsed sparse detail response for %s, retrying via direct request", detailURL)
	retryHTML, err := s.fetchPageDirectCtx(ctx, detailURL)
	if err != nil {
		return nil, fmt.Errorf("parsed sparse detail page and direct retry failed: %w", err)
	}
	retryDoc, err := goquery.NewDocumentFromReader(strings.NewReader(retryHTML))
	if err != nil {
		return nil, fmt.Errorf("failed to parse retried detail page HTML: %w", err)
	}
	retryResult := s.parseDetailPage(retryDoc, detailURL, selectedID)
	if !hasDetailMetadata(retryResult, selectedID) {
		return nil, fmt.Errorf("JavDB returned non-detail content for %s", detailURL)
	}
	if !detailIdentityMatchesQuery(retryResult, selectedID) {
		return nil, models.NewScraperNotFoundError("JavDB", fmt.Sprintf("JavDB page for %s publishes a different release", id))
	}
	return retryResult, nil
}

func (s *scraper) findDetailSelectionCtx(ctx context.Context, id string) (string, string, error) {
	searchURL, err := s.GetURL(ctx, id)
	if err != nil {
		return "", "", err
	}

	html, err := s.fetchPageCtx(ctx, searchURL)
	if err != nil {
		return "", "", fmt.Errorf("failed to fetch search page: %w", err)
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return "", "", fmt.Errorf("failed to parse search page HTML: %w", err)
	}

	targetID := normalizeIDForCompare(id)
	markerQuery := remasterMarkerSuffix(id) != ""
	var foldedTargetKey remasterFoldKey
	if markerQuery {
		foldedTargetKey = foldRemasterMarkerKey(id)
	}
	var (
		foundURL   string
		selectedID = id
		bestMatch  idMatchType
	)

	bridgedCandidates := make(map[string]bool)
	doc.Find(".movie-list .item").EachWithBreak(func(i int, item *goquery.Selection) bool {
		link := item.Find("a[href]").First()
		href, exists := link.Attr("href")
		if !exists {
			return true
		}

		candidates := []string{
			item.Find(".uid").First().Text(),
			item.Find(".video-title strong").First().Text(),
			item.Find(".video-title").First().Text(),
		}

		for _, c := range candidates {
			var match idMatchType
			if markerQuery {
				match = remasterFoldMatchRank(c, foldedTargetKey)
			} else {
				match = idMatchRank(c, targetID)
			}
			if markerQuery && match == idMatchVariant {
				match = idMatchNone
			}
			if markerQuery && match != idMatchNone && ((foldedTargetKey.rawCID && foldedTargetKey.marker == "AI") || foldedTargetKey.compactDisplaySeries != "") {
				candidateKey := foldRemasterMarkerKey(c)
				literalCompact := candidateKey.compactDisplaySeries != "" && candidateKey.compact == foldedTargetKey.compact
				if !candidateKey.rawCID || (foldedTargetKey.compactDisplaySeries != "" && !literalCompact) {
					match = idMatchNormalized
					key := candidateKey.series + ":" + remasterid.TrimNumberZeros(candidateKey.number) + ":" + candidateKey.catalogSuffix + ":" + scraperutil.ResolveURL(s.BaseURL, href)
					bridgedCandidates[key] = true
				}
			}
			if match > bestMatch {
				bestMatch = match
				foundURL = scraperutil.ResolveURL(s.BaseURL, href)
				if markerQuery {
					selectedID = c
				}
			}
			if match == idMatchExact {
				return false
			}
		}
		return true
	})

	if foundURL != "" && (bestMatch != idMatchNormalized || len(bridgedCandidates) <= 1) {
		return foundURL, selectedID, nil
	}

	type fallbackDetailLink struct {
		url string
		uid string
	}
	detailLinks := make([]fallbackDetailLink, 0, 1)
	doc.Find(".movie-list .item a[href]").Each(func(_ int, sel *goquery.Selection) {
		if href, ok := sel.Attr("href"); ok && strings.Contains(href, "/v/") {
			uid := strings.TrimSpace(sel.Closest(".item").Find(".uid").First().Text())
			detailLinks = append(detailLinks, fallbackDetailLink{
				url: scraperutil.ResolveURL(s.BaseURL, href),
				uid: uid,
			})
		}
	})
	if len(detailLinks) == 1 && !markerQuery && (detailLinks[0].uid == "" || !scraperutil.MovieIDsConflict(detailLinks[0].uid, id)) {
		return detailLinks[0].url, id, nil
	}

	return "", "", models.NewScraperNotFoundError("JavDB", fmt.Sprintf("movie %s not found on JavDB", id))
}

func (s *scraper) validateFetchURL(targetURL string) error {
	parsed, err := url.Parse(targetURL)
	if err != nil {
		return models.NewScraperStatusError("JavDB", 0, "invalid URL: "+err.Error())
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return models.NewScraperStatusError("JavDB", 0, "non-http(s) scheme rejected: "+parsed.Scheme)
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "" {
		return models.NewScraperStatusError("JavDB", 0, "empty hostname")
	}
	if host == "javdb.com" || strings.HasSuffix(host, ".javdb.com") {
		return nil
	}
	if s.BaseURL != "" {
		if base, perr := url.Parse(s.BaseURL); perr == nil && strings.ToLower(base.Hostname()) == host {
			return nil
		}
	}
	if err := ssrf.CheckURL(targetURL); err != nil {
		return models.NewScraperStatusError("JavDB", 0, err.Error())
	}
	return models.NewScraperStatusError("JavDB", 0, "non-JavDB host rejected: "+host)
}

func (s *scraper) sessionFetchOptions(directOnly bool) scraperutil.SessionFetchOptions {
	var solver scraperutil.FlareSolverrResolver
	if !directOnly && s.Settings.UseFlareSolverr && s.flaresolverr != nil {
		solver = s.flaresolverr
	}
	return scraperutil.SessionFetchOptions{
		DisplayName:  "JavDB",
		Client:       s.Client,
		Limiter:      s.RateLimiter,
		FlareSolverr: solver,
		Cookies:      &s.cookies,
		ValidateURL:  s.validateFetchURL,
		RedactURL:    scraperutil.RedactSourceURL,
		CheckBlocked: func(html string) error {
			if isCountryRestrictionPage(html) {
				return countryRestrictionError()
			}
			return nil
		},
		WrapDirectError: func(err error) error {
			logging.Debugf("JavDB: request failed: %v", err)
			msg := "request failed: " + err.Error()
			var urlErr *url.Error
			if errors.As(err, &urlErr) && urlErr.Err != nil {
				msg = "request failed: " + urlErr.Err.Error()
			}
			se := models.NewScraperStatusError("JavDB", 0, msg)
			se.Cause = err
			return se
		},
		DirectOnly: directOnly,
	}
}

func (s *scraper) fetchPageCtx(ctx context.Context, targetURL string) (string, error) {
	return scraperutil.FetchSessionPage(ctx, targetURL, s.sessionFetchOptions(false))
}

func (s *scraper) fetchPageDirectCtx(ctx context.Context, targetURL string) (string, error) {
	return scraperutil.FetchSessionPage(ctx, targetURL, s.sessionFetchOptions(true))
}

func countryRestrictionError() error {
	return &models.ScraperError{
		Scraper: "JavDB", Kind: models.ScraperErrorKindBlocked, StatusCode: 200,
		Message: errCountryRestricted.Error(), Cause: errCountryRestricted,
	}
}

func isCountryRestrictionPage(page string) bool {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(page))
	if err != nil {
		return false
	}
	doc.Find("script, style, noscript").Remove()
	doc.Find("br, hr").ReplaceWithHtml(" ")
	doc.Find("p, div, section, article, header, footer, h1, h2, h3, h4, h5, h6, li, td, th").PrependHtml(" ").AppendHtml(" ")
	text := strings.ToLower(strings.Join(strings.Fields(doc.Text()), " "))
	return strings.Contains(text, "due to copyright restrictions, access to this site is prohibited in the country where your internet is located")
}

func hasDetailMetadata(result *models.ScraperResult, fallbackID string) bool {
	if result == nil {
		return false
	}
	if result.CoverURL != "" ||
		result.Runtime > 0 ||
		result.ReleaseDate != nil ||
		result.Director != "" ||
		result.Maker != "" ||
		result.Label != "" ||
		result.Series != "" ||
		len(result.Actresses) > 0 ||
		len(result.Genres) > 0 ||
		len(result.ScreenshotURL) > 0 {
		return true
	}
	return strings.TrimSpace(result.Title) != "" && !idsMatch(result.Title, fallbackID)
}

func detailIdentityMatchesQuery(result *models.ScraperResult, query string) bool {
	if result == nil || strings.TrimSpace(result.ID) == "" {
		return true
	}
	if remasterMarkerSuffix(query) == "" {
		return !scraperutil.MovieIDsConflict(result.ID, query)
	}
	rank := remasterFoldMatchRank(result.ID, foldRemasterMarkerKey(query))
	return rank == idMatchExact || rank == idMatchNormalized
}

func (s *scraper) ParseHTML(doc *goquery.Document, sourceURL string) (*models.ScraperResult, error) {
	return s.parseDetailPage(doc, sourceURL, ""), nil
}

type labelRoute struct {
	keys   []string
	handle func(label string, valueNode *goquery.Selection, valueText string)
}

type labelRouter struct {
	routes  []labelRoute
	result  *models.ScraperResult
	castCtx *castRouterContext
}

type castRouterContext struct {
	hasFemaleActressRow bool
}

func newLabelRouter(result *models.ScraperResult) *labelRouter {
	castCtx := &castRouterContext{}
	r := &labelRouter{result: result, castCtx: castCtx}

	r.routes = []labelRoute{
		{keys: []string{"番號", "番号", "識別碼", "识别码", "ID"}, handle: func(_ string, _ *goquery.Selection, valueText string) {
			if result.ID == "" && valueText != "" {
				result.ID = valueText
			}
		}},
		{keys: []string{"日期", "發行日期", "发行日期", "release"}, handle: func(_ string, _ *goquery.Selection, valueText string) {
			if t := scraperutil.ParseDate(valueText); t != nil {
				result.ReleaseDate = t
			}
		}},
		{keys: []string{"時長", "长度", "長度", "runtime", "length", "duration"}, handle: func(_ string, _ *goquery.Selection, valueText string) {
			result.Runtime = parseRuntime(valueText)
		}},
		{keys: []string{"導演", "导演", "director"}, handle: func(_ string, valueNode *goquery.Selection, _ string) {
			result.Director = extractFirstText(valueNode)
		}},
		{keys: []string{"片商", "maker", "studio"}, handle: func(_ string, valueNode *goquery.Selection, _ string) {
			result.Maker = extractFirstText(valueNode)
		}},
		{keys: []string{"發行", "发行", "label", "publisher"}, handle: func(_ string, valueNode *goquery.Selection, _ string) {
			result.Label = extractFirstText(valueNode)
		}},
		{keys: []string{"系列", "series"}, handle: func(_ string, valueNode *goquery.Selection, _ string) {
			result.Series = extractFirstText(valueNode)
		}},
		{keys: []string{"評分", "评分", "rating", "score"}, handle: func(_ string, _ *goquery.Selection, valueText string) {
			result.Rating = parseRating(valueText)
		}},
		{keys: []string{"類別", "类别", "genre", "tag", "tags"}, handle: func(_ string, valueNode *goquery.Selection, _ string) {
			result.Genres = extractStringList(valueNode)
		}},
	}

	return r
}

func (lr *labelRouter) dispatch(label string, valueNode *goquery.Selection, valueText string) bool {
	for _, route := range lr.routes {
		if labelContains(label, route.keys...) {
			route.handle(label, valueNode, valueText)
			return true
		}
	}
	return false
}

func (lr *labelRouter) dispatchCast(label string, valueNode *goquery.Selection) {
	switch classifyCastLabel(label) {
	case castLabelFemale:
		if actresses := extractActresses(valueNode); len(actresses) > 0 {
			lr.result.Actresses = actresses
			lr.castCtx.hasFemaleActressRow = true
		}
	case castLabelGeneric:
		if lr.castCtx.hasFemaleActressRow || len(lr.result.Actresses) > 0 {
			return
		}
		if actresses := extractActresses(valueNode); len(actresses) > 0 {
			lr.result.Actresses = actresses
		}
	case castLabelMale:
	}
}

func (s *scraper) parseDetailPage(doc *goquery.Document, sourceURL, fallbackID string) *models.ScraperResult {
	result := &models.ScraperResult{
		Source:    s.Name(),
		SourceURL: sourceURL,
		Language:  "ja",
	}

	titleNode := doc.Find(".title.is-4").First()
	fullTitle := scraperutil.CleanString(titleNode.Text())
	idFromTitle := scraperutil.CleanString(titleNode.Find("strong").First().Text())
	if idFromTitle != "" {
		result.ID = idFromTitle
	}

	if fullTitle != "" && result.ID != "" {
		fullTitle = strings.TrimSpace(strings.TrimPrefix(fullTitle, result.ID))
	}

	if fullTitle == "" {
		fullTitle = scraperutil.CleanString(doc.Find("meta[property='og:title']").AttrOr("content", ""))
	}
	result.Title = fullTitle
	result.OriginalTitle = fullTitle

	result.CoverURL = extractFirstURL(doc, []string{
		".column-video-cover img.video-cover",
		".column-video-cover img",
		".video-meta-panel img.video-cover",
	}, s.BaseURL)
	result.PosterURL = result.CoverURL
	result.ShouldCropPoster = true
	result.TrailerURL = extractTrailerURL(doc, s.BaseURL)
	result.ScreenshotURL = extractScreenshotURLs(doc, s.BaseURL)

	description := scraperutil.CleanString(doc.Find("span[itemprop='description']").First().Text())
	if description == "" {
		description = scraperutil.CleanString(doc.Find(".movie-panel-info .movie-description").First().Text())
	}
	result.Description = description

	router := newLabelRouter(result)

	doc.Find(".movie-panel-info .panel-block").Each(func(_ int, block *goquery.Selection) {
		label := normalizeLabel(block.Find("strong").First().Text())
		valueNode := block.Find(".value").First()
		if valueNode.Length() == 0 {
			valueNode = block
		}
		valueText := scraperutil.CleanString(valueNode.Text())

		if !router.dispatch(label, valueNode, valueText) {
			router.dispatchCast(label, valueNode)
		}
	})

	if result.ID == "" {
		result.ID = fallbackID
	}
	result.ID = scraperutil.CleanString(result.ID)
	result.ContentID = result.ID

	if result.Title == "" {
		result.Title = result.ID
		result.OriginalTitle = result.ID
	}

	return result
}

func normalizeIDForCompare(id string) string {
	return strings.ToUpper(nonAlphaNumRegex.ReplaceAllString(strings.TrimSpace(id), ""))
}

func idsMatch(candidate, target string) bool {
	return idMatchRank(candidate, target) != idMatchNone
}

type idMatchType int

const (
	idMatchNone idMatchType = iota
	idMatchVariant
	idMatchNormalized
	idMatchExact
)

func idMatchRank(candidate, target string) idMatchType {
	c := normalizeIDForCompare(candidate)
	t := normalizeIDForCompare(target)
	if c == "" || t == "" {
		return idMatchNone
	}
	if c == t {
		return idMatchExact
	}

	cNoPadding := trimNumericPadding(c)
	tNoPadding := trimNumericPadding(t)
	if cNoPadding == tNoPadding {
		return idMatchNormalized
	}

	if trimVariantSuffix(cNoPadding) == trimVariantSuffix(tNoPadding) {
		return idMatchVariant
	}

	return idMatchNone
}

func trimNumericPadding(id string) string {
	var prefix strings.Builder
	var number strings.Builder
	var suffix strings.Builder
	seenDigit := false
	for _, r := range id {
		if unicode.IsDigit(r) {
			seenDigit = true
			number.WriteRune(r)
			continue
		}
		if !seenDigit {
			prefix.WriteRune(r)
			continue
		}
		suffix.WriteRune(r)
	}
	if number.Len() == 0 {
		return id
	}
	n := strings.TrimLeft(number.String(), "0")
	if n == "" {
		n = "0"
	}
	return prefix.String() + n + suffix.String()
}

func trimVariantSuffix(id string) string {
	if len(id) < 2 {
		return id
	}
	last := id[len(id)-1]
	prev := id[len(id)-2]
	if last >= 'A' && last <= 'Z' && prev >= '0' && prev <= '9' {
		return id[:len(id)-1]
	}
	return id
}

func remasterMarkerSuffix(id string) string {
	_, _, marker, ok := remasterid.SplitMarkerTailUpper(normalizeIDForCompare(id))
	if !ok {
		return ""
	}
	return marker
}

func foldRemasterMarkerID(id string) string {
	normalized := normalizeIDForCompare(id)
	base, catalogSuffix, marker, ok := remasterid.SplitMarkerTailUpper(normalized)
	if !ok {
		return normalized
	}
	return base + catalogSuffix + remasterid.FoldMarker(marker)
}

type remasterFoldKey struct {
	series               string
	number               string
	catalogSuffix        string
	marker               string
	compact              string
	pinned               bool
	rawCID               bool
	compactDisplaySeries string
}

func foldRemasterMarkerKey(id string) remasterFoldKey {
	trimmed := strings.ToLower(strings.TrimSpace(id))
	lower := remasterid.StripChannelPrefix(trimmed)
	key := remasterFoldKey{
		compact: foldRemasterMarkerID(lower),
		rawCID:  remasterid.IsRawCIDShape(trimmed),
	}
	if series, rest, ok := remasterid.SplitSeparatorSeriesTail(lower); ok {
		if number, suffix, marker, ok := remasterPinnedNumberTail(rest); ok {
			key.pin(series, number, suffix, marker)
			return key
		}
	}
	normalized := normalizeIDForCompare(lower)
	base, suffix, marker, ok := remasterid.SplitMarkerTailUpper(normalized)
	if !ok {
		return key
	}
	if m := remasterCompactSplitRegex.FindStringSubmatch(base); m != nil {
		if m[2] == "T28" {
			if m[1] == "" && remasterid.T28TailDecodesTSeries(m[3]) && !remasterid.HasSeparator(lower) {
				key.pin("T", "28"+m[3], suffix, marker)
			} else {
				key.pin("T28", m[3], suffix, marker)
			}
		} else {
			if len(m[1]) > 0 && len(m[1]) <= remasterid.MaxCatalogPrefixDigits && m[3][0] != '0' && !remasterid.HasSeparator(trimmed) {
				key.compactDisplaySeries = m[1] + m[2]
			}
			key.pin(remasterid.StripCompactCatalogPrefix(m[1], m[2]), m[3], suffix, marker)
		}
	}
	return key
}

func (k *remasterFoldKey) pin(series, number, catalogSuffix, marker string) {
	k.series = strings.ToUpper(series)
	k.number = number
	k.catalogSuffix = catalogSuffix
	k.marker = remasterid.FoldMarker(marker)
	k.pinned = true
}

func remasterPinnedNumberTail(rest string) (number, catalogSuffix, marker string, ok bool) {
	base, suffix, spelling, tailOK := remasterid.SplitMarkerTailUpper(strings.ToUpper(rest))
	if !tailOK || !allDigits(base) {
		return "", "", "", false
	}
	return base, suffix, spelling, true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func remasterFoldMatchRank(candidate string, target remasterFoldKey) idMatchType {
	c := foldRemasterMarkerKey(candidate)
	if c.compact == target.compact &&
		((target.compactDisplaySeries != "" && !c.rawCID && c.series == target.compactDisplaySeries) ||
			(c.compactDisplaySeries != "" && !target.rawCID && target.series == c.compactDisplaySeries)) {
		return idMatchNormalized
	}
	if target.pinned && c.pinned {
		if c.series != target.series || c.catalogSuffix != target.catalogSuffix || c.marker != target.marker {
			return idMatchNone
		}
		if c.number == target.number {
			return idMatchExact
		}
		if remasterid.TrimNumberZeros(c.number) == remasterid.TrimNumberZeros(target.number) {
			return idMatchNormalized
		}
		if target.rawCID && target.marker == "AI" && !c.rawCID {
			return idMatchNormalized
		}
		return idMatchNone
	}
	return idMatchRank(c.compact, target.compact)
}

func normalizeLabel(s string) string {
	s = scraperutil.CleanString(s)
	s = strings.TrimSuffix(s, ":")
	s = strings.TrimSuffix(s, "：")
	return strings.ToLower(s)
}

func labelContains(label string, keys ...string) bool {
	for _, k := range keys {
		if strings.Contains(label, strings.ToLower(k)) {
			return true
		}
	}
	return false
}

type castLabelKind int

const (
	castLabelUnknown castLabelKind = iota
	castLabelMale
	castLabelGeneric
	castLabelFemale
)

func classifyCastLabel(label string) castLabelKind {
	if labelContains(label, "male actor", "male actors", "男優", "男演员", "男演員") {
		return castLabelMale
	}
	if labelContains(label, "女優", "女优", "actress", "actress(es)") {
		return castLabelFemale
	}
	if labelContains(label, "演員", "演员", "actor", "actor(s)", "出演者", "cast") {
		return castLabelGeneric
	}
	return castLabelUnknown
}

func extractFirstText(sel *goquery.Selection) string {
	if text := scraperutil.CleanString(sel.Find("a").First().Text()); text != "" {
		return text
	}
	return scraperutil.CleanString(sel.Text())
}

func parseRuntime(s string) int {
	matches := runtimeRegex.FindStringSubmatch(scraperutil.CleanString(s))
	if len(matches) < 2 {
		return 0
	}
	v, _ := strconv.Atoi(matches[1])
	return v
}

func parseRating(s string) *models.Rating {
	s = scraperutil.CleanString(s)
	if s == "" {
		return nil
	}

	score := 0.0
	votes := 0

	if loc := ratingRegex.FindStringSubmatchIndex(s); len(loc) >= 4 {
		if v, err := strconv.ParseFloat(s[loc[2]:loc[3]], 64); err == nil {
			score = v
			if score > 0 && score <= 5 {
				score *= 2
			}
		}
		if allVotes := votesRegex.FindAllString(s[loc[1]:], -1); len(allVotes) > 0 {
			if v, err := strconv.Atoi(strings.ReplaceAll(allVotes[len(allVotes)-1], ",", "")); err == nil {
				votes = v
			}
		}
	}

	if score <= 0 && votes <= 0 {
		return nil
	}
	return &models.Rating{
		Score: score,
		Votes: votes,
	}
}

func extractActresses(sel *goquery.Selection) []models.ActressInfo {
	actresses := make([]models.ActressInfo, 0)
	seen := make(map[string]bool)
	type actressCandidate struct {
		name           string
		actorID        string
		genderHint     string
		maleHeuristic  bool
		explicitFemale bool
		thumbURL       string
	}
	candidates := make([]actressCandidate, 0)
	usedMarkers := make(map[*html.Node]bool)

	sel.Find("a").Each(func(_ int, a *goquery.Selection) {
		name := scraperutil.CleanString(a.Text())
		if name == "" || seen[name] {
			return
		}
		actorID := javdbActorIDFromLink(a)
		genderHint := genderHintForAnchor(a, usedMarkers)
		candidates = append(candidates, actressCandidate{
			name:           name,
			actorID:        actorID,
			genderHint:     genderHint,
			maleHeuristic:  isLikelyMaleActorLink(a),
			explicitFemale: genderHint == "female" || hasExplicitFemaleMarker(a),
			thumbURL:       javdbActorThumbURL(a, actorID),
		})
	})

	panelAdvertisesFemale := false
	for _, c := range candidates {
		if c.explicitFemale {
			panelAdvertisesFemale = true
			break
		}
	}

	for _, c := range candidates {
		if c.genderHint == "male" {
			continue
		}
		if c.genderHint == "" && c.maleHeuristic {
			continue
		}
		if !c.explicitFemale && panelAdvertisesFemale {
			continue
		}

		if seen[c.name] {
			continue
		}
		seen[c.name] = true
		actresses = append(actresses, models.ActressInfo{
			DMMID:        0,
			JapaneseName: c.name,
			ThumbURL:     c.thumbURL,
		})
	}

	if len(actresses) == 0 && len(candidates) == 0 {
		for _, n := range extractStringList(sel) {
			actresses = append(actresses, models.ActressInfo{
				DMMID:        0,
				JapaneseName: n,
			})
		}
	}

	if len(actresses) == 0 {
		return nil
	}
	return actresses
}

func javdbActorIDFromLink(a *goquery.Selection) string {
	href, ok := a.Attr("href")
	if !ok {
		return ""
	}
	href = strings.TrimSpace(href)
	if href == "" {
		return ""
	}
	path := href
	if parsed, err := url.Parse(href); err == nil {
		path = parsed.Path
	} else if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	const prefix = "/actors/"
	if !strings.HasPrefix(path, prefix) {
		return ""
	}
	return strings.Trim(strings.TrimPrefix(path, prefix), "/")
}

func javdbActorAvatarURL(actorID string) string {
	if len(actorID) < 2 {
		return ""
	}
	prefix := strings.ToLower(actorID[:2])
	return fmt.Sprintf("https://c0.jdbstatic.com/avatars/%s/%s.jpg", prefix, actorID)
}

func javdbActorThumbURL(a *goquery.Selection, actorID string) string {
	if a != nil && a.Length() > 0 {
		if img := a.Find("img").First(); img.Length() > 0 {
			for _, attr := range []string{"data-src", "data-original", "data-lazy-src", "src"} {
				if absolute := javdbAbsoluteImageURL(img.AttrOr(attr, "")); absolute != "" {
					return absolute
				}
			}
		}
	}
	return javdbActorAvatarURL(actorID)
}

func javdbAbsoluteImageURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "data:") {
		return ""
	}
	for _, placeholder := range []string{"blank.gif", "placeholder", "loading.gif", "noavatar"} {
		if strings.Contains(lower, placeholder) {
			return ""
		}
	}
	if strings.HasPrefix(raw, "//") {
		return "https:" + raw
	}
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return raw
	}
	if strings.HasPrefix(raw, "/") {
		return defaultBaseURL + raw
	}
	return ""
}

func isLikelyMaleActorLink(sel *goquery.Selection) bool {
	classAttr := strings.ToLower(sel.AttrOr("class", ""))
	if hasWordToken(classAttr, "male") && !hasWordToken(classAttr, "female") {
		return true
	}

	for _, attr := range []string{"data-gender", "gender", "title", "aria-label"} {
		v := strings.ToLower(strings.TrimSpace(sel.AttrOr(attr, "")))
		if hasWordToken(v, "male") || strings.Contains(v, "男優") || strings.Contains(v, "男演员") || strings.Contains(v, "男演員") {
			return true
		}
	}

	if hasMaleToken(scraperutil.CleanString(sel.Text())) {
		return true
	}
	for _, forward := range []bool{false, true} {
		if adjacentTextHasMaleToken(sel, forward) {
			return true
		}
	}

	return false
}

func hasExplicitFemaleMarker(sel *goquery.Selection) bool {
	if sel == nil || sel.Length() == 0 {
		return false
	}
	if hasWordToken(strings.ToLower(sel.AttrOr("class", "")), "female") {
		return true
	}
	for _, attr := range []string{"data-gender", "gender", "title", "aria-label"} {
		v := strings.ToLower(strings.TrimSpace(sel.AttrOr(attr, "")))
		if hasWordToken(v, "female") || strings.Contains(v, "女優") {
			return true
		}
	}
	return false
}

func hasMaleToken(text string) bool {
	if text == "" {
		return false
	}
	lowered := strings.ToLower(text)
	return strings.Contains(lowered, "♂") ||
		hasWordToken(lowered, "male") ||
		strings.Contains(lowered, "男優") ||
		strings.Contains(lowered, "男演员") ||
		strings.Contains(lowered, "男演員")
}

func adjacentTextHasMaleToken(sel *goquery.Selection, forward bool) bool {
	if sel == nil || len(sel.Nodes) == 0 {
		return false
	}
	step := func(n *html.Node) *html.Node {
		if forward {
			return n.NextSibling
		}
		return n.PrevSibling
	}
	var b strings.Builder
	for n := step(sel.Nodes[0]); n != nil; n = step(n) {
		if n.Type == html.ElementNode {
			break
		}
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
	}
	return hasMaleToken(b.String())
}

func genderHintForAnchor(sel *goquery.Selection, used map[*html.Node]bool) string {
	if sel == nil || len(sel.Nodes) == 0 {
		return ""
	}
	node := sel.Nodes[0]

	if hint, marker := scanSymbolSiblingUsed(node, false, used); hint != "" {
		markMarkerUsed(used, marker)
		return hint
	}
	if hint, marker := scanSymbolSiblingUsed(node, true, used); hint != "" {
		markMarkerUsed(used, marker)
		return hint
	}
	return ""
}

func markMarkerUsed(used map[*html.Node]bool, marker *html.Node) {
	if used != nil && marker != nil {
		used[marker] = true
	}
}

func scanSymbolSiblingUsed(anchor *html.Node, forward bool, used map[*html.Node]bool) (string, *html.Node) {
	step := func(n *html.Node) *html.Node {
		if forward {
			return n.NextSibling
		}
		return n.PrevSibling
	}

	for n := step(anchor); n != nil; n = step(n) {
		if n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") {
			break
		}
		if n.Type != html.ElementNode || !strings.EqualFold(n.Data, "strong") {
			continue
		}

		classAttr := strings.ToLower(strings.TrimSpace(nodeAttr(n, "class")))
		if !strings.Contains(classAttr, "symbol") {
			continue
		}
		if used != nil && used[n] {
			continue
		}

		if strings.Contains(classAttr, "female") {
			return "female", n
		}
		if strings.Contains(classAttr, "male") {
			return "male", n
		}

		text := strings.TrimSpace(nodeText(n))
		switch {
		case strings.Contains(text, "♀"):
			return "female", n
		case strings.Contains(text, "♂"):
			return "male", n
		}
	}
	return "", nil
}

func nodeAttr(n *html.Node, key string) string {
	for _, attr := range n.Attr {
		if strings.EqualFold(attr.Key, key) {
			return attr.Val
		}
	}
	return ""
}

func nodeText(n *html.Node) string {
	if n == nil {
		return ""
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.TextNode {
			b.WriteString(cur.Data)
		}
		for child := cur.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(n)
	return b.String()
}

func hasWordToken(text, token string) bool {
	for _, part := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	}) {
		if part == token {
			return true
		}
	}
	return false
}

func extractStringList(sel *goquery.Selection) []string {
	values := make([]string, 0)
	seen := make(map[string]bool)

	sel.Find("a").Each(func(_ int, a *goquery.Selection) {
		v := scraperutil.CleanString(a.Text())
		if v != "" && !seen[v] {
			seen[v] = true
			values = append(values, v)
		}
	})
	if len(values) > 0 {
		return values
	}

	raw := scraperutil.CleanString(sel.Text())
	if raw == "" || isNotAvailableValue(raw) {
		return nil
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '/' || r == '、'
	})
	for _, p := range parts {
		v := scraperutil.CleanString(p)
		if v == "" || isNotAvailableValue(v) {
			continue
		}
		if !seen[v] {
			seen[v] = true
			values = append(values, v)
		}
	}
	if len(values) == 0 {
		return nil
	}
	return values
}

func isNotAvailableValue(value string) bool {
	normalized := strings.ToLower(strings.TrimSpace(value))
	if normalized == "" {
		return false
	}

	normalized = strings.ReplaceAll(normalized, " ", "")
	normalized = strings.ReplaceAll(normalized, "／", "/")

	switch normalized {
	case "n/a", "n.a.", "na", "none", "null", "nil", "notavailable", "notapplicable", "無し", "なし", "-", "--":
		return true
	default:
		return false
	}
}

func extractFirstURL(doc *goquery.Document, selectors []string, baseURL string) string {
	for _, selector := range selectors {
		node := doc.Find(selector).First()
		if node.Length() == 0 {
			continue
		}
		for _, attr := range []string{"data-original", "data-src", "src"} {
			if val := node.AttrOr(attr, ""); val != "" {
				return scraperutil.ResolveURL(baseURL, val)
			}
		}
	}
	return ""
}

func extractScreenshotURLs(doc *goquery.Document, baseURL string) []string {
	urls := make([]string, 0)
	seen := make(map[string]bool)

	addURL := func(raw string) {
		if strings.Contains(raw, "/login") {
			return
		}
		u := scraperutil.ResolveURL(baseURL, raw)
		if u == "" || seen[u] {
			return
		}
		seen[u] = true
		urls = append(urls, u)
	}

	doc.Find(".tile-images.preview-images a[href], .preview-images a[href]").Each(func(_ int, sel *goquery.Selection) {
		if strings.Contains(sel.AttrOr("class", ""), "preview-video-container") {
			return
		}
		if href, ok := sel.Attr("href"); ok {
			addURL(href)
		}
	})

	if len(urls) == 0 {
		doc.Find(".tile-images.preview-images img, .preview-images img").Each(func(_ int, sel *goquery.Selection) {
			for _, attr := range []string{"data-original", "data-src", "src"} {
				if src, ok := sel.Attr(attr); ok {
					addURL(src)
					return
				}
			}
		})
	}

	return urls
}

func extractTrailerURL(doc *goquery.Document, baseURL string) string {
	for _, selector := range []string{
		"#preview-video source[src]",
		"video#preview-video source[src]",
		"video source[src]",
	} {
		if src := doc.Find(selector).First().AttrOr("src", ""); src != "" {
			return scraperutil.ResolveURL(baseURL, src)
		}
	}
	return ""
}
