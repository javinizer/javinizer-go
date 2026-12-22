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

var errW45Chmod = errors.New("injected w45 handle chmod failure")

func w45SwapChmodSeam(t *testing.T, plant func(name string)) {
	t.Helper()
	oldMask := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(oldMask) })
	prev := stagedHandleChmod
	stagedHandleChmod = func(f *os.File, _ os.FileMode) error {
		if plant != nil {
			plant(f.Name())
		}
		return errW45Chmod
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

func w29StageFile(t *testing.T, fs afero.Fs, dir, suffix string) (string, afero.File) {
	t.Helper()
	staged, fh, err := CreateExclusiveStagingFile(fs, filepath.Join(dir, "poster.jpg"), suffix, 3, 0o640)
	require.NoError(t, err)
	_, err = fh.Write([]byte("staged bytes"))
	require.NoError(t, err)
	return staged, fh
}

func TestCreateExclusiveStagingFileW45_UnsubstitutedStagedIsRemoved(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	w45SwapChmodSeam(t, nil)
	staged, file, err := CreateExclusiveStagingFile(fs, filepath.Join(dir, "poster.jpg"), ".rstr", 1, 0o666)
	require.ErrorIs(t, err, errW45Chmod)
	require.Empty(t, staged)
	require.Nil(t, file)
	entries, rerr := os.ReadDir(dir)
	require.NoError(t, rerr)
	require.Empty(t, entries)
}

func TestCreateExclusiveStagingFileW45_SubstitutePreserved(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	dest := filepath.Join(dir, "poster.jpg")
	staged := dest + ".rstr.1"
	w45SwapChmodSeam(t, func(name string) {
		require.Equal(t, staged, name)
		require.NoError(t, os.Rename(name, name+".hidden"))
		writeFileOS(t, name, "foreign planted substitute", 0o644)
	})
	_, file, err := CreateExclusiveStagingFile(fs, dest, ".rstr", 1, 0o666)
	require.ErrorIs(t, err, errW45Chmod)
	require.Nil(t, file)
	require.Equal(t, "foreign planted substitute", mustReadOS(t, staged))
	require.Empty(t, mustReadOS(t, staged+".hidden"))
}

func TestCreateExclusiveStagingFileW45_VacatedNameTouchesNothing(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	dest := filepath.Join(dir, "poster.jpg")
	w45SwapChmodSeam(t, func(name string) { require.NoError(t, os.Rename(name, name+".hidden")) })
	_, _, err := CreateExclusiveStagingFile(fs, dest, ".rstr", 1, 0o666)
	require.ErrorIs(t, err, errW45Chmod)
	_, lerr := os.Lstat(dest + ".rstr.1")
	require.True(t, os.IsNotExist(lerr))
	entries, rerr := os.ReadDir(dir)
	require.NoError(t, rerr)
	require.Len(t, entries, 1)
	require.Equal(t, "poster.jpg.rstr.1.hidden", entries[0].Name())
}

func TestCreateExclusiveStagingFileW29_ModeAssertedThroughHandleSeam(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	fs, dir := afero.NewOsFs(), t.TempDir()
	type rec struct {
		fd   uintptr
		mode os.FileMode
	}
	var records []rec
	prev := stagedHandleChmod
	stagedHandleChmod = func(f *os.File, mode os.FileMode) error {
		records = append(records, rec{fd: f.Fd(), mode: mode})
		return prev(f, mode)
	}
	t.Cleanup(func() { stagedHandleChmod = prev })
	staged, fh, err := CreateExclusiveStagingFile(fs, filepath.Join(dir, "poster.jpg"), ".rstr", 1, 0o666)
	require.NoError(t, err)
	defer func() { _ = fh.Close() }()
	oh, ok := fh.(*os.File)
	require.True(t, ok)
	require.Equal(t, []rec{{fd: oh.Fd(), mode: 0o666}}, records)
	require.Equal(t, os.FileMode(0o666), stubOSStat(t, staged).Mode().Perm())
}

func TestCloseStagedW29_TimesAppliedThroughHandleSeam(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	type rec struct {
		fd    uintptr
		mtime time.Time
	}
	var records []rec
	prev := stagedHandleChtimes
	stagedHandleChtimes = func(fd uintptr, atime, mtime time.Time) error {
		records = append(records, rec{fd: fd, mtime: mtime})
		return prev(fd, atime, mtime)
	}
	t.Cleanup(func() { stagedHandleChtimes = prev })
	staged, fh, err := CreateExclusiveStagingFile(fs, filepath.Join(dir, "poster.jpg"), ".rstr", 1, 0o640)
	require.NoError(t, err)
	_, err = fh.Write([]byte("staged"))
	require.NoError(t, err)
	oh, ok := fh.(*os.File)
	require.True(t, ok)
	openFD := oh.Fd()
	ancient := time.Unix(946684800, 0)
	require.NoError(t, CloseStaged(fs, staged, fh, ancient, ancient, true))
	require.Len(t, records, 1)
	require.Equal(t, openFD, records[0].fd)
	require.True(t, records[0].mtime.Equal(ancient))
	require.Equal(t, ancient.Unix(), stubOSStat(t, staged).ModTime().Unix())
}

func TestCloseStagedW29_HandleTimesFailureClosesAndTypes(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	wedge := errors.New("w29 handle times wedged")
	stubHandleChtimes(t, func(uintptr, time.Time, time.Time) error { return wedge })
	staged, fh, err := CreateExclusiveStagingFile(fs, filepath.Join(dir, "poster.jpg"), ".rstr", 1, 0o640)
	require.NoError(t, err)
	_, err = fh.Write([]byte("staged"))
	require.NoError(t, err)
	err = CloseStaged(fs, staged, fh, time.Unix(946684800, 0), time.Unix(946684800, 0), true)
	var timesErr *StagingTimesError
	require.ErrorAs(t, err, &timesErr)
	require.ErrorIs(t, err, wedge)
	require.Error(t, fh.Close())
	_, serr := os.Stat(staged)
	require.NoError(t, serr)
}

func TestExclusiveStagingW29_EndToEndHandleTailPublishes(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	source := filepath.Join(dir, "poster.jpg.dlbak.0123456789abcdef")
	writeFileOS(t, source, "restored", 0o600)
	sourceInfo := stubOSStat(t, source)
	dest := filepath.Join(dir, "poster.jpg")
	staged, fh, err := CreateExclusiveStagingFile(fs, dest, ".rstr", 9, 0o640)
	require.NoError(t, err)
	_, err = fh.Write([]byte("restored"))
	require.NoError(t, err)
	RestoreStagingOwnership(fs, fh, sourceInfo)
	require.NoError(t, VerifyStagedIdentity(fs, staged, fh))
	ancient := time.Unix(946684800, 0)
	require.NoError(t, CloseStaged(fs, staged, fh, ancient, ancient, true))
	require.NoError(t, PublishNoReplace(fs, staged, dest))
	require.Equal(t, "restored", mustReadOS(t, dest))
	info := stubOSStat(t, dest)
	require.Equal(t, os.FileMode(0o640), info.Mode().Perm())
	require.Equal(t, ancient.Unix(), info.ModTime().Unix())
	_, err = os.Stat(staged)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestCloseStagedW30_ENOSYSDefersToNameLeg(t *testing.T) {
	stubHandleChtimes(t, func(uintptr, time.Time, time.Time) error { return syscall.ENOSYS })
	fs := afero.NewOsFs()
	staged, fh, err := CreateExclusiveStagingFile(fs, filepath.Join(t.TempDir(), "poster.jpg"), ".rstr", 1, 0o640)
	require.NoError(t, err)
	_, err = fh.Write([]byte("staged"))
	require.NoError(t, err)
	ancient := time.Unix(946684800, 0)
	require.NoError(t, CloseStaged(fs, staged, fh, ancient, ancient, true))
	require.Equal(t, ancient.Unix(), stubOSStat(t, staged).ModTime().Unix())
}

func TestStagingTimesErrorW30_RendersAndUnwraps(t *testing.T) {
	inner := errors.New("disk reports times wedged")
	e := &StagingTimesError{Staged: "/x/poster.jpg.rstr.1", Err: inner}
	require.Equal(t, "apply staged times for /x/poster.jpg.rstr.1: disk reports times wedged", e.Error())
	require.ErrorIs(t, e, inner)
}

func TestCloseStagedW30_CloseFailureSurfacesRaw(t *testing.T) {
	fs := afero.NewOsFs()
	staged, fh, err := CreateExclusiveStagingFile(fs, filepath.Join(t.TempDir(), "poster.jpg"), ".rstr", 1, 0o640)
	require.NoError(t, err)
	_, err = fh.Write([]byte("staged"))
	require.NoError(t, err)
	require.NoError(t, fh.Close())
	ancient := time.Unix(946684800, 0)
	cerr := CloseStaged(fs, staged, fh, ancient, ancient, false)
	require.Error(t, cerr)
	var timesErr *StagingTimesError
	require.NotErrorAs(t, cerr, &timesErr)
}

func TestCreateExclusiveStagingFileW7B_ExactModeUnderRestrictiveUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	fs, dir := afero.NewOsFs(), t.TempDir()
	for _, tc := range []struct {
		name string
		mode os.FileMode
	}{{"poster.jpg", 0o666}, {"trailer.mp4", 0o600}} {
		staged, f, err := CreateExclusiveStagingFile(fs, filepath.Join(dir, tc.name), ".rstr", 1, tc.mode)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		require.Equal(t, tc.mode, stubOSStat(t, staged).Mode().Perm())
	}
}

func TestCreateExclusiveStagingFileW7B_ModeRestoreFailureCleansUp(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	base, dir := afero.NewOsFs(), t.TempDir()
	fs := &hookFS{Fs: base, chmod: func(string, os.FileMode) error { return errors.New("injected chmod failure") }}
	dest := filepath.Join(dir, "poster.jpg")
	staged, file, err := CreateExclusiveStagingFile(fs, dest, ".rstr", 1, 0o666)
	require.ErrorContains(t, err, "apply exclusive staging mode")
	require.Empty(t, staged)
	require.Nil(t, file)
	entries, rerr := os.ReadDir(dir)
	require.NoError(t, rerr)
	require.Empty(t, entries)
	retry, rf, err := CreateExclusiveStagingFile(base, dest, ".rstr", 1, 0o666)
	require.NoError(t, err)
	require.NoError(t, rf.Close())
	require.FileExists(t, retry)
}

func TestCreateExclusiveStagingFileModeBestEffortNativeRefusal(t *testing.T) {
	old := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(old) })
	calls := denyStagingChmod(t)
	fs := afero.NewOsFs()
	path, file, err := CreateExclusiveStagingFileModeBestEffort(fs, filepath.Join(t.TempDir(), "marker"), ".tmp", 0, 0o666)
	require.NoError(t, err)
	defer file.Close()
	require.Equal(t, 1, *calls)
	info, err := file.Stat()
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o644), info.Mode().Perm())
	require.NoError(t, VerifyStagedIdentity(fs, path, file))
	strictParent := t.TempDir()
	_, _, err = CreateExclusiveStagingFile(fs, filepath.Join(strictParent, "media"), ".tmp", 0, 0o666)
	require.ErrorIs(t, err, syscall.EPERM)
	entries, err := os.ReadDir(strictParent)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestVerifyStagedIdentityW29_UntouchedNameProvesIdentity(t *testing.T) {
	fs := afero.NewOsFs()
	staged, fh := w29StageFile(t, fs, t.TempDir(), ".rstr")
	defer func() { _ = fh.Close() }()
	require.NoError(t, VerifyStagedIdentity(fs, staged, fh))
}

