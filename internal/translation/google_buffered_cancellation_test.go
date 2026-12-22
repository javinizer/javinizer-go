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

type bufferedGoogleClient struct {
	release chan struct{}
	calls   atomic.Int32
	closed  atomic.Int32
}

type bufferedGoogleBody struct {
	io.Reader
	release <-chan struct{}
	closed  *atomic.Int32
}

func (b *bufferedGoogleBody) Read(p []byte) (int, error) {
	<-b.release
	return b.Reader.Read(p)
}

func (b *bufferedGoogleBody) Close() error {
	b.closed.Add(1)
	return nil
}

func (c *bufferedGoogleClient) Do(req *http.Request) (*http.Response, error) {
	c.calls.Add(1)
	data, err := json.Marshal([][][]string{{{"translated: " + req.URL.Query().Get("q")}}})
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK, Header: make(http.Header), Request: req,
		Body: &bufferedGoogleBody{Reader: strings.NewReader(string(data)), release: c.release, closed: &c.closed},
	}, nil
}

func TestGoogleFreeCanceledAdmissionWithBufferedResponses(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		name := "cancel"
		if deadline {
			name = "deadline"
		}
		t.Run(name, func(t *testing.T) {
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
				released := false
				defer func() {
					if !released {
						close(client.release)
					}
				}()
				provider := NewGoogleProvider(Config{}, client)
				texts := []string{"一", "二", "三", "四", "五", "queued sixth"}
				before := append([]string(nil), texts...)
				type outcome struct {
					result *translationResult
					err    error
				}
				done := make(chan outcome, 1)
				go func() {
					result, err := provider.Translate(ctx, "ja", "en", texts)
					done <- outcome{result, err}
				}()
				synctest.Wait()
				require.Equal(t, int32(5), client.calls.Load())
				require.Zero(t, client.closed.Load())
				if deadline {
					time.Sleep(time.Second)
				} else {
					cancel()
				}
				synctest.Wait()
				require.ErrorIs(t, ctx.Err(), wantErr)
				select {
				case <-done:
					t.Fatal("translation returned before joining buffered response workers")
				default:
				}
				close(client.release)
				released = true
				synctest.Wait()
				got := <-done
				require.Nil(t, got.result)
				require.ErrorIs(t, got.err, wantErr)
				require.Equal(t, int32(5), client.calls.Load())
				require.Equal(t, int32(5), client.closed.Load())
				require.Equal(t, before, texts)
				retried, err := provider.Translate(t.Context(), "ja", "en", texts)
				require.NoError(t, err)
				want := make([]string, len(texts))
				for i, text := range texts {
					want[i] = "translated: " + text
				}
				require.Equal(t, want, retried.Texts)
				require.Equal(t, before, texts)
				require.Equal(t, int32(11), client.calls.Load())
				require.Equal(t, int32(11), client.closed.Load())
			})
		})
	}
}

type rejectingConstructionTransport struct{ calls int }

func (r *rejectingConstructionTransport) RoundTrip(*http.Request) (*http.Response, error) {
	r.calls++
	return nil, fmt.Errorf("unexpected request")
}

func TestGooglePaidMalformedBaseDoesNotExposeAPIKey(t *testing.T) {
	transport := &rejectingConstructionTransport{}
	cfg := Config{Google: googleConfig{Mode: models.GoogleModePaid, APIKey: "sensitive-fixture-key", BaseURL: "://invalid"}}
	provider := NewGoogleProvider(cfg, &http.Client{Transport: transport})
	result, err := provider.Translate(context.Background(), "ja", "en", []string{"private-text"})
	require.Nil(t, result)
	require.Error(t, err)
	require.Zero(t, transport.calls)
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		for _, secret := range []string{"sensitive-fixture-key", "private-text", "://invalid"} {
			require.NotContains(t, cause.Error(), secret)
		}
	}
	var typed *translationError
	require.ErrorAs(t, err, &typed)
	require.Equal(t, TranslationErrorProvider, typed.Kind)
	require.EqualError(t, err, "google paid translation request construction failed")
	require.Nil(t, errors.Unwrap(err))
}

type orderedGoogleResponse struct {
	release chan struct{}
	status  int
}

