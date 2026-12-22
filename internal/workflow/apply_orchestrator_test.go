package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

type beginGuardOrganizer struct {
	noopPlanOrganizer
	calls int
}

func (o *beginGuardOrganizer) Organize(_ context.Context, _ organizer.OrganizeCmd) (*organizer.OrganizeResult, error) {
	o.calls++
	return &organizer.OrganizeResult{NewPath: "/dest/movie.mp4"}, nil
}

// TestApply_BeginFailureFailsDestructiveStep proves a failed ledger Begin is a
// hard precondition: no organize/download/NFO step may run without a durable
// inverse for destructive work.
func TestApply_BeginFailureFailsDestructiveStep(t *testing.T) {
	org := &beginGuardOrganizer{}
	impl := &applyOrchImpl{
		fs:        afero.NewMemMapFs(),
		organizer: org,
		revertLog: &stubRevertLog{beginErr: errTestBegin},
	}

	result, err := impl.Execute(context.Background(), ApplyCmd{
		Movie:    &models.Movie{ID: "BEGIN-FAIL-001"},
		Match:    models.FileMatchInfo{Path: "/source/BEGIN-FAIL-001.mp4", MovieID: "BEGIN-FAIL-001"},
		DestPath: "/dest",
		Organize: OrganizeOptions{MoveFiles: true},
	})

	require.ErrorIs(t, err, errTestBegin)
	require.NotNil(t, result)
	require.Equal(t, "revert_begin", result.FailedStep)
	require.Equal(t, 0, org.calls, "no destructive step may run after Begin fails")
}

type applyColumnBarrierRepo struct {
	database.BatchFileOperationRepositoryInterface
	ready          chan models.BatchFileOperation
	resume         chan struct{}
	result         chan error
	calls          atomic.Int32
	journalBarrier bool
}

func (r *applyColumnBarrierRepo) UpdateNonJournalFields(ctx context.Context, row *models.BatchFileOperation) error {
	r.calls.Add(1)
	if r.ready != nil {
		r.ready <- *row
		<-r.resume
	}
	err := r.BatchFileOperationRepositoryInterface.UpdateNonJournalFields(ctx, row)
	r.result <- err
	return err
}

func (r *applyColumnBarrierRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	if !r.journalBarrier {
		return r.BatchFileOperationRepositoryInterface.UpdateJournalInTx(ctx, id, fn)
	}
	r.calls.Add(1)
	current, err := r.BatchFileOperationRepositoryInterface.FindByID(ctx, id)
	if err != nil {
		return err
	}
	r.ready <- *current
	<-r.resume
	err = r.BatchFileOperationRepositoryInterface.UpdateJournalInTx(ctx, id, fn)
	r.result <- err
	return err
}

type applyColumnSnapshotResolver struct {
	path  string
	calls atomic.Int32
}

func (r *applyColumnSnapshotResolver) resolve(string, *models.Movie, nfo.NFONameConfig, string, template.EngineInterface) (string, []string) {
	r.calls.Add(1)
	return r.path, nil
}

type applyColumnFixture struct {
	repo, other *database.BatchFileOperationRepository
	barrier     *applyColumnBarrierRepo
	fs          afero.Fs
	reads       *atomic.Int32
	resolver    *applyColumnSnapshotResolver
	log         RevertLog
	row         *models.BatchFileOperation
	id          OperationID
	cmd         ApplyCmd
	result      *ApplyResult
}

func newApplyColumnFixture(t *testing.T) *applyColumnFixture {
	t.Helper()
	db, dsn := pr260ArtifactDB(t)
	otherDB, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = otherDB.Close() })
	root := t.TempDir()
	baseFS := afero.NewOsFs()
	snapshotPath := filepath.Join(root, "source.nfo")
	var reads atomic.Int32
	fs := &hookFS{
		Fs: baseFS,
		onOpen: func(path string) (afero.File, error) {
			if filepath.Clean(path) == filepath.Clean(snapshotPath) {
				reads.Add(1)
			}
			return baseFS.Open(path)
		},
	}
	require.NoError(t, afero.WriteFile(fs, snapshotPath, []byte("newly read NFO snapshot"), 0644))
	source := filepath.Join(root, "source.mp4")
	require.NoError(t, afero.WriteFile(fs, source, []byte("source primary bytes"), 0644))
	f := &applyColumnFixture{repo: database.NewBatchFileOperationRepository(db), other: database.NewBatchFileOperationRepository(otherDB), fs: fs, reads: &reads, resolver: &applyColumnSnapshotResolver{path: snapshotPath}}
	f.row = &models.BatchFileOperation{BatchJobID: "column-admission", MovieID: "COLUMN-001", OriginalPath: source, NewPath: filepath.Join(root, "prior-primary.mp4"), OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, NFOSnapshot: "original snapshot", GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{root}})}
	require.NoError(t, f.repo.Create(t.Context(), f.row))
	f.id = strconv.FormatUint(uint64(f.row.ID), 10)
	f.barrier = &applyColumnBarrierRepo{BatchFileOperationRepositoryInterface: f.repo, result: make(chan error, 1)}
	f.log = NewDBRevertLog(f.barrier, nil, f.row.BatchJobID, fs, nil, nil)
	f.log.(*dbRevertLog).resolveNFOPath = f.resolver.resolve
	movie := &models.Movie{ID: f.row.MovieID}
	f.cmd = ApplyCmd{Movie: movie, Match: models.FileMatchInfo{Path: source}}
	f.result = &ApplyResult{PublicationFinalized: true, Movie: movie, NFOPath: filepath.Join(root, "completed.nfo"), OrganizeResult: &organizer.OrganizeResult{OriginalPath: source, NewPath: filepath.Join(root, "completed-primary.mp4"), FolderPath: root, OldDirectoryPath: filepath.Dir(source), Moved: true}}
	return f
}

// An independent connection supplies both the authoritative state change and
// unmistakable metadata. A stale snapshot would overwrite each of these fields
// if a completion ignored its fresh journal row or snapshot capture ignored CAS.
func (f *applyColumnFixture) changeWinner(t *testing.T, change string) *models.BatchFileOperation {
	t.Helper()
	row, err := f.other.FindByID(t.Context(), f.row.ID)
	require.NoError(t, err)
	row.MovieID = "WINNER-002"
	row.OriginalPath = filepath.Join(filepath.Dir(f.row.OriginalPath), "winner-source.mp4")
	row.NewPath = filepath.Join(filepath.Dir(f.row.OriginalPath), "winner-primary.mp4")
	row.NFOSnapshot = "winning snapshot"
	row.NFOPath = filepath.Join(filepath.Dir(f.row.OriginalPath), "winner.nfo")
	row.OriginalDirPath = filepath.Join(filepath.Dir(f.row.OriginalPath), "winner-directory")
	row.InPlaceRenamed = true
	row.OperationType = models.OperationTypeCopy
	require.NoError(t, f.other.UpdateNonJournalFields(t.Context(), row))
	if change == "malformed" {
		// A malformed legacy/corrupted ledger must stop snapshot capture
		// before path resolution, filesystem reads, or column publication.
		row.GeneratedFiles = "{malformed-ledger"
		require.NoError(t, f.other.Update(t.Context(), row))
	} else if change == "reverted" || change == "noop" || change == "failed" {
		status := map[string]models.RevertStatusEnum{"reverted": models.RevertStatusReverted, "noop": models.RevertStatusNoOp, "failed": models.RevertStatusFailed}[change]
		require.NoError(t, f.other.UpdateRevertStatus(t.Context(), row.ID, status))
	} else {
		require.NoError(t, f.other.UpdateJournalInTx(t.Context(), row.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
			ledger, err := models.ParseGeneratedFiles(current.GeneratedFiles)
			switch change {
			case "undo":
				ledger.UndoStarted = true
			case "terminal-success":
				ledger.ApplyTerminal = &models.ApplyTerminal{Outcome: "success", Fingerprint: "independent-success-terminal"}
			case "terminal-failure":
				ledger.ApplyTerminal = &models.ApplyTerminal{Outcome: "failure", Fingerprint: "independent-failure-terminal"}
			case "journal":
				ledger.Roots = append(ledger.Roots, filepath.Join(filepath.Dir(f.row.OriginalPath), "independent-root"))
			default:
				return models.GeneratedFilesJSON{}, false, fmt.Errorf("unexpected test change %q", change)
			}
			return ledger, true, err
		}))
	}
	winner, err := f.other.FindByID(t.Context(), row.ID)
	require.NoError(t, err)
	return winner
}

func TestApplyColumnAdmissionRejectsChangedSnapshot(t *testing.T) {
	for _, writer := range []string{"Complete", "CompleteIntermediate", "CompleteFailed", "CompleteNil", "CompleteFailedNil", "CaptureSnapshot"} {
		changes := []string{"undo", "terminal-failure", "reverted"}
		if writer == "CaptureSnapshot" {
			changes = append(changes, "journal")
		}
		for _, change := range changes {
			t.Run(writer+"/"+change, func(t *testing.T) {
				f := newApplyColumnFixture(t)
				f.barrier.journalBarrier = writer != "CaptureSnapshot"
				f.barrier.ready = make(chan models.BatchFileOperation, 1)
				f.barrier.resume = make(chan struct{})
				done := make(chan error, 1)
				var release sync.Once
				go func() {
					defer close(done)
					switch writer {
					case "Complete":
						done <- f.log.Complete(t.Context(), f.id, f.result)
					case "CompleteIntermediate":
						intermediate := *f.result
						intermediate.PublicationFinalized = false
						done <- f.log.Complete(t.Context(), f.id, &intermediate)
					case "CompleteFailed":
						done <- f.log.CompleteFailed(t.Context(), f.id, f.result)
					case "CompleteNil":
						done <- f.log.Complete(t.Context(), f.id, nil)
					case "CompleteFailedNil":
						done <- f.log.CompleteFailed(t.Context(), f.id, nil)
					case "CaptureSnapshot":
						f.log.CaptureSnapshot(t.Context(), f.id, f.cmd)
						done <- nil
					}
				}()
				defer func() {
					release.Do(func() { close(f.barrier.resume) })
					for range done {
					}
				}()
				var prepared models.BatchFileOperation
				select {
				case prepared = <-f.barrier.ready:
				case err := <-done:
					t.Fatalf("%s returned before the authoritative transaction barrier: %v", writer, err)
				}
				if writer == "CaptureSnapshot" {
					require.Equal(t, int32(1), f.reads.Load(), "snapshot file was read before admission changed")
					require.Equal(t, "newly read NFO snapshot", prepared.NFOSnapshot)
					require.Equal(t, f.resolver.path, prepared.NFOPath)
				} else {
					before, err := f.other.FindByID(t.Context(), f.row.ID)
					require.NoError(t, err)
					require.Equal(t, f.row, before, "neither journal nor completion metadata may publish before the atomic transaction")
					require.Equal(t, *before, prepared)
				}
				winner := f.changeWinner(t, change)
				release.Do(func() { close(f.barrier.resume) })
				publicErr := <-done
				writeErr := <-f.barrier.result
				if writer == "CaptureSnapshot" {
					require.ErrorContains(t, writeErr, "Apply columns refused")
					require.NoError(t, publicErr, "snapshot refusal remains warn-only")
				} else {
					require.Error(t, writeErr, "fresh terminal or Undo state refuses the whole completion")
					require.Error(t, publicErr)
				}
				after, err := f.other.FindByID(t.Context(), f.row.ID)
				require.NoError(t, err)
				require.Equal(t, winner, after, "no primary path, snapshot, metadata, status, timestamp, or journal may be overwritten")
				require.Equal(t, int32(1), f.barrier.calls.Load())
				require.Equal(t, "source primary bytes", string(mustReadStagedTxn(t, f.fs, f.cmd.Match.Path)))
			})
		}
	}
}

