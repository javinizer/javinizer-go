package javstash

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/aggregator"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/require"
)

// A rejected API key must surface as a blocked scrape, not as "movie not
// found", so the user fixes the key instead of chasing a missing movie.
func TestRejectedAPIKeyFailsScrapeAsBlocked(t *testing.T) {
	responses := map[string]func(http.ResponseWriter){
		"HTTP 401": func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusUnauthorized)
		},
		"GraphQL Not authorized": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"errors": [{"message": "Not authorized"}]}`))
		},
	}
	for name, respond := range responses {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { respond(w) }))
			defer server.Close()

			s := newScraper(&models.ScraperSettings{Enabled: true, APIKey: "wrong-key", BaseURL: server.URL}, nil, models.FlareSolverrConfig{})
			registry := scraperutil.NewScraperRegistry()
			registry.RegisterInstance(s)
			priority := []string{s.Name()}
			agg := aggregator.New(&aggregator.Config{Metadata: &aggregator.MetadataConfig{}, ScrapersPriority: priority}, nil, nil, nil)
			engine := scrape.New(registry, agg, nil, nil, &scrape.Config{ScrapersPriority: priority, QueryTimeout: 5 * time.Second}, nil)

			result, err := engine.Scrape(context.Background(), scrape.ScrapeCmd{MovieID: "IPX-535", ForceRefresh: true})

			require.NoError(t, err)
			require.Equal(t, scrape.StatusFailed, result.Status)
			require.Equal(t, models.ScraperErrorKindBlocked, result.FailureKind, "message: %s", result.Message)
			require.Equal(t, []string{"javstash"}, result.FailureScrapers)
		})
	}
}
