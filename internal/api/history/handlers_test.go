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

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

type stubHistoryRepo struct {
	database.HistoryRepositoryInterface
	found                                                  *models.History
	findErr, delErr, listErr, statsErr, delMovieErr, delOT error
	countF, countTotal                                     int64
	countFErr                                              error
	counts                                                 []int64
	countErrAt                                             int
	countCalls, deleteCalls                                int
	gotFilter                                              database.HistoryFilter
	gotMovieID                                             string
	gotID                                                  uint
}

func (r *stubHistoryRepo) CountFiltered(_ context.Context, f database.HistoryFilter) (int64, error) {
	r.gotFilter = f
	return r.countF, r.countFErr
}
func (r *stubHistoryRepo) ListFiltered(_ context.Context, f database.HistoryFilter, _, _ int) ([]models.History, error) {
	r.gotFilter = f
	return nil, r.listErr
}
func (r *stubHistoryRepo) GetStats(context.Context) (*database.HistoryStats, error) {
	return nil, r.statsErr
}
func (r *stubHistoryRepo) FindByID(_ context.Context, id uint) (*models.History, error) {
	r.gotID = id
	return r.found, r.findErr
}
func (r *stubHistoryRepo) Delete(_ context.Context, id uint) error {
	r.gotID = id
	r.deleteCalls++
	return r.delErr
}
func (r *stubHistoryRepo) DeleteByMovieID(_ context.Context, id string) error {
	r.gotMovieID = id
	return r.delMovieErr
}
func (r *stubHistoryRepo) Count(context.Context) (int64, error) {
	r.countCalls++
	if r.countErrAt == r.countCalls {
		return 0, errors.New("db error")
	}
	if r.countCalls <= len(r.counts) {
		return r.counts[r.countCalls-1], nil
	}
	return r.countTotal, nil
}
func (r *stubHistoryRepo) DeleteOlderThan(context.Context, time.Time) error { return r.delOT }

func TestMain(m *testing.M) { gin.SetMode(gin.TestMode); os.Exit(m.Run()) }

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
	return v
}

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
	assert.Equal(t, msg, decode[contracts.ErrorResponse](t, w).Error)
}

func TestHistoryReadAndStats(t *testing.T) {
	_, repo := newHistoryDB(t)
	w := doReq(http.MethodGet, "/api/v1/history/stats", getHistoryStats(repo), "/api/v1/history/stats")
	assert.Equal(t, 200, w.Code)
	assert.Equal(t, HistoryStats{ByOperation: map[string]int64{"download": 0, "nfo": 0, "organize": 0, "scrape": 0}}, decode[HistoryStats](t, w))

	require.NoError(t, repo.Create(context.Background(), &models.History{MovieID: "A-001", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess}))
	require.NoError(t, repo.Create(context.Background(), &models.History{MovieID: "A-002", Operation: models.HistoryOpOrganize, Status: models.HistoryStatusSuccess}))
	w = doReq(http.MethodGet, "/api/v1/history", getHistory(repo), "/api/v1/history")
	assert.Equal(t, 200, w.Code)
	list := decode[HistoryListResponse](t, w)
	assert.Equal(t, int64(2), list.Total)
	assert.Len(t, list.Records, 2)

	dbErr := errors.New("db error")
	for _, tc := range []struct {
		name, route, target, msg string
		repo                     *stubHistoryRepo
		wantFilter               database.HistoryFilter
		handler                  func(database.HistoryRepositoryInterface) gin.HandlerFunc
	}{
		{"operation retrieve error", "/api/v1/history", "/api/v1/history?operation=scrape", "Failed to retrieve history", &stubHistoryRepo{countF: 1, listErr: dbErr}, database.HistoryFilter{Operation: models.HistoryOpScrape}, getHistory},
		{"status count error", "/api/v1/history", "/api/v1/history?status=failed", "Failed to count history", &stubHistoryRepo{countFErr: dbErr}, database.HistoryFilter{Status: models.HistoryStatusFailed}, getHistory},
		{"stats error", "/api/v1/history/stats", "/api/v1/history/stats", "Failed to get statistics", &stubHistoryRepo{statsErr: dbErr}, database.HistoryFilter{}, getHistoryStats},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertErrMsg(t, doReq(http.MethodGet, tc.route, tc.handler(tc.repo), tc.target), 500, tc.msg)
			assert.Equal(t, tc.wantFilter, tc.repo.gotFilter)
		})
	}
}