func TestCaptureSnapshotClosedRowDoesNotReadOrWrite(t *testing.T) {
	for _, change := range []string{"undo", "terminal-success", "terminal-failure", "reverted", "noop", "failed", "malformed"} {
		t.Run(change, func(t *testing.T) {
			f := newApplyColumnFixture(t)
			before := f.changeWinner(t, change)
			f.log.CaptureSnapshot(t.Context(), f.id, f.cmd)
			require.Zero(t, f.resolver.calls.Load(), "closed rows must be rejected before resolving NFO paths")
			require.Zero(t, f.reads.Load(), "closed rows must be rejected before reading NFO bytes")
			require.Zero(t, f.barrier.calls.Load(), "closed rows must not reach a column write")
			after, err := f.other.FindByID(t.Context(), f.row.ID)
			require.NoError(t, err)
			require.Equal(t, before, after)
		})
	}
}

type atomicCompletionFS struct {
	afero.Fs
	committing          atomic.Bool
	writes, earlyWrites atomic.Int32
}

func (f *atomicCompletionFS) write() {
	f.writes.Add(1)
	if !f.committing.Load() {
		f.earlyWrites.Add(1)
	}
}
func (f *atomicCompletionFS) Rename(a, b string) error            { f.write(); return f.Fs.Rename(a, b) }
func (f *atomicCompletionFS) Remove(p string) error               { f.write(); return f.Fs.Remove(p) }
func (f *atomicCompletionFS) RemoveAll(p string) error            { f.write(); return f.Fs.RemoveAll(p) }
func (f *atomicCompletionFS) Mkdir(p string, m os.FileMode) error { f.write(); return f.Fs.Mkdir(p, m) }
func (f *atomicCompletionFS) MkdirAll(p string, m os.FileMode) error {
	f.write()
	return f.Fs.MkdirAll(p, m)
}
func (f *atomicCompletionFS) Create(p string) (afero.File, error) { f.write(); return f.Fs.Create(p) }
func (f *atomicCompletionFS) OpenFile(p string, flags int, m os.FileMode) (afero.File, error) {
	if flags&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0 {
		f.write()
	}
	return f.Fs.OpenFile(p, flags, m)
}
func (f *atomicCompletionFS) LstatIfPossible(p string) (os.FileInfo, bool, error) {
	return f.Fs.(afero.Lstater).LstatIfPossible(p)
}

type atomicCompletionFixture struct {
	publisherDB                               *database.DB
	publisher, observer                       *database.BatchFileOperationRepository
	row                                       *models.BatchFileOperation
	id                                        string
	fs                                        *atomicCompletionFS
	result                                    *ApplyResult
	kind, source, target, oldDir, newDir, nfo string
	primaryDev, primaryIno                    uint64
}

func newAtomicCompletionFixture(t *testing.T, kind string) *atomicCompletionFixture {
	t.Helper()
	db, dsn := pr260ArtifactDB(t)
	otherDB, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = otherDB.Close() })
	base := afero.NewOsFs()
	root := t.TempDir()
	f := &atomicCompletionFixture{publisherDB: db, publisher: database.NewBatchFileOperationRepository(db), observer: database.NewBatchFileOperationRepository(otherDB), fs: &atomicCompletionFS{Fs: base}, kind: kind, oldDir: filepath.Join(root, "incoming"), newDir: filepath.Join(root, "published")}
	f.source, f.target = filepath.Join(f.oldDir, "source.mp4"), filepath.Join(f.newDir, "renamed.mp4")
	f.nfo = filepath.Join(f.newDir, "movie.nfo")
	require.NoError(t, base.MkdirAll(f.newDir, 0755))
	if strings.HasPrefix(kind, "NoOp") || strings.HasSuffix(kind, "Nil") {
		require.NoError(t, base.MkdirAll(f.oldDir, 0755))
		require.NoError(t, afero.WriteFile(base, f.source, []byte("unmoved source"), 0644))
		require.NoError(t, afero.WriteFile(base, f.target, []byte("other operation primary"), 0644))
	} else {
		require.NoError(t, afero.WriteFile(base, f.target, []byte("published primary"), 0644))
	}
	require.NoError(t, afero.WriteFile(base, f.nfo, []byte("generated nfo"), 0644))
	identity, err := base.Stat(f.target)
	require.NoError(t, err)
	var strong bool
	f.primaryDev, f.primaryIno, strong = fsutil.BoundObjectIdentity(base, f.target, identity)
	require.True(t, strong, "capture native primary identity eagerly before Undo")
	f.row = &models.BatchFileOperation{BatchJobID: "atomic-completion", MovieID: "ATOMIC-001", OriginalPath: f.source, OriginalDirPath: f.oldDir, OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: "{}"}
	if strings.HasSuffix(kind, "Nil") {
		f.row.NewPath = f.target
	}
	require.NoError(t, f.publisher.Create(t.Context(), f.row))
	f.id = strconv.FormatUint(uint64(f.row.ID), 10)
	f.result = &ApplyResult{Movie: &models.Movie{ID: f.row.MovieID}, PublicationFinalized: !strings.HasPrefix(kind, "Intermediate"), NFOPath: f.nfo, OrganizeResult: &organizer.OrganizeResult{OriginalPath: f.source, NewPath: f.target, FolderPath: f.newDir, OldDirectoryPath: f.oldDir, Moved: true, InPlaceRenamed: kind == "IntermediateDirectory"}}
	if strings.HasPrefix(kind, "NoOp") {
		f.result.PrePublication = true
	}
	if strings.HasSuffix(kind, "Nil") {
		f.result = nil
	}
	return f
}

func (f *atomicCompletionFixture) complete(ctx context.Context, repo database.BatchFileOperationRepositoryInterface) error {
	log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), f.row.BatchJobID, f.fs, nil, nil)
	if f.kind == "Failure" || f.kind == "NoOpFailure" || f.kind == "CompleteFailedNil" {
		return log.CompleteFailed(ctx, f.id, f.result)
	}
	return log.Complete(ctx, f.id, f.result)
}

func (f *atomicCompletionFixture) read(t *testing.T) *models.BatchFileOperation {
	t.Helper()
	row, err := f.observer.FindByID(t.Context(), f.row.ID)
	require.NoError(t, err)
	require.NotNil(t, row)
	return row
}

func (f *atomicCompletionFixture) assertCommitted(t *testing.T, row *models.BatchFileOperation) {
	t.Helper()
	status := models.RevertStatusApplied
	if f.kind == "Failure" || strings.HasSuffix(f.kind, "Nil") {
		status = models.RevertStatusFailed
	}
	if strings.HasPrefix(f.kind, "NoOp") {
		status = models.RevertStatusNoOp
	}
	assert.Equal(t, status, row.RevertStatus)
	assert.Equal(t, f.oldDir, row.OriginalDirPath)
	ledger := applyAdmissionLedger(t, row)
	if strings.HasPrefix(f.kind, "Intermediate") {
		assert.Nil(t, ledger.ApplyTerminal)
	} else {
		assert.NotNil(t, ledger.ApplyTerminal)
	}
	if strings.HasPrefix(f.kind, "NoOp") || strings.HasSuffix(f.kind, "Nil") {
		assert.Empty(t, row.NewPath)
		assert.Empty(t, row.NFOPath)
		assert.Empty(t, ledger.Delete)
	} else {
		assert.Equal(t, f.target, row.NewPath)
		assert.Equal(t, f.nfo, row.NFOPath)
		assert.Equal(t, f.kind == "IntermediateDirectory", row.InPlaceRenamed)
		assert.Contains(t, ledger.Delete, f.nfo)
	}
}

func (f *atomicCompletionFixture) assertUndone(t *testing.T, outcome *history.RevertBatchResult) {
	t.Helper()
	if strings.HasPrefix(f.kind, "NoOp") {
		require.Equal(t, models.RevertStatusNoOp, f.read(t).RevertStatus)
		require.Zero(t, f.fs.writes.Load())
		require.Equal(t, "unmoved source", string(mustReadStagedTxn(t, f.fs.Fs, f.source)))
		require.Equal(t, "other operation primary", string(mustReadStagedTxn(t, f.fs.Fs, f.target)))
		require.Equal(t, "generated nfo", string(mustReadStagedTxn(t, f.fs.Fs, f.nfo)))
		return
	}
	require.Equal(t, 1, outcome.Succeeded, "%+v", outcome.Outcomes)
	require.Zero(t, outcome.Failed, "%+v", outcome.Outcomes)
	require.Zero(t, outcome.Skipped, "%+v", outcome.Outcomes)
	require.Equal(t, "published primary", string(mustReadStagedTxn(t, f.fs.Fs, f.source)))
	restored, statErr := f.fs.Stat(f.source)
	require.NoError(t, statErr)
	dev, ino, strong := fsutil.BoundObjectIdentity(f.fs.Fs, f.source, restored)
	require.True(t, strong, "capture restored identity eagerly at its new path")
	require.Equal(t, f.primaryDev, dev)
	require.Equal(t, f.primaryIno, ino, "Undo must restore the exact published primary object")
	_, err := f.fs.Stat(f.target)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.Equal(t, models.RevertStatusReverted, f.read(t).RevertStatus)
}

func atomicCompletionHooks(t *testing.T, db *database.DB, update func(int, string, string, int64), commit func() int) {
	t.Helper()
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	set := func(update func(int, string, string, int64), commit func() int) {
		conn, err := sqlDB.Conn(context.Background())
		require.NoError(t, err)
		require.NoError(t, conn.Raw(func(raw any) error {
			sqlite := raw.(*sqlite3.SQLiteConn)
			sqlite.RegisterUpdateHook(update)
			sqlite.RegisterCommitHook(commit)
			return nil
		}))
		require.NoError(t, conn.Close())
	}
	set(update, commit)
	t.Cleanup(func() { set(nil, nil) })
}

type atomicCompletionReturnBarrier struct {
	database.BatchFileOperationRepositoryInterface
	ready, resume chan struct{}
	once          sync.Once
}

func (r *atomicCompletionReturnBarrier) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	err := r.BatchFileOperationRepositoryInterface.UpdateJournalInTx(ctx, id, fn)
	if err == nil {
		r.once.Do(func() { close(r.ready); <-r.resume })
	}
	return err
}

func TestApplyCompletionAtomicVisibleBeforeJournalMethodReturns(t *testing.T) {
	for _, kind := range []string{"Success", "Failure", "NoOpSuccess", "NoOpFailure", "IntermediateMove", "IntermediateDirectory", "CompleteNil", "CompleteFailedNil"} {
		t.Run(kind, func(t *testing.T) {
			f := newAtomicCompletionFixture(t, kind)
			barrier := &atomicCompletionReturnBarrier{BatchFileOperationRepositoryInterface: f.publisher, ready: make(chan struct{}), resume: make(chan struct{})}
			done := make(chan error, 1)
			var release sync.Once
			go func() { defer close(done); done <- f.complete(t.Context(), barrier) }()
			defer func() {
				release.Do(func() { close(barrier.resume) })
				for range done {
				}
			}()
			select {
			case <-barrier.ready:
			case err := <-done:
				t.Fatalf("completion did not reach committed journal barrier: %v", err)
			}
			f.assertCommitted(t, f.read(t))
			if strings.HasSuffix(kind, "Nil") {
				require.Zero(t, f.fs.writes.Load())
				release.Do(func() { close(barrier.resume) })
				require.NoError(t, <-done)
				return
			}
			f.fs.committing.Store(true)
			// Public Undo runs while Complete is still paused at the former
			// journal/columns gap, through a wholly independent SQLite pool.
			undo, err := history.NewReverter(f.fs, f.observer).RevertBatch(t.Context(), f.row.BatchJobID)
			require.NoError(t, err)
			f.assertUndone(t, undo)
			if strings.HasPrefix(kind, "NoOp") {
				require.Zero(t, undo.Total)
				require.Zero(t, undo.Failed)
			}
			release.Do(func() { close(barrier.resume) })
			require.NoError(t, <-done, "completion must have no trailing stale metadata write")
		})
	}
}

