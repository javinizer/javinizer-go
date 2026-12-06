package httpclient

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/proxy"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
)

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
