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

func linkOSFixture(t *testing.T) (afero.Fs, string, string, string) {
	t.Helper()
	fs, root := afero.NewOsFs(), t.TempDir()
	src, dst := filepath.Join(root, "in", "movie.mp4"), filepath.Join(root, "lib", "movie.mp4")
	require.NoError(t, fs.MkdirAll(filepath.Dir(dst), 0o755))
	writeFileOS(t, src, "admitted video bytes", 0o644)
	return fs, root, src, dst
}

func TestLinkFileNoReplaceVerified_MemMatrix(t *testing.T) {
	t.Run("nil proof legacy shape", func(t *testing.T) {
		fs, src, dst := linkFixture(t)
		var got [2]string
		_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(o, n string) error { got = [2]string{o, n}; return nil }, nil)
		require.NoError(t, err)
		assert.Equal(t, [2]string{src, dst}, got)
		exists, _ := afero.Exists(fs, dst)
		assert.False(t, exists)
	})
	for _, tc := range []struct {
		name      string
		setup     func(t *testing.T, b afero.Fs, src, dst string) (afero.Fs, func(string, string) error)
		wantIs    []error
		wantNotIs []error
		wantSub   string
		wantRef   bool
		wantComp  bool
		wantSucc  bool
		wantDst   string
		wantSrc   string
		noCall    bool
	}{
		{name: "collision", setup: func(t *testing.T, b afero.Fs, _, dst string) (afero.Fs, func(string, string) error) {
			require.NoError(t, afero.WriteFile(b, dst, []byte("foreign occupant"), 0o644))
			return b, nil
		}, wantIs: []error{ErrPublishCollision}, wantRef: true, wantDst: "foreign occupant", noCall: true},
		{name: "mkdir", setup: func(_ *testing.T, b afero.Fs, _, _ string) (afero.Fs, func(string, string) error) {
			return &hookLstaterFS{hookFS: hookFS{Fs: b, mkdirAll: func(string, os.FileMode) error { return errors.New("mkdir denied") }}}, nil
		}, wantSub: "verified link: create destination directory", noCall: true},
		{name: "open", setup: func(_ *testing.T, b afero.Fs, _, _ string) (afero.Fs, func(string, string) error) {
			return &hookLstaterFS{hookFS: hookFS{Fs: b, open: func(string) (afero.File, error) { return nil, errors.New("open denied") }}}, nil
		}, wantSub: "verified link: open source", noCall: true},
		{name: "stat", setup: func(_ *testing.T, b afero.Fs, _, _ string) (afero.Fs, func(string, string) error) {
			return &hookLstaterFS{hookFS: hookFS{Fs: b, open: func(n string) (afero.File, error) {
				f, err := b.Open(n)
				if err != nil {
					return nil, err
				}
				return newStatFailFile(f, errors.New("describe denied")), nil
			}}}, nil
		}, wantSub: "verified link: inspect the open source handle", noCall: true},
		{name: "swapped source before link", setup: func(t *testing.T, b afero.Fs, src, _ string) (afero.Fs, func(string, string) error) {
			renameSwap(t, b, src, filepath.Join(filepath.Dir(src), "aside.bin"), []byte("replacement video — different size"))
			return &hookLstaterFS{hookFS: hookFS{Fs: b}}, nil
		}, wantIs: []error{ErrTakeAsideForeign}, wantSrc: "replacement video — different size", noCall: true},
		{name: "link error passthrough", setup: func(_ *testing.T, b afero.Fs, _, _ string) (afero.Fs, func(string, string) error) {
			return b, func(_, _ string) error { return syscall.EXDEV }
		}, wantIs: []error{syscall.EXDEV}},
		{name: "installed vanished", setup: func(_ *testing.T, b afero.Fs, _, _ string) (afero.Fs, func(string, string) error) {
			return b, func(_, _ string) error { return nil }
		}, wantNotIs: []error{ErrTakeAsideForeign}, wantSub: "vanished before its identity proof", wantSrc: "admitted video bytes"},
		{name: "indeterminate reproof", setup: func(t *testing.T, b afero.Fs, src, dst string) (afero.Fs, func(string, string) error) {
			linked := false
			fs := &hookLstaterFS{hookFS: hookFS{Fs: b}, lstat: func(n string) (os.FileInfo, bool, error) {
				if linked && filepath.Clean(n) == filepath.Clean(dst) {
					return nil, false, errors.New("lookup wedged")
				}
				if l, ok := b.(afero.Lstater); ok {
					return l.LstatIfPossible(n)
				}
				info, err := b.Stat(n)
				return info, false, err
			}}
			return fs, func(_, _ string) error { require.NoError(t, faithfulLink(t, b, src, dst)); linked = true; return nil }
		}, wantIs: []error{ErrPublishCompleted}, wantNotIs: []error{ErrTakeAsideForeign}, wantComp: true},
		{name: "post-link swap retained", setup: func(_ *testing.T, b afero.Fs, _, dst string) (afero.Fs, func(string, string) error) {
			return b, func(_, _ string) error {
				return afero.WriteFile(b, dst, []byte("foreign replacement — a different size"), 0o644)
			}
		}, wantIs: []error{ErrTakeAsideForeign, ErrPublishCompleted, ErrPublishSuccessorUnproven}, wantComp: true, wantSucc: true, wantDst: "foreign replacement — a different size", wantSrc: "admitted video bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, src, dst := linkFixture(t)
			proof, _ := verifyProofOf(t, base, src)
			fs, linkFn := tc.setup(t, base, src, dst)
			called := false
			if linkFn == nil {
				linkFn = func(_, _ string) error { called = true; return nil }
			}
			_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, linkFn, proof)
			for _, w := range tc.wantIs {
				require.ErrorIs(t, err, w)
			}
			for _, w := range tc.wantNotIs {
				require.NotErrorIs(t, err, w)
			}
			if tc.wantSub != "" {
				require.ErrorContains(t, err, tc.wantSub)
			}
			assert.Equal(t, tc.wantRef, PublishRefusal(err))
			assert.Equal(t, tc.wantComp, PublishCompleted(err))
			assert.Equal(t, tc.wantSucc, PublishSuccessorUnproven(err))
			if tc.noCall {
				assert.False(t, called)
			}
			if tc.wantDst != "" {
				assert.Equal(t, []byte(tc.wantDst), mustReadBytes(t, base, dst))
			}
			if tc.wantSrc != "" {
				assert.Equal(t, []byte(tc.wantSrc), mustReadBytes(t, base, src))
			}
			assertNoBoundResidue(t, base, filepath.Dir(dst))
		})
	}
}

