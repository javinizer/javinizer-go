package realtime

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/stretchr/testify/assert"
)

func TestHandleWebSocket_NilRuntimeStateReturns503(t *testing.T) {
	gin.SetMode(gin.TestMode)

	rt := core.NewAPIRuntime(&core.APIDeps{})
	t.Cleanup(rt.Shutdown)

	router := gin.New()
	router.GET("/ws/progress", handleWebSocket(rt))

	req := httptest.NewRequest(http.MethodGet, "/ws/progress", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}
