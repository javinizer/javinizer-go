package httpclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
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

type recoveryRoundTripper func(*http.Request) (*http.Response, error)

func (f recoveryRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func stubLookupIP(t *testing.T, fallback string, overrides map[string]string) {
	t.Helper()
	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		if v, ok := overrides[host]; ok {
			return []net.IP{net.ParseIP(v)}, nil
		}
		return []net.IP{net.ParseIP(fallback)}, nil
	}))
}

func malformedRecoveryProxy() *models.ProxyConfig {
	return &models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "malformed",
		Profiles:       map[string]models.ProxyProfile{"malformed": {URL: "http://proxy.invalid/%zz"}},
	}
}

func TestNewHTTPClientAndSanitizeProxyURL(t *testing.T) {
	client, err := NewHTTPClient(nil, 30*time.Second)
	require.NoError(t, err)
	assert.Equal(t, 30*time.Second, client.Timeout)

	_, err = NewHTTPClient(&models.ProxyProfile{URL: "://invalid"}, 30*time.Second)
	assert.Error(t, err)

	for _, tc := range []struct{ in, want string }{
		{"http://user:pass@proxy.example.com:8080", "http://%5BREDACTED%5D@proxy.example.com:8080"},
		{"socks5://admin:secret@localhost:1080", "socks5://%5BREDACTED%5D@localhost:1080"},
		{"http://proxy.example.com:8080", "http://proxy.example.com:8080"},
		{"proxy.example.com:8080", "http://proxy.example.com:8080"},
		{"://invalid", "://invalid"},
		{"", ""},
		{"  ", ""},
	} {
		assert.Equal(t, tc.want, SanitizeProxyURL(tc.in), tc.in)
	}
}

type plainDialer struct {
	called bool
	err    error
}

func (d *plainDialer) Dial(string, string) (net.Conn, error) {
	d.called = true
	return nil, d.err
}

func TestNewTransport_SOCKS5(t *testing.T) {
	origDialer := socks5Dialer
	t.Cleanup(func() { socks5Dialer = origDialer })

	for _, tc := range []struct {
		name     string
		profile  *models.ProxyProfile
		wantAuth bool
		user     string
		pass     string
	}{
		{"embedded user+pass", &models.ProxyProfile{URL: "socks5://alice:s3cr3t@proxy.example.com:1080"}, true, "alice", "s3cr3t"},
		{"embedded user only", &models.ProxyProfile{URL: "socks5://alice@proxy.example.com:1080"}, true, "alice", ""},
		{"explicit overrides embedded", &models.ProxyProfile{URL: "socks5://embedded:old@proxy.example.com:1080", Username: "explicit", Password: "new"}, true, "explicit", "new"},
		{"no credentials", &models.ProxyProfile{URL: "socks5://proxy.example.com:1080"}, false, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotAuth *proxy.Auth
			var gotAddr string
			socks5Dialer = func(_, addr string, auth *proxy.Auth, _ proxy.Dialer) (proxy.Dialer, error) {
				gotAddr, gotAuth = addr, auth
				return proxy.Direct, nil
			}
			tr, err := NewTransport(tc.profile)
			require.NoError(t, err)
			require.NotNil(t, tr)
			assert.Equal(t, "proxy.example.com:1080", gotAddr)
			if tc.wantAuth {
				require.NotNil(t, gotAuth)
				assert.Equal(t, tc.user, gotAuth.User)
				assert.Equal(t, tc.pass, gotAuth.Password)
			} else {
				assert.Nil(t, gotAuth)
			}
		})
	}

	socks5Dialer = func(string, string, *proxy.Auth, proxy.Dialer) (proxy.Dialer, error) {
		return nil, errors.New("synthetic socks5 error")
	}
	tr, err := NewTransport(&models.ProxyProfile{URL: "socks5://localhost:1080"})
	require.Nil(t, tr)
	require.ErrorContains(t, err, "failed to create SOCKS5 dialer")

	stub := &plainDialer{err: errors.New("synthetic dial error")}
	socks5Dialer = func(string, string, *proxy.Auth, proxy.Dialer) (proxy.Dialer, error) { return stub, nil }
	tr, err = NewTransport(&models.ProxyProfile{URL: "socks5://localhost:1080"})
	require.NoError(t, err)
	_, dialErr := tr.DialContext(context.Background(), "tcp", "example.com:80")
	require.ErrorIs(t, dialErr, stub.err)
	assert.True(t, stub.called)
}