type atomicCompletionUndoRepo struct {
	database.BatchFileOperationRepositoryInterface
	read                  chan *models.BatchFileOperation
	attempt               chan struct{}
	readOnce, attemptOnce sync.Once
}

func (r *atomicCompletionUndoRepo) FindByID(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
	row, err := r.BatchFileOperationRepositoryInterface.FindByID(ctx, id)
	if err == nil {
		r.readOnce.Do(func() { copy := *row; r.read <- &copy })
	}
	return row, err
}
func (r *atomicCompletionUndoRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	r.attemptOnce.Do(func() { close(r.attempt) })
	return r.BatchFileOperationRepositoryInterface.UpdateJournalInTx(ctx, id, fn)
}

func TestApplyCompletionAtomicUndoSeesFreshMetadataAfterCommit(t *testing.T) {
	for _, kind := range []string{"Success", "Failure", "NoOpSuccess", "NoOpFailure", "IntermediateMove", "IntermediateDirectory"} {
		t.Run(kind, func(t *testing.T) {
			f := newAtomicCompletionFixture(t, kind)
			before := f.read(t)
			updated, resume := make(chan struct{}), make(chan struct{})
			var barrierOnce, release sync.Once
			atomicCompletionHooks(t, f.publisherDB, func(op int, db, table string, id int64) {
				if op == sqlite3.SQLITE_UPDATE && table == "batch_file_operations" && id == int64(f.row.ID) {
					barrierOnce.Do(func() { close(updated); <-resume })
				}
			}, func() int { f.fs.committing.Store(true); return 0 })
			done := make(chan error, 1)
			go func() { defer close(done); done <- f.complete(t.Context(), f.publisher) }()
			defer func() {
				release.Do(func() { close(resume) })
				for range done {
				}
			}()
			select {
			case <-updated:
			case err := <-done:
				t.Fatalf("completion never reached SQLite update hook: %v", err)
			}
			require.Equal(t, before, f.read(t), "another connection cannot see any partial transaction")
			observer := &atomicCompletionUndoRepo{BatchFileOperationRepositoryInterface: f.observer, read: make(chan *models.BatchFileOperation, 1), attempt: make(chan struct{})}
			undoDone := runDurableAdmissionUndo(t.Context(), f.fs, observer, f.row.BatchJobID)
			defer func() {
				release.Do(func() { close(resume) })
				for range undoDone {
				}
			}()
			select {
			case stale := <-observer.read:
				require.Equal(t, before, stale)
			case result := <-undoDone:
				t.Fatalf("Undo missed stale-read barrier: %+v", result)
			}
			select {
			case <-observer.attempt:
			case result := <-undoDone:
				t.Fatalf("Undo never attempted durable admission: %+v", result)
			}
			require.Zero(t, f.fs.writes.Load(), "Undo must not mutate files before the in-flight completion commits")
			release.Do(func() { close(resume) })
			require.NoError(t, <-done)
			outcome := <-undoDone
			require.NoError(t, outcome.err)
			require.Zero(t, f.fs.earlyWrites.Load(), "no filesystem write precedes the publisher COMMIT hook")
			f.assertUndone(t, outcome.result)
			if strings.HasPrefix(kind, "NoOp") {
				fresh, err := history.NewReverter(f.fs, f.observer).RevertBatch(t.Context(), f.row.BatchJobID)
				require.NoError(t, err)
				require.Zero(t, fresh.Total, "a fresh Undo excludes the completed no-op row")
				require.Zero(t, fresh.Failed)
				require.Zero(t, f.fs.writes.Load())
			}
		})
	}
}

func TestApplyCompletionAtomicFailureRollsBackAndRetries(t *testing.T) {
	for _, kind := range []string{"Success", "Failure", "NoOpSuccess", "NoOpFailure", "IntermediateMove", "IntermediateDirectory", "CompleteNil", "CompleteFailedNil"} {
		for _, failure := range []string{"columns", "commit"} {
			t.Run(kind+"/"+failure, func(t *testing.T) {
				f := newAtomicCompletionFixture(t, kind)
				before := f.read(t)
				var reject atomic.Bool
				reject.Store(true)
				var commits atomic.Int32
				if failure == "columns" {
					require.NoError(t, f.publisherDB.Exec("CREATE TRIGGER reject_completion_columns BEFORE UPDATE OF new_path ON batch_file_operations BEGIN SELECT RAISE(ABORT, 'injected completion columns failure'); END").Error)
				} else {
					atomicCompletionHooks(t, f.publisherDB, nil, func() int {
						commits.Add(1)
						if reject.Load() {
							return 1
						}
						return 0
					})
				}
				err := f.complete(t.Context(), f.publisher)
				require.Error(t, err)
				if failure == "columns" {
					require.Contains(t, err.Error(), "injected completion columns failure")
				} else {
					require.Equal(t, int32(1), commits.Load())
				}
				require.Equal(t, before, f.read(t), "journal, terminal, status, paths, and timestamp must all roll back")
				require.Zero(t, f.fs.writes.Load())
				if failure == "columns" {
					require.NoError(t, f.publisherDB.Exec("DROP TRIGGER reject_completion_columns").Error)
				} else {
					reject.Store(false)
				}
				require.NoError(t, f.complete(t.Context(), f.publisher))
				f.assertCommitted(t, f.read(t))
			})
		}
	}
}

func TestApplyCompletionAtomicExactTerminalRetryDoesNotUpdateRow(t *testing.T) {
	for _, kind := range []string{"Success", "Failure", "NoOpSuccess", "NoOpFailure", "CompleteNil", "CompleteFailedNil"} {
		t.Run(kind, func(t *testing.T) {
			f := newAtomicCompletionFixture(t, kind)
			require.NoError(t, f.complete(t.Context(), f.publisher))
			before := f.read(t)
			var updates atomic.Int32
			atomicCompletionHooks(t, f.publisherDB, func(op int, db, table string, id int64) {
				if op == sqlite3.SQLITE_UPDATE && table == "batch_file_operations" {
					updates.Add(1)
				}
			}, nil)
			require.NoError(t, f.complete(t.Context(), f.publisher))
			require.Equal(t, before, f.read(t), "exact retry cannot rewrite any metadata, ledger byte, or timestamp")
			require.Zero(t, updates.Load(), "exact terminal retry is read-only inside its admission transaction")
		})
	}
}

func TestApplyCompletionAtomicUndoReloadFailureKeepsAdmissionWithoutFilesystemWrites(t *testing.T) {
	for _, missing := range []bool{false, true} {
		name := "read-error"
		if missing {
			name = "missing-row"
		}
		t.Run(name, func(t *testing.T) {
			f := newAtomicCompletionFixture(t, "Success")
			require.NoError(t, f.complete(t.Context(), f.publisher))
			var admitted atomic.Bool
			repo := &hookJournalRepo{
				BatchFileOperationRepositoryInterface: f.observer,
				onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
					err := f.observer.UpdateJournalInTx(ctx, id, fn)
					if err == nil {
						admitted.Store(true)
					}
					return err
				},
				onFindByID: func(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
					if admitted.Load() {
						if missing {
							return nil, nil
						}
						return nil, errors.New("injected admitted Undo reload failure")
					}
					return f.observer.FindByID(ctx, id)
				},
			}
			outcome, err := history.NewReverter(f.fs, repo).RevertBatch(t.Context(), f.row.BatchJobID)
			require.NoError(t, err)
			require.Equal(t, 1, outcome.Failed)
			require.Contains(t, outcome.Outcomes[0].Error, "reload admitted Undo operation")
			require.Zero(t, f.fs.writes.Load())
			admittedRow := f.read(t)
			require.True(t, applyAdmissionLedger(t, admittedRow).UndoStarted)
			require.Equal(t, models.RevertStatusApplied, admittedRow.RevertStatus)
			require.Equal(t, "published primary", string(mustReadStagedTxn(t, f.fs.Fs, f.target)))
			f.fs.committing.Store(true)
			retried, err := history.NewReverter(f.fs, f.observer).RevertBatch(t.Context(), f.row.BatchJobID)
			require.NoError(t, err)
			f.assertUndone(t, retried)
		})
	}
}

type failureContextLog struct {
	RevertLog
	seen     context.Context
	fail     error
	deadline time.Time
	seenErr  error
}

func (l *failureContextLog) CompleteFailed(ctx context.Context, _ OperationID, _ *ApplyResult) error {
	l.seen = ctx
	l.seenErr = ctx.Err()
	l.deadline, _ = ctx.Deadline()
	return l.fail
}

// Compile-time check keeps the test on the production, context-aware repository.
var _ database.BatchFileOperationRepositoryInterface = (*database.BatchFileOperationRepository)(nil)

type canceledPreparationLog struct {
	*failureContextLog
	cancel context.CancelFunc
}

func (l canceledPreparationLog) Begin(context.Context, ApplyCmd) (OperationID, error) {
	l.cancel()
	return "1", nil
}
func (l canceledPreparationLog) CaptureSnapshot(context.Context, OperationID, ApplyCmd) {}
func TestCanceledPreparationFinalizesWithCleanupContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	log := &failureContextLog{}
	movie := &models.Movie{ID: "TEST", ContentID: "cancel-preparation"}
	orch := &applyOrchImpl{fs: afero.NewMemMapFs(), revertLog: canceledPreparationLog{log, cancel}}
	result, err := orch.Execute(ctx, ApplyCmd{Movie: movie, PublicationFence: postPublishFence{movie: movie}})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, "artifact_staging", result.FailedStep)
	require.True(t, result.PrePublication)
	require.NotNil(t, log.seen)
	require.NoError(t, log.seenErr)
	require.False(t, log.deadline.IsZero())
	require.ErrorIs(t, log.seen.Err(), context.Canceled)
}

var errReconcileTransaction = errors.New("synthetic reconciliation transaction failure")

func newReconciliationFaultRepo(base database.BatchFileOperationRepositoryInterface) (database.BatchFileOperationRepositoryInterface, *bool) {
	fail := false
	return &hookJournalRepo{
		BatchFileOperationRepositoryInterface: base,
		onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
			if fail {
				return base.UpdateJournalInTx(ctx, id, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
					return models.GeneratedFilesJSON{}, false, errReconcileTransaction
				})
			}
			return base.UpdateJournalInTx(ctx, id, fn)
		},
	}, &fail
}

type publicationNoMutationFS struct {
	afero.Fs
	writes int
}

func (f *publicationNoMutationFS) Remove(p string) error    { f.writes++; return os.ErrPermission }
func (f *publicationNoMutationFS) RemoveAll(p string) error { f.writes++; return os.ErrPermission }
func (f *publicationNoMutationFS) Rename(a, b string) error { f.writes++; return os.ErrPermission }
func (f *publicationNoMutationFS) Mkdir(p string, m os.FileMode) error {
	f.writes++
	return os.ErrPermission
}
func (f *publicationNoMutationFS) MkdirAll(p string, m os.FileMode) error {
	f.writes++
	return os.ErrPermission
}
func (f *publicationNoMutationFS) Create(p string) (afero.File, error) {
	f.writes++
	return nil, os.ErrPermission
}
func (f *publicationNoMutationFS) OpenFile(p string, flag int, m os.FileMode) (afero.File, error) {
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0 {
		f.writes++
		return nil, os.ErrPermission
	}
	return f.Fs.OpenFile(p, flag, m)
}
func (f *publicationNoMutationFS) Chmod(p string, m os.FileMode) error {
	f.writes++
	return os.ErrPermission
}
func (f *publicationNoMutationFS) Chown(p string, u, g int) error {
	f.writes++
	return os.ErrPermission
}
func (f *publicationNoMutationFS) Chtimes(p string, a, b time.Time) error {
	f.writes++
	return os.ErrPermission
}

