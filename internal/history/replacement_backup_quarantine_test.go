package history

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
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

func newWR19ReleaseFS(base afero.Fs, quarantine string, script func(call int) (os.FileInfo, error)) *hookLstaterFS {
	calls := 0
	return &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			if name == quarantine {
				calls++
				info, err := script(calls)
				return info, true, err
			}
			if ls, ok := base.(afero.Lstater); ok {
				return ls.LstatIfPossible(name)
			}
			info, err := base.Stat(name)
			return info, false, err
		},
	}
}

func r19QuarFixture(t *testing.T, fs afero.Fs, name string) os.FileInfo {
	t.Helper()
	fh, err := fs.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	info, err := fh.Stat()
	require.NoError(t, err)
	require.NoError(t, fh.Close())
	return info
}

func r19CaptureLogs(t *testing.T) (*bytes.Buffer, func()) {
	t.Helper()
	var logs bytes.Buffer
	restore := logging.SetOutput(&logs)
	return &logs, func() { restore() }
}

func TestReleaseBackupQuarantineR19_SecondProofForeignSwapRetains(t *testing.T) {
	base := afero.NewMemMapFs()
	const quar = "/r19-swap2/q.dlq.token"
	require.NoError(t, base.MkdirAll("/r19-swap2", 0o755))
	claim := r19QuarFixture(t, base, quar)
	foreign := []byte("foreign occupant between the proofs")
	fs := newWR19ReleaseFS(base, quar, func(call int) (os.FileInfo, error) {
		if call == 1 {
			return claim, nil
		}
		require.NoError(t, base.Remove(quar))
		require.NoError(t, afero.WriteFile(base, quar, foreign, 0o600))
		return base.Stat(quar)
	})
	logs, restore := r19CaptureLogs(t)
	t.Cleanup(restore)

	releaseBackupQuarantineReservation(fs, quar, claim)
	require.Contains(t, logs.String(), "changed identity between the proof and the unlink",
		"the foreign swap between the proofs refused the cleanup with a warn")
	got, err := afero.ReadFile(base, quar)
	require.NoError(t, err, "the foreign occupant is retained byte-intact")
	require.Equal(t, foreign, got)
}

func newW26RenameHookFS(base afero.Fs, beforeMove, afterMove func()) *hookFS {
	return &hookFS{
		Fs: base,
		onRename: func(oldname, newname string) error {
			if strings.Contains(newname, backupQuarantineSuffix) && !strings.Contains(oldname, backupQuarantineSuffix) {
				if beforeMove != nil {
					beforeMove()
				}
				err := base.Rename(oldname, newname)
				if err == nil && afterMove != nil {
					afterMove()
				}
				return err
			}
			return base.Rename(oldname, newname)
		},
	}
}

func TestRemoveReplacementBackupW26_SubstitutionBeforeMoveRefusesAndPreserves(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("dev/inode identity and rename-over semantics are POSIX-shaped")
	}
	base := afero.NewOsFs()
	tmp := t.TempDir()
	backup := filepath.Join(tmp, "poster.jpg.dlbak."+p3HexA)
	require.NoError(t, os.WriteFile(backup, []byte("verified owned set-aside"), 0o640))

	fs := newW26RenameHookFS(base, func() {
		require.NoError(t, os.Remove(backup))
		require.NoError(t, os.WriteFile(backup, []byte("foreign plant substituted before the move"), 0o644))
	}, nil)

	err := quarantineAndRemoveVerifiedReplacementBackup(fs, backup, "w26 unit", nil, nil)
	var refused *BackupRemovalRefusedError
	require.ErrorAs(t, err, &refused,
		"the quarantined plant mismatches the re-verify — typed refusal, no removal")
	require.Contains(t, refused.Reason, "dev/inode mismatch")
	got, rerr := os.ReadFile(backup)
	require.NoError(t, rerr)
	require.Equal(t, "foreign plant substituted before the move", string(got),
		"the moved-back plant keeps its bytes at the journaled name — foreign objects are never unlinked by this gate")
	entries, derr := os.ReadDir(tmp)
	require.NoError(t, derr)
	for _, e := range entries {
		require.NotContains(t, e.Name(), ".dlq.", "the compensation moved the plant back — no quarantine debris")
	}
}

