package system

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraper"
	_ "github.com/javinizer/javinizer-go/internal/scraper/aventertainment"
	_ "github.com/javinizer/javinizer-go/internal/scraper/caribbeancom"
	_ "github.com/javinizer/javinizer-go/internal/scraper/dlgetchu"
	_ "github.com/javinizer/javinizer-go/internal/scraper/dmm"
	_ "github.com/javinizer/javinizer-go/internal/scraper/fc2"
	_ "github.com/javinizer/javinizer-go/internal/scraper/jav321"
	_ "github.com/javinizer/javinizer-go/internal/scraper/javbus"
	_ "github.com/javinizer/javinizer-go/internal/scraper/javdb"
	_ "github.com/javinizer/javinizer-go/internal/scraper/javlibrary"
	_ "github.com/javinizer/javinizer-go/internal/scraper/libredmm"
	_ "github.com/javinizer/javinizer-go/internal/scraper/mgstage"
	_ "github.com/javinizer/javinizer-go/internal/scraper/r18dev"
	_ "github.com/javinizer/javinizer-go/internal/scraper/tokyohot"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/javinizer/javinizer-go/internal/testutil/ssrffixture"
	"github.com/javinizer/javinizer-go/internal/version"
)

var baseTestRegistry *scraperutil.ScraperRegistry

func init() {
	baseTestRegistry = scraperutil.NewScraperRegistry()
	scraper.RegisterAll(baseTestRegistry)
}

// newTestRegistry creates a registry with scraper registrations from RegisterAll
// and optional instances. Use this for tests that need scraper metadata (options, display titles).
func newTestRegistry(instances ...models.Scraper) *scraperutil.ScraperRegistry {
	reg := scraperutil.NewScraperRegistry()
	for name, r := range baseTestRegistry.GetAll() {
		reg.Register(r)
		_ = name
	}
	for _, scraper := range instances {
		reg.RegisterInstance(scraper)
	}
	return reg
}

