package javdb

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const countryNotice = `Due to copyright restrictions, access to this site is prohibited in the country where your internet is located.`

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type staticRT struct{ responses map[string]string }

func (s *staticRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if body, ok := s.responses[req.URL.String()]; ok {
		return htmlResp(req, http.StatusOK, body), nil
	}
	return htmlResp(req, http.StatusNotFound, "not found"), nil
}

func htmlResp(req *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}
}

func mustDoc(t *testing.T, raw string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(raw))
	require.NoError(t, err)
	return doc
}

func newJDB(baseURL string, rt http.RoundTripper) *scraper {
	c := resty.New()
	if rt != nil {
		c.SetTransport(rt)
	}
	return &scraper{BaseScraper: scraperutil.BaseScraper{Client: c, Enabled: true, BaseURL: baseURL, RateLimiter: ratelimit.NewLimiter(0), Settings: models.ScraperSettings{Enabled: true}}}
}

func newMapJDB(responses map[string]string) *scraper {
	return newJDB("https://javdb.test", &staticRT{responses: responses})
}

func slugOf(id string) string {
	return strings.ToLower(strings.NewReplacer("-", "", "_", "").Replace(id))
}

func searchPage(ids ...string) string {
	var b strings.Builder
	b.WriteString(`<html><body><div class="movie-list">`)
	for _, id := range ids {
		b.WriteString(`<div class="item"><a href="/v/` + slugOf(id) + `"><div class="video-title"><strong>` + id + `</strong> Some Title</div><div class="uid">` + id + `</div></a></div>`)
	}
	return b.String() + `</div></body></html>`
}

func detailPage(id string) string {
	return `<html><body><h2 class="title is-4"><strong>` + id + `</strong> Some Title</h2><div class="movie-panel-info"><div class="panel-block"><strong>日期:</strong><span class="value">2024-01-02</span></div></div></body></html>`
}

func digitSeriesJDB(query string, cards []string, detail string) *scraper {
	m := map[string]string{"https://javdb.test/search?q=" + url.QueryEscape(query) + "&f=all": searchPage(cards...)}
	for _, c := range cards {
		m["https://javdb.test/v/"+slugOf(c)] = detailPage(detail)
	}
	return newMapJDB(m)
}

func actressNames(list []models.ActressInfo) []string {
	out := make([]string, len(list))
	for i, a := range list {
		out[i] = a.JapaneseName
	}
	return out
}

func requireCountryBlocked(t *testing.T, err error) {
	t.Helper()
	se, ok := models.AsScraperError(err)
	require.True(t, ok && se.Kind == models.ScraperErrorKindBlocked && se.StatusCode == 200 && !se.Retryable && !se.Temporary, "got %v", err)
	require.Contains(t, se.Message, "country")
}

func TestResolveDownloadProxyForHost(t *testing.T) {
	dpIn := &models.ProxyConfig{Enabled: true, Profile: "download", Profiles: map[string]models.ProxyProfile{"download": {URL: "http://download.example:8080"}}}
	opIn := &models.ProxyConfig{Enabled: true, Profile: "override", Profiles: map[string]models.ProxyProfile{"override": {URL: "http://override.example:8080"}}}
	s := &scraper{BaseScraper: scraperutil.BaseScraper{Settings: models.ScraperSettings{DownloadProxy: dpIn, Proxy: opIn}}}
	for _, tc := range []struct {
		host string
		ok   bool
	}{{"img.jdbstatic.com", true}, {"javdb.com", true}, {"example.com", false}} {
		dp, op, ok := s.ResolveDownloadProxyForHost(tc.host)
		require.Equal(t, tc.ok, ok, tc.host)
		if tc.ok {
			require.True(t, reflect.DeepEqual(dp, dpIn) && reflect.DeepEqual(op, opIn), tc.host)
		} else {
			require.True(t, dp == nil && op == nil, tc.host)
		}
	}
}

func TestFindDetailURL_Fallbacks(t *testing.T) {
	s := newMapJDB(map[string]string{"https://javdb.test/search?q=XYZ-999&f=all": `<html><body><div class="movie-list"><div class="item"><a href="/v/fallback"><div class="video-title">Other Title</div></a></div></div></body></html>`})
	got, _, err := s.findDetailSelectionCtx(context.Background(), "XYZ-999")
	require.NoError(t, err)
	require.Equal(t, "https://javdb.test/v/fallback", got)
	_, _, err = newMapJDB(map[string]string{"https://javdb.test/search?q=XYZ-999&f=all": `<html><body><div class="movie-list"></div></body></html>`}).findDetailSelectionCtx(context.Background(), "XYZ-999")
	se, ok := models.AsScraperError(err)
	require.True(t, ok && se.Kind == models.ScraperErrorKindNotFound)
}

