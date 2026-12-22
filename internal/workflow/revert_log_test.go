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
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

func TestRevertCompletionWithoutDatabaseIDDoesNotAccessJournal(t *testing.T) {
	for _, id := range []OperationID{"", "dry-run", "0"} {
		t.Run(string(id), func(t *testing.T) {
			reads := 0
			repo := &hookJournalRepo{
				onFindByID: func(context.Context, uint) (*models.BatchFileOperation, error) {
					reads++
					panic("unexpected FindByID call")
				},
			}
			fs := afero.NewMemMapFs()
			const backup = "/synthetic/poster.backup"
			require.NoError(t, afero.WriteFile(fs, backup, []byte("retained backup"), 0o600))
			log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "absence-job", fs, nil, nil)
			require.NoError(t, log.Complete(t.Context(), id, &ApplyResult{PublicationFinalized: true}))
			require.NoError(t, log.CompleteFailed(t.Context(), id, &ApplyResult{}))
			require.Zero(t, reads)
			contents, err := afero.ReadFile(fs, backup)
			require.NoError(t, err)
			require.Equal(t, "retained backup", string(contents))
		})
	}
}

func TestRevertCompletionMissingRecordReturnsNotFoundWithoutMutation(t *testing.T) {
	log, _ := newTestDBRevertLog(t)
	repo := log.(*dbRevertLog).repo
	id, err := log.Begin(t.Context(), ApplyCmd{Movie: &models.Movie{ID: "PRESERVE-001"}, Match: models.FileMatchInfo{Path: "/synthetic/PRESERVE-001.mp4"}})
	require.NoError(t, err)
	before := w15Row(t, repo, id)
	for _, fail := range []bool{false, true} {
		if fail {
			err = log.CompleteFailed(t.Context(), "999999", &ApplyResult{})
		} else {
			err = log.Complete(t.Context(), "999999", &ApplyResult{PublicationFinalized: true})
		}
		require.ErrorIs(t, err, database.ErrNotFound)
		require.Equal(t, before, w15Row(t, repo, id), "absent operation must not alter another operation's journal or timestamps")
	}
}

// POSTER-WRITE-HARDENING wave-9 (codex review 4960250562 follow-up, P1):
// Complete and CompleteFailed must merge the apply outcome's generated-files
// payload against the row re-read INSIDE the journal transaction — never
// against the stale preRecord snapshot — so a concurrent journal mutation
// (append/consume in another process) is neither resurrected nor erased by
// the completion's full Save. Journal and narrow completion-owned columns now
// share UpdateJournalInTx, eliminating a separate column-publication window.

// applyMockJournalTransaction mirrors the combined repository transaction:
// resolve completion columns after admission, then publish all changes together.
func applyMockJournalTransaction(ctx context.Context, current *models.BatchFileOperation, fn database.JournalUpdateFn, completionErr error) error {
	working := *current
	next, persist, err := fn(&working)
	if err != nil {
		return err
	}
	columns, err := database.ResolveJournalCompletionColumns(ctx)
	if err != nil {
		return err
	}
	if columns != nil {
		if completionErr != nil {
			return completionErr
		}
		working.NewPath = columns.NewPath
		working.InPlaceRenamed = columns.InPlaceRenamed
		working.OriginalDirPath = columns.OriginalDirPath
		if columns.RevertStatus != "" {
			working.RevertStatus = columns.RevertStatus
		}
		if columns.FoundNFOPath != "" {
			working.NFOPath = columns.FoundNFOPath
		} else if working.NFOPath == "" {
			working.NFOPath = columns.NFOPath
		}
	}
	if persist {
		working.GeneratedFiles = models.MarshalLedgerJSON(next)
	}
	*current = working
	return nil
}

func runFnMock(repo *mocks.MockBatchFileOperationRepositoryInterface, id uint, current *models.BatchFileOperation, captured *string) {
	repo.On("UpdateJournalInTx", mock.Anything, id, mock.Anything).
		Return(func(ctx context.Context, _ uint, fn database.JournalUpdateFn) error {
			if err := applyMockJournalTransaction(ctx, current, fn, nil); err != nil {
				return err
			}
			if captured != nil {
				*captured = current.GeneratedFiles
			}
			return nil
		})
}

// TestW9CompletionLedgerMerge pins the merge helper: idempotent no-op when the
// merged bytes equal the current journal, folder-root append/dedupe, fresh-row
// replacement carriage, and the defensive unparseable-blob refusal.
func TestW9CompletionLedgerMerge(t *testing.T) {
	journal := models.MarshalLedgerJSON(models.GeneratedFilesJSON{
		Replacements: []models.ReplacementEntry{{Destination: "/dst/a.jpg", Backup: "/dst/a.jpg.dlbak.1", DestSeq: 1}},
		Roots:        []string{"/dst/root"},
	})

	// No new payload, no folder root → byte-identical merge is a persist=false
	// no-op (the retry-after-commit leg).
	next, persist, merged, err := completionLedgerMergeOpt(journal, "", "", true)
	require.NoError(t, err)
	require.False(t, persist)
	require.Equal(t, journal, merged)
	require.Empty(t, next.Replacements)

	// Folder root appends against the FRESH row's journal and dedupes.
	next, persist, merged, err = completionLedgerMergeOpt(journal, "", "/dst/leaf", true)
	require.NoError(t, err)
	require.True(t, persist)
	require.Contains(t, merged, "/dst/leaf")
	require.Len(t, next.Roots, 2)
	require.Len(t, next.Replacements, 1, "fresh-row replacements carry through")
	_, persist, _, err = completionLedgerMergeOpt(merged, "", "/dst/leaf", true)
	require.NoError(t, err)
	require.False(t, persist, "re-appending an existing root is a no-op")

	// Defensive: a merged blob that reparses to garbage refuses the
	// transaction instead of persisting unverifiable bytes (unreachable through
	// mergeReplacementLedger's byte contract — prior malformed degrades to
	// newRaw, so injecting a malformed newRaw drives the refusal leg directly).
	_, persist, merged, err = completionLedgerMergeOpt(`{"replacements":broken`, `{"delete":broken`, "", true)
	require.Error(t, err)
	require.False(t, persist)
	require.Empty(t, merged)
}

