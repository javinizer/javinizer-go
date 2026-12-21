package downloader

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

// W25 closes the downloader-side gaps identified in the 06:07 review:
// destination type discipline, rollback source identity, and confirmation
// cleanup ownership.

type w25ModeInfo struct {
	os.FileInfo
	mode os.FileMode
}

func (i w25ModeInfo) Mode() os.FileMode { return i.mode }

func TestInstallOverwritingW25_SpecialDestinationRefusedBeforeRename(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/W25-SPECIAL/poster.jpg"
	staged := dest + ".tmp"
	require.NoError(t, base.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))

	var renamed bool
	fs := &hookFS{
		Fs: base,
		stat: func(name string) (os.FileInfo, error) {
			info, err := base.Stat(name)
			if err == nil && filepath.Clean(name) == filepath.Clean(dest) {
				return w25ModeInfo{FileInfo: info, mode: os.ModeNamedPipe | info.Mode().Perm()}, nil
			}
			return info, err
		},
		rename: func(oldname, newname string) error {
			if filepath.Clean(oldname) == filepath.Clean(dest) {
				renamed = true
			}
			return base.Rename(oldname, newname)
		},
	}
	recorder := &armedTestLedger{}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())

	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID: "w25-special", recorder: recorder,
	})
	require.NoError(t, err)
	require.True(t, skipped)
	require.True(t, replaced)
	require.False(t, renamed, "special destination must not be moved into a backup")
	require.Empty(t, recorder.get(), "special destination must not be journaled")
	require.Equal(t, "old", string(mustReadDownloaderW7(t, base, dest)))
}

type w25ConfirmRollbackLedger struct {
	*armedTestLedger
	fs                 afero.Fs
	confirmErr         error
	releaseErr         error
	releaseCalls       int
	releaseSawNoBackup bool
}

func (l *w25ConfirmRollbackLedger) ConfirmReplacement(context.Context, string, string, string) error {
	return l.confirmErr
}

func (l *w25ConfirmRollbackLedger) ReleaseReplacement(ctx context.Context, opID, dest, backup string) error {
	l.releaseCalls++
	_, statErr := l.fs.Stat(backup)
	l.releaseSawNoBackup = os.IsNotExist(statErr)
	if l.releaseErr != nil {
		return l.releaseErr
	}
	return l.armedTestLedger.ReleaseReplacement(ctx, opID, dest, backup)
}

func TestInstallOverwritingW25_ConfirmFailureRemovesBackupBeforeSuccessfulRelease(t *testing.T) {
	fs := afero.NewMemMapFs()
	dest := "/out/W25-CONFIRM-OK/poster.jpg"
	staged := dest + ".tmp"
	require.NoError(t, fs.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(fs, staged, []byte("new"), 0o644))

	confirmErr := errors.New("w25 confirmation failed")
	recorder := &w25ConfirmRollbackLedger{
		armedTestLedger: &armedTestLedger{}, fs: fs, confirmErr: confirmErr,
	}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())

	_, _, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID: "w25-confirm-ok", recorder: recorder,
	})
	require.ErrorIs(t, err, confirmErr)
	require.Equal(t, 1, recorder.releaseCalls)
	require.True(t, recorder.releaseSawNoBackup, "release must observe ownership cleanup already complete")
	require.Empty(t, recorder.get(), "successful release retracts the journal entry")
	require.Equal(t, "old", string(mustReadDownloaderW7(t, fs, dest)))
	requireNoDownloaderBackupW25(t, fs, filepath.Dir(dest))
}