func w26WriteBackup(t *testing.T, fs afero.Fs, backup, content string) {
	t.Helper()
	require.NoError(t, fs.MkdirAll(filepath.Dir(backup), 0o755))
	require.NoError(t, afero.WriteFile(fs, backup, []byte(content), 0o644))
}

func w26DirQuarNames(t *testing.T, fs afero.Fs, dir string) []string {
	t.Helper()
	entries, err := afero.ReadDir(fs, dir)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		if strings.Contains(e.Name(), ".dlq.") {
			names = append(names, e.Name())
		}
	}
	return names
}

type w32QuarFs struct {
	afero.Fs
	armed    bool
	quarName string
	moves    int
	lookups  int
	lstat    func(call int, name string) (os.FileInfo, error)
	remove   func(name string) error
}

func (f *w32QuarFs) Rename(oldname, newname string) error {
	err := f.Fs.Rename(oldname, newname)
	if err == nil && strings.Contains(newname, backupQuarantineSuffix) {
		f.moves++
		if !strings.Contains(oldname, backupQuarantineSuffix) {
			f.armed = true
			f.quarName = newname
		}
	}
	return err
}

func (f *w32QuarFs) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if f.armed && name == f.quarName {
		f.lookups++
		if f.lstat != nil {
			info, err := f.lstat(f.lookups, name)
			return info, false, err
		}
	}
	if ls, ok := f.Fs.(afero.Lstater); ok {
		return ls.LstatIfPossible(name)
	}
	info, err := f.Fs.Stat(name)
	return info, false, err
}

func (f *w32QuarFs) Remove(name string) error {
	if f.armed && f.remove != nil && name == f.quarName {
		return f.remove(name)
	}
	return f.Fs.Remove(name)
}

func w32RestoreReadsReal(fs *w32QuarFs) func(call int, name string) (os.FileInfo, error) {
	return func(call int, name string) (os.FileInfo, error) {
		if ls, ok := fs.Fs.(afero.Lstater); ok {
			info, _, err := ls.LstatIfPossible(name)
			return info, err
		}
		info, err := fs.Fs.Stat(name)
		return info, err
	}
}

func TestRemoveReplacementBackupW32_UnlinkTimeLegs(t *testing.T) {
	const backup = "/w32u/poster.jpg.dlbak." + p3HexA

	t.Run("unlink-time symlink-mode answer refuses typed and restores", func(t *testing.T) {
		base := afero.NewMemMapFs()
		w26WriteBackup(t, base, backup, "old")
		linkRoot := t.TempDir()
		require.NoError(t, os.Symlink("nowhere", linkRoot+"/link"))
		linkInfo, lerr := os.Lstat(linkRoot + "/link")
		require.NoError(t, lerr)
		fs := &w32QuarFs{Fs: base}
		fs.lstat = func(call int, name string) (os.FileInfo, error) {
			if call == 2 {
				return linkInfo, nil
			}
			return w32RestoreReadsReal(fs)(call, name)
		}

		err := quarantineAndRemoveVerifiedReplacementBackup(fs, backup, "w32 unit", nil, nil)
		var refused *BackupRemovalRefusedError
		require.ErrorAs(t, err, &refused)
		require.Contains(t, refused.Reason, "no longer names the verified regular file at the unlink")
		require.Equal(t, "old", string(mustRead2(t, base, backup)))
	})

}

