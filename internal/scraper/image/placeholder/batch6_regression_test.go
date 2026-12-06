package placeholder

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBatch6_IsPlaceholderDecompressesGzipWhenClientSetsAcceptEncoding(t *testing.T) {
	rawPayload := []byte("placeholder-image-bytes")
	sum := sha256.Sum256(rawPayload)
	rawHash := hex.EncodeToString(sum[:])

	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, err := gz.Write(rawPayload)
	require.NoError(t, err)
	require.NoError(t, gz.Close())
	gzBytes := gzBuf.Bytes()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		assert.Equal(t, "gzip", r.Header.Get("Accept-Encoding"))
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(gzBytes)
	}))
	defer srv.Close()

	client := resty.New()
	client.SetHeader("Accept-Encoding", "gzip")

	cfg := Config{
		Enabled:   true,
		Threshold: 1024,
		Hashes:    []string{rawHash},
	}

	got, err := isPlaceholder(context.Background(), client, srv.URL+"/img.jpg", cfg)
	require.NoError(t, err)
	assert.True(t, got)
}