func startTestForwardProxy(t *testing.T) *httptest.Server {
	t.Helper()

	client := &http.Client{}
	return ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetURL := r.RequestURI
		if !strings.HasPrefix(targetURL, "http://") && !strings.HasPrefix(targetURL, "https://") {
			targetURL = r.URL.String()
		}
		if parsed, parseErr := url.Parse(targetURL); parseErr == nil && parsed.Port() != "" {
			switch parsed.Hostname() {
			case "8.8.8.8", "93.184.216.34":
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
		defer func() {
			_ = resp.Body.Close()
		}()

		for k, vals := range resp.Header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
}

func TestTestProxy(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	})
	t.Cleanup(cleanup)

	t.Run("direct proxy success", func(t *testing.T) {
		target := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}))
		defer target.Close()

		proxy := startTestForwardProxy(t)
		defer proxy.Close()

		cfg := config.DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy.Enabled = true
		cfg.Scrapers.Proxy.DefaultProfile = "main"
		cfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{
			"main": {URL: proxy.URL},
		}

		deps := newTestDeps(cfg)

		router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

		reqBody := contracts.ProxyTestRequest{
			Mode:      "direct",
			TargetURL: target.URL,
			Proxy: models.ProxyConfig{
				Enabled: true,
			},
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/proxy/test", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		var resp contracts.ProxyTestResponse
		err = json.Unmarshal(w.Body.Bytes(), &resp)
		require.NoError(t, err)
		assert.True(t, resp.Success)
		assert.Equal(t, "direct", resp.Mode)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Contains(t, resp.Message, "succeeded")
	})

	t.Run("flaresolverr success", func(t *testing.T) {
		fs := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"<html>ok</html>","cookies":[{"name":"cf_clearance","value":"abc"}],"userAgent":"ua"}}`))
		}))
		defer fs.Close()

		deps := newTestDeps(config.DefaultConfig(nil, nil))

		router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

		reqBody := contracts.ProxyTestRequest{
			Mode:      "flaresolverr",
			TargetURL: "https://javdb.com",
			Proxy:     models.ProxyConfig{},
			FlareSolverr: models.FlareSolverrConfig{
				Enabled: true,
				URL:     fs.URL,
			},
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/proxy/test", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		var resp contracts.ProxyTestResponse
		err = json.Unmarshal(w.Body.Bytes(), &resp)
		require.NoError(t, err)
		assert.True(t, resp.Success)
		assert.Equal(t, "flaresolverr", resp.Mode)
		assert.Equal(t, fs.URL, resp.FlareSolverrURL)
	})

	t.Run("invalid mode", func(t *testing.T) {
		deps := newTestDeps(config.DefaultConfig(nil, nil))

		router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

		body := []byte(`{"mode":"invalid","proxy":{"enabled":true,"url":"http://proxy.example.com:8080"}}`)
		w := performJSONRequest(router, http.MethodPost, "/proxy/test", bytes.NewBuffer(body))

		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
}

func TestGetTranslationModels(t *testing.T) {
	t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
	t.Run("success openai-compatible models", func(t *testing.T) {
		upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/models", r.URL.Path)
			assert.Equal(t, "Bearer test-key", r.Header.Get("Authorization"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o-mini"},{"id":"gpt-4.1"},{"id":"gpt-4o-mini"}]}`))
		}))
		defer upstream.Close()

		deps := newTestDeps(config.DefaultConfig(nil, nil))

		router := newTestRouter(http.MethodPost, "/translation/models", getTranslationModels(deps))

		reqBody := contracts.TranslationModelsRequest{
			Provider: "openai",
			BaseURL:  upstream.URL,
			APIKey:   "test-key",
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/translation/models", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		var resp contracts.TranslationModelsResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, []string{"gpt-4.1", "gpt-4o-mini"}, resp.Models)
	})

	t.Run("success openai-compatible provider", func(t *testing.T) {
		upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/models", r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"llama-3"},{"id":"mistral"}]}`))
		}))
		defer upstream.Close()

		deps := newTestDeps(config.DefaultConfig(nil, nil))

		router := newTestRouter(http.MethodPost, "/translation/models", getTranslationModels(deps))

		reqBody := contracts.TranslationModelsRequest{
			Provider: "openai-compatible",
			BaseURL:  upstream.URL,
			APIKey:   "optional-key",
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/translation/models", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		var resp contracts.TranslationModelsResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, []string{"llama-3", "mistral"}, resp.Models)
	})

	t.Run("openai-compatible without api key", func(t *testing.T) {
		upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/models", r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"ollama-model"}]}`))
		}))
		defer upstream.Close()

		deps := newTestDeps(config.DefaultConfig(nil, nil))

		router := newTestRouter(http.MethodPost, "/translation/models", getTranslationModels(deps))

		reqBody := contracts.TranslationModelsRequest{
			Provider: "openai-compatible",
			BaseURL:  upstream.URL,
			APIKey:   "",
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/translation/models", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		var resp contracts.TranslationModelsResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, []string{"ollama-model"}, resp.Models)
	})

	t.Run("success anthropic models", func(t *testing.T) {
		upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/v1/models", r.URL.Path)
			assert.Equal(t, "test-anthropic-key", r.Header.Get("x-api-key"))
			assert.Equal(t, "2023-06-01", r.Header.Get("anthropic-version"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-3-5-sonnet"},{"id":"claude-3-opus"},{"id":"claude-3-5-sonnet"}]}`))
		}))
		defer upstream.Close()

		deps := newTestDeps(config.DefaultConfig(nil, nil))

		router := newTestRouter(http.MethodPost, "/translation/models", getTranslationModels(deps))

		reqBody := contracts.TranslationModelsRequest{
			Provider: "anthropic",
			BaseURL:  upstream.URL,
			APIKey:   "test-anthropic-key",
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/translation/models", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		var resp contracts.TranslationModelsResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, []string{"claude-3-5-sonnet", "claude-3-opus"}, resp.Models)
	})

	t.Run("invalid provider", func(t *testing.T) {
		deps := newTestDeps(config.DefaultConfig(nil, nil))

		router := newTestRouter(http.MethodPost, "/translation/models", getTranslationModels(deps))

		body := []byte(`{"provider":"deepl","base_url":"https://example.com","api_key":"k"}`)
		req := httptest.NewRequest(http.MethodPost, "/translation/models", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("missing api key for openai", func(t *testing.T) {
		deps := newTestDeps(config.DefaultConfig(nil, nil))

		router := newTestRouter(http.MethodPost, "/translation/models", getTranslationModels(deps))

		body := []byte(`{"provider":"openai","base_url":"https://api.openai.com/v1"}`)
		w := performJSONRequest(router, http.MethodPost, "/translation/models", bytes.NewBuffer(body))
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
}

func TestGetDeepLUsage(t *testing.T) {
	t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
	t.Run("success free mode", func(t *testing.T) {
		upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/v2/usage", r.URL.Path)
			assert.Equal(t, "DeepL-Auth-Key test-free-key", r.Header.Get("Authorization"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"character_count":180118,"character_limit":1250000}`))
		}))
		defer upstream.Close()

		deps := newTestDeps(config.DefaultConfig(nil, nil))

		router := newTestRouter(http.MethodPost, "/translation/deepl/usage", getDeepLUsage(deps))

		reqBody := DeepLUsageRequest{
			Mode:    "free",
			BaseURL: upstream.URL,
			APIKey:  "test-free-key",
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/translation/deepl/usage", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		var resp DeepLUsageResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, int64(180118), resp.CharacterCount)
		assert.Equal(t, int64(1250000), resp.CharacterLimit)
	})

	t.Run("success pro mode with billing period", func(t *testing.T) {
		upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "DeepL-Auth-Key test-pro-key", r.Header.Get("Authorization"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"character_count": 5947223,
				"character_limit": 1000000000000,
				"start_time": "2025-05-13T09:18:42Z",
				"end_time": "2025-06-13T09:18:42Z",
				"api_key_character_count": 636,
				"api_key_character_limit": 1000000000000
			}`))
		}))
		defer upstream.Close()

		deps := newTestDeps(config.DefaultConfig(nil, nil))

		router := newTestRouter(http.MethodPost, "/translation/deepl/usage", getDeepLUsage(deps))

		reqBody := DeepLUsageRequest{
			Mode:    "pro",
			BaseURL: upstream.URL,
			APIKey:  "test-pro-key",
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/translation/deepl/usage", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		var resp DeepLUsageResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, int64(5947223), resp.CharacterCount)
		assert.Equal(t, "2025-05-13T09:18:42Z", resp.StartTime)
		assert.Equal(t, "2025-06-13T09:18:42Z", resp.EndTime)
		assert.Equal(t, int64(636), resp.APIKeyCount)
	})

	t.Run("missing api key", func(t *testing.T) {
		deps := newTestDeps(config.DefaultConfig(nil, nil))

		router := newTestRouter(http.MethodPost, "/translation/deepl/usage", getDeepLUsage(deps))

		body := []byte(`{"mode":"free","api_key":""}`)
		req := httptest.NewRequest(http.MethodPost, "/translation/deepl/usage", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("invalid mode", func(t *testing.T) {
		deps := newTestDeps(config.DefaultConfig(nil, nil))

		router := newTestRouter(http.MethodPost, "/translation/deepl/usage", getDeepLUsage(deps))

		body := []byte(`{"mode":"invalid","api_key":"key"}`)
		req := httptest.NewRequest(http.MethodPost, "/translation/deepl/usage", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("upstream error", func(t *testing.T) {
		upstream := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Invalid auth key"}`))
		}))
		defer upstream.Close()

		deps := newTestDeps(config.DefaultConfig(nil, nil))

		router := newTestRouter(http.MethodPost, "/translation/deepl/usage", getDeepLUsage(deps))

		reqBody := DeepLUsageRequest{
			Mode:    "free",
			BaseURL: upstream.URL,
			APIKey:  "bad-key",
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		w := performJSONRequest(router, http.MethodPost, "/translation/deepl/usage", bytes.NewBuffer(body))
		assert.Equal(t, http.StatusBadGateway, w.Code)
	})
}

func TestUpdateConfig_ConcurrentAccess(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)

	tempConfigFile := t.TempDir() + "/config.yaml"

	// Create minimal dependencies for testing
	coreDeps := createTestDeps(t, cfg, tempConfigFile)
	deps := systemDepsFromCore(coreDeps)

	router := newTestRouter(http.MethodPut, "/config", updateConfig(testkit.GetTestRuntime(deps)))

	// Launch multiple concurrent requests
	done := make(chan bool, 5)
	for i := 0; i < 5; i++ {
		go func(port int) {
			defer func() { done <- true }()

			newConfig := config.DefaultConfig(nil, nil)
			newConfig.Server.Host = "0.0.0.0"
			newConfig.Server.Port = 8080 + port

			body, err := json.Marshal(newConfig)
			require.NoError(t, err)

			w := performJSONRequest(router, "PUT", "/config", bytes.NewBuffer(body))

			// All requests should succeed or return valid errors
			assert.True(t, w.Code == 200 || w.Code == 400 || w.Code == 500)
		}(i)
	}

	// Wait for all goroutines to complete
	for i := 0; i < 5; i++ {
		<-done
	}
}

// TestUpdateConfig_InvalidConfig tests config update with invalid data
func TestUpdateConfig_InvalidConfig(t *testing.T) {
	tempConfigFile := t.TempDir() + "/config.yaml"

	initialConfig := config.DefaultConfig(nil, nil)
	coreDeps := createTestDeps(t, initialConfig, tempConfigFile)
	deps := systemDepsFromCore(coreDeps)

	router := newTestRouter(http.MethodPut, "/config", updateConfig(testkit.GetTestRuntime(deps)))

	tests := []struct {
		name          string
		requestBody   string
		expectedCode  int
		errorContains string
	}{
		{
			name:          "malformed JSON",
			requestBody:   "{invalid-json",
			expectedCode:  400,
			errorContains: "Invalid configuration format",
		},
		{
			name:         "empty JSON object",
			requestBody:  "{}",
			expectedCode: 400, // Missing required settings after strict save validation
		},
		{
			name: "translation enabled but deepl key missing",
			requestBody: func() string {
				cfg := config.DefaultConfig(nil, nil)
				cfg.Metadata.Translation.Enabled = true
				cfg.Metadata.Translation.Provider = "deepl"
				cfg.Metadata.Translation.DeepL.APIKey = ""

				payload, err := json.Marshal(cfg)
				require.NoError(t, err)
				return string(payload)
			}(),
			expectedCode:  400,
			errorContains: "metadata.translation.deepl.api_key is required when provider=deepl",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := performJSONRequest(router, "PUT", "/config", bytes.NewBufferString(tt.requestBody))

			assert.Equal(t, tt.expectedCode, w.Code)
			if tt.errorContains != "" {
				assert.Contains(t, w.Body.String(), tt.errorContains)
			}
		})
	}
}

// TestGetAvailableScrapers_NoScrapers tests when no scrapers are registered
func TestGetAvailableScrapers_NoScrapers(t *testing.T) {
	registry := newTestRegistry()

	deps := newTestDeps(config.DefaultConfig(nil, nil), withRegistry(registry))

	router := newTestRouter(http.MethodGet, "/scrapers", getAvailableScrapers(testkit.GetTestRuntime(deps)))

	w := performRequest(router, "GET", "/scrapers", nil)

	assert.Equal(t, 200, w.Code)

	var response contracts.AvailableScrapersResponse
	err := json.Unmarshal(w.Body.Bytes(), &response)
	require.NoError(t, err)

	assert.Empty(t, response.Scrapers)
}

// TestConfigReloadRaceConditions tests that config reload doesn't cause race conditions
func TestConfigReloadRaceConditions(t *testing.T) {
	tempConfigFile := t.TempDir() + "/config.yaml"

	initialConfig := config.DefaultConfig(nil, nil)
	coreDeps := createTestDeps(t, initialConfig, tempConfigFile)
	deps := systemDepsFromCore(coreDeps)

	router := gin.New()
	router.PUT("/config", updateConfig(testkit.GetTestRuntime(deps)))
	router.GET("/config", getConfig(deps))

	// Launch concurrent reads and writes
	done := make(chan bool, 20)

	// 10 readers
	for i := 0; i < 10; i++ {
		go func() {
			defer func() { done <- true }()

			req := httptest.NewRequest("GET", "/config", nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			// Should always succeed
			assert.Equal(t, 200, w.Code)
		}()
	}

	// 10 writers
	for i := 0; i < 10; i++ {
		go func(port int) {
			defer func() { done <- true }()

			newConfig := config.DefaultConfig(nil, nil)
			newConfig.Server.Port = 8080 + port

			body, err := json.Marshal(newConfig)
			require.NoError(t, err)

			w := performJSONRequest(router, "PUT", "/config", bytes.NewBuffer(body))

			// Should succeed or fail gracefully (not panic)
			assert.True(t, w.Code == 200 || w.Code == 400 || w.Code == 500)
		}(i)
	}

	// Wait for all goroutines to complete
	for i := 0; i < 20; i++ {
		<-done
	}
}

// TestHealthCheck_MultipleCalls tests that health check is idempotent
func TestHealthCheck_MultipleCalls(t *testing.T) {
	registry := newTestRegistry()
	registry.RegisterInstance(testkit.NewMockScraperWithResults("r18dev", true, nil, nil))

	deps := newTestDeps(config.DefaultConfig(nil, nil), withRegistry(registry))

	router := newTestRouter(http.MethodGet, "/health", healthCheck(deps))

	for i := 0; i < 10; i++ {
		w := performRequest(router, "GET", "/health", nil)

		assert.Equal(t, 200, w.Code)

		var response contracts.HealthResponse
		err := json.Unmarshal(w.Body.Bytes(), &response)
		require.NoError(t, err)

		assert.Equal(t, "ok", response.Status)
		assert.Contains(t, response.Scrapers, "r18dev")
		assert.Equal(t, version.Short(), response.Version)
		assert.Equal(t, version.Commit, response.Commit)
		assert.Equal(t, version.BuildDate, response.BuildDate)
	}
}

func TestTestProxy_AdditionalBranches(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	})
	t.Cleanup(cleanup)

	t.Run("invalid request body", func(t *testing.T) {
		testCfg := config.DefaultConfig(nil, nil)
		deps := newTestDeps(testCfg)

		router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

		req := httptest.NewRequest(http.MethodPost, "/proxy/test", bytes.NewBufferString(`{"mode":`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "Invalid proxy test request")
	})

	t.Run("invalid target url", func(t *testing.T) {
		testCfg := config.DefaultConfig(nil, nil)
		deps := newTestDeps(testCfg)

		router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

		req := httptest.NewRequest(http.MethodPost, "/proxy/test", bytes.NewBufferString(`{"mode":"direct","target_url":"ftp://example.com"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "target_url must be a valid http(s) URL")
	})

	t.Run("direct proxy requires configuration", func(t *testing.T) {
		testCfg := config.DefaultConfig(nil, nil)
		deps := newTestDeps(testCfg)

		router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

		req := httptest.NewRequest(http.MethodPost, "/proxy/test", bytes.NewBufferString(`{"mode":"direct","target_url":"https://example.com","proxy":{"enabled":false}}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "proxy.enabled=true and proxy profile with url are required for direct proxy test")
	})

	t.Run("direct proxy propagates non-success status", func(t *testing.T) {
		target := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "blocked", http.StatusBadGateway)
		}))
		defer target.Close()

		proxy := startTestForwardProxy(t)
		defer proxy.Close()

		cfg := config.DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy.Enabled = true
		cfg.Scrapers.Proxy.DefaultProfile = "main"
		cfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{
			"main": {URL: proxy.URL},
		}

		testCfg := cfg
		deps := newTestDeps(testCfg)

		router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

		body, err := json.Marshal(contracts.ProxyTestRequest{
			Mode:      "direct",
			TargetURL: target.URL,
			Proxy: models.ProxyConfig{
				Enabled: true,
			},
		})
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/proxy/test", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)

		var response contracts.ProxyTestResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		assert.False(t, response.Success)
		assert.Equal(t, http.StatusBadGateway, response.StatusCode)
		assert.Contains(t, response.Message, "returned status 502")
	})

	t.Run("flaresolverr requires configuration", func(t *testing.T) {
		testCfg := config.DefaultConfig(nil, nil)
		deps := newTestDeps(testCfg)

		router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

		req := httptest.NewRequest(http.MethodPost, "/proxy/test", bytes.NewBufferString(`{"mode":"flaresolverr","target_url":"https://example.com","flaresolverr":{"enabled":false}}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "flaresolverr.enabled=true and flaresolverr.url are required")
	})

	t.Run("flaresolverr client creation failure", func(t *testing.T) {
		testCfg := config.DefaultConfig(nil, nil)
		deps := newTestDeps(testCfg)

		router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

		reqBody := `{"mode":"flaresolverr","target_url":"https://example.com","flaresolverr":{"enabled":true,"url":"","timeout":30}}`
		req := httptest.NewRequest(http.MethodPost, "/proxy/test", bytes.NewBufferString(reqBody))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "flaresolverr.enabled=true and flaresolverr.url are required")
	})

	t.Run("direct proxy client creation failure returns structured response", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy.Enabled = true
		cfg.Scrapers.Proxy.DefaultProfile = "main"
		cfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{
			"main": {URL: "http://[::1"}, // Invalid URL to cause client creation failure
		}

		testCfg := cfg
		deps := newTestDeps(testCfg)

		router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

		reqBody := contracts.ProxyTestRequest{
			Mode:      "direct",
			TargetURL: "https://example.com",
			Proxy: models.ProxyConfig{
				Enabled: true,
			},
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/proxy/test", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)

		var response contracts.ProxyTestResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		assert.False(t, response.Success)
		assert.Contains(t, response.Message, "failed to create proxy transport")
		assert.GreaterOrEqual(t, response.DurationMS, int64(0))
	})

	t.Run("direct proxy request failure returns structured response", func(t *testing.T) {
		closedProxy := ssrffixture.NewServer(t, http.NotFoundHandler())
		closedProxy.Close()
		cfg := config.DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy.Enabled = true
		cfg.Scrapers.Proxy.DefaultProfile = "main"
		cfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{
			"main": {URL: closedProxy.URL}, // Owned, closed listener forces connection refusal
		}

		testCfg := cfg
		deps := newTestDeps(testCfg)

		router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

		reqBody := contracts.ProxyTestRequest{
			Mode:      "direct",
			TargetURL: closedProxy.URL,
			Proxy: models.ProxyConfig{
				Enabled: true,
			},
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/proxy/test", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)

		var response contracts.ProxyTestResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		assert.False(t, response.Success)
		assert.Contains(t, response.Message, "direct proxy request failed")
		assert.Contains(t, strings.ToLower(response.Message), "refused")
		assert.Equal(t, closedProxy.URL, response.ProxyURL)
		assert.Equal(t, 0, response.StatusCode)
		assert.GreaterOrEqual(t, response.DurationMS, int64(0))
	})

	t.Run("direct proxy method not allowed adds endpoint guidance", func(t *testing.T) {
		var connects atomic.Int64
		nonProxy := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			connects.Add(1)
			assert.Equal(t, http.MethodConnect, r.Method)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}))
		defer nonProxy.Close()

		cfg := config.DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy.Enabled = true
		cfg.Scrapers.Proxy.DefaultProfile = "main"
		cfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{
			"main": {URL: nonProxy.URL},
		}

		testCfg := cfg
		deps := newTestDeps(testCfg)

		router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

		reqBody := contracts.ProxyTestRequest{
			Mode:      "direct",
			TargetURL: "https" + strings.TrimPrefix(nonProxy.URL, "http"),
			Proxy: models.ProxyConfig{
				Enabled: true,
			},
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/proxy/test", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)

		var response contracts.ProxyTestResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		assert.False(t, response.Success)
		assert.Contains(t, response.Message, "direct proxy request failed")
		assert.Contains(t, response.Message, "not a forward proxy")
		assert.Equal(t, int64(1), connects.Load())
	})

	t.Run("flaresolverr request failure returns structured response", func(t *testing.T) {
		fs := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"error","message":"blocked"}`))
		}))
		defer fs.Close()

		testCfg := config.DefaultConfig(nil, nil)
		deps := newTestDeps(testCfg)

		router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

		reqBody := `{"mode":"flaresolverr","target_url":"https://example.com","flaresolverr":{"enabled":true,"url":"` + fs.URL + `","timeout":5}}`
		w := performJSONRequest(router, http.MethodPost, "/proxy/test", bytes.NewBufferString(reqBody))

		require.Equal(t, http.StatusOK, w.Code)

		var response contracts.ProxyTestResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		assert.False(t, response.Success)
		assert.Contains(t, response.Message, "flaresolverr request failed")
		assert.GreaterOrEqual(t, response.DurationMS, int64(0))
	})
}

