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

func TestSearch_Disabled(t *testing.T) {
	scraper := newScraper(&models.ScraperSettings{Enabled: false}, &models.ProxyConfig{}, models.FlareSolverrConfig{})
	_, err := scraper.Search(context.Background(), "IPX-123")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

func TestSearch_Success(t *testing.T) {
	searchHTML := `
<html>
	<body>
		<div class="movie-list">
			<div class="item">
				<a href="/v/abc123">
					<div class="video-title"><strong>IPX-123</strong> Test Movie Title</div>
					<div class="uid">IPX-123</div>
				</a>
			</div>
		</div>
	</body>
</html>
`
	detailHTML := `
<html>
	<head><title>IPX-123 Test Movie Title - JavDB</title></head>
	<body>
		<h2 class="title is-4"><strong>IPX-123</strong> Test Movie Title</h2>
		<div class="column-video-cover"><img class="video-cover" src="//img.example.com/cover.jpg" /></div>
		<div class="movie-panel-info">
			<div class="panel-block"><strong>番號:</strong><span class="value">IPX-123</span></div>
			<div class="panel-block"><strong>日期:</strong><span class="value">2024-01-02</span></div>
			<div class="panel-block"><strong>時長:</strong><span class="value">120分鐘</span></div>
			<div class="panel-block"><strong>導演:</strong><span class="value"><a>Director Name</a></span></div>
			<div class="panel-block"><strong>片商:</strong><span class="value"><a>Maker Name</a></span></div>
			<div class="panel-block"><strong>發行:</strong><span class="value"><a>Label Name</a></span></div>
			<div class="panel-block"><strong>系列:</strong><span class="value"><a>Series Name</a></span></div>
			<div class="panel-block"><strong>演員:</strong><span class="value"><a>Actress One</a><a>Actress Two</a></span></div>
			<div class="panel-block"><strong>類別:</strong><span class="value"><a>Drama</a><a>Schoolgirl</a></span></div>
			<div class="panel-block"><strong>評分:</strong><span class="value">4.1分 (123人評價)</span></div>
		</div>
		<span itemprop="description">This is a test description.</span>
		<div class="tile-images preview-images">
			<a href="//img.example.com/shot1.jpg"><img src="//img.example.com/thumb1.jpg" /></a>
			<a href="https://img.example.com/shot2.jpg"><img src="https://img.example.com/thumb2.jpg" /></a>
		</div>
		<video id="preview-video"><source src="//video.example.com/trailer.mp4" /></video>
	</body>
</html>
`

	client := resty.New()
	client.SetTransport(&staticRoundTripper{
		responses: map[string]string{
			"https://javdb.test/search?q=IPX-123&f=all": searchHTML,
			"https://javdb.test/v/abc123":               detailHTML,
		},
	})

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "https://javdb.test",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	result, err := scraper.Search(context.Background(), "IPX-123")
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, "javdb", result.Source)
	assert.Equal(t, "IPX-123", result.ID)
	assert.Equal(t, "IPX-123", result.ContentID)
	assert.Equal(t, "Test Movie Title", result.Title)
	assert.Equal(t, "This is a test description.", result.Description)
	assert.Equal(t, 120, result.Runtime)
	assert.Equal(t, "Director Name", result.Director)
	assert.Equal(t, "Maker Name", result.Maker)
	assert.Equal(t, "Label Name", result.Label)
	assert.Equal(t, "Series Name", result.Series)
	assert.Equal(t, "https://img.example.com/cover.jpg", result.CoverURL)
	assert.True(t, result.ShouldCropPoster, "cover reused as poster must flag for cropping")
	assert.Equal(t, "https://video.example.com/trailer.mp4", result.TrailerURL)
	assert.Len(t, result.ScreenshotURL, 2)
	assert.Len(t, result.Genres, 2)
	assert.Len(t, result.Actresses, 2)
	assert.Zero(t, result.Actresses[0].DMMID)
	assert.Zero(t, result.Actresses[1].DMMID)
	require.NotNil(t, result.ReleaseDate)
	assert.Equal(t, "2024-01-02", result.ReleaseDate.Format("2006-01-02"))
	require.NotNil(t, result.Rating)
	assert.InDelta(t, 8.2, result.Rating.Score, 0.001)
	assert.Equal(t, 123, result.Rating.Votes)
}

func TestSearch_FiltersMaleActorsFromActresses(t *testing.T) {
	searchHTML := `
<html>
	<body>
		<div class="movie-list">
			<div class="item">
				<a href="/v/mixcast">
					<div class="video-title"><strong>ABP-880</strong> Mix Cast</div>
					<div class="uid">ABP-880</div>
				</a>
			</div>
		</div>
	</body>
</html>
`
	detailHTML := `
<html>
	<body>
		<h2 class="title is-4"><strong>ABP-880</strong> Mix Cast</h2>
		<div class="movie-panel-info">
			<div class="panel-block">
				<strong>Actor(s):</strong>
				<span class="value">
					<span><a title="female">Correct Actress</a> ♀</span>
					<span><a title="male">Wrong Male 1</a> ♂</span>
					<span><a class="gender-male">Wrong Male 2</a></span>
				</span>
			</div>
		</div>
	</body>
</html>
`

	client := resty.New()
	client.SetTransport(&staticRoundTripper{
		responses: map[string]string{
			"https://javdb.test/search?q=ABP-880&f=all": searchHTML,
			"https://javdb.test/v/mixcast":              detailHTML,
		},
	})

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "https://javdb.test",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	result, err := scraper.Search(context.Background(), "ABP-880")
	require.NoError(t, err)
	require.NotNil(t, result)

	require.Len(t, result.Actresses, 1)
	assert.Equal(t, "Correct Actress", result.Actresses[0].JapaneseName)
}

func TestSearch_PrefersFemaleActressRowOverGenericCast(t *testing.T) {
	searchHTML := `
<html>
	<body>
		<div class="movie-list">
			<div class="item">
				<a href="/v/femalefirst">
					<div class="video-title"><strong>ABP-880</strong> Mix Cast</div>
					<div class="uid">ABP-880</div>
				</a>
			</div>
		</div>
	</body>
</html>
`
	detailHTML := `
<html>
	<body>
		<h2 class="title is-4"><strong>ABP-880</strong> Mix Cast</h2>
		<div class="movie-panel-info">
			<div class="panel-block"><strong>女優:</strong><span class="value"><a>河合あすな</a></span></div>
			<div class="panel-block"><strong>演員:</strong><span class="value"><a>タツ</a><a>小田切ジュン</a><a>石川サダフミ</a><a>河合あすな</a></span></div>
		</div>
	</body>
</html>
`

	client := resty.New()
	client.SetTransport(&staticRoundTripper{
		responses: map[string]string{
			"https://javdb.test/search?q=ABP-880&f=all": searchHTML,
			"https://javdb.test/v/femalefirst":          detailHTML,
		},
	})

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "https://javdb.test",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	result, err := scraper.Search(context.Background(), "ABP-880")
	require.NoError(t, err)
	require.NotNil(t, result)

	require.Len(t, result.Actresses, 1)
	assert.Equal(t, "河合あすな", result.Actresses[0].JapaneseName)
}

