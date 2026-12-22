package auth

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/token"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/logging"
)

const sessionCookieName = "javinizer_session"

func sessionIDFromRequest(c *gin.Context) string {
	if sid, err := c.Cookie(sessionCookieName); err == nil && strings.TrimSpace(sid) != "" {
		return sid
	}
	if sid := c.GetHeader("X-Session-ID"); strings.TrimSpace(sid) != "" {
		return sid
	}
	if sid := c.Query("session"); strings.TrimSpace(sid) != "" {
		return sid
	}
	return ""
}

type authDisabler interface {
	IsDisabled() bool
}

func authBypassed(auth commandutil.AuthProvider) bool {
	d, ok := auth.(authDisabler)
	return ok && d.IsDisabled()
}

func abortUnauthorized(c *gin.Context, msg string) {
	c.AbortWithStatusJSON(http.StatusUnauthorized, contracts.ErrorResponse{Error: msg, Code: authUnauthorizedCode})
}

func resolveAuth(c *gin.Context, rt *core.APIRuntime) (deps *core.APIDeps, handled bool) {
	if rt == nil || rt.Deps() == nil || rt.Deps().Auth == nil {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: authUnavailableMessage})
		return nil, true
	}
	deps = rt.Deps()
	if authBypassed(deps.Auth) {
		c.Next()
		return deps, true
	}
	return deps, false
}

func securityConfig(rt *core.APIRuntime) *core.SecurityNarrowConfig {
	if rt == nil {
		return nil
	}
	return rt.GetAPIConfig().SecurityConfig()
}

func requireTokenOrSession(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		deps, handled := resolveAuth(c, rt)
		if handled {
			return
		}
		if !deps.Auth.IsInitialized() {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: authUninitializedMessage})
			return
		}

		const bearerPrefix = "Bearer "
		if authHeader := c.GetHeader("Authorization"); len(authHeader) >= len(bearerPrefix) && strings.EqualFold(authHeader[:len(bearerPrefix)], bearerPrefix) {
			rawToken := authHeader[len(bearerPrefix):]
			if !strings.HasPrefix(rawToken, token.TokenPrefix) {
				abortUnauthorized(c, "invalid or revoked token")
				return
			}
			tokenID, err := deps.Auth.ValidateToken(c.Request.Context(), token.HashToken(rawToken))
			if err != nil {
				abortUnauthorized(c, "invalid or revoked token")
				return
			}
			if err := deps.Auth.UpdateTokenLastUsed(c.Request.Context(), tokenID); err != nil {
				logging.Warnf("failed to update token last_used_at for %s: %v", tokenID, err)
			}
			c.Set("auth_method", "token")
			c.Set("token_id", tokenID)
			c.Set("auth_username", "api_token")
			c.Next()
			return
		}

		sessionID := sessionIDFromRequest(c)
		if sessionID == "" {
			abortUnauthorized(c, authRequiredMessage)
			return
		}

		username, err := deps.Auth.AuthenticateSession(sessionID)
		if err != nil {
			if errors.Is(err, ErrAuthNotInitialized) {
				c.AbortWithStatusJSON(http.StatusServiceUnavailable, contracts.ErrorResponse{Error: authUninitializedMessage})
				return
			}
			clearSessionCookie(c, securityConfig(rt))
			abortUnauthorized(c, authRequiredMessage)
			return
		}

		c.Set("auth_method", "session")
		c.Set("auth_username", username)
		c.Next()
	}
}
