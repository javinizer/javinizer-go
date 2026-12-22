package javstash

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/aggregator"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestClient(server *httptest.Server) *resty.Client {
	return resty.New().SetTimeout(30 * time.Second).SetTransport(&http.Transport{Proxy: http.ProxyURL(nil)}).SetBaseURL(server.URL)
}

func newTestScraper(server *httptest.Server, apiKey string, delay time.Duration) *scraper {
	var client *resty.Client
	baseURL := ""
	if server != nil {
		client = newTestClient(server)
		baseURL = server.URL
	}
	return &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, BaseURL: baseURL, Client: client, RateLimiter: ratelimit.NewLimiter(delay)}, apiKey: apiKey}
}

func TestValidateSettingsAndBasicErrors(t *testing.T) {
	for _, tc := range []struct {
		name, errMsg string
		cfg          *models.ScraperSettings
	}{
		{"disabled", "", &models.ScraperSettings{Enabled: false}},
		{"missing key", "api_key is required", &models.ScraperSettings{Enabled: true, Timeout: 30}},
		{"valid", "", &models.ScraperSettings{Enabled: true, APIKey: "test-key", Timeout: 30}},
	} {
		t.Run("validate/"+tc.name, func(t *testing.T) {
			err := validateScraperSettings(tc.cfg)
			if tc.errMsg != "" {
				require.ErrorContains(t, err, tc.errMsg)
			} else {
				require.NoError(t, err)
			}
		})
	}

	_, err := newTestScraper(nil, "", 0).Search(context.Background(), "IPX-535")
	require.ErrorContains(t, err, "api_key is required")
	for _, id := range []string{"", "   "} {
		_, err = newTestScraper(nil, "test-key", 0).Search(context.Background(), id)
		require.ErrorContains(t, err, "id cannot be empty")
	}

	_, _, ok := (&scraper{BaseScraper: scraperutil.BaseScraper{RateLimiter: ratelimit.NewLimiter(0)}}).ResolveDownloadProxyForHost("any-host.com")
	assert.False(t, ok)
}

