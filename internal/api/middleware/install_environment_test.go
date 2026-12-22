package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/system"
)

func doMiddlewareGet(router http.Handler, path, remoteAddr string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestInstallEnvironmentInjector(t *testing.T) {
	var typedNil *commandutil.CoreDeps
	newDeps := func(env system.Environment) *commandutil.CoreDeps {
		d := &commandutil.CoreDeps{}
		d.SetInstallEnvironment(env)
		return d
	}
	for _, tc := range []struct {
		name string
		deps *commandutil.CoreDeps
		want system.Environment
	}{
		{"desktop", newDeps(system.EnvironmentDesktop), system.EnvironmentDesktop},
		{"docker", newDeps(system.EnvironmentDocker), system.EnvironmentDocker},
		{"cli", newDeps(system.EnvironmentCLI), system.EnvironmentCLI},
		{"nil deps defaults to cli", nil, system.EnvironmentCLI},
		{"typed nil deps defaults to cli", typedNil, system.EnvironmentCLI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			r.Use(InstallEnvironmentInjector(tc.deps))
			r.GET("/test", func(c *gin.Context) {
				got, ok := apperrors.InstallEnvironmentFromContext(c.Request.Context())
				require.True(t, ok)
				assert.Equal(t, tc.want, got)
				c.Status(http.StatusOK)
			})
			assert.Equal(t, http.StatusOK, doMiddlewareGet(r, "/test", "").Code)
		})
	}
}

func TestValidateJobID(t *testing.T) {
	for _, path := range []string{"/jobs/.", "/jobs/..", "/jobs/a%5Cb", "/missing-id"} {
		t.Run(path, func(t *testing.T) {
			called := false
			r := gin.New()
			h := func(c *gin.Context) { called = true; c.Status(http.StatusNoContent) }
			r.GET("/jobs/:id", ValidateJobID(), h)
			r.GET("/missing-id", ValidateJobID(), h)
			rec := doMiddlewareGet(r, path, "")
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Contains(t, rec.Body.String(), `"error":`)
			require.False(t, called)
		})
	}

	r := gin.New()
	observed := ""
	r.GET("/jobs/:id", ValidateJobID(), func(c *gin.Context) { observed = c.Param("id"); c.Status(http.StatusNoContent) })
	rec := doMiddlewareGet(r, "/jobs/job-123_abc", "")
	require.Equal(t, http.StatusNoContent, rec.Code)
	require.Equal(t, "job-123_abc", observed)
}