func TestSearch_DisabledAndSuccess(t *testing.T) {
	_, err := newScraper(&models.ScraperSettings{Enabled: false}, &models.ProxyConfig{}, models.FlareSolverrConfig{}).Search(context.Background(), "IPX-123")
	require.ErrorContains(t, err, "disabled")
	const detailHTML = `<html><head><title>IPX-123 Test Movie Title - JavDB</title></head><body><h2 class="title is-4"><strong>IPX-123</strong> Test Movie Title</h2><div class="column-video-cover"><img class="video-cover" src="//img.example.com/cover.jpg" /></div><div class="movie-panel-info"><div class="panel-block"><strong>番號:</strong><span class="value">IPX-123</span></div><div class="panel-block"><strong>日期:</strong><span class="value">2024-01-02</span></div><div class="panel-block"><strong>時長:</strong><span class="value">120分鐘</span></div><div class="panel-block"><strong>導演:</strong><span class="value"><a>Director Name</a></span></div><div class="panel-block"><strong>片商:</strong><span class="value"><a>Maker Name</a></span></div><div class="panel-block"><strong>發行:</strong><span class="value"><a>Label Name</a></span></div><div class="panel-block"><strong>系列:</strong><span class="value"><a>Series Name</a></span></div><div class="panel-block"><strong>演員:</strong><span class="value"><a>Actress One</a><a>Actress Two</a></span></div><div class="panel-block"><strong>類別:</strong><span class="value"><a>Drama</a><a>Schoolgirl</a></span></div><div class="panel-block"><strong>評分:</strong><span class="value">4.1分 (123人評價)</span></div></div><span itemprop="description">This is a test description.</span><div class="tile-images preview-images"><a href="//img.example.com/shot1.jpg"><img src="//img.example.com/thumb1.jpg" /></a><a href="https://img.example.com/shot2.jpg"><img src="https://img.example.com/thumb2.jpg" /></a></div><video id="preview-video"><source src="//video.example.com/trailer.mp4" /></video></body></html>`
	res, err := newMapJDB(map[string]string{"https://javdb.test/search?q=IPX-123&f=all": searchPage("IPX-123"), "https://javdb.test/v/ipx123": detailHTML}).Search(context.Background(), "IPX-123")
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, "javdb", res.Source)
	assert.Equal(t, "IPX-123", res.ID)
	assert.Equal(t, "IPX-123", res.ContentID)
	assert.Equal(t, "Test Movie Title", res.Title)
	assert.Equal(t, "This is a test description.", res.Description)
	assert.Equal(t, 120, res.Runtime)
	assert.Equal(t, "Director Name", res.Director)
	assert.Equal(t, "Maker Name", res.Maker)
	assert.Equal(t, "Label Name", res.Label)
	assert.Equal(t, "Series Name", res.Series)
	assert.Equal(t, "https://img.example.com/cover.jpg", res.CoverURL)
	assert.True(t, res.ShouldCropPoster)
	assert.Equal(t, "https://video.example.com/trailer.mp4", res.TrailerURL)
	assert.Len(t, res.ScreenshotURL, 2)
	assert.Len(t, res.Genres, 2)
	require.Len(t, res.Actresses, 2)
	assert.Zero(t, res.Actresses[0].DMMID)
	assert.Zero(t, res.Actresses[1].DMMID)
	require.NotNil(t, res.ReleaseDate)
	assert.Equal(t, "2024-01-02", res.ReleaseDate.Format("2006-01-02"))
	require.NotNil(t, res.Rating)
	assert.InDelta(t, 8.2, res.Rating.Score, 0.001)
	assert.Equal(t, 123, res.Rating.Votes)
}

func TestSearch_CastFiltering(t *testing.T) {
	for _, tc := range []struct{ name, panel, want string }{
		{"filters male actors", `<div class="panel-block"><strong>Actor(s):</strong><span class="value"><span><a title="female">Correct Actress</a> ♀</span><span><a title="male">Wrong Male 1</a> ♂</span><span><a class="gender-male">Wrong Male 2</a></span></span></div>`, "Correct Actress"},
		{"prefers female row", `<div class="panel-block"><strong>女優:</strong><span class="value"><a>河合あすな</a></span></div><div class="panel-block"><strong>演員:</strong><span class="value"><a>タツ</a><a>小田切ジュン</a><a>石川サダフミ</a><a>河合あすな</a></span></div>`, "河合あすな"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := newMapJDB(map[string]string{
				"https://javdb.test/search?q=ABP-880&f=all": searchPage("ABP-880"),
				"https://javdb.test/v/abp880":               `<html><body><h2 class="title is-4"><strong>ABP-880</strong> Mix Cast</h2><div class="movie-panel-info">` + tc.panel + `</div></body></html>`,
			}).Search(context.Background(), "ABP-880")
			require.NoError(t, err)
			require.Len(t, res.Actresses, 1)
			assert.Equal(t, tc.want, res.Actresses[0].JapaneseName)
		})
	}
}

func TestActorAndImageHelpers(t *testing.T) {
	for _, tc := range []struct{ href, want string }{
		{"/actors/abc", "abc"}, {"/actors/abc?t=1", "abc"}, {"/actors/abc/", "abc"},
		{"https://javdb.com/actors/abc", "abc"}, {"//javdb.com/actors/abc", "abc"}, {"https://javdb575.com/actors/abc", "abc"},
		{"/tags/abc", ""}, {"", ""}, {"http://%zz/actors/abc?x=1", ""},
	} {
		assert.Equal(t, tc.want, javdbActorIDFromLink(mustDoc(t, `<a href="`+tc.href+`">x</a>`).Find("a").First()), tc.href)
	}
	for _, tc := range []struct{ raw, want string }{
		{"https://c0.jdbstatic.com/a.jpg", "https://c0.jdbstatic.com/a.jpg"}, {"//c0.jdbstatic.com/a.jpg", "https://c0.jdbstatic.com/a.jpg"},
		{"/avatars/ab/abc.jpg", "https://javdb.com/avatars/ab/abc.jpg"}, {"/img/blank.gif", ""},
		{"https://javdb.com/img/placeholder.png", ""}, {"data:image/gif;base64,R0lGOD", ""}, {"  ", ""}, {"relative/avatar.jpg", ""},
	} {
		assert.Equal(t, tc.want, javdbAbsoluteImageURL(tc.raw), tc.raw)
	}
	assert.False(t, hasExplicitFemaleMarker(nil))
	for _, tc := range []struct {
		html string
		want bool
	}{
		{`<a href="/actors/x">name</a>`, false}, {`<a class="actor-male" href="/actors/x">name</a>`, false},
		{`<a class="actor-female" href="/actors/x">name</a>`, true}, {`<a data-gender="female" href="/actors/x">name</a>`, true}, {`<a title="女優" href="/actors/x">name</a>`, true},
	} {
		assert.Equal(t, tc.want, hasExplicitFemaleMarker(mustDoc(t, tc.html).Find("a").First()), tc.html)
	}
	assert.False(t, adjacentTextHasMaleToken(nil, true))
	assert.False(t, adjacentTextHasMaleToken(nil, false))
	assert.Equal(t, "", genderHintForAnchor(nil, nil))
	div := mustDoc(t, `<div class="test-class" id="test-id">content</div>`).Find("div").First()
	require.Equal(t, 1, div.Length())
	assert.Equal(t, "test-class", nodeAttr(div.Nodes[0], "class"))
	assert.Equal(t, "test-id", nodeAttr(div.Nodes[0], "id"))
	assert.Equal(t, "", nodeAttr(div.Nodes[0], "nonexistent"))
	assert.Nil(t, parseRating(""))
	assert.Nil(t, parseRating("0分 (0人評價)"))
	assert.False(t, hasDetailMetadata(nil, "ABC-123"))
	assert.Equal(t, "Plain Text Only", extractFirstText(mustDoc(t, `<div>Plain Text Only</div>`).Find("div")))
	for _, tc := range []struct{ in, want string }{{"IPX005", "IPX5"}, {"IPX000", "IPX0"}, {"IPX", "IPX"}, {"IPX005A", "IPX5A"}} {
		assert.Equal(t, tc.want, trimNumericPadding(tc.in))
	}
	for _, tc := range []struct {
		in   string
		want bool
	}{{"28123", true}, {"0", true}, {"", false}, {"PPV535", false}, {"28 123", false}} {
		assert.Equal(t, tc.want, allDigits(tc.in))
	}
	assert.Equal(t, idMatchExact, idMatchRank("ABC-123", "ABC123"))
	assert.Equal(t, idMatchNormalized, idMatchRank("ABC00123", "ABC123"))
	assert.Equal(t, idMatchNone, idMatchRank("ABC-123", "XYZ-456"))
	for _, tc := range []struct {
		in   string
		want int
	}{{"120 min", 120}, {"90", 90}, {"", 0}, {"no runtime", 0}} {
		assert.Equal(t, tc.want, parseRuntime(tc.in))
	}
	for _, tc := range []struct{ in, want string }{{"AB123C", "AB123"}, {"AB123", "AB123"}, {"AB12", "AB12"}, {"A", "A"}, {"AB123AB", "AB123AB"}} {
		assert.Equal(t, tc.want, trimVariantSuffix(tc.in))
	}
}

