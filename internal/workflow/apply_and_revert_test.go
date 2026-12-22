package workflow

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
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

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/scrape"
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

const w241Target = "/dest/shared/shared.mkv"

func p3Ledger(t *testing.T, repo *database.BatchFileOperationRepository, opID OperationID) models.GeneratedFilesJSON {
	t.Helper()
	var id uint
	g4Ok(fmt.Sscanf(opID, "%d", &id))
	row := g4Ok(repo.FindByID(context.Background(), id))
	require.NotNil(t, row)
	return g4Ok(models.ParseGeneratedFiles(row.GeneratedFiles))
}

func g4OpRow(t *testing.T, repo database.BatchFileOperationRepositoryInterface, opID OperationID) *models.BatchFileOperation {
	t.Helper()
	id := g4Ok(strconv.ParseUint(opID, 10, 64))
	row := g4Ok(repo.FindByID(context.Background(), uint(id)))
	require.NotNil(t, row)
	return row
}

func g4NewRevertHarness(t *testing.T, job string) (*database.DB, *database.BatchFileOperationRepository, afero.Fs, *dbRevertLog) {
	t.Helper()
	db, appCfg := g4InMemoryDB(t), config.DefaultConfig(nil, nil)
	g4Ok(config.Prepare(appCfg))
	repo, fs := database.NewBatchFileOperationRepository(db), afero.NewMemMapFs()
	rl := NewDBRevertLog(repo, &RevertLogConfig{AllowRevert: true, NFOCfg: nfo.ConfigFromAppConfig(appCfg, nfo.NFONameConfigFromAppConfig(appCfg))}, job, fs, template.NewEngine(), nil).(*dbRevertLog)
	return db, repo, fs, rl
}

func g4BeginOp(t *testing.T, rl RevertLog, movieID, src, dest string) OperationID {
	t.Helper()
	opID := g4Ok(rl.Begin(context.Background(), ApplyCmd{Movie: &models.Movie{ID: movieID, Title: movieID}, Match: models.FileMatchInfo{MovieID: movieID, Path: src, Name: filepath.Base(src), Extension: filepath.Ext(src)}, DestPath: dest, Organize: OrganizeOptions{MoveFiles: true}}))
	require.NotEmpty(t, opID)
	return opID
}

func g4NewW241PrePublishRig(t *testing.T) (*database.BatchFileOperationRepository, afero.Fs, *organizer.DuplicateTracker, func() *applyOrchImpl, func(string, string, string) ApplyCmd) {
	t.Helper()
	_, repo, fs, rl := g4NewRevertHarness(t, "job-w241")
	g4WriteAll(t, fs, map[string]string{"/in/A.mkv": "a-bytes", "/in/B.mkv": "b-bytes"})
	org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "shared", FileFormat: "shared", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, nil, nil)
	tracker := organizer.NewDuplicateTracker(false)
	tracker.PrimeBatch([]organizer.DuplicatePriming{{SourcePath: "/in/A.mkv", TargetPath: w241Target, WillMove: true}, {SourcePath: "/in/B.mkv", TargetPath: w241Target, WillMove: true}})
	return repo, fs, tracker, func() *applyOrchImpl {
			return &applyOrchImpl{fs: fs, organizer: org, revertLog: rl, nfoGen: &stubNFOGen{}}
		}, func(id, src, name string) ApplyCmd {
			return ApplyCmd{Movie: &models.Movie{ID: id, Title: id}, Match: models.FileMatchInfo{MovieID: id, Path: src, Name: name, Extension: ".mkv"}, DestPath: "/dest", Organize: OrganizeOptions{MoveFiles: true, ForceUpdate: true, DuplicateTracker: tracker}}
		}
}

func g4NewFailUpdateRepo(repo database.BatchFileOperationRepositoryInterface, initialErr error) (database.BatchFileOperationRepositoryInterface, *error) {
	failErr := initialErr
	orFail := func(fn func() error) error {
		if failErr != nil {
			return failErr
		}
		return fn()
	}
	return &hookJournalRepo{
		BatchFileOperationRepositoryInterface: repo,
		onUpdate: func(c context.Context, op *models.BatchFileOperation) error {
			return orFail(func() error { return repo.Update(c, op) })
		},
		onUpdateNonJournalFields: func(c context.Context, op *models.BatchFileOperation) error {
			return orFail(func() error { return repo.UpdateNonJournalFields(c, op) })
		},
		onUpdateJournalInTx: func(c context.Context, id uint, fn database.JournalUpdateFn) error {
			return orFail(func() error { return repo.UpdateJournalInTx(c, id, fn) })
		},
	}, &failErr
}

