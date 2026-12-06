package imageutil

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDiscoverScreenshotsCtx_RespectsCancelledContext(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			cloned := req.Clone(req.Context())
			cloned.URL.Scheme = "http"
			cloned.URL.Host = srv.Listener.Addr().String()
			return http.DefaultTransport.RoundTrip(cloned)
		}),
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	got := DiscoverScreenshotsCtx(ctx, "https://pics.dmm.co.jp/digital/video/abc00001/abc00001pl.jpg", client)
	assert.Empty(t, got)
	assert.Equal(t, int32(0), hits.Load())

	ctx2, cancel2 := context.WithCancel(context.Background())
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv2.Close()

	client2 := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			cloned := req.Clone(req.Context())
			cloned.URL.Scheme = "http"
			cloned.URL.Host = srv2.Listener.Addr().String()
			resp, err := http.DefaultTransport.RoundTrip(cloned)
			cancel2()
			return resp, err
		}),
	}
	got2 := DiscoverScreenshotsCtx(ctx2, "https://pics.dmm.co.jp/digital/video/abc00001/abc00001pl.jpg", client2)
	assert.Len(t, got2, 1)
	assert.Equal(t, int32(1), hits.Load())
}