func TestExtractActressesAndMediaEdges(t *testing.T) {
	a := extractActresses(mustDoc(t, `<div class="value"><a href="/actors/xyz"><img data-src="//c0.jdbstatic.com/avatars/xy/xyz.jpg" src="data:image/gif;base64,R0lGOD">Yui</a></div>`).Find(".value").First())
	require.Len(t, a, 1)
	assert.Equal(t, "https://c0.jdbstatic.com/avatars/xy/xyz.jpg", a[0].ThumbURL)
	a = extractActresses(mustDoc(t, `<span class="value"><strong class="symbol female">♀</strong><a href="/a/1">Female Actress</a><strong class="symbol male">♂</strong><a href="/a/2">Male Actor</a></span>`).Find(".value").First())
	require.Len(t, a, 1)
	assert.Equal(t, "Female Actress", a[0].JapaneseName)
	assert.Nil(t, extractActresses(mustDoc(t, `<span class="value"></span>`).Find(".value").First()))
	assert.True(t, isLikelyMaleActorLink(mustDoc(t, `<div>♂<a href="/a/1">Actor</a></div>`).Find("a").First()))
	for _, tc := range []struct {
		html    string
		forward bool
		want    string
	}{
		{`<span><a href="/a/1">Actress</a><strong class="other">text</strong></span>`, true, ""},
		{`<span><strong class="symbol">♀</strong><a href="/a/1">Actress</a></span>`, false, "female"},
		{`<span><a href="/a/1">Actor</a><strong class="symbol">♂</strong></span>`, true, "male"},
	} {
		got, _ := scanSymbolSiblingUsed(mustDoc(t, tc.html).Find("a").First().Nodes[0], tc.forward, nil)
		assert.Equal(t, tc.want, got)
	}
	assert.Equal(t, []string{"https://javdb.com/one.jpg", "https://javdb.com/two.jpg"}, extractScreenshotURLs(mustDoc(t, `<div class="preview-images"><a href="/one.jpg"></a><a href="/one.jpg"></a><a href=""></a><a href="/two.jpg"></a></div>`), "https://javdb.com"))
	assert.Equal(t, []string{"https://img.example.com/shot1.jpg"}, extractScreenshotURLs(mustDoc(t, `<div class="tile-images preview-images"><a href="https://javdb.com/login"><img src="https://img.example.com/thumb1.jpg" /></a><a href="https://img.example.com/shot1.jpg"><img src="https://img.example.com/thumb1.jpg" /></a></div>`), "https://javdb.com"))
	assert.Equal(t, []string{"https://img.example.com/lazy1.jpg"}, extractScreenshotURLs(mustDoc(t, `<div class="preview-images"><img data-original="https://img.example.com/lazy1.jpg" /></div>`), "https://javdb.com"))
	require.Equal(t, []string{"first", "second", "未知"}, extractStringList(mustDoc(t, `<div>first, --, second / 未知</div>`).Find("div")))
	require.Nil(t, extractStringList(mustDoc(t, `<div>none, --</div>`).Find("div")))
	require.Len(t, extractActresses(mustDoc(t, `<div><a> </a><a href="/actors/a">花子</a><a href="/actors/a">花子</a></div>`).Find("div")), 1)
	require.False(t, isNotAvailableValue(""))
	plain := mustDoc(t, `<div id="cast">春子 <span>、夏子</span> / 春子, 夏子</div>`).Find("#cast")
	require.Equal(t, []models.ActressInfo{{JapaneseName: "春子"}, {JapaneseName: "夏子"}}, extractActresses(plain))
	require.Equal(t, "春子 、夏子 / 春子, 夏子", nodeText(plain.Get(0)))
	require.Empty(t, nodeText(nil))
}

