package javstash

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

const (
	defaultBaseURL = "https://javstash.org/graphql"
)

// scraper implements the JAVStash scraper.
type scraper struct {
	client      *resty.Client
	enabled     bool
	apiKey      string
	baseURL     string
	language    string
	rateLimiter *ratelimit.Limiter
	settings    models.ScraperSettings
}

type searchSceneRequest struct {
	Query     string           `json:"query"`
	Variables searchSceneInput `json:"variables"`
}

type searchSceneInput struct {
	Limit int    `json:"limit"`
	Term  string `json:"term"`
}

type graphQLResponse struct {
	Data struct {
		SearchScene []scene `json:"searchScene"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors,omitempty"`
}

type scene struct {
	ID          string      `json:"id"`
	Code        string      `json:"code"`
	Title       string      `json:"title"`
	ReleaseDate string      `json:"release_date"`
	Duration    int         `json:"duration"`
	Director    string      `json:"director"`
	Details     string      `json:"details"`
	Studio      *studio     `json:"studio"`
	Performers  []performer `json:"performers"`
	Tags        []tag       `json:"tags"`
	Images      []image     `json:"images"`
	URLs        []urlEntry  `json:"urls"`
}

type studio struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type performer struct {
	Performer struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"performer"`
}

type tag struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type image struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

type urlEntry struct {
	URL string `json:"url"`
}

// newScraper creates a new JAVStash scraper.
func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig) *scraper {
	apiKey := strings.TrimSpace(settings.APIKey)

	baseURL := strings.TrimSpace(settings.BaseURL)
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	baseURL = strings.TrimSuffix(baseURL, "/")

	result := httpclient.InitScraperClient(settings, globalProxy, globalFlareSolverr,
		httpclient.WithHeaders(httpclient.JSONAPIHeaders()),
		httpclient.WithHeaders(httpclient.UserAgentHeader(settings.UserAgent)),
	)
	client := result.Client

	lang := scraperutil.NormalizeLanguage(settings.Language)

	s := &scraper{
		client:      client,
		enabled:     settings.Enabled,
		apiKey:      apiKey,
		baseURL:     baseURL,
		language:    lang,
		rateLimiter: ratelimit.NewLimiter(time.Duration(settings.RateLimit) * time.Millisecond),
		settings:    *settings,
	}

	if settings.RateLimit > 0 {
		logging.Infof("JAVStash: Rate limiting enabled with %dms delay between requests", settings.RateLimit)
	}

	return s
}

func (s *scraper) Name() string {
	return "javstash"
}

func (s *scraper) IsEnabled() bool {
	return s.enabled
}

func (s *scraper) Config() *models.ScraperSettings {
	cloned := s.settings.Clone()
	return &cloned
}

func (s *scraper) Close() error {
	return nil
}

func (s *scraper) CanHandleURL(rawURL string) bool {
	return scraperutil.URLMatchesHost(rawURL, "javstash.org")
}

func (s *scraper) ExtractIDFromURL(urlStr string) (string, error) {
	u, err := url.Parse(urlStr)
	if err != nil {
		return "", fmt.Errorf("failed to parse URL: %w", err)
	}
	path := strings.Trim(u.Path, "/")
	parts := strings.Split(path, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] != "" && len(parts[i]) > 3 {
			return parts[i], nil
		}
	}
	return "", fmt.Errorf("failed to extract ID from JAVStash URL")
}

func (s *scraper) ScrapeURL(ctx context.Context, rawURL string) (*models.ScraperResult, error) {
	return nil, models.NewScraperNotFoundError("JAVStash", "JAVStash is a GraphQL-based API and does not support direct URL scraping. Use ID-based search instead.")
}

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return nil, nil, false
}

func (s *scraper) GetURL(_ context.Context, id string) (string, error) {
	if strings.TrimSpace(id) == "" {
		return "", fmt.Errorf("javstash: id cannot be empty or whitespace")
	}
	return fmt.Sprintf("%s/scenes/%s", strings.TrimSuffix(s.baseURL, "/graphql"), id), nil
}

func (s *scraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	if strings.TrimSpace(id) == "" {
		return nil, fmt.Errorf("javstash: id cannot be empty or whitespace")
	}
	if s.apiKey == "" {
		return nil, fmt.Errorf("javstash: api_key is required (set in config or JAVSTASH_API_KEY env var)")
	}

	if err := s.rateLimiter.Wait(ctx); err != nil {
		return nil, fmt.Errorf("javstash: rate limit wait failed: %w", err)
	}

	searchTerm := strings.TrimSpace(id)

	query := `query searchScene($term: String!, $limit: Int) {
		searchScene(term: $term, limit: $limit) {
			id
			code
			title
			release_date
			duration
			director
			details
			studio { id name }
			performers { performer { id name } }
			tags { id name }
			images { id url }
			urls { url }
		}
	}`

	req := searchSceneRequest{
		Query:     query,
		Variables: searchSceneInput{Limit: 5, Term: searchTerm},
	}

	resp, err := s.client.R().
		SetContext(ctx).
		SetHeader("Content-Type", "application/json").
		SetHeader("ApiKey", s.apiKey).
		SetBody(req).
		Post(s.baseURL)

	if err != nil {
		return nil, fmt.Errorf("javstash: request failed: %w", err)
	}

	if resp.StatusCode() == http.StatusUnauthorized {
		return nil, models.NewScraperStatusError("JAVStash", http.StatusUnauthorized, "invalid API key")
	}

	if resp.StatusCode() != http.StatusOK {
		return nil, models.NewScraperStatusError("JAVStash", resp.StatusCode(),
			fmt.Sprintf("JAVStash returned status %d", resp.StatusCode()))
	}

	var graphQLResp graphQLResponse
	if err := json.Unmarshal(resp.Body(), &graphQLResp); err != nil {
		return nil, fmt.Errorf("javstash: failed to parse response: %w", err)
	}

	if len(graphQLResp.Errors) > 0 {
		if strings.Contains(graphQLResp.Errors[0].Message, "Not authorized") {
			return nil, models.NewScraperStatusError("JAVStash", http.StatusUnauthorized, "API key not authorized for search")
		}
		return nil, fmt.Errorf("javstash: GraphQL error: %s", graphQLResp.Errors[0].Message)
	}

	if len(graphQLResp.Data.SearchScene) == 0 {
		return nil, models.NewScraperNotFoundError("JAVStash", fmt.Sprintf("no results for %s", id))
	}

	matched := selectMatchingScene(graphQLResp.Data.SearchScene, searchTerm)
	if matched == nil {
		return nil, models.NewScraperNotFoundError("JAVStash", fmt.Sprintf("no matching results for %s", id))
	}

	return s.parseScene(matched, searchTerm)
}

func selectMatchingScene(scenes []scene, searchTerm string) *scene {
	var best *scene
	bestGrade := scraperutil.MovieIDUnknown
	for i := range scenes {
		grade := scraperutil.MatchMovieID(scenes[i].Code, searchTerm)
		if grade >= scraperutil.MovieIDPrefixMissing && grade > bestGrade {
			bestGrade = grade
			best = &scenes[i]
		}
	}
	return best
}

func (s *scraper) parseScene(scene *scene, searchID string) (*models.ScraperResult, error) {
	// Page-first ID extraction: scene.Code is the API's canonical product code.
	// searchID is only a fallback when scene.Code is empty.
	movieID := scene.Code
	if movieID == "" {
		movieID = searchID
	}

	result := &models.ScraperResult{
		Source:      s.Name(),
		SourceURL:   fmt.Sprintf("%s/scenes/%s", strings.TrimSuffix(s.baseURL, "/graphql"), scene.ID),
		Language:    s.language,
		ID:          movieID,
		ContentID:   movieID,
		Title:       scraperutil.CleanString(scene.Title),
		Description: scraperutil.CleanString(scene.Details),
		Runtime:     scene.Duration / 60,
		Director:    scraperutil.CleanString(scene.Director),
	}

	// Fallback to searchID when scene.Code is absent (both ID and ContentID).
	if result.ID == "" {
		result.ID = searchID
		result.ContentID = searchID
	}

	if scene.ReleaseDate != "" {
		t, err := time.Parse("2006-01-02", scene.ReleaseDate)
		if err == nil {
			result.ReleaseDate = &t
		}
	}

	if scene.Studio != nil {
		result.Maker = scraperutil.CleanString(scene.Studio.Name)
	}

	result.Actresses = make([]models.ActressInfo, 0, len(scene.Performers))
	for _, p := range scene.Performers {
		result.Actresses = append(result.Actresses, models.ActressInfo{
			JapaneseName: scraperutil.CleanString(p.Performer.Name),
		})
	}

	result.Genres = make([]string, 0, len(scene.Tags))
	for _, tag := range scene.Tags {
		result.Genres = append(result.Genres, scraperutil.CleanString(tag.Name))
	}

	if len(scene.Images) > 0 {
		for _, img := range scene.Images {
			if strings.Contains(strings.ToLower(img.URL), "poster") ||
				strings.Contains(strings.ToLower(img.URL), "cover") {
				result.PosterURL = img.URL
				result.CoverURL = img.URL
				break
			}
		}
		if result.PosterURL == "" && len(scene.Images) > 0 {
			result.PosterURL = scene.Images[0].URL
			result.CoverURL = scene.Images[0].URL
		}
		if result.PosterURL != "" && result.PosterURL == result.CoverURL {
			result.ShouldCropPoster = true
		}
	}

	if len(scene.URLs) > 0 {
		for _, u := range scene.URLs {
			if strings.Contains(u.URL, "dmm.co.jp") && strings.Contains(u.URL, "cid=") {
				if extractDMMContentID(u.URL) != "" {
					// SourceURL points to the DMM detail page (provenance);
					// ContentID is NOT overwritten — it stays == result.ID (Decision 4).
					result.SourceURL = u.URL
					break
				}
			}
		}
	}

	return result, nil
}

func extractDMMContentID(url string) string {
	idx := strings.Index(url, "cid=")
	if idx == -1 {
		return ""
	}
	start := idx + 4
	end := strings.IndexAny(url[start:], "/&?")
	if end == -1 {
		return url[start:]
	}
	return url[start : start+end]
}
