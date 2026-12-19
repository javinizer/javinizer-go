package mgstage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type batch6MGStageRT func(*http.Request) (*http.Response, error)

func (f batch6MGStageRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (s *scraper) checkDirectURL(ctx context.Context, directURL string) bool {
	ok, _ := s.checkDirectURLWithErr(ctx, directURL)
	return ok
}

func TestBatch6_GetURLCtxPropagatesErrorsInsteadOfNotFound(t *testing.T) {
	t.Run("search 403 aborts before prefix expansion", func(t *testing.T) {
		var hits atomic.Int32
		client := resty.New().SetRetryCount(0).SetTransport(batch6MGStageRT(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			return &http.Response{
				StatusCode: http.StatusForbidden,
				Body:       io.NopCloser(strings.NewReader("blocked")),
				Request:    r,
			}, nil
		}))
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: client, RateLimiter: ratelimit.NewLimiter(0)}, productClient: client}
		_, err := s.GetURL(context.Background(), "GANA-2850")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusForbidden, se.StatusCode)
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("prefix direct probe 503 aborts immediately", func(t *testing.T) {
		var hits atomic.Int32
		client := resty.New().SetRetryCount(0).SetTransport(batch6MGStageRT(func(r *http.Request) (*http.Response, error) {
			n := hits.Add(1)
			status := http.StatusNotFound
			if n == 1 {
				status = http.StatusOK
			} else if n == 3 {
				status = http.StatusServiceUnavailable
			}
			return &http.Response{
				StatusCode: status,
				Body:       io.NopCloser(strings.NewReader("<html></html>")),
				Request:    r,
			}, nil
		}))
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: client, RateLimiter: ratelimit.NewLimiter(0)}, productClient: client}
		_, err := s.GetURL(context.Background(), "GANA-2850")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusServiceUnavailable, se.StatusCode)
		assert.Equal(t, int32(3), hits.Load())
	})

	t.Run("direct probe transport error aborts", func(t *testing.T) {
		var hits atomic.Int32
		client := resty.New().SetRetryCount(0).SetTransport(batch6MGStageRT(func(r *http.Request) (*http.Response, error) {
			if hits.Add(1) == 1 {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader("<html></html>")),
					Request:    r,
				}, nil
			}
			return nil, errors.New("connection reset")
		}))
		s := &scraper{BaseScraper: scraperutil.BaseScraper{Client: client, RateLimiter: ratelimit.NewLimiter(0)}, productClient: client}
		_, err := s.GetURL(context.Background(), "GANA-2850")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "connection reset")
		assert.Equal(t, int32(2), hits.Load())
	})
}

func TestBatch6_ExtractRatingStopsAtFirstAggregateStarAndVotes(t *testing.T) {
	html := `<html><body>
		<div class="summary"><span class="star_icon"></span><span class="star_40"></span><span class="review_cnt">N/A</span><span class="review_cnt">42</span></div>
		<div class="customer_review"><span class="star_10"></span><span class="review_cnt">1</span></div>
	</body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)

	r := extractRating(doc)
	require.NotNil(t, r)
	assert.InDelta(t, 8.0, r.Score, 0.001)
	assert.Equal(t, 42, r.Votes)
}

func TestBatch6_ExtractCoverAndScreenshotsResolveRelativeAndProtocolRelativeURLs(t *testing.T) {
	html := `<html><body>
		<a class="link_magnify" href="//cdn.mgstage.com/images/jacket.jpg"></a>
		<a class="sample_image" href="//cdn.mgstage.com/images/sample1.jpg"></a>
		<a class="sample_image" href="images/sample2.jpg"></a>
	</body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)

	assert.Equal(t, "https://cdn.mgstage.com/images/jacket.jpg", extractCoverURL(doc))
	assert.Equal(t, []string{
		"https://cdn.mgstage.com/images/sample1.jpg",
		"https://www.mgstage.com/images/sample2.jpg",
	}, extractScreenshots(doc))
}
