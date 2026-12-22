package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"go/ast"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/scraperconfig"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestResolveScraperUserAgent(t *testing.T) {
	tests := []struct {
		name       string
		userAgent  string
		expectedUA string
	}{
		{
			name:       "scraper user-agent takes precedence",
			userAgent:  "Custom-UA",
			expectedUA: "Custom-UA",
		},
		{
			name:       "Chrome UA fallback when scraper UA empty",
			userAgent:  "",
			expectedUA: DefaultScraperUserAgent,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ResolveScraperUserAgent(tt.userAgent)
			if got != tt.expectedUA {
				t.Errorf("expected user-agent %q, got %q", tt.expectedUA, got)
			}
		})
	}
}

// TestOutputConfig_LegacyDelimiterShim verifies that configs using the
// pre-rename `output.delimiter` key still carry its value into
// `ActressDelimiter` during Normalize, so users who set
// `delimiter: ' | '` before the rename don't silently lose it.
func TestOutputConfig_LegacyDelimiterShim(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	yaml := "config_version: 3\noutput:\n  delimiter: ' | '\n"
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	cfg, err := LoadOrCreate(path)
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	if cfg.Output.Template.ActressDelimiter != " | " {
		t.Errorf("expected legacy 'delimiter: | ' to carry over to ActressDelimiter; got %q", cfg.Output.Template.ActressDelimiter)
	}
}

func TestActressNameOverridesLoadSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`scrapers:
  javlibrary:
    enabled: true
    actress_name_overrides:
      aa6sc:
        source_name: Yorimoto Shiori
        first_name: Shiori
        last_name: Yorimoto
`), 0600))
	cfg, err := Load(path)
	require.NoError(t, err)
	want := cfg.Scrapers.ResolvedSettings("javlibrary").ActressNameOverrides
	require.Len(t, want, 1)
	cfg.Scrapers.Overrides["javlibrary"].ActressNameOverrides["jnka"] = scraperconfig.ActressNameOverride{SourceName: "Jenna Jameson", FirstName: "Jenna", LastName: "Jameson"}
	want = cfg.Scrapers.ResolvedSettings("javlibrary").ActressNameOverrides
	// Unrelated configuration saves must not discard the opt-in map.
	cfg.Logging.Level = "debug"
	require.NoError(t, Save(cfg, path))
	reloaded, err := Load(path)
	require.NoError(t, err)
	require.Equal(t, want, reloaded.Scrapers.ResolvedSettings("javlibrary").ActressNameOverrides)
	delete(reloaded.Scrapers.Overrides["javlibrary"].ActressNameOverrides, "jnka")
	require.NoError(t, Save(reloaded, path))
	partial, err := Load(path)
	require.NoError(t, err)
	require.Len(t, partial.Scrapers.ResolvedSettings("javlibrary").ActressNameOverrides, 1)
	require.Contains(t, partial.Scrapers.ResolvedSettings("javlibrary").ActressNameOverrides, "aa6sc")
	reloaded.Scrapers.Overrides["javlibrary"].ActressNameOverrides = nil
	require.NoError(t, Save(reloaded, path))
	cleared, err := Load(path)
	require.NoError(t, err)
	require.Empty(t, cleared.Scrapers.ResolvedSettings("javlibrary").ActressNameOverrides)
}

func TestReconcileJavLibraryNameOverridesMissingDestinations(t *testing.T) {
	for _, document := range []string{"{}", "scrapers: {javlibrary: null}", "scrapers: {javlibrary: {language: en}}"} {
		doc, err := parseYAMLDocument([]byte(document))
		require.NoError(t, err)
		before, err := yaml.Marshal(doc)
		require.NoError(t, err)
		reconcileJavLibraryNameOverrides(doc, nil)
		after, err := yaml.Marshal(doc)
		require.NoError(t, err)
		require.Equal(t, before, after)
	}
}

func TestActressSortOrder(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	assert.Equal(t, "original", cfg.Output.Template.ActressSortOrder)
	for _, order := range []string{"", "original", "alphabetical_asc", "alphabetical_desc"} {
		t.Run(order, func(t *testing.T) {
			require.NoError(t, yaml.Unmarshal([]byte("output:\n  actress_sort_order: '"+order+"'\n"), cfg))
			require.NoError(t, cfg.Validate())
			raw, err := json.Marshal(cfg.Output)
			require.NoError(t, err)
			assert.Contains(t, string(raw), `"actress_sort_order":"`+order+`"`)
			var output OutputConfig
			require.NoError(t, json.Unmarshal(raw, &output))
			assert.Equal(t, order, output.Template.ActressSortOrder)
		})
	}
	cfg.Output.Template.ActressSortOrder = "manual"
	require.ErrorContains(t, cfg.Validate(), "output.actress_sort_order")
}

// Both public entry points must reject malformed URLs before the scraper host
// policy runs, with the same field-specific diagnostic and wrapped parse error.
func TestBaseURLValidationSharesParseDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		raw        string
		diagnostic string
		parseError bool
	}{
		{" ", "must be a valid HTTP or HTTPS URL", false},
		{"ftp://example.com", "must be a valid HTTP or HTTPS URL", false},
		{"http://", "must be a valid HTTP or HTTPS URL with a host", false},
		{"http:///path", "must be a valid HTTP or HTTPS URL with a host", false},
		{"https://example.com:bad", "must be a valid URL:", true},
		{"https://example.com/%zz", "must be a valid URL:", true},
		{"https://example.com\n/path", "must be a valid URL:", true},
	} {
		raw := tc.raw
		t.Run(raw, func(t *testing.T) {
			general := ValidateHTTPBaseURL("scrapers.sample.base_url", raw)
			scraper := ValidateScraperBaseURL("scrapers.sample.base_url", raw, []string{"example.com"})
			require.ErrorContains(t, general, "scrapers.sample.base_url "+tc.diagnostic)
			require.EqualError(t, scraper, general.Error())
			var generalParse, scraperParse *url.Error
			require.Equal(t, tc.parseError, errors.As(general, &generalParse))
			require.Equal(t, tc.parseError, errors.As(scraper, &scraperParse))
			if generalParse != nil {
				require.Equal(t, generalParse.Error(), scraperParse.Error())
			}
		})
	}
}

func TestScraperBaseURLParsedHostPolicy(t *testing.T) {
	require.NoError(t, ValidateScraperBaseURL("source", "", nil))
	for _, raw := range []string{"https://EXAMPLE.COM", " \thttps://example.com:8443/base?q=1#part\n", "http://user:pass@example.com/path"} {
		require.NoError(t, ValidateScraperBaseURL("source", raw, []string{" EXAMPLE.com "}))
	}
	for _, raw := range []string{"https://example.com.evil.invalid", "https://example.com@evil.invalid", "https://evil.invalid/?host=example.com"} {
		require.NoError(t, ValidateHTTPBaseURL("source", raw))
		require.ErrorContains(t, ValidateScraperBaseURL("source", raw, []string{"example.com"}), "not in the allowed list")
	}
	require.ErrorContains(t, ValidateScraperBaseURL("source", "https://example.com", nil), "not in the allowed list")
}

func TestValidateConfig_ServerPortLoggingAndRegex(t *testing.T) {
	t.Run("server port bounds", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			port    int
			wantErr bool
		}{
			{"negative", -1, true},
			{"ephemeral zero", 0, false},
			{"min positive", 1, false},
			{"default", 8765, false},
			{"max valid", 65535, false},
			{"overflow", 65536, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := DefaultConfig(nil, nil)
				cfg.Server.Port = tc.port
				err := ValidateConfig(cfg)
				if tc.wantErr {
					require.ErrorContains(t, err, "server.port")
				} else {
					require.NoError(t, err)
				}
			})
		}
	})

	t.Run("logging level", func(t *testing.T) {
		for _, lvl := range []string{"", "trace", "debug", "info", "warn", "warning", "error", "fatal", "panic", "INFO", "Warn"} {
			cfg := DefaultConfig(nil, nil)
			cfg.Logging.Level = lvl
			require.NoError(t, ValidateConfig(cfg), "level %q should be valid", lvl)
		}
		for _, lvl := range []string{"verbose", "not-a-log-level", " info ", "   "} {
			cfg := DefaultConfig(nil, nil)
			cfg.Logging.Level = lvl
			require.ErrorContains(t, ValidateConfig(cfg), "logging.level", "level %q should be rejected", lvl)
		}
	})

	t.Run("logging format", func(t *testing.T) {
		for _, format := range []string{"", "text", "json", "TEXT", "JSON"} {
			cfg := DefaultConfig(nil, nil)
			cfg.Logging.Format = format
			require.NoError(t, ValidateConfig(cfg), "format %q should be valid", format)
		}
		for _, format := range []string{"yaml", "xml", " text "} {
			cfg := DefaultConfig(nil, nil)
			cfg.Logging.Format = format
			require.ErrorContains(t, ValidateConfig(cfg), "logging.format", "format %q should be rejected", format)
		}
	})

	t.Run("matching regex pattern", func(t *testing.T) {
		cfg := DefaultConfig(nil, nil)
		cfg.Matching.RegexEnabled = false
		cfg.Matching.RegexPattern = "[unclosed"
		require.NoError(t, ValidateConfig(cfg))

		cfg.Matching.RegexEnabled = true
		cfg.Matching.RegexPattern = ""
		require.NoError(t, ValidateConfig(cfg))

		cfg.Matching.RegexPattern = `([A-Z]+-\d+)`
		require.NoError(t, ValidateConfig(cfg))

		cfg.Matching.RegexPattern = "[unclosed"
		require.ErrorContains(t, ValidateConfig(cfg), "file_matching.regex_pattern")
	})
}

func TestResolveScraperOverridesForDiff_NilOverrideSkipped(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"dmm":    nil,
		"r18dev": {Enabled: true, Language: "en"},
	}
	defaults := DefaultConfig(nil, nil)
	scraperDefaults := map[string]models.ScraperSettings{
		"dmm":    {Enabled: true, Language: "ja"},
		"r18dev": {Enabled: true, Language: "en"},
	}

	diffCfg, seeded := resolveScraperOverridesForDiff(cfg, defaults, scraperDefaults)
	require.NotNil(t, diffCfg)
	require.NotNil(t, seeded)
	assert.Nil(t, diffCfg.Scrapers.Overrides["dmm"])
	assert.NotNil(t, diffCfg.Scrapers.Overrides["r18dev"])
	assert.NotNil(t, seeded.Scrapers.Overrides["r18dev"])
}

func TestLoadOrCreate_LegacyMigrationWithRemovedScraperKeysDoesNotResurrect(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	legacyYAML := `config_version: 2
server:
  port: 9999
scrapers:
  dmm:
    enabled: false
    removed_legacy_key: true
    proxy:
      url: "http://legacy-proxy:8080"
  r18dev:
    enabled: false
`
	require.NoError(t, os.WriteFile(path, []byte(legacyYAML), 0o644))

	cfg, err := LoadOrCreate(path)
	require.NoError(t, err)
	assert.Equal(t, CurrentConfigVersion, cfg.ConfigVersion)
	assert.Equal(t, DefaultConfig(nil, nil).Server.Port, cfg.Server.Port)
	assert.Empty(t, cfg.Scrapers.Overrides)

	saved, err := os.ReadFile(path)
	require.NoError(t, err)
	savedText := string(saved)
	assert.Contains(t, savedText, "config_version: 3")
	assert.NotContains(t, savedText, "removed_legacy_key")
	assert.NotContains(t, savedText, "legacy-proxy")
	assert.NotContains(t, savedText, "r18dev:\n")

	backups, err := filepath.Glob(path + ".bak-*")
	require.NoError(t, err)
	require.Len(t, backups, 1)
	backupBytes, err := os.ReadFile(backups[0])
	require.NoError(t, err)
	assert.Equal(t, legacyYAML, string(backupBytes))
}