func TestBatch6_CookieStoreDedupAndConcurrentRequests(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Cookie"))
		mu.Unlock()
		_, _ = w.Write([]byte("<html><title>OK</title></html>"))
	}))
	defer srv.Close()
	s := newJDB(srv.URL, nil)
	s.cookies.Store(nil)
	assert.Nil(t, s.cookies.Snapshot())
	s.cookies.Store([]http.Cookie{{Name: "cf_clearance", Value: "v1"}, {Name: "", Value: "ignored"}})
	s.cookies.Store([]http.Cookie{{Name: "cf_clearance", Value: "v2"}, {Name: "over18", Value: "1"}})
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(3)
		go func() { defer wg.Done(); s.cookies.Store([]http.Cookie{{Name: "cf_clearance", Value: "v3"}}) }()
		go func() {
			defer wg.Done()
			h, e := s.fetchPageCtx(context.Background(), srv.URL+"/v/abc")
			assert.NoError(t, e)
			assert.Contains(t, h, "OK")
		}()
		go func() {
			defer wg.Done()
			h, e := s.fetchPageDirectCtx(context.Background(), srv.URL+"/v/def")
			assert.NoError(t, e)
			assert.Contains(t, h, "OK")
		}()
	}
	wg.Wait()
	assert.Empty(t, s.Client.Cookies)
	assert.Len(t, s.cookies.Snapshot(), 2)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, seen, 12)
	for _, h := range seen {
		assert.Contains(t, h, "cf_clearance=")
		assert.Contains(t, h, "over18=1")
	}
}

func TestBatch6_FetchPageDirectResponsePreservesCauseAndRedactsURL(t *testing.T) {
	s := &scraper{}
	urlErr := &url.Error{Op: "Get", URL: "https://user:secretpass@javdb.com/v/abc?token=supersecret", Err: errors.New("connection refused")}
	_, err := scraperutil.ClassifySessionResponse(nil, urlErr, s.sessionFetchOptions(true))
	require.ErrorIs(t, err, urlErr)
	se, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, urlErr, se.Cause)
	assert.Equal(t, "request failed: connection refused", se.Message)
	for _, secret := range []string{"secretpass", "supersecret", "javdb.com"} {
		assert.NotContains(t, se.Message, secret)
	}
	_, ctxErr := scraperutil.ClassifySessionResponse(nil, context.DeadlineExceeded, s.sessionFetchOptions(true))
	require.ErrorIs(t, ctxErr, context.DeadlineExceeded)
}

func TestCountryRestrictionStopsSearchAndDetail(t *testing.T) {
	for _, mode := range []string{"search", "short code", "detail", "direct retry"} {
		t.Run(mode, func(t *testing.T) {
			var requests, solverRequests atomic.Int32
			solver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				solverRequests.Add(1)
				http.Error(w, "unexpected solver", 500)
			}))
			defer solver.Close()
			s := newScraper(&models.ScraperSettings{Enabled: true, UseFlareSolverr: true}, nil, models.FlareSolverrConfig{Enabled: true, URL: solver.URL, Timeout: 1})
			s.RateLimiter = ratelimit.NewLimiter(0)
			s.Client = resty.New().SetTransport(rtFunc(func(req *http.Request) (*http.Response, error) {
				requests.Add(1)
				return htmlResp(req, 200, "<html><body>"+countryNotice+"</body></html>"), nil
			}))
			var err error
			switch mode {
			case "search":
				var res *models.ScraperResult
				res, err = s.Search(context.Background(), "ABC-123")
				require.Nil(t, res)
			case "short code":
				var res *models.ScraperResult
				res, err = s.Search(context.Background(), "AbC12")
				require.Nil(t, res)
			case "detail":
				var res *models.ScraperResult
				res, err = s.ScrapeURL(context.Background(), "https://javdb.com/v/AbC12")
				require.Nil(t, res)
			case "direct retry":
				var page string
				page, err = s.fetchPageDirectCtx(context.Background(), "https://javdb.com/v/AbC12")
				require.Empty(t, page)
			}
			requireCountryBlocked(t, err)
			require.EqualValues(t, 1, requests.Load())
			require.Zero(t, solverRequests.Load())
			require.NoError(t, s.Close())
		})
	}
}

func TestLoginPageStopsDetailLookup(t *testing.T) {
	const signIn = `<nav class="panel form-panel auth-page"><div class="panel-block"><form action="/auth/signin"><input type="password"></form></div></nav>`
	const loginPage = `<html><head><title>Sign in | JavDB</title></head><body><article class="message is-warning">This content requires login to view</article>` + signIn + `</body></html>`
	newSite := func(t *testing.T, pages map[string]string) (*scraper, *[]string, *atomic.Int32) {
		var requests []string
		var solverRequests atomic.Int32
		solver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			solverRequests.Add(1)
			http.Error(w, "unexpected solver", 500)
		}))
		t.Cleanup(solver.Close)
		s := newScraper(&models.ScraperSettings{Enabled: true, UseFlareSolverr: true}, nil, models.FlareSolverrConfig{Enabled: true, URL: solver.URL, Timeout: 1})
		s.RateLimiter = ratelimit.NewLimiter(0)
		s.Client = resty.New().SetTransport(rtFunc(func(req *http.Request) (*http.Response, error) {
			requests = append(requests, req.URL.Path)
			return htmlResp(req, 200, pages[req.URL.Path]), nil
		}))
		t.Cleanup(func() { require.NoError(t, s.Close()) })
		return s, &requests, &solverRequests
	}
	requireLogin := func(t *testing.T, err error) {
		t.Helper()
		se, ok := models.AsScraperError(err)
		require.True(t, ok, "got %v", err)
		require.Equal(t, models.ScraperErrorKindBlocked, se.Kind)
		require.False(t, se.Retryable || se.Temporary)
		require.Equal(t, "JavDB requires sign-in for this title", se.Message)
	}

	t.Run("search", func(t *testing.T) {
		s, requests, solverRequests := newSite(t, map[string]string{"/search": searchPage("FC2-1234567"), "/v/fc21234567": loginPage})
		res, err := s.Search(context.Background(), "FC2-PPV-1234567")
		require.Nil(t, res)
		requireLogin(t, err)
		assert.Equal(t, []string{"/search", "/v/fc21234567"}, *requests)
		assert.Zero(t, solverRequests.Load())
	})
	t.Run("direct URL", func(t *testing.T) {
		s, requests, solverRequests := newSite(t, map[string]string{"/v/AbC12": loginPage})
		res, err := s.ScrapeURL(context.Background(), "https://javdb.com/v/AbC12")
		require.Nil(t, res)
		requireLogin(t, err)
		assert.Equal(t, []string{"/v/AbC12"}, *requests)
		assert.Zero(t, solverRequests.Load())
	})
	t.Run("ID that looks like a video code still searches", func(t *testing.T) {
		s, _, _ := newSite(t, map[string]string{"/v/ABC123": loginPage, "/search": searchPage("ABC-123"), "/v/abc123": detailPage("ABC-123")})
		res, err := s.Search(context.Background(), "ABC123")
		require.NoError(t, err)
		assert.Equal(t, "ABC-123", res.ID)
	})
	t.Run("sign-in panel beside real content", func(t *testing.T) {
		s, _, _ := newSite(t, map[string]string{"/search": searchPage("ABC-123") + signIn, "/v/abc123": detailPage("ABC-123") + signIn})
		res, err := s.Search(context.Background(), "ABC-123")
		require.NoError(t, err)
		assert.Equal(t, "ABC-123", res.ID)
	})
}

