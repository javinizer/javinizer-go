package libredmm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type pollingResponseBody struct {
	*strings.Reader
	closed chan struct{}
	once   sync.Once
}

func (b *pollingResponseBody) Close() error { b.once.Do(func() { close(b.closed) }); return nil }

func testSettings(baseURL string) models.ScraperSettings {
	return models.ScraperSettings{Enabled: true, RateLimit: 0, BaseURL: baseURL}
}

func makeResp(req *http.Request, status int, ct, body string) *http.Response {
	h := make(http.Header)
	if ct != "" {
		h.Set("Content-Type", ct)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: req}
}

func newAPIScraper(rt http.RoundTripper, maxAttempts int, interval time.Duration) *scraper {
	c := resty.New().SetRetryCount(0)
	if rt != nil {
		c.SetTransport(rt)
	}
	return &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      c,
			Enabled:     true,
			BaseURL:     defaultBaseURL,
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
		pollInterval:    interval,
		maxPollAttempts: maxAttempts,
	}
}

func posterFixture(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewGray(image.Rect(0, 0, width, height))))
	return buf.Bytes()
}

func fixtureTransport(t *testing.T, server *httptest.Server, mediaURLs ...string) http.RoundTripper {
	t.Helper()
	target, err := url.Parse(server.URL)
	require.NoError(t, err)
	allowed := make(map[string]bool, len(mediaURLs))
	for _, u := range mediaURLs {
		allowed[u] = true
	}
	base := server.Client().Transport
	return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme == target.Scheme && req.URL.Host == target.Host {
			return base.RoundTrip(req)
		}
		if !allowed[req.URL.String()] {
			return nil, fmt.Errorf("unconfigured fixture URL: %s", req.URL)
		}
		local := req.Clone(req.Context())
		local.URL.Scheme, local.URL.Host, local.Host = target.Scheme, target.Host, target.Host
		return base.RoundTrip(local)
	})
}

func pollingEntryPoint(s *scraper, method string) (func(context.Context, string) (*models.ScraperResult, error), string) {
	if method == "ScrapeURL" {
		return s.ScrapeURL, defaultBaseURL + "/movies/abc00123"
	}
	return s.Search, "abc00123"
}

