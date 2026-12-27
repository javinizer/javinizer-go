package movie

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/timeout/stalltest"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func TestMain(m *testing.M) { gin.SetMode(gin.TestMode); os.Exit(m.Run()) }

func decodeJSON[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
	return v
}

func nfoJSON(t *testing.T, path, preset, scalar, array string) string {
	t.Helper()
	b, err := json.Marshal(contracts.NFOComparisonRequest{NFOPath: path, Preset: preset, ScalarStrategy: scalar, ArrayStrategy: array})
	require.NoError(t, err)
	return string(b)
}

func singleRouter(method, path string, h gin.HandlerFunc) *gin.Engine {
	r := gin.New()
	r.Handle(method, path, h)
	return r
}

func doReq(r http.Handler, method, target, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" || method == "POST" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func doCtxReq(ctx context.Context, h gin.HandlerFunc, method, target, body string, params gin.Params) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, target, strings.NewReader(body)).WithContext(ctx)
	if body != "" || method == "POST" {
		c.Request.Header.Set("Content-Type", "application/json")
	}
	c.Params = params
	h(c)
	return w
}

func validateNFOPath(p string, allowed []string) (string, error) {
	return validateNFOPathWithSecurity(p, &core.SecurityNarrowConfig{AllowedDirectories: allowed})
}

func newMovieDeps(t *testing.T, cfg *config.Config) (*core.APIDeps, MovieDeps) {
	t.Helper()
	deps := testkit.CreateTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	md := NewMovieDeps(deps.Repos.MovieRepo, WithWorkflow(rt.GetWorkflow), WithHistoryRepo(deps.Repos.HistoryRepo))
	md.AllowedDirs = rt.GetAPIConfig().AllowedDirectories
	return deps, md
}

func registerMock(reg *scraperutil.ScraperRegistry, id, title string, resErr error) {
	var res *models.ScraperResult
	if resErr == nil {
		res = &models.ScraperResult{Source: "r18dev", ID: id, ContentID: id, Title: title}
	}
	reg.RegisterInstance(testkit.NewMockScraperWithResults("r18dev", true, res, resErr))
}

type errMovieRepo struct {
	database.MovieRepositoryInterface
}

func (errMovieRepo) FindByID(context.Context, string) (*models.Movie, error) {
	return nil, errors.New("db error")
}
func (errMovieRepo) List(context.Context, int, int) ([]models.Movie, error) {
	return nil, errors.New("db error")
}

type stubWorkflow struct {
	workflow.WorkflowInterface
	scrapeFn  func(context.Context) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error)
	compareFn func(context.Context, workflow.CompareCmd) (*workflow.CompareResult, error)
}

func (w stubWorkflow) Scrape(ctx context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	return w.scrapeFn(ctx)
}
func (w stubWorkflow) Compare(ctx context.Context, cmd workflow.CompareCmd) (*workflow.CompareResult, error) {
	return w.compareFn(ctx, cmd)
}

type auditPoster struct {
	calls int
	job   string
	movie *models.Movie
}

func (p *auditPoster) GeneratePoster(_ context.Context, job string, m *models.Movie) error {
	p.calls++
	p.job, p.movie = job, m
	return errors.New("poster unavailable")
}

type stubPosterGen struct{ id string }

func (*stubPosterGen) GeneratePoster(context.Context, string, *models.Movie) error { return nil }
func (*stubPosterGen) CleanupJob(string) error                                     { return nil }

type forcedAPISource struct {
	*testkit.MockScraperWithResults
	result *models.ScraperResult
}

func (s *forcedAPISource) Search(context.Context, string) (*models.ScraperResult, error) {
	cp := *s.result
	return &cp, nil
}

type evidenceCancelPoster struct{ entered chan context.Context }

func (p evidenceCancelPoster) GeneratePoster(ctx context.Context, _ string, _ *models.Movie) error {
	p.entered <- ctx
	<-ctx.Done()
	return ctx.Err()
}

type evidenceAuditDeadlineRepo struct {
	database.HistoryRepositoryInterface
	create func(context.Context, *models.History) error
}

func (r evidenceAuditDeadlineRepo) Create(ctx context.Context, h *models.History) error {
	return r.create(ctx, h)
}

func serveEvidence(md MovieDeps, rescrape bool, ctx context.Context) *httptest.ResponseRecorder {
	r, req := evidenceMovieRouter(md, rescrape)
	w := httptest.NewRecorder()
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	r.ServeHTTP(w, req)
	return w
}

func evidenceMovieRouter(deps MovieDeps, rescrape bool) (*gin.Engine, *http.Request) {
	r := gin.New()
	r.Use(gin.Recovery())
	path, body := "/scrape", `{"id":"TEST-001","show_offline_evidence":true}`
	if rescrape {
		r.POST("/movies/:id/rescrape", rescrapeMovie(deps))
		path, body = "/movies/TEST-001/rescrape", `{"selected_scrapers":["r18dev"],"show_offline_evidence":true}`
	} else {
		r.POST("/scrape", scrapeMovie(deps))
	}
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return r, req
}

