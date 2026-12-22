package scrape

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/catalogname"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	_ "github.com/javinizer/javinizer-go/internal/scraper/dmm"
	"github.com/javinizer/javinizer-go/internal/scraper/e2emock"
	"github.com/javinizer/javinizer-go/internal/scraper/javlibrary"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestApplyFlagOverrides_ActressDB tests actress-db flag overrides
func TestApplyFlagOverrides_ActressDB(t *testing.T) {
	tests := []struct {
		name     string
		flagName string
		flagVal  bool
		expected bool
	}{
		{"enable actress-db", "actress-db", true, true},
		{"disable no-actress-db", "no-actress-db", true, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := NewCommand()
			cfg := config.DefaultConfig(nil, nil)
			cfg.Metadata.ActressDatabase.Enabled = !tt.expected

			err := cmd.Flags().Set(tt.flagName, fmt.Sprintf("%t", tt.flagVal))
			require.NoError(t, err)

			ApplyFlagOverrides(cmd, cfg)

			assert.Equal(t, tt.expected, cfg.Metadata.ActressDatabase.Enabled,
				"Flag %s should set ActressDatabase.Enabled to %t", tt.flagName, tt.expected)
		})
	}
}

// TestApplyFlagOverrides_GenreReplacement tests genre-replacement flag overrides
func TestApplyFlagOverrides_GenreReplacement(t *testing.T) {
	tests := []struct {
		name     string
		flagName string
		flagVal  bool
		expected bool
	}{
		{"enable genre-replacement", "genre-replacement", true, true},
		{"disable no-genre-replacement", "no-genre-replacement", true, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := NewCommand()
			cfg := config.DefaultConfig(nil, nil)
			cfg.Metadata.GenreReplacement.Enabled = !tt.expected

			err := cmd.Flags().Set(tt.flagName, fmt.Sprintf("%t", tt.flagVal))
			require.NoError(t, err)

			ApplyFlagOverrides(cmd, cfg)

			assert.Equal(t, tt.expected, cfg.Metadata.GenreReplacement.Enabled,
				"Flag %s should set GenreReplacement.Enabled to %t", tt.flagName, tt.expected)
		})
	}
}

// DMM-specific flag tests (scrape-actress, browser, browser-timeout) are restored
// now that ScraperSettings has the required fields (ScrapeActress *bool, UseBrowser bool).

func TestApplyFlagOverrides_ScrapeActress(t *testing.T) {
	tests := []struct {
		name     string
		flagName string
		flagVal  bool
		expected bool
	}{
		{"enable scrape-actress", "scrape-actress", true, true},
		{"disable no-scrape-actress", "no-scrape-actress", true, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := NewCommand()
			cfg := config.DefaultConfig(nil, nil)

			err := cmd.Flags().Set(tt.flagName, fmt.Sprintf("%t", tt.flagVal))
			require.NoError(t, err)

			ApplyFlagOverrides(cmd, cfg)

			require.NotNil(t, cfg.Scrapers.Overrides["dmm"], "dmm override should exist")
			require.NotNil(t, cfg.Scrapers.Overrides["dmm"].ScrapeActress, "ScrapeActress should be set")
			assert.Equal(t, tt.expected, *cfg.Scrapers.Overrides["dmm"].ScrapeActress)
		})
	}
}

func TestApplyFlagOverrides_Browser(t *testing.T) {
	tests := []struct {
		name     string
		flagName string
		flagVal  bool
		expected bool
	}{
		{"enable browser", "browser", true, true},
		{"disable no-browser", "no-browser", true, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := NewCommand()
			cfg := config.DefaultConfig(nil, nil)

			err := cmd.Flags().Set(tt.flagName, fmt.Sprintf("%t", tt.flagVal))
			require.NoError(t, err)

			ApplyFlagOverrides(cmd, cfg)

			require.NotNil(t, cfg.Scrapers.Overrides["dmm"], "dmm override should exist")
			assert.Equal(t, tt.expected, cfg.Scrapers.Overrides["dmm"].UseBrowser)
		})
	}
}

