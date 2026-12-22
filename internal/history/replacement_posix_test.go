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

type ownershipHandoffW8 struct {
	staged   string
	uid, gid int
	haveIDs  bool
}

func swapRestoreOwnershipW8(t *testing.T, hook func(h ownershipHandoffW8)) *[]ownershipHandoffW8 {
	t.Helper()
	calls := new([]ownershipHandoffW8)
	prev := restoreStagingOwnershipFn
	restoreStagingOwnershipFn = func(_ afero.Fs, staged afero.File, source os.FileInfo) {
		name := ""
		if staged != nil {
			name = staged.Name()
		}
		h := ownershipHandoffW8{staged: name}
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

func ownershipOfW8(t *testing.T, path string) (int, int) {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	st, ok := info.Sys().(*syscall.Stat_t)
	require.True(t, ok)
	return int(st.Uid), int(st.Gid)
}

func swapPlantSymlink(t *testing.T, victim string) func(ownershipHandoffW8) {
	return func(h ownershipHandoffW8) {
		require.NoError(t, os.Rename(h.staged, h.staged+".planted-away"))
		require.NoError(t, os.Symlink(victim, h.staged))
	}
}

func w30SwapPlant(t *testing.T, staged string) {
	t.Helper()
	require.NoError(t, os.Rename(staged, staged+".w30-away"))
	require.NoError(t, os.WriteFile(staged, []byte("foreign window plant"), 0o644))
}

func w61CompletedIdentityPublish(t *testing.T, substitute []byte) {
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

func TestRestoreOwnershipW8_HistoryRestoreHandsBackupOwnershipBeforeSwap(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak."+p3HexA)
	mustWriteFile(t, fs, backup, "original bytes", 0o640)
	mustWriteFile(t, fs, dest, "current bytes", 0o644)
	uid, gid := ownershipOfW8(t, backup)
	calls := swapRestoreOwnershipW8(t, func(h ownershipHandoffW8) {
		require.Equal(t, "original bytes", mustReadOSFile(t, h.staged))
		require.Equal(t, "current bytes", mustReadOSFile(t, dest))
	})
	require.NoError(t, copyRestoreBytes(fs, backup, dest))
	require.Len(t, *calls, 1)
	h := (*calls)[0]
	require.True(t, h.haveIDs)
	require.Equal(t, uid, h.uid)
	require.Equal(t, gid, h.gid)
	require.True(t, strings.HasPrefix(h.staged, dest+".rstr."))
	require.Equal(t, "original bytes", mustReadOSFile(t, dest))
	require.Equal(t, "original bytes", mustReadOSFile(t, backup))
}

func TestRestoreOwnershipW8_EpermOwnershipHandoffStillRestores(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak."+p3HexB)
	mustWriteFile(t, fs, backup, "original bytes", 0o600)
	mustWriteFile(t, fs, dest, "current bytes", 0o644)
	calls := swapRestoreOwnershipW8(t, nil)
	require.NoError(t, copyRestoreBytes(fs, backup, dest))
	require.Len(t, *calls, 1)
	require.Equal(t, "original bytes", mustReadOSFile(t, dest))
	statOrMissing(t, fs, backup, true)
}

func TestRestoreOwnershipW8_RealHelperRestoreSucceedsRegardlessOfChownOutcome(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak."+p3HexC)
	mustWriteFile(t, fs, backup, "original bytes", 0o640)
	mustWriteFile(t, fs, dest, "current bytes", 0o644)
	require.NoError(t, copyRestoreBytes(fs, backup, dest))
	require.Equal(t, "original bytes", mustReadOSFile(t, dest))
}

func TestRestoreOwnershipW8_StartupSweepRestoreHandsBackupOwnership(t *testing.T) {
	fs, dir, repo := afero.NewOsFs(), t.TempDir(), newP3OpRepo()
	dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak."+p3HexA)
	mustWriteFile(t, fs, backup, "original bytes", 0o640)
	uid, gid := ownershipOfW8(t, backup)
	op := journalRow(t, repo, "job-w8-sweep", "W8-SWEEP", dest, backup, 1, models.RevertStatusApplied)
	calls := swapRestoreOwnershipW8(t, nil)
	healed, err := NewReplacementSweeper(fs, repo).Sweep(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, healed)
	require.Len(t, *calls, 1)
	h := (*calls)[0]
	require.True(t, h.haveIDs)
	require.Equal(t, uid, h.uid)
	require.Equal(t, gid, h.gid)
	require.True(t, strings.HasPrefix(h.staged, dest+".rstr."))
	require.Equal(t, "original bytes", mustReadOSFile(t, dest))
	require.Empty(t, readReplacements(t, repo, op.ID))
}

func TestRearmReplacementBackupW14_PreservesOwnershipModeAndTimes(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak.0123456789abcdef")
	mustWriteFile(t, fs, dest, "rearm-bytes", 0o664)
	require.NoError(t, os.Chmod(dest, 0o664))
	mtime := time.Unix(1700000000, 0)
	info, err := os.Stat(dest)
	require.NoError(t, err)
	calls := swapRestoreOwnershipW8(t, nil)
	require.NoError(t, rearmReplacementBackup(fs, dest, backup, info))
	require.Len(t, *calls, 1)
	staged := (*calls)[0].staged
	require.True(t, strings.HasPrefix(staged, backup) && strings.Contains(filepath.Base(staged), rearmStagingSuffix))
	require.True(t, (*calls)[0].haveIDs)
	require.Equal(t, "rearm-bytes", mustReadOSFile(t, backup))
	fi, err := os.Stat(backup)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o664), fi.Mode().Perm())
	require.True(t, fi.ModTime().Equal(mtime) || fi.ModTime().Equal(info.ModTime()) || !fi.ModTime().Before(mtime.Add(-2*time.Second)))
}

func TestRearmReplacementBackupW14_NilInfoSkipsOwnership(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak.1023456789abcdef")
	mustWriteFile(t, fs, dest, "x", 0o600)
	calls := swapRestoreOwnershipW8(t, nil)
	require.NoError(t, rearmReplacementBackup(fs, dest, backup, nil))
	require.Empty(t, *calls)
}

func TestRearmW29_SymlinkPlantOnStagedNameRefusesBeforePublish(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	dest, backup, victim := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak."+p3HexA), filepath.Join(dir, "victim.txt")
	mustWriteFile(t, fs, dest, "rearm-bytes", 0o664)
	mustWriteFile(t, fs, victim, "victim", 0o600)
	info, err := os.Stat(dest)
	require.NoError(t, err)
	calls := swapRestoreOwnershipW8(t, swapPlantSymlink(t, victim))
	publishes := 0
	prevPub := rearmPublishFn
	rearmPublishFn = func(fsys afero.Fs, src, dst string) error { publishes++; return prevPub(fsys, src, dst) }
	t.Cleanup(func() { rearmPublishFn = prevPub })
	err = rearmReplacementBackup(fs, dest, backup, info)
	require.ErrorIs(t, err, fsutil.ErrStagedIdentityMismatch)
	require.Zero(t, publishes)
	require.Len(t, *calls, 1)
	staged := (*calls)[0].staged
	linkInfo, err := os.Lstat(staged)
	require.NoError(t, err)
	require.NotZero(t, linkInfo.Mode()&os.ModeSymlink)
	_, err = os.Lstat(backup)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.Equal(t, "rearm-bytes", mustReadOSFile(t, dest))
	require.Equal(t, "rearm-bytes", mustReadOSFile(t, staged+".planted-away"))
	require.False(t, fsutil.PublishRefusal(err))
	require.False(t, fsutil.PublishCompleted(err))
	require.Equal(t, models.RestorePendingKindRearmRefused, rearmPendingKind(err))
}

func TestRestoreW29_SymlinkPlantOnStagedNameRefusesBeforeSwap(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	dest, backup, victim := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak."+p3HexB), filepath.Join(dir, "victim.txt")
	mustWriteFile(t, fs, dest, "current-bytes", 0o644)
	mustWriteFile(t, fs, backup, "original-bytes", 0o640)
	mustWriteFile(t, fs, victim, "victim", 0o600)
	calls := swapRestoreOwnershipW8(t, swapPlantSymlink(t, victim))
	err := copyRestoreBytes(fs, backup, dest)
	require.ErrorIs(t, err, fsutil.ErrStagedIdentityMismatch)
	require.Len(t, *calls, 1)
	staged := (*calls)[0].staged
	linkInfo, err := os.Lstat(staged)
	require.NoError(t, err)
	require.NotZero(t, linkInfo.Mode()&os.ModeSymlink)
	require.Equal(t, "current-bytes", mustReadOSFile(t, dest))
	require.Equal(t, "original-bytes", mustReadOSFile(t, staged+".planted-away"))
	require.Equal(t, "original-bytes", mustReadOSFile(t, backup))
}

func TestRearmPendingKindW29_IdentityAndLinkFailureClassesAreRearmRefused(t *testing.T) {
	for _, tc := range []struct {
		prefix string
		err    error
	}{
		{"re-arm stage backup identity /b: %w", fsutil.ErrStagedIdentityMismatch},
		{"re-arm install backup /b: %w", fsutil.ErrPublishNoReplaceLinkFailed},
	} {
		require.Equal(t, models.RestorePendingKindRearmRefused, rearmPendingKind(fmt.Errorf(tc.prefix, tc.err)))
	}
}

func TestRestoreW30_PlantedBetweenVerifyAndPublishRepublishesGenuine(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak."+p3HexA)
	mustWriteFile(t, fs, dest, "current-bytes", 0o644)
	mustWriteFile(t, fs, backup, "original-bytes", 0o640)
	attacked := 0
	wedge := func(fsys afero.Fs, src, dst string) error {
		if attacked == 0 {
			w30SwapPlant(t, src)
			attacked++
		}
		return fsutil.ReplaceFile(fsys, src, dst)
	}
	_, err := copyRestoreBytesPublish(fs, backup, dest, wedge, false, nil)
	require.NoError(t, err)
	require.Equal(t, 1, attacked)
	require.Equal(t, "original-bytes", mustReadOSFile(t, dest))
	require.Equal(t, "original-bytes", mustReadOSFile(t, backup))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		body, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		require.NotContains(t, string(body), "foreign window plant")
	}
}

