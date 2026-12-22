//go:build !windows

package downloader

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func w30SwapPlant(t *testing.T, staged string) {
	t.Helper()
	require.NoError(t, os.Rename(staged, staged+".w30-away"))
	mustWriteOS(t, staged, "foreign window plant")
}

func TestRollbackW30_PlantedBetweenVerifyAndPublishRepublishesGenuine(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak.0123")
	mustWriteOS(t, dest, "new-download")
	mustWriteOS(t, backup, "pre-existing-bytes")
	attacked := 0
	wedge := func(fsys afero.Fs, src, dst string) error {
		if attacked == 0 {
			w30SwapPlant(t, src)
			attacked++
		}
		return fsutil.ReplaceFile(fsys, src, dst)
	}
	facts, err := copyBackupToDestPublish(fs, backup, dest, wedge, false, nil)
	require.NoError(t, err)
	require.True(t, facts.restored.known)
	require.NotNil(t, facts.copied)
	curInfo, serr := os.Lstat(dest)
	require.NoError(t, serr)
	require.Equal(t, facts.restored.size, curInfo.Size())
	require.Equal(t, 1, attacked)
	requireBodyOS(t, dest, "pre-existing-bytes")
	requireBodyOS(t, backup, "pre-existing-bytes")
	entries, derr := os.ReadDir(dir)
	require.NoError(t, derr)
	for _, e := range entries {
		require.NotContains(t, string(mustReadOS(t, filepath.Join(dir, e.Name()))), "foreign window plant")
	}
}

func TestRollbackW30_RearmPlantPreservedTypedForeignOccupantRefusal(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak.4567")
	mustWriteOS(t, dest, "dest-bytes")
	wedge := func(fsys afero.Fs, src, dst string) error {
		w30SwapPlant(t, src)
		return fsutil.PublishNoReplace(fsys, src, dst)
	}
	_, err := copyBackupToDestPublish(fs, dest, backup, wedge, true, nil)
	require.ErrorIs(t, err, fsutil.ErrPublishStagedForeignOccupant)
	require.ErrorIs(t, err, fsutil.ErrPublishStagedIdentityBreak)
	require.ErrorContains(t, err, "swap rollback")
	require.NotErrorIs(t, err, fsutil.ErrPublishStagedExhausted)
	requireBodyOS(t, backup, "foreign window plant")
	requireBodyOS(t, dest, "dest-bytes")
}

func TestRollbackW30_PreVerifyPlantRefusesIdentity(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	dest, backup, victim := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak.89ab"), filepath.Join(dir, "victim.txt")
	mustWriteOS(t, dest, "new-download")
	mustWriteOS(t, backup, "pre-existing-bytes")
	mustWriteOS(t, victim, "victim")
	var calls []string
	prev := restoreStagingOwnershipFn
	restoreStagingOwnershipFn = func(f afero.Fs, staged afero.File, source os.FileInfo) {
		if staged != nil {
			calls = append(calls, staged.Name())
		}
		prev(f, staged, source)
		if staged != nil {
			require.NoError(t, os.Rename(staged.Name(), staged.Name()+".planted-away"))
			require.NoError(t, os.Symlink(victim, staged.Name()))
		}
	}
	t.Cleanup(func() { restoreStagingOwnershipFn = prev })
	err := copyBackupToDest(fs, backup, dest)
	require.ErrorIs(t, err, fsutil.ErrPublishStagedVerify)
	require.ErrorIs(t, err, fsutil.ErrStagedIdentityMismatch)
	require.True(t, strings.HasPrefix(err.Error(), "stage rollback identity:"), "got %v", err)
	require.NotEmpty(t, calls)
	linkInfo, lerr := os.Lstat(calls[0])
	require.NoError(t, lerr)
	require.NotZero(t, linkInfo.Mode()&os.ModeSymlink)
	requireBodyOS(t, dest, "new-download")
	requireBodyOS(t, backup, "pre-existing-bytes")
}

func TestW64_CaptureReplacementBackupFacts_DeferLstatFail(t *testing.T) {
	base := afero.NewMemMapFs()
	backup, payload := "/w64/defer-lstat", []byte("w64 defer-lstat payload")
	require.NoError(t, afero.WriteFile(base, backup, payload, 0o644))
	calls := 0
	fs := newLstatFS(base, func(name string) (os.FileInfo, bool, error) {
		if name == backup {
			calls++
			if calls == 2 {
				return nil, false, errors.New("w64 defer lstat wedge")
			}
		}
		return baseLstat(base, name)
	})
	facts, err := captureReplacementBackupFacts(fs, backup)
	require.NoError(t, err)
	require.Equal(t, int64(len(payload)), facts.Size)
	require.Equal(t, sha256Hex(payload), facts.SHA256)
	require.Equal(t, 2, calls)
}

