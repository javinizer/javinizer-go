package system

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/profile"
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
	"github.com/javinizer/javinizer-go/internal/testutil/ssrffixture"
	"github.com/javinizer/javinizer-go/internal/version"
)

var baseTestRegistry = func() *scraperutil.ScraperRegistry {
	reg := scraperutil.NewScraperRegistry()
	scraper.RegisterAll(reg)
	return reg
}()

func newTestRegistry(instances ...models.Scraper) *scraperutil.ScraperRegistry {
	reg := scraperutil.NewScraperRegistry()
	for _, r := range baseTestRegistry.GetAll() {
		reg.Register(r)
	}
	for _, s := range instances {
		reg.RegisterInstance(s)
	}
	return reg
}

func createTestDeps(t *testing.T, cfg *config.Config, configFile string) *core.APIDeps {
	return testkit.CreateTestDeps(t, cfg, configFile)
}

func newTestDeps(cfg *config.Config, opts ...func(*core.APIDeps)) *core.APIDeps {
	deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{}}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	testkit.SetTestRuntime(deps, rt)
	for _, opt := range opts {
		opt(deps)
	}
	return deps
}

func withRegistry(reg *scraperutil.ScraperRegistry) func(*core.APIDeps) {
	return func(d *core.APIDeps) {
		core.NewAPIRuntime(d).ReplaceReloadable(d.CoreDeps.GetConfig(), reg)
	}
}

func newTestRouter(method, path string, handler gin.HandlerFunc) *gin.Engine {
	r := gin.New()
	r.Handle(method, path, handler)
	return r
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

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

func TestGetTranslationModels(t *testing.T) {
	t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
	for _, tc := range []struct {
		name     string
		req      contracts.TranslationModelsRequest
		path     string
		hdr      map[string]string
		respBody string
		want     []string
		wantCode int
	}{
		{"openai", contracts.TranslationModelsRequest{Provider: "openai", APIKey: "test-key"}, "/models", map[string]string{"Authorization": "Bearer test-key"}, `{"data":[{"id":"gpt-4o-mini"},{"id":"gpt-4.1"},{"id":"gpt-4o-mini"}]}`, []string{"gpt-4.1", "gpt-4o-mini"}, 200},
		{"openai-compatible with key", contracts.TranslationModelsRequest{Provider: "openai-compatible", APIKey: "optional-key"}, "/models", nil, `{"data":[{"id":"llama-3"},{"id":"mistral"}]}`, []string{"llama-3", "mistral"}, 200},
		{"openai-compatible without key", contracts.TranslationModelsRequest{Provider: "openai-compatible"}, "/models", nil, `{"data":[{"id":"ollama-model"}]}`, []string{"ollama-model"}, 200},
		{"anthropic", contracts.TranslationModelsRequest{Provider: "anthropic", APIKey: "test-anthropic-key"}, "/v1/models", map[string]string{"x-api-key": "test-anthropic-key", "anthropic-version": "2023-06-01"}, `{"data":[{"id":"claude-3-5-sonnet"},{"id":"claude-3-opus"},{"id":"claude-3-5-sonnet"}]}`, []string{"claude-3-5-sonnet", "claude-3-opus"}, 200},
		{"invalid provider", contracts.TranslationModelsRequest{Provider: "deepl", BaseURL: "https://example.com", APIKey: "k"}, "", nil, "", nil, 400},
		{"missing openai api key", contracts.TranslationModelsRequest{Provider: "openai", BaseURL: "https://api.openai.com/v1"}, "", nil, "", nil, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.req
			if tc.path != "" {
				srv := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, tc.path, r.URL.Path)
					for k, v := range tc.hdr {
						assert.Equal(t, v, r.Header.Get(k))
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(tc.respBody))
				}))
				defer srv.Close()
				req.BaseURL = srv.URL
			}
			r := newTestRouter(http.MethodPost, "/translation/models", getTranslationModels(newTestDeps(config.DefaultConfig(nil, nil))))
			w := performJSONRequest(r, http.MethodPost, "/translation/models", bytes.NewReader(mustJSON(t, req)))
			assert.Equal(t, tc.wantCode, w.Code)
			if tc.wantCode == 200 {
				var resp contracts.TranslationModelsResponse
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
				assert.Equal(t, tc.want, resp.Models)
			}
		})
	}
	r := newTestRouter(http.MethodPost, "/translation/models", getTranslationModels(newTestDeps(config.DefaultConfig(nil, nil))))
	assert.Equal(t, http.StatusBadRequest, performJSONRequest(r, http.MethodPost, "/translation/models", strings.NewReader("not json")).Code)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer upstream.Close()
	w := performJSONRequest(r, http.MethodPost, "/translation/models", bytes.NewReader(mustJSON(t, map[string]string{"provider": "anthropic", "base_url": upstream.URL, "api_key": "test-key"})))
	require.Equal(t, http.StatusBadGateway, w.Code)
	require.Contains(t, w.Body.String(), "upstream returned status 503")
}

