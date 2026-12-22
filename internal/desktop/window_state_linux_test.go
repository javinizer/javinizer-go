//go:build linux

package desktop_test

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/desktop"
)

func mustReadBytes(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return b
}

func assertOnlyLinuxWindowStateFile(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "window-state.json", entries[0].Name())
}

func assertLinuxWindowStatePreserved(t *testing.T, dir, target string, original []byte, before os.FileInfo, want desktop.WindowState) {
	t.Helper()
	loaded, err := desktop.LoadWindowState()
	require.NoError(t, err)
	require.Equal(t, want, loaded)
	require.True(t, bytes.Equal(original, mustReadBytes(t, target)))
	after, err := os.Stat(target)
	require.NoError(t, err)
	require.True(t, os.SameFile(before, after))
	require.Equal(t, before.Mode().Perm(), after.Mode().Perm())
	assertOnlyLinuxWindowStateFile(t, dir)
}

func TestSaveWindowStateTempPathBudgetPreservesExistingState(t *testing.T) {
	root, err := filepath.Abs(t.TempDir())
	require.NoError(t, err)
	short := filepath.Join(root, "short")
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_CONFIG_HOME", short)
	old, next := desktop.WindowState{Width: 1200, Height: 800}, desktop.WindowState{Width: 1600, Height: 1000, Maximised: true}
	require.NoError(t, desktop.SaveWindowState(old))
	loaded, err := desktop.LoadWindowState()
	require.NoError(t, err)
	require.Equal(t, old, loaded)
	shortDir, err := desktop.UserDataDir()
	require.NoError(t, err)
	original := mustReadBytes(t, filepath.Join(shortDir, "window-state.json"))

	const baseBytes = 4066
	longBase := filepath.Join(root, "long")
	require.Less(t, len(longBase), baseBytes-2)
	for len(longBase)+130 < baseBytes {
		longBase = filepath.Join(longBase, strings.Repeat("d", 128))
	}
	longBase = filepath.Join(longBase, strings.Repeat("d", baseBytes-len(longBase)-1))
	require.Len(t, longBase, baseBytes)
	require.True(t, filepath.IsAbs(longBase))
	rel, err := filepath.Rel(root, longBase)
	require.NoError(t, err)
	require.False(t, filepath.IsAbs(rel))
	require.False(t, strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
	t.Setenv("XDG_CONFIG_HOME", longBase)
	dir, err := desktop.UserDataDir()
	if errors.Is(err, syscall.ENAMETOOLONG) {
		t.Skipf("filesystem cannot construct owned long-path fixture: %v", err)
	}
	require.NoError(t, err)
	require.Equal(t, filepath.Join(longBase, "Javinizer"), dir)
	require.Len(t, dir, 4076)
	target := filepath.Join(dir, "window-state.json")
	require.Len(t, target, 4094)
	require.Greater(t, len(dir)+1+20, 4095)
	if err = os.WriteFile(target, original, 0o600); errors.Is(err, syscall.ENAMETOOLONG) {
		t.Skipf("filesystem cannot seed owned long-path target: %v", err)
	}
	require.NoError(t, err)
	before, err := os.Stat(target)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), before.Mode().Perm())

	err = desktop.SaveWindowState(next)
	require.ErrorIs(t, err, syscall.ENAMETOOLONG)
	require.ErrorContains(t, err, "desktop: cannot create temp window state file")
	assertLinuxWindowStatePreserved(t, dir, target, original, before, old)

	t.Setenv("XDG_CONFIG_HOME", short)
	require.NoError(t, desktop.SaveWindowState(next))
	loaded, err = desktop.LoadWindowState()
	require.NoError(t, err)
	require.Equal(t, next, loaded)
	require.Equal(t, original, mustReadBytes(t, target))
	require.NoError(t, os.RemoveAll(filepath.Join(root, "long")))
}

func TestSaveWindowStateWriteLimitPreservesExistingState(t *testing.T) {
	const childEnv = "JAVINIZER_WINDOW_STATE_WRITE_LIMIT_CHILD"
	if root := os.Getenv(childEnv); root != "" {
		t.Setenv("XDG_CONFIG_HOME", root)
		t.Setenv("HOME", root)
		verifyWindowStateWriteLimit(t)
		return
	}

	var before, after syscall.Rlimit
	require.NoError(t, syscall.Getrlimit(syscall.RLIMIT_FSIZE, &before))
	exe, err := os.Executable()
	require.NoError(t, err)
	args := []string{"-test.run=^TestSaveWindowStateWriteLimitPreservesExistingState$", "-test.v"}
	if coverDir := flag.Lookup("test.gocoverdir"); coverDir != nil && coverDir.Value.String() != "" {
		args = append(args, "-test.gocoverdir="+coverDir.Value.String())
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = append(os.Environ(), childEnv+"="+t.TempDir())
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
	require.Contains(t, string(output), "--- PASS: TestSaveWindowStateWriteLimitPreservesExistingState")
	require.NoError(t, syscall.Getrlimit(syscall.RLIMIT_FSIZE, &after))
	require.Equal(t, before, after)
}

func verifyWindowStateWriteLimit(t *testing.T) {
	t.Helper()
	old, next := desktop.WindowState{Width: 1200, Height: 800}, desktop.WindowState{Width: 1600, Height: 1000, Maximised: true}
	require.NoError(t, desktop.SaveWindowState(old))
	dir, err := desktop.UserDataDir()
	require.NoError(t, err)
	path := filepath.Join(dir, "window-state.json")
	original := mustReadBytes(t, path)
	before, err := os.Stat(path)
	require.NoError(t, err)

	var originalLimit syscall.Rlimit
	require.NoError(t, syscall.Getrlimit(syscall.RLIMIT_FSIZE, &originalLimit))
	limited := originalLimit
	limited.Cur = 1
	signal.Ignore(syscall.SIGXFSZ)
	t.Cleanup(func() { signal.Reset(syscall.SIGXFSZ) })
	t.Cleanup(func() { require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &originalLimit)) })
	require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limited))
	err = desktop.SaveWindowState(next)
	require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &originalLimit))
	require.ErrorIs(t, err, syscall.EFBIG)
	require.ErrorContains(t, err, "desktop: cannot write window state")
	assertLinuxWindowStatePreserved(t, dir, path, original, before, old)

	require.NoError(t, desktop.SaveWindowState(next))
	loaded, err := desktop.LoadWindowState()
	require.NoError(t, err)
	require.Equal(t, next, loaded)
	assertOnlyLinuxWindowStateFile(t, dir)
}
