package aventertainment

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
)

// testSettings creates test scraper settings
func testSettings(enabled bool) models.ScraperSettings {
	return models.ScraperSettings{
		Enabled:   enabled,
		RateLimit: 0,
		UserAgent: "Test Agent",
	}
}

// TestSearchWithParseError tests search behavior when parsing fails
func TestSearchWithParseError(t *testing.T) {
	// Create a server that returns empty HTML (no search results)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html><body></body></html>"))
	}))
	defer server.Close()

	settings := testSettings(true)
	settings.BaseURL = server.URL
	scraper := newScraper(&settings, nil, models.FlareSolverrConfig{})

	// When no results are found, Search should return an error
	_, err := scraper.Search(context.Background(), "IPX-123")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

// TestScraperName tests the Name method
func TestScraperName(t *testing.T) {
	settings := testSettings(true)
	scraper := newScraper(&settings, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "aventertainment", scraper.Name())
}

// TestResolveDownloadProxyForHost tests proxy resolution
func TestResolveDownloadProxyForHost(t *testing.T) {
	settings := testSettings(true)
	scraper := newScraper(&settings, nil, models.FlareSolverrConfig{})

	// Test with AVEntertainment host - www prefix should not match suffix
	_, _, ok := scraper.ResolveDownloadProxyForHost("www.aventertainments.com")
	assert.True(t, ok, "Should return true for aventertainments.com host")

	_, _, ok = scraper.ResolveDownloadProxyForHost("example.com")
	assert.False(t, ok, "Should return false for non-aventertainment host")

	_, _, ok = scraper.ResolveDownloadProxyForHost("")
	assert.False(t, ok, "Should return false for empty host")
}