type orderedGoogleClient struct {
	responses map[string]orderedGoogleResponse
	requests  chan *http.Request
	closed    atomic.Int32
}

func (c *orderedGoogleClient) Do(req *http.Request) (*http.Response, error) {
	response := c.responses[req.URL.Query().Get("q")]
	c.requests <- req
	return &http.Response{
		StatusCode: response.status, Header: make(http.Header), Request: req,
		Body: &bufferedGoogleBody{Reader: strings.NewReader(`[[["translated"]]]`), release: response.release, closed: &c.closed},
	}, nil
}

func TestGoogleFreeJoinsAllWorkersAfterProviderFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second, last := make(chan struct{}), make(chan struct{}), make(chan struct{})
		defer func() {
			for _, release := range []chan struct{}{first, second, last} {
				select {
				case <-release:
				default:
					close(release)
				}
			}
		}()
		client := &orderedGoogleClient{
			responses: map[string]orderedGoogleResponse{
				"first":  {first, http.StatusServiceUnavailable},
				"second": {second, http.StatusUnprocessableEntity},
				"last":   {last, http.StatusOK},
			}, requests: make(chan *http.Request, 3),
		}
		provider := NewGoogleProvider(Config{}, client)
		done := make(chan error, 1)
		go func() {
			result, err := provider.Translate(t.Context(), "ja", "en", []string{"last", "second", "first"})
			if result != nil {
				done <- nil
				return
			}
			done <- err
		}()
		synctest.Wait()
		require.Len(t, client.requests, 3)
		requests := []*http.Request{<-client.requests, <-client.requests, <-client.requests}
		close(first)
		synctest.Wait()
		require.Equal(t, int32(1), client.closed.Load())
		select {
		case <-done:
			t.Fatal("returned before joining the remaining responses")
		default:
		}
		for _, req := range requests {
			require.ErrorIs(t, req.Context().Err(), context.Canceled)
		}
		close(second)
		synctest.Wait()
		require.Equal(t, int32(2), client.closed.Load())
		select {
		case <-done:
			t.Fatal("returned before joining the final response")
		default:
		}
		close(last)
		synctest.Wait()
		err := <-done
		var providerErr *translationError
		require.ErrorAs(t, err, &providerErr)
		require.Equal(t, TranslationErrorHTTPStatus, providerErr.Kind)
		require.Equal(t, http.StatusServiceUnavailable, providerErr.StatusCode)
		require.Equal(t, int32(3), client.closed.Load())
		for _, req := range requests {
			require.ErrorIs(t, req.Context().Err(), context.Canceled)
		}
	})
}

func TestGoogleFreeAllAdmittedBufferedResultsSurviveCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		client := &bufferedGoogleClient{release: make(chan struct{})}
		defer func() {
			select {
			case <-client.release:
			default:
				close(client.release)
			}
		}()
		provider := NewGoogleProvider(Config{}, client)
		type outcome struct {
			result *translationResult
			err    error
		}
		done := make(chan outcome, 1)
		go func() {
			result, err := provider.Translate(ctx, "ja", "en", []string{"one", "two"})
			done <- outcome{result, err}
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
		require.NoError(t, got.err)
		require.NotNil(t, got.result)
		require.Equal(t, []string{"translated: one", "translated: two"}, got.result.Texts)
		require.Equal(t, int32(2), client.closed.Load())
	})
}

// This client exercises the public HTTPClient dependency, without sockets or
// provider internals. During the first operation each request remains in flight
// until its real request context is cancelled; the retry returns local JSON.
type saturatedGoogleClient struct {
	retry  atomic.Bool
	calls  atomic.Int32
	active atomic.Int32
	closed atomic.Int32
}

func (c *saturatedGoogleClient) Do(req *http.Request) (*http.Response, error) {
	c.calls.Add(1)
	c.active.Add(1)
	defer c.active.Add(-1)
	if !c.retry.Load() {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
	data, err := json.Marshal([][][]string{{{"translated: " + req.URL.Query().Get("q")}}})
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       &saturatedGoogleBody{Reader: strings.NewReader(string(data)), closed: &c.closed},
		Header:     make(http.Header), Request: req,
	}, nil
}

