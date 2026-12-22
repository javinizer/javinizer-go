package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

type stubHistoryRepo struct {
	database.HistoryRepositoryInterface
	countFiltered   func(context.Context, database.HistoryFilter) (int64, error)
	listFiltered    func(context.Context, database.HistoryFilter, int, int) ([]models.History, error)
	getStats        func(context.Context) (*database.HistoryStats, error)
	findByID        func(context.Context, uint) (*models.History, error)
	deleteFn        func(context.Context, uint) error
	deleteByMovieID func(context.Context, string) error
	countFn         func(context.Context) (int64, error)
	deleteOlderThan func(context.Context, time.Time) error
	deleteCalls     int
}

func (r *stubHistoryRepo) CountFiltered(ctx context.Context, f database.HistoryFilter) (int64, error) {
	return r.countFiltered(ctx, f)
}
func (r *stubHistoryRepo) ListFiltered(ctx context.Context, f database.HistoryFilter, limit, offset int) ([]models.History, error) {
	return r.listFiltered(ctx, f, limit, offset)
}
func (r *stubHistoryRepo) GetStats(ctx context.Context) (*database.HistoryStats, error) {
	return r.getStats(ctx)
}
func (r *stubHistoryRepo) FindByID(ctx context.Context, id uint) (*models.History, error) {
	return r.findByID(ctx, id)
}
func (r *stubHistoryRepo) Delete(ctx context.Context, id uint) error {
	r.deleteCalls++
	return r.deleteFn(ctx, id)
}
func (r *stubHistoryRepo) DeleteByMovieID(ctx context.Context, movieID string) error {
	return r.deleteByMovieID(ctx, movieID)
}
func (r *stubHistoryRepo) Count(ctx context.Context) (int64, error) {
	return r.countFn(ctx)
}
func (r *stubHistoryRepo) DeleteOlderThan(ctx context.Context, cutoff time.Time) error {
	return r.deleteOlderThan(ctx, cutoff)
}

func TestMain(m *testing.M) { gin.SetMode(gin.TestMode); os.Exit(m.Run()) }

func newHistoryDB(t *testing.T) (*database.DB, *database.HistoryRepository) {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	t.Cleanup(func() { _ = db.Close() })
	return db, database.NewHistoryRepository(db)
}

func doReq(method, route string, h gin.HandlerFunc, target string) *httptest.ResponseRecorder {
	r := gin.New()
	r.Handle(method, route, h)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, target, nil))
	return w
}

func assertErrMsg(t *testing.T, w *httptest.ResponseRecorder, code int, msg string) {
	t.Helper()
	assert.Equal(t, code, w.Code)
	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, msg, resp.Error)
}

func TestHistoryReadAndStats(t *testing.T) {
	_, repo := newHistoryDB(t)
	w := doReq(http.MethodGet, "/api/v1/history/stats", getHistoryStats(repo), "/api/v1/history/stats")
	assert.Equal(t, http.StatusOK, w.Code)
	var stats HistoryStats
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &stats))
	assert.Zero(t, stats.Total)
	assert.Zero(t, stats.Success)
	assert.Zero(t, stats.Failed)
	assert.Zero(t, stats.Reverted)

	require.NoError(t, repo.Create(context.Background(), &models.History{MovieID: "A-001", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess}))
	require.NoError(t, repo.Create(context.Background(), &models.History{MovieID: "A-002", Operation: models.HistoryOpOrganize, Status: models.HistoryStatusSuccess}))
	w = doReq(http.MethodGet, "/api/v1/history", getHistory(repo), "/api/v1/history")
	assert.Equal(t, http.StatusOK, w.Code)
	var list HistoryListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	assert.Equal(t, int64(2), list.Total)
	assert.Len(t, list.Records, 2)

	dbErr := errors.New("db error")
	for _, tc := range []struct {
		name, route, target, msg string
		setup                    func(*testing.T, *stubHistoryRepo)
		handler                  func(database.HistoryRepositoryInterface) gin.HandlerFunc
	}{
		{"operation retrieve error", "/api/v1/history", "/api/v1/history?operation=scrape", "Failed to retrieve history", func(t *testing.T, r *stubHistoryRepo) {
			want := database.HistoryFilter{Operation: models.HistoryOpScrape}
			r.countFiltered = func(_ context.Context, f database.HistoryFilter) (int64, error) {
				assert.Equal(t, want, f)
				return 1, nil
			}
			r.listFiltered = func(_ context.Context, f database.HistoryFilter, limit, offset int) ([]models.History, error) {
				assert.Equal(t, want, f)
				assert.Equal(t, 50, limit)
				assert.Equal(t, 0, offset)
				return nil, dbErr
			}
		}, getHistory},
		{"status count error", "/api/v1/history", "/api/v1/history?status=failed", "Failed to count history", func(t *testing.T, r *stubHistoryRepo) {
			r.countFiltered = func(_ context.Context, f database.HistoryFilter) (int64, error) {
				assert.Equal(t, database.HistoryFilter{Status: models.HistoryStatusFailed}, f)
				return 0, dbErr
			}
		}, getHistory},
		{"stats error", "/api/v1/history/stats", "/api/v1/history/stats", "Failed to get statistics", func(_ *testing.T, r *stubHistoryRepo) {
			r.getStats = func(context.Context) (*database.HistoryStats, error) { return nil, dbErr }
		}, getHistoryStats},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &stubHistoryRepo{}
			tc.setup(t, r)
			assertErrMsg(t, doReq(http.MethodGet, tc.route, tc.handler(r), tc.target), http.StatusInternalServerError, tc.msg)
		})
	}
}

