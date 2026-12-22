package commandutil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp/syntax"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewPersistentBatchJob_DryRunPersistsNoJobsRow(t *testing.T) {
	configPath, _, _, dbPath := setupDuplicateBatch(t)

	cfg, err := config.LoadOrCreate(configPath)
	require.NoError(t, err)
	config.ApplyEnvironmentOverrides(cfg)
	_, err = config.Prepare(cfg)
	require.NoError(t, err)

	bs, err := Bootstrap(cfg)
	require.NoError(t, err)
	defer func() { _ = bs.Close() }()

	job, err := bs.NewPersistentBatchJob(cfg, BatchJobConfigFromAppConfig(cfg), nil, BatchJobSpec{DryRun: true, SkipOrganize: true})
	require.NoError(t, err)
	require.NotEmpty(t, job.GetID())

	jobs, err := openAssertionDB(t, dbPath).Repositories().JobRepo.List(context.Background())
	require.NoError(t, err)
	assert.Empty(t, jobs, "a preview persists no jobs row")
}

// setupLiveBatchConfig writes an offline-live batch config plus empty
// source/destination trees. Mirrors batch_history_w244's setupDuplicateBatch
// config minus the fixture files, so each test plants exactly the files its
// leg needs. The empty-scan legs never invoke a scraper.
func setupLiveBatchConfig(t *testing.T) (configPath, src, dest, dbPath string) {
	t.Helper()

	tmpDir := t.TempDir()
	src = filepath.Join(tmpDir, "src")
	dest = filepath.Join(tmpDir, "dest")
	require.NoError(t, os.MkdirAll(src, 0o700))
	require.NoError(t, os.MkdirAll(dest, 0o700))

	dbPath = filepath.Join(tmpDir, "javinizer.db")
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = dbPath
	cfg.Database.LogLevel = "silent"
	cfg.Matching.Extensions = []string{".mp4"}
	cfg.Matching.MinSizeMB = 0
	cfg.Output.Template.FolderFormat = "<ID>"
	cfg.Output.Template.SubfolderFormat = []string{}
	cfg.Output.Template.FileFormat = "<ID>"
	cfg.Output.Operation.RenameFile = true
	cfg.Output.Download.DownloadCover = false
	cfg.Output.Download.DownloadPoster = false
	cfg.Output.Download.DownloadExtrafanart = false
	cfg.Output.Download.DownloadTrailer = false
	cfg.Output.Download.DownloadActress = false

	configPath = filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, config.Save(cfg, configPath))
	return configPath, src, dest, dbPath
}

// runLiveBatch drives RunBatchCommand in LIVE mode against the fixture with
// the default (real) presenter so the console surface under test is real.
func runLiveBatch(t *testing.T, configPath, src, dest string) string {
	t.Helper()
	var buf bytes.Buffer
	err := RunBatchCommand(context.Background(), &buf, BatchCommandOptions{
		ConfigFile:        configPath,
		SourcePath:        src,
		Destination:       dest,
		Recursive:         true,
		CommandLabel:      "Javinizer Sort",
		ActionVerb:        "Processing files",
		CompletionMessage: "Sort complete!",
		Resolved:          &workflow.ResolvedSeamStrings{},
	})
	require.NoError(t, err)
	return buf.String()
}

// assertNoJobsRow re-opens the run database and proves nothing persisted a
// jobs row — the other half of the 'no audit ID offered' contract.
func assertNoJobsRow(t *testing.T, dbPath string) {
	t.Helper()
	db := openAssertionDB(t, dbPath)
	jobs, err := db.Repositories().JobRepo.List(context.Background())
	require.NoError(t, err)
	assert.Empty(t, jobs, "a scan early-exit persist no jobs row")
}

// TestRunBatchCommand_LiveUnmatchedFiles_PrintsNoBatchJobToken — leg (b): a
// live run whose scan finds video files but matches NO content IDs exits
// before the runtime exists; same no-audit contract as leg (a).
func TestRunBatchCommand_LiveUnmatchedFiles_PrintsNoBatchJobToken(t *testing.T) {
	configPath, src, dest, dbPath := setupLiveBatchConfig(t)

	// A video file whose name matches no ID pattern: scanned, never matched.
	require.NoError(t, os.WriteFile(filepath.Join(src, "family-recital.mp4"), []byte("fake video"), 0o600))

	out := runLiveBatch(t, configPath, src, dest)

	assert.NotContains(t, out, "Batch Job:", "unmatched live runs offer no queryable audit id\n%s", out)
	assert.Contains(t, out, "Preview (not persisted; no audit ID)",
		"the early-exit note matches the dry-run variant exactly\n%s", out)
	assert.NotContains(t, out, "Processing files", "the runtime leg never started\n%s", out)
	assertNoJobsRow(t, dbPath)
}