// TestW9ConcurrentCompletesNoLostEntries is the sqlite-backed regression (b):
// two goroutines complete the SAME operation row concurrently. The serialized
// journal transaction must keep every journaled replacement and every seeded
// root, and the row must end in a coherent post-completion state.
func TestW9ConcurrentCompletesNoLostEntries(t *testing.T) {
	rl, db := newTestDBRevertLog(t)
	ctx := context.Background()

	opID, err := rl.Begin(ctx, ApplyCmd{
		Movie:    &models.Movie{ID: "W9-RACE", Title: "race"},
		Match:    models.FileMatchInfo{Path: "/src/W9-RACE.mp4", MovieID: "W9-RACE"},
		Organize: OrganizeOptions{MoveFiles: true},
		DestPath: "/dst/seeded-root",
	})
	require.NoError(t, err)

	// Arm the downloader journal entry completions must never clobber.
	require.NoError(t, rl.RecordReplacement(ctx, opID, "/dst/w9race/poster.jpg", "/dst/w9race/poster.jpg.dlbak.1"))

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, side := range []string{"a", "b"} {
		wg.Add(1)
		go func(side string) {
			defer wg.Done()
			errs <- rl.Complete(ctx, opID, &ApplyResult{
				Movie:          &models.Movie{ID: "W9-RACE"},
				NFOPath:        "/dst/w9race/" + side + ".nfo",
				DownloadPaths:  []string{"/dst/w9race/" + side + "-poster.jpg"},
				OrganizeResult: &organizer.OrganizeResult{NewPath: "/dst/w9race/W9-RACE.mp4", FolderPath: "/dst/leaf-" + side},
			})
		}(side)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	recordID, err := strconv.ParseUint(opID, 10, 64)
	require.NoError(t, err)
	var record models.BatchFileOperation
	require.NoError(t, db.Where("id = ?", uint(recordID)).First(&record).Error)

	require.Equal(t, models.RevertStatusApplied, record.RevertStatus, "concurrent completions leave a coherent applied status")
	require.Equal(t, "/dst/w9race/W9-RACE.mp4", record.NewPath)

	gf, err := models.ParseGeneratedFiles(record.GeneratedFiles)
	require.NoError(t, err)
	require.Len(t, gf.Replacements, 1, "the armed replacement entry survives both completions")
	require.Equal(t, "/dst/w9race/poster.jpg", gf.Replacements[0].Destination)
	require.Contains(t, gf.Roots, "/dst/seeded-root", "the Begin-time discovery root survives")
	require.Contains(t, gf.Roots, "/dst/leaf-a", "completion A's organizer root is not lost")
	require.Contains(t, gf.Roots, "/dst/leaf-b", "completion B's organizer root is not lost")
	require.NotEmpty(t, gf.Delete, "one completion's delete payload wins by merge semantics")
}

// W25x coverage close-out for CompleteFailed legs that no prior test reached:
// the junk-opID early return, the FolderPath→OldDirectoryPath source-dir
// fallback, and the FoundNFOPath assignment.

func TestW25X_CompleteFailedEmptySourceDirFallsBackToOldDirectoryPath(t *testing.T) {
	repo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	log := NewDBRevertLog(repo, nil, "job-w25x", nil, nil, nil)

	var txPersisted string
	var saved models.BatchFileOperation
	repo.On("FindByID", mock.Anything, uint(21)).Return(&models.BatchFileOperation{
		ID: 21, BatchJobID: "job-w25x", MovieID: "W25X-001",
		RevertStatus: models.RevertStatusApplied,
		// Deliberately EMPTY: exercises the FolderPath -> OldDirectoryPath
		// fallback when assigning sourceDir.
		OriginalDirPath: "",
	}, nil)
	saved = models.BatchFileOperation{ID: 21, RevertStatus: models.RevertStatusApplied}
	runFnMock(repo, 21, &saved, &txPersisted)

	err := log.CompleteFailed(context.Background(), "21", &ApplyResult{
		Movie:        &models.Movie{ID: "W25X-001"},
		FoundNFOPath: "/found/w25x.nfo",
		OrganizeResult: &organizer.OrganizeResult{
			NewPath:          "/dst/w25x.mp4",
			FolderPath:       "/dst/w25x",
			OldDirectoryPath: "/old/w25x",
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "/found/w25x.nfo", saved.NFOPath, "FoundNFOPath fills an empty NFO field")
	assert.Equal(t, "/old/w25x", saved.OriginalDirPath, "empty sourceDir falls back to OldDirectoryPath")
	repo.AssertNotCalled(t, "Update", mock.Anything, mock.Anything)
}

// FinalizeDeleteIntentCopyDigest seals the copy lane's INTERIM partial pin
// into the full-hash shape with the digest the publish stream teed — in the
// same serialized journal channel as every other intent mutation, so a crash
// can never observe a half-rewritten entry.
func TestFinalizeDeleteIntentCopyDigestSealsInterimPin(t *testing.T) {
	db, _ := pr260ArtifactDB(t)
	movie := pr260FencedMovie(t, db, "seal-pin", "")
	fs, root, _, _, _, _, match := pr260FencedFiles(t, "seal-pin")
	repo := database.NewBatchFileOperationRepository(db)
	log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "seal-pin", fs, nil, nil)
	dest := filepath.Join(root, "library")
	opID, err := log.Begin(context.Background(), ApplyCmd{Movie: &movie, Match: match, DestPath: dest})
	require.NoError(t, err)

	videoTarget := filepath.Join(dest, "movie", "movie.mp4")
	sidecarTarget := filepath.Join(dest, "movie", "movie.srt")
	require.NoError(t, log.RecordDeleteIntent(context.Background(), opID, []models.DeleteEntry{
		{Path: sidecarTarget, SHA256: "aa11"},
		{Path: videoTarget, CopySize: 4096, CopyPartialSHA256: "bb22"},
	}))

	const sealed = "9F86D081884C7D659A2FEAA0C55AD015A3BF4F1B2B0B822CD15D6C15B0F00A08"
	require.NoError(t, log.FinalizeDeleteIntentCopyDigest(context.Background(), opID, videoTarget, sealed))

	ledger := p3Ledger(t, repo, opID)
	require.Len(t, ledger.PlannedDeletes, 2)
	byPath := map[string]models.DeleteEntry{}
	for _, pd := range ledger.PlannedDeletes {
		byPath[pd.Path] = pd
	}
	sealedEntry, ok := byPath[videoTarget]
	require.True(t, ok, "the sealed entry keeps its place in the pin set")
	assert.Equal(t, strings.ToLower(sealed), sealedEntry.SHA256, "sealed digests canonicalize to the hash leg's lowercase comparison")
	assert.Zero(t, sealedEntry.CopySize, "the seal rewrites the entry wholesale — no interim residue")
	assert.Empty(t, sealedEntry.CopyPartialSHA256)
	assert.Equal(t, "aa11", byPath[sidecarTarget].SHA256, "other pins are untouched")

	t.Run("a repeated seal is an idempotent no-op", func(t *testing.T) {
		require.NoError(t, log.FinalizeDeleteIntentCopyDigest(context.Background(), opID, videoTarget, sealed))
		again := p3Ledger(t, repo, opID)
		require.Len(t, again.PlannedDeletes, 2, "sealed entries are not duplicated or rewritten")
	})

	t.Run("an unknown path is a no-op", func(t *testing.T) {
		require.NoError(t, log.FinalizeDeleteIntentCopyDigest(context.Background(), opID, filepath.Join(dest, "movie", "never-pinned.bin"), sealed))
		assert.Len(t, p3Ledger(t, repo, opID).PlannedDeletes, 2)
	})

	t.Run("an already full-hash entry is not re-shaped", func(t *testing.T) {
		require.NoError(t, log.FinalizeDeleteIntentCopyDigest(context.Background(), opID, sidecarTarget, sealed))
		ledger := p3Ledger(t, repo, opID)
		for _, pd := range ledger.PlannedDeletes {
			if pd.Path == sidecarTarget {
				assert.Equal(t, "aa11", pd.SHA256, "the seal conforms only interim pins")
			}
		}
	})
}

func TestFinalizeDeleteIntentCopyDigestFaultLegs(t *testing.T) {
	db, _ := pr260ArtifactDB(t)
	repo := database.NewBatchFileOperationRepository(db)
	log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "seal-pin-fault", afero.NewMemMapFs(), nil, nil)

	t.Run("unparsable operation id refuses", func(t *testing.T) {
		err := log.FinalizeDeleteIntentCopyDigest(context.Background(), "not-a-number", "/x", "aa")
		require.ErrorContains(t, err, "unparsable operation ID")
	})
	t.Run("zero operation id refuses", func(t *testing.T) {
		err := log.FinalizeDeleteIntentCopyDigest(context.Background(), "0", "/x", "aa")
		require.ErrorContains(t, err, "unparsable operation ID")
	})
	t.Run("empty endpoints refuse", func(t *testing.T) {
		require.ErrorContains(t, log.FinalizeDeleteIntentCopyDigest(context.Background(), "1", "", "aa"), "empty seal endpoint")
		require.ErrorContains(t, log.FinalizeDeleteIntentCopyDigest(context.Background(), "1", "/x", ""), "empty seal endpoint")
	})
	t.Run("an unknown row surfaces not-found like every intent mutation", func(t *testing.T) {
		err := log.FinalizeDeleteIntentCopyDigest(context.Background(), "987654", "/x", "aa")
		require.ErrorContains(t, err, "not found")
	})
	t.Run("empty opID is the no-log no-op", func(t *testing.T) {
		require.NoError(t, log.FinalizeDeleteIntentCopyDigest(context.Background(), "", "/x", "aa"))
	})
}

// The no-op adapter answers the seal like every other intent no-op (scrape
// flows without a repository drive the same signature).
func TestNoOpRevertLogFinalizeDeleteIntentCopyDigest(t *testing.T) {
	require.NoError(t, noOpRevertLog{}.FinalizeDeleteIntentCopyDigest(context.Background(), "1", "/x", "aa"))
}

func TestW1CRevertLogMergeFallbackArms(t *testing.T) {
	fresh := `{"delete":["/fresh/movie.nfo"]}`
	priorWithReplacement := models.MarshalLedgerJSON(models.GeneratedFilesJSON{
		Replacements: []models.ReplacementEntry{{
			Destination: "/dest/movie.jpg",
			Backup:      "/dest/movie.jpg.dlbak",
			DestSeq:     3,
		}},
	})

	// Exercise both sides of the prior-ledger fallback and the fresh-ledger
	// parse fallback. These are legacy/malformed rows that Complete must not
	// silently turn into a replacement-only ledger.
	tests := []struct {
		name  string
		prior string
		fresh string
		want  string
	}{
		{name: "malformed prior", prior: `{"replacements":broken`, fresh: fresh, want: fresh},
		{name: "empty replacements prior", prior: `{"replacements":[]}`, fresh: fresh, want: fresh},
		{name: "empty object prior", prior: `{}`, fresh: fresh, want: fresh},
		{name: "malformed fresh", prior: priorWithReplacement, fresh: `{"delete":broken`, want: `{"delete":broken`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, mergeReplacementLedgerIntents(tt.prior, tt.fresh, true))
		})
	}

	// A non-empty prior root makes the prior condition false while still
	// exercising the successful fresh parse and root preservation.
	priorWithRoot := models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/dest/root"}})
	merged := mergeReplacementLedgerIntents(priorWithRoot, fresh, true)
	got, err := models.ParseGeneratedFiles(merged)
	require.NoError(t, err)
	require.Equal(t, []string{"/dest/root"}, got.Roots)
	require.Equal(t, []string{"/fresh/movie.nfo"}, got.Delete)

	// appendLedgerRoot's tolerances stand on their own after seedRoot moved to
	// the journal transaction (review 4960250562): malformed bodies return
	// byte-identical, dedup keeps the blob, empty seeds a root-only ledger.
	require.Equal(t, `{"roots":broken`, appendLedgerRoot(`{"roots":broken`, "/root"))
	seeded := models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/dest/root"}})
	require.Equal(t, seeded, appendLedgerRoot(seeded, "/dest/root"), "duplicate root is a no-op")
	gotRootless, err := models.ParseGeneratedFiles(appendLedgerRoot("", "/dest/root"))
	require.NoError(t, err)
	require.Equal(t, []string{"/dest/root"}, gotRootless.Roots)
}

func TestW1CReleaseReplacementKeepsUnmatchedEntries(t *testing.T) {
	repo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	ledger := models.MarshalLedgerJSON(models.GeneratedFilesJSON{
		Replacements: []models.ReplacementEntry{{
			Destination: "/dest/kept.jpg",
			Backup:      "/dest/kept.jpg.bak",
			DestSeq:     1,
		}},
	})
	// The release merge runs inside the journal transaction against the
	// freshly re-read row; drive fn to prove the unmatched entry is untouched
	// and persist stays false (idempotent no-op).
	repo.On("UpdateJournalInTx", mock.Anything, uint(1), mock.Anything).Return(func(_ context.Context, _ uint, fn database.JournalUpdateFn) error {
		next, persist, err := fn(&models.BatchFileOperation{ID: 1, RevertStatus: models.RevertStatusApplied, GeneratedFiles: ledger})
		require.NoError(t, err)
		require.False(t, persist, "unmatched release is a journal no-op")
		require.Len(t, next.Replacements, 1, "unmatched entries are kept")
		return err
	})
	log := NewDBRevertLog(repo, nil, "job", nil, nil, nil)

	// The requested pair is absent, so the existing entry takes the append
	// arm and the idempotent no-change return follows.
	require.NoError(t, log.ReleaseReplacement(context.Background(), "1", "/dest/other.jpg", "/dest/other.jpg.bak"))
}

func TestW1CNextDestSequenceSkipsMalformedRows(t *testing.T) {
	ctx := context.Background()
	destination := "/dest/sequence.jpg"
	repo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	repo.On("FindOperationsByDestination", mock.Anything, destination).Return([]models.BatchFileOperation{
		{GeneratedFiles: `{"replacements":broken`},
		{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Replacements: []models.ReplacementEntry{{Destination: destination, Backup: "/dest/old.bak", DestSeq: 7}},
		})},
	}, nil)
	// The append lands through the journal transaction: drive fn against the
	// lean row the production merge sees and attest the computed sequence.
	repo.On("UpdateJournalInTx", mock.Anything, uint(1), mock.Anything).Return(func(_ context.Context, id uint, fn database.JournalUpdateFn) error {
		next, persist, err := fn(&models.BatchFileOperation{ID: id, RevertStatus: models.RevertStatusApplied, GeneratedFiles: `{}`})
		require.NoError(t, err)
		require.True(t, persist, "a fresh append always persists")
		require.Len(t, next.Replacements, 1)
		require.Equal(t, int64(8), next.Replacements[0].DestSeq, "malformed sibling rows are skipped for the sequence floor")
		return err
	})

	log := NewDBRevertLog(repo, nil, "job", nil, nil, nil)
	require.NoError(t, log.RecordReplacement(ctx, "1", destination, "/dest/new.bak"))
}