func TestIsValidHTTPURL(t *testing.T) {
	assert.True(t, isValidHTTPURL("https://example.com"))
	assert.True(t, isValidHTTPURL("http://localhost:8080/path"))
	assert.False(t, isValidHTTPURL("ftp://example.com"))
	assert.False(t, isValidHTTPURL("https:///missing-host"))
	assert.False(t, isValidHTTPURL("://bad-url"))
}

// Proxy verification token tests
func TestUpdateConfig_ProxyVerification(t *testing.T) {
	t.Run("save without token fails when proxy changed", func(t *testing.T) {
		tempConfigFile := filepath.Join(t.TempDir(), "config.yaml")
		coreDeps := createTestDeps(t, config.DefaultConfig(nil, nil), tempConfigFile)
		deps := systemDepsFromCore(coreDeps)
		// Initialize token store for this test
		deps.TokenStore = core.NewTokenStore()
		t.Cleanup(func() { core.CloseTokenStore(deps.TokenStore) })

		router := newTestRouter(http.MethodPut, "/config", updateConfig(testkit.GetTestRuntime(deps)))

		// Change proxy settings without providing a token
		cfg := *config.DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy.Enabled = true
		cfg.Scrapers.Proxy.DefaultProfile = "test"
		cfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{
			"test": {URL: "http://proxy.example:8080"},
		}

		body, err := json.Marshal(UpdateConfigRequest{Config: cfg})
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPut, "/config", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "proxy settings changed but no test verification token provided")
	})

	t.Run("save with valid token succeeds when proxy changed", func(t *testing.T) {
		tempConfigFile := filepath.Join(t.TempDir(), "config.yaml")
		coreDeps := createTestDeps(t, config.DefaultConfig(nil, nil), tempConfigFile)
		deps := systemDepsFromCore(coreDeps)
		// Initialize token store
		deps.TokenStore = core.NewTokenStore()
		t.Cleanup(func() { core.CloseTokenStore(deps.TokenStore) })

		router := newTestRouter(http.MethodPut, "/config", updateConfig(testkit.GetTestRuntime(deps)))

		// Create new proxy config
		newProxy := models.ProxyConfig{
			Enabled:        true,
			DefaultProfile: "test",
			Profiles: map[string]models.ProxyProfile{
				"test": {URL: "http://proxy.example:8080"},
			},
		}

		// Create a valid token for the new proxy config
		newHash, _ := core.HashProxyConfig(newProxy)
		vt, _, _ := deps.TokenStore.Create("global", newHash)

		// Build the full config with the new proxy settings
		cfg := *config.DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy = newProxy

		reqBody := UpdateConfigRequest{
			Config: cfg,
			ProxyVerificationTokens: map[string]string{
				"global": vt,
			},
		}

		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPut, "/config", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), "Configuration saved and reloaded successfully")
	})

	t.Run("save with invalid token fails", func(t *testing.T) {
		tempConfigFile := filepath.Join(t.TempDir(), "config.yaml")
		coreDeps := createTestDeps(t, config.DefaultConfig(nil, nil), tempConfigFile)
		deps := systemDepsFromCore(coreDeps)
		// Initialize token store
		deps.TokenStore = core.NewTokenStore()
		t.Cleanup(func() { core.CloseTokenStore(deps.TokenStore) })

		router := newTestRouter(http.MethodPut, "/config", updateConfig(testkit.GetTestRuntime(deps)))

		// Change proxy settings with an invalid token
		cfg := *config.DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy.Enabled = true
		cfg.Scrapers.Proxy.DefaultProfile = "test"
		cfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{
			"test": {URL: "http://proxy.example:8080"},
		}

		reqBody := UpdateConfigRequest{
			Config: cfg,
			ProxyVerificationTokens: map[string]string{
				"global": "invalid_token",
			},
		}

		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPut, "/config", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "proxy verification token is invalid or expired")
	})

	t.Run("save without token succeeds when proxy unchanged", func(t *testing.T) {
		tempConfigFile := filepath.Join(t.TempDir(), "config.yaml")
		// Start with proxy already configured
		initialCfg := config.DefaultConfig(nil, nil)
		initialCfg.Scrapers.Proxy.Enabled = true
		initialCfg.Scrapers.Proxy.DefaultProfile = "test"
		initialCfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{
			"test": {URL: "http://proxy.example:8080"},
		}

		coreDeps := createTestDeps(t, initialCfg, tempConfigFile)
		coreDeps.CoreDeps.SetConfig(initialCfg)
		deps := systemDepsFromCore(coreDeps)
		// Initialize token store
		deps.TokenStore = core.NewTokenStore()
		t.Cleanup(func() { core.CloseTokenStore(deps.TokenStore) })

		router := newTestRouter(http.MethodPut, "/config", updateConfig(testkit.GetTestRuntime(deps)))

		// Change only server settings, keep proxy the same
		cfg := *initialCfg
		cfg.Server.Host = "192.168.1.1"

		body, err := json.Marshal(UpdateConfigRequest{Config: cfg})
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPut, "/config", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), "Configuration saved and reloaded successfully")
	})

	t.Run("save with expired token fails", func(t *testing.T) {
		tempConfigFile := filepath.Join(t.TempDir(), "config.yaml")
		coreDeps := createTestDeps(t, config.DefaultConfig(nil, nil), tempConfigFile)
		deps := systemDepsFromCore(coreDeps)
		// Initialize token store
		deps.TokenStore = core.NewTokenStore()
		t.Cleanup(func() { core.CloseTokenStore(deps.TokenStore) })

		router := newTestRouter(http.MethodPut, "/config", updateConfig(testkit.GetTestRuntime(deps)))

		// Create new proxy config
		newProxy := models.ProxyConfig{
			Enabled:        true,
			DefaultProfile: "test",
			Profiles: map[string]models.ProxyProfile{
				"test": {URL: "http://proxy.example:8080"},
			},
		}

		// Create a token with wrong config hash (simulates token for different config)
		wrongHashToken, _, _ := deps.TokenStore.Create("global", "wrong_hash")

		// Build the full config with the new proxy settings
		cfg := *config.DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy = newProxy

		reqBody := UpdateConfigRequest{
			Config: cfg,
			ProxyVerificationTokens: map[string]string{
				"global": wrongHashToken, // Token exists but for different config hash
			},
		}

		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		w := performJSONRequest(router, http.MethodPut, "/config", bytes.NewBuffer(body))

		require.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "proxy verification token is invalid or expired")
	})
}

