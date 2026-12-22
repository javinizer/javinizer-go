package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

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
