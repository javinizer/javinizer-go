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
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
)

func TestUpdateSecurityConfig_PersistsSecurityBlock(t *testing.T) {
	initial := config.DefaultConfig(nil, nil)
	initial.API.Security.AllowedDirectories = []string{"/old"}
	initial.API.Security.DeniedDirectories = []string{"/tmp"}
	initial.API.Security.AllowUNC = false
	initial.API.Security.AllowedUNCServers = []string{"\\\\oldserver\\share"}
	initial.API.Security.MaxFilesPerScan = 500

	tempConfigFile := t.TempDir() + "/config.yaml"
	coreDeps := createTestDeps(t, initial, tempConfigFile)
	deps := systemDepsFromCore(coreDeps)

	router := newTestRouter(http.MethodPut, "/config/security", updateSecurityConfig(testkit.GetTestRuntime(deps)))

	body, err := json.Marshal(SecurityUpdateRequest{
		AllowedDirectories: []string{"/videos", "/media"},
		DeniedDirectories:  []string{"/etc"},
		AllowUNC:           true,
		AllowedUNCServers:  []string{"\\\\nas\\share"},
	})
	require.NoError(t, err)

	w := performJSONRequest(router, http.MethodPut, "/config/security", bytes.NewBuffer(body))

	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body.String())

	var resp securityResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, []string{"/videos", "/media"}, resp.Security.AllowedDirectories)
	assert.Equal(t, []string{"/etc"}, resp.Security.DeniedDirectories)
	assert.True(t, resp.Security.AllowUNC)
	assert.Equal(t, []string{"\\\\nas\\share"}, resp.Security.AllowedUNCServers)

	saved := deps.CoreDeps.GetConfig()
	assert.Equal(t, []string{"/videos", "/media"}, saved.API.Security.AllowedDirectories)
	assert.Equal(t, 500, saved.API.Security.MaxFilesPerScan, "non-editable security fields preserved")
}

func TestUpdateSecurityConfig_EmptyAllowlistAllowed(t *testing.T) {
	initial := config.DefaultConfig(nil, nil)
	initial.API.Security.AllowedDirectories = []string{"/keep"}

	tempConfigFile := t.TempDir() + "/config.yaml"
	coreDeps := createTestDeps(t, initial, tempConfigFile)
	deps := systemDepsFromCore(coreDeps)

	router := newTestRouter(http.MethodPut, "/config/security", updateSecurityConfig(testkit.GetTestRuntime(deps)))

	body, err := json.Marshal(SecurityUpdateRequest{
		AllowedDirectories: []string{},
	})
	require.NoError(t, err)

	w := performJSONRequest(router, http.MethodPut, "/config/security", bytes.NewBuffer(body))

	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body.String())
	saved := deps.CoreDeps.GetConfig()
	assert.Empty(t, saved.API.Security.AllowedDirectories)
}

func TestUpdateSecurityConfig_InvalidJSON(t *testing.T) {
	initial := config.DefaultConfig(nil, nil)
	tempConfigFile := t.TempDir() + "/config.yaml"
	coreDeps := createTestDeps(t, initial, tempConfigFile)
	deps := systemDepsFromCore(coreDeps)

	router := newTestRouter(http.MethodPut, "/config/security", updateSecurityConfig(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, http.MethodPut, "/config/security", bytes.NewBufferString("not json"))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "Invalid security configuration format")
}

func TestUpdateSecurityConfig_PreservesOtherSections(t *testing.T) {
	initial := config.DefaultConfig(nil, nil)
	initial.Server.Host = "1.2.3.4"
	initial.Server.Port = 9999
	initial.API.Security.AllowedDirectories = []string{"/old"}

	tempConfigFile := t.TempDir() + "/config.yaml"
	coreDeps := createTestDeps(t, initial, tempConfigFile)
	deps := systemDepsFromCore(coreDeps)

	router := newTestRouter(http.MethodPut, "/config/security", updateSecurityConfig(testkit.GetTestRuntime(deps)))

	body, err := json.Marshal(SecurityUpdateRequest{
		AllowedDirectories: []string{"/new"},
	})
	require.NoError(t, err)

	w := performJSONRequest(router, http.MethodPut, "/config/security", bytes.NewBuffer(body))

	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body.String())

	saved := deps.CoreDeps.GetConfig()
	assert.Equal(t, "1.2.3.4", saved.Server.Host, "non-security sections preserved")
	assert.Equal(t, 9999, saved.Server.Port)
	assert.Equal(t, []string{"/new"}, saved.API.Security.AllowedDirectories)
}