type saturatedGoogleBody struct {
	io.Reader
	closed *atomic.Int32
}

func (b *saturatedGoogleBody) Close() error {
	b.closed.Add(1)
	return nil
}

func TestGoogleFreeCancellationWhileAdmissionSaturatedJoinsWorkers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		client := &saturatedGoogleClient{}
		provider := NewGoogleProvider(Config{Google: googleConfig{
			Mode: models.GoogleModeFree, BaseURL: "https://translation.invalid",
		}}, client)
		texts := []string{"一", "二", "三", "四", "五", "queued sixth"}
		before := append([]string(nil), texts...)
		type outcome struct {
			result *translationResult
			err    error
		}
		done := make(chan outcome, 1)
		go func() {
			result, err := provider.Translate(ctx, "ja", "en", texts)
			done <- outcome{result, err}
		}()

		// All five requests and the sixth admission must be durably blocked.
		// No sleeps, scheduler lottery, or private semaphore inspection.
		synctest.Wait()
		require.Equal(t, int32(5), client.calls.Load())
		require.Equal(t, int32(5), client.active.Load())
		select {
		case <-done:
			t.Fatal("saturated operation returned before cancellation")
		default:
		}
		cancel()
		synctest.Wait()
		got := <-done
		require.Nil(t, got.result)
		// Transport errors are intentionally redacted by the provider rather
		// than wrapping context.Canceled or leaking source text in a URL.
		require.EqualError(t, got.err, "google free translation request failed")
		var providerErr *translationError
		require.ErrorAs(t, got.err, &providerErr)
		require.Equal(t, TranslationErrorProvider, providerErr.Kind)
		require.ErrorIs(t, ctx.Err(), context.Canceled)
		require.Equal(t, int32(5), client.calls.Load(), "queued request must never reach HTTP")
		require.Zero(t, client.active.Load(), "return must join every in-flight worker")
		require.Equal(t, before, texts)

		client.retry.Store(true)
		retried, err := provider.Translate(t.Context(), "ja", "en", texts)
		require.NoError(t, err)
		require.NotNil(t, retried)
		want := make([]string, len(before))
		for i, text := range before {
			want[i] = "translated: " + text
		}
		require.Equal(t, want, retried.Texts, "retry preserves input order despite fanout")
		require.Equal(t, before, texts)
		require.Equal(t, int32(11), client.calls.Load())
		require.Zero(t, client.active.Load())
		require.Equal(t, int32(6), client.closed.Load(), "every successful response body is closed")
	})
}

func TestGoogleFreeScopedEndpointConstructionFailure(t *testing.T) {
	// Linux interface names can contain brackets, percent-encoded in a scoped
	// IPv6 URL. Go currently accepts this endpoint but can emit unescaped
	// brackets in the literal when formatting the URL again.
	const endpoint = "http://[fe80::1%25lan%5Blab%5D]:8080"
	parsed, err := url.Parse(endpoint)
	require.NoError(t, err)
	if _, err := http.NewRequestWithContext(t.Context(), http.MethodGet, parsed.String(), nil); err == nil {
		t.Skip("net/http accepts the serialized scoped endpoint; no construction failure to exercise")
	}

	app := config.DefaultConfig(nil, nil)
	app.Metadata.Translation.Enabled = true
	app.Metadata.Translation.Provider = "google"
	app.Metadata.Translation.Google.Mode = models.GoogleModeFree
	app.Metadata.Translation.Google.BaseURL = endpoint
	require.NoError(t, config.ValidateTranslationProvider(app))

	var calls atomic.Int32
	client := &http.Client{Transport: failurePathTransport(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("unexpected transport call")
	})}
	provider := NewGoogleProvider(ConfigFromApp(app.Metadata.Translation), client)
	result, err := provider.Translate(t.Context(), "ja", "en", []string{"翻訳の例"})
	require.Nil(t, result)
	var providerErr *translationError
	require.ErrorAs(t, err, &providerErr)
	require.Equal(t, TranslationErrorProvider, providerErr.Kind)
	require.EqualError(t, err, "google free translation: failed to build request")
	require.Zero(t, calls.Load())
}
