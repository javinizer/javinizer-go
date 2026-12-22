//go:build windows

package fsutil

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

func hookNoReplacePlantSeams(_ *testing.T, _ func()) bool                     { return false }
func forceNoReplaceEXDEV(_ *testing.T, _ int) bool                            { return false }
func swapFileAfterNPublishCalls(_ *testing.T, _ int, _ string, _ []byte) bool { return false }
func hookNoReplacePlantSeamsLater(_ *testing.T, _ int, _ func()) bool         { return false }
func hookNoReplacePlantSeamsFirstCall(_ *testing.T, _ func()) bool            { return false }

func TestIsCrossDeviceError_Windows(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		wantCross bool
	}{
		{"nil_error", nil, false},
		{"generic_error", os.ErrNotExist, false},
		{"exdev", syscall.EXDEV, true},
		{"einval", syscall.EINVAL, true},
		{"error_not_same_device", windows.ERROR_NOT_SAME_DEVICE, true},
		{"link_error_not_same_device", &os.LinkError{Op: "rename", Old: "D:\\a.txt", New: "F:\\b.txt", Err: windows.ERROR_NOT_SAME_DEVICE}, true},
		{"link_error_other", &os.LinkError{Op: "rename", Old: "D:\\a.txt", New: "F:\\b.txt", Err: syscall.EACCES}, false},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.wantCross, isCrossDeviceError(tc.err)) })
	}
}

func TestReplaceFileWindows_AtomicReplace(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "source.tmp"), filepath.Join(dir, "destination.jpg")
	fs := afero.NewOsFs()
	require.NoError(t, afero.WriteFile(fs, src, []byte("new"), 0o644))
	require.NoError(t, afero.WriteFile(fs, dst, []byte("old"), 0o644))
	require.NoError(t, ReplaceFile(fs, src, dst))
	got, err := afero.ReadFile(fs, dst)
	require.NoError(t, err)
	assert.Equal(t, []byte("new"), got)
}

func TestNativeWindowsInvalidNULPublishContracts(t *testing.T) {
	type snapshot struct {
		info os.FileInfo
		data []byte
	}
	capture := func(t *testing.T, path string) snapshot {
		t.Helper()
		f, err := os.Open(path)
		require.NoError(t, err)
		data, rerr := io.ReadAll(f)
		info, serr := f.Stat()
		cerr := f.Close()
		require.NoError(t, rerr)
		require.NoError(t, serr)
		require.NoError(t, cerr)
		return snapshot{info: info, data: data}
	}
	unchanged := func(t *testing.T, path string, before snapshot) {
		t.Helper()
		after := capture(t, path)
		require.True(t, os.SameFile(before.info, after.info), "file identity changed: %s", path)
		require.Equal(t, before.data, after.data)
		require.Equal(t, before.info.Mode().Perm(), after.info.Mode().Perm())
		require.Equal(t, before.info.ModTime(), after.info.ModTime())
	}
	for _, op := range []struct {
		name    string
		publish func(afero.Fs, string, string) error
		replace bool
	}{
		{"replace", ReplaceFile, true},
		{"no_replace", PublishNoReplace, false},
	} {
		t.Run(op.name, func(t *testing.T) {
			for _, badArg := range []string{"source", "destination"} {
				t.Run(badArg, func(t *testing.T) {
					dir, err := filepath.Abs(t.TempDir())
					require.NoError(t, err)
					src, dst, foreign := filepath.Join(dir, "source.tmp"), filepath.Join(dir, "destination.jpg"), filepath.Join(dir, "unrelated.keep")
					fs := afero.NewOsFs()
					require.NoError(t, afero.WriteFile(fs, src, []byte("owned staged bytes"), 0o600))
					require.NoError(t, afero.WriteFile(fs, dst, []byte("existing destination"), 0o600))
					require.NoError(t, afero.WriteFile(fs, foreign, []byte("unrelated bytes"), 0o600))
					before := map[string]snapshot{src: capture(t, src), dst: capture(t, dst), foreign: capture(t, foreign)}
					entries, err := os.ReadDir(dir)
					require.NoError(t, err)
					badSrc, badDst := src, dst
					if badArg == "source" {
						badSrc += "\x00ignored-suffix"
					} else {
						badDst += "\x00ignored-suffix"
					}
					err = op.publish(fs, badSrc, badDst)
					require.ErrorIs(t, err, syscall.EINVAL)
					require.NotErrorIs(t, err, ErrPublishCollision)
					require.NotErrorIs(t, err, os.ErrNotExist)
					for p, old := range before {
						unchanged(t, p, old)
					}
					afterEntries, err := os.ReadDir(dir)
					require.NoError(t, err)
					require.Equal(t, len(entries), len(afterEntries))
					for i := range entries {
						require.Equal(t, entries[i].Name(), afterEntries[i].Name())
					}
					retryDst := dst
					if !op.replace {
						require.ErrorIs(t, op.publish(fs, src, dst), ErrPublishCollision)
						for p, old := range before {
							unchanged(t, p, old)
						}
						retryDst = filepath.Join(dir, "vacant-retry.jpg")
					}
					require.NoError(t, op.publish(fs, src, retryDst))
					pub := capture(t, retryDst)
					require.Equal(t, before[src].data, pub.data)
					require.True(t, os.SameFile(before[src].info, pub.info))
					_, err = os.Stat(src)
					require.ErrorIs(t, err, os.ErrNotExist)
					unchanged(t, foreign, before[foreign])
					if !op.replace {
						unchanged(t, dst, before[dst])
					}
				})
			}
		})
	}
}

