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
	"github.com/javinizer/javinizer-go/internal/scraperconfig"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/javinizer/javinizer-go/internal/testutil/ssrffixture"
	"github.com/javinizer/javinizer-go/internal/version"
)

func TestMain(m *testing.M) { gin.SetMode(gin.TestMode); os.Exit(m.Run()) }

const (
	noURL = "/api/v1/scrapers/javlibrary/name-overrides/"
	rv    = models.RedactedValue
)

var (
	baseTestRegistry = func() *scraperutil.ScraperRegistry {
		reg := scraperutil.NewScraperRegistry()
		scraper.RegisterAll(reg)
		return reg
	}()
	origRule = scraperconfig.ActressNameOverride{SourceName: "Yorimoto Shiori", FirstName: "Shiori", LastName: "Yorimoto"}
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type errBody struct{ err error }

func (e errBody) Read([]byte) (int, error) { return 0, e.err }
func (errBody) Close() error               { return nil }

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

type unavailableTokenStore struct {
	core.TokenStoreInterface
	calls       int
	scope, hash string
}

func (s *unavailableTokenStore) Create(scope, hash string) (string, time.Time, error) {
	s.calls++
	s.scope, s.hash = scope, hash
	return "", time.Time{}, errors.New("token store unavailable")
}

func defCfg() *config.Config { return config.DefaultConfig(nil, nil) }

func newTS(t *testing.T) core.TokenStoreInterface {
	t.Helper()
	ts := core.NewTokenStore()
	t.Cleanup(func() { core.CloseTokenStore(ts) })
	return ts
}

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
	return func(d *core.APIDeps) { core.NewAPIRuntime(d).ReplaceReloadable(d.CoreDeps.GetConfig(), reg) }
}

func newRouter(method, path string, h gin.HandlerFunc) *gin.Engine {
	r := gin.New()
	r.Handle(method, path, h)
	return r
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

func doReq(t *testing.T, r http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	jsonCT := false
	switch v := body.(type) {
	case nil:
	case string:
		rd, jsonCT = strings.NewReader(v), true
	case io.Reader:
		rd, jsonCT = v, true
	default:
		rd, jsonCT = bytes.NewReader(mustJSON(t, v)), true
	}
	req := httptest.NewRequest(method, target, rd)
	if jsonCT {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func expectCode(t *testing.T, w *httptest.ResponseRecorder, code int, subs ...string) *httptest.ResponseRecorder {
	t.Helper()
	require.Equal(t, code, w.Code, w.Body.String())
	for _, s := range subs {
		require.Contains(t, w.Body.String(), s)
	}
	return w
}

func doExpect[T any](t *testing.T, r http.Handler, method, target string, body any, code int) T {
	t.Helper()
	w := expectCode(t, doReq(t, r, method, target, body), code)
	var dst T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &dst), w.Body.String())
	return dst
}

func newStub(t *testing.T, status int, body string, ct ...string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if len(ct) > 0 {
			w.Header().Set("Content-Type", ct[0])
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newSSRFStub(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := ssrffixture.NewServer(t, h)
	t.Cleanup(srv.Close)
	return srv
}

func stubDNS(t *testing.T, fn func(string) ([]net.IP, error)) {
	t.Helper()
	t.Cleanup(ssrf.SetLookupIPForTest(fn))
}

func stubPublicDNS(t *testing.T) {
	stubDNS(t, func(string) ([]net.IP, error) { return []net.IP{net.ParseIP("8.8.8.8")}, nil })
}

func stubLocalDNS(t *testing.T) {
	stubDNS(t, func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	})
}

func proxyCfgWithURL(u string) *config.Config {
	cfg := defCfg()
	cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: u}}}
	return cfg
}

func newProxyRouter(t *testing.T, cfg *config.Config, ts core.TokenStoreInterface) (*gin.Engine, *core.APIDeps) {
	t.Helper()
	deps := newTestDeps(cfg, func(d *core.APIDeps) { d.TokenStore = ts })
	return newRouter("POST", "/proxy/test", testProxy(testkit.GetTestRuntime(deps))), deps
}

func startForwardProxy(t *testing.T) *httptest.Server {
	t.Helper()
	client := &http.Client{}
	return newSSRFStub(t, func(w http.ResponseWriter, r *http.Request) {
		target := r.RequestURI
		if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
			target = r.URL.String()
		}
		if u, err := url.Parse(target); err == nil && u.Port() != "" && (u.Hostname() == "8.8.8.8" || u.Hostname() == "93.184.216.34") {
			u.Host = "127.0.0.1:" + u.Port()
			target = u.String()
		}
		req, err := http.NewRequest(r.Method, target, r.Body)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		req.Header = r.Header.Clone()
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		for k, vals := range resp.Header {
			w.Header()[k] = vals
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	})
}

func readExact(c net.Conn, n int) ([]byte, bool) {
	b := make([]byte, n)
	_, err := io.ReadFull(c, b)
	return b, err == nil
}

func noFixture(t *testing.T, cfg *config.Config) (*javLibraryNameOverrides, *gin.Engine) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, config.Save(cfg, path))
	reg := scraperutil.NewScraperRegistry()
	reg.Register(scraperutil.ScraperRegistration{Name: "javlibrary", Defaults: models.ScraperSettings{Enabled: false, Language: "en"}})
	rt := core.NewAPIRuntime(&core.APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: reg}, ConfigFile: path})
	rt.EnsureRuntime()
	t.Cleanup(func() { rt.GetRuntime().Shutdown() })
	rt.SetInitialConfigs(cfg.Clone(), cfg)
	h := newJavLibraryNameOverrides(rt)
	h.updates.reload = func(*core.APIRuntime, *core.APIDeps, *config.Config) error { return nil }
	r := gin.New()
	r.GET(noURL+":sourceID", h.get)
	r.PUT(noURL+":sourceID", h.put)
	return h, r
}

func noBody(t *testing.T, rule scraperconfig.ActressNameOverride, exp *scraperconfig.ActressNameOverride) string {
	t.Helper()
	return string(mustJSON(t, JavLibraryNameOverrideRequest{SourceName: rule.SourceName, FirstName: rule.FirstName, LastName: rule.LastName, ExpectedRule: exp}))
}

func TestGetTranslationModels(t *testing.T) {
	t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
	for _, tc := range []struct {
		name, path, body string
		req              contracts.TranslationModelsRequest
		hdr              map[string]string
		want             []string
		code             int
	}{
		{"openai", "/models", `{"data":[{"id":"gpt-4o-mini"},{"id":"gpt-4.1"},{"id":"gpt-4o-mini"}]}`, contracts.TranslationModelsRequest{Provider: "openai", APIKey: "test-key"}, map[string]string{"Authorization": "Bearer test-key"}, []string{"gpt-4.1", "gpt-4o-mini"}, 200},
		{"openai-compatible with key", "/models", `{"data":[{"id":"llama-3"},{"id":"mistral"}]}`, contracts.TranslationModelsRequest{Provider: "openai-compatible", APIKey: "optional-key"}, nil, []string{"llama-3", "mistral"}, 200},
		{"openai-compatible without key", "/models", `{"data":[{"id":"ollama-model"}]}`, contracts.TranslationModelsRequest{Provider: "openai-compatible"}, nil, []string{"ollama-model"}, 200},
		{"anthropic", "/v1/models", `{"data":[{"id":"claude-3-5-sonnet"},{"id":"claude-3-opus"},{"id":"claude-3-5-sonnet"}]}`, contracts.TranslationModelsRequest{Provider: "anthropic", APIKey: "test-anthropic-key"}, map[string]string{"x-api-key": "test-anthropic-key", "anthropic-version": "2023-06-01"}, []string{"claude-3-5-sonnet", "claude-3-opus"}, 200},
		{"invalid provider", "", "", contracts.TranslationModelsRequest{Provider: "deepl", BaseURL: "https://example.com", APIKey: "k"}, nil, nil, 400},
		{"missing openai api key", "", "", contracts.TranslationModelsRequest{Provider: "openai", BaseURL: "https://api.openai.com/v1"}, nil, nil, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.req
			if tc.path != "" {
				req.BaseURL = newSSRFStub(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, tc.path, r.URL.Path)
					for k, v := range tc.hdr {
						assert.Equal(t, v, r.Header.Get(k))
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(tc.body))
				}).URL
			}
			r := newRouter("POST", "/translation/models", getTranslationModels(newTestDeps(defCfg())))
			if tc.code == 200 {
				assert.Equal(t, tc.want, doExpect[contracts.TranslationModelsResponse](t, r, "POST", "/translation/models", req, 200).Models)
			} else {
				expectCode(t, doReq(t, r, "POST", "/translation/models", req), tc.code)
			}
		})
	}
	r := newRouter("POST", "/translation/models", getTranslationModels(newTestDeps(defCfg())))
	expectCode(t, doReq(t, r, "POST", "/translation/models", "not json"), 400)
	expectCode(t, doReq(t, r, "POST", "/translation/models", map[string]string{"provider": "anthropic", "base_url": newStub(t, 503, "unavailable").URL, "api_key": "test-key"}), 502, "upstream returned status 503")
}

