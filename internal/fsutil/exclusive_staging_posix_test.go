//go:build !windows

package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

var errChmodInject = errors.New("injected handle chmod failure")

func swapChmodSeam(t *testing.T, plant func(name string)) {
	t.Helper()
	oldMask := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(oldMask) })
	prev := stagedHandleChmod
	stagedHandleChmod = func(f *os.File, _ os.FileMode) error {
		if plant != nil {
			plant(f.Name())
		}
		return errChmodInject
	}
	t.Cleanup(func() { stagedHandleChmod = prev })
}

func denyStagingChmod(t *testing.T) *int {
	t.Helper()
	calls := new(int)
	old := stagedHandleChmod
	stagedHandleChmod = func(f *os.File, _ os.FileMode) error {
		*calls++
		return &os.PathError{Op: "chmod", Path: f.Name(), Err: syscall.EPERM}
	}
	t.Cleanup(func() { stagedHandleChmod = old })
	return calls
}

func stagePOSIXFile(t *testing.T, fs afero.Fs, dir, suffix string) (string, afero.File) {
	t.Helper()
	staged, fh, err := CreateExclusiveStagingFile(fs, filepath.Join(dir, "poster.jpg"), suffix, 3, 0o640)
	require.NoError(t, err)
	_, err = fh.Write([]byte("staged bytes"))
	require.NoError(t, err)
	return staged, fh
}

func TestCreateExclusiveStagingFile_CleanupAndModeSeam(t *testing.T) {
	t.Run("unsubstituted removed", func(t *testing.T) {
		fs, dir := afero.NewOsFs(), t.TempDir()
		swapChmodSeam(t, nil)
		staged, file, err := CreateExclusiveStagingFile(fs, filepath.Join(dir, "poster.jpg"), ".rstr", 1, 0o666)
		require.ErrorIs(t, err, errChmodInject)
		require.Empty(t, staged)
		require.Nil(t, file)
		entries, _ := os.ReadDir(dir)
		require.Empty(t, entries)
	})
	t.Run("substitute preserved", func(t *testing.T) {
		fs, dir := afero.NewOsFs(), t.TempDir()
		dest := filepath.Join(dir, "poster.jpg")
		staged := dest + ".rstr.1"
		swapChmodSeam(t, func(name string) {
			require.NoError(t, os.Rename(name, name+".hidden"))
			writeFileOS(t, name, "foreign planted substitute", 0o644)
		})
		_, file, err := CreateExclusiveStagingFile(fs, dest, ".rstr", 1, 0o666)
		require.ErrorIs(t, err, errChmodInject)
		require.Nil(t, file)
		require.Equal(t, "foreign planted substitute", mustReadOS(t, staged))
	})
	t.Run("vacated name touches nothing", func(t *testing.T) {
		fs, dir := afero.NewOsFs(), t.TempDir()
		dest := filepath.Join(dir, "poster.jpg")
		swapChmodSeam(t, func(name string) { require.NoError(t, os.Rename(name, name+".hidden")) })
		_, _, err := CreateExclusiveStagingFile(fs, dest, ".rstr", 1, 0o666)
		require.ErrorIs(t, err, errChmodInject)
		entries, _ := os.ReadDir(dir)
		require.Len(t, entries, 1)
	})
	t.Run("mode asserted through handle seam and umask", func(t *testing.T) {
		old := syscall.Umask(0o077)
		t.Cleanup(func() { syscall.Umask(old) })
		fs, dir := afero.NewOsFs(), t.TempDir()
		var gotFD uintptr
		var gotMode os.FileMode
		prev := stagedHandleChmod
		stagedHandleChmod = func(f *os.File, mode os.FileMode) error {
			gotFD, gotMode = f.Fd(), mode
			return prev(f, mode)
		}
		t.Cleanup(func() { stagedHandleChmod = prev })
		staged, fh, err := CreateExclusiveStagingFile(fs, filepath.Join(dir, "poster.jpg"), ".rstr", 1, 0o666)
		require.NoError(t, err)
		defer func() { _ = fh.Close() }()
		require.Equal(t, fh.(*os.File).Fd(), gotFD)
		require.Equal(t, os.FileMode(0o666), gotMode)
		require.Equal(t, os.FileMode(0o666), stubOSStat(t, staged).Mode().Perm())
	})
	t.Run("mode restore failure cleans up", func(t *testing.T) {
		old := syscall.Umask(0o077)
		t.Cleanup(func() { syscall.Umask(old) })
		base, dir := afero.NewOsFs(), t.TempDir()
		fs := &hookFS{Fs: base, chmod: func(string, os.FileMode) error { return errors.New("injected chmod failure") }}
		dest := filepath.Join(dir, "poster.jpg")
		_, _, err := CreateExclusiveStagingFile(fs, dest, ".rstr", 1, 0o666)
		require.ErrorContains(t, err, "apply exclusive staging mode")
		entries, _ := os.ReadDir(dir)
		require.Empty(t, entries)
	})
	t.Run("best effort and ACL mode refusal", func(t *testing.T) {
		old := syscall.Umask(0o022)
		t.Cleanup(func() { syscall.Umask(old) })
		calls := denyStagingChmod(t)
		fs := afero.NewOsFs()
		for _, mode := range []os.FileMode{0o600, 0o640, 0o644} {
			path, file, err := CreateExclusiveStagingFile(fs, filepath.Join(t.TempDir(), "marker"), ".tmp", 0, mode)
			require.NoError(t, err)
			require.NoError(t, VerifyStagedIdentity(fs, path, file))
			_ = file.Close()
		}
		require.Zero(t, *calls)
		path, file, err := CreateExclusiveStagingFileModeBestEffort(fs, filepath.Join(t.TempDir(), "marker"), ".tmp", 0, 0o666)
		require.NoError(t, err)
		require.Equal(t, 1, *calls)
		require.NoError(t, VerifyStagedIdentity(fs, path, file))
		_ = file.Close()
		_, _, err = CreateExclusiveStagingFile(fs, filepath.Join(t.TempDir(), "media"), ".tmp", 0, 0o666)
		require.ErrorIs(t, err, syscall.EPERM)
	})
}

