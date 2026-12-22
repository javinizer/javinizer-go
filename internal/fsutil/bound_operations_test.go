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
	ownedInfo, err := fs.Stat(root)
	require.NoError(t, err)
	device, inode, strong := BoundObjectIdentity(fs, root, ownedInfo)
	require.True(t, strong, "native directory identity must not fall back to timestamps")
	aside := root + ".retained"
	require.NoError(t, fs.Rename(root, aside))
	asideInfo, err := fs.Stat(aside)
	require.NoError(t, err)
	asideDevice, asideInode, strong := BoundObjectIdentity(fs, aside, asideInfo)
	require.True(t, strong)
	assert.Equal(t, [2]uint64{device, inode}, [2]uint64{asideDevice, asideInode})
	require.NoError(t, fs.MkdirAll(root, os.FileMode(0o755)))
	require.NoError(t, fs.Chtimes(root, ownedInfo.ModTime(), ownedInfo.ModTime()))
	foreignInfo, err := fs.Stat(root)
	require.NoError(t, err)
	assert.Equal(t, ownedInfo.Size(), foreignInfo.Size())
	assert.Equal(t, ownedInfo.ModTime(), foreignInfo.ModTime())
	foreignDevice, foreignInode, strong := BoundObjectIdentity(fs, root, foreignInfo)
	require.True(t, strong)
	assert.NotEqual(t, [2]uint64{device, inode}, [2]uint64{foreignDevice, foreignInode})
}

func TestVerifiedSourceProofFromBoundInstallIdentityRefusesNilIdentity(t *testing.T) {
	proof := VerifiedSourceProofFromBoundInstallIdentity(afero.NewMemMapFs(), nil)
	require.NotNil(t, proof)
	err := proof("/anywhere/file.mkv", nil)
	require.ErrorContains(t, err, "requires the identity its publish produced")
}

func TestVerifiedSourceProofFromBoundInstallIdentityRefusesMissingObject(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/installed.mkv", []byte("payload"), 0o644))
	info, err := fs.Stat("/installed.mkv")
	require.NoError(t, err)
	installed := NewWeakBoundInstallIdentity(info)
	require.NotNil(t, installed)

	proof := VerifiedSourceProofFromBoundInstallIdentity(fs, installed)
	require.ErrorContains(t, proof("/installed.mkv", nil), "found no regular-file object")
}

func TestVerifiedSourceProofFromBoundInstallIdentityFailsWhenStrongIdentityNotRederivable(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/installed.mkv", []byte("payload"), 0o644))
	info, err := fs.Stat("/installed.mkv")
	require.NoError(t, err)
	installed := newBoundInstallIdentity(info, 4242, 987654, true)
	require.NotNil(t, installed)

	proof := VerifiedSourceProofFromBoundInstallIdentity(fs, installed)
	cur, err := fs.Stat("/installed.mkv")
	require.NoError(t, err)
	err = proof("/installed.mkv", cur)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrPublishCompleted))
	assert.ErrorContains(t, err, "cannot re-derive the strong identity")
}

type openedProofOpaqueFile struct{ afero.File }
type openedProofOpaqueInfo struct{ os.FileInfo }

func (openedProofOpaqueInfo) Sys() interface{} { return nil }

func TestBoundInstallProofUsesOpenedDescriptor(t *testing.T) {
	base := afero.NewOsFs()
	dir := t.TempDir()
	own, foreign := filepath.Join(dir, "owned"), filepath.Join(dir, "foreign")
	require.NoError(t, afero.WriteFile(base, own, []byte("owneddata"), 0o600))
	require.NoError(t, afero.WriteFile(base, foreign, []byte("foreign!!"), 0o600))
	info, err := base.Stat(own)
	require.NoError(t, err)
	device, inode, strong := BoundObjectIdentity(base, own, info)
	if !strong {
		t.Skip("native strong identity unavailable")
	}
	installed := newBoundInstallIdentity(info, device, inode, strong)
	require.NoError(t, base.Chtimes(foreign, info.ModTime(), info.ModTime()))
	file, err := base.Open(own)
	require.NoError(t, err)
	defer func() { _ = file.Close() }()
	current, err := file.Stat()
	require.NoError(t, err)
	require.NoError(t, VerifiedSourceProofFromBoundInstallIdentity(base, installed, file)(own, current))
	foreignFile, err := base.Open(foreign)
	require.NoError(t, err)
	defer func() { _ = foreignFile.Close() }()
	foreignInfo, err := foreignFile.Stat()
	require.NoError(t, err)
	require.Error(t, VerifiedSourceProofFromBoundInstallIdentity(base, installed, foreignFile)(own, foreignInfo))
	opaque := &openedProofOpaqueFile{File: file}
	err = VerifiedSourceProofFromBoundInstallIdentity(base, installed, opaque)(own, openedProofOpaqueInfo{FileInfo: current})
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
	path := filepath.Join(t.TempDir(), "owned")
	require.NoError(t, afero.WriteFile(fs, path, []byte("data"), 0600))
	info, err := fs.Stat(path)
	require.NoError(t, err)
	id := NewObservedBoundInstallIdentity(fs, path, info)
	dev, ino, ok := id.ObjectIdentity()
	require.True(t, ok)
	require.NoError(t, fs.Rename(path, path+".saved"))
	require.NoError(t, afero.WriteFile(fs, path, []byte("data"), 0600))
	gotDev, gotIno, gotOK := id.ObjectIdentity()
	require.True(t, gotOK)
	require.Equal(t, dev, gotDev)
	require.Equal(t, ino, gotIno)
	weak := NewWeakBoundInstallIdentity(info)
	_, _, _ = weak.ObjectIdentity()
}

