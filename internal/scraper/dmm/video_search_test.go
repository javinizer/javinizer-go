package dmm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sone042SearchBody is the trimmed shape of a live AvSearch response for
// "sone 042": fuzzy hits where the exact title is not first.
const sone042SearchBody = `{"data":{"legacySearchPPV":{"result":{"contents":[
{"id":"sone00425","packageImage":{"largeUrl":"https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/sone00425/sone00425pl.jpg"}},
{"id":"sone00420","packageImage":{"largeUrl":""}},
{"id":"sone00042","packageImage":{"largeUrl":"https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/sone00042/sone00042pl.jpg"}}
]}}}}`

const sone042DigitalCover = "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/sone00042/sone00042pl.jpg"

func newVideoSearchScraper(rt http.RoundTripper) *scraper {
	return &scraper{
		client:             resty.New().SetTransport(rt),
		rateLimiter:        ratelimit.NewLimiter(0),
		videoSearchLimiter: ratelimit.NewLimiter(0),
		settings:           models.ScraperSettings{Enabled: true},
	}
}

func TestFindDigitalCoverURL(t *testing.T) {
	tests := []struct {
		name      string
		displayID string
		status    int
		body      string
		err       error
		want      string
		wantCalls int
	}{
		{name: "matches exact title among fuzzy hits", displayID: "SONE-042", status: http.StatusOK, body: sone042SearchBody, want: sone042DigitalCover, wantCalls: 1},
		{name: "no digital release", displayID: "ABF-289", status: http.StatusOK, body: `{"data":{"legacySearchPPV":{"result":{"contents":[]}}}}`, wantCalls: 1},
		{name: "matching hit without image is skipped", displayID: "SONE-420", status: http.StatusOK, body: sone042SearchBody, wantCalls: 1},
		{name: "non-200 status", displayID: "SONE-042", status: http.StatusForbidden, body: sone042SearchBody, wantCalls: 1},
		{name: "invalid JSON", displayID: "SONE-042", status: http.StatusOK, body: "<html>", wantCalls: 1},
		{name: "transport error", displayID: "SONE-042", err: errors.New("boom"), wantCalls: 1},
		{name: "remaster or suffixed ID is not looked up", displayID: "DV-818AI", wantCalls: 0},
		{name: "empty ID is not looked up", displayID: "", wantCalls: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			s := newVideoSearchScraper(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if tt.err != nil {
					return nil, tt.err
				}
				return dmmFixtureResponse(r, tt.status, tt.body), nil
			}))
			assert.Equal(t, tt.want, s.findDigitalCoverURL(context.Background(), tt.displayID))
			assert.Equal(t, tt.wantCalls, calls)
		})
	}
}

func TestFindDigitalCoverURL_Request(t *testing.T) {
	var got struct {
		OperationName string         `json:"operationName"`
		Query         string         `json:"query"`
		Variables     map[string]any `json:"variables"`
	}
	s := newVideoSearchScraper(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "https://test.invalid/graphql", r.URL.String())
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.Equal(t, newBaseURL, r.Header.Get("Origin"))
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(body, &got))
		return dmmFixtureResponse(r, http.StatusOK, sone042SearchBody), nil
	}))
	s.videoSearchEndpoint = "https://test.invalid/graphql"

	assert.Equal(t, sone042DigitalCover, s.findDigitalCoverURL(context.Background(), "SONE-042"))
	assert.Equal(t, "AvSearch", got.OperationName)
	assert.Contains(t, got.Query, "legacySearchPPV")
	// The API only matches "<label> <number>"; the hyphenated ID returns nothing.
	assert.Equal(t, "sone 042", got.Variables["queryWord"])
	assert.EqualValues(t, videoSearchLimit, got.Variables["limit"])
}

func TestFindDigitalCoverURL_CancelledContext(t *testing.T) {
	s := newVideoSearchScraper(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
		t.Errorf("unexpected request: %s", r.URL)
		return nil, errors.New("unexpected request")
	}))
	s.videoSearchLimiter = ratelimit.NewLimiter(1 << 40)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.Empty(t, s.findDigitalCoverURL(ctx, "SONE-042"))
}

func TestFindDigitalCoverURL_SeparateLimiter(t *testing.T) {
	s := newVideoSearchScraper(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
		return dmmFixtureResponse(r, http.StatusOK, sone042SearchBody), nil
	}))
	// A page request has just taken the page limiter's only slot.
	s.rateLimiter = ratelimit.NewLimiter(1 << 40)
	require.NoError(t, s.rateLimiter.Wait(context.Background()))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	assert.Equal(t, sone042DigitalCover, s.findDigitalCoverURL(ctx, "SONE-042"), "the search API does not queue behind page requests")
}

func TestVideoSearchURLDefault(t *testing.T) {
	assert.Equal(t, videoSearchAPIURL, (&scraper{}).videoSearchURL())
}

// TestExtractMediaFields_UpgradesDVDCoverToDigital covers the www.dmm.co.jp
// path: a dual-release title resolves to its DVD page, and the digital
// release's larger package images replace the DVD ones.
func TestExtractMediaFields_UpgradesDVDCoverToDigital(t *testing.T) {
	tests := []struct {
		name      string
		cover     string
		apiBody   string
		wantCover string
		wantCalls int
	}{
		{
			name:      "DVD cover upgraded to digital",
			cover:     "https://pics.dmm.co.jp/mono/movie/adult/sone042/sone042pl.jpg",
			apiBody:   sone042SearchBody,
			wantCover: sone042DigitalCover,
			wantCalls: 1,
		},
		{
			name:      "DVD-only title keeps DVD cover",
			cover:     "https://pics.dmm.co.jp/mono/movie/adult/118abf289/118abf289pl.jpg",
			apiBody:   `{"data":{"legacySearchPPV":{"result":{"contents":[]}}}}`,
			wantCover: "https://awsimgsrc.dmm.com/dig/mono/movie/118abf289/118abf289pl.jpg",
			wantCalls: 1,
		},
		{
			name:      "digital cover needs no lookup",
			cover:     "https://pics.dmm.co.jp/digital/video/sone00042/sone00042pl.jpg",
			wantCover: "https://awsimgsrc.dmm.com/dig/digital/video/sone00042/sone00042pl.jpg",
			wantCalls: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			s := newVideoSearchScraper(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost && r.URL.String() == videoSearchAPIURL {
					calls++
					return dmmFixtureResponse(r, http.StatusOK, tt.apiBody), nil
				}
				// Poster probes find no portrait poster.
				return dmmFixtureResponse(r, http.StatusNotFound, ""), nil
			}))
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html><head><meta property="og:image" content="` + tt.cover + `"></head><body></body></html>`))
			require.NoError(t, err)
			result := &models.ScraperResult{ID: "SONE-042"}
			if strings.Contains(tt.cover, "abf") {
				result.ID = "ABF-289"
			}

			s.extractMediaFields(context.Background(), result, doc, "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=x/", false, nil)

			assert.Equal(t, tt.wantCover, result.CoverURL)
			assert.Equal(t, tt.wantCover, result.PosterURL)
			assert.True(t, result.ShouldCropPoster)
			assert.Equal(t, tt.wantCalls, calls)
		})
	}
}
