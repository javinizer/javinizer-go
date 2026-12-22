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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newTestScraper(server *httptest.Server, apiKey string, delay time.Duration) *scraper {
	var c *resty.Client
	baseURL := ""
	if server != nil {
		c = resty.New().SetTimeout(30 * time.Second).SetTransport(&http.Transport{Proxy: http.ProxyURL(nil)}).SetBaseURL(server.URL)
		baseURL = server.URL
	}
	return &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, BaseURL: baseURL, Client: c, RateLimiter: ratelimit.NewLimiter(delay)}, apiKey: apiKey}
}

func newJSONServer(t *testing.T, status int, body string, check func(*http.Request)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if check != nil {
			check(r)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func assertEscapeErr(t *testing.T, err error, rawURL string) {
	t.Helper()
	var pe *url.Error
	require.ErrorAs(t, err, &pe)
	assert.Equal(t, "parse", pe.Op)
	if rawURL != "" {
		assert.Equal(t, rawURL, pe.URL)
	}
	var ee url.EscapeError
	require.ErrorAs(t, err, &ee)
	assert.Equal(t, url.EscapeError("%zz"), ee)
	var se *models.ScraperError
	assert.False(t, errors.As(err, &se))
}

func TestValidateSettingsAndBasicErrors(t *testing.T) {
	for _, tc := range []struct {
		errMsg string
		cfg    *models.ScraperSettings
	}{
		{"", &models.ScraperSettings{Enabled: false}},
		{"api_key is required", &models.ScraperSettings{Enabled: true, Timeout: 30}},
		{"", &models.ScraperSettings{Enabled: true, APIKey: "test-key", Timeout: 30}},
	} {
		err := validateScraperSettings(tc.cfg)
		if tc.errMsg != "" {
			require.ErrorContains(t, err, tc.errMsg)
		} else {
			require.NoError(t, err)
		}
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
	srv := newJSONServer(t, 200, `{"data":{"searchScene":[{"id":"abc123","code":"IPX-535","title":"Test Movie Title","release_date":"2023-01-15","duration":120,"director":"Test Director","details":"Test description","studio":{"id":"s1","name":"Test studio"},"performers":[{"performer":{"id":"p1","name":"Actress Name"}}],"tags":[{"id":"t1","name":"Tag1"},{"id":"t2","name":"Tag2"}],"images":[{"id":"i1","url":"https://example.com/image.jpg"}],"urls":[{"url":"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ipx00535/"},{"url":"https://javstash.org/scenes/abc123"}]}]}}`, func(r *http.Request) {
		assert.Equal(t, "test-api-key", r.Header.Get("ApiKey"))
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
	})
	res, err := newTestScraper(srv, "test-api-key", 0).Search(context.Background(), "IPX-535")
	require.NoError(t, err)
	assert.Equal(t, []string{"javstash", "Test Movie Title", "Test Director", "Test description", "Test studio", "IPX-535", "IPX-535", "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ipx00535/"},
		[]string{res.Source, res.Title, res.Director, res.Description, res.Maker, res.ID, res.ContentID, res.SourceURL})
	assert.Equal(t, 2, res.Runtime)
	assert.Equal(t, []models.ActressInfo{{JapaneseName: "Actress Name"}}, res.Actresses)
	assert.Equal(t, []string{"Tag1", "Tag2"}, res.Genres)
	assert.True(t, res.ShouldCropPoster)

	for _, tc := range []struct {
		body, wantErr string
		status        int
	}{
		{`{"data":{"searchScene":[]}}`, "no results", 200}, {`Internal Server Error`, "status 500", 500},
		{`this is not json`, "failed to parse response", 200}, {`{"errors":[{"message":"err"}]}`, "GraphQL error", 200},
	} {
		_, err := newTestScraper(newJSONServer(t, tc.status, tc.body, nil), "test-api-key", 0).Search(context.Background(), "IPX-535")
		require.ErrorContains(t, err, tc.wantErr)
	}
}

func TestSearchAmbiguousSceneCodes(t *testing.T) {
	first, second, exact := scene{ID: "a", Code: "259LUXU-1500", Title: "First"}, scene{ID: "b", Code: "300LUXU-1500", Title: "Second"}, scene{ID: "c", Code: "LUXU-1500", Title: "Exact"}
	for _, tc := range []struct {
		scenes []scene
		want   *scene
	}{{[]scene{first, second}, nil}, {[]scene{second, first}, nil}, {[]scene{first, second, exact}, &exact}, {[]scene{first}, &first}} {
		var resp graphQLResponse
		resp.Data.SearchScene = tc.scenes
		body, err := json.Marshal(resp)
		require.NoError(t, err)
		srv := newJSONServer(t, 200, string(body), nil)
		s := newTestScraper(srv, "key", 0)
		s.BaseURL = srv.URL + "/graphql"
		got, err := s.Search(t.Context(), "LUXU-1500")
		if tc.want == nil {
			require.Nil(t, got)
			se, ok := models.AsScraperError(err)
			require.True(t, ok)
			require.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, []string{tc.want.Code, tc.want.Title}, []string{got.ID, got.Title})
	}
}

func TestExtractAndParseScene(t *testing.T) {
	for u, want := range map[string]string{
		"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ipx00535/":          "ipx00535",
		"https://video.dmm.co.jp/av/content/?id=royd00191":                 "",
		"https://javstash.org/scenes/abc123":                               "",
		"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ssis00123/&foo=bar": "ssis00123",
		"": "", "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=abw00102": "abw00102",
	} {
		assert.Equal(t, want, extractDMMContentID(u), u)
	}
	s := &scraper{BaseScraper: scraperutil.BaseScraper{BaseURL: "https://javstash.org/graphql", RateLimiter: ratelimit.NewLimiter(0)}, language: "en"}
	for _, tc := range []struct {
		url, want string
		wantErr   bool
	}{
		{"https://javstash.org/scenes/abc123", "abc123", false}, {"https://javstash.org/scenes/abc123/", "abc123", false},
		{"https://javstash.org/en/scenes/def456", "def456", false}, {"https://javstash.org/", "", true}, {"https://javstash.org/a", "", true},
	} {
		got, err := s.ExtractIDFromURL(tc.url)
		assert.Equal(t, tc.wantErr, err != nil, tc.url)
		if !tc.wantErr {
			assert.Equal(t, tc.want, got)
		}
	}
	empty, err := s.parseScene(&scene{ID: "scene789", Title: "Empty"}, "")
	require.NoError(t, err)
	assert.Empty(t, empty.ID+empty.ContentID)
	wp, err := s.parseScene(&scene{ID: "s", Code: "ABC-123", Title: "M", Images: []image{{URL: "https://example.com/poster_image.jpg"}, {URL: "https://example.com/regular.jpg"}}}, "ABC-123")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/poster_image.jpg", wp.PosterURL)
	assert.Equal(t, wp.PosterURL, wp.CoverURL)
}

func TestSearchCancellationAndRejectedAPIKey(t *testing.T) {
	var hits atomic.Int32
	srv := newJSONServer(t, 200, `{"data":{"searchScene":[]}}`, func(*http.Request) { hits.Add(1) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := newTestScraper(srv, "test-key", 0).Search(ctx, "IPX-123")
	require.ErrorIs(t, err, context.Canceled)
	s := newTestScraper(srv, "test-key", 10*time.Second)
	require.NoError(t, s.RateLimiter.Wait(context.Background()))
	tctx, tcancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer tcancel()
	_, err = s.Search(tctx, "IPX-535")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.ErrorContains(t, err, "rate limit wait failed")
	assert.Zero(t, hits.Load())

	for _, tc := range []struct {
		body   string
		status int
	}{{"", 401}, {`{"errors":[{"message":"Not authorized"}]}`, 200}} {
		asrv := newJSONServer(t, tc.status, tc.body, nil)
		sc := newScraper(&models.ScraperSettings{Enabled: true, APIKey: "wrong-key", BaseURL: asrv.URL}, nil, models.FlareSolverrConfig{})
		reg := scraperutil.NewScraperRegistry()
		reg.RegisterInstance(sc)
		priority := []string{sc.Name()}
		agg := aggregator.New(&aggregator.Config{Metadata: &aggregator.MetadataConfig{}, ScrapersPriority: priority}, nil, nil, nil)
		res, err := scrape.New(reg, agg, nil, nil, &scrape.Config{ScrapersPriority: priority, QueryTimeout: 5 * time.Second}, nil).Scrape(context.Background(), scrape.ScrapeCmd{MovieID: "IPX-535", ForceRefresh: true})
		require.NoError(t, err)
		assert.Equal(t, scrape.StatusFailed, res.Status)
		assert.Equal(t, models.ScraperErrorKindBlocked, res.FailureKind, res.Message)
		assert.Equal(t, []string{"javstash"}, res.FailureScrapers)
	}
}

func TestRegisteredJAVStashURLAdmission(t *testing.T) {
	const apiKey = "fixture-api-key"
	for _, tc := range []struct {
		baseURL, wantErr                 string
		disabled, missingKey, parseError bool
	}{
		{"https://javstash.org/graph%zz", "javstash.base_url must be a valid URL:", false, false, true},
		{"https://javstash.org.evil.invalid/graphql", `javstash.base_url host "javstash.org.evil.invalid" is not in the allowed list`, false, false, false},
		{"http://127.0.0.1/graphql", `javstash.base_url host "127.0.0.1" is not in the allowed list`, false, false, false},
		{"https://javstash.org/graphql", "", false, false, false},
		{"https://www.javstash.org/graphql", "", false, false, false},
		{"", "", false, false, false},
		{"https://javstash.org/graph%zz", "javstash: api_key is required (set in config)", false, true, false},
		{"https://javstash.org/graph%zz", "", true, false, false},
	} {
		reg := scraperutil.NewScraperRegistry()
		Register(reg)
		defaults := reg.GetAllDefaults()
		require.Equal(t, defaultBaseURL, defaults["javstash"].BaseURL)
		override := models.ScraperSettings{Enabled: !tc.disabled, APIKey: apiKey, BaseURL: tc.baseURL, Timeout: 30, Cookies: map[string]string{"fixture": "preserve-me"}}
		if tc.missingKey {
			override.APIKey = ""
		}
		orig := override.Clone()
		cfg := &config.Config{Scrapers: config.ScrapersConfig{Overrides: map[string]*models.ScraperSettings{"javstash": &override}}}
		require.NoError(t, cfg.Scrapers.Finalize(reg))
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
				if tc.parseError {
					assertEscapeErr(t, err, tc.baseURL)
				} else {
					var pe *url.Error
					assert.False(t, errors.As(err, &pe))
					var se *models.ScraperError
					assert.False(t, errors.As(err, &se))
				}
			}
			assert.Same(t, &override, cfg.Scrapers.Overrides["javstash"])
			assert.Equal(t, orig, override)
			assert.Equal(t, resolved, cfg.Scrapers.ResolvedSettings("javstash"))
			assert.Equal(t, defaults, reg.GetAllDefaults())
			assert.Empty(t, reg.GetAllInstances())
		}
	}
}

func TestJAVStashURLHandlerRejectsMalformedPathWithoutIO(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	Register(reg)
	cfg := &config.Config{Scrapers: config.ScrapersConfig{Overrides: map[string]*models.ScraperSettings{"javstash": {Enabled: true, APIKey: "fixture-api-key", Timeout: 30}}}}
	require.NoError(t, cfg.Scrapers.Finalize(reg))
	require.NoError(t, config.ValidateScraperOverrides(cfg))
	ctor, ok := reg.GetScraperConstructor("javstash")
	require.True(t, ok)
	inst, err := ctor(scraperutil.ScraperDeps{Settings: cfg.Scrapers.ResolvedSettings("javstash")})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, inst.Close()) })
	handler := inst.(models.URLHandler)
	var calls atomic.Int32
	inst.(*scraper).Client.SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) { calls.Add(1); return nil, errors.New("forbidden") }))
	before := inst.Config()
	checkValid := func() {
		for raw, wantID := range map[string]string{"https://javstash.org/scenes/scene123": "scene123", "https://www.javstash.org/scenes/scene%2D123": "scene-123"} {
			assert.True(t, handler.CanHandleURL(raw))
			id, err := handler.ExtractIDFromURL(raw)
			require.NoError(t, err)
			assert.Equal(t, wantID, id)
		}
	}
	checkValid()
	for range 2 {
		assert.False(t, handler.CanHandleURL("https://javstash.org/scenes/scene%zz"))
		id, err := handler.ExtractIDFromURL("https://javstash.org/scenes/scene%zz")
		assert.Empty(t, id)
		require.ErrorContains(t, err, "failed to parse URL:")
		assertEscapeErr(t, err, "")
		checkValid()
		assert.Equal(t, before, inst.Config())
	}
	assert.False(t, handler.CanHandleURL("https://javstash.org.evil.invalid/scenes/scene123"))
	res, err := handler.ScrapeURL(context.Background(), "https://javstash.org/scenes/scene123")
	assert.Nil(t, res)
	var se *models.ScraperError
	require.ErrorAs(t, err, &se)
	assert.Equal(t, "JAVStash", se.Scraper)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
	assert.False(t, se.Retryable || se.Temporary)
	assert.Contains(t, err.Error(), "does not support direct URL scraping")
	assert.Equal(t, before, inst.Config())
	assert.Zero(t, calls.Load())
}
