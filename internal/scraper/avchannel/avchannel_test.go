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
	searchStatus, imageStatus int
	searchBody, imageBody     []byte
	keywords                  map[string][]byte
	imagePath                 string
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
			w.WriteHeader(site.searchStatus)
			if site.keywords != nil {
				_, _ = w.Write(site.keywords[r.URL.Query().Get("searchKeyword")])
				return
			}
			_, _ = w.Write(site.searchBody)
		case site.imagePath:
			w.Header().Set("Content-Type", "image/jpeg")
			w.WriteHeader(site.imageStatus)
			_, _ = w.Write(site.imageBody)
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
	star := fixture(t, "search_star835.html")
	kmds := fixture(t, "search_kmds00078.html")
	empty := fixture(t, "search_empty.html")
	big, small, ph := testJPEG(t, 1280, 861), testJPEG(t, 800, 537), testJPEG(t, 780, 565)
	const starImg, kmdsImg = "/pict/S/STAR-835/P/pac_a.jpg", "/pict/K/KMDS-00078/P/pac_a.jpg"

	for _, tc := range []struct {
		name, id, wantSite, wantID string
		site                       fakeSite
		wantKind                   models.ScraperErrorKind
		wantStatus                 int
		wantErr                    bool
	}{
		{"large cover", "STAR-835", "STAR-835", "STAR-835", fakeSite{searchStatus: 200, searchBody: star, imagePath: starImg, imageStatus: 200, imageBody: big}, "", 0, false},
		{"lowercase unhyphenated", " star835 ", "STAR-835", "STAR-835", fakeSite{searchStatus: 200, searchBody: star, imagePath: starImg, imageStatus: 200, imageBody: big}, "", 0, false},
		{"zero padded", "kmds-078", "KMDS-00078", "KMDS-078", fakeSite{searchStatus: 200, keywords: map[string][]byte{"KMDS-00078": kmds}, imagePath: kmdsImg, imageStatus: 200, imageBody: big}, "", 0, false},
		{"padded listed unpadded", "KMDS-00078", "KMDS-078", "KMDS-078", fakeSite{searchStatus: 200, keywords: map[string][]byte{"KMDS-078": bytes.ReplaceAll(kmds, []byte("KMDS-00078"), []byte("KMDS-078"))}, imagePath: "/pict/K/KMDS-078/P/pac_a.jpg", imageStatus: 200, imageBody: big}, "", 0, false},
		{"DMM content id", "1star00835", "STAR-835", "STAR-835", fakeSite{searchStatus: 200, keywords: map[string][]byte{"STAR-835": star}, imagePath: starImg, imageStatus: 200, imageBody: big}, "", 0, false},
		{"five-digit no pad retry", "STAR-10835", "", "", fakeSite{searchStatus: 200, keywords: map[string][]byte{"STAR-835": star}}, models.ScraperErrorKindNotFound, 0, false},
		{"small cover", "STAR-835", "", "", fakeSite{searchStatus: 200, searchBody: star, imagePath: starImg, imageStatus: 200, imageBody: small}, models.ScraperErrorKindNotFound, 0, false},
		{"404 placeholder", "STAR-835", "", "", fakeSite{searchStatus: 200, searchBody: star, imagePath: starImg, imageStatus: 404, imageBody: ph}, models.ScraperErrorKindNotFound, 0, false},
		{"image forbidden", "STAR-835", "", "", fakeSite{searchStatus: 200, searchBody: star, imagePath: starImg, imageStatus: 403}, "", 403, false},
		{"image undecodable", "STAR-835", "", "", fakeSite{searchStatus: 200, searchBody: star, imagePath: starImg, imageStatus: 200, imageBody: []byte("not an image")}, "", 0, true},
		{"no matching link", "STAR-835", "", "", fakeSite{searchStatus: 200, searchBody: empty}, models.ScraperErrorKindNotFound, 0, false},
		{"unsupported id", "abc", "", "", fakeSite{searchStatus: 200, searchBody: star}, models.ScraperErrorKindNotFound, 0, false},
		{"search 403", "STAR-835", "", "", fakeSite{searchStatus: 403}, "", 403, false},
		{"search 451", "STAR-835", "", "", fakeSite{searchStatus: 451}, "", 451, false},
		{"search 503", "STAR-835", "", "", fakeSite{searchStatus: 503}, "", 503, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestScraper(t, tc.site, 0)
			res, err := s.Search(context.Background(), tc.id)
			switch {
			case tc.wantKind != "":
				se, ok := models.AsScraperError(err)
				require.True(t, ok, "err = %v", err)
				assert.Equal(t, tc.wantKind, se.Kind)
				assert.Nil(t, res)
			case tc.wantStatus != 0:
				se, ok := models.AsScraperError(err)
				require.True(t, ok, "err = %v", err)
				assert.Equal(t, tc.wantStatus, se.StatusCode)
				assert.Nil(t, res)
			case tc.wantErr:
				require.Error(t, err)
				assert.Nil(t, res)
			default:
				require.NoError(t, err)
				wantURL := s.imageURL + "/pict/" + tc.wantSite[:1] + "/" + tc.wantSite + "/P/pac_a.jpg"
				assert.Equal(t, &models.ScraperResult{Source: "avchannel", SourceURL: s.BaseURL + "/c/" + tc.wantSite + "/", ID: tc.wantID, CoverURL: wantURL, PosterURL: wantURL, ShouldCropPoster: true}, res)
			}
		})
	}
}

