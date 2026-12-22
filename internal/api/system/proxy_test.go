package system

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/javinizer/javinizer-go/internal/testutil/ssrffixture"
)

func startTestForwardProxy(t *testing.T) *httptest.Server {
	t.Helper()
	client := &http.Client{}
	return ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetURL := r.RequestURI
		if !strings.HasPrefix(targetURL, "http://") && !strings.HasPrefix(targetURL, "https://") {
			targetURL = r.URL.String()
		}
		if parsed, err := url.Parse(targetURL); err == nil && parsed.Port() != "" {
			if parsed.Hostname() == "8.8.8.8" || parsed.Hostname() == "93.184.216.34" {
				parsed.Host = "127.0.0.1:" + parsed.Port()
				targetURL = parsed.String()
			}
		}
		req, err := http.NewRequest(r.Method, targetURL, r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		req.Header = r.Header.Clone()
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		for k, vals := range resp.Header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
}

func TestProxyEndpoints_AndBranches(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(func(string) ([]net.IP, error) { return []net.IP{net.ParseIP("8.8.8.8")}, nil }))

	t.Run("direct and flaresolverr success", func(t *testing.T) {
		target := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
		defer target.Close()
		proxy := startTestForwardProxy(t)
		defer proxy.Close()
		cfg := config.DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: proxy.URL}}}
		r := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(newTestDeps(cfg))))
		w := performJSONRequest(r, http.MethodPost, "/proxy/test", bytes.NewReader(mustJSON(t, contracts.ProxyTestRequest{Mode: "direct", TargetURL: target.URL, Proxy: models.ProxyConfig{Enabled: true}})))
		require.Equal(t, 200, w.Code)
		var resp contracts.ProxyTestResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.True(t, resp.Success)
		assert.Equal(t, "direct", resp.Mode)
		assert.Equal(t, 200, resp.StatusCode)

		fs := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"<html>ok</html>","cookies":[{"name":"cf","value":"abc"}],"userAgent":"ua"}}`))
		}))
		defer fs.Close()
		fsDeps := newTestDeps(config.DefaultConfig(nil, nil), func(d *core.APIDeps) {
			d.TokenStore = core.NewTokenStore()
			t.Cleanup(func() { core.CloseTokenStore(d.TokenStore) })
		})
		rFS := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(fsDeps)))
		wf := performJSONRequest(rFS, http.MethodPost, "/proxy/test", bytes.NewReader(mustJSON(t, contracts.ProxyTestRequest{Mode: "flaresolverr", TargetURL: "https://javdb.com", FlareSolverr: models.FlareSolverrConfig{Enabled: true, URL: fs.URL}})))
		require.Equal(t, 200, wf.Code)
		require.NoError(t, json.Unmarshal(wf.Body.Bytes(), &resp))
		assert.True(t, resp.Success)
		assert.Equal(t, "flaresolverr", resp.Mode)
		assert.Equal(t, fs.URL, resp.FlareSolverrURL)
		assert.NotEmpty(t, resp.VerificationToken)
	})

	t.Run("validation and error responses", func(t *testing.T) {
		r := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(newTestDeps(config.DefaultConfig(nil, nil)))))
		for _, tc := range []struct {
			name, body, want string
			code             int
		}{
			{"invalid mode", `{"mode":"invalid","proxy":{"enabled":true,"url":"http://proxy.example.com:8080"}}`, "Invalid proxy test request", 400},
			{"malformed body", `{"mode":`, "Invalid proxy test request", 400},
			{"invalid target url", `{"mode":"direct","target_url":"ftp://example.com"}`, "target_url must be a valid http(s) URL", 400},
			{"default target no proxy", `{"mode":"direct","target_url":"","proxy":{"enabled":true}}`, "proxy.enabled=true and proxy profile with url are required", 400},
			{"direct disabled", `{"mode":"direct","target_url":"https://example.com","proxy":{"enabled":false}}`, "proxy.enabled=true and proxy profile with url are required", 400},
			{"flaresolverr disabled", `{"mode":"flaresolverr","target_url":"https://example.com","flaresolverr":{"enabled":false}}`, "flaresolverr.enabled=true and flaresolverr.url are required", 400},
			{"flaresolverr empty url", `{"mode":"flaresolverr","target_url":"https://example.com","flaresolverr":{"enabled":true,"url":"","timeout":30}}`, "flaresolverr.enabled=true and flaresolverr.url are required", 400},
		} {
			w := performJSONRequest(r, http.MethodPost, "/proxy/test", strings.NewReader(tc.body))
			require.Equal(t, tc.code, w.Code, tc.name)
			assert.Contains(t, w.Body.String(), tc.want, tc.name)
		}

		badTarget := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "blocked", 502) }))
		defer badTarget.Close()
		proxy := startTestForwardProxy(t)
		defer proxy.Close()
		cfg := config.DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: proxy.URL}}}
		rBad := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(newTestDeps(cfg))))
		wb := performJSONRequest(rBad, http.MethodPost, "/proxy/test", bytes.NewReader(mustJSON(t, contracts.ProxyTestRequest{Mode: "direct", TargetURL: badTarget.URL, Proxy: models.ProxyConfig{Enabled: true}})))
		var resp contracts.ProxyTestResponse
		require.NoError(t, json.Unmarshal(wb.Body.Bytes(), &resp))
		assert.False(t, resp.Success)
		assert.Equal(t, 502, resp.StatusCode)
		assert.Contains(t, resp.Message, "returned status 502")

		cfgInvalid := config.DefaultConfig(nil, nil)
		cfgInvalid.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: "http://[::1"}}}
		rInv := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(newTestDeps(cfgInvalid))))
		wi := performJSONRequest(rInv, http.MethodPost, "/proxy/test", bytes.NewReader(mustJSON(t, contracts.ProxyTestRequest{Mode: "direct", TargetURL: "https://example.com", Proxy: models.ProxyConfig{Enabled: true}})))
		require.NoError(t, json.Unmarshal(wi.Body.Bytes(), &resp))
		assert.False(t, resp.Success)
		assert.Contains(t, resp.Message, "failed to create proxy transport")

		closed := ssrffixture.NewServer(t, http.NotFoundHandler())
		closed.Close()
		cfgClosed := config.DefaultConfig(nil, nil)
		cfgClosed.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: closed.URL}}}
		rCl := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(newTestDeps(cfgClosed))))
		wc := performJSONRequest(rCl, http.MethodPost, "/proxy/test", bytes.NewReader(mustJSON(t, contracts.ProxyTestRequest{Mode: "direct", TargetURL: closed.URL, Proxy: models.ProxyConfig{Enabled: true}})))
		require.NoError(t, json.Unmarshal(wc.Body.Bytes(), &resp))
		assert.False(t, resp.Success)
		assert.Contains(t, resp.Message, "direct proxy request failed")
		assert.Contains(t, strings.ToLower(resp.Message), "refused")

		var connects atomic.Int64
		nonProxy := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			connects.Add(1)
			assert.Equal(t, http.MethodConnect, r.Method)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}))
		defer nonProxy.Close()
		cfgNP := config.DefaultConfig(nil, nil)
		cfgNP.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: nonProxy.URL}}}
		rNP := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(newTestDeps(cfgNP))))
		wn := performJSONRequest(rNP, http.MethodPost, "/proxy/test", bytes.NewReader(mustJSON(t, contracts.ProxyTestRequest{Mode: "direct", TargetURL: "https" + strings.TrimPrefix(nonProxy.URL, "http"), Proxy: models.ProxyConfig{Enabled: true}})))
		require.NoError(t, json.Unmarshal(wn.Body.Bytes(), &resp))
		assert.False(t, resp.Success)
		assert.Contains(t, resp.Message, "not a forward proxy")
		assert.Equal(t, int64(1), connects.Load())

		fsErr := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"error","message":"blocked"}`))
		}))
		defer fsErr.Close()
		wf := performJSONRequest(r, http.MethodPost, "/proxy/test", strings.NewReader(`{"mode":"flaresolverr","target_url":"https://example.com","flaresolverr":{"enabled":true,"url":"`+fsErr.URL+`","timeout":5}}`))
		require.NoError(t, json.Unmarshal(wf.Body.Bytes(), &resp))
		assert.False(t, resp.Success)
		assert.Contains(t, resp.Message, "flaresolverr request failed")
	})

	t.Run("ssrf block and helper functions", func(t *testing.T) {
		t.Cleanup(ssrf.SetLookupIPForTest(nil))
		r := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(newTestDeps(config.DefaultConfig(nil, nil)))))
		assert.Equal(t, http.StatusForbidden, performJSONRequest(r, http.MethodPost, "/proxy/test", strings.NewReader(`{"mode":"direct","target_url":"http://127.0.0.1:8080","proxy":{"enabled":true}}`)).Code)

		assert.True(t, isValidHTTPURL("https://example.com"))
		assert.True(t, isValidHTTPURL("http://localhost:8080/path"))
		assert.False(t, isValidHTTPURL("ftp://example.com"))
		assert.False(t, isValidHTTPURL("https:///missing-host"))
		assert.False(t, isValidHTTPURL("://bad-url"))

		a := map[string]models.ProxyProfile{"test": {URL: "http://localhost:8080"}}
		assert.True(t, proxyProfilesEqual(a, map[string]models.ProxyProfile{"test": {URL: "http://localhost:8080"}}))
		assert.False(t, proxyProfilesEqual(a, map[string]models.ProxyProfile{}))
		assert.False(t, proxyProfilesEqual(a, map[string]models.ProxyProfile{"test": {URL: "http://other:9090"}}))
		assert.False(t, proxyProfilesEqual(a, map[string]models.ProxyProfile{"other": {URL: "http://localhost:8080"}}))

		assert.Contains(t, formatDirectProxyError(nil), "direct proxy request failed")
		assert.Contains(t, formatDirectProxyError(assert.AnError), "direct proxy request failed")
		ssrfMsg := formatDirectProxyError(errors.New(`proxyconnect tcp: SSRF blocked: 192.168.1.131 resolves to private/internal IP`))
		assert.Contains(t, ssrfMsg, proxyTrustedCIDRsEnv)
		assert.NotContains(t, ssrfMsg, "not a forward proxy")

		for _, tc := range []struct {
			cfg models.FlareSolverrConfig
			msg string
		}{
			{models.FlareSolverrConfig{Enabled: true}, "failed to create flaresolverr client"},
			{models.FlareSolverrConfig{Enabled: false}, "not enabled"},
		} {
			res := TestFlareSolverr("https://example.invalid", tc.cfg, &models.ProxyProfile{})
			assert.False(t, res.Success)
			assert.Contains(t, res.Message, tc.msg)
			assert.Empty(t, res.VerificationToken)
		}
	})
}

