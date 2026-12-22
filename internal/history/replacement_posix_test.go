//go:build !windows

package history

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

type ownershipHandoff struct {
	staged   string
	uid, gid int
	haveIDs  bool
}

func swapRestoreOwnership(t *testing.T, hook func(h ownershipHandoff)) *[]ownershipHandoff {
	t.Helper()
	calls := new([]ownershipHandoff)
	prev := restoreStagingOwnershipFn
	restoreStagingOwnershipFn = func(_ afero.Fs, staged afero.File, source os.FileInfo) {
		name := ""
		if staged != nil {
			name = staged.Name()
		}
		h := ownershipHandoff{staged: name}
		if st, ok := source.Sys().(*syscall.Stat_t); ok {
			h.uid, h.gid, h.haveIDs = int(st.Uid), int(st.Gid), true
		}
		*calls = append(*calls, h)
		if hook != nil {
			hook(h)
		}
	}
	t.Cleanup(func() { restoreStagingOwnershipFn = prev })
	return calls
}

func ownershipOf(t *testing.T, path string) (int, int) {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	st, ok := info.Sys().(*syscall.Stat_t)
	require.True(t, ok)
	return int(st.Uid), int(st.Gid)
}

func swapPlantSymlink(t *testing.T, victim string) func(ownershipHandoff) {
	return func(h ownershipHandoff) {
		require.NoError(t, os.Rename(h.staged, h.staged+".planted-away"))
		require.NoError(t, os.Symlink(victim, h.staged))
	}
}

func swapPlantRegular(t *testing.T, staged string) {
	t.Helper()
	require.NoError(t, os.Rename(staged, staged+".away"))
	require.NoError(t, os.WriteFile(staged, []byte("foreign window plant"), 0o644))
}

func stubCompletedIdentityPublish(t *testing.T, substitute []byte) {
	t.Helper()
	prev := publishStagedBoundInfoFn
	publishStagedBoundInfoFn = func(p fsutil.StagedPublish) (os.FileInfo, error) {
		stagedBytes, err := afero.ReadFile(p.FS, p.Staged)
		require.NoError(t, err)
		require.NoError(t, afero.WriteFile(p.FS, p.Dest, stagedBytes, 0o644))
		_ = p.FS.Remove(p.Staged)
		if p.Handle != nil {
			_ = p.Handle.Close()
		}
		info, err := lstatRestoreSource(p.FS, p.Dest)
		require.NoError(t, err)
		if substitute != nil {
			require.NoError(t, afero.WriteFile(p.FS, p.Dest, substitute, 0o644))
		}
		return info, fmt.Errorf("staged times skipped: %w: %w", syscall.ENOSYS, fsutil.ErrPublishCompleted)
	}
	t.Cleanup(func() { publishStagedBoundInfoFn = prev })
}

