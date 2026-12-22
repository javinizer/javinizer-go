package fsutil

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func verifyProofOf(t *testing.T, fs afero.Fs, path string) (VerifiedSourceProof, os.FileInfo) {
	t.Helper()
	admitted, err := asideLstat(fs, path)
	require.NoError(t, err)
	admSize, admMod := admitted.Size(), admitted.ModTime()
	admDev, admIno, admStrong := BoundObjectIdentity(fs, path, admitted)
	return func(probed string, info os.FileInfo) error {
		if admStrong {
			dev, ino, strong := BoundObjectIdentity(fs, probed, info)
			if info == nil || !info.Mode().IsRegular() || !strong || dev != admDev || ino != admIno ||
				info.Size() != admSize || !info.ModTime().Equal(admMod) {
				return fmt.Errorf("%s no longer names the admitted object", path)
			}
			return nil
		}
		if info == nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() ||
			info.Size() != admSize || !info.ModTime().Equal(admMod) {
			return fmt.Errorf("%s no longer names the admitted object", path)
		}
		return nil
	}, admitted
}

func renameSwap(t *testing.T, fs afero.Fs, path, aside string, data []byte) string {
	t.Helper()
	require.NoError(t, afero.WriteFile(fs, aside, data, 0o644))
	require.NoError(t, fs.Remove(path))
	require.NoError(t, fs.Rename(aside, path))
	return aside
}

func assertNoBoundResidue(t *testing.T, fs afero.Fs, dir string) {
	t.Helper()
	_ = afero.Walk(fs, dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			assert.NotContains(t, info.Name(), ".vac.", "bound-take residue: %s", p)
			assert.NotContains(t, info.Name(), ".nrstg", "copy staging residue: %s", p)
		}
		return nil
	})
}

func verifyFixture(t *testing.T) (afero.Fs, string, string, string) {
	t.Helper()
	fs := afero.NewMemMapFs()
	src, dst := filepath.FromSlash("/in/movie.mp4"), filepath.FromSlash("/lib/movie/movie.mp4")
	require.NoError(t, fs.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, afero.WriteFile(fs, src, []byte("admitted video bytes"), 0o644))
	return fs, src, dst, "admitted video bytes"
}

func newLstatIndeterminateOnDestCreateFs(base afero.Fs, victim string) *hookLstaterFS {
	return &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		lstat: func(name string) (os.FileInfo, bool, error) {
			if name == victim {
				if _, err := base.Stat(name); err == nil {
					return nil, false, errors.New("simulated indeterminate lstat")
				}
			}
			return base.(afero.Lstater).LstatIfPossible(name)
		},
	}
}

func newProbeWindowFs(base afero.Fs, dst string, wedge func(afero.Fs)) (*hookLstaterFS, *bool) {
	var once sync.Once
	var fired bool
	return &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		lstat: func(name string) (os.FileInfo, bool, error) {
			info, did, err := base.(afero.Lstater).LstatIfPossible(name)
			if filepath.Clean(name) == filepath.Clean(dst) {
				once.Do(func() { fired = true; wedge(base) })
			}
			return info, did, err
		},
	}, &fired
}

func TestMoveFileFs_MkdirAllFails(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/src.txt", []byte("data"), 0o644))
	_, err := MoveFileFsDestReplaced(afero.NewReadOnlyFs(fs), "/src.txt", "/nested/dir/dst.txt")
	assert.Error(t, err)
}

func TestMoveFileFs_SourceNotFoundMemMap(t *testing.T) {
	_, err := MoveFileFsDestReplaced(afero.NewMemMapFs(), "/no-such-file.txt", "/dst.txt")
	assert.Error(t, err)
}

func TestAferoRemoveAll_SingleFile(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/file.txt", []byte("hello"), 0o644))
	require.NoError(t, AferoRemoveAll(fs, "/file.txt"))
	_, err := fs.Stat("/file.txt")
	assert.True(t, os.IsNotExist(err))
}

func TestCanonicalizePath_EmptyString(t *testing.T) {
	result, err := CanonicalizePath("")
	require.NoError(t, err)
	assert.NotEmpty(t, result)
}