func edgeAnchor(t *testing.T, html string) *goquery.Selection {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc.Find("a").First()
}

func TestJavdbActorIDFromLinkUnparsableHref(t *testing.T) {
	// url.Parse rejects the escape sequence, so the fallback strips query and
	// fragment text before the prefix check.
	anchor := edgeAnchor(t, `<a href="http://%zz/actors/abc?x=1">bad</a>`)
	assert.Equal(t, "", javdbActorIDFromLink(anchor))
}

func TestJavdbAbsoluteImageURLRejectsUnknownShape(t *testing.T) {
	assert.Equal(t, "", javdbAbsoluteImageURL("relative/avatar.jpg"))
}

func TestHasExplicitFemaleMarkerSignals(t *testing.T) {
	assert.False(t, hasExplicitFemaleMarker(nil))
	assert.False(t, hasExplicitFemaleMarker(edgeAnchor(t, `<a href="/actors/x">name</a>`)))
	assert.False(t, hasExplicitFemaleMarker(edgeAnchor(t, `<a class="actor-male" href="/actors/x">name</a>`)))
	assert.True(t, hasExplicitFemaleMarker(edgeAnchor(t, `<a class="actor-female" href="/actors/x">name</a>`)))
	assert.True(t, hasExplicitFemaleMarker(edgeAnchor(t, `<a data-gender="female" href="/actors/x">name</a>`)))
	assert.True(t, hasExplicitFemaleMarker(edgeAnchor(t, `<a title="女優" href="/actors/x">name</a>`)))
}

func TestAdjacentTextHasMaleTokenNilSelection(t *testing.T) {
	assert.False(t, adjacentTextHasMaleToken(nil, true))
	assert.False(t, adjacentTextHasMaleToken(nil, false))
}

func extractionSel(t *testing.T, html string) *goquery.Selection {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		t.Fatalf("parse html: %v", err)
	}
	return doc.Find(".value").First()
}

func actressNames(actresses []models.ActressInfo) []string {
	names := make([]string, 0, len(actresses))
	for _, a := range actresses {
		names = append(names, a.JapaneseName)
	}
	return names
}

func TestExtractActressesUsesImageInsideActorLink(t *testing.T) {
	html := `<div class="value"><a href="/actors/xyz"><img data-src="//c0.jdbstatic.com/avatars/xy/xyz.jpg" src="data:image/gif;base64,R0lGOD">Yui</a></div>`

	actresses := extractActresses(extractionSel(t, html))
	if len(actresses) != 1 {
		t.Fatalf("expected 1 actress, got %v", actressNames(actresses))
	}
	if actresses[0].ThumbURL != "https://c0.jdbstatic.com/avatars/xy/xyz.jpg" {
		t.Errorf("img thumb = %q", actresses[0].ThumbURL)
	}
}

