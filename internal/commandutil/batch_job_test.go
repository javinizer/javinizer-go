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

func setupBatchEnv(t *testing.T, useLocalScraper bool, files map[string]string) (configPath, src, dest, dbPath string) {
	t.Helper()
	tmpDir := t.TempDir()
	src = filepath.Join(tmpDir, "src")
	dest = filepath.Join(tmpDir, "dest")
	require.NoError(t, os.MkdirAll(src, 0o700))
	require.NoError(t, os.MkdirAll(dest, 0o700))
	for rel, body := range files {
		p := filepath.Join(src, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
	}

	dbPath = filepath.Join(tmpDir, "javinizer.db")
	cfg := config.DefaultConfig(nil, nil)
	if useLocalScraper {
		testutil.ConfigureLocalScraper(t, cfg, false)
	}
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

func TestNewPersistentBatchJob_DryRunPersistsNoJobsRow(t *testing.T) {
	configPath, _, _, dbPath := setupBatchEnv(t, true, map[string]string{"a/GOOD-700.mp4": "a", "b/GOOD-700.mp4": "b"})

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
	assertNoJobsRow(t, dbPath)
}

func TestRunBatchCommand_LiveUnmatchedFiles_PrintsNoBatchJobToken(t *testing.T) {
	configPath, src, dest, dbPath := setupBatchEnv(t, false, map[string]string{"family-recital.mp4": "fake video"})

	var buf bytes.Buffer
	err := RunBatchCommand(context.Background(), &buf, BatchCommandOptions{
		ConfigFile: configPath, SourcePath: src, Destination: dest, Recursive: true,
		CommandLabel: "Javinizer Sort", ActionVerb: "Processing files", CompletionMessage: "Sort complete!",
		Resolved: &workflow.ResolvedSeamStrings{},
	})
	require.NoError(t, err)
	out := buf.String()
	assert.NotContains(t, out, "Batch Job:")
	assert.Contains(t, out, "Preview (not persisted; no audit ID)")
	assert.NotContains(t, out, "Processing files")
	assertNoJobsRow(t, dbPath)
}

func TestRunBatchCommand_ApplyFailureIsTerminal(t *testing.T) {
	configPath, src, dest, _ := setupBatchEnv(t, true, map[string]string{"GOOD-705.mp4": "fake video"})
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

func TestCLIApplyOptions_ToApplyPhaseConfig(t *testing.T) {
	opts := CLIApplyOptions{
		DryRun: true, MoveFiles: false, LinkMode: organizer.LinkModeHard, ForceUpdate: true,
		GenerateNFO: true, Download: true, DownloadExtrafanart: true, Destination: "/test/dest",
		MergeOptions: workflow.MergeOptions{ForceOverwrite: true},
	}
	cfg := opts.ToApplyPhaseConfig()
	assert.True(t, cfg.DryRun)
	assert.False(t, cfg.OrganizeOptions.MoveFiles)
	assert.Equal(t, organizer.LinkModeHard, cfg.OrganizeOptions.LinkMode)
	assert.True(t, cfg.OrganizeOptions.ForceUpdate)
	assert.True(t, cfg.GenerateNFO)
	assert.True(t, cfg.Download)
	require.NotNil(t, cfg.DownloadExtrafanart)
	assert.True(t, *cfg.DownloadExtrafanart)
	assert.Equal(t, "/test/dest", cfg.Destination)
	assert.True(t, cfg.MergeOptions.ForceOverwrite)
}

func TestNewCLIBatchJob_NilWorkflowFactory(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	rt, err := newCLIBatchJob(&bootstrapResult{}, cfg, BatchCommandOptions{BatchJobID: "job-x"}, BatchJobConfigFromAppConfig(cfg), nil)
	require.ErrorContains(t, err, "workflow factory unavailable")
	assert.Nil(t, rt)
}

func TestDefaultSummaryPrinter(t *testing.T) {
	tests := []struct {
		name       string
		opts       BatchCommandOptions
		res        BatchCommandResult
		contains   []string
		notContain []string
	}{
		{
			name:       "apply failure",
			res:        BatchCommandResult{ScanResult: &workflow.ScanAndMatchResult{}, ApplyFailedCount: 2},
			contains:   []string{"Apply failed for 2 file(s)"},
			notContain: []string{"Complete!"},
		},
		{
			name:     "live skip adjusted",
			opts:     BatchCommandOptions{GenerateNFO: true},
			res:      BatchCommandResult{ScanResult: &workflow.ScanAndMatchResult{}, SuccessCount: 2, SkippedDuplicates: 1},
			contains: []string{"Organized 1 file(s)", "Metadata found: 2", "NFOs generated: 1", "Files organized: 1"},
		},
		{
			name:     "dry-run skip adjusted",
			opts:     BatchCommandOptions{DryRun: true, GenerateNFO: true},
			res:      BatchCommandResult{ScanResult: &workflow.ScanAndMatchResult{}, SuccessCount: 2, SkippedDuplicates: 1},
			contains: []string{"Would organize 1 file(s)", "NFOs generated: 1 (dry-run)", "Files organized: 1 (dry-run)"},
		},
		{
			name:     "skips clamp at zero",
			opts:     BatchCommandOptions{GenerateNFO: true},
			res:      BatchCommandResult{ScanResult: &workflow.ScanAndMatchResult{}, SuccessCount: 1, SkippedDuplicates: 2},
			contains: []string{"Organized 0 file(s)", "Files organized: 0"},
		},
		{
			name:     "skip organize totals",
			opts:     BatchCommandOptions{SkipOrganize: true},
			res:      BatchCommandResult{ScanResult: &workflow.ScanAndMatchResult{}, SuccessCount: 2, SkippedDuplicates: 1, Movies: map[string]*models.Movie{"GOOD-700": {}}},
			contains: []string{"Updated: 1, Failed: 0", "Skipped (authorized duplicates): 1"},
		},
		{
			name:     "mode line",
			opts:     BatchCommandOptions{SkipOrganize: true, ModeLine: "Update (metadata & artwork, files remain in place)"},
			res:      BatchCommandResult{ScanResult: &workflow.ScanAndMatchResult{}, Movies: map[string]*models.Movie{}},
			contains: []string{"Mode: Update (metadata & artwork, files remain in place)"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			defaultSummaryPrinter(&buf, tt.opts, tt.res)
			out := buf.String()
			for _, want := range tt.contains {
				assert.Contains(t, out, want)
			}
			for _, unwanted := range tt.notContain {
				assert.NotContains(t, out, unwanted)
			}
		})
	}
}

func TestCliBatchPostApply(t *testing.T) {
	warn := "overwrite authorized: replaced existing destination /dest/GOOD-700/GOOD-700.mp4"
	const recoveryWarn = "Output committed; backup cleanup pending. Do not reapply."

	tests := []struct {
		name      string
		cancelCtx bool
		filePath  string
		res       *worker.ApplyFileResult
		wantSkips int64
		contains  []string
		wantEmpty bool
	}{
		{
			name:     "success with duplicate skip warning",
			filePath: filepath.Join("src", "GOOD-700.mp4"),
			res: &worker.ApplyFileResult{Result: &workflow.ApplyResult{OrganizeResult: &organizer.OrganizeResult{
				NewPath: filepath.Join("dest", "GOOD-700", "GOOD-700.mp4"), Warnings: []string{"duplicate destination within batch"}, DuplicateSkipped: true,
			}}},
			wantSkips: 1,
			contains:  []string{"⚠️", "GOOD-700.mp4", "duplicate destination within batch"},
		},
		{
			name:      "apply error without warnings",
			filePath:  "x",
			res:       &worker.ApplyFileResult{Err: fmt.Errorf("disk full"), Result: &workflow.ApplyResult{}},
			wantEmpty: true,
		},
		{
			name:     "failed lane prints warning without counting skip",
			filePath: filepath.Join("src", "GOOD-700.mp4"),
			res: &worker.ApplyFileResult{
				Err: fmt.Errorf("organization failed: cross-device"),
				Result: &workflow.ApplyResult{OrganizeResult: &organizer.OrganizeResult{
					NewPath: filepath.Join("dest", "GOOD-700", "GOOD-700.mp4"), Warnings: []string{warn}, DuplicateSkipped: true,
				}},
			},
			contains: []string{"⚠️", warn},
		},
		{
			name:     "canceled lane prints warning without counting skip",
			filePath: filepath.Join("src", "GOOD-700.mp4"),
			res: &worker.ApplyFileResult{
				Err: fmt.Errorf("organization aborted: %w", context.Canceled),
				Result: &workflow.ApplyResult{OrganizeResult: &organizer.OrganizeResult{
					NewPath: filepath.Join("dest", "GOOD-700", "GOOD-700.mp4"), Warnings: []string{warn}, DuplicateSkipped: true,
				}},
			},
			contains: []string{"⚠️", warn},
		},
		{
			name:     "dry-run counts skip and warns",
			filePath: filepath.Join("src", "GOOD-700.mp4"),
			res: &worker.ApplyFileResult{Result: &workflow.ApplyResult{OrganizeResult: &organizer.OrganizeResult{
				Warnings: []string{"w"}, DuplicateSkipped: true,
			}}},
			wantSkips: 1,
			contains:  []string{"⚠️", "w"},
		},
		{
			name:      "committed recovery warning visible on canceled ctx",
			cancelCtx: true,
			filePath:  "/f.mp4",
			res:       &worker.ApplyFileResult{Result: &workflow.ApplyResult{RecoveryWarning: recoveryWarn, PublicationFinalized: true}},
			contains:  []string{recoveryWarn},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			skipCount := &atomic.Int64{}
			hook := cliBatchPostApply(&buf, skipCount, &sync.Mutex{})
			ctx := context.Background()
			if tt.cancelCtx {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			hook(ctx, &worker.ApplyFileContext{FilePath: tt.filePath, Movie: &models.Movie{ID: "GOOD-700"}}, tt.res)
			assert.Equal(t, tt.wantSkips, skipCount.Load())
			if tt.wantEmpty {
				assert.Empty(t, buf.String())
			}
			for _, want := range tt.contains {
				assert.Contains(t, buf.String(), want)
			}
		})
	}
}

func TestRunBatchCommandMissingResolutionRejectsBeforeProcessing(t *testing.T) {
	original := []byte("owned unchanged video fixture")
	configPath, src, dest, dbPath := setupBatchEnv(t, false, map[string]string{"ABC-001.mp4": string(original)})
	input := filepath.Join(src, "ABC-001.mp4")

	var output bytes.Buffer
	err := RunBatchCommand(t.Context(), &output, BatchCommandOptions{
		ConfigFile: configPath, SourcePath: src, Destination: dest, Recursive: true,
		DryRun: true, MoveFiles: true, GenerateNFO: true, CommandLabel: "Javinizer Sort", ActionVerb: "Processing files",
	})
	require.EqualError(t, err, "batch command requires resolved seam strings: opts.Resolved is nil")
	require.Contains(t, output.String(), "Preview (not persisted; no audit ID)")
	require.NotContains(t, output.String(), "Batch Job:")
	require.NotContains(t, output.String(), "Applied")

	actual, err := os.ReadFile(input)
	require.NoError(t, err)
	require.Equal(t, original, actual)
	entries, err := os.ReadDir(dest)
	require.NoError(t, err)
	require.Empty(t, entries)

	repos := openAssertionDB(t, dbPath).Repositories()
	jobs, err := repos.JobRepo.List(t.Context())
	require.NoError(t, err)
	require.Empty(t, jobs)
	history, err := repos.HistoryRepo.Count(t.Context())
	require.NoError(t, err)
	require.Zero(t, history)
	events, err := repos.EventRepo.Count(t.Context())
	require.NoError(t, err)
	require.Zero(t, events)
}

func TestRunBatchCommand_InitialPersistFailure_NotPersistedBranchAndSetupFailure(t *testing.T) {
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

	out := buf.String()
	assert.NotContains(t, out, "Batch Job:")
	assert.Contains(t, out, "Preview (not persisted; no audit ID)")
	assert.Contains(t, out, "Batch setup failed")
	assert.Contains(t, out, ErrJobPersistenceFailed.Error())

	ctx := context.Background()
	repos := openAssertionDB(t, dbPath).Repositories()
	_, findErr := repos.JobRepo.FindByID(ctx, seededID)
	assert.True(t, database.IsNotFound(findErr))
	hist, err := repos.HistoryRepo.FindByBatchJobID(ctx, seededID)
	require.NoError(t, err)
	assert.Empty(t, hist)
	opCount, err := repos.BatchFileOpRepo.CountByBatchJobID(ctx, seededID)
	require.NoError(t, err)
	assert.Zero(t, opCount)
}

func TestNewCLIBatchRuntime_InitialPersistFailure_ReturnsSentinel(t *testing.T) {
	configPath, _, _, _ := setupBatchEnv(t, true, map[string]string{"a/GOOD-700.mp4": "a"})

	cfg, err := config.LoadOrCreate(configPath)
	require.NoError(t, err)
	config.ApplyEnvironmentOverrides(cfg)
	_, err = config.Prepare(cfg)
	require.NoError(t, err)

	bs, err := Bootstrap(cfg)
	require.NoError(t, err)
	require.NoError(t, bs.Close())

	files := []string{filepath.Join("src", "GOOD-700.mp4")}
	rt, err := newCLIBatchJob(bs, cfg, BatchCommandOptions{BatchJobID: models.NewJobID().String()}, BatchJobConfigFromAppConfig(cfg), files)
	require.ErrorIs(t, err, ErrJobPersistenceFailed)
	assert.Nil(t, rt)

	rt, err = newCLIBatchJob(bs, cfg, BatchCommandOptions{BatchJobID: models.NewJobID().String(), DryRun: true}, BatchJobConfigFromAppConfig(cfg), files)
	assert.NoError(t, err)
	assert.NotNil(t, rt)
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
		ConfigFile: cfgPath, SourcePath: src, Destination: filepath.Join(root, "dest"),
		Recursive: true, DryRun: true, ForceUpdate: true, Resolved: &workflow.ResolvedSeamStrings{},
		Presenter: &SilentBatchCommandPresenter{},
		SummaryPrinter: func(_ io.Writer, _ BatchCommandOptions, result BatchCommandResult) {
			summaries = append(summaries, result)
		},
	}))
	require.Len(t, summaries, 1)
	s := summaries[0]
	require.Equal(t, 3, s.MatchedCount)
	require.Len(t, s.UniqueIDs, 2)
	require.Len(t, s.Movies, 1)
	require.Contains(t, s.Movies, "GOOD-700")
	require.Equal(t, 2, s.SuccessCount)
	require.Equal(t, 1, s.FailedCount)
	require.Zero(t, s.ApplyFailedCount)
	require.Positive(t, misses.Load())
}

