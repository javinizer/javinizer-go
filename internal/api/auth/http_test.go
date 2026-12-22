package auth

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/actress"
	"github.com/javinizer/javinizer-go/internal/api/batch"
	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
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
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

func setupAuthenticatedTestServer(t *testing.T) (*gin.Engine, *core.APIDeps) {
	t.Helper()

	t.Setenv("JAVINIZER_SETUP_SECRET", "test-bootstrap-secret")

	cfg := config.DefaultConfig(nil, nil)
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	deps := createTestDeps(t, cfg, configFile)

	deps.Repos.ApiTokenRepo = createTestApiTokenRepo(t, deps)

	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	manager.SetApiTokenRepo(deps.Repos.ApiTokenRepo)
	deps.Auth = manager

	router := NewServer(deps)
	t.Cleanup(func() {
		cleanupServerHub(t, deps)
		_ = deps.CoreDeps.DB.Close()
	})

	return router, deps
}

func newJSONRequest(t *testing.T, method, path string, payload any, cookie *http.Cookie) *http.Request {
	t.Helper()

	var body []byte
	if payload != nil {
		encoded, err := json.Marshal(payload)
		require.NoError(t, err)
		body = encoded
	}

	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if path == "/api/v1/auth/setup" {
		if secret := os.Getenv("JAVINIZER_SETUP_SECRET"); secret != "" {
			req.Header.Set("X-Setup-Secret", secret)
		}
	}
	return req
}

func parseAuthStatus(t *testing.T, recorder *httptest.ResponseRecorder) contracts.AuthStatusResponse {
	t.Helper()
	var status contracts.AuthStatusResponse
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &status))
	return status
}

func extractSessionCookie(t *testing.T, recorder *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	resp := recorder.Result()
	for _, cookie := range resp.Cookies() {
		if cookie.Name == sessionCookieName {
			return cookie
		}
	}
	t.Fatalf("session cookie %q not set", sessionCookieName)
	return nil
}

func TestAuth_FirstRunBlocksProtectedRoutes(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	// Protected API route should require initialization first.
	req := newJSONRequest(t, http.MethodGet, "/api/v1/config", nil, nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)

	// Status route remains public and should report uninitialized state.
	statusReq := newJSONRequest(t, http.MethodGet, "/api/v1/auth/status", nil, nil)
	statusW := httptest.NewRecorder()
	router.ServeHTTP(statusW, statusReq)
	assert.Equal(t, http.StatusOK, statusW.Code)

	status := parseAuthStatus(t, statusW)
	assert.False(t, status.Initialized)
	assert.False(t, status.Authenticated)
	assert.Empty(t, status.Username)

	// WebSocket endpoint is also protected.
	wsReq := newJSONRequest(t, http.MethodGet, "/ws/progress", nil, nil)
	wsW := httptest.NewRecorder()
	router.ServeHTTP(wsW, wsReq)
	assert.Equal(t, http.StatusServiceUnavailable, wsW.Code)
}

func TestAuth_SetupAndProtectedAccess(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	assert.Equal(t, http.StatusOK, setupW.Code)

	setupStatus := parseAuthStatus(t, setupW)
	assert.True(t, setupStatus.Initialized)
	assert.True(t, setupStatus.Authenticated)
	assert.Equal(t, "admin", setupStatus.Username)

	sessionCookie := extractSessionCookie(t, setupW)

	protectedReq := newJSONRequest(t, http.MethodGet, "/api/v1/config", nil, sessionCookie)
	protectedW := httptest.NewRecorder()
	router.ServeHTTP(protectedW, protectedReq)
	assert.Equal(t, http.StatusOK, protectedW.Code)

	missingSessionReq := newJSONRequest(t, http.MethodGet, "/api/v1/config", nil, nil)
	missingSessionW := httptest.NewRecorder()
	router.ServeHTTP(missingSessionW, missingSessionReq)
	assert.Equal(t, http.StatusUnauthorized, missingSessionW.Code)

	statusReq := newJSONRequest(t, http.MethodGet, "/api/v1/auth/status", nil, sessionCookie)
	statusW := httptest.NewRecorder()
	router.ServeHTTP(statusW, statusReq)
	assert.Equal(t, http.StatusOK, statusW.Code)

	status := parseAuthStatus(t, statusW)
	assert.True(t, status.Initialized)
	assert.True(t, status.Authenticated)
	assert.Equal(t, "admin", status.Username)

	// Setup can only be called once.
	setupAgainReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupAgainW := httptest.NewRecorder()
	router.ServeHTTP(setupAgainW, setupAgainReq)
	assert.Equal(t, http.StatusConflict, setupAgainW.Code)
}

func TestAuth_SetupAfterInitializationReturnsConflictBeforePayloadValidation(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	require.Equal(t, http.StatusOK, setupW.Code)

	invalidPayloadReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]any{}, nil)
	invalidPayloadW := httptest.NewRecorder()
	router.ServeHTTP(invalidPayloadW, invalidPayloadReq)
	assert.Equal(t, http.StatusConflict, invalidPayloadW.Code)
}

func TestAuth_LoginLogoutFlow(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	require.Equal(t, http.StatusOK, setupW.Code)

	initialSession := extractSessionCookie(t, setupW)

	// Logout invalidates the existing session.
	logoutReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/logout", nil, initialSession)
	logoutW := httptest.NewRecorder()
	router.ServeHTTP(logoutW, logoutReq)
	assert.Equal(t, http.StatusOK, logoutW.Code)

	protectedReq := newJSONRequest(t, http.MethodGet, "/api/v1/config", nil, initialSession)
	protectedW := httptest.NewRecorder()
	router.ServeHTTP(protectedW, protectedReq)
	assert.Equal(t, http.StatusUnauthorized, protectedW.Code)

	invalidLoginReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"username": "admin",
		"password": "wrong",
	}, nil)
	invalidLoginW := httptest.NewRecorder()
	router.ServeHTTP(invalidLoginW, invalidLoginReq)
	assert.Equal(t, http.StatusUnauthorized, invalidLoginW.Code)

	validLoginReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	validLoginW := httptest.NewRecorder()
	router.ServeHTTP(validLoginW, validLoginReq)
	assert.Equal(t, http.StatusOK, validLoginW.Code)

	newSession := extractSessionCookie(t, validLoginW)
	protectedWithNewSessionReq := newJSONRequest(t, http.MethodGet, "/api/v1/config", nil, newSession)
	protectedWithNewSessionW := httptest.NewRecorder()
	router.ServeHTTP(protectedWithNewSessionW, protectedWithNewSessionReq)
	assert.Equal(t, http.StatusOK, protectedWithNewSessionW.Code)
}

func TestAuth_LoginRememberMePersistsAcrossRestart(t *testing.T) {
	router, deps := setupAuthenticatedTestServer(t)

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	require.Equal(t, http.StatusOK, setupW.Code)

	logoutReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/logout", nil, extractSessionCookie(t, setupW))
	logoutW := httptest.NewRecorder()
	router.ServeHTTP(logoutW, logoutReq)
	require.Equal(t, http.StatusOK, logoutW.Code)

	loginReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username":    "admin",
		"password":    "password123",
		"remember_me": true,
	}, nil)
	loginW := httptest.NewRecorder()
	router.ServeHTTP(loginW, loginReq)
	require.Equal(t, http.StatusOK, loginW.Code)

	sessionCookie := extractSessionCookie(t, loginW)
	assert.Greater(t, sessionCookie.MaxAge, 0)

	reloaded, err := NewAuthManager(deps.ConfigFile, time.Hour)
	require.NoError(t, err)

	username, err := reloaded.AuthenticateSession(sessionCookie.Value)
	require.NoError(t, err)
	assert.Equal(t, "admin", username)
}

