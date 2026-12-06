package system

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
)

func TestPreserveRedactedSecrets_CookiesAndProxyURLs(t *testing.T) {
	t.Run("restores redacted scraper cookies while keeping updated cookies", func(t *testing.T) {
		oldCfg := config.DefaultConfig(nil, nil)
		oldCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javlibrary": {
				Cookies: map[string]string{
					"cf_clearance": "real-clearance",
					"session":      "real-session",
				},
			},
		}

		newCfg := oldCfg.Redact()
		newCfg.Scrapers.Overrides["javlibrary"].Cookies["session"] = "new-session"
		newCfg.Scrapers.Overrides["javlibrary"].Cookies["added"] = models.RedactedValue

		preserveRedactedSecrets(oldCfg, newCfg)

		got := newCfg.Scrapers.Overrides["javlibrary"].Cookies
		assert.Equal(t, "real-clearance", got["cf_clearance"])
		assert.Equal(t, "new-session", got["session"])
		assert.Equal(t, models.RedactedValue, got["added"])
	})

	t.Run("restores redacted proxy URL credentials across encoded, decoded, and bare forms without clobbering changes", func(t *testing.T) {
		oldProfiles := map[string]models.ProxyProfile{
			"encoded": {URL: "http://alice:secret@proxy.example.com:8080"},
			"decoded": {URL: "http://bob:pass@proxy2.example.com:8080"},
			"bare":    {URL: "user:pass@proxy3.example.com:8080"},
			"changed": {URL: "http://carol:old@proxy4.example.com:8080"},
			"empty":   {URL: ""},
			"invalid": {URL: "http://dave:pw@proxy5.example.com:8080"},
		}
		newProfiles := map[string]models.ProxyProfile{
			"encoded": {URL: oldProfiles["encoded"].Redact().URL},
			"decoded": {URL: "http://" + models.RedactedValue + ":" + models.RedactedValue + "@proxy2.example.com:8080"},
			"bare":    {URL: models.RedactedValue},
			"changed": {URL: "http://carol:newpass@proxy4.example.com:8080"},
			"empty":   {URL: ""},
			"invalid": {URL: "://bad-url"},
		}

		preserveRedactedProxyProfiles(oldProfiles, newProfiles)

		assert.Equal(t, "http://alice:secret@proxy.example.com:8080", newProfiles["encoded"].URL)
		assert.Equal(t, "http://bob:pass@proxy2.example.com:8080", newProfiles["decoded"].URL)
		assert.Equal(t, "user:pass@proxy3.example.com:8080", newProfiles["bare"].URL)
		assert.Equal(t, "http://carol:newpass@proxy4.example.com:8080", newProfiles["changed"].URL)
		assert.Equal(t, "", newProfiles["empty"].URL)
		assert.Equal(t, "://bad-url", newProfiles["invalid"].URL)
	})
}

func TestValidateProxySaveConfig_DisablingDoesNotRequireToken(t *testing.T) {
	oldCfg := config.DefaultConfig(nil, nil)
	oldCfg.Scrapers.Proxy = models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "main",
		Profiles: map[string]models.ProxyProfile{
			"main": {URL: "http://proxy.example.com:8080"},
		},
	}
	oldCfg.Scrapers.FlareSolverr = models.FlareSolverrConfig{
		Enabled: true,
		URL:     "http://127.0.0.1:8191/v1",
		Timeout: 30,
	}

	deps := newTestDeps(oldCfg)
	deps.TokenStore = core.NewTokenStore()
	t.Cleanup(func() { core.CloseTokenStore(deps.TokenStore) })

	next := oldCfg.Clone()
	next.Scrapers.Proxy.Enabled = false
	next.Scrapers.FlareSolverr.Enabled = false

	require.NoError(t, validateProxySaveConfig(deps, next, nil))
}

func TestDirectProxy_SOCKS5ProxyHostSSRFBlocked(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()

	var accepted atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = conn.Close()
		}
	}()

	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}))

	t.Setenv(proxyTrustedCIDRsEnv, "")
	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}))

	res := TestDirectProxy(context.Background(), "http://localhost/ip", &models.ProxyProfile{
		URL: "socks5://" + ln.Addr().String(),
	}, "")
	require.False(t, res.Success)
	assert.Contains(t, res.Message, "SSRF blocked")
	assert.Equal(t, int32(0), accepted.Load())
}

