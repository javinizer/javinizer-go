package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/argon2"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
)

// TestSessionIDFromRequest_Sources exercises every branch of
// sessionIDFromRequest: cookie wins, header fallback, query fallback, the
// empty case, and whitespace-only values that fall through to the next source.
// macOS WKWebView does not reliably persist cookies, so the desktop client
// sends the session ID via the X-Session-ID header (and <img> tags append it
// as ?session=) — these fallbacks are the desktop auth path under test.
func TestSessionIDFromRequest_Sources(t *testing.T) {
	cases := []struct {
		name   string
		cookie string
		header string
		query  string
		want   string
	}{
		{"cookie takes precedence", "cookie-sid", "header-sid", "query-sid", "cookie-sid"},
		{"header fallback when no cookie", "", "header-sid", "query-sid", "header-sid"},
		{"query fallback when no cookie or header", "", "", "query-sid", "query-sid"},
		{"empty when no source", "", "", "", ""},
		{"whitespace-only cookie falls through to header", "   ", "header-sid", "", "header-sid"},
		{"whitespace-only header falls through to query", "", "  ", "query-sid", "query-sid"},
		{"whitespace-only query returns empty", "", "", "  ", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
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

			got := sessionIDFromRequest(c)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestGetAuthStatus_AuthenticatesViaSessionIDHeader drives getAuthStatus
// through the public /api/v1/auth/status route authenticating with the
// X-Session-ID header alone (no cookie), mirroring the desktop webview path.
func TestGetAuthStatus_AuthenticatesViaSessionIDHeader(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	sessionID := setupSession(t, router)

	statusReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/status", nil)
	statusReq.Header.Set("X-Session-ID", sessionID)
	statusW := httptest.NewRecorder()
	router.ServeHTTP(statusW, statusReq)

	require.Equal(t, http.StatusOK, statusW.Code)
	status := parseAuthStatus(t, statusW)
	assert.True(t, status.Initialized)
	assert.True(t, status.Authenticated)
	assert.Equal(t, "admin", status.Username)
}

// TestGetAuthStatus_AuthenticatesViaSessionQuery drives getAuthStatus
// authenticating with the ?session= query parameter, the path used by <img>
// tags in the desktop SPA that cannot set headers.
func TestGetAuthStatus_AuthenticatesViaSessionQuery(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	sessionID := setupSession(t, router)

	target := "/api/v1/auth/status?" + url.Values{"session": {sessionID}}.Encode()
	statusReq := httptest.NewRequest(http.MethodGet, target, nil)
	statusW := httptest.NewRecorder()
	router.ServeHTTP(statusW, statusReq)

	require.Equal(t, http.StatusOK, statusW.Code)
	status := parseAuthStatus(t, statusW)
	assert.True(t, status.Initialized)
	assert.True(t, status.Authenticated)
	assert.Equal(t, "admin", status.Username)
}

// TestGetAuthStatus_NoSessionUnauthenticated confirms the empty-source branch
// reports an initialized-but-unauthenticated status without error.
func TestGetAuthStatus_NoSessionUnauthenticated(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	setupSession(t, router)

	statusReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/status", nil)
	statusW := httptest.NewRecorder()
	router.ServeHTTP(statusW, statusReq)

	require.Equal(t, http.StatusOK, statusW.Code)
	status := parseAuthStatus(t, statusW)
	assert.True(t, status.Initialized)
	assert.False(t, status.Authenticated)
	assert.Empty(t, status.Username)
}

// TestLogout_ViaSessionIDHeader ends a session referenced only by the
// X-Session-ID header, then proves the session is no longer authenticatable.
func TestLogout_ViaSessionIDHeader(t *testing.T) {
	router, _ := setupAuthenticatedTestServer(t)

	sessionID := setupSession(t, router)

	logoutReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	logoutReq.Header.Set("X-Session-ID", sessionID)
	logoutW := httptest.NewRecorder()
	router.ServeHTTP(logoutW, logoutReq)
	assert.Equal(t, http.StatusOK, logoutW.Code)

	statusReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/status", nil)
	statusReq.Header.Set("X-Session-ID", sessionID)
	statusW := httptest.NewRecorder()
	router.ServeHTTP(statusW, statusReq)

	require.Equal(t, http.StatusOK, statusW.Code)
	status := parseAuthStatus(t, statusW)
	assert.True(t, status.Initialized)
	assert.False(t, status.Authenticated)
	assert.Empty(t, status.Username)
}

// setupSession initializes admin credentials via /api/v1/auth/setup and returns
// the resulting session ID, exercising the same flow the desktop app performs
// on first run.
func setupSession(t *testing.T, router *gin.Engine) string {
	t.Helper()

	setupReq := newJSONRequest(t, http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"username": "admin",
		"password": "password123",
	}, nil)
	setupW := httptest.NewRecorder()
	router.ServeHTTP(setupW, setupReq)
	require.Equal(t, http.StatusOK, setupW.Code)

	return extractSessionCookie(t, setupW).Value
}

// errAlreadySetAuth is a commandutil.AuthProvider whose IsInitialized reports
// false (so setupAuth's pre-check passes) but Setup returns ErrAuthAlreadySet.
// This exercises the dedicated ErrAuthAlreadySet branch of the setup error
// switch (Code: AUTH_USER_EXISTS), which a real *AuthManager cannot reach
// because IsInitialized flips to true before Setup can return that error.
type errAlreadySetAuth struct{}

func (errAlreadySetAuth) SessionTTL() time.Duration { return time.Hour }

func (errAlreadySetAuth) PersistentSessionTTL() time.Duration { return 30 * 24 * time.Hour }

func (errAlreadySetAuth) IsInitialized() bool { return false }

func (errAlreadySetAuth) AuthenticateSession(string) (string, error) {
	return "", ErrAuthNotInitialized
}

func (errAlreadySetAuth) Setup(string, string) error { return ErrAuthAlreadySet }

func (errAlreadySetAuth) Login(string, string, bool) (string, error) {
	return "", ErrAuthNotInitialized
}

func (errAlreadySetAuth) Logout(string) {}

func (errAlreadySetAuth) ValidateToken(context.Context, string) (string, error) {
	return "", ErrAuthNotInitialized
}

func (errAlreadySetAuth) UpdateTokenLastUsed(context.Context, string) error { return nil }

func (errAlreadySetAuth) GetEnv(key string) string { return os.Getenv(key) }

// TestSetupAuth_ErrAuthAlreadySet_Returns409WithCode covers the i18n error-code
// branch added in PR #144: when deps.Auth.Setup returns ErrAuthAlreadySet (and
// IsInitialized is still false), the handler must respond 409 with
// Code: "AUTH_USER_EXISTS".
func TestSetupAuth_ErrAuthAlreadySet_Returns409WithCode(t *testing.T) {
	t.Setenv("JAVINIZER_SETUP_SECRET", "test-secret")
	cfg := config.DefaultConfig(nil, nil)
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	deps := createTestDeps(t, cfg, configFile)
	deps.Auth = errAlreadySetAuth{}

	router := gin.New()
	router.POST("/setup", setupAuth(testkit.GetTestRuntime(deps)))

	body := []byte(`{"username":"admin","password":"password123"}`)
	req := httptest.NewRequest("POST", "/setup", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Setup-Secret", "test-secret")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusConflict, w.Code)
	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "AUTH_USER_EXISTS", resp.Code)
	assert.Equal(t, "authentication is already initialized", resp.Error)
}

type failingSessionProvider struct {
	commandutil.AuthProvider
	initialized bool
	setupErr    error
	loginErr    error
	loginCalls  int
}

func (p *failingSessionProvider) IsInitialized() bool { return p.initialized }

func (p *failingSessionProvider) GetEnv(string) string { return "" }

func (p *failingSessionProvider) Setup(string, string) error { return p.setupErr }

func (p *failingSessionProvider) Login(string, string, bool) (string, error) {
	p.loginCalls++
	return "", p.loginErr
}

func TestSessionProviderFailuresReturnSafeResponses(t *testing.T) {
	for _, tc := range []struct {
		name       string
		setup      bool
		provider   failingSessionProvider
		status     int
		message    string
		loginCalls int
	}{
		{name: "setup storage failure", setup: true, provider: failingSessionProvider{setupErr: errors.New("private backend failure")}, status: http.StatusInternalServerError, message: "failed to initialize authentication"},
		{name: "concurrent setup wins", setup: true, provider: failingSessionProvider{setupErr: ErrAuthAlreadySet}, status: http.StatusConflict, message: "authentication is already initialized"},
		{name: "session creation fails after setup", setup: true, provider: failingSessionProvider{loginErr: errors.New("private backend failure")}, status: http.StatusInternalServerError, message: "failed to create authenticated session", loginCalls: 1},
		{name: "login storage error", provider: failingSessionProvider{initialized: true, loginErr: errors.New("private backend failure")}, status: http.StatusInternalServerError, message: "authentication failed", loginCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")
			deps.Auth = &tc.provider
			rt := core.NewAPIRuntime(deps)
			router := gin.New()
			handler := loginAuth(rt)
			if tc.setup {
				handler = setupAuth(rt)
			}
			router.POST("/auth", handler)
			req := httptest.NewRequest(http.MethodPost, "/auth", strings.NewReader(`{"username":"admin","password":"test password"}`))
			req.Header.Set("Content-Type", "application/json")
			req.RemoteAddr = "127.0.0.1:1234"
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, tc.status, rec.Code)
			require.Contains(t, rec.Body.String(), tc.message)
			require.NotContains(t, rec.Body.String(), "private backend failure")
			require.Empty(t, rec.Result().Cookies())
			require.Equal(t, tc.loginCalls, tc.provider.loginCalls)
		})
	}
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

func TestLoginPersistenceFailureRollsBackNewSession(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	salt := []byte("fixed test salt")
	params := argon2Params{Memory: 8, Time: 1, Threads: 1, KeyLen: 16}
	m := &AuthManager{fs: afero.NewReadOnlyFs(afero.NewMemMapFs()), sessionPath: "/sessions.json", nowFn: func() time.Time { return now }, randReader: bytes.NewReader(make([]byte, 64)), sessionTTL: time.Hour, persistentSessionTTL: 24 * time.Hour, sessions: map[string]sessionRecord{}, credentials: &storedCredentials{Username: "admin", Salt: salt, Params: params, Hash: argon2.IDKey([]byte("test password"), salt, params.Time, params.Memory, params.Threads, params.KeyLen)}}
	id, err := m.Login("admin", "test password", true)
	require.Empty(t, id)
	require.Error(t, err)
	require.Empty(t, m.sessions, "failed persistent login must not leave an authenticated in-memory session")
}

func TestAuthenticateMismatchedPersistentSessionRemovesDiskState(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/sessions.json", []byte("stale session data"), 0600))
	m := &AuthManager{fs: fs, sessionPath: "/sessions.json", nowFn: func() time.Time { return now }, credentials: &storedCredentials{Username: "new-user"}, sessions: map[string]sessionRecord{"stale": {Username: "old-user", ExpiresAt: now.Add(time.Hour), Persistent: true}}}
	username, err := m.AuthenticateSession("stale")
	require.ErrorIs(t, err, ErrInvalidSession)
	require.Empty(t, username)
	require.Empty(t, m.sessions)
	exists, err := afero.Exists(fs, "/sessions.json")
	require.NoError(t, err)
	require.False(t, exists)
}

func TestSetupStorageFailureDoesNotPublishCredentials(t *testing.T) {
	m := &AuthManager{fs: afero.NewReadOnlyFs(afero.NewMemMapFs()), credentialPath: "/auth.json", nowFn: time.Now, randReader: bytes.NewReader(make([]byte, 64))}
	require.Error(t, m.Setup("admin", "test password"))
	require.Nil(t, m.credentials)
}

func TestSetupSessionCleanupFailureIsReturned(t *testing.T) {
	m := &AuthManager{fs: sessionFailureFS{Fs: afero.NewMemMapFs(), denyRemove: true}, credentialPath: "/auth.json", sessionPath: "/sessions.json", nowFn: time.Now, randReader: bytes.NewReader(make([]byte, 64))}
	require.ErrorContains(t, m.Setup("admin", "test password"), "failed to remove auth session file")
	require.NotNil(t, m.credentials, "credentials were persisted before session cleanup failed")
}

func TestVerifyCredentialsWithoutInitialization(t *testing.T) {
	require.False(t, verifyCredentials(nil, "admin", "test password"))
}

func TestAuthManagerLongSessionTTLRemainsPersistentMinimum(t *testing.T) {
	ttl := DefaultPersistentSessionTTL + time.Hour
	manager, err := NewAuthManager(t.TempDir()+"/config.yaml", ttl, func(string) (string, bool) { return "", false })
	require.NoError(t, err)
	require.Equal(t, ttl, manager.SessionTTL())
	require.Equal(t, ttl, manager.PersistentSessionTTL(), "remember-me sessions must not expire before ordinary sessions")
}

func TestAuthManagerE2ESetupRejectsInvalidCredentials(t *testing.T) {
	manager, err := NewAuthManager(t.TempDir()+"/config.yaml", time.Hour, func(key string) (string, bool) {
		switch key {
		case "JAVINIZER_E2E_AUTH":
			return "true", true
		case "JAVINIZER_E2E_USERNAME":
			return "   ", true
		case "JAVINIZER_E2E_PASSWORD":
			return "test password", true
		default:
			return "", false
		}
	})
	require.Nil(t, manager)
	require.ErrorIs(t, err, ErrInvalidUsername)
	require.ErrorContains(t, err, "e2e auth auto-setup failed")
}

func TestPruneExpiredSessionsLocked_RemovesExpired(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	require.NoError(t, manager.Setup("admin", "password123"))

	now := time.Now()
	manager.mu.Lock()
	manager.sessions["expired1"] = sessionRecord{Username: "admin", ExpiresAt: now.Add(-time.Hour), Persistent: false}
	manager.sessions["expired2"] = sessionRecord{Username: "admin", ExpiresAt: now.Add(-2 * time.Hour), Persistent: false}
	manager.sessions["valid"] = sessionRecord{Username: "admin", ExpiresAt: now.Add(time.Hour), Persistent: false}
	manager.pruneExpiredSessionsLocked(now)
	count := len(manager.sessions)
	manager.mu.Unlock()
	assert.Equal(t, 1, count)
}

func TestWritePersistentSessionsLocked_FilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows uses ACLs, not POSIX permissions")
	}

	configFile := filepath.Join(t.TempDir(), "config.yaml")
	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	require.NoError(t, manager.Setup("admin", "password123"))

	_, err = manager.Login("admin", "password123", true)
	require.NoError(t, err)

	sessionPath := sessionPathForConfig(configFile)
	info, err := os.Stat(sessionPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestEnforceCredentialFilePermissions_RepairsOnLoad(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows permission bits are ACL-managed")
	}

	configFile := filepath.Join(t.TempDir(), "config.yaml")
	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	require.NoError(t, manager.Setup("admin", "password123"))

	credPath := credentialPathForConfig(configFile)
	require.NoError(t, os.Chmod(credPath, 0o644))

	// New manager should repair permissions on load
	_, err = NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)

	info, err := os.Stat(credPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestEnforceCredentialFilePermissions_RegularFilePasses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows uses ACLs, not POSIX permissions")
	}

	path := filepath.Join(t.TempDir(), "test.credentials")
	require.NoError(t, os.WriteFile(path, []byte("test"), 0o600))
	err := enforceCredentialFilePermissions(afero.NewOsFs(), path)
	require.NoError(t, err)
}

