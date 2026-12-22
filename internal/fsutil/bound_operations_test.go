package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBoundObjectIdentityNativeDirectorySurvivesRename(t *testing.T) {
	fs := afero.NewOsFs()
	root := filepath.Join(t.TempDir(), "stage")
	require.NoError(t, fs.MkdirAll(root, 0o755))
	owned, err := fs.Stat(root)
	require.NoError(t, err)
	dev, ino, strong := BoundObjectIdentity(fs, root, owned)
	require.True(t, strong)
	aside := root + ".retained"
	require.NoError(t, fs.Rename(root, aside))
	asideInfo, err := fs.Stat(aside)
	require.NoError(t, err)
	ad, ai, strong := BoundObjectIdentity(fs, aside, asideInfo)
	require.True(t, strong)
	assert.Equal(t, [2]uint64{dev, ino}, [2]uint64{ad, ai})
	require.NoError(t, fs.MkdirAll(root, 0o755))
	require.NoError(t, fs.Chtimes(root, owned.ModTime(), owned.ModTime()))
	foreign, err := fs.Stat(root)
	require.NoError(t, err)
	assert.Equal(t, owned.Size(), foreign.Size())
	assert.Equal(t, owned.ModTime(), foreign.ModTime())
	fd, fi, strong := BoundObjectIdentity(fs, root, foreign)
	require.True(t, strong)
	assert.NotEqual(t, [2]uint64{dev, ino}, [2]uint64{fd, fi})
}

func TestVerifiedSourceProofFromBoundInstallIdentityRefusesNilIdentity(t *testing.T) {
	require.ErrorContains(t, VerifiedSourceProofFromBoundInstallIdentity(afero.NewMemMapFs(), nil)("/anywhere/file.mkv", nil), "requires the identity its publish produced")
}

func TestVerifiedSourceProofFromBoundInstallIdentityRefusesMissingObject(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/installed.mkv", []byte("payload"), 0o644))
	info, err := fs.Stat("/installed.mkv")
	require.NoError(t, err)
	require.ErrorContains(t, VerifiedSourceProofFromBoundInstallIdentity(fs, NewWeakBoundInstallIdentity(info))("/installed.mkv", nil), "found no regular-file object")
}

func TestVerifiedSourceProofFromBoundInstallIdentityFailsWhenStrongIdentityNotRederivable(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/installed.mkv", []byte("payload"), 0o644))
	info, err := fs.Stat("/installed.mkv")
	require.NoError(t, err)
	cur, err := fs.Stat("/installed.mkv")
	require.NoError(t, err)
	err = VerifiedSourceProofFromBoundInstallIdentity(fs, newBoundInstallIdentity(info, 4242, 987654, true))("/installed.mkv", cur)
	assert.ErrorIs(t, err, ErrPublishCompleted)
	assert.ErrorContains(t, err, "cannot re-derive the strong identity")
}

type openedProofOpaqueFile struct{ afero.File }

func TestBoundInstallProofUsesOpenedDescriptor(t *testing.T) {
	base, dir := afero.NewOsFs(), t.TempDir()
	own, foreign := filepath.Join(dir, "owned"), filepath.Join(dir, "foreign")
	require.NoError(t, afero.WriteFile(base, own, []byte("owneddata"), 0o600))
	require.NoError(t, afero.WriteFile(base, foreign, []byte("foreign!!"), 0o600))
	info, err := base.Stat(own)
	require.NoError(t, err)
	dev, ino, strong := BoundObjectIdentity(base, own, info)
	if !strong {
		t.Skip("native strong identity unavailable")
	}
	installed := newBoundInstallIdentity(info, dev, ino, strong)
	require.NoError(t, base.Chtimes(foreign, info.ModTime(), info.ModTime()))
	f, err := base.Open(own)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	cur, err := f.Stat()
	require.NoError(t, err)
	require.NoError(t, VerifiedSourceProofFromBoundInstallIdentity(base, installed, f)(own, cur))
	ff, err := base.Open(foreign)
	require.NoError(t, err)
	defer func() { _ = ff.Close() }()
	fi, err := ff.Stat()
	require.NoError(t, err)
	require.Error(t, VerifiedSourceProofFromBoundInstallIdentity(base, installed, ff)(own, fi))
	err = VerifiedSourceProofFromBoundInstallIdentity(base, installed, &openedProofOpaqueFile{File: f})(own, newSyslessInfo(cur))
	require.ErrorIs(t, err, ErrPublishCompleted)
}

