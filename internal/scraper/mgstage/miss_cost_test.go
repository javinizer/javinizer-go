package mgstage

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mgstageSite fakes www.mgstage.com: searches find nothing, product pages in
// products answer with their 品番, and any other product page redirects to
// the home page as MGStage does for unknown IDs.
type mgstageSite struct {
	mu       sync.Mutex
	products map[string]bool
	requests []string
}

func (f *mgstageSite) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req.URL.Path)
	f.mu.Unlock()
	resp := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader("<html></html>"))}
	if id, ok := strings.CutPrefix(req.URL.Path, "/product/product_detail/"); ok {
		id = strings.TrimSuffix(id, "/")
		if !f.products[id] {
			resp.StatusCode = http.StatusFound
			resp.Header.Set("Location", "https://www.mgstage.com/")
			return resp, nil
		}
		resp.Body = io.NopCloser(strings.NewReader(`<table><tr><th>品番：</th><td>` + id + `</td></tr></table>`))
	}
	return resp, nil
}

func newSiteScraper(t *testing.T, products ...string) (*scraper, *mgstageSite) {
	t.Helper()
	site := &mgstageSite{products: map[string]bool{}}
	for _, p := range products {
		site.products[p] = true
	}
	s := newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	s.client.SetTransport(site)
	s.productClient.SetTransport(site)
	return s, site
}

func TestGetURL_MissCost(t *testing.T) {
	s, site := newSiteScraper(t)

	_, err := s.getURLCtx(context.Background(), "EBWH-189")

	se, ok := models.AsScraperError(err)
	require.True(t, ok, "error %v", err)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
	want := []string{"/search/cSearch.php", "/product/product_detail/EBWH-189/"}
	for _, prefix := range expandMGStagePrefixes("EBWH", "189") {
		want = append(want, "/product/product_detail/"+prefix+"/")
	}
	assert.Equal(t, want, site.requests, "one search, then only product pages; redirects to the home page are not followed")
}

func TestGetURL_GuessedPrefixHit(t *testing.T) {
	s, site := newSiteScraper(t, "259LUXU-1500")

	got, err := s.getURLCtx(context.Background(), "LUXU-1500")

	require.NoError(t, err)
	assert.Equal(t, "https://www.mgstage.com/product/product_detail/259LUXU-1500/", got)
	assert.NotContains(t, site.requests, "/", "the home page is never downloaded")
}

func TestCheckDirectURL_DefaultsToPageClient(t *testing.T) {
	site := &mgstageSite{products: map[string]bool{"SIRO-5615": true}}
	s, _ := newSiteScraper(t)
	s.productClient = nil
	s.client = resty.New().SetTransport(site)

	assert.True(t, s.checkDirectURL(context.Background(), "https://www.mgstage.com/product/product_detail/SIRO-5615/"))
}
