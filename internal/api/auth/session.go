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

type attemptWindow struct {
	failedCount  int
	windowStart  time.Time
	blockedUntil time.Time
}

func (w *attemptWindow) recordFailure(now time.Time, window time.Duration, maxAttempts int, lockout time.Duration) {
	if w.windowStart.IsZero() || now.Sub(w.windowStart) > window {
		w.windowStart = now
		w.failedCount = 0
	}
	w.failedCount++
	if w.failedCount >= maxAttempts {
		w.blockedUntil = now.Add(lockout)
		w.failedCount = 0
		w.windowStart = time.Time{}
	}
}

func (w *attemptWindow) reset() {
	*w = attemptWindow{}
}

type setupAttemptTracker struct {
	mu    sync.Mutex
	w     attemptWindow
	nowFn func() time.Time
}

func newSetupAttemptTracker() *setupAttemptTracker { return &setupAttemptTracker{nowFn: time.Now} }

func (t *setupAttemptTracker) isBlocked() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.nowFn().Before(t.w.blockedUntil)
}

func (t *setupAttemptTracker) recordFailure() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.w.recordFailure(t.nowFn(), failedSetupWindow, maxFailedSetupAttempts, setupLockoutDuration)
}

func (t *setupAttemptTracker) reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.w.reset()
}

func requireAuthDeps(c *gin.Context, rt *core.APIRuntime) (*core.APIDeps, bool) {
	if rt == nil {
		core.WriteError(c, http.StatusServiceUnavailable, authUnavailableMessage)
		return nil, false
	}
	deps := rt.Deps()
	if deps == nil || deps.Auth == nil {
		core.WriteError(c, http.StatusServiceUnavailable, authUnavailableMessage)
		return nil, false
	}
	return deps, true
}

func writeAuthenticatedSession(c *gin.Context, rt *core.APIRuntime, sessionID, username string, ttl time.Duration, persistent bool) {
	setSessionCookie(c, sessionID, ttl, persistent, securityConfig(rt))
	c.JSON(http.StatusOK, contracts.AuthStatusResponse{
		Initialized: true, Authenticated: true, SessionID: sessionID, Username: strings.TrimSpace(username),
	})
}