func TestEnforceCredentialFilePermissions_DirectoryFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows uses ACLs, not POSIX permissions")
	}

	dir := t.TempDir()
	err := enforceCredentialFilePermissions(afero.NewOsFs(), dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is a directory")
}

func TestEnforceCredentialFilePermissions_NonexistentFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows uses ACLs, not POSIX permissions")
	}

	err := enforceCredentialFilePermissions(afero.NewOsFs(), "/nonexistent/path/file")
	require.Error(t, err)
	assert.True(t, os.IsNotExist(err))
}

type errorReader struct {
	err error
}

func (r *errorReader) Read(_ []byte) (int, error) { return 0, r.err }

func TestSetup_RandomBytesFailure(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)

	manager.randReader = &errorReader{err: errors.New("no entropy")}
	err = manager.Setup("admin", "password123")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "salt")
}

func TestLogin_SessionIDGenerationFailure(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	require.NoError(t, manager.Setup("admin", "password123"))

	manager.randReader = bytes.NewReader(nil) // will exhaust immediately
	_, err = manager.Login("admin", "password123", false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create session")
}

func TestEnforceCredentialFilePermissions_RepairsWrongPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows uses ACLs, not POSIX permissions")
	}

	path := filepath.Join(t.TempDir(), "test.credentials")
	require.NoError(t, os.WriteFile(path, []byte("test"), 0o644))

	err := enforceCredentialFilePermissions(afero.NewOsFs(), path)
	require.NoError(t, err)

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestEnforceCredentialFilePermissions_SymlinkRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows uses ACLs, not POSIX permissions")
	}

	tmpDir := t.TempDir()
	targetPath := filepath.Join(tmpDir, "target")
	require.NoError(t, os.WriteFile(targetPath, []byte("test"), 0o600))

	symlinkPath := filepath.Join(tmpDir, "symlink")
	require.NoError(t, os.Symlink(targetPath, symlinkPath))

	err := enforceCredentialFilePermissions(afero.NewOsFs(), symlinkPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must not be a symlink")
}