func TestDestReplaced_ProbeAdjacencyWindow(t *testing.T) {
	t.Run("move leg: occupant planted after the probe is displaced with no crumb", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/in/src.txt", []byte("winner-bytes"), 0o644))
		fs, fired := newProbeWindowFs(base, "/out/dst.txt", func(u afero.Fs) {
			require.NoError(t, u.MkdirAll("/out", 0o755))
			require.NoError(t, afero.WriteFile(u, "/out/dst.txt", []byte("planted-foreign-bytes"), 0o644))
		})
		replaced, err := MoveFileFsDestReplaced(fs, "/in/src.txt", "/out/dst.txt")
		require.NoError(t, err)
		require.True(t, *fired)
		assert.False(t, replaced)
		assert.Equal(t, []byte("winner-bytes"), mustReadBytes(t, base, "/out/dst.txt"))
		exists, err := afero.Exists(base, "/in/src.txt")
		require.NoError(t, err)
		assert.False(t, exists)
	})
	t.Run("rename verb: same window, same residual shapes", func(t *testing.T) {
		t.Run("plant", func(t *testing.T) {
			base := afero.NewMemMapFs()
			require.NoError(t, afero.WriteFile(base, "/src.txt", []byte("winner-bytes"), 0o644))
			fs, fired := newProbeWindowFs(base, "/dst.txt", func(u afero.Fs) {
				require.NoError(t, afero.WriteFile(u, "/dst.txt", []byte("planted-foreign-bytes"), 0o644))
			})
			replaced, err := RenameDestReplaced(fs, "/src.txt", "/dst.txt")
			require.NoError(t, err)
			require.True(t, *fired)
			assert.False(t, replaced)
			assert.Equal(t, []byte("winner-bytes"), mustReadBytes(t, base, "/dst.txt"))
		})
		t.Run("vacate", func(t *testing.T) {
			base := afero.NewMemMapFs()
			require.NoError(t, afero.WriteFile(base, "/src.txt", []byte("winner-bytes"), 0o644))
			require.NoError(t, afero.WriteFile(base, "/dst.txt", []byte("resident-bytes"), 0o644))
			fs, fired := newProbeWindowFs(base, "/dst.txt", func(u afero.Fs) { require.NoError(t, u.Remove("/dst.txt")) })
			replaced, err := RenameDestReplaced(fs, "/src.txt", "/dst.txt")
			require.NoError(t, err)
			require.True(t, *fired)
			assert.True(t, replaced)
			assert.Equal(t, []byte("winner-bytes"), mustReadBytes(t, base, "/dst.txt"))
		})
	})
	t.Run("cross-device leg: plant between the closure probe and the publish lands silently too", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/in/src.txt", []byte("winner-bytes"), 0o644))
		var exdev, fired bool
		var once sync.Once
		fs := &hookFS{Fs: base, rename: func(o, n string) error {
			if filepath.Clean(o) == filepath.Clean("/in/src.txt") && filepath.Clean(n) == filepath.Clean("/out/dst.txt") && !exdev {
				exdev = true
				return &os.LinkError{Op: "rename", Old: o, New: n, Err: syscall.EXDEV}
			}
			if filepath.Clean(n) == filepath.Clean("/out/dst.txt") {
				once.Do(func() {
					fired = true
					require.NoError(t, afero.WriteFile(base, "/out/dst.txt", []byte("planted-foreign-bytes"), 0o644))
				})
			}
			return base.Rename(o, n)
		}}
		replaced, err := MoveFileFsDestReplaced(fs, "/in/src.txt", "/out/dst.txt")
		require.NoError(t, err)
		require.True(t, exdev && fired)
		assert.False(t, replaced)
		assert.Equal(t, []byte("winner-bytes"), mustReadBytes(t, base, "/out/dst.txt"))
		exists, err := afero.Exists(base, "/in/src.txt")
		require.NoError(t, err)
		assert.False(t, exists)
	})
}

func TestMoveFileFsDestReplaced_EXDEVCleanupFailure_KeepsDisplacementEvidence(t *testing.T) {
	t.Run("vacant destination: same error, no displacement evidence", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/in/src.txt", []byte("winner-bytes"), 0o644))
		removeFailed := false
		fs := &hookFS{
			Fs: base,
			rename: func(o, n string) error {
				if filepath.Clean(o) == filepath.Clean("/in/src.txt") && filepath.Clean(n) == filepath.Clean("/out/dst.txt") {
					return &os.LinkError{Op: "rename", Old: o, New: n, Err: syscall.EXDEV}
				}
				return base.Rename(o, n)
			},
			remove: func(n string) error {
				if filepath.Clean(n) == filepath.Clean("/in/src.txt") && !removeFailed {
					removeFailed = true
					return &os.PathError{Op: "remove", Path: n, Err: syscall.EPERM}
				}
				return base.Remove(n)
			},
		}
		replaced, err := MoveFileFsDestReplaced(fs, "/in/src.txt", "/out/dst.txt")
		require.ErrorIs(t, err, ErrPublishCompleted)
		assert.False(t, replaced)
		assert.Equal(t, []byte("winner-bytes"), mustReadBytes(t, base, "/out/dst.txt"))
		assert.Equal(t, []byte("winner-bytes"), mustReadBytes(t, base, "/in/src.txt"))
	})
}

