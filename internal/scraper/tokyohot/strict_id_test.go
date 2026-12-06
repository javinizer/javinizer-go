package tokyohot

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A live n1234 page links the jacket, shows recommended products' list
// thumbnails as <img>, and has its own frame as the player poster.
const detailWithRecommendations = `<html><body>
<a href="https://my.cdn.tokyo-hot.com/media/n1234/jacket/n1234.jpg"><img src="https://my.cdn.tokyo-hot.com/static/images/package.png"></a>
<video poster="https://my.cdn.tokyo-hot.com/media/n1234/list_image/n1234_1280_720/820x462_default.jpg"></video>
<ul class="list"><li><a href="/product/ma0508/"><img src="https://my.cdn.tokyo-hot.com/media/ma0508/list_image/20180819171747/460x268_default.jpg"></a></li></ul>
</body></html>`

func TestExtractCoverURL_UsesOwnImages(t *testing.T) {
	tests := []struct{ name, html, want string }{
		{name: "linked jacket", html: detailWithRecommendations, want: "https://my.cdn.tokyo-hot.com/media/n1234/jacket/n1234.jpg"},
		{name: "player poster before recommendations", html: strings.Replace(detailWithRecommendations, "/jacket/n1234.jpg", "/other.jpg", 1), want: "https://my.cdn.tokyo-hot.com/media/n1234/list_image/n1234_1280_720/820x462_default.jpg"},
		{name: "sample player poster", html: `<div class="sample-player-shell" data-sample-player data-poster="https://my.cdn.tokyo-hot.com/media/k1454/list_image/1280_720/820x462_default.jpg"></div>
<meta property="og:image" content="https://my.cdn.tokyo-hot.com/static/images/social.png">`, want: "https://my.cdn.tokyo-hot.com/media/k1454/list_image/1280_720/820x462_default.jpg"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(tt.html))
			require.NoError(t, err)
			assert.Equal(t, tt.want, extractCoverURL(doc, "https://www.tokyo-hot.com"))
		})
	}
}

func TestSearch_RejectsPageForAnotherTitle(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/product/" {
			_, _ = fmt.Fprint(w, `<a href="/product/bks016/">(作品番号: BKS-016)</a>`)
			return
		}
		_, _ = fmt.Fprint(w, `<html><head><title>Other | Tokyo-Hot</title></head><body><dl class="info"><dt>作品番号</dt><dd>shima0455</dd></dl></body></html>`)
	}))
	defer server.Close()
	s := newScraper(testSettings(server.URL), nil, models.FlareSolverrConfig{})

	result, err := s.Search(context.Background(), "BKS-016")

	require.Nil(t, result)
	se, ok := models.AsScraperError(err)
	require.True(t, ok, "error %v", err)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
}

// From a live search for n1234: the clear-search chip names the query, and
// another card's title carries a Latin token.
const searchN1234 = `<a href="/product/?lang=ja">n1234 ×</a>
<a href="/product/?vendor=VR3000">VR3000</a>
<a href="/product/n1749/"><div class="title">東熱激情 OL 特集part12</div><div class="actor">(作品番号: n1749)</div></a>
<a href="/product/n1234/"><div class="title">美脚美少女</div><div class="actor">(作品番号: n1234)</div></a>`

func TestGetURL_MatchesProductCardsOnly(t *testing.T) {
	tests := []struct{ name, html, id, want string }{
		{name: "real card behind the search chip", html: searchN1234, id: "n1234", want: "/product/n1234/"},
		{name: "number only in the card text", html: `<a href="/product/98765/">(作品番号: BKS-016)</a>`, id: "BKS-016", want: "/product/98765/"},
		{name: "label in any case", html: `<a href="/product/98766/">(product id: BKS-017)</a>`, id: "BKS-017", want: "/product/98766/"},
		{name: "chip alone is not a product", html: `<a href="/product/?lang=ja">BKS-016 ×</a>`, id: "BKS-016"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprint(w, tt.html)
			}))
			defer server.Close()
			s := newScraper(testSettings(server.URL), nil, models.FlareSolverrConfig{})

			got, err := s.GetURL(context.Background(), tt.id)

			if tt.want == "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, got, server.URL+tt.want)
		})
	}
}

// The page's product ID is compared in full: the generic ID pattern would
// cut T28-623 to T28 and reject the requested page.
func TestSearch_ComparesFullProductID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/product/" {
			_, _ = fmt.Fprint(w, `<a href="/product/t28623/">(作品番号: T28-623)</a>`)
			return
		}
		_, _ = fmt.Fprint(w, `<html><head><title>Title | Tokyo-Hot</title></head><body><dl class="info"><dt>作品番号</dt><dd>T28-623</dd></dl></body></html>`)
	}))
	defer server.Close()
	s := newScraper(testSettings(server.URL), nil, models.FlareSolverrConfig{})

	result, err := s.Search(context.Background(), "T28-623")

	require.NoError(t, err)
	require.NotNil(t, result)
}