func TestRevertLogCompletionAndMergeSemantics(t *testing.T) {
	ctx := context.Background()
	for _, id := range []OperationID{"", "dry-run", "0"} {
		reads := 0
		repo := &hookJournalRepo{onFindByID: func(context.Context, uint) (*models.BatchFileOperation, error) { reads++; panic("unexpected") }}
		fs := wfMemFS(t, map[string]string{"/s/p.bak": "retained"})
		log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "abs", fs, nil, nil)
		g4NoErr(t, log.Complete(t.Context(), id, &ApplyResult{PublicationFinalized: true}), log.CompleteFailed(t.Context(), id, &ApplyResult{}))
		require.True(t, reads == 0 && wfRead(t, fs, "/s/p.bak") == "retained")
	}

	_, repo, _, log := g4NewRevertHarness(t, "missing-job")
	id := g4BeginOp(t, log, "P-1", "/s/P-1.mp4", "/dst")
	before := g4OpRow(t, repo, id)
	require.ErrorIs(t, log.Complete(t.Context(), "999999", &ApplyResult{PublicationFinalized: true}), database.ErrNotFound)
	require.ErrorIs(t, log.CompleteFailed(t.Context(), "999999", &ApplyResult{}), database.ErrNotFound)
	require.Equal(t, before, g4OpRow(t, repo, id))

	journal := models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: "/dst/a.jpg", Backup: "/dst/a.jpg.dlbak.1", DestSeq: 1}}, Roots: []string{"/dst/root"}})
	next, persist, merged, err := completionLedgerMergeOpt(journal, "", "", true)
	require.True(t, err == nil && !persist && merged == journal && len(next.Replacements) == 0)
	next, persist, merged, err = completionLedgerMergeOpt(journal, "", "/dst/leaf", true)
	require.True(t, err == nil && persist && len(next.Roots) == 2 && len(next.Replacements) == 1)
	_, persist, _, err = completionLedgerMergeOpt(merged, "", "/dst/leaf", true)
	require.True(t, err == nil && !persist)
	_, persist, merged, err = completionLedgerMergeOpt(`{"replacements":broken`, `{"delete":broken`, "", true)
	require.True(t, err != nil && !persist && merged == "")

	fresh := `{"delete":["/fresh/movie.nfo"]}`
	for _, tc := range []struct{ p, f, w string }{{`{"replacements":broken`, fresh, fresh}, {`{"replacements":[]}`, fresh, fresh}, {`{}`, fresh, fresh}, {journal, `{"delete":broken`, `{"delete":broken`}} {
		require.Equal(t, tc.w, mergeReplacementLedgerIntents(tc.p, tc.f, true))
	}
	got := g4Ok(models.ParseGeneratedFiles(mergeReplacementLedgerIntents(models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/dst/r"}}), fresh, true)))
	require.True(t, assert.Equal(t, []string{"/dst/r"}, got.Roots) && assert.Equal(t, []string{"/fresh/movie.nfo"}, got.Delete))
	require.Equal(t, `{"roots":broken`, appendLedgerRoot(`{"roots":broken`, "/r"))
	seeded := models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/dst/r"}})
	require.Equal(t, seeded, appendLedgerRoot(seeded, "/dst/r"))
	require.Equal(t, []string{"/dst/r"}, g4Ok(models.ParseGeneratedFiles(appendLedgerRoot("", "/dst/r"))).Roots)

	m2, persist, _, err := completionLedgerMergeOpt(
		models.MarshalLedgerJSON(models.GeneratedFilesJSON{Delete: []string{"/l/x.nfo"}, PlannedDeletes: []models.DeleteEntry{{Path: "/l/a.jpg", SHA256: "pa"}}}),
		models.MarshalLedgerJSON(models.GeneratedFilesJSON{Delete: []string{"/l/x.nfo", "/l/n.nfo"}, PlannedDeletes: []models.DeleteEntry{{Path: "/l/a.jpg", SHA256: "pa"}, {Path: "/l/b.jpg", SHA256: "pb"}}}), "", true)
	require.True(t, err == nil && persist && len(m2.PlannedDeletes) == 2 && assert.Equal(t, []string{"/l/x.nfo", "/l/n.nfo"}, m2.Delete))

	sib := models.FileMove{OriginalPath: "/s/m-cd2.mp4", NewPath: "/l/m/m-cd2.mp4"}
	m3, persist, _, err := completionLedgerMergeOpt(models.MarshalLedgerJSON(models.GeneratedFilesJSON{PlannedDeletes: []models.DeleteEntry{{Path: sib.NewPath, SHA256: "ps"}, {Path: "/l/m/p.jpg", SHA256: "pp"}}}), models.MarshalLedgerJSON(models.GeneratedFilesJSON{MoveBack: []models.FileMove{sib}}), "", true)
	require.True(t, err == nil && persist && len(m3.PlannedDeletes) == 1 && m3.PlannedDeletes[0].Path == "/l/m/p.jpg")
	m4, _, _, err := completionLedgerMergeOpt(models.MarshalLedgerJSON(models.GeneratedFilesJSON{MoveBack: []models.FileMove{sib}}), models.MarshalLedgerJSON(models.GeneratedFilesJSON{PlannedDeletes: []models.DeleteEntry{{Path: sib.NewPath, SHA256: "ps"}, {Path: "/l/m/f.jpg", SHA256: "pf"}}}), "", true)
	require.True(t, err == nil && len(m4.PlannedDeletes) == 1 && m4.PlannedDeletes[0].Path == "/l/m/f.jpg")

	opID := g4BeginOp(t, log, "W9-RACE", "/s/W9.mp4", "/dst/seed")
	require.NoError(t, log.RecordReplacement(ctx, opID, "/dst/w9/p.jpg", "/dst/w9/p.jpg.dlbak.1"))
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, side := range []string{"a", "b"} {
		wg.Add(1)
		go func(s string) {
			defer wg.Done()
			errs <- log.Complete(ctx, opID, &ApplyResult{Movie: &models.Movie{ID: "W9-RACE"}, NFOPath: "/dst/w9/" + s + ".nfo", DownloadPaths: []string{"/dst/w9/" + s + ".jpg"}, OrganizeResult: &organizer.OrganizeResult{NewPath: "/dst/w9/W9.mp4", FolderPath: "/dst/leaf-" + s}})
		}(side)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		require.NoError(t, e)
	}
	rec, gf := g4OpRow(t, repo, opID), p3Ledger(t, repo, opID)
	require.True(t, rec.RevertStatus == models.RevertStatusApplied && rec.NewPath == "/dst/w9/W9.mp4" && len(gf.Replacements) == 1 && len(gf.Delete) > 0 && assert.Contains(t, gf.Roots, "/dst/seed") && assert.Contains(t, gf.Roots, "/dst/leaf-a") && assert.Contains(t, gf.Roots, "/dst/leaf-b"))

	saved := models.BatchFileOperation{ID: 21, RevertStatus: models.RevertStatusApplied}
	mr := &hookJournalRepo{
		onFindByID: func(_ context.Context, id uint) (*models.BatchFileOperation, error) {
			require.Equal(t, uint(21), id)
			return &models.BatchFileOperation{ID: 21, BatchJobID: "j", MovieID: "W25X", RevertStatus: models.RevertStatusApplied}, nil
		},
		onUpdateJournalInTx: func(c context.Context, id uint, fn database.JournalUpdateFn) error {
			require.Equal(t, uint(21), id)
			w := saved
			next, p, err := fn(&w)
			if err != nil {
				return err
			}
			cols := g4Ok(database.ResolveJournalCompletionColumns(c))
			if cols != nil {
				w.NewPath, w.InPlaceRenamed, w.OriginalDirPath = cols.NewPath, cols.InPlaceRenamed, cols.OriginalDirPath
				if cols.RevertStatus != "" {
					w.RevertStatus = cols.RevertStatus
				}
				if cols.FoundNFOPath != "" {
					w.NFOPath = cols.FoundNFOPath
				} else if w.NFOPath == "" {
					w.NFOPath = cols.NFOPath
				}
			}
			if p {
				w.GeneratedFiles = models.MarshalLedgerJSON(next)
			}
			saved = w
			return nil
		},
	}
	require.NoError(t, NewDBRevertLog(mr, nil, "j", nil, nil, nil).CompleteFailed(ctx, "21", &ApplyResult{Movie: &models.Movie{ID: "W25X"}, FoundNFOPath: "/found/w.nfo", OrganizeResult: &organizer.OrganizeResult{NewPath: "/dst/w.mp4", FolderPath: "/dst/w", OldDirectoryPath: "/old/w"}}))
	assert.True(t, saved.NFOPath == "/found/w.nfo" && saved.OriginalDirPath == "/old/w")

	for _, res := range []*ApplyResult{nil, {NFOPath: "/lib/m.nfo"}} {
		var findCalls int
		r := &hookJournalRepo{
			onFindByID: func(_ context.Context, id uint) (*models.BatchFileOperation, error) {
				findCalls++
				require.Equal(t, uint(42), id)
				return nil, nil
			},
		}
		fs := wfMemFS(t, map[string]string{"/lib/m.nfo": "existing"})
		require.NoError(t, NewDBRevertLog(r, NewRevertLogConfig(true, nil), "m", fs, nil, nil).CompleteFailed(ctx, "42", res))
		require.Equal(t, 1, findCalls)
		require.Equal(t, "existing", wfRead(t, fs, "/lib/m.nfo"))
	}
	row := &models.BatchFileOperation{ID: 42, RevertStatus: models.RevertStatusApplied, GeneratedFiles: `{"delete":["/lib/m.nfo"]}`, NFOPath: "/lib/m.nfo"}
	b4 := *row
	var updateCalls int
	r2 := &hookJournalRepo{
		onUpdateNonJournalFields: func(_ context.Context, op *models.BatchFileOperation) error {
			updateCalls++
			require.Same(t, row, op)
			return fmt.Errorf("c: %w", database.ErrOperationRowReverted)
		},
	}
	require.NoError(t, (&dbRevertLog{repo: r2}).persistNonJournalColumns(ctx, "42", row, applyJournalState{raw: row.GeneratedFiles, status: row.RevertStatus}))
	require.Equal(t, 1, updateCalls)
	b4.RevertStatus = models.RevertStatusReverted
	require.Equal(t, b4, *row)

	assert.True(t, !noopJournal(nil) && !noopJournal(&ApplyResult{OrganizeResult: &organizer.OrganizeResult{NewPath: w241Target}}) && noopJournal(&ApplyResult{PrePublication: true}) && noopJournal(&ApplyResult{OrganizeResult: &organizer.OrganizeResult{PrePublication: true}}) && noopJournal(&ApplyResult{OrganizeResult: &organizer.OrganizeResult{DuplicateSkipped: true}}) && determineOperationType(false, organizer.LinkModeNone, false) == models.OperationTypeCopy && determineOperationType(false, organizer.LinkModeHard, false) == models.OperationTypeHardlink && determineOperationType(false, organizer.LinkModeSoft, false) == models.OperationTypeSymlink)
	rlFence := NewDBRevertLog(&hookJournalRepo{onCreate: func(context.Context, *models.BatchFileOperation) error { return database.ErrJobPruning }}, NewRevertLogConfig(true, nil), "j", afero.NewMemMapFs(), nil, nil)
	opFence, err := rlFence.Begin(ctx, ApplyCmd{Movie: &models.Movie{ID: "W248"}, Match: models.FileMatchInfo{Path: "/s/W.mp4", MovieID: "W248"}, Organize: OrganizeOptions{MoveFiles: true}})
	require.True(t, errors.Is(err, database.ErrJobPruning) && opFence == "")
}

func TestRevertLogIntentAndCopyDigestChannels(t *testing.T) {
	ctx := context.Background()
	db, _ := pr260ArtifactDB(t)
	movie := pr260FencedMovie(t, db, "intents", "")
	fs, root, src, _, multipart, _, match := pr260FencedFiles(t, "intents")
	repo := database.NewBatchFileOperationRepository(db)
	log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "intents", fs, nil, nil)
	dest := filepath.Join(root, "library")
	opID := g4Ok(log.Begin(ctx, ApplyCmd{Movie: &movie, Match: match, DestPath: dest}))
	vid, sub, extra, sib := filepath.Join(dest, "m", "m.mp4"), filepath.Join(dest, "m", "m.srt"), filepath.Join(dest, "m", "m.sup"), filepath.Join(dest, "m", filepath.Base(multipart))
	const sealed = "9F86D081884C7D659A2FEAA0C55AD015A3BF4F1B2B0B822CD15D6C15B0F00A08"
	g4NoErr(t,
		log.RecordDeleteIntent(ctx, opID, []models.DeleteEntry{{Path: sub, SHA256: "aa11"}, {Path: vid, CopySize: 4096, CopyPartialSHA256: "bb22"}, {Path: extra, SHA256: "cc33"}, {Path: sib, SHA256: "dd44"}}),
		log.FinalizeDeleteIntentCopyDigest(ctx, opID, vid, sealed), log.FinalizeDeleteIntentCopyDigest(ctx, opID, vid, sealed),
		log.FinalizeDeleteIntentCopyDigest(ctx, opID, filepath.Join(dest, "never.bin"), sealed), log.FinalizeDeleteIntentCopyDigest(ctx, opID, sub, sealed),
	)
	byPath := map[string]models.DeleteEntry{}
	for _, pd := range p3Ledger(t, repo, opID).PlannedDeletes {
		byPath[pd.Path] = pd
	}
	assert.True(t, byPath[vid].SHA256 == strings.ToLower(sealed) && byPath[vid].CopySize == 0 && byPath[vid].CopyPartialSHA256 == "" && byPath[sub].SHA256 == "aa11")
	keep := []models.FileMove{{OriginalPath: multipart, NewPath: sib}}
	g4NoErr(t, log.RecordMoveIntent(ctx, opID, src, vid), log.ReconcileMoveIntents(ctx, opID, keep), log.ReconcileDeleteIntents(ctx, opID, []string{sub}), log.ReconcileDeleteIntents(ctx, opID, []string{sub}))
	assert.ElementsMatch(t, keep, p3Ledger(t, repo, opID).MoveBack)
	require.True(t, len(p3Ledger(t, repo, opID).PlannedDeletes) == 1 && p3Ledger(t, repo, opID).PlannedDeletes[0].Path == sub)
	again, _, _, err := completionLedgerMergeOpt(g4OpRow(t, repo, opID).GeneratedFiles, models.MarshalLedgerJSON(models.GeneratedFilesJSON{Delete: []string{sub}}), "", true)
	require.True(t, err == nil && len(again.PlannedDeletes) == 0)
	g4NoErr(t, db.Model(&models.BatchFileOperation{}).Where("id = ?", mustParseOpID(t, opID)).Update("generated_files", models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{dest}})).Error, log.ReconcileDeleteIntents(ctx, opID, nil), db.Model(&models.BatchFileOperation{}).Where("id = ?", mustParseOpID(t, opID)).Update("generated_files", "{broken").Error)
	require.Error(t, log.ReconcileMoveIntents(ctx, opID, nil))
	for _, e := range []error{
		log.FinalizeDeleteIntentCopyDigest(ctx, "nan", "/x", "aa"), log.FinalizeDeleteIntentCopyDigest(ctx, "0", "/x", "aa"),
		log.FinalizeDeleteIntentCopyDigest(ctx, "1", "", "aa"), log.FinalizeDeleteIntentCopyDigest(ctx, "1", "/x", ""),
		log.FinalizeDeleteIntentCopyDigest(ctx, "987654", "/x", "aa"), log.RecordDeleteIntent(ctx, "0", []models.DeleteEntry{{Path: "/a"}}),
		log.ReconcileDeleteIntents(ctx, "abc", nil), log.ReconcileDeleteIntents(ctx, "99999999", nil),
	} {
		require.Error(t, e)
	}
	noop := NewRevertLogFromConfig(nil, NewRevertLogConfig(true, nil), "j", afero.NewMemMapFs(), nil, nil)
	op0, err := noop.Begin(ctx, ApplyCmd{})
	noop.CaptureSnapshot(ctx, "", ApplyCmd{})
	g4NoErr(t, err, log.FinalizeDeleteIntentCopyDigest(ctx, "", "/x", "aa"), log.RecordDeleteIntent(ctx, "", nil), log.ReconcileDeleteIntents(ctx, "", nil),
		noop.Complete(ctx, "", nil), noop.CompleteFailed(ctx, "", nil), noop.RecordReplacement(ctx, "", "d", "b"), noop.ReleaseReplacement(ctx, "", "d", "b"),
		noop.ConfirmReplacement(ctx, "", "d", "b"), noop.MarkReplacementRestorePending(ctx, "1", "/d", "/b"), noop.MarkReplacementRestorePendingKind(ctx, "1", "/d", "/b", models.RestorePendingKindClean),
		noop.RecordDeleteIntent(ctx, "1", nil), noop.ReconcileMoveIntents(ctx, "1", nil), noop.ReconcileDeleteIntents(ctx, "1", nil), noop.FinalizeDeleteIntentCopyDigest(ctx, "1", "/x", "aa"))
	require.True(t, op0 == "" && replacementRecorder(noop) == nil)
}

