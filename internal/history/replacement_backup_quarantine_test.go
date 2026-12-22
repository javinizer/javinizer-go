package history

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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

func releaseBackupQuarantineReservation(fs afero.Fs, quarantine string, claim os.FileInfo) {
	fsutil.ReleaseBackupQuarantineReservation(fs, quarantine, claim, "")
}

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

func newW42OnCloseClaimFS(base afero.Fs, target int, onClose func(name string)) *hookFS {
	seen := 0
	return &hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
		if flag&os.O_EXCL != 0 && strings.Contains(name, backupQuarantineSuffix) {
			seen++
			if seen == target {
				file, err := base.OpenFile(name, flag, perm)
				if err != nil {
					return nil, err
				}
				return &hookFile{File: file, onClose: func() error {
					cerr := file.Close()
					if cerr == nil && onClose != nil {
						onClose(name)
					}
					return cerr
				}}, nil
			}
		}
		return base.OpenFile(name, flag, perm)
	}}
}

type w42HandoffFs struct {
	afero.Fs
	taken           bool
	quar, takenName string
	claims          int
	onTakeBefore    func(string, string)
	onTakeAfter     func(string, string)
}

func (f *w42HandoffFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if flag&os.O_EXCL != 0 && strings.Contains(name, backupQuarantineSuffix) && !strings.Contains(name, ".vac.") {
		f.claims++
		if f.claims == 1 {
			f.quar = name
		} else if f.claims == 2 {
			f.takenName = name
		}
	}
	return f.Fs.OpenFile(name, flag, perm)
}

func (f *w42HandoffFs) Rename(oldname, newname string) error {
	if oldname == f.quar && newname == f.takenName && !f.taken {
		if f.onTakeBefore != nil {
			f.onTakeBefore(oldname, newname)
		}
		err := f.Fs.Rename(oldname, newname)
		if err == nil {
			f.taken = true
			if f.onTakeAfter != nil {
				f.onTakeAfter(oldname, newname)
			}
		}
		return err
	}
	return f.Fs.Rename(oldname, newname)
}