func TestJavdbActorIDFromLinkVariants(t *testing.T) {
	cases := []struct {
		name string
		href string
		want string
	}{
		{"relative", "/actors/abc", "abc"},
		{"relative with query", "/actors/abc?t=1", "abc"},
		{"relative with trailing slash", "/actors/abc/", "abc"},
		{"absolute", "https://javdb.com/actors/abc", "abc"},
		{"protocol relative", "//javdb.com/actors/abc", "abc"},
		{"mirror host", "https://javdb575.com/actors/abc", "abc"},
		{"not an actor link", "/tags/abc", ""},
		{"empty", "", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<a href="` + tc.href + `">x</a>`))
			if err != nil {
				t.Fatalf("parse html: %v", err)
			}
			if got := javdbActorIDFromLink(doc.Find("a").First()); got != tc.want {
				t.Fatalf("javdbActorIDFromLink(%q) = %q, want %q", tc.href, got, tc.want)
			}
		})
	}
}

func TestJavdbAbsoluteImageURLVariants(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"https", "https://c0.jdbstatic.com/a.jpg", "https://c0.jdbstatic.com/a.jpg"},
		{"protocol relative", "//c0.jdbstatic.com/a.jpg", "https://c0.jdbstatic.com/a.jpg"},
		{"root relative", "/avatars/ab/abc.jpg", "https://javdb.com/avatars/ab/abc.jpg"},
		{"blank gif", "/img/blank.gif", ""},
		{"placeholder", "https://javdb.com/img/placeholder.png", ""},
		{"data uri", "data:image/gif;base64,R0lGOD", ""},
		{"empty", "  ", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := javdbAbsoluteImageURL(tc.raw); got != tc.want {
				t.Fatalf("javdbAbsoluteImageURL(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestBatch6_CookieStoreDedupAndConcurrentRequests(t *testing.T) {
	var mu sync.Mutex
	seenHeaders := make([]string, 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenHeaders = append(seenHeaders, r.Header.Get("Cookie"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html><title>OK</title></html>"))
	}))
	defer srv.Close()

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New(),
			BaseURL:     srv.URL,
			RateLimiter: ratelimit.NewLimiter(0),
		},
	}

	s.cookies.Store(nil)
	assert.Nil(t, s.cookies.Snapshot())

	s.cookies.Store([]http.Cookie{
		{Name: "cf_clearance", Value: "v1"},
		{Name: "", Value: "ignored"},
	})
	s.cookies.Store([]http.Cookie{
		{Name: "cf_clearance", Value: "v2"},
		{Name: "over18", Value: "1"},
	})

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(3)
		go func() {
			defer wg.Done()
			s.cookies.Store([]http.Cookie{{Name: "cf_clearance", Value: "v3"}})
		}()
		go func() {
			defer wg.Done()
			html, err := s.fetchPageCtx(context.Background(), srv.URL+"/v/abc")
			assert.NoError(t, err)
			assert.Contains(t, html, "OK")
		}()
		go func() {
			defer wg.Done()
			html, err := s.fetchPageDirectCtx(context.Background(), srv.URL+"/v/def")
			assert.NoError(t, err)
			assert.Contains(t, html, "OK")
		}()
	}
	wg.Wait()

	assert.Empty(t, s.Client.Cookies)
	assert.Len(t, s.cookies.Snapshot(), 2)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, seenHeaders, 12)
	for _, h := range seenHeaders {
		assert.Contains(t, h, "cf_clearance=")
		assert.Contains(t, h, "over18=1")
	}
}

func TestBatch6_FetchPageDirectResponsePreservesCauseAndRedactsURL(t *testing.T) {
	s := &scraper{}
	urlErr := &url.Error{
		Op:  "Get",
		URL: "https://user:secretpass@javdb.com/v/abc?token=supersecret",
		Err: errors.New("connection refused"),
	}

	_, err := s.fetchPageDirectResponse(nil, urlErr)
	require.Error(t, err)
	assert.ErrorIs(t, err, urlErr)
	se, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, urlErr, se.Cause)
	assert.Equal(t, "request failed: connection refused", se.Message)
	assert.NotContains(t, se.Message, "secretpass")
	assert.NotContains(t, se.Message, "supersecret")
	assert.NotContains(t, se.Message, "javdb.com")

	_, ctxErr := s.fetchPageDirectResponse(nil, context.DeadlineExceeded)
	require.ErrorIs(t, ctxErr, context.DeadlineExceeded)
}

const countryNotice = `Due to copyright restrictions, access to this site is prohibited in the country where your internet is located.`

func requireCountryBlocked(t *testing.T, err error) {
	t.Helper()
	classified, ok := models.AsScraperError(err)
	require.True(t, ok, "expected typed error, got %v", err)
	require.Equal(t, models.ScraperErrorKindBlocked, classified.Kind)
	require.Equal(t, 200, classified.StatusCode)
	require.False(t, classified.Retryable)
	require.False(t, classified.Temporary)
	require.Contains(t, classified.Message, "country")
}

func TestCountryRestrictionStopsSearchAndDetail(t *testing.T) {
	for _, mode := range []string{"search", "short code", "detail", "direct retry"} {
		t.Run(mode, func(t *testing.T) {
			var requests, solverRequests atomic.Int32
			solver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				solverRequests.Add(1)
				http.Error(w, "unexpected solver", 500)
			}))
			defer solver.Close()
			s := newScraper(&models.ScraperSettings{Enabled: true, UseFlareSolverr: true}, nil, models.FlareSolverrConfig{Enabled: true, URL: solver.URL, Timeout: 1})
			s.RateLimiter = ratelimit.NewLimiter(0)
			s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				requests.Add(1)
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("<html><body>" + countryNotice + "</body></html>")), Request: req}, nil
			}))
			var err error
			switch mode {
			case "search":
				result, e := s.Search(context.Background(), "ABC-123")
				require.Nil(t, result)
				err = e
			case "short code":
				result, e := s.Search(context.Background(), "AbC12")
				require.Nil(t, result)
				err = e
			case "detail":
				result, e := s.ScrapeURL(context.Background(), "https://javdb.com/v/AbC12")
				require.Nil(t, result)
				err = e
			case "direct retry":
				page, e := s.fetchPageDirectCtx(context.Background(), "https://javdb.com/v/AbC12")
				require.Empty(t, page)
				err = e
			}
			requireCountryBlocked(t, err)
			require.EqualValues(t, 1, requests.Load(), "must not retry or fall back to search")
			require.Zero(t, solverRequests.Load(), "a country block is not a solver challenge")
			require.NoError(t, s.Close())
		})
	}
}

func TestCountryRestrictionAfterSearchOrSparseDetail(t *testing.T) {
	for _, mode := range []string{"search detail", "sparse retry"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
			s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				body := "<body>" + countryNotice + "</body>"
				if calls == 1 {
					if mode == "search detail" {
						body = `<html><body><div class="movie-list"><div class="item"><a href="/v/fixture"><div class="video-title"><strong>ABC-123</strong> Movie</div></a></div></div></body></html>`
					} else {
						body = "<body>Empty page</body>"
					}
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			}))
			var result *models.ScraperResult
			var err error
			if mode == "search detail" {
				result, err = s.Search(context.Background(), "ABC-123")
			} else {
				result, err = s.ScrapeURL(context.Background(), "https://javdb.com/v/fixture")
			}
			require.Nil(t, result)
			requireCountryBlocked(t, err)
			require.Equal(t, 2, calls)
		})
	}
}

func TestCurrentScopeJavDBFetchBoundary(t *testing.T) {
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			BaseURL:     "https://javdb.com",
			RateLimiter: ratelimit.NewLimiter(time.Hour),
			Client: resty.New().SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
				t.Error("invalid or cancelled request must not reach transport")
				return nil, context.Canceled
			})),
		},
	}
	for _, raw := range []string{"http://%", "file:///tmp/movie", "https:///missing-host", "http://127.0.0.1/private", "https://192.0.2.1/movie"} {
		t.Run(raw, func(t *testing.T) {
			for _, fetch := range []func(context.Context, string) (string, error){s.fetchPageCtx, s.fetchPageDirectCtx} {
				body, err := fetch(context.Background(), raw)
				require.Empty(t, body)
				require.Error(t, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, fetch := range []func(context.Context, string) (string, error){s.fetchPageCtx, s.fetchPageDirectCtx} {
		body, err := fetch(ctx, "https://javdb.com/v/fixture")
		require.Empty(t, body)
		require.ErrorIs(t, err, context.Canceled)
	}
}

func TestCurrentScopeJavDBListFiltering(t *testing.T) {
	for _, tc := range []struct {
		html string
		want []string
	}{
		{`<div>first, --, second / 未知</div>`, []string{"first", "second", "未知"}},
		{`<div>none, --</div>`, nil},
	} {
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(tc.html))
		require.NoError(t, err)
		require.Equal(t, tc.want, extractStringList(doc.Find("div")))
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<div><a> </a><a href="/actors/a">花子</a><a href="/actors/a">花子</a></div>`))
	require.NoError(t, err)
	cast := extractActresses(doc.Find("div"))
	require.Len(t, cast, 1)
	require.Equal(t, "花子", cast[0].JapaneseName)
	require.False(t, isNotAvailableValue(""))
}

func TestCurrentScopeJavDBScreenshotDeduplication(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<div class="preview-images"><a href="/one.jpg"></a><a href="/one.jpg"></a><a href=""></a><a href="/two.jpg"></a></div>`))
	require.NoError(t, err)
	require.Equal(t, []string{"https://javdb.com/one.jpg", "https://javdb.com/two.jpg"}, extractScreenshotURLs(doc, "https://javdb.com"))
}

func TestExtractFirstTextFinal_NoLink(t *testing.T) {
	htmlStr := `<div>Plain Text Only</div>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err != nil {
		t.Fatalf("Failed to parse HTML: %v", err)
	}
	result := extractFirstText(doc.Find("div"))
	if result != "Plain Text Only" {
		t.Errorf("expected 'Plain Text Only', got %q", result)
	}
}