func TestCopyFileFsDestReplaced(t *testing.T) {
	t.Run("lexical self stays a no-op with no replacement", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(fs, "/src.txt", []byte("self"), 0o644))
		replaced, err := CopyFileFsDestReplaced(fs, "/src.txt", "/./src.txt")
		require.NoError(t, err)
		assert.False(t, replaced)
	})
	t.Run("directory creation failures surface with no signal", func(t *testing.T) {
		replaced, err := CopyFileFsDestReplaced(afero.NewReadOnlyFs(afero.NewMemMapFs()), "/src.txt", "/nested/dir/dst.txt")
		require.Error(t, err)
		assert.False(t, replaced)
	})
	t.Run("same-inode alias occupant is not a foreign replacement", func(t *testing.T) {
		if testing.Short() {
			t.Skip("os-level hardlink fixture")
		}
		dir := t.TempDir()
		src, dst := filepath.Join(dir, "src.txt"), filepath.Join(dir, "dst.txt")
		writeFileOS(t, src, "shared-bytes", 0o644)
		require.NoError(t, os.Link(src, dst))
		replaced, err := CopyFileFsDestReplaced(afero.NewOsFs(), src, dst)
		require.NoError(t, err)
		assert.False(t, replaced)
		assert.Equal(t, "shared-bytes", mustReadOS(t, dst))
		assert.False(t, os.SameFile(stubOSStat(t, src), stubOSStat(t, dst)))
	})
}

func TestCopyFileFs_SourceNotFound(t *testing.T) {
	assert.Error(t, CopyFileFs(afero.NewMemMapFs(), "/nonexistent.txt", "/dest.txt"))
}

func TestMoveFileFs_SamePath(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/source.txt", []byte("same"), 0o644))
	_, err := MoveFileFsDestReplaced(fs, "/source.txt", "/source.txt")
	assert.NoError(t, err)
}

func TestCopyFileFs_MidCopyFailureLeavesNoPartialDst(t *testing.T) {
	mem := afero.NewMemMapFs()
	src, dst := "/src.txt", "/nested/dir/dst.txt"
	require.NoError(t, afero.WriteFile(mem, src, bytes.Repeat([]byte("abcdefgh"), 128), 0o644))
	fs := &hookFS{Fs: mem, open: func(n string) (afero.File, error) {
		f, err := mem.Open(n)
		if err != nil || n != src {
			return f, err
		}
		var consumed int64
		return &hookFile{File: f, read: func(p []byte) (int, error) {
			if consumed >= 16 {
				return 0, errors.New("simulated mid-copy read failure")
			}
			if rem := 16 - consumed; int64(len(p)) > rem {
				p = p[:rem]
			}
			n, rerr := f.Read(p)
			consumed += int64(n)
			if consumed >= 16 {
				return n, errors.New("simulated mid-copy read failure")
			}
			return n, rerr
		}}, nil
	}}
	require.ErrorContains(t, CopyFileFs(fs, src, dst), "failed to copy data")
	exists, err := afero.Exists(mem, dst)
	require.NoError(t, err)
	assert.False(t, exists)
	entries, err := afero.ReadDir(mem, filepath.Dir(dst))
	require.NoError(t, err)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".tmp")
	}
}

func TestCoverMoveNoReplaceVerifiedInstall_IndeterminateInstalledLookup(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/in/a.mp4", []byte("data"), 0o644))
	require.NoError(t, fs.MkdirAll("/out", 0o755))
	_, err := CopyFileNoReplaceVerifiedInstall(newLstatIndeterminateOnDestCreateFs(fs, "/out/x.mp4"), "/in/a.mp4", "/out/x.mp4", admitAll)
	require.ErrorIs(t, err, ErrPublishCompleted)
	assert.Contains(t, err.Error(), "indeterminate")
}

func seedSrc(t *testing.T, fs afero.Fs) {
	t.Helper()
	require.NoError(t, afero.WriteFile(fs, "/in/a.mp4", []byte("data"), 0o644))
}

func TestCoverMoveNoReplace_MkdirAllFailure(t *testing.T) {
	fs := afero.NewMemMapFs()
	seedSrc(t, fs)
	wrap := &hookFS{Fs: fs, mkdirAll: func(p string, m os.FileMode) error {
		if filepath.ToSlash(filepath.Clean(p)) == "/out" {
			return errors.New("simulated mkdir failure")
		}
		return fs.MkdirAll(p, m)
	}}
	require.ErrorContains(t, MoveFileNoReplace(wrap, "/in/a.mp4", "/out/a.mp4"), "create destination directory")
}

func TestCoverCopyNoReplace_MkdirAllFailure(t *testing.T) {
	fs := afero.NewMemMapFs()
	seedSrc(t, fs)
	wrap := &hookFS{Fs: fs, mkdirAll: func(p string, m os.FileMode) error {
		if filepath.ToSlash(filepath.Clean(p)) == "/out" {
			return errors.New("simulated mkdir failure")
		}
		return fs.MkdirAll(p, m)
	}}
	require.ErrorContains(t, CopyFileNoReplace(wrap, "/in/a.mp4", "/out/a.mp4"), "create destination directory")
}

