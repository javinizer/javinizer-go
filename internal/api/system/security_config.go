package system

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/config"
)

const maxSecurityConfigBodySize = 1 << 20

var filepathAbs = filepath.Abs

// SecurityUpdateRequest carries the operator-editable subset of the api.security block.
type SecurityUpdateRequest struct {
	AllowedDirectories []string `json:"allowed_directories"`
	DeniedDirectories  []string `json:"denied_directories"`
	AllowUNC           bool     `json:"allow_unc"`
	AllowedUNCServers  []string `json:"allowed_unc_servers"`
}

type securityResponse struct {
	Security config.SecurityConfig `json:"security"`
}

// @Summary Update security settings
// @Description Update the operator-editable api.security block (allowed_directories, denied_directories, allow_unc, allowed_unc_servers) and hot-reload the server. Other security fields are preserved. Requires an authenticated operator session.
// @Tags system
// @Accept json
// @Produce json
// @Param security body SecurityUpdateRequest true "Security block fields to persist"
// @Success 200 {object} securityResponse "Persisted security block after reload"
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/config/security [put]
func updateSecurityConfig(rt *core.APIRuntime) gin.HandlerFunc {
	deps := rt.Deps()
	svc := NewConfigUpdateService(rt, deps.ConfigFile)

	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSecurityConfigBodySize)
		body, err := io.ReadAll(c.Request.Body)
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				c.JSON(http.StatusRequestEntityTooLarge, contracts.ErrorResponse{Error: "Security configuration request is too large", Code: configInvalidCode})
				return
			}
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "Invalid security configuration format", Code: configInvalidCode})
			return
		}

		var raw map[string]json.RawMessage
		if err := json.Unmarshal(body, &raw); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "Invalid security configuration format", Code: configInvalidCode})
			return
		}

		for _, key := range []string{"allowed_directories", "denied_directories", "allow_unc", "allowed_unc_servers"} {
			if _, ok := raw[key]; !ok {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "Missing required field: " + key, Code: configInvalidCode})
				return
			}
		}

		var req SecurityUpdateRequest
		if err := json.Unmarshal(body, &req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "Invalid security configuration format", Code: configInvalidCode})
			return
		}

		for _, dir := range req.AllowedDirectories {
			if strings.TrimSpace(dir) == "" {
				continue
			}
			expanded := core.ExpandHomeDir(dir)
			abs, err := filepathAbs(expanded)
			if err != nil {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: fmt.Sprintf("allowed_directories entry %q could not be resolved to an absolute path", dir), Code: configInvalidCode})
				return
			}
			resolved, err := filepath.EvalSymlinks(abs)
			if err != nil {
				resolved = abs
			}
			if core.IsFilesystemRoot(resolved) {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: fmt.Sprintf("allowed_directories entry %q resolves to filesystem root; choose a specific folder", dir), Code: configInvalidCode})
				return
			}
		}

		rt.EnsureRuntime().WithConfigUpdateLock(func() {
			err := svc.UpdateFromDiskSnapshot(func(newCfg *config.Config) {
				newCfg.API.Security.AllowedDirectories = req.AllowedDirectories
				newCfg.API.Security.DeniedDirectories = req.DeniedDirectories
				newCfg.API.Security.AllowUNC = req.AllowUNC
				newCfg.API.Security.AllowedUNCServers = req.AllowedUNCServers
			})
			if err != nil {
				status, msg := mapConfigErrorToHTTP(err)
				c.JSON(status, configErrorResponse(status, msg))
				return
			}

			c.JSON(http.StatusOK, securityResponse{
				Security: deps.CoreDeps.GetConfig().API.Security,
			})
		})
	}
}
