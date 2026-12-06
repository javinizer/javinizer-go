package temp

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServeTempImage_PersistFailedFallback_HEADOmitsBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv(ssrf.ProxyTrustedCIDRsEnv, "127.0.0.1/32")

	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}))

	imgData := jpegBytes("persist-failed-head-test")
	proxyURL, _, _, _ := startMockSOCKS5ImageProxy(t, imgData)

	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = t.TempDir()
	cfg.System.ImageCacheEnabled = true
	cfg.System.ImageCacheTTLHours = 24
	cfg.Scrapers.Proxy = models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "main",
		Profiles: map[string]models.ProxyProfile{
			"main": {URL: proxyURL},
		},
	}

	deps := &core.APIDeps{
		CoreDeps: &commandutil.CoreDeps{},
		Fs:       afero.NewReadOnlyFs(afero.NewMemMapFs()),
	}
	deps.CoreDeps.SetConfig(cfg)
	rt := core.NewAPIRuntime(deps)
	t.Cleanup(rt.Shutdown)
	rt.InitAPIConfig()

	router := gin.New()
	router.HEAD("/temp/image", serveTempImage(rt))
	router.GET("/temp/image", serveTempImage(rt))

	target := "http://localhost/persist-failed-head.jpg"
	headReq := httptest.NewRequest(http.MethodHead, "/temp/image?url="+url.QueryEscape(target), nil)
	headW := httptest.NewRecorder()
	router.ServeHTTP(headW, headReq)

	require.Equal(t, http.StatusOK, headW.Code)
	assert.Empty(t, headW.Body.Bytes(), "HEAD response must not write body on persistFailed fallback")
	assert.Equal(t, "image/jpeg", headW.Header().Get("Content-Type"))
	assert.Equal(t, imageProxyCSP, headW.Header().Get("Content-Security-Policy"))
	assert.NotEmpty(t, headW.Header().Get(assetidentity.FingerprintHeader))

	getReq := httptest.NewRequest(http.MethodGet, "/temp/image?url="+url.QueryEscape(target), nil)
	getW := httptest.NewRecorder()
	router.ServeHTTP(getW, getReq)

	require.Equal(t, http.StatusOK, getW.Code)
	assert.Equal(t, imgData, getW.Body.Bytes())
}
