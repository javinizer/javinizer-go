package history

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

const (
	p3HexA = "0123456789abcdef"
	p3HexB = "fedcba9876543210"
	p3HexC = "aaaabbbbccccdddd"
)

func TestMain(m *testing.M) {
	pg, pp, pa, pap := sweepReclaimReleaseGrace, sweepReclaimReleasePoll, sweepReclaimAdmitGrace, sweepReclaimAdmitPoll
	sweepReclaimReleaseGrace, sweepReclaimReleasePoll, sweepReclaimAdmitGrace, sweepReclaimAdmitPoll = 50*time.Millisecond, time.Millisecond, 20*time.Millisecond, time.Millisecond
	defer func() {
		sweepReclaimReleaseGrace, sweepReclaimReleasePoll, sweepReclaimAdmitGrace, sweepReclaimAdmitPoll = pg, pp, pa, pap
	}()
	os.Exit(m.Run())
}

func writeSweepFile(t *testing.T, fs afero.Fs, path, content string, age time.Duration) {
	t.Helper()
	mustWriteFile(t, fs, path, content, 0o644)
	if age != 0 {
		mtime := time.Now().Add(-age)
		require.NoError(t, fs.Chtimes(path, mtime, mtime))
	}
}

func seedCrashWindow(t *testing.T, fs afero.Fs, repo *p3OpRepo, jobID, movieID, dir, hexTag string) (*models.BatchFileOperation, string, string) {
	t.Helper()
	dest := filepath.ToSlash(filepath.Join(dir, "poster.jpg"))
	backup := dest + ".dlbak." + hexTag
	writeSweepFile(t, fs, backup, "original-"+movieID, time.Hour)
	return journalRow(t, repo, jobID, movieID, dest, backup, 1, models.RevertStatusApplied), dest, backup
}

func w46SeedCrashWindow(t *testing.T, fs afero.Fs, repo *p3OpRepo, jobID, movieID, dir, fileName, hexTag string) (*models.BatchFileOperation, string, string) {
	t.Helper()
	dest := filepath.ToSlash(filepath.Join(dir, fileName))
	backup := dest + ".dlbak." + hexTag
	writeSweepFile(t, fs, backup, "original-"+movieID, time.Hour)
	return journalRow(t, repo, jobID, movieID, dest, backup, 1, models.RevertStatusApplied), filepath.FromSlash(dest), filepath.FromSlash(backup)
}

func installedPruneCandidate(t *testing.T, repo *p3OpRepo, jobID, movieID, dest, backup string) *models.BatchFileOperation {
	t.Helper()
	op := journalRow(t, repo, jobID, movieID, dest, backup, 1, models.RevertStatusApplied)
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.NoError(t, err)
	gf.Replacements[0].Installed = true
	op.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), op))
	return op
}

func seedPrunePending(t *testing.T, fs afero.Fs, repo *p3OpRepo, jobID, movieID, dest string, writeDest, writeBackup bool) (*models.BatchFileOperation, string) {
	t.Helper()
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, fs.MkdirAll(filepath.Dir(dest), 0o755))
	if writeDest {
		mustWriteFile(t, fs, dest, "organized", 0o644)
	}
	if writeBackup {
		mustWriteFile(t, fs, backup, "old", 0o644)
	}
	op := installedPruneCandidate(t, repo, jobID, movieID, dest, backup)
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.NoError(t, err)
	require.True(t, gf.Replacements[0].SetRestorePending(models.RestorePendingKindPrune))
	op.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), op))
	return op, backup
}

type w46CancelOnFirstTouchFs struct {
	afero.Fs
	trigger map[string]bool
	cancel  context.CancelFunc
	mu      sync.Mutex
	fired   bool
}

func (f *w46CancelOnFirstTouchFs) fireOn(name string) {
	f.mu.Lock()
	if !f.fired && f.trigger[filepath.ToSlash(name)] {
		f.fired = true
		f.cancel()
	}
	f.mu.Unlock()
}
func (f *w46CancelOnFirstTouchFs) Open(name string) (afero.File, error) {
	f.fireOn(name)
	return f.Fs.Open(name)
}
func (f *w46CancelOnFirstTouchFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	f.fireOn(name)
	return f.Fs.OpenFile(name, flag, perm)
}

func TestSweepW46_StalledAndCanceled(t *testing.T) {
	for _, tc := range []struct {
		name, dir string
		run       func(*ReplacementSweeper, context.Context, string) (int, error)
	}{
		{"sweep", "/w46-stall", func(s *ReplacementSweeper, ctx context.Context, _ string) (int, error) { return s.Sweep(ctx) }},
		{"dirs", "/w46-stalld", func(s *ReplacementSweeper, ctx context.Context, _ string) (int, error) {
			return s.SweepDirs(ctx, []string{"/w46-stalld"})
		}},
		{"dests", "/w46-stallg", func(s *ReplacementSweeper, ctx context.Context, d string) (int, error) {
			return s.SweepDestinations(ctx, []string{d})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, repo := afero.NewMemMapFs(), newP3OpRepo()
			op, dest, backup := seedCrashWindow(t, base, repo, "job-"+tc.name, "STL-001", tc.dir, p3HexA)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			fs := &hookFS{Fs: base, onOpen: func(name string) (afero.File, error) {
				if filepath.ToSlash(name) == tc.dir {
					once.Do(func() { close(entered) })
					<-release
				}
				return base.Open(name)
			}}
			go func() { <-entered; cancel(); close(release) }()
			healed, err := tc.run(NewReplacementSweeper(fs, repo), ctx, dest)
			require.True(t, errors.Is(err, context.Canceled) && healed == 0 && p3ReadFile(t, base, backup) == "original-STL-001" && len(readReplacements(t, repo, op.ID)) == 1)
			statOrMissing(t, base, filepath.ToSlash(fsutil.ReplacementBusyPath(dest)), false)
			statOrMissing(t, base, dest, false)
		})
	}
	t.Run("sweepOne canceled at entry", func(t *testing.T) {
		fs, repo := afero.NewMemMapFs(), newP3OpRepo()
		op, dest, backup := seedCrashWindow(t, fs, repo, "job-w46-direct", "DIR-001", "/w46-direct", p3HexA)
		s := NewReplacementSweeper(fs, repo)
		idx, err := s.index(context.Background())
		require.NoError(t, err)
		info, err := fs.Stat(backup)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		require.Zero(t, s.sweepOne(ctx, idx, "/w46-direct", info))
		statOrMissing(t, fs, dest, false)
		require.Len(t, readReplacements(t, repo, op.ID), 1)
	})
}

func TestSweepBusyClaimW56_AdmitGates(t *testing.T) {
	t.Run("idle reclaim", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			require.NoError(t, fs.MkdirAll("/w56-idle", 0o755))
			dest := "/w56-idle/poster.jpg"
			busyRelease, busyToken, err := fsutil.AcquireReplacementBusyEx(fs, dest)
			require.NoError(t, err)
			defer busyRelease()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			claim, untrack := recordSweepBusyClaim(ctx, fs, dest, busyToken, busyRelease)
			defer untrack()
			destRelease := fsutil.SharedDestLocks().Acquire(dest)
			destReleased := make(chan struct{})
			require.True(t, claim.bindDestLock(func() { destRelease(); close(destReleased) }))
			defer claim.releaseDestLock()
			cancel()
			start := time.Now()
			require.True(t, reclaimAbandonedSweepBusyMarker(dest))
			require.Less(t, time.Since(start), sweepReclaimAdmitGrace)
			require.True(t, claim.released.Load() && !claim.wedged.Load())
			select {
			case <-destReleased:
			default:
				t.Fatal("idle reclaim must release dest lock")
			}
			statOrMissing(t, fs, filepath.ToSlash(fsutil.ReplacementBusyPath(dest)), false)
		})
	})
	t.Run("trylock contention abandons", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, fs.MkdirAll("/w56-contention", 0o755))
		dest := "/w56-contention/poster.jpg"
		busyRelease, busyToken, err := fsutil.AcquireReplacementBusyEx(fs, dest)
		require.NoError(t, err)
		defer busyRelease()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		claim, untrack := recordSweepBusyClaim(ctx, fs, dest, busyToken, busyRelease)
		defer untrack()
		log := swapRevokeLog(t)
		claim.admitMu.Lock()
		t.Cleanup(claim.admitMu.Unlock)
		require.True(t, claim.abandonIfRevoked("destination publish", "backup", dest))
		require.False(t, claim.admitHeld || claim.isRevoked())
		require.Equal(t, []string{"destination publish"}, log.phases)
		require.Equal(t, []uint64{claim.epoch}, log.epochs)
		require.True(t, fsutil.ReplacementBusyMarkerIsOurs(fs, dest, busyToken))
	})
}

func w30RefusedRow(t *testing.T, repo *p3OpRepo, movieID, dest, hexTail string) *models.BatchFileOperation {
	t.Helper()
	return mustCreateOp(t, repo, &models.BatchFileOperation{
		BatchJobID: "job-w30", MovieID: movieID, OriginalPath: "/src/" + movieID + ".mkv", OperationType: models.OperationTypeUpdate,
		GeneratedFiles: singleRepLedger(models.ReplacementEntry{Destination: dest, Backup: dest + ".dlbak." + hexTail, DestSeq: 1, RestorePending: true, RestorePendingKind: models.RestorePendingKindRearmRefused}),
		RevertStatus:   models.RevertStatusApplied,
	})
}

func w30PendingCount(t *testing.T, repo *p3OpRepo) int {
	t.Helper()
	pending := 0
	for _, row := range repo.ops {
		gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
		require.NoError(t, err)
		for _, rep := range gf.Replacements {
			if rep.RestorePending {
				pending++
			}
		}
	}
	return pending
}

func TestSweepW30_RearmRefusedGuards(t *testing.T) {
	for _, kind := range []string{"busy", "busy-deny", "backup-indeterminate", "cancel-mid-loop"} {
		t.Run(kind, func(t *testing.T) {
			base, repo := afero.NewMemMapFs(), newP3OpRepo()
			var fs afero.Fs = base
			var dbRepo database.BatchFileOperationRepositoryInterface = repo
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			dest := "/out/W30-" + kind + "/poster.jpg"
			writeSweepFile(t, base, dest, "restored", 0)
			w30RefusedRow(t, repo, "W30-"+kind, dest, p3HexA)
			switch kind {
			case "busy":
				rel, err := fsutil.AcquireReplacementBusy(base, dest)
				require.NoError(t, err)
				t.Cleanup(rel)
			case "busy-deny":
				denyPath := fsutil.ReplacementBusyPath(dest)
				fs = &hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
					if name == denyPath {
						return nil, os.ErrPermission
					}
					return base.OpenFile(name, flag, perm)
				}}
			case "backup-indeterminate":
				denyPath := dest + ".dlbak." + p3HexA
				fs = &hookLstaterFS{
					hookFS: hookFS{Fs: base, onStat: func(name string) (os.FileInfo, error) {
						if name == denyPath {
							return nil, os.ErrPermission
						}
						return base.Stat(name)
					}},
					onLstat: func(name string) (os.FileInfo, bool, error) {
						if name == denyPath {
							return nil, false, os.ErrPermission
						}
						info, err := base.Stat(name)
						return info, false, err
					},
				}
			case "cancel-mid-loop":
				destB := "/out/W30-cancel-b/poster.jpg"
				writeSweepFile(t, base, destB, "restored-b", 0)
				w30RefusedRow(t, repo, "W30-cancel-b", destB, p3HexB)
				var once sync.Once
				dbRepo = &hookJournalRepo{BatchFileOperationRepositoryInterface: repo, onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
					err := repo.UpdateJournalInTx(ctx, id, fn)
					once.Do(cancel)
					return err
				}}
			}
			healed, err := NewReplacementSweeper(fs, dbRepo).Sweep(ctx)
			if kind == "cancel-mid-loop" {
				require.ErrorIs(t, err, context.Canceled)
				require.Equal(t, 1, healed)
			} else {
				require.NoError(t, err)
				require.Zero(t, healed)
			}
			require.Equal(t, 1, w30PendingCount(t, repo))
		})
	}
}

