package r18dev

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
)

// TestSearchNormalizedFallbackNeverReturnsAnotherTitle drives Search to its
// last step, the combined= lookup built from the query spelling, against a
// fake r18.dev that answers it with another title: the scraper must report
// not found instead of returning that title's metadata.
func TestSearchNormalizedFallbackNeverReturnsAnotherTitle(t *testing.T) {
	tests := []struct {
		name   string
		dvdID  string // dvd_id of the movie served for combined=abc12
		wantID string // "" means not found
	}{
		{name: "longer number", dvdID: "ABC-123"},
		{name: "zero-padded number", dvdID: "ABC-012", wantID: "ABC-012"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/combined=abc12/json") {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				cid := strings.ToLower(strings.ReplaceAll(tt.dvdID, "-", "00"))
				_, _ = w.Write([]byte(`{"dvd_id":"` + tt.dvdID + `","content_id":"` + cid + `","title_en":"Title of ` + tt.dvdID + `"}`))
			}))
			defer server.Close()

			result, err := newR18TestScraper(server, true, "en").Search(t.Context(), "ABC-12")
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
