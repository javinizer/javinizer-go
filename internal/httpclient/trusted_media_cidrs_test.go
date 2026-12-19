package httpclient

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
)

type stubMediaResolver struct {
	domains map[string]bool
}

func (r stubMediaResolver) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	if r.domains[normalizeMediaHost(host)] {
		return nil, nil, true
	}
	return nil, nil, false
}

func TestTrustedMediaCIDRs(t *testing.T) {
	t.Run("logs and ignores invalid entries", func(t *testing.T) {
		t.Setenv(ssrf.TrustedMediaCIDRsEnv, "not-a-cidr, 127.0.0.1/32")
		cidrs := mediaTrustedCIDRs()
		require.Len(t, cidrs, 1)
		assert.Equal(t, "127.0.0.1/32", cidrs[0].String())
	})

	t.Run("allows loopback only for claimed public scraper hosts", func(t *testing.T) {
		t.Setenv(ssrf.TrustedMediaCIDRsEnv, "127.0.0.1/32")
		resolvers := []models.DownloadProxyResolver{
			stubMediaResolver{domains: map[string]bool{"img.example.test": true}},
		}
		assert.False(t, hostClaimedByScraper("localhost", resolvers))
		assert.False(t, hostClaimedByScraper("127.0.0.1", resolvers))
		assert.False(t, hostClaimedByScraper("other.example.test", resolvers))
		assert.True(t, hostClaimedByScraper("img.example.test", resolvers))

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
		require.NoError(t, err)

		origResolver := net.DefaultResolver
		net.DefaultResolver = &net.Resolver{
			PreferGo: true,
			Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "udp", "127.0.0.1:1")
			},
		}
		net.DefaultResolver = origResolver

		assert.Error(t, CheckMediaURL("http://127.0.0.1:"+port+"/a.jpg", models.ProxyConfig{}, models.ProxyConfig{}, resolvers))

		_ = CheckMediaURL("http://img.example.test/a.jpg", models.ProxyConfig{}, models.ProxyConfig{}, resolvers)
	})

	t.Run("directTrustedLocked caches transport per roundTripper", func(t *testing.T) {
		t.Setenv(ssrf.TrustedMediaCIDRsEnv, "10.0.3.0/24")
		client := NewAdaptiveMediaProxyHTTPClient(
			models.ProxyConfig{},
			models.ProxyConfig{},
			[]models.DownloadProxyResolver{stubMediaResolver{domains: map[string]bool{"awsimgsrc.dmm.co.jp": true}}},
			0,
			0,
		)
		rt, ok := client.Transport.(*adaptiveMediaProxyRoundTripper)
		require.True(t, ok)
		tr1 := rt.directTrustedLocked()
		tr2 := rt.directTrustedLocked()
		assert.Same(t, tr1, tr2)

		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://awsimgsrc.dmm.co.jp/a.jpg", nil)
		require.NoError(t, err)
		rt.directTrusted = roundTripperFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		})
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
	})
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
