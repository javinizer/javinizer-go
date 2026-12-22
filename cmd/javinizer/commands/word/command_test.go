package word_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/word"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupWordTestDB(t *testing.T) (string, string) {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "data", "test.db")
	require.NoError(t, os.MkdirAll(filepath.Dir(dbPath), 0o755))
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = dbPath
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, config.Save(cfg, configPath))
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	require.NoError(t, db.Close())
	return configPath, dbPath
}

func runWordCmd(configPath string, args ...string) error {
	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().String("config", configPath, "config file")
	root.AddCommand(word.NewCommand())
	root.SetArgs(append([]string{"word"}, args...))
	return root.Execute()
}

func TestWordImportAndAddValidation(t *testing.T) {
	t.Run("hard abort on bad mode", func(t *testing.T) {
		configPath, _ := setupWordTestDB(t)
		file := filepath.Join(t.TempDir(), "in.json")
		require.NoError(t, os.WriteFile(file, []byte(`[{"original":"A","replacement":"B","match_mode":"wildcard"},{"original":"C","replacement":"D","match_mode":"bogus"}]`), 0o644))
		require.ErrorContains(t, runWordCmd(configPath, "import", file), "invalid match_mode")
		stdout, _ := testutil.CaptureOutput(t, func() { require.NoError(t, runWordCmd(configPath, "list")) })
		assert.NotContains(t, stdout, "-> B ")
	})

	t.Run("hard abort on empty original", func(t *testing.T) {
		configPath, _ := setupWordTestDB(t)
		file := filepath.Join(t.TempDir(), "in.json")
		require.NoError(t, os.WriteFile(file, []byte(`[{"original":"","replacement":"B","match_mode":"wildcard"}]`), 0o644))
		require.ErrorContains(t, runWordCmd(configPath, "import", file), "empty original")
	})

	t.Run("add rejects empty original", func(t *testing.T) {
		configPath, _ := setupWordTestDB(t)
		require.Error(t, runWordCmd(configPath, "add", "", "x", "--mode", "wildcard"))
	})

	t.Run("wildcard persists and lists", func(t *testing.T) {
		configPath, dbPath := setupWordTestDB(t)
		require.NoError(t, runWordCmd(configPath, "add", "チ?ポ", "チンポ", "--mode", "wildcard"))
		require.Error(t, runWordCmd(configPath, "add", "bad", "x", "--mode", "regex"))
		stdout, _ := testutil.CaptureOutput(t, func() { require.NoError(t, runWordCmd(configPath, "list")) })
		assert.Contains(t, stdout, "チ?ポ")
		assert.Contains(t, stdout, "[wildcard]")
		db, err := database.New(&database.Config{Type: "sqlite", DSN: dbPath})
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		stored, err := database.NewWordReplacementRepository(db).FindByOriginal(context.Background(), "チ?ポ")
		require.NoError(t, err)
		assert.Equal(t, "wildcard", stored.MatchMode)
	})
}

func executePersistedCatalogCLI(t *testing.T, configPath string, args ...string) (string, string, error) {
	t.Helper()
	root := &cobra.Command{Use: "test", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", "", "config file")
	root.AddCommand(word.NewCommand())
	var output, diagnostics bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&diagnostics)
	root.SetArgs(append([]string{"--config", configPath, "word"}, args...))
	capturePath := filepath.Join(t.TempDir(), "console.txt")
	capture, err := os.Create(capturePath)
	require.NoError(t, err)
	var cmdErr, closeErr error
	func() {
		oldOut, oldErr := os.Stdout, os.Stderr
		os.Stdout, os.Stderr = capture, capture
		defer func() { os.Stdout, os.Stderr = oldOut, oldErr; closeErr = capture.Close() }()
		cmdErr = root.Execute()
	}()
	require.NoError(t, closeErr)
	console, err := os.ReadFile(capturePath)
	require.NoError(t, err)
	return string(console) + diagnostics.String(), output.String(), cmdErr
}

type persistedCatalogRow struct {
	ID                                      uint
	Original, Replacement, MatchMode        string
	CreatedType, CreatedValue, UpdatedValue string
}

func snapshotPersistedCatalog(t *testing.T, db *database.DB) ([]persistedCatalogRow, int64) {
	t.Helper()
	var rows []persistedCatalogRow
	require.NoError(t, db.Raw(`SELECT id, original, replacement, match_mode,
 typeof(created_at) AS created_type, quote(created_at) AS created_value,
 quote(updated_at) AS updated_value FROM word_replacements
 WHERE original LIKE 'catalog-fixture-%' ORDER BY id`).Scan(&rows).Error)
	var count int64
	require.NoError(t, db.Table("word_replacements").Count(&count).Error)
	return rows, count
}