func TestRevertLogConcurrentRevertAndSnapshots(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		onJournal bool
		wantErr   bool
		run       func(*dbRevertLog, OperationID) error
	}{
		{"complete", true, true, func(rl *dbRevertLog, id OperationID) error {
			return rl.Complete(ctx, id, &ApplyResult{Movie: &models.Movie{ID: "W15"}, NFOPath: "/dst/a.nfo", DownloadPaths: []string{"/dst/a.jpg"}, OrganizeResult: &organizer.OrganizeResult{NewPath: "/dst/a.mp4", FolderPath: "/dst"}})
		}},
		{"complete_failed", true, true, func(rl *dbRevertLog, id OperationID) error {
			return rl.CompleteFailed(ctx, id, &ApplyResult{Movie: &models.Movie{ID: "W15"}, NFOPath: "/dst/a.nfo", OrganizeResult: &organizer.OrganizeResult{NewPath: "/dst/a.mp4"}})
		}},
		{"complete_nil", true, true, func(rl *dbRevertLog, id OperationID) error { return rl.Complete(ctx, id, nil) }},
		{"complete_failed_nil", true, true, func(rl *dbRevertLog, id OperationID) error { return rl.CompleteFailed(ctx, id, nil) }},
		{"capture_snapshot", false, false, func(rl *dbRevertLog, id OperationID) error {
			rl.CaptureSnapshot(ctx, id, ApplyCmd{Movie: &models.Movie{ID: "W15"}, Match: models.FileMatchInfo{Path: "/src/W15.mp4", MovieID: "W15"}})
			return nil
		}},
	} {
		_, realRepo, _, rl := g4NewRevertHarness(t, "w15-"+tc.name)
		var once sync.Once
		var auth *models.BatchFileOperation
		armed := false
		flip := func(id uint) error {
			var err error
			once.Do(func() {
				if err = realRepo.UpdateRevertStatus(ctx, id, models.RevertStatusReverted); err == nil {
					auth, err = realRepo.FindByID(ctx, id)
				}
			})
			return err
		}
		rl.repo = &hookJournalRepo{
			BatchFileOperationRepositoryInterface: realRepo,
			onUpdateJournalInTx: func(c context.Context, id uint, fn database.JournalUpdateFn) error {
				if armed && tc.onJournal {
					if err := flip(id); err != nil {
						return err
					}
				}
				return realRepo.UpdateJournalInTx(c, id, fn)
			},
			onUpdateNonJournalFields: func(c context.Context, op *models.BatchFileOperation) error {
				if armed && !tc.onJournal {
					if err := flip(op.ID); err != nil {
						return err
					}
				}
				return realRepo.UpdateNonJournalFields(c, op)
			},
		}
		opID := g4BeginOp(t, rl, "W15", "/src/W15.mp4", "/dst/W15")
		if tc.name == "complete" {
			require.NoError(t, rl.RecordReplacement(ctx, opID, "/dst/p.jpg", "/dst/p.jpg.dlbak.1"))
		}
		armed = true
		err := tc.run(rl, opID)
		row := g4OpRow(t, realRepo, opID)
		require.True(t, ((tc.wantErr && assert.ErrorContains(t, err, "admitted to Undo or is terminal")) || (!tc.wantErr && err == nil)) && auth != nil && assert.Equal(t, auth, row) && row.RevertStatus == models.RevertStatusReverted && row.RevertedAt != nil)
	}

	_, repo, fs, rl := g4NewRevertHarness(t, "snap")
	wfWrite(t, fs, "/source/ABC-001-cd1.nfo", "<movie><title>Multipart</title></movie>")
	cmd := ApplyCmd{Movie: &models.Movie{ID: "ABC-001"}, Match: models.FileMatchInfo{Path: "/source/ABC-001-cd1.mp4", MovieID: "ABC-001", IsMultiPart: true, PartSuffix: "-cd1", PartNumber: 1}, Organize: OrganizeOptions{MoveFiles: true}}
	opID := g4Ok(rl.Begin(ctx, cmd))
	for _, id := range []OperationID{"", "nan", "31337", opID} {
		rl.CaptureSnapshot(ctx, id, cmd)
	}
	require.NotNil(t, g4OpRow(t, repo, opID))
	for _, findErr := range []error{errors.New("db err"), nil} {
		mr := &hookJournalRepo{
			onFindByID: func(_ context.Context, id uint) (*models.BatchFileOperation, error) {
				require.Equal(t, uint(1), id)
				return nil, findErr
			},
		}
		NewDBRevertLog(mr, nil, "j", nil, nil, nil).CaptureSnapshot(ctx, "1", ApplyCmd{Movie: &models.Movie{ID: "T"}, Match: models.FileMatchInfo{Path: "/t/f.mp4"}})
	}
	require.Empty(t, g4Ok(rl.Begin(ctx, ApplyCmd{})))
}

