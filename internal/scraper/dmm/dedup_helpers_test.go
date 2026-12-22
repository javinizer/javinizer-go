package dmm

import (
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractMP4FromSnippetEdgeCases(t *testing.T) {
	assert.Equal(t, "", extractMP4FromSnippet("no url here", `"'`))
	assert.Equal(t, "", extractMP4FromSnippet("https://example.com/no-stop-char.mp4", `"'`))
	assert.Equal(t, "", extractMP4FromSnippet(`"https://example.com/not-video.jpg"`, `"`))
	assert.Equal(t, "https://example.com/sample.mp4", extractMP4FromSnippet(`"https:\/\/example.com\/sample.mp4"`, `"`))
}

func TestExtractRatingNewSiteIndependentFields(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html><head><script type="application/ld+json">{"aggregateRating":{"ratingValue":"4.5","ratingCount":200}}</script></head></html>`))
	require.NoError(t, err)
	rating, votes := (&scraper{}).extractRatingNewSite(doc)
	assert.Equal(t, 0.0, rating)
	assert.Equal(t, 200, votes)
	res := &models.ScraperResult{}
	(&scraper{}).extractIdentifiers(res, doc, "https://www.dmm.co.jp/no-cid/", false)
	assert.Empty(t, res.ContentID)
}
