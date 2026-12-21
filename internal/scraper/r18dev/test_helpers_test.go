package r18dev

import (
	"io"
	"net/http"
	"strings"
)

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func jsonResponse(req *http.Request, statusCode int, body string) *http.Response {
	return &http.Response{
		StatusCode: statusCode,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func newStaticJSONTransport(responses map[string]string, statuses map[string]int, headers map[string]string) http.RoundTripper {
	return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		for path, body := range responses {
			if strings.Contains(req.URL.String(), path) || strings.Contains(path, req.URL.Path) {
				status := http.StatusOK
				if s, ok := statuses[path]; ok {
					status = s
				}
				hdr := http.Header{"Content-Type": []string{"application/json"}}
				if ct, ok := headers[path]; ok {
					hdr = http.Header{"Content-Type": []string{ct}}
				}
				return &http.Response{
					StatusCode: status,
					Header:     hdr,
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    req,
				}, nil
			}
		}
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("not found")),
			Request:    req,
		}, nil
	})
}
