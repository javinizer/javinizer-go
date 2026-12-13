package dmm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type batch6DMMRT func(*http.Request) (*http.Response, error)

func (f batch6DMMRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (s *scraper) tryDirectURLs(ctx context.Context, contentID string) []urlCandidate {
	candidates, _ := s.tryDirectURLsWithErr(ctx, contentID)
	return candidates
}

func fetchWithBrowser(parentCtx context.Context, targetURL string, timeout int, proxyProfile *models.ProxyProfile, envLookup func(string) string, fs afero.Fs) (string, error) {
	page, err := fetchWithBrowserConfig(parentCtx, targetURL, models.BrowserConfig{Timeout: timeout}, proxyProfile, envLookup, fs)
	return page.HTML, err
}

func TestBatch6_ScrapeURLPreservesCauseOnStatusZeroErrors(t *testing.T) {
	t.Run("transport error preserves Cause", func(t *testing.T) {
		rootErr := errors.New("connection refused")
		s := &scraper{
			enabled:     true,
			rateLimiter: ratelimit.NewLimiter(0),
			client: resty.New().SetRetryCount(0).SetTransport(batch6DMMRT(func(r *http.Request) (*http.Response, error) {
				return nil, rootErr
			})),
		}
		_, err := s.ScrapeURL(context.Background(), "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ipx00535/")
		require.Error(t, err)
		assert.ErrorIs(t, err, rootErr)
		var urlErr *url.Error
		assert.ErrorAs(t, err, &urlErr)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.NotNil(t, se.Cause)
	})

	t.Run("cancelled context preserves Cause", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s := &scraper{
			enabled:     true,
			rateLimiter: ratelimit.NewLimiter(0),
			client: resty.New().SetRetryCount(0).SetTransport(batch6DMMRT(func(r *http.Request) (*http.Response, error) {
				return nil, r.Context().Err()
			})),
		}
		_, err := s.ScrapeURL(ctx, "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ipx00535/")
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("browser fetch error preserves Cause", func(t *testing.T) {
		browserErr := errors.New("chrome crash")
		s := &scraper{
			enabled:      true,
			useBrowser:   true,
			rateLimiter:  ratelimit.NewLimiter(0),
			client:       resty.New(),
			browserFetch: func(context.Context, string) (pageSnapshot, error) { return pageSnapshot{}, browserErr },
		}
		_, err := s.ScrapeURL(context.Background(), "https://video.dmm.co.jp/av/content/?id=ipx00535")
		require.ErrorIs(t, err, browserErr)
	})
}

func TestBatch6_GetURLCtxWithResolutionAbortsOn403AndCtxCancel(t *testing.T) {
	t.Run("search 403 aborts immediately", func(t *testing.T) {
		repo := newDMMTestRepo(t)
		require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{
			SearchID: "IPX-535", ContentID: "ipx00535", Source: "dmm",
		}))

		var hits atomic.Int32
		s := &scraper{
			enabled:       true,
			contentIDRepo: repo,
			rateLimiter:   ratelimit.NewLimiter(0),
			client: resty.New().SetRetryCount(0).SetTransport(batch6DMMRT(func(r *http.Request) (*http.Response, error) {
				hits.Add(1)
				return &http.Response{
					StatusCode: http.StatusForbidden,
					Body:       io.NopCloser(strings.NewReader("geo blocked")),
					Request:    r,
				}, nil
			})),
		}

		_, _, err := s.getURLCtxWithResolution(context.Background(), "IPX-535")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusForbidden, se.StatusCode)
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("search request returning context.Canceled aborts immediately", func(t *testing.T) {
		repo := newDMMTestRepo(t)
		require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{
			SearchID: "IPX-535", ContentID: "ipx00535", Source: "dmm",
		}))

		var hits atomic.Int32
		s := &scraper{
			enabled:       true,
			contentIDRepo: repo,
			rateLimiter:   ratelimit.NewLimiter(0),
			client: resty.New().SetRetryCount(0).SetTransport(batch6DMMRT(func(r *http.Request) (*http.Response, error) {
				hits.Add(1)
				return nil, context.Canceled
			})),
		}

		_, _, err := s.getURLCtxWithResolution(context.Background(), "IPX-535")
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("direct URL probe 403 aborts immediately", func(t *testing.T) {
		repo := newDMMTestRepo(t)
		require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{
			SearchID: "IPX-535", ContentID: "ipx00535", Source: "dmm",
		}))

		var directHits atomic.Int32
		s := &scraper{
			enabled:       true,
			contentIDRepo: repo,
			rateLimiter:   ratelimit.NewLimiter(0),
			client: resty.New().SetRetryCount(0).SetTransport(batch6DMMRT(func(r *http.Request) (*http.Response, error) {
				if strings.HasPrefix(r.URL.Path, "/search/") {
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader("<html></html>")),
						Request:    r,
					}, nil
				}
				directHits.Add(1)
				return &http.Response{
					StatusCode: http.StatusForbidden,
					Body:       io.NopCloser(strings.NewReader("blocked")),
					Request:    r,
				}, nil
			})),
		}

		_, _, err := s.getURLCtxWithResolution(context.Background(), "IPX-535")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusForbidden, se.StatusCode)
		assert.Equal(t, int32(1), directHits.Load())
	})
}

