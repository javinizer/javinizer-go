package dmm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sone042SearchBody is the trimmed shape of a live AvSearch response for
// "sone 042": fuzzy hits where the exact title is not first.
const sone042SearchBody = `{"data":{"legacySearchPPV":{"result":{"contents":[
{"id":"sone00425","packageImage":{"largeUrl":"https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/sone00425/sone00425pl.jpg"}},
{"id":"sone00420","packageImage":{"largeUrl":""}},
{"id":"sone00042","packageImage":{"largeUrl":"https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/sone00042/sone00042pl.jpg"}}
]}}}}`

const sone042DigitalCover = "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/sone00042/sone00042pl.jpg"

const star835DigitalCover = "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/1star00835/1star00835pl.jpg"

func searchBody(contents ...string) string {
	return `{"data":{"legacySearchPPV":{"result":{"contents":[` + strings.Join(contents, ",") + `]}}}}`
}

func content(id, largeURL string) string {
	return `{"id":"` + id + `","packageImage":{"largeUrl":"` + largeURL + `"}}`
}

func newVideoSearchScraper(rt http.RoundTripper) *scraper {
	return &scraper{
		client:             resty.New().SetTransport(rt),
		rateLimiter:        ratelimit.NewLimiter(0),
		videoSearchLimiter: ratelimit.NewLimiter(0),
		settings:           models.ScraperSettings{Enabled: true},
	}
}

func TestVideoTitleFallbackPreservesPageCover(t *testing.T) {
	const direct = "https://video.dmm.co.jp/av/content/?id=1fsvss00004"
	const hit = `{"id":"1fsvss00004","title":"VR product","packageImage":{"largeUrl":"https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/1fsvss00004/1fsvss00004pl.jpg"}}`
	const og = `<meta property="og:image" content="https://fixtures.invalid/page.jpg">`
	const product = `<script type="application/ld+json">{"@type":"Product","image":"https://fixtures.invalid/product.jpg"}</script>`
	for _, tc := range []struct{ name, markup, want string }{
		{"product before HTML", product + og, "https://fixtures.invalid/product.jpg"},
		{"HTML before API", og, "https://fixtures.invalid/page.jpg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newVideoSearchScraper(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
				switch r.URL.String() {
				case direct:
					return dmmFixtureResponse(r, 200, tc.markup), nil
				case videoSearchAPIURL:
					return dmmFixtureResponse(r, 200, searchBody(hit)), nil
				default:
					return dmmFixtureResponse(r, 404, ""), nil
				}
			}))
			got, err := s.ScrapeURL(t.Context(), direct)
			require.NoError(t, err)
			require.Equal(t, "VR product", got.Title)
			require.Equal(t, tc.want, got.CoverURL)
		})
	}
}

func TestVideoAVRefreshExistingMovie(t *testing.T) {
	const source = "https://video.dmm.co.jp/av/content/?id=1fsvss00004&i3_ref=search"
	ctx := t.Context()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.RunMigrationsOnStartup(ctx))
	repo := database.NewMovieRepository(db)
	stored, err := repo.Upsert(ctx, &models.Movie{ID: "FSVSS-004", ContentID: "1fsvss00004", Title: "Original", SourceName: "libredmm"})
	require.NoError(t, err)
	s := newVideoSearchScraper(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case source:
			return dmmFixtureResponse(r, 200, redirectedShellHTML), nil
		case videoSearchAPIURL:
			return dmmFixtureResponse(r, 200, searchBody(`{"id":"1fsvss00004","title":"Verified VR title"}`)), nil
		default:
			return dmmFixtureResponse(r, 404, ""), nil
		}
	}))
	got, err := s.ScrapeURL(ctx, source)
	require.NoError(t, err)
	saved, err := repo.Upsert(ctx, &models.Movie{
		ID: got.ID, ContentID: got.ContentID, Title: got.Title, SourceName: got.Source, SourceURL: got.SourceURL,
		RequireExactContentID: true, RefreshExpectedContentID: stored.ContentID, RefreshMovieID: stored.ID,
	})
	require.NoError(t, err)
	require.Equal(t, stored.ContentID, saved.ContentID)
	require.Equal(t, "Verified VR title", saved.Title)
	_, err = repo.FindByContentID(ctx, "fsvss00004")
	require.True(t, database.IsNotFound(err))
}