func newTestDBRevertLog(t *testing.T) (RevertLog, *database.DB) {
	t.Helper()
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = ":memory:"
	db, err := database.New(database.ConfigFromAppConfig(cfg))
	require.NoError(t, err)
	err = db.RunMigrationsOnStartup(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	appCfg := config.DefaultConfig(nil, nil)
	_, err = config.Prepare(appCfg)
	require.NoError(t, err)
	nfoCfg := nfo.ConfigFromAppConfig(appCfg, nfo.NFONameConfigFromAppConfig(appCfg))

	repo := database.NewBatchFileOperationRepository(db)
	fs := afero.NewMemMapFs()
	return NewDBRevertLog(repo, &RevertLogConfig{AllowRevert: true, NFOCfg: nfoCfg}, "test-job", fs, template.NewEngine(), nil), db
}

func TestDBRevertLog_CaptureSnapshot_MultipartFile(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = ":memory:"
	db, err := database.New(database.ConfigFromAppConfig(cfg))
	require.NoError(t, err)
	err = db.RunMigrationsOnStartup(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	appCfg := config.DefaultConfig(nil, nil)
	_, err = config.Prepare(appCfg)
	require.NoError(t, err)
	nfoCfg := nfo.ConfigFromAppConfig(appCfg, nfo.NFONameConfigFromAppConfig(appCfg))

	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/source", 0755))
	require.NoError(t, afero.WriteFile(fs, "/source/ABC-001-cd1.nfo", []byte("<movie><title>Multipart</title></movie>"), 0644))

	repo := database.NewBatchFileOperationRepository(db)
	rl := NewDBRevertLog(repo, &RevertLogConfig{AllowRevert: true, NFOCfg: nfoCfg}, "job-multipart", fs, template.NewEngine(), nil)

	movie := &models.Movie{ID: "ABC-001", Title: "Test Movie"}
	match := models.FileMatchInfo{Path: "/source/ABC-001-cd1.mp4", MovieID: "ABC-001", IsMultiPart: true, PartSuffix: "-cd1", PartNumber: 1}

	opID, beginErr := rl.Begin(context.Background(), ApplyCmd{
		Movie:    movie,
		Match:    match,
		Organize: OrganizeOptions{MoveFiles: true},
	})
	require.NoError(t, beginErr)
	require.NotEmpty(t, opID)

	rl.CaptureSnapshot(context.Background(), opID, ApplyCmd{
		Movie:    movie,
		Match:    match,
		Organize: OrganizeOptions{MoveFiles: true},
	})
}

// w241 harness variants: sqlite-backed revert log over a SHARED memfs so the
// same afero filesystem serves the real organizer, the revert log, and the
// history reverter (#241 P1).
func newW241Harness(t *testing.T) (*database.DB, *database.BatchFileOperationRepository, afero.Fs, RevertLog) {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := database.NewBatchFileOperationRepository(db)
	fs := afero.NewMemMapFs()
	rl := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "job-w241", fs, nil, nil)
	return db, repo, fs, rl
}

func w241Row(t *testing.T, repo *database.BatchFileOperationRepository, opID OperationID) *models.BatchFileOperation {
	t.Helper()
	var id uint
	_, err := fmt.Sscanf(opID, "%d", &id)
	require.NoError(t, err)
	row, err := repo.FindByID(context.Background(), id)
	require.NoError(t, err)
	require.NotNil(t, row)
	return row
}

func w241Begin(t *testing.T, rl RevertLog, movieID, src string) OperationID {
	t.Helper()
	opID, err := rl.Begin(context.Background(), ApplyCmd{
		Movie:    &models.Movie{ID: movieID},
		Match:    models.FileMatchInfo{MovieID: movieID, Path: src, Name: movieID + ".mkv", Extension: ".mkv"},
		DestPath: "/dest",
		Organize: OrganizeOptions{MoveFiles: true},
	})
	require.NoError(t, err)
	require.NotEmpty(t, opID)
	return opID
}

const w241Target = "/dest/shared/shared.mkv"

// RecordDeleteIntent journals planned deletions without touching completion
// columns — a crash between install and outcome completion leaves the paths
// revertable.
func TestRecordDeleteIntentJournalsPlannedDeletions(t *testing.T) {
	db, _ := pr260ArtifactDB(t)
	movie := pr260FencedMovie(t, db, "delete-intent", "")
	fs, root, source, _, _, _, match := pr260FencedFiles(t, "delete-intent")
	repo := database.NewBatchFileOperationRepository(db)
	log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "delete-intent", fs, nil, nil)
	dest := filepath.Join(root, "library")
	opID, err := log.Begin(context.Background(), ApplyCmd{Movie: &movie, Match: match, DestPath: dest})
	require.NoError(t, err)

	planned := []models.DeleteEntry{
		{Path: filepath.Join(dest, "movie", "movie.nfo"), SHA256: "aaaa"},
		{Path: filepath.Join(dest, "movie", "poster.jpg"), SHA256: "bbbb"},
	}
	require.NoError(t, log.RecordDeleteIntent(context.Background(), opID, planned))
	require.NoError(t, log.RecordMoveIntent(context.Background(), opID, source, filepath.Join(dest, "movie", "movie.mp4")))

	row, rowErr := repo.FindByID(context.Background(), mustParseOpID(t, opID))
	require.NoError(t, rowErr)
	require.NotNil(t, row)
	assert.Empty(t, row.NewPath)
	gf, parseErr := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, parseErr)
	require.Empty(t, gf.Delete, "pending intents stay out of the plain delete list")
	plannedPaths := []string{}
	for _, e := range gf.PlannedDeletes {
		plannedPaths = append(plannedPaths, e.Path)
	}
	assert.ElementsMatch(t, []string{planned[0].Path, planned[1].Path}, plannedPaths)
	require.Len(t, gf.MoveBack, 1, "the pending move intent survives the delete-intent merge")
	assert.NotEmpty(t, gf.Roots)

	require.NoError(t, (noOpRevertLog{}).RecordDeleteIntent(context.Background(), opID, planned), "noop intent writer")
	require.NoError(t, log.RecordDeleteIntent(context.Background(), "", planned))
	require.Error(t, log.RecordDeleteIntent(context.Background(), "0", planned), "id zero")

	// Pending deletes graduate when the outcome completion restates the path in
	// Delete; a pending path the outcome never restated stays hash-pinned.
	again := models.MarshalLedgerJSON(models.GeneratedFilesJSON{Delete: append([]string{planned[0].Path}, filepath.Join(dest, "movie", "extra.sup"))})
	mergedAgain, _, _, mergeErr := completionLedgerMergeOpt(row.GeneratedFiles, again, "", true)
	require.NoError(t, mergeErr)
	require.Len(t, mergedAgain.PlannedDeletes, 1)
	require.Equal(t, planned[1].Path, mergedAgain.PlannedDeletes[0].Path, "graduated path pruned; pending unrelated path keeps its pin")
}

// A corrupt journal surfaces as a reconcile error; the no-op writer is
// covered explicitly.
func TestReconcileMoveIntentsErrorsOnCorruptJournal(t *testing.T) {
	db, _ := pr260ArtifactDB(t)
	movie := pr260FencedMovie(t, db, "reconcile-corrupt", "")
	fs, root, _, _, _, _, match := pr260FencedFiles(t, "reconcile-corrupt")
	repo := database.NewBatchFileOperationRepository(db)
	log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "reconcile-corrupt", fs, nil, nil)
	dest := filepath.Join(root, "library")
	opID, err := log.Begin(context.Background(), ApplyCmd{Movie: &movie, Match: match, DestPath: dest})
	require.NoError(t, err)
	id := mustParseOpID(t, opID)
	// force the journal to malformed JSON through the raw model update
	require.NoError(t, db.Model(&models.BatchFileOperation{}).Where("id = ?", id).Update("generated_files", "{broken").Error)

	err = log.ReconcileMoveIntents(context.Background(), opID, nil)
	require.Error(t, err, "malformed journal propagate")
	require.NoError(t, (noOpRevertLog{}).ReconcileMoveIntents(context.Background(), opID, nil))
}

// Carry dedupes across both entry kinds: Delete and PlannedDeletes restated
// by the outcome appear once; entries the outcome omits stay pending.
func TestCompletionLedgerMergeCarriesAndDedupesBothKinds(t *testing.T) {
	prior := models.MarshalLedgerJSON(models.GeneratedFilesJSON{
		Delete:         []string{"/lib/x.nfo"},
		PlannedDeletes: []models.DeleteEntry{{Path: "/lib/a.jpg", SHA256: "pin-a"}},
	})
	fresh := models.MarshalLedgerJSON(models.GeneratedFilesJSON{
		Delete:         []string{"/lib/x.nfo", "/lib/new.nfo"},
		PlannedDeletes: []models.DeleteEntry{{Path: "/lib/a.jpg", SHA256: "pin-a"}, {Path: "/lib/b.jpg", SHA256: "pin-b"}},
	})
	merged, persist, _, err := completionLedgerMergeOpt(prior, fresh, "", true)
	require.NoError(t, err)
	require.True(t, persist)
	assert.Equal(t, []string{"/lib/x.nfo", "/lib/new.nfo"}, merged.Delete, "deduped re-stated delete")
	require.Len(t, merged.PlannedDeletes, 2, "carried pin-a once and pin-b once")
}