func TestPendingKindForRemovalErrorW32(t *testing.T) {
	require.Equal(t, models.RestorePendingKindRearmRefused,
		pendingKindForRemovalError(errReplacementBackupQuarantineVanished))
	require.Equal(t, models.RestorePendingKindClean,
		pendingKindForRemovalError(errors.New("plain removal failure")))
	require.Equal(t, models.RestorePendingKindClean,
		pendingKindForRemovalError(refuseReplacementBackupRemoval("b", "p", "r")))
}

func quarantineAndRemoveVerifiedReplacementBackup(fs afero.Fs, backup, phase string, entry *models.ReplacementEntry, copiedFrom os.FileInfo) error {
	hold, err := quarantineReplacementBackupForRemoval(fs, backup, phase, entry, copiedFrom)
	if err != nil {
		return err
	}
	return hold.RemoveVerified()
}

func w32ScriptRestoredDestSeam(t *testing.T, answers ...bool) {
	t.Helper()
	prev := restoredDestStillOurs
	calls := 0
	restoredDestStillOurs = func(fs afero.Fs, dest string, id restoredDestIdentity) bool {
		if calls < len(answers) {
			answer := answers[calls]
			calls++
			return answer
		}
		calls++
		return prev(fs, dest, id)
	}
	t.Cleanup(func() { restoredDestStillOurs = prev })
}

func newW32DestPresenceGateFS(base afero.Fs, dest string, err error) *hookLstaterFS {
	armed := false
	return &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			onRename: func(oldname, newname string) error {
				rerr := base.Rename(oldname, newname)
				if rerr == nil && strings.Contains(newname, backupQuarantineSuffix) {
					armed = true
				}
				return rerr
			},
		},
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

func TestRestoreReplacementJournalW32_PendingCleanPresenceDivergenceRestoresBackup(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	dest := "/dst/W32P/poster.jpg"
	backup := dest + ".dlbak.aaaaaaaaaaaaaaaa"
	require.NoError(t, base.MkdirAll("/dst/W32P", config.DirPerm))
	require.NoError(t, afero.WriteFile(base, dest, []byte("certified restored bytes"), config.FilePerm))
	require.NoError(t, afero.WriteFile(base, backup, []byte("original poster"), config.FilePerm))
	op := &models.BatchFileOperation{
		BatchJobID: "job-W32P", MovieID: "W32P",
		OriginalPath:  "/src/W32P.mkv",
		NewPath:       "/dst/W32P/W32P.mkv",
		OperationType: models.OperationTypeMove,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Replacements: []models.ReplacementEntry{{
				Destination: dest, Backup: backup, DestSeq: 1,
				Installed: true, RestorePending: true,
			}},
		}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(context.Background(), op))

	fs := newW32DestPresenceGateFS(base, dest, errors.New("dest lookup wedged post-quarantine"))
	_, err := NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
	require.Error(t, err)
	require.Contains(t, err.Error(), "diverged after the backup was quarantined")
	require.Equal(t, "original poster", string(mustRead2(t, base, backup)),
		"the verified object moved back onto the journaled name")
	require.Equal(t, "certified restored bytes", string(mustRead2(t, base, dest)), "the destination is untouched")
	entries := w25JournalEntries(t, repo, op.ID)
	require.Len(t, entries, 1)
	require.True(t, entries[0].RestorePending, "the pending marker stays live for the retry")
	require.Empty(t, w26DirQuarNames(t, base, "/dst/W32P"))
}

func TestSweepW32_ArmedLegPostQuarantineDivergenceRetainsArmed(t *testing.T) {
	fs := afero.NewOsFs()
	repo := newP3OpRepo()
	op, dest, backup := w25SweepCrashOpInDir(t, fs, repo, t.TempDir(), "W32B", []byte("original bytes"), "stamped")

	w32ScriptRestoredDestSeam(t, true, false)

	healed, err := NewReplacementSweeper(fs, repo).Sweep(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, healed)
	require.Equal(t, "original bytes", string(mustRead2(t, fs, backup)),
		"the verified object moved back onto the journaled name")
	require.Equal(t, "original bytes", string(mustRead2(t, fs, dest)),
		"the restored destination is never removed")
	entries := w25JournalEntries(t, repo, op.ID)
	require.Len(t, entries, 1)
	require.False(t, entries[0].RestorePending, "the entry stays ARMED — no marker against an unproven destination")
	require.Empty(t, w26DirQuarNames(t, fs, filepath.Dir(backup)))
}

