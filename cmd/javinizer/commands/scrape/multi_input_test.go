package scrape

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraper/e2emock"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failingReader struct {
	err error
}

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }
func (f failingReader) Close() error             { return nil }

type cancelingScraper struct {
	name   string
	cancel context.CancelFunc
	calls  int
}

func (s *cancelingScraper) Name() string { return s.name }
func (s *cancelingScraper) Search(_ context.Context, id string) (*models.ScraperResult, error) {
	s.calls++
	if s.cancel != nil {
		s.cancel()
	}
	return &models.ScraperResult{Source: s.name, ID: id, Title: "Title " + id}, nil
}
func (s *cancelingScraper) GetURL(_ context.Context, _ string) (string, error) { return "", nil }
func (s *cancelingScraper) IsEnabled() bool                                    { return true }
func (s *cancelingScraper) Close() error                                       { return nil }
func (s *cancelingScraper) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true}
}

func multiScrapeTestConfig(t *testing.T) (string, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	t.Setenv("JAVINIZER_DB", "")
	t.Setenv("JAVINIZER_DATA_DIR", dir)
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = filepath.Join(dir, "movies.db")
	cfg.Scrapers.Priority = []string{e2emock.Name}
	cfg.Metadata.Priority.Priority = []string{e2emock.Name}
	cfg.Metadata.R18DevDump.Enabled = false
	cfg.Metadata.Translation.Enabled = false
	cfg.System.VersionCheckEnabled = false
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, config.Save(cfg, path))
	return path, cfg
}