func TestCloseStaged_HandleTailAndErrors(t *testing.T) {
	ancient := time.Unix(946684800, 0)
	t.Run("end to end handle tail publishes", func(t *testing.T) {
		fs, dir := afero.NewOsFs(), t.TempDir()
		source := filepath.Join(dir, "poster.jpg.dlbak")
		writeFileOS(t, source, "restored", 0o600)
		dest := filepath.Join(dir, "poster.jpg")
		staged, fh, err := CreateExclusiveStagingFile(fs, dest, ".rstr", 9, 0o640)
		require.NoError(t, err)
		_, err = fh.Write([]byte("restored"))
		require.NoError(t, err)
		RestoreStagingOwnership(fs, fh, stubOSStat(t, source))
		require.NoError(t, VerifyStagedIdentity(fs, staged, fh))
		require.NoError(t, CloseStaged(fs, staged, fh, ancient, ancient, true))
		require.NoError(t, PublishNoReplace(fs, staged, dest))
		require.Equal(t, "restored", mustReadOS(t, dest))
		require.Equal(t, ancient.Unix(), stubOSStat(t, dest).ModTime().Unix())
	})
	t.Run("times error, ENOSYS fallback, close raw error, render", func(t *testing.T) {
		inner := errors.New("times wedged")
		e := &StagingTimesError{Staged: "/x/s", Err: inner}
		require.Equal(t, "apply staged times for /x/s: times wedged", e.Error())
		require.ErrorIs(t, e, inner)

		fs := afero.NewOsFs()
		stubHandleChtimes(t, func(uintptr, time.Time, time.Time) error { return inner })
		s1, fh1 := stagePOSIXFile(t, fs, t.TempDir(), ".rstr")
		err := CloseStaged(fs, s1, fh1, ancient, ancient, true)
		var timesErr *StagingTimesError
		require.ErrorAs(t, err, &timesErr)
		require.ErrorIs(t, err, inner)

		stubHandleChtimes(t, func(uintptr, time.Time, time.Time) error { return syscall.ENOSYS })
		s2, fh2 := stagePOSIXFile(t, fs, t.TempDir(), ".rstr")
		require.NoError(t, CloseStaged(fs, s2, fh2, ancient, ancient, true))
		require.Equal(t, ancient.Unix(), stubOSStat(t, s2).ModTime().Unix())

		s3, fh3 := stagePOSIXFile(t, fs, t.TempDir(), ".rstr")
		require.NoError(t, fh3.Close())
		cerr := CloseStaged(fs, s3, fh3, ancient, ancient, false)
		require.Error(t, cerr)
		require.NotErrorAs(t, cerr, &timesErr)
	})
}