func TestReleaseBackupQuarantineR19_SecondProofForeignSwapRetains(t *testing.T) {
	base, quar := afero.NewMemMapFs(), "/r19-swap2/q.dlq.token"
	require.NoError(t, base.MkdirAll("/r19-swap2", 0o755))
	fh, err := base.OpenFile(quar, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	claim, err := fh.Stat()
	require.NoError(t, err)
	require.NoError(t, fh.Close())
	foreign, calls := []byte("foreign occupant between the proofs"), 0
	fs := &hookLstaterFS{hookFS: hookFS{Fs: base}, onLstat: func(name string) (os.FileInfo, bool, error) {
		if name == quar {
			calls++
			if calls == 1 {
				return claim, true, nil
			}
			require.NoError(t, base.Remove(quar))
			require.NoError(t, afero.WriteFile(base, quar, foreign, 0o600))
			info, serr := base.Stat(quar)
			return info, true, serr
		}
		info, serr := base.Stat(name)
		return info, false, serr
	}}
	logs := captureLogs(t)
	releaseBackupQuarantineReservation(fs, quar, claim)
	require.Contains(t, logs.String(), "changed identity between the proof and the unlink")
	require.Equal(t, foreign, mustRead2(t, base, quar))
}

func TestRemoveReplacementBackup_RefusalLegs(t *testing.T) {
	t.Run("w26 substitution before move", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX dev/inode identity")
		}
		base, tmp := afero.NewOsFs(), t.TempDir()
		backup := filepath.Join(tmp, "poster.jpg.dlbak."+p3HexA)
		mustWriteFile(t, base, backup, "verified owned set-aside", 0o640)
		fs := &hookFS{Fs: base, onRename: func(oldname, newname string) error {
			if strings.Contains(newname, backupQuarantineSuffix) && !strings.Contains(oldname, backupQuarantineSuffix) {
				require.NoError(t, os.Remove(backup))
				require.NoError(t, os.WriteFile(backup, []byte("foreign plant substituted before the move"), 0o644))
			}
			return base.Rename(oldname, newname)
		}}
		var refused *BackupRemovalRefusedError
		require.ErrorAs(t, quarantineAndRemoveVerifiedReplacementBackup(fs, backup, "w26 unit", nil, nil), &refused)
		require.Contains(t, refused.Reason, "dev/inode mismatch")
		require.Equal(t, "foreign plant substituted before the move", mustReadOSFile(t, backup))
		require.Empty(t, w26DirQuarNames(t, base, tmp))
	})
	t.Run("w32 unlink-time symlink-mode", func(t *testing.T) {
		const backup = "/w32u/poster.jpg.dlbak." + p3HexA
		base := afero.NewMemMapFs()
		mustWriteFile(t, base, backup, "old", 0o644)
		link := filepath.Join(t.TempDir(), "link")
		require.NoError(t, os.Symlink("nowhere", link))
		linkInfo, err := os.Lstat(link)
		require.NoError(t, err)
		armed, quarName, lookups := false, "", 0
		fs := &hookLstaterFS{
			hookFS: hookFS{Fs: base, onRename: func(oldname, newname string) error {
				err := base.Rename(oldname, newname)
				if err == nil && strings.Contains(newname, backupQuarantineSuffix) && !strings.Contains(oldname, backupQuarantineSuffix) {
					armed, quarName = true, newname
				}
				return err
			}},
			onLstat: func(name string) (os.FileInfo, bool, error) {
				if armed && name == quarName {
					lookups++
					if lookups == 2 {
						return linkInfo, false, nil
					}
				}
				if ls, ok := base.(afero.Lstater); ok {
					return ls.LstatIfPossible(name)
				}
				info, serr := base.Stat(name)
				return info, false, serr
			},
		}
		var refused *BackupRemovalRefusedError
		require.ErrorAs(t, quarantineAndRemoveVerifiedReplacementBackup(fs, backup, "w32 unit", nil, nil), &refused)
		require.Contains(t, refused.Reason, "no longer names the verified regular file at the unlink")
		require.Equal(t, "old", p3ReadFile(t, base, backup))
	})
	t.Run("w36 foreign reservation swap", func(t *testing.T) {
		base, backup := afero.NewMemMapFs(), "/w36s/poster.jpg.dlbak."+p3HexA
		mustWriteFile(t, base, backup, "old", 0o644)
		fs := newW42OnCloseClaimFS(base, 1, func(name string) {
			require.NoError(t, base.Remove(name))
			require.NoError(t, afero.WriteFile(base, name, []byte("foreign reservation occupant"), 0o600))
		})
		err := quarantineAndRemoveVerifiedReplacementBackup(fs, backup, "w36 unit", nil, nil)
		require.ErrorIs(t, err, fsutil.ErrPublishCollision)
		require.Contains(t, err.Error(), "no longer names the claimed empty placeholder")
		require.Equal(t, "old", p3ReadFile(t, base, backup))
		names := w26DirQuarNames(t, base, "/w36s")
		require.Len(t, names, 1)
		require.Equal(t, "foreign reservation occupant", p3ReadFile(t, base, "/w36s/"+names[0]))
	})
	t.Run("w44 publish completed substituted reverify", func(t *testing.T) {
		base, backup := afero.NewMemMapFs(), "/w44s/poster.jpg.dlbak."+p3HexA
		mustWriteFile(t, base, backup, "old", 0o644)
		plant, quar, claims := []byte("foreign substitution at the quarantine name"), "", 0
		fs := &hookFS{
			Fs: base,
			onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
				if flag&os.O_EXCL != 0 && strings.Contains(name, backupQuarantineSuffix) && !strings.Contains(name, ".vac.") {
					claims++
					if claims == 1 {
						quar = name
					}
				}
				return base.OpenFile(name, flag, perm)
			},
			onRename: func(oldname, newname string) error {
				if newname == quar && !strings.Contains(oldname, backupQuarantineSuffix) {
					if err := base.Rename(oldname, newname); err != nil {
						return err
					}
					require.NoError(t, base.Remove(quar))
					require.NoError(t, afero.WriteFile(base, quar, plant, 0o600))
					return fmt.Errorf("no-replace publish %s -> %s: %w: %w", oldname, newname, fsutil.ErrPublishNoReplaceStagedUnverified, fsutil.ErrPublishCompleted)
				}
				return base.Rename(oldname, newname)
			},
		}
		hold, err := quarantineReplacementBackupForRemoval(fs, backup, "w44 unit", nil, nil)
		require.Nil(t, hold)
		var refused *BackupRemovalRefusedError
		require.ErrorAs(t, err, &refused)
		require.NotErrorIs(t, err, errBackupQuarantineRestoreFailed)
		require.Equal(t, plant, mustRead2(t, base, backup))
		require.Empty(t, w26DirQuarNames(t, base, "/w44s"))
	})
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

