package javbus

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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

func TestBatch6_GetURLCtxPropagatesErrorsAndAbortsOnBlockOrRateLimit(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusUnavailableForLegalReasons, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(status)
			}))
			defer srv.Close()

			s := &scraper{
				BaseScraper: scraperutil.BaseScraper{
					Client:      resty.New(),
					BaseURL:     srv.URL,
					RateLimiter: ratelimit.NewLimiter(0),
				},
			}
			_, err := s.GetURL(context.Background(), "IPX-535")
			require.Error(t, err)
			se, ok := models.AsScraperError(err)
			require.True(t, ok)
			assert.Equal(t, status, se.StatusCode)
			assert.Equal(t, int32(1), hits.Load())
		})
	}

	t.Run("503 surfaced instead of NotFound", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		s := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client:      resty.New(),
				BaseURL:     srv.URL,
				RateLimiter: ratelimit.NewLimiter(0),
			},
		}
		_, err := s.GetURL(context.Background(), "IPX-535")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusServiceUnavailable, se.StatusCode)
	})

	t.Run("transport error surfaced instead of NotFound", func(t *testing.T) {
		s := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client: resty.New().SetRetryCount(0).SetTransport(offlineFixtureTransport(func(*http.Request) (*http.Response, error) {
					return nil, errors.New("dial tcp failed")
				})),
				BaseURL:     "https://javbus.local",
				RateLimiter: ratelimit.NewLimiter(0),
			},
		}
		_, err := s.GetURL(context.Background(), "IPX-535")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "dial tcp failed")
	})
}

func TestBatch6_ExtractCoverURLReadsDataSrcAndDataOriginal(t *testing.T) {
	cases := []struct {
		name string
		html string
		want string
	}{
		{
			name: "data-src",
			html: `<a class="bigImage"><img data-src="/pics/cover/abc_b.jpg"></a>`,
			want: "https://www.javbus.com/pics/cover/abc_b.jpg",
		},
		{
			name: "data-original",
			html: `<div id="cover"><img data-original="/pics/cover/def_b.jpg"></div>`,
			want: "https://www.javbus.com/pics/cover/def_b.jpg",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(tc.html))
			require.NoError(t, err)
			assert.Equal(t, tc.want, extractCoverURL(doc, "https://www.javbus.com/IPX-535"))
		})
	}
}

func TestBatch6_ExtractActressesResolvesRelativeThumbURLs(t *testing.T) {
	html := `<div id="avatar-waterfall">
		<a href="/star/abc"><img src="/pics/actress/abc_a.jpg" title="Momo Sakura"></a>
	</div>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	require.NoError(t, err)
	got := extractActresses(doc, "https://www.javbus.com/IPX-535")
	require.Len(t, got, 1)
	assert.Equal(t, "https://www.javbus.com/pics/actress/abc_a.jpg", got[0].ThumbURL)
}