func TestSweepW32_AlreadyConsumedLegPostQuarantineDivergenceRetains(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()
	dest := "/out/W32R/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll("/out/W32R", config.DirPerm))
	writeSweepFile(t, base, backup, "old", 1)
	row := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "W32R", OriginalPath: "/src/w32r.mkv",
		OperationType:  models.OperationTypeUpdate,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/out/W32R"}}),
		RevertStatus:   models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, row))
	info, err := base.Stat(backup)
	require.NoError(t, err)
	idx := &replacementLedgerIndex{journaled: map[string]*models.BatchFileOperation{sweepSlash(backup): row}}

	w32ScriptRestoredDestSeam(t, true, false)

	got := NewReplacementSweeper(base, repo).sweepOne(ctx, idx, "/out/W32R", info)
	require.Equal(t, 0, got, "nothing consumed, nothing healed")
	require.Equal(t, "old", string(mustRead2(t, base, backup)),
		"the verified object moved back onto the journaled name")
	require.Equal(t, "old", string(mustRead2(t, base, dest)),
		"the restored destination is never removed")
	require.Empty(t, w26DirQuarNames(t, base, "/out/W32R"))
}

func TestSweepW32_LegacyPendingPresenceDivergenceRestoresBackup(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()
	dest := "/out/W32L/dest.jpg"
	backup := "/out/W32L/dest.jpg.dlbak." + p3HexA
	require.NoError(t, base.MkdirAll("/out/W32L", config.DirPerm))
	require.NoError(t, afero.WriteFile(base, dest, []byte("old"), config.FilePerm))
	require.NoError(t, afero.WriteFile(base, backup, []byte("old"), config.FilePerm))
	row := &models.BatchFileOperation{
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/out/W32L"}}),
		RevertStatus:   models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, row))

	fs := newW32DestPresenceGateFS(base, dest, errors.New("dest lookup wedged post-quarantine"))
	got := NewReplacementSweeper(fs, repo).retryPendingRemoval(ctx, row.ID, backup, dest, sweepSlash(backup))
	require.False(t, got)
	require.Equal(t, "old", string(mustRead2(t, base, backup)),
		"the verified object moved back onto the journaled name")
	require.Equal(t, "old", string(mustRead2(t, base, dest)), "the destination is untouched")
	require.Empty(t, w26DirQuarNames(t, base, "/out/W32L"))
}

func TestSweepW32_DurablePendingPresenceDivergenceRestoresBackup(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()
	dest := "/out/W32D/dest.jpg"
	backup := "/out/W32D/dest.jpg.dlbak." + p3HexA
	require.NoError(t, base.MkdirAll("/out/W32D", config.DirPerm))
	require.NoError(t, afero.WriteFile(base, dest, []byte("old"), config.FilePerm))
	require.NoError(t, afero.WriteFile(base, backup, []byte("old"), config.FilePerm))
	op := &models.BatchFileOperation{
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Replacements: []models.ReplacementEntry{{Destination: dest, Backup: backup, RestorePending: true}},
		}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))

	fs := newW32DestPresenceGateFS(base, dest, errors.New("dest lookup wedged post-quarantine"))
	got := NewReplacementSweeper(fs, repo).retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup))
	require.False(t, got)
	require.Equal(t, "old", string(mustRead2(t, base, backup)),
		"the verified object moved back onto the journaled name")
	entries := w25JournalEntries(t, repo, op.ID)
	require.Len(t, entries, 1)
	require.True(t, entries[0].RestorePending, "the durable marker stays live")
	require.Empty(t, w26DirQuarNames(t, base, "/out/W32D"))
}