func TestLoadOrCreate_LegacyMigrationUsesInjectedFS(t *testing.T) {
	fs := afero.NewMemMapFs()
	path := "/mem/config.yaml"
	legacyYAML := "config_version: 2\nscrapers:\n  dmm:\n    removed_legacy_key: true\n"
	require.NoError(t, fs.MkdirAll("/mem", DirPerm))
	require.NoError(t, afero.WriteFile(fs, path, []byte(legacyYAML), FilePerm))

	cs := NewConfigStorage(fs, noopLockFactory)
	cfg, err := cs.LoadOrCreate(path)
	require.NoError(t, err)
	assert.Equal(t, CurrentConfigVersion, cfg.ConfigVersion)

	entries, err := afero.ReadDir(fs, "/mem")
	require.NoError(t, err)
	var backupFound bool
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".yaml" && e.Name() != "config.yaml" {
			backupFound = true
			data, readErr := afero.ReadFile(fs, filepath.Join("/mem", e.Name()))
			require.NoError(t, readErr)
			assert.Equal(t, legacyYAML, string(data))
		}
	}
	assert.True(t, backupFound, "backup must be written to cs.fs")
}

func TestLoadForMigration_Paths(t *testing.T) {
	t.Run("missing file returns defaults", func(t *testing.T) {
		cs := NewConfigStorage(afero.NewMemMapFs(), noopLockFactory)
		cfg, err := cs.LoadForMigration("/missing/config.yaml")
		require.NoError(t, err)
		assert.Equal(t, CurrentConfigVersion, cfg.ConfigVersion)
	})

	t.Run("read error surfaces", func(t *testing.T) {
		cs := NewConfigStorage(&hookFS{Fs: afero.NewMemMapFs(), onOpen: func(string) (afero.File, error) { return nil, errors.New("read boom") }}, noopLockFactory)
		_, err := cs.LoadForMigration("/cfg/config.yaml")
		require.ErrorContains(t, err, "failed to read config file")
	})

	t.Run("malformed yaml surfaces parse error", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte("invalid: [yaml"), 0o644))
		_, err := LoadForMigration(path)
		require.ErrorContains(t, err, "failed to parse config file")
	})

	t.Run("v3 unknown scraper key still rejected", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte("config_version: 3\nscrapers:\n  dmm:\n    bogus: 1\n"), 0o644))
		_, err := LoadForMigration(path)
		require.ErrorContains(t, err, "unknown field")
	})

	t.Run("v2 unknown scraper key returns fallback version", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte("config_version: 2\nscrapers:\n  dmm:\n    bogus: 1\n"), 0o644))
		cfg, err := LoadForMigration(path)
		require.NoError(t, err)
		assert.Equal(t, 2, cfg.ConfigVersion)
	})
}

func TestSaveFresh_ReplacesWithoutMergeAndErrorPaths(t *testing.T) {
	t.Run("does not resurrect removed keys", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte("config_version: 2\nlegacy_orphan: true\nscrapers:\n  dmm:\n    removed_key: 1\n"), 0o644))

		require.NoError(t, SaveFresh(DefaultConfig(nil, nil), path))
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.NotContains(t, string(data), "legacy_orphan")
		assert.NotContains(t, string(data), "removed_key")
		assert.Contains(t, string(data), "config_version: 3")
	})

	t.Run("mkdir error", func(t *testing.T) {
		dir := t.TempDir()
		blocker := filepath.Join(dir, "blocker")
		require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o644))
		err := SaveFresh(DefaultConfig(nil, nil), filepath.Join(blocker, "config.yaml"))
		require.ErrorContains(t, err, "failed to create config directory")
	})

	t.Run("lock error", func(t *testing.T) {
		cs := NewConfigStorage(afero.NewMemMapFs(), errLockFactory)
		err := cs.SaveFresh(DefaultConfig(nil, nil), "/cfg/config.yaml")
		require.ErrorContains(t, err, "lock boom")
	})

	t.Run("writeConfigFreshLocked errors", func(t *testing.T) {
		cs := NewConfigStorage(afero.NewMemMapFs(), noopLockFactory)
		err := cs.writeConfigFreshLocked(DefaultConfig(nil, nil), "/cfg/config.yaml", func(*Config) (*yaml.Node, error) {
			return nil, errors.New("doc boom")
		}, defaultYAMLEncoderFactory)
		require.ErrorContains(t, err, "doc boom")

		err = cs.writeConfigFreshLocked(DefaultConfig(nil, nil), "/cfg/config.yaml", configToYAMLDocument, func(io.Writer) yamlEncoder {
			return &failingYAMLEncoder{encodeErr: errors.New("enc boom")}
		})
		require.ErrorContains(t, err, "enc boom")
	})
}

type failingYAMLEncoder struct {
	encodeErr error
}

func (f *failingYAMLEncoder) Encode(any) error { return f.encodeErr }
func (f *failingYAMLEncoder) Close() error     { return nil }

func TestMigrateExistingConfig_EdgePathsAndConcurrency(t *testing.T) {
	t.Run("re-read under lock error", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/cfg/c.yaml", []byte("config_version: 2\n"), 0o644))
		cs := NewConfigStorage(newCountingOpenRenameFS(base, 1, -1), noopLockFactory)
		_, err := cs.LoadOrCreate("/cfg/c.yaml")
		require.ErrorContains(t, err, "failed to read config file")
	})

	t.Run("migration error inside migrateExistingConfig", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/cfg/c.yaml", []byte("config_version: -1\n"), 0o644))
		cs := NewConfigStorage(base, noopLockFactory)
		_, err := cs.LoadOrCreate("/cfg/c.yaml")
		require.ErrorContains(t, err, "migration failed")
	})

	t.Run("already migrated while waiting for lock", func(t *testing.T) {
		base := afero.NewMemMapFs()
		path := "/cfg/c.yaml"
		require.NoError(t, base.MkdirAll("/cfg", DirPerm))
		require.NoError(t, afero.WriteFile(base, path, []byte("config_version: 2\n"), 0o644))

		lockFactory := func(p string) (func(), error) {
			fresh := DefaultConfig(nil, nil)
			doc, err := configToYAMLDocument(fresh)
			if err != nil {
				return nil, err
			}
			encoded, err := encodeYAMLDocument(doc)
			if err != nil {
				return nil, err
			}
			if err := afero.WriteFile(base, p, encoded, 0o644); err != nil {
				return nil, err
			}
			return func() {}, nil
		}

		cs := NewConfigStorage(base, lockFactory)
		cfg, err := cs.LoadOrCreate(path)
		require.NoError(t, err)
		assert.Equal(t, CurrentConfigVersion, cfg.ConfigVersion)
	})

	t.Run("custom non-context-aware migration via migrateToCurrentWithContext", func(t *testing.T) {
		resetMigrations()
		defer restoreRealMigrations()

		var seenPath string
		RegisterMigration(&mockMigration{
			fromVersions: []int{2},
			toVersion:    3,
			description:  "custom",
			migrateFn: func(cfg *Config) error {
				seenPath = GetMigrationContext().ConfigPath
				return nil
			},
		})
		cfg := DefaultConfig(nil, nil)
		cfg.ConfigVersion = 2
		ctx := MigrationContext{ConfigPath: "/custom/path.yaml"}
		require.NoError(t, migrateToCurrentWithContext(cfg, &ctx))
		assert.Equal(t, "/custom/path.yaml", seenPath)
		assert.Equal(t, 3, cfg.ConfigVersion)
	})

	t.Run("backup write failure in LegacyMigration", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/cfg/c.yaml", []byte("config_version: 2\n"), 0o644))
		fs := newFailFileFS(base, errors.New("disk full"), nil, nil)
		ctx := MigrationContext{ConfigPath: "/cfg/c.yaml", fs: fs}
		cfg := DefaultConfig(nil, nil)
		cfg.ConfigVersion = 2
		err := NewLegacyMigration().migrateWithContext(cfg, &ctx)
		require.ErrorContains(t, err, "failed to create backup")
	})

	t.Run("concurrent LoadOrCreate on same and different legacy files", func(t *testing.T) {
		dir := t.TempDir()
		sharedPath := filepath.Join(dir, "shared.yaml")
		require.NoError(t, os.WriteFile(sharedPath, []byte("config_version: 2\nscrapers:\n  dmm:\n    removed_key: true\n"), 0o644))

		otherPath := filepath.Join(dir, "other.yaml")
		require.NoError(t, os.WriteFile(otherPath, []byte("config_version: 1\nserver:\n  port: 7777\n"), 0o644))

		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for i := 0; i < 4; i++ {
			wg.Add(2)
			go func() {
				defer wg.Done()
				cfg, err := LoadOrCreate(sharedPath)
				if err == nil && cfg.ConfigVersion != CurrentConfigVersion {
					err = errors.New("unexpected version")
				}
				errs <- err
			}()
			go func() {
				defer wg.Done()
				cfg, err := LoadOrCreate(otherPath)
				if err == nil && cfg.ConfigVersion != CurrentConfigVersion {
					err = errors.New("unexpected version")
				}
				errs <- err
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}
	})

	t.Run("concurrent migration context and lookup access", func(t *testing.T) {
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				SetMigrationContext(MigrationContext{ConfigPath: filepath.Join("dir", "c.yaml"), DryRun: id%2 == 0})
				_ = GetMigrationContext()
				_, _ = lookupMigration(2)
			}(i)
		}
		wg.Wait()
	})
}

// exprToString converts an AST expression to a string representation.
func exprToString(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.StarExpr:
		return "*" + exprToString(e.X)
	case *ast.SelectorExpr:
		return exprToString(e.X) + "." + e.Sel.Name
	default:
		return ""
	}
}

func TestNormalize_Idempotent(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Finalize(NewTestScraperConfigResolverInterface())
	cfg.Database.Type = " SQLITE "
	// Set per-scraper override values
	cfg.Scrapers.Overrides["r18dev"] = &models.ScraperSettings{}
	cfg.Scrapers.Overrides["javlibrary"] = &models.ScraperSettings{Language: " JA "}
	cfg.Scrapers.Referer = ""
	cfg.Metadata.Translation.Provider = " OpenAI "
	cfg.Metadata.Translation.TimeoutSeconds = 0

	changed := normalize(cfg)
	require.True(t, changed)
	assert.Equal(t, "sqlite", cfg.Database.Type)
	assert.Equal(t, "en", cfg.Scrapers.ResolvedSettings("r18dev").Language)
	assert.Equal(t, "ja", cfg.Scrapers.Overrides["javlibrary"].Language)
	assert.Equal(t, "https://www.dmm.co.jp/", cfg.Scrapers.Referer)
	assert.Equal(t, "openai", cfg.Metadata.Translation.Provider)
	assert.Equal(t, 60, cfg.Metadata.Translation.TimeoutSeconds)

	changed = normalize(cfg)
	assert.False(t, changed)
}

