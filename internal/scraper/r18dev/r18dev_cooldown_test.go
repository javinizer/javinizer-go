package r18dev

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func TestDoRequestWithRetryCtx_SharedCooldownBlocksConcurrentWorkers(t *testing.T) {
	var hits atomic.Int32
	first429 := make(chan struct{})
	var firstOnce sync.Once

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			firstOnce.Do(func() { close(first429) })
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"dvd_id":"TEST-001"}`))
	}))
	defer server.Close()

	client := resty.New()
	client.SetTransport(&missRoundTripper{server: server})

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			RateLimiter: ratelimit.NewLimiter(0),
		},
		maxRetries:        2,
		respectRetryAfter: false,
		retryBackoffBase:  60 * time.Millisecond,
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		resp, err := s.doRequestWithRetryCtx(context.Background(), "https://r18.dev/worker1")
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode())
	}()

	<-first429
	time.Sleep(10 * time.Millisecond)

	t2Start := time.Now()
	resp2, err2 := s.doRequestWithRetryCtx(context.Background(), "https://r18.dev/worker2")
	worker2Elapsed := time.Since(t2Start)
	require.NoError(t, err2)
	assert.Equal(t, http.StatusOK, resp2.StatusCode())
	wg.Wait()

	assert.GreaterOrEqual(t, worker2Elapsed, 35*time.Millisecond, "concurrent worker must wait for shared 429 cooldown instead of immediately hitting r18.dev")
	assert.Equal(t, int32(3), hits.Load())
}
