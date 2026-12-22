package r18dev

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
	"github.com/javinizer/javinizer-go/internal/remasterid"
	"github.com/javinizer/javinizer-go/internal/scraper/image/placeholder"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

const (
	baseURL = "https://r18.dev"
	apiURL  = baseURL + "/videos/vod/movies/detail/-/combined=%s/json"
)

var (
	r18IDRegex            = regexp.MustCompile(`/(id|combined)=([^/?&]+)`)
	dmmPrefixRegex        = regexp.MustCompile(`^(\d+)([a-zA-Z].*)$`)
	contentIDFullRegex    = regexp.MustCompile(`^(\d*)([a-z]+)(\d+)(.*)$`)
	underscorePrefixRegex = regexp.MustCompile(`^([a-z])_(\d+)([a-z]+)(\d+)(.*)$`)
	specialCharsRegex     = regexp.MustCompile(`[^a-z0-9_]`)
)

type scraper struct {
	scraperutil.BaseScraper
	mediaClient       *resty.Client
	language          string
	maxRetries        int
	respectRetryAfter bool
	retryBackoffBase  time.Duration
	dumpLookup        models.R18DevDumpLookup
	legacyDump        bool
	dumpMaxAgeDays    int
	dumpSourceDate    atomic.Pointer[time.Time]
	requiredFields    []string
}

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig, dumpLookup models.R18DevDumpLookup, downloadProxy ...*models.ProxyConfig) *scraper {
	result := httpclient.InitScraperClient(settings, globalProxy, globalFlareSolverr,
		httpclient.WithHeaders(httpclient.R18DevHeaders()),
		httpclient.WithHeaders(httpclient.RefererHeader("https://r18.dev/")),
		httpclient.WithHeaders(httpclient.UserAgentHeader(settings.UserAgent)),
	)
	client := result.Client

	language := scraperutil.NormalizeLanguage(settings.Language)

	client.SetHeader("Accept", "application/json, text/html, */*")
	if language == "ja" {
		client.SetHeader("Accept-Language", "ja,en-US;q=0.8,en;q=0.6")
	} else {
		client.SetHeader("Accept-Language", "en-US,en;q=0.9,ja;q=0.8")
	}
	client.SetHeader("Accept-Encoding", "gzip")
	client.SetHeader("Connection", "keep-alive")

	maxRetries := settings.RetryCount
	if maxRetries == 0 && !settings.HasExplicitRetryCount() {
		maxRetries = 3
	}

	respectRetryAfter := settings.ShouldRespectRetryAfter(true)

	var mediaClient *resty.Client
	if hasDownloadProxy(settings, downloadProxy) {
		mediaClient = httpclient.NewImageClient(settings, globalProxy, downloadProxy...)
	}

	s := &scraper{
		BaseScraper:       scraperutil.NewBaseScraper("R18Dev", "", settings, result),
		mediaClient:       mediaClient,
		language:          language,
		maxRetries:        maxRetries,
		respectRetryAfter: respectRetryAfter,
		dumpLookup:        dumpLookup,
	}

	if settings.RateLimit > 0 {
		logging.Infof("R18Dev: Rate limiting enabled with %v delay between requests", time.Duration(settings.RateLimit)*time.Millisecond)
	}

	return s
}

func (s *scraper) Name() string { return "r18dev" }

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.Settings, "r18.dev")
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
	return s.Client
}

func (s *scraper) CanHandleURL(rawURL string) bool {
	return scraperutil.URLMatchesHost(rawURL, "r18.dev", "r18.com")
}

func (s *scraper) ExtractIDFromURL(urlStr string) (string, error) {
	matches := r18IDRegex.FindStringSubmatch(urlStr)
	if len(matches) > 2 {
		return matches[2], nil
	}

	return "", fmt.Errorf("failed to extract ID from R18.dev URL")
}