func TestNoClobberProbeWindowsBypass(t *testing.T) {
	for _, fs := range []afero.Fs{afero.NewOsFs(), afero.NewMemMapFs()} {
		require.NoError(t, ProbeNoClobberPublish(fs, `Z:\missing\directory`))
	}
}

func TestNoClobberDirIdentityWindowsUsesPathOnlyCache(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "probe")
	require.Empty(t, noClobberDirIdentity(dir))
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.Empty(t, noClobberDirIdentity(dir))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "entry"), []byte("data"), 0o600))
	require.Empty(t, noClobberDirIdentity(dir))
}

func TestOpenReadOnlyNoFollowWindows_RegularFileReadsThroughReparseOpenedHandle(t *testing.T) {
	backup := filepath.Join(t.TempDir(), "poster.jpg.dlbak")
	want := []byte("original bytes")
	require.NoError(t, os.WriteFile(backup, want, 0o600))
	f, err := OpenReadOnlyNoFollow(afero.NewOsFs(), backup)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	got, err := io.ReadAll(f)
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestOpenReadOnlyNoFollowWindows_SymlinkSwapRefusedOnHandle(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "decoy.bin"), filepath.Join(dir, "poster.jpg.dlbak")
	require.NoError(t, os.WriteFile(target, []byte("decoy"), 0o600))
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation requires privilege/developer mode: %v", err)
	}
	f, err := OpenReadOnlyNoFollow(afero.NewOsFs(), link)
	require.Nil(t, f)
	require.ErrorIs(t, err, ErrOpenNoFollowSymlink)
}

func TestOpenReadOnlyNoFollowWindows_MissingFileSurfacesOpenError(t *testing.T) {
	f, err := OpenReadOnlyNoFollow(afero.NewOsFs(), filepath.Join(t.TempDir(), "absent.dlbak"))
	require.Nil(t, f)
	require.Error(t, err)
}

func TestOpenReadOnlyNoFollowWindows_NonOsFsFallsBackToPlainOpen(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/bk/poster.jpg.dlbak", []byte("mem"), 0o600))
	f, err := OpenReadOnlyNoFollow(fs, "/bk/poster.jpg.dlbak")
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	got, err := io.ReadAll(f)
	require.NoError(t, err)
	require.Equal(t, "mem", string(got))
}