func TestInstallOverwritingW25_ConfirmRollbackBackupRemovalFailureKeepsOwnership(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/W25-CONFIRM-RM-ERR/poster.jpg"
	staged := dest + ".tmp"
	require.NoError(t, base.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))

	removeErr := errors.New("w25 backup remove failed")
	var match, postArms, calls int
	var armed bool
	fs := &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			err := base.Rename(oldname, newname)
			if err == nil && strings.Contains(newname, rollbackQuarantineSuffix) &&
				strings.Contains(filepath.Base(oldname), backupSuffixForDest+".") && !strings.Contains(oldname, rollbackQuarantineSuffix) {
				match++
				if match == 2 {
					armed = true
				}
			}
			return err
		},
		remove: func(name string) error {
			if armed && strings.Contains(filepath.Base(name), backupSuffixForDest+".") {
				if info, err := base.Stat(name); err == nil && info.Size() > 0 {
					postArms++
					if postArms == 1 {
						calls++
						return removeErr
					}
				}
			}
			return base.Remove(name)
		},
	}
	recorder := &w25ConfirmRollbackLedger{
		armedTestLedger: &armedTestLedger{}, fs: fs, confirmErr: errors.New("w25 confirmation failed"),
	}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())

	_, _, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID: "w25-confirm-rm-err", recorder: recorder,
	})
	require.ErrorIs(t, err, removeErr)
	require.Contains(t, err.Error(), "backup cleanup")
	require.Equal(t, 1, calls,
		"wave-43/44: the take-asides' claim-bound + terminal housekeeping rides through; only the journaled backup's quarantine unlink is wedged")
	require.Zero(t, recorder.releaseCalls, "failed cleanup must not retract durable ownership")
	records := recorder.get()
	require.Len(t, records, 1)
	require.Equal(t, "old", string(mustReadDownloaderW7(t, fs, dest)))
	require.Equal(t, "old", string(mustReadDownloaderW7(t, fs, records[0].backupPath)))
}

func TestInstallOverwritingW25_ConfirmRollbackReleaseFailureRearmsBackup(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/W25-CONFIRM-REL-ERR/poster.jpg"
	staged := dest + ".tmp"
	require.NoError(t, base.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))

	releaseErr := errors.New("w25 release failed")
	fs := base
	recorder := &w25ConfirmRollbackLedger{
		armedTestLedger: &armedTestLedger{}, fs: fs,
		confirmErr: errors.New("w25 confirmation failed"), releaseErr: releaseErr,
	}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())

	_, _, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID: "w25-confirm-rel-err", recorder: recorder,
	})
	require.ErrorIs(t, err, releaseErr)
	require.Equal(t, 1, recorder.releaseCalls)
	records := recorder.get()
	require.Len(t, records, 1, "a failed release leaves the journal armed")
	require.Equal(t, "old", string(mustReadDownloaderW7(t, fs, dest)))
	require.Equal(t, "old", string(mustReadDownloaderW7(t, fs, records[0].backupPath)), "release failure re-arms the removed backup")
}

func requireNoDownloaderBackupW25(t *testing.T, fs afero.Fs, dir string) {
	t.Helper()
	entries, err := afero.ReadDir(fs, dir)
	require.NoError(t, err)
	for _, entry := range entries {
		require.NotContains(t, entry.Name(), backupSuffixForDest+".")
	}
}

func w25RestoreFixture(t *testing.T) (afero.Fs, string, string) {
	t.Helper()
	fs := afero.NewMemMapFs()
	dest := "/out/W25-SOURCE/dest.bin"
	backup := "/out/W25-SOURCE/backup.bin"
	require.NoError(t, fs.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("current"), 0o644))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), 0o644))
	return fs, backup, dest
}

func newW25NilLstatFs(base afero.Fs) *hookLstaterFS {
	return &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		lstat:  func(string) (os.FileInfo, bool, error) { return nil, true, nil },
	}
}

func newW25OpenedInfoFs(base afero.Fs, backup string, info os.FileInfo, statErr error) *hookFS {
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(name, flag, perm)
			if err != nil || filepath.Clean(name) != filepath.Clean(backup) {
				return file, err
			}
			return &hookFile{
				File: file,
				stat: func() (os.FileInfo, error) {
					if statErr != nil {
						return nil, statErr
					}
					return info, nil
				},
			}, nil
		},
	}
}

