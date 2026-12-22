package scraperutil

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func TestParseHTMLDocumentAndFetchDetailDocument(t *testing.T) {
	doc, err := ParseHTMLDocument("<html><body><h1>ok</h1></body></html>", "parse err")
	require.NoError(t, err)
	assert.Equal(t, "ok", doc.Find("h1").Text())

	orig := newDocumentFromReader
	newDocumentFromReader = func(_ io.Reader) (*goquery.Document, error) {
		return nil, errors.New("boom")
	}
	t.Cleanup(func() { newDocumentFromReader = orig })

	_, err = ParseHTMLDocument("<html/>", "parse failed")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parse failed: boom")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html><body><h1>hi</h1></body></html>"))
		case "/404":
			w.WriteHeader(http.StatusNotFound)
		case "/500":
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)

	base := NewHTMLBaseScraper("Test", srv.URL, "ja", &models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{})
	_, _, err = base.FetchDetailDocument(context.Background(), srv.URL+"/ok", "Test", "", false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to parse Test detail page")

	newDocumentFromReader = orig
	doc, html, err := base.FetchDetailDocument(context.Background(), srv.URL+"/ok", "Test", "", false)
	require.NoError(t, err)
	assert.Equal(t, "hi", doc.Find("h1").Text())
	assert.Contains(t, html, "<h1>hi</h1>")

	_, _, err = base.FetchDetailDocument(context.Background(), srv.URL+"/404", "Test", "ABC-123", false)
	require.Error(t, err)
	se, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)

	_, _, err = base.FetchDetailDocument(context.Background(), srv.URL+"/500", "Test", "", false)
	require.Error(t, err)
	se, ok = models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, http.StatusInternalServerError, se.StatusCode)

	doc, _, err = base.FetchDocument(context.Background(), srv.URL+"/ok", "Test", false)
	require.NoError(t, err)
	assert.Equal(t, "hi", doc.Find("h1").Text())

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err = base.FetchDetailDocument(ctx, srv.URL+"/ok", "Test", "", false)
	require.Error(t, err)
}

func TestNewOptionalImageClient(t *testing.T) {
	settings := &models.ScraperSettings{Enabled: true}
	assert.Nil(t, NewOptionalImageClient(settings, nil))

	proxy := &models.ProxyConfig{Enabled: true}
	assert.NotNil(t, NewOptionalImageClient(settings, nil, proxy))

	settingsWithProxy := &models.ScraperSettings{Enabled: true, DownloadProxy: proxy}
	assert.NotNil(t, NewOptionalImageClient(settingsWithProxy, nil))
}

