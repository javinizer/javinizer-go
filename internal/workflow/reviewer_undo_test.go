package workflow

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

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

type postPublishFence struct {
	movie *models.Movie
	after func()
	err   error
}

func (f postPublishFence) WithApplyPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(f.movie)
}
func (f postPublishFence) WithApplyArtifactPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	if err := fn(f.movie); err != nil {
		return err
	}
	if f.after != nil {
		f.after()
	}
	return f.err
}

var _ database.ApplyArtifactPublicationFencer = postPublishFence{}

type completionFaultLog struct {
	RevertLog
	complete func() error
}

func (l *completionFaultLog) Complete(context.Context, OperationID, *ApplyResult) error {
	if l.complete != nil {
		return l.complete()
	}
	return nil
}
func (l *completionFaultLog) RecordMoveIntent(context.Context, OperationID, string, string) error {
	return nil
}
func (l *completionFaultLog) RecordDeleteIntent(context.Context, OperationID, []models.DeleteEntry) error {
	return nil
}
func (l *completionFaultLog) FinalizeDeleteIntentCopyDigest(context.Context, OperationID, string, string) error {
	return nil
}
func (l *completionFaultLog) ReconcileMoveIntents(context.Context, OperationID, []models.FileMove) error {
	return nil
}
func (l *completionFaultLog) ReconcileDeleteIntents(context.Context, OperationID, []string) error {
	return nil
}

type publicationBranchFS struct {
	afero.Fs
	statPath, mkdirPath, removePath, lstatPath, enableLstatAfterRename, plantOnMissingPath string
	activateStatFaultPath, activateStatFaultTarget                                         string
}

func (f *publicationBranchFS) Stat(name string) (os.FileInfo, error) {
	if f.activateStatFaultPath != "" && filepath.Clean(name) == filepath.Clean(f.activateStatFaultPath) {
		f.activateStatFaultPath, f.statPath = "", f.activateStatFaultTarget
		_ = f.Fs.Remove(name)
		return nil, os.ErrNotExist
	}
	if f.plantOnMissingPath != "" && filepath.Clean(name) == filepath.Clean(f.plantOnMissingPath) {
		f.plantOnMissingPath = ""
		if err := afero.WriteFile(f.Fs, name, []byte("late foreign"), 0o644); err != nil {
			return nil, err
		}
		return nil, os.ErrNotExist
	}
	if filepath.Clean(name) == filepath.Clean(f.statPath) {
		return nil, errors.New("publication stat fault")
	}
	return f.Fs.Stat(name)
}
func (f *publicationBranchFS) MkdirAll(n string, m os.FileMode) error {
	if filepath.Clean(n) == filepath.Clean(f.mkdirPath) {
		return errors.New("publication mkdir fault")
	}
	return f.Fs.MkdirAll(n, m)
}
func (f *publicationBranchFS) Remove(n string) error {
	if filepath.Clean(n) == filepath.Clean(f.removePath) {
		return errors.New("publication remove fault")
	}
	return f.Fs.Remove(n)
}
func (f *publicationBranchFS) Rename(o, n string) error {
	if err := f.Fs.Rename(o, n); err != nil {
		return err
	}
	if filepath.Clean(n) == filepath.Clean(f.enableLstatAfterRename) {
		f.lstatPath = n
	}
	return nil
}
func (f *publicationBranchFS) LstatIfPossible(n string) (os.FileInfo, bool, error) {
	if filepath.Clean(n) == filepath.Clean(f.lstatPath) {
		if _, err := f.Fs.Stat(n); err == nil {
			return nil, false, errors.New("publication lstat fault")
		}
	}
	if ls, ok := f.Fs.(afero.Lstater); ok {
		return ls.LstatIfPossible(n)
	}
	info, err := f.Fs.Stat(n)
	return info, false, err
}

type durableAdmissionFixture struct {
	db                  *database.DB
	repo, publisherRepo *database.BatchFileOperationRepository
	fs                  afero.Fs
	log                 RevertLog
	row                 *models.BatchFileOperation
	id                  OperationID
	primary, artifact   string
	replaced, backup    string
}

func newDurableAdmissionFixture(t *testing.T, replacement bool) *durableAdmissionFixture {
	t.Helper()
	db, dsn := pr260ArtifactDB(t)
	pubDB := g4OpenSQLite(t, dsn)
	t.Cleanup(func() { _ = pubDB.Close() })
	root, fs := t.TempDir(), afero.NewOsFs()
	f := &durableAdmissionFixture{db: db, repo: database.NewBatchFileOperationRepository(db), publisherRepo: database.NewBatchFileOperationRepository(pubDB), fs: fs, primary: filepath.Join(root, "resident.mp4"), artifact: filepath.Join(root, "installed.srt")}
	g4WriteAll(t, fs, map[string]string{f.primary: "resident primary", f.artifact: "installed subtitle"})
	info := g4Stat(t, fs, f.artifact)
	dev, ino, strong := fsutil.BoundObjectIdentity(fs, f.artifact, info)
	require.True(t, strong)
	ledger := models.GeneratedFilesJSON{PrimaryResident: true, PlannedDeletes: []models.DeleteEntry{{Path: f.artifact, RecoveryPublication: true, IdentityPinned: true, IdentityStrong: true, IdentityDev: dev, IdentityIno: ino, IdentitySize: info.Size(), IdentityModUnix: info.ModTime().Unix()}}}
	if replacement {
		f.replaced, f.backup = filepath.Join(root, "poster.jpg"), filepath.Join(root, "poster.prior")
		g4WriteAll(t, fs, map[string]string{f.replaced: "installed poster", f.backup: "prior poster"})
		inst, bak := g4Stat(t, fs, f.replaced), g4Stat(t, fs, f.backup)
		ledger.Replacements = []models.ReplacementEntry{{Destination: f.replaced, Backup: f.backup, DestSeq: 1, Installed: true, InstalledSize: inst.Size(), InstalledModUnix: inst.ModTime().Unix(), InstalledSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("installed poster"))), BackupSize: bak.Size(), BackupModUnix: bak.ModTime().Unix(), BackupSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("prior poster")))}}
	}
	f.row = &models.BatchFileOperation{BatchJobID: "durable-admission", MovieID: "ADMISSION-001", OriginalPath: f.primary, OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(ledger)}
	require.NoError(t, f.repo.Create(t.Context(), f.row))
	f.id = strconv.FormatUint(uint64(f.row.ID), 10)
	f.log = NewDBRevertLog(f.publisherRepo, NewRevertLogConfig(true, nil), f.row.BatchJobID, fs, nil, nil)
	return f
}