func TestScrapeGetAndListMovies(t *testing.T) {
	t.Run("scrape matrix", func(t *testing.T) {
		for _, tc := range []struct {
			name, body string
			cached     bool
			resErr     error
			code       int
			wantHist   models.HistoryStatus
		}{
			{"fresh", `{"id":"IPX-535"}`, false, nil, 200, models.HistoryStatusSuccess},
			{"cached", `{"id":"IPX-535"}`, true, nil, 200, ""},
			{"missing id", `{"invalid":"data"}`, false, nil, 400, ""},
			{"all fail", `{"id":"INVALID-123"}`, false, errors.New("not found"), 404, models.HistoryStatusFailed},
			{"blank id", `{"id":"   "}`, false, errors.New("not found"), 400, ""},
			{"no scrapers", `{"id":"HIST-FAIL"}`, false, nil, 404, models.HistoryStatusFailed},
		} {
			t.Run(tc.name, func(t *testing.T) {
				deps, md := newMovieDeps(t, &config.Config{Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}}})
				if tc.cached {
					_, err := deps.Repos.MovieRepo.Upsert(t.Context(), &models.Movie{ID: "IPX-535", Title: "Cached"})
					require.NoError(t, err)
				} else if tc.code != 400 && tc.name != "no scrapers" {
					registerMock(deps.CoreDeps.GetRegistry(), "IPX-535", "Test Movie", tc.resErr)
				}
				w := doReq(singleRouter("POST", "/scrape", scrapeMovie(md)), "POST", "/scrape", tc.body)
				assert.Equal(t, tc.code, w.Code)
				if tc.code == 200 {
					resp := decodeJSON[contracts.ScrapeResponse](t, w)
					assert.Equal(t, tc.cached, resp.Cached)
					assert.Equal(t, "IPX-535", resp.Movie.ID)
				}
				if tc.wantHist != "" {
					rows, err := deps.Repos.HistoryRepo.ListFiltered(t.Context(), database.HistoryFilter{Operation: models.HistoryOpScrape}, 10, 0)
					require.NoError(t, err)
					require.Len(t, rows, 1)
					assert.Equal(t, tc.wantHist, rows[0].Status)
				}
			})
		}
	})
	t.Run("get list and errors", func(t *testing.T) {
		deps, md := newMovieDeps(t, &config.Config{Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}}})
		assert.Equal(t, 404, doReq(singleRouter("GET", "/movie/:id", getMovie(md)), "GET", "/movie/NO-1", "").Code)
		assert.Empty(t, decodeJSON[contracts.MoviesResponse](t, doReq(singleRouter("GET", "/movies", listMovies(md)), "GET", "/movies", "")).Movies)
		for _, m := range []*models.Movie{{ContentID: "ipx535", ID: "IPX-535", Title: "M1"}, {ContentID: "abc123", ID: "ABC-123", Title: "M2"}} {
			_, err := deps.Repos.MovieRepo.Upsert(t.Context(), m)
			require.NoError(t, err)
		}
		assert.Equal(t, 200, doReq(singleRouter("GET", "/movie/:id", getMovie(md)), "GET", "/movie/IPX-535", "").Code)
		assert.Equal(t, 2, decodeJSON[contracts.MoviesResponse](t, doReq(singleRouter("GET", "/movies", listMovies(md)), "GET", "/movies", "")).Count)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		p := gin.Params{{Key: "id", Value: "IPX-535"}}
		for _, tc := range []struct {
			code    int
			ctx     context.Context
			h       gin.HandlerFunc
			m, u, b string
			params  gin.Params
		}{
			{503, ctx, scrapeMovie(md), "POST", "/scrape", `{"id":"IPX-535"}`, nil},
			{500, t.Context(), scrapeMovie(NewMovieDeps(nil)), "POST", "/scrape", `{"id":"IPX-535"}`, nil},
			{500, t.Context(), listMovies(NewMovieDeps(errMovieRepo{})), "GET", "/movies", "", nil},
			{500, t.Context(), getMovie(NewMovieDeps(errMovieRepo{})), "GET", "/movies/IPX-535", "", p},
			{400, t.Context(), rescrapeMovie(md), "POST", "/movies/IPX-535/rescrape", `{"selected_scrapers":[]}`, p},
			{400, t.Context(), rescrapeMovie(md), "POST", "/movies/IPX-535/rescrape", "bad json", p},
			{500, t.Context(), rescrapeMovie(NewMovieDeps(nil)), "POST", "/movies/IPX-535/rescrape", `{"selected_scrapers":["r18dev"]}`, p},
		} {
			assert.Equal(t, tc.code, doCtxReq(tc.ctx, tc.h, tc.m, tc.u, tc.b, tc.params).Code)
		}
	})
}