// A pending delete promotes into the move-back arm when the same destination
// restates as a MoveBack (deferred sibling publication): the armed inverse
// restores the bytes on revert, so the hash-pinned delete must not survive.
func TestCompletionLedgerMergeMoveBackArmConsumesPinnedDelete(t *testing.T) {
	sibling := models.FileMove{OriginalPath: "/src/movie-cd2.mp4", NewPath: "/lib/movie/movie-cd2.mp4"}
	prior := models.MarshalLedgerJSON(models.GeneratedFilesJSON{
		PlannedDeletes: []models.DeleteEntry{
			{Path: "/lib/movie/movie-cd2.mp4", SHA256: "pin-sibling"},
			{Path: "/lib/movie/poster.jpg", SHA256: "pin-poster"},
		},
	})
	fresh := models.MarshalLedgerJSON(models.GeneratedFilesJSON{
		MoveBack: []models.FileMove{sibling},
	})
	merged, persist, _, err := completionLedgerMergeOpt(prior, fresh, "", true)
	require.NoError(t, err)
	require.True(t, persist)
	assert.Equal(t, []models.FileMove{sibling}, merged.MoveBack)
	require.Len(t, merged.PlannedDeletes, 1, "the move-armed pin promotes; the unrelated pin keeps its entry")
	assert.Equal(t, "/lib/movie/poster.jpg", merged.PlannedDeletes[0].Path)

	// The inverse journal order resolves identically: a delete intent landing
	// after the move intent armed is still consumed, pinned or not.
	armed := models.MarshalLedgerJSON(models.GeneratedFilesJSON{MoveBack: []models.FileMove{sibling}})
	late := models.MarshalLedgerJSON(models.GeneratedFilesJSON{
		PlannedDeletes: []models.DeleteEntry{
			{Path: "/lib/movie/movie-cd2.mp4", SHA256: "pin-sibling"},
			{Path: "/lib/movie/fanart.jpg", SHA256: "pin-fanart"},
		},
	})
	merged, _, _, err = completionLedgerMergeOpt(armed, late, "", true)
	require.NoError(t, err)
	assert.Equal(t, []models.FileMove{sibling}, merged.MoveBack, "the carried arm survives the late intent merge")
	require.Len(t, merged.PlannedDeletes, 1, "the late pin on the armed destination never lands")
	assert.Equal(t, "/lib/movie/fanart.jpg", merged.PlannedDeletes[0].Path)
}

// Reconciled move-backs consume the matching pending deletes the same way the
// intent journal does: the confirmed arm owns the destination's revert.
func TestReconcileMoveIntentsConsumesPinnedDeleteForKeptMoves(t *testing.T) {
	db, _ := pr260ArtifactDB(t)
	movie := pr260FencedMovie(t, db, "reconcile-promotes-pin", "")
	fs, root, _, _, multipart, _, match := pr260FencedFiles(t, "reconcile-promotes-pin")
	repo := database.NewBatchFileOperationRepository(db)
	log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "reconcile-promotes-pin", fs, nil, nil)
	dest := filepath.Join(root, "library")
	opID, err := log.Begin(context.Background(), ApplyCmd{Movie: &movie, Match: match, DestPath: dest})
	require.NoError(t, err)

	siblingTarget := filepath.Join(dest, "movie", filepath.Base(multipart))
	unrelatedTarget := filepath.Join(dest, "movie", "poster.jpg")
	require.NoError(t, log.RecordDeleteIntent(context.Background(), opID, []models.DeleteEntry{
		{Path: siblingTarget, SHA256: "pin-sibling"},
		{Path: unrelatedTarget, SHA256: "pin-poster"},
	}))
	keep := []models.FileMove{{OriginalPath: multipart, NewPath: siblingTarget}}
	require.NoError(t, log.ReconcileMoveIntents(context.Background(), opID, keep))

	row, rowErr := repo.FindByID(context.Background(), mustParseOpID(t, opID))
	require.NoError(t, rowErr)
	require.NotNil(t, row)
	gf, parseErr := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, parseErr)
	assert.ElementsMatch(t, keep, gf.MoveBack)
	require.Len(t, gf.PlannedDeletes, 1, "the kept move's pinned delete is consumed")
	assert.Equal(t, unrelatedTarget, gf.PlannedDeletes[0].Path)
}

// Reconciled delete intents keep only the confirmed installs: pins whose
// planned destination never landed are retracted wholesale so a later revert
// can never hash-match a same-content foreign occupant into deletion.
func TestReconcileDeleteIntentsRetractsUnconfirmedPins(t *testing.T) {
	db, _ := pr260ArtifactDB(t)
	movie := pr260FencedMovie(t, db, "reconcile-delete-intents", "")
	fs, root, _, _, _, _, match := pr260FencedFiles(t, "reconcile-delete-intents")
	repo := database.NewBatchFileOperationRepository(db)
	log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "reconcile-delete-intents", fs, nil, nil)
	dest := filepath.Join(root, "library")
	opID, err := log.Begin(context.Background(), ApplyCmd{Movie: &movie, Match: match, DestPath: dest})
	require.NoError(t, err)

	copiedTarget := filepath.Join(dest, "movie", "movie.srt")
	skippedTarget := filepath.Join(dest, "movie", "movie.sup")
	primaryTarget := filepath.Join(dest, "movie", "movie.mp4")
	require.NoError(t, log.RecordDeleteIntent(context.Background(), opID, []models.DeleteEntry{
		{Path: copiedTarget, SHA256: "pin-copied"},
		{Path: skippedTarget, SHA256: "pin-skipped"},
		{Path: primaryTarget, SHA256: "pin-primary"},
	}))
	require.NoError(t, log.ReconcileDeleteIntents(context.Background(), opID, []string{copiedTarget}))

	row, rowErr := repo.FindByID(context.Background(), mustParseOpID(t, opID))
	require.NoError(t, rowErr)
	require.NotNil(t, row)
	gf, parseErr := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, parseErr)
	require.Len(t, gf.PlannedDeletes, 1, "unconfirmed pins retract; the graduated primary pin is consumed")
	assert.Equal(t, copiedTarget, gf.PlannedDeletes[0].Path)
	assert.NotEmpty(t, gf.Roots, "unrelated journal channels survive the reconcile")
	assert.Empty(t, row.NewPath, "completion columns remain untouched")

	// Idempotent: the same reconcile applied twice writes nothing new.
	require.NoError(t, log.ReconcileDeleteIntents(context.Background(), opID, []string{copiedTarget}))
	rowAgain, rowErr := repo.FindByID(context.Background(), mustParseOpID(t, opID))
	require.NoError(t, rowErr)
	require.NotNil(t, rowAgain)
	gfAgain, parseErr := models.ParseGeneratedFiles(rowAgain.GeneratedFiles)
	require.NoError(t, parseErr)
	require.Len(t, gfAgain.PlannedDeletes, 1)

	// A reconcile on a row carrying no pending deletes is a no-op write.
	require.NoError(t, db.Model(&models.BatchFileOperation{}).Where("id = ?", mustParseOpID(t, opID)).Update("generated_files", models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{dest}})).Error)
	require.NoError(t, log.ReconcileDeleteIntents(context.Background(), opID, nil))

	require.NoError(t, log.ReconcileDeleteIntents(context.Background(), "", nil), "empty op is a no-op")
	require.Error(t, log.ReconcileDeleteIntents(context.Background(), "abc", nil), "unparsable id")
	require.Error(t, log.ReconcileDeleteIntents(context.Background(), "99999999", nil), "missing row")
	require.NoError(t, (noOpRevertLog{}).ReconcileDeleteIntents(context.Background(), opID, nil), "noop reconcile")
}

// --- Miss tests for revert_log.go ---
// Focuses on: dbRevertLog.Begin, CaptureSnapshot, Complete error paths,
// noOpRevertLog, NewRevertLogFromConfig, readNFOSnapshot, determineOperationType,
// buildGeneratedFilesJSON

func TestMiss_dbRevertLog_CaptureSnapshot_FindCases(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"find_error", fmt.Errorf("db error")},
		{"find_nil", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mockRepo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
			log := NewDBRevertLog(mockRepo, nil, "job1", nil, nil, nil)
			mockRepo.On("FindByID", mock.Anything, uint(1)).Return(nil, tc.err)
			log.CaptureSnapshot(context.Background(), "1", ApplyCmd{
				Movie: &models.Movie{ID: "TEST"},
				Match: models.FileMatchInfo{Path: "/test/file.mp4"},
			})
		})
	}
}

// w15RevertingRepo commits an independent revert immediately before the selected
// authoritative write: UpdateJournalInTx for completions, or the existing guarded
// UpdateNonJournalFields for CaptureSnapshot. Both see the winning fresh row.
type w15RevertingRepo struct {
	database.BatchFileOperationRepositoryInterface
	once            sync.Once
	flipErr         error
	authoritative   *models.BatchFileOperation
	revertOnJournal bool
}

func (w *w15RevertingRepo) revertBeforeWrite(ctx context.Context, id uint) error {
	w.once.Do(func() {
		w.flipErr = w.BatchFileOperationRepositoryInterface.UpdateRevertStatus(ctx, id, models.RevertStatusReverted)
		if w.flipErr == nil {
			w.authoritative, w.flipErr = w.BatchFileOperationRepositoryInterface.FindByID(ctx, id)
		}
	})
	return w.flipErr
}

func (w *w15RevertingRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	if w.revertOnJournal {
		if err := w.revertBeforeWrite(ctx, id); err != nil {
			return err
		}
	}
	return w.BatchFileOperationRepositoryInterface.UpdateJournalInTx(ctx, id, fn)
}

func (w *w15RevertingRepo) UpdateNonJournalFields(ctx context.Context, op *models.BatchFileOperation) error {
	if !w.revertOnJournal {
		if err := w.revertBeforeWrite(ctx, op.ID); err != nil {
			return err
		}
	}
	return w.BatchFileOperationRepositoryInterface.UpdateNonJournalFields(ctx, op)
}

// newW15RevertLog builds a dbRevertLog over the real sqlite-backed repository
// wrapped in the reverting seam (same shape as the wave-10 recording seam).
func newW15RevertLog(t *testing.T) (*dbRevertLog, *w15RevertingRepo) {
	t.Helper()
	rl, _ := newTestDBRevertLog(t)
	dbLog, ok := rl.(*dbRevertLog)
	require.True(t, ok, "test helper builds the db-backed revert log")
	rec := &w15RevertingRepo{BatchFileOperationRepositoryInterface: dbLog.repo}
	dbLog.repo = rec
	return dbLog, rec
}

