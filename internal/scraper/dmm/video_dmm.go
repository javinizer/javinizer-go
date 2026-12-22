package dmm

import (
	"encoding/json"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func (s *scraper) extractDescriptionNewSite(doc *goquery.Document) string {
	return scraperutil.FirstValue(doc,
		scraperutil.AttrSelector{Selector: `meta[property="og:description"]`, Attr: "content"},
		scraperutil.AttrSelector{Selector: `meta[name="description"]`, Attr: "content"},
	)
}

func (s *scraper) extractCoverURLNewSite(doc *goquery.Document, contentID string) string {
	if coverURL := strings.TrimSpace(doc.Find(`meta[property="og:image"]`).AttrOr("content", "")); coverURL != "" {
		return scraperutil.NormalizeDMMCoverURL(coverURL)
	}

	var bgImageURL string
	doc.Find("*[style*='background-image']").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		if bgURL := extractBackgroundImageURL(sel.AttrOr("style", "")); bgURL != "" {
			bgImageURL = bgURL
			return false
		}
		return true
	})
	if bgImageURL != "" {
		return scraperutil.NormalizeDMMCoverURL(bgImageURL)
	}

	if coverURL := strings.TrimSpace(doc.Find(`img[src*="pl.jpg"]`).First().AttrOr("src", "")); coverURL != "" {
		return scraperutil.NormalizeDMMCoverURL(coverURL)
	}

	if contentID != "" {
		normalizedID := strings.ToLower(contentID)
		return scraperutil.NormalizeDMMCoverURL("https://pics.dmm.co.jp/digital/amateur/" + normalizedID + "/" + normalizedID + "jp.jpg")
	}
	return ""
}

func (s *scraper) extractScreenshotsNewSite(doc *goquery.Document) []string {
	screenshots := make([]string, 0)
	seen := make(map[string]bool)

	doc.Find(`img[src*="awsimgsrc.dmm.co.jp"]`).Each(func(_ int, sel *goquery.Selection) {
		src, _, _ := strings.Cut(sel.AttrOr("src", ""), "?")
		if !strings.Contains(src, "-") || strings.HasSuffix(src, "pl.jpg") {
			return
		}
		src = strings.Replace(src, "awsimgsrc.dmm.co.jp/pics_dig", "pics.dmm.co.jp", 1)
		if !seen[src] {
			seen[src] = true
			screenshots = append(screenshots, src)
		}
	})
	return screenshots
}

func extractTableLinkNewSite(doc *goquery.Document, header string) string {
	var value string
	doc.Find("table tr").Each(func(_ int, row *goquery.Selection) {
		if strings.Contains(row.Find("th").Text(), header) {
			if link := row.Find("td a"); link.Length() > 0 {
				value = strings.TrimSpace(link.Text())
			}
		}
	})
	return scraperutil.CleanString(value)
}

func (s *scraper) extractSeriesNewSite(doc *goquery.Document) string {
	return extractTableLinkNewSite(doc, "シリーズ")
}

func (s *scraper) extractMakerNewSite(doc *goquery.Document) string {
	return extractTableLinkNewSite(doc, "メーカー")
}

func (s *scraper) extractRatingNewSite(doc *goquery.Document) (float64, int) {
	var rating float64
	var votes int

	doc.Find(`script[type="application/ld+json"]`).Each(func(_ int, sel *goquery.Selection) {
		var data struct {
			AggregateRating *struct {
				RatingValue json.RawMessage `json:"ratingValue"`
				RatingCount json.RawMessage `json:"ratingCount"`
			} `json:"aggregateRating"`
		}
		if err := json.Unmarshal([]byte(sel.Text()), &data); err != nil || data.AggregateRating == nil {
			return
		}
		var val float64
		if json.Unmarshal(data.AggregateRating.RatingValue, &val) == nil {
			rating = val * 2
		}
		var count int
		if json.Unmarshal(data.AggregateRating.RatingCount, &count) == nil {
			votes = count
		}
	})

	return rating, votes
}

func extractBackgroundImageURL(style string) string {
	_, afterBG, ok := strings.Cut(style, "background-image:")
	if !ok {
		return ""
	}
	_, afterURL, ok := strings.Cut(afterBG, "url(")
	if !ok {
		return ""
	}
	afterURL = strings.TrimLeft(afterURL, `"' `)
	if end := strings.IndexAny(afterURL, `)"'; `); end >= 0 {
		afterURL = afterURL[:end]
	}
	return strings.TrimSpace(afterURL)
}

func extractMP4FromSnippet(text, stopChars string) string {
	idx := strings.Index(text, "http")
	if idx == -1 {
		return ""
	}
	rem := text[idx:]
	endIdx := strings.IndexAny(rem, stopChars)
	if endIdx == -1 {
		return ""
	}
	u := strings.ReplaceAll(rem[:endIdx], `\/`, `/`)
	if strings.Contains(u, ".mp4") {
		return u
	}
	return ""
}

func (s *scraper) extractTrailerURLNewSite(doc *goquery.Document) string {
	var trailerURL string

	doc.Find("video source").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		if src, exists := sel.Attr("src"); exists && scraperutil.ContainsAny(src, "litevideo", "sample", ".mp4") {
			trailerURL = src
		}
		return trailerURL == ""
	})
	if trailerURL != "" {
		return normalizeTrailerURL(trailerURL)
	}

	doc.Find("video").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		for _, attr := range []string{"data-src", "data-video-url", "data-sample-url", "src"} {
			if src, exists := sel.Attr(attr); exists && strings.Contains(src, ".mp4") {
				trailerURL = src
				break
			}
		}
		return trailerURL == ""
	})
	if trailerURL != "" {
		return normalizeTrailerURL(trailerURL)
	}

	doc.Find("a[onclick*='video']").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		if u := extractMP4FromSnippet(sel.AttrOr("onclick", ""), `"'&`); u != "" {
			trailerURL = u
			return false
		}
		return true
	})
	if trailerURL != "" {
		return normalizeTrailerURL(trailerURL)
	}

	doc.Find("script").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		content := sel.Text()
		for _, pattern := range []string{`"sampleUrl"`, `'sampleUrl'`, `"videoUrl"`, `'videoUrl'`} {
			if _, after, ok := strings.Cut(content, pattern); ok {
				if u := extractMP4FromSnippet(after, `"',}]`); u != "" {
					trailerURL = u
					return false
				}
			}
		}
		return true
	})
	if trailerURL != "" {
		return normalizeTrailerURL(trailerURL)
	}

	logging.Debug("DMM Streaming: No trailer URL found")
	return ""
}

func normalizeTrailerURL(rawURL string) string {
	if strings.HasPrefix(rawURL, "//") {
		rawURL = "https:" + rawURL
	}
	rawURL = strings.ReplaceAll(rawURL, `\/`, `/`)
	rawURL, _, _ = strings.Cut(rawURL, "?")
	return rawURL
}