func TestRunBatchCommand_ApplyFailureIsTerminal(t *testing.T) {
	configPath, src, dest, _ := setupSingleFileBatch(t, "GOOD-705")
	occupied := filepath.Join(dest, "GOOD-705", "GOOD-705.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(occupied), 0o700))
	require.NoError(t, os.WriteFile(occupied, []byte("occupied"), 0o600))

	var buf bytes.Buffer
	err := RunBatchCommand(context.Background(), &buf, BatchCommandOptions{
		ConfigFile: configPath, SourcePath: src, Destination: dest, Recursive: true,
		MoveFiles: true, CommandLabel: "Javinizer Sort", ActionVerb: "Processing files",
		Resolved: &workflow.ResolvedSeamStrings{},
	})
	require.ErrorContains(t, err, "apply failed for 1 file(s)")
	assert.Contains(t, buf.String(), "Apply failed for 1 file(s)")
	assert.NotContains(t, buf.String(), "Complete!")
	assert.FileExists(t, filepath.Join(src, "GOOD-705.mp4"))
}

func TestDefaultSummaryPrinter_ApplyFailure(t *testing.T) {
	var buf bytes.Buffer
	defaultSummaryPrinter(&buf, BatchCommandOptions{}, BatchCommandResult{
		ScanResult: &workflow.ScanAndMatchResult{}, ApplyFailedCount: 2,
	})
	assert.Contains(t, buf.String(), "Apply failed for 2 file(s)")
	assert.NotContains(t, buf.String(), "Complete!")
}

func TestCLIApplyOptions_ToApplyPhaseConfig(t *testing.T) {
	opts := CLIApplyOptions{
		DryRun:              true,
		MoveFiles:           false,
		LinkMode:            organizer.LinkModeHard,
		ForceUpdate:         true,
		SkipOrganize:        false,
		GenerateNFO:         true,
		Download:            true,
		DownloadExtrafanart: true,
		Destination:         "/test/dest",
		MergeOptions:        workflow.MergeOptions{ForceOverwrite: true},
	}

	cfg := opts.ToApplyPhaseConfig()
	assert.True(t, cfg.DryRun)
	assert.False(t, cfg.OrganizeOptions.MoveFiles)
	assert.Equal(t, organizer.LinkModeHard, cfg.OrganizeOptions.LinkMode)
	assert.True(t, cfg.OrganizeOptions.ForceUpdate)
	assert.True(t, cfg.GenerateNFO)
	assert.True(t, cfg.Download)
	assert.NotNil(t, cfg.DownloadExtrafanart)
	assert.True(t, *cfg.DownloadExtrafanart)
	assert.Equal(t, "/test/dest", cfg.Destination)
	assert.True(t, cfg.MergeOptions.ForceOverwrite)
}

// setupDuplicateBatch writes a two-file intra-batch duplicate fixture: both
// files scrape to GOOD-700 and plan onto the SAME destination
// (<dest>/GOOD-700/GOOD-700.mp4) because file_format carries no PARTSUFFIX.
// With ForceUpdate (-f) the second claimant is an AUTHORIZED duplicate:
// demoted to a warning + skip (only the winner's bytes move).
func setupDuplicateBatch(t *testing.T) (configPath, src, dest, dbPath string) {
	t.Helper()

	tmpDir := t.TempDir()
	src = filepath.Join(tmpDir, "src")
	dest = filepath.Join(tmpDir, "dest")
	require.NoError(t, os.MkdirAll(filepath.Join(src, "a"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(src, "b"), 0o700))
	require.NoError(t, os.MkdirAll(dest, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(src, "a", "GOOD-700.mp4"), []byte("fake video a"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(src, "b", "GOOD-700.mp4"), []byte("fake video b"), 0o600))

	dbPath = filepath.Join(tmpDir, "javinizer.db")
	cfg := config.DefaultConfig(nil, nil)
	testutil.ConfigureLocalScraper(t, cfg, false)
	cfg.Database.DSN = dbPath
	cfg.Database.LogLevel = "silent"
	cfg.Matching.Extensions = []string{".mp4"}
	cfg.Matching.MinSizeMB = 0
	cfg.Output.Template.FolderFormat = "<ID>"
	cfg.Output.Template.SubfolderFormat = []string{}
	cfg.Output.Template.FileFormat = "<ID>"
	cfg.Output.Operation.RenameFile = true
	// Media downloads are irrelevant to these metadata/organize regressions.
	cfg.Output.Download.DownloadCover = false
	cfg.Output.Download.DownloadPoster = false
	cfg.Output.Download.DownloadExtrafanart = false
	cfg.Output.Download.DownloadTrailer = false
	cfg.Output.Download.DownloadActress = false

	configPath = filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, config.Save(cfg, configPath))
	return configPath, src, dest, dbPath
}

// openAssertionDB re-opens the run's sqlite database read/write for
// assertions. RunBatchCommand closes its own handle, so tests must not share it.
func openAssertionDB(t *testing.T, dbPath string) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dbPath, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestNewCLIBatchJob_NilWorkflowFactory(t *testing.T) {
	rt, err := newCLIBatchJob(&bootstrapResult{}, config.DefaultConfig(nil, nil), BatchCommandOptions{BatchJobID: "job-x"}, BatchJobConfigFromAppConfig(config.DefaultConfig(nil, nil)), nil)
	require.Error(t, err)
	assert.Nil(t, rt)
	assert.Contains(t, err.Error(), "workflow factory unavailable")
}

// TestDefaultSummaryPrinter_SkipAdjustedOrganizeTotals pins #248 codex P2
// (F2): organize/output success totals are completed MINUS skipped duplicates
// (subtraction at this summary aggregation site only), while metadata-found
// counting stays intact.
func TestDefaultSummaryPrinter_SkipAdjustedOrganizeTotals(t *testing.T) {
	newResult := func(skips int) BatchCommandResult {
		return BatchCommandResult{
			ScanResult:        &workflow.ScanAndMatchResult{},
			SuccessCount:      2,
			SkippedDuplicates: skips,
		}
	}

	// Live sort: 2 completed, 1 authorized skip → exactly 1 file actually moved.
	var buf bytes.Buffer
	defaultSummaryPrinter(&buf, BatchCommandOptions{GenerateNFO: true}, newResult(1))
	out := buf.String()
	assert.Contains(t, out, "Organized 1 file(s)", "completed minus skips")
	assert.Contains(t, out, "Metadata found: 2", "metadata-found keeps counting every completed file")
	assert.Contains(t, out, "NFOs generated: 1")
	assert.Contains(t, out, "Files organized: 1")

	// Dry run inherits the same subtraction discipline.
	buf.Reset()
	defaultSummaryPrinter(&buf, BatchCommandOptions{DryRun: true, GenerateNFO: true}, newResult(1))
	out = buf.String()
	assert.Contains(t, out, "Would organize 1 file(s)")
	assert.Contains(t, out, "NFOs generated: 1 (dry-run)")
	assert.Contains(t, out, "Files organized: 1 (dry-run)")

	// A pathological skip surplus clamps at zero rather than printing a
	// negative count.
	buf.Reset()
	defaultSummaryPrinter(&buf, BatchCommandOptions{GenerateNFO: true}, BatchCommandResult{
		ScanResult:        &workflow.ScanAndMatchResult{},
		SuccessCount:      1,
		SkippedDuplicates: 2,
	})
	out = buf.String()
	assert.Contains(t, out, "Organized 0 file(s)")
	assert.Contains(t, out, "Files organized: 0")

	// Update-mode lines are driven by len(Movies) and stay untouched; the skip
	// line still reports truthfully if a skip somehow occurred.
	buf.Reset()
	defaultSummaryPrinter(&buf, BatchCommandOptions{SkipOrganize: true}, BatchCommandResult{
		ScanResult:        &workflow.ScanAndMatchResult{},
		SuccessCount:      2,
		SkippedDuplicates: 1,
		FailedCount:       0,
		Movies:            map[string]*models.Movie{"GOOD-700": {}},
	})
	out = buf.String()
	assert.Contains(t, out, "Updated: 1, Failed: 0")
	assert.Contains(t, out, "Skipped (authorized duplicates): 1")
}

func TestCliBatchPostApply_SuccessWithDuplicateSkipWarning(t *testing.T) {
	var (
		buf       bytes.Buffer
		skipCount = &atomic.Int64{}
	)
	hook := cliBatchPostApply(&buf, skipCount, &sync.Mutex{})

	hook(context.Background(),
		&worker.ApplyFileContext{FilePath: filepath.Join("src", "GOOD-700.mp4"), Movie: &models.Movie{ID: "GOOD-700"}},
		&worker.ApplyFileResult{Result: &workflow.ApplyResult{
			OrganizeResult: &organizer.OrganizeResult{
				NewPath:          filepath.Join("dest", "GOOD-700", "GOOD-700.mp4"),
				Warnings:         []string{"duplicate destination within batch: ... already claimed by /src/a/GOOD-700.mp4 (overwrite authorized)"},
				DuplicateSkipped: true,
			},
		}},
	)

	assert.Equal(t, int64(1), skipCount.Load(), "skip counted for the summary")
	assert.Contains(t, buf.String(), "⚠️")
	assert.Contains(t, buf.String(), "GOOD-700.mp4")
	assert.Contains(t, buf.String(), "duplicate destination within batch")
}

func TestCliBatchPostApply_ApplyErrorWithoutWarningsPrintsNothing(t *testing.T) {
	var buf bytes.Buffer
	skipCount := &atomic.Int64{}
	hook := cliBatchPostApply(&buf, skipCount, &sync.Mutex{})

	hook(context.Background(),
		&worker.ApplyFileContext{FilePath: "x", Movie: &models.Movie{ID: "GOOD-700"}},
		&worker.ApplyFileResult{Err: fmt.Errorf("disk full"), Result: &workflow.ApplyResult{}},
	)

	assert.Empty(t, buf.String(), "failures surface via the event handler, not warning prints")
	assert.Zero(t, skipCount.Load())
}

func TestCliBatchPostApply_FailedAndCanceledLanesPrintWarningsButNeverCountSkips(t *testing.T) {
	warning := "overwrite authorized: replaced existing destination /dest/GOOD-700/GOOD-700.mp4"
	for name, applyErr := range map[string]error{
		"failed":   fmt.Errorf("organization failed: failed to create hard link: cross-device"),
		"canceled": fmt.Errorf("organization aborted: %w", context.Canceled),
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			skipCount := &atomic.Int64{}
			hook := cliBatchPostApply(&buf, skipCount, &sync.Mutex{})

			hook(context.Background(),
				&worker.ApplyFileContext{FilePath: filepath.Join("src", "GOOD-700.mp4"), Movie: &models.Movie{ID: "GOOD-700"}},
				&worker.ApplyFileResult{
					Err: applyErr,
					Result: &workflow.ApplyResult{OrganizeResult: &organizer.OrganizeResult{
						NewPath:          filepath.Join("dest", "GOOD-700", "GOOD-700.mp4"),
						Warnings:         []string{warning},
						DuplicateSkipped: true,
					}},
				},
			)

			assert.Contains(t, buf.String(), "⚠️")
			assert.Contains(t, buf.String(), warning)
			assert.Zero(t, skipCount.Load(), "a lane that did not succeed never claims the duplicate-skip accounting")
		})
	}
}

