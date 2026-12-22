package version

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/system"
	"github.com/javinizer/javinizer-go/internal/update"
	appversion "github.com/javinizer/javinizer-go/internal/version"
)

func newTestVersionDeps(t *testing.T, enabled bool) *core.APIDeps {
	t.Helper()
	t.Setenv("JAVINIZER_DATA_DIR", t.TempDir())
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.VersionCheckEnabled = enabled
	deps := &core.APIDeps{}
	rt := core.NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	testkit.SetTestRuntime(deps, rt)
	return deps
}

func doVersionReq(t *testing.T, method, path string, h gin.HandlerFunc) VersionStatusResponse {
	t.Helper()
	r := gin.New()
	r.Handle(method, path, h)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	require.Equal(t, 200, w.Code)
	var resp VersionStatusResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, appversion.Short(), resp.Current)
	assert.Equal(t, appversion.Commit, resp.Commit)
	assert.Equal(t, appversion.BuildDate, resp.BuildDate)
	return resp
}

func TestVersionStatusAndCheck(t *testing.T) {
	deps := newTestVersionDeps(t, false)
	resp := doVersionReq(t, "GET", "/version", versionStatus(deps.CoreDeps))
	assert.Equal(t, string(update.UpdateSourceDisabled), resp.Source)
	assert.False(t, resp.UpdateAvailable)
	assert.Empty(t, resp.CheckedAt)
	assert.Empty(t, resp.Latest)
	assert.Equal(t, "cli", resp.InstallEnvironment)

	chk := doVersionReq(t, "POST", "/version/check", versionCheck(deps.CoreDeps))
	assert.Equal(t, string(update.UpdateSourceDisabled), chk.Source)
	assert.False(t, chk.Prerelease)
	assert.False(t, chk.UpdateAvailable)
	assert.Empty(t, chk.Error)

	deps = newTestVersionDeps(t, true)
	resp = doVersionReq(t, "GET", "/version", versionStatus(deps.CoreDeps))
	assert.Equal(t, string(update.UpdateSourceNone), resp.Source)
	assert.False(t, resp.UpdateAvailable)
	assert.Empty(t, resp.CheckedAt)
	assert.Empty(t, resp.Latest)

	checkedAt := time.Now().UTC().Format(time.RFC3339)
	data, err := json.Marshal(map[string]any{"version": "v9.9.9", "checked_at": checkedAt, "available": true, "prerelease": true, "source": string(update.UpdateSourceCached), "error": "cached error"})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(os.Getenv("JAVINIZER_DATA_DIR"), "update_cache.json"), data, 0o644))
	resp = doVersionReq(t, "GET", "/version", versionStatus(deps.CoreDeps))
	assert.Equal(t, string(update.UpdateSourceCached), resp.Source)
	assert.Equal(t, "v9.9.9", resp.Latest)
	assert.Equal(t, checkedAt, resp.CheckedAt)
	assert.True(t, resp.UpdateAvailable)
	assert.True(t, resp.Prerelease)
	assert.Equal(t, "cached error", resp.Error)
}

func TestVersionStatus_InstallEnvironment(t *testing.T) {
	cliKeys := []string{"cli_binary"}
	switch runtime.GOOS {
	case "darwin", "linux":
		cliKeys = append(cliKeys, "homebrew")
	case "windows":
		cliKeys = append(cliKeys, "scoop")
	}
	for _, tc := range []struct {
		env      system.Environment
		wantEnv  string
		wantSub  string
		wantKeys []string
	}{
		{system.EnvironmentDocker, "docker", "docker pull", []string{"docker_pull", "docker_compose"}},
		{system.EnvironmentDesktop, "desktop", "Update & restart", nil},
		{system.EnvironmentCLI, "cli", "javinizer upgrade", cliKeys},
	} {
		t.Run(tc.wantEnv, func(t *testing.T) {
			deps := newTestVersionDeps(t, false)
			deps.CoreDeps.SetInstallEnvironment(tc.env)
			resp := doVersionReq(t, "GET", "/version", versionStatus(deps.CoreDeps))
			assert.Equal(t, tc.wantEnv, resp.InstallEnvironment)
			assert.Contains(t, resp.UpgradeInstructions, tc.wantSub)
			var gotKeys []string
			for _, cmd := range resp.UpgradeCommands {
				gotKeys = append(gotKeys, cmd.Key)
				assert.NotEmpty(t, cmd.Command)
				assert.NotContains(t, cmd.Command, "\n")
			}
			assert.Equal(t, tc.wantKeys, gotKeys)
			if tc.env == system.EnvironmentDocker {
				assert.Contains(t, resp.UpgradeCommands[0].Command, "ghcr.io/javinizer/javinizer-go")
			}
		})
	}
}

func TestDetectInstallMethod(t *testing.T) {
	t.Cleanup(func() { osExecutable, evalSymlinks = os.Executable, filepath.EvalSymlinks })
	for _, tc := range []struct {
		name string
		exec func() (string, error)
		eval func(string) (string, error)
		want string
	}{
		{"exec error", func() (string, error) { return "", assert.AnError }, filepath.EvalSymlinks, "manual"},
		{"symlink error", func() (string, error) { return "/usr/local/bin/javinizer", nil }, func(string) (string, error) { return "", assert.AnError }, "manual"},
		{"homebrew", func() (string, error) { return "/usr/local/bin/javinizer", nil }, func(string) (string, error) { return "/opt/homebrew/Cellar/javinizer/1.4.0/bin/javinizer", nil }, "homebrew"},
		{"scoop", func() (string, error) { return "C:/Users/x/bin/javinizer.exe", nil }, func(string) (string, error) { return "C:/Users/x/scoop/apps/javinizer/current/javinizer.exe", nil }, "scoop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			osExecutable, evalSymlinks = tc.exec, tc.eval
			assert.Equal(t, tc.want, detectInstallMethod())
		})
	}
}

func TestRegisterRoutes(t *testing.T) {
	assert.NotPanics(t, func() { RegisterRoutes(gin.New().Group("/api/v1"), &core.APIDeps{}) })
}