func (f *durableAdmissionFixture) completion(pending, finalized bool) *ApplyResult {
	return &ApplyResult{PublicationPending: pending, PublicationFinalized: finalized, Movie: &models.Movie{ID: f.row.MovieID}, OrganizeResult: &organizer.OrganizeResult{PrimaryResident: true, OriginalPath: f.primary, NewPath: f.primary}}
}
func (f *durableAdmissionFixture) assertUntouched(t *testing.T) {
	t.Helper()
	require.True(t, wfRead(t, f.fs, f.primary) == "resident primary" && wfRead(t, f.fs, f.artifact) == "installed subtitle")
	if f.backup != "" {
		require.True(t, wfRead(t, f.fs, f.backup) == "prior poster" && wfRead(t, f.fs, f.replaced) == "installed poster")
	}
}
func (f *durableAdmissionFixture) assertRetried(t *testing.T, repo database.BatchFileOperationRepositoryInterface) {
	t.Helper()
	r := g4Revert(t, f.fs, repo, f.row.BatchJobID)
	require.True(t, r.Succeeded == 1 && r.Failed == 0 && wfRead(t, f.fs, f.primary) == "resident primary")
	wfNoExist(t, f.fs, f.artifact)
	if f.backup != "" {
		require.True(t, wfRead(t, f.fs, f.replaced) == "prior poster" && len(p3Ledger(t, f.publisherRepo, f.id).Replacements) == 0)
		wfNoExist(t, f.fs, f.backup)
	}
}

type durableAdmissionBarrierRepo struct {
	database.BatchFileOperationRepositoryInterface
	readReady                 chan *models.BatchFileOperation
	beforeTx, afterTx, resume chan struct{}
	once                      sync.Once
}

func (r *durableAdmissionBarrierRepo) FindByID(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
	row, err := r.BatchFileOperationRepositoryInterface.FindByID(ctx, id)
	if err == nil && r.readReady != nil {
		r.once.Do(func() { r.readReady <- row; <-r.resume })
	}
	return row, err
}
func (r *durableAdmissionBarrierRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	if r.beforeTx != nil {
		r.once.Do(func() { close(r.beforeTx); <-r.resume })
	}
	err := r.BatchFileOperationRepositoryInterface.UpdateJournalInTx(ctx, id, fn)
	if err == nil && r.afterTx != nil {
		r.once.Do(func() { close(r.afterTx); <-r.resume })
	}
	return err
}

type durableAdmissionUndoResult struct {
	result *history.RevertBatchResult
	err    error
}

func runDurableAdmissionUndo(ctx context.Context, fs afero.Fs, repo database.BatchFileOperationRepositoryInterface, job string) <-chan durableAdmissionUndoResult {
	done := make(chan durableAdmissionUndoResult, 1)
	go func() {
		r, err := history.NewReverter(fs, repo).RevertBatch(ctx, job)
		done <- durableAdmissionUndoResult{result: r, err: err}
	}()
	return done
}

func g4OpenSQLite(t *testing.T, dsn string) *database.DB {
	t.Helper()
	db := g4Ok(database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"}))
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}

func g4InPlaceOrch(t *testing.T, fs afero.Fs, log RevertLog, mode operationmode.OperationMode, withNFO bool) *applyOrchImpl {
	t.Helper()
	eng, mt := template.NewEngine(), g4Ok(matcher.NewMatcher(&matcher.Config{}))
	org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: mode}, eng, mt)
	var gen nfo.GeneratorInterface
	var cfg ApplyConfig
	if withNFO {
		gen, cfg = nfo.NewGenerator(fs, &nfo.Config{FilenameTemplate: "movie.nfo", TemplateEngine: eng}), ApplyConfig{NFONameCfg: nfo.NFONameConfig{FilenameTemplate: "movie.nfo"}}
	}
	return newApplyOrchestrator(fs, org, nil, gen, cfg, eng, log, nil, nil)
}

func TestIndependentCopyIntentBoundary(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, relocate := range []bool{false, true} {
			for _, secondary := range []bool{false, true} {
				fs, root := afero.NewOsFs(), t.TempDir()
				library := filepath.Join(root, "library")
				dir := filepath.Join(library, map[bool]string{false: "ABC-123", true: "incoming"}[relocate])
				src, tgt := filepath.Join(dir, "abc-123-source.mp4"), filepath.Join(dir, "ABC-123.mp4")
				wfWrite(t, fs, src, "primary")
				require.NoError(t, os.Link(src, tgt))
				sources := []string{src, tgt}
				if secondary {
					for _, suf := range []string{"-cd2.mp4", ".en.srt"} {
						p := filepath.Join(dir, "abc-123-source"+suf)
						wfWrite(t, fs, p, suf)
						sources = append(sources, p)
					}
				}
				before := map[string]os.FileInfo{}
				for _, p := range sources {
					before[p] = g4Stat(t, fs, p)
				}
				db := g4OpenSQLite(t, filepath.Join(root, "ledger.sqlite"))
				repo, mv := database.NewBatchFileOperationRepository(db), models.Movie{ID: "ABC-123", ContentID: "boundary"}
				g4Ok(g4InPlaceOrch(t, fs, NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "boundary", fs, nil, nil), mode, false).Execute(context.Background(), ApplyCmd{Movie: &mv, Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: mv.ID}, DestPath: library, OperationMode: mode, PublicationFence: postPublishFence{movie: &mv}}))
				undo := g4Revert(t, fs, repo, "boundary")
				require.NoError(t, db.Close())
				require.True(t, undo.Succeeded == 1 && undo.Failed == 0)
				for _, p := range sources {
					require.True(t, os.SameFile(before[p], g4Stat(t, fs, p)))
				}
			}
		}
	}
}