func TestScraperDisplayTitleAndOptions(t *testing.T) {
	t.Run("returns fallback for unknown scraper", func(t *testing.T) {
		title, options := scraperDisplayTitleAndOptionsFromLister(nil, "nonexistent_scraper", nil, nil)
		assert.Equal(t, "nonexistent_scraper", title)
		assert.NotEmpty(t, options)
	})

	t.Run("returns registered options for known scraper", func(t *testing.T) {
		title, options := scraperDisplayTitleAndOptionsFromLister(nil, "r18dev", nil, nil)
		assert.NotEmpty(t, title)
		assert.NotEmpty(t, options)
	})
}

func TestProxyProfilesEqual(t *testing.T) {
	t.Run("equal maps", func(t *testing.T) {
		a := map[string]models.ProxyProfile{
			"test": {URL: "http://localhost:8080"},
		}
		b := map[string]models.ProxyProfile{
			"test": {URL: "http://localhost:8080"},
		}
		assert.True(t, proxyProfilesEqual(a, b))
	})

	t.Run("different length", func(t *testing.T) {
		a := map[string]models.ProxyProfile{
			"test": {URL: "http://localhost:8080"},
		}
		b := map[string]models.ProxyProfile{}
		assert.False(t, proxyProfilesEqual(a, b))
	})

	t.Run("different values", func(t *testing.T) {
		a := map[string]models.ProxyProfile{
			"test": {URL: "http://localhost:8080"},
		}
		b := map[string]models.ProxyProfile{
			"test": {URL: "http://other:9090"},
		}
		assert.False(t, proxyProfilesEqual(a, b))
	})

	t.Run("missing key", func(t *testing.T) {
		a := map[string]models.ProxyProfile{
			"test": {URL: "http://localhost:8080"},
		}
		b := map[string]models.ProxyProfile{
			"other": {URL: "http://localhost:8080"},
		}
		assert.False(t, proxyProfilesEqual(a, b))
	})
}

