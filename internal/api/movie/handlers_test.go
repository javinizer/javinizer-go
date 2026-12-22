package movie

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/timeout/stalltest"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func TestScrapeMovie(t *testing.T) {
	tests := []struct {
		name           string
		requestBody    interface{}
		setupData      func(*testing.T, database.MovieRepositoryInterface)
		setupScraper   func(*scraperutil.ScraperRegistry)
		expectedStatus int
		validateFn     func(*testing.T, *contracts.ScrapeResponse)
	}{
		{
			name: "successful scrape - not cached",
			requestBody: contracts.ScrapeRequest{
				ID: "IPX-535",
			},
			setupData: func(_ *testing.T, repo database.MovieRepositoryInterface) {
				// Empty - not cached
			},
			setupScraper: func(registry *scraperutil.ScraperRegistry) {
				scraper := testkit.NewMockScraperWithResults("r18dev", true, &models.ScraperResult{
					Source: "r18dev",
					ID:     "IPX-535",
					Title:  "Test Movie",
				}, nil)
				registry.RegisterInstance(scraper)
			},
			expectedStatus: 200,
			validateFn: func(t *testing.T, resp *contracts.ScrapeResponse) {
				assert.False(t, resp.Cached)
				assert.NotNil(t, resp.Movie)
				assert.Equal(t, "IPX-535", resp.Movie.ID)
			},
		},
		{
			name: "successful scrape - from cache",
			requestBody: contracts.ScrapeRequest{
				ID: "IPX-535",
			},
			setupData: func(t *testing.T, repo database.MovieRepositoryInterface) {
				_, err := repo.Upsert(context.TODO(), &models.Movie{
					ID:    "IPX-535",
					Title: "Cached Movie",
				})
				require.NoError(t, err)
			},
			setupScraper:   func(registry *scraperutil.ScraperRegistry) {},
			expectedStatus: 200,
			validateFn: func(t *testing.T, resp *contracts.ScrapeResponse) {
				assert.True(t, resp.Cached)
				assert.Equal(t, "Cached Movie", resp.Movie.Title)
				assert.Equal(t, 0, resp.SourcesUsed)
			},
		},
		{
			name: "invalid request - missing ID",
			requestBody: map[string]string{
				"invalid": "data",
			},
			setupData:      func(_ *testing.T, repo database.MovieRepositoryInterface) {},
			setupScraper:   func(registry *scraperutil.ScraperRegistry) {},
			expectedStatus: 400,
		},
		{
			name: "movie not found - all scrapers fail",
			requestBody: contracts.ScrapeRequest{
				ID: "INVALID-123",
			},
			setupData: func(_ *testing.T, repo database.MovieRepositoryInterface) {},
			setupScraper: func(registry *scraperutil.ScraperRegistry) {
				registry.RegisterInstance(testkit.NewMockScraperWithResults("r18dev", true, nil, errors.New("not found")))
			},
			expectedStatus: 404,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{
				Scrapers: config.ScrapersConfig{
					Priority: []string{"r18dev"},
				},
			}

			deps := createTestDeps(t, cfg, "")
			movieDeps := NewMovieDeps(deps.Repos.MovieRepo, WithWorkflow(testkit.GetTestRuntime(deps).GetWorkflow))
			tt.setupData(t, deps.Repos.MovieRepo)
			tt.setupScraper(deps.CoreDeps.GetRegistry())

			router := newTestRouter(http.MethodPost, "/scrape", scrapeMovie(movieDeps))

			var body []byte
			var err error
			if str, ok := tt.requestBody.(string); ok {
				body = []byte(str)
			} else {
				body, err = json.Marshal(tt.requestBody)
				require.NoError(t, err)
			}

			w := performJSONRequest(router, "POST", "/scrape", bytes.NewBuffer(body))

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.validateFn != nil && w.Code == 200 {
				var response contracts.ScrapeResponse
				err := json.Unmarshal(w.Body.Bytes(), &response)
				require.NoError(t, err)
				tt.validateFn(t, &response)
			}
		})
	}
}