func TestVideoAVRefreshRenderedPage(t *testing.T) {
	const source = "https://video.dmm.co.jp/av/content/?id=1fsvss00004"
	for _, tc := range []struct {
		name, target string
		match        bool
	}{
		{"same product", source + "&ref=search", true},
		{"other channel", "https://video.dmm.co.jp/av/content/?id=11fsvss00004", false},
		{"other product", "https://video.dmm.co.jp/av/content/?id=1fsvss00005", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newVideoSearchScraper(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() == source {
					res := dmmFixtureResponse(r, http.StatusFound, "")
					res.Header.Set("Location", tc.target)
					return res, nil
				}
				if r.URL.String() == tc.target {
					return dmmFixtureResponse(r, 200, redirectedProductHTML), nil
				}
				return dmmFixtureResponse(r, 404, ""), nil
			}))
			got, err := s.ScrapeURL(t.Context(), source)
			if !tc.match {
				require.Error(t, err)
				require.Nil(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "FSVSS-004", got.ID)
			require.Equal(t, "1fsvss00004", got.ContentID)
		})
	}
}

func TestVideoOnlyAVShell(t *testing.T) {
	const direct = "https://video.dmm.co.jp/av/content/?id=1fsvss00004&i3_ref=search&i3_ord=11&dmmref=video_search"
	const cover = "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/1fsvss00004/1fsvss00004pl.jpg"
	const other = `{"id":"11fsvss00004","title":"Other channel"}`
	const neighbor = `{"id":"1fsvss00040","title":"Other number"}`
	const exact = `{"id":"1fsvss00004","title":"VR product","packageImage":{"largeUrl":"` + cover + `"}}`
	for _, tc := range []struct {
		name   string
		search bool
		body   string
		miss   bool
	}{
		{"direct URL", false, searchBody(other, neighbor, exact), false},
		{"display ID", true, searchBody(other, neighbor, exact), false},
		{"no exact CID", false, searchBody(other, neighbor), true},
		{"display ID no exact CID", true, searchBody(other, neighbor), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newVideoSearchScraper(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.String() == videoSearchAPIURL:
					body, err := io.ReadAll(r.Body)
					require.NoError(t, err)
					require.Contains(t, string(body), "fsvss 004")
					require.Contains(t, string(body), "title")
					return dmmFixtureResponse(r, 200, tc.body), nil
				case r.URL.String() == direct:
					return dmmFixtureResponse(r, 200, redirectedShellHTML), nil
				case r.URL.Path == "/search/=/searchstr=fsvss00004/":
					return dmmFixtureResponse(r, 200, `<a href="`+direct+`">VR</a>`), nil
				case strings.HasPrefix(r.URL.Path, "/search/"):
					return dmmFixtureResponse(r, 200, ""), nil
				default:
					return dmmFixtureResponse(r, 404, ""), nil
				}
			}))
			s.contentIDRepo = newDMMTestRepo(t)
			var got *models.ScraperResult
			var err error
			if tc.search {
				got, err = s.Search(context.Background(), "FSVSS-004")
			} else {
				got, err = s.ScrapeURL(context.Background(), direct)
			}
			if tc.miss {
				require.Nil(t, got)
				se, ok := models.AsScraperError(err)
				require.True(t, ok)
				require.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "FSVSS-004", got.ID)
			require.Equal(t, "1fsvss00004", got.ContentID)
			require.Equal(t, direct, got.SourceURL)
			require.Equal(t, "VR product", got.Title)
			require.Equal(t, cover, got.CoverURL)
		})
	}
}

