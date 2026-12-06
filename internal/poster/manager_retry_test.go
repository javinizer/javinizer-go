package poster

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func encodePosterTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}))
	return buf.Bytes()
}

func TestDownloadFromURL_RetriesTransientStatusAndSucceeds(t *testing.T) {
	payload := encodePosterTestJPEG(t, 600, 400)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	pm := newTestManagerBypassSSRF(srv.Client())
	res, err := pm.DownloadFromURL(context.Background(), "job1", "RETRY-503", srv.URL+"/img.jpg", "", "")
	require.NoError(t, err)
	assert.NotEmpty(t, res.CroppedPath)
	assert.Equal(t, int32(2), requests.Load())
}

type scriptedHTTPClient struct {
	attempts atomic.Int32
	doFn     func(attempt int32, req *http.Request) (*http.Response, error)
}

func (c *scriptedHTTPClient) Do(req *http.Request) (*http.Response, error) {
	return c.doFn(c.attempts.Add(1), req)
}

type errBodyReader struct {
	err error
}

func (r errBodyReader) Read([]byte) (int, error) { return 0, r.err }
func (r errBodyReader) Close() error             { return nil }

func TestDownloadFromURL_RetriesTransientNetworkAndBodyEOF(t *testing.T) {
	payload := encodePosterTestJPEG(t, 600, 400)

	t.Run("network error on Do", func(t *testing.T) {
		client := &scriptedHTTPClient{
			doFn: func(attempt int32, _ *http.Request) (*http.Response, error) {
				if attempt == 1 {
					return nil, &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"image/jpeg"}},
					Body:       io.NopCloser(bytes.NewReader(payload)),
				}, nil
			},
		}
		pm := newTestManagerBypassSSRF(client)
		res, err := pm.DownloadFromURL(context.Background(), "job1", "RETRY-NET", "http://example.com/img.jpg", "", "")
		require.NoError(t, err)
		assert.NotEmpty(t, res.CroppedPath)
		assert.Equal(t, int32(2), client.attempts.Load())
	})

	t.Run("unexpected EOF mid-body", func(t *testing.T) {
		client := &scriptedHTTPClient{
			doFn: func(attempt int32, _ *http.Request) (*http.Response, error) {
				if attempt == 1 {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"image/jpeg"}},
						Body:       errBodyReader{err: io.ErrUnexpectedEOF},
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"image/jpeg"}},
					Body:       io.NopCloser(bytes.NewReader(payload)),
				}, nil
			},
		}
		pm := newTestManagerBypassSSRF(client)
		res, err := pm.DownloadFromURL(context.Background(), "job1", "RETRY-EOF", "http://example.com/img.jpg", "", "")
		require.NoError(t, err)
		assert.NotEmpty(t, res.CroppedPath)
		assert.Equal(t, int32(2), client.attempts.Load())
	})
}

func TestDownloadFromURL_DoesNotRetryNotFound(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	pm := newTestManagerBypassSSRF(srv.Client())
	_, err := pm.DownloadFromURL(context.Background(), "job1", "NO-RETRY-404", srv.URL+"/img.jpg", "", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "status 404")
	assert.Equal(t, int32(1), requests.Load())
}

func TestDownloadFromURL_ContextCanceledDuringRetryBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var requests atomic.Int32
	client := &scriptedHTTPClient{
		doFn: func(attempt int32, _ *http.Request) (*http.Response, error) {
			requests.Add(1)
			go func() {
				time.Sleep(15 * time.Millisecond)
				cancel()
			}()
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Body:       http.NoBody,
			}, nil
		},
	}
	pm := newTestManagerBypassSSRF(client)
	_, err := pm.DownloadFromURL(ctx, "job1", "CANCEL-BACKOFF", "http://example.com/img.jpg", "", "")
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, int32(1), requests.Load())
}