func TestNewCommand_ArgsValidator(t *testing.T) {
	cmd := NewCommand()
	err := cmd.Args(cmd, []string{"TEST-001"})
	require.NoError(t, err)
	err = cmd.Args(cmd, []string{})
	require.Error(t, err)
	err = cmd.Args(cmd, []string{"TEST-001", "TEST-002"})
	require.NoError(t, err)

	jsonCmd := NewCommand()
	require.NoError(t, jsonCmd.Flags().Set("output", "json"))
	err = jsonCmd.Args(jsonCmd, []string{"TEST-001", "extra"})
	require.ErrorIs(t, err, ErrJSONExit)
}

func nameCatalogFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "names.db")
	db, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TABLE actresses (id INTEGER PRIMARY KEY,first_name TEXT,last_name TEXT,japanese_name TEXT,verified BOOLEAN,origin TEXT,ambiguity_quarantined BOOLEAN);
 CREATE TABLE actress_aliases (alias_name TEXT, canonical_name TEXT);
 INSERT INTO actresses VALUES (1,'Shiori','Yorimoto','依本しおり',1,'user',0),(2,'Jenna','Jameson','ジェナ ジェイムソン',1,'import',0);`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	return path
}

func catalogRawFixture() *models.ScraperResult {
	return &models.ScraperResult{Source: "javlibrary", Actresses: []models.ActressInfo{
		{DMMID: 123, FirstName: "Yorimoto", LastName: "Shiori", ThumbURL: "https://example.invalid/thumb.jpg"}, {FirstName: "Jenna", LastName: "Jameson"}, {JapaneseName: "依本しおり"}, {FirstName: "RION"},
	}, CastNameEvidence: []models.CastNameEvidence{
		{SourceID: "aa6sc", DisplayName: "Yorimoto Shiori"}, {SourceID: "jnka", DisplayName: "Jenna Jameson"}, {SourceID: "native", DisplayName: "依本しおり"}, {SourceID: "stage", DisplayName: "RION"},
	}}
}

func TestCatalogNameOutputDoesNotMutateRaw(t *testing.T) {
	snapshot, err := catalogname.Load(context.Background(), nameCatalogFixture(t))
	require.NoError(t, err)
	raw := catalogRawFixture()
	before := raw.Clone()
	out := enrichCatalogNames(raw, snapshot)
	require.Equal(t, before, raw)
	require.Equal(t, "Shiori", out.Enriched.Actresses[0].FirstName)
	require.Equal(t, "Yorimoto", out.Enriched.Actresses[0].LastName)
	require.True(t, out.Decisions[0].Applied)
	require.Equal(t, raw.Actresses[0].DMMID, out.Enriched.Actresses[0].DMMID)
	require.Equal(t, raw.Actresses[0].ThumbURL, out.Enriched.Actresses[0].ThumbURL)
	require.Equal(t, "catalog_consistent", out.Decisions[0].Confidence)
	require.False(t, out.Decisions[1].Applied)
	require.Equal(t, raw.Actresses[2:], out.Enriched.Actresses[2:])
	require.Equal(t, "native_name_preserved", out.Decisions[2].Reason)
	raw.CastNameEvidence[0].ManualOverride = true
	out = enrichCatalogNames(raw, snapshot)
	require.Equal(t, raw.Actresses[0], out.Enriched.Actresses[0])
	require.Equal(t, "manual_override_preserved", out.Decisions[0].Reason)
	raw.CastNameEvidence[0].ManualOverride = false
	raw.CastNameEvidence[0].SourceID = ""
	out = enrichCatalogNames(raw, snapshot)
	require.Equal(t, "missing_source_evidence", out.Decisions[0].Reason)
	raw.CastNameEvidence[0].SourceID = "aa6sc"
	raw.CastNameEvidence[0].DisplayName = "山田 花子"
	out = enrichCatalogNames(raw, snapshot)
	require.Equal(t, "native_name_preserved", out.Decisions[0].Reason, "decoded native evidence must not be enriched even when raw parser saw entities")
	require.Equal(t, raw.Actresses[0], out.Enriched.Actresses[0])
	raw.CastNameEvidence = nil
	out = enrichCatalogNames(raw, snapshot)
	require.Equal(t, raw.Actresses, out.Enriched.Actresses)
	raw = catalogRawFixture()
	raw.Source = "other"
	require.Equal(t, raw.Actresses, enrichCatalogNames(raw, snapshot).Enriched.Actresses)
}

func TestCatalogNamesCLIValidation(t *testing.T) {
	for _, args := range [][]string{
		{"X", "--catalog-names", "catalog.db"},
		{"X", "--output", "json", "--scrapers", "javlibrary", "--catalog-names="},
		{"X", "--output", "json", "--scrapers", "r18dev", "--catalog-names", "catalog.db"},
		{"X", "--output", "json", "--scrapers", "javlibrary", "--catalog-names", filepath.Join(t.TempDir(), "missing.db")},
	} {
		cmd := NewCommand()
		cmd.SetArgs(args)
		var b bytes.Buffer
		cmd.SetOut(&b)
		cmd.SetErr(&b)
		require.Error(t, cmd.Execute())
	}
}

func TestCatalogNamesCLIRealSourceFixture(t *testing.T) {
	// Instantiate the real parser directly in the test bootstrap so the
	// production provider-host allowlist remains unchanged for loopback fixtures.
	original := bootstrapQueryOnlyDeps
	t.Cleanup(func() { bootstrapQueryOnlyDeps = original })
	bootstrapQueryOnlyDeps = func(cfg *config.Config) (*commandutil.CoreDeps, error) {
		registry := scraperutil.NewScraperRegistry()
		javlibrary.Register(registry)
		registration, ok := registry.Get("javlibrary")
		require.True(t, ok)
		instance, err := registration.Constructor(scraperutil.ScraperDeps{Settings: *cfg.Scrapers.Overrides["javlibrary"]})
		if err != nil {
			return nil, err
		}
		registry.RegisterInstance(instance)
		return &commandutil.CoreDeps{ScraperRegistry: registry}, nil
	}
	path := nameCatalogFixture(t)
	db, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO actresses VALUES(3,'花子','山田','山田花子',1,'user',0)`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		require.Equal(t, "/en/vl_searchbyid.php", r.URL.Path)
		_, _ = w.Write([]byte(`<html><head><title>HJMO-732 Source-shaped fixture - JAVLibrary</title></head><body><div id="video_info"></div>
<span class="star"><a href="vl_star.php?s=aa6sc" rel="tag">Yorimoto Shiori</a></span>
<span class="star"><a href="vl_star.php?s=jnka" rel="tag">Jenna Jameson</a></span>
<span class="star"><a href="vl_star.php?s=native">&#x5c71;&#x7530; &#x82b1;&#x5b50;</a></span></body></html>`))
	}))
	defer server.Close()
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	configText := "config_version: 3\nlogging:\n  output: stderr\nscrapers:\n  priority: [javlibrary]\n  javlibrary:\n    enabled: true\n    language: en\n    base_url: " + server.URL + "\n"
	require.NoError(t, os.WriteFile(configPath, []byte(configText), 0600))
	t.Setenv("JAVINIZER_CONFIG", configPath)
	for _, override := range []bool{false, true} {
		if override {
			require.NoError(t, os.WriteFile(configPath, []byte(configText+"    actress_name_overrides:\n      aa6sc:\n        source_name: Yorimoto Shiori\n        first_name: Yorimoto\n        last_name: Shiori\n"), 0600))
		}
		cmd := NewCommand()
		cmd.SetArgs([]string{"HJMO-732", "--output", "json", "--scrapers", "javlibrary", "--catalog-names", path})
		var b bytes.Buffer
		cmd.SetOut(&b)
		require.NoError(t, cmd.Execute(), b.String())
		var out catalogNameOutput
		require.NoError(t, json.Unmarshal(b.Bytes(), &out))
		require.Len(t, out.Enriched.Actresses, 3)
		require.Equal(t, "Yorimoto", out.Raw.Actresses[0].FirstName)
		if override {
			require.Equal(t, "Yorimoto", out.Enriched.Actresses[0].FirstName)
			require.Equal(t, "manual_override_preserved", out.Decisions[0].Reason)
		} else {
			require.Equal(t, "Shiori", out.Enriched.Actresses[0].FirstName)
		}
		require.Equal(t, "Jenna", out.Enriched.Actresses[1].FirstName)
		require.Equal(t, out.Raw.Actresses[2], out.Enriched.Actresses[2])
		require.Equal(t, "native_name_preserved", out.Decisions[2].Reason)
	}
	require.EqualValues(t, 2, requests.Load(), "one source request per invocation, no profile enrichment calls")
}