func TestAuditRedactionPosterTimeoutAndTranslationWarnings(t *testing.T) {
	t.Run("failure audit redaction", func(t *testing.T) {
		const input, safe = "https://alice:secret@example.com/movie?token=private#session", "https://redacted:redacted@example.com/movie"
		for _, tc := range []struct {
			mode, wantID, wantErr string
			code                  int
			res                   *scrape.ScrapeResult
			err                   error
		}{
			{"timeout", safe, "scrape timed out: " + safe, 504, &scrape.ScrapeResult{Status: scrape.StatusFailed, FailureKind: models.ScraperErrorKindUnavailable, Message: "scrape timed out: " + input}, nil},
			{"workflow error", safe, "fetch failed: " + safe, 500, nil, errors.New("fetch failed: " + input)},
			{"failed scraper", "AUDIT-001", "fetch failed: " + safe, 404, &scrape.ScrapeResult{Status: scrape.StatusFailed, Message: "fetch failed: " + input, ScraperResults: []*models.ScraperResult{{}, {ID: "AUDIT-001"}}}, nil},
			{"cancelled", "", "", 500, nil, context.Canceled},
		} {
			t.Run(tc.mode, func(t *testing.T) {
				d, _ := newMovieDeps(t, &config.Config{})
				wf := stubWorkflow{scrapeFn: func(context.Context) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
					return tc.res, nil, tc.err
				}}
				w := doReq(singleRouter("POST", "/scrape", scrapeMovie(MovieDeps{HistoryRepo: d.Repos.HistoryRepo, WorkflowFn: func() workflow.WorkflowInterface { return wf }})), "POST", "/scrape", `{"id":"`+input+`"}`)
				require.Equal(t, tc.code, w.Code)
				rows, err := d.Repos.HistoryRepo.ListFiltered(t.Context(), database.HistoryFilter{Operation: models.HistoryOpScrape}, 10, 0)
				require.NoError(t, err)
				if tc.err == context.Canceled {
					require.Empty(t, rows)
					return
				}
				require.Len(t, rows, 1)
				assert.Equal(t, tc.wantID, rows[0].MovieID)
				assert.Equal(t, tc.wantErr, rows[0].ErrorMessage)
				assert.Equal(t, safe, rows[0].OriginalPath)
			})
		}
	})
	t.Run("poster hot reload and redaction", func(t *testing.T) {
		mv := &models.Movie{ID: "POSTER-001"}
		wf := stubWorkflow{scrapeFn: func(context.Context) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
			return &scrape.ScrapeResult{Status: scrape.StatusCompleted, Movie: mv}, &workflow.OrchestrationMeta{}, nil
		}}
		pg := &auditPoster{}
		require.Equal(t, 200, doReq(singleRouter("POST", "/scrape", scrapeMovie(MovieDeps{WorkflowFn: func() workflow.WorkflowInterface { return wf }, PosterGen: pg})), "POST", "/scrape", `{"id":"POSTER-001"}`).Code)
		assert.Equal(t, 1, pg.calls)
		assert.Equal(t, models.SentinelJobID().String(), pg.job)
		assert.Same(t, mv, pg.movie)

		dirs, first, second := []string{"/initial"}, &stubPosterGen{id: "1"}, &stubPosterGen{id: "2"}
		var cur poster.PosterGenerator = first
		md := NewMovieDeps(nil, func(d *MovieDeps) { d.AllowedDirs = []string{"/static"} }, func(d *MovieDeps) { d.AllowedDirsFn = func() []string { return dirs } }, WithPosterGenFn(func() poster.PosterGenerator { return cur }))
		assert.Equal(t, []string{"/initial"}, md.getAllowedDirs())
		assert.Same(t, first, md.getPosterGen())
		dirs, cur = []string{"/reloaded"}, second
		assert.Equal(t, []string{"/reloaded"}, md.getAllowedDirs())
		assert.Same(t, second, md.getPosterGen())

		for _, tc := range [][2]string{
			{"https://alice:secret@example.com/path", "https://redacted:redacted@example.com/path"},
			{"https://example.com/path", "https://example.com/path"}, {"IPX-123", "IPX-123"},
			{"https://alice:secret@example.com/%zz", "redacted"}, {"", ""},
			{"https://alice@example.com/path", "https://redacted:redacted@example.com/path"},
			{"https:alice:secret@example.com/path", "redacted"},
			{"https://example.com/path?token=secret", "https://example.com/path"},
			{"https://example.com/path#session", "https://example.com/path"},
		} {
			got := redactURLCredentials(tc[0])
			assert.Equal(t, tc[1], got)
			assert.NotContains(t, got, "alice")
			assert.NotContains(t, got, "secret")
		}
	})
	t.Run("timeouts cancel discard and stall server", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		pg := &auditPoster{}
		wf := stubWorkflow{scrapeFn: func(sc context.Context) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
			require.NoError(t, sc.Err())
			cancel()
			return &scrape.ScrapeResult{Status: scrape.StatusCompleted, Movie: &models.Movie{ID: "TEST-001"}}, &workflow.OrchestrationMeta{}, nil
		}}
		w := serveEvidence(MovieDeps{WorkflowFn: func() workflow.WorkflowInterface { return wf }, PosterGen: pg}, true, ctx)
		require.Equal(t, 504, w.Code)
		require.JSONEq(t, `{"error":"scrape timed out"}`, w.Body.String())
		require.Zero(t, pg.calls)

		timedOut := &scrape.ScrapeResult{Status: scrape.StatusFailed, Message: "No results from any scraper: r18dev: scrape timed out", FailureKind: models.ScraperErrorKindUnavailable}
		for _, rescrape := range []bool{false, true} {
			w = serveEvidence(MovieDeps{WorkflowFn: func() workflow.WorkflowInterface {
				return stubWorkflow{scrapeFn: func(context.Context) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
					return timedOut, &workflow.OrchestrationMeta{}, nil
				}}
			}}, rescrape, nil)
			assert.Equal(t, 504, w.Code)
		}
		tmp := t.TempDir()
		nfo := filepath.Join(tmp, "test.nfo")
		require.NoError(t, os.WriteFile(nfo, []byte("<movie></movie>"), 0o644))
		cwf := stubWorkflow{compareFn: func(context.Context, workflow.CompareCmd) (*workflow.CompareResult, error) {
			return nil, fmt.Errorf("%w for TEST-001", workflow.ErrScrapeUnavailable)
		}}
		assert.Equal(t, 504, doReq(singleRouter("POST", "/movies/:id/compare-nfo", compareNFO(MovieDeps{WorkflowFn: func() workflow.WorkflowInterface { return cwf }, AllowedDirs: []string{tmp}})), "POST", "/movies/TEST-001/compare-nfo", nfoJSON(t, nfo, "", "", "")).Code)

		srv := stalltest.New(10 * time.Millisecond)
		defer srv.Close()
		for range 2 {
			resp, err := http.Get(srv.URL)
			require.NoError(t, err)
			_ = resp.Body.Close()
		}
		assert.Equal(t, 2, srv.Requests())
	})
	t.Run("translation warnings exposed", func(t *testing.T) {
		rl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("rate limited"))
		}))
		defer rl.Close()
		cfg := &config.Config{Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}}}
		cfg.Metadata.Translation = config.TranslationConfig{
			Enabled: true, Provider: "openai", SourceLanguage: "ja", TargetLanguage: "en",
			Fields: config.TranslationFieldsConfig{Title: true},
			OpenAI: config.OpenAITranslationConfig{BaseURL: rl.URL, APIKey: "k", Model: "gpt-4o-mini"},
		}
		d, md := newMovieDeps(t, cfg)
		registerMock(d.CoreDeps.GetRegistry(), "IPX-900", "テスト", nil)
		sr := decodeJSON[contracts.ScrapeResponse](t, doReq(singleRouter("POST", "/scrape", scrapeMovie(md)), "POST", "/scrape", `{"id":"IPX-900"}`))
		assert.Equal(t, "rate_limited", sr.TranslationWarningCode)
		assert.Contains(t, sr.TranslationWarning, "rate limited")
		d.CoreDeps.GetRegistry().RegisterInstance(testkit.NewMockScraperWithResults("r18dev", true, &models.ScraperResult{Source: "r18dev", ID: "IPX-901", Title: "テスト"}, nil))
		mr := decodeJSON[contracts.MovieResponse](t, doReq(singleRouter("POST", "/movies/:id/rescrape", rescrapeMovie(md)), "POST", "/movies/IPX-901/rescrape", `{"selected_scrapers":["r18dev"],"force":true}`))
		assert.Equal(t, "rate_limited", mr.TranslationWarningCode)
		assert.Contains(t, mr.TranslationWarning, "rate limited")
	})
}

