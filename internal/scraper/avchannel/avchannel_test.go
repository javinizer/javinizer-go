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
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, width, height)), nil))
	return buf.Bytes()
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return b
}

// fakeSite serves one search response and one image response. When
// keywords is set, only those exact search keywords list results, as on the
// real site.
type fakeSite struct {
	searchStatus int
	searchBody   []byte
	keywords     map[string][]byte
	imagePath    string
	imageStatus  int
	imageBody    []byte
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
	big := testJPEG(t, 1280, 861)
	small := testJPEG(t, 800, 537)
	placeholder := testJPEG(t, 780, 565)

	tests := []struct {
		name       string
		id         string
		site       fakeSite
		wantSite   string
		wantID     string
		wantKind   models.ScraperErrorKind
		wantStatus int
		wantErr    bool
	}{
		{
			name:     "large cover",
			id:       "STAR-835",
			site:     fakeSite{searchStatus: 200, searchBody: star, imagePath: "/pict/S/STAR-835/P/pac_a.jpg", imageStatus: 200, imageBody: big},
			wantSite: "STAR-835", wantID: "STAR-835",
		},
		{
			name:     "lowercase unhyphenated id",
			id:       " star835 ",
			site:     fakeSite{searchStatus: 200, searchBody: star, imagePath: "/pict/S/STAR-835/P/pac_a.jpg", imageStatus: 200, imageBody: big},
			wantSite: "STAR-835", wantID: "STAR-835",
		},
		{
			name:     "site spelling with zero padding",
			id:       "kmds-078",
			site:     fakeSite{searchStatus: 200, keywords: map[string][]byte{"KMDS-00078": kmds}, imagePath: "/pict/K/KMDS-00078/P/pac_a.jpg", imageStatus: 200, imageBody: big},
			wantSite: "KMDS-00078", wantID: "KMDS-078",
		},
		{
			name:     "padded id listed unpadded",
			id:       "KMDS-00078",
			site:     fakeSite{searchStatus: 200, keywords: map[string][]byte{"KMDS-078": bytes.ReplaceAll(kmds, []byte("KMDS-00078"), []byte("KMDS-078"))}, imagePath: "/pict/K/KMDS-078/P/pac_a.jpg", imageStatus: 200, imageBody: big},
			wantSite: "KMDS-078", wantID: "KMDS-078",
		},
		{
			name:     "DMM content id",
			id:       "1star00835",
			site:     fakeSite{searchStatus: 200, keywords: map[string][]byte{"STAR-835": star}, imagePath: "/pict/S/STAR-835/P/pac_a.jpg", imageStatus: 200, imageBody: big},
			wantSite: "STAR-835", wantID: "STAR-835",
		},
		{
			name:     "five-digit number needs no padded retry",
			id:       "STAR-10835",
			site:     fakeSite{searchStatus: 200, keywords: map[string][]byte{"STAR-835": star}},
			wantKind: models.ScraperErrorKindNotFound,
		},
		{
			name:     "small cover is not found",
			id:       "STAR-835",
			site:     fakeSite{searchStatus: 200, searchBody: star, imagePath: "/pict/S/STAR-835/P/pac_a.jpg", imageStatus: 200, imageBody: small},
			wantKind: models.ScraperErrorKindNotFound,
		},
		{
			name:     "404 with placeholder is not found",
			id:       "STAR-835",
			site:     fakeSite{searchStatus: 200, searchBody: star, imagePath: "/pict/S/STAR-835/P/pac_a.jpg", imageStatus: 404, imageBody: placeholder},
			wantKind: models.ScraperErrorKindNotFound,
		},
		{
			name:       "image forbidden",
			id:         "STAR-835",
			site:       fakeSite{searchStatus: 200, searchBody: star, imagePath: "/pict/S/STAR-835/P/pac_a.jpg", imageStatus: 403},
			wantStatus: 403,
		},
		{
			name:    "image not decodable",
			id:      "STAR-835",
			site:    fakeSite{searchStatus: 200, searchBody: star, imagePath: "/pict/S/STAR-835/P/pac_a.jpg", imageStatus: 200, imageBody: []byte("not an image")},
			wantErr: true,
		},
		{
			name:     "no matching link",
			id:       "STAR-835",
			site:     fakeSite{searchStatus: 200, searchBody: empty},
			wantKind: models.ScraperErrorKindNotFound,
		},
		{
			name:     "unsupported id",
			id:       "abc",
			site:     fakeSite{searchStatus: 200, searchBody: star},
			wantKind: models.ScraperErrorKindNotFound,
		},
		{name: "search forbidden", id: "STAR-835", site: fakeSite{searchStatus: 403}, wantStatus: 403},
		{name: "search unavailable for legal reasons", id: "STAR-835", site: fakeSite{searchStatus: 451}, wantStatus: 451},
		{name: "search server error", id: "STAR-835", site: fakeSite{searchStatus: 503}, wantStatus: 503},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestScraper(t, tc.site, 0)
			result, err := s.Search(context.Background(), tc.id)

			switch {
			case tc.wantKind != "":
				se, ok := models.AsScraperError(err)
				require.True(t, ok, "err = %v", err)
				assert.Equal(t, tc.wantKind, se.Kind)
				assert.Nil(t, result)
			case tc.wantStatus != 0:
				se, ok := models.AsScraperError(err)
				require.True(t, ok, "err = %v", err)
				assert.Equal(t, tc.wantStatus, se.StatusCode)
				assert.Nil(t, result)
			case tc.wantErr:
				require.Error(t, err)
				assert.Nil(t, result)
			default:
				require.NoError(t, err)
				wantURL := s.imageURL + "/pict/" + tc.wantSite[:1] + "/" + tc.wantSite + "/P/pac_a.jpg"
				assert.Equal(t, &models.ScraperResult{
					Source:           "avchannel",
					SourceURL:        s.baseURL + "/c/" + tc.wantSite + "/",
					ID:               tc.wantID,
					CoverURL:         wantURL,
					PosterURL:        wantURL,
					ShouldCropPoster: true,
				}, result)
			}
		})
	}
}

