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

func TestMoveFileFs_MkdirAllFails(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/src.txt", []byte("data"), 0644))

	roFs := afero.NewReadOnlyFs(fs)
	_, err := MoveFileFsDestReplaced(roFs, "/src.txt", "/nested/dir/dst.txt")
	assert.Error(t, err, "MkdirAll should fail on readonly fs")
}

func TestMoveFileFs_SourceNotFoundMemMap(t *testing.T) {
	fs := afero.NewMemMapFs()
	_, err := MoveFileFsDestReplaced(fs, "/no-such-file.txt", "/dst.txt")
	assert.Error(t, err)
}

func TestAferoRemoveAll_SingleFile(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/file.txt", []byte("hello"), 0644))
	require.NoError(t, AferoRemoveAll(fs, "/file.txt"))
	_, err := fs.Stat("/file.txt")
	assert.True(t, os.IsNotExist(err))
}

func TestCanonicalizePath_EmptyString(t *testing.T) {
	result, err := CanonicalizePath("")
	require.NoError(t, err)
	assert.NotEmpty(t, result, "empty string should resolve to working dir")
}

func newProbeWindowFs(base afero.Fs, dst string, wedgeFn func(fs afero.Fs)) (*hookLstaterFS, *bool) {
	var once sync.Once
	var fired bool
	return &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		lstat: func(name string) (os.FileInfo, bool, error) {
			info, did, err := base.(afero.Lstater).LstatIfPossible(name)
			if filepath.Clean(name) == filepath.Clean(dst) {
				once.Do(func() {
					fired = true
					wedgeFn(base)
				})
			}
			return info, did, err
		},
	}, &fired
}