func TestRemoveStdoutFromLogOutput(t *testing.T) {
	assert.Equal(t, "", removeStdoutFromLogOutput(""))
	assert.Equal(t, "", removeStdoutFromLogOutput("stdout"))
	assert.Equal(t, "file.log", removeStdoutFromLogOutput("stdout,file.log"))
	assert.Equal(t, "file.log", removeStdoutFromLogOutput("file.log,stdout"))
	assert.Equal(t, "file.log,stderr", removeStdoutFromLogOutput("stdout,file.log,stderr"))
	assert.Equal(t, "file.log", removeStdoutFromLogOutput("file.log"))
}

func TestScraperErrorToEnvelope_NilError(t *testing.T) {
	e := scraperErrorToEnvelope(nil)
	assert.Equal(t, "unknown", e.Kind)
}

func TestScraperErrorToEnvelope_UsesErrorWhenMessageEmpty(t *testing.T) {
	e := scraperErrorToEnvelope(&models.ScraperError{Scraper: "test", StatusCode: 500})
	assert.NotEmpty(t, e.Message)
}

func TestValidateJSONMode_EmptyScraperName(t *testing.T) {
	err := validateJSONMode([]string{""}, false)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "non-empty")
}

func TestRunScrapeJSON_Verbose(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	cfgContent := "config_version: 3\ndatabase:\n  dsn: " + filepath.Join(tmpDir, "javinizer.db") + "\n  type: sqlite\nscrapers:\n  priority:\n    - e2emock\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgContent), 0o600))
	t.Setenv("JAVINIZER_CONFIG", cfgPath)

	cmd := NewCommand()
	cmd.PersistentFlags().BoolP("verbose", "v", false, "")
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{"GOOD-001", "--output", "json", "--scrapers", "e2emock", "-v"})
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	err := cmd.Execute()
	require.NoError(t, err, "output: %s", buf.String())
	var result map[string]interface{}
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &result))
	assert.Equal(t, "e2emock", result["source"])
}

