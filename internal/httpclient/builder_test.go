package httpclient

import (
	"fmt"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mergeCookieHeader(existing, new map[string]string) string {
	cookies := make(map[string]string)
	for k, v := range existing {
		cookies[k] = v
	}
	for k, v := range new {
		cookies[k] = v
	}
	parts := make([]string, 0, len(cookies))
	for name, value := range cookies {
		parts = append(parts, fmt.Sprintf("%s=%s", name, value))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "; ")
}

func TestBuildScraperClient_Defaults(t *testing.T) {
	res, err := BuildScraperClient(nil, nil, models.FlareSolverrConfig{})

	require.NoError(t, err)
	require.NotNil(t, res)
	require.NotNil(t, res.Client)

	assert.Equal(t, DefaultRetryCount, res.Client.RetryCount)
	assert.Equal(t, DefaultTimeout, res.Client.GetClient().Timeout)
	assert.Nil(t, res.FlareSolverr)
	assert.False(t, res.ProxyEnabled)
}

func TestBuildScraperClient_Options(t *testing.T) {
	tests := []struct {
		name       string
		settings   *models.ScraperSettings
		opts       []ScraperOption
		wantRetry  int
		wantHeader map[string]string
	}{
		{
			name:      "retry count from settings",
			settings:  &models.ScraperSettings{RetryCount: 5},
			wantRetry: 5,
		},
		{
			name: "headers option",
			opts: []ScraperOption{
				WithHeaders(map[string]string{"X-Custom": "value"}),
			},
			wantHeader: map[string]string{"X-Custom": "value"},
		},
		{
			name: "multiple headers merged",
			opts: []ScraperOption{
				WithHeaders(map[string]string{"X-One": "1", "X-Two": "2"}),
				WithHeaders(map[string]string{"X-Three": "3"}),
			},
			wantHeader: map[string]string{
				"X-One":   "1",
				"X-Two":   "2",
				"X-Three": "3",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := BuildScraperClient(tt.settings, nil, models.FlareSolverrConfig{}, tt.opts...)
			require.NoError(t, err)
			require.NotNil(t, res)

			if tt.wantRetry != 0 {
				assert.Equal(t, tt.wantRetry, res.Client.RetryCount)
			}
			for k, v := range tt.wantHeader {
				assert.Equal(t, v, res.Client.Header.Get(k))
			}
		})
	}
}

func TestBuildScraperClient_FlareSolverr(t *testing.T) {
	t.Run("disabled FlareSolverr", func(t *testing.T) {
		res, err := BuildScraperClient(&models.ScraperSettings{UseFlareSolverr: true}, nil, models.FlareSolverrConfig{}, WithFlareSolverr())
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Nil(t, res.FlareSolverr)
	})

	t.Run("enabled FlareSolverr requires WithFlareSolverr opt-in", func(t *testing.T) {
		fsCfg := models.FlareSolverrConfig{
			Enabled:    true,
			URL:        "http://localhost:8191/v1",
			Timeout:    30,
			MaxRetries: 3,
		}

		noOptIn, err := BuildScraperClient(&models.ScraperSettings{UseFlareSolverr: true}, nil, fsCfg)
		require.NoError(t, err)
		assert.Nil(t, noOptIn.FlareSolverr)

		withOptIn, err := BuildScraperClient(&models.ScraperSettings{UseFlareSolverr: true}, nil, fsCfg, WithFlareSolverr())
		require.NoError(t, err)
		assert.NotNil(t, withOptIn.FlareSolverr)
	})

	t.Run("direct proxy mode does not leak global proxy to FlareSolverr", func(t *testing.T) {
		globalProxy := &models.ProxyConfig{
			Enabled: true,
			Profiles: map[string]models.ProxyProfile{
				"default": {URL: "http://proxy.example.com:8080"},
			},
			DefaultProfile: "default",
		}
		fsCfg := models.FlareSolverrConfig{
			Enabled:    true,
			URL:        "http://localhost:8191/v1",
			Timeout:    30,
			MaxRetries: 3,
		}

		res, err := BuildScraperClient(&models.ScraperSettings{
			UseFlareSolverr: true,
			Proxy:           &models.ProxyConfig{Enabled: false},
		}, globalProxy, fsCfg, WithFlareSolverr())

		require.NoError(t, err)
		require.NotNil(t, res.FlareSolverr)
		assert.False(t, res.ProxyEnabled)
		assert.Nil(t, res.FlareSolverr.requestProxy)
	})

	t.Run("inherit proxy mode passes global proxy to FlareSolverr", func(t *testing.T) {
		globalProxy := &models.ProxyConfig{
			Enabled: true,
			Profiles: map[string]models.ProxyProfile{
				"default": {URL: "http://proxy.example.com:8080"},
			},
			DefaultProfile: "default",
		}
		fsCfg := models.FlareSolverrConfig{
			Enabled:    true,
			URL:        "http://localhost:8191/v1",
			Timeout:    30,
			MaxRetries: 3,
		}

		res, err := BuildScraperClient(&models.ScraperSettings{
			UseFlareSolverr: true,
		}, globalProxy, fsCfg, WithFlareSolverr())

		require.NoError(t, err)
		require.NotNil(t, res.FlareSolverr)
		assert.True(t, res.ProxyEnabled)
		require.NotNil(t, res.FlareSolverr.requestProxy)
		assert.Equal(t, "http://proxy.example.com:8080", res.FlareSolverr.requestProxy.URL)
	})
}

func TestBuildScraperClient_CookiesAndProxy(t *testing.T) {
	globalProxy := &models.ProxyConfig{
		Enabled: true,
		Profiles: map[string]models.ProxyProfile{
			"default": {URL: "http://proxy.test:8080"},
		},
		DefaultProfile: "default",
	}
	res, err := BuildScraperClient(
		&models.ScraperSettings{Timeout: 45, RetryCount: 5},
		globalProxy,
		models.FlareSolverrConfig{},
		WithCookies(map[string]string{"session": "abc123", "token": "xyz789"}),
	)
	require.NoError(t, err)
	assert.Equal(t, 5, res.Client.RetryCount)
	assert.True(t, res.ProxyEnabled)
	require.NotNil(t, res.ProxyProfile)
	assert.Equal(t, "http://proxy.test:8080", res.ProxyProfile.URL)
	cookieHeader := res.Client.Header.Get("Cookie")
	assert.Contains(t, cookieHeader, "session=abc123")
	assert.Contains(t, cookieHeader, "token=xyz789")
}

func TestHeaderPresets(t *testing.T) {
	t.Run("StandardHTMLHeaders", func(t *testing.T) {
		headers := StandardHTMLHeaders()
		assert.Contains(t, headers, "Accept")
		assert.Contains(t, headers, "Accept-Language")
		assert.Contains(t, headers, "Connection")
	})

	t.Run("JSONAPIHeaders", func(t *testing.T) {
		headers := JSONAPIHeaders()
		assert.Equal(t, "application/json, text/plain, */*", headers["Accept"])
	})

	t.Run("RefererHeader", func(t *testing.T) {
		headers := RefererHeader("https://example.com/page")
		assert.Equal(t, "https://example.com/page", headers["Referer"])
	})

	t.Run("DMMHeaders", func(t *testing.T) {
		headers := DMMHeaders()
		assert.Contains(t, headers["Cookie"], "age_check_done=1")
		assert.Contains(t, headers["Cookie"], "cklg=ja")
	})

	t.Run("R18DevHeaders", func(t *testing.T) {
		headers := R18DevHeaders()
		assert.Equal(t, "application/json, text/plain, */*", headers["Accept"])
	})

	t.Run("UserAgentHeader", func(t *testing.T) {
		headers := UserAgentHeader("")
		assert.NotEmpty(t, headers["User-Agent"])

		headers = UserAgentHeader("CustomAgent/1.0")
		assert.Equal(t, "CustomAgent/1.0", headers["User-Agent"])
	})

	t.Run("CombineHeaders", func(t *testing.T) {
		combined := CombineHeaders(
			StandardHTMLHeaders(),
			RefererHeader("https://example.com"),
			map[string]string{"X-Custom": "value"},
		)
		assert.Contains(t, combined, "Accept")
		assert.Contains(t, combined, "Referer")
		assert.Contains(t, combined, "X-Custom")
	})

	t.Run("mergeCookieHeader", func(t *testing.T) {
		existing := map[string]string{"a": "1", "b": "2"}
		next := map[string]string{"b": "3", "c": "4"}
		merged := mergeCookieHeader(existing, next)
		assert.Contains(t, merged, "a=1")
		assert.Contains(t, merged, "b=3")
		assert.Contains(t, merged, "c=4")
	})
}

func TestIsValidCookieName(t *testing.T) {
	assert.False(t, isValidCookieName(""))
	assert.True(t, isValidCookieName("session_id"))
	assert.True(t, isValidCookieName("my-cookie!"))
	assert.False(t, isValidCookieName("my cookie"))
	assert.False(t, isValidCookieName("my;cookie"))
	assert.False(t, isValidCookieName("クッキー"))
}

func TestSanitizeCookieValue(t *testing.T) {
	assert.Equal(t, "abc123", sanitizeCookieValue("abc123"))
	assert.Equal(t, "abc", sanitizeCookieValue("a;b;c"))
	assert.Equal(t, "abc", sanitizeCookieValue(`a"b"c`))
	assert.Equal(t, "abc", sanitizeCookieValue(`a\b\c`))
	assert.Equal(t, "abc", sanitizeCookieValue("a\nb\nc"))
	assert.Equal(t, "abc", sanitizeCookieValue("a\rb\rc"))
	assert.Equal(t, "abc", sanitizeCookieValue("a\x00b\x01c"))
}

func TestBuildCookieHeader(t *testing.T) {
	t.Run("builds valid cookie header", func(t *testing.T) {
		result := buildCookieHeader(map[string]string{"session": "abc123", "lang": "en"})
		assert.Contains(t, result, "session=abc123")
		assert.Contains(t, result, "lang=en")
	})

	t.Run("skips invalid cookie names", func(t *testing.T) {
		result := buildCookieHeader(map[string]string{"valid": "yes", "inva lid": "no"})
		assert.Contains(t, result, "valid=yes")
		assert.NotContains(t, result, "inva lid")
	})

	t.Run("empty cookies returns empty string", func(t *testing.T) {
		assert.Equal(t, "", buildCookieHeader(map[string]string{}))
	})
}