func TestGetMovie(t *testing.T) {
	tests := []struct {
		name           string
		movieID        string
		setupData      func(*testing.T, database.MovieRepositoryInterface)
		expectedStatus int
		validateFn     func(*testing.T, *contracts.MovieResponse)
	}{
		{
			name:    "get existing movie",
			movieID: "IPX-535",
			setupData: func(t *testing.T, repo database.MovieRepositoryInterface) {
				_, err := repo.Upsert(context.TODO(), &models.Movie{
					ID:    "IPX-535",
					Title: "Test Movie",
				})
				require.NoError(t, err)
			},
			expectedStatus: 200,
			validateFn: func(t *testing.T, resp *contracts.MovieResponse) {
				assert.NotNil(t, resp.Movie)
				assert.Equal(t, "IPX-535", resp.Movie.ID)
			},
		},
		{
			name:           "movie not found",
			movieID:        "NONEXISTENT-123",
			setupData:      func(_ *testing.T, repo database.MovieRepositoryInterface) {},
			expectedStatus: 404,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{}
			deps := createTestDeps(t, cfg, "")
			movieDeps := NewMovieDeps(deps.Repos.MovieRepo)
			tt.setupData(t, deps.Repos.MovieRepo)

			router := newTestRouter(http.MethodGet, "/movie/:id", getMovie(movieDeps))

			w := performRequest(router, "GET", "/movie/"+tt.movieID, nil)

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.validateFn != nil && w.Code == 200 {
				var response contracts.MovieResponse
				err := json.Unmarshal(w.Body.Bytes(), &response)
				require.NoError(t, err)
				tt.validateFn(t, &response)
			}
		})
	}
}

func TestListMovies(t *testing.T) {
	tests := []struct {
		name           string
		setupData      func(*testing.T, database.MovieRepositoryInterface)
		expectedStatus int
		validateFn     func(*testing.T, *contracts.MoviesResponse)
	}{
		{
			name: "list multiple movies",
			setupData: func(t *testing.T, repo database.MovieRepositoryInterface) {
				_, err := repo.Upsert(context.TODO(), &models.Movie{ContentID: "ipx535", ID: "IPX-535", Title: "Movie 1"})
				require.NoError(t, err)
				_, err = repo.Upsert(context.TODO(), &models.Movie{ContentID: "abc123", ID: "ABC-123", Title: "Movie 2"})
				require.NoError(t, err)
			},
			expectedStatus: 200,
			validateFn: func(t *testing.T, resp *contracts.MoviesResponse) {
				assert.Len(t, resp.Movies, 2)
				assert.Equal(t, 2, resp.Count)
			},
		},
		{
			name:           "list empty database",
			setupData:      func(_ *testing.T, repo database.MovieRepositoryInterface) {},
			expectedStatus: 200,
			validateFn: func(t *testing.T, resp *contracts.MoviesResponse) {
				assert.Empty(t, resp.Movies)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{}
			deps := createTestDeps(t, cfg, "")
			movieDeps := NewMovieDeps(deps.Repos.MovieRepo)
			tt.setupData(t, deps.Repos.MovieRepo)

			router := newTestRouter(http.MethodGet, "/movies", listMovies(movieDeps))

			w := performRequest(router, "GET", "/movies", nil)

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.validateFn != nil && w.Code == 200 {
				var response contracts.MoviesResponse
				err := json.Unmarshal(w.Body.Bytes(), &response)
				require.NoError(t, err)
				tt.validateFn(t, &response)
			}
		})
	}
}

type findByIDErrorRepo struct {
	database.MovieRepositoryInterface
	err error
}

func (r *findByIDErrorRepo) FindByID(_ context.Context, _ string) (*models.Movie, error) {
	return nil, r.err
}