func TestPreserveRedactedSecrets(t *testing.T) {
	t.Run("nil configs do nothing", func(t *testing.T) {
		preserveRedactedSecrets(nil, nil)
		preserveRedactedSecrets(nil, &config.Config{})
		preserveRedactedSecrets(&config.Config{}, nil)
	})

	t.Run("redacted DSN preserved", func(t *testing.T) {
		old := config.DefaultConfig(nil, nil)
		old.Database.DSN = "real-dsn-value"
		newCfg := config.DefaultConfig(nil, nil)
		newCfg.Database.DSN = models.RedactedValue
		preserveRedactedSecrets(old, newCfg)
		assert.Equal(t, "real-dsn-value", newCfg.Database.DSN)
	})

	t.Run("redacted scraper APIKey preserved", func(t *testing.T) {
		old := config.DefaultConfig(nil, nil)
		old.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": {APIKey: "real-scraper-key"},
		}
		newCfg := config.DefaultConfig(nil, nil)
		newCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": {APIKey: models.RedactedValue},
		}
		preserveRedactedSecrets(old, newCfg)
		assert.Equal(t, "real-scraper-key", newCfg.Scrapers.Overrides["javstash"].APIKey)
	})

	t.Run("explicit scraper APIKey change preserved", func(t *testing.T) {
		old := config.DefaultConfig(nil, nil)
		old.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": {APIKey: "old-key"},
		}
		newCfg := config.DefaultConfig(nil, nil)
		newCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": {APIKey: "new-key"},
		}
		preserveRedactedSecrets(old, newCfg)
		assert.Equal(t, "new-key", newCfg.Scrapers.Overrides["javstash"].APIKey)
	})

	t.Run("scraper APIKey with nil override skipped", func(t *testing.T) {
		old := config.DefaultConfig(nil, nil)
		old.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": {APIKey: "real-key"},
		}
		newCfg := config.DefaultConfig(nil, nil)
		newCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javstash": nil,
		}
		preserveRedactedSecrets(old, newCfg)
		// Should not panic; nil newSettings is skipped
	})
}

