package aventertainment

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
)

// aveIDGuardServer serves a search page listing the given detail pages in
// order; each detail page states its product ID in the info block.
func aveIDGuardServer(t *testing.T, detailIDs ...string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		if r.URL.Path == "/ppv/search" {
			for i := range detailIDs {
				fmt.Fprintf(w, `<a href="/ppv/detail/%d/">result</a>`, 1000+i)
			}
			return
		}
		for i, id := range detailIDs {
			if r.URL.Path == fmt.Sprintf("/ppv/detail/%d/", 1000+i) {
				fmt.Fprint(w, buildAVEDetailHTML(id, "Title of "+id, "01/15/2024", "60 min", "Studio", "Desc", nil, nil))
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestSearchRejectsResultsForOtherTitles(t *testing.T) {
	for _, tc := range []struct {
		name      string
		requested string
		listed    []string
	}{
		{name: "only result is another title", requested: "ABC-123", listed: []string{"ABC-999"}},
		{name: "only result has a longer series", requested: "PBD-123", listed: []string{"CWPBD-123"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newAVEHTTPTScraper(aveIDGuardServer(t, tc.listed...), true)
			result, err := s.Search(context.Background(), tc.requested)
			require.Nil(t, result)
			scraperErr, ok := models.AsScraperError(err)
			require.True(t, ok, "want a scraper error, got %v", err)
			require.Equal(t, models.ScraperErrorKindNotFound, scraperErr.Kind)
		})
	}
}

func TestSearchPicksTheRequestedTitleOverAnEarlierSuffixMatch(t *testing.T) {
	s := newAVEHTTPTScraper(aveIDGuardServer(t, "CWPBD-123", "PBD-123"), true)
	result, err := s.Search(context.Background(), "PBD-123")
	require.NoError(t, err)
	require.Equal(t, "PBD-123", result.ID)
	require.True(t, strings.Contains(result.SourceURL, "/ppv/detail/1001/"), result.SourceURL)
}

func TestSearchAcceptsAPageThatOmitsTheLabelPrefix(t *testing.T) {
	s := newAVEHTTPTScraper(aveIDGuardServer(t, "ABC-999", "LUXU-1500"), true)
	result, err := s.Search(context.Background(), "259LUXU-1500")
	require.NoError(t, err)
	require.Equal(t, "LUXU-1500", result.ID)
	require.True(t, strings.Contains(result.SourceURL, "/ppv/detail/1001/"), result.SourceURL)
}