func TestCoverCopyNoReplace_OpenSourceFailure(t *testing.T) {
	fs := afero.NewMemMapFs()
	seedSrc(t, fs)
	wrap := &hookFS{Fs: fs, open: func(n string) (afero.File, error) {
		if filepath.ToSlash(filepath.Clean(n)) == "/in/a.mp4" {
			return nil, errors.New("simulated open failure")
		}
		return fs.Open(n)
	}}
	require.ErrorContains(t, CopyFileNoReplace(wrap, "/in/a.mp4", "/out/a.mp4"), "open source")
}

func TestCoverCopyNoReplace_PublishFailureDiscardsStaging(t *testing.T) {
	fs := afero.NewMemMapFs()
	seedSrc(t, fs)
	for _, tc := range []struct {
		path string
		err  error
		keep bool
	}{
		{"/out/a.mp4.nrstg.0", errors.New("discarded"), false},
		{"/out/a.mp4.nrstg.1", fmt.Errorf("verify failed: %w", ErrPublishStagedVerify), true},
		{"/out/a.mp4.nrstg.2", fmt.Errorf("published then failed: %w", ErrPublishCompleted), true},
	} {
		require.NoError(t, afero.WriteFile(fs, tc.path, []byte("staged"), 0o644))
		info, err := fs.Stat(tc.path)
		require.NoError(t, err)
		discardStagedAfterFailedPublish(fs, tc.path, info, tc.err)
		_, err = fs.Stat(tc.path)
		if tc.keep {
			assert.NoError(t, err)
		} else {
			assert.True(t, os.IsNotExist(err))
		}
	}
}

func TestCoverMoveNoReplace_EXDEVReProbeFailure(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a.mp4"), filepath.Join(dir, "sub", "a.mp4")
	writeFileOS(t, src, "x", 0o644)
	if !forceNoReplaceEXDEV(t, 1) || !hookNoReplacePlantSeamsFirstCall(t, func() { _ = os.Remove(src) }) {
		t.Skip("no publish seams")
	}
	require.ErrorContains(t, MoveFileNoReplace(afero.NewOsFs(), src, dst), "re-probe source")
}

func TestCoverMoveNoReplace_EXDEVCopyPublishRefusal(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a.mp4"), filepath.Join(dir, "sub", "a.mp4")
	writeFileOS(t, src, "x", 0o644)
	if !forceNoReplaceEXDEV(t, 1) || !hookNoReplacePlantSeamsLater(t, 2, func() {
		if _, err := os.Stat(dst); os.IsNotExist(err) {
			writeFileOS(t, dst, "foreign", 0o644)
		}
	}) {
		t.Skip("no publish seams")
	}
	require.ErrorIs(t, MoveFileNoReplace(afero.NewOsFs(), src, dst), ErrPublishCollision)
	assert.Equal(t, "foreign", mustReadOS(t, dst))
	assert.Equal(t, "x", mustReadOS(t, src))
}

func TestDiscardBound_PlantSubstitutePreserved(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/out", 0o777))
	staged := "/out/a.mp4.nrstg.9"
	require.NoError(t, afero.WriteFile(fs, staged, []byte("staged-content"), 0o644))
	info, err := fs.Stat(staged)
	require.NoError(t, err)
	require.NoError(t, fs.Remove(staged))
	require.NoError(t, afero.WriteFile(fs, staged, []byte("foreign"), 0o644))
	discardStagedAfterFailedPublish(fs, staged, info, errors.New("publish failed"))
	assert.Equal(t, []byte("foreign"), mustReadBytes(t, fs, staged))
}

func TestMoveFileNoReplace_SameInodeNoOp(t *testing.T) {
	dir := t.TempDir()
	src, alias := filepath.Join(dir, "a.mp4"), filepath.Join(dir, "alias.mp4")
	writeFileOS(t, src, "content", 0o644)
	require.NoError(t, os.Link(src, alias))
	require.NoError(t, MoveFileNoReplace(afero.NewOsFs(), src, alias))
	assert.Equal(t, "content", mustReadOS(t, src))
	assert.Equal(t, "content", mustReadOS(t, alias))
	names, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, names, 2)
}

func TestMoveFileNoReplace_ForeignPlantInWindow(t *testing.T) {
	dir := t.TempDir()
	inPath, outPath := filepath.Join(dir, "in.mp4"), filepath.Join(dir, "out.mp4")
	writeFileOS(t, inPath, "ours", 0o644)
	if !hookNoReplacePlantSeams(t, func() {
		if _, err := os.Stat(outPath); os.IsNotExist(err) {
			_ = os.WriteFile(outPath, []byte("foreign"), 0o644)
		}
	}) {
		t.Skip("no publish seams")
	}
	require.ErrorIs(t, MoveFileNoReplace(afero.NewOsFs(), inPath, outPath), ErrPublishCollision)
	assert.Equal(t, "foreign", mustReadOS(t, outPath))
	assert.Equal(t, "ours", mustReadOS(t, inPath))
}