func TestRevertLogReplacementsSeedsAndPartialPublish(t *testing.T) {
	ctx := context.Background()
	_, repo, _, rl := g4NewRevertHarness(t, "job-p3")
	opID := g4BeginOp(t, rl, "PAR-900", "/s/PAR.mkv", "/out/base")
	dest := "/dst/PAR/poster.jpg"
	const n = 20
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = rl.RecordReplacement(ctx, opID, dest, fmt.Sprintf("%s.dlbak.%02d", dest, i))
		}(i)
	}
	wg.Wait()
	g4NoErr(t, errs...)
	gf := p3Ledger(t, repo, opID)
	require.Len(t, gf.Replacements, n)
	seqs := make([]int64, n)
	for i, rep := range gf.Replacements {
		seqs[i] = rep.DestSeq
	}
	sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })
	for i := range n {
		require.Equal(t, int64(i+1), seqs[i])
	}

	op2 := g4BeginOp(t, rl, "OPS-1", "/s/OPS.mkv", "/out/base")
	d2, b2 := "/dst/OPS/p.jpg", "/dst/OPS/p.jpg.dlbak.0123456789abcdef"
	require.NoError(t, rl.RecordReplacement(ctx, op2, d2, b2))
	require.False(t, p3Ledger(t, repo, op2).Replacements[0].Installed)
	g4NoErr(t, rl.ConfirmReplacement(ctx, op2, d2, b2), rl.ConfirmReplacement(ctx, op2, d2, b2),
		rl.MarkReplacementRestorePendingKind(ctx, op2, d2, b2, models.RestorePendingKindClean), rl.MarkReplacementRestorePendingKind(ctx, op2, d2, b2, models.RestorePendingKindClean),
		rl.MarkReplacementRestorePendingKind(ctx, op2, d2+"/o", b2+".o", models.RestorePendingKindClean))
	row := g4OpRow(t, repo, op2)
	require.True(t, strings.Contains(row.GeneratedFiles, `"restore_pending":true`) && !strings.Contains(row.GeneratedFiles, "restore_pending_kind") && p3Ledger(t, repo, op2).Replacements[0].PendingKind() == models.RestorePendingKindClean)
	g4NoErr(t, rl.ReleaseReplacement(ctx, op2, d2, b2), rl.ReleaseReplacement(ctx, op2, d2, b2),
		rl.seedRoot(ctx, op2, "/out/base/A/B/C/M"), rl.seedRoot(ctx, op2, "/out/base/A/B/C/M"),
		rl.seedRoot(ctx, "", "/x"), rl.seedRoot(ctx, "nan", "/x"), rl.seedRoot(ctx, "0", "/x"), rl.seedRoot(ctx, "424242", ""))
	require.True(t, len(p3Ledger(t, repo, op2).Replacements) == 0 && assert.Equal(t, []string{"/out/base", "/out/base/A/B/C/M"}, p3Ledger(t, repo, op2).Roots))
	for _, e := range []error{
		rl.MarkReplacementRestorePendingKind(ctx, "1", d2, b2, "future"), rl.MarkReplacementRestorePendingKind(ctx, "0", d2, b2, models.RestorePendingKindClean), rl.MarkReplacementRestorePendingKind(ctx, op2, d2, b2, ""),
		rl.seedRoot(ctx, "424242", "/x"),
	} {
		require.Error(t, e)
	}
	for _, bad := range []OperationID{"", "nan", "424242"} {
		for _, e := range []error{rl.RecordReplacement(ctx, bad, d2, b2), rl.ReleaseReplacement(ctx, bad, d2, b2), rl.ConfirmReplacement(ctx, bad, d2, b2), rl.MarkReplacementRestorePendingKind(ctx, bad, d2, b2, models.RestorePendingKindClean)} {
			require.Error(t, e)
		}
	}
	corrupt := g4OpRow(t, repo, op2)
	corrupt.GeneratedFiles = `{"replacements":broken`
	require.NoError(t, repo.Update(ctx, corrupt))
	for _, e := range []error{rl.RecordReplacement(ctx, op2, d2, b2), rl.ReleaseReplacement(ctx, op2, d2, b2), rl.ConfirmReplacement(ctx, op2, d2, b2)} {
		require.Error(t, e)
	}

	flaky, flakyErr := g4NewFailUpdateRepo(repo, errors.New("wedged"))
	broken := NewDBRevertLog(flaky, NewRevertLogConfig(true, nil), "jx", afero.NewMemMapFs(), nil, nil).(*dbRevertLog)
	for _, e := range []error{broken.RecordReplacement(ctx, opID, dest, dest+".c"), broken.ReleaseReplacement(ctx, opID, dest, dest+".dlbak.00"), broken.ConfirmReplacement(ctx, opID, dest, dest+".dlbak.00"), broken.seedRoot(ctx, opID, "/out/z")} {
		require.Error(t, e)
	}
	scanFail := NewDBRevertLog(&hookJournalRepo{BatchFileOperationRepositoryInterface: repo, onFindOperationsByDestination: func(context.Context, string) ([]models.BatchFileOperation, error) {
		return nil, errors.New("scan wedged")
	}}, NewRevertLogConfig(true, nil), "jx", afero.NewMemMapFs(), nil, nil)
	require.Error(t, scanFail.RecordReplacement(ctx, opID, dest, dest+".d"))

	capDL := &capturingDownloader{outcome: &downloader.DownloadOutcome{}}
	state := &applyPipelineState{movie: &models.Movie{ID: "GATE-1"}, finalDir: "/out/leaf"}
	require.ErrorContains(t, (&applyOrchImpl{downloader: capDL, revertLog: broken}).stepDownload(ctx, ApplyCmd{Movie: state.movie, Match: models.FileMatchInfo{Path: "/s/g.mkv"}, Download: true, OverwriteExistingMedia: true}, opID, state, &stepCompletion{}), "discovery-root seed")
	require.NoError(t, (&applyOrchImpl{downloader: capDL, revertLog: broken}).stepDownload(ctx, ApplyCmd{Movie: state.movie, Match: models.FileMatchInfo{Path: "/s/g.mkv"}, Download: true}, opID, state, &stepCompletion{}))
	*flakyErr = nil
	require.NoError(t, (&applyOrchImpl{downloader: capDL, revertLog: rl}).stepDownload(ctx, ApplyCmd{Movie: state.movie, Match: models.FileMatchInfo{Path: "/s/g.mkv"}, Download: true, OverwriteExistingMedia: true}, opID, state, &stepCompletion{}))

	mr := &hookJournalRepo{
		onUpdateJournalInTx: func(_ context.Context, id uint, fn database.JournalUpdateFn) error {
			require.Equal(t, uint(1), id)
			next, p, err := fn(&models.BatchFileOperation{ID: 1, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: "/d/k.jpg", Backup: "/d/k.bak", DestSeq: 1}}})})
			require.True(t, err == nil && !p && len(next.Replacements) == 1)
			return err
		},
	}
	require.NoError(t, NewDBRevertLog(mr, nil, "j", nil, nil, nil).ReleaseReplacement(ctx, "1", "/d/o.jpg", "/d/o.bak"))

	mr2 := &hookJournalRepo{
		onFindOperationsByDestination: func(_ context.Context, destination string) ([]models.BatchFileOperation, error) {
			require.Equal(t, "/d/seq.jpg", destination)
			return []models.BatchFileOperation{
				{GeneratedFiles: `{"replacements":broken`},
				{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: "/d/seq.jpg", Backup: "/d/old.bak", DestSeq: 7}}})},
			}, nil
		},
		onUpdateJournalInTx: func(_ context.Context, id uint, fn database.JournalUpdateFn) error {
			require.Equal(t, uint(1), id)
			next, p, err := fn(&models.BatchFileOperation{ID: id, RevertStatus: models.RevertStatusApplied, GeneratedFiles: `{}`})
			require.True(t, err == nil && p && len(next.Replacements) == 1 && next.Replacements[0].DestSeq == 8)
			return err
		},
	}
	require.NoError(t, NewDBRevertLog(mr2, nil, "j", nil, nil, nil).RecordReplacement(ctx, "1", "/d/seq.jpg", "/d/new.bak"))

	_, repoP, base, rlP := g4NewRevertHarness(t, "job-w241")
	g4WriteAll(t, base, map[string]string{"/in/A.mkv": "a-bytes", "/in/B.mkv": "b-bytes"})
	dst := filepath.FromSlash(w241Target)
	var rmFailed atomic.Bool
	poison := &hookFS{
		Fs: base,
		onRename: func(o, n string) error {
			if filepath.Clean(o) == filepath.Clean("/in/A.mkv") && filepath.Clean(n) == filepath.Clean(dst) {
				return &os.LinkError{Op: "rename", Old: o, New: n, Err: syscall.EXDEV}
			}
			return base.Rename(o, n)
		},
		onRemove: func(n string) error {
			if info, err := base.Stat(n); err == nil && info.Mode().IsRegular() && info.Size() > 0 && rmFailed.CompareAndSwap(false, true) {
				return &os.PathError{Op: "remove", Path: n, Err: syscall.EPERM}
			}
			return base.Remove(n)
		},
	}
	org := organizer.NewOrganizer(poison, &organizer.Config{FolderFormat: "shared", FileFormat: "shared", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, nil, nil)
	tracker := organizer.NewDuplicateTracker(false)
	tracker.PrimeBatch([]organizer.DuplicatePriming{{SourcePath: "/in/A.mkv", TargetPath: w241Target, WillMove: true}, {SourcePath: "/in/B.mkv", TargetPath: w241Target, WillMove: true}})
	mkCmd := func(id, src, name string) organizer.OrganizeCmd {
		return organizer.OrganizeCmd{Match: models.FileMatchInfo{MovieID: id, Path: src, Name: name, Extension: ".mkv"}, Movie: &models.Movie{ID: id}, DestDir: "/dest", MoveFiles: true, ForceUpdate: true, DuplicateTracker: tracker}
	}
	resA, errA := org.Organize(ctx, mkCmd("ABC-100", "/in/A.mkv", "A.mkv"))
	require.True(t, errA != nil && rmFailed.Load() && resA != nil && filepath.ToSlash(resA.NewPath) == w241Target && !resA.Moved)
	resB := g4Ok(org.Organize(ctx, mkCmd("ABC-200", "/in/B.mkv", "B.mkv")))
	require.True(t, resB.DuplicateSkipped && !resB.Moved && len(resB.Warnings) == 1)
	opA, opB := g4BeginOp(t, rlP, "ABC-100", "/in/A.mkv", "/dest"), g4BeginOp(t, rlP, "ABC-200", "/in/B.mkv", "/dest")
	g4NoErr(t, rlP.CompleteFailed(ctx, opA, &ApplyResult{Movie: &models.Movie{ID: "ABC-100"}, OrganizeResult: resA}), rlP.Complete(ctx, opB, &ApplyResult{Movie: &models.Movie{ID: "ABC-200"}, OrganizeResult: resB}))
	require.True(t, g4OpRow(t, repoP, opA).RevertStatus == models.RevertStatusFailed && g4OpRow(t, repoP, opB).RevertStatus == models.RevertStatusNoOp)

	rev := history.NewReverter(poison, repoP)
	rb := g4Ok(rev.RevertScrape(ctx, "job-w241", "ABC-200"))
	assert.True(t, len(rb.Outcomes) == 0 && rb.Total == 0 && wfRead(t, base, dst) == "a-bytes")
	assert.NotEqual(t, models.RevertOutcomeReverted, g4Ok(rev.RevertScrape(ctx, "job-w241", "ABC-100")).Outcomes[0].Outcome)
	require.NoError(t, base.Remove("/in/A.mkv"))
	require.Equal(t, models.RevertOutcomeReverted, g4Ok(rev.RevertScrape(ctx, "job-w241", "ABC-100")).Outcomes[0].Outcome)
	assert.True(t, wfRead(t, base, "/in/A.mkv") == "a-bytes" && wfRead(t, base, "/in/B.mkv") == "b-bytes")
	wfNoExist(t, base, dst)
}

