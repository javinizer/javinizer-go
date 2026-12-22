//go:build windows

package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
)

func TestNativeWindowsFileIdentityContracts(t *testing.T) {
	root := t.TempDir()
	opened, canonical, err := ValidateAndOpenPath(root, &SecurityNarrowConfig{AllowedDirectories: []string{root}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = opened.Close() })
	openedInfo, err := opened.Stat()
	require.NoError(t, err)
	pathInfo, err := os.Stat(canonical)
	require.NoError(t, err)
	require.True(t, openedInfo.IsDir() && os.SameFile(openedInfo, pathInfo))
	id, err := getFileIdentity(pathInfo)
	require.ErrorIs(t, err, apperrors.ErrInodeExtraction)
	require.Equal(t, fileIdentity{}, id)

	first, err := os.CreateTemp(root, "identity-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = first.Close() })
	second, err := os.Open(first.Name())
	require.NoError(t, err)
	t.Cleanup(func() { _ = second.Close() })
	other, err := os.CreateTemp(root, "other-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close() })
	firstID, err := getFileIdentityFromFd(first)
	require.NoError(t, err)
	secondID, err := getFileIdentityFromFd(second)
	require.NoError(t, err)
	otherID, err := getFileIdentityFromFd(other)
	require.NoError(t, err)
	require.Equal(t, firstID, secondID)
	require.NotEqual(t, firstID, otherID)
	var native syscall.ByHandleFileInformation
	require.NoError(t, syscall.GetFileInformationByHandle(syscall.Handle(first.Fd()), &native))
	require.Equal(t, fileIdentity{native.VolumeSerialNumber, native.FileIndexHigh, native.FileIndexLow}, firstID)
	require.NoError(t, first.Close())
	closedID, err := getFileIdentityFromFd(first)
	require.ErrorIs(t, err, windows.ERROR_INVALID_HANDLE)
	require.Equal(t, fileIdentity{}, closedID)
}

func TestNativeWindowsReparseFallbackContracts(t *testing.T) {
	ownedRoot := t.TempDir()
	root, err := filepath.EvalSymlinks(ownedRoot)
	require.NoError(t, err)
	existing, missing := filepath.Join(root, "existing"), filepath.Join(root, "missing")
	require.NoError(t, os.Mkdir(existing, 0700))
	fs := afero.NewOsFs()
	for _, h := range []struct {
		name    string
		resolve func(string, afero.Fs) (string, error)
	}{{"path", resolveReparseFallback}, {"parent", resolveReparseParentFallback}} {
		t.Run(h.name, func(t *testing.T) {
			got, err := h.resolve(existing+string(filepath.Separator)+".", fs)
			require.NoError(t, err)
			require.Equal(t, filepath.Clean(existing), got)
			got, err = h.resolve(missing, fs)
			require.ErrorIs(t, err, apperrors.ErrPathUnresolvable)
			require.Empty(t, got)
		})
	}
	seamCalls := 0
	withEvalSymlinksFunc(t, func(path string) (string, error) {
		if filepath.Clean(path) == existing {
			seamCalls++
			return "", errors.New("unresolvable reparse point")
		}
		return filepath.EvalSymlinks(path)
	})
	validator := NewPathValidatorWithUNC(fs, []string{root}, nil, false, nil)
	got, err := validator.ValidateDir(existing)
	require.NoError(t, err)
	require.Equal(t, existing, got)
	require.Positive(t, seamCalls)
	_, err = NewPathValidatorWithUNC(fs, []string{root}, []string{existing}, false, nil).ValidateDir(existing)
	require.ErrorIs(t, err, apperrors.ErrPathInDenylist)
	leaf := filepath.Join(existing, "new", "child")
	got, err = validator.canonicalizePath(leaf)
	require.NoError(t, err)
	require.Equal(t, leaf, got)
	_, err = validator.ValidateDir(leaf)
	require.ErrorIs(t, err, apperrors.ErrPathNotExist)
}

func TestNativeWindowsShortPathResolutionContracts(t *testing.T) {
	t.Run("target disappears before retry", func(t *testing.T) {
		root, err := filepath.EvalSymlinks(t.TempDir())
		require.NoError(t, err)
		require.Len(t, filepath.VolumeName(root), 2)
		subtree := `\\?\` + filepath.Join(root, "short-path-retry")
		t.Cleanup(func() { require.NoError(t, os.RemoveAll(subtree)) })
		seg := strings.Repeat("owned-segment-", 6)
		path := filepath.Join(subtree, seg, seg, seg, "marker.txt")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
		require.NoError(t, os.WriteFile(path, []byte("original"), 0600))
		calls := 0
		var retryErr error
		got := resolveShortPathNameWith(path, func(input, output *uint16, size uint32) (uint32, error) {
			calls++
			n, callErr := windows.GetLongPathName(input, output, size)
			if calls == 1 {
				require.NoError(t, callErr)
				require.Greater(t, n, size)
				require.NoError(t, os.Remove(path))
			} else {
				require.Error(t, callErr)
				retryErr = callErr
			}
			return n, callErr
		})
		require.Equal(t, 2, calls)
		require.Error(t, retryErr)
		require.Equal(t, path, got)
		require.NoError(t, os.WriteFile(path, []byte("replacement"), 0600))
		data, err := os.ReadFile(resolveShortPathName(path))
		require.NoError(t, err)
		require.Equal(t, "replacement", string(data))
	})
	t.Run("empty", func(t *testing.T) { require.Empty(t, resolveShortPathName("")) })
	t.Run("embedded NUL", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "invalid\x00name")
		require.Equal(t, p, resolveShortPathName(p))
	})
	t.Run("missing", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "absent file.txt")
		require.Equal(t, p, resolveShortPathName(p))
	})
	t.Run("existing", func(t *testing.T) {
		root := t.TempDir()
		p := filepath.Join(root, "owned long filename.txt")
		require.NoError(t, os.WriteFile(p, []byte("unchanged"), 0600))
		got := resolveShortPathName(p)
		before, _ := os.Stat(p)
		after, err := os.Stat(got)
		require.NoError(t, err)
		require.True(t, os.SameFile(before, after))
	})
	t.Run("extended length owned path", func(t *testing.T) {
		canonRoot, err := filepath.EvalSymlinks(t.TempDir())
		require.NoError(t, err)
		subtree := `\\?\` + filepath.Join(canonRoot, "extended-path-contract")
		t.Cleanup(func() { require.NoError(t, os.RemoveAll(subtree)) })
		comp := strings.Repeat("owned-segment-", 6)
		dir := filepath.Join(subtree, comp, comp, comp)
		p := filepath.Join(dir, "owned-marker.txt")
		encoded, err := windows.UTF16FromString(p)
		require.NoError(t, err)
		require.Greater(t, len(encoded)-1, windows.MAX_PATH)
		require.NoError(t, os.MkdirAll(dir, 0700))
		require.NoError(t, os.WriteFile(p, []byte("long path contents unchanged"), 0600))
		initBuf := make([]uint16, windows.MAX_PATH)
		needed, err := windows.GetLongPathName(&encoded[0], &initBuf[0], uint32(len(initBuf)))
		require.NoError(t, err)
		refBuf := make([]uint16, needed+1)
		n, err := windows.GetLongPathName(&encoded[0], &refBuf[0], uint32(len(refBuf)))
		require.NoError(t, err)
		require.Equal(t, windows.UTF16ToString(refBuf[:n]), resolveShortPathName(p))
	})
}

type nativeUNCAdmissionFS struct {
	afero.Fs
	observe func(string, string)
}

func (fs nativeUNCAdmissionFS) Stat(name string) (os.FileInfo, error) {
	fs.observe("Stat", name)
	return fs.Fs.Stat(name)
}
func (fs nativeUNCAdmissionFS) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	fs.observe("Lstat", name)
	return fs.Fs.(afero.Lstater).LstatIfPossible(name)
}
func (fs nativeUNCAdmissionFS) Open(name string) (afero.File, error) {
	fs.observe("Open", name)
	return fs.Fs.Open(name)
}
func (fs nativeUNCAdmissionFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	fs.observe("OpenFile", name)
	return fs.Fs.OpenFile(name, flag, perm)
}

func TestNativeWindowsUNCAdmissionContracts(t *testing.T) {
	root := t.TempDir()
	if vol := filepath.VolumeName(root); len(vol) != 2 || vol[1] != ':' {
		t.Fatalf("requires local drive tempdir, got %q", root)
	}
	localFile := filepath.Join(root, "owned.txt")
	require.NoError(t, os.WriteFile(localFile, []byte("owned local control"), 0600))
	for _, policy := range []struct {
		name    string
		enabled bool
		servers []string
	}{
		{"disabled_even_for_listed_server", false, []string{"coverage-untrusted.invalid"}},
		{"enabled_but_server_unlisted", true, []string{"coverage-trusted.invalid"}},
	} {
		t.Run(policy.name, func(t *testing.T) {
			for _, target := range []struct {
				name, local, remote string
				call                func(*PathValidator, string) (string, error)
			}{
				{"directory", root, `\\coverage-untrusted.invalid\media`, (*PathValidator).ValidateDir},
				{"file", localFile, `\\coverage-untrusted.invalid\media\movie.mp4`, (*PathValidator).ValidateFile},
			} {
				t.Run(target.name, func(t *testing.T) {
					observed := make(map[string][]string)
					observe := func(op, path string) {
						t.Helper()
						observed[op] = append(observed[op], path)
						p := strings.ReplaceAll(path, "/", `\`)
						if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, `\??\`) {
							t.Fatalf("%s reached network/device path before admission: %q", op, path)
						}
					}
					origEval, origShort := evalSymlinksFunc, resolveShortPathNameFunc
					t.Cleanup(func() { evalSymlinksFunc, resolveShortPathNameFunc = origEval, origShort })
					evalSymlinksFunc = func(p string) (string, error) { observe("EvalSymlinks", p); return origEval(p) }
					resolveShortPathNameFunc = func(p string) string { observe("GetLongPathName", p); return origShort(p) }
					fs := nativeUNCAdmissionFS{Fs: afero.NewOsFs(), observe: observe}
					v := NewPathValidatorWithUNC(fs, []string{root}, nil, policy.enabled, policy.servers)
					got, err := target.call(v, target.remote)
					require.Empty(t, got)
					require.ErrorIs(t, err, apperrors.ErrUNCPathBlocked)
					got, err = target.call(v, target.local)
					require.NoError(t, err)
					a, err := fs.Stat(got)
					require.NoError(t, err)
					e, err := fs.Stat(target.local)
					require.NoError(t, err)
					require.True(t, filepath.IsAbs(got) && os.SameFile(e, a))
					for _, op := range []string{"EvalSymlinks", "GetLongPathName", "Stat"} {
						require.NotEmpty(t, observed[op])
					}
				})
			}
		})
	}
}
