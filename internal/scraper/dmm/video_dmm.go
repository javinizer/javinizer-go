package dmm

import (
	"encoding/json"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func (s *scraper) extractDescriptionNewSite(doc *goquery.Document) string {
	desc, exists := doc.Find(`meta[property="og:description"]`).Attr("content")
	if exists && desc != "" {
		return scraperutil.CleanString(desc)
	}

	desc, exists = doc.Find(`meta[name="description"]`).Attr("content")
	if exists && desc != "" {
		return scraperutil.CleanString(desc)
	}

	return ""
}

func (s *scraper) extractCoverURLNewSite(doc *goquery.Document, contentID string) string {
	coverURL, exists := doc.Find(`meta[property="og:image"]`).Attr("content")
	logging.Debugf("DMM Streaming: og:image exists=%v, value=%s", exists, coverURL)
	if exists && coverURL != "" {
		coverURL = imageutil.UpgradeDMMCoverCDN(imageutil.UpgradeCoverResolution(imageutil.NormalizeDMMScreenshotURL(coverURL)))
		logging.Debugf("DMM Streaming: Final cover URL from og:image: %s", coverURL)
		return coverURL
	}

	logging.Debug("DMM Streaming: og:image not found, trying CSS background-image")
	var bgImageURL string
	doc.Find("*[style*='background-image']").Each(func(i int, sel *goquery.Selection) {
		if bgImageURL != "" {
			return
		}
		style, _ := sel.Attr("style")
		bgURL := extractBackgroundImageURL(style)
		if bgURL != "" {
			logging.Debugf("DMM Streaming: Found background-image URL: %s", bgURL)
			bgImageURL = bgURL
		}
	})

	if bgImageURL != "" {
		coverURL = imageutil.UpgradeDMMCoverCDN(imageutil.UpgradeCoverResolution(imageutil.NormalizeDMMScreenshotURL(bgImageURL)))
		logging.Debugf("DMM Streaming: Final cover URL from background-image: %s", coverURL)
		return coverURL
	}

	logging.Debug("DMM Streaming: background-image not found, trying img tag fallback")
	coverURL, _ = doc.Find(`img[src*="pl.jpg"]`).First().Attr("src")
	logging.Debugf("DMM Streaming: img[src*='pl.jpg'] found: %s", coverURL)
	if coverURL != "" {
		coverURL = imageutil.UpgradeDMMCoverCDN(imageutil.UpgradeCoverResolution(imageutil.NormalizeDMMScreenshotURL(coverURL)))
		logging.Debugf("DMM Streaming: Final cover URL from img tag: %s", coverURL)
		return coverURL
	}

	imgCount := 0
	doc.Find("img").Each(func(i int, sel *goquery.Selection) {
		src, _ := sel.Attr("src")
		if imgCount < 5 {
			logging.Debugf("DMM Streaming: Found img[%d]: %s", i, src)
		}
		imgCount++
	})
	logging.Debugf("DMM Streaming: Total img tags found: %d", imgCount)

	if contentID != "" {
		normalizedID := strings.ToLower(contentID)
		coverURL = imageutil.UpgradeDMMCoverCDN(imageutil.UpgradeCoverResolution("https://pics.dmm.co.jp/digital/amateur/" + normalizedID + "/" + normalizedID + "jp.jpg"))
		logging.Debugf("DMM Streaming: Constructed amateur cover URL from content ID '%s': %s", contentID, coverURL)
		return coverURL
	}

	logging.Debug("DMM Streaming: No cover URL found")
	return ""
}

func (s *scraper) extractScreenshotsNewSite(doc *goquery.Document) []string {
	screenshots := make([]string, 0)
	seen := make(map[string]bool)

	doc.Find(`img[src*="awsimgsrc.dmm.co.jp"]`).Each(func(i int, sel *goquery.Selection) {
		src, _ := sel.Attr("src")

		if idx := strings.Index(src, "?"); idx != -1 {
			src = src[:idx]
		}
		if !strings.Contains(src, "-") || strings.HasSuffix(src, "pl.jpg") {
			return
		}
		src = strings.Replace(src, "awsimgsrc.dmm.co.jp/pics_dig", "pics.dmm.co.jp", 1)

		if !seen[src] {
			seen[src] = true
			screenshots = append(screenshots, src)
		}
	})

	if len(screenshots) > 0 {
		logging.Debugf("DMM Streaming: Found %d screenshots from img tags", len(screenshots))
	} else {
		logging.Debug("DMM Streaming: No screenshots found")
	}

	return screenshots
}

func (s *scraper) extractSeriesNewSite(doc *goquery.Document) string {
	var series string
	doc.Find("table tr").Each(func(i int, row *goquery.Selection) {
		th := row.Find("th").Text()
		if strings.Contains(th, "シリーズ") {
			link := row.Find("td a")
			if link.Length() > 0 {
				series = strings.TrimSpace(link.Text())
				return
			}
		}
	})
	return scraperutil.CleanString(series)
}

func (s *scraper) extractMakerNewSite(doc *goquery.Document) string {
	var maker string
	doc.Find("table tr").Each(func(i int, row *goquery.Selection) {
		th := row.Find("th").Text()
		if strings.Contains(th, "メーカー") {
			link := row.Find("td a")
			if link.Length() > 0 {
				maker = strings.TrimSpace(link.Text())
				return
			}
		}
	})
	return scraperutil.CleanString(maker)
}

func (s *scraper) extractRatingNewSite(doc *goquery.Document) (float64, int) {
	var rating float64
	var votes int

	doc.Find(`script[type="application/ld+json"]`).Each(func(i int, sel *goquery.Selection) {
		jsonText := sel.Text()

		var data map[string]json.RawMessage
		if err := json.Unmarshal([]byte(jsonText), &data); err != nil {
			return
		}

		if rawRating, ok := data["aggregateRating"]; ok {
			var aggRating map[string]json.RawMessage
			if err := json.Unmarshal(rawRating, &aggRating); err != nil {
				return
			}

			if rawVal, ok := aggRating["ratingValue"]; ok {
				var val float64
				if err := json.Unmarshal(rawVal, &val); err == nil {
					rating = val * 2
				}
			}
			if rawCount, ok := aggRating["ratingCount"]; ok {
				var count int
				if err := json.Unmarshal(rawCount, &count); err == nil {
					votes = count
				}
			}
		}
	})

	return rating, votes
}

func extractBackgroundImageURL(style string) string {
	startIdx := strings.Index(style, "background-image:")
	if startIdx == -1 {
		return ""
	}

	urlIdx := strings.Index(style[startIdx:], "url(")
	if urlIdx == -1 {
		return ""
	}

	start := startIdx + urlIdx + 4
	if start >= len(style) {
		return ""
	}

	for start < len(style) && (style[start] == '"' || style[start] == '\'' || style[start] == ' ') {
		start++
	}

	end := start
	for end < len(style) {
		ch := style[end]
		if ch == ')' || ch == '"' || ch == '\'' || ch == ';' || ch == ' ' {
			break
		}
		end++
	}

	if end <= start {
		return ""
	}

	url := style[start:end]
	return strings.TrimSpace(url)
}

func (s *scraper) extractTrailerURLNewSite(doc *goquery.Document) string {
	var trailerURL string

	doc.Find("video source").Each(func(i int, sel *goquery.Selection) {
		if trailerURL != "" {
			return
		}
		src, exists := sel.Attr("src")
		if exists && (strings.Contains(src, "litevideo") || strings.Contains(src, "sample") || strings.Contains(src, ".mp4")) {
			trailerURL = src
			logging.Debugf("DMM Streaming: Found trailer URL from video source: %s", trailerURL)
		}
	})

	if trailerURL != "" {
		return normalizeTrailerURL(trailerURL)
	}

	doc.Find("video").Each(func(i int, sel *goquery.Selection) {
		if trailerURL != "" {
			return
		}
		for _, attr := range []string{"data-src", "data-video-url", "data-sample-url", "src"} {
			if src, exists := sel.Attr(attr); exists {
				if strings.Contains(src, ".mp4") {
					trailerURL = src
					logging.Debugf("DMM Streaming: Found trailer URL from video[%s]: %s", attr, trailerURL)
					return
				}
			}
		}
	})

	if trailerURL != "" {
		return normalizeTrailerURL(trailerURL)
	}

	doc.Find("a[onclick*='video']").Each(func(i int, sel *goquery.Selection) {
		if trailerURL != "" {
			return
		}

		onclick, _ := sel.Attr("onclick")

		if idx := strings.Index(onclick, "http"); idx != -1 {
			remaining := onclick[idx:]
			endIdx := strings.IndexAny(remaining, `"'&`)
			if endIdx != -1 {
				url := remaining[:endIdx]
				url = strings.ReplaceAll(url, `\/`, `/`)
				if strings.Contains(url, ".mp4") {
					trailerURL = url
					logging.Debugf("DMM Streaming: Found trailer URL from onclick: %s", trailerURL)
				}
			}
		}
	})

	if trailerURL != "" {
		return normalizeTrailerURL(trailerURL)
	}

	doc.Find("script").Each(func(i int, sel *goquery.Selection) {
		if trailerURL != "" {
			return
		}

		scriptContent := sel.Text()
		for _, pattern := range []string{`"sampleUrl"`, `'sampleUrl'`, `"videoUrl"`, `'videoUrl'`} {
			if idx := strings.Index(scriptContent, pattern); idx != -1 {
				remaining := scriptContent[idx:]
				if urlIdx := strings.Index(remaining, "http"); urlIdx != -1 {
					urlPart := remaining[urlIdx:]
					endIdx := strings.IndexAny(urlPart, `"',}]`)
					if endIdx != -1 {
						url := urlPart[:endIdx]
						url = strings.ReplaceAll(url, `\/`, `/`)
						if strings.Contains(url, ".mp4") {
							trailerURL = url
							logging.Debugf("DMM Streaming: Found trailer URL from script JSON: %s", trailerURL)
							return
						}
					}
				}
			}
		}
	})

	if trailerURL != "" {
		return normalizeTrailerURL(trailerURL)
	}

	logging.Debug("DMM Streaming: No trailer URL found")
	return ""
}

func normalizeTrailerURL(url string) string {
	if strings.HasPrefix(url, "//") {
		url = "https:" + url
	}

	url = strings.ReplaceAll(url, `\/`, `/`)

	if idx := strings.Index(url, "?"); idx != -1 {
		url = url[:idx]
	}

	return url
}