func TestDeleteHistory(t *testing.T) {
	ts := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, target, msg string
		code              int
		setup             func(*testing.T, *stubHistoryRepo)
	}{
		{"missing", "/history/42", "History record not found", 404, func(t *testing.T, r *stubHistoryRepo) {
			r.findByID = func(_ context.Context, id uint) (*models.History, error) {
				assert.Equal(t, uint(42), id)
				return nil, database.ErrNotFound
			}
		}},
		{"wrapped missing", "/history/42", "History record not found", 404, func(t *testing.T, r *stubHistoryRepo) {
			r.findByID = func(_ context.Context, id uint) (*models.History, error) {
				assert.Equal(t, uint(42), id)
				return nil, fmt.Errorf("lookup: %w", database.ErrNotFound)
			}
		}},
		{"gorm missing", "/history/42", "History record not found", 404, func(t *testing.T, r *stubHistoryRepo) {
			r.findByID = func(_ context.Context, id uint) (*models.History, error) {
				assert.Equal(t, uint(42), id)
				return nil, gorm.ErrRecordNotFound
			}
		}},
		{"database failure", "/history/42", retrieveHistoryErrorMessage, 500, func(t *testing.T, r *stubHistoryRepo) {
			r.findByID = func(_ context.Context, id uint) (*models.History, error) {
				assert.Equal(t, uint(42), id)
				return nil, errors.New("private database details")
			}
		}},
		{"canceled", "/history/42", retrieveHistoryErrorMessage, 500, func(t *testing.T, r *stubHistoryRepo) {
			r.findByID = func(_ context.Context, id uint) (*models.History, error) {
				assert.Equal(t, uint(42), id)
				return nil, context.Canceled
			}
		}},
		{"deadline", "/history/42", retrieveHistoryErrorMessage, 500, func(t *testing.T, r *stubHistoryRepo) {
			r.findByID = func(_ context.Context, id uint) (*models.History, error) {
				assert.Equal(t, uint(42), id)
				return nil, context.DeadlineExceeded
			}
		}},
		{"delete error", "/history/1", "Failed to delete history record", 500, func(t *testing.T, r *stubHistoryRepo) {
			r.findByID = func(_ context.Context, id uint) (*models.History, error) {
				assert.Equal(t, uint(1), id)
				return &models.History{ID: 1, MovieID: "ABC-001", CreatedAt: ts}, nil
			}
			r.deleteFn = func(_ context.Context, id uint) error {
				assert.Equal(t, uint(1), id)
				return errors.New("db error")
			}
		}},
		{"success", "/history/1", "", 200, func(t *testing.T, r *stubHistoryRepo) {
			r.findByID = func(_ context.Context, id uint) (*models.History, error) {
				assert.Equal(t, uint(1), id)
				return &models.History{ID: 1, MovieID: "ABC-001", CreatedAt: ts}, nil
			}
			r.deleteFn = func(_ context.Context, id uint) error {
				assert.Equal(t, uint(1), id)
				return nil
			}
		}},
		{"negative id", "/history/-1", "", 400, func(*testing.T, *stubHistoryRepo) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &stubHistoryRepo{}
			tc.setup(t, r)
			w := doReq(http.MethodDelete, "/history/:id", deleteHistory(r), tc.target)
			if tc.msg != "" {
				assertErrMsg(t, w, tc.code, tc.msg)
			} else {
				assert.Equal(t, tc.code, w.Code)
			}
			if tc.code == 404 || tc.name == "database failure" || tc.name == "canceled" || tc.name == "deadline" {
				assert.Zero(t, r.deleteCalls)
			}
		})
	}
}

