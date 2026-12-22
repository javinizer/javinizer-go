package avchannel

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeSite struct {
	sStat, iStat int
	sBody, iBody []byte
	keywords     map[string][]byte
	iPath        string
}

func testJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h)), nil))
	return buf.Bytes()
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return b
}

func newTestScraper(t *testing.T, site fakeSite, rateLimit int) *scraper {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/keyword/":
			w.WriteHeader(site.sStat)
			if site.keywords != nil {
				_, _ = w.Write(site.keywords[r.URL.Query().Get("searchKeyword")])
				return
			}
			_, _ = w.Write(site.sBody)
		case site.iPath:
			w.Header().Set("Content-Type", "image/jpeg")
			w.WriteHeader(site.iStat)
			_, _ = w.Write(site.iBody)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: srv.URL + "/", RateLimit: rateLimit, Timeout: 5}, nil, models.FlareSolverrConfig{})
	s.imageURL = srv.URL
	return s
}

func TestSearch(t *testing.T) {
	star, kmds, empty := fixture(t, "search_star835.html"), fixture(t, "search_kmds00078.html"), fixture(t, "search_empty.html")
	big, small, ph := testJPEG(t, 1280, 861), testJPEG(t, 800, 537), testJPEG(t, 780, 565)
	const starImg, kmdsImg = "/pict/S/STAR-835/P/pac_a.jpg", "/pict/K/KMDS-00078/P/pac_a.jpg"
	for _, tc := range []struct {
		id, wantSite, wantID string
		site                 fakeSite
		wantKind             models.ScraperErrorKind
		wantStatus           int
		wantErr              bool
	}{
		{"STAR-835", "STAR-835", "STAR-835", fakeSite{200, 200, star, big, nil, starImg}, "", 0, false},
		{" star835 ", "STAR-835", "STAR-835", fakeSite{200, 200, star, big, nil, starImg}, "", 0, false},
		{"kmds-078", "KMDS-00078", "KMDS-078", fakeSite{200, 200, nil, big, map[string][]byte{"KMDS-00078": kmds}, kmdsImg}, "", 0, false},
		{"KMDS-00078", "KMDS-078", "KMDS-078", fakeSite{200, 200, nil, big, map[string][]byte{"KMDS-078": bytes.ReplaceAll(kmds, []byte("KMDS-00078"), []byte("KMDS-078"))}, "/pict/K/KMDS-078/P/pac_a.jpg"}, "", 0, false},
		{"1star00835", "STAR-835", "STAR-835", fakeSite{200, 200, nil, big, map[string][]byte{"STAR-835": star}, starImg}, "", 0, false},
		{"STAR-10835", "", "", fakeSite{200, 0, nil, nil, map[string][]byte{"STAR-835": star}, ""}, models.ScraperErrorKindNotFound, 0, false},
		{"STAR-835", "", "", fakeSite{200, 200, star, small, nil, starImg}, models.ScraperErrorKindNotFound, 0, false},
		{"STAR-835", "", "", fakeSite{200, 404, star, ph, nil, starImg}, models.ScraperErrorKindNotFound, 0, false},
		{"STAR-835", "", "", fakeSite{200, 403, star, nil, nil, starImg}, "", 403, false},
		{"STAR-835", "", "", fakeSite{200, 200, star, []byte("bad"), nil, starImg}, "", 0, true},
		{"STAR-835", "", "", fakeSite{200, 0, empty, nil, nil, ""}, models.ScraperErrorKindNotFound, 0, false},
		{"abc", "", "", fakeSite{200, 0, star, nil, nil, ""}, models.ScraperErrorKindNotFound, 0, false},
		{"STAR-835", "", "", fakeSite{sStat: 403}, "", 403, false},
		{"STAR-835", "", "", fakeSite{sStat: 451}, "", 451, false},
		{"STAR-835", "", "", fakeSite{sStat: 503}, "", 503, false},
	} {
		s := newTestScraper(t, tc.site, 0)
		res, err := s.Search(context.Background(), tc.id)
		switch {
		case tc.wantKind != "" || tc.wantStatus != 0:
			se, ok := models.AsScraperError(err)
			require.True(t, ok, "err = %v", err)
			if tc.wantKind != "" {
				assert.Equal(t, tc.wantKind, se.Kind)
			} else {
				assert.Equal(t, tc.wantStatus, se.StatusCode)
			}
			assert.Nil(t, res)
		case tc.wantErr:
			require.Error(t, err)
			assert.Nil(t, res)
		default:
			require.NoError(t, err)
			wantURL := s.imageURL + "/pict/" + tc.wantSite[:1] + "/" + tc.wantSite + "/P/pac_a.jpg"
			assert.Equal(t, &models.ScraperResult{Source: "avchannel", SourceURL: s.BaseURL + "/c/" + tc.wantSite + "/", ID: tc.wantID, CoverURL: wantURL, PosterURL: wantURL, ShouldCropPoster: true}, res)
		}
	}
}