type boundLinkLstatOnlyFS struct{ afero.Fs }

func (f *boundLinkLstatOnlyFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	return f.Fs.(afero.Lstater).LstatIfPossible(path)
}

type boundLinkReadErrorFS struct {
	*boundLinkLstatOnlyFS
	err error
}

func (f *boundLinkReadErrorFS) ReadlinkIfPossible(string) (string, error) { return "", f.err }

func TestObserveVerifiedInstalledLink(t *testing.T) {
	base := afero.NewOsFs()
	dir := t.TempDir()
	source, target := filepath.Join(dir, "source"), filepath.Join(dir, "link")
	require.NoError(t, afero.WriteFile(base, source, []byte("own source"), 0o600))
	if err := os.Symlink(source, target); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	info, err := os.Lstat(target)
	require.NoError(t, err)
	installed := NewBoundInstallLinkIdentity(nil, source)
	require.Nil(t, installed.FileInfo())
	require.Nil(t, NewBoundInstallLinkIdentity(nil, ""))
	require.NotNil(t, NewBoundInstallLinkIdentity(info, source))
	observed, err := ObserveVerifiedInstall(base, target, installed)
	require.NoError(t, err)
	require.NotNil(t, observed)
	require.NotZero(t, observed.Mode()&os.ModeSymlink)

	limited := &boundLinkLstatOnlyFS{Fs: base}
	_, err = ObserveVerifiedInstall(limited, target, installed)
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.NotErrorIs(t, err, ErrPublishSuccessorUnproven)
	fault := errors.New("injected readlink fault")
	_, err = ObserveVerifiedInstall(&boundLinkReadErrorFS{boundLinkLstatOnlyFS: limited, err: fault}, target, installed)
	require.ErrorIs(t, err, fault)
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.NoError(t, os.Remove(target))
	require.NoError(t, os.Symlink(source+".foreign", target))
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
	openErr   error
	statErr   error
	readErr   error
	removeErr error
	foreign   string
}

func (r boundDirectoryFaultRoot) openDirectory() (afero.File, error) {
	if r.openErr != nil {
		return nil, r.openErr
	}
	if r.foreign != "" {
		return os.Open(r.foreign)
	}
	file, err := r.boundDirectoryRootInterface.openDirectory()
	if err != nil {
		return nil, err
	}
	return boundDirectoryFaultFile{File: file, statErr: r.statErr, readErr: r.readErr}, nil
}

func (r boundDirectoryFaultRoot) RemoveAll(path string) error {
	if r.removeErr != nil {
		return r.removeErr
	}
	return r.boundDirectoryRootInterface.RemoveAll(path)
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
func (f boundDirectoryFaultFile) Readdirnames(count int) ([]string, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	return f.File.Readdirnames(count)
}

func boundDirectoryFixture(t *testing.T) (afero.Fs, string, uint64, uint64) {
	t.Helper()
	fs := afero.NewOsFs()
	root := filepath.Join(t.TempDir(), "owned")
	require.NoError(t, fs.MkdirAll(filepath.Join(root, "nested"), 0o700))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(root, "nested", "owned.bin"), []byte("owned"), 0o600))
	file, err := fs.Open(root)
	require.NoError(t, err)
	info, err := file.Stat()
	require.NoError(t, err)
	dev, ino, ok := streamedHandleIdentity(file, info)
	require.True(t, ok)
	require.NoError(t, file.Close())
	return fs, root, dev, ino
}

type finalBoundDirectoryFS struct {
	afero.Fs
	root    string
	mode    string
	lookups int
}

func (f *finalBoundDirectoryFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	if path == f.root {
		f.lookups++
		if f.lookups == 2 {
			if f.mode == "lookup refusal" {
				return nil, false, errors.New("final lookup refused")
			}
			if f.mode == "successor" {
				if err := f.Fs.Rename(path, path+".retained"); err != nil {
					return nil, false, err
				}
				if err := f.Fs.MkdirAll(path, 0o700); err != nil {
					return nil, false, err
				}
				if err := afero.WriteFile(f.Fs, filepath.Join(path, "foreign.bin"), []byte("foreign"), 0o600); err != nil {
					return nil, false, err
				}
			}
		}
	}
	info, err := f.Fs.Stat(path)
	return info, false, err
}

func (f *finalBoundDirectoryFS) Remove(path string) error {
	if path == f.root && f.mode == "remove refusal" {
		return errors.New("final remove refused")
	}
	return f.Fs.Remove(path)
}

