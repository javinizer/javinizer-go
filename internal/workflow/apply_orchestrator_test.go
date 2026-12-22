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

type publicationNoMutationFS struct {
	afero.Fs
	writes int
}

func (f *publicationNoMutationFS) deny() error                                { f.writes++; return os.ErrPermission }
func (f *publicationNoMutationFS) Remove(string) error                        { return f.deny() }
func (f *publicationNoMutationFS) RemoveAll(string) error                     { return f.deny() }
func (f *publicationNoMutationFS) Rename(string, string) error                { return f.deny() }
func (f *publicationNoMutationFS) Mkdir(string, os.FileMode) error            { return f.deny() }
func (f *publicationNoMutationFS) MkdirAll(string, os.FileMode) error         { return f.deny() }
func (f *publicationNoMutationFS) Create(string) (afero.File, error)          { return nil, f.deny() }
func (f *publicationNoMutationFS) Chmod(string, os.FileMode) error            { return f.deny() }
func (f *publicationNoMutationFS) Chown(string, int, int) error               { return f.deny() }
func (f *publicationNoMutationFS) Chtimes(string, time.Time, time.Time) error { return f.deny() }
func (f *publicationNoMutationFS) OpenFile(p string, flag int, m os.FileMode) (afero.File, error) {
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0 {
		return nil, f.deny()
	}
	return f.Fs.OpenFile(p, flag, m)
}

type noopPlanOrganizer struct{}

func (noopPlanOrganizer) Organize(context.Context, organizer.OrganizeCmd) (*organizer.OrganizeResult, error) {
	return &organizer.OrganizeResult{}, nil
}
func (noopPlanOrganizer) PlanOrganize(_ context.Context, c organizer.OrganizeCmd) (*organizer.OrganizePlan, error) {
	tp := ""
	if c.DestDir != "" && c.Match.Path != "" {
		tp = filepath.Join(c.DestDir, filepath.Base(c.Match.Path))
	}
	return &organizer.OrganizePlan{SourcePath: c.Match.Path, TargetDir: c.DestDir, TargetPath: tp}, nil
}
func (noopPlanOrganizer) PlanSourceExists(*organizer.OrganizePlan) bool { return false }
func (noopPlanOrganizer) ExecuteOrganizePlan(*organizer.OrganizePlan, bool, organizer.LinkMode) (*organizer.OrganizeResult, error) {
	return &organizer.OrganizeResult{}, nil
}
func (noopPlanOrganizer) PlanSubtitleMoves(*organizer.OrganizePlan) []models.SubtitleMove { return nil }
func (noopPlanOrganizer) SubtitleSourcePaths(models.FileMatchInfo) []string               { return nil }

type stubOrganizer struct {
	noopPlanOrganizer
	result       *organizer.OrganizeResult
	err, pErr    error
	calls, exN   int
	plan         *organizer.OrganizePlan
	hasPlan, go_ bool
}
type stubDownloader struct {
	outcome *downloader.DownloadOutcome
	err     error
}
type stubNFOGen struct {
	resolvedPath, lastVideoPath string
	err                         error
	lastNameCfg                 nfo.NFONameConfig
	mergeResult                 nfo.MergeWithExistingResult
	merger                      nfo.GeneratorInterface
}
type g4StubTagRepo struct {
	database.MovieTagRepositoryInterface
	tags []string
	err  error
}
type dupGateCountingDownloader struct {
	stubDownloader
	calls atomic.Int32
}
type dupGateCountingNFOGen struct {
	stubNFOGen
	calls, mergeCalls atomic.Int32
}
type dupGateCapturingRevertLog struct {
	noOpRevertLog
	mu                sync.Mutex
	completed, failed []*ApplyResult
}
type g4HookLog struct {
	RevertLog
	beginErr   error
	onBegin    func()
	onComplete func(context.Context, OperationID, *ApplyResult) error
	onFail     func(context.Context) error
}
type g4RecPrimingOrch struct {
	prim  organizer.DuplicatePriming
	err   error
	calls int
}

func (s *stubOrganizer) Organize(context.Context, organizer.OrganizeCmd) (*organizer.OrganizeResult, error) {
	s.calls++
	return s.result, s.err
}
func (s *stubOrganizer) PlanOrganize(ctx context.Context, c organizer.OrganizeCmd) (*organizer.OrganizePlan, error) {
	if s.hasPlan {
		return s.plan, s.pErr
	}
	return s.noopPlanOrganizer.PlanOrganize(ctx, c)
}
func (s *stubOrganizer) PlanSourceExists(*organizer.OrganizePlan) bool {
	if s.hasPlan {
		s.exN++
		return !s.go_
	}
	return false
}
func (s *stubDownloader) Download(context.Context, downloader.DownloadCmd) (*downloader.DownloadOutcome, error) {
	return s.outcome, s.err
}
func (s *stubNFOGen) Generate(context.Context, *models.Movie, string, string, string, []string) error {
	return s.err
}
func (s *stubNFOGen) GenerateAtPath(context.Context, *models.Movie, string, string, []string) error {
	return s.err
}
func (s *stubNFOGen) ResolveAndGenerate(_ context.Context, _ *models.Movie, _ string, nc nfo.NFONameConfig, vp string, _ []string) (string, error) {
	s.lastVideoPath, s.lastNameCfg = vp, nc
	return s.resolvedPath, s.err
}
func (s *stubNFOGen) MergeWithExistingNFO(m *models.Movie, o nfo.MergeWithExistingOptions) nfo.MergeWithExistingResult {
	if s.merger != nil {
		return s.merger.MergeWithExistingNFO(m, o)
	}
	if s.mergeResult.Movie != nil || s.mergeResult.Err != nil {
		return s.mergeResult
	}
	return nfo.MergeWithExistingResult{Movie: m}
}
func (s *g4StubTagRepo) GetTagsForMovie(context.Context, string) ([]string, error) {
	return s.tags, s.err
}
func (d *dupGateCountingDownloader) Download(ctx context.Context, c downloader.DownloadCmd) (*downloader.DownloadOutcome, error) {
	d.calls.Add(1)
	return d.stubDownloader.Download(ctx, c)
}
func (g *dupGateCountingNFOGen) ResolveAndGenerate(ctx context.Context, m *models.Movie, d string, nc nfo.NFONameConfig, vp string, tags []string) (string, error) {
	g.calls.Add(1)
	return g.stubNFOGen.ResolveAndGenerate(ctx, m, d, nc, vp, tags)
}
func (g *dupGateCountingNFOGen) MergeWithExistingNFO(m *models.Movie, o nfo.MergeWithExistingOptions) nfo.MergeWithExistingResult {
	g.mergeCalls.Add(1)
	return g.stubNFOGen.MergeWithExistingNFO(m, o)
}
func (l *dupGateCapturingRevertLog) Begin(context.Context, ApplyCmd) (OperationID, error) {
	return "dup-gate-op", nil
}
func (l *dupGateCapturingRevertLog) Complete(_ context.Context, _ OperationID, r *ApplyResult) error {
	l.mu.Lock()
	l.completed = append(l.completed, r)
	l.mu.Unlock()
	return nil
}
func (l *dupGateCapturingRevertLog) CompleteFailed(_ context.Context, _ OperationID, r *ApplyResult) error {
	l.mu.Lock()
	l.failed = append(l.failed, r)
	l.mu.Unlock()
	return nil
}
func dupGateSkippedResult() *organizer.OrganizeResult {
	return &organizer.OrganizeResult{OriginalPath: "/in/B.mkv", NewPath: "/dest/shared/shared.mkv", FolderPath: "/dest/shared", FileName: "shared.mkv", DuplicateSkipped: true, Warnings: []string{"duplicate destination within batch"}}
}
func (l *g4HookLog) CaptureSnapshot(context.Context, OperationID, ApplyCmd) {}
func (l *g4HookLog) Begin(ctx context.Context, cmd ApplyCmd) (OperationID, error) {
	if l.onBegin != nil {
		l.onBegin()
	}
	if l.beginErr != nil {
		return "", l.beginErr
	}
	if l.RevertLog != nil {
		return l.RevertLog.Begin(ctx, cmd)
	}
	return "1", nil
}
func (l *g4HookLog) Complete(ctx context.Context, id OperationID, r *ApplyResult) error {
	if l.onComplete != nil {
		return l.onComplete(ctx, id, r)
	}
	return l.RevertLog.Complete(ctx, id, r)
}
func (l *g4HookLog) CompleteFailed(ctx context.Context, id OperationID, r *ApplyResult) error {
	if l.onFail != nil {
		return l.onFail(ctx)
	}
	if l.RevertLog != nil {
		return l.RevertLog.CompleteFailed(ctx, id, r)
	}
	return nil
}
func (r *g4RecPrimingOrch) Execute(context.Context, ApplyCmd) (*ApplyResult, error) {
	return &ApplyResult{}, nil
}
func (r *g4RecPrimingOrch) planDuplicatePriming(context.Context, ApplyCmd) (organizer.DuplicatePriming, error) {
	r.calls++
	return r.prim, r.err
}