func TestGetURLErrorsRegisterAndProxy(t *testing.T) {
	s := newTestScraper(t, fakeSite{sStat: 200, keywords: map[string][]byte{"KMDS-00078": fixture(t, "search_kmds00078.html")}}, 0)
	got, err := s.GetURL(context.Background(), "KMDS-78")
	require.NoError(t, err)
	assert.Equal(t, s.BaseURL+"/c/KMDS-00078/", got)
	_, err = s.GetURL(context.Background(), "STAR-1")
	se, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)

	disabled := newScraper(&models.ScraperSettings{}, nil, models.FlareSolverrConfig{})
	assert.Equal(t, defaultBaseURL, disabled.BaseURL)
	assert.Equal(t, defaultImageURL, disabled.imageURL)
	_, err = disabled.Search(context.Background(), "STAR-835")
	assert.Error(t, err)

	cs := newTestScraper(t, fakeSite{sStat: 200, sBody: fixture(t, "search_star835.html")}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = cs.Search(ctx, "STAR-835")
	assert.ErrorIs(t, err, context.Canceled)
	_, err = cs.imageWidth(ctx, cs.imageURL+"/pict/S/STAR-835/P/pac_a.jpg")
	assert.ErrorIs(t, err, context.Canceled)

	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	ts := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: srv.URL, Timeout: 5}, nil, models.FlareSolverrConfig{})
	ts.imageURL = srv.URL
	_, err = ts.Search(context.Background(), "STAR-835")
	assert.ErrorContains(t, err, "failed to fetch AVChannel search page")
	_, err = ts.imageWidth(context.Background(), srv.URL+"/pict/S/STAR-835/P/pac_a.jpg")
	assert.ErrorContains(t, err, "failed to probe AVChannel cover")

	settings := &models.ScraperSettings{Enabled: true, BaseURL: "https://www.av-channel.com", RateLimit: 1000}
	acc := newScraper(settings, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "avchannel", acc.Name())
	assert.True(t, acc.IsEnabled())
	assert.Equal(t, settings.BaseURL, acc.Config().BaseURL)
	assert.NoError(t, acc.Close())
	assert.True(t, acc.ImageOnly())

	registry := scraperutil.NewScraperRegistry()
	Register(registry)
	reg, ok := registry.Get("avchannel")
	require.True(t, ok)
	assert.Equal(t, "AV Channel (high-res covers)", reg.Description)
	assert.False(t, reg.Defaults.Enabled)
	assert.Equal(t, defaultBaseURL, reg.Defaults.BaseURL)
	assert.Equal(t, 1000, reg.Defaults.RateLimit)
	inst, err := reg.Constructor(scraperutil.ScraperDeps{Settings: reg.Defaults})
	require.NoError(t, err)
	assert.Equal(t, "avchannel", inst.Name())
	for baseURL, wantErr := range map[string]bool{"https://www.av-channel.com": false, "https://av-channel.com/": false, "": false, "https://example.com": true} {
		assert.Equal(t, wantErr, reg.ValidateFn(&models.ScraperSettings{Enabled: true, BaseURL: baseURL}) != nil, baseURL)
	}

	proxy, download := &models.ProxyConfig{Enabled: true, Profile: "jp"}, &models.ProxyConfig{Enabled: true, Profile: "dl"}
	ps := newScraper(&models.ScraperSettings{Enabled: true, Proxy: proxy, DownloadProxy: download}, nil, models.FlareSolverrConfig{})
	for host, want := range map[string]bool{"img2.av-channel.com": true, "WWW.AV-CHANNEL.COM": true, " av-channel.com ": true, "": false, "pics.dmm.co.jp": false, "notav-channel.com": false} {
		gotDL, gotP, ok := ps.ResolveDownloadProxyForHost(host)
		assert.Equal(t, want, ok, host)
		if want {
			assert.Same(t, download, gotDL, host)
			assert.Same(t, proxy, gotP, host)
		}
	}
}