func TestRegisterCoreRoutes(t *testing.T) {
	r := gin.New()

	deps := &core.APIDeps{}

	// Should not panic
	assert.NotPanics(t, func() {
		RegisterCoreRoutes(r, testkit.GetTestRuntime(deps))
	})
}

func createTestDeps(t *testing.T, cfg *config.Config, configFile string) *core.APIDeps {
	deps := testkit.CreateTestDeps(t, cfg, configFile)
	return deps
}

// systemDepsFromCore returns the same *core.APIDeps — all handler tests use the unified type.
func systemDepsFromCore(d *core.APIDeps) *core.APIDeps {
	return d
}

// newTestDeps creates a core.APIDeps for unit tests with the given config.
func newTestDeps(cfg *config.Config, opts ...func(*core.APIDeps)) *core.APIDeps {
	deps := &core.APIDeps{
		CoreDeps: &commandutil.CoreDeps{},
	}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	testkit.SetTestRuntime(deps, rt)
	for _, opt := range opts {
		opt(deps)
	}
	return deps
}

// withRegistry sets the ScraperRegistry on core.APIDeps.
func withRegistry(reg *scraperutil.ScraperRegistry) func(*core.APIDeps) {
	return func(d *core.APIDeps) {
		core.NewAPIRuntime(d).ReplaceReloadable(d.CoreDeps.GetConfig(), reg)
	}
}