func TestFetchPageCtxPropagatesContextErrorDuringSolve(t *testing.T) {
	challengeHTML := `<html><head><title>Just a moment...</title></head><body>Checking your browser before accessing</body></html>`

	cases := []struct {
		name           string
		directStatus   int
		directBody     string
		cancelOnSolve  bool
		timeout        time.Duration
		wantContextErr error
	}{
		{
			name:           "direct 403 canceled during solve",
			directStatus:   http.StatusForbidden,
			directBody:     "forbidden",
			cancelOnSolve:  true,
			wantContextErr: context.Canceled,
		},
		{
			name:           "direct challenge deadline exceeded during solve",
			directStatus:   http.StatusOK,
			directBody:     challengeHTML,
			timeout:        150 * time.Millisecond,
			wantContextErr: context.DeadlineExceeded,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var solves atomic.Int32
			solveStarted := make(chan struct{}, 1)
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
					case solveStarted <- struct{}{}:
					default:
					}
					<-r.Context().Done()
				default:
					_, _ = io.WriteString(w, `{"status":"ok"}`)
				}
			}))
			t.Cleanup(solver.Close)

			s := newScraper(&models.ScraperSettings{Enabled: true, UseFlareSolverr: true}, nil, models.FlareSolverrConfig{
				Enabled: true, URL: solver.URL, Timeout: 5,
			})
			require.NotNil(t, s.flaresolverr)
			t.Cleanup(func() { require.NoError(t, s.Close()) })
			s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: tc.directStatus,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(tc.directBody)),
					Request:    req,
				}, nil
			}))

			var (
				ctx    context.Context
				cancel context.CancelFunc
			)
			if tc.cancelOnSolve {
				ctx, cancel = context.WithCancel(context.Background())
				done := make(chan struct{})
				defer close(done)
				go func() {
					select {
					case <-solveStarted:
						cancel()
					case <-done:
					}
				}()
			} else {
				ctx, cancel = context.WithTimeout(context.Background(), tc.timeout)
			}
			defer cancel()

			html, err := s.fetchPageCtx(ctx, "https://javdb.com/v/fixture")

			require.ErrorIs(t, err, tc.wantContextErr)
			_, isScraperErr := models.AsScraperError(err)
			assert.False(t, isScraperErr)
			assert.Empty(t, html)
			assert.Equal(t, int32(1), solves.Load())
		})
	}
}

func TestGenderHintFromSymbolSiblingDeep2_NilSelection(t *testing.T) {
	hint := genderHintForAnchor(nil, nil)
	assert.Equal(t, "", hint)
}