func w15Begin(t *testing.T, rl RevertLog, movieID string) OperationID {
	t.Helper()
	opID, err := rl.Begin(context.Background(), ApplyCmd{
		Movie:    &models.Movie{ID: movieID, Title: movieID},
		Match:    models.FileMatchInfo{Path: "/src/" + movieID + ".mp4", MovieID: movieID},
		Organize: OrganizeOptions{MoveFiles: true},
		DestPath: "/dst/" + movieID,
	})
	require.NoError(t, err)
	require.NotEmpty(t, opID)
	return opID
}

func w15Row(t *testing.T, repo database.BatchFileOperationRepositoryInterface, opID OperationID) *models.BatchFileOperation {
	t.Helper()
	recordID, err := strconv.ParseUint(opID, 10, 64)
	require.NoError(t, err)
	row, err := repo.FindByID(context.Background(), uint(recordID))
	require.NoError(t, err)
	require.NotNil(t, row)
	return row
}

// Complete with a result: the concurrent revert keeps the row reverted while
// the incoming journal and all completion columns are refused together.
func TestW15CompleteKeepsConcurrentRevert(t *testing.T) {
	rl, rec := newW15RevertLog(t)
	ctx := context.Background()
	opID := w15Begin(t, rl, "W15-R1")
	require.NoError(t, rl.RecordReplacement(ctx, opID, "/dst/W15-R1/poster.jpg", "/dst/W15-R1/poster.jpg.dlbak.1"))

	rec.revertOnJournal = true
	require.ErrorContains(t, rl.Complete(ctx, opID, &ApplyResult{
		Movie:          &models.Movie{ID: "W15-R1"},
		NFOPath:        "/dst/W15-R1/lib/W15-R1.nfo",
		DownloadPaths:  []string{"/dst/W15-R1/lib/W15-R1-poster.jpg"},
		OrganizeResult: &organizer.OrganizeResult{NewPath: "/dst/W15-R1/lib/W15-R1.mp4", FolderPath: "/dst/W15-R1/lib"},
	}), "admitted to Undo or is terminal")

	row := w15Row(t, rec, opID)
	require.NotNil(t, rec.authoritative)
	require.Equal(t, rec.authoritative, row, "refusal preserves every concurrent-revert field and timestamp")
	require.Equal(t, models.RevertStatusReverted, row.RevertStatus,
		"the concurrent revert is never clobbered back to live by the completion")
	require.NotNil(t, row.RevertedAt, "the revert stamp survives")
	require.Empty(t, row.NewPath, "stale completion columns must not persist")

	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Len(t, gf.Replacements, 1, "the previously armed journal remains unchanged")
	require.Empty(t, gf.Delete, "refused completion cannot publish incoming inverse work")
}

// CompleteFailed with a result keeps the same posture: reverted stays
// authoritative and all partial-failure columns are refused.
func TestW15CompleteFailedKeepsConcurrentRevert(t *testing.T) {
	rl, rec := newW15RevertLog(t)
	ctx := context.Background()
	opID := w15Begin(t, rl, "W15-F1")

	rec.revertOnJournal = true
	require.ErrorContains(t, rl.CompleteFailed(ctx, opID, &ApplyResult{
		Movie:          &models.Movie{ID: "W15-F1"},
		NFOPath:        "/dst/W15-F1/lib/W15-F1.nfo",
		OrganizeResult: &organizer.OrganizeResult{NewPath: "/dst/W15-F1/lib/W15-F1.mp4"},
	}), "admitted to Undo or is terminal")

	row := w15Row(t, rec, opID)
	require.NotNil(t, rec.authoritative)
	require.Equal(t, rec.authoritative, row, "refusal preserves every concurrent-revert field and timestamp")
	require.Equal(t, models.RevertStatusReverted, row.RevertStatus,
		"CompleteFailed's Failed mark never flips a concurrently reverted row back")
	require.NotNil(t, row.RevertedAt)
	require.Empty(t, row.NewPath, "stale partial-failure columns must not persist")
}

// Complete with a nil result (the plain failure mark) never resurrects a
// concurrently reverted row as failed.
func TestW15CompleteNilResultKeepsConcurrentRevert(t *testing.T) {
	rl, rec := newW15RevertLog(t)
	ctx := context.Background()
	opID := w15Begin(t, rl, "W15-N1")

	rec.revertOnJournal = true
	require.ErrorContains(t, rl.Complete(ctx, opID, nil), "admitted to Undo or is terminal")

	row := w15Row(t, rec, opID)
	require.NotNil(t, rec.authoritative)
	require.Equal(t, rec.authoritative, row, "refusal preserves every concurrent-revert field and timestamp")
	require.Equal(t, models.RevertStatusReverted, row.RevertStatus,
		"the failed mark is suppressed, not clobbering the revert")
	require.NotNil(t, row.RevertedAt)
}

// CompleteFailed with a nil result: same suppression through the same seam.
func TestW15CompleteFailedNilResultKeepsConcurrentRevert(t *testing.T) {
	rl, rec := newW15RevertLog(t)
	ctx := context.Background()
	opID := w15Begin(t, rl, "W15-N2")

	rec.revertOnJournal = true
	require.ErrorContains(t, rl.CompleteFailed(ctx, opID, nil), "admitted to Undo or is terminal")

	row := w15Row(t, rec, opID)
	require.NotNil(t, rec.authoritative)
	require.Equal(t, rec.authoritative, row, "refusal preserves every concurrent-revert field and timestamp")
	require.Equal(t, models.RevertStatusReverted, row.RevertStatus)
	require.NotNil(t, row.RevertedAt)
}

// CaptureSnapshot has no error return, but its stale snapshot columns are
// refused and the complete concurrent-revert row remains unchanged.
func TestW15CaptureSnapshotKeepsConcurrentRevert(t *testing.T) {
	rl, rec := newW15RevertLog(t)
	ctx := context.Background()
	opID := w15Begin(t, rl, "W15-SNAP")

	rl.CaptureSnapshot(ctx, opID, ApplyCmd{
		Movie: &models.Movie{ID: "W15-SNAP", Title: "W15-SNAP"},
		Match: models.FileMatchInfo{Path: "/src/W15-SNAP.mp4", MovieID: "W15-SNAP"},
	})

	row := w15Row(t, rec, opID)
	require.NotNil(t, rec.authoritative)
	require.Equal(t, rec.authoritative, row, "refusal preserves every concurrent-revert field and timestamp")
	require.Equal(t, models.RevertStatusReverted, row.RevertStatus,
		"the snapshot write never resurrects the concurrently reverted row")
	require.NotNil(t, row.RevertedAt)
	// OriginalDirPath is filepath.Dir-derived from the source path, so its
	// separator spelling follows the host OS — compare slash-normalized (the
	// wave-13 w7/r6 alignment pattern) instead of a literal "/src".
	require.Equal(t, filepath.ToSlash("/src"), filepath.ToSlash(row.OriginalDirPath),
		"the original source directory remains unchanged")
}