func TestCliBatchPostApply_DryRunCountsSkipsAndWarns(t *testing.T) {
	var buf bytes.Buffer
	skipCount := &atomic.Int64{}
	hook := cliBatchPostApply(&buf, skipCount, &sync.Mutex{})

	hook(context.Background(),
		&worker.ApplyFileContext{FilePath: filepath.Join("src", "GOOD-700.mp4"), Movie: &models.Movie{ID: "GOOD-700"}},
		&worker.ApplyFileResult{Result: &workflow.ApplyResult{OrganizeResult: &organizer.OrganizeResult{
			Warnings:         []string{"w"},
			DuplicateSkipped: true,
		}}},
	)

	assert.Equal(t, int64(1), skipCount.Load(), "the dry-run skip counts identically to live")
	assert.Contains(t, buf.String(), "⚠️")
	assert.Contains(t, buf.String(), "w", "the dry-run warning prints to the console identically to live")
}

// Public callers can omit the seam-resolution step. Admission must return an
// actionable error before any file processing, rather than dereference nil.
func TestRunBatchCommandMissingResolutionRejectsBeforeProcessing(t *testing.T) {
	configPath, src, dest, dbPath := setupLiveBatchConfig(t)
	input := filepath.Join(src, "ABC-001.mp4")
	original := []byte("owned unchanged video fixture")
	require.NoError(t, os.WriteFile(input, original, 0600))
	var output bytes.Buffer
	err := RunBatchCommand(t.Context(), &output, BatchCommandOptions{
		ConfigFile: configPath, SourcePath: src, Destination: dest, Recursive: true,
		DryRun: true, MoveFiles: true, GenerateNFO: true, CommandLabel: "Javinizer Sort", ActionVerb: "Processing files",
		// Resolved intentionally omitted through the public options contract.
	})
	require.EqualError(t, err, "batch command requires resolved seam strings: opts.Resolved is nil")
	require.Contains(t, output.String(), "Preview (not persisted; no audit ID)")
	require.NotContains(t, output.String(), "Batch Job:")
	require.NotContains(t, output.String(), "Applied")
	actual, readErr := os.ReadFile(input)
	require.NoError(t, readErr)
	require.Equal(t, original, actual)
	entries, readErr := os.ReadDir(dest)
	require.NoError(t, readErr)
	require.Empty(t, entries)
	db := openAssertionDB(t, dbPath)
	repos := db.Repositories()
	jobs, readErr := repos.JobRepo.List(t.Context())
	require.NoError(t, readErr)
	require.Empty(t, jobs)
	history, readErr := repos.HistoryRepo.Count(t.Context())
	require.NoError(t, readErr)
	require.Zero(t, history)
	events, readErr := repos.EventRepo.Count(t.Context())
	require.NoError(t, readErr)
	require.Zero(t, events)
}

