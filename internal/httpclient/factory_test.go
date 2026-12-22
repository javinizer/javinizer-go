package httpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/proxy"
)

func TestNewHTTPClient_NoProxy(t *testing.T) {
	client, err := NewHTTPClient(nil, 30*time.Second)
	if err != nil {
		t.Fatalf("NewHTTPClient failed: %v", err)
	}

	if client.Timeout != 30*time.Second {
		t.Errorf("Expected timeout 30s, got %v", client.Timeout)
	}
}

func TestNewHTTPClient_InvalidProxy(t *testing.T) {
	proxyProfile := &models.ProxyProfile{
		URL: "://invalid",
	}

	_, err := NewHTTPClient(proxyProfile, 30*time.Second)
	if err == nil {
		t.Error("Expected error for invalid proxy URL")
	}
}

func TestSanitizeProxyURL_WithCredentials(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "HTTP with credentials",
			input:    "http://user:pass@proxy.example.com:8080",
			expected: "http://%5BREDACTED%5D@proxy.example.com:8080", // URL-encoded [REDACTED]
		},
		{
			name:     "SOCKS5 with credentials",
			input:    "socks5://admin:secret@localhost:1080",
			expected: "socks5://%5BREDACTED%5D@localhost:1080", // URL-encoded [REDACTED]
		},
		{
			name:     "No credentials",
			input:    "http://proxy.example.com:8080",
			expected: "http://proxy.example.com:8080",
		},
		{
			name:     "No scheme host only",
			input:    "proxy.example.com:8080",
			expected: "http://proxy.example.com:8080",
		},
		{
			name:     "Invalid URL",
			input:    "://invalid",
			expected: "://invalid",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := SanitizeProxyURL(tt.input)
			if result != tt.expected {
				t.Errorf("SanitizeProxyURL(%q) = %q, expected %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestNewTransport_SOCKS5EmbeddedCredentials(t *testing.T) {
	origDialer := socks5Dialer
	t.Cleanup(func() { socks5Dialer = origDialer })

	tests := []struct {
		name         string
		profile      *models.ProxyProfile
		wantAuth     bool
		wantUser     string
		wantPassword string
	}{
		{
			name:         "embedded user and pass",
			profile:      &models.ProxyProfile{URL: "socks5://alice:s3cr3t@proxy.example.com:1080"},
			wantAuth:     true,
			wantUser:     "alice",
			wantPassword: "s3cr3t",
		},
		{
			name:         "embedded username only",
			profile:      &models.ProxyProfile{URL: "socks5://alice@proxy.example.com:1080"},
			wantAuth:     true,
			wantUser:     "alice",
			wantPassword: "",
		},
		{
			name: "explicit credentials override embedded credentials",
			profile: &models.ProxyProfile{
				URL:      "socks5://embedded:old@proxy.example.com:1080",
				Username: "explicit",
				Password: "new",
			},
			wantAuth:     true,
			wantUser:     "explicit",
			wantPassword: "new",
		},
		{
			name:     "no credentials",
			profile:  &models.ProxyProfile{URL: "socks5://proxy.example.com:1080"},
			wantAuth: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotAuth *proxy.Auth
			var gotAddr string
			socks5Dialer = func(network, addr string, auth *proxy.Auth, forward proxy.Dialer) (proxy.Dialer, error) {
				gotAddr = addr
				gotAuth = auth
				return proxy.Direct, nil
			}

			tr, err := NewTransport(tc.profile)
			require.NoError(t, err)
			require.NotNil(t, tr)
			assert.Equal(t, "proxy.example.com:1080", gotAddr)
			if tc.wantAuth {
				require.NotNil(t, gotAuth)
				assert.Equal(t, tc.wantUser, gotAuth.User)
				assert.Equal(t, tc.wantPassword, gotAuth.Password)
			} else {
				assert.Nil(t, gotAuth)
			}
		})
	}
}

func TestNewSSRFSafeTransport_SOCKS5AndHTTPProxyValidation(t *testing.T) {
	t.Run("invalid proxy URL returns error", func(t *testing.T) {
		tr, err := NewSSRFSafeTransport(&models.ProxyProfile{URL: "://bad"}, nil, 5*time.Second)
		require.Error(t, err)
		assert.Nil(t, tr)
	})

	t.Run("SOCKS5 proxy host is SSRF checked against allowedProxyCIDRs", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = ln.Close() }()

		var accepted atomic.Int32
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				accepted.Add(1)
				_ = conn.Close()
			}
		}()

		t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
			if ip := net.ParseIP(host); ip != nil {
				return []net.IP{ip}, nil
			}
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		}))

		profile := &models.ProxyProfile{URL: "socks5://" + ln.Addr().String()}

		blockedTr, err := NewSSRFSafeTransport(profile, nil, 5*time.Second)
		require.NoError(t, err)
		_, err = blockedTr.DialContext(context.Background(), "tcp", "example.com:80")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "SSRF blocked")
		assert.Equal(t, int32(0), accepted.Load(), "blocked SOCKS5 proxy must never receive a TCP connection")

		_, loopNet, err := net.ParseCIDR("127.0.0.1/32")
		require.NoError(t, err)
		allowedTr, err := NewSSRFSafeTransport(profile, []*net.IPNet{loopNet}, 5*time.Second)
		require.NoError(t, err)

		_, err = allowedTr.DialContext(context.Background(), "tcp", "127.0.0.1:8080")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "SSRF blocked")
		assert.Equal(t, int32(0), accepted.Load(), "private target must remain blocked even when proxy CIDR is trusted")

		_, err = allowedTr.DialContext(context.Background(), "tcp", "example.com:80")
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "SSRF blocked")
		assert.GreaterOrEqual(t, accepted.Load(), int32(1), "trusted SOCKS5 proxy host should be dialed")
	})

	t.Run("HTTP proxy uses allowedProxyCIDRs", func(t *testing.T) {
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer proxySrv.Close()

		_, loopNet, err := net.ParseCIDR("127.0.0.1/32")
		require.NoError(t, err)

		tr, err := NewSSRFSafeTransport(&models.ProxyProfile{URL: proxySrv.URL}, []*net.IPNet{loopNet}, 5*time.Second)
		require.NoError(t, err)
		require.NotNil(t, tr.Proxy)
	})
}