func TestForcedRefreshAndOfflineEvidence(t *testing.T) {
	t.Run("forced refresh conflict leaves stored movie readable", func(t *testing.T) {
		for _, tc := range [][3]string{
			{"same_display", "REFRESH-101", "different00101"}, {"changed_display", "OTHER-101", "different00101"},
			{"blank_display", "", "different00101"}, {"changed_display_missing_content", "OTHER-101", ""},
		} {
			t.Run(tc[0], func(t *testing.T) {
				cfg := config.DefaultConfig(nil, nil)
				cfg.Scrapers.Priority = []string{"r18dev"}
				d, md := newMovieDeps(t, cfg)
				old, err := d.Repos.MovieRepo.Upsert(t.Context(), &models.Movie{ID: "REFRESH-101", ContentID: "refresh00101", Title: "Saved title"})
				require.NoError(t, err)
				other, err := d.Repos.MovieRepo.Upsert(t.Context(), &models.Movie{ID: "OTHER-101", ContentID: "different00101", Title: "Saved other"})
				require.NoError(t, err)
				res := &models.ScraperResult{Source: "r18dev", ID: tc[1], ContentID: tc[2], Title: "Different"}
				d.CoreDeps.GetRegistry().RegisterInstance(&forcedAPISource{MockScraperWithResults: testkit.NewMockScraperWithResults("r18dev", true, res, nil), result: res})
				r := gin.New()
				r.POST("/movies/:id/rescrape", rescrapeMovie(md))
				r.GET("/movies/:id", getMovie(md))
				w := doReq(r, "POST", "/movies/REFRESH-101/rescrape", `{"selected_scrapers":["r18dev"],"force":true}`)
				assert.Equal(t, 500, w.Code)
				assert.Contains(t, w.Body.String(), database.ErrMovieContentIDConflict.Error())
				assert.NotContains(t, w.Body.String(), `"movie"`)
				get := doReq(r, "GET", "/movies/REFRESH-101", "")
				require.Equal(t, 200, get.Code)
				assert.Equal(t, old.ContentID, decodeJSON[contracts.MovieResponse](t, get).Movie.Code)
				after, _ := d.Repos.MovieRepo.FindByID(t.Context(), old.ID)
				assert.Equal(t, old, after)
				otherAfter, _ := d.Repos.MovieRepo.FindByContentID(t.Context(), other.ContentID)
				assert.Equal(t, other, otherAfter)
			})
		}
	})
	t.Run("forced refresh replaces metadata when a source has no content ID of its own", func(t *testing.T) {
		for _, tc := range []struct{ name, stored, scraped string }{
			{"source repeats the display ID", "1refresh00101", "REFRESH-101"},
			{"source repeats the display ID in lower case", "1refresh00101", "refresh-101"},
			{"stored row repeats the display ID", "REFRESH-101", "1refresh00101"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := config.DefaultConfig(nil, nil)
				cfg.Scrapers.Priority = []string{"r18dev"}
				d, md := newMovieDeps(t, cfg)
				_, err := d.Repos.MovieRepo.Upsert(t.Context(), &models.Movie{ID: "REFRESH-101", ContentID: tc.stored, Title: "Saved title", Maker: "Saved maker"})
				require.NoError(t, err)
				res := &models.ScraperResult{Source: "r18dev", ID: "REFRESH-101", ContentID: tc.scraped, Title: "Fresh title", Maker: "Fresh maker"}
				d.CoreDeps.GetRegistry().RegisterInstance(&forcedAPISource{MockScraperWithResults: testkit.NewMockScraperWithResults("r18dev", true, res, nil), result: res})
				w := doReq(singleRouter("POST", "/movies/:id/rescrape", rescrapeMovie(md)), "POST", "/movies/REFRESH-101/rescrape", `{"selected_scrapers":["r18dev"],"force":true}`)
				require.Equal(t, 200, w.Code, w.Body.String())
				after, err := d.Repos.MovieRepo.FindByID(t.Context(), "REFRESH-101")
				require.NoError(t, err)
				assert.Equal(t, []string{tc.stored, "Fresh title", "Fresh maker"}, []string{after.ContentID, after.Title, after.Maker})
				all, err := d.Repos.MovieRepo.List(t.Context(), 10, 0)
				require.NoError(t, err)
				assert.Len(t, all, 1)
			})
		}
	})
	t.Run("offline evidence admission shutdown and timeout audit", func(t *testing.T) {
		for _, rescrape := range []bool{false, true} {
			released, called := false, false
			md := MovieDeps{WorkflowFn: func() workflow.WorkflowInterface { called = true; return nil }, BeginOfflineEvidence: func(ctx context.Context, _ bool) (context.Context, func(), error) {
				c, cancel := context.WithCancel(ctx)
				cancel()
				return c, func() { released = true }, nil
			}}
			w := serveEvidence(md, rescrape, nil)
			require.Equal(t, 504, w.Code)
			require.True(t, released)
			require.False(t, called)

			synctest.Test(t, func(t *testing.T) {
				rt := core.NewAPIRuntime(nil)
				defer rt.Shutdown()
				pg := evidenceCancelPoster{entered: make(chan context.Context, 1)}
				wf := stubWorkflow{scrapeFn: func(ctx context.Context) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
					return &scrape.ScrapeResult{Status: scrape.StatusCompleted, Movie: &models.Movie{ID: "TEST-001"}, OfflineEvidence: scrapeevidence.Resolve(ctx, nil, false)}, &workflow.OrchestrationMeta{}, nil
				}}
				md2 := MovieDeps{WorkflowFn: func() workflow.WorkflowInterface { return wf }, PosterGen: pg, BeginOfflineEvidence: rt.BeginOfflineScrapeEvidence}
				var w2 *httptest.ResponseRecorder
				served := make(chan struct{})
				go func() { w2 = serveEvidence(md2, rescrape, nil); close(served) }()
				synctest.Wait()
				ctx := <-pg.entered
				rt.Shutdown()
				synctest.Wait()
				<-served
				require.ErrorIs(t, ctx.Err(), context.Canceled)
				require.Equal(t, 504, w2.Code)
				require.NotContains(t, w2.Body.String(), "offline_evidence")
				md2.WorkflowFn = func() workflow.WorkflowInterface { t.Fatal("workflow after shutdown"); return nil }
				require.Equal(t, 503, serveEvidence(md2, rescrape, nil).Code)
			})
		}
		synctest.Test(t, func(t *testing.T) {
			dl := time.Now().Add(time.Second)
			ctx, cancel := context.WithDeadline(t.Context(), dl)
			defer cancel()
			calls := 0
			hist := evidenceAuditDeadlineRepo{create: func(ctx context.Context, rec *models.History) error {
				calls++
				got, ok := ctx.Deadline()
				require.True(t, ok)
				require.Equal(t, dl, got)
				require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
				require.Equal(t, "scrape timed out", rec.ErrorMessage)
				return ctx.Err()
			}}
			wf := stubWorkflow{scrapeFn: func(ctx context.Context) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
				<-ctx.Done()
				return nil, nil, ctx.Err()
			}}
			require.Equal(t, 504, serveEvidence(MovieDeps{HistoryRepo: hist, WorkflowFn: func() workflow.WorkflowInterface { return wf }}, false, ctx).Code)
			require.Equal(t, 1, calls)
		})
	})
}

