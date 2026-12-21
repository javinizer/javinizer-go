package downloader

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

var (
	covW14BReleaseErr   = errors.New("w14b release wedged")
	covW14BInstallErr   = errors.New("w14b staged install wedged")
	covW14BRearmErr     = errors.New("w14b re-arm staging wedged")
	covW14BStatErr      = errors.New("w14b backup stat wedged")
	covW14BNoClobberErr = errors.New("w14b existing backup was clobbered")
)

func newPathNormalizingChmodFs(base afero.Fs) *hookFS {
	return &hookFS{
		Fs: base,
		chmod: func(name string, mode os.FileMode) error {
			return base.Chmod(filepath.FromSlash(name), mode)
		},
	}
}

type covW14BReleaseFailingLedger struct {
	*armedTestLedger
	releaseErr error
	releases   int
}

func (l *covW14BReleaseFailingLedger) ReleaseReplacement(context.Context, string, string, string) error {
	l.releases++
	return l.releaseErr
}

func TestInstallOverwriting_RetractionFailureRearmsBackup(t *testing.T) {
	base := afero.NewMemMapFs()
	chmodFS := newPathNormalizingChmodFs(base)
	dir := "/out/W14B-REARM"
	dest := dir + "/poster.jpg"
	staged := dest + ".tmp"
	old := []byte("original bytes")
	mode := os.FileMode(0o601)
	mtime := time.Unix(123456789, 123456000)

	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dest, old, mode))
	require.NoError(t, chmodFS.Chmod(dest, mode))
	require.NoError(t, base.Chtimes(dest, mtime, mtime))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new bytes"), 0o644))

	fs := newRejectStagedRenameFS(chmodFS)
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	recorder := &covW14BReleaseFailingLedger{
		armedTestLedger: &armedTestLedger{},
		releaseErr:      covW14BReleaseErr,
	}

	_, _, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID:     "w14b-rearm",
		recorder: recorder,
	})
	require.ErrorContains(t, err, "staged install rejected")
	require.Equal(t, 1, recorder.releases)

	records := recorder.get()
	require.Len(t, records, 1, "release failure leaves the journal entry armed")
	backup := records[0].backupPath

	got, readErr := afero.ReadFile(base, dest)
	require.NoError(t, readErr)
	require.Equal(t, old, got, "rollback leaves the restored destination bytes in place")

	backupBytes, readErr := afero.ReadFile(base, backup)
	require.NoError(t, readErr, "release failure must re-arm the journaled backup")
	require.Equal(t, old, backupBytes)
	backupInfo, statErr := base.Stat(backup)
	require.NoError(t, statErr, "a later ReleaseReplacement/revert stat must remain usable")
	require.Equal(t, mode.Perm(), backupInfo.Mode().Perm())
	require.Equal(t, mtime.UnixNano(), backupInfo.ModTime().UnixNano())
}

// Wave-16 (codex P2) supersedes this pin: it used to capture the
// Stat-success ACCEPTANCE of an occupied backup name as idempotent success.
// The wave-16 contract is the refusal: the rollback that prompts a re-arm
// removed the journal's verified backup first, so an object occupying the
// name afterwards is FOREIGN, and accepting its bytes would arm the journal
// entry against them — a later revert/sweep would restore them over the
// destination and delete them. The refusal preserves both sides
// byte-identical and reports the typed collision class.
func TestRearmReplacementBackup_OccupiedBackupNameIsRefused(t *testing.T) {
	fs := newPathNormalizingChmodFs(afero.NewMemMapFs())
	dir := "/out/W14B-IDEMPOTENT"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak.0123456789abcdef"
	backupBytes := []byte("foreign bytes at the backup name")
	backupMode := os.FileMode(0o640)
	backupMTime := time.Unix(222222222, 222222000)

	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("restored destination"), 0o600))
	require.NoError(t, afero.WriteFile(fs, backup, backupBytes, backupMode))
	require.NoError(t, fs.Chmod(backup, backupMode))
	require.NoError(t, fs.Chtimes(backup, backupMTime, backupMTime))

	err := rearmReplacementBackup(fs, dest, backup)
	require.ErrorIs(t, err, fsutil.ErrPublishCollision, "an occupied backup name is the refusal class")
	require.ErrorContains(t, err, "refused")
	got, readErr := afero.ReadFile(fs, backup)
	require.NoError(t, readErr)
	require.Equal(t, backupBytes, got, "the foreign object at the backup name is never clobbered")
	info, statErr := fs.Stat(backup)
	require.NoError(t, statErr)
	require.Equal(t, backupMode.Perm(), info.Mode().Perm())
	require.Equal(t, backupMTime.UnixNano(), info.ModTime().UnixNano())
	got, readErr = afero.ReadFile(fs, dest)
	require.NoError(t, readErr)
	require.Equal(t, "restored destination", string(got), "the restored destination is untouched")
}