// TestRevertLog_PartialPublishOwner_RevertDragsNoForeignBytes is the PR #241
// P1 revert-level regression (codex: the partial-published owner's journal
// must be authored so the revert path never drags another claimant's bytes):
// a primed force-mode owner cross-device-PUBLISHES the shared destination
// but its source cleanup fails (ambiguous error, both files retained). The
// claim SETTLES, so the blocked waiter resolves to its authorized-skip
// verdict and publishes NOTHING. Then, through the REAL sqlite revert log
// and history reverter:
//
//  1. the waiter's journal carries no primary-move record (the existing #241
//     P1 duplicate-skip rule) — reverting it moves nothing;
//  2. the failed owner's row still names the SHARED destination, but that
//     destination byte-provably belongs to the owner, so its revert refuses
//     while the retained source copy occupies the original path (both kept,
//     per the #234 ambiguous-failure invariant) and, once the operator has
//     cleared the retained copy, restores the OWNER's OWN bytes — never a
//     promoted claimant's, because with the settled claim none was promoted.
func TestRevertLog_PartialPublishOwner_RevertDragsNoForeignBytes(t *testing.T) {
	_, repo, base, rl := newW241Harness(t)
	ctx := context.Background()

	require.NoError(t, base.MkdirAll("/in", 0o755))
	require.NoError(t, afero.WriteFile(base, "/in/A.mkv", []byte("a-bytes"), 0o644))
	require.NoError(t, afero.WriteFile(base, "/in/B.mkv", []byte("b-bytes"), 0o644))
	src := "/in/A.mkv"
	dst := filepath.FromSlash(w241Target)
	var removeFailed atomic.Bool
	poison := &hookFS{
		Fs: base,
		onRename: func(oldname, newname string) error {
			if filepath.Clean(oldname) == filepath.Clean(src) && filepath.Clean(newname) == filepath.Clean(dst) {
				return &os.LinkError{Op: "rename", Old: oldname, New: newname, Err: syscall.EXDEV}
			}
			return base.Rename(oldname, newname)
		},
		onRemove: func(name string) error {
			if info, err := base.Stat(name); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
				if removeFailed.CompareAndSwap(false, true) {
					return &os.PathError{Op: "remove", Path: name, Err: syscall.EPERM}
				}
			}
			return base.Remove(name)
		},
	}
	org := organizer.NewOrganizer(poison, &organizer.Config{
		FolderFormat:  "shared",
		FileFormat:    "shared",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeOrganize,
	}, nil, nil)
	tracker := organizer.NewDuplicateTracker(false)
	tracker.PrimeBatch([]organizer.DuplicatePriming{
		{SourcePath: "/in/A.mkv", TargetPath: w241Target, WillMove: true},
		{SourcePath: "/in/B.mkv", TargetPath: w241Target, WillMove: true},
	})
	ppCmd := func(movieID, src, name string) organizer.OrganizeCmd {
		return organizer.OrganizeCmd{
			Match:            models.FileMatchInfo{MovieID: movieID, Path: src, Name: name, Extension: ".mkv"},
			Movie:            &models.Movie{ID: movieID},
			DestDir:          "/dest",
			MoveFiles:        true,
			ForceUpdate:      true,
			DuplicateTracker: tracker,
		}
	}

	// The owner's cross-device move publishes the destination, then wedges on
	// the verified source cleanup — the typed partial-publish ambiguity.
	resA, errA := org.Organize(ctx, ppCmd("ABC-100", "/in/A.mkv", "A.mkv"))
	require.Error(t, errA)
	require.True(t, removeFailed.Load(), "the wedge really fired at the post-publish source removal")
	require.NotNil(t, resA)
	require.Equal(t, w241Target, filepath.ToSlash(resA.NewPath))
	require.False(t, resA.Moved)

	// The waiter observes the SETTLED claim and keeps its authorized-skip
	// verdict — the pre-fix release would have promoted it onto the published
	// destination, overwriting the owner's bytes.
	resB, errB := org.Organize(ctx, ppCmd("ABC-200", "/in/B.mkv", "B.mkv"))
	require.NoError(t, errB)
	require.True(t, resB.DuplicateSkipped)
	require.False(t, resB.Moved)
	require.Len(t, resB.Warnings, 1)

	opA := w241Begin(t, rl, "ABC-100", "/in/A.mkv")
	opB := w241Begin(t, rl, "ABC-200", "/in/B.mkv")
	require.NoError(t, rl.CompleteFailed(ctx, opA, &ApplyResult{Movie: &models.Movie{ID: "ABC-100"}, OrganizeResult: resA}))
	require.NoError(t, rl.Complete(ctx, opB, &ApplyResult{Movie: &models.Movie{ID: "ABC-200"}, OrganizeResult: resB}))

	// Authored consistently: the failed owner's row still names the shared
	// destination it published (revertable), the skipped waiter's row names
	// no primary move at all.
	rowA := w241Row(t, repo, opA)
	require.Equal(t, w241Target, filepath.ToSlash(rowA.NewPath))
	require.Equal(t, models.RevertStatusFailed, rowA.RevertStatus)
	rowB := w241Row(t, repo, opB)
	require.Empty(t, rowB.NewPath, "the authorized-skip waiter journals no primary-move record")
	require.Equal(t, models.RevertStatusNoOp, rowB.RevertStatus,
		"codex P2 (PR #241 F2): the skip finalizes completed-noop, never reverting against an empty anchor")

	reverter := history.NewReverter(poison, repo)

	// 1) Reverting the WAITER: its completed-noop row (codex P2, PR #241 F2)
	// never enters revert selection — nothing moves anywhere, no outcome, and
	// no anchor "" probe.
	rb, err := reverter.RevertScrape(ctx, "job-w241", "ABC-200")
	require.NoError(t, err)
	assert.Empty(t, rb.Outcomes, "the waiter's revert must never treat the shared destination as movable")
	assert.Zero(t, rb.Total)
	targetBytes, err := afero.ReadFile(base, filepath.FromSlash(w241Target))
	require.NoError(t, err)
	assert.Equal(t, []byte("a-bytes"), targetBytes, "the shared destination still holds the OWNER's published bytes")
	assertFileContent(t, base, "/in/B.mkv", []byte("b-bytes"))

	// 2) Reverting the failed OWNER while its retained source copy still
	// occupies the original path: the move-back refuses the occupied original
	// path — BOTH copies stay byte-intact (the #234 ambiguous-failure
	// invariant), no foreign-byte drag is possible.
	rb, err = reverter.RevertScrape(ctx, "job-w241", "ABC-100")
	require.NoError(t, err)
	require.Len(t, rb.Outcomes, 1)
	assert.NotEqual(t, models.RevertOutcomeReverted, rb.Outcomes[0].Outcome,
		"the revert refuses while the retained source copy occupies the original path")
	targetBytes, err = afero.ReadFile(base, filepath.FromSlash(w241Target))
	require.NoError(t, err)
	assert.Equal(t, []byte("a-bytes"), targetBytes)
	assertFileContent(t, base, "/in/A.mkv", []byte("a-bytes"))
	assertFileContent(t, base, "/in/B.mkv", []byte("b-bytes"))

	// 3) After the operator clears the retained duplicate source copy, the
	// failed owner's revert restores the OWNER'S OWN published bytes onto its
	// own source path — the exact outcome a clean move's revert produces.
	require.NoError(t, base.Remove("/in/A.mkv"))
	rb, err = reverter.RevertScrape(ctx, "job-w241", "ABC-100")
	require.NoError(t, err)
	require.Len(t, rb.Outcomes, 1)
	require.Equal(t, models.RevertOutcomeReverted, rb.Outcomes[0].Outcome)
	assertFileContent(t, base, "/in/A.mkv", []byte("a-bytes"), "only the owner's own bytes return to its own source path")
	exists, err := afero.Exists(base, filepath.FromSlash(w241Target))
	require.NoError(t, err)
	assert.False(t, exists, "the shared destination is vacated by the owner's own revert")
	assertFileContent(t, base, "/in/B.mkv", []byte("b-bytes"), "no one's bytes ever landed on the waiter's source path")
}

func assertFileContent(t *testing.T, fs afero.Fs, path string, want []byte, msgAndArgs ...any) {
	t.Helper()
	got, err := afero.ReadFile(fs, filepath.FromSlash(path))
	require.NoError(t, err)
	assert.Equal(t, want, got, msgAndArgs...)
}

// The no-op log accepts the mark silently (no durable store — the same
// no-op contract as its sibling mutators).
func TestNoOpRevertLog_MarkReplacementRestorePendingW19(t *testing.T) {
	l := NewRevertLogFromConfig(nil, NewRevertLogConfig(true, nil), "j", nil, nil, nil)
	require.NoError(t, l.MarkReplacementRestorePending(context.Background(), "1", "/d", "/b"))
}

func TestRevertLog_MarkReplacementRestorePendingKindW21_CleanPersistsLegacyBlobShape(t *testing.T) {
	db, repo, rl := newP3RecorderHarness(t, ":memory:")
	defer func() { _ = db.Close() }()
	ctx := context.Background()

	opID := beginP3Op(t, rl, "W21-MARK-CLEAN")
	dest := "/dst/W21-MARK-CLEAN/poster.jpg"
	backup := dest + ".dlbak.0123456789abcdef"
	require.NoError(t, rl.RecordReplacement(ctx, opID, dest, backup))

	require.NoError(t, rl.MarkReplacementRestorePendingKind(ctx, opID, dest, backup, models.RestorePendingKindClean))

	gf := p3Ledger(t, repo, opID)
	require.Len(t, gf.Replacements, 1, "the entry stays journaled — it converts, not retracts")
	require.True(t, gf.Replacements[0].RestorePending)
	require.Equal(t, models.RestorePendingKindClean, gf.Replacements[0].PendingKind())

	row, err := repo.FindByID(ctx, uintFromOpID(t, opID))
	require.NoError(t, err)
	require.Contains(t, row.GeneratedFiles, `"restore_pending":true`)
	require.NotContains(t, row.GeneratedFiles, "restore_pending_kind",
		"the clean kind never materializes (omitempty) — wave-18 blob parity")

	// Idempotent: the identical re-mark is a no-change merge, still nil.
	require.NoError(t, rl.MarkReplacementRestorePendingKind(ctx, opID, dest, backup, models.RestorePendingKindClean))
	require.Len(t, p3Ledger(t, repo, opID).Replacements, 1)

	// Missing entry: tolerated (idempotent), exactly like the refusal mark.
	require.NoError(t, rl.MarkReplacementRestorePendingKind(ctx, opID, dest+"/other", backup+".other", models.RestorePendingKindClean))
	require.Len(t, p3Ledger(t, repo, opID).Replacements, 1, "unmatched marks leave the ledger untouched")
}

// Unknown kinds are rejected before any transaction opens; validation errors
// keep the wave-19 shapes (empty/unparsable/zero opID, missing row).
func TestRevertLog_MarkReplacementRestorePendingKindW21_ErrorLegs(t *testing.T) {
	db, repo, rl := newP3RecorderHarness(t, ":memory:")
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	dest := "/dst/W21-MARK-ERR/poster.jpg"
	backup := dest + ".dlbak.0123456789abcdef"

	require.Error(t, rl.MarkReplacementRestorePendingKind(ctx, "1", dest, backup, "future-kind"),
		"unknown kinds are never persisted")
	require.Error(t, rl.MarkReplacementRestorePendingKind(ctx, "", dest, backup, models.RestorePendingKindClean))
	require.Error(t, rl.MarkReplacementRestorePendingKind(ctx, "nan", dest, backup, models.RestorePendingKindRearmRefused))
	require.Error(t, rl.MarkReplacementRestorePendingKind(ctx, "0", dest, backup, models.RestorePendingKindClean))
	require.Error(t, rl.MarkReplacementRestorePendingKind(ctx, "424242", dest, backup, models.RestorePendingKindRearmRefused),
		"missing row surfaces")

	opID := beginP3Op(t, rl, "W21-MARK-ERR")
	require.NoError(t, rl.RecordReplacement(ctx, opID, dest, backup))
	require.Error(t, rl.MarkReplacementRestorePendingKind(ctx, opID, dest, backup, ""),
		"the empty (legacy) selector is not a persistence kind")
	gf := p3Ledger(t, repo, opID)
	require.False(t, gf.Replacements[0].RestorePending, "rejected kinds mutate nothing")
}

// The no-op log accepts the kind-carrying mark silently (same no-op contract
// as its sibling mutators).
func TestNoOpRevertLog_MarkReplacementRestorePendingKindW21(t *testing.T) {
	l := NewRevertLogFromConfig(nil, NewRevertLogConfig(true, nil), "j", nil, nil, nil)
	require.NoError(t, l.MarkReplacementRestorePendingKind(context.Background(), "1", "/d", "/b", models.RestorePendingKindClean))
}

