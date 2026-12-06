package libredmm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBatch6_MediaClientHonorsGlobalAndSettingsDownloadProxy(t *testing.T) {
	t.Run("global DownloadProxy via Register constructor", func(t *testing.T) {
		reg := scraperutil.NewScraperRegistry()
		Register(reg)
		ctor, ok := reg.GetScraperConstructor("libredmm")
		require.True(t, ok)

		var dlHits atomic.Int32
		dlProxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dlHits.Add(1)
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
		ls := sc.(*scraper)
		require.NotNil(t, ls.mediaClient)
		assert.Same(t, ls.mediaClient, ls.mediaHTTPClient())
		_, _ = ls.mediaHTTPClient().R().SetContext(context.Background()).Head("http://images.invalid/ss.jpg")
		assert.Equal(t, int32(1), dlHits.Load())
	})

	t.Run("settings.DownloadProxy creates dedicated mediaClient", func(t *testing.T) {
		var dlHits atomic.Int32
		dlProxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dlHits.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}))
		defer dlProxySrv.Close()

		globalProxy := &models.ProxyConfig{
			Enabled:        true,
			DefaultProfile: "dl",
			Profiles:       map[string]models.ProxyProfile{"dl": {URL: dlProxySrv.URL}},
		}
		ls := newScraper(&models.ScraperSettings{
			Enabled:       true,
			Proxy:         &models.ProxyConfig{Enabled: false},
			DownloadProxy: &models.ProxyConfig{Enabled: true, Profile: "dl"},
		}, globalProxy, models.FlareSolverrConfig{})
		require.NotNil(t, ls.mediaClient)
		_, _ = ls.mediaHTTPClient().R().SetContext(context.Background()).Head("http://images.invalid/ss.jpg")
		assert.Equal(t, int32(1), dlHits.Load())
	})
}