func (s *scraper) ScrapeURL(ctx context.Context, urlStr string) (*models.ScraperResult, error) {
	if !s.CanHandleURL(urlStr) {
		return nil, models.NewScraperNotFoundError("R18.dev", "URL not handled by R18.dev scraper")
	}

	if !s.Enabled {
		return nil, fmt.Errorf("R18.dev scraper is disabled")
	}

	id, err := s.ExtractIDFromURL(urlStr)
	if err != nil {
		return nil, fmt.Errorf("failed to extract ID from URL: %w", err)
	}

	logging.Debugf("R18.dev ScrapeURL: Extracted ID %s from URL %s", id, scraperutil.RedactSourceURL(urlStr))

	data, _, err := s.fetchCombinedJSON(ctx, urlStr)
	if err != nil {
		return nil, err
	}

	id = remasterid.StripRentalSuffix(id)
	marker, _ := classifyRemaster(id)
	rawContentIDURL := marker != "" && remasterid.IsCompactOrChannelCID(id)
	if rawContentIDURL && !remasterid.RawCIDEqual(data.ContentID, id) {
		return nil, models.NewScraperNotFoundError("R18.dev", "response content ID does not match the requested URL")
	}
	res, err := s.parseResponse(ctx, data, urlStr)
	if err == nil {
		res, err = guardRemasterResultWithIdentity(id, res, rawContentIDURL || remasterid.IsRawCIDShape(id))
	}
	return res, err
}

func (s *scraper) GetURL(ctx context.Context, id string) (string, error) {
	normalized := normalizeID(id)
	return fmt.Sprintf(apiURL, normalized), nil
}

const maxRateLimitWait = 60 * time.Second

func (s *scraper) computeRateLimitWait(attempt int, retryAfter string) time.Duration {
	base := s.retryBackoffBase
	if base <= 0 {
		base = time.Second
	}
	shift := min(attempt, 10)
	backoffTime := time.Duration(1<<uint(shift)) * base
	waitTime := backoffTime

	if s.respectRetryAfter && retryAfter != "" {
		if seconds, parseErr := strconv.Atoi(retryAfter); parseErr == nil && seconds > 0 {
			retryAfterTime := time.Duration(min(seconds, int(maxRateLimitWait/time.Second))) * time.Second
			waitTime = max(retryAfterTime, backoffTime)
		}
	}

	return min(waitTime, maxRateLimitWait)
}

func isRetryExhaustedRateLimit(err error) bool {
	se, ok := models.AsScraperError(err)
	return ok && (se.StatusCode == http.StatusTooManyRequests || se.StatusCode == http.StatusServiceUnavailable)
}

func (s *scraper) doRequestWithRetryCtx(ctx context.Context, url string) (*resty.Response, error) {
	var resp *resty.Response
	var err error

	for attempt := 0; attempt <= s.maxRetries; attempt++ {
		if err := s.RateLimiter.Wait(ctx); err != nil {
			return nil, err
		}

		resp, err = s.Client.R().
			SetContext(ctx).
			SetHeader("Accept-Encoding", "").
			Get(url)

		if resp != nil && (resp.StatusCode() == 429 || resp.StatusCode() == 503) {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			retryAfter := resp.Header().Get("Retry-After")
			waitTime := s.computeRateLimitWait(attempt, retryAfter)
			s.RateLimiter.Cooldown(waitTime, min(waitTime, 500*time.Millisecond))

			if attempt < s.maxRetries {
				logging.Warnf("R18: Rate limited (%d), retrying in %v (attempt %d/%d)", resp.StatusCode(), waitTime, attempt+1, s.maxRetries)
				continue
			}

			return nil, models.NewScraperStatusError("R18", resp.StatusCode(), fmt.Sprintf("rate limited after %d retries", s.maxRetries))
		}

		break
	}

	return resp, err
}

type r18ContentIDResolver struct {
	scraper *scraper
}

func (r *r18ContentIDResolver) ResolveURL(ctx context.Context, id string) (string, bool) {
	resolved, ok, _ := r.resolveURLWithErr(ctx, id)
	return resolved, ok
}

