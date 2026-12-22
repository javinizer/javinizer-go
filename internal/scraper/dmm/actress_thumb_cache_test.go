package dmm

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	cacheActressPageURL = "https://www.dmm.co.jp/mono/dvd/-/list/=/article=actress/id=777/"
	cacheActressThumb   = "https://pics.dmm.co.jp/mono/actjpgs/ai_ue.jpg"
)

type stubActressLookup struct {
	actress *models.Actress
	err     error
	calls   atomic.Int32
}

func (l *stubActressLookup) FindByDMMID(_ context.Context, dmmID int) (*models.Actress, error) {
	l.calls.Add(1)
	if l.err != nil {
		return nil, l.err
	}
	return l.actress, nil
}

// newActressCacheScraper serves the actress page for ID 777 (reading あいうえ)
// and answers thumbnail probes with imageStatus for every candidate, or with
// a transport error when imageStatus is 0. A 302 redirects to DMM's
// now_printing placeholder; any other redirect goes elsewhere.
func newActressCacheScraper(t *testing.T, pageStatus, imageStatus int) (s *scraper, pageCalls, imageCalls *atomic.Int32) {
	t.Helper()
	pageCalls, imageCalls = new(atomic.Int32), new(atomic.Int32)
	s = &scraper{rateLimiter: ratelimit.NewLimiter(0), settings: models.ScraperSettings{Enabled: true}}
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
		switch {
		case status == http.StatusFound:
			resp.Header.Set("Location", "https://pics.dmm.co.jp/mono/movie/adult/now_printing/now_printing.jpg")
		case status >= 300 && status < 400:
			resp.Header.Set("Location", "https://proxy.invalid/blocked")
		}
		return resp, nil
	})).SetRedirectPolicy(httpclient.KeepRedirectResponse)
	return s, pageCalls, imageCalls
}

func TestTryActressThumbURLs_CachesByDMMID(t *testing.T) {
	tests := []struct {
		name        string
		pageStatus  int
		imageStatus int
		want        string
		wantCached  bool
	}{
		{name: "hit is cached", pageStatus: http.StatusOK, imageStatus: http.StatusOK, want: cacheActressThumb, wantCached: true},
		{name: "definitive miss is cached", pageStatus: http.StatusOK, imageStatus: http.StatusNotFound, wantCached: true},
		{name: "redirect to the placeholder is a definitive miss", pageStatus: http.StatusOK, imageStatus: http.StatusFound, wantCached: true},
		{name: "other redirect is not cached", pageStatus: http.StatusOK, imageStatus: http.StatusTemporaryRedirect},
		{name: "probe failure is not cached", pageStatus: http.StatusOK, imageStatus: 0},
		{name: "server error is not cached", pageStatus: http.StatusOK, imageStatus: http.StatusBadGateway},
		{name: "rate limit is not cached", pageStatus: http.StatusOK, imageStatus: http.StatusTooManyRequests},
		{name: "refusal is not cached", pageStatus: http.StatusOK, imageStatus: http.StatusForbidden},
		{name: "actress page failure is not cached", pageStatus: http.StatusServiceUnavailable, imageStatus: http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, pageCalls, imageCalls := newActressCacheScraper(t, tt.pageStatus, tt.imageStatus)

			assert.Equal(t, tt.want, s.tryActressThumbURLs(context.Background(), "", "", 777))
			firstPage, firstImages := pageCalls.Load(), imageCalls.Load()
			assert.Equal(t, tt.want, s.tryActressThumbURLs(context.Background(), "", "", 777))

			if tt.wantCached {
				assert.Equal(t, firstPage, pageCalls.Load(), "a cached actress is not looked up again")
				assert.Equal(t, firstImages, imageCalls.Load())
			} else {
				assert.Greater(t, pageCalls.Load(), firstPage, "an inconclusive lookup is retried")
			}
		})
	}
}

func TestTryActressThumbURLs_FailedLookupDoesNotCacheMiss(t *testing.T) {
	s, _, _ := newActressCacheScraper(t, http.StatusOK, http.StatusNotFound)
	lookup := &stubActressLookup{err: errors.New("database is locked")}
	s.actressLookup = lookup

	assert.Empty(t, s.tryActressThumbURLs(context.Background(), "", "", 777))
	lookup.err = nil
	lookup.actress = &models.Actress{DMMID: 777, ThumbURL: "https://pics.dmm.co.jp/mono/actjpgs/stored.jpg"}
	assert.Equal(t, lookup.actress.ThumbURL, s.tryActressThumbURLs(context.Background(), "", "", 777),
		"a miss after a failed database lookup is not cached, so the recovered lookup is used")
}