func TestBoundRecoveryIdentityUnavailable(t *testing.T) {
	var id *BoundInstallIdentity
	_, _, ok := id.ObjectIdentity()
	require.False(t, ok)
	_, _, ok = NewBoundInstallLinkIdentity(nil, "source").ObjectIdentity()
	require.False(t, ok)
}

func TestBoundRecoveryIdentityUsesStoredKernelKey(t *testing.T) {
	fs := afero.NewOsFs()
	p := filepath.Join(t.TempDir(), "owned")
	require.NoError(t, afero.WriteFile(fs, p, []byte("data"), 0o600))
	info, err := fs.Stat(p)
	require.NoError(t, err)
	id := NewObservedBoundInstallIdentity(fs, p, info)
	dev, ino, ok := id.ObjectIdentity()
	require.True(t, ok)
	require.NoError(t, fs.Rename(p, p+".saved"))
	require.NoError(t, afero.WriteFile(fs, p, []byte("data"), 0o600))
	gd, gi, gok := id.ObjectIdentity()
	require.True(t, gok)
	require.Equal(t, [2]uint64{dev, ino}, [2]uint64{gd, gi})
	_, _, _ = NewWeakBoundInstallIdentity(info).ObjectIdentity()
}

func TestObserveVerifiedInstalledLink(t *testing.T) {
	base, dir := afero.NewOsFs(), t.TempDir()
	src, target := filepath.Join(dir, "source"), filepath.Join(dir, "link")
	require.NoError(t, afero.WriteFile(base, src, []byte("own source"), 0o600))
	if err := os.Symlink(src, target); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	info, err := os.Lstat(target)
	require.NoError(t, err)
	installed := NewBoundInstallLinkIdentity(nil, src)
	require.Nil(t, installed.FileInfo())
	require.Nil(t, NewBoundInstallLinkIdentity(nil, ""))
	require.NotNil(t, NewBoundInstallLinkIdentity(info, src))
	obs, err := ObserveVerifiedInstall(base, target, installed)
	require.NoError(t, err)
	require.NotZero(t, obs.Mode()&os.ModeSymlink)
	limited := &hookLstaterFS{hookFS: hookFS{Fs: base}}
	_, err = ObserveVerifiedInstall(limited, target, installed)
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.NotErrorIs(t, err, ErrPublishSuccessorUnproven)
	fault := errors.New("injected readlink fault")
	_, err = ObserveVerifiedInstall(&hookLinkFS{hookLstaterFS: *limited, readlink: func(string) (string, error) { return "", fault }}, target, installed)
	require.ErrorIs(t, err, fault)
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.NoError(t, os.Remove(target))
	require.NoError(t, os.Symlink(src+".foreign", target))
	_, err = ObserveVerifiedInstall(base, target, installed)
	require.ErrorIs(t, err, ErrPublishSuccessorUnproven)
	require.NoError(t, os.Remove(target))
	require.NoError(t, afero.WriteFile(base, target, []byte("foreign output"), 0o600))
	_, err = ObserveVerifiedInstall(base, target, installed)
	require.ErrorIs(t, err, ErrPublishSuccessorUnproven)
	require.ErrorIs(t, err, ErrPublishCompleted)
}

type boundDirectoryFaultRoot struct {
	boundDirectoryRootInterface
	openErr, statErr, readErr, removeErr error
	foreign                              string
}

func (r boundDirectoryFaultRoot) openDirectory() (afero.File, error) {
	if r.openErr != nil {
		return nil, r.openErr
	}
	if r.foreign != "" {
		return os.Open(r.foreign)
	}
	f, err := r.boundDirectoryRootInterface.openDirectory()
	if err != nil {
		return nil, err
	}
	return boundDirectoryFaultFile{File: f, statErr: r.statErr, readErr: r.readErr}, nil
}
func (r boundDirectoryFaultRoot) RemoveAll(p string) error {
	if r.removeErr != nil {
		return r.removeErr
	}
	return r.boundDirectoryRootInterface.RemoveAll(p)
}

