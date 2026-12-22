package history

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func w46SeedCrashWindow(t *testing.T, fs afero.Fs, repo *p3OpRepo, jobID, movieID, dir, fileName, hexTag string) (*models.BatchFileOperation, string, string) {
	t.Helper()
	dest := filepath.ToSlash(filepath.Join(dir, fileName))
	backup := dest + ".dlbak." + hexTag
	require.NoError(t, fs.MkdirAll(filepath.FromSlash(dir), 0o755))
	writeSweepFile(t, fs, backup, "original-"+movieID, time.Hour)
	op := journalRow(t, repo, jobID, movieID, dest, backup, 1, models.RevertStatusApplied)
	return op, filepath.FromSlash(dest), filepath.FromSlash(backup)
}

func newW46WedgedReadDirFS(base afero.Fs, dir string, entered, release chan struct{}) *hookFS {
	var once sync.Once
	return &hookFS{
		Fs: base,
		onOpen: func(name string) (afero.File, error) {
			if filepath.ToSlash(name) == dir {
				once.Do(func() { close(entered) })
				<-release
			}
			return base.Open(name)
		},
	}
}

type w46CancelOnFirstTouchFs struct {
	afero.Fs
	trigger map[string]bool
	cancel  context.CancelFunc
	mu      sync.Mutex
	fired   bool
}

func (f *w46CancelOnFirstTouchFs) fireOn(name string) {
	slash := filepath.ToSlash(name)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.fired && f.trigger[slash] {
		f.fired = true
		f.cancel()
	}
}

func (f *w46CancelOnFirstTouchFs) Open(name string) (afero.File, error) {
	f.fireOn(name)
	return f.Fs.Open(name)
}

func (f *w46CancelOnFirstTouchFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	f.fireOn(name)
	return f.Fs.OpenFile(name, flag, perm)
}

func w46RequireAbandonedNoOp(t *testing.T, fs afero.Fs, repo *p3OpRepo, op *models.BatchFileOperation, dest, backup, backupContent string) {
	t.Helper()
	busyExists, err := afero.Exists(fs, filepath.ToSlash(fsutil.ReplacementBusyPath(dest)))
	require.NoError(t, err)
	require.False(t, busyExists, "an abandoned sweep never claims the destination's busy marker")
	destExists, err := afero.Exists(fs, dest)
	require.NoError(t, err)
	require.False(t, destExists, "an abandoned sweep never publishes a restore")
	backupExists, err := afero.Exists(fs, backup)
	require.NoError(t, err)
	require.True(t, backupExists, "an abandoned sweep never consumes the backup")
	require.Equal(t, backupContent, string(mustRead2(t, fs, backup)), "the backup bytes survive untouched")
	require.Len(t, requireLedgerReplacements(t, repo, op.ID), 1, "the journal entry stays armed — an abandoned sweep runs no journal op")
}

func TestSweepW46_StalledReadDirPastDeadlineProcessesNothing(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dest, backup := seedCrashWindow(t, base, repo, "job-w46-stall", "STL-001", "/w46-stall", p3HexA)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	entered, release := make(chan struct{}), make(chan struct{})
	fs := newW46WedgedReadDirFS(base, "/w46-stall", entered, release)
	go func() {
		<-entered
		cancel()
		close(release)
	}()

	healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.ErrorIs(t, err, context.Canceled, "the post-ReadDir recheck records the deadline")
	require.Equal(t, 0, healed, "entries a stalled ReadDir surfaces past the deadline arbitrate nothing")

	w46RequireAbandonedNoOp(t, base, repo, op, dest, backup, "original-STL-001")
}

func TestSweepDirsW46_StalledReadDirPastDeadlineProcessesNothing(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dest, backup := seedCrashWindow(t, base, repo, "job-w46-sdir", "SDR-001", "/w46-stalld", p3HexA)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	entered, release := make(chan struct{}), make(chan struct{})
	fs := newW46WedgedReadDirFS(base, "/w46-stalld", entered, release)
	go func() {
		<-entered
		cancel()
		close(release)
	}()

	healed, err := NewReplacementSweeper(fs, repo).SweepDirs(ctx, []string{"/w46-stalld"})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 0, healed)

	w46RequireAbandonedNoOp(t, base, repo, op, dest, backup, "original-SDR-001")
}

func TestSweepDestinationsW46_StalledReadDirPastDeadlineProcessesNothing(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dest, backup := seedCrashWindow(t, base, repo, "job-w46-sdest", "SDT-001", "/w46-stallg", p3HexA)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	entered, release := make(chan struct{}), make(chan struct{})
	fs := newW46WedgedReadDirFS(base, "/w46-stallg", entered, release)
	go func() {
		<-entered
		cancel()
		close(release)
	}()

	healed, err := NewReplacementSweeper(fs, repo).SweepDestinations(ctx, []string{dest})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 0, healed)

	w46RequireAbandonedNoOp(t, base, repo, op, dest, backup, "original-SDT-001")
}

func TestSweepOneW46_CanceledAtEntryClaimsNothing(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dest, backup := seedCrashWindow(t, fs, repo, "job-w46-direct", "DIR-001", "/w46-direct", p3HexA)

	sweeper := NewReplacementSweeper(fs, repo)
	idx, err := sweeper.index(context.Background())
	require.NoError(t, err)
	info, err := fs.Stat(backup)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := sweeper.sweepOne(ctx, idx, "/w46-direct", info)
	require.Equal(t, 0, got, "a post-deadline entry gate refuses all arbitration")

	w46RequireAbandonedNoOp(t, fs, repo, op, dest, backup, "original-DIR-001")
}

func TestSweepBusyClaimW56_AdmitGateIdleReclaimIsUnchanged(t *testing.T) {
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
		require.True(t, claim.bindDestLock(func() {
			destRelease()
			close(destReleased)
		}), "the sweep's pending dest-lock cell takes the release")
		defer claim.releaseDestLock()
		cancel()
		start := time.Now()
		require.True(t, reclaimAbandonedSweepBusyMarker(dest), "an idle claim reclaims immediately")
		require.Less(t, time.Since(start), sweepReclaimAdmitGrace,
			"no admitted stage → no admit-gate wait (same as before wave-56)")
		require.True(t, claim.released.Load(), "both holds must be released before reclaim returns")
		require.False(t, claim.wedged.Load(), "an idle claim must never be classified as wedged")
		select {
		case <-destReleased:
		default:
			t.Fatal("idle reclaim must release the destination lock before returning")
		}
		markerPath := filepath.ToSlash(fsutil.ReplacementBusyPath(dest))
		exists, _ := afero.Exists(fs, markerPath)
		require.False(t, exists, "the marker was taken aside at once — the idle reclaim is unchanged")
	})
}

func TestSweepBusyClaimW56_AdmitGateTryLockContentionAbandons(t *testing.T) {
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

	require.True(t, claim.abandonIfRevoked("destination publish", "backup", dest),
		"a stage resuming against a gate held by reclaim abandons without mutating")
	require.False(t, claim.admitHeld,
		"the contention arm never sets admitHeld — no gate is held for the caller to release")
	require.False(t, claim.isRevoked(),
		"the contention arm is ownership-of-gate, not the revocation flag — the claim is otherwise live")
	require.Equal(t, []string{"destination publish"}, log.phases)
	require.Equal(t, []uint64{claim.epoch}, log.epochs)

	require.True(t, fsutil.ReplacementBusyMarkerIsOurs(fs, dest, busyToken),
		"the marker is untouched — the stage abandoned before any attested mutation")
}

func w30RefusedRow(t *testing.T, repo *p3OpRepo, movieID, dest, hexTail string) {
	t.Helper()
	backup := dest + ".dlbak." + hexTail
	op := &models.BatchFileOperation{
		BatchJobID: "job-w30", MovieID: movieID, OriginalPath: "/src/" + movieID + ".mkv",
		OperationType: models.OperationTypeUpdate,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{
			Destination: dest, Backup: backup, DestSeq: 1,
			RestorePending: true, RestorePendingKind: models.RestorePendingKindRearmRefused,
		}}}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(context.Background(), op))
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

func TestSweepW30_RearmRefusedBusyOwnedNameKept(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()
	dest := "/out/W30-BUSY/poster.jpg"
	require.NoError(t, fs.MkdirAll("/out/W30-BUSY", 0o755))
	writeSweepFile(t, fs, dest, "restored", 0)
	w30RefusedRow(t, repo, "W30-BUSY", dest, p3HexA)

	release, err := fsutil.AcquireReplacementBusy(fs, dest)
	require.NoError(t, err)
	t.Cleanup(release)

	healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Zero(t, healed, "the busy owner wins arbitration — nothing consumed")
	require.Equal(t, 1, w30PendingCount(t, repo), "the entry stays live")
}

func TestSweepW30_RearmRefusedBusyArbitrationFailureKept(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()
	dest := "/out/W30-BUSYDENY/poster.jpg"
	require.NoError(t, base.MkdirAll("/out/W30-BUSYDENY", 0o755))
	writeSweepFile(t, base, dest, "restored", 0)
	w30RefusedRow(t, repo, "W30-BUSYDENY", dest, p3HexB)

	denyPath := fsutil.ReplacementBusyPath(dest)
	denied := &hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
		if name == denyPath {
			return nil, os.ErrPermission
		}
		return base.OpenFile(name, flag, perm)
	}}
	healed, err := NewReplacementSweeper(denied, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Zero(t, healed)
	require.Equal(t, 1, w30PendingCount(t, repo))
}

func TestSweepW30_RearmRefusedBackupStateIndeterminateKept(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()
	dest := "/out/W30-BAKIND/poster.jpg"
	require.NoError(t, base.MkdirAll("/out/W30-BAKIND", 0o755))
	writeSweepFile(t, base, dest, "restored", 0)
	w30RefusedRow(t, repo, "W30-BAKIND", dest, p3HexA)

	denyPath := dest + ".dlbak." + p3HexA
	denied := &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			onStat: func(name string) (os.FileInfo, error) {
				if name == denyPath {
					return nil, os.ErrPermission
				}
				return base.Stat(name)
			},
		},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			if name == denyPath {
				return nil, false, os.ErrPermission
			}
			if ls, ok := base.(afero.Lstater); ok {
				return ls.LstatIfPossible(name)
			}
			info, err := base.Stat(name)
			return info, false, err
		},
	}
	healed, err := NewReplacementSweeper(denied, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Zero(t, healed, "an indeterminate backup name keeps the entry live")
	require.Equal(t, 1, w30PendingCount(t, repo))
}

func TestSweepW30_RearmRefusedCancellationWinsMidLoop(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	destA := "/out/W30-CXA/poster.jpg"
	destB := "/out/W30-CXB/poster.jpg"
	require.NoError(t, fs.MkdirAll("/out/W30-CXA", 0o755))
	require.NoError(t, fs.MkdirAll("/out/W30-CXB", 0o755))
	writeSweepFile(t, fs, destA, "restored-a", 0)
	writeSweepFile(t, fs, destB, "restored-b", 0)
	w30RefusedRow(t, repo, "W30-CXA", destA, p3HexA)
	w30RefusedRow(t, repo, "W30-CXB", destB, p3HexB)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var once sync.Once
	wrapped := &hookJournalRepo{
		BatchFileOperationRepositoryInterface: repo,
		onUpdateJournalInTx: func(ctx context.Context, recordID uint, fn database.JournalUpdateFn) error {
			err := repo.UpdateJournalInTx(ctx, recordID, fn)
			once.Do(cancel)
			return err
		},
	}

	healed, err := NewReplacementSweeper(fs, wrapped).Sweep(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, healed, "one entry consumed before cancellation hit the loop head")
	require.Equal(t, 1, w30PendingCount(t, repo), "the second entry stays live for the next sweep")
}

func TestRestoreReplacementJournalW50_ReclaimsAbandonedSweepDestLock(t *testing.T) {
	fixture := newP3Fixture()
	op, dest := fixture.addAppliedOp(t, "job-w50", "W50-LOCK", false, "new", p3Replacement{seq: 1, backupBytes: "old"})

	sweepRelease, sweepToken, err := fsutil.AcquireReplacementBusyEx(fixture.fs, dest)
	require.NoError(t, err)
	sweepCtx, sweepCancel := context.WithCancel(context.Background())
	claim, untrack := recordSweepBusyClaim(sweepCtx, fixture.fs, dest, sweepToken, sweepRelease)
	require.True(t, claim.bindDestLock(fsutil.SharedDestLocks().Acquire(dest)),
		"the sweep's pending dest-lock cell takes the release the instant the wait completes (wave-52)")

	sweepCancel()

	type outcome struct {
		restored map[string]bool
		err      error
	}
	resultCh := make(chan outcome, 1)
	go func() {
		restored, rerr := NewReverter(fixture.fs, fixture.repo).restoreReplacementJournal(context.Background(), op)
		resultCh <- outcome{restored, rerr}
	}()
	select {
	case res := <-resultCh:
		require.NoError(t, res.err, "the abandoned sweep's lock+marker no longer block the revert")
		require.True(t, res.restored[dest])
	case <-time.After(5 * time.Second):
		t.Fatal("the revert hung behind the abandoned sweep's dest lock — the reclaim must run before the blocking acquisition")
	}
	require.Equal(t, "old", p3ReadFile(t, fixture.fs, dest), "the restore completed after the reclaim")
	_, err = fixture.fs.Stat(dest + ".dlbak.a")
	require.ErrorIs(t, err, os.ErrNotExist, "the restore consumed the backup")
	_, err = fixture.fs.Stat(fsutil.ReplacementBusyPath(dest))
	require.ErrorIs(t, err, os.ErrNotExist, "the reverter released its own marker")
	require.Empty(t, requireLedgerReplacements(t, fixture.repo, op.ID), "the journal entry is consumed")

	claim.releaseDestLock()
	sweepRelease()
	untrack()
	require.False(t, reclaimAbandonedSweepBusyMarker(dest))
	_, err = fixture.fs.Stat(fsutil.ReplacementBusyPath(dest))
	require.ErrorIs(t, err, os.ErrNotExist)

	freeRelease := fsutil.SharedDestLocks().Acquire(dest)
	freeRelease()
}

func TestRestoreReplacementJournalW50_LiveSweepClaimKeepsTheBlockingPosture(t *testing.T) {
	fixture := newP3Fixture()
	op, dest := fixture.addAppliedOp(t, "job-w50-live", "W50-LIVE", false, "new", p3Replacement{seq: 1, backupBytes: "old"})

	sweepRelease, sweepToken, err := fsutil.AcquireReplacementBusyEx(fixture.fs, dest)
	require.NoError(t, err)
	sweepCtx, sweepCancel := context.WithCancel(context.Background())
	t.Cleanup(sweepCancel)
	claim, untrack := recordSweepBusyClaim(sweepCtx, fixture.fs, dest, sweepToken, sweepRelease)
	require.True(t, claim.bindDestLock(fsutil.SharedDestLocks().Acquire(dest)))

	blocked := make(chan error, 1)
	go func() {
		_, rerr := NewReverter(fixture.fs, fixture.repo).restoreReplacementJournal(context.Background(), op)
		blocked <- rerr
	}()
	select {
	case rerr := <-blocked:
		t.Fatalf("a live sweep's claim must keep the revert waiting, got %v", rerr)
	case <-time.After(200 * time.Millisecond):
	}

	untrack()
	sweepRelease()
	claim.releaseDestLock()

	select {
	case rerr := <-blocked:
		require.NoError(t, rerr, "once the live sweep finishes, the revert completes without any reclaim")
	case <-time.After(5 * time.Second):
		t.Fatal("the revert must complete once the live sweep releases")
	}
	require.Equal(t, "old", p3ReadFile(t, fixture.fs, dest))
	require.Empty(t, requireLedgerReplacements(t, fixture.repo, op.ID))
	require.False(t, reclaimAbandonedSweepBusyMarker(dest))
}

func TestRestoreReplacementJournalW50_LateRecordedClaimReclaimedByBusyLeg(t *testing.T) {
	fixture := newP3Fixture()
	op, dest := fixture.addAppliedOp(t, "job-w50-retry", "W50-RETRY", false, "new", p3Replacement{seq: 1, backupBytes: "old"})

	sweepRelease, sweepToken, err := fsutil.AcquireReplacementBusyEx(fixture.fs, dest)
	require.NoError(t, err)
	sweepCtx, sweepCancel := context.WithCancel(context.Background())
	sweepCancel()

	prevHook := preDestLockConsultHook
	t.Cleanup(func() { preDestLockConsultHook = prevHook })
	hooked := false
	var untrack func()
	preDestLockConsultHook = func(d string) {
		if d != dest || hooked {
			return
		}
		hooked = true
		_, untrack = recordSweepBusyClaim(sweepCtx, fixture.fs, dest, sweepToken, sweepRelease)
	}

	restored, err := NewReverter(fixture.fs, fixture.repo).restoreReplacementJournal(context.Background(), op)
	require.NoError(t, err, "the busy-leg consult reclaims the claim recorded after the pre-acquisition consult")
	require.True(t, hooked, "the staged window fired")
	require.True(t, restored[dest])
	require.Equal(t, "old", p3ReadFile(t, fixture.fs, dest))
	require.Empty(t, requireLedgerReplacements(t, fixture.repo, op.ID), "the journal entry is consumed")
	_, err = fixture.fs.Stat(fsutil.ReplacementBusyPath(dest))
	require.ErrorIs(t, err, os.ErrNotExist, "the reverter released its own marker")

	sweepRelease()
	untrack()
	require.False(t, reclaimAbandonedSweepBusyMarker(dest))
}

func TestSweepBusyClaimW50_RecordBindsBothArbitrationHolds(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/w50-unit", 0o755))
	dest := "/w50-unit/poster.jpg"

	sweepRelease, sweepToken, err := fsutil.AcquireReplacementBusyEx(fs, dest)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	claim, untrack := recordSweepBusyClaim(ctx, fs, dest, sweepToken, sweepRelease)
	require.True(t, claim.bindDestLock(fsutil.SharedDestLocks().Acquire(dest)))

	require.False(t, reclaimAbandonedSweepBusyMarker(dest), "a live claim is never reclaimed")

	cancel()
	require.True(t, reclaimAbandonedSweepBusyMarker(dest),
		"the abandoned claim is reclaimed through its bound releases")
	busyGone, err := afero.Exists(fs, fsutil.ReplacementBusyPath(dest))
	require.NoError(t, err)
	require.False(t, busyGone, "the reclaim freed the marker name")

	freed := make(chan func(), 1)
	go func() { freed <- fsutil.SharedDestLocks().Acquire(dest) }()
	select {
	case rel := <-freed:
		rel()
	case <-time.After(5 * time.Second):
		t.Fatal("the abandoned claim's dest lock was NOT released by the reclaim")
	}

	claim.releaseDestLock()
	sweepRelease()
	untrack()
	require.False(t, reclaimAbandonedSweepBusyMarker(dest))

	markerOnly, markerToken, err := fsutil.AcquireReplacementBusyEx(fs, dest)
	require.NoError(t, err)
	ctx2, cancel2 := context.WithCancel(context.Background())
	_, untrack2 := recordSweepBusyClaim(ctx2, fs, dest, markerToken, markerOnly)
	cancel2()
	require.True(t, reclaimAbandonedSweepBusyMarker(dest))
	untrack2()
}

type w18TxFailRepo struct {
	*p3OpRepo
	calls int
	fail  map[int]error
}

func (m *w18TxFailRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	m.calls++
	if err, ok := m.fail[m.calls]; ok {
		return err
	}
	return m.p3OpRepo.UpdateJournalInTx(ctx, id, fn)
}

type w18MalformedCallRepo struct {
	*p3OpRepo
	calls   int
	brokeAt int
	fail    map[int]error
}

func (m *w18MalformedCallRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	m.calls++
	if err, ok := m.fail[m.calls]; ok {
		return err
	}
	if m.calls == m.brokeAt {
		_, _, err := fn(&models.BatchFileOperation{ID: id, GeneratedFiles: "{\"replacements\":broken"})
		return err
	}
	return m.p3OpRepo.UpdateJournalInTx(ctx, id, fn)
}

