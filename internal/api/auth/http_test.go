package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/argon2"

	"github.com/javinizer/javinizer-go/internal/api/actress"
	"github.com/javinizer/javinizer-go/internal/api/batch"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/events"
	"github.com/javinizer/javinizer-go/internal/api/file"
	"github.com/javinizer/javinizer-go/internal/api/genre"
	"github.com/javinizer/javinizer-go/internal/api/history"
	"github.com/javinizer/javinizer-go/internal/api/jobs"
	"github.com/javinizer/javinizer-go/internal/api/movie"
	"github.com/javinizer/javinizer-go/internal/api/realtime"
	"github.com/javinizer/javinizer-go/internal/api/system"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/api/token"
	apiversion "github.com/javinizer/javinizer-go/internal/api/version"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

func setupAuthServer(t *testing.T, secret string, mutateCfg func(*config.Config)) (*gin.Engine, *core.APIDeps) {
	t.Helper()
	if secret != "" {
		t.Setenv("JAVINIZER_SETUP_SECRET", secret)
	}
	cfg := config.DefaultConfig(nil, nil)
	if mutateCfg != nil {
		mutateCfg(cfg)
	}
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	deps := testkit.CreateTestDeps(t, cfg, configFile)
	deps.Repos.ApiTokenRepo = database.NewApiTokenRepository(deps.CoreDeps.DB)
	mgr, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	mgr.SetApiTokenRepo(deps.Repos.ApiTokenRepo)
	deps.Auth = mgr
	router := newAuthTestServer(deps)
	t.Cleanup(func() {
		testkit.CleanupServerHub(t, testkit.GetTestRuntime(deps))
		_ = deps.CoreDeps.DB.Close()
	})
	return router, deps
}

func setupAuthenticatedTestServer(t *testing.T) (*gin.Engine, *core.APIDeps) {
	t.Helper()
	return setupAuthServer(t, "test-bootstrap-secret", nil)
}

func newAuthTestServer(deps *core.APIDeps) *gin.Engine {
	rt := core.NewAPIRuntime(deps)
	runtimeState := rt.EnsureRuntime()
	runtimeState.ResetWebSocketHub()
	runtimeState.SetWebSocketUpgrader(websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }})

	router := gin.Default()
	rt = testkit.GetTestRuntime(deps)
	system.RegisterCoreRoutes(router, rt)
	realtime.RegisterRoutes(router, rt, RequireTokenOrSession(rt))
	v1 := router.Group("/api/v1")
	RegisterPublicRoutes(v1, rt)
	protected := v1.Group("")
	protected.Use(RequireTokenOrSession(rt))

	movieDeps := movie.NewMovieDeps(deps.Repos.MovieRepo, movie.WithWorkflow(rt.GetWorkflow))
	movieDeps.AllowedDirs = rt.GetAPIConfig().AllowedDirectories
	movie.RegisterRoutes(protected, movieDeps)
	actress.RegisterRoutes(protected, protected, actress.NewActressDeps(deps.Repos.ContentRepos, deps.Repos.TranslationRepos))
	genre.RegisterRoutes(protected, genre.NewGenreDeps(deps.Repos.ReplacementRepos, deps.Repos.TranslationRepos), func() {})
	system.RegisterRoutes(protected, protected, rt)
	apiversion.RegisterRoutes(protected, deps)
	file.RegisterRoutes(protected, rt)
	batch.RegisterRoutes(protected, rt)
	history.RegisterRoutes(protected, protected, deps.Repos.HistoryRepo)
	jobs.RegisterRoutes(protected, protected, jobs.NewJobDeps(deps.Repos.JobRepo, deps.Repos.BatchFileOpRepo, deps.JobStore, deps.Reverter, deps.EventEmitter, rt.GetAPIConfig().AllowRevert))
	events.RegisterRoutes(protected, deps.Repos.EventRepo)
	token.RegisterRoutes(protected, protected, token.NewTokenService(deps.Repos.ApiTokenRepo))
	return router
}

func newJSONReq(t *testing.T, method, path string, payload any, cookie *http.Cookie) *http.Request {
	t.Helper()
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		require.NoError(t, err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if path == "/api/v1/auth/setup" {
		if s := os.Getenv("JAVINIZER_SETUP_SECRET"); s != "" {
			req.Header.Set("X-Setup-Secret", s)
		}
	}
	return req
}

func serveJSON(t *testing.T, r http.Handler, method, path string, payload any, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, newJSONReq(t, method, path, payload, cookie))
	return w
}

func serveBearer(r http.Handler, method, path, tok string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func parseAuthStatus(t *testing.T, w *httptest.ResponseRecorder) contracts.AuthStatusResponse {
	t.Helper()
	var s contracts.AuthStatusResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &s))
	return s
}

func sessionCookieFrom(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookieName {
			return c
		}
	}
	t.Fatalf("session cookie %q not set", sessionCookieName)
	return nil
}

func doSetup(t *testing.T, r *gin.Engine) *http.Cookie {
	t.Helper()
	w := serveJSON(t, r, http.MethodPost, "/api/v1/auth/setup", map[string]string{"username": "admin", "password": "password123"}, nil)
	require.Equal(t, http.StatusOK, w.Code)
	return sessionCookieFrom(t, w)
}

func createTestToken(t *testing.T, deps *core.APIDeps) string {
	t.Helper()
	_, tok, err := token.NewTokenService(deps.Repos.ApiTokenRepo).Create(context.Background(), "test-token")
	require.NoError(t, err)
	return tok
}