func newFailNthJournalTxRepo(base *p3OpRepo, failAt int, err error) (*hookJournalRepo, *int) {
	calls := 0
	return &hookJournalRepo{
		BatchFileOperationRepositoryInterface: base,
		onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
			calls++
			if calls == failAt {
				return err
			}
			return base.UpdateJournalInTx(ctx, id, fn)
		},
	}, &failAt
}

func TestSweepW32_DurablePendingVanishedUnlinkPersistFailureKeepsCleanDurable(t *testing.T) {
	base := afero.NewMemMapFs()
	fs := &w8RemoveFs{Fs: base, notExist: true, fail: true}
	baseRepo := newP3OpRepo()
	repo, failAt := newFailNthJournalTxRepo(baseRepo, 2, errors.New("w32 marker persist wedged"))
	ctx := context.Background()
	dest := "/out/W32F/dest.jpg"
	backup := "/out/W32F/dest.jpg.dlbak." + p3HexA
	require.NoError(t, fs.MkdirAll("/out/W32F", config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("old"), config.FilePerm))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), config.FilePerm))
	fs.victim = backup
	op := &models.BatchFileOperation{
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Replacements: []models.ReplacementEntry{{Destination: dest, Backup: backup, RestorePending: true}},
		}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))

	sweeper := NewReplacementSweeper(fs, repo)
	got := sweeper.retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup))
	require.False(t, got, "nothing is consumed while the upgrade cannot be persisted")
	entries := w25JournalEntries(t, baseRepo, op.ID)
	require.Len(t, entries, 1)
	require.True(t, entries[0].RestorePending)
	require.Equal(t, models.RestorePendingKindClean, entries[0].PendingKind(),
		"the durable marker keeps the clean kind — the upgrade never committed")
	kind, ok := sweeper.pendingRemovalKind(sweepSlash(backup))
	require.True(t, ok)
	require.Equal(t, models.RestorePendingKindRearmRefused, kind,
		"the in-process memory still upgrades and routes the retry journal-only")
	_, statErr := base.Stat(backup)
	require.ErrorIs(t, statErr, os.ErrNotExist, "the verified object moved aside and vanished (replayed)")

	*failAt = -1
	got = sweeper.retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup))
	require.True(t, got, "the in-process rearm-refused routing converges journal-only")
	require.Empty(t, w25JournalEntries(t, baseRepo, op.ID))
}

func newW36ReservationSwapFS(base afero.Fs, swap func(name string)) (*hookFS, *bool) {
	fired := false
	return &hookFS{
		Fs: base,
		onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(name, flag, perm)
			if err == nil && swap != nil && !fired && flag&os.O_EXCL != 0 && strings.Contains(name, backupQuarantineSuffix) {
				fired = true
				return &hookFile{File: file, onClose: func() error {
					cerr := file.Close()
					if cerr == nil {
						swap(name)
					}
					return cerr
				}}, nil
			}
			return file, err
		},
	}, &fired
}

func TestRemoveReplacementBackupW36_ForeignReservationSwapRefused(t *testing.T) {
	base := afero.NewMemMapFs()
	const backup = "/w36s/poster.jpg.dlbak." + p3HexA
	w26WriteBackup(t, base, backup, "old")
	fs, fired := newW36ReservationSwapFS(base, func(name string) {
		require.NoError(t, base.Remove(name))
		require.NoError(t, afero.WriteFile(base, name, []byte("foreign reservation occupant"), 0o600))
	})

	err := quarantineAndRemoveVerifiedReplacementBackup(fs, backup, "w36 unit", nil, nil)
	require.Error(t, err)
	require.ErrorIs(t, err, fsutil.ErrPublishCollision,
		"a reservation proven foreign is the typed collision class")
	require.Contains(t, err.Error(), "no longer names the claimed empty placeholder")
	require.True(t, *fired)
	require.Equal(t, "old", string(mustRead2(t, base, backup)),
		"the journaled backup never moved — the refusal pre-empts the rename")
	names := w26DirQuarNames(t, base, "/w36s")
	require.Len(t, names, 1, "the foreign occupant keeps the .dlq. name byte-intact")
	require.Equal(t, "foreign reservation occupant", string(mustRead2(t, base, "/w36s/"+names[0])))
}