func TestRestoreReplacementJournalW50_SweepClaimArbitration(t *testing.T) {
	t.Run("reclaims abandoned dest lock", func(t *testing.T) {
		f := newP3Fixture()
		op, dest := f.addAppliedOp(t, "job-w50", "W50-LOCK", false, "new", p3Replacement{seq: 1, backupBytes: "old"})
		rel, tok, err := fsutil.AcquireReplacementBusyEx(f.fs, dest)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		claim, untrack := recordSweepBusyClaim(ctx, f.fs, dest, tok, rel)
		require.True(t, claim.bindDestLock(fsutil.SharedDestLocks().Acquire(dest)))
		cancel()
		ch := make(chan error, 1)
		go func() {
			r, e := NewReverter(f.fs, f.repo).restoreReplacementJournal(context.Background(), op)
			if e == nil {
				require.True(t, r[dest])
			}
			ch <- e
		}()
		select {
		case e := <-ch:
			require.NoError(t, e)
		case <-time.After(5 * time.Second):
			t.Fatal("revert hung")
		}
		require.Equal(t, "old", p3ReadFile(t, f.fs, dest))
		statOrMissing(t, f.fs, dest+".dlbak.a", false)
		statOrMissing(t, f.fs, fsutil.ReplacementBusyPath(dest), false)
		require.Empty(t, readReplacements(t, f.repo, op.ID))
		claim.releaseDestLock()
		rel()
		untrack()
		require.False(t, reclaimAbandonedSweepBusyMarker(dest))
		fsutil.SharedDestLocks().Acquire(dest)()
	})
	t.Run("live claim keeps blocking", func(t *testing.T) {
		f := newP3Fixture()
		op, dest := f.addAppliedOp(t, "job-w50-live", "W50-LIVE", false, "new", p3Replacement{seq: 1, backupBytes: "old"})
		rel, tok, err := fsutil.AcquireReplacementBusyEx(f.fs, dest)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		claim, untrack := recordSweepBusyClaim(ctx, f.fs, dest, tok, rel)
		require.True(t, claim.bindDestLock(fsutil.SharedDestLocks().Acquire(dest)))
		blocked := make(chan error, 1)
		go func() {
			_, e := NewReverter(f.fs, f.repo).restoreReplacementJournal(context.Background(), op)
			blocked <- e
		}()
		select {
		case e := <-blocked:
			t.Fatalf("live claim must block, got %v", e)
		case <-time.After(200 * time.Millisecond):
		}
		untrack()
		rel()
		claim.releaseDestLock()
		require.NoError(t, <-blocked)
		require.Equal(t, "old", p3ReadFile(t, f.fs, dest))
		require.Empty(t, readReplacements(t, f.repo, op.ID))
	})
	t.Run("late recorded claim reclaimed by busy leg", func(t *testing.T) {
		f := newP3Fixture()
		op, dest := f.addAppliedOp(t, "job-w50-retry", "W50-RETRY", false, "new", p3Replacement{seq: 1, backupBytes: "old"})
		rel, tok, err := fsutil.AcquireReplacementBusyEx(f.fs, dest)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		prev := preDestLockConsultHook
		t.Cleanup(func() { preDestLockConsultHook = prev })
		var untrack func()
		hooked := false
		preDestLockConsultHook = func(d string) {
			if d == dest && !hooked {
				hooked = true
				_, untrack = recordSweepBusyClaim(ctx, f.fs, dest, tok, rel)
			}
		}
		restored, err := NewReverter(f.fs, f.repo).restoreReplacementJournal(context.Background(), op)
		require.NoError(t, err)
		require.True(t, hooked && restored[dest])
		require.Empty(t, readReplacements(t, f.repo, op.ID))
		rel()
		untrack()
	})
}

func TestSweepBusyClaimW50_RecordBindsBothArbitrationHolds(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/w50-unit", 0o755))
	dest := "/w50-unit/poster.jpg"
	rel, tok, err := fsutil.AcquireReplacementBusyEx(fs, dest)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	claim, untrack := recordSweepBusyClaim(ctx, fs, dest, tok, rel)
	require.True(t, claim.bindDestLock(fsutil.SharedDestLocks().Acquire(dest)))
	require.False(t, reclaimAbandonedSweepBusyMarker(dest))
	cancel()
	require.True(t, reclaimAbandonedSweepBusyMarker(dest))
	statOrMissing(t, fs, fsutil.ReplacementBusyPath(dest), false)
	freed := make(chan func(), 1)
	go func() { freed <- fsutil.SharedDestLocks().Acquire(dest) }()
	select {
	case f := <-freed:
		f()
	case <-time.After(5 * time.Second):
		t.Fatal("dest lock not released")
	}
	claim.releaseDestLock()
	rel()
	untrack()
	require.False(t, reclaimAbandonedSweepBusyMarker(dest))
	mRel, mTok, err := fsutil.AcquireReplacementBusyEx(fs, dest)
	require.NoError(t, err)
	ctx2, cancel2 := context.WithCancel(context.Background())
	_, untrack2 := recordSweepBusyClaim(ctx2, fs, dest, mTok, mRel)
	cancel2()
	require.True(t, reclaimAbandonedSweepBusyMarker(dest))
	untrack2()
}

type w18MalformedCallRepo struct {
	*p3OpRepo
	calls, brokeAt int
	fail           map[int]error
}

func (m *w18MalformedCallRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	m.calls++
	if err, ok := m.fail[m.calls]; ok {
		return err
	}
	if m.calls == m.brokeAt {
		_, _, err := fn(&models.BatchFileOperation{ID: id, GeneratedFiles: `{"replacements":broken`})
		return err
	}
	return m.p3OpRepo.UpdateJournalInTx(ctx, id, fn)
}

func TestReplacementSweepCompensationW18C(t *testing.T) {
	t.Run("rearm success undoes restore", func(t *testing.T) {
		base, baseRepo, ctx := afero.NewMemMapFs(), newP3OpRepo(), context.Background()
		dest, backup := "/out/W18C-CONTROL/poster.jpg", "/out/W18C-CONTROL/poster.jpg.dlbak."+p3HexB
		writeSweepFile(t, base, backup, "old", time.Hour)
		op := journalRow(t, baseRepo, "job-w18c", "W18C-CONTROL", dest, backup, 1, models.RevertStatusApplied)
		repo := &w18TxFailRepo{p3OpRepo: baseRepo, fail: map[int]error{3: errors.New("w18c consumption transaction wedged")}}
		logs := captureLogs(t)
		healed, err := NewReplacementSweeper(base, repo).Sweep(ctx)
		require.NoError(t, err)
		require.Zero(t, healed)
		statOrMissing(t, base, dest, false)
		require.Equal(t, "old", p3ReadFile(t, base, backup))
		require.False(t, readReplacements(t, baseRepo, op.ID)[0].RestorePending)
		require.Contains(t, logs.String(), "restore undone, will retry")
		repo.fail = nil
		healed, err = NewReplacementSweeper(base, repo).Sweep(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, healed)
		require.Equal(t, "old", p3ReadFile(t, base, dest))
		statOrMissing(t, base, backup, false)
	})
	t.Run("rearm collision marker failure keeps everything", func(t *testing.T) {
		base, baseRepo, ctx := afero.NewMemMapFs(), newP3OpRepo(), context.Background()
		dest, backup := "/out/W18C-TRIPLE/poster.jpg", "/out/W18C-TRIPLE/poster.jpg.dlbak."+p3HexA
		writeSweepFile(t, base, backup, "old", time.Hour)
		op := journalRow(t, baseRepo, "job-w18c", "W18C-TRIPLE", dest, backup, 1, models.RevertStatusApplied)
		consumeErr := errors.New("w18c consumption transaction wedged")
		repo := &w18MalformedCallRepo{p3OpRepo: baseRepo, brokeAt: 4, fail: map[int]error{3: consumeErr}}
		fs := &w15BackupRaceFs{Fs: base, target: backup, foreign: []byte("foreign-bytes")}
		logs := captureLogs(t)
		sweeper := NewReplacementSweeper(fs, repo)
		healed, err := sweeper.Sweep(ctx)
		require.NoError(t, err)
		require.Zero(t, healed)
		require.True(t, fs.fired)
		require.Equal(t, "old", p3ReadFile(t, base, dest))
		require.Equal(t, "foreign-bytes", p3ReadFile(t, base, backup))
		require.False(t, readReplacements(t, baseRepo, op.ID)[0].RestorePending)
		for _, s := range []string{consumeErr.Error(), fsutil.ErrPublishCollision.Error(), "restore-pending persistence failed", "restored destination retained"} {
			require.Contains(t, logs.String(), s)
		}
		require.True(t, sweeper.hasPendingRemoval(sweepSlash(backup)))
		repo.fail, repo.brokeAt = nil, 0
		healed, err = sweeper.Sweep(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, healed)
		require.Equal(t, "foreign-bytes", p3ReadFile(t, base, backup))
		require.Empty(t, readReplacements(t, baseRepo, op.ID))
	})
}

func covCreateRootRow(t *testing.T, repo *p3OpRepo, dir string) *models.BatchFileOperation {
	t.Helper()
	return mustCreateOp(t, repo, &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "COV-ROOT-" + dir, OriginalPath: "/src/cov-root.mkv", OperationType: models.OperationTypeUpdate,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{dir}}), RevertStatus: models.RevertStatusApplied,
	})
}

func TestReplacementSweepCoverage(t *testing.T) {
	ctx := context.Background()
	t.Run("busy marker error keeps backup", func(t *testing.T) {
		base, repo := afero.NewMemMapFs(), newP3OpRepo()
		dest, backup := "/out/W14A-ERROR/poster.jpg", "/out/W14A-ERROR/poster.jpg.dlbak."+p3HexA
		writeSweepFile(t, base, backup, "old", time.Hour)
		journalRow(t, repo, "j", "W14A-ERROR", dest, backup, 1, models.RevertStatusApplied)
		healed, err := NewReplacementSweeper(afero.NewReadOnlyFs(base), repo).Sweep(ctx)
		require.True(t, err == nil && healed == 0 && p3ReadFile(t, base, backup) == "old")
	})
	t.Run("targeted prefix split", func(t *testing.T) {
		fs, repo, dir := afero.NewMemMapFs(), newP3OpRepo(), "/out/COV-TGT"
		dest, target, sibling := dir+"/poster.jpg", dir+"/poster.jpg.dlbak."+p3HexA, dir+"/fanart.jpg.dlbak."+p3HexB
		writeSweepFile(t, fs, target, "target", time.Hour)
		writeSweepFile(t, fs, sibling, "sibling", time.Hour)
		covCreateRootRow(t, repo, dir)
		healed, err := NewReplacementSweeper(fs, repo).SweepDestinations(ctx, []string{dest})
		require.True(t, err == nil && healed == 1 && p3ReadFile(t, fs, dest) == "target")
		statOrMissing(t, fs, sibling, true)
	})
	t.Run("orphan errors", func(t *testing.T) {
		fs, base, dir := afero.NewMemMapFs(), newP3OpRepo(), "/out/COV-OWN"
		writeSweepFile(t, fs, dir+"/poster.jpg", "current", time.Hour)
		writeSweepFile(t, fs, dir+"/poster.jpg.dlbak."+p3HexA, "old", time.Hour)
		covCreateRootRow(t, base, dir)
		h, err := NewReplacementSweeper(fs, &hookJournalRepo{BatchFileOperationRepositoryInterface: base, onFindOperationsByDestination: func(context.Context, string) ([]models.BatchFileOperation, error) {
			return nil, errors.New("ownership query failed")
		}}).Sweep(ctx)
		require.True(t, err == nil && h == 0)
		h, err = NewReplacementSweeper(fs, &hookJournalRepo{BatchFileOperationRepositoryInterface: base, onFindOperationsByDestination: func(context.Context, string) ([]models.BatchFileOperation, error) {
			return []models.BatchFileOperation{{GeneratedFiles: `{"replacements":broken`}, {GeneratedFiles: `{"roots":["/out/not-this-dir"]}`}}, nil
		}}).Sweep(ctx)
		require.True(t, err == nil && h == 0 && p3ReadFile(t, fs, dir+"/poster.jpg") == "current")
		fs2, repo2, d2 := newStagedWedgeHistoryFS(afero.NewMemMapFs()), newP3OpRepo(), "/out/COV-ORPHAN-ERR"
		writeSweepFile(t, fs2, d2+"/poster.jpg.dlbak."+p3HexA, "old", time.Hour)
		covCreateRootRow(t, repo2, d2)
		h, err = NewReplacementSweeper(fs2, repo2).Sweep(ctx)
		require.True(t, err == nil && h == 0)
	})
	t.Run("consumed and undo error and heal", func(t *testing.T) {
		fs, repo, dir := afero.NewMemMapFs(), newP3OpRepo(), "/out/COV-CONSUMED"
		dest, backup := dir+"/poster.jpg", dir+"/poster.jpg.dlbak."+p3HexA
		writeSweepFile(t, fs, backup, "old", time.Hour)
		op := covCreateRootRow(t, repo, dir)
		info, _ := fs.Stat(backup)
		require.Equal(t, 1, NewReplacementSweeper(fs, repo).sweepOne(ctx, &replacementLedgerIndex{journaled: map[string]*models.BatchFileOperation{sweepSlash(backup): {ID: op.ID}}}, dir, info))
		require.Equal(t, "old", p3ReadFile(t, fs, dest))
		statOrMissing(t, fs, backup, false)

		d2, b2 := "/out/COV-CONSUME-ERR/poster.jpg", "/out/COV-CONSUME-ERR/poster.jpg.dlbak."+p3HexA
		fs2, base2 := &removeFailFs{Fs: afero.NewMemMapFs(), victim: d2}, newP3OpRepo()
		writeSweepFile(t, fs2, b2, "old", time.Hour)
		journalRow(t, base2, "j", "COV-CONSUME-ERR", d2, b2, 1, models.RevertStatusApplied)
		h, err := NewReplacementSweeper(fs2, &w18TxFailRepo{p3OpRepo: base2, fail: map[int]error{2: errors.New("transient")}}).Sweep(ctx)
		require.True(t, err == nil && h == 0)
		statOrMissing(t, fs2, b2, true)

		d3, b3 := "/out/w16-heal/poster.jpg", "/out/w16-heal/poster.jpg.dlbak."+p3HexB
		writeSweepFile(t, fs, b3, "pre-crash", time.Hour)
		op3 := journalRow(t, repo, "j", "W16-HEAL", d3, b3, 1, models.RevertStatusApplied)
		h, err = NewReplacementSweeper(fs, repo).Sweep(ctx)
		require.True(t, err == nil && h == 1 && p3ReadFile(t, fs, d3) == "pre-crash" && len(readReplacements(t, repo, op3.ID)) == 0)
	})
}

