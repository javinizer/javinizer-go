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

type site struct {
	search       string
	searchStatus int
	detailStatus map[string]int
	detailCalls  *atomic.Int32
	front        size
	spread       size
	onSpread     func()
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
			assert.Equal(t, srv.URL+"/", r.Header.Get("Referer"))
			assert.Equal(t, "star835", r.URL.Query().Get("q"))
			if c, err := r.Cookie("xcity_js"); err != nil || c.Value != "1" {
				_, _ = w.Write(fixture(t, "search_gate.html"))
				return
			}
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
	for _, tc := range []struct {
		wantPoster, wantCover string
		site                  site
		wantCrop              bool
	}{
		{frontPath, spreadPath, site{search: "search.html", front: big, spread: cover}, false},
		{spreadPath, spreadPath, site{search: "search.html", front: small, spread: cover}, true},
		{spreadPath, spreadPath, site{search: "search.html", spread: cover}, true},
		{frontPath, "", site{search: "search.html", front: big, spread: small}, false},
		{"", "", site{search: "search.html", front: small, spread: small}, false},
		{"", "", site{search: "search.html", front: size{600, 700}, spread: size{999, 700}}, false},
		{"", "", site{search: "search_empty.html"}, false},
	} {
		s, srv := newTestScraper(t, tc.site, 0)
		got, err := s.Search(context.Background(), "STAR-835")
		if tc.wantPoster == "" {
			require.Nil(t, got)
			se, ok := models.AsScraperError(err)
			require.True(t, ok, "error %v", err)
			assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
			continue
		}
		require.NoError(t, err)
		wantCover := ""
		if tc.wantCover != "" {
			wantCover = srv.URL + tc.wantCover
		}
		assert.Equal(t, []string{"xcity", srv.URL + "/avod/detail/?id=118151", "STAR-835", srv.URL + tc.wantPoster, wantCover, ""},
			[]string{got.Source, got.SourceURL, got.ID, got.PosterURL, got.CoverURL, got.Title})
		assert.Equal(t, tc.wantCrop, got.ShouldCropPoster)
	}
}

func TestSearchErrorsCapsAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		id       string
		site     site
		wantKind models.ScraperErrorKind
	}{
		{"FC2-PPV-123", site{}, models.ScraperErrorKindNotFound},
		{"STAR-835", site{search: "search_other.html"}, models.ScraperErrorKindNotFound},
		{"STAR-835", site{searchStatus: 403}, models.ScraperErrorKindBlocked},
		{"star835", site{searchStatus: 451}, models.ScraperErrorKindBlocked},
		{"STAR-835", site{search: "search.html", detailStatus: map[string]int{"200001": 503, "118151": 503}}, models.ScraperErrorKindUnavailable},
		{"STAR-835", site{search: "search.html", detailStatus: map[string]int{"118151": 503}}, models.ScraperErrorKindNotFound},
		{"STAR-835", site{search: "search_outside.html"}, models.ScraperErrorKindNotFound},
		{"STAR-835", site{search: "search_gate.html"}, models.ScraperErrorKindBlocked},
	} {
		s, _ := newTestScraper(t, tc.site, 0)
		got, err := s.Search(context.Background(), tc.id)
		require.Nil(t, got)
		se, ok := models.AsScraperError(err)
		require.True(t, ok, "error %v", err)
		assert.Equal(t, tc.wantKind, se.Kind)
	}
	var calls atomic.Int32
	s, _ := newTestScraper(t, site{search: "search_many.html", detailCalls: &calls}, 0)
	_, err := s.GetURL(context.Background(), "STAR-835")
	se, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
	assert.EqualValues(t, maxDetailPages, calls.Load())

	calls.Store(0)
	ds, _ := newTestScraper(t, site{search: "search.html", detailCalls: &calls}, 0)
	ds.Enabled = false
	got, err := ds.Search(context.Background(), "STAR-835")
	require.Nil(t, got)
	require.ErrorContains(t, err, "disabled")
	assert.Zero(t, calls.Load())

	cs, _ := newTestScraper(t, site{search: "search.html"}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = cs.Search(ctx, "STAR-835")
	require.ErrorIs(t, err, context.Canceled)

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	is, _ := newTestScraper(t, site{search: "search.html", front: size{600, 850}, spread: size{1200, 850}, onSpread: cancel2}, 0)
	got, err = is.Search(ctx2, "STAR-835")
	require.Nil(t, got)
	require.ErrorIs(t, err, context.Canceled)

	ctx3, cancel3 := context.WithCancel(context.Background())
	defer cancel3()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/result_published/") {
			_, _ = w.Write([]byte(`<div id="searchResult"><a href="/avod/detail/?id=1">1</a><a href="/avod/detail/?id=2">2</a></div>`))
			return
		}
		if hits.Add(1) == 1 {
			cancel3()
			_, _ = w.Write([]byte(`<span id="hinban">OTHER-999</span>`))
		}
	}))
	defer srv.Close()
	_, _, _, err = newScraper(&models.ScraperSettings{Enabled: true, BaseURL: srv.URL}, nil, models.FlareSolverrConfig{}).findDetail(ctx3, "STAR-835")
	require.ErrorIs(t, err, context.Canceled)
}

func TestRegisterAndImageSource(t *testing.T) {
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
	ctor, ok := reg.GetScraperConstructor("xcity")
	require.True(t, ok)
	proxy := &models.ProxyConfig{Enabled: true}
	sc, err := ctor(scraperutil.ScraperDeps{Settings: models.ScraperSettings{Proxy: proxy}})
	require.NoError(t, err)
	assert.Equal(t, "xcity", sc.Name())
	assert.False(t, sc.IsEnabled())
	assert.Equal(t, proxy, sc.Config().Proxy)
	assert.NoError(t, sc.Close())
	assert.True(t, sc.(models.ImageOnlyScraper).ImageOnly())
	s := sc.(*scraper)
	assert.Equal(t, defaultBaseURL, s.BaseURL)
	assert.Equal(t, defaultImageURL, s.imageURL)
	resolver := sc.(models.DownloadProxyResolver)
	for host, want := range map[string]bool{"fs.xcity.jp": true, " XCITY.JP ": true, "notxcity.jp": false, "": false} {
		_, sp, handled := resolver.ResolveDownloadProxyForHost(host)
		assert.Equal(t, want, handled, host)
		if want {
			assert.Same(t, proxy, sp)
		}
	}
	for _, tc := range [][3]string{
		{"package-b", "image/maker/sod/star835/b_1533105242_1.jpg", "https://fs.xcity.jp/imgsrc/image/maker/sod/star835/b_1533105242_1.jpg"},
		{"package", "image/maker/sod/star835/f_1533105243_1.JPEG", "https://fs.xcity.jp/imgsrc/image/maker/sod/star835/f_1533105243_1.JPEG"},
		{"package-b", "image/maker/prestige/abp251/b_1424419721_1.100", "https://faws.xcity.jp/package-b/large/image/maker/prestige/abp251/b_1424419721_1.100"},
		{"package", "image/maker/prestige/abp251/f_1424419720_1.100s", "https://faws.xcity.jp/package/large/image/maker/prestige/abp251/f_1424419720_1.100s"},
		{"package-b", "image/maker/prestige/abp275/b_1424844827_1.", "https://faws.xcity.jp/package-b/large/image/maker/prestige/abp275/b_1424844827_1."},
	} {
		assert.Equal(t, tc[2], s.imageSource(tc[0], tc[1]), tc[1])
	}
}
