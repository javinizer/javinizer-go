package javlibrary

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
)

// TestSearchNeverReturnsAnotherTitle drives Search against a fake JavLibrary
// whose keyword search does not hold the requested ID: the scraper must
// report not found instead of returning the metadata of a neighbouring title.
func TestSearchNeverReturnsAnotherTitle(t *testing.T) {
	detail := func(id string) string {
		return buildJLDetailHTML(id, "Title of "+id, "2024-01-15", "120", "", "", "", "", "", nil, nil)
	}
	cards := func(ids ...string) string {
		var b strings.Builder
		for _, id := range ids {
			fmt.Fprintf(&b, `<div class="video" id="vid_%s"><div class="id">%s</div></div>`, strings.ToLower(strings.ReplaceAll(id, "-", "")), id)
		}
		return "<html><body>" + b.String() + "</body></html>"
	}

	tests := []struct {
		name   string
		query  string
		search string            // keyword search response
		pages  map[string]string // ?v= value -> detail page
		wantID string            // "" means not found
	}{
		{
			name:   "results only hold longer numbers",
			query:  "ABC-12",
			search: cards("ABC-120", "ABC-121"),
			pages:  map[string]string{"abc120": detail("ABC-120"), "abc121": detail("ABC-121")},
		},
		{
			name:   "zero-padded result still matches",
			query:  "ABC-12",
			search: cards("ABC-120", "ABC-012"),
			pages:  map[string]string{"abc120": detail("ABC-120"), "abc012": detail("ABC-012")},
			wantID: "ABC-012",
		},
		{
			name:   "search lands on another title's detail page",
			query:  "ABC-12",
			search: detail("ABC-120"),
		},
		{
			name:   "legacy link leads to another title",
			query:  "ABC-12",
			search: `<html><body><a href="?v=abc120">ABC-120</a></body></html>`,
			pages:  map[string]string{"abc120": detail("ABC-120")},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "vl_searchbyid") {
					fmt.Fprint(w, tt.search)
					return
				}
				page, ok := tt.pages[r.URL.Query().Get("v")]
				if !ok {
					http.NotFound(w, r)
					return
				}
				fmt.Fprint(w, page)
			}))
			defer ts.Close()

			result, err := newJLHTTPTScraper(ts, true).Search(t.Context(), tt.query)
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
