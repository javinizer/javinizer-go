package ssrf

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseCIDRs(t *testing.T) {
	cidrs, invalid := ParseCIDRs(" 192.168.1.0/24 , , 192.168.1.131 , ::1 , fd00::/8 , 10.0.0.1/99 , not-an-ip ")
	require.Len(t, cidrs, 4)
	require.Equal(t, []string{"10.0.0.1/99", "not-an-ip"}, invalid)

	assert.True(t, cidrs[0].Contains(net.ParseIP("192.168.1.42")))
	assert.False(t, cidrs[0].Contains(net.ParseIP("192.168.2.1")))
	assert.True(t, cidrs[1].Contains(net.ParseIP("192.168.1.131")))
	assert.False(t, cidrs[1].Contains(net.ParseIP("192.168.1.132")))
	assert.True(t, cidrs[2].Contains(net.ParseIP("::1")))
	assert.False(t, cidrs[2].Contains(net.ParseIP("::2")))
	assert.True(t, cidrs[3].Contains(net.ParseIP("fd12::1")))

	emptyCIDRs, emptyInvalid := ParseCIDRs("")
	assert.Empty(t, emptyCIDRs)
	assert.Empty(t, emptyInvalid)
}

func TestWrapTransportWithAllowedCIDRs(t *testing.T) {
	cidrs, invalid := ParseCIDRs("192.168.1.0/24, 172.16.0.0/12")
	require.Empty(t, invalid)
	withNil := []*net.IPNet{nil, cidrs[0], cidrs[1]}

	var dialedAddr string
	transport := &http.Transport{
		DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
			dialedAddr = addr
			c1, c2 := net.Pipe()
			_ = c2.Close()
			return c1, nil
		},
	}
	WrapTransportWithAllowedCIDRs(transport, withNil, 5*time.Second)

	withNil[1] = nil
	withNil[2] = nil

	t.Run("allows private IP inside trusted CIDR and pins dial", func(t *testing.T) {
		t.Cleanup(SetLookupIPForTest(func(host string) ([]net.IP, error) {
			assert.Equal(t, "gluetun", host)
			return []net.IP{net.ParseIP("172.18.0.5")}, nil
		}))
		dialedAddr = ""
		conn, err := transport.DialContext(context.Background(), "tcp", "gluetun:8888")
		require.NoError(t, err)
		require.NoError(t, conn.Close())
		assert.Equal(t, "172.18.0.5:8888", dialedAddr)
	})

	t.Run("blocks private IP outside trusted CIDRs", func(t *testing.T) {
		t.Cleanup(SetLookupIPForTest(func(string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("169.254.169.254")}, nil
		}))
		conn, err := transport.DialContext(context.Background(), "tcp", "metadata.local:80")
		require.Nil(t, conn)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "SSRF blocked")
	})

	t.Run("blocks mixed DNS answer containing any untrusted private IP", func(t *testing.T) {
		t.Cleanup(SetLookupIPForTest(func(string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("192.168.1.131"), net.ParseIP("127.0.0.1")}, nil
		}))
		conn, err := transport.DialContext(context.Background(), "tcp", "dual.local:8888")
		require.Nil(t, conn)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "127.0.0.1")
	})

	t.Run("works with default dial budget", func(t *testing.T) {
		t.Cleanup(SetLookupIPForTest(func(string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("192.168.1.131")}, nil
		}))
		tr := &http.Transport{
			DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
				c1, c2 := net.Pipe()
				_ = c2.Close()
				return c1, nil
			},
		}
		WrapTransportWithAllowedCIDRs(tr, cidrs)
		conn, err := tr.DialContext(context.Background(), "tcp", "192.168.1.131:8888")
		require.NoError(t, err)
		require.NoError(t, conn.Close())
	})
}