func TestRunScrapeJSON_ValidationNoScrapers(t *testing.T) {
	cmd := NewCommand()
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{"TEST-001", "--output", "json"})
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	err := cmd.Execute()
	require.Error(t, err)
	output := buf.String()
	assert.Contains(t, output, "exactly one scraper")
}

func TestRunScrapeJSON_ExplicitEmptyOutputRejected(t *testing.T) {
	cmd := NewCommand()
	cmd.SetArgs([]string{"TEST-001", "--output="})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid output value")
}

func TestRunScrapeJSON_LoggerErrorEmitsJSON(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	tmpDir := t.TempDir()
	logDir := filepath.Join(tmpDir, "logdir")
	require.NoError(t, os.Mkdir(logDir, 0o755))
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	cfgContent := "config_version: 3\nlogging:\n  level: info\n  output: " + strconv.Quote(logDir) + "\nscrapers:\n  priority:\n    - e2emock\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgContent), 0o600))
	t.Setenv("JAVINIZER_CONFIG", cfgPath)
	cmd := NewCommand()
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{"GOOD-001", "--output", "json", "--scrapers", "e2emock"})
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	err := cmd.Execute()
	assert.Equal(t, ErrJSONExit, err)
	var wrap jsonErrorWrapper
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &wrap))
	assert.Contains(t, wrap.Error.Message, "failed to initialize logger")
}

func TestRunScrapeJSON_MissingFlagValueBeforeOutputEmitsJSON(t *testing.T) {
	originalArgs := os.Args
	t.Cleanup(func() { os.Args = originalArgs })
	os.Args = []string{"javinizer", "scrape", "TEST-001", "--scrapers", "--output", "json"}
	cmd := NewCommand()
	cmd.SetArgs([]string{"TEST-001", "--scrapers", "--output", "json"})
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	err := cmd.Execute()
	assert.Equal(t, ErrJSONExit, err)
	var wrap jsonErrorWrapper
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &wrap))
	assert.Contains(t, wrap.Error.Message, "needs an argument")
}