func TestGetURLErrorsAndCancellation(t *testing.T) {
	s := newTestScraper(t, fakeSite{searchStatus: 200, keywords: map[string][]byte{"KMDS-00078": fixture(t, "search_kmds00078.html")}}, 0)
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

	cs := newTestScraper(t, fakeSite{searchStatus: 200, searchBody: fixture(t, "search_star835.html")}, 1)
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
}

func TestAccessorsRegisterAndProxy(t *testing.T) {
	settings := &models.ScraperSettings{Enabled: true, BaseURL: "https://www.av-channel.com", RateLimit: 1000}
	s := newScraper(settings, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "avchannel", s.Name())
	assert.True(t, s.IsEnabled())
	assert.Equal(t, settings.BaseURL, s.Config().BaseURL)
	assert.NoError(t, s.Close())
	assert.True(t, s.ImageOnly())

	registry := scraperutil.NewScraperRegistry()
	Register(registry)
	reg, ok := registry.Get("avchannel")
	require.True(t, ok)
	assert.Equal(t, "AV Channel (high-res covers)", reg.Description)
	assert.False(t, reg.Defaults.Enabled)
	assert.Equal(t, defaultBaseURL, reg.Defaults.BaseURL)
	assert.Equal(t, 1000, reg.Defaults.RateLimit)
	instance, err := reg.Constructor(scraperutil.ScraperDeps{Settings: reg.Defaults})
	require.NoError(t, err)
	assert.Equal(t, "avchannel", instance.Name())
	for _, tc := range []struct {
		baseURL string
		wantErr bool
	}{
		{"https://www.av-channel.com", false}, {"https://av-channel.com/", false}, {"", false}, {"https://example.com", true},
	} {
		err := reg.ValidateFn(&models.ScraperSettings{Enabled: true, BaseURL: tc.baseURL})
		assert.Equal(t, tc.wantErr, err != nil, tc.baseURL)
	}

	proxy := &models.ProxyConfig{Enabled: true, Profile: "jp"}
	download := &models.ProxyConfig{Enabled: true, Profile: "dl"}
	ps := newScraper(&models.ScraperSettings{Enabled: true, Proxy: proxy, DownloadProxy: download}, nil, models.FlareSolverrConfig{})
	for _, host := range []string{"img2.av-channel.com", "WWW.AV-CHANNEL.COM", " av-channel.com "} {
		gotDL, gotP, ok := ps.ResolveDownloadProxyForHost(host)
		assert.True(t, ok, host)
		assert.Same(t, download, gotDL, host)
		assert.Same(t, proxy, gotP, host)
	}
	for _, host := range []string{"", "pics.dmm.co.jp", "notav-channel.com"} {
		_, _, ok := ps.ResolveDownloadProxyForHost(host)
		assert.False(t, ok, host)
	}
}
