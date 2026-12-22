package history

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

const (
	backupQuarantineSuffix = fsutil.BackupQuarantineSuffix
	restoreSourceNoFollow  = fsutil.OpenNoFollowFlag
)

func quarantineAndRemoveVerifiedReplacementBackup(fs afero.Fs, backup, phase string, entry *models.ReplacementEntry, copiedFrom os.FileInfo) error {
	hold, err := quarantineReplacementBackupForRemoval(fs, backup, phase, entry, copiedFrom)
	if err != nil {
		return err
	}
	return hold.RemoveVerified()
}

func w26DirQuarNames(t *testing.T, fs afero.Fs, dir string) []string {
	t.Helper()
	var names []string
	for _, n := range dirNames(t, fs, dir) {
		if strings.Contains(n, ".dlq.") {
			names = append(names, n)
		}
	}
	return names
}

func w32ScriptRestoredDestSeam(t *testing.T, answers ...bool) {
	t.Helper()
	prev, calls := restoredDestStillOurs, 0
	restoredDestStillOurs = func(fs afero.Fs, dest string, id restoredDestIdentity) bool {
		calls++
		if calls-1 < len(answers) {
			return answers[calls-1]
		}
		return prev(fs, dest, id)
	}
	t.Cleanup(func() { restoredDestStillOurs = prev })
}

func newW32DestPresenceGateFS(base afero.Fs, dest string, err error) *hookLstaterFS {
	armed := false
	return &hookLstaterFS{
		hookFS: hookFS{Fs: base, onRename: func(oldname, newname string) error {
			rerr := base.Rename(oldname, newname)
			if rerr == nil && strings.Contains(newname, backupQuarantineSuffix) {
				armed = true
			}
			return rerr
		}},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			if armed && name == dest {
				return nil, false, err
			}
			if ls, ok := base.(afero.Lstater); ok {
				return ls.LstatIfPossible(name)
			}
			info, serr := base.Stat(name)
			return info, false, serr
		},
	}
}

func TestPendingKindForRemovalErrorW32(t *testing.T) {
	require.Equal(t, models.RestorePendingKindRearmRefused, pendingKindForRemovalError(errReplacementBackupQuarantineVanished))
	require.Equal(t, models.RestorePendingKindClean, pendingKindForRemovalError(errors.New("plain removal failure")))
	require.Equal(t, models.RestorePendingKindClean, pendingKindForRemovalError(refuseReplacementBackupRemoval("b", "p", "r")))
}

func TestRestoreReplacementJournalW32_PendingCleanPresenceDivergenceRestoresBackup(t *testing.T) {
	base, repo := afero.NewMemMapFs(), newP3OpRepo()
	dest, backup := "/dst/W32P/poster.jpg", "/dst/W32P/poster.jpg.dlbak."+p3HexA
	mustWriteFile(t, base, dest, "certified restored bytes", config.FilePerm)
	mustWriteFile(t, base, backup, "original poster", config.FilePerm)
	op := mustCreateOp(t, repo, &models.BatchFileOperation{
		BatchJobID: "job-W32P", MovieID: "W32P", OriginalPath: "/src/W32P.mkv", NewPath: "/dst/W32P/W32P.mkv",
		OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
		GeneratedFiles: singleRepLedger(models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: 1, Installed: true, RestorePending: true}),
	})
	_, err := NewReverter(newW32DestPresenceGateFS(base, dest, errors.New("dest lookup wedged post-quarantine")), repo).restoreReplacementJournal(context.Background(), op)
	require.ErrorContains(t, err, "diverged after the backup was quarantined")
	require.Equal(t, "original poster", p3ReadFile(t, base, backup))
	require.Equal(t, "certified restored bytes", p3ReadFile(t, base, dest))
	entries := readReplacements(t, repo, op.ID)
	require.Len(t, entries, 1)
	require.True(t, entries[0].RestorePending)
	require.Empty(t, w26DirQuarNames(t, base, "/dst/W32P"))
}