func newCancelOnPruneQuarantineFS(base afero.Fs, cancel context.CancelFunc, plantPath string, plantBytes []byte, postMoveErr error, revokeDest string, revoke bool) *hookLstaterFS {
	fired, quarName := false, ""
	return &hookLstaterFS{
		hookFS: hookFS{Fs: base, onRename: func(oldname, newname string) error {
			err := base.Rename(oldname, newname)
			if err == nil && !fired && strings.Contains(newname, backupQuarantineSuffix) && !strings.Contains(oldname, backupQuarantineSuffix) {
				fired, quarName = true, newname
				if revoke {
					key := sweepBusyClaims.resolver.Key(revokeDest)
					sweepBusyClaims.mu.Lock()
					if c := sweepBusyClaims.byDest[key]; c != nil {
						c.revoke()
					}
					sweepBusyClaims.mu.Unlock()
				}
				if plantPath != "" {
					if werr := afero.WriteFile(base, plantPath, plantBytes, 0o644); werr != nil {
						return werr
					}
				}
				if cancel != nil && !revoke {
					cancel()
				}
			}
			return err
		}},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			if postMoveErr != nil && fired && name == quarName {
				return nil, false, postMoveErr
			}
			if ls, ok := base.(afero.Lstater); ok {
				return ls.LstatIfPossible(name)
			}
			info, err := base.Stat(name)
			return info, false, err
		},
	}
}

func TestReplacementSweeper_PruneOperationBackups(t *testing.T) {
	ctx := context.Background()
	t.Run("early branches", func(t *testing.T) {
		repo := newP3OpRepo()
		valid := models.BatchFileOperation{ID: 1, GeneratedFiles: singleRepLedger(models.ReplacementEntry{Destination: "/out/EARLY/poster.jpg", Backup: "/out/EARLY/poster.jpg.dlbak." + p3HexA, Installed: true})}
		require.NoError(t, NewReplacementSweeper(afero.NewMemMapFs(), repo).PruneOperationBackups(ctx, nil))
		var nilSweeper *ReplacementSweeper
		require.Error(t, nilSweeper.PruneOperationBackups(ctx, []models.BatchFileOperation{valid}))
		require.Error(t, (&ReplacementSweeper{}).PruneOperationBackups(ctx, []models.BatchFileOperation{valid}))
		require.Error(t, NewReplacementSweeper(afero.NewMemMapFs(), repo).PruneOperationBackups(ctx, []models.BatchFileOperation{{ID: 2, GeneratedFiles: `{"replacements":`}}))
		require.Error(t, NewReplacementSweeper(afero.NewMemMapFs(), repo).PruneOperationBackups(ctx, []models.BatchFileOperation{{ID: 3, GeneratedFiles: singleRepLedger(models.ReplacementEntry{Destination: "/out/EARLY/poster.jpg", Installed: true})}}))
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		require.Error(t, NewReplacementSweeper(afero.NewMemMapFs(), repo).PruneOperationBackups(cctx, []models.BatchFileOperation{valid}))
	})
	t.Run("unconfirmed and rearm-refused and missing marker", func(t *testing.T) {
		for _, tc := range []struct{ name, kind, want string }{
			{"unconfirmed", "", "install is unconfirmed"},
			{"rearm-refused", models.RestorePendingKindRearmRefused, "ownership is rearm-refused"},
			{"missing-row", "installed", database.ErrNotFound.Error()},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fs, repo := afero.NewMemMapFs(), newP3OpRepo()
				dest, backup := "/out/PR-"+tc.name+"/poster.jpg", "/out/PR-"+tc.name+"/poster.jpg.dlbak."+p3HexA
				writeSweepFile(t, fs, dest, "current", time.Hour)
				writeSweepFile(t, fs, backup, "old", time.Hour)
				var op *models.BatchFileOperation
				if tc.kind == "" {
					op = journalRow(t, repo, "j", tc.name, dest, backup, 1, models.RevertStatusApplied)
				} else {
					op = installedPruneCandidate(t, repo, "j", tc.name, dest, backup)
					if tc.kind != "installed" {
						gf, _ := models.ParseGeneratedFiles(op.GeneratedFiles)
						gf.Replacements[0].SetRestorePending(tc.kind)
						op.GeneratedFiles = models.MarshalLedgerJSON(gf)
					}
				}
				delete(repo.ops, op.ID)
				require.ErrorContains(t, NewReplacementSweeper(fs, repo).PruneOperationBackups(ctx, []models.BatchFileOperation{*op}), tc.want)
				statOrMissing(t, fs, backup, true)
			})
		}
	})
	t.Run("busy token unavailable", func(t *testing.T) {
		repo := newP3OpRepo()
		op := installedPruneCandidate(t, repo, "j", "PRUNE-TOKEN", "/out/PT/poster.jpg", "/out/PT/poster.jpg.dlbak."+p3HexA)
		delete(repo.ops, op.ID)
		swapBusyAcquireProvenanceUnavailable(t)
		require.ErrorContains(t, NewReplacementSweeper(afero.NewMemMapFs(), repo).PruneOperationBackups(ctx, []models.BatchFileOperation{*op}), "provenance unavailable")
	})
	t.Run("error branches", func(t *testing.T) {
		base := newP3OpRepo()
		op := installedPruneCandidate(t, base, "j", "PR", "/out/PR/poster.jpg", "/out/PR/poster.jpg.dlbak."+p3HexA)
		rErr := &hookJournalRepo{BatchFileOperationRepositoryInterface: base, onFindOperationsWithLedger: func(context.Context) ([]models.BatchFileOperation, error) {
			return nil, errors.New("ledger read failed")
		}}
		require.ErrorContains(t, NewReplacementSweeper(afero.NewMemMapFs(), rErr).PruneOperationBackups(ctx, []models.BatchFileOperation{*op}), "ledger read failed")
		require.ErrorContains(t, NewReplacementSweeper(afero.NewMemMapFs(), base).PruneOperationBackups(ctx, []models.BatchFileOperation{*op}), "is absent during prune")
		cctx, cancel := context.WithCancel(ctx)
		rCancel := &hookJournalRepo{BatchFileOperationRepositoryInterface: base, onFindOperationsWithLedger: func(c context.Context) ([]models.BatchFileOperation, error) {
			rows, err := base.FindOperationsWithLedger(c)
			cancel()
			return rows, err
		}}
		require.ErrorIs(t, NewReplacementSweeper(afero.NewMemMapFs(), rCancel).PruneOperationBackups(cctx, []models.BatchFileOperation{*op}), context.Canceled)
		mustCreateOp(t, base, &models.BatchFileOperation{GeneratedFiles: `{"replacements":broken`})
		require.ErrorContains(t, NewReplacementSweeper(afero.NewMemMapFs(), base).PruneOperationBackups(ctx, []models.BatchFileOperation{*op}), "cannot prove backup")

		fsU, repoU, bU := &removeFailFs{Fs: afero.NewMemMapFs(), victim: "/out/PU/poster.jpg.dlbak." + p3HexA}, newP3OpRepo(), "/out/PU/poster.jpg.dlbak."+p3HexA
		mustWriteFile(t, fsU, "/out/PU/poster.jpg", "current", 0o644)
		mustWriteFile(t, fsU, bU, "old", 0o644)
		opU := installedPruneCandidate(t, repoU, "j", "PU", "/out/PU/poster.jpg", bU)
		require.Error(t, NewReplacementSweeper(fsU, repoU).PruneOperationBackups(ctx, []models.BatchFileOperation{*opU}))
		statOrMissing(t, fsU, bU, true)
	})
	t.Run("quarantine symlink failure", func(t *testing.T) {
		fs, dir, repo := afero.NewOsFs(), t.TempDir(), newP3OpRepo()
		dest, backup := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak."+p3HexA)
		mustWriteFile(t, fs, dest, "current", 0o644)
		require.NoError(t, os.Symlink(filepath.Join(dir, "missing"), backup))
		op := installedPruneCandidate(t, repo, "j", "PS", dest, backup)
		require.ErrorContains(t, NewReplacementSweeper(fs, repo).PruneOperationBackups(ctx, []models.BatchFileOperation{*op}), "symlink")
		_, err := os.Lstat(backup)
		require.NoError(t, err)
	})
	t.Run("quarantine hooks", func(t *testing.T) {
		for _, tc := range []struct {
			name, plant, want string
			postErr           error
			revoke, checkPtr  bool
		}{
			{"cancel-after", "", context.Canceled.Error(), nil, false, false},
			{"post-move-verify", "foreign", "post-move verification failed", errors.New("post-move verification failed"), false, true},
			{"revoke-after", "", fsutil.ErrReplacementBusy.Error(), nil, true, true},
			{"restore-refusal", "foreign", context.Canceled.Error(), nil, false, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				base, repo := afero.NewMemMapFs(), newP3OpRepo()
				cctx, cancel := context.WithCancel(ctx)
				dest, backup := "/out/PQ-"+tc.name+"/poster.jpg", "/out/PQ-"+tc.name+"/poster.jpg.dlbak."+p3HexA
				plantPath := ""
				if tc.plant != "" {
					plantPath = backup
				}
				fs := newCancelOnPruneQuarantineFS(base, cancel, plantPath, []byte(tc.plant), tc.postErr, dest, tc.revoke)
				mustWriteFile(t, fs, dest, "current", 0o644)
				mustWriteFile(t, fs, backup, "old", 0o644)
				op := installedPruneCandidate(t, repo, "j", tc.name, dest, backup)
				require.ErrorContains(t, NewReplacementSweeper(fs, repo).PruneOperationBackups(cctx, []models.BatchFileOperation{*op}), tc.want)
				if tc.checkPtr {
					e := readReplacements(t, repo, op.ID)[0]
					require.True(t, e.RestorePending && e.PendingKind() == models.RestorePendingKindPrune)
					require.Contains(t, e.Backup, backupQuarantineSuffix)
					if tc.plant != "" && tc.name == "restore-refusal" {
						require.Equal(t, "foreign", p3ReadFile(t, fs, backup))
					}
				} else {
					statOrMissing(t, fs, backup, true)
				}
			})
		}
	})
	t.Run("unlink restore failure persists quarantine", func(t *testing.T) {
		base, repo := afero.NewMemMapFs(), newP3OpRepo()
		dest, backup := "/out/PUR/poster.jpg", "/out/PUR/poster.jpg.dlbak."+p3HexA
		fired := false
		remFS := &removeFailFs{Fs: base, victim: backup}
		fs := &hookFS{Fs: remFS, onRename: func(oldname, newname string) error {
			err := base.Rename(oldname, newname)
			if err == nil && !fired && strings.Contains(newname, backupQuarantineSuffix) && !strings.Contains(oldname, backupQuarantineSuffix) {
				fired = true
				return afero.WriteFile(base, backup, []byte("foreign"), 0o644)
			}
			return err
		}}
		mustWriteFile(t, base, dest, "current", 0o644)
		mustWriteFile(t, base, backup, "old", 0o644)
		op := installedPruneCandidate(t, repo, "j", "PUR", dest, backup)
		require.ErrorContains(t, NewReplacementSweeper(fs, repo).PruneOperationBackups(ctx, []models.BatchFileOperation{*op}), "journaled name")
		e := readReplacements(t, repo, op.ID)[0]
		require.True(t, e.RestorePending && e.PendingKind() == models.RestorePendingKindPrune && strings.Contains(e.Backup, backupQuarantineSuffix))
	})
	t.Run("retraction failure and revoke before quarantine and bind", func(t *testing.T) {
		fs, base := afero.NewMemMapFs(), newP3OpRepo()
		destA, backupA := "/out/RF/a.jpg", "/out/RF/a.jpg.dlbak."+p3HexA
		destB, backupB := "/out/RF/b.jpg", "/out/RF/b.jpg.dlbak."+p3HexB
		writeSweepFile(t, fs, destA, "a", time.Hour)
		writeSweepFile(t, fs, backupA, "oa", time.Hour)
		writeSweepFile(t, fs, destB, "b", time.Hour)
		writeSweepFile(t, fs, backupB, "ob", time.Hour)
		op := mustCreateOp(t, base, &models.BatchFileOperation{BatchJobID: "rf", RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: destA, Backup: backupA, Installed: true}, {Destination: destB, Backup: backupB, Installed: true}}})})
		calls := 0
		repo := &hookJournalRepo{BatchFileOperationRepositoryInterface: base, onUpdateJournalInTx: func(c context.Context, id uint, fn database.JournalUpdateFn) error {
			calls++
			if calls > 2 {
				return errors.New("journal retraction failed")
			}
			return base.UpdateJournalInTx(c, id, fn)
		}}
		prev := acquireReplacementBusyExFn
		acquireReplacementBusyExFn = func(fsys afero.Fs, d string) (func(), string, error) {
			if d == destB {
				return nil, "", fsutil.ErrReplacementBusy
			}
			return fsutil.AcquireReplacementBusyEx(fsys, d)
		}
		require.ErrorContains(t, NewReplacementSweeper(fs, repo).PruneOperationBackups(ctx, []models.BatchFileOperation{*op}), "retract consumed entries")
		acquireReplacementBusyExFn = prev

		base2 := newP3OpRepo()
		destR := "/out/RVQ/poster.jpg"
		opR := installedPruneCandidate(t, base2, "j", "RVQ", destR, destR+".dlbak."+p3HexA)
		repoR := &hookJournalRepo{BatchFileOperationRepositoryInterface: base2, onFindOperationsWithLedger: func(c context.Context) ([]models.BatchFileOperation, error) {
			rows, err := base2.FindOperationsWithLedger(c)
			key := sweepBusyClaims.resolver.Key(destR)
			sweepBusyClaims.mu.Lock()
			if cl := sweepBusyClaims.byDest[key]; cl != nil {
				cl.revoke()
			}
			sweepBusyClaims.mu.Unlock()
			return rows, err
		}}
		require.ErrorIs(t, NewReplacementSweeper(afero.NewMemMapFs(), repoR).PruneOperationBackups(ctx, []models.BatchFileOperation{*opR}), fsutil.ErrReplacementBusy)

		repoB := newP3OpRepo()
		destBind := "/out/RVB/poster.jpg"
		opB := installedPruneCandidate(t, repoB, "j", "RVB", destBind, destBind+".dlbak."+p3HexA)
		acquired := make(chan struct{})
		acquireReplacementBusyExFn = func(afero.Fs, string) (func(), string, error) { close(acquired); return func() {}, "token", nil }
		t.Cleanup(func() { acquireReplacementBusyExFn = prev })
		lockRel := fsutil.SharedDestLocks().Acquire(destBind)
		bctx, bcancel := context.WithCancel(ctx)
		defer bcancel()
		errCh := make(chan error, 1)
		go func() {
			errCh <- NewReplacementSweeper(afero.NewMemMapFs(), repoB).PruneOperationBackups(bctx, []models.BatchFileOperation{*opB})
		}()
		<-acquired
		bcancel()
		require.Eventually(t, func() bool { return reclaimAbandonedSweepBusyMarker(destBind) }, time.Second, time.Millisecond)
		lockRel()
		require.ErrorContains(t, <-errCh, "revoked")
	})
}