func TestW64_CaptureReplacementBackupFacts_OsFsSameFileMismatch(t *testing.T) {
	dir := t.TempDir()
	backup, subPath := filepath.Join(dir, "poster.jpg.dlbak"), filepath.Join(dir, "substitute")
	payload, substitute := []byte("w64 osfs original backup bytes"), []byte("w64 osfs substitute of a different length")
	require.NoError(t, os.WriteFile(backup, payload, 0o644))
	origMtime, subMtime := time.Unix(1_000_000_000, 0), time.Unix(2_000_000_000, 0)
	require.NoError(t, os.Chtimes(backup, origMtime, origMtime))
	require.NoError(t, os.WriteFile(subPath, substitute, 0o644))
	require.NoError(t, os.Chtimes(subPath, subMtime, subMtime))
	var swapped atomic.Bool
	prev := restoreOpenReplacementSource
	restoreOpenReplacementSource = func(fsys afero.Fs, backupPath string) (afero.File, error) {
		f, err := prev(fsys, backupPath)
		if err != nil {
			return nil, err
		}
		if !swapped.Swap(true) {
			if runtime.GOOS == "windows" {
				if rerr := os.Remove(backupPath); rerr != nil {
					return nil, rerr
				}
			}
			if rerr := os.Rename(subPath, backupPath); rerr != nil {
				return nil, rerr
			}
		}
		return f, nil
	}
	t.Cleanup(func() { restoreOpenReplacementSource = prev })
	facts, err := captureReplacementBackupFacts(afero.NewOsFs(), backup)
	require.NoError(t, err)
	require.Equal(t, int64(len(payload)), facts.Size)
	require.Equal(t, sha256Hex(payload), facts.SHA256)
	cur, sErr := os.Stat(backup)
	require.NoError(t, sErr)
	require.Equal(t, subMtime.Unix(), cur.ModTime().Unix())
	require.Equal(t, substitute, mustReadOS(t, backup))
}

func TestW64_CaptureReplacementBackupFacts_MemMapFsBranchLegs(t *testing.T) {
	t.Run("name_size_identical_restores_mtime", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		backup, payload := "/w64/mem-ident", []byte("w64 mem identical payload")
		captured := time.Unix(1_000_000_000, 0)
		require.NoError(t, afero.WriteFile(fs, backup, payload, 0o644))
		require.NoError(t, fs.Chtimes(backup, captured, captured))
		facts, err := captureReplacementBackupFacts(fs, backup)
		require.NoError(t, err)
		require.Equal(t, int64(len(payload)), facts.Size)
		require.Equal(t, sha256Hex(payload), facts.SHA256)
		info, sErr := fs.Stat(backup)
		require.NoError(t, sErr)
		require.Equal(t, captured.Unix(), info.ModTime().Unix())
	})
	t.Run("name_size_mismatch_skips_chtimes", func(t *testing.T) {
		base := afero.NewMemMapFs()
		backup, sub, payload := "/w64/mem-swap", "/w64/mem-substitute", []byte("w64 mem original payload")
		captured := time.Unix(1_000_000_000, 0)
		require.NoError(t, afero.WriteFile(base, backup, payload, 0o644))
		require.NoError(t, base.Chtimes(backup, captured, captured))
		mustWrite(t, base, sub, "w64 mem substitute of a different length")
		var done atomic.Bool
		fs := newOpenFileFS(base, func(name string, flags int, perm os.FileMode) (afero.File, error) {
			fh, err := base.OpenFile(name, flags, perm)
			if err == nil && name == backup && done.CompareAndSwap(false, true) {
				_ = base.Rename(sub, backup)
			}
			return fh, err
		})
		facts, err := captureReplacementBackupFacts(fs, backup)
		require.NoError(t, err)
		require.Equal(t, int64(len(payload)), facts.Size)
		require.Equal(t, sha256Hex(payload), facts.SHA256)
		info, sErr := base.Stat(backup)
		require.NoError(t, sErr)
		require.NotEqual(t, captured.Unix(), info.ModTime().Unix())
		requireBody(t, base, backup, "w64 mem substitute of a different length")
	})
}