func TestGetURL(t *testing.T) {
	s := newTestScraper(t, fakeSite{searchStatus: 200, keywords: map[string][]byte{"KMDS-00078": fixture(t, "search_kmds00078.html")}}, 0)
	got, err := s.GetURL(context.Background(), "KMDS-78")
	require.NoError(t, err)
	assert.Equal(t, s.baseURL+"/c/KMDS-00078/", got)

	_, err = s.GetURL(context.Background(), "STAR-1")
	se, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
}

func TestSearchDisabled(t *testing.T) {
	s := newScraper(&models.ScraperSettings{}, nil, models.FlareSolverrConfig{})
	assert.Equal(t, defaultBaseURL, s.baseURL)
	assert.Equal(t, defaultImageURL, s.imageURL)
	_, err := s.Search(context.Background(), "STAR-835")
	assert.Error(t, err)
}

func TestContextCancellation(t *testing.T) {
	s := newTestScraper(t, fakeSite{searchStatus: 200, searchBody: fixture(t, "search_star835.html")}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := s.Search(ctx, "STAR-835")
	assert.ErrorIs(t, err, context.Canceled)

	_, err = s.imageWidth(ctx, s.imageURL+"/pict/S/STAR-835/P/pac_a.jpg")
	assert.ErrorIs(t, err, context.Canceled)
}

func TestImageWidthSkipsRateLimiter(t *testing.T) {
	s := newTestScraper(t, fakeSite{imagePath: "/pict/S/STAR-835/P/pac_a.jpg", imageStatus: 200, imageBody: testJPEG(t, 1280, 861)}, 3_600_000)
	require.NoError(t, s.rateLimiter.Wait(context.Background()))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	width, err := s.imageWidth(ctx, s.imageURL+"/pict/S/STAR-835/P/pac_a.jpg")

	require.NoError(t, err, "image probes do not queue behind page requests")
	assert.Equal(t, 1280, width)
}

func TestTransportErrors(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: srv.URL, Timeout: 5}, nil, models.FlareSolverrConfig{})
	s.imageURL = srv.URL

	_, err := s.Search(context.Background(), "STAR-835")
	assert.ErrorContains(t, err, "failed to fetch AVChannel search page")

	_, err = s.imageWidth(context.Background(), srv.URL+"/pict/S/STAR-835/P/pac_a.jpg")
	assert.ErrorContains(t, err, "failed to probe AVChannel cover")
}

func TestAccessors(t *testing.T) {
	settings := &models.ScraperSettings{Enabled: true, BaseURL: "https://www.av-channel.com", RateLimit: 1000}
	s := newScraper(settings, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "avchannel", s.Name())
	assert.True(t, s.IsEnabled())
	assert.Equal(t, settings.BaseURL, s.Config().BaseURL)
	assert.NoError(t, s.Close())
	assert.True(t, s.ImageOnly())
}

func TestRegister(t *testing.T) {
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
		{baseURL: "https://www.av-channel.com"},
		{baseURL: "https://av-channel.com/"},
		{baseURL: ""},
		{baseURL: "https://example.com", wantErr: true},
	} {
		err := reg.ValidateFn(&models.ScraperSettings{Enabled: true, BaseURL: tc.baseURL})
		if tc.wantErr {
			assert.Error(t, err, tc.baseURL)
		} else {
			assert.NoError(t, err, tc.baseURL)
		}
	}
}

func TestResolveDownloadProxyForHost(t *testing.T) {
	proxy := &models.ProxyConfig{Enabled: true, Profile: "jp"}
	download := &models.ProxyConfig{Enabled: true, Profile: "dl"}
	s := newScraper(&models.ScraperSettings{Enabled: true, Proxy: proxy, DownloadProxy: download}, nil, models.FlareSolverrConfig{})

	for _, host := range []string{"img2.av-channel.com", "WWW.AV-CHANNEL.COM", " av-channel.com "} {
		gotDownload, gotProxy, ok := s.ResolveDownloadProxyForHost(host)
		assert.True(t, ok, host)
		assert.Same(t, download, gotDownload, host)
		assert.Same(t, proxy, gotProxy, host)
	}
	for _, host := range []string{"", "pics.dmm.co.jp", "notav-channel.com"} {
		_, _, ok := s.ResolveDownloadProxyForHost(host)
		assert.False(t, ok, host)
	}
}