func TestRunScrapeJSON_UnknownFlagBeforeOutputEqualsEmitsJSON(t *testing.T) {
	originalArgs := os.Args
	t.Cleanup(func() { os.Args = originalArgs })
	os.Args = []string{"javinizer", "scrape", "TEST-001", "--unknown", "--output=json"}
	cmd := NewCommand()
	cmd.SetArgs([]string{"TEST-001", "--unknown", "--output=json"})
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	err := cmd.Execute()
	assert.Equal(t, ErrJSONExit, err)
	var wrap jsonErrorWrapper
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &wrap))
	assert.Contains(t, wrap.Error.Message, "unknown flag")
}

func TestValidation_JSONRejectsForce(t *testing.T) {
	err := validateJSONMode([]string{"r18dev"}, true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--force")
}

func TestRunMissingArgumentRecoversWithoutCreatingConfig(t *testing.T) {
	for _, args := range [][]string{nil, {}} {
		configPath := filepath.Join(t.TempDir(), "not-created.yaml")
		movie, results, err := Run(t.Context(), NewCommand(), args, configPath, nil)
		require.Nil(t, movie)
		require.Nil(t, results)
		require.ErrorContains(t, err, "panic: runtime error: index out of range")
		require.NotContains(t, err.Error(), "goroutine ", "callers must not receive the recovery stack")
		_, statErr := os.Stat(configPath)
		require.ErrorIs(t, statErr, os.ErrNotExist, "invalid input must fail before configuration initialization")
	}
}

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

func TestRunScrape_FlagErrorNonJSON(t *testing.T) {
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	os.Args = []string{"javinizer", "scrape", "TEST-001", "--bogus-flag"}
	cmd := NewCommand()
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{"TEST-001", "--bogus-flag"})
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	err := cmd.Execute()
	require.Error(t, err)
	assert.NotEqual(t, ErrJSONExit, err)
	assert.Contains(t, err.Error(), "unknown flag")
}

func TestRunScrapeJSON_StderrLoggerFallback(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	orig := initJSONStderrLogger
	t.Cleanup(func() { initJSONStderrLogger = orig })
	initJSONStderrLogger = func(*logging.Config) error { return errors.New("logger boom") }
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	cfgContent := "config_version: 3\ndatabase:\n  dsn: " + filepath.Join(tmpDir, "javinizer.db") + "\n  type: sqlite\nscrapers:\n  priority:\n    - e2emock\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgContent), 0o600))
	t.Setenv("JAVINIZER_CONFIG", cfgPath)
	cmd := NewCommand()
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{"GOOD-001", "--output", "json", "--scrapers", "e2emock"})
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	err := cmd.Execute()
	require.NoError(t, err, "output: %s", buf.String())
	var result map[string]interface{}
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &result))
	assert.Equal(t, "e2emock", result["source"])
}

func TestRunScrapeJSON_LogOutputStdoutFallback(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	tmpDir := t.TempDir()
	t.Cleanup(func() { logging.CloseLogger() })
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	dbPath := filepath.ToSlash(filepath.Join(tmpDir, "javinizer.db"))
	cfgContent := "config_version: 3\nlogging:\n  output: stdout\ndatabase:\n  dsn: " + dbPath + "\n  type: sqlite\nscrapers:\n  priority:\n    - e2emock\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgContent), 0o600))
	t.Setenv("JAVINIZER_CONFIG", cfgPath)
	cmd := NewCommand()
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{"GOOD-001", "--output", "json", "--scrapers", "e2emock"})
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	err := cmd.Execute()
	require.NoError(t, err, "output: %s", buf.String())
	var result map[string]interface{}
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &result))
	assert.Equal(t, "e2emock", result["source"])
}