func TestCountryRestrictionAfterSearchOrSparseDetail(t *testing.T) {
	for _, mode := range []string{"search detail", "sparse retry"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
			s.Client = resty.New().SetTransport(rtFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				body := "<body>" + countryNotice + "</body>"
				if calls == 1 {
					body = "<body>Empty page</body>"
					if mode == "search detail" {
						body = searchPage("ABC-123")
					}
				}
				return htmlResp(req, 200, body), nil
			}))
			var res *models.ScraperResult
			var err error
			if mode == "search detail" {
				res, err = s.Search(context.Background(), "ABC-123")
			} else {
				res, err = s.ScrapeURL(context.Background(), "https://javdb.com/v/fixture")
			}
			require.Nil(t, res)
			requireCountryBlocked(t, err)
			require.Equal(t, 2, calls)
		})
	}
}

func TestCurrentScopeJavDBFetchBoundary(t *testing.T) {
	s := &scraper{BaseScraper: scraperutil.BaseScraper{BaseURL: "https://javdb.com", RateLimiter: ratelimit.NewLimiter(time.Hour), Client: resty.New().SetTransport(rtFunc(func(*http.Request) (*http.Response, error) {
		t.Error("invalid or cancelled request must not reach transport")
		return nil, context.Canceled
	}))}}
	for _, raw := range []string{"http://%", "file:///tmp/movie", "https:///missing-host", "http://127.0.0.1/private", "https://192.0.2.1/movie"} {
		for _, fetch := range []func(context.Context, string) (string, error){s.fetchPageCtx, s.fetchPageDirectCtx} {
			body, err := fetch(context.Background(), raw)
			require.Empty(t, body)
			require.Error(t, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, fetch := range []func(context.Context, string) (string, error){s.fetchPageCtx, s.fetchPageDirectCtx} {
		body, err := fetch(ctx, "https://javdb.com/v/fixture")
		require.Empty(t, body)
		require.ErrorIs(t, err, context.Canceled)
	}
}

func TestFetchPageCtxPropagatesContextErrorDuringSolve(t *testing.T) {
	const challengeHTML = `<html><head><title>Just a moment...</title></head><body>Checking your browser before accessing</body></html>`
	for _, tc := range []struct {
		name, directBody string
		directStatus     int
		cancelOnSolve    bool
		timeout          time.Duration
		wantErr          error
	}{
		{"direct 403 canceled during solve", "forbidden", http.StatusForbidden, true, 0, context.Canceled},
		{"direct challenge deadline exceeded during solve", challengeHTML, http.StatusOK, false, 150 * time.Millisecond, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var solves atomic.Int32
			started := make(chan struct{}, 1)
			solver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct{ Cmd string }
				require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
				w.Header().Set("Content-Type", "application/json")
				switch req.Cmd {
				case "sessions.create":
					_, _ = io.WriteString(w, `{"status":"ok","session":"s1"}`)
				case "request.get":
					solves.Add(1)
					select {
					case started <- struct{}{}:
					default:
					}
					<-r.Context().Done()
				default:
					_, _ = io.WriteString(w, `{"status":"ok"}`)
				}
			}))
			t.Cleanup(solver.Close)
			s := newScraper(&models.ScraperSettings{Enabled: true, UseFlareSolverr: true}, nil, models.FlareSolverrConfig{Enabled: true, URL: solver.URL, Timeout: 5})
			require.NotNil(t, s.flaresolverr)
			t.Cleanup(func() { require.NoError(t, s.Close()) })
			s.Client = resty.New().SetTransport(rtFunc(func(req *http.Request) (*http.Response, error) {
				return htmlResp(req, tc.directStatus, tc.directBody), nil
			}))
			ctx, cancel := context.WithCancel(context.Background())
			if tc.cancelOnSolve {
				done := make(chan struct{})
				defer close(done)
				go func() {
					select {
					case <-started:
						cancel()
					case <-done:
					}
				}()
			} else {
				ctx, cancel = context.WithTimeout(context.Background(), tc.timeout)
			}
			defer cancel()
			body, err := s.fetchPageCtx(ctx, "https://javdb.com/v/fixture")
			require.ErrorIs(t, err, tc.wantErr)
			_, isSE := models.AsScraperError(err)
			assert.False(t, isSE)
			assert.Empty(t, body)
			assert.Equal(t, int32(1), solves.Load())
		})
	}
}

