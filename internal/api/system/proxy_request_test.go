package system

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/javinizer/javinizer-go/internal/testutil/ssrffixture"
	"github.com/stretchr/testify/require"
)

func TestResolveProxyTestProfile(t *testing.T) {
	saved := models.ProxyProfile{URL: "http://saved:8080", Username: "saved-user", Password: "saved-password"}
	draft := models.ProxyProfile{URL: "http://draft:8080"}
	persisted := models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": saved}}
	for _, tc := range []struct {
		name    string
		request models.ProxyConfig
		want    models.ProxyProfile
	}{
		{"saved fallback", models.ProxyConfig{Enabled: true}, saved},
		{"named saved fallback", models.ProxyConfig{Enabled: true, Profile: "main"}, saved},
		{"default saved fallback", models.ProxyConfig{Enabled: true, DefaultProfile: "main"}, saved},
		{"disabled", models.ProxyConfig{}, models.ProxyProfile{}},
		{"empty profiles do not use saved", models.ProxyConfig{Enabled: true, Profiles: map[string]models.ProxyProfile{}}, models.ProxyProfile{}},
		{"missing requested profile", models.ProxyConfig{Enabled: true, Profile: "missing", Profiles: map[string]models.ProxyProfile{"main": draft}}, models.ProxyProfile{}},
		{"non-default draft without stale credentials", models.ProxyConfig{Enabled: true, Profile: "backup", Profiles: map[string]models.ProxyProfile{"backup": draft}}, draft},
		{"disabled draft", models.ProxyConfig{Profile: "main", Profiles: map[string]models.ProxyProfile{"main": draft}}, models.ProxyProfile{}},
	} {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, tc.want, *resolveProxyTestProfile(persisted, tc.request)) })
	}
}

func TestProxy_RedactedRequestCredentials(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(func(string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	}))
	for _, tc := range []struct {
		name      string
		requested models.ProxyProfile
		expected  models.ProxyProfile
	}{
		{"both redacted", models.ProxyProfile{Username: models.RedactedValue, Password: models.RedactedValue}, models.ProxyProfile{Username: "saved-user", Password: "saved-password"}},
		{"new username", models.ProxyProfile{Username: "new-user", Password: models.RedactedValue}, models.ProxyProfile{Username: "new-user", Password: "saved-password"}},
		{"new password", models.ProxyProfile{Username: models.RedactedValue, Password: "new-password"}, models.ProxyProfile{Username: "saved-user", Password: "new-password"}},
		{"cleared credentials", models.ProxyProfile{}, models.ProxyProfile{}},
		{"inherited credentials", models.ProxyProfile{Username: models.RedactedValue, Password: models.RedactedValue}, models.ProxyProfile{Username: "saved-user", Password: "saved-password"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var targetURL string
			var wantPinnedURL string
			var proxyRequests atomic.Int64
			proxy := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				proxyRequests.Add(1)
				if r.Method != http.MethodGet || !r.URL.IsAbs() || r.URL.String() != wantPinnedURL {
					t.Errorf("unexpected proxy request: %s %s", r.Method, r.URL)
					http.Error(w, "unexpected proxy request", http.StatusBadRequest)
					return
				}
				wantAuth := ""
				if tc.expected.Username != "" || tc.expected.Password != "" {
					wantAuth = "Basic " + base64.StdEncoding.EncodeToString([]byte(tc.expected.Username+":"+tc.expected.Password))
				}
				if r.Header.Get("Proxy-Authorization") != wantAuth {
					w.WriteHeader(http.StatusProxyAuthRequired)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer proxy.Close()
			targetURL = proxy.URL + "/proxy-probe"
			parsedProxy, err := url.Parse(proxy.URL)
			require.NoError(t, err)
			wantPinnedURL = "http://8.8.8.8:" + parsedProxy.Port() + "/proxy-probe"
			cfg := config.DefaultConfig(nil, nil)
			cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{
				"main":   {URL: "http://old-proxy:8080", Username: "saved-user", Password: "saved-password"},
				"backup": {URL: "http://backup:8080", Username: "backup-user", Password: "backup-password"},
			}}
			before, err := json.Marshal(cfg.Scrapers.Proxy)
			require.NoError(t, err)
			tokens := core.NewTokenStore()
			t.Cleanup(func() { core.CloseTokenStore(tokens) })
			deps := newTestDeps(cfg, func(d *core.APIDeps) { d.TokenStore = tokens })
			rt := testkit.GetTestRuntime(deps)
			router := gin.New()
			router.POST("/proxy/test", testProxy(rt))
			requested := tc.requested
			requested.URL = proxy.URL
			requestProxy := models.ProxyConfig{Enabled: true, Profile: "main", Profiles: map[string]models.ProxyProfile{
				"main":   requested,
				"backup": {URL: "http://backup:8080", Username: models.RedactedValue, Password: models.RedactedValue},
			}}
			if tc.name == "inherited credentials" {
				requestProxy.Profile = "backup"
				requestProxy.DefaultProfile = "main"
				requestProxy.Profiles["backup"] = models.ProxyProfile{URL: proxy.URL}
			}
			body, err := json.Marshal(contracts.ProxyTestRequest{Mode: "direct", TargetURL: targetURL, Proxy: requestProxy})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/proxy/test", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var response contracts.ProxyTestResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
			require.True(t, response.Success, response.Message)
			require.Equal(t, int64(1), proxyRequests.Load(), "must exercise the configured forward proxy")
			require.Equal(t, http.StatusOK, response.StatusCode)
			require.Equal(t, targetURL, response.TargetURL)
			expected := tc.expected
			expected.URL = proxy.URL
			requestProxy.Profile = ""
			requestProxy.DefaultProfile = "main"
			requestProxy.Profiles["main"] = expected
			requestProxy.Profiles["backup"] = cfg.Scrapers.Proxy.Profiles["backup"]
			if tc.name == "inherited credentials" {
				requestProxy.Profiles["backup"] = models.ProxyProfile{URL: proxy.URL}
			}
			hash, err := core.HashProxyConfig(requestProxy)
			require.NoError(t, err)
			require.True(t, tokens.Validate(response.VerificationToken, "global", hash))
			saveCfg := cfg.Clone()
			saveCfg.Scrapers.Proxy = requestProxy
			require.NoError(t, validateProxySaveConfig(deps, saveCfg, map[string]string{"global": response.VerificationToken}))
			after, err := json.Marshal(rt.GetAPIConfig().ProxyConfig)
			require.NoError(t, err)
			require.JSONEq(t, string(before), string(after))
		})
	}
}

