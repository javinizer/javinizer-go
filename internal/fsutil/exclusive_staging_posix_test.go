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
	calls, old := new(int), stagedHandleChmod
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
	for _, tc := range []struct {
		name    string
		plant   func(t *testing.T, name string)
		wantLen int
		wantSub string
	}{
		{"unsubstituted removed", nil, 0, ""},
		{"substitute preserved", func(t *testing.T, name string) {
			require.NoError(t, os.Rename(name, name+".hidden"))
			writeFileOS(t, name, "foreign planted substitute", 0o644)
		}, 2, "foreign planted substitute"},
		{"vacated name touches nothing", func(t *testing.T, name string) {
			require.NoError(t, os.Rename(name, name+".hidden"))
		}, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs, dir := afero.NewOsFs(), t.TempDir()
			swapChmodSeam(t, func(name string) {
				if tc.plant != nil {
					tc.plant(t, name)
				}
			})
			dest := filepath.Join(dir, "poster.jpg")
			staged, file, err := CreateExclusiveStagingFile(fs, dest, ".rstr", 1, 0o666)
			require.True(t, errors.Is(err, errChmodInject) && staged == "" && file == nil)
			entries, _ := os.ReadDir(dir)
			require.Len(t, entries, tc.wantLen)
			if tc.wantSub != "" {
				require.Equal(t, tc.wantSub, mustReadOS(t, dest+".rstr.1"))
			}
		})
	}
	t.Run("mode asserted through handle seam and umask", func(t *testing.T) {
		old := syscall.Umask(0o077)
		t.Cleanup(func() { syscall.Umask(old) })
		fs, dir, prev := afero.NewOsFs(), t.TempDir(), stagedHandleChmod
		var gotFD uintptr
		var gotMode os.FileMode
		stagedHandleChmod = func(f *os.File, mode os.FileMode) error { gotFD, gotMode = f.Fd(), mode; return prev(f, mode) }
		t.Cleanup(func() { stagedHandleChmod = prev })
		staged, fh, err := CreateExclusiveStagingFile(fs, filepath.Join(dir, "poster.jpg"), ".rstr", 1, 0o666)
		require.NoError(t, err)
		defer func() { _ = fh.Close() }()
		require.True(t, gotFD == fh.(*os.File).Fd() && gotMode == 0o666 && stubOSStat(t, staged).Mode().Perm() == 0o666)
	})
	t.Run("mode restore failure cleans up", func(t *testing.T) {
		old := syscall.Umask(0o077)
		t.Cleanup(func() { syscall.Umask(old) })
		base, dir := afero.NewOsFs(), t.TempDir()
		_, _, err := CreateExclusiveStagingFile(&hookFS{Fs: base, chmod: func(string, os.FileMode) error { return errors.New("injected chmod failure") }}, filepath.Join(dir, "poster.jpg"), ".rstr", 1, 0o666)
		entries, _ := os.ReadDir(dir)
		require.True(t, err != nil && len(entries) == 0)
		require.ErrorContains(t, err, "apply exclusive staging mode")
	})
	t.Run("best effort and ACL mode refusal", func(t *testing.T) {
		old := syscall.Umask(0o022)
		t.Cleanup(func() { syscall.Umask(old) })
		calls, fs := denyStagingChmod(t), afero.NewOsFs()
		for _, mode := range []os.FileMode{0o600, 0o640, 0o644} {
			path, file, err := CreateExclusiveStagingFile(fs, filepath.Join(t.TempDir(), "marker"), ".tmp", 0, mode)
			require.True(t, err == nil && VerifyStagedIdentity(fs, path, file) == nil)
			_ = file.Close()
		}
		require.Zero(t, *calls)
		path, file, err := CreateExclusiveStagingFileModeBestEffort(fs, filepath.Join(t.TempDir(), "marker"), ".tmp", 0, 0o666)
		require.True(t, err == nil && *calls == 1 && VerifyStagedIdentity(fs, path, file) == nil)
		_ = file.Close()
		_, _, err = CreateExclusiveStagingFile(fs, filepath.Join(t.TempDir(), "media"), ".tmp", 0, 0o666)
		require.ErrorIs(t, err, syscall.EPERM)
	})
}

