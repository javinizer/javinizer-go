//go:build linux

package updater

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var _ Swapper = NewLinuxSwapper()

func writeExecFixture(t *testing.T, name, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(p, []byte(content), mode))
	return p
}

func withOSExecutable(t *testing.T, fn func() (string, error)) {
	t.Helper()
	orig := osExecutable
	osExecutable = fn
	t.Cleanup(func() { osExecutable = orig })
}

func TestLinuxSwapper_StageAndHelpers(t *testing.T) {
	s := NewLinuxSwapper()
	require.IsType(t, &linuxSwapper{}, s)

	p := writeExecFixture(t, "staged.AppImage", "#!/bin/sh\n", 0o600)
	got, err := s.Stage(context.Background(), p, "Javinizer-linux-x86_64.AppImage")
	require.NoError(t, err)
	assert.Equal(t, p, got)
	info, err := os.Stat(p)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())

	_, err = s.Stage(context.Background(), filepath.Join(t.TempDir(), "no-such-staged-AppImage"), "x.AppImage")
	assert.Error(t, err)

	const pid = 12345
	const target = "/home/user/Applications/Javinizer-linux-x86_64.AppImage"
	const staged = "/home/user/Applications/.javinizer-bundle-upgrade-42.tmp"
	for _, preserve := range []bool{true, false} {
		script := renderLinuxHelperScript(pid, target, staged, preserve)
		for _, want := range []string{strconv.Itoa(pid), target, staged, "kill -0", "mv -f", "chmod +x", "nohup", "150", "exit 1"} {
			assert.Contains(t, script, want)
		}
		assert.Equal(t, preserve, strings.Contains(script, "APPIMAGE_EXTRACT_AND_RUN"))
		idxKill, idxMv := strings.Index(script, "kill -0"), strings.Index(script, "mv -f")
		idxChmod, idxNohup := strings.Index(script, "chmod +x"), strings.Index(script, "nohup")
		assert.True(t, idxKill < idxMv && idxMv < idxChmod && idxChmod < idxNohup)
		assert.True(t, strings.Contains(script, "&\n") || strings.HasSuffix(strings.TrimSpace(script), "&"))
	}
}

func TestLinuxSwapper_Target(t *testing.T) {
	s := &linuxSwapper{}
	bundle := writeExecFixture(t, "Javinizer.AppImage", "#!/bin/sh\n", 0o755)
	nonExec := writeExecFixture(t, "Javinizer.AppImage", "not executable", 0o600)

	for _, tc := range []struct {
		name    string
		env     string
		setup   func(*testing.T)
		want    string
		wantErr bool
	}{
		{name: "appimage_env", env: bundle, want: bundle},
		{name: "fallback_to_exe", env: ""},
		{name: "non_exec_fallback", env: nonExec},
		{name: "executable_error", setup: func(t *testing.T) {
			withOSExecutable(t, func() (string, error) { return "", errors.New("osExecutable seam failed") })
		}, wantErr: true},
		{name: "eval_symlinks_error", env: "", setup: func(t *testing.T) {
			orig := evalSymlinks
			evalSymlinks = func(string) (string, error) { return "", errors.New("evalSymlinks seam failed") }
			t.Cleanup(func() { evalSymlinks = orig })
		}, wantErr: true},
		{name: "fallback_not_executable", env: "", setup: func(t *testing.T) {
			orig := evalSymlinks
			evalSymlinks = func(string) (string, error) { return nonExec, nil }
			t.Cleanup(func() { evalSymlinks = orig })
		}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("APPIMAGE", tc.env)
			if tc.setup != nil {
				tc.setup(t)
			}
			got, err := s.Target()
			if tc.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tc.want != "" {
				assert.Equal(t, tc.want, got)
			} else {
				assert.NotEmpty(t, got)
				assert.NotEqual(t, nonExec, got)
				assert.True(t, fileExistsAndExecutable(got))
			}
		})
	}
}