// TestUpdateSecurityConfig_MissingFieldRejected verifies that a partial payload
// missing one of the four required keys is rejected with 400 and does NOT wipe
// the existing security config on disk. Without the raw-JSON key check, a body
// like {"allow_unc": true} would unmarshal with allowed_directories=nil and
// silently clear the allowlist.
func TestUpdateSecurityConfig_MissingFieldRejected(t *testing.T) {
	initial := config.DefaultConfig(nil, nil)
	initial.API.Security.AllowedDirectories = []string{"/keep"}
	initial.API.Security.DeniedDirectories = []string{"/deny"}
	initial.API.Security.AllowUNC = false
	initial.API.Security.AllowedUNCServers = []string{"\\\\srv\\share"}

	tempConfigFile := t.TempDir() + "/config.yaml"
	coreDeps := createTestDeps(t, initial, tempConfigFile)
	deps := systemDepsFromCore(coreDeps)

	for _, tc := range []struct {
		name    string
		payload string
	}{
		{
			name:    "missing allowed_directories",
			payload: `{"denied_directories":[],"allow_unc":false,"allowed_unc_servers":[]}`,
		},
		{
			name:    "missing denied_directories",
			payload: `{"allowed_directories":[],"allow_unc":false,"allowed_unc_servers":[]}`,
		},
		{
			name:    "missing allow_unc",
			payload: `{"allowed_directories":[],"denied_directories":[],"allowed_unc_servers":[]}`,
		},
		{
			name:    "missing allowed_unc_servers",
			payload: `{"allowed_directories":[],"denied_directories":[],"allow_unc":false}`,
		},
		{
			name:    "only allow_unc present",
			payload: `{"allow_unc":true}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := newTestRouter(http.MethodPut, "/config/security", updateSecurityConfig(testkit.GetTestRuntime(deps)))

			w := performJSONRequest(router, http.MethodPut, "/config/security", bytes.NewBufferString(tc.payload))

			assert.Equal(t, http.StatusBadRequest, w.Code, "body: %s", w.Body.String())
			assert.Contains(t, w.Body.String(), "Missing required field")
		})
	}

	saved := deps.CoreDeps.GetConfig()
	assert.Equal(t, []string{"/keep"}, saved.API.Security.AllowedDirectories, "allowlist must not be wiped by a rejected payload")
	assert.Equal(t, []string{"/deny"}, saved.API.Security.DeniedDirectories)
	assert.False(t, saved.API.Security.AllowUNC)
	assert.Equal(t, []string{"\\\\srv\\share"}, saved.API.Security.AllowedUNCServers)
}

// TestUpdateSecurityConfig_ValidateAndApplyError exercises the ValidateAndApply
// error branch in updateSecurityConfig — the path that calls
// mapConfigErrorToHTTP and returns the mapped status. With the D9 sequence,// ValidateAndApply first loads a disk-origin snapshot for secret preservation.
// Blocking the config file's parent directory (a regular file where a
// directory is expected) makes config.Load fail with a non-not-exist error,
// which the service wraps as a persistError (mapped to 500 by
// mapConfigErrorToHTTP).
func TestUpdateSecurityConfig_ValidateAndApplyError(t *testing.T) {
	initial := config.DefaultConfig(nil, nil)
	initial.API.Security.AllowedDirectories = []string{"/old"}

	// Block the config file's parent directory by creating a regular file at
	// that path, then point the config file underneath it. config.Save calls
	// MkdirAll on the parent, which fails with "not a directory" — the storage
	// layer wraps this as a persistError (mapped to 500 by mapConfigErrorToHTTP).
	parentBlocker := filepath.Join(t.TempDir(), "not_a_dir")
	require.NoError(t, os.WriteFile(parentBlocker, []byte("blocker"), 0644))
	configFile := filepath.Join(parentBlocker, "config.yaml")

	coreDeps := createTestDeps(t, initial, configFile)
	deps := systemDepsFromCore(coreDeps)

	router := newTestRouter(http.MethodPut, "/config/security", updateSecurityConfig(testkit.GetTestRuntime(deps)))

	body, err := json.Marshal(SecurityUpdateRequest{
		AllowedDirectories: []string{"/videos"},
	})
	require.NoError(t, err)

	w := performJSONRequest(router, http.MethodPut, "/config/security", bytes.NewBuffer(body))

	require.Equal(t, http.StatusInternalServerError, w.Code, "body: %s", w.Body.String())
	respBody := w.Body.String()
	assert.True(t, strings.Contains(respBody, "Failed to save configuration") || strings.Contains(respBody, "Failed to load disk config"),
		"should surface a persistError message, got: %s", respBody)
}

// TestUpdateSecurityConfig_BodyReadError covers the io.ReadAll error branch in
// updateSecurityConfig. A request body whose Read returns an error drives the
// handler into the "Invalid security configuration format" 400 path before the
// raw-JSON key check runs. The default httptest request body never fails Read,
// so we inject a failing io.ReadCloser directly.
func TestUpdateSecurityConfig_BodyReadError(t *testing.T) {
	initial := config.DefaultConfig(nil, nil)
	tempConfigFile := t.TempDir() + "/config.yaml"
	coreDeps := createTestDeps(t, initial, tempConfigFile)
	deps := systemDepsFromCore(coreDeps)

	router := newTestRouter(http.MethodPut, "/config/security", updateSecurityConfig(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, http.MethodPut, "/config/security", failingBody{})

	assert.Equal(t, http.StatusBadRequest, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "Invalid security configuration format")
}

// TestUpdateSecurityConfig_TypeMismatch covers the second json.Unmarshal error
// branch — the one that decodes into SecurityUpdateRequest after the raw-map
// key-presence check already passed. A body that is a valid JSON object
// containing all four required keys but with a value of the wrong type (a
// string where []string is expected) clears the key check, then fails the
// typed unmarshal, exercising the 400 "Invalid security configuration format"
// path that the InvalidJSON and MissingField tests do not reach.
func TestUpdateSecurityConfig_TypeMismatch(t *testing.T) {
	initial := config.DefaultConfig(nil, nil)
	tempConfigFile := t.TempDir() + "/config.yaml"
	coreDeps := createTestDeps(t, initial, tempConfigFile)
	deps := systemDepsFromCore(coreDeps)

	router := newTestRouter(http.MethodPut, "/config/security", updateSecurityConfig(testkit.GetTestRuntime(deps)))

	payload := `{"allowed_directories":"not-an-array","denied_directories":[],"allow_unc":false,"allowed_unc_servers":[]}`
	w := performJSONRequest(router, http.MethodPut, "/config/security", bytes.NewBufferString(payload))

	assert.Equal(t, http.StatusBadRequest, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "Invalid security configuration format")
}

// TestUpdateSecurityConfig_RejectsRootResolvingAllowedDirectory verifies
// that the PUT handler rejects an allowed_directories entry that resolves to a
// filesystem root (e.g. "/") with 400, and does NOT persist the rejected
// payload. A valid entry (a temp directory) is included as a control variant
// to guard against the validation being too aggressive.
func TestUpdateSecurityConfig_RejectsRootResolvingAllowedDirectory(t *testing.T) {
	validDir := t.TempDir()

	for _, tc := range []struct {
		name               string
		allowedDirectories []string
		wantStatus         int
		wantBodyContains   string
		wantPersisted      []string
	}{
		{
			name:               "explicit root rejected",
			allowedDirectories: []string{"/"},
			wantStatus:         http.StatusBadRequest,
			wantBodyContains:   "resolves to filesystem root",
			wantPersisted:      []string{"/keep"},
		},
		{
			name:               "valid directory accepted",
			allowedDirectories: []string{validDir},
			wantStatus:         http.StatusOK,
			wantBodyContains:   "",
			wantPersisted:      []string{validDir},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			initial := config.DefaultConfig(nil, nil)
			initial.API.Security.AllowedDirectories = []string{"/keep"}

			tempConfigFile := t.TempDir() + "/config.yaml"
			coreDeps := createTestDeps(t, initial, tempConfigFile)
			deps := systemDepsFromCore(coreDeps)

			router := newTestRouter(http.MethodPut, "/config/security", updateSecurityConfig(testkit.GetTestRuntime(deps)))

			body, err := json.Marshal(SecurityUpdateRequest{
				AllowedDirectories: tc.allowedDirectories,
			})
			require.NoError(t, err)

			w := performJSONRequest(router, http.MethodPut, "/config/security", bytes.NewBuffer(body))

			require.Equal(t, tc.wantStatus, w.Code, "body: %s", w.Body.String())
			if tc.wantBodyContains != "" {
				assert.Contains(t, w.Body.String(), tc.wantBodyContains)
			}

			saved := deps.CoreDeps.GetConfig()
			assert.Equal(t, tc.wantPersisted, saved.API.Security.AllowedDirectories)
		})
	}
}

// TestUpdateSecurityConfig_EmptyEntriesSkipped verifies that empty/whitespace
// allowed_directories entries are skipped (not rejected) during PUT validation,
// matching the runtime validator which treats empty entries as unusable.
func TestUpdateSecurityConfig_EmptyEntriesSkipped(t *testing.T) {
	validDir := t.TempDir()

	initial := config.DefaultConfig(nil, nil)
	initial.API.Security.AllowedDirectories = []string{"/keep"}

	tempConfigFile := t.TempDir() + "/config.yaml"
	coreDeps := createTestDeps(t, initial, tempConfigFile)
	deps := systemDepsFromCore(coreDeps)

	router := newTestRouter(http.MethodPut, "/config/security", updateSecurityConfig(testkit.GetTestRuntime(deps)))

	body, err := json.Marshal(SecurityUpdateRequest{
		AllowedDirectories: []string{"", "  ", validDir},
	})
	require.NoError(t, err)

	w := performJSONRequest(router, http.MethodPut, "/config/security", bytes.NewBuffer(body))

	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body.String())

	saved := deps.CoreDeps.GetConfig()
	assert.Equal(t, []string{"", "  ", validDir}, saved.API.Security.AllowedDirectories)
}

// failingBody is an io.ReadCloser whose Read always returns an error, used to
// exercise the io.ReadAll failure branch of updateSecurityConfig.
type failingBody struct{}

func (failingBody) Read(p []byte) (int, error) { return 0, errors.New("synthetic read failure") }

func (failingBody) Close() error { return nil }

func TestUpdateSecurityConfig_AbsErrorRejected(t *testing.T) {
	initial := config.DefaultConfig(nil, nil)
	initial.API.Security.AllowedDirectories = []string{"/keep"}

	tempConfigFile := t.TempDir() + "/config.yaml"
	coreDeps := createTestDeps(t, initial, tempConfigFile)
	deps := systemDepsFromCore(coreDeps)

	router := newTestRouter(http.MethodPut, "/config/security", updateSecurityConfig(testkit.GetTestRuntime(deps)))

	origAbs := filepathAbs
	t.Cleanup(func() { filepathAbs = origAbs })
	filepathAbs = func(string) (string, error) { return "", errors.New("abs: synthetic failure") }

	body, err := json.Marshal(SecurityUpdateRequest{
		AllowedDirectories: []string{"/valid/path"},
	})
	require.NoError(t, err)

	w := performJSONRequest(router, http.MethodPut, "/config/security", bytes.NewBuffer(body))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "could not be resolved to an absolute path")

	saved := deps.CoreDeps.GetConfig()
	assert.Equal(t, []string{"/keep"}, saved.API.Security.AllowedDirectories)
}

func TestUpdateSecurityConfig_SymlinkToRootRejected(t *testing.T) {
	rootSymlink := t.TempDir() + "/rootlink"
	require.NoError(t, os.Symlink("/", rootSymlink))
	t.Cleanup(func() { _ = os.Remove(rootSymlink) })

	initial := config.DefaultConfig(nil, nil)
	initial.API.Security.AllowedDirectories = []string{"/keep"}

	tempConfigFile := t.TempDir() + "/config.yaml"
	coreDeps := createTestDeps(t, initial, tempConfigFile)
	deps := systemDepsFromCore(coreDeps)

	router := newTestRouter(http.MethodPut, "/config/security", updateSecurityConfig(testkit.GetTestRuntime(deps)))

	body, err := json.Marshal(SecurityUpdateRequest{
		AllowedDirectories: []string{rootSymlink},
	})
	require.NoError(t, err)

	w := performJSONRequest(router, http.MethodPut, "/config/security", bytes.NewBuffer(body))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "resolves to filesystem root")

	saved := deps.CoreDeps.GetConfig()
	assert.Equal(t, []string{"/keep"}, saved.API.Security.AllowedDirectories)
}

func TestUpdateSecurityConfig_PreservesPreEnvDiskSnapshotAndHandlesLoadError(t *testing.T) {
	allowedDir := t.TempDir()
	diskCfg := config.DefaultConfig(nil, nil)
	diskCfg.Logging.Level = "info"
	tempConfigFile := t.TempDir() + "/config.yaml"
	require.NoError(t, config.Save(diskCfg, tempConfigFile))

	runtimeCfg := diskCfg.Clone()
	runtimeCfg.Logging.Level = "debug"

	coreDeps := createTestDeps(t, runtimeCfg, tempConfigFile)
	rt := testkit.GetTestRuntime(systemDepsFromCore(coreDeps))
	rt.SetInitialConfigs(runtimeCfg, diskCfg)

	router := newTestRouter(http.MethodPut, "/config/security", updateSecurityConfig(rt))

	body, err := json.Marshal(SecurityUpdateRequest{
		AllowedDirectories: []string{allowedDir},
	})
	require.NoError(t, err)
	w := performJSONRequest(router, http.MethodPut, "/config/security", bytes.NewBuffer(body))
	require.Equal(t, http.StatusOK, w.Code)

	reloaded, err := config.Load(tempConfigFile)
	require.NoError(t, err)
	assert.Equal(t, "info", reloaded.Logging.Level)
	assert.Equal(t, []string{allowedDir}, reloaded.API.Security.AllowedDirectories)
}

func TestTransCov_FetchAnthropicModels_InvalidPayload(t *testing.T) {
	t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`not json`))
	}))
	defer upstream.Close()

	_, err := fetchAnthropicModels(context.Background(), upstream.URL, "key")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid upstream response payload")
}

func TestTransCov_FetchAnthropicModels_EmptyModels(t *testing.T) {
	t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer upstream.Close()

	_, err := fetchAnthropicModels(context.Background(), upstream.URL, "key")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no models found")
}

func TestTransCov_FetchDeepLUsage_InvalidBody(t *testing.T) {
	t.Setenv(proxyTrustedCIDRsEnv, "127.0.0.1/32")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`not json`))
	}))
	defer upstream.Close()

	_, err := fetchDeepLUsage(context.Background(), upstream.URL, "key")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid deepl usage response")
}

// These tests replace the transport itself, so the default production URL is
// asserted in memory without ever reaching DNS, a proxy, or a socket.
type translationRoundTripFunc func(*http.Request) (*http.Response, error)

func (f translationRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testDeepLDefaultURL(t *testing.T, mode, expectedURL string) {
	t.Helper()
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	var requests atomic.Int64
	http.DefaultTransport = translationRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, expectedURL, r.URL.String())
		assert.Equal(t, "DeepL-Auth-Key test-key", r.Header.Get("Authorization"))
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(`{"character_count":100,"character_limit":500000}`)), Request: r}, nil
	})
	cfg := config.DefaultConfig(nil, nil)
	router := newTestRouter(http.MethodPost, "/deepl/usage", getDeepLUsage(newTestDeps(cfg)))
	body, err := json.Marshal(DeepLUsageRequest{Mode: mode, APIKey: "test-key"})
	require.NoError(t, err)
	w := performJSONRequest(router, http.MethodPost, "/deepl/usage", bytes.NewReader(body))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var response DeepLUsageResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	assert.Equal(t, int64(100), response.CharacterCount)
	assert.Equal(t, int64(500000), response.CharacterLimit)
	assert.Equal(t, int64(1), requests.Load())
}

func TestTransCov_GetDeepLUsage_ProDefaultURL(t *testing.T) {
	testDeepLDefaultURL(t, "pro", "https://api.deepl.com/v2/usage")
}

func TestTranslationAndFlareSolverr_SSRFBlockedAndNoRawBodyLeak(t *testing.T) {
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
			w := performJSONRequest(router, http.MethodPost, "/deepl", strings.NewReader(`{"mode":"free","base_url":"`+badURL+`","api_key":"k"}`))
			assert.Equal(t, http.StatusBadRequest, w.Code, "deepl must reject %s", badURL)

			w2 := performJSONRequest(router, http.MethodPost, "/models", strings.NewReader(`{"provider":"openai","base_url":"`+badURL+`","api_key":"k"}`))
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

func TestGetDeepLUsage_InvalidRequestBody_Uncovered(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	deps := newTestDeps(cfg)

	router := newTestRouter(http.MethodPost, "/api/v1/translation/deepl/usage", getDeepLUsage(deps))

	w := performJSONRequest(router, http.MethodPost, "/api/v1/translation/deepl/usage", strings.NewReader("invalid json"))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestGetTranslationModels_InvalidRequestBody_Uncovered(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	deps := newTestDeps(cfg)

	router := newTestRouter(http.MethodPost, "/api/v1/translation/models", getTranslationModels(deps))

	w := performJSONRequest(router, http.MethodPost, "/api/v1/translation/models", strings.NewReader("not json"))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestGetDeepLUsage_DefaultMode_Uncovered(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	deps := newTestDeps(cfg)

	router := newTestRouter(http.MethodPost, "/api/v1/translation/deepl/usage", getDeepLUsage(deps))

	// Empty mode defaults to "free" - still needs API key
	body := `{"mode": "", "api_key": ""}`
	w := performJSONRequest(router, http.MethodPost, "/api/v1/translation/deepl/usage", strings.NewReader(body))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}