func TestParseHTMLAndScrapeURLEdges(t *testing.T) {
	res, err := newScraper(&models.ScraperSettings{Enabled: true, RateLimit: 100}, nil, models.FlareSolverrConfig{}).ParseHTML(mustDoc(t, `<html><body><div class="movie-panel-info"><div class="panel-block"><strong>番號</strong><span class="value">IPX-535</span></div></div></body></html>`), "https://javdb.com/v/abc123")
	require.NoError(t, err)
	assert.Equal(t, "IPX-535", res.ID)
	const target = "https://javdb.com/search?q=test"
	const detail = `<html><body><h2 class="title is-4"><strong>IPX-999</strong> Local fallback title</h2><div class="movie-panel-info"><div class="panel-block"><strong>片商:</strong><span class="value"><a>Fixture maker</a></span></div></div></body></html>`
	requests := 0
	s := newJDB("https://javdb.com", rtFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		assert.Equal(t, http.MethodGet, req.Method)
		assert.Equal(t, target, req.URL.String())
		return (&staticRT{responses: map[string]string{target: detail}}).RoundTrip(req)
	}))
	res, err = s.ScrapeURL(context.Background(), target)
	require.NoError(t, err)
	assert.Equal(t, "IPX-999", res.ID)
	assert.Equal(t, "Local fallback title", res.Title)
	assert.Equal(t, "Fixture maker", res.Maker)
	assert.Equal(t, target, res.SourceURL)
	assert.Equal(t, 1, requests)
	base := &scraper{BaseScraper: scraperutil.BaseScraper{BaseURL: "https://javdb.com"}}
	_, err = base.ExtractIDFromURL("://not-a-valid-url")
	require.Error(t, err)
	assert.Empty(t, base.parseDetailPage(mustDoc(t, `<html><body><h2 class="title is-4"><strong>MAL-001</strong> Male Only Test</h2><div class="movie-panel-info"><div class="panel-block"><strong>男優:</strong><span class="value"><a href="/a/1">Male Actor</a></span></div></div></body></html>`), "https://javdb.com/v/test", "MAL-001").Actresses)
	_, err = (&scraper{BaseScraper: scraperutil.BaseScraper{Enabled: false}}).ScrapeURL(context.Background(), "https://javdb.com/v/abc123")
	require.ErrorContains(t, err, "disabled")
	_, err = (&scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, BaseURL: "https://javdb.com"}}).ScrapeURL(context.Background(), "https://example.com/page")
	se, ok := models.AsScraperError(err)
	require.True(t, ok && se.Kind == models.ScraperErrorKindNotFound)
	require.NotNil(t, newScraper(&models.ScraperSettings{Enabled: true, UseFlareSolverr: true}, nil, models.FlareSolverrConfig{}))
}

func TestExtractActressesRealJavDBCastPanels(t *testing.T) {
	for _, tc := range []struct{ fixture, want, thumb string }{
		{"real_cast_dsvr033.html", "美谷朱里", "https://c0.jdbstatic.com/avatars/gy/gyRE.jpg"},
		{"real_cast_eyan172.html", "白石みき", "https://c0.jdbstatic.com/avatars/qd/qDQy6.jpg"},
		{"real_cast_avsa176.html", "佐藤あいり", "https://c0.jdbstatic.com/avatars/ga/GaG7.jpg"},
		{"real_cast_live_eyan172.html", "白石みき", "https://c0.jdbstatic.com/avatars/qd/qDQy6.jpg"},
		{"real_cast_live_sone227.html", "金松季歩", "https://c0.jdbstatic.com/avatars/rd/RdZe8.jpg"},
		{"real_cast_live_sone297.html", "仁藤さや香", "https://c0.jdbstatic.com/avatars/p3/p3Wye.jpg"},
		{"real_cast_partial_markers.html", "白石みき", "https://c0.jdbstatic.com/avatars/qd/qDQy6.jpg"},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			data, err := os.ReadFile("testdata/" + tc.fixture)
			require.NoError(t, err)
			actresses := extractActresses(mustDoc(t, string(data)).Find(".value").First())
			require.Len(t, actresses, 1, "got %v", actressNames(actresses))
			assert.Equal(t, tc.want, actresses[0].JapaneseName)
			assert.Equal(t, tc.thumb, actresses[0].ThumbURL)
		})
	}
}

func TestParseDetailPageRealArchivedDetailPage(t *testing.T) {
	raw, err := os.ReadFile("testdata/real_detail_eyan172.html.gz")
	require.NoError(t, err)
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	require.NoError(t, err)
	defer func() { _ = zr.Close() }()
	doc, err := goquery.NewDocumentFromReader(zr)
	require.NoError(t, err)
	res := (&scraper{BaseScraper: scraperutil.BaseScraper{BaseURL: "https://javdb.com"}}).parseDetailPage(doc, "https://javdb.com/v/00Akq", "EYAN-172")
	assert.Equal(t, "EYAN-172", res.ID)
	require.Len(t, res.Actresses, 1, "got %v", actressNames(res.Actresses))
	assert.Equal(t, "白石みき", res.Actresses[0].JapaneseName)
	assert.Equal(t, "https://c0.jdbstatic.com/avatars/qd/qDQy6.jpg", res.Actresses[0].ThumbURL)
}