func TestResolveScrapeIDs(t *testing.T) {
	tmpDir := t.TempDir()

	idsFile := filepath.Join(tmpDir, "ids.txt")
	require.NoError(t, os.WriteFile(idsFile, []byte("\xef\xbb\xbf# Watchlist\r\nIPZZ-123, SSIS-123\r\nABW-123 # favorite\r\n\r\nipzz-123\r\n"), 0o600))

	noExtFile := filepath.Join(tmpDir, "mylist")
	require.NoError(t, os.WriteFile(noExtFile, []byte("MIDE-001\nMIDE-002\n"), 0o600))

	emptyFile := filepath.Join(tmpDir, "empty.txt")
	require.NoError(t, os.WriteFile(emptyFile, []byte("# only comments\n\n  ,  \n"), 0o600))

	t.Run("preserves single empty argument for downstream validation", func(t *testing.T) {
		ids, err := resolveScrapeIDs([]string{""})
		require.NoError(t, err)
		assert.Equal(t, []string{""}, ids)
	})

	t.Run("single inline ID", func(t *testing.T) {
		ids, err := resolveScrapeIDs([]string{"IPX-535"})
		require.NoError(t, err)
		assert.Equal(t, []string{"IPX-535"}, ids)
	})

	t.Run("comma-separated list in one argument with deduplication", func(t *testing.T) {
		ids, err := resolveScrapeIDs([]string{"IPZZ-123, SSIS-123, ABW-123, ipzz-123,"})
		require.NoError(t, err)
		assert.Equal(t, []string{"IPZZ-123", "SSIS-123", "ABW-123"}, ids)
	})

	t.Run("multiple positional arguments skipping blank entries", func(t *testing.T) {
		ids, err := resolveScrapeIDs([]string{"IPZZ-123", "  ", "SSIS-123", "ABW-123"})
		require.NoError(t, err)
		assert.Equal(t, []string{"IPZZ-123", "SSIS-123", "ABW-123"}, ids)
	})

	t.Run("inline newline-separated list", func(t *testing.T) {
		ids, err := resolveScrapeIDs([]string{"IPZZ-123\r\nSSIS-123, ABW-123"})
		require.NoError(t, err)
		assert.Equal(t, []string{"IPZZ-123", "SSIS-123", "ABW-123"}, ids)
	})

	t.Run("long comma-separated list exceeding NAME_MAX", func(t *testing.T) {
		parts := make([]string, 40)
		for i := range parts {
			parts[i] = "IPZZ-" + string(rune('A'+i%26)) + string(rune('0'+i/26))
		}
		longArg := strings.Join(parts, ", ")
		require.Greater(t, len(longArg), 300)
		ids, err := resolveScrapeIDs([]string{longArg})
		require.NoError(t, err)
		assert.Len(t, ids, 40)
	})

	t.Run("input file with BOM, CRLF, comments, commas, and duplicates", func(t *testing.T) {
		ids, err := resolveScrapeIDs([]string{idsFile})
		require.NoError(t, err)
		assert.Equal(t, []string{"IPZZ-123", "SSIS-123", "ABW-123"}, ids)
	})

	t.Run("existing file without txt extension mixed with inline IDs", func(t *testing.T) {
		ids, err := resolveScrapeIDs([]string{noExtFile, "MIDE-002, MIDE-003"})
		require.NoError(t, err)
		assert.Equal(t, []string{"MIDE-001", "MIDE-002", "MIDE-003"}, ids)
	})

	t.Run("missing file with txt/csv/list extension or path separator", func(t *testing.T) {
		for _, candidate := range []string{
			filepath.Join(tmpDir, "missing.txt"),
			"nonexistent.txt",
			"nonexistent.csv",
			"nonexistent.list",
			`subdir\ids`,
		} {
			_, err := resolveScrapeIDs([]string{candidate})
			require.Error(t, err, candidate)
			assert.Contains(t, err.Error(), "failed to read input file")
		}
	})

	t.Run("directory argument rejected", func(t *testing.T) {
		_, err := resolveScrapeIDs([]string{tmpDir})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "is a directory")
	})

	t.Run("empty list or comment-only file rejected", func(t *testing.T) {
		for _, args := range [][]string{{" , , "}, {emptyFile}} {
			_, err := resolveScrapeIDs(args)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "no movie IDs found in input")
		}
	})

	t.Run("non-ErrNotExist stat failure surfaces inspect error", func(t *testing.T) {
		orig := statInputFile
		t.Cleanup(func() { statInputFile = orig })
		statInputFile = func(string) (os.FileInfo, error) {
			return nil, errors.New("permission denied")
		}
		_, err := resolveScrapeIDs([]string{"IPX-123"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to inspect input path")
	})

	t.Run("open error surfaces read error", func(t *testing.T) {
		orig := openInputFile
		t.Cleanup(func() { openInputFile = orig })
		openInputFile = func(string) (io.ReadCloser, error) {
			return nil, errors.New("open boom")
		}
		_, err := resolveScrapeIDs([]string{idsFile})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to read input file")
	})

	t.Run("read error surfaces read error", func(t *testing.T) {
		orig := openInputFile
		t.Cleanup(func() { openInputFile = orig })
		openInputFile = func(string) (io.ReadCloser, error) {
			return failingReader{err: errors.New("read boom")}, nil
		}
		_, err := resolveScrapeIDs([]string{idsFile})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to read input file")
	})

	t.Run("keeps the DMM video query intact alongside its display ID", func(t *testing.T) {
		const direct = "https://video.dmm.co.jp/av/content/?id=1fsvss00004&i3_ref=search&i3_ord=11&dmmref=video_search"
		ids, err := resolveScrapeIDs([]string{direct, "FSVSS-004", direct})
		require.NoError(t, err)
		require.Equal(t, []string{direct, "FSVSS-004"}, ids)
	})
	t.Run("preserves direct URL inputs without filesystem stat or path classification", func(t *testing.T) {
		origStat := statInputFile
		t.Cleanup(func() { statInputFile = origStat })
		statInputFile = func(path string) (os.FileInfo, error) {
			t.Fatalf("statInputFile should not be called for URL input %q", path)
			return nil, os.ErrNotExist
		}

		urls := []string{
			"https://www.javlibrary.com/en/?v=javliabcdef",
			"https://www.javlibrary.com/en/?v=javliAbCdEf",
			"https://www.javlibrary.com/en/?v=javliabcdef",
			"HTTP://example.com/videos/IPX-535",
		}
		ids, err := resolveScrapeIDs(urls)
		require.NoError(t, err)
		assert.Equal(t, []string{
			"https://www.javlibrary.com/en/?v=javliabcdef",
			"https://www.javlibrary.com/en/?v=javliAbCdEf",
			"HTTP://example.com/videos/IPX-535",
		}, ids)
	})

	t.Run("preserves URL fragments inside input files while stripping comments on mixed CSV lines", func(t *testing.T) {
		urlFile := filepath.Join(tmpDir, "urls.txt")
		content := strings.Join([]string{
			"# comment, ignored",
			"https://www.javlibrary.com/en/?v=javliabcdef#details",
			"https://www.javlibrary.com/en/?v=javli111111, IPX-535 # favorite, note",
			"SSIS-123, https://www.javlibrary.com/en/?v=javli222222#top # trailing, comment",
			"ABW-123, # inline comment, skipped",
		}, "\n") + "\n"
		require.NoError(t, os.WriteFile(urlFile, []byte(content), 0o600))
		ids, err := resolveScrapeIDs([]string{urlFile})
		require.NoError(t, err)
		assert.Equal(t, []string{
			"https://www.javlibrary.com/en/?v=javliabcdef#details",
			"https://www.javlibrary.com/en/?v=javli111111",
			"IPX-535",
			"SSIS-123",
			"https://www.javlibrary.com/en/?v=javli222222#top",
			"ABW-123",
		}, ids)
	})

	t.Run("oversized file rejected", func(t *testing.T) {
		origLimit := maxInputFileBytes
		t.Cleanup(func() { maxInputFileBytes = origLimit })
		maxInputFileBytes = 8
		_, err := resolveScrapeIDs([]string{idsFile})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "exceeds maximum size")
	})
}

