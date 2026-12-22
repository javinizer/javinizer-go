package scrape

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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

func TestApplyFlagOverrides(t *testing.T) {
	for _, tc := range []struct {
		flag  string
		want  bool
		check func(*testing.T, *config.Config, bool)
	}{
		{"actress-db", true, func(t *testing.T, c *config.Config, w bool) { assert.Equal(t, w, c.Metadata.ActressDatabase.Enabled) }},
		{"no-actress-db", false, func(t *testing.T, c *config.Config, w bool) { assert.Equal(t, w, c.Metadata.ActressDatabase.Enabled) }},
		{"genre-replacement", true, func(t *testing.T, c *config.Config, w bool) { assert.Equal(t, w, c.Metadata.GenreReplacement.Enabled) }},
		{"no-genre-replacement", false, func(t *testing.T, c *config.Config, w bool) { assert.Equal(t, w, c.Metadata.GenreReplacement.Enabled) }},
		{"scrape-actress", true, func(t *testing.T, c *config.Config, w bool) {
			assert.Equal(t, w, *c.Scrapers.Overrides["dmm"].ScrapeActress)
		}},
		{"no-scrape-actress", false, func(t *testing.T, c *config.Config, w bool) {
			assert.Equal(t, w, *c.Scrapers.Overrides["dmm"].ScrapeActress)
		}},
		{"browser", true, func(t *testing.T, c *config.Config, w bool) {
			assert.Equal(t, w, c.Scrapers.Overrides["dmm"].UseBrowser)
		}},
		{"no-browser", false, func(t *testing.T, c *config.Config, w bool) {
			assert.Equal(t, w, c.Scrapers.Overrides["dmm"].UseBrowser)
		}},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			cmd, cfg := NewCommand(), config.DefaultConfig(nil, nil)
			cfg.Metadata.ActressDatabase.Enabled, cfg.Metadata.GenreReplacement.Enabled = !tc.want, !tc.want
			require.NoError(t, cmd.Flags().Set(tc.flag, "true"))
			ApplyFlagOverrides(cmd, cfg)
			tc.check(t, cfg, tc.want)
		})
	}
}

func TestNewCommand_ArgsValidator(t *testing.T) {
	cmd, jsonCmd := NewCommand(), NewCommand()
	require.NoError(t, cmd.Args(cmd, []string{"TEST-001"}))
	require.Error(t, cmd.Args(cmd, []string{}))
	require.NoError(t, cmd.Args(cmd, []string{"TEST-001", "TEST-002"}))
	require.NoError(t, jsonCmd.Flags().Set("output", "json"))
	require.ErrorIs(t, jsonCmd.Args(jsonCmd, []string{"TEST-001", "extra"}), ErrJSONExit)
}

func nameCatalogFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "names.db")
	db, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TABLE actresses (id INTEGER PRIMARY KEY,first_name TEXT,last_name TEXT,japanese_name TEXT,verified BOOLEAN,origin TEXT,ambiguity_quarantined BOOLEAN);CREATE TABLE actress_aliases (alias_name TEXT, canonical_name TEXT);INSERT INTO actresses VALUES (1,'Shiori','Yorimoto','依本しおり',1,'user',0),(2,'Jenna','Jameson','ジェナ ジェイムソン',1,'import',0);`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	return path
}

func catalogRawFixture() *models.ScraperResult {
	return &models.ScraperResult{
		Source:    "javlibrary",
		Actresses: []models.ActressInfo{{DMMID: 123, FirstName: "Yorimoto", LastName: "Shiori", ThumbURL: "https://example.invalid/thumb.jpg"}, {FirstName: "Jenna", LastName: "Jameson"}, {JapaneseName: "依本しおり"}, {FirstName: "RION"}},
		CastNameEvidence: []models.CastNameEvidence{
			{SourceID: "aa6sc", DisplayName: "Yorimoto Shiori"}, {SourceID: "jnka", DisplayName: "Jenna Jameson"},
			{SourceID: "native", DisplayName: "依本しおり"}, {SourceID: "stage", DisplayName: "RION"},
		},
	}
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
	raw.CastNameEvidence[0].ManualOverride, raw.CastNameEvidence[0].SourceID = false, ""
	require.Equal(t, "missing_source_evidence", enrichCatalogNames(raw, snapshot).Decisions[0].Reason)
	raw.CastNameEvidence[0].SourceID, raw.CastNameEvidence[0].DisplayName = "aa6sc", "山田 花子"
	out = enrichCatalogNames(raw, snapshot)
	require.Equal(t, "native_name_preserved", out.Decisions[0].Reason)
	require.Equal(t, raw.Actresses[0], out.Enriched.Actresses[0])
	raw.CastNameEvidence = nil
	require.Equal(t, raw.Actresses, enrichCatalogNames(raw, snapshot).Enriched.Actresses)
	raw = catalogRawFixture()
	raw.Source = "other"
	require.Equal(t, raw.Actresses, enrichCatalogNames(raw, snapshot).Enriched.Actresses)
}

func TestCatalogNamesCLIValidationAndRealSourceFixture(t *testing.T) {
	for _, args := range [][]string{
		{"X", "--catalog-names", "catalog.db"}, {"X", "--output", "json", "--scrapers", "javlibrary", "--catalog-names="},
		{"X", "--output", "json", "--scrapers", "r18dev", "--catalog-names", "catalog.db"},
		{"X", "--output", "json", "--scrapers", "javlibrary", "--catalog-names", filepath.Join(t.TempDir(), "missing.db")},
	} {
		cmd := NewCommand()
		cmd.SetArgs(args)
		cmd.SetOut(new(bytes.Buffer))
		cmd.SetErr(new(bytes.Buffer))
		require.Error(t, cmd.Execute())
	}

	original := bootstrapQueryOnlyDeps
	t.Cleanup(func() { bootstrapQueryOnlyDeps = original })
	bootstrapQueryOnlyDeps = func(cfg *config.Config) (*commandutil.CoreDeps, error) {
		registry := scraperutil.NewScraperRegistry()
		javlibrary.Register(registry)
		reg, ok := registry.Get("javlibrary")
		require.True(t, ok)
		inst, err := reg.Constructor(scraperutil.ScraperDeps{Settings: *cfg.Scrapers.Overrides["javlibrary"]})
		if err != nil {
			return nil, err
		}
		registry.RegisterInstance(inst)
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
		_, _ = w.Write([]byte(`<html><head><title>HJMO-732 - JAVLibrary</title></head><body><div id="video_info"></div><span class="star"><a href="vl_star.php?s=aa6sc" rel="tag">Yorimoto Shiori</a></span><span class="star"><a href="vl_star.php?s=jnka" rel="tag">Jenna Jameson</a></span><span class="star"><a href="vl_star.php?s=native">&#x5c71;&#x7530; &#x82b1;&#x5b50;</a></span></body></html>`))
	}))
	defer server.Close()
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	configText := "config_version: 3\nlogging:\n  output: stderr\nscrapers:\n  priority: [javlibrary]\n  javlibrary:\n    enabled: true\n    language: en\n    base_url: " + server.URL + "\n"
	require.NoError(t, os.WriteFile(configPath, []byte(configText), 0o600))
	t.Setenv("JAVINIZER_CONFIG", configPath)
	for _, override := range []bool{false, true} {
		if override {
			require.NoError(t, os.WriteFile(configPath, []byte(configText+"    actress_name_overrides:\n      aa6sc:\n        source_name: Yorimoto Shiori\n        first_name: Yorimoto\n        last_name: Shiori\n"), 0o600))
		}
		outStr, err := execScrapeJSON(nil, false, "HJMO-732", "--output", "json", "--scrapers", "javlibrary", "--catalog-names", path)
		require.NoError(t, err, outStr)
		var out catalogNameOutput
		require.NoError(t, json.Unmarshal([]byte(outStr), &out))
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
	require.EqualValues(t, 2, requests.Load())
}