type boundDirectoryFaultFile struct {
	afero.File
	statErr, readErr error
}

func (f boundDirectoryFaultFile) Fd() uintptr { return f.File.(interface{ Fd() uintptr }).Fd() }
func (f boundDirectoryFaultFile) Stat() (os.FileInfo, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	return f.File.Stat()
}
func (f boundDirectoryFaultFile) Readdirnames(c int) ([]string, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	return f.File.Readdirnames(c)
}

func boundDirectoryFixture(t *testing.T) (afero.Fs, string, uint64, uint64) {
	t.Helper()
	fs := afero.NewOsFs()
	root := filepath.Join(t.TempDir(), "owned")
	require.NoError(t, fs.MkdirAll(filepath.Join(root, "nested"), 0o700))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(root, "nested", "owned.bin"), []byte("owned"), 0o600))
	f, err := fs.Open(root)
	require.NoError(t, err)
	info, err := f.Stat()
	require.NoError(t, err)
	dev, ino, ok := streamedHandleIdentity(f, info)
	require.True(t, ok)
	require.NoError(t, f.Close())
	return fs, root, dev, ino
}

func TestAferoRemoveAllBoundDirectory(t *testing.T) {
	for _, mode := range []string{"success", "wrong identity", "lookup refusal", "successor", "remove refusal"} {
		t.Run(mode, func(t *testing.T) {
			base, root, dev, ino := boundDirectoryFixture(t)
			lookups := 0
			fs := &hookLstaterFS{
				hookFS: hookFS{Fs: base, remove: func(p string) error {
					if p == root && mode == "remove refusal" {
						return errors.New("final remove refused")
					}
					return base.Remove(p)
				}},
				lstat: func(p string) (os.FileInfo, bool, error) {
					if p == root {
						if lookups++; lookups == 2 {
							if mode == "lookup refusal" {
								return nil, false, errors.New("final lookup refused")
							}
							if mode == "successor" {
								if err := base.Rename(p, p+".retained"); err != nil {
									return nil, false, err
								}
								if err := base.MkdirAll(p, 0o700); err != nil {
									return nil, false, err
								}
								if err := afero.WriteFile(base, filepath.Join(p, "foreign.bin"), []byte("foreign"), 0o600); err != nil {
									return nil, false, err
								}
							}
						}
					}
					info, err := base.Stat(p)
					return info, false, err
				},
			}
			if mode == "wrong identity" {
				dev++
			}
			err := AferoRemoveAll(fs, root, [2]uint64{dev, ino})
			if mode == "success" {
				require.NoError(t, err)
				_, serr := base.Stat(root)
				require.ErrorIs(t, serr, os.ErrNotExist)
				return
			}
			require.Error(t, err)
			switch mode {
			case "wrong identity":
				require.ErrorIs(t, err, ErrTakeAsideForeign)
				assert.Equal(t, []byte("owned"), mustReadBytes(t, base, filepath.Join(root, "nested", "owned.bin")))
			case "successor":
				require.ErrorIs(t, err, ErrTakeAsideForeign)
				assert.Equal(t, []byte("foreign"), mustReadBytes(t, base, filepath.Join(root, "foreign.bin")))
			case "lookup refusal":
				require.ErrorContains(t, err, "final lookup refused")
			case "remove refusal":
				require.ErrorContains(t, err, "final remove refused")
			}
			_, serr := base.Stat(root)
			require.NoError(t, serr)
		})
	}
}

