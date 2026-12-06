package auth

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequireTokenOrSession_HonorsLiveRuntimeSecurityConfig(t *testing.T) {
	gin.SetMode(gin.TestMode)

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
