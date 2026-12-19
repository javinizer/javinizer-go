package core

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
)

func TestPathValidator_IsDirAllowed_UsesUnifiedWindowsNormalization(t *testing.T) {
	setWindowsOSForTest(t)

	root := t.TempDir()
	denied := filepath.Join(root, "secret")
	require.NoError(t, os.MkdirAll(denied, 0o755))

	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{root}, []string{denied}, false, nil)

	assert.True(t, v.IsDirAllowed(root))
	assert.False(t, v.IsDirAllowed(denied))
	assert.False(t, v.IsDirAllowed(denied+"."))
	assert.False(t, v.IsDirAllowed(denied+" "))
	assert.False(t, v.IsDirAllowed(filepath.Join(root, "CON")))
	assert.False(t, v.IsDirAllowed(`\\evil\share\videos`))
}

func TestResolveMediaProxyProfile_AndNewMediaProxyHTTPClient(t *testing.T) {
	t.Run("prefers download proxy override, falls back to standalone download proxy, then global proxy, then nil", func(t *testing.T) {
		globalProxy := models.ProxyConfig{
			Enabled:        true,
			DefaultProfile: "main",
			Profiles: map[string]models.ProxyProfile{
				"main": {URL: "http://global.example.com:8080"},
				"dl":   {URL: "http://dl.example.com:8080"},
			},
		}
		dlSpecific := models.ProxyConfig{Enabled: true, Profile: "dl"}
		got := httpclient.ResolveMediaProxyProfile(globalProxy, dlSpecific)
		require.NotNil(t, got)
		assert.Equal(t, "http://dl.example.com:8080", got.URL)

		dlStandalone := models.ProxyConfig{
			Enabled:        true,
			DefaultProfile: "standalone",
			Profiles: map[string]models.ProxyProfile{
				"standalone": {URL: "http://standalone.example.com:8080"},
			},
		}
		got = httpclient.ResolveMediaProxyProfile(models.ProxyConfig{Enabled: false}, dlStandalone)
		require.NotNil(t, got)
		assert.Equal(t, "http://standalone.example.com:8080", got.URL)

		got = httpclient.ResolveMediaProxyProfile(globalProxy, models.ProxyConfig{Enabled: false})
		require.NotNil(t, got)
		assert.Equal(t, "http://global.example.com:8080", got.URL)

		got = httpclient.ResolveMediaProxyProfile(models.ProxyConfig{}, models.ProxyConfig{})
		assert.Nil(t, got)
	})

	t.Run("NewAdaptiveMediaProxyHTTPClient configures proxy transport, parses trusted CIDRs, and falls back on invalid proxy URL", func(t *testing.T) {
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer proxySrv.Close()

		t.Setenv(ssrf.ProxyTrustedCIDRsEnv, "invalid-cidr, 127.0.0.1/32")

		directClient := httpclient.NewAdaptiveMediaProxyHTTPClient(models.ProxyConfig{}, models.ProxyConfig{}, nil, 5*time.Second, 0)
		require.NotNil(t, directClient)
		directTr, ok := directClient.Transport.(*http.Transport)
		require.True(t, ok)
		assert.Nil(t, directTr.Proxy)

		globalProxy := models.ProxyConfig{
			Enabled:        true,
			DefaultProfile: "main",
			Profiles: map[string]models.ProxyProfile{
				"main": {URL: proxySrv.URL},
			},
		}
		proxiedClient := httpclient.NewAdaptiveMediaProxyHTTPClient(globalProxy, models.ProxyConfig{}, nil, 5*time.Second, 0)
		require.NotNil(t, proxiedClient)
		require.NotNil(t, proxiedClient.Transport)
		_, isRawTransport := proxiedClient.Transport.(*http.Transport)
		assert.False(t, isRawTransport, "HTTP proxy media client must wrap transport with destination-pinning round-tripper")
		_, err := proxiedClient.Get("http://127.0.0.1/blocked")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "SSRF blocked")

		badProxy := models.ProxyConfig{
			Enabled:        true,
			DefaultProfile: "main",
			Profiles: map[string]models.ProxyProfile{
				"main": {URL: "://invalid-url"},
			},
		}
		fallbackClient := httpclient.NewAdaptiveMediaProxyHTTPClient(badProxy, models.ProxyConfig{}, nil, 5*time.Second, 0)
		require.NotNil(t, fallbackClient)
		fallbackTr, ok := fallbackClient.Transport.(*http.Transport)
		require.True(t, ok)
		assert.Nil(t, fallbackTr.Proxy)
	})

	t.Run("APIRuntime GetPosterManager builds poster manager with and without RuntimeState", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		cfg.System.TempDir = t.TempDir()
		cfg.Scrapers.Proxy = models.ProxyConfig{
			Enabled:        true,
			DefaultProfile: "main",
			Profiles: map[string]models.ProxyProfile{
				"main": {URL: "http://proxy.example.com:8080"},
			},
		}

		deps := &APIDeps{
			CoreDeps: &commandutil.CoreDeps{},
			Fs:       afero.NewMemMapFs(),
		}
		deps.CoreDeps.SetConfig(cfg)
		rt := NewAPIRuntime(deps)

		pmNoRuntime := rt.GetPosterManager()
		require.NotNil(t, pmNoRuntime)

		rt.EnsureRuntime()
		pmWithRuntime := rt.GetPosterManager()
		require.NotNil(t, pmWithRuntime)
	})
}
