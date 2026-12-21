package realtime

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
)

var testRuntimeDeps *core.APIDeps

func initTestWebSocket(t *testing.T) {
	rs := core.NewRuntimeState()
	testkit.InitTestWebSocket(t, rs)
	deps := &core.APIDeps{}
	rt := core.NewAPIRuntime(deps)
	rt.Runtime = rs
	testkit.SetTestRuntime(deps, rt)
	testRuntimeDeps = deps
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