func TestSearch_SparseDetailRetryFailures(t *testing.T) {
	for _, tc := range []struct {
		name, wantError string
		retryErr        bool
	}{{"still sparse", "non-detail content", false}, {"retry fetch error", "parsed sparse detail page and direct retry failed", true}} {
		t.Run(tc.name, func(t *testing.T) {
			var detailReqs atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasPrefix(r.URL.Path, "/search"):
					_, _ = w.Write([]byte(searchPage("SSIS-001")))
				case r.URL.Path == "/v/ssis001":
					if tc.retryErr && detailReqs.Add(1) > 1 {
						http.Error(w, "boom", http.StatusInternalServerError)
						return
					}
					_, _ = w.Write([]byte(`<html><body><h2 class="title is-4"><strong>SSIS-001</strong> SSIS-001</h2></body></html>`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			res, err := newJDB(srv.URL, nil).Search(context.Background(), "SSIS-001")
			require.ErrorContains(t, err, tc.wantError)
			assert.Nil(t, res)
		})
	}
}

func TestOfflineEdges(t *testing.T) {
	t.Run("constructor invalid proxy", func(t *testing.T) {
		t.Setenv("HTTPS_PROXY", "http://environment.invalid:8080")
		s := newScraper(&models.ScraperSettings{Enabled: true, Timeout: 3}, &models.ProxyConfig{Enabled: true, DefaultProfile: "broken", Profiles: map[string]models.ProxyProfile{"broken": {URL: "http://%invalid"}}}, models.FlareSolverrConfig{})
		t.Cleanup(func() { require.NoError(t, s.Close()) })
		require.NotNil(t, s.Client)
		require.Nil(t, s.flaresolverr)
		tr, ok := s.Client.GetClient().Transport.(*http.Transport)
		require.True(t, ok && tr.Proxy == nil)
		require.Equal(t, int64(3), int64(s.Client.GetClient().Timeout.Seconds()))
	})
	t.Run("settings validation", func(t *testing.T) {
		reg := scraperutil.NewScraperRegistry()
		Register(reg)
		validate := reg.GetValidateFn("javdb")
		require.NotNil(t, validate)
		for _, base := range []string{"", "https://javdb.com", "http://127.0.0.1:8080"} {
			require.NoError(t, validate(&models.ScraperSettings{BaseURL: base}))
		}
		require.Error(t, validate(&models.ScraperSettings{BaseURL: "ftp://javdb.com"}))
	})
	t.Run("video lookup falls back to search", func(t *testing.T) {
		var paths []string
		res, err := newJDB("https://javdb.test", rtFunc(func(req *http.Request) (*http.Response, error) {
			paths = append(paths, req.URL.Path)
			switch req.URL.Path {
			case "/v/ABC123":
				return htmlResp(req, 200, `<html>not a detail page</html>`), nil
			case "/search":
				require.Equal(t, "ABC123", req.URL.Query().Get("q"))
				return htmlResp(req, 200, `<div class="movie-list"><div class="item"><span class="uid">ABC-123</span></div><div class="item"><a href="/v/chosen"><span class="uid">ABC-123</span></a></div></div>`), nil
			case "/v/chosen":
				return htmlResp(req, 200, detailPage("ABC-123")), nil
			default:
				return nil, io.ErrUnexpectedEOF
			}
		})).Search(context.Background(), "ABC123")
		require.NoError(t, err)
		assert.Equal(t, "ABC-123", res.ID)
		assert.Equal(t, "Some Title", res.Title)
		assert.Equal(t, "https://javdb.test/v/chosen", res.SourceURL)
		require.Equal(t, []string{"/v/ABC123", "/search", "/v/chosen"}, paths)
	})
	t.Run("scrape cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s := newMapJDB(nil)
		s.RateLimiter = ratelimit.NewLimiter(time.Hour)
		s.Client.SetTransport(rtFunc(func(*http.Request) (*http.Response, error) {
			t.Error("cancelled request dispatched")
			return nil, io.ErrUnexpectedEOF
		}))
		res, err := s.ScrapeURL(ctx, "https://javdb.test/v/fixture")
		require.Nil(t, res)
		require.ErrorIs(t, err, context.Canceled)
		require.ErrorContains(t, err, "failed to fetch JavDB page")
	})
	u, id, err := newMapJDB(nil).findDetailSelectionCtx(context.Background(), " ")
	require.ErrorContains(t, err, "movie ID cannot be empty")
	assert.Empty(t, u)
	assert.Empty(t, id)
}

func TestOfflineHTMLNestingLimit(t *testing.T) {
	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 511)))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, tc := range []struct {
		mode string
		want int
	}{{"direct detail", 1}, {"search parse", 1}, {"detail parse", 2}, {"direct retry", 2}, {"search detail retry", 3}} {
		t.Run(tc.mode, func(t *testing.T) {
			s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
			calls, details := 0, 0
			s.Client = resty.New().SetTransport(rtFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				body := strings.Repeat("<dl>", 511)
				if req.URL.Path == "/search" && tc.mode != "search parse" {
					body = searchPage("ABC-123")
				}
				if strings.HasPrefix(req.URL.Path, "/v/") {
					details++
					if strings.Contains(tc.mode, "retry") && details == 1 {
						body = `<html><title>Loading</title></html>`
					}
				}
				return htmlResp(req, 200, body), nil
			}))
			var res *models.ScraperResult
			if strings.HasPrefix(tc.mode, "direct ") {
				res, err = s.ScrapeURL(context.Background(), "https://javdb.com/v/abc123")
			} else {
				res, err = s.Search(context.Background(), "ABC-123")
			}
			require.Nil(t, res)
			require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
			require.Equal(t, tc.want, calls)
		})
	}
}

func TestSearchRawAIDetailRetryKeepsSelectedIdentity(t *testing.T) {
	for _, detail := range []string{"DV-818AI", "DV-819AI"} {
		t.Run(detail, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasPrefix(r.URL.Path, "/search"):
					_, _ = w.Write([]byte(searchPage("DV-818AI")))
				case r.URL.Path == "/v/dv818ai":
					if requests.Add(1) == 1 {
						_, _ = w.Write([]byte(`<html><body></body></html>`))
						return
					}
					_, _ = w.Write([]byte(detailPage(detail)))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			res, err := newJDB(srv.URL, nil).Search(context.Background(), "dv00899ai")
			require.Equal(t, int32(2), requests.Load())
			if detail == "DV-819AI" {
				require.Error(t, err)
				assert.Nil(t, res)
			} else {
				require.NoError(t, err)
				assert.Equal(t, detail, res.ID)
			}
		})
	}
}

func TestDetailIdentityMatchesQuery(t *testing.T) {
	for _, tc := range []struct {
		name, query, resultID string
		nilRes, want          bool
	}{
		{"base release on marker query", "RCT-156H", "RCT-156", false, false},
		{"another remaster number", "RCT-156H", "RCT-157-HD", false, false},
		{"markerless neighbor", "RCT-156H", "RCT-157", false, false},
		{"folded HD spelling accepted", "RCT-156H", "RCT-156-HD", false, true},
		{"exact spelling accepted", "RCT-156H", "RCT-156H", false, true},
		{"padded display number accepted", "RCT-156H", "RCT-0156H", false, true},
		{"compact display spelling accepted", "RCT-156H", "rct156h", false, true},
		{"foreign series rejected", "RCT-156H", "IPX-156-HD", false, false},
		{"raw ai cid accepts display listing", "dv00899ai", "DV-818AI", false, true},
		{"raw ai cid accepts neighboring display listing", "dv00899ai", "DV-819AI", false, true},
		{"raw ai cid rejects foreign series", "dv00899ai", "IPX-818AI", false, false},
		{"raw ai cid rejects marker class change", "dv00899ai", "DV-818H", false, false},
		{"raw ai cid listing stays literal", "dv00899ai", "dv00900ai", false, false},
		{"raw h cid folds padded number onto display", "1rct00156h", "RCT-156-HD", false, true},
		{"raw h cid keeps number binding", "1rct00156h", "RCT-157-HD", false, false},
		{"ez suffix rides the fold", "IPX-535ZH", "IPX-535-Z-HD", false, true},
		{"missing ez suffix is another release", "IPX-535ZH", "IPX-535H", false, false},
		{"pinned boundary keeps t identities apart", "T-28123H", "T28-123H", false, false},
		{"non-marker query rejects another title", "RCT-156", "RCT-157", false, false},
		{"non-marker query rejects a longer number", "ABC-12", "ABC-123", false, false},
		{"non-marker query accepts padded number", "ABC-12", "ABC-012", false, true},
		{"non-marker query accepts base of remaster", "RCT-156", "RCT-156H", false, true},
		{"marker query without published id", "RCT-156H", "", false, true},
		{"nil result publishes nothing to validate", "RCT-156H", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var res *models.ScraperResult
			if !tc.nilRes {
				res = &models.ScraperResult{ID: tc.resultID}
			}
			assert.Equal(t, tc.want, detailIdentityMatchesQuery(res, tc.query))
		})
	}
}