type capturingDownloader struct {
	cmd     downloader.DownloadCmd
	outcome *downloader.DownloadOutcome
}

func (d *capturingDownloader) Download(_ context.Context, cmd downloader.DownloadCmd) (*downloader.DownloadOutcome, error) {
	d.cmd = cmd
	return d.outcome, nil
}

type g4CastGateOrganizer struct {
	noopPlanOrganizer
	calls int
	fs    afero.Fs
}

func (o *g4CastGateOrganizer) Organize(_ context.Context, cmd organizer.OrganizeCmd) (*organizer.OrganizeResult, error) {
	o.calls++
	return nil, o.fs.Rename(cmd.Match.Path, "/mutated.mp4")
}

type stubBatchOpRepo struct {
	hookJournalRepo
	onFindByBatchJobID func(context.Context, string) ([]models.BatchFileOperation, error)
}

func (r *stubBatchOpRepo) FindByBatchJobID(ctx context.Context, batchJobID string) ([]models.BatchFileOperation, error) {
	return r.onFindByBatchJobID(ctx, batchJobID)
}

func TestScrapedMediaSnapshotAndUpdateRevert(t *testing.T) {
	assert.Nil(t, snapshotScrapedMedia(nil))
	var nilSnap *scrapedMediaSnapshot
	m0 := &models.Movie{ID: "T-4", Title: "Existing"}
	assert.True(t, nilSnap.overlay(nil) == nil && assert.Equal(t, m0, nilSnap.overlay(m0)))

	mv := &models.Movie{
		Poster: models.PosterState{CoverURL: "cover", PosterURL: "poster", CroppedPosterURL: "cropped", ShouldCropPoster: true}, TrailerURL: "trailer",
		Screenshots: []string{"shot-1"}, Actresses: []models.Actress{{JapaneseName: "女優", ThumbURL: "thumb", Translations: []models.ActressTranslation{{DisplayName: "name"}}}},
	}
	snap := snapshotScrapedMedia(mv)
	mv.Screenshots[0], mv.Actresses[0].ThumbURL, mv.Actresses[0].Translations[0].DisplayName = "x", "x", "x"
	require.True(t, snap != nil && snap.Screenshots[0] == "shot-1" && snap.Actresses[0].ThumbURL == "thumb" && snap.Actresses[0].Translations[0].DisplayName == "name" && snap.CoverURL == "cover" && snap.ShouldCropPoster)

	dl := (&scrapedMediaSnapshot{
		CoverURL: "nc", PosterURL: "np", CroppedPosterURL: "ncr", ShouldCropPoster: true, TrailerURL: "nt", Screenshots: []string{"ns"},
		Actresses: []models.Actress{{JapaneseName: "桜花", FirstName: "Scraped", LastName: "Name", ThumbURL: "nt"}, {JapaneseName: "新規", FirstName: "Fresh", LastName: "Only", ThumbURL: "ft"}},
	}).overlay(&models.Movie{
		ID: "T-1", Title: "Merged", Poster: models.PosterState{CoverURL: "oc", PosterURL: "op", CroppedPosterURL: "ocr"}, TrailerURL: "ot", Screenshots: []string{"os"},
		Actresses: []models.Actress{{JapaneseName: "桜花", FirstName: "Merged", LastName: "Name", ThumbURL: "ot"}, {JapaneseName: "NFOのみ", ThumbURL: "ont"}},
	})
	require.True(t, dl.Title == "Merged" && dl.Poster.CoverURL == "nc" && dl.Poster.ShouldCropPoster && dl.TrailerURL == "nt" && len(dl.Actresses) == 3 && dl.Actresses[0].FirstName == "Merged" && dl.Actresses[0].ThumbURL == "nt" && dl.Actresses[1].ThumbURL == "" && dl.Actresses[2].ThumbURL == "ft")

	scraped := []models.Actress{{JapaneseName: "同名", DMMID: 1, ThumbURL: "wrong"}, {JapaneseName: "同名", DMMID: 2, ThumbURL: "right"}}
	res := overlayActressThumbs([]models.Actress{{JapaneseName: "同名", DMMID: 2}}, scraped)
	res[1].ThumbURL = "mut"
	assert.True(t, len(res) == 2 && res[0].ThumbURL == "right" && res[1].DMMID == 1 && scraped[0].ThumbURL == "wrong")
	unres := &models.Movie{Credits: []models.MovieCredit{{CreditedName: "Unresolved"}}}
	credits, ok := snapshotScrapedMedia(unres).overlay(unres).RenderingCredits()
	require.True(t, ok && credits[0].Actress == nil)

	anchor, replaced, created := "/source/T-16.mp4", "/source/T-16-fanart.jpg", "/source/T-16-trailer.mp4"
	fs := wfMemFS(t, map[string]string{anchor: "video", replaced: "old cover", created: "new trailer"})
	gen := g4Ok(json.Marshal(models.GeneratedFilesJSON{Delete: []string{created}}))
	op := models.BatchFileOperation{ID: 1600, BatchJobID: "job-016", MovieID: "T-16", OriginalPath: anchor, OperationType: models.OperationTypeUpdate, RevertStatus: models.RevertStatusApplied, GeneratedFiles: string(gen)}
	var txCalls int
	repo := &stubBatchOpRepo{
		onFindByBatchJobID: func(_ context.Context, batchJobID string) ([]models.BatchFileOperation, error) {
			require.Equal(t, "job-016", batchJobID)
			return []models.BatchFileOperation{op}, nil
		},
		hookJournalRepo: hookJournalRepo{
			onFindByID: func(_ context.Context, id uint) (*models.BatchFileOperation, error) {
				require.Equal(t, uint(1600), id)
				return &op, nil
			},
			onUpdateJournalInTx: func(_ context.Context, id uint, fn database.JournalUpdateFn) error {
				txCalls++
				require.Equal(t, op.ID, id)
				next, p, err := fn(&models.BatchFileOperation{ID: op.ID, GeneratedFiles: op.GeneratedFiles, RevertStatus: op.RevertStatus})
				if err == nil {
					require.True(t, p && next.UndoStarted)
					op.GeneratedFiles = models.MarshalLedgerJSON(next)
				}
				return err
			},
			onUpdateRevertStatus: func(_ context.Context, id uint, status models.RevertStatusEnum) error {
				require.Equal(t, uint(1600), id)
				require.Equal(t, models.RevertStatusReverted, status)
				return nil
			},
		},
	}
	require.Equal(t, 1, g4Ok(history.NewReverter(fs, repo).RevertScrape(context.Background(), "job-016", "T-16")).Succeeded)
	require.Equal(t, 1, txCalls)
	wfNoExist(t, fs, created)
	assert.Equal(t, "old cover", wfRead(t, fs, replaced))

	var req atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { req.Add(1); _, _ = w.Write([]byte("rep")) }))
	defer srv.Close()
	failedPath := "/output/T-17-fanart.jpg"
	baseFS := wfMemFS(t, map[string]string{failedPath: "critical old"})
	_, err := downloader.NewDownloader(srv.Client(), &hookFS{Fs: baseFS, onRename: func(o, n string) error {
		if _, e := baseFS.Stat(n); e == nil {
			return errors.New("blocked")
		}
		return baseFS.Rename(o, n)
	}}, &downloader.Config{DownloadCover: true, MediaFormatConfig: organizer.MediaFormatConfig{FanartFormat: "<ID>-fanart.jpg"}}, nil).Download(context.Background(), downloader.DownloadCmd{Movie: &models.Movie{ID: "T-17", Poster: models.PosterState{CoverURL: srv.URL + "/c.jpg"}}, DestDir: "/output", OverwriteExistingMedia: true, Dedup: &sync.Map{}})
	require.True(t, err != nil && req.Load() == 1 && wfRead(t, baseFS, failedPath) == "critical old")
}