// A failed write-ahead checkpoint cannot publish. A failed terminal success
// cannot report success or expose the intermediate journal to Undo.
func TestResidentPublicationTerminalWrites(t *testing.T) {
	for _, checkpoint := range []bool{true, false} {
		t.Run(fmt.Sprintf("checkpoint=%v", checkpoint), func(t *testing.T) {
			env := setupCopyIntentE2E(t, "resident-terminal")
			require.NoError(t, env.fs.Remove(env.multipart))
			targetDir := filepath.Join(env.dest, env.movie.ID)
			require.NoError(t, env.fs.MkdirAll(targetDir, 0755))
			primary := filepath.Join(targetDir, env.movie.ID+".mp4")
			require.NoError(t, os.Link(env.source, primary))
			repo, failReconcile := newReconciliationFaultRepo(env.repo)
			log := &terminalPublicationFaultLog{RevertLog: NewDBRevertLog(repo, NewRevertLogConfig(true, nil), env.jobID, env.fs, nil, nil), fail: failReconcile, checkpoint: checkpoint}
			org := organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
			orch := newApplyOrchestrator(env.fs, org, nil, nil, ApplyConfig{}, template.NewEngine(), log, nil, nil)
			result, err := orch.Execute(t.Context(), ApplyCmd{Movie: &env.movie, Match: env.match, DestPath: env.dest, Organize: OrganizeOptions{MoveFiles: true}, OperationMode: operationmode.OperationModeOrganize, PublicationFence: postPublishFence{movie: &env.movie}})
			require.ErrorIs(t, err, errReconcileTransaction)
			ledger := p3Ledger(t, env.repo, result.OperationID)
			if checkpoint {
				require.False(t, ledger.PublicationPending)
				require.Empty(t, ledger.MoveBack)
				entries, e := afero.ReadDir(env.fs, targetDir)
				require.NoError(t, e)
				for _, entry := range entries {
					require.NotEqual(t, ".srt", filepath.Ext(entry.Name()))
				}
				require.FileExists(t, env.subtitle)
			} else {
				require.Equal(t, "revert_log_finalization", result.FailedStep)
				require.False(t, result.PublicationFinalized)
				require.True(t, log.saved.PublicationFinalized, "submitted checkpoint remains intact for exact retry")
				require.True(t, ledger.PublicationPending)
				fs := &publicationNoMutationFS{Fs: env.fs}
				refused, e := history.NewReverter(fs, env.repo).RevertBatch(t.Context(), env.jobID)
				require.NoError(t, e)
				require.Equal(t, 1, refused.Failed)
				require.Zero(t, fs.writes)
				require.NoError(t, log.RevertLog.Complete(t.Context(), result.OperationID, log.saved))
				require.False(t, p3Ledger(t, env.repo, result.OperationID).PublicationPending)
				undone, e := history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
				require.NoError(t, e)
				require.Zero(t, undone.Failed)
				require.Equal(t, 1, undone.Succeeded)
				require.FileExists(t, env.subtitle)
			}
		})
	}
}

type terminalPublicationFaultLog struct {
	RevertLog
	fail       *bool
	checkpoint bool
	saved      *ApplyResult
}

func (l *terminalPublicationFaultLog) Complete(ctx context.Context, id OperationID, result *ApplyResult) error {
	fail := result.PublicationFinalized || (l.checkpoint && result.PublicationPending)
	if fail {
		l.saved = result
		*l.fail = true
		defer func() { *l.fail = false }()
	}
	return l.RevertLog.Complete(ctx, id, result)
}

// These tests use two real SQLite pools: publisher writes use publisherRepo,
// while closure, simulated recovery consumption, and assertions use repo. The
// shared fixture creates only synthetic files beneath t.TempDir.
func newApplyAdmissionFixture(t *testing.T) *durableAdmissionFixture {
	t.Helper()
	f := newDurableAdmissionFixture(t, true)
	root := filepath.Dir(f.primary)
	require.NoError(t, f.repo.UpdateJournalInTx(t.Context(), f.row.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		ledger, err := models.ParseGeneratedFiles(current.GeneratedFiles)
		if err != nil {
			return ledger, false, err
		}
		ledger.Roots = []string{root}
		ledger.Delete = []string{filepath.Join(root, "owned-extra.jpg")}
		ledger.MoveBack = []models.FileMove{{OriginalPath: filepath.Join(root, "source.srt"), NewPath: filepath.Join(root, "moved.srt")}}
		ledger.PlannedDeletes = append(ledger.PlannedDeletes, models.DeleteEntry{Path: filepath.Join(root, "partial-copy.jpg"), CopySize: 123, CopyPartialSHA256: "partial-proof"})
		ledger.Replacements[0].Installed = false
		ledger.Replacements[0].InstalledSize = 0
		ledger.Replacements[0].InstalledModUnix = 0
		ledger.Replacements[0].InstalledSHA256 = ""
		return ledger, true, nil
	}))
	row := applyAdmissionRead(t, f)
	row.NewPath = filepath.Join(root, "prior-primary.mp4")
	row.NFOPath = filepath.Join(root, "prior.nfo")
	row.NFOSnapshot = "<movie>prior snapshot</movie>"
	row.OriginalDirPath = root
	row.InPlaceRenamed = true
	require.NoError(t, f.repo.UpdateNonJournalFields(t.Context(), row))
	return f
}

func applyAdmissionRead(t *testing.T, f *durableAdmissionFixture) *models.BatchFileOperation {
	t.Helper()
	row, err := f.repo.FindByID(t.Context(), f.row.ID)
	require.NoError(t, err)
	require.NotNil(t, row)
	return row
}

func applyAdmissionLedger(t *testing.T, row *models.BatchFileOperation) models.GeneratedFilesJSON {
	t.Helper()
	ledger, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	return ledger
}

func applyAdmissionLateResult(f *durableAdmissionFixture, pending, final bool) *ApplyResult {
	root := filepath.Dir(f.primary)
	return &ApplyResult{
		Movie: &models.Movie{ID: f.row.MovieID}, PublicationPending: pending, PublicationFinalized: final,
		NFOPath: filepath.Join(root, "late.nfo"), FoundNFOPath: filepath.Join(root, "late-found.nfo"),
		DownloadPaths:  []string{filepath.Join(root, "late-download.jpg")},
		OrganizeResult: &organizer.OrganizeResult{OriginalPath: f.primary, NewPath: filepath.Join(root, "late-primary.mp4"), FolderPath: filepath.Join(root, "late-root")},
	}
}

type applyAdmissionWriter struct {
	name string
	run  func(*dbRevertLog) error
}

func applyAdmissionWriters(ctx context.Context, f *durableAdmissionFixture) []applyAdmissionWriter {
	root := filepath.Dir(f.primary)
	return []applyAdmissionWriter{
		{"RecordMoveIntent", func(l *dbRevertLog) error {
			return l.RecordMoveIntent(ctx, f.id, filepath.Join(root, "late-source.srt"), filepath.Join(root, "late-moved.srt"))
		}},
		{"RecordDeleteIntent", func(l *dbRevertLog) error {
			return l.RecordDeleteIntent(ctx, f.id, []models.DeleteEntry{{Path: filepath.Join(root, "late-pinned.jpg"), SHA256: "late-proof"}})
		}},
		{"ReconcileMoveIntents", func(l *dbRevertLog) error { return l.ReconcileMoveIntents(ctx, f.id, nil) }},
		{"ReconcileDeleteIntents", func(l *dbRevertLog) error { return l.ReconcileDeleteIntents(ctx, f.id, nil) }},
		{"FinalizeDeleteIntentCopyDigest", func(l *dbRevertLog) error {
			return l.FinalizeDeleteIntentCopyDigest(ctx, f.id, filepath.Join(root, "partial-copy.jpg"), "completed-copy-proof")
		}},
		{"RecordReplacement", func(l *dbRevertLog) error {
			return l.RecordReplacement(ctx, f.id, filepath.Join(root, "late-poster.jpg"), filepath.Join(root, "late-poster.prior"), models.ReplacementBackupFacts{Size: 42, ModUnix: 123, SHA256: "backup-proof"})
		}},
		{"ReleaseReplacement", func(l *dbRevertLog) error { return l.ReleaseReplacement(ctx, f.id, f.replaced, f.backup) }},
		{"MarkReplacementRestorePending", func(l *dbRevertLog) error { return l.MarkReplacementRestorePending(ctx, f.id, f.replaced, f.backup) }},
		{"MarkReplacementRestorePendingKind", func(l *dbRevertLog) error {
			return l.MarkReplacementRestorePendingKind(ctx, f.id, f.replaced, f.backup, models.RestorePendingKindClean)
		}},
		{"ConfirmReplacement", func(l *dbRevertLog) error { return l.ConfirmReplacement(ctx, f.id, f.replaced, f.backup) }},
		{"ConfirmReplacementInstalled", func(l *dbRevertLog) error {
			return l.ConfirmReplacementInstalled(ctx, f.id, f.replaced, f.backup, models.ReplacementBackupFacts{Size: 73, ModUnix: 456, SHA256: "installed-proof"})
		}},
		{"seedRoot", func(l *dbRevertLog) error { return l.seedRoot(ctx, f.id, filepath.Join(root, "late-seeded-root")) }},
		{"CompleteIntermediate", func(l *dbRevertLog) error { return l.Complete(ctx, f.id, applyAdmissionLateResult(f, false, false)) }},
		{"CompletePending", func(l *dbRevertLog) error { return l.Complete(ctx, f.id, applyAdmissionLateResult(f, true, false)) }},
		{"CompleteFinal", func(l *dbRevertLog) error { return l.Complete(ctx, f.id, applyAdmissionLateResult(f, false, true)) }},
		{"CompleteNil", func(l *dbRevertLog) error { return l.Complete(ctx, f.id, nil) }},
		{"CompleteFailed", func(l *dbRevertLog) error {
			return l.CompleteFailed(ctx, f.id, applyAdmissionLateResult(f, false, false))
		}},
		{"CompleteFailedNil", func(l *dbRevertLog) error { return l.CompleteFailed(ctx, f.id, nil) }},
	}
}

func applyAdmissionClose(t *testing.T, f *durableAdmissionFixture, state string) {
	t.Helper()
	switch state {
	case "UndoStarted":
		require.NoError(t, f.repo.UpdateJournalInTx(t.Context(), f.row.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
			ledger, err := models.ParseGeneratedFiles(current.GeneratedFiles)
			ledger.UndoStarted = true
			return ledger, true, err
		}))
	case "Failed", "NoOp", "Reverted":
		row := applyAdmissionRead(t, f)
		row.RevertStatus = map[string]models.RevertStatusEnum{"Failed": models.RevertStatusFailed, "NoOp": models.RevertStatusNoOp, "Reverted": models.RevertStatusReverted}[state]
		require.NoError(t, f.repo.UpdateNonJournalFields(t.Context(), row))
	case "SuccessTerminal":
		require.NoError(t, f.log.Complete(t.Context(), f.id, f.completion(false, true)))
	case "NoOpTerminal":
		require.NoError(t, f.log.Complete(t.Context(), f.id, &ApplyResult{PrePublication: true}))
	case "FailureTerminal":
		require.NoError(t, f.log.CompleteFailed(t.Context(), f.id, f.completion(false, false)))
	default:
		t.Fatalf("unknown closure state %q", state)
	}
}

