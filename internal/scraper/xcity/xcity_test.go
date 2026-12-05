package xcity

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	frontPath  = "/imgsrc/image/maker/sod/star835/f_1533105243_1.jpg"
	spreadPath = "/imgsrc/image/maker/sod/star835/b_1533105242_1.jpg"
)

type size struct{ w, h int }

// site configures the fake xcity.jp server. A zero size serves 404.
type site struct {
	search       string // fixture name for the search page
	searchStatus int
	detailStatus map[string]int // by detail page id
	detailCalls  *atomic.Int32
	front        size
	spread       size
	onSpread     func() // called before the spread image is served
}

func jpegOf(t *testing.T, sz size) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, sz.w, sz.h)), nil))
	return buf.Bytes()
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return b
}

func newTestScraper(t *testing.T, cfg site, rateLimit int) (*scraper, *httptest.Server) {
	t.Helper()
	images := map[string]size{frontPath: cfg.front, spreadPath: cfg.spread}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/result_published/":
			assert.Equal(t, srv.URL+"/", r.Header.Get("Referer"), "search must send the site referer")
			assert.Equal(t, "star835", r.URL.Query().Get("q"))
			if cfg.searchStatus != 0 {
				w.WriteHeader(cfg.searchStatus)
				return
			}
			_, _ = w.Write(fixture(t, cfg.search))
		case r.URL.Path == "/avod/detail/":
			if cfg.detailCalls != nil {
				cfg.detailCalls.Add(1)
			}
			id := r.URL.Query().Get("id")
			if status := cfg.detailStatus[id]; status != 0 {
				w.WriteHeader(status)
				return
			}
			name := "detail_other.html"
			if id == "118151" {
				name = "detail.html"
			}
			_, _ = w.Write(fixture(t, name))
		case strings.HasPrefix(r.URL.Path, "/imgsrc/"):
			if r.URL.Path == spreadPath && cfg.onSpread != nil {
				cfg.onSpread()
			}
			sz := images[r.URL.Path]
			if sz.w == 0 {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(jpegOf(t, sz))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: srv.URL + "/", RateLimit: rateLimit, Timeout: 10}, nil, models.FlareSolverrConfig{})
	s.imageURL = srv.URL + "/imgsrc/"
	return s, srv
}

func TestSearch(t *testing.T) {
	big, cover, small := size{600, 850}, size{1200, 850}, size{180, 256}
	tests := []struct {
		name       string
		site       site
		wantPoster string // path suffix; "" means not found expected
		wantCover  string
		wantCrop   bool
	}{
		{"poster and cover", site{search: "search.html", front: big, spread: cover}, frontPath, spreadPath, false},
		{"small front crops cover", site{search: "search.html", front: small, spread: cover}, spreadPath, spreadPath, true},
		{"missing front crops cover", site{search: "search.html", spread: cover}, spreadPath, spreadPath, true},
		{"big front small spread", site{search: "search.html", front: big, spread: small}, frontPath, "", false},
		{"all small", site{search: "search.html", front: small, spread: small}, "", "", false},
		{"short front", site{search: "search.html", front: size{600, 700}, spread: size{999, 700}}, "", "", false},
		{"no search hit", site{search: "search_empty.html"}, "", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, srv := newTestScraper(t, tc.site, 0)
			got, err := s.Search(context.Background(), "STAR-835")
			if tc.wantPoster == "" {
				require.Nil(t, got)
				se, ok := models.AsScraperError(err)
				require.True(t, ok, "error %v", err)
				assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "xcity", got.Source)
			assert.Equal(t, srv.URL+"/avod/detail/?id=118151", got.SourceURL)
			assert.Equal(t, "STAR-835", got.ID)
			assert.Equal(t, srv.URL+tc.wantPoster, got.PosterURL)
			if tc.wantCover == "" {
				assert.Empty(t, got.CoverURL)
			} else {
				assert.Equal(t, srv.URL+tc.wantCover, got.CoverURL)
			}
			assert.Equal(t, tc.wantCrop, got.ShouldCropPoster)
			assert.Empty(t, got.Title)
		})
	}
}