func TestReplacementSweeper_PruneHelpersAndPendingBranches(t *testing.T) {
	ctx := context.Background()
	t.Run("lock cancellation and persist and retract branches", func(t *testing.T) {
		hold := fsutil.SharedJournalLocks().Acquire("0")
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		require.ErrorIs(t, NewReplacementSweeper(afero.NewMemMapFs(), newP3OpRepo()).retractConsumedEntries(cctx, map[uint]map[string]struct{}{0: {"/x": {}}}, map[uint]struct{}{0: {}}), context.Canceled)
		_, err := acquireJournalLockWithin(cctx, "0")
		require.ErrorIs(t, err, context.Canceled)
		hold()
		fsutil.SharedJournalLocks().Acquire("0")()

		repo := newP3OpRepo()
		sweeper := NewReplacementSweeper(afero.NewMemMapFs(), repo)
		bad := mustCreateOp(t, repo, &models.BatchFileOperation{GeneratedFiles: `{"replacements":broken`})
		entry := models.ReplacementEntry{Destination: "/out/p/d", Backup: "/out/p/b"}
		require.Error(t, sweeper.persistPruneQuarantine(bad.ID, entry, "/out/p/b.dlq.t"))
		good := journalRow(t, repo, "j", "PM", "/out/p/o", "/out/p/o.dlbak."+p3HexA, 1, models.RevertStatusApplied)
		require.NoError(t, sweeper.persistPruneQuarantine(good.ID, entry, "/out/p/b.dlq.t"))
		row, err := repo.FindByID(ctx, good.ID)
		require.NoError(t, err)
		require.Equal(t, good.GeneratedFiles, row.GeneratedFiles)

		opA := mustCreateOp(t, repo, &models.BatchFileOperation{BatchJobID: "a", GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: "/r/a", Backup: "/r/a.b", Installed: true}, {Destination: "/r/b", Backup: "/r/b.b", Installed: true}}})})
		opB := mustCreateOp(t, repo, &models.BatchFileOperation{BatchJobID: "b", GeneratedFiles: singleRepLedger(models.ReplacementEntry{Destination: "/r/c", Backup: "/r/c.b", Installed: true})})
		require.NoError(t, sweeper.retractConsumedEntries(nil, map[uint]map[string]struct{}{opA.ID: {"/u": {}}}, map[uint]struct{}{opA.ID: {}}))
		require.Error(t, sweeper.retractConsumedEntries(ctx, map[uint]map[string]struct{}{opA.ID: {"/r/a.b": {}}}, map[uint]struct{}{opA.ID: {}, opB.ID: {}, bad.ID: {}, 999: {}}))
		require.Equal(t, "/r/b.b", readReplacements(t, repo, opA.ID)[0].Backup)
		require.Empty(t, journalEntryDestination(&models.BatchFileOperation{GeneratedFiles: `{"replacements":broken`}, "/x"))
		require.Empty(t, journalEntryDestination(&models.BatchFileOperation{GeneratedFiles: singleRepLedger(models.ReplacementEntry{Backup: "/o"})}, "/m"))
	})
	t.Run("prune pending retry and sweep branches", func(t *testing.T) {
		base, repo := afero.NewMemMapFs(), newP3OpRepo()
		op, _ := seedPrunePending(t, base, repo, "j", "PA", "/out/PA/poster.jpg", true, false)
		healed, err := NewReplacementSweeper(base, repo).Sweep(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, healed)
		require.Empty(t, readReplacements(t, repo, op.ID))

		baseQ, repoQ := afero.NewMemMapFs(), newP3OpRepo()
		opQ, bQ := seedPrunePending(t, baseQ, repoQ, "j", "PQ", "/out/PQ/poster.jpg", true, false)
		quar := bQ + backupQuarantineSuffix + "0123456789abcdef0123456789abcdef"
		mustWriteFile(t, baseQ, quar, "old", 0o644)
		healed, err = NewReplacementSweeper(&w8RemoveFs{Fs: baseQ, victim: quar, err: errors.New("wedged"), fail: true}, repoQ).Sweep(ctx)
		require.NoError(t, err)
		require.Zero(t, healed)
		statOrMissing(t, baseQ, quar, true)
		require.Equal(t, bQ, readReplacements(t, repoQ, opQ.ID)[0].Backup)

		baseC, repoC := afero.NewMemMapFs(), newP3OpRepo()
		opC, bC := seedPrunePending(t, baseC, repoC, "j", "PC", "/out/PC/poster.jpg", true, true)
		require.False(t, NewReplacementSweeper(baseC, &w18TxFailRepo{p3OpRepo: repoC, fail: map[int]error{2: errors.New("c"), 3: errors.New("m")}}).retryPendingRemoval(ctx, opC.ID, bC, "/out/PC/poster.jpg", sweepSlash(bC)))
		require.Equal(t, models.RestorePendingKindPrune, readReplacements(t, repoC, opC.ID)[0].PendingKind())
		_, err = NewReverter(baseC, repoC).restoreReplacementJournal(ctx, opC)
		require.ErrorContains(t, err, "prune-pending")

		baseA, repoA := afero.NewMemMapFs(), newP3OpRepo()
		opA, bA := seedPrunePending(t, baseA, repoA, "j", "PAB", "/out/PAB/poster.jpg", true, false)
		require.False(t, NewReplacementSweeper(baseA, &w18TxFailRepo{p3OpRepo: repoA, fail: map[int]error{2: errors.New("c")}}).retryPendingRemoval(ctx, opA.ID, bA, "/out/PAB/poster.jpg", sweepSlash(bA)))
		require.False(t, NewReplacementSweeper(&hookFS{Fs: baseA, onStat: func(n string) (os.FileInfo, error) {
			if strings.ReplaceAll(n, "\\", "/") == bA {
				return nil, errors.New("denied")
			}
			return baseA.Stat(n)
		}}, repoA).retryPendingRemoval(ctx, opA.ID, bA, "/out/PAB/poster.jpg", sweepSlash(bA)))
		claim, _, reclaim := w52LiveClaim(t, filepath.ToSlash("/out/PAB/poster.jpg"))
		require.False(t, NewReplacementSweeper(&w52LstatStageFs{Fs: baseA, match: filepath.ToSlash(bA), stage: reclaim}, repoA).retryPendingRemovalClaimed(ctx, opA.ID, bA, "/out/PAB/poster.jpg", sweepSlash(bA), claim))

		baseD, repoD := afero.NewMemMapFs(), newP3OpRepo()
		opD, bD := seedPrunePending(t, baseD, repoD, "j", "PD", "/out/PD/poster.jpg", true, true)
		fsD := newCancelOnPruneQuarantineFS(baseD, func() {}, bD, []byte("foreign"), errors.New("wedge"), "", false)
		require.False(t, NewReplacementSweeper(fsD, repoD).retryPendingRemoval(ctx, opD.ID, bD, "/out/PD/poster.jpg", sweepSlash(bD)))
		require.Contains(t, readReplacements(t, repoD, opD.ID)[0].Backup, backupQuarantineSuffix)

		baseX, repoX := afero.NewMemMapFs(), newP3OpRepo()
		opX, _ := seedPrunePending(t, baseX, repoX, "j", "PX", "/out/PX/poster.jpg", true, false)
		cctx, cancel := context.WithCancel(ctx)
		fired := false
		fsX := &hookFS{Fs: baseX, onOpen: func(n string) (afero.File, error) {
			if !fired && filepath.Clean(n) == filepath.Clean("/out/PX") {
				fired = true
				cancel()
				return nil, errors.New("canceled")
			}
			return baseX.Open(n)
		}}
		healed, err = NewReplacementSweeper(fsX, repoX).Sweep(cctx)
		require.ErrorIs(t, err, context.Canceled)
		require.Zero(t, healed)
		require.Equal(t, models.RestorePendingKindPrune, readReplacements(t, repoX, opX.ID)[0].PendingKind())
	})
	t.Run("consume prune pending claim branches", func(t *testing.T) {
		base, idx := afero.NewMemMapFs(), &replacementLedgerIndex{journaled: map[string]*models.BatchFileOperation{}}
		entry := prunePendingLedgerEntry{dest: "/out/PCN/poster.jpg", backup: "/out/PCN/poster.jpg.dlbak." + p3HexA}
		prev := acquireReplacementBusyExFn
		t.Cleanup(func() { acquireReplacementBusyExFn = prev })
		for _, fn := range []func(afero.Fs, string) (func(), string, error){
			func(afero.Fs, string) (func(), string, error) { return nil, "", fsutil.ErrReplacementBusy },
			func(afero.Fs, string) (func(), string, error) { return nil, "", errors.New("busy") },
			func(afero.Fs, string) (func(), string, error) { return func() {}, "tok", nil },
		} {
			acquireReplacementBusyExFn = fn
			require.Zero(t, NewReplacementSweeper(base, newP3OpRepo()).consumePrunePending(ctx, idx, entry))
		}
		released := false
		acquireReplacementBusyExFn = func(afero.Fs, string) (func(), string, error) { return func() { released = true }, "", nil }
		require.Zero(t, NewReplacementSweeper(base, newP3OpRepo()).consumePrunePending(ctx, idx, entry))
		require.True(t, released)

		dest := "/out/PCR/poster.jpg"
		acquireReplacementBusyExFn = func(afero.Fs, string) (func(), string, error) { return func() {}, "token", nil }
		lockRel := fsutil.SharedDestLocks().Acquire(dest)
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		ch := make(chan int, 1)
		go func() {
			ch <- NewReplacementSweeper(base, newP3OpRepo()).consumePrunePending(cctx, idx, prunePendingLedgerEntry{rowID: 1, dest: dest, backup: dest + ".dlbak." + p3HexA, backupSlash: sweepSlash(dest + ".dlbak." + p3HexA)})
		}()
		cancel()
		require.Eventually(t, func() bool { return reclaimAbandonedSweepBusyMarker(dest) }, time.Second, time.Millisecond)
		lockRel()
		require.Zero(t, <-ch)
	})
}

