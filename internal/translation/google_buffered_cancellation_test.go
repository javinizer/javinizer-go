package translation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
)

type translateOutcome struct {
	result *translationResult
	err    error
}

type bufferedGoogleBody struct {
	io.Reader
	release <-chan struct{}
	closed  *atomic.Int32
}

func (b *bufferedGoogleBody) Read(p []byte) (int, error) {
	if b.release != nil {
		<-b.release
	}
	return b.Reader.Read(p)
}
func (b *bufferedGoogleBody) Close() error { b.closed.Add(1); return nil }

func googleTranslatedResp(req *http.Request, release <-chan struct{}, closed *atomic.Int32) (*http.Response, error) {
	data, err := json.Marshal([][][]string{{{"translated: " + req.URL.Query().Get("q")}}})
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: &bufferedGoogleBody{strings.NewReader(string(data)), release, closed}}, nil
}

type bufferedGoogleClient struct {
	release       chan struct{}
	calls, closed atomic.Int32
}

func (c *bufferedGoogleClient) Do(req *http.Request) (*http.Response, error) {
	c.calls.Add(1)
	return googleTranslatedResp(req, c.release, &c.closed)
}

func closeIfOpen(ch chan struct{}) {
	select {
	case <-ch:
	default:
		close(ch)
	}
}

func TestGoogleFreeCanceledAdmissionWithBufferedResponses(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			wantErr := context.Canceled
			if deadline {
				cancel()
				ctx, cancel = context.WithTimeout(t.Context(), time.Second)
				wantErr = context.DeadlineExceeded
			}
			defer cancel()
			client := &bufferedGoogleClient{release: make(chan struct{})}
			defer closeIfOpen(client.release)
			provider := NewGoogleProvider(Config{}, client)
			texts := []string{"一", "二", "三", "四", "五", "queued sixth"}
			before := append([]string(nil), texts...)
			done := make(chan translateOutcome, 1)
			go func() { res, err := provider.Translate(ctx, "ja", "en", texts); done <- translateOutcome{res, err} }()
			synctest.Wait()
			require.True(t, client.calls.Load() == 5 && client.closed.Load() == 0)
			if deadline {
				time.Sleep(time.Second)
			} else {
				cancel()
			}
			synctest.Wait()
			require.ErrorIs(t, ctx.Err(), wantErr)
			select {
			case <-done:
				t.Fatal("returned before joining buffered response workers")
			default:
			}
			close(client.release)
			synctest.Wait()
			got := <-done
			require.True(t, got.result == nil && errors.Is(got.err, wantErr) && client.calls.Load() == 5 && client.closed.Load() == 5)
			require.Equal(t, before, texts)
			retried, err := provider.Translate(t.Context(), "ja", "en", texts)
			require.NoError(t, err)
			want := make([]string, len(texts))
			for i, s := range texts {
				want[i] = "translated: " + s
			}
			require.Equal(t, want, retried.Texts)
			require.True(t, client.calls.Load() == 11 && client.closed.Load() == 11)
		})
	}
}

func TestGooglePaidMalformedBaseDoesNotExposeAPIKey(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: failurePathTransport(func(*http.Request) (*http.Response, error) { calls++; return nil, fmt.Errorf("unexpected request") })}
	res, err := NewGoogleProvider(Config{Google: googleConfig{Mode: models.GoogleModePaid, APIKey: "sensitive-fixture-key", BaseURL: "://invalid"}}, client).Translate(context.Background(), "ja", "en", []string{"private-text"})
	require.True(t, res == nil && err != nil && calls == 0)
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		for _, s := range []string{"sensitive-fixture-key", "private-text", "://invalid"} {
			require.NotContains(t, cause.Error(), s)
		}
	}
	var typed *translationError
	require.ErrorAs(t, err, &typed)
	require.True(t, typed.Kind == TranslationErrorProvider && err.Error() == "google paid translation request construction failed" && errors.Unwrap(err) == nil)
}

type orderedGoogleClient struct {
	responses map[string]struct {
		release chan struct{}
		status  int
	}
	requests chan *http.Request
	closed   atomic.Int32
}

func (c *orderedGoogleClient) Do(req *http.Request) (*http.Response, error) {
	r := c.responses[req.URL.Query().Get("q")]
	c.requests <- req
	return &http.Response{StatusCode: r.status, Header: make(http.Header), Request: req, Body: &bufferedGoogleBody{strings.NewReader(`[[["translated"]]]`), r.release, &c.closed}}, nil
}

