package jav321

import (
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBatch6_ExtractLabeledAnchorValueBoundedBeforeBR(t *testing.T) {
	html := `<b>メーカー</b>: <a href="/maker/1">IdeaPocket</a><br>
		<b>シリーズ</b>: <br>
		<b>出演者</b>: <a href="/star/1">Momo Sakura</a><br>`
	assert.Equal(t, "IdeaPocket", extractLabeledAnchorValue(html, []string{"メーカー"}))
	assert.Equal(t, "", extractLabeledAnchorValue(html, []string{"シリーズ"}))
}

func TestBatch6_ExtractIDAndStripTitleIDAndParentheses(t *testing.T) {
	assert.Equal(t, "T28-623", extractID("T28-623"))
	assert.Equal(t, "300MIUM-123", extractID("300MIUM-123"))
	assert.Equal(t, "IPX-535HD", extractID("IPX-535HD"))
	assert.Equal(t, "DV-818AI", extractID("DV-818AI"))
	assert.Equal(t, "T28-623", extractID("https://www2.jav321.com/video/t28-623"))
	assert.Equal(t, "", extractID("https://www2.jav321.com/"))

	assert.Equal(t, "H90 Busty Part1 S1", stripTrailingID("H90 Busty Part1 S1 T28-623"))
	assert.Equal(t, "H90 Busty Part1 S1", stripTrailingID("IPX-535HD H90 Busty Part1 S1"))
	assert.Equal(t, "H90 Busty Part1 S1", stripTitleID("H90 Busty Part1 S1 ipx535", "IPX535"))

	html := `<html><body>
		<div class="panel-heading"><h3>H90 Busty Part1 S1 T28-623</h3></div>
		<div><b>品番</b>: T28-623<br><b>出演者</b>: <a href="/star/1">桜もも（別名）</a><br></div>
	</body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)

	res := ParseHTML(doc, "https://jp.jav321.com/video/t28623")
	assert.Equal(t, "T28-623", res.ID)
	assert.Equal(t, "H90 Busty Part1 S1", res.Title)
	require.Len(t, res.Actresses, 1)
	assert.Equal(t, "桜もも(別名)", res.Actresses[0].JapaneseName)

	noLabelDoc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html><body>
		<div class="panel-heading"><h3>H90 Busty Part1 S1</h3></div>
	</body></html>`))
	require.NoError(t, err)
	fallbackRes := parseDetailPage(noLabelDoc, "https://jp.jav321.com/video/abc123", "ABC-123")
	assert.Equal(t, "ABC-123", fallbackRes.ID)
	assert.Equal(t, "H90 Busty Part1 S1", fallbackRes.Title)

	headingIDDoc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html><body>
		<div class="panel-heading"><h3>H90 Busty Part1 S1 T28-623</h3></div>
	</body></html>`))
	require.NoError(t, err)
	headingIDRes := ParseHTML(headingIDDoc, "https://jp.jav321.com/video/t28623")
	assert.Equal(t, "T28-623", headingIDRes.ID)

	titleOnlyDoc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html><head><title>H90 Busty Part1 S1 ABC-999 - JAV321</title></head><body></body></html>`))
	require.NoError(t, err)
	titleOnlyRes := ParseHTML(titleOnlyDoc, "https://jp.jav321.com/video/abc999")
	assert.Equal(t, "ABC-999", titleOnlyRes.ID)
}
