package httpclient

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKeepRedirectResponse(t *testing.T) {
	followed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/target" {
			followed = true
			return
		}
		http.Redirect(w, r, "/target", http.StatusFound)
	}))
	defer srv.Close()

	resp, err := resty.New().SetRedirectPolicy(KeepRedirectResponse).R().Head(srv.URL + "/missing.jpg")

	require.NoError(t, err, "a redirect is an answer, not a failure")
	assert.Equal(t, http.StatusFound, resp.StatusCode())
	assert.False(t, followed)
}