func TestRunScrapeJSON_BootstrapFailure(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	orig := bootstrapQueryOnlyDeps
	t.Cleanup(func() { bootstrapQueryOnlyDeps = orig })
	bootstrapQueryOnlyDeps = func(cfg *config.Config) (*commandutil.CoreDeps, error) {
		return nil, errors.New("bootstrap boom")
	}
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	cfgContent := "config_version: 3\ndatabase:\n  dsn: " + filepath.Join(tmpDir, "javinizer.db") + "\n  type: sqlite\nscrapers:\n  priority:\n    - e2emock\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgContent), 0o600))
	t.Setenv("JAVINIZER_CONFIG", cfgPath)
	cmd := NewCommand()
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{"GOOD-001", "--output", "json", "--scrapers", "e2emock"})
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	err := cmd.Execute()
	assert.Equal(t, ErrJSONExit, err)
	var wrap jsonErrorWrapper
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &wrap))
	assert.Contains(t, wrap.Error.Message, "failed to bootstrap")
}

func TestRunScrapeJSON_ContextErrorAfterQuery(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	cfgContent := "config_version: 3\ndatabase:\n  dsn: " + filepath.Join(tmpDir, "javinizer.db") + "\n  type: sqlite\nscrapers:\n  priority:\n    - e2emock\n  request_timeout_seconds: 60\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgContent), 0o600))
	t.Setenv("JAVINIZER_CONFIG", cfgPath)
	cmd := NewCommand()
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{"GOOD-001", "--output", "json", "--scrapers", "e2emock"})
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := cmd.ExecuteContext(ctx)
	assert.Equal(t, ErrJSONExit, err)
	var wrap jsonErrorWrapper
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &wrap))
	assert.Equal(t, "unavailable", wrap.Error.Kind)
}

func TestRunScrapeJSON_NilResult(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	cfgContent := "config_version: 3\ndatabase:\n  dsn: " + filepath.Join(tmpDir, "javinizer.db") + "\n  type: sqlite\nscrapers:\n  priority:\n    - e2emock\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgContent), 0o600))
	t.Setenv("JAVINIZER_CONFIG", cfgPath)
	cmd := NewCommand()
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{"NIL-001", "--output", "json", "--scrapers", "e2emock"})
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	err := cmd.Execute()
	assert.Equal(t, ErrJSONExit, err)
	var wrap jsonErrorWrapper
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &wrap))
	assert.Contains(t, wrap.Error.Message, "scraper returned no result")
}

func TestRunScrapeJSON_MarshalFailure(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	orig := marshalScraperResult
	t.Cleanup(func() { marshalScraperResult = orig })
	marshalScraperResult = func(any) ([]byte, error) { return nil, errors.New("marshal boom") }
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	cfgContent := "config_version: 3\ndatabase:\n  dsn: " + filepath.Join(tmpDir, "javinizer.db") + "\n  type: sqlite\nscrapers:\n  priority:\n    - e2emock\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgContent), 0o600))
	t.Setenv("JAVINIZER_CONFIG", cfgPath)
	cmd := NewCommand()
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{"GOOD-001", "--output", "json", "--scrapers", "e2emock"})
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	err := cmd.Execute()
	assert.Equal(t, ErrJSONExit, err)
	var wrap jsonErrorWrapper
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &wrap))
	assert.Contains(t, wrap.Error.Message, "failed to marshal result")
}

func TestOpenScrapeWorkflow_FactoryConfigError(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "javinizer.db")
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	cfgContent := "config_version: 3\ndatabase:\n  dsn: " + filepath.ToSlash(dbPath) + "\n  type: sqlite\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgContent), 0o600))

	cmd := NewCommand()
	_, _, _, err = openScrapeWorkflow(context.Background(), cmd, cfgPath, &commandutil.CoreDeps{
		DB:              db,
		ScraperRegistry: nil,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create factory config")
}

func TestOpenScrapeWorkflow_BootstrapError(t *testing.T) {
	tmpDir := t.TempDir()
	blocker := filepath.Join(tmpDir, "not-a-dir")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	cfgContent := "config_version: 3\ndatabase:\n  dsn: " + filepath.ToSlash(filepath.Join(blocker, "javinizer.db")) + "\n  type: sqlite\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgContent), 0o600))

	_, _, _, err := openScrapeWorkflow(context.Background(), NewCommand(), cfgPath, nil)
	require.ErrorContains(t, err, "failed to bootstrap")
}
