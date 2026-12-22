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
	"sync"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func configureMinimalBatchConfig(c *config.Config, dsn string) {
	c.Database.DSN, c.Database.LogLevel = dsn, "silent"
	c.Matching.Extensions, c.Matching.MinSizeMB = []string{".mp4"}, 0
	c.Output.Template.FolderFormat, c.Output.Template.SubfolderFormat, c.Output.Template.FileFormat = "<ID>", []string{}, "<ID>"
	d := &c.Output.Download
	d.DownloadCover, d.DownloadPoster, d.DownloadExtrafanart, d.DownloadTrailer, d.DownloadActress = false, false, false, false, false
}

func setupBatchEnv(t *testing.T, useLocalScraper bool, files map[string]string) (configPath, src, dest, dbPath string) {
	t.Helper()
	tmp := t.TempDir()
	src, dest, dbPath = filepath.Join(tmp, "src"), filepath.Join(tmp, "dest"), filepath.Join(tmp, "javinizer.db")
	require.NoError(t, os.MkdirAll(src, 0o700))
	require.NoError(t, os.MkdirAll(dest, 0o700))
	for rel, body := range files {
		p := filepath.Join(src, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
	}
	cfg := config.DefaultConfig(nil, nil)
	if useLocalScraper {
		testutil.ConfigureLocalScraper(t, cfg, false)
	}
	configureMinimalBatchConfig(cfg, dbPath)
	cfg.Output.Operation.RenameFile = true
	configPath = filepath.Join(tmp, "config.yaml")
	require.NoError(t, config.Save(cfg, configPath))
	return
}

func loadPreparedConfig(t *testing.T, path string) *config.Config {
	t.Helper()
	cfg, err := config.LoadOrCreate(path)
	require.NoError(t, err)
	config.ApplyEnvironmentOverrides(cfg)
	_, err = config.Prepare(cfg)
	require.NoError(t, err)
	return cfg
}

func openAssertionDB(t *testing.T, dbPath string) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dbPath, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func assertNoJobsRow(t *testing.T, dbPath string) {
	t.Helper()
	jobs, err := openAssertionDB(t, dbPath).Repositories().JobRepo.List(context.Background())
	require.NoError(t, err)
	assert.Empty(t, jobs)
}

func assertSubstrings(t *testing.T, s string, want, notWant []string) {
	t.Helper()
	for _, w := range want {
		assert.Contains(t, s, w)
	}
	for _, nw := range notWant {
		assert.NotContains(t, s, nw)
	}
}

func TestNewPersistentBatchJob_DryRunPersistsNoJobsRow(t *testing.T) {
	configPath, _, _, dbPath := setupBatchEnv(t, true, map[string]string{"a/GOOD-700.mp4": "a", "b/GOOD-700.mp4": "b"})
	cfg := loadPreparedConfig(t, configPath)
	bs, err := Bootstrap(cfg)
	require.NoError(t, err)
	defer func() { _ = bs.Close() }()
	job, err := bs.NewPersistentBatchJob(cfg, BatchJobConfigFromAppConfig(cfg), nil, BatchJobSpec{DryRun: true, SkipOrganize: true})
	require.NoError(t, err)
	require.NotEmpty(t, job.GetID())
	assertNoJobsRow(t, dbPath)
}

func TestRunBatchCommand_LiveUnmatchedAndApplyFailure(t *testing.T) {
	configPath, src, dest, dbPath := setupBatchEnv(t, false, map[string]string{"family-recital.mp4": "fake video"})
	out := runSortBatch(t, BatchCommandOptions{ConfigFile: configPath, SourcePath: src, Destination: dest, Recursive: true})
	assertSubstrings(t, out, []string{"Preview (not persisted; no audit ID)"}, []string{"Batch Job:", "Processing files"})
	assertNoJobsRow(t, dbPath)

	configPath, src, dest, _ = setupBatchEnv(t, true, map[string]string{"GOOD-705.mp4": "fake video"})
	occupied := filepath.Join(dest, "GOOD-705", "GOOD-705.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(occupied), 0o700))
	require.NoError(t, os.WriteFile(occupied, []byte("occupied"), 0o600))
	var buf bytes.Buffer
	err := RunBatchCommand(context.Background(), &buf, BatchCommandOptions{
		ConfigFile: configPath, SourcePath: src, Destination: dest, Recursive: true, MoveFiles: true,
		CommandLabel: "Javinizer Sort", ActionVerb: "Processing files", Resolved: &workflow.ResolvedSeamStrings{},
	})
	require.ErrorContains(t, err, "apply failed for 1 file(s)")
	assertSubstrings(t, buf.String(), []string{"Apply failed for 1 file(s)"}, []string{"Complete!"})
	assert.FileExists(t, filepath.Join(src, "GOOD-705.mp4"))
}

func TestCLIApplyOptions_AndNilWorkflowFactory(t *testing.T) {
	cfg := (CLIApplyOptions{
		DryRun: true, LinkMode: organizer.LinkModeHard, ForceUpdate: true, GenerateNFO: true,
		Download: true, DownloadExtrafanart: true, Destination: "/test/dest", MergeOptions: workflow.MergeOptions{ForceOverwrite: true},
	}).ToApplyPhaseConfig()
	assert.True(t, cfg.DryRun && !cfg.OrganizeOptions.MoveFiles && cfg.OrganizeOptions.ForceUpdate && cfg.GenerateNFO && cfg.Download && cfg.MergeOptions.ForceOverwrite && cfg.DownloadExtrafanart != nil && *cfg.DownloadExtrafanart)
	assert.Equal(t, [2]string{string(organizer.LinkModeHard), "/test/dest"}, [2]string{string(cfg.OrganizeOptions.LinkMode), cfg.Destination})

	appCfg := config.DefaultConfig(nil, nil)
	rt, err := newCLIBatchJob(&bootstrapResult{}, appCfg, BatchCommandOptions{BatchJobID: "job-x"}, BatchJobConfigFromAppConfig(appCfg), nil)
	require.ErrorContains(t, err, "workflow factory unavailable")
	assert.Nil(t, rt)
}

func TestDefaultSummaryPrinter(t *testing.T) {
	for _, tt := range []struct {
		name          string
		opts          BatchCommandOptions
		res           BatchCommandResult
		want, notWant []string
	}{
		{"apply failure", BatchCommandOptions{}, BatchCommandResult{ScanResult: &workflow.ScanAndMatchResult{}, ApplyFailedCount: 2}, []string{"Apply failed for 2 file(s)"}, []string{"Complete!"}},
		{"live skip adjusted", BatchCommandOptions{GenerateNFO: true}, BatchCommandResult{ScanResult: &workflow.ScanAndMatchResult{}, SuccessCount: 2, SkippedDuplicates: 1}, []string{"Organized 1 file(s)", "Metadata found: 2", "NFOs generated: 1", "Files organized: 1"}, nil},
		{"dry-run skip adjusted", BatchCommandOptions{DryRun: true, GenerateNFO: true}, BatchCommandResult{ScanResult: &workflow.ScanAndMatchResult{}, SuccessCount: 2, SkippedDuplicates: 1}, []string{"Would organize 1 file(s)", "NFOs generated: 1 (dry-run)", "Files organized: 1 (dry-run)"}, nil},
		{"skips clamp at zero", BatchCommandOptions{GenerateNFO: true}, BatchCommandResult{ScanResult: &workflow.ScanAndMatchResult{}, SuccessCount: 1, SkippedDuplicates: 2}, []string{"Organized 0 file(s)", "Files organized: 0"}, nil},
		{"skip organize totals", BatchCommandOptions{SkipOrganize: true}, BatchCommandResult{ScanResult: &workflow.ScanAndMatchResult{}, SuccessCount: 2, SkippedDuplicates: 1, Movies: map[string]*models.Movie{"GOOD-700": {}}}, []string{"Updated: 1, Failed: 0", "Skipped (authorized duplicates): 1"}, nil},
		{"mode line", BatchCommandOptions{SkipOrganize: true, ModeLine: "Update (metadata & artwork, files remain in place)"}, BatchCommandResult{ScanResult: &workflow.ScanAndMatchResult{}, Movies: map[string]*models.Movie{}}, []string{"Mode: Update (metadata & artwork, files remain in place)"}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			defaultSummaryPrinter(&buf, tt.opts, tt.res)
			assertSubstrings(t, buf.String(), tt.want, tt.notWant)
		})
	}
}

func TestCliBatchPostApply(t *testing.T) {
	warn := "overwrite authorized: replaced existing destination /dest/GOOD-700/GOOD-700.mp4"
	const recoveryWarn = "Output committed; backup cleanup pending. Do not reapply."
	srcFile, dstFile := filepath.Join("src", "GOOD-700.mp4"), filepath.Join("dest", "GOOD-700", "GOOD-700.mp4")
	warnRes := func(err error, newPath, w string) *worker.ApplyFileResult {
		return &worker.ApplyFileResult{Err: err, Result: &workflow.ApplyResult{OrganizeResult: &organizer.OrganizeResult{NewPath: newPath, Warnings: []string{w}, DuplicateSkipped: true}}}
	}
	for _, tt := range []struct {
		name      string
		cancelCtx bool
		filePath  string
		res       *worker.ApplyFileResult
		wantSkips int64
		want      []string
	}{
		{"success with duplicate skip warning", false, srcFile, warnRes(nil, dstFile, "duplicate destination within batch"), 1, []string{"⚠️", "GOOD-700.mp4", "duplicate destination within batch"}},
		{"apply error without warnings", false, "x", &worker.ApplyFileResult{Err: fmt.Errorf("disk full"), Result: &workflow.ApplyResult{}}, 0, nil},
		{"failed lane prints warning without counting skip", false, srcFile, warnRes(fmt.Errorf("organization failed: cross-device"), dstFile, warn), 0, []string{"⚠️", warn}},
		{"canceled lane prints warning without counting skip", false, srcFile, warnRes(fmt.Errorf("organization aborted: %w", context.Canceled), dstFile, warn), 0, []string{"⚠️", warn}},
		{"dry-run counts skip and warns", false, srcFile, warnRes(nil, "", "w"), 1, []string{"⚠️", "w"}},
		{"committed recovery warning visible on canceled ctx", true, "/f.mp4", &worker.ApplyFileResult{Result: &workflow.ApplyResult{RecoveryWarning: recoveryWarn, PublicationFinalized: true}}, 0, []string{recoveryWarn}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			skipCount := &atomic.Int64{}
			ctx := context.Background()
			if tt.cancelCtx {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			cliBatchPostApply(&buf, skipCount, &sync.Mutex{})(ctx, &worker.ApplyFileContext{FilePath: tt.filePath, Movie: &models.Movie{ID: "GOOD-700"}}, tt.res)
			assert.Equal(t, tt.wantSkips, skipCount.Load())
			if len(tt.want) == 0 {
				assert.Empty(t, buf.String())
			} else {
				assertSubstrings(t, buf.String(), tt.want, nil)
			}
		})
	}
}

func TestRunBatchCommandMissingResolutionRejectsBeforeProcessing(t *testing.T) {
	original := []byte("owned unchanged video fixture")
	configPath, src, dest, dbPath := setupBatchEnv(t, false, map[string]string{"ABC-001.mp4": string(original)})
	var buf bytes.Buffer
	err := RunBatchCommand(t.Context(), &buf, BatchCommandOptions{
		ConfigFile: configPath, SourcePath: src, Destination: dest, Recursive: true,
		DryRun: true, MoveFiles: true, GenerateNFO: true, CommandLabel: "Javinizer Sort", ActionVerb: "Processing files",
	})
	require.EqualError(t, err, "batch command requires resolved seam strings: opts.Resolved is nil")
	assertSubstrings(t, buf.String(), []string{"Preview (not persisted; no audit ID)"}, []string{"Batch Job:", "Applied"})
	actual, err := os.ReadFile(filepath.Join(src, "ABC-001.mp4"))
	require.NoError(t, err)
	require.Equal(t, original, actual)
	entries, err := os.ReadDir(dest)
	require.NoError(t, err)
	require.Empty(t, entries)
	repos := openAssertionDB(t, dbPath).Repositories()
	jobs, err := repos.JobRepo.List(t.Context())
	require.NoError(t, err)
	history, err := repos.HistoryRepo.Count(t.Context())
	require.NoError(t, err)
	events, err := repos.EventRepo.Count(t.Context())
	require.NoError(t, err)
	require.True(t, len(jobs) == 0 && history == 0 && events == 0)
}

func TestRunBatchCommand_InitialPersistFailure(t *testing.T) {
	configPath, src, dest, dbPath := setupBatchEnv(t, true, map[string]string{"a/GOOD-700.mp4": "a", "b/GOOD-700.mp4": "b"})
	var seededID string
	orig := newCLIBatchJobFn
	t.Cleanup(func() { newCLIBatchJobFn = orig })
	newCLIBatchJobFn = func(_ *bootstrapResult, _ *config.Config, o BatchCommandOptions, _ worker.BatchJobConfig, _ []string) (worker.StandaloneJob, error) {
		seededID = o.BatchJobID
		return nil, fmt.Errorf("%w: upsert failed: simulated disk full", ErrJobPersistenceFailed)
	}
	var buf bytes.Buffer
	err := RunBatchCommand(context.Background(), &buf, BatchCommandOptions{
		ConfigFile: configPath, SourcePath: src, Destination: dest, Recursive: true,
		CommandLabel: "Javinizer Sort", ActionVerb: "Processing files", Resolved: &workflow.ResolvedSeamStrings{},
	})
	require.ErrorIs(t, err, ErrJobPersistenceFailed)
	assert.Contains(t, err.Error(), "simulated disk full")
	require.NotEmpty(t, seededID)
	assertSubstrings(t, buf.String(), []string{"Preview (not persisted; no audit ID)", "Batch setup failed", ErrJobPersistenceFailed.Error()}, []string{"Batch Job:"})

	ctx, repos := context.Background(), openAssertionDB(t, dbPath).Repositories()
	_, findErr := repos.JobRepo.FindByID(ctx, seededID)
	hist, err := repos.HistoryRepo.FindByBatchJobID(ctx, seededID)
	require.NoError(t, err)
	opCount, err := repos.BatchFileOpRepo.CountByBatchJobID(ctx, seededID)
	require.NoError(t, err)
	assert.True(t, database.IsNotFound(findErr) && len(hist) == 0 && opCount == 0)

	cfg := loadPreparedConfig(t, configPath)
	bs, err := Bootstrap(cfg)
	require.NoError(t, err)
	require.NoError(t, bs.Close())
	files := []string{filepath.Join("src", "GOOD-700.mp4")}
	rt, err := newCLIBatchJob(bs, cfg, BatchCommandOptions{BatchJobID: models.NewJobID().String()}, BatchJobConfigFromAppConfig(cfg), files)
	require.ErrorIs(t, err, ErrJobPersistenceFailed)
	assert.Nil(t, rt)
	rt, err = newCLIBatchJob(bs, cfg, BatchCommandOptions{BatchJobID: models.NewJobID().String(), DryRun: true}, BatchJobConfigFromAppConfig(cfg), files)
	assert.True(t, err == nil && rt != nil)
}

func TestRunBatchCommandCountsFileResultsNotMovieIDs(t *testing.T) {
	configPath, src, dest, _ := setupBatchEnv(t, true, map[string]string{"a/GOOD-700.mp4": "fixture", "b/GOOD-700.mp4": "fixture", "c/MISS-701.mp4": "fixture"})
	cfg := loadPreparedConfig(t, configPath)
	var misses atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	t.Cleanup(srv.Close)
	cfg.Scrapers.Override("libredmm").BaseURL = srv.URL
	require.NoError(t, config.Save(cfg, configPath))

	var summaries []BatchCommandResult
	runSortBatch(t, BatchCommandOptions{
		ConfigFile: configPath, SourcePath: src, Destination: dest, Recursive: true, DryRun: true, ForceUpdate: true,
		Presenter: &SilentBatchCommandPresenter{}, SummaryPrinter: func(_ io.Writer, _ BatchCommandOptions, r BatchCommandResult) { summaries = append(summaries, r) },
	})
	require.Len(t, summaries, 1)
	s := summaries[0]
	assert.Equal(t, [5]int{3, 2, 2, 1, 0}, [5]int{s.MatchedCount, len(s.UniqueIDs), s.SuccessCount, s.FailedCount, s.ApplyFailedCount})
	assert.True(t, len(s.Movies) == 1 && s.Movies["GOOD-700"] != nil && misses.Load() > 0)
}

func TestRunBatchCommand_EdgeAndErrorPaths(t *testing.T) {
	silent := &SilentBatchCommandPresenter{}
	assert.Error(t, RunBatchCommand(context.Background(), io.Discard, BatchCommandOptions{ConfigFile: testutil.InvalidConfigPath(t), SourcePath: "/nonexistent", Destination: "/dest", Presenter: silent}))
	configPath, src, dest, _ := setupBatchEnv(t, false, map[string]string{"readme.txt": "ignored"})
	assert.NoError(t, RunBatchCommand(context.Background(), io.Discard, BatchCommandOptions{ConfigFile: configPath, SourcePath: src, Destination: dest, DownloadExtrafanart: true, Presenter: silent}))
	_ = RunBatchCommand(context.Background(), io.Discard, BatchCommandOptions{ConfigFile: configPath, SourcePath: "/nonexistent/path/that/does/not/exist", Destination: dest, Presenter: silent})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	configPath, src, dest, _ = setupBatchEnv(t, false, map[string]string{"SSIS-001.mp4": "fake video"})
	_ = RunBatchCommand(ctx, io.Discard, BatchCommandOptions{ConfigFile: configPath, SourcePath: src, Destination: dest, Presenter: silent, Resolved: &workflow.ResolvedSeamStrings{}})

	t.Run("bootstrap error", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root can bypass path errors")
		}
		tmp := t.TempDir()
		block := filepath.Join(tmp, "blockfile")
		require.NoError(t, os.WriteFile(block, []byte("x"), 0o644))
		cfg := config.DefaultConfig(nil, nil)
		cfg.Database.DSN = filepath.Join(block, "sub", "test.db")
		p := filepath.Join(tmp, "config.yaml")
		require.NoError(t, config.Save(cfg, p))
		require.ErrorContains(t, RunBatchCommand(context.Background(), io.Discard, BatchCommandOptions{ConfigFile: p, SourcePath: tmp, Destination: tmp, Presenter: silent}), "failed to bootstrap")
	})
	t.Run("organize profile workflow creation error", func(t *testing.T) {
		srcDir, dstDir := mkSrcDst(t, "IPX-535.mp4")
		cfgPath, _, db, _ := setupProfileBatchEnv(t, false, nil)
		seedCLIProfile(t, db, &profile.Profile{ID: "prof-org-wf-err", Slug: "org-wf-err", Name: "Org Workflow Err", DestinationDir: dstDir})
		orig := newCLIBatchJobFn
		t.Cleanup(func() { newCLIBatchJobFn = orig })
		newCLIBatchJobFn = func(bs *bootstrapResult, cfg *config.Config, opts BatchCommandOptions, batchCfg worker.BatchJobConfig, files []string) (worker.StandaloneJob, error) {
			rt, err := orig(bs, cfg, opts, batchCfg, files)
			bs.ScraperRegistry = nil
			return rt, err
		}
		require.ErrorContains(t, RunBatchCommand(context.Background(), io.Discard, BatchCommandOptions{
			ConfigFile: cfgPath, OrganizeProfile: "org-wf-err", SourcePath: srcDir, DryRun: true,
			Resolved: &workflow.ResolvedSeamStrings{}, CommandLabel: "Javinizer Sort", ActionVerb: "Processing files", CompletionMessage: "Sort complete!",
		}), "failed to create organize profile workflow")
	})
	_, err := LoadCLIConfig(filepath.Join(t.TempDir(), "config.yaml"), "bad startup config", func(cfg *config.Config) {
		cfg.Scrapers.Browser.Enabled, cfg.Scrapers.Browser.Timeout = true, 99999
	})
	require.ErrorContains(t, err, "bad startup config")
	var buf bytes.Buffer
	silent.OnSummary(&buf, BatchCommandOptions{}, BatchCommandResult{})
	assert.Empty(t, buf.String())
}