func TestNewSSRFSafeTransport(t *testing.T) {
	tr, err := NewSSRFSafeTransport(&models.ProxyProfile{URL: "://bad"}, nil, 5*time.Second)
	require.Error(t, err)
	assert.Nil(t, tr)

	t.Run("SOCKS5 proxy SSRF checked against allowedProxyCIDRs", func(t *testing.T) {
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
		stubLookupIP(t, "93.184.216.34", nil)

		profile := &models.ProxyProfile{URL: "socks5://" + ln.Addr().String()}
		blockedTr, err := NewSSRFSafeTransport(profile, nil, 5*time.Second)
		require.NoError(t, err)
		_, err = blockedTr.DialContext(context.Background(), "tcp", "example.com:80")
		require.ErrorContains(t, err, "SSRF blocked")
		assert.Zero(t, accepted.Load())

		_, loopNet, err := net.ParseCIDR("127.0.0.1/32")
		require.NoError(t, err)
		allowedTr, err := NewSSRFSafeTransport(profile, []*net.IPNet{loopNet}, 5*time.Second)
		require.NoError(t, err)
		_, err = allowedTr.DialContext(context.Background(), "tcp", "127.0.0.1:8080")
		require.ErrorContains(t, err, "SSRF blocked")
		assert.Zero(t, accepted.Load())

		_, err = allowedTr.DialContext(context.Background(), "tcp", "example.com:80")
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "SSRF blocked")
		assert.GreaterOrEqual(t, accepted.Load(), int32(1))
	})

	t.Run("HTTP proxy and socks5h", func(t *testing.T) {
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
		defer proxySrv.Close()
		_, loopNet, err := net.ParseCIDR("127.0.0.1/32")
		require.NoError(t, err)
		tr, err := NewSSRFSafeTransport(&models.ProxyProfile{URL: proxySrv.URL}, []*net.IPNet{loopNet}, 5*time.Second)
		require.NoError(t, err)
		require.NotNil(t, tr.Proxy)

		s5h, err := NewSSRFSafeTransport(&models.ProxyProfile{URL: "socks5h://127.0.0.1:1080"}, nil, 2*time.Second)
		require.NoError(t, err)
		assert.Nil(t, s5h.Proxy)
		req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:8080/internal", nil)
		require.NoError(t, err)
		_, err = s5h.RoundTrip(req)
		require.ErrorContains(t, err, "SSRF blocked")
	})
}