func TestDestReplaced_ProbeAdjacencyWindow(t *testing.T) {
	t.Run("move leg: occupant planted after the probe is displaced with no crumb", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/in/src.txt", []byte("winner-bytes"), 0o644))
		fs, fired := newProbeWindowFs(base, "/out/dst.txt", func(under afero.Fs) {
			require.NoError(t, under.MkdirAll("/out", 0o755))
			require.NoError(t, afero.WriteFile(under, "/out/dst.txt", []byte("planted-foreign-bytes"), 0o644))
		})

		replaced, err := MoveFileFsDestReplaced(fs, "/in/src.txt", "/out/dst.txt")
		require.NoError(t, err, "the publish genuinely completed — no error is defensible for a landed rename")
		require.True(t, *fired, "the plant landed inside the probe → rename window")
		assert.False(t, replaced,
			"the probe answered BEFORE the plant — the adjudicated residual: displacement without a crumb")
		content, rerr := afero.ReadFile(base, "/out/dst.txt")
		require.NoError(t, rerr)
		assert.Equal(t, []byte("winner-bytes"), content,
			"the plant's foreign bytes were really displaced by the rename — the audit gap is documented, not hidden")
		srcGone, serr := afero.Exists(base, "/in/src.txt")
		require.NoError(t, serr)
		assert.False(t, srcGone, "the move consumed its source")
	})

	t.Run("rename verb: same window, same residual shapes", func(t *testing.T) {
		t.Run("plant", func(t *testing.T) {
			base := afero.NewMemMapFs()
			require.NoError(t, afero.WriteFile(base, "/src.txt", []byte("winner-bytes"), 0o644))
			fs, fired := newProbeWindowFs(base, "/dst.txt", func(under afero.Fs) {
				require.NoError(t, afero.WriteFile(under, "/dst.txt", []byte("planted-foreign-bytes"), 0o644))
			})

			replaced, err := RenameDestReplaced(fs, "/src.txt", "/dst.txt")
			require.NoError(t, err)
			require.True(t, *fired)
			assert.False(t, replaced, "displacement inside the probe → rename window carries no crumb")
			content, rerr := afero.ReadFile(base, "/dst.txt")
			require.NoError(t, rerr)
			assert.Equal(t, []byte("winner-bytes"), content)
		})

		t.Run("vacate", func(t *testing.T) {
			base := afero.NewMemMapFs()
			require.NoError(t, afero.WriteFile(base, "/src.txt", []byte("winner-bytes"), 0o644))
			require.NoError(t, afero.WriteFile(base, "/dst.txt", []byte("resident-bytes"), 0o644))
			fs, fired := newProbeWindowFs(base, "/dst.txt", func(under afero.Fs) {
				require.NoError(t, under.Remove("/dst.txt"))
			})

			replaced, err := RenameDestReplaced(fs, "/src.txt", "/dst.txt")
			require.NoError(t, err)
			require.True(t, *fired)
			assert.True(t, replaced, "a vacate inside the window keeps the probe's crumb — nothing was displaced")
			content, rerr := afero.ReadFile(base, "/dst.txt")
			require.NoError(t, rerr)
			assert.Equal(t, []byte("winner-bytes"), content)
		})
	})

	t.Run("cross-device leg: plant between the closure probe and the publish lands silently too", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/in/src.txt", []byte("winner-bytes"), 0o644))
		var exdev, fired bool
		var once sync.Once
		fs := &hookFS{
			Fs: base,
			rename: func(oldname, newname string) error {
				if filepath.Clean(oldname) == filepath.Clean("/in/src.txt") && filepath.Clean(newname) == filepath.Clean("/out/dst.txt") {
					if !exdev {
						exdev = true
						return &os.LinkError{Op: "rename", Old: oldname, New: newname, Err: syscall.EXDEV}
					}
				}
				if filepath.Clean(newname) == filepath.Clean("/out/dst.txt") {
					once.Do(func() {
						fired = true
						require.NoError(t, afero.WriteFile(base, "/out/dst.txt", []byte("planted-foreign-bytes"), 0o644))
					})
				}
				return base.Rename(oldname, newname)
			},
		}

		replaced, err := MoveFileFsDestReplaced(fs, "/in/src.txt", "/out/dst.txt")
		require.NoError(t, err)
		require.True(t, exdev, "the move really took the cross-device leg")
		require.True(t, fired, "the plant landed between the publish closure's probe and its rename")
		assert.False(t, replaced,
			"the staged publish's bound probe shares the same adjacency ceiling — displacement in its window carries no crumb")
		content, rerr := afero.ReadFile(base, "/out/dst.txt")
		require.NoError(t, rerr)
		assert.Equal(t, []byte("winner-bytes"), content,
			"the publish displaced the plant and landed our bytes — kernel atomicity intact, crumb silent")
		srcGone, serr := afero.Exists(base, "/in/src.txt")
		require.NoError(t, serr)
		assert.False(t, srcGone, "a completed cross-device move consumes its source")
	})
}

func newExdevCleanupWedgeFs(base afero.Fs, src, dst string) (*hookFS, *bool) {
	var removeFailed bool
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if filepath.Clean(oldname) == filepath.Clean(src) && filepath.Clean(newname) == filepath.Clean(dst) {
				return &os.LinkError{Op: "rename", Old: oldname, New: newname, Err: syscall.EXDEV}
			}
			return base.Rename(oldname, newname)
		},
		remove: func(name string) error {
			if filepath.Clean(name) == filepath.Clean(src) && !removeFailed {
				removeFailed = true
				return &os.PathError{Op: "remove", Path: name, Err: syscall.EPERM}
			}
			return base.Remove(name)
		},
	}, &removeFailed
}