func TestAuth_FirstRunSetupLoginLogoutAndWebSocket(t *testing.T) {
	r, _ := setupAuthenticatedTestServer(t)

	assert.Equal(t, http.StatusServiceUnavailable, serveJSON(t, r, http.MethodGet, "/api/v1/config", nil, nil).Code)
	assert.Equal(t, http.StatusServiceUnavailable, serveJSON(t, r, http.MethodGet, "/ws/progress", nil, nil).Code)
	assert.Equal(t, http.StatusServiceUnavailable, serveJSON(t, r, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "admin", "password": "password123"}, nil).Code)
	st := parseAuthStatus(t, serveJSON(t, r, http.MethodGet, "/api/v1/auth/status", nil, nil))
	assert.False(t, st.Initialized)
	assert.False(t, st.Authenticated)
	assert.Empty(t, st.Username)

	assert.Equal(t, http.StatusBadRequest, serveJSON(t, r, http.MethodPost, "/api/v1/auth/setup", map[string]string{"username": "admin", "password": "short"}, nil).Code)
	assert.Equal(t, http.StatusBadRequest, serveJSON(t, r, http.MethodPost, "/api/v1/auth/setup", map[string]string{"username": "", "password": "password123"}, nil).Code)

	setupW := serveJSON(t, r, http.MethodPost, "/api/v1/auth/setup", map[string]string{"username": "admin", "password": "password123"}, nil)
	require.Equal(t, http.StatusOK, setupW.Code)
	st = parseAuthStatus(t, setupW)
	assert.True(t, st.Initialized)
	assert.True(t, st.Authenticated)
	assert.Equal(t, "admin", st.Username)
	cookie := sessionCookieFrom(t, setupW)

	assert.Equal(t, http.StatusOK, serveJSON(t, r, http.MethodGet, "/api/v1/config", nil, cookie).Code)
	assert.Equal(t, http.StatusUnauthorized, serveJSON(t, r, http.MethodGet, "/api/v1/config", nil, nil).Code)
	assert.Equal(t, http.StatusUnauthorized, serveJSON(t, r, http.MethodGet, "/ws/progress", nil, nil).Code)
	assert.Equal(t, http.StatusBadRequest, serveJSON(t, r, http.MethodGet, "/ws/progress", nil, cookie).Code)
	assert.Equal(t, http.StatusConflict, serveJSON(t, r, http.MethodPost, "/api/v1/auth/setup", map[string]any{}, nil).Code)
	assert.Equal(t, http.StatusConflict, serveJSON(t, r, http.MethodPost, "/api/v1/auth/setup", map[string]string{"username": "admin", "password": "password123"}, nil).Code)

	stW := serveJSON(t, r, http.MethodGet, "/api/v1/auth/status", nil, &http.Cookie{Name: sessionCookieName, Value: "definitely-invalid"})
	st = parseAuthStatus(t, stW)
	assert.True(t, st.Initialized)
	assert.False(t, st.Authenticated)
	assert.Equal(t, -1, sessionCookieFrom(t, stW).MaxAge)

	assert.Equal(t, http.StatusOK, serveJSON(t, r, http.MethodPost, "/api/v1/auth/logout", nil, cookie).Code)
	assert.Equal(t, http.StatusUnauthorized, serveJSON(t, r, http.MethodGet, "/api/v1/config", nil, cookie).Code)
	assert.Equal(t, http.StatusUnauthorized, serveJSON(t, r, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "admin", "password": "wrong"}, nil).Code)

	loginW := serveJSON(t, r, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "admin", "password": "password123"}, nil)
	require.Equal(t, http.StatusOK, loginW.Code)
	assert.Equal(t, http.StatusOK, serveJSON(t, r, http.MethodGet, "/api/v1/config", nil, sessionCookieFrom(t, loginW)).Code)
}

func TestAuth_RememberMePersistenceAndLoginRateLimit(t *testing.T) {
	for _, remember := range []bool{true, false} {
		t.Run(map[bool]string{true: "remember_me", false: "ephemeral"}[remember], func(t *testing.T) {
			r, deps := setupAuthenticatedTestServer(t)
			c := doSetup(t, r)
			assert.Equal(t, http.StatusOK, serveJSON(t, r, http.MethodPost, "/api/v1/auth/logout", nil, c).Code)
			w := serveJSON(t, r, http.MethodPost, "/api/v1/auth/login", map[string]any{"username": "admin", "password": "password123", "remember_me": remember}, nil)
			require.Equal(t, http.StatusOK, w.Code)
			sc := sessionCookieFrom(t, w)
			reloaded, err := NewAuthManager(deps.ConfigFile, time.Hour)
			require.NoError(t, err)
			if remember {
				assert.Greater(t, sc.MaxAge, 0)
				u, err := reloaded.AuthenticateSession(sc.Value)
				require.NoError(t, err)
				assert.Equal(t, "admin", u)
			} else {
				assert.Equal(t, 0, sc.MaxAge)
				_, err = reloaded.AuthenticateSession(sc.Value)
				assert.ErrorIs(t, err, ErrInvalidSession)
			}
		})
	}

	r, _ := setupAuthenticatedTestServer(t)
	doSetup(t, r)
	for i := 0; i < maxFailedLoginAttempts; i++ {
		assert.Equal(t, http.StatusUnauthorized, serveJSON(t, r, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "admin", "password": "wrong"}, nil).Code)
	}
	assert.Equal(t, http.StatusTooManyRequests, serveJSON(t, r, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "admin", "password": "password123"}, nil).Code)
}