func TestGetMovie_DBErrorReturns500(t *testing.T) {
	movieDeps := NewMovieDeps(&findByIDErrorRepo{err: errors.New("sqlite disk I/O error")})
	router := newTestRouter(http.MethodGet, "/movies/:id", getMovie(movieDeps))

	w := performRequest(router, http.MethodGet, "/movies/IPX-535", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestScrapeMovie_Miss2_EmptyIDAfterTrim(t *testing.T) {
	cfg := &config.Config{
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev"},
		},
	}

	deps := createTestDeps(t, cfg, "")
	movieDeps := NewMovieDeps(deps.Repos.MovieRepo, WithWorkflow(testkit.GetTestRuntime(deps).GetWorkflow))

	reqBody := contracts.ScrapeRequest{ID: "   "}
	bodyBytes, _ := json.Marshal(reqBody)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/api/v1/scrape", bytes.NewReader(bodyBytes))
	c.Request.Header.Set("Content-Type", "application/json")

	scrapeMovie(movieDeps)(c)

	// Empty ID after trim will likely fail the scrape
	assert.True(t, w.Code == http.StatusNotFound || w.Code == http.StatusInternalServerError || w.Code == http.StatusBadRequest,
		"Expected error status, got %d", w.Code)
}

func TestScrapeMovie_Miss_CancelledContext(t *testing.T) {
	cfg := &config.Config{
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev"},
		},
	}

	deps := createTestDeps(t, cfg, "")
	movieDeps := NewMovieDeps(deps.Repos.MovieRepo, WithWorkflow(testkit.GetTestRuntime(deps).GetWorkflow))
	movieDeps.AllowedDirs = testkit.GetTestRuntime(deps).GetAPIConfig().AllowedDirectories

	reqBody := contracts.ScrapeRequest{ID: "IPX-535"}
	bodyBytes, _ := json.Marshal(reqBody)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	req := httptest.NewRequest("POST", "/api/v1/scrape", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	// Cancel the request context
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	req = req.WithContext(ctx)
	c.Request = req

	scrapeMovie(movieDeps)(c)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestScrapeMovie_Miss_WorkflowNotAvailable(t *testing.T) {
	cfg := &config.Config{
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev"},
		},
	}

	deps := createTestDeps(t, cfg, "")
	movieDeps := NewMovieDeps(deps.Repos.MovieRepo)

	reqBody := contracts.ScrapeRequest{ID: "IPX-535"}
	bodyBytes, _ := json.Marshal(reqBody)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/api/v1/scrape", bytes.NewReader(bodyBytes))
	c.Request.Header.Set("Content-Type", "application/json")

	scrapeMovie(movieDeps)(c)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestListMovies_Miss_RepoError(t *testing.T) {
	movieDeps := NewMovieDeps(&errMovieRepo{})

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/api/v1/movies?limit=20&offset=0", nil)

	listMovies(movieDeps)(c)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestRescrapeMovie_Miss_EmptyScrapers(t *testing.T) {
	cfg := &config.Config{
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev"},
		},
	}

	deps := createTestDeps(t, cfg, "")
	movieDeps := NewMovieDeps(deps.Repos.MovieRepo, WithWorkflow(testkit.GetTestRuntime(deps).GetWorkflow))

	reqBody := contracts.RescrapeRequest{SelectedScrapers: []string{}}
	bodyBytes, _ := json.Marshal(reqBody)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/api/v1/movies/IPX-535/rescrape", bytes.NewReader(bodyBytes))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = gin.Params{{Key: "id", Value: "IPX-535"}}

	rescrapeMovie(movieDeps)(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestRescrapeMovie_Miss_WorkflowNotAvailable(t *testing.T) {
	cfg := &config.Config{
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev"},
		},
	}

	deps := createTestDeps(t, cfg, "")
	movieDeps := NewMovieDeps(deps.Repos.MovieRepo)

	reqBody := contracts.RescrapeRequest{SelectedScrapers: []string{"r18dev"}}
	bodyBytes, _ := json.Marshal(reqBody)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/api/v1/movies/IPX-535/rescrape", bytes.NewReader(bodyBytes))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = gin.Params{{Key: "id", Value: "IPX-535"}}

	rescrapeMovie(movieDeps)(c)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestRescrapeMovie_Miss_InvalidJSON(t *testing.T) {
	cfg := &config.Config{
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev"},
		},
	}

	deps := createTestDeps(t, cfg, "")
	movieDeps := NewMovieDeps(deps.Repos.MovieRepo, WithWorkflow(testkit.GetTestRuntime(deps).GetWorkflow))

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/api/v1/movies/IPX-535/rescrape", bytes.NewReader([]byte("bad json")))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = gin.Params{{Key: "id", Value: "IPX-535"}}

	rescrapeMovie(movieDeps)(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestCompareNFO_Miss_WorkflowNotAvailable(t *testing.T) {
	tempDir := t.TempDir()
	nfoPath := filepath.Join(tempDir, "WF-001.nfo")
	require.NoError(t, os.WriteFile(nfoPath, []byte(`<?xml version="1.0"?><movie><title>Test</title></movie>`), 0644))

	cfg := &config.Config{
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{tempDir},
			},
		},
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev"},
		},
	}

	deps := createTestDeps(t, cfg, "")
	movieDeps := NewMovieDeps(deps.Repos.MovieRepo)
	movieDeps.AllowedDirs = testkit.GetTestRuntime(deps).GetAPIConfig().AllowedDirectories

	reqBody := contracts.NFOComparisonRequest{NFOPath: nfoPath, ScalarStrategy: "prefer-scraper"}
	bodyBytes, _ := json.Marshal(reqBody)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/api/v1/movies/WF-001/compare-nfo", bytes.NewReader(bodyBytes))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = gin.Params{{Key: "id", Value: "WF-001"}}

	compareNFO(movieDeps)(c)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

type errMovieRepo struct{}

func (e *errMovieRepo) Create(_ context.Context, _ *models.Movie) error {
	return fmt.Errorf("db error")
}

func (e *errMovieRepo) Update(_ context.Context, _ *models.Movie) error {
	return fmt.Errorf("db error")
}

func (e *errMovieRepo) Upsert(_ context.Context, _ *models.Movie) (*models.Movie, error) {
	return nil, fmt.Errorf("db error")
}

func (e *errMovieRepo) UpsertWithTranslations(_ context.Context, _ *models.Movie, _ []models.GenreTranslationData, _ []models.ActressTranslationData) (*models.Movie, error) {
	return nil, fmt.Errorf("db error")
}

func (e *errMovieRepo) FindByID(_ context.Context, _ string) (*models.Movie, error) {
	return nil, fmt.Errorf("db error")
}

func (e *errMovieRepo) FindByContentID(_ context.Context, _ string) (*models.Movie, error) {
	return nil, fmt.Errorf("db error")
}

func (e *errMovieRepo) Delete(_ context.Context, _ string) error {
	return fmt.Errorf("db error")
}

func (e *errMovieRepo) List(_ context.Context, _, _ int) ([]models.Movie, error) {
	return nil, fmt.Errorf("db error")
}

type auditWorkflow struct {
	workflow.WorkflowInterface
	run func(context.Context) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error)
}

func (w auditWorkflow) Scrape(ctx context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	return w.run(ctx)
}

type auditPoster struct {
	calls int
	job   string
	movie *models.Movie
}

func (p *auditPoster) GeneratePoster(_ context.Context, job string, movie *models.Movie) error {
	p.calls++
	p.job = job
	p.movie = movie
	return errors.New("poster unavailable")
}

func TestScrapeMovieFailureAuditRedaction(t *testing.T) {
	const input = "https://alice:secret@example.com/movie?token=private#session"
	const safe = "https://redacted:redacted@example.com/movie"
	for _, mode := range []string{"timeout", "workflow error", "failed scraper", "cancelled error"} {
		t.Run(mode, func(t *testing.T) {
			d := createTestDeps(t, &config.Config{}, "")
			wf := auditWorkflow{run: func(context.Context) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
				switch mode {
				case "timeout":
					return &scrape.ScrapeResult{Status: scrape.StatusFailed, FailureKind: models.ScraperErrorKindUnavailable, Message: "scrape timed out: " + input}, nil, nil
				case "workflow error":
					return nil, nil, errors.New("fetch failed: " + input)
				case "cancelled error":
					return nil, nil, context.Canceled
				default:
					return &scrape.ScrapeResult{Status: scrape.StatusFailed, Message: "fetch failed: " + input, ScraperResults: []*models.ScraperResult{{}, {ID: "AUDIT-001"}}}, nil, nil
				}
			}}
			deps := MovieDeps{HistoryRepo: d.Repos.HistoryRepo, WorkflowFn: func() workflow.WorkflowInterface { return wf }}
			router := newTestRouter(http.MethodPost, "/scrape", scrapeMovie(deps))
			rec := performJSONRequest(router, http.MethodPost, "/scrape", strings.NewReader(`{"id":"`+input+`"}`))
			wantStatus := http.StatusInternalServerError
			if mode == "timeout" {
				wantStatus = http.StatusGatewayTimeout
			}
			if mode == "failed scraper" {
				wantStatus = http.StatusNotFound
			}
			require.Equal(t, wantStatus, rec.Code)
			rows, err := d.Repos.HistoryRepo.ListFiltered(context.Background(), database.HistoryFilter{Operation: models.HistoryOpScrape}, 10, 0)
			require.NoError(t, err)
			if mode == "cancelled error" {
				require.Empty(t, rows)
				return
			}
			require.Len(t, rows, 1)
			row := rows[0]
			require.Equal(t, safe, row.OriginalPath)
			require.Equal(t, models.HistoryStatusFailed, row.Status)
			wantID := safe
			if mode == "failed scraper" {
				wantID = "AUDIT-001"
			}
			require.Equal(t, wantID, row.MovieID)
			wantError := "fetch failed: " + safe
			if mode == "timeout" {
				wantError = "scrape timed out: " + safe
			}
			require.Equal(t, wantError, row.ErrorMessage)
		})
	}
}

func TestScrapeMoviePosterFailureIsNonFatal(t *testing.T) {
	movie := &models.Movie{ID: "POSTER-001"}
	wf := auditWorkflow{run: func(context.Context) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
		return &scrape.ScrapeResult{Status: scrape.StatusCompleted, Movie: movie}, &workflow.OrchestrationMeta{}, nil
	}}
	poster := &auditPoster{}
	router := newTestRouter(http.MethodPost, "/scrape", scrapeMovie(MovieDeps{WorkflowFn: func() workflow.WorkflowInterface { return wf }, PosterGen: poster}))
	rec := performJSONRequest(router, http.MethodPost, "/scrape", strings.NewReader(`{"id":"POSTER-001"}`))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, 1, poster.calls)
	require.Equal(t, models.SentinelJobID().String(), poster.job)
	require.Same(t, movie, poster.movie)
}