func TestRunBatchCommand_EdgeAndErrorPaths(t *testing.T) {
	t.Run("config load error", func(t *testing.T) {
		err := RunBatchCommand(context.Background(), io.Discard, BatchCommandOptions{
			ConfigFile: testutil.InvalidConfigPath(t), SourcePath: "/nonexistent", Destination: "/dest",
			Presenter: &SilentBatchCommandPresenter{},
		})
		assert.Error(t, err)
	})

	t.Run("download extrafanart flag", func(t *testing.T) {
		configPath, src, dest, _ := setupBatchEnv(t, false, map[string]string{"readme.txt": "ignored"})
		err := RunBatchCommand(context.Background(), io.Discard, BatchCommandOptions{
			ConfigFile: configPath, SourcePath: src, Destination: dest, DownloadExtrafanart: true,
			Presenter: &SilentBatchCommandPresenter{},
		})
		assert.NoError(t, err)
	})

	t.Run("bootstrap error", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root can bypass path errors")
		}
		tmpDir := t.TempDir()
		blockFile := filepath.Join(tmpDir, "blockfile")
		require.NoError(t, os.WriteFile(blockFile, []byte("x"), 0o644))
		cfg := config.DefaultConfig(nil, nil)
		cfg.Database.DSN = filepath.Join(blockFile, "sub", "test.db")
		configPath := filepath.Join(tmpDir, "config.yaml")
		require.NoError(t, config.Save(cfg, configPath))

		err := RunBatchCommand(context.Background(), io.Discard, BatchCommandOptions{
			ConfigFile: configPath, SourcePath: tmpDir, Destination: tmpDir, Presenter: &SilentBatchCommandPresenter{},
		})
		require.ErrorContains(t, err, "failed to bootstrap")
	})

	t.Run("scan error", func(t *testing.T) {
		configPath, _, dest, _ := setupBatchEnv(t, false, nil)
		_ = RunBatchCommand(context.Background(), io.Discard, BatchCommandOptions{
			ConfigFile: configPath, SourcePath: "/nonexistent/path/that/does/not/exist", Destination: dest,
			Presenter: &SilentBatchCommandPresenter{},
		})
	})

	t.Run("cancelled context", func(t *testing.T) {
		configPath, src, dest, _ := setupBatchEnv(t, false, map[string]string{"SSIS-001.mp4": "fake video"})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_ = RunBatchCommand(ctx, io.Discard, BatchCommandOptions{
			ConfigFile: configPath, SourcePath: src, Destination: dest,
			Presenter: &SilentBatchCommandPresenter{}, Resolved: &workflow.ResolvedSeamStrings{},
		})
	})

	t.Run("organize profile workflow creation error", func(t *testing.T) {
		root := t.TempDir()
		srcDir, dstDir := filepath.Join(root, "src"), filepath.Join(root, "dst")
		require.NoError(t, os.MkdirAll(srcDir, 0o755))
		require.NoError(t, os.MkdirAll(dstDir, 0o755))
		testutil.CreateTestVideoFile(t, srcDir, "IPX-535.mp4")

		configPath, _, db, _ := setupProfileBatchEnv(t, false, nil)
		seedCLIProfile(t, db, &profile.Profile{ID: "prof-org-wf-err", Slug: "org-wf-err", Name: "Org Workflow Err", DestinationDir: dstDir})

		orig := newCLIBatchJobFn
		t.Cleanup(func() { newCLIBatchJobFn = orig })
		newCLIBatchJobFn = func(bs *bootstrapResult, cfg *config.Config, opts BatchCommandOptions, batchCfg worker.BatchJobConfig, filePaths []string) (worker.StandaloneJob, error) {
			rt, err := orig(bs, cfg, opts, batchCfg, filePaths)
			bs.ScraperRegistry = nil
			return rt, err
		}

		err := RunBatchCommand(context.Background(), io.Discard, BatchCommandOptions{
			ConfigFile: configPath, OrganizeProfile: "org-wf-err", SourcePath: srcDir, DryRun: true,
			Resolved: &workflow.ResolvedSeamStrings{}, CommandLabel: "Javinizer Sort",
			ActionVerb: "Processing files", CompletionMessage: "Sort complete!",
		})
		require.ErrorContains(t, err, "failed to create organize profile workflow")
	})

	t.Run("load CLI config prepare error", func(t *testing.T) {
		_, err := LoadCLIConfig(filepath.Join(t.TempDir(), "config.yaml"), "bad startup config", func(cfg *config.Config) {
			cfg.Scrapers.Browser.Enabled = true
			cfg.Scrapers.Browser.Timeout = 99999
		})
		require.ErrorContains(t, err, "bad startup config")
	})

	t.Run("silent presenter OnSummary", func(t *testing.T) {
		var buf bytes.Buffer
		(&SilentBatchCommandPresenter{}).OnSummary(&buf, BatchCommandOptions{}, BatchCommandResult{})
		assert.Empty(t, buf.String())
	})
}

func TestUpdateEventHandler(t *testing.T) {
	var buf bytes.Buffer
	UpdateEventHandler(&buf, worker.JobEvent{Step: worker.StepFailed})
	assert.Contains(t, buf.String(), "❌")

	buf.Reset()
	UpdateEventHandler(&buf, worker.JobEvent{Step: worker.StepComplete, Phase: worker.JobEventPhaseScrape})
	assert.Contains(t, buf.String(), "✅")
	assert.Contains(t, buf.String(), "(scraped)")
}

func TestBootstrap_Errors(t *testing.T) {
	t.Run("BootstrapScrapeOnly nil config", func(t *testing.T) {
		res, err := BootstrapScrapeOnly(nil)
		assert.Error(t, err)
		assert.Nil(t, res)
	})

	for _, tc := range []struct {
		name string
		fn   func(*config.Config) (*bootstrapResult, error)
	}{
		{"Bootstrap invalid regex", Bootstrap},
		{"BootstrapScrapeOnly invalid regex", BootstrapScrapeOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
			cfg := &config.Config{Database: config.DatabaseConfig{DSN: filepath.Join(t.TempDir(), "test.db")}}
			cfg.Matching.RegexEnabled = true
			cfg.Matching.RegexPattern = "[invalid"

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