func TestCloseStaged_HandleTailAndErrors(t *testing.T) {
	ancient, fs := time.Unix(946684800, 0), afero.NewOsFs()
	t.Run("end to end handle tail publishes", func(t *testing.T) {
		dir := t.TempDir()
		source, dest := filepath.Join(dir, "poster.jpg.dlbak"), filepath.Join(dir, "poster.jpg")
		writeFileOS(t, source, "restored", 0o600)
		staged, fh, err := CreateExclusiveStagingFile(fs, dest, ".rstr", 9, 0o640)
		require.NoError(t, err)
		_, err = fh.Write([]byte("restored"))
		require.NoError(t, err)
		RestoreStagingOwnership(fs, fh, stubOSStat(t, source))
		require.True(t, VerifyStagedIdentity(fs, staged, fh) == nil && CloseStaged(fs, staged, fh, ancient, ancient, true) == nil && PublishNoReplace(fs, staged, dest) == nil)
		require.True(t, mustReadOS(t, dest) == "restored" && stubOSStat(t, dest).ModTime().Unix() == ancient.Unix())
	})
	t.Run("times error, ENOSYS fallback, close raw error, render", func(t *testing.T) {
		inner := errors.New("times wedged")
		e := &StagingTimesError{Staged: "/x/s", Err: inner}
		require.True(t, e.Error() == "apply staged times for /x/s: times wedged" && errors.Is(e, inner))
		stubHandleChtimes(t, func(uintptr, time.Time, time.Time) error { return inner })
		s1, fh1 := stagePOSIXFile(t, fs, t.TempDir(), ".rstr")
		var timesErr *StagingTimesError
		err := CloseStaged(fs, s1, fh1, ancient, ancient, true)
		require.ErrorAs(t, err, &timesErr)
		require.ErrorIs(t, err, inner)
		stubHandleChtimes(t, func(uintptr, time.Time, time.Time) error { return syscall.ENOSYS })
		s2, fh2 := stagePOSIXFile(t, fs, t.TempDir(), ".rstr")
		require.True(t, CloseStaged(fs, s2, fh2, ancient, ancient, true) == nil && stubOSStat(t, s2).ModTime().Unix() == ancient.Unix())
		s3, fh3 := stagePOSIXFile(t, fs, t.TempDir(), ".rstr")
		require.NoError(t, fh3.Close())
		cerr := CloseStaged(fs, s3, fh3, ancient, ancient, false)
		require.True(t, cerr != nil && !errors.As(cerr, &timesErr))
	})
}

