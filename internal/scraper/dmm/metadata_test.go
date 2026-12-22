package dmm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	cacheActressPageURL = "https://www.dmm.co.jp/mono/dvd/-/list/=/article=actress/id=777/"
	cacheActressThumb   = "https://pics.dmm.co.jp/mono/actjpgs/ai_ue.jpg"
	sone042SearchBody   = `{"data":{"legacySearchPPV":{"result":{"contents":[
{"id":"sone00425","packageImage":{"largeUrl":"https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/sone00425/sone00425pl.jpg"}},
{"id":"sone00420","packageImage":{"largeUrl":""}},
{"id":"sone00042","packageImage":{"largeUrl":"https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/sone00042/sone00042pl.jpg"}}
]}}}}`
	sone042DigitalCover = "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/sone00042/sone00042pl.jpg"
	star835DigitalCover = "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/1star00835/1star00835pl.jpg"
)

func contentJSON(id, largeURL string) string {
	return `{"id":"` + id + `","packageImage":{"largeUrl":"` + largeURL + `"}}`
}

type stubActressLookup struct {
	actress *models.Actress
	err     error
	calls   atomic.Int32
}

func (l *stubActressLookup) FindByDMMID(context.Context, int) (*models.Actress, error) {
	l.calls.Add(1)
	if l.err != nil {
		return nil, l.err
	}
	return l.actress, nil
}

func newActressCacheScraper(t *testing.T, pageStatus, imageStatus int) (*scraper, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	pageCalls, imageCalls := new(atomic.Int32), new(atomic.Int32)
	s := &scraper{rateLimiter: ratelimit.NewLimiter(0), settings: models.ScraperSettings{Enabled: true}}
	s.client = resty.New().SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		pageCalls.Add(1)
		assert.Equal(t, cacheActressPageURL, r.URL.String())
		return dmmFixtureResponse(r, pageStatus, `<html><title>女優(あいうえ)</title></html>`), nil
	}))
	s.thumbnailClient = resty.New().SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		imageCalls.Add(1)
		if imageStatus == 0 {
			return nil, errors.New("probe transport failure")
		}
		status := http.StatusNotFound
		if r.URL.String() == cacheActressThumb {
			status = imageStatus
		}
		resp := dmmFixtureResponse(r, status, "")
		if status == http.StatusFound {
			resp.Header.Set("Location", "https://pics.dmm.co.jp/mono/movie/adult/now_printing/now_printing.jpg")
		} else if status >= 300 && status < 400 {
			resp.Header.Set("Location", "https://proxy.invalid/blocked")
		}
		return resp, nil
	})).SetRedirectPolicy(httpclient.KeepRedirectResponse)
	return s, pageCalls, imageCalls
}

func TestActressThumbCacheAndLookup(t *testing.T) {
	for _, tc := range []struct {
		name        string
		pageStatus  int
		imageStatus int
		want        string
		wantCached  bool
	}{
		{"hit cached", http.StatusOK, http.StatusOK, cacheActressThumb, true},
		{"miss cached", http.StatusOK, http.StatusNotFound, "", true},
		{"placeholder redirect cached", http.StatusOK, http.StatusFound, "", true},
		{"other redirect not cached", http.StatusOK, http.StatusTemporaryRedirect, "", false},
		{"probe failure not cached", http.StatusOK, 0, "", false},
		{"server error not cached", http.StatusOK, http.StatusBadGateway, "", false},
		{"rate limit not cached", http.StatusOK, http.StatusTooManyRequests, "", false},
		{"refusal not cached", http.StatusOK, http.StatusForbidden, "", false},
		{"page failure not cached", http.StatusServiceUnavailable, http.StatusNotFound, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, pageCalls, imageCalls := newActressCacheScraper(t, tc.pageStatus, tc.imageStatus)
			assert.Equal(t, tc.want, s.tryActressThumbURLs(context.Background(), "", "", 777))
			firstPage, firstImages := pageCalls.Load(), imageCalls.Load()
			assert.Equal(t, tc.want, s.tryActressThumbURLs(context.Background(), "", "", 777))
			if tc.wantCached {
				assert.Equal(t, firstPage, pageCalls.Load())
				assert.Equal(t, firstImages, imageCalls.Load())
			} else {
				assert.Greater(t, pageCalls.Load(), firstPage)
			}
		})
	}

	t.Run("failed lookup does not cache miss", func(t *testing.T) {
		s, _, _ := newActressCacheScraper(t, http.StatusOK, http.StatusNotFound)
		lookup := &stubActressLookup{err: errors.New("database is locked")}
		s.actressLookup = lookup
		assert.Empty(t, s.tryActressThumbURLs(context.Background(), "", "", 777))
		lookup.err = nil
		lookup.actress = &models.Actress{DMMID: 777, ThumbURL: "https://pics.dmm.co.jp/mono/actjpgs/stored.jpg"}
		assert.Equal(t, lookup.actress.ThumbURL, s.tryActressThumbURLs(context.Background(), "", "", 777))
	})

	t.Run("cached miss does not hide stored thumbnail", func(t *testing.T) {
		s, pageCalls, _ := newActressCacheScraper(t, http.StatusOK, http.StatusNotFound)
		lookup := &stubActressLookup{}
		s.actressLookup = lookup
		assert.Empty(t, s.tryActressThumbURLs(context.Background(), "", "", 777))
		assert.Empty(t, s.tryActressThumbURLs(context.Background(), "", "", 777))
		assert.EqualValues(t, 1, pageCalls.Load())
		lookup.actress = &models.Actress{DMMID: 777, ThumbURL: "https://pics.dmm.co.jp/mono/actjpgs/stored.jpg"}
		assert.Equal(t, lookup.actress.ThumbURL, s.tryActressThumbURLs(context.Background(), "", "", 777))
		assert.EqualValues(t, 1, pageCalls.Load())
	})

	t.Run("ActressThumbFromDB config flag", func(t *testing.T) {
		lookup := &stubActressLookup{}
		assert.Nil(t, newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{}, dmmOptions{ActressLookup: lookup}).actressLookup)
		assert.Same(t, lookup, newScraper(&models.ScraperSettings{Enabled: true, ActressThumbFromDB: true}, nil, models.FlareSolverrConfig{}, dmmOptions{ActressLookup: lookup}).actressLookup)
	})

	t.Run("coalesces concurrent lookups", func(t *testing.T) {
		s, _, imageCalls := newActressCacheScraper(t, http.StatusOK, http.StatusOK)
		var pageCalls atomic.Int32
		s.client = resty.New().SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			pageCalls.Add(1)
			time.Sleep(100 * time.Millisecond)
			return dmmFixtureResponse(r, http.StatusOK, `<html><title>女優(あいうえ)</title></html>`), nil
		}))
		var wg sync.WaitGroup
		results := make([]string, 5)
		for i := range results {
			wg.Go(func() { results[i] = s.tryActressThumbURLs(context.Background(), "", "", 777) })
		}
		wg.Wait()
		for _, got := range results {
			assert.Equal(t, cacheActressThumb, got)
		}
		assert.EqualValues(t, 1, pageCalls.Load())
		assert.LessOrEqual(t, imageCalls.Load(), int32(2))
	})

	t.Run("shared lookup ignores caller cancellation", func(t *testing.T) {
		s, _, _ := newActressCacheScraper(t, http.StatusOK, http.StatusOK)
		release := make(chan struct{})
		started := make(chan struct{}, 1)
		s.client = resty.New().SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			started <- struct{}{}
			<-release
			return dmmFixtureResponse(r, http.StatusOK, `<html><title>女優(あいうえ)</title></html>`), nil
		}))
		leaderCtx, cancelLeader := context.WithCancel(context.Background())
		leader := make(chan string)
		go func() { leader <- s.tryActressThumbURLs(leaderCtx, "", "", 777) }()
		<-started
		follower := make(chan string)
		go func() { follower <- s.tryActressThumbURLs(context.Background(), "", "", 777) }()
		quitterCtx, cancelQuitter := context.WithCancel(context.Background())
		quitter := make(chan string)
		go func() { quitter <- s.tryActressThumbURLs(quitterCtx, "", "", 777) }()
		cancelQuitter()
		select {
		case got := <-quitter:
			assert.Empty(t, got)
		case <-time.After(time.Second):
			t.Fatal("cancelled caller kept waiting")
		}
		cancelLeader()
		assert.Empty(t, <-leader)
		close(release)
		assert.Equal(t, cacheActressThumb, <-follower)
	})
}

