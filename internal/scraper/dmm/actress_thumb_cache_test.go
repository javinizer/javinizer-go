package dmm

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/go-resty/resty/v2"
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
// a transport error when imageStatus is 0.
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
		return dmmFixtureResponse(r, status, ""), nil
	}))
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
		name        string
		settings    models.ScraperSettings
		wantProxied bool
	}{
		{name: "inherit the scraper proxy", settings: models.ScraperSettings{Enabled: true}, wantProxied: true},
		{name: "download_proxy disabled goes direct", settings: models.ScraperSettings{
			Enabled:       true,
			Proxy:         &models.ProxyConfig{Enabled: true},
			DownloadProxy: &models.ProxyConfig{Enabled: false},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newScraper(&tt.settings, global, models.FlareSolverrConfig{}, dmmOptions{})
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
	for status, want := range map[int]bool{
		http.StatusOK: true, http.StatusFound: true, http.StatusNotFound: true, http.StatusGone: true,
		http.StatusForbidden: false, http.StatusTooManyRequests: false, http.StatusBadGateway: false,
	} {
		assert.Equal(t, want, isThumbAnswer(status), "status %d", status)
	}
}
