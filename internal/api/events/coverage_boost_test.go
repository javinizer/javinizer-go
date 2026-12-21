package events

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/stretchr/testify/assert"
)

// --- eventStats: error branch when GetStats fails ---

func TestEventStats_RepoError(t *testing.T) {
	mockRepo := mocks.NewMockEventRepositoryInterface(t)
	// eventlog.GetStats calls repo.Count first
	mockRepo.EXPECT().Count(context.Background()).Return(int64(0), errors.New("db unavailable"))

	router := newTestRouter(http.MethodGet, "/events/stats", eventStats(mockRepo))

	w := performRequest(router, "GET", "/events/stats", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "Failed to count events")
}