func TestAuth_SessionCookieSecurityAndSetupAccess(t *testing.T) {
	for _, tc := range []struct {
		name           string
		trustedProxies []string
		forceSecure    bool
		remoteAddr     string
		fwdProto, fwd  string
		useTLS         bool
		wantSecure     bool
	}{
		{"plain http", nil, false, "", "", "", false, false},
		{"direct tls", nil, false, "", "", "", true, true},
		{"ignores untrusted fwd", nil, false, "", "https", "for=1.2.3.4;proto=https", false, false},
		{"trusted proxy fwd", []string{"127.0.0.1"}, false, "127.0.0.1:12345", "https", "", false, true},
		{"untrusted proxy fwd", []string{"10.0.0.1"}, false, "192.168.1.1:12345", "https", "", false, false},
		{"force secure", nil, true, "", "", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := setupAuthServer(t, "test-bootstrap-secret", func(cfg *config.Config) {
				cfg.API.Security.TrustedProxies = tc.trustedProxies
				cfg.API.Security.ForceSecureCookies = tc.forceSecure
			})
			req := newJSONReq(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{"username": "admin", "password": "password123"}, nil)
			if tc.remoteAddr != "" {
				req.RemoteAddr = tc.remoteAddr
			}
			if tc.fwdProto != "" {
				req.Header.Set("X-Forwarded-Proto", tc.fwdProto)
			}
			if tc.fwd != "" {
				req.Header.Set("Forwarded", tc.fwd)
			}
			if tc.useTLS {
				req.TLS = &tls.ConnectionState{}
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code)
			assert.Equal(t, tc.wantSecure, sessionCookieFrom(t, w).Secure)
		})
	}

	for _, tc := range []struct {
		name, secret, envCIDR, addr, hdrSecret, xff, errSub string
		wantCode                                            int
	}{
		{"remote missing secret", "s", "", "", "", "", "bootstrap secret", http.StatusForbidden},
		{"remote wrong secret", "s", "", "", "wrong", "", "bootstrap secret", http.StatusForbidden},
		{"remote right secret", "s", "", "", "s", "", "", http.StatusOK},
		{"localhost no secret", "", "", "127.0.0.1:12345", "", "", "", http.StatusOK},
		{"docker bridge allowed", "", "172.16.0.0/12", "172.30.0.1:12345", "", "", "", http.StatusOK},
		{"docker bridge rejected", "", "", "172.30.0.1:12345", "", "", "", http.StatusForbidden},
		{"custom cidr 10/8", "", "10.0.0.0/8,192.168.0.0/16", "10.0.0.5:12345", "", "", "", http.StatusOK},
		{"custom cidr 192.168/16", "", "10.0.0.0/8,192.168.0.0/16", "192.168.1.100:12345", "", "", "", http.StatusOK},
		{"private lan rejected", "", "", "192.168.1.100:12345", "", "", "trusted network", http.StatusForbidden},
		{"spoofed xff rejected", "", "", "203.0.113.5:12345", "", "127.0.0.1", "", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.envCIDR != "" {
				t.Setenv("JAVINIZER_SETUP_TRUSTED_CIDRS", tc.envCIDR)
			}
			r, _ := setupAuthServer(t, tc.secret, nil)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", strings.NewReader(`{"username":"admin","password":"password123"}`))
			req.Header.Set("Content-Type", "application/json")
			if tc.addr != "" {
				req.RemoteAddr = tc.addr
			}
			if tc.hdrSecret != "" {
				req.Header.Set("X-Setup-Secret", tc.hdrSecret)
			}
			if tc.xff != "" {
				req.Header.Set("X-Forwarded-For", tc.xff)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			assert.Equal(t, tc.wantCode, w.Code)
			if tc.errSub != "" {
				assert.Contains(t, w.Body.String(), tc.errSub)
			}
		})
	}
}