func TestFindDigitalCoverURL(t *testing.T) {
	otherStudio := content("13star00835", "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/13star00835/13star00835pl.jpg")
	star835 := content("1star00835", star835DigitalCover)
	tests := []struct {
		name          string
		displayID     string
		pageContentID string
		status        int
		body          string
		err           error
		want          string
		wantCalls     int
	}{
		{name: "matches exact title among fuzzy hits", displayID: "SONE-042", status: http.StatusOK, body: sone042SearchBody, want: sone042DigitalCover, wantCalls: 1},
		{name: "same channel prefix matches", displayID: "STAR-835", pageContentID: "1star835", status: http.StatusOK, body: searchBody(otherStudio, star835), want: star835DigitalCover, wantCalls: 1},
		{name: "other channel prefix is skipped", displayID: "STAR-835", pageContentID: "1star835", status: http.StatusOK, body: searchBody(otherStudio), wantCalls: 1},
		{name: "unprefixed page accepts prefixed release", displayID: "STAR-835", pageContentID: "star835", status: http.StatusOK, body: searchBody(star835), want: star835DigitalCover, wantCalls: 1},
		{name: "prefixed page accepts unprefixed release", displayID: "SONE-042", pageContentID: "1sone042", status: http.StatusOK, body: sone042SearchBody, want: sone042DigitalCover, wantCalls: 1},
		{name: "non-DMM image host is ignored", displayID: "STAR-835", status: http.StatusOK, body: searchBody(content("1star00835", "https://example.com/1star00835pl.jpg")), wantCalls: 1},
		{name: "no digital release", displayID: "ABF-289", status: http.StatusOK, body: `{"data":{"legacySearchPPV":{"result":{"contents":[]}}}}`, wantCalls: 1},
		{name: "matching hit without image is skipped", displayID: "SONE-420", status: http.StatusOK, body: sone042SearchBody, wantCalls: 1},
		{name: "non-200 status", displayID: "SONE-042", status: http.StatusForbidden, body: sone042SearchBody, wantCalls: 1},
		{name: "invalid JSON", displayID: "SONE-042", status: http.StatusOK, body: "<html>", wantCalls: 1},
		{name: "transport error", displayID: "SONE-042", err: errors.New("boom"), wantCalls: 1},
		{name: "remaster or suffixed ID is not looked up", displayID: "DV-818AI", wantCalls: 0},
		{name: "empty ID is not looked up", displayID: "", wantCalls: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			s := newVideoSearchScraper(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if tt.err != nil {
					return nil, tt.err
				}
				return dmmFixtureResponse(r, tt.status, tt.body), nil
			}))
			assert.Equal(t, tt.want, s.findDigitalCoverURL(context.Background(), tt.displayID, tt.pageContentID))
			assert.Equal(t, tt.wantCalls, calls)
		})
	}
}

func TestFindDigitalCoverURL_Request(t *testing.T) {
	var got struct {
		OperationName string         `json:"operationName"`
		Query         string         `json:"query"`
		Variables     map[string]any `json:"variables"`
	}
	s := newVideoSearchScraper(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "https://test.invalid/graphql", r.URL.String())
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.Equal(t, newBaseURL, r.Header.Get("Origin"))
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(body, &got))
		return dmmFixtureResponse(r, http.StatusOK, sone042SearchBody), nil
	}))
	s.videoSearchEndpoint = "https://test.invalid/graphql"

	assert.Equal(t, sone042DigitalCover, s.findDigitalCoverURL(context.Background(), "SONE-042", "sone042"))
	assert.Equal(t, "AvSearch", got.OperationName)
	assert.Contains(t, got.Query, "legacySearchPPV")
	assert.Equal(t, "sone 042", got.Variables["queryWord"])
	assert.EqualValues(t, videoSearchLimit, got.Variables["limit"])
}

func TestFindDigitalCoverURL_CancelledContext(t *testing.T) {
	s := newVideoSearchScraper(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
		t.Errorf("unexpected request: %s", r.URL)
		return nil, errors.New("unexpected request")
	}))
	s.videoSearchLimiter = ratelimit.NewLimiter(1 << 40)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.Empty(t, s.findDigitalCoverURL(ctx, "SONE-042", ""))
}

func TestFindDigitalCoverURL_SeparateLimiter(t *testing.T) {
	s := newVideoSearchScraper(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
		return dmmFixtureResponse(r, http.StatusOK, sone042SearchBody), nil
	}))
	s.rateLimiter = ratelimit.NewLimiter(1 << 40)
	require.NoError(t, s.rateLimiter.Wait(context.Background()))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	assert.Equal(t, sone042DigitalCover, s.findDigitalCoverURL(ctx, "SONE-042", ""), "the search API does not queue behind page requests")
}

func TestIsDigitalCoverURL(t *testing.T) {
	tests := []struct {
		url  string
		want bool
	}{
		{sone042DigitalCover, true},
		{"https://awsimgsrc.dmm.com/dig/digital/video/sone00042/sone00042pl.jpg", true},
		{"https://pics.dmm.co.jp/digital/video/sone00042/sone00042pl.jpg", true},
		{"http://pics.dmm.co.jp/digital/video/sone00042/sone00042pl.jpg", false},
		{"https://pics.dmm.co.jp.example.com/sone00042pl.jpg", false},
		{"https://pics.dmm.co.jp/digital/video/sone00042/sone00042ps.jpg", false},
		{"https://pics.dmm.co.jp/%zz", false},
		{"", false},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, isDigitalCoverURL(tt.url), tt.url)
	}
}