func TestLinkFileNoReplaceVerified_OsFs(t *testing.T) {
	t.Run("wedged bound unlink keeps rejected install", func(t *testing.T) {
		base, root, src, dst := linkOSFixture(t)
		info := stubOSStat(t, src)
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
		_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, os.Link, proof)
		require.True(t, errors.Is(err, ErrTakeAsideForeign) && errors.Is(err, ErrPublishCompleted) && !errors.Is(err, ErrPublishSuccessorUnproven))
		require.ErrorContains(t, err, "could not be bound-unlinked")
		assert.True(t, os.SameFile(stubOSStat(t, src), stubOSStat(t, dst)) && mustReadOS(t, dst) == "admitted video bytes")
		assertNoBoundResidue(t, base, root)
	})
	t.Run("mid-window swap retained unproven", func(t *testing.T) {
		fs, root, src, dst := linkOSFixture(t)
		aside := filepath.Join(root, "in", "swapped-aside.bin")
		proof, _ := verifyProofOf(t, fs, src)
		swapped := false
		_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(o, n string) error {
			swapped = true
			require.NoError(t, fs.Rename(src, aside))
			require.NoError(t, afero.WriteFile(fs, src, []byte("replacement video — different bytes"), 0o644))
			return os.Link(o, n)
		}, proof)
		require.True(t, swapped && errors.Is(err, ErrTakeAsideForeign) && errors.Is(err, ErrPublishCompleted) && errors.Is(err, ErrPublishSuccessorUnproven))
		assert.True(t, mustReadOS(t, dst) == "replacement video — different bytes" && mustReadOS(t, src) == "replacement video — different bytes" && mustReadOS(t, aside) == "admitted video bytes")
		assertNoBoundResidue(t, fs, root)
	})
	t.Run("rejected native hard link unlinks only admitted object", func(t *testing.T) {
		fs, _, src, dst := linkOSFixture(t)
		f, err := fs.Open(src)
		require.NoError(t, err)
		info, err := f.Stat()
		require.NoError(t, err)
		dev, ino, strong := streamedHandleIdentity(f, info)
		require.NoError(t, f.Close())
		require.True(t, strong)
		admission := VerifiedSourceProofFromBoundInstallIdentity(fs, newBoundInstallIdentity(info, dev, ino, strong))
		proof := func(p string, i os.FileInfo) error {
			if p == dst {
				return errors.New("post-link admission rejected")
			}
			return admission(p, i)
		}
		installed, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, os.Link, proof)
		require.True(t, installed == nil && errors.Is(err, ErrTakeAsideForeign) && !errors.Is(err, ErrPublishCompleted) && !errors.Is(err, ErrPublishSuccessorUnproven))
		_, err = fs.Stat(dst)
		require.ErrorIs(t, err, os.ErrNotExist)
		assert.Equal(t, "admitted video bytes", mustReadOS(t, src))
	})
}
