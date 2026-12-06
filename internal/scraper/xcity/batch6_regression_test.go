package xcity

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBatch6_FindDetailPropagatesContextCancelAfterNonMatchingCandidate(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var detailHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/result_published/") {
			_, _ = w.Write([]byte(`<div id="searchResult">
				<a href="/avod/detail/?id=1">first</a>
				<a href="/avod/detail/?id=2">second</a>
			</div>`))
			return
		}
		if detailHits.Add(1) == 1 {
			cancel()
			_, _ = w.Write([]byte(`<span id="hinban">OTHER-999</span>`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: srv.URL, RateLimit: 0}, nil, models.FlareSolverrConfig{})
	_, _, _, err := s.findDetail(ctx, "STAR-835")
	require.ErrorIs(t, err, context.Canceled)
}

func TestBatch6_RegisterConstructorHonorsGlobalDownloadProxy(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	Register(reg)
	ctor, ok := reg.GetScraperConstructor("xcity")
	require.True(t, ok)

	var dlProxyHits atomic.Int32
	dlProxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dlProxyHits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer dlProxySrv.Close()

	globalProxy := &models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "dl",
		Profiles:       map[string]models.ProxyProfile{"dl": {URL: dlProxySrv.URL}},
	}
	sc, err := ctor(scraperutil.ScraperDeps{
		Settings:      models.ScraperSettings{Enabled: true, Proxy: &models.ProxyConfig{Enabled: false}},
		GlobalProxy:   globalProxy,
		DownloadProxy: &models.ProxyConfig{Enabled: true, Profile: "dl"},
	})
	require.NoError(t, err)
	xs := sc.(*scraper)
	_, _, ok = xs.dimensions(context.Background(), "http://images.invalid/test.jpg")
	assert.False(t, ok)
	assert.Equal(t, int32(1), dlProxyHits.Load())
}