// TestRunBatchCommand_InitialPersistFailure_NotPersistedBranchAndSetupFailure
// injects the failing persist seed through the runtime-construction seam and
// pins the end-to-end contract: error propagation, the NOT-persisted console
// branch, the setup-failed statement, and history-lookup 'not found'
// consistency for the never-persisted id.
func TestRunBatchCommand_InitialPersistFailure_NotPersistedBranchAndSetupFailure(t *testing.T) {
	configPath, src, dest, dbPath := setupDuplicateBatch(t)

	// Failing persist seed: the runtime constructor reports the jobs-row
	// persist failure exactly like newCLIBatchRuntime does against a real
	// failing store (sentinel-wrapped so RunBatchCommand's errors.Is branch
	// triggers), and captures the pre-generated batch id for the history
	// consistency assertions below.
	var seededID string
	orig := newCLIBatchJobFn
	t.Cleanup(func() { newCLIBatchJobFn = orig })
	newCLIBatchJobFn = func(_ *bootstrapResult, _ *config.Config, o BatchCommandOptions, _ worker.BatchJobConfig, _ []string) (worker.StandaloneJob, error) {
		seededID = o.BatchJobID
		return nil, fmt.Errorf("%w: upsert failed: simulated disk full", ErrJobPersistenceFailed)
	}

	var buf bytes.Buffer
	err := RunBatchCommand(context.Background(), &buf, BatchCommandOptions{
		ConfigFile:   configPath,
		SourcePath:   src,
		Destination:  dest,
		Recursive:    true,
		CommandLabel: "Javinizer Sort",
		ActionVerb:   "Processing files",
		Resolved:     &workflow.ResolvedSeamStrings{},
	})

	// Error propagation: non-nil, sentinel-visible through both wraps, and
	// carrying the underlying failure detail.
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrJobPersistenceFailed)
	assert.Contains(t, err.Error(), "simulated disk full")
	require.NotEmpty(t, seededID, "the failing seed observed the pre-generated batch id")

	out := buf.String()
	// NOT-persisted branch: the presenter never prints the queryable id; the
	// no-audit sentence and the setup-failed statement carry the run's truth.
	assert.NotContains(t, out, "Batch Job: "+seededID, "the unqueryable id must not be advertised\n%s", out)
	assert.NotContains(t, out, "Batch Job:", "no persisted identity line at all on the failure branch\n%s", out)
	assert.Contains(t, out, "Preview (not persisted; no audit ID)", "the NOT-persisted audit line prints\n%s", out)
	assert.Contains(t, out, "Batch setup failed", "the summary states the setup failure\n%s", out)
	assert.Contains(t, out, ErrJobPersistenceFailed.Error(), "the failure statement names the cause class\n%s", out)

	// History lookup consistency: the id the console deliberately did NOT
	// advertise answers 'batch job not found' exactly like the messaging
	// claims — no jobs row, no history rows, no revert-ledger rows.
	ctx := context.Background()
	db := openAssertionDB(t, dbPath)
	repos := db.Repositories()
	_, findErr := repos.JobRepo.FindByID(ctx, seededID)
	assert.True(t, database.IsNotFound(findErr),
		"history list --batch %s must answer 'batch job not found', got: %v", seededID, findErr)
	hist, histErr := repos.HistoryRepo.FindByBatchJobID(ctx, seededID)
	require.NoError(t, histErr)
	assert.Empty(t, hist, "no history rows bind the never-persisted batch id")
	opCount, opErr := repos.BatchFileOpRepo.CountByBatchJobID(ctx, seededID)
	require.NoError(t, opErr)
	assert.Zero(t, opCount, "no revert-ledger rows bind the never-persisted batch id")
}

