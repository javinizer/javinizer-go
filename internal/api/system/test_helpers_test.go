package system

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func createTestDeps(t *testing.T, cfg *config.Config, configFile string) *core.APIDeps {
	deps := testkit.CreateTestDeps(t, cfg, configFile)
	return deps
}

// systemDepsFromCore returns the same *core.APIDeps — all handler tests use the unified type.
func systemDepsFromCore(d *core.APIDeps) *core.APIDeps {
	return d
}

// newTestDeps creates a core.APIDeps for unit tests with the given config.
func newTestDeps(cfg *config.Config, opts ...func(*core.APIDeps)) *core.APIDeps {
	deps := &core.APIDeps{
		CoreDeps: &commandutil.CoreDeps{},
	}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	testkit.SetTestRuntime(deps, rt)
	for _, opt := range opts {
		opt(deps)
	}
	return deps
}

// withRegistry sets the ScraperRegistry on core.APIDeps.
func withRegistry(reg *scraperutil.ScraperRegistry) func(*core.APIDeps) {
	return func(d *core.APIDeps) {
		core.NewAPIRuntime(d).ReplaceReloadable(d.CoreDeps.GetConfig(), reg)
	}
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