func TestCompareNFO(t *testing.T) {
	tmp := t.TempDir()
	allowed, forbidden := filepath.Join(tmp, "allowed"), filepath.Join(tmp, "forbidden")
	require.NoError(t, os.Mkdir(allowed, 0o755))
	require.NoError(t, os.Mkdir(forbidden, 0o755))
	nfoXML := []byte(`<?xml version="1.0" encoding="UTF-8"?><movie><title>NFO Title</title><id>IPX-535</id><year>2023</year><studio>NFO Studio</studio><plot>NFO plot</plot><actor><name>NFO Actress 1</name></actor></movie>`)
	allowedNFO, forbiddenNFO := filepath.Join(allowed, "IPX-535.nfo"), filepath.Join(forbidden, "IPX-001.nfo")
	require.NoError(t, os.WriteFile(allowedNFO, nfoXML, 0o644))
	require.NoError(t, os.WriteFile(forbiddenNFO, nfoXML, 0o644))

	t.Run("security and boundary", func(t *testing.T) {
		for _, tc := range []struct {
			path, want string
			dirs       []string
			code       int
		}{
			{forbiddenNFO, "access denied", []string{allowed}, 403},
			{filepath.Join(allowed, "none.nfo"), "not found", []string{allowed}, 404},
			{allowed, "directory", []string{tmp}, 400},
			{"", "required", []string{allowed}, 400},
			{filepath.Join(allowed, "..", "forbidden", "IPX-001.nfo"), "access denied", []string{allowed}, 403},
		} {
			_, md := newMovieDeps(t, &config.Config{API: config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: tc.dirs}}, Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}}})
			w := doCtxReq(t.Context(), compareNFO(md), "POST", "/api/v1/movies/IPX-001/compare-nfo", nfoJSON(t, tc.path, "", "", ""), gin.Params{{Key: "id", Value: "IPX-001"}})
			assert.Equal(t, tc.code, w.Code)
			assert.Contains(t, w.Body.String(), tc.want)
		}
		for _, tc := range [][2]string{
			{`{"nfo_path":`, "invalid request body: "}, {`{"nfo_path":42}`, "invalid request body: "},
			{"", "nfo_path is required for comparison"}, {nfoJSON(t, filepath.Join(allowed, "invalid\x00.nfo"), "", "", ""), ""},
		} {
			calls := 0
			w := doReq(singleRouter("POST", "/movies/:id/compare-nfo", compareNFO(MovieDeps{AllowedDirs: []string{allowed}, WorkflowFn: func() workflow.WorkflowInterface { calls++; return nil }})), "POST", "/movies/IPX-535/compare-nfo", tc[0])
			require.Equal(t, 400, w.Code)
			if tc[1] != "" {
				assert.Contains(t, w.Body.String(), tc[1])
			}
			require.Zero(t, calls)
		}
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories = []string{allowed}
		wf, err := testkit.GetTestRuntime(testkit.CreateTestDeps(t, cfg, "")).Snapshot().ScanOnlyWorkflow()
		require.NoError(t, err)
		body := nfoJSON(t, allowedNFO, "", "", "")
		assert.Contains(t, doReq(singleRouter("POST", "/movies/:id/compare-nfo", compareNFO(MovieDeps{AllowedDirs: []string{allowed}, WorkflowFn: func() workflow.WorkflowInterface { return wf }})), "POST", "/movies/IPX-535/compare-nfo", body).Body.String(), "compare not configured")
		noWF := NewMovieDeps(nil)
		noWF.AllowedDirs = []string{allowed}
		assert.Equal(t, 500, doCtxReq(t.Context(), compareNFO(noWF), "POST", "/compare", body, gin.Params{{Key: "id", Value: "IPX-535"}}).Code)
	})
	t.Run("strategies provenance and error cases", func(t *testing.T) {
		cfg := &config.Config{API: config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{allowed}}}, Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}}}
		d, md := newMovieDeps(t, cfg)
		now := time.Now()
		d.CoreDeps.GetRegistry().RegisterInstance(testkit.NewMockScraperWithResults("r18dev", true, &models.ScraperResult{
			ID: "IPX-535", ContentID: "IPX-535", Title: "Scraped Title", Maker: "Scraped Maker", Description: "Scraped plot", ReleaseDate: &now,
			Actresses: []models.ActressInfo{{FirstName: "A1"}, {FirstName: "A2"}}, Source: "r18dev",
		}, nil))
		for _, tc := range [][4]string{
			{"prefer-scraper", "replace", "Scraped Title", "scraper"},
			{"prefer-nfo", "merge", "NFO Title", ""},
			{"prefer-scraper", "merge", "Scraped Title", "scraper"},
			{"", "", "NFO Title", ""},
		} {
			w := doCtxReq(t.Context(), compareNFO(md), "POST", "/compare", nfoJSON(t, allowedNFO, "", tc[0], tc[1]), gin.Params{{Key: "id", Value: "IPX-535"}})
			require.Equal(t, 200, w.Code)
			resp := decodeJSON[contracts.NFOComparisonResponse](t, w)
			assert.Equal(t, tc[2], resp.MergedData.Title)
			assert.Equal(t, "IPX-535.nfo", resp.NFOPath)
			if tc[3] != "" {
				assert.Equal(t, tc[3], resp.Provenance["title"].Source)
			}
			for _, prov := range resp.Provenance {
				assert.Contains(t, []string{"scraper", "nfo", "merged"}, prov.Source)
			}
		}
		minNFO, badNFO := filepath.Join(allowed, "min.nfo"), filepath.Join(allowed, "bad.nfo")
		require.NoError(t, os.WriteFile(minNFO, []byte(`<?xml version="1.0" encoding="UTF-8"?><movie><title>NFO</title><id>IPX-001</id></movie>`), 0o644))
		require.NoError(t, os.WriteFile(badNFO, []byte(`<movie><title>Unclosed`), 0o644))
		dMin, mdMin := newMovieDeps(t, cfg)
		registerMock(dMin.CoreDeps.GetRegistry(), "IPX-001", "Scraped", nil)
		require.Equal(t, 200, doCtxReq(t.Context(), compareNFO(mdMin), "POST", "/compare", nfoJSON(t, minNFO, "", "prefer-scraper", "replace"), gin.Params{{Key: "id", Value: "IPX-001"}}).Code)
		for _, tc := range []struct {
			name, path, id, preset, want string
			code                         int
			resErr                       error
		}{
			{"invalid preset", allowedNFO, "IPX-001", "invalid-preset", "invalid preset", 400, nil},
			{"malformed xml", badNFO, "IPX-001", "", "Failed to parse NFO", 500, nil},
			{"no scraped data", allowedNFO, "INVALID-999", "", "No scraped data available", 404, errors.New("scraper error")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d2, md2 := newMovieDeps(t, cfg)
				registerMock(d2.CoreDeps.GetRegistry(), tc.id, "T", tc.resErr)
				w := doCtxReq(t.Context(), compareNFO(md2), "POST", "/compare", nfoJSON(t, tc.path, tc.preset, "prefer-scraper", ""), gin.Params{{Key: "id", Value: tc.id}})
				assert.Equal(t, tc.code, w.Code)
				assert.Contains(t, w.Body.String(), tc.want)
			})
		}
	})
	t.Run("denied dirs and UNC policy", func(t *testing.T) {
		denied := filepath.Join(allowed, "denied")
		require.NoError(t, os.MkdirAll(denied, 0o755))
		deniedNFO := filepath.Join(denied, "IPX-123.nfo")
		require.NoError(t, os.WriteFile(deniedNFO, []byte("<movie></movie>"), 0o644))
		md := NewMovieDeps(nil, WithSecurityConfigFn(func() *core.SecurityNarrowConfig {
			return &core.SecurityNarrowConfig{AllowedDirectories: []string{allowed}, DeniedDirectories: []string{denied}}
		}))
		assert.Equal(t, 403, doReq(singleRouter("POST", "/movies/:id/compare-nfo", compareNFO(md)), "POST", "/movies/IPX-123/compare-nfo", nfoJSON(t, deniedNFO, "", "", "")).Code)
		staticDeps := NewMovieDeps(nil)
		staticDeps.SecurityCfg = &core.SecurityNarrowConfig{AllowedDirectories: []string{allowed}, DeniedDirectories: []string{denied}}
		_, err := validateNFOPathWithSecurity(deniedNFO, staticDeps.getSecurityConfig())
		assert.ErrorIs(t, err, ErrNFOAccessDenied)
		_, err = validateNFOPathWithSecurity(deniedNFO, nil)
		assert.ErrorIs(t, err, ErrNFOAccessDenied)
		nilFn := NewMovieDeps(nil, WithSecurityConfigFn(func() *core.SecurityNarrowConfig { return nil }))
		nilFn.AllowedDirs = []string{allowed}
		assert.Equal(t, []string{allowed}, nilFn.getSecurityConfig().AllowedDirectories)
		_, err = validateNFOPathWithSecurity(`//server/share/IPX-123.nfo`, &core.SecurityNarrowConfig{AllowedDirectories: []string{allowed}})
		assert.ErrorIs(t, err, ErrNFOAccessDenied)
		assert.ErrorIs(t, mapValidateNFOError(apperrors.NewPathError(apperrors.ErrUNCPathBlocked, `\\server\share\IPX-123.nfo`)), ErrNFOAccessDenied)
	})
}

