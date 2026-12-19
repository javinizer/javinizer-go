package jav321

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPreferPrefixedVideoPathID(t *testing.T) {
	tests := []struct {
		name      string
		sourceURL string
		pageID    string
		want      string
	}{
		{"empty page ID", "https://www.jav321.com/video/261ara-193", "", ""},
		{"already prefixed page ID", "https://www.jav321.com/video/261ara-193", "261ARA-193", "261ARA-193"},
		{"invalid source URL", "://bad", "ARA-193", "ARA-193"},
		{"non video path", "https://www.jav321.com/other/261ara-193", "ARA-193", "ARA-193"},
		{"compact DMM path without hyphen", "https://jp.jav321.com/video/118abf00342", "ABF-342", "ABF-342"},
		{"hyphenated path without numeric prefix", "https://jp.jav321.com/video/ara-193", "ARA-193", "ARA-193"},
		{"conflicting page ID", "https://www.jav321.com/video/261ara-193", "OTHER-999", "OTHER-999"},
		{"suffix differs", "https://www.jav321.com/video/261ara-193", "ARA-193Z", "ARA-193Z"},
		{"preserves studio prefix from URL path", "https://www.jav321.com/video/261ara-193", "ARA-193", "261ARA-193"},
		{"preserves studio prefix with trailing slash", "https://en.jav321.com/video/261ara-308/", "ARA-308", "261ARA-308"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, preferPrefixedVideoPathID(tc.sourceURL, tc.pageID))
		})
	}
}

func TestScrapeURL_PreservesPrefixedVideoPathID(t *testing.T) {
	const raw = "https://www.jav321.com/video/261ara-193"
	client := resty.New().SetTransport(offlineFixtureTransport(func(req *http.Request) (*http.Response, error) {
		body := `<html><body><div class="panel-heading"><h3>Riri-chan ara-193</h3></div><b>品番</b>: ara-193<br></body></html>`
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/html; charset=UTF-8"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	}))
	s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: client, RateLimiter: ratelimit.NewLimiter(0)}}

	got, err := s.ScrapeURL(context.Background(), raw)
	require.NoError(t, err)
	assert.Equal(t, "261ARA-193", got.ID)
	assert.Equal(t, "261ARA-193", got.ContentID)
	assert.Equal(t, "Riri-chan", got.Title)
}

func TestSearch_PreservesPrefixedVideoPathID(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			http.Redirect(w, r, server.URL+"/video/261ara-193", http.StatusFound)
			return
		}
		_, _ = fmt.Fprint(w, `<html><body><div class="panel-heading"><h3>Riri-chan</h3></div><b>品番</b>: ara-193<br></body></html>`)
	}))
	defer server.Close()

	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: server.URL}, nil, models.FlareSolverrConfig{})
	got, err := s.Search(context.Background(), "261ARA-193")
	require.NoError(t, err)
	assert.Equal(t, "261ARA-193", got.ID)
	assert.Equal(t, "261ARA-193", got.ContentID)
}