func (r *r18ContentIDResolver) resolveURLWithErr(ctx context.Context, id string) (string, bool, error) {
	s := r.scraper

	idVariations := []string{
		normalizeIDWithoutStripping(id),
		normalizeID(id),
	}
	foldedMarker, markerSeries := classifyRemaster(id)
	if foldedMarker != "" {
		idVariations = append(idVariations, remasterDisplaySpellings(id)...)
	}

	seen := make(map[string]bool)
	uniqueVariations := []string{}
	for _, variation := range idVariations {
		if !seen[variation] {
			seen[variation] = true
			uniqueVariations = append(uniqueVariations, variation)
		}
	}

	var fuzzyContentIDURL string
	for _, idVariation := range uniqueVariations {
		if err := ctx.Err(); err != nil {
			logging.Debugf("R18: Context cancelled during dvd_id lookup for %s", id)
			return "", false, err
		}
		dvdIDURL := fmt.Sprintf("%s/videos/vod/movies/detail/-/dvd_id=%s/json", baseURL, idVariation)
		logging.Debugf("R18: Trying dvd_id lookup: %s (%s)", idVariation, dvdIDURL)

		resp, err := s.doRequestWithRetryCtx(ctx, dvdIDURL)
		if err != nil {
			logging.Debugf("R18: Failed to lookup with %s: %v", idVariation, err)
			return "", false, err
		}

		if resp.StatusCode() == 200 {
			contentType := resp.Header().Get("Content-Type")
			if !strings.Contains(contentType, "text/html") {
				var lookupData contentIDLookupResponse
				if err := json.Unmarshal(resp.Body(), &lookupData); err == nil && lookupData.ContentID != "" {
					if foldedMarker != "" && !cidMatchesRemasterEvidence(lookupData.ContentID, id, foldedMarker, markerSeries, lookupData.DVDID) {
						continue
					}
					returnedDVDID := normalizeDVDID(lookupData.DVDID)
					if foldedMarker != "" && lookupData.DVDID != "" && remasterid.DisplayIDsMatch(lookupData.DVDID, id) {
						contentID := lookupData.ContentID
						logging.Debugf("R18: ✓ Resolved marker query %s (display %s) to content-id: %s", id, lookupData.DVDID, contentID)
						return fmt.Sprintf("%s/videos/vod/movies/detail/-/combined=%s/json", baseURL, contentID), true, nil
					}
					if returnedDVDID == idVariation {
						if foldedMarker != "" && lookupData.DVDID != "" && !remasterid.DisplayIDsMatch(lookupData.DVDID, id) {
							continue
						}
						contentID := lookupData.ContentID
						logging.Debugf("R18: ✓ Resolved %s (tried: %s) to content-id: %s", id, idVariation, contentID)
						return fmt.Sprintf("%s/videos/vod/movies/detail/-/combined=%s/json", baseURL, contentID), true, nil
					}
					if returnedDVDID == "" && fuzzyContentIDURL == "" {
						fuzzyOK := contentIDCoreMatch(lookupData.ContentID, idVariation)
						if foldedMarker != "" {
							fuzzyOK = cidMatchesRemasterFuzzyQuery(lookupData.ContentID, id, foldedMarker, markerSeries)
						}
						if fuzzyOK {
							fuzzyContentIDURL = fmt.Sprintf("%s/videos/vod/movies/detail/-/combined=%s/json", baseURL, lookupData.ContentID)
							logging.Debugf("R18: Recorded fuzzy content-id %s for %s (null dvd_id); deferring to variation lookup", lookupData.ContentID, idVariation)
						}
					}
				}
			}
		} else {
			logging.Debugf("R18: Content-ID lookup returned status %d for %s", resp.StatusCode(), idVariation)
			if isAbortableResolutionStatus(resp.StatusCode()) {
				return "", false, models.NewScraperStatusError("R18.dev", resp.StatusCode(), fmt.Sprintf("R18.dev returned status code %d", resp.StatusCode()))
			}
		}
	}

	contentIDURL, err := s.resolveByContentIDVariations(ctx, id)
	if err != nil {
		return "", false, err
	}
	if contentIDURL != "" {
		logging.Debugf("R18: Resolved via content-id variations: %s", contentIDURL)
		return contentIDURL, true, nil
	}

	if fuzzyContentIDURL != "" && ctx.Err() == nil {
		logging.Debugf("R18: Falling back to fuzzy dvd_id content-id: %s", fuzzyContentIDURL)
		return fuzzyContentIDURL, true, nil
	}

	return "", false, nil
}