func TestVerifyStagedIdentityW29_SymlinkPlantRefusesAndStaysForeign(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	writeFileOS(t, victim, "victim", 0o600)
	staged, fh := w29StageFile(t, fs, dir, ".rstr")
	defer func() { _ = fh.Close() }()
	away := staged + ".planted-away"
	require.NoError(t, os.Rename(staged, away))
	require.NoError(t, os.Symlink(victim, staged))
	require.ErrorIs(t, VerifyStagedIdentity(fs, staged, fh), ErrStagedIdentityMismatch)
	linkInfo, lerr := os.Lstat(staged)
	require.NoError(t, lerr)
	require.NotZero(t, linkInfo.Mode()&os.ModeSymlink)
	require.Equal(t, "staged bytes", mustReadOS(t, away))
}

func TestVerifyStagedIdentityW29_ForeignRegularFilePlantRefuses(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	staged, fh := w29StageFile(t, fs, dir, ".dlrstr")
	defer func() { _ = fh.Close() }()
	require.NoError(t, os.Rename(staged, staged+".away"))
	writeFileOS(t, staged, "foreign", 0o644)
	require.ErrorIs(t, VerifyStagedIdentity(fs, staged, fh), ErrStagedIdentityMismatch)
	require.Equal(t, "foreign", mustReadOS(t, staged))
}