func TestRestoreW30_PersistentPlantExhaustsTyped(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak."+p3HexB)
	mustWriteFile(t, fs, backup, "original-bytes", 0o640)
	wedge := func(fsys afero.Fs, src, dst string) error {
		w30SwapPlant(t, src)
		return fsutil.PublishNoReplace(fsys, src, dst)
	}
	_, err := copyRestoreBytesPublish(fs, backup, dest, wedge, true, nil)
	require.ErrorIs(t, err, fsutil.ErrPublishStagedForeignOccupant)
	require.ErrorIs(t, err, fsutil.ErrPublishStagedIdentityBreak)
	require.ErrorContains(t, err, "swap staged restore")
	require.NotErrorIs(t, err, fsutil.ErrPublishStagedExhausted)
	require.Equal(t, "foreign window plant", mustReadOSFile(t, dest))
	require.Equal(t, "original-bytes", mustReadOSFile(t, backup))
}

func TestRearmW30_PlantedBetweenVerifyAndPublishPreservesForeignPlant(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak."+p3HexA)
	mustWriteFile(t, fs, dest, "rearm-bytes", 0o664)
	info, err := os.Stat(dest)
	require.NoError(t, err)
	attacked := 0
	prevPub := rearmPublishFn
	rearmPublishFn = func(fsys afero.Fs, src, dst string) error {
		if attacked == 0 {
			w30SwapPlant(t, src)
			attacked++
		}
		return prevPub(fsys, src, dst)
	}
	t.Cleanup(func() { rearmPublishFn = prevPub })
	err = rearmReplacementBackup(fs, dest, backup, info)
	require.ErrorIs(t, err, fsutil.ErrPublishStagedForeignOccupant)
	require.ErrorIs(t, err, fsutil.ErrPublishStagedIdentityBreak)
	require.Equal(t, 1, attacked)
	require.Equal(t, models.RestorePendingKindRearmRefused, rearmPendingKind(err))
	require.Equal(t, "foreign window plant", mustReadOSFile(t, backup))
	require.Equal(t, "rearm-bytes", mustReadOSFile(t, dest))
}