func TestIndependentResidentDirectoryCheckpointCrash(t *testing.T) {
	for at := 1; at <= 3; at++ {
		for _, after := range []bool{false, true} {
			fs, root := afero.NewOsFs(), t.TempDir()
			library, dir := filepath.Join(root, "library"), filepath.Join(root, "library", "incoming")
			src, tgt := filepath.Join(dir, "abc-123-source.mp4"), filepath.Join(dir, "ABC-123.mp4")
			wfWrite(t, fs, src, "resident")
			require.NoError(t, os.Link(src, tgt))
			pri, di, dsn := g4Stat(t, fs, src), g4Stat(t, fs, dir), filepath.Join(root, "db.sqlite")
			db := g4OpenSQLite(t, dsn)
			baseLog := NewDBRevertLog(database.NewBatchFileOperationRepository(db), NewRevertLogConfig(true, nil), "ind-crash", fs, nil, nil)
			n, tripped := 0, false
			log := &g4HookLog{RevertLog: baseLog, onComplete: func(ctx context.Context, id OperationID, r *ApplyResult) error {
				isDir := r != nil && r.OrganizeResult != nil && r.OrganizeResult.DirectoryMove != nil
				if isDir {
					n++
				}
				if isDir && n == at && !after {
					tripped = true
					panic("before")
				}
				err := baseLog.Complete(ctx, id, r)
				if isDir && n == at && after && err == nil {
					tripped = true
					panic("after")
				}
				return err
			}}
			mv := models.Movie{ID: "ABC-123", ContentID: "ind-crash"}
			func() {
				defer func() { _ = recover() }()
				_, _ = g4InPlaceOrch(t, fs, log, operationmode.OperationModeInPlace, false).Execute(context.Background(), ApplyCmd{Movie: &mv, Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: mv.ID}, DestPath: library, Organize: OrganizeOptions{MoveFiles: true}, OperationMode: operationmode.OperationModeInPlace, PublicationFence: postPublishFence{movie: &mv}})
			}()
			require.True(t, tripped)
			require.NoError(t, db.Close())
			db = g4OpenSQLite(t, dsn)
			res := g4Revert(t, fs, database.NewBatchFileOperationRepository(db), "ind-crash")
			require.NoError(t, db.Close())
			require.True(t, res.Failed == 0 && ((at == 1 && !after) || res.Succeeded == 1) && os.SameFile(di, g4Stat(t, fs, dir)) && os.SameFile(pri, g4Stat(t, fs, src)) && os.SameFile(pri, g4Stat(t, fs, tgt)))
		}
	}
}

func g4RunResidentDirectoryUndo(t *testing.T, nativeCase, withNFO bool) {
	modes, relocates, faileds := []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder}, []bool{false, true}, []bool{false, true}
	mutations := []string{"none", "delete-source", "delete-target", "delete-both", "replace-source", "replace-target", "replace-directory", "occupy-original-directory"}
	if withNFO {
		modes, relocates, faileds, mutations = modes[:1], []bool{true}, []bool{false}, []string{"none"}
	}
	for _, mode := range modes {
		for _, relocate := range relocates {
			for _, failedTerm := range faileds {
				for _, mut := range mutations {
					t.Run(fmt.Sprintf("%s/r=%v/f=%v/%s", mode, relocate, failedTerm, mut), func(t *testing.T) {
						physMove := mode == operationmode.OperationModeInPlace && relocate
						if (nativeCase && mut != "none" && mut != "replace-directory" && mut != "occupy-original-directory") || (!physMove && (mut == "replace-directory" || mut == "occupy-original-directory")) {
							t.Skip("out of matrix")
						}
						fs, root := afero.NewOsFs(), t.TempDir()
						library := filepath.Join(root, "library")
						dir := filepath.Join(library, map[bool]string{false: "ABC-123", true: "incoming"}[relocate])
						const oldNFO = "<movie><title>before</title></movie>"
						if withNFO {
							wfWrite(t, fs, filepath.Join(dir, "movie.nfo"), oldNFO)
						}
						srcBase := map[bool]string{false: "abc-123-source", true: "abc-123"}[nativeCase]
						src, tgt := filepath.Join(dir, srcBase+".mp4"), filepath.Join(dir, "ABC-123.mp4")
						wfWrite(t, fs, src, "resident video")
						idOf := func(p string) os.FileInfo { return g4Ok(statResidentTestIdentity(t, fs, p)) }
						same := func(a os.FileInfo, p string) bool { return sameResidentTestIdentity(a, idOf(p)) }
						if nativeCase {
							if b, e := statResidentTestIdentity(t, fs, tgt); e != nil || !sameResidentTestIdentity(idOf(src), b) {
								t.Skip("case-sensitive")
							}
						} else {
							require.NoError(t, os.Link(src, tgt))
						}
						priBefore, dirBefore := idOf(src), idOf(dir)
						comps, compBefore := map[string]string{srcBase + "-cd2.mp4": "part two", srcBase + ".en.srt": "subtitle"}, map[string]os.FileInfo{}
						for n, b := range comps {
							wfWrite(t, fs, filepath.Join(dir, n), b)
							compBefore[n] = idOf(filepath.Join(dir, n))
						}
						dsn := filepath.Join(root, "ledger.sqlite")
						db := g4OpenSQLite(t, dsn)
						repo, mv := database.NewBatchFileOperationRepository(db), models.Movie{ID: "ABC-123", ContentID: "ind-inplace"}
						res := g4Ok(g4InPlaceOrch(t, fs, NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "ind-inplace", fs, nil, nil), mode, withNFO).Execute(context.Background(), ApplyCmd{Movie: &mv, Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: mv.ID}, DestPath: library, Organize: OrganizeOptions{MoveFiles: true}, OperationMode: mode, PublicationFence: postPublishFence{movie: &mv}, GenerateNFO: withNFO, OverwriteExistingMedia: withNFO}))
						pubDir := map[bool]string{false: dir, true: filepath.Join(library, "ABC-123")}[physMove]
						require.True(t, res.OrganizeResult.InPlaceRenamed == physMove && same(dirBefore, pubDir) && same(priBefore, filepath.Join(pubDir, srcBase+".mp4")) && same(priBefore, filepath.Join(pubDir, "ABC-123.mp4")))
						require.FileExists(t, filepath.Join(pubDir, "ABC-123-cd2.mp4"))
						require.FileExists(t, filepath.Join(pubDir, "ABC-123.eng.srt"))
						if failedTerm {
							seedFailedHistoryStatus(t, repo, res.OperationID)
						}
						deleted, foreign := map[string]bool{}, map[string]os.FileInfo{}
						for _, n := range []string{srcBase + ".mp4", "ABC-123.mp4"} {
							w, p := map[bool]string{false: "source", true: "target"}[n == "ABC-123.mp4"], filepath.Join(pubDir, n)
							if mut == "delete-"+w || mut == "delete-both" {
								require.NoError(t, fs.Remove(p))
								deleted[n] = true
							} else if mut == "replace-"+w {
								require.NoError(t, fs.Remove(p))
								wfWrite(t, fs, p, "foreign "+w)
								foreign[n] = idOf(p)
							}
						}
						savedDir := pubDir + ".saved"
						if mut == "replace-directory" {
							require.NoError(t, fs.Rename(pubDir, savedDir))
							wfWrite(t, fs, filepath.Join(pubDir, "foreign.txt"), "foreign directory")
						} else if mut == "occupy-original-directory" {
							wfWrite(t, fs, filepath.Join(dir, "foreign.txt"), "old directory occupant")
						}
						require.NoError(t, db.Close())
						db = g4OpenSQLite(t, dsn)
						defer func() { _ = db.Close() }()
						repo = database.NewBatchFileOperationRepository(db)
						undo := g4Revert(t, fs, repo, "ind-inplace")
						if mut == "replace-directory" || mut == "occupy-original-directory" {
							cDir, sDir, txt := dir, pubDir, "old directory occupant"
							if mut == "replace-directory" {
								cDir, sDir, txt = pubDir, savedDir, "foreign directory"
							}
							require.True(t, undo.Succeeded == 0 && undo.Failed+undo.Skipped > 0 && wfRead(t, fs, filepath.Join(cDir, "foreign.txt")) == txt && same(dirBefore, sDir))
							return
						}
						require.True(t, undo.Succeeded == 1 && undo.Failed == 0 && same(dirBefore, dir))
						for _, n := range []string{srcBase + ".mp4", "ABC-123.mp4"} {
							now, e := statResidentTestIdentity(t, fs, filepath.Join(dir, n))
							want := priBefore
							if f, ok := foreign[n]; ok {
								want = f
							}
							require.True(t, (deleted[n] && os.IsNotExist(e)) || (!deleted[n] && e == nil && sameResidentTestIdentity(want, now)))
						}
						for n, b := range comps {
							p := filepath.Join(dir, n)
							require.True(t, wfRead(t, fs, p) == b && same(compBefore[n], p))
						}
						if withNFO {
							require.Equal(t, oldNFO, wfRead(t, fs, filepath.Join(dir, "movie.nfo")))
							if physMove {
								wfNoExist(t, fs, pubDir)
							}
						}
						_, err := history.NewReverter(fs, repo).RevertBatch(context.Background(), "ind-inplace")
						require.ErrorIs(t, err, history.ErrBatchAlreadyReverted)
					})
				}
			}
		}
	}
}