func TestVerifyStagedIdentityW29_MissingNameRefusesUntyped(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	staged, fh := w29StageFile(t, fs, dir, ".rstr")
	defer func() { _ = fh.Close() }()
	require.NoError(t, os.Rename(staged, staged+".away"))
	err := VerifyStagedIdentity(fs, staged, fh)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrStagedIdentityMismatch)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestVerifyStagedIdentityW29_VirtualFsSkipsProof(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/out/W29-IDENT", 0o755))
	staged, fh := w29StageFile(t, fs, "/out/W29-IDENT", ".rstr")
	defer func() { _ = fh.Close() }()
	require.NoError(t, fs.Rename(staged, staged+".away"))
	require.NoError(t, VerifyStagedIdentity(fs, staged, fh))
}

func TestExclusiveStagingACLRejectsOnlyRequiredModeChanges(t *testing.T) {
	old := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(old) })
	calls := denyStagingChmod(t)
	fs := afero.NewOsFs()
	for _, mode := range []os.FileMode{0o600, 0o640, 0o644} {
		t.Run(mode.String(), func(t *testing.T) {
			path, file, err := CreateExclusiveStagingFile(fs, filepath.Join(t.TempDir(), "marker"), ".tmp", 0, mode)
			require.NoError(t, err)
			defer file.Close()
			info, err := file.Stat()
			require.NoError(t, err)
			require.Equal(t, mode, info.Mode().Perm())
			require.NoError(t, VerifyStagedIdentity(fs, path, file))
		})
	}
	require.Zero(t, *calls)
	parent := t.TempDir()
	path, file, err := CreateExclusiveStagingFile(fs, filepath.Join(parent, "media"), ".tmp", 0, 0o666)
	require.ErrorIs(t, err, syscall.EPERM)
	require.Empty(t, path)
	require.Nil(t, file)
	require.Equal(t, 1, *calls)
	entries, err := os.ReadDir(parent)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestACLModeProofUsesHandleNotSubstitutedName(t *testing.T) {
	calls := denyStagingChmod(t)
	fs, root := afero.NewOsFs(), t.TempDir()
	path := filepath.Join(root, "stage")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	require.NoError(t, err)
	t.Cleanup(func() { _ = file.Close() })
	require.NoError(t, os.Rename(path, path+".owned"))
	victim := filepath.Join(root, "victim")
	writeFileOS(t, victim, "foreign bytes", 0o600)
	require.NoError(t, os.Chmod(victim, 0o644))
	require.NoError(t, os.Symlink(victim, path))
	require.NoError(t, restoreStagingMode(fs, path, file, 0o600))
	require.Zero(t, *calls)
	require.Error(t, VerifyStagedIdentity(fs, path, file))
	require.ErrorIs(t, restoreStagingMode(fs, path, file, 0o644), syscall.EPERM)
	require.Equal(t, 1, *calls)
	DiscardFailedExclusiveStaging(fs, path, file)
	info, err := os.Lstat(path)
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeSymlink)
	require.Equal(t, "foreign bytes", mustReadOS(t, victim))
	require.Equal(t, os.FileMode(0o644), stubOSStat(t, victim).Mode().Perm())
}