func TestAuth_LoginWithoutRememberMeUsesEphemeralSession(t *testing.T) {
	router, deps := setupAuthenticatedTestServer(t)

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	require.Equal(t, http.StatusOK, setupW.Code)

	logoutReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/logout", nil, extractSessionCookie(t, setupW))
	logoutW := httptest.NewRecorder()
	router.ServeHTTP(logoutW, logoutReq)
	require.Equal(t, http.StatusOK, logoutW.Code)

	loginReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username":    "admin",
		"password":    "password123",
		"remember_me": false,
	}, nil)
	loginW := httptest.NewRecorder()
	router.ServeHTTP(loginW, loginReq)
	require.Equal(t, http.StatusOK, loginW.Code)

	sessionCookie := extractSessionCookie(t, loginW)
	assert.Equal(t, 0, sessionCookie.MaxAge)

	reloaded, err := NewAuthManager(deps.ConfigFile, time.Hour)
	require.NoError(t, err)

	_, err = reloaded.AuthenticateSession(sessionCookie.Value)
	assert.ErrorIs(t, err, ErrInvalidSession)
}

func TestAuth_WebSocketRequiresAuthentication(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	require.Equal(t, http.StatusOK, setupW.Code)

	sessionCookie := extractSessionCookie(t, setupW)

	// Missing session should fail before WebSocket upgrade.
	wsUnauthorizedReq := newJSONRequest(t, http.MethodGet, "/ws/progress", nil, nil)
	wsUnauthorizedW := httptest.NewRecorder()
	router.ServeHTTP(wsUnauthorizedW, wsUnauthorizedReq)
	assert.Equal(t, http.StatusUnauthorized, wsUnauthorizedW.Code)

	// Authenticated request reaches the upgrader and fails with 400 because this isn't
	// a proper WebSocket handshake in httptest.
	wsAuthorizedReq := newJSONRequest(t, http.MethodGet, "/ws/progress", nil, sessionCookie)
	wsAuthorizedW := httptest.NewRecorder()
	router.ServeHTTP(wsAuthorizedW, wsAuthorizedReq)
	assert.Equal(t, http.StatusBadRequest, wsAuthorizedW.Code)
}

func TestAuth_LoginBeforeSetupReturnsServiceUnavailable(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	loginReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	loginW := httptest.NewRecorder()
	router.ServeHTTP(loginW, loginReq)
	assert.Equal(t, http.StatusServiceUnavailable, loginW.Code)
}

func TestAuth_SetupValidationErrors(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	shortPasswordReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "short",
	}, nil)
	shortPasswordW := httptest.NewRecorder()
	router.ServeHTTP(shortPasswordW, shortPasswordReq)
	assert.Equal(t, http.StatusBadRequest, shortPasswordW.Code)

	missingUsernameReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "",
		"password": "password123",
	}, nil)
	missingUsernameW := httptest.NewRecorder()
	router.ServeHTTP(missingUsernameW, missingUsernameReq)
	assert.Equal(t, http.StatusBadRequest, missingUsernameW.Code)
}

func TestAuth_StatusWithInvalidCookieClearsSession(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	require.Equal(t, http.StatusOK, setupW.Code)

	invalidCookie := &http.Cookie{
		Name:  sessionCookieName,
		Value: "definitely-invalid-session",
	}

	statusReq := newJSONRequest(t, http.MethodGet, "/api/v1/auth/status", nil, invalidCookie)
	statusW := httptest.NewRecorder()
	router.ServeHTTP(statusW, statusReq)
	assert.Equal(t, http.StatusOK, statusW.Code)

	status := parseAuthStatus(t, statusW)
	assert.True(t, status.Initialized)
	assert.False(t, status.Authenticated)
	assert.Empty(t, status.Username)

	resp := statusW.Result()
	var clearCookie *http.Cookie
	for _, cookie := range resp.Cookies() {
		if cookie.Name == sessionCookieName {
			clearCookie = cookie
			break
		}
	}
	require.NotNil(t, clearCookie)
	assert.Equal(t, -1, clearCookie.MaxAge)
}

func TestAuth_SessionCookieIgnoresForwardedHTTPSWithoutTrustedProxies(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupReq.Header.Set("X-Forwarded-Proto", "https")
	setupReq.Header.Set("Forwarded", `for=1.2.3.4;proto=https`)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	require.Equal(t, http.StatusOK, setupW.Code)

	sessionCookie := extractSessionCookie(t, setupW)
	assert.False(t, sessionCookie.Secure)
}

func TestAuth_SessionCookieSecureWithTrustedProxyAndForwardedProto(t *testing.T) {
	t.Setenv("JAVINIZER_SETUP_SECRET", "test-bootstrap-secret")

	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.TrustedProxies = []string{"127.0.0.1"}
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	deps := createTestDeps(t, cfg, configFile)

	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	deps.Auth = manager

	router := NewServer(deps)
	t.Cleanup(func() {
		cleanupServerHub(t, deps)
		_ = deps.CoreDeps.DB.Close()
	})

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupReq.Header.Set("X-Forwarded-Proto", "https")
	setupReq.RemoteAddr = "127.0.0.1:12345"
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	require.Equal(t, http.StatusOK, setupW.Code)

	sessionCookie := extractSessionCookie(t, setupW)
	assert.True(t, sessionCookie.Secure)
}

func TestAuth_SessionCookieSecureWithForceSecureCookies(t *testing.T) {
	t.Setenv("JAVINIZER_SETUP_SECRET", "test-bootstrap-secret")

	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.ForceSecureCookies = true
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	deps := createTestDeps(t, cfg, configFile)

	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	deps.Auth = manager

	router := NewServer(deps)
	t.Cleanup(func() {
		cleanupServerHub(t, deps)
		_ = deps.CoreDeps.DB.Close()
	})

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	require.Equal(t, http.StatusOK, setupW.Code)

	sessionCookie := extractSessionCookie(t, setupW)
	assert.True(t, sessionCookie.Secure)
}

func TestAuth_SessionCookieNotSecureFromUntrustedProxy(t *testing.T) {
	t.Setenv("JAVINIZER_SETUP_SECRET", "test-bootstrap-secret")

	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.TrustedProxies = []string{"10.0.0.1"}
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	deps := createTestDeps(t, cfg, configFile)

	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	deps.Auth = manager

	router := NewServer(deps)
	t.Cleanup(func() {
		cleanupServerHub(t, deps)
		_ = deps.CoreDeps.DB.Close()
	})

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupReq.Header.Set("X-Forwarded-Proto", "https")
	setupReq.RemoteAddr = "192.168.1.1:12345"
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	require.Equal(t, http.StatusOK, setupW.Code)

	sessionCookie := extractSessionCookie(t, setupW)
	assert.False(t, sessionCookie.Secure)
}

func TestAuth_SessionCookieSecureOnTLS(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupReq.TLS = &tls.ConnectionState{}
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	require.Equal(t, http.StatusOK, setupW.Code)

	sessionCookie := extractSessionCookie(t, setupW)
	assert.True(t, sessionCookie.Secure)
}