func TestRestoreAndRearmOwnership_POSIX(t *testing.T) {
	t.Run("restore hands backup ownership before swap", func(t *testing.T) {
		fs, dir := afero.NewOsFs(), t.TempDir()
		dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak."+p3HexA)
		mustWriteFile(t, fs, backup, "original bytes", 0o640)
		mustWriteFile(t, fs, dest, "current bytes", 0o644)
		uid, gid := ownershipOf(t, backup)
		calls := swapRestoreOwnership(t, func(h ownershipHandoff) {
			require.Equal(t, "original bytes", mustReadOSFile(t, h.staged))
			require.Equal(t, "current bytes", mustReadOSFile(t, dest))
		})
		require.NoError(t, copyRestoreBytes(fs, backup, dest))
		require.Len(t, *calls, 1)
		require.True(t, (*calls)[0].haveIDs && (*calls)[0].uid == uid && (*calls)[0].gid == gid)
		require.Equal(t, "original bytes", mustReadOSFile(t, dest))
	})
	t.Run("real helper and sweep handoff", func(t *testing.T) {
		fs, dir, repo := afero.NewOsFs(), t.TempDir(), newP3OpRepo()
		dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak."+p3HexC)
		mustWriteFile(t, fs, backup, "original bytes", 0o640)
		mustWriteFile(t, fs, dest, "current bytes", 0o644)
		require.NoError(t, copyRestoreBytes(fs, backup, dest))
		require.Equal(t, "original bytes", mustReadOSFile(t, dest))

		d2, b2 := filepath.Join(t.TempDir(), "poster.jpg"), ""
		b2 = d2 + ".dlbak." + p3HexA
		mustWriteFile(t, fs, b2, "original bytes", 0o640)
		uid, gid := ownershipOf(t, b2)
		op := journalRow(t, repo, "j-sw", "SW", d2, b2, 1, models.RevertStatusApplied)
		calls := swapRestoreOwnership(t, nil)
		healed, err := NewReplacementSweeper(fs, repo).Sweep(context.Background())
		require.True(t, err == nil && healed == 1 && len(*calls) == 1 && (*calls)[0].uid == uid && (*calls)[0].gid == gid)
		require.Empty(t, readReplacements(t, repo, op.ID))
	})
	t.Run("rearm preserves mode and ownership, nil info skips", func(t *testing.T) {
		fs, dir := afero.NewOsFs(), t.TempDir()
		dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak.0123456789abcdef")
		mustWriteFile(t, fs, dest, "rearm-bytes", 0o664)
		require.NoError(t, os.Chmod(dest, 0o664))
		mtime := time.Unix(1700000000, 0)
		info, _ := os.Stat(dest)
		calls := swapRestoreOwnership(t, nil)
		require.NoError(t, rearmReplacementBackup(fs, dest, backup, info))
		require.True(t, len(*calls) == 1 && (*calls)[0].haveIDs && strings.Contains(filepath.Base((*calls)[0].staged), rearmStagingSuffix))
		require.Equal(t, "rearm-bytes", mustReadOSFile(t, backup))
		fi, _ := os.Stat(backup)
		require.True(t, fi.Mode().Perm() == 0o664 && !fi.ModTime().Before(mtime.Add(-2*time.Second)))

		calls = swapRestoreOwnership(t, nil)
		require.NoError(t, rearmReplacementBackup(fs, dest, backup+".nil", nil))
		require.Empty(t, *calls)
	})
}