func TestGoogleFreeJoinsAllWorkersAfterProviderFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second, last := make(chan struct{}), make(chan struct{}), make(chan struct{})
		defer func() { closeIfOpen(first); closeIfOpen(second); closeIfOpen(last) }()
		client := &orderedGoogleClient{
			responses: map[string]struct {
				release chan struct{}
				status  int
			}{
				"first": {first, 503}, "second": {second, 422}, "last": {last, 200},
			},
			requests: make(chan *http.Request, 3),
		}
		provider := NewGoogleProvider(Config{}, client)
		done := make(chan error, 1)
		go func() {
			if res, err := provider.Translate(t.Context(), "ja", "en", []string{"last", "second", "first"}); res != nil {
				done <- nil
			} else {
				done <- err
			}
		}()
		synctest.Wait()
		require.Len(t, client.requests, 3)
		reqs := []*http.Request{<-client.requests, <-client.requests, <-client.requests}
		close(first)
		synctest.Wait()
		require.Equal(t, int32(1), client.closed.Load())
		for _, req := range reqs {
			require.ErrorIs(t, req.Context().Err(), context.Canceled)
		}
		select {
		case <-done:
			t.Fatal("returned before joining remaining responses")
		default:
		}
		close(second)
		synctest.Wait()
		require.Equal(t, int32(2), client.closed.Load())
		select {
		case <-done:
			t.Fatal("returned before joining final response")
		default:
		}
		close(last)
		synctest.Wait()
		var pe *translationError
		require.ErrorAs(t, <-done, &pe)
		require.True(t, pe.Kind == TranslationErrorHTTPStatus && pe.StatusCode == 503 && client.closed.Load() == 3)
	})
}

func TestGoogleFreeAllAdmittedBufferedResultsSurviveCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		client := &bufferedGoogleClient{release: make(chan struct{})}
		defer closeIfOpen(client.release)
		done := make(chan translateOutcome, 1)
		go func() {
			res, err := NewGoogleProvider(Config{}, client).Translate(ctx, "ja", "en", []string{"one", "two"})
			done <- translateOutcome{res, err}
		}()
		synctest.Wait()
		require.Equal(t, int32(2), client.calls.Load())
		cancel()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("returned before joining buffered results")
		default:
		}
		close(client.release)
		synctest.Wait()
		got := <-done
		require.True(t, got.err == nil && client.closed.Load() == 2)
		require.Equal(t, []string{"translated: one", "translated: two"}, got.result.Texts)
	})
}

type saturatedGoogleClient struct {
	retry                 atomic.Bool
	calls, active, closed atomic.Int32
}

func (c *saturatedGoogleClient) Do(req *http.Request) (*http.Response, error) {
	c.calls.Add(1)
	c.active.Add(1)
	defer c.active.Add(-1)
	if !c.retry.Load() {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
	return googleTranslatedResp(req, nil, &c.closed)
}

func TestGoogleFreeCancellationWhileAdmissionSaturatedJoinsWorkers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		client := &saturatedGoogleClient{}
		provider := NewGoogleProvider(Config{Google: googleConfig{Mode: models.GoogleModeFree, BaseURL: "https://translation.invalid"}}, client)
		texts := []string{"一", "二", "三", "四", "五", "queued sixth"}
		before := append([]string(nil), texts...)
		done := make(chan translateOutcome, 1)
		go func() { res, err := provider.Translate(ctx, "ja", "en", texts); done <- translateOutcome{res, err} }()
		synctest.Wait()
		require.True(t, client.calls.Load() == 5 && client.active.Load() == 5)
		cancel()
		synctest.Wait()
		got := <-done
		var pe *translationError
		require.True(t, got.result == nil && errors.As(got.err, &pe) && pe.Kind == TranslationErrorProvider && got.err.Error() == "google free translation request failed")
		require.True(t, client.calls.Load() == 5 && client.active.Load() == 0)
		require.Equal(t, before, texts)

		client.retry.Store(true)
		retried, err := provider.Translate(t.Context(), "ja", "en", texts)
		require.NoError(t, err)
		want := make([]string, len(before))
		for i, s := range before {
			want[i] = "translated: " + s
		}
		require.Equal(t, want, retried.Texts)
		require.True(t, client.calls.Load() == 11 && client.active.Load() == 0 && client.closed.Load() == 6)
	})
}

func TestGoogleFreeScopedEndpointConstructionFailure(t *testing.T) {
	const endpoint = "http://[fe80::1%25lan%5Blab%5D]:8080"
	parsed, err := url.Parse(endpoint)
	require.NoError(t, err)
	if _, err := http.NewRequestWithContext(t.Context(), http.MethodGet, parsed.String(), nil); err == nil {
		t.Skip("net/http accepts scoped endpoint")
	}
	app := config.DefaultConfig(nil, nil)
	app.Metadata.Translation.Enabled, app.Metadata.Translation.Provider = true, "google"
	app.Metadata.Translation.Google.Mode, app.Metadata.Translation.Google.BaseURL = models.GoogleModeFree, endpoint
	require.NoError(t, config.ValidateTranslationProvider(app))
	var calls atomic.Int32
	client := &http.Client{Transport: failurePathTransport(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("unexpected transport call")
	})}
	res, err := NewGoogleProvider(ConfigFromApp(app.Metadata.Translation), client).Translate(t.Context(), "ja", "en", []string{"翻訳の例"})
	var pe *translationError
	require.True(t, res == nil && errors.As(err, &pe) && pe.Kind == TranslationErrorProvider && err.Error() == "google free translation: failed to build request" && calls.Load() == 0)
}
