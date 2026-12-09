package javdb

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
)

type detailCountingRoundTripper struct {
	base           http.RoundTripper
	detailRequests atomic.Int32
}

func (rt *detailCountingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.HasPrefix(req.URL.Path, "/v/") {
		rt.detailRequests.Add(1)
	}
	return rt.base.RoundTrip(req)
}

func TestSearchNeverReturnsAnotherTitle(t *testing.T) {
	const searchABC12 = "https://javdb.test/search?q=ABC-12&f=all"
	const detailWithoutID = `<html><body>
		<h2 class="title is-4">Wrong Movie Without Published ID</h2>
		<div class="movie-panel-info">
			<div class="panel-block"><strong>日期:</strong><span class="value">2024-01-02</span></div>
		</div>
	</body></html>`
	const blankUIDSearch = `<html><body><div class="movie-list"><div class="item"><a href="/v/blank"><div class="video-title">Some Title</div></a></div></div></body></html>`

	tests := []struct {
		name           string
		query          string
		responses      map[string]string
		wantID         string
		wantDetailReqs int32
	}{
		{
			name:  "lone card names a longer number",
			query: "ABC-12",
			responses: map[string]string{
				searchABC12:                   remasterSearchPage("ABC-123"),
				"https://javdb.test/v/abc123": remasterDetailPage("ABC-123"),
			},
			wantDetailReqs: 0,
		},
		{
			name:  "lone card with conflicting uid rejected even when detail omits id",
			query: "ABC-12",
			responses: map[string]string{
				searchABC12:                   remasterSearchPage("ABC-123"),
				"https://javdb.test/v/abc123": detailWithoutID,
			},
			wantDetailReqs: 0,
		},
		{
			name:  "matching card serves another title's page",
			query: "ABC-12",
			responses: map[string]string{
				searchABC12:                  remasterSearchPage("ABC-12"),
				"https://javdb.test/v/abc12": remasterDetailPage("ABC-123"),
			},
			wantDetailReqs: 1,
		},
		{
			name:  "blank uid lone card serves another title's page",
			query: "ABC-12",
			responses: map[string]string{
				searchABC12:                  blankUIDSearch,
				"https://javdb.test/v/blank": remasterDetailPage("ABC-123"),
			},
			wantDetailReqs: 1,
		},
		{
			name:  "zero-padded lone card still matches",
			query: "ABC-12",
			responses: map[string]string{
				searchABC12:                   remasterSearchPage("ABC-012"),
				"https://javdb.test/v/abc012": remasterDetailPage("ABC-012"),
			},
			wantID:         "ABC-012",
			wantDetailReqs: 1,
		},
		{
			name:  "variant suffix lone card still matches",
			query: "EYAN-172",
			responses: map[string]string{
				"https://javdb.test/search?q=EYAN-172&f=all": remasterSearchPage("EYAN-172Z"),
				"https://javdb.test/v/eyan172z":              remasterDetailPage("EYAN-172Z"),
			},
			wantID:         "EYAN-172Z",
			wantDetailReqs: 1,
		},
		{
			name:  "prefixed lone card falls back when non-conflicting",
			query: "LUXU-1500",
			responses: map[string]string{
				"https://javdb.test/search?q=LUXU-1500&f=all": remasterSearchPage("259LUXU-1500"),
				"https://javdb.test/v/259luxu1500":            remasterDetailPage("259LUXU-1500"),
			},
			wantID:         "259LUXU-1500",
			wantDetailReqs: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := &detailCountingRoundTripper{base: &staticRoundTripper{responses: tt.responses}}
			s := newMarkerTestScraper(tt.responses)
			s.client.SetTransport(rt)

			result, err := s.Search(t.Context(), tt.query)
			require.Equal(t, tt.wantDetailReqs, rt.detailRequests.Load())
			if tt.wantID != "" {
				require.NoError(t, err)
				require.Equal(t, tt.wantID, result.ID)
				return
			}
			var notFound *models.ScraperError
			require.ErrorAs(t, err, &notFound, "got result %+v", result)
			require.Equal(t, models.ScraperErrorKindNotFound, notFound.Kind)
		})
	}
}