func TestGetDeepLUsage(t *testing.T) {
	t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
	for _, tc := range []struct {
		name             string
		req              DeepLUsageRequest
		status, wantCode int
		body             string
		wantCnt, wantKey int64
	}{
		{"free mode", DeepLUsageRequest{Mode: "free", APIKey: "k1"}, 200, 200, `{"character_count":180118,"character_limit":1250000}`, 180118, 0},
		{"pro mode", DeepLUsageRequest{Mode: "pro", APIKey: "k2"}, 200, 200, `{"character_count":5947223,"character_limit":1000000000000,"start_time":"2025-05-13T09:18:42Z","end_time":"2025-06-13T09:18:42Z","api_key_character_count":636,"api_key_character_limit":1000000000000}`, 5947223, 636},
		{"upstream error", DeepLUsageRequest{Mode: "free", APIKey: "bad"}, 403, 502, `{"message":"Invalid auth key"}`, 0, 0},
		{"missing key", DeepLUsageRequest{Mode: "free"}, 0, 400, "", 0, 0},
		{"default mode missing key", DeepLUsageRequest{}, 0, 400, "", 0, 0},
		{"invalid mode", DeepLUsageRequest{Mode: "invalid", APIKey: "k"}, 0, 400, "", 0, 0},
		{"malformed base url", DeepLUsageRequest{Mode: "free", BaseURL: "file:///tmp/usage", APIKey: "k"}, 0, 400, "", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.req
			if tc.status > 0 {
				req.BaseURL = newSSRFStub(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "/v2/usage", r.URL.Path)
					assert.Equal(t, "DeepL-Auth-Key "+req.APIKey, r.Header.Get("Authorization"))
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}).URL
			}
			r := newRouter("POST", "/translation/deepl/usage", getDeepLUsage(newTestDeps(defCfg())))
			if tc.wantCode == 200 {
				resp := doExpect[DeepLUsageResponse](t, r, "POST", "/translation/deepl/usage", req, 200)
				assert.Equal(t, tc.wantCnt, resp.CharacterCount)
				if tc.wantKey > 0 {
					assert.Equal(t, tc.wantKey, resp.APIKeyCount)
					assert.Equal(t, "2025-05-13T09:18:42Z", resp.StartTime)
					assert.Equal(t, "2025-06-13T09:18:42Z", resp.EndTime)
				}
			} else {
				expectCode(t, doReq(t, r, "POST", "/translation/deepl/usage", req), tc.wantCode)
			}
		})
	}
	expectCode(t, doReq(t, newRouter("POST", "/translation/deepl/usage", getDeepLUsage(newTestDeps(defCfg()))), "POST", "/translation/deepl/usage", "invalid json"), 400)
}

func TestTranslationEndpoints_ResolveRedactedAndEdgeCases(t *testing.T) {
	t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
	var gotAuth, gotAnthropic string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotAnthropic = r.Header.Get("Authorization"), r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models", "/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o-mini"}]}`))
		case "/v2/usage":
			_, _ = w.Write([]byte(`{"character_count":100,"character_limit":500000}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(upstream.Close)
	cfg := defCfg()
	tr := &cfg.Metadata.Translation
	tr.OpenAI.APIKey, tr.OpenAICompatible.APIKey, tr.Anthropic.APIKey, tr.DeepL.APIKey = "real-openai-key", "real-compat-key", "real-anthropic-key", "real-deepl-key"
	deps := newTestDeps(cfg)
	r := gin.New()
	r.POST("/translation/models", getTranslationModels(deps))
	r.POST("/translation/deepl/usage", getDeepLUsage(deps))
	for _, tc := range []struct {
		path, want string
		body       any
		hdr        *string
	}{
		{"/translation/models", "Bearer real-openai-key", contracts.TranslationModelsRequest{Provider: "openai", BaseURL: upstream.URL, APIKey: rv}, &gotAuth},
		{"/translation/models", "Bearer real-compat-key", contracts.TranslationModelsRequest{Provider: "openai-compatible", BaseURL: upstream.URL, APIKey: rv}, &gotAuth},
		{"/translation/models", "real-anthropic-key", contracts.TranslationModelsRequest{Provider: "anthropic", BaseURL: upstream.URL, APIKey: rv}, &gotAnthropic},
		{"/translation/deepl/usage", "DeepL-Auth-Key real-deepl-key", DeepLUsageRequest{Mode: "free", BaseURL: upstream.URL, APIKey: rv}, &gotAuth},
	} {
		expectCode(t, doReq(t, r, "POST", tc.path, tc.body), 200)
		assert.Equal(t, tc.want, *tc.hdr)
	}
	assert.Empty(t, resolveTranslationAPIKey(nil, "openai", rv))
	assert.Empty(t, resolveTranslationAPIKey(&core.APIDeps{CoreDeps: &commandutil.CoreDeps{}}, "openai", rv))
	assert.Empty(t, resolveTranslationAPIKey(deps, "unknown", rv))
	assert.Equal(t, "plain-key", resolveTranslationAPIKey(deps, "openai", " plain-key "))

	trunc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, `{"data":`)
	}))
	t.Cleanup(trunc.Close)
	for _, fn := range []func() error{
		func() error { _, e := fetchOpenAICompatibleModels(t.Context(), trunc.URL, "k"); return e },
		func() error { _, e := fetchAnthropicModels(t.Context(), trunc.URL, "k"); return e },
		func() error { _, e := fetchDeepLUsage(t.Context(), trunc.URL, "k"); return e },
	} {
		require.ErrorIs(t, fn(), io.ErrUnexpectedEOF)
	}
	for _, err := range []error{
		func() error { _, e := fetchAnthropicModels(context.Background(), "http://%invalid", "k"); return e }(),
		func() error { _, e := fetchDeepLUsage(context.Background(), "http://%invalid", "k"); return e }(),
	} {
		require.Error(t, err)
	}
	for _, tc := range []struct{ body, want string }{{`not json`, "invalid upstream response payload"}, {`{"data":[]}`, "no models found"}} {
		_, err := fetchAnthropicModels(context.Background(), newStub(t, 200, tc.body).URL, "k")
		require.ErrorContains(t, err, tc.want)
	}
	gotModels, err := fetchAnthropicModels(t.Context(), newStub(t, 200, `{"data":[{"id":" "},{"id":"model-b"},{"id":"model-a"},{"id":"model-a"},{"id":""}]}`).URL, "k")
	require.NoError(t, err)
	require.Equal(t, []string{"model-a", "model-b"}, gotModels)
	_, err = fetchDeepLUsage(context.Background(), newStub(t, 200, `not json`).URL, "k")
	require.ErrorContains(t, err, "invalid deepl usage response")

	t.Run("deepl pro default url", func(t *testing.T) {
		orig := http.DefaultTransport
		t.Cleanup(func() { http.DefaultTransport = orig })
		var reqs atomic.Int64
		http.DefaultTransport = rtFunc(func(r *http.Request) (*http.Response, error) {
			reqs.Add(1)
			assert.Equal(t, "https://api.deepl.com/v2/usage", r.URL.String())
			assert.Equal(t, "DeepL-Auth-Key test-key", r.Header.Get("Authorization"))
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"character_count":100,"character_limit":500000}`)), Request: r}, nil
		})
		resp := doExpect[DeepLUsageResponse](t, newRouter("POST", "/deepl/usage", getDeepLUsage(newTestDeps(defCfg()))), "POST", "/deepl/usage", DeepLUsageRequest{Mode: "pro", APIKey: "test-key"}, 200)
		assert.Equal(t, int64(100), resp.CharacterCount)
		assert.Equal(t, int64(1), reqs.Load())
	})
}

func TestTranslationAndFlareSolverr_SSRFAndRedirects(t *testing.T) {
	t.Setenv(proxyTrustedCIDRsEnv, "")
	internal := newStub(t, 500, "SUPER_SECRET_INTERNAL_TOKEN_12345")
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

	deps := newTestDeps(defCfg())
	r := gin.New()
	r.POST("/models", getTranslationModels(deps))
	r.POST("/deepl", getDeepLUsage(deps))
	for _, bad := range []string{"://bad-url", "https://api.example.com?foo=bar", "https://api.example.com#frag", "https://user:pass@api.example.com"} {
		expectCode(t, doReq(t, r, "POST", "/deepl", `{"mode":"free","base_url":"`+bad+`","api_key":"k"}`), 400)
		expectCode(t, doReq(t, r, "POST", "/models", `{"provider":"openai","base_url":"`+bad+`","api_key":"k"}`), 400)
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ftp/models":
			http.Redirect(w, r, "ftp://example.com/file", 302)
		case "/loop/models":
			http.Redirect(w, r, srv.URL+"/loop/models", 302)
		case "/once/models":
			http.Redirect(w, r, srv.URL+"/final/models", 302)
		case "/final/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"ok-model"}]}`))
		}
	}))
	t.Cleanup(srv.Close)
	_, err = fetchOpenAICompatibleModels(context.Background(), srv.URL+"/ftp", "k")
	require.ErrorContains(t, err, "non-http(s) redirect scheme")
	_, err = fetchOpenAICompatibleModels(context.Background(), srv.URL+"/loop", "k")
	require.ErrorContains(t, err, "too many redirects")
	got, err := fetchOpenAICompatibleModels(context.Background(), srv.URL+"/once", "k")
	require.NoError(t, err)
	assert.Equal(t, []string{"ok-model"}, got)
}