func TestAuth_SessionCookieNotSecureOnPlainHTTP(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	require.Equal(t, http.StatusOK, setupW.Code)

	sessionCookie := extractSessionCookie(t, setupW)
	assert.False(t, sessionCookie.Secure)
}

func TestAuth_LoginRateLimited(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	require.Equal(t, http.StatusOK, setupW.Code)

	for i := 0; i < maxFailedLoginAttempts; i++ {
		loginReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/login", map[string]string{
			"username": "admin",
			"password": "wrong-password",
		}, nil)
		loginW := httptest.NewRecorder()
		router.ServeHTTP(loginW, loginReq)
		assert.Equal(t, http.StatusUnauthorized, loginW.Code)
	}

	blockedReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	blockedW := httptest.NewRecorder()
	router.ServeHTTP(blockedW, blockedReq)
	assert.Equal(t, http.StatusTooManyRequests, blockedW.Code)
}

func TestAuth_SetupRejectedFromRemoteWithoutSecret(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	setupReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", nil)
	setupReq.Header.Set("Content-Type", "application/json")
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	assert.Equal(t, http.StatusForbidden, setupW.Code)

	var errResp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(setupW.Body.Bytes(), &errResp))
	assert.Contains(t, errResp.Error, "bootstrap secret")
}

func createSetupServerWithoutSecret(t *testing.T) (*gin.Engine, *core.APIDeps) {
	t.Helper()

	cfg := config.DefaultConfig(nil, nil)
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	deps := createTestDeps(t, cfg, configFile)

	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	deps.Auth = manager

	router := NewServer(deps)
	t.Cleanup(func() {
		cleanupServerHub(t, deps)
		_ = deps.CoreDeps.DB.Close()
	})

	return router, deps
}

func TestAuth_SetupAllowedFromLocalhostWithoutSecret(t *testing.T) {
	router, _ := createSetupServerWithoutSecret(t)

	body := map[string]string{"username": "admin", "password": "password123"}
	bodyBytes, err := json.Marshal(body)
	require.NoError(t, err)

	setupReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", bytes.NewReader(bodyBytes))
	setupReq.Header.Set("Content-Type", "application/json")
	setupReq.RemoteAddr = "127.0.0.1:12345"
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	assert.Equal(t, http.StatusOK, setupW.Code)
}

func TestAuth_SetupAllowedFromDockerBridgeWithoutSecret(t *testing.T) {
	t.Setenv("JAVINIZER_SETUP_TRUSTED_CIDRS", "172.16.0.0/12")
	router, _ := createSetupServerWithoutSecret(t)

	body := map[string]string{"username": "admin", "password": "password123"}
	bodyBytes, err := json.Marshal(body)
	require.NoError(t, err)

	setupReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", bytes.NewReader(bodyBytes))
	setupReq.Header.Set("Content-Type", "application/json")
	setupReq.RemoteAddr = "172.30.0.1:12345"
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	assert.Equal(t, http.StatusOK, setupW.Code)
}

func TestAuth_SetupRejectedFromDockerBridgeWithoutEnvVar(t *testing.T) {
	router, _ := createSetupServerWithoutSecret(t)

	body := map[string]string{"username": "admin", "password": "password123"}
	bodyBytes, err := json.Marshal(body)
	require.NoError(t, err)

	setupReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", bytes.NewReader(bodyBytes))
	setupReq.Header.Set("Content-Type", "application/json")
	setupReq.RemoteAddr = "172.30.0.1:12345"
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	assert.Equal(t, http.StatusForbidden, setupW.Code)
}

func TestAuth_SetupAllowedFromCustomTrustedCIDR(t *testing.T) {
	t.Setenv("JAVINIZER_SETUP_TRUSTED_CIDRS", "10.0.0.0/8,192.168.0.0/16")

	for _, addr := range []string{"10.0.0.5:12345", "192.168.1.100:12345"} {
		t.Run(addr, func(t *testing.T) {
			router, _ := createSetupServerWithoutSecret(t)

			body := map[string]string{"username": "admin", "password": "password123"}
			bodyBytes, err := json.Marshal(body)
			require.NoError(t, err)

			setupReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", bytes.NewReader(bodyBytes))
			setupReq.Header.Set("Content-Type", "application/json")
			setupReq.RemoteAddr = addr
			setupW := httptest.NewRecorder()
			router.ServeHTTP(setupW, setupReq)
			assert.Equal(t, http.StatusOK, setupW.Code)
		})
	}
}

func TestAuth_SetupRejectedFromPrivateLanWithoutSecret(t *testing.T) {
	router, _ := createSetupServerWithoutSecret(t)

	body := map[string]string{"username": "admin", "password": "password123"}
	bodyBytes, err := json.Marshal(body)
	require.NoError(t, err)

	for _, addr := range []string{"192.168.1.100:12345", "10.0.0.5:12345"} {
		t.Run(addr, func(t *testing.T) {
			setupReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", bytes.NewReader(bodyBytes))
			setupReq.Header.Set("Content-Type", "application/json")
			setupReq.RemoteAddr = addr
			setupW := httptest.NewRecorder()
			router.ServeHTTP(setupW, setupReq)
			assert.Equal(t, http.StatusForbidden, setupW.Code)

			var errResp contracts.ErrorResponse
			require.NoError(t, json.Unmarshal(setupW.Body.Bytes(), &errResp))
			assert.Contains(t, errResp.Error, "trusted network")
		})
	}
}

func TestAuth_SetupRejectsSpoofedForwardedHeader(t *testing.T) {
	router, _ := createSetupServerWithoutSecret(t)

	body := map[string]string{"username": "admin", "password": "password123"}
	bodyBytes, err := json.Marshal(body)
	require.NoError(t, err)

	setupReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", bytes.NewReader(bodyBytes))
	setupReq.Header.Set("Content-Type", "application/json")
	setupReq.Header.Set("X-Forwarded-For", "127.0.0.1")
	setupReq.RemoteAddr = "203.0.113.5:12345"
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	assert.Equal(t, http.StatusForbidden, setupW.Code)
}

func TestAuth_SetupAllowedWithCorrectBootstrapSecret(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	body := map[string]string{"username": "admin", "password": "password123"}
	bodyBytes, err := json.Marshal(body)
	require.NoError(t, err)

	setupReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", bytes.NewReader(bodyBytes))
	setupReq.Header.Set("Content-Type", "application/json")
	setupReq.Header.Set("X-Setup-Secret", "test-bootstrap-secret")
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	assert.Equal(t, http.StatusOK, setupW.Code)
}

func TestAuth_SetupRejectedWithWrongBootstrapSecret(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	body := map[string]string{"username": "admin", "password": "password123"}
	bodyBytes, err := json.Marshal(body)
	require.NoError(t, err)

	setupReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", bytes.NewReader(bodyBytes))
	setupReq.Header.Set("Content-Type", "application/json")
	setupReq.Header.Set("X-Setup-Secret", "wrong-secret")
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	assert.Equal(t, http.StatusForbidden, setupW.Code)

	var errResp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(setupW.Body.Bytes(), &errResp))
	assert.Contains(t, errResp.Error, "bootstrap secret")
}

func TestAuth_SetupAlreadyInitializedReturns409(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	require.Equal(t, http.StatusOK, setupW.Code)

	setupAgainReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupAgainW := httptest.NewRecorder()
	router.ServeHTTP(setupAgainW, setupAgainReq)
	assert.Equal(t, http.StatusConflict, setupAgainW.Code)
}