func TestNFOCastAmbiguityAndCreditProjection(t *testing.T) {
	for _, fenced := range []bool{false, true} {
		db, _ := pr260ArtifactDB(t)
		a := models.Actress{FirstName: "Canonical", Verified: true}
		mv := models.Movie{ID: "CAST-001", ContentID: "cast001", Title: "Title", RenderGeneration: 7, RenderDirty: true}
		g4NoErr(t, db.Create(&a).Error, db.Create(&mv).Error, db.Create(&models.MovieCredit{MovieContentID: mv.ContentID, ActressID: a.ID, Origin: "user", OverrideName: "Current Alias", UserOverride: true}).Error, db.Model(&mv).Association("Actresses").Replace([]models.Actress{a}))
		snap := g4Ok(db.Repositories().MovieRepo.FindByID(t.Context(), mv.ID))
		files := map[string]string{"/in/CAST-001.mp4": "vid", "/in/CAST-001.nfo": `<movie><id>CAST-001</id><title>Keep</title><actor><name>Prior Alias</name></actor></movie>`, "/in/poster.jpg": "art"}
		fs, eng := wfMemFS(t, files), template.NewEngine()
		org := &g4CastGateOrganizer{fs: fs}
		log := NewDBRevertLog(database.NewBatchFileOperationRepository(db), NewRevertLogConfig(true, nil), "amb", fs, eng, nil)
		cmd := ApplyCmd{Movie: snap, PersistedMovie: true, Match: models.FileMatchInfo{Path: "/in/CAST-001.mp4", Name: "CAST-001.mp4", MovieID: mv.ID}, DestPath: "/in", Organize: OrganizeOptions{Skip: fenced, MoveFiles: true}, Merge: MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}, GenerateNFO: true, OperationMode: operationmode.OperationModeInPlace}
		if fenced {
			cmd.PublicationFence = db.Repositories().MovieRepo.(database.ApplyPublicationFencer)
		}
		res, err := newApplyOrchestrator(fs, org, nil, nfo.NewGenerator(fs, &nfo.Config{FilenameTemplate: "<ID>.nfo", FirstNameOrder: true}), ApplyConfig{}, eng, log, nil, nil).Execute(t.Context(), cmd)
		var amb *nfo.CastAmbiguityError
		require.True(t, errors.As(err, &amb) && res.PrePublication && res.FailedStep == "merge" && !res.Steps.Merged && org.calls == 0)
		for p, b := range files {
			require.Equal(t, b, wfRead(t, fs, p))
		}
		wfNoExist(t, fs, "/mutated.mp4")
		var rows []models.BatchFileOperation
		require.NoError(t, db.Find(&rows).Error)
		if fenced {
			require.True(t, len(rows) == 1 && rows[0].NewPath == "" && rows[0].RevertStatus != models.RevertStatusFailed)
		} else {
			require.Empty(t, rows)
		}
		require.Equal(t, snap.Credits, g4Ok(db.Repositories().MovieRepo.FindByID(t.Context(), mv.ID)).Credits)
	}

	orig := `<movie><id>CAST-001</id><title>Keep</title><actor><name>Prior Alias</name><javinizer-credit version="1" selection="override" movie="cast001" credit="1"/></actor></movie>`
	fs := wfMemFS(t, map[string]string{"/in/CAST-001.mp4": "v", "/in/CAST-001.nfo": orig})
	org := &g4CastGateOrganizer{fs: fs}
	res, err := newApplyOrchestrator(fs, org, nil, nfo.NewGenerator(fs, &nfo.Config{FilenameTemplate: "<ID>.nfo"}), ApplyConfig{}, nil, nil, nil, nil).Execute(t.Context(), ApplyCmd{Movie: &models.Movie{ID: "CAST-001", ContentID: "cast001", Title: "T"}, Match: models.FileMatchInfo{Path: "/in/CAST-001.mp4", Name: "CAST-001.mp4"}, DestPath: "/out", Organize: OrganizeOptions{MoveFiles: true}, Merge: MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}})
	var amb *nfo.CastAmbiguityError
	require.True(t, errors.As(err, &amb) && res.PrePublication && org.calls == 0 && wfRead(t, fs, "/in/CAST-001.nfo") == orig)

	nfoBody := `<movie><id>CAST-001</id><title>Keep</title><actor><name>Unclassified Alias</name></actor></movie>`
	fsD := wfMemFS(t, map[string]string{"/in/CAST-001.nfo": nfoBody, "/in/CAST-001.mp4": "v"})
	gen, dl, ledger := &dupGateCountingNFOGen{stubNFOGen: stubNFOGen{merger: nfo.NewGenerator(fsD, &nfo.Config{FilenameTemplate: "<ID>.nfo"})}}, &dupGateCountingDownloader{}, &dupGateCapturingRevertLog{}
	orchD := newApplyOrchestrator(fsD, &stubOrganizer{result: dupGateSkippedResult()}, dl, gen, ApplyConfig{}, nil, ledger, nil, nil)
	mvD := &models.Movie{ID: "CAST-001", ContentID: "cast001", Title: "T", Credits: []models.MovieCredit{{Origin: "user", CreditedName: "Current"}}}
	cmdD := ApplyCmd{Movie: mvD, Match: models.FileMatchInfo{Path: "/in/CAST-001.mp4", Name: "CAST-001.mp4"}, DestPath: "/dest", Organize: OrganizeOptions{ForceUpdate: true}, Merge: MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}, GenerateNFO: true, Download: true}
	blocked, err := orchD.Execute(t.Context(), cmdD)
	require.True(t, errors.As(err, &amb) && blocked.PrePublication && len(ledger.completed) == 0 && len(ledger.failed) == 0)
	cmdD.Movie = mvD.Clone()
	cmdD.Movie.Credits = nil
	ctrl := g4Ok(orchD.Execute(t.Context(), cmdD))
	require.True(t, ctrl.OrganizeResult.DuplicateSkipped && ctrl.NFOPath == "" && gen.calls.Load() == 0 && dl.calls.Load() == 0 && len(ledger.completed) == 1 && wfRead(t, fsD, "/in/CAST-001.nfo") == nfoBody)

	linked := `<movie><id>CAST-001</id><title>Old</title><actor><name>Old Alias</name><javinizer-credit version="1" selection="override" movie="cast001" credit="42"/></actor></movie>`
	fsC := wfMemFS(t, map[string]string{"/movie.nfo": linked})
	raw := &models.Movie{ID: "CAST-001", ContentID: "cast001", Title: "Fresh", Credits: []models.MovieCredit{{CreditedName: "Reported"}}}
	cres := g4Ok(newCompareOrchestrator(fsC, &mockScraperInterface{result: &scrape.ScrapeResult{Movie: raw}}, nil).Execute(t.Context(), CompareCmd{MovieID: raw.ID, NFOPath: "/movie.nfo", ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}))
	links, ok := cres.NFOData.NFOActorLinks()
	require.True(t, ok && len(links[0]) == 1 && cres.Movie.Actresses[0].FirstName == "Old" && wfRead(t, fsC, "/movie.nfo") == linked)
	require.ErrorAs(t, nfo.NewGenerator(fsC, &nfo.Config{FilenameTemplate: "movie.nfo"}).MergeWithExistingNFO(raw, nfo.MergeWithExistingOptions{Match: models.FileMatchInfo{Path: "/movie.mp4"}, ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}).Err, &amb)
	fsC2 := wfMemFS(t, map[string]string{"/movie.nfo": `<movie><id>CAST-001</id><title>Old</title><actor><name>Prior Alias</name></actor></movie>`})
	_, err = newCompareOrchestrator(fsC2, &mockScraperInterface{result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "CAST-001", ContentID: "cast001", Credits: []models.MovieCredit{{CreditedName: "R", Origin: "user"}}}}}, nil).Execute(t.Context(), CompareCmd{MovieID: "CAST-001", NFOPath: "/movie.nfo", ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true})
	require.True(t, errors.Is(err, ErrMergeFailed) && errors.As(err, &amb))

	for _, overwrite := range []bool{false, true} {
		for _, sel := range []string{"override", "credited", "unedited"} {
			useCred, edited := sel == "credited", sel != "unedited"
			var mu sync.Mutex
			var reqs []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				reqs = append(reqs, r.URL.Path)
				mu.Unlock()
				w.Header().Set("Content-Type", "image/jpeg")
				_, _ = w.Write([]byte("img"))
			}))
			db, _ := pr260ArtifactDB(t)
			ident := models.Actress{FirstName: "Canonical", LastName: "Person", JapaneseName: "正名", ThumbURL: srv.URL + "/fresh.jpg", Verified: true, Origin: "user"}
			hid, ext := models.Actress{FirstName: "Hidden", LastName: "Person", Verified: true, Origin: "user"}, models.Actress{FirstName: "New", LastName: "Face", Verified: true, Origin: "user"}
			mv := models.Movie{ID: "CAST-001", ContentID: "cast001", Title: "Syn", RenderGeneration: 7, RenderDirty: true}
			g4NoErr(t, db.Create(&ident).Error, db.Create(&mv).Error)
			wantName := "Selected Alias"
			cr := models.MovieCredit{MovieContentID: mv.ContentID, ActressID: ident.ID, CreditedName: "Reported Alias", OverrideName: wantName, UserOverride: true, Origin: "user", OrderPinned: true}
			if useCred {
				cr.UserOverride, cr.OverrideName, wantName = false, "", "Reported Alias"
			} else if !edited {
				cr.UserOverride, cr.OverrideName, cr.Origin, cr.OrderPinned, wantName = false, "", "", false, "Canonical Person"
			}
			require.NoError(t, db.Create(&cr).Error)
			cast := []models.Actress{ident}
			if edited {
				g4NoErr(t, db.Create(&hid).Error, db.Create(&ext).Error,
					db.Create(&models.MovieCredit{MovieContentID: mv.ContentID, ActressID: hid.ID, CreditedName: "Hidden Person", Suppressed: true, Origin: "user", OrderIndex: 1}).Error,
					db.Create(&models.MovieCredit{MovieContentID: mv.ContentID, ActressID: ext.ID, CreditedName: "New Face", OrderIndex: 2}).Error)
				cast = append(cast, ext)
			}
			require.NoError(t, db.Model(&mv).Association("Actresses").Replace(cast))
			snap := g4Ok(db.Repositories().MovieRepo.FindByID(t.Context(), mv.ID))
			exNFO := fmt.Sprintf(`<movie><title>Existing</title><id>CAST-001</id><actor><name>Canonical Person</name><thumb>%s/stale.jpg</thumb></actor><actor><name>Hidden Person</name></actor><actor><name>New Face</name><thumb>%s/new.jpg</thumb></actor></movie>`, srv.URL, srv.URL)
			if !edited {
				exNFO = strings.ReplaceAll(exNFO, `<actor><name>Hidden Person</name></actor>`, "")
			}
			pfs := wfMemFS(t, map[string]string{"/in/CAST-001.mp4": "v", "/in/CAST-001.nfo": exNFO})
			app := config.DefaultConfig(nil, nil)
			app.Metadata.NFO.Feature.UseCreditedName, app.Metadata.NFO.Format.FirstNameOrder, app.Metadata.NFO.Format.FilenameTemplate, app.Metadata.NFO.Feature.IncludeActressImages = useCred, true, "<ID>.nfo", true
			app.Output.Download.DownloadActress, app.Output.Download.DownloadPoster, app.Output.Download.DownloadCover = true, false, false
			app.Output.MediaFormat.ActressFolder, app.Output.MediaFormat.ActressFormat = ".actors", "<ACTRESS>.jpg"
			nc, eng := nfo.NFONameConfigFromAppConfig(app), template.NewEngine()
			log := NewDBRevertLog(database.NewBatchFileOperationRepository(db), NewRevertLogConfig(true, nil), "cc", pfs, eng, nil)
			orch := newApplyOrchestrator(pfs, nil, downloader.NewDownloader(srv.Client(), pfs, downloader.ConfigFromAppConfig(app, nc), eng), nfo.NewGenerator(pfs, nfo.ConfigFromAppConfig(app, nc)), ApplyConfig{DisplayTitle: "<ID> <ACTORS>", NFONameCfg: nc}, eng, log, nil, nil)
			r := g4Ok(orch.Execute(t.Context(), ApplyCmd{Movie: snap, PersistedMovie: true, PublicationFence: db.Repositories().MovieRepo.(database.ApplyPublicationFencer), Match: models.FileMatchInfo{Path: "/in/CAST-001.mp4", Name: "CAST-001.mp4", Extension: ".mp4", MovieID: mv.ID}, DestPath: "/in", Organize: OrganizeOptions{Skip: true}, Merge: MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}, GenerateNFO: true, Download: true, OverwriteExistingMedia: overwrite, OperationMode: operationmode.OperationModeInPlace}))
			srv.Close()
			body := wfRead(t, pfs, r.NFOPath)
			var rendered nfo.Movie
			require.NoError(t, xml.Unmarshal([]byte(body), &rendered))
			require.True(t, len(rendered.Actors) == 2 && rendered.Actors[0].Name == wantName && rendered.Actors[1].Name == "New Face" && !strings.Contains(body, "Hidden Person") && wfRead(t, pfs, filepath.Join("/in/.actors", wantName+".jpg")) == "img")
			require.Equal(t, !overwrite, g4Ok(afero.Exists(pfs, "/in/.actors/New Face.jpg")))
			wantReqs := map[bool][]string{false: {"/fresh.jpg", "/new.jpg"}, true: {"/fresh.jpg"}}[overwrite]
			require.ElementsMatch(t, wantReqs, reqs)
			require.Len(t, g4Ok(db.Repositories().MovieRepo.FindByID(t.Context(), mv.ID)).Credits, map[bool]int{false: 1, true: 3}[edited])
		}
	}
}

