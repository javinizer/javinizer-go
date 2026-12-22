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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type closeSignalBody struct {
	*strings.Reader
	closed chan struct{}
	once   sync.Once
}

func (b *closeSignalBody) Close() error { b.once.Do(func() { close(b.closed) }); return nil }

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
	return &scraper{BaseScraper: scraperutil.BaseScraper{Client: c, Enabled: true, BaseURL: defaultBaseURL, RateLimiter: ratelimit.NewLimiter(0), Settings: models.ScraperSettings{Enabled: true}}, pollInterval: interval, maxPollAttempts: maxAttempts}
}

func posterPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewGray(image.Rect(0, 0, w, h))))
	return buf.Bytes()
}

func pollTarget(s *scraper, method string) (func(context.Context, string) (*models.ScraperResult, error), string) {
	if method == "ScrapeURL" {
		return s.ScrapeURL, defaultBaseURL + "/movies/abc00123"
	}
	return s.Search, "abc00123"
}

func assertErrKind(t *testing.T, err error, want models.ScraperErrorKind) {
	t.Helper()
	se, ok := models.AsScraperError(err)
	require.True(t, ok, "err = %v", err)
	assert.Equal(t, want, se.Kind)
}

func TestAPIv1Search(t *testing.T) {
	const rawBody = `{"movie":{"code":"IPX-535","base_code":"IPX-535","work_anchor":"1219","pseudo_code":"IPX-535~1219","title":"サンプルタイトル 桜空もも","release_date":"2020-09-13","runtime_minutes":119,"description":"作品の説明テキスト","cover":{"url":"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535pl.jpg","thumb_url":"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535ps.jpg","source":"large","width":800,"height":538,"kind":"jacket"},"sample_images":["https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg","https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-2.jpg"],"sample_images_small":["https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535-1.jpg"],"review":{"average":4.75,"count":60},"actresses":[{"id":1039157,"name":"桜空もも","ruby":"さくらもも","image_url":"https://pics.dmm.co.jp/mono/actjpgs/sakura_momo4.jpg"}],"makers":[{"id":1219,"name":"アイデアポケット"}],"labels":[{"id":1561,"name":"ティッシュ"}],"series":[{"id":201541,"name":"いきなりSEX"}],"directors":[{"id":108180,"name":"ZAMPA"}],"genres":[{"id":79015,"name":"4K"},{"id":6533,"name":"ハイビジョン"}],"products":[{"content_id":"9ipx535","service":"mono","floor":"dvd","url":"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=9ipx535/","preferred":false},{"content_id":"ipx00535","service":"digital","floor":"videoa","url":"https://video.dmm.co.jp/av/content/?id=ipx00535","preferred":true}]}}`
	var paths []string
	poster := posterPNG(t, 600, 800)
	s := newAPIScraper(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case req.URL.Path == "/api/v1/movies/ipx00535":
			paths = append(paths, req.URL.Path)
			r := makeResp(req, 200, "application/json", rawBody)
			r.Header.Set("Content-Location", "/api/v1/movies/IPX-535")
			return r, nil
		case strings.HasSuffix(req.URL.Path, "ps.jpg"):
			return makeResp(req, 200, "image/png", string(poster)), nil
		case req.Method == http.MethodHead:
			r := makeResp(req, 200, "", "")
			r.Header.Set("Content-Length", "32768")
			return r, nil
		default:
			return makeResp(req, 404, "", ""), nil
		}
	}), 1, 0)
	res, err := s.Search(context.Background(), "ipx00535")
	require.NoError(t, err)
	assert.Equal(t, []string{"/api/v1/movies/ipx00535"}, paths)
	require.NotNil(t, res.ReleaseDate)
	assert.Equal(t, "2020-09-13", res.ReleaseDate.Format("2006-01-02"))
	assert.Equal(t, &models.Rating{Score: 9.5, Votes: 60}, res.Rating)
	assert.Equal(t, []models.ActressInfo{{DMMID: 1039157, JapaneseName: "桜空もも", ThumbURL: "https://pics.dmm.co.jp/mono/actjpgs/sakura_momo4.jpg"}}, res.Actresses)
	assert.Equal(t, []string{"libredmm", "https://www.libredmm.com/movies/IPX-535", "IPX-535", "ipx00535", "サンプルタイトル 桜空もも", "作品の説明テキスト", "ZAMPA", "アイデアポケット", "ティッシュ", "いきなりSEX"},
		[]string{res.Source, res.SourceURL, res.ID, res.ContentID, res.Title, res.Description, res.Director, res.Maker, res.Label, res.Series})
	assert.Equal(t, 119, res.Runtime)
	assert.Equal(t, []string{"4K", "ハイビジョン"}, res.Genres)
	assert.Equal(t, []string{"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg", "https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-2.jpg"}, res.ScreenshotURL)

	calls := 0
	res, err = newAPIScraper(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return makeResp(req, 200, "application/json", `{"code":"MIDV-001","works":[{"code":"MIDV-001~1509","base_code":"MIDV-001"}]}`), nil
	}), 1, 0).Search(context.Background(), "MIDV-001")
	require.Nil(t, res)
	require.Error(t, err)
	assert.Equal(t, 2, calls)

	for _, tc := range []struct {
		id, ct, body, retryAfter, wantMsg string
		status                            int
		wantKind                          models.ScraperErrorKind
	}{
		{"IPX-535", "text/html; charset=utf-8", `<!doctype html><html><script>{"a":1}</script></html>`, "", "unexpected HTML response", 200, ""},
		{"IPX-535", "", `<!doctype html><html><body>app shell</body></html>`, "", "unexpected HTML response", 200, ""},
		{"MISSING-999", "application/problem+json", `{"title":"Not Found","status":404,"detail":"movie not found"}`, "", "", 404, models.ScraperErrorKindNotFound},
		{"IPX-535", "application/problem+json", `{"title":"Too Many Requests","status":429,"detail":"lookup rate limit exceeded"}`, "60", "lookup rate limit exceeded", 429, ""},
		{"IPX-535", "application/problem+json", `{"title":"Unavailable","detail":"catalog maintenance"}`, "", "catalog maintenance", 200, ""},
		{"IPX-535", "application/problem+json", `{"title":"Service Unavailable","status":503}`, "", "Service Unavailable", 503, ""},
		{"IPX-535", "application/json", `{}`, "", "", 200, models.ScraperErrorKindNotFound},
	} {
		res, err := newAPIScraper(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			r := makeResp(req, tc.status, tc.ct, tc.body)
			if tc.retryAfter != "" {
				r.Header.Set("Retry-After", tc.retryAfter)
			}
			return r, nil
		}), 1, 0).Search(context.Background(), tc.id)
		require.Nil(t, res)
		require.Error(t, err)
		if tc.wantKind != "" {
			assertErrKind(t, err, tc.wantKind)
		} else if tc.status != 200 {
			se, ok := models.AsScraperError(err)
			require.True(t, ok)
			assert.Equal(t, tc.status, se.StatusCode)
			assert.Contains(t, se.Message, tc.wantMsg)
		} else {
			assert.Contains(t, err.Error(), tc.wantMsg)
		}
	}
	assert.Empty(t, (*apiResponse)(nil).errorMessage())
}