func createTestApiTokenRepo(t *testing.T, deps *core.APIDeps) *database.ApiTokenRepository {
	t.Helper()
	return database.NewApiTokenRepository(deps.CoreDeps.DB)
}

func bearerRequest(t *testing.T, method, path, token string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

func setupTokenAuthTestServer(t *testing.T) (*gin.Engine, *core.APIDeps) {
	t.Helper()

	router, deps := setupAuthenticatedTestServer(t)

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	require.Equal(t, http.StatusOK, setupW.Code)

	return router, deps
}

func createTestToken(t *testing.T, deps *core.APIDeps) string {
	t.Helper()
	svc := token.NewTokenService(deps.Repos.ApiTokenRepo)
	_, fullToken, err := svc.Create(context.Background(), "test-token")
	require.NoError(t, err)
	return fullToken
}

func TestRequireTokenOrSession_BearerTokenValid(t *testing.T) {
	router, deps := setupTokenAuthTestServer(t)
	fullToken := createTestToken(t, deps)

	req := bearerRequest(t, http.MethodGet, "/api/v1/config", fullToken)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestRequireTokenOrSession_BearerTokenInvalid(t *testing.T) {
	router, _ := setupTokenAuthTestServer(t)

	req := bearerRequest(t, http.MethodGet, "/api/v1/config", "jv_invalidtoken1234567890abcdef")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	var errResp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &errResp))
	assert.Contains(t, errResp.Error, "invalid or revoked token")
}

func TestRequireTokenOrSession_NoBearerValidSession(t *testing.T) {
	router, _ := setupTokenAuthTestServer(t)

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	sessionCookie := extractSessionCookie(t, setupW)

	protectedReq := newJSONRequest(t, http.MethodGet, "/api/v1/config", nil, sessionCookie)
	protectedW := httptest.NewRecorder()
	router.ServeHTTP(protectedW, protectedReq)
	assert.Equal(t, http.StatusOK, protectedW.Code)
}

func TestRequireTokenOrSession_NoBearerNoSession(t *testing.T) {
	router, _ := setupTokenAuthTestServer(t)

	req := newJSONRequest(t, http.MethodGet, "/api/v1/config", nil, nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	var errResp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &errResp))
	assert.Contains(t, errResp.Error, "authentication required")
}

func TestRequireTokenOrSession_AuthNotInitializedWithBearer(t *testing.T) {
	t.Setenv("JAVINIZER_SETUP_SECRET", "test-bootstrap-secret")

	cfg := config.DefaultConfig(nil, nil)
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	deps := createTestDeps(t, cfg, configFile)
	deps.Repos.ApiTokenRepo = createTestApiTokenRepo(t, deps)

	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	deps.Auth = manager

	testRouter := gin.Default()
	testRouter.GET("/api/v1/test", RequireTokenOrSession(testkit.GetTestRuntime(deps)), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	req := bearerRequest(t, http.MethodGet, "/api/v1/test", "jv_sometoken1234567890abcdef")
	w := httptest.NewRecorder()
	testRouter.ServeHTTP(w, req)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)

	var errResp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &errResp))
	assert.Contains(t, errResp.Error, "authentication is not initialized")
}

func TestRequireTokenOrSession_AuthNotInitializedNoBearer(t *testing.T) {
	t.Setenv("JAVINIZER_SETUP_SECRET", "test-bootstrap-secret")

	cfg := config.DefaultConfig(nil, nil)
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	deps := createTestDeps(t, cfg, configFile)
	deps.Repos.ApiTokenRepo = createTestApiTokenRepo(t, deps)

	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	deps.Auth = manager

	testRouter := gin.Default()
	testRouter.GET("/api/v1/test", RequireTokenOrSession(testkit.GetTestRuntime(deps)), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/test", nil)
	w := httptest.NewRecorder()
	testRouter.ServeHTTP(w, req)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestRequireTokenOrSession_BearerTakesPrecedenceOverSession(t *testing.T) {
	router, deps := setupTokenAuthTestServer(t)
	fullToken := createTestToken(t, deps)

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	sessionCookie := extractSessionCookie(t, setupW)

	req := bearerRequest(t, http.MethodGet, "/api/v1/config", fullToken)
	req.AddCookie(sessionCookie)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestRequireTokenOrSession_MalformedAuthHeaderFallsBackToSession(t *testing.T) {
	router, _ := setupTokenAuthTestServer(t)

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	sessionCookie := extractSessionCookie(t, setupW)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	req.Header.Set("Authorization", "Basic dXNlcjpwYXNz")
	req.AddCookie(sessionCookie)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestRequireTokenOrSession_RevokedToken(t *testing.T) {
	router, deps := setupTokenAuthTestServer(t)
	fullToken := createTestToken(t, deps)

	svc := token.NewTokenService(deps.Repos.ApiTokenRepo)
	tokens, err := svc.List(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, tokens)
	err = svc.Revoke(context.Background(), tokens[0].ID)
	require.NoError(t, err)

	req := bearerRequest(t, http.MethodGet, "/api/v1/config", fullToken)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	var errResp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &errResp))
	assert.Contains(t, errResp.Error, "invalid or revoked token")
}

func TestRequireTokenOrSession_TokenWithoutJvPrefix(t *testing.T) {
	router, _ := setupTokenAuthTestServer(t)

	req := bearerRequest(t, http.MethodGet, "/api/v1/config", "not_a_jv_token")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	var errResp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &errResp))
	assert.Contains(t, errResp.Error, "invalid or revoked token")
}

func TestTokenAuth_Revocation(t *testing.T) {
	router, deps := setupTokenAuthTestServer(t)
	fullToken := createTestToken(t, deps)

	svc := token.NewTokenService(deps.Repos.ApiTokenRepo)
	tokens, err := svc.List(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, tokens)

	req := bearerRequest(t, http.MethodGet, "/api/v1/config", fullToken)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)

	err = svc.Revoke(context.Background(), tokens[0].ID)
	require.NoError(t, err)

	req2 := bearerRequest(t, http.MethodGet, "/api/v1/config", fullToken)
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, req2)
	assert.Equal(t, http.StatusUnauthorized, w2.Code)
}

func TestTokenAuth_LastUsedAt(t *testing.T) {
	router, deps := setupTokenAuthTestServer(t)
	fullToken := createTestToken(t, deps)

	svc := token.NewTokenService(deps.Repos.ApiTokenRepo)
	tokens, err := svc.List(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, tokens)
	assert.Nil(t, tokens[0].LastUsedAt)

	req := bearerRequest(t, http.MethodGet, "/api/v1/config", fullToken)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)

	updated, err := deps.Repos.ApiTokenRepo.FindByID(context.Background(), tokens[0].ID)
	require.NoError(t, err)
	assert.NotNil(t, updated.LastUsedAt)
	assert.WithinDuration(t, time.Now(), *updated.LastUsedAt, 5*time.Second)
}

func TestTokenAuth_LastUsedAtNotUpdatedForSession(t *testing.T) {
	router, deps := setupTokenAuthTestServer(t)
	createTestToken(t, deps)

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	sessionCookie := extractSessionCookie(t, setupW)

	protectedReq := newJSONRequest(t, http.MethodGet, "/api/v1/config", nil, sessionCookie)
	protectedW := httptest.NewRecorder()
	router.ServeHTTP(protectedW, protectedReq)
	assert.Equal(t, http.StatusOK, protectedW.Code)

	svc := token.NewTokenService(deps.Repos.ApiTokenRepo)
	tokens, err := svc.List(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, tokens)
	assert.Nil(t, tokens[0].LastUsedAt)
}