func TestAferoRemoveAllBoundDirectory(t *testing.T) {
	for _, mode := range []string{"success", "wrong identity", "lookup refusal", "successor", "remove refusal"} {
		t.Run(mode, func(t *testing.T) {
			base, root, dev, ino := boundDirectoryFixture(t)
			fs := &finalBoundDirectoryFS{Fs: base, root: root, mode: mode}
			if mode == "wrong identity" {
				dev++
			}
			err := AferoRemoveAll(fs, root, [2]uint64{dev, ino})
			if mode == "success" {
				require.NoError(t, err)
				_, statErr := base.Stat(root)
				require.ErrorIs(t, statErr, os.ErrNotExist)
				return
			}
			require.Error(t, err)
			switch mode {
			case "wrong identity":
				require.ErrorIs(t, err, ErrTakeAsideForeign)
				body, readErr := afero.ReadFile(base, filepath.Join(root, "nested", "owned.bin"))
				require.NoError(t, readErr)
				assert.Equal(t, "owned", string(body))
			case "successor":
				require.ErrorIs(t, err, ErrTakeAsideForeign)
				body, readErr := afero.ReadFile(base, filepath.Join(root, "foreign.bin"))
				require.NoError(t, readErr)
				assert.Equal(t, "foreign", string(body))
			case "lookup refusal":
				require.ErrorContains(t, err, "final lookup refused")
			case "remove refusal":
				require.ErrorContains(t, err, "final remove refused")
			}
			_, statErr := base.Stat(root)
			require.NoError(t, statErr)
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
	original := removeBoundDirectoryChild
	t.Cleanup(func() { removeBoundDirectoryChild = original })
	swapped := false
	blocked := false
	removeBoundDirectoryChild = func(pinned boundDirectoryRootInterface, child string) error {
		if !swapped {
			if err := fs.Rename(root, root+".retained"); err != nil {
				require.Equal(t, "windows", runtime.GOOS)
				require.ErrorIs(t, err, syscall.Errno(32))
				blocked = true
				return original(pinned, child)
			}
			require.NoError(t, fs.MkdirAll(filepath.Join(root, "nested"), 0o700))
			require.NoError(t, afero.WriteFile(fs, filepath.Join(root, "nested", "foreign.bin"), []byte("foreign nested bytes"), 0o600))
			require.NoError(t, afero.WriteFile(fs, filepath.Join(root, "foreign.bin"), []byte("foreign root bytes"), 0o600))
			swapped = true
		}
		return original(pinned, child)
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
		body, err := afero.ReadFile(fs, filepath.Join(root, name))
		require.NoError(t, err)
		assert.Equal(t, want, string(body))
	}
	entries, err := os.ReadDir(root + ".retained")
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestBoundDirectoryRejectsWrongAdmissionAndMissingRoot(t *testing.T) {
	fs, root, dev, ino := boundDirectoryFixture(t)
	require.ErrorIs(t, removeDirectoryContentsBound(fs, root, dev+1, ino), ErrTakeAsideForeign)
	require.Error(t, removeDirectoryContentsBound(fs, filepath.Join(root, "missing"), dev, ino))
	body, err := afero.ReadFile(fs, filepath.Join(root, "nested", "owned.bin"))
	require.NoError(t, err)
	assert.Equal(t, "owned", string(body))
}

func TestBoundDirectoryCapabilityFaultsRetainOwnedTree(t *testing.T) {
	original := openBoundDirectoryRoot
	defer func() { openBoundDirectoryRoot = original }()
	for _, point := range []string{"directory open", "directory stat", "foreign descriptor", "named open", "named stat", "named identity", "namespace lookup", "namespace identity", "directory read", "child remove"} {
		t.Run(point, func(t *testing.T) {
			base, root, dev, ino := boundDirectoryFixture(t)
			foreign := filepath.Join(t.TempDir(), "foreign")
			require.NoError(t, base.MkdirAll(foreign, 0o700))
			sentinel := errors.New("capability refused " + point)
			fs := &verifyHookFS{Fs: base}
			openBoundDirectoryRoot = func(path string) (boundDirectoryRootInterface, error) {
				raw, err := original(path)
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
				fs.open = func(path string) (afero.File, error) {
					file, err := base.Open(path)
					return boundDirectoryFaultFile{File: file, statErr: sentinel}, err
				}
			case "named identity":
				fs.open = func(string) (afero.File, error) { return base.Open(foreign) }
			case "namespace lookup":
				fs.lstat = func(string) (os.FileInfo, bool, error) { return nil, false, sentinel }
			case "namespace identity":
				fs.lstat = func(path string) (os.FileInfo, bool, error) {
					info, err := base.Stat(path)
					return syslessInfo{info}, false, err
				}
			}
			err := removeDirectoryContentsBound(fs, root, dev, ino)
			require.Error(t, err)
			if point == "foreign descriptor" || point == "named identity" || point == "namespace identity" {
				require.ErrorIs(t, err, ErrTakeAsideForeign)
			} else {
				require.ErrorIs(t, err, sentinel)
			}
			body, err := afero.ReadFile(base, filepath.Join(root, "nested", "owned.bin"))
			require.NoError(t, err)
			assert.Equal(t, "owned", string(body))
		})
	}
}