func TestFlareSolverr_ConcurrencyTimeoutBufferAndURLCap(t *testing.T) {
	t.Run("HTTP client timeout includes buffer above maxTimeout", func(t *testing.T) {
		fs, err := newFlareSolverr(&models.FlareSolverrConfig{
			URL:     "http://127.0.0.1:8191/v1",
			Timeout: 30,
		})
		require.NoError(t, err)
		assert.Equal(t, 30*time.Second, fs.timeout)
		assert.Equal(t, 30*time.Second+flareSolverrHTTPTimeoutBuffer, fs.client.GetClient().Timeout)
	})

	t.Run("concurrent ResolveURLCtx requests execute in parallel without blocking on mutex and share one created session", func(t *testing.T) {
		var createCalls atomic.Int32
		var inHandler atomic.Int32
		bothEntered := make(chan struct{})
		var once sync.Once

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req flareSolverrRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			w.Header().Set("Content-Type", "application/json")
			switch req.Cmd {
			case "sessions.create":
				createCalls.Add(1)
				time.Sleep(20 * time.Millisecond)
				_, _ = w.Write([]byte(`{"status":"ok","session":"shared-sess"}`))
			case "request.get":
				if inHandler.Add(1) == 2 {
					once.Do(func() { close(bothEntered) })
				}
				select {
				case <-bothEntered:
				case <-time.After(2 * time.Second):
					w.WriteHeader(http.StatusGatewayTimeout)
					return
				}
				_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"<html>ok</html>","cookies":[{"name":"c","value":"v"}]}}`))
			case "sessions.destroy":
				_, _ = w.Write([]byte(`{"status":"ok"}`))
			}
		}))
		defer srv.Close()

		fs, err := newFlareSolverr(&models.FlareSolverrConfig{URL: srv.URL, Timeout: 5})
		require.NoError(t, err)
		defer func() { _ = fs.Close() }()

		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				_, _, errs[idx] = fs.ResolveURLCtx(context.Background(), "https://example.com/p")
			}(i)
		}
		wg.Wait()
		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
		assert.Equal(t, int32(1), createCalls.Load())
	})

	t.Run("session.URLs is bounded at maxSessionTrackedURLs and getCookies handles empty", func(t *testing.T) {
		s := &flareSolverrSession{Token: "s1"}
		assert.Nil(t, s.getCookies())
		for i := 0; i < maxSessionTrackedURLs+10; i++ {
			s.addURL("https://example.com/" + string(rune('a'+(i%26))))
		}
		assert.Len(t, s.URLs, maxSessionTrackedURLs)
	})

	t.Run("stale resetPersistentSession is a no-op when session already replaced", func(t *testing.T) {
		var destroys atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			destroys.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		}))
		defer srv.Close()

		fs, err := newFlareSolverr(&models.FlareSolverrConfig{URL: srv.URL, Timeout: 5})
		require.NoError(t, err)
		fs.persistentSessionID = "newer-session"
		fs.resetPersistentSession("older-session")
		assert.Equal(t, int32(0), destroys.Load())
		assert.Equal(t, "newer-session", fs.persistentSessionID)
	})
}

func TestBatch6_InitScraperClientFallbackPreservesDefaultsHeadersAndCookies(t *testing.T) {
	settings := &models.ScraperSettings{Enabled: true}
	result := InitScraperClient(settings, malformedRecoveryProxy(), models.FlareSolverrConfig{},
		WithHeaders(map[string]string{
			"User-Agent": "TestUA/1.0",
			"Cookie":     "age_check_done=1",
		}),
		WithCookies(map[string]string{"session": "tok123"}),
	)

	require.NotNil(t, result)
	require.NotNil(t, result.Client)
	assert.False(t, result.ProxyEnabled)
	assert.Nil(t, result.ProxyProfile)
	assert.Equal(t, DefaultTimeout, result.Client.GetClient().Timeout)
	assert.Equal(t, DefaultRetryCount, result.Client.RetryCount)
	assert.Equal(t, "TestUA/1.0", result.Client.Header.Get("User-Agent"))
	assert.Equal(t, "age_check_done=1; session=tok123", result.Client.Header.Get("Cookie"))
}

func TestBatch6_InitScraperClientFallbackCookiesWithoutExistingHeader(t *testing.T) {
	result := InitScraperClient(nil, malformedRecoveryProxy(), models.FlareSolverrConfig{},
		WithCookies(map[string]string{"cf_clearance": "abc"}),
	)
	require.NotNil(t, result)
	require.NotNil(t, result.Client)
	assert.Equal(t, DefaultTimeout, result.Client.GetClient().Timeout)
	assert.Equal(t, DefaultRetryCount, result.Client.RetryCount)
	assert.Equal(t, "cf_clearance=abc", result.Client.Header.Get("Cookie"))
}

func TestBatch6_NewImageClientHonorsGlobalDownloadProxy(t *testing.T) {
	img := probeJPEG(t, 12, 12)
	var dlHits atomic.Int32
	dlProxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dlHits.Add(1)
		_, _ = w.Write(img)
	}))
	defer dlProxySrv.Close()

	var scraperHits atomic.Int32
	scraperProxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scraperHits.Add(1)
		_, _ = w.Write(img)
	}))
	defer scraperProxySrv.Close()

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(img)
	}))
	defer target.Close()

	global := &models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "scraper",
		Profiles: map[string]models.ProxyProfile{
			"scraper":  {URL: scraperProxySrv.URL},
			"download": {URL: dlProxySrv.URL},
		},
	}
	globalDownload := &models.ProxyConfig{Enabled: true, Profile: "download"}

	client := NewImageClient(&models.ScraperSettings{
		Proxy:         &models.ProxyConfig{Enabled: true, Profile: "scraper"},
		DownloadProxy: &models.ProxyConfig{Enabled: false},
	}, global, globalDownload)

	w, h, status, err := ProbeImageSize(context.Background(), client, target.URL+"/x.jpg")
	require.NoError(t, err)
	assert.Equal(t, 12, w)
	assert.Equal(t, 12, h)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, int32(1), dlHits.Load())
	assert.Zero(t, scraperHits.Load())
}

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

func TestRestyNoProxyRequestsStayDirectAndHonorCancellation(t *testing.T) {
	var directRequests, proxyRequests atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directRequests.Add(1)
		_, _ = w.Write([]byte("direct response"))
	}))
	defer target.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyRequests.Add(1)
		http.Error(w, "unexpected proxy request", http.StatusBadGateway)
	}))
	defer proxy.Close()
	proxyURL, err := url.Parse(proxy.URL)
	require.NoError(t, err)
	original := http.DefaultTransport
	baseline := original.(*http.Transport).Clone()
	baseline.Proxy = http.ProxyURL(proxyURL)
	http.DefaultTransport = baseline
	t.Cleanup(func() { http.DefaultTransport = original; baseline.CloseIdleConnections() })
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("ALL_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
	client := NewRestyClientNoProxy(5*time.Second, 0)
	defer client.GetClient().CloseIdleConnections()
	response, err := client.R().Get(target.URL)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode())
	require.Equal(t, "direct response", response.String())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = client.R().SetContext(ctx).Get(target.URL)
	require.True(t, errors.Is(err, context.Canceled), "got %v", err)
	require.EqualValues(t, 1, directRequests.Load())
	require.Zero(t, proxyRequests.Load())
	require.NotNil(t, baseline.Proxy)
}

type errReader struct {
	err error
}

func (e *errReader) Read(p []byte) (int, error) {
	return 0, e.err
}

type errCloser struct {
	closed bool
	err    error
}

func (e *errCloser) Close() error {
	e.closed = true
	return e.err
}

type readCloser struct {
	reader io.Reader
	closer *errCloser
}

func (rc *readCloser) Read(p []byte) (int, error) {
	return rc.reader.Read(p)
}

func (rc *readCloser) Close() error {
	return rc.closer.Close()
}

func TestDrainAndClose(t *testing.T) {
	testCases := []struct {
		name     string
		body     io.ReadCloser
		wantErr  bool
		errMatch string
	}{
		{
			name:    "nil body returns nil",
			body:    nil,
			wantErr: false,
		},
		{
			name:    "successful drain and close",
			body:    io.NopCloser(strings.NewReader("hello")),
			wantErr: false,
		},
		{
			name: "drain failure still attempts close",
			body: &readCloser{
				reader: &errReader{err: errors.New("drain error")},
				closer: &errCloser{err: nil},
			},
			wantErr:  true,
			errMatch: "drain error",
		},
		{
			name: "close failure takes precedence over drain error",
			body: &readCloser{
				reader: &errReader{err: errors.New("drain error")},
				closer: &errCloser{err: errors.New("close error")},
			},
			wantErr:  true,
			errMatch: "close error",
		},
		{
			name: "close error returned when drain succeeds",
			body: &readCloser{
				reader: strings.NewReader("data"),
				closer: &errCloser{err: errors.New("close error")},
			},
			wantErr:  true,
			errMatch: "close error",
		},
		{
			name:    "partial drain body larger than 1MB limit",
			body:    io.NopCloser(io.LimitReader(strings.NewReader(""), 2*1024*1024)),
			wantErr: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := DrainAndClose(tc.body)
			if tc.wantErr {
				if err == nil {
					t.Errorf("DrainAndClose() expected error containing %q, got nil", tc.errMatch)
				} else if tc.errMatch != "" && !strings.Contains(err.Error(), tc.errMatch) {
					t.Errorf("DrainAndClose() error = %v, want containing %q", err, tc.errMatch)
				}
			} else {
				if err != nil {
					t.Errorf("DrainAndClose() unexpected error: %v", err)
				}
			}
		})
	}
}

func TestResolveMediaReferer_JavDB(t *testing.T) {
	assert.Equal(t, "https://javdb.com/", ResolveMediaReferer("https://jdbstatic.com/image.jpg", ""))
}

func TestResolveMediaReferer_JavBus(t *testing.T) {
	assert.Equal(t, "https://www.javbus.com/", ResolveMediaReferer("https://pics.javbus.com/img.jpg", ""))
}

func TestResolveMediaReferer_DMM(t *testing.T) {
	assert.Equal(t, "https://www.dmm.co.jp/", ResolveMediaReferer("https://pics.dmm.co.jp/img.jpg", ""))
}

func TestResolveMediaReferer_Caribbeancom(t *testing.T) {
	assert.Equal(t, "https://www.caribbeancom.com/", ResolveMediaReferer("https://www.caribbeancom.com/img.jpg", ""))
}

func TestResolveMediaReferer_AVEntertainments(t *testing.T) {
	assert.Equal(t, "https://www.aventertainments.com/", ResolveMediaReferer("https://www.aventertainments.com/img.jpg", ""))
}

func TestResolveMediaReferer_LibreDMM(t *testing.T) {
	assert.Equal(t, "https://www.libredmm.com/", ResolveMediaReferer("https://www.libredmm.com/img.jpg", ""))
}

func TestResolveMediaReferer_ConfiguredFallback(t *testing.T) {
	assert.Equal(t, "https://custom.referer/", ResolveMediaReferer("https://unknown.host/img.jpg", "https://custom.referer/"))
}

func TestResolveMediaReferer_OriginFallback(t *testing.T) {
	assert.Equal(t, "https://example.com/", ResolveMediaReferer("https://example.com/path/img.jpg", ""))
}

func TestResolveMediaReferer_InvalidURL(t *testing.T) {
	assert.Equal(t, "https://fallback/", ResolveMediaReferer("://invalid", "https://fallback/"))
}

func TestResolveMediaReferer_NoSchemeNoReferer(t *testing.T) {
	assert.Equal(t, "", ResolveMediaReferer("notaurl", ""))
}

func TestRestyWithFlareSolverrRejectsMalformedProxyBeforeIO(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	for _, enabled := range []bool{false, true} {
		name := "disabled"
		if enabled {
			name = "enabled"
		}
		t.Run(name, func(t *testing.T) {
			result, err := NewRestyClientWithFlareSolverr(
				&models.ProxyProfile{URL: "http://[::1"},
				models.FlareSolverrConfig{Enabled: enabled, URL: server.URL},
				time.Second, 0,
			)
			var parseErr *url.Error
			if result != nil || !errors.As(err, &parseErr) || !strings.Contains(err.Error(), "invalid proxy URL") {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if requests.Load() != 0 {
				t.Fatalf("invalid proxy construction made %d FlareSolverr requests", requests.Load())
			}
		})
	}
}

// --- NewTransport: SOCKS5 with auth (lines 80-91) ---
// The fallback DialContext path (lines 80-82) is unreachable in practice
// because proxy.SOCKS5 always returns a ContextDialer. We test the main path.

// NewRestyClientNoProxy installs an explicit direct transport.

// --- FlareSolverr: ResolveURL with session failure then one-off fallback (lines 256-259) ---

// --- FlareSolverr: resolveURLRequest non-200 status (lines 329-331) ---

// --- FlareSolverr: resolveURLRequest status != "ok" (lines 333-335) ---

// --- FlareSolverr: CreateSession non-ok response (lines 370-372) ---

func TestMiss_FlareSolverr_CreateSession_StatusNotOk(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"error","message":"session creation failed"}`))
	}))
	defer server.Close()

	fs, err := newFlareSolverr(&models.FlareSolverrConfig{
		URL:        server.URL,
		Timeout:    30,
		MaxRetries: 3,
	})
	require.NoError(t, err)

	_, err = fs.createSession(context.Background())
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "session creation failed")
}