func TestWindowsLongPath(t *testing.T) {
	prefixed := `\\?\C:\already\poster.jpg.dlbak`
	require.Equal(t, prefixed, WindowsLongPath(prefixed))
	shortPath := `C:\media\poster.jpg.dlbak`
	require.Equal(t, shortPath, WindowsLongPath(shortPath))
	longPath := `C:\` + strings.Repeat(`verylongdirectoryname\`, 30) + `poster.jpg.dlbak`
	require.Greater(t, len(longPath), 260)
	require.Equal(t, `\\?\`+longPath, WindowsLongPath(longPath))
	longUNC := `\\server\share\` + strings.Repeat(`verylongdirectoryname\`, 30) + `poster.jpg.dlbak`
	require.Equal(t, `\\?\UNC\server\share\`+longUNC[len(`\\server\share\`):], WindowsLongPath(longUNC))
}

func TestHiddenAttributeWindows(t *testing.T) {
	osFs := afero.NewOsFs()
	p := filepath.Join(t.TempDir(), ".jvz.poster.jpg.dlbak.0123456789abcdef.1")
	require.NoError(t, afero.WriteFile(osFs, p, []byte("backup"), 0o644))
	ptr, err := windows.UTF16PtrFromString(p)
	require.NoError(t, err)
	SetHiddenAttribute(osFs, p)
	attrs, err := windows.GetFileAttributes(ptr)
	require.NoError(t, err)
	assert.NotZero(t, attrs&windows.FILE_ATTRIBUTE_HIDDEN)
	SetHiddenAttribute(osFs, p)
	ClearHiddenAttribute(osFs, p)
	attrs, err = windows.GetFileAttributes(ptr)
	require.NoError(t, err)
	assert.Zero(t, attrs&windows.FILE_ATTRIBUTE_HIDDEN)
	ClearHiddenAttribute(osFs, p)
	for _, bad := range []string{"", "bad\x00path", filepath.Join(t.TempDir(), "missing.dlbak")} {
		SetHiddenAttribute(osFs, bad)
		ClearHiddenAttribute(osFs, bad)
	}
	dest := filepath.Join(t.TempDir(), "poster.jpg")
	require.NoError(t, afero.WriteFile(osFs, dest, []byte("final"), 0o644))
	SetHiddenAttribute(osFs, dest)
	ClearHiddenForDestination(osFs, dest)
	destPtr, err := windows.UTF16PtrFromString(dest)
	require.NoError(t, err)
	attrs, err = windows.GetFileAttributes(destPtr)
	require.NoError(t, err)
	assert.Zero(t, attrs&windows.FILE_ATTRIBUTE_HIDDEN)
}

func TestCopyFileNoReplaceVerifiedSourceHandleClosedOnReturn(t *testing.T) {
	fs := afero.NewOsFs()
	root := t.TempDir()
	src, dst := filepath.Join(root, "in", "movie.mp4"), filepath.Join(root, "lib", "movie.mp4")
	require.NoError(t, fs.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, afero.WriteFile(fs, src, []byte("admitted video bytes"), 0o644))
	proof, _ := verifyProofOf(t, fs, src)
	require.NoError(t, CopyFileNoReplaceVerified(fs, src, dst, proof))
	requireExclusiveReopen(t, src)
	err := CopyFileNoReplaceVerified(fs, src, filepath.Join(root, "lib2", "movie.mp4"), func(string, os.FileInfo) error {
		return errors.New("admission denied")
	})
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	requireExclusiveReopen(t, src)
}

func TestOpenVerifiedSourcePinSharesDelete(t *testing.T) {
	fs := afero.NewOsFs()
	src := filepath.Join(t.TempDir(), "movie.mp4")
	require.NoError(t, afero.WriteFile(fs, src, []byte("admitted video bytes"), 0o644))
	pinned, err := openVerifiedSource(fs, src)
	require.NoError(t, err)
	aside := src + ".aside"
	require.NoError(t, fs.Rename(src, aside))
	got, err := io.ReadAll(pinned)
	require.NoError(t, err)
	require.Equal(t, "admitted video bytes", string(got))
	require.NoError(t, pinned.Close())
	require.NoError(t, fs.Rename(aside, src))
}

func requireExclusiveReopen(t *testing.T, path string) {
	t.Helper()
	p, err := windows.UTF16PtrFromString(path)
	require.NoError(t, err)
	deadline := time.Now().Add(10 * time.Second)
	for {
		var h windows.Handle
		h, err = windows.CreateFile(p, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
		if err == nil {
			require.NoError(t, windows.CloseHandle(h))
			return
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	require.NoError(t, err)
}

func winLinkIdentity(t *testing.T, path string) [3]uint32 {
	t.Helper()
	ptr, err := windows.UTF16PtrFromString(path)
	require.NoError(t, err)
	h, err := windows.CreateFile(ptr, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	require.NoError(t, err)
	var info windows.ByHandleFileInformation
	serr := windows.GetFileInformationByHandle(h, &info)
	cerr := windows.CloseHandle(h)
	require.NoError(t, serr)
	require.NoError(t, cerr)
	return [3]uint32{info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow}
}

func TestVacateLinkObjectWindowsRejectsInvalidNULPaths(t *testing.T) {
	for _, badArg := range []string{"source", "terminal"} {
		t.Run(badArg, func(t *testing.T) {
			root, err := filepath.Abs(t.TempDir())
			require.NoError(t, err)
			target, name, terminal, unrelated := filepath.Join(root, "target.mkv"), filepath.Join(root, "link.mkv"), filepath.Join(root, "occupied-terminal"), filepath.Join(root, "unrelated.keep")
			contents := map[string][]byte{target: []byte("target bytes"), terminal: []byte("terminal bytes"), unrelated: []byte("unrelated bytes")}
			for p, d := range contents {
				require.NoError(t, os.WriteFile(p, d, 0o600))
			}
			if err := os.Symlink(target, name); errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
				t.Skipf("native symlink creation unavailable: %v", err)
			} else {
				require.NoError(t, err)
			}
			payload, err := os.Readlink(name)
			require.NoError(t, err)
			linkID := winLinkIdentity(t, name)
			ids := make(map[string][3]uint32)
			for p := range contents {
				ids[p] = winLinkIdentity(t, p)
			}
			entries, err := os.ReadDir(root)
			require.NoError(t, err)
			checkFiles := func() {
				t.Helper()
				for p, d := range contents {
					got, e := os.ReadFile(p)
					require.NoError(t, e)
					require.Equal(t, d, got)
					require.Equal(t, ids[p], winLinkIdentity(t, p))
				}
			}
			checkLink := func(p string) {
				t.Helper()
				info, e := os.Lstat(p)
				require.NoError(t, e)
				require.NotZero(t, info.Mode()&os.ModeSymlink)
				got, e := os.Readlink(p)
				require.NoError(t, e)
				require.Equal(t, payload, got)
				require.Equal(t, linkID, winLinkIdentity(t, p))
			}
			badName, badTerminal, offending := name, terminal, name+"\x00ignored-suffix"
			if badArg == "source" {
				badName = offending
			} else {
				offending = terminal + "\x00ignored-suffix"
				badTerminal = offending
			}
			err = vacateLinkObjectOsFs(badName, badTerminal)
			require.ErrorIs(t, err, syscall.EINVAL)
			require.ErrorContains(t, err, "symlink vacate MoveFileEx "+offending+": ")
			require.NotErrorIs(t, err, ErrPublishCollision)
			require.NotErrorIs(t, err, os.ErrNotExist)
			checkLink(name)
			checkFiles()
			after, err := os.ReadDir(root)
			require.NoError(t, err)
			require.Equal(t, len(entries), len(after))
			for i := range entries {
				require.Equal(t, entries[i].Name(), after[i].Name())
			}
			retryTerminal := filepath.Join(root, "vacant-retry")
			require.NoError(t, vacateLinkObjectOsFs(name, retryTerminal))
			_, err = os.Lstat(name)
			require.ErrorIs(t, err, os.ErrNotExist)
			checkLink(retryTerminal)
			checkFiles()
		})
	}
}

func TestVacateLinkObjectWindowsSharingRefusalPreservesLinkAndAllowsRetry(t *testing.T) {
	root := t.TempDir()
	target, name, terminal := filepath.Join(root, "target.mkv"), filepath.Join(root, "link.mkv"), filepath.Join(root, "vacated-link")
	require.NoError(t, os.WriteFile(target, []byte("target bytes must remain unchanged"), 0o600))
	if err := os.Symlink(target, name); errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
		t.Skipf("native symlink creation unavailable: %v", err)
	} else {
		require.NoError(t, err)
	}
	payload, err := os.Readlink(name)
	require.NoError(t, err)
	targetBefore, err := os.Stat(target)
	require.NoError(t, err)
	_ = os.SameFile(targetBefore, targetBefore)
	ptr, err := windows.UTF16PtrFromString(name)
	require.NoError(t, err)
	handle, err := windows.CreateFile(ptr, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	require.NoError(t, err)
	t.Cleanup(func() {
		if handle != windows.InvalidHandle {
			require.NoError(t, windows.CloseHandle(handle))
		}
	})
	var before windows.ByHandleFileInformation
	require.NoError(t, windows.GetFileInformationByHandle(handle, &before))
	err = vacateLinkObjectOsFs(name, terminal)
	require.ErrorIs(t, err, windows.ERROR_SHARING_VIOLATION)
	require.ErrorContains(t, err, "symlink vacate MoveFileEx "+name+" -> "+terminal+": ")
	require.NotErrorIs(t, err, ErrPublishCollision)
	require.NotErrorIs(t, err, os.ErrNotExist)
	info, err := os.Lstat(name)
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeSymlink)
	gotPayload, err := os.Readlink(name)
	require.NoError(t, err)
	require.Equal(t, payload, gotPayload)
	_, err = os.Lstat(terminal)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, windows.CloseHandle(handle))
	handle = windows.InvalidHandle
	require.NoError(t, vacateLinkObjectOsFs(name, terminal))
	_, err = os.Lstat(name)
	require.ErrorIs(t, err, os.ErrNotExist)
	gotPayload, err = os.Readlink(terminal)
	require.NoError(t, err)
	require.Equal(t, payload, gotPayload)
	require.Equal(t, [3]uint32{before.VolumeSerialNumber, before.FileIndexHigh, before.FileIndexLow}, winLinkIdentity(t, terminal))
	targetAfter, err := os.Stat(target)
	require.NoError(t, err)
	require.True(t, os.SameFile(targetBefore, targetAfter))
	data, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "target bytes must remain unchanged", string(data))
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Len(t, entries, 2)
}