func TestNativeStagingModeProofRefusesUnknownAndSpecialBits(t *testing.T) {
	fs := afero.NewMemMapFs()
	virtual, err := fs.Create("virtual")
	require.NoError(t, err)
	defer virtual.Close()
	require.False(t, nativeStagingModeMatches(virtual, 0o666))
	file, err := os.Create(filepath.Join(t.TempDir(), "stage"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = file.Close() })
	for _, special := range []os.FileMode{os.ModeSetuid, os.ModeSetgid, os.ModeSticky} {
		t.Run(special.String(), func(t *testing.T) {
			require.NoError(t, file.Chmod(0o600|special))
			info, err := file.Stat()
			require.NoError(t, err)
			require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
			if info.Mode()&special == 0 {
				t.Skipf("environment did not retain special bit %v", special)
			}
			require.False(t, nativeStagingModeMatches(file, 0o600))
		})
	}
	require.NoError(t, file.Chmod(0o600))
	require.True(t, nativeStagingModeMatches(file, 0o600))
	require.NoError(t, file.Close())
	require.False(t, nativeStagingModeMatches(file, 0o600))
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
	info, err := file.Stat()
	require.NoError(t, err)
	require.Equal(t, sourceInfo.ModTime(), info.ModTime())
	old := restoreFchown
	restoreFchown = func(int, int, int) error { return file.Chmod(0o600) }
	t.Cleanup(func() { restoreFchown = old })
	require.ErrorIs(t, SyncStagedMetadata(fs, file, sourceInfo), syscall.EPERM)
	require.Equal(t, 1, *calls)
}