func TestReplacementSweepCompensationW18C_ConsumeFailRearmSuccessUndoesRestore(t *testing.T) {
	base := afero.NewMemMapFs()
	baseRepo := newP3OpRepo()
	ctx := context.Background()
	dir := "/out/W18C-CONTROL"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexB
	require.NoError(t, base.MkdirAll(dir, 0o755))
	writeSweepFile(t, base, backup, "old", time.Hour)
	op := journalRow(t, baseRepo, "job-w18c", "W18C-CONTROL", dest, backup, 1, models.RevertStatusApplied)

	consumeErr := errors.New("w18c consumption transaction wedged")
	repo := &w18TxFailRepo{p3OpRepo: baseRepo, fail: map[int]error{3: consumeErr}}

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	healed, err := NewReplacementSweeper(base, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, healed)
	_, err = base.Stat(dest)
	require.ErrorIs(t, err, os.ErrNotExist, "re-arm succeeded — the restore is undone exactly as before")
	require.Equal(t, "old", string(mustRead2(t, base, backup)), "the re-armed backup is intact for the retry")

	row, err := baseRepo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Len(t, gf.Replacements, 1, "the entry stays armed")
	require.False(t, gf.Replacements[0].RestorePending, "no recovery marker is needed once the re-arm succeeded")
	require.Contains(t, logs.String(), "restore undone, will retry")

	repo.fail = nil
	healed, err = NewReplacementSweeper(base, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, healed)
	require.Equal(t, "old", string(mustRead2(t, base, dest)))
	_, err = base.Stat(backup)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestReplacementSweepCompensationW18C_ConsumeFailRearmCollisionMarkerFailureKeepsEverything(t *testing.T) {
	base := afero.NewMemMapFs()
	baseRepo := newP3OpRepo()
	ctx := context.Background()
	dir := "/out/W18C-TRIPLE"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(dir, 0o755))
	writeSweepFile(t, base, backup, "old", time.Hour)
	op := journalRow(t, baseRepo, "job-w18c", "W18C-TRIPLE", dest, backup, 1, models.RevertStatusApplied)

	consumeErr := errors.New("w18c consumption transaction wedged")
	repo := &w18MalformedCallRepo{p3OpRepo: baseRepo, brokeAt: 4, fail: map[int]error{3: consumeErr}}
	fs := &w15BackupRaceFs{Fs: base, target: backup, foreign: []byte("foreign-bytes")}

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	sweeper := NewReplacementSweeper(fs, repo)
	healed, err := sweeper.Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, healed)
	require.True(t, fs.fired, "the injected foreign claim raced the re-arm publish")

	require.Equal(t, "old", string(mustRead2(t, base, dest)),
		"marker failure on top must not destroy the restored destination")
	require.Equal(t, "foreign-bytes", string(mustRead2(t, base, backup)),
		"the foreign occupant survives the triple failure")

	row, err := baseRepo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Len(t, gf.Replacements, 1)
	require.False(t, gf.Replacements[0].RestorePending, "the broken marker merge persisted nothing")

	out := logs.String()
	require.Contains(t, out, consumeErr.Error())
	require.Contains(t, out, fsutil.ErrPublishCollision.Error())
	require.Contains(t, out, "restore-pending persistence failed")
	require.Contains(t, out, "restored destination retained")
	require.True(t, sweeper.hasPendingRemoval(sweepSlash(backup)),
		"this process's pending-removal fallback carries the recovery")

	repo.fail = nil
	repo.brokeAt = 0
	healed, err = sweeper.Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, healed)
	require.Equal(t, "old", string(mustRead2(t, base, dest)))
	require.Equal(t, "foreign-bytes", string(mustRead2(t, base, backup)),
		"wave-19: the fallback-authorized rearm-refused retry also stays off the unowned backup name")
	row, err = baseRepo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	gf, err = models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Empty(t, gf.Replacements)
}

func TestReplacementSweepW14A_BusyMarkerErrorKeepsBackup(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	dest := "/out/W14A-ERROR/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll("/out/W14A-ERROR", 0o755))
	writeSweepFile(t, base, backup, "old", time.Hour)
	journalRow(t, repo, "job-w14a-error", "W14A-ERROR", dest, backup, 1, models.RevertStatusApplied)

	fs := afero.NewReadOnlyFs(base)
	healed, err := NewReplacementSweeper(fs, repo).Sweep(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, healed)
	require.Equal(t, "old", string(mustRead2(t, base, backup)))
}

func TestReplacementSweepCoverage_TargetedPrefixSplit(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()
	dir := "/out/COV-TGT"
	dest := dir + "/poster.jpg"
	targetBackup := dest + ".dlbak." + p3HexA
	siblingBackup := dir + "/fanart.jpg.dlbak." + p3HexB
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	writeSweepFile(t, fs, targetBackup, "target", time.Hour)
	writeSweepFile(t, fs, siblingBackup, "sibling", time.Hour)
	covCreateRootRow(t, repo, dir)

	healed, err := NewReplacementSweeper(fs, repo).SweepDestinations(ctx, []string{dest})
	require.NoError(t, err)
	require.Equal(t, 1, healed)
	require.Equal(t, "target", string(mustRead2(t, fs, dest)))
	exists, err := afero.Exists(fs, targetBackup)
	require.NoError(t, err)
	require.True(t, exists, "restored unjournaled marker remains available for manual ownership review")
	exists, err = afero.Exists(fs, siblingBackup)
	require.NoError(t, err)
	require.True(t, exists, "a marker backup for a different named destination is skipped")
}

func TestReplacementSweepCoverage_OrphanOwnershipAnswerError(t *testing.T) {
	fs := afero.NewMemMapFs()
	base := newP3OpRepo()
	repo := &hookJournalRepo{
		BatchFileOperationRepositoryInterface: base,
		onFindOperationsByDestination: func(context.Context, string) ([]models.BatchFileOperation, error) {
			return nil, errors.New("ownership query failed")
		},
	}
	ctx := context.Background()
	dir := "/out/COV-OWN"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	writeSweepFile(t, fs, dest, "current", time.Hour)
	writeSweepFile(t, fs, backup, "old", time.Hour)
	covCreateRootRow(t, base, dir)

	healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, healed)
	exists, err := afero.Exists(fs, backup)
	require.NoError(t, err)
	require.True(t, exists, "an unreadable ownership answer keeps the orphan")
}

func TestReplacementSweepCoverage_OrphanFreshLedgerParseAndSuccess(t *testing.T) {
	fs := afero.NewMemMapFs()
	base := newP3OpRepo()
	fresh := []models.BatchFileOperation{
		{GeneratedFiles: `{"replacements":broken`},
		{GeneratedFiles: `{"roots":["/out/not-this-dir"]}`},
	}
	repo := &hookJournalRepo{
		BatchFileOperationRepositoryInterface: base,
		onFindOperationsByDestination: func(context.Context, string) ([]models.BatchFileOperation, error) {
			return fresh, nil
		},
	}
	ctx := context.Background()
	dir := "/out/COV-FRESH"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	writeSweepFile(t, fs, dest, "current", time.Hour)
	writeSweepFile(t, fs, backup, "old", time.Hour)
	covCreateRootRow(t, base, dir)

	healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, healed)
	require.Equal(t, "current", string(mustRead2(t, fs, dest)))
	exists, err := afero.Exists(fs, backup)
	require.NoError(t, err)
	require.True(t, exists, "an unjournaled marker-shaped file is retained")
}

func TestReplacementSweepCoverage_OrphanRestoreCopyError(t *testing.T) {
	inner := afero.NewMemMapFs()
	fs := newStagedWedgeHistoryFS(inner)
	repo := newP3OpRepo()
	ctx := context.Background()
	dir := "/out/COV-ORPHAN-ERR"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	writeSweepFile(t, fs, backup, "old", time.Hour)
	covCreateRootRow(t, repo, dir)

	healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, healed)
	exists, err := afero.Exists(fs, backup)
	require.NoError(t, err)
	require.True(t, exists)
}

func TestReplacementSweepCoverage_AlreadyConsumedEntry(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()
	dir := "/out/COV-CONSUMED"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	writeSweepFile(t, fs, backup, "old", time.Hour)
	raw, err := json.Marshal(models.GeneratedFilesJSON{Roots: []string{dir}})
	require.NoError(t, err)
	op := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "COV-CONSUMED", OriginalPath: "/src/cov-consumed.mkv",
		OperationType: models.OperationTypeUpdate, GeneratedFiles: string(raw), RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))
	idx := &replacementLedgerIndex{journaled: map[string]*models.BatchFileOperation{sweepSlash(backup): &models.BatchFileOperation{ID: op.ID}}}
	info, err := fs.Stat(backup)
	require.NoError(t, err)

	got := NewReplacementSweeper(fs, repo).sweepOne(ctx, idx, dir, info)
	require.Equal(t, 1, got)
	require.Equal(t, "old", string(mustRead2(t, fs, dest)))
	exists, err := afero.Exists(fs, backup)
	require.NoError(t, err)
	require.False(t, exists)
}

func TestReplacementSweepCoverage_ConsumptionUndoRemoveError(t *testing.T) {
	inner := afero.NewMemMapFs()
	ctx := context.Background()
	dir := "/out/COV-CONSUME-ERR"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	fs := &removeFailFs{Fs: inner, victim: dest}
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	writeSweepFile(t, fs, backup, "old", time.Hour)
	base := newP3OpRepo()
	journalRow(t, base, "job-1", "COV-CONSUME-ERR", dest, backup, 1, models.RevertStatusApplied)
	flaky := &flakySweepRepo{p3OpRepo: base, fail: true}

	healed, err := NewReplacementSweeper(fs, flaky).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, healed)
	exists, err := afero.Exists(fs, dest)
	require.NoError(t, err)
	require.True(t, exists)
	exists, err = afero.Exists(fs, backup)
	require.NoError(t, err)
	require.True(t, exists)
}

func covCreateRootRow(t *testing.T, repo *p3OpRepo, dir string) {
	t.Helper()
	raw, err := json.Marshal(models.GeneratedFilesJSON{Roots: []string{dir}})
	require.NoError(t, err)
	op := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "COV-ROOT-" + dir,
		OriginalPath: "/src/cov-root.mkv", OperationType: models.OperationTypeUpdate,
		GeneratedFiles: string(raw), RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(context.Background(), op))
}

func TestSweepW16_JournaledMissingDestRestoreUnchangedWithoutRacer(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	dir := "/out/w16-heal"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexB
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	writeSweepFile(t, fs, backup, "pre-crash", time.Hour)
	op := journalRow(t, repo, "job-1", "W16-HEAL", dest, backup, 1, models.RevertStatusApplied)

	healed, err := NewReplacementSweeper(fs, repo).Sweep(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, healed)
	require.Equal(t, "pre-crash", string(mustRead2(t, fs, dest)))
	exists, _ := afero.Exists(fs, backup)
	require.False(t, exists, "the consumed backup is removed")

	row, err := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Empty(t, gf.Replacements)
}

const (
	p3HexA = "0123456789abcdef"
	p3HexB = "fedcba9876543210"
	p3HexC = "aaaabbbbccccdddd"
)

func writeSweepFile(t *testing.T, fs afero.Fs, path, content string, age time.Duration) {
	t.Helper()
	require.NoError(t, afero.WriteFile(fs, path, []byte(content), 0o644))
	mtime := time.Now().Add(-age)
	require.NoError(t, fs.Chtimes(path, mtime, mtime))
}

func journalRow(t *testing.T, repo *p3OpRepo, jobID, movieID, dest, backup string, seq int64, status models.RevertStatusEnum) *models.BatchFileOperation {
	t.Helper()
	raw, err := json.Marshal(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{
		{Destination: dest, Backup: backup, DestSeq: seq},
	}})
	require.NoError(t, err)
	op := &models.BatchFileOperation{
		BatchJobID: jobID, MovieID: movieID, OriginalPath: "/src/" + movieID + ".mkv",
		OperationType: models.OperationTypeUpdate, GeneratedFiles: string(raw),
		RevertStatus: status,
	}
	require.NoError(t, repo.Create(context.Background(), op))
	return op
}

func TestReplacementSweeper_PruneOperationBackups_RemovesOnlyUnreferenced(t *testing.T) {
	ctx := context.Background()

	markInstalled := func(t *testing.T, repo *p3OpRepo, op *models.BatchFileOperation, pendingKind string) {
		t.Helper()
		gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
		require.NoError(t, err)
		gf.Replacements[0].Installed = true
		if pendingKind != "" {
			gf.Replacements[0].SetRestorePending(pendingKind)
		}
		op.GeneratedFiles = models.MarshalLedgerJSON(gf)
		require.NoError(t, repo.Update(context.Background(), op))
	}

	t.Run("unconfirmed install retains the backup", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		repo := newP3OpRepo()
		dest := "/out/PRUNE-UNCONFIRMED/poster.jpg"
		backup := dest + ".dlbak." + p3HexC
		require.NoError(t, fs.MkdirAll("/out/PRUNE-UNCONFIRMED", 0o755))
		writeSweepFile(t, fs, dest, "current", time.Hour)
		writeSweepFile(t, fs, backup, "old", time.Hour)
		op := journalRow(t, repo, "job-pruned", "PRUNE-004", dest, backup, 1, models.RevertStatusApplied)
		delete(repo.ops, op.ID)

		err := NewReplacementSweeper(fs, repo).PruneOperationBackups(ctx, []models.BatchFileOperation{*op})
		require.Contains(t, err.Error(), "install is unconfirmed")
		exists, statErr := afero.Exists(fs, backup)
		require.NoError(t, statErr)
		require.True(t, exists, "an unconfirmed install must retain recoverable bytes")
	})

	t.Run("rearm-refused ownership retains the occupant", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		repo := newP3OpRepo()
		dest := "/out/PRUNE-REFUSED/poster.jpg"
		backup := dest + ".dlbak." + p3HexA
		require.NoError(t, fs.MkdirAll("/out/PRUNE-REFUSED", 0o755))
		writeSweepFile(t, fs, dest, "current", time.Hour)
		writeSweepFile(t, fs, backup, "foreign", time.Hour)
		op := journalRow(t, repo, "job-pruned", "PRUNE-005", dest, backup, 1, models.RevertStatusApplied)
		markInstalled(t, repo, op, models.RestorePendingKindRearmRefused)
		delete(repo.ops, op.ID)

		err := NewReplacementSweeper(fs, repo).PruneOperationBackups(ctx, []models.BatchFileOperation{*op})
		require.Contains(t, err.Error(), "ownership is rearm-refused")
		got, readErr := afero.ReadFile(fs, backup)
		require.NoError(t, readErr)
		require.Equal(t, "foreign", string(got))
	})
}

func TestReplacementSweeper_PruneOperationBackups_PendingMarkerFailureBlocksCleanup(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	dest := "/out/PRUNE-PENDING-FAIL/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, fs.MkdirAll("/out/PRUNE-PENDING-FAIL", 0o755))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("current"), 0o644))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), 0o644))
	op := installedPruneCandidate(t, repo, "job-pending-fail", "PRUNE-PENDING-FAIL", dest, backup)
	delete(repo.ops, op.ID)

	err := NewReplacementSweeper(fs, repo).PruneOperationBackups(context.Background(), []models.BatchFileOperation{*op})
	require.ErrorIs(t, err, database.ErrNotFound)
	exists, statErr := afero.Exists(fs, backup)
	require.NoError(t, statErr)
	require.True(t, exists)
}

func TestReplacementSweeper_PruneOperationBackups_EarlyBranches(t *testing.T) {
	repo := newP3OpRepo()
	validRaw := models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{
		Destination: "/out/EARLY/poster.jpg", Backup: "/out/EARLY/poster.jpg.dlbak." + p3HexA, Installed: true,
	}}})
	valid := models.BatchFileOperation{ID: 1, GeneratedFiles: validRaw}

	require.NoError(t, NewReplacementSweeper(afero.NewMemMapFs(), repo).PruneOperationBackups(context.Background(), nil))
	var nilSweeper *ReplacementSweeper
	require.Error(t, nilSweeper.PruneOperationBackups(context.Background(), []models.BatchFileOperation{valid}))
	require.Error(t, (&ReplacementSweeper{}).PruneOperationBackups(context.Background(), []models.BatchFileOperation{valid}))
	require.Error(t, NewReplacementSweeper(afero.NewMemMapFs(), repo).PruneOperationBackups(context.Background(), []models.BatchFileOperation{{ID: 2, GeneratedFiles: `{"replacements":`}}))
	incomplete := models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: "/out/EARLY/poster.jpg", Installed: true}}})
	require.Error(t, NewReplacementSweeper(afero.NewMemMapFs(), repo).PruneOperationBackups(context.Background(), []models.BatchFileOperation{{ID: 3, GeneratedFiles: incomplete}}))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.Error(t, NewReplacementSweeper(afero.NewMemMapFs(), repo).PruneOperationBackups(ctx, []models.BatchFileOperation{valid}))
}

func TestReplacementSweeper_PruneOperationBackups_BusyTokenUnavailable(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op := journalRow(t, repo, "job-token", "PRUNE-TOKEN", "/out/PRUNE-TOKEN/poster.jpg", "/out/PRUNE-TOKEN/poster.jpg.dlbak."+p3HexA, 1, models.RevertStatusApplied)
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.NoError(t, err)
	gf.Replacements[0].Installed = true
	op.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), op))
	delete(repo.ops, op.ID)
	swapBusyAcquireProvenanceUnavailable(t)

	err = NewReplacementSweeper(fs, repo).PruneOperationBackups(context.Background(), []models.BatchFileOperation{*op})
	require.Contains(t, err.Error(), "provenance unavailable")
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

func TestReplacementSweeper_PruneOperationBackups_ErrorBranches(t *testing.T) {
	t.Run("live ledger read failure", func(t *testing.T) {
		base := newP3OpRepo()
		op := installedPruneCandidate(t, base, "job-read-failure", "PRUNE-READ", "/out/PRUNE-READ/poster.jpg", "/out/PRUNE-READ/poster.jpg.dlbak."+p3HexA)
		repo := &hookJournalRepo{
			BatchFileOperationRepositoryInterface: base,
			onFindOperationsWithLedger: func(context.Context) ([]models.BatchFileOperation, error) {
				return nil, errors.New("ledger read failed")
			},
		}
		err := NewReplacementSweeper(afero.NewMemMapFs(), repo).PruneOperationBackups(context.Background(), []models.BatchFileOperation{*op})
		require.Contains(t, err.Error(), "ledger read failed")
	})

	t.Run("malformed live ledger", func(t *testing.T) {
		repo := newP3OpRepo()
		op := installedPruneCandidate(t, repo, "job-malformed", "PRUNE-MALFORMED", "/out/PRUNE-MALFORMED/poster.jpg", "/out/PRUNE-MALFORMED/poster.jpg.dlbak."+p3HexA)
		require.NoError(t, repo.Create(context.Background(), &models.BatchFileOperation{GeneratedFiles: `{"replacements":broken`}))
		err := NewReplacementSweeper(afero.NewMemMapFs(), repo).PruneOperationBackups(context.Background(), []models.BatchFileOperation{*op})
		require.Contains(t, err.Error(), "cannot prove backup")
	})

	t.Run("cancellation before quarantine", func(t *testing.T) {
		base := newP3OpRepo()
		op := installedPruneCandidate(t, base, "job-cancel-prune", "PRUNE-CANCEL-LEDGER", "/out/PRUNE-CANCEL-LEDGER/poster.jpg", "/out/PRUNE-CANCEL-LEDGER/poster.jpg.dlbak."+p3HexA)
		ctx, cancel := context.WithCancel(context.Background())
		repo := &hookJournalRepo{
			BatchFileOperationRepositoryInterface: base,
			onFindOperationsWithLedger: func(ctx context.Context) ([]models.BatchFileOperation, error) {
				rows, err := base.FindOperationsWithLedger(ctx)
				cancel()
				return rows, err
			},
		}
		err := NewReplacementSweeper(afero.NewMemMapFs(), repo).PruneOperationBackups(ctx, []models.BatchFileOperation{*op})
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("absent backup is already consumed", func(t *testing.T) {
		repo := newP3OpRepo()
		op := installedPruneCandidate(t, repo, "job-absent", "PRUNE-ABSENT", "/out/PRUNE-ABSENT/poster.jpg", "/out/PRUNE-ABSENT/poster.jpg.dlbak."+p3HexA)
		err := NewReplacementSweeper(afero.NewMemMapFs(), repo).PruneOperationBackups(context.Background(), []models.BatchFileOperation{*op})
		require.Contains(t, err.Error(), "is absent during prune")
	})

	t.Run("unlink failure retains backup", func(t *testing.T) {
		inner := afero.NewMemMapFs()
		backup := "/out/PRUNE-UNLINK/poster.jpg.dlbak." + p3HexA
		fs := &removeFailFs{Fs: inner, victim: backup}
		require.NoError(t, fs.MkdirAll("/out/PRUNE-UNLINK", 0o755))
		require.NoError(t, afero.WriteFile(fs, "/out/PRUNE-UNLINK/poster.jpg", []byte("current"), 0o644))
		require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), 0o644))
		repo := newP3OpRepo()
		op := installedPruneCandidate(t, repo, "job-unlink", "PRUNE-UNLINK", "/out/PRUNE-UNLINK/poster.jpg", backup)
		err := NewReplacementSweeper(fs, repo).PruneOperationBackups(context.Background(), []models.BatchFileOperation{*op})
		require.Error(t, err)
		exists, statErr := afero.Exists(fs, backup)
		require.NoError(t, statErr)
		require.True(t, exists)
	})
}