func TestNodeAttrDeep2(t *testing.T) {
	html := `<div class="test-class" id="test-id">content</div>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	assert.NoError(t, err)

	div := doc.Find("div").First()
	assert.Equal(t, 1, div.Length())
	if div.Length() > 0 && len(div.Nodes) > 0 {
		assert.Equal(t, "test-class", nodeAttr(div.Nodes[0], "class"))
		assert.Equal(t, "test-id", nodeAttr(div.Nodes[0], "id"))
		assert.Equal(t, "", nodeAttr(div.Nodes[0], "nonexistent"))
	}
}

func TestParseRatingDeep2_EmptyString(t *testing.T) {
	r := parseRating("")
	assert.Nil(t, r)
}

func TestHasDetailMetadataDeep2_NilResult(t *testing.T) {
	assert.False(t, hasDetailMetadata(nil, "ABC-123"))
}

func mustDoc(t *testing.T, html string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	return doc
}

func newTestScraper() *scraper {
	return newScraper(&models.ScraperSettings{Enabled: true, RateLimit: 100}, nil, models.FlareSolverrConfig{})
}

func TestParseHTML_ExtractsID(t *testing.T) {
	s := newTestScraper()
	html := `<html><body>
		<div class="movie-panel-info">
			<div class="panel-block"><strong>番號</strong><span class="value">IPX-535</span></div>
		</div></body></html>`
	doc := mustDoc(t, html)
	result, err := s.ParseHTML(doc, "https://javdb.com/v/abc123")
	require.NoError(t, err)
	assert.Equal(t, "IPX-535", result.ID)
}

func TestScrapeURL_Miss2_ExtractIDFailure(t *testing.T) {
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Enabled:     true,
			BaseURL:     "https://javdb.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Client:      resty.New(),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	const target = "https://javdb.com/search?q=test"
	const detail = `<html><body>
<h2 class="title is-4"><strong>IPX-999</strong> Local fallback title</h2>
<div class="movie-panel-info"><div class="panel-block"><strong>片商:</strong><span class="value"><a>Fixture maker</a></span></div></div>
</body></html>`
	requests := 0
	s.Client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		assert.Equal(t, http.MethodGet, req.Method)
		assert.Equal(t, target, req.URL.String())
		return (&staticRoundTripper{responses: map[string]string{target: detail}}).RoundTrip(req)
	}))

	// A URL without /v/ has no fallback ID, but metadata still supplies one.
	result, err := s.ScrapeURL(context.Background(), target)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "IPX-999", result.ID)
	assert.Equal(t, "Local fallback title", result.Title)
	assert.Equal(t, "Fixture maker", result.Maker)
	assert.Equal(t, target, result.SourceURL)
	assert.Equal(t, 1, requests)
}

// --- fetchPageDirectCtx: non-200 returns status error ---

func TestExtractIDFromURL_Miss2_ParseError(t *testing.T) {
	s := &scraper{BaseScraper: scraperutil.BaseScraper{BaseURL: "https://javdb.com"}}
	_, err := s.ExtractIDFromURL("://not-a-valid-url")
	require.Error(t, err)
}

func TestTrimNumericPadding_Miss2(t *testing.T) {
	assert.Equal(t, "IPX5", trimNumericPadding("IPX005"))
	assert.Equal(t, "IPX0", trimNumericPadding("IPX000"))
	assert.Equal(t, "IPX", trimNumericPadding("IPX")) // no digits
	assert.Equal(t, "IPX5A", trimNumericPadding("IPX005A"))
}

// --- parseDetailPage: male-only cast row excluded ---

func TestParseDetailPage_Miss2_MaleOnlyRowExcluded(t *testing.T) {
	html := `
<html><body>
	<h2 class="title is-4"><strong>MAL-001</strong> Male Only Test</h2>
	<div class="movie-panel-info">
		<div class="panel-block"><strong>男優:</strong><span class="value">
			<a href="/a/1">Male Actor</a>
		</span></div>
	</div>
</body></html>`
	doc := docFromHTMLMiss(t, html)

	s := &scraper{BaseScraper: scraperutil.BaseScraper{BaseURL: "https://javdb.com"}}
	result := s.parseDetailPage(doc, "https://javdb.com/v/test", "MAL-001")
	assert.Len(t, result.Actresses, 0)
}

// --- extractFirstURL: data-original preferred over src ---

func TestScrapeURL_Disabled(t *testing.T) {
	s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: false}}
	_, err := s.ScrapeURL(context.Background(), "https://javdb.com/v/abc123")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

func TestScrapeURL_WrongHost(t *testing.T) {
	s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, BaseURL: "https://javdb.com"}}
	_, err := s.ScrapeURL(context.Background(), "https://example.com/page")
	require.Error(t, err)
	scraperErr, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, models.ScraperErrorKindNotFound, scraperErr.Kind)
}

func TestNewScraper_WithFlareSolverr(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true, UseFlareSolverr: true}, nil, models.FlareSolverrConfig{})
	require.NotNil(t, s)
}

func TestExtractActresses_MixedGenderWithSymbols(t *testing.T) {
	html := `
	<span class="value">
		<strong class="symbol female">♀</strong><a href="/a/1">Female Actress</a>
		<strong class="symbol male">♂</strong><a href="/a/2">Male Actor</a>
	</span>`
	doc := docFromHTMLMiss(t, html)
	sel := doc.Find(".value").First()

	actresses := extractActresses(sel)
	require.Len(t, actresses, 1)
	assert.Equal(t, "Female Actress", actresses[0].JapaneseName)
}

func TestExtractActresses_Empty(t *testing.T) {
	html := `<span class="value"></span>`
	doc := docFromHTMLMiss(t, html)
	sel := doc.Find(".value").First()

	actresses := extractActresses(sel)
	assert.Nil(t, actresses)
}

func TestScanSymbolSibling_NoSymbolClass(t *testing.T) {
	html := `<span><a href="/a/1">Actress</a><strong class="other">text</strong></span>`
	doc := docFromHTMLMiss(t, html)
	anchor := doc.Find("a").First()
	require.Len(t, anchor.Nodes, 1)

	result, _ := scanSymbolSiblingUsed(anchor.Nodes[0], true, nil)
	assert.Equal(t, "", result)
}

func TestScanSymbolSibling_FemaleSymbolText(t *testing.T) {
	html := `<span><strong class="symbol">♀</strong><a href="/a/1">Actress</a></span>`
	doc := docFromHTMLMiss(t, html)
	anchor := doc.Find("a").First()
	require.Len(t, anchor.Nodes, 1)

	result, _ := scanSymbolSiblingUsed(anchor.Nodes[0], false, nil)
	assert.Equal(t, "female", result)
}

func TestScanSymbolSibling_MaleSymbolText(t *testing.T) {
	html := `<span><a href="/a/1">Actor</a><strong class="symbol">♂</strong></span>`
	doc := docFromHTMLMiss(t, html)
	anchor := doc.Find("a").First()
	require.Len(t, anchor.Nodes, 1)

	result, _ := scanSymbolSiblingUsed(anchor.Nodes[0], true, nil)
	assert.Equal(t, "male", result)
}

func TestIsLikelyMaleActorLink_ContextMaleSymbol(t *testing.T) {
	html := `<div>♂<a href="/a/1">Actor</a></div>`
	doc := docFromHTMLMiss(t, html)
	sel := doc.Find("a").First()
	assert.True(t, isLikelyMaleActorLink(sel))
}

func TestExtractScreenshotURLs_LoginLink(t *testing.T) {
	html := `
	<div class="tile-images preview-images">
		<a href="https://javdb.com/login"><img src="https://img.example.com/thumb1.jpg" /></a>
		<a href="https://img.example.com/shot1.jpg"><img src="https://img.example.com/thumb1.jpg" /></a>
	</div>`
	doc := docFromHTMLMiss(t, html)

	urls := extractScreenshotURLs(doc, "https://javdb.com")
	assert.Len(t, urls, 1)
	assert.Contains(t, urls[0], "shot1.jpg")
}

func TestExtractScreenshotURLs_ImgFallback(t *testing.T) {
	html := `
	<div class="preview-images">
		<img data-original="https://img.example.com/lazy1.jpg" />
	</div>`
	doc := docFromHTMLMiss(t, html)

	urls := extractScreenshotURLs(doc, "https://javdb.com")
	assert.Len(t, urls, 1)
	assert.Contains(t, urls[0], "lazy1.jpg")
}

func TestParseRating_ZeroValues(t *testing.T) {
	r := parseRating("0分 (0人評價)")
	assert.Nil(t, r) // both score and votes are 0
}

func docFromHTMLMiss(t *testing.T, raw string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("goquery.NewDocumentFromReader() error = %v", err)
	}
	return doc
}

// The fixtures below are verbatim cast panels captured from real JavDB detail
// pages (via the Wayback Machine, since JavDB geo-blocks direct access). They
// pin the extraction behaviour against production markup rather than synthetic
// HTML: male co-stars carry a ♂ marker and must never reach the actress list.
func loadJavDBFixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return string(data)
}

func extractFixtureActresses(t *testing.T, name string) []models.ActressInfo {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(loadJavDBFixture(t, name)))
	if err != nil {
		t.Fatalf("parse fixture %s: %v", name, err)
	}
	return extractActresses(doc.Find(".value").First())
}

func TestExtractActressesRealJavDBCastPanels(t *testing.T) {
	cases := []struct {
		fixture string
		want    []string
		thumbs  map[string]string
	}{
		{
			fixture: "real_cast_dsvr033.html",
			want:    []string{"美谷朱里"},
			thumbs:  map[string]string{"美谷朱里": "https://c0.jdbstatic.com/avatars/gy/gyRE.jpg"},
		},
		{
			fixture: "real_cast_eyan172.html",
			want:    []string{"白石みき"},
			thumbs:  map[string]string{"白石みき": "https://c0.jdbstatic.com/avatars/qd/qDQy6.jpg"},
		},
		{
			fixture: "real_cast_avsa176.html",
			want:    []string{"佐藤あいり"},
			thumbs:  map[string]string{"佐藤あいり": "https://c0.jdbstatic.com/avatars/ga/GaG7.jpg"},
		},
		{
			fixture: "real_cast_live_eyan172.html",
			want:    []string{"白石みき"},
			thumbs:  map[string]string{"白石みき": "https://c0.jdbstatic.com/avatars/qd/qDQy6.jpg"},
		},
		{
			fixture: "real_cast_live_sone227.html",
			want:    []string{"金松季歩"},
			thumbs:  map[string]string{"金松季歩": "https://c0.jdbstatic.com/avatars/rd/RdZe8.jpg"},
		},
		{
			fixture: "real_cast_live_sone297.html",
			want:    []string{"仁藤さや香"},
			thumbs:  map[string]string{"仁藤さや香": "https://c0.jdbstatic.com/avatars/p3/p3Wye.jpg"},
		},
		{
			// Mirror variant: the female marker is missing while male markers
			// remain, which is how actresses disappeared and male actors leaked
			// into the catalog before the extraction fix.
			fixture: "real_cast_partial_markers.html",
			want:    []string{"白石みき"},
			thumbs:  map[string]string{"白石みき": "https://c0.jdbstatic.com/avatars/qd/qDQy6.jpg"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.fixture, func(t *testing.T) {
			actresses := extractFixtureActresses(t, tc.fixture)
			require.Len(t, actresses, len(tc.want), "got %v", actressNames(actresses))
			for i, want := range tc.want {
				assert.Equal(t, want, actresses[i].JapaneseName)
			}
			for _, actress := range actresses {
				assert.Equal(t, tc.thumbs[actress.JapaneseName], actress.ThumbURL, "thumb for %s", actress.JapaneseName)
			}
		})
	}
}

// TestParseDetailPageRealArchivedDetailPage runs the full detail parser over a
// complete JavDB detail page captured from production (Wayback Machine copy of
// https://javdb.com/v/00Akq, EYAN-172). The page lists one actress plus two male
// co-stars, so it pins both the actress extraction and the male-actor exclusion
// on real markup instead of synthetic fragments.
func TestParseDetailPageRealArchivedDetailPage(t *testing.T) {
	raw, err := os.ReadFile("testdata/real_detail_eyan172.html.gz")
	require.NoError(t, err)

	zr, err := gzip.NewReader(bytes.NewReader(raw))
	require.NoError(t, err)
	defer func() { _ = zr.Close() }()

	doc, err := goquery.NewDocumentFromReader(zr)
	require.NoError(t, err)

	s := &scraper{BaseScraper: scraperutil.BaseScraper{BaseURL: "https://javdb.com"}}
	result := s.parseDetailPage(doc, "https://javdb.com/v/00Akq", "EYAN-172")

	assert.Equal(t, "EYAN-172", result.ID)
	require.Len(t, result.Actresses, 1, "got %v", actressNames(result.Actresses))
	assert.Equal(t, "白石みき", result.Actresses[0].JapaneseName)
	assert.Equal(t, "https://c0.jdbstatic.com/avatars/qd/qDQy6.jpg", result.Actresses[0].ThumbURL)

	for _, actress := range result.Actresses {
		assert.NotEqual(t, "マッスル澤野", actress.JapaneseName)
		assert.NotEqual(t, "鮫島", actress.JapaneseName)
	}
}

func TestSearch_FailsWhenDirectRetryStillSparse(t *testing.T) {
	searchHTML := `
<html><body>
	<div class="movie-list">
		<div class="item">
			<a href="/v/retry123">
				<div class="video-title"><strong>IPX-123</strong> Retry Title</div>
			</a>
		</div>
	</div>
</body></html>`
	sparseDetailHTML := `<html><body><h2 class="title is-4"><strong>IPX-123</strong> IPX-123</h2></body></html>`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/search"):
			_, _ = w.Write([]byte(searchHTML))
		case r.URL.Path == "/v/retry123":
			_, _ = w.Write([]byte(sparseDetailHTML))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New(),
			Enabled:     true,
			BaseURL:     server.URL,
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	result, err := scraper.Search(context.Background(), "IPX-123")
	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "non-detail content")
}

func TestOfflineEdgesConstructorInvalidProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://environment.invalid:8080")
	proxy := &models.ProxyConfig{Enabled: true, DefaultProfile: "broken", Profiles: map[string]models.ProxyProfile{"broken": {URL: "http://%invalid"}}}
	s := newScraper(&models.ScraperSettings{Enabled: true, Timeout: 3}, proxy, models.FlareSolverrConfig{})
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	require.NotNil(t, s.Client)
	require.Nil(t, s.flaresolverr)
	transport, ok := s.Client.GetClient().Transport.(*http.Transport)
	require.True(t, ok)
	require.Nil(t, transport.Proxy, "invalid configured proxy must not fall back to environment proxy")
	require.Equal(t, int64(3), int64(s.Client.GetClient().Timeout.Seconds()))
}

func TestOfflineEdgesSettingsValidation(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	Register(reg)
	validate := reg.GetValidateFn("javdb")
	require.NotNil(t, validate)
	for _, base := range []string{"", "https://javdb.com", "http://127.0.0.1:8080"} {
		require.NoError(t, validate(&models.ScraperSettings{BaseURL: base}))
	}
	require.Error(t, validate(&models.ScraperSettings{BaseURL: "ftp://javdb.com"}))
}

func TestOfflineEdgesVideoLookupFallsBackToSearch(t *testing.T) {
	var paths []string
	s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, BaseURL: "https://javdb.test", RateLimiter: ratelimit.NewLimiter(0)}}
	s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		paths = append(paths, req.URL.Path)
		body := ""
		switch req.URL.Path {
		case "/v/ABC123":
			body = `<html>not a detail page</html>`
		case "/search":
			require.Equal(t, "ABC123", req.URL.Query().Get("q"))
			body = `<div class="movie-list"><div class="item"><span class="uid">ABC-123</span></div><div class="item"><a href="/v/chosen"><span class="uid">ABC-123</span></a></div></div>`
		case "/v/chosen":
			body = remasterDetailPage("ABC-123")
		default:
			t.Errorf("unexpected request %s", req.URL)
			return nil, io.ErrUnexpectedEOF
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	result, err := s.Search(context.Background(), "ABC123")
	require.NoError(t, err)
	require.Equal(t, "ABC-123", result.ID)
	require.Equal(t, "Some Title", result.Title)
	require.Equal(t, "https://javdb.test/v/chosen", result.SourceURL)
	require.Equal(t, []string{"/v/ABC123", "/search", "/v/chosen"}, paths)
}

func TestOfflineEdgesScrapeCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := newMarkerTestScraper(nil)
	s.RateLimiter = ratelimit.NewLimiter(time.Hour)
	s.Client.SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("cancelled request dispatched")
		return nil, io.ErrUnexpectedEOF
	}))
	result, err := s.ScrapeURL(ctx, "https://javdb.test/v/fixture")
	require.Nil(t, result)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorContains(t, err, "failed to fetch JavDB page")
}

// x/net/html's documented 512-node limit includes implied html/body nodes.
// These fixtures are only about 2KB and do not require a failing reader seam.
func TestOfflineHTMLNestingLimit(t *testing.T) {
	_, err := goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 511)))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	t.Run("direct detail", func(t *testing.T) {
		s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
		calls := 0
		s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(strings.Repeat("<dl>", 511)))}, nil
		}))
		result, err := s.ScrapeURL(context.Background(), "https://javdb.com/v/abc123")
		require.Nil(t, result)
		require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
		require.Equal(t, 1, calls)
	})
}

func TestOfflineNestingLimitJavDBSearchAndRetry(t *testing.T) {
	for _, mode := range []string{"search parse", "detail parse", "direct retry", "search detail retry"} {
		t.Run(mode, func(t *testing.T) {
			s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
			calls, details := 0, 0
			s.Client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				body := strings.Repeat("<dl>", 511)
				if req.URL.Path == "/search" && mode != "search parse" {
					body = `<div class="movie-list"><div class="item"><a href="/v/abc123"><div class="uid">ABC-123</div></a></div></div>`
				}
				if strings.HasPrefix(req.URL.Path, "/v/") {
					details++
					if strings.Contains(mode, "retry") && details == 1 {
						body = `<html><title>Loading</title></html>`
					}
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(body))}, nil
			}))
			var result *models.ScraperResult
			var err error
			if mode == "direct retry" {
				result, err = s.ScrapeURL(context.Background(), "https://javdb.com/v/abc123")
			} else {
				result, err = s.Search(context.Background(), "ABC-123")
			}
			require.Nil(t, result)
			require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
			want := map[string]int{"search parse": 1, "detail parse": 2, "direct retry": 2, "search detail retry": 3}[mode]
			require.Equal(t, want, calls)
		})
	}
}

func TestPlainTextCastKeepsFirstOccurrence(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<div id="cast">春子 <span>、夏子</span> / 春子, 夏子</div>`))
	require.NoError(t, err)
	cast := doc.Find("#cast")
	require.Equal(t, []models.ActressInfo{{JapaneseName: "春子"}, {JapaneseName: "夏子"}}, extractActresses(cast))
	require.Equal(t, "春子 、夏子 / 春子, 夏子", nodeText(cast.Get(0)))
	require.Empty(t, nodeText(nil))
}