func TestRearmW30_PersistentPlantRefusesAndClassifiesRearmRefused(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak."+p3HexB)
	mustWriteFile(t, fs, dest, "rearm-bytes", 0o664)
	info, err := os.Stat(dest)
	require.NoError(t, err)
	prevPub := rearmPublishFn
	rearmPublishFn = func(fsys afero.Fs, src, dst string) error {
		w30SwapPlant(t, src)
		return prevPub(fsys, src, dst)
	}
	t.Cleanup(func() { rearmPublishFn = prevPub })
	err = rearmReplacementBackup(fs, dest, backup, info)
	require.ErrorIs(t, err, fsutil.ErrPublishStagedForeignOccupant)
	require.ErrorIs(t, err, fsutil.ErrPublishStagedIdentityBreak)
	require.ErrorContains(t, err, "re-arm install backup")
	require.False(t, fsutil.PublishRefusal(err))
	require.False(t, fsutil.PublishCompleted(err))
	require.Equal(t, models.RestorePendingKindRearmRefused, rearmPendingKind(err))
	require.Equal(t, "foreign window plant", mustReadOSFile(t, backup))
	require.Equal(t, "rearm-bytes", mustReadOSFile(t, dest))
}

func TestRestoreW30_VerifyRefusalKeepsIdentityWrap(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	dest, backup, victim := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak."+p3HexA), filepath.Join(dir, "victim.txt")
	mustWriteFile(t, fs, dest, "current-bytes", 0o644)
	mustWriteFile(t, fs, backup, "original-bytes", 0o640)
	mustWriteFile(t, fs, victim, "victim", 0o600)
	calls := swapRestoreOwnershipW8(t, swapPlantSymlink(t, victim))
	err := copyRestoreBytes(fs, backup, dest)
	require.ErrorIs(t, err, fsutil.ErrPublishStagedVerify)
	require.ErrorIs(t, err, fsutil.ErrStagedIdentityMismatch)
	require.True(t, strings.HasPrefix(err.Error(), "stage restore identity:"), "got %v", err)
	require.Len(t, *calls, 1)
}

