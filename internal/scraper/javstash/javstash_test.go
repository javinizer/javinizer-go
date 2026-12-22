package javstash

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/aggregator"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func NewTestClient(server *httptest.Server) *resty.Client {
	client := resty.New()
	client.SetTimeout(30 * time.Second)
	transport := &http.Transport{}
	transport.Proxy = http.ProxyURL(nil)
	client.SetTransport(transport)
	client.SetBaseURL(server.URL)
	return client
}

func TestValidateScraperSettings(t *testing.T) {
	tests := []struct {
		name    string
		cfg     *models.ScraperSettings
		wantErr bool
		errMsg  string
	}{
		{
			name:    "disabled",
			cfg:     &models.ScraperSettings{Enabled: false},
			wantErr: false,
		},
		{
			name:    "enabled without api key",
			cfg:     &models.ScraperSettings{Enabled: true, Timeout: 30},
			wantErr: true,
			errMsg:  "api_key is required",
		},
		{
			name:    "enabled with api key",
			cfg:     &models.ScraperSettings{Enabled: true, APIKey: "test-key", Timeout: 30},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateScraperSettings(tt.cfg)
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestScraper_Search_MissingAPIKey(t *testing.T) {
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Enabled:     true,
			RateLimiter: ratelimit.NewLimiter(0),
		},
		apiKey: "",
	}
	_, err := s.Search(context.Background(), "IPX-535")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "api_key is required")
}

func TestScraper_Search_EmptyID(t *testing.T) {
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Enabled:     true,
			RateLimiter: ratelimit.NewLimiter(0),
		},
		apiKey: "test-key",
	}
	_, err := s.Search(context.Background(), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "id cannot be empty")

	_, err = s.Search(context.Background(), "   ")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "id cannot be empty")
}

func TestScraper_Search_Success(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "test-api-key", r.Header.Get("ApiKey"))
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{
			"data": {
				"searchScene": [{
					"id": "abc123",
					"code": "IPX-535",
					"title": "Test Movie Title",
					"release_date": "2023-01-15",
					"duration": 120,
					"director": "Test Director",
					"details": "Test description",
					"studio": {"id": "s1", "name": "Test studio"},
					"performers": [{"performer": {"id": "p1", "name": "Actress Name"}}],
					"tags": [{"id": "t1", "name": "Tag1"}, {"id": "t2", "name": "Tag2"}],
					"images": [{"id": "i1", "url": "https://example.com/image.jpg"}],
					"urls": [
						{"url": "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ipx00535/"},
						{"url": "https://javstash.org/scenes/abc123"}
					]
				}]
			}
		}`))
	}))
	defer server.Close()

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Enabled:     true,
			BaseURL:     server.URL,
			Client:      NewTestClient(server),
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{},
		},
		apiKey: "test-api-key",
	}

	result, err := s.Search(context.Background(), "IPX-535")
	require.NoError(t, err)
	assert.Equal(t, "javstash", result.Source)
	assert.Equal(t, "Test Movie Title", result.Title)
	assert.Equal(t, 2, result.Runtime)
	assert.Equal(t, "Test Director", result.Director)
	assert.Equal(t, "Test description", result.Description)
	assert.Equal(t, "Test studio", result.Maker)
	// ID and ContentID are now scene.Code (page-first), not the DMM content-id.
	assert.Equal(t, "IPX-535", result.ID)
	assert.Equal(t, "IPX-535", result.ContentID, "ContentID should equal scene.Code, not DMM content-id")
	assert.Equal(t, "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ipx00535/", result.SourceURL)
	assert.Len(t, result.Actresses, 1)
	assert.Equal(t, "Actress Name", result.Actresses[0].JapaneseName)
	assert.Len(t, result.Genres, 2)
	assert.Equal(t, "Tag1", result.Genres[0])
	assert.Equal(t, "Tag2", result.Genres[1])
	assert.True(t, result.ShouldCropPoster, "cover reused as poster must flag for cropping")
}

func TestExtractDMMContentID(t *testing.T) {
	tests := []struct {
		name     string
		url      string
		expected string
	}{
		{
			name:     "DMM mono URL",
			url:      "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ipx00535/",
			expected: "ipx00535",
		},
		{
			name:     "DMM video URL with query",
			url:      "https://video.dmm.co.jp/av/content/?id=royd00191",
			expected: "",
		},
		{
			name:     "non-DMM URL",
			url:      "https://javstash.org/scenes/abc123",
			expected: "",
		},
		{
			name:     "DMM URL with trailing parameters",
			url:      "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ssis00123/&foo=bar",
			expected: "ssis00123",
		},
		{
			name:     "empty URL",
			url:      "",
			expected: "",
		},
		{
			name:     "DMM url without trailing slash",
			url:      "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=abw00102",
			expected: "abw00102",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractDMMContentID(tt.url)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestScraper_Search_NotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{
			"data": {
				"searchScene": []
			}
		}`))
	}))
	defer server.Close()

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Enabled:     true,
			BaseURL:     server.URL,
			Client:      NewTestClient(server),
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{},
		},
		apiKey: "test-api-key",
	}

	_, err := s.Search(context.Background(), "NOTFOUND-999")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no results")
}

