package javdb

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
)

// TestSearchNeverReturnsAnotherTitle drives Search against a fake JavDB
// whose search does not hold the requested ID: the scraper must report not
// found instead of returning the metadata of a neighbouring title.
func TestSearchNeverReturnsAnotherTitle(t *testing.T) {
	const search = "https://javdb.test/search?q=ABC-12&f=all"
	tests := []struct {
		name      string
		responses map[string]string
		wantID    string // "" means not found
	}{
		{
			name: "lone card names a longer number",
			responses: map[string]string{
				search:                        remasterSearchPage("ABC-123"),
				"https://javdb.test/v/abc123": remasterDetailPage("ABC-123"),
			},
		},
		{
			name: "matching card serves another title's page",
			responses: map[string]string{
				search:                       remasterSearchPage("ABC-12"),
				"https://javdb.test/v/abc12": remasterDetailPage("ABC-123"),
			},
		},
		{
			name: "zero-padded lone card still matches",
			responses: map[string]string{
				search:                        remasterSearchPage("ABC-012"),
				"https://javdb.test/v/abc012": remasterDetailPage("ABC-012"),
			},
			wantID: "ABC-012",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := newMarkerTestScraper(tt.responses).Search(t.Context(), "ABC-12")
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
