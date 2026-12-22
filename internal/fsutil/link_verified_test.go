package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func linkFixture(t *testing.T) (afero.Fs, string, string) {
	t.Helper()
	fs, src, dst, _ := verifyFixture(t)
	require.NoError(t, fs.MkdirAll(filepath.Dir(dst), 0o755))
	return fs, src, dst
}

func faithfulLink(t *testing.T, fs afero.Fs, src, dst string) error {
	t.Helper()
	info, err := fs.Stat(src)
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(fs, dst, mustReadBytes(t, fs, src), 0o644))
	return fs.Chtimes(dst, info.ModTime(), info.ModTime())
}

func TestLinkFileNoReplaceVerifiedNilProofKeepsLegacyShape(t *testing.T) {
	fs, src, dst := linkFixture(t)
	var gotOld, gotNew string
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(o, n string) error { gotOld, gotNew = o, n; return nil }, nil)
	require.NoError(t, err)
	assert.Equal(t, [2]string{src, dst}, [2]string{gotOld, gotNew})
	exists, _ := afero.Exists(fs, dst)
	assert.False(t, exists)
}

func TestLinkFileNoReplaceVerifiedDestinationCollision(t *testing.T) {
	fs, src, dst := linkFixture(t)
	require.NoError(t, afero.WriteFile(fs, dst, []byte("foreign occupant"), 0o644))
	proof, _ := verifyProofOf(t, fs, src)
	called := false
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(_, _ string) error { called = true; return nil }, proof)
	require.ErrorIs(t, err, ErrPublishCollision)
	assert.True(t, PublishRefusal(err))
	assert.False(t, called)
	assert.Equal(t, []byte("foreign occupant"), mustReadBytes(t, fs, dst))
}

func TestLinkFileNoReplaceVerified_PrePublishFaults(t *testing.T) {
	for _, tc := range []struct {
		name    string
		wrap    func(afero.Fs) afero.Fs
		wantSub string
	}{
		{"mkdir", func(b afero.Fs) afero.Fs {
			return &hookLstaterFS{hookFS: hookFS{Fs: b, mkdirAll: func(string, os.FileMode) error { return errors.New("mkdir denied") }}}
		}, "verified link: create destination directory"},
		{"open", func(b afero.Fs) afero.Fs {
			return &hookLstaterFS{hookFS: hookFS{Fs: b, open: func(string) (afero.File, error) { return nil, errors.New("open denied") }}}
		}, "verified link: open source"},
		{"stat", func(b afero.Fs) afero.Fs {
			return &hookLstaterFS{hookFS: hookFS{Fs: b, open: func(n string) (afero.File, error) {
				f, err := b.Open(n)
				if err != nil {
					return nil, err
				}
				return newStatFailFile(f, errors.New("describe denied")), nil
			}}}
		}, "verified link: inspect the open source handle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, src, dst := linkFixture(t)
			proof, _ := verifyProofOf(t, base, src)
			called := false
			_, err := LinkFileNoReplaceVerifiedInstall(tc.wrap(base), src, dst, func(_, _ string) error { called = true; return nil }, proof)
			require.ErrorContains(t, err, tc.wantSub)
			assert.False(t, called)
		})
	}
}

func TestLinkFileNoReplaceVerifiedRefusesSwappedSourceBeforeLink(t *testing.T) {
	base, src, dst := linkFixture(t)
	proof, _ := verifyProofOf(t, base, src)
	renameSwap(t, base, src, filepath.Join(filepath.Dir(src), "aside.bin"), []byte("replacement video — different size"))
	called := false
	_, err := LinkFileNoReplaceVerifiedInstall(&hookLstaterFS{hookFS: hookFS{Fs: base}}, src, dst, func(_, _ string) error { called = true; return nil }, proof)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	assert.False(t, PublishRefusal(err))
	assert.False(t, PublishCompleted(err))
	assert.False(t, called)
	exists, _ := afero.Exists(base, dst)
	assert.False(t, exists)
	assert.Equal(t, []byte("replacement video — different size"), mustReadBytes(t, base, src))
}

func TestLinkFileNoReplaceVerifiedLinkErrorPassthrough(t *testing.T) {
	fs, src, dst := linkFixture(t)
	proof, _ := verifyProofOf(t, fs, src)
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(_, _ string) error { return syscall.EXDEV }, proof)
	require.ErrorIs(t, err, syscall.EXDEV)
	assert.False(t, PublishRefusal(err) || PublishCompleted(err))
}

func TestLinkFileNoReplaceVerifiedInstalledEntryVanished(t *testing.T) {
	fs, src, dst := linkFixture(t)
	proof, _ := verifyProofOf(t, fs, src)
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(_, _ string) error { return nil }, proof)
	require.ErrorContains(t, err, "vanished before its identity proof")
	assert.False(t, PublishCompleted(err))
	assert.False(t, errors.Is(err, ErrTakeAsideForeign))
	assert.False(t, PublishSuccessorUnproven(err))
	assert.Equal(t, []byte("admitted video bytes"), mustReadBytes(t, fs, src))
}

