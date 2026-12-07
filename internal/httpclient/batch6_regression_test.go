package httpclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBatch6_InitScraperClientFallbackPreservesDefaultsHeadersAndCookies(t *testing.T) {
	settings := &models.ScraperSettings{Enabled: true}
	result := InitScraperClient(settings, malformedRecoveryProxy(), models.FlareSolverrConfig{},
		WithHeaders(map[string]string{
			"User-Agent": "TestUA/1.0",
			"Cookie":     "age_check_done=1",
		}),
		WithCookies(map[string]string{"session": "tok123"}),
	)

	require.NotNil(t, result)
	require.NotNil(t, result.Client)
	assert.False(t, result.ProxyEnabled)
	assert.Nil(t, result.ProxyProfile)
	assert.Equal(t, DefaultTimeout, result.Client.GetClient().Timeout)
	assert.Equal(t, DefaultRetryCount, result.Client.RetryCount)
	assert.Equal(t, "TestUA/1.0", result.Client.Header.Get("User-Agent"))
	assert.Equal(t, "age_check_done=1; session=tok123", result.Client.Header.Get("Cookie"))
}

func TestBatch6_InitScraperClientFallbackCookiesWithoutExistingHeader(t *testing.T) {
	result := InitScraperClient(nil, malformedRecoveryProxy(), models.FlareSolverrConfig{},
		WithCookies(map[string]string{"cf_clearance": "abc"}),
	)
	require.NotNil(t, result)
	require.NotNil(t, result.Client)
	assert.Equal(t, DefaultTimeout, result.Client.GetClient().Timeout)
	assert.Equal(t, DefaultRetryCount, result.Client.RetryCount)
	assert.Equal(t, "cf_clearance=abc", result.Client.Header.Get("Cookie"))
}

func TestBatch6_AcceptEncodingDropsUnsupportedEncodings(t *testing.T) {
	for name, headers := range map[string]map[string]string{
		"StandardHTMLHeaders": StandardHTMLHeaders(),
		"JSONAPIHeaders":      JSONAPIHeaders(),
		"DMMHeaders":          DMMHeaders(),
		"R18DevHeaders":       R18DevHeaders(),
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, "gzip", headers["Accept-Encoding"])
		})
	}
}

func TestBatch6_NewImageClientHonorsGlobalDownloadProxy(t *testing.T) {
	img := probeJPEG(t, 12, 12)
	var dlHits atomic.Int32
	dlProxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dlHits.Add(1)
		_, _ = w.Write(img)
	}))
	defer dlProxySrv.Close()

	var scraperHits atomic.Int32
	scraperProxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scraperHits.Add(1)
		_, _ = w.Write(img)
	}))
	defer scraperProxySrv.Close()

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(img)
	}))
	defer target.Close()

	global := &models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "scraper",
		Profiles: map[string]models.ProxyProfile{
			"scraper":  {URL: scraperProxySrv.URL},
			"download": {URL: dlProxySrv.URL},
		},
	}
	globalDownload := &models.ProxyConfig{Enabled: true, Profile: "download"}

	client := NewImageClient(&models.ScraperSettings{
		Proxy:         &models.ProxyConfig{Enabled: true, Profile: "scraper"},
		DownloadProxy: &models.ProxyConfig{Enabled: false},
	}, global, globalDownload)

	w, h, status, err := ProbeImageSize(context.Background(), client, target.URL+"/x.jpg")
	require.NoError(t, err)
	assert.Equal(t, 12, w)
	assert.Equal(t, 12, h)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, int32(1), dlHits.Load())
	assert.Zero(t, scraperHits.Load())
}
