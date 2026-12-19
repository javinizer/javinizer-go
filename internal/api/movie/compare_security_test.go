package movie

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	"github.com/javinizer/javinizer-go/internal/api/core"
)

func TestCompareNFO_EnforcesDeniedDirectoriesAndUNCPolicy(t *testing.T) {
	gin.SetMode(gin.TestMode)

	allowedDir := t.TempDir()
	deniedDir := filepath.Join(allowedDir, "denied")
	require.NoError(t, os.MkdirAll(deniedDir, 0o755))

	deniedNFO := filepath.Join(deniedDir, "IPX-123.nfo")
	require.NoError(t, os.WriteFile(deniedNFO, []byte("<movie></movie>"), 0o644))

	t.Run("handler blocks file inside DeniedDirectories via WithSecurityConfigFn", func(t *testing.T) {
		deps := NewMovieDeps(nil, WithSecurityConfigFn(func() *core.SecurityNarrowConfig {
			return &core.SecurityNarrowConfig{
				AllowedDirectories: []string{allowedDir},
				DeniedDirectories:  []string{deniedDir},
				AllowUNC:           false,
			}
		}))

		router := gin.New()
		router.POST("/movies/:id/compare-nfo", compareNFO(deps))

		body, err := json.Marshal(map[string]string{"nfo_path": deniedNFO})
		require.NoError(t, err)

		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/movies/IPX-123/compare-nfo", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusForbidden, w.Code)
	})

	t.Run("SecurityCfg enforces DeniedDirectories and nil SecurityConfig fails closed", func(t *testing.T) {
		deps := NewMovieDeps(nil)
		deps.SecurityCfg = &core.SecurityNarrowConfig{
			AllowedDirectories: []string{allowedDir},
			DeniedDirectories:  []string{deniedDir},
		}
		sec := deps.getSecurityConfig()
		require.NotNil(t, sec)
		_, err := validateNFOPathWithSecurity(deniedNFO, sec)
		assert.ErrorIs(t, err, ErrNFOAccessDenied)

		_, err = validateNFOPathWithSecurity(deniedNFO, nil)
		assert.ErrorIs(t, err, ErrNFOAccessDenied)

		depsNilFn := NewMovieDeps(nil, WithSecurityConfigFn(func() *core.SecurityNarrowConfig { return nil }))
		depsNilFn.AllowedDirs = []string{allowedDir}
		assert.Equal(t, []string{allowedDir}, depsNilFn.getSecurityConfig().AllowedDirectories)
	})

	t.Run("UNC path rejected with ErrNFOAccessDenied when AllowUNC is false", func(t *testing.T) {
		_, err := validateNFOPathWithSecurity(`//server/share/IPX-123.nfo`, &core.SecurityNarrowConfig{
			AllowedDirectories: []string{allowedDir},
			AllowUNC:           false,
		})
		assert.ErrorIs(t, err, ErrNFOAccessDenied)
		assert.ErrorIs(t, mapValidateNFOError(apperrors.NewPathError(apperrors.ErrUNCPathBlocked, `\\server\share\IPX-123.nfo`)), ErrNFOAccessDenied)
	})
}