func TestMoveFileNoReplace_EXDEVLeg(t *testing.T) {
	if !forceNoReplaceEXDEV(t, 1) {
		t.Skip("no publish seams")
	}
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a.mp4"), filepath.Join(dir, "sub", "a.mp4")
	writeFileOS(t, src, "move me", 0o644)
	require.NoError(t, MoveFileNoReplace(afero.NewOsFs(), src, dst))
	assert.Equal(t, "move me", mustReadOS(t, dst))
	_, err := os.Stat(src)
	assert.True(t, os.IsNotExist(err))
	entries, err := os.ReadDir(filepath.Dir(dst))
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

func TestMoveFileNoReplace_EXDEV_SourceSwapRefusesCleanup(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a.mp4"), filepath.Join(dir, "sub", "a.mp4")
	writeFileOS(t, src, "original", 0o644)
	if !forceNoReplaceEXDEV(t, 1) || !swapFileAfterNPublishCalls(t, 2, src, []byte("foreign swap")) {
		t.Skip("no publish seams")
	}
	err := MoveFileNoReplace(afero.NewOsFs(), src, dst)
	require.ErrorContains(t, err, "source cleanup refused")
	assert.True(t, PublishCompleted(err))
	assert.Equal(t, "original", mustReadOS(t, dst))
	assert.Equal(t, "foreign swap", mustReadOS(t, src))
}

func TestPublishNoReplaceW15_OsFsOccupiedDestinationCollides(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	staged, dst := filepath.Join(dir, "staged.tmp"), filepath.Join(dir, "poster.jpg")
	require.NoError(t, afero.WriteFile(fs, staged, []byte("staged"), 0o644))
	require.NoError(t, afero.WriteFile(fs, dst, []byte("racer-bytes"), 0o644))
	require.ErrorIs(t, PublishNoReplace(fs, staged, dst), ErrPublishCollision)
	require.Equal(t, []byte("racer-bytes"), mustReadBytes(t, fs, dst))
	require.Equal(t, []byte("staged"), mustReadBytes(t, fs, staged))
}

func TestPublishNoReplaceW15_OsFsMissingSourceIsNotACollision(t *testing.T) {
	dir := t.TempDir()
	err := PublishNoReplace(afero.NewOsFs(), filepath.Join(dir, "never-staged.tmp"), filepath.Join(dir, "poster.jpg"))
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrPublishCollision)
}

func TestMoveFileNoReplaceVerifiedSelfNoOp(t *testing.T) {
	fs, src, _, body := verifyFixture(t)
	proof, _ := verifyProofOf(t, fs, src)
	require.NoError(t, MoveFileNoReplaceVerified(fs, src, src, proof))
	require.NoError(t, CopyFileNoReplaceVerified(fs, src, src, proof))
	assert.Equal(t, []byte(body), mustReadBytes(t, fs, src))
}

func moveVerifiedClaimLstatHook(base afero.Fs, failAt int, failWith error) func(string) (os.FileInfo, bool, error) {
	calls := 0
	return func(name string) (os.FileInfo, bool, error) {
		if strings.Contains(name, ".vac.") {
			calls++
			if calls == failAt {
				return nil, false, failWith
			}
		}
		if l, ok := base.(afero.Lstater); ok {
			return l.LstatIfPossible(name)
		}
		info, err := base.Stat(name)
		return info, false, err
	}
}

func assertClaimResidue(t *testing.T, fs afero.Fs, root, wantBody string) {
	t.Helper()
	claims := 0
	_ = afero.Walk(fs, root, func(path string, info os.FileInfo, werr error) error {
		if werr == nil && !info.IsDir() && strings.Contains(info.Name(), ".vac.") {
			claims++
			assert.Equal(t, []byte(wantBody), mustReadBytes(t, fs, path))
		}
		return nil
	})
	assert.Equal(t, 1, claims)
}

func assertVerifiedTakeCompletedClassStripped(t *testing.T) {
	t.Helper()
	fs := afero.NewOsFs()
	root := t.TempDir()
	src, dst := filepath.Join(root, "in", "movie.mp4"), filepath.Join(root, "lib", "movie.mp4")
	require.NoError(t, fs.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, afero.WriteFile(fs, src, []byte("admitted video bytes"), 0o644))
	proof, _ := verifyProofOf(t, fs, src)
	err := MoveFileNoReplaceVerified(fs, src, dst, proof)
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrPublishCompleted)
	assert.NotErrorIs(t, err, ErrTakeAsideForeign)
	assert.Equal(t, []byte("admitted video bytes"), mustReadBytes(t, fs, src))
	exists, _ := afero.Exists(fs, dst)
	assert.False(t, exists)
	assertClaimResidue(t, fs, root, "admitted video bytes")
}