func TestLinkFileNoReplaceVerifiedIndeterminateReproofKeepsCompleted(t *testing.T) {
	base, src, dst := linkFixture(t)
	proof, _ := verifyProofOf(t, base, src)
	linked := false
	fs := &hookLstaterFS{hookFS: hookFS{Fs: base}, lstat: func(n string) (os.FileInfo, bool, error) {
		if linked && filepath.Clean(n) == filepath.Clean(dst) {
			return nil, false, errors.New("lookup wedged")
		}
		if l, ok := base.(afero.Lstater); ok {
			return l.LstatIfPossible(n)
		}
		info, err := base.Stat(n)
		return info, false, err
	}}
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(_, _ string) error {
		require.NoError(t, faithfulLink(t, base, src, dst))
		linked = true
		return nil
	}, proof)
	require.ErrorIs(t, err, ErrPublishCompleted)
	assert.False(t, errors.Is(err, ErrTakeAsideForeign))
	assert.False(t, PublishSuccessorUnproven(err))
	exists, _ := afero.Exists(base, dst)
	assert.True(t, exists)
}

func TestLinkFileNoReplaceVerifiedPostLinkSwapRetainedUnproven(t *testing.T) {
	fs, src, dst := linkFixture(t)
	proof, _ := verifyProofOf(t, fs, src)
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(_, _ string) error {
		return afero.WriteFile(fs, dst, []byte("foreign replacement — a different size"), 0o644)
	}, proof)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.ErrorIs(t, err, ErrPublishSuccessorUnproven)
	assert.Equal(t, []byte("foreign replacement — a different size"), mustReadBytes(t, fs, dst))
	assert.Equal(t, []byte("admitted video bytes"), mustReadBytes(t, fs, src))
	assertNoBoundResidue(t, fs, filepath.Dir(dst))
}

func TestLinkFileNoReplaceVerifiedWedgedBoundUnlinkKeepsRejectedInstall(t *testing.T) {
	base, root := afero.NewOsFs(), t.TempDir()
	src, dst := filepath.Join(root, "in", "movie.mp4"), filepath.Join(root, "lib", "movie.mp4")
	require.NoError(t, base.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, base.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, afero.WriteFile(base, src, []byte("admitted video bytes"), 0o644))
	info, err := base.Stat(src)
	require.NoError(t, err)
	if _, _, strong := BoundObjectIdentity(base, src, info); !strong {
		t.Skip("no kernel identity")
	}
	admission, _ := verifyProofOf(t, base, src)
	proof := func(p string, i os.FileInfo) error {
		if p == dst {
			return errors.New("post-link admission rejected")
		}
		return admission(p, i)
	}
	fs := &hookLstaterFS{hookFS: hookFS{Fs: base, openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
		if flag&os.O_EXCL != 0 && strings.Contains(n, ".vac.") {
			return nil, errors.New("terminal claim denied")
		}
		return base.OpenFile(n, flag, perm)
	}}}
	_, err = LinkFileNoReplaceVerifiedInstall(fs, src, dst, os.Link, proof)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.NotErrorIs(t, err, ErrPublishSuccessorUnproven)
	require.ErrorContains(t, err, "could not be bound-unlinked")
	assert.True(t, os.SameFile(stubOSStat(t, src), stubOSStat(t, dst)))
	assert.Equal(t, []byte("admitted video bytes"), mustReadBytes(t, base, dst))
	assertNoBoundResidue(t, base, root)
}

func TestLinkFileNoReplaceVerifiedOsFsMidWindowSwapRetainedUnproven(t *testing.T) {
	fs, root := afero.NewOsFs(), t.TempDir()
	src, dst, aside := filepath.Join(root, "in", "movie.mp4"), filepath.Join(root, "lib", "movie.mp4"), filepath.Join(root, "in", "swapped-aside.bin")
	require.NoError(t, fs.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, fs.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, afero.WriteFile(fs, src, []byte("admitted video bytes"), 0o644))
	proof, _ := verifyProofOf(t, fs, src)
	swapped := false
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(o, n string) error {
		swapped = true
		require.NoError(t, fs.Rename(src, aside))
		require.NoError(t, afero.WriteFile(fs, src, []byte("replacement video — different bytes"), 0o644))
		return os.Link(o, n)
	}, proof)
	require.True(t, swapped)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.ErrorIs(t, err, ErrPublishSuccessorUnproven)
	assert.Equal(t, "replacement video — different bytes", mustReadOS(t, dst))
	assert.Equal(t, "replacement video — different bytes", mustReadOS(t, src))
	assert.Equal(t, "admitted video bytes", mustReadOS(t, aside))
	assertNoBoundResidue(t, fs, root)
}

func TestRejectedNativeHardLinkUnlinksOnlyAdmittedObject(t *testing.T) {
	fs, root := afero.NewOsFs(), t.TempDir()
	src, dst := filepath.Join(root, "source.mp4"), filepath.Join(root, "installed.mp4")
	require.NoError(t, afero.WriteFile(fs, src, []byte("owned bytes"), 0o600))
	f, err := fs.Open(src)
	require.NoError(t, err)
	info, err := f.Stat()
	require.NoError(t, err)
	dev, ino, strong := streamedHandleIdentity(f, info)
	require.True(t, strong)
	require.NoError(t, f.Close())
	admission := VerifiedSourceProofFromBoundInstallIdentity(fs, newBoundInstallIdentity(info, dev, ino, strong))
	proof := func(p string, i os.FileInfo) error {
		if p == dst {
			return errors.New("post-link admission rejected")
		}
		return admission(p, i)
	}
	installed, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, os.Link, proof)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	require.NotErrorIs(t, err, ErrPublishCompleted)
	require.NotErrorIs(t, err, ErrPublishSuccessorUnproven)
	assert.Nil(t, installed)
	_, err = fs.Stat(dst)
	require.ErrorIs(t, err, os.ErrNotExist)
	assert.Equal(t, []byte("owned bytes"), mustReadBytes(t, fs, src))
}