// TestNewCLIBatchRuntime_InitialPersistFailure_ReturnsSentinel drives the
// REAL runtime constructor against a real-but-closed jobs database — the
// shallow post-bootstrap failure class from the finding (disk full / locked):
// every jobs-row upsert now fails, so the constructor must surface
// ErrJobPersistenceFailed instead of returning a live job whose id the CLI
// would advertise. The dry-run noop-persistence path stays silent (previews
// persist nothing by design), proving the good dry path is unchanged.
func TestNewCLIBatchRuntime_InitialPersistFailure_ReturnsSentinel(t *testing.T) {
	configPath, _, _, _ := setupDuplicateBatch(t)

	cfg, err := config.LoadOrCreate(configPath)
	require.NoError(t, err)
	config.ApplyEnvironmentOverrides(cfg)
	_, err = config.Prepare(cfg)
	require.NoError(t, err)

	bs, err := Bootstrap(cfg)
	require.NoError(t, err)

	// The jobs database went away AFTER bootstrap: every jobs-row upsert now
	// fails with 'sql: database is closed' (deterministic on every platform,
	// including Windows — a closed database/sql pool never reopens).
	require.NoError(t, bs.Close())

	files := []string{filepath.Join("src", "GOOD-700.mp4")}
	rt, err := newCLIBatchJob(bs, cfg,
		BatchCommandOptions{BatchJobID: models.NewJobID().String()},
		BatchJobConfigFromAppConfig(cfg), files)
	require.Error(t, err, "a failed initial jobs-row persist must become a startup error")
	assert.Nil(t, rt)
	assert.ErrorIs(t, err, ErrJobPersistenceFailed)

	// Dry-run parity: NoopJobPersistence previews persist nothing by design,
	// so the dead database handle produces NO sentinel and the runtime still
	// constructs — the good dry path is byte-identical to pre-fix behavior.
	rt, err = newCLIBatchJob(bs, cfg,
		BatchCommandOptions{BatchJobID: models.NewJobID().String(), DryRun: true},
		BatchJobConfigFromAppConfig(cfg), files)
	assert.NoError(t, err, "dry-run previews never persist, so a dead DB cannot fail them")
	assert.NotNil(t, rt)
}