// --- NewRestyClientWithFlareSolverr: enabled with proxy (line 450-452) ---

// --- FlareSolverr: resetPersistentSessionLocked with empty sessionID (lines 289-291) ---

func TestMiss_FlareSolverr_ResetPersistentSession_EmptySessionID(t *testing.T) {
	fs := &FlareSolverr{}
	// Should be a no-op with empty sessionID
	fs.resetPersistentSession("")
	assert.Equal(t, "", fs.persistentSessionID)
}

// --- FlareSolverr: ResolveURLWithSession caches cookies (lines 307-310) ---

type plainDialer struct {
	called bool
	err    error
}

func (d *plainDialer) Dial(string, string) (net.Conn, error) {
	d.called = true
	return nil, d.err
}

func TestMiss_NewTransport_SOCKS5DialerErrorAndFallback(t *testing.T) {
	orig := socks5Dialer
	t.Cleanup(func() { socks5Dialer = orig })

	socks5Dialer = func(string, string, *proxy.Auth, proxy.Dialer) (proxy.Dialer, error) {
		return nil, errors.New("synthetic socks5 error")
	}
	transport, err := NewTransport(&models.ProxyProfile{URL: "socks5://localhost:1080"})
	require.Nil(t, transport)
	require.ErrorContains(t, err, "failed to create SOCKS5 dialer")

	stub := &plainDialer{err: errors.New("synthetic dial error")}
	socks5Dialer = func(string, string, *proxy.Auth, proxy.Dialer) (proxy.Dialer, error) {
		return stub, nil
	}
	transport, err = NewTransport(&models.ProxyProfile{URL: "socks5://localhost:1080"})
	require.NoError(t, err)
	require.NotNil(t, transport)
	require.NotNil(t, transport.DialContext)
	_, dialErr := transport.DialContext(context.Background(), "tcp", "example.com:80")
	require.ErrorIs(t, dialErr, stub.err)
	require.True(t, stub.called)
}