func TestUpdateConfig_ProxyVerification(t *testing.T) {
	newProxy := models.ProxyConfig{Enabled: true, DefaultProfile: "test", Profiles: map[string]models.ProxyProfile{"test": {URL: "http://proxy.example:8080"}}}
	for _, tc := range []struct {
		name, tokenMode, want string
		code                  int
		preconfigured         bool
	}{
		{"missing token", "none", "proxy settings changed but no test verification token provided", 400, false},
		{"valid token", "valid", "Configuration saved and reloaded successfully", 200, false},
		{"invalid token", "invalid", "proxy verification token is invalid or expired", 400, false},
		{"wrong hash token", "wrong_hash", "proxy verification token is invalid or expired", 400, false},
		{"unchanged proxy", "none", "Configuration saved and reloaded successfully", 200, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			initCfg := config.DefaultConfig(nil, nil)
			if tc.preconfigured {
				initCfg.Scrapers.Proxy = newProxy
			}
			deps := createTestDeps(t, initCfg, filepath.Join(t.TempDir(), "config.yaml"))
			deps.CoreDeps.SetConfig(initCfg)
			deps.TokenStore = core.NewTokenStore()
			t.Cleanup(func() { core.CloseTokenStore(deps.TokenStore) })
			cfg := *initCfg
			if tc.preconfigured {
				cfg.Server.Host = "192.168.1.1"
			} else {
				cfg.Scrapers.Proxy = newProxy
			}
			req := UpdateConfigRequest{Config: cfg}
			switch tc.tokenMode {
			case "valid":
				h, _ := core.HashProxyConfig(newProxy)
				vt, _, _ := deps.TokenStore.Create("global", h)
				req.ProxyVerificationTokens = map[string]string{"global": vt}
			case "invalid":
				req.ProxyVerificationTokens = map[string]string{"global": "invalid_token"}
			case "wrong_hash":
				vt, _, _ := deps.TokenStore.Create("global", "wrong_hash")
				req.ProxyVerificationTokens = map[string]string{"global": vt}
			}
			r := newTestRouter(http.MethodPut, "/config", updateConfig(testkit.GetTestRuntime(deps)))
			w := performJSONRequest(r, http.MethodPut, "/config", bytes.NewReader(mustJSON(t, req)))
			require.Equal(t, tc.code, w.Code)
			assert.Contains(t, w.Body.String(), tc.want)
		})
	}

	t.Run("flaresolverr tokens and legacy normalization", func(t *testing.T) {
		old := config.DefaultConfig(nil, nil)
		deps := newTestDeps(old)
		deps.TokenStore = core.NewTokenStore()
		t.Cleanup(func() { core.CloseTokenStore(deps.TokenStore) })
		next := config.DefaultConfig(nil, nil)
		next.Scrapers.FlareSolverr.Enabled = true
		next.Scrapers.FlareSolverr.URL = "http://127.0.0.1:8191/new"
		h, err := core.HashProxyConfig(next.Scrapers.FlareSolverr)
		require.NoError(t, err)
		tok, _, err := deps.TokenStore.Create("flaresolverr", h)
		require.NoError(t, err)
		wrong, _, err := deps.TokenStore.Create("global", h)
		require.NoError(t, err)
		for _, tc := range []struct{ tok, want string }{
			{"", "no test verification token"},
			{"unknown", "invalid or expired"},
			{wrong, "invalid or expired"},
			{tok, ""},
		} {
			err := validateProxySaveConfig(deps, next, map[string]string{"flaresolverr": tc.tok})
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
		}
		next.Scrapers.FlareSolverr.Timeout++
		require.ErrorContains(t, validateProxySaveConfig(deps, next, map[string]string{"flaresolverr": tok}), "invalid or expired")

		oldLeg := config.DefaultConfig(nil, nil)
		oldLeg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, Profile: "primary"}
		depsLeg := newTestDeps(oldLeg)
		depsLeg.TokenStore = core.NewTokenStore()
		t.Cleanup(func() { core.CloseTokenStore(depsLeg.TokenStore) })
		nextLeg := config.DefaultConfig(nil, nil)
		nextLeg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "primary"}
		require.NoError(t, validateProxySaveConfig(depsLeg, nextLeg, nil))
		nextLeg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, Profile: "replacement"}
		require.ErrorContains(t, validateProxySaveConfig(depsLeg, nextLeg, nil), "no test verification token")
		require.Equal(t, "primary", oldLeg.Scrapers.Proxy.Profile)
		require.Equal(t, "replacement", nextLeg.Scrapers.Proxy.Profile)
		require.ErrorContains(t, verifyChangedProxySettings(nil, map[string]string{"global": "tok"}, "global", "proxy", make(chan int)), "failed to hash proxy settings")
	})
}