func TestIndependentResidentDirectoryNFO(t *testing.T) { g4RunResidentDirectoryUndo(t, false, true) }
func TestIndependentInPlaceResidentDirectoryUndo(t *testing.T) {
	g4RunResidentDirectoryUndo(t, false, false)
}
func TestIndependentNativeWindowsCaseAliasDirectoryUndo(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("native Windows required")
	}
	g4RunResidentDirectoryUndo(t, true, false)
}

func TestPrimaryUndoCompositionPreservesPublicationProofs(t *testing.T) {
	mode := uint32(0o400)
	proof := models.DeleteEntry{Path: "/out/s.srt", RecoveryPublication: true, IdentityStrong: true, IdentityMode: &mode, IdentityDev: 7, IdentityIno: 11, IdentitySize: 23, IdentityModUnix: 1700000000}
	undo := &models.PrimaryUndo{Token: "primary-attempt", State: "published", Source: "/out/v.mkv", Destination: "/in/v.mkv"}
	for _, res := range []bool{false, true} {
		for _, payload := range []string{"", `{"delete":["/out/new.nfo"]}`} {
			prior := models.GeneratedFilesJSON{PrimaryUndo: undo, PrimaryResident: res, MoveBack: []models.FileMove{{NewPath: proof.Path, OriginalPath: "/in/s.srt", Proof: &proof}}, PlannedDeletes: []models.DeleteEntry{{Path: "/out/u.jpg", RecoveryUnproven: true}}}
			m := g4Ok(models.ParseGeneratedFiles(mergeReplacementLedgerIntents(models.MarshalLedgerJSON(prior), payload, false)))
			require.True(t, assert.Equal(t, undo, m.PrimaryUndo) && m.PrimaryResident == res && assert.Equal(t, prior.MoveBack, m.MoveBack) && assert.Equal(t, prior.PlannedDeletes, m.PlannedDeletes))
		}
	}
	rec := &models.PublicationRecovery{Managed: []string{proof.Path}, Moves: []models.FileMove{{NewPath: proof.Path, OriginalPath: "/in/s.srt", Proof: &proof}}}
	next, persist, _, err := completionLedgerMergeOpt(models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryUndo: undo}), "", "", false, rec)
	require.True(t, err == nil && persist && assert.Equal(t, undo, next.PrimaryUndo) && assert.Equal(t, rec.Moves, next.MoveBack))
}

func TestPrimaryUndoDirectoryCompositionPreservesEveryClaim(t *testing.T) {
	mode := uint32(0o400)
	proof := models.DeleteEntry{Path: "/c/p.srt", RecoveryPublication: true, IdentityStrong: true, IdentityMode: &mode, IdentityDev: 7, IdentityIno: 11}
	undo := &models.PrimaryUndo{Token: "syn", State: "published", Source: "/c/v.mkv", Destination: "/o/v.mkv"}
	dir := &models.DirectoryMove{Original: "/o", Locations: []string{"/c", "/s"}, Device: 3, Inode: 9}
	for _, pri := range []*models.PrimaryUndo{nil, undo} {
		for _, res := range []bool{false, true} {
			for _, payload := range []string{"", `{"delete":["/c/n.nfo"]}`, `{"directory_move":{"original":"/o","locations":["/c","/n"],"device":3,"inode":9}}`} {
				prior := models.GeneratedFilesJSON{PrimaryUndo: pri, PrimaryResident: res, DirectoryMove: dir, MoveBack: []models.FileMove{{OriginalPath: "/o/p.srt", NewPath: proof.Path, Proof: &proof}}, PlannedDeletes: []models.DeleteEntry{{Path: "/c/u.jpg", RecoveryUnproven: true}}}
				m := g4Ok(models.ParseGeneratedFiles(mergeReplacementLedgerIntents(models.MarshalLedgerJSON(prior), payload, false)))
				require.True(t, assert.Equal(t, pri, m.PrimaryUndo) && m.PrimaryResident == res && assert.Subset(t, m.DirectoryMove.Locations, dir.Locations) && assert.Equal(t, prior.MoveBack, m.MoveBack))
			}
		}
	}
	rec := &models.PublicationRecovery{Managed: []string{proof.Path}, Moves: []models.FileMove{{NewPath: proof.Path, OriginalPath: "/o/p.srt", Proof: &proof}}}
	next, persist, _, err := completionLedgerMergeOpt(models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryUndo: undo, PrimaryResident: true, DirectoryMove: dir}), "", "", false, rec)
	require.True(t, err == nil && persist && next.PrimaryResident && assert.Equal(t, dir, next.DirectoryMove) && assert.Equal(t, rec.Moves, next.MoveBack))
}

func TestPrimaryUndoJournalSurvivesCompletionMerge(t *testing.T) {
	proof := &models.PrimaryUndo{Token: "t", State: "published", Source: "/l/m.mkv", Destination: "/i/m.mkv"}
	for _, payload := range []string{"", `{"delete":["/l/n.nfo"]}`} {
		require.Equal(t, proof, g4Ok(models.ParseGeneratedFiles(mergeReplacementLedgerIntents(models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryUndo: proof}), payload, false))).PrimaryUndo)
	}
}

