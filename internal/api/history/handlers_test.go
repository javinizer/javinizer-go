package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
)

// setupHistoryTestDB creates an in-memory database with history records for testing
func setupHistoryTestDB(t *testing.T) (*database.DB, *database.HistoryRepository) {
	t.Helper()

	cfg := &config.Config{
		Database: config.DatabaseConfig{
			Type: "sqlite",
			DSN:  ":memory:",
		},
		Logging: config.LoggingConfig{
			Level: "error",
		},
	}

	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))

	repo := database.NewHistoryRepository(db)
	return db, repo
}

func TestGetHistoryStats_EmptyDatabase(t *testing.T) {
	db, repo := setupHistoryTestDB(t)
	defer func() {
		_ = db.Close()
	}()

	// Empty database - no records
	router := newTestRouter(http.MethodGet, "/api/v1/history/stats", getHistoryStats(repo))

	w := performRequest(router, http.MethodGet, "/api/v1/history/stats", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp HistoryStats
	err := json.Unmarshal(w.Body.Bytes(), &resp)
	require.NoError(t, err)

	assert.Equal(t, int64(0), resp.Total)
	assert.Equal(t, int64(0), resp.Success)
	assert.Equal(t, int64(0), resp.Failed)
	assert.Equal(t, int64(0), resp.Reverted)
}

func TestGetHistory_DefaultList(t *testing.T) {
	db, repo := setupHistoryTestDB(t)
	defer func() { _ = db.Close() }()

	require.NoError(t, repo.Create(context.Background(), &models.History{MovieID: "A-001", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess}))
	require.NoError(t, repo.Create(context.Background(), &models.History{MovieID: "A-002", Operation: models.HistoryOpOrganize, Status: models.HistoryStatusSuccess}))

	router := newTestRouter(http.MethodGet, "/api/v1/history", getHistory(repo))

	w := performRequest(router, http.MethodGet, "/api/v1/history", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp HistoryListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, int64(2), resp.Total)
	assert.Len(t, resp.Records, 2)
}

func TestDeleteHistoryLookupClassification(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		code    int
		message string
	}{
		{"missing", database.ErrNotFound, 404, "History record not found"},
		{"wrapped missing", fmt.Errorf("lookup: %w", database.ErrNotFound), 404, "History record not found"},
		{"gorm missing", gorm.ErrRecordNotFound, 404, "History record not found"},
		{"database failure", errors.New("private database details"), 500, retrieveHistoryErrorMessage},
		{"canceled", context.Canceled, 500, retrieveHistoryErrorMessage},
		{"deadline", context.DeadlineExceeded, 500, retrieveHistoryErrorMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := newMockRepo(t)
			repo.EXPECT().FindByID(context.Background(), uint(42)).Return(nil, tc.err).Once()
			router := newTestRouter(http.MethodDelete, "/history/:id", deleteHistory(repo))
			w := performRequest(router, http.MethodDelete, "/history/42", nil)
			assert.Equal(t, tc.code, w.Code)
			assert.JSONEq(t, fmt.Sprintf(`{"error":%q}`, tc.message), w.Body.String())
			repo.AssertNotCalled(t, "Delete")
		})
	}
}

// newMockRepo creates a MockHistoryRepositoryInterface for use in handler tests.
func newMockRepo(t *testing.T) *mocks.MockHistoryRepositoryInterface {
	return mocks.NewMockHistoryRepositoryInterface(t)
}

func TestGetHistory_OperationRetrieveError(t *testing.T) {
	repo := newMockRepo(t)

	repo.EXPECT().CountFiltered(context.Background(), database.HistoryFilter{Operation: models.HistoryOpScrape}).Return(int64(1), nil)
	repo.EXPECT().ListFiltered(context.Background(), database.HistoryFilter{Operation: models.HistoryOpScrape}, 50, 0).Return(nil, errors.New("db error"))

	router := newTestRouter(http.MethodGet, "/api/v1/history", getHistory(repo))

	w := performRequest(router, http.MethodGet, "/api/v1/history?operation=scrape", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "Failed to retrieve history", resp.Error)
}

func TestGetHistory_StatusCountError(t *testing.T) {
	repo := newMockRepo(t)

	repo.EXPECT().CountFiltered(context.Background(), database.HistoryFilter{Status: models.HistoryStatusFailed}).Return(int64(0), errors.New("db error"))

	router := newTestRouter(http.MethodGet, "/api/v1/history", getHistory(repo))

	w := performRequest(router, http.MethodGet, "/api/v1/history?status=failed", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "Failed to count history", resp.Error)
}

func TestGetHistoryStats_Error(t *testing.T) {
	repo := newMockRepo(t)

	repo.EXPECT().GetStats(context.Background()).Return(nil, errors.New("db error"))

	router := newTestRouter(http.MethodGet, "/api/v1/history/stats", getHistoryStats(repo))

	w := performRequest(router, http.MethodGet, "/api/v1/history/stats", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "Failed to get statistics", resp.Error)
}

func TestDeleteHistory_DeleteError(t *testing.T) {
	repo := newMockRepo(t)

	ts := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	repo.EXPECT().FindByID(context.Background(), uint(1)).Return(&models.History{ID: 1, MovieID: "ABC-001", CreatedAt: ts}, nil)
	repo.EXPECT().Delete(context.Background(), uint(1)).Return(errors.New("db error"))

	router := newTestRouter(http.MethodDelete, "/api/v1/history/:id", deleteHistory(repo))

	w := performRequest(router, http.MethodDelete, "/api/v1/history/1", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "Failed to delete history record", resp.Error)
}