func TestScrapeCommand_MultiIDAndFileEndToEnd(t *testing.T) {
	t.Run("comma-separated list scrapes all IDs and closes owned DB", func(t *testing.T) {
		configPath, cfg := multiScrapeTestConfig(t)
		var out, stderr bytes.Buffer
		root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
		root.PersistentFlags().String("config", configPath, "config file")
		root.SetOut(&out)
		root.SetErr(&stderr)
		root.AddCommand(NewCommand())
		root.SetArgs([]string{"scrape", "GOOD-801, GOOD-802, good-801, GOOD-803", "--scrapers", e2emock.Name})

		require.NoError(t, root.ExecuteContext(t.Context()))
		assert.Empty(t, stderr.String())
		for _, expected := range []string{"GOOD-801", "GOOD-802", "GOOD-803", "Scraped 3/3 movies (0 failed)"} {
			assert.Contains(t, out.String(), expected)
		}
		for _, suffix := range []string{"-wal", "-shm"} {
			_, err := os.Stat(cfg.Database.DSN + suffix)
			require.True(t, os.IsNotExist(err), "owned database sidecar remains: %s", suffix)
		}

		db, err := database.New(&database.Config{Type: "sqlite", DSN: cfg.Database.DSN})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, db.Close()) })
		var count int64
		require.NoError(t, db.Model(&models.Movie{}).Count(&count).Error)
		assert.EqualValues(t, 3, count)
	})

	t.Run("input file with partial failure continues remaining IDs and returns error", func(t *testing.T) {
		configPath, _ := multiScrapeTestConfig(t)
		idsFile := filepath.Join(t.TempDir(), "ids.txt")
		require.NoError(t, os.WriteFile(idsFile, []byte("# batch\nGOOD-804\nFAIL-805\nGOOD-806\n"), 0o600))

		var out, stderr bytes.Buffer
		root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
		root.PersistentFlags().String("config", configPath, "config file")
		root.SetOut(&out)
		root.SetErr(&stderr)
		root.AddCommand(NewCommand())
		root.SetArgs([]string{"scrape", idsFile, "--scrapers", e2emock.Name})

		err := root.ExecuteContext(t.Context())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to scrape 1 of 3 movie(s)")
		assert.Contains(t, out.String(), "GOOD-804")
		assert.Contains(t, out.String(), "GOOD-806")
		assert.Contains(t, out.String(), "Scraped 2/3 movies (1 failed)")
		assert.Contains(t, stderr.String(), "Error scraping FAIL-805:")
	})

	t.Run("missing file fails before loading config or creating DB", func(t *testing.T) {
		configPath, cfg := multiScrapeTestConfig(t)
		root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
		root.PersistentFlags().String("config", configPath, "config file")
		root.AddCommand(NewCommand())
		root.SetArgs([]string{"scrape", "missing-ids.txt"})

		err := root.ExecuteContext(t.Context())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to read input file")
		_, statErr := os.Stat(cfg.Database.DSN)
		assert.ErrorIs(t, statErr, os.ErrNotExist)
	})

	t.Run("multi-ID config failure returns error before bootstrapping", func(t *testing.T) {
		configPath, cfg := multiScrapeTestConfig(t)
		cfg.Scrapers.Browser.Enabled = true
		require.NoError(t, config.Save(cfg, configPath))

		root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
		root.PersistentFlags().String("config", configPath, "config file")
		root.AddCommand(NewCommand())
		root.SetArgs([]string{"scrape", "GOOD-801, GOOD-802", "--browser-timeout", "301"})

		err := root.ExecuteContext(t.Context())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid configuration after CLI overrides")
		_, statErr := os.Stat(cfg.Database.DSN)
		assert.ErrorIs(t, statErr, os.ErrNotExist)
	})
}