func TestValidateNFOPath(t *testing.T) {
	tmp := t.TempDir()
	a, f, d3 := filepath.Join(tmp, "allowed"), filepath.Join(tmp, "forbidden"), filepath.Join(tmp, "dir3")
	valid, forbid, f3 := filepath.Join(a, "valid.nfo"), filepath.Join(f, "forbidden.nfo"), filepath.Join(d3, "f3.nfo")
	for _, d := range []string{a, f, d3} {
		require.NoError(t, os.Mkdir(d, 0o755))
	}
	for _, p := range []string{valid, forbid, f3} {
		require.NoError(t, os.WriteFile(p, []byte("<movie></movie>"), 0o644))
	}
	for _, tc := range []struct {
		name, path, wantPath string
		dirs                 []string
		wantErr              error
	}{
		{"valid", valid, valid, []string{a}, nil},
		{"outside", forbid, "", []string{a}, ErrNFOAccessDenied},
		{"not found", filepath.Join(a, "none.nfo"), "", []string{a}, ErrNFONotFound},
		{"dir", a, "", []string{tmp}, ErrNFOIsDirectory},
		{"empty allowed", forbid, "", []string{}, ErrNFOAccessDenied},
		{"nil allowed", forbid, "", nil, ErrNFOAccessDenied},
		{"traversal outside", filepath.Join(a, "..", "forbidden", "forbidden.nfo"), "", []string{a}, ErrNFOAccessDenied},
		{"traversal inside", filepath.Join(a, "sub", "..", "valid.nfo"), valid, []string{a}, nil},
		{"relative", "valid.nfo", "", []string{a}, ErrNFOAccessDenied},
		{"empty", "", "", []string{a}, ErrNFOAccessDenied},
		{"dot", ".", "", []string{a}, ErrNFOAccessDenied},
		{"dotdot", "..", "", []string{a}, ErrNFOAccessDenied},
		{"trailing slash", a + "/", "", []string{a}, ErrNFOIsDirectory},
		{"multi allowed", valid, valid, []string{f, a}, nil},
		{"multi denied", f3, "", []string{a, f}, ErrNFOAccessDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := validateNFOPath(tc.path, tc.dirs)
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr)
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			wantR, _ := filepath.EvalSymlinks(tc.wantPath)
			gotR, _ := filepath.EvalSymlinks(got)
			assert.Equal(t, wantR, gotR)
		})
	}
	if link := filepath.Join(a, "link.nfo"); os.Symlink(forbid, link) == nil {
		_, err := validateNFOPath(link, []string{a})
		assert.ErrorIs(t, err, ErrNFOAccessDenied)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	sub := filepath.Join(home, ".javinizer-test-nfo-validation")
	require.NoError(t, os.Mkdir(sub, 0o755))
	tf := filepath.Join(sub, "test.nfo")
	require.NoError(t, os.WriteFile(tf, []byte("<movie></movie>"), 0o644))
	got, err := validateNFOPath(tf, []string{"~/.javinizer-test-nfo-validation"})
	require.NoError(t, err)
	want, _ := filepath.EvalSymlinks(tf)
	assert.Equal(t, want, got)
}