func TestReplacementSweeper_PruneOperationBackups_QuarantineFailure(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	dest := filepath.Join(dir, "poster.jpg")
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, afero.WriteFile(fs, dest, []byte("current"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(dir, "missing"), backup))
	repo := newP3OpRepo()
	op := installedPruneCandidate(t, repo, "job-symlink", "PRUNE-SYMLINK", dest, backup)

	err := NewReplacementSweeper(fs, repo).PruneOperationBackups(context.Background(), []models.BatchFileOperation{*op})
	require.Contains(t, err.Error(), "symlink")
	_, statErr := os.Lstat(backup)
	require.NoError(t, statErr, "a symlink occupant must remain untouched")
}

func TestReplacementSweeper_PruneOperationBackups_CancellationAfterQuarantine(t *testing.T) {
	base := afero.NewMemMapFs()
	ctx, cancel := context.WithCancel(context.Background())
	fs := newCancelOnPruneQuarantineFS(base, cancel, "", nil, nil, "", false)
	dest := "/out/PRUNE-CANCEL-QUAR/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, fs.MkdirAll("/out/PRUNE-CANCEL-QUAR", 0o755))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("current"), 0o644))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), 0o644))
	repo := newP3OpRepo()
	op := installedPruneCandidate(t, repo, "job-cancel-quar", "PRUNE-CANCEL-QUAR", dest, backup)

	err := NewReplacementSweeper(fs, repo).PruneOperationBackups(ctx, []models.BatchFileOperation{*op})
	require.ErrorIs(t, err, context.Canceled)
	exists, statErr := afero.Exists(fs, backup)
	require.NoError(t, statErr)
	require.True(t, exists, "cancellation after quarantine must restore the backup name")
}

func TestReplacementSweeper_PruneOperationBackups_PersistsPartialPostMoveHold(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/PRUNE-QUAR-VERIFY/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	fs := newCancelOnPruneQuarantineFS(base, func() {}, backup, []byte("foreign"), errors.New("post-move verification failed"), "", false)
	require.NoError(t, fs.MkdirAll("/out/PRUNE-QUAR-VERIFY", 0o755))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("current"), 0o644))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), 0o644))
	repo := newP3OpRepo()
	op := journalRow(t, repo, "job-quar-verify", "PRUNE-QUAR-VERIFY", dest, backup, 1, models.RevertStatusApplied)
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.NoError(t, err)
	gf.Replacements[0].Installed = true
	op.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), op))

	err = NewReplacementSweeper(fs, repo).PruneOperationBackups(context.Background(), []models.BatchFileOperation{*op})
	require.Contains(t, err.Error(), "post-move verification failed")
	row, findErr := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, findErr)
	gf, parseErr := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, parseErr)
	require.True(t, gf.Replacements[0].RestorePending)
	require.Equal(t, models.RestorePendingKindPrune, gf.Replacements[0].PendingKind())
	require.Contains(t, gf.Replacements[0].Backup, backupQuarantineSuffix)
}

func TestReplacementSweeper_PruneOperationBackups_RevokedAfterQuarantinePersistsPointer(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/PRUNE-REVOKE-UNLINK/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	fs := newCancelOnPruneQuarantineFS(base, func() {}, "", nil, nil, dest, true)
	require.NoError(t, fs.MkdirAll("/out/PRUNE-REVOKE-UNLINK", 0o755))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("current"), 0o644))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), 0o644))
	repo := newP3OpRepo()
	op := journalRow(t, repo, "job-revoke-unlink", "PRUNE-REVOKE-UNLINK", dest, backup, 1, models.RevertStatusApplied)
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.NoError(t, err)
	gf.Replacements[0].Installed = true
	op.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), op))

	err = NewReplacementSweeper(fs, repo).PruneOperationBackups(context.Background(), []models.BatchFileOperation{*op})
	require.ErrorIs(t, err, fsutil.ErrReplacementBusy)
	row, findErr := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, findErr)
	gf, parseErr := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, parseErr)
	require.True(t, gf.Replacements[0].RestorePending)
	require.Equal(t, models.RestorePendingKindPrune, gf.Replacements[0].PendingKind())
	require.Contains(t, gf.Replacements[0].Backup, backupQuarantineSuffix)
}

func TestReplacementSweeper_PruneOperationBackups_PersistsQuarantineAfterRestoreRefusal(t *testing.T) {
	base := afero.NewMemMapFs()
	ctx, cancel := context.WithCancel(context.Background())
	dest := "/out/PRUNE-QUAR-PERSIST/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	fs := newCancelOnPruneQuarantineFS(base, cancel, backup, []byte("foreign"), nil, "", false)
	require.NoError(t, fs.MkdirAll("/out/PRUNE-QUAR-PERSIST", 0o755))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("current"), 0o644))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), 0o644))
	repo := newP3OpRepo()
	op := journalRow(t, repo, "job-quar-persist", "PRUNE-QUAR-PERSIST", dest, backup, 1, models.RevertStatusApplied)
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.NoError(t, err)
	gf.Replacements[0].Installed = true
	op.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), op))

	err = NewReplacementSweeper(fs, repo).PruneOperationBackups(ctx, []models.BatchFileOperation{*op})
	require.ErrorIs(t, err, context.Canceled)
	row, findErr := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, findErr)
	gf, parseErr := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, parseErr)
	require.Len(t, gf.Replacements, 1)
	require.True(t, gf.Replacements[0].RestorePending)
	require.Equal(t, models.RestorePendingKindPrune, gf.Replacements[0].PendingKind())
	require.Contains(t, gf.Replacements[0].Backup, backupQuarantineSuffix)
	foreign, readErr := afero.ReadFile(fs, backup)
	require.NoError(t, readErr)
	require.Equal(t, "foreign", string(foreign))
}

func TestRetractConsumedEntries_LockCancellationSurfaces(t *testing.T) {
	key := "0"
	hold := fsutil.SharedJournalLocks().Acquire(key)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sweeper := NewReplacementSweeper(afero.NewMemMapFs(), newP3OpRepo())
	err := sweeper.retractConsumedEntries(ctx, map[uint]map[string]struct{}{0: {"/x": {}}}, map[uint]struct{}{0: {}})
	require.ErrorIs(t, err, context.Canceled)
	hold()
	probe := fsutil.SharedJournalLocks().Acquire(key)
	probe()
}

func TestAcquireJournalLockWithin_BoundsCanceledWait(t *testing.T) {
	key := "prune-lock-cancel"
	hold := fsutil.SharedJournalLocks().Acquire(key)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := acquireJournalLockWithin(ctx, key)
	require.ErrorIs(t, err, context.Canceled)
	hold()
	probe := fsutil.SharedJournalLocks().Acquire(key)
	probe()
}

type pruneRemovePlantFs struct {
	*removeFailFs
	plantPath  string
	plantBytes []byte
	fired      bool
}

func (f *pruneRemovePlantFs) Rename(oldname, newname string) error {
	err := f.removeFailFs.Fs.Rename(oldname, newname)
	if err == nil && !f.fired && strings.Contains(newname, backupQuarantineSuffix) && !strings.Contains(oldname, backupQuarantineSuffix) {
		f.fired = true
		if werr := afero.WriteFile(f.removeFailFs.Fs, f.plantPath, f.plantBytes, 0o644); werr != nil {
			return werr
		}
	}
	return err
}

func TestReplacementSweeper_PruneOperationBackups_PersistsAfterUnlinkRestoreFailure(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/PRUNE-UNLINK-RESTORE/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	fs := &pruneRemovePlantFs{removeFailFs: &removeFailFs{Fs: base, victim: backup}, plantPath: backup, plantBytes: []byte("foreign")}
	require.NoError(t, fs.MkdirAll("/out/PRUNE-UNLINK-RESTORE", 0o755))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("current"), 0o644))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), 0o644))
	repo := newP3OpRepo()
	op := journalRow(t, repo, "job-unlink-restore", "PRUNE-UNLINK-RESTORE", dest, backup, 1, models.RevertStatusApplied)
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.NoError(t, err)
	gf.Replacements[0].Installed = true
	op.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), op))

	err = NewReplacementSweeper(fs, repo).PruneOperationBackups(context.Background(), []models.BatchFileOperation{*op})
	require.Contains(t, err.Error(), "journaled name")
	row, findErr := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, findErr)
	gf, parseErr := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, parseErr)
	require.True(t, gf.Replacements[0].RestorePending)
	require.Equal(t, models.RestorePendingKindPrune, gf.Replacements[0].PendingKind())
	require.Contains(t, gf.Replacements[0].Backup, backupQuarantineSuffix)
}

func TestPersistPruneQuarantine_LedgerBranches(t *testing.T) {
	repo := newP3OpRepo()
	bad := &models.BatchFileOperation{GeneratedFiles: `{"replacements":broken`}
	require.NoError(t, repo.Create(context.Background(), bad))
	sweeper := NewReplacementSweeper(afero.NewMemMapFs(), repo)
	entry := models.ReplacementEntry{Destination: "/out/persist/dest", Backup: "/out/persist/backup"}
	require.Error(t, sweeper.persistPruneQuarantine(bad.ID, entry, "/out/persist/backup.dlq.token"))

	good := journalRow(t, repo, "job-persist-no-match", "PRUNE-PERSIST-NOMATCH", "/out/persist/other", "/out/persist/other.dlbak."+p3HexA, 1, models.RevertStatusApplied)
	require.NoError(t, sweeper.persistPruneQuarantine(good.ID, entry, "/out/persist/backup.dlq.token"))
	row, findErr := repo.FindByID(context.Background(), good.ID)
	require.NoError(t, findErr)
	require.Equal(t, good.GeneratedFiles, row.GeneratedFiles)
}

func TestReplacementSweeper_RetractConsumedEntries_Branches(t *testing.T) {
	repo := newP3OpRepo()
	destA := "/out/RETRACT/a.jpg"
	backupA := destA + ".dlbak." + p3HexA
	destB := "/out/RETRACT/b.jpg"
	backupB := destB + ".dlbak." + p3HexB
	opA := &models.BatchFileOperation{BatchJobID: "retract-a", GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{
		{Destination: destA, Backup: backupA, Installed: true},
		{Destination: destB, Backup: backupB, Installed: true},
	}})}
	opB := &models.BatchFileOperation{BatchJobID: "retract-b", GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{
		Destination: "/out/RETRACT/c.jpg", Backup: "/out/RETRACT/c.jpg.dlbak." + p3HexC, Installed: true,
	}}})}
	bad := &models.BatchFileOperation{BatchJobID: "retract-bad", GeneratedFiles: `{"replacements":broken`}
	require.NoError(t, repo.Create(context.Background(), opA))
	require.NoError(t, repo.Create(context.Background(), opB))
	require.NoError(t, repo.Create(context.Background(), bad))
	sweeper := NewReplacementSweeper(afero.NewMemMapFs(), repo)
	require.NoError(t, sweeper.retractConsumedEntries(nil, map[uint]map[string]struct{}{opA.ID: {"/unmatched": {}}}, map[uint]struct{}{opA.ID: {}}))

	err := sweeper.retractConsumedEntries(
		context.Background(),
		map[uint]map[string]struct{}{opA.ID: {backupA: {}}},
		map[uint]struct{}{opA.ID: {}, opB.ID: {}, bad.ID: {}, 999: {}},
	)
	require.Error(t, err)
	row, findErr := repo.FindByID(context.Background(), opA.ID)
	require.NoError(t, findErr)
	gf, parseErr := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, parseErr)
	require.Len(t, gf.Replacements, 1)
	require.Equal(t, backupB, gf.Replacements[0].Backup)
}

func newCancelOnPruneQuarantineFS(base afero.Fs, cancel context.CancelFunc, plantPath string, plantBytes []byte, postMoveErr error, revokeDest string, revoke bool) *hookLstaterFS {
	fired := false
	var quarName string
	return &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			onRename: func(oldname, newname string) error {
				err := base.Rename(oldname, newname)
				if err == nil && !fired && strings.Contains(newname, backupQuarantineSuffix) && !strings.Contains(oldname, backupQuarantineSuffix) {
					fired = true
					quarName = newname
					if revoke {
						key := sweepBusyClaims.resolver.Key(revokeDest)
						sweepBusyClaims.mu.Lock()
						if claim := sweepBusyClaims.byDest[key]; claim != nil {
							claim.revoke()
						}
						sweepBusyClaims.mu.Unlock()
					}
					if plantPath != "" {
						if werr := afero.WriteFile(base, plantPath, plantBytes, 0o644); werr != nil {
							return werr
						}
					}
					cancel()
				}
				return err
			},
		},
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

func TestReplacementSweeper_PrunePendingRetryConsumesAbsentBackup(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	dest := "/out/PRUNE-PENDING-ABSENT/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("organized"), 0o644))
	op := installedPruneCandidate(t, repo, "job-prune-pending-absent", "PRUNE-PENDING-ABSENT", dest, backup)
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.NoError(t, err)
	require.True(t, gf.Replacements[0].SetRestorePending(models.RestorePendingKindPrune))
	op.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), op))

	healed, err := NewReplacementSweeper(base, repo).Sweep(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, healed)
	require.Empty(t, requireLedgerReplacements(t, repo, op.ID))
}

func TestReplacementSweeper_SweepPruneQuarantineRemovalFailureKeepsIntent(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	dest := "/out/PRUNE-QUAR-FAIL/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	quarantine := backup + backupQuarantineSuffix + "0123456789abcdef0123456789abcdef"
	require.NoError(t, base.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("organized"), 0o644))
	require.NoError(t, afero.WriteFile(base, quarantine, []byte("old"), 0o644))
	op := installedPruneCandidate(t, repo, "job-prune-quar-fail", "PRUNE-QUAR-FAIL", dest, backup)
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.NoError(t, err)
	require.True(t, gf.Replacements[0].SetRestorePending(models.RestorePendingKindPrune))
	op.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), op))

	fs := &w8RemoveFs{Fs: base, victim: quarantine, err: errors.New("quarantine unlink wedged"), fail: true}
	healed, err := NewReplacementSweeper(fs, repo).Sweep(context.Background())
	require.NoError(t, err)
	require.Zero(t, healed)
	exists, statErr := afero.Exists(base, quarantine)
	require.NoError(t, statErr)
	require.True(t, exists)
	row, findErr := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, findErr)
	got, parseErr := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, parseErr)
	require.Len(t, got.Replacements, 1)
	require.True(t, got.Replacements[0].RestorePending)
	require.Equal(t, models.RestorePendingKindPrune, got.Replacements[0].PendingKind())
	require.Equal(t, backup, got.Replacements[0].Backup)
}

func TestReplacementSweeper_ConsumePrunePendingClaimBranches(t *testing.T) {
	base := afero.NewMemMapFs()
	idx := &replacementLedgerIndex{journaled: map[string]*models.BatchFileOperation{}}
	entry := prunePendingLedgerEntry{dest: "/out/PRUNE-CLAIM/poster.jpg", backup: "/out/PRUNE-CLAIM/poster.jpg.dlbak." + p3HexA}
	prev := acquireReplacementBusyExFn
	t.Cleanup(func() { acquireReplacementBusyExFn = prev })

	acquireReplacementBusyExFn = func(afero.Fs, string) (func(), string, error) {
		return nil, "", fsutil.ErrReplacementBusy
	}
	require.Zero(t, NewReplacementSweeper(base, newP3OpRepo()).consumePrunePending(context.Background(), idx, entry))
	acquireReplacementBusyExFn = func(afero.Fs, string) (func(), string, error) {
		return nil, "", errors.New("busy lookup failed")
	}
	require.Zero(t, NewReplacementSweeper(base, newP3OpRepo()).consumePrunePending(context.Background(), idx, entry))
	released := false
	acquireReplacementBusyExFn = func(afero.Fs, string) (func(), string, error) {
		return func() { released = true }, "", nil
	}
	require.Zero(t, NewReplacementSweeper(base, newP3OpRepo()).consumePrunePending(context.Background(), idx, entry))
	require.True(t, released)
	acquireReplacementBusyExFn = func(afero.Fs, string) (func(), string, error) { return func() {}, "token", nil }
	require.Zero(t, NewReplacementSweeper(base, newP3OpRepo()).consumePrunePending(context.Background(), idx, entry))
}

func TestReplacementSweeper_ConsumePrunePendingBindRevoked(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	dest := "/out/PRUNE-CLAIM-REVOKE/poster.jpg"
	entry := prunePendingLedgerEntry{rowID: 1, dest: dest, backup: dest + ".dlbak." + p3HexA, backupSlash: sweepSlash(dest + ".dlbak." + p3HexA)}
	prev := acquireReplacementBusyExFn
	acquireReplacementBusyExFn = func(afero.Fs, string) (func(), string, error) { return func() {}, "token", nil }
	t.Cleanup(func() { acquireReplacementBusyExFn = prev })
	lockRelease := fsutil.SharedDestLocks().Acquire(dest)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan int, 1)
	go func() {
		result <- NewReplacementSweeper(base, repo).consumePrunePending(ctx, &replacementLedgerIndex{journaled: map[string]*models.BatchFileOperation{}}, entry)
	}()
	cancel()
	require.Eventually(t, func() bool { return reclaimAbandonedSweepBusyMarker(dest) }, time.Second, time.Millisecond)
	lockRelease()
	require.Zero(t, <-result)
}

func TestReplacementSweeper_JournalEntryDestinationBranches(t *testing.T) {
	require.Empty(t, journalEntryDestination(&models.BatchFileOperation{GeneratedFiles: `{"replacements":broken`}, "/x"))
	require.Empty(t, journalEntryDestination(&models.BatchFileOperation{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Backup: "/other"}}})}, "/missing"))
}

func TestReplacementSweeper_PrunePendingConsumptionFailureKeepsIntent(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/PRUNE-PENDING-CONSUME/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("organized"), 0o644))
	require.NoError(t, afero.WriteFile(base, backup, []byte("old"), 0o644))
	baseRepo := newP3OpRepo()
	op := installedPruneCandidate(t, baseRepo, "job-prune-consume-failure", "PRUNE-PENDING-CONSUME", dest, backup)
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.NoError(t, err)
	require.True(t, gf.Replacements[0].SetRestorePending(models.RestorePendingKindPrune))
	op.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, baseRepo.Update(context.Background(), op))
	repo := &w18TxFailRepo{p3OpRepo: baseRepo, fail: map[int]error{2: errors.New("prune consume wedged"), 3: errors.New("prune marker persist wedged")}}
	require.False(t, NewReplacementSweeper(base, repo).retryPendingRemoval(context.Background(), op.ID, backup, dest, sweepSlash(backup)))
	row, err := baseRepo.FindByID(context.Background(), op.ID)
	require.NoError(t, err)
	got, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Equal(t, models.RestorePendingKindPrune, got.Replacements[0].PendingKind())
}

func TestReplacementSweeper_PrunePendingAbsentConsumptionFailureKeepsIntent(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/PRUNE-PENDING-ABSENT-FAIL/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("organized"), 0o644))
	baseRepo := newP3OpRepo()
	op := installedPruneCandidate(t, baseRepo, "job-prune-absent-failure", "PRUNE-PENDING-ABSENT-FAIL", dest, backup)
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.NoError(t, err)
	require.True(t, gf.Replacements[0].SetRestorePending(models.RestorePendingKindPrune))
	op.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, baseRepo.Update(context.Background(), op))
	repo := &w18TxFailRepo{p3OpRepo: baseRepo, fail: map[int]error{2: errors.New("prune absent consume wedged")}}
	require.False(t, NewReplacementSweeper(base, repo).retryPendingRemoval(context.Background(), op.ID, backup, dest, sweepSlash(backup)))
}

func TestReplacementSweeper_PrunePendingPersistsPartialQuarantine(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/PRUNE-PENDING-DLQ/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("organized"), 0o644))
	require.NoError(t, afero.WriteFile(base, backup, []byte("old"), 0o644))
	repo := newP3OpRepo()
	op := installedPruneCandidate(t, repo, "job-prune-dlq", "PRUNE-PENDING-DLQ", dest, backup)
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.NoError(t, err)
	require.True(t, gf.Replacements[0].SetRestorePending(models.RestorePendingKindPrune))
	op.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), op))
	fs := newCancelOnPruneQuarantineFS(base, func() {}, backup, []byte("foreign"), errors.New("prune retry post-move wedge"), "", false)
	require.False(t, NewReplacementSweeper(fs, repo).retryPendingRemoval(context.Background(), op.ID, backup, dest, sweepSlash(backup)))
	row, err := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, err)
	got, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Contains(t, got.Replacements[0].Backup, backupQuarantineSuffix)
}