func TestUpdateEventHandlerAndBootstrapErrors(t *testing.T) {
	var buf bytes.Buffer
	UpdateEventHandler(&buf, worker.JobEvent{Step: worker.StepFailed})
	assert.Contains(t, buf.String(), "❌")
	buf.Reset()
	UpdateEventHandler(&buf, worker.JobEvent{Step: worker.StepComplete, Phase: worker.JobEventPhaseScrape})
	assertSubstrings(t, buf.String(), []string{"✅", "(scraped)"}, nil)
	res, err := BootstrapScrapeOnly(nil)
	assert.True(t, err != nil && res == nil)
	for _, tc := range []struct {
		name string
		fn   func(*config.Config) (*bootstrapResult, error)
	}{{"Bootstrap", Bootstrap}, {"BootstrapScrapeOnly", BootstrapScrapeOnly}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
			cfg := &config.Config{Database: config.DatabaseConfig{DSN: filepath.Join(t.TempDir(), "test.db")}}
			cfg.Matching.RegexEnabled, cfg.Matching.RegexPattern = true, "[invalid"
			result, err := tc.fn(cfg)
			require.Nil(t, result)
			var syntaxErr *syntax.Error
			require.ErrorAs(t, err, &syntaxErr)
			require.Same(t, syntaxErr, errors.Unwrap(err))
			require.ErrorContains(t, err, "buildMatcher:")
			require.FileExists(t, cfg.Database.DSN)
			_, statErr := os.Stat(cfg.Database.DSN + "-wal")
			require.ErrorIs(t, statErr, os.ErrNotExist)
		})
	}
}