func TestDurableUndoAdmissionPublicationCommitsAfterStaleRead(t *testing.T) {
	for _, repl := range []bool{false, true} {
		f := newDurableAdmissionFixture(t, repl)
		untouched := &publicationNoMutationFS{Fs: f.fs}
		repo := &durableAdmissionBarrierRepo{BatchFileOperationRepositoryInterface: f.repo, readReady: make(chan *models.BatchFileOperation, 1), resume: make(chan struct{})}
		done := runDurableAdmissionUndo(t.Context(), untouched, repo, f.row.BatchJobID)
		stale := <-repo.readReady
		require.True(t, !g4LedgerOf(t, stale).PublicationPending && !g4LedgerOf(t, stale).UndoStarted)
		require.NoError(t, f.log.Complete(t.Context(), f.id, f.completion(true, false)))
		held := p3Ledger(t, f.publisherRepo, f.id)
		require.True(t, held.PublicationPending && !held.UndoStarted)
		close(repo.resume)
		out := <-done
		require.True(t, out.err == nil && out.result.Failed == 1 && untouched.writes == 0 && assert.Contains(t, out.result.Outcomes[0].Error, "publication reconciliation is pending"))
		f.assertUntouched(t)
		require.NoError(t, f.log.Complete(t.Context(), f.id, f.completion(false, true)))
		f.assertRetried(t, f.repo)
	}
}

func TestDurableUndoAdmissionRejectsCheckpointWhileStatusApplied(t *testing.T) {
	for _, repl := range []bool{false, true} {
		f := newDurableAdmissionFixture(t, repl)
		refusing := &publicationNoMutationFS{Fs: f.fs}
		repo := &durableAdmissionBarrierRepo{BatchFileOperationRepositoryInterface: f.repo, afterTx: make(chan struct{}), resume: make(chan struct{})}
		done := runDurableAdmissionUndo(t.Context(), refusing, repo, f.row.BatchJobID)
		<-repo.afterTx
		admitted, late := g4OpRow(t, f.publisherRepo, f.id), f.completion(false, false)
		late.DownloadPaths = []string{f.artifact}
		require.True(t, admitted.RevertStatus == models.RevertStatusApplied && p3Ledger(t, f.publisherRepo, f.id).UndoStarted && refusing.writes == 0)
		require.ErrorContains(t, f.log.Complete(t.Context(), f.id, f.completion(true, false)), "admitted to Undo")
		require.ErrorContains(t, f.log.CompleteFailed(t.Context(), f.id, late), "admitted to Undo")
		require.Equal(t, admitted.GeneratedFiles, g4OpRow(t, f.publisherRepo, f.id).GeneratedFiles)
		close(repo.resume)
		out := <-done
		require.True(t, out.err == nil && out.result.Failed == 1 && refusing.writes > 0)
		f.assertUntouched(t)
		f.assertRetried(t, f.publisherRepo)
		term := g4OpRow(t, f.publisherRepo, f.id)
		require.ErrorContains(t, f.log.Complete(t.Context(), f.id, late), "admitted to Undo")
		require.ErrorContains(t, f.log.CompleteFailed(t.Context(), f.id, late), "admitted to Undo")
		require.Equal(t, term.GeneratedFiles, g4OpRow(t, f.publisherRepo, f.id).GeneratedFiles)
	}
}

func TestDurableUndoAdmissionFailurePrecedesFilesystemMutation(t *testing.T) {
	for _, repl := range []bool{false, true} {
		for _, fail := range []string{"callback", "commit"} {
			f := newDurableAdmissionFixture(t, repl)
			var repo database.BatchFileOperationRepositoryInterface = f.repo
			cbErr, attempted, commits, clearHook := errors.New("cb fail"), false, atomic.Int32{}, func() {}
			if fail == "callback" {
				repo = &hookJournalRepo{BatchFileOperationRepositoryInterface: f.repo, onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
					return f.repo.UpdateJournalInTx(ctx, id, func(cur *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
						next, p, err := fn(cur)
						if err != nil {
							return next, p, err
						}
						attempted = p && next.UndoStarted
						return next, p, cbErr
					})
				}}
			} else {
				clearHook = g4SQLiteHooks(t, f.db, nil, func() int { commits.Add(1); return 1 })
			}
			untouched := &publicationNoMutationFS{Fs: f.fs}
			res := g4Revert(t, untouched, repo, f.row.BatchJobID)
			require.True(t, res.Failed == 1 && untouched.writes == 0 && ((fail == "callback" && attempted) || (fail == "commit" && commits.Load() == 1)) && g4OpRow(t, f.publisherRepo, f.id).GeneratedFiles == f.row.GeneratedFiles)
			f.assertUntouched(t)
			clearHook()
			f.assertRetried(t, f.repo)
		}
	}
}

func TestDurableUndoAdmissionPreSweepCannotRestoreAfterCheckpoint(t *testing.T) {
	f := newDurableAdmissionFixture(t, true)
	rec := f.replaced + ".dlbak.0123456789abcdef"
	g4NoErr(t, f.fs.Rename(f.backup, rec), f.fs.Remove(f.replaced))
	f.backup = rec
	g4UpdateLedger(t, f.repo, f.row.ID, func(l *models.GeneratedFilesJSON) { l.Replacements[0].Backup, l.Replacements[0].Installed = rec, false })
	repo := &durableAdmissionBarrierRepo{BatchFileOperationRepositoryInterface: f.repo, beforeTx: make(chan struct{}), resume: make(chan struct{})}
	done := runDurableAdmissionUndo(t.Context(), f.fs, repo, f.row.BatchJobID)
	<-repo.beforeTx
	require.NoError(t, f.log.Complete(t.Context(), f.id, f.completion(true, false)))
	held := p3Ledger(t, f.publisherRepo, f.id)
	close(repo.resume)
	out := <-done
	require.True(t, out.err == nil && out.result.Failed == 1 && wfRead(t, f.fs, f.backup) == "prior poster" && assert.Equal(t, held, p3Ledger(t, f.publisherRepo, f.id)))
	wfNoExist(t, f.fs, f.replaced)
}