func TestReplacementSweeper_Sweep_PrunePendingCancellationBeforeRetry(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/out/PRUNE-PENDING-CANCEL"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("organized"), 0o644))
	repo := newP3OpRepo()
	op := installedPruneCandidate(t, repo, "job-prune-cancel", "PRUNE-PENDING-CANCEL", dest, backup)
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.NoError(t, err)
	require.True(t, gf.Replacements[0].SetRestorePending(models.RestorePendingKindPrune))
	op.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), op))

	ctx, cancel := context.WithCancel(context.Background())
	fired := false
	fs := &hookFS{Fs: base, onOpen: func(name string) (afero.File, error) {
		if !fired && filepath.Clean(name) == filepath.Clean(dir) {
			fired = true
			cancel()
			return nil, errors.New("directory scan canceled")
		}
		return base.Open(name)
	}}
	healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, healed)

	row, findErr := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, findErr)
	got, parseErr := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, parseErr)
	require.True(t, got.Replacements[0].RestorePending, "cancellation must not consume the pending prune intent")
	require.Equal(t, models.RestorePendingKindPrune, got.Replacements[0].PendingKind())
}

func TestReplacementSweeper_PrunePendingIndeterminateBackupKeepsIntent(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/PRUNE-PENDING-IND/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("organized"), 0o644))
	baseRepo := newP3OpRepo()
	op := installedPruneCandidate(t, baseRepo, "job-prune-indeterminate", "PRUNE-PENDING-IND", dest, backup)
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.NoError(t, err)
	require.True(t, gf.Replacements[0].SetRestorePending(models.RestorePendingKindPrune))
	op.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, baseRepo.Update(context.Background(), op))
	fs := newIndeterminateStatFS(base, backup)
	require.False(t, NewReplacementSweeper(fs, baseRepo).retryPendingRemoval(context.Background(), op.ID, backup, dest, sweepSlash(backup)))
}

func TestReplacementSweeper_PrunePendingAbsentRevocationKeepsIntent(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	dest := "/out/PRUNE-PENDING-REVOKE/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("organized"), 0o644))
	op := installedPruneCandidate(t, repo, "job-prune-revoke", "PRUNE-PENDING-REVOKE", dest, backup)
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.NoError(t, err)
	require.True(t, gf.Replacements[0].SetRestorePending(models.RestorePendingKindPrune))
	op.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), op))
	claim, _, reclaim := w52LiveClaim(t, filepath.ToSlash(dest))
	fs := &w52LstatStageFs{Fs: base, match: filepath.ToSlash(backup), stage: reclaim}
	require.False(t, NewReplacementSweeper(fs, repo).retryPendingRemovalClaimed(context.Background(), op.ID, backup, dest, sweepSlash(backup), claim))
}

func TestReverter_PrunePendingIsNotRestoreComplete(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	dest := "/out/PRUNE-REVERT/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("organized"), 0o644))
	require.NoError(t, afero.WriteFile(base, backup, []byte("old"), 0o644))
	op := installedPruneCandidate(t, repo, "job-prune-revert", "PRUNE-REVERT", dest, backup)
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	require.NoError(t, err)
	require.True(t, gf.Replacements[0].SetRestorePending(models.RestorePendingKindPrune))
	op.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), op))
	_, err = NewReverter(base, repo).restoreReplacementJournal(context.Background(), op)
	require.Contains(t, err.Error(), "prune-pending")
}

func TestReplacementSweeper_PruneOperationBackups_RetractionFailureSurfaces(t *testing.T) {
	base := newP3OpRepo()
	destA := "/out/RETRACT-FAIL/a.jpg"
	backupA := destA + ".dlbak." + p3HexA
	destB := "/out/RETRACT-FAIL/b.jpg"
	backupB := destB + ".dlbak." + p3HexB
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/out/RETRACT-FAIL", 0o755))
	writeSweepFile(t, fs, destA, "current-a", time.Hour)
	writeSweepFile(t, fs, backupA, "old-a", time.Hour)
	writeSweepFile(t, fs, destB, "current-b", time.Hour)
	writeSweepFile(t, fs, backupB, "old-b", time.Hour)
	raw := models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{
		{Destination: destA, Backup: backupA, Installed: true},
		{Destination: destB, Backup: backupB, Installed: true},
	}})
	op := &models.BatchFileOperation{BatchJobID: "retract-failure", GeneratedFiles: raw, RevertStatus: models.RevertStatusApplied}
	require.NoError(t, base.Create(context.Background(), op))
	calls := 0
	retractErr := errors.New("journal retraction failed")
	repo := &hookJournalRepo{
		BatchFileOperationRepositoryInterface: base,
		onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
			calls++
			if calls > 2 {
				return retractErr
			}
			return base.UpdateJournalInTx(ctx, id, fn)
		},
	}
	prev := acquireReplacementBusyExFn
	acquireReplacementBusyExFn = func(fsys afero.Fs, dest string) (func(), string, error) {
		if dest == destB {
			return nil, "", fsutil.ErrReplacementBusy
		}
		return fsutil.AcquireReplacementBusyEx(fsys, dest)
	}
	t.Cleanup(func() { acquireReplacementBusyExFn = prev })

	err := NewReplacementSweeper(fs, repo).PruneOperationBackups(context.Background(), []models.BatchFileOperation{*op})
	require.Contains(t, err.Error(), "retract consumed entries")
}

func TestReplacementSweeper_PruneOperationBackups_RevokedBeforeQuarantine(t *testing.T) {
	fs := afero.NewMemMapFs()
	base := newP3OpRepo()
	dest := "/out/PRUNE-REVOKE/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	op := installedPruneCandidate(t, base, "job-revoke", "PRUNE-REVOKE", dest, backup)
	repo := &hookJournalRepo{
		BatchFileOperationRepositoryInterface: base,
		onFindOperationsWithLedger: func(ctx context.Context) ([]models.BatchFileOperation, error) {
			rows, err := base.FindOperationsWithLedger(ctx)
			key := sweepBusyClaims.resolver.Key(dest)
			sweepBusyClaims.mu.Lock()
			if claim := sweepBusyClaims.byDest[key]; claim != nil {
				claim.revoke()
			}
			sweepBusyClaims.mu.Unlock()
			return rows, err
		},
	}

	err := NewReplacementSweeper(fs, repo).PruneOperationBackups(context.Background(), []models.BatchFileOperation{*op})
	require.ErrorIs(t, err, fsutil.ErrReplacementBusy)
}

func TestReplacementSweeper_PruneOperationBackups_RevokedBeforeBind(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	dest := "/out/PRUNE-REVOKE-BIND/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	op := installedPruneCandidate(t, repo, "job-revoke-bind", "PRUNE-REVOKE-BIND", dest, backup)
	acquired := make(chan struct{})
	prev := acquireReplacementBusyExFn
	acquireReplacementBusyExFn = func(_ afero.Fs, _ string) (func(), string, error) {
		close(acquired)
		return func() {}, "token", nil
	}
	t.Cleanup(func() { acquireReplacementBusyExFn = prev })
	lockRelease := fsutil.SharedDestLocks().Acquire(dest)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- NewReplacementSweeper(fs, repo).PruneOperationBackups(ctx, []models.BatchFileOperation{*op})
	}()
	<-acquired
	cancel()
	require.Eventually(t, func() bool { return reclaimAbandonedSweepBusyMarker(dest) }, time.Second, time.Millisecond)
	lockRelease()
	err := <-errCh
	require.Contains(t, err.Error(), "revoked")
}

func mustRead2(t *testing.T, fs afero.Fs, path string) []byte {
	t.Helper()
	data, err := afero.ReadFile(fs, path)
	require.NoError(t, err)
	return data
}

func w19PendingSweepRow(t *testing.T, repo *p3OpRepo, movieID, dest, backup string, pending bool, pendingKind string) *models.BatchFileOperation {
	t.Helper()
	entry := models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: 1}
	if pending {
		require.True(t, entry.SetRestorePending(pendingKind))
	}
	op := &models.BatchFileOperation{
		BatchJobID: "job-w19k-sweep", MovieID: movieID, OriginalPath: "/src/" + movieID + ".mkv",
		OperationType: models.OperationTypeUpdate,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Replacements: []models.ReplacementEntry{entry},
		}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(context.Background(), op))
	return op
}

func TestReplacementSweepPendingKindW19_ConsumeFailRearmCollisionPersistsKind(t *testing.T) {
	base := afero.NewMemMapFs()
	baseRepo := newP3OpRepo()
	ctx := context.Background()
	dir := "/out/W19K-DRIVE"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(dir, 0o755))
	writeSweepFile(t, base, backup, "old", time.Hour)
	op := journalRow(t, baseRepo, "job-w19k-sweep", "W19K-DRIVE", dest, backup, 1, models.RevertStatusApplied)

	consumeErr := errors.New("w19k consumption transaction wedged")
	repo := &w18TxFailRepo{p3OpRepo: baseRepo, fail: map[int]error{3: consumeErr}}
	fs := &w15BackupRaceFs{Fs: base, target: backup, foreign: []byte("foreign-bytes")}

	healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, healed)
	require.True(t, fs.fired)

	gf := w19Journal(t, baseRepo, op.ID)
	require.Len(t, gf.Replacements, 1)
	require.True(t, gf.Replacements[0].RestorePending)
	require.Equal(t, models.RestorePendingKindRearmRefused, gf.Replacements[0].RestorePendingKind,
		"the refused re-arm persists the rearm-refused kind, not the bare wave-18 bit")
	row, ferr := baseRepo.FindByID(ctx, op.ID)
	require.NoError(t, ferr)
	require.Contains(t, row.GeneratedFiles, `"restore_pending":true,"restore_pending_kind":"rearm_refused"`)

	require.Equal(t, "old", string(mustRead2(t, base, dest)))
	require.Equal(t, "foreign-bytes", string(mustRead2(t, base, backup)))

	repo.fail = nil
	healed, err = NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, healed)
	require.Equal(t, "old", string(mustRead2(t, base, dest)))
	require.Equal(t, "foreign-bytes", string(mustRead2(t, base, backup)), "the retry never removes the occupant")
	require.Empty(t, w19Journal(t, baseRepo, op.ID).Replacements)
}

func TestReplacementSweepPendingKindW19_RetryPendingRearmRefusedConsumptionFailureKeepsKinds(t *testing.T) {
	base := afero.NewMemMapFs()
	baseRepo := newP3OpRepo()
	ctx := context.Background()
	dir := "/out/W19K-RPR-CFAIL"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(base, backup, []byte("foreign-bytes"), 0o644))
	op := w19PendingSweepRow(t, baseRepo, "W19K-RPR-CFAIL", dest, backup, true, models.RestorePendingKindRearmRefused)

	consumeErr := errors.New("w19k pending consumption wedged")
	repo := &w18TxFailRepo{p3OpRepo: baseRepo, fail: map[int]error{2: consumeErr}}

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	sweeper := NewReplacementSweeper(base, repo)
	require.False(t, sweeper.retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
	require.Equal(t, 3, repo.calls, "auth read + failed consumption + marker re-persist, nothing else")

	gf := w19Journal(t, baseRepo, op.ID)
	require.Len(t, gf.Replacements, 1)
	require.Equal(t, models.RestorePendingKindRearmRefused, gf.Replacements[0].PendingKind(),
		"the durable rearm-refused marker survives")
	fallbackKind, ok := sweeper.pendingRemovalKind(sweepSlash(backup))
	require.True(t, ok)
	require.Equal(t, models.RestorePendingKindRearmRefused, fallbackKind,
		"the in-process fallback remembers the rearm-refused kind too")

	out := logs.String()
	require.Contains(t, out, consumeErr.Error())
	require.Contains(t, out, "rearm-refused pending consumption failed")
	require.Equal(t, "old", string(mustRead2(t, base, dest)))
	require.Equal(t, "foreign-bytes", string(mustRead2(t, base, backup)), "the occupant is never touched")
	entries, rdErr := afero.ReadDir(base, dir)
	require.NoError(t, rdErr)
	for _, e := range entries {
		require.NotContains(t, e.Name(), rearmStagingSuffix+".", "no staged re-arm copy: nothing was removed, so no compensation ran")
	}
}

func TestReplacementSweepPendingKindW19_RetryPendingRearmRefusedConsumptionFailureMarkerFailureKeepsAll(t *testing.T) {
	base := afero.NewMemMapFs()
	baseRepo := newP3OpRepo()
	ctx := context.Background()
	dir := "/out/W19K-RPR-TRIPLE"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexB
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(base, backup, []byte("foreign-bytes"), 0o644))
	op := w19PendingSweepRow(t, baseRepo, "W19K-RPR-TRIPLE", dest, backup, true, models.RestorePendingKindRearmRefused)

	consumeErr := errors.New("w19k pending consumption wedged")
	repo := &w18MalformedCallRepo{p3OpRepo: baseRepo, brokeAt: 3, fail: map[int]error{2: consumeErr}}

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	sweeper := NewReplacementSweeper(base, repo)
	require.False(t, sweeper.retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
	require.Equal(t, 3, repo.calls, "auth read + failed consumption + failed marker re-persist")

	gf := w19Journal(t, baseRepo, op.ID)
	require.Len(t, gf.Replacements, 1)
	require.Equal(t, models.RestorePendingKindRearmRefused, gf.Replacements[0].PendingKind(),
		"the durable marker survives the failed re-persist")
	fallbackKind, ok := sweeper.pendingRemovalKind(sweepSlash(backup))
	require.True(t, ok)
	require.Equal(t, models.RestorePendingKindRearmRefused, fallbackKind)

	out := logs.String()
	require.Contains(t, out, consumeErr.Error())
	require.Contains(t, out, "restore-pending persistence failed")
	require.Contains(t, out, "unowned backup name untouched")
	require.Equal(t, "old", string(mustRead2(t, base, dest)))
	require.Equal(t, "foreign-bytes", string(mustRead2(t, base, backup)), "the occupant survives the triple failure")
}

func TestReplacementSweepPendingKindW19_DestAbsentRearmRefusedRetainedUntouched(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()
	dir := "/out/W19K-NODEST"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(dir, 0o755))
	writeSweepFile(t, base, backup, "foreign-bytes", time.Hour)
	op := w19PendingSweepRow(t, repo, "W19K-NODEST", dest, backup, true, models.RestorePendingKindRearmRefused)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	healed, err := NewReplacementSweeper(base, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, healed, "nothing heals: the only candidate is an unowned name")

	require.Contains(t, logs.String(), "rearm-refused restore-pending")
	_, statErr := base.Stat(dest)
	require.ErrorIs(t, statErr, os.ErrNotExist, "no restore happens FROM the occupant")
	require.Equal(t, "foreign-bytes", string(mustRead2(t, base, backup)), "the occupant is untouched")
	gf := w19Journal(t, repo, op.ID)
	require.Len(t, gf.Replacements, 1, "the journal record is retained for manual recovery")
	require.Equal(t, models.RestorePendingKindRearmRefused, gf.Replacements[0].PendingKind())
}

func TestReplacementSweepPendingKindW19_ConsumedEntryKeepsRearmRefusedOccupant(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()
	dir := "/out/W19K-GONE"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(base, backup, []byte("foreign-bytes"), 0o644))
	op := &models.BatchFileOperation{
		BatchJobID: "job-w19k-sweep", MovieID: "W19K-GONE", OriginalPath: "/src/w19k-gone.mkv",
		OperationType:  models.OperationTypeUpdate,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{dir}}),
		RevertStatus:   models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))

	sweeper := NewReplacementSweeper(base, repo)
	sweeper.rememberPendingRemovalKind(sweepSlash(backup), models.RestorePendingKindRearmRefused)

	require.True(t, sweeper.retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
	require.Equal(t, "foreign-bytes", string(mustRead2(t, base, backup)),
		"the consumed-journal racing-sweeper never deletes a name the fallback calls unowned")
	require.False(t, sweeper.hasPendingRemoval(sweepSlash(backup)), "the moot fallback is forgotten")
}

func TestReplacementSweepPendingKindW19_RememberedKindNeverDowngrades(t *testing.T) {
	sweeper := &ReplacementSweeper{}
	sweeper.rememberPendingRemovalKind("/w19k-mem", models.RestorePendingKindRearmRefused)
	sweeper.rememberPendingRemoval("/w19k-mem")
	kind, ok := sweeper.pendingRemovalKind("/w19k-mem")
	require.True(t, ok)
	require.Equal(t, models.RestorePendingKindRearmRefused, kind, "clean memory must not downgrade the refusal memory")

	sweeper.rememberPendingRemoval("/w19k-mem-clean")
	kind, ok = sweeper.pendingRemovalKind("/w19k-mem-clean")
	require.True(t, ok)
	require.Equal(t, models.RestorePendingKindClean, kind)
	require.True(t, sweeper.hasPendingRemoval("/w19k-mem-clean"))
	sweeper.forgetPendingRemoval("/w19k-mem-clean")
	require.False(t, sweeper.hasPendingRemoval("/w19k-mem-clean"))
}

func swapBusyAcquireProvenanceUnavailable(t *testing.T) {
	t.Helper()
	prev := acquireReplacementBusyExFn
	acquireReplacementBusyExFn = func(_ afero.Fs, _ string) (func(), string, error) {
		return func() {}, "", nil
	}
	t.Cleanup(func() { acquireReplacementBusyExFn = prev })
}

func TestSweepOneW56_BusyTokenProvenanceUnavailableRefusesClaim(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dest, backup := seedCrashWindow(t, base, repo, "job-w56-prov", "PRV-001", "/w56-prov", p3HexA)

	swapBusyAcquireProvenanceUnavailable(t)

	sweeper := NewReplacementSweeper(base, repo)
	idx, err := sweeper.index(context.Background())
	require.NoError(t, err)
	info, err := base.Stat(backup)
	require.NoError(t, err)

	require.Equal(t, 0, sweeper.sweepOne(context.Background(), idx, "/w56-prov", info),
		"provenance unavailable refuses to record the claim — the entry is kept")

	markerExists, _ := afero.Exists(base, filepath.ToSlash(fsutil.ReplacementBusyPath(dest)))
	require.False(t, markerExists, "the refusal precedes the marker record — no busy marker was created")
	require.Equal(t, "original-PRV-001", string(mustRead2(t, base, backup)), "the backup is byte-intact")
	destExists, _ := afero.Exists(base, dest)
	require.False(t, destExists, "nothing was published")
	entries := requireLedgerReplacements(t, repo, op.ID)
	require.Len(t, entries, 1)
	require.False(t, entries[0].RestorePending, "the entry keeps its armed classification")
	require.False(t, sweeper.hasPendingRemoval(sweepSlash(backup)), "no in-process pending removal was recorded")
}

func TestSweepW56_RearmRefusedPendingBusyTokenProvenanceUnavailableRefusesClaim(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dest, backup := w46SeedCrashWindow(t, base, repo, "job-w56-regp", "RGP-001", "/w56-regp", "poster.jpg", p3HexA)
	writeSweepFile(t, base, dest, "new", time.Hour)
	require.NoError(t, base.Remove(backup))
	require.NoError(t, markReplacementEntryRestorePendingKind(context.Background(), repo, op.ID, sweepSlash(backup), models.RestorePendingKindRearmRefused))

	swapBusyAcquireProvenanceUnavailable(t)

	sweeper := NewReplacementSweeper(base, repo)
	idx, err := sweeper.index(context.Background())
	require.NoError(t, err)
	require.Len(t, idx.refusedPendings, 1)
	entry := idx.refusedPendings[0]

	require.Equal(t, 0, sweeper.consumeRearmRefusedPending(context.Background(), idx, entry),
		"provenance unavailable refuses to record the claim — the rearm-refused pending is kept")

	markerExists, _ := afero.Exists(base, filepath.ToSlash(fsutil.ReplacementBusyPath(dest)))
	require.False(t, markerExists, "no busy marker was claimed")
	require.Equal(t, "new", string(mustRead2(t, base, dest)), "the certified destination is untouched")
	entries := requireLedgerReplacements(t, repo, op.ID)
	require.Len(t, entries, 1)
	require.Equal(t, models.RestorePendingKindRearmRefused, entries[0].PendingKind(), "classification preserved")
}

func w29RearmRefusedRow(t *testing.T, repo *p3OpRepo, movieID, dest string) (*models.BatchFileOperation, string) {
	t.Helper()
	backup := dest + ".dlbak." + p3HexA
	op := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: movieID, OriginalPath: "/src/" + movieID + ".mkv",
		OperationType: models.OperationTypeUpdate,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{
			Destination: dest, Backup: backup, DestSeq: 1,
			RestorePending: true, RestorePendingKind: models.RestorePendingKindRearmRefused,
		}}}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(context.Background(), op))
	return op, backup
}

