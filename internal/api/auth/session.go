package auth

import (
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/logging"
)

const (
	maxFailedSetupAttempts = 5
	failedSetupWindow      = 5 * time.Minute
	setupLockoutDuration   = 5 * time.Minute
)

type setupAttemptTracker struct {
	mu           sync.Mutex
	failedCount  int
	windowStart  time.Time
	blockedUntil time.Time
	nowFn        func() time.Time
}

func newSetupAttemptTracker() *setupAttemptTracker {
	return &setupAttemptTracker{nowFn: time.Now}
}

func (t *setupAttemptTracker) isBlocked() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.nowFn().Before(t.blockedUntil)
}

func (t *setupAttemptTracker) recordFailure() {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.nowFn()
	if t.windowStart.IsZero() || now.Sub(t.windowStart) > failedSetupWindow {
		t.windowStart = now
		t.failedCount = 0
	}
	t.failedCount++
	if t.failedCount >= maxFailedSetupAttempts {
		t.blockedUntil = now.Add(setupLockoutDuration)
		t.failedCount = 0
		t.windowStart = time.Time{}
	}
}

func (t *setupAttemptTracker) reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.failedCount = 0
	t.windowStart = time.Time{}
	t.blockedUntil = time.Time{}
}

// getAuthStatus godoc
// @Summary Get authentication status
// @Description Check if authentication is initialized and if the current session is authenticated
// @Tags auth
// @Produce json
// @Success 200 {object} contracts.AuthStatusResponse
// @Failure 503 {object} contracts.ErrorResponse
// @Router /api/v1/auth/status [get]
func getAuthStatus(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		if rt == nil {
			c.JSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: authUnavailableMessage})
			return
		}
		deps := rt.Deps()
		if deps == nil || deps.Auth == nil {
			c.JSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: authUnavailableMessage})
			return
		}

		if !deps.Auth.IsInitialized() {
			c.JSON(http.StatusOK, contracts.AuthStatusResponse{
				Initialized:   false,
				Authenticated: false,
			})
			return
		}

		resp := contracts.AuthStatusResponse{
			Initialized:   true,
			Authenticated: false,
		}

		sessionID := sessionIDFromRequest(c)
		if sessionID != "" {
			username, authErr := deps.Auth.AuthenticateSession(sessionID)
			if authErr == nil {
				resp.Authenticated = true
				resp.Username = username
			} else if errors.Is(authErr, ErrInvalidSession) {
				clearSessionCookie(c, securityConfig(rt))
			}
		}

		c.JSON(http.StatusOK, resp)
	}
}

// setupAuth godoc
// @Summary Initialize authentication
// @Description Set up initial admin credentials. Only available from localhost or with bootstrap secret when auth is not yet initialized.
// @Tags auth
// @Accept json
// @Produce json
// @Param request body contracts.AuthCredentialsRequest true "Admin credentials"
// @Param X-Setup-Secret header string false "Bootstrap secret for remote setup"
// @Success 200 {object} contracts.AuthStatusResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 403 {object} contracts.ErrorResponse
// @Failure 409 {object} contracts.ErrorResponse
// @Failure 503 {object} contracts.ErrorResponse
// @Router /api/v1/auth/setup [post]
func setupAuth(rt *core.APIRuntime) gin.HandlerFunc {
	return setupAuthWithTracker(rt, newSetupAttemptTracker())
}

func setupAuthWithTracker(rt *core.APIRuntime, tracker *setupAttemptTracker) gin.HandlerFunc {
	return func(c *gin.Context) {
		if rt == nil {
			c.JSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: authUnavailableMessage})
			return
		}
		deps := rt.Deps()
		if deps == nil || deps.Auth == nil {
			c.JSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: authUnavailableMessage})
			return
		}

		if tracker.isBlocked() {
			c.AbortWithStatusJSON(http.StatusTooManyRequests, contracts.ErrorResponse{Error: "too many setup attempts, please try again later"})
			return
		}

		bootstrapSecret := deps.Auth.GetEnv("JAVINIZER_SETUP_SECRET")
		clientIP := peerIP(c.Request.RemoteAddr)

		if bootstrapSecret != "" {
			headerSecret := c.GetHeader("X-Setup-Secret")
			if subtle.ConstantTimeCompare([]byte(headerSecret), []byte(bootstrapSecret)) != 1 {
				tracker.recordFailure()
				logging.Warnf("Setup attempt rejected from %s: invalid bootstrap secret", clientIP)
				c.AbortWithStatusJSON(http.StatusForbidden, contracts.ErrorResponse{Error: "setup requires a bootstrap secret", Code: authUnauthorizedCode})
				return
			}
			tracker.reset()
		} else {
			if !isTrustedClient(clientIP, deps.Auth.GetEnv) {
				tracker.recordFailure()
				logging.Warnf("Setup attempt rejected from %s: remote access without bootstrap secret", clientIP)
				c.AbortWithStatusJSON(http.StatusForbidden, contracts.ErrorResponse{Error: "setup is only available from localhost or trusted networks", Code: authUnauthorizedCode})
				return
			}
			tracker.reset()
		}

		if deps.Auth.IsInitialized() {
			c.JSON(http.StatusConflict, contracts.ErrorResponse{Error: "authentication is already initialized", Code: "AUTH_USER_EXISTS"})
			return
		}

		var req contracts.AuthCredentialsRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "invalid authentication payload"})
			return
		}

		if err := deps.Auth.Setup(req.Username, req.Password); err != nil {
			switch {
			case errors.Is(err, ErrAuthAlreadySet):
				c.JSON(http.StatusConflict, contracts.ErrorResponse{Error: "authentication is already initialized", Code: "AUTH_USER_EXISTS"})
			case errors.Is(err, ErrInvalidUsername), errors.Is(err, ErrWeakPassword):
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error(), Code: "AUTH_INVALID_CREDENTIALS"})
			default:
				c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: "failed to initialize authentication"})
			}
			return
		}

		sessionID, err := deps.Auth.Login(req.Username, req.Password, true)
		if err != nil {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: "failed to create authenticated session"})
			return
		}

		setSessionCookie(c, sessionID, deps.Auth.PersistentSessionTTL(), true, securityConfig(rt))
		c.JSON(http.StatusOK, contracts.AuthStatusResponse{
			Initialized:   true,
			Authenticated: true,
			SessionID:     sessionID,
			Username:      strings.TrimSpace(req.Username),
		})
	}
}