func TestNumericPresenceInitPreservesOptInExclusions(t *testing.T) {
	var settings models.ScraperSettings
	require.NoError(t, json.Unmarshal([]byte(`{"retry_count":0,"cookies":{"session":"not-automatic"},"use_flaresolverr":true}`), &settings))
	result := InitScraperClient(&settings, nil, models.FlareSolverrConfig{Enabled: true, URL: "http://127.0.0.1:8191"})
	require.Zero(t, result.Client.RetryCount)
	require.Empty(t, result.Client.Header.Get("Cookie"))
	require.Nil(t, result.FlareSolverr)
	opted := InitScraperClient(&settings, nil, models.FlareSolverrConfig{}, WithCookies(map[string]string{"session": "explicit"}))
	require.Equal(t, "session=explicit", opted.Client.Header.Get("Cookie"))
	require.Equal(t, "not-automatic", settings.Cookies["session"])
	require.True(t, settings.UseFlareSolverr)
}

type recoveryRoundTripper func(*http.Request) (*http.Response, error)

func (f recoveryRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func malformedRecoveryProxy() *models.ProxyConfig {
	return &models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "malformed",
		Profiles: map[string]models.ProxyProfile{
			"malformed": {URL: "http://proxy.invalid/%zz"},
		},
	}
}

