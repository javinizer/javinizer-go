package libredmm

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Tests use the documented PayloadToResult seam to verify JSON→Result conversion
// instead of reaching into unexported helper functions.

func TestPayloadToResult_NilPayload(t *testing.T) {
	client := &http.Client{}
	result := PayloadToResult(nil, "https://www.libredmm.com/movies/abc123/", "fallback", client)
	assert.Equal(t, "libredmm", result.Source)
	assert.Equal(t, "ja", result.Language)
	assert.Equal(t, "abc123", result.ID)
}

func TestPayloadToResult_FullPayload(t *testing.T) {
	client := &http.Client{}
	payload := &moviePayload{
		Title:          "Test Movie",
		Code:           "IPX-535",
		BaseCode:       "IPX-535",
		ReleaseDate:    "2023-01-15",
		RuntimeMinutes: 120,
		Directors:      []namedEntity{{ID: 1, Name: "Director A"}},
		Makers:         []namedEntity{{ID: 2, Name: "Maker A"}},
		Labels:         []namedEntity{{ID: 3, Name: "Label A"}},
		Genres:         []namedEntity{{ID: 4, Name: "Drama"}, {ID: 5, Name: "Romance"}},
		Description:    "A test description",
		Cover: &coverPayload{
			URL:      "https://pics.dmm.co.jp/cover.jpg",
			ThumbURL: "https://pics.dmm.co.jp/thumb.jpg",
		},
		Review: &reviewPayload{Average: 4.5, Count: 25},
		Actresses: []actressPayload{
			{ID: 101, Name: "波多野結衣", ImageURL: "https://example.com/actress1.jpg"},
			{ID: 102, Name: "Jane Smith", ImageURL: "https://example.com/actress2.jpg"},
		},
		SampleImages: []string{"https://pics.dmm.co.jp/sample1.jpg", "https://pics.dmm.co.jp/sample2.jpg"},
	}
	result := PayloadToResult(payload, "https://www.libredmm.com/api/v1/movies/IPX-535", "IPX-535", client)
	assert.Equal(t, "Test Movie", result.Title)
	assert.Equal(t, "IPX-535", result.ID)
	assert.Equal(t, 120, result.Runtime)
	assert.Equal(t, "Director A", result.Director)
	assert.Equal(t, "Maker A", result.Maker)
	assert.Equal(t, "Label A", result.Label)
	assert.Equal(t, []string{"Drama", "Romance"}, result.Genres)
	assert.Equal(t, "A test description", result.Description)
	assert.NotNil(t, result.ReleaseDate)
	assert.NotNil(t, result.Rating)
	assert.Equal(t, 4.5, result.Rating.Score)
	assert.Equal(t, 25, result.Rating.Votes)
	assert.Len(t, result.Actresses, 2)
}

func TestPayloadToResult_RuntimeZero(t *testing.T) {
	client := &http.Client{}
	payload := &moviePayload{BaseCode: "TEST-001", RuntimeMinutes: 0}
	result := PayloadToResult(payload, "https://www.libredmm.com/api/v1/movies/TEST-001", "TEST-001", client)
	assert.Equal(t, 0, result.Runtime)
}

func TestMoviePayloadJSONParsing(t *testing.T) {
	jsonData := `{
		"code": "IPX-535",
		"base_code": "IPX-535",
		"actresses": [{"id": 1001, "name": "Actress1", "image_url": "https://example.com/a.jpg"}],
		"cover": {"url": "https://pics.dmm.co.jp/cover.jpg", "thumb_url": "https://pics.dmm.co.jp/thumb.jpg"},
		"release_date": "2023-06-15",
		"description": "Test description",
		"directors": [{"id": 1, "name": "Director1"}],
		"genres": [{"id": 2, "name": "Drama"}],
		"labels": [{"id": 3, "name": "Label1"}],
		"makers": [{"id": 4, "name": "Maker1"}],
		"review": {"average": 4.2, "count": 15},
		"title": "Test Movie Title",
		"runtime_minutes": 90,
		"sample_images": ["https://pics.dmm.co.jp/sample1.jpg"]
	}`

	var payload moviePayload
	err := json.Unmarshal([]byte(jsonData), &payload)
	require.NoError(t, err)
	assert.Equal(t, "IPX-535", payload.BaseCode)
	assert.Equal(t, "Test Movie Title", payload.Title)
	assert.Equal(t, 90, payload.RuntimeMinutes)
	require.NotNil(t, payload.Review)
	assert.Equal(t, 4.2, payload.Review.Average)
	assert.Equal(t, 15, payload.Review.Count)
	assert.Len(t, payload.Actresses, 1)
	assert.Equal(t, "Actress1", payload.Actresses[0].Name)
}

func TestExtractActressThumbFromHTML(t *testing.T) {
	html := `<div>
		<a href="?actress=123"><img src="https://pics.dmm.co.jp/actress1.jpg">Name1</a>
		<a href="?actress=456"><img data-src="https://pics.dmm.co.jp/actress2.jpg">Name2</a>
	</div>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)

	count := 0
	doc.Find("a").Each(func(i int, sel *goquery.Selection) {
		img := sel.Find("img").First()
		if img.Length() > 0 {
			src, _ := img.Attr("src")
			dataSrc, _ := img.Attr("data-src")
			if src != "" || dataSrc != "" {
				count++
			}
		}
	})
	assert.Equal(t, 2, count)
}