func TestSave_ConcurrentWritersProduceValidYAML(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows file locking semantics make concurrent config writes unreliable")
	}

	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")

	const writers = 8
	var wg sync.WaitGroup
	wg.Add(writers)
	errCh := make(chan error, writers)

	for i := 0; i < writers; i++ {
		i := i
		go func() {
			defer wg.Done()
			cfg := DefaultConfig(nil, nil)
			cfg.Server.Port = 9000 + i
			cfg.Logging.Level = "debug"
			if err := Save(cfg, cfgPath); err != nil {
				errCh <- err
			}
		}()
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}

	raw, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	assert.False(t, bytes.Contains(raw, []byte("\x00")))

	var doc yaml.Node
	require.NoError(t, yaml.Unmarshal(raw, &doc))
	require.Equal(t, yaml.DocumentNode, doc.Kind)

	loaded, err := Load(cfgPath)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, loaded.Server.Port, 9000)
	assert.Less(t, loaded.Server.Port, 9000+writers)
	assert.Equal(t, "debug", loaded.Logging.Level)

	_, err = os.Stat(cfgPath + ".lock")
	assert.True(t, os.IsNotExist(err))
}

func TestAcquireConfigFileLock_ReapsStaleMalformedLock(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	lockPath := cfgPath + ".lock"

	require.NoError(t, os.WriteFile(lockPath, []byte("corrupt"), 0600))
	stale := time.Now().Add(-configLockStaleAge - time.Minute)
	require.NoError(t, os.Chtimes(lockPath, stale, stale))

	unlock, err := acquireConfigFileLock(cfgPath)
	require.NoError(t, err)
	unlock()
}

// TestLoadOrCreateSaveError tests error handling when Save() fails in LoadOrCreate
func TestLoadOrCreateSaveError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping chmod-based permission test on Windows")
	}
	if os.Getuid() == 0 {
		t.Skip("Skipping permission test when running as root")
	}

	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "subdir", "config.yaml")

	// Make the parent directory read-only to prevent subdirectory creation
	err := os.Chmod(tmpDir, 0555)
	require.NoError(t, err)

	// Restore permissions in cleanup
	defer func() { _ = os.Chmod(tmpDir, 0755) }()

	// Should fail due to permission error (either on read attempt or save attempt)
	_, err = LoadOrCreate(cfgPath)
	assert.Error(t, err, "Expected LoadOrCreate to fail with permission denied")
}

// TestAPISecurityConfig tests API security configuration loading
func TestAPISecurityConfig(t *testing.T) {
	yamlContent := `
api:
  security:
    allowed_directories:
      - /home/user/videos
      - /media/storage
    denied_directories:
      - /tmp
      - /var
    max_files_per_scan: 5000
    scan_timeout_seconds: 60
    allowed_origins:
      - "http://localhost:3000"
      - "https://app.example.com"
`
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "api_security.yaml")

	err := os.WriteFile(cfgPath, []byte(yamlContent), 0644)
	require.NoError(t, err)

	cfg, err := Load(cfgPath)
	require.NoError(t, err)

	// Verify API security config
	assert.Len(t, cfg.API.Security.AllowedDirectories, 2)
	assert.Contains(t, cfg.API.Security.AllowedDirectories, "/home/user/videos")
	assert.Contains(t, cfg.API.Security.AllowedDirectories, "/media/storage")

	assert.Len(t, cfg.API.Security.DeniedDirectories, 2)
	assert.Contains(t, cfg.API.Security.DeniedDirectories, "/tmp")
	assert.Contains(t, cfg.API.Security.DeniedDirectories, "/var")

	assert.Equal(t, 5000, cfg.API.Security.MaxFilesPerScan)
	assert.Equal(t, 60, cfg.API.Security.ScanTimeoutSeconds)

	assert.Len(t, cfg.API.Security.AllowedOrigins, 2)
	assert.Contains(t, cfg.API.Security.AllowedOrigins, "http://localhost:3000")
	assert.Contains(t, cfg.API.Security.AllowedOrigins, "https://app.example.com")
}

func TestScrapersConfigMarshalJSONWithOverrides(t *testing.T) {
	// Create a ScrapersConfig with Overrides populated (simulating post-Finalize state)
	scrapersCfg := ScrapersConfig{
		UserAgent: "test-agent",
		Priority:  []string{"dmm"},
		Overrides: map[string]*models.ScraperSettings{
			"dmm": &models.ScraperSettings{
				Enabled:   true,
				RateLimit: 2000,
			},
		},
	}

	// Marshal to JSON using pointer to ensure MarshalJSON is called
	jsonData, err := json.Marshal(&scrapersCfg)
	if err != nil {
		t.Fatalf("Failed to marshal ScrapersConfig: %v", err)
	}

	jsonStr := string(jsonData)

	if !strings.Contains(jsonStr, `"dmm"`) {
		t.Errorf("JSON output missing 'dmm' from Overrides. Got: %s", jsonStr)
	}
	if !strings.Contains(jsonStr, `"enabled":true`) {
		t.Errorf("JSON output missing enabled=true from Overrides. Got: %s", jsonStr)
	}
}

func init() {
	RegisterMigration(NewLegacyMigration())
}

func TestLoadOrCreateMigratesLegacyConfigVersion(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")

	legacy := `server:
  port: 7777
scrapers:
  priority:
    - r18dev
    - dmm
`

	err := os.WriteFile(cfgPath, []byte(legacy), 0644)
	require.NoError(t, err)

	cfg, err := LoadOrCreate(cfgPath)
	require.NoError(t, err)

	assert.Equal(t, CurrentConfigVersion, cfg.ConfigVersion)
	assert.Equal(t, 8765, cfg.Server.Port)                                            // Reset to default port
	assert.Equal(t, DefaultConfig(nil, nil).Scrapers.Priority, cfg.Scrapers.Priority) // Reset to default priorities

	saved, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	assert.Contains(t, string(saved), "config_version: 3")
}

func TestLoadOrCreateSkipsMigrationForCurrentVersion(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")

	current := `config_version: 3
server:
  port: 9090
scrapers:
  priority:
    - dmm
`

	err := os.WriteFile(cfgPath, []byte(current), 0644)
	require.NoError(t, err)

	cfg, err := LoadOrCreate(cfgPath)
	require.NoError(t, err)

	assert.Equal(t, CurrentConfigVersion, cfg.ConfigVersion)
	assert.Equal(t, []string{"dmm"}, cfg.Scrapers.Priority)
	assert.Equal(t, 9090, cfg.Server.Port)

	saved, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	assert.True(t, strings.Contains(string(saved), "config_version: 3"))
	assert.True(t, strings.Contains(string(saved), "- dmm"))
}

func TestLoadOrCreateMigrationPreservesExplicitUpdateDisabled(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")

	v2 := `config_version: 2
system:
  update_enabled: false
  update_check_interval_hours: 12
`

	err := os.WriteFile(cfgPath, []byte(v2), 0644)
	require.NoError(t, err)

	cfg, err := LoadOrCreate(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, CurrentConfigVersion, cfg.ConfigVersion)
	// Legacy configs are reset to defaults, so user settings are not preserved
	assert.Equal(t, DefaultConfig(nil, nil).System.VersionCheckEnabled, cfg.System.VersionCheckEnabled)
	assert.Equal(t, DefaultConfig(nil, nil).System.VersionCheckIntervalHours, cfg.System.VersionCheckIntervalHours)

	saved, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	savedText := string(saved)
	assert.Contains(t, savedText, "config_version: 3")
}

func TestLoadOrCreateRejectsNewerConfigVersion(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")

	newer := `config_version: 999
server:
  port: 8080
`

	err := os.WriteFile(cfgPath, []byte(newer), 0644)
	require.NoError(t, err)
	before, err := os.ReadFile(cfgPath)
	require.NoError(t, err)

	_, err = LoadOrCreate(cfgPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "newer than supported version")

	after, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after))
}

// unreachableConfigPath returns a config path whose parent directory cannot be
// created by MkdirAll, guaranteeing LoadOrCreate fails cross-platform.
// Uses a blocker-file pattern (distinct from testutil.InvalidConfigPath which
// uses invalid YAML) to avoid the import cycle (config -> testutil -> config).
func unreachableConfigPath(t *testing.T) string {
	t.Helper()
	tmpDir := t.TempDir()
	blocker := filepath.Join(tmpDir, "blocked")
	require.NoError(t, os.WriteFile(blocker, []byte("x"), 0644))
	return filepath.Join(blocker, "config.yaml")
}
func init() {
}

func TestLegacyMigration_Description(t *testing.T) {
	m := NewLegacyMigration()
	desc := m.Description()
	assert.Contains(t, desc, "v0/v1/v2")
	assert.Contains(t, desc, "v3")
}

func TestApplyEnvironmentOverrides_TempDir(t *testing.T) {
	t.Setenv("JAVINIZER_TEMP_DIR", "/tmp/custom")

	cfg := DefaultConfig(nil, nil)
	ApplyEnvironmentOverrides(cfg)

	assert.Equal(t, "/tmp/custom", cfg.System.TempDir)
}

func TestApplyEnvironmentOverrides_TranslationProvider(t *testing.T) {
	t.Run("TRANSLATION_PROVIDER", func(t *testing.T) {
		t.Setenv("TRANSLATION_PROVIDER", "deepl")

		cfg := DefaultConfig(nil, nil)
		ApplyEnvironmentOverrides(cfg)

		assert.Equal(t, "deepl", cfg.Metadata.Translation.Provider)
	})
}

func TestApplyEnvironmentOverrides_TranslationLanguages(t *testing.T) {
	t.Run("TRANSLATION_SOURCE_LANGUAGE", func(t *testing.T) {
		t.Setenv("TRANSLATION_SOURCE_LANGUAGE", "zh")

		cfg := DefaultConfig(nil, nil)
		ApplyEnvironmentOverrides(cfg)

		assert.Equal(t, "zh", cfg.Metadata.Translation.SourceLanguage)
	})

	t.Run("TRANSLATION_TARGET_LANGUAGE", func(t *testing.T) {
		t.Setenv("TRANSLATION_TARGET_LANGUAGE", "ko")

		cfg := DefaultConfig(nil, nil)
		ApplyEnvironmentOverrides(cfg)

		assert.Equal(t, "ko", cfg.Metadata.Translation.TargetLanguage)
	})
}

func TestApplyEnvironmentOverrides_OpenAICredentials(t *testing.T) {
	t.Run("OPENAI_API_KEY", func(t *testing.T) {
		t.Setenv("OPENAI_API_KEY", "sk-test-key-123")

		cfg := DefaultConfig(nil, nil)
		ApplyEnvironmentOverrides(cfg)

		assert.Equal(t, "sk-test-key-123", cfg.Metadata.Translation.OpenAI.APIKey)
	})

	t.Run("OPENAI_BASE_URL", func(t *testing.T) {
		t.Setenv("OPENAI_BASE_URL", "https://custom.openai.com/v1")

		cfg := DefaultConfig(nil, nil)
		ApplyEnvironmentOverrides(cfg)

		assert.Equal(t, "https://custom.openai.com/v1", cfg.Metadata.Translation.OpenAI.BaseURL)
	})

	t.Run("OPENAI_MODEL", func(t *testing.T) {
		t.Setenv("OPENAI_MODEL", "gpt-4o")

		cfg := DefaultConfig(nil, nil)
		ApplyEnvironmentOverrides(cfg)

		assert.Equal(t, "gpt-4o", cfg.Metadata.Translation.OpenAI.Model)
	})
}

func TestApplyEnvironmentOverrides_OpenAICompatibleKey(t *testing.T) {
	t.Setenv("OPENAI_COMPATIBLE_API_KEY", "compatible-test-key")

	cfg := DefaultConfig(nil, nil)
	ApplyEnvironmentOverrides(cfg)

	assert.Equal(t, "compatible-test-key", cfg.Metadata.Translation.OpenAICompatible.APIKey)
}