func TestScrapeHistoryAuditMatrix(t *testing.T) {
	type testCase struct {
		name              string
		requestBody       interface{}
		setupScraper      func(*scraperutil.ScraperRegistry)
		expectedStatus    int
		wantHistoryRows   int
		wantHistoryStatus models.HistoryStatus
		wantHistoryOp     models.HistoryOperation
	}

	cases := []testCase{
		{
			name:        "successful scrape writes success history row",
			requestBody: contracts.ScrapeRequest{ID: "HIST-001"},
			setupScraper: func(registry *scraperutil.ScraperRegistry) {
				registry.RegisterInstance(testkit.NewMockScraperWithResults("r18dev", true, &models.ScraperResult{
					Source: "r18dev",
					ID:     "HIST-001",
					Title:  "History Test Movie",
				}, nil))
			},
			expectedStatus:    200,
			wantHistoryRows:   1,
			wantHistoryStatus: models.HistoryStatusSuccess,
			wantHistoryOp:     models.HistoryOpScrape,
		},
		{
			name:              "scraper failure writes failed history row",
			requestBody:       contracts.ScrapeRequest{ID: "HIST-FAIL"},
			setupScraper:      func(_ *scraperutil.ScraperRegistry) {},
			expectedStatus:    404,
			wantHistoryRows:   1,
			wantHistoryStatus: models.HistoryStatusFailed,
			wantHistoryOp:     models.HistoryOpScrape,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{
				Scrapers: config.ScrapersConfig{
					Priority: []string{"r18dev"},
				},
			}
			deps := createTestDeps(t, cfg, "")
			movieDeps := NewMovieDeps(deps.Repos.MovieRepo,
				WithWorkflow(testkit.GetTestRuntime(deps).GetWorkflow),
				WithHistoryRepo(deps.Repos.HistoryRepo),
			)
			tc.setupScraper(deps.CoreDeps.GetRegistry())

			router := newTestRouter(http.MethodPost, "/scrape", scrapeMovie(movieDeps))

			body, _ := json.Marshal(tc.requestBody)
			w := performJSONRequest(router, "POST", "/scrape", bytes.NewBuffer(body))

			assert.Equal(t, tc.expectedStatus, w.Code)

			records, err := deps.Repos.HistoryRepo.ListFiltered(context.Background(), database.HistoryFilter{Operation: models.HistoryOpScrape}, 100, 0)
			require.NoError(t, err)
			var testRecords []models.History
			reqID := tc.requestBody.(contracts.ScrapeRequest).ID
			for _, r := range records {
				if r.OriginalPath == reqID || r.MovieID == reqID {
					testRecords = append(testRecords, r)
				}
			}
			assert.Len(t, testRecords, tc.wantHistoryRows)
			if tc.wantHistoryRows == 1 {
				assert.Equal(t, tc.wantHistoryStatus, testRecords[0].Status)
				assert.Equal(t, tc.wantHistoryOp, testRecords[0].Operation)
			}
		})
	}
}