func g4SQLiteHooks(t *testing.T, db *database.DB, update func(int, string, string, int64), commit func() int) func() {
	t.Helper()
	sqlDB := g4Ok(db.DB.DB())
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	set := func(u func(int, string, string, int64), c func() int) {
		conn := g4Ok(sqlDB.Conn(context.Background()))
		g4NoErr(t, conn.Raw(func(raw any) error {
			sc := raw.(*sqlite3.SQLiteConn)
			sc.RegisterUpdateHook(u)
			sc.RegisterCommitHook(c)
			return nil
		}), conn.Close())
	}
	set(update, commit)
	clear := func() { set(nil, nil) }
	t.Cleanup(clear)
	return clear
}

func g4LedgerOf(t *testing.T, row *models.BatchFileOperation) models.GeneratedFilesJSON {
	t.Helper()
	return g4Ok(models.ParseGeneratedFiles(row.GeneratedFiles))
}

func g4UpdateLedger(t *testing.T, repo *database.BatchFileOperationRepository, id uint, mutate func(*models.GeneratedFilesJSON)) {
	t.Helper()
	require.NoError(t, repo.UpdateJournalInTx(t.Context(), id, func(cur *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		l, err := models.ParseGeneratedFiles(cur.GeneratedFiles)
		if err == nil {
			mutate(&l)
		}
		return l, true, err
	}))
}

type g4AtomicFix struct {
	pubDB                                   *database.DB
	pub, obs                                *database.BatchFileOperationRepository
	row                                     *models.BatchFileOperation
	id, kind, src, tgt, oldDir, newDir, nfo string
	base, fs                                afero.Fs
	committing                              atomic.Bool
	writes, earlyWrites                     atomic.Int32
	res                                     *ApplyResult
	primaryDev, primaryIno                  uint64
}

