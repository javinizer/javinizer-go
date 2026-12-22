//go:build darwin

package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func darwinKernelError(t *testing.T, err error) {
	t.Helper()
	prev := renameNoReplaceKernel
	renameNoReplaceKernel = func(string, string) error { return err }
	t.Cleanup(func() { renameNoReplaceKernel = prev })
}

func stubRenameExclLinkKernel(t *testing.T, err error) {
	t.Helper()
	prev := renameExclLinkKernel
	renameExclLinkKernel = func(string, string) error { return err }
	t.Cleanup(func() { renameExclLinkKernel = prev })
}

func TestDarwinExclusiveRenamePreservesObject(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "dummy"), filepath.Join(dir, "moved")
	writeFileOS(t, src, "dummy source claim bytes", 0o600)
	before := stubOSStat(t, src)
	prev := publishNoReplaceLink
	publishNoReplaceLink = func(string, string) error { t.Fatal("native rename used hard links"); return syscall.EIO }
	t.Cleanup(func() { publishNoReplaceLink = prev })
	proof, _ := verifyProofOf(t, afero.NewOsFs(), src)
	require.NoError(t, MoveFileNoReplaceVerified(afero.NewOsFs(), src, dst, proof))
	after := stubOSStat(t, dst)
	require.True(t, os.SameFile(before, after))
	require.Equal(t, before.Mode(), after.Mode())
	require.Equal(t, "dummy source claim bytes", mustReadOS(t, dst))
	_, err := os.Lstat(src)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestDarwinExclusiveRenameOccupied(t *testing.T) {
	for _, kind := range []string{"file", "directory", "dangling", "late"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
			writeFileOS(t, src, "source", 0o600)
			plant := func() {
				switch kind {
				case "directory":
					require.NoError(t, os.Mkdir(dst, 0o700))
				case "dangling":
					require.NoError(t, os.Symlink("absent", dst))
				default:
					writeFileOS(t, dst, "foreign", 0o600)
				}
			}
			if kind == "late" {
				prev := renameNoReplaceKernel
				renameNoReplaceKernel = func(s, d string) error { plant(); return prev(s, d) }
				t.Cleanup(func() { renameNoReplaceKernel = prev })
			} else {
				plant()
			}
			require.ErrorIs(t, PublishNoReplace(afero.NewOsFs(), src, dst), ErrPublishCollision)
			require.Equal(t, "source", mustReadOS(t, src))
			switch kind {
			case "directory":
				info, err := os.Lstat(dst)
				require.NoError(t, err)
				require.True(t, info.IsDir())
			case "dangling":
				target, err := os.Readlink(dst)
				require.NoError(t, err)
				require.Equal(t, "absent", target)
			default:
				require.Equal(t, "foreign", mustReadOS(t, dst))
			}
		})
	}
}

func TestDarwinExclusiveRenameErrors(t *testing.T) {
	for _, errno := range []error{syscall.EPERM, syscall.EACCES, syscall.EIO, syscall.EXDEV} {
		t.Run(errno.Error(), func(t *testing.T) {
			darwinKernelError(t, errno)
			prev := publishNoReplaceLink
			publishNoReplaceLink = func(string, string) error { t.Fatal("real error fell back"); return nil }
			t.Cleanup(func() { publishNoReplaceLink = prev })
			require.ErrorIs(t, publishNoReplaceOSFS("dummy", "unused"), errno)
		})
	}
}

func TestDarwinExclusiveRenameUnsupported(t *testing.T) {
	for _, errno := range []error{syscall.ENOSYS, syscall.EINVAL, syscall.ENOTSUP, syscall.EOPNOTSUPP} {
		t.Run(errno.Error(), func(t *testing.T) {
			darwinKernelError(t, errno)
			dir := t.TempDir()
			src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
			writeFileOS(t, src, "source", 0o600)
			require.NoError(t, publishNoReplaceOSFS(src, dst))
			require.NoError(t, os.Symlink(dst, src))
			err := publishNoReplaceOSFS(src, filepath.Join(dir, "other"))
			require.ErrorIs(t, err, ErrPublishNoReplaceUnsupported)
			require.False(t, isCrossDeviceError(err))
			target, err := os.Readlink(src)
			require.NoError(t, err)
			require.Equal(t, dst, target)
		})
	}
	t.Run("missing source preserves existing destination", func(t *testing.T) {
		darwinKernelError(t, syscall.EINVAL)
		dir := t.TempDir()
		src, dst := filepath.Join(dir, "missing"), filepath.Join(dir, "existing")
		writeFileOS(t, dst, "foreign destination", 0o600)
		before := stubOSStat(t, dst)
		err := publishNoReplaceOSFS(src, dst)
		require.ErrorIs(t, err, os.ErrNotExist)
		require.NotErrorIs(t, err, syscall.EINVAL)
		require.False(t, isCrossDeviceError(err))
		after := stubOSStat(t, dst)
		require.True(t, os.SameFile(before, after))
		require.Equal(t, before.Mode(), after.Mode())
		require.Equal(t, "foreign destination", mustReadOS(t, dst))
	})
}

