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
		{name: "ARS-123 rejects STARS-123", requested: "ARS-123", listed: []string{"STARS-123"}},
		{name: "MIX-100 rejects AMIX-100", requested: "MIX-100", listed: []string{"AMIX-100"}},
		{name: "S2M-055 rejects S2M-056", requested: "S2M-055", listed: []string{"S2M-056"}},
		{name: "S2M-055 rejects S2MBD-055", requested: "S2M-055", listed: []string{"S2MBD-055"}},
		{name: "n1234 rejects n1235", requested: "n1234", listed: []string{"n1235"}},
		{name: "10mu_020326_01 rejects 10mu_020326_02", requested: "10mu_020326_01", listed: []string{"10mu_020326_02"}},
		{name: "10mu_020326_01 rejects 1pon_020326_01", requested: "10mu_020326_01", listed: []string{"1pon_020326_01"}},
		{name: "ambiguous prefix tie rejects", requested: "LUXU-1500", listed: []string{"259LUXU-1500", "300LUXU-1500"}},
		{name: "IPX-535 rejects IPX-535HD suffix mismatch", requested: "IPX-535", listed: []string{"IPX-535HD"}},
		{name: "unparsed numeric query rejects other title", requested: "12345", listed: []string{"ABC-999"}},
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

func TestSearchMatchesValidIDFormats(t *testing.T) {
	for _, tc := range []struct {
		name      string
		requested string
		listed    []string
		wantID    string
		wantIndex int
	}{
		{name: "S2M-055", requested: "S2M-055", listed: []string{"S2M-056", "S2M-055"}, wantID: "S2M-055", wantIndex: 1},
		{name: "S2MBD-012", requested: "S2MBD-012", listed: []string{"S2MBD-012"}, wantID: "S2MBD-012", wantIndex: 0},
		{name: "MCB3DBD-25", requested: "MCB3DBD-25", listed: []string{"MCB3DBD-25"}, wantID: "MCB3DBD-25", wantIndex: 0},
		{name: "CW3D2BD-12", requested: "CW3D2BD-12", listed: []string{"CW3D2BD-12"}, wantID: "CW3D2BD-12", wantIndex: 0},
		{name: "n1234 exact", requested: "n1234", listed: []string{"n1235", "n1234"}, wantID: "N1234", wantIndex: 1},
		{name: "n1234 uppercase page", requested: "n1234", listed: []string{"N1234"}, wantID: "N1234", wantIndex: 0},
		{name: "N1234 zero-padded page", requested: "N1234", listed: []string{"n01234"}, wantID: "N01234", wantIndex: 0},
		{name: "10mu_020326_01", requested: "10mu_020326_01", listed: []string{"10mu_020326_02", "10mu_020326_01"}, wantID: "10MU-020326-01", wantIndex: 1},
		{name: "10mu_020326_01 hyphenated page", requested: "10mu_020326_01", listed: []string{"10MU-020326-01"}, wantID: "10MU-020326-01", wantIndex: 0},
		{name: "pacopa_020326_123", requested: "pacopa_020326_123", listed: []string{"pacopa_020326_123"}, wantID: "PACOPA-020326-123", wantIndex: 0},
		{name: "heyzo_hd_1234", requested: "heyzo_hd_1234", listed: []string{"heyzo_hd_1234"}, wantID: "HEYZO-HD-1234", wantIndex: 0},
		{name: "IPX-535", requested: "IPX-535", listed: []string{"IPX-535"}, wantID: "IPX-535", wantIndex: 0},
		{name: "IPX-535 zero-padded page", requested: "IPX-535", listed: []string{"IPX-00535"}, wantID: "IPX-00535", wantIndex: 0},
		{name: "SKYHD-123", requested: "SKYHD-123", listed: []string{"SKYHD-123"}, wantID: "SKYHD-123", wantIndex: 0},
		{name: "HEYZO-1234", requested: "HEYZO-1234", listed: []string{"HEYZO-1234"}, wantID: "HEYZO-1234", wantIndex: 0},
		{name: "1pon_020326_001", requested: "1pon_020326_001", listed: []string{"1PON-020326-001"}, wantID: "1PON-020326-001", wantIndex: 0},
		{name: "carib_020326_001", requested: "carib_020326_001", listed: []string{"CARIB-020326-001"}, wantID: "CARIB-020326-001", wantIndex: 0},
		{name: "050419_844-1pon-1080p", requested: "050419_844-1pon-1080p", listed: []string{"1PON-050419-844"}, wantID: "1PON-050419-844", wantIndex: 0},
		{name: "021226_001-carib-720p", requested: "021226_001-carib-720p", listed: []string{"CARIB-021226-001"}, wantID: "CARIB-021226-001", wantIndex: 0},
		{name: "259LUXU-1500 exact page", requested: "259LUXU-1500", listed: []string{"ABC-999", "259LUXU-1500"}, wantID: "259LUXU-1500", wantIndex: 1},
		{name: "259LUXU-1500 prefers exact over unprefixed", requested: "259LUXU-1500", listed: []string{"LUXU-1500", "259LUXU-1500"}, wantID: "259LUXU-1500", wantIndex: 1},
		{name: "259LUXU-1500 accepts unprefixed page", requested: "259LUXU-1500", listed: []string{"ABC-999", "LUXU-1500"}, wantID: "LUXU-1500", wantIndex: 1},
		{name: "LUXU-1500 accepts prefixed page", requested: "LUXU-1500", listed: []string{"ABC-999", "259LUXU-1500"}, wantID: "259LUXU-1500", wantIndex: 1},
		{name: "dl-IPX-123", requested: "dl-IPX-123", listed: []string{"IPX-123"}, wantID: "IPX-123", wantIndex: 0},
		{name: "IPX-123 against dl-IPX-123 page", requested: "IPX-123", listed: []string{"dl-IPX-123"}, wantID: "IPX-123", wantIndex: 0},
		{name: "st_SSIS-001", requested: "st_SSIS-001", listed: []string{"SSIS-001"}, wantID: "SSIS-001", wantIndex: 0},
		{name: "DL_CWPBD-163", requested: "DL_CWPBD-163", listed: []string{"CWPBD-163"}, wantID: "CWPBD-163", wantIndex: 0},
		{name: "CWPBD-163 against DL_CWPBD-163 page", requested: "CWPBD-163", listed: []string{"DL_CWPBD-163"}, wantID: "CWPBD-163", wantIndex: 0},
		{name: "IPX-535HD exact", requested: "IPX-535HD", listed: []string{"IPX-535", "IPX-535HD"}, wantID: "IPX-535HD", wantIndex: 1},
		{name: "IPX-535H matches IPX-535HD page", requested: "IPX-535H", listed: []string{"IPX-535HD"}, wantID: "IPX-535HD", wantIndex: 0},
		{name: "PBD-123 over earlier CWPBD-123", requested: "PBD-123", listed: []string{"CWPBD-123", "PBD-123"}, wantID: "PBD-123", wantIndex: 1},
		{name: "ST-001 studio series", requested: "ST-001", listed: []string{"ST-001"}, wantID: "ST-001", wantIndex: 0},
		{name: "DL-123 studio series", requested: "DL-123", listed: []string{"DL-123"}, wantID: "DL-123", wantIndex: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newAVEHTTPTScraper(aveIDGuardServer(t, tc.listed...), true)
			result, err := s.Search(context.Background(), tc.requested)
			require.NoError(t, err)
			require.Equal(t, tc.wantID, result.ID)
			wantPath := fmt.Sprintf("/ppv/detail/%d/", 1000+tc.wantIndex)
			require.True(t, strings.Contains(result.SourceURL, wantPath), "got %s, want %s", result.SourceURL, wantPath)
		})
	}
}

func TestResolveSearchQueryDoesNotRewriteOtherStudiosToOnePondo(t *testing.T) {
	settings := testSettings(true)
	s := newScraper(&settings, nil, models.FlareSolverrConfig{})

	for _, input := range []string{"pacopa_020326_123", "10mu_020326_123", "muramura_020326_123"} {
		got, ok := s.ResolveSearchQuery(input)
		require.False(t, ok, "input %s should not rewrite to 1pon, got %q", input, got)
		require.Empty(t, got)
	}
}
