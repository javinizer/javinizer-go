package libredmm

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraper/image/placeholder"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

const (
	defaultBaseURL      = "https://www.libredmm.com"
	defaultPollAttempts = 4
	defaultPollInterval = 1500 * time.Millisecond
	minRetryAfterDelay  = 1 * time.Second
	maxRetryAfterDelay  = 10 * time.Second
)

var (
	cidRegex         = regexp.MustCompile(`(?i)(?:^|[?&])(cid|id)=([^&]+)`)
	libreDMPathRegex = regexp.MustCompile(`/movies/([^/?&]+)`)
	ansiEscapeRegex  = regexp.MustCompile("\x1b\\[[0-9;]*[a-zA-Z]")
	escCharRegex     = regexp.MustCompile("\x1b")
	controlCharRegex = regexp.MustCompile("[\x00-\x08\x0b\x0c\x0e-\x1f]")
)

type namedEntity struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type actressPayload struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Ruby     string `json:"ruby"`
	ImageURL string `json:"image_url"`
}

type coverPayload struct {
	URL      string `json:"url"`
	ThumbURL string `json:"thumb_url"`
	Source   string `json:"source"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	Kind     string `json:"kind"`
}

type reviewPayload struct {
	Average float64 `json:"average"`
	Count   int     `json:"count"`
}

type productPayload struct {
	ContentID   string `json:"content_id"`
	Service     string `json:"service"`
	Floor       string `json:"floor"`
	URL         string `json:"url"`
	Title       string `json:"title"`
	ReleaseDate string `json:"release_date"`
	Preferred   bool   `json:"preferred"`
}

type moviePayload struct {
	Code              string           `json:"code"`
	BaseCode          string           `json:"base_code"`
	WorkAnchor        string           `json:"work_anchor"`
	PseudoCode        string           `json:"pseudo_code"`
	Title             string           `json:"title"`
	ReleaseDate       string           `json:"release_date"`
	RuntimeMinutes    int              `json:"runtime_minutes"`
	Description       string           `json:"description"`
	Cover             *coverPayload    `json:"cover"`
	SampleImages      []string         `json:"sample_images"`
	SampleImagesSmall []string         `json:"sample_images_small"`
	Review            *reviewPayload   `json:"review"`
	Actresses         []actressPayload `json:"actresses"`
	Makers            []namedEntity    `json:"makers"`
	Labels            []namedEntity    `json:"labels"`
	Series            []namedEntity    `json:"series"`
	Directors         []namedEntity    `json:"directors"`
	Genres            []namedEntity    `json:"genres"`
	Products          []productPayload `json:"products"`
}

type workSummary struct {
	Code        string           `json:"code"`
	BaseCode    string           `json:"base_code"`
	Maker       string           `json:"maker"`
	Title       string           `json:"title"`
	ReleaseDate string           `json:"release_date"`
	ThumbURL    string           `json:"thumb_url"`
	CoverURL    string           `json:"cover_url"`
	CoverKind   string           `json:"cover_kind"`
	Review      *reviewPayload   `json:"review"`
	Actresses   []actressPayload `json:"actresses"`
}

type apiResponse struct {
	Movie  *moviePayload `json:"movie"`
	Code   string        `json:"code"`
	Works  []workSummary `json:"works"`
	Title  string        `json:"title"`
	Status int           `json:"status"`
	Detail string        `json:"detail"`
	Err    string        `json:"err"`
}

func (r *apiResponse) errorMessage() string {
	if r == nil {
		return ""
	}
	return cmp.Or(scraperutil.CleanString(r.Err), scraperutil.CleanString(r.Detail), scraperutil.CleanString(r.Title))
}

type scraper struct {
	scraperutil.BaseScraper
	mediaClient     *resty.Client
	pollInterval    time.Duration
	maxPollAttempts int
}

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig, downloadProxy ...*models.ProxyConfig) *scraper {
	result := httpclient.InitScraperClient(settings, globalProxy, globalFlareSolverr,
		httpclient.WithHeaders(httpclient.CombineHeaders(
			httpclient.JSONAPIHeaders(),
			httpclient.UserAgentHeader(settings.UserAgent),
			map[string]string{"Accept-Language": "ja,en-US;q=0.8,en;q=0.6"},
		)),
	)

	return &scraper{
		BaseScraper:     scraperutil.NewBaseScraper("LibreDMM", defaultBaseURL, settings, result),
		mediaClient:     scraperutil.NewOptionalImageClient(settings, globalProxy, downloadProxy...),
		pollInterval:    defaultPollInterval,
		maxPollAttempts: defaultPollAttempts,
	}
}

func (s *scraper) Name() string { return "libredmm" }

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.Settings, "libredmm.com")
}

func (s *scraper) mediaHTTPClient() *resty.Client {
	if s.mediaClient != nil {
		return s.mediaClient
	}
	return s.Client
}

func (s *scraper) CanHandleURL(rawURL string) bool {
	return scraperutil.URLMatchesHost(rawURL, "libredmm.com")
}

func (s *scraper) ExtractIDFromURL(urlStr string) (string, error) {
	u, err := url.Parse(urlStr)
	if err != nil {
		return "", err
	}
	if q := strings.TrimSpace(u.Query().Get("q")); q != "" {
		return q, nil
	}
	if matches := libreDMPathRegex.FindStringSubmatch(u.Path); len(matches) > 1 {
		return strings.TrimSuffix(matches[1], ".json"), nil
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) >= 2 && strings.EqualFold(parts[0], "cid") {
		id, _ := url.PathUnescape(parts[1])
		if id = strings.TrimSuffix(id, ".json"); id != "" {
			return id, nil
		}
	}
	return "", fmt.Errorf("failed to extract ID from LibreDMM URL")
}

func (s *scraper) ScrapeURL(ctx context.Context, urlStr string) (*models.ScraperResult, error) {
	if !s.CanHandleURL(urlStr) {
		return nil, models.NewScraperNotFoundError("LibreDMM", "URL not handled by LibreDMM scraper")
	}
	if !s.Enabled {
		return nil, fmt.Errorf("LibreDMM scraper is disabled")
	}

	id, err := s.ExtractIDFromURL(urlStr)
	if err != nil {
		return nil, fmt.Errorf("failed to extract ID from URL: %w", err)
	}

	targetURL, ok := normalizeMovieURL(urlStr, s.BaseURL)
	if !ok {
		targetURL, err = s.GetURL(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("failed to normalize URL: %w", err)
		}
	}
	return s.pollMovieCtx(ctx, targetURL, id)
}

func (s *scraper) ResolveSearchQuery(input string) (string, bool) {
	return normalizeMovieURL(strings.TrimSpace(input), s.BaseURL)
}

func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("movie ID cannot be empty")
	}
	if normalized, ok := normalizeMovieURL(id, s.BaseURL); ok {
		return normalized, nil
	}
	if scraperutil.IsHTTPURL(id) {
		if extracted := extractIDFromURL(id); extracted != "" {
			return buildSearchURL(s.BaseURL, extracted), nil
		}
	}
	return buildSearchURL(s.BaseURL, id), nil
}

func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.Enabled {
		return nil, fmt.Errorf("LibreDMM scraper is disabled")
	}
	targetURL, err := s.GetURL(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.pollMovieCtx(ctx, targetURL, id)
}

func (s *scraper) pollMovieCtx(ctx context.Context, targetURL, fallbackID string) (*models.ScraperResult, error) {
	attempts := max(s.maxPollAttempts, 1)
	disambiguated := false
	for attempt := 1; ; attempt++ {
		resp, finalURL, status, retryAfter, err := s.fetchMovieJSONCtx(ctx, targetURL)
		if err != nil {
			return nil, fmt.Errorf("failed to query LibreDMM: %w", err)
		}
		if finalURL != "" {
			targetURL = finalURL
		}

		switch status {
		case http.StatusOK:
			if msg := scraperutil.CleanString(resp.Err); msg != "" {
				return nil, fmt.Errorf("LibreDMM returned error: %s", msg)
			}
			if resp.Movie != nil {
				result := payloadToResult(resp.Movie, targetURL, fallbackID, s.mediaHTTPClient().GetClient())
				s.filterPlaceholderScreenshotsCtx(ctx, result)
				return result, nil
			}
			if !disambiguated {
				if workCode := selectPreferredWorkCode(resp.Works); workCode != "" {
					if nextURL := buildMovieAPIURL(s.BaseURL, workCode); nextURL != targetURL {
						targetURL = nextURL
						disambiguated = true
						attempt--
						continue
					}
				}
			}
			if msg := resp.errorMessage(); msg != "" {
				return nil, fmt.Errorf("LibreDMM returned error: %s", msg)
			}
			return nil, models.NewScraperNotFoundError("LibreDMM", fmt.Sprintf("movie %s not found on LibreDMM", fallbackID))
		case http.StatusAccepted:
			msg := cmp.Or(resp.errorMessage(), "processing")
			if attempt == attempts {
				return nil, fmt.Errorf("LibreDMM is still %s for %s", msg, fallbackID)
			}
			timer := time.NewTimer(s.pollWaitDuration(retryAfter))
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		case http.StatusNotFound:
			return nil, models.NewScraperNotFoundError("LibreDMM", fmt.Sprintf("movie %s not found on LibreDMM", fallbackID))
		case http.StatusBadGateway:
			msg := "LibreDMM is temporarily unavailable (HTTP 502 Bad Gateway; host may be down)"
			if detail := resp.errorMessage(); detail != "" {
				msg += ": " + detail
			}
			return nil, models.NewScraperStatusError("LibreDMM", http.StatusBadGateway, msg)
		default:
			msg := fmt.Sprintf("LibreDMM returned status code %d", status)
			if detail := resp.errorMessage(); detail != "" {
				msg += ": " + detail
			}
			return nil, models.NewScraperStatusError("LibreDMM", status, msg)
		}
	}
}

func (s *scraper) pollWaitDuration(retryAfter time.Duration) time.Duration {
	if s.pollInterval <= 0 {
		return 0
	}
	if retryAfter > 0 {
		return min(max(retryAfter, minRetryAfterDelay), maxRetryAfterDelay)
	}
	return s.pollInterval
}

func (s *scraper) fetchMovieJSONCtx(ctx context.Context, targetURL string) (*apiResponse, string, int, time.Duration, error) {
	if err := s.RateLimiter.Wait(ctx); err != nil {
		return nil, "", 0, 0, err
	}

	resp, err := s.Client.R().SetContext(ctx).Get(targetURL)
	if err != nil {
		return nil, "", 0, 0, err
	}

	status := resp.StatusCode()
	retryAfter := parseRetryAfter(resp.Header().Get("Retry-After"), time.Now())
	body := resp.Body()

	if status == http.StatusOK && isHTMLResponse(resp.Header().Get("Content-Type"), body) {
		return nil, "", status, retryAfter, fmt.Errorf("unexpected HTML response from LibreDMM")
	}

	payload := &apiResponse{}
	if len(body) > 0 {
		if err := json.Unmarshal([]byte(stripANSICodes(string(body))), payload); err != nil && status == http.StatusOK {
			return nil, "", status, retryAfter, fmt.Errorf("failed to parse JSON response: %w", err)
		}
	}

	finalURL := targetURL
	if raw := resp.RawResponse; raw != nil && raw.Request != nil && raw.Request.URL != nil {
		finalURL = raw.Request.URL.String()
	}
	if cl := strings.TrimSpace(resp.Header().Get("Content-Location")); cl != "" {
		if resolved := scraperutil.ResolveURL(s.BaseURL, cl); resolved != "" {
			finalURL = resolved
		}
	}
	if canonical, ok := normalizeMovieURL(finalURL, s.BaseURL); ok {
		finalURL = canonical
	}

	return payload, finalURL, status, retryAfter, nil
}

// PayloadToResult converts a LibreDMM movie payload to a ScraperResult.
func PayloadToResult(payload *moviePayload, sourceURL, fallbackID string, client *http.Client) *models.ScraperResult {
	return payloadToResult(payload, sourceURL, fallbackID, client)
}

func payloadToResult(payload *moviePayload, sourceURL, fallbackID string, client *http.Client) *models.ScraperResult {
	if payload == nil {
		payload = &moviePayload{}
	}

	id := cmp.Or(
		scraperutil.CleanString(payload.BaseCode),
		scraperutil.CleanString(payload.Code),
		scraperutil.CleanString(extractIDFromURL(sourceURL)),
		scraperutil.CleanString(fallbackID),
	)
	contentID := cmp.Or(selectPreferredContentID(payload.Products), id)
	title := cmp.Or(scraperutil.CleanString(payload.Title), id)

	result := &models.ScraperResult{
		Source:        "libredmm",
		Language:      "ja",
		SourceURL:     toMovieWebURL(sourceURL, payload.Code),
		ID:            id,
		ContentID:     contentID,
		Title:         title,
		OriginalTitle: title,
		Description:   scraperutil.CleanString(payload.Description),
		ReleaseDate:   parseReleaseDate(payload.ReleaseDate),
		Director:      firstNamedEntity(payload.Directors),
		Maker:         firstNamedEntity(payload.Makers),
		Label:         firstNamedEntity(payload.Labels),
		Series:        firstNamedEntity(payload.Series),
		Genres:        dedupeNamedEntities(payload.Genres),
		Actresses:     parseActresses(payload.Actresses, sourceURL),
	}
	if payload.RuntimeMinutes > 0 {
		result.Runtime = payload.RuntimeMinutes
	}

	coverURL := ""
	if payload.Cover != nil {
		coverURL = cmp.Or(scraperutil.CleanString(payload.Cover.URL), scraperutil.CleanString(payload.Cover.ThumbURL))
	}
	result.CoverURL = scraperutil.NormalizeDMMCoverURL(scraperutil.ResolveURL(sourceURL, coverURL))
	scraperutil.ResolveOptimalPoster(result, client)

	sampleImages := payload.SampleImages
	if len(sampleImages) == 0 {
		sampleImages = payload.SampleImagesSmall
	}
	result.ScreenshotURL = dedupeResolvedURLs(sampleImages, sourceURL)

	if payload.Review != nil && (payload.Review.Average > 0 || payload.Review.Count > 0) {
		result.Rating = &models.Rating{
			Score: payload.Review.Average * 2,
			Votes: payload.Review.Count,
		}
	}

	return result
}

func selectPreferredWorkCode(works []workSummary) string {
	for _, w := range works {
		if code := scraperutil.CleanString(w.Code); code != "" {
			return code
		}
	}
	return ""
}

func selectPreferredContentID(products []productPayload) string {
	firstNonEmptyID := ""
	for _, p := range products {
		cid := scraperutil.CleanString(p.ContentID)
		if cid == "" {
			continue
		}
		if p.Preferred {
			return cid
		}
		if firstNonEmptyID == "" {
			firstNonEmptyID = cid
		}
	}
	return firstNonEmptyID
}

func firstNamedEntity(entities []namedEntity) string {
	for _, e := range entities {
		if cleaned := scraperutil.CleanString(e.Name); cleaned != "" {
			return cleaned
		}
	}
	return ""
}

func dedupeNamedEntities(entities []namedEntity) []string {
	values := make([]string, len(entities))
	for i, e := range entities {
		values[i] = e.Name
	}
	return dedupeStrings(values)
}

func parseReleaseDate(raw string) *time.Time {
	raw = scraperutil.CleanString(raw)
	if raw == "" {
		return nil
	}
	for _, f := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(f, raw); err == nil {
			return &t
		}
	}
	return nil
}

func parseActresses(entries []actressPayload, base string) []models.ActressInfo {
	seen := make(map[string]bool, len(entries))
	out := make([]models.ActressInfo, 0, len(entries))

	for _, actress := range entries {
		name := scraperutil.CleanString(actress.Name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		info := scraperutil.ActressFromName(name)
		info.ThumbURL = toHTTPS(scraperutil.ResolveURL(base, actress.ImageURL))
		if actress.ID > 0 {
			info.DMMID = actress.ID
		}
		out = append(out, info)
	}
	return out
}

func dedupeResolvedURLs(urls []string, base string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(urls))
	for _, raw := range urls {
		if u := imageutil.NormalizeDMMScreenshotURL(scraperutil.ResolveURL(base, raw)); u != "" && !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	return out
}

func dedupeStrings(values []string) []string {
	return scraperutil.DedupeCleanStrings(values)
}

func normalizeMovieURL(raw, base string) (string, bool) {
	parsed := scraperutil.ParseHTTPURL(raw)
	if parsed == nil || !scraperutil.MatchesHostSuffix(parsed.Hostname(), "libredmm.com") {
		return "", false
	}
	if queryID := scraperutil.CleanString(parsed.Query().Get("q")); queryID != "" && strings.Contains(strings.ToLower(parsed.Path), "/search") {
		return buildMovieAPIURL(base, queryID), true
	}
	if id := extractPathID(parsed.Path); id != "" {
		return buildMovieAPIURL(base, id), true
	}
	return "", false
}

func extractPathID(rawPath string) string {
	parts := strings.Split(strings.Trim(rawPath, "/"), "/")
	var segment string
	switch {
	case len(parts) >= 4 && strings.EqualFold(parts[0], "api") && strings.EqualFold(parts[1], "v1") && strings.EqualFold(parts[2], "movies"):
		segment = parts[3]
	case len(parts) >= 2 && (strings.EqualFold(parts[0], "movies") || strings.EqualFold(parts[0], "cid")):
		segment = parts[1]
	default:
		return ""
	}
	id, _ := url.PathUnescape(segment)
	return scraperutil.CleanString(strings.TrimSuffix(id, ".json"))
}

func buildMovieAPIURL(baseURL, id string) string {
	return fmt.Sprintf("%s/api/v1/movies/%s", strings.TrimRight(strings.TrimSpace(baseURL), "/"), url.PathEscape(strings.TrimSpace(id)))
}

func buildSearchURL(baseURL, query string) string {
	return buildMovieAPIURL(baseURL, query)
}

func extractIDFromURL(raw string) string {
	if raw == "" {
		return ""
	}
	if matches := cidRegex.FindStringSubmatch(raw); len(matches) > 2 {
		if decoded, err := url.QueryUnescape(matches[2]); err == nil && strings.TrimSpace(decoded) != "" {
			return strings.TrimSpace(decoded)
		}
		return strings.TrimSpace(matches[2])
	}
	if parsed, err := url.Parse(raw); err == nil {
		return extractPathID(parsed.Path)
	}
	return ""
}

func toMovieWebURL(sourceURL, movieCode string) string {
	code := scraperutil.CleanString(movieCode)
	parsed, err := url.Parse(strings.TrimSpace(sourceURL))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return stripJSONSuffix(sourceURL)
	}

	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	isAPIPath := len(parts) >= 4 && strings.EqualFold(parts[0], "api") && strings.EqualFold(parts[1], "v1") && strings.EqualFold(parts[2], "movies")
	isMoviePath := len(parts) >= 2 && (strings.EqualFold(parts[0], "movies") || strings.EqualFold(parts[0], "cid"))

	targetID := ""
	if code != "" && (isAPIPath || isMoviePath) {
		targetID = code
	} else if isAPIPath {
		targetID = extractPathID(parsed.Path)
	}
	if targetID != "" {
		parsed.Path = "/movies/" + targetID
		parsed.RawPath = ""
		parsed.RawQuery = ""
		parsed.Fragment = ""
		return parsed.String()
	}

	return stripJSONSuffix(sourceURL)
}

func stripJSONSuffix(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return strings.TrimSuffix(raw, ".json")
	}
	parsed.Path = strings.TrimSuffix(parsed.Path, ".json")
	return parsed.String()
}

func toHTTPS(raw string) string {
	raw = strings.TrimSpace(raw)
	if rest, ok := strings.CutPrefix(raw, "http://"); ok {
		return "https://" + rest
	}
	return raw
}

func parseRetryAfter(raw string, now time.Time) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if secs, err := strconv.Atoi(raw); err == nil {
		if secs > 0 {
			return time.Duration(secs) * time.Second
		}
		return 0
	}
	if t, err := http.ParseTime(raw); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}

func isHTMLResponse(contentType string, body []byte) bool {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(string(body)))
	return strings.HasPrefix(lower, "<!doctype html") || strings.HasPrefix(lower, "<html")
}

func stripANSICodes(s string) string {
	s = strings.TrimSpace(controlCharRegex.ReplaceAllString(escCharRegex.ReplaceAllString(ansiEscapeRegex.ReplaceAllString(s, ""), ""), ""))
	if idx := strings.IndexAny(s, "{["); idx > 0 {
		s = s[idx:]
	}
	return s
}

func (s *scraper) filterPlaceholderScreenshotsCtx(ctx context.Context, result *models.ScraperResult) {
	result.ScreenshotURL = placeholder.FilterDMMURLs(ctx, s.mediaHTTPClient(), &s.Settings, result.ScreenshotURL, "libredmm")
}
