package system

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/javinizer/javinizer-go/internal/testutil/ssrffixture"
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
			router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(rt))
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
			w := performJSONRequest(router, http.MethodPost, "/proxy/test", bytes.NewReader(body))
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

func TestDirectProxy_PinsTargetIPOnHTTPProxyAndBlocksSocks5hPrivateTarget(t *testing.T) {
	t.Run("HTTP proxy receives pinned target IP and original Host header", func(t *testing.T) {
		t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.0/8")
		t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
			if ip := net.ParseIP(host); ip != nil {
				return []net.IP{ip}, nil
			}
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		}))

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = ln.Close() }()

		var mu sync.Mutex
		var gotReqLine string
		var gotHostHeader string
		done := make(chan struct{})
		go func() {
			defer close(done)
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			br := bufio.NewReader(conn)
			reqLine, _ := br.ReadString('\n')
			var hostHdr string
			for {
				line, rdErr := br.ReadString('\n')
				if rdErr != nil || line == "\r\n" || line == "\n" {
					break
				}
				if strings.HasPrefix(strings.ToLower(line), "host:") {
					hostHdr = strings.TrimSpace(line[len("host:"):])
				}
			}
			mu.Lock()
			gotReqLine = strings.TrimSpace(reqLine)
			gotHostHeader = hostHdr
			mu.Unlock()
			_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"))
		}()

		res := TestDirectProxy(context.Background(), "http://localhost:8080/ip", &models.ProxyProfile{URL: "http://" + ln.Addr().String()}, "")
		<-done
		require.True(t, res.Success, res.Message)

		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, "GET http://93.184.216.34:8080/ip HTTP/1.1", gotReqLine, "HTTP proxy must receive pinned IP, not unpinned hostname")
		assert.Equal(t, "localhost:8080", gotHostHeader, "original Host header must be preserved on the wire")
	})

	t.Run("socks5h blocks private target even when proxy CIDR is trusted", func(t *testing.T) {
		t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.0/8")
		res := TestDirectProxy(context.Background(), "http://127.0.0.1:8080/internal", &models.ProxyProfile{URL: "socks5h://127.0.0.1:1080"}, "")
		require.False(t, res.Success)
		assert.Contains(t, res.Message, "SSRF blocked")
	})
}

type unavailableVerificationTokenStore struct {
	core.TokenStoreInterface
	calls       int
	scope, hash string
}

func (s *unavailableVerificationTokenStore) Create(scope, hash string) (string, time.Time, error) {
	s.calls++
	s.scope = scope
	s.hash = hash
	return "", time.Time{}, errors.New("token store unavailable")
}

func TestProxySuccessfulConnectionDoesNotInventFailedToken(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(func(string) ([]net.IP, error) { return []net.IP{net.ParseIP("8.8.8.8")}, nil }))
	target := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer target.Close()
	proxy := startTestForwardProxy(t)
	defer proxy.Close()
	cfg := config.DefaultConfig(nil, nil)
	cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: proxy.URL}}}
	tokens := &unavailableVerificationTokenStore{}
	deps := newTestDeps(cfg, func(d *core.APIDeps) { d.TokenStore = tokens })
	payload := contracts.ProxyTestRequest{Mode: "direct", TargetURL: target.URL, Proxy: models.ProxyConfig{Enabled: true}}
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/proxy/test", strings.NewReader(string(raw)))
	c.Request.Header.Set("Content-Type", "application/json")
	testProxy(testkit.GetTestRuntime(deps))(c)
	require.Equal(t, http.StatusOK, rec.Code)
	var result contracts.ProxyTestResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
	require.True(t, result.Success, "token failure must not misreport the successful connection")
	require.Empty(t, result.VerificationToken, "failed issuance must not grant save authorization")
	require.Zero(t, result.TokenExpiresAt)
	require.Equal(t, 1, tokens.calls)
	require.Equal(t, "global", tokens.scope)
	expected, err := core.HashProxyConfig(payload.Proxy)
	require.NoError(t, err)
	require.Equal(t, expected, tokens.hash)
}

func TestProxyRejectsUnknownModeBeforeConnection(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(func(string) ([]net.IP, error) { return []net.IP{net.ParseIP("8.8.8.8")}, nil }))
	var requests atomic.Int64
	target := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected request", http.StatusInternalServerError)
	}))
	defer target.Close()
	deps := newTestDeps(config.DefaultConfig(nil, nil))
	raw, err := json.Marshal(contracts.ProxyTestRequest{Mode: "unknown", TargetURL: target.URL})
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/proxy/test", strings.NewReader(string(raw)))
	c.Request.Header.Set("Content-Type", "application/json")
	testProxy(testkit.GetTestRuntime(deps))(c)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "Invalid proxy test request")
	require.Zero(t, requests.Load(), "invalid mode must be rejected before contacting the target")
}

func TestVerifyChangedProxySettings_HashFailure(t *testing.T) {
	err := verifyChangedProxySettings(nil, map[string]string{"global": "tok"}, "global", "proxy", make(chan int))
	require.Error(t, err)
	require.Contains(t, err.Error(), "failed to hash proxy settings")
}

func TestProxySuccessfulConnection_HashFailureSkipsToken(t *testing.T) {
	origHash := hashProxyConfig
	t.Cleanup(func() { hashProxyConfig = origHash })
	hashProxyConfig = func(any) (string, error) {
		return "", errors.New("synthetic hash failure")
	}

	t.Cleanup(ssrf.SetLookupIPForTest(func(string) ([]net.IP, error) { return []net.IP{net.ParseIP("8.8.8.8")}, nil }))
	target := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer target.Close()
	proxy := startTestForwardProxy(t)
	defer proxy.Close()
	cfg := config.DefaultConfig(nil, nil)
	cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: proxy.URL}}}
	tokens := &unavailableVerificationTokenStore{}
	deps := newTestDeps(cfg, func(d *core.APIDeps) { d.TokenStore = tokens })
	payload := contracts.ProxyTestRequest{Mode: "direct", TargetURL: target.URL, Proxy: models.ProxyConfig{Enabled: true}}
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/proxy/test", strings.NewReader(string(raw)))
	c.Request.Header.Set("Content-Type", "application/json")
	testProxy(testkit.GetTestRuntime(deps))(c)
	require.Equal(t, http.StatusOK, rec.Code)
	var result contracts.ProxyTestResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
	require.True(t, result.Success)
	require.Empty(t, result.VerificationToken)
	require.Zero(t, tokens.calls)
}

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
		router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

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
		w := performJSONRequest(router, http.MethodPost, "/proxy/test", bytes.NewReader(okBody))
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
		w2 := performJSONRequest(router, http.MethodPost, "/proxy/test", bytes.NewReader(blockedBody))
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