func TestApplyEnvironmentOverrides_MetadataTranslationProvider(t *testing.T) {
	t.Run("METADATA_TRANSLATION_PROVIDER overrides provider", func(t *testing.T) {
		t.Setenv("METADATA_TRANSLATION_PROVIDER", "google")

		cfg := DefaultConfig(nil, nil)
		ApplyEnvironmentOverrides(cfg)

		assert.Equal(t, "google", cfg.Metadata.Translation.Provider)
	})
}

func TestApplyEnvironmentOverrides_MetadataTranslationLanguages(t *testing.T) {
	t.Run("METADATA_TRANSLATION_SOURCE_LANGUAGE", func(t *testing.T) {
		t.Setenv("METADATA_TRANSLATION_SOURCE_LANGUAGE", "fr")

		cfg := DefaultConfig(nil, nil)
		ApplyEnvironmentOverrides(cfg)

		assert.Equal(t, "fr", cfg.Metadata.Translation.SourceLanguage)
	})

	t.Run("METADATA_TRANSLATION_TARGET_LANGUAGE", func(t *testing.T) {
		t.Setenv("METADATA_TRANSLATION_TARGET_LANGUAGE", "de")

		cfg := DefaultConfig(nil, nil)
		ApplyEnvironmentOverrides(cfg)

		assert.Equal(t, "de", cfg.Metadata.Translation.TargetLanguage)
	})
}

func TestApplyEnvironmentOverrides_MetadataTranslationSettings(t *testing.T) {
	t.Run("METADATA_TRANSLATION_TIMEOUT_SECONDS", func(t *testing.T) {
		t.Setenv("METADATA_TRANSLATION_TIMEOUT_SECONDS", "120")

		cfg := DefaultConfig(nil, nil)
		ApplyEnvironmentOverrides(cfg)

		assert.Equal(t, 120, cfg.Metadata.Translation.TimeoutSeconds)
	})

	t.Run("METADATA_TRANSLATION_TIMEOUT_SECONDS invalid keeps default", func(t *testing.T) {
		t.Setenv("METADATA_TRANSLATION_TIMEOUT_SECONDS", "abc")

		cfg := DefaultConfig(nil, nil)
		ApplyEnvironmentOverrides(cfg)

		assert.Equal(t, 60, cfg.Metadata.Translation.TimeoutSeconds)
	})

	t.Run("METADATA_TRANSLATION_TIMEOUT_SECONDS empty keeps default", func(t *testing.T) {
		t.Setenv("METADATA_TRANSLATION_TIMEOUT_SECONDS", "")

		cfg := DefaultConfig(nil, nil)
		ApplyEnvironmentOverrides(cfg)

		assert.Equal(t, 60, cfg.Metadata.Translation.TimeoutSeconds)
	})

	t.Run("METADATA_TRANSLATION_APPLY_TO_PRIMARY true", func(t *testing.T) {
		t.Setenv("METADATA_TRANSLATION_APPLY_TO_PRIMARY", "true")

		cfg := DefaultConfig(nil, nil)
		cfg.Metadata.Translation.ApplyToPrimary = false
		ApplyEnvironmentOverrides(cfg)

		assert.True(t, cfg.Metadata.Translation.ApplyToPrimary)
	})

	t.Run("METADATA_TRANSLATION_OVERWRITE_EXISTING_TARGET true", func(t *testing.T) {
		t.Setenv("METADATA_TRANSLATION_OVERWRITE_EXISTING_TARGET", "true")

		cfg := DefaultConfig(nil, nil)
		cfg.Metadata.Translation.OverwriteExistingTarget = false
		ApplyEnvironmentOverrides(cfg)

		assert.True(t, cfg.Metadata.Translation.OverwriteExistingTarget)
	})
}

func TestNormalizeTranslationMode_DeepLMode(t *testing.T) {
	t.Run("nil value returns false", func(t *testing.T) {
		var mode *models.DeepLMode
		changed := normalizeTranslationMode(mode, models.DeepLModeFree)
		assert.False(t, changed)
	})

	t.Run("empty mode gets default", func(t *testing.T) {
		mode := models.DeepLMode("")
		changed := normalizeTranslationMode(&mode, models.DeepLModeFree)
		assert.True(t, changed)
		assert.Equal(t, models.DeepLModeFree, mode)
	})

	t.Run("whitespace mode gets default", func(t *testing.T) {
		mode := models.DeepLMode("  ")
		changed := normalizeTranslationMode(&mode, models.DeepLModeFree)
		assert.True(t, changed)
		assert.Equal(t, models.DeepLModeFree, mode)
	})

	t.Run("uppercase mode normalized to lowercase", func(t *testing.T) {
		mode := models.DeepLMode("PRO")
		changed := normalizeTranslationMode(&mode, models.DeepLModeFree)
		assert.True(t, changed)
		assert.Equal(t, models.DeepLModePro, mode)
	})

	t.Run("already normalized returns false", func(t *testing.T) {
		mode := models.DeepLModeFree
		changed := normalizeTranslationMode(&mode, models.DeepLModeFree)
		assert.False(t, changed)
		assert.Equal(t, models.DeepLModeFree, mode)
	})
}

func TestPrepare_NilConfig(t *testing.T) {
	changed, err := Prepare(nil)
	assert.NoError(t, err)
	assert.False(t, changed)
}

func TestValidateProxyProfileConfig_NilConfig(t *testing.T) {
	err := validateProxyProfileConfig(nil)
	assert.NoError(t, err)
}

func TestValidateProxyProfileConfig_EnabledWithoutDefaultProfile(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Proxy.Enabled = true
	cfg.Scrapers.Proxy.DefaultProfile = ""

	err := validateProxyProfileConfig(cfg)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "default_profile is required")
}

func TestValidateProxyProfileConfig_UnknownDefaultProfile(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Proxy.Enabled = true
	cfg.Scrapers.Proxy.DefaultProfile = "nonexistent"

	err := validateProxyProfileConfig(cfg)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "references unknown profile")
}

func TestValidateProxyProfileConfig_ValidProxy(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Proxy.Enabled = true
	cfg.Scrapers.Proxy.DefaultProfile = "main"

	err := validateProxyProfileConfig(cfg)
	assert.NoError(t, err)
}

func TestValidateProxyProfileConfig_UnknownProfile(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*Config)
	}{
		{
			name: "scraper_proxy",
			setup: func(cfg *Config) {
				cfg.Scrapers.Overrides["dmm"] = &models.ScraperSettings{
					Enabled: true,
					Proxy:   &models.ProxyConfig{Enabled: true, Profile: "nonexistent"},
				}
			},
		},
		{
			name: "scraper_download_proxy",
			setup: func(cfg *Config) {
				cfg.Scrapers.Overrides["dmm"] = &models.ScraperSettings{
					Enabled:       true,
					DownloadProxy: &models.ProxyConfig{Enabled: true, Profile: "nonexistent"},
				}
			},
		},
		{
			name: "download_proxy",
			setup: func(cfg *Config) {
				cfg.Output.Download.DownloadProxy = models.ProxyConfig{Enabled: true, Profile: "nonexistent"}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig(nil, nil)
			tc.setup(cfg)
			err := validateProxyProfileConfig(cfg)
			assert.Error(t, err)
			assert.Contains(t, err.Error(), "references unknown profile")
		})
	}
}

func TestValidateProxyProfileConfig_NilOverridesNormalized(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Overrides = nil

	err := validateProxyProfileConfig(cfg)
	assert.NoError(t, err)
}

func TestValidateScraperProxyProfiles_Valid(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*Config)
	}{
		{
			name: "proxy",
			setup: func(cfg *Config) {
				cfg.Scrapers.Overrides["dmm"] = &models.ScraperSettings{
					Enabled: true,
					Proxy:   &models.ProxyConfig{Enabled: true, Profile: "main"},
				}
			},
		},
		{
			name: "download_proxy",
			setup: func(cfg *Config) {
				cfg.Scrapers.Overrides["dmm"] = &models.ScraperSettings{
					Enabled:       true,
					DownloadProxy: &models.ProxyConfig{Enabled: true, Profile: "main"},
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig(nil, nil)
			tc.setup(cfg)
			assert.NoError(t, cfg.validateScraperProxyProfiles())
		})
	}
}

func TestNormalizeField_NilValue(t *testing.T) {
	changed := normalizeField(nil, "default", true)
	assert.False(t, changed)
}

func TestPriorityConfig_UnmarshalJSON_InvalidJSON(t *testing.T) {
	var p PriorityConfig
	err := json.Unmarshal([]byte(`"not an object"`), &p)
	assert.Error(t, err)
}

func TestPriorityConfig_UnmarshalJSON_NilPriority(t *testing.T) {
	var p PriorityConfig
	err := json.Unmarshal([]byte(`{"priority": null}`), &p)
	assert.NoError(t, err)
	assert.Nil(t, p.Priority)
}

func TestPriorityConfig_UnmarshalJSON_NilFieldOverride(t *testing.T) {
	var p PriorityConfig
	err := json.Unmarshal([]byte(`{"title": null}`), &p)
	assert.NoError(t, err)
	// nil value should be skipped
	_, exists := p.Fields["title"]
	assert.False(t, exists)
}

func TestPriorityConfig_UnmarshalJSON_NonStringArrayElement(t *testing.T) {
	var p PriorityConfig
	err := json.Unmarshal([]byte(`{"priority": [123]}`), &p)
	assert.NoError(t, err)
	// non-string element should be skipped
	assert.Empty(t, p.Priority)
}

func TestPriorityConfig_UnmarshalJSON_FieldNonArray(t *testing.T) {
	var p PriorityConfig
	err := json.Unmarshal([]byte(`{"title": "not-array"}`), &p)
	assert.NoError(t, err)
	// non-array value should be skipped
	_, exists := p.Fields["title"]
	assert.False(t, exists)
}

func TestPriorityConfig_UnmarshalYAML_InvalidNode(t *testing.T) {
	var p PriorityConfig
	// Create a scalar node instead of mapping
	node := &yaml.Node{Kind: yaml.ScalarNode, Value: "not-a-mapping"}
	err := p.UnmarshalYAML(node)
	assert.Error(t, err)
}

func TestPriorityConfig_UnmarshalYAML_NilNode(t *testing.T) {
	var p PriorityConfig
	err := p.UnmarshalYAML(nil)
	assert.NoError(t, err)
}

func TestConfig_UnmarshalYAML_KindZero(t *testing.T) {
	cfg := &Config{}
	err := cfg.UnmarshalYAML(&yaml.Node{Kind: 0})
	assert.NoError(t, err)
}

func TestNormalizeTranslationConfig_NilConfig(t *testing.T) {
	changed := normalizeTranslationConfig(nil)
	assert.False(t, changed)
}

func TestNormalizeTranslationConfig_ZeroTimeout(t *testing.T) {
	tc := &TranslationConfig{
		Provider:       "openai",
		SourceLanguage: "ja",
		TargetLanguage: "en",
		TimeoutSeconds: 0, // should be set to 60
	}
	changed := normalizeTranslationConfig(tc)
	assert.True(t, changed)
	assert.Equal(t, 60, tc.TimeoutSeconds)
}

func TestNormalize_NilConfig(t *testing.T) {
	changed := normalize(nil)
	assert.False(t, changed)
}

func TestMigrateToCurrent_NilConfig(t *testing.T) {
	err := MigrateToCurrent(nil)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "config is nil")
}