func TestSearchErrors(t *testing.T) {
	tests := []struct {
		name     string
		id       string
		site     site
		wantKind models.ScraperErrorKind
	}{
		{"unsupported id", "FC2-PPV-123", site{}, models.ScraperErrorKindNotFound},
		{"hinban mismatch", "STAR-835", site{search: "search_other.html"}, models.ScraperErrorKindNotFound},
		{"search blocked", "STAR-835", site{searchStatus: http.StatusForbidden}, models.ScraperErrorKindBlocked},
		{"search legal block", "star835", site{searchStatus: http.StatusUnavailableForLegalReasons}, models.ScraperErrorKindBlocked},
		{"every detail unavailable", "STAR-835", site{search: "search.html", detailStatus: map[string]int{"200001": http.StatusServiceUnavailable, "118151": http.StatusServiceUnavailable}}, models.ScraperErrorKindUnavailable},
		{"one detail unavailable, other mismatched", "STAR-835", site{search: "search.html", detailStatus: map[string]int{"118151": http.StatusServiceUnavailable}}, models.ScraperErrorKindNotFound},
		{"links outside the result list", "STAR-835", site{search: "search_outside.html"}, models.ScraperErrorKindNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newTestScraper(t, tc.site, 0)
			got, err := s.Search(context.Background(), tc.id)
			require.Nil(t, got)
			se, ok := models.AsScraperError(err)
			require.True(t, ok, "error %v", err)
			assert.Equal(t, tc.wantKind, se.Kind)
		})
	}
}

func TestSearchSkipsFailedCandidate(t *testing.T) {
	s, srv := newTestScraper(t, site{search: "search.html", detailStatus: map[string]int{"200001": http.StatusServiceUnavailable}}, 0)
	got, err := s.GetURL(context.Background(), "STAR-835")
	require.NoError(t, err)
	assert.Equal(t, srv.URL+"/avod/detail/?id=118151", got)
}

func TestSearchCapsDetailPages(t *testing.T) {
	var calls atomic.Int32
	s, _ := newTestScraper(t, site{search: "search_many.html", detailCalls: &calls}, 0)
	_, err := s.GetURL(context.Background(), "STAR-835")
	se, ok := models.AsScraperError(err)
	require.True(t, ok, "error %v", err)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
	assert.EqualValues(t, maxDetailPages, calls.Load())
}

func TestSearchDisabled(t *testing.T) {
	var calls atomic.Int32
	s, _ := newTestScraper(t, site{search: "search.html", detailCalls: &calls}, 0)
	s.enabled = false
	got, err := s.Search(context.Background(), "STAR-835")
	require.Nil(t, got)
	require.ErrorContains(t, err, "disabled")
	assert.Zero(t, calls.Load())
}

func TestGetURLContentIDs(t *testing.T) {
	for _, id := range []string{"1star00835", "star00835", "STAR-0835"} {
		s, srv := newTestScraper(t, site{search: "search.html"}, 0)
		got, err := s.GetURL(context.Background(), id)
		require.NoError(t, err, id)
		assert.Equal(t, srv.URL+"/avod/detail/?id=118151", got, id)
	}
}

func TestGetURL(t *testing.T) {
	s, srv := newTestScraper(t, site{search: "search.html"}, 0)
	got, err := s.GetURL(context.Background(), " star835 ")
	require.NoError(t, err)
	assert.Equal(t, srv.URL+"/avod/detail/?id=118151", got)
}

func TestContextCancellation(t *testing.T) {
	t.Run("before request", func(t *testing.T) {
		s, _ := newTestScraper(t, site{search: "search.html"}, 1)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := s.Search(ctx, "STAR-835")
		require.ErrorIs(t, err, context.Canceled)
	})
	t.Run("during image checks", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s, _ := newTestScraper(t, site{search: "search.html", front: size{600, 850}, spread: size{1200, 850}, onSpread: cancel}, 0)
		got, err := s.Search(ctx, "STAR-835")
		require.Nil(t, got)
		require.ErrorIs(t, err, context.Canceled)
	})
}

func TestTransportError(t *testing.T) {
	s, srv := newTestScraper(t, site{}, 0)
	srv.Close()
	_, err := s.GetURL(context.Background(), "STAR-835")
	require.Error(t, err)
	_, isScraperErr := models.AsScraperError(err)
	assert.False(t, isScraperErr)
	assert.Contains(t, err.Error(), "failed to fetch")
}