func TestConfigHandlers_UpdateRaceValidationAndRoutes(t *testing.T) {
	t.Run("concurrent update and reload", func(t *testing.T) {
		deps := testkit.CreateTestDeps(t, defCfg(), t.TempDir()+"/config.yaml")
		r := gin.New()
		r.PUT("/config", updateConfig(testkit.GetTestRuntime(deps)))
		r.GET("/config", getConfig(deps))
		var wg sync.WaitGroup
		for i := range 10 {
			wg.Add(2)
			go func() { defer wg.Done(); expectCode(t, doReq(t, r, "GET", "/config", nil), 200) }()
			go func(port int) {
				defer wg.Done()
				cfg := defCfg()
				cfg.Server.Host, cfg.Server.Port = "0.0.0.0", 8080+port
				assert.Contains(t, []int{200, 400, 500}, doReq(t, r, "PUT", "/config", cfg).Code)
			}(i)
		}
		wg.Wait()
	})

	t.Run("invalid payloads oversized bodies and lock ordering", func(t *testing.T) {
		cfg, cf := defCfg(), filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, config.Save(cfg, cf))
		rt := core.NewAPIRuntime(testkit.CreateTestDeps(t, cfg, cf))
		t.Cleanup(rt.Shutdown)
		rt.SetConfig(cfg)
		rt.EnsureRuntime()
		rCfg := newRouter("PUT", "/api/v1/config", updateConfig(rt))
		deeplCfg := defCfg()
		deeplCfg.Metadata.Translation.Enabled, deeplCfg.Metadata.Translation.Provider, deeplCfg.Metadata.Translation.DeepL.APIKey = true, "deepl", ""
		for _, tc := range []struct{ body, sub string }{
			{"{invalid-json", "Invalid configuration format"},
			{"{}", ""},
			{string(mustJSON(t, deeplCfg)), "metadata.translation.deepl.api_key is required when provider=deepl"},
		} {
			w := expectCode(t, doReq(t, rCfg, "PUT", "/api/v1/config", tc.body), 400)
			if tc.sub != "" {
				assert.Contains(t, w.Body.String(), tc.sub)
			}
		}
		assert.Equal(t, configInvalidCode, doExpect[contracts.ErrorResponse](t, newRouter("PUT", "/api/v1/config/security", updateSecurityConfig(rt)), "PUT", "/api/v1/config/security", `{"allowed_directories":["`+strings.Repeat("a", maxSecurityConfigBodySize+1024)+`"],"denied_directories":[],"allow_unc":false,"allowed_unc_servers":[]}`, 413).Code)
		assert.Equal(t, configInvalidCode, doExpect[contracts.ErrorResponse](t, rCfg, "PUT", "/api/v1/config", `{"system":{"temp_dir":"`+strings.Repeat("a", maxConfigBodySize+1024)+`"}}`, 413).Code)

		body := &blockingBodyReader{data: []byte("{invalid json"), reading: make(chan struct{}), release: make(chan struct{})}
		reqDone := make(chan int, 1)
		go func() { reqDone <- doReq(t, rCfg, "PUT", "/api/v1/config", body).Code }()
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
		assert.Equal(t, 400, <-reqDone)
	})

	t.Run("scrapers health and route registration", func(t *testing.T) {
		assert.Empty(t, doExpect[contracts.AvailableScrapersResponse](t, newRouter("GET", "/scrapers", getAvailableScrapers(testkit.GetTestRuntime(newTestDeps(defCfg(), withRegistry(newTestRegistry()))))), "GET", "/scrapers", nil, 200).Scrapers)
		reg := newTestRegistry(testkit.NewMockScraperWithResults("r18dev", true, nil, nil))
		h := doExpect[contracts.HealthResponse](t, newRouter("GET", "/health", healthCheck(newTestDeps(defCfg(), withRegistry(reg)))), "GET", "/health", nil, 200)
		assert.Equal(t, "ok", h.Status)
		assert.Contains(t, h.Scrapers, "r18dev")
		assert.Equal(t, version.Short(), h.Version)
		title, opts := scraperDisplayTitleAndOptionsFromLister(nil, "nonexistent_scraper", nil, nil)
		assert.Equal(t, "nonexistent_scraper", title)
		assert.NotEmpty(t, opts)
		title, opts = scraperDisplayTitleAndOptionsFromLister(nil, "r18dev", nil, nil)
		assert.NotEmpty(t, title)
		assert.NotEmpty(t, opts)
		assert.NotPanics(t, func() { RegisterCoreRoutes(gin.New(), testkit.GetTestRuntime(&core.APIDeps{})) })
	})
}

func TestGetAvailableScrapers_ProfileOverrideAndNotFound(t *testing.T) {
	cfg := defCfg()
	cfg.Scrapers.Priority = []string{"r18dev", "dmm"}
	deps := testkit.CreateTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	require.NoError(t, rt.ReloadConfig(cfg))
	disabled, enabled, prio := false, true, []string{"dmm", "r18dev"}
	m, err := profile.EncodeModel(&profile.Profile{
		ID: "prof-scrapers", Slug: "scrapers-custom", Name: "Scrapers Custom",
		Overrides: profile.ProfileOverrides{Scrapers: &profile.ScrapersOverride{
			Priority:  &prio,
			Overrides: map[string]*profile.ScraperSettingsOverride{"r18dev": {Enabled: &disabled}, "dmm": {Enabled: &enabled}},
		}},
	})
	require.NoError(t, err)
	require.NoError(t, deps.Repos.ProfileRepo.Create(context.Background(), m))
	require.NoError(t, deps.Repos.ProfileRepo.Create(context.Background(), &models.Profile{ID: "prof-scrapers-corrupt", Slug: "scrapers-corrupt", Name: "Scrapers Corrupt", Overrides: "{bad"}))
	r := newRouter("GET", "/scrapers", getAvailableScrapers(rt))
	profResp := doExpect[contracts.AvailableScrapersResponse](t, r, "GET", "/scrapers?profile_id=scrapers-custom", nil, 200)
	assert.Equal(t, "dmm", profResp.Scrapers[0].Name)
	assert.True(t, profResp.Scrapers[0].Enabled)
	assert.Equal(t, "r18dev", profResp.Scrapers[1].Name)
	assert.False(t, profResp.Scrapers[1].Enabled)
	assert.Equal(t, "r18dev", doExpect[contracts.AvailableScrapersResponse](t, r, "GET", "/scrapers", nil, 200).Scrapers[0].Name)
	expectCode(t, doReq(t, r, "GET", "/scrapers?profile_id=does-not-exist", nil), 404)
	expectCode(t, doReq(t, r, "GET", "/scrapers?profile_id=scrapers-corrupt", nil), 400)
}