func TestVerifyStagedIdentity_AndACLProof(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	staged, fh := stagePOSIXFile(t, fs, dir, ".rstr")
	require.NoError(t, VerifyStagedIdentity(fs, staged, fh))
	_ = fh.Close()
	victim := filepath.Join(dir, "victim.txt")
	writeFileOS(t, victim, "victim", 0o600)
	for _, tc := range []struct {
		suffix string
		plant  func(t *testing.T, s string)
		want   error
	}{
		{".rstr", func(t *testing.T, s string) { require.NoError(t, os.Symlink(victim, s)) }, ErrStagedIdentityMismatch},
		{".dlrstr", func(t *testing.T, s string) { writeFileOS(t, s, "foreign", 0o644) }, ErrStagedIdentityMismatch},
		{".rstr", nil, os.ErrNotExist},
	} {
		s, h := stagePOSIXFile(t, fs, t.TempDir(), tc.suffix)
		defer func() { _ = h.Close() }()
		require.NoError(t, os.Rename(s, s+".away"))
		if tc.plant != nil {
			tc.plant(t, s)
		}
		err := VerifyStagedIdentity(fs, s, h)
		require.ErrorIs(t, err, tc.want)
		if tc.want == os.ErrNotExist {
			require.NotErrorIs(t, err, ErrStagedIdentityMismatch)
		}
	}
	mem := afero.NewMemMapFs()
	require.NoError(t, mem.MkdirAll("/out/ident", 0o755))
	sm, fhm := stagePOSIXFile(t, mem, "/out/ident", ".rstr")
	defer func() { _ = fhm.Close() }()
	require.NoError(t, mem.Rename(sm, sm+".away"))
	require.NoError(t, VerifyStagedIdentity(mem, sm, fhm))

	calls, root := denyStagingChmod(t), t.TempDir()
	path, v2 := filepath.Join(root, "stage"), filepath.Join(root, "v2")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	require.NoError(t, err)
	t.Cleanup(func() { _ = file.Close() })
	require.NoError(t, os.Rename(path, path+".owned"))
	writeFileOS(t, v2, "foreign bytes", 0o600)
	require.NoError(t, os.Chmod(v2, 0o644))
	require.NoError(t, os.Symlink(v2, path))
	require.True(t, restoreStagingMode(fs, path, file, 0o600) == nil && *calls == 0 && errors.Is(restoreStagingMode(fs, path, file, 0o644), syscall.EPERM))
	DiscardFailedExclusiveStaging(fs, path, file)
	require.Equal(t, "foreign bytes", mustReadOS(t, v2))

	virtual, _ := mem.Create("virtual")
	defer virtual.Close()
	require.False(t, nativeStagingModeMatches(virtual, 0o666))
	nf, _ := os.Create(filepath.Join(t.TempDir(), "nf"))
	t.Cleanup(func() { _ = nf.Close() })
	require.NoError(t, nf.Chmod(0o600|os.ModeSticky))
	if info, _ := nf.Stat(); info.Mode()&os.ModeSticky != 0 {
		require.False(t, nativeStagingModeMatches(nf, 0o600))
	}
	require.True(t, nf.Chmod(0o600) == nil && nativeStagingModeMatches(nf, 0o600) && nf.Close() == nil && !nativeStagingModeMatches(nf, 0o600))
}

func TestDurableStagingACLModeProofAfterOwnership(t *testing.T) {
	calls, fs, root := denyStagingChmod(t), afero.NewOsFs(), t.TempDir()
	source := filepath.Join(root, "source")
	writeFileOS(t, source, "video", 0o600)
	require.NoError(t, os.Chmod(source, 0o640))
	stamp := time.Unix(1700000000, 0)
	require.NoError(t, os.Chtimes(source, stamp, stamp))
	sourceInfo := stubOSStat(t, source)
	file, err := os.OpenFile(filepath.Join(root, "stage"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	require.NoError(t, err)
	defer file.Close()
	require.True(t, file.Chmod(0o640) == nil && SyncStagedMetadata(fs, file, sourceInfo) == nil && *calls == 0)
	old := restoreFchown
	restoreFchown = func(int, int, int) error { return file.Chmod(0o600) }
	t.Cleanup(func() { restoreFchown = old })
	require.True(t, errors.Is(SyncStagedMetadata(fs, file, sourceInfo), syscall.EPERM) && *calls == 1)
}

func TestRestoreStagingOwnership_SeamsAndErrors(t *testing.T) {
	type call struct{ fd, uid, gid int }
	swap := func(t *testing.T, err error) *[]call {
		calls, prev := new([]call), restoreFchown
		restoreFchown = func(fd, uid, gid int) error { *calls = append(*calls, call{fd, uid, gid}); return err }
		t.Cleanup(func() { restoreFchown = prev })
		return calls
	}
	fs, dir := afero.NewOsFs(), t.TempDir()
	backup, staged := filepath.Join(dir, "poster.jpg.dlbak"), filepath.Join(dir, "poster.jpg.rstr.1")
	writeFileOS(t, backup, "orig", 0o600)
	writeFileOS(t, staged, "orig", 0o600)
	fh, _ := os.OpenFile(staged, os.O_RDWR, 0)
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
