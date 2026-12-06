package jobs

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
)

func TestJobDeps_AllowRevertFnHotReload(t *testing.T) {
	gin.SetMode(gin.TestMode)

	allowed := false
	jobRepo := mocks.NewMockJobRepositoryInterface(t)
	jobRepo.EXPECT().FindByID(mock.Anything, "job-1").Return(nil, database.ErrNotFound).Once()

	deps := NewJobDeps(jobRepo, nil, nil, nil, nil, false)
	deps.AllowRevertFn = func() bool { return allowed }

	router := gin.New()
	router.GET("/jobs/:id/revert-check", revertCheck(deps))

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/jobs/job-1/revert-check", nil)
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)

	allowed = true
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/jobs/job-1/revert-check", nil)
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}