func TestReplacementSweepPendingKindW19(t *testing.T) {
	ctx := context.Background()
	t.Run("collision persists kind and retry keeps occupant", func(t *testing.T) {
		base, baseRepo := afero.NewMemMapFs(), newP3OpRepo()
		dest, backup := "/out/W19K-D/poster.jpg", "/out/W19K-D/poster.jpg.dlbak."+p3HexA
		writeSweepFile(t, base, backup, "old", time.Hour)
		op := journalRow(t, baseRepo, "j", "W19K-D", dest, backup, 1, models.RevertStatusApplied)
		repo := &w18TxFailRepo{p3OpRepo: baseRepo, fail: map[int]error{3: errors.New("wedged")}}
		fs := &w15BackupRaceFs{Fs: base, target: backup, foreign: []byte("foreign-bytes")}
		healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
		require.NoError(t, err)
		require.Zero(t, healed)
		require.True(t, fs.fired)
		require.Equal(t, models.RestorePendingKindRearmRefused, readReplacements(t, baseRepo, op.ID)[0].RestorePendingKind)
		row, err := baseRepo.FindByID(ctx, op.ID)
		require.NoError(t, err)
		require.Contains(t, row.GeneratedFiles, `"restore_pending":true,"restore_pending_kind":"rearm_refused"`)
		repo.fail = nil
		healed, err = NewReplacementSweeper(fs, repo).Sweep(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, healed)
		require.Equal(t, "foreign-bytes", p3ReadFile(t, base, backup))
		require.Empty(t, readReplacements(t, baseRepo, op.ID))
	})
	for _, malformed := range []bool{false, true} {
		t.Run(map[bool]string{false: "keep-kinds", true: "triple-fail"}[malformed], func(t *testing.T) {
			base, baseRepo := afero.NewMemMapFs(), newP3OpRepo()
			dest, backup := "/out/W19K-R/poster.jpg", "/out/W19K-R/poster.jpg.dlbak."+p3HexA
			mustWriteFile(t, base, dest, "old", 0o644)
			mustWriteFile(t, base, backup, "foreign-bytes", 0o644)
			op := w19PendingSweepRow(t, baseRepo, "W19K-R", dest, backup, true, models.RestorePendingKindRearmRefused)
			var repo database.BatchFileOperationRepositoryInterface = &w18TxFailRepo{p3OpRepo: baseRepo, fail: map[int]error{2: errors.New("wedged")}}
			if malformed {
				repo = &w18MalformedCallRepo{p3OpRepo: baseRepo, brokeAt: 3, fail: map[int]error{2: errors.New("wedged")}}
			}
			logs := captureLogs(t)
			s := NewReplacementSweeper(base, repo)
			require.False(t, s.retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
			require.Equal(t, models.RestorePendingKindRearmRefused, readReplacements(t, baseRepo, op.ID)[0].PendingKind())
			k, ok := s.pendingRemovalKind(sweepSlash(backup))
			require.True(t, ok && k == models.RestorePendingKindRearmRefused)
			require.Equal(t, "foreign-bytes", p3ReadFile(t, base, backup))
			if malformed {
				require.Contains(t, logs.String(), "restore-pending persistence failed")
			} else {
				require.Contains(t, logs.String(), "rearm-refused pending consumption failed")
			}
		})
	}
	t.Run("dest absent and consumed and memory downgrade", func(t *testing.T) {
		base, repo := afero.NewMemMapFs(), newP3OpRepo()
		dest, backup := "/out/W19K-N/poster.jpg", "/out/W19K-N/poster.jpg.dlbak."+p3HexA
		writeSweepFile(t, base, backup, "foreign-bytes", time.Hour)
		op := w19PendingSweepRow(t, repo, "W19K-N", dest, backup, true, models.RestorePendingKindRearmRefused)
		logs := captureLogs(t)
		healed, err := NewReplacementSweeper(base, repo).Sweep(ctx)
		require.NoError(t, err)
		require.Zero(t, healed)
		require.Contains(t, logs.String(), "rearm-refused restore-pending")
		statOrMissing(t, base, dest, false)
		require.Equal(t, models.RestorePendingKindRearmRefused, readReplacements(t, repo, op.ID)[0].PendingKind())

		destG, backupG := "/out/W19K-G/poster.jpg", "/out/W19K-G/poster.jpg.dlbak."+p3HexA
		mustWriteFile(t, base, destG, "old", 0o644)
		mustWriteFile(t, base, backupG, "foreign-bytes", 0o644)
		opG := covCreateRootRow(t, repo, "/out/W19K-G")
		s := NewReplacementSweeper(base, repo)
		s.rememberPendingRemovalKind(sweepSlash(backupG), models.RestorePendingKindRearmRefused)
		require.True(t, s.retryPendingRemoval(ctx, opG.ID, backupG, destG, sweepSlash(backupG)))
		require.Equal(t, "foreign-bytes", p3ReadFile(t, base, backupG))
		require.False(t, s.hasPendingRemoval(sweepSlash(backupG)))

		s.rememberPendingRemovalKind("/m", models.RestorePendingKindRearmRefused)
		s.rememberPendingRemoval("/m")
		k, ok := s.pendingRemovalKind("/m")
		require.True(t, ok && k == models.RestorePendingKindRearmRefused)
		s.rememberPendingRemoval("/mc")
		s.forgetPendingRemoval("/mc")
		require.False(t, s.hasPendingRemoval("/mc"))
	})
}

func swapBusyAcquireProvenanceUnavailable(t *testing.T) {
	t.Helper()
	prev := acquireReplacementBusyExFn
	acquireReplacementBusyExFn = func(afero.Fs, string) (func(), string, error) { return func() {}, "", nil }
	t.Cleanup(func() { acquireReplacementBusyExFn = prev })
}

func TestSweepW56_ProvenanceUnavailable(t *testing.T) {
	t.Run("sweepOne", func(t *testing.T) {
		base, repo := afero.NewMemMapFs(), newP3OpRepo()
		op, dest, backup := seedCrashWindow(t, base, repo, "j", "PRV-001", "/w56-prov", p3HexA)
		swapBusyAcquireProvenanceUnavailable(t)
		s := NewReplacementSweeper(base, repo)
		idx, err := s.index(context.Background())
		require.NoError(t, err)
		info, err := base.Stat(backup)
		require.NoError(t, err)
		require.Zero(t, s.sweepOne(context.Background(), idx, "/w56-prov", info))
		statOrMissing(t, base, filepath.ToSlash(fsutil.ReplacementBusyPath(dest)), false)
		require.False(t, readReplacements(t, repo, op.ID)[0].RestorePending)
	})
	t.Run("rearm-refused pending", func(t *testing.T) {
		base, repo := afero.NewMemMapFs(), newP3OpRepo()
		op, dest, _ := seedW52Pending(t, base, repo, "j", "RGP-001", "/w56-regp", models.RestorePendingKindRearmRefused, true, true)
		swapBusyAcquireProvenanceUnavailable(t)
		s := NewReplacementSweeper(base, repo)
		idx, err := s.index(context.Background())
		require.NoError(t, err)
		require.Zero(t, s.consumeRearmRefusedPending(context.Background(), idx, idx.refusedPendings[0]))
		statOrMissing(t, base, filepath.ToSlash(fsutil.ReplacementBusyPath(dest)), false)
		require.Equal(t, models.RestorePendingKindRearmRefused, readReplacements(t, repo, op.ID)[0].PendingKind())
	})
}

func TestSweepW29AndW33_PendingGuards(t *testing.T) {
	ctx := context.Background()
	t.Run("w29 consumption failure keeps live", func(t *testing.T) {
		fs, baseRepo := afero.NewMemMapFs(), newP3OpRepo()
		dest := "/out/W29/poster.jpg"
		writeSweepFile(t, fs, dest, "restored", 0)
		op := w30RefusedRow(t, baseRepo, "W29", dest, p3HexA)
		logs := captureLogs(t)
		healed, err := NewReplacementSweeper(fs, newFailUpdateRepo(baseRepo, errors.New("wedged"), false)).Sweep(ctx)
		require.NoError(t, err)
		require.Zero(t, healed)
		require.Equal(t, models.RestorePendingKindRearmRefused, readReplacements(t, baseRepo, op.ID)[0].PendingKind())
		require.Contains(t, logs.String(), "kept")
		healed, err = NewReplacementSweeper(fs, baseRepo).Sweep(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, healed)
		require.Empty(t, readReplacements(t, baseRepo, op.ID))
	})
	t.Run("w33 stale pending consumed or unreadable", func(t *testing.T) {
		fs, repo := afero.NewMemMapFs(), newP3OpRepo()
		dest, backup := "/out/W33/poster.jpg", "/out/W33/poster.jpg.dlbak."+p3HexA
		writeSweepFile(t, fs, dest, "restored", 0)
		writeSweepFile(t, fs, backup, "planted-foreign", 0)
		op := w19PendingSweepRow(t, repo, "W33", dest, backup, true, "")
		require.NoError(t, repo.UpdateJournalInTx(ctx, op.ID, func(c *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
			return consumeSweepJournalEntry(c, sweepSlash(backup))
		}))
		logs := captureLogs(t)
		require.False(t, NewReplacementSweeper(fs, repo).restoreAndConsume(ctx, op, backup, dest, sweepSlash(backup), nil))
		require.Contains(t, logs.String(), "no journal entry proves ownership")
		stale := &models.BatchFileOperation{ID: 77, RevertStatus: models.RevertStatusApplied, GeneratedFiles: singleRepLedger(models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: 1, RestorePending: true})}
		logs2 := captureLogs(t)
		require.False(t, NewReplacementSweeper(fs, repo).restoreAndConsume(ctx, stale, backup, dest, sweepSlash(backup), nil))
		require.Contains(t, logs2.String(), "owner row unreadable before cleanup authorization")
	})
}

func newW36QuarMovePlantFS(base afero.Fs, plant *string, data []byte) *hookFS {
	armed := false
	return &hookFS{Fs: base, onRename: func(oldname, newname string) error {
		err := base.Rename(oldname, newname)
		if err == nil && !armed && strings.Contains(newname, backupQuarantineSuffix) && !strings.Contains(oldname, backupQuarantineSuffix) {
			armed = true
			return afero.WriteFile(base, *plant, data, 0o644)
		}
		return err
	}}
}