// @Summary Get authentication status
// @Description Check if authentication is initialized and if the current session is authenticated
// @Tags auth
// @Produce json
// @Success 200 {object} contracts.AuthStatusResponse
// @Failure 503 {object} contracts.ErrorResponse
// @Router /api/v1/auth/status [get]
func getAuthStatus(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		deps, ok := requireAuthDeps(c, rt)
		if !ok {
			return
		}
		if !deps.Auth.IsInitialized() {
			c.JSON(http.StatusOK, contracts.AuthStatusResponse{Initialized: false, Authenticated: false})
			return
		}
		resp := contracts.AuthStatusResponse{Initialized: true, Authenticated: false}
		if sessionID := sessionIDFromRequest(c); sessionID != "" {
			if username, authErr := deps.Auth.AuthenticateSession(sessionID); authErr == nil {
				resp.Authenticated = true
				resp.Username = username
			} else if errors.Is(authErr, ErrInvalidSession) {
				clearSessionCookie(c, securityConfig(rt))
			}
		}
		c.JSON(http.StatusOK, resp)
	}
}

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
		deps, ok := requireAuthDeps(c, rt)
		if !ok {
			return
		}
		if tracker.isBlocked() {
			c.AbortWithStatusJSON(http.StatusTooManyRequests, contracts.ErrorResponse{Error: "too many setup attempts, please try again later"})
			return
		}

		bootstrapSecret := deps.Auth.GetEnv("JAVINIZER_SETUP_SECRET")
		clientIP := peerIP(c.Request.RemoteAddr)
		if bootstrapSecret != "" {
			if subtle.ConstantTimeCompare([]byte(c.GetHeader("X-Setup-Secret")), []byte(bootstrapSecret)) != 1 {
				tracker.recordFailure()
				logging.Warnf("Setup attempt rejected from %s: invalid bootstrap secret", clientIP)
				c.AbortWithStatusJSON(http.StatusForbidden, contracts.ErrorResponse{Error: "setup requires a bootstrap secret", Code: authUnauthorizedCode})
				return
			}
		} else if !isTrustedClient(clientIP, deps.Auth.GetEnv) {
			tracker.recordFailure()
			logging.Warnf("Setup attempt rejected from %s: remote access without bootstrap secret", clientIP)
			c.AbortWithStatusJSON(http.StatusForbidden, contracts.ErrorResponse{Error: "setup is only available from localhost or trusted networks", Code: authUnauthorizedCode})
			return
		}
		tracker.reset()

		if deps.Auth.IsInitialized() {
			core.WriteCodedError(c, http.StatusConflict, "AUTH_USER_EXISTS", "authentication is already initialized")
			return
		}
		req, ok := core.BindJSONWithError[contracts.AuthCredentialsRequest](c, "invalid authentication payload")
		if !ok {
			return
		}

		if err := deps.Auth.Setup(req.Username, req.Password); err != nil {
			switch {
			case errors.Is(err, ErrAuthAlreadySet):
				core.WriteCodedError(c, http.StatusConflict, "AUTH_USER_EXISTS", "authentication is already initialized")
			case errors.Is(err, ErrInvalidUsername), errors.Is(err, ErrWeakPassword):
				core.WriteCodedError(c, http.StatusBadRequest, "AUTH_INVALID_CREDENTIALS", err.Error())
			default:
				core.WriteError(c, http.StatusInternalServerError, "failed to initialize authentication")
			}
			return
		}

		sessionID, err := deps.Auth.Login(req.Username, req.Password, true)
		if core.WriteErrorMsgIf(c, http.StatusInternalServerError, err, "failed to create authenticated session") {
			return
		}
		writeAuthenticatedSession(c, rt, sessionID, req.Username, deps.Auth.PersistentSessionTTL(), true)
	}
}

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
		deps, ok := requireAuthDeps(c, rt)
		if !ok {
			return
		}
		req, ok := core.BindJSONWithError[contracts.AuthCredentialsRequest](c, "invalid authentication payload")
		if !ok {
			return
		}

		sessionID, err := deps.Auth.Login(req.Username, req.Password, req.RememberMe)
		if err != nil {
			switch {
			case errors.Is(err, ErrAuthNotInitialized):
				core.WriteError(c, http.StatusServiceUnavailable, authUninitializedMessage)
			case errors.Is(err, ErrInvalidCredentials):
				core.WriteCodedError(c, http.StatusUnauthorized, "AUTH_INVALID_CREDENTIALS", "invalid username or password")
			case errors.Is(err, ErrLoginRateLimited):
				core.WriteError(c, http.StatusTooManyRequests, "too many login attempts, please try again later")
			default:
				core.WriteError(c, http.StatusInternalServerError, "authentication failed")
			}
			return
		}

		sessionTTL := deps.Auth.SessionTTL()
		if req.RememberMe {
			sessionTTL = deps.Auth.PersistentSessionTTL()
		}
		writeAuthenticatedSession(c, rt, sessionID, req.Username, sessionTTL, req.RememberMe)
	}
}

// @Summary Logout
// @Description End the current authenticated session
// @Tags auth
// @Produce json
// @Success 200 {object} map[string]string
// @Router /api/v1/auth/logout [post]
func logoutAuth(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		if rt != nil {
			if deps := rt.Deps(); deps != nil && deps.Auth != nil {
				if sessionID := sessionIDFromRequest(c); sessionID != "" {
					deps.Auth.Logout(sessionID)
				}
			}
		}
		clearSessionCookie(c, securityConfig(rt))
		core.WriteOKMessage(c, "logged out")
	}
}

func newSessionCookie(c *gin.Context, value string, cfg *core.SecurityNarrowConfig) *http.Cookie {
	return &http.Cookie{
		Name: sessionCookieName, Value: value, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: isSecureRequest(c.Request, cfg),
	}
}

func setSessionCookie(c *gin.Context, sessionID string, ttl time.Duration, persistent bool, cfg *core.SecurityNarrowConfig) {
	cookie := newSessionCookie(c, sessionID, cfg)
	if persistent {
		cookie.MaxAge = int(ttl.Seconds())
		cookie.Expires = time.Now().Add(ttl).UTC()
	}
	http.SetCookie(c.Writer, cookie)
}

func clearSessionCookie(c *gin.Context, cfg *core.SecurityNarrowConfig) {
	cookie := newSessionCookie(c, "", cfg)
	cookie.MaxAge = -1
	cookie.Expires = time.Unix(0, 0).UTC()
	http.SetCookie(c.Writer, cookie)
}

func isSecureRequest(r *http.Request, cfg *core.SecurityNarrowConfig) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil || (cfg != nil && cfg.ForceSecureCookies) {
		return true
	}
	if cfg != nil && len(cfg.TrustedProxies) > 0 && strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		clientIP := peerIP(r.RemoteAddr)
		parsedClientIP := net.ParseIP(clientIP)
		for _, trusted := range cfg.TrustedProxies {
			if isTrustedProxyIP(clientIP, parsedClientIP, trusted) {
				return true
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
