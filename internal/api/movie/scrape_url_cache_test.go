package movie

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type urlPageSource struct{ mockScraperWithResults }

func (s *urlPageSource) CanHandleURL(string) bool                { return true }
func (s *urlPageSource) ExtractIDFromURL(string) (string, error) { return s.result.ID, nil }
func (s *urlPageSource) ScrapeURL(context.Context, string) (*models.ScraperResult, error) {
	copy := *s.result
	return &copy, nil
}

func TestScrapeByURLWithoutForceReplacesStaleSavedMovie(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	cfg := config.DefaultConfig(nil, nil)
	cfg.Scrapers.Priority = []string{"r18dev"}
	deps := createTestDeps(t, cfg, "")
	_, err := deps.Repos.MovieRepo.Upsert(ctx, &models.Movie{ID: "URLFIX-101", ContentID: "urlfix00101", Title: "STALE CACHED TITLE"})
	require.NoError(t, err)
	deps.CoreDeps.GetRegistry().RegisterInstance(&urlPageSource{mockScraperWithResults{name: "r18dev", enabled: true, result: &models.ScraperResult{
		Source: "r18dev", ID: "URLFIX-101", ContentID: "urlfix00101", Title: "FRESH FROM URL",
	}}})
	movieDeps := NewMovieDeps(deps.Repos.MovieRepo, WithWorkflow(testkit.GetTestRuntime(deps).GetWorkflow))
	router := gin.New()
	router.POST("/scrape", scrapeMovie(movieDeps))

	req := httptest.NewRequest(http.MethodPost, "/scrape", bytes.NewBufferString(`{"id":"https://example.test/v/URLFIX-101"}`))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var body contracts.ScrapeResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	assert.False(t, body.Cached)
	require.NotNil(t, body.Movie)
	assert.Equal(t, "FRESH FROM URL", body.Movie.Title)
	saved, err := deps.Repos.MovieRepo.FindByID(ctx, "URLFIX-101")
	require.NoError(t, err)
	assert.Equal(t, "FRESH FROM URL", saved.Title)
	assert.Equal(t, "urlfix00101", saved.ContentID)
}
