package r18devdump

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGetLatest_ReportsAndCachesSize(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls, status := 0, http.StatusForbidden
		h := &dumpHandler{httpClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: status, ContentLength: 400, Body: http.NoBody, Request: r}, nil
		})}}
		get := func() *httptest.ResponseRecorder {
			return callHandler(t.Context(), h.getLatest, http.MethodGet, "/api/v1/r18dev/dump/latest")
		}

		failed := get()
		assert.Equal(t, http.StatusBadGateway, failed.Code)
		assert.Contains(t, failed.Body.String(), "status 403")

		status = http.StatusOK
		for range 2 {
			ok := get()
			assert.Equal(t, http.StatusOK, ok.Code)
			assert.JSONEq(t, `{"download_bytes":400,"estimated_installed_bytes":2100}`, ok.Body.String())
		}
		assert.Equal(t, 2, calls, "a failure is retried and a size is reused")

		time.Sleep(latestSizeTTL)
		get()
		assert.Equal(t, 3, calls, "the size is checked again after an hour")
	})
}