func TestRequireTokenOrSession_Matrix(t *testing.T) {
	r, deps := setupAuthenticatedTestServer(t)
	cookie := doSetup(t, r)
	tok := createTestToken(t, deps)
	svc := token.NewTokenService(deps.Repos.ApiTokenRepo)

	assert.Equal(t, http.StatusOK, serveBearer(r, http.MethodGet, "/api/v1/config", tok, nil).Code)
	tokens, err := svc.List(context.Background())
	require.NoError(t, err)
	require.NotNil(t, tokens[0].LastUsedAt)
	assert.WithinDuration(t, time.Now(), *tokens[0].LastUsedAt, 5*time.Second)

	assert.Equal(t, http.StatusOK, serveBearer(r, http.MethodGet, "/api/v1/config", tok, cookie).Code)
	assert.Equal(t, http.StatusOK, serveJSON(t, r, http.MethodGet, "/api/v1/config", nil, cookie).Code)

	reqBasic := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	reqBasic.Header.Set("Authorization", "Basic dXNlcjpwYXNz")
	reqBasic.AddCookie(cookie)
	wBasic := httptest.NewRecorder()
	r.ServeHTTP(wBasic, reqBasic)
	assert.Equal(t, http.StatusOK, wBasic.Code)

	for _, badTok := range []string{"jv_invalidtoken1234567890abcdef", "not_a_jv_token", "", "   "} {
		w := serveBearer(r, http.MethodGet, "/api/v1/config", badTok, nil)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Contains(t, w.Body.String(), "invalid or revoked token")
	}
	wNoAuth := serveJSON(t, r, http.MethodGet, "/api/v1/config", nil, nil)
	assert.Equal(t, http.StatusUnauthorized, wNoAuth.Code)
	assert.Contains(t, wNoAuth.Body.String(), "authentication required")

	_, tok2, err := svc.Create(context.Background(), "test-token")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, serveBearer(r, http.MethodGet, "/api/v1/config", tok2, nil).Code)

	_, newTok, err := svc.Regenerate(context.Background(), tokens[0].ID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusUnauthorized, serveBearer(r, http.MethodGet, "/api/v1/config", tok, nil).Code)
	assert.Equal(t, http.StatusOK, serveBearer(r, http.MethodGet, "/api/v1/config", newTok, nil).Code)

	require.NoError(t, svc.Revoke(context.Background(), tokens[0].ID))
	assert.Equal(t, http.StatusUnauthorized, serveBearer(r, http.MethodGet, "/api/v1/config", newTok, nil).Code)

	tokFresh := createTestToken(t, deps)
	assert.Equal(t, http.StatusOK, serveJSON(t, r, http.MethodGet, "/api/v1/config", nil, cookie).Code)
	freshList, err := svc.List(context.Background())
	require.NoError(t, err)
	for _, item := range freshList {
		if item.Name == "test-token" && item.LastUsedAt == nil {
			assert.Nil(t, item.LastUsedAt)
		}
	}

	var authMethod, tokenID, authUser string
	ctxR := gin.New()
	ctxR.GET("/t", RequireTokenOrSession(testkit.GetTestRuntime(deps)), func(c *gin.Context) {
		authMethod, tokenID, authUser = c.GetString("auth_method"), c.GetString("token_id"), c.GetString("auth_username")
		c.Status(http.StatusOK)
	})
	assert.Equal(t, http.StatusOK, serveBearer(ctxR, http.MethodGet, "/t", tokFresh, nil).Code)
	assert.Equal(t, "token", authMethod)
	assert.NotEmpty(t, tokenID)
	assert.Equal(t, "api_token", authUser)

	assert.Equal(t, http.StatusOK, serveJSON(t, ctxR, http.MethodGet, "/t", nil, cookie).Code)
	assert.Equal(t, "session", authMethod)
	assert.Equal(t, "admin", authUser)

	uninitR, _ := setupAuthenticatedTestServer(t)
	assert.Equal(t, http.StatusServiceUnavailable, serveBearer(uninitR, http.MethodGet, "/api/v1/config", "jv_some", nil).Code)
	assert.Equal(t, http.StatusServiceUnavailable, serveJSON(t, uninitR, http.MethodGet, "/api/v1/config", nil, nil).Code)

	called := false
	nilR := gin.New()
	nilR.GET("/test", RequireTokenOrSession(nil), func(*gin.Context) { called = true })
	assert.Equal(t, http.StatusServiceUnavailable, serveJSON(t, nilR, http.MethodGet, "/test", nil, nil).Code)
	assert.False(t, called)

	noopDeps := testkit.CreateTestDeps(t, config.DefaultConfig(nil, nil), "")
	noopDeps.Auth = testkit.NoOpAuth{}
	noopR := gin.New()
	noopR.GET("/test", requireTokenOrSession(testkit.GetTestRuntime(noopDeps)), func(c *gin.Context) { called = true; c.Status(http.StatusOK) })
	assert.Equal(t, http.StatusOK, serveJSON(t, noopR, http.MethodGet, "/test", nil, nil).Code)
	assert.True(t, called)
}

func TestAuthHelpers_CIDRPeerIPTrustedAndSecure(t *testing.T) {
	assert.Nil(t, parseCIDRList(""))
	assert.Len(t, parseCIDRList("10.0.0.0/8,not-a-cidr,, 192.168.0.0/16 "), 2)
	assert.True(t, parseCIDRList("10.0.0.0/8")[0].Contains(net.ParseIP("10.1.2.3")))
	assert.Equal(t, "192.168.1.1", peerIP("192.168.1.1:12345"))
	assert.Equal(t, "192.168.1.1", peerIP("192.168.1.1"))
	assert.Equal(t, "::1", peerIP("[::1]:12345"))
	assert.True(t, isTrustedClient("127.0.0.1", nil))
	assert.True(t, isTrustedClient("::1", nil))
	assert.True(t, isTrustedClient("[::1]", nil))
	assert.False(t, isTrustedClient("192.168.1.1", nil))
	assert.False(t, isTrustedClient("not-an-ip", nil))
	assert.False(t, isSecureRequest(nil, nil))
	assert.Nil(t, securityConfig(nil))

	for _, tc := range []struct {
		addr, fwd string
		trusted   []string
		want      bool
	}{
		{"10.1.2.3:43210", "https", []string{"10.0.0.0/8"}, true},
		{"127.0.0.1:43210", "https", []string{"127.0.0.1/32"}, true},
		{"[0:0:0:0:0:0:0:1]:43210", "https", []string{"::1"}, true},
		{"[fd00::42]:43210", "https", []string{"fd00::/8"}, true},
		{"192.168.1.5:43210", "https", []string{"10.0.0.0/8"}, false},
		{"10.1.2.3:43210", "https", []string{"not-a-cidr/99"}, false},
		{"10.1.2.3:43210", "https", []string{"   ", "10.0.0.0/8"}, true},
		{"unix-proxy", "https", []string{"10.0.0.0/8"}, false},
		{"unix-proxy", "https", []string{"unix-proxy"}, true},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = tc.addr
		req.Header.Set("X-Forwarded-Proto", tc.fwd)
		assert.Equal(t, tc.want, isSecureRequest(req, &core.SecurityNarrowConfig{TrustedProxies: tc.trusted}), tc.addr)
	}

	mgr, err := NewAuthManager(filepath.Join(t.TempDir(), "config.yaml"), time.Hour)
	require.NoError(t, err)
	_, ok := any(mgr).(authDisabler)
	assert.False(t, ok)
	_, ok = any(testkit.NoOpAuth{}).(authDisabler)
	assert.True(t, ok)

	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.TrustedProxies = []string{"127.0.0.1"}
	deps := testkit.CreateTestDeps(t, cfg, filepath.Join(t.TempDir(), "config.yaml"))
	require.NoError(t, mgr.Setup("admin", "password123"))
	deps.Auth = mgr
	rt := core.NewAPIRuntime(deps)
	t.Cleanup(rt.Shutdown)
	rt.SetConfig(cfg)
	r := gin.New()
	r.GET("/protected", RequireTokenOrSession(rt), func(c *gin.Context) { c.Status(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.RemoteAddr = "127.0.0.1:43210"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "invalid"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.True(t, sessionCookieFrom(t, w).Secure)

	reloaded := cfg.Clone()
	reloaded.API.Security.ForceSecureCookies, reloaded.API.Security.TrustedProxies = true, nil
	rt.SetConfig(reloaded)
	req2 := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req2.RemoteAddr = "198.51.100.10:43210"
	req2.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "invalid"})
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)
	require.Equal(t, http.StatusUnauthorized, w2.Code)
	assert.True(t, sessionCookieFrom(t, w2).Secure)
}