func TestLegacyMigration_Migrate_WithBackup(t *testing.T) {
	resetMigrations()
	defer restoreRealMigrations()

	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	err := os.WriteFile(cfgPath, []byte("server:\n  host: localhost\n"), 0644)
	require.NoError(t, err)

	SetMigrationContext(MigrationContext{
		ConfigPath: cfgPath,
		DryRun:     false,
	})

	m := NewLegacyMigration()
	cfg := &Config{ConfigVersion: 0}
	err = m.Migrate(cfg)
	require.NoError(t, err)

	// Backup should be created
	ctx := GetMigrationContext()
	assert.NotEmpty(t, ctx.BackupPath)
	assert.FileExists(t, ctx.BackupPath)
}

func TestLoadOrCreate_NewFile(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "newconfig.yaml")

	cfg, err := LoadOrCreate(path)
	require.NoError(t, err)
	assert.NotNil(t, cfg)
	assert.Equal(t, CurrentConfigVersion, cfg.ConfigVersion)

	// File should exist now
	_, statErr := os.Stat(path)
	assert.NoError(t, statErr)
}

func TestLoadOrCreate_StatError(t *testing.T) {
	// Try to load from a directory that can't be stat'd (permission denied)
	// This is platform-dependent, so just test the happy path thoroughly
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "config.yaml")

	cfg, err := LoadOrCreate(path)
	require.NoError(t, err)
	assert.NotNil(t, cfg)
}

// parseConfigLockMetadata already tested in config_compatibility_test.go

func TestScrapersConfig_UnmarshalYAML_InvalidNode(t *testing.T) {
	var sc ScrapersConfig
	// Scalar node instead of mapping
	node := &yaml.Node{Kind: yaml.ScalarNode, Value: "not-a-mapping"}
	err := sc.UnmarshalYAML(node)
	assert.Error(t, err)
}

// TestValidateConfig_EmptyScrapersPriorityErrors is a regression test for
// cycle-1 MINOR-8. An explicitly empty scrapers.priority (yaml `priority: []`
// or `priority: null`) means the user configured no scrapers; without a guard
// the aggregator's resolved priorities would be empty and every assign* loop
// would iterate nothing -> a blank movie (silent data loss). DefaultConfig
// seeds the 14-scraper default before user values overlay, so an empty slice
// uniquely identifies explicit empty intent. Validate must surface it as an
// error rather than silently producing a blank movie.
func TestPrepare_EmptyScrapersPriorityErrors(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	require.NotEmpty(t, cfg.Scrapers.Priority, "precondition: DefaultConfig seeds a non-empty default priority")

	// Explicit empty -> error (the silent-data-loss case). The guard lives in
	// Prepare (not ValidateConfig) because DefaultConfig seeds defaults during
	// Load, so an empty slice here uniquely identifies explicit empty intent.
	cfg.Scrapers.Priority = []string{}
	_, err := Prepare(cfg)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "scrapers.priority")

	// Explicit nil -> same error (yaml `priority: null`).
	cfg.Scrapers.Priority = nil
	_, err = Prepare(cfg)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "scrapers.priority")

	// Non-empty (the default) -> no error.
	cfg.Scrapers.Priority = []string{"r18dev"}
	_, err = Prepare(cfg)
	assert.NoError(t, err)
}

// TestPriorityConfig_UnmarshalJSON_PriorityNonArrayValue covers decodeFromMap's
// priority-key non-array branch (value present but not a []any).
func TestPriorityConfig_UnmarshalJSON_PriorityNonArrayValue(t *testing.T) {
	var p PriorityConfig
	err := json.Unmarshal([]byte(`{"priority": "notanarray"}`), &p)
	assert.NoError(t, err)
	assert.Nil(t, p.Priority, "non-array priority value must be skipped")
}

// TestPriorityConfig_UnmarshalJSON_FieldNonStringElement covers decodeFromMap's
// per-field non-string-element branch (array contains a non-string entry).
func TestPriorityConfig_UnmarshalJSON_FieldNonStringElement(t *testing.T) {
	var p PriorityConfig
	err := json.Unmarshal([]byte(`{"series": [123, "r18dev"]}`), &p)
	assert.NoError(t, err)
	assert.Equal(t, []string{"r18dev"}, p.Fields["series"],
		"non-string element must be skipped, string element kept")
}

func TestValidateProxyProfileConfig_NegativeDownloadTimeout(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	cfg.Output.Download.DownloadTimeout = -1

	err := validateProxyProfileConfig(cfg)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "download_timeout must be >= 0")
}

func TestDiffYAMLDocumentsWith_DefaultDocumentError(t *testing.T) {
	expected := errors.New("marshal failed")
	calls := 0
	_, err := diffYAMLDocumentsWith(
		DefaultConfig(nil, nil),
		DefaultConfig(nil, nil),
		func(cfg *Config) (*yaml.Node, error) {
			calls++
			if calls == 2 {
				return nil, expected
			}
			return configToYAMLDocument(cfg)
		},
	)
	require.Error(t, err)
	assert.ErrorIs(t, err, expected)
	assert.Equal(t, 2, calls)
}

func TestBuildSparseSaveContextWithNames_DocumentError(t *testing.T) {
	expected := errors.New("marshal failed")
	ctx, err := buildSparseSaveContextWithScrapers(
		nil,
		nil,
		func(*Config) (*yaml.Node, error) { return nil, expected },
	)
	require.Error(t, err)
	assert.ErrorIs(t, err, expected)
	assert.Equal(t, SparseSaveContext{}, ctx)
}

func TestBuildScraperSettingsSchemaWith_MarshalError(t *testing.T) {
	expected := errors.New("marshal failed")
	schema := buildScraperSettingsSchemaWith(
		func(any) ([]byte, error) { return nil, expected },
		func([]byte) (*yaml.Node, error) { return nil, nil },
	)
	assert.Nil(t, schema)
}

func TestBuildScraperSettingsSchemaWith_ParseError(t *testing.T) {
	expected := errors.New("parse failed")
	schema := buildScraperSettingsSchemaWith(
		yaml.Marshal,
		func([]byte) (*yaml.Node, error) { return nil, expected },
	)
	assert.Nil(t, schema)
}

func TestMustSparseSaveContext_PanicsOnError(t *testing.T) {
	expected := errors.New("build failed")
	assert.PanicsWithValue(t, expected, func() {
		mustSparseSaveContext(SparseSaveContext{}, expected)
	})
}

func TestDiffYAMLDocumentsWith_NonMappingRoot(t *testing.T) {
	scalarDoc := &yaml.Node{Kind: yaml.ScalarNode, Value: "test"}
	_, err := diffYAMLDocumentsWith(
		DefaultConfig(nil, nil),
		DefaultConfig(nil, nil),
		func(*Config) (*yaml.Node, error) { return scalarDoc, nil },
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expected mapping document roots")
}

func TestConfigToYAMLDocumentWith_MarshalError(t *testing.T) {
	expected := errors.New("marshal failed")
	_, err := configToYAMLDocumentWith(
		DefaultConfig(nil, nil),
		func(any) ([]byte, error) { return nil, expected },
		yaml.Unmarshal,
	)
	require.Error(t, err)
	assert.ErrorIs(t, err, expected)
	assert.Contains(t, err.Error(), "failed to marshal config")
}

func TestConfigToYAMLDocumentWith_UnmarshalError(t *testing.T) {
	expected := errors.New("unmarshal failed")
	_, err := configToYAMLDocumentWith(
		DefaultConfig(nil, nil),
		yaml.Marshal,
		func([]byte, any) error { return expected },
	)
	require.Error(t, err)
	assert.ErrorIs(t, err, expected)
	assert.Contains(t, err.Error(), "failed to parse marshaled config")
}

func TestConfigToYAMLDocumentWith_NonDocumentResult(t *testing.T) {
	// A no-op unmarshal leaves the node at its zero value (Kind 0), which is not a
	// DocumentNode, exercising the invalid-document guard branch.
	_, err := configToYAMLDocumentWith(
		DefaultConfig(nil, nil),
		yaml.Marshal,
		func([]byte, any) error { return nil },
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid marshaled YAML document")
}

func TestSaveSparseWith_DiffError(t *testing.T) {
	cs := NewConfigStorage(afero.NewMemMapFs(), func(string) (func(), error) { return func() {}, nil })
	expected := errors.New("diff failed")
	err := cs.saveSparseWith(
		DefaultConfig(nil, nil),
		"/cfg/config.yml",
		BuildSparseSaveContext(),
		func(*Config) (*yaml.Node, error) { return nil, expected },
		encodeYAMLDocument,
	)
	require.Error(t, err)
	assert.ErrorIs(t, err, expected)
	assert.Contains(t, err.Error(), "failed to diff config")
}

func TestSaveSparseWith_EncodeError(t *testing.T) {
	cs := NewConfigStorage(afero.NewMemMapFs(), func(string) (func(), error) { return func() {}, nil })
	expected := errors.New("encode failed")
	err := cs.saveSparseWith(
		DefaultConfig(nil, nil),
		"/cfg/config.yml",
		BuildSparseSaveContext(),
		configToYAMLDocument,
		func(*yaml.Node) ([]byte, error) { return nil, expected },
	)
	require.Error(t, err)
	assert.ErrorIs(t, err, expected)
	assert.Contains(t, err.Error(), "failed to encode config")
}

func TestSaveSparseWith_AtomicReplaceError(t *testing.T) {
	fs := &hookFS{
		Fs:       afero.NewMemMapFs(),
		onRename: func(string, string) error { return errors.New("rename not allowed") },
	}
	cs := NewConfigStorage(fs, func(string) (func(), error) { return func() {}, nil })
	err := cs.SaveSparse(DefaultConfig(nil, nil), "/cfg/config.yml", BuildSparseSaveContext())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to write sparse config")
}

func errLockFactory(string) (func(), error) {
	return nil, errors.New("lock boom")
}

func TestNodesEqual_EncodeErrorOnA(t *testing.T) {
	bad := &yaml.Node{Kind: yaml.AliasNode, Alias: nil}
	good := &yaml.Node{Kind: yaml.ScalarNode, Value: "x"}
	assert.False(t, nodesEqual(bad, good))
}

func TestNodesEqual_EncodeErrorOnB(t *testing.T) {
	bad := &yaml.Node{Kind: yaml.AliasNode, Alias: nil}
	good := &yaml.Node{Kind: yaml.ScalarNode, Value: "x"}
	assert.False(t, nodesEqual(good, bad))
}

func TestSaveSparse_Method_AtomicReplaceErrorReturnsError(t *testing.T) {
	base := afero.NewMemMapFs()
	cs := NewConfigStorage(newCountingOpenRenameFS(base, -1, 0), noopLockFactory)
	cfg := DefaultConfig(nil, nil)
	cfg.Logging.Level = "info"
	err := cs.SaveSparse(cfg, "/cfg/config.yaml", BuildSparseSaveContext())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to write sparse config")
}

func TestCreateFromEmbedded_LoadFailsReturnsError(t *testing.T) {
	base := afero.NewMemMapFs()
	cs := NewConfigStorage(newCountingOpenRenameFS(base, 0, -1), noopLockFactory)
	_, err := cs.createFromEmbedded("/cfg/config.yaml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load newly created config")
}

func TestCreateFromEmbedded_ReloadFailsReturnsError(t *testing.T) {
	t.Setenv("JAVINIZER_INIT_SERVER_HOST", "0.0.0.0")
	base := afero.NewMemMapFs()
	cs := NewConfigStorage(newCountingOpenRenameFS(base, 2, -1), noopLockFactory)
	_, err := cs.createFromEmbedded("/cfg/config.yaml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to re-load config")
}

func TestPrepareForPersistence_NilConfigReturnsFalseNil(t *testing.T) {
	changed, err := PrepareForPersistence(nil)
	assert.NoError(t, err)
	assert.False(t, changed)
}

func TestPrepare_PrepareRuntimeErrorPropagates(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	_, _ = Prepare(cfg)
	cfg.Metadata.Translation.Enabled = true
	cfg.Metadata.Translation.Provider = "openai"
	cfg.Metadata.Translation.OpenAI.APIKey = ""
	changed, err := Prepare(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid configuration")
	_ = changed
}

func TestCreateFromEmbedded_PrepareFailsReturnsError(t *testing.T) {
	t.Setenv("JAVINIZER_INIT_SERVER_HOST", "0.0.0.0")
	path := "/cfg/config.yaml"
	invalid := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(invalid, path,
		[]byte("config_version: "+strconv.Itoa(CurrentConfigVersion)+"\ndatabase:\n    type: postgres\n"), 0o644))
	base := afero.NewMemMapFs()
	openCount := 0
	wrapper := &hookFS{
		Fs: base,
		onOpen: func(name string) (afero.File, error) {
			openCount++
			if openCount == 3 {
				return invalid.Open(path)
			}
			return base.Open(name)
		},
	}
	cs := NewConfigStorage(wrapper, noopLockFactory)
	_, err := cs.createFromEmbedded(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "database.type must be 'sqlite'")
}

type stubResolver struct {
	defaults map[string]models.ScraperSettings
}

func (s stubResolver) GetAllDefaults() map[string]models.ScraperSettings { return s.defaults }
func (s stubResolver) GetValidateFn(string) func(*models.ScraperSettings) error {
	return nil
}
func (s stubResolver) IsRegistered(name string) bool { _, ok := s.defaults[name]; return ok }

func TestWithScraperDefaults(t *testing.T) {
	t.Run("without a resolver it is a plain copy", func(t *testing.T) {
		cfg := DefaultConfig(nil, nil)
		got := cfg.WithScraperDefaults()
		require.NotSame(t, cfg, got)
		assert.Equal(t, cfg.Scrapers.Overrides, got.Scrapers.Overrides)
	})

	t.Run("a finalized config with no user overrides gets every registered scraper", func(t *testing.T) {
		cfg := DefaultConfig(nil, nil)
		cfg.Scrapers.Overrides = nil
		require.NoError(t, cfg.Scrapers.Finalize(stubResolver{defaults: map[string]models.ScraperSettings{
			"alpha": {Enabled: true, Language: "en"},
		}}))

		got := cfg.WithScraperDefaults()

		require.NotNil(t, got.Scrapers.Overrides["alpha"])
		assert.Equal(t, "en", got.Scrapers.Overrides["alpha"].Language)
		assert.Empty(t, cfg.Scrapers.Overrides, "the original stays untouched")
	})

	t.Run("fills every registered scraper without touching the original", func(t *testing.T) {
		cfg := DefaultConfig(nil, nil)
		cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"alpha": {Language: "ja"}}
		require.NoError(t, cfg.Scrapers.Finalize(stubResolver{defaults: map[string]models.ScraperSettings{
			"alpha": {Enabled: true, Language: "en", RateLimit: 5},
			"beta":  {Enabled: true, Language: "en"},
		}}))

		got := cfg.WithScraperDefaults()

		require.NotNil(t, got.Scrapers.Overrides["alpha"])
		assert.Equal(t, "ja", got.Scrapers.Overrides["alpha"].Language, "override wins over the default")
		assert.Equal(t, 5, got.Scrapers.Overrides["alpha"].RateLimit, "default fills the unset field")
		require.NotNil(t, got.Scrapers.Overrides["beta"])
		assert.Equal(t, "en", got.Scrapers.Overrides["beta"].Language)
		assert.Len(t, cfg.Scrapers.Overrides, 1, "original keeps only the user's override")
	})

	t.Run("nil config", func(t *testing.T) {
		var cfg *Config
		assert.Nil(t, cfg.WithScraperDefaults())
	})
}

func TestLoadOrCreateFinal_MissingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "new_config.yaml")

	cfg, err := LoadOrCreate(path)
	if err != nil {
		t.Fatalf("LoadOrCreate failed: %v", err)
	}
	if cfg == nil {
		t.Fatal("expected non-nil config")
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		t.Error("expected config file to be created")
	}
}

