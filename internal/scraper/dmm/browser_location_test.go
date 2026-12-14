package dmm

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func TestBrowserTitleFallbackLocation(t *testing.T) {
	const source = "https://video.dmm.co.jp/av/content/?id=1fsvss00004"
	const hit = `{"id":"1fsvss00004","title":"VR product"}`
	for _, method := range []string{"Search", "ScrapeURL"} {
		for _, tc := range []struct {
			name, location string
			match          bool
		}{
			{"same product", source + "&ref=search", true},
			{"different product", "https://video.dmm.co.jp/av/content/?id=1fsvss00005", false},
			{"list", "https://video.dmm.co.jp/av/list/?id=1fsvss00004", false},
			{"missing", "", false},
			{"invalid", "://", false},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				s := newVideoSearchScraper(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
					switch {
					case r.URL.String() == videoSearchAPIURL:
						return dmmFixtureResponse(r, 200, searchBody(hit)), nil
					case strings.HasPrefix(r.URL.Path, "/search/"):
						return dmmFixtureResponse(r, 200, `<a href="`+source+`">VR</a>`), nil
					default:
						return dmmFixtureResponse(r, 404, ""), nil
					}
				}))
				s.useBrowser = true
				s.contentIDRepo = newDMMTestRepo(t)
				s.browserFetch = func(_ context.Context, target string) (pageSnapshot, error) {
					require.Equal(t, source, target)
					return pageSnapshot{HTML: redirectedShellHTML, URL: tc.location}, nil
				}
				var got *models.ScraperResult
				var err error
				if method == "Search" {
					got, err = s.Search(t.Context(), "FSVSS-004")
				} else {
					got, err = s.ScrapeURL(t.Context(), source)
				}
				if tc.match {
					require.NoError(t, err)
					require.Equal(t, "VR product", got.Title)
					require.Equal(t, "1fsvss00004", got.ContentID)
					require.Equal(t, source, got.SourceURL)
					return
				}
				require.Nil(t, got)
				se, ok := models.AsScraperError(err)
				require.True(t, ok)
				require.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
			})
		}
	}
}