func TestRunBatch_BehaviorAndCancellation(t *testing.T) {
	t.Run("borrowed deps are preserved and returns per-ID results", func(t *testing.T) {
		configPath, cfg := multiScrapeTestConfig(t)
		deps, err := commandutil.NewDependencies(cfg)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, deps.Close()) })

		cmd := NewCommand()
		require.NoError(t, cmd.Flags().Set("scrapers", e2emock.Name))

		items, err := RunBatch(t.Context(), cmd, []string{"GOOD-901", "FAIL-902", "GOOD-903"}, configPath, deps)
		require.NoError(t, err)
		require.Len(t, items, 3)
		assert.NoError(t, items[0].Err)
		require.NotNil(t, items[0].Movie)
		assert.Error(t, items[1].Err)
		assert.NoError(t, items[2].Err)
		require.NotNil(t, items[2].Movie)

		sqlDB, err := deps.DB.DB.DB()
		require.NoError(t, err)
		require.NoError(t, sqlDB.PingContext(t.Context()))
	})

	t.Run("stops before starting when context already canceled", func(t *testing.T) {
		configPath, cfg := multiScrapeTestConfig(t)
		deps, err := commandutil.NewDependencies(cfg)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, deps.Close()) })

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		cmd := NewCommand()
		require.NoError(t, cmd.Flags().Set("scrapers", e2emock.Name))

		items, err := RunBatch(ctx, cmd, []string{"GOOD-904", "GOOD-905"}, configPath, deps)
		require.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, items)
	})

	t.Run("stops mid-batch when parent context is canceled during scrape", func(t *testing.T) {
		configPath, cfg := multiScrapeTestConfig(t)
		db, err := database.New(&database.Config{Type: "sqlite", DSN: cfg.Database.DSN})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, db.Close()) })
		require.NoError(t, db.AutoMigrate())

		ctx, cancel := context.WithCancel(t.Context())
		sc := &cancelingScraper{name: e2emock.Name, cancel: cancel}
		reg := scraperutil.NewScraperRegistry()
		reg.RegisterInstance(sc)
		deps := &commandutil.CoreDeps{DB: db, ScraperRegistry: reg}

		cmd := NewCommand()
		require.NoError(t, cmd.Flags().Set("scrapers", e2emock.Name))

		items, err := RunBatch(ctx, cmd, []string{"GOOD-906", "GOOD-907"}, configPath, deps)
		require.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, items)
		assert.Equal(t, 1, sc.calls)
	})

	t.Run("recovers from panic in batch callback", func(t *testing.T) {
		configPath, cfg := multiScrapeTestConfig(t)
		deps, err := commandutil.NewDependencies(cfg)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, deps.Close()) })

		cmd := NewCommand()
		require.NoError(t, cmd.Flags().Set("scrapers", e2emock.Name))

		_, err = runScrapeBatch(t.Context(), cmd, []string{"GOOD-908"}, configPath, deps, func(BatchItemResult) {
			panic("batch boom")
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "batch boom")
	})
}

