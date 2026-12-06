package javstash

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBatch6_SearchMatchesSceneCodeInsteadOfBlindlyPickingIndexZero(t *testing.T) {
	t.Run("picks second scene matching requested code", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"searchScene":[
				{"id":"wrong-1","code":"IPX-536","title":"Wrong Movie"},
				{"id":"right-2","code":"IPX-535","title":"Right Movie"}
			]}}`))
		}))
		defer srv.Close()

		s := &scraper{
			enabled:     true,
			client:      NewTestClient(srv),
			apiKey:      "key",
			baseURL:     srv.URL + "/graphql",
			rateLimiter: ratelimit.NewLimiter(0),
		}
		res, err := s.Search(context.Background(), "IPX-535")
		require.NoError(t, err)
		assert.Equal(t, "IPX-535", res.ID)
		assert.Equal(t, "Right Movie", res.Title)
	})

	t.Run("returns NotFound when no scene code matches", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"searchScene":[
				{"id":"wrong-1","code":"IPX-536","title":"Wrong Movie"},
				{"id":"wrong-2","code":"SSIS-001","title":"Other Movie"}
			]}}`))
		}))
		defer srv.Close()

		s := &scraper{
			enabled:     true,
			client:      NewTestClient(srv),
			apiKey:      "key",
			baseURL:     srv.URL + "/graphql",
			rateLimiter: ratelimit.NewLimiter(0),
		}
		_, err := s.Search(context.Background(), "IPX-535")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
	})
}
