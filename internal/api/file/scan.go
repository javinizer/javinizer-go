package file

import (
	"net/http"
	"os"
	"path/filepath"

	"github.com/gin-gonic/gin"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

var (
	osGetwd       = os.Getwd
	osUserHomeDir = os.UserHomeDir
)

// @Summary Scan directory for video files
// @Description Scan a directory for video files and match JAV IDs
// @Tags web
// @Accept json
// @Produce json
// @Param request body contracts.ScanRequest true "Scan parameters"
// @Success 200 {object} contracts.ScanResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/scan [post]
func scanDirectory(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		req, ok := core.BindJSON[contracts.ScanRequest](c)
		if !ok {
			return
		}
		snap, ok := core.SnapshotProfileOrError(c, rt, req.ProfileID)
		if !ok {
			return
		}
		apiCfg := snap.APIConfig()
		scanCfg := apiCfg.ScannerConfig()

		dirFile, validPath, err := core.ValidateAndOpenPath(req.Path, apiCfg.SecurityConfig())
		if err != nil {
			apperrors.WriteAPIError(c, err)
			return
		}
		defer func() { _ = dirFile.Close() }()

		wf, wfErr := snap.ScanOnlyWorkflow()
		if core.WriteErrorIf(c, http.StatusInternalServerError, wfErr) {
			return
		}
		scanResult, err := wf.ScanAndMatch(c.Request.Context(), workflow.ScanAndMatchCmd{
			Directory: validPath, Recursive: req.Recursive,
			TimeoutSeconds: scanCfg.ScanTimeoutSeconds, MaxFiles: scanCfg.MaxFilesPerScan, Filter: req.Filter,
		})
		if core.WriteErrorIf(c, http.StatusInternalServerError, err) {
			return
		}
		if scanResult.TimedOut {
			core.WriteError(c, http.StatusServiceUnavailable, "scan operation timed out")
			return
		}

		files := core.MapSlice(scanResult.Files, func(fmi models.FileMatchInfo) contracts.FileInfo {
			return contracts.FileInfo{
				Name: fmi.Name, Path: fmi.Path, IsDir: false, Size: fmi.Size,
				ModTime: fmi.ModTime.Format("2006-01-02T15:04:05Z07:00"),
				Matched: fmi.MovieID != "", MovieID: fmi.MovieID,
				IsMultiPart: fmi.IsMultiPart, PartNumber: fmi.PartNumber, PartSuffix: fmi.PartSuffix,
			}
		})
		c.JSON(http.StatusOK, contracts.ScanResponse{Files: files, Count: len(files), Skipped: scanResult.SkippedPaths})
	}
}

func getCurrentWorkingDirectory(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		path, err := defaultPath(rt)
		if core.WriteErrorIf(c, http.StatusInternalServerError, err) {
			return
		}
		c.JSON(http.StatusOK, gin.H{"path": path})
	}
}

func defaultPath(rt *core.APIRuntime) (string, error) {
	if scanCfg := rt.GetAPIConfig().ScannerConfig(); len(scanCfg.AllowedDirectories) > 0 {
		return scanCfg.AllowedDirectories[0], nil
	}
	cwd, err := osGetwd()
	if err != nil {
		return "", err
	}
	if isRootPath(cwd) || isHomeDirectory(cwd) {
		return "", nil
	}
	return cwd, nil
}

func isRootPath(path string) bool {
	return path == "/" || path == string(filepath.Separator) ||
		(len(path) == 3 && path[1] == ':' && (path[2] == '\\' || path[2] == '/'))
}

func isHomeDirectory(path string) bool {
	home, err := osUserHomeDir()
	if err != nil || home == "" {
		return true
	}
	resolvedHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		resolvedHome = home
	}
	resolvedPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		resolvedPath = path
	}
	return resolvedPath == resolvedHome
}
