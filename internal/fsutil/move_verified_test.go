package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type verifyHookFS struct {
	afero.Fs
	openFile func(name string, flag int, perm os.FileMode) (afero.File, error)
	open     func(name string) (afero.File, error)
	rename   func(oldname, newname string) error
	remove   func(name string) error
	mkdirAll func(name string, perm os.FileMode) error
	lstat    func(name string) (os.FileInfo, bool, error)
}

func (f *verifyHookFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if f.openFile != nil {
		return f.openFile(name, flag, perm)
	}
	return f.Fs.OpenFile(name, flag, perm)
}

func (f *verifyHookFS) Open(name string) (afero.File, error) {
	if f.open != nil {
		return f.open(name)
	}
	return f.Fs.Open(name)
}

func (f *verifyHookFS) Rename(oldname, newname string) error {
	if f.rename != nil {
		return f.rename(oldname, newname)
	}
	return f.Fs.Rename(oldname, newname)
}

func (f *verifyHookFS) Remove(name string) error {
	if f.remove != nil {
		return f.remove(name)
	}
	return f.Fs.Remove(name)
}

func (f *verifyHookFS) MkdirAll(name string, perm os.FileMode) error {
	if f.mkdirAll != nil {
		return f.mkdirAll(name, perm)
	}
	return f.Fs.MkdirAll(name, perm)
}

func (f *verifyHookFS) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if f.lstat != nil {
		return f.lstat(name)
	}
	if l, ok := f.Fs.(afero.Lstater); ok {
		return l.LstatIfPossible(name)
	}
	info, err := f.Fs.Stat(name)
	return info, false, err
}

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

func renameSwap(t *testing.T, fs afero.Fs, path string, aside string, data []byte) string {
	t.Helper()
	require.NoError(t, afero.WriteFile(fs, aside, data, 0o644))
	require.NoError(t, fs.Remove(path))
	require.NoError(t, fs.Rename(aside, path))
	return aside
}

func assertNoBoundResidue(t *testing.T, fs afero.Fs, dir string) {
	t.Helper()
	_ = afero.Walk(fs, dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			assert.NotContains(t, info.Name(), ".vac.", "bound-take residue: %s", path)
			assert.NotContains(t, info.Name(), ".nrstg", "copy staging residue: %s", path)
		}
		return nil
	})
}

func verifyFixture(t *testing.T) (afero.Fs, string, string, string) {
	t.Helper()
	fs := afero.NewMemMapFs()
	src := filepath.FromSlash("/in/movie.mp4")
	dst := filepath.FromSlash("/lib/movie/movie.mp4")
	require.NoError(t, fs.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, afero.WriteFile(fs, src, []byte("admitted video bytes"), 0o644))
	return fs, src, dst, "admitted video bytes"
}

func TestMoveFileNoReplaceVerifiedSelfNoOp(t *testing.T) {
	fs, src, _, _ := verifyFixture(t)
	proof, _ := verifyProofOf(t, fs, src)
	require.NoError(t, MoveFileNoReplaceVerified(fs, src, src, proof))
	got, err := afero.ReadFile(fs, src)
	require.NoError(t, err)
	assert.Equal(t, "admitted video bytes", string(got))
}

func TestMoveFileNoReplaceVerifiedMkdirFailure(t *testing.T) {
	base, src, dst, _ := verifyFixture(t)
	fs := &verifyHookFS{Fs: base, mkdirAll: func(name string, perm os.FileMode) error {
		return errors.New("mkdir denied")
	}}
	proof, _ := verifyProofOf(t, base, src)
	err := MoveFileNoReplaceVerified(fs, src, dst, proof)
	require.ErrorContains(t, err, "create destination directory")
}

func TestMoveFileNoReplaceVerifiedClaimReserveFailure(t *testing.T) {
	base, src, dst, body := verifyFixture(t)
	fs := &verifyHookFS{Fs: base, openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
		if strings.Contains(name, ".vac.") {
			return nil, errors.New("claim draw denied")
		}
		return base.OpenFile(name, flag, perm)
	}}
	proof, _ := verifyProofOf(t, base, src)
	err := MoveFileNoReplaceVerified(fs, src, dst, proof)
	require.ErrorContains(t, err, "reserve the source claim name")
	got, _ := afero.ReadFile(base, src)
	assert.Equal(t, body, string(got), "nothing relocated when the claim cannot draw")
}