func TestFindDetailSelectionRejectsEmptyQuery(t *testing.T) {
	s := newMarkerTestScraper(nil)
	url, selectedID, err := s.findDetailSelectionCtx(context.Background(), " ")
	require.ErrorContains(t, err, "movie ID cannot be empty")
	assert.Empty(t, url)
	assert.Empty(t, selectedID)
}

func TestSearchRawAIDetailRetryKeepsSelectedIdentity(t *testing.T) {
	for _, detail := range []string{"DV-818AI", "DV-819AI"} {
		t.Run(detail, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasPrefix(r.URL.Path, "/search"):
					_, _ = w.Write([]byte(remasterSearchPage("DV-818AI")))
				case r.URL.Path == "/v/dv818ai":
					if requests.Add(1) == 1 {
						_, _ = w.Write([]byte(`<html><body></body></html>`))
						return
					}
					_, _ = w.Write([]byte(remasterDetailPage(detail)))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: resty.New(), Enabled: true, BaseURL: server.URL, RateLimiter: ratelimit.NewLimiter(0), Settings: models.ScraperSettings{Enabled: true}}}
			result, err := s.Search(context.Background(), "dv00899ai")
			require.Equal(t, int32(2), requests.Load())
			if detail == "DV-819AI" {
				require.Error(t, err)
				assert.Nil(t, result)
			} else {
				require.NoError(t, err)
				require.NotNil(t, result)
				assert.Equal(t, detail, result.ID)
			}
		})
	}
}