func TestSearchSuccessAndErrors(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "test-api-key", r.Header.Get("ApiKey"))
			assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"searchScene":[{"id":"abc123","code":"IPX-535","title":"Test Movie Title","release_date":"2023-01-15","duration":120,"director":"Test Director","details":"Test description","studio":{"id":"s1","name":"Test studio"},"performers":[{"performer":{"id":"p1","name":"Actress Name"}}],"tags":[{"id":"t1","name":"Tag1"},{"id":"t2","name":"Tag2"}],"images":[{"id":"i1","url":"https://example.com/image.jpg"}],"urls":[{"url":"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ipx00535/"},{"url":"https://javstash.org/scenes/abc123"}]}]}}`))
		}))
		defer srv.Close()
		res, err := newTestScraper(srv, "test-api-key", 0).Search(context.Background(), "IPX-535")
		require.NoError(t, err)
		assert.Equal(t, "javstash", res.Source)
		assert.Equal(t, "Test Movie Title", res.Title)
		assert.Equal(t, 2, res.Runtime)
		assert.Equal(t, "Test Director", res.Director)
		assert.Equal(t, "Test description", res.Description)
		assert.Equal(t, "Test studio", res.Maker)
		assert.Equal(t, "IPX-535", res.ID)
		assert.Equal(t, "IPX-535", res.ContentID)
		assert.Equal(t, "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ipx00535/", res.SourceURL)
		assert.Len(t, res.Actresses, 1)
		assert.Equal(t, "Actress Name", res.Actresses[0].JapaneseName)
		assert.Equal(t, []string{"Tag1", "Tag2"}, res.Genres)
		assert.True(t, res.ShouldCropPoster)
	})

	for _, tc := range []struct {
		name, body, wantErr string
		status              int
	}{
		{"not found", `{"data":{"searchScene":[]}}`, "no results", http.StatusOK},
		{"http 500", `Internal Server Error`, "status 500", http.StatusInternalServerError},
		{"invalid json", `this is not json`, "failed to parse response", http.StatusOK},
		{"graphql error", `{"errors":[{"message":"Something went wrong"}]}`, "GraphQL error", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			_, err := newTestScraper(srv, "test-api-key", 0).Search(context.Background(), "IPX-535")
			require.ErrorContains(t, err, tc.wantErr)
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
			var resp graphQLResponse
			resp.Data.SearchScene = tc.scenes
			body, err := json.Marshal(resp)
			require.NoError(t, err)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			}))
			defer srv.Close()
			s := newTestScraper(srv, "key", 0)
			s.BaseURL = srv.URL + "/graphql"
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

func TestExtractAndParseScene(t *testing.T) {
	for _, tc := range []struct{ url, want string }{
		{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ipx00535/", "ipx00535"},
		{"https://video.dmm.co.jp/av/content/?id=royd00191", ""},
		{"https://javstash.org/scenes/abc123", ""},
		{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ssis00123/&foo=bar", "ssis00123"},
		{"", ""},
		{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=abw00102", "abw00102"},
	} {
		assert.Equal(t, tc.want, extractDMMContentID(tc.url), tc.url)
	}

	s := &scraper{BaseScraper: scraperutil.BaseScraper{BaseURL: "https://javstash.org/graphql", RateLimiter: ratelimit.NewLimiter(0)}, language: "en"}
	for _, tc := range []struct {
		url, want string
		wantErr   bool
	}{
		{"https://javstash.org/scenes/abc123", "abc123", false},
		{"https://javstash.org/scenes/abc123/", "abc123", false},
		{"https://javstash.org/en/scenes/def456", "def456", false},
		{"https://javstash.org/", "", true},
		{"https://javstash.org/a", "", true},
	} {
		got, err := s.ExtractIDFromURL(tc.url)
		if tc.wantErr {
			assert.Error(t, err, tc.url)
		} else {
			assert.NoError(t, err, tc.url)
			assert.Equal(t, tc.want, got, tc.url)
		}
	}

	empty, err := s.parseScene(&scene{ID: "scene789", Title: "Empty Movie"}, "")
	require.NoError(t, err)
	assert.Empty(t, empty.ID)
	assert.Empty(t, empty.ContentID)

	withPoster, err := s.parseScene(&scene{ID: "scene789", Code: "ABC-123", Title: "Movie", Images: []image{{ID: "i1", URL: "https://example.com/poster_image.jpg"}, {ID: "i2", URL: "https://example.com/regular_image.jpg"}}}, "ABC-123")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/poster_image.jpg", withPoster.PosterURL)
	assert.Equal(t, "https://example.com/poster_image.jpg", withPoster.CoverURL)
}

func TestSearchCancellationAndRejectedAPIKey(t *testing.T) {
	t.Run("context canceled", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			_, _ = w.Write([]byte(`{"data":{"searchScene":[]}}`))
		}))
		defer srv.Close()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := newTestScraper(srv, "test-key", 0).Search(ctx, "IPX-123")
		require.ErrorIs(t, err, context.Canceled)
		assert.Zero(t, hits.Load())
	})

	t.Run("rate limit wait canceled", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		s := newTestScraper(srv, "test-key", 10*time.Second)
		require.NoError(t, s.RateLimiter.Wait(context.Background()))
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		_, err := s.Search(ctx, "IPX-535")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.ErrorContains(t, err, "rate limit wait failed")
		assert.Zero(t, hits.Load())
	})

	for name, respond := range map[string]func(http.ResponseWriter){
		"HTTP 401": func(w http.ResponseWriter) { w.WriteHeader(http.StatusUnauthorized) },
		"GraphQL Not authorized": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"errors":[{"message":"Not authorized"}]}`))
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { respond(w) }))
			defer srv.Close()
			s := newScraper(&models.ScraperSettings{Enabled: true, APIKey: "wrong-key", BaseURL: srv.URL}, nil, models.FlareSolverrConfig{})
			reg := scraperutil.NewScraperRegistry()
			reg.RegisterInstance(s)
			priority := []string{s.Name()}
			agg := aggregator.New(&aggregator.Config{Metadata: &aggregator.MetadataConfig{}, ScrapersPriority: priority}, nil, nil, nil)
			engine := scrape.New(reg, agg, nil, nil, &scrape.Config{ScrapersPriority: priority, QueryTimeout: 5 * time.Second}, nil)
			res, err := engine.Scrape(context.Background(), scrape.ScrapeCmd{MovieID: "IPX-535", ForceRefresh: true})
			require.NoError(t, err)
			require.Equal(t, scrape.StatusFailed, res.Status)
			require.Equal(t, models.ScraperErrorKindBlocked, res.FailureKind, "message: %s", res.Message)
			require.Equal(t, []string{"javstash"}, res.FailureScrapers)
		})
	}
}