// newW241PrePublishRig builds the shared #241 batch-2 F1 rig: a REAL sqlite
// revert log + apply orchestrators over ONE memfs, a duplicate tracker primed
// with two moving claimants of w241Target, and both source files present.
func newW241PrePublishRig(t *testing.T) (repo *database.BatchFileOperationRepository, fs afero.Fs, tracker *organizer.DuplicateTracker, orchFor func() *applyOrchImpl, cmdFor func(movieID, src, name string) ApplyCmd) {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo = database.NewBatchFileOperationRepository(db)
	fs = afero.NewMemMapFs()
	rl := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "job-w241", fs, nil, nil)

	require.NoError(t, fs.MkdirAll("/in", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/in/A.mkv", []byte("a-bytes"), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/in/B.mkv", []byte("b-bytes"), 0o644))

	org := organizer.NewOrganizer(fs, &organizer.Config{
		FolderFormat:  "shared",
		FileFormat:    "shared",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeOrganize,
	}, nil, nil)
	tracker = organizer.NewDuplicateTracker(false)
	tracker.PrimeBatch([]organizer.DuplicatePriming{
		{SourcePath: "/in/A.mkv", TargetPath: w241Target, WillMove: true},
		{SourcePath: "/in/B.mkv", TargetPath: w241Target, WillMove: true},
	})
	orchFor = func() *applyOrchImpl {
		return &applyOrchImpl{fs: fs, organizer: org, revertLog: rl, nfoGen: &stubNFOGen{}}
	}
	cmdFor = func(movieID, src, name string) ApplyCmd {
		return ApplyCmd{
			Movie:    &models.Movie{ID: movieID, Title: movieID + " Title"},
			Match:    models.FileMatchInfo{MovieID: movieID, Path: src, Name: name, Extension: ".mkv"},
			DestPath: "/dest",
			Organize: OrganizeOptions{MoveFiles: true, ForceUpdate: true, DuplicateTracker: tracker},
		}
	}
	return repo, fs, tracker, orchFor, cmdFor
}

// TestNoopJournal_ClassifierBoundary pins the no-mutation classifier's
// boundary: a nil ApplyResult (no partial state exists at all) reports
// false, as do partial-publish-shaped failures that must stay kept-revertable.
func TestNoopJournal_ClassifierBoundary(t *testing.T) {
	assert.False(t, noopJournal(nil))
	assert.False(t, noopJournal(&ApplyResult{OrganizeResult: &organizer.OrganizeResult{NewPath: w241Target}}))
	assert.True(t, noopJournal(&ApplyResult{PrePublication: true}))
	assert.True(t, noopJournal(&ApplyResult{OrganizeResult: &organizer.OrganizeResult{PrePublication: true}}))
	assert.True(t, noopJournal(&ApplyResult{OrganizeResult: &organizer.OrganizeResult{DuplicateSkipped: true}}))
}

func mustReadW241(t *testing.T, fs afero.Fs, path string) []byte {
	t.Helper()
	data, err := afero.ReadFile(fs, filepath.FromSlash(path))
	require.NoError(t, err)
	return data
}

// TestDBRevertLog_Begin_FenceRejectionYieldsNoOperationID pins the contract
// on the stubbed seam: a fence-rejected pre-record aborts Begin before any
// operation identity exists.
func TestDBRevertLog_Begin_FenceRejectionYieldsNoOperationID(t *testing.T) {
	rl := NewDBRevertLog(&hookJournalRepo{
		onCreate: func(context.Context, *models.BatchFileOperation) error {
			return database.ErrJobPruning
		},
	}, NewRevertLogConfig(true, nil), "job-w248", afero.NewMemMapFs(), nil, nil)
	opID, err := rl.Begin(context.Background(), ApplyCmd{
		Movie:    &models.Movie{ID: "W248-001", Title: "Fence"},
		Match:    models.FileMatchInfo{Path: "/src/W248-001.mp4", MovieID: "W248-001"},
		Organize: OrganizeOptions{MoveFiles: true},
	})
	require.ErrorIs(t, err, database.ErrJobPruning)
	assert.Empty(t, opID, "a fenced Begin must mint no operation identity — apply aborts before mutations")
}

// P3 recorder slice: the downloader's ReplacementRecorder seam is backed by
// real DB rows here — incremental ledger, parallel append safety, per-
// destination sequence persistence across reopen, ledger merge on Complete,
// and the orchestrator's arming gate.

func newP3RecorderHarness(t *testing.T, dsn string) (*database.DB, *database.BatchFileOperationRepository, RevertLog) {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := database.NewBatchFileOperationRepository(db)
	rl := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "job-p3", afero.NewMemMapFs(), nil, nil)
	return db, repo, rl
}

func beginP3Op(t *testing.T, rl RevertLog, movieID string) OperationID {
	t.Helper()
	opID, err := rl.Begin(context.Background(), ApplyCmd{
		Movie: &models.Movie{ID: movieID},
		Match: models.FileMatchInfo{Path: "/src/" + movieID + ".mkv"},
	})
	require.NoError(t, err)
	require.NotEmpty(t, opID)
	return opID
}

func p3Ledger(t *testing.T, repo *database.BatchFileOperationRepository, opID OperationID) models.GeneratedFilesJSON {
	t.Helper()
	var id uint
	_, err := fmt.Sscanf(opID, "%d", &id)
	require.NoError(t, err)
	row, err := repo.FindByID(context.Background(), id)
	require.NoError(t, err)
	require.NotNil(t, row)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	return gf
}

func TestRevertLog_RecordReplacement_ParallelDownloads_NoLostAppends(t *testing.T) {
	db, repo, rl := newP3RecorderHarness(t, ":memory:")
	defer func() { _ = db.Close() }()
	ctx := context.Background()

	opID := beginP3Op(t, rl, "PAR-900")
	dest := "/dst/PAR-900/poster.jpg"

	const n = 20
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = rl.RecordReplacement(ctx, opID, dest, fmt.Sprintf("%s.dlbak.%02d", dest, i))
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		require.NoError(t, err, "append %d failed", i)
	}

	gf := p3Ledger(t, repo, opID)
	require.Len(t, gf.Replacements, n, "parallel appends must not lose entries")
	seqs := make([]int64, 0, n)
	backups := map[string]bool{}
	for _, rep := range gf.Replacements {
		seqs = append(seqs, rep.DestSeq)
		require.False(t, backups[rep.Backup], "duplicate backup journaled: %s", rep.Backup)
		backups[rep.Backup] = true
	}
	sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })
	for i := 0; i < n; i++ {
		require.Equal(t, int64(i+1), seqs[i], "sequence must be a contiguous 1..N per destination")
	}
}

func TestRevertLog_ReleaseReplacement_RetractsRolledBackEntry(t *testing.T) {
	db, repo, rl := newP3RecorderHarness(t, ":memory:")
	defer func() { _ = db.Close() }()
	ctx := context.Background()

	opID := beginP3Op(t, rl, "REL-001")
	dest := "/dst/REL-001/poster.jpg"
	backup := dest + ".dlbak.x"
	require.NoError(t, rl.RecordReplacement(ctx, opID, dest, backup))
	require.Len(t, p3Ledger(t, repo, opID).Replacements, 1)

	require.NoError(t, rl.ReleaseReplacement(ctx, opID, dest, backup))
	require.Empty(t, p3Ledger(t, repo, opID).Replacements,
		"rolled-back entry retracted — the row must not point at a consumed backup")

	// Idempotent: a second release of the same entry is a no-op.
	require.NoError(t, rl.ReleaseReplacement(ctx, opID, dest, backup))

	// Missing rows still surface.
	require.Error(t, rl.ReleaseReplacement(ctx, "999999", dest, backup))
}

func TestRevertLog_ConfirmInstallMarker(t *testing.T) {
	db, repo, rl := newP3RecorderHarness(t, ":memory:")
	defer func() { _ = db.Close() }()
	ctx := context.Background()

	opID := beginP3Op(t, rl, "CNF-001")
	dest := "/dst/CNF-001/poster.jpg"
	backup := dest + ".dlbak.x"
	require.NoError(t, rl.RecordReplacement(ctx, opID, dest, backup))

	gf := p3Ledger(t, repo, opID)
	require.False(t, gf.Replacements[0].Installed, "armed at record — crash window live")

	require.NoError(t, rl.ConfirmReplacement(ctx, opID, dest, backup))
	gf = p3Ledger(t, repo, opID)
	require.True(t, gf.Replacements[0].Installed, "confirmed after the install landed")

	// Idempotent; missing rows surface.
	require.NoError(t, rl.ConfirmReplacement(ctx, opID, dest, backup))
	require.Error(t, rl.ConfirmReplacement(ctx, "424242", dest, backup))
}

// codex P3 R7-3: the orchestrator seeds the organizer's leaf folder as a
// discovery root right after organize, so a nested crash-window backup is
// findable without relying on the walk bound.
func TestRevertLog_SeedRoot_ClosesNestedDiscoveryGap(t *testing.T) {
	db, repo, rl := newP3RecorderHarness(t, ":memory:")
	defer func() { _ = db.Close() }()
	ctx := context.Background()

	opID, err := rl.Begin(ctx, ApplyCmd{
		Movie:    &models.Movie{ID: "DEP-001"},
		Match:    models.FileMatchInfo{Path: "/src/dep.mkv"},
		DestPath: "/out/base",
	})
	require.NoError(t, err)
	db2, ok := rl.(*dbRevertLog)
	require.True(t, ok)
	db2.seedRoot(ctx, opID, "/out/base/A/B/C/D/Movie (2020)")

	gf := p3Ledger(t, repo, opID)
	require.Contains(t, gf.Roots, "/out/base", "Begin-seeded base root kept")
	require.Contains(t, gf.Roots, "/out/base/A/B/C/D/Movie (2020)", "leaf seeded post-organize")

	// Idempotent: no duplicate roots.
	db2.seedRoot(ctx, opID, "/out/base/A/B/C/D/Movie (2020)")
	gf = p3Ledger(t, repo, opID)
	count := 0
	for range gf.Roots {
		count++
	}
	require.Equal(t, 2, count)
}

func newFailUpdateBFORepo(repo database.BatchFileOperationRepositoryInterface, initialErr error) (database.BatchFileOperationRepositoryInterface, *error) {
	failErr := initialErr
	return &hookJournalRepo{
		BatchFileOperationRepositoryInterface: repo,
		onUpdate: func(ctx context.Context, op *models.BatchFileOperation) error {
			if failErr != nil {
				return failErr
			}
			return repo.Update(ctx, op)
		},
		onUpdateNonJournalFields: func(ctx context.Context, op *models.BatchFileOperation) error {
			if failErr != nil {
				return failErr
			}
			return repo.UpdateNonJournalFields(ctx, op)
		},
		onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
			if failErr != nil {
				return failErr
			}
			return repo.UpdateJournalInTx(ctx, id, fn)
		},
	}, &failErr
}

