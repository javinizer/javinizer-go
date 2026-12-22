package dmm

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestExtractDescriptionNewSite verifies description extraction from video.dmm.co.jp
func TestExtractDescriptionNewSite(t *testing.T) {
	tests := []struct {
		name        string
		html        string
		expected    string
		shouldEmpty bool
	}{
		{
			name:     "from og:description",
			html:     `<html><head><meta property="og:description" content="This is the OG description."></head><body></body></html>`,
			expected: "This is the OG description.",
		},
		{
			name:     "from meta description",
			html:     `<html><head><meta name="description" content="This is the meta description."></head><body></body></html>`,
			expected: "This is the meta description.",
		},
		{
			name:        "no description",
			html:        `<html><head></head><body>No description here</body></html>`,
			shouldEmpty: true,
		},
		{
			name:        "JSON-LD only (not extracted by this function, handled by extractMetadataFromJSONLD)",
			html:        `<html><head><script type="application/ld+json">{"description":"This is the JSON-LD description text."}</script></head><body></body></html>`,
			shouldEmpty: true,
		},
		{
			name:     "og:description preferred over meta description",
			html:     `<html><head><meta property="og:description" content="OG description"><meta name="description" content="Meta description"></head><body></body></html>`,
			expected: "OG description",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := models.ScraperSettings{
				Enabled: true,
			}
			scraper := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{}, createTestDMMOptions(false, false))

			doc, err := parseHTMLString(tt.html)
			require.NoError(t, err)

			result := scraper.extractDescriptionNewSite(doc)

			if tt.shouldEmpty {
				assert.Empty(t, result)
			} else {
				assert.Contains(t, result, tt.expected)
			}
		})
	}
}

// TestExtractCoverURLNewSite verifies cover URL extraction from video.dmm.co.jp
func TestExtractCoverURLNewSite(t *testing.T) {
	tests := []struct {
		name      string
		html      string
		contentID string
		expected  string
	}{
		{
			name:     "from og:image",
			html:     `<html><head><meta property="og:image" content="https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/ipx00535/ipx00535ps.jpg"></head><body></body></html>`,
			expected: "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535pl.jpg",
		},
		{
			name:     "from og:image with query params",
			html:     `<html><head><meta property="og:image" content="https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/ipx00535/ipx00535ps.jpg?size=large"></head><body></body></html>`,
			expected: "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535pl.jpg",
		},
		{
			name:     "from CSS background-image with protocol-relative URL (amateur video keeps jp.jpg)",
			html:     `<html><body><div style="background-image: url(//pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg);"></div></body></html>`,
			expected: "https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg",
		},
		{
			name:     "from CSS background-image with quoted URL (amateur video keeps jp.jpg)",
			html:     `<html><body><div style='background-image: url("//pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg");'></div></body></html>`,
			expected: "https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg",
		},
		{
			name:     "from CSS background-image with single-quoted URL (amateur video keeps jp.jpg)",
			html:     `<html><body><div style="background-image: url('//pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg');"></div></body></html>`,
			expected: "https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg",
		},
		{
			name:     "from CSS background-image with HTTPS URL (amateur video keeps jp.jpg)",
			html:     `<html><body><div style="background-image: url(https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg);"></div></body></html>`,
			expected: "https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg",
		},
		{
			name:     "from CSS background-image with mixed case (amateur video normalizes to lowercase, keeps jp.jpg)",
			html:     `<html><body><div style="background-image: url(//pics.dmm.co.jp/digital/amateur/ORECO183/ORECO183jp.jpg);"></div></body></html>`,
			expected: "https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg",
		},
		{
			name:     "from CSS background-image with regular video (converts jp.jpg to pl.jpg + awsimgsrc CDN)",
			html:     `<html><body><div style="background-image: url(//pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp.jpg);"></div></body></html>`,
			expected: "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535pl.jpg",
		},
		{
			name:     "from img tag",
			html:     `<html><head></head><body><img src="https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/ipx00535/ipx00535pl.jpg?v=1" /></body></html>`,
			expected: "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535pl.jpg",
		},
		{
			name:     "from img tag with awsimgsrc.dmm.com domain and query params",
			html:     `<html><head></head><body><img src="https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535pl.jpg?v=1" /></body></html>`,
			expected: "https://awsimgsrc.dmm.com/dig/digital/video/ipx00535/ipx00535pl.jpg",
		},
		{
			name:      "fallback to constructed URL from content ID (amateur video uses jp.jpg)",
			html:      `<html><head></head><body></body></html>`,
			contentID: "oreco183",
			expected:  "https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg",
		},
		{
			name:     "no cover found and no content ID",
			html:     `<html><head></head><body></body></html>`,
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := models.ScraperSettings{
				Enabled: true,
			}
			scraper := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{}, createTestDMMOptions(false, false))

			doc, err := parseHTMLString(tt.html)
			require.NoError(t, err)

			result := scraper.extractCoverURLNewSite(doc, tt.contentID)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestNormalizeTrailerURL verifies trailer URL normalization
func TestNormalizeTrailerURL(t *testing.T) {
	tests := []struct {
		name     string
		url      string
		expected string
	}{
		{
			name:     "protocol-relative URL",
			url:      "//cdn.dmm.co.jp/litevideo/freepv/123/ipx00535/ipx00535_dmb_w.mp4",
			expected: "https://cdn.dmm.co.jp/litevideo/freepv/123/ipx00535/ipx00535_dmb_w.mp4",
		},
		{
			name:     "HTTPS URL unchanged",
			url:      "https://cdn.dmm.co.jp/video/trailer.mp4",
			expected: "https://cdn.dmm.co.jp/video/trailer.mp4",
		},
		{
			name:     "HTTP URL unchanged",
			url:      "http://cdn.dmm.co.jp/video/trailer.mp4",
			expected: "http://cdn.dmm.co.jp/video/trailer.mp4",
		},
		{
			name:     "escaped slashes get unescaped",
			url:      `https:\/\/cdn.dmm.co.jp\/video\/trailer.mp4`,
			expected: "https://cdn.dmm.co.jp/video/trailer.mp4",
		},
		{
			name:     "query parameters removed",
			url:      "https://cdn.dmm.co.jp/video/trailer.mp4?v=123&t=456",
			expected: "https://cdn.dmm.co.jp/video/trailer.mp4",
		},
		{
			name:     "protocol-relative with escaped slashes",
			url:      `\/\/cdn.dmm.co.jp\/video.mp4`,
			expected: "//cdn.dmm.co.jp/video.mp4", // Unescapes but no https: prefix
		},
		{
			name:     "all normalizations combined",
			url:      `\/\/cdn.dmm.co.jp\/video\/trailer.mp4?v=123`,
			expected: "//cdn.dmm.co.jp/video/trailer.mp4", // Unescapes and removes query
		},
		{
			name:     "empty URL",
			url:      "",
			expected: "",
		},
		{
			name:     "URL with fragment",
			url:      "https://cdn.dmm.co.jp/video.mp4#start",
			expected: "https://cdn.dmm.co.jp/video.mp4#start", // Fragments not removed
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := normalizeTrailerURL(tt.url)
			assert.Equal(t, tt.expected, result)
		})
	}
}