func TestBuildAndInitScraperClient(t *testing.T) {
	res, err := BuildScraperClient(nil, nil, models.FlareSolverrConfig{})
	require.NoError(t, err)
	assert.Equal(t, DefaultRetryCount, res.Client.RetryCount)
	assert.Equal(t, DefaultTimeout, res.Client.GetClient().Timeout)
	assert.Nil(t, res.FlareSolverr)
	assert.False(t, res.ProxyEnabled)

	res, err = BuildScraperClient(&models.ScraperSettings{Enabled: true, Timeout: 30, RetryCount: 3}, nil, models.FlareSolverrConfig{})
	require.NoError(t, err)
	assert.NotNil(t, res.Client)

	globalProxy := &models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "default",
		Profiles:       map[string]models.ProxyProfile{"default": {URL: "http://proxy.example.com:8080"}},
	}
	fsEnabled := models.FlareSolverrConfig{Enabled: true, URL: "http://localhost:8191/v1", Timeout: 30, MaxRetries: 3}

	for _, tc := range []struct {
		name        string
		settings    *models.ScraperSettings
		global      *models.ProxyConfig
		fsCfg       models.FlareSolverrConfig
		opts        []ScraperOption
		wantFS      bool
		wantProxy   bool
		wantFSProxy string
	}{
		{"disabled fs", &models.ScraperSettings{UseFlareSolverr: true}, nil, models.FlareSolverrConfig{}, []ScraperOption{WithFlareSolverr()}, false, false, ""},
		{"enabled without opt-in", &models.ScraperSettings{UseFlareSolverr: true}, nil, fsEnabled, nil, false, false, ""},
		{"enabled with opt-in", &models.ScraperSettings{UseFlareSolverr: true}, nil, fsEnabled, []ScraperOption{WithFlareSolverr()}, true, false, ""},
		{"direct proxy no leak", &models.ScraperSettings{UseFlareSolverr: true, Proxy: &models.ProxyConfig{Enabled: false}}, globalProxy, fsEnabled, []ScraperOption{WithFlareSolverr()}, true, false, ""},
		{"inherit proxy", &models.ScraperSettings{UseFlareSolverr: true}, globalProxy, fsEnabled, []ScraperOption{WithFlareSolverr()}, true, true, "http://proxy.example.com:8080"},
		{"empty fs URL fallback", &models.ScraperSettings{UseFlareSolverr: true}, nil, models.FlareSolverrConfig{Enabled: true, Timeout: 30}, []ScraperOption{WithFlareSolverr()}, false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := BuildScraperClient(tc.settings, tc.global, tc.fsCfg, tc.opts...)
			require.NoError(t, err)
			assert.Equal(t, tc.wantFS, r.FlareSolverr != nil)
			assert.Equal(t, tc.wantProxy, r.ProxyEnabled)
			if tc.wantFSProxy != "" {
				require.NotNil(t, r.FlareSolverr.requestProxy)
				assert.Equal(t, tc.wantFSProxy, r.FlareSolverr.requestProxy.URL)
			} else if r.FlareSolverr != nil {
				assert.Nil(t, r.FlareSolverr.requestProxy)
			}
		})
	}

	fb1 := InitScraperClient(&models.ScraperSettings{Enabled: true}, malformedRecoveryProxy(), models.FlareSolverrConfig{},
		WithHeaders(map[string]string{"User-Agent": "TestUA/1.0", "Cookie": "age_check_done=1"}),
		WithCookies(map[string]string{"session": "tok123"}),
	)
	assert.False(t, fb1.ProxyEnabled)
	assert.Equal(t, "TestUA/1.0", fb1.Client.Header.Get("User-Agent"))
	assert.Equal(t, "age_check_done=1; session=tok123", fb1.Client.Header.Get("Cookie"))

	fb2 := InitScraperClient(nil, malformedRecoveryProxy(), models.FlareSolverrConfig{}, WithCookies(map[string]string{"cf_clearance": "abc"}))
	assert.Equal(t, "cf_clearance=abc", fb2.Client.Header.Get("Cookie"))

	var settings models.ScraperSettings
	require.NoError(t, json.Unmarshal([]byte(`{"retry_count":0,"cookies":{"session":"not-automatic"},"use_flaresolverr":true}`), &settings))
	r0 := InitScraperClient(&settings, nil, models.FlareSolverrConfig{Enabled: true, URL: "http://127.0.0.1:8191"})
	assert.Zero(t, r0.Client.RetryCount)
	assert.Empty(t, r0.Client.Header.Get("Cookie"))
	assert.Nil(t, r0.FlareSolverr)
	r1 := InitScraperClient(&settings, nil, models.FlareSolverrConfig{}, WithCookies(map[string]string{"session": "explicit"}))
	assert.Equal(t, "session=explicit", r1.Client.Header.Get("Cookie"))

	rDisabled, err := NewRestyClientWithFlareSolverr(&models.ProxyProfile{}, models.FlareSolverrConfig{Enabled: false, URL: "http://localhost:8191/v1"}, 30*time.Second, 3)
	require.NoError(t, err)
	assert.NotNil(t, rDisabled.Client)
	assert.Nil(t, rDisabled.FlareSolverr)

	var reqs atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reqs.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	for _, enabled := range []bool{false, true} {
		out, err := NewRestyClientWithFlareSolverr(&models.ProxyProfile{URL: "http://[::1"}, models.FlareSolverrConfig{Enabled: enabled, URL: srv.URL}, time.Second, 0)
		var parseErr *url.Error
		require.Nil(t, out)
		require.ErrorAs(t, err, &parseErr)
		require.ErrorContains(t, err, "invalid proxy URL")
		assert.Zero(t, reqs.Load())
	}
}