func TestGetDeepLUsage(t *testing.T) {
	t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
	for _, tc := range []struct {
		name     string
		req      DeepLUsageRequest
		status   int
		body     string
		wantCode int
		wantCnt  int64
		wantKey  int64
	}{
		{"free mode", DeepLUsageRequest{Mode: "free", APIKey: "k1"}, 200, `{"character_count":180118,"character_limit":1250000}`, 200, 180118, 0},
		{"pro mode", DeepLUsageRequest{Mode: "pro", APIKey: "k2"}, 200, `{"character_count":5947223,"character_limit":1000000000000,"start_time":"2025-05-13T09:18:42Z","end_time":"2025-06-13T09:18:42Z","api_key_character_count":636,"api_key_character_limit":1000000000000}`, 200, 5947223, 636},
		{"upstream error", DeepLUsageRequest{Mode: "free", APIKey: "bad"}, 403, `{"message":"Invalid auth key"}`, 502, 0, 0},
		{"missing key", DeepLUsageRequest{Mode: "free"}, 0, "", 400, 0, 0},
		{"default mode missing key", DeepLUsageRequest{}, 0, "", 400, 0, 0},
		{"invalid mode", DeepLUsageRequest{Mode: "invalid", APIKey: "k"}, 0, "", 400, 0, 0},
		{"malformed base url", DeepLUsageRequest{Mode: "free", BaseURL: "file:///tmp/usage", APIKey: "k"}, 0, "", 400, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.req
			if tc.status > 0 {
				srv := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "/v2/usage", r.URL.Path)
					assert.Equal(t, "DeepL-Auth-Key "+req.APIKey, r.Header.Get("Authorization"))
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer srv.Close()
				req.BaseURL = srv.URL
			}
			r := newTestRouter(http.MethodPost, "/translation/deepl/usage", getDeepLUsage(newTestDeps(config.DefaultConfig(nil, nil))))
			w := performJSONRequest(r, http.MethodPost, "/translation/deepl/usage", bytes.NewReader(mustJSON(t, req)))
			assert.Equal(t, tc.wantCode, w.Code)
			if tc.wantCode == 200 {
				var resp DeepLUsageResponse
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
				assert.Equal(t, tc.wantCnt, resp.CharacterCount)
				if tc.wantKey > 0 {
					assert.Equal(t, tc.wantKey, resp.APIKeyCount)
					assert.Equal(t, "2025-05-13T09:18:42Z", resp.StartTime)
					assert.Equal(t, "2025-06-13T09:18:42Z", resp.EndTime)
				}
			}
		})
	}
	r := newTestRouter(http.MethodPost, "/translation/deepl/usage", getDeepLUsage(newTestDeps(config.DefaultConfig(nil, nil))))
	assert.Equal(t, http.StatusBadRequest, performJSONRequest(r, http.MethodPost, "/translation/deepl/usage", strings.NewReader("invalid json")).Code)
}