func TestMoveFileFsDestReplaced_EXDEVCleanupFailure_KeepsDisplacementEvidence(t *testing.T) {

	t.Run("vacant destination: same error, no displacement evidence", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/in/src.txt", []byte("winner-bytes"), 0o644))
		fs, _ := newExdevCleanupWedgeFs(base, "/in/src.txt", "/out/dst.txt")

		replaced, err := MoveFileFsDestReplaced(fs, "/in/src.txt", "/out/dst.txt")
		require.Error(t, err)
		require.ErrorIs(t, err, ErrPublishCompleted)
		assert.False(t, replaced,
			"the publish displaced nothing — the crumb never fires on unconfirmed evidence, error or not")
		dst, derr := afero.ReadFile(base, "/out/dst.txt")
		require.NoError(t, derr)
		assert.Equal(t, []byte("winner-bytes"), dst)
		src, serr := afero.ReadFile(base, "/in/src.txt")
		require.NoError(t, serr)
		assert.Equal(t, []byte("winner-bytes"), src)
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
		roFs := afero.NewReadOnlyFs(afero.NewMemMapFs())
		replaced, err := CopyFileFsDestReplaced(roFs, "/src.txt", "/nested/dir/dst.txt")
		require.Error(t, err, "MkdirAll must fail on a readonly fs")
		assert.False(t, replaced)
	})

	t.Run("same-inode alias occupant is not a foreign replacement", func(t *testing.T) {
		if testing.Short() {
			t.Skip("os-level hardlink fixture")
		}
		dir := t.TempDir()
		fs := afero.NewOsFs()
		src := filepath.Join(dir, "src.txt")
		dst := filepath.Join(dir, "dst.txt")
		require.NoError(t, os.WriteFile(src, []byte("shared-bytes"), 0o644))
		require.NoError(t, os.Link(src, dst), "destination aliases the source inode")

		replaced, err := CopyFileFsDestReplaced(fs, src, dst)
		require.NoError(t, err)
		assert.False(t, replaced,
			"displacing an alias ENTRY destroys no foreign bytes — the inode lives on at the source")
		content, err := os.ReadFile(dst)
		require.NoError(t, err)
		assert.Equal(t, []byte("shared-bytes"), content)
		srcInfo, err := os.Stat(src)
		require.NoError(t, err)
		dstInfo, err := os.Stat(dst)
		require.NoError(t, err)
		assert.False(t, os.SameFile(srcInfo, dstInfo),
			"the publish installed the staged copy: dst no longer aliases the source inode")
	})
}

func TestCopyFileFs_SourceNotFound(t *testing.T) {
	fs := afero.NewMemMapFs()

	err := CopyFileFs(fs, "/nonexistent.txt", "/dest.txt")
	assert.Error(t, err)
}

func TestMoveFileFs_SamePath(t *testing.T) {
	fs := afero.NewMemMapFs()

	err := afero.WriteFile(fs, "/source.txt", []byte("same"), 0644)
	assert.NoError(t, err)

	_, err = MoveFileFsDestReplaced(fs, "/source.txt", "/source.txt")
	assert.NoError(t, err)
}

func newFailingReadFs(base afero.Fs, failPath string, limit int64) *hookFS {
	return &hookFS{
		Fs: base,
		open: func(name string) (afero.File, error) {
			file, err := base.Open(name)
			if err != nil {
				return nil, err
			}
			if name == failPath {
				var consumed int64
				return &hookFile{
					File: file,
					read: func(p []byte) (int, error) {
						if consumed >= limit {
							return 0, fmt.Errorf("simulated mid-copy read failure")
						}
						remaining := limit - consumed
						if int64(len(p)) > remaining {
							p = p[:remaining]
						}
						n, rerr := file.Read(p)
						consumed += int64(n)
						if consumed >= limit {
							return n, fmt.Errorf("simulated mid-copy read failure")
						}
						return n, rerr
					},
				}, nil
			}
			return file, nil
		},
	}
}

func TestCopyFileFs_MidCopyFailureLeavesNoPartialDst(t *testing.T) {
	memFs := afero.NewMemMapFs()
	src := "/src.txt"
	dst := "/nested/dir/dst.txt"
	content := bytes.Repeat([]byte("abcdefgh"), 128)
	require.NoError(t, afero.WriteFile(memFs, src, content, 0644))

	fs := newFailingReadFs(memFs, src, 16)
	err := CopyFileFs(fs, src, dst)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to copy data")

	exists, err := afero.Exists(memFs, dst)
	require.NoError(t, err)
	assert.False(t, exists, "destination must not exist after mid-copy failure")

	entries, err := afero.ReadDir(memFs, filepath.Dir(dst))
	require.NoError(t, err)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".tmp", "no temp file should remain after failure")
	}
}