func TestRunScrapeJSON_MultiIDAndInputFile(t *testing.T) {
	t.Run("rejects comma-separated multi-ID list with JSON error envelope", func(t *testing.T) {
		configPath, _ := multiScrapeTestConfig(t)
		t.Setenv("JAVINIZER_CONFIG", configPath)

		cmd := NewCommand()
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		cmd.SetArgs([]string{"GOOD-001, GOOD-002", "--output", "json", "--scrapers", e2emock.Name})
		var buf bytes.Buffer
		cmd.SetOut(&buf)

		err := cmd.Execute()
		assert.ErrorIs(t, err, ErrJSONExit)
		var wrap jsonErrorWrapper
		require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &wrap))
		assert.Contains(t, wrap.Error.Message, "single movie ID")
	})

	t.Run("rejects missing input file with JSON error envelope", func(t *testing.T) {
		configPath, _ := multiScrapeTestConfig(t)
		t.Setenv("JAVINIZER_CONFIG", configPath)

		cmd := NewCommand()
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		cmd.SetArgs([]string{"missing.txt", "--output", "json", "--scrapers", e2emock.Name})
		var buf bytes.Buffer
		cmd.SetOut(&buf)

		err := cmd.Execute()
		assert.ErrorIs(t, err, ErrJSONExit)
		var wrap jsonErrorWrapper
		require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &wrap))
		assert.Contains(t, wrap.Error.Message, "failed to read input file")
	})

	t.Run("routes direct URL input to scraper in JSON mode without file-path error", func(t *testing.T) {
		configPath, _ := multiScrapeTestConfig(t)
		t.Setenv("JAVINIZER_CONFIG", configPath)

		cmd := NewCommand()
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		cmd.SetArgs([]string{"https://www.javlibrary.com/en/?v=javliabcdef", "--output", "json", "--scrapers", e2emock.Name})
		var buf bytes.Buffer
		cmd.SetOut(&buf)

		err := cmd.Execute()
		assert.ErrorIs(t, err, ErrJSONExit)
		var wrap jsonErrorWrapper
		require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &wrap))
		assert.NotContains(t, wrap.Error.Message, "failed to read input file")
		assert.Contains(t, wrap.Error.Message, e2emock.Name)
	})

	t.Run("accepts single-ID input file in JSON mode", func(t *testing.T) {
		configPath, _ := multiScrapeTestConfig(t)
		t.Setenv("JAVINIZER_CONFIG", configPath)
		idsFile := filepath.Join(t.TempDir(), "single.txt")
		require.NoError(t, os.WriteFile(idsFile, []byte("# one ID\nGOOD-777\n"), 0o600))

		cmd := NewCommand()
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		cmd.SetArgs([]string{idsFile, "--output", "json", "--scrapers", e2emock.Name})
		var buf bytes.Buffer
		cmd.SetOut(&buf)

		err := cmd.Execute()
		require.NoError(t, err, "output: %s", buf.String())
		var result map[string]interface{}
		require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &result))
		assert.Equal(t, "GOOD-777", result["id"])
	})
}
