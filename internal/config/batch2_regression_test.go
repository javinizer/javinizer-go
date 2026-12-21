package config

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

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

func TestConfigClone_DeepCopiesTrustedCollisionSources(t *testing.T) {
	orig := DefaultConfig(nil, nil)
	orig.Metadata.ActressDatabase.TrustedCollisionSources = []string{"dmm", "r18dev"}

	cloned := orig.Clone()
	require.Equal(t, []string{"dmm", "r18dev"}, cloned.Metadata.ActressDatabase.TrustedCollisionSources)

	cloned.Metadata.ActressDatabase.TrustedCollisionSources[0] = "mutated"
	assert.Equal(t, []string{"dmm", "r18dev"}, orig.Metadata.ActressDatabase.TrustedCollisionSources)

	orig.Metadata.ActressDatabase.TrustedCollisionSources = nil
	assert.Nil(t, orig.Clone().Metadata.ActressDatabase.TrustedCollisionSources)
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