func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if !s.Enabled {
		return nil, fmt.Errorf("R18.dev scraper is disabled")
	}

	id = remasterid.StripRentalSuffixPreserveCase(id)

	result, dumpCandidates := s.searchFromDump(ctx, id)
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("R18.dev search cancelled before HTTP fallback: %w", err)
	}
	if result != nil {
		rawIdentity := result.ContentID == id || remasterid.IsRawCIDShape(id)
		if guarded, err := guardRemasterResultWithIdentity(id, result, rawIdentity); err == nil {
			if s.preferDump(ctx, guarded) {
				return guarded, nil
			}
			if guarded.ContentID != "" {
				dumpCandidates = []models.DumpMatch{{ContentID: guarded.ContentID}}
			}
		}
	}
	for _, candidate := range dumpCandidates {
		if result == nil && !s.legacyDump {
			local, err := s.localCandidate(ctx, id, candidate)
			if err != nil || local != nil {
				return local, err
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		candidateURL := fmt.Sprintf(apiURL, url.PathEscape(candidate.ContentID))
		logging.Debugf("R18: Fetching dump-resolved candidate URL for %s: %s", id, candidateURL)
		if res, fetchErr := s.fetchAndParseCandidate(ctx, candidateURL, candidate.ContentID, id); fetchErr == nil && res != nil {
			return guardRemasterResult(id, res)
		} else if fetchErr != nil {
			logging.Debugf("R18: dump-resolved candidate %s failed for %s: %v", candidateURL, id, fetchErr)
			if isAbortableCandidateErr(ctx, fetchErr) {
				return nil, fetchErr
			}
		}
	}

	resolver := &r18ContentIDResolver{scraper: s}

	var finalURL string
	resolvedURL, ok, resolveErr := resolver.resolveURLWithErr(ctx, id)
	if resolveErr != nil {
		return nil, resolveErr
	}
	if ok {
		finalURL = resolvedURL
	} else {
		finalURL, _ = s.GetURL(ctx, id)
		logging.Debugf("R18: Using normalized ID URL (no content-id found): %s", finalURL)
	}

	res, err := s.fetchAndParseCombined(ctx, finalURL, id)
	if err != nil {
		return nil, err
	}
	if !ok && scraperutil.MovieIDsConflict(res.ID, id) {
		return nil, models.NewScraperNotFoundError("R18.dev", fmt.Sprintf("movie %s not found on R18.dev", id))
	}
	return guardRemasterResult(id, res)
}

func (s *scraper) fetchAndParseCandidate(ctx context.Context, url, wantContentID, queryID string) (*models.ScraperResult, error) {
	res, err := s.fetchAndParseCombined(ctx, url, queryID)
	if err != nil {
		return nil, err
	}
	if res == nil || res.ContentID == "" || res.ContentID != wantContentID {
		got := ""
		if res != nil {
			got = res.ContentID
		}
		return nil, fmt.Errorf("candidate %s mismatch: response content_id %q", wantContentID, got)
	}
	return res, nil
}

func (s *scraper) fetchCombinedJSON(ctx context.Context, url string) (*r18Response, []byte, error) {
	resp, err := s.doRequestWithRetryCtx(ctx, url)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to fetch data from R18.dev: %w", err)
	}

	if resp.StatusCode() != 200 {
		return nil, nil, models.NewScraperStatusError(
			"R18.dev",
			resp.StatusCode(),
			fmt.Sprintf("R18.dev returned status code %d", resp.StatusCode()),
		)
	}

	contentType := resp.Header().Get("Content-Type")
	if strings.Contains(contentType, "text/html") {
		return nil, nil, models.NewScraperNotFoundError("R18.dev", "movie not found on R18.dev (returned HTML)")
	}

	var data r18Response
	if err := json.Unmarshal(resp.Body(), &data); err != nil {
		bodyPreview := string(resp.Body())
		if len(bodyPreview) > 200 {
			bodyPreview = bodyPreview[:200]
		}
		return nil, nil, fmt.Errorf("failed to parse R18.dev response (preview: %s): %w", bodyPreview, err)
	}

	return &data, resp.Body(), nil
}

func (s *scraper) fetchAndParseCombined(ctx context.Context, url, queryID string) (*models.ScraperResult, error) {
	data, body, err := s.fetchCombinedJSON(ctx, url)
	if err != nil {
		return nil, err
	}

	if marker, series := classifyRemaster(queryID); marker != "" && !remasterid.IsRawCIDShape(queryID) && !markerVariationAccept(body, queryID, marker, series) {
		return nil, models.NewScraperNotFoundError("R18.dev", "response conflicts with the requested remaster identity")
	}

	return s.parseResponse(ctx, data, url)
}

func (s *scraper) parseResponse(ctx context.Context, data *r18Response, sourceURL string) (*models.ScraperResult, error) {
	movieID := resolveIDs(data)

	result := &models.ScraperResult{
		Source:    s.Name(),
		SourceURL: sourceURL,
		Language:  s.language,
		ID:        movieID,
		ContentID: data.ContentID,
		Runtime:   data.Runtime,
	}

	result.Translations = s.buildTranslations(data, movieID)
	resolveLocalizedStrings(s.language, data, result)
	result.ReleaseDate = parseReleaseDate(data.ReleaseDate)

	resolveActresses(data, result)
	resolveGenres(s.language, data, result)
	resolveMediaURLs(ctx, s, data, result)

	return result, nil
}