func TestProxy_RequestProfiles(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(func(string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	}))
	for _, tc := range []struct {
		name       string
		persisted  models.ProxyConfig
		useDefault bool
	}{
		{name: "first setup"},
		{name: "default profile field", useDefault: true},
		{name: "replace saved profile", persisted: models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: "http://127.0.0.1:1"}}}},
		{name: "enable disabled saved proxy", persisted: models.ProxyConfig{DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: "http://127.0.0.1:1"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var targetURL string
			var wantPinnedURL string
			var proxyRequests atomic.Int64
			proxy := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				proxyRequests.Add(1)
				if r.Method != http.MethodGet || !r.URL.IsAbs() || r.URL.String() != wantPinnedURL {
					t.Errorf("unexpected proxy request: %s %s", r.Method, r.URL)
					http.Error(w, "unexpected proxy request", http.StatusBadRequest)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer proxy.Close()
			targetURL = proxy.URL + "/proxy-probe"
			parsedProxy, err := url.Parse(proxy.URL)
			require.NoError(t, err)
			wantPinnedURL = "http://8.8.8.8:" + parsedProxy.Port() + "/proxy-probe"
			cfg := config.DefaultConfig(nil, nil)
			cfg.Scrapers.Proxy = tc.persisted
			before, err := json.Marshal(cfg.Scrapers.Proxy)
			require.NoError(t, err)
			tokens := core.NewTokenStore()
			t.Cleanup(func() { core.CloseTokenStore(tokens) })
			deps := newTestDeps(cfg, func(d *core.APIDeps) { d.TokenStore = tokens })
			rt := testkit.GetTestRuntime(deps)
			router := gin.New()
			router.POST("/proxy/test", testProxy(rt))
			requestProxy := models.ProxyConfig{Enabled: true, Profile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: proxy.URL}}}
			if tc.useDefault {
				requestProxy.Profile = ""
				requestProxy.DefaultProfile = "main"
			}
			body, err := json.Marshal(contracts.ProxyTestRequest{Mode: "direct", TargetURL: targetURL, Proxy: requestProxy})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/proxy/test", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var response contracts.ProxyTestResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
			require.True(t, response.Success, response.Message)
			require.Equal(t, int64(1), proxyRequests.Load(), "must exercise the configured forward proxy")
			require.Equal(t, http.StatusOK, response.StatusCode)
			require.Equal(t, targetURL, response.TargetURL)
			requestProxy.Profile = ""
			requestProxy.DefaultProfile = "main"
			hash, err := core.HashProxyConfig(requestProxy)
			require.NoError(t, err)
			require.True(t, tokens.Validate(response.VerificationToken, "global", hash))
			saveCfg := cfg.Clone()
			saveCfg.Scrapers.Proxy = requestProxy
			require.NoError(t, validateProxySaveConfig(deps, saveCfg, map[string]string{"global": response.VerificationToken}))
			after, err := json.Marshal(rt.GetAPIConfig().ProxyConfig)
			require.NoError(t, err)
			require.JSONEq(t, string(before), string(after))
		})
	}
}