func TestApplyJournalAdmissionEveryWriterAcceptsActiveRow(t *testing.T) {
	// Verify the rejection matrix's inputs actually attempt valid writes; none
	// may pass merely because its entry is absent or its arguments are invalid.
	for i := range applyAdmissionWriters(t.Context(), &durableAdmissionFixture{}) {
		t.Run(applyAdmissionWriters(t.Context(), &durableAdmissionFixture{})[i].name, func(t *testing.T) {
			f := newApplyAdmissionFixture(t)
			before := applyAdmissionRead(t, f)
			writer := applyAdmissionWriters(t.Context(), f)[i]
			require.NoError(t, writer.run(f.log.(*dbRevertLog)))
			after := applyAdmissionRead(t, f)
			require.NotEqual(t, before.GeneratedFiles, after.GeneratedFiles, "the active control must change the journal")
			f.assertUntouched(t)
		})
	}
}

func TestApplyJournalAdmissionEveryLateWriterPreservesClosedRow(t *testing.T) {
	for _, state := range []string{"UndoStarted", "Failed", "NoOp", "Reverted", "SuccessTerminal", "NoOpTerminal", "FailureTerminal"} {
		t.Run(state, func(t *testing.T) {
			f := newApplyAdmissionFixture(t)
			applyAdmissionClose(t, f, state)
			before := applyAdmissionRead(t, f)
			ledger := applyAdmissionLedger(t, before)
			require.NotEmpty(t, ledger.Delete)
			require.NotEmpty(t, ledger.MoveBack)
			require.NotEmpty(t, ledger.PlannedDeletes)
			require.NotEmpty(t, ledger.Replacements)
			require.NotEmpty(t, ledger.Roots)
			for _, writer := range applyAdmissionWriters(t.Context(), f) {
				t.Run(writer.name, func(t *testing.T) {
					require.Error(t, writer.run(f.log.(*dbRevertLog)), "closed rows reject both additive and subtractive writers")
					require.Equal(t, before, applyAdmissionRead(t, f), "all journal bytes, status, metadata, and timestamps must remain exact")
				})
			}

			f.assertUntouched(t)
		})
	}
}

func TestApplyJournalAdmissionPausedWritersObserveTerminalInsideTransaction(t *testing.T) {
	for i := range applyAdmissionWriters(t.Context(), &durableAdmissionFixture{}) {
		t.Run(applyAdmissionWriters(t.Context(), &durableAdmissionFixture{})[i].name, func(t *testing.T) {
			f := newApplyAdmissionFixture(t)
			barrier := &durableAdmissionBarrierRepo{BatchFileOperationRepositoryInterface: f.publisherRepo, beforeTx: make(chan struct{}), resume: make(chan struct{})}
			old := NewDBRevertLog(barrier, NewRevertLogConfig(true, nil), f.row.BatchJobID, f.fs, nil, nil).(*dbRevertLog)
			writer := applyAdmissionWriters(t.Context(), f)[i]
			done := make(chan error, 1)
			var release sync.Once
			go func() { defer close(done); done <- writer.run(old) }()
			defer func() {
				release.Do(func() { close(barrier.resume) })
				for range done {
				}
			}()
			select {
			case <-barrier.beforeTx:
			case err := <-done:
				t.Fatalf("writer returned before the transaction barrier: %v", err)
			}
			// A separate-process terminal would not share workflow's in-process
			// mutex. Commit its terminal directly through the independent pool.
			require.NoError(t, f.repo.UpdateJournalInTx(t.Context(), f.row.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
				ledger, err := models.ParseGeneratedFiles(current.GeneratedFiles)
				ledger.ApplyTerminal = &models.ApplyTerminal{Outcome: "success", Fingerprint: "other-process-terminal"}
				return ledger, true, err
			}))
			closed := applyAdmissionRead(t, f)
			require.Equal(t, models.RevertStatusApplied, closed.RevertStatus, "status alone cannot exclude a successful terminal")
			release.Do(func() { close(barrier.resume) })
			require.ErrorContains(t, <-done, "closed")
			require.Equal(t, closed, applyAdmissionRead(t, f), "fresh transaction state must defeat the paused old writer")
			f.assertUntouched(t)
		})
	}
}

func TestApplyJournalAdmissionCallbackErrorPreservesRow(t *testing.T) {
	for _, terminal := range []bool{false, true} {
		name := "ordinary"
		if terminal {
			name = "terminal"
		}
		t.Run(name, func(t *testing.T) {
			f := newApplyAdmissionFixture(t)
			before := applyAdmissionRead(t, f)
			injected := errors.New("injected Apply journal callback failure")
			request := applyJournalRequest{}
			if terminal {
				request = terminalJournalRequest("failure", "callback-error-control", nil, nil)
			}
			called := false
			_, err := f.log.(*dbRevertLog).updateApplyJournal(t.Context(), f.row.ID, request, func(current *models.BatchFileOperation, ledger models.GeneratedFilesJSON) (models.GeneratedFilesJSON, bool, error) {
				called = true
				require.Equal(t, before.ID, current.ID)
				require.Equal(t, before.GeneratedFiles, current.GeneratedFiles)
				require.Equal(t, before.RevertStatus, current.RevertStatus)
				ledger.Delete = append(ledger.Delete, filepath.Join(filepath.Dir(f.primary), "rejected-callback-claim.jpg"))
				ledger.Replacements = nil
				return ledger, true, injected
			})
			require.True(t, called, "failure must come from the admitted callback inside the real transaction")
			require.ErrorIs(t, err, injected)
			require.Equal(t, before, applyAdmissionRead(t, f), "callback error discards its candidate ledger and any terminal marker, preserving every column")
			f.assertUntouched(t)
		})
	}
}

// TestApply_UnauthorizedDuplicateConflict_FinalizesNoOpRow is the codex PR
// #241 batch-2 F2 regression, end-to-end: a ForceUpdate=false intra-batch
// duplicate REJECTION fails the organize step with no OrganizeResult
// (validation conflict — nothing ever executed, nothing mutated) AFTER Begin
// created the revert row. Pre-fix that row lingered failed-with-empty-NewPath
// and every batch revert probed its "" anchor as anchor_missing, so the batch
// could never report fully reverted. The conflict-rejection row now finalizes
// completed-noop — exactly the dup-skip r13 terminal: excluded from revert
// selection across consumers — while the winner's real row unwinds normally.
func TestApply_UnauthorizedDuplicateConflict_FinalizesNoOpRow(t *testing.T) {
	ctx := context.Background()
	repo, fs, _, orchFor, cmdForForce := newW241PrePublishRig(t)

	// Same shared-destination rig, but UNAUTHORIZED (ForceUpdate=false): the
	// loser's observe lands the ConflictDuplicate on its plan and validation
	// rejects it through the ordinary failure pipeline (nil result + error).
	cmdFor := func(movieID, src, name string) ApplyCmd {
		cmd := cmdForForce(movieID, src, name)
		cmd.Organize.ForceUpdate = false
		return cmd
	}

	winnerRes, winnerErr := orchFor().Execute(ctx, cmdFor("ABC-100", "/in/A.mkv", "A.mkv"))
	require.NoError(t, winnerErr)
	require.NotNil(t, winnerRes.OrganizeResult)
	require.True(t, winnerRes.OrganizeResult.Moved)
	assert.Equal(t, []byte("a-bytes"), mustReadW241(t, fs, w241Target))

	loserRes, loserErr := orchFor().Execute(ctx, cmdFor("ABC-200", "/in/B.mkv", "B.mkv"))
	require.Error(t, loserErr, "the unauthorized duplicate is rejected, not skipped")
	require.NotNil(t, loserRes)
	assert.Equal(t, "organize", loserRes.FailedStep)
	assert.Contains(t, loserErr.Error(), "organization validation failed")
	assert.True(t, loserRes.PrePublication,
		"a conflict rejection mutates nothing — the pre-publication marker reaches the caller")
	assert.Nil(t, loserRes.OrganizeResult, "plan rejections keep the established (nil, err) organizer contract")

	// Journal truth: the rejected row is completed-noop with NO anchorless
	// shape — no failed-with-\"\" row left to probe anchor_missing forever.
	rowL := w241Row(t, repo, loserRes.OperationID)
	assert.Equal(t, models.RevertStatusNoOp, rowL.RevertStatus,
		"codex batch-2 F2: conflict-rejection rows get the dup-skip r13 terminal treatment")
	assert.Empty(t, rowL.NewPath)
	assert.False(t, rowL.InPlaceRenamed)
	assert.Equal(t, filepath.FromSlash("/in/ABC-200.nfo"), rowL.NFOPath)
	rowW := w241Row(t, repo, winnerRes.OperationID)
	assert.Equal(t, models.RevertStatusApplied, rowW.RevertStatus)
	assert.Equal(t, w241Target, filepath.ToSlash(rowW.NewPath))

	// RevertBatch reaches fully-reverted math: only the winner's row is
	// processable, it unwinds, and no anchor-missing skip holds the job open.
	reverter := history.NewReverter(fs, repo)
	rb, err := reverter.RevertBatch(ctx, "job-w241")
	require.NoError(t, err)
	assert.Equal(t, 1, rb.Total, "the noop rejection row never enters revert selection")
	assert.Equal(t, 1, rb.Succeeded)
	assert.Zero(t, rb.Skipped, "no anchor_missing outcome — the batch reports fully reverted")
	assert.Zero(t, rb.Failed)
	assert.Equal(t, []byte("a-bytes"), mustReadW241(t, fs, "/in/A.mkv"), "the winner's move unwound")
	assert.Equal(t, []byte("b-bytes"), mustReadW241(t, fs, "/in/B.mkv"),
		"the rejected loser's untouched source is never dislodged")
	exists, err := afero.Exists(fs, filepath.FromSlash(w241Target))
	require.NoError(t, err)
	assert.False(t, exists, "the shared destination is vacated by the winner's revert alone")

	require.Equal(t, models.RevertStatusNoOp, w241Row(t, repo, loserRes.OperationID).RevertStatus,
		"the noop terminal is stable across the winner's revert")
	_, err = reverter.RevertBatch(ctx, "job-w241")
	require.ErrorIs(t, err, history.ErrBatchAlreadyReverted,
		"noop + reverted is the batch's terminal ledger state")
}

type noopPlanOrganizer struct{}

func (noopPlanOrganizer) Organize(_ context.Context, _ organizer.OrganizeCmd) (*organizer.OrganizeResult, error) {
	return &organizer.OrganizeResult{}, nil
}

func (noopPlanOrganizer) PlanOrganize(_ context.Context, cmd organizer.OrganizeCmd) (*organizer.OrganizePlan, error) {
	targetPath := ""
	if cmd.DestDir != "" && cmd.Match.Path != "" {
		targetPath = filepath.Join(cmd.DestDir, filepath.Base(cmd.Match.Path))
	}
	return &organizer.OrganizePlan{
		SourcePath: cmd.Match.Path,
		TargetDir:  cmd.DestDir,
		TargetPath: targetPath,
	}, nil
}

func (noopPlanOrganizer) PlanSourceExists(*organizer.OrganizePlan) bool { return false }

func (noopPlanOrganizer) ExecuteOrganizePlan(*organizer.OrganizePlan, bool, organizer.LinkMode) (*organizer.OrganizeResult, error) {
	return &organizer.OrganizeResult{}, nil
}

func (noopPlanOrganizer) PlanSubtitleMoves(*organizer.OrganizePlan) []models.SubtitleMove { return nil }

func (noopPlanOrganizer) SubtitleSourcePaths(models.FileMatchInfo) []string { return nil }

// stubOrganizer implements organizer.OrganizerInterface
type stubOrganizer struct {
	noopPlanOrganizer
	result *organizer.OrganizeResult
	err    error
}

func (s *stubOrganizer) Organize(_ context.Context, _ organizer.OrganizeCmd) (*organizer.OrganizeResult, error) {
	return s.result, s.err
}

// stubDownloader implements downloader.DownloaderInterface
type stubDownloader struct {
	outcome *downloader.DownloadOutcome
	err     error
}

