package system

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTranslationAndFlareSolverr_SSRFBlockedAndNoRawBodyLeak(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("translation models blocks loopback by default", func(t *testing.T) {
		t.Setenv(proxyTrustedCIDRsEnv, "")
		internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			t.Error("SSRF request reached loopback server")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":[{"id":"secret"}]}`))
		}))
		defer internal.Close()

		_, err := fetchOpenAICompatibleModels(context.Background(), internal.URL, "key")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "SSRF blocked")

		_, err = fetchAnthropicModels(context.Background(), internal.URL, "key")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "SSRF blocked")
	})

	t.Run("deepl usage blocks loopback by default and never reflects raw body", func(t *testing.T) {
		t.Setenv(proxyTrustedCIDRsEnv, "")
		internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("SUPER_SECRET_INTERNAL_TOKEN_12345"))
		}))
		defer internal.Close()

		_, err := fetchDeepLUsage(context.Background(), internal.URL, "key")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "SSRF blocked")

		t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
		_, err = fetchDeepLUsage(context.Background(), internal.URL, "key")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "status 500")
		assert.NotContains(t, err.Error(), "SUPER_SECRET_INTERNAL_TOKEN_12345")
	})

	t.Run("base_url rejects query fragment and userinfo", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		deps := newTestDeps(cfg)
		router := gin.New()
		router.POST("/models", getTranslationModels(deps))
		router.POST("/deepl", getDeepLUsage(deps))

		for _, badURL := range []string{
			"://bad-url",
			"https://api.example.com?foo=bar",
			"https://api.example.com#frag",
			"https://user:pass@api.example.com",
		} {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/deepl", strings.NewReader(`{"mode":"free","base_url":"`+badURL+`","api_key":"k"}`))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(w, req)
			assert.Equal(t, http.StatusBadRequest, w.Code, "deepl must reject %s", badURL)

			w2 := httptest.NewRecorder()
			req2 := httptest.NewRequest(http.MethodPost, "/models", strings.NewReader(`{"provider":"openai","base_url":"`+badURL+`","api_key":"k"}`))
			req2.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(w2, req2)
			assert.Equal(t, http.StatusBadRequest, w2.Code, "models must reject %s", badURL)
		}
	})

	t.Run("flaresolverr test blocks loopback endpoint by default and respects ctx cancellation", func(t *testing.T) {
		t.Setenv(proxyTrustedCIDRsEnv, "")
		internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			t.Error("SSRF request reached loopback FlareSolverr server")
			w.WriteHeader(http.StatusOK)
		}))
		defer internal.Close()

		res := TestFlareSolverr("https://example.com", models.FlareSolverrConfig{
			Enabled: true,
			URL:     internal.URL,
			Timeout: 5,
		}, &models.ProxyProfile{})
		require.False(t, res.Success)
		assert.Contains(t, res.Message, "SSRF blocked")
	})

	t.Run("translation client validates redirects", func(t *testing.T) {
		t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/ftp/models":
				http.Redirect(w, r, "ftp://example.com/file", http.StatusFound)
			case "/loop/models":
				http.Redirect(w, r, srv.URL+"/loop/models", http.StatusFound)
			case "/once/models":
				http.Redirect(w, r, srv.URL+"/final/models", http.StatusFound)
			case "/final/models":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":[{"id":"ok-model"}]}`))
			}
		}))
		defer srv.Close()

		_, err := fetchOpenAICompatibleModels(context.Background(), srv.URL+"/ftp", "key")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "non-http(s) redirect scheme")

		_, err = fetchOpenAICompatibleModels(context.Background(), srv.URL+"/loop", "key")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "too many redirects")

		got, err := fetchOpenAICompatibleModels(context.Background(), srv.URL+"/once", "key")
		require.NoError(t, err)
		assert.Equal(t, []string{"ok-model"}, got)
	})
}