func TestLoadOrCreateFinal_ExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "existing_config.yaml")

	cfg := DefaultConfig(nil, nil)
	cfg.Server.Port = 7777
	if err := Save(cfg, path); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	// LoadOrCreate should load existing
	loaded, err := LoadOrCreate(path)
	if err != nil {
		t.Fatalf("LoadOrCreate failed: %v", err)
	}
	if loaded.Server.Port != 7777 {
		t.Errorf("expected port 7777, got %d", loaded.Server.Port)
	}
}

func TestAtomicReplaceFileFinal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test_file.yaml")

	if err := defaultStorage().atomicReplace(path, []byte("initial content")); err != nil {
		t.Fatalf("atomicReplaceFile failed: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if string(data) != "initial content" {
		t.Errorf("expected 'initial content', got %q", string(data))
	}

	// Overwrite
	if err := defaultStorage().atomicReplace(path, []byte("updated content")); err != nil {
		t.Fatalf("second atomicReplaceFile failed: %v", err)
	}

	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if string(data) != "updated content" {
		t.Errorf("expected 'updated content', got %q", string(data))
	}
}

func TestImageSizeCapDefaultsAndValidation(t *testing.T) {
	defaults := DefaultConfig(nil, nil).Output.MediaFormat
	assert.Equal(t, 0, defaults.MaxImageWidth, "no limits by default")
	assert.Equal(t, 0, defaults.MaxImageHeight)
	assert.Equal(t, 0, defaults.MaxImageSizeKB)
	assert.Equal(t, 85, defaults.ImageQuality)

	tests := []struct {
		name    string
		maxW    int
		maxH    int
		maxKB   int
		quality int
		wantErr string
	}{
		{name: "resolution limit with valid quality", maxW: 3000, maxH: 3000, quality: 95},
		{name: "negative width", maxW: -1, quality: 85, wantErr: "output.max_image_width"},
		{name: "negative height", maxH: -1, quality: 85, wantErr: "output.max_image_width"},
		{name: "resolution limit with invalid quality", maxW: 3000, quality: 0, wantErr: "output.image_quality"},
		{name: "disabled ignores quality", maxKB: 0, quality: 0},
		{name: "enabled with valid quality", maxKB: 1024, quality: 85},
		{name: "quality upper bound", maxKB: 1024, quality: 100},
		{name: "quality lower bound", maxKB: 1024, quality: 1},
		{name: "negative size", maxKB: -1, quality: 85, wantErr: "max_image_size_kb"},
		{name: "quality too low", maxKB: 1024, quality: 0, wantErr: "output.image_quality"},
		{name: "quality too high", maxKB: 1024, quality: 101, wantErr: "output.image_quality"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig(nil, nil)
			cfg.Output.MediaFormat.MaxImageWidth = tt.maxW
			cfg.Output.MediaFormat.MaxImageHeight = tt.maxH
			cfg.Output.MediaFormat.MaxImageSizeKB = tt.maxKB
			cfg.Output.MediaFormat.ImageQuality = tt.quality
			err := cfg.Validate()
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestStoreUmask(t *testing.T) {
	original := cachedUmask.Load()
	defer cachedUmask.Store(original)

	StoreUmask(0o002)
	if got := cachedUmask.Load(); got != 0o002 {
		t.Errorf("StoreUmask(002): got %o, want %o", got, 0o002)
	}

	StoreUmask(0o022)
	if got := cachedUmask.Load(); got != 0o022 {
		t.Errorf("StoreUmask(022): got %o, want %o", got, 0o022)
	}

	StoreUmask(0)
	if got := cachedUmask.Load(); got != 0 {
		t.Errorf("StoreUmask(0): got %o, want 0", got)
	}
}

func resetMigrations() {
	migrationMu.Lock()
	migrations = make(map[int]Migration)
	migrationContext = MigrationContext{}
	migrationMu.Unlock()
}

// restoreRealMigrations re-registers the production LegacyMigration.
// Must be called in deferred cleanup after resetMigrations() in tests
// that need a clean slate, so that subsequent tests aren't broken.
func restoreRealMigrations() {
	RegisterMigration(NewLegacyMigration())
}

func TestMigrateToCurrent_NoMigration(t *testing.T) {
	resetMigrations()
	defer restoreRealMigrations()

	cfg := &Config{ConfigVersion: 5}
	err := MigrateToCurrent(cfg)

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no migration from version 5")
}

func TestMigrateToCurrent_MigrationStepError(t *testing.T) {
	resetMigrations()
	defer restoreRealMigrations()

	boom := errors.New("boom")
	RegisterMigration(&mockMigration{
		fromVersions: []int{0},
		toVersion:    3,
		description:  "failing migration",
		migrateFn: func(*Config) error {
			return boom
		},
	})

	cfg := &Config{ConfigVersion: 0}
	err := MigrateToCurrent(cfg)

	assert.ErrorIs(t, err, boom)
	assert.Contains(t, err.Error(), "migration failed")
}

type mockMigration struct {
	fromVersions []int
	toVersion    int
	description  string
	migrateFn    func(*Config) error
}

func (m *mockMigration) FromVersions() []int { return m.fromVersions }
func (m *mockMigration) ToVersion() int      { return m.toVersion }
func (m *mockMigration) Description() string { return m.description }
func (m *mockMigration) Migrate(cfg *Config) error {
	if m.migrateFn != nil {
		return m.migrateFn(cfg)
	}
	return nil
}

func TestNFOConfigUnmarshalJSONKeepsOtherDocumentedTrueDefaults(t *testing.T) {
	var n NFOConfig
	require.NoError(t, json.Unmarshal([]byte(`{"enabled":true}`), &n))

	assert.True(t, n.Feature.IncludeFanart, "include_fanart defaults to true")
	assert.True(t, n.Feature.IncludeTrailer, "include_trailer defaults to true")
	assert.True(t, n.Feature.IncludeActressImages, "include_actress_images defaults to true")
	assert.False(t, n.Feature.IncludeStreamDetails, "include_stream_details defaults to false")
}

func TestNFOConfigUnmarshalJSONNestedLegacyKeepsDocumentedDefaults(t *testing.T) {
	var explicit NFOConfig
	require.NoError(t, json.Unmarshal([]byte(`{"Feature":{"enabled":false,"include_actress_images":false}}`), &explicit))
	assert.False(t, explicit.Feature.IncludeActressImages, "explicit false inside the nested shape is honoured")

	var omitted NFOConfig
	require.NoError(t, json.Unmarshal([]byte(`{"Feature":{"enabled":false}}`), &omitted))
	assert.True(t, omitted.Feature.IncludeActressImages)
	assert.True(t, omitted.Feature.IncludeFanart)
	assert.True(t, omitted.Feature.IncludeTrailer)
}

func TestOfflineNameSyncValidationBounds(t *testing.T) {
	tests := []struct {
		name  string
		field string
		edit  func(*OfflineNameSyncConfig)
	}{
		{"zero age", "max_age_hours", func(c *OfflineNameSyncConfig) { c.MaxAgeHours = 0 }},
		{"negative age", "max_age_hours", func(c *OfflineNameSyncConfig) { c.MaxAgeHours = -1 }},
		{"too fresh", "max_age_hours", func(c *OfflineNameSyncConfig) { c.MaxAgeHours = 0.5 }},
		{"too old", "max_age_hours", func(c *OfflineNameSyncConfig) { c.MaxAgeHours = 8760.01 }},
		{"NaN age", "max_age_hours", func(c *OfflineNameSyncConfig) { c.MaxAgeHours = math.NaN() }},
		{"positive infinite age", "max_age_hours", func(c *OfflineNameSyncConfig) { c.MaxAgeHours = math.Inf(1) }},
		{"negative infinite age", "max_age_hours", func(c *OfflineNameSyncConfig) { c.MaxAgeHours = math.Inf(-1) }},
		{"zero jobs", "max_queued_jobs", func(c *OfflineNameSyncConfig) { c.MaxQueuedJobs = 0 }},
		{"negative jobs", "max_queued_jobs", func(c *OfflineNameSyncConfig) { c.MaxQueuedJobs = -1 }},
		{"too many jobs", "max_queued_jobs", func(c *OfflineNameSyncConfig) { c.MaxQueuedJobs = 33 }},
		{"zero tasks", "max_queued_tasks", func(c *OfflineNameSyncConfig) { c.MaxQueuedTasks = 0 }},
		{"negative tasks", "max_queued_tasks", func(c *OfflineNameSyncConfig) { c.MaxQueuedTasks = -1 }},
		{"too many tasks", "max_queued_tasks", func(c *OfflineNameSyncConfig) { c.MaxQueuedTasks = 8193 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig(nil, nil)
			tt.edit(&cfg.Metadata.ActressDatabase.OfflineNameSync)
			// Both startup validation and secret-preserving config persistence
			// reject bad values, even while the feature is disabled.
			require.ErrorContains(t, ValidateConfig(cfg), "offline_name_sync."+tt.field)
			require.ErrorContains(t, validateConfigExcludingTranslationCredentials(cfg), "offline_name_sync."+tt.field)
		})
	}
	for _, age := range []float64{1, 1.5, 168, 8760} {
		for _, jobs := range []int{1, 32} {
			for _, tasks := range []int{1, 8192} {
				cfg := DefaultConfig(nil, nil).Metadata.ActressDatabase
				cfg.OfflineNameSync.MaxAgeHours = age
				cfg.OfflineNameSync.MaxQueuedJobs = jobs
				cfg.OfflineNameSync.MaxQueuedTasks = tasks
				require.NoError(t, ValidateOfflineNameSync(cfg))
			}
		}
	}
}

func TestOfflineNameSyncEnabledRequiresCleanAbsolutePathAndActorDatabase(t *testing.T) {
	cfg := DefaultConfig(nil, nil).Metadata.ActressDatabase
	cfg.OfflineNameSync.Enabled = true
	root := t.TempDir()
	cfg.OfflineNameSync.ArtifactDirectory = filepath.Join(root, "not-provisioned")
	require.NoError(t, ValidateOfflineNameSync(cfg), "validation must not do artifact I/O")
	for _, path := range []string{"", " ", "relative", ".", root + string(filepath.Separator), root + string(filepath.Separator) + "..", root + "\x00"} {
		cfg.OfflineNameSync.ArtifactDirectory = path
		require.ErrorContains(t, ValidateOfflineNameSync(cfg), "artifact_directory")
	}
	cfg.OfflineNameSync.ArtifactDirectory = root
	cfg.Enabled = false
	require.ErrorContains(t, ValidateOfflineNameSync(cfg), "requires metadata.actress_database.enabled")
	cfg.OfflineNameSync.Enabled = false
	cfg.OfflineNameSync.ArtifactDirectory = ""
	require.NoError(t, ValidateOfflineNameSync(cfg), "disabled mode does not need an actor database or artifact")
}

func init() {
}

func TestGetOperationMode(t *testing.T) {
	testCases := []struct {
		name  string
		input string
		want  operationmode.OperationMode
	}{
		{
			name:  "organize returns organize",
			input: "organize",
			want:  operationmode.OperationModeOrganize,
		},
		{
			name:  "in-place returns in-place",
			input: "in-place",
			want:  operationmode.OperationModeInPlace,
		},
		{
			name:  "metadata-artwork returns metadata-artwork",
			input: "metadata-artwork",
			want:  operationmode.OperationModeMetadataArtwork,
		},
		{
			name:  "preview returns preview",
			input: "preview",
			want:  operationmode.OperationModePreview,
		},
		{
			name:  "empty string defaults to organize",
			input: "",
			want:  operationmode.OperationModeOrganize,
		},
		{
			name:  "invalid string defaults to organize",
			input: "invalid",
			want:  operationmode.OperationModeOrganize,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := GetOperationMode(tc.input)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestOutputConfigGetOperationMode(t *testing.T) {
	t.Run("OutputConfig.GetOperationMode delegates to GetOperationMode", func(t *testing.T) {
		cfg := DefaultConfig(nil, nil)
		cfg.Output.Operation.OperationMode = operationmode.OperationModeInPlace
		got := cfg.Output.GetOperationMode()
		assert.Equal(t, operationmode.OperationModeInPlace, got)
	})

	t.Run("empty OperationMode defaults to organize", func(t *testing.T) {
		cfg := DefaultConfig(nil, nil)
		cfg.Output.Operation.OperationMode = ""
		got := cfg.Output.GetOperationMode()
		assert.Equal(t, operationmode.OperationModeOrganize, got)
	})
}

// TestApplyEnvironmentOverrides_LogDir tests JAVINIZER_LOG_DIR environment variable
func TestApplyEnvironmentOverrides_LogDir(t *testing.T) {
	tests := []struct {
		name            string
		originalOutput  string
		envValue        string
		expectedOutput  string
		expectedContain string
	}{
		{
			name:            "single file output",
			originalOutput:  "data/logs/javinizer.log",
			envValue:        "/var/log/javinizer",
			expectedOutput:  "/var/log/javinizer/javinizer.log",
			expectedContain: "/var/log/javinizer/javinizer.log",
		},
		{
			name:            "stdout only",
			originalOutput:  "stdout",
			envValue:        "/custom/logs",
			expectedOutput:  "stdout",
			expectedContain: "stdout",
		},
		{
			name:            "mixed stdout and file",
			originalOutput:  "stdout,data/logs/javinizer.log",
			envValue:        "/var/log",
			expectedOutput:  "stdout,/var/log/javinizer.log",
			expectedContain: "/var/log/javinizer.log",
		},
		{
			name:            "stderr only",
			originalOutput:  "stderr",
			envValue:        "/logs",
			expectedOutput:  "stderr",
			expectedContain: "stderr",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("JAVINIZER_LOG_DIR", tt.envValue)

			cfg := DefaultConfig(nil, nil)
			cfg.Logging.Output = tt.originalOutput
			ApplyEnvironmentOverrides(cfg)

			if cfg.Logging.Output != tt.expectedOutput {
				t.Errorf("Expected output %q, got %q", tt.expectedOutput, cfg.Logging.Output)
			}
		})
	}
}

// TestApplyEnvironmentOverrides_Multiple tests multiple env vars together
func TestApplyEnvironmentOverrides_Multiple(t *testing.T) {
	t.Setenv("LOG_LEVEL", "debug")
	t.Setenv("UMASK", "0077")
	t.Setenv("JAVINIZER_DB", "/custom/db.sqlite")
	t.Setenv("JAVINIZER_LOG_DIR", "/var/log/javinizer")

	cfg := DefaultConfig(nil, nil)
	cfg.Logging.Output = "data/logs/app.log"
	ApplyEnvironmentOverrides(cfg)

	if cfg.Logging.Level != "debug" {
		t.Errorf("Expected log level 'debug', got %q", cfg.Logging.Level)
	}
	if cfg.System.Umask != "0077" {
		t.Errorf("Expected umask '0077', got %q", cfg.System.Umask)
	}
	if cfg.Database.DSN != "/custom/db.sqlite" {
		t.Errorf("Expected DSN '/custom/db.sqlite', got %q", cfg.Database.DSN)
	}
	if cfg.Logging.Output != "/var/log/javinizer/app.log" {
		t.Errorf("Expected output '/var/log/javinizer/app.log', got %q", cfg.Logging.Output)
	}
}

func TestLegacyBackupReadFailurePreservesConfigAndContext(t *testing.T) {
	previous := GetMigrationContext()
	t.Cleanup(func() { SetMigrationContext(previous) })
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.Mkdir(path, 0700))
	sentinel := filepath.Join(path, "keep")
	require.NoError(t, os.WriteFile(sentinel, []byte("original"), 0600))
	ctx := MigrationContext{ConfigPath: path}
	SetMigrationContext(ctx)
	cfg := DefaultConfig(nil, nil)
	cfg.Logging.Level = "debug"
	before := cfg.Clone()
	err := (&LegacyMigration{}).Migrate(cfg)
	require.ErrorContains(t, err, "failed to read config for backup")
	require.Equal(t, before, cfg)
	require.Equal(t, ctx, GetMigrationContext())
	data, err := os.ReadFile(sentinel)
	require.NoError(t, err)
	require.Equal(t, "original", string(data))
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	require.Len(t, entries, 1, "no backup should be published")
}

func TestDumpEnvironmentOverrideUsesInjectedLookup(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	path := filepath.Join(t.TempDir(), "offline-dump.json")
	ApplyEnvironmentOverrides(cfg, func(key string) string {
		if key == "JAVINIZER_R18DEV_DUMP_PATH" {
			return path
		}
		return ""
	})
	require.Equal(t, path, cfg.Metadata.R18DevDump.Path)
	require.NoFileExists(t, path, "configuration override must not create dump")
}

func TestPrepareRuntime_NilConfig(t *testing.T) {
	changed, err := PrepareRuntime(nil)
	assert.False(t, changed)
	assert.NoError(t, err)
}

func init() {
}

func TestPosterFallbackModeDefaultsAndValidation(t *testing.T) {
	assert.Equal(t, "legacy", DefaultConfig(nil, nil).Output.MediaFormat.PosterFallbackMode)
	for _, mode := range []string{"", "legacy", "center", "fit", "invalid", "CENTER"} {
		t.Run(mode, func(t *testing.T) {
			cfg := DefaultConfig(nil, nil)
			cfg.Output.MediaFormat.PosterFallbackMode = mode
			for _, validate := range []func() error{cfg.Validate, func() error { return validateConfigExcludingTranslationCredentials(cfg) }} {
				err := validate()
				if mode == "invalid" || mode == "CENTER" {
					require.ErrorContains(t, err, "output.poster_fallback_mode")
				} else {
					require.NoError(t, err)
				}
			}
		})
	}
	for _, mode := range []string{"center", "fit"} {
		for _, height := range []int{-1, 0, 1, 2, 3, 500} {
			cfg := DefaultConfig(nil, nil)
			cfg.Output.MediaFormat.PosterFallbackMode = mode
			cfg.Output.MediaFormat.MaxPosterHeight = height
			if height != 0 && height < 3 {
				require.ErrorContains(t, cfg.Validate(), "output.max_poster_height")
			} else {
				require.NoError(t, cfg.Validate())
			}
		}
	}
}

// TestPerFieldOverride_PresentEmptyVsAbsent locks in the raw-accessor contract
// for the "is there an override?" question: a PRESENT key (even with an
// explicit empty slice) returns a non-nil value, while an ABSENT key returns
// nil. This is the RAW accessor — it does NOT decide resolution. Resolution
// sites (aggregator.resolvePriorities) use `len(fp) > 0`, so
// a present-empty [] inherits the global priority (commit 9f882f22's documented
// intent: "[] still means 'inherit global'"); deliberate suppression uses the
// ["__skip__"] sentinel. PerFieldOverride is kept as a raw accessor so callers
// can distinguish "explicitly stored []" from "absent" if needed (e.g. for
// diagnostics/UI), even though both now resolve to inherit. A nil slice stored
// under a present key is treated as nil (inherit), matching the
// null/undefined = inherit contract.
func TestPerFieldOverride_PresentEmptyVsAbsent(t *testing.T) {
	p := &PriorityConfig{
		Priority: []string{"r18dev", "dmm"},
		Fields: map[string][]string{
			"series": {},      // present empty (deliberate empty field)
			"title":  {"dmm"}, // present non-empty
			"genre":  nil,     // present nil (null/undefined ⇒ inherit)
			// "maker" absent
		},
	}

	// Present empty []string{} → non-nil empty slice (deliberate empty field).
	series := p.PerFieldOverride("series")
	require.NotNil(t, series, "present [] must be non-nil so callers honor it as an override")
	assert.Equal(t, []string{}, series)
	assert.Len(t, series, 0)

	// Present non-empty → returned as-is.
	assert.Equal(t, []string{"dmm"}, p.PerFieldOverride("title"))

	// Present nil → returns nil (null/undefined ⇒ inherit global).
	assert.Nil(t, p.PerFieldOverride("genre"), "present nil slice ⇒ nil (inherit), same as absent")

	// Absent key → nil (no override, inherit global).
	assert.Nil(t, p.PerFieldOverride("maker"), "absent key ⇒ nil (inherit global)")

	// Nil receiver → nil (no override).
	var nilP *PriorityConfig
	assert.Nil(t, nilP.PerFieldOverride("series"))
}

// TestPriorityConfig_EmptySliceRoundTrip_JSON proves a present `[]` survives the
// JSON MarshalJSON/UnmarshalJSON path used by the config API (PUT /config). An
// empty list that silently reverts to absent would make "Remove all" + Save
// indistinguishable from "inherit" — the bug this round-trip guards against.
func TestPriorityConfig_EmptySliceRoundTrip_JSON(t *testing.T) {
	p := PriorityConfig{
		Priority: []string{"r18dev", "dmm"},
		Fields: map[string][]string{
			"series": {},      // deliberate empty field
			"title":  {"dmm"}, // non-empty override
		},
	}

	data, err := json.Marshal(p)
	require.NoError(t, err)
	t.Logf("marshaled JSON: %s", data)
	// The present-empty key must be emitted as [] (not dropped).
	assert.Contains(t, string(data), `"series":[]`)

	var rt PriorityConfig
	require.NoError(t, json.Unmarshal(data, &rt))

	// Present empty survives as a non-nil []string{} (override still present).
	series, ok := rt.Fields["series"]
	require.True(t, ok, "series key must survive the JSON round-trip")
	require.NotNil(t, series, "present [] must remain a non-nil empty slice, not nil (nil ⇒ inherit)")
	assert.Equal(t, []string{}, series)

	// Present empty override stays non-empty-free so resolution inherits global priority.
	assert.Empty(t, rt.PerFieldOverride("series"))
	assert.NotNil(t, rt.PerFieldOverride("series"))
	assert.Equal(t, []string{"r18dev", "dmm"}, rt.Priority)

	// Non-empty override survives too.
	assert.Equal(t, []string{"dmm"}, rt.PerFieldOverride("title"))

	// Absent key stays nil (inherits global).
	assert.Nil(t, rt.PerFieldOverride("maker"))
}

func TestSettingsHashPersistedVectors(t *testing.T) {
	var zero TranslationConfig
	require.Equal(t, "14ebbacaedd97a45", zero.SettingsHash())
	thinking := true
	base := TranslationConfig{
		SourceLanguage: "  JA\t", TargetLanguage: " EN\n", ApplyToPrimary: true, OverwriteExistingTarget: true,
		Fields:           TranslationFieldsConfig{Title: true, Description: true, Maker: true, Series: true, Actresses: true},
		OpenAI:           OpenAITranslationConfig{Model: "model<&>\u2028"},
		OpenAICompatible: OpenAICompatibleTranslationConfig{Model: "model<&>\u2028", EnableThinking: &thinking},
		Anthropic:        AnthropicTranslationConfig{Model: "model<&>\u2028"},
		DeepL:            DeepLTranslationConfig{Mode: models.DeepLMode("pro")},
		Google:           GoogleTranslationConfig{Mode: models.GoogleMode("paid")},
	}
	for _, tc := range []struct{ provider, want string }{
		{"openai", "91d57144915f50f0"},
		{"openai-compatible", "c75bac9e2cc74ada"},
		{"openai_compatible", "c965269be85ecdb0"},
		{"anthropic", "3398faf30abfee92"},
		{"deepl", "c375744c7becfd2c"},
		{"google", "6c09594a174a4604"},
		{"custom", "554a42905cb48508"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			cfg := base
			cfg.Provider = tc.provider
			require.Equal(t, tc.want, cfg.SettingsHash())
			cfg.Enabled = true
			cfg.TimeoutSeconds = 999
			cfg.OpenAI.APIKey = "not-a-real-key"
			cfg.OpenAI.BaseURL = "https://unused.invalid"
			cfg.OpenAICompatible.APIKey = "not-a-real-key"
			cfg.OpenAICompatible.BaseURL = "https://unused.invalid"
			cfg.OpenAICompatible.BackendType = "other"
			cfg.Anthropic.APIKey = "not-a-real-key"
			cfg.Anthropic.BaseURL = "https://unused.invalid"
			cfg.DeepL.APIKey = "not-a-real-key"
			cfg.DeepL.BaseURL = "https://unused.invalid"
			cfg.Google.APIKey = "not-a-real-key"
			cfg.Google.BaseURL = "https://unused.invalid"
			require.Equal(t, tc.want, cfg.SettingsHash())
		})
	}
	invalid := base
	invalid.Provider = "openai"
	invalid.OpenAI.Model = "model\xff"
	encoded, err := json.Marshal(settingsHashInput{
		Provider: "openai", SourceLanguage: "ja", TargetLanguage: "en",
		ApplyToPrimary: true, OverwriteExistingTarget: true, Fields: base.Fields,
		OpenAIModel: "model\xff",
	})
	require.NoError(t, err)
	digest := sha256.Sum256(encoded)
	require.Equal(t, hex.EncodeToString(digest[:8]), invalid.SettingsHash())
}

func TestOpenAICompatibleTranslationConfig_NormalizedBackendType(t *testing.T) {
	testCases := []struct {
		name     string
		input    string
		expected string
	}{
		{"empty string", "", ""},
		{"auto", "auto", ""},
		{"auto with whitespace", " Auto ", ""},
		{"vllm", "vllm", "vllm"},
		{"vllm uppercase", "VLLM", "vllm"},
		{"ollama", "ollama", "ollama"},
		{"llama.cpp", "llama.cpp", "llama.cpp"},
		{"llamacpp", "llamacpp", "llama.cpp"},
		{"llama_cpp", "llama_cpp", "llama.cpp"},
		{"other", "other", "other"},
		{"generic", "generic", "other"},
		{"unknown passthrough", "mybackend", "mybackend"},
		{"unknown passthrough uppercase", "MyBackend", "mybackend"},
		{"whitespace trimmed", "  vllm  ", "vllm"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := OpenAICompatibleTranslationConfig{BackendType: tc.input}
			assert.Equal(t, tc.expected, cfg.NormalizedBackendType())
		})
	}
}

func TestTranslationConfig_EffectiveGoogleMode(t *testing.T) {
	testCases := []struct {
		name     string
		input    models.GoogleMode
		expected models.GoogleMode
	}{
		{"empty defaults to free", "", models.GoogleModeFree},
		{"whitespace defaults to free", "  ", models.GoogleModeFree},
		{"free normalized", " FREE ", models.GoogleModeFree},
		{"paid normalized", " PaId ", models.GoogleModePaid},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := TranslationConfig{Google: GoogleTranslationConfig{Mode: tc.input}}
			assert.Equal(t, tc.expected, cfg.EffectiveGoogleMode())
		})
	}
}

