package libredmm

import (
	"context"
	"encoding/json"
	"fmt"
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

// TestSearchV3_SuccessWithMockServer tests Search with a mock JSON server
func TestSearchV3_SuccessWithMockServer(t *testing.T) {
	payload := apiResponse{
		Movie: &moviePayload{
			Code:           "AB-123",
			BaseCode:       "AB-123",
			Title:          "Test Movie Title",
			ReleaseDate:    "2024-01-15",
			RuntimeMinutes: 120,
			Directors:      []namedEntity{{ID: 1, Name: "Director A"}},
			Makers:         []namedEntity{{ID: 2, Name: "Studio X"}},
			Labels:         []namedEntity{{ID: 3, Name: "Label Y"}},
			Genres:         []namedEntity{{ID: 4, Name: "Drama"}, {ID: 5, Name: "Romance"}},
			Cover:          &coverPayload{URL: "https://example.com/cover.jpg"},
			Actresses: []actressPayload{
				{ID: 10, Name: "山田花子", ImageURL: "https://example.com/actress.jpg"},
			},
			Review: &reviewPayload{Average: 4.5, Count: 7},
		},
	}
	payloadJSON, _ := json.Marshal(payload)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, string(payloadJSON))
	}))
	defer ts.Close()

	scraper := &scraper{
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

	result, err := scraper.Search(context.Background(), "AB-123")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "AB-123", result.ID)
	assert.Equal(t, "Test Movie Title", result.Title)
	assert.Equal(t, "Studio X", result.Maker)
	assert.Equal(t, "Director A", result.Director)
	assert.Equal(t, 120, result.Runtime)
}

// TestScrapeURLV3_SuccessWithMockServer tests ScrapeURL with a mock JSON server
func TestScrapeURLV3_SuccessWithMockServer(t *testing.T) {
	payload := apiResponse{
		Movie: &moviePayload{
			Code:           "CD-456",
			BaseCode:       "CD-456",
			Title:          "ScrapeURL Movie",
			ReleaseDate:    "2024-02-20",
			RuntimeMinutes: 90,
			Makers:         []namedEntity{{ID: 1, Name: "Studio Z"}},
			Genres:         []namedEntity{{ID: 2, Name: "Action"}},
			Cover:          &coverPayload{URL: "https://example.com/cover2.jpg"},
		},
	}
	payloadJSON, _ := json.Marshal(payload)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, string(payloadJSON))
	}))
	defer ts.Close()

	scraper := &scraper{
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

	// Use a libredmm.com URL so CanHandleURL passes
	result, err := scraper.ScrapeURL(context.Background(), "https://www.libredmm.com/movies/CD-456")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "CD-456", result.ID)
}

// TestScrapeURLV3_DisabledScraper tests ScrapeURL with disabled scraper
func TestScrapeURLV3_DisabledScraper(t *testing.T) {
	scraper := &scraper{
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

	_, err := scraper.ScrapeURL(context.Background(), "https://www.libredmm.com/movies/AB-123")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

// TestSearchV3_DisabledScraper tests Search with disabled scraper
func TestSearchV3_DisabledScraper(t *testing.T) {
	scraper := &scraper{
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

	_, err := scraper.Search(context.Background(), "AB-123")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

// TestSearchV3_404Response tests Search when server returns 404
func TestSearchV3_404Response(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"err":"not found"}`)
	}))
	defer ts.Close()

	scraper := &scraper{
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

	_, err := scraper.Search(context.Background(), "MISSING-001")
	require.Error(t, err)
}

// TestSearchV3_502Response tests Search when server returns 502
func TestSearchV3_502Response(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, `{"err":"bad gateway"}`)
	}))
	defer ts.Close()

	scraper := &scraper{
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

	_, err := scraper.Search(context.Background(), "AB-123")
	require.Error(t, err)
}

// TestSearchV3_202Polling tests Search when server returns 202 (processing)
func TestSearchV3_202Polling(t *testing.T) {
	callCount := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.Header().Set("Content-Type", "application/json")
		if callCount < 2 {
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"err":"processing"}`)
		} else {
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, `{"movie":{"code":"AB-789","base_code":"AB-789","title":"Polled Movie","makers":[{"id":1,"name":"Studio P"}]}}`)
		}
	}))
	defer ts.Close()

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New().SetBaseURL(ts.URL),
			Enabled:     true,
			BaseURL:     ts.URL,
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
		pollInterval:    0,
		maxPollAttempts: 3,
	}

	result, err := scraper.Search(context.Background(), "AB-789")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "AB-789", result.ID)
	assert.Equal(t, "Polled Movie", result.Title)
}