func TestRegisteredJAVStashURLAdmission(t *testing.T) {
	const apiKey = "fixture-api-key"
	for _, tc := range []struct {
		name, baseURL, wantErr           string
		disabled, missingKey, parseError bool
	}{
		{name: "malformed path escape", baseURL: "https://javstash.org/graph%zz", wantErr: "javstash.base_url must be a valid URL:", parseError: true},
		{name: "lookalike host", baseURL: "https://javstash.org.evil.invalid/graphql", wantErr: `javstash.base_url host "javstash.org.evil.invalid" is not in the allowed list`},
		{name: "loopback host", baseURL: "http://127.0.0.1/graphql", wantErr: `javstash.base_url host "127.0.0.1" is not in the allowed list`},
		{name: "canonical endpoint", baseURL: "https://javstash.org/graphql"},
		{name: "www endpoint", baseURL: "https://www.javstash.org/graphql"},
		{name: "registered default"},
		{name: "missing key precedes URL validation", baseURL: "https://javstash.org/graph%zz", missingKey: true, wantErr: "javstash: api_key is required (set in config)"},
		{name: "disabled module", baseURL: "https://javstash.org/graph%zz", disabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registry := scraperutil.NewScraperRegistry()
			Register(registry)
			defaults := registry.GetAllDefaults()
			require.Equal(t, defaultBaseURL, defaults["javstash"].BaseURL)
			override := models.ScraperSettings{Enabled: !tc.disabled, APIKey: apiKey, BaseURL: tc.baseURL, Timeout: 30, Cookies: map[string]string{"fixture": "preserve-me"}}
			if tc.missingKey {
				override.APIKey = ""
			}
			original := override.Clone()
			cfg := &config.Config{Scrapers: config.ScrapersConfig{Overrides: map[string]*models.ScraperSettings{"javstash": &override}}}
			require.NoError(t, cfg.Scrapers.Finalize(registry))
			resolved := cfg.Scrapers.ResolvedSettings("javstash")
			wantURL := tc.baseURL
			if wantURL == "" {
				wantURL = defaultBaseURL
			}
			require.Equal(t, wantURL, resolved.BaseURL)
			var firstErr string
			for i := range 2 {
				err := config.ValidateScraperOverrides(cfg)
				if tc.wantErr == "" {
					require.NoError(t, err)
				} else {
					require.ErrorContains(t, err, tc.wantErr)
					assert.NotContains(t, err.Error(), apiKey)
					if i == 0 {
						firstErr = err.Error()
					} else {
						assert.Equal(t, firstErr, err.Error())
					}
					var parseErr *url.Error
					if tc.parseError {
						require.ErrorAs(t, err, &parseErr)
						assert.Equal(t, "parse", parseErr.Op)
						assert.Equal(t, tc.baseURL, parseErr.URL)
						var escapeErr url.EscapeError
						require.ErrorAs(t, err, &escapeErr)
						assert.Equal(t, url.EscapeError("%zz"), escapeErr)
					} else {
						assert.False(t, errors.As(err, &parseErr))
					}
					var scraperErr *models.ScraperError
					assert.False(t, errors.As(err, &scraperErr))
				}
				assert.Same(t, &override, cfg.Scrapers.Overrides["javstash"])
				assert.Equal(t, original, override)
				assert.Equal(t, resolved, cfg.Scrapers.ResolvedSettings("javstash"))
				assert.Equal(t, defaults, registry.GetAllDefaults())
				assert.Empty(t, registry.GetAllInstances())
			}
		})
	}
}

