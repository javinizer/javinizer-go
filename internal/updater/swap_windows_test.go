//go:build windows

package updater

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const swapProbeEnv = "JAVINIZER_SWAP_PROBE_DIR"

// init turns a copy of this test binary into a stand-in for the desktop app.
// The first run updates itself and starts the new version; the second run is
// that new version, which records that it started.
func init() {
	dir := os.Getenv(swapProbeEnv)
	if dir == "" {
		return
	}
	if err := runSwapProbe(dir); err != nil {
		_ = os.WriteFile(filepath.Join(dir, "error"), []byte(err.Error()), 0o600)
		os.Exit(1)
	}
	os.Exit(0)
}

func runSwapProbe(dir string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, "staged.tmp")); os.IsNotExist(err) {
		partial := filepath.Join(dir, "relaunched.partial")
		if err := os.WriteFile(partial, []byte(exe), 0o600); err != nil {
			return err
		}
		return os.Rename(partial, filepath.Join(dir, "relaunched"))
	}
	s := &windowsSwapper{}
	if err := s.SwapAndRelaunch(context.Background(), filepath.Join(dir, "staged.tmp"), 0); err != nil {
		return err
	}
	return s.StartInstalled()
}

func TestWindowsSwapper_RunningAppUpdatesItselfAndStartsNewVersion(t *testing.T) {
	self, err := os.Executable()
	require.NoError(t, err)
	oldBytes, err := os.ReadFile(self)
	require.NoError(t, err)
	newBytes := append(append([]byte{}, oldBytes...), "new version"...)

	dir := filepath.Join(t.TempDir(), "My Apps & Tools")
	require.NoError(t, os.Mkdir(dir, 0o755))
	app := filepath.Join(dir, "Javinizer.exe")
	require.NoError(t, os.WriteFile(app, oldBytes, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "staged.tmp"), newBytes, 0o755))

	cmd := exec.CommandContext(t.Context(), app)
	cmd.Env = append(os.Environ(), swapProbeEnv+"="+dir)
	out, runErr := cmd.CombinedOutput()
	probeErr, _ := os.ReadFile(filepath.Join(dir, "error"))
	require.NoError(t, runErr, "%s%s", out, probeErr)

	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(dir, "relaunched"))
		return err == nil
	}, 30*time.Second, 50*time.Millisecond)
	startedPath, err := os.ReadFile(filepath.Join(dir, "relaunched"))
	require.NoError(t, err)
	assert.Equal(t, "Javinizer.exe", filepath.Base(string(startedPath)))

	installed, err := os.ReadFile(app)
	require.NoError(t, err)
	assert.Equal(t, len(newBytes), len(installed), "the new version must be installed at the app's path")
	parked, err := os.ReadFile(app + ".old")
	require.NoError(t, err)
	assert.Equal(t, len(oldBytes), len(parked), "the previous version is kept as .old until the next start")

	require.Eventually(t, func() bool { return os.Remove(app) == nil }, 30*time.Second, 50*time.Millisecond)
}

func TestWindowsSwapper_FailedSwapKeepsCurrentApp(t *testing.T) {
	app := filepath.Join(t.TempDir(), "Javinizer.exe")
	require.NoError(t, os.WriteFile(app, []byte("current"), 0o755))
	s := &windowsSwapper{exePath: app}

	require.Error(t, s.SwapAndRelaunch(t.Context(), filepath.Join(t.TempDir(), "missing.tmp"), 0))
	got, err := os.ReadFile(app)
	require.NoError(t, err)
	assert.Equal(t, "current", string(got))
	assert.NoFileExists(t, app+".old")

	require.ErrorContains(t, s.StartInstalled(), "start updated app")
}
