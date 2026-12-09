package libredmm

import (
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
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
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
	if msg := scraperutil.CleanString(r.Err); msg != "" {
		return msg
	}
	if msg := scraperutil.CleanString(r.Detail); msg != "" {
		return msg
	}
	if msg := scraperutil.CleanString(r.Title); msg != "" {
		return msg
	}
	return ""
}

type scraper struct {
	client          *resty.Client
	mediaClient     *resty.Client
	enabled         bool
	baseURL         string
	rateLimiter     *ratelimit.Limiter
	pollInterval    time.Duration
	maxPollAttempts int
	settings        models.ScraperSettings
}

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig, downloadProxy ...*models.ProxyConfig) *scraper {
	result := httpclient.InitScraperClient(settings, globalProxy, globalFlareSolverr,
		httpclient.WithHeaders(httpclient.CombineHeaders(
			httpclient.JSONAPIHeaders(),
			httpclient.UserAgentHeader(settings.UserAgent),
			map[string]string{"Accept-Language": "ja,en-US;q=0.8,en;q=0.6"},
		)),
	)

	var mediaClient *resty.Client
	if hasDownloadProxy(settings, downloadProxy) {
		mediaClient = httpclient.NewImageClient(settings, globalProxy, downloadProxy...)
	}

	s := &scraper{
		client:          result.Client,
		mediaClient:     mediaClient,
		enabled:         settings.Enabled,
		baseURL:         scraperutil.ResolveBaseURL(settings.BaseURL, defaultBaseURL),
		rateLimiter:     ratelimit.NewLimiter(time.Duration(settings.RateLimit) * time.Millisecond),
		pollInterval:    defaultPollInterval,
		maxPollAttempts: defaultPollAttempts,
		settings:        *settings,
	}

	if result.ProxyEnabled && strings.TrimSpace(result.ProxyProfile.URL) != "" {
		logging.Infof("LibreDMM: Using proxy %s", httpclient.SanitizeProxyURL(result.ProxyProfile.URL))
	}

	return s
}

func hasDownloadProxy(settings *models.ScraperSettings, downloadProxy []*models.ProxyConfig) bool {
	if len(downloadProxy) > 0 && downloadProxy[0] != nil {
		return true
	}
	return settings != nil && settings.DownloadProxy != nil
}

func (s *scraper) mediaHTTPClient() *resty.Client {
	if s.mediaClient != nil {
		return s.mediaClient
	}
	return s.client
}

func (s *scraper) Name() string { return "libredmm" }

func (s *scraper) IsEnabled() bool { return s.enabled }

func (s *scraper) Config() *models.ScraperSettings {
	cloned := s.settings.Clone()
	return &cloned
}

func (s *scraper) Close() error {
	return nil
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

	matches := libreDMPathRegex.FindStringSubmatch(u.Path)
	if len(matches) > 1 {
		return strings.TrimSuffix(matches[1], ".json"), nil
	}

	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) >= 2 && strings.EqualFold(parts[0], "cid") {
		id, _ := url.PathUnescape(parts[1])
		id = strings.TrimSuffix(id, ".json")
		if id != "" {
			return id, nil
		}
	}

	return "", fmt.Errorf("failed to extract ID from LibreDMM URL")
}

func (s *scraper) ScrapeURL(ctx context.Context, urlStr string) (*models.ScraperResult, error) {
	if !s.CanHandleURL(urlStr) {
		return nil, models.NewScraperNotFoundError("LibreDMM", "URL not handled by LibreDMM scraper")
	}

	if !s.enabled {
		return nil, fmt.Errorf("LibreDMM scraper is disabled")
	}

	id, err := s.ExtractIDFromURL(urlStr)
	if err != nil {
		return nil, fmt.Errorf("failed to extract ID from URL: %w", err)
	}

	var targetURL string
	if normalized, ok := normalizeMovieURL(urlStr, s.baseURL); ok {
		targetURL = normalized
	} else {
		targetURL, err = s.getURLCtx(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("failed to normalize URL: %w", err)
		}
	}

	return s.pollMovieCtx(ctx, targetURL, id)
}

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.settings, "libredmm.com")
}

