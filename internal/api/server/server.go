package server

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/logging"
)

// isSameOrigin checks if the origin matches the request host (same-origin).
func isSameOrigin(origin string, r *http.Request) bool {
	if origin == "" {
		return true
	}

	u, err := url.Parse(origin)
	if err != nil {
		return false
	}

	reqScheme := "http"
	if r.TLS != nil {
		reqScheme = "https"
	}

	originPort := core.EffectiveOriginPort(u)

	reqHost := r.Host
	reqPort := ""
	if host, port, err := net.SplitHostPort(r.Host); err == nil {
		reqHost = host
		reqPort = port
	}
	if reqPort == "" {
		if reqScheme == "http" {
			reqPort = "80"
		} else {
			reqPort = "443"
		}
	}

	return strings.EqualFold(u.Scheme, reqScheme) &&
		strings.EqualFold(u.Hostname(), reqHost) &&
		originPort == reqPort
}

// isOriginAllowed checks if an origin is allowed based on configuration.
func isOriginAllowed(origin string, allowedOrigins []string) bool {
	for _, allowed := range allowedOrigins {
		if allowed == "*" {
			logging.Warn("Ignoring wildcard '*' in AllowedOrigins - only exact origin matches are supported for security")
			continue
		}
		if allowed == origin {
			return true
		}
	}
	return false
}

// acceptsHTML checks if the request Accept header includes text/html with q>0.
func acceptsHTML(c *gin.Context) bool {
	accept := c.GetHeader("Accept")
	if accept == "" {
		return false
	}

	parts := strings.Split(accept, ",")
	for _, part := range parts {
		part = strings.TrimSpace(strings.ToLower(part))
		segments := strings.Split(part, ";")

		mediaType := strings.TrimSpace(segments[0])
		if mediaType != "text/html" {
			continue
		}

		qValue := 1.0
		for i := 1; i < len(segments); i++ {
			param := strings.TrimSpace(segments[i])
			if strings.HasPrefix(param, "q=") {
				qStr := strings.TrimSpace(strings.TrimPrefix(param, "q="))
				if qStr == "0" || qStr == "0.0" || qStr == "0.00" || qStr == "0.000" {
					qValue = 0.0
				}
				break
			}
		}

		if qValue > 0 {
			return true
		}
	}

	return false
}

// NewServer creates and configures the Gin router with all API endpoints.
// NewServer builds the Gin engine from an APIRuntime. The runtime must be
// initialized (InitAPIConfig called) — BootstrapAPI handles this. Callers
// that construct APIDeps directly (e.g. tests) should create the APIRuntime
// via NewAPIRuntime and call InitAPIConfig before passing it here.
func NewServer(rt *core.APIRuntime) *gin.Engine {
	rt.InitAPIConfig()

	runtime := rt.EnsureRuntime()
	runtime.ResetWebSocketHub()

	runtime.SetWebSocketUpgrader(websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool {
			origin := r.Header.Get("Origin")
			allowedOrigins := rt.GetAPIConfig().AllowedOrigins
			if origin != "" && isSameOrigin(origin, r) {
				return true
			}
			if len(allowedOrigins) == 0 && origin == "" {
				return true
			}
			if len(allowedOrigins) > 0 && isOriginAllowed(origin, allowedOrigins) {
				return true
			}
			logging.Debugf("WebSocket: Rejected origin %s (not same-origin and not in allowed list)", origin)
			return false
		},
	})

	if rt.GetAPIConfig().LogLevel != "debug" {
		gin.SetMode(gin.ReleaseMode)
	}

	router := gin.New()
	configureTrustedProxies(router, rt.GetAPIConfig().TrustedProxies)
	router.Use(
		gin.LoggerWithConfig(gin.LoggerConfig{
			Output:    logging.OutputWriter(),
			Formatter: formatGinLogLine,
		}),
		gin.RecoveryWithWriter(logging.ErrorOutputWriter()),
	)
	webAssets := loadWebUIAssets()

	registerCORSMiddleware(router, rt)
	registerDocumentationRoutes(router)
	registerCoreRoutes(router, rt)
	registerAPIV1Routes(router, rt)
	registerStaticWebRoutes(router, webAssets)
	registerNoRouteHandler(router, webAssets, rt)
	logRegisteredRoutes(router)

	// BootstrapAPI only configured the repair task. Start it at the server
	// boundary, after bootstrap has returned, so slow/unavailable ledger roots
	// cannot hold up API availability. It is one-shot and tied to rt.Shutdown.
	rt.StartStartupSweep()
	rt.StartOfflineNameSync()

	return router
}

// serveScalarDocs serves the Scalar API documentation UI.
func serveScalarDocs(c *gin.Context) {
	html := `<!doctype html>
<html>
  <head>
    <title>Javinizer API Documentation</title>
    <meta charset="utf-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1" />
  </head>
  <body>
    <script
      id="api-reference"
      data-url="/docs/openapi.json"></script>
    <script src="https://cdn.jsdelivr.net/npm/@scalar/api-reference"></script>
  </body>
</html>`
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.String(http.StatusOK, html)
}

// LogServerInfo logs information about the running server.
func LogServerInfo(cfg *config.Config) {
	addr := fmt.Sprintf("%s:%d", cfg.Server.Host, cfg.Server.Port)
	logging.Infof("Starting API server on %s", addr)
	logging.Infof("📚 API Documentation (Scalar): http://%s/docs", addr)
	logging.Infof("📖 Swagger UI: http://%s/swagger/index.html", addr)
	logging.Infof("🏥 Health check: http://%s/health", addr)
}

func configureTrustedProxies(router *gin.Engine, trustedProxies []string) {
	if len(trustedProxies) == 0 {
		_ = router.SetTrustedProxies(nil)
		return
	}
	if err := router.SetTrustedProxies(trustedProxies); err != nil {
		logging.Warnf("Invalid trusted_proxies configuration (%v), disabling proxy header trust", err)
		_ = router.SetTrustedProxies(nil)
	}
}

func formatGinLogLine(param gin.LogFormatterParams) string {
	latency := param.Latency
	if latency > time.Minute {
		latency = latency.Truncate(time.Second)
	}
	return fmt.Sprintf("[GIN] %v | %3d | %13v | %15s | %-7s %#v\n%s",
		param.TimeStamp.Format("2006/01/02 - 15:04:05"),
		param.StatusCode,
		latency,
		param.ClientIP,
		param.Method,
		sanitizeLogPath(param.Path),
		param.ErrorMessage,
	)
}

func sanitizeLogPath(rawPath string) string {
	path, rawQuery, found := strings.Cut(rawPath, "?")
	if !found || rawQuery == "" {
		return rawPath
	}
	parts := strings.Split(rawQuery, "&")
	redacted := false
	for i, part := range parts {
		key, _, hasEq := strings.Cut(part, "=")
		unescapedKey, err := url.QueryUnescape(key)
		if err != nil {
			unescapedKey = key
		}
		if strings.EqualFold(strings.TrimSpace(unescapedKey), "session") {
			if hasEq {
				parts[i] = key + "=[REDACTED]"
			} else {
				parts[i] = "[REDACTED]"
			}
			redacted = true
		}
	}
	if !redacted {
		return rawPath
	}
	return path + "?" + strings.Join(parts, "&")
}