func TestNewScraper_MediaClientsFollowDownloadRouting(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { proxied.Add(1); w.WriteHeader(http.StatusOK) }))
	defer proxy.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer target.Close()
	global := &models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: proxy.URL}}}
	for _, tc := range []struct {
		name          string
		settings      models.ScraperSettings
		downloadProxy *models.ProxyConfig
		wantProxied   bool
	}{
		{"inherit scraper proxy", models.ScraperSettings{Enabled: true}, nil, true},
		{"download_proxy disabled", models.ScraperSettings{Enabled: true, Proxy: &models.ProxyConfig{Enabled: true}, DownloadProxy: &models.ProxyConfig{Enabled: false}}, nil, false},
		{"global download proxy overrides", models.ScraperSettings{Enabled: true, DownloadProxy: &models.ProxyConfig{Enabled: false}}, &models.ProxyConfig{Enabled: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newScraper(&tc.settings, global, models.FlareSolverrConfig{}, dmmOptions{DownloadProxy: tc.downloadProxy})
			for _, client := range []*resty.Client{s.thumbnailClient, s.mediaClient} {
				proxied.Store(0)
				resp, err := client.R().Head(target.URL + "/x.jpg")
				require.NoError(t, err)
				assert.Equal(t, http.StatusOK, resp.StatusCode())
				assert.Equal(t, tc.wantProxied, proxied.Load() > 0)
			}
		})
	}
}