func w29RowEntry(t *testing.T, repo *p3OpRepo, opID uint) []models.ReplacementEntry {
	t.Helper()
	row, err := repo.FindByID(context.Background(), opID)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	return gf.Replacements
}

func TestSweepW29_RearmRefusedConsumptionFailureKeepsEntryLive(t *testing.T) {
	fs := afero.NewMemMapFs()
	baseRepo := newP3OpRepo()
	repo := &failingUpdateRepo{p3OpRepo: baseRepo, updateErr: errors.New("w29 journal wedged")}
	ctx := context.Background()
	dest := "/out/W29-CONSUMEFAIL/poster.jpg"
	require.NoError(t, fs.MkdirAll("/out/W29-CONSUMEFAIL", 0o755))
	writeSweepFile(t, fs, dest, "restored", 0)
	op, backup := w29RearmRefusedRow(t, baseRepo, "W29-CONSUMEFAIL", dest)

	var logs bytes.Buffer
	restore := logging.SetOutput(&logs)
	defer restore()

	healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, healed)

	entries := w29RowEntry(t, baseRepo, op.ID)
	require.Len(t, entries, 1, "the entry stays live for a later retry")
	require.True(t, entries[0].RestorePending)
	require.Equal(t, models.RestorePendingKindRearmRefused, entries[0].PendingKind())
	require.Contains(t, logs.String(), "kept", "the failure path warns")
	require.Equal(t, "restored", string(mustRead2(t, fs, dest)))
	_, serr := fs.Stat(backup)
	require.ErrorIs(t, serr, os.ErrNotExist)

	repo.updateErr = nil
	healed, err = NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, healed)
	require.Empty(t, w29RowEntry(t, baseRepo, op.ID))
}

var _ database.BatchFileOperationRepositoryInterface = (*failingUpdateRepo)(nil)

func TestSweepW33_StalePendingOwnerConsumedEntryOrphanRetains(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()
	dir := "/out/W33-BELTCONSUMED"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	writeSweepFile(t, fs, dest, "restored", 0)
	writeSweepFile(t, fs, backup, "planted-foreign", 0)

	op := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "W33-BELTCONSUMED", OriginalPath: "/src/w33-beltconsumed.mkv",
		OperationType: models.OperationTypeUpdate,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{
			Destination: dest, Backup: backup, DestSeq: 1, RestorePending: true,
		}}}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))
	require.NoError(t, repo.UpdateJournalInTx(ctx, op.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		return consumeSweepJournalEntry(current, sweepSlash(backup))
	}))
	require.Empty(t, w29RowEntry(t, repo, op.ID), "the live ledger no longer journals the backup")

	var logs bytes.Buffer
	restore := logging.SetOutput(&logs)
	defer restore()

	got := NewReplacementSweeper(fs, repo).restoreAndConsume(ctx, op, backup, dest, sweepSlash(backup), nil)
	require.False(t, got, "stale-snapshot authorization alone never cleans up")
	require.Equal(t, "planted-foreign", string(mustRead2(t, fs, backup)), "the occupant survives untouched")
	require.Equal(t, "restored", string(mustRead2(t, fs, dest)))
	require.Contains(t, logs.String(), "no journal entry proves ownership")
}

func TestSweepW33_StalePendingOwnerRowUnreadableRetained(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()
	dir := "/out/W33-BELTGONE"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	writeSweepFile(t, fs, dest, "restored", 0)
	writeSweepFile(t, fs, backup, "planted-foreign", 0)
	stale := &models.BatchFileOperation{
		ID: 77, RevertStatus: models.RevertStatusApplied,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{
			Destination: dest, Backup: backup, DestSeq: 1, RestorePending: true,
		}}}),
	}

	var logs bytes.Buffer
	restore := logging.SetOutput(&logs)
	defer restore()

	got := NewReplacementSweeper(fs, repo).restoreAndConsume(ctx, stale, backup, dest, sweepSlash(backup), nil)
	require.False(t, got)
	require.Contains(t, logs.String(), "owner row unreadable before cleanup authorization")
	require.Equal(t, "planted-foreign", string(mustRead2(t, fs, backup)))
	require.Equal(t, "restored", string(mustRead2(t, fs, dest)))
}

func newW36QuarMovePlantFS(base afero.Fs, plant *string, data *[]byte) *hookFS {
	armed := false
	return &hookFS{
		Fs: base,
		onRename: func(oldname, newname string) error {
			err := base.Rename(oldname, newname)
			if err == nil && !armed && strings.Contains(newname, backupQuarantineSuffix) && !strings.Contains(oldname, backupQuarantineSuffix) {
				armed = true
				if werr := afero.WriteFile(base, *plant, *data, 0o644); werr != nil {
					return werr
				}
			}
			return err
		},
	}
}

func newW36DestGatePlantFS(base afero.Fs, dest string, destErr error, plant string, data []byte) *hookLstaterFS {
	armed := false
	return &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			onRename: func(oldname, newname string) error {
				err := base.Rename(oldname, newname)
				if err == nil && strings.Contains(newname, backupQuarantineSuffix) && !strings.Contains(oldname, backupQuarantineSuffix) {
					armed = true
					if werr := afero.WriteFile(base, plant, data, 0o644); werr != nil {
						return werr
					}
				}
				return err
			},
		},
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

func TestSweepW36_ArmedLegFailedMoveBackMarksRearmRefused(t *testing.T) {
	base := afero.NewOsFs()
	repo := newP3OpRepo()
	var plant string
	plantBytes := []byte("foreign claimant at the journaled name")
	plantFs := newW36QuarMovePlantFS(base, &plant, &plantBytes)
	op, dest, backup := w25SweepCrashOpInDir(t, plantFs, repo, t.TempDir(), "W36A", []byte("original bytes"), "stamped")
	plant = backup

	w32ScriptRestoredDestSeam(t, true, false)

	healed, err := NewReplacementSweeper(plantFs, repo).Sweep(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, healed)
	entries := w25JournalEntries(t, repo, op.ID)
	require.Len(t, entries, 1, "the live entry is retained, never consumed")
	require.True(t, entries[0].RestorePending)
	require.Equal(t, models.RestorePendingKindRearmRefused, entries[0].PendingKind(),
		"the unowned journaled name routes the durable marker journal-only")
	require.Equal(t, "foreign claimant at the journaled name", string(mustRead2(t, base, backup)),
		"the claimant keeps the journaled name byte-intact")
	names := w26DirQuarNames(t, base, filepath.Dir(backup))
	require.Len(t, names, 1, "the verified bytes stay recoverable at the quarantine name")
	require.Equal(t, "original bytes", string(mustRead2(t, base, filepath.Join(filepath.Dir(backup), names[0]))))
	require.Equal(t, "original bytes", string(mustRead2(t, base, dest)),
		"the restored destination is never removed")
}

func TestSweepW36_ArmedLegFailedMoveBackMarkerPersistFailureKeepsArmed(t *testing.T) {
	base := afero.NewOsFs()
	baseRepo := newP3OpRepo()
	repo, _ := newFailNthJournalTxRepo(baseRepo, 3, errors.New("w36 marker persist wedged"))
	var plant string
	plantBytes := []byte("foreign claimant at the journaled name")
	plantFs := newW36QuarMovePlantFS(base, &plant, &plantBytes)
	op, dest, backup := w25SweepCrashOpInDir(t, plantFs, baseRepo, t.TempDir(), "W36B", []byte("original bytes"), "stamped")
	plant = backup

	w32ScriptRestoredDestSeam(t, true, false)

	sweeper := NewReplacementSweeper(plantFs, repo)
	healed, err := sweeper.Sweep(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, healed)
	entries := w25JournalEntries(t, baseRepo, op.ID)
	require.Len(t, entries, 1)
	require.False(t, entries[0].RestorePending,
		"the durable entry stays ARMED — the disarm never committed")
	kind, ok := sweeper.pendingRemovalKind(sweepSlash(backup))
	require.True(t, ok)
	require.Equal(t, models.RestorePendingKindRearmRefused, kind,
		"the in-process memory still routes retries journal-only")
	require.Equal(t, "foreign claimant at the journaled name", string(mustRead2(t, base, backup)))
	require.Len(t, w26DirQuarNames(t, base, filepath.Dir(backup)), 1)
	require.Equal(t, "original bytes", string(mustRead2(t, base, dest)))
}

func TestSweepW36_AlreadyConsumedLegFailedMoveBackSurfacesOnly(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()
	dest := "/out/W36C/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll("/out/W36C", config.DirPerm))
	writeSweepFile(t, base, backup, "old", 1)
	row := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "W36C", OriginalPath: "/src/w36c.mkv",
		OperationType:  models.OperationTypeUpdate,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/out/W36C"}}),
		RevertStatus:   models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, row))
	info, err := base.Stat(backup)
	require.NoError(t, err)
	idx := &replacementLedgerIndex{journaled: map[string]*models.BatchFileOperation{sweepSlash(backup): row}}

	plant := backup
	plantBytes := []byte("foreign claimant at the journaled name")
	plantFs := newW36QuarMovePlantFS(base, &plant, &plantBytes)
	w32ScriptRestoredDestSeam(t, true, false)

	got := NewReplacementSweeper(plantFs, repo).sweepOne(ctx, idx, "/out/W36C", info)
	require.Equal(t, 0, got, "nothing consumed, nothing healed")
	require.Equal(t, "foreign claimant at the journaled name", string(mustRead2(t, base, backup)),
		"the claimant keeps the name — no live entry authorizes anything else")
	names := w26DirQuarNames(t, base, "/out/W36C")
	require.Len(t, names, 1)
	require.Equal(t, "old", string(mustRead2(t, base, "/out/W36C/"+names[0])),
		"the verified bytes stay recoverable at the quarantine name")
	require.Equal(t, "old", string(mustRead2(t, base, dest)), "the restored destination stays")
}

func TestSweepW36_LegacyPendingFailedMoveBackSurfacesOnly(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()
	dest := "/out/W36L/dest.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll("/out/W36L", config.DirPerm))
	require.NoError(t, afero.WriteFile(base, dest, []byte("old"), config.FilePerm))
	require.NoError(t, afero.WriteFile(base, backup, []byte("old"), config.FilePerm))
	row := &models.BatchFileOperation{
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/out/W36L"}}),
		RevertStatus:   models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, row))

	fs := newW36DestGatePlantFS(base, dest, errors.New("dest lookup wedged post-quarantine"), backup, []byte("foreign claimant at the journaled name"))
	got := NewReplacementSweeper(fs, repo).retryPendingRemoval(ctx, row.ID, backup, dest, sweepSlash(backup))
	require.False(t, got)
	require.Equal(t, "foreign claimant at the journaled name", string(mustRead2(t, base, backup)))
	names := w26DirQuarNames(t, base, "/out/W36L")
	require.Len(t, names, 1)
	require.Equal(t, "old", string(mustRead2(t, base, "/out/W36L/"+names[0])))
	require.Equal(t, "old", string(mustRead2(t, base, dest)), "the destination is untouched")
}

func TestSweepW36_DurablePendingFailedMoveBackUpgradesKind(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()
	dest := "/out/W36D/dest.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll("/out/W36D", config.DirPerm))
	require.NoError(t, afero.WriteFile(base, dest, []byte("old"), config.FilePerm))
	require.NoError(t, afero.WriteFile(base, backup, []byte("old"), config.FilePerm))
	op := &models.BatchFileOperation{
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Replacements: []models.ReplacementEntry{{Destination: dest, Backup: backup, RestorePending: true}},
		}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))

	fs := newW36DestGatePlantFS(base, dest, errors.New("dest lookup wedged post-quarantine"), backup, []byte("foreign claimant at the journaled name"))
	sweeper := NewReplacementSweeper(fs, repo)
	got := sweeper.retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup))
	require.False(t, got)
	entries := w25JournalEntries(t, repo, op.ID)
	require.Len(t, entries, 1)
	require.True(t, entries[0].RestorePending)
	require.Equal(t, models.RestorePendingKindRearmRefused, entries[0].PendingKind(),
		"the durable marker upgrades to the journal-only kind")
	kind, ok := sweeper.pendingRemovalKind(sweepSlash(backup))
	require.True(t, ok)
	require.Equal(t, models.RestorePendingKindRearmRefused, kind)
	require.Equal(t, "foreign claimant at the journaled name", string(mustRead2(t, base, backup)))
	require.Len(t, w26DirQuarNames(t, base, "/out/W36D"), 1)
}

func TestSweepW36_DurablePendingFailedMoveBackPersistFailureKeepsCleanDurable(t *testing.T) {
	base := afero.NewMemMapFs()
	baseRepo := newP3OpRepo()
	repo, _ := newFailNthJournalTxRepo(baseRepo, 2, errors.New("w36 marker persist wedged"))
	ctx := context.Background()
	dest := "/out/W36F/dest.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll("/out/W36F", config.DirPerm))
	require.NoError(t, afero.WriteFile(base, dest, []byte("old"), config.FilePerm))
	require.NoError(t, afero.WriteFile(base, backup, []byte("old"), config.FilePerm))
	op := &models.BatchFileOperation{
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Replacements: []models.ReplacementEntry{{Destination: dest, Backup: backup, RestorePending: true}},
		}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))

	fs := newW36DestGatePlantFS(base, dest, errors.New("dest lookup wedged post-quarantine"), backup, []byte("foreign claimant at the journaled name"))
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
	require.Equal(t, "foreign claimant at the journaled name", string(mustRead2(t, base, backup)))
	require.Len(t, w26DirQuarNames(t, base, "/out/W36F"), 1)
}

func TestRestoreReplacementJournalW36_FailedMoveBackMarkerPersistFailureKeepsArmed(t *testing.T) {
	base := afero.NewOsFs()
	baseRepo := newP3OpRepo()
	calls := 0
	persistErr := errors.New("w36 marker persist wedged")
	repo := &hookJournalRepo{
		BatchFileOperationRepositoryInterface: baseRepo,
		onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
			calls++
			if calls == 1 {
				return persistErr
			}
			return baseRepo.UpdateJournalInTx(ctx, id, fn)
		},
	}
	var plant string
	plantBytes := []byte("foreign claimant at the journaled name")
	plantFs := newW36QuarMovePlantFS(base, &plant, &plantBytes)
	op, dest, backup := w25ArmedOpInDir(t, plantFs, baseRepo, t.TempDir(), "W36P", []byte("new poster"), []byte("original poster"), "stamped")
	plant = backup

	w32ScriptRestoredDestSeam(t, true, false)

	_, err := NewReverter(plantFs, repo).restoreReplacementJournal(context.Background(), op)
	require.Error(t, err)
	require.Contains(t, err.Error(), "verified move-back failed")
	entries := w25JournalEntries(t, baseRepo, op.ID)
	require.Len(t, entries, 1)
	require.False(t, entries[0].RestorePending,
		"the durable entry stays ARMED — the disarm never committed")
	require.Equal(t, "foreign claimant at the journaled name", string(mustRead2(t, base, backup)))
	require.Len(t, w26DirQuarNames(t, base, filepath.Dir(backup)), 1)
	require.Equal(t, "original poster", string(mustRead2(t, base, dest)))
}

func TestMain(m *testing.M) {
	prevGrace := sweepReclaimReleaseGrace
	prevGracePoll := sweepReclaimReleasePoll
	prevAdmitGrace := sweepReclaimAdmitGrace
	prevAdmitPoll := sweepReclaimAdmitPoll
	sweepReclaimReleaseGrace = 50 * time.Millisecond
	sweepReclaimReleasePoll = time.Millisecond
	sweepReclaimAdmitGrace = 20 * time.Millisecond
	sweepReclaimAdmitPoll = time.Millisecond
	defer func() {
		sweepReclaimReleaseGrace = prevGrace
		sweepReclaimReleasePoll = prevGracePoll
		sweepReclaimAdmitGrace = prevAdmitGrace
		sweepReclaimAdmitPoll = prevAdmitPoll
	}()
	os.Exit(m.Run())
}

type w51ParkFs struct {
	afero.Fs
	destSlash string
	n         int
	entered   chan struct{}
	release   chan struct{}
	once      sync.Once
	mu        sync.Mutex
	count     int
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
	defer l.mu.Unlock()
	l.phases = append(l.phases, phase)
	l.epochs = append(l.epochs, epoch)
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
	require.True(t, reclaimAbandonedSweepBusyMarker(dest), "the abandoned claim reclaims")
	require.True(t, claim.isRevoked(), "the reclaim flipped the revocation flag before the releases")
	untrack()
	return claim
}

func TestSweepBusyClaimW51_RevocationOrdering(t *testing.T) {
	ledger := newSweepBusyClaimLedger()
	dest := "/w51-unit/poster.jpg"

	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()
	rec1, untrack1 := ledger.record(ctxA, nil, dest, "", func() {})
	ctxB, cancelB := context.WithCancel(context.Background())
	var releaseObservedRevoked bool
	var rec2 *sweepBusyMarkerClaim
	rec2, untrack2 := ledger.record(ctxB, nil, dest, "", func() { releaseObservedRevoked = rec2.isRevoked() })

	require.Positive(t, rec1.epoch, "claims carry a ledger-issued epoch")
	require.Greater(t, rec2.epoch, rec1.epoch, "claim epochs are monotonic across records")

	require.False(t, ledger.reclaim(dest), "a live sweep's record is never reclaimed")
	require.False(t, rec2.isRevoked(), "a live claim is never revoked")

	cancelB()
	require.True(t, ledger.reclaim(dest))
	require.True(t, rec2.isRevoked(), "the reclaim set the revocation flag")
	require.True(t, releaseObservedRevoked,
		"the recorded release observed the flag already set — revoke strictly precedes the releases")
	require.False(t, rec1.isRevoked(), "the superseded record's flag is untouched by the newer claim's reclaim")
	require.False(t, ledger.reclaim(dest), "a reclaimed record is gone — double reclaim refuses")

	log := swapRevokeLog(t)
	require.True(t, rec2.abandonIfRevoked("test surface", "backup", dest))
	require.Equal(t, []string{"test surface"}, log.phases)
	require.Equal(t, []uint64{rec2.epoch}, log.epochs)
	require.False(t, rec1.abandonIfRevoked("test surface", "backup", dest), "an unrevoked claim passes every gate")
	var nilClaim *sweepBusyMarkerClaim
	require.False(t, nilClaim.abandonIfRevoked("test surface", "backup", dest),
		"the nil-claim direct-caller posture is never revoked")

	untrack1()
	untrack2()
	require.False(t, ledger.reclaim(dest))
}

func TestSweepW51_StrandedResumeAfterRevokeStopsAtPublishGate(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dest, backup := seedCrashWindow(t, base, repo, "job-w51-resume", "RSM-001", "/w51-resume", p3HexA)

	log := swapRevokeLog(t)
	fs := &w51ParkFs{Fs: base, destSlash: dest, n: 1, entered: make(chan struct{}), release: make(chan struct{})}
	sweeper := NewReplacementSweeper(fs, repo)
	idx, err := sweeper.index(context.Background())
	require.NoError(t, err)
	info, err := base.Stat(backup)
	require.NoError(t, err)

	sweepCtx, cancelSweep := context.WithCancel(context.Background())
	healed := make(chan int, 1)
	go func() { healed <- sweeper.sweepOne(sweepCtx, idx, "/w51-resume", info) }()
	<-fs.entered

	cancelSweep()
	require.True(t, reclaimAbandonedSweepBusyMarker(dest), "the continued revert reclaims the stranded claim")
	markerExists, err := afero.Exists(base, filepath.ToSlash(fsutil.ReplacementBusyPath(dest)))
	require.NoError(t, err)
	require.False(t, markerExists, "wave-55: the reclaim took the marker aside — the reverter re-acquires it under its own token")

	close(fs.release)
	require.Equal(t, 0, <-healed, "a revoked claim heals nothing")

	require.Equal(t, []string{"destination publish"}, log.phases, "the publish gate caught the revoked claim")
	require.Len(t, log.epochs, 1)
	require.Positive(t, log.epochs[0], "the gate reported the claim's ledger epoch")
	destExists, err := afero.Exists(base, dest)
	require.NoError(t, err)
	require.False(t, destExists, "zero further mutations: the revoked worker never published")
	require.Equal(t, "original-RSM-001", string(mustRead2(t, base, backup)), "the backup stays byte-intact")
	entries := requireLedgerReplacements(t, repo, op.ID)
	require.Len(t, entries, 1, "the journal stays — no consumption, no pending persist")
	require.False(t, entries[0].RestorePending, "the entry keeps its armed pre-mutation classification")
	markerExists, err = afero.Exists(base, filepath.ToSlash(fsutil.ReplacementBusyPath(dest)))
	require.NoError(t, err)
	require.False(t, markerExists, "the stranded goroutine's deferred releases were once-guard no-ops")

	restored, err := NewReverter(base, repo).restoreReplacementJournal(context.Background(), op)
	require.NoError(t, err, "the reverter continues after the gate-stop")
	require.True(t, restored[dest])
	require.Equal(t, "original-RSM-001", string(mustRead2(t, base, dest)))
	backupExists, err := afero.Exists(base, backup)
	require.NoError(t, err)
	require.False(t, backupExists)
	require.Empty(t, requireLedgerReplacements(t, repo, op.ID))
}

