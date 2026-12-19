package libredmm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScrapeURLV4_Disabled(t *testing.T) {
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New(),
			Enabled:     false,
			BaseURL:     "https://www.libredmm.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: false},
		},
		pollInterval:    0,
		maxPollAttempts: 1,
	}

	result, err := s.ScrapeURL(context.Background(), "https://www.libredmm.com/movies/ABC-123")
	assert.Nil(t, result)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

func TestScrapeURLV4_NotHandled(t *testing.T) {
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New(),
			Enabled:     true,
			BaseURL:     "https://www.libredmm.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
		pollInterval:    0,
		maxPollAttempts: 1,
	}

	result, err := s.ScrapeURL(context.Background(), "https://example.com/movies/ABC-123")
	assert.Nil(t, result)
	assert.Error(t, err)
}

func TestSearchV4_Disabled(t *testing.T) {
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New(),
			Enabled:     false,
			BaseURL:     "https://www.libredmm.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: false},
		},
		pollInterval:    0,
		maxPollAttempts: 1,
	}

	result, err := s.Search(context.Background(), "ABC-123")
	assert.Nil(t, result)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

func TestSearchV4_Success(t *testing.T) {
	payload := apiResponse{
		Movie: &moviePayload{
			Code:        "ABC-123",
			BaseCode:    "ABC-123",
			Title:       "Search Movie",
			ReleaseDate: "2024-03-20",
			Cover:       &coverPayload{URL: "https://pics.dmm.co.jp/cover2.jpg"},
			Makers:      []namedEntity{{ID: 1, Name: "Studio X"}},
			Genres:      []namedEntity{{ID: 2, Name: "Action"}},
		},
	}
	payloadBytes, _ := json.Marshal(payload)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		w.Write(payloadBytes)
	}))
	defer ts.Close()

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New().SetBaseURL(ts.URL),
			Enabled:     true,
			BaseURL:     ts.URL,
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
		pollInterval:    0,
		maxPollAttempts: 1,
	}

	result, err := s.Search(context.Background(), "ABC-123")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "ABC-123", result.ID)
	assert.Equal(t, "Search Movie", result.Title)
}

func TestSearchV4_NotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
	}))
	defer ts.Close()

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New().SetBaseURL(ts.URL),
			Enabled:     true,
			BaseURL:     ts.URL,
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
		pollInterval:    0,
		maxPollAttempts: 1,
	}

	result, err := s.Search(context.Background(), "ABC-123")
	assert.Nil(t, result)
	assert.Error(t, err)
}

func TestCanHandleURLV4(t *testing.T) {
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Enabled:  true,
			Settings: models.ScraperSettings{Enabled: true},
		},
	}

	assert.True(t, s.CanHandleURL("https://www.libredmm.com/movies/ABC-123"))
	assert.True(t, s.CanHandleURL("https://libredmm.com/movies/ABC-123"))
	assert.False(t, s.CanHandleURL("https://example.com/movies/ABC-123"))
	assert.False(t, s.CanHandleURL(""))
}

func TestExtractIDFromURLV4(t *testing.T) {
	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Enabled:  true,
			Settings: models.ScraperSettings{Enabled: true},
		},
	}

	id, err := s.ExtractIDFromURL("https://www.libredmm.com/movies/ABC-123")
	assert.NoError(t, err)
	assert.Equal(t, "ABC-123", id)

	id, err = s.ExtractIDFromURL("https://www.libredmm.com/movies/ABC-123.json")
	assert.NoError(t, err)
	assert.Equal(t, "ABC-123", id)

	id, err = s.ExtractIDFromURL("https://www.libredmm.com/?q=ABC-123")
	assert.NoError(t, err)
	assert.Equal(t, "ABC-123", id)
}

func TestStripJSONSuffixV4(t *testing.T) {
	assert.Equal(t, "ABC-123", stripJSONSuffix("ABC-123.json"))
	assert.Equal(t, "ABC-123", stripJSONSuffix("ABC-123"))
}