func (s *scraper) ResolveSearchQuery(input string) (string, bool) {
	normalized, ok := normalizeMovieURL(strings.TrimSpace(input), s.baseURL)
	if !ok {
		return "", false
	}
	return normalized, true
}

func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	return s.getURLCtx(ctx, id)
}

func (s *scraper) getURLCtx(ctx context.Context, id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("movie ID cannot be empty")
	}

	if normalized, ok := normalizeMovieURL(id, s.baseURL); ok {
		return normalized, nil
	}

	if scraperutil.IsHTTPURL(id) {
		if extracted := extractIDFromURL(id); extracted != "" {
			return buildSearchURL(s.baseURL, extracted), nil
		}
	}

	return buildSearchURL(s.baseURL, id), nil
}

func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.enabled {
		return nil, fmt.Errorf("LibreDMM scraper is disabled")
	}

	targetURL, err := s.getURLCtx(ctx, id)
	if err != nil {
		return nil, err
	}

	return s.pollMovieCtx(ctx, targetURL, id)
}

func (s *scraper) pollMovieCtx(ctx context.Context, targetURL, fallbackID string) (*models.ScraperResult, error) {
	attempts := s.maxPollAttempts
	if attempts < 1 {
		attempts = 1
	}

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
					nextURL := buildMovieAPIURL(s.baseURL, workCode)
					if nextURL != targetURL {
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
			msg := resp.errorMessage()
			if msg == "" {
				msg = "processing"
			}
			if attempt == attempts {
				return nil, fmt.Errorf("LibreDMM is still %s for %s", msg, fallbackID)
			}
			wait := s.pollWaitDuration(retryAfter)
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		case http.StatusNotFound:
			return nil, models.NewScraperNotFoundError("LibreDMM", fmt.Sprintf("movie %s not found on LibreDMM", fallbackID))
		case http.StatusBadGateway:
			msg := resp.errorMessage()
			if msg != "" {
				return nil, models.NewScraperStatusError(
					"LibreDMM",
					http.StatusBadGateway,
					fmt.Sprintf("LibreDMM is temporarily unavailable (HTTP 502 Bad Gateway; host may be down): %s", msg),
				)
			}
			return nil, models.NewScraperStatusError(
				"LibreDMM",
				http.StatusBadGateway,
				"LibreDMM is temporarily unavailable (HTTP 502 Bad Gateway; host may be down)",
			)
		default:
			if msg := resp.errorMessage(); msg != "" {
				return nil, models.NewScraperStatusError(
					"LibreDMM",
					status,
					fmt.Sprintf("LibreDMM returned status code %d: %s", status, msg),
				)
			}
			return nil, models.NewScraperStatusError(
				"LibreDMM",
				status,
				fmt.Sprintf("LibreDMM returned status code %d", status),
			)
		}
	}
}

func (s *scraper) pollWaitDuration(retryAfter time.Duration) time.Duration {
	if s.pollInterval <= 0 {
		return 0
	}
	if retryAfter > 0 {
		if retryAfter < minRetryAfterDelay {
			return minRetryAfterDelay
		}
		if retryAfter > maxRetryAfterDelay {
			return maxRetryAfterDelay
		}
		return retryAfter
	}
	return s.pollInterval
}

func (s *scraper) fetchMovieJSONCtx(ctx context.Context, targetURL string) (*apiResponse, string, int, time.Duration, error) {
	if err := s.rateLimiter.Wait(ctx); err != nil {
		return nil, "", 0, 0, err
	}

	resp, err := s.client.R().SetContext(ctx).Get(targetURL)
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
		cleanBody := stripANSICodes(string(body))
		if err := json.Unmarshal([]byte(cleanBody), payload); err != nil && status == http.StatusOK {
			return nil, "", status, retryAfter, fmt.Errorf("failed to parse JSON response: %w", err)
		}
	}

	finalURL := targetURL
	if raw := resp.RawResponse; raw != nil && raw.Request != nil && raw.Request.URL != nil {
		finalURL = raw.Request.URL.String()
	}
	if cl := strings.TrimSpace(resp.Header().Get("Content-Location")); cl != "" {
		if resolved := scraperutil.ResolveURL(s.baseURL, cl); resolved != "" {
			finalURL = resolved
		}
	}
	if canonical, ok := normalizeMovieURL(finalURL, s.baseURL); ok {
		finalURL = canonical
	}

	return payload, finalURL, status, retryAfter, nil
}

