package javstash

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func TestSearch_PropagatesContextCancellation(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":{"searchScene":[]}}`))
	}))
	defer srv.Close()

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Enabled:     true,
			BaseURL:     srv.URL,
			Client:      NewTestClient(srv),
			RateLimiter: ratelimit.NewLimiter(0),
		},
		apiKey: "test-key",
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := s.Search(ctx, "IPX-123")
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, int32(0), hits.Load())
}