func g4NewAtomicFix(t *testing.T, kind string) *g4AtomicFix {
	t.Helper()
	db, dsn := pr260ArtifactDB(t)
	otherDB := g4OpenSQLite(t, dsn)
	t.Cleanup(func() { _ = otherDB.Close() })
	base, root := afero.NewOsFs(), t.TempDir()
	f := &g4AtomicFix{pubDB: db, pub: database.NewBatchFileOperationRepository(db), obs: database.NewBatchFileOperationRepository(otherDB), base: base, kind: kind, oldDir: filepath.Join(root, "incoming"), newDir: filepath.Join(root, "published")}
	bump := func() {
		f.writes.Add(1)
		if !f.committing.Load() {
			f.earlyWrites.Add(1)
		}
	}
	f.fs = &hookLstaterFS{hookFS: hookFS{
		Fs:       base,
		onRename: func(a, b string) error { bump(); return base.Rename(a, b) },
		onRemove: func(p string) error { bump(); return base.Remove(p) }, onRemoveAll: func(p string) error { bump(); return base.RemoveAll(p) },
		onMkdir: func(p string, m os.FileMode) error { bump(); return base.Mkdir(p, m) }, onMkdirAll: func(p string, m os.FileMode) error { bump(); return base.MkdirAll(p, m) },
		onCreate: func(p string) (afero.File, error) { bump(); return base.Create(p) },
		onOpenFile: func(p string, fl int, m os.FileMode) (afero.File, error) {
			if fl&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0 {
				bump()
			}
			return base.OpenFile(p, fl, m)
		},
	}}
	f.src, f.tgt, f.nfo = filepath.Join(f.oldDir, "source.mp4"), filepath.Join(f.newDir, "renamed.mp4"), filepath.Join(f.newDir, "movie.nfo")
	files := map[string]string{f.tgt: "published primary", f.nfo: "generated nfo"}
	if strings.HasPrefix(kind, "NoOp") || strings.HasSuffix(kind, "Nil") {
		files[f.src], files[f.tgt] = "unmoved source", "other operation primary"
	}
	g4WriteAll(t, base, files)
	var strong bool
	f.primaryDev, f.primaryIno, strong = fsutil.BoundObjectIdentity(base, f.tgt, g4Stat(t, base, f.tgt))
	require.True(t, strong)
	f.row = &models.BatchFileOperation{BatchJobID: "atomic-completion", MovieID: "ATOMIC-001", OriginalPath: f.src, OriginalDirPath: f.oldDir, OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: "{}"}
	if strings.HasSuffix(kind, "Nil") {
		f.row.NewPath = f.tgt
	} else {
		f.res = &ApplyResult{Movie: &models.Movie{ID: f.row.MovieID}, PublicationFinalized: !strings.HasPrefix(kind, "Intermediate"), NFOPath: f.nfo, PrePublication: strings.HasPrefix(kind, "NoOp"), OrganizeResult: &organizer.OrganizeResult{OriginalPath: f.src, NewPath: f.tgt, FolderPath: f.newDir, OldDirectoryPath: f.oldDir, Moved: true, InPlaceRenamed: kind == "IntermediateDirectory"}}
	}
	require.NoError(t, f.pub.Create(t.Context(), f.row))
	f.id = strconv.FormatUint(uint64(f.row.ID), 10)
	return f
}
func (f *g4AtomicFix) complete(ctx context.Context, repo database.BatchFileOperationRepositoryInterface) error {
	log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), f.row.BatchJobID, f.fs, nil, nil)
	if f.kind == "Failure" || f.kind == "NoOpFailure" || f.kind == "CompleteFailedNil" {
		return log.CompleteFailed(ctx, f.id, f.res)
	}
	return log.Complete(ctx, f.id, f.res)
}
func (f *g4AtomicFix) assertCommitted(t *testing.T, row *models.BatchFileOperation) {
	t.Helper()
	st := models.RevertStatusApplied
	if f.kind == "Failure" || strings.HasSuffix(f.kind, "Nil") {
		st = models.RevertStatusFailed
	} else if strings.HasPrefix(f.kind, "NoOp") {
		st = models.RevertStatusNoOp
	}
	l := g4LedgerOf(t, row)
	assert.True(t, row.RevertStatus == st && row.OriginalDirPath == f.oldDir && (l.ApplyTerminal != nil) == !strings.HasPrefix(f.kind, "Intermediate"))
	if strings.HasPrefix(f.kind, "NoOp") || strings.HasSuffix(f.kind, "Nil") {
		assert.True(t, row.NewPath == "" && row.NFOPath == "" && len(l.Delete) == 0)
	} else {
		assert.True(t, row.NewPath == f.tgt && row.NFOPath == f.nfo && row.InPlaceRenamed == (f.kind == "IntermediateDirectory") && assert.Contains(t, l.Delete, f.nfo))
	}
}
func (f *g4AtomicFix) assertUndone(t *testing.T, out *history.RevertBatchResult) {
	t.Helper()
	if strings.HasPrefix(f.kind, "NoOp") {
		require.True(t, g4OpRow(t, f.obs, f.id).RevertStatus == models.RevertStatusNoOp && f.writes.Load() == 0 && wfRead(t, f.base, f.src) == "unmoved source" && wfRead(t, f.base, f.tgt) == "other operation primary" && wfRead(t, f.base, f.nfo) == "generated nfo")
		return
	}
	dev, ino, strong := fsutil.BoundObjectIdentity(f.base, f.src, g4Stat(t, f.base, f.src))
	require.True(t, out.Succeeded == 1 && out.Failed == 0 && out.Skipped == 0 && wfRead(t, f.base, f.src) == "published primary" && strong && dev == f.primaryDev && ino == f.primaryIno && g4OpRow(t, f.obs, f.id).RevertStatus == models.RevertStatusReverted)
	wfNoExist(t, f.base, f.tgt)
}

func TestResidentPublicationTerminalWrites(t *testing.T) {
	errReconcile := errors.New("synthetic reconciliation failure")
	for _, checkpoint := range []bool{true, false} {
		t.Run(fmt.Sprintf("checkpoint=%v", checkpoint), func(t *testing.T) {
			env := setupCopyIntentE2E(t, "resident-terminal")
			targetDir := filepath.Join(env.dest, env.movie.ID)
			g4NoErr(t, env.fs.Remove(env.multipart), env.fs.MkdirAll(targetDir, 0o755), os.Link(env.source, filepath.Join(targetDir, env.movie.ID+".mp4")))
			fail := false
			repo := &hookJournalRepo{BatchFileOperationRepositoryInterface: env.repo, onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
				if fail {
					return env.repo.UpdateJournalInTx(ctx, id, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
						return models.GeneratedFilesJSON{}, false, errReconcile
					})
				}
				return env.repo.UpdateJournalInTx(ctx, id, fn)
			}}
			baseLog := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), env.jobID, env.fs, nil, nil)
			var saved *ApplyResult
			log := &g4HookLog{RevertLog: baseLog, onComplete: func(ctx context.Context, id OperationID, res *ApplyResult) error {
				if res.PublicationFinalized || (checkpoint && res.PublicationPending) {
					saved, fail = res, true
					defer func() { fail = false }()
				}
				return baseLog.Complete(ctx, id, res)
			}}
			org := organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
			res, err := newApplyOrchestrator(env.fs, org, nil, nil, ApplyConfig{}, template.NewEngine(), log, nil, nil).Execute(t.Context(), ApplyCmd{Movie: &env.movie, Match: env.match, DestPath: env.dest, Organize: OrganizeOptions{MoveFiles: true}, OperationMode: operationmode.OperationModeOrganize, PublicationFence: postPublishFence{movie: &env.movie}})
			require.ErrorIs(t, err, errReconcile)
			ledger := p3Ledger(t, env.repo, res.OperationID)
			if checkpoint {
				require.True(t, !ledger.PublicationPending && len(ledger.MoveBack) == 0)
				for _, e := range g4Ok(afero.ReadDir(env.fs, targetDir)) {
					require.NotEqual(t, ".srt", filepath.Ext(e.Name()))
				}
			} else {
				noMut := &publicationNoMutationFS{Fs: env.fs}
				require.True(t, res.FailedStep == "revert_log_finalization" && !res.PublicationFinalized && saved.PublicationFinalized && ledger.PublicationPending && g4Revert(t, noMut, env.repo, env.jobID).Failed == 1 && noMut.writes == 0)
				require.NoError(t, baseLog.Complete(t.Context(), res.OperationID, saved))
				undone := g4Revert(t, env.fs, env.repo, env.jobID)
				require.True(t, !p3Ledger(t, env.repo, res.OperationID).PublicationPending && undone.Failed == 0 && undone.Succeeded == 1)
			}
			require.FileExists(t, env.subtitle)
		})
	}
}

