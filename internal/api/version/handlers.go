package version

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/system"
	"github.com/javinizer/javinizer-go/internal/update"
	"github.com/javinizer/javinizer-go/internal/version"
)

// VersionStatusResponse represents the response for version status endpoints.
type VersionStatusResponse struct {
	Current         string `json:"current"`          // Current installed version
	Commit          string `json:"commit"`           // Current commit hash
	BuildDate       string `json:"build_date"`       // Build timestamp
	Latest          string `json:"latest"`           // Latest available version
	UpdateAvailable bool   `json:"update_available"` // Whether an update is available
	Prerelease      bool   `json:"prerelease"`       // Whether latest is a prerelease
	CheckedAt       string `json:"checked_at"`       // When the check was performed
	Source          string `json:"source"`           // "cached" or "fresh"
	// InstallEnvironment reports how javinizer is running ("docker", "desktop",
	// or "cli") so the UI can render the right upgrade path: docker images can't
	// self-swap (read-only image), desktop apps need a new bundle, only cli
	// builds self-upgrade in place.
	InstallEnvironment string `json:"install_environment"`
	// UpgradeInstructions carries environment-specific guidance verbatim (e.g.
	// the `docker pull` command for docker, the releases URL for desktop, the
	// `javinizer upgrade` command for cli) so the frontend doesn't have to
	// hardcode the image ref or rebuild steps per environment.
	UpgradeInstructions string `json:"upgrade_instructions,omitempty"`
	// UpgradeCommands breaks the guidance into discrete, paste-ready command
	// lines per install method (cli_binary / homebrew / scoop / docker_pull /
	// docker_compose) so the UI can render one copy button per command instead
	// of copying the prose blob. Homebrew is only listed on darwin/linux hosts
	// and Scoop on windows hosts (no OS offers both). Empty for desktop
	// (in-app upgrade only).
	UpgradeCommands []system.UpgradeCommand `json:"upgrade_commands,omitempty"`
	Error           string                  `json:"error,omitempty"` // Error message if any
}

var (
	osExecutable = os.Executable
	evalSymlinks = filepath.EvalSymlinks
)

func detectInstallMethod() string {
	exe, err := osExecutable()
	if err != nil {
		return "manual"
	}
	if resolved, rerr := evalSymlinks(exe); rerr == nil {
		exe = resolved
	}
	return update.DetectInstallMethod(exe).String()
}

func handleVersion(deps commandutil.CoreDepsReader, force bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		cfg := deps.GetConfig()
		service := update.NewService(update.UpdateConfig{
			Enabled:                   cfg.System.VersionCheckEnabled,
			VersionCheckIntervalHours: cfg.System.VersionCheckIntervalHours,
			StableOnly:                cfg.System.VersionCheckStableOnly,
		})
		ctx := c.Request.Context()
		var cancel context.CancelFunc
		if force {
			ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
		}
		var stateSource update.UpdateSource
		var latest, checkedAt, errMsg string
		var available, prerelease bool
		if force {
			state, _ := service.ForceCheck(ctx)
			stateSource, latest, available, prerelease, checkedAt, errMsg = state.Source, state.Version, state.Available, state.Prerelease, state.CheckedAt, state.Error
		} else {
			state, _ := service.GetStatus(ctx)
			stateSource, latest, available, prerelease, checkedAt, errMsg = state.Source, state.Version, state.Available, state.Prerelease, state.CheckedAt, state.Error
		}

		env := deps.InstallEnvironment()
		resp := &VersionStatusResponse{
			Current:             version.Short(),
			Commit:              version.Commit,
			BuildDate:           version.BuildDate,
			InstallEnvironment:  string(env),
			UpgradeInstructions: system.UpgradeInstructions(env),
			UpgradeCommands:     system.UpgradeCommands(env, runtime.GOOS, false, "", detectInstallMethod()),
		}
		if !force && stateSource == update.UpdateSourceDisabled {
			resp.Source = string(update.UpdateSourceDisabled)
			c.JSON(http.StatusOK, resp)
			return
		}
		if !force && (stateSource == update.UpdateSourceNone || checkedAt == "") {
			resp.Source = string(update.UpdateSourceNone)
			c.JSON(http.StatusOK, resp)
			return
		}
		resp.Latest, resp.UpdateAvailable, resp.Prerelease = latest, available, prerelease
		resp.CheckedAt, resp.Source, resp.Error = checkedAt, string(stateSource), errMsg
		resp.UpgradeCommands = system.UpgradeCommands(env, runtime.GOOS, resp.Prerelease, resp.Latest, detectInstallMethod())
		c.JSON(http.StatusOK, resp)
	}
}

// @Summary Get version status
// @Description Get the current version and check if an update is available. Returns cached status unless explicitly refreshed.
// @Tags system
// @Produce json
// @Success 200 {object} VersionStatusResponse
// @Router /api/v1/version [get]
func versionStatus(deps commandutil.CoreDepsReader) gin.HandlerFunc {
	return handleVersion(deps, false)
}

// @Summary Force version check
// @Description Force a check for the latest version and update the cache.
// @Tags system
// @Produce json
// @Success 200 {object} VersionStatusResponse
// @Router /api/v1/version/check [post]
func versionCheck(deps commandutil.CoreDepsReader) gin.HandlerFunc {
	return handleVersion(deps, true)
}