func newW36DestGatePlantFS(base afero.Fs, dest string, destErr error, plant string, data []byte) *hookLstaterFS {
	armed := false
	return &hookLstaterFS{
		hookFS: hookFS{Fs: base, onRename: func(oldname, newname string) error {
			err := base.Rename(oldname, newname)
			if err == nil && strings.Contains(newname, backupQuarantineSuffix) && !strings.Contains(oldname, backupQuarantineSuffix) {
				armed = true
				return afero.WriteFile(base, plant, data, 0o644)
			}
			return err
		}},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			if armed && name == dest {
				return nil, false, destErr
			}
			if ls, ok := base.(afero.Lstater); ok {
				info, _, err := ls.LstatIfPossible(name)
				return info, false, err
			}
			info, err := base.Stat(name)
			return info, false, err
		},
	}
}

func TestSweepW36_FailedMoveBackLegs(t *testing.T) {
	plantBytes := []byte("foreign claimant")
	t.Run("armed", func(t *testing.T) {
		for _, failPersist := range []bool{false, true} {
			base, baseRepo := afero.NewOsFs(), newP3OpRepo()
			var plant string
			plantFs := newW36QuarMovePlantFS(base, &plant, plantBytes)
			op, dest, backup := w25SweepCrashOpInDir(t, plantFs, baseRepo, t.TempDir(), "W36A", []byte("original bytes"), "stamped")
			plant = backup
			var repo database.BatchFileOperationRepositoryInterface = baseRepo
			if failPersist {
				repo = &w18TxFailRepo{p3OpRepo: baseRepo, fail: map[int]error{3: errors.New("wedged")}}
			}
			w32ScriptRestoredDestSeam(t, true, false)
			s := NewReplacementSweeper(plantFs, repo)
			healed, err := s.Sweep(context.Background())
			require.NoError(t, err)
			require.Zero(t, healed)
			require.Equal(t, string(plantBytes), p3ReadFile(t, base, backup))
			require.Len(t, w26DirQuarNames(t, base, filepath.Dir(backup)), 1)
			require.Equal(t, "original bytes", p3ReadFile(t, base, dest))
			if failPersist {
				require.False(t, readReplacements(t, baseRepo, op.ID)[0].RestorePending)
				k, ok := s.pendingRemovalKind(sweepSlash(backup))
				require.True(t, ok && k == models.RestorePendingKindRearmRefused)
			} else {
				require.Equal(t, models.RestorePendingKindRearmRefused, readReplacements(t, baseRepo, op.ID)[0].PendingKind())
			}
		}
	})
	t.Run("already-consumed", func(t *testing.T) {
		base, repo, ctx := afero.NewMemMapFs(), newP3OpRepo(), context.Background()
		backup := "/out/W36C/poster.jpg.dlbak." + p3HexA
		writeSweepFile(t, base, backup, "old", 1)
		row := covCreateRootRow(t, repo, "/out/W36C")
		info, err := base.Stat(backup)
		require.NoError(t, err)
		plant := backup
		w32ScriptRestoredDestSeam(t, true, false)
		require.Zero(t, NewReplacementSweeper(newW36QuarMovePlantFS(base, &plant, plantBytes), repo).sweepOne(ctx, &replacementLedgerIndex{journaled: map[string]*models.BatchFileOperation{sweepSlash(backup): row}}, "/out/W36C", info))
		require.Equal(t, string(plantBytes), p3ReadFile(t, base, backup))
		require.Len(t, w26DirQuarNames(t, base, "/out/W36C"), 1)
	})
	t.Run("pending", func(t *testing.T) {
		for _, mode := range []string{"legacy", "durable", "durable-persist-fail"} {
			base, baseRepo, ctx := afero.NewMemMapFs(), newP3OpRepo(), context.Background()
			dest, backup := "/out/W36-"+mode+"/dest.jpg", "/out/W36-"+mode+"/dest.jpg.dlbak."+p3HexA
			mustWriteFile(t, base, dest, "old", config.FilePerm)
			mustWriteFile(t, base, backup, "old", config.FilePerm)
			var op *models.BatchFileOperation
			var repo database.BatchFileOperationRepositoryInterface = baseRepo
			if mode == "legacy" {
				op = covCreateRootRow(t, baseRepo, "/out/W36-"+mode)
			} else {
				op = w19PendingSweepRow(t, baseRepo, "W36-"+mode, dest, backup, true, "")
				if mode == "durable-persist-fail" {
					repo = &w18TxFailRepo{p3OpRepo: baseRepo, fail: map[int]error{2: errors.New("wedged")}}
				}
			}
			s := NewReplacementSweeper(newW36DestGatePlantFS(base, dest, errors.New("wedged"), backup, plantBytes), repo)
			require.False(t, s.retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
			require.Equal(t, string(plantBytes), p3ReadFile(t, base, backup))
			require.Len(t, w26DirQuarNames(t, base, filepath.Dir(dest)), 1)
			if mode != "legacy" {
				want := models.RestorePendingKindRearmRefused
				if mode == "durable-persist-fail" {
					want = models.RestorePendingKindClean
				}
				require.Equal(t, want, readReplacements(t, baseRepo, op.ID)[0].PendingKind())
				k, ok := s.pendingRemovalKind(sweepSlash(backup))
				require.True(t, ok && k == models.RestorePendingKindRearmRefused)
			}
		}
	})
	t.Run("reverter armed persist fail", func(t *testing.T) {
		base, baseRepo := afero.NewOsFs(), newP3OpRepo()
		var plant string
		plantFs := newW36QuarMovePlantFS(base, &plant, plantBytes)
		op, dest, backup := w25ArmedOpInDir(t, plantFs, baseRepo, t.TempDir(), "W36P", []byte("new"), []byte("orig"), "stamped")
		plant = backup
		w32ScriptRestoredDestSeam(t, true, false)
		_, err := NewReverter(plantFs, &w18TxFailRepo{p3OpRepo: baseRepo, fail: map[int]error{1: errors.New("wedged")}}).restoreReplacementJournal(context.Background(), op)
		require.ErrorContains(t, err, "verified move-back failed")
		require.False(t, readReplacements(t, baseRepo, op.ID)[0].RestorePending)
		require.Equal(t, string(plantBytes), p3ReadFile(t, base, backup))
		require.Equal(t, "orig", p3ReadFile(t, base, dest))
	})
}

type w51ParkFs struct {
	afero.Fs
	destSlash        string
	n, count         int
	entered, release chan struct{}
	once             sync.Once
	mu               sync.Mutex
}

func (f *w51ParkFs) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if filepath.ToSlash(name) == filepath.ToSlash(f.destSlash) {
		f.mu.Lock()
		f.count++
		hit := f.count == f.n
		f.mu.Unlock()
		if hit {
			f.once.Do(func() { close(f.entered) })
			<-f.release
		}
	}
	return f.Fs.(afero.Lstater).LstatIfPossible(name)
}

type w51RevokeLog struct {
	mu     sync.Mutex
	phases []string
	epochs []uint64
}

func (l *w51RevokeLog) add(phase string, epoch uint64) {
	l.mu.Lock()
	l.phases, l.epochs = append(l.phases, phase), append(l.epochs, epoch)
	l.mu.Unlock()
}

func swapRevokeLog(t *testing.T) *w51RevokeLog {
	t.Helper()
	rec := &w51RevokeLog{}
	prev := sweepClaimRevokedLogFn
	sweepClaimRevokedLogFn = func(phase string, epoch uint64, _, _ string) { rec.add(phase, epoch) }
	t.Cleanup(func() { sweepClaimRevokedLogFn = prev })
	return rec
}

func w51ReclaimedClaim(t *testing.T, dest string) *sweepBusyMarkerClaim {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	claim, untrack := recordSweepBusyClaim(ctx, nil, dest, "", func() {})
	cancel()
	require.True(t, reclaimAbandonedSweepBusyMarker(dest))
	untrack()
	return claim
}

func TestSweepBusyClaimW51_RevocationOrdering(t *testing.T) {
	ledger, dest := newSweepBusyClaimLedger(), "/w51-unit/poster.jpg"
	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()
	rec1, untrack1 := ledger.record(ctxA, nil, dest, "", func() {})
	ctxB, cancelB := context.WithCancel(context.Background())
	var observed bool
	var rec2 *sweepBusyMarkerClaim
	rec2, untrack2 := ledger.record(ctxB, nil, dest, "", func() { observed = rec2.isRevoked() })
	require.Greater(t, rec2.epoch, rec1.epoch)
	require.False(t, ledger.reclaim(dest))
	cancelB()
	require.True(t, ledger.reclaim(dest) && rec2.isRevoked() && observed && !rec1.isRevoked())
	require.False(t, ledger.reclaim(dest))
	log := swapRevokeLog(t)
	require.True(t, rec2.abandonIfRevoked("s", "b", dest))
	require.Equal(t, []string{"s"}, log.phases)
	require.False(t, rec1.abandonIfRevoked("s", "b", dest))
	var nilClaim *sweepBusyMarkerClaim
	require.False(t, nilClaim.abandonIfRevoked("s", "b", dest))
	untrack1()
	untrack2()
}

func TestSweepW51_RevocationFlows(t *testing.T) {
	ctx := context.Background()
	t.Run("stranded publish and orphan publish", func(t *testing.T) {
		for _, orphan := range []bool{false, true} {
			base, repo := afero.NewMemMapFs(), newP3OpRepo()
			var op *models.BatchFileOperation
			var dest, backup, dir string
			if orphan {
				dir, dest, backup = "/w51-o", "/w51-o/poster.jpg", "/w51-o/poster.jpg.dlbak."+p3HexA
				writeSweepFile(t, base, backup, "orphan", time.Hour)
			} else {
				dir = "/w51-r"
				op, dest, backup = seedCrashWindow(t, base, repo, "j", "RSM-001", dir, p3HexA)
			}
			log := swapRevokeLog(t)
			fs := &w51ParkFs{Fs: base, destSlash: dest, n: 1, entered: make(chan struct{}), release: make(chan struct{})}
			s := NewReplacementSweeper(fs, repo)
			idx, err := s.index(ctx)
			require.NoError(t, err)
			info, err := base.Stat(backup)
			require.NoError(t, err)
			sctx, cancel := context.WithCancel(ctx)
			ch := make(chan int, 1)
			go func() { ch <- s.sweepOne(sctx, idx, dir, info) }()
			<-fs.entered
			cancel()
			require.True(t, reclaimAbandonedSweepBusyMarker(dest))
			close(fs.release)
			require.Zero(t, <-ch)
			statOrMissing(t, base, dest, false)
			if orphan {
				require.Equal(t, []string{"orphan destination publish"}, log.phases)
				idx2, _ := s.index(ctx)
				require.Equal(t, 1, s.sweepOne(ctx, idx2, dir, info))
			} else {
				require.Equal(t, []string{"destination publish"}, log.phases)
				restored, err := NewReverter(base, repo).restoreReplacementJournal(ctx, op)
				require.NoError(t, err)
				require.True(t, restored[dest])
				require.Empty(t, readReplacements(t, repo, op.ID))
			}
		}
	})
	t.Run("commit before reclaim flops", func(t *testing.T) {
		base, repo := afero.NewMemMapFs(), newP3OpRepo()
		d1, b1, d2, b2 := "/w51-f/a/poster.jpg", "/w51-f/a/poster.jpg.dlbak."+p3HexA, "/w51-f/b/poster.jpg", "/w51-f/b/poster.jpg.dlbak."+p3HexB
		writeSweepFile(t, base, b1, "old-one", time.Hour)
		writeSweepFile(t, base, d2, "new-two", time.Hour)
		writeSweepFile(t, base, b2, "old-two", time.Hour)
		op := mustCreateOp(t, repo, &models.BatchFileOperation{BatchJobID: "j", MovieID: "FLP", OperationType: models.OperationTypeUpdate, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: d1, Backup: b1, DestSeq: 1}, {Destination: d2, Backup: b2, DestSeq: 2}}})})
		fs := &w51ParkFs{Fs: base, destSlash: d1, n: 1, entered: make(chan struct{}), release: make(chan struct{})}
		s := NewReplacementSweeper(fs, repo)
		idx, _ := s.index(ctx)
		info, _ := base.Stat(b1)
		sctx, cancel := context.WithCancel(ctx)
		ch := make(chan int, 1)
		go func() { ch <- s.sweepOne(sctx, idx, "/w51-f/a", info) }()
		<-fs.entered
		cancel()
		close(fs.release)
		require.Equal(t, 1, <-ch)
		restored, err := NewReverter(base, repo).restoreReplacementJournal(ctx, op)
		require.NoError(t, err)
		require.True(t, !restored[d1] && restored[d2])
		require.Empty(t, readReplacements(t, repo, op.ID))
	})
	t.Run("removal unit and pending cleanup", func(t *testing.T) {
		base, repo := afero.NewMemMapFs(), newP3OpRepo()
		op, dest, backup := seedCrashWindow(t, base, repo, "j", "RMU", "/w51-rm", p3HexA)
		log := swapRevokeLog(t)
		s := NewReplacementSweeper(base, repo)
		idx, _ := s.index(ctx)
		info, _ := base.Stat(backup)
		entered, release, prev := make(chan struct{}), make(chan struct{}), restoredDestStillOurs
		var once sync.Once
		restoredDestStillOurs = func(f afero.Fs, d string, id restoredDestIdentity) bool {
			once.Do(func() { close(entered) })
			<-release
			return prev(f, d, id)
		}
		t.Cleanup(func() { restoredDestStillOurs = prev })
		sctx, cancel := context.WithCancel(ctx)
		ch := make(chan int, 1)
		go func() { ch <- s.sweepOne(sctx, idx, "/w51-rm", info) }()
		<-entered
		cancel()
		require.True(t, reclaimAbandonedSweepBusyMarker(dest))
		close(release)
		require.Zero(t, <-ch)
		require.Equal(t, []string{"backup removal and journal consumption"}, log.phases)
		require.False(t, readReplacements(t, repo, op.ID)[0].RestorePending)

		destP, backP := "/w51-p/poster.jpg", "/w51-p/poster.jpg.dlbak."+p3HexA
		writeSweepFile(t, base, destP, "new", time.Hour)
		writeSweepFile(t, base, backP, "old", time.Hour)
		rowP := mustCreateOp(t, repo, &models.BatchFileOperation{GeneratedFiles: "{}", RevertStatus: models.RevertStatusApplied})
		s.rememberPendingRemoval(sweepSlash(backP))
		require.False(t, s.retryPendingRemovalClaimed(ctx, rowP.ID, backP, destP, sweepSlash(backP), w51ReclaimedClaim(t, destP)))
		require.True(t, s.hasPendingRemoval(sweepSlash(backP)))
		opC, destC, backC := seedW52Pending(t, base, repo, "j", "PND2", "/w51-pc", models.RestorePendingKindClean, true, false)
		require.False(t, s.retryPendingRemovalClaimed(ctx, opC.ID, backC, destC, sweepSlash(backC), w51ReclaimedClaim(t, destC)))
		require.Equal(t, models.RestorePendingKindClean, readReplacements(t, repo, opC.ID)[0].PendingKind())
	})
}