func TestInstallOverwriting_RetractionFailureWithPreexistingBackupDoesNotClobber(t *testing.T) {
	base := afero.NewMemMapFs()
	chmodFS := newPathNormalizingChmodFs(base)
	dir := "/out/W14B-IDEMPOTENT-ROLLBACK"
	dest := dir + "/poster.jpg"
	staged := dest + ".tmp"
	old := []byte("original bytes")

	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dest, old, 0o601))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new bytes"), 0o644))

	var destOpens int
	fs := &hookFS{
		Fs: chmodFS,
		open: func(name string) (afero.File, error) {
			if filepath.Clean(name) == filepath.Clean(dest) {
				destOpens++
				return nil, covW14BNoClobberErr
			}
			return chmodFS.Open(name)
		},
		rename: func(oldname, newname string) error {
			if filepath.Clean(newname) == filepath.Clean(dest) && strings.HasSuffix(oldname, ".tmp") {
				return covW14BInstallErr
			}
			if filepath.Clean(newname) == filepath.Clean(dest) && strings.Contains(filepath.Base(oldname), ".dlbak.") {
				data, err := afero.ReadFile(chmodFS, oldname)
				if err != nil {
					return err
				}
				info, err := chmodFS.Stat(oldname)
				if err != nil {
					return err
				}
				if err := afero.WriteFile(chmodFS, newname, data, info.Mode().Perm()); err != nil {
					return err
				}
				if err := chmodFS.Chmod(newname, info.Mode().Perm()); err != nil {
					return err
				}
				return chmodFS.Chtimes(newname, info.ModTime(), info.ModTime())
			}
			return chmodFS.Rename(oldname, newname)
		},
	}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	recorder := &covW14BReleaseFailingLedger{
		armedTestLedger: &armedTestLedger{},
		releaseErr:      covW14BReleaseErr,
	}

	_, _, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID:     "w14b-pre-rearmed",
		recorder: recorder,
	})
	require.ErrorContains(t, err, covW14BInstallErr.Error())
	require.Equal(t, 1, recorder.releases)
	require.Zero(t, destOpens, "existing backup makes re-arm return before opening the restored destination")
	records := recorder.get()
	require.Len(t, records, 1, "entry kept pending persisted journal state")
	require.Len(t, recorder.getPendings(), 1,
		"wave-19: the occupied-name refusal converts the armed entry to rearm-refused restore-pending")
	backupBytes, readErr := afero.ReadFile(base, records[0].backupPath)
	require.NoError(t, readErr)
	require.Equal(t, old, backupBytes, "pre-existing re-arm remains untouched")
}

func TestRearmReplacementBackup_BackupStatFailure(t *testing.T) {
	base := afero.NewMemMapFs()
	backup := "/out/W14B-STAT/poster.jpg.dlbak.0123456789abcdef"
	fs := &hookFS{
		Fs: base,
		stat: func(name string) (os.FileInfo, error) {
			if filepath.Clean(name) == filepath.Clean(backup) {
				return nil, covW14BStatErr
			}
			return base.Stat(name)
		},
	}

	err := rearmReplacementBackup(fs, "/out/W14B-STAT/poster.jpg", backup)
	require.ErrorIs(t, err, covW14BStatErr)
}

func newCovW14BRearmFailureFS(base afero.Fs, dest string) *hookFS {
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if strings.Contains(name, ".dlrstr.") {
				return nil, covW14BRearmErr
			}
			return base.OpenFile(name, flag, perm)
		},
		rename: func(oldname, newname string) error {
			if filepath.Clean(newname) == filepath.Clean(dest) && strings.HasSuffix(oldname, ".tmp") {
				return covW14BInstallErr
			}
			return base.Rename(oldname, newname)
		},
	}
}

func TestInstallOverwriting_RetractionFailureRearmFailureIsLoggedAndOriginalErrorReturned(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/out/W14B-REARM-ERR"
	dest := dir + "/poster.jpg"
	staged := dest + ".tmp"
	old := []byte("original bytes")

	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dest, old, 0o644))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new bytes"), 0o644))

	fs := newCovW14BRearmFailureFS(base, dest)
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	recorder := &covW14BReleaseFailingLedger{
		armedTestLedger: &armedTestLedger{},
		releaseErr:      covW14BReleaseErr,
	}

	_, _, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID:     "w14b-rearm-error",
		recorder: recorder,
	})
	require.ErrorContains(t, err, covW14BInstallErr.Error(), "re-arm failure must not replace the rollback error")
	require.Equal(t, 1, recorder.releases)
	records := recorder.get()
	require.Len(t, records, 1)
	_, statErr := base.Stat(records[0].backupPath)
	require.Error(t, statErr, "a failed re-arm must not claim a usable backup exists")
	got, readErr := afero.ReadFile(base, dest)
	require.NoError(t, readErr)
	require.Equal(t, old, got)
}