func TestAPIv1Search(t *testing.T) {
	t.Run("full response", func(t *testing.T) {
		const rawBody = `{"movie":{"code":"IPX-535","base_code":"IPX-535","work_anchor":"1219","pseudo_code":"IPX-535~1219","title":"サンプルタイトル 桜空もも","release_date":"2020-09-13","runtime_minutes":119,"description":"作品の説明テキスト","cover":{"url":"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535pl.jpg","thumb_url":"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535ps.jpg","source":"large","width":800,"height":538,"kind":"jacket"},"sample_images":["https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg","https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-2.jpg"],"sample_images_small":["https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535-1.jpg"],"review":{"average":4.75,"count":60},"actresses":[{"id":1039157,"name":"桜空もも","ruby":"さくらもも","image_url":"https://pics.dmm.co.jp/mono/actjpgs/sakura_momo4.jpg"}],"makers":[{"id":1219,"name":"アイデアポケット"}],"labels":[{"id":1561,"name":"ティッシュ"}],"series":[{"id":201541,"name":"いきなりSEX"}],"directors":[{"id":108180,"name":"ZAMPA"}],"genres":[{"id":79015,"name":"4K"},{"id":6533,"name":"ハイビジョン"}],"products":[{"content_id":"9ipx535","service":"mono","floor":"dvd","url":"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=9ipx535/","preferred":false},{"content_id":"ipx00535","service":"digital","floor":"videoa","url":"https://video.dmm.co.jp/av/content/?id=ipx00535","preferred":true}]}}`
		var requestedPaths []string
		posterBytes := posterFixture(t, 600, 800)
		s := newAPIScraper(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			switch {
			case req.URL.Path == "/api/v1/movies/ipx00535":
				requestedPaths = append(requestedPaths, req.URL.Path)
				r := makeResp(req, http.StatusOK, "application/json", rawBody)
				r.Header.Set("Content-Location", "/api/v1/movies/IPX-535")
				return r, nil
			case strings.HasSuffix(req.URL.Path, "ps.jpg"):
				return makeResp(req, http.StatusOK, "image/png", string(posterBytes)), nil
			case req.Method == http.MethodHead:
				r := makeResp(req, http.StatusOK, "", "")
				r.Header.Set("Content-Length", "32768")
				return r, nil
			default:
				return makeResp(req, http.StatusNotFound, "", ""), nil
			}
		}), 1, 0)
		res, err := s.Search(context.Background(), "ipx00535")
		require.NoError(t, err)
		assert.Equal(t, []string{"/api/v1/movies/ipx00535"}, requestedPaths)
		assert.Equal(t, "libredmm", res.Source)
		assert.Equal(t, "https://www.libredmm.com/movies/IPX-535", res.SourceURL)
		assert.Equal(t, "IPX-535", res.ID)
		assert.Equal(t, "ipx00535", res.ContentID)
		assert.Equal(t, "サンプルタイトル 桜空もも", res.Title)
		assert.Equal(t, "作品の説明テキスト", res.Description)
		require.NotNil(t, res.ReleaseDate)
		assert.Equal(t, "2020-09-13", res.ReleaseDate.Format("2006-01-02"))
		assert.Equal(t, 119, res.Runtime)
		assert.Equal(t, "ZAMPA", res.Director)
		assert.Equal(t, "アイデアポケット", res.Maker)
		assert.Equal(t, "ティッシュ", res.Label)
		assert.Equal(t, "いきなりSEX", res.Series)
		assert.Equal(t, []string{"4K", "ハイビジョン"}, res.Genres)
		require.Len(t, res.Actresses, 1)
		assert.Equal(t, 1039157, res.Actresses[0].DMMID)
		assert.Equal(t, "桜空もも", res.Actresses[0].JapaneseName)
		assert.Equal(t, "https://pics.dmm.co.jp/mono/actjpgs/sakura_momo4.jpg", res.Actresses[0].ThumbURL)
		require.NotNil(t, res.Rating)
		assert.Equal(t, 9.5, res.Rating.Score)
		assert.Equal(t, 60, res.Rating.Votes)
		assert.Equal(t, []string{"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg", "https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-2.jpg"}, res.ScreenshotURL)
	})

	t.Run("works disambiguation loop guard", func(t *testing.T) {
		calls := 0
		s := newAPIScraper(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			return makeResp(req, http.StatusOK, "application/json", `{"code":"MIDV-001","works":[{"code":"MIDV-001~1509","base_code":"MIDV-001"}]}`), nil
		}), 1, 0)
		res, err := s.Search(context.Background(), "MIDV-001")
		require.Nil(t, res)
		require.Error(t, err)
		assert.Equal(t, 2, calls)
	})

	for _, tc := range []struct {
		name, ct, body string
	}{
		{"html content-type", "text/html; charset=utf-8", `<!doctype html><html><script>{"a":1}</script></html>`},
		{"html body without content-type", "", `<!doctype html><html><body>app shell</body></html>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newAPIScraper(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				return makeResp(req, http.StatusOK, tc.ct, tc.body), nil
			}), 1, 0)
			res, err := s.Search(context.Background(), "IPX-535")
			require.Nil(t, res)
			require.ErrorContains(t, err, "unexpected HTML response")
		})
	}

	for _, tc := range []struct {
		name, id, ct, body, retryAfter, wantMsg string
		status                                  int
		wantKind                                models.ScraperErrorKind
	}{
		{"404 problem+json", "MISSING-999", "application/problem+json", `{"title":"Not Found","status":404,"detail":"movie not found"}`, "", "", http.StatusNotFound, models.ScraperErrorKindNotFound},
		{"429 problem+json", "IPX-535", "application/problem+json", `{"title":"Too Many Requests","status":429,"detail":"lookup rate limit exceeded"}`, "60", "lookup rate limit exceeded", http.StatusTooManyRequests, ""},
		{"200 problem+json detail", "IPX-535", "application/problem+json", `{"title":"Unavailable","detail":"catalog maintenance"}`, "", "catalog maintenance", http.StatusOK, ""},
		{"503 problem+json title", "IPX-535", "application/problem+json", `{"title":"Service Unavailable","status":503}`, "", "Service Unavailable", http.StatusServiceUnavailable, ""},
		{"200 empty json", "IPX-535", "application/json", `{}`, "", "", http.StatusOK, models.ScraperErrorKindNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newAPIScraper(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				r := makeResp(req, tc.status, tc.ct, tc.body)
				if tc.retryAfter != "" {
					r.Header.Set("Retry-After", tc.retryAfter)
				}
				return r, nil
			}), 1, 0)
			res, err := s.Search(context.Background(), tc.id)
			require.Nil(t, res)
			require.Error(t, err)
			if tc.wantKind != "" {
				se, ok := models.AsScraperError(err)
				require.True(t, ok)
				assert.Equal(t, tc.wantKind, se.Kind)
			} else if tc.status != http.StatusOK {
				se, ok := models.AsScraperError(err)
				require.True(t, ok)
				assert.Equal(t, tc.status, se.StatusCode)
				assert.Contains(t, se.Message, tc.wantMsg)
			} else {
				assert.Contains(t, err.Error(), tc.wantMsg)
			}
		})
	}
	assert.Equal(t, "", (*apiResponse)(nil).errorMessage())
}

func TestRetryAfterAndPollWait(t *testing.T) {
	now := time.Date(2026, 11, 29, 7, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		in   string
		want time.Duration
	}{
		{"3", 3 * time.Second},
		{"0", 0},
		{"-5", 0},
		{"", 0},
		{"invalid", 0},
		{now.Add(5 * time.Second).Format(http.TimeFormat), 5 * time.Second},
		{now.Add(-5 * time.Second).Format(http.TimeFormat), 0},
	} {
		assert.Equal(t, tc.want, parseRetryAfter(tc.in, now), tc.in)
	}
	assert.Equal(t, time.Duration(0), (&scraper{pollInterval: 0}).pollWaitDuration(3*time.Second))
	s := &scraper{pollInterval: 1500 * time.Millisecond}
	assert.Equal(t, 1500*time.Millisecond, s.pollWaitDuration(0))
	assert.Equal(t, minRetryAfterDelay, s.pollWaitDuration(500*time.Millisecond))
	assert.Equal(t, 3*time.Second, s.pollWaitDuration(3*time.Second))
	assert.Equal(t, maxRetryAfterDelay, s.pollWaitDuration(60*time.Second))
}

func TestPayloadAndHelpers(t *testing.T) {
	for _, tt := range []struct {
		name    string
		entries []actressPayload
		wantLen int
	}{
		{"western", []actressPayload{{Name: "Alice Johnson", ImageURL: "https://example.com/alice.jpg"}}, 1},
		{"japanese", []actressPayload{{Name: "山田花子", ImageURL: "https://example.com/hanako.jpg"}}, 1},
		{"multiple", []actressPayload{{Name: "Alice"}, {Name: "Bob"}}, 2},
		{"dedupe", []actressPayload{{Name: "Alice", ImageURL: "a"}, {Name: "Alice", ImageURL: "b"}}, 1},
		{"empty", []actressPayload{}, 0},
		{"skip empty name", []actressPayload{{Name: ""}, {Name: "Valid"}}, 1},
	} {
		t.Run("actress_"+tt.name, func(t *testing.T) {
			assert.Len(t, parseActresses(tt.entries, defaultBaseURL), tt.wantLen)
		})
	}

	for _, tt := range []struct {
		name    string
		payload *moviePayload
		src, fb string
	}{
		{"full", &moviePayload{Code: "IPX-535", BaseCode: "IPX-535", Title: "T", Description: "D", ReleaseDate: "2024-01-15", Directors: []namedEntity{{Name: "Dir"}}, Makers: []namedEntity{{Name: "Mk"}}, Labels: []namedEntity{{Name: "Lb"}}, Genres: []namedEntity{{Name: "G"}}, Actresses: []actressPayload{{Name: "A", ImageURL: "https://example.com/a.jpg"}}, Cover: &coverPayload{URL: "https://example.com/c.jpg", ThumbURL: "https://example.com/t.jpg"}, SampleImages: []string{"https://example.com/s1.jpg"}, Review: &reviewPayload{Average: 4.5, Count: 10}, Products: []productPayload{{ContentID: "ipx00535", Preferred: true}}}, defaultBaseURL + "/api/v1/movies/IPX-535", "IPX535"},
		{"nil", nil, defaultBaseURL + "/search?q=IPX535", "IPX535"},
		{"empty", &moviePayload{}, defaultBaseURL + "/movies/EMPTY", "FALLBACK-ID"},
		{"review zero", &moviePayload{Code: "IPX-535", BaseCode: "IPX-535", Title: "T", Review: &reviewPayload{}}, defaultBaseURL + "/api/v1/movies/IPX-535", "IPX535"},
		{"runtime zero", &moviePayload{Code: "IPX-535", BaseCode: "IPX-535", Title: "T"}, defaultBaseURL + "/api/v1/movies/IPX-535", "IPX535"},
	} {
		t.Run("payload_"+tt.name, func(t *testing.T) {
			res := payloadToResult(tt.payload, tt.src, tt.fb, nil)
			require.NotNil(t, res)
			assert.Equal(t, "libredmm", res.Source)
			if tt.payload != nil && tt.payload.BaseCode != "" {
				assert.Equal(t, tt.payload.BaseCode, res.ID)
			}
		})
	}

	fb := payloadToResult(&moviePayload{
		Code:              "ABC-001",
		Title:             "Fallback Test",
		Cover:             &coverPayload{ThumbURL: "https://example.com/thumb.jpg"},
		SampleImagesSmall: []string{"https://pics.dmm.co.jp/digital/video/abc00001/abc00001-1.jpg"},
		Products:          []productPayload{{ContentID: "", Preferred: true}, {ContentID: "abc00001", Preferred: false}},
	}, defaultBaseURL+"/api/v1/movies/ABC-001", "ABC-001", nil)
	assert.Equal(t, "abc00001", fb.ContentID)
	assert.Equal(t, "https://example.com/thumb.jpg", fb.CoverURL)
	assert.Equal(t, []string{"https://pics.dmm.co.jp/digital/video/abc00001/abc00001jp-1.jpg"}, fb.ScreenshotURL)

	assert.Equal(t, defaultBaseURL+"/movies/MIDV-001~1509", toMovieWebURL(defaultBaseURL+"/api/v1/movies/MIDV-001~1509", "MIDV-001~1509"))
	assert.Equal(t, defaultBaseURL+"/movies/IPX%20535", toMovieWebURL(defaultBaseURL+"/api/v1/movies/IPX%20535", "IPX 535"))
	assert.Equal(t, defaultBaseURL+"/movies/IPX-535", toMovieWebURL(defaultBaseURL+"/api/v1/movies/IPX-535", ""))
	gotNorm, _ := normalizeMovieURL(defaultBaseURL+"/api/v1/movies/IPX-535", defaultBaseURL)
	assert.Equal(t, defaultBaseURL+"/api/v1/movies/IPX-535", gotNorm)
	assert.Equal(t, "IPX-535", extractIDFromURL(defaultBaseURL+"/api/v1/movies/IPX-535"))
	assert.Equal(t, "IPX-535", extractIDFromURL("https://libredmm.com/movies/IPX-535"))
	assert.Equal(t, "IPX-535", extractIDFromURL("https://libredmm.com/movies/IPX-535.json"))
	assert.Equal(t, "", extractIDFromURL(""))
	assert.Equal(t, "", extractIDFromURL("https://example.com/"))
	assert.Equal(t, "%zz", extractIDFromURL(defaultBaseURL+"/?cid=%zz"))
	assert.Equal(t, "http://%", stripJSONSuffix("http://%.json"))
	for _, raw := range []string{defaultBaseURL + "/movies/.json", defaultBaseURL + "/cid/.json"} {
		g, ok := normalizeMovieURL(raw, defaultBaseURL)
		require.False(t, ok)
		require.Empty(t, g)
	}

	assert.Equal(t, "https://example.com", toHTTPS("http://example.com"))
	assert.Equal(t, "https://example.com", toHTTPS("https://example.com"))
	assert.Nil(t, parseReleaseDate("not-a-date"))
	assert.Len(t, dedupeResolvedURLs([]string{"https://example.com/pic1.jpg", "https://example.com/pic1.jpg", "https://example.com/pic2.jpg", ""}, "https://base.com"), 2)
	assert.Equal(t, []string{"hello", "world"}, dedupeStrings([]string{"  hello  ", "hello", "world", "", "  "}))
	for _, tc := range []struct{ in, want string }{
		{"\x1b[31mHello\x1b[0m", "Hello"},
		{"normal text", "normal text"},
		{"\x1bGarbage{\"key\":\"val\"}", "{\"key\":\"val\"}"},
		{"prefix\x1b[0m{\"key\":\"val\"}", "{\"key\":\"val\"}"},
	} {
		assert.Equal(t, tc.want, stripANSICodes(tc.in))
	}

	for _, tc := range []struct{ name, source, normalized, want string }{
		{"malformed provenance", defaultBaseURL + "/movies/%zz", "", "FIX-001"},
		{"URL before fallback", defaultBaseURL + "/movies/url-id.json", "", "url-id"},
		{"payload before provenance", defaultBaseURL + "/movies/%zz", "PAY-002", "PAY-002"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &moviePayload{Title: "Fixture title", Description: "Fixture description", RuntimeMinutes: 90, BaseCode: tc.normalized}
			before := *p
			calls := 0
			client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				return nil, fmt.Errorf("unexpected parser HTTP request: %s", r.URL)
			})}
			res := PayloadToResult(p, tc.source, "FIX-001", client)
			require.Equal(t, tc.want, res.ID)
			require.Equal(t, tc.want, res.ContentID)
			require.Equal(t, "ja", res.Language)
			require.Equal(t, before, *p)
			require.Zero(t, calls)
		})
	}
}

func TestScraperMethodsAndProxies(t *testing.T) {
	settings := testSettings(defaultBaseURL)
	s := newScraper(&settings, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "libredmm", s.Name())

	for _, tt := range []struct {
		input, want string
		ok          bool
	}{
		{defaultBaseURL + "/movies/IPX-535", defaultBaseURL + "/api/v1/movies/IPX-535", true},
		{defaultBaseURL + "/search?q=IPX535", defaultBaseURL + "/api/v1/movies/IPX535", true},
		{"https://www.mgstage.com/product/MIDE-123", "", false},
		{"IPX535", "", false},
		{"", "", false},
	} {
		got, ok := s.ResolveSearchQuery(tt.input)
		assert.Equal(t, tt.ok, ok)
		assert.Equal(t, tt.want, got)
	}

	for _, tt := range []struct {
		url, want string
		wantErr   bool
	}{
		{"https://libredmm.com/movies/ABC-123", "ABC-123", false},
		{"https://libredmm.com/movies/ABC-123.json", "ABC-123", false},
		{"https://libredmm.com/cid/ABC-123", "ABC-123", false},
		{"https://libredmm.com/search?q=ABC-123", "ABC-123", false},
		{"://not-a-url", "", true},
		{"https://libredmm.com/", "", true},
	} {
		id, err := s.ExtractIDFromURL(tt.url)
		if tt.wantErr {
			assert.Error(t, err)
		} else {
			assert.NoError(t, err)
			assert.Equal(t, tt.want, id)
		}
	}

	u, err := s.GetURL(context.Background(), "https://libredmm.com/movies/IPX-535")
	require.NoError(t, err)
	assert.Contains(t, u, "libredmm.com")
	u, err = s.GetURL(context.Background(), "https://example.com/search?cid=IPX-535")
	require.NoError(t, err)
	assert.Contains(t, u, "IPX-535")

	dlProxy := &models.ProxyConfig{Enabled: true, Profile: "dl"}
	sp := newScraper(&models.ScraperSettings{Enabled: true, DownloadProxy: dlProxy}, nil, models.FlareSolverrConfig{})
	dl, _, ok := sp.ResolveDownloadProxyForHost("libredmm.com")
	assert.True(t, ok)
	assert.Equal(t, dlProxy, dl)
	_, _, ok = sp.ResolveDownloadProxyForHost("www.libredmm.com")
	assert.True(t, ok)
	_, _, ok = sp.ResolveDownloadProxyForHost("example.com")
	assert.False(t, ok)
	_, _, ok = sp.ResolveDownloadProxyForHost("")
	assert.False(t, ok)

	t.Run("media client download proxy", func(t *testing.T) {
		var dlHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dlHits.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		global := &models.ProxyConfig{Enabled: true, DefaultProfile: "dl", Profiles: map[string]models.ProxyProfile{"dl": {URL: srv.URL}}}
		reg := scraperutil.NewScraperRegistry()
		Register(reg)
		ctor, ok := reg.GetScraperConstructor("libredmm")
		require.True(t, ok)
		sc, err := ctor(scraperutil.ScraperDeps{Settings: models.ScraperSettings{Enabled: true, Proxy: &models.ProxyConfig{Enabled: false}}, GlobalProxy: global, DownloadProxy: &models.ProxyConfig{Enabled: true, Profile: "dl"}})
		require.NoError(t, err)
		ls := sc.(*scraper)
		require.Same(t, ls.mediaClient, ls.mediaHTTPClient())
		_, _ = ls.mediaHTTPClient().R().SetContext(context.Background()).Head("http://127.0.0.1:1/ss.jpg")
		assert.Equal(t, int32(1), dlHits.Load())

		ls2 := newScraper(&models.ScraperSettings{Enabled: true, Proxy: &models.ProxyConfig{Enabled: false}, DownloadProxy: &models.ProxyConfig{Enabled: true, Profile: "dl"}}, global, models.FlareSolverrConfig{})
		require.NotNil(t, ls2.mediaClient)
		_, _ = ls2.mediaHTTPClient().R().SetContext(context.Background()).Head("http://127.0.0.1:1/ss.jpg")
		assert.Equal(t, int32(2), dlHits.Load())
	})

	t.Run("invalid and disabled inputs fail before transport", func(t *testing.T) {
		calls := 0
		sc := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
		t.Cleanup(func() { require.NoError(t, sc.Close()) })
		sc.Client.SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			return nil, errors.New("unexpected request")
		}))
		res, err := sc.ScrapeURL(context.Background(), defaultBaseURL+"/movies/.json")
		require.Nil(t, res)
		require.EqualError(t, err, "failed to normalize URL: movie ID cannot be empty")
		res, err = sc.ScrapeURL(context.Background(), "https://libredmm.com/")
		require.Nil(t, res)
		require.ErrorContains(t, err, "failed to extract ID from URL")
		res, err = sc.Search(context.Background(), "")
		require.Nil(t, res)
		require.Error(t, err)
		require.Zero(t, calls)

		_, err = sc.ScrapeURL(context.Background(), "https://example.com/movies/IPX-535")
		require.ErrorContains(t, err, "not handled")
		off := testSettings("https://libredmm.com")
		off.Enabled = false
		_, err = newScraper(&off, nil, models.FlareSolverrConfig{}).ScrapeURL(context.Background(), "https://libredmm.com/movies/IPX-535")
		require.ErrorContains(t, err, "disabled")
		_, err = newScraper(&off, nil, models.FlareSolverrConfig{}).Search(context.Background(), "IPX-535")
		require.ErrorContains(t, err, "disabled")
	})

	t.Run("json parse error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprint(w, `this is not valid json`)
		}))
		defer srv.Close()
		st := testSettings(srv.URL)
		_, err := newScraper(&st, nil, models.FlareSolverrConfig{}).Search(context.Background(), "IPX-535")
		require.ErrorContains(t, err, "failed to parse JSON")
	})
}

func TestFilterPlaceholderScreenshots(t *testing.T) {
	placeholder := posterFixture(t, 1, 1)
	hash := sha256.Sum256(placeholder)
	var headReqs, getReqs atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			headReqs.Add(1)
			if r.URL.Path == "/placeholder.png" {
				w.Header().Set("Content-Length", fmt.Sprint(len(placeholder)))
			} else if r.URL.Path == "/large-z.png" || r.URL.Path == "/large-a.png" {
				w.Header().Set("Content-Length", "16384")
			} else {
				http.NotFound(w, r)
			}
		case http.MethodGet:
			getReqs.Add(1)
			assert.Equal(t, "/placeholder.png", r.URL.Path)
			_, _ = w.Write(placeholder)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()
	st := testSettings(srv.URL)
	st.PlaceholderThresholdKB = 10
	st.ExtraPlaceholderHashes = []string{fmt.Sprintf("%x", hash)}
	s := newScraper(&st, nil, models.FlareSolverrConfig{})
	s.Client.SetTransport(fixtureTransport(t, srv))
	res := &models.ScraperResult{ScreenshotURL: []string{srv.URL + "/large-z.png", srv.URL + "/placeholder.png", srv.URL + "/large-a.png", srv.URL + "/large-z.png"}}
	s.filterPlaceholderScreenshotsCtx(context.Background(), res)
	assert.Equal(t, []string{srv.URL + "/large-z.png", srv.URL + "/large-a.png", srv.URL + "/large-z.png"}, res.ScreenshotURL)
	assert.Equal(t, int32(4), headReqs.Load())
	assert.Equal(t, int32(1), getReqs.Load())
}

func TestPollingContracts(t *testing.T) {
	for _, budget := range []int{0, -1} {
		for _, method := range []string{"Search", "ScrapeURL"} {
			t.Run(fmt.Sprintf("budget_%s_%d", method, budget), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var reqs atomic.Int32
					var reqURL string
					s := newAPIScraper(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
						reqs.Add(1)
						reqURL = req.URL.String()
						return makeResp(req, http.StatusAccepted, "application/json", `{"err":"queued"}`), nil
					}), budget, time.Hour)
					call, input := pollingEntryPoint(s, method)
					started := time.Now()
					res, err := call(t.Context(), input)
					require.Nil(t, res)
					require.EqualError(t, err, "LibreDMM is still queued for abc00123")
					require.Equal(t, int32(1), reqs.Load())
					require.Equal(t, defaultBaseURL+"/api/v1/movies/abc00123", reqURL)
					require.Equal(t, started, time.Now())
					require.Equal(t, budget, s.maxPollAttempts)
				})
			})
		}
	}

	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprintf("direct_poll_failed_%v", failed), func(t *testing.T) {
			calls := 0
			unavailable := errors.New("fixture transport unavailable")
			s := newAPIScraper(roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if failed && calls == 2 {
					return nil, unavailable
				}
				return makeResp(r, http.StatusAccepted, "application/json", `{}`), nil
			}), defaultPollAttempts, 0)
			res, err := s.ScrapeURL(context.Background(), "https://libredmm.com/movies/ABC-123")
			require.Nil(t, res)
			if failed {
				require.ErrorIs(t, err, unavailable)
				require.ErrorContains(t, err, "failed to query LibreDMM")
				require.Equal(t, 2, calls)
			} else {
				require.EqualError(t, err, "LibreDMM is still processing for ABC-123")
				require.Equal(t, defaultPollAttempts, calls)
			}
		})
	}

	t.Run("pending poll cancels cleanly", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		responseRead := make(chan struct{})
		calls := 0
		s := newAPIScraper(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: 202, Header: make(http.Header), Request: req, Body: &pollingResponseBody{Reader: strings.NewReader(`{"err":"queued"}`), closed: responseRead}}, nil
		}), 2, time.Hour)
		done := make(chan error, 1)
		go func() { _, err := s.ScrapeURL(ctx, defaultBaseURL+"/movies/abc00123"); done <- err }()
		<-responseRead
		cancel()
		require.Equal(t, context.Canceled, <-done)
		require.Equal(t, 1, calls)
	})

	for _, method := range []string{"Search", "ScrapeURL"} {
		for _, tc := range []struct {
			name     string
			statuses []int
			body     string
			wantErr  error
		}{
			{"pending then success", []int{202, 200}, `{"movie":{"code":"abc00123","base_code":"abc00123","title":"Resolved"}}`, nil},
			{"exhausted", []int{202, 202, 202}, `{}`, fmt.Errorf("LibreDMM is still processing for abc00123")},
			{"exhausted message", []int{202, 202, 202}, `{"err":" queued "}`, fmt.Errorf("LibreDMM is still queued for abc00123")},
			{"payload error", []int{200}, `{"err":" broken "}`, fmt.Errorf("LibreDMM returned error: broken")},
			{"not found", []int{404}, `{}`, models.NewScraperNotFoundError("LibreDMM", "movie abc00123 not found on LibreDMM")},
			{"bad gateway", []int{502}, `{}`, models.NewScraperStatusError("LibreDMM", 502, "LibreDMM is temporarily unavailable (HTTP 502 Bad Gateway; host may be down)")},
			{"bad gateway message", []int{502}, `{"err":" down "}`, models.NewScraperStatusError("LibreDMM", 502, "LibreDMM is temporarily unavailable (HTTP 502 Bad Gateway; host may be down): down")},
			{"other status", []int{418}, `{}`, models.NewScraperStatusError("LibreDMM", 418, "LibreDMM returned status code 418")},
			{"other status message", []int{418}, `{"err":" teapot "}`, models.NewScraperStatusError("LibreDMM", 418, "LibreDMM returned status code 418: teapot")},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					reqs := 0
					s := newAPIScraper(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
						require.Less(t, reqs, len(tc.statuses))
						status := tc.statuses[reqs]
						reqs++
						return makeResp(req, status, "", tc.body), nil
					}), 3, time.Hour)
					call, input := pollingEntryPoint(s, method)
					start := time.Now()
					res, err := call(t.Context(), input)
					require.Equal(t, len(tc.statuses), reqs)
					require.Equal(t, time.Duration(reqs-1)*time.Hour, time.Since(start))
					if tc.wantErr == nil {
						require.NoError(t, err)
						require.NotNil(t, res)
					} else {
						require.Nil(t, res)
						require.EqualError(t, err, tc.wantErr.Error())
						require.Equal(t, reflect.TypeOf(tc.wantErr), reflect.TypeOf(err))
					}
				})
			})
		}
		t.Run(method+"/cancellation", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				calls := 0
				s := newAPIScraper(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
					calls++
					return makeResp(req, 202, "", `{}`), nil
				}), 3, time.Hour)
				call, input := pollingEntryPoint(s, method)
				done := make(chan error, 1)
				go func() { _, err := call(ctx, input); done <- err }()
				synctest.Wait()
				require.Equal(t, 1, calls)
				cancel()
				require.Equal(t, context.Canceled, <-done)
				s.RateLimiter = ratelimit.NewLimiter(time.Hour)
				_, err := call(ctx, input)
				require.ErrorIs(t, err, context.Canceled)
				require.EqualError(t, err, "failed to query LibreDMM: context canceled")
				require.Equal(t, 1, calls)
			})
		})
	}
}
