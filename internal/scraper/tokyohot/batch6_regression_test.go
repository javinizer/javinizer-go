package tokyohot

import (
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBatch6_ExtractIDScopesToPathAndSupportsDigitPrefixAndSuffix(t *testing.T) {
	assert.Equal(t, "T28-623", extractID("T28-623"))
	assert.Equal(t, "300MIUM-123", extractID("300MIUM-123"))
	assert.Equal(t, "IPX-535HD", extractID("IPX-535HD"))
	assert.Equal(t, "N1234", extractID("https://www2.tokyo-hot.com/product/n1234/"))
	assert.Equal(t, "", extractID("https://www2.tokyo-hot.com/product/"))
}

func TestBatch6_ParseDetailPageDoesNotLeakGenreIntoSeries(t *testing.T) {
	html := `<html><head><title>Sample | Tokyo-Hot</title></head><body>
		<dl class="info">
			<dt>Product ID</dt><dd>n1234</dd>
			<dt>Genre</dt><dd><a href="/product/?type=genre&filter=creampie">Creampie</a></dd>
		</dl>
	</body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)

	res := ParseHTML(doc, "https://www2.tokyo-hot.com/product/n1234/", "en")
	assert.Equal(t, "N1234", res.ID)
	assert.Equal(t, "", res.Series)
	assert.Contains(t, res.Genres, "Creampie")
}
