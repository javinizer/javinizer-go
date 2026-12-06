package temp

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/javinizer/javinizer-go/internal/testutil/ssrffixture"
	"github.com/stretchr/testify/assert"
)

func TestServeTempImageUncached_BlocksXSSAndNonRasterPayloads(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cleanup := ssrf.SetLookupIPForTest(lookupPublicIP)
	t.Cleanup(cleanup)

	cases := []struct {
		name        string
		contentType string
		body        []byte
	}{
		{
			name:        "text/html rejected",
			contentType: "text/html; charset=utf-8",
			body:        []byte("<html><script>alert(1)</script></html>"),
		},
		{
			name:        "image/svg+xml rejected",
			contentType: "image/svg+xml",
			body:        []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`),
		},
		{
			name:        "spoofed image/jpeg containing html rejected",
			contentType: "image/jpeg",
			body:        []byte("<html><script>alert(1)</script></html>"),
		},
		{
			name:        "empty body rejected",
			contentType: "image/jpeg",
			body:        nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.contentType != "" {
					w.Header().Set("Content-Type", tc.contentType)
				}
				w.WriteHeader(http.StatusOK)
				if len(tc.body) > 0 {
					_, _ = w.Write(tc.body)
				}
			}))
			t.Cleanup(srv.Close)

			w := httptest.NewRecorder()
			c := newGinTestContext(w)
			serveTempImageUncached(c, &core.TempNarrowConfig{}, srv.URL+"/x", srv.URL+"/x")
			assert.Equal(t, http.StatusBadGateway, w.Code)
			assert.NotContains(t, w.Body.String(), "<script>")
			assert.NotContains(t, w.Body.String(), "<svg")
		})
	}

	t.Run("oversized image rejected with 502", func(t *testing.T) {
		oversized := make([]byte, maxImageProxyResponseSize+1)
		copy(oversized, jpegBytes("big"))
		srv := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/jpeg")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(oversized)
		}))
		t.Cleanup(srv.Close)

		w := httptest.NewRecorder()
		c := newGinTestContext(w)
		serveTempImageUncached(c, &core.TempNarrowConfig{}, srv.URL+"/big.jpg", srv.URL+"/big.jpg")
		assert.Equal(t, http.StatusBadGateway, w.Code)
	})

	t.Run("valid raster image sets sandbox CSP header", func(t *testing.T) {
		srv := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/jpeg")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(jpegBytes("ok"))
		}))
		t.Cleanup(srv.Close)

		w := httptest.NewRecorder()
		c := newGinTestContext(w)
		serveTempImageUncached(c, &core.TempNarrowConfig{}, srv.URL+"/ok.jpg", srv.URL+"/ok.jpg")
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "image/jpeg", w.Header().Get("Content-Type"))
		assert.Equal(t, "default-src 'none'; sandbox", w.Header().Get("Content-Security-Policy"))
		assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	})
}