func TestRetryAfterAndPollWait(t *testing.T) {
	now := time.Date(2026, 11, 29, 7, 30, 0, 0, time.UTC)
	for in, want := range map[string]time.Duration{"3": 3 * time.Second, "0": 0, "-5": 0, "": 0, "invalid": 0, now.Add(5 * time.Second).Format(http.TimeFormat): 5 * time.Second, now.Add(-5 * time.Second).Format(http.TimeFormat): 0} {
		assert.Equal(t, want, parseRetryAfter(in, now), in)
	}
	assert.Zero(t, (&scraper{}).pollWaitDuration(3*time.Second))
	s := &scraper{pollInterval: 1500 * time.Millisecond}
	assert.Equal(t, []time.Duration{1500 * time.Millisecond, minRetryAfterDelay, 3 * time.Second, maxRetryAfterDelay},
		[]time.Duration{s.pollWaitDuration(0), s.pollWaitDuration(500 * time.Millisecond), s.pollWaitDuration(3 * time.Second), s.pollWaitDuration(60 * time.Second)})
}

func TestPayloadAndHelpers(t *testing.T) {
	for _, tt := range []struct {
		entries []actressPayload
		wantLen int
	}{
		{[]actressPayload{{Name: "Alice Johnson", ImageURL: "a"}}, 1}, {[]actressPayload{{Name: "山田花子", ImageURL: "b"}}, 1},
		{[]actressPayload{{Name: "Alice"}, {Name: "Bob"}}, 2}, {[]actressPayload{{Name: "Alice", ImageURL: "a"}, {Name: "Alice", ImageURL: "b"}}, 1},
		{[]actressPayload{}, 0}, {[]actressPayload{{Name: ""}, {Name: "Valid"}}, 1},
	} {
		assert.Len(t, parseActresses(tt.entries, defaultBaseURL), tt.wantLen)
	}
	for _, tt := range []struct {
		payload *moviePayload
		src, fb string
	}{
		{&moviePayload{Code: "IPX-535", BaseCode: "IPX-535", Title: "T", Description: "D", ReleaseDate: "2024-01-15", Directors: []namedEntity{{Name: "Dir"}}, Makers: []namedEntity{{Name: "Mk"}}, Labels: []namedEntity{{Name: "Lb"}}, Genres: []namedEntity{{Name: "G"}}, Actresses: []actressPayload{{Name: "A", ImageURL: "https://example.com/a.jpg"}}, Cover: &coverPayload{URL: "https://example.com/c.jpg", ThumbURL: "https://example.com/t.jpg"}, SampleImages: []string{"https://example.com/s1.jpg"}, Review: &reviewPayload{Average: 4.5, Count: 10}, Products: []productPayload{{ContentID: "ipx00535", Preferred: true}}}, defaultBaseURL + "/api/v1/movies/IPX-535", "IPX535"},
		{nil, defaultBaseURL + "/search?q=IPX535", "IPX535"}, {&moviePayload{}, defaultBaseURL + "/movies/EMPTY", "FALLBACK-ID"},
		{&moviePayload{Code: "IPX-535", BaseCode: "IPX-535", Title: "T", Review: &reviewPayload{}}, defaultBaseURL + "/api/v1/movies/IPX-535", "IPX535"},
		{&moviePayload{Code: "IPX-535", BaseCode: "IPX-535", Title: "T"}, defaultBaseURL + "/api/v1/movies/IPX-535", "IPX535"},
	} {
		res := payloadToResult(tt.payload, tt.src, tt.fb, nil)
		require.NotNil(t, res)
		assert.Equal(t, "libredmm", res.Source)
		if tt.payload != nil && tt.payload.BaseCode != "" {
			assert.Equal(t, tt.payload.BaseCode, res.ID)
		}
	}
	fb := payloadToResult(&moviePayload{Code: "ABC-001", Title: "FB", Cover: &coverPayload{ThumbURL: "https://example.com/thumb.jpg"}, SampleImagesSmall: []string{"https://pics.dmm.co.jp/digital/video/abc00001/abc00001-1.jpg"}, Products: []productPayload{{Preferred: true}, {ContentID: "abc00001"}}}, defaultBaseURL+"/api/v1/movies/ABC-001", "ABC-001", nil)
	assert.Equal(t, "abc00001", fb.ContentID)
	assert.Equal(t, "https://example.com/thumb.jpg", fb.CoverURL)
	assert.Equal(t, []string{"https://pics.dmm.co.jp/digital/video/abc00001/abc00001jp-1.jpg"}, fb.ScreenshotURL)

	assert.Equal(t, defaultBaseURL+"/movies/MIDV-001~1509", toMovieWebURL(defaultBaseURL+"/api/v1/movies/MIDV-001~1509", "MIDV-001~1509"))
	assert.Equal(t, defaultBaseURL+"/movies/IPX%20535", toMovieWebURL(defaultBaseURL+"/api/v1/movies/IPX%20535", "IPX 535"))
	assert.Equal(t, defaultBaseURL+"/movies/IPX-535", toMovieWebURL(defaultBaseURL+"/api/v1/movies/IPX-535", ""))
	gotNorm, _ := normalizeMovieURL(defaultBaseURL+"/api/v1/movies/IPX-535", defaultBaseURL)
	assert.Equal(t, defaultBaseURL+"/api/v1/movies/IPX-535", gotNorm)
	for _, raw := range []string{defaultBaseURL + "/movies/.json", defaultBaseURL + "/cid/.json"} {
		g, ok := normalizeMovieURL(raw, defaultBaseURL)
		require.False(t, ok)
		require.Empty(t, g)
	}
	for _, tc := range [][2]string{{defaultBaseURL + "/api/v1/movies/IPX-535", "IPX-535"}, {"https://libredmm.com/movies/IPX-535", "IPX-535"}, {"https://libredmm.com/movies/IPX-535.json", "IPX-535"}, {"", ""}, {"https://example.com/", ""}, {defaultBaseURL + "/?cid=%zz", "%zz"}} {
		assert.Equal(t, tc[1], extractIDFromURL(tc[0]), tc[0])
	}
	assert.Equal(t, "http://%", stripJSONSuffix("http://%.json"))
	assert.Equal(t, "https://example.com", toHTTPS("http://example.com"))
	assert.Equal(t, "https://example.com", toHTTPS("https://example.com"))
	assert.Nil(t, parseReleaseDate("not-a-date"))
	assert.Len(t, dedupeResolvedURLs([]string{"https://example.com/1.jpg", "https://example.com/1.jpg", "https://example.com/2.jpg", ""}, "https://base.com"), 2)
	assert.Equal(t, []string{"hello", "world"}, dedupeStrings([]string{"  hello  ", "hello", "world", "", "  "}))
	for _, tc := range [][2]string{{"\x1b[31mHello\x1b[0m", "Hello"}, {"normal", "normal"}, {"\x1bGarbage{\"k\":\"v\"}", "{\"k\":\"v\"}"}, {"prefix\x1b[0m{\"k\":\"v\"}", "{\"k\":\"v\"}"}} {
		assert.Equal(t, tc[1], stripANSICodes(tc[0]))
	}
	for _, tc := range [][3]string{{defaultBaseURL + "/movies/%zz", "", "FIX-001"}, {defaultBaseURL + "/movies/url-id.json", "", "url-id"}, {defaultBaseURL + "/movies/%zz", "PAY-002", "PAY-002"}} {
		p := &moviePayload{Title: "Fixture title", Description: "Fixture description", RuntimeMinutes: 90, BaseCode: tc[1]}
		before, calls := *p, 0
		res := PayloadToResult(p, tc[0], "FIX-001", &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			return nil, fmt.Errorf("unexpected request: %s", r.URL)
		})})
		assert.Equal(t, []string{tc[2], tc[2], "ja"}, []string{res.ID, res.ContentID, res.Language})
		require.Equal(t, before, *p)
		require.Zero(t, calls)
	}
}