func TestTranslationEndpoints_ResolveRedactedAndEdgeCases(t *testing.T) {
	t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
	var gotAuth, gotAnthropic string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAnthropic = r.Header.Get("x-api-key")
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

	for _, tc := range []struct {
		path string
		body any
		hdr  *string
		want string
	}{
		{"/translation/models", contracts.TranslationModelsRequest{Provider: "openai", BaseURL: upstream.URL, APIKey: models.RedactedValue}, &gotAuth, "Bearer real-openai-key"},
		{"/translation/models", contracts.TranslationModelsRequest{Provider: "openai-compatible", BaseURL: upstream.URL, APIKey: models.RedactedValue}, &gotAuth, "Bearer real-compat-key"},
		{"/translation/models", contracts.TranslationModelsRequest{Provider: "anthropic", BaseURL: upstream.URL, APIKey: models.RedactedValue}, &gotAnthropic, "real-anthropic-key"},
		{"/translation/deepl/usage", DeepLUsageRequest{Mode: "free", BaseURL: upstream.URL, APIKey: models.RedactedValue}, &gotAuth, "DeepL-Auth-Key real-deepl-key"},
	} {
		w := performJSONRequest(router, http.MethodPost, tc.path, bytes.NewReader(mustJSON(t, tc.body)))
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, tc.want, *tc.hdr)
	}
	assert.Equal(t, "", resolveTranslationAPIKey(nil, "openai", models.RedactedValue))
	assert.Equal(t, "", resolveTranslationAPIKey(&core.APIDeps{CoreDeps: &commandutil.CoreDeps{}}, "openai", models.RedactedValue))
	assert.Equal(t, "", resolveTranslationAPIKey(deps, "unknown", models.RedactedValue))
	assert.Equal(t, "plain-key", resolveTranslationAPIKey(deps, "openai", " plain-key "))

	for _, kind := range []string{"openai", "anthropic", "deepl"} {
		t.Run("truncated "+kind, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "100")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, `{"data":`)
			}))
			defer srv.Close()
			var err error
			switch kind {
			case "openai":
				var res []string
				res, err = fetchOpenAICompatibleModels(t.Context(), srv.URL, "k")
				require.Nil(t, res)
			case "anthropic":
				var res []string
				res, err = fetchAnthropicModels(t.Context(), srv.URL, "k")
				require.Nil(t, res)
			case "deepl":
				var res *DeepLUsageResponse
				res, err = fetchDeepLUsage(t.Context(), srv.URL, "k")
				require.Nil(t, res)
			}
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		})
	}
	_, err := fetchAnthropicModels(context.Background(), "http://%invalid", "k")
	require.Error(t, err)
	_, err = fetchDeepLUsage(context.Background(), "http://%invalid", "k")
	require.Error(t, err)

	for _, tc := range []struct{ name, body, want string }{
		{"anthropic invalid json", `not json`, "invalid upstream response payload"},
		{"anthropic empty models", `{"data":[]}`, "no models found"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tc.body)) }))
		_, err = fetchAnthropicModels(context.Background(), srv.URL, "k")
		srv.Close()
		require.ErrorContains(t, err, tc.want, tc.name)
	}
	dedupSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":[{"id":" "},{"id":"model-b"},{"id":"model-a"},{"id":"model-a"},{"id":""}]}`)
	}))
	gotModels, err := fetchAnthropicModels(t.Context(), dedupSrv.URL, "k")
	dedupSrv.Close()
	require.NoError(t, err)
	require.Equal(t, []string{"model-a", "model-b"}, gotModels)

	badDeepL := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`not json`)) }))
	_, err = fetchDeepLUsage(context.Background(), badDeepL.URL, "k")
	badDeepL.Close()
	require.ErrorContains(t, err, "invalid deepl usage response")

	t.Run("deepl pro default url", func(t *testing.T) {
		orig := http.DefaultTransport
		t.Cleanup(func() { http.DefaultTransport = orig })
		var reqs atomic.Int64
		http.DefaultTransport = translationRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			reqs.Add(1)
			assert.Equal(t, "https://api.deepl.com/v2/usage", r.URL.String())
			assert.Equal(t, "DeepL-Auth-Key test-key", r.Header.Get("Authorization"))
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"character_count":100,"character_limit":500000}`)), Request: r}, nil
		})
		r := newTestRouter(http.MethodPost, "/deepl/usage", getDeepLUsage(newTestDeps(config.DefaultConfig(nil, nil))))
		w := performJSONRequest(r, http.MethodPost, "/deepl/usage", bytes.NewReader(mustJSON(t, DeepLUsageRequest{Mode: "pro", APIKey: "test-key"})))
		require.Equal(t, 200, w.Code)
		var resp DeepLUsageResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, int64(100), resp.CharacterCount)
		assert.Equal(t, int64(1), reqs.Load())
	})
}

type translationRoundTripFunc func(*http.Request) (*http.Response, error)

func (f translationRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTranslationAndFlareSolverr_SSRFAndRedirects(t *testing.T) {
	t.Run("loopback blocked and no raw body leak", func(t *testing.T) {
		t.Setenv(proxyTrustedCIDRsEnv, "")
		internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("SUPER_SECRET_INTERNAL_TOKEN_12345"))
		}))
		defer internal.Close()
		for _, fn := range []func() error{
			func() error { _, e := fetchOpenAICompatibleModels(context.Background(), internal.URL, "k"); return e },
			func() error { _, e := fetchAnthropicModels(context.Background(), internal.URL, "k"); return e },
			func() error { _, e := fetchDeepLUsage(context.Background(), internal.URL, "k"); return e },
		} {
			require.ErrorContains(t, fn(), "SSRF blocked")
		}
		res := TestFlareSolverr("https://example.com", models.FlareSolverrConfig{Enabled: true, URL: internal.URL, Timeout: 5}, &models.ProxyProfile{})
		require.False(t, res.Success)
		assert.Contains(t, res.Message, "SSRF blocked")

		t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
		_, err := fetchDeepLUsage(context.Background(), internal.URL, "k")
		require.ErrorContains(t, err, "status 500")
		assert.NotContains(t, err.Error(), "SUPER_SECRET_INTERNAL_TOKEN_12345")
	})

	t.Run("base_url rejects query fragment and userinfo", func(t *testing.T) {
		deps := newTestDeps(config.DefaultConfig(nil, nil))
		r := gin.New()
		r.POST("/models", getTranslationModels(deps))
		r.POST("/deepl", getDeepLUsage(deps))
		for _, bad := range []string{"://bad-url", "https://api.example.com?foo=bar", "https://api.example.com#frag", "https://user:pass@api.example.com"} {
			assert.Equal(t, 400, performJSONRequest(r, http.MethodPost, "/deepl", strings.NewReader(`{"mode":"free","base_url":"`+bad+`","api_key":"k"}`)).Code)
			assert.Equal(t, 400, performJSONRequest(r, http.MethodPost, "/models", strings.NewReader(`{"provider":"openai","base_url":"`+bad+`","api_key":"k"}`)).Code)
		}
	})

	t.Run("redirect validation", func(t *testing.T) {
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
		_, err := fetchOpenAICompatibleModels(context.Background(), srv.URL+"/ftp", "k")
		require.ErrorContains(t, err, "non-http(s) redirect scheme")
		_, err = fetchOpenAICompatibleModels(context.Background(), srv.URL+"/loop", "k")
		require.ErrorContains(t, err, "too many redirects")
		got, err := fetchOpenAICompatibleModels(context.Background(), srv.URL+"/once", "k")
		require.NoError(t, err)
		assert.Equal(t, []string{"ok-model"}, got)
	})
}

func TestConfigHandlers_UpdateRaceValidationAndRoutes(t *testing.T) {
	t.Run("concurrent update and reload", func(t *testing.T) {
		deps := createTestDeps(t, config.DefaultConfig(nil, nil), t.TempDir()+"/config.yaml")
		router := gin.New()
		router.PUT("/config", updateConfig(testkit.GetTestRuntime(deps)))
		router.GET("/config", getConfig(deps))
		var wg sync.WaitGroup
		for i := range 10 {
			wg.Add(2)
			go func() {
				defer wg.Done()
				assert.Equal(t, 200, performRequest(router, "GET", "/config", nil).Code)
			}()
			go func(port int) {
				defer wg.Done()
				cfg := config.DefaultConfig(nil, nil)
				cfg.Server.Host = "0.0.0.0"
				cfg.Server.Port = 8080 + port
				w := performJSONRequest(router, "PUT", "/config", bytes.NewReader(mustJSON(t, cfg)))
				assert.Contains(t, []int{200, 400, 500}, w.Code)
			}(i)
		}
		wg.Wait()
	})

	t.Run("invalid config payloads", func(t *testing.T) {
		deps := createTestDeps(t, config.DefaultConfig(nil, nil), t.TempDir()+"/config.yaml")
		router := newTestRouter(http.MethodPut, "/config", updateConfig(testkit.GetTestRuntime(deps)))
		deeplCfg := config.DefaultConfig(nil, nil)
		deeplCfg.Metadata.Translation.Enabled = true
		deeplCfg.Metadata.Translation.Provider = "deepl"
		deeplCfg.Metadata.Translation.DeepL.APIKey = ""
		for _, tc := range []struct{ name, body, errStr string }{
			{"malformed JSON", "{invalid-json", "Invalid configuration format"},
			{"empty JSON object", "{}", ""},
			{"missing deepl key", string(mustJSON(t, deeplCfg)), "metadata.translation.deepl.api_key is required when provider=deepl"},
		} {
			w := performJSONRequest(router, "PUT", "/config", strings.NewReader(tc.body))
			assert.Equal(t, 400, w.Code, tc.name)
			if tc.errStr != "" {
				assert.Contains(t, w.Body.String(), tc.errStr)
			}
		}
	})

	t.Run("oversized bodies and lock ordering", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		cf := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, config.Save(cfg, cf))
		rt := core.NewAPIRuntime(createTestDeps(t, cfg, cf))
		t.Cleanup(rt.Shutdown)
		rt.SetConfig(cfg)
		rt.EnsureRuntime()

		rSec := newTestRouter(http.MethodPut, "/api/v1/config/security", updateSecurityConfig(rt))
		wSec := performJSONRequest(rSec, http.MethodPut, "/api/v1/config/security", strings.NewReader(`{"allowed_directories":["`+strings.Repeat("a", maxSecurityConfigBodySize+1024)+`"],"denied_directories":[],"allow_unc":false,"allowed_unc_servers":[]}`))
		require.Equal(t, http.StatusRequestEntityTooLarge, wSec.Code)
		var resp contracts.ErrorResponse
		require.NoError(t, json.Unmarshal(wSec.Body.Bytes(), &resp))
		assert.Equal(t, configInvalidCode, resp.Code)

		rCfg := newTestRouter(http.MethodPut, "/api/v1/config", updateConfig(rt))
		big := append(append([]byte(`{"system":{"temp_dir":"`), bytes.Repeat([]byte("a"), maxConfigBodySize+1024)...), []byte(`"}}`)...)
		wCfg := performJSONRequest(rCfg, http.MethodPut, "/api/v1/config", bytes.NewReader(big))
		require.Equal(t, http.StatusRequestEntityTooLarge, wCfg.Code)
		require.NoError(t, json.Unmarshal(wCfg.Body.Bytes(), &resp))
		assert.Equal(t, configInvalidCode, resp.Code)

		body := &blockingBodyReader{data: []byte("{invalid json"), reading: make(chan struct{}), release: make(chan struct{})}
		reqDone := make(chan int, 1)
		go func() { reqDone <- performJSONRequest(rCfg, http.MethodPut, "/api/v1/config", body).Code }()
		select {
		case <-body.reading:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for body read")
		}
		lockAcquired := make(chan struct{}, 1)
		go func() { rt.EnsureRuntime().WithConfigUpdateLock(func() { lockAcquired <- struct{}{} }) }()
		select {
		case <-lockAcquired:
		case <-time.After(2 * time.Second):
			close(body.release)
			t.Fatal("config update lock held during body read")
		}
		close(body.release)
		assert.Equal(t, http.StatusBadRequest, <-reqDone)
	})

	t.Run("scrapers health and route registration", func(t *testing.T) {
		emptyDeps := newTestDeps(config.DefaultConfig(nil, nil), withRegistry(newTestRegistry()))
		w := performRequest(newTestRouter(http.MethodGet, "/scrapers", getAvailableScrapers(testkit.GetTestRuntime(emptyDeps))), "GET", "/scrapers", nil)
		require.Equal(t, 200, w.Code)
		var scResp contracts.AvailableScrapersResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &scResp))
		assert.Empty(t, scResp.Scrapers)

		reg := newTestRegistry()
		reg.RegisterInstance(testkit.NewMockScraperWithResults("r18dev", true, nil, nil))
		hRouter := newTestRouter(http.MethodGet, "/health", healthCheck(newTestDeps(config.DefaultConfig(nil, nil), withRegistry(reg))))
		for range 3 {
			hw := performRequest(hRouter, "GET", "/health", nil)
			require.Equal(t, 200, hw.Code)
			var h contracts.HealthResponse
			require.NoError(t, json.Unmarshal(hw.Body.Bytes(), &h))
			assert.Equal(t, "ok", h.Status)
			assert.Contains(t, h.Scrapers, "r18dev")
			assert.Equal(t, version.Short(), h.Version)
		}

		title, opts := scraperDisplayTitleAndOptionsFromLister(nil, "nonexistent_scraper", nil, nil)
		assert.Equal(t, "nonexistent_scraper", title)
		assert.NotEmpty(t, opts)
		title, opts = scraperDisplayTitleAndOptionsFromLister(nil, "r18dev", nil, nil)
		assert.NotEmpty(t, title)
		assert.NotEmpty(t, opts)
		assert.NotPanics(t, func() { RegisterCoreRoutes(gin.New(), testkit.GetTestRuntime(&core.APIDeps{})) })
	})
}

type blockingBodyReader struct {
	data             []byte
	offset           int
	reading, release chan struct{}
	once             sync.Once
}

func (r *blockingBodyReader) Read(p []byte) (int, error) {
	r.once.Do(func() { close(r.reading); <-r.release })
	if r.offset >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.offset:])
	r.offset += n
	return n, nil
}

func TestGetAvailableScrapers_ProfileOverrideAndNotFound(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Scrapers.Priority = []string{"r18dev", "dmm"}
	deps := testkit.CreateTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	require.NoError(t, rt.ReloadConfig(cfg))
	disabled, enabled, prio := false, true, []string{"dmm", "r18dev"}
	m, err := profile.EncodeModel(&profile.Profile{
		ID:   "prof-scrapers",
		Slug: "scrapers-custom",
		Name: "Scrapers Custom",
		Overrides: profile.ProfileOverrides{Scrapers: &profile.ScrapersOverride{
			Priority:  &prio,
			Overrides: map[string]*profile.ScraperSettingsOverride{"r18dev": {Enabled: &disabled}, "dmm": {Enabled: &enabled}},
		}},
	})
	require.NoError(t, err)
	require.NoError(t, deps.Repos.ProfileRepo.Create(context.Background(), m))
	require.NoError(t, deps.Repos.ProfileRepo.Create(context.Background(), &models.Profile{ID: "prof-scrapers-corrupt", Slug: "scrapers-corrupt", Name: "Scrapers Corrupt", Overrides: "{bad"}))
	router := newTestRouter(http.MethodGet, "/scrapers", getAvailableScrapers(rt))

	var profResp, defResp contracts.AvailableScrapersResponse
	wProf := performRequest(router, http.MethodGet, "/scrapers?profile_id=scrapers-custom", nil)
	require.Equal(t, http.StatusOK, wProf.Code, wProf.Body.String())
	require.NoError(t, json.Unmarshal(wProf.Body.Bytes(), &profResp))
	assert.Equal(t, "dmm", profResp.Scrapers[0].Name)
	assert.True(t, profResp.Scrapers[0].Enabled)
	assert.Equal(t, "r18dev", profResp.Scrapers[1].Name)
	assert.False(t, profResp.Scrapers[1].Enabled)

	wDef := performRequest(router, http.MethodGet, "/scrapers", nil)
	require.Equal(t, http.StatusOK, wDef.Code)
	require.NoError(t, json.Unmarshal(wDef.Body.Bytes(), &defResp))
	assert.Equal(t, "r18dev", defResp.Scrapers[0].Name)
	assert.Equal(t, http.StatusNotFound, performRequest(router, http.MethodGet, "/scrapers?profile_id=does-not-exist", nil).Code)
	assert.Equal(t, http.StatusBadRequest, performRequest(router, http.MethodGet, "/scrapers?profile_id=scrapers-corrupt", nil).Code)
}

func TestConfigUpdateServiceAndHelpers(t *testing.T) {
	t.Run("scraperResolver concurrent with reload", func(t *testing.T) {
		var nilSvc ConfigUpdateService
		assert.Nil(t, nilSvc.scraperResolver())
		assert.Nil(t, (&ConfigUpdateService{deps: &core.APIDeps{CoreDeps: &commandutil.CoreDeps{}}}).scraperResolver())
		cfg := config.DefaultConfig(nil, nil)
		cd := &commandutil.CoreDeps{}
		cd.ReplaceReloadable(cfg, scraperutil.NewScraperRegistry())
		t.Cleanup(func() { _ = cd.Close() })
		svc := &ConfigUpdateService{deps: &core.APIDeps{CoreDeps: cd}}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 30 {
				cd.ReplaceReloadable(cfg, scraperutil.NewScraperRegistry())
			}
		}()
		go func() {
			defer wg.Done()
			for range 30 {
				assert.NotNil(t, svc.scraperResolver())
			}
		}()
		wg.Wait()
	})

	t.Run("mapConfigErrorToHTTP", func(t *testing.T) {
		for _, tc := range []struct {
			err  error
			code int
			msg  string
		}{
			{&validationError{message: "bad config"}, 400, "bad config"},
			{&persistError{message: "disk full"}, 500, "disk full"},
			{&reloadError{originalErr: errors.New("boom"), message: "reload failed"}, 500, "reload failed"},
			{&rollbackError{rollbackErr: errors.New("rb"), originalErr: errors.New("orig"), message: "critical"}, 500, "critical"},
			{nil, 0, ""},
			{errors.New("something unexpected"), 500, "something unexpected"},
		} {
			code, msg := mapConfigErrorToHTTP(tc.err)
			assert.Equal(t, tc.code, code)
			assert.Equal(t, tc.msg, msg)
		}
	})

	t.Run("ValidateAndApply preserves redacted secrets", func(t *testing.T) {
		oldCfg := config.DefaultConfig(nil, nil)
		oldCfg.Database.DSN = "real-dsn-value"
		oldCfg.Metadata.Translation.OpenAI.APIKey = "real-openai-key"
		oldCfg.Metadata.Translation.DeepL.APIKey = "real-deepl-key"
		oldCfg.Metadata.Translation.Google.APIKey = "real-google-key"
		oldCfg.Metadata.Translation.OpenAICompatible.APIKey = "real-oai-key"
		oldCfg.Metadata.Translation.Anthropic.APIKey = "real-anthropic-key"
		oldCfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{"main": {Username: "real-user", Password: "real-pass", URL: "http://proxy.example.com:8080"}}
		oldCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"javstash": {APIKey: "real-javstash-key"}}

		newCfg := config.DefaultConfig(nil, nil)
		newCfg.Database.DSN = models.RedactedValue
		newCfg.Metadata.Translation.OpenAI.APIKey = models.RedactedValue
		newCfg.Metadata.Translation.DeepL.APIKey = models.RedactedValue
		newCfg.Metadata.Translation.Google.APIKey = models.RedactedValue
		newCfg.Metadata.Translation.OpenAICompatible.APIKey = models.RedactedValue
		newCfg.Metadata.Translation.Anthropic.APIKey = models.RedactedValue
		newCfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{"main": {Username: models.RedactedValue, Password: models.RedactedValue, URL: "http://proxy.example.com:8080"}}
		newCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"javstash": {APIKey: models.RedactedValue}}

		cf := t.TempDir() + "/config.yaml"
		require.NoError(t, config.Save(oldCfg, cf))
		deps := createTestDeps(t, oldCfg, cf)
		require.NoError(t, NewConfigUpdateService(testkit.GetTestRuntime(deps), cf).ValidateAndApply(oldCfg, newCfg, nil))
		saved := deps.CoreDeps.GetConfig()
		assert.Equal(t, "real-dsn-value", saved.Database.DSN)
		assert.Equal(t, "real-openai-key", saved.Metadata.Translation.OpenAI.APIKey)
		assert.Equal(t, "real-deepl-key", saved.Metadata.Translation.DeepL.APIKey)
		assert.Equal(t, "real-google-key", saved.Metadata.Translation.Google.APIKey)
		assert.Equal(t, "real-oai-key", saved.Metadata.Translation.OpenAICompatible.APIKey)
		assert.Equal(t, "real-anthropic-key", saved.Metadata.Translation.Anthropic.APIKey)
		assert.Equal(t, "real-user", saved.Scrapers.Proxy.Profiles["main"].Username)
		assert.Equal(t, "real-pass", saved.Scrapers.Proxy.Profiles["main"].Password)
		assert.Equal(t, "real-javstash-key", saved.Scrapers.Overrides["javstash"].APIKey)
	})

	t.Run("sparse context collision", func(t *testing.T) {
		oldCfg, newCfg := config.DefaultConfig(nil, nil), config.DefaultConfig(nil, nil)
		newCfg.Server.Host = "0.0.0.0"
		cf := t.TempDir() + "/config.yaml"
		require.NoError(t, config.Save(oldCfg, cf))
		deps := createTestDeps(t, oldCfg, cf)
		deps.CoreDeps.ScraperRegistry.Register(scraperutil.ScraperRegistration{Name: "proxy"})
		svc := NewConfigUpdateService(testkit.GetTestRuntime(deps), cf)
		svc.saveSparse = func(*config.Config, string, config.SparseSaveContext) error { t.Fatal("must not save"); return nil }
		var valErr *validationError
		err := svc.ValidateAndApply(oldCfg, newCfg, nil)
		require.ErrorAs(t, err, &valErr)
		assert.Contains(t, err.Error(), "collides with static config key")
	})

	t.Run("reloadComponents fallback and failures", func(t *testing.T) {
		deps := newTestDeps(config.DefaultConfig(nil, nil))
		next := config.DefaultConfig(nil, nil)
		require.NoError(t, reloadComponents(nil, deps, next))
		require.Same(t, next, deps.CoreDeps.GetConfig())

		old := config.DefaultConfig(nil, nil)
		deps2 := newTestDeps(old)
		rt := core.NewAPIRuntime(deps2)
		require.ErrorContains(t, reloadComponents(rt, deps2, nil), "config is nil")
		require.Same(t, old, deps2.CoreDeps.GetConfig())

		badLog := config.DefaultConfig(nil, nil)
		badLog.Logging.Level = "not-a-log-level"
		require.NoError(t, reloadComponents(rt, deps2, badLog))
		require.Same(t, badLog, deps2.CoreDeps.GetConfig())
	})
}

func TestPreserveRedactedSecretsAndProfiles(t *testing.T) {
	preserveRedactedSecrets(nil, nil)
	preserveRedactedSecrets(nil, &config.Config{})
	preserveRedactedSecrets(&config.Config{}, nil)
	preserveRedactedProxyProfiles(nil, nil)
	np := map[string]models.ProxyProfile{"p1": {Username: models.RedactedValue}}
	preserveRedactedProxyProfiles(nil, np)
	assert.Equal(t, models.RedactedValue, np["p1"].Username)
	op := map[string]models.ProxyProfile{"p1": {Username: "old-user", Password: "old-pass"}}
	np2 := map[string]models.ProxyProfile{"p1": {Username: "new-user", Password: "new-pass"}, "p2": {Username: models.RedactedValue}}
	preserveRedactedProxyProfiles(op, np2)
	assert.Equal(t, "new-user", np2["p1"].Username)
	assert.Equal(t, models.RedactedValue, np2["p2"].Username)

	old := config.DefaultConfig(nil, nil)
	old.Database.DSN = "file:test.db"
	old.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"nilold":   nil,
		"javstash": {APIKey: "real-api-key", Proxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"main": {URL: "http://old:8080", Username: "u", Password: "p"}}}, DownloadProxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"dl": {URL: "http://old-dl:9090", Username: "du", Password: "dp"}}}},
		"empty":    {},
		"changed":  {APIKey: "old-key"},
		"javlib":   {Cookies: map[string]string{"cf_clearance": "real-clearance", "session": "real-session"}},
		"absent":   {APIKey: "gone"},
	}
	_ = old.Redact()
	next := config.DefaultConfig(nil, nil)
	next.Database.DSN = models.RedactedValue
	next.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"nilold":   {APIKey: models.RedactedValue, Proxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"main": {Username: models.RedactedValue, Password: models.RedactedValue}}}, DownloadProxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"dl": {Username: models.RedactedValue, Password: models.RedactedValue}}}},
		"javstash": {APIKey: models.RedactedValue, Proxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"main": {URL: "http://new:8080", Username: models.RedactedValue, Password: models.RedactedValue}}}, DownloadProxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"dl": {URL: "http://new-dl:9090", Username: models.RedactedValue, Password: models.RedactedValue}}}},
		"empty":    {Proxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"main": {Username: models.RedactedValue}}}, DownloadProxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"dl": {Username: models.RedactedValue}}}},
		"changed":  {APIKey: "new-key"},
		"nilnew":   nil,
		"javlib":   {Cookies: map[string]string{"cf_clearance": models.RedactedValue, "session": "new-session", "added": models.RedactedValue}},
	}
	preserveRedactedSecrets(old, next)
	assert.Equal(t, "file:test.db", next.Database.DSN)
	assert.Equal(t, models.RedactedValue, next.Scrapers.Overrides["nilold"].APIKey)
	assert.Equal(t, models.RedactedValue, next.Scrapers.Overrides["nilold"].Proxy.Profiles["main"].Username)
	assert.Equal(t, "real-api-key", next.Scrapers.Overrides["javstash"].APIKey)
	assert.Equal(t, "u", next.Scrapers.Overrides["javstash"].Proxy.Profiles["main"].Username)
	assert.Equal(t, "dp", next.Scrapers.Overrides["javstash"].DownloadProxy.Profiles["dl"].Password)
	assert.Equal(t, models.RedactedValue, next.Scrapers.Overrides["empty"].Proxy.Profiles["main"].Username)
	assert.Equal(t, models.RedactedValue, next.Scrapers.Overrides["empty"].DownloadProxy.Profiles["dl"].Username)
	assert.Equal(t, "new-key", next.Scrapers.Overrides["changed"].APIKey)
	assert.Equal(t, "real-clearance", next.Scrapers.Overrides["javlib"].Cookies["cf_clearance"])
	assert.Equal(t, "new-session", next.Scrapers.Overrides["javlib"].Cookies["session"])
	assert.Equal(t, models.RedactedValue, next.Scrapers.Overrides["javlib"].Cookies["added"])
	_, ok := next.Scrapers.UserOverride("absent")
	assert.False(t, ok)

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
}

func TestUpdateSecurityConfig(t *testing.T) {
	newSec := func(t *testing.T, initial *config.Config, cf string) (*core.APIDeps, *gin.Engine) {
		deps := createTestDeps(t, initial, cf)
		return deps, newTestRouter(http.MethodPut, "/config/security", updateSecurityConfig(testkit.GetTestRuntime(deps)))
	}

	t.Run("persists block preserves fields and allows empty", func(t *testing.T) {
		initial := config.DefaultConfig(nil, nil)
		initial.Server.Host, initial.Server.Port = "1.2.3.4", 9999
		initial.API.Security = config.SecurityConfig{AllowedDirectories: []string{"/old"}, DeniedDirectories: []string{"/tmp"}, AllowedUNCServers: []string{`\\oldserver\share`}, MaxFilesPerScan: 500}
		deps, r := newSec(t, initial, t.TempDir()+"/config.yaml")
		w := performJSONRequest(r, http.MethodPut, "/config/security", bytes.NewReader(mustJSON(t, SecurityUpdateRequest{AllowedDirectories: []string{"/videos", "/media"}, DeniedDirectories: []string{"/etc"}, AllowUNC: true, AllowedUNCServers: []string{`\\nas\share`}})))
		require.Equal(t, 200, w.Code, w.Body.String())
		var resp securityResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, []string{"/videos", "/media"}, resp.Security.AllowedDirectories)
		assert.True(t, resp.Security.AllowUNC)
		saved := deps.CoreDeps.GetConfig()
		assert.Equal(t, 500, saved.API.Security.MaxFilesPerScan)
		assert.Equal(t, "1.2.3.4", saved.Server.Host)
		assert.Equal(t, 9999, saved.Server.Port)

		w2 := performJSONRequest(r, http.MethodPut, "/config/security", bytes.NewReader(mustJSON(t, SecurityUpdateRequest{AllowedDirectories: []string{}})))
		require.Equal(t, 200, w2.Code)
		assert.Empty(t, deps.CoreDeps.GetConfig().API.Security.AllowedDirectories)
	})

	t.Run("invalid payloads and missing fields", func(t *testing.T) {
		initial := config.DefaultConfig(nil, nil)
		initial.API.Security = config.SecurityConfig{AllowedDirectories: []string{"/keep"}, DeniedDirectories: []string{"/deny"}, AllowedUNCServers: []string{`\\srv\share`}}
		deps, r := newSec(t, initial, t.TempDir()+"/config.yaml")
		for _, tc := range []struct{ name, body, want string }{
			{"invalid json", "not json", "Invalid security configuration format"},
			{"type mismatch", `{"allowed_directories":"not-an-array","denied_directories":[],"allow_unc":false,"allowed_unc_servers":[]}`, "Invalid security configuration format"},
			{"missing allowed", `{"denied_directories":[],"allow_unc":false,"allowed_unc_servers":[]}`, "Missing required field"},
			{"missing denied", `{"allowed_directories":[],"allow_unc":false,"allowed_unc_servers":[]}`, "Missing required field"},
			{"missing allow_unc", `{"allowed_directories":[],"denied_directories":[],"allowed_unc_servers":[]}`, "Missing required field"},
			{"missing unc_servers", `{"allowed_directories":[],"denied_directories":[],"allow_unc":false}`, "Missing required field"},
			{"only allow_unc", `{"allow_unc":true}`, "Missing required field"},
		} {
			w := performJSONRequest(r, http.MethodPut, "/config/security", strings.NewReader(tc.body))
			assert.Equal(t, 400, w.Code, tc.name)
			assert.Contains(t, w.Body.String(), tc.want)
		}
		assert.Equal(t, 400, performJSONRequest(r, http.MethodPut, "/config/security", failingBody{}).Code)
		assert.Equal(t, []string{"/keep"}, deps.CoreDeps.GetConfig().API.Security.AllowedDirectories)
	})

	t.Run("root symlink abs empty and persist errors", func(t *testing.T) {
		validDir := t.TempDir()
		rootLink := filepath.Join(t.TempDir(), "rootlink")
		require.NoError(t, os.Symlink("/", rootLink))
		initial := config.DefaultConfig(nil, nil)
		initial.API.Security.AllowedDirectories = []string{"/keep"}
		deps, r := newSec(t, initial, t.TempDir()+"/config.yaml")
		for _, dirs := range [][]string{{"/"}, {rootLink}} {
			w := performJSONRequest(r, http.MethodPut, "/config/security", bytes.NewReader(mustJSON(t, SecurityUpdateRequest{AllowedDirectories: dirs})))
			assert.Equal(t, 400, w.Code)
			assert.Contains(t, w.Body.String(), "resolves to filesystem root")
		}
		wOK := performJSONRequest(r, http.MethodPut, "/config/security", bytes.NewReader(mustJSON(t, SecurityUpdateRequest{AllowedDirectories: []string{"", "  ", validDir}})))
		require.Equal(t, 200, wOK.Code)
		assert.Equal(t, []string{"", "  ", validDir}, deps.CoreDeps.GetConfig().API.Security.AllowedDirectories)

		origAbs := filepathAbs
		filepathAbs = func(string) (string, error) { return "", errors.New("abs fail") }
		wAbs := performJSONRequest(r, http.MethodPut, "/config/security", bytes.NewReader(mustJSON(t, SecurityUpdateRequest{AllowedDirectories: []string{"/valid/path"}})))
		filepathAbs = origAbs
		assert.Equal(t, 400, wAbs.Code)
		assert.Contains(t, wAbs.Body.String(), "could not be resolved to an absolute path")

		blocker := filepath.Join(t.TempDir(), "not_a_dir")
		require.NoError(t, os.WriteFile(blocker, []byte("x"), 0644))
		_, rErr := newSec(t, config.DefaultConfig(nil, nil), filepath.Join(blocker, "config.yaml"))
		wErr := performJSONRequest(rErr, http.MethodPut, "/config/security", bytes.NewReader(mustJSON(t, SecurityUpdateRequest{AllowedDirectories: []string{"/videos"}})))
		require.Equal(t, 500, wErr.Code)
		assert.True(t, strings.Contains(wErr.Body.String(), "Failed to save configuration") || strings.Contains(wErr.Body.String(), "Failed to load disk config"))
	})

	t.Run("preserves pre-env disk snapshot", func(t *testing.T) {
		allowedDir := t.TempDir()
		diskCfg := config.DefaultConfig(nil, nil)
		diskCfg.Logging.Level = "info"
		cf := t.TempDir() + "/config.yaml"
		require.NoError(t, config.Save(diskCfg, cf))
		runtimeCfg := diskCfg.Clone()
		runtimeCfg.Logging.Level = "debug"
		rt := testkit.GetTestRuntime(createTestDeps(t, runtimeCfg, cf))
		rt.SetInitialConfigs(runtimeCfg, diskCfg)
		w := performJSONRequest(newTestRouter(http.MethodPut, "/config/security", updateSecurityConfig(rt)), http.MethodPut, "/config/security", bytes.NewReader(mustJSON(t, SecurityUpdateRequest{AllowedDirectories: []string{allowedDir}})))
		require.Equal(t, 200, w.Code)
		reloaded, err := config.Load(cf)
		require.NoError(t, err)
		assert.Equal(t, "info", reloaded.Logging.Level)
		assert.Equal(t, []string{allowedDir}, reloaded.API.Security.AllowedDirectories)
	})
}

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("synthetic read failure") }
func (failingBody) Close() error             { return nil }