type urlBoundaryDenyTransport struct{ calls atomic.Int32 }

func (d *urlBoundaryDenyTransport) RoundTrip(*http.Request) (*http.Response, error) {
	d.calls.Add(1)
	return nil, errors.New("URL boundary test forbids HTTP requests")
}

func TestJAVStashURLHandlerRejectsMalformedPathWithoutIO(t *testing.T) {
	registry := scraperutil.NewScraperRegistry()
	Register(registry)
	cfg := &config.Config{Scrapers: config.ScrapersConfig{Overrides: map[string]*models.ScraperSettings{"javstash": {Enabled: true, APIKey: "fixture-api-key", Timeout: 30}}}}
	require.NoError(t, cfg.Scrapers.Finalize(registry))
	require.NoError(t, config.ValidateScraperOverrides(cfg))
	ctor, ok := registry.GetScraperConstructor("javstash")
	require.True(t, ok)
	inst, err := ctor(scraperutil.ScraperDeps{Settings: cfg.Scrapers.ResolvedSettings("javstash")})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, inst.Close()) })
	handler := inst.(models.URLHandler)
	deny := &urlBoundaryDenyTransport{}
	inst.(*scraper).Client.SetTransport(deny)
	before := inst.Config()
	checkValid := func() {
		for _, tc := range []struct{ raw, id string }{
			{"https://javstash.org/scenes/scene123", "scene123"},
			{"https://www.javstash.org/scenes/scene%2D123", "scene-123"},
		} {
			assert.True(t, handler.CanHandleURL(tc.raw))
			id, err := handler.ExtractIDFromURL(tc.raw)
			require.NoError(t, err)
			assert.Equal(t, tc.id, id)
		}
	}
	checkValid()
	const malformed = "https://javstash.org/scenes/scene%zz"
	for range 2 {
		assert.False(t, handler.CanHandleURL(malformed))
		id, err := handler.ExtractIDFromURL(malformed)
		assert.Empty(t, id)
		require.ErrorContains(t, err, "failed to parse URL:")
		var parseErr *url.Error
		require.ErrorAs(t, err, &parseErr)
		var escapeErr url.EscapeError
		require.ErrorAs(t, err, &escapeErr)
		assert.Equal(t, url.EscapeError("%zz"), escapeErr)
		var scraperErr *models.ScraperError
		assert.False(t, errors.As(err, &scraperErr))
		checkValid()
		assert.Equal(t, before, inst.Config())
	}
	assert.False(t, handler.CanHandleURL("https://javstash.org.evil.invalid/scenes/scene123"))
	res, err := handler.ScrapeURL(context.Background(), "https://javstash.org/scenes/scene123")
	assert.Nil(t, res)
	var scraperErr *models.ScraperError
	require.ErrorAs(t, err, &scraperErr)
	assert.Equal(t, "JAVStash", scraperErr.Scraper)
	assert.Equal(t, models.ScraperErrorKindNotFound, scraperErr.Kind)
	assert.False(t, scraperErr.Retryable)
	assert.False(t, scraperErr.Temporary)
	assert.Contains(t, err.Error(), "does not support direct URL scraping")
	assert.Equal(t, before, inst.Config())
	assert.Zero(t, deny.calls.Load())
}