func TestMoveFileNoReplaceVerifiedClaimReleaseFailure(t *testing.T) {
	base, src, dst, body := verifyFixture(t)
	fs := &verifyHookFS{Fs: base, remove: func(name string) error {
		if strings.Contains(name, ".vac.") {
			return errors.New("release unlink denied")
		}
		return base.Remove(name)
	}}
	proof, _ := verifyProofOf(t, base, src)
	err := MoveFileNoReplaceVerified(fs, src, dst, proof)
	require.ErrorContains(t, err, "free the source claim name")
	got, _ := afero.ReadFile(base, src)
	assert.Equal(t, body, string(got), "nothing relocated when the claim cannot be freed")
}

func TestMoveFileNoReplaceVerifiedTakeVanished(t *testing.T) {
	base, src, dst, body := verifyFixture(t)
	fs := &verifyHookFS{Fs: base, rename: func(oldname, newname string) error {
		if strings.Contains(newname, ".vac.") {
			return fmt.Errorf("simulated vanish: %w", os.ErrNotExist)
		}
		return base.Rename(oldname, newname)
	}}
	proof, _ := verifyProofOf(t, base, src)
	err := MoveFileNoReplaceVerified(fs, src, dst, proof)
	require.ErrorIs(t, err, ErrTakeAsideVanished)
	got, _ := afero.ReadFile(base, src)
	assert.Equal(t, body, string(got), "a refused take relocates nothing")
	assertNoBoundResidue(t, base, "/")
}