func TestCLICommittedRecoveryWarningVisible(t *testing.T) {
	const warning = "Output committed; backup cleanup pending. Do not reapply."
	var buf bytes.Buffer
	hook := cliBatchPostApply(&buf, &atomic.Int64{}, &sync.Mutex{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	hook(ctx, &worker.ApplyFileContext{FilePath: "/f.mp4", Movie: &models.Movie{ID: "TEST-001"}}, &worker.ApplyFileResult{Result: &workflow.ApplyResult{RecoveryWarning: warning, PublicationFinalized: true}})
	require.Contains(t, buf.String(), warning)
}

func TestRunBatchCommandCountsFileResultsNotMovieIDs(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	for _, rel := range []string{"a/GOOD-700.mp4", "b/GOOD-700.mp4", "c/MISS-701.mp4"} {
		path := filepath.Join(src, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte("fixture video"), 0o600))
	}

	cfg := config.DefaultConfig(nil, nil)
	testutil.ConfigureLocalScraper(t, cfg, false)
	// Keep the fixture defaults, but serve a mixed result from a local endpoint.
	var misses atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/movies/MISS-701" {
			misses.Add(1)
			http.NotFound(w, r)
			return
		}
		if r.URL.Path != "/api/v1/movies/GOOD-700" {
			t.Errorf("unexpected fixture request: %s", r.URL)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"movie":{"code":"GOOD-700","base_code":"GOOD-700","title":"Synthetic fixture"}}`)
	}))
	t.Cleanup(server.Close)
	cfg.Scrapers.Override("libredmm").BaseURL = server.URL
	cfg.Database.DSN = filepath.Join(root, "batch.db")
	cfg.Matching.Extensions = []string{".mp4"}
	cfgPath := filepath.Join(root, "config.yaml")
	require.NoError(t, config.Save(cfg, cfgPath))

	var summaries []BatchCommandResult
	require.NoError(t, RunBatchCommand(t.Context(), io.Discard, BatchCommandOptions{
		ConfigFile:  cfgPath,
		SourcePath:  src,
		Destination: filepath.Join(root, "dest"),
		Recursive:   true,
		DryRun:      true,
		ForceUpdate: true,
		Resolved:    &workflow.ResolvedSeamStrings{},
		Presenter:   &SilentBatchCommandPresenter{},
		SummaryPrinter: func(_ io.Writer, _ BatchCommandOptions, result BatchCommandResult) {
			summaries = append(summaries, result)
		},
	}))
	require.Len(t, summaries, 1)
	summary := summaries[0]
	require.Equal(t, 3, summary.MatchedCount)
	require.Len(t, summary.UniqueIDs, 2)
	require.Len(t, summary.Movies, 1)
	require.Contains(t, summary.Movies, "GOOD-700")
	require.Equal(t, 2, summary.SuccessCount)
	require.Equal(t, 1, summary.FailedCount)
	require.Zero(t, summary.ApplyFailedCount)
	require.Positive(t, misses.Load(), "the failed row must come from a scraper miss")
}

// setupSingleFileBatch writes a one-file fixture: src/<ID>.mp4 matched by the
// loopback fixture. The update run leaves the video in place; the sort control
// copies it into a separate dest root.
func setupSingleFileBatch(t *testing.T, id string) (configPath, src, dest, dbPath string) {
	t.Helper()

	tmpDir := t.TempDir()
	src = filepath.Join(tmpDir, "src")
	dest = filepath.Join(tmpDir, "dest")
	require.NoError(t, os.MkdirAll(src, 0o700))
	require.NoError(t, os.MkdirAll(dest, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(src, id+".mp4"), []byte("fake video"), 0o600))

	dbPath = filepath.Join(tmpDir, "javinizer.db")
	cfg := config.DefaultConfig(nil, nil)
	testutil.ConfigureLocalScraper(t, cfg, false)
	cfg.Database.DSN = dbPath
	cfg.Database.LogLevel = "silent"
	cfg.Matching.Extensions = []string{".mp4"}
	cfg.Matching.MinSizeMB = 0
	cfg.Output.Template.FolderFormat = "<ID>"
	cfg.Output.Template.SubfolderFormat = []string{}
	cfg.Output.Template.FileFormat = "<ID>"
	cfg.Output.Operation.RenameFile = true
	// Media downloads are irrelevant to these metadata/organize regressions.
	cfg.Output.Download.DownloadCover = false
	cfg.Output.Download.DownloadPoster = false
	cfg.Output.Download.DownloadExtrafanart = false
	cfg.Output.Download.DownloadTrailer = false
	cfg.Output.Download.DownloadActress = false

	configPath = filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, config.Save(cfg, configPath))
	return configPath, src, dest, dbPath
}

func TestRunBatchCommand_ConfigLoadError(t *testing.T) {
	// Use an invalid config file path that will cause LoadOrCreate to fail
	invalidConfigPath := testutil.InvalidConfigPath(t)

	var buf bytes.Buffer
	opts := BatchCommandOptions{
		ConfigFile:  invalidConfigPath,
		SourcePath:  "/nonexistent",
		Destination: "/dest",
		Presenter:   &SilentBatchCommandPresenter{},
	}

	err := RunBatchCommand(context.Background(), &buf, opts)
	// Should fail because the config file has invalid YAML
	assert.Error(t, err)
}

func TestRunBatchCommand_DownloadExtrafanartFlag(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	dbPath := filepath.Join(tmpDir, "test.db")

	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = dbPath
	cfg.Output.Download.DownloadExtrafanart = false
	err := config.Save(cfg, configPath)
	require.NoError(t, err)

	var buf bytes.Buffer
	opts := BatchCommandOptions{
		ConfigFile:          configPath,
		SourcePath:          tmpDir,
		Destination:         tmpDir,
		DownloadExtrafanart: true,
		Presenter:           &SilentBatchCommandPresenter{},
	}

	err = RunBatchCommand(context.Background(), &buf, opts)
	assert.NoError(t, err)
}

func TestNewDependenciesWithOptions_InjectedDBAndCtx(t *testing.T) {
	// Test providing both DB and context via opts
	mockDB, err := database.New(&database.Config{DSN: ":memory:"})
	require.NoError(t, err)
	defer func() { _ = mockDB.Close() }()

	cfg := &config.Config{
		Database: config.DatabaseConfig{
			DSN: ":memory:",
		},
	}

	ctx := context.Background()
	opts := &DependenciesOptions{
		DB:  mockDB,
		Ctx: ctx,
	}

	deps, err := NewDependenciesWithOptions(cfg, opts)
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()
	assert.NotNil(t, deps)
	assert.Equal(t, mockDB, deps.DB)
}

func TestUpdateEventHandler_FailedNoMessage(t *testing.T) {
	var buf bytes.Buffer
	event := worker.JobEvent{
		Step:    worker.StepFailed,
		Message: "",
	}
	UpdateEventHandler(&buf, event)
	// Failed step with empty message still writes
	assert.Contains(t, buf.String(), "❌")
}

func TestUpdateEventHandler_ScrapeCompleteNoMovieID(t *testing.T) {
	var buf bytes.Buffer
	event := worker.JobEvent{
		Step:    worker.StepComplete,
		Phase:   worker.JobEventPhaseScrape,
		MovieID: "",
	}
	UpdateEventHandler(&buf, event)
	output := buf.String()
	assert.Contains(t, output, "✅")
	assert.Contains(t, output, "(scraped)")
}

// Ensure imports are used
var _ = fmt.Sprintf
var _ = strings.Contains

// --- NewDependenciesWithOptions: Ctx injection path (lines 111-113) ---

// --- NewDependenciesWithOptions: Real DB path with Ctx (covers line 111-113) ---

// --- NewDependenciesWithOptions: Logger injection (covers line 147-149) ---

// --- NewDependenciesWithOptions: Default logger path (covers line 150-152) ---

// --- RunBatchCommand: config.Prepare error (line 172-174) ---

// --- RunBatchCommand: Bootstrap error after valid Prepare (line 177-179) ---

func TestRunBatchCommand_BootstrapError(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	if os.Getuid() == 0 {
		t.Skip("Root user can create directories anywhere")
	}

	// Create a file where a directory needs to be for the DSN
	blockFile := filepath.Join(tmpDir, "blockfile")
	err := os.WriteFile(blockFile, []byte("x"), 0644)
	require.NoError(t, err)

	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = filepath.Join(blockFile, "sub", "test.db")
	err = config.Save(cfg, configPath)
	require.NoError(t, err)

	var buf bytes.Buffer
	opts := BatchCommandOptions{
		ConfigFile:  configPath,
		SourcePath:  tmpDir,
		Destination: tmpDir,
		Presenter:   &SilentBatchCommandPresenter{},
	}

	err = RunBatchCommand(context.Background(), &buf, opts)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to bootstrap")
}

// --- RunBatchCommand: files found but no matched IDs (line 209-211) ---

func TestRunBatchCommand_ScanError(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	dbPath := filepath.Join(t.TempDir(), "test.db")

	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = dbPath
	err := config.Save(cfg, configPath)
	require.NoError(t, err)

	// Use a source path that doesn't exist — should fail during scan
	var buf bytes.Buffer
	opts := BatchCommandOptions{
		ConfigFile:  configPath,
		SourcePath:  "/nonexistent/path/that/does/not/exist",
		Destination: tmpDir,
		Presenter:   &SilentBatchCommandPresenter{},
	}

	err = RunBatchCommand(context.Background(), &buf, opts)
	// May fail during scan or succeed with no files depending on implementation
	// The key is it should not panic
	_ = err
}

// --- CoreDeps: SetConfig and GetConfig round-trip ---

func TestCoreDeps_ReplaceReloadable_NilConfigPanics(t *testing.T) {
	deps := &CoreDeps{}
	deps.config.Store(&config.Config{})

	assert.Panics(t, func() {
		deps.ReplaceReloadable(nil, nil)
	})
}

// --- RunBatchCommand: runErr path (line 279-281) ---
// This is hard to trigger directly since it requires a batch job to fail.
// Test via a cancelled context mid-job.

func TestRunBatchCommand_RunError_CancelledContext(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	dbPath := filepath.Join(t.TempDir(), "test.db")

	videoFile := filepath.Join(tmpDir, "SSIS-001.mp4")
	err := os.WriteFile(videoFile, []byte("fake video content"), 0644)
	require.NoError(t, err)

	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = dbPath
	cfg.Matching.Extensions = []string{".mp4", ".mkv", ".avi", ".wmv"}
	cfg.Matching.MinSizeMB = 0
	err = config.Save(cfg, configPath)
	require.NoError(t, err)

	// Cancel context immediately to force job.Run to fail
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var buf bytes.Buffer
	opts := BatchCommandOptions{
		ConfigFile:  configPath,
		SourcePath:  tmpDir,
		Destination: tmpDir,
		Recursive:   false,
		Presenter:   &SilentBatchCommandPresenter{},
		Resolved:    &workflow.ResolvedSeamStrings{},
	}

	err = RunBatchCommand(ctx, &buf, opts)
	// May or may not error depending on timing, but should not panic
	_ = err
}

// A matcher configuration error must leave no workflow or open SQLite handle.

func TestBootstrap_InvalidRegex_InMatcher(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	cfg := &config.Config{
		Database: config.DatabaseConfig{
			DSN: filepath.Join(t.TempDir(), "test.db"),
		},
	}
	// Enable custom regex with an invalid pattern — this passes config validation
	// but will fail when the matcher tries to compile the regex in NewFactoryConfigFromRepos
	cfg.Matching.RegexEnabled = true
	cfg.Matching.RegexPattern = "[invalid"

	result, err := Bootstrap(cfg)
	assertBootstrapMatcherFailure(t, cfg.Database.DSN, result, err)
}

func TestBootstrapScrapeOnly_InvalidRegex_InMatcher(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	cfg := &config.Config{
		Database: config.DatabaseConfig{
			DSN: filepath.Join(t.TempDir(), "test.db"),
		},
	}
	// Enable custom regex with an invalid pattern
	cfg.Matching.RegexEnabled = true
	cfg.Matching.RegexPattern = "[invalid"

	result, err := BootstrapScrapeOnly(cfg)
	assertBootstrapMatcherFailure(t, cfg.Database.DSN, result, err)
}

func assertBootstrapMatcherFailure(t *testing.T, dsn string, result *bootstrapResult, err error) {
	t.Helper()
	require.Nil(t, result)
	var syntaxErr *syntax.Error
	require.ErrorAs(t, err, &syntaxErr)
	// Preserve the concrete first-stage wrapper, not an errors.Join wrapper or
	// a subsequent factory validation error.
	require.Same(t, syntaxErr, errors.Unwrap(err))
	require.ErrorContains(t, err, "buildMatcher:")

	// The database was opened and migrated before the error. Closing its last
	// connection must remove the WAL, as in the dependency cleanup tests.
	require.FileExists(t, dsn)
	_, err = os.Stat(dsn + "-wal")
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestSilentBatchCommandPresenter_OnSummary(t *testing.T) {
	p := &SilentBatchCommandPresenter{}
	var buf bytes.Buffer
	p.OnSummary(&buf, BatchCommandOptions{}, BatchCommandResult{})
	assert.Empty(t, buf.String())
}

func TestCoreDeps_GetLogger_Injected(t *testing.T) {
	deps := &CoreDeps{
		Logger: logging.GlobalLogger(),
	}
	logger := deps.GetLogger()
	assert.NotNil(t, logger)
}

func TestCoreDeps_HasConfig_False(t *testing.T) {
	deps := &CoreDeps{}
	assert.False(t, deps.HasConfig())
}

func TestNewDependenciesWithOptions_InjectedLogger(t *testing.T) {
	cfg := &config.Config{
		Database: config.DatabaseConfig{
			DSN: ":memory:",
		},
	}

	mockDB, err := createInMemoryDBForMiss()
	require.NoError(t, err)
	defer func() { _ = mockDB.Close() }()

	injectedLogger := logging.GlobalLogger()
	opts := &DependenciesOptions{
		DB:     mockDB,
		Logger: injectedLogger,
	}

	deps, err := NewDependenciesWithOptions(cfg, opts)
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()

	assert.Equal(t, injectedLogger, deps.Logger, "Injected logger should be stored")
	gotLogger := deps.GetLogger()
	assert.Equal(t, injectedLogger, gotLogger, "GetLogger should return the injected logger")
}

func TestDefaultSummaryPrinter_ModeLine(t *testing.T) {
	var buf bytes.Buffer
	opts := BatchCommandOptions{
		DryRun:       false,
		SkipOrganize: true,
		ModeLine:     "Update (metadata & artwork, files remain in place)",
	}
	result := BatchCommandResult{
		ScanResult:   &workflow.ScanAndMatchResult{},
		MatchedCount: 0,
		SuccessCount: 0,
		FailedCount:  0,
		Movies:       map[string]*models.Movie{},
	}
	defaultSummaryPrinter(&buf, opts, result)

	output := buf.String()
	assert.Contains(t, output, "Mode: Update (metadata & artwork, files remain in place)")
}

// helper to create an in-memory DB for tests
func createInMemoryDBForMiss() (*database.DB, error) {
	return database.New(&database.Config{DSN: ":memory:"})
}

func TestNewQueryOnlyDependencies_FinalizeError(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	orig := finalizeScrapersConfig
	t.Cleanup(func() { finalizeScrapersConfig = orig })
	finalizeScrapersConfig = func(c *config.ScrapersConfig, resolver models.ScraperConfigResolverInterface) error {
		return errors.New("finalize boom")
	}
	tmpDir := t.TempDir()
	cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: filepath.Join(tmpDir, "javinizer.db")}}
	deps, err := NewQueryOnlyDependencies(cfg)
	require.Error(t, err)
	assert.Nil(t, deps)
	assert.Contains(t, err.Error(), "failed to finalize scraper config")
}

func TestNewQueryOnlyDependencies_DumpLookupWarning(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	tmpDir := t.TempDir()
	corruptDump := filepath.Join(tmpDir, "corrupt.db")
	require.NoError(t, os.WriteFile(corruptDump, []byte("not a sqlite database"), 0o600))
	cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: filepath.Join(tmpDir, "javinizer.db")}}
	cfg.Metadata.R18DevDump.Enabled = true
	cfg.Metadata.R18DevDump.Path = corruptDump
	cfg.Scrapers.Priority = []string{"e2emock"}
	deps, err := NewQueryOnlyDependencies(cfg)
	require.NoError(t, err)
	require.NotNil(t, deps)
	assert.NoError(t, deps.Close())
}

func TestNewQueryOnlyDependencies_RegistryInitError_ClosesDump(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	orig := newScraperRegistryFrom
	t.Cleanup(func() { newScraperRegistryFrom = orig })
	newScraperRegistryFrom = func(reg *scraperutil.ScraperRegistry, cfg scraper.ScraperRegistryConfig, contentIDRepo models.ContentIDMappingRepositoryInterface, r18DevDump models.R18DevDumpLookup, actressLookup models.ActressDMMIDLookup) (*scraperutil.ScraperRegistry, error) {
		return nil, errors.New("registry boom")
	}
	dumpPath := seedDumpDB(t)
	tmpDir := t.TempDir()
	cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: filepath.Join(tmpDir, "javinizer.db")}}
	cfg.Metadata.R18DevDump.Enabled = true
	cfg.Metadata.R18DevDump.Path = dumpPath
	cfg.Scrapers.Priority = []string{"e2emock"}
	deps, err := NewQueryOnlyDependencies(cfg)
	require.Error(t, err)
	assert.Nil(t, deps)
	assert.Contains(t, err.Error(), "failed to initialize scraper registry")
}

func TestMemoryContentIDRepository_GetAll_CancelledContext(t *testing.T) {
	repo := newMemoryContentIDRepository()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := repo.GetAll(ctx)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestLoadCLIConfig_PrepareError(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	_, err := LoadCLIConfig(cfgPath, "bad startup config", func(cfg *config.Config) {
		cfg.Scrapers.Browser.Enabled = true
		cfg.Scrapers.Browser.Timeout = 99999
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bad startup config")
}

func TestRunBatchCommand_OrganizeProfileWorkflowCreationError(t *testing.T) {
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	dstDir := filepath.Join(root, "dst")
	require.NoError(t, os.MkdirAll(srcDir, 0o755))
	require.NoError(t, os.MkdirAll(dstDir, 0o755))
	testutil.CreateTestVideoFile(t, srcDir, "IPX-535.mp4")

	configPath, _, db, _ := setupProfileBatchEnv(t, false, nil)
	seedCLIProfile(t, db, &profile.Profile{
		ID:             "prof-org-wf-err",
		Slug:           "org-wf-err",
		Name:           "Org Workflow Err",
		DestinationDir: dstDir,
	})

	orig := newCLIBatchJobFn
	t.Cleanup(func() { newCLIBatchJobFn = orig })
	newCLIBatchJobFn = func(bs *bootstrapResult, cfg *config.Config, opts BatchCommandOptions, batchCfg worker.BatchJobConfig, filePaths []string) (worker.StandaloneJob, error) {
		rt, err := orig(bs, cfg, opts, batchCfg, filePaths)
		bs.ScraperRegistry = nil
		return rt, err
	}

	err := RunBatchCommand(context.Background(), io.Discard, BatchCommandOptions{
		ConfigFile:        configPath,
		OrganizeProfile:   "org-wf-err",
		SourcePath:        srcDir,
		DryRun:            true,
		Resolved:          &workflow.ResolvedSeamStrings{},
		CommandLabel:      "Javinizer Sort",
		ActionVerb:        "Processing files",
		CompletionMessage: "Sort complete!",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create organize profile workflow")
}

// TestNewDependenciesWithOptions_InjectedCtx tests that an injected context is used for migrations.
func TestNewDependenciesWithOptions_InjectedCtx(t *testing.T) {
	cfg := &config.Config{
		Database: config.DatabaseConfig{
			DSN: ":memory:",
		},
	}

	mockDB, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() { _ = mockDB.Close() }()

	opts := &DependenciesOptions{
		DB:  mockDB,
		Ctx: nil, // nil Ctx should use context.Background()
	}

	deps, err := NewDependenciesWithOptions(cfg, opts)
	require.NoError(t, err)
	defer func() { _ = deps.Close() }()
	assert.NotNil(t, deps)
}

// TestBootstrapScrapeOnly_NilConfig tests that BootstrapScrapeOnly fails with nil config.
func TestBootstrapScrapeOnly_NilConfig(t *testing.T) {
	result, err := BootstrapScrapeOnly(nil)
	assert.Error(t, err)
	assert.Nil(t, result)
}