func g4NFOSnapshotReadProbe(t *testing.T, expected string) (afero.Fs, afero.Fs, string, *[]string) {
	t.Helper()
	correct, foreign := filepath.Join(string(filepath.Separator), "correct.nfo"), filepath.Join(string(filepath.Separator), "foreign.nfo")
	base := wfMemFS(t, map[string]string{correct: "intended snapshot", foreign: "wrong volume"})
	var reads []string
	return base, &hookFS{Fs: base, onOpen: func(p string) (afero.File, error) {
		reads = append(reads, p)
		if p == expected {
			return base.Open(correct)
		}
		return base.Open(foreign)
	}}, foreign, &reads
}

func checkNFONativeSnapshotPath(t *testing.T, input, expected string) {
	t.Helper()
	base, fs, foreign, reads := g4NFOSnapshotReadProbe(t, expected)
	got := readNFOSnapshot(logging.GlobalLogger(), fs, input)
	require.True(t, assert.Equal(t, []string{expected}, *reads) && got.FoundPath == expected && got.Content == "intended snapshot" && wfRead(t, base, foreign) == "wrong volume")
}

func TestNFONativeSnapshotPathCompatibility(t *testing.T) {
	for _, p := range []string{filepath.Join(t.TempDir(), "movie.nfo"), filepath.Join("relative", "movie.nfo"), filepath.Join(string(filepath.Separator), "virtual", "movie.nfo")} {
		expected := g4Ok(fsutil.CanonicalizePath(p))
		if filepath.IsAbs(p) {
			expected = filepath.Clean(p)
		}
		checkNFONativeSnapshotPath(t, p, expected)
	}
}

