package desktop

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func withTempUserDataDir(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	orig := userConfigDirFn
	userConfigDirFn = func() (string, error) { return tmp, nil }
	t.Cleanup(func() { userConfigDirFn = orig })
	dir, err := UserDataDir()
	require.NoError(t, err)
	return dir
}

func snapshotFileInfo(t *testing.T, path string) os.FileInfo {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	info, statErr := f.Stat()
	closeErr := f.Close()
	require.NoError(t, statErr)
	require.NoError(t, closeErr)
	return info
}

func seedWindowState(t *testing.T, state WindowState) (dir, path string, original []byte, before os.FileInfo) {
	t.Helper()
	dir = withTempUserDataDir(t)
	require.NoError(t, SaveWindowState(state))
	var err error
	path, err = windowStatePath()
	require.NoError(t, err)
	return dir, path, readFile(t, path), snapshotFileInfo(t, path)
}

func assertWindowStateFileUnchanged(t *testing.T, path string, original []byte, before os.FileInfo) {
	t.Helper()
	require.Equal(t, original, readFile(t, path))
	after := snapshotFileInfo(t, path)
	require.True(t, os.SameFile(before, after))
	require.Equal(t, before.Mode().Perm(), after.Mode().Perm())
}

func assertOnlyWindowStateFile(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, windowStateFile, entries[0].Name())
}

func TestWindowState_LoadSaveClampAndJSON(t *testing.T) {
	dir := withTempUserDataDir(t)
	got, err := LoadWindowState()
	require.NoError(t, err)
	assert.Equal(t, WindowState{}, got)
	require.NoError(t, os.WriteFile(filepath.Join(dir, windowStateFile), []byte("{not json"), 0o600))
	got, err = LoadWindowState()
	require.NoError(t, err)
	assert.Equal(t, WindowState{}, got)

	maxInt := int(^uint(0) >> 1)
	cases := []struct {
		name        string
		input, want WindowState
	}{
		{"zero", WindowState{}, WindowState{}},
		{"normal", WindowState{1400, 950, false}, WindowState{1400, 950, false}},
		{"maximised", WindowState{1280, 800, true}, WindowState{1280, 800, true}},
		{"below_min", WindowState{100, 100, false}, WindowState{windowStateMinWidth, windowStateMinHeight, false}},
		{"above_max", WindowState{99999, 99999, false}, WindowState{windowStateMaxWidth, windowStateMaxHeight, false}},
		{"maximum_int", WindowState{maxInt, maxInt, true}, WindowState{windowStateMaxWidth, windowStateMaxHeight, true}},
		{"minimum_int", WindowState{-maxInt - 1, -maxInt - 1, true}, WindowState{windowStateMinWidth, windowStateMinHeight, true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := withTempUserDataDir(t)
			assert.Equal(t, tc.want, clampWindowState(tc.input))
			require.NoError(t, SaveWindowState(tc.input))
			p := filepath.Join(d, windowStateFile)
			assert.Equal(t, fmt.Sprintf("{\n  \"width\": %d,\n  \"height\": %d,\n  \"maximised\": %t\n}", tc.want.Width, tc.want.Height, tc.want.Maximised), string(readFile(t, p)))
			loaded, err := LoadWindowState()
			require.NoError(t, err)
			assert.Equal(t, tc.want, loaded)
			assertOnlyWindowStateFile(t, d)
			if runtime.GOOS != "windows" {
				info, err := os.Stat(p)
				require.NoError(t, err)
				assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
			}
		})
	}
}

func TestWindowState_FailurePaths(t *testing.T) {
	t.Run("unavailable data directory", func(t *testing.T) {
		blocked := filepath.Join(t.TempDir(), "not-a-directory")
		require.NoError(t, os.WriteFile(blocked, []byte("retain data"), 0o600))
		orig := userConfigDirFn
		userConfigDirFn = func() (string, error) { return blocked, nil }
		t.Cleanup(func() { userConfigDirFn = orig })
		state, err := LoadWindowState()
		require.ErrorContains(t, err, "cannot resolve window state path")
		require.Equal(t, WindowState{}, state)
		require.ErrorContains(t, SaveWindowState(WindowState{Width: 1200, Height: 800}), "cannot resolve window state path")
		require.Equal(t, "retain data", string(readFile(t, blocked)))
	})

	t.Run("target is directory", func(t *testing.T) {
		root := withTempUserDataDir(t)
		target := filepath.Join(root, windowStateFile)
		require.NoError(t, os.Mkdir(target, 0o700))
		sentinel := filepath.Join(target, "retain.txt")
		require.NoError(t, os.WriteFile(sentinel, []byte("existing contents"), 0o600))
		state, err := LoadWindowState()
		require.ErrorContains(t, err, "cannot read window state")
		require.Equal(t, WindowState{}, state)
		require.ErrorContains(t, SaveWindowState(WindowState{Width: 1200, Height: 800}), "cannot commit window state")
		require.Equal(t, "existing contents", string(readFile(t, sentinel)))
		assertOnlyWindowStateFile(t, root)
	})
}