func newTestRouter(method, path string, handler gin.HandlerFunc) *gin.Engine {
	router := gin.New()
	router.Handle(method, path, handler)
	return router
}

func performRequest(router http.Handler, method, target string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func performJSONRequest(router http.Handler, method, target string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestPreserveRedactedSecrets_Uncovered(t *testing.T) {
	t.Run("nil old config", func(t *testing.T) {
		newCfg := &config.Config{}
		preserveRedactedSecrets(nil, newCfg)
		// Should not panic
	})

	t.Run("nil new config", func(t *testing.T) {
		oldCfg := &config.Config{}
		preserveRedactedSecrets(oldCfg, nil)
		// Should not panic
	})

	t.Run("DSN preserved", func(t *testing.T) {
		oldCfg := &config.Config{
			Database: config.DatabaseConfig{
				DSN: "file:test.db",
			},
		}
		newCfg := &config.Config{
			Database: config.DatabaseConfig{
				DSN: models.RedactedValue,
			},
		}
		preserveRedactedSecrets(oldCfg, newCfg)
		assert.Equal(t, "file:test.db", newCfg.Database.DSN)
	})

	t.Run("DSN not redacted remains", func(t *testing.T) {
		oldCfg := &config.Config{
			Database: config.DatabaseConfig{
				DSN: "file:old.db",
			},
		}
		newCfg := &config.Config{
			Database: config.DatabaseConfig{
				DSN: "file:new.db",
			},
		}
		preserveRedactedSecrets(oldCfg, newCfg)
		assert.Equal(t, "file:new.db", newCfg.Database.DSN)
	})

	t.Run("OpenAI API key preserved", func(t *testing.T) {
		oldCfg := &config.Config{}
		oldCfg.Metadata.Translation.OpenAI.APIKey = "sk-real-key"
		newCfg := &config.Config{}
		newCfg.Metadata.Translation.OpenAI.APIKey = models.RedactedValue
		preserveRedactedSecrets(oldCfg, newCfg)
		assert.Equal(t, "sk-real-key", newCfg.Metadata.Translation.OpenAI.APIKey)
	})

	t.Run("DeepL API key preserved", func(t *testing.T) {
		oldCfg := &config.Config{}
		oldCfg.Metadata.Translation.DeepL.APIKey = "deepl-real-key"
		newCfg := &config.Config{}
		newCfg.Metadata.Translation.DeepL.APIKey = models.RedactedValue
		preserveRedactedSecrets(oldCfg, newCfg)
		assert.Equal(t, "deepl-real-key", newCfg.Metadata.Translation.DeepL.APIKey)
	})

	t.Run("Google API key preserved", func(t *testing.T) {
		oldCfg := &config.Config{}
		oldCfg.Metadata.Translation.Google.APIKey = "google-real-key"
		newCfg := &config.Config{}
		newCfg.Metadata.Translation.Google.APIKey = models.RedactedValue
		preserveRedactedSecrets(oldCfg, newCfg)
		assert.Equal(t, "google-real-key", newCfg.Metadata.Translation.Google.APIKey)
	})

	t.Run("OpenAI Compatible API key preserved", func(t *testing.T) {
		oldCfg := &config.Config{}
		oldCfg.Metadata.Translation.OpenAICompatible.APIKey = "oai-real-key"
		newCfg := &config.Config{}
		newCfg.Metadata.Translation.OpenAICompatible.APIKey = models.RedactedValue
		preserveRedactedSecrets(oldCfg, newCfg)
		assert.Equal(t, "oai-real-key", newCfg.Metadata.Translation.OpenAICompatible.APIKey)
	})

	t.Run("Anthropic API key preserved", func(t *testing.T) {
		oldCfg := &config.Config{}
		oldCfg.Metadata.Translation.Anthropic.APIKey = "anthropic-real-key"
		newCfg := &config.Config{}
		newCfg.Metadata.Translation.Anthropic.APIKey = models.RedactedValue
		preserveRedactedSecrets(oldCfg, newCfg)
		assert.Equal(t, "anthropic-real-key", newCfg.Metadata.Translation.Anthropic.APIKey)
	})
}

func TestPreserveRedactedProxyProfiles_Uncovered(t *testing.T) {
	t.Run("nil maps", func(t *testing.T) {
		preserveRedactedProxyProfiles(nil, nil)
		// Should not panic
	})

	t.Run("old nil new not nil", func(t *testing.T) {
		new := map[string]models.ProxyProfile{
			"p1": {Username: models.RedactedValue},
		}
		preserveRedactedProxyProfiles(nil, new)
		assert.Equal(t, models.RedactedValue, new["p1"].Username)
	})

	t.Run("redacted username preserved", func(t *testing.T) {
		old := map[string]models.ProxyProfile{
			"p1": {Username: "real-user", Password: "real-pass"},
		}
		new := map[string]models.ProxyProfile{
			"p1": {Username: models.RedactedValue, Password: models.RedactedValue},
		}
		preserveRedactedProxyProfiles(old, new)
		assert.Equal(t, "real-user", new["p1"].Username)
		assert.Equal(t, "real-pass", new["p1"].Password)
	})

	t.Run("non-redacted values not overwritten", func(t *testing.T) {
		old := map[string]models.ProxyProfile{
			"p1": {Username: "old-user", Password: "old-pass"},
		}
		new := map[string]models.ProxyProfile{
			"p1": {Username: "new-user", Password: "new-pass"},
		}
		preserveRedactedProxyProfiles(old, new)
		assert.Equal(t, "new-user", new["p1"].Username)
		assert.Equal(t, "new-pass", new["p1"].Password)
	})

	t.Run("key not in old map skipped", func(t *testing.T) {
		old := map[string]models.ProxyProfile{
			"p1": {Username: "user1"},
		}
		new := map[string]models.ProxyProfile{
			"p2": {Username: models.RedactedValue},
		}
		preserveRedactedProxyProfiles(old, new)
		assert.Equal(t, models.RedactedValue, new["p2"].Username)
	})
}

func TestFormatDirectProxyError_Uncovered(t *testing.T) {
	t.Run("nil error", func(t *testing.T) {
		result := formatDirectProxyError(nil)
		assert.Contains(t, result, "direct proxy request failed")
	})

	t.Run("method not allowed", func(t *testing.T) {
		result := formatDirectProxyError(assert.AnError)
		assert.Contains(t, result, "direct proxy request failed")
	})
}

func TestTranslationFetchRejectsTruncatedBodies(t *testing.T) {
	t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
	for _, kind := range []string{"openai", "anthropic", "deepl"} {
		t.Run(kind, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", "100")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, `{"data":`)
			}))
			defer upstream.Close()
			var err error
			switch kind {
			case "openai":
				result, e := fetchOpenAICompatibleModels(t.Context(), upstream.URL, "test-key")
				err = e
				require.Nil(t, result)
			case "anthropic":
				result, e := fetchAnthropicModels(t.Context(), upstream.URL, "test-key")
				err = e
				require.Nil(t, result)
			case "deepl":
				result, e := fetchDeepLUsage(t.Context(), upstream.URL, "test-key")
				err = e
				require.Nil(t, result)
			}
			require.ErrorIs(t, err, io.ErrUnexpectedEOF, "a partial body must fail at transport reading, not silently decode")
		})
	}
}