func TestConfigUpdateServiceAndHelpers(t *testing.T) {
	assert.Nil(t, (&ConfigUpdateService{}).scraperResolver())
	assert.Nil(t, (&ConfigUpdateService{deps: &core.APIDeps{CoreDeps: &commandutil.CoreDeps{}}}).scraperResolver())
	cfg, cd := defCfg(), &commandutil.CoreDeps{}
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

	secrets := func(c *config.Config) []*string {
		tr := &c.Metadata.Translation
		return []*string{&c.Database.DSN, &tr.OpenAI.APIKey, &tr.DeepL.APIKey, &tr.Google.APIKey, &tr.OpenAICompatible.APIKey, &tr.Anthropic.APIKey}
	}
	wantVals := []string{"real-dsn-value", "real-openai-key", "real-deepl-key", "real-google-key", "real-oai-key", "real-anthropic-key"}
	oldCfg, newCfg := defCfg(), defCfg()
	for i, p := range secrets(oldCfg) {
		*p, *secrets(newCfg)[i] = wantVals[i], rv
	}
	oldCfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{"main": {Username: "real-user", Password: "real-pass", URL: "http://proxy.example.com:8080"}}
	oldCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"javstash": {APIKey: "real-javstash-key"}}
	newCfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{"main": {Username: rv, Password: rv, URL: "http://proxy.example.com:8080"}}
	newCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"javstash": {APIKey: rv}}
	cf := t.TempDir() + "/config.yaml"
	require.NoError(t, config.Save(oldCfg, cf))
	deps := testkit.CreateTestDeps(t, oldCfg, cf)
	require.NoError(t, NewConfigUpdateService(testkit.GetTestRuntime(deps), cf).ValidateAndApply(oldCfg, newCfg, nil))
	saved := deps.CoreDeps.GetConfig()
	for i, p := range secrets(saved) {
		assert.Equal(t, wantVals[i], *p)
	}
	assert.Equal(t, "real-user", saved.Scrapers.Proxy.Profiles["main"].Username)
	assert.Equal(t, "real-pass", saved.Scrapers.Proxy.Profiles["main"].Password)
	assert.Equal(t, "real-javstash-key", saved.Scrapers.Overrides["javstash"].APIKey)

	colOld, colNew, colCF := defCfg(), defCfg(), t.TempDir()+"/config.yaml"
	colNew.Server.Host = "0.0.0.0"
	require.NoError(t, config.Save(colOld, colCF))
	colDeps := testkit.CreateTestDeps(t, colOld, colCF)
	colDeps.CoreDeps.ScraperRegistry.Register(scraperutil.ScraperRegistration{Name: "proxy"})
	colSvc := NewConfigUpdateService(testkit.GetTestRuntime(colDeps), colCF)
	colSvc.saveSparse = func(*config.Config, string, config.SparseSaveContext) error { t.Fatal("must not save"); return nil }
	var valErr *validationError
	require.ErrorAs(t, colSvc.ValidateAndApply(colOld, colNew, nil), &valErr)
	assert.Contains(t, valErr.Error(), "collides with static config key")

	rd, next := newTestDeps(defCfg()), defCfg()
	require.NoError(t, reloadComponents(nil, rd, next))
	require.Same(t, next, rd.CoreDeps.GetConfig())
	old := defCfg()
	rd2 := newTestDeps(old)
	rt2 := core.NewAPIRuntime(rd2)
	require.ErrorContains(t, reloadComponents(rt2, rd2, nil), "config is nil")
	require.Same(t, old, rd2.CoreDeps.GetConfig())
	badLog := defCfg()
	badLog.Logging.Level = "not-a-log-level"
	require.NoError(t, reloadComponents(rt2, rd2, badLog))
	require.Same(t, badLog, rd2.CoreDeps.GetConfig())
}

func TestPreserveRedactedSecretsAndProfiles(t *testing.T) {
	preserveRedactedSecrets(nil, nil)
	preserveRedactedSecrets(nil, &config.Config{})
	preserveRedactedSecrets(&config.Config{}, nil)
	preserveRedactedProxyProfiles(nil, nil)
	np := map[string]models.ProxyProfile{"p1": {Username: rv}}
	preserveRedactedProxyProfiles(nil, np)
	assert.Equal(t, rv, np["p1"].Username)
	np2 := map[string]models.ProxyProfile{"p1": {Username: "new-user", Password: "new-pass"}, "p2": {Username: rv}}
	preserveRedactedProxyProfiles(map[string]models.ProxyProfile{"p1": {Username: "old-user", Password: "old-pass"}}, np2)
	assert.Equal(t, "new-user", np2["p1"].Username)
	assert.Equal(t, rv, np2["p2"].Username)

	old, next := defCfg(), defCfg()
	old.Database.DSN, next.Database.DSN = "file:test.db", rv
	old.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"nilold":   nil,
		"javstash": {APIKey: "real-api-key", Proxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"main": {URL: "http://old:8080", Username: "u", Password: "p"}}}, DownloadProxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"dl": {URL: "http://old-dl:9090", Username: "du", Password: "dp"}}}},
		"empty":    {}, "changed": {APIKey: "old-key"}, "absent": {APIKey: "gone"},
		"javlib": {Cookies: map[string]string{"cf_clearance": "real-clearance", "session": "real-session"}},
	}
	_ = old.Redact()
	next.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"nilold":   {APIKey: rv, Proxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"main": {Username: rv, Password: rv}}}, DownloadProxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"dl": {Username: rv, Password: rv}}}},
		"javstash": {APIKey: rv, Proxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"main": {URL: "http://new:8080", Username: rv, Password: rv}}}, DownloadProxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"dl": {URL: "http://new-dl:9090", Username: rv, Password: rv}}}},
		"empty":    {Proxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"main": {Username: rv}}}, DownloadProxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"dl": {Username: rv}}}},
		"changed":  {APIKey: "new-key"}, "nilnew": nil,
		"javlib": {Cookies: map[string]string{"cf_clearance": rv, "session": "new-session", "added": rv}},
	}
	preserveRedactedSecrets(old, next)
	ov := next.Scrapers.Overrides
	assert.Equal(t, "file:test.db", next.Database.DSN)
	assert.Equal(t, rv, ov["nilold"].APIKey)
	assert.Equal(t, rv, ov["nilold"].Proxy.Profiles["main"].Username)
	assert.Equal(t, "real-api-key", ov["javstash"].APIKey)
	assert.Equal(t, "u", ov["javstash"].Proxy.Profiles["main"].Username)
	assert.Equal(t, "dp", ov["javstash"].DownloadProxy.Profiles["dl"].Password)
	assert.Equal(t, rv, ov["empty"].Proxy.Profiles["main"].Username)
	assert.Equal(t, rv, ov["empty"].DownloadProxy.Profiles["dl"].Username)
	assert.Equal(t, "new-key", ov["changed"].APIKey)
	assert.Equal(t, "real-clearance", ov["javlib"].Cookies["cf_clearance"])
	assert.Equal(t, "new-session", ov["javlib"].Cookies["session"])
	assert.Equal(t, rv, ov["javlib"].Cookies["added"])
	_, ok := next.Scrapers.UserOverride("absent")
	assert.False(t, ok)

	oldProfiles := map[string]models.ProxyProfile{
		"encoded": {URL: "http://alice:secret@proxy.example.com:8080"}, "decoded": {URL: "http://bob:pass@proxy2.example.com:8080"},
		"bare": {URL: "user:pass@proxy3.example.com:8080"}, "changed": {URL: "http://carol:old@proxy4.example.com:8080"},
		"empty": {URL: ""}, "invalid": {URL: "http://dave:pw@proxy5.example.com:8080"},
	}
	newProfiles := map[string]models.ProxyProfile{
		"encoded": {URL: oldProfiles["encoded"].Redact().URL}, "decoded": {URL: "http://" + rv + ":" + rv + "@proxy2.example.com:8080"},
		"bare": {URL: rv}, "changed": {URL: "http://carol:newpass@proxy4.example.com:8080"}, "empty": {URL: ""}, "invalid": {URL: "://bad-url"},
	}
	preserveRedactedProxyProfiles(oldProfiles, newProfiles)
	for k, want := range map[string]string{
		"encoded": "http://alice:secret@proxy.example.com:8080", "decoded": "http://bob:pass@proxy2.example.com:8080",
		"bare": "user:pass@proxy3.example.com:8080", "changed": "http://carol:newpass@proxy4.example.com:8080",
		"empty": "", "invalid": "://bad-url",
	} {
		assert.Equal(t, want, newProfiles[k].URL, k)
	}
}