func TestMoveFileNoReplaceVerifiedTakeRefused(t *testing.T) {
	base, src, dst, body := verifyFixture(t)
	fs := &verifyHookFS{Fs: base, rename: func(oldname, newname string) error {
		if strings.Contains(newname, ".vac.") {
			return fmt.Errorf("simulated refusal: %w", syscall.EPERM)
		}
		return base.Rename(oldname, newname)
	}}
	proof, _ := verifyProofOf(t, base, src)
	err := MoveFileNoReplaceVerified(fs, src, dst, proof)
	require.ErrorContains(t, err, "nothing relocated")
	got, _ := afero.ReadFile(base, src)
	assert.Equal(t, body, string(got))
	assertNoBoundResidue(t, base, "/")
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

func TestMoveFileNoReplaceVerifiedPostTakeLstatVanished(t *testing.T) {
	base, src, dst, body := verifyFixture(t)
	fs := &verifyHookFS{Fs: base, lstat: moveVerifiedClaimLstatHook(base, 4, os.ErrNotExist)}
	proof, _ := verifyProofOf(t, base, src)
	err := MoveFileNoReplaceVerified(fs, src, dst, proof)
	require.ErrorIs(t, err, ErrTakeAsideVanished)
	_, statErr := base.Stat(src)
	assert.True(t, os.IsNotExist(statErr), "the take had already consumed the source")
	claims := 0
	_ = afero.Walk(base, "/", func(path string, info os.FileInfo, werr error) error {
		if werr == nil && !info.IsDir() && strings.Contains(info.Name(), ".vac.") {
			claims++
			data, _ := afero.ReadFile(base, path)
			assert.Equal(t, body, string(data), "the consumed source stays recoverable at the unproven claim name")
		}
		return nil
	})
	assert.Equal(t, 1, claims, "the vanished re-proof compensates nothing but strands no body-less name")
}

func TestMoveFileNoReplaceVerifiedPostTakeLstatIndeterminateRestores(t *testing.T) {
	base, src, dst, body := verifyFixture(t)
	fs := &verifyHookFS{Fs: base, lstat: moveVerifiedClaimLstatHook(base, 4, errors.New("claim lookup I/O"))}
	proof, _ := verifyProofOf(t, base, src)
	err := MoveFileNoReplaceVerified(fs, src, dst, proof)
	require.ErrorContains(t, err, "inspect the taken claim")
	got, rerr := afero.ReadFile(base, src)
	require.NoError(t, rerr)
	assert.Equal(t, body, string(got), "the taken-aside source rode back onto its name")
	assertNoBoundResidue(t, base, "/")
}

func TestMoveFileNoReplaceVerifiedForeignSwapRestoredByteIntact(t *testing.T) {
	base, src, dst, _ := verifyFixture(t)
	proof, admitted := verifyProofOf(t, base, src)
	renameSwap(t, base, src, filepath.FromSlash("/in/replacement.mp4"), []byte("foreign replacement — different length"))
	err := MoveFileNoReplaceVerified(base, src, dst, proof)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	assert.False(t, PublishRefusal(err), "an admission refusal is a pre-publish failure, not a refusal class")
	got, rerr := afero.ReadFile(base, src)
	require.NoError(t, rerr)
	assert.Equal(t, "foreign replacement — different length", string(got), "foreign bytes restored, never consumed")
	exists, _ := afero.Exists(base, dst)
	assert.False(t, exists)
	assertNoBoundResidue(t, base, "/")
	info, _ := asideLstat(base, src)
	assert.False(t, asideSameObject(info, admitted), "the restored entry is provably not the admitted object")
}

func TestMoveFileNoReplaceVerifiedPublishCollisionRestores(t *testing.T) {
	base, src, dst, body := verifyFixture(t)
	proof, _ := verifyProofOf(t, base, src)
	planting := VerifiedSourceProof(func(path string, info os.FileInfo) error {
		if err := proof(path, info); err != nil {
			return err
		}
		require.NoError(t, afero.WriteFile(base, dst, []byte("foreign destination"), 0o644))
		return nil
	})
	err := MoveFileNoReplaceVerified(base, src, dst, planting)
	require.ErrorIs(t, err, ErrPublishCollision)
	got, rerr := afero.ReadFile(base, src)
	require.NoError(t, rerr)
	assert.Equal(t, body, string(got), "the verified claim rode back onto the source name")
	got, _ = afero.ReadFile(base, dst)
	assert.Equal(t, "foreign destination", string(got))
	assertNoBoundResidue(t, base, "/")
}

func TestMoveFileNoReplaceVerifiedOsFsInodeSwapRefuses(t *testing.T) {
	fs := afero.NewOsFs()
	root := t.TempDir()
	src := filepath.Join(root, "in", "movie.mp4")
	dst := filepath.Join(root, "lib", "movie.mp4")
	require.NoError(t, fs.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, afero.WriteFile(fs, src, []byte("admitted video bytes"), 0o644))
	proof, admitted := verifyProofOf(t, fs, src)
	aside := renameSwap(t, fs, src, filepath.Join(root, "in", "replacement.bin"), []byte("swapped video bytes!"))
	require.Len(t, "swapped video bytes!", len("admitted video bytes"), "same size, mtime restored below — only the inode differs")
	require.NoError(t, os.Chtimes(src, admitted.ModTime(), admitted.ModTime()))
	err := MoveFileNoReplaceVerified(fs, src, dst, proof)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	exists, _ := afero.Exists(fs, dst)
	assert.False(t, exists)
	got, _ := afero.ReadFile(fs, aside)
	assert.Equal(t, "", string(got), "the swap simulation consumed its aside name")
	got, _ = afero.ReadFile(fs, src)
	assert.Equal(t, "swapped video bytes!", string(got), "the replacement rides back byte-intact")
	assertNoBoundResidue(t, fs, root)
}

func assertVerifiedTakeCompletedClassStripped(t *testing.T) {
	t.Helper()
	fs := afero.NewOsFs()
	root := t.TempDir()
	src := filepath.Join(root, "in", "movie.mp4")
	dst := filepath.Join(root, "lib", "movie.mp4")
	require.NoError(t, fs.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, afero.WriteFile(fs, src, []byte("admitted video bytes"), 0o644))
	proof, _ := verifyProofOf(t, fs, src)

	err := MoveFileNoReplaceVerified(fs, src, dst, proof)
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrPublishCompleted, "the internal take hop's completed-with-residue class never surfaces")
	assert.NotErrorIs(t, err, ErrTakeAsideForeign, "no admission refusal — nothing foreign was involved")
	got, rerr := afero.ReadFile(fs, src)
	require.NoError(t, rerr)
	assert.Equal(t, "admitted video bytes", string(got), "the source name keeps its bytes")
	exists, _ := afero.Exists(fs, dst)
	assert.False(t, exists)
	claims := 0
	_ = afero.Walk(fs, root, func(path string, info os.FileInfo, werr error) error {
		if werr == nil && !info.IsDir() && strings.Contains(info.Name(), ".vac.") {
			claims++
			data, _ := afero.ReadFile(fs, path)
			assert.Equal(t, "admitted video bytes", string(data), "the hop's residue is recoverable at the claim name")
		}
		return nil
	})
	assert.Equal(t, 1, claims)
}

func newExdevHookFS(base afero.Fs, dst string) *hookFS {
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if filepath.Clean(newname) == filepath.Clean(dst) && strings.Contains(oldname, ".vac.") {
				return fmt.Errorf("simulated cross-device link: %w", syscall.EXDEV)
			}
			return base.Rename(oldname, newname)
		},
	}
}

