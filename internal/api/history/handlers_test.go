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
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
)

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
		setup                    func(*mocks.MockHistoryRepositoryInterface)
		handler                  func(*mocks.MockHistoryRepositoryInterface) gin.HandlerFunc
	}{
		{"operation retrieve error", "/api/v1/history", "/api/v1/history?operation=scrape", "Failed to retrieve history", func(m *mocks.MockHistoryRepositoryInterface) {
			f := database.HistoryFilter{Operation: models.HistoryOpScrape}
			m.EXPECT().CountFiltered(context.Background(), f).Return(int64(1), nil)
			m.EXPECT().ListFiltered(context.Background(), f, 50, 0).Return(nil, dbErr)
		}, func(m *mocks.MockHistoryRepositoryInterface) gin.HandlerFunc { return getHistory(m) }},
		{"status count error", "/api/v1/history", "/api/v1/history?status=failed", "Failed to count history", func(m *mocks.MockHistoryRepositoryInterface) {
			m.EXPECT().CountFiltered(context.Background(), database.HistoryFilter{Status: models.HistoryStatusFailed}).Return(int64(0), dbErr)
		}, func(m *mocks.MockHistoryRepositoryInterface) gin.HandlerFunc { return getHistory(m) }},
		{"stats error", "/api/v1/history/stats", "/api/v1/history/stats", "Failed to get statistics", func(m *mocks.MockHistoryRepositoryInterface) {
			m.EXPECT().GetStats(context.Background()).Return(nil, dbErr)
		}, func(m *mocks.MockHistoryRepositoryInterface) gin.HandlerFunc { return getHistoryStats(m) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mocks.NewMockHistoryRepositoryInterface(t)
			tc.setup(m)
			assertErrMsg(t, doReq(http.MethodGet, tc.route, tc.handler(m), tc.target), http.StatusInternalServerError, tc.msg)
		})
	}
}