func TestCoverMoveNoReplaceVerifiedInstall_IndeterminateInstalledLookup(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/in/a.mp4", []byte("data"), 0o644))
	require.NoError(t, fs.MkdirAll("/out", 0o755))
	wrapped := newLstatIndeterminateOnDestCreateFs(fs, "/out/x.mp4")
	proof := VerifiedSourceProof(func(src string, info os.FileInfo) error { return nil })
	_, err := CopyFileNoReplaceVerifiedInstall(wrapped, "/in/a.mp4", "/out/x.mp4", proof)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrPublishCompleted), "the indeterminate lookup ascribes to the publish-completed doubt class")
	assert.Contains(t, err.Error(), "indeterminate")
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
			return base.(interface {
				LstatIfPossible(string) (os.FileInfo, bool, error)
			}).LstatIfPossible(name)
		},
	}
}

type failFs struct {
	afero.Fs
	failMkdirAll string
	failOpen     string
	failOpenFile string
	failLstat    string
}

func (f *failFs) MkdirAll(path string, perm os.FileMode) error {
	if f.failMkdirAll != "" && filepath.Clean(path) == filepath.Clean(f.failMkdirAll) {
		return errors.New("simulated mkdir failure")
	}
	return f.Fs.MkdirAll(path, perm)
}

func (f *failFs) Open(name string) (afero.File, error) {
	if f.failOpen != "" && filepath.Clean(name) == filepath.Clean(f.failOpen) {
		return nil, errors.New("simulated open failure")
	}
	return f.Fs.Open(name)
}

func (f *failFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if f.failOpenFile != "" && strings.HasPrefix(filepath.Clean(name), filepath.Clean(f.failOpenFile)) {
		return nil, errors.New("simulated openfile failure")
	}
	return f.Fs.OpenFile(name, flag, perm)
}

func (f *failFs) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if f.failLstat != "" && filepath.Clean(name) == filepath.Clean(f.failLstat) {
		return nil, false, errors.New("simulated lstat failure")
	}
	return f.Fs.(interface {
		LstatIfPossible(string) (os.FileInfo, bool, error)
	}).LstatIfPossible(name)
}

func seedSrc(t *testing.T, fs afero.Fs) {
	t.Helper()
	require.NoError(t, afero.WriteFile(fs, "/in/a.mp4", []byte("data"), 0644))
}

func TestCoverMoveNoReplace_MkdirAllFailure(t *testing.T) {
	fs := afero.NewMemMapFs()
	seedSrc(t, fs)
	wrapped := &failFs{Fs: fs, failMkdirAll: "/out"}
	err := MoveFileNoReplace(wrapped, "/in/a.mp4", "/out/a.mp4")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "create destination directory")
}

func TestCoverCopyNoReplace_MkdirAllFailure(t *testing.T) {
	fs := afero.NewMemMapFs()
	seedSrc(t, fs)
	wrapped := &failFs{Fs: fs, failMkdirAll: "/out"}
	err := CopyFileNoReplace(wrapped, "/in/a.mp4", "/out/a.mp4")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "create destination directory")
}

func TestCoverCopyNoReplace_OpenSourceFailure(t *testing.T) {
	fs := afero.NewMemMapFs()
	seedSrc(t, fs)
	wrapped := &failFs{Fs: fs, failOpen: "/in/a.mp4"}
	err := CopyFileNoReplace(wrapped, "/in/a.mp4", "/out/a.mp4")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "open source")
}