func TestProbeActressThumbAndHelpers(t *testing.T) {
	const base = "https://pics.dmm.co.jp/mono/actjpgs/"
	s := &scraper{rateLimiter: ratelimit.NewLimiter(0), settings: models.ScraperSettings{Enabled: true}}
	s.client = resty.New().SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return dmmFixtureResponse(r, http.StatusOK, `<html><title>女優(はたのゆい)</title></html>`), nil
	}))
	var inFlight, peak, cancelled atomic.Int32
	hit := make(chan struct{})
	s.thumbnailClient = resty.New().SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		switch r.URL.String() {
		case base + "hatanoyu_i.jpg":
			<-hit
			return dmmFixtureResponse(r, http.StatusNotFound, ""), nil
		case base + "hatanoy_ui.jpg":
			return dmmFixtureResponse(r, http.StatusNotFound, ""), nil
		case base + "hatano_yui.jpg":
			close(hit)
			return dmmFixtureResponse(r, http.StatusOK, ""), nil
		}
		<-r.Context().Done()
		cancelled.Add(1)
		return nil, r.Context().Err()
	}))
	got, definitive := s.probeActressThumb(context.Background(), "", "", 777)
	assert.Equal(t, base+"hatano_yui.jpg", got)
	assert.True(t, definitive)
	assert.LessOrEqual(t, peak.Load(), int32(maxThumbProbes))
	assert.Positive(t, cancelled.Load())
	assert.Zero(t, inFlight.Load())

	var calls atomic.Int32
	bothIn := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			close(bothIn)
		}
		select {
		case <-bothIn:
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
		assert.Equal(t, http.MethodHead, r.Method)
		assert.Contains(t, []string{"/mono/actjpgs/hatano_yui.jpg", "/mono/actjpgs/yui_hatano.jpg"}, r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	ts := newTestDMMScraper(t)
	tsThumb := newTestDMMScraper(t)
	tsThumb.thumbnailClient.SetTransport(&dmmTestTransport{server: srv})
	assert.Equal(t, base+"hatano_yui.jpg", tsThumb.tryActressThumbURLs(context.Background(), "Yui", "Hatano", 0))
	assert.EqualValues(t, 2, calls.Load())

	noHira := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<html><head><title>Actress Page</title></head><body></body></html>`))
	}))
	defer noHira.Close()
	variants, _ := (&scraper{enabled: true, client: resty.New().SetTransport(&dmmTestTransport{server: noHira}), rateLimiter: ratelimit.NewLimiter(0), settings: models.ScraperSettings{Enabled: true}}).extractRomajiVariantsFromActressPageCtx(context.Background(), 12345)
	assert.Nil(t, variants)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	variants, ok := (&scraper{rateLimiter: ratelimit.NewLimiter(time.Hour)}).extractRomajiVariantsFromActressPageCtx(ctx, 12345)
	require.Empty(t, variants)
	require.False(t, ok)

	assert.Equal(t, 0, ts.extractActressFromLink(context.Background(), boundaryDocument(t, `<a>No href</a>`).Find("a").First()).DMMID)
	assert.Equal(t, 5567, extractActressID("/mono/dvd/-/list/=/article=actress/id=5567/"))
	assert.Nil(t, findNearestActressContainer(nil))
	actresses := []models.ActressInfo{}
	idx := map[int]int{}
	assert.False(t, upsertActressInfo(&actresses, idx, models.ActressInfo{DMMID: 0}))
	actresses = []models.ActressInfo{{DMMID: 1, JapaneseName: "テスト"}}
	idx = map[int]int{1: 0}
	assert.False(t, upsertActressInfo(&actresses, idx, models.ActressInfo{DMMID: 1, FirstName: "Test", LastName: "User"}))
	assert.Equal(t, "Test", actresses[0].FirstName)
	assert.Equal(t, "User", actresses[0].LastName)
	assert.Equal(t, "テスト", actresses[0].JapaneseName)
	assert.False(t, upsertActressInfo(&actresses, idx, models.ActressInfo{DMMID: 1, ThumbURL: "https://example.com/thumb.jpg"}))
	assert.Equal(t, "https://example.com/thumb.jpg", actresses[0].ThumbURL)
	assert.Empty(t, ts.extractActresses(context.Background(), boundaryDocument(t, `<table><tr><td>Actress</td><td><a href="?actress=9103">購入前チェック</a></td></tr></table>`)))
	assert.Empty(t, ts.extractActresses(context.Background(), boundaryDocument(t, `<table><tr><td>Actress:</td></tr></table>`)))
	assert.Empty(t, ts.extractActressesFromStreamingPage(context.Background(), boundaryDocument(t, `<h2>この商品に出演しているAV女優</h2><p>No links here</p>`)))
	assert.GreaterOrEqual(t, len(ts.extractActressesFromStreamingPage(context.Background(), boundaryDocument(t, `<h2>この商品に出演しているAV女優</h2><div><a href="?actress=111">First Match</a></div><h2>この商品に出演しているAV女優</h2><div><a href="?actress=222">Second Match</a></div>`))), 1)
	assert.Contains(t, extractActressThumbURL(boundaryDocument(t, `<div><source srcset="https://pics.dmm.co.jp/mono/actjpgs/source_test.jpg" /><a href="?actress=1">Name</a></div>`).Find("a").First()), "source_test.jpg")
	assert.Empty(t, extractActressThumbURL(boundaryDocument(t, `<html><body></body></html>`).Find(".nonexistent")))
	a := ts.extractActressFromLink(context.Background(), boundaryDocument(t, `<a href="?actress=444"><img srcset="https://pics.dmm.co.jp/mono/actjpgs/srcset_desc.jpg 2x" />Name</a>`).Find("a").First())
	assert.Equal(t, 444, a.DMMID)
	assert.Contains(t, a.ThumbURL, "srcset_desc.jpg")
	for _, tc := range []struct{ raw, want string }{
		{"", ""},
		{"https://pics.dmm.co.jp/img.jpg", "https://pics.dmm.co.jp/img.jpg"},
		{"https://example.com/img.jpg", ""},
		{"https://pics.dmm.co.jp/img.jpg, https://pics.dmm.co.jp/img2x.jpg 2x", "https://pics.dmm.co.jp/img.jpg"},
		{"https://pics.dmm.co.jp/img.jpg\t", "https://pics.dmm.co.jp/img.jpg"},
		{"/path/img.jpg", "https://video.dmm.co.jp/path/img.jpg"},
		{"//example.com/img.jpg", ""},
		{"//pics.dmm.co.jp/img.jpg", "https://pics.dmm.co.jp/img.jpg"},
		{"file:///etc/passwd", ""},
	} {
		assert.Equal(t, tc.want, normalizeActressThumbURL(tc.raw), tc.raw)
	}
	amp := normalizeActressThumbURL("https://pics.dmm.co.jp/test.jpg?x=1&amp;y=2")
	assert.Contains(t, amp, "test.jpg")
	assert.NotContains(t, amp, "&amp;")
}

func TestJSONLDExtraction(t *testing.T) {
	for _, tc := range []struct {
		name      string
		html      string
		expectNil bool
	}{
		{"valid Product", `<script type="application/ld+json">{"@type":"Product","name":"Test Movie","description":"Test description","sku":"ipx00535"}</script>`, false},
		{"non-Product", `<script type="application/ld+json">{"@type":"VideoObject","name":"Test Video"}</script>`, true},
		{"invalid JSON", `<script type="application/ld+json">{ invalid json</script>`, true},
		{"no script", `<body>No JSON-LD here</body>`, true},
		{"first Product wins", `<script type="application/ld+json">{"@type":"Product","name":"First"}</script><script type="application/ld+json">{"@type":"Organization","name":"Org"}</script>`, false},
	} {
		res := extractJSONLD(boundaryDocument(t, tc.html))
		if tc.expectNil {
			assert.Nil(t, res, tc.name)
		} else {
			require.NotNil(t, res, tc.name)
			assert.Equal(t, "Product", res.Type)
		}
	}

	for _, tc := range []struct {
		val  any
		want int
	}{
		{"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535pl.jpg", 1},
		{[]any{"https://pics.dmm.co.jp/1.jpg", "https://pics.dmm.co.jp/2.jpg", "https://pics.dmm.co.jp/3.jpg"}, 3},
		{"", 0}, {[]any{}, 0}, {[]any{"https://pics.dmm.co.jp/1.jpg", "", "https://pics.dmm.co.jp/2.jpg"}, 2},
		{nil, 0}, {12345, 0}, {[]any{"https://pics.dmm.co.jp/1.jpg", 123, "https://pics.dmm.co.jp/2.jpg", nil}, 2},
	} {
		imgs := getImagesFromJSONLD(tc.val)
		assert.Len(t, imgs, tc.want)
		for _, img := range imgs {
			assert.Contains(t, img, "http")
		}
	}

	for _, tc := range []struct{ raw, want string }{
		{"2024-01-15", "2024-01-15"}, {"01/15/2024", ""}, {"", ""}, {"2024-13-32", ""}, {"2024-02-29", "2024-02-29"}, {"2024-01", ""},
	} {
		got := parseReleaseDateFromJSONLD(tc.raw)
		if tc.want == "" {
			assert.Nil(t, got, tc.raw)
		} else {
			require.NotNil(t, got, tc.raw)
			assert.Equal(t, tc.want, got.Format("2006-01-02"))
		}
	}

	for _, tc := range []struct {
		name string
		html string
		keys []string
		vals map[string]any
	}{
		{"complete", `<script type="application/ld+json">{"@type":"Product","name":"Test Movie Title","description":"Test movie description","sku":"ipx00535","brand":{"name":"Test Studio"},"image":["https://pics.dmm.co.jp/cover.jpg","https://pics.dmm.co.jp/screenshot1.jpg","https://pics.dmm.co.jp/screenshot2.jpg"],"subjectOf":{"contentUrl":"https://cc3001.dmm.co.jp/litevideo/sample.mp4","uploadDate":"2024-01-15","genre":["Drama","Romance","Action"]},"aggregateRating":{"ratingValue":4.5,"ratingCount":100}}</script>`,
			[]string{"title", "description", "content_id", "maker", "cover_url", "screenshots", "trailer_url", "release_date", "genres", "rating_value", "rating_count"},
			map[string]any{"title": "Test Movie Title", "description": "Test movie description", "content_id": "ipx00535", "maker": "Test Studio", "rating_value": 9.0, "rating_count": 100}},
		{"minimal", `<script type="application/ld+json">{"@type":"Product","name":"Minimal Movie"}</script>`, []string{"title"}, map[string]any{"title": "Minimal Movie"}},
		{"none", `<body>No JSON-LD</body>`, nil, nil},
		{"normalization", `<script type="application/ld+json">{"@type":"Product","name":"Normalized Movie","image":["https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535ps.jpg","https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535-1.jpg","https://awsimgsrc.dmm.co.jp/pics_dig/video/ipx00535/ipx00535-2.jpg"]}</script>`,
			[]string{"title", "cover_url", "screenshots"},
			map[string]any{"title": "Normalized Movie", "cover_url": "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535pl.jpg"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			md := extractMetadataFromJSONLD(boundaryDocument(t, tc.html))
			for _, k := range tc.keys {
				assert.Contains(t, md, k)
			}
			for k, v := range tc.vals {
				assert.Equal(t, v, md[k], k)
			}
			if ss, ok := md["screenshots"].([]string); ok {
				for _, u := range ss {
					assert.NotContains(t, u, "?")
					assert.NotContains(t, u, "#")
					assert.NotContains(t, u, "awsimgsrc")
					base := u[strings.LastIndex(u, "/")+1:]
					if strings.Contains(base, "-") {
						assert.Contains(t, strings.ToLower(base), "jp-")
					}
				}
			}
		})
	}

	fm := map[string]any{"rating": 9.5, "int_value": 10, "string_num": "8.5", "string_text": "not a number", "nil_value": nil}
	assert.Equal(t, 9.5, getFloat64FromMetadata(fm, "rating"))
	assert.Equal(t, 10.0, getFloat64FromMetadata(fm, "int_value"))
	assert.Equal(t, 8.5, getFloat64FromMetadata(fm, "string_num"))
	assert.Equal(t, 0.0, getFloat64FromMetadata(fm, "string_text"))
	assert.Equal(t, 0.0, getFloat64FromMetadata(fm, "missing"))

	im := map[string]any{"votes": 100, "float_value": 99.9, "string_num": "85", "string_text": "not a number", "nil_value": nil}
	assert.Equal(t, 100, getIntFromMetadata(im, "votes"))
	assert.Equal(t, 99, getIntFromMetadata(im, "float_value"))
	assert.Equal(t, 85, getIntFromMetadata(im, "string_num"))
	assert.Equal(t, 0, getIntFromMetadata(im, "string_text"))
	assert.Equal(t, 0, getIntFromMetadata(im, "missing"))
}

func TestVideoDMMExtractionAndNormalization(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, &models.ProxyConfig{}, models.FlareSolverrConfig{}, createTestDMMOptions(false, false))
	for _, tc := range []struct{ html, want string }{
		{`<meta property="og:description" content="This is the OG description.">`, "This is the OG description."},
		{`<meta name="description" content="This is the meta description.">`, "This is the meta description."},
		{`<body>No description here</body>`, ""},
		{`<script type="application/ld+json">{"description":"JSON-LD only"}</script>`, ""},
		{`<meta property="og:description" content="OG description"><meta name="description" content="Meta description">`, "OG description"},
	} {
		assert.Equal(t, tc.want, s.extractDescriptionNewSite(boundaryDocument(t, tc.html)))
	}

	for _, tc := range []struct{ html, cid, want string }{
		{`<meta property="og:image" content="https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/ipx00535/ipx00535ps.jpg">`, "", "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535pl.jpg"},
		{`<meta property="og:image" content="https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/ipx00535/ipx00535ps.jpg?size=large">`, "", "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535pl.jpg"},
		{`<div style="background-image: url(//pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg);"></div>`, "", "https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg"},
		{`<div style='background-image: url("//pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg");'></div>`, "", "https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg"},
		{`<div style="background-image: url('//pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg');"></div>`, "", "https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg"},
		{`<div style="background-image: url(https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg);"></div>`, "", "https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg"},
		{`<div style="background-image: url(//pics.dmm.co.jp/digital/amateur/ORECO183/ORECO183jp.jpg);"></div>`, "", "https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg"},
		{`<div style="background-image: url(//pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp.jpg);"></div>`, "", "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535pl.jpg"},
		{`<img src="https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/ipx00535/ipx00535pl.jpg?v=1" />`, "", "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535pl.jpg"},
		{`<img src="https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535pl.jpg?v=1" />`, "", "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535pl.jpg"},
		{`<body></body>`, "oreco183", "https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg"},
		{`<body></body>`, "", ""},
		{`<div style="background-image: none"></div><div style="background-image: url('//pics.dmm.co.jp/digital/video/abc00123/abc00123pl.jpg')"></div><div style="background-image: url('//pics.dmm.co.jp/digital/video/xyz00456/xyz00456pl.jpg')"></div><img src="https://pics.dmm.co.jp/digital/video/other001/other001pl.jpg">`, "ignored001", "https://awsimgsrc.dmm.com/dig/digital/video/abc00123/abc00123pl.jpg"},
		{`<img src="logo.png"><img src="avatar.png"><img src="icon.png"><img src="banner.png"><img src="button.png"><img src="other.png">`, "ORECO183", "https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg"},
		{`<img src="logo.png"><img src="other.png">`, "", ""},
	} {
		assert.Equal(t, tc.want, s.extractCoverURLNewSite(boundaryDocument(t, tc.html), tc.cid))
	}

	for _, tc := range []struct{ raw, want string }{
		{"//cdn.dmm.co.jp/litevideo/freepv/123/ipx00535/ipx00535_dmb_w.mp4", "https://cdn.dmm.co.jp/litevideo/freepv/123/ipx00535/ipx00535_dmb_w.mp4"},
		{"https://cdn.dmm.co.jp/video/trailer.mp4", "https://cdn.dmm.co.jp/video/trailer.mp4"},
		{"http://cdn.dmm.co.jp/video/trailer.mp4", "http://cdn.dmm.co.jp/video/trailer.mp4"},
		{`https:\/\/cdn.dmm.co.jp\/video\/trailer.mp4`, "https://cdn.dmm.co.jp/video/trailer.mp4"},
		{"https://cdn.dmm.co.jp/video/trailer.mp4?v=123&t=456", "https://cdn.dmm.co.jp/video/trailer.mp4"},
		{`\/\/cdn.dmm.co.jp\/video.mp4`, "//cdn.dmm.co.jp/video.mp4"},
		{`\/\/cdn.dmm.co.jp\/video\/trailer.mp4?v=123`, "//cdn.dmm.co.jp/video/trailer.mp4"},
		{"", ""},
		{"https://cdn.dmm.co.jp/video.mp4#start", "https://cdn.dmm.co.jp/video.mp4#start"},
	} {
		assert.Equal(t, tc.want, normalizeTrailerURL(tc.raw))
	}

	doc := boundaryDocument(t, `<div></div><div style=""></div><div style="background-image: url(https://example.com/cover.jpg)"></div><img><img src=""><img src="https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/abc/abc-1.jpg?size=large"><a>Trailer</a><a onclick="">Trailer</a><a onclick="video('https://example.com/trailer.mp4')">Trailer</a>`)
	require.Equal(t, "https://example.com/cover.jpg", s.extractCoverURLNewSite(doc, "abc"))
	require.Equal(t, []string{"https://pics.dmm.co.jp/digital/video/abc/abc-1.jpg"}, s.extractScreenshotsNewSite(doc))
	require.Equal(t, "https://example.com/trailer.mp4", s.extractTrailerURLNewSite(doc))
}

func TestVideoSearchFlows(t *testing.T) {
	t.Run("av shell resolution", func(t *testing.T) {
		const direct = "https://video.dmm.co.jp/av/content/?id=1fsvss00004&i3_ref=search&i3_ord=11&dmmref=video_search"
		const cover = "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/1fsvss00004/1fsvss00004pl.jpg"
		const other = `{"id":"11fsvss00004","title":"Other channel"}`
		const neighbor = `{"id":"1fsvss00040","title":"Other number"}`
		const exact = `{"id":"1fsvss00004","title":"VR product","packageImage":{"largeUrl":"` + cover + `"}}`
		for _, tc := range []struct {
			name, body   string
			search, miss bool
		}{
			{"direct URL", searchBody(other, neighbor, exact), false, false},
			{"display ID", searchBody(other, neighbor, exact), true, false},
			{"no exact CID", searchBody(other, neighbor), false, true},
			{"display ID no exact CID", searchBody(other, neighbor), true, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := newVideoSearchScraper(roundTripFunc(func(r *http.Request) (*http.Response, error) {
					switch {
					case r.URL.String() == videoSearchAPIURL:
						body, err := io.ReadAll(r.Body)
						require.NoError(t, err)
						require.Contains(t, string(body), "fsvss 004")
						return dmmFixtureResponse(r, 200, tc.body), nil
					case r.URL.String() == direct:
						return dmmFixtureResponse(r, 200, redirectedShellHTML), nil
					case r.URL.Path == "/search/=/searchstr=fsvss00004/":
						return dmmFixtureResponse(r, 200, `<a href="`+direct+`">VR</a>`), nil
					case strings.HasPrefix(r.URL.Path, "/search/"):
						return dmmFixtureResponse(r, 200, ""), nil
					default:
						return dmmFixtureResponse(r, 404, ""), nil
					}
				}))
				s.contentIDRepo = newDMMTestRepo(t)
				var got *models.ScraperResult
				var err error
				if tc.search {
					got, err = s.Search(context.Background(), "FSVSS-004")
				} else {
					got, err = s.ScrapeURL(context.Background(), direct)
				}
				if tc.miss {
					require.Nil(t, got)
					se, ok := models.AsScraperError(err)
					require.True(t, ok && se.Kind == models.ScraperErrorKindNotFound)
					return
				}
				require.NoError(t, err)
				require.Equal(t, "FSVSS-004", got.ID)
				require.Equal(t, "1fsvss00004", got.ContentID)
				require.Equal(t, direct, got.SourceURL)
				require.Equal(t, "VR product", got.Title)
				require.Equal(t, cover, got.CoverURL)
			})
		}
	})

	otherStudio := contentJSON("13star00835", "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/13star00835/13star00835pl.jpg")
	star835 := contentJSON("1star00835", star835DigitalCover)
	for _, tc := range []struct {
		name, displayID, pageCID, body, want string
		status, wantCalls                    int
		err                                  error
	}{
		{"exact among fuzzy", "SONE-042", "", sone042SearchBody, sone042DigitalCover, 200, 1, nil},
		{"same channel prefix", "STAR-835", "1star835", searchBody(otherStudio, star835), star835DigitalCover, 200, 1, nil},
		{"other channel skipped", "STAR-835", "1star835", searchBody(otherStudio), "", 200, 1, nil},
		{"unprefixed accepts prefixed", "STAR-835", "star835", searchBody(star835), star835DigitalCover, 200, 1, nil},
		{"prefixed accepts unprefixed", "SONE-042", "1sone042", sone042SearchBody, sone042DigitalCover, 200, 1, nil},
		{"non-DMM host ignored", "STAR-835", "", searchBody(contentJSON("1star00835", "https://example.com/1star00835pl.jpg")), "", 200, 1, nil},
		{"no digital release", "ABF-289", "", `{"data":{"legacySearchPPV":{"result":{"contents":[]}}}}`, "", 200, 1, nil},
		{"empty image skipped", "SONE-420", "", sone042SearchBody, "", 200, 1, nil},
		{"non-200", "SONE-042", "", sone042SearchBody, "", 403, 1, nil},
		{"invalid JSON", "SONE-042", "", "<html>", "", 200, 1, nil},
		{"transport error", "SONE-042", "", "", "", 0, 1, errors.New("boom")},
		{"remaster skipped", "DV-818AI", "", "", "", 0, 0, nil},
		{"empty skipped", "", "", "", "", 0, 0, nil},
	} {
		t.Run("cover/"+tc.name, func(t *testing.T) {
			calls := 0
			s := newVideoSearchScraper(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if tc.err != nil {
					return nil, tc.err
				}
				return dmmFixtureResponse(r, tc.status, tc.body), nil
			}))
			assert.Equal(t, tc.want, s.findDigitalCoverURL(context.Background(), tc.displayID, tc.pageCID))
			assert.Equal(t, tc.wantCalls, calls)
		})
	}

	var got struct {
		OperationName string         `json:"operationName"`
		Query         string         `json:"query"`
		Variables     map[string]any `json:"variables"`
	}
	s := newVideoSearchScraper(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "https://test.invalid/graphql", r.URL.String())
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.Equal(t, newBaseURL, r.Header.Get("Origin"))
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(body, &got))
		return dmmFixtureResponse(r, 200, sone042SearchBody), nil
	}))
	s.videoSearchEndpoint = "https://test.invalid/graphql"
	assert.Equal(t, sone042DigitalCover, s.findDigitalCoverURL(context.Background(), "SONE-042", "sone042"))
	assert.Equal(t, "AvSearch", got.OperationName)
	assert.Contains(t, got.Query, "legacySearchPPV")
	assert.Equal(t, "sone 042", got.Variables["queryWord"])
	assert.EqualValues(t, videoSearchLimit, got.Variables["limit"])

	sc := newVideoSearchScraper(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Errorf("unexpected request: %s", r.URL)
		return nil, errors.New("unexpected request")
	}))
	sc.videoSearchLimiter = ratelimit.NewLimiter(1 << 40)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.Empty(t, sc.findDigitalCoverURL(ctx, "SONE-042", ""))

	em := newVideoSearchScraper(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost && r.URL.String() == videoSearchAPIURL {
			return dmmFixtureResponse(r, 200, searchBody(contentJSON("13star00835", "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/13star00835/13star00835pl.jpg"), star835)), nil
		}
		return dmmFixtureResponse(r, 404, ""), nil
	}))
	res := &models.ScraperResult{ID: "STAR-835", ContentID: "star835"}
	em.extractMediaFields(context.Background(), res, boundaryDocument(t, `<meta property="og:image" content="https://pics.dmm.co.jp/mono/movie/adult/1star835/1star835pl.jpg">`), "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1star835/", false, nil)
	assert.Equal(t, star835DigitalCover, res.CoverURL)
}

func TestOfflineMetadataPrecedenceAndBoundaries(t *testing.T) {
	t.Run("cast rejects invalid IDs and merges duplicates", func(t *testing.T) {
		const invalid = `<a href="?actress=0">Zero ID</a><a href="?actress=invalid">Invalid ID</a>`
		const first = `<a href="?actress=123"><img src="https://pics.dmm.co.jp/mono/actjpgs/fixture.jpg">Yui Hatano</a>`
		const duplicate = `<a href="?actress=123"><img src="https://pics.dmm.co.jp/mono/actjpgs/fixture.jpg">波多野結衣</a>`
		for _, tc := range []struct {
			name, body string
			legacy     bool
		}{
			{"legacy table", `<table><tr><th>Details</th></tr><tr><td>出演者</td><td>` + invalid + first + duplicate + `</td></tr></table>`, true},
			{"streaming data-e2eid", `<div data-e2eid="actress-information">` + invalid + first + duplicate + `</div>`, false},
			{"streaming heading", `<section><h2>Unrelated</h2></section><section><h2>この商品に出演しているAV女優</h2>` + invalid + first + duplicate + `</section>`, false},
			{"metadata fallback", `<table><tr><td>出演者</td><td>` + invalid + first + duplicate + `</td></tr></table>`, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := newTestDMMScraper(t)
				s.client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
					return nil, fmt.Errorf("unexpected cast request: %s", r.URL)
				}))
				s.thumbnailClient.SetTransport(s.client.GetClient().Transport)
				want := models.ActressInfo{DMMID: 123, FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣", ThumbURL: "https://pics.dmm.co.jp/mono/actjpgs/fixture.jpg"}
				var got []models.ActressInfo
				if tc.legacy {
					got = s.extractActresses(context.Background(), boundaryDocument(t, tc.body))
					want.FirstName, want.LastName = want.LastName, want.FirstName
				} else {
					got = s.extractActressesFromStreamingPage(context.Background(), boundaryDocument(t, tc.body))
				}
				require.Equal(t, []models.ActressInfo{want}, got)
			})
		}
	})

	for _, tc := range []struct{ name, onclick, want string }{
		{"https", `video_url: 'https://media.example/sample.mp4'`, "https://media.example/sample.mp4"},
		{"http", `video_url: 'http://media.example/sample.mp4'`, "http://media.example/sample.mp4"},
		{"escaped quote", `video_url: &quot;https://media.example/sample.mp4\&quot; trailing`, "https://media.example/sample.mp4"},
		{"no terminator", `video_url: https://media.example/sample.mp4`, "https://media.example/sample.mp4"},
		{"missing scheme", `video_url: sample.mp4`, ""},
		{"unrelated", `play('https://media.example/sample.mp4')`, ""},
	} {
		doc := boundaryDocument(t, `<a class="fn-sampleVideoBtn"></a><a class="fn-sampleVideoBtn" onclick="`+html.EscapeString(tc.onclick)+`"></a><a class="fn-sampleVideoBtn"></a>`)
		require.Equal(t, tc.want, (&scraper{}).extractTrailerURL(doc, "https://www.dmm.co.jp/mono/dvd/"), tc.name)
	}

	for _, body := range []string{
		`<a onclick="video('not-a-url')"></a><a onclick="video('https://media.invalid/first.mp4?token=fixture')"></a><a onclick="video('https://media.invalid/second.mp4')"></a>`,
		`<script>{"sampleUrl":"not-a-url"}</script><script>{"sampleUrl":"https://media.invalid/first.mp4?token=fixture"}</script><script>{"videoUrl":"https://media.invalid/second.mp4"}</script>`,
	} {
		require.Equal(t, "https://media.invalid/first.mp4", (&scraper{}).extractTrailerURLNewSite(boundaryDocument(t, body)))
	}

	t.Run("structured screenshots and portrait win", func(t *testing.T) {
		const sourceURL = "https://video.dmm.co.jp/av/content/?id=abc00123"
		const posterURL = "https://awsimgsrc.dmm.com/dig/digital/video/abc00123/abc00123ps.jpg"
		const ss1 = "https://pics.dmm.co.jp/digital/video/abc00123/abc00123jp-1.jpg"
		const ss2 = "https://pics.dmm.co.jp/digital/video/abc00123/abc00123jp-2.jpg"
		const body = `<html><head><script type="application/ld+json">{"@type":"Product","name":"Fixture title","image":["https://pics.dmm.co.jp/digital/video/abc00123/abc00123pl.jpg","https://pics.dmm.co.jp/digital/video/abc00123/abc00123-1.jpg","https://pics.dmm.co.jp/digital/video/abc00123/abc00123-2.jpg"],"subjectOf":{"contentUrl":"https://media.invalid/structured.mp4"}}</script><meta property="og:image" content="https://media.invalid/html-cover.jpg"></head><body><img src="https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/other001/other001-1.jpg"><video><source src="https://media.invalid/html.mp4"></video></body></html>`
		var portrait bytes.Buffer
		require.NoError(t, png.Encode(&portrait, image.NewRGBA(image.Rect(0, 0, 600, 800))))
		s := newTestDMMScraper(t)
		var mu sync.Mutex
		var reqs []string
		s.client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			reqs = append(reqs, r.Method+" "+r.URL.String())
			mu.Unlock()
			switch {
			case r.Method == http.MethodGet && r.URL.String() == sourceURL:
				return dmmFixtureResponse(r, 200, body), nil
			case r.Method == http.MethodGet && r.URL.String() == posterURL:
				resp := dmmFixtureResponse(r, 200, "")
				resp.Body = io.NopCloser(bytes.NewReader(portrait.Bytes()))
				return resp, nil
			case r.Method == http.MethodHead && (r.URL.String() == ss1 || r.URL.String() == ss2):
				resp := dmmFixtureResponse(r, 200, "")
				resp.Header.Set("Content-Length", "20000")
				return resp, nil
			default:
				return nil, fmt.Errorf("unexpected metadata request: %s %s", r.Method, r.URL)
			}
		}))
		s.mediaClient = s.client
		res, err := s.ScrapeURL(context.Background(), sourceURL)
		require.NoError(t, err)
		require.Equal(t, "ABC-123", res.ID)
		require.Equal(t, "https://awsimgsrc.dmm.com/dig/digital/video/abc00123/abc00123pl.jpg", res.CoverURL)
		require.Equal(t, posterURL, res.PosterURL)
		require.False(t, res.ShouldCropPoster)
		require.Equal(t, []string{ss1, ss2}, res.ScreenshotURL)
		require.Equal(t, "https://media.invalid/structured.mp4", res.TrailerURL)
		require.ElementsMatch(t, []string{"GET " + sourceURL, "GET " + posterURL, "HEAD " + ss1, "HEAD " + ss2}, reqs)
	})

	res, err := newTestDMMScraper(t).parseHTML(context.Background(), boundaryDocument(t, `<table><tr><td>シリーズ</td><td><a href="/mono/dvd/-/list/=/article=series/id=123/">  Fixture Series  </a></td></tr></table>`), "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=abc00123/")
	require.NoError(t, err)
	require.Equal(t, "Fixture Series", res.Series)

	doc := boundaryDocument(t, `<meta property="og:title" content="Fallback title"><table><tr><th>メーカー</th><td><a>Fallback maker</a></td></tr><tr><td>2024/02/29 120分</td></tr></table><script type="application/ld+json">{"aggregateRating":{"ratingValue":4,"ratingCount":7}}</script>`)
	s := &scraper{}
	sr := &models.ScraperResult{}
	s.extractTextualMetadata(sr, doc, true, nil)
	require.Equal(t, "Fallback title", sr.Title)
	require.Equal(t, sr.Title, sr.OriginalTitle)
	require.Equal(t, "Fallback maker", sr.Maker)
	s.extractStructuredData(context.Background(), sr, doc, "https://video.dmm.co.jp/av/content/?id=abc001", true, nil)
	require.Equal(t, "2024-02-29", sr.ReleaseDate.Format("2006-01-02"))
	require.Equal(t, 120, sr.Runtime)
	require.Equal(t, &models.Rating{Score: 8, Votes: 7}, sr.Rating)
	legacy := &models.ScraperResult{}
	s.extractStructuredData(context.Background(), legacy, doc, "https://www.dmm.co.jp/mono/dvd/", false, nil)
	require.Equal(t, sr.ReleaseDate, legacy.ReleaseDate)

	require.Equal(t, "https://media.example/first.mp4", s.extractTrailerURLNewSite(boundaryDocument(t, `<video><source src="https://media.example/first.mp4"><source src="https://media.example/second.mp4"></video>`)))
	require.Equal(t, "https://media.example/first.mp4", s.extractTrailerURLNewSite(boundaryDocument(t, `<video data-src="https://media.example/first.mp4"></video><video src="https://media.example/second.mp4"></video>`)))
	rating, votes := s.extractRatingNewSite(boundaryDocument(t, `<script type="application/ld+json">invalid</script><script type="application/ld+json">{"aggregateRating":"invalid"}</script><script type="application/ld+json">{"aggregateRating":{"ratingValue":3,"ratingCount":2}}</script>`))
	require.Equal(t, 6.0, rating)
	require.Equal(t, 2, votes)
	require.Error(t, validateScraperSettings(&models.ScraperSettings{BaseURL: "https://untrusted.example/"}))
	for _, style := range []string{"background-image: url(", "background-image: url('')", "background-image: url(   )"} {
		require.Empty(t, extractBackgroundImageURL(style))
	}
	cdoc := boundaryDocument(t, `<a>no href</a><a href="cid=abc001">invalid</a><a href="/mono/dvd/-/detail/=/cid=abc001/">valid</a>`)
	for _, c := range extractContentIDCandidates(cdoc, []string{"abc001"}) {
		require.Equal(t, "abc001", c.contentID)
	}
	urls := s.extractCandidateURLs(cdoc, "abc001")
	require.Len(t, urls, 1)
	require.Equal(t, "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=abc001/", urls[0].url)

	placeholder := make([]byte, 100)
	for i := range placeholder {
		placeholder[i] = byte(i)
	}
	sum := sha256.Sum256(placeholder)
	phHash := hex.EncodeToString(sum[:])
	nonPH := make([]byte, 500)
	for i := range nonPH {
		nonPH[i] = byte(255 - i)
	}
	for _, tc := range []struct {
		name     string
		body     []byte
		cl       string
		status   int
		hashes   []string
		emptyURL bool
		wantLen  int
	}{
		{"empty", nil, "", 0, nil, true, 0},
		{"placeholder filtered", placeholder, "100", 200, []string{phHash}, false, 0},
		{"non-placeholder kept", nonPH, "500", 200, []string{phHash}, false, 1},
		{"large kept", nil, "15360", 200, nil, false, 1},
		{"404 kept", nil, "", 404, nil, false, 1},
	} {
		t.Run("filter/"+tc.name, func(t *testing.T) {
			var u []string
			if !tc.emptyURL {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if tc.status != 200 {
						w.WriteHeader(tc.status)
						return
					}
					if r.Method == http.MethodHead {
						w.Header().Set("Content-Length", tc.cl)
						return
					}
					_, _ = w.Write(tc.body)
				}))
				defer srv.Close()
				u = []string{srv.URL}
			}
			sc := newScraper(&models.ScraperSettings{Enabled: true, ExtraPlaceholderHashes: tc.hashes}, testGlobalProxy, testGlobalFlareSolverr, createTestDMMOptions(false, false))
			assert.Len(t, sc.filterPlaceholderScreenshots(context.Background(), u), tc.wantLen)
		})
	}
}