// detailIdentityMatchesQuery is the post-fetch guard mirroring the DMM
// side's pageDisplayIdentityMatchesQuery (rounds 16a/18/20a): the fetched
// detail page's own published ID must satisfy the marker query's folded
// identity, not just the search card's. The rank function carries the
// round-42 AI slot exemption (a raw AI cid accepts its display listing
// number-free), the H/HD marker-class fold, and the pinned series/number
// boundary; the variant rung keeps rejecting the base release.
func TestDetailIdentityMatchesQuery(t *testing.T) {
	for _, tc := range []struct {
		name     string
		query    string
		resultID string
		nilRes   bool
		want     bool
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
			var result *models.ScraperResult
			if !tc.nilRes {
				result = &models.ScraperResult{ID: tc.resultID}
			}
			assert.Equal(t, tc.want, detailIdentityMatchesQuery(result, tc.query))
		})
	}
}

// A sparse primary detail page whose direct retry also fails to fetch
// surfaces the wrapped retry error.
func TestSearchDetailRetryFetchErrorAfterSparsePage(t *testing.T) {
	sparseDetailHTML := `<html><body><h2 class="title is-4"><strong>SSIS-001</strong> SSIS-001</h2></body></html>`
	var detailRequests int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/search"):
			_, _ = w.Write([]byte(remasterSearchPage("SSIS-001")))
		case r.URL.Path == "/v/ssis001":
			if atomic.AddInt32(&detailRequests, 1) == 1 {
				_, _ = w.Write([]byte(sparseDetailHTML))
				return
			}
			http.Error(w, "boom", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New(),
			Enabled:     true,
			BaseURL:     server.URL,
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}
	_, err := scraper.Search(context.Background(), "SSIS-001")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parsed sparse detail page and direct retry failed")
}

func TestSearchCompactDigitSeriesPreservesRawControls(t *testing.T) {
	for _, tc := range []struct{ query, display string }{
		{"300mium00700h", "MIUM-700-HD"},
		{"300mium00700ai", "MIUM-818AI"},
		{"h_300mium700h", "MIUM-700H"},
		{"n_300mium700ai", "MIUM-818AI"},
		{"1rct156h", "RCT-156-HD"},
		{"1rct156ai", "RCT-818AI"},
		{"h_1rct156ai", "RCT-818AI"},
		{"9t28123h", "T28-123H"},
		{"300MIUM-700H", "300MIUM-700HD"},
	} {
		t.Run(tc.query+"/"+tc.display, func(t *testing.T) {
			s := digitSeriesTestScraper(tc.query, []string{tc.display}, tc.display)
			result, err := s.Search(context.Background(), tc.query)
			require.NoError(t, err)
			require.NotNil(t, result)
			assert.Equal(t, tc.display, result.ID)
		})
	}
}

func TestSearchCompactDigitSeriesSelectedDetailGuard(t *testing.T) {
	for _, detail := range []string{"300MIUM-700H", "300MIUM-700HD", "300MIUM700H", "", "MIUM-700H", "300MIUM-701H", "300MIUM-700AI", "300MIUM-700"} {
		t.Run(detail, func(t *testing.T) {
			s := digitSeriesTestScraper("300MIUM700H", []string{"300MIUM-700H"}, detail)
			result, err := s.Search(context.Background(), "300MIUM700H")
			if detail == "MIUM-700H" || detail == "300MIUM-701H" || detail == "300MIUM-700AI" || detail == "300MIUM-700" {
				require.Error(t, err)
				assert.Nil(t, result)
			} else {
				require.NoError(t, err)
				require.NotNil(t, result)
				if detail == "" {
					detail = "300MIUM-700H"
				}
				assert.Equal(t, detail, result.ID)
			}
		})
	}
}