func TestHeadersCookiesAndReferer(t *testing.T) {
	assert.Contains(t, StandardHTMLHeaders(), "Accept")
	assert.Equal(t, "application/json, text/plain, */*", JSONAPIHeaders()["Accept"])
	assert.Equal(t, "https://example.com/page", RefererHeader("https://example.com/page")["Referer"])
	assert.Contains(t, DMMHeaders()["Cookie"], "age_check_done=1")
	assert.Equal(t, "application/json, text/plain, */*", R18DevHeaders()["Accept"])
	assert.NotEmpty(t, UserAgentHeader("")["User-Agent"])
	assert.Equal(t, "CustomAgent/1.0", UserAgentHeader("CustomAgent/1.0")["User-Agent"])
	combined := CombineHeaders(StandardHTMLHeaders(), RefererHeader("https://example.com"), map[string]string{"X-Custom": "v"})
	assert.Equal(t, "v", combined["X-Custom"])
	assert.Contains(t, combined, "Referer")

	for _, tc := range []struct {
		name string
		want bool
	}{{"", false}, {"session_id", true}, {"my-cookie!", true}, {"my cookie", false}, {"my;cookie", false}, {"クッキー", false}} {
		assert.Equal(t, tc.want, isValidCookieName(tc.name), tc.name)
	}
	for _, tc := range []struct{ in, want string }{
		{"abc123", "abc123"}, {"a;b;c", "abc"}, {`a"b"c`, "abc"}, {`a\b\c`, "abc"},
		{"a\nb\nc", "abc"}, {"a\rb\rc", "abc"}, {"a\x00b\x01c", "abc"},
	} {
		assert.Equal(t, tc.want, sanitizeCookieValue(tc.in), tc.in)
	}
	assert.Equal(t, "", buildCookieHeader(map[string]string{}))
	hdr := buildCookieHeader(map[string]string{"valid": "yes", "lang": "en", "inva lid": "no"})
	assert.Contains(t, hdr, "valid=yes")
	assert.NotContains(t, hdr, "inva lid")

	for _, tc := range []struct{ url, fallback, want string }{
		{"https://jdbstatic.com/image.jpg", "", "https://javdb.com/"},
		{"https://pics.javbus.com/img.jpg", "", "https://www.javbus.com/"},
		{"https://pics.dmm.co.jp/img.jpg", "", "https://www.dmm.co.jp/"},
		{"https://www.caribbeancom.com/img.jpg", "", "https://www.caribbeancom.com/"},
		{"https://www.aventertainments.com/img.jpg", "", "https://www.aventertainments.com/"},
		{"https://www.libredmm.com/img.jpg", "", "https://www.libredmm.com/"},
		{"https://unknown.host/img.jpg", "https://custom.referer/", "https://custom.referer/"},
		{"https://example.com/path/img.jpg", "", "https://example.com/"},
		{"://invalid", "https://fallback/", "https://fallback/"},
		{"notaurl", "", ""},
	} {
		assert.Equal(t, tc.want, ResolveMediaReferer(tc.url, tc.fallback), tc.url)
	}
}