func TestBoundDirectoryContentsRemoveNestedOwnedTree(t *testing.T) {
	fs, root, dev, ino := boundDirectoryFixture(t)
	require.NoError(t, removeDirectoryContentsBound(fs, root, dev, ino))
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestBoundDirectoryRetainsReplacementAfterLastProof(t *testing.T) {
	fs, root, dev, ino := boundDirectoryFixture(t)
	orig := removeBoundDirectoryChild
	t.Cleanup(func() { removeBoundDirectoryChild = orig })
	swapped, blocked := false, false
	removeBoundDirectoryChild = func(pinned boundDirectoryRootInterface, child string) error {
		if !swapped {
			if err := fs.Rename(root, root+".retained"); err != nil {
				require.Equal(t, "windows", runtime.GOOS)
				require.ErrorIs(t, err, syscall.Errno(32))
				blocked = true
				return orig(pinned, child)
			}
			require.NoError(t, fs.MkdirAll(filepath.Join(root, "nested"), 0o700))
			require.NoError(t, afero.WriteFile(fs, filepath.Join(root, "nested", "foreign.bin"), []byte("foreign nested bytes"), 0o600))
			require.NoError(t, afero.WriteFile(fs, filepath.Join(root, "foreign.bin"), []byte("foreign root bytes"), 0o600))
			swapped = true
		}
		return orig(pinned, child)
	}
	require.NoError(t, removeDirectoryContentsBound(fs, root, dev, ino))
	if blocked {
		entries, err := os.ReadDir(root)
		require.NoError(t, err)
		assert.Empty(t, entries)
		_, err = os.Stat(root + ".retained")
		require.ErrorIs(t, err, os.ErrNotExist)
		return
	}
	require.True(t, swapped)
	for name, want := range map[string]string{"foreign.bin": "foreign root bytes", filepath.Join("nested", "foreign.bin"): "foreign nested bytes"} {
		assert.Equal(t, []byte(want), mustReadBytes(t, fs, filepath.Join(root, name)))
	}
	entries, err := os.ReadDir(root + ".retained")
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestBoundDirectoryRejectsWrongAdmissionAndMissingRoot(t *testing.T) {
	fs, root, dev, ino := boundDirectoryFixture(t)
	require.ErrorIs(t, removeDirectoryContentsBound(fs, root, dev+1, ino), ErrTakeAsideForeign)
	require.Error(t, removeDirectoryContentsBound(fs, filepath.Join(root, "missing"), dev, ino))
	assert.Equal(t, []byte("owned"), mustReadBytes(t, fs, filepath.Join(root, "nested", "owned.bin")))
}

func TestBoundDirectoryCapabilityFaultsRetainOwnedTree(t *testing.T) {
	orig := openBoundDirectoryRoot
	defer func() { openBoundDirectoryRoot = orig }()
	for _, point := range []string{"directory open", "directory stat", "foreign descriptor", "named open", "named stat", "named identity", "namespace lookup", "namespace identity", "directory read", "child remove"} {
		t.Run(point, func(t *testing.T) {
			base, root, dev, ino := boundDirectoryFixture(t)
			foreign := filepath.Join(t.TempDir(), "foreign")
			require.NoError(t, base.MkdirAll(foreign, 0o700))
			sentinel := errors.New("capability refused " + point)
			fs := &hookLstaterFS{hookFS: hookFS{Fs: base}}
			openBoundDirectoryRoot = func(p string) (boundDirectoryRootInterface, error) {
				raw, err := orig(p)
				if err != nil {
					return nil, err
				}
				fault := boundDirectoryFaultRoot{boundDirectoryRootInterface: raw}
				switch point {
				case "directory open":
					fault.openErr = sentinel
				case "directory stat":
					fault.statErr = sentinel
				case "foreign descriptor":
					fault.foreign = foreign
				case "directory read":
					fault.readErr = sentinel
				case "child remove":
					fault.removeErr = sentinel
				}
				return fault, nil
			}
			switch point {
			case "named open":
				fs.open = func(string) (afero.File, error) { return nil, sentinel }
			case "named stat":
				fs.open = func(p string) (afero.File, error) {
					f, err := base.Open(p)
					return boundDirectoryFaultFile{File: f, statErr: sentinel}, err
				}
			case "named identity":
				fs.open = func(string) (afero.File, error) { return base.Open(foreign) }
			case "namespace lookup":
				fs.lstat = func(string) (os.FileInfo, bool, error) { return nil, false, sentinel }
			case "namespace identity":
				fs.lstat = func(p string) (os.FileInfo, bool, error) {
					info, err := base.Stat(p)
					return newSyslessInfo(info), false, err
				}
			}
			err := removeDirectoryContentsBound(fs, root, dev, ino)
			require.Error(t, err)
			if point == "foreign descriptor" || point == "named identity" || point == "namespace identity" {
				require.ErrorIs(t, err, ErrTakeAsideForeign)
			} else {
				require.ErrorIs(t, err, sentinel)
			}
			assert.Equal(t, []byte("owned"), mustReadBytes(t, base, filepath.Join(root, "nested", "owned.bin")))
		})
	}
}
