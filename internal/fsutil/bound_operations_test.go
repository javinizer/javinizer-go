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
	fs, root := afero.NewOsFs(), filepath.Join(t.TempDir(), "stage")
	require.NoError(t, fs.MkdirAll(root, 0o755))
	owned := stubOSStat(t, root)
	dev, ino, strong := BoundObjectIdentity(fs, root, owned)
	require.True(t, strong)
	aside := root + ".retained"
	require.NoError(t, fs.Rename(root, aside))
	ad, ai, strong := BoundObjectIdentity(fs, aside, stubOSStat(t, aside))
	require.True(t, strong && dev == ad && ino == ai)
	require.NoError(t, fs.MkdirAll(root, 0o755))
	require.NoError(t, fs.Chtimes(root, owned.ModTime(), owned.ModTime()))
	foreign := stubOSStat(t, root)
	fd, fi, strong := BoundObjectIdentity(fs, root, foreign)
	require.True(t, strong && owned.Size() == foreign.Size() && owned.ModTime().Equal(foreign.ModTime()) && [2]uint64{dev, ino} != [2]uint64{fd, fi})
}

func TestVerifiedSourceProofFromBoundInstallIdentity_Refusals(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.ErrorContains(t, VerifiedSourceProofFromBoundInstallIdentity(fs, nil)("/anywhere/file.mkv", nil), "requires the identity its publish produced")
	require.NoError(t, afero.WriteFile(fs, "/installed.mkv", []byte("payload"), 0o644))
	info, err := fs.Stat("/installed.mkv")
	require.NoError(t, err)
	require.ErrorContains(t, VerifiedSourceProofFromBoundInstallIdentity(fs, NewWeakBoundInstallIdentity(info))("/installed.mkv", nil), "found no regular-file object")
	err = VerifiedSourceProofFromBoundInstallIdentity(fs, newBoundInstallIdentity(info, 4242, 987654, true))("/installed.mkv", info)
	assert.True(t, errors.Is(err, ErrPublishCompleted) && err != nil)
	assert.ErrorContains(t, err, "cannot re-derive the strong identity")
}

type openedProofOpaqueFile struct{ afero.File }

func TestBoundInstallProofUsesOpenedDescriptor(t *testing.T) {
	base, dir := afero.NewOsFs(), t.TempDir()
	own, foreign := filepath.Join(dir, "owned"), filepath.Join(dir, "foreign")
	writeFileOS(t, own, "owneddata", 0o600)
	writeFileOS(t, foreign, "foreign!!", 0o600)
	info := stubOSStat(t, own)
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
	require.ErrorIs(t, VerifiedSourceProofFromBoundInstallIdentity(base, installed, &openedProofOpaqueFile{File: f})(own, newSyslessInfo(cur)), ErrPublishCompleted)
}

func TestBoundRecoveryIdentity_AvailabilityAndStoredKey(t *testing.T) {
	var id *BoundInstallIdentity
	_, _, ok := id.ObjectIdentity()
	require.False(t, ok)
	_, _, ok = NewBoundInstallLinkIdentity(nil, "source").ObjectIdentity()
	require.False(t, ok)
	fs, p := afero.NewOsFs(), filepath.Join(t.TempDir(), "owned")
	writeFileOS(t, p, "data", 0o600)
	info := stubOSStat(t, p)
	id = NewObservedBoundInstallIdentity(fs, p, info)
	dev, ino, ok := id.ObjectIdentity()
	require.True(t, ok)
	require.NoError(t, fs.Rename(p, p+".saved"))
	writeFileOS(t, p, "data", 0o600)
	gd, gi, gok := id.ObjectIdentity()
	require.True(t, gok && [2]uint64{dev, ino} == [2]uint64{gd, gi})
	_, _, _ = NewWeakBoundInstallIdentity(info).ObjectIdentity()
}

