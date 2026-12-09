package dmm

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/stretchr/testify/require"
)

// TestSearchNeverReturnsAnotherTitle drives Search for BF-342 against a fake
// DMM whose search also lists ABF-342 (cid 118abf00342, which contains
// bf00342): the scraper must return BF-342's page, or not found when only
// ABF-342 is listed, never ABF-342's metadata.
func TestSearchNeverReturnsAnotherTitle(t *testing.T) {
	abf := "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=118abf00342/"
	bf := "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=bf00342/"
	pages := map[string]string{
		abf: `<html><body><h1 id="title" class="item">ABF-342 title</h1></body></html>`,
		bf:  `<html><body><h1 id="title" class="item">BF-342 title</h1></body></html>`,
	}
	tests := []struct {
		name      string
		listed    []string
		wantTitle string // "" means not found
	}{
		{name: "both listed", listed: []string{abf, bf}, wantTitle: "BF-342 title"},
		{name: "only the longer series listed", listed: []string{abf}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := newDMMTestRepo(t)
			require.NoError(t, repo.Create(t.Context(), &models.ContentIDMapping{SearchID: "BF-342", ContentID: "bf00342", Source: "dmm"}))
			s := &scraper{enabled: true, contentIDRepo: repo, rateLimiter: ratelimit.NewLimiter(0)}
			s.client = resty.New().SetTransport(dmmFixtureTransport(func(req *http.Request) (*http.Response, error) {
				status, body := http.StatusNotFound, ""
				if strings.Contains(req.URL.Path, "/search/") {
					status = http.StatusOK
					for _, u := range tt.listed {
						body += `<a href="` + u + `">result</a>`
					}
				} else if slices.Contains(tt.listed, req.URL.String()) {
					status, body = http.StatusOK, pages[req.URL.String()]
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			}))

			result, err := s.Search(t.Context(), "BF-342")
			if tt.wantTitle != "" {
				require.NoError(t, err)
				require.Equal(t, tt.wantTitle, result.Title)
				return
			}
			var notFound *models.ScraperError
			require.ErrorAs(t, err, &notFound, "got result %+v", result)
			require.Equal(t, models.ScraperErrorKindNotFound, notFound.Kind)
		})
	}
}