func TestCopyBackupToDestW25_SourceValidationErrorLegs(t *testing.T) {
	t.Run("nil lstat info", func(t *testing.T) {
		base, backup, dest := w25RestoreFixture(t)
		err := copyBackupToDest(newW25NilLstatFs(base), backup, dest)
		require.ErrorIs(t, err, ErrRestoreSourceRefused)
		require.Equal(t, "current", string(mustReadDownloaderW7(t, base, dest)))
	})

	t.Run("open error", func(t *testing.T) {
		base, backup, dest := w25RestoreFixture(t)
		sentinel := errors.New("w25 source open failed")
		err := copyBackupToDest(&hookFS{
			Fs: base,
			openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
				if filepath.Clean(name) == filepath.Clean(backup) {
					return nil, sentinel
				}
				return base.OpenFile(name, flag, perm)
			},
		}, backup, dest)
		require.ErrorIs(t, err, sentinel)
		require.Equal(t, "current", string(mustReadDownloaderW7(t, base, dest)))
	})

	t.Run("opened stat error", func(t *testing.T) {
		base, backup, dest := w25RestoreFixture(t)
		sentinel := errors.New("w25 opened stat failed")
		fs := newW25OpenedInfoFs(base, backup, nil, sentinel)
		err := copyBackupToDest(fs, backup, dest)
		require.ErrorIs(t, err, sentinel)
		require.Equal(t, "current", string(mustReadDownloaderW7(t, base, dest)))
	})

	t.Run("opened object non-regular", func(t *testing.T) {
		base, backup, dest := w25RestoreFixture(t)
		dir := filepath.Dir(backup) + "/opened-dir"
		require.NoError(t, base.Mkdir(dir, 0o755))
		info, err := base.Stat(dir)
		require.NoError(t, err)
		fs := newW25OpenedInfoFs(base, backup, info, nil)
		err = copyBackupToDest(fs, backup, dest)
		require.ErrorIs(t, err, ErrRestoreSourceRefused)
		require.Equal(t, "current", string(mustReadDownloaderW7(t, base, dest)))
	})
}

func TestCopyBackupToDestW25_NonRegularBackupRefused(t *testing.T) {
	fs, backup, dest := w25RestoreFixture(t)
	require.NoError(t, fs.Remove(backup))
	require.NoError(t, fs.Mkdir(backup, 0o755))

	err := copyBackupToDest(fs, backup, dest)
	require.ErrorIs(t, err, ErrRestoreSourceRefused)
	require.Contains(t, err.Error(), "restore source")
	require.Equal(t, "current", string(mustReadDownloaderW7(t, fs, dest)))
	info, statErr := fs.Stat(backup)
	require.NoError(t, statErr)
	require.True(t, info.IsDir())
}

func TestCopyBackupToDestW25_SymlinkSwapRefusedAndDestinationUntouched(t *testing.T) {
	if runtime.GOOS == "windows" || restoreSourceNoFollow == 0 {
		t.Skip("symlink swap requires POSIX no-follow support")
	}

	root := t.TempDir()
	backup := filepath.Join(root, "backup.bin")
	oldBackup := backup + ".old"
	victim := filepath.Join(root, "victim.bin")
	dest := filepath.Join(root, "dest.bin")
	require.NoError(t, os.WriteFile(backup, []byte("old"), 0o640))
	require.NoError(t, os.WriteFile(victim, []byte("protected"), 0o640))
	require.NoError(t, os.WriteFile(dest, []byte("current"), 0o644))

	base := afero.NewOsFs()
	var swapped bool
	fs := &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
				if filepath.Clean(name) == filepath.Clean(backup) && !swapped {
					swapped = true
					if err := base.Rename(backup, oldBackup); err != nil {
						return nil, err
					}
					if err := os.Symlink(victim, backup); err != nil {
						return nil, err
					}
				}
				return base.OpenFile(name, flag, perm)
			},
		},
	}
	err := copyBackupToDest(fs, backup, dest)
	require.ErrorIs(t, err, ErrRestoreSourceRefused)
	require.Equal(t, "current", string(mustReadDownloaderW7(t, fs, dest)))
	require.Equal(t, "protected", string(mustReadDownloaderW7(t, fs, victim)))
	info, statErr := os.Lstat(backup)
	require.NoError(t, statErr)
	require.NotZero(t, info.Mode()&os.ModeSymlink)
}