func TestApplyColumnAndJournalAdmission(t *testing.T) {
	type colFix struct {
		other                     *database.BatchFileOperationRepository
		fs                        afero.Fs
		reads, resCalls, barCalls atomic.Int32
		ready                     chan models.BatchFileOperation
		resume                    chan struct{}
		resCh                     chan error
		log                       RevertLog
		row                       *models.BatchFileOperation
		id                        OperationID
		cmd                       ApplyCmd
		res                       *ApplyResult
		changeWinner              func(string) *models.BatchFileOperation
	}
	newColFix := func(withBar, jBar bool) *colFix {
		db, dsn := pr260ArtifactDB(t)
		otherDB := g4OpenSQLite(t, dsn)
		t.Cleanup(func() { _ = otherDB.Close() })
		root, baseFS := t.TempDir(), afero.NewOsFs()
		snapPath, src := filepath.Join(root, "source.nfo"), filepath.Join(root, "source.mp4")
		f := &colFix{other: database.NewBatchFileOperationRepository(otherDB), resCh: make(chan error, 1)}
		if withBar {
			f.ready, f.resume = make(chan models.BatchFileOperation, 1), make(chan struct{})
		}
		f.fs = &hookFS{Fs: baseFS, onOpen: func(p string) (afero.File, error) {
			if filepath.Clean(p) == filepath.Clean(snapPath) {
				f.reads.Add(1)
			}
			return baseFS.Open(p)
		}}
		g4WriteAll(t, f.fs, map[string]string{snapPath: "newly read NFO snapshot", src: "source primary bytes"})
		repo := database.NewBatchFileOperationRepository(db)
		f.row = &models.BatchFileOperation{BatchJobID: "col-adm", MovieID: "COLUMN-001", OriginalPath: src, NewPath: filepath.Join(root, "prior.mp4"), OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, NFOSnapshot: "orig", GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{root}})}
		require.NoError(t, repo.Create(t.Context(), f.row))
		f.id = strconv.FormatUint(uint64(f.row.ID), 10)
		f.log = NewDBRevertLog(&hookJournalRepo{
			BatchFileOperationRepositoryInterface: repo,
			onUpdateNonJournalFields: func(ctx context.Context, r *models.BatchFileOperation) error {
				f.barCalls.Add(1)
				if f.ready != nil {
					f.ready <- *r
					<-f.resume
				}
				e := repo.UpdateNonJournalFields(ctx, r)
				f.resCh <- e
				return e
			},
			onUpdateJournalInTx: func(ctx context.Context, oid uint, fn database.JournalUpdateFn) error {
				if !jBar {
					return repo.UpdateJournalInTx(ctx, oid, fn)
				}
				f.barCalls.Add(1)
				cur, err := repo.FindByID(ctx, oid)
				if err != nil {
					return err
				}
				f.ready <- *cur
				<-f.resume
				e := repo.UpdateJournalInTx(ctx, oid, fn)
				f.resCh <- e
				return e
			},
		}, nil, f.row.BatchJobID, f.fs, nil, nil)
		f.log.(*dbRevertLog).resolveNFOPath = func(string, *models.Movie, nfo.NFONameConfig, string, template.EngineInterface) (string, []string) {
			f.resCalls.Add(1)
			return snapPath, nil
		}
		mv := &models.Movie{ID: f.row.MovieID}
		f.cmd, f.res = ApplyCmd{Movie: mv, Match: models.FileMatchInfo{Path: src}}, &ApplyResult{PublicationFinalized: true, Movie: mv, NFOPath: filepath.Join(root, "c.nfo"), OrganizeResult: &organizer.OrganizeResult{OriginalPath: src, NewPath: filepath.Join(root, "c.mp4"), FolderPath: root, OldDirectoryPath: filepath.Dir(src), Moved: true}}
		f.changeWinner = func(ch string) *models.BatchFileOperation {
			r := g4OpRow(t, f.other, f.id)
			r.MovieID, r.OriginalPath, r.NewPath, r.NFOSnapshot, r.NFOPath, r.OriginalDirPath, r.InPlaceRenamed, r.OperationType =
				"WINNER-002", filepath.Join(root, "w-src.mp4"), filepath.Join(root, "w-pri.mp4"), "winning", filepath.Join(root, "w.nfo"), filepath.Join(root, "w-dir"), true, models.OperationTypeCopy
			require.NoError(t, f.other.UpdateNonJournalFields(t.Context(), r))
			if ch == "malformed" {
				r.GeneratedFiles = "{malformed-ledger"
				require.NoError(t, f.other.Update(t.Context(), r))
			} else if st, ok := map[string]models.RevertStatusEnum{"reverted": models.RevertStatusReverted, "noop": models.RevertStatusNoOp, "failed": models.RevertStatusFailed}[ch]; ok {
				require.NoError(t, f.other.UpdateRevertStatus(t.Context(), r.ID, st))
			} else {
				g4UpdateLedger(t, f.other, r.ID, func(l *models.GeneratedFilesJSON) {
					if ch == "undo" {
						l.UndoStarted = true
					} else if ch == "journal" {
						l.Roots = append(l.Roots, filepath.Join(root, "ind-root"))
					} else {
						l.ApplyTerminal = &models.ApplyTerminal{Outcome: strings.TrimPrefix(ch, "terminal-"), Fingerprint: "ind"}
					}
				})
			}
			return g4OpRow(t, f.other, f.id)
		}
		return f
	}

	for _, writer := range []string{"Complete", "CompleteIntermediate", "CompleteFailed", "CompleteNil", "CompleteFailedNil", "CaptureSnapshot"} {
		changes := []string{"undo", "terminal-failure", "reverted"}
		if writer == "CaptureSnapshot" {
			changes = append(changes, "journal")
		}
		for _, ch := range changes {
			f, done := newColFix(true, writer != "CaptureSnapshot"), make(chan error, 1)
			go func() {
				cp := *f.res
				cp.PublicationFinalized = false
				fns := map[string]func() error{
					"Complete":             func() error { return f.log.Complete(t.Context(), f.id, f.res) },
					"CompleteIntermediate": func() error { return f.log.Complete(t.Context(), f.id, &cp) },
					"CompleteFailed":       func() error { return f.log.CompleteFailed(t.Context(), f.id, f.res) },
					"CompleteNil":          func() error { return f.log.Complete(t.Context(), f.id, nil) },
					"CompleteFailedNil":    func() error { return f.log.CompleteFailed(t.Context(), f.id, nil) },
					"CaptureSnapshot":      func() error { f.log.CaptureSnapshot(t.Context(), f.id, f.cmd); return nil },
				}
				done <- fns[writer]()
			}()
			<-f.ready
			winner := f.changeWinner(ch)
			close(f.resume)
			pubErr, writeErr := <-done, <-f.resCh
			require.True(t, ((writer == "CaptureSnapshot" && f.reads.Load() == 1 && pubErr == nil && strings.Contains(writeErr.Error(), "Apply columns refused")) || (writer != "CaptureSnapshot" && pubErr != nil && writeErr != nil)) && assert.Equal(t, winner, g4OpRow(t, f.other, f.id)) && wfRead(t, f.fs, f.cmd.Match.Path) == "source primary bytes")
		}
	}
	for _, ch := range []string{"undo", "terminal-success", "terminal-failure", "reverted", "noop", "failed", "malformed"} {
		f := newColFix(false, false)
		b4 := f.changeWinner(ch)
		f.log.CaptureSnapshot(t.Context(), f.id, f.cmd)
		require.True(t, f.resCalls.Load()+f.reads.Load()+f.barCalls.Load() == 0 && assert.Equal(t, b4, g4OpRow(t, f.other, f.id)))
	}

	newAdmFix := func() *durableAdmissionFixture {
		f := newDurableAdmissionFixture(t, true)
		root := filepath.Dir(f.primary)
		g4UpdateLedger(t, f.repo, f.row.ID, func(l *models.GeneratedFilesJSON) {
			l.Roots, l.Delete = []string{root}, []string{filepath.Join(root, "owned-extra.jpg")}
			l.MoveBack = []models.FileMove{{OriginalPath: filepath.Join(root, "source.srt"), NewPath: filepath.Join(root, "moved.srt")}}
			l.PlannedDeletes = append(l.PlannedDeletes, models.DeleteEntry{Path: filepath.Join(root, "partial-copy.jpg"), CopySize: 123, CopyPartialSHA256: "partial"})
			l.Replacements[0].Installed, l.Replacements[0].InstalledSize, l.Replacements[0].InstalledModUnix, l.Replacements[0].InstalledSHA256 = false, 0, 0, ""
		})
		r := g4OpRow(t, f.repo, f.id)
		r.NewPath, r.NFOPath, r.NFOSnapshot, r.OriginalDirPath, r.InPlaceRenamed = filepath.Join(root, "prior.mp4"), filepath.Join(root, "prior.nfo"), "<movie/>", root, true
		require.NoError(t, f.repo.UpdateNonJournalFields(t.Context(), r))
		return f
	}
	writersOf := func(ctx context.Context, f *durableAdmissionFixture) []func(*dbRevertLog) error {
		root := filepath.Dir(f.primary)
		j := func(n string) string { return filepath.Join(root, n) }
		late := func(p, fn bool) *ApplyResult {
			return &ApplyResult{Movie: &models.Movie{ID: f.row.MovieID}, PublicationPending: p, PublicationFinalized: fn, NFOPath: j("l.nfo"), FoundNFOPath: j("lf.nfo"), DownloadPaths: []string{j("l.jpg")}, OrganizeResult: &organizer.OrganizeResult{OriginalPath: f.primary, NewPath: j("l.mp4"), FolderPath: j("lr")}}
		}
		return []func(*dbRevertLog) error{
			func(l *dbRevertLog) error { return l.RecordMoveIntent(ctx, f.id, j("s.srt"), j("m.srt")) },
			func(l *dbRevertLog) error {
				return l.RecordDeleteIntent(ctx, f.id, []models.DeleteEntry{{Path: j("p.jpg"), SHA256: "x"}})
			},
			func(l *dbRevertLog) error { return l.ReconcileMoveIntents(ctx, f.id, nil) },
			func(l *dbRevertLog) error { return l.ReconcileDeleteIntents(ctx, f.id, nil) },
			func(l *dbRevertLog) error {
				return l.FinalizeDeleteIntentCopyDigest(ctx, f.id, j("partial-copy.jpg"), "proof")
			},
			func(l *dbRevertLog) error {
				return l.RecordReplacement(ctx, f.id, j("lp.jpg"), j("lp.prior"), models.ReplacementBackupFacts{Size: 42, ModUnix: 123, SHA256: "b"})
			},
			func(l *dbRevertLog) error { return l.ReleaseReplacement(ctx, f.id, f.replaced, f.backup) },
			func(l *dbRevertLog) error { return l.MarkReplacementRestorePending(ctx, f.id, f.replaced, f.backup) },
			func(l *dbRevertLog) error {
				return l.MarkReplacementRestorePendingKind(ctx, f.id, f.replaced, f.backup, models.RestorePendingKindClean)
			},
			func(l *dbRevertLog) error { return l.ConfirmReplacement(ctx, f.id, f.replaced, f.backup) },
			func(l *dbRevertLog) error {
				return l.ConfirmReplacementInstalled(ctx, f.id, f.replaced, f.backup, models.ReplacementBackupFacts{Size: 73, ModUnix: 456, SHA256: "i"})
			},
			func(l *dbRevertLog) error { return l.seedRoot(ctx, f.id, j("late-seeded")) },
			func(l *dbRevertLog) error { return l.Complete(ctx, f.id, late(false, false)) },
			func(l *dbRevertLog) error { return l.Complete(ctx, f.id, late(true, false)) },
			func(l *dbRevertLog) error { return l.Complete(ctx, f.id, late(false, true)) },
			func(l *dbRevertLog) error { return l.Complete(ctx, f.id, nil) },
			func(l *dbRevertLog) error { return l.CompleteFailed(ctx, f.id, late(false, false)) },
			func(l *dbRevertLog) error { return l.CompleteFailed(ctx, f.id, nil) },
		}
	}

	for i := range 18 {
		f := newAdmFix()
		b4 := g4OpRow(t, f.repo, f.id)
		require.NoError(t, writersOf(t.Context(), f)[i](f.log.(*dbRevertLog)))
		require.NotEqual(t, b4.GeneratedFiles, g4OpRow(t, f.repo, f.id).GeneratedFiles)
		f.assertUntouched(t)

		f2 := newAdmFix()
		bar := &durableAdmissionBarrierRepo{BatchFileOperationRepositoryInterface: f2.publisherRepo, beforeTx: make(chan struct{}), resume: make(chan struct{})}
		done := make(chan error, 1)
		go func() {
			done <- writersOf(t.Context(), f2)[i](NewDBRevertLog(bar, NewRevertLogConfig(true, nil), f2.row.BatchJobID, f2.fs, nil, nil).(*dbRevertLog))
		}()
		<-bar.beforeTx
		g4UpdateLedger(t, f2.repo, f2.row.ID, func(l *models.GeneratedFilesJSON) {
			l.ApplyTerminal = &models.ApplyTerminal{Outcome: "success", Fingerprint: "other"}
		})
		closed := g4OpRow(t, f2.repo, f2.id)
		close(bar.resume)
		require.True(t, assert.ErrorContains(t, <-done, "closed") && assert.Equal(t, closed, g4OpRow(t, f2.repo, f2.id)))
	}
	for _, st := range []string{"UndoStarted", "Failed", "NoOp", "Reverted", "SuccessTerminal", "NoOpTerminal", "FailureTerminal"} {
		f := newAdmFix()
		switch st {
		case "UndoStarted":
			g4UpdateLedger(t, f.repo, f.row.ID, func(l *models.GeneratedFilesJSON) { l.UndoStarted = true })
		case "Failed", "NoOp", "Reverted":
			require.NoError(t, f.repo.UpdateRevertStatus(t.Context(), f.row.ID, map[string]models.RevertStatusEnum{"Failed": models.RevertStatusFailed, "NoOp": models.RevertStatusNoOp, "Reverted": models.RevertStatusReverted}[st]))
		case "SuccessTerminal":
			require.NoError(t, f.log.Complete(t.Context(), f.id, f.completion(false, true)))
		case "NoOpTerminal":
			require.NoError(t, f.log.Complete(t.Context(), f.id, &ApplyResult{PrePublication: true}))
		case "FailureTerminal":
			require.NoError(t, f.log.CompleteFailed(t.Context(), f.id, f.completion(false, false)))
		}
		before := g4OpRow(t, f.repo, f.id)
		for _, w := range writersOf(t.Context(), f) {
			require.True(t, w(f.log.(*dbRevertLog)) != nil && assert.Equal(t, before, g4OpRow(t, f.repo, f.id)))
		}
		f.assertUntouched(t)
	}
	for _, term := range []bool{false, true} {
		f := newAdmFix()
		before, injected, req := g4OpRow(t, f.repo, f.id), errors.New("cb fail"), applyJournalRequest{}
		if term {
			req = terminalJournalRequest("failure", "cb-err", nil, nil)
		}
		_, err := f.log.(*dbRevertLog).updateApplyJournal(t.Context(), f.row.ID, req, func(_ *models.BatchFileOperation, l models.GeneratedFilesJSON) (models.GeneratedFilesJSON, bool, error) {
			l.Delete = append(l.Delete, "rejected")
			return l, true, injected
		})
		require.True(t, errors.Is(err, injected) && assert.Equal(t, before, g4OpRow(t, f.repo, f.id)))
	}
}