func TestArtifactTreeInspectionAndLegacyReplacementFailures(t *testing.T) {
	base, root, _, _, _, _, match := pr260FencedFiles(t, "tree-faults")
	fs := &publicationBranchFS{Fs: base}
	stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(t.Context(), pr260ArtifactFailureCommand(&models.Movie{ContentID: "tree-faults"}, match, filepath.Join(root, "library")))
	require.NoError(t, err)
	defer stage.cleanup()
	fs.statPath = stage.root
	_, err = stage.treeDestinations("", "", "", "")
	require.ErrorContains(t, err, "inspect staged artifact root")
	fs.statPath, stage.original.OverwriteExistingMedia = "", true
	tgt := filepath.Join(stage.finalRoot, "poster.jpg")
	g4WriteAll(t, base, map[string]string{filepath.Join(stage.root, "poster.jpg"): "new", tgt: "old"})
	fs.removePath = tgt
	_, err = stage.installTree("", "", nil, "", "", nil)
	require.ErrorContains(t, err, "replace artifact destination")
}

func TestArtifactTreeConfirmFailureRetainsRecoverableStage(t *testing.T) {
	base, root, _, _, _, _, match := pr260FencedFiles(t, "tree-confirm")
	fs := &publicationBranchFS{Fs: base}
	stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(t.Context(), pr260ArtifactFailureCommand(&models.Movie{ContentID: "tree-confirm"}, match, filepath.Join(root, "library")))
	require.NoError(t, err)
	defer stage.cleanup()
	wfWrite(t, base, filepath.Join(stage.root, "poster.jpg"), "new")
	batch := g4Ok(downloader.NewReplacementBatch(fs, "op", nil))
	stage.publishBatch, stage.publishCtx, fs.enableLstatAfterRename = batch, t.Context(), filepath.Join(stage.finalRoot, "poster.jpg")
	_, err = stage.installTree("", "", nil, "", "", nil)
	require.True(t, assert.ErrorContains(t, err, "inspect staged publication result") && batch.Rollback(t.Context()) == nil)
}

func TestStagedFinalVideoReplacementApplyRevertModes(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode operationmode.OperationMode
		move bool
		link organizer.LinkMode
	}{
		{"move", operationmode.OperationModeOrganize, true, organizer.LinkModeNone},
		{"copy", operationmode.OperationModeOrganize, false, organizer.LinkModeNone},
		{"hardlink", operationmode.OperationModeOrganize, false, organizer.LinkModeHard},
		{"symlink", operationmode.OperationModeOrganize, false, organizer.LinkModeSoft},
		{"in-place", operationmode.OperationModeInPlaceNoRenameFolder, true, organizer.LinkModeNone},
	} {
		db, _ := pr260ArtifactDB(t)
		mv := pr260FencedMovie(t, db, "replace-"+tc.name, "")
		fs, root, src, _, _, _, match := pr260FencedFiles(t, "replace-"+tc.name)
		if tc.link != organizer.LinkModeNone && !pr260LinkSupported(t, tc.link, src) {
			continue
		}
		destRoot := filepath.Join(root, "library")
		if tc.mode == operationmode.OperationModeInPlaceNoRenameFolder {
			destRoot = filepath.Dir(src)
		}
		orch := pr260RealApply(fs, &mv, organizer.MediaFormatConfig{}, nil, false)
		plan := g4Ok(orch.organizer.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: match, Movie: &mv, DestDir: destRoot, ForceUpdate: true, MoveFiles: tc.move, LinkMode: tc.link, OperationMode: tc.mode}))
		wfWrite(t, fs, plan.TargetPath, "prior final video")
		repo := database.NewBatchFileOperationRepository(db)
		orch.revertLog = NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "replace-"+tc.name, fs, nil, nil)
		res := g4Ok(orch.Execute(t.Context(), pr260FencedCommand(&mv, match, destRoot, pr260FencedCounter(t, db), tc.mode, false, tc.move, tc.link, false, false)))
		l := p3Ledger(t, repo, res.OperationID)
		require.True(t, wfRead(t, fs, res.OrganizeResult.NewPath) == "video" && len(l.Replacements) == 1 && l.Replacements[0].Destination == plan.TargetPath && l.Replacements[0].Installed)
		g4Revert(t, fs, repo, "replace-"+tc.name)
		require.True(t, wfRead(t, fs, plan.TargetPath) == "prior final video" && wfRead(t, fs, src) == "video")
	}
}

type g4EscapingDirFile struct {
	afero.File
	sent    bool
	outside os.FileInfo
}
type g4EscapingFileInfo struct{ os.FileInfo }

func (g4EscapingFileInfo) Name() string { return "../outside.nfo" }
func (f *g4EscapingDirFile) Readdir(int) ([]os.FileInfo, error) {
	if f.sent {
		return nil, io.EOF
	}
	f.sent = true
	return []os.FileInfo{g4EscapingFileInfo{f.outside}}, nil
}
func (f *g4EscapingDirFile) Readdirnames(int) ([]string, error) {
	if f.sent {
		return nil, io.EOF
	}
	f.sent = true
	return []string{"../outside.nfo"}, nil
}

