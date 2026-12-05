package httpclient

import (
	"net/http"

	"github.com/go-resty/resty/v2"
)

// KeepRedirectResponse is a resty redirect policy that returns a redirect
// response as is instead of following it or failing the request, so callers
// can read a 3xx status (for example a "not found" redirect to a placeholder)
// without an error that would trigger retries.
var KeepRedirectResponse = resty.RedirectPolicyFunc(func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
})