type w42HandoffFs struct {
	afero.Fs
	taken          bool
	quar           string
	takenName      string
	claims         int
	onTakeBefore   func(oldname, newname string)
	onTakeAfter    func(oldname, newname string)
	proofScript    func() (os.FileInfo, error)
	afterProof     func()
	beforeLookup2  func()
	publishErr     error
	onPublishAfter func()
	lookups        int
}

func (f *w42HandoffFs) realLstat(name string) (os.FileInfo, bool, error) {
	if ls, ok := f.Fs.(afero.Lstater); ok {
		return ls.LstatIfPossible(name)
	}
	info, err := f.Fs.Stat(name)
	return info, false, err
}

func (f *w42HandoffFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if flag&os.O_EXCL != 0 && strings.Contains(name, backupQuarantineSuffix) && !strings.Contains(name, ".vac.") {
		f.claims++
		switch f.claims {
		case 1:
			f.quar = name
		case 2:
			f.takenName = name
		}
	}
	return f.Fs.OpenFile(name, flag, perm)
}

func (f *w42HandoffFs) Rename(oldname, newname string) error {
	switch {
	case oldname == f.quar && newname == f.takenName && !f.taken:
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
	case newname == f.quar && !strings.Contains(oldname, backupQuarantineSuffix):
		if f.publishErr != nil {
			return f.publishErr
		}
		err := f.Fs.Rename(oldname, newname)
		if err == nil && f.onPublishAfter != nil {
			f.onPublishAfter()
		}
		return err
	default:
		return f.Fs.Rename(oldname, newname)
	}
}

func (f *w42HandoffFs) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if f.taken && name == f.quar {
		f.lookups++
		switch f.lookups {
		case 1:
			if f.proofScript != nil {
				info, err := f.proofScript()
				return info, false, err
			}
			info, b, err := f.realLstat(name)
			if f.afterProof != nil {
				f.afterProof()
			}
			return info, b, err
		case 2:
			if f.beforeLookup2 != nil {
				f.beforeLookup2()
			}
		}
	}
	return f.realLstat(name)
}

func TestRemoveReplacementBackupW42_PlantAtReservationBetweenVerifyAndMoveRefused(t *testing.T) {
	base := afero.NewMemMapFs()
	const backup = "/w42h/poster.jpg.dlbak." + p3HexA
	w26WriteBackup(t, base, backup, "old")
	plant := []byte("foreign plant swapped onto the reservation")
	fs := &w42HandoffFs{Fs: base}
	fs.onTakeBefore = func(oldname, _ string) {
		require.NoError(t, base.Remove(oldname))
		require.NoError(t, afero.WriteFile(base, oldname, plant, 0o600))
	}

	hold, err := quarantineReplacementBackupForRemoval(fs, backup, "w42 unit", nil, nil)
	require.Nil(t, hold)
	require.Error(t, err)
	require.ErrorIs(t, err, fsutil.ErrPublishCollision,
		"a plant at the reservation name is the typed collision class")
	require.Contains(t, err.Error(), "not the claimed reservation placeholder")
	require.Contains(t, err.Error(), "take-aside of the quarantine reservation")
	require.True(t, fs.taken, "the take-aside rename ran over the plant")
	require.Equal(t, "old", string(mustRead2(t, base, backup)),
		"the journaled backup never moved — src and entry are unchanged")
	names := w26DirQuarNames(t, base, "/w42h")
	require.Len(t, names, 1,
		"no stale taken names remain — the plant keeps the reservation name byte-intact")
	require.Equal(t, plant, mustRead2(t, base, "/w42h/"+names[0]),
		"the foreign plant survives: where the pre-wave-42 ReplaceFile destroyed it, the wave-42 handoff preserves it")
	require.Equal(t, fs.quar, "/w42h/"+names[0])
}