func TestSmallHelpers(t *testing.T) {
	for _, tc := range [][2]string{{"", ""}, {"stdout", ""}, {"stdout,file.log", "file.log"}, {"file.log,stdout", "file.log"}, {"stdout,file.log,stderr", "file.log,stderr"}, {"file.log", "file.log"}} {
		assert.Equal(t, tc[1], removeStdoutFromLogOutput(tc[0]))
	}
	assert.Equal(t, "unknown", scraperErrorToEnvelope(nil).Kind)
	assert.NotEmpty(t, scraperErrorToEnvelope(&models.ScraperError{Scraper: "test", StatusCode: 500}).Message)
	assert.ErrorContains(t, validateJSONMode([]string{""}, false), "non-empty")
	assert.ErrorContains(t, validateJSONMode([]string{"r18dev"}, true), "--force")
}

func writeE2EMockConfig(t *testing.T, extra string) string {
	t.Helper()
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("config_version: 3\ndatabase:\n  dsn: "+filepath.ToSlash(filepath.Join(dir, "javinizer.db"))+"\n  type: sqlite\nscrapers:\n  priority:\n    - e2emock\n"+extra), 0o600))
	t.Setenv("JAVINIZER_CONFIG", cfgPath)
	return cfgPath
}

func execScrapeJSON(ctx context.Context, verbose bool, args ...string) (string, error) {
	cmd := NewCommand()
	if verbose {
		cmd.PersistentFlags().BoolP("verbose", "v", false, "")
	}
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetArgs(args)
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	var err error
	if ctx != nil {
		err = cmd.ExecuteContext(ctx)
	} else {
		err = cmd.Execute()
	}
	return buf.String(), err
}

func TestRunScrapeJSON_SuccessVariants(t *testing.T) {
	for _, tc := range []struct {
		name, key, want string
		verbose         bool
		setup           func(*testing.T) []string
	}{
		{"verbose", "source", "e2emock", true, func(t *testing.T) []string {
			writeE2EMockConfig(t, "")
			return []string{"GOOD-001", "--output", "json", "--scrapers", "e2emock", "-v"}
		}},
		{"stderr logger fallback", "source", "e2emock", false, func(t *testing.T) []string {
			orig := initJSONStderrLogger
			t.Cleanup(func() { initJSONStderrLogger = orig })
			initJSONStderrLogger = func(*logging.Config) error { return errors.New("logger boom") }
			writeE2EMockConfig(t, "")
			return []string{"GOOD-001", "--output", "json", "--scrapers", "e2emock"}
		}},
		{"log output stdout fallback", "source", "e2emock", false, func(t *testing.T) []string {
			t.Cleanup(logging.CloseLogger)
			writeE2EMockConfig(t, "logging:\n  output: stdout\n")
			return []string{"GOOD-001", "--output", "json", "--scrapers", "e2emock"}
		}},
		{"single-ID input file", "id", "GOOD-777", false, func(t *testing.T) []string {
			cfgPath, _ := multiScrapeTestConfig(t)
			t.Setenv("JAVINIZER_CONFIG", cfgPath)
			idsFile := filepath.Join(t.TempDir(), "single.txt")
			require.NoError(t, os.WriteFile(idsFile, []byte("# one ID\nGOOD-777\n"), 0o600))
			return []string{idsFile, "--output", "json", "--scrapers", e2emock.Name}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := execScrapeJSON(nil, tc.verbose, tc.setup(t)...)
			require.NoError(t, err, "output: %s", out)
			var res map[string]any
			require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(out)), &res))
			assert.Equal(t, tc.want, res[tc.key])
		})
	}
}