func (s *stubDownloader) Download(_ context.Context, _ downloader.DownloadCmd) (*downloader.DownloadOutcome, error) {
	return s.outcome, s.err
}

// stubNFOGen implements nfo.GeneratorInterface
type stubNFOGen struct {
	resolvedPath  string
	err           error
	lastVideoPath string
	lastNameCfg   nfo.NFONameConfig
	mergeResult   nfo.MergeWithExistingResult
	merger        nfo.GeneratorInterface
}

func (s *stubNFOGen) Generate(_ context.Context, _ *models.Movie, _, _, _ string, _ []string) error {
	return s.err
}

func (s *stubNFOGen) GenerateAtPath(_ context.Context, _ *models.Movie, _, _ string, _ []string) error {
	return s.err
}

func (s *stubNFOGen) ResolveAndGenerate(_ context.Context, _ *models.Movie, _ string, nameCfg nfo.NFONameConfig, videoPath string, _ []string) (string, error) {
	s.lastVideoPath = videoPath
	s.lastNameCfg = nameCfg
	return s.resolvedPath, s.err
}

func (s *stubNFOGen) MergeWithExistingNFO(movie *models.Movie, opts nfo.MergeWithExistingOptions) nfo.MergeWithExistingResult {
	if s.merger != nil {
		return s.merger.MergeWithExistingNFO(movie, opts)
	}
	if s.mergeResult.Movie != nil || s.mergeResult.Err != nil {
		return s.mergeResult
	}
	return nfo.MergeWithExistingResult{Movie: movie}
}

// stubTagRepo implements database.MovieTagRepositoryInterface
type stubTagRepo struct {
	tags []string
	err  error
}

func (s *stubTagRepo) AddTag(_ context.Context, _, _ string) error     { return nil }
func (s *stubTagRepo) RemoveTag(_ context.Context, _, _ string) error  { return nil }
func (s *stubTagRepo) RemoveAllTags(_ context.Context, _ string) error { return nil }
func (s *stubTagRepo) GetTagsForMovie(_ context.Context, _ string) ([]string, error) {
	return s.tags, s.err
}
func (s *stubTagRepo) GetMoviesWithTag(_ context.Context, _ string) ([]string, error) {
	return nil, nil
}
func (s *stubTagRepo) ListTagsPaginated(_ context.Context, _, _ int) ([]models.MovieTag, error) {
	return nil, nil
}
func (s *stubTagRepo) ListAll(_ context.Context) (map[string][]string, error) { return nil, nil }
func (s *stubTagRepo) ListAllChunked(_ context.Context, _ int) (map[string][]string, error) {
	return nil, nil
}
func (s *stubTagRepo) GetUniqueTagsList(_ context.Context) ([]string, error) { return nil, nil }