func TestTranslationEndpoints_ResolveRedactedAPIKeys(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")

	var gotAuthHeader string
	var gotAnthropicHeader string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuthHeader = r.Header.Get("Authorization")
		gotAnthropicHeader = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models", "/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o-mini"}]}`))
		case "/v2/usage":
			_, _ = w.Write([]byte(`{"character_count":100,"character_limit":500000}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	cfg := config.DefaultConfig(nil, nil)
	cfg.Metadata.Translation.OpenAI.APIKey = "real-openai-key"
	cfg.Metadata.Translation.OpenAICompatible.APIKey = "real-compat-key"
	cfg.Metadata.Translation.Anthropic.APIKey = "real-anthropic-key"
	cfg.Metadata.Translation.DeepL.APIKey = "real-deepl-key"

	deps := newTestDeps(cfg)
	router := gin.New()
	router.POST("/translation/models", getTranslationModels(deps))
	router.POST("/translation/deepl/usage", getDeepLUsage(deps))

	t.Run("openai models resolves redacted key", func(t *testing.T) {
		body, _ := json.Marshal(contracts.TranslationModelsRequest{
			Provider: "openai",
			BaseURL:  upstream.URL,
			APIKey:   models.RedactedValue,
		})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/translation/models", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "Bearer real-openai-key", gotAuthHeader)
	})

	t.Run("openai-compatible models resolves redacted key", func(t *testing.T) {
		body, _ := json.Marshal(contracts.TranslationModelsRequest{
			Provider: "openai-compatible",
			BaseURL:  upstream.URL,
			APIKey:   models.RedactedValue,
		})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/translation/models", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "Bearer real-compat-key", gotAuthHeader)
	})

	t.Run("anthropic models resolves redacted key", func(t *testing.T) {
		body, _ := json.Marshal(contracts.TranslationModelsRequest{
			Provider: "anthropic",
			BaseURL:  upstream.URL,
			APIKey:   models.RedactedValue,
		})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/translation/models", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "real-anthropic-key", gotAnthropicHeader)
	})

	t.Run("deepl usage resolves redacted key", func(t *testing.T) {
		body, _ := json.Marshal(DeepLUsageRequest{
			Mode:    "free",
			BaseURL: upstream.URL,
			APIKey:  models.RedactedValue,
		})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/translation/deepl/usage", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "DeepL-Auth-Key real-deepl-key", gotAuthHeader)
	})

	t.Run("resolveTranslationAPIKey handles nil deps, uninitialized config, and unknown provider", func(t *testing.T) {
		assert.Equal(t, "", resolveTranslationAPIKey(nil, "openai", models.RedactedValue))
		assert.Equal(t, "", resolveTranslationAPIKey(&core.APIDeps{CoreDeps: &commandutil.CoreDeps{}}, "openai", models.RedactedValue))
		assert.Equal(t, "", resolveTranslationAPIKey(deps, "unknown", models.RedactedValue))
		assert.Equal(t, "plain-key", resolveTranslationAPIKey(deps, "openai", " plain-key "))
	})
}

func TestProxyTestEndpoint_RestoresRedactedEmbeddedURLCredentials(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()

	var mu sync.Mutex
	var gotUser, gotPass string
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				hdr := make([]byte, 2)
				if _, err := io.ReadFull(c, hdr); err != nil {
					return
				}
				methods := make([]byte, hdr[1])
				if _, err := io.ReadFull(c, methods); err != nil {
					return
				}
				if _, err := c.Write([]byte{0x05, 0x02}); err != nil {
					return
				}
				authHdr := make([]byte, 2)
				if _, err := io.ReadFull(c, authHdr); err != nil {
					return
				}
				u := make([]byte, authHdr[1])
				if _, err := io.ReadFull(c, u); err != nil {
					return
				}
				pLen := make([]byte, 1)
				if _, err := io.ReadFull(c, pLen); err != nil {
					return
				}
				p := make([]byte, pLen[0])
				if _, err := io.ReadFull(c, p); err != nil {
					return
				}
				mu.Lock()
				gotUser, gotPass = string(u), string(p)
				mu.Unlock()
				if _, err := c.Write([]byte{0x01, 0x00}); err != nil {
					return
				}
				reqHdr := make([]byte, 4)
				if _, err := io.ReadFull(c, reqHdr); err != nil {
					return
				}
				switch reqHdr[3] {
				case 0x01:
					if _, err := io.CopyN(io.Discard, c, 4); err != nil {
						return
					}
				case 0x03:
					l := make([]byte, 1)
					if _, err := io.ReadFull(c, l); err != nil {
						return
					}
					if _, err := io.CopyN(io.Discard, c, int64(l[0])); err != nil {
						return
					}
				default:
					return
				}
				if _, err := io.CopyN(io.Discard, c, 2); err != nil {
					return
				}
				if _, err := c.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0}); err != nil {
					return
				}
				if _, err := http.ReadRequest(bufio.NewReader(c)); err != nil {
					return
				}
				_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"))
			}(conn)
		}
	}()

	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}))

	proxyURLWithCreds := "socks5://alice:secret@" + ln.Addr().String()
	cfg := config.DefaultConfig(nil, nil)
	cfg.Scrapers.Proxy = models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "main",
		Profiles: map[string]models.ProxyProfile{
			"main": {URL: proxyURLWithCreds},
		},
	}

	deps := newTestDeps(cfg, func(d *core.APIDeps) {
		d.TokenStore = core.NewTokenStore()
		t.Cleanup(func() { core.CloseTokenStore(d.TokenStore) })
	})
	router := gin.New()
	router.POST("/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

	redactedProxy := cfg.Scrapers.Proxy.Redact()
	reqBody, err := json.Marshal(contracts.ProxyTestRequest{
		Mode:      "direct",
		TargetURL: "http://localhost/ip",
		Proxy:     redactedProxy,
	})
	require.NoError(t, err)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/proxy/test", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp contracts.ProxyTestResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.True(t, resp.Success, resp.Message)
	mu.Lock()
	assert.Equal(t, "alice", gotUser)
	assert.Equal(t, "secret", gotPass)
	mu.Unlock()
	assert.NotEmpty(t, resp.VerificationToken)
}
