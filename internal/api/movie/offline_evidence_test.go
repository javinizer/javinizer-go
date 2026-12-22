package movie

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func evidenceMovieRouter(deps MovieDeps, rescrape bool) (*gin.Engine, *http.Request) {
	r := gin.New()
	r.Use(gin.Recovery())
	path, body := "/scrape", `{"id":"TEST-001","show_offline_evidence":true}`
	if rescrape {
		r.POST("/movies/:id/rescrape", rescrapeMovie(deps))
		path = "/movies/TEST-001/rescrape"
		body = `{"selected_scrapers":["r18dev"],"show_offline_evidence":true}`
	} else {
		r.POST("/scrape", scrapeMovie(deps))
	}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return r, req
}

type evidenceCancelPoster struct{ entered chan context.Context }

func (p evidenceCancelPoster) GeneratePoster(ctx context.Context, _ string, _ *models.Movie) error {
	p.entered <- ctx
	<-ctx.Done()
	return ctx.Err()
}

func TestOfflineEvidenceMovieCancelledAdmissionSkipsWorkflow(t *testing.T) {
	for _, rescrape := range []bool{false, true} {
		t.Run(map[bool]string{false: "scrape", true: "rescrape"}[rescrape], func(t *testing.T) {
			released, called := false, false
			deps := MovieDeps{WorkflowFn: func() workflow.WorkflowInterface { called = true; return nil }, BeginOfflineEvidence: func(ctx context.Context, _ bool) (context.Context, func(), error) {
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				return cancelled, func() { released = true }, nil
			}}
			r, req := evidenceMovieRouter(deps, rescrape)
			response := httptest.NewRecorder()
			r.ServeHTTP(response, req)
			require.Equal(t, http.StatusGatewayTimeout, response.Code)
			require.True(t, released)
			require.False(t, called)
		})
	}
}

func TestOfflineEvidenceMovieShutdownReachesPosterAndJoins(t *testing.T) {
	for _, rescrape := range []bool{false, true} {
		t.Run(map[bool]string{false: "scrape", true: "rescrape"}[rescrape], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := core.NewAPIRuntime(nil)
				defer rt.Shutdown()
				poster := evidenceCancelPoster{entered: make(chan context.Context, 1)}
				wf := auditWorkflow{run: func(ctx context.Context) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
					return &scrape.ScrapeResult{Status: scrape.StatusCompleted, Movie: &models.Movie{ID: "TEST-001"}, OfflineEvidence: scrapeevidence.Resolve(ctx, nil, false)}, &workflow.OrchestrationMeta{}, nil
				}}
				deps := MovieDeps{WorkflowFn: func() workflow.WorkflowInterface { return wf }, PosterGen: poster, BeginOfflineEvidence: rt.BeginOfflineScrapeEvidence}
				r, req := evidenceMovieRouter(deps, rescrape)
				response := httptest.NewRecorder()
				served := make(chan struct{})
				go func() { r.ServeHTTP(response, req); close(served) }()
				synctest.Wait()
				ctx := <-poster.entered
				require.NoError(t, ctx.Err())
				rt.Shutdown()
				synctest.Wait()
				<-served
				require.ErrorIs(t, ctx.Err(), context.Canceled)
				require.Equal(t, http.StatusGatewayTimeout, response.Code)
				require.NotContains(t, response.Body.String(), "offline_evidence")
				// Closed admission must precede workflow access even after HTTP drain.
				deps.WorkflowFn = func() workflow.WorkflowInterface { t.Fatal("workflow touched after shutdown"); return nil }
				r, req = evidenceMovieRouter(deps, rescrape)
				response = httptest.NewRecorder()
				r.ServeHTTP(response, req)
				require.Equal(t, http.StatusServiceUnavailable, response.Code)
			})
		})
	}
}

type evidenceAuditDeadlineRepo struct {
	database.HistoryRepositoryInterface
	create func(context.Context, *models.History) error
}

func (r evidenceAuditDeadlineRepo) Create(ctx context.Context, history *models.History) error {
	return r.create(ctx, history)
}

func TestOfflineEvidenceMovieTimeoutAuditKeepsOperationDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		deadline := time.Now().Add(time.Second)
		ctx, cancel := context.WithDeadline(t.Context(), deadline)
		defer cancel()
		calls := 0
		history := evidenceAuditDeadlineRepo{create: func(ctx context.Context, record *models.History) error {
			calls++
			got, ok := ctx.Deadline()
			require.True(t, ok)
			require.Equal(t, deadline, got, "audit must not get a fresh detached five seconds")
			require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
			require.Equal(t, models.HistoryStatusFailed, record.Status)
			require.Equal(t, "scrape timed out", record.ErrorMessage)
			return ctx.Err()
		}}
		wf := auditWorkflow{run: func(ctx context.Context) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
			<-ctx.Done()
			return nil, nil, ctx.Err()
		}}
		router, request := evidenceMovieRouter(MovieDeps{HistoryRepo: history, WorkflowFn: func() workflow.WorkflowInterface { return wf }}, false)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request.WithContext(ctx))
		require.Equal(t, http.StatusGatewayTimeout, response.Code)
		require.Equal(t, 1, calls)
		require.NotContains(t, response.Body.String(), "offline_evidence")
	})
}
