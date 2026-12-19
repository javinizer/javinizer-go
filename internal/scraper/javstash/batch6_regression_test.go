package javstash

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSearchAmbiguousSceneCodes(t *testing.T) {
	first := scene{ID: "a", Code: "259LUXU-1500", Title: "First"}
	second := scene{ID: "b", Code: "300LUXU-1500", Title: "Second"}
	exact := scene{ID: "c", Code: "LUXU-1500", Title: "Exact"}
	for _, tc := range []struct {
		name   string
		scenes []scene
		want   *scene
	}{
		{"conflicting prefixes", []scene{first, second}, nil},
		{"reversed prefixes", []scene{second, first}, nil},
		{"later exact match", []scene{first, second, exact}, &exact},
		{"one possible prefix", []scene{first}, &first},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var response graphQLResponse
			response.Data.SearchScene = tc.scenes
			body, err := json.Marshal(response)
			require.NoError(t, err)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			}))
			defer srv.Close()
			s := &scraper{BaseScraper: scraperutil.BaseScraper{Enabled: true, Client: NewTestClient(srv), BaseURL: srv.URL + "/graphql", RateLimiter: ratelimit.NewLimiter(0)}, apiKey: "key"}
			got, err := s.Search(t.Context(), "LUXU-1500")
			if tc.want == nil {
				require.Nil(t, got)
				se, ok := models.AsScraperError(err)
				require.True(t, ok)
				require.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want.Code, got.ID)
			require.Equal(t, tc.want.Title, got.Title)
		})
	}
}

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
			BaseScraper: scraperutil.BaseScraper{
				Enabled:     true,
				Client:      NewTestClient(srv),
				BaseURL:     srv.URL + "/graphql",
				RateLimiter: ratelimit.NewLimiter(0),
			},
			apiKey: "key",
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
			BaseScraper: scraperutil.BaseScraper{
				Enabled:     true,
				Client:      NewTestClient(srv),
				BaseURL:     srv.URL + "/graphql",
				RateLimiter: ratelimit.NewLimiter(0),
			},
			apiKey: "key",
		}
		_, err := s.Search(context.Background(), "IPX-535")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
	})
}