func newExdevHookFS(base afero.Fs, dst string) *hookFS {
	return &hookFS{Fs: base, rename: func(oldname, newname string) error {
		if filepath.Clean(newname) == filepath.Clean(dst) && strings.Contains(oldname, ".vac.") {
			return fmt.Errorf("simulated cross-device link: %w", syscall.EXDEV)
		}
		return base.Rename(oldname, newname)
	}}
}

func TestMoveFileNoReplaceVerified_PostTakeAndSwap(t *testing.T) {
	t.Run("lstat_vanished", func(t *testing.T) {
		base, src, dst, body := verifyFixture(t)
		fs := &hookLstaterFS{hookFS: hookFS{Fs: base}, lstat: moveVerifiedClaimLstatHook(base, 4, os.ErrNotExist)}
		proof, _ := verifyProofOf(t, base, src)
		require.ErrorIs(t, MoveFileNoReplaceVerified(fs, src, dst, proof), ErrTakeAsideVanished)
		_, err := base.Stat(src)
		assert.True(t, os.IsNotExist(err))
		assertClaimResidue(t, base, "/", body)
	})
	t.Run("lstat_indeterminate", func(t *testing.T) {
		base, src, dst, body := verifyFixture(t)
		fs := &hookLstaterFS{hookFS: hookFS{Fs: base}, lstat: moveVerifiedClaimLstatHook(base, 4, errors.New("claim lookup I/O"))}
		proof, _ := verifyProofOf(t, base, src)
		require.ErrorContains(t, MoveFileNoReplaceVerified(fs, src, dst, proof), "inspect the taken claim")
		assert.Equal(t, []byte(body), mustReadBytes(t, base, src))
		assertNoBoundResidue(t, base, "/")
	})
	t.Run("foreign_swap_move", func(t *testing.T) {
		base, src, dst, _ := verifyFixture(t)
		proof, admitted := verifyProofOf(t, base, src)
		const repl = "foreign replacement — different length"
		renameSwap(t, base, src, filepath.FromSlash("/in/replacement.mp4"), []byte(repl))
		err := MoveFileNoReplaceVerified(base, src, dst, proof)
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		assert.False(t, PublishRefusal(err))
		assert.Equal(t, []byte(repl), mustReadBytes(t, base, src))
		exists, _ := afero.Exists(base, dst)
		assert.False(t, exists)
		assertNoBoundResidue(t, base, "/")
		info, _ := asideLstat(base, src)
		assert.False(t, asideSameObject(info, admitted))
	})
	t.Run("foreign_swap_copy", func(t *testing.T) {
		base, src, dst, _ := verifyFixture(t)
		proof, _ := verifyProofOf(t, base, src)
		const repl = "foreign replacement — different length"
		renameSwap(t, base, src, filepath.FromSlash("/in/replacement.bin"), []byte(repl))
		err := CopyFileNoReplaceVerified(base, src, dst, proof)
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		assert.False(t, PublishRefusal(err))
		exists, _ := afero.Exists(base, dst)
		assert.False(t, exists)
		assert.Equal(t, []byte(repl), mustReadBytes(t, base, src))
		assertNoBoundResidue(t, base, "/")
	})
	t.Run("publish_collision", func(t *testing.T) {
		base, src, dst, body := verifyFixture(t)
		proof, _ := verifyProofOf(t, base, src)
		planting := VerifiedSourceProof(func(path string, info os.FileInfo) error {
			if err := proof(path, info); err != nil {
				return err
			}
			require.NoError(t, afero.WriteFile(base, dst, []byte("foreign destination"), 0o644))
			return nil
		})
		require.ErrorIs(t, MoveFileNoReplaceVerified(base, src, dst, planting), ErrPublishCollision)
		assert.Equal(t, []byte(body), mustReadBytes(t, base, src))
		assert.Equal(t, []byte("foreign destination"), mustReadBytes(t, base, dst))
		assertNoBoundResidue(t, base, "/")
	})
	t.Run("osfs_inode_swap", func(t *testing.T) {
		fs := afero.NewOsFs()
		root := t.TempDir()
		src, dst := filepath.Join(root, "in", "movie.mp4"), filepath.Join(root, "lib", "movie.mp4")
		require.NoError(t, fs.MkdirAll(filepath.Dir(src), 0o755))
		require.NoError(t, afero.WriteFile(fs, src, []byte("admitted video bytes"), 0o644))
		proof, admitted := verifyProofOf(t, fs, src)
		aside := renameSwap(t, fs, src, filepath.Join(root, "in", "replacement.bin"), []byte("swapped video bytes!"))
		require.NoError(t, os.Chtimes(src, admitted.ModTime(), admitted.ModTime()))
		require.ErrorIs(t, MoveFileNoReplaceVerified(fs, src, dst, proof), ErrTakeAsideForeign)
		exists, _ := afero.Exists(fs, dst)
		assert.False(t, exists)
		got, _ := afero.ReadFile(fs, aside)
		assert.Empty(t, got)
		assert.Equal(t, []byte("swapped video bytes!"), mustReadBytes(t, fs, src))
		assertNoBoundResidue(t, fs, root)
	})
}