// codex P3 R12-2 gate at the orchestrator: overwrite runs refuse to
// download when the leaf discovery root can't be persisted.
func TestStepDownload_SeedFailureBlocksOverwriteOnly(t *testing.T) {
	db, repo, goodLog := newP3RecorderHarness(t, ":memory:")
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	opID, err := goodLog.Begin(ctx, ApplyCmd{
		Movie:    &models.Movie{ID: "GATE-1"},
		Match:    models.FileMatchInfo{Path: "/src/gate.mkv"},
		DestPath: "/out",
	})
	require.NoError(t, err)

	flaky, flakyErr := newFailUpdateBFORepo(repo, errors.New("outage"))
	broken := NewDBRevertLog(flaky, NewRevertLogConfig(true, nil), "job-x", afero.NewMemMapFs(), nil, nil)
	capture := &capturingDownloader{outcome: &downloader.DownloadOutcome{}}
	o := &applyOrchImpl{downloader: capture, revertLog: broken}
	state := &applyPipelineState{movie: &models.Movie{ID: "GATE-1"}, finalDir: "/out/leaf"}

	// Destructive run + unpersistable seed → refused.
	err = o.stepDownload(ctx, ApplyCmd{Movie: state.movie, Match: models.FileMatchInfo{Path: "/src/gate.mkv"}, Download: true, OverwriteExistingMedia: true}, opID, state, &stepCompletion{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "discovery-root seed")

	// Non-destructive run proceeds despite the seed failure (download is
	// create-only in that mode).
	err = o.stepDownload(ctx, ApplyCmd{Movie: state.movie, Match: models.FileMatchInfo{Path: "/src/gate.mkv"}, Download: true, OverwriteExistingMedia: false}, opID, state, &stepCompletion{})
	require.NoError(t, err)

	// Healthy log passes both modes.
	*flakyErr = nil
	healthy := &applyOrchImpl{downloader: capture, revertLog: goodLog}
	err = healthy.stepDownload(ctx, ApplyCmd{Movie: state.movie, Match: models.FileMatchInfo{Path: "/src/gate.mkv"}, Download: true, OverwriteExistingMedia: true}, opID, state, &stepCompletion{})
	require.NoError(t, err)
}

func TestRevertLog_ErrorLegs(t *testing.T) {
	db, repo, rl := newP3RecorderHarness(t, ":memory:")
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	dest := "/dst/ERR/poster.jpg"

	require.Error(t, rl.RecordReplacement(ctx, "", dest, dest+".b"), "empty opID")
	require.Error(t, rl.RecordReplacement(ctx, "not-a-number", dest, dest+".b"), "unparsable")
	require.Error(t, rl.RecordReplacement(ctx, "424242", dest, dest+".b"), "unmatched row")

	require.Error(t, rl.ReleaseReplacement(ctx, "", dest, dest+".b"))
	require.Error(t, rl.ReleaseReplacement(ctx, "nan", dest, dest+".b"))

	require.Error(t, rl.ConfirmReplacement(ctx, "", dest, dest+".b"))
	require.Error(t, rl.ConfirmReplacement(ctx, "nan", dest, dest+".b"))

	dbl := rl.(*dbRevertLog)
	require.NoError(t, dbl.seedRoot(ctx, "", "/x"))
	require.NoError(t, dbl.seedRoot(ctx, "nan", "/x"))
	require.NoError(t, dbl.seedRoot(ctx, "0", "/x")) // recordID 0 → early nil
	require.NoError(t, dbl.seedRoot(ctx, "424242", ""))
	require.Error(t, dbl.seedRoot(ctx, "424242", "/x"), "missing row surfaces")

	// Malformed persisted ledger bodies surface on the mutators.
	opID := beginP3Op(t, rl, "ERR-001")
	row, err := repo.FindByID(ctx, uintFromOpID(t, opID))
	require.NoError(t, err)
	row.GeneratedFiles = `{"replacements":definitely-not-json`
	require.NoError(t, repo.Update(ctx, row))
	require.Error(t, rl.RecordReplacement(ctx, opID, dest, dest+".b"))
	require.Error(t, rl.ReleaseReplacement(ctx, opID, dest, dest+".b"))
	require.Error(t, rl.ConfirmReplacement(ctx, opID, dest, dest+".b"))
}

func uintFromOpID(t *testing.T, opID OperationID) uint {
	t.Helper()
	var id uint
	_, err := fmt.Sscanf(opID, "%d", &id)
	require.NoError(t, err)
	return id
}

// CaptureSnapshot's defensive legs run without panicking on every row state.
func TestCaptureSnapshot_ErrorLegs(t *testing.T) {
	db, repo, rl := newP3RecorderHarness(t, ":memory:")
	defer func() { _ = db.Close() }()
	ctx := context.Background()

	cmd := ApplyCmd{
		Movie: &models.Movie{ID: "CS-001"},
		Match: models.FileMatchInfo{Path: "/src/cs.mkv"},
	}
	// Empty opID, malformed opID, missing row, healthy row.
	rl.CaptureSnapshot(ctx, "", cmd)
	rl.CaptureSnapshot(ctx, "not-a-number", cmd)
	rl.CaptureSnapshot(ctx, "31337", cmd)
	opID := beginP3Op(t, rl, "CS-001")
	rl.CaptureSnapshot(ctx, opID, cmd)
	row, err := repo.FindByID(ctx, uintFromOpID(t, opID))
	require.NoError(t, err)
	require.NotNil(t, row)
}

// Repo FindByID failures surface on every mutator; non-numeric/missing rows too.
func TestRevertLog_RepoFailureLegs(t *testing.T) {
	db, repo, rl := newP3RecorderHarness(t, ":memory:")
	defer func() { _ = db.Close() }()
	ctx := context.Background()

	opID := beginP3Op(t, rl, "FL-001")
	dest := "/dst/FL/poster.jpg"
	require.NoError(t, rl.RecordReplacement(ctx, opID, dest, dest+".b"))

	flaky, _ := newFailUpdateBFORepo(repo, errors.New("find wedged"))
	broken := NewDBRevertLog(flaky, NewRevertLogConfig(true, nil), "job-x", afero.NewMemMapFs(), nil, nil)
	opIDStr := opID

	require.Error(t, broken.RecordReplacement(ctx, opIDStr, dest, dest+".c"))
	require.Error(t, broken.ReleaseReplacement(ctx, opIDStr, dest, dest+".b"))
	require.Error(t, broken.ConfirmReplacement(ctx, opIDStr, dest, dest+".b"))
	require.Error(t, broken.(*dbRevertLog).seedRoot(ctx, opIDStr, "/out/z"))

	// nextDestSequence on a repo whose destination scan fails.
	flaky2 := &hookJournalRepo{
		BatchFileOperationRepositoryInterface: repo,
		onFindOperationsByDestination: func(context.Context, string) ([]models.BatchFileOperation, error) {
			return nil, errors.New("scan wedged")
		},
	}
	broken2 := NewDBRevertLog(flaky2, NewRevertLogConfig(true, nil), "job-x", afero.NewMemMapFs(), nil, nil)
	require.Error(t, broken2.RecordReplacement(ctx, opIDStr, dest, dest+".d"))
}

// All no-op log method legs directly.
func TestNoOpRevertLog_AllMethodsNoPanic(t *testing.T) {
	ctx := context.Background()
	l := NewRevertLogFromConfig(nil, NewRevertLogConfig(true, nil), "j", afero.NewMemMapFs(), nil, nil)

	op, err := l.Begin(ctx, ApplyCmd{})
	require.NoError(t, err)
	require.Empty(t, op)
	l.CaptureSnapshot(ctx, "", ApplyCmd{})
	require.NoError(t, l.Complete(ctx, "", nil))
	require.NoError(t, l.CompleteFailed(ctx, "", nil))
	require.NoError(t, l.RecordReplacement(ctx, "", "d", "b"))
	require.NoError(t, l.ReleaseReplacement(ctx, "", "d", "b"))
	require.NoError(t, l.ConfirmReplacement(ctx, "", "d", "b"))
	require.Nil(t, replacementRecorder(l), "no-op never arms")
}

// Begin with a nil movie no-ops.
func TestBegin_NilMovieReturnsEmptyID(t *testing.T) {
	db, _, rl := newP3RecorderHarness(t, ":memory:")
	defer func() { _ = db.Close() }()
	op, err := rl.Begin(context.Background(), ApplyCmd{})
	require.NoError(t, err)
	require.Empty(t, op)
}

func TestCompleteFailedAcceptsRepositoryNilRecordWithoutMutation(t *testing.T) {
	for _, result := range []*ApplyResult{nil, {NFOPath: "/library/movie.nfo"}} {
		t.Run(fmt.Sprintf("partial=%t", result != nil), func(t *testing.T) {
			repo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
			repo.On("FindByID", mock.Anything, uint(42)).Return((*models.BatchFileOperation)(nil), nil).Once()
			fs := afero.NewMemMapFs()
			require.NoError(t, afero.WriteFile(fs, "/library/movie.nfo", []byte("existing metadata"), 0600))
			log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "missing-record", fs, nil, nil)
			require.NoError(t, log.CompleteFailed(context.Background(), "42", result))
			body, err := afero.ReadFile(fs, "/library/movie.nfo")
			require.NoError(t, err)
			require.Equal(t, "existing metadata", string(body))
			repo.AssertNotCalled(t, "UpdateJournalInTx", mock.Anything, mock.Anything, mock.Anything)
			repo.AssertNotCalled(t, "UpdateNonJournalFields", mock.Anything, mock.Anything)
		})
	}
}

func TestPersistNonJournalColumnsPreservesConcurrentRevertStatus(t *testing.T) {
	repo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	row := &models.BatchFileOperation{ID: 42, RevertStatus: models.RevertStatusApplied, GeneratedFiles: `{"delete":["/library/movie.nfo"]}`, NFOPath: "/library/movie.nfo"}
	before := *row
	repo.On("UpdateNonJournalFields", mock.Anything, row).Return(fmt.Errorf("concurrent completion: %w", database.ErrOperationRowReverted)).Once()
	log := &dbRevertLog{repo: repo}
	require.NoError(t, log.persistNonJournalColumns(context.Background(), "42", row, applyJournalState{raw: row.GeneratedFiles, status: row.RevertStatus}))
	before.RevertStatus = models.RevertStatusReverted
	require.Equal(t, before, *row, "only the in-memory revert status changes; completion payload and journal remain intact")
	repo.AssertNotCalled(t, "Update", mock.Anything, mock.Anything)
	repo.AssertNotCalled(t, "UpdateJournalInTx", mock.Anything, mock.Anything, mock.Anything)
}
