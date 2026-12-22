//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCleanupStaleWindowsOldExe_RemovesStaleOld(t *testing.T) {
	exe, err := os.Executable()
	require.NoError(t, err)
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		resolved = exe
	}
	oldPath := resolved + ".old"
	require.NoError(t, os.WriteFile(oldPath, []byte("stale"), 0o644))
	t.Cleanup(func() { _ = os.Remove(oldPath) })
	cleanupStaleWindowsOldExe()
	_, err = os.Stat(oldPath)
	require.True(t, os.IsNotExist(err))

	parked, err := os.CreateTemp(filepath.Dir(resolved), ".cleanup-running-*.exe")
	require.NoError(t, err)
	parkedPath := parked.Name()
	require.NoError(t, parked.Close())
	require.NoError(t, os.Remove(parkedPath))
	require.NoError(t, os.Rename(resolved, parkedPath))
	restored := false
	t.Cleanup(func() {
		if !restored {
			if err := os.Rename(parkedPath, resolved); err != nil {
				t.Errorf("restore executable: %v", err)
			}
		}
	})
	current, err := os.Executable()
	require.NoError(t, err)
	require.Equal(t, exe, current)
	_, err = filepath.EvalSymlinks(exe)
	require.True(t, os.IsNotExist(err))
	fallbackOld := exe + ".old"
	require.NoError(t, os.WriteFile(fallbackOld, []byte("stale after rename"), 0o600))
	t.Cleanup(func() { _ = os.Remove(fallbackOld) })
	cleanupStaleWindowsOldExe()
	_, err = os.Stat(fallbackOld)
	require.True(t, os.IsNotExist(err))
	info, err := os.Stat(parkedPath)
	require.NoError(t, err)
	require.True(t, info.Mode().IsRegular())
	require.NoError(t, os.Rename(parkedPath, resolved))
	restored = true
	_, err = filepath.EvalSymlinks(exe)
	require.NoError(t, err)

	dir := t.TempDir()
	fakeExe, fakeOld := filepath.Join(dir, "owned.exe"), filepath.Join(dir, "owned.exe.old")
	for p, d := range map[string]string{fakeExe: "current executable", fakeOld: "recoverable executable"} {
		require.NoError(t, os.WriteFile(p, []byte(d), 0o600))
	}
	calls := 0
	cleanupStaleWindowsOldExeWithResolver(func() (string, error) {
		calls++
		return fakeExe, errors.New("executable location unavailable")
	})
	require.Equal(t, 1, calls)
	for p, want := range map[string]string{fakeExe: "current executable", fakeOld: "recoverable executable"} {
		got, err := os.ReadFile(p)
		require.NoError(t, err)
		require.Equal(t, want, string(got))
	}
}

func TestCleanupStaleWindowsOldExe_NoOpWhenAbsent(t *testing.T) {
	cleanupStaleWindowsOldExe()
}