func TestMoveFileNoReplaceVerified_CrossDevice(t *testing.T) {
	t.Run("publishes_admitted", func(t *testing.T) {
		base, src, dst, body := verifyFixture(t)
		proof, _ := verifyProofOf(t, base, src)
		require.NoError(t, MoveFileNoReplaceVerified(newExdevHookFS(base, dst), src, dst, proof))
		assert.Equal(t, []byte(body), mustReadBytes(t, base, dst))
		exists, _ := afero.Exists(base, src)
		assert.False(t, exists)
		assertNoBoundResidue(t, base, "/")
	})
	t.Run("claim_open_failure", func(t *testing.T) {
		base, src, dst, body := verifyFixture(t)
		exdev := newExdevHookFS(base, dst)
		fs := &hookLstaterFS{hookFS: hookFS{Fs: exdev, open: func(name string) (afero.File, error) {
			if strings.Contains(name, ".vac.") {
				return nil, errors.New("claim open denied")
			}
			return exdev.Open(name)
		}}}
		proof, _ := verifyProofOf(t, base, src)
		require.ErrorContains(t, MoveFileNoReplaceVerified(fs, src, dst, proof), "open the claimed source")
		assert.Equal(t, []byte(body), mustReadBytes(t, base, src))
		assertNoBoundResidue(t, base, "/")
	})
	t.Run("mid_stream_mutation", func(t *testing.T) {
		base, src, dst, _ := verifyFixture(t)
		mutant := []byte(strings.Repeat("post-admission in-place rewrite ", 64))
		exdev := newExdevHookFS(base, dst)
		mut := &midStreamMutator{fs: base, body: mutant, quota: 2}
		fs := &hookLstaterFS{hookFS: hookFS{Fs: exdev, open: func(name string) (afero.File, error) {
			if strings.Contains(name, ".vac.") {
				return mut.open(name)
			}
			return exdev.Open(name)
		}}}
		proof, _ := verifyProofOf(t, base, src)
		require.ErrorIs(t, MoveFileNoReplaceVerified(fs, src, dst, proof), ErrTakeAsideForeign)
		assert.True(t, mut.mutated)
		exists, _ := afero.Exists(base, dst)
		assert.False(t, exists)
		assert.Equal(t, mutant, mustReadBytes(t, base, src))
		assertNoBoundResidue(t, base, "/")
	})
	t.Run("cleanup_refusal_completed", func(t *testing.T) {
		base, src, dst, body := verifyFixture(t)
		exdev := newExdevHookFS(base, dst)
		fs := &hookLstaterFS{hookFS: hookFS{Fs: exdev, openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if strings.Count(name, ".vac.") >= 2 {
				return nil, errors.New("terminal draw denied")
			}
			return exdev.OpenFile(name, flag, perm)
		}}}
		proof, _ := verifyProofOf(t, base, src)
		installed, err := MoveFileNoReplaceVerifiedMode(fs, src, dst, proof, StagingFileMode())
		require.ErrorIs(t, err, ErrPublishCompleted)
		require.NotNil(t, installed)
		_, observeErr := ObserveVerifiedInstall(base, dst, installed)
		require.NoError(t, observeErr)
		assert.False(t, PublishRefusal(err))
		assert.Equal(t, []byte(body), mustReadBytes(t, base, dst))
		_, statErr := base.Stat(src)
		assert.True(t, os.IsNotExist(statErr))
		assertClaimResidue(t, base, "/", body)
	})
}