func TestRedactURLCredentials(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "valid URL with credentials",
			input: "https://alice:secret@example.com/path",
			want:  "https://redacted:redacted@example.com/path",
		},
		{
			name:  "URL without credentials",
			input: "https://example.com/path",
			want:  "https://example.com/path",
		},
		{
			name:  "ordinary movie ID",
			input: "IPX-123",
			want:  "IPX-123",
		},
		{
			name:  "malformed URL with credentials",
			input: "https://alice:secret@example.com/%zz",
			want:  "redacted",
		},
		{
			name:  "empty string",
			input: "",
			want:  "",
		},
		{
			name:  "URL with only username",
			input: "https://alice@example.com/path",
			want:  "https://redacted:redacted@example.com/path",
		},
		{
			name:  "opaque URL with credentials",
			input: "https:alice:secret@example.com/path",
			want:  "redacted",
		},
		{
			name:  "URL with query string containing token",
			input: "https://example.com/path?token=secret",
			want:  "https://example.com/path",
		},
		{
			name:  "URL with fragment",
			input: "https://example.com/path#session",
			want:  "https://example.com/path",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := redactURLCredentials(tc.input)
			assert.Equal(t, tc.want, got)
			assert.NotContains(t, got, "alice", "credentials must not appear in output")
			assert.NotContains(t, got, "secret", "credentials must not appear in output")
		})
	}
}