func TestRunScrapeJSON_ErrorEnvelopes(t *testing.T) {
	out, err := execScrapeJSON(nil, false, "TEST-001", "--output", "json")
	require.Error(t, err)
	assert.Contains(t, out, "exactly one scraper")
	_, err = execScrapeJSON(nil, false, "TEST-001", "--output=")
	require.ErrorContains(t, err, "invalid output value")

	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"TEST-001", "--scrapers", "--output", "json"}, "needs an argument"},
		{[]string{"TEST-001", "--unknown", "--output=json"}, "unknown flag"},
	} {
		os.Args = append([]string{"javinizer", "scrape"}, tc.args...)
		out, err = execScrapeJSON(nil, false, tc.args...)
		assert.Equal(t, ErrJSONExit, err)
		var wrap jsonErrorWrapper
		require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(out)), &wrap))
		assert.Contains(t, wrap.Error.Message, tc.want)
	}
	os.Args = []string{"javinizer", "scrape", "TEST-001", "--bogus-flag"}
	_, err = execScrapeJSON(nil, false, "TEST-001", "--bogus-flag")
	require.ErrorContains(t, err, "unknown flag")
	assert.NotEqual(t, ErrJSONExit, err)

	for _, tc := range []struct {
		name, id, kind, wantMsg, notMsg string
		setup                           func(*testing.T) context.Context
	}{
		{"logger error", "GOOD-001", "", "failed to initialize logger", "", func(t *testing.T) context.Context {
			logDir := filepath.Join(t.TempDir(), "logdir")
			require.NoError(t, os.Mkdir(logDir, 0o755))
			t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
			cfgPath := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(cfgPath, []byte("config_version: 3\nlogging:\n  level: info\n  output: "+strconv.Quote(logDir)+"\nscrapers:\n  priority:\n    - e2emock\n"), 0o600))
			t.Setenv("JAVINIZER_CONFIG", cfgPath)
			return nil
		}},
		{"bootstrap failure", "GOOD-001", "", "failed to bootstrap", "", func(t *testing.T) context.Context {
			orig := bootstrapQueryOnlyDeps
			t.Cleanup(func() { bootstrapQueryOnlyDeps = orig })
			bootstrapQueryOnlyDeps = func(*config.Config) (*commandutil.CoreDeps, error) { return nil, errors.New("bootstrap boom") }
			writeE2EMockConfig(t, "")
			return nil
		}},
		{"canceled context", "GOOD-001", "unavailable", "", "", func(t *testing.T) context.Context {
			writeE2EMockConfig(t, "  request_timeout_seconds: 60\n")
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx
		}},
		{"nil result", "NIL-001", "", "scraper returned no result", "", func(t *testing.T) context.Context { writeE2EMockConfig(t, ""); return nil }},
		{"marshal failure", "GOOD-001", "", "failed to marshal result", "", func(t *testing.T) context.Context {
			orig := marshalScraperResult
			t.Cleanup(func() { marshalScraperResult = orig })
			marshalScraperResult = func(any) ([]byte, error) { return nil, errors.New("marshal boom") }
			writeE2EMockConfig(t, "")
			return nil
		}},
		{"multi-ID rejected", "GOOD-001, GOOD-002", "", "single movie ID", "", func(t *testing.T) context.Context {
			p, _ := multiScrapeTestConfig(t)
			t.Setenv("JAVINIZER_CONFIG", p)
			return nil
		}},
		{"missing input file", "missing.txt", "", "failed to read input file", "", func(t *testing.T) context.Context {
			p, _ := multiScrapeTestConfig(t)
			t.Setenv("JAVINIZER_CONFIG", p)
			return nil
		}},
		{"direct URL routed", "https://www.javlibrary.com/en/?v=javliabcdef", "", e2emock.Name, "failed to read input file", func(t *testing.T) context.Context {
			p, _ := multiScrapeTestConfig(t)
			t.Setenv("JAVINIZER_CONFIG", p)
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := execScrapeJSON(tc.setup(t), false, tc.id, "--output", "json", "--scrapers", e2emock.Name)
			assert.Equal(t, ErrJSONExit, err)
			var wrap jsonErrorWrapper
			require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(out)), &wrap))
			if tc.kind != "" {
				assert.Equal(t, tc.kind, wrap.Error.Kind)
			}
			if tc.wantMsg != "" {
				assert.Contains(t, wrap.Error.Message, tc.wantMsg)
			}
			if tc.notMsg != "" {
				assert.NotContains(t, wrap.Error.Message, tc.notMsg)
			}
		})
	}
}