func TestExtractIDFromURL(t *testing.T) {
	s := &scraper{BaseScraper: scraperutil.BaseScraper{BaseURL: "https://javstash.org/graphql", RateLimiter: ratelimit.NewLimiter(0)}}

	tests := []struct {
		name     string
		url      string
		expected string
		wantErr  bool
	}{
		{"standard path", "https://javstash.org/scenes/abc123", "abc123", false},
		{"with trailing slash", "https://javstash.org/scenes/abc123/", "abc123", false},
		{"nested path", "https://javstash.org/en/scenes/def456", "def456", false},
		{"empty path", "https://javstash.org/", "", true},
		{"short segment", "https://javstash.org/a", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.ExtractIDFromURL(tt.url)
			if tt.wantErr {
				assert.Error(t, err, "ExtractIDFromURL(%q) expected error, got nil", tt.url)
			} else {
				assert.NoError(t, err, "ExtractIDFromURL(%q) unexpected error: %v", tt.url, err)
				assert.Equal(t, tt.expected, got, "ExtractIDFromURL(%q) = %q, want %q", tt.url, got, tt.expected)
			}
		})
	}
}

func TestSearchAmbiguousSceneCodes(t *testing.T) {
	first := scene{ID: "a", Code: "259LUXU-1500", Title: "First"}
	second := scene{ID: "b", Code: "300LUXU-1500", Title: "Second"}
	exact := scene{ID: "c", Code: "LUXU-1500", Title: "Exact"}
	for _, tc := range []struct {
		name   string
		scenes []scene
		want   *scene
	}{
		{"conflicting prefixes", []scene{first, second}, nil},
		{"reversed prefixes", []scene{second, first}, nil},
		{"later exact match", []scene{first, second, exact}, &exact},
		{"one possible prefix", []scene{first}, &first},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var response graphQLResponse
			response.Data.SearchScene = tc.scenes
			body, err := json.Marshal(response)
			require.NoError(t, err)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			}))
			defer srv.Close()
			s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, Client: NewTestClient(srv), BaseURL: srv.URL + "/graphql", RateLimiter: ratelimit.NewLimiter(0)}, apiKey: "key"}
			got, err := s.Search(t.Context(), "LUXU-1500")
			if tc.want == nil {
				require.Nil(t, got)
				se, ok := models.AsScraperError(err)
				require.True(t, ok)
				require.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want.Code, got.ID)
			require.Equal(t, tc.want.Title, got.Title)
		})
	}
}

func TestSearch_PropagatesContextCancellation(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":{"searchScene":[]}}`))
	}))
	defer srv.Close()

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Enabled:     true,
			BaseURL:     srv.URL,
			Client:      NewTestClient(srv),
			RateLimiter: ratelimit.NewLimiter(0),
		},
		apiKey: "test-key",
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := s.Search(ctx, "IPX-123")
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, int32(0), hits.Load())
}

func TestScraper_Search_HTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `Internal Server Error`)
	}))
	defer server.Close()

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Enabled:     true,
			BaseURL:     server.URL,
			Client:      NewTestClient(server),
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{},
		},
		apiKey: "test-api-key",
	}

	_, err := s.Search(context.Background(), "IPX-535")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "status 500")
}

func TestScraper_Search_InvalidJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `this is not json`)
	}))
	defer server.Close()

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Enabled:     true,
			BaseURL:     server.URL,
			Client:      NewTestClient(server),
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{},
		},
		apiKey: "test-api-key",
	}

	_, err := s.Search(context.Background(), "IPX-535")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to parse response")
}