func TestAuthManager_ConcurrencyAndLockout(t *testing.T) {
	mgr, err := NewAuthManager(filepath.Join(t.TempDir(), "config.yaml"), time.Hour)
	require.NoError(t, err)
	mgr.argon2Params = argon2Params{Memory: 1024, Time: 1, Threads: 1, KeyLen: 32}
	require.NoError(t, mgr.Setup("admin", "password123"))
	existing, err := mgr.Login("admin", "password123", false)
	require.NoError(t, err)

	entered, release := make(chan struct{}), make(chan struct{})
	mgr.verifyCredentialsFn = func(c *storedCredentials, u, p string) bool {
		close(entered)
		<-release
		return verifyCredentials(c, u, p)
	}
	loginDone := make(chan error, 1)
	go func() { _, e := mgr.Login("admin", "password123", false); loginDone <- e }()
	<-entered
	authDone := make(chan struct{}, 1)
	go func() {
		u, e := mgr.AuthenticateSession(existing)
		assert.NoError(t, e)
		assert.Equal(t, "admin", u)
		assert.True(t, mgr.IsInitialized())
		un, ok := mgr.Username()
		assert.True(t, ok)
		assert.Equal(t, "admin", un)
		authDone <- struct{}{}
	}()
	select {
	case <-authDone:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("AuthenticateSession blocked during verification")
	}
	close(release)
	require.NoError(t, <-loginDone)

	entered, release = make(chan struct{}), make(chan struct{})
	mgr.verifyCredentialsFn = func(c *storedCredentials, u, p string) bool {
		close(entered)
		<-release
		return verifyCredentials(c, u, p)
	}
	go func() { _, e := mgr.Login("admin", "password123", false); loginDone <- e }()
	<-entered
	mgr.mu.Lock()
	mgr.loginBlockedUntil = mgr.nowFn().Add(time.Minute)
	mgr.mu.Unlock()
	close(release)
	assert.ErrorIs(t, <-loginDone, ErrLoginRateLimited)

	mgr2, err := NewAuthManager(filepath.Join(t.TempDir(), "config.yaml"), time.Hour)
	require.NoError(t, err)
	mgr2.argon2Params = argon2Params{Memory: 1024, Time: 1, Threads: 1, KeyLen: 32}
	require.NoError(t, mgr2.Setup("admin", "password123"))
	var inFlight, maxInFlight, total atomic.Int32
	mgr2.verifyCredentialsFn = func(c *storedCredentials, u, p string) bool {
		cur := inFlight.Add(1)
		for prev := maxInFlight.Load(); cur > prev && !maxInFlight.CompareAndSwap(prev, cur); prev = maxInFlight.Load() {
		}
		total.Add(1)
		time.Sleep(10 * time.Millisecond)
		inFlight.Add(-1)
		return verifyCredentials(c, u, p)
	}
	const attempts = maxFailedLoginAttempts + 2
	start := make(chan struct{})
	errs := make(chan error, attempts)
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); <-start; _, e := mgr2.Login("admin", "wrong", false); errs <- e }()
	}
	close(start)
	wg.Wait()
	close(errs)
	var inv, rl int
	for e := range errs {
		switch e {
		case ErrInvalidCredentials:
			inv++
		case ErrLoginRateLimited:
			rl++
		default:
			t.Fatalf("unexpected err: %v", e)
		}
	}
	assert.Equal(t, int32(1), maxInFlight.Load())
	assert.Equal(t, int32(maxFailedLoginAttempts), total.Load())
	assert.Equal(t, maxFailedLoginAttempts, inv)
	assert.Equal(t, attempts-maxFailedLoginAttempts, rl)
}

type failingTokenUsageRepo struct {
	database.ApiTokenRepositoryInterface
	revoked   bool
	seenHash  string
	updatedID string
}

func (r *failingTokenUsageRepo) FindByTokenHash(_ context.Context, hash string) (*models.ApiToken, error) {
	r.seenHash = hash
	res := &models.ApiToken{ID: "token-one"}
	if r.revoked {
		now := time.Now()
		res.RevokedAt = &now
	}
	return res, nil
}
func (r *failingTokenUsageRepo) UpdateLastUsed(_ context.Context, id string) error {
	r.updatedID = id
	return errors.New("usage storage unavailable")
}

type stubAuthProvider struct {
	initialized bool
	authErr     error
	setupErr    error
	loginErr    error
	loginCalls  int
}

func (*stubAuthProvider) SessionTTL() time.Duration                    { return time.Hour }
func (*stubAuthProvider) PersistentSessionTTL() time.Duration          { return 30 * 24 * time.Hour }
func (p *stubAuthProvider) IsInitialized() bool                        { return p.initialized }
func (p *stubAuthProvider) AuthenticateSession(string) (string, error) { return "", p.authErr }
func (p *stubAuthProvider) Setup(string, string) error                 { return p.setupErr }
func (p *stubAuthProvider) Login(string, string, bool) (string, error) {
	p.loginCalls++
	return "", p.loginErr
}
func (*stubAuthProvider) Logout(string)                                         {}
func (*stubAuthProvider) ValidateToken(context.Context, string) (string, error) { return "", nil }
func (*stubAuthProvider) UpdateTokenLastUsed(context.Context, string) error     { return nil }
func (*stubAuthProvider) GetEnv(key string) string                              { return os.Getenv(key) }