func TestResolveAppImageTarget(t *testing.T) {
	envFile := writeExecFixture(t, "env.AppImage", "#!/bin/sh\n", 0o755)
	exeFile := writeExecFixture(t, "exe", "#!/bin/sh\n", 0o755)
	resolvedExe, err := filepath.EvalSymlinks(exeFile)
	require.NoError(t, err)

	for _, tc := range []struct {
		name, env, exe, want string
		wantErr              bool
	}{
		{"env_valid", envFile, "/nonexistent/exe", envFile, false},
		{"env_empty", "", exeFile, resolvedExe, false},
		{"env_missing", filepath.Join(t.TempDir(), "missing.AppImage"), exeFile, resolvedExe, false},
		{"both_missing", "/nonexistent/env.AppImage", "/nonexistent/exe", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveAppImageTarget(tc.env, tc.exe)
			if tc.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestLinuxSwapper_CanSwap(t *testing.T) {
	s := &linuxSwapper{}
	bundle := writeExecFixture(t, "Javinizer.AppImage", "#!/bin/sh\n", 0o755)
	t.Setenv("APPIMAGE", bundle)
	assert.NoError(t, s.CanSwap())

	for _, tc := range []struct {
		name       string
		setup      func(*testing.T)
		wantSub    string
		notWantSub string
		skipRoot   bool
	}{
		{name: "read_only_dir", skipRoot: true, setup: func(t *testing.T) {
			dir := filepath.Dir(writeExecFixture(t, "ro.AppImage", "#!/bin/sh\n", 0o755))
			t.Setenv("APPIMAGE", filepath.Join(dir, "ro.AppImage"))
			require.NoError(t, os.Chmod(dir, 0o500))
			t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		}},
		{name: "target_error", setup: func(t *testing.T) {
			withOSExecutable(t, func() (string, error) { return "", errors.New("osExecutable seam failed") })
		}},
		{name: "create_temp_non_perm", notWantSub: "no write permission", setup: func(t *testing.T) {
			orig := osCreateTemp
			osCreateTemp = func(string, string) (*os.File, error) { return nil, errors.New("ENOSPC") }
			t.Cleanup(func() { osCreateTemp = orig })
		}},
		{name: "create_temp_perm", wantSub: "no write permission", setup: func(t *testing.T) {
			orig := osCreateTemp
			osCreateTemp = func(string, string) (*os.File, error) { return nil, syscall.EACCES }
			t.Cleanup(func() { osCreateTemp = orig })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skipRoot && os.Geteuid() == 0 {
				t.Skip("root bypasses permission check")
			}
			t.Setenv("APPIMAGE", bundle)
			tc.setup(t)
			err := s.CanSwap()
			require.Error(t, err)
			if tc.wantSub != "" {
				assert.Contains(t, err.Error(), tc.wantSub)
			}
			if tc.notWantSub != "" {
				assert.NotContains(t, err.Error(), tc.notWantSub)
			}
		})
	}
}

func TestLinuxSwapper_SwapAndRelaunch(t *testing.T) {
	s := &linuxSwapper{}
	target := writeExecFixture(t, "Javinizer.AppImage", "#!/bin/sh\nexit 0\n", 0o755)
	t.Setenv("APPIMAGE", target)

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	assert.Error(t, s.SwapAndRelaunch(canceled, target, 1))

	cmd := exec.Command("sh", "-c", "exit 0")
	require.NoError(t, cmd.Start())
	deadPID := cmd.Process.Pid
	require.NoError(t, cmd.Wait())
	require.NoError(t, s.SwapAndRelaunch(context.Background(), filepath.Join(filepath.Dir(target), "no-such-staged-AppImage"), deadPID))
	info, err := os.Stat(target)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode().Perm()&0o111)

	t.Run("target_error", func(t *testing.T) {
		withOSExecutable(t, func() (string, error) { return "", errors.New("osExecutable seam failed") })
		assert.Error(t, s.SwapAndRelaunch(context.Background(), "/tmp/staged", 1))
	})
	t.Run("start_error", func(t *testing.T) {
		orig := newSwapHelperCmd
		newSwapHelperCmd = func(ctx context.Context, script string) *exec.Cmd {
			return exec.CommandContext(ctx, "/this/interpreter/does/not/exist", "-c", script)
		}
		t.Cleanup(func() { newSwapHelperCmd = orig })
		assert.Error(t, s.SwapAndRelaunch(context.Background(), "/tmp/staged", 1))
	})
}