func TestNewScraper_ActressThumbFromDB(t *testing.T) {
	lookup := &stubActressLookup{}
	off := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{}, dmmOptions{ActressLookup: lookup})
	assert.Nil(t, off.actressLookup, "the database is read only when actress_thumb_from_db is set")

	on := newScraper(&models.ScraperSettings{Enabled: true, ActressThumbFromDB: true}, nil, models.FlareSolverrConfig{}, dmmOptions{ActressLookup: lookup})
	assert.Same(t, lookup, on.actressLookup)
}

func TestNewScraper_MediaClientsFollowDownloadRouting(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer proxy.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	global := &models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: proxy.URL}}}

	tests := []struct {
		name          string
		settings      models.ScraperSettings
		downloadProxy *models.ProxyConfig
		wantProxied   bool
	}{
		{name: "inherit the scraper proxy", settings: models.ScraperSettings{Enabled: true}, wantProxied: true},
		{name: "download_proxy disabled goes direct", settings: models.ScraperSettings{
			Enabled:       true,
			Proxy:         &models.ProxyConfig{Enabled: true},
			DownloadProxy: &models.ProxyConfig{Enabled: false},
		}},
		{name: "global download proxy routes over the scraper's", settings: models.ScraperSettings{
			Enabled:       true,
			DownloadProxy: &models.ProxyConfig{Enabled: false},
		}, downloadProxy: &models.ProxyConfig{Enabled: true}, wantProxied: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newScraper(&tt.settings, global, models.FlareSolverrConfig{}, dmmOptions{DownloadProxy: tt.downloadProxy})
			for _, client := range []*resty.Client{s.thumbnailClient, s.mediaClient} {
				proxied.Store(0)
				resp, err := client.R().Head(target.URL + "/x.jpg")
				require.NoError(t, err)
				assert.Equal(t, http.StatusOK, resp.StatusCode())
				assert.Equal(t, tt.wantProxied, proxied.Load() > 0)
			}
		})
	}
}

func TestTryActressThumbURLs_CachedMissDoesNotHideStoredThumbnail(t *testing.T) {
	s, pageCalls, _ := newActressCacheScraper(t, http.StatusOK, http.StatusNotFound)
	lookup := &stubActressLookup{}
	s.actressLookup = lookup

	assert.Empty(t, s.tryActressThumbURLs(context.Background(), "", "", 777))
	assert.Empty(t, s.tryActressThumbURLs(context.Background(), "", "", 777))
	assert.EqualValues(t, 1, pageCalls.Load(), "a cached miss is not probed again")

	lookup.actress = &models.Actress{DMMID: 777, ThumbURL: "https://pics.dmm.co.jp/mono/actjpgs/stored.jpg"}
	assert.Equal(t, lookup.actress.ThumbURL, s.tryActressThumbURLs(context.Background(), "", "", 777))
	assert.EqualValues(t, 1, pageCalls.Load())
}

func TestProbeActressThumb_BoundedAndStopsAtEarliestHit(t *testing.T) {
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
		case base + "hatanoyu_i.jpg": // the first guess settles only after a later one hits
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
	assert.Positive(t, cancelled.Load(), "probes still running after the hit are cancelled")
	assert.Zero(t, inFlight.Load(), "no probe outlives the call")
}

// Batch workers share the scraper; lookups of the same actress that overlap
// share one actress-page fetch and probe round.
func TestTryActressThumbURLs_CoalescesConcurrentLookups(t *testing.T) {
	s, _, imageCalls := newActressCacheScraper(t, http.StatusOK, http.StatusOK)
	var pageCalls atomic.Int32
	s.client = resty.New().SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		pageCalls.Add(1)
		time.Sleep(100 * time.Millisecond) // keep the first lookup in flight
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
	assert.EqualValues(t, 1, pageCalls.Load(), "one actress-page fetch for all overlapping lookups")
	assert.LessOrEqual(t, imageCalls.Load(), int32(2), "one probe round")
}

// A shared lookup is not owned by its first caller: cancelling the caller
// that started it leaves later callers their result, and a cancelled caller
// stops waiting at once.
func TestTryActressThumbURLs_SharedLookupIgnoresCallerCancellation(t *testing.T) {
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
		t.Fatal("a cancelled caller kept waiting on the shared lookup")
	}
	cancelLeader()
	assert.Empty(t, <-leader)
	close(release)
	assert.Equal(t, cacheActressThumb, <-follower, "the leader's cancellation does not reach other callers")
}

func TestExtractActressFromLink_Miss2_NoHref(t *testing.T) {
	html := `<a>No href</a>`
	doc := docFromHTMLDMM(t, html)
	sel := doc.Find("a").First()
	s := newTestDMMScraper(t)
	actress := s.extractActressFromLink(context.Background(), sel)
	assert.Equal(t, 0, actress.DMMID)
}