func TestApplyCompletionAtomicity(t *testing.T) {
	for _, kind := range []string{"Success", "Failure", "NoOpSuccess", "NoOpFailure", "IntermediateMove", "IntermediateDirectory", "CompleteNil", "CompleteFailedNil"} {
		f, ready, resume := g4NewAtomicFix(t, kind), make(chan struct{}), make(chan struct{})
		var once sync.Once
		bar := &hookJournalRepo{BatchFileOperationRepositoryInterface: f.pub, onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
			err := f.pub.UpdateJournalInTx(ctx, id, fn)
			if err == nil {
				once.Do(func() { close(ready); <-resume })
			}
			return err
		}}
		done := make(chan error, 1)
		go func() { done <- f.complete(t.Context(), bar) }()
		<-ready
		f.assertCommitted(t, g4OpRow(t, f.obs, f.id))
		if !strings.HasSuffix(kind, "Nil") {
			f.committing.Store(true)
			f.assertUndone(t, g4Revert(t, f.fs, f.obs, f.row.BatchJobID))
		}
		close(resume)
		require.NoError(t, <-done)

		for _, failCols := range []bool{true, false} {
			f2, reject := g4NewAtomicFix(t, kind), atomic.Bool{}
			before := g4OpRow(t, f2.obs, f2.id)
			reject.Store(true)
			if failCols {
				require.NoError(t, f2.pubDB.Exec("CREATE TRIGGER reject_cols BEFORE UPDATE OF new_path ON batch_file_operations BEGIN SELECT RAISE(ABORT, 'injected cols'); END").Error)
			} else {
				g4SQLiteHooks(t, f2.pubDB, nil, func() int { return map[bool]int{true: 1}[reject.Load()] })
			}
			require.True(t, f2.complete(t.Context(), f2.pub) != nil && f2.writes.Load() == 0 && assert.Equal(t, before, g4OpRow(t, f2.obs, f2.id)))
			if failCols {
				require.NoError(t, f2.pubDB.Exec("DROP TRIGGER reject_cols").Error)
			} else {
				reject.Store(false)
			}
			require.NoError(t, f2.complete(t.Context(), f2.pub))
			f2.assertCommitted(t, g4OpRow(t, f2.obs, f2.id))
		}
		if !strings.HasPrefix(kind, "Intermediate") {
			f3 := g4NewAtomicFix(t, kind)
			require.NoError(t, f3.complete(t.Context(), f3.pub))
			before, updates := g4OpRow(t, f3.obs, f3.id), atomic.Int32{}
			g4SQLiteHooks(t, f3.pubDB, func(op int, _, table string, _ int64) {
				if op == sqlite3.SQLITE_UPDATE && table == "batch_file_operations" {
					updates.Add(1)
				}
			}, nil)
			require.True(t, f3.complete(t.Context(), f3.pub) == nil && updates.Load() == 0 && assert.Equal(t, before, g4OpRow(t, f3.obs, f3.id)))
		}
		if strings.HasSuffix(kind, "Nil") {
			continue
		}
		f4 := g4NewAtomicFix(t, kind)
		before, updated, resume4, readCh, attemptCh := g4OpRow(t, f4.obs, f4.id), make(chan struct{}), make(chan struct{}), make(chan *models.BatchFileOperation, 1), make(chan struct{})
		var barOnce, rOnce, aOnce sync.Once
		g4SQLiteHooks(t, f4.pubDB, func(op int, _, table string, id int64) {
			if op == sqlite3.SQLITE_UPDATE && table == "batch_file_operations" && id == int64(f4.row.ID) {
				barOnce.Do(func() { close(updated); <-resume4 })
			}
		}, func() int { f4.committing.Store(true); return 0 })
		done4 := make(chan error, 1)
		go func() { done4 <- f4.complete(t.Context(), f4.pub) }()
		<-updated
		require.Equal(t, before, g4OpRow(t, f4.obs, f4.id))
		undoDone := runDurableAdmissionUndo(t.Context(), f4.fs, &hookJournalRepo{
			BatchFileOperationRepositoryInterface: f4.obs,
			onFindByID: func(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
				r, err := f4.obs.FindByID(ctx, id)
				if err == nil {
					rOnce.Do(func() { cp := *r; readCh <- &cp })
				}
				return r, err
			},
			onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
				aOnce.Do(func() { close(attemptCh) })
				return f4.obs.UpdateJournalInTx(ctx, id, fn)
			},
		}, f4.row.BatchJobID)
		require.Equal(t, before, <-readCh)
		<-attemptCh
		require.Zero(t, f4.writes.Load())
		close(resume4)
		require.NoError(t, <-done4)
		out := <-undoDone
		require.True(t, out.err == nil && f4.earlyWrites.Load() == 0)
		f4.assertUndone(t, out.result)
		if strings.HasPrefix(kind, "NoOp") {
			fresh := g4Revert(t, f4.fs, f4.obs, f4.row.BatchJobID)
			require.Zero(t, fresh.Total+fresh.Failed)
		}
	}
	for _, missing := range []bool{false, true} {
		f, admitted := g4NewAtomicFix(t, "Success"), atomic.Bool{}
		require.NoError(t, f.complete(t.Context(), f.pub))
		out := g4Revert(t, f.fs, &hookJournalRepo{
			BatchFileOperationRepositoryInterface: f.obs,
			onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
				err := f.obs.UpdateJournalInTx(ctx, id, fn)
				if err == nil {
					admitted.Store(true)
				}
				return err
			},
			onFindByID: func(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
				if admitted.Load() {
					return nil, map[bool]error{false: errors.New("reload err")}[missing]
				}
				return f.obs.FindByID(ctx, id)
			},
		}, f.row.BatchJobID)
		require.True(t, out.Failed == 1 && strings.Contains(out.Outcomes[0].Error, "reload admitted Undo operation") && f.writes.Load() == 0 && g4LedgerOf(t, g4OpRow(t, f.obs, f.id)).UndoStarted)
		f.committing.Store(true)
		f.assertUndone(t, g4Revert(t, f.fs, f.obs, f.row.BatchJobID))
	}
}