func TestNewSSRFSafeTransport_Socks5hUsesSOCKS5DialerAndPinsTarget(t *testing.T) {
	tr, err := NewSSRFSafeTransport(&models.ProxyProfile{URL: "socks5h://127.0.0.1:1080"}, nil, 2*time.Second)
	require.NoError(t, err)
	assert.Nil(t, tr.Proxy, "socks5h must use SOCKS5 dialer instead of falling through to http.ProxyURL")

	req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:8080/internal", nil)
	require.NoError(t, err)
	_, err = tr.RoundTrip(req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "SSRF blocked")
}

func TestKeepRedirectResponse(t *testing.T) {
	followed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/target" {
			followed = true
			return
		}
		http.Redirect(w, r, "/target", http.StatusFound)
	}))
	defer srv.Close()

	resp, err := resty.New().SetRedirectPolicy(KeepRedirectResponse).R().Head(srv.URL + "/missing.jpg")

	require.NoError(t, err, "a redirect is an answer, not a failure")
	assert.Equal(t, http.StatusFound, resp.StatusCode())
	assert.False(t, followed)
}

const retryTestTimeout = 200 * time.Millisecond

func TestRestyClients_TimedOutRequestIsNotRetried(t *testing.T) {
	newClients := map[string]func(t *testing.T) *resty.Client{
		"NewRestyClient": func(t *testing.T) *resty.Client {
			client, err := NewRestyClient(nil, retryTestTimeout, 3)
			require.NoError(t, err)
			return client
		},
		"NewRestyClientNoProxy": func(t *testing.T) *resty.Client {
			return NewRestyClientNoProxy(retryTestTimeout, 3)
		},
	}

	for name, newClient := range newClients {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				<-r.Context().Done()
			}))
			defer server.Close()

			start := time.Now()
			_, err := newClient(t).R().Get(server.URL)
			elapsed := time.Since(start)

			require.Error(t, err)
			var netErr net.Error
			require.True(t, errors.As(err, &netErr) && netErr.Timeout(), "want a timeout error, got %v", err)
			assert.Equal(t, int32(1), requests.Load(), "a timed-out request must not be retried")
			assert.Less(t, elapsed, 2*retryTestTimeout, "a timed-out request must fail at its timeout")
		})
	}
}