func TestRequireTokenOrSession_ExportedWrapper(t *testing.T) {
	testRouter := gin.New()
	called := false
	testRouter.GET("/test", RequireTokenOrSession(nil), func(c *gin.Context) { called = true })
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	w := httptest.NewRecorder()
	testRouter.ServeHTTP(w, req)
	assert.False(t, called, "handler must not run when auth is unavailable")
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestRequireTokenOrSession_EmptyBearerValue(t *testing.T) {
	router, _ := setupTokenAuthTestServer(t)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	req.Header.Set("Authorization", "Bearer ")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	var errResp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &errResp))
	assert.Contains(t, errResp.Error, "invalid or revoked token")
}

func TestRequireTokenOrSession_EmptyBearerValueNoSession(t *testing.T) {
	router, _ := setupTokenAuthTestServer(t)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	req.Header.Set("Authorization", "Bearer ")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestRequireTokenOrSession_WhitespaceOnlyToken(t *testing.T) {
	router, _ := setupTokenAuthTestServer(t)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	req.Header.Set("Authorization", "Bearer    ")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	var errResp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &errResp))
	assert.Contains(t, errResp.Error, "invalid or revoked token")
}

func TestRequireTokenOrSession_ContextValuesSetOnTokenAuth(t *testing.T) {
	_, deps := setupTokenAuthTestServer(t)
	fullToken := createTestToken(t, deps)

	svc := token.NewTokenService(deps.Repos.ApiTokenRepo)
	tokens, err := svc.List(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, tokens)
	expectedTokenID := tokens[0].ID

	var capturedAuthMethod, capturedTokenID, capturedUsername string
	testRouter := gin.New()
	testRouter.GET("/api/v1/test", RequireTokenOrSession(testkit.GetTestRuntime(deps)), func(c *gin.Context) {
		if v, exists := c.Get("auth_method"); exists {
			capturedAuthMethod = v.(string)
		}
		if v, exists := c.Get("token_id"); exists {
			capturedTokenID = v.(string)
		}
		if v, exists := c.Get("auth_username"); exists {
			capturedUsername = v.(string)
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	req := bearerRequest(t, http.MethodGet, "/api/v1/test", fullToken)
	w := httptest.NewRecorder()
	testRouter.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "token", capturedAuthMethod)
	assert.Equal(t, expectedTokenID, capturedTokenID)
	assert.Equal(t, "api_token", capturedUsername)
}

func TestRequireTokenOrSession_ContextValuesSetOnSessionAuth(t *testing.T) {
	t.Setenv("JAVINIZER_SETUP_SECRET", "test-bootstrap-secret")
	cfg := config.DefaultConfig(nil, nil)
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	deps := createTestDeps(t, cfg, configFile)
	deps.Repos.ApiTokenRepo = createTestApiTokenRepo(t, deps)
	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	deps.Auth = manager

	var capturedAuthMethod, capturedUsername string
	testRouter := gin.New()
	testRouter.GET("/api/v1/test", RequireTokenOrSession(testkit.GetTestRuntime(deps)), func(c *gin.Context) {
		if v, exists := c.Get("auth_method"); exists {
			capturedAuthMethod = v.(string)
		}
		if v, exists := c.Get("auth_username"); exists {
			capturedUsername = v.(string)
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()

	setupRouter := NewServer(deps)
	setupRouter.ServeHTTP(setupW, setupReq)
	require.Equal(t, http.StatusOK, setupW.Code)
	sessionCookie := extractSessionCookie(t, setupW)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/test", nil)
	req.AddCookie(sessionCookie)
	w := httptest.NewRecorder()
	testRouter.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "session", capturedAuthMethod)
	assert.Equal(t, "admin", capturedUsername)

	t.Cleanup(func() {
		cleanupServerHub(t, deps)
		_ = deps.CoreDeps.DB.Close()
	})
}

func TestRequireTokenOrSession_MultipleTokensSameName(t *testing.T) {
	router, deps := setupTokenAuthTestServer(t)

	svc := token.NewTokenService(deps.Repos.ApiTokenRepo)
	_, token1, err := svc.Create(context.Background(), "same-name")
	require.NoError(t, err)
	_, token2, err := svc.Create(context.Background(), "same-name")
	require.NoError(t, err)

	req1 := bearerRequest(t, http.MethodGet, "/api/v1/config", token1)
	w1 := httptest.NewRecorder()
	router.ServeHTTP(w1, req1)
	assert.Equal(t, http.StatusOK, w1.Code)

	req2 := bearerRequest(t, http.MethodGet, "/api/v1/config", token2)
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, req2)
	assert.Equal(t, http.StatusOK, w2.Code)
}

func TestRequireTokenOrSession_RegeneratedTokenOldFails(t *testing.T) {
	router, deps := setupTokenAuthTestServer(t)
	fullToken := createTestToken(t, deps)

	svc := token.NewTokenService(deps.Repos.ApiTokenRepo)
	tokens, err := svc.List(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, tokens)

	req1 := bearerRequest(t, http.MethodGet, "/api/v1/config", fullToken)
	w1 := httptest.NewRecorder()
	router.ServeHTTP(w1, req1)
	assert.Equal(t, http.StatusOK, w1.Code)

	_, newFullToken, err := svc.Regenerate(context.Background(), tokens[0].ID)
	require.NoError(t, err)

	req2 := bearerRequest(t, http.MethodGet, "/api/v1/config", fullToken)
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, req2)
	assert.Equal(t, http.StatusUnauthorized, w2.Code)

	req3 := bearerRequest(t, http.MethodGet, "/api/v1/config", newFullToken)
	w3 := httptest.NewRecorder()
	router.ServeHTTP(w3, req3)
	assert.Equal(t, http.StatusOK, w3.Code)
}

func TestParseCIDRList(t *testing.T) {
	t.Run("empty string returns nil", func(t *testing.T) {
		assert.Nil(t, parseCIDRList(""))
	})

	t.Run("single valid CIDR", func(t *testing.T) {
		result := parseCIDRList("10.0.0.0/8")
		require.Len(t, result, 1)
		assert.True(t, result[0].Contains(net.ParseIP("10.1.2.3")))
	})

	t.Run("multiple valid CIDRs", func(t *testing.T) {
		result := parseCIDRList("10.0.0.0/8,192.168.0.0/16")
		require.Len(t, result, 2)
	})

	t.Run("invalid CIDR skipped", func(t *testing.T) {
		result := parseCIDRList("10.0.0.0/8,not-a-cidr,192.168.0.0/16")
		require.Len(t, result, 2)
	})

	t.Run("whitespace trimmed", func(t *testing.T) {
		result := parseCIDRList(" 10.0.0.0/8 , 192.168.0.0/16 ")
		require.Len(t, result, 2)
	})

	t.Run("empty segments skipped", func(t *testing.T) {
		result := parseCIDRList("10.0.0.0/8,,192.168.0.0/16")
		require.Len(t, result, 2)
	})
}

func TestPeerIP(t *testing.T) {
	t.Run("extracts IP from host:port", func(t *testing.T) {
		assert.Equal(t, "192.168.1.1", peerIP("192.168.1.1:12345"))
	})

	t.Run("returns raw address when no port", func(t *testing.T) {
		assert.Equal(t, "192.168.1.1", peerIP("192.168.1.1"))
	})

	t.Run("handles IPv6 with brackets", func(t *testing.T) {
		assert.Equal(t, "::1", peerIP("[::1]:12345"))
	})
}

func TestIsTrustedClient(t *testing.T) {
	t.Run("loopback IPv4 is trusted", func(t *testing.T) {
		assert.True(t, isTrustedClient("127.0.0.1", nil))
	})

	t.Run("loopback IPv6 is trusted", func(t *testing.T) {
		assert.True(t, isTrustedClient("::1", nil))
	})

	t.Run("private IP is not trusted by default", func(t *testing.T) {
		assert.False(t, isTrustedClient("192.168.1.1", nil))
	})

	t.Run("invalid IP is not trusted", func(t *testing.T) {
		assert.False(t, isTrustedClient("not-an-ip", nil))
	})

	t.Run("IPv6 with brackets is trusted for loopback", func(t *testing.T) {
		assert.True(t, isTrustedClient("[::1]", nil))
	})
}

// TestAuthManager_DoesNotSatisfyAuthDisabler is the security invariant that
// keeps the fail-closed path safe in production: the production *AuthManager
// must NOT implement authDisabler. If a future contributor adds IsDisabled()
// to *AuthManager, the middleware would silently bypass authentication for
// every request, re-introducing the exact bug this change fixes. This test
// fails loudly if that happens.
func TestAuthManager_DoesNotSatisfyAuthDisabler(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)

	_, ok := any(manager).(authDisabler)
	assert.False(t, ok, "*AuthManager must not satisfy authDisabler; doing so would silently bypass authentication in production")

	_, ok = any(testkit.NoOpAuth{}).(authDisabler)
	assert.True(t, ok, "testkit.NoOpAuth must satisfy authDisabler so the test pass-through works")
}

func TestRequireTokenOrSession_HonorsLiveRuntimeSecurityConfig(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.ForceSecureCookies = false
	cfg.API.Security.TrustedProxies = []string{"127.0.0.1"}

	configFile := filepath.Join(t.TempDir(), "config.yaml")
	deps := createTestDeps(t, cfg, configFile)
	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	require.NoError(t, manager.Setup("admin", "password123"))
	deps.Auth = manager

	rt := core.NewAPIRuntime(deps)
	t.Cleanup(rt.Shutdown)
	rt.SetConfig(cfg)

	router := gin.New()
	router.GET("/protected", RequireTokenOrSession(rt), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.RemoteAddr = "127.0.0.1:43210"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "invalid-session"})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusUnauthorized, w.Code)
	cookies := w.Result().Cookies()
	require.Len(t, cookies, 1)
	assert.Equal(t, sessionCookieName, cookies[0].Name)
	assert.True(t, cookies[0].Secure, "trusted proxy X-Forwarded-Proto=https must set Secure on cleared cookie")

	reloaded := cfg.Clone()
	reloaded.API.Security.ForceSecureCookies = true
	reloaded.API.Security.TrustedProxies = nil
	rt.SetConfig(reloaded)

	req2 := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req2.RemoteAddr = "198.51.100.10:43210"
	req2.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "invalid-session"})
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, req2)

	require.Equal(t, http.StatusUnauthorized, w2.Code)
	cookies2 := w2.Result().Cookies()
	require.Len(t, cookies2, 1)
	assert.True(t, cookies2[0].Secure, "hot-reloaded ForceSecureCookies=true must set Secure on cleared cookie")
}

