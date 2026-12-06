package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSanitizeLogPathAndFormatter(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"no query", "/api/v1/temp/image", "/api/v1/temp/image"},
		{"empty query", "/api/v1/temp/image?", "/api/v1/temp/image?"},
		{"unrelated query unchanged", "/api/v1/temp/image?url=https://example.com/a.jpg", "/api/v1/temp/image?url=https://example.com/a.jpg"},
		{"session param redacted", "/api/v1/temp/image?session=super-secret-sid", "/api/v1/temp/image?session=[REDACTED]"},
		{"session param among others", "/api/v1/temp/image?url=https://example.com/a.jpg&session=secret123&size=lg", "/api/v1/temp/image?url=https://example.com/a.jpg&session=[REDACTED]&size=lg"},
		{"case-insensitive and encoded session key", "/api/v1/temp/image?%73ession=secret1&SESSION=secret2", "/api/v1/temp/image?%73ession=[REDACTED]&SESSION=[REDACTED]"},
		{"bare session flag without value", "/api/v1/temp/image?session&foo=1", "/api/v1/temp/image?[REDACTED]&foo=1"},
		{"malformed escape in other key does not break redaction", "/api/v1/temp/image?%zz=1&session=secret", "/api/v1/temp/image?%zz=1&session=[REDACTED]"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, sanitizeLogPath(tc.in))
		})
	}

	t.Run("formatGinLogLine redacts session and truncates long latency", func(t *testing.T) {
		line := formatGinLogLine(gin.LogFormatterParams{
			TimeStamp:  time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			StatusCode: http.StatusOK,
			Latency:    2*time.Minute + 500*time.Millisecond,
			ClientIP:   "127.0.0.1",
			Method:     http.MethodGet,
			Path:       "/api/v1/temp/image?url=a&session=top-secret-token",
		})
		assert.NotContains(t, line, "top-secret-token")
		assert.Contains(t, line, "session=[REDACTED]")
		assert.Contains(t, line, "2m0s")
	})

	t.Run("gin logger middleware never writes raw session token", func(t *testing.T) {
		var buf bytes.Buffer
		r := gin.New()
		r.Use(gin.LoggerWithConfig(gin.LoggerConfig{
			Output:    &buf,
			Formatter: formatGinLogLine,
		}))
		r.GET("/api/v1/temp/image", func(c *gin.Context) {
			c.Status(http.StatusOK)
		})

		req := httptest.NewRequest(http.MethodGet, "/api/v1/temp/image?url=https://example.com/img.jpg&session=live-session-secret", nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)
		assert.NotContains(t, buf.String(), "live-session-secret")
		assert.Contains(t, buf.String(), "session=[REDACTED]")
	})
}

func TestConfigureTrustedProxies(t *testing.T) {
	t.Run("empty trusted proxies ignores spoofed X-Forwarded-For", func(t *testing.T) {
		r := gin.New()
		configureTrustedProxies(r, nil)
		var gotIP string
		r.GET("/ip", func(c *gin.Context) {
			gotIP = c.ClientIP()
			c.Status(http.StatusOK)
		})

		req := httptest.NewRequest(http.MethodGet, "/ip", nil)
		req.RemoteAddr = "198.51.100.10:54321"
		req.Header.Set("X-Forwarded-For", "203.0.113.99")
		r.ServeHTTP(httptest.NewRecorder(), req)

		assert.Equal(t, "198.51.100.10", gotIP)
	})

	t.Run("configured trusted proxy trusts X-Forwarded-For only from trusted peer", func(t *testing.T) {
		r := gin.New()
		configureTrustedProxies(r, []string{"10.0.0.1/32"})
		var gotIP string
		r.GET("/ip", func(c *gin.Context) {
			gotIP = c.ClientIP()
			c.Status(http.StatusOK)
		})

		reqTrusted := httptest.NewRequest(http.MethodGet, "/ip", nil)
		reqTrusted.RemoteAddr = "10.0.0.1:40000"
		reqTrusted.Header.Set("X-Forwarded-For", "203.0.113.42")
		r.ServeHTTP(httptest.NewRecorder(), reqTrusted)
		assert.Equal(t, "203.0.113.42", gotIP)

		reqUntrusted := httptest.NewRequest(http.MethodGet, "/ip", nil)
		reqUntrusted.RemoteAddr = "198.51.100.20:40000"
		reqUntrusted.Header.Set("X-Forwarded-For", "203.0.113.42")
		r.ServeHTTP(httptest.NewRecorder(), reqUntrusted)
		assert.Equal(t, "198.51.100.20", gotIP)
	})

	t.Run("invalid trusted proxy entry fails closed to trusting no proxies", func(t *testing.T) {
		r := gin.New()
		configureTrustedProxies(r, []string{"not-an-ip-or-cidr"})
		var gotIP string
		r.GET("/ip", func(c *gin.Context) {
			gotIP = c.ClientIP()
			c.Status(http.StatusOK)
		})

		req := httptest.NewRequest(http.MethodGet, "/ip", nil)
		req.RemoteAddr = "198.51.100.30:40000"
		req.Header.Set("X-Forwarded-For", "203.0.113.99")
		r.ServeHTTP(httptest.NewRecorder(), req)

		assert.Equal(t, "198.51.100.30", gotIP)
	})
}