func TestMoveAndCopyNoReplaceVerified_PrePublishFaults(t *testing.T) {
	for _, tc := range []struct {
		name    string
		move    bool
		wrap    func(afero.Fs, string) afero.Fs
		wantSub string
		wantIs  error
	}{
		{"move/mkdir", true, func(b afero.Fs, _ string) afero.Fs {
			return &hookLstaterFS{hookFS: hookFS{Fs: b, mkdirAll: func(string, os.FileMode) error { return errors.New("mkdir denied") }}}
		}, "create destination directory", nil},
		{"move/reserve", true, func(b afero.Fs, _ string) afero.Fs {
			return &hookLstaterFS{hookFS: hookFS{Fs: b, openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
				if strings.Contains(n, ".vac.") {
					return nil, errors.New("claim draw denied")
				}
				return b.OpenFile(n, flag, perm)
			}}}
		}, "reserve the source claim name", nil},
		{"move/release", true, func(b afero.Fs, _ string) afero.Fs {
			return &hookLstaterFS{hookFS: hookFS{Fs: b, remove: func(n string) error {
				if strings.Contains(n, ".vac.") {
					return errors.New("release unlink denied")
				}
				return b.Remove(n)
			}}}
		}, "free the source claim name", nil},
		{"move/take-vanished", true, func(b afero.Fs, _ string) afero.Fs {
			return &hookLstaterFS{hookFS: hookFS{Fs: b, rename: func(o, n string) error {
				if strings.Contains(n, ".vac.") {
					return fmt.Errorf("simulated vanish: %w", os.ErrNotExist)
				}
				return b.Rename(o, n)
			}}}
		}, "", ErrTakeAsideVanished},
		{"move/take-refused", true, func(b afero.Fs, _ string) afero.Fs {
			return &hookLstaterFS{hookFS: hookFS{Fs: b, rename: func(o, n string) error {
				if strings.Contains(n, ".vac.") {
					return fmt.Errorf("simulated refusal: %w", syscall.EPERM)
				}
				return b.Rename(o, n)
			}}}
		}, "nothing relocated", nil},
		{"copy/mkdir", false, func(b afero.Fs, _ string) afero.Fs {
			return &hookLstaterFS{hookFS: hookFS{Fs: b, mkdirAll: func(string, os.FileMode) error { return errors.New("mkdir denied") }}}
		}, "create destination directory", nil},
		{"copy/open", false, func(b afero.Fs, src string) afero.Fs {
			return &hookLstaterFS{hookFS: hookFS{Fs: b, open: func(n string) (afero.File, error) {
				if filepath.Clean(n) == filepath.Clean(src) {
					return nil, errors.New("source open denied")
				}
				return b.Open(n)
			}}}
		}, "open source", nil},
		{"copy/stat", false, func(b afero.Fs, src string) afero.Fs {
			return &hookLstaterFS{hookFS: hookFS{Fs: b, open: func(n string) (afero.File, error) {
				fh, err := b.Open(n)
				if err == nil && filepath.Clean(n) == filepath.Clean(src) {
					return newStatFailFile(fh, errors.New("simulated stat failure")), nil
				}
				return fh, err
			}}}
		}, "inspect the open source handle", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, src, dst, body := verifyFixture(t)
			proof, _ := verifyProofOf(t, base, src)
			var err error
			if tc.move {
				err = MoveFileNoReplaceVerified(tc.wrap(base, src), src, dst, proof)
			} else {
				err = CopyFileNoReplaceVerified(tc.wrap(base, src), src, dst, proof)
			}
			if tc.wantIs != nil {
				require.ErrorIs(t, err, tc.wantIs)
				assertNoBoundResidue(t, base, "/")
			} else {
				require.ErrorContains(t, err, tc.wantSub)
			}
			assert.Equal(t, []byte(body), mustReadBytes(t, base, src))
		})
	}
}

func TestCoverCopyVerifiedInstall_Faults(t *testing.T) {
	for _, tc := range []struct {
		name    string
		wrap    func(afero.Fs) afero.Fs
		proof   VerifiedSourceProof
		wantSub string
		wantIs  error
	}{
		{"mkdir", func(fs afero.Fs) afero.Fs {
			return &hookFS{Fs: fs, mkdirAll: func(p string, m os.FileMode) error {
				if filepath.ToSlash(filepath.Clean(p)) == "/out" {
					return errors.New("simulated mkdir failure")
				}
				return fs.MkdirAll(p, m)
			}}
		}, admitAll, "verified copy: create destination directory", nil},
		{"open", func(fs afero.Fs) afero.Fs {
			return &hookFS{Fs: fs, open: func(n string) (afero.File, error) {
				if filepath.ToSlash(filepath.Clean(n)) == "/in/a.mp4" {
					return nil, errors.New("simulated open failure")
				}
				return fs.Open(n)
			}}
		}, admitAll, "verified copy: open source", nil},
		{"stat", func(fs afero.Fs) afero.Fs {
			return &hookFS{Fs: fs, open: func(n string) (afero.File, error) {
				f, err := fs.Open(n)
				if err != nil || n != "/in/a.mp4" {
					return f, err
				}
				return newStatFailFile(f, errors.New("stat denied")), nil
			}}
		}, admitAll, "inspect the open source handle", nil},
		{"proof", func(fs afero.Fs) afero.Fs { return fs }, func(string, os.FileInfo) error { return errors.New("not our file") }, "", ErrTakeAsideForeign},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			seedSrc(t, fs)
			require.NoError(t, fs.MkdirAll("/out", 0o755))
			_, err := CopyFileNoReplaceVerifiedInstall(tc.wrap(fs), "/in/a.mp4", "/out/x.mp4", tc.proof)
			if tc.wantIs != nil {
				require.ErrorIs(t, err, tc.wantIs)
			} else {
				require.ErrorContains(t, err, tc.wantSub)
			}
		})
	}
}