func resolveIDs(data *r18Response) string {
	return resolveMovieID(data.DVDID, data.ContentID)
}

func resolveMovieID(dvdID, contentID string) string {
	if dvdID != "" {
		return dvdID
	}
	if contentID == "" {
		return ""
	}
	tail, ok := remasterid.ParseTail(contentID)
	if !ok {
		return contentIDToID(contentID)
	}
	if _, unresolved := remasterid.UnprovenT28CIDNumber(contentID); tail.Marker == "ai" || unresolved {
		return ""
	}
	return remasterCIDDisplayID(tail.Series, tail.Number, tail.Suffix)
}

func remasterCIDDisplayID(series, number, ez string) string {
	if num, err := strconv.Atoi(number); err == nil {
		number = fmt.Sprintf("%03d", num)
	}
	return strings.ToUpper(series) + "-" + number + strings.ToUpper(ez) + "H"
}

func responseLocalizedFields(data *r18Response) localizedMovieFields {
	var directorEn, directorJa string
	if len(data.Directors) > 0 {
		directorEn, directorJa = resolveDirectorPair(data.Directors[0].NameRomaji, data.Directors[0].NameKanji)
	} else {
		directorEn, directorJa = resolveDirectorPair(data.DirectorEn, data.Director)
	}
	return localizedMovieFields{
		TitleEn:          data.TitleEn,
		TitleJa:          data.TitleJA,
		DescriptionEn:    data.DescriptionEn,
		DescriptionJa:    data.Description,
		DirectorEn:       directorEn,
		DirectorJa:       directorJa,
		MakerEn:          data.MakerNameEn,
		MakerJa:          data.MakerNameJa,
		MakerLegacy:      data.Maker.Name,
		LabelEn:          data.LabelNameEn,
		LabelJa:          data.LabelNameJa,
		LabelLegacy:      data.Label.Name,
		SeriesEn:         data.SeriesNameEn,
		SeriesJa:         data.SeriesNameJa,
		SeriesLegacyObj:  data.Series.Name,
		SeriesLegacyName: data.SeriesName,
	}
}

func resolveLocalizedStrings(language string, data *r18Response, result *models.ScraperResult) {
	applyLocalizedStrings(language, responseLocalizedFields(data), result)
}

func resolveActresses(data *r18Response, result *models.ScraperResult) {
	result.Actresses = make([]models.ActressInfo, 0, len(data.Actresses))
	for _, actress := range data.Actresses {
		result.Actresses = append(result.Actresses, buildActressInfo(actress.ID, actress.ImageURL, actress.NameRomaji, actress.NameKanji))
	}
}

func resolveGenres(language string, data *r18Response, result *models.ScraperResult) {
	result.Genres = make([]string, 0, len(data.Categories))
	for _, category := range data.Categories {
		if genreName := selectLocalizedGenre(language, category.NameEn, category.NameJa, category.Name); genreName != "" {
			result.Genres = append(result.Genres, genreName)
		}
	}
}