func TestAuthHandlers_NilAndProviderFailures(t *testing.T) {
	nilDeps := &core.APIDeps{}
	nilRT := testkit.GetTestRuntime(nilDeps)
	nilDeps.Auth = nil
	for _, tc := range []struct {
		name, method, path, body string
		h                        gin.HandlerFunc
		code                     int
	}{
		{"login nil rt", http.MethodPost, "/login", `{"username":"a","password":"password123"}`, loginAuth(nil), http.StatusServiceUnavailable},
		{"login nil auth", http.MethodPost, "/login", `{"username":"a","password":"password123"}`, loginAuth(nilRT), http.StatusServiceUnavailable},
		{"status nil rt", http.MethodGet, "/status", "", getAuthStatus(nil), http.StatusServiceUnavailable},
		{"status nil auth", http.MethodGet, "/status", "", getAuthStatus(nilRT), http.StatusServiceUnavailable},
		{"setup nil rt", http.MethodPost, "/setup", `{"username":"a","password":"password123"}`, setupAuth(nil), http.StatusServiceUnavailable},
		{"setup nil auth", http.MethodPost, "/setup", `{"username":"a","password":"password123"}`, setupAuth(nilRT), http.StatusServiceUnavailable},
		{"logout nil rt", http.MethodPost, "/logout", "", logoutAuth(nil), http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			r.Handle(tc.method, tc.path, tc.h)
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			assert.Equal(t, tc.code, w.Code)
		})
	}

	called := false
	mwR := gin.New()
	mwR.GET("/t", requireTokenOrSession(nilRT), func(*gin.Context) { called = true })
	req := httptest.NewRequest(http.MethodGet, "/t", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "s"})
	w := httptest.NewRecorder()
	mwR.ServeHTTP(w, req)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.False(t, called)

	deps := testkit.CreateTestDeps(t, config.DefaultConfig(nil, nil), "")
	deps.Auth = &stubAuthProvider{initialized: true, authErr: ErrAuthNotInitialized}
	lateR := gin.New()
	lateR.GET("/t", requireTokenOrSession(testkit.GetTestRuntime(deps)), func(*gin.Context) { called = true })
	w = httptest.NewRecorder()
	lateR.ServeHTTP(w, req)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.False(t, called)

	mgr, err := NewAuthManager(filepath.Join(t.TempDir(), "config.yaml"), time.Hour)
	require.NoError(t, err)
	require.NoError(t, mgr.Setup("admin", "password123"))
	deps.Auth = mgr
	invR := gin.New()
	invR.POST("/login", loginAuth(testkit.GetTestRuntime(deps)))
	reqBad := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("not json"))
	reqBad.Header.Set("Content-Type", "application/json")
	wBad := httptest.NewRecorder()
	invR.ServeHTTP(wBad, reqBad)
	assert.Equal(t, http.StatusBadRequest, wBad.Code)

	repo := &failingTokenUsageRepo{}
	m := &AuthManager{credentials: &storedCredentials{Username: "admin"}}
	m.SetApiTokenRepo(repo)
	deps.Auth = m
	tokR := gin.New()
	tokR.GET("/protected", requireTokenOrSession(core.NewAPIRuntime(deps)), func(c *gin.Context) {
		assert.Equal(t, "token", c.GetString("auth_method"))
		assert.Equal(t, "token-one", c.GetString("token_id"))
		c.Status(http.StatusNoContent)
	})
	raw := token.TokenPrefix + "test-token"
	assert.Equal(t, http.StatusNoContent, serveBearer(tokR, http.MethodGet, "/protected", raw, nil).Code)
	assert.Equal(t, token.HashToken(raw), repo.seenHash)
	assert.Equal(t, "token-one", repo.updatedID)

	m2 := &AuthManager{}
	m2.SetApiTokenRepo(&failingTokenUsageRepo{revoked: true})
	_, err = m2.ValidateToken(context.Background(), "hash")
	require.ErrorContains(t, err, "token revoked")

	t.Setenv("JAVINIZER_TEST_AUTH_ENV", "fallback")
	assert.Equal(t, "fallback", (&AuthManager{}).GetEnv("JAVINIZER_TEST_AUTH_ENV"))

	for _, tc := range []struct {
		name, msg, errCode string
		setup              bool
		p                  stubAuthProvider
		code, loginCalls   int
	}{
		{"setup storage err", "failed to initialize authentication", "", true, stubAuthProvider{setupErr: errors.New("private backend failure")}, http.StatusInternalServerError, 0},
		{"concurrent setup wins", "authentication is already initialized", "AUTH_USER_EXISTS", true, stubAuthProvider{setupErr: ErrAuthAlreadySet}, http.StatusConflict, 0},
		{"session fail after setup", "failed to create authenticated session", "", true, stubAuthProvider{loginErr: errors.New("private backend failure")}, http.StatusInternalServerError, 1},
		{"login storage err", "authentication failed", "", false, stubAuthProvider{initialized: true, loginErr: errors.New("private backend failure")}, http.StatusInternalServerError, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := testkit.CreateTestDeps(t, config.DefaultConfig(nil, nil), "")
			d.Auth = &tc.p
			rt := core.NewAPIRuntime(d)
			hr := gin.New()
			if tc.setup {
				hr.POST("/auth", setupAuth(rt))
			} else {
				hr.POST("/auth", loginAuth(rt))
			}
			rq := httptest.NewRequest(http.MethodPost, "/auth", strings.NewReader(`{"username":"admin","password":"test password"}`))
			rq.Header.Set("Content-Type", "application/json")
			rq.RemoteAddr = "127.0.0.1:1234"
			rec := httptest.NewRecorder()
			hr.ServeHTTP(rec, rq)
			require.Equal(t, tc.code, rec.Code)
			require.Contains(t, rec.Body.String(), tc.msg)
			require.NotContains(t, rec.Body.String(), "private backend failure")
			require.Empty(t, rec.Result().Cookies())
			require.Equal(t, tc.loginCalls, tc.p.loginCalls)
			if tc.errCode != "" {
				var er contracts.ErrorResponse
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &er))
				assert.Equal(t, tc.errCode, er.Code)
			}
		})
	}
}