func TestProxyProfileResolution_AndRedactedCredentials(t *testing.T) {
	saved := models.ProxyProfile{URL: "http://saved:8080", Username: "saved-user", Password: "saved-password"}
	draft := models.ProxyProfile{URL: "http://draft:8080"}
	persisted := models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": saved}}
	for _, tc := range []struct {
		name string
		req  models.ProxyConfig
		want models.ProxyProfile
	}{
		{"saved fallback", models.ProxyConfig{Enabled: true}, saved},
		{"named saved fallback", models.ProxyConfig{Enabled: true, Profile: "main"}, saved},
		{"default saved fallback", models.ProxyConfig{Enabled: true, DefaultProfile: "main"}, saved},
		{"disabled", models.ProxyConfig{}, models.ProxyProfile{}},
		{"empty profiles", models.ProxyConfig{Enabled: true, Profiles: map[string]models.ProxyProfile{}}, models.ProxyProfile{}},
		{"missing profile", models.ProxyConfig{Enabled: true, Profile: "missing", Profiles: map[string]models.ProxyProfile{"main": draft}}, models.ProxyProfile{}},
		{"non-default draft", models.ProxyConfig{Enabled: true, Profile: "backup", Profiles: map[string]models.ProxyProfile{"backup": draft}}, draft},
		{"disabled draft", models.ProxyConfig{Profile: "main", Profiles: map[string]models.ProxyProfile{"main": draft}}, models.ProxyProfile{}},
	} {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, tc.want, *resolveProxyTestProfile(persisted, tc.req)) })
	}

	t.Cleanup(ssrf.SetLookupIPForTest(func(string) ([]net.IP, error) { return []net.IP{net.ParseIP("8.8.8.8")}, nil }))
	for _, tc := range []struct {
		name      string
		requested models.ProxyProfile
		expected  models.ProxyProfile
	}{
		{"both redacted", models.ProxyProfile{Username: models.RedactedValue, Password: models.RedactedValue}, models.ProxyProfile{Username: "saved-user", Password: "saved-password"}},
		{"new username", models.ProxyProfile{Username: "new-user", Password: models.RedactedValue}, models.ProxyProfile{Username: "new-user", Password: "saved-password"}},
		{"new password", models.ProxyProfile{Username: models.RedactedValue, Password: "new-password"}, models.ProxyProfile{Username: "saved-user", Password: "new-password"}},
		{"cleared", models.ProxyProfile{}, models.ProxyProfile{}},
		{"inherited", models.ProxyProfile{Username: models.RedactedValue, Password: models.RedactedValue}, models.ProxyProfile{Username: "saved-user", Password: "saved-password"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var wantPinned string
			var reqs atomic.Int64
			proxy := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reqs.Add(1)
				if r.Method != http.MethodGet || !r.URL.IsAbs() || r.URL.String() != wantPinned {
					http.Error(w, "unexpected", 400)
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
				w.WriteHeader(200)
			}))
			defer proxy.Close()
			u, err := url.Parse(proxy.URL)
			require.NoError(t, err)
			wantPinned = "http://8.8.8.8:" + u.Port() + "/proxy-probe"
			cfg := config.DefaultConfig(nil, nil)
			cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{
				"main":   {URL: "http://old-proxy:8080", Username: "saved-user", Password: "saved-password"},
				"backup": {URL: "http://backup:8080", Username: "backup-user", Password: "backup-password"},
			}}
			before := string(mustJSON(t, cfg.Scrapers.Proxy))
			tokens := core.NewTokenStore()
			t.Cleanup(func() { core.CloseTokenStore(tokens) })
			deps := newTestDeps(cfg, func(d *core.APIDeps) { d.TokenStore = tokens })
			rt := testkit.GetTestRuntime(deps)
			reqP := tc.requested
			reqP.URL = proxy.URL
			rp := models.ProxyConfig{Enabled: true, Profile: "main", Profiles: map[string]models.ProxyProfile{"main": reqP, "backup": {URL: "http://backup:8080", Username: models.RedactedValue, Password: models.RedactedValue}}}
			if tc.name == "inherited" {
				rp.Profile, rp.DefaultProfile = "backup", "main"
				rp.Profiles["backup"] = models.ProxyProfile{URL: proxy.URL}
			}
			r := newTestRouter(http.MethodPost, "/proxy/test", testProxy(rt))
			w := performJSONRequest(r, http.MethodPost, "/proxy/test", bytes.NewReader(mustJSON(t, contracts.ProxyTestRequest{Mode: "direct", TargetURL: proxy.URL + "/proxy-probe", Proxy: rp})))
			require.Equal(t, 200, w.Code, w.Body.String())
			var resp contracts.ProxyTestResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			require.True(t, resp.Success, resp.Message)
			require.Equal(t, int64(1), reqs.Load())
			exp := tc.expected
			exp.URL = proxy.URL
			rp.Profile, rp.DefaultProfile = "", "main"
			rp.Profiles["main"] = exp
			rp.Profiles["backup"] = cfg.Scrapers.Proxy.Profiles["backup"]
			if tc.name == "inherited" {
				rp.Profiles["backup"] = models.ProxyProfile{URL: proxy.URL}
			}
			h, err := core.HashProxyConfig(rp)
			require.NoError(t, err)
			require.True(t, tokens.Validate(resp.VerificationToken, "global", h))
			saveCfg := cfg.Clone()
			saveCfg.Scrapers.Proxy = rp
			require.NoError(t, validateProxySaveConfig(deps, saveCfg, map[string]string{"global": resp.VerificationToken}))
			require.JSONEq(t, before, string(mustJSON(t, rt.GetAPIConfig().ProxyConfig)))
		})
	}
}