func TestGoldenHTMLParsingAndNestingLimits(t *testing.T) {
	for _, tc := range []struct {
		name, file, url string
		scrapeActress   bool
		wantActresses   int
	}{
		{"actress disabled", "dmm_search_success.html.golden", "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=abc00123/", false, 0},
		{"multiple actresses", "dmm_search_multi_actress.html.golden", "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=ghi00789/", true, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", tc.file))
			require.NoError(t, err)
			settings := models.ScraperSettings{Enabled: true, ScrapeActress: ptrBool(tc.scrapeActress)}
			sc := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{}, createTestDMMOptions(tc.scrapeActress, false))
			stubDMMMetadataRequests(t, sc)
			res, err := sc.parseHTML(context.Background(), boundaryDocument(t, string(raw)), tc.url)
			require.NoError(t, err)
			assert.Len(t, res.Actresses, tc.wantActresses)
			seen := map[string]bool{}
			for _, a := range res.Actresses {
				assert.NotEmpty(t, a.FirstName)
				assert.False(t, seen[a.FirstName])
				seen[a.FirstName] = true
			}
		})
	}

	for _, browser := range []bool{false, true} {
		for _, search := range []bool{false, true} {
			t.Run(fmt.Sprintf("nesting/%v/%v", browser, search), func(t *testing.T) {
				repo := newDMMTestRepo(t)
				require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{SearchID: "SSIS-200", ContentID: "ssis00200", Source: "dmm"}))
				target := "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ssis00200/"
				if browser {
					target = "https://video.dmm.co.jp/av/content/?id=ssis00200"
				}
				deep := strings.Repeat("<dl>", 511)
				s := newScraper(&models.ScraperSettings{Enabled: true, UseBrowser: browser}, nil, models.FlareSolverrConfig{}, dmmOptions{Browser: models.BrowserConfig{Enabled: browser}, ContentIDRepo: repo})
				s.client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
					body := deep
					if strings.Contains(req.URL.Path, "search") {
						body = `<a href="` + target + `">SSIS-200</a>`
					}
					return dmmFixtureResponse(req, 200, body), nil
				}))
				if browser {
					stubDMMBrowser(t, s, target, deep, nil)
				}
				var res *models.ScraperResult
				var err error
				if search {
					res, err = s.Search(context.Background(), "SSIS-200")
				} else {
					res, err = s.ScrapeURL(context.Background(), target)
				}
				require.Nil(t, res)
				require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
				cached, err := repo.FindBySearchID(context.Background(), "SSIS-200")
				require.NoError(t, err)
				require.Equal(t, "ssis00200", cached.ContentID)
			})
		}
	}

	repo := newDMMTestRepo(t)
	s := &scraper{contentIDRepo: repo, rateLimiter: ratelimit.NewLimiter(0), client: resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return dmmFixtureResponse(req, 200, strings.Repeat("<dl>", 511)), nil
	}))}
	cid, err := s.ResolveContentIDCtx(context.Background(), "SSIS-200")
	require.Empty(t, cid)
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	variants, ok := s.extractRomajiVariantsFromActressPageCtx(context.Background(), 12345)
	require.Empty(t, variants)
	require.False(t, ok)
	_, err = repo.FindBySearchID(context.Background(), "SSIS-200")
	require.True(t, database.IsNotFound(err))
}