func TestApplyOrchImpl_Execute_NilContext(t *testing.T) {
	impl := &applyOrchImpl{
		fs:     afero.NewMemMapFs(),
		nfoGen: &stubNFOGen{},
	}
	result, err := impl.Execute(nil, ApplyCmd{
		Movie:    &models.Movie{ID: "TEST-001", Title: "Test"},
		Match:    defaultMatch(),
		Organize: OrganizeOptions{Skip: true},
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestApplyOrchImpl_Execute_DownloadError(t *testing.T) {
	impl := &applyOrchImpl{
		fs: afero.NewMemMapFs(),
		downloader: &stubDownloader{
			err: errors.New("download failed"),
		},
		nfoGen:    &stubNFOGen{},
		revertLog: noOpRevertLog{},
	}
	result, err := impl.Execute(context.Background(), ApplyCmd{
		Movie:    &models.Movie{ID: "TEST-001", Title: "Test"},
		Match:    defaultMatch(),
		DestPath: "/dest",
		Organize: OrganizeOptions{Skip: true},
		Download: true,
	})
	assert.NoError(t, err, "download failure must not abort the apply pipeline")
	require.NotNil(t, result)
	assert.False(t, result.Steps.Downloaded, "download step should not be marked complete on failure")
	assert.Empty(t, result.FailedStep, "no step should fail when download error is tolerated")
}

func TestApplyOrchImpl_Execute_NFOGenerationError(t *testing.T) {
	impl := &applyOrchImpl{
		fs: afero.NewMemMapFs(),
		nfoGen: &stubNFOGen{
			err: errors.New("nfo generation failed"),
		},
		revertLog: noOpRevertLog{},
	}
	result, err := impl.Execute(context.Background(), ApplyCmd{
		Movie:       &models.Movie{ID: "TEST-001", Title: "Test"},
		Match:       defaultMatch(),
		DestPath:    "/dest",
		Organize:    OrganizeOptions{Skip: true},
		GenerateNFO: true,
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "NFO generation failed")
	require.NotNil(t, result)
	assert.Equal(t, "nfo_generation", result.FailedStep)
}

func TestApplyOrchImpl_Execute_NFOGenerationTagRepoCases(t *testing.T) {
	cases := []struct {
		name    string
		tagRepo database.MovieTagRepositoryInterface
		msg     string
	}{
		{"with_tags", &stubTagRepo{tags: []string{"tag1", "tag2"}}, ""},
		{"tag_repo_error", &stubTagRepo{err: errors.New("tag repo error")}, "NFO generation should succeed even if tag repo fails"},
		{"nil_tag_repo", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			impl := &applyOrchImpl{
				fs:      afero.NewMemMapFs(),
				nfoGen:  &stubNFOGen{resolvedPath: "/dest/TEST-001.nfo"},
				tagRepo: tc.tagRepo,
			}
			result, err := impl.Execute(context.Background(), ApplyCmd{
				Movie:       &models.Movie{ID: "TEST-001", Title: "Test"},
				Match:       defaultMatch(),
				DestPath:    "/dest",
				Organize:    OrganizeOptions{Skip: true},
				GenerateNFO: true,
			})
			assert.NoError(t, err)
			require.NotNil(t, result)
			if tc.msg != "" {
				assert.True(t, result.Steps.NFOGenerated, tc.msg)
			} else {
				assert.True(t, result.Steps.NFOGenerated)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// applyOrchImpl.Execute — dry-run never touches the revert journal (#245)
// ---------------------------------------------------------------------------

func TestApplyOrchImpl_Execute_NFOGenerationThreadsMultipart(t *testing.T) {
	nfoGen := &stubNFOGen{resolvedPath: "/dest/ABC-001.nfo"}
	impl := &applyOrchImpl{
		fs:     afero.NewMemMapFs(),
		nfoGen: nfoGen,
	}
	match := models.FileMatchInfo{
		Path:        "/src/ABC-001-cd1.mp4",
		MovieID:     "ABC-001",
		IsMultiPart: true,
		PartNumber:  1,
		PartSuffix:  "-cd1",
	}
	_, err := impl.Execute(context.Background(), ApplyCmd{
		Movie:       &models.Movie{ID: "ABC-001", Title: "Test"},
		Match:       match,
		DestPath:    "/dest",
		Organize:    OrganizeOptions{Skip: true},
		GenerateNFO: true,
	})
	assert.NoError(t, err)
	assert.Equal(t, 1, nfoGen.lastNameCfg.PartNumber)
	assert.Equal(t, "-cd1", nfoGen.lastNameCfg.PartSuffix)
	assert.True(t, nfoGen.lastNameCfg.IsMultiPart)
}

func cropBoundsFixture() *models.CropBounds {
	return &models.CropBounds{X: 0.1, Y: 0.05, Width: 0.4, Height: 0.9, SourceAspect: 1.5}
}

// Edge branches of the boundary carry/clear: nil merged movie is a no-op;
// absent, non-full-source, or source-less geometry never applies.
func TestApplyMergeBoundary_EdgeCases(t *testing.T) {
	t.Parallel()

	carryPosterCropAcrossMerge(nil, cropBoundsFixture(), true) // no panic

	// No pre-merge geometry: merged movie gains nothing.
	merged := &models.Movie{}
	merged.Poster.PosterURL = "https://cdn/p.jpg"
	carryPosterCropAcrossMerge(merged, nil, false)
	assert.Nil(t, merged.Poster.PosterCropBounds)
	assert.False(t, merged.Poster.PosterCropSourceFull)

	// Retain full-source intent so a merge-provided URL cannot bypass identity verification.
	merged2 := &models.Movie{}
	carryPosterCropAcrossMerge(merged2, cropBoundsFixture(), true)
	assert.Equal(t, cropBoundsFixture(), merged2.Poster.PosterCropBounds)

}

// dupGateCountingDownloader counts media-download invocations.
type dupGateCountingDownloader struct {
	stubDownloader
	calls atomic.Int32
}

func (d *dupGateCountingDownloader) Download(ctx context.Context, cmd downloader.DownloadCmd) (*downloader.DownloadOutcome, error) {
	d.calls.Add(1)
	return d.stubDownloader.Download(ctx, cmd)
}

// dupGateCountingNFOGen counts NFO write and merge invocations.
type dupGateCountingNFOGen struct {
	stubNFOGen
	calls      atomic.Int32
	mergeCalls atomic.Int32
}

func (g *dupGateCountingNFOGen) ResolveAndGenerate(ctx context.Context, movie *models.Movie, destDir string, nameCfg nfo.NFONameConfig, videoPath string, tags []string) (string, error) {
	g.calls.Add(1)
	return g.stubNFOGen.ResolveAndGenerate(ctx, movie, destDir, nameCfg, videoPath, tags)
}

func (g *dupGateCountingNFOGen) MergeWithExistingNFO(movie *models.Movie, opts nfo.MergeWithExistingOptions) nfo.MergeWithExistingResult {
	g.mergeCalls.Add(1)
	return g.stubNFOGen.MergeWithExistingNFO(movie, opts)
}

// dupGateCapturingRevertLog records the ApplyResults handed to the journal so
// the strict no-op surface of a skipped duplicate is assertable without a DB.
type dupGateCapturingRevertLog struct {
	noOpRevertLog
	mu        sync.Mutex
	completed []*ApplyResult
	failed    []*ApplyResult
}

func (l *dupGateCapturingRevertLog) Begin(context.Context, ApplyCmd) (OperationID, error) {
	return "dup-gate-op", nil
}

func (l *dupGateCapturingRevertLog) Complete(_ context.Context, _ OperationID, result *ApplyResult) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.completed = append(l.completed, result)
	return nil
}

func (l *dupGateCapturingRevertLog) CompleteFailed(_ context.Context, _ OperationID, result *ApplyResult) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failed = append(l.failed, result)
	return nil
}

func dupGateSkippedResult() *organizer.OrganizeResult {
	return &organizer.OrganizeResult{
		OriginalPath:     "/in/B.mkv",
		NewPath:          "/dest/shared/shared.mkv",
		FolderPath:       "/dest/shared",
		FileName:         "shared.mkv",
		Moved:            false,
		DuplicateSkipped: true,
		Warnings:         []string{"duplicate destination within batch: /dest/shared/shared.mkv already claimed by /in/A.mkv (overwrite authorized)"},
	}
}

// countingWritesFs wraps a base afero.Fs and counts CONTENTFUL writes
// (Write calls delivering bytes) per slash-normalized path — the precise
// observable for "exactly one producer wrote this artifact".
type countingWritesFs struct {
	afero.Fs
	mu     sync.Mutex
	writes map[string]int
}

func (c *countingWritesFs) Create(name string) (afero.File, error) {
	f, err := c.Fs.Create(name)
	if err != nil {
		return nil, err
	}
	return &countingWritesFile{File: f, owner: c, name: filepath.ToSlash(name)}, nil
}

func (c *countingWritesFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	f, err := c.Fs.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_APPEND|os.O_CREATE|os.O_TRUNC) != 0 {
		return &countingWritesFile{File: f, owner: c, name: filepath.ToSlash(name)}, nil
	}
	return f, nil
}

func (c *countingWritesFs) Rename(oldname, newname string) error {
	if err := c.Fs.Rename(oldname, newname); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.writes[filepath.ToSlash(oldname)]; n > 0 {
		c.writes[filepath.ToSlash(newname)] += n
	}
	return nil
}

func (c *countingWritesFs) count(path string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writes[filepath.ToSlash(path)]
}

func (c *countingWritesFs) record(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writes[filepath.ToSlash(name)]++
}

type countingWritesFile struct {
	afero.File
	owner *countingWritesFs
	name  string
}

func (f *countingWritesFile) Write(p []byte) (int, error) {
	n, err := f.File.Write(p)
	if n > 0 {
		f.owner.record(f.name)
	}
	return n, err
}

func (f *countingWritesFile) WriteString(s string) (int, error) {
	n, err := f.File.WriteString(s)
	if n > 0 {
		f.owner.record(f.name)
	}
	return n, err
}

// stubRevertLog is a test double for RevertLog that records calls.
type stubRevertLog struct {
	beginCalls    int
	beginErr      error
	completeCalls []string
}

var errTestBegin = errTestBeginKind("begin failed")

type errTestBeginKind string

func (e errTestBeginKind) Error() string { return string(e) }

func (s *stubRevertLog) Begin(_ context.Context, _ ApplyCmd) (OperationID, error) {
	s.beginCalls++
	if s.beginErr != nil {
		return "", s.beginErr
	}
	return "op-42", nil
}

func (s *stubRevertLog) CaptureSnapshot(_ context.Context, _ OperationID, _ ApplyCmd) {
	// no-op stub
}

func (s *stubRevertLog) Complete(_ context.Context, opID OperationID, _ *ApplyResult) error {
	s.completeCalls = append(s.completeCalls, opID)
	return nil
}

func (s *stubRevertLog) CompleteFailed(_ context.Context, opID OperationID, _ *ApplyResult) error {
	s.completeCalls = append(s.completeCalls, opID)
	return nil
}

func (s *stubRevertLog) ConfirmReplacement(_ context.Context, _ OperationID, _, _ string) error {
	return nil
}

func (s *stubRevertLog) MarkReplacementRestorePending(_ context.Context, _ OperationID, _, _ string) error {
	return nil
}

func (s *stubRevertLog) MarkReplacementRestorePendingKind(_ context.Context, _ OperationID, _, _, _ string) error {
	return nil
}

func (s *stubRevertLog) ReleaseReplacement(_ context.Context, _ OperationID, _, _ string) error {
	return nil
}

func (s *stubRevertLog) RecordReplacement(_ context.Context, _ OperationID, _, _ string, _ ...models.ReplacementBackupFacts) error {
	return nil
}

func (s *stubRevertLog) RecordMoveIntent(context.Context, OperationID, string, string) error {
	return nil
}

func (s *stubRevertLog) RecordDeleteIntent(context.Context, OperationID, []models.DeleteEntry) error {
	return nil
}

func (s *stubRevertLog) ReconcileMoveIntents(context.Context, OperationID, []models.FileMove) error {
	return nil
}

func (s *stubRevertLog) ReconcileDeleteIntents(context.Context, OperationID, []string) error {
	return nil
}

func (s *stubRevertLog) FinalizeDeleteIntentCopyDigest(context.Context, OperationID, string, string) error {
	return nil
}

// In-place duplicate-failure e2e rig for codex P1 (PR #241): a REAL sqlite
// revert log + apply orchestrators over ONE memfs, an in-place organizer
// (literal "shared"/"vidfile" formats make both primed claimants land on ONE
// canonical target directory + file regardless of movie ID), and both source
// trees seeded. Every video file name carries match.MovieID ("vidfile") so
// the source folders stay dedicated; the optional foreign plant pre-occupies
// the owner's inner target name inside its old directory.
const (
	w241IPOwnerSrc    = "/pool/oldA/vidfile ownA.mkv"
	w241IPStandbySrc  = "/pool/oldB/vidfile ownB.mkv"
	w241IPPlant       = "/pool/oldA/vidfile.mkv"
	w241IPTargetDir   = "/pool/shared"
	w241IPTarget      = "/pool/shared/vidfile.mkv"
	w241IPOwnerSurviv = "/pool/shared/vidfile ownA.mkv"
)

func newW241InPlaceRig(t *testing.T, withPlant bool) (repo *database.BatchFileOperationRepository, base afero.Fs, tracker *organizer.DuplicateTracker, orchFor func(orgFs afero.Fs) *applyOrchImpl, cmdFor func(movieID, src, name string, force bool) ApplyCmd) {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo = database.NewBatchFileOperationRepository(db)
	base = afero.NewMemMapFs()
	rl := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "job-w241-ip", base, nil, nil)

	require.NoError(t, base.MkdirAll(filepath.FromSlash("/pool/oldA"), 0o755))
	require.NoError(t, base.MkdirAll(filepath.FromSlash("/pool/oldB"), 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.FromSlash(w241IPOwnerSrc), []byte("a-bytes"), 0o644))
	require.NoError(t, afero.WriteFile(base, filepath.FromSlash(w241IPStandbySrc), []byte("b-bytes"), 0o644))
	if withPlant {
		require.NoError(t, afero.WriteFile(base, filepath.FromSlash(w241IPPlant), []byte("plant-bytes"), 0o644))
	}

	m, err := matcher.NewMatcher(&matcher.Config{RegexEnabled: false})
	require.NoError(t, err)
	tracker = primeW241InPlaceTracker(t)
	orchFor = func(orgFs afero.Fs) *applyOrchImpl {
		if orgFs == nil {
			orgFs = base
		}
		org := organizer.NewOrganizer(orgFs, &organizer.Config{
			FolderFormat:  "shared",
			FileFormat:    "vidfile",
			RenameFile:    true,
			OperationMode: operationmode.OperationModeInPlace,
		}, nil, m)
		return &applyOrchImpl{fs: base, organizer: org, revertLog: rl, nfoGen: &stubNFOGen{}}
	}
	cmdFor = func(movieID, src, name string, force bool) ApplyCmd {
		return ApplyCmd{
			Movie:    &models.Movie{ID: movieID, Title: movieID + " Title"},
			Match:    models.FileMatchInfo{MovieID: "vidfile", Path: src, Name: name, Extension: ".mkv"},
			DestPath: "/dest",
			Organize: OrganizeOptions{MoveFiles: true, ForceUpdate: force, DuplicateTracker: tracker},
		}
	}
	return repo, base, tracker, orchFor, cmdFor
}

// primeW241InPlaceTracker primes the two moving claimants of the shared
// in-place target, owner first, with the case-sensitivity probe frozen so
// canonical keys derive identically on every platform.
func primeW241InPlaceTracker(t *testing.T) *organizer.DuplicateTracker {
	t.Helper()
	prev := fsutil.CaseSensitiveProbe
	fsutil.CaseSensitiveProbe = func(string) (bool, error) { return true, nil }
	fsutil.ResetCaseSensitivityCache()
	t.Cleanup(func() {
		fsutil.CaseSensitiveProbe = prev
		fsutil.ResetCaseSensitivityCache()
	})
	tracker := organizer.NewDuplicateTracker(false)
	tracker.PrimeBatch([]organizer.DuplicatePriming{
		{SourcePath: w241IPOwnerSrc, TargetPath: w241IPTarget, WillMove: true},
		{SourcePath: w241IPStandbySrc, TargetPath: w241IPTarget, WillMove: true},
	})
	return tracker
}

// w241IPRead reads path through the test's slash spelling, Windows-safe.
func w241IPRead(t *testing.T, fs afero.Fs, path string) []byte {
	t.Helper()
	data, err := afero.ReadFile(fs, filepath.FromSlash(path))
	require.NoError(t, err)
	return data
}

func w241IPExists(t *testing.T, fs afero.Fs, path string) bool {
	t.Helper()
	exists, err := afero.Exists(fs, filepath.FromSlash(path))
	require.NoError(t, err)
	return exists
}

func TestApply_InPlaceRenameSurvived_SettlesAndJournalsActualBytes(t *testing.T) {
	ctx := context.Background()
	repo, base, _, orchFor, cmdFor := newW241InPlaceRig(t, true)

	var fired atomic.Bool
	poison := &hookFS{
		Fs: base,
		onRename: func(oldname, newname string) error {
			if filepath.Clean(oldname) == filepath.Clean("/pool/shared") && filepath.Clean(newname) == filepath.Clean("/pool/oldA") && fired.CompareAndSwap(false, true) {
				return &os.PathError{Op: "rename", Path: oldname, Err: syscall.EACCES}
			}
			return base.Rename(oldname, newname)
		},
	}
	failRes, failErr := orchFor(poison).Execute(ctx, cmdFor("ABC-100", w241IPOwnerSrc, "vidfile ownA.mkv", false))
	require.Error(t, failErr)
	assert.False(t, fsutil.PublishCompleted(failErr), "the inner publish never landed")
	assert.True(t, fired.Load(), "the rollback rename was attempted and refused")
	require.NotNil(t, failRes)
	assert.False(t, failRes.PrePublication,
		"a surviving rename is NOT pre-publication — journal semantics stand")
	require.NotNil(t, failRes.OrganizeResult)
	assert.False(t, failRes.OrganizeResult.PrePublication)
	assert.True(t, failRes.OrganizeResult.InPlaceRenamed, "the directory rename survived")
	assert.Equal(t, filepath.FromSlash(w241IPOwnerSurviv), failRes.OrganizeResult.NewPath,
		"the result names where the bytes actually went")

	// On disk: the shared directory stands with the owner's file at its OLD
	// name beside the foreign plant; the owner's original path is gone.
	assert.True(t, w241IPExists(t, base, w241IPTargetDir))
	assert.Equal(t, []byte("a-bytes"), w241IPRead(t, base, w241IPOwnerSurviv))
	assert.Equal(t, []byte("plant-bytes"), w241IPRead(t, base, filepath.Join(w241IPTargetDir, filepath.Base(w241IPPlant))))
	assert.False(t, w241IPExists(t, base, "/pool/oldA"))

	// SETTLED claim: the authorized standby never promotes onto the surviving
	// directory — its own in-place plan refuses the occupied directory name
	// (in-place never swaps a foreign folder, #224); its bytes stay home and
	// its row finalizes completed-noop like every pre-publication terminal.
	standbyRes, standbyErr := orchFor(nil).Execute(ctx, cmdFor("ABC-200", w241IPStandbySrc, "vidfile ownB.mkv", true))
	require.Error(t, standbyErr)
	assert.Contains(t, filepath.ToSlash(standbyErr.Error()), w241IPTargetDir,
		"the surviving directory refuses the standby's rename")
	require.NotNil(t, standbyRes)
	assert.True(t, standbyRes.PrePublication,
		"the standby published nothing either")
	rowS := w241Row(t, repo, standbyRes.OperationID)
	assert.Equal(t, models.RevertStatusNoOp, rowS.RevertStatus)
	assert.Equal(t, []byte("b-bytes"), w241IPRead(t, base, w241IPStandbySrc),
		"the standby's bytes never left its source")

	// Journal truth: the failed owner's row kept journal semantics, named at
	// the bytes' actual location, revertable-failed.
	rowF := w241Row(t, repo, failRes.OperationID)
	assert.Equal(t, models.RevertStatusFailed, rowF.RevertStatus)
	assert.Equal(t, w241IPOwnerSurviv, filepath.ToSlash(rowF.NewPath),
		"the journal names where the bytes actually went")
	assert.True(t, rowF.InPlaceRenamed)
	assert.Equal(t, "/pool/oldA", filepath.ToSlash(rowF.OriginalDirPath))

	// Reverting the failed owner unwinds EXACTLY the surviving mutation: the
	// directory rename inverts, both files return byte-intact, and no
	// standby-owned name is ever touched.
	reverter := history.NewReverter(base, repo)
	rb, err := reverter.RevertScrape(ctx, "job-w241-ip", "ABC-100")
	require.NoError(t, err)
	require.Equal(t, 1, rb.Total)
	assert.Equal(t, 1, rb.Succeeded)
	assert.Equal(t, []byte("a-bytes"), w241IPRead(t, base, w241IPOwnerSrc),
		"the owner's file returned to its original path")
	assert.Equal(t, []byte("plant-bytes"), w241IPRead(t, base, w241IPPlant),
		"the foreign plant returned inside the restored directory")
	assert.False(t, w241IPExists(t, base, w241IPTargetDir),
		"the surviving rename unwound — nothing left at the shared name")
	assert.Equal(t, []byte("b-bytes"), w241IPRead(t, base, w241IPStandbySrc))

	// Nothing revertable remains: the standby's row was completed-noop, the
	// owner's row reverted.
	_, err = reverter.RevertBatch(ctx, "job-w241-ip")
	require.ErrorIs(t, err, history.ErrBatchAlreadyReverted)
}

// primingStubOrganizer implements organizer.OrganizerInterface plus the
// read-only priming seam (PlanOrganize + PlanSourceExists) the workflow's
// planning leg asserts on (codex r2 P2).
type primingStubOrganizer struct {
	noopPlanOrganizer
	plan        *organizer.OrganizePlan
	planErr     error
	sourceGone  bool // PlanSourceExists reports false (source vanished)
	existsCalls int
	gotCmd      organizer.OrganizeCmd
}

func (p *primingStubOrganizer) Organize(context.Context, organizer.OrganizeCmd) (*organizer.OrganizeResult, error) {
	return &organizer.OrganizeResult{}, nil
}

func (p *primingStubOrganizer) PlanOrganize(_ context.Context, cmd organizer.OrganizeCmd) (*organizer.OrganizePlan, error) {
	p.gotCmd = cmd
	return p.plan, p.planErr
}

func (p *primingStubOrganizer) PlanSourceExists(*organizer.OrganizePlan) bool {
	p.existsCalls++
	return !p.sourceGone
}

// recordingPrimingOrch is an applyOrchestrator fake recording priming calls.
type recordingPrimingOrch struct {
	prim  organizer.DuplicatePriming
	err   error
	calls int
}

func (r *recordingPrimingOrch) Execute(context.Context, ApplyCmd) (*ApplyResult, error) {
	return &ApplyResult{}, nil
}

func (r *recordingPrimingOrch) planDuplicatePriming(context.Context, ApplyCmd) (organizer.DuplicatePriming, error) {
	r.calls++
	return r.prim, r.err
}

func TestNoOpApplyOrchestrator_PlanDuplicatePriming(t *testing.T) {
	prim, err := noOpApplyOrchestrator{}.planDuplicatePriming(context.Background(), ApplyCmd{})
	assert.NoError(t, err)
	assert.Equal(t, organizer.DuplicatePriming{}, prim, "an unconfigured apply registers no claims")
}

func TestApplyOrch_PlanDuplicatePriming(t *testing.T) {
	ctx := context.Background()
	cmd := ApplyCmd{
		Movie:    &models.Movie{ID: "ABC-123"},
		Match:    models.FileMatchInfo{Path: "/in/A.mkv", Name: "A.mkv", Extension: ".mkv", MovieID: "ABC-123"},
		DestPath: "/dest",
		Organize: OrganizeOptions{MoveFiles: true, ForceUpdate: true, LinkMode: organizer.LinkModeHard, ForceRenameFile: true},
		DryRun:   true,
	}

	newOrch := func(org organizer.OrganizerInterface) *applyOrchImpl {
		return newApplyOrchestrator(afero.NewMemMapFs(), org, nil, nil, ApplyConfig{}, nil, nil, nil, nil)
	}

	t.Run("skipped organize registers no claim and never plans", func(t *testing.T) {
		org := &primingStubOrganizer{planErr: errors.New("must not be called")}
		prim, err := newOrch(org).planDuplicatePriming(ctx, ApplyCmd{Organize: OrganizeOptions{Skip: true}})
		assert.NoError(t, err)
		assert.Equal(t, organizer.DuplicatePriming{}, prim)
		assert.Equal(t, organizer.OrganizeCmd{}, org.gotCmd, "the planner is untouched for skipped runs")
	})

	t.Run("an organizer without the planning seam registers no claim", func(t *testing.T) {
		prim, err := newOrch(&stubOrganizer{}).planDuplicatePriming(ctx, cmd)
		assert.NoError(t, err)
		assert.Equal(t, organizer.DuplicatePriming{}, prim)
	})

	t.Run("plan errors propagate", func(t *testing.T) {
		planErr := errors.New("template boom")
		_, err := newOrch(&primingStubOrganizer{planErr: planErr}).planDuplicatePriming(ctx, cmd)
		assert.ErrorIs(t, err, planErr)
	})

	t.Run("successful planning maps the claim and the mirrored command", func(t *testing.T) {
		org := &primingStubOrganizer{plan: &organizer.OrganizePlan{
			SourcePath: "/in/A.mkv", TargetPath: "/dest/ABC-123/ABC-123.mkv", WillMove: true,
		}}
		prim, err := newOrch(org).planDuplicatePriming(ctx, cmd)
		require.NoError(t, err)
		assert.Equal(t, organizer.DuplicatePriming{
			SourcePath: "/in/A.mkv",
			TargetPath: "/dest/ABC-123/ABC-123.mkv",
			WillMove:   true,
		}, prim)
		// The planning command mirrors stepOrganize's assembly — minus the
		// duplicate tracker itself, which only execution registers against.
		assert.Equal(t, "/dest", org.gotCmd.DestDir)
		assert.Equal(t, "/in/A.mkv", org.gotCmd.Match.Path)
		assert.True(t, org.gotCmd.ForceUpdate)
		assert.True(t, org.gotCmd.MoveFiles)
		assert.True(t, org.gotCmd.DryRun)
		assert.True(t, org.gotCmd.ForceRenameFile)
		assert.Equal(t, organizer.LinkModeHard, org.gotCmd.LinkMode)
		assert.Nil(t, org.gotCmd.DuplicateTracker, "planning must not observe against the run's tracker")
		assert.Equal(t, 1, org.existsCalls, "a movable plan with a non-empty target is existence-checked before claiming")
	})

	t.Run("a claimant whose source vanished at priming registers no claim", func(t *testing.T) {
		org := &primingStubOrganizer{
			plan:       &organizer.OrganizePlan{SourcePath: "/in/A.mkv", TargetPath: "/dest/ABC-123/ABC-123.mkv", WillMove: true},
			sourceGone: true,
		}
		prim, err := newOrch(org).planDuplicatePriming(ctx, cmd)
		assert.NoError(t, err, "a vanished source is not a planning error — the worker fails with the identical plan/validation error later")
		assert.Equal(t, organizer.DuplicatePriming{}, prim,
			"codex r2 P2: an inexecutable plan must never own the canonical key at priming time")
		assert.Equal(t, 1, org.existsCalls)
	})

	t.Run("residents are existence-checked pre-park (codex P2, PR #241 F1)", func(t *testing.T) {
		// A VERIFIED resident parks normally — the F1 gate keeps stationary
		// claims exactly as they were when the source is present.
		org := &primingStubOrganizer{plan: &organizer.OrganizePlan{
			SourcePath: "/dest/ABC-123/ABC-123.mkv", TargetPath: "/dest/ABC-123/ABC-123.mkv", WillMove: false,
		}}
		prim, err := newOrch(org).planDuplicatePriming(ctx, cmd)
		require.NoError(t, err)
		assert.Equal(t, organizer.DuplicatePriming{
			SourcePath: "/dest/ABC-123/ABC-123.mkv", TargetPath: "/dest/ABC-123/ABC-123.mkv", WillMove: false,
		}, prim)
		assert.Equal(t, 1, org.existsCalls, "the source-existence gate covers residents too")

		// An unverifiable resident never parks: its born-settled ghost claim
		// would otherwise seal the key for the whole run (codex P2, PR #241
		// F1) — the residual priming→worker vanish window is covered by the
		// resident's own failure releasing its parked claim.
		gone := &primingStubOrganizer{
			plan:       &organizer.OrganizePlan{SourcePath: "/dest/ABC-123/ABC-123.mkv", TargetPath: "/dest/ABC-123/ABC-123.mkv", WillMove: false},
			sourceGone: true,
		}
		prim, err = newOrch(gone).planDuplicatePriming(ctx, cmd)
		require.NoError(t, err)
		assert.Equal(t, organizer.DuplicatePriming{}, prim,
			"a resident whose source vanished at priming never parks a ghost claim")
		assert.Equal(t, 1, gone.existsCalls)
	})

	t.Run("empty-target plans never reach the existence check", func(t *testing.T) {
		org := &primingStubOrganizer{plan: &organizer.OrganizePlan{
			SourcePath: "/in/A.mkv", TargetPath: "", WillMove: true,
		}}
		prim, err := newOrch(org).planDuplicatePriming(ctx, cmd)
		require.NoError(t, err)
		assert.Equal(t, "", prim.TargetPath)
		assert.Equal(t, 0, org.existsCalls, "empty-target primings register nothing, so existence is irrelevant")
	})
}

// TestWorkflow_PlanDuplicatePriming_Delegates pins the Workflow composition
// root routing of the optional priming seam (#240 finding A).
func TestWorkflow_PlanDuplicatePriming_Delegates(t *testing.T) {
	rec := &recordingPrimingOrch{
		prim: organizer.DuplicatePriming{SourcePath: "/in/A.mkv", TargetPath: "/dest/x.mkv", WillMove: true},
	}
	w := &Workflow{apply: rec}
	prim, err := w.PlanDuplicatePriming(context.Background(), ApplyCmd{})
	require.NoError(t, err)
	assert.Equal(t, rec.prim, prim)
	assert.Equal(t, 1, rec.calls, "exactly one delegated planning call")

	rec.err = errors.New("plan boom")
	_, err = w.PlanDuplicatePriming(context.Background(), ApplyCmd{})
	assert.ErrorIs(t, err, rec.err)
}

func TestOrganizeOptions_HasExpectedFields(t *testing.T) {
	opts := OrganizeOptions{
		Skip:        true,
		MoveFiles:   true,
		LinkMode:    organizer.LinkModeHard,
		ForceUpdate: true,
	}
	assert.True(t, opts.Skip)
	assert.True(t, opts.MoveFiles)
	assert.Equal(t, organizer.LinkModeHard, opts.LinkMode)
	assert.True(t, opts.ForceUpdate)
}

func TestApplyCmd_Fields(t *testing.T) {
	cmd := ApplyCmd{
		Movie:           &models.Movie{ID: "TEST-001"},
		Match:           models.FileMatchInfo{MovieID: "TEST-001"},
		DestPath:        "/dest",
		DryRun:          true,
		Organize:        OrganizeOptions{Skip: true},
		Merge:           MergeOptions{ForceOverwrite: true},
		Download:        true,
		GenerateNFO:     true,
		DisplayTitleSrc: &models.Movie{ID: "TEST-001"},
	}
	assert.NotNil(t, cmd.Movie)
	assert.Equal(t, "TEST-001", cmd.Match.MovieID)
	assert.Equal(t, "/dest", cmd.DestPath)
	assert.True(t, cmd.DryRun)
	assert.True(t, cmd.Organize.Skip)
	assert.True(t, cmd.Merge.ForceOverwrite)
	assert.True(t, cmd.Download)
	assert.True(t, cmd.GenerateNFO)
	assert.NotNil(t, cmd.DisplayTitleSrc)
}