func TestRestyClientBehavior(t *testing.T) {
	t.Run("NoProxy stays direct and honors cancellation", func(t *testing.T) {
		var directHits, proxyHits atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			directHits.Add(1)
			_, _ = w.Write([]byte("direct"))
		}))
		defer target.Close()
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			proxyHits.Add(1)
			http.Error(w, "unexpected", http.StatusBadGateway)
		}))
		defer proxySrv.Close()
		proxyURL, err := url.Parse(proxySrv.URL)
		require.NoError(t, err)
		orig := http.DefaultTransport
		baseline := orig.(*http.Transport).Clone()
		baseline.Proxy = http.ProxyURL(proxyURL)
		http.DefaultTransport = baseline
		t.Cleanup(func() { http.DefaultTransport = orig; baseline.CloseIdleConnections() })
		t.Setenv("HTTP_PROXY", proxySrv.URL)
		t.Setenv("HTTPS_PROXY", proxySrv.URL)
		t.Setenv("ALL_PROXY", proxySrv.URL)
		t.Setenv("NO_PROXY", "")

		client := NewRestyClientNoProxy(5*time.Second, 0)
		defer client.GetClient().CloseIdleConnections()
		resp, err := client.R().Get(target.URL)
		require.NoError(t, err)
		assert.Equal(t, "direct", resp.String())
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = client.R().SetContext(ctx).Get(target.URL)
		assert.ErrorIs(t, err, context.Canceled)
		assert.EqualValues(t, 1, directHits.Load())
		assert.Zero(t, proxyHits.Load())
	})

	t.Run("KeepRedirectResponse", func(t *testing.T) {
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
		require.NoError(t, err)
		assert.Equal(t, http.StatusFound, resp.StatusCode())
		assert.False(t, followed)
	})

	t.Run("timed out request is not retried", func(t *testing.T) {
		const timeout = 150 * time.Millisecond
		for _, tc := range []struct {
			name string
			mk   func(*testing.T) *resty.Client
		}{
			{"NewRestyClient", func(t *testing.T) *resty.Client {
				c, err := NewRestyClient(nil, timeout, 3)
				require.NoError(t, err)
				return c
			}},
			{"NewRestyClientNoProxy", func(*testing.T) *resty.Client { return NewRestyClientNoProxy(timeout, 3) }},
		} {
			var reqs atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				reqs.Add(1)
				<-r.Context().Done()
			}))
			start := time.Now()
			_, err := tc.mk(t).R().Get(srv.URL)
			srv.Close()
			var netErr net.Error
			require.True(t, errors.As(err, &netErr) && netErr.Timeout(), tc.name)
			assert.Equal(t, int32(1), reqs.Load(), tc.name)
			assert.Less(t, time.Since(start), 2*timeout, tc.name)
		}
	})

	t.Run("retries dropped connection and skips unparseable result", func(t *testing.T) {
		var dropReqs atomic.Int32
		dropSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if dropReqs.Add(1) == 1 {
				if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
					_ = conn.Close()
				}
				return
			}
			_, _ = w.Write([]byte("ok"))
		}))
		defer dropSrv.Close()
		c, err := NewRestyClient(nil, 5*time.Second, 3)
		require.NoError(t, err)
		resp, err := c.R().Get(dropSrv.URL)
		require.NoError(t, err)
		assert.Equal(t, "ok", resp.String())
		assert.Equal(t, int32(2), dropReqs.Load())

		var badReqs atomic.Int32
		badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			badReqs.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{not json"))
		}))
		defer badSrv.Close()
		var parsed struct{ Status string }
		_, err = NewRestyClientNoProxy(5*time.Second, 3).R().SetResult(&parsed).Post(badSrv.URL)
		require.Error(t, err)
		assert.Equal(t, int32(1), badReqs.Load())
	})
}

type errReader struct{ err error }

func (e *errReader) Read([]byte) (int, error) { return 0, e.err }

type errCloser struct{ err error }

func (e *errCloser) Close() error { return e.err }

type readCloser struct {
	reader io.Reader
	closer *errCloser
}

func (rc *readCloser) Read(p []byte) (int, error) { return rc.reader.Read(p) }
func (rc *readCloser) Close() error               { return rc.closer.Close() }

func TestDrainAndClose(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    io.ReadCloser
		wantErr string
	}{
		{"nil", nil, ""},
		{"ok", io.NopCloser(strings.NewReader("hello")), ""},
		{"drain err", &readCloser{&errReader{errors.New("drain error")}, &errCloser{}}, "drain error"},
		{"close precedence", &readCloser{&errReader{errors.New("drain error")}, &errCloser{errors.New("close error")}}, "close error"},
		{"close err only", &readCloser{strings.NewReader("data"), &errCloser{errors.New("close error")}}, "close error"},
		{"over 1MB", io.NopCloser(io.LimitReader(strings.NewReader(""), 2*1024*1024)), ""},
	} {
		err := DrainAndClose(tc.body)
		if tc.wantErr == "" {
			assert.NoError(t, err, tc.name)
		} else {
			require.ErrorContains(t, err, tc.wantErr, tc.name)
		}
	}
}