func TestUpdateSecurityConfig(t *testing.T) {
	newSec := func(initial *config.Config, cf string) (*core.APIDeps, *gin.Engine) {
		deps := testkit.CreateTestDeps(t, initial, cf)
		return deps, newRouter("PUT", "/config/security", updateSecurityConfig(testkit.GetTestRuntime(deps)))
	}
	initial := defCfg()
	initial.Server.Host, initial.Server.Port = "1.2.3.4", 9999
	initial.API.Security = config.SecurityConfig{AllowedDirectories: []string{"/old"}, DeniedDirectories: []string{"/tmp"}, AllowedUNCServers: []string{`\\oldserver\share`}, MaxFilesPerScan: 500}
	deps, r := newSec(initial, t.TempDir()+"/config.yaml")
	resp := doExpect[securityResponse](t, r, "PUT", "/config/security", SecurityUpdateRequest{AllowedDirectories: []string{"/videos", "/media"}, DeniedDirectories: []string{"/etc"}, AllowUNC: true, AllowedUNCServers: []string{`\\nas\share`}}, 200)
	assert.Equal(t, []string{"/videos", "/media"}, resp.Security.AllowedDirectories)
	assert.True(t, resp.Security.AllowUNC)
	saved := deps.CoreDeps.GetConfig()
	assert.Equal(t, 500, saved.API.Security.MaxFilesPerScan)
	assert.Equal(t, "1.2.3.4", saved.Server.Host)
	assert.Equal(t, 9999, saved.Server.Port)
	expectCode(t, doReq(t, r, "PUT", "/config/security", SecurityUpdateRequest{AllowedDirectories: []string{}}), 200)
	assert.Empty(t, deps.CoreDeps.GetConfig().API.Security.AllowedDirectories)

	badInit := defCfg()
	badInit.API.Security = config.SecurityConfig{AllowedDirectories: []string{"/keep"}, DeniedDirectories: []string{"/deny"}, AllowedUNCServers: []string{`\\srv\share`}}
	badDeps, badR := newSec(badInit, t.TempDir()+"/config.yaml")
	for _, tc := range []struct{ body, want string }{
		{"not json", "Invalid security configuration format"},
		{`{"allowed_directories":"not-an-array","denied_directories":[],"allow_unc":false,"allowed_unc_servers":[]}`, "Invalid security configuration format"},
		{`{"denied_directories":[],"allow_unc":false,"allowed_unc_servers":[]}`, "Missing required field"},
		{`{"allowed_directories":[],"allow_unc":false,"allowed_unc_servers":[]}`, "Missing required field"},
		{`{"allowed_directories":[],"denied_directories":[],"allowed_unc_servers":[]}`, "Missing required field"},
		{`{"allowed_directories":[],"denied_directories":[],"allow_unc":false}`, "Missing required field"},
		{`{"allow_unc":true}`, "Missing required field"},
	} {
		expectCode(t, doReq(t, badR, "PUT", "/config/security", tc.body), 400, tc.want)
	}
	expectCode(t, doReq(t, badR, "PUT", "/config/security", errBody{errors.New("synthetic read failure")}), 400)
	assert.Equal(t, []string{"/keep"}, badDeps.CoreDeps.GetConfig().API.Security.AllowedDirectories)

	validDir, rootLink := t.TempDir(), filepath.Join(t.TempDir(), "rootlink")
	require.NoError(t, os.Symlink("/", rootLink))
	for _, dirs := range [][]string{{"/"}, {rootLink}} {
		expectCode(t, doReq(t, badR, "PUT", "/config/security", SecurityUpdateRequest{AllowedDirectories: dirs}), 400, "resolves to filesystem root")
	}
	expectCode(t, doReq(t, badR, "PUT", "/config/security", SecurityUpdateRequest{AllowedDirectories: []string{"", "  ", validDir}}), 200)
	assert.Equal(t, []string{"", "  ", validDir}, badDeps.CoreDeps.GetConfig().API.Security.AllowedDirectories)

	origAbs := filepathAbs
	filepathAbs = func(string) (string, error) { return "", errors.New("abs fail") }
	expectCode(t, doReq(t, badR, "PUT", "/config/security", SecurityUpdateRequest{AllowedDirectories: []string{"/valid/path"}}), 400, "could not be resolved to an absolute path")
	filepathAbs = origAbs

	blocker := filepath.Join(t.TempDir(), "not_a_dir")
	require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o644))
	_, rErr := newSec(defCfg(), filepath.Join(blocker, "config.yaml"))
	wErr := expectCode(t, doReq(t, rErr, "PUT", "/config/security", SecurityUpdateRequest{AllowedDirectories: []string{"/videos"}}), 500)
	assert.True(t, strings.Contains(wErr.Body.String(), "Failed to save configuration") || strings.Contains(wErr.Body.String(), "Failed to load disk config"))

	allowedDir, diskCfg, cf := t.TempDir(), defCfg(), t.TempDir()+"/config.yaml"
	diskCfg.Logging.Level = "info"
	require.NoError(t, config.Save(diskCfg, cf))
	runtimeCfg := diskCfg.Clone()
	runtimeCfg.Logging.Level = "debug"
	rt := testkit.GetTestRuntime(testkit.CreateTestDeps(t, runtimeCfg, cf))
	rt.SetInitialConfigs(runtimeCfg, diskCfg)
	expectCode(t, doReq(t, newRouter("PUT", "/config/security", updateSecurityConfig(rt)), "PUT", "/config/security", SecurityUpdateRequest{AllowedDirectories: []string{allowedDir}}), 200)
	reloaded, err := config.Load(cf)
	require.NoError(t, err)
	assert.Equal(t, "info", reloaded.Logging.Level)
	assert.Equal(t, []string{allowedDir}, reloaded.API.Security.AllowedDirectories)
}

func TestJavLibraryNameOverrides_CRUDAndValidation(t *testing.T) {
	h, r := noFixture(t, defCfg())
	w := expectCode(t, doReq(t, r, "GET", noURL+"aa6sc", ""), 200)
	require.JSONEq(t, `{"rule":null}`, w.Body.String())
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.Equal(t, &origRule, doExpect[JavLibraryNameOverrideResponse](t, r, "PUT", noURL+"aa6sc", noBody(t, origRule, nil), 200).Rule)
	cfg, err := config.Load(h.updates.configFile)
	require.NoError(t, err)
	for _, c := range []*config.Config{cfg, h.updates.rt.DiskConfigSnapshot(), h.updates.deps.CoreDeps.GetConfig()} {
		require.Equal(t, &origRule, savedNameOverride(c, "aa6sc"))
	}
	rev := scraperconfig.ActressNameOverride{SourceName: origRule.SourceName, FirstName: origRule.LastName, LastName: origRule.FirstName}
	expectCode(t, doReq(t, r, "PUT", noURL+"aa6sc", noBody(t, rev, &origRule)), 200)
	h.updates.rt.SetInitialConfigs(cfg.Clone(), nil)
	require.Equal(t, &rev, doExpect[JavLibraryNameOverrideResponse](t, r, "GET", noURL+"aa6sc", "", 200).Rule)

	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{"invalid", `{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto"}`, "", 400},
		{"no src", `{"first_name":"Shiori","last_name":"Yorimoto","expected_rule":null}`, "", 400},
		{"extra", `{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":null,"enabled":true}`, "", 400},
		{"extra exp", `{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","secret":"x"}}`, "", 400},
		{"bool exp", `{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":false}`, "", 400},
		{"empty exp", `{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":{}}`, "", 400},
		{"null", `null`, "", 400}, {"arr", `[]`, "", 400}, {"open", `{`, "", 400},
		{"trailing", noBody(t, origRule, nil) + `{}`, "", 400},
		{"too large", strings.Repeat(" ", nameOverrideBodyLimit) + noBody(t, origRule, nil), "", 413},
		{"dup exp", `{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":null,"expected_rule":null}`, "", 400},
		{"dup src", `{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":{"source_name":"Yorimoto Shiori","source_name":"Shiori Yorimoto","first_name":"Shiori","last_name":"Yorimoto"}}`, "", 400},
		{"bad type", `{"source_name":42,"first_name":"Shiori","last_name":"Yorimoto","expected_rule":{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto"}}`, "Invalid name correction format", 400},
		{"truncated", `{"source_name":"Yorimoto Shiori","first_name":`, "Provide source_name, first_name, last_name and explicit expected_rule only", 400},
	} {
		c := defCfg()
		if tc.want != "" {
			c.Scrapers.Overrides = map[string]*models.ScraperSettings{"javlibrary": {ActressNameOverrides: scraperconfig.ActressNameOverrides{"aa6sc": origRule}}}
		}
		hf, rf := noFixture(t, c)
		before, err := os.ReadFile(hf.updates.configFile)
		require.NoError(t, err)
		wf := expectCode(t, doReq(t, rf, "PUT", noURL+"aa6sc", tc.body), tc.status)
		if tc.want != "" {
			require.Contains(t, wf.Body.String(), "NAME_OVERRIDE_INVALID")
			require.Contains(t, wf.Body.String(), tc.want)
		}
		after, err := os.ReadFile(hf.updates.configFile)
		require.NoError(t, err)
		require.Equal(t, before, after)
	}

	_, vr := noFixture(t, defCfg())
	for _, id := range []string{"aa-6sc", "aa_6sc", "a.b", strings.Repeat("x", 65), "%20", "%E6%97%A5"} {
		for _, m := range []string{"GET", "PUT"} {
			expectCode(t, doReq(t, vr, m, noURL+id, noBody(t, origRule, nil)), 400)
		}
	}
	for _, rule := range []scraperconfig.ActressNameOverride{
		{SourceName: "水卜 さくら", FirstName: "さくら", LastName: "水卜"},
		{SourceName: "Tiara", FirstName: "Tiara"}, {SourceName: "Tia ra", FirstName: "Tia", LastName: "Other"},
		{SourceName: "Yorimoto Shiori", FirstName: "shiori", LastName: "Yorimoto"}, {SourceName: "Yorimoto Shiori", FirstName: " ", LastName: "Yorimoto"},
		{SourceName: "Yori\x00moto Shiori", FirstName: "Shiori", LastName: "Yori\x00moto"},
		{SourceName: strings.Repeat("x", nameOverrideFieldLimit) + " Shiori", FirstName: "Shiori", LastName: strings.Repeat("x", nameOverrideFieldLimit)},
	} {
		expectCode(t, doReq(t, vr, "PUT", noURL+"aa6sc", noBody(t, rule, nil)), 400)
	}
	for _, id := range []string{"A", strings.Repeat("9", 64)} {
		_, rr := noFixture(t, defCfg())
		expectCode(t, doReq(t, rr, "PUT", noURL+id, noBody(t, origRule, nil)), 200)
	}
}