func TestSessionIDSourcesAndDesktopPaths(t *testing.T) {
	for _, tc := range []struct{ cookie, header, query, want string }{
		{"cookie-sid", "header-sid", "query-sid", "cookie-sid"},
		{"", "header-sid", "query-sid", "header-sid"},
		{"", "", "query-sid", "query-sid"},
		{"", "", "", ""},
		{"   ", "header-sid", "", "header-sid"},
		{"", "  ", "query-sid", "query-sid"},
		{"", "", "  ", ""},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		target := "/api/v1/auth/status"
		if tc.query != "" {
			target += "?" + url.Values{"session": {tc.query}}.Encode()
		}
		c.Request = httptest.NewRequest(http.MethodGet, target, nil)
		if tc.cookie != "" {
			c.Request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: tc.cookie})
		}
		if tc.header != "" {
			c.Request.Header.Set("X-Session-ID", tc.header)
		}
		assert.Equal(t, tc.want, sessionIDFromRequest(c))
	}

	r, _ := setupAuthenticatedTestServer(t)
	sid := doSetup(t, r).Value

	for _, tc := range []struct {
		name, target, hdr string
		wantAuth          bool
	}{
		{"header", "/api/v1/auth/status", sid, true},
		{"query", "/api/v1/auth/status?" + url.Values{"session": {sid}}.Encode(), "", true},
		{"none", "/api/v1/auth/status", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			if tc.hdr != "" {
				req.Header.Set("X-Session-ID", tc.hdr)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code)
			st := parseAuthStatus(t, w)
			assert.True(t, st.Initialized)
			assert.Equal(t, tc.wantAuth, st.Authenticated)
		})
	}

	lo := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	lo.Header.Set("X-Session-ID", sid)
	lw := httptest.NewRecorder()
	r.ServeHTTP(lw, lo)
	assert.Equal(t, http.StatusOK, lw.Code)
	chk := httptest.NewRequest(http.MethodGet, "/api/v1/auth/status", nil)
	chk.Header.Set("X-Session-ID", sid)
	cw := httptest.NewRecorder()
	r.ServeHTTP(cw, chk)
	assert.False(t, parseAuthStatus(t, cw).Authenticated)
}

type sessionFailureFS struct {
	afero.Fs
	denyRemove bool
}

func (f sessionFailureFS) Remove(name string) error {
	if f.denyRemove && name == "/sessions.json" {
		return os.ErrPermission
	}
	return f.Fs.Remove(name)
}

type errorReader struct{ err error }

func (r *errorReader) Read([]byte) (int, error) { return 0, r.err }

func TestSessionManagerEdgePaths(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	salt := []byte("fixed test salt")
	params := argon2Params{Memory: 8, Time: 1, Threads: 1, KeyLen: 16}
	m := &AuthManager{
		fs: afero.NewReadOnlyFs(afero.NewMemMapFs()), sessionPath: "/sessions.json",
		nowFn: func() time.Time { return now }, randReader: bytes.NewReader(make([]byte, 64)),
		sessionTTL: time.Hour, persistentSessionTTL: 24 * time.Hour, sessions: map[string]sessionRecord{},
		credentials: &storedCredentials{Username: "admin", Salt: salt, Params: params, Hash: argon2.IDKey([]byte("test password"), salt, params.Time, params.Memory, params.Threads, params.KeyLen)},
	}
	id, err := m.Login("admin", "test password", true)
	require.Empty(t, id)
	require.Error(t, err)
	require.Empty(t, m.sessions)

	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/sessions.json", []byte("stale"), 0o600))
	m2 := &AuthManager{fs: fs, sessionPath: "/sessions.json", nowFn: func() time.Time { return now }, credentials: &storedCredentials{Username: "new-user"}, sessions: map[string]sessionRecord{"stale": {Username: "old-user", ExpiresAt: now.Add(time.Hour), Persistent: true}}}
	_, err = m2.AuthenticateSession("stale")
	require.ErrorIs(t, err, ErrInvalidSession)
	exists, err := afero.Exists(fs, "/sessions.json")
	require.NoError(t, err)
	require.False(t, exists)

	m3 := &AuthManager{fs: afero.NewReadOnlyFs(afero.NewMemMapFs()), credentialPath: "/auth.json", nowFn: time.Now, randReader: bytes.NewReader(make([]byte, 64))}
	require.Error(t, m3.Setup("admin", "test password"))
	require.Nil(t, m3.credentials)

	m4 := &AuthManager{fs: sessionFailureFS{Fs: afero.NewMemMapFs(), denyRemove: true}, credentialPath: "/auth.json", sessionPath: "/sessions.json", nowFn: time.Now, randReader: bytes.NewReader(make([]byte, 64))}
	require.ErrorContains(t, m4.Setup("admin", "test password"), "failed to remove auth session file")
	require.False(t, verifyCredentials(nil, "admin", "test password"))

	ttl := DefaultPersistentSessionTTL + time.Hour
	lm, err := NewAuthManager(t.TempDir()+"/config.yaml", ttl, func(string) (string, bool) { return "", false })
	require.NoError(t, err)
	assert.Equal(t, ttl, lm.SessionTTL())
	assert.Equal(t, ttl, lm.PersistentSessionTTL())

	e2e, err := NewAuthManager(t.TempDir()+"/config.yaml", time.Hour, func(k string) (string, bool) {
		switch k {
		case "JAVINIZER_E2E_AUTH":
			return "true", true
		case "JAVINIZER_E2E_USERNAME":
			return "   ", true
		case "JAVINIZER_E2E_PASSWORD":
			return "test password", true
		}
		return "", false
	})
	require.Nil(t, e2e)
	require.ErrorIs(t, err, ErrInvalidUsername)
	require.ErrorContains(t, err, "e2e auth auto-setup failed")

	cfgFile := filepath.Join(t.TempDir(), "config.yaml")
	pm, err := NewAuthManager(cfgFile, time.Hour)
	require.NoError(t, err)
	pm.randReader = &errorReader{err: errors.New("no entropy")}
	require.ErrorContains(t, pm.Setup("admin", "password123"), "salt")
	pm.randReader = rand.Reader
	require.NoError(t, pm.Setup("admin", "password123"))
	pm.randReader = bytes.NewReader(nil)
	_, err = pm.Login("admin", "password123", false)
	require.ErrorContains(t, err, "failed to create session")
	pm.randReader = rand.Reader

	pm.mu.Lock()
	pm.sessions["e1"] = sessionRecord{Username: "admin", ExpiresAt: time.Now().Add(-time.Hour)}
	pm.sessions["e2"] = sessionRecord{Username: "admin", ExpiresAt: time.Now().Add(-2 * time.Hour)}
	pm.sessions["ok"] = sessionRecord{Username: "admin", ExpiresAt: time.Now().Add(time.Hour)}
	pm.pruneExpiredSessionsLocked(time.Now())
	assert.Len(t, pm.sessions, 1)
	pm.mu.Unlock()

	if runtime.GOOS != "windows" {
		tmp := t.TempDir()
		f := filepath.Join(tmp, "cred")
		require.NoError(t, os.WriteFile(f, []byte("x"), 0o644))
		require.NoError(t, enforceCredentialFilePermissions(afero.NewOsFs(), f))
		info, err := os.Stat(f)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		require.ErrorContains(t, enforceCredentialFilePermissions(afero.NewOsFs(), tmp), "is a directory")
		require.True(t, os.IsNotExist(enforceCredentialFilePermissions(afero.NewOsFs(), "/nonexistent/path/file")))
		lnk := filepath.Join(tmp, "lnk")
		require.NoError(t, os.Symlink(f, lnk))
		require.ErrorContains(t, enforceCredentialFilePermissions(afero.NewOsFs(), lnk), "must not be a symlink")

		_, err = pm.Login("admin", "password123", true)
		require.NoError(t, err)
		si, err := os.Stat(sessionPathForConfig(cfgFile))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), si.Mode().Perm())

		credPath := credentialPathForConfig(cfgFile)
		require.NoError(t, os.Chmod(credPath, 0o644))
		_, err = NewAuthManager(cfgFile, time.Hour)
		require.NoError(t, err)
		ci, err := os.Stat(credPath)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), ci.Mode().Perm())
	}
}