func TestMoveFileNoReplaceVerifiedCrossDevicePublishesAdmitted(t *testing.T) {
	base, src, dst, body := verifyFixture(t)
	fs := newExdevHookFS(base, dst)
	proof, _ := verifyProofOf(t, base, src)
	require.NoError(t, MoveFileNoReplaceVerified(fs, src, dst, proof))
	got, err := afero.ReadFile(base, dst)
	require.NoError(t, err)
	assert.Equal(t, body, string(got), "the admitted object's bytes crossed devices")
	exists, _ := afero.Exists(base, src)
	assert.False(t, exists, "the verified cross-device move consumed its source")
	assertNoBoundResidue(t, base, "/")
}

func TestMoveFileNoReplaceVerifiedCrossDeviceClaimOpenFailureRestores(t *testing.T) {
	base, src, dst, body := verifyFixture(t)
	exdev := newExdevHookFS(base, dst)
	fs := &verifyHookFS{Fs: exdev, open: func(name string) (afero.File, error) {
		if strings.Contains(name, ".vac.") {
			return nil, errors.New("claim open denied")
		}
		return exdev.Open(name)
	}}
	proof, _ := verifyProofOf(t, base, src)
	err := MoveFileNoReplaceVerified(fs, src, dst, proof)
	require.ErrorContains(t, err, "open the claimed source")
	got, rerr := afero.ReadFile(base, src)
	require.NoError(t, rerr)
	assert.Equal(t, body, string(got))
	assertNoBoundResidue(t, base, "/")
}

func TestMoveFileNoReplaceVerifiedCrossDeviceMidStreamMutationRestores(t *testing.T) {
	base, src, dst, _ := verifyFixture(t)
	mutant := []byte(strings.Repeat("post-admission in-place rewrite ", 64))
	exdev := newExdevHookFS(base, dst)
	mut := &midStreamMutator{fs: base, body: mutant, quota: 2}
	fs := &verifyHookFS{Fs: exdev, open: func(name string) (afero.File, error) {
		if strings.Contains(name, ".vac.") {
			return mut.open(name)
		}
		return exdev.Open(name)
	}}
	proof, _ := verifyProofOf(t, base, src)
	err := MoveFileNoReplaceVerified(fs, src, dst, proof)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	assert.True(t, mut.mutated, "the replay really landed mid-stream")
	exists, _ := afero.Exists(base, dst)
	assert.False(t, exists, "the refused publish writes no destination")
	got, rerr := afero.ReadFile(base, src)
	require.NoError(t, rerr)
	assert.Equal(t, mutant, got, "the claim compensation restores the object onto the source name")
	assertNoBoundResidue(t, base, "/")
}

func TestMoveFileNoReplaceVerifiedCrossDeviceCleanupRefusalCompleted(t *testing.T) {
	base, src, dst, body := verifyFixture(t)
	exdev := newExdevHookFS(base, dst)
	fs := &verifyHookFS{Fs: exdev, openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
		if strings.Count(name, ".vac.") >= 2 {
			return nil, errors.New("terminal draw denied")
		}
		return exdev.OpenFile(name, flag, perm)
	}}
	proof, _ := verifyProofOf(t, base, src)
	installed, err := MoveFileNoReplaceVerifiedMode(fs, src, dst, proof, StagingFileMode())
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.NotNil(t, installed, "a completed publish must carry its bound identity even when source cleanup fails")
	_, observeErr := ObserveVerifiedInstall(base, dst, installed)
	require.NoError(t, observeErr)
	assert.False(t, PublishRefusal(err))
	got, rerr := afero.ReadFile(base, dst)
	require.NoError(t, rerr)
	assert.Equal(t, body, string(got), "the publish landed and stands")
	_, statErr := base.Stat(src)
	assert.True(t, os.IsNotExist(statErr), "the consumed source name stays vacant")
	claims := 0
	_ = afero.Walk(base, "/", func(path string, info os.FileInfo, werr error) error {
		if werr == nil && !info.IsDir() && strings.Contains(info.Name(), ".vac.") {
			claims++
			data, _ := afero.ReadFile(base, path)
			assert.Equal(t, body, string(data), "the admitted source stays recoverable at the claim name")
		}
		return nil
	})
	assert.Equal(t, 1, claims)
}

func TestCopyFileNoReplaceVerifiedSelfNoOp(t *testing.T) {
	fs, src, _, _ := verifyFixture(t)
	proof, _ := verifyProofOf(t, fs, src)
	require.NoError(t, CopyFileNoReplaceVerified(fs, src, src, proof))
	got, _ := afero.ReadFile(fs, src)
	assert.Equal(t, "admitted video bytes", string(got))
}