// PayloadToResult converts a LibreDMM movie payload to a ScraperResult.
func PayloadToResult(payload *moviePayload, sourceURL, fallbackID string, client *http.Client) *models.ScraperResult {
	return payloadToResult(payload, sourceURL, fallbackID, client)
}

func payloadToResult(payload *moviePayload, sourceURL, fallbackID string, client *http.Client) *models.ScraperResult {
	result := &models.ScraperResult{
		Source:   "libredmm",
		Language: "ja",
	}

	if payload == nil {
		payload = &moviePayload{}
	}

	result.SourceURL = toMovieWebURL(sourceURL, payload.Code)

	id := scraperutil.CleanString(payload.BaseCode)
	if id == "" {
		id = scraperutil.CleanString(payload.Code)
	}
	if id == "" {
		id = scraperutil.CleanString(extractIDFromURL(sourceURL))
	}
	if id == "" {
		id = scraperutil.CleanString(fallbackID)
	}
	result.ID = id

	contentID := selectPreferredContentID(payload.Products)
	if contentID == "" {
		contentID = id
	}
	result.ContentID = contentID

	title := scraperutil.CleanString(payload.Title)
	if title == "" {
		title = id
	}
	result.Title = title
	result.OriginalTitle = title
	result.Description = scraperutil.CleanString(payload.Description)

	if t := parseReleaseDate(payload.ReleaseDate); t != nil {
		result.ReleaseDate = t
	}
	if payload.RuntimeMinutes > 0 {
		result.Runtime = payload.RuntimeMinutes
	}

	result.Director = firstNamedEntity(payload.Directors)
	result.Maker = firstNamedEntity(payload.Makers)
	result.Label = firstNamedEntity(payload.Labels)
	result.Series = firstNamedEntity(payload.Series)
	result.Genres = dedupeNamedEntities(payload.Genres)
	result.Actresses = parseActresses(payload.Actresses, sourceURL)

	coverURL := ""
	if payload.Cover != nil {
		coverURL = scraperutil.CleanString(payload.Cover.URL)
		if coverURL == "" {
			coverURL = scraperutil.CleanString(payload.Cover.ThumbURL)
		}
	}
	result.CoverURL = imageutil.NormalizeDMMScreenshotURL(scraperutil.ResolveURL(sourceURL, coverURL))
	result.CoverURL = imageutil.UpgradeCoverResolution(result.CoverURL)
	result.CoverURL = imageutil.UpgradeDMMCoverCDN(result.CoverURL)
	if result.CoverURL != "" {
		posterURL, shouldCrop := imageutil.GetOptimalPosterURL(result.CoverURL, client)
		result.ShouldCropPoster = shouldCrop
		if shouldCrop || posterURL == "" {
			result.PosterURL = result.CoverURL
		} else {
			result.PosterURL = posterURL
		}
	}
	if result.PosterURL == "" {
		result.PosterURL = result.CoverURL
	}

	sampleImages := payload.SampleImages
	if len(sampleImages) == 0 {
		sampleImages = payload.SampleImagesSmall
	}
	result.ScreenshotURL = dedupeResolvedURLs(sampleImages, sourceURL)

	if payload.Review != nil && (payload.Review.Average > 0 || payload.Review.Count > 0) {
		result.Rating = &models.Rating{
			// DMM reviews average 1-5 stars; ratings are stored on a 10-point scale.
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
	values := make([]string, 0, len(entities))
	for _, e := range entities {
		values = append(values, e.Name)
	}
	return dedupeStrings(values)
}

func parseReleaseDate(raw string) *time.Time {
	raw = scraperutil.CleanString(raw)
	if raw == "" {
		return nil
	}

	formats := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02",
		"2006-01-02 15:04:05",
	}
	for _, f := range formats {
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

		info := models.ActressInfo{
			ThumbURL: toHTTPS(scraperutil.ResolveURL(base, actress.ImageURL)),
		}
		if actress.ID > 0 {
			info.DMMID = actress.ID
		}
		if scraperutil.HasJapanese(name) {
			info.JapaneseName = name
		} else {
			parts := strings.Fields(name)
			switch len(parts) {
			case 1:
				info.FirstName = parts[0]
			default:
				info.FirstName = parts[0]
				info.LastName = strings.Join(parts[1:], " ")
			}
		}

		out = append(out, info)
	}

	return out
}

func dedupeResolvedURLs(urls []string, base string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(urls))

	for _, raw := range urls {
		u := imageutil.NormalizeDMMScreenshotURL(scraperutil.ResolveURL(base, raw))
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		out = append(out, u)
	}

	return out
}

func dedupeStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))

	for _, value := range values {
		v := scraperutil.CleanString(value)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}

	return out
}

func normalizeMovieURL(raw, base string) (string, bool) {
	parsed := scraperutil.ParseHTTPURL(raw)
	if parsed == nil {
		return "", false
	}
	host := strings.ToLower(parsed.Hostname())
	if host != "libredmm.com" && !strings.HasSuffix(host, ".libredmm.com") {
		return "", false
	}

	queryID := scraperutil.CleanString(parsed.Query().Get("q"))
	if queryID != "" && strings.Contains(strings.ToLower(parsed.Path), "/search") {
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
	id = strings.TrimSuffix(id, ".json")
	return scraperutil.CleanString(id)
}

func buildMovieAPIURL(baseURL, id string) string {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	return fmt.Sprintf("%s/api/v1/movies/%s", baseURL, url.PathEscape(strings.TrimSpace(id)))
}

func buildSearchURL(baseURL, query string) string {
	return buildMovieAPIURL(baseURL, query)
}

func extractIDFromURL(raw string) string {
	if raw == "" {
		return ""
	}
	if matches := cidRegex.FindStringSubmatch(raw); len(matches) > 2 {
		decoded, err := url.QueryUnescape(matches[2])
		if err == nil && strings.TrimSpace(decoded) != "" {
			return strings.TrimSpace(decoded)
		}
		return strings.TrimSpace(matches[2])
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}

	return extractPathID(parsed.Path)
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

	if code != "" && (isAPIPath || isMoviePath) {
		parsed.Path = "/movies/" + code
		parsed.RawPath = ""
		parsed.RawQuery = ""
		parsed.Fragment = ""
		return parsed.String()
	}

	if isAPIPath {
		if id := extractPathID(parsed.Path); id != "" {
			parsed.Path = "/movies/" + id
			parsed.RawPath = ""
			parsed.RawQuery = ""
			parsed.Fragment = ""
			return parsed.String()
		}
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
	if strings.HasPrefix(raw, "http://") {
		return "https://" + strings.TrimPrefix(raw, "http://")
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
	s = ansiEscapeRegex.ReplaceAllString(s, "")
	s = escCharRegex.ReplaceAllString(s, "")
	s = controlCharRegex.ReplaceAllString(s, "")

	s = strings.TrimSpace(s)
	if len(s) > 0 && s[0] != '{' && s[0] != '[' {
		for i, c := range s {
			if c == '{' || c == '[' {
				s = s[i:]
				break
			}
		}
	}

	return s
}

func (s *scraper) filterPlaceholderScreenshotsCtx(ctx context.Context, result *models.ScraperResult) {
	if len(result.ScreenshotURL) == 0 {
		return
	}

	cfg := placeholder.ConfigFromSettings(&s.settings, placeholder.DefaultDMMPlaceholderHashes)
	filtered, count := placeholder.FilterURLs(ctx, s.mediaHTTPClient(), result.ScreenshotURL, cfg)
	if count > 0 {
		logging.Debugf("libredmm: Filtered %d placeholder screenshots", count)
		result.ScreenshotURL = filtered
	}
}