func TestApplyPipelineStepsDuplicatesAndPriming(t *testing.T) {
	ctx := context.Background()
	beginErr, org := errors.New("begin failed"), &stubOrganizer{result: &organizer.OrganizeResult{NewPath: "/dest/movie.mp4"}}
	res, err := (&applyOrchImpl{fs: afero.NewMemMapFs(), organizer: org, revertLog: &g4HookLog{beginErr: beginErr}}).Execute(ctx, ApplyCmd{Movie: &models.Movie{ID: "BEGIN-1"}, Match: defaultMatch(), DestPath: "/dest", Organize: OrganizeOptions{MoveFiles: true}})
	require.True(t, errors.Is(err, beginErr) && res.FailedStep == "revert_begin" && org.calls == 0)

	cCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var seenCtx context.Context
	var seenErr error
	var seenDL time.Time
	mv := &models.Movie{ID: "TEST", ContentID: "cancel-prep"}
	res, err = (&applyOrchImpl{fs: afero.NewMemMapFs(), revertLog: &g4HookLog{onBegin: cancel, onFail: func(c context.Context) error { seenCtx, seenErr = c, c.Err(); seenDL, _ = c.Deadline(); return nil }}}).Execute(cCtx, ApplyCmd{Movie: mv, PublicationFence: postPublishFence{movie: mv}})
	require.True(t, errors.Is(err, context.Canceled) && res.FailedStep == "artifact_staging" && res.PrePublication && seenCtx != nil && seenErr == nil && !seenDL.IsZero() && errors.Is(seenCtx.Err(), context.Canceled))

	require.NotNil(t, g4Ok((&applyOrchImpl{fs: afero.NewMemMapFs(), nfoGen: &stubNFOGen{}}).Execute(nil, ApplyCmd{Movie: &models.Movie{ID: "T"}, Match: defaultMatch(), Organize: OrganizeOptions{Skip: true}})))
	res = g4Ok((&applyOrchImpl{fs: afero.NewMemMapFs(), downloader: &stubDownloader{err: errors.New("dl")}, nfoGen: &stubNFOGen{}, revertLog: noOpRevertLog{}}).Execute(ctx, ApplyCmd{Movie: &models.Movie{ID: "T"}, Match: defaultMatch(), DestPath: "/dest", Organize: OrganizeOptions{Skip: true}, Download: true}))
	require.True(t, !res.Steps.Downloaded && res.FailedStep == "")
	res, err = (&applyOrchImpl{fs: afero.NewMemMapFs(), nfoGen: &stubNFOGen{err: errors.New("nfo")}, revertLog: noOpRevertLog{}}).Execute(ctx, ApplyCmd{Movie: &models.Movie{ID: "T"}, Match: defaultMatch(), DestPath: "/dest", Organize: OrganizeOptions{Skip: true}, GenerateNFO: true})
	require.True(t, err != nil && res.FailedStep == "nfo_generation")
	for _, tr := range []database.MovieTagRepositoryInterface{&g4StubTagRepo{tags: []string{"t1"}}, &g4StubTagRepo{err: errors.New("tag")}, nil} {
		gen := &stubNFOGen{resolvedPath: "/dest/ABC-001.nfo"}
		r := g4Ok((&applyOrchImpl{fs: afero.NewMemMapFs(), nfoGen: gen, tagRepo: tr}).Execute(ctx, ApplyCmd{Movie: &models.Movie{ID: "ABC-001"}, Match: models.FileMatchInfo{Path: "/s/ABC-001-cd1.mp4", MovieID: "ABC-001", IsMultiPart: true, PartNumber: 1, PartSuffix: "-cd1"}, DestPath: "/dest", Organize: OrganizeOptions{Skip: true}, GenerateNFO: true}))
		require.True(t, r.Steps.NFOGenerated && gen.lastNameCfg.IsMultiPart && gen.lastNameCfg.PartNumber == 1 && gen.lastNameCfg.PartSuffix == "-cd1")
	}
	bounds := &models.CropBounds{X: 0.1, Y: 0.05, Width: 0.4, Height: 0.9, SourceAspect: 1.5}
	carryPosterCropAcrossMerge(nil, bounds, true)
	m1, m2 := &models.Movie{Poster: models.PosterState{PosterURL: "https://cdn/p.jpg"}}, &models.Movie{}
	carryPosterCropAcrossMerge(m1, nil, false)
	carryPosterCropAcrossMerge(m2, bounds, true)
	assert.True(t, m1.Poster.PosterCropBounds == nil && assert.Equal(t, bounds, m2.Poster.PosterCropBounds))

	repo, fs, _, orchFor, cmdForForce := g4NewW241PrePublishRig(t)
	cmdFor := func(id, src, name string) ApplyCmd {
		c := cmdForForce(id, src, name)
		c.Organize.ForceUpdate = false
		return c
	}
	win := g4Ok(orchFor().Execute(ctx, cmdFor("ABC-100", "/in/A.mkv", "A.mkv")))
	lose, err := orchFor().Execute(ctx, cmdFor("ABC-200", "/in/B.mkv", "B.mkv"))
	require.True(t, win.OrganizeResult.Moved && err != nil && lose.FailedStep == "organize" && lose.PrePublication && lose.OrganizeResult == nil && g4OpRow(t, repo, lose.OperationID).RevertStatus == models.RevertStatusNoOp && g4OpRow(t, repo, win.OperationID).RevertStatus == models.RevertStatusApplied)
	rb := g4Revert(t, fs, repo, "job-w241")
	require.True(t, rb.Total == 1 && rb.Succeeded == 1 && rb.Skipped == 0 && rb.Failed == 0 && wfRead(t, fs, "/in/A.mkv") == "a-bytes" && wfRead(t, fs, "/in/B.mkv") == "b-bytes")
	wfNoExist(t, fs, filepath.FromSlash(w241Target))
	_, err = history.NewReverter(fs, repo).RevertBatch(ctx, "job-w241")
	require.ErrorIs(t, err, history.ErrBatchAlreadyReverted)

	const ownerSrc, standbySrc, plant, tgtDir, tgt, ownerSurv = "/pool/oldA/vidfile ownA.mkv", "/pool/oldB/vidfile ownB.mkv", "/pool/oldA/vidfile.mkv", "/pool/shared", "/pool/shared/vidfile.mkv", "/pool/shared/vidfile ownA.mkv"
	_, repo2, base, rl := g4NewRevertHarness(t, "job-w241-ip")
	g4WriteAll(t, base, map[string]string{filepath.FromSlash(ownerSrc): "a-bytes", filepath.FromSlash(standbySrc): "b-bytes", filepath.FromSlash(plant): "plant-bytes"})
	m, prevProbe := g4Ok(matcher.NewMatcher(&matcher.Config{})), fsutil.CaseSensitiveProbe
	fsutil.CaseSensitiveProbe = func(string) (bool, error) { return true, nil }
	fsutil.ResetCaseSensitivityCache()
	t.Cleanup(func() { fsutil.CaseSensitiveProbe = prevProbe; fsutil.ResetCaseSensitivityCache() })
	tracker := organizer.NewDuplicateTracker(false)
	tracker.PrimeBatch([]organizer.DuplicatePriming{{SourcePath: ownerSrc, TargetPath: tgt, WillMove: true}, {SourcePath: standbySrc, TargetPath: tgt, WillMove: true}})
	orch2 := func(orgFs afero.Fs) *applyOrchImpl {
		return &applyOrchImpl{fs: base, organizer: organizer.NewOrganizer(orgFs, &organizer.Config{FolderFormat: "shared", FileFormat: "vidfile", RenameFile: true, OperationMode: operationmode.OperationModeInPlace}, nil, m), revertLog: rl, nfoGen: &stubNFOGen{}}
	}
	cmd2 := func(id, src, name string, force bool) ApplyCmd {
		return ApplyCmd{Movie: &models.Movie{ID: id}, Match: models.FileMatchInfo{MovieID: "vidfile", Path: src, Name: name, Extension: ".mkv"}, DestPath: "/dest", Organize: OrganizeOptions{MoveFiles: true, ForceUpdate: force, DuplicateTracker: tracker}}
	}
	var fired atomic.Bool
	poison := &hookFS{Fs: base, onRename: func(o, n string) error {
		if filepath.Clean(o) == filepath.Clean("/pool/shared") && filepath.Clean(n) == filepath.Clean("/pool/oldA") && fired.CompareAndSwap(false, true) {
			return &os.PathError{Op: "rename", Path: o, Err: syscall.EACCES}
		}
		return base.Rename(o, n)
	}}
	failRes, failErr := orch2(poison).Execute(ctx, cmd2("ABC-100", ownerSrc, "vidfile ownA.mkv", false))
	standbyRes, standbyErr := orch2(base).Execute(ctx, cmd2("ABC-200", standbySrc, "vidfile ownB.mkv", true))
	require.True(t, failErr != nil && !fsutil.PublishCompleted(failErr) && fired.Load() && !failRes.PrePublication && failRes.OrganizeResult.InPlaceRenamed && failRes.OrganizeResult.NewPath == filepath.FromSlash(ownerSurv) && standbyErr != nil && standbyRes.PrePublication && g4OpRow(t, repo2, standbyRes.OperationID).RevertStatus == models.RevertStatusNoOp && g4OpRow(t, repo2, failRes.OperationID).RevertStatus == models.RevertStatusFailed)
	rev2 := history.NewReverter(base, repo2)
	rb2 := g4Ok(rev2.RevertScrape(ctx, "job-w241-ip", "ABC-100"))
	require.True(t, rb2.Total == 1 && rb2.Succeeded == 1 && wfRead(t, base, filepath.FromSlash(ownerSrc)) == "a-bytes" && wfRead(t, base, filepath.FromSlash(plant)) == "plant-bytes")
	wfNoExist(t, base, filepath.FromSlash(tgtDir))
	_, err = rev2.RevertBatch(ctx, "job-w241-ip")
	require.ErrorIs(t, err, history.ErrBatchAlreadyReverted)

	require.Equal(t, organizer.DuplicatePriming{}, g4Ok((noOpApplyOrchestrator{}).planDuplicatePriming(ctx, ApplyCmd{})))
	cmd := ApplyCmd{Movie: &models.Movie{ID: "ABC-123"}, Match: models.FileMatchInfo{Path: "/in/A.mkv", Name: "A.mkv", Extension: ".mkv", MovieID: "ABC-123"}, DestPath: "/dest", DryRun: true, Organize: OrganizeOptions{MoveFiles: true, ForceUpdate: true, LinkMode: organizer.LinkModeHard, ForceRenameFile: true}}
	newO := func(o organizer.OrganizerInterface) *applyOrchImpl {
		return newApplyOrchestrator(afero.NewMemMapFs(), o, nil, nil, ApplyConfig{}, nil, nil, nil, nil)
	}
	planErr := errors.New("boom")
	_, err = newO(&stubOrganizer{hasPlan: true, pErr: planErr}).planDuplicatePriming(ctx, cmd)
	require.True(t, errors.Is(err, planErr) && g4Ok(newO(&stubOrganizer{hasPlan: true, pErr: errors.New("x")}).planDuplicatePriming(ctx, ApplyCmd{Organize: OrganizeOptions{Skip: true}})) == (organizer.DuplicatePriming{}) && g4Ok(newO(&stubOrganizer{}).planDuplicatePriming(ctx, cmd)) == (organizer.DuplicatePriming{}))
	for _, tc := range []struct {
		plan       *organizer.OrganizePlan
		gone       bool
		wantTarget string
		wantCalls  int
	}{
		{&organizer.OrganizePlan{SourcePath: "/in/A.mkv", TargetPath: "/dest/A.mkv", WillMove: true}, false, "/dest/A.mkv", 1},
		{&organizer.OrganizePlan{SourcePath: "/in/A.mkv", TargetPath: "/dest/A.mkv", WillMove: true}, true, "", 1},
		{&organizer.OrganizePlan{SourcePath: "/dest/A.mkv", TargetPath: "/dest/A.mkv"}, false, "/dest/A.mkv", 1},
		{&organizer.OrganizePlan{SourcePath: "/dest/A.mkv", TargetPath: "/dest/A.mkv"}, true, "", 1},
		{&organizer.OrganizePlan{SourcePath: "/in/A.mkv", WillMove: true}, false, "", 0},
	} {
		o := &stubOrganizer{hasPlan: true, plan: tc.plan, go_: tc.gone}
		require.True(t, g4Ok(newO(o).planDuplicatePriming(ctx, cmd)).TargetPath == tc.wantTarget && o.exN == tc.wantCalls)
	}
	rec := &g4RecPrimingOrch{prim: organizer.DuplicatePriming{SourcePath: "/in/A.mkv", TargetPath: "/dest/x.mkv", WillMove: true}}
	require.True(t, g4Ok((&Workflow{apply: rec}).PlanDuplicatePriming(ctx, ApplyCmd{})) == rec.prim && rec.calls == 1)
	rec.err = planErr
	_, err = (&Workflow{apply: rec}).PlanDuplicatePriming(ctx, ApplyCmd{})
	require.ErrorIs(t, err, planErr)
}