func TestAuthManager_LoginDoesNotHoldLockDuringVerification(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	manager.argon2Params = argon2Params{Memory: 1024, Time: 1, Threads: 1, KeyLen: 32}
	require.NoError(t, manager.Setup("admin", "password123"))

	existingSession, err := manager.Login("admin", "password123", false)
	require.NoError(t, err)

	entered := make(chan struct{})
	release := make(chan struct{})
	manager.verifyCredentialsFn = func(creds *storedCredentials, username, password string) bool {
		close(entered)
		<-release
		return verifyCredentials(creds, username, password)
	}

	loginDone := make(chan struct {
		sid string
		err error
	}, 1)
	go func() {
		sid, loginErr := manager.Login("admin", "password123", false)
		loginDone <- struct {
			sid string
			err error
		}{sid: sid, err: loginErr}
	}()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Login to enter verification")
	}

	authDone := make(chan struct{}, 1)
	go func() {
		user, authErr := manager.AuthenticateSession(existingSession)
		assert.NoError(t, authErr)
		assert.Equal(t, "admin", user)
		assert.True(t, manager.IsInitialized())
		u, ok := manager.Username()
		assert.True(t, ok)
		assert.Equal(t, "admin", u)
		authDone <- struct{}{}
	}()

	select {
	case <-authDone:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("AuthenticateSession blocked while Login was running Argon2id")
	}

	close(release)
	res := <-loginDone
	require.NoError(t, res.err)
	assert.NotEmpty(t, res.sid)
}

func TestAuthManager_LoginReChecksRateLimitAfterVerification(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	manager.argon2Params = argon2Params{Memory: 1024, Time: 1, Threads: 1, KeyLen: 32}
	require.NoError(t, manager.Setup("admin", "password123"))

	entered := make(chan struct{})
	release := make(chan struct{})
	manager.verifyCredentialsFn = func(creds *storedCredentials, username, password string) bool {
		close(entered)
		<-release
		return verifyCredentials(creds, username, password)
	}

	loginDone := make(chan error, 1)
	go func() {
		_, loginErr := manager.Login("admin", "password123", false)
		loginDone <- loginErr
	}()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Login to enter verification")
	}

	manager.mu.Lock()
	manager.loginBlockedUntil = manager.nowFn().Add(time.Minute)
	manager.mu.Unlock()

	close(release)
	err = <-loginDone
	assert.ErrorIs(t, err, ErrLoginRateLimited)
}

func TestAuthManager_LoginSerializesConcurrentVerificationsAndEnforcesLockout(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	manager.argon2Params = argon2Params{Memory: 1024, Time: 1, Threads: 1, KeyLen: 32}
	require.NoError(t, manager.Setup("admin", "password123"))

	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var totalCalls atomic.Int32
	manager.verifyCredentialsFn = func(creds *storedCredentials, username, password string) bool {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		totalCalls.Add(1)
		time.Sleep(10 * time.Millisecond)
		inFlight.Add(-1)
		return verifyCredentials(creds, username, password)
	}

	const attempts = maxFailedLoginAttempts + 2
	start := make(chan struct{})
	errs := make(chan error, attempts)
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, loginErr := manager.Login("admin", "wrong-password", false)
			errs <- loginErr
		}()
	}
	close(start)
	wg.Wait()
	close(errs)

	var invalidCount, rateLimitedCount int
	for loginErr := range errs {
		switch loginErr {
		case ErrInvalidCredentials:
			invalidCount++
		case ErrLoginRateLimited:
			rateLimitedCount++
		default:
			t.Fatalf("unexpected login error: %v", loginErr)
		}
	}

	assert.Equal(t, int32(1), maxInFlight.Load(), "concurrent password verifications must be serialized")
	assert.Equal(t, int32(maxFailedLoginAttempts), totalCalls.Load(), "lockout must stop verification before hashing extra attempts")
	assert.Equal(t, maxFailedLoginAttempts, invalidCount)
	assert.Equal(t, attempts-maxFailedLoginAttempts, rateLimitedCount)
}

