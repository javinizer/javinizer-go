package ssrffixture

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBridgeOnlyDialsRegisteredLocalFixtures(t *testing.T) {
	orig := http.DefaultTransport
	defer func() { http.DefaultTransport = orig }()
	marker := errors.New("local dial probe")
	var dials []string
	base := &http.Transport{DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
		dials = append(dials, addr)
		return nil, marker
	}}
	http.DefaultTransport = base
	t.Run("nested", func(t *testing.T) {
		first, second := NewServer(t, http.NotFoundHandler()), NewServer(t, http.NotFoundHandler())
		tr := http.DefaultTransport.(*http.Transport)
		for _, local := range []string{first.Listener.Addr().String(), second.Listener.Addr().String()} {
			_, port, err := net.SplitHostPort(local)
			require.NoError(t, err)
			_, err = tr.DialContext(t.Context(), "tcp", net.JoinHostPort("8.8.8.8", port))
			require.ErrorIs(t, err, marker)
			require.Equal(t, local, dials[len(dials)-1])
		}
		_, err := tr.DialContext(t.Context(), "tcp", "8.8.8.8:0")
		require.Error(t, err)
		require.Len(t, dials, 2)
	})
	require.Same(t, base, http.DefaultTransport)
}
