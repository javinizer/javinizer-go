package temp

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
)

func TestServeTempImage_HonorsConfiguredProxy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv(ssrf.ProxyTrustedCIDRsEnv, "127.0.0.1/32")

	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}))

	imgData := jpegBytes("proxied-image")
	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.Header().Set("Content-Type", "image/jpeg")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(imgData)
	}))
	defer proxySrv.Close()

	for _, cacheEnabled := range []bool{false, true} {
		name := "uncached"
		if cacheEnabled {
			name = "cached"
		}
		t.Run(name, func(t *testing.T) {
			before := proxyHits.Load()

			cfg := config.DefaultConfig(nil, nil)
			cfg.System.TempDir = t.TempDir()
			cfg.System.ImageCacheEnabled = cacheEnabled
			cfg.System.ImageCacheTTLHours = 24
			cfg.Scrapers.Proxy = models.ProxyConfig{
				Enabled:        true,
				DefaultProfile: "main",
				Profiles: map[string]models.ProxyProfile{
					"main": {URL: proxySrv.URL},
				},
			}

			deps := &core.APIDeps{
				CoreDeps: &commandutil.CoreDeps{},
				Fs:       afero.NewMemMapFs(),
			}
			deps.CoreDeps.SetConfig(cfg)
			rt := core.NewAPIRuntime(deps)
			rt.InitAPIConfig()

			router := gin.New()
			router.GET("/temp/image", serveTempImage(rt))

			target := "http://cdn.example.com/" + name + ".jpg"
			req := httptest.NewRequest(http.MethodGet, "/temp/image?url="+url.QueryEscape(target), nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Equal(t, imgData, w.Body.Bytes())
			assert.Equal(t, before+1, proxyHits.Load(), "image proxy request must route through configured proxy")
		})
	}
}