func TestDeleteHistory(t *testing.T) {
	ts := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, target, msg string
		code              int
		setup             func(*mocks.MockHistoryRepositoryInterface)
	}{
		{"missing", "/history/42", "History record not found", 404, func(m *mocks.MockHistoryRepositoryInterface) {
			m.EXPECT().FindByID(context.Background(), uint(42)).Return(nil, database.ErrNotFound).Once()
		}},
		{"wrapped missing", "/history/42", "History record not found", 404, func(m *mocks.MockHistoryRepositoryInterface) {
			m.EXPECT().FindByID(context.Background(), uint(42)).Return(nil, fmt.Errorf("lookup: %w", database.ErrNotFound)).Once()
		}},
		{"gorm missing", "/history/42", "History record not found", 404, func(m *mocks.MockHistoryRepositoryInterface) {
			m.EXPECT().FindByID(context.Background(), uint(42)).Return(nil, gorm.ErrRecordNotFound).Once()
		}},
		{"database failure", "/history/42", retrieveHistoryErrorMessage, 500, func(m *mocks.MockHistoryRepositoryInterface) {
			m.EXPECT().FindByID(context.Background(), uint(42)).Return(nil, errors.New("private database details")).Once()
		}},
		{"canceled", "/history/42", retrieveHistoryErrorMessage, 500, func(m *mocks.MockHistoryRepositoryInterface) {
			m.EXPECT().FindByID(context.Background(), uint(42)).Return(nil, context.Canceled).Once()
		}},
		{"deadline", "/history/42", retrieveHistoryErrorMessage, 500, func(m *mocks.MockHistoryRepositoryInterface) {
			m.EXPECT().FindByID(context.Background(), uint(42)).Return(nil, context.DeadlineExceeded).Once()
		}},
		{"delete error", "/history/1", "Failed to delete history record", 500, func(m *mocks.MockHistoryRepositoryInterface) {
			m.EXPECT().FindByID(context.Background(), uint(1)).Return(&models.History{ID: 1, MovieID: "ABC-001", CreatedAt: ts}, nil)
			m.EXPECT().Delete(context.Background(), uint(1)).Return(errors.New("db error"))
		}},
		{"success", "/history/1", "", 200, func(m *mocks.MockHistoryRepositoryInterface) {
			m.EXPECT().FindByID(context.Background(), uint(1)).Return(&models.History{ID: 1, MovieID: "ABC-001", CreatedAt: ts}, nil)
			m.EXPECT().Delete(context.Background(), uint(1)).Return(nil)
		}},
		{"negative id", "/history/-1", "", 400, func(*mocks.MockHistoryRepositoryInterface) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mocks.NewMockHistoryRepositoryInterface(t)
			tc.setup(m)
			w := doReq(http.MethodDelete, "/history/:id", deleteHistory(m), tc.target)
			if tc.msg != "" {
				assertErrMsg(t, w, tc.code, tc.msg)
			} else {
				assert.Equal(t, tc.code, w.Code)
			}
			if tc.code == 404 || tc.name == "database failure" || tc.name == "canceled" || tc.name == "deadline" {
				m.AssertNotCalled(t, "Delete")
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
		setup            func(*mocks.MockHistoryRepositoryInterface)
	}{
		{"missing params", "", "Must specify either older_than_days or movie_id", 400, 0, func(*mocks.MockHistoryRepositoryInterface) {}},
		{"both params", "?movie_id=ABC-001&older_than_days=30", "Cannot specify both older_than_days and movie_id", 400, 0, func(*mocks.MockHistoryRepositoryInterface) {}},
		{"older_than_days zero", "?older_than_days=0", "", 400, 0, func(*mocks.MockHistoryRepositoryInterface) {}},
		{"count by movie_id error", "?movie_id=ABC-001", "Failed to delete history", 500, 0, func(m *mocks.MockHistoryRepositoryInterface) {
			m.EXPECT().CountFiltered(context.Background(), database.HistoryFilter{MovieID: "ABC-001"}).Return(int64(0), dbErr)
		}},
		{"delete by movie_id error", "?movie_id=ABC-001", "Failed to delete history", 500, 0, func(m *mocks.MockHistoryRepositoryInterface) {
			m.EXPECT().CountFiltered(context.Background(), database.HistoryFilter{MovieID: "ABC-001"}).Return(int64(1), nil)
			m.EXPECT().DeleteByMovieID(context.Background(), "ABC-001").Return(dbErr)
		}},
		{"count before error", "?older_than_days=30", "Failed to count history", 500, 0, func(m *mocks.MockHistoryRepositoryInterface) {
			m.On("Count", mock.Anything).Return(int64(0), dbErr).Once()
		}},
		{"delete older than error", "?older_than_days=30", "Failed to delete history", 500, 0, func(m *mocks.MockHistoryRepositoryInterface) {
			m.On("Count", mock.Anything).Return(int64(10), nil).Once()
			m.On("DeleteOlderThan", mock.Anything, mock.Anything).Return(dbErr).Once()
		}},
		{"count after error", "?older_than_days=30", "Failed to count history", 500, 0, func(m *mocks.MockHistoryRepositoryInterface) {
			m.On("Count", mock.Anything).Return(int64(10), nil).Once()
			m.On("DeleteOlderThan", mock.Anything, mock.Anything).Return(nil).Once()
			m.On("Count", mock.Anything).Return(int64(0), dbErr).Once()
		}},
		{"older_than_days success", "?older_than_days=30", "", 200, 7, func(m *mocks.MockHistoryRepositoryInterface) {
			m.On("Count", mock.Anything).Return(int64(10), nil).Once()
			m.On("DeleteOlderThan", mock.Anything, mock.Anything).Return(nil).Once()
			m.On("Count", mock.Anything).Return(int64(3), nil).Once()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mocks.NewMockHistoryRepositoryInterface(t)
			tc.setup(m)
			w := doReq(http.MethodDelete, "/api/v1/history", deleteHistoryBulk(m), "/api/v1/history"+tc.query)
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