func TestRestoreAndRearmPlants_POSIX(t *testing.T) {
	t.Run("rearm symlink plant refused", func(t *testing.T) {
		fs, dir := afero.NewOsFs(), t.TempDir()
		dest, backup, victim := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak."+p3HexA), filepath.Join(dir, "victim.txt")
		mustWriteFile(t, fs, dest, "rearm-bytes", 0o664)
		mustWriteFile(t, fs, victim, "victim", 0o600)
		info, _ := os.Stat(dest)
		calls := swapRestoreOwnership(t, swapPlantSymlink(t, victim))
		publishes := 0
		prev := rearmPublishFn
		rearmPublishFn = func(f afero.Fs, s, d string) error { publishes++; return prev(f, s, d) }
		t.Cleanup(func() { rearmPublishFn = prev })
		err := rearmReplacementBackup(fs, dest, backup, info)
		require.ErrorIs(t, err, fsutil.ErrStagedIdentityMismatch)
		require.True(t, publishes == 0 && len(*calls) == 1 && rearmPendingKind(err) == models.RestorePendingKindRearmRefused)
		require.False(t, fsutil.PublishRefusal(err) || fsutil.PublishCompleted(err))
	})
	t.Run("restore symlink plant keeps identity wrap", func(t *testing.T) {
		fs, dir := afero.NewOsFs(), t.TempDir()
		dest, backup, victim := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak."+p3HexB), filepath.Join(dir, "victim.txt")
		mustWriteFile(t, fs, dest, "current-bytes", 0o644)
		mustWriteFile(t, fs, backup, "original-bytes", 0o640)
		mustWriteFile(t, fs, victim, "victim", 0o600)
		calls := swapRestoreOwnership(t, swapPlantSymlink(t, victim))
		err := copyRestoreBytes(fs, backup, dest)
		require.ErrorIs(t, err, fsutil.ErrPublishStagedVerify)
		require.ErrorIs(t, err, fsutil.ErrStagedIdentityMismatch)
		require.True(t, strings.HasPrefix(err.Error(), "stage restore identity:") && len(*calls) == 1)
		require.Equal(t, "current-bytes", mustReadOSFile(t, dest))
	})
	t.Run("mid-publish plants", func(t *testing.T) {
		fs, dir := afero.NewOsFs(), t.TempDir()
		dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak."+p3HexA)
		mustWriteFile(t, fs, dest, "current-bytes", 0o644)
		mustWriteFile(t, fs, backup, "original-bytes", 0o640)
		attacked := 0
		_, err := copyRestoreBytesPublish(fs, backup, dest, func(f afero.Fs, s, d string) error {
			if attacked == 0 {
				swapPlantRegular(t, s)
				attacked++
			}
			return fsutil.ReplaceFile(f, s, d)
		}, false, nil)
		require.NoError(t, err)
		require.Equal(t, "original-bytes", mustReadOSFile(t, dest))

		d2, b2 := filepath.Join(t.TempDir(), "poster.jpg"), ""
		b2 = d2 + ".dlbak." + p3HexB
		mustWriteFile(t, fs, b2, "original-bytes", 0o640)
		_, err = copyRestoreBytesPublish(fs, b2, d2, func(f afero.Fs, s, d string) error {
			swapPlantRegular(t, s)
			return fsutil.PublishNoReplace(f, s, d)
		}, true, nil)
		require.ErrorIs(t, err, fsutil.ErrPublishStagedForeignOccupant)
		require.Equal(t, "foreign window plant", mustReadOSFile(t, d2))

		d3 := filepath.Join(t.TempDir(), "poster.jpg")
		b3 := d3 + ".dlbak." + p3HexA
		mustWriteFile(t, fs, d3, "rearm-bytes", 0o664)
		info, _ := os.Stat(d3)
		prev := rearmPublishFn
		rearmPublishFn = func(f afero.Fs, s, d string) error {
			swapPlantRegular(t, s)
			return prev(f, s, d)
		}
		t.Cleanup(func() { rearmPublishFn = prev })
		err = rearmReplacementBackup(fs, d3, b3, info)
		require.ErrorIs(t, err, fsutil.ErrPublishStagedForeignOccupant)
		require.Equal(t, models.RestorePendingKindRearmRefused, rearmPendingKind(err))
		require.Equal(t, "foreign window plant", mustReadOSFile(t, b3))
	})
}

func TestCompletedIdentityConvergesAndDriftRefuses_POSIX(t *testing.T) {
	t.Run("reverter and sweep converge", func(t *testing.T) {
		fs, repo := afero.NewOsFs(), newP3OpRepo()
		op, dest, backup := w25ArmedOpInDir(t, fs, repo, t.TempDir(), "W61A", []byte("new poster"), []byte("original poster"), "stamped")
		stubCompletedIdentityPublish(t, nil)
		restored, err := NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
		require.True(t, err == nil && restored[dest] && p3ReadFile(t, fs, dest) == "original poster")
		statOrMissing(t, fs, backup, false)
		require.Empty(t, readReplacements(t, repo, op.ID))

		op2, dest2, backup2 := w25SweepCrashOpInDir(t, fs, repo, t.TempDir(), "W61B", []byte("original bytes"), "stamped")
		healed, err := NewReplacementSweeper(fs, repo).Sweep(context.Background())
		require.True(t, err == nil && healed == 1 && p3ReadFile(t, fs, dest2) == "original bytes")
		statOrMissing(t, fs, backup2, false)
		require.Empty(t, readReplacements(t, repo, op2.ID))
	})
	t.Run("drift refuses without consumption", func(t *testing.T) {
		fs, repo := afero.NewMemMapFs(), newP3OpRepo()
		op, dest, backup := w25ArmedOp(t, fs, repo, "W61C", []byte("new poster"), []byte("original poster"), "stamped")
		stubCompletedIdentityPublish(t, []byte("foreign substitute"))
		restored, err := NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
		require.ErrorContains(t, err, "no longer names the restored object")
		require.True(t, restored[dest] && p3ReadFile(t, fs, backup) == "original poster" && p3ReadFile(t, fs, dest) == "foreign substitute")
		require.False(t, readReplacements(t, repo, op.ID)[0].RestorePending)
	})
}