func TestSweepW51_CommitBeforeReclaimFlopsToCompletedConsume(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	dest1 := "/w51-flop/a/poster.jpg"
	backup1 := dest1 + ".dlbak." + p3HexA
	dest2 := "/w51-flop/b/poster.jpg"
	backup2 := dest2 + ".dlbak." + p3HexB
	require.NoError(t, base.MkdirAll("/w51-flop/a", 0o755))
	require.NoError(t, base.MkdirAll("/w51-flop/b", 0o755))
	writeSweepFile(t, base, backup1, "old-one", time.Hour)
	writeSweepFile(t, base, dest2, "new-two", time.Hour)
	writeSweepFile(t, base, backup2, "old-two", time.Hour)

	raw, err := json.Marshal(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{
		{Destination: dest1, Backup: backup1, DestSeq: 1},
		{Destination: dest2, Backup: backup2, DestSeq: 2},
	}})
	require.NoError(t, err)
	op := &models.BatchFileOperation{
		BatchJobID: "job-w51-flop", MovieID: "FLP-001", OriginalPath: "/src/FLP-001.mkv",
		OperationType: models.OperationTypeUpdate, GeneratedFiles: string(raw),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(context.Background(), op))

	log := swapRevokeLog(t)
	fs := &w51ParkFs{Fs: base, destSlash: dest1, n: 1, entered: make(chan struct{}), release: make(chan struct{})}
	sweeper := NewReplacementSweeper(fs, repo)
	idx, err := sweeper.index(context.Background())
	require.NoError(t, err)
	info, err := base.Stat(backup1)
	require.NoError(t, err)

	sweepCtx, cancelSweep := context.WithCancel(context.Background())
	healed := make(chan int, 1)
	go func() { healed <- sweeper.sweepOne(sweepCtx, idx, "/w51-flop/a", info) }()
	<-fs.entered

	cancelSweep()
	close(fs.release)
	require.Equal(t, 1, <-healed, "worker resumes with its claim never revoked and completes the heal")

	require.Empty(t, log.phases, "no gate ever fired — the commit landed before any revocation")
	require.Equal(t, "old-one", string(mustRead2(t, base, dest1)), "the crash window healed")
	backup1Exists, err := afero.Exists(base, backup1)
	require.NoError(t, err)
	require.False(t, backup1Exists, "the worker consumed its backup")
	require.False(t, reclaimAbandonedSweepBusyMarker(dest1),
		"the completed worker untracked its claim — nothing is reclaimable")

	restored, err := NewReverter(base, repo).restoreReplacementJournal(context.Background(), op)
	require.NoError(t, err)
	require.False(t, restored[dest1], "the consumed entry is skipped — the completed-consume flop re-publishes nothing")
	require.True(t, restored[dest2], "the remaining live entry still reverts")
	require.Equal(t, "old-one", string(mustRead2(t, base, dest1)), "the worker's restored bytes stand untouched — nothing wiped or re-published")
	require.Equal(t, "old-two", string(mustRead2(t, base, dest2)))
	require.Empty(t, requireLedgerReplacements(t, repo, op.ID))
}

func TestSweepW51_StrandedResumeAfterRevokeStopsAtRemovalUnit(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dest, backup := seedCrashWindow(t, base, repo, "job-w51-rmunit", "RMU-001", "/w51-rmunit", p3HexA)

	log := swapRevokeLog(t)
	sweeper := NewReplacementSweeper(base, repo)
	idx, err := sweeper.index(context.Background())
	require.NoError(t, err)
	info, err := base.Stat(backup)
	require.NoError(t, err)

	entered := make(chan struct{})
	release := make(chan struct{})
	prev := restoredDestStillOurs
	var once sync.Once
	restoredDestStillOurs = func(fsys afero.Fs, d string, id restoredDestIdentity) bool {
		once.Do(func() { close(entered) })
		<-release
		return prev(fsys, d, id)
	}
	t.Cleanup(func() { restoredDestStillOurs = prev })

	sweepCtx, cancelSweep := context.WithCancel(context.Background())
	healed := make(chan int, 1)
	go func() { healed <- sweeper.sweepOne(sweepCtx, idx, "/w51-rmunit", info) }()
	<-entered

	cancelSweep()
	require.True(t, reclaimAbandonedSweepBusyMarker(dest))
	close(release)
	require.Equal(t, 0, <-healed, "a revoked claim heals nothing")

	require.Equal(t, []string{"backup removal and journal consumption"}, log.phases,
		"the removal-unit entry gate caught the revoked claim")
	require.Equal(t, "original-RMU-001", string(mustRead2(t, base, dest)),
		"the publish completed BEFORE revocation and is left in place")
	require.Equal(t, "original-RMU-001", string(mustRead2(t, base, backup)), "the backup was never quarantined or unlinked")
	entries := requireLedgerReplacements(t, repo, op.ID)
	require.Len(t, entries, 1)
	require.False(t, entries[0].RestorePending, "armed classification preserved — journal never clobbered half-mutated")

	restored, err := NewReverter(base, repo).restoreReplacementJournal(context.Background(), op)
	require.NoError(t, err)
	require.True(t, restored[dest])
	require.Equal(t, "original-RMU-001", string(mustRead2(t, base, dest)))
	require.Empty(t, requireLedgerReplacements(t, repo, op.ID))
}

func TestSweepW51_RevokedPendingCleanupAbandons(t *testing.T) {
	ctx := context.Background()

	t.Run("orphan-shaped cleanup keeps bytes and fallback memory", func(t *testing.T) {
		base := afero.NewMemMapFs()
		repo := newP3OpRepo()
		dest := "/w51-pend-a/poster.jpg"
		backup := dest + ".dlbak." + p3HexA
		require.NoError(t, base.MkdirAll("/w51-pend-a", 0o755))
		writeSweepFile(t, base, dest, "new", time.Hour)
		writeSweepFile(t, base, backup, "old", time.Hour)
		raw, err := json.Marshal(models.GeneratedFilesJSON{})
		require.NoError(t, err)
		row := &models.BatchFileOperation{
			BatchJobID: "job-w51-pend-a", MovieID: "PND-001", OriginalPath: "/src/PND-001.mkv",
			OperationType: models.OperationTypeUpdate, GeneratedFiles: string(raw),
			RevertStatus: models.RevertStatusApplied,
		}
		require.NoError(t, repo.Create(ctx, row))

		sweeper := NewReplacementSweeper(base, repo)
		sweeper.rememberPendingRemoval(sweepSlash(backup))
		claim := w51ReclaimedClaim(t, dest)

		log := swapRevokeLog(t)
		require.False(t, sweeper.retryPendingRemovalClaimed(ctx, row.ID, backup, dest, sweepSlash(backup), claim),
			"the orphan-shaped pending cleanup abandons once its claim was reclaimed")
		require.Equal(t, []string{"unowned pending-entry backup cleanup"}, log.phases)
		require.True(t, sweeper.hasPendingRemoval(sweepSlash(backup)), "the fallback memory is never dropped by the abandon")
		require.Equal(t, "old", string(mustRead2(t, base, backup)), "the backup stays byte-intact")
		require.Empty(t, requireLedgerReplacements(t, repo, row.ID), "no journal record was touched")
	})

	t.Run("clean pending entry keeps marker and bytes", func(t *testing.T) {
		base := afero.NewMemMapFs()
		repo := newP3OpRepo()
		op, dest, backup := w46SeedCrashWindow(t, base, repo, "job-w51-pend-c", "PND-002", "/w51-pend-c", "poster.jpg", p3HexA)
		writeSweepFile(t, base, dest, "new", time.Hour)
		require.NoError(t, markReplacementEntryRestorePendingKind(ctx, repo, op.ID, sweepSlash(backup), models.RestorePendingKindClean))

		sweeper := NewReplacementSweeper(base, repo)
		claim := w51ReclaimedClaim(t, dest)

		require.False(t, sweeper.retryPendingRemovalClaimed(ctx, op.ID, backup, dest, sweepSlash(backup), claim))
		entries := requireLedgerReplacements(t, repo, op.ID)
		require.Len(t, entries, 1, "the entry is never consumed under revocation")
		require.True(t, entries[0].RestorePending)
		require.Equal(t, models.RestorePendingKindClean, entries[0].PendingKind(), "the durable clean kind is untouched")
		require.Equal(t, "original-PND-002", string(mustRead2(t, base, backup)), "the backup removal never started")
		require.Equal(t, "new", string(mustRead2(t, base, dest)))
	})

}

func TestSweepW51_RevokedOrphanPublishAbandons(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	require.NoError(t, base.MkdirAll("/w51-orph", 0o755))
	dest := "/w51-orph/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	writeSweepFile(t, base, backup, "orphan-bytes", time.Hour)

	log := swapRevokeLog(t)
	fs := &w51ParkFs{Fs: base, destSlash: dest, n: 1, entered: make(chan struct{}), release: make(chan struct{})}
	sweeper := NewReplacementSweeper(fs, repo)
	idx, err := sweeper.index(context.Background())
	require.NoError(t, err)
	info, err := base.Stat(backup)
	require.NoError(t, err)

	sweepCtx, cancelSweep := context.WithCancel(context.Background())
	healed := make(chan int, 1)
	go func() { healed <- sweeper.sweepOne(sweepCtx, idx, "/w51-orph", info) }()
	<-fs.entered

	cancelSweep()
	require.True(t, reclaimAbandonedSweepBusyMarker(dest))
	close(fs.release)
	require.Equal(t, 0, <-healed, "the revoked orphan publish heals nothing")

	require.Equal(t, []string{"orphan destination publish"}, log.phases)
	destExists, err := afero.Exists(base, dest)
	require.NoError(t, err)
	require.False(t, destExists, "no restore published after revocation")
	require.Equal(t, "orphan-bytes", string(mustRead2(t, base, backup)), "the unjournaled marker file stays byte-intact")

	liveIdx, err := sweeper.index(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, sweeper.sweepOne(context.Background(), liveIdx, "/w51-orph", info),
		"a live sweep restores the orphan crash window")
	require.Equal(t, "orphan-bytes", string(mustRead2(t, base, dest)))
}

type w52StageRepo struct {
	*p3OpRepo
	onCall func(n int)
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
	sweepCtx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	claim, untrack := recordSweepBusyClaim(sweepCtx, nil, dest, "", func() {})
	t.Cleanup(untrack)
	reclaim := func() {
		cancel()
		require.True(t, reclaimAbandonedSweepBusyMarker(dest), "the abandoned claim reclaims")
		require.True(t, claim.isRevoked(), "reclaim revokes before the releases")
	}
	return claim, cancel, reclaim
}

func w52Row(t *testing.T, repo *p3OpRepo, id uint) *models.BatchFileOperation {
	t.Helper()
	row, err := repo.FindByID(context.Background(), id)
	require.NoError(t, err)
	return row
}

func TestSweepOneW52_LedgerSeesClaimDuringDestLockWait(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dest, backup := seedCrashWindow(t, base, repo, "job-w52-reg", "REG-001", "/w52-reg", p3HexA)

	holdRelease := fsutil.SharedDestLocks().Acquire(dest)
	sweeper := NewReplacementSweeper(base, repo)
	idx, err := sweeper.index(context.Background())
	require.NoError(t, err)
	info, err := base.Stat(backup)
	require.NoError(t, err)

	log := swapRevokeLog(t)
	sweepCtx, cancelSweep := context.WithCancel(context.Background())
	healed := make(chan int, 1)
	go func() { healed <- sweeper.sweepOne(sweepCtx, idx, "/w52-reg", info) }()

	require.Eventually(t, func() bool {
		exists, err := afero.Exists(base, filepath.ToSlash(fsutil.ReplacementBusyPath(dest)))
		return err == nil && exists
	}, 5*time.Second, 5*time.Millisecond, "the worker claimed the busy marker (it now waits on the held dest lock)")
	cancelSweep()
	require.Eventually(t, func() bool { return reclaimAbandonedSweepBusyMarker(dest) },
		5*time.Second, 5*time.Millisecond,
		"the ledger consult sees the claim DURING the dest-lock wait — register-before-wait")
	markerExists, err := afero.Exists(base, filepath.ToSlash(fsutil.ReplacementBusyPath(dest)))
	require.NoError(t, err)
	require.False(t, markerExists, "wave-55: the reclaim took the marker aside — the reverter re-acquires it under its own token")

	holdRelease()
	require.Equal(t, 0, <-healed, "a claim reclaimed during the wait abandons immediately")
	require.Equal(t, []string{"destination lock acquisition"}, log.phases)
	require.Equal(t, "original-REG-001", string(mustRead2(t, base, backup)), "byte-intact — no stage ever ran")
	destExists, err := afero.Exists(base, dest)
	require.NoError(t, err)
	require.False(t, destExists, "zero mutations: nothing published")
	entries := requireLedgerReplacements(t, repo, op.ID)
	require.Len(t, entries, 1)
	require.False(t, entries[0].RestorePending, "the entry keeps its armed classification")
	require.False(t, sweeper.hasPendingRemoval(sweepSlash(backup)))
	freeRelease := fsutil.SharedDestLocks().Acquire(dest)
	freeRelease()

	liveIdx, err := sweeper.index(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, sweeper.sweepOne(context.Background(), liveIdx, "/w52-reg", info))
	require.Equal(t, "original-REG-001", string(mustRead2(t, base, dest)))
	require.Empty(t, requireLedgerReplacements(t, repo, op.ID))
}

func TestSweepW52_RearmRefusedPendingRegistersBeforeDestLockWait(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dest, backup := w46SeedCrashWindow(t, base, repo, "job-w52-regp", "RGP-001", "/w52-regp", "poster.jpg", p3HexA)
	writeSweepFile(t, base, dest, "new", time.Hour)
	require.NoError(t, base.Remove(backup))
	require.NoError(t, markReplacementEntryRestorePendingKind(context.Background(), repo, op.ID, sweepSlash(backup), models.RestorePendingKindRearmRefused))

	sweeper := NewReplacementSweeper(base, repo)
	idx, err := sweeper.index(context.Background())
	require.NoError(t, err)
	require.Len(t, idx.refusedPendings, 1)
	entry := idx.refusedPendings[0]

	holdRelease := fsutil.SharedDestLocks().Acquire(dest)
	log := swapRevokeLog(t)
	sweepCtx, cancelSweep := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- sweeper.consumeRearmRefusedPending(sweepCtx, idx, entry) }()

	require.Eventually(t, func() bool {
		exists, err := afero.Exists(base, filepath.ToSlash(fsutil.ReplacementBusyPath(dest)))
		return err == nil && exists
	}, 5*time.Second, 5*time.Millisecond, "the ledger-leg worker claimed the marker and waits on the dest lock")
	cancelSweep()
	require.Eventually(t, func() bool { return reclaimAbandonedSweepBusyMarker(dest) },
		5*time.Second, 5*time.Millisecond, "the ledger-leg claim is visible during its dest-lock wait")
	holdRelease()
	require.Equal(t, 0, <-done)
	require.Equal(t, []string{"destination lock acquisition"}, log.phases)
	entries := requireLedgerReplacements(t, repo, op.ID)
	require.Len(t, entries, 1)
	require.Equal(t, models.RestorePendingKindRearmRefused, entries[0].PendingKind(), "classification preserved")
	require.Equal(t, "new", string(mustRead2(t, base, dest)))

	liveIdx, err := sweeper.index(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, sweeper.consumeRearmRefusedPending(context.Background(), liveIdx, entry))
	require.Empty(t, requireLedgerReplacements(t, repo, op.ID))
}

func TestSweepW52_JournalTxFailureGateSkipsRestoreUndo(t *testing.T) {
	base := afero.NewMemMapFs()
	inner := newP3OpRepo()
	op, dest, backup := seedCrashWindow(t, base, inner, "job-w52-e1", "EJ1-001", "/w52-e1", p3HexA)
	repo := &w52StageRepo{p3OpRepo: inner, fail: map[int]error{2: errors.New("w52 journal read wedged")}}
	sweeper := NewReplacementSweeper(base, repo)
	claim, _, reclaim := w52LiveClaim(t, filepath.ToSlash(dest))
	repo.onCall = func(n int) {
		if n == 2 {
			reclaim()
		}
	}

	log := swapRevokeLog(t)
	require.False(t, sweeper.restoreAndConsume(context.Background(), w52Row(t, inner, op.ID), backup, dest, sweepSlash(backup), claim))
	require.Equal(t, []string{"journal-read failure compensation (restore undo)"}, log.phases)
	require.Equal(t, "original-EJ1-001", string(mustRead2(t, base, dest)),
		"the completed publish stands — the revoked claim never undid it")
	require.Equal(t, "original-EJ1-001", string(mustRead2(t, base, backup)), "the backup was never touched")
	entries := requireLedgerReplacements(t, inner, op.ID)
	require.Len(t, entries, 1)
	require.False(t, entries[0].RestorePending, "armed classification preserved")

	restored, err := NewReverter(base, inner).restoreReplacementJournal(context.Background(), w52Row(t, inner, op.ID))
	require.NoError(t, err, "the reclaiming arbitration converges the armed shape")
	require.True(t, restored[dest])
	require.Empty(t, requireLedgerReplacements(t, inner, op.ID))
}

func TestSweepW52_ConsumedEntryQuarantineGate(t *testing.T) {
	base := afero.NewMemMapFs()
	inner := newP3OpRepo()
	op, dest, backup := seedCrashWindow(t, base, inner, "job-w52-b1", "BQ1-001", "/w52-b1", p3HexA)
	require.NoError(t, inner.UpdateJournalInTx(context.Background(), op.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		return consumeSweepJournalEntry(current, sweepSlash(backup))
	}))
	repo := &w52StageRepo{p3OpRepo: inner}
	sweeper := NewReplacementSweeper(base, repo)
	claim, _, reclaim := w52LiveClaim(t, filepath.ToSlash(dest))
	repo.onCall = func(n int) {
		if n == 2 {
			reclaim()
		}
	}

	log := swapRevokeLog(t)
	require.False(t, sweeper.restoreAndConsume(context.Background(), w52Row(t, inner, op.ID), backup, dest, sweepSlash(backup), claim))
	require.Equal(t, []string{"consumed-entry backup quarantine removal"}, log.phases)
	require.Equal(t, "original-BQ1-001", string(mustRead2(t, base, dest)), "the completed publish stands")
	require.Equal(t, "original-BQ1-001", string(mustRead2(t, base, backup)), "no quarantine arm ever moved the backup")
	require.Empty(t, requireLedgerReplacements(t, inner, op.ID), "the consumed journal stays consumed")
	require.Empty(t, w26DirQuarNames(t, base, "/w52-b1"), "no quarantine sibling was ever claimed")
}

func TestSweepW52_ArmedEntryQuarantineGate(t *testing.T) {
	base := afero.NewMemMapFs()
	inner := newP3OpRepo()
	op, dest, backup := seedCrashWindow(t, base, inner, "job-w52-b2", "BQ2-001", "/w52-b2", p3HexA)
	repo := &w52StageRepo{p3OpRepo: inner}
	sweeper := NewReplacementSweeper(base, repo)
	claim, _, reclaim := w52LiveClaim(t, filepath.ToSlash(dest))
	repo.onCall = func(n int) {
		if n == 2 {
			reclaim()
		}
	}

	log := swapRevokeLog(t)
	require.False(t, sweeper.restoreAndConsume(context.Background(), w52Row(t, inner, op.ID), backup, dest, sweepSlash(backup), claim))
	require.Equal(t, []string{"armed-entry backup quarantine removal"}, log.phases)
	require.Equal(t, "original-BQ2-001", string(mustRead2(t, base, dest)), "publish completed pre-revocation")
	require.Equal(t, "original-BQ2-001", string(mustRead2(t, base, backup)), "the backup keeps its journaled name")
	entries := requireLedgerReplacements(t, inner, op.ID)
	require.Len(t, entries, 1)
	require.False(t, entries[0].RestorePending)

	restored, err := NewReverter(base, inner).restoreReplacementJournal(context.Background(), w52Row(t, inner, op.ID))
	require.NoError(t, err)
	require.True(t, restored[dest])
	require.Empty(t, requireLedgerReplacements(t, inner, op.ID))
}