func TestRunMissingArgumentRecoversWithoutCreatingConfig(t *testing.T) {
	for _, args := range [][]string{nil, {}} {
		configPath := filepath.Join(t.TempDir(), "not-created.yaml")
		movie, results, err := Run(t.Context(), NewCommand(), args, configPath, nil)
		require.Nil(t, movie)
		require.Nil(t, results)
		require.ErrorContains(t, err, "panic: runtime error: index out of range")
		require.NotContains(t, err.Error(), "goroutine ")
		_, statErr := os.Stat(configPath)
		require.ErrorIs(t, statErr, os.ErrNotExist)
	}
}

type failingReader struct{ err error }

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
func (s *cancelingScraper) GetURL(context.Context, string) (string, error) { return "", nil }
func (s *cancelingScraper) IsEnabled() bool                                { return true }
func (s *cancelingScraper) Close() error                                   { return nil }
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
	cfg.Metadata.R18DevDump.Enabled, cfg.Metadata.Translation.Enabled, cfg.System.VersionCheckEnabled = false, false, false
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, config.Save(cfg, path))
	return path, cfg
}

func TestResolveScrapeIDs(t *testing.T) {
	tmpDir := t.TempDir()
	idsFile, noExtFile, emptyFile, urlFile := filepath.Join(tmpDir, "ids.txt"), filepath.Join(tmpDir, "mylist"), filepath.Join(tmpDir, "empty.txt"), filepath.Join(tmpDir, "urls.txt")
	require.NoError(t, os.WriteFile(idsFile, []byte("\xef\xbb\xbf# Watchlist\r\nIPZZ-123, SSIS-123\r\nABW-123 # favorite\r\n\r\nipzz-123\r\n"), 0o600))
	require.NoError(t, os.WriteFile(noExtFile, []byte("MIDE-001\nMIDE-002\n"), 0o600))
	require.NoError(t, os.WriteFile(emptyFile, []byte("# only comments\n\n  ,  \n"), 0o600))
	require.NoError(t, os.WriteFile(urlFile, []byte("# comment, ignored\nhttps://www.javlibrary.com/en/?v=javliabcdef#details\nhttps://www.javlibrary.com/en/?v=javli111111, IPX-535 # favorite, note\nSSIS-123, https://www.javlibrary.com/en/?v=javli222222#top # trailing, comment\nABW-123, # inline comment, skipped\n"), 0o600))

	const direct = "https://video.dmm.co.jp/av/content/?id=1fsvss00004&i3_ref=search&i3_ord=11&dmmref=video_search"
	for _, tc := range []struct {
		args, want []string
	}{
		{[]string{""}, []string{""}}, {[]string{"IPX-535"}, []string{"IPX-535"}},
		{[]string{"IPZZ-123, SSIS-123, ABW-123, ipzz-123,"}, []string{"IPZZ-123", "SSIS-123", "ABW-123"}},
		{[]string{"IPZZ-123", "  ", "SSIS-123", "ABW-123"}, []string{"IPZZ-123", "SSIS-123", "ABW-123"}},
		{[]string{"IPZZ-123\r\nSSIS-123, ABW-123"}, []string{"IPZZ-123", "SSIS-123", "ABW-123"}},
		{[]string{idsFile}, []string{"IPZZ-123", "SSIS-123", "ABW-123"}},
		{[]string{noExtFile, "MIDE-002, MIDE-003"}, []string{"MIDE-001", "MIDE-002", "MIDE-003"}},
		{[]string{direct, "FSVSS-004", direct}, []string{direct, "FSVSS-004"}},
		{[]string{urlFile}, []string{"https://www.javlibrary.com/en/?v=javliabcdef#details", "https://www.javlibrary.com/en/?v=javli111111", "IPX-535", "SSIS-123", "https://www.javlibrary.com/en/?v=javli222222#top", "ABW-123"}},
	} {
		ids, err := resolveScrapeIDs(tc.args)
		require.NoError(t, err)
		assert.Equal(t, tc.want, ids)
	}

	parts := make([]string, 40)
	for i := range parts {
		parts[i] = "IPZZ-" + string(rune('A'+i%26)) + string(rune('0'+i/26))
	}
	ids, err := resolveScrapeIDs([]string{strings.Join(parts, ", ")})
	require.NoError(t, err)
	assert.Len(t, ids, 40)

	origStat, origOpen, origLimit := statInputFile, openInputFile, maxInputFileBytes
	t.Cleanup(func() { statInputFile, openInputFile, maxInputFileBytes = origStat, origOpen, origLimit })
	statInputFile = func(p string) (os.FileInfo, error) {
		t.Fatalf("unexpected stat for URL %q", p)
		return nil, os.ErrNotExist
	}
	ids, err = resolveScrapeIDs([]string{"https://www.javlibrary.com/en/?v=javliabcdef", "https://www.javlibrary.com/en/?v=javliAbCdEf", "https://www.javlibrary.com/en/?v=javliabcdef", "HTTP://example.com/videos/IPX-535"})
	require.NoError(t, err)
	assert.Equal(t, []string{"https://www.javlibrary.com/en/?v=javliabcdef", "https://www.javlibrary.com/en/?v=javliAbCdEf", "HTTP://example.com/videos/IPX-535"}, ids)
	statInputFile = origStat

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{filepath.Join(tmpDir, "missing.txt")}, "failed to read input file"},
		{[]string{"nonexistent.txt"}, "failed to read input file"}, {[]string{"nonexistent.csv"}, "failed to read input file"},
		{[]string{"nonexistent.list"}, "failed to read input file"}, {[]string{`subdir\ids`}, "failed to read input file"},
		{[]string{tmpDir}, "is a directory"}, {[]string{" , , "}, "no movie IDs found in input"}, {[]string{emptyFile}, "no movie IDs found in input"},
	} {
		_, err := resolveScrapeIDs(tc.args)
		require.ErrorContains(t, err, tc.want)
	}

	statInputFile = func(string) (os.FileInfo, error) { return nil, errors.New("permission denied") }
	_, err = resolveScrapeIDs([]string{"IPX-123"})
	require.ErrorContains(t, err, "failed to inspect input path")
	statInputFile = origStat
	openInputFile = func(string) (io.ReadCloser, error) { return nil, errors.New("open boom") }
	_, err = resolveScrapeIDs([]string{idsFile})
	require.ErrorContains(t, err, "failed to read input file")
	openInputFile = func(string) (io.ReadCloser, error) { return failingReader{err: errors.New("read boom")}, nil }
	_, err = resolveScrapeIDs([]string{idsFile})
	require.ErrorContains(t, err, "failed to read input file")
	openInputFile = origOpen
	maxInputFileBytes = 8
	_, err = resolveScrapeIDs([]string{idsFile})
	require.ErrorContains(t, err, "exceeds maximum size")
}