func TestDeleteHistory(t *testing.T) {
	rec := &models.History{ID: 1, MovieID: "ABC-001", CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	for _, tc := range []struct {
		name, target, msg string
		code              int
		wantDel           int
		repo              *stubHistoryRepo
	}{
		{"missing", "/history/42", "History record not found", 404, 0, &stubHistoryRepo{findErr: database.ErrNotFound}},
		{"wrapped missing", "/history/42", "History record not found", 404, 0, &stubHistoryRepo{findErr: fmt.Errorf("lookup: %w", database.ErrNotFound)}},
		{"gorm missing", "/history/42", "History record not found", 404, 0, &stubHistoryRepo{findErr: gorm.ErrRecordNotFound}},
		{"database failure", "/history/42", retrieveHistoryErrorMessage, 500, 0, &stubHistoryRepo{findErr: errors.New("private database details")}},
		{"canceled", "/history/42", retrieveHistoryErrorMessage, 500, 0, &stubHistoryRepo{findErr: context.Canceled}},
		{"deadline", "/history/42", retrieveHistoryErrorMessage, 500, 0, &stubHistoryRepo{findErr: context.DeadlineExceeded}},
		{"delete error", "/history/1", "Failed to delete history record", 500, 1, &stubHistoryRepo{found: rec, delErr: errors.New("db error")}},
		{"success", "/history/1", "", 200, 1, &stubHistoryRepo{found: rec}},
		{"negative id", "/history/-1", "", 400, 0, &stubHistoryRepo{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := doReq(http.MethodDelete, "/history/:id", deleteHistory(tc.repo), tc.target)
			if tc.msg != "" {
				assertErrMsg(t, w, tc.code, tc.msg)
			} else {
				assert.Equal(t, tc.code, w.Code)
			}
			assert.Equal(t, tc.wantDel, tc.repo.deleteCalls)
		})
	}
}

func TestDeleteHistoryBulk(t *testing.T) {
	dbErr := errors.New("db error")
	for _, tc := range []struct {
		name, query, msg string
		code             int
		wantDeleted      int64
		repo             *stubHistoryRepo
	}{
		{"missing params", "", "Must specify either older_than_days or movie_id", 400, 0, &stubHistoryRepo{}},
		{"both params", "?movie_id=ABC-001&older_than_days=30", "Cannot specify both older_than_days and movie_id", 400, 0, &stubHistoryRepo{}},
		{"older_than_days zero", "?older_than_days=0", "", 400, 0, &stubHistoryRepo{}},
		{"count by movie_id error", "?movie_id=ABC-001", "Failed to delete history", 500, 0, &stubHistoryRepo{countFErr: dbErr}},
		{"delete by movie_id error", "?movie_id=ABC-001", "Failed to delete history", 500, 0, &stubHistoryRepo{countF: 1, delMovieErr: dbErr}},
		{"delete by movie_id success", "?movie_id=ABC-001", "", 200, 3, &stubHistoryRepo{countF: 3}},
		{"count before error", "?older_than_days=30", "Failed to count history", 500, 0, &stubHistoryRepo{countErrAt: 1}},
		{"delete older than error", "?older_than_days=30", "Failed to delete history", 500, 0, &stubHistoryRepo{counts: []int64{10}, delOT: dbErr}},
		{"count after error", "?older_than_days=30", "Failed to count history", 500, 0, &stubHistoryRepo{counts: []int64{10}, countErrAt: 2}},
		{"older_than_days success", "?older_than_days=30", "", 200, 7, &stubHistoryRepo{counts: []int64{10, 3}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := doReq(http.MethodDelete, "/api/v1/history", deleteHistoryBulk(tc.repo), "/api/v1/history"+tc.query)
			if tc.msg != "" {
				assertErrMsg(t, w, tc.code, tc.msg)
				return
			}
			assert.Equal(t, tc.code, w.Code)
			if tc.code == 200 {
				assert.Equal(t, tc.wantDeleted, decode[DeleteHistoryBulkResponse](t, w).Deleted)
			}
		})
	}
}

func TestRegisterRoutes(t *testing.T) {
	_, repo := newHistoryDB(t)
	g := gin.New().Group("/api/v1")
	assert.NotPanics(t, func() { RegisterRoutes(g, g, repo) })
}