func TestSweepW52_DivergencePersistGate(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dest, backup := seedCrashWindow(t, base, repo, "job-w52-c1", "CVR-001", "/w52-c1", p3HexA)
	sweeper := NewReplacementSweeper(base, repo)
	claim, _, reclaim := w52LiveClaim(t, filepath.ToSlash(dest))

	prev := restoredDestStillOurs
	calls := 0
	restoredDestStillOurs = func(fsys afero.Fs, d string, id restoredDestIdentity) bool {
		calls++
		if calls == 2 {
			require.NoError(t, afero.WriteFile(base, backup, []byte("foreign claimant at the journaled name"), 0o644))
			reclaim()
			return false
		}
		return prev(fsys, d, id)
	}
	t.Cleanup(func() { restoredDestStillOurs = prev })

	log := swapRevokeLog(t)
	require.False(t, sweeper.restoreAndConsume(context.Background(), w52Row(t, repo, op.ID), backup, dest, sweepSlash(backup), claim))
	require.Equal(t, []string{"divergence recovery restore-pending persist"}, log.phases)
	entries := requireLedgerReplacements(t, repo, op.ID)
	require.Len(t, entries, 1)
	require.False(t, entries[0].RestorePending, "armed classification preserved — the persist never ran")
	require.False(t, sweeper.hasPendingRemoval(sweepSlash(backup)), "the in-process fallback was never set")
	require.Equal(t, "foreign claimant at the journaled name", string(mustRead2(t, base, backup)),
		"the failed move-back leaves the foreign occupant byte-intact")
	quar := w26DirQuarNames(t, base, "/w52-c1")
	require.Len(t, quar, 1, "the verified bytes stay recoverable at the quarantine name")
	require.Equal(t, "original-CVR-001", string(mustRead2(t, base, "/w52-c1/"+quar[0])))
}

func TestSweepW52_RemovalFailurePersistGate(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dest, backup := seedCrashWindow(t, base, repo, "job-w52-c2", "RMF-001", "/w52-c2", p3HexA)
	require.NoError(t, base.MkdirAll("/w52-c2f", 0o755))
	writeSweepFile(t, base, "/w52-c2f/foreign.bin", "a-much-longer-foreign-answer-object", time.Hour)
	foreignInfo, err := base.Stat("/w52-c2f/foreign.bin")
	require.NoError(t, err)
	claim, _, reclaim := w52LiveClaim(t, filepath.ToSlash(dest))
	fs := &w32QuarFs{Fs: base}
	fs.lstat = func(call int, name string) (os.FileInfo, error) {
		if call == 2 {
			reclaim()
			return foreignInfo, nil
		}
		return w32RestoreReadsReal(fs)(call, name)
	}
	sweeper := NewReplacementSweeper(fs, repo)

	log := swapRevokeLog(t)
	require.False(t, sweeper.restoreAndConsume(context.Background(), w52Row(t, repo, op.ID), backup, dest, sweepSlash(backup), claim))
	require.Equal(t, []string{"removal-failure pending persist"}, log.phases)
	entries := requireLedgerReplacements(t, repo, op.ID)
	require.Len(t, entries, 1)
	require.False(t, entries[0].RestorePending, "armed classification preserved — no marker persists")
	require.False(t, sweeper.hasPendingRemoval(sweepSlash(backup)))
	require.Equal(t, "original-RMF-001", string(mustRead2(t, base, backup)),
		"the verified object moved back onto the journaled name — the scripted refusal never unlinked it")
	require.Equal(t, "original-RMF-001", string(mustRead2(t, base, dest)), "the publish stands untouched")
	require.Empty(t, w26DirQuarNames(t, base, "/w52-c2"))
}

func TestSweepW52_ConsumptionGateRestagePersistFailure(t *testing.T) {
	base := afero.NewMemMapFs()
	inner := newP3OpRepo()
	op, dest, backup := seedCrashWindow(t, base, inner, "job-w52-df", "CSF-001", "/w52-df", p3HexA)
	repo := &w52StageRepo{p3OpRepo: inner, fail: map[int]error{3: errors.New("w52 persist wedged")}}
	sweeper := NewReplacementSweeper(base, repo)
	claim, _, reclaim := w52LiveClaim(t, filepath.ToSlash(dest))

	prev := restoredDestStillOurs
	calls := 0
	restoredDestStillOurs = func(fsys afero.Fs, d string, id restoredDestIdentity) bool {
		calls++
		if calls == 2 {
			reclaim()
		}
		return prev(fsys, d, id)
	}
	t.Cleanup(func() { restoredDestStillOurs = prev })

	log := swapRevokeLog(t)
	require.False(t, sweeper.restoreAndConsume(context.Background(), w52Row(t, inner, op.ID), backup, dest, sweepSlash(backup), claim))
	require.Equal(t, []string{"journal consumption"}, log.phases)
	entries := requireLedgerReplacements(t, inner, op.ID)
	require.Len(t, entries, 1)
	require.False(t, entries[0].RestorePending, "the doomed durable persist leaves the armed entry standing")
	kind, ok := sweeper.pendingRemovalKind(sweepSlash(backup))
	require.True(t, ok)
	require.Equal(t, models.RestorePendingKindRearmRefused, kind, "the in-process restage still landed")
	require.Equal(t, "original-CSF-001", string(mustRead2(t, base, dest)))
}

func TestSweepW52_ConsumptionFailureRestagePersistFailure(t *testing.T) {
	base := afero.NewMemMapFs()
	inner := newP3OpRepo()
	op, dest, backup := seedCrashWindow(t, base, inner, "job-w52-e2f", "CNF-001", "/w52-e2f", p3HexA)
	repo := &w52StageRepo{p3OpRepo: inner, fail: map[int]error{
		3: errors.New("w52 consumption wedged"),
		4: errors.New("w52 persist wedged"),
	}}
	sweeper := NewReplacementSweeper(base, repo)
	claim, _, reclaim := w52LiveClaim(t, filepath.ToSlash(dest))
	repo.onCall = func(n int) {
		if n == 3 {
			reclaim()
		}
	}

	log := swapRevokeLog(t)
	require.False(t, sweeper.restoreAndConsume(context.Background(), w52Row(t, inner, op.ID), backup, dest, sweepSlash(backup), claim))
	require.Equal(t, []string{"consumption failure compensation (re-arm)"}, log.phases)
	entries := requireLedgerReplacements(t, inner, op.ID)
	require.Len(t, entries, 1)
	require.False(t, entries[0].RestorePending, "double failure: armed entry stands (the accepted wave-19 resting shape)")
	kind, ok := sweeper.pendingRemovalKind(sweepSlash(backup))
	require.True(t, ok)
	require.Equal(t, models.RestorePendingKindRearmRefused, kind)
	backupExists, err := afero.Exists(base, backup)
	require.NoError(t, err)
	require.False(t, backupExists, "no re-arm publish even when the restage persist fails")
	require.Equal(t, "original-CNF-001", string(mustRead2(t, base, dest)))
}

func TestSweepW52_PostRearmUndoGate(t *testing.T) {
	base := afero.NewMemMapFs()
	inner := newP3OpRepo()
	op, dest, backup := seedCrashWindow(t, base, inner, "job-w52-e3", "CNU-001", "/w52-e3", p3HexA)
	repo := &w52StageRepo{p3OpRepo: inner, fail: map[int]error{3: errors.New("w52 consumption wedged")}}
	sweeper := NewReplacementSweeper(base, repo)
	claim, _, reclaim := w52LiveClaim(t, filepath.ToSlash(dest))

	prev := restoredDestStillOurs
	calls := 0
	restoredDestStillOurs = func(fsys afero.Fs, d string, id restoredDestIdentity) bool {
		calls++
		if calls == 3 {
			reclaim()
			return true
		}
		return prev(fsys, d, id)
	}
	t.Cleanup(func() { restoredDestStillOurs = prev })

	log := swapRevokeLog(t)
	require.False(t, sweeper.restoreAndConsume(context.Background(), w52Row(t, inner, op.ID), backup, dest, sweepSlash(backup), claim))
	require.Equal(t, []string{"consumption failure compensation (restore undo)"}, log.phases)
	require.Equal(t, "original-CNU-001", string(mustRead2(t, base, backup)), "the live re-arm landed before the revocation")
	require.Equal(t, "original-CNU-001", string(mustRead2(t, base, dest)), "the undo unlink never ran")
	entries := requireLedgerReplacements(t, inner, op.ID)
	require.Len(t, entries, 1)
	require.False(t, entries[0].RestorePending, "armed retry shape — classification unchanged")
	require.False(t, sweeper.hasPendingRemoval(sweepSlash(backup)))

	restored, err := NewReverter(base, inner).restoreReplacementJournal(context.Background(), w52Row(t, inner, op.ID))
	require.NoError(t, err, "the reclaiming arbitration re-runs the armed unit and converges")
	require.True(t, restored[dest])
	require.Empty(t, requireLedgerReplacements(t, inner, op.ID))
}

func TestSweepW52_RearmRefusedRepersistGate(t *testing.T) {
	base := afero.NewMemMapFs()
	inner := newP3OpRepo()
	op, dest, backup := w46SeedCrashWindow(t, base, inner, "job-w52-pv", "PVT-001", "/w52-pv", "poster.jpg", p3HexA)
	writeSweepFile(t, base, dest, "new", time.Hour)
	require.NoError(t, base.Remove(backup))
	require.NoError(t, markReplacementEntryRestorePendingKind(context.Background(), inner, op.ID, sweepSlash(backup), models.RestorePendingKindRearmRefused))
	repo := &w52StageRepo{p3OpRepo: inner, fail: map[int]error{2: errors.New("w52 consumption wedged")}}
	sweeper := NewReplacementSweeper(base, repo)
	claim, _, reclaim := w52LiveClaim(t, filepath.ToSlash(dest))
	repo.onCall = func(n int) {
		if n == 2 {
			reclaim()
		}
	}

	log := swapRevokeLog(t)
	require.False(t, sweeper.retryPendingRemovalClaimed(context.Background(), op.ID, backup, dest, sweepSlash(backup), claim))
	require.Equal(t, []string{"rearm-refused pending re-persist"}, log.phases)
	entries := requireLedgerReplacements(t, inner, op.ID)
	require.Len(t, entries, 1)
	require.Equal(t, models.RestorePendingKindRearmRefused, entries[0].PendingKind(), "the durable marker stands unchanged")
	require.False(t, sweeper.hasPendingRemoval(sweepSlash(backup)), "the in-process re-persist never ran")
	require.Equal(t, "new", string(mustRead2(t, base, dest)))
}

func TestSweepW52_CleanPendingQuarantineGate(t *testing.T) {
	base := afero.NewMemMapFs()
	inner := newP3OpRepo()
	op, dest, backup := w46SeedCrashWindow(t, base, inner, "job-w52-pq", "PQG-001", "/w52-pq", "poster.jpg", p3HexA)
	writeSweepFile(t, base, dest, "new", time.Hour)
	require.NoError(t, markReplacementEntryRestorePendingKind(context.Background(), inner, op.ID, sweepSlash(backup), models.RestorePendingKindClean))
	claim, _, reclaim := w52LiveClaim(t, filepath.ToSlash(dest))
	fs := &w52LstatStageFs{Fs: base, match: filepath.ToSlash(backup), stage: reclaim}
	sweeper := NewReplacementSweeper(fs, inner)

	log := swapRevokeLog(t)
	require.False(t, sweeper.retryPendingRemovalClaimed(context.Background(), op.ID, backup, dest, sweepSlash(backup), claim))
	require.Equal(t, []string{"clean pending backup quarantine removal"}, log.phases)
	require.Equal(t, "original-PQG-001", string(mustRead2(t, base, backup)), "the quarantine arms never moved the backup")
	entries := requireLedgerReplacements(t, inner, op.ID)
	require.Len(t, entries, 1)
	require.Equal(t, models.RestorePendingKindClean, entries[0].PendingKind(), "the clean marker stands unchanged")
	require.Empty(t, w26DirQuarNames(t, base, "/w52-pq"))
}

func TestSweepW52_CleanPendingConsumptionGate(t *testing.T) {
	base := afero.NewMemMapFs()
	inner := newP3OpRepo()
	op, dest, backup := w46SeedCrashWindow(t, base, inner, "job-w52-pd", "PDG-001", "/w52-pd", "poster.jpg", p3HexA)
	writeSweepFile(t, base, dest, "new", time.Hour)
	require.NoError(t, markReplacementEntryRestorePendingKind(context.Background(), inner, op.ID, sweepSlash(backup), models.RestorePendingKindClean))
	claim, _, reclaim := w52LiveClaim(t, filepath.ToSlash(dest))
	fs := &w52LstatStageFs{Fs: base, match: filepath.ToSlash(dest), stage: reclaim}
	sweeper := NewReplacementSweeper(fs, inner)

	log := swapRevokeLog(t)
	require.False(t, sweeper.retryPendingRemovalClaimed(context.Background(), op.ID, backup, dest, sweepSlash(backup), claim))
	require.Equal(t, []string{"clean pending journal consumption"}, log.phases)
	backupExists, err := afero.Exists(base, backup)
	require.NoError(t, err)
	require.False(t, backupExists, "the live removal stage completed — never compensated")
	entries := requireLedgerReplacements(t, inner, op.ID)
	require.Len(t, entries, 1)
	require.Equal(t, models.RestorePendingKindClean, entries[0].PendingKind(), "the durable clean marker remains the retry authorization")

	require.True(t, sweeper.retryPendingRemovalClaimed(context.Background(), op.ID, backup, dest, sweepSlash(backup), nil),
		"the resting shape converges (nil-claim legacy posture)")
	require.Empty(t, requireLedgerReplacements(t, inner, op.ID))
}

func TestSweepW52_CleanPendingRearmGate(t *testing.T) {
	base := afero.NewMemMapFs()
	inner := newP3OpRepo()
	op, dest, backup := w46SeedCrashWindow(t, base, inner, "job-w52-pe", "PEG-001", "/w52-pe", "poster.jpg", p3HexA)
	writeSweepFile(t, base, dest, "new", time.Hour)
	require.NoError(t, markReplacementEntryRestorePendingKind(context.Background(), inner, op.ID, sweepSlash(backup), models.RestorePendingKindClean))
	repo := &w52StageRepo{p3OpRepo: inner, fail: map[int]error{2: errors.New("w52 consumption wedged")}}
	sweeper := NewReplacementSweeper(base, repo)
	claim, _, reclaim := w52LiveClaim(t, filepath.ToSlash(dest))
	repo.onCall = func(n int) {
		if n == 2 {
			reclaim()
		}
	}

	log := swapRevokeLog(t)
	require.False(t, sweeper.retryPendingRemovalClaimed(context.Background(), op.ID, backup, dest, sweepSlash(backup), claim))
	require.Equal(t, []string{"clean pending consumption compensation (re-arm)"}, log.phases)
	backupExists, err := afero.Exists(base, backup)
	require.NoError(t, err)
	require.False(t, backupExists, "no re-arm publish — the absent name stays absent")
	entries := requireLedgerReplacements(t, inner, op.ID)
	require.Len(t, entries, 1)
	require.Equal(t, models.RestorePendingKindClean, entries[0].PendingKind())
	require.False(t, sweeper.hasPendingRemoval(sweepSlash(backup)))
}

func TestSweepW52_CleanPendingDivergencePersistGate(t *testing.T) {
	base := afero.NewMemMapFs()
	inner := newP3OpRepo()
	op, dest, backup := w46SeedCrashWindow(t, base, inner, "job-w52-pc", "PCG-001", "/w52-pc", "poster.jpg", p3HexA)
	require.NoError(t, markReplacementEntryRestorePendingKind(context.Background(), inner, op.ID, sweepSlash(backup), models.RestorePendingKindClean))
	claim, _, reclaim := w52LiveClaim(t, filepath.ToSlash(dest))
	fs := &w52LstatStageFs{Fs: base, match: filepath.ToSlash(dest), stage: func() {
		require.NoError(t, afero.WriteFile(base, backup, []byte("foreign claimant at the journaled name"), 0o644))
		reclaim()
	}}
	sweeper := NewReplacementSweeper(fs, inner)

	log := swapRevokeLog(t)
	require.False(t, sweeper.retryPendingRemovalClaimed(context.Background(), op.ID, backup, dest, sweepSlash(backup), claim))
	require.Equal(t, []string{"clean pending divergence marker persist"}, log.phases)
	entries := requireLedgerReplacements(t, inner, op.ID)
	require.Len(t, entries, 1)
	require.Equal(t, models.RestorePendingKindClean, entries[0].PendingKind(), "the clean marker stands unchanged")
	require.False(t, sweeper.hasPendingRemoval(sweepSlash(backup)))
	require.Equal(t, "foreign claimant at the journaled name", string(mustRead2(t, base, backup)),
		"the no-replace move-back refusal left the occupant byte-intact")
	quar := w26DirQuarNames(t, base, "/w52-pc")
	require.Len(t, quar, 1)
	require.Equal(t, "original-PCG-001", string(mustRead2(t, base, "/w52-pc/"+quar[0])),
		"the verified bytes stay recoverable at the quarantine name")
}

func TestSweepW52_CleanPendingRemovalFailurePersistGate(t *testing.T) {
	base := afero.NewMemMapFs()
	inner := newP3OpRepo()
	op, dest, backup := w46SeedCrashWindow(t, base, inner, "job-w52-pr", "PRG-001", "/w52-pr", "poster.jpg", p3HexA)
	writeSweepFile(t, base, dest, "new", time.Hour)
	require.NoError(t, markReplacementEntryRestorePendingKind(context.Background(), inner, op.ID, sweepSlash(backup), models.RestorePendingKindClean))
	require.NoError(t, base.MkdirAll("/w52-prf", 0o755))
	writeSweepFile(t, base, "/w52-prf/foreign.bin", "a-much-longer-foreign-answer-object", time.Hour)
	foreignInfo, err := base.Stat("/w52-prf/foreign.bin")
	require.NoError(t, err)
	claim, _, reclaim := w52LiveClaim(t, filepath.ToSlash(dest))
	fs := &w32QuarFs{Fs: base}
	fs.lstat = func(call int, name string) (os.FileInfo, error) {
		if call == 2 {
			reclaim()
			return foreignInfo, nil
		}
		return w32RestoreReadsReal(fs)(call, name)
	}
	sweeper := NewReplacementSweeper(fs, inner)

	log := swapRevokeLog(t)
	require.False(t, sweeper.retryPendingRemovalClaimed(context.Background(), op.ID, backup, dest, sweepSlash(backup), claim))
	require.Equal(t, []string{"clean pending removal-failure marker persist"}, log.phases)
	entries := requireLedgerReplacements(t, inner, op.ID)
	require.Len(t, entries, 1)
	require.Equal(t, models.RestorePendingKindClean, entries[0].PendingKind())
	require.False(t, sweeper.hasPendingRemoval(sweepSlash(backup)))
	require.Equal(t, "original-PRG-001", string(mustRead2(t, base, backup)),
		"the verified object moved back onto the journaled name — the scripted refusal never unlinked it")
	require.Empty(t, w26DirQuarNames(t, base, "/w52-pr"))
}

func seedCrashWindow(t *testing.T, fs afero.Fs, repo *p3OpRepo, jobID, movieID, dir, hexTag string) (*models.BatchFileOperation, string, string) {
	t.Helper()
	dest := filepath.ToSlash(filepath.Join(dir, "poster.jpg"))
	backup := dest + ".dlbak." + hexTag
	require.NoError(t, fs.MkdirAll(filepath.FromSlash(dir), 0o755))
	writeSweepFile(t, fs, backup, "original-"+movieID, time.Hour)
	op := journalRow(t, repo, jobID, movieID, dest, backup, 1, models.RevertStatusApplied)
	return op, dest, backup
}

func requireLedgerReplacements(t *testing.T, repo *p3OpRepo, id uint) []models.ReplacementEntry {
	t.Helper()
	row, err := repo.FindByID(context.Background(), id)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	return gf.Replacements
}

func TestSweepDirs_SkipsUnreadableAndDuplicateDirs(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dest, backup := seedCrashWindow(t, fs, repo, "job-1", "DUP-001", "/dup", p3HexA)
	require.NoError(t, fs.MkdirAll("/dup/subdir", 0o755))
	writeSweepFile(t, fs, "/dup/plain.txt", "keep", time.Hour)

	healed, err := NewReplacementSweeper(fs, repo).SweepDirs(context.Background(),
		[]string{"/missing-dir", "/dup", "/dup/"})
	require.NoError(t, err)
	require.Equal(t, 1, healed, "unreadable dirs skip silently; duplicate dirs scan once")
	require.Equal(t, "original-DUP-001", string(mustRead2(t, fs, dest)))
	exists, err := afero.Exists(fs, backup)
	require.NoError(t, err)
	require.False(t, exists)
	require.Empty(t, requireLedgerReplacements(t, repo, op.ID))
	require.Equal(t, "keep", string(mustRead2(t, fs, "/dup/plain.txt")), "non-marker files untouched")
	subExists, err := afero.DirExists(fs, "/dup/subdir")
	require.NoError(t, err)
	require.True(t, subExists, "subdirectories untouched")
}