func TestScraperMethodsAndProxies(t *testing.T) {
	settings := models.ScraperSettings{Enabled: true, BaseURL: defaultBaseURL}
	s := newScraper(&settings, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "libredmm", s.Name())
	for _, tt := range []struct {
		in, want string
		ok       bool
	}{
		{defaultBaseURL + "/movies/IPX-535", defaultBaseURL + "/api/v1/movies/IPX-535", true},
		{defaultBaseURL + "/search?q=IPX535", defaultBaseURL + "/api/v1/movies/IPX535", true},
		{"https://www.mgstage.com/product/MIDE-123", "", false}, {"IPX535", "", false}, {"", "", false},
	} {
		got, ok := s.ResolveSearchQuery(tt.in)
		assert.Equal(t, tt.ok, ok)
		assert.Equal(t, tt.want, got)
	}
	for _, tt := range []struct {
		url, want string
		wantErr   bool
	}{
		{"https://libredmm.com/movies/ABC-123", "ABC-123", false}, {"https://libredmm.com/movies/ABC-123.json", "ABC-123", false},
		{"https://libredmm.com/cid/ABC-123", "ABC-123", false}, {"https://libredmm.com/search?q=ABC-123", "ABC-123", false},
		{"://not-a-url", "", true}, {"https://libredmm.com/", "", true},
	} {
		id, err := s.ExtractIDFromURL(tt.url)
		assert.Equal(t, tt.wantErr, err != nil, tt.url)
		if !tt.wantErr {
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
	for host, want := range map[string]bool{"libredmm.com": true, "www.libredmm.com": true, "example.com": false, "": false} {
		dl, _, got := sp.ResolveDownloadProxyForHost(host)
		assert.Equal(t, want, got, host)
		if host == "libredmm.com" {
			assert.Equal(t, dlProxy, dl)
		}
	}

	var dlHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dlHits.Add(1)
		w.WriteHeader(404)
	}))
	defer srv.Close()
	global := &models.ProxyConfig{Enabled: true, DefaultProfile: "dl", Profiles: map[string]models.ProxyProfile{"dl": {URL: srv.URL}}}
	reg := scraperutil.NewScraperRegistry()
	Register(reg)
	ctor, ok := reg.GetScraperConstructor("libredmm")
	require.True(t, ok)
	sc, err := ctor(scraperutil.ScraperDeps{Settings: models.ScraperSettings{Enabled: true, Proxy: &models.ProxyConfig{Enabled: false}}, GlobalProxy: global, DownloadProxy: dlProxy})
	require.NoError(t, err)
	ls := sc.(*scraper)
	require.Same(t, ls.mediaClient, ls.mediaHTTPClient())
	_, _ = ls.mediaHTTPClient().R().SetContext(context.Background()).Head("http://127.0.0.1:1/ss.jpg")
	ls2 := newScraper(&models.ScraperSettings{Enabled: true, Proxy: &models.ProxyConfig{Enabled: false}, DownloadProxy: dlProxy}, global, models.FlareSolverrConfig{})
	require.NotNil(t, ls2.mediaClient)
	_, _ = ls2.mediaHTTPClient().R().SetContext(context.Background()).Head("http://127.0.0.1:1/ss.jpg")
	assert.Equal(t, int32(2), dlHits.Load())

	calls := 0
	guard := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	t.Cleanup(func() { require.NoError(t, guard.Close()) })
	guard.Client.SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) { calls++; return nil, errors.New("unexpected") }))
	for _, tc := range []struct {
		fn      func() (*models.ScraperResult, error)
		wantErr string
	}{
		{func() (*models.ScraperResult, error) {
			return guard.ScrapeURL(context.Background(), defaultBaseURL+"/movies/.json")
		}, "movie ID cannot be empty"},
		{func() (*models.ScraperResult, error) {
			return guard.ScrapeURL(context.Background(), "https://libredmm.com/")
		}, "failed to extract ID from URL"},
		{func() (*models.ScraperResult, error) { return guard.Search(context.Background(), "") }, ""},
		{func() (*models.ScraperResult, error) {
			return guard.ScrapeURL(context.Background(), "https://example.com/movies/IPX-535")
		}, "not handled"},
	} {
		res, e := tc.fn()
		require.Nil(t, res)
		require.Error(t, e)
		if tc.wantErr != "" {
			require.ErrorContains(t, e, tc.wantErr)
		}
	}
	require.Zero(t, calls)
	off := models.ScraperSettings{BaseURL: "https://libredmm.com"}
	_, err = newScraper(&off, nil, models.FlareSolverrConfig{}).ScrapeURL(context.Background(), "https://libredmm.com/movies/IPX-535")
	require.ErrorContains(t, err, "disabled")
	_, err = newScraper(&off, nil, models.FlareSolverrConfig{}).Search(context.Background(), "IPX-535")
	require.ErrorContains(t, err, "disabled")

	badJSON := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = fmt.Fprint(w, `not json`) }))
	defer badJSON.Close()
	st := models.ScraperSettings{Enabled: true, BaseURL: badJSON.URL}
	_, err = newScraper(&st, nil, models.FlareSolverrConfig{}).Search(context.Background(), "IPX-535")
	require.ErrorContains(t, err, "failed to parse JSON")
}