func TestVerifyStagedIdentity_AndACLProof(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	staged, fh := stagePOSIXFile(t, fs, dir, ".rstr")
	require.NoError(t, VerifyStagedIdentity(fs, staged, fh))
	_ = fh.Close()

	victim := filepath.Join(dir, "victim.txt")
	writeFileOS(t, victim, "victim", 0o600)
	s2, fh2 := stagePOSIXFile(t, fs, t.TempDir(), ".rstr")
	defer func() { _ = fh2.Close() }()
	require.NoError(t, os.Rename(s2, s2+".away"))
	require.NoError(t, os.Symlink(victim, s2))
	require.ErrorIs(t, VerifyStagedIdentity(fs, s2, fh2), ErrStagedIdentityMismatch)

	s3, fh3 := stagePOSIXFile(t, fs, t.TempDir(), ".dlrstr")
	defer func() { _ = fh3.Close() }()
	require.NoError(t, os.Rename(s3, s3+".away"))
	writeFileOS(t, s3, "foreign", 0o644)
	require.ErrorIs(t, VerifyStagedIdentity(fs, s3, fh3), ErrStagedIdentityMismatch)

	s4, fh4 := stagePOSIXFile(t, fs, t.TempDir(), ".rstr")
	defer func() { _ = fh4.Close() }()
	require.NoError(t, os.Rename(s4, s4+".away"))
	err := VerifyStagedIdentity(fs, s4, fh4)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NotErrorIs(t, err, ErrStagedIdentityMismatch)

	mem := afero.NewMemMapFs()
	require.NoError(t, mem.MkdirAll("/out/ident", 0o755))
	sm, fhm := stagePOSIXFile(t, mem, "/out/ident", ".rstr")
	defer func() { _ = fhm.Close() }()
	require.NoError(t, mem.Rename(sm, sm+".away"))
	require.NoError(t, VerifyStagedIdentity(mem, sm, fhm))

	calls := denyStagingChmod(t)
	root := t.TempDir()
	path := filepath.Join(root, "stage")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	require.NoError(t, err)
	t.Cleanup(func() { _ = file.Close() })
	require.NoError(t, os.Rename(path, path+".owned"))
	v2 := filepath.Join(root, "v2")
	writeFileOS(t, v2, "foreign bytes", 0o600)
	require.NoError(t, os.Chmod(v2, 0o644))
	require.NoError(t, os.Symlink(v2, path))
	require.NoError(t, restoreStagingMode(fs, path, file, 0o600))
	require.Zero(t, *calls)
	require.ErrorIs(t, restoreStagingMode(fs, path, file, 0o644), syscall.EPERM)
	DiscardFailedExclusiveStaging(fs, path, file)
	require.Equal(t, "foreign bytes", mustReadOS(t, v2))

	virtual, err := mem.Create("virtual")
	require.NoError(t, err)
	defer virtual.Close()
	require.False(t, nativeStagingModeMatches(virtual, 0o666))
	nf, err := os.Create(filepath.Join(t.TempDir(), "nf"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = nf.Close() })
	require.NoError(t, nf.Chmod(0o600|os.ModeSticky))
	if info, _ := nf.Stat(); info.Mode()&os.ModeSticky != 0 {
		require.False(t, nativeStagingModeMatches(nf, 0o600))
	}
	require.NoError(t, nf.Chmod(0o600))
	require.True(t, nativeStagingModeMatches(nf, 0o600))
	require.NoError(t, nf.Close())
	require.False(t, nativeStagingModeMatches(nf, 0o600))
}

func TestDurableStagingACLModeProofAfterOwnership(t *testing.T) {
	calls := denyStagingChmod(t)
	fs, root := afero.NewOsFs(), t.TempDir()
	source := filepath.Join(root, "source")
	writeFileOS(t, source, "video", 0o600)
	require.NoError(t, os.Chmod(source, 0o640))
	stamp := time.Unix(1700000000, 0)
	require.NoError(t, os.Chtimes(source, stamp, stamp))
	sourceInfo := stubOSStat(t, source)
	file, err := os.OpenFile(filepath.Join(root, "stage"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	require.NoError(t, err)
	defer file.Close()
	require.NoError(t, file.Chmod(0o640))
	require.NoError(t, SyncStagedMetadata(fs, file, sourceInfo))
	require.Zero(t, *calls)
	old := restoreFchown
	restoreFchown = func(int, int, int) error { return file.Chmod(0o600) }
	t.Cleanup(func() { restoreFchown = old })
	require.ErrorIs(t, SyncStagedMetadata(fs, file, sourceInfo), syscall.EPERM)
	require.Equal(t, 1, *calls)
}

func TestRestoreStagingOwnership_SeamsAndErrors(t *testing.T) {
	type call struct{ fd, uid, gid int }
	swap := func(t *testing.T, err error) *[]call {
		calls := new([]call)
		prev := restoreFchown
		restoreFchown = func(fd, uid, gid int) error { *calls = append(*calls, call{fd, uid, gid}); return err }
		t.Cleanup(func() { restoreFchown = prev })
		return calls
	}
	fs, dir := afero.NewOsFs(), t.TempDir()
	backup, staged := filepath.Join(dir, "poster.jpg.dlbak"), filepath.Join(dir, "poster.jpg.rstr.1")
	writeFileOS(t, backup, "orig", 0o600)
	writeFileOS(t, staged, "orig", 0o600)
	fh, err := os.OpenFile(staged, os.O_RDWR, 0)
	require.NoError(t, err)
	defer fh.Close()
	info := stubOSStat(t, backup)
	st := info.Sys().(*syscall.Stat_t)
	calls := swap(t, nil)
	RestoreStagingOwnership(fs, fh, info)
	require.Equal(t, []call{{int(fh.Fd()), int(st.Uid), int(st.Gid)}}, *calls)
	for _, ce := range []error{syscall.EPERM, syscall.EIO} {
		calls = swap(t, ce)
		RestoreStagingOwnership(fs, fh, info)
		require.Len(t, *calls, 1)
	}
	calls = swap(t, nil)
	RestoreStagingOwnership(fs, fh, nil)
	RestoreStagingOwnership(fs, fh, stubFileInfo{useSys: true})
	require.Empty(t, *calls)

	mem := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(mem, "/bk/x", []byte("x"), 0o600))
	mi, _ := mem.Stat("/bk/x")
	mf, _ := mem.OpenFile("/bk/x", os.O_RDWR, 0)
	defer mf.Close()
	RestoreStagingOwnership(mem, mf, mi)
	require.Empty(t, *calls)
}