func TestTranslationFetchRejectsMalformedEndpoint(t *testing.T) {
	result, err := fetchAnthropicModels(context.Background(), "http://%invalid", "test-key")
	require.Error(t, err)
	require.Nil(t, result)
	usage, err := fetchDeepLUsage(context.Background(), "http://%invalid", "test-key")
	require.Error(t, err)
	require.Nil(t, usage)
}

func TestAnthropicModelsIgnoreBlankAndDuplicateIDs(t *testing.T) {
	t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":[{"id":" "},{"id":"model-b"},{"id":"model-a"},{"id":"model-a"},{"id":""}]}`)
	}))
	defer upstream.Close()
	result, err := fetchAnthropicModels(t.Context(), upstream.URL, "test-key")
	require.NoError(t, err)
	require.Equal(t, []string{"model-a", "model-b"}, result)
}

func TestAnthropicDiscoveryReturnsBadGatewayForUpstreamFailure(t *testing.T) {
	t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer upstream.Close()
	payload, err := json.Marshal(map[string]string{"provider": "anthropic", "base_url": upstream.URL, "api_key": "test-key"})
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/translation/models", strings.NewReader(string(payload)))
	c.Request.Header.Set("Content-Type", "application/json")
	getTranslationModels(nil)(c)
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Contains(t, rec.Body.String(), "upstream returned status 503")
}

func TestDeepLUsageRejectsMalformedBaseURL(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/translation/deepl/usage", strings.NewReader(`{"mode":"free","base_url":"file:///tmp/usage","api_key":"test-key"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	getDeepLUsage(nil)(c)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "base_url must be a valid http(s) URL")
}

func TestFlareSolverrReportsConstructionAndDisabledFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cfg     models.FlareSolverrConfig
		message string
	}{
		{"missing endpoint", models.FlareSolverrConfig{Enabled: true}, "failed to create flaresolverr client"},
		{"disabled client", models.FlareSolverrConfig{Enabled: false}, "not enabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := TestFlareSolverr("https://example.invalid", tc.cfg, &models.ProxyProfile{})
			require.False(t, result.Success)
			require.Zero(t, result.StatusCode)
			require.Contains(t, result.Message, tc.message)
			require.Empty(t, result.VerificationToken)
		})
	}
}
