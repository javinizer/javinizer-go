package dlgetchu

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

// dlgetchuSearchPage is the shape of a live /search/search_list.php page
// (trimmed): a sidebar ranking, the 検索結果 box holding the results, and a
// detailed-search box below it.
func dlgetchuSearchPage(results string) string {
	return `<html><body><table><tr>
<td class="m_main_l"><a href="https://dl.getchu.com/i/item4099999">Ranking #1</a></td>
<td class="m_main_c">
<table><tr><td class="waku_title_pro" align="left"><div>検索結果<br></div></td></tr>
<tr><td class="waku_main" align="center">` + results + `</td></tr></table>
<table><tr><td class="waku_title_pro" align="left"><div>商業作品｜詳細検索<br></div></td></tr>
<tr><td class="waku_main" align="center"><form action="/search/search_list.php"></form></td></tr></table>
</td>
<td class="m_main_r"><a href="/i/item4088888">Pickup</a></td>
</tr></table></body></html>`
}

func dlgetchuResult(itemID, title string) string {
	return fmt.Sprintf(`<table><tr>
<td><a href="https://dl.getchu.com/i/item%[1]s"><img src="/data/item_img/1/%[1]s/%[1]ssmall.jpg"></a></td>
<td><div><a href="https://dl.getchu.com/i/item%[1]s">%[2]s</a> (ブランド：<a href="https://dl.getchu.com/search/search_list.php?action=search&mode=search&brand_id=1">Brand</a>)</div></td>
</tr></table>`, itemID, title)
}

// dlgetchuIDGuardServer answers the keyword search with results, and any
// other page that takes search_keyword (the site's section top pages, which
// ignore it) with a new-arrivals list.
func dlgetchuIDGuardServer(t *testing.T, results string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch {
		case r.URL.Path == "/search/search_list.php" && r.URL.Query().Get("action") == "search":
			fmt.Fprint(w, dlgetchuSearchPage(results))
		case r.URL.Query().Has("search_keyword"):
			fmt.Fprint(w, `<html><body><div>新着作品</div><a href="/i/item4077777">New arrival</a></body></html>`)
		case strings.HasPrefix(r.URL.Path, "/i/item"):
			id := strings.TrimPrefix(r.URL.Path, "/i/item")
			fmt.Fprintf(w, `<html><head><meta property="og:title" content="Item %[1]s"></head><body><div>作品ID：%[1]s</div></body></html>`, id)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestSearchRejectsLinksThatAreNotTheRequestedTitle(t *testing.T) {
	for _, tc := range []struct {
		name    string
		results string
	}{
		{name: "no works found", results: `該当データがありません`},
		{name: "results name other titles", results: dlgetchuResult("4011111", "ABP-1234 another title") + dlgetchuResult("4022222", "Unrelated cosplay")},
		{name: "matching title links no item number", results: `<a href="/i/itemlegacy">ABP-123</a>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := dlgetchuIDGuardServer(t, tc.results)
			s := newScraper(testSettings(ts.URL), nil, models.FlareSolverrConfig{})
			result, err := s.Search(context.Background(), "ABP-123")
			require.Nil(t, result)
			scraperErr, ok := models.AsScraperError(err)
			require.True(t, ok, "want a scraper error, got %v", err)
			require.Equal(t, models.ScraperErrorKindNotFound, scraperErr.Kind)
		})
	}
}

func TestSearchTakesTheResultWhoseTitleCarriesTheRequestedID(t *testing.T) {
	ts := dlgetchuIDGuardServer(t, dlgetchuResult("4011111", "Unrelated cosplay")+dlgetchuResult("4022222", "【ABP-123】 Wanted title"))
	s := newScraper(testSettings(ts.URL), nil, models.FlareSolverrConfig{})
	result, err := s.Search(context.Background(), "ABP-123")
	require.NoError(t, err)
	require.Equal(t, "4022222", result.ID)
	require.Equal(t, ts.URL+"/i/item4022222", result.SourceURL)
}

func TestGetURLReportsTheDetailErrorWhenTheSearchPageIsMissing(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/i/item12345" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(ts.Close)
	s := newScraper(testSettings(ts.URL), nil, models.FlareSolverrConfig{})
	_, err := s.GetURL(context.Background(), "12345")
	scraperErr, ok := models.AsScraperError(err)
	require.True(t, ok, "want a scraper error, got %v", err)
	require.Equal(t, http.StatusServiceUnavailable, scraperErr.StatusCode)
}
