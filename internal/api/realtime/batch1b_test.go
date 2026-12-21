package realtime

import (
	"net/http"
	"testing"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/stretchr/testify/assert"
)

func TestHandleWebSocket_NilRuntimeStateReturns503(t *testing.T) {
	rt := core.NewAPIRuntime(&core.APIDeps{})
	t.Cleanup(rt.Shutdown)

	router := newTestRouter(http.MethodGet, "/ws/progress", handleWebSocket(rt))

	w := performRequest(router, http.MethodGet, "/ws/progress", nil)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}