func TestRemoveReplacementBackupW42_HandoffLegs(t *testing.T) {
	t.Run("plant between verify and move", func(t *testing.T) {
		base, backup := afero.NewMemMapFs(), "/w42h/poster.jpg.dlbak."+p3HexA
		mustWriteFile(t, base, backup, "old", 0o644)
		plant := []byte("foreign plant swapped onto the reservation")
		fs := &w42HandoffFs{Fs: base, onTakeBefore: func(oldname, _ string) {
			require.NoError(t, base.Remove(oldname))
			require.NoError(t, afero.WriteFile(base, oldname, plant, 0o600))
		}}
		hold, err := quarantineReplacementBackupForRemoval(fs, backup, "w42 unit", nil, nil)
		require.Nil(t, hold)
		require.ErrorIs(t, err, fsutil.ErrPublishCollision)
		require.Contains(t, err.Error(), "not the claimed reservation placeholder")
		require.True(t, fs.taken)
		require.Equal(t, "old", p3ReadFile(t, base, backup))
		names := w26DirQuarNames(t, base, "/w42h")
		require.Len(t, names, 1)
		require.Equal(t, plant, mustRead2(t, base, "/w42h/"+names[0]))
		require.Equal(t, fs.quar, "/w42h/"+names[0])
	})
	t.Run("plant dev inode leg", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX dev/inode identity")
		}
		base, tmp := afero.NewOsFs(), t.TempDir()
		backup, foreign := filepath.Join(tmp, "poster.jpg.dlbak."+p3HexA), filepath.Join(tmp, "foreign-placeholder")
		mustWriteFile(t, base, backup, "old", 0o600)
		require.NoError(t, os.WriteFile(foreign, nil, 0o600))
		fs := &w42HandoffFs{Fs: base, onTakeBefore: func(oldname, _ string) {
			claimInfo, err := os.Lstat(oldname)
			require.NoError(t, err)
			require.NoError(t, os.Chtimes(foreign, claimInfo.ModTime(), claimInfo.ModTime()))
			require.NoError(t, os.Remove(oldname))
			require.NoError(t, os.Rename(foreign, oldname))
		}}
		hold, err := quarantineReplacementBackupForRemoval(fs, backup, "w42 unit", nil, nil)
		require.Nil(t, hold)
		require.ErrorIs(t, err, fsutil.ErrPublishCollision)
		require.Contains(t, err.Error(), "not the claimed reservation placeholder")
		require.Equal(t, "old", p3ReadFile(t, base, backup))
		quar := w26DirQuarNames(t, base, tmp)
		require.Len(t, quar, 1)
		info, err := os.Lstat(filepath.Join(tmp, quar[0]))
		require.NoError(t, err)
		require.Zero(t, info.Size())
	})
	t.Run("reoccupied after take", func(t *testing.T) {
		base, backup := afero.NewMemMapFs(), "/w42r/poster.jpg.dlbak."+p3HexA
		mustWriteFile(t, base, backup, "old", 0o644)
		plant := []byte("racer reclaimed the freed reservation name")
		fs := &w42HandoffFs{Fs: base, onTakeAfter: func(oldname, _ string) {
			require.NoError(t, afero.WriteFile(base, oldname, plant, 0o600))
		}}
		hold, err := quarantineReplacementBackupForRemoval(fs, backup, "w42 unit", nil, nil)
		require.Nil(t, hold)
		require.ErrorIs(t, err, fsutil.ErrPublishCollision)
		require.ErrorIs(t, err, fsutil.ErrTakeAsideRestoreFailed)
		require.Equal(t, "old", p3ReadFile(t, base, backup))
		require.Equal(t, plant, mustRead2(t, base, fs.quar))
		require.Len(t, w26DirQuarNames(t, base, "/w42r"), 2)
		info, err := base.Stat(fs.takenName)
		require.NoError(t, err)
		require.Zero(t, info.Size())
	})
	t.Run("scratch reservation swap", func(t *testing.T) {
		base, backup := afero.NewMemMapFs(), "/w42s/poster.jpg.dlbak."+p3HexA
		mustWriteFile(t, base, backup, "old", 0o644)
		foreign, takenName := []byte("foreign occupant of the taken name"), ""
		fs := newW42OnCloseClaimFS(base, 2, func(name string) {
			takenName = name
			require.NoError(t, base.Remove(name))
			require.NoError(t, afero.WriteFile(base, name, foreign, 0o600))
		})
		hold, err := quarantineReplacementBackupForRemoval(fs, backup, "w42 unit", nil, nil)
		require.Nil(t, hold)
		require.ErrorIs(t, err, fsutil.ErrTakeAsideForeign)
		require.NotErrorIs(t, err, fsutil.ErrPublishCollision)
		require.Equal(t, "old", p3ReadFile(t, base, backup))
		require.Equal(t, foreign, mustRead2(t, base, takenName))
		names := w26DirQuarNames(t, base, "/w42s")
		require.Len(t, names, 1)
		require.Equal(t, takenName, "/w42s/"+names[0])
	})
}
