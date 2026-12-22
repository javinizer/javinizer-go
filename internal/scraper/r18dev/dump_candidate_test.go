package r18dev

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// candidateAPITransport serves one canned combined= JSON response and counts
// requests to the r18.dev API host so tests can prove the dump candidate path
// issues exactly one API call.
type candidateAPITransport struct {
	apiHits int32
	body    string
}

func (ct *candidateAPITransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.Contains(req.URL.Path, "/videos/vod/movies/detail/") {
		atomic.AddInt32(&ct.apiHits, 1)
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(ct.body)),
			Request:    req,
		}, nil
	}
	// CDN URLs (image dimension probing) return 404 fast.
	return &http.Response{
		StatusCode: 404,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader("")),
		Request:    req,
	}, nil
}

func (ct *candidateAPITransport) count() int { return int(atomic.LoadInt32(&ct.apiHits)) }

const candidateCombinedJSON = `{
  "content_id": "lulu00441",
  "dvd_id": null,
  "title_en": "I Ended Up Living With My Big-assed Female Friend",
  "title_ja": "同居することになった上京デカ尻女友達",
  "release_date": "2026-07-03",
  "runtime_mins": 160,
  "maker_name_en": "LUNATICS"
}`

// byURLTransport answers each detail request via responder(counted, path) so
// candidate-fallthrough tests can shape responses per combined=<content_id>.
type byURLTransport struct {
	hits      int32
	responder func(hit int, path string) (int, string)
}

func (bt *byURLTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.Contains(req.URL.Path, "/videos/vod/movies/detail/") {
		hit := int(atomic.AddInt32(&bt.hits, 1))
		code, body := bt.responder(hit, req.URL.Path)
		return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	}
	return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
}

func newCandidateScraper(dump *stubDumpLookup, transport http.RoundTripper) *scraper {
	cfg := createTestSettings(true)
	cfg.Enabled = true
	cfg.RetryCount = 0
	s := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, dump)
	s.Client.SetRetryCount(0)
	s.Client.SetTransport(transport)
	return s
}

// TestSearchFromDump_CandidateEmptyJSONRejected: an empty ({}) 200 body must
// not be accepted as a candidate result.
func TestSearchFromDump_CandidateEmptyJSONRejected(t *testing.T) {
	dump := &stubDumpLookup{matches: []models.DumpMatch{{ContentID: "lulu00441"}}}
	cfg := createTestSettings(true)
	cfg.Enabled = true
	cfg.RetryCount = 0
	s := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, dump)
	s.Client.SetRetryCount(0)
	s.Client.SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "combined=lulu00441") {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: req}, nil
		}
		return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	}))

	_, err := s.Search(context.Background(), "LULU-441")
	assert.Error(t, err, "empty payload must not be accepted; resolver probes follow and fail")
}

func TestRejectPartialResolutionNumber(t *testing.T) {
	for _, input := range []string{"-MFYD4K-224.1080p (1)", "MFYD4K-227", "MFYD8K-222"} {
		t.Run(input, func(t *testing.T) {
			tr := &byURLTransport{responder: func(_ int, path string) (int, string) {
				if strings.Contains(path, "dvd_id=") {
					return 200, `{"content_id":"mfyd00004","dvd_id":null}`
				}
				if strings.Contains(path, "combined=mfyd00004/") {
					return 200, `{"content_id":"mfyd00004","dvd_id":"MFYD-004","title_en":"Wrong title"}`
				}
				if strings.Contains(path, "combined=mfyd00008/") {
					return 200, `{"content_id":"mfyd00008","dvd_id":"MFYD-008","title_en":"Wrong title"}`
				}
				return 404, ""
			}}
			s, _ := newScraperWithBlockedHTTP(t, nil)
			s.Client.SetTransport(tr)
			result, err := s.Search(t.Context(), input)
			require.Error(t, err)
			require.Nil(t, result)
		})
	}
}

// TestSearchFromDump_CandidateLookupCanceled covers the quiet-cancel arm: a
// candidate lookup that dies via context cancellation logs at debug and does
// not report a degraded dump.
func TestSearchFromDump_CandidateLookupCanceled(t *testing.T) {
	dump := &stubDumpLookup{matchErr: context.Canceled}
	s, _ := newScraperWithBlockedHTTP(t, dump)
	result, candidates := s.searchFromDump(context.Background(), "IPX-535")
	assert.Nil(t, result)
	assert.Empty(t, candidates)
}

// TestSearchFromDump_EmptyCandidateRowsSkipped covers stub rows lacking a
// ContentID: they are skipped, and a fully-empty candidate list degrades to
// HTTP.
func TestSearchFromDump_EmptyCandidateRowsSkipped(t *testing.T) {
	dump := &stubDumpLookup{matches: []models.DumpMatch{{ContentID: ""}}}
	s, _ := newScraperWithBlockedHTTP(t, dump)
	result, candidates := s.searchFromDump(context.Background(), "IPX-535")
	assert.Nil(t, result)
	assert.Empty(t, candidates, "matches without content_id must not produce candidate URLs")
}

// TestSearchFromDump_CandidateLookupErrorFallsBack covers a degraded candidate
// lookup (non-miss error): warn + HTTP fallback, no candidate URL.
func TestSearchFromDump_CandidateLookupErrorFallsBack(t *testing.T) {
	dump := &stubDumpLookup{matchErr: errors.New("simulated read failure")}
	s, rt := newScraperWithBlockedHTTP(t, dump)

	result, candidateURLs := s.searchFromDump(context.Background(), "IPX-535")
	assert.Nil(t, result)
	assert.Empty(t, candidateURLs)

	_, err := s.Search(context.Background(), "NOPE-999")
	assert.Error(t, err)
	assert.Greater(t, rt.count(), 0)
}