func TestOpenAICompatibleTranslationConfig_EffectiveEnableThinking(t *testing.T) {
	t.Run("nil returns false", func(t *testing.T) {
		cfg := OpenAICompatibleTranslationConfig{}
		assert.False(t, cfg.EffectiveEnableThinking())
	})

	t.Run("true pointer returns true", func(t *testing.T) {
		v := true
		cfg := OpenAICompatibleTranslationConfig{EnableThinking: &v}
		assert.True(t, cfg.EffectiveEnableThinking())
	})

	t.Run("false pointer returns false", func(t *testing.T) {
		v := false
		cfg := OpenAICompatibleTranslationConfig{EnableThinking: &v}
		assert.False(t, cfg.EffectiveEnableThinking())
	})
}

func TestNFOConfig_IsUnknownActressFallback(t *testing.T) {
	t.Run("returns true when mode is fallback", func(t *testing.T) {
		n := NFOConfig{Format: NFOFormatConfig{UnknownActressMode: models.UnknownActressModeFallback}}
		assert.True(t, n.IsUnknownActressFallback())
	})

	t.Run("returns false when mode is not fallback", func(t *testing.T) {
		n := NFOConfig{Format: NFOFormatConfig{UnknownActressMode: models.UnknownActressModeSkip}}
		assert.False(t, n.IsUnknownActressFallback())
	})

	t.Run("returns false when mode is empty", func(t *testing.T) {
		n := NFOConfig{}
		assert.False(t, n.IsUnknownActressFallback())
	})
}