func resolveMediaURLs(ctx context.Context, s *scraper, data *r18Response, result *models.ScraperResult) {
	var coverImageURL string

	if data.JacketFullURL != "" {
		coverImageURL = strings.TrimSpace(data.JacketFullURL)
	} else if data.Images.JacketImage.Large2 != "" {
		coverImageURL = strings.TrimSpace(data.Images.JacketImage.Large2)
	} else if data.Images.JacketImage.Large != "" {
		coverImageURL = strings.TrimSpace(data.Images.JacketImage.Large)
	}

	if coverImageURL != "" {
		coverImageURL = imageutil.NormalizeDMMScreenshotURL(coverImageURL)
		coverImageURL = imageutil.UpgradeCoverResolution(coverImageURL)
		result.CoverURL = coverImageURL

		mediaClient := s.mediaHTTPClient()
		posterURL, shouldCrop := imageutil.GetOptimalPosterURL(coverImageURL, mediaClient.GetClient())
		result.ShouldCropPoster = shouldCrop
		if shouldCrop {
			result.PosterURL = coverImageURL
		} else {
			result.PosterURL = posterURL
		}

		if result.PosterURL == coverImageURL && data.ContentID != "" {
			if awsURL := s.resolveAwsimgsrcPoster(ctx, data.ContentID, mediaClient.GetClient()); awsURL != "" {
				result.PosterURL = awsURL
				result.ShouldCropPoster = false
			}
		}
	}

	if len(data.Gallery) > 0 {
		result.ScreenshotURL = make([]string, 0, len(data.Gallery))
		for _, item := range data.Gallery {
			if item.ImageFull != "" {
				result.ScreenshotURL = append(result.ScreenshotURL, imageutil.NormalizeDMMScreenshotURL(item.ImageFull))
			}
		}
	} else if len(data.Images.SampleImages) > 0 {
		result.ScreenshotURL = make([]string, 0, len(data.Images.SampleImages))
		for _, url := range data.Images.SampleImages {
			result.ScreenshotURL = append(result.ScreenshotURL, imageutil.NormalizeDMMScreenshotURL(url))
		}
	}

	if len(result.ScreenshotURL) > 0 {
		cfg := placeholder.ConfigFromSettings(&s.Settings, placeholder.DefaultDMMPlaceholderHashes)
		if cfg.Enabled {
			filtered, count := placeholder.FilterURLs(ctx, s.mediaHTTPClient(), result.ScreenshotURL, cfg)
			if count > 0 {
				logging.Debugf("r18dev: Filtered %d placeholder screenshots", count)
				result.ScreenshotURL = filtered
			}
		}
	}

	if len(result.ScreenshotURL) == 0 && result.CoverURL != "" && !placeholder.ShouldSkipFilter(ctx) {
		if discovered := imageutil.DiscoverScreenshotsCtx(ctx, result.CoverURL, s.mediaHTTPClient().GetClient()); len(discovered) > 0 {
			logging.Debugf("r18dev: Discovered %d screenshots via cover URL probing for %s", len(discovered), result.ID)
			result.ScreenshotURL = discovered
		}
	}

	if result.CoverURL != "" {
		upgradedCover := imageutil.UpgradeDMMCoverCDN(result.CoverURL)
		if result.PosterURL == result.CoverURL {
			result.PosterURL = upgradedCover
		}
		result.CoverURL = upgradedCover
	}

	if data.SampleURL != "" {
		result.TrailerURL = data.SampleURL
	} else if data.Sample.High != "" {
		result.TrailerURL = data.Sample.High
	} else if data.Sample.Low != "" {
		result.TrailerURL = data.Sample.Low
	}
}

func normalizeIDWithoutStripping(id string) string {
	id = strings.ToLower(id)
	id = strings.ReplaceAll(id, "-", "")

	id = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, id)

	return id
}

func normalizeID(id string) string {
	id = stripDMMPrefix(id)

	id = strings.ToLower(id)
	id = strings.ReplaceAll(id, "-", "")

	id = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, id)

	return id
}

func contentIDCoreMatch(contentID, expectedDVDID string) bool {
	if contentID == "" {
		return false
	}
	stripped := strings.ToLower(stripDMMPrefix(contentID))

	var cSeries, cNumStr string
	if um := underscorePrefixRegex.FindStringSubmatch(stripped); len(um) == 6 {
		cSeries = um[3]
		cNumStr = um[4]
	} else if sm := contentIDFullRegex.FindStringSubmatch(stripped); len(sm) >= 4 {
		cSeries = sm[2]
		cNumStr = sm[3]
	} else {
		return false
	}

	series, number := r18devdump.SplitSeriesAndNumber(expectedDVDID)
	if series == "" || cSeries != series {
		return false
	}
	cNum, err1 := strconv.Atoi(cNumStr)
	eNum, err2 := strconv.Atoi(number)
	if err1 != nil || err2 != nil {
		return cNumStr == number
	}
	return cNum == eNum
}

type contentIDLookupResponse struct {
	ContentID string `json:"content_id"`
	DVDID     string `json:"dvd_id"`
}

func normalizeDVDID(dvdID string) string {
	return strings.ToLower(strings.ReplaceAll(dvdID, "-", ""))
}

func variationCoreMatches(body []byte, normalizedQuery string) bool {
	var data contentIDLookupResponse
	if err := json.Unmarshal(body, &data); err != nil {
		return false
	}
	if data.DVDID != "" {
		if normalizeDVDID(data.DVDID) == normalizedQuery {
			return true
		}
	}
	return (data.ContentID != "" && r18devdump.ContentIDsEqualFold(data.ContentID, normalizedQuery)) ||
		contentIDCoreMatch(data.ContentID, normalizedQuery)
}