func TestSearchMatchesFC2Spellings(t *testing.T) {
	for _, query := range []string{"FC2-PPV-1234567", "FC2-1234567"} {
		for _, cards := range [][]string{{"FC2-1234567"}, {"FC2-7654321", "FC2-1234567"}, {"FC2-PPV-1234567"}} {
			want := cards[len(cards)-1]
			res, err := digitSeriesJDB(query, cards, want).Search(context.Background(), query)
			require.NoError(t, err, "%s %v", query, cards)
			assert.Equal(t, want, res.ID)
			assert.Equal(t, "https://javdb.test/v/"+slugOf(want), res.SourceURL)
		}
		res, err := digitSeriesJDB(query, []string{"FC2-1234568"}, "FC2-1234568").Search(context.Background(), query)
		require.Error(t, err)
		assert.Nil(t, res)
	}
}

func TestSearchCompactDigitSeriesAndRemasterGuards(t *testing.T) {
	for _, tc := range []struct{ query, display string }{
		{"300mium00700h", "MIUM-700-HD"}, {"300mium00700ai", "MIUM-818AI"}, {"h_300mium700h", "MIUM-700H"},
		{"n_300mium700ai", "MIUM-818AI"}, {"1rct156h", "RCT-156-HD"}, {"1rct156ai", "RCT-818AI"},
		{"h_1rct156ai", "RCT-818AI"}, {"9t28123h", "T28-123H"}, {"300MIUM-700H", "300MIUM-700HD"}, {"t281234h", "T-281234-HD"},
	} {
		t.Run(tc.query+"/"+tc.display, func(t *testing.T) {
			res, err := digitSeriesJDB(tc.query, []string{tc.display}, tc.display).Search(context.Background(), tc.query)
			require.NoError(t, err)
			assert.Equal(t, tc.display, res.ID)
		})
	}
	for _, detail := range []string{"300MIUM-700H", "300MIUM-700HD", "300MIUM700H", "", "MIUM-700H", "300MIUM-701H", "300MIUM-700AI", "300MIUM-700"} {
		t.Run("guard/"+detail, func(t *testing.T) {
			res, err := digitSeriesJDB("300MIUM700H", []string{"300MIUM-700H"}, detail).Search(context.Background(), "300MIUM700H")
			if detail == "MIUM-700H" || detail == "300MIUM-701H" || detail == "300MIUM-700AI" || detail == "300MIUM-700" {
				require.Error(t, err)
				assert.Nil(t, res)
				return
			}
			require.NoError(t, err)
			if detail == "" {
				detail = "300MIUM-700H"
			}
			assert.Equal(t, detail, res.ID)
		})
	}
	res, err := newMapJDB(map[string]string{
		"https://javdb.test/search?q=RCT-156H&f=all": searchPage("RCT-156", "RCT-156H"),
		"https://javdb.test/v/rct156":                detailPage("RCT-156"),
		"https://javdb.test/v/rct156h":               detailPage("RCT-156H"),
	}).Search(context.Background(), "RCT-156H")
	require.NoError(t, err)
	assert.Equal(t, "RCT-156H", res.ID)
}

type vcRT struct {
	staticRT
	requests []string
}

func (t *vcRT) RoundTrip(req *http.Request) (*http.Response, error) {
	t.requests = append(t.requests, req.URL.String())
	return t.staticRT.RoundTrip(req)
}

type vcReg struct{ s models.Scraper }

func (r vcReg) GetInstance(name string) (models.Scraper, bool) { return r.s, name == r.s.Name() }
func (r vcReg) GetInstancesByPriorityForInput([]string, string) []models.Scraper {
	return []models.Scraper{r.s}
}
func (r vcReg) GetAllInstances() []models.Scraper { return []models.Scraper{r.s} }
func (r vcReg) Names() []string                   { return []string{r.s.Name()} }

func TestVideoCodeContracts(t *testing.T) {
	const pageURL = "https://javdb.test/v/5aB3d"
	tr := &vcRT{staticRT: staticRT{responses: map[string]string{pageURL: detailPage("IPX-535")}}}
	s := newMapJDB(nil)
	s.Client.SetTransport(tr)
	res, failure := scrape.NewQueryOnly(vcReg{s}).QueryRaw(context.Background(), "5aB3d", "javdb")
	require.Nil(t, failure)
	require.NotNil(t, res)
	assert.Equal(t, "IPX-535", res.ID)
	assert.Equal(t, []string{pageURL}, tr.requests)
	for _, tc := range []struct {
		name, body string
		requests   int
	}{
		{"sparse", "<html><body></body></html>", 2},
		{"challenge", "<html><head><title>Just a moment...</title></head><body>Checking your browser before accessing</body></html>", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const u = "https://javdb.test/v/5aB3h"
			tr := &vcRT{staticRT: staticRT{responses: map[string]string{u: tc.body}}}
			s := newMapJDB(nil)
			s.Client.SetTransport(tr)
			res, err := s.ScrapeURL(context.Background(), u)
			require.Error(t, err)
			assert.Nil(t, res)
			require.Len(t, tr.requests, tc.requests)
			for _, reqURL := range tr.requests {
				assert.Equal(t, u, reqURL)
			}
		})
	}
}
