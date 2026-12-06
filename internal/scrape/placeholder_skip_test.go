package scrape

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraper/image/placeholder"
)

type placeholderCapturingScraper struct {
	name            string
	screenshotURL   string
	sawSkipFilter   bool
	placeholderHits *atomic.Int32
}

func (m *placeholderCapturingScraper) Name() string    { return m.name }
func (m *placeholderCapturingScraper) IsEnabled() bool { return true }
func (m *placeholderCapturingScraper) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true}
}
func (m *placeholderCapturingScraper) Close() error { return nil }
func (m *placeholderCapturingScraper) GetURL(context.Context, string) (string, error) {
	return "", nil
}

func (m *placeholderCapturingScraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	m.sawSkipFilter = placeholder.ShouldSkipFilter(ctx)
	urls, _ := placeholder.FilterURLs(ctx, resty.New(), []string{m.screenshotURL}, placeholder.Config{
		Enabled:   true,
		Threshold: 10 * 1024,
		Hashes:    []string{"deadbeef"},
	})
	return &models.ScraperResult{
		Source:        m.name,
		ID:            id,
		Title:         "Test",
		ScreenshotURL: urls,
	}, nil
}

func TestQueryWithBreaker_SkipsPlaceholderFilterBasedOnScreenshotPriority(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Length", "20000")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	t.Run("__skip__ disables placeholder HTTP checks for all scrapers", func(t *testing.T) {
		hits.Store(0)
		s := &Scraper{cfg: &Config{ScreenshotPriority: []string{"__skip__"}}}
		sc := &placeholderCapturingScraper{name: "r18dev", screenshotURL: srv.URL + "/1.jpg", placeholderHits: &hits}

		outcome := s.queryWithBreaker(context.Background(), "DASD-026", "", sc)
		require.NotNil(t, outcome.result)
		assert.True(t, sc.sawSkipFilter)
		assert.Equal(t, int32(0), hits.Load())
	})

	t.Run("exclusive scraper priority skips non-selected scrapers only", func(t *testing.T) {
		hits.Store(0)
		s := &Scraper{cfg: &Config{ScreenshotPriority: []string{"dmm"}}}

		excluded := &placeholderCapturingScraper{name: "libredmm", screenshotURL: srv.URL + "/1.jpg", placeholderHits: &hits}
		excludedOutcome := s.queryWithBreaker(context.Background(), "DASD-026", "", excluded)
		require.NotNil(t, excludedOutcome.result)
		assert.True(t, excluded.sawSkipFilter)
		assert.Equal(t, int32(0), hits.Load())

		included := &placeholderCapturingScraper{name: "dmm", screenshotURL: srv.URL + "/1.jpg", placeholderHits: &hits}
		includedOutcome := s.queryWithBreaker(context.Background(), "DASD-026", "", included)
		require.NotNil(t, includedOutcome.result)
		assert.False(t, included.sawSkipFilter)
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("empty screenshot priority inherits global and runs placeholder checks", func(t *testing.T) {
		hits.Store(0)
		s := &Scraper{cfg: &Config{}}
		sc := &placeholderCapturingScraper{name: "r18dev", screenshotURL: srv.URL + "/1.jpg", placeholderHits: &hits}

		outcome := s.queryWithBreaker(context.Background(), "DASD-026", "", sc)
		require.NotNil(t, outcome.result)
		assert.False(t, sc.sawSkipFilter)
		assert.Equal(t, int32(1), hits.Load())
	})
}