func TestCopyFileNoReplaceVerifiedMkdirFailure(t *testing.T) {
	base, src, dst, _ := verifyFixture(t)
	fs := &verifyHookFS{Fs: base, mkdirAll: func(name string, perm os.FileMode) error {
		return errors.New("mkdir denied")
	}}
	proof, _ := verifyProofOf(t, base, src)
	require.ErrorContains(t, CopyFileNoReplaceVerified(fs, src, dst, proof), "create destination directory")
}

func TestCopyFileNoReplaceVerifiedOpenFailure(t *testing.T) {
	base, src, dst, _ := verifyFixture(t)
	fs := &verifyHookFS{Fs: base, open: func(name string) (afero.File, error) {
		if filepath.Clean(name) == filepath.Clean(src) {
			return nil, errors.New("source open denied")
		}
		return base.Open(name)
	}}
	proof, _ := verifyProofOf(t, base, src)
	require.ErrorContains(t, CopyFileNoReplaceVerified(fs, src, dst, proof), "open source")
}

func TestCopyFileNoReplaceVerifiedHandleStatFailure(t *testing.T) {
	base, src, dst, _ := verifyFixture(t)
	fs := &verifyHookFS{Fs: base, open: func(name string) (afero.File, error) {
		fh, err := base.Open(name)
		if err == nil && filepath.Clean(name) == filepath.Clean(src) {
			return newStatFailFile(fh), nil
		}
		return fh, err
	}}
	proof, _ := verifyProofOf(t, base, src)
	require.ErrorContains(t, CopyFileNoReplaceVerified(fs, src, dst, proof), "inspect the open source handle")
}

func TestCopyFileNoReplaceVerifiedForeignSwapRefuses(t *testing.T) {
	base, src, dst, _ := verifyFixture(t)
	proof, _ := verifyProofOf(t, base, src)
	renameSwap(t, base, src, filepath.FromSlash("/in/replacement.bin"), []byte("foreign replacement — different length"))
	err := CopyFileNoReplaceVerified(base, src, dst, proof)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	assert.False(t, PublishRefusal(err))
	exists, _ := afero.Exists(base, dst)
	assert.False(t, exists, "the refused copy lands nothing")
	got, _ := afero.ReadFile(base, src)
	assert.Equal(t, "foreign replacement — different length", string(got), "the foreign entry is never touched")
	assertNoBoundResidue(t, base, "/")
}

func TestCoverCopyVerifiedInstall_MkdirAllFails(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/in/a.mp4", []byte("data"), 0o644))
	wrapped := &failFs{Fs: fs, failMkdirAll: "/out"}
	proof := func(src string, info os.FileInfo) error { return nil }
	_, err := CopyFileNoReplaceVerifiedInstall(wrapped, "/in/a.mp4", "/out/x.mp4", proof)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "verified copy: create destination directory")
}

func TestCoverCopyVerifiedInstall_OpenSourceFails(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/in/a.mp4", []byte("data"), 0o644))
	require.NoError(t, fs.MkdirAll("/out", 0o755))
	wrapped := &failFs{Fs: fs, failOpen: "/in/a.mp4"}
	proof := func(src string, info os.FileInfo) error { return nil }
	_, err := CopyFileNoReplaceVerifiedInstall(wrapped, "/in/a.mp4", "/out/x.mp4", proof)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "verified copy: open source")
}

func TestCoverCopyVerifiedInstall_SrcStatFails(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/in/a.mp4", []byte("data"), 0o644))
	require.NoError(t, fs.MkdirAll("/out", 0o755))
	statErr := errors.New("stat denied")
	wrapped := &hookFS{
		Fs: fs,
		open: func(name string) (afero.File, error) {
			f, err := fs.Open(name)
			if err != nil {
				return nil, err
			}
			if name == "/in/a.mp4" {
				return &hookFile{
					File: f,
					stat: func() (os.FileInfo, error) { return nil, statErr },
				}, nil
			}
			return f, nil
		},
	}
	proof := func(src string, info os.FileInfo) error { return nil }
	_, err := CopyFileNoReplaceVerifiedInstall(wrapped, "/in/a.mp4", "/out/x.mp4", proof)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "inspect the open source handle")
}

func TestCoverCopyVerifiedInstall_ProofRejectsHandle(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/in/a.mp4", []byte("data"), 0o644))
	require.NoError(t, fs.MkdirAll("/out", 0o755))
	proof := func(src string, info os.FileInfo) error { return errors.New("not our file") }
	_, err := CopyFileNoReplaceVerifiedInstall(fs, "/in/a.mp4", "/out/x.mp4", proof)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrTakeAsideForeign), "admission refusal surfaces the foreign take-aside class")
}
