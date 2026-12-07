package httpclient

import (
	"net/http"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