// --- extractActressFromLink: should-skip actress names ---

// --- extractActressID: article=actress/id= format ---

func TestExtractActressID_Miss2_ArticleFormat(t *testing.T) {
	assert.Equal(t, 5567, extractActressID("/mono/dvd/-/list/=/article=actress/id=5567/"))
}

// --- normalizeActressThumbURL: comma-separated srcset ---

// --- normalizeActressThumbURL: amp-decoded URL ---

func TestNormalizeActressThumbURL_Miss2_AmpDecoded(t *testing.T) {
	result := normalizeActressThumbURL("https://pics.dmm.co.jp/test.jpg?x=1&amp;y=2")
	// &amp; should be decoded to &
	assert.Contains(t, result, "test.jpg")
	assert.NotContains(t, result, "&amp;")
}

// --- extractActressThumbURL: img with data-src attribute ---

func TestFindNearestActressContainer_Miss2_NilInput(t *testing.T) {
	result := findNearestActressContainer(nil)
	assert.Nil(t, result)
}

func TestMiss3_UpsertActressInfo_ZeroDMMID(t *testing.T) {
	actresses := make([]models.ActressInfo, 0)
	indexByID := make(map[int]int)

	added := upsertActressInfo(&actresses, indexByID, models.ActressInfo{DMMID: 0})
	assert.False(t, added)
	assert.Len(t, actresses, 0)
}

func TestMiss3_UpsertActressInfo_FillMissingFields(t *testing.T) {
	actresses := []models.ActressInfo{{DMMID: 1, JapaneseName: "テスト"}}
	indexByID := map[int]int{1: 0}

	added := upsertActressInfo(&actresses, indexByID, models.ActressInfo{DMMID: 1, FirstName: "Test", LastName: "User"})
	assert.False(t, added)
	assert.Equal(t, "Test", actresses[0].FirstName)
	assert.Equal(t, "User", actresses[0].LastName)
	assert.Equal(t, "テスト", actresses[0].JapaneseName)
}

// --- extractActressThumbURL: img with data-src ---

func TestMiss4_ExtractActresses_SkipPurchasePrefixName(t *testing.T) {
	html := `<table><tr><td>Actress</td><td>
		<a href="?actress=9103">購入前チェック</a>
	</td></tr></table>`
	doc := docFromHTMLDMM(t, html)
	s := newTestDMMScraper(t)
	actresses := s.extractActresses(context.Background(), doc)
	assert.Empty(t, actresses)
}

// --- extractActressFromLink: actress with article=actress/id= URL format ---

func TestMiss4_UpsertActressInfo_MergeThumbURL(t *testing.T) {
	actresses := []models.ActressInfo{
		{DMMID: 100, FirstName: "Original", ThumbURL: ""},
	}
	indexByID := map[int]int{100: 0}

	newActress := models.ActressInfo{DMMID: 100, ThumbURL: "https://example.com/thumb.jpg"}
	result := upsertActressInfo(&actresses, indexByID, newActress)

	assert.False(t, result) // false because it's an update, not insert
	assert.Equal(t, "https://example.com/thumb.jpg", actresses[0].ThumbURL)
}

func TestMiss4_NormalizeActressThumbURL_Cases(t *testing.T) {
	// Empty
	assert.Equal(t, "", normalizeActressThumbURL(""))
	// Absolute DMM URL passes through
	assert.Equal(t, "https://pics.dmm.co.jp/img.jpg", normalizeActressThumbURL("https://pics.dmm.co.jp/img.jpg"))
	// Non-DMM host is rejected (SSRF/allowed-host guard): returns empty
	assert.Equal(t, "", normalizeActressThumbURL("https://example.com/img.jpg"))
	// Comma-separated srcset (DMM host)
	assert.Equal(t, "https://pics.dmm.co.jp/img.jpg", normalizeActressThumbURL("https://pics.dmm.co.jp/img.jpg, https://pics.dmm.co.jp/img2x.jpg 2x"))
	// Whitespace in URL (DMM host)
	assert.Equal(t, "https://pics.dmm.co.jp/img.jpg", normalizeActressThumbURL("https://pics.dmm.co.jp/img.jpg\t"))
	// Root-relative path resolves to a DMM host
	assert.Equal(t, "https://video.dmm.co.jp/path/img.jpg", normalizeActressThumbURL("/path/img.jpg"))
	// Protocol-relative non-DMM host is rejected by the allowed-host guard
	assert.Equal(t, "", normalizeActressThumbURL("//example.com/img.jpg"))
	// Protocol-relative DMM host is upgraded to https and kept
	assert.Equal(t, "https://pics.dmm.co.jp/img.jpg", normalizeActressThumbURL("//pics.dmm.co.jp/img.jpg"))
	// file:// scheme is rejected
	assert.Equal(t, "", normalizeActressThumbURL("file:///etc/passwd"))
}

