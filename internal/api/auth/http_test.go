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

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	defaultSetupArgon2Params = argon2Params{Memory: 8, Time: 1, Threads: 1, KeyLen: 32}
	os.Exit(m.Run())
}

var adminCreds = map[string]string{"username": "admin", "password": "password123"}

type (
	failingTokenUsageRepo struct {
		database.ApiTokenRepositoryInterface
		revoked             bool
		seenHash, updatedID string
	}
	stubAuthProvider struct {
		initialized                 bool
		authErr, setupErr, loginErr error
		loginCalls                  int
	}
	sessionFailureFS struct {
		afero.Fs
		denyRemove bool
	}
	errorReader struct{ err error }
)

func (r *failingTokenUsageRepo) FindByTokenHash(_ context.Context, h string) (*models.ApiToken, error) {
	r.seenHash = h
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
func (f sessionFailureFS) Remove(name string) error {
	if f.denyRemove && name == "/sessions.json" {
		return os.ErrPermission
	}
	return f.Fs.Remove(name)
}
func (r *errorReader) Read([]byte) (int, error) { return 0, r.err }

func newMgr(t *testing.T, cfg string, ttl time.Duration) *AuthManager {
	t.Helper()
	m, err := NewAuthManager(cfg, ttl)
	require.NoError(t, err)
	return m
}

func setupAuthServer(t *testing.T, secret string, mutate func(*config.Config)) (*gin.Engine, *core.APIDeps) {
	t.Helper()
	if secret != "" {
		t.Setenv("JAVINIZER_SETUP_SECRET", secret)
	}
	cfg := config.DefaultConfig(nil, nil)
	if mutate != nil {
		mutate(cfg)
	}
	cf := filepath.Join(t.TempDir(), "config.yaml")
	deps := testkit.CreateTestDeps(t, cfg, cf)
	deps.Repos.ApiTokenRepo = database.NewApiTokenRepository(deps.CoreDeps.DB)
	mgr := newMgr(t, cf, time.Hour)
	mgr.SetApiTokenRepo(deps.Repos.ApiTokenRepo)
	deps.Auth = mgr
	rt := core.NewAPIRuntime(deps)
	rs := rt.EnsureRuntime()
	rs.ResetWebSocketHub()
	rs.SetWebSocketUpgrader(websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }})
	r, rt := gin.Default(), testkit.GetTestRuntime(deps)
	system.RegisterCoreRoutes(r, rt)
	realtime.RegisterRoutes(r, rt, RequireTokenOrSession(rt))
	v1 := r.Group("/api/v1")
	RegisterPublicRoutes(v1, rt)
	p := v1.Group("")
	p.Use(RequireTokenOrSession(rt))
	md := movie.NewMovieDeps(deps.Repos.MovieRepo, movie.WithWorkflow(rt.GetWorkflow))
	md.AllowedDirs = rt.GetAPIConfig().AllowedDirectories
	movie.RegisterRoutes(p, p, md)
	actress.RegisterRoutes(p, p, actress.NewActressDeps(deps.Repos.ContentRepos, deps.Repos.TranslationRepos))
	genre.RegisterRoutes(p, genre.NewGenreDeps(deps.Repos.ReplacementRepos, deps.Repos.TranslationRepos), func() {})
	system.RegisterRoutes(p, p, rt)
	apiversion.RegisterRoutes(p, deps)
	file.RegisterRoutes(p, p, rt)
	batch.RegisterRoutes(p, p, rt)
	history.RegisterRoutes(p, p, deps.Repos.HistoryRepo)
	jobs.RegisterRoutes(p, p, jobs.NewJobDeps(deps.Repos.JobRepo, deps.Repos.BatchFileOpRepo, deps.JobStore, deps.Reverter, deps.EventEmitter, rt.GetAPIConfig().AllowRevert))
	events.RegisterRoutes(p, deps.Repos.EventRepo)
	token.RegisterRoutes(p, p, token.NewTokenService(deps.Repos.ApiTokenRepo))
	t.Cleanup(func() { testkit.CleanupServerHub(t, testkit.GetTestRuntime(deps)); _ = deps.CoreDeps.DB.Close() })
	return r, deps
}

func setupAuthenticatedTestServer(t *testing.T) (*gin.Engine, *core.APIDeps) {
	t.Helper()
	return setupAuthServer(t, "test-bootstrap-secret", nil)
}