func TestRestyClient_RetriesConnectionDroppedBeforeResponse(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	client, err := NewRestyClient(nil, 5*time.Second, 3)
	require.NoError(t, err)

	resp, err := client.R().Get(server.URL)

	require.NoError(t, err)
	assert.Equal(t, "ok", resp.String())
	assert.Equal(t, 2, resp.Request.Attempt)
	assert.Equal(t, int32(2), requests.Load())
}

func TestRestyClient_UnparseableResultIsNotRetried(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{not json"))
	}))
	defer server.Close()

	var result struct{ Status string }
	_, err := NewRestyClientNoProxy(5*time.Second, 3).R().SetResult(&result).Post(server.URL)

	require.Error(t, err)
	assert.Equal(t, int32(1), requests.Load())
}

func TestBuildScraperClient_BasicConfig(t *testing.T) {
	cfg := &models.ScraperSettings{
		Enabled:    true,
		Timeout:    30,
		RetryCount: 3,
	}

	res, err := BuildScraperClient(cfg, nil, models.FlareSolverrConfig{})
	assert.NoError(t, err)
	assert.NotNil(t, res)
	assert.NotNil(t, res.Client)
}

func TestSanitizeProxyURL_NoCredentialsUncovered(t *testing.T) {
	result := SanitizeProxyURL("http://proxy.example.com:8080")
	assert.Equal(t, "http://proxy.example.com:8080", result)
}

func TestSanitizeProxyURL_EmptyStringUncovered(t *testing.T) {
	result := SanitizeProxyURL("")
	assert.Equal(t, "", result)
}

func TestSanitizeProxyURL_WhitespaceOnlyUncovered(t *testing.T) {
	result := SanitizeProxyURL("  ")
	assert.Equal(t, "", result)
}

func TestBuildFlareSolverrRequestProxy_CredentialsInURLUncovered(t *testing.T) {
	result := buildFlareSolverrRequestProxy(&models.ProxyProfile{
		URL: "http://user:pass@proxy.example.com:8080",
	})
	require.NotNil(t, result)
	assert.Equal(t, "http://proxy.example.com:8080", result.URL)
	assert.Equal(t, "user", result.Username)
	assert.Equal(t, "pass", result.Password)
}

func TestBuildScraperClient_FlareSolverrFallback(t *testing.T) {
	fsCfg := models.FlareSolverrConfig{
		Enabled:    true,
		URL:        "",
		Timeout:    30,
		MaxRetries: 3,
	}
	res, err := BuildScraperClient(&models.ScraperSettings{UseFlareSolverr: true}, nil, fsCfg, WithFlareSolverr())
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Nil(t, res.FlareSolverr)
}
