package placeholder

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/require"
)

func TestFilterURLsPreservesDisabledAndEmptySlices(t *testing.T) {
	for _, tc := range []struct {
		name    string
		urls    []string
		enabled bool
	}{
		{name: "enabled nil", enabled: true},
		{name: "enabled empty", urls: []string{}, enabled: true},
		{name: "disabled nil"},
		{name: "disabled empty", urls: []string{}},
		{name: "disabled duplicates and invalid", urls: []string{"bad\x00url", "same", "same"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A nil client is valid here: disabled/empty input must perform no I/O.
			kept, count := FilterURLs(t.Context(), nil, tc.urls, Config{Enabled: tc.enabled})
			require.Zero(t, count)
			require.Equal(t, tc.urls, kept)
			require.Equal(t, tc.urls == nil, kept == nil)
			if len(tc.urls) > 0 {
				require.Same(t, &tc.urls[0], &kept[0], "disabled filtering returns the original slice")
			}
		})
	}
}

func TestFilterURLsMixedResultsPreserveDuplicatesOrderAndCallbacks(t *testing.T) {
	const base = "https://placeholder.invalid"
	const placeholder = "owned placeholder"
	digest := sha256.Sum256([]byte(placeholder))
	cfg := Config{Enabled: true, Threshold: 1024, Hashes: []string{hex.EncodeToString(digest[:])}}
	urls := []string{base + "/ordinary", base + "/unavailable", base + "/placeholder", base + "/ordinary", base + "/placeholder"}
	before := append([]string(nil), urls...)
	beforeHashes := append([]string(nil), cfg.Hashes...)
	// Checks run concurrently, so the recorders are guarded and compared as sets.
	var mu sync.Mutex
	var requests, beforeHooks, afterHooks []string
	var bodies []*transportContractBody
	client := resty.New().SetRetryCount(0).SetHeader("X-Fixture", "preserved")
	client.OnBeforeRequest(func(_ *resty.Client, req *resty.Request) error {
		mu.Lock()
		beforeHooks = append(beforeHooks, req.Method+" "+req.URL)
		mu.Unlock()
		return nil
	})
	client.OnAfterResponse(func(_ *resty.Client, response *resty.Response) error {
		mu.Lock()
		afterHooks = append(afterHooks, response.Request.Method+" "+response.Request.URL)
		mu.Unlock()
		return nil
	})
	client.SetTransport(placeholderRejectTransport(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		requests = append(requests, req.Method+" "+req.URL.String())
		mu.Unlock()
		require.Equal(t, "placeholder.invalid", req.URL.Host)
		require.Equal(t, "preserved", req.Header.Get("X-Fixture"))
		require.NoError(t, req.Context().Err())
		response := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody, Request: req}
		if req.Method == http.MethodHead {
			if req.URL.Path == "/unavailable" {
				response.StatusCode = http.StatusServiceUnavailable
			}
			return response, nil
		}
		require.Equal(t, http.MethodGet, req.Method)
		content := "owned ordinary image"
		if req.URL.Path == "/placeholder" {
			content = placeholder
		} else {
			require.Equal(t, "/ordinary", req.URL.Path)
		}
		body := &transportContractBody{Reader: strings.NewReader(content)}
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		response.Body = body
		return response, nil
	}))

	kept, count := FilterURLs(t.Context(), client, urls, cfg)
	require.Equal(t, []string{urls[0], urls[1], urls[3]}, kept)
	require.Equal(t, 2, count, "each confirmed placeholder occurrence is counted")
	require.Equal(t, before, urls)
	require.Equal(t, beforeHashes, cfg.Hashes)
	var wantRequests, wantHooks []string
	for _, url := range urls {
		wantHooks = append(wantHooks, "HEAD "+url)
		wantRequests = append(wantRequests, "HEAD "+url)
		if url != base+"/unavailable" {
			wantRequests = append(wantRequests, "GET "+url)
		}
	}
	require.ElementsMatch(t, wantRequests, requests, "fail-open continues; duplicates are not deduplicated")
	require.ElementsMatch(t, wantHooks, beforeHooks)
	require.ElementsMatch(t, wantHooks, afterHooks, "HEAD hooks remain intact; existing raw GET does not invoke Resty hooks")
	require.Len(t, bodies, 4)
	for _, body := range bodies {
		require.Equal(t, 1, body.closes)
	}
}

func TestFilterURLsCancellationRemainsPerItemFailOpen(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	urls := []string{"https://placeholder.invalid/one", "https://placeholder.invalid/one", ""}
	before := append([]string(nil), urls...)
	client := resty.New().SetRetryCount(0).SetTransport(placeholderRejectTransport(func(req *http.Request) (*http.Response, error) {
		t.Errorf("a cancelled filter must not start checks: %s %s", req.Method, req.URL)
		return nil, req.Context().Err()
	}))
	kept, count := FilterURLs(ctx, client, urls, Config{Enabled: true, Threshold: 1024})
	require.Zero(t, count)
	require.Equal(t, before, kept)
	require.Equal(t, before, urls)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
}

func TestFilterURLsChecksConcurrentlyWithinLimit(t *testing.T) {
	var inFlight, peak atomic.Int32
	release := make(chan struct{})
	var releaseOnce sync.Once
	client := resty.New().SetRetryCount(0).SetTransport(placeholderRejectTransport(func(req *http.Request) (*http.Response, error) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		if n == maxConcurrentChecks {
			releaseOnce.Do(func() { close(release) }) // the limit is reached: let every check finish
		}
		<-release
		header := http.Header{"Content-Length": []string{"999999"}}
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: http.NoBody, Request: req}, nil
	}))
	urls := make([]string, 3*maxConcurrentChecks)
	for i := range urls {
		urls[i] = fmt.Sprintf("https://placeholder.invalid/%d.jpg", i)
	}

	kept, count := FilterURLs(t.Context(), client, urls, Config{Enabled: true, Threshold: 1024})

	require.Zero(t, count)
	require.Equal(t, urls, kept, "input order is preserved")
	require.EqualValues(t, maxConcurrentChecks, peak.Load(), "checks overlap up to the limit and never beyond it")
}

func TestFilterURLsStopsQueueingOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var started atomic.Int32
	release := make(chan struct{})
	client := resty.New().SetRetryCount(0).SetTransport(placeholderRejectTransport(func(req *http.Request) (*http.Response, error) {
		if started.Add(1) == maxConcurrentChecks {
			cancel()
			close(release)
		}
		<-release
		header := http.Header{"Content-Length": []string{"999999"}}
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: http.NoBody, Request: req}, nil
	}))
	urls := make([]string, 2*maxConcurrentChecks)
	for i := range urls {
		urls[i] = fmt.Sprintf("https://placeholder.invalid/%d.jpg", i)
	}

	kept, count := FilterURLs(ctx, client, urls, Config{Enabled: true, Threshold: 1024})

	require.Zero(t, count)
	require.Equal(t, urls, kept)
	require.EqualValues(t, maxConcurrentChecks, started.Load(), "no check starts after the cancel")
}