func TestBatch6_BrowserConfigBinaryPathAndProxyURL(t *testing.T) {
	env := func(k string) string {
		if k == "CHROME_BIN" {
			return "/env/chrome-bin"
		}
		return "/env/chrome-path"
	}
	assert.Equal(t, "/custom/chrome", resolveBrowserBinaryPath(" /custom/chrome ", env))
	assert.Equal(t, "/env/chrome-bin", resolveBrowserBinaryPath("", env))
	assert.Equal(t, "/env/chrome-path", resolveBrowserBinaryPath("", func(k string) string {
		if k == "CHROME_PATH" {
			return "/env/chrome-path"
		}
		return ""
	}))

	emptyURL, err := buildBrowserProxyURL(nil)
	require.NoError(t, err)
	assert.Empty(t, emptyURL)

	encoded, err := buildBrowserProxyURL(&models.ProxyProfile{
		URL:      "proxy.example.com:8080",
		Username: "u@name",
		Password: "p:w/d#1",
	})
	require.NoError(t, err)
	assert.Equal(t, "http://u%40name:p%3Aw%2Fd%231@proxy.example.com:8080", encoded)

	_, err = buildBrowserProxyURL(&models.ProxyProfile{URL: "http://proxy.invalid/%zz"})
	require.Error(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = fetchWithBrowserConfig(
		ctx,
		"https://video.dmm.co.jp/av/content/?id=ipx00535",
		models.BrowserConfig{BinaryPath: "/nonexistent/chrome-bin", Timeout: 1},
		&models.ProxyProfile{URL: "http://proxy.invalid/%zz"},
		func(string) string { return "" },
		afero.NewMemMapFs(),
	)
	require.Error(t, err)
}

func TestBatch6_RuntimeRegexSupportsOneAndFourDigitRuntimes(t *testing.T) {
	s := &scraper{}
	cases := []struct {
		text string
		want int
	}{
		{"収録時間：5分", 5},
		{"収録時間：120分", 120},
		{"収録時間：1000分", 1000},
		{"収録時間：1200分", 1200},
		{"Runtime: 90 minutes", 90},
	}
	for _, tc := range cases {
		doc, err := goquery.NewDocumentFromReader(strings.NewReader("<html><body>" + tc.text + "</body></html>"))
		require.NoError(t, err)
		assert.Equal(t, tc.want, s.extractRuntime(doc), "text=%q", tc.text)
	}
}

func TestBatch6_ExtractScreenshotsNewSiteStripsQueryBeforePlSuffixCheck(t *testing.T) {
	html := `<html><body>
		<img src="https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/ipx00535/ipx00535pl.jpg?w=800&fit=crop" />
		<img src="https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/ipx00535/ipx00535-1.jpg?w=800" />
	</body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)

	s := &scraper{}
	got := s.extractScreenshotsNewSite(doc)
	assert.Equal(t, []string{"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535-1.jpg"}, got)
}