func TestContentIDPrefix(t *testing.T) {
	for id, want := range map[string]string{"1star00835": "1", "118ABF194": "118", "h_1472smkcx003": "h_1472", "sone00042": "", "": ""} {
		assert.Equal(t, want, contentIDPrefix(id), id)
	}
}

func TestVideoSearchURLDefault(t *testing.T) {
	assert.Equal(t, videoSearchAPIURL, (&scraper{}).videoSearchURL())
}

// TestExtractMediaFields_UpgradesDVDCoverToDigital covers the www.dmm.co.jp
// path: a dual-release title resolves to its DVD page, and the digital
// release's larger package images replace the DVD ones.
func TestExtractMediaFields_UpgradesDVDCoverToDigital(t *testing.T) {
	tests := []struct {
		name      string
		cover     string
		apiBody   string
		wantCover string
		wantCalls int
	}{
		{
			name:      "DVD cover upgraded to digital",
			cover:     "https://pics.dmm.co.jp/mono/movie/adult/sone042/sone042pl.jpg",
			apiBody:   sone042SearchBody,
			wantCover: sone042DigitalCover,
			wantCalls: 1,
		},
		{
			name:      "DVD-only title keeps DVD cover",
			cover:     "https://pics.dmm.co.jp/mono/movie/adult/118abf289/118abf289pl.jpg",
			apiBody:   `{"data":{"legacySearchPPV":{"result":{"contents":[]}}}}`,
			wantCover: "https://awsimgsrc.dmm.com/dig/mono/movie/118abf289/118abf289pl.jpg",
			wantCalls: 1,
		},
		{
			name:      "digital cover needs no lookup",
			cover:     "https://pics.dmm.co.jp/digital/video/sone00042/sone00042pl.jpg",
			wantCover: "https://awsimgsrc.dmm.com/dig/digital/video/sone00042/sone00042pl.jpg",
			wantCalls: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			s := newVideoSearchScraper(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost && r.URL.String() == videoSearchAPIURL {
					calls++
					return dmmFixtureResponse(r, http.StatusOK, tt.apiBody), nil
				}
				return dmmFixtureResponse(r, http.StatusNotFound, ""), nil
			}))
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html><head><meta property="og:image" content="` + tt.cover + `"></head><body></body></html>`))
			require.NoError(t, err)
			result := &models.ScraperResult{ID: "SONE-042"}
			if strings.Contains(tt.cover, "abf") {
				result.ID = "ABF-289"
			}

			s.extractMediaFields(context.Background(), result, doc, "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=x/", false, nil)

			assert.Equal(t, tt.wantCover, result.CoverURL)
			assert.Equal(t, tt.wantCover, result.PosterURL)
			assert.True(t, result.ShouldCropPoster)
			assert.Equal(t, tt.wantCalls, calls)
		})
	}
}

// Old-site parses clean the channel prefix off ContentID (1star835 ->
// star835); the prefix check must use the page's own cid so another
// channel's 13star00835, listed first, is not taken.
func TestExtractMediaFields_UsesPageCIDPrefix(t *testing.T) {
	body := searchBody(
		content("13star00835", "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/13star00835/13star00835pl.jpg"),
		content("1star00835", star835DigitalCover),
	)
	s := newVideoSearchScraper(dmmFixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost && r.URL.String() == videoSearchAPIURL {
			return dmmFixtureResponse(r, http.StatusOK, body), nil
		}
		return dmmFixtureResponse(r, http.StatusNotFound, ""), nil
	}))
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html><head><meta property="og:image" content="https://pics.dmm.co.jp/mono/movie/adult/1star835/1star835pl.jpg"></head><body></body></html>`))
	require.NoError(t, err)
	result := &models.ScraperResult{ID: "STAR-835", ContentID: "star835"}

	s.extractMediaFields(context.Background(), result, doc, "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1star835/", false, nil)

	assert.Equal(t, star835DigitalCover, result.CoverURL)
}