func TestScraper_Search_GraphQLError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"errors":[{"message":"Something went wrong"}]}`)
	}))
	defer server.Close()

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Enabled:     true,
			BaseURL:     server.URL,
			Client:      NewTestClient(server),
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{},
		},
		apiKey: "test-api-key",
	}

	_, err := s.Search(context.Background(), "IPX-535")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "GraphQL error")
}

func TestParseScene_EmptyCodeFallback(t *testing.T) {
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			BaseURL: "https://javstash.org/graphql",
		},
		language: "en",
	}

	// scene.Code is empty and searchID is also empty → ID and ContentID stay empty
	sc := &scene{
		ID:    "scene789",
		Code:  "",
		Title: "Empty Movie",
	}

	result, err := s.parseScene(sc, "")
	require.NoError(t, err)
	assert.Equal(t, "", result.ID, "ID should be empty when both scene.Code and searchID are empty")
	assert.Equal(t, "", result.ContentID, "ContentID should equal ID")
}

func TestParseScene_ImagesWithPosterKeyword(t *testing.T) {
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			BaseURL: "https://javstash.org/graphql",
		},
		language: "en",
	}

	sc := &scene{
		ID:    "scene789",
		Code:  "ABC-123",
		Title: "Movie",
		Images: []image{
			{ID: "i1", URL: "https://example.com/poster_image.jpg"},
			{ID: "i2", URL: "https://example.com/regular_image.jpg"},
		},
		URLs: nil,
	}

	result, err := s.parseScene(sc, "ABC-123")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/poster_image.jpg", result.PosterURL)
	assert.Equal(t, "https://example.com/poster_image.jpg", result.CoverURL)
}

// --- GetURL with whitespace-only ID ---

func TestScraper_ResolveDownloadProxyForHost(t *testing.T) {
	s := &scraper{BaseScraper: scraperutil.BaseScraper{RateLimiter: ratelimit.NewLimiter(0)}}
	_, _, ok := s.ResolveDownloadProxyForHost("any-host.com")
	assert.False(t, ok, "JAVStash should not claim any hosts")
}

// --- Search rate limit wait failure (context cancellation) ---
// This tests the rate limiter Wait path, which errors when context is cancelled

func TestScraper_Search_RateLimitContextCancelled(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	// Reserve the first slot so Search must wait rather than immediately fetch.
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Enabled:     true,
			BaseURL:     server.URL,
			Client:      NewTestClient(server),
			RateLimiter: ratelimit.NewLimiter(10 * time.Second),
			Settings:    models.ScraperSettings{},
		},
		apiKey: "test-key",
	}

	require.NoError(t, s.RateLimiter.Wait(context.Background()))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

	_, err := s.Search(ctx, "IPX-535")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Contains(t, err.Error(), "rate limit wait failed")
	assert.Zero(t, requests.Load(), "cancelled rate-limit wait must not issue HTTP")
}

// A rejected API key must surface as a blocked scrape, not as "movie not
// found", so the user fixes the key instead of chasing a missing movie.
func TestRejectedAPIKeyFailsScrapeAsBlocked(t *testing.T) {
	responses := map[string]func(http.ResponseWriter){
		"HTTP 401": func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusUnauthorized)
		},
		"GraphQL Not authorized": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"errors": [{"message": "Not authorized"}]}`))
		},
	}
	for name, respond := range responses {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { respond(w) }))
			defer server.Close()

			s := newScraper(&models.ScraperSettings{Enabled: true, APIKey: "wrong-key", BaseURL: server.URL}, nil, models.FlareSolverrConfig{})
			registry := scraperutil.NewScraperRegistry()
			registry.RegisterInstance(s)
			priority := []string{s.Name()}
			agg := aggregator.New(&aggregator.Config{Metadata: &aggregator.MetadataConfig{}, ScrapersPriority: priority}, nil, nil, nil)
			engine := scrape.New(registry, agg, nil, nil, &scrape.Config{ScrapersPriority: priority, QueryTimeout: 5 * time.Second}, nil)

			result, err := engine.Scrape(context.Background(), scrape.ScrapeCmd{MovieID: "IPX-535", ForceRefresh: true})

			require.NoError(t, err)
			require.Equal(t, scrape.StatusFailed, result.Status)
			require.Equal(t, models.ScraperErrorKindBlocked, result.FailureKind, "message: %s", result.Message)
			require.Equal(t, []string{"javstash"}, result.FailureScrapers)
		})
	}
}