func TestLoginAuth_Miss3_RateLimited(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	deps := createTestDeps(t, cfg, configFile)
	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	require.NoError(t, manager.Setup("admin", "password123"))
	deps.Auth = manager

	router := gin.New()
	router.POST("/login", loginAuth(testkit.GetTestRuntime(deps)))

	for i := 0; i < 6; i++ {
		body := []byte(`{"username":"admin","password":"wrongpassword"}`)
		req := httptest.NewRequest("POST", "/login", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
	}

	body := []byte(`{"username":"admin","password":"wrongpassword"}`)
	req := httptest.NewRequest("POST", "/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusTooManyRequests, w.Code)
}

func TestLoginAuth_Miss3_InvalidJSON(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	deps := createTestDeps(t, cfg, configFile)
	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	require.NoError(t, manager.Setup("admin", "password123"))
	deps.Auth = manager

	router := gin.New()
	router.POST("/login", loginAuth(testkit.GetTestRuntime(deps)))

	req := httptest.NewRequest("POST", "/login", bytes.NewReader([]byte("not json")))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestIsSecureRequest_Miss3_NilRequest(t *testing.T) {
	assert.False(t, isSecureRequest(nil, nil))
}

func TestMiss4_RequireTokenOrSession_NoOpAuthPassesThrough(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	deps := createTestDeps(t, cfg, configFile)
	deps.Auth = testkit.NoOpAuth{}
	rt := testkit.GetTestRuntime(deps)

	called := false
	router := gin.New()
	router.GET("/test", requireTokenOrSession(rt), func(c *gin.Context) {
		called = true
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	req := httptest.NewRequest("GET", "/test", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.True(t, called, "handler should be called when NoOpAuth bypasses auth")
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestLoginAuth_Miss_NilDeps(t *testing.T) {
	router := gin.New()
	router.POST("/login", loginAuth(nil))

	body := []byte(`{"username":"admin","password":"password123"}`)
	req := httptest.NewRequest("POST", "/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestLoginAuth_Miss_NilAuth(t *testing.T) {
	deps := &core.APIDeps{}
	rt := testkit.GetTestRuntime(deps)
	deps.Auth = nil
	router := gin.New()
	router.POST("/login", loginAuth(rt))

	body := []byte(`{"username":"admin","password":"password123"}`)
	req := httptest.NewRequest("POST", "/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestLoginAuth_Miss_RateLimited(t *testing.T) {
	t.Setenv("JAVINIZER_SETUP_SECRET", "test-secret")
	cfg := config.DefaultConfig(nil, nil)
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	deps := createTestDeps(t, cfg, configFile)
	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	require.NoError(t, manager.Setup("admin", "password123"))
	deps.Auth = manager

	router := gin.New()
	router.POST("/login", loginAuth(testkit.GetTestRuntime(deps)))

	// Exhaust the rate limit
	for i := 0; i < maxFailedLoginAttempts; i++ {
		body := []byte(`{"username":"admin","password":"wrong"}`)
		req := httptest.NewRequest("POST", "/login", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	}

	// Next attempt should be rate limited
	body := []byte(`{"username":"admin","password":"password123"}`)
	req := httptest.NewRequest("POST", "/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusTooManyRequests, w.Code)
}

func TestGetAuthStatus_Miss_NilDeps(t *testing.T) {
	router := gin.New()
	router.GET("/status", getAuthStatus(nil))

	req := httptest.NewRequest("GET", "/status", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	// Fail closed: a missing runtime must not be reported as a logged-in session.
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestGetAuthStatus_Miss_NilAuth(t *testing.T) {
	deps := &core.APIDeps{}
	rt := testkit.GetTestRuntime(deps)
	deps.Auth = nil
	router := gin.New()
	router.GET("/status", getAuthStatus(rt))

	req := httptest.NewRequest("GET", "/status", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	// Fail closed: missing auth deps must not be reported as a logged-in session.
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestSetupAuth_Miss_NilDeps(t *testing.T) {
	router := gin.New()
	router.POST("/setup", setupAuth(nil))

	body := []byte(`{"username":"admin","password":"password123"}`)
	req := httptest.NewRequest("POST", "/setup", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestSetupAuth_Miss_NilAuth(t *testing.T) {
	deps := &core.APIDeps{}
	rt := testkit.GetTestRuntime(deps)
	deps.Auth = nil
	router := gin.New()
	router.POST("/setup", setupAuth(rt))

	body := []byte(`{"username":"admin","password":"password123"}`)
	req := httptest.NewRequest("POST", "/setup", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestLogoutAuth_Miss_NilDeps(t *testing.T) {
	router := gin.New()
	router.POST("/logout", logoutAuth(nil))

	req := httptest.NewRequest("POST", "/logout", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
}

func TestRequireTokenOrSession_Miss_NilAuthWithCookie(t *testing.T) {
	deps := &core.APIDeps{}
	rt := testkit.GetTestRuntime(deps)
	deps.Auth = nil
	called := false
	router := gin.New()
	router.GET("/test", requireTokenOrSession(rt), func(c *gin.Context) { called = true })

	req := httptest.NewRequest("GET", "/test", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "some-session"})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	// A cookie must not bypass fail-closed: nil auth still returns 503.
	assert.False(t, called, "handler must not run when auth is unavailable")
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestIsSecureRequest_TrustedProxiesCIDRAndIPv6(t *testing.T) {
	testCases := []struct {
		name           string
		remoteAddr     string
		forwardedProto string
		trustedProxies []string
		want           bool
	}{
		{
			name:           "IPv4 CIDR range matches reverse proxy",
			remoteAddr:     "10.1.2.3:43210",
			forwardedProto: "https",
			trustedProxies: []string{"10.0.0.0/8"},
			want:           true,
		},
		{
			name:           "IPv4 /32 CIDR matches exact proxy",
			remoteAddr:     "127.0.0.1:43210",
			forwardedProto: "https",
			trustedProxies: []string{"127.0.0.1/32"},
			want:           true,
		},
		{
			name:           "non-canonical IPv6 matches canonical trusted proxy",
			remoteAddr:     "[0:0:0:0:0:0:0:1]:43210",
			forwardedProto: "https",
			trustedProxies: []string{"::1"},
			want:           true,
		},
		{
			name:           "IPv6 CIDR matches proxy",
			remoteAddr:     "[fd00::42]:43210",
			forwardedProto: "https",
			trustedProxies: []string{"fd00::/8"},
			want:           true,
		},
		{
			name:           "untrusted peer outside CIDR is rejected",
			remoteAddr:     "192.168.1.5:43210",
			forwardedProto: "https",
			trustedProxies: []string{"10.0.0.0/8"},
			want:           false,
		},
		{
			name:           "invalid CIDR does not match",
			remoteAddr:     "10.1.2.3:43210",
			forwardedProto: "https",
			trustedProxies: []string{"not-a-cidr/99"},
			want:           false,
		},
		{
			name:           "blank trusted proxy entries are skipped",
			remoteAddr:     "10.1.2.3:43210",
			forwardedProto: "https",
			trustedProxies: []string{"   ", "10.0.0.0/8"},
			want:           true,
		},
		{
			name:           "non-IP peer does not match CIDR",
			remoteAddr:     "unix-proxy",
			forwardedProto: "https",
			trustedProxies: []string{"10.0.0.0/8"},
			want:           false,
		},
		{
			name:           "non-IP peer matches exact trusted entry",
			remoteAddr:     "unix-proxy",
			forwardedProto: "https",
			trustedProxies: []string{"unix-proxy"},
			want:           true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/login", nil)
			req.RemoteAddr = tc.remoteAddr
			req.Header.Set("X-Forwarded-Proto", tc.forwardedProto)
			got := isSecureRequest(req, &core.SecurityNarrowConfig{TrustedProxies: tc.trustedProxies})
			assert.Equal(t, tc.want, got)
		})
	}
}

type initializedSessionErrorAuth struct{}

func (initializedSessionErrorAuth) SessionTTL() time.Duration { return time.Hour }

func (initializedSessionErrorAuth) PersistentSessionTTL() time.Duration { return 30 * 24 * time.Hour }

func (initializedSessionErrorAuth) IsInitialized() bool { return true }

func (initializedSessionErrorAuth) AuthenticateSession(string) (string, error) {
	return "", ErrAuthNotInitialized
}

func (initializedSessionErrorAuth) Setup(string, string) error { return nil }

func (initializedSessionErrorAuth) Login(string, string, bool) (string, error) { return "", nil }

func (initializedSessionErrorAuth) Logout(string) {}

func (initializedSessionErrorAuth) ValidateToken(context.Context, string) (string, error) {
	return "", nil
}

func (initializedSessionErrorAuth) UpdateTokenLastUsed(context.Context, string) error { return nil }

func (initializedSessionErrorAuth) GetEnv(key string) string { return os.Getenv(key) }

func TestSessionMiddlewareHandlesLateUninitializedAuthPR260(t *testing.T) {
	for _, handler := range []struct {
		name       string
		middleware func(*core.APIRuntime) gin.HandlerFunc
	}{
		{name: "token or session", middleware: requireTokenOrSession},
	} {
		t.Run(handler.name, func(t *testing.T) {
			cfg := config.DefaultConfig(nil, nil)
			deps := createTestDeps(t, cfg, filepath.Join(t.TempDir(), "config.yaml"))
			deps.Auth = initializedSessionErrorAuth{}
			called := false
			router := gin.New()
			router.GET("/test", handler.middleware(testkit.GetTestRuntime(deps)), func(*gin.Context) { called = true })
			request := httptest.NewRequest(http.MethodGet, "/test", nil)
			request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "session"})
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			assert.Equal(t, http.StatusServiceUnavailable, response.Code)
			assert.False(t, called)
		})
	}
}

func createTestDeps(t *testing.T, cfg *config.Config, configFile string) *core.APIDeps {
	deps := testkit.CreateTestDeps(t, cfg, configFile)
	return deps
}

func cleanupServerHub(t *testing.T, deps *core.APIDeps) {
	testkit.CleanupServerHub(t, testkit.GetTestRuntime(deps))
}

func NewServer(deps *core.APIDeps) *gin.Engine {
	runtime := core.NewAPIRuntime(deps).EnsureRuntime()
	runtime.ResetWebSocketHub()
	runtime.SetWebSocketUpgrader(websocket.Upgrader{
		CheckOrigin: func(_ *http.Request) bool { return true },
	})

	router := gin.Default()
	rt := testkit.GetTestRuntime(deps)
	system.RegisterCoreRoutes(router, rt)
	realtime.RegisterRoutes(router, rt, RequireTokenOrSession(rt))

	v1 := router.Group("/api/v1")
	RegisterPublicRoutes(v1, rt)

	protected := v1.Group("")
	protected.Use(RequireTokenOrSession(rt))

	actressDeps := actress.NewActressDeps(deps.Repos.ContentRepos, deps.Repos.TranslationRepos)
	genreDeps := genre.NewGenreDeps(deps.Repos.ReplacementRepos, deps.Repos.TranslationRepos)
	// History handlers call the repository directly — no intermediate service needed.
	jobsDeps := jobs.NewJobDeps(deps.Repos.JobRepo, deps.Repos.BatchFileOpRepo, deps.JobStore, deps.Reverter, deps.EventEmitter, testkit.GetTestRuntime(deps).GetAPIConfig().AllowRevert)
	movieDeps := movie.NewMovieDeps(deps.Repos.MovieRepo,
		movie.WithWorkflow(testkit.GetTestRuntime(deps).GetWorkflow),
	)
	movieDeps.AllowedDirs = testkit.GetTestRuntime(deps).GetAPIConfig().AllowedDirectories
	tokenSvc := token.NewTokenService(deps.Repos.ApiTokenRepo)

	movie.RegisterRoutes(protected, movieDeps)
	actress.RegisterRoutes(protected, protected, actressDeps)
	genre.RegisterRoutes(protected, genreDeps, func() {})
	system.RegisterRoutes(protected, protected, rt)
	apiversion.RegisterRoutes(protected, deps)
	file.RegisterRoutes(protected, rt)
	batch.RegisterRoutes(protected, rt)
	history.RegisterRoutes(protected, protected, deps.Repos.HistoryRepo)
	jobs.RegisterRoutes(protected, protected, jobsDeps)
	events.RegisterRoutes(protected, deps.Repos.EventRepo)
	token.RegisterRoutes(protected, protected, tokenSvc)

	return router
}

type failingTokenUsageRepo struct {
	database.ApiTokenRepositoryInterface
	revoked   bool
	seenHash  string
	updatedID string
}

func (r *failingTokenUsageRepo) FindByTokenHash(_ context.Context, hash string) (*models.ApiToken, error) {
	r.seenHash = hash
	result := &models.ApiToken{ID: "token-one"}
	if r.revoked {
		now := time.Now()
		result.RevokedAt = &now
	}
	return result, nil
}

func (r *failingTokenUsageRepo) UpdateLastUsed(_ context.Context, id string) error {
	r.updatedID = id
	return errors.New("usage storage unavailable")
}

func TestBearerTokenUsageUpdateFailureDoesNotRejectAuthentication(t *testing.T) {
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")
	repo := &failingTokenUsageRepo{}
	manager := &AuthManager{credentials: &storedCredentials{Username: "admin"}}
	manager.SetApiTokenRepo(repo)
	deps.Auth = manager
	router := gin.New()
	router.GET("/protected", requireTokenOrSession(core.NewAPIRuntime(deps)), func(c *gin.Context) {
		require.Equal(t, "token", c.GetString("auth_method"))
		require.Equal(t, "token-one", c.GetString("token_id"))
		c.Status(http.StatusNoContent)
	})
	raw := token.TokenPrefix + "test-token"
	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.Header.Set("Authorization", "Bearer "+raw)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNoContent, rec.Code)
	require.Equal(t, token.HashToken(raw), repo.seenHash)
	require.Equal(t, "token-one", repo.updatedID)
}

func TestValidateTokenRejectsRevokedRepositoryResult(t *testing.T) {
	manager := &AuthManager{}
	manager.SetApiTokenRepo(&failingTokenUsageRepo{revoked: true})
	id, err := manager.ValidateToken(context.Background(), "hash")
	require.Empty(t, id)
	require.ErrorContains(t, err, "token revoked")
}

func TestAuthManagerGetEnvFallback(t *testing.T) {
	t.Setenv("JAVINIZER_TEST_AUTH_ENV", "fallback")
	require.Equal(t, "fallback", (&AuthManager{}).GetEnv("JAVINIZER_TEST_AUTH_ENV"))
}

// TestSecurityConfigV3_NilDeps tests securityConfig with nil deps
func TestSecurityConfigV3_NilDeps(t *testing.T) {
	cfg := securityConfig(nil)
	assert.Nil(t, cfg)
}