func TestDOMAndExtractionHelpers(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`
		<html><head><meta property="og:title" content=" Meta Title "><meta property="og:image" content="/img/cover.jpg"></head>
		<body>
			<div id="a" data-src="" src=""></div>
			<div id="b" data-src=" /lazy.jpg "></div>
			<p class="t">  Hello   World </p>
			<ul class="tags"><li><a>Tag1</a></li><li><a>Tag1</a></li><li><a>  </a></li><li><a>Tag2</a></li></ul>
			<div class="links">
				<a href="">empty</a>
				<a href="/img/1.jpg">1</a>
				<a href="/img/1.jpg">dup</a>
				<a href="/img/skip.gif">skip</a>
			</div>
		</body></html>
	`))
	require.NoError(t, err)

	assert.Equal(t, "Meta Title", FirstValue(doc,
		AttrSelector{Selector: ".missing"},
		AttrSelector{Selector: "meta[property='og:title']", Attr: "content"},
	))
	assert.Equal(t, "", FirstValue(doc, AttrSelector{Selector: ".missing"}))
	assert.Equal(t, "Hello World", FirstText(doc, ".missing", "p.t"))
	assert.Equal(t, "", FirstText(doc, ".missing"))
	assert.Equal(t, "https://example.com/img/cover.jpg", FirstResolvedURL(doc, "https://example.com",
		AttrSelector{Selector: ".missing", Attr: "href"},
		AttrSelector{Selector: "meta[property='og:image']", Attr: "content"},
	))
	assert.Equal(t, "", FirstResolvedURL(doc, "https://example.com", AttrSelector{Selector: ".missing", Attr: "href"}))

	assert.Equal(t, "", FirstAttr(doc.Find("#a"), "data-src", "src"))
	assert.Equal(t, "/lazy.jpg", FirstAttr(doc.Find("#b"), "data-src", "src"))

	assert.Nil(t, CollectTexts(nil, "a"))
	assert.Equal(t, []string{"Tag1", "Tag2"}, CollectTexts(doc.Selection, ".tags a"))

	urls := CollectResolvedURLs(doc.Selection, "https://example.com", ".links a", "href", func(raw, _ string) bool {
		return strings.HasSuffix(raw, ".jpg")
	})
	assert.Equal(t, []string{"https://example.com/img/1.jpg"}, urls)

	reWithGroup := regexp.MustCompile(`id=(\w+)`)
	assert.Equal(t, []string{"a", "b"}, CollectRegexGroups(reWithGroup, "id=a id=a id=b", nil))
	assert.Equal(t, []string{"A", "B"}, CollectRegexGroups(reWithGroup, "id=a id=b", strings.ToUpper))
	reNoGroup := regexp.MustCompile(`abc`)
	assert.Empty(t, CollectRegexGroups(reNoGroup, "abc abc", nil))

	assert.Equal(t, "a", FirstRegexGroup("id=a", reNoGroup, reWithGroup))
	assert.Equal(t, "", FirstRegexGroup("none", reWithGroup))
	assert.Equal(t, "abc", FirstRegexMatch("abc", reNoGroup))
	assert.Equal(t, "a", FirstRegexMatch("id=a", reWithGroup))
	assert.Equal(t, "", FirstRegexMatch("none", reWithGroup))

	assert.Equal(t, []string{"a", "b"}, DedupeStrings([]string{" ", "a", "a", " b "}))
	assert.Equal(t, []string{"a b", "c"}, DedupeCleanStrings([]string{" ", "a   b", "a b", "c"}))
	assert.Equal(t, []string{"a", "b"}, SplitDelimited("a, , b", func(r rune) bool { return r == ',' }))

	assert.True(t, LabelContainsAny(" Studio ： ", "studio"))
	assert.False(t, LabelContainsAny("Title", "studio"))
	assert.True(t, ContainsAny("hello world", "foo", "world"))
	assert.False(t, ContainsAny("hello", "foo", "bar"))
	assert.Equal(t, "hi", StripTags("<b>hi</b>"))
	assert.Equal(t, "Title", StripSiteSuffixes("Title - Site", " - site"))

	assert.Equal(t, "ABC-123", ExtractHyphenOrCompactID("https://example.com/v/abc-123"))
	assert.Equal(t, "ABC123", ExtractHyphenOrCompactID("abc123"))
	assert.Equal(t, "", ExtractHyphenOrCompactID("!!!"))

	assert.Equal(t, models.ActressInfo{JapaneseName: "女優"}, ActressFromName("女優"))
	assert.Equal(t, models.ActressInfo{}, ActressFromName("   "))
	assert.Equal(t, models.ActressInfo{FirstName: "Solo"}, ActressFromName("Solo"))
	assert.Equal(t, models.ActressInfo{FirstName: "Jane", LastName: "Mary Doe"}, ActressFromName("Jane Mary Doe"))
	assert.Equal(t, models.ActressInfo{LastName: "Doe", FirstName: "Jane"}, ActressFromNameParts("Doe Jane", false, true))
	assert.Equal(t, models.ActressInfo{FirstName: "Jane", LastName: "Doe"}, ActressFromNameParts("Jane Doe Extra", false, false))

	m, ok := ParseClockMinutes("1:30:40", false, true)
	assert.True(t, ok)
	assert.Equal(t, 91, m)
	m, ok = ParseClockMinutes("12:35", true, true)
	assert.True(t, ok)
	assert.Equal(t, 13, m)
	_, ok = ParseClockMinutes("nope", false, false)
	assert.False(t, ok)

	assert.Equal(t, 4.5, AnyToFloat64(4.5))
	assert.Equal(t, float64(float32(2.5)), AnyToFloat64(float32(2.5)))
	assert.Equal(t, 3.0, AnyToFloat64(3))
	assert.Equal(t, 4.0, AnyToFloat64(int64(4)))
	assert.Equal(t, 5.5, AnyToFloat64(json.Number("5.5")))
	assert.Equal(t, 6.5, AnyToFloat64("6.5"))
	assert.Equal(t, 0.0, AnyToFloat64(struct{}{}))

	assert.Equal(t, 3, AnyToInt(3))
	assert.Equal(t, 4, AnyToInt(int64(4)))
	assert.Equal(t, 5, AnyToInt(5.9))
	assert.Equal(t, 6, AnyToInt(float32(6.9)))
	assert.Equal(t, 7, AnyToInt(json.Number("7")))
	assert.Equal(t, 8, AnyToInt(json.Number("8.9")))
	assert.Equal(t, 9, AnyToInt("9"))
	assert.Equal(t, 0, AnyToInt(struct{}{}))

	assert.Equal(t, "", NormalizeDMMCoverURL(""))
	assert.Contains(t, NormalizeDMMCoverURL("https://pics.dmm.co.jp/digital/video/abc001/abc001ps.jpg"), "pl.jpg")

	res := &models.ScraperResult{}
	ResolveOptimalPoster(res, nil)
	assert.Equal(t, "", res.PosterURL)
}