func TestSetupAuth_LockoutAndRateLimit(t *testing.T) {
	newRT := func(t *testing.T, secret string) *core.APIRuntime {
		t.Helper()
		mgr, err := NewAuthManager(filepath.Join(t.TempDir(), "config.yaml"), time.Hour, func(k string) (string, bool) {
			if k == "JAVINIZER_SETUP_SECRET" && secret != "" {
				return secret, true
			}
			return "", false
		})
		require.NoError(t, err)
		deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{}, Auth: mgr}
		deps.CoreDeps.SetConfig(config.DefaultConfig(nil, nil))
		rt := core.NewAPIRuntime(deps)
		rt.InitAPIConfig()
		return rt
	}
	post := func(r *gin.Engine, secret, addr string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", strings.NewReader(`{"username":"admin","password":"password123"}`))
		req.Header.Set("Content-Type", "application/json")
		if secret != "" {
			req.Header.Set("X-Setup-Secret", secret)
		}
		req.RemoteAddr = addr
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}

	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	tracker := newSetupAttemptTracker()
	tracker.nowFn = func() time.Time { return now }
	r := gin.New()
	r.POST("/api/v1/auth/setup", setupAuthWithTracker(newRT(t, "correct-secret"), tracker))
	for i := 0; i < maxFailedSetupAttempts; i++ {
		require.Equal(t, http.StatusForbidden, post(r, "wrong-secret", "203.0.113.10:12345"))
	}
	assert.Equal(t, http.StatusTooManyRequests, post(r, "correct-secret", "203.0.113.10:12345"))
	now = now.Add(setupLockoutDuration + time.Second)
	assert.Equal(t, http.StatusOK, post(r, "correct-secret", "203.0.113.10:12345"))

	tracker2 := newSetupAttemptTracker()
	tracker2.nowFn = func() time.Time { return now }
	r2 := gin.New()
	r2.POST("/api/v1/auth/setup", setupAuthWithTracker(newRT(t, ""), tracker2))
	for i := 0; i < 3; i++ {
		require.Equal(t, http.StatusForbidden, post(r2, "", "203.0.113.20:12345"))
	}
	now = now.Add(failedSetupWindow + time.Second)
	for i := 0; i < maxFailedSetupAttempts; i++ {
		require.Equal(t, http.StatusForbidden, post(r2, "", "203.0.113.20:12345"))
	}
	assert.Equal(t, http.StatusTooManyRequests, post(r2, "", "127.0.0.1:12345"))

	r3 := gin.New()
	_ = r3.SetTrustedProxies(nil)
	RegisterPublicRoutes(r3.Group("/api/v1"), newRT(t, "bootstrap-secret"))
	var saw429 bool
	for i := 0; i < setupRateLimitBurst+2; i++ {
		if post(r3, "bootstrap-secret", "127.0.0.1:50000") == http.StatusTooManyRequests {
			saw429 = true
			break
		}
	}
	assert.True(t, saw429)
}
