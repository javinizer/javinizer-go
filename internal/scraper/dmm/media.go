package dmm

import (
	"context"
	"regexp"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/scraper/image/placeholder"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

var coverPsRegex = regexp.MustCompile(`"(https://pics\.dmm\.co\.jp/[^"'\x60]+ps\.jpg)"`)

func (s *scraper) extractCoverURL(doc *goquery.Document, isNewSite bool, contentID string) string {
	if isNewSite {
		return s.extractCoverURLNewSite(doc, contentID)
	}
	coverURL := doc.Find(`meta[property="og:image"]`).AttrOr("content", "")
	if coverURL == "" {
		html, _ := doc.Html()
		coverURL = scraperutil.FirstRegexGroup(html, coverPsRegex)
	}
	return scraperutil.NormalizeDMMCoverURL(coverURL)
}

func (s *scraper) extractScreenshots(doc *goquery.Document, isNewSite bool) []string {
	if isNewSite {
		return s.extractScreenshotsNewSite(doc)
	}
	screenshots := make([]string, 0)
	doc.Find("a[name='sample-image'] img").Each(func(_ int, imgSel *goquery.Selection) {
		if imgSrc := scraperutil.FirstAttr(imgSel, "data-lazy", "src"); imgSrc != "" {
			screenshots = append(screenshots, imageutil.NormalizeDMMScreenshotURL(imgSrc))
		}
	})
	return screenshots
}

func (s *scraper) filterPlaceholderScreenshots(ctx context.Context, urls []string) []string {
	return placeholder.FilterDMMURLs(ctx, s.imageClient(s.mediaClient), &s.settings, urls, "DMM")
}

func (s *scraper) extractTrailerURL(doc *goquery.Document, sourceURL string) string {
	if strings.Contains(sourceURL, "video.dmm.co.jp") {
		return s.extractTrailerURLNewSite(doc)
	}

	var trailerURL string
	doc.Find("a.fn-sampleVideoBtn").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		_, remaining, ok := strings.Cut(sel.AttrOr("onclick", ""), "video_url")
		if !ok {
			return true
		}
		urlStart := strings.Index(remaining, "https:")
		if urlStart == -1 {
			urlStart = strings.Index(remaining, "http:")
		}
		if urlStart == -1 {
			return true
		}
		urlPart := remaining[urlStart:]
		urlEnd := len(urlPart)
		for _, marker := range []string{`\&quot;`, `&quot;`, `"`, `'`} {
			if idx := strings.Index(urlPart, marker); idx != -1 && idx < urlEnd {
				urlEnd = idx
			}
		}
		trailerURL = strings.ReplaceAll(urlPart[:urlEnd], `\/`, `/`)
		logging.Debugf("DMM: Found trailer URL from onclick: %s", trailerURL)
		return false
	})
	return trailerURL
}