func TestWordCLIContainsDamagedPersistedCatalog(t *testing.T) {
	for _, tc := range []struct {
		name, operation           string
		damaged                   any
		storageType, storageValue string
		jsonFailure               bool
	}{
		{"list_unreadable_timestamp", "list", []byte{0xff}, "blob", "X'FF'", false},
		{"export_unreadable_timestamp", "export", []byte{0xff}, "blob", "X'FF'", false},
		{"export_non_json_timestamp", "export", int64(253402300800), "integer", "253402300800", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			for _, key := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "JAVINIZER_HOME"} {
				t.Setenv(key, filepath.Join(dir, key))
			}
			for _, key := range []string{"LOG_LEVEL", "UMASK", "JAVINIZER_TEMP_DIR", "JAVINIZER_DB", "JAVINIZER_LOG_DIR", "JAVINIZER_R18DEV_DUMP_PATH", "JAVINIZER_E2E_SCRAPERS"} {
				t.Setenv(key, "")
			}
			cfg := config.DefaultConfig(nil, nil)
			cfg.Database.DSN = filepath.Join(dir, "catalog.sqlite")
			cfg.System.TempDir = filepath.Join(dir, "temp")
			cfg.System.VersionCheckEnabled = false
			cfg.Logging.Output = "stdout"
			configPath := filepath.Join(dir, "config.yaml")
			require.NoError(t, config.Save(cfg, configPath))
			cfg, err := config.LoadOrCreate(configPath)
			require.NoError(t, err)
			configBefore, err := os.ReadFile(configPath)
			require.NoError(t, err)

			deps, err := commandutil.NewDependencies(cfg)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, deps.Close()) })
			repo := database.NewWordReplacementRepository(deps.DB)
			ts := time.Date(2024, time.May, 6, 7, 8, 9, 0, time.UTC)
			healthy := models.WordReplacement{Original: "catalog-fixture-healthy", Replacement: "healthy mapping", CreatedAt: ts, UpdatedAt: ts, MatchMode: models.MatchModeLiteral}
			damaged := models.WordReplacement{Original: "catalog-fixture-damaged", Replacement: "preserved mapping", CreatedAt: ts, UpdatedAt: ts, MatchMode: models.MatchModeWildcard}
			require.False(t, database.IsDefaultWordReplacement(healthy.Original))
			require.False(t, database.IsDefaultWordReplacement(damaged.Original))
			require.NoError(t, repo.Create(t.Context(), &healthy))
			require.NoError(t, repo.Create(t.Context(), &damaged))
			require.NotZero(t, healthy.ID)
			require.NotZero(t, damaged.ID)
			require.NotEqual(t, healthy.ID, damaged.ID)

			res := deps.DB.Exec("UPDATE word_replacements SET created_at = ? WHERE id = ?", tc.damaged, damaged.ID)
			require.NoError(t, res.Error)
			require.EqualValues(t, 1, res.RowsAffected)
			before, countBefore := snapshotPersistedCatalog(t, deps.DB)
			require.Len(t, before, 2)
			require.Equal(t, damaged.ID, before[1].ID)
			require.Equal(t, tc.storageType, before[1].CreatedType)
			require.Equal(t, tc.storageValue, before[1].CreatedValue)
			if tc.jsonFailure {
				readable, err := repo.FindByID(t.Context(), damaged.ID)
				require.NoError(t, err)
				require.Equal(t, 10000, readable.CreatedAt.Year())
			}

			exportPath := filepath.Join(dir, "backup.json")
			sentinel := []byte("existing backup must survive a failed export\n")
			require.NoError(t, os.WriteFile(exportPath, sentinel, 0o600))
			attempts := [][]string{{tc.operation}}
			if tc.operation == "export" {
				attempts = [][]string{{"export", exportPath}, {"export"}}
			}
			for _, args := range attempts {
				console, output, err := executePersistedCatalogCLI(t, configPath, args...)
				if tc.jsonFailure {
					require.ErrorContains(t, err, "failed to marshal JSON:")
					var marshalErr *json.MarshalerError
					require.ErrorAs(t, err, &marshalErr)
					require.Equal(t, reflect.TypeOf(&time.Time{}), marshalErr.Type)
					require.ErrorContains(t, marshalErr.Err, "year outside of range")
				} else {
					require.ErrorContains(t, err, "failed to list word replacements:")
					require.ErrorContains(t, err, "Scan error")
					require.ErrorContains(t, err, "created_at")
				}
				require.NotContains(t, err.Error(), "failed to initialize dependencies")
				require.Empty(t, output)
				for _, s := range []string{`"original":`, `"replacement":`, healthy.Original, damaged.Original, "Exported ", "=== Word Replacements ===", "Total:", "No word replacements configured"} {
					require.NotContains(t, console, s)
				}
				got, err := os.ReadFile(exportPath)
				require.NoError(t, err)
				require.Equal(t, sentinel, got)
				after, countAfter := snapshotPersistedCatalog(t, deps.DB)
				require.Equal(t, before, after)
				require.Equal(t, countBefore, countAfter)
				got, err = os.ReadFile(configPath)
				require.NoError(t, err)
				require.Equal(t, configBefore, got)
			}

			res = deps.DB.Exec("UPDATE word_replacements SET created_at = ? WHERE id = ?", ts, damaged.ID)
			require.NoError(t, res.Error)
			require.EqualValues(t, 1, res.RowsAffected)
			console, output, err := executePersistedCatalogCLI(t, configPath, "list")
			require.NoError(t, err)
			require.Empty(t, output)
			for _, s := range []string{"=== Word Replacements ===", healthy.Original, healthy.Replacement, damaged.Original, damaged.Replacement} {
				require.Contains(t, console, s)
			}
			console, output, err = executePersistedCatalogCLI(t, configPath, "export", exportPath)
			require.NoError(t, err)
			require.Empty(t, output)
			require.Contains(t, console, "Exported ")
			data, err := os.ReadFile(exportPath)
			require.NoError(t, err)
			var exported []models.WordReplacement
			require.NoError(t, json.Unmarshal(data, &exported))
			require.Len(t, exported, int(countBefore))
			var custom []models.WordReplacement
			for _, m := range exported {
				if strings.HasPrefix(m.Original, "catalog-fixture-") {
					custom = append(custom, m)
				}
			}
			require.ElementsMatch(t, []models.WordReplacement{healthy, damaged}, custom)
			got, err := os.ReadFile(configPath)
			require.NoError(t, err)
			require.Equal(t, configBefore, got)
		})
	}
}