func TestExtractActresses_NoContentCell(t *testing.T) {
	html := `<table><tr><td>Actress:</td></tr></table>`
	doc := docFromHTMLDMM(t, html)
	s := newTestDMMScraper(t)
	actresses := s.extractActresses(context.Background(), doc)
	assert.Len(t, actresses, 0)
}

// --- extractActressFromLink: single-word romaji name ---

func TestExtractActressThumbURL_ParentSourceElement(t *testing.T) {
	html := `<div><source srcset="https://pics.dmm.co.jp/mono/actjpgs/source_test.jpg" /><a href="?actress=1">Name</a></div>`
	doc := docFromHTMLDMM(t, html)
	sel := doc.Find("a").First()
	thumbURL := extractActressThumbURL(sel)
	assert.Contains(t, thumbURL, "source_test.jpg")
}

// --- tryActressThumbURLs: httptest server-based test ---

func TestTryActressThumbURLs_FoundViaHTTP(t *testing.T) {
	var calls atomic.Int32
	bothIn := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	defer server.Close()
	s := newTestDMMScraper(t)
	s.thumbnailClient.SetTransport(&dmmTestTransport{server: server})
	result := s.tryActressThumbURLs(context.Background(), "Yui", "Hatano", 0)
	assert.Equal(t, "https://pics.dmm.co.jp/mono/actjpgs/hatano_yui.jpg", result, "the first candidate in guess order wins")
	assert.EqualValues(t, 2, calls.Load(), "candidates are probed concurrently")
}

// --- extractRomajiVariantsFromActressPageCtx: httptest server-based test ---

func TestExtractRomajiVariantsFromActressPageCtx_NoHiraganaInTitle(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<html><head><title>Actress Page</title></head><body></body></html>`))
	}))
	defer server.Close()

	client := resty.New()
	client.SetTransport(&dmmTestTransport{server: server})

	s := &scraper{
		enabled:     true,
		client:      client,
		rateLimiter: ratelimit.NewLimiter(0),
		settings:    models.ScraperSettings{Enabled: true},
	}

	variants, _ := s.extractRomajiVariantsFromActressPageCtx(context.Background(), 12345)
	assert.Nil(t, variants)
}

// --- extractActresses: &actress= parameter format ---

// --- extractActresses: article=actress/id= format ---

func TestExtractActressesFromStreamingPage_HeadingNoContainer(t *testing.T) {
	html := `<h2>この商品に出演しているAV女優</h2><p>No links here</p>`
	doc := docFromHTMLDMM(t, html)
	s := newTestDMMScraper(t)
	actresses := s.extractActressesFromStreamingPage(context.Background(), doc)
	assert.Len(t, actresses, 0)
}

func TestExtractActressesFromStreamingPage_HeadingStopsOnFirstMatch(t *testing.T) {
	// The function iterates all h2 headings and returns all found actresses
	html := `
	<h2>この商品に出演しているAV女優</h2>
	<div>
		<a href="?actress=111">First Match</a>
	</div>
	<h2>この商品に出演しているAV女優</h2>
	<div>
		<a href="?actress=222">Second Match</a>
	</div>`
	doc := docFromHTMLDMM(t, html)
	s := newTestDMMScraper(t)
	actresses := s.extractActressesFromStreamingPage(context.Background(), doc)
	// Both headings match, and the function collects all of them (upsert prevents duplicates)
	assert.GreaterOrEqual(t, len(actresses), 1)
}

// --- extractActressesFromStreamingPage: table metadata with article=actress/id format ---

func TestExtractActressThumbURL_EmptySelection(t *testing.T) {
	// Create an empty document and select something that doesn't exist
	doc := docFromHTMLDMM(t, `<html><body></body></html>`)
	sel := doc.Find(".nonexistent")
	thumbURL := extractActressThumbURL(sel)
	assert.Empty(t, thumbURL)
}

func TestExtractActressFromLink_ImgSrcsetWithDescriptor(t *testing.T) {
	html := `<a href="?actress=444"><img srcset="https://pics.dmm.co.jp/mono/actjpgs/srcset_desc.jpg 2x" />Name</a>`
	doc := docFromHTMLDMM(t, html)
	sel := doc.Find("a").First()
	s := newTestDMMScraper(t)
	actress := s.extractActressFromLink(context.Background(), sel)
	assert.Equal(t, 444, actress.DMMID)
	assert.Contains(t, actress.ThumbURL, "srcset_desc.jpg")
}
