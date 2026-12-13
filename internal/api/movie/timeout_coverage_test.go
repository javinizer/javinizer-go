package movie

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/timeout/stalltest"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type slowWorkflow struct {
	workflow.WorkflowInterface
	delay  time.Duration
	failed *scrape.ScrapeResult
}

func (w slowWorkflow) Scrape(_ context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	time.Sleep(w.delay)
	if w.failed != nil {
		return w.failed, &workflow.OrchestrationMeta{}, nil
	}
	id := cmd.MovieID
	if id == "" {
		id = cmd.RawInput
	}
	return &scrape.ScrapeResult{Status: scrape.StatusCompleted, Movie: &models.Movie{ID: id}}, &workflow.OrchestrationMeta{}, nil
}

func (w slowWorkflow) Compare(context.Context, workflow.CompareCmd) (*workflow.CompareResult, error) {
	time.Sleep(w.delay)
	return &workflow.CompareResult{}, nil
}

var timedOutScrape = &scrape.ScrapeResult{
	Status:          scrape.StatusFailed,
	Message:         "No results from any scraper: r18dev: scrape timed out",
	FailureKind:     models.ScraperErrorKindUnavailable,
	FailureScrapers: []string{"r18dev"},
}

func serveMovieRoute(t *testing.T, deps MovieDeps, method, route, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	router := gin.New()
	switch {
	case strings.HasSuffix(route, "/rescrape"):
		router.POST(route, rescrapeMovie(deps))
	case strings.HasSuffix(route, "/compare-nfo"):
		router.POST(route, compareNFO(deps))
	default:
		router.POST(route, scrapeMovie(deps))
	}
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestMovieRoutesSucceedWhenScrapeOutlastsRequestTimeout(t *testing.T) {
	tmpDir := t.TempDir()
	nfoPath := filepath.Join(tmpDir, "test.nfo")
	require.NoError(t, os.WriteFile(nfoPath, []byte("<movie></movie>"), 0644))
	compareBody, err := json.Marshal(map[string]any{"nfo_path": nfoPath, "selected_scrapers": []string{"r18dev"}})
	require.NoError(t, err)

	for _, tc := range []struct{ name, route, target, body string }{
		{"scrape", "/scrape", "/scrape", `{"id":"TEST-001"}`},
		{"rescrape", "/movies/:id/rescrape", "/movies/TEST-001/rescrape", `{"selected_scrapers":["r18dev"]}`},
		{"compare", "/movies/:id/compare-nfo", "/movies/TEST-001/compare-nfo", string(compareBody)},
		{"scrape with offline evidence", "/scrape", "/scrape", `{"id":"TEST-001","show_offline_evidence":true}`},
		{"rescrape with offline evidence", "/movies/:id/rescrape", "/movies/TEST-001/rescrape", `{"selected_scrapers":["r18dev"],"show_offline_evidence":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := MovieDeps{
				WorkflowFn:  func() workflow.WorkflowInterface { return slowWorkflow{delay: 50 * time.Millisecond} },
				AllowedDirs: []string{tmpDir},
			}
			w := serveMovieRoute(t, deps, http.MethodPost, tc.route, tc.target, tc.body)
			assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
		})
	}
}

func TestRescrapeCancelledDuringWorkflowDiscardsResult(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	poster := &auditPoster{}
	wf := auditWorkflow{run: func(scrapeCtx context.Context) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
		require.NoError(t, scrapeCtx.Err())
		cancel()
		return &scrape.ScrapeResult{Status: scrape.StatusCompleted, Movie: &models.Movie{ID: "TEST-001"}}, &workflow.OrchestrationMeta{}, nil
	}}
	router, req := evidenceMovieRouter(MovieDeps{WorkflowFn: func() workflow.WorkflowInterface { return wf }, PosterGen: poster}, true)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req.WithContext(ctx))

	require.Equal(t, http.StatusGatewayTimeout, response.Code)
	require.JSONEq(t, `{"error":"scrape timed out"}`, response.Body.String())
	require.Zero(t, poster.calls)
}
func TestMovieRoutesReturnGatewayTimeoutWhenScrapersAreUnavailable(t *testing.T) {
	for _, tc := range []struct{ name, route, target, body string }{
		{"scrape", "/scrape", "/scrape", `{"id":"TEST-001"}`},
		{"rescrape", "/movies/:id/rescrape", "/movies/TEST-001/rescrape", `{"selected_scrapers":["r18dev"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := MovieDeps{WorkflowFn: func() workflow.WorkflowInterface { return slowWorkflow{failed: timedOutScrape} }}
			w := serveMovieRoute(t, deps, http.MethodPost, tc.route, tc.target, tc.body)
			assert.Equal(t, http.StatusGatewayTimeout, w.Code)
			assert.JSONEq(t, `{"error":"No results from any scraper: r18dev: scrape timed out"}`, w.Body.String())
		})
	}
}

type unavailableCompareWorkflow struct{ workflow.WorkflowInterface }

func (unavailableCompareWorkflow) Compare(context.Context, workflow.CompareCmd) (*workflow.CompareResult, error) {
	return nil, fmt.Errorf("%w for TEST-001", workflow.ErrScrapeUnavailable)
}

func TestCompareReturnsGatewayTimeoutWhenScrapersAreUnavailable(t *testing.T) {
	tmpDir := t.TempDir()
	nfoPath := filepath.Join(tmpDir, "test.nfo")
	require.NoError(t, os.WriteFile(nfoPath, []byte("<movie></movie>"), 0644))
	body, err := json.Marshal(map[string]any{"nfo_path": nfoPath, "selected_scrapers": []string{"r18dev"}})
	require.NoError(t, err)
	deps := MovieDeps{WorkflowFn: func() workflow.WorkflowInterface { return unavailableCompareWorkflow{} }, AllowedDirs: []string{tmpDir}}

	w := serveMovieRoute(t, deps, http.MethodPost, "/movies/:id/compare-nfo", "/movies/TEST-001/compare-nfo", string(body))

	assert.Equal(t, http.StatusGatewayTimeout, w.Code)
	assert.JSONEq(t, `{"error":"No scraped data available for comparison: scrapers timed out or were unreachable"}`, w.Body.String())
}

func TestStallServer_Requests(t *testing.T) {
	srv := stalltest.New(10 * time.Millisecond)
	defer srv.Close()

	resp, err := http.Get(srv.URL)
	require.NoError(t, err)
	defer resp.Body.Close()

	resp2, err := http.Get(srv.URL)
	require.NoError(t, err)
	defer resp2.Body.Close()

	assert.Equal(t, 2, srv.Requests())
}