func TestRemoveReplacementBackupW42_PlantAtReservationDevInodeLegRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("dev/inode identity is POSIX-shaped")
	}
	base := afero.NewOsFs()
	tmp := t.TempDir()
	backup := filepath.Join(tmp, "poster.jpg.dlbak."+p3HexA)
	require.NoError(t, os.WriteFile(backup, []byte("old"), 0o600))
	foreign := filepath.Join(tmp, "foreign-placeholder")
	require.NoError(t, os.WriteFile(foreign, nil, 0o600))
	fs := &w42HandoffFs{Fs: base}
	fs.onTakeBefore = func(oldname, _ string) {
		claimInfo, lerr := os.Lstat(oldname)
		require.NoError(t, lerr)
		require.NoError(t, os.Chtimes(foreign, claimInfo.ModTime(), claimInfo.ModTime()))
		require.NoError(t, os.Remove(oldname))
		require.NoError(t, os.Rename(foreign, oldname))
	}

	hold, err := quarantineReplacementBackupForRemoval(fs, backup, "w42 unit", nil, nil)
	require.Nil(t, hold)
	require.ErrorIs(t, err, fsutil.ErrPublishCollision,
		"the placeholder-shaped substitute is refused on dev/inode alone")
	require.Contains(t, err.Error(), "not the claimed reservation placeholder")
	require.Equal(t, "old", string(mustRead2(t, base, backup)))
	entries, derr := os.ReadDir(tmp)
	require.NoError(t, derr)
	require.Len(t, entries, 2, "backup + the refused substitute at the reservation name — nothing else moved")
	var quar []string
	for _, e := range entries {
		if strings.Contains(e.Name(), backupQuarantineSuffix) {
			quar = append(quar, e.Name())
		}
	}
	require.Len(t, quar, 1)
	info, serr := os.Lstat(filepath.Join(tmp, quar[0]))
	require.NoError(t, serr)
	require.Zero(t, info.Size(), "the substitute keeps its placeholder shape byte-intact — never replaced, never unlinked")
}

func TestRemoveReplacementBackupW42_ReoccupiedAfterTakePreservesPlant(t *testing.T) {
	base := afero.NewMemMapFs()
	const backup = "/w42r/poster.jpg.dlbak." + p3HexA
	w26WriteBackup(t, base, backup, "old")
	plant := []byte("racer reclaimed the freed reservation name")
	fs := &w42HandoffFs{Fs: base}
	fs.onTakeAfter = func(oldname, _ string) {
		require.NoError(t, afero.WriteFile(base, oldname, plant, 0o600))
	}

	hold, err := quarantineReplacementBackupForRemoval(fs, backup, "w42 unit", nil, nil)
	require.Nil(t, hold)
	require.ErrorIs(t, err, fsutil.ErrPublishCollision, "the re-occupancy is the typed collision class")
	require.ErrorIs(t, err, fsutil.ErrTakeAsideRestoreFailed,
		"the no-replace restore refused to clobber the racer's claimant")
	require.Contains(t, err.Error(), "re-occupied between the take-aside and the source-freedom proof")
	require.Equal(t, "old", string(mustRead2(t, base, backup)), "src untouched — never moved")
	require.Equal(t, plant, mustRead2(t, base, fs.quar), "the racer's plant is preserved byte-intact")
	names := w26DirQuarNames(t, base, "/w42r")
	require.Len(t, names, 2, "the plant at the reservation name AND our stranded placeholder at the taken name")
	info, serr := base.Stat(fs.takenName)
	require.NoError(t, serr)
	require.Zero(t, info.Size(), "the stranded taken name holds only our 0-byte reservation placeholder")
}

