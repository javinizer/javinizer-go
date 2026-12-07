package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/stretchr/testify/assert"
)

func TestIsSecureRequest_TrustedProxiesCIDRAndIPv6(t *testing.T) {
	testCases := []struct {
		name           string
		remoteAddr     string
		forwardedProto string
		trustedProxies []string
		want           bool
	}{
		{
			name:           "IPv4 CIDR range matches reverse proxy",
			remoteAddr:     "10.1.2.3:43210",
			forwardedProto: "https",
			trustedProxies: []string{"10.0.0.0/8"},
			want:           true,
		},
		{
			name:           "IPv4 /32 CIDR matches exact proxy",
			remoteAddr:     "127.0.0.1:43210",
			forwardedProto: "https",
			trustedProxies: []string{"127.0.0.1/32"},
			want:           true,
		},
		{
			name:           "non-canonical IPv6 matches canonical trusted proxy",
			remoteAddr:     "[0:0:0:0:0:0:0:1]:43210",
			forwardedProto: "https",
			trustedProxies: []string{"::1"},
			want:           true,
		},
		{
			name:           "IPv6 CIDR matches proxy",
			remoteAddr:     "[fd00::42]:43210",
			forwardedProto: "https",
			trustedProxies: []string{"fd00::/8"},
			want:           true,
		},
		{
			name:           "untrusted peer outside CIDR is rejected",
			remoteAddr:     "192.168.1.5:43210",
			forwardedProto: "https",
			trustedProxies: []string{"10.0.0.0/8"},
			want:           false,
		},
		{
			name:           "invalid CIDR does not match",
			remoteAddr:     "10.1.2.3:43210",
			forwardedProto: "https",
			trustedProxies: []string{"not-a-cidr/99"},
			want:           false,
		},
		{
			name:           "blank trusted proxy entries are skipped",
			remoteAddr:     "10.1.2.3:43210",
			forwardedProto: "https",
			trustedProxies: []string{"   ", "10.0.0.0/8"},
			want:           true,
		},
		{
			name:           "non-IP peer does not match CIDR",
			remoteAddr:     "unix-proxy",
			forwardedProto: "https",
			trustedProxies: []string{"10.0.0.0/8"},
			want:           false,
		},
		{
			name:           "non-IP peer matches exact trusted entry",
			remoteAddr:     "unix-proxy",
			forwardedProto: "https",
			trustedProxies: []string{"unix-proxy"},
			want:           true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/login", nil)
			req.RemoteAddr = tc.remoteAddr
			req.Header.Set("X-Forwarded-Proto", tc.forwardedProto)
			got := isSecureRequest(req, &core.SecurityNarrowConfig{TrustedProxies: tc.trustedProxies})
			assert.Equal(t, tc.want, got)
		})
	}
}
