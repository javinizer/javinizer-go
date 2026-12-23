//go:build !windows

package movie_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/movie"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func TestCompareNFOBuiltInDenylistPrecedesWorkflowEvenWhenExplicitlyAllowed(t *testing.T) {
	if _, err := os.Stat("/dev/null"); os.IsNotExist(err) {
		t.Skip("platform has no /dev/null")
	} else {
		require.NoError(t, err)
	}
	link := filepath.Join(t.TempDir(), "device.nfo")
	require.NoError(t, os.Symlink("/dev/null", link))
	workflowCalls := 0
	router := gin.New()
	g := router.Group("/api/v1")
	movie.RegisterRoutes(g, g, movie.NewMovieDeps(nil,
		func(d *movie.MovieDeps) { d.AllowedDirs = []string{"/dev"} },
		movie.WithWorkflow(func() workflow.WorkflowInterface { workflowCalls++; return nil }),
	))
	for _, path := range []string{"/dev/null", link} {
		t.Run(path, func(t *testing.T) {
			body, err := json.Marshal(contracts.NFOComparisonRequest{NFOPath: path})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/movies/CHECK-001/compare-nfo", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			var result contracts.ErrorResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
			require.Equal(t, movie.ErrNFOAccessDenied.Error(), result.Error)
			require.Zero(t, workflowCalls)
		})
	}
}