func stripDMMPrefix(id string) string {
	matches := dmmPrefixRegex.FindStringSubmatch(id)

	if len(matches) == 3 {
		logging.Debugf("R18: Stripped DMM prefix '%s' from ID '%s' -> '%s'", matches[1], id, matches[2])
		return matches[2]
	}

	return id
}

func isAbortableResolutionStatus(status int) bool {
	return status == http.StatusForbidden ||
		status == http.StatusUnavailableForLegalReasons ||
		status == http.StatusTooManyRequests ||
		status >= http.StatusInternalServerError
}

func isAbortableCandidateErr(ctx context.Context, err error) bool {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if isRetryExhaustedRateLimit(err) {
		return true
	}
	if se, ok := models.AsScraperError(err); ok {
		return se.Kind != models.ScraperErrorKindNotFound
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var urlErr *url.Error
	return errors.As(err, &urlErr)
}

func (s *scraper) resolveByContentIDVariations(ctx context.Context, id string) (string, error) {
	foldedMarker, markerSeries := classifyRemaster(id)
	variations := r18devdump.ContentIDCandidates(id)
	if foldedMarker != "" {
		variations = remasterContentIDCandidates(id)
	}
	if len(variations) == 0 {
		return "", nil
	}

	normalizedDVDID := normalizeIDWithoutStripping(id)

	logging.Debugf("R18: dvd_id lookup failed, trying %d content-id variation(s) for %s", len(variations), id)

	notFound, failed, invalid := 0, 0, 0
	for _, variation := range variations {
		if err := ctx.Err(); err != nil {
			logging.Debugf("R18: Context cancelled during content-id variation lookup for %s", id)
			return "", err
		}
		u := fmt.Sprintf("%s/videos/vod/movies/detail/-/combined=%s/json", baseURL, variation)
		logging.Debugf("R18: Trying content-id variation: %s (%s)", variation, u)

		resp, err := s.doRequestWithRetryCtx(ctx, u)
		if err != nil {
			logging.Debugf("R18: Failed content-id variation %s: %v", variation, err)
			return "", err
		}

		if resp.StatusCode() == 200 {
			contentType := resp.Header().Get("Content-Type")
			if !strings.Contains(contentType, "text/html") {
				matched := variationCoreMatches(resp.Body(), normalizedDVDID)
				if foldedMarker != "" {
					matched = responseContentIDMatchesVariation(resp.Body(), variation) &&
						markerVariationAccept(resp.Body(), id, foldedMarker, markerSeries)
				}
				if matched {
					logging.Debugf("R18: ✓ Content-id variation %s resolved for %s", variation, id)
					return u, nil
				}
				logging.Debugf("R18: Content-id variation %s returned 200 but did not core-match %s; skipping", variation, normalizedDVDID)
			} else {
				logging.Debugf("R18: Content-id variation %s returned HTML 200; skipping", variation)
			}
			invalid++
			continue
		}
		if isAbortableResolutionStatus(resp.StatusCode()) {
			return "", models.NewScraperStatusError("R18.dev", resp.StatusCode(), fmt.Sprintf("R18.dev returned status code %d", resp.StatusCode()))
		}
		if resp.StatusCode() == 404 {
			notFound++
		} else {
			failed++
		}
		logging.Debugf("R18: Content-id variation %s returned status %d", variation, resp.StatusCode())
	}

	logging.Debugf("R18: No content-id variation matched for %s (%d not-found, %d invalid response, %d request/status failures)",
		id, notFound, invalid, failed)

	return "", nil
}

func (s *scraper) resolveAwsimgsrcPoster(ctx context.Context, contentID string, client *http.Client) string {
	series, numStr := r18devdump.SplitSeriesAndNumber(contentIDToID(contentID))
	if series == "" || numStr == "" {
		return ""
	}

	series = strings.ToLower(series)
	num, err := strconv.Atoi(numStr)
	if err != nil {
		return ""
	}

	padded3 := fmt.Sprintf("%03d", num)

	var prefixes []string
	if lookup, ok := r18devdump.ContentIDPrefixLookup[series]; ok {
		prefixes = lookup
	} else {
		prefixes = []string{"", "1"}
	}

	for _, prefix := range prefixes {
		if ctx.Err() != nil {
			return ""
		}
		id := prefix + series + padded3
		u := fmt.Sprintf("https://awsimgsrc.dmm.com/dig/mono/movie/%s/%sps.jpg", id, id)

		width, height, imgErr := imageutil.GetImageDimensions(u, client)
		if imgErr != nil {
			continue
		}

		if width >= imageutil.MinPosterWidth && height >= imageutil.MinPosterHeight {
			logging.Debugf("R18: Resolved awsimgsrc poster for %s: %s (%dx%d)", contentID, u, width, height)
			return u
		}
	}

	return ""
}

func contentIDToID(contentID string) string {
	lowered := strings.ToLower(contentID)

	if underscoreMatches := underscorePrefixRegex.FindStringSubmatch(lowered); len(underscoreMatches) == 6 {
		prefix := strings.ToUpper(underscoreMatches[3])
		number := underscoreMatches[4]
		suffix := strings.ToUpper(underscoreMatches[5])

		numberInt, err := strconv.Atoi(number)
		if err == nil {
			number = fmt.Sprintf("%03d", numberInt)
		}

		return prefix + "-" + number + suffix
	}

	matches := contentIDFullRegex.FindStringSubmatch(lowered)

	if len(matches) > 3 {
		prefix := strings.ToUpper(matches[2])
		number := matches[3]
		suffix := ""
		if len(matches) > 4 {
			suffix = strings.ToUpper(matches[4])
		}

		numberInt, err := strconv.Atoi(number)
		if err == nil {
			number = fmt.Sprintf("%03d", numberInt)
		}

		return prefix + "-" + number + suffix
	}

	return strings.ToUpper(contentID)
}

func getPreferredString(preferred, fallback string) string {
	if preferred != "" {
		return preferred
	}
	return fallback
}

func selectLocalizedString(language, englishValue, japaneseValue string) string {
	if language == "ja" {
		return getPreferredString(japaneseValue, englishValue)
	}
	return getPreferredString(englishValue, japaneseValue)
}

type r18Response struct {
	DVDID         string `json:"dvd_id"`
	ContentID     string `json:"content_id"`
	TitleJA       string `json:"title_ja"`
	TitleEn       string `json:"title_en"`
	Description   string `json:"description"`
	DescriptionEn string `json:"description_en"`
	ReleaseDate   string `json:"release_date"`
	Runtime       int    `json:"runtime_mins"`

	JacketFullURL  string `json:"jacket_full_url"`
	JacketThumbURL string `json:"jacket_thumb_url"`

	Gallery []struct {
		ImageFull  string `json:"image_full"`
		ImageThumb string `json:"image_thumb"`
	} `json:"gallery"`

	SampleURL string `json:"sample_url"`

	Director   string `json:"director"`
	DirectorEn string `json:"director_en"`
	Directors  []struct {
		ID         int    `json:"id"`
		NameKana   string `json:"name_kana"`
		NameKanji  string `json:"name_kanji"`
		NameRomaji string `json:"name_romaji"`
	} `json:"directors"`

	Maker struct {
		Name string `json:"name"`
	} `json:"maker"`
	MakerNameEn string `json:"maker_name_en"`
	MakerNameJa string `json:"maker_name_ja"`

	Label struct {
		Name string `json:"name"`
	} `json:"label"`
	LabelNameEn string `json:"label_name_en"`
	LabelNameJa string `json:"label_name_ja"`

	Series struct {
		Name string `json:"name"`
	} `json:"series"`
	SeriesName   string `json:"series_name"`
	SeriesNameEn string `json:"series_name_en"`
	SeriesNameJa string `json:"series_name_ja"`

	Categories []struct {
		ID                         int    `json:"id"`
		Name                       string `json:"name"`
		NameEn                     string `json:"name_en"`
		NameJa                     string `json:"name_ja"`
		NameEnIsMachineTranslation bool   `json:"name_en_is_machine_translation"`
	} `json:"categories"`

	Actresses []struct {
		ID         int    `json:"id"`
		ImageURL   string `json:"image_url"`
		NameKana   string `json:"name_kana"`
		NameKanji  string `json:"name_kanji"`
		NameRomaji string `json:"name_romaji"`
	} `json:"actresses"`

	Images struct {
		JacketImage struct {
			Large  string `json:"large"`
			Large2 string `json:"large2"`
		} `json:"jacket_image"`
		SampleImages []string `json:"sample_images"`
	} `json:"images"`

	Sample struct {
		High string `json:"high"`
		Low  string `json:"low"`
	} `json:"sample"`
}

func (s *scraper) buildTranslations(data *r18Response, _ string) []models.MovieTranslation {
	return buildLocalizedTranslations(s.Name(), responseLocalizedFields(data))
}