type windowStateFileAfterClose struct {
	*os.File
	afterClose func() error
}

func (f *windowStateFileAfterClose) Close() error {
	if err := f.File.Close(); err != nil {
		return err
	}
	return f.afterClose()
}

func TestPersistWindowState_Contracts(t *testing.T) {
	old := WindowState{Width: 1200, Height: 800}
	next := WindowState{Width: 1600, Height: 1000, Maximised: true}
	nextData, err := json.MarshalIndent(next, "", "  ")
	require.NoError(t, err)

	t.Run("directory replaced after resolution", func(t *testing.T) {
		dir, path, original, before := seedWindowState(t, old)
		movedDir := dir + "-moved"
		require.NoError(t, os.Rename(dir, movedDir))
		blocker := []byte("another writer replaced the directory")
		require.NoError(t, os.WriteFile(dir, blocker, 0o600))
		created := false
		err := persistWindowState(path, nextData, func(string, string) (windowStateTempFile, error) {
			created = true
			return nil, errors.New("unexpected staging creation")
		})
		require.ErrorIs(t, err, syscall.ENOTDIR)
		require.ErrorContains(t, err, "desktop: cannot create window state dir "+dir)
		var pathErr *os.PathError
		require.ErrorAs(t, err, &pathErr)
		require.Equal(t, "mkdir", pathErr.Op)
		require.Equal(t, dir, pathErr.Path)
		require.False(t, created)
		require.Equal(t, blocker, readFile(t, dir))
		assertWindowStateFileUnchanged(t, filepath.Join(movedDir, windowStateFile), original, before)
		assertOnlyWindowStateFile(t, movedDir)

		require.NoError(t, os.Remove(dir))
		require.NoError(t, os.Rename(movedDir, dir))
		require.NoError(t, SaveWindowState(next))
		loaded, err := LoadWindowState()
		require.NoError(t, err)
		require.Equal(t, next, loaded)
		assertOnlyWindowStateFile(t, dir)
	})

	for _, failure := range []string{"close", "chmod_after_close"} {
		t.Run("staging_"+failure, func(t *testing.T) {
			dir, path, original, before := seedWindowState(t, old)
			closeErr := errors.New("staging close failed")
			var stage string
			creates, closes := 0, 0
			err := persistWindowState(path, nextData, func(gotDir, pattern string) (windowStateTempFile, error) {
				creates++
				require.Equal(t, dir, gotDir)
				require.Equal(t, ".window-state-*.json", pattern)
				f, err := os.CreateTemp(gotDir, pattern)
				require.NoError(t, err)
				t.Cleanup(func() { _ = f.Close() })
				stage = f.Name()
				return &windowStateFileAfterClose{File: f, afterClose: func() error {
					closes++
					require.Equal(t, nextData, readFile(t, stage))
					_, err := f.Write([]byte("must already be closed"))
					require.ErrorIs(t, err, os.ErrClosed)
					if failure == "close" {
						return &os.PathError{Op: "close", Path: stage, Err: closeErr}
					}
					require.NoError(t, os.Remove(stage))
					return nil
				}}, nil
			})
			require.Equal(t, 1, creates)
			require.Equal(t, 1, closes)
			var pathErr *os.PathError
			require.ErrorAs(t, err, &pathErr)
			require.Equal(t, stage, pathErr.Path)
			if failure == "close" {
				require.ErrorIs(t, err, closeErr)
				require.ErrorContains(t, err, "desktop: cannot close temp window state")
				require.Equal(t, "close", pathErr.Op)
			} else {
				require.ErrorIs(t, err, os.ErrNotExist)
				require.ErrorContains(t, err, "desktop: cannot chmod window state")
				require.Equal(t, "chmod", pathErr.Op)
			}
			_, err = os.Stat(stage)
			require.ErrorIs(t, err, os.ErrNotExist)
			assertWindowStateFileUnchanged(t, path, original, before)
			loaded, err := LoadWindowState()
			require.NoError(t, err)
			require.Equal(t, old, loaded)
			assertOnlyWindowStateFile(t, dir)

			require.NoError(t, SaveWindowState(next))
			loaded, err = LoadWindowState()
			require.NoError(t, err)
			require.Equal(t, next, loaded)
			if runtime.GOOS != "windows" {
				info, err := os.Stat(path)
				require.NoError(t, err)
				require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
			}
			assertOnlyWindowStateFile(t, dir)
		})
	}
}