type w52StageRepo struct {
	*p3OpRepo
	onCall func(int)
	fail   map[int]error
	mu     sync.Mutex
	calls  int
}

func (r *w52StageRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	r.mu.Lock()
	r.calls++
	n := r.calls
	r.mu.Unlock()
	if r.onCall != nil {
		r.onCall(n)
	}
	if err, ok := r.fail[n]; ok {
		return err
	}
	return r.p3OpRepo.UpdateJournalInTx(ctx, id, fn)
}

type w52LstatStageFs struct {
	afero.Fs
	match string
	stage func()
	once  sync.Once
}

func (f *w52LstatStageFs) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if filepath.ToSlash(name) == f.match {
		f.once.Do(f.stage)
	}
	return f.Fs.(afero.Lstater).LstatIfPossible(name)
}

func w52LiveClaim(t *testing.T, dest string) (*sweepBusyMarkerClaim, context.CancelFunc, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	claim, untrack := recordSweepBusyClaim(ctx, nil, dest, "", func() {})
	t.Cleanup(untrack)
	return claim, cancel, func() {
		cancel()
		require.True(t, reclaimAbandonedSweepBusyMarker(dest))
		require.True(t, claim.isRevoked())
	}
}

func w52Row(t *testing.T, repo *p3OpRepo, id uint) *models.BatchFileOperation {
	t.Helper()
	row, err := repo.FindByID(context.Background(), id)
	require.NoError(t, err)
	return row
}

func seedW52Pending(t *testing.T, base afero.Fs, inner *p3OpRepo, jobID, movieID, dir, kind string, writeDest, removeBackup bool) (*models.BatchFileOperation, string, string) {
	t.Helper()
	op, dest, backup := w46SeedCrashWindow(t, base, inner, jobID, movieID, dir, "poster.jpg", p3HexA)
	if writeDest {
		writeSweepFile(t, base, dest, "new", time.Hour)
	}
	if removeBackup {
		require.NoError(t, base.Remove(backup))
	}
	require.NoError(t, markReplacementEntryRestorePendingKind(context.Background(), inner, op.ID, sweepSlash(backup), kind))
	return op, dest, backup
}

func w52ForeignLstatFS(t *testing.T, base afero.Fs, reclaim func()) *hookLstaterFS {
	t.Helper()
	writeSweepFile(t, base, "/w52-foreign.bin", "a-much-longer-foreign-answer-object", time.Hour)
	fi, err := base.Stat("/w52-foreign.bin")
	require.NoError(t, err)
	armed, qn, lk := false, "", 0
	return &hookLstaterFS{
		hookFS: hookFS{Fs: base, onRename: func(o, n string) error {
			e := base.Rename(o, n)
			if e == nil && strings.Contains(n, backupQuarantineSuffix) && !strings.Contains(o, backupQuarantineSuffix) {
				armed, qn = true, n
			}
			return e
		}},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			if armed && name == qn {
				lk++
				if lk == 2 {
					reclaim()
					return fi, false, nil
				}
			}
			if ls, ok := base.(afero.Lstater); ok {
				return ls.LstatIfPossible(name)
			}
			info, e := base.Stat(name)
			return info, false, e
		},
	}
}

func TestSweepW52_DestLockWaitAndGates(t *testing.T) {
	ctx := context.Background()
	t.Run("lock wait registration", func(t *testing.T) {
		for _, pending := range []bool{false, true} {
			base, repo := afero.NewMemMapFs(), newP3OpRepo()
			var op *models.BatchFileOperation
			var dest, backup string
			s := NewReplacementSweeper(base, repo)
			var run func(context.Context, *replacementLedgerIndex) int
			if pending {
				op, dest, backup = seedW52Pending(t, base, repo, "j", "RGP", "/w52-rp", models.RestorePendingKindRearmRefused, true, true)
				idx, _ := s.index(ctx)
				e := idx.refusedPendings[0]
				run = func(c context.Context, i *replacementLedgerIndex) int { return s.consumeRearmRefusedPending(c, i, e) }
			} else {
				op, dest, backup = seedCrashWindow(t, base, repo, "j", "REG", "/w52-rg", p3HexA)
				info, _ := base.Stat(backup)
				run = func(c context.Context, i *replacementLedgerIndex) int { return s.sweepOne(c, i, "/w52-rg", info) }
			}
			idx, _ := s.index(ctx)
			hold := fsutil.SharedDestLocks().Acquire(dest)
			log := swapRevokeLog(t)
			sctx, cancel := context.WithCancel(ctx)
			ch := make(chan int, 1)
			go func() { ch <- run(sctx, idx) }()
			require.Eventually(t, func() bool {
				ok, e := afero.Exists(base, filepath.ToSlash(fsutil.ReplacementBusyPath(dest)))
				return e == nil && ok
			}, 5*time.Second, 5*time.Millisecond)
			cancel()
			require.Eventually(t, func() bool { return reclaimAbandonedSweepBusyMarker(dest) }, 5*time.Second, 5*time.Millisecond)
			hold()
			require.Zero(t, <-ch)
			require.Equal(t, []string{"destination lock acquisition"}, log.phases)
			liveIdx, _ := s.index(ctx)
			require.Equal(t, 1, run(ctx, liveIdx))
			require.Empty(t, readReplacements(t, repo, op.ID))
		}
	})
	for _, tc := range []struct {
		name, phase, kind string
		txFail            map[int]error
		txAt, seamAt      int
		pending, consumed bool
		foreign, plant    bool
		lstatMatch        string
	}{
		{name: "tx-fail-undo", phase: "journal-read failure compensation (restore undo)", txFail: map[int]error{2: errors.New("w")}, txAt: 2},
		{name: "consumed-quar", phase: "consumed-entry backup quarantine removal", txAt: 2, consumed: true},
		{name: "armed-quar", phase: "armed-entry backup quarantine removal", txAt: 2},
		{name: "div-persist", phase: "divergence recovery restore-pending persist", seamAt: 2, plant: true},
		{name: "rm-fail-persist", phase: "removal-failure pending persist", foreign: true},
		{name: "consume-restage", phase: "journal consumption", txFail: map[int]error{3: errors.New("w")}, seamAt: 2},
		{name: "consume-fail-restage", phase: "consumption failure compensation (re-arm)", txFail: map[int]error{3: errors.New("w"), 4: errors.New("w")}, txAt: 3},
		{name: "post-rearm-undo", phase: "consumption failure compensation (restore undo)", txFail: map[int]error{3: errors.New("w")}, seamAt: 3},
		{name: "refused-repersist", phase: "rearm-refused pending re-persist", pending: true, kind: models.RestorePendingKindRearmRefused, txFail: map[int]error{2: errors.New("w")}, txAt: 2},
		{name: "clean-quar", phase: "clean pending backup quarantine removal", pending: true, kind: models.RestorePendingKindClean, lstatMatch: "backup"},
		{name: "clean-consume", phase: "clean pending journal consumption", pending: true, kind: models.RestorePendingKindClean, lstatMatch: "dest"},
		{name: "clean-rearm", phase: "clean pending consumption compensation (re-arm)", pending: true, kind: models.RestorePendingKindClean, txFail: map[int]error{2: errors.New("w")}, txAt: 2},
		{name: "clean-div", phase: "clean pending divergence marker persist", pending: true, kind: models.RestorePendingKindClean, lstatMatch: "dest", plant: true},
		{name: "clean-rm-fail", phase: "clean pending removal-failure marker persist", pending: true, kind: models.RestorePendingKindClean, foreign: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, inner := afero.NewMemMapFs(), newP3OpRepo()
			dir := "/w52-" + tc.name
			var op *models.BatchFileOperation
			var dest, backup string
			if tc.pending {
				op, dest, backup = seedW52Pending(t, base, inner, "j", tc.name, dir, tc.kind, !tc.plant, tc.kind == models.RestorePendingKindRearmRefused)
			} else {
				op, dest, backup = seedCrashWindow(t, base, inner, "j", tc.name, dir, p3HexA)
			}
			if tc.consumed {
				require.NoError(t, inner.UpdateJournalInTx(ctx, op.ID, func(c *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
					return consumeSweepJournalEntry(c, sweepSlash(backup))
				}))
			}
			claim, _, reclaim := w52LiveClaim(t, filepath.ToSlash(dest))
			var repo database.BatchFileOperationRepositoryInterface = inner
			if tc.txFail != nil || tc.txAt > 0 {
				sr := &w52StageRepo{p3OpRepo: inner, fail: tc.txFail}
				if tc.txAt > 0 {
					sr.onCall = func(n int) {
						if n == tc.txAt {
							reclaim()
						}
					}
				}
				repo = sr
			}
			var fs afero.Fs = base
			if tc.foreign {
				fs = w52ForeignLstatFS(t, base, reclaim)
			} else if tc.lstatMatch != "" {
				match := dest
				if tc.lstatMatch == "backup" {
					match = backup
				}
				fs = &w52LstatStageFs{Fs: base, match: filepath.ToSlash(match), stage: func() {
					if tc.plant {
						require.NoError(t, afero.WriteFile(base, backup, []byte("foreign claimant"), 0o644))
					}
					reclaim()
				}}
			}
			if tc.seamAt > 0 {
				prev, calls := restoredDestStillOurs, 0
				restoredDestStillOurs = func(f afero.Fs, d string, id restoredDestIdentity) bool {
					calls++
					if calls == tc.seamAt {
						if tc.plant {
							require.NoError(t, afero.WriteFile(base, backup, []byte("foreign claimant"), 0o644))
						}
						reclaim()
						if tc.plant {
							return false
						}
						if tc.seamAt == 3 {
							return true
						}
					}
					return prev(f, d, id)
				}
				t.Cleanup(func() { restoredDestStillOurs = prev })
			}
			log := swapRevokeLog(t)
			s := NewReplacementSweeper(fs, repo)
			if tc.pending {
				require.False(t, s.retryPendingRemovalClaimed(ctx, op.ID, backup, dest, sweepSlash(backup), claim))
			} else {
				require.False(t, s.restoreAndConsume(ctx, w52Row(t, inner, op.ID), backup, dest, sweepSlash(backup), claim))
			}
			require.Equal(t, []string{tc.phase}, log.phases)
		})
	}
}