func TestCoverCopyNoReplace_PublishFailureDiscardsStaging(t *testing.T) {
	fs := afero.NewMemMapFs()
	seedSrc(t, fs)
	require.NoError(t, afero.WriteFile(fs, "/out/a.mp4.nrstg.0", []byte("staged"), 0644))
	info0, statErr0 := fs.Stat("/out/a.mp4.nrstg.0")
	require.NoError(t, statErr0)
	discardStagedAfterFailedPublish(fs, "/out/a.mp4.nrstg.0", info0, fsutil_cropErr("discarded"))
	_, err := fs.Stat("/out/a.mp4.nrstg.0")
	assert.True(t, os.IsNotExist(err), "staged discarded on ordinary failure")

	require.NoError(t, afero.WriteFile(fs, "/out/a.mp4.nrstg.1", []byte("staged"), 0644))
	info1, statErr1 := fs.Stat("/out/a.mp4.nrstg.1")
	require.NoError(t, statErr1)
	discardStagedAfterFailedPublish(fs, "/out/a.mp4.nrstg.1", info1, cropVerifyErr())
	_, err = fs.Stat("/out/a.mp4.nrstg.1")
	assert.NoError(t, err, "ErrPublishStagedVerify keeps the name in place")

	require.NoError(t, afero.WriteFile(fs, "/out/a.mp4.nrstg.2", []byte("staged"), 0644))
	info2, statErr2 := fs.Stat("/out/a.mp4.nrstg.2")
	require.NoError(t, statErr2)
	discardStagedAfterFailedPublish(fs, "/out/a.mp4.nrstg.2", info2, cropCompletedErr())
	_, err = fs.Stat("/out/a.mp4.nrstg.2")
	assert.NoError(t, err, "ErrPublishCompleted-carrying keeps the name in place")
}

func fsutil_cropErr(msg string) error { return errors.New(msg) }
func cropVerifyErr() error            { return fmt.Errorf("verify failed: %w", ErrPublishStagedVerify) }
func cropCompletedErr() error         { return fmt.Errorf("published then failed: %w", ErrPublishCompleted) }

func TestCoverMoveNoReplace_EXDEVReProbeFailure(t *testing.T) {
	dir := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(dir, "a.mp4")
	dst := filepath.Join(dir, "sub", "a.mp4")
	require.NoError(t, os.WriteFile(src, []byte("x"), 0644))
	if !forceNoReplaceEXDEV(t, 1) {
		t.Skip("no publish seams")
	}
	if !hookNoReplacePlantSeamsFirstCall(t, func() { _ = os.Remove(src) }) {
		t.Skip("no publish seams")
	}
	err := MoveFileNoReplace(fs, src, dst)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "re-probe source")
}

func TestCoverMoveNoReplace_EXDEVCopyPublishRefusal(t *testing.T) {
	dir := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(dir, "a.mp4")
	dst := filepath.Join(dir, "sub", "a.mp4")
	require.NoError(t, os.WriteFile(src, []byte("x"), 0644))
	if !forceNoReplaceEXDEV(t, 1) {
		t.Skip("no publish seams")
	}
	plant := func() {
		if _, err := os.Stat(dst); os.IsNotExist(err) {
			_ = os.MkdirAll(filepath.Dir(dst), 0755)
			_ = os.WriteFile(dst, []byte("foreign"), 0644)
		}
	}
	if !hookNoReplacePlantSeamsLater(t, 2, plant) {
		t.Skip("no publish seams")
	}
	err := MoveFileNoReplace(fs, src, dst)
	require.ErrorIs(t, err, ErrPublishCollision)
	content, _ := os.ReadFile(dst)
	assert.Equal(t, "foreign", string(content))
	content, _ = os.ReadFile(src)
	assert.Equal(t, "x", string(content), "source preserved after copy refusal")
}

func TestDiscardBound_PlantSubstitutePreserved(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/out", 0777))
	staged := "/out/a.mp4.nrstg.9"
	require.NoError(t, afero.WriteFile(fs, staged, []byte("staged-content"), 0644))
	info, err := fs.Stat(staged)
	require.NoError(t, err)

	require.NoError(t, fs.Remove(staged))
	require.NoError(t, afero.WriteFile(fs, staged, []byte("foreign"), 0644))

	discardStagedAfterFailedPublish(fs, staged, info, fsutil_cropErr("publish failed"))

	content, rerr := afero.ReadFile(fs, staged)
	require.NoError(t, rerr)
	assert.Equal(t, "foreign", string(content), "foreign substitute must be preserved, never unlinked")
}