func TestFilterPlaceholderScreenshots(t *testing.T) {
	placeholder := posterPNG(t, 1, 1)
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
			w.WriteHeader(405)
		}
	}))
	defer srv.Close()
	target, err := url.Parse(srv.URL)
	require.NoError(t, err)
	st := models.ScraperSettings{Enabled: true, BaseURL: srv.URL, PlaceholderThresholdKB: 10, ExtraPlaceholderHashes: []string{fmt.Sprintf("%x", hash)}}
	s := newScraper(&st, nil, models.FlareSolverrConfig{})
	base := srv.Client().Transport
	s.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme == target.Scheme && req.URL.Host == target.Host {
			return base.RoundTrip(req)
		}
		return nil, fmt.Errorf("unexpected URL: %s", req.URL)
	}))
	res := &models.ScraperResult{ScreenshotURL: []string{srv.URL + "/large-z.png", srv.URL + "/placeholder.png", srv.URL + "/large-a.png", srv.URL + "/large-z.png"}}
	s.filterPlaceholderScreenshotsCtx(context.Background(), res)
	assert.Equal(t, []string{srv.URL + "/large-z.png", srv.URL + "/large-a.png", srv.URL + "/large-z.png"}, res.ScreenshotURL)
	assert.Equal(t, int32(4), headReqs.Load())
	assert.Equal(t, int32(1), getReqs.Load())
}