func TestDeleteHistory_Success(t *testing.T) {
	repo := newMockRepo(t)

	ts := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	repo.EXPECT().FindByID(context.Background(), uint(1)).Return(&models.History{ID: 1, MovieID: "ABC-001", CreatedAt: ts}, nil)
	repo.EXPECT().Delete(context.Background(), uint(1)).Return(nil)

	router := newTestRouter(http.MethodDelete, "/api/v1/history/:id", deleteHistory(repo))

	w := performRequest(router, http.MethodDelete, "/api/v1/history/1", nil)

	assert.Equal(t, http.StatusOK, w.Code)
}

func TestDeleteHistory_NegativeID(t *testing.T) {
	repo := newMockRepo(t)

	router := newTestRouter(http.MethodDelete, "/api/v1/history/:id", deleteHistory(repo))

	// Negative number — ParseUint will fail
	w := performRequest(router, http.MethodDelete, "/api/v1/history/-1", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestDeleteHistoryBulk_MissingParams(t *testing.T) {
	repo := newMockRepo(t)

	router := newTestRouter(http.MethodDelete, "/api/v1/history", deleteHistoryBulk(repo))

	w := performRequest(router, http.MethodDelete, "/api/v1/history", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "Must specify either older_than_days or movie_id", resp.Error)
}

func TestDeleteHistoryBulk_CountByMovieIDError(t *testing.T) {
	repo := newMockRepo(t)

	repo.EXPECT().CountFiltered(context.Background(), database.HistoryFilter{MovieID: "ABC-001"}).Return(int64(0), errors.New("db error"))

	router := newTestRouter(http.MethodDelete, "/api/v1/history", deleteHistoryBulk(repo))

	w := performRequest(router, http.MethodDelete, "/api/v1/history?movie_id=ABC-001", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "Failed to delete history", resp.Error)
}

func TestDeleteHistoryBulk_DeleteByMovieIDError(t *testing.T) {
	repo := newMockRepo(t)

	repo.EXPECT().CountFiltered(context.Background(), database.HistoryFilter{MovieID: "ABC-001"}).Return(int64(1), nil)
	repo.EXPECT().DeleteByMovieID(context.Background(), "ABC-001").Return(errors.New("db error"))

	router := newTestRouter(http.MethodDelete, "/api/v1/history", deleteHistoryBulk(repo))

	w := performRequest(router, http.MethodDelete, "/api/v1/history?movie_id=ABC-001", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "Failed to delete history", resp.Error)
}

func TestDeleteHistoryBulk_OlderThanDaysZero(t *testing.T) {
	repo := newMockRepo(t)

	router := newTestRouter(http.MethodDelete, "/api/v1/history", deleteHistoryBulk(repo))

	w := performRequest(router, http.MethodDelete, "/api/v1/history?older_than_days=0", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestDeleteHistoryBulk_CountBeforeError(t *testing.T) {
	repo := newMockRepo(t)

	repo.On("Count", mock.Anything).Return(int64(0), errors.New("db error")).Once()

	router := newTestRouter(http.MethodDelete, "/api/v1/history", deleteHistoryBulk(repo))

	w := performRequest(router, http.MethodDelete, "/api/v1/history?older_than_days=30", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "Failed to count history", resp.Error)
}

func TestDeleteHistoryBulk_DeleteOlderThanError(t *testing.T) {
	repo := newMockRepo(t)

	repo.On("Count", mock.Anything).Return(int64(10), nil).Once()
	repo.On("DeleteOlderThan", mock.Anything, mock.Anything).Return(errors.New("db error")).Once()

	router := newTestRouter(http.MethodDelete, "/api/v1/history", deleteHistoryBulk(repo))

	w := performRequest(router, http.MethodDelete, "/api/v1/history?older_than_days=30", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "Failed to delete history", resp.Error)
}

func TestDeleteHistoryBulk_CountAfterError(t *testing.T) {
	repo := newMockRepo(t)

	repo.On("Count", mock.Anything).Return(int64(10), nil).Once()
	repo.On("DeleteOlderThan", mock.Anything, mock.Anything).Return(nil).Once()
	repo.On("Count", mock.Anything).Return(int64(0), errors.New("db error")).Once()

	router := newTestRouter(http.MethodDelete, "/api/v1/history", deleteHistoryBulk(repo))

	w := performRequest(router, http.MethodDelete, "/api/v1/history?older_than_days=30", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "Failed to count history", resp.Error)
}

func TestDeleteHistoryBulk_OlderThanDaysSuccess(t *testing.T) {
	repo := newMockRepo(t)

	repo.On("Count", mock.Anything).Return(int64(10), nil).Once()
	repo.On("DeleteOlderThan", mock.Anything, mock.Anything).Return(nil).Once()
	repo.On("Count", mock.Anything).Return(int64(3), nil).Once()

	router := newTestRouter(http.MethodDelete, "/api/v1/history", deleteHistoryBulk(repo))

	w := performRequest(router, http.MethodDelete, "/api/v1/history?older_than_days=30", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp DeleteHistoryBulkResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, int64(7), resp.Deleted)
}

func TestDeleteHistoryBulk_RejectsBothMovieIDAndOlderThanDays(t *testing.T) {
	repo := newMockRepo(t)

	router := newTestRouter(http.MethodDelete, "/api/v1/history", deleteHistoryBulk(repo))

	w := performRequest(router, http.MethodDelete, "/api/v1/history?movie_id=ABC-001&older_than_days=30", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)

	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "Cannot specify both older_than_days and movie_id", resp.Error)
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

func TestRegisterRoutes(t *testing.T) {
	r := gin.New()
	protected := r.Group("/api/v1")

	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:"})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	t.Cleanup(func() { _ = db.Close() })

	repos := db.Repositories()

	assert.NotPanics(t, func() {
		RegisterRoutes(protected, protected, repos.HistoryRepo)
	})
}
