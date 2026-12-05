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
	s.client = resty.New().SetTransport(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
		pageCalls.Add(1)
		assert.Equal(t, cacheActressPageURL, r.URL.String())
		return dmmFixtureResponse(r, pageStatus, `<html><title>女優(あいうえ)</title></html>`), nil
	}))
	s.thumbnailClient = resty.New().SetTransport(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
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

func TestTryActressThumbURLs_MissWithoutNamesKeepsNameGuesses(t *testing.T) {
	s, _, imageCalls := newActressCacheScraper(t, http.StatusOK, http.StatusNotFound)
	assert.Empty(t, s.tryActressThumbURLs(context.Background(), "", "", 777))
	before := imageCalls.Load()

	assert.Empty(t, s.tryActressThumbURLs(context.Background(), "Yui", "Hatano", 777))

	assert.Greater(t, imageCalls.Load(), before, "a lookup with names is not answered by the nameless miss")
}

func TestTryActressThumbURLs_NamesOnlyAreNotCached(t *testing.T) {
	s, _, imageCalls := newActressCacheScraper(t, http.StatusOK, http.StatusNotFound)
	assert.Empty(t, s.tryActressThumbURLs(context.Background(), "Yui", "Hatano", 0))
	assert.Empty(t, s.tryActressThumbURLs(context.Background(), "Yui", "Hatano", 0))
	assert.EqualValues(t, 4, imageCalls.Load(), "without a DMM ID there is no cache key")
}

func TestTryActressThumbURLs_StoredThumbnail(t *testing.T) {
	const stored = "https://pics.dmm.co.jp/mono/actjpgs/stored.jpg"
	tests := []struct {
		name       string
		lookup     *stubActressLookup
		want       string
		wantProbed bool
	}{
		{name: "stored thumbnail is reused", lookup: &stubActressLookup{actress: &models.Actress{DMMID: 777, ThumbURL: stored}}, want: stored},
		{name: "empty stored thumbnail is probed", lookup: &stubActressLookup{actress: &models.Actress{DMMID: 777}}, want: cacheActressThumb, wantProbed: true},
		{name: "failed lookup is probed", lookup: &stubActressLookup{err: errors.New("database is locked")}, want: cacheActressThumb, wantProbed: true},
		{name: "unknown actress is probed", lookup: &stubActressLookup{}, want: cacheActressThumb, wantProbed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, pageCalls, _ := newActressCacheScraper(t, http.StatusOK, http.StatusOK)
			s.actressLookup = tt.lookup

			assert.Equal(t, tt.want, s.tryActressThumbURLs(context.Background(), "", "", 777))
			assert.Equal(t, tt.want, s.tryActressThumbURLs(context.Background(), "", "", 777))

			assert.EqualValues(t, 1, tt.lookup.calls.Load(), "the database is read once per actress")
			assert.Equal(t, tt.wantProbed, pageCalls.Load() > 0)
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

func TestImageClientDefaultsToPageClient(t *testing.T) {
	page, media := resty.New(), resty.New()
	s := &scraper{client: page}
	assert.Same(t, page, s.imageClient(nil))
	assert.Same(t, media, s.imageClient(media))
}

func TestIsThumbAnswer(t *testing.T) {
	const placeholder = "https://pics.dmm.co.jp/mono/movie/adult/now_printing/now_printing.jpg"
	for _, tc := range []struct {
		status   int
		location string
		want     bool
	}{
		{status: http.StatusOK, want: true},
		{status: http.StatusFound, location: placeholder, want: true},
		{status: http.StatusMovedPermanently, location: placeholder, want: true},
		{status: http.StatusFound, location: "https://proxy.invalid/blocked"},
		{status: http.StatusFound},
		{status: http.StatusNotFound, want: true},
		{status: http.StatusGone, want: true},
		{status: http.StatusForbidden},
		{status: http.StatusTooManyRequests},
		{status: http.StatusBadGateway},
	} {
		assert.Equal(t, tc.want, isThumbAnswer(tc.status, tc.location), "status %d location %q", tc.status, tc.location)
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
	s.client = resty.New().SetTransport(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
		return dmmFixtureResponse(r, http.StatusOK, `<html><title>女優(はたのゆい)</title></html>`), nil
	}))
	var inFlight, peak, cancelled atomic.Int32
	hit := make(chan struct{})
	s.thumbnailClient = resty.New().SetTransport(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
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
	s.client = resty.New().SetTransport(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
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

// A stalled early guess must not let freed slots probe guesses after a known
// hit: they cannot win.
func TestProbeActressThumb_StopsLaunchingPastHit(t *testing.T) {
	const base = "https://pics.dmm.co.jp/mono/actjpgs/"
	s := &scraper{rateLimiter: ratelimit.NewLimiter(0), settings: models.ScraperSettings{Enabled: true}}
	s.client = resty.New().SetTransport(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
		return dmmFixtureResponse(r, http.StatusOK, `<html><title>女優(はたのゆい)</title></html>`), nil
	}))
	variants, _ := s.extractRomajiVariantsFromActressPageCtx(context.Background(), 777)
	require.Greater(t, len(variants), maxThumbProbes)
	var requests atomic.Int32
	s.thumbnailClient = resty.New().SetTransport(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		switch r.URL.String() {
		case base + variants[0] + ".jpg": // first guess stalls
			time.Sleep(200 * time.Millisecond)
			return dmmFixtureResponse(r, http.StatusNotFound, ""), nil
		case base + variants[1] + ".jpg": // second guess hits
			return dmmFixtureResponse(r, http.StatusOK, ""), nil
		}
		time.Sleep(20 * time.Millisecond) // misses settle after the hit
		return dmmFixtureResponse(r, http.StatusNotFound, ""), nil
	}))

	got, _ := s.probeActressThumb(context.Background(), "", "", 777)

	assert.Equal(t, base+variants[1]+".jpg", got)
	assert.EqualValues(t, maxThumbProbes, requests.Load(), "no launches past the hit while the first guess stalls")
}

// A shared lookup is not owned by its first caller: cancelling the caller
// that started it leaves later callers their result, and a cancelled caller
// stops waiting at once.
func TestTryActressThumbURLs_SharedLookupIgnoresCallerCancellation(t *testing.T) {
	s, _, _ := newActressCacheScraper(t, http.StatusOK, http.StatusOK)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	s.client = resty.New().SetTransport(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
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