func TestSameProduct(t *testing.T) {
	tests := []struct {
		hinban string
		want   bool
	}{
		{"STAR835", true},
		{"star-835", true},
		{"STAR0835", true},
		{"STAR8350", false},
		{"DVDES835", false},
		{"", false},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.want, sameProduct(tc.hinban, "star", "835"), tc.hinban)
	}
}

func TestRegister(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	Register(reg)
	t.Cleanup(func() { require.NoError(t, reg.Close()) })

	r, ok := reg.Get("xcity")
	require.True(t, ok)
	assert.Equal(t, "XCITY (high-res images)", r.Description)
	assert.False(t, r.Defaults.Enabled)
	assert.Equal(t, "https://xcity.jp", r.Defaults.BaseURL)
	assert.Equal(t, 1000, r.Defaults.RateLimit)

	validate := reg.GetValidateFn("xcity")
	for _, u := range []string{"", "https://xcity.jp", "https://www.xcity.jp/"} {
		assert.NoError(t, validate(&models.ScraperSettings{BaseURL: u}), u)
	}
	assert.Error(t, validate(&models.ScraperSettings{BaseURL: "https://example.com"}))

	constructor, ok := reg.GetScraperConstructor("xcity")
	require.True(t, ok)
	proxy := &models.ProxyConfig{Enabled: true}
	sc, err := constructor(scraperutil.ScraperDeps{Settings: models.ScraperSettings{Proxy: proxy}})
	require.NoError(t, err)
	assert.Equal(t, "xcity", sc.Name())
	assert.False(t, sc.IsEnabled())
	assert.Equal(t, proxy, sc.Config().Proxy)
	assert.NoError(t, sc.Close())
	imageOnly, ok := sc.(models.ImageOnlyScraper)
	require.True(t, ok, "registered scraper is image-only")
	assert.True(t, imageOnly.ImageOnly())

	s := sc.(*scraper)
	assert.Equal(t, defaultBaseURL, s.baseURL)
	assert.Equal(t, defaultImageURL, s.imageURL)

	resolver, ok := sc.(models.DownloadProxyResolver)
	require.True(t, ok)
	for host, want := range map[string]bool{"fs.xcity.jp": true, " XCITY.JP ": true, "notxcity.jp": false, "": false} {
		_, scraperProxy, handled := resolver.ResolveDownloadProxyForHost(host)
		assert.Equal(t, want, handled, host)
		if want {
			assert.Same(t, proxy, scraperProxy)
		}
	}
}

func TestDimensionsSkipRateLimiter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(jpegOf(t, size{1200, 850}))
	}))
	defer srv.Close()
	s := newScraper(&models.ScraperSettings{Enabled: true, RateLimit: 3_600_000}, nil, models.FlareSolverrConfig{})
	require.NoError(t, s.rateLimiter.Wait(context.Background()))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	w, h, ok := s.dimensions(ctx, srv.URL+"/image.jpg")

	require.True(t, ok, "image probes do not queue behind page requests")
	assert.Equal(t, 1200, w)
	assert.Equal(t, 850, h)
}

func TestDimensionsUndecodableImage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("<html>not an image</html>"))
	}))
	defer srv.Close()
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})

	_, _, ok := s.dimensions(context.Background(), srv.URL+"/image.jpg")

	assert.False(t, ok)
}

func TestImageSource(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	tests := []struct{ kind, path, want string }{
		{"package-b", "image/maker/sod/star835/b_1533105242_1.jpg", "https://fs.xcity.jp/imgsrc/image/maker/sod/star835/b_1533105242_1.jpg"},
		{"package", "image/maker/sod/star835/f_1533105243_1.JPEG", "https://fs.xcity.jp/imgsrc/image/maker/sod/star835/f_1533105243_1.JPEG"},
		{"package-b", "image/maker/prestige/abp251/b_1424419721_1.100", "https://faws.xcity.jp/package-b/large/image/maker/prestige/abp251/b_1424419721_1.100"},
		{"package", "image/maker/prestige/abp251/f_1424419720_1.100s", "https://faws.xcity.jp/package/large/image/maker/prestige/abp251/f_1424419720_1.100s"},
		{"package-b", "image/maker/prestige/abp275/b_1424844827_1.", "https://faws.xcity.jp/package-b/large/image/maker/prestige/abp275/b_1424844827_1."},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, s.imageSource(tt.kind, tt.path), tt.path)
	}
}