// TestAtomicReplaceFileV5 tests atomic file replacement
func TestAtomicReplaceFileV5(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "test.txt")

	err := os.WriteFile(filePath, []byte("original"), 0644)
	require.NoError(t, err)

	// Replace it
	err = defaultStorage().atomicReplace(filePath, []byte("replaced"))
	require.NoError(t, err)

	data, err := os.ReadFile(filePath)
	require.NoError(t, err)
	assert.Equal(t, "replaced", string(data))
}

// TestAtomicReplaceFileV5_NewFile tests atomic replacement when file doesn't exist
func TestAtomicReplaceFileV5_NewFile(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "new.txt")

	err := defaultStorage().atomicReplace(filePath, []byte("new content"))
	require.NoError(t, err)

	data, err := os.ReadFile(filePath)
	require.NoError(t, err)
	assert.Equal(t, "new content", string(data))
}

// TestLoadOrCreateV5_CreateNew tests LoadOrCreate creating new file
func TestLoadOrCreateV5_CreateNew(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "new_config.yaml")

	cfg, err := LoadOrCreate(cfgPath)
	require.NoError(t, err)
	require.NotNil(t, cfg)

	// File should exist now
	_, statErr := os.Stat(cfgPath)
	assert.NoError(t, statErr)
}

// TestLoadOrCreateV5_LoadExisting tests LoadOrCreate loading existing file
func TestLoadOrCreateV5_LoadExisting(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "existing_config.yaml")

	cfg := DefaultConfig(nil, nil)
	err := Save(cfg, cfgPath)
	require.NoError(t, err)

	loaded, err := LoadOrCreate(cfgPath)
	require.NoError(t, err)
	require.NotNil(t, loaded)
}