func digitSeriesTestScraper(query string, cards []string, detail string) *scraper {
	responses := map[string]string{
		"https://javdb.test/search?q=" + url.QueryEscape(query) + "&f=all": remasterSearchPage(cards...),
	}
	for _, card := range cards {
		slug := strings.ToLower(strings.NewReplacer("-", "", "_", "").Replace(card))
		responses["https://javdb.test/v/"+slug] = remasterDetailPage(detail)
	}
	return newMarkerTestScraper(responses)
}

// Control: the same compact query resolves when the listing is the T-series
// release it names, spelled with the HD marker the query's folded H bridges.
func TestSearchCompactT28FourDigitQueryMatchesTSeriesRelease(t *testing.T) {
	s := newMarkerTestScraper(map[string]string{
		"https://javdb.test/search?q=t281234h&f=all": remasterSearchPage("T-281234-HD"),
		"https://javdb.test/v/t281234hd":             remasterDetailPage("T-281234-HD"),
	})
	res, err := s.Search(context.Background(), "t281234h")
	require.NoError(t, err, "the T-series HD spelling must match the compact query's folded H")
	require.NotNil(t, res)
	assert.Equal(t, "T-281234-HD", res.ID)
}

func TestAllDigits(t *testing.T) {
	assert.True(t, allDigits("28123"))
	assert.True(t, allDigits("0"))
	assert.False(t, allDigits(""))
	assert.False(t, allDigits("PPV535"))
	assert.False(t, allDigits("28 123"))
}

// remasterSearchPage renders a JavDB search result page listing the given IDs.
func remasterSearchPage(ids ...string) string {
	var b strings.Builder
	b.WriteString(`<html><body><div class="movie-list">`)
	for _, id := range ids {
		slug := strings.ToLower(strings.NewReplacer("-", "", "_", "").Replace(id))
		b.WriteString(`<div class="item"><a href="/v/` + slug + `">` +
			`<div class="video-title"><strong>` + id + `</strong> Some Title</div>` +
			`<div class="uid">` + id + `</div></a></div>`)
	}
	b.WriteString(`</div></body></html>`)
	return b.String()
}

// remasterDetailPage renders a minimal JavDB detail page for the given ID.
func remasterDetailPage(id string) string {
	return `<html><body>
		<h2 class="title is-4"><strong>` + id + `</strong> Some Title</h2>
		<div class="movie-panel-info">
			<div class="panel-block"><strong>日期:</strong><span class="value">2024-01-02</span></div>
		</div>
	</body></html>`
}

func newMarkerTestScraper(responses map[string]string) *scraper {
	client := resty.New()
	client.SetTransport(&staticRoundTripper{responses: responses})
	return &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "https://javdb.test",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}
}

// Control: when both releases are listed, the marker query resolves the
// remaster — the exact identity wins.
func TestSearchMarkerQueryResolvesListedRemaster(t *testing.T) {
	s := newMarkerTestScraper(map[string]string{
		"https://javdb.test/search?q=RCT-156H&f=all": remasterSearchPage("RCT-156", "RCT-156H"),
		"https://javdb.test/v/rct156":                remasterDetailPage("RCT-156"),
		"https://javdb.test/v/rct156h":               remasterDetailPage("RCT-156H"),
	})
	res, err := s.Search(context.Background(), "RCT-156H")
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, "RCT-156H", res.ID)
}

func TestVideoCodeOrdinaryBareShortcutContract(t *testing.T) {
	pageURL := "https://javdb.test/v/5aB3d"
	transport := &videoCodeContractTransport{staticRoundTripper: staticRoundTripper{responses: map[string]string{
		pageURL: remasterDetailPage("IPX-535"),
	}}}
	s := newMarkerTestScraper(nil)
	s.Client.SetTransport(transport)
	result, failure := scrape.NewQueryOnly(videoCodeContractRegistry{s}).QueryRaw(context.Background(), "5aB3d", "javdb")
	require.Nil(t, failure)
	require.NotNil(t, result)
	assert.Equal(t, "IPX-535", result.ID)
	assert.Equal(t, []string{pageURL}, transport.requests, "the existing non-marker shortcut is unchanged")
}

func TestMarkerShapedVideoCodeExplicitURLRequiresMetadata(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		requests   int
	}{
		{"sparse", "<html><body></body></html>", 2},
		{"challenge", "<html><head><title>Just a moment...</title></head><body>Checking your browser before accessing</body></html>", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pageURL := "https://javdb.test/v/5aB3h"
			transport := &videoCodeContractTransport{staticRoundTripper: staticRoundTripper{responses: map[string]string{
				pageURL: tc.body,
			}}}
			s := newMarkerTestScraper(nil)
			s.Client.SetTransport(transport)
			result, err := s.ScrapeURL(context.Background(), pageURL)
			require.Error(t, err)
			assert.Nil(t, result)
			require.Len(t, transport.requests, tc.requests)
			for _, requested := range transport.requests {
				assert.Equal(t, pageURL, requested)
			}
		})
	}
}

type videoCodeContractTransport struct {
	staticRoundTripper
	requests []string
}

func (t *videoCodeContractTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.requests = append(t.requests, req.URL.String())
	return t.staticRoundTripper.RoundTrip(req)
}

type videoCodeContractRegistry struct{ scraper models.Scraper }

func (r videoCodeContractRegistry) GetInstance(name string) (models.Scraper, bool) {
	return r.scraper, name == r.scraper.Name()
}
func (r videoCodeContractRegistry) GetInstancesByPriorityForInput([]string, string) []models.Scraper {
	return r.GetAllInstances()
}
func (r videoCodeContractRegistry) GetAllInstances() []models.Scraper {
	return []models.Scraper{r.scraper}
}
func (r videoCodeContractRegistry) Names() []string { return []string{r.scraper.Name()} }

func TestIdMatchRank(t *testing.T) {
	assert.Equal(t, idMatchExact, idMatchRank("ABC-123", "ABC123"))
	assert.Equal(t, idMatchNormalized, idMatchRank("ABC00123", "ABC123"))
	assert.Equal(t, idMatchNone, idMatchRank("ABC-123", "XYZ-456"))
}

func TestParseRuntime_Uncovered(t *testing.T) {
	assert.Equal(t, 120, parseRuntime("120 min"))
	assert.Equal(t, 90, parseRuntime("90"))
	assert.Equal(t, 0, parseRuntime(""))
	assert.Equal(t, 0, parseRuntime("no runtime"))
}

// TestTrimVariantSuffixV3 tests trimVariantSuffix with various inputs
func TestTrimVariantSuffixV3(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"AB123C", "AB123"},
		{"AB123", "AB123"},
		{"AB12", "AB12"},
		{"A", "A"},
		{"AB123AB", "AB123AB"}, // last char not A-Z or prev not 0-9
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, trimVariantSuffix(tt.input))
	}
}