func TestSweepDirs_AndCancellationAndStartup(t *testing.T) {
	ctx := context.Background()
	t.Run("skips unreadable and dup dirs", func(t *testing.T) {
		fs, repo := afero.NewMemMapFs(), newP3OpRepo()
		op, dest, backup := seedCrashWindow(t, fs, repo, "j", "DUP", "/dup", p3HexA)
		require.NoError(t, fs.MkdirAll("/dup/subdir", 0o755))
		writeSweepFile(t, fs, "/dup/plain.txt", "keep", time.Hour)
		healed, err := NewReplacementSweeper(fs, repo).SweepDirs(ctx, []string{"/missing-dir", "/dup", "/dup/"})
		require.NoError(t, err)
		require.Equal(t, 1, healed)
		require.Equal(t, "original-DUP", p3ReadFile(t, fs, dest))
		statOrMissing(t, fs, backup, false)
		require.Empty(t, readReplacements(t, repo, op.ID))
		require.Equal(t, "keep", p3ReadFile(t, fs, "/dup/plain.txt"))
	})
	t.Run("pre-canceled returns before scan", func(t *testing.T) {
		fs, repo := afero.NewMemMapFs(), newP3OpRepo()
		_, _, backup := seedCrashWindow(t, fs, repo, "j", "PRE", "/pre", p3HexA)
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		healed, err := NewReplacementSweeper(fs, repo).Sweep(cctx)
		require.ErrorIs(t, err, context.Canceled)
		require.Zero(t, healed)
		statOrMissing(t, fs, backup, true)
	})
	for _, mode := range []string{"dirs", "full", "dests"} {
		t.Run("cancel-between-"+mode, func(t *testing.T) {
			base, repo := afero.NewMemMapFs(), newP3OpRepo()
			_, dA, _ := seedCrashWindow(t, base, repo, "j", "MA", "/ma-"+mode, p3HexA)
			_, dB, bB := seedCrashWindow(t, base, repo, "j", "MB", "/mb-"+mode, p3HexB)
			cctx, cancel := context.WithCancel(ctx)
			trig := map[string]bool{filepath.ToSlash(fsutil.ReplacementBusyPath(dA)): true}
			if mode == "full" {
				trig[filepath.ToSlash(fsutil.ReplacementBusyPath(dB))] = true
			}
			fs := &w46CancelOnFirstTouchFs{Fs: base, cancel: cancel, trigger: trig}
			s := NewReplacementSweeper(fs, repo)
			var healed int
			var err error
			switch mode {
			case "dirs":
				healed, err = s.SweepDirs(cctx, []string{"/ma-" + mode, "/mb-" + mode})
			case "full":
				healed, err = s.Sweep(cctx)
			default:
				healed, err = s.SweepDestinations(cctx, []string{dA, dB})
			}
			require.ErrorIs(t, err, context.Canceled)
			require.Equal(t, 1, healed)
			if mode != "full" {
				require.Equal(t, "original-MA", p3ReadFile(t, base, dA))
				statOrMissing(t, base, bB, true)
			}
		})
	}
	t.Run("SweepRootsOnStartupWithContext", func(t *testing.T) {
		fs, repo := afero.NewMemMapFs(), newP3OpRepo()
		op, dest, _ := seedCrashWindow(t, fs, repo, "j1", "SRS1", "/scoped", p3HexA)
		_, outDest, outBack := seedCrashWindow(t, fs, repo, "j2", "SRS2", "/unscoped", p3HexB)
		SweepRootsOnStartupWithContext(ctx, fs, repo, []string{"/scoped"})
		require.Equal(t, "original-SRS1", p3ReadFile(t, fs, dest))
		require.Empty(t, readReplacements(t, repo, op.ID))
		statOrMissing(t, fs, outDest, false)
		statOrMissing(t, fs, outBack, true)
		SweepRootsOnStartupWithContext(ctx, fs, repo, []string{"/nothing"})
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		SweepRootsOnStartupWithContext(cctx, fs, repo, []string{"/unscoped"})
		statOrMissing(t, fs, outBack, true)
	})
}

func TestOperationSweepRoots(t *testing.T) {
	ops := []models.BatchFileOperation{
		{BatchJobID: "j", MovieID: "F", OriginalPath: "/src/f.mkv", NewPath: "/dst/f/f.mkv", NFOPath: "/dst/f/f.nfo", OriginalDirPath: "/src/orig",
			GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
				Delete: []string{"/dst/f/p.jpg"}, MoveBack: []models.FileMove{{OriginalPath: "/src/s/f.srt", NewPath: "/dst/f/f.srt"}},
				Roots: []string{"/dst/f/n"}, Replacements: []models.ReplacementEntry{{Destination: "/dst/f/fn.jpg", Backup: "/dst/f/fn.jpg.dlbak." + p3HexA, DestSeq: 1}},
			})},
		{BatchJobID: "j", MovieID: "O", OriginalPath: "/src/f.mkv", NewPath: "/dst/f/x.mkv", NFOPath: "   ", GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/dst/o"}})},
		{BatchJobID: "j", MovieID: "B", OriginalPath: "/src/b.mkv", NewPath: "/dst/b/b.mkv", GeneratedFiles: `{"replacements":broken`},
	}
	want := []string{filepath.Dir("/dst/b/b.mkv"), filepath.Dir("/dst/f/f.mkv"), "/dst/f/n", "/dst/o", filepath.Dir("/src/f.mkv"), "/src/orig", filepath.Dir("/src/s/f.srt")}
	sort.Strings(want)
	require.Equal(t, want, OperationSweepRoots(ops))
	require.Nil(t, OperationSweepRoots(nil))
}

func TestQuarantineReplacementBackup_W63(t *testing.T) {
	t.Run("sha256 mismatch", func(t *testing.T) {
		base, backup := afero.NewMemMapFs(), "/w63f/poster.jpg.dlbak."+p3HexA
		orig, forged := []byte("AAAAAAAAAAAAAAAA"), []byte("BBBBBBBBBBBBBBBB")
		mustWriteFile(t, base, backup, string(orig), 0o644)
		info, err := lstatRestoreSource(base, backup)
		require.NoError(t, err)
		entry := &models.ReplacementEntry{Backup: backup, BackupSize: info.Size(), BackupModUnix: info.ModTime().Unix(), BackupSHA256: sha256HexOf(orig)}
		require.NoError(t, afero.WriteFile(base, backup, forged, 0o644))
		require.NoError(t, base.Chtimes(backup, info.ModTime(), info.ModTime()))
		hold, err := quarantineReplacementBackupForRemoval(base, backup, "w63", entry, nil)
		require.Nil(t, hold)
		var refused *BackupRemovalRefusedError
		require.ErrorAs(t, err, &refused)
		require.Contains(t, refused.Reason, "sha256 mismatch")
		require.Equal(t, "BBBBBBBBBBBBBBBB", p3ReadFile(t, base, backup))
		require.Empty(t, w26DirQuarNames(t, base, "/w63f"))
	})
	t.Run("sha256 read fail", func(t *testing.T) {
		base, backup := afero.NewMemMapFs(), "/w63r/poster.jpg.dlbak."+p3HexA
		body := []byte("the original set-aside")
		mustWriteFile(t, base, backup, string(body), 0o644)
		info, err := lstatRestoreSource(base, backup)
		require.NoError(t, err)
		entry := &models.ReplacementEntry{Backup: backup, BackupSize: info.Size(), BackupModUnix: info.ModTime().Unix(), BackupSHA256: sha256HexOf(body)}
		prev := restoreOpenReplacementSource
		restoreOpenReplacementSource = func(fsys afero.Fs, name string) (afero.File, error) {
			in, e := fsys.Open(name)
			if e != nil {
				return nil, e
			}
			return &hookFile{File: in, onRead: func([]byte) (int, error) { return 0, errors.New("w63 read wedge") }}, nil
		}
		t.Cleanup(func() { restoreOpenReplacementSource = prev })
		hold, err := quarantineReplacementBackupForRemoval(base, backup, "w63", entry, nil)
		require.Nil(t, hold)
		require.ErrorContains(t, err, "hash backup")
		require.Equal(t, string(body), p3ReadFile(t, base, backup))
	})
}

func TestSweepBusyClaimW57W58W64(t *testing.T) {
	t.Run("w57 wedge retains holds", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, fs.MkdirAll("/w57", 0o755))
		dest := "/w57/poster.jpg"
		rel, tok, err := fsutil.AcquireReplacementBusyEx(fs, dest)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		claim, untrack := recordSweepBusyClaim(ctx, fs, dest, tok, rel)
		defer untrack()
		require.True(t, claim.bindDestLock(fsutil.SharedDestLocks().Acquire(dest)))
		require.False(t, claim.abandonIfRevoked("destination publish", "b", dest))
		cancel()
		require.True(t, reclaimAbandonedSweepBusyMarker(dest) && claim.isRevoked() && sweepClaimIsWedged(dest))
		require.True(t, fsutil.ReplacementBusyMarkerIsOurs(fs, dest, tok))
		require.False(t, reclaimAbandonedSweepBusyMarker(dest))
		claim.releaseAdmit()
		require.True(t, claim.abandonIfRevoked("backup removal", "b", dest))
		claim.releaseDestLock()
		rel()
		untrack()
		require.False(t, sweepClaimIsWedged(dest))
	})
	t.Run("w58 finish before reinsert", func(t *testing.T) {
		prev := sweepReclaimReleasePoll
		sweepReclaimReleasePoll = 100 * time.Millisecond
		t.Cleanup(func() { sweepReclaimReleasePoll = prev })
		fs := afero.NewMemMapFs()
		require.NoError(t, fs.MkdirAll("/w58", 0o755))
		dest := "/w58/poster.jpg"
		rel, tok, err := fsutil.AcquireReplacementBusyEx(fs, dest)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		claim, untrack := recordSweepBusyClaim(ctx, fs, dest, tok, rel)
		defer untrack()
		require.True(t, claim.bindDestLock(fsutil.SharedDestLocks().Acquire(dest)))
		require.False(t, claim.abandonIfRevoked("destination publish", "b", dest))
		cancel()
		done := make(chan struct{})
		go func() { defer close(done); reclaimAbandonedSweepBusyMarker(dest) }()
		require.Eventually(t, func() bool { return claim.wedged.Load() }, 500*time.Millisecond, time.Millisecond)
		claim.releaseAdmit()
		require.True(t, claim.abandonIfRevoked("backup removal", "b", dest))
		claim.releaseDestLock()
		rel()
		untrack()
		<-done
		require.False(t, sweepClaimIsWedged(dest))
	})
	t.Run("w64 final decision", func(t *testing.T) {
		pa, pr := sweepReclaimAdmitGrace, sweepReclaimReleaseGrace
		sweepReclaimAdmitGrace, sweepReclaimReleaseGrace = 300*time.Millisecond, 10*time.Millisecond
		t.Cleanup(func() { sweepReclaimAdmitGrace, sweepReclaimReleaseGrace = pa, pr })
		base, repo := afero.NewMemMapFs(), newP3OpRepo()
		op, dest, _ := seedCrashWindow(t, base, repo, "j", "W64", "/w64", p3HexA)
		rel, tok, err := fsutil.AcquireReplacementBusyEx(base, dest)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		claim, untrack := recordSweepBusyClaim(ctx, base, dest, tok, rel)
		require.True(t, claim.bindDestLock(fsutil.SharedDestLocks().Acquire(dest)))
		require.False(t, claim.abandonIfRevoked("destination publish", dest+".dlbak."+p3HexA, dest))
		cancel()
		done := make(chan error, 1)
		go func() {
			r, e := NewReverter(base, repo).restoreReplacementJournal(context.Background(), op)
			if e != nil {
				require.False(t, r[dest])
			}
			done <- e
		}()
		select {
		case e := <-done:
			require.ErrorIs(t, e, fsutil.ErrReplacementBusy)
			require.ErrorContains(t, e, "wedged by an in-flight sweep mutation")
		case <-time.After(5 * time.Second):
			t.Fatal("reverter wedged")
		}
		require.True(t, claim.isRevoked() && fsutil.ReplacementBusyMarkerIsOurs(base, dest, tok))
		claim.releaseAdmit()
		require.True(t, claim.abandonIfRevoked("backup removal", dest+".dlbak."+p3HexA, dest))
		claim.releaseDestLock()
		rel()
		untrack()
		restored, err := NewReverter(base, repo).restoreReplacementJournal(context.Background(), op)
		require.NoError(t, err)
		require.True(t, restored[dest])
		require.Empty(t, readReplacements(t, repo, op.ID))
	})
}
