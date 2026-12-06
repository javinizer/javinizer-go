package avchannel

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

func TestBatch6_RegisterConstructorHonorsGlobalDownloadProxy(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	Register(reg)
	ctor, ok := reg.GetScraperConstructor("avchannel")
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
	as := sc.(*scraper)
	_, err = as.imageWidth(context.Background(), "http://images.invalid/pac_a.jpg")
	require.Error(t, err)
	assert.Equal(t, int32(1), dlProxyHits.Load())
}