func TestRestoreReplacementJournalW61_CompletedIdentityConverges(t *testing.T) {
	fs, repo := afero.NewOsFs(), newP3OpRepo()
	op, dest, backup := w25ArmedOpInDir(t, fs, repo, t.TempDir(), "W61A", []byte("new poster"), []byte("original poster"), "stamped")
	w61CompletedIdentityPublish(t, nil)
	restored, err := NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
	require.NoError(t, err)
	require.True(t, restored[dest])
	require.Equal(t, "original poster", p3ReadFile(t, fs, dest))
	statOrMissing(t, fs, backup, false)
	require.Empty(t, readReplacements(t, repo, op.ID))
}

func TestSweepW61_CompletedIdentityConverges(t *testing.T) {
	fs, repo := afero.NewOsFs(), newP3OpRepo()
	op, dest, backup := w25SweepCrashOpInDir(t, fs, repo, t.TempDir(), "W61B", []byte("original bytes"), "stamped")
	w61CompletedIdentityPublish(t, nil)
	healed, err := NewReplacementSweeper(fs, repo).Sweep(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, healed)
	require.Equal(t, "original bytes", p3ReadFile(t, fs, dest))
	statOrMissing(t, fs, backup, false)
	require.Empty(t, readReplacements(t, repo, op.ID))
}

func TestRestoreReplacementJournalW61_DriftRefusesWithoutConsumption(t *testing.T) {
	fs, repo := afero.NewMemMapFs(), newP3OpRepo()
	op, dest, backup := w25ArmedOp(t, fs, repo, "W61C", []byte("new poster"), []byte("original poster"), "stamped")
	w61CompletedIdentityPublish(t, []byte("foreign substitute"))
	restored, err := NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
	require.ErrorContains(t, err, "no longer names the restored object")
	require.True(t, restored[dest])
	require.Equal(t, "original poster", p3ReadFile(t, fs, backup))
	require.Equal(t, "foreign substitute", p3ReadFile(t, fs, dest))
	entries := readReplacements(t, repo, op.ID)
	require.Len(t, entries, 1)
	require.False(t, entries[0].RestorePending)
}