func TestObserveVerifiedInstalledLink(t *testing.T) {
	base, dir := afero.NewOsFs(), t.TempDir()
	src, target := filepath.Join(dir, "source"), filepath.Join(dir, "link")
	writeFileOS(t, src, "own source", 0o600)
	if err := os.Symlink(src, target); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	info, err := os.Lstat(target)
	require.NoError(t, err)
	installed := NewBoundInstallLinkIdentity(nil, src)
	require.True(t, installed.FileInfo() == nil && NewBoundInstallLinkIdentity(nil, "") == nil && NewBoundInstallLinkIdentity(info, src) != nil)
	obs, err := ObserveVerifiedInstall(base, target, installed)
	require.True(t, err == nil && obs.Mode()&os.ModeSymlink != 0)
	limited := &hookLstaterFS{hookFS: hookFS{Fs: base}}
	_, err = ObserveVerifiedInstall(limited, target, installed)
	require.True(t, errors.Is(err, ErrPublishCompleted) && !errors.Is(err, ErrPublishSuccessorUnproven))
	fault := errors.New("injected readlink fault")
	_, err = ObserveVerifiedInstall(&hookLinkFS{hookLstaterFS: *limited, readlink: func(string) (string, error) { return "", fault }}, target, installed)
	require.True(t, errors.Is(err, fault) && errors.Is(err, ErrPublishCompleted))
	for _, replace := range []func(){
		func() { require.NoError(t, os.Symlink(src+".foreign", target)) },
		func() { writeFileOS(t, target, "foreign output", 0o600) },
	} {
		require.NoError(t, os.Remove(target))
		replace()
		_, err = ObserveVerifiedInstall(base, target, installed)
		require.True(t, errors.Is(err, ErrPublishSuccessorUnproven) && errors.Is(err, ErrPublishCompleted))
	}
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
	fs, root := afero.NewOsFs(), filepath.Join(t.TempDir(), "owned")
	writeFileOS(t, filepath.Join(root, "nested", "owned.bin"), "owned", 0o600)
	f, err := fs.Open(root)
	require.NoError(t, err)
	info, err := f.Stat()
	require.NoError(t, err)
	dev, ino, ok := streamedHandleIdentity(f, info)
	require.NoError(t, f.Close())
	require.True(t, ok)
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

func TestBoundDirectoryContentsAndRetainReplacement(t *testing.T) {
	t.Run("remove nested owned tree", func(t *testing.T) {
		fs, root, dev, ino := boundDirectoryFixture(t)
		require.NoError(t, removeDirectoryContentsBound(fs, root, dev, ino))
		entries, err := os.ReadDir(root)
		require.True(t, err == nil && len(entries) == 0)
	})
	t.Run("retains replacement after last proof", func(t *testing.T) {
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
				writeFileOS(t, filepath.Join(root, "nested", "foreign.bin"), "foreign nested bytes", 0o600)
				writeFileOS(t, filepath.Join(root, "foreign.bin"), "foreign root bytes", 0o600)
				swapped = true
			}
			return orig(pinned, child)
		}
		require.NoError(t, removeDirectoryContentsBound(fs, root, dev, ino))
		if blocked {
			entries, err := os.ReadDir(root)
			require.True(t, err == nil && len(entries) == 0)
			_, err = os.Stat(root + ".retained")
			require.ErrorIs(t, err, os.ErrNotExist)
			return
		}
		require.True(t, swapped && mustReadOS(t, filepath.Join(root, "foreign.bin")) == "foreign root bytes" && mustReadOS(t, filepath.Join(root, "nested", "foreign.bin")) == "foreign nested bytes")
		entries, err := os.ReadDir(root + ".retained")
		require.True(t, err == nil && len(entries) == 0)
	})
	t.Run("rejects wrong admission and missing root", func(t *testing.T) {
		fs, root, dev, ino := boundDirectoryFixture(t)
		require.ErrorIs(t, removeDirectoryContentsBound(fs, root, dev+1, ino), ErrTakeAsideForeign)
		require.Error(t, removeDirectoryContentsBound(fs, filepath.Join(root, "missing"), dev, ino))
		assert.Equal(t, "owned", mustReadOS(t, filepath.Join(root, "nested", "owned.bin")))
	})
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
			want := sentinel
			if point == "foreign descriptor" || point == "named identity" || point == "namespace identity" {
				want = ErrTakeAsideForeign
			}
			require.ErrorIs(t, err, want)
			assert.Equal(t, "owned", mustReadOS(t, filepath.Join(root, "nested", "owned.bin")))
		})
	}
}