func TestCopyBackupToDestW25_IdentitySwapRefused(t *testing.T) {
	root := t.TempDir()
	backup := filepath.Join(root, "backup.bin")
	replacement := filepath.Join(root, "replacement.bin")
	dest := filepath.Join(root, "dest.bin")
	require.NoError(t, os.WriteFile(backup, []byte("old"), 0o640))
	require.NoError(t, os.WriteFile(replacement, []byte("other"), 0o640))
	require.NoError(t, os.WriteFile(dest, []byte("current"), 0o644))
	info, err := os.Stat(backup)
	require.NoError(t, err)
	if _, _, ok := restoreSourceIdentity(info); !ok {
		t.Skip("platform does not expose source identity")
	}

	base := afero.NewOsFs()
	var swapped bool
	fs := &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if filepath.Clean(name) == filepath.Clean(backup) && !swapped {
				swapped = true
				if err := base.Rename(backup, backup+".old"); err != nil {
					return nil, err
				}
				if err := base.Rename(replacement, backup); err != nil {
					return nil, err
				}
			}
			return base.OpenFile(name, flag, perm)
		},
	}
	err = copyBackupToDest(fs, backup, dest)
	require.ErrorIs(t, err, ErrRestoreSourceRefused)
	require.Equal(t, "current", string(mustReadDownloaderW7(t, fs, dest)))
	require.Equal(t, "other", string(mustReadDownloaderW7(t, fs, backup)))
}

func TestCopyBackupToDestW25_NoFollowFlagIsPassed(t *testing.T) {
	if runtime.GOOS == "windows" || restoreSourceNoFollow == 0 {
		t.Skip("target has no portable O_NOFOLLOW flag")
	}
	root := t.TempDir()
	backup := filepath.Join(root, "backup.bin")
	dest := filepath.Join(root, "dest.bin")
	require.NoError(t, os.WriteFile(backup, []byte("old"), 0o640))
	require.NoError(t, os.WriteFile(dest, []byte("current"), 0o644))
	base := afero.NewOsFs()
	var flags int
	fs := &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if filepath.Clean(name) == filepath.Clean(backup) {
				flags = flag
			}
			return base.OpenFile(name, flag, perm)
		},
	}

	require.NoError(t, copyBackupToDest(fs, backup, dest))
	require.NotZero(t, flags&restoreSourceNoFollow)
	require.Equal(t, "old", string(mustReadDownloaderW7(t, fs, dest)))
}

func TestInstallOverwritingW25_ConfirmReleaseRearmFailureKeepsOriginalError(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/W25-CONFIRM-REARM-ERR/poster.jpg"
	staged := dest + ".tmp"
	require.NoError(t, base.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))

	releaseErr := errors.New("w25 release failed")
	rearmErr := errors.New("w25 re-arm failed")
	var stagingCalls int
	fs := &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if strings.Contains(name, ".dlrstr.") {
				stagingCalls++
				if stagingCalls >= 2 {
					return nil, rearmErr
				}
			}
			return base.OpenFile(name, flag, perm)
		},
	}
	recorder := &w25ConfirmRollbackLedger{
		armedTestLedger: &armedTestLedger{}, fs: fs,
		confirmErr: errors.New("w25 confirmation failed"), releaseErr: releaseErr,
	}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())

	_, _, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID: "w25-confirm-rearm-err", recorder: recorder,
	})
	require.ErrorIs(t, err, releaseErr)
	require.Len(t, recorder.get(), 1, "failed release leaves ownership armed")
	records := recorder.get()
	_, statErr := base.Stat(records[0].backupPath)
	require.ErrorIs(t, statErr, os.ErrNotExist, "failed re-arm must not claim a backup exists")
	require.Equal(t, "old", string(mustReadDownloaderW7(t, fs, dest)))
}

func TestCopyBackupToDestW25_SymlinkBackupRefusedBeforeOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs elevated privilege on Windows")
	}
	root := t.TempDir()
	backup := filepath.Join(root, "backup.bin")
	victim := filepath.Join(root, "victim.bin")
	dest := filepath.Join(root, "dest.bin")
	require.NoError(t, os.WriteFile(victim, []byte("protected"), 0o640))
	require.NoError(t, os.WriteFile(dest, []byte("current"), 0o644))
	if err := os.Symlink(victim, backup); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	err := copyBackupToDest(afero.NewOsFs(), backup, dest)
	require.ErrorIs(t, err, ErrRestoreSourceRefused)
	require.Equal(t, "current", string(mustReadDownloaderW7(t, afero.NewOsFs(), dest)))
	require.Equal(t, "protected", string(mustReadDownloaderW7(t, afero.NewOsFs(), victim)))
}