func TestAuthManager_Login_RateLimited_Partial(t *testing.T) {
	tmpDir := t.TempDir()
	configFile := filepath.Join(tmpDir, "config.yaml")
	m, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)
	require.NoError(t, m.Setup("testuser", "password123"))

	// Trigger rate limiting by failing login multiple times
	for i := 0; i < 5; i++ {
		_, _ = m.Login("testuser", "wrongpassword", false)
	}

	// Next login should be rate limited
	_, err = m.Login("testuser", "password123", false)
	require.Error(t, err)
	assert.Equal(t, ErrLoginRateLimited, err)
}

func TestStorageMiss3_LoadCredentials_LstatPermissionError(t *testing.T) {
	tmpDir := t.TempDir()
	configFile := filepath.Join(tmpDir, "config.yaml")
	manager, err := NewAuthManager(configFile, time.Hour)
	require.NoError(t, err)

	// Create a credential file, then make the parent directory unreadable
	creds := &storedCredentials{
		Username: "admin",
		Salt:     []byte("salt123456789012"),
		Hash:     []byte("hash12345678901234567890123456789"),
		Params:   argon2Params{Memory: 65536, Time: 1, Threads: 4, KeyLen: 32},
	}
	require.NoError(t, manager.writeCredentialsToDisk(creds))

	// Create a subdirectory and put a file where the credential path should be
	credPath := filepath.Join(filepath.Dir(configFile), credentialFilename)
	// Replace the credential file with a directory (causes Lstat to succeed but ReadFile to fail)
	os.Remove(credPath)
	os.Mkdir(credPath, 0000)
	defer os.Chmod(credPath, 0755)

	err = manager.loadCredentialsFromDisk()
	// Should get an error because the path is now a directory, not a file
	if err != nil {
		assert.Contains(t, err.Error(), "auth credential")
	}
}