// TestSearchV3_PollTimeout tests Search when 202 polling exhausts attempts
func TestSearchV3_PollTimeout(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"err":"still processing"}`)
	}))
	defer ts.Close()

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New().SetBaseURL(ts.URL),
			Enabled:     true,
			BaseURL:     ts.URL,
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
		pollInterval:    0,
		maxPollAttempts: 2,
	}

	_, err := scraper.Search(context.Background(), "AB-999")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "still processing")
}

// TestSearchV3_ErrorInPayload tests Search when payload contains an error message
func TestSearchV3_ErrorInPayload(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"err":"movie not found in database"}`)
	}))
	defer ts.Close()

	scraper := &scraper{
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

	_, err := scraper.Search(context.Background(), "AB-404")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "movie not found in database")
}

// TestSearchV3_OtherStatus tests Search with unexpected status code
func TestSearchV3_OtherStatus(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"err":"internal error"}`)
	}))
	defer ts.Close()

	scraper := &scraper{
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

	_, err := scraper.Search(context.Background(), "AB-500")
	require.Error(t, err)
}

// TestGetURLCtxV3_Various tests getURLCtx with various inputs
func TestGetURLCtxV3_Various(t *testing.T) {
	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      resty.New(),
			Enabled:     true,
			BaseURL:     "https://www.libredmm.com",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	t.Run("empty ID", func(t *testing.T) {
		_, err := scraper.GetURL(context.Background(), "")
		require.Error(t, err)
	})

	t.Run("libredmm URL input", func(t *testing.T) {
		url, err := scraper.GetURL(context.Background(), "https://www.libredmm.com/movies/AB-123")
		require.NoError(t, err)
		assert.Contains(t, url, "AB-123")
	})

	t.Run("plain ID", func(t *testing.T) {
		url, err := scraper.GetURL(context.Background(), "AB-123")
		require.NoError(t, err)
		assert.Contains(t, url, "AB-123")
	})
}

// TestNormalizeMovieURLV3 tests normalizeMovieURL with various inputs
func TestNormalizeMovieURLV3(t *testing.T) {
	t.Run("non-URL input", func(t *testing.T) {
		_, ok := normalizeMovieURL("AB-123", "https://www.libredmm.com")
		assert.False(t, ok)
	})

	t.Run("different host", func(t *testing.T) {
		_, ok := normalizeMovieURL("https://example.com/movies/AB-123", "https://www.libredmm.com")
		assert.False(t, ok)
	})

	t.Run("search URL with q param", func(t *testing.T) {
		result, ok := normalizeMovieURL("https://www.libredmm.com/search?q=AB-123", "https://www.libredmm.com")
		assert.True(t, ok)
		assert.Contains(t, result, "AB-123")
	})

	t.Run("movies path", func(t *testing.T) {
		result, ok := normalizeMovieURL("https://www.libredmm.com/movies/AB-123", "https://www.libredmm.com")
		assert.True(t, ok)
		assert.Contains(t, result, "AB-123")
	})

	t.Run("cid path", func(t *testing.T) {
		result, ok := normalizeMovieURL("https://www.libredmm.com/cid/AB-123", "https://www.libredmm.com")
		assert.True(t, ok)
		assert.Contains(t, result, "AB-123")
	})

	t.Run("movies path with empty id", func(t *testing.T) {
		_, ok := normalizeMovieURL("https://www.libredmm.com/movies/", "https://www.libredmm.com")
		assert.False(t, ok)
	})
}

// TestStripANSICodesV3 tests stripANSICodes with various inputs
func TestStripANSICodesV3(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"clean JSON", `{"key":"value"}`, `{"key":"value"}`},
		{"ANSI prefix", "\x1b[32m{\"key\":\"value\"}", `{"key":"value"}`},
		{"bare ESC", "\x1b{\"key\":\"value\"}", `{"key":"value"}`},
		{"control chars", "\x00\x01{\"key\":\"value\"}", `{"key":"value"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, stripANSICodes(tt.input))
		})
	}
}

// TestStripJSONSuffixV3 tests stripJSONSuffix
func TestStripJSONSuffixV3(t *testing.T) {
	assert.Equal(t, "https://www.libredmm.com/movies/AB-123", stripJSONSuffix("https://www.libredmm.com/movies/AB-123.json"))
	assert.Equal(t, "not-a-url", stripJSONSuffix("not-a-url.json"))
	assert.Equal(t, "https://www.libredmm.com/movies/AB-123", stripJSONSuffix("https://www.libredmm.com/movies/AB-123"))
}

// TestExtractIDFromURLV3 tests extractIDFromURL with various inputs
func TestExtractIDFromURLV3(t *testing.T) {
	assert.Equal(t, "AB-123", extractIDFromURL("https://www.libredmm.com/movies/AB-123"))
	assert.Equal(t, "AB-123", extractIDFromURL("https://www.libredmm.com/movies/AB-123.json"))
	assert.Equal(t, "AB-123", extractIDFromURL("https://www.libredmm.com/cid/AB-123"))
	assert.Equal(t, "AB-123", extractIDFromURL("https://www.libredmm.com/cid/AB-123?cid=AB-123"))
	assert.Equal(t, "", extractIDFromURL(""))
}