type fchownCall struct{ fd, uid, gid int }

func swapRestoreFchown(t *testing.T, err error) *[]fchownCall {
	t.Helper()
	calls := new([]fchownCall)
	prev := restoreFchown
	restoreFchown = func(fd, uid, gid int) error { *calls = append(*calls, fchownCall{fd, uid, gid}); return err }
	t.Cleanup(func() { restoreFchown = prev })
	return calls
}

func w7OpenStaging(t *testing.T, path string) *os.File {
	t.Helper()
	fh, err := os.OpenFile(path, os.O_RDWR, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = fh.Close() })
	return fh
}

func TestRestoreStagingOwnershipW7_ChownSeamReceivesBackupOwnership(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	backup, staged := filepath.Join(dir, "poster.jpg.dlbak"), filepath.Join(dir, "poster.jpg.rstr.1")
	writeFileOS(t, backup, "original bytes", 0o600)
	writeFileOS(t, staged, "original bytes", 0o600)
	fh := w7OpenStaging(t, staged)
	info := stubOSStat(t, backup)
	st, ok := info.Sys().(*syscall.Stat_t)
	require.True(t, ok)
	calls := swapRestoreFchown(t, nil)
	RestoreStagingOwnership(fs, fh, info)
	require.Equal(t, []fchownCall{{int(fh.Fd()), int(st.Uid), int(st.Gid)}}, *calls)
}

func TestRestoreStagingOwnershipW7_ChownErrorsAreNonFatalAndRestoreProceeds(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	backup, staged, dest := filepath.Join(dir, "poster.jpg.dlbak"), filepath.Join(dir, "poster.jpg.rstr.1"), filepath.Join(dir, "poster.jpg")
	writeFileOS(t, backup, "original bytes", 0o600)
	writeFileOS(t, staged, "original bytes", 0o600)
	info := stubOSStat(t, backup)
	fh := w7OpenStaging(t, staged)
	for _, chownErr := range []error{syscall.EPERM, syscall.EIO} {
		calls := swapRestoreFchown(t, chownErr)
		require.NotPanics(t, func() { RestoreStagingOwnership(fs, fh, info) })
		require.Len(t, *calls, 1)
		require.Equal(t, int(fh.Fd()), (*calls)[0].fd)
	}
	require.NoError(t, fh.Close())
	require.NoError(t, ReplaceFile(fs, staged, dest))
	require.Equal(t, "original bytes", mustReadOS(t, dest))
}

func TestRestoreStagingOwnershipW7_NonOsFsSkipsChown(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/bk/poster.jpg.dlbak", []byte("x"), 0o600))
	info, err := fs.Stat("/bk/poster.jpg.dlbak")
	require.NoError(t, err)
	fh, err := fs.OpenFile("/bk/poster.jpg.dlbak", os.O_RDWR, 0)
	require.NoError(t, err)
	defer func() { _ = fh.Close() }()
	calls := swapRestoreFchown(t, nil)
	RestoreStagingOwnership(fs, fh, info)
	require.Empty(t, *calls)
}

func TestRestoreStagingOwnershipW7_UnhandledSourceSkipsChown(t *testing.T) {
	fs := afero.NewOsFs()
	staged := filepath.Join(t.TempDir(), "poster.jpg.rstr.2")
	writeFileOS(t, staged, "x", 0o600)
	fh := w7OpenStaging(t, staged)
	calls := swapRestoreFchown(t, nil)
	RestoreStagingOwnership(fs, fh, nil)
	RestoreStagingOwnership(fs, fh, stubFileInfo{useSys: true})
	require.Empty(t, *calls)
}