func TestDeleteHistoryBulk(t *testing.T) {
	dbErr := errors.New("db error")
	for _, tc := range []struct {
		name, query, msg string
		code             int
		wantDeleted      int64
		setup            func(*testing.T, *stubHistoryRepo)
	}{
		{"missing params", "", "Must specify either older_than_days or movie_id", 400, 0, func(*testing.T, *stubHistoryRepo) {}},
		{"both params", "?movie_id=ABC-001&older_than_days=30", "Cannot specify both older_than_days and movie_id", 400, 0, func(*testing.T, *stubHistoryRepo) {}},
		{"older_than_days zero", "?older_than_days=0", "", 400, 0, func(*testing.T, *stubHistoryRepo) {}},
		{"count by movie_id error", "?movie_id=ABC-001", "Failed to delete history", 500, 0, func(t *testing.T, r *stubHistoryRepo) {
			r.countFiltered = func(_ context.Context, f database.HistoryFilter) (int64, error) {
				assert.Equal(t, database.HistoryFilter{MovieID: "ABC-001"}, f)
				return 0, dbErr
			}
		}},
		{"delete by movie_id error", "?movie_id=ABC-001", "Failed to delete history", 500, 0, func(t *testing.T, r *stubHistoryRepo) {
			r.countFiltered = func(_ context.Context, f database.HistoryFilter) (int64, error) {
				assert.Equal(t, database.HistoryFilter{MovieID: "ABC-001"}, f)
				return 1, nil
			}
			r.deleteByMovieID = func(_ context.Context, id string) error {
				assert.Equal(t, "ABC-001", id)
				return dbErr
			}
		}},
		{"delete by movie_id success", "?movie_id=ABC-001", "", 200, 3, func(t *testing.T, r *stubHistoryRepo) {
			r.countFiltered = func(_ context.Context, f database.HistoryFilter) (int64, error) {
				assert.Equal(t, database.HistoryFilter{MovieID: "ABC-001"}, f)
				return 3, nil
			}
			r.deleteByMovieID = func(_ context.Context, id string) error {
				assert.Equal(t, "ABC-001", id)
				return nil
			}
		}},
		{"count before error", "?older_than_days=30", "Failed to count history", 500, 0, func(_ *testing.T, r *stubHistoryRepo) {
			r.countFn = func(context.Context) (int64, error) { return 0, dbErr }
		}},
		{"delete older than error", "?older_than_days=30", "Failed to delete history", 500, 0, func(_ *testing.T, r *stubHistoryRepo) {
			r.countFn = func(context.Context) (int64, error) { return 10, nil }
			r.deleteOlderThan = func(context.Context, time.Time) error { return dbErr }
		}},
		{"count after error", "?older_than_days=30", "Failed to count history", 500, 0, func(_ *testing.T, r *stubHistoryRepo) {
			calls := 0
			r.countFn = func(context.Context) (int64, error) {
				calls++
				if calls == 1 {
					return 10, nil
				}
				return 0, dbErr
			}
			r.deleteOlderThan = func(context.Context, time.Time) error { return nil }
		}},
		{"older_than_days success", "?older_than_days=30", "", 200, 7, func(_ *testing.T, r *stubHistoryRepo) {
			calls := 0
			r.countFn = func(context.Context) (int64, error) {
				calls++
				if calls == 1 {
					return 10, nil
				}
				return 3, nil
			}
			r.deleteOlderThan = func(context.Context, time.Time) error { return nil }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &stubHistoryRepo{}
			tc.setup(t, r)
			w := doReq(http.MethodDelete, "/api/v1/history", deleteHistoryBulk(r), "/api/v1/history"+tc.query)
			if tc.msg != "" {
				assertErrMsg(t, w, tc.code, tc.msg)
				return
			}
			assert.Equal(t, tc.code, w.Code)
			if tc.code == 200 {
				var resp DeleteHistoryBulkResponse
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
				assert.Equal(t, tc.wantDeleted, resp.Deleted)
			}
		})
	}
}

func TestRegisterRoutes(t *testing.T) {
	_, repo := newHistoryDB(t)
	g := gin.New().Group("/api/v1")
	assert.NotPanics(t, func() { RegisterRoutes(g, g, repo) })
}