func TestSweepW32_PostQuarantineDivergenceLegs(t *testing.T) {
	ctx := context.Background()
	t.Run("armed", func(t *testing.T) {
		fs, repo := afero.NewOsFs(), newP3OpRepo()
		op, dest, backup := w25SweepCrashOpInDir(t, fs, repo, t.TempDir(), "W32B", []byte("original bytes"), "stamped")
		w32ScriptRestoredDestSeam(t, true, false)
		healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
		require.NoError(t, err)
		require.Zero(t, healed)
		require.Equal(t, "original bytes", p3ReadFile(t, fs, backup))
		require.Equal(t, "original bytes", p3ReadFile(t, fs, dest))
		entries := readReplacements(t, repo, op.ID)
		require.Len(t, entries, 1)
		require.False(t, entries[0].RestorePending)
		require.Empty(t, w26DirQuarNames(t, fs, filepath.Dir(backup)))
	})
	t.Run("already-consumed", func(t *testing.T) {
		base, repo := afero.NewMemMapFs(), newP3OpRepo()
		dest, backup := "/out/W32R/poster.jpg", "/out/W32R/poster.jpg.dlbak."+p3HexA
		writeSweepFile(t, base, backup, "old", 1)
		row := mustCreateOp(t, repo, &models.BatchFileOperation{
			BatchJobID: "job-1", MovieID: "W32R", OriginalPath: "/src/w32r.mkv", OperationType: models.OperationTypeUpdate,
			GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/out/W32R"}}), RevertStatus: models.RevertStatusApplied,
		})
		info, err := base.Stat(backup)
		require.NoError(t, err)
		w32ScriptRestoredDestSeam(t, true, false)
		require.Zero(t, NewReplacementSweeper(base, repo).sweepOne(ctx, &replacementLedgerIndex{journaled: map[string]*models.BatchFileOperation{sweepSlash(backup): row}}, "/out/W32R", info))
		require.Equal(t, "old", p3ReadFile(t, base, backup))
		require.Equal(t, "old", p3ReadFile(t, base, dest))
		require.Empty(t, w26DirQuarNames(t, base, "/out/W32R"))
	})
	for _, durable := range []bool{false, true} {
		name := map[bool]string{false: "legacy-pending", true: "durable-pending"}[durable]
		t.Run(name, func(t *testing.T) {
			base, repo := afero.NewMemMapFs(), newP3OpRepo()
			dir := "/out/W32-" + name
			dest, backup := dir+"/dest.jpg", dir+"/dest.jpg.dlbak."+p3HexA
			mustWriteFile(t, base, dest, "old", config.FilePerm)
			mustWriteFile(t, base, backup, "old", config.FilePerm)
			gf := models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{dir}})
			if durable {
				gf = singleRepLedger(models.ReplacementEntry{Destination: dest, Backup: backup, RestorePending: true})
			}
			op := mustCreateOp(t, repo, &models.BatchFileOperation{GeneratedFiles: gf, RevertStatus: models.RevertStatusApplied})
			require.False(t, NewReplacementSweeper(newW32DestPresenceGateFS(base, dest, errors.New("dest lookup wedged post-quarantine")), repo).retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
			require.Equal(t, "old", p3ReadFile(t, base, backup))
			if durable {
				entries := readReplacements(t, repo, op.ID)
				require.Len(t, entries, 1)
				require.True(t, entries[0].RestorePending)
			} else {
				require.Equal(t, "old", p3ReadFile(t, base, dest))
			}
			require.Empty(t, w26DirQuarNames(t, base, dir))
		})
	}
	t.Run("durable-pending-vanished-persist-fail", func(t *testing.T) {
		base, baseRepo := afero.NewMemMapFs(), newP3OpRepo()
		dest, backup := "/out/W32F/dest.jpg", "/out/W32F/dest.jpg.dlbak."+p3HexA
		fs := &w8RemoveFs{Fs: base, victim: backup, notExist: true, fail: true}
		repo := &w18TxFailRepo{p3OpRepo: baseRepo, fail: map[int]error{2: errors.New("w32 marker persist wedged")}}
		mustWriteFile(t, fs, dest, "old", config.FilePerm)
		mustWriteFile(t, fs, backup, "old", config.FilePerm)
		op := mustCreateOp(t, repo, &models.BatchFileOperation{
			GeneratedFiles: singleRepLedger(models.ReplacementEntry{Destination: dest, Backup: backup, RestorePending: true}),
			RevertStatus:   models.RevertStatusApplied,
		})
		sweeper := NewReplacementSweeper(fs, repo)
		require.False(t, sweeper.retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
		entries := readReplacements(t, baseRepo, op.ID)
		require.Len(t, entries, 1)
		require.True(t, entries[0].RestorePending && entries[0].PendingKind() == models.RestorePendingKindClean)
		kind, ok := sweeper.pendingRemovalKind(sweepSlash(backup))
		require.True(t, ok && kind == models.RestorePendingKindRearmRefused)
		statOrMissing(t, base, backup, false)
		repo.fail = nil
		require.True(t, sweeper.retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
		require.Empty(t, readReplacements(t, baseRepo, op.ID))
	})
}