type stubPosterGen struct {
	id string
}

func (s *stubPosterGen) GeneratePoster(context.Context, string, *models.Movie) error {
	return nil
}

func (s *stubPosterGen) CleanupJob(string) error {
	return nil
}

func TestMovieDeps_LiveHotReloadGetters(t *testing.T) {
	dirs := []string{"/initial"}
	first := &stubPosterGen{id: "first"}
	second := &stubPosterGen{id: "second"}
	var pg poster.PosterGenerator = first

	deps := NewMovieDeps(nil,
		func(d *MovieDeps) { d.AllowedDirs = []string{"/static"} },
		func(d *MovieDeps) { d.AllowedDirsFn = func() []string { return dirs } },
		func(d *MovieDeps) { d.PosterGen = &stubPosterGen{id: "static"} },
		WithPosterGenFn(func() poster.PosterGenerator { return pg }),
	)

	assert.Equal(t, []string{"/initial"}, deps.getAllowedDirs())
	assert.Same(t, first, deps.getPosterGen())

	dirs = []string{"/reloaded"}
	pg = second

	assert.Equal(t, []string{"/reloaded"}, deps.getAllowedDirs())
	assert.Same(t, second, deps.getPosterGen())
}

func createTestDeps(t *testing.T, cfg *config.Config, configFile string) *core.APIDeps {
	deps := testkit.CreateTestDeps(t, cfg, configFile)
	return deps
}