func TestPollingContracts(t *testing.T) {
	for _, budget := range []int{0, -1} {
		for _, method := range []string{"Search", "ScrapeURL"} {
			synctest.Test(t, func(t *testing.T) {
				var reqs atomic.Int32
				var reqURL string
				s := newAPIScraper(roundTripFunc(func(req *http.Request) (*http.Response, error) {
					reqs.Add(1)
					reqURL = req.URL.String()
					return makeResp(req, 202, "application/json", `{"err":"queued"}`), nil
				}), budget, time.Hour)
				call, input := pollTarget(s, method)
				started := time.Now()
				res, err := call(t.Context(), input)
				require.Nil(t, res)
				require.EqualError(t, err, "LibreDMM is still queued for abc00123")
				require.Equal(t, int32(1), reqs.Load())
				require.Equal(t, defaultBaseURL+"/api/v1/movies/abc00123", reqURL)
				require.Equal(t, started, time.Now())
			})
		}
	}
	for _, failed := range []bool{false, true} {
		calls, unavailable := 0, errors.New("fixture transport unavailable")
		s := newAPIScraper(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if failed && calls == 2 {
				return nil, unavailable
			}
			return makeResp(r, 202, "application/json", `{}`), nil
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
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	readDone, calls := make(chan struct{}), 0
	ps := newAPIScraper(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 202, Header: make(http.Header), Request: req, Body: &closeSignalBody{Reader: strings.NewReader(`{"err":"queued"}`), closed: readDone}}, nil
	}), 2, time.Hour)
	done := make(chan error, 1)
	go func() { _, err := ps.ScrapeURL(ctx, defaultBaseURL+"/movies/abc00123"); done <- err }()
	<-readDone
	cancel()
	require.Equal(t, context.Canceled, <-done)
	require.Equal(t, 1, calls)

	cases := []struct {
		statuses []int
		body     string
		wantErr  error
	}{
		{[]int{202, 200}, `{"movie":{"code":"abc00123","base_code":"abc00123","title":"Resolved"}}`, nil},
		{[]int{202, 202, 202}, `{}`, fmt.Errorf("LibreDMM is still processing for abc00123")},
		{[]int{202, 202, 202}, `{"err":" queued "}`, fmt.Errorf("LibreDMM is still queued for abc00123")},
		{[]int{200}, `{"err":" broken "}`, fmt.Errorf("LibreDMM returned error: broken")},
		{[]int{404}, `{}`, models.NewScraperNotFoundError("LibreDMM", "movie abc00123 not found on LibreDMM")},
		{[]int{502}, `{}`, models.NewScraperStatusError("LibreDMM", 502, "LibreDMM is temporarily unavailable (HTTP 502 Bad Gateway; host may be down)")},
		{[]int{502}, `{"err":" down "}`, models.NewScraperStatusError("LibreDMM", 502, "LibreDMM is temporarily unavailable (HTTP 502 Bad Gateway; host may be down): down")},
		{[]int{418}, `{}`, models.NewScraperStatusError("LibreDMM", 418, "LibreDMM returned status code 418")},
		{[]int{418}, `{"err":" teapot "}`, models.NewScraperStatusError("LibreDMM", 418, "LibreDMM returned status code 418: teapot")},
	}
	for _, method := range []string{"Search", "ScrapeURL"} {
		for _, tc := range cases {
			synctest.Test(t, func(t *testing.T) {
				reqs := 0
				s := newAPIScraper(roundTripFunc(func(req *http.Request) (*http.Response, error) {
					require.Less(t, reqs, len(tc.statuses))
					status := tc.statuses[reqs]
					reqs++
					return makeResp(req, status, "", tc.body), nil
				}), 3, time.Hour)
				call, input := pollTarget(s, method)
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
		}
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			n := 0
			s := newAPIScraper(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				n++
				return makeResp(req, 202, "", `{}`), nil
			}), 3, time.Hour)
			call, input := pollTarget(s, method)
			ch := make(chan error, 1)
			go func() { _, err := call(ctx, input); ch <- err }()
			synctest.Wait()
			require.Equal(t, 1, n)
			cancel()
			require.Equal(t, context.Canceled, <-ch)
			s.RateLimiter = ratelimit.NewLimiter(time.Hour)
			_, err := call(ctx, input)
			require.EqualError(t, err, "failed to query LibreDMM: context canceled")
			require.Equal(t, 1, n)
		})
	}
}