func checkNFONativeCapturePersistence(t *testing.T, source, path string) {
	t.Helper()
	_, fs, _, _ := g4NFOSnapshotReadProbe(t, filepath.Clean(path))
	rec := &models.BatchFileOperation{ID: 55, OriginalPath: source, RevertStatus: models.RevertStatusApplied}
	var findCalls, updateCalls int
	repo := &hookJournalRepo{
		onFindByID: func(_ context.Context, id uint) (*models.BatchFileOperation, error) {
			findCalls++
			require.Equal(t, uint(55), id)
			return rec, nil
		},
		onUpdateNonJournalFields: func(_ context.Context, g *models.BatchFileOperation) error {
			updateCalls++
			require.Equal(t, filepath.Clean(path), g.NFOPath)
			require.Equal(t, "intended snapshot", g.NFOSnapshot)
			require.Equal(t, source, g.OriginalPath)
			return nil
		},
	}
	log := NewDBRevertLog(repo, nil, "native-snapshot", fs, nil, nil)
	log.(*dbRevertLog).resolveNFOPath = func(string, *models.Movie, nfo.NFONameConfig, string, template.EngineInterface) (string, []string) {
		return path, nil
	}
	log.CaptureSnapshot(t.Context(), "55", ApplyCmd{Movie: &models.Movie{ID: "MOVIE"}, Match: models.FileMatchInfo{Path: source}})
	require.True(t, findCalls == 1 && updateCalls == 1 && rec.NFOPath == filepath.Clean(path) && rec.NFOSnapshot == "intended snapshot")
}

func TestNFONativeSnapshotCapturePersistsPath(t *testing.T) {
	root := t.TempDir()
	checkNFONativeCapturePersistence(t, filepath.Join(root, "movie.mp4"), filepath.Join(root, "movie.nfo"))
}

func TestCaptureSnapshotFallsBackAfterPreferredNFOReadFailure(t *testing.T) {
	ctx := context.Background()
	db, _ := pr260ArtifactDB(t)
	realRepo, jWrites := database.NewBatchFileOperationRepository(db), 0
	repo := &hookJournalRepo{BatchFileOperationRepositoryInterface: realRepo, onUpdateJournalInTx: func(c context.Context, id uint, fn database.JournalUpdateFn) error {
		jWrites++
		return realRepo.UpdateJournalInTx(c, id, fn)
	}}
	dir := filepath.Join(t.TempDir(), "source")
	pref, leg := filepath.Join(dir, "Preferred.nfo"), filepath.Join(dir, "SNAP-001.nfo")
	prefBody, legBody := "<movie><title>Preferred</title></movie>", "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\r\n<movie>\r\n  <title>Legacy &amp; original</title>\r\n</movie>\r\n"
	base, reads := wfMemFS(t, map[string]string{pref: prefBody, leg: legBody}), []string(nil)
	fs := &hookFS{Fs: base, onOpen: func(n string) (afero.File, error) {
		reads = append(reads, n)
		if filepath.Clean(n) == pref {
			return nil, &os.PathError{Op: "open", Path: n, Err: os.ErrPermission}
		}
		return base.Open(n)
	}}
	log := NewDBRevertLog(repo, &RevertLogConfig{AllowRevert: true, NFOCfg: &nfo.Config{FilenameTemplate: "<TITLE>.nfo"}}, "snap-fb", fs, template.NewEngine(), nil)
	cmd := ApplyCmd{Movie: &models.Movie{ID: "SNAP-001", Title: "Preferred"}, Match: models.FileMatchInfo{Path: filepath.Join(dir, "SNAP-001.mp4"), MovieID: "SNAP-001"}, Organize: OrganizeOptions{Skip: true}, DestPath: dir}
	opID := g4Ok(log.Begin(ctx, cmd))
	before := g4OpRow(t, repo, opID)
	log.CaptureSnapshot(ctx, opID, cmd)
	after := g4OpRow(t, repo, opID)
	require.True(t, assert.Equal(t, []string{pref, leg}, reads) && after.NFOSnapshot == legBody && after.NFOPath == leg && after.GeneratedFiles == before.GeneratedFiles && jWrites == 0 && after.RevertStatus == before.RevertStatus && wfRead(t, base, pref) == prefBody && wfRead(t, base, leg) == legBody)
}