func runRootScrape(t *testing.T, configPath string, args ...string) (string, string, error) {
	t.Helper()
	var out, stderr bytes.Buffer
	root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", configPath, "config file")
	root.SetOut(&out)
	root.SetErr(&stderr)
	root.AddCommand(NewCommand())
	root.SetArgs(append([]string{"scrape"}, args...))
	err := root.ExecuteContext(t.Context())
	return out.String(), stderr.String(), err
}

func TestScrapeCommand_MultiIDAndFileEndToEnd(t *testing.T) {
	configPath, cfg := multiScrapeTestConfig(t)
	out, stderr, err := runRootScrape(t, configPath, "GOOD-801, GOOD-802, good-801, GOOD-803", "--scrapers", e2emock.Name)
	require.NoError(t, err)
	assert.Empty(t, stderr)
	for _, s := range []string{"GOOD-801", "GOOD-802", "GOOD-803", "Scraped 3/3 movies (0 failed)"} {
		assert.Contains(t, out, s)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		_, err := os.Stat(cfg.Database.DSN + suffix)
		require.True(t, os.IsNotExist(err))
	}
	db, err := database.New(&database.Config{Type: "sqlite", DSN: cfg.Database.DSN})
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	var count int64
	require.NoError(t, db.Model(&models.Movie{}).Count(&count).Error)
	assert.EqualValues(t, 3, count)

	idsFile := filepath.Join(t.TempDir(), "ids.txt")
	require.NoError(t, os.WriteFile(idsFile, []byte("# batch\nGOOD-804\nFAIL-805\nGOOD-806\n"), 0o600))
	out, stderr, err = runRootScrape(t, configPath, idsFile, "--scrapers", e2emock.Name)
	require.ErrorContains(t, err, "failed to scrape 1 of 3 movie(s)")
	for _, s := range []string{"GOOD-804", "GOOD-806", "Scraped 2/3 movies (1 failed)"} {
		assert.Contains(t, out, s)
	}
	assert.Contains(t, stderr, "Error scraping FAIL-805:")

	cfgPath2, cfg2 := multiScrapeTestConfig(t)
	_, _, err = runRootScrape(t, cfgPath2, "missing-ids.txt")
	require.ErrorContains(t, err, "failed to read input file")
	_, statErr := os.Stat(cfg2.Database.DSN)
	assert.ErrorIs(t, statErr, os.ErrNotExist)

	cfg2.Scrapers.Browser.Enabled = true
	require.NoError(t, config.Save(cfg2, cfgPath2))
	_, _, err = runRootScrape(t, cfgPath2, "GOOD-801, GOOD-802", "--browser-timeout", "301")
	require.ErrorContains(t, err, "invalid configuration after CLI overrides")
	_, statErr = os.Stat(cfg2.Database.DSN)
	assert.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestRunBatch_BehaviorAndCancellation(t *testing.T) {
	cfgPath, cfg := multiScrapeTestConfig(t)
	deps, err := commandutil.NewDependencies(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, deps.Close()) })
	cmd := NewCommand()
	require.NoError(t, cmd.Flags().Set("scrapers", e2emock.Name))

	items, err := RunBatch(t.Context(), cmd, []string{"GOOD-901", "FAIL-902", "GOOD-903"}, cfgPath, deps)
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

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	items, err = RunBatch(canceledCtx, cmd, []string{"GOOD-904", "GOOD-905"}, cfgPath, deps)
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, items)

	_, err = runScrapeBatch(t.Context(), cmd, []string{"GOOD-908"}, cfgPath, deps, func(BatchItemResult) { panic("batch boom") })
	require.ErrorContains(t, err, "batch boom")

	dbPath, cfg2 := multiScrapeTestConfig(t)
	db, err := database.New(&database.Config{Type: "sqlite", DSN: cfg2.Database.DSN})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.AutoMigrate())
	midCtx, midCancel := context.WithCancel(t.Context())
	sc := &cancelingScraper{name: e2emock.Name, cancel: midCancel}
	reg := scraperutil.NewScraperRegistry()
	reg.RegisterInstance(sc)
	items, err = RunBatch(midCtx, cmd, []string{"GOOD-906", "GOOD-907"}, dbPath, &commandutil.CoreDeps{DB: db, ScraperRegistry: reg})
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, items)
	assert.Equal(t, 1, sc.calls)
}

func TestOpenScrapeWorkflow_Errors(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath, cfgPath := filepath.Join(tmpDir, "javinizer.db"), filepath.Join(tmpDir, "config.yaml")
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, os.WriteFile(cfgPath, []byte("config_version: 3\ndatabase:\n  dsn: "+filepath.ToSlash(dbPath)+"\n  type: sqlite\n"), 0o600))
	_, _, _, err = openScrapeWorkflow(context.Background(), NewCommand(), cfgPath, &commandutil.CoreDeps{DB: db})
	require.ErrorContains(t, err, "failed to create factory config")

	blocker := filepath.Join(tmpDir, "not-a-dir")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))
	require.NoError(t, os.WriteFile(cfgPath, []byte("config_version: 3\ndatabase:\n  dsn: "+filepath.ToSlash(filepath.Join(blocker, "javinizer.db"))+"\n  type: sqlite\n"), 0o600))
	_, _, _, err = openScrapeWorkflow(context.Background(), NewCommand(), cfgPath, nil)
	require.ErrorContains(t, err, "failed to bootstrap")
}
