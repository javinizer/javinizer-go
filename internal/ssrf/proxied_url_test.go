package ssrf

import (
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckProxiedURL(t *testing.T) {
	dnsCalled := false
	t.Cleanup(setLookupIPForTest(func(host string) ([]net.IP, error) {
		dnsCalled = true
		return []net.IP{net.ParseIP("10.0.4.41")}, nil
	}))

	validURLs := []string{
		"https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/1fsvss00004/1fsvss00004ps.jpg",
		"http://pics.dmm.co.jp./digital/video/1fsvss00004/1fsvss00004pl.jpg",
		"https://93.184.216.34/poster.jpg",
	}
	for _, raw := range validURLs {
		t.Run("allow_"+raw, func(t *testing.T) {
			require.NoError(t, CheckProxiedURL(raw))
		})
	}
	assert.False(t, dnsCalled, "CheckProxiedURL must not perform local DNS lookups")

	blocked := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{"invalid URL", "://bad", "invalid URL"},
		{"non-http scheme", "ftp://awsimgsrc.dmm.co.jp/a.jpg", "non-http(s) scheme"},
		{"file scheme", "file:///etc/passwd", "non-http(s) scheme"},
		{"empty host", "https:///path", "empty hostname"},
		{"private ipv4", "http://10.0.4.41/a.jpg", "private/internal IP"},
		{"loopback ipv4", "http://127.0.0.1/a.jpg", "private/internal IP"},
		{"metadata ipv4", "http://169.254.169.254/latest/meta-data", "private/internal IP"},
		{"loopback ipv6", "http://[::1]/a.jpg", "private/internal IP"},
		{"zoned link-local ipv6", "http://[fe80::1%25eth0]/a.jpg", "private/internal IP"},
		{"localhost", "http://localhost/a.jpg", "local/internal hostname"},
		{"localhost trailing dot", "http://localhost./a.jpg", "local/internal hostname"},
		{"sub localhost", "http://api.localhost/a.jpg", "local/internal hostname"},
		{"dot local", "http://nas.local/a.jpg", "local/internal hostname"},
		{"dot internal", "http://metadata.google.internal/a.jpg", "local/internal hostname"},
	}
	for _, tc := range blocked {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckProxiedURL(tc.raw)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

func TestIsLocalHostname(t *testing.T) {
	assert.True(t, IsLocalHostname("localhost"))
	assert.True(t, IsLocalHostname("LOCALHOST."))
	assert.True(t, IsLocalHostname("a.localhost"))
	assert.True(t, IsLocalHostname("printer.local"))
	assert.True(t, IsLocalHostname("metadata.google.internal."))
	assert.False(t, IsLocalHostname("awsimgsrc.dmm.co.jp"))
}