type unavailableVerificationTokenStore struct {
	core.TokenStoreInterface
	calls       int
	scope, hash string
}

func (s *unavailableVerificationTokenStore) Create(scope, hash string) (string, time.Time, error) {
	s.calls++
	s.scope, s.hash = scope, hash
	return "", time.Time{}, errors.New("token store unavailable")
}

func TestProxySecurity_SOCKS5PinningTokenFailuresAndLANOptIn(t *testing.T) {
	t.Run("SOCKS5 SSRF blocked and embedded creds restored", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = ln.Close() }()
		var accepted atomic.Int32
		var mu sync.Mutex
		var gotUser, gotPass string
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				accepted.Add(1)
				go func(conn net.Conn) {
					defer func() { _ = conn.Close() }()
					hdr := make([]byte, 2)
					if _, err := io.ReadFull(conn, hdr); err != nil {
						return
					}
					_, _ = io.ReadFull(conn, make([]byte, hdr[1]))
					_, _ = conn.Write([]byte{0x05, 0x02})
					ah := make([]byte, 2)
					if _, err := io.ReadFull(conn, ah); err != nil {
						return
					}
					u := make([]byte, ah[1])
					_, _ = io.ReadFull(conn, u)
					pl := make([]byte, 1)
					_, _ = io.ReadFull(conn, pl)
					p := make([]byte, pl[0])
					_, _ = io.ReadFull(conn, p)
					mu.Lock()
					gotUser, gotPass = string(u), string(p)
					mu.Unlock()
					_, _ = conn.Write([]byte{0x01, 0x00})
					rh := make([]byte, 4)
					_, _ = io.ReadFull(conn, rh)
					switch rh[3] {
					case 0x01:
						_, _ = io.CopyN(io.Discard, conn, 4)
					case 0x03:
						l := make([]byte, 1)
						_, _ = io.ReadFull(conn, l)
						_, _ = io.CopyN(io.Discard, conn, int64(l[0]))
					default:
						return
					}
					_, _ = io.CopyN(io.Discard, conn, 2)
					_, _ = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
					if _, err := http.ReadRequest(bufio.NewReader(conn)); err != nil {
						return
					}
					_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"))
				}(c)
			}
		}()
		t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
			if ip := net.ParseIP(host); ip != nil {
				return []net.IP{ip}, nil
			}
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		}))
		t.Setenv(proxyTrustedCIDRsEnv, "")
		res := TestDirectProxy(context.Background(), "http://localhost/ip", &models.ProxyProfile{URL: "socks5://" + ln.Addr().String()}, "")
		require.False(t, res.Success)
		assert.Contains(t, res.Message, "SSRF blocked")
		assert.Zero(t, accepted.Load())

		t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
		cfg := config.DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: "socks5://alice:secret@" + ln.Addr().String()}}}
		deps := newTestDeps(cfg, func(d *core.APIDeps) {
			d.TokenStore = core.NewTokenStore()
			t.Cleanup(func() { core.CloseTokenStore(d.TokenStore) })
		})
		r := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))
		w := performJSONRequest(r, http.MethodPost, "/proxy/test", bytes.NewReader(mustJSON(t, contracts.ProxyTestRequest{Mode: "direct", TargetURL: "http://localhost/ip", Proxy: cfg.Scrapers.Proxy.Redact()})))
		require.Equal(t, 200, w.Code)
		var resp contracts.ProxyTestResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.True(t, resp.Success, resp.Message)
		mu.Lock()
		assert.Equal(t, "alice", gotUser)
		assert.Equal(t, "secret", gotPass)
		mu.Unlock()
		assert.NotEmpty(t, resp.VerificationToken)
	})

	t.Run("pins target IP on HTTP proxy and blocks socks5h private target", func(t *testing.T) {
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
		var reqLine, hostHdr string
		done := make(chan struct{})
		go func() {
			defer close(done)
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer func() { _ = c.Close() }()
			br := bufio.NewReader(c)
			line, _ := br.ReadString('\n')
			reqLine = strings.TrimSpace(line)
			for {
				l, err := br.ReadString('\n')
				if err != nil || l == "\r\n" || l == "\n" {
					break
				}
				if strings.HasPrefix(strings.ToLower(l), "host:") {
					hostHdr = strings.TrimSpace(l[5:])
				}
			}
			_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"))
		}()
		res := TestDirectProxy(context.Background(), "http://localhost:8080/ip", &models.ProxyProfile{URL: "http://" + ln.Addr().String()}, "")
		<-done
		require.True(t, res.Success, res.Message)
		assert.Equal(t, "GET http://93.184.216.34:8080/ip HTTP/1.1", reqLine)
		assert.Equal(t, "localhost:8080", hostHdr)
		assert.Contains(t, TestDirectProxy(context.Background(), "http://127.0.0.1:8080/internal", &models.ProxyProfile{URL: "socks5h://127.0.0.1:1080"}, "").Message, "SSRF blocked")
	})

	t.Run("token store and hash failure do not invent token", func(t *testing.T) {
		t.Cleanup(ssrf.SetLookupIPForTest(func(string) ([]net.IP, error) { return []net.IP{net.ParseIP("8.8.8.8")}, nil }))
		target := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
		defer target.Close()
		proxy := startTestForwardProxy(t)
		defer proxy.Close()
		cfg := config.DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: proxy.URL}}}
		tokens := &unavailableVerificationTokenStore{}
		r := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(newTestDeps(cfg, func(d *core.APIDeps) { d.TokenStore = tokens }))))
		payload := contracts.ProxyTestRequest{Mode: "direct", TargetURL: target.URL, Proxy: models.ProxyConfig{Enabled: true}}
		w := performJSONRequest(r, http.MethodPost, "/proxy/test", bytes.NewReader(mustJSON(t, payload)))
		var res contracts.ProxyTestResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
		require.True(t, res.Success)
		require.Empty(t, res.VerificationToken)
		require.Zero(t, res.TokenExpiresAt)
		require.Equal(t, 1, tokens.calls)
		expected, err := core.HashProxyConfig(payload.Proxy)
		require.NoError(t, err)
		require.Equal(t, expected, tokens.hash)

		origHash := hashProxyConfig
		t.Cleanup(func() { hashProxyConfig = origHash })
		hashProxyConfig = func(any) (string, error) { return "", errors.New("synthetic hash failure") }
		tokens2 := &unavailableVerificationTokenStore{}
		r2 := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(newTestDeps(cfg, func(d *core.APIDeps) { d.TokenStore = tokens2 }))))
		w2 := performJSONRequest(r2, http.MethodPost, "/proxy/test", bytes.NewReader(mustJSON(t, payload)))
		require.NoError(t, json.Unmarshal(w2.Body.Bytes(), &res))
		require.True(t, res.Success)
		require.Empty(t, res.VerificationToken)
		require.Zero(t, tokens2.calls)
	})

	t.Run("private LAN proxy opt-in", func(t *testing.T) {
		localProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("proxied-ok")) }))
		defer localProxy.Close()
		t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
			if ip := net.ParseIP(host); ip != nil {
				return []net.IP{ip}, nil
			}
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		}))
		p := &models.ProxyProfile{URL: localProxy.URL}
		for _, cidr := range []string{"", "192.168.1.0/24"} {
			t.Setenv(proxyTrustedCIDRsEnv, cidr)
			res := TestDirectProxy(context.Background(), "http://localhost:8080/ip", p, "")
			require.False(t, res.Success)
			assert.Contains(t, res.Message, "SSRF blocked")
			assert.Contains(t, res.Message, proxyTrustedCIDRsEnv)
		}
		t.Setenv(proxyTrustedCIDRsEnv, "bad-cidr, 127.0.0.1")
		require.True(t, TestDirectProxy(context.Background(), "http://localhost:8080/ip", p, "").Success)

		t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.0/8")
		deps := newTestDeps(config.DefaultConfig(nil, nil), func(d *core.APIDeps) {
			d.TokenStore = core.NewTokenStore()
			t.Cleanup(func() { core.CloseTokenStore(d.TokenStore) })
		})
		r := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))
		pc := models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: localProxy.URL}}}
		w := performJSONRequest(r, http.MethodPost, "/proxy/test", bytes.NewReader(mustJSON(t, contracts.ProxyTestRequest{Mode: "direct", TargetURL: "http://localhost:8080/ip", Proxy: pc})))
		require.Equal(t, 200, w.Code)
		var resp contracts.ProxyTestResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.True(t, resp.Success, resp.Message)
		assert.NotEmpty(t, resp.VerificationToken)
		assert.Equal(t, http.StatusForbidden, performJSONRequest(r, http.MethodPost, "/proxy/test", bytes.NewReader(mustJSON(t, contracts.ProxyTestRequest{Mode: "direct", TargetURL: "http://127.0.0.1:8080/internal", Proxy: pc}))).Code)
		assert.Contains(t, TestDirectProxy(context.Background(), "http://127.0.0.1:8080/internal", &models.ProxyProfile{URL: "socks5://127.0.0.1:1080"}, "").Message, "SSRF blocked")
	})
}
