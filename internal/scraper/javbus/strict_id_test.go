package javbus

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFindDetailURL_StrictIDs(t *testing.T) {
	const base = "https://www.javbus.com"
	card := func(id string) string {
		return `<a class="movie-box" href="/` + id + `" title="` + id + ` title"><date>` + id + `</date></a>`
	}
	tests := []struct {
		name, html, id, want string
	}{
		{name: "newer longer label listed first", html: card("ABF-342") + card("BF-342"), id: "BF-342", want: base + "/BF-342"},
		{name: "longer label only", html: card("ABF-342"), id: "BF-342"},
		{name: "number inside a longer number", html: card("259LUXU-1593"), id: "259LUXU-593"},
		{name: "bare number", html: card("ADN-823"), id: "82"},
		{name: "zero padding and case", html: card("ABP-001"), id: "abp1", want: base + "/ABP-001"},
		{name: "ID only in the link", html: `<a class="movie-box" href="/ja/SSIS-200/"></a>`, id: "SSIS-200", want: base + "/ja/SSIS-200/"},
		{name: "link with a query", html: `<a class="movie-box" href="/ja/SSIS-200?from=search#top"></a>`, id: "SSIS-200", want: base + "/ja/SSIS-200?from=search#top"},
		{name: "unparseable link", html: `<a class="movie-box" href="%zz"></a>`, id: "SSIS-200"},
		{name: "exact beats an earlier listing without the prefix", html: card("LUXU-1500") + card("259LUXU-1500"), id: "259LUXU-1500", want: base + "/259LUXU-1500"},
		{name: "two label prefixes are ambiguous", html: card("259LUXU-1500") + card("300LUXU-1500"), id: "LUXU-1500"},
		{name: "HD remaster written as the matcher folds it", html: card("IPX-535HD"), id: "IPX-535H", want: base + "/IPX-535HD"},
		{name: "remaster is another release", html: card("IPX-535HD"), id: "IPX-535"},
	}
	s := &scraper{BaseScraper: scraperutil.BaseScraper{BaseURL: base}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, s.findDetailURL(tt.html, base, tt.id))
		})
	}
}

func TestSearch_RejectsDetailPageForAnotherTitle(t *testing.T) {
	const baseURL = "https://www.javbus.org"
	settings := models.ScraperSettings{Enabled: true, Language: "ja", BaseURL: baseURL}
	s := newScraper(&settings, nil, models.FlareSolverrConfig{})
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	// The search card names the request, but the page behind it is another title.
	s.Client.SetTransport(&javbusRoundTripper{responses: map[string]string{
		baseURL + "/search/BF-342&type=0&parent=uc": `<a class="movie-box" href="/BF-342"><date>BF-342</date></a>`,
		baseURL + "/ja/BF-342": `<html><head><title>ABF-342 Other - JavBus</title></head><body>` +
			`<p><span class="header">識別碼:</span> <span>ABF-342</span></p></body></html>`,
	}})

	result, err := s.Search(context.Background(), "BF-342")

	require.Nil(t, result)
	se, ok := models.AsScraperError(err)
	require.True(t, ok, "error %v", err)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
}