func TestSweep_CanceledCtxReturnsBeforeTheScan(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	_, _, backup := seedCrashWindow(t, fs, repo, "job-1", "PRE-001", "/pre-cancel", p3HexA)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 0, healed)
	exists, ferr := afero.Exists(fs, backup)
	require.NoError(t, ferr)
	require.True(t, exists)
}

func TestSweepDirs_CancellationBetweenDirsStopsSweep(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	_, destA, _ := seedCrashWindow(t, base, repo, "job-1", "MID-A", "/mid-a", p3HexA)
	_, destB, backupB := seedCrashWindow(t, base, repo, "job-1", "MID-B", "/mid-b", p3HexB)

	ctx, cancel := context.WithCancel(context.Background())
	fs := &w46CancelOnFirstTouchFs{Fs: base, cancel: cancel,
		trigger: map[string]bool{filepath.ToSlash(fsutil.ReplacementBusyPath(destA)): true}}
	healed, err := NewReplacementSweeper(fs, repo).SweepDirs(ctx, []string{"/mid-a", "/mid-b"})
	require.ErrorIs(t, err, context.Canceled, "cancellation between dirs ends the sweep with progress reported")
	require.Equal(t, 1, healed, "the first dir healed before the deadline landed")
	require.Equal(t, "original-MID-A", string(mustRead2(t, base, destA)))
	destBExists, ferr := afero.Exists(base, destB)
	require.NoError(t, ferr)
	require.False(t, destBExists, "the second dir was never scanned")
	backupBExists, ferr := afero.Exists(base, backupB)
	require.NoError(t, ferr)
	require.True(t, backupBExists)
}

func TestSweep_CancellationBetweenDirsStopsFullSweep(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	_, destA, _ := seedCrashWindow(t, base, repo, "job-1", "SWC-A", "/sweep-a", p3HexA)
	_, destB, backupB := seedCrashWindow(t, base, repo, "job-1", "SWC-B", "/sweep-b", p3HexB)

	ctx, cancel := context.WithCancel(context.Background())
	fs := &w46CancelOnFirstTouchFs{Fs: base, cancel: cancel, trigger: map[string]bool{
		filepath.ToSlash(fsutil.ReplacementBusyPath(destA)): true,
		filepath.ToSlash(fsutil.ReplacementBusyPath(destB)): true,
	}}
	healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.ErrorIs(t, err, context.Canceled, "the full sweep honors cancellation between directories")
	require.Equal(t, 1, healed, "the in-flight directory completes; the sweep stops before the next one")
	_, destAErr := fs.Stat(destA)
	_, destBErr := fs.Stat(destB)
	aHealed := destAErr == nil
	backupBExists, ferr := afero.Exists(base, backupB)
	require.NoError(t, ferr)
	if aHealed {
		require.Equal(t, "original-SWC-A", string(mustRead2(t, base, destA)), "healing completed before the deadline landed")
		require.True(t, backupBExists, "the not-yet-scanned directory is untouched")
	} else {
		require.True(t, errors.Is(destAErr, afero.ErrFileNotFound), "the not-yet-scanned directory is untouched")
		require.NoError(t, destBErr, "healing completed before the deadline landed on B")
		require.Equal(t, "original-SWC-B", string(mustRead2(t, base, destB)), "B's heal restored the original bytes")
		require.False(t, backupBExists, "B's backup consumed by the completed heal")
	}
}

func TestSweepDestinations_CancellationBetweenGroupsStopsSweep(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	opA, destA, _ := seedCrashWindow(t, base, repo, "job-1", "DSC-A", "/dsc-a", p3HexA)
	opB, destB, backupB := seedCrashWindow(t, base, repo, "job-1", "DSC-B", "/dsc-b", p3HexB)
	_ = opA
	_ = opB

	ctx, cancel := context.WithCancel(context.Background())
	fs := &w46CancelOnFirstTouchFs{Fs: base, cancel: cancel,
		trigger: map[string]bool{filepath.ToSlash(fsutil.ReplacementBusyPath(destA)): true}}
	healed, err := NewReplacementSweeper(fs, repo).SweepDestinations(ctx, []string{destA, destB})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, healed)
	require.Equal(t, "original-DSC-A", string(mustRead2(t, base, destA)))
	backupBExists, ferr := afero.Exists(base, backupB)
	require.NoError(t, ferr)
	require.True(t, backupBExists)
}

func TestSweepRootsOnStartupWithContext(t *testing.T) {
	t.Run("heals only the given roots and reports progress", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		repo := newP3OpRepo()
		op, dest, _ := seedCrashWindow(t, fs, repo, "job-1", "SRS-001", "/scoped", p3HexA)
		_, outDest, outBackup := seedCrashWindow(t, fs, repo, "job-2", "SRS-002", "/unscoped", p3HexB)

		SweepRootsOnStartupWithContext(context.Background(), fs, repo, []string{"/scoped"})

		require.Equal(t, "original-SRS-001", string(mustRead2(t, fs, dest)))
		require.Empty(t, requireLedgerReplacements(t, repo, op.ID))
		outDestExists, err := afero.Exists(fs, outDest)
		require.NoError(t, err)
		require.False(t, outDestExists)
		outBackupExists, err := afero.Exists(fs, outBackup)
		require.NoError(t, err)
		require.True(t, outBackupExists)
	})

	t.Run("zero-heal run logs nothing extra", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		repo := newP3OpRepo()
		SweepRootsOnStartupWithContext(context.Background(), fs, repo, []string{"/nothing"})
	})

	t.Run("canceled context logs and continues", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		repo := newP3OpRepo()
		_, _, backup := seedCrashWindow(t, fs, repo, "job-1", "SRC-001", "/src-cancel", p3HexA)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		SweepRootsOnStartupWithContext(ctx, fs, repo, []string{"/src-cancel"})
		exists, err := afero.Exists(fs, backup)
		require.NoError(t, err)
		require.True(t, exists, "a canceled scoped sweep must not consume anything")
	})
}

func TestOperationSweepRoots(t *testing.T) {
	dirName := func(p string) string { return filepath.Dir(p) }

	opFull := models.BatchFileOperation{
		BatchJobID:      "job-1",
		MovieID:         "FULL-001",
		OriginalPath:    "/src/full-001.mkv",
		NewPath:         "/dst/full-001/full-001.mkv",
		NFOPath:         "/dst/full-001/full-001.nfo",
		OriginalDirPath: "/src/original-dir",
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Delete:   []string{"/dst/full-001/poster.jpg"},
			MoveBack: []models.FileMove{{OriginalPath: "/src/subs/full-001.srt", NewPath: "/dst/full-001/full-001.srt"}},
			Roots:    []string{"/dst/full-001/nested"},
			Replacements: []models.ReplacementEntry{{
				Destination: "/dst/full-001/fanart.jpg",
				Backup:      "/dst/full-001/fanart.jpg.dlbak." + p3HexA,
				DestSeq:     1,
			}},
		}),
	}
	opOverlap := models.BatchFileOperation{
		BatchJobID:   "job-1",
		MovieID:      "OVER-001",
		OriginalPath: "/src/full-001.mkv",
		NewPath:      "/dst/full-001/x.mkv",
		NFOPath:      "   ",
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Roots: []string{"/dst/over-001"},
		}),
	}
	opBroken := models.BatchFileOperation{
		BatchJobID:     "job-1",
		MovieID:        "BRK-001",
		OriginalPath:   "/src/broken.mkv",
		NewPath:        "/dst/broken/broken.mkv",
		GeneratedFiles: `{"replacements":broken`,
	}

	roots := OperationSweepRoots([]models.BatchFileOperation{opFull, opOverlap, opBroken})

	expected := []string{
		dirName("/dst/broken/broken.mkv"),
		dirName("/dst/full-001/full-001.mkv"),
		"/dst/full-001/nested",
		"/dst/over-001",
		dirName("/src/full-001.mkv"),
		"/src/original-dir",
		dirName("/src/subs/full-001.srt"),
	}
	sort.Strings(expected)
	require.Equal(t, expected, roots, "unique sorted roots across every ledger and column source")

	require.Nil(t, OperationSweepRoots(nil), "no operations means no roots")
}

func w63SweepEntry(t *testing.T, fs afero.Fs, backup string, backupBytes []byte) *models.ReplacementEntry {
	t.Helper()
	info, err := lstatRestoreSource(fs, backup)
	require.NoError(t, err)
	return &models.ReplacementEntry{
		Backup:        backup,
		BackupSize:    info.Size(),
		BackupModUnix: info.ModTime().Unix(),
		BackupSHA256:  w63ShaHex(backupBytes),
	}
}

func TestQuarantineReplacementBackup_W63_SHA256MismatchRefuses(t *testing.T) {
	base := afero.NewMemMapFs()
	const backup = "/w63f/poster.jpg.dlbak." + p3HexA
	original := []byte("AAAAAAAAAAAAAAAA")
	forged := []byte("BBBBBBBBBBBBBBBB")
	w26WriteBackup(t, base, backup, string(original))
	entry := w63SweepEntry(t, base, backup, original)

	info, err := lstatRestoreSource(base, backup)
	require.NoError(t, err)
	mtime := info.ModTime()
	require.NoError(t, afero.WriteFile(base, backup, forged, 0o644))
	require.NoError(t, base.Chtimes(backup, mtime, mtime))

	hold, err := quarantineReplacementBackupForRemoval(base, backup, "w63 unit", entry, nil)
	require.Nil(t, hold, "the quarantine never starts on a sha256 mismatch")
	var refused *BackupRemovalRefusedError
	require.ErrorAs(t, err, &refused, "the sha256 mismatch refuses the forged backup typed")
	require.Contains(t, refused.Reason, "sha256 mismatch")
	require.Equal(t, "BBBBBBBBBBBBBBBB", string(mustRead2(t, base, backup)),
		"the foreign occupant is preserved byte-intact at the journaled name")
	require.Empty(t, w26DirQuarNames(t, base, "/w63f"), "no quarantine name was ever claimed")
}

func TestQuarantineReplacementBackup_W63_SHA256ReadFailRefuses(t *testing.T) {
	base := afero.NewMemMapFs()
	const backup = "/w63r/poster.jpg.dlbak." + p3HexA
	backupBytes := []byte("the original set-aside")
	w26WriteBackup(t, base, backup, string(backupBytes))
	entry := w63SweepEntry(t, base, backup, backupBytes)

	prev := restoreOpenReplacementSource
	restoreOpenReplacementSource = func(fsys afero.Fs, name string) (afero.File, error) {
		inner, err := fsys.Open(name)
		if err != nil {
			return nil, err
		}
		return &hookFile{File: inner, onRead: func([]byte) (int, error) { return 0, errors.New("w63 read wedge") }}, nil
	}
	defer func() { restoreOpenReplacementSource = prev }()

	hold, err := quarantineReplacementBackupForRemoval(base, backup, "w63 unit", entry, nil)
	require.Nil(t, hold, "the quarantine never starts when the sha256 hash read fails")
	require.Error(t, err, "a read failure during the sha256 hash refuses the removal")
	require.Contains(t, err.Error(), "hash backup")
	require.Contains(t, err.Error(), "before removal")
	require.Equal(t, "the original set-aside", string(mustRead2(t, base, backup)),
		"the backup is preserved byte-intact")
	require.Empty(t, w26DirQuarNames(t, base, "/w63r"), "no quarantine name was ever claimed")
}

func TestSweepBusyClaimW57_AdmissionTimeoutWedgesRetainsHolds(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/w57-unit", 0o755))
	dest := "/w57-unit/poster.jpg"
	busyRelease, busyToken, err := fsutil.AcquireReplacementBusyEx(fs, dest)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	claim, untrack := recordSweepBusyClaim(ctx, fs, dest, busyToken, busyRelease)
	defer untrack()
	require.True(t, claim.bindDestLock(fsutil.SharedDestLocks().Acquire(dest)),
		"the claim owns its dest lock — the wedge fires only for a bound claim")

	require.False(t, claim.abandonIfRevoked("destination publish", "backup", dest),
		"a live admitted claim proceeds past the gate")

	require.False(t, sweepClaimIsWedged(dest), "the claim is not yet wedged")
	cancel()
	require.True(t, reclaimAbandonedSweepBusyMarker(dest),
		"the abandoned claim reclaims (revoke + detached release)")
	require.True(t, claim.isRevoked(), "the reclaim revoked the stranded claim")
	require.True(t, sweepClaimIsWedged(dest), "the claim is wedged (admission timeout)")

	require.True(t, fsutil.ReplacementBusyMarkerIsOurs(fs, dest, busyToken),
		"the marker was NOT taken aside — the wedged claim retains both holds")

	require.False(t, reclaimAbandonedSweepBusyMarker(dest), "an already-wedged claim is not re-reclaimed")

	log := swapRevokeLog(t)
	claim.releaseAdmit()
	require.True(t, claim.abandonIfRevoked("backup removal", "backup", dest),
		"the worker abandons at the next gate — the revocation flag was set")
	require.Equal(t, []string{"backup removal"}, log.phases)

	claim.releaseDestLock()
	busyRelease()
	untrack()
	require.False(t, sweepClaimIsWedged(dest), "the wedged claim self-released")
	markerGone, _ := afero.Exists(fs, filepath.ToSlash(fsutil.ReplacementBusyPath(dest)))
	require.False(t, markerGone, "the marker is gone after self-release")
}

func TestSweepBusyClaimW58_WorkerFinishBeforeReinsertNoResurrect(t *testing.T) {
	prevPoll := sweepReclaimReleasePoll
	sweepReclaimReleasePoll = 100 * time.Millisecond
	t.Cleanup(func() { sweepReclaimReleasePoll = prevPoll })

	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/w58", 0o755))
	dest := "/w58/poster.jpg"
	busyRelease, busyToken, err := fsutil.AcquireReplacementBusyEx(fs, dest)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	claim, untrack := recordSweepBusyClaim(ctx, fs, dest, busyToken, busyRelease)
	defer untrack()
	require.True(t, claim.bindDestLock(fsutil.SharedDestLocks().Acquire(dest)),
		"the claim owns its dest lock — the wedge fires only for a bound claim")
	require.False(t, claim.abandonIfRevoked("destination publish", "backup", dest),
		"a live admitted claim proceeds — the admit gate is held across the mutation")
	cancel()

	reclaimDone := make(chan struct{})
	go func() {
		defer close(reclaimDone)
		reclaimAbandonedSweepBusyMarker(dest)
	}()
	require.Eventually(t, func() bool { return claim.wedged.Load() },
		500*time.Millisecond, time.Millisecond, "the wedge fires (admission timeout)")
	claim.releaseAdmit()
	require.True(t, claim.abandonIfRevoked("backup removal", "backup", dest),
		"the worker abandons at the next gate — the revocation flag was set")
	claim.releaseDestLock()
	busyRelease()
	untrack()
	<-reclaimDone

	require.False(t, sweepClaimIsWedged(dest),
		"the worker finished before reinsert — no wedged record resurrected")
	_, _, err = fsutil.AcquireReplacementBusyEx(fs, dest)
	require.NoError(t, err, "the dest acquires normally — no wedged record pins it")
}

func invertW64Graces(t *testing.T) {
	t.Helper()
	prevAdmit, prevRelease := sweepReclaimAdmitGrace, sweepReclaimReleaseGrace
	sweepReclaimAdmitGrace = 300 * time.Millisecond
	sweepReclaimReleaseGrace = 10 * time.Millisecond
	t.Cleanup(func() { sweepReclaimAdmitGrace, sweepReclaimReleaseGrace = prevAdmit, prevRelease })
}

func TestReverterW64_DecisionAfterReleaseGraceStillSkipsThenRetrySucceeds(t *testing.T) {
	invertW64Graces(t)

	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dest, _ := seedCrashWindow(t, base, repo, "job-w64", "W64-001", "/w64", p3HexA)

	busyRelease, busyToken, err := fsutil.AcquireReplacementBusyEx(base, dest)
	require.NoError(t, err)
	sweepCtx, sweepCancel := context.WithCancel(context.Background())
	defer sweepCancel()
	claim, untrack := recordSweepBusyClaim(sweepCtx, base, dest, busyToken, busyRelease)
	t.Cleanup(func() { claim.releaseAdmit(); claim.releaseDestLock(); busyRelease(); untrack() })
	require.True(t, claim.bindDestLock(fsutil.SharedDestLocks().Acquire(dest)),
		"the sweep owns the dest lock — a sampled non-wedge deadlocks on it")
	require.False(t, claim.abandonIfRevoked("destination publish", dest+".dlbak."+p3HexA, dest),
		"a live admitted claim proceeds past the gate")
	sweepCancel()

	type outcome struct {
		restored map[string]bool
		err      error
	}
	done := make(chan outcome, 1)
	go func() {
		var oc outcome
		oc.restored, oc.err = NewReverter(base, repo).restoreReplacementJournal(context.Background(), op)
		done <- oc
	}()
	var first outcome
	select {
	case first = <-done:
		require.ErrorIs(t, first.err, fsutil.ErrReplacementBusy,
			"the wedged dest fails busy (busy-class) even when the decision lands after the release grace")
		require.ErrorContains(t, first.err, "wedged by an in-flight sweep mutation")
		require.False(t, first.restored[dest], "the wedged dest was skipped — never touched concurrently")
	case <-time.After(5 * time.Second):
		t.Fatal("the reverter wedged behind the still-held dest lock — the pre-wave-64 Windows CI hang")
	}
	require.True(t, claim.isRevoked(), "the reclaim revoked the stranded claim")
	require.True(t, fsutil.ReplacementBusyMarkerIsOurs(base, dest, busyToken),
		"NO release fired — the wedged claim retains both holds")
	require.Len(t, requireLedgerReplacements(t, repo, op.ID), 1, "the journal entry stays armed for retry")

	claim.releaseAdmit()
	require.True(t, claim.abandonIfRevoked("backup removal", dest+".dlbak."+p3HexA, dest),
		"the worker abandons at the next gate — no stale work lands")
	claim.releaseDestLock()
	busyRelease()
	untrack()
	require.False(t, sweepClaimIsWedged(dest), "the wedged claim self-released")

	restored, rerr := NewReverter(base, repo).restoreReplacementJournal(context.Background(), op)
	require.NoError(t, rerr, "the later retry succeeds once the wedge self-releases")
	require.True(t, restored[dest], "the destination is restored on retry")
	require.Empty(t, requireLedgerReplacements(t, repo, op.ID), "the journal entry is consumed")
}

func TestSweepBusyClaimW64_ConsultAwaitsFinalDecisionNotGraceSample(t *testing.T) {
	invertW64Graces(t)

	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/w64-unit", 0o755))
	dest := "/w64-unit/poster.jpg"
	busyRelease, busyToken, err := fsutil.AcquireReplacementBusyEx(fs, dest)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	claim, untrack := recordSweepBusyClaim(ctx, fs, dest, busyToken, busyRelease)
	defer untrack()
	require.True(t, claim.bindDestLock(fsutil.SharedDestLocks().Acquire(dest)),
		"the claim owns its dest lock — a sampled non-wedge would deadlock")
	require.False(t, claim.abandonIfRevoked("destination publish", "backup", dest),
		"a live admitted claim proceeds past the gate")
	cancel()

	require.True(t, reclaimAbandonedSweepBusyMarker(dest),
		"the abandoned claim reclaims (revoke + detached release)")
	require.True(t, claim.reclaimStarted, "the drain is detached exactly once")

	start := time.Now()
	require.True(t, sweepClaimIsWedged(dest), "the consult awaits the FINAL decision — never a grace-sampled false")
	require.GreaterOrEqual(t, time.Since(start), 100*time.Millisecond,
		"the consult genuinely waited for the late decision (not a cached flag)")
	require.True(t, claim.isRevoked())
	require.True(t, fsutil.ReplacementBusyMarkerIsOurs(fs, dest, busyToken),
		"the marker still stands under the sweep's token — holds retained")

	require.False(t, reclaimAbandonedSweepBusyMarker(dest),
		"an in-flight/already-drained claim is never re-detached (reclaimStarted)")

	claim.releaseAdmit()
	require.True(t, claim.abandonIfRevoked("backup removal", "backup", dest))
	claim.releaseDestLock()
	busyRelease()
	untrack()
	require.False(t, sweepClaimIsWedged(dest))
}
