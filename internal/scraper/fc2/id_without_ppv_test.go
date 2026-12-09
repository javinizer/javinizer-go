package fc2

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// FC2 IDs are commonly written without "PPV" (FC2-1234567); they name the
// same article as FC2-PPV-1234567.
func TestFC2IDWithoutPPVResolvesToArticle(t *testing.T) {
	for _, input := range []string{"FC2-1234567", "FC2_1234567", "fc2 1234567", "FC21234567"} {
		t.Run(input, func(t *testing.T) {
			var requestedPath string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requestedPath = r.URL.Path
				_, _ = w.Write([]byte(buildFC2DetailHTMLFull("1234567", "Test FC2 Movie", "A great movie", "2024/01/15", "60", "TestMaker", nil, "https://pics.fc2.com/cover.jpg", "")))
			}))
			defer server.Close()
			s := newFC2HTTPTScraper(server, true)

			query, ok := s.ResolveSearchQuery(input)
			require.True(t, ok)
			assert.Equal(t, "FC2-PPV-1234567", query)

			result, err := s.Search(context.Background(), input)
			require.NoError(t, err)
			assert.Equal(t, "/article/1234567/", requestedPath)
			assert.Equal(t, "FC2-PPV-1234567", result.ID)
		})
	}
}

func TestFC2TitleWithoutPPVHasIDPrefixStripped(t *testing.T) {
	html := `<html><meta property="og:title" content="FC2-1234567 Test Movie"></html>`
	result := ParseHTML(mustDoc(t, html), html, "https://adult.contents.fc2.com/article/1234567/")
	assert.Equal(t, "Test Movie", result.Title)
}

// Making PPV optional must not let FC2 claim inputs that only contain "fc2"
// inside another token, or cut an over-long number down to an article ID.
func TestFC2DoesNotClaimFC2InsideOtherTokens(t *testing.T) {
	s := newFC2HTTPTScraper(httptest.NewServer(http.NotFoundHandler()), true)
	for _, input := range []string{
		"ABCFC2-12345",
		"HEYFC2 123456",
		"https://javdb.com/v/abcfc212345",
		"FC2-12345678901",
		"FC2-PPV-12345678901",
	} {
		t.Run(input, func(t *testing.T) {
			_, ok := s.ResolveSearchQuery(input)
			assert.False(t, ok)
		})
	}
}