func TestMoveFileNoReplace_SameInodeNoOp(t *testing.T) {
	dir := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(dir, "a.mp4")
	require.NoError(t, os.WriteFile(src, []byte("content"), 0644))
	require.NoError(t, os.Link(src, filepath.Join(dir, "alias.mp4")))

	require.NoError(t, MoveFileNoReplace(fs, src, filepath.Join(dir, "alias.mp4")))

	content, err := os.ReadFile(src)
	require.NoError(t, err, "source survives (idempotent no-op)")
	assert.Equal(t, "content", string(content))
	content, err = os.ReadFile(filepath.Join(dir, "alias.mp4"))
	require.NoError(t, err)
	assert.Equal(t, "content", string(content))
	names, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, names, 2, "both aliases remain")
}

func TestMoveFileNoReplace_ForeignPlantInWindow(t *testing.T) {
	dir := t.TempDir()
	fs := afero.NewOsFs()
	inPath := filepath.Join(dir, "in.mp4")
	outPath := filepath.Join(dir, "out.mp4")
	require.NoError(t, os.WriteFile(inPath, []byte("ours"), 0644))

	plant := func() {
		if _, err := os.Stat(outPath); os.IsNotExist(err) {
			_ = os.WriteFile(outPath, []byte("foreign"), 0644)
		}
	}
	if !hookNoReplacePlantSeams(t, plant) {
		t.Skip("no publish seams to instrument on this platform")
	}

	err := MoveFileNoReplace(fs, inPath, outPath)
	require.Error(t, err)
	require.ErrorIs(t, err, ErrPublishCollision)

	content, _ := os.ReadFile(outPath)
	assert.Equal(t, "foreign", string(content), "the plant wins the name; our content must not overwrite it")
	content, _ = os.ReadFile(inPath)
	assert.Equal(t, "ours", string(content), "our source is preserved")
}

func TestMoveFileNoReplace_EXDEVLeg(t *testing.T) {
	if !forceNoReplaceEXDEV(t, 1) {
		t.Skip("no publish seams to instrument on this platform")
	}
	dir := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(dir, "a.mp4")
	dst := filepath.Join(dir, "sub", "a.mp4")
	require.NoError(t, os.WriteFile(src, []byte("move me"), 0644))

	require.NoError(t, MoveFileNoReplace(fs, src, dst))

	content, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "move me", string(content))
	_, err = os.Stat(src)
	assert.True(t, os.IsNotExist(err), "identity-checked source cleanup consumed src")
	entries, err := os.ReadDir(filepath.Dir(dst))
	require.NoError(t, err)
	require.Len(t, entries, 1, "no staging remnants after EXDEV publish")
}

func TestMoveFileNoReplace_EXDEV_SourceSwapRefusesCleanup(t *testing.T) {
	dir := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(dir, "a.mp4")
	dst := filepath.Join(dir, "sub", "a.mp4")
	require.NoError(t, os.WriteFile(src, []byte("original"), 0644))

	if !forceNoReplaceEXDEV(t, 1) {
		t.Skip("no publish seams to instrument on this platform")
	}
	if !swapFileAfterNPublishCalls(t, 2, src, []byte("foreign swap")) {
		t.Skip("no publish seams to instrument on this platform")
	}

	err := MoveFileNoReplace(fs, src, dst)
	require.Error(t, err, "source-swap must surface as an ambiguous failure")
	assert.Contains(t, err.Error(), "source cleanup refused")
	assert.True(t, PublishCompleted(err))

	content, rerr := os.ReadFile(dst)
	require.NoError(t, rerr)
	assert.Equal(t, "original", string(content), "published bytes intact")
	content, rerr = os.ReadFile(src)
	require.NoError(t, rerr)
	assert.Equal(t, "foreign swap", string(content), "swapped source never unlinked")
}