func TestUndoAdmissionPolicyAndPublicationGuards(t *testing.T) {
	for _, scrape := range []bool{false, true} {
		env, anc := setupCopyIntentE2E(t, "held-ancestor"), filepath.Join(t.TempDir(), "empty-library")
		require.NoError(t, env.fs.MkdirAll(anc, 0o755))
		for _, held := range []bool{false, true} {
			require.NoError(t, env.repo.Create(t.Context(), &models.BatchFileOperation{BatchJobID: env.jobID, MovieID: env.movie.ID, OriginalPath: env.source, NewPath: filepath.Join(anc, "m", "m.mp4"), OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryResident: true, PublicationPending: held})}))
		}
		rev := history.NewReverter(env.fs, env.repo)
		res := map[bool]func() (*history.RevertBatchResult, error){
			false: func() (*history.RevertBatchResult, error) { return rev.RevertBatch(t.Context(), env.jobID) },
			true: func() (*history.RevertBatchResult, error) {
				return rev.RevertScrape(t.Context(), env.jobID, env.movie.ID)
			},
		}[scrape]
		r := g4Ok(res())
		require.True(t, r.Succeeded == 1 && r.Failed == 1)
		require.DirExists(t, anc)
	}
	prior := models.MarshalLedgerJSON(models.GeneratedFilesJSON{UndoStarted: true})
	for _, fresh := range []string{"", `{}`, `{"delete":["owned"]}`, `{"undo_started":false,"move_back":[{"original_path":"a","new_path":"b"}]}`} {
		for _, promote := range []bool{false, true} {
			require.True(t, g4Ok(models.ParseGeneratedFiles(mergeReplacementLedgerIntents(prior, fresh, promote))).UndoStarted)
		}
	}
	require.False(t, g4Ok(models.ParseGeneratedFiles(`{"delete":["legacy"]}`)).UndoStarted)

	fMal := newDurableAdmissionFixture(t, false)
	fMal.row.GeneratedFiles = "{invalid"
	require.NoError(t, fMal.repo.Update(t.Context(), fMal.row))
	require.True(t, fMal.log.Complete(t.Context(), fMal.id, &ApplyResult{PublicationPending: true, OrganizeResult: &organizer.OrganizeResult{PrimaryResident: true, OriginalPath: fMal.primary}}) != nil && g4OpRow(t, fMal.repo, fMal.id).GeneratedFiles == "{invalid" && wfRead(t, fMal.fs, fMal.artifact) == "installed subtitle")

	env := setupCopyIntentE2E(t, "undo-before-inplace")
	env.dest = t.TempDir()
	dir := filepath.Join(env.dest, "incoming")
	env.movie.ID, env.source, env.subtitle = "ABC-123", filepath.Join(dir, "abc-123-source.mp4"), filepath.Join(dir, "abc-123-source.srt")
	g4WriteAll(t, env.fs, map[string]string{env.source: "video", env.subtitle: "subtitle"})
	require.NoError(t, os.Link(env.source, filepath.Join(dir, env.movie.ID+".mp4")))
	bDev, bIno, bStrong := fsutil.BoundObjectIdentity(env.fs, env.source, g4Stat(t, env.fs, env.source))
	require.True(t, bStrong)
	env.match = models.FileMatchInfo{Path: env.source, Name: filepath.Base(env.source), Extension: ".mp4", MovieID: env.movie.ID}
	baseLog := NewDBRevertLog(env.repo, NewRevertLogConfig(true, nil), env.jobID, env.fs, nil, nil)
	var afterUndo string
	called := false
	log := &g4HookLog{RevertLog: baseLog, onComplete: func(ctx context.Context, id OperationID, res *ApplyResult) error {
		if res != nil && res.PublicationPending {
			called = true
			require.Equal(t, 1, g4Revert(t, env.fs, env.repo, env.jobID).Succeeded)
			afterUndo = g4Ok(env.repo.FindByBatchJobID(t.Context(), env.jobID))[0].GeneratedFiles
		}
		return baseLog.Complete(ctx, id, res)
	}}
	res, err := g4InPlaceOrch(t, env.fs, log, operationmode.OperationModeInPlace, false).Execute(t.Context(), ApplyCmd{Movie: &env.movie, Match: env.match, DestPath: env.dest, Organize: OrganizeOptions{MoveFiles: true}, OperationMode: operationmode.OperationModeInPlace, PublicationFence: postPublishFence{movie: &env.movie}})
	l := p3Ledger(t, env.repo, res.OperationID)
	require.True(t, called && err != nil && l.UndoStarted && !l.PublicationPending && len(l.Delete)+len(l.MoveBack)+len(l.PlannedDeletes) == 0 && l.DirectoryMove != nil && l.DirectoryMove.Original == dir)
	require.JSONEq(t, afterUndo, g4Ok(env.repo.FindByBatchJobID(t.Context(), env.jobID))[0].GeneratedFiles)
	for _, p := range []string{env.source, filepath.Join(dir, env.movie.ID+".mp4")} {
		d, i, s := fsutil.BoundObjectIdentity(env.fs, p, g4Stat(t, env.fs, p))
		require.True(t, s && d == bDev && i == bIno)
	}
	require.NoDirExists(t, filepath.Join(env.dest, env.movie.ID))

	root, fs := t.TempDir(), afero.NewOsFs()
	dir2, dsn := filepath.Join(root, "library"), filepath.Join(root, "test.sqlite")
	src, dest := filepath.Join(dir2, "TEST-001.mp4"), filepath.Join(dir2, "TEST-001.nfo")
	g4WriteAll(t, fs, map[string]string{src: "synthetic video placeholder", dest: "<movie><title>Before</title></movie>"})
	before, db := g4Stat(t, fs, src), g4OpenSQLite(t, dsn)
	repo, mv := database.NewBatchFileOperationRepository(db), &models.Movie{ID: "TEST-001", ContentID: "synthetic-policy", Title: "After"}
	eng, mt, cfg := template.NewEngine(), g4Ok(matcher.NewMatcher(&matcher.Config{})), NewRevertLogConfig(false, nil)
	rl := NewDBRevertLog(&hookJournalRepo{BatchFileOperationRepositoryInterface: repo, onFindByID: func(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
		r, err := repo.FindByID(ctx, id)
		if err == nil && r != nil {
			if lg, e := models.ParseGeneratedFiles(r.GeneratedFiles); e == nil && lg.ApplyTerminal != nil && lg.ApplyTerminal.Outcome == "success" {
				return nil, errors.New("crash-window read failure")
			}
		}
		return r, err
	}}, cfg, "policy-job", fs, nil, nil)
	res2 := g4Ok(newApplyOrchestrator(fs, organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>"}, eng, mt), nil, nfo.NewGenerator(fs, &nfo.Config{FilenameTemplate: "<ID>.nfo", TemplateEngine: eng}), ApplyConfig{NFONameCfg: nfo.NFONameConfig{FilenameTemplate: "<ID>.nfo"}}, eng, rl, nil, nil).Execute(t.Context(), ApplyCmd{Movie: mv, Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: mv.ID}, DestPath: dir2, Organize: OrganizeOptions{Skip: true}, OperationMode: operationmode.OperationModeMetadataArtwork, GenerateNFO: true, Merge: MergeOptions{ScalarStrategy: nfo.PreferScraper}, OverwriteExistingMedia: true, PublicationFence: postPublishFence{movie: mv}}))
	bak := p3Ledger(t, repo, res2.OperationID).Replacements[0].Backup
	require.True(t, res2.PublicationFinalized && assert.Contains(t, res2.RecoveryWarning, ErrBackupCleanupPending.Error()) && db.Close() == nil)
	db2 := g4OpenSQLite(t, dsn)
	defer func() { _ = db2.Close() }()
	g4Ok(history.NewReplacementSweeper(fs, database.NewBatchFileOperationRepository(db2)).Sweep(t.Context()))
	wfNoExist(t, fs, bak)
	require.True(t, strings.Contains(wfRead(t, fs, dest), "After") && os.SameFile(before, g4Stat(t, fs, src)))

	require.ErrorContains(t, (&artifactStage{original: ApplyCmd{Organize: OrganizeOptions{Skip: true}}}).publishUnderFence(t.Context(), &applyOrchImpl{}, "op", &applyPipelineState{}, nil), "requires a filesystem")
	type sf struct {
		b                afero.Fs
		r, s, sb, pt, ot string
		mv               *models.Movie
		real             *organizer.Organizer
		fault            *pr260PublicationFaultOrganizer
		o                *applyOrchImpl
		st               *artifactStage
		cmd              ApplyCmd
	}
	prepStage := func(slug string, mode operationmode.OperationMode, move bool, wrap func(afero.Fs) afero.Fs) sf {
		b, r, s, sb, pt, ot, m := pr260FencedFiles(t, slug)
		wfs := b
		if wrap != nil {
			wfs = wrap(b)
		}
		mv := &models.Movie{ContentID: slug, RenderGeneration: 1}
		real := organizer.NewOrganizer(wfs, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: mode}, template.NewEngine(), nil)
		fault := &pr260PublicationFaultOrganizer{Organizer: real}
		o, dest := &applyOrchImpl{fs: wfs, organizer: fault}, filepath.Join(r, "library")
		if mode == operationmode.OperationModeInPlaceNoRenameFolder {
			g4NoErr(t, b.Remove(sb), b.Remove(pt))
			dest = filepath.Dir(m.Path)
		}
		cmd := pr260ArtifactFailureCommand(mv, m, dest)
		cmd.Download, cmd.Organize.Skip, cmd.Organize.MoveFiles, cmd.OperationMode, cmd.PublicationFence = false, false, move, mode, postPublishFence{movie: mv}
		st, _, err := o.prepareArtifact(t.Context(), cmd)
		require.NoError(t, err)
		return sf{b, r, s, sb, pt, ot, mv, real, fault, o, st, cmd}
	}
	planFor := func(x sf) *organizer.OrganizePlan {
		m := x.cmd.Match
		m.Path, m.Name = x.st.stagedSource, filepath.Base(x.st.stagedSource)
		return g4Ok(x.real.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: m, Movie: x.cmd.Movie, DestDir: x.st.finalRoot, ForceUpdate: x.cmd.Organize.ForceUpdate, MoveFiles: x.cmd.Organize.MoveFiles, LinkMode: x.cmd.Organize.LinkMode, OperationMode: x.cmd.OperationMode}))
	}
	pub := func(x sf) error {
		defer x.st.cleanup()
		return x.st.publish(t.Context(), x.o, &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: x.st.stagedSource}}, nil)
	}

	x := prepStage("fence-rb", operationmode.OperationModeOrganize, false, nil)
	plan := planFor(x)
	x.cmd.PublicationFence = postPublishFence{movie: x.mv, err: database.ErrApplyPublicationStale, after: func() { require.NoError(t, x.b.Remove(plan.TargetPath)); wfWrite(t, x.b, plan.TargetPath, "foreign") }}
	x.st.fencer = artifactFencer(x.cmd)
	require.True(t, assert.ErrorContains(t, pub(x), "rollback staged publication after fence failure") && wfRead(t, x.b, plan.TargetPath) == "foreign")
	pr260AssertRetained(t, x.b, x.s, x.sb, x.pt, x.ot)

	for _, tc := range []struct {
		n  string
		fn func(sf, *publicationBranchFS, *organizer.OrganizePlan)
	}{
		{"nonregular", func(x sf, _ *publicationBranchFS, pl *organizer.OrganizePlan) {
			require.NoError(t, x.b.MkdirAll(pl.TargetPath, 0o755))
			x.st.original.Organize.ForceUpdate = true
		}},
		{"parent", func(_ sf, pfs *publicationBranchFS, pl *organizer.OrganizePlan) {
			pfs.mkdirPath = filepath.Dir(pl.TargetPath)
		}},
		{"occupied", func(x sf, _ *publicationBranchFS, pl *organizer.OrganizePlan) {
			wfWrite(t, x.b, pl.TargetPath, "occupied")
		}},
		{"guard-plan", func(x sf, _ *publicationBranchFS, _ *organizer.OrganizePlan) { x.fault.failPlanAt = 2 }},
		{"guard-path", func(x sf, _ *publicationBranchFS, _ *organizer.OrganizePlan) { x.fault.changeGuardPath = true }},
		{"confirm", func(x sf, pfs *publicationBranchFS, _ *organizer.OrganizePlan) {
			x.fault.afterExecute = func(p *organizer.OrganizePlan, _ *organizer.OrganizeResult) { pfs.lstatPath = p.TargetPath }
		}},
	} {
		var pfs *publicationBranchFS
		x := prepStage("video-"+tc.n, operationmode.OperationModeOrganize, false, func(base afero.Fs) afero.Fs { pfs = &publicationBranchFS{Fs: base}; return pfs })
		tc.fn(x, pfs, planFor(x))
		require.Error(t, pub(x))
		pr260AssertRetained(t, x.b, x.s, x.sb, x.pt, x.ot)
	}
	for _, field := range []string{"new path", "folder path"} {
		x, outside := prepStage("inplace-esc-"+field, operationmode.OperationModeInPlaceNoRenameFolder, true, nil), filepath.Join(t.TempDir(), "outside")
		x.fault.afterExecute = func(_ *organizer.OrganizePlan, r *organizer.OrganizeResult) {
			if field == "new path" {
				r.NewPath = outside + ".mp4"
			} else {
				r.FolderPath = outside
			}
		}
		require.ErrorContains(t, pub(x), map[string]string{"new path": "no longer names its bound installed output", "folder path": "escapes staging area"}[field])
		require.FileExists(t, x.s)
		require.NoFileExists(t, outside+".mp4")
	}
	for _, rm := range []bool{false, true} {
		x := prepStage("untracked", operationmode.OperationModeOrganize, true, nil)
		x.fault.afterExecute = func(_ *organizer.OrganizePlan, res *organizer.OrganizeResult) {
			res.NewPath = filepath.Join(x.r, "missing-parent", "untracked.mp4")
			if rm {
				_ = x.b.RemoveAll(filepath.Join(x.r, "missing-parent"))
			}
		}
		require.ErrorContains(t, pub(x), "track staged publication destination")
		if rm {
			for _, p := range []string{x.sb, x.pt, x.ot} {
				wfExist(t, x.b, p)
			}
		} else {
			pr260AssertRetained(t, x.b, x.s, x.sb, x.pt, x.ot)
		}
	}

	ebase := wfMemFS(t, map[string]string{"/stage/outside.nfo": "outside"})
	require.NoError(t, ebase.MkdirAll("/stage/root", 0o755))
	_, err = (&artifactStage{fs: &hookFS{Fs: ebase, onOpen: func(name string) (afero.File, error) {
		f, err := ebase.Open(name)
		if err != nil || filepath.Clean(name) != filepath.Clean("/stage/root") {
			return f, err
		}
		return &g4EscapingDirFile{File: f, outside: g4Stat(t, ebase, "/stage/outside.nfo")}, nil
	}}, root: "/stage/root", finalRoot: "/other/base/final", inPlace: true}).treeDestinations("", "", "", "")
	require.ErrorContains(t, err, "escapes staging area")
}