// loginAuth godoc
// @Summary Login
// @Description Authenticate with username and password to create a session
// @Tags auth
// @Accept json
// @Produce json
// @Param request body contracts.AuthCredentialsRequest true "Login credentials"
// @Success 200 {object} contracts.AuthStatusResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 401 {object} contracts.ErrorResponse
// @Failure 429 {object} contracts.ErrorResponse
// @Failure 503 {object} contracts.ErrorResponse
// @Router /api/v1/auth/login [post]
func loginAuth(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		if rt == nil {
			c.JSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: authUnavailableMessage})
			return
		}
		deps := rt.Deps()
		if deps == nil || deps.Auth == nil {
			c.JSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: authUnavailableMessage})
			return
		}

		var req contracts.AuthCredentialsRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "invalid authentication payload"})
			return
		}

		sessionID, err := deps.Auth.Login(req.Username, req.Password, req.RememberMe)
		if err != nil {
			switch {
			case errors.Is(err, ErrAuthNotInitialized):
				c.JSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: authUninitializedMessage})
			case errors.Is(err, ErrInvalidCredentials):
				c.JSON(http.StatusUnauthorized, contracts.ErrorResponse{Error: "invalid username or password", Code: "AUTH_INVALID_CREDENTIALS"})
			case errors.Is(err, ErrLoginRateLimited):
				c.JSON(http.StatusTooManyRequests, contracts.ErrorResponse{Error: "too many login attempts, please try again later"})
			default:
				c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: "authentication failed"})
			}
			return
		}

		sessionTTL := deps.Auth.SessionTTL()
		if req.RememberMe {
			sessionTTL = deps.Auth.PersistentSessionTTL()
		}
		setSessionCookie(c, sessionID, sessionTTL, req.RememberMe, securityConfig(rt))
		c.JSON(http.StatusOK, contracts.AuthStatusResponse{
			Initialized:   true,
			Authenticated: true,
			SessionID:     sessionID,
			Username:      strings.TrimSpace(req.Username),
		})
	}
}

// logoutAuth godoc
// @Summary Logout
// @Description End the current authenticated session
// @Tags auth
// @Produce json
// @Success 200 {object} map[string]string
// @Router /api/v1/auth/logout [post]
func logoutAuth(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		if rt == nil {
			clearSessionCookie(c, securityConfig(rt))
			c.JSON(http.StatusOK, gin.H{"message": "logged out"})
			return
		}
		deps := rt.Deps()
		if deps != nil && deps.Auth != nil {
			sessionID := sessionIDFromRequest(c)
			if sessionID != "" {
				deps.Auth.Logout(sessionID)
			}
		}
		clearSessionCookie(c, securityConfig(rt))
		c.JSON(http.StatusOK, gin.H{"message": "logged out"})
	}
}

func setSessionCookie(c *gin.Context, sessionID string, ttl time.Duration, persistent bool, cfg *core.SecurityNarrowConfig) {
	secure := isSecureRequest(c.Request, cfg)
	cookie := &http.Cookie{
		Name:     sessionCookieName,
		Value:    sessionID,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	}
	if persistent {
		cookie.MaxAge = int(ttl.Seconds())
		cookie.Expires = time.Now().Add(ttl).UTC()
	}
	http.SetCookie(c.Writer, cookie)
}

func clearSessionCookie(c *gin.Context, cfg *core.SecurityNarrowConfig) {
	secure := isSecureRequest(c.Request, cfg)
	cookie := &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
	}
	http.SetCookie(c.Writer, cookie)
}

func isSecureRequest(r *http.Request, cfg *core.SecurityNarrowConfig) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	if cfg != nil && cfg.ForceSecureCookies {
		return true
	}
	if cfg != nil && len(cfg.TrustedProxies) > 0 {
		forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
		if strings.EqualFold(forwarded, "https") {
			clientIP := r.RemoteAddr
			if host, _, err := net.SplitHostPort(clientIP); err == nil {
				clientIP = host
			}
			parsedClientIP := net.ParseIP(clientIP)
			for _, trusted := range cfg.TrustedProxies {
				if isTrustedProxyIP(clientIP, parsedClientIP, trusted) {
					return true
				}
			}
		}
	}
	return false
}

func isTrustedProxyIP(rawClientIP string, parsedClientIP net.IP, trusted string) bool {
	trusted = strings.TrimSpace(trusted)
	if trusted == "" {
		return false
	}
	if strings.Contains(trusted, "/") {
		if parsedClientIP == nil {
			return false
		}
		_, cidr, err := net.ParseCIDR(trusted)
		return err == nil && cidr.Contains(parsedClientIP)
	}
	if parsedClientIP != nil {
		if trustedIP := net.ParseIP(trusted); trustedIP != nil {
			return parsedClientIP.Equal(trustedIP)
		}
	}
	return rawClientIP == trusted
}

func peerIP(remoteAddr string) string {
	ip, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return ip
}