func TestJavLibraryNameOverrides_ConcurrencyRollbackAndReload(t *testing.T) {
	t.Run("stale and concurrent writes", func(t *testing.T) {
		h, r := noFixture(t, defCfg())
		body, start, statuses := noBody(t, origRule, nil), make(chan struct{}), make(chan int, 2)
		var wg sync.WaitGroup
		for range 2 {
			wg.Add(1)
			go func() { defer wg.Done(); <-start; statuses <- doReq(t, r, "PUT", noURL+"aa6sc", body).Code }()
		}
		close(start)
		wg.Wait()
		close(statuses)
		var got []int
		for s := range statuses {
			got = append(got, s)
		}
		require.ElementsMatch(t, []int{200, 409}, got)
		stale := origRule
		stale.SourceName = "Shiori Yorimoto"
		expectCode(t, doReq(t, r, "PUT", noURL+"aa6sc", noBody(t, origRule, &stale)), 409)
		expectCode(t, doReq(t, r, "PUT", noURL+"missing", noBody(t, origRule, &origRule)), 409)
		require.Equal(t, &origRule, savedNameOverride(h.updates.rt.DiskConfigSnapshot(), "aa6sc"))

		h2, r2 := noFixture(t, defCfg())
		st2 := make(chan int, 2)
		for _, id := range []string{"first", "second"} {
			wg.Add(1)
			go func() { defer wg.Done(); st2 <- doReq(t, r2, "PUT", noURL+id, body).Code }()
		}
		wg.Wait()
		close(st2)
		for s := range st2 {
			require.Equal(t, 200, s)
		}
		saved, err := config.Load(h2.updates.configFile)
		require.NoError(t, err)
		require.Equal(t, &origRule, savedNameOverride(saved, "first"))
		require.Equal(t, &origRule, savedNameOverride(saved, "second"))
	})

	t.Run("failure rollback and disk checks", func(t *testing.T) {
		for _, tc := range []struct {
			kind, wantSub               string
			wantCode, wantSaves, wantRl int
		}{
			{"persist", "", 500, 1, 0}, {"validation", "", 400, 0, 0},
			{"reload", "NAME_OVERRIDE_RELOAD_FAILED", 500, 2, 1}, {"rollback", "NAME_OVERRIDE_ROLLBACK_FAILED", 500, 2, 1},
		} {
			h, r := noFixture(t, defCfg())
			origBytes, err := os.ReadFile(h.updates.configFile)
			require.NoError(t, err)
			save, saves, reloads := h.updates.saveSparse, 0, 0
			secretErr := errors.New("private-password /private/config.yaml")
			h.updates.saveSparse = func(c *config.Config, p string, ctx config.SparseSaveContext) error {
				saves++
				if tc.kind == "persist" || (tc.kind == "rollback" && saves == 2) {
					return secretErr
				}
				return save(c, p, ctx)
			}
			h.updates.reload = func(*core.APIRuntime, *core.APIDeps, *config.Config) error { reloads++; return secretErr }
			if tc.kind == "validation" {
				h.updates.finalize = func(*config.ScrapersConfig, models.ScraperConfigResolverInterface) error { return secretErr }
			}
			w := expectCode(t, doReq(t, r, "PUT", noURL+"aa6sc", noBody(t, origRule, nil)), tc.wantCode)
			require.NotContains(t, w.Body.String(), "private-password")
			require.NotContains(t, w.Body.String(), "/private/config.yaml")
			require.Nil(t, savedNameOverride(h.updates.rt.DiskConfigSnapshot(), "aa6sc"))
			require.Equal(t, tc.wantSaves, saves)
			require.Equal(t, tc.wantRl, reloads)
			if tc.wantSub != "" {
				require.Contains(t, w.Body.String(), tc.wantSub)
			} else {
				after, _ := os.ReadFile(h.updates.configFile)
				require.Equal(t, origBytes, after)
			}
		}

		h, r := noFixture(t, defCfg())
		h.updates.rt.SetInitialConfigs(h.updates.deps.CoreDeps.GetConfig(), nil)
		h.updates.configFile = t.TempDir()
		for _, m := range []string{"GET", "PUT"} {
			expectCode(t, doReq(t, r, m, noURL+"aa6sc", noBody(t, origRule, nil)), 500, "NAME_OVERRIDE_CONFIG_UNAVAILABLE")
		}
		expectCode(t, doReq(t, r, "PUT", noURL+"aa6sc", errBody{errors.New("private read failure")}), 400)

		for _, change := range []func(*javLibraryNameOverrides, *config.Config){
			func(h *javLibraryNameOverrides, d *config.Config) {
				ch := origRule
				ch.FirstName, ch.LastName = ch.LastName, ch.FirstName
				d.Scrapers.Overrides["javlibrary"].ActressNameOverrides["aa6sc"] = ch
				require.NoError(t, config.Save(d, h.updates.configFile))
			},
			func(h *javLibraryNameOverrides, d *config.Config) {
				ch := origRule
				ch.SourceName = " Yorimoto Shiori "
				d.Scrapers.Overrides["javlibrary"].ActressNameOverrides["aa6sc"] = ch
				require.NoError(t, config.Save(d, h.updates.configFile))
			},
			func(h *javLibraryNameOverrides, _ *config.Config) {
				require.NoError(t, os.Remove(h.updates.configFile))
			},
			func(h *javLibraryNameOverrides, _ *config.Config) {
				require.NoError(t, os.WriteFile(h.updates.configFile, []byte("private: [invalid yaml"), 0o600))
			},
			func(h *javLibraryNameOverrides, _ *config.Config) { h.updates.configFile = t.TempDir() },
		} {
			cfg := defCfg()
			cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"javlibrary": {ActressNameOverrides: scraperconfig.ActressNameOverrides{"aa6sc": origRule}}}
			hc, rc := noFixture(t, cfg)
			change(hc, cfg.Clone())
			for _, m := range []string{"GET", "PUT"} {
				w := expectCode(t, doReq(t, rc, m, noURL+"aa6sc", noBody(t, origRule, &origRule)), 500, "NAME_OVERRIDE_CONFIG_UNAVAILABLE")
				require.NotContains(t, w.Body.String(), "private")
			}
		}
	})

	t.Run("reloads active scraper", func(t *testing.T) {
		var reqs atomic.Int32
		var unexpected atomic.Bool
		var fixture *httptest.Server
		fixture = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqs.Add(1)
			if r.Host != fixture.Listener.Addr().String() || r.Method != "GET" || r.URL.Path != "/en/vl_searchbyid.php" || r.URL.Query().Get("keyword") != "TEST-001" {
				unexpected.Store(true)
				http.Error(w, "unexpected", 400)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><title>TEST-001 Fixture - JAVLibrary</title></head><body><div id="video_info"></div><span class="star"><a href="vl_star.php?s=aa6sc">Yorimoto Shiori</a></span></body></html>`))
		}))
		fixture.Start()
		t.Cleanup(fixture.Close)
		cfg := defCfg()
		require.NoError(t, json.Unmarshal([]byte(`{"scrapers":{"priority":["javlibrary"],"javlibrary":{"enabled":true,"language":"en","base_url":"http://www.javlibrary.com","rate_limit":0,"retry_count":0,"timeout":2}}}`), cfg))
		h, r := noFixture(t, cfg)
		h.updates.reload = reloadComponents
		expectCode(t, doReq(t, r, "PUT", noURL+"aa6sc", noBody(t, origRule, nil)), 200)
		check := func() {
			t.Helper()
			reg := h.updates.deps.CoreDeps.GetRegistry()
			loaded, ok := reg.GetInstance("javlibrary")
			require.True(t, ok)
			settings := loaded.Config().Clone()
			settings.BaseURL = fixture.URL
			ctor, ok := reg.GetScraperConstructor("javlibrary")
			require.True(t, ok)
			inst, err := ctor(scraperutil.ScraperDeps{Settings: settings})
			require.NoError(t, err)
			reg.RegisterInstance(inst)
			require.NoError(t, loaded.Close())
			res, err := inst.Search(t.Context(), "TEST-001")
			require.NoError(t, err)
			require.Equal(t, []models.ActressInfo{{FirstName: "Shiori", LastName: "Yorimoto"}}, res.Actresses)
			require.Equal(t, []models.CastNameProvenance{{Source: "javlibrary", SourceID: "aa6sc", DisplayName: "Yorimoto Shiori", State: models.CastNameUserCorrected}}, res.CastNameProvenance)
			all := h.updates.deps.CoreDeps.GetRegistry().GetAllInstances()
			t.Cleanup(func() {
				for _, s := range all {
					_ = s.Close()
				}
			})
		}
		check()
		disk, err := config.Load(h.updates.configFile)
		require.NoError(t, err)
		require.NoError(t, h.updates.rt.ReloadConfig(disk))
		check()
		require.False(t, unexpected.Load())
		require.EqualValues(t, 2, reqs.Load())
	})
}

func TestProxyEndpoints_AndBranches(t *testing.T) {
	stubPublicDNS(t)
	direct := func(u string) contracts.ProxyTestRequest {
		return contracts.ProxyTestRequest{Mode: "direct", TargetURL: u, Proxy: models.ProxyConfig{Enabled: true}}
	}
	t.Run("direct and flaresolverr success", func(t *testing.T) {
		target := newSSRFStub(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
		r, _ := newProxyRouter(t, proxyCfgWithURL(startForwardProxy(t).URL), nil)
		resp := doExpect[contracts.ProxyTestResponse](t, r, "POST", "/proxy/test", direct(target.URL), 200)
		assert.True(t, resp.Success)
		assert.Equal(t, "direct", resp.Mode)
		assert.Equal(t, 200, resp.StatusCode)

		fs := newSSRFStub(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"<html>ok</html>","cookies":[{"name":"cf","value":"abc"}],"userAgent":"ua"}}`))
		})
		rFS, _ := newProxyRouter(t, defCfg(), newTS(t))
		resp = doExpect[contracts.ProxyTestResponse](t, rFS, "POST", "/proxy/test", contracts.ProxyTestRequest{Mode: "flaresolverr", TargetURL: "https://javdb.com", FlareSolverr: models.FlareSolverrConfig{Enabled: true, URL: fs.URL}}, 200)
		assert.True(t, resp.Success)
		assert.Equal(t, "flaresolverr", resp.Mode)
		assert.Equal(t, fs.URL, resp.FlareSolverrURL)
		assert.NotEmpty(t, resp.VerificationToken)
	})

	t.Run("validation and error responses", func(t *testing.T) {
		r, _ := newProxyRouter(t, defCfg(), nil)
		for _, tc := range []struct{ body, want string }{
			{`{"mode":"invalid","proxy":{"enabled":true,"url":"http://proxy.example.com:8080"}}`, "Invalid proxy test request"},
			{`{"mode":`, "Invalid proxy test request"},
			{`{"mode":"direct","target_url":"ftp://example.com"}`, "target_url must be a valid http(s) URL"},
			{`{"mode":"direct","target_url":"","proxy":{"enabled":true}}`, "proxy.enabled=true and proxy profile with url are required"},
			{`{"mode":"direct","target_url":"https://example.com","proxy":{"enabled":false}}`, "proxy.enabled=true and proxy profile with url are required"},
			{`{"mode":"flaresolverr","target_url":"https://example.com","flaresolverr":{"enabled":false}}`, "flaresolverr.enabled=true and flaresolverr.url are required"},
			{`{"mode":"flaresolverr","target_url":"https://example.com","flaresolverr":{"enabled":true,"url":"","timeout":30}}`, "flaresolverr.enabled=true and flaresolverr.url are required"},
		} {
			expectCode(t, doReq(t, r, "POST", "/proxy/test", tc.body), 400, tc.want)
		}
		badTarget := newSSRFStub(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "blocked", 502) })
		rBad, _ := newProxyRouter(t, proxyCfgWithURL(startForwardProxy(t).URL), nil)
		resp := doExpect[contracts.ProxyTestResponse](t, rBad, "POST", "/proxy/test", direct(badTarget.URL), 200)
		assert.False(t, resp.Success)
		assert.Equal(t, 502, resp.StatusCode)
		assert.Contains(t, resp.Message, "returned status 502")

		rInv, _ := newProxyRouter(t, proxyCfgWithURL("http://[::1"), nil)
		assert.Contains(t, doExpect[contracts.ProxyTestResponse](t, rInv, "POST", "/proxy/test", direct("https://example.com"), 200).Message, "failed to create proxy transport")

		closed := ssrffixture.NewServer(t, http.NotFoundHandler())
		closed.Close()
		rCl, _ := newProxyRouter(t, proxyCfgWithURL(closed.URL), nil)
		resp = doExpect[contracts.ProxyTestResponse](t, rCl, "POST", "/proxy/test", direct(closed.URL), 200)
		assert.False(t, resp.Success)
		assert.Contains(t, resp.Message, "direct proxy request failed")
		assert.Contains(t, strings.ToLower(resp.Message), "refused")

		var connects atomic.Int64
		nonProxy := newSSRFStub(t, func(w http.ResponseWriter, r *http.Request) {
			connects.Add(1)
			assert.Equal(t, "CONNECT", r.Method)
			http.Error(w, "method not allowed", 405)
		})
		rNP, _ := newProxyRouter(t, proxyCfgWithURL(nonProxy.URL), nil)
		resp = doExpect[contracts.ProxyTestResponse](t, rNP, "POST", "/proxy/test", direct("https"+strings.TrimPrefix(nonProxy.URL, "http")), 200)
		assert.False(t, resp.Success)
		assert.Contains(t, resp.Message, "not a forward proxy")
		assert.Equal(t, int64(1), connects.Load())

		fsErr := newSSRFStub(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"error","message":"blocked"}`))
		})
		resp = doExpect[contracts.ProxyTestResponse](t, r, "POST", "/proxy/test", `{"mode":"flaresolverr","target_url":"https://example.com","flaresolverr":{"enabled":true,"url":"`+fsErr.URL+`","timeout":5}}`, 200)
		assert.False(t, resp.Success)
		assert.Contains(t, resp.Message, "flaresolverr request failed")
	})

	t.Run("ssrf block and helper functions", func(t *testing.T) {
		stubDNS(t, nil)
		r, _ := newProxyRouter(t, defCfg(), nil)
		expectCode(t, doReq(t, r, "POST", "/proxy/test", `{"mode":"direct","target_url":"http://127.0.0.1:8080","proxy":{"enabled":true}}`), 403)
		for u, ok := range map[string]bool{"https://example.com": true, "http://localhost:8080/path": true, "ftp://example.com": false, "https:///missing-host": false, "://bad-url": false} {
			assert.Equal(t, ok, isValidHTTPURL(u), u)
		}
		a := map[string]models.ProxyProfile{"test": {URL: "http://localhost:8080"}}
		assert.True(t, proxyProfilesEqual(a, map[string]models.ProxyProfile{"test": {URL: "http://localhost:8080"}}))
		for _, other := range []map[string]models.ProxyProfile{{}, {"test": {URL: "http://other:9090"}}, {"other": {URL: "http://localhost:8080"}}} {
			assert.False(t, proxyProfilesEqual(a, other))
		}
		assert.Contains(t, formatDirectProxyError(nil), "direct proxy request failed")
		assert.Contains(t, formatDirectProxyError(assert.AnError), "direct proxy request failed")
		ssrfMsg := formatDirectProxyError(errors.New(`proxyconnect tcp: SSRF blocked: 192.168.1.131 resolves to private/internal IP`))
		assert.Contains(t, ssrfMsg, proxyTrustedCIDRsEnv)
		assert.NotContains(t, ssrfMsg, "not a forward proxy")
		for _, tc := range []struct {
			cfg models.FlareSolverrConfig
			msg string
		}{{models.FlareSolverrConfig{Enabled: true}, "failed to create flaresolverr client"}, {models.FlareSolverrConfig{Enabled: false}, "not enabled"}} {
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
			initCfg := defCfg()
			if tc.preconfigured {
				initCfg.Scrapers.Proxy = newProxy
			}
			deps := testkit.CreateTestDeps(t, initCfg, filepath.Join(t.TempDir(), "config.yaml"))
			deps.CoreDeps.SetConfig(initCfg)
			deps.TokenStore = newTS(t)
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
			expectCode(t, doReq(t, newRouter("PUT", "/config", updateConfig(testkit.GetTestRuntime(deps))), "PUT", "/config", req), tc.code, tc.want)
		})
	}

	ts := newTS(t)
	deps := newTestDeps(defCfg(), func(d *core.APIDeps) { d.TokenStore = ts })
	next := defCfg()
	next.Scrapers.FlareSolverr.Enabled, next.Scrapers.FlareSolverr.URL = true, "http://127.0.0.1:8191/new"
	h, err := core.HashProxyConfig(next.Scrapers.FlareSolverr)
	require.NoError(t, err)
	tok, _, err := ts.Create("flaresolverr", h)
	require.NoError(t, err)
	wrong, _, err := ts.Create("global", h)
	require.NoError(t, err)
	for _, tc := range []struct{ tok, want string }{{"", "no test verification token"}, {"unknown", "invalid or expired"}, {wrong, "invalid or expired"}, {tok, ""}} {
		err := validateProxySaveConfig(deps, next, map[string]string{"flaresolverr": tc.tok})
		if tc.want == "" {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, tc.want)
		}
	}
	next.Scrapers.FlareSolverr.Timeout++
	require.ErrorContains(t, validateProxySaveConfig(deps, next, map[string]string{"flaresolverr": tok}), "invalid or expired")

	oldLeg, nextLeg := defCfg(), defCfg()
	oldLeg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, Profile: "primary"}
	depsLeg := newTestDeps(oldLeg, func(d *core.APIDeps) { d.TokenStore = newTS(t) })
	nextLeg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "primary"}
	require.NoError(t, validateProxySaveConfig(depsLeg, nextLeg, nil))
	nextLeg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, Profile: "replacement"}
	require.ErrorContains(t, validateProxySaveConfig(depsLeg, nextLeg, nil), "no test verification token")
	require.Equal(t, "primary", oldLeg.Scrapers.Proxy.Profile)
	require.Equal(t, "replacement", nextLeg.Scrapers.Proxy.Profile)
	require.ErrorContains(t, verifyChangedProxySettings(nil, map[string]string{"global": "tok"}, "global", "proxy", make(chan int)), "failed to hash proxy settings")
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
		require.Equal(t, tc.want, *resolveProxyTestProfile(persisted, tc.req), tc.name)
	}

	stubPublicDNS(t)
	for _, tc := range []struct {
		name                string
		requested, expected models.ProxyProfile
	}{
		{"both redacted", models.ProxyProfile{Username: rv, Password: rv}, models.ProxyProfile{Username: "saved-user", Password: "saved-password"}},
		{"new username", models.ProxyProfile{Username: "new-user", Password: rv}, models.ProxyProfile{Username: "new-user", Password: "saved-password"}},
		{"new password", models.ProxyProfile{Username: rv, Password: "new-password"}, models.ProxyProfile{Username: "saved-user", Password: "new-password"}},
		{"cleared", models.ProxyProfile{}, models.ProxyProfile{}},
		{"inherited", models.ProxyProfile{Username: rv, Password: rv}, models.ProxyProfile{Username: "saved-user", Password: "saved-password"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var wantPinned string
			var reqs atomic.Int64
			proxy := newSSRFStub(t, func(w http.ResponseWriter, r *http.Request) {
				reqs.Add(1)
				if r.Method != "GET" || !r.URL.IsAbs() || r.URL.String() != wantPinned {
					http.Error(w, "unexpected", 400)
					return
				}
				wantAuth := ""
				if tc.expected.Username != "" || tc.expected.Password != "" {
					wantAuth = "Basic " + base64.StdEncoding.EncodeToString([]byte(tc.expected.Username+":"+tc.expected.Password))
				}
				if r.Header.Get("Proxy-Authorization") != wantAuth {
					w.WriteHeader(407)
					return
				}
				w.WriteHeader(200)
			})
			u, err := url.Parse(proxy.URL)
			require.NoError(t, err)
			wantPinned = "http://8.8.8.8:" + u.Port() + "/proxy-probe"
			cfg := defCfg()
			cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{
				"main":   {URL: "http://old-proxy:8080", Username: "saved-user", Password: "saved-password"},
				"backup": {URL: "http://backup:8080", Username: "backup-user", Password: "backup-password"},
			}}
			before, tokens := string(mustJSON(t, cfg.Scrapers.Proxy)), newTS(t)
			r, deps := newProxyRouter(t, cfg, tokens)
			reqP := tc.requested
			reqP.URL = proxy.URL
			rp := models.ProxyConfig{Enabled: true, Profile: "main", Profiles: map[string]models.ProxyProfile{"main": reqP, "backup": {URL: "http://backup:8080", Username: rv, Password: rv}}}
			if tc.name == "inherited" {
				rp.Profile, rp.DefaultProfile = "backup", "main"
				rp.Profiles["backup"] = models.ProxyProfile{URL: proxy.URL}
			}
			resp := doExpect[contracts.ProxyTestResponse](t, r, "POST", "/proxy/test", contracts.ProxyTestRequest{Mode: "direct", TargetURL: proxy.URL + "/proxy-probe", Proxy: rp}, 200)
			require.True(t, resp.Success, resp.Message)
			require.Equal(t, int64(1), reqs.Load())
			exp := tc.expected
			exp.URL = proxy.URL
			rp.Profile, rp.DefaultProfile = "", "main"
			rp.Profiles["main"], rp.Profiles["backup"] = exp, cfg.Scrapers.Proxy.Profiles["backup"]
			if tc.name == "inherited" {
				rp.Profiles["backup"] = models.ProxyProfile{URL: proxy.URL}
			}
			h, err := core.HashProxyConfig(rp)
			require.NoError(t, err)
			require.True(t, tokens.Validate(resp.VerificationToken, "global", h))
			saveCfg := cfg.Clone()
			saveCfg.Scrapers.Proxy = rp
			require.NoError(t, validateProxySaveConfig(deps, saveCfg, map[string]string{"global": resp.VerificationToken}))
			require.JSONEq(t, before, string(mustJSON(t, testkit.GetTestRuntime(deps).GetAPIConfig().ProxyConfig)))
		})
	}
}

func TestProxySecurity_SOCKS5PinningTokenFailuresAndLANOptIn(t *testing.T) {
	t.Run("SOCKS5 SSRF blocked and embedded creds restored", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = ln.Close() })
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
					hdr, ok := readExact(conn, 2)
					if !ok {
						return
					}
					_, _ = readExact(conn, int(hdr[1]))
					_, _ = conn.Write([]byte{0x05, 0x02})
					ah, ok := readExact(conn, 2)
					if !ok {
						return
					}
					u, _ := readExact(conn, int(ah[1]))
					pl, _ := readExact(conn, 1)
					p, _ := readExact(conn, int(pl[0]))
					mu.Lock()
					gotUser, gotPass = string(u), string(p)
					mu.Unlock()
					_, _ = conn.Write([]byte{0x01, 0x00})
					rh, _ := readExact(conn, 4)
					n := 4
					if rh[3] == 0x03 {
						l, _ := readExact(conn, 1)
						n = int(l[0])
					}
					_, _ = io.CopyN(io.Discard, conn, int64(n+2))
					_, _ = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
					if _, err := http.ReadRequest(bufio.NewReader(conn)); err != nil {
						return
					}
					_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"))
				}(c)
			}
		}()
		stubLocalDNS(t)
		t.Setenv(proxyTrustedCIDRsEnv, "")
		res := TestDirectProxy(context.Background(), "http://localhost/ip", &models.ProxyProfile{URL: "socks5://" + ln.Addr().String()}, "")
		require.False(t, res.Success)
		assert.Contains(t, res.Message, "SSRF blocked")
		assert.Zero(t, accepted.Load())

		t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
		cfg := proxyCfgWithURL("socks5://alice:secret@" + ln.Addr().String())
		r, _ := newProxyRouter(t, cfg, newTS(t))
		resp := doExpect[contracts.ProxyTestResponse](t, r, "POST", "/proxy/test", contracts.ProxyTestRequest{Mode: "direct", TargetURL: "http://localhost/ip", Proxy: cfg.Scrapers.Proxy.Redact()}, 200)
		require.True(t, resp.Success, resp.Message)
		mu.Lock()
		assert.Equal(t, "alice", gotUser)
		assert.Equal(t, "secret", gotPass)
		mu.Unlock()
		assert.NotEmpty(t, resp.VerificationToken)
	})

	t.Run("pins target IP on HTTP proxy and blocks socks5h private target", func(t *testing.T) {
		t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.0/8")
		stubLocalDNS(t)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = ln.Close() })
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
				if err != nil || strings.TrimSpace(l) == "" {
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
		stubPublicDNS(t)
		target := newSSRFStub(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
		cfg, tokens := proxyCfgWithURL(startForwardProxy(t).URL), &unavailableTokenStore{}
		r, _ := newProxyRouter(t, cfg, tokens)
		payload := contracts.ProxyTestRequest{Mode: "direct", TargetURL: target.URL, Proxy: models.ProxyConfig{Enabled: true}}
		res := doExpect[contracts.ProxyTestResponse](t, r, "POST", "/proxy/test", payload, 200)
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
		tokens2 := &unavailableTokenStore{}
		r2, _ := newProxyRouter(t, cfg, tokens2)
		res = doExpect[contracts.ProxyTestResponse](t, r2, "POST", "/proxy/test", payload, 200)
		require.True(t, res.Success)
		require.Empty(t, res.VerificationToken)
		require.Zero(t, tokens2.calls)
	})

	t.Run("private LAN proxy opt-in", func(t *testing.T) {
		localProxy := newStub(t, 200, "proxied-ok")
		stubLocalDNS(t)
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
		r, _ := newProxyRouter(t, defCfg(), newTS(t))
		pc := proxyCfgWithURL(localProxy.URL).Scrapers.Proxy
		resp := doExpect[contracts.ProxyTestResponse](t, r, "POST", "/proxy/test", contracts.ProxyTestRequest{Mode: "direct", TargetURL: "http://localhost:8080/ip", Proxy: pc}, 200)
		require.True(t, resp.Success, resp.Message)
		assert.NotEmpty(t, resp.VerificationToken)
		expectCode(t, doReq(t, r, "POST", "/proxy/test", contracts.ProxyTestRequest{Mode: "direct", TargetURL: "http://127.0.0.1:8080/internal", Proxy: pc}), 403)
		assert.Contains(t, TestDirectProxy(context.Background(), "http://127.0.0.1:8080/internal", &models.ProxyProfile{URL: "socks5://127.0.0.1:1080"}, "").Message, "SSRF blocked")
	})
}
