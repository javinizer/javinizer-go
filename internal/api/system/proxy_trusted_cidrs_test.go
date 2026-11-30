package system

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDirectProxy_PrivateLANProxyOptIn(t *testing.T) {
	localProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("proxied-ok"))
	}))
	defer localProxy.Close()

	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}))

	profile := &models.ProxyProfile{URL: localProxy.URL}
	const allowedTargetURL = "http://localhost:8080/ip"

	t.Run("blocked by default when env var unset", func(t *testing.T) {
		t.Setenv(proxyTrustedCIDRsEnv, "")
		res := TestDirectProxy(context.Background(), allowedTargetURL, profile, "")
		require.False(t, res.Success)
		assert.Contains(t, res.Message, "SSRF blocked")
		assert.Contains(t, res.Message, proxyTrustedCIDRsEnv)
		assert.NotContains(t, res.Message, "not a forward proxy")
	})

	t.Run("blocked when proxy IP is outside trusted CIDR", func(t *testing.T) {
		t.Setenv(proxyTrustedCIDRsEnv, "192.168.1.0/24")
		res := TestDirectProxy(context.Background(), allowedTargetURL, profile, "")
		require.False(t, res.Success)
		assert.Contains(t, res.Message, "SSRF blocked")
		assert.Contains(t, res.Message, proxyTrustedCIDRsEnv)
	})

	t.Run("allowed when proxy IP matches trusted CIDR and warns on invalid entry", func(t *testing.T) {
		t.Setenv(proxyTrustedCIDRsEnv, "bad-cidr, 127.0.0.1")
		res := TestDirectProxy(context.Background(), allowedTargetURL, profile, "")
		require.True(t, res.Success, res.Message)
		assert.Equal(t, http.StatusOK, res.StatusCode)
	})

	t.Run("end-to-end proxy test endpoint issues verification token while target_url remains strictly public", func(t *testing.T) {
		t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.0/8")

		cfg := config.DefaultConfig(nil, nil)
		deps := newTestDeps(cfg, func(d *core.APIDeps) {
			d.TokenStore = core.NewTokenStore()
			t.Cleanup(func() { core.CloseTokenStore(d.TokenStore) })
		})
		router := gin.New()
		router.POST("/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

		okBody, err := json.Marshal(contracts.ProxyTestRequest{
			Mode:      "direct",
			TargetURL: allowedTargetURL,
			Proxy: models.ProxyConfig{
				Enabled:        true,
				DefaultProfile: "main",
				Profiles: map[string]models.ProxyProfile{
					"main": {URL: localProxy.URL},
				},
			},
		})
		require.NoError(t, err)
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/proxy/test", bytes.NewReader(okBody))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		var resp contracts.ProxyTestResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.True(t, resp.Success, resp.Message)
		assert.NotEmpty(t, resp.VerificationToken)

		blockedBody, err := json.Marshal(contracts.ProxyTestRequest{
			Mode:      "direct",
			TargetURL: "http://127.0.0.1:8080/internal",
			Proxy: models.ProxyConfig{
				Enabled:        true,
				DefaultProfile: "main",
				Profiles: map[string]models.ProxyProfile{
					"main": {URL: localProxy.URL},
				},
			},
		})
		require.NoError(t, err)
		w2 := httptest.NewRecorder()
		req2 := httptest.NewRequest(http.MethodPost, "/proxy/test", bytes.NewReader(blockedBody))
		req2.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w2, req2)
		require.Equal(t, http.StatusForbidden, w2.Code)
	})

	t.Run("socks5 transport keeps target dial strictly public even when trusted CIDRs are set", func(t *testing.T) {
		t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.0/8")
		socksProfile := &models.ProxyProfile{URL: "socks5://127.0.0.1:1080"}
		res := TestDirectProxy(context.Background(), "http://127.0.0.1:8080/internal", socksProfile, "")
		require.False(t, res.Success)
		assert.Contains(t, res.Message, "SSRF blocked")
	})
}

func TestFormatDirectProxyError_SSRFBlockedGuidance(t *testing.T) {
	err := errors.New(`Get "https://httpbin.org/ip": proxyconnect tcp: SSRF blocked: 192.168.1.131 resolves to private/internal IP 192.168.1.131`)
	msg := formatDirectProxyError(err)
	assert.Contains(t, msg, proxyTrustedCIDRsEnv)
	assert.NotContains(t, msg, "not a forward proxy")
}