func TestRemoveReplacementBackupW42_ScratchReservationSwapRefusedForeignPreserved(t *testing.T) {
	base := afero.NewMemMapFs()
	const backup = "/w42s/poster.jpg.dlbak." + p3HexA
	w26WriteBackup(t, base, backup, "old")
	foreign := []byte("foreign occupant of the taken name")
	var takenName string
	fs := newW42OnCloseClaimFS(base, 2, func(name string) {
		takenName = name
		require.NoError(t, base.Remove(name))
		require.NoError(t, afero.WriteFile(base, name, foreign, 0o600))
	}, nil)

	hold, err := quarantineReplacementBackupForRemoval(fs, backup, "w42 unit", nil, nil)
	require.Nil(t, hold)
	require.ErrorIs(t, err, fsutil.ErrTakeAsideForeign,
		"the taken-name scratch is re-proven before the move — a foreign swap refuses typed")
	require.NotErrorIs(t, err, fsutil.ErrPublishCollision)
	require.Equal(t, "old", string(mustRead2(t, base, backup)))
	require.Equal(t, foreign, mustRead2(t, base, takenName),
		"the foreign occupant of the taken name keeps its bytes byte-intact")
	names := w26DirQuarNames(t, base, "/w42s")
	require.Len(t, names, 1, "only the preserved foreign occupant remains — our placeholder was released")
	require.Equal(t, takenName, "/w42s/"+names[0])
}

func newW42OnCloseClaimFS(base afero.Fs, target int, onClose func(name string), openErr error) *hookFS {
	seen := 0
	return &hookFS{
		Fs: base,
		onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if flag&os.O_EXCL != 0 && strings.Contains(name, backupQuarantineSuffix) {
				seen++
				if seen == target {
					if openErr != nil {
						return nil, openErr
					}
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
		},
	}
}

func newW44PublishCompletedFS(base afero.Fs, onPublish func(quar string)) *hookFS {
	var quar string
	claims := 0
	return &hookFS{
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
				if onPublish != nil {
					onPublish(quar)
				}
				return fmt.Errorf("no-replace publish %s -> %s: staged source no longer names the just-linked object — staged name left untouched: %w: %w",
					oldname, newname, fsutil.ErrPublishNoReplaceStagedUnverified, fsutil.ErrPublishCompleted)
			}
			return base.Rename(oldname, newname)
		},
	}
}

func TestRemoveReplacementBackupW44_PublishCompletedSubstitutedReverifyStillRefuses(t *testing.T) {
	base := afero.NewMemMapFs()
	const backup = "/w44s/poster.jpg.dlbak." + p3HexA
	w26WriteBackup(t, base, backup, "old")
	plant := []byte("foreign substitution at the quarantine name")
	fs := newW44PublishCompletedFS(base, func(quar string) {
		require.NoError(t, base.Remove(quar))
		require.NoError(t, afero.WriteFile(base, quar, plant, 0o600))
	})

	hold, err := quarantineReplacementBackupForRemoval(fs, backup, "w44 unit", nil, nil)
	require.Nil(t, hold)
	var refused *BackupRemovalRefusedError
	require.ErrorAs(t, err, &refused,
		"the substituted quarantined object keeps the proven-foreign refusal path")
	require.NotErrorIs(t, err, errBackupQuarantineRestoreFailed,
		"the journaled name was free — the plant rode back onto it no-replace")
	require.Equal(t, plant, mustRead2(t, base, backup),
		"the foreign substitution is preserved byte-intact at the journaled name — never unlinked")
	require.Empty(t, w26DirQuarNames(t, base, "/w44s"), "no .dlq. residue after the refusal rewind")
}