func doAuthReq(t *testing.T, r http.Handler, method, path string, payload any, cookie *http.Cookie, hdrs ...string) *httptest.ResponseRecorder {
	t.Helper()
	var body []byte
	switch v := payload.(type) {
	case nil:
	case string:
		body = []byte(v)
	default:
		var err error
		body, err = json.Marshal(v)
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
	for i := 0; i+1 < len(hdrs); i += 2 {
		req.Header.Set(hdrs[i], hdrs[i+1])
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func serveJSON(t *testing.T, r http.Handler, method, path string, payload any, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	return doAuthReq(t, r, method, path, payload, cookie)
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
	w := serveJSON(t, r, http.MethodPost, "/api/v1/auth/setup", adminCreds, nil)
	require.Equal(t, http.StatusOK, w.Code)
	return sessionCookieFrom(t, w)
}

func newFastMgr(t *testing.T) (*AuthManager, string) {
	t.Helper()
	cf := filepath.Join(t.TempDir(), "config.yaml")
	m := newMgr(t, cf, time.Hour)
	m.argon2Params = argon2Params{Memory: 1024, Time: 1, Threads: 1, KeyLen: 32}
	require.NoError(t, m.Setup("admin", "password123"))
	return m, cf
}

func TestAuthManager_CoreAndArgon2(t *testing.T) {
	t.Parallel()
	assert.Equal(t, [4]uint32{64 * 1024, 1, 4, 32}, [4]uint32{defaultArgon2Memory, defaultArgon2Time, uint32(defaultArgon2Threads), defaultArgon2KeyLen})
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	m := newMgr(t, cfg, time.Hour)
	assert.False(t, m.IsInitialized())
	assert.ErrorIs(t, m.Setup("", "password123"), ErrInvalidUsername)
	assert.ErrorIs(t, m.Setup("admin", "short"), ErrWeakPassword)
	require.NoError(t, m.Setup("admin", "password123"))
	assert.True(t, m.IsInitialized())
	assert.ErrorIs(t, m.Setup("another", "password123"), ErrAuthAlreadySet)
	u, ok := m.Username()
	require.True(t, ok)
	assert.Equal(t, "admin", u)
	_, err := m.Login("admin", "wrong-password", false)
	assert.ErrorIs(t, err, ErrInvalidCredentials)
	sid, err := m.Login("admin", "password123", false)
	require.NoError(t, err)
	su, err := m.AuthenticateSession(sid)
	require.NoError(t, err)
	assert.Equal(t, "admin", su)
	m.Logout(sid)
	_, err = m.AuthenticateSession(sid)
	assert.ErrorIs(t, err, ErrInvalidSession)

	reloaded := newMgr(t, cfg, time.Hour)
	assert.True(t, reloaded.IsInitialized())
	sid, err = reloaded.Login("admin", "password123", false)
	require.NoError(t, err)
	assert.NotEmpty(t, sid)

	pm := newMgr(t, filepath.Join(t.TempDir(), "config.yaml"), time.Hour)
	pm.argon2Params = argon2Params{Memory: defaultArgon2Memory, Time: defaultArgon2Time, Threads: defaultArgon2Threads, KeyLen: defaultArgon2KeyLen}
	require.NoError(t, pm.Setup("admin", "password123"))
	psid, err := pm.Login("admin", "password123", false)
	require.NoError(t, err)
	pu, err := pm.AuthenticateSession(psid)
	require.NoError(t, err)
	assert.Equal(t, "admin", pu)

	if runtime.GOOS != "windows" {
		symDir := t.TempDir()
		symCfg := filepath.Join(symDir, "config.yaml")
		sm := newMgr(t, symCfg, time.Hour)
		tmpTarget := filepath.Join(symDir, "symlink-target.txt")
		require.NoError(t, os.WriteFile(tmpTarget, []byte("original"), 0o600))
		require.NoError(t, os.Symlink(tmpTarget, credentialPathForConfig(symCfg)+".tmp"))
		require.NoError(t, sm.Setup("admin", "password123"))
		tb, err := os.ReadFile(tmpTarget)
		require.NoError(t, err)
		assert.Equal(t, "original", string(tb))
	}
}

func TestAuthManager_SessionLifetimeBoundsAndRateLimit(t *testing.T) {
	t.Parallel()
	em := newMgr(t, filepath.Join(t.TempDir(), "config.yaml"), 20*time.Millisecond)
	require.NoError(t, em.Setup("admin", "password123"))
	esid, err := em.Login("admin", "password123", false)
	require.NoError(t, err)
	time.Sleep(40 * time.Millisecond)
	_, err = em.AuthenticateSession(esid)
	assert.ErrorIs(t, err, ErrInvalidSession)

	cfg, base := filepath.Join(t.TempDir(), "config.yaml"), time.Now()
	m := newMgr(t, cfg, time.Hour)
	require.NoError(t, m.Setup("admin", "password123"))
	m.nowFn = func() time.Time { return base }
	eph, err := m.Login("admin", "password123", false)
	require.NoError(t, err)
	rem, err := m.Login("admin", "password123", true)
	require.NoError(t, err)
	base = base.Add(2 * time.Hour)
	reloaded := newMgr(t, cfg, time.Hour)
	reloaded.nowFn = func() time.Time { return base }
	for _, am := range []*AuthManager{m, reloaded} {
		_, err = am.AuthenticateSession(eph)
		assert.ErrorIs(t, err, ErrInvalidSession)
		u, err := am.AuthenticateSession(rem)
		assert.NoError(t, err)
		assert.Equal(t, "admin", u)
	}

	now := time.Now()
	m.nowFn = func() time.Time { now = now.Add(time.Millisecond); return now }
	first, err := m.Login("admin", "password123", false)
	require.NoError(t, err)
	for range maxActiveSessions + 32 {
		_, err = m.Login("admin", "password123", false)
		require.NoError(t, err)
	}
	m.mu.RLock()
	assert.LessOrEqual(t, len(m.sessions), maxActiveSessions)
	m.mu.RUnlock()
	_, err = m.AuthenticateSession(first)
	assert.ErrorIs(t, err, ErrInvalidSession)

	rl, rnow := newMgr(t, filepath.Join(t.TempDir(), "config.yaml"), time.Hour), time.Now()
	require.NoError(t, rl.Setup("admin", "password123"))
	rl.nowFn = func() time.Time { return rnow }
	for range maxFailedLoginAttempts {
		_, err = rl.Login("admin", "wrong", false)
		assert.ErrorIs(t, err, ErrInvalidCredentials)
	}
	_, err = rl.Login("admin", "password123", false)
	assert.ErrorIs(t, err, ErrLoginRateLimited)
	rnow = rnow.Add(loginLockoutDuration + time.Second)
	sid, err := rl.Login("admin", "password123", false)
	require.NoError(t, err)
	assert.NotEmpty(t, sid)
}

func TestAuth_FirstRunSetupLoginLogoutAndWebSocket(t *testing.T) {
	r, _ := setupAuthenticatedTestServer(t)
	wrong := map[string]string{"username": "admin", "password": "wrong"}
	for _, tc := range []struct {
		m, p string
		body any
		code int
	}{
		{"GET", "/api/v1/config", nil, 503}, {"GET", "/ws/progress", nil, 503}, {"POST", "/api/v1/auth/login", adminCreds, 503},
		{"POST", "/api/v1/auth/setup", map[string]string{"username": "admin", "password": "short"}, 400},
		{"POST", "/api/v1/auth/setup", map[string]string{"username": "", "password": "password123"}, 400},
	} {
		assert.Equal(t, tc.code, serveJSON(t, r, tc.m, tc.p, tc.body, nil).Code, tc.p)
	}
	st := parseAuthStatus(t, serveJSON(t, r, "GET", "/api/v1/auth/status", nil, nil))
	assert.False(t, st.Initialized || st.Authenticated)
	assert.Empty(t, st.Username)

	setupW := serveJSON(t, r, "POST", "/api/v1/auth/setup", adminCreds, nil)
	require.Equal(t, 200, setupW.Code)
	st = parseAuthStatus(t, setupW)
	assert.True(t, st.Initialized && st.Authenticated)
	assert.Equal(t, "admin", st.Username)
	cookie := sessionCookieFrom(t, setupW)
	for _, tc := range []struct {
		m, p string
		body any
		c    *http.Cookie
		code int
	}{
		{"GET", "/api/v1/config", nil, cookie, 200}, {"GET", "/api/v1/config", nil, nil, 401},
		{"GET", "/ws/progress", nil, nil, 401}, {"GET", "/ws/progress", nil, cookie, 400},
		{"POST", "/api/v1/auth/setup", map[string]any{}, nil, 409}, {"POST", "/api/v1/auth/setup", adminCreds, nil, 409},
	} {
		assert.Equal(t, tc.code, serveJSON(t, r, tc.m, tc.p, tc.body, tc.c).Code, tc.p)
	}
	stW := serveJSON(t, r, "GET", "/api/v1/auth/status", nil, &http.Cookie{Name: sessionCookieName, Value: "definitely-invalid"})
	st = parseAuthStatus(t, stW)
	assert.True(t, st.Initialized && !st.Authenticated)
	assert.Equal(t, -1, sessionCookieFrom(t, stW).MaxAge)
	assert.Equal(t, 200, serveJSON(t, r, "POST", "/api/v1/auth/logout", nil, cookie).Code)
	assert.Equal(t, 401, serveJSON(t, r, "GET", "/api/v1/config", nil, cookie).Code)
	assert.Equal(t, 401, serveJSON(t, r, "POST", "/api/v1/auth/login", wrong, nil).Code)
	loginW := serveJSON(t, r, "POST", "/api/v1/auth/login", adminCreds, nil)
	require.Equal(t, 200, loginW.Code)
	assert.Equal(t, 200, serveJSON(t, r, "GET", "/api/v1/config", nil, sessionCookieFrom(t, loginW)).Code)
}

func TestAuth_RememberMePersistenceAndLoginRateLimit(t *testing.T) {
	for _, remember := range []bool{true, false} {
		r, deps := setupAuthenticatedTestServer(t)
		assert.Equal(t, 200, serveJSON(t, r, "POST", "/api/v1/auth/logout", nil, doSetup(t, r)).Code)
		w := serveJSON(t, r, "POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": "password123", "remember_me": remember}, nil)
		require.Equal(t, 200, w.Code)
		sc := sessionCookieFrom(t, w)
		u, err := newMgr(t, deps.ConfigFile, time.Hour).AuthenticateSession(sc.Value)
		if remember {
			assert.Greater(t, sc.MaxAge, 0)
			require.NoError(t, err)
			assert.Equal(t, "admin", u)
		} else {
			assert.Equal(t, 0, sc.MaxAge)
			assert.ErrorIs(t, err, ErrInvalidSession)
		}
	}
	r, _ := setupAuthenticatedTestServer(t)
	doSetup(t, r)
	for range maxFailedLoginAttempts {
		assert.Equal(t, 401, serveJSON(t, r, "POST", "/api/v1/auth/login", map[string]string{"username": "admin", "password": "wrong"}, nil).Code)
	}
	assert.Equal(t, 429, serveJSON(t, r, "POST", "/api/v1/auth/login", adminCreds, nil).Code)
}

func TestAuth_SessionCookieSecurityAndSetupAccess(t *testing.T) {
	for _, tc := range []struct {
		name           string
		trustedProxies []string
		forceSecure    bool
		addr, fp, fwd  string
		tls, want      bool
	}{
		{"plain", nil, false, "", "", "", false, false}, {"tls", nil, false, "", "", "", true, true},
		{"ignores untrusted", nil, false, "", "https", "for=1.2.3.4;proto=https", false, false},
		{"trusted fwd", []string{"127.0.0.1"}, false, "127.0.0.1:12345", "https", "", false, true},
		{"untrusted fwd", []string{"10.0.0.1"}, false, "192.168.1.1:12345", "https", "", false, false},
		{"force secure", nil, true, "", "", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := setupAuthServer(t, "test-bootstrap-secret", func(cfg *config.Config) {
				cfg.API.Security.TrustedProxies, cfg.API.Security.ForceSecureCookies = tc.trustedProxies, tc.forceSecure
			})
			req := httptest.NewRequest("POST", "/api/v1/auth/setup", strings.NewReader(`{"username":"admin","password":"password123"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Setup-Secret", "test-bootstrap-secret")
			for _, kv := range [][2]string{{"X-Forwarded-Proto", tc.fp}, {"Forwarded", tc.fwd}} {
				if kv[1] != "" {
					req.Header.Set(kv[0], kv[1])
				}
			}
			if tc.addr != "" {
				req.RemoteAddr = tc.addr
			}
			if tc.tls {
				req.TLS = &tls.ConnectionState{}
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, 200, w.Code)
			assert.Equal(t, tc.want, sessionCookieFrom(t, w).Secure)
		})
	}
	for _, tc := range []struct {
		name, secret, envCIDR, addr, hdr, xff, errSub string
		code                                          int
	}{
		{"missing secret", "s", "", "", "", "", "bootstrap secret", 403}, {"wrong secret", "s", "", "", "wrong", "", "bootstrap secret", 403},
		{"right secret", "s", "", "", "s", "", "", 200}, {"localhost", "", "", "127.0.0.1:12345", "", "", "", 200},
		{"docker allowed", "", "172.16.0.0/12", "172.30.0.1:12345", "", "", "", 200},
		{"lan rejected", "", "", "192.168.1.100:12345", "", "", "trusted network", 403},
		{"spoofed xff", "", "", "203.0.113.5:12345", "", "127.0.0.1", "", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.envCIDR != "" {
				t.Setenv("JAVINIZER_SETUP_TRUSTED_CIDRS", tc.envCIDR)
			}
			r, _ := setupAuthServer(t, tc.secret, nil)
			req := httptest.NewRequest("POST", "/api/v1/auth/setup", strings.NewReader(`{"username":"admin","password":"password123"}`))
			req.Header.Set("Content-Type", "application/json")
			for _, kv := range [][2]string{{"X-Setup-Secret", tc.hdr}, {"X-Forwarded-For", tc.xff}} {
				if kv[1] != "" {
					req.Header.Set(kv[0], kv[1])
				}
			}
			if tc.addr != "" {
				req.RemoteAddr = tc.addr
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			assert.Equal(t, tc.code, w.Code)
			if tc.errSub != "" {
				assert.Contains(t, w.Body.String(), tc.errSub)
			}
		})
	}
}

func TestRequireTokenOrSession_Matrix(t *testing.T) {
	r, deps := setupAuthenticatedTestServer(t)
	cookie, svc := doSetup(t, r), token.NewTokenService(deps.Repos.ApiTokenRepo)
	_, tok, err := svc.Create(context.Background(), "test-token")
	require.NoError(t, err)
	assert.Equal(t, 200, serveBearer(r, "GET", "/api/v1/config", tok, nil).Code)
	tokens, err := svc.List(context.Background())
	require.NoError(t, err)
	require.NotNil(t, tokens[0].LastUsedAt)
	assert.WithinDuration(t, time.Now(), *tokens[0].LastUsedAt, 5*time.Second)
	assert.Equal(t, 200, serveBearer(r, "GET", "/api/v1/config", tok, cookie).Code)
	assert.Equal(t, 200, serveJSON(t, r, "GET", "/api/v1/config", nil, cookie).Code)
	assert.Equal(t, 200, doAuthReq(t, r, "GET", "/api/v1/config", nil, cookie, "Authorization", "Basic dXNlcjpwYXNz").Code)
	for _, bad := range []string{"jv_invalidtoken1234567890abcdef", "not_a_jv_token", "", "   "} {
		w := serveBearer(r, "GET", "/api/v1/config", bad, nil)
		assert.Equal(t, 401, w.Code)
		assert.Contains(t, w.Body.String(), "invalid or revoked token")
	}
	wNoAuth := serveJSON(t, r, "GET", "/api/v1/config", nil, nil)
	assert.Equal(t, 401, wNoAuth.Code)
	assert.Contains(t, wNoAuth.Body.String(), "authentication required")

	_, tok2, err := svc.Create(context.Background(), "test-token")
	require.NoError(t, err)
	assert.Equal(t, 200, serveBearer(r, "GET", "/api/v1/config", tok2, nil).Code)
	_, newTok, err := svc.Regenerate(context.Background(), tokens[0].ID)
	require.NoError(t, err)
	assert.Equal(t, 401, serveBearer(r, "GET", "/api/v1/config", tok, nil).Code)
	assert.Equal(t, 200, serveBearer(r, "GET", "/api/v1/config", newTok, nil).Code)
	require.NoError(t, svc.Revoke(context.Background(), tokens[0].ID))
	assert.Equal(t, 401, serveBearer(r, "GET", "/api/v1/config", newTok, nil).Code)

	var method, tokenID, user string
	ctxR := gin.New()
	ctxR.GET("/t", RequireTokenOrSession(testkit.GetTestRuntime(deps)), func(c *gin.Context) {
		method, tokenID, user = c.GetString("auth_method"), c.GetString("token_id"), c.GetString("auth_username")
		c.Status(200)
	})
	assert.Equal(t, 200, serveBearer(ctxR, "GET", "/t", tok2, nil).Code)
	assert.Equal(t, "token", method)
	assert.NotEmpty(t, tokenID)
	assert.Equal(t, "api_token", user)
	assert.Equal(t, 200, serveJSON(t, ctxR, "GET", "/t", nil, cookie).Code)
	assert.Equal(t, "session", method)
	assert.Equal(t, "admin", user)

	uninitR, _ := setupAuthenticatedTestServer(t)
	assert.Equal(t, 503, serveBearer(uninitR, "GET", "/api/v1/config", "jv_some", nil).Code)
	assert.Equal(t, 503, serveJSON(t, uninitR, "GET", "/api/v1/config", nil, nil).Code)

	called := false
	nilR := gin.New()
	nilR.GET("/test", RequireTokenOrSession(nil), func(*gin.Context) { called = true })
	assert.Equal(t, 503, serveJSON(t, nilR, "GET", "/test", nil, nil).Code)
	assert.False(t, called)

	noopDeps := testkit.CreateTestDeps(t, config.DefaultConfig(nil, nil), "")
	noopDeps.Auth = testkit.NoOpAuth{}
	noopR := gin.New()
	noopR.GET("/test", requireTokenOrSession(testkit.GetTestRuntime(noopDeps)), func(c *gin.Context) { called = true; c.Status(200) })
	assert.Equal(t, 200, serveJSON(t, noopR, "GET", "/test", nil, nil).Code)
	assert.True(t, called)
}

func TestAuthHelpers_CIDRPeerIPTrustedAndSecure(t *testing.T) {
	assert.Nil(t, parseCIDRList(""))
	assert.Len(t, parseCIDRList("10.0.0.0/8,not-a-cidr,, 192.168.0.0/16 "), 2)
	assert.True(t, parseCIDRList("10.0.0.0/8")[0].Contains(net.ParseIP("10.1.2.3")))
	for in, want := range map[string]string{"192.168.1.1:12345": "192.168.1.1", "192.168.1.1": "192.168.1.1", "[::1]:12345": "::1"} {
		assert.Equal(t, want, peerIP(in))
	}
	for ip, want := range map[string]bool{"127.0.0.1": true, "::1": true, "[::1]": true, "192.168.1.1": false, "not-an-ip": false} {
		assert.Equal(t, want, isTrustedClient(ip, nil))
	}
	assert.False(t, isSecureRequest(nil, nil))
	assert.Nil(t, securityConfig(nil))
	for _, tc := range []struct {
		addr    string
		trusted []string
		want    bool
	}{
		{"10.1.2.3:43210", []string{"10.0.0.0/8"}, true}, {"127.0.0.1:43210", []string{"127.0.0.1/32"}, true},
		{"[0:0:0:0:0:0:0:1]:43210", []string{"::1"}, true}, {"[fd00::42]:43210", []string{"fd00::/8"}, true},
		{"192.168.1.5:43210", []string{"10.0.0.0/8"}, false}, {"10.1.2.3:43210", []string{"not-a-cidr/99"}, false},
		{"10.1.2.3:43210", []string{"   ", "10.0.0.0/8"}, true}, {"unix-proxy", []string{"10.0.0.0/8"}, false}, {"unix-proxy", []string{"unix-proxy"}, true},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = tc.addr
		req.Header.Set("X-Forwarded-Proto", "https")
		assert.Equal(t, tc.want, isSecureRequest(req, &core.SecurityNarrowConfig{TrustedProxies: tc.trusted}), tc.addr)
	}
	mgr, cf := newFastMgr(t)
	_, ok := any(mgr).(authDisabler)
	assert.False(t, ok)
	_, ok = any(testkit.NoOpAuth{}).(authDisabler)
	assert.True(t, ok)
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.TrustedProxies = []string{"127.0.0.1"}
	deps := testkit.CreateTestDeps(t, cfg, cf)
	deps.Auth = mgr
	rt := core.NewAPIRuntime(deps)
	t.Cleanup(rt.Shutdown)
	rt.SetConfig(cfg)
	r := gin.New()
	r.GET("/protected", RequireTokenOrSession(rt), func(c *gin.Context) { c.Status(200) })
	for _, tc := range []struct {
		force    bool
		proxies  []string
		addr, fp string
	}{
		{false, []string{"127.0.0.1"}, "127.0.0.1:43210", "https"},
		{true, nil, "198.51.100.10:43210", ""},
	} {
		c := cfg.Clone()
		c.API.Security.ForceSecureCookies, c.API.Security.TrustedProxies = tc.force, tc.proxies
		rt.SetConfig(c)
		req := httptest.NewRequest("GET", "/protected", nil)
		req.RemoteAddr = tc.addr
		if tc.fp != "" {
			req.Header.Set("X-Forwarded-Proto", tc.fp)
		}
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "invalid"})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, 401, w.Code)
		assert.True(t, sessionCookieFrom(t, w).Secure)
	}
}

func TestAuthManager_ConcurrencyAndLockout(t *testing.T) {
	mgr, _ := newFastMgr(t)
	existing, err := mgr.Login("admin", "password123", false)
	require.NoError(t, err)
	block := func(m *AuthManager) (chan struct{}, chan error) {
		ent, rel, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		m.verifyCredentialsFn = func(c *storedCredentials, u, p string) bool { close(ent); <-rel; return verifyCredentials(c, u, p) }
		go func() { _, e := m.Login("admin", "password123", false); done <- e }()
		<-ent
		return rel, done
	}
	rel, done := block(mgr)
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
		close(rel)
		t.Fatal("AuthenticateSession blocked during verification")
	}
	close(rel)
	require.NoError(t, <-done)
	rel, done = block(mgr)
	mgr.mu.Lock()
	mgr.loginBlockedUntil = mgr.nowFn().Add(time.Minute)
	mgr.mu.Unlock()
	close(rel)
	assert.ErrorIs(t, <-done, ErrLoginRateLimited)

	mgr2, _ := newFastMgr(t)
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
	start, errs := make(chan struct{}), make(chan error, attempts)
	var wg sync.WaitGroup
	for range attempts {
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

func TestAuthHandlers_NilAndProviderFailures(t *testing.T) {
	nilDeps := &core.APIDeps{}
	nilRT := testkit.GetTestRuntime(nilDeps)
	nilDeps.Auth = nil
	for _, tc := range []struct {
		m, p, body string
		h          gin.HandlerFunc
		code       int
	}{
		{"POST", "/l", `{"username":"a","password":"password123"}`, loginAuth(nil), 503}, {"POST", "/l", `{"username":"a","password":"password123"}`, loginAuth(nilRT), 503},
		{"GET", "/s", "", getAuthStatus(nil), 503}, {"GET", "/s", "", getAuthStatus(nilRT), 503},
		{"POST", "/u", `{"username":"a","password":"password123"}`, setupAuth(nil), 503}, {"POST", "/u", `{"username":"a","password":"password123"}`, setupAuth(nilRT), 503},
		{"POST", "/o", "", logoutAuth(nil), 200},
	} {
		r := gin.New()
		r.Handle(tc.m, tc.p, tc.h)
		assert.Equal(t, tc.code, doAuthReq(t, r, tc.m, tc.p, tc.body, nil).Code)
	}
	called, sidCookie := false, &http.Cookie{Name: sessionCookieName, Value: "s"}
	deps := testkit.CreateTestDeps(t, config.DefaultConfig(nil, nil), "")
	deps.Auth = &stubAuthProvider{initialized: true, authErr: ErrAuthNotInitialized}
	for _, rt := range []*core.APIRuntime{nilRT, testkit.GetTestRuntime(deps)} {
		r := gin.New()
		r.GET("/t", requireTokenOrSession(rt), func(*gin.Context) { called = true })
		assert.Equal(t, 503, serveJSON(t, r, "GET", "/t", nil, sidCookie).Code)
		assert.False(t, called)
	}
	mgr, _ := newFastMgr(t)
	deps.Auth = mgr
	invR := gin.New()
	invR.POST("/login", loginAuth(testkit.GetTestRuntime(deps)))
	assert.Equal(t, 400, doAuthReq(t, invR, "POST", "/login", "not json", nil).Code)

	repo := &failingTokenUsageRepo{}
	m := &AuthManager{credentials: &storedCredentials{Username: "admin"}}
	m.SetApiTokenRepo(repo)
	deps.Auth = m
	tokR := gin.New()
	tokR.GET("/protected", requireTokenOrSession(core.NewAPIRuntime(deps)), func(c *gin.Context) {
		assert.Equal(t, "token", c.GetString("auth_method"))
		assert.Equal(t, "token-one", c.GetString("token_id"))
		c.Status(204)
	})
	raw := token.TokenPrefix + "test-token"
	assert.Equal(t, 204, serveBearer(tokR, "GET", "/protected", raw, nil).Code)
	assert.Equal(t, token.HashToken(raw), repo.seenHash)
	assert.Equal(t, "token-one", repo.updatedID)
	m2 := &AuthManager{}
	m2.SetApiTokenRepo(&failingTokenUsageRepo{revoked: true})
	_, err := m2.ValidateToken(context.Background(), "hash")
	require.ErrorContains(t, err, "token revoked")
	t.Setenv("JAVINIZER_TEST_AUTH_ENV", "fallback")
	assert.Equal(t, "fallback", (&AuthManager{}).GetEnv("JAVINIZER_TEST_AUTH_ENV"))

	privErr := errors.New("private backend failure")
	for _, tc := range []struct {
		msg, errCode string
		setup        bool
		p            stubAuthProvider
		code, calls  int
	}{
		{"failed to initialize authentication", "", true, stubAuthProvider{setupErr: privErr}, 500, 0},
		{"authentication is already initialized", "AUTH_USER_EXISTS", true, stubAuthProvider{setupErr: ErrAuthAlreadySet}, 409, 0},
		{"failed to create authenticated session", "", true, stubAuthProvider{loginErr: privErr}, 500, 1},
		{"authentication failed", "", false, stubAuthProvider{initialized: true, loginErr: privErr}, 500, 1},
	} {
		d := testkit.CreateTestDeps(t, config.DefaultConfig(nil, nil), "")
		d.Auth = &tc.p
		rt, hr := core.NewAPIRuntime(d), gin.New()
		if tc.setup {
			hr.POST("/auth", setupAuth(rt))
		} else {
			hr.POST("/auth", loginAuth(rt))
		}
		rq := httptest.NewRequest("POST", "/auth", strings.NewReader(`{"username":"admin","password":"test password"}`))
		rq.Header.Set("Content-Type", "application/json")
		rq.RemoteAddr = "127.0.0.1:1234"
		rec := httptest.NewRecorder()
		hr.ServeHTTP(rec, rq)
		require.Equal(t, tc.code, rec.Code)
		require.Contains(t, rec.Body.String(), tc.msg)
		require.NotContains(t, rec.Body.String(), "private backend failure")
		require.Empty(t, rec.Result().Cookies())
		require.Equal(t, tc.calls, tc.p.loginCalls)
		if tc.errCode != "" {
			var er contracts.ErrorResponse
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &er))
			assert.Equal(t, tc.errCode, er.Code)
		}
	}
}

func TestSessionIDSourcesAndDesktopPaths(t *testing.T) {
	for _, tc := range []struct{ cookie, header, query, want string }{
		{"cookie-sid", "header-sid", "query-sid", "cookie-sid"}, {"", "header-sid", "query-sid", "header-sid"},
		{"", "", "query-sid", "query-sid"}, {"", "", "", ""},
		{"   ", "header-sid", "", "header-sid"}, {"", "  ", "query-sid", "query-sid"}, {"", "", "  ", ""},
	} {
		c, target := func() (*gin.Context, string) {
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			return ctx, "/api/v1/auth/status"
		}()
		if tc.query != "" {
			target += "?" + url.Values{"session": {tc.query}}.Encode()
		}
		c.Request = httptest.NewRequest("GET", target, nil)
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
		target, hdr string
		want        bool
	}{
		{"/api/v1/auth/status", sid, true}, {"/api/v1/auth/status?" + url.Values{"session": {sid}}.Encode(), "", true}, {"/api/v1/auth/status", "", false},
	} {
		var hdrs []string
		if tc.hdr != "" {
			hdrs = []string{"X-Session-ID", tc.hdr}
		}
		w := doAuthReq(t, r, "GET", tc.target, nil, nil, hdrs...)
		require.Equal(t, 200, w.Code)
		st := parseAuthStatus(t, w)
		assert.True(t, st.Initialized)
		assert.Equal(t, tc.want, st.Authenticated)
	}
	assert.Equal(t, 200, doAuthReq(t, r, "POST", "/api/v1/auth/logout", nil, nil, "X-Session-ID", sid).Code)
	assert.False(t, parseAuthStatus(t, doAuthReq(t, r, "GET", "/api/v1/auth/status", nil, nil, "X-Session-ID", sid)).Authenticated)
}

func TestSessionManagerEdgePaths(t *testing.T) {
	now, salt, params := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), []byte("fixed test salt"), argon2Params{Memory: 8, Time: 1, Threads: 1, KeyLen: 16}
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
		v, ok := map[string]string{"JAVINIZER_E2E_AUTH": "true", "JAVINIZER_E2E_USERNAME": "   ", "JAVINIZER_E2E_PASSWORD": "test password"}[k]
		return v, ok
	})
	require.Nil(t, e2e)
	require.ErrorIs(t, err, ErrInvalidUsername)
	require.ErrorContains(t, err, "e2e auth auto-setup failed")

	pm := newMgr(t, filepath.Join(t.TempDir(), "config.yaml"), time.Hour)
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
}

func TestSetupAuth_LockoutAndRateLimit(t *testing.T) {
	newRT := func(secret string) *core.APIRuntime {
		mgr, err := NewAuthManager(filepath.Join(t.TempDir(), "config.yaml"), time.Hour, func(k string) (string, bool) {
			return secret, k == "JAVINIZER_SETUP_SECRET" && secret != ""
		})
		require.NoError(t, err)
		deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{}, Auth: mgr}
		deps.CoreDeps.SetConfig(config.DefaultConfig(nil, nil))
		rt := core.NewAPIRuntime(deps)
		rt.InitAPIConfig()
		return rt
	}
	post := func(r *gin.Engine, secret, addr string) int {
		req := httptest.NewRequest("POST", "/api/v1/auth/setup", strings.NewReader(`{"username":"admin","password":"password123"}`))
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
	r.POST("/api/v1/auth/setup", setupAuthWithTracker(newRT("correct-secret"), tracker))
	for range maxFailedSetupAttempts {
		require.Equal(t, 403, post(r, "wrong-secret", "203.0.113.10:12345"))
	}
	assert.Equal(t, 429, post(r, "correct-secret", "203.0.113.10:12345"))
	now = now.Add(setupLockoutDuration + time.Second)
	assert.Equal(t, 200, post(r, "correct-secret", "203.0.113.10:12345"))

	tracker2 := newSetupAttemptTracker()
	tracker2.nowFn = func() time.Time { return now }
	r2 := gin.New()
	r2.POST("/api/v1/auth/setup", setupAuthWithTracker(newRT(""), tracker2))
	for range 3 {
		require.Equal(t, 403, post(r2, "", "203.0.113.20:12345"))
	}
	now = now.Add(failedSetupWindow + time.Second)
	for range maxFailedSetupAttempts {
		require.Equal(t, 403, post(r2, "", "203.0.113.20:12345"))
	}
	assert.Equal(t, 429, post(r2, "", "127.0.0.1:12345"))

	r3 := gin.New()
	_ = r3.SetTrustedProxies(nil)
	RegisterPublicRoutes(r3.Group("/api/v1"), newRT("bootstrap-secret"))
	var saw429 bool
	for range setupRateLimitBurst + 2 {
		if post(r3, "bootstrap-secret", "127.0.0.1:50000") == 429 {
			saw429 = true
			break
		}
	}
	assert.True(t, saw429)
}