func validateNFOPath(requestedPath string, allowedDirs []string) (string, error) {
	return validateNFOPathWithSecurity(requestedPath, &core.SecurityNarrowConfig{
		AllowedDirectories: allowedDirs,
	})
}

func newTestRouter(method, path string, handler gin.HandlerFunc) *gin.Engine {
	router := gin.New()
	router.Handle(method, path, handler)
	return router
}

func performRequest(router http.Handler, method, target string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func performJSONRequest(router http.Handler, method, target string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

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
	w := performJSONRequest(router, method, target, strings.NewReader(body))
	return w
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

// registerFailingTranslationServer returns an httptest server that always 429s,
// so the real translation pipeline fails with a typed HTTP-status error.
func registerRateLimitedTranslationServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte("rate limited"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func translationTestConfig(translationURL string, translationEnabled bool) *config.Config {
	cfg := &config.Config{
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev"},
		},
	}
	cfg.Metadata.Translation = config.TranslationConfig{
		Enabled:        translationEnabled,
		Provider:       "openai",
		SourceLanguage: "ja",
		TargetLanguage: "en",
		Fields:         config.TranslationFieldsConfig{Title: true},
		OpenAI: config.OpenAITranslationConfig{
			BaseURL: translationURL,
			APIKey:  "test-key",
			Model:   "gpt-4o-mini",
		},
	}
	return cfg
}

func registerR18devMock(registry *scraperutil.ScraperRegistry, id, title string) {
	registry.RegisterInstance(testkit.NewMockScraperWithResults("r18dev", true, &models.ScraperResult{Source: "r18dev", ID: id, Title: title}, nil))
}

// TestScrapeMovie_TranslationWarningExposed proves the single-scrape handler
// surfaces translation_warning + translation_warning_code from
// OrchestrationMeta instead of discarding it.
func TestScrapeMovie_TranslationWarningExposed(t *testing.T) {
	rlSrv := registerRateLimitedTranslationServer(t)

	deps := createTestDeps(t, translationTestConfig(rlSrv.URL, true), "")
	registerR18devMock(deps.CoreDeps.GetRegistry(), "IPX-900", "テストタイトル")
	movieDeps := NewMovieDeps(deps.Repos.MovieRepo, WithWorkflow(testkit.GetTestRuntime(deps).GetWorkflow))

	router := newTestRouter(http.MethodPost, "/scrape", scrapeMovie(movieDeps))

	body, err := json.Marshal(contracts.ScrapeRequest{ID: "IPX-900"})
	require.NoError(t, err)
	w := performJSONRequest(router, "POST", "/scrape", bytes.NewBuffer(body))

	require.Equal(t, http.StatusOK, w.Code)
	var resp contracts.ScrapeResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.Movie)
	assert.Equal(t, "rate_limited", resp.TranslationWarningCode)
	assert.Contains(t, resp.TranslationWarning, "rate limited")
}

// TestRescrapeMovie_TranslationWarningExposed proves the rescrape handler
// surfaces both fields on its MovieResponse.
func TestRescrapeMovie_TranslationWarningExposed(t *testing.T) {
	rlSrv := registerRateLimitedTranslationServer(t)

	deps := createTestDeps(t, translationTestConfig(rlSrv.URL, true), "")
	registerR18devMock(deps.CoreDeps.GetRegistry(), "IPX-901", "テストタイトル")
	movieDeps := NewMovieDeps(deps.Repos.MovieRepo, WithWorkflow(testkit.GetTestRuntime(deps).GetWorkflow))

	router := newTestRouter(http.MethodPost, "/movies/:id/rescrape", rescrapeMovie(movieDeps))

	body, err := json.Marshal(contracts.RescrapeRequest{SelectedScrapers: []string{"r18dev"}, Force: true})
	require.NoError(t, err)
	w := performJSONRequest(router, "POST", "/movies/IPX-901/rescrape", bytes.NewBuffer(body))

	require.Equal(t, http.StatusOK, w.Code)
	var resp contracts.MovieResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.Movie)
	assert.Equal(t, "rate_limited", resp.TranslationWarningCode)
	assert.Contains(t, resp.TranslationWarning, "rate limited")
}