func TestDarwinUnsupportedEINVALDoesNotTriggerCopy(t *testing.T) {
	darwinKernelError(t, syscall.EINVAL)
	prev := publishNoReplaceLink
	publishNoReplaceLink = func(string, string) error { return syscall.EPERM }
	t.Cleanup(func() { publishNoReplaceLink = prev })
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	writeFileOS(t, src, "source", 0o600)
	err := publishNoReplaceOSFS(src, filepath.Join(dir, "dst"))
	require.ErrorIs(t, err, syscall.EPERM)
	require.NotErrorIs(t, err, syscall.EINVAL)
	require.False(t, isCrossDeviceError(err))
}

func TestDarwinExclusiveRenameCaseAlias(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "Dummy"), filepath.Join(dir, "dummy")
	writeFileOS(t, src, "source", 0o600)
	before := stubOSStat(t, src)
	alias, err := os.Stat(dst)
	if os.IsNotExist(err) {
		t.Skip("case-sensitive filesystem")
	}
	require.NoError(t, err)
	require.True(t, os.SameFile(before, alias))
	if err = publishNoReplaceOSFS(src, dst); err != nil {
		require.ErrorIs(t, err, ErrPublishCollision)
	}
	require.True(t, os.SameFile(before, stubOSStat(t, src)))
}

func TestDarwinVerifiedSubstitutionAndRestore(t *testing.T) {
	for _, tc := range []struct {
		name      string
		collision bool
	}{{"restore", false}, {"restore collision", true}} {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewOsFs()
			dir := t.TempDir()
			src, dst, foreign := filepath.Join(dir, "src"), filepath.Join(dir, "dst"), filepath.Join(dir, "foreign")
			writeFileOS(t, src, "admitted", 0o600)
			proof, _ := verifyProofOf(t, fs, src)
			writeFileOS(t, foreign, "foreign replacement", 0o600)
			require.NoError(t, os.Rename(foreign, src))
			var claim string
			refusing := VerifiedSourceProof(func(path string, info os.FileInfo) error {
				claim = path
				if tc.collision {
					writeFileOS(t, src, "late source", 0o600)
				}
				return proof(path, info)
			})
			err := MoveFileNoReplaceVerified(fs, src, dst, refusing)
			require.ErrorIs(t, err, ErrTakeAsideForeign)
			if tc.collision {
				require.ErrorIs(t, err, ErrTakeAsideRestoreFailed)
				require.Equal(t, "foreign replacement", mustReadOS(t, claim))
				require.Equal(t, "late source", mustReadOS(t, src))
			} else {
				require.Equal(t, "foreign replacement", mustReadOS(t, src))
				_, err = os.Lstat(claim)
				require.ErrorIs(t, err, os.ErrNotExist)
			}
			_, err = os.Lstat(dst)
			require.ErrorIs(t, err, os.ErrNotExist)
		})
	}
}

func TestVacateLinkObjectOsFsDarwin_KernelResponseClasses(t *testing.T) {
	root := t.TempDir()
	name, terminal, target := filepath.Join(root, "movie.mkv"), filepath.Join(root, "terminal"), filepath.Join(root, "real.mkv")
	writeFileOS(t, target, "x", 0o644)
	require.NoError(t, os.Symlink(target, name))

	t.Run("eexist maps to the publish collision class", func(t *testing.T) {
		stubRenameExclLinkKernel(t, syscall.EEXIST)
		require.ErrorIs(t, vacateLinkObjectOsFs(name, terminal), ErrPublishCollision)
	})
	t.Run("unsupported classes refuse typed, never a follow-capable degrade", func(t *testing.T) {
		for _, errno := range []error{syscall.ENOSYS, syscall.ENOTSUP, syscall.EOPNOTSUPP} {
			stubRenameExclLinkKernel(t, errno)
			require.ErrorIs(t, vacateLinkObjectOsFs(name, terminal), ErrPublishNoReplaceUnsupported)
		}
	})
	t.Run("enoent keeps the not-exist class for the caller's vanished mapping", func(t *testing.T) {
		stubRenameExclLinkKernel(t, syscall.ENOENT)
		assert.True(t, errors.Is(vacateLinkObjectOsFs(name, terminal), os.ErrNotExist))
	})
	t.Run("any other kernel failure wraps", func(t *testing.T) {
		stubRenameExclLinkKernel(t, syscall.EIO)
		err := vacateLinkObjectOsFs(name, terminal)
		require.ErrorIs(t, err, syscall.EIO)
		require.NotErrorIs(t, err, ErrPublishNoReplaceUnsupported)
	})
	got, err := os.Readlink(name)
	require.NoError(t, err)
	assert.Equal(t, target, got)
}
