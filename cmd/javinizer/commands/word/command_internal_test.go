package word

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

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupWordDB(t *testing.T) (string, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "data", "test.db")
	require.NoError(t, os.MkdirAll(filepath.Dir(dbPath), 0o755))
	cfgPath, cfg := testutil.CreateTestConfig(t, func(c *config.Config) { c.Database.DSN = dbPath })
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: dbPath, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	require.NoError(t, db.Close())
	return cfgPath, dbPath
}

func runWordRoot(configPath string, args ...string) error {
	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().String("config", configPath, "config file")
	root.AddCommand(NewCommand())
	root.SetArgs(append([]string{"word"}, args...))
	return root.Execute()
}

func executePersistedWordCLI(t *testing.T, configPath string, args ...string) (string, string, error) {
	t.Helper()
	root := &cobra.Command{Use: "test", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", "", "config file")
	root.AddCommand(NewCommand())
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

func TestWordCommandsAndValidation(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"bad_mode", `[{"original":"A","replacement":"B","match_mode":"wildcard"},{"original":"C","replacement":"D","match_mode":"bogus"}]`, "invalid match_mode"},
		{"empty_original", `[{"original":"","replacement":"B","match_mode":"wildcard"}]`, "empty original"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfgPath, _ := setupWordDB(t)
			file := filepath.Join(t.TempDir(), "in.json")
			require.NoError(t, os.WriteFile(file, []byte(tc.body), 0o644))
			require.ErrorContains(t, runWordRoot(cfgPath, "import", file), tc.want)
			if tc.name == "bad_mode" {
				out, _ := testutil.CaptureOutput(t, func() { require.NoError(t, runWordRoot(cfgPath, "list")) })
				assert.NotContains(t, out, "-> B ")
			}
		})
	}
	t.Run("add_validation_and_wildcard", func(t *testing.T) {
		cfgPath, dbPath := setupWordDB(t)
		require.Error(t, runWordRoot(cfgPath, "add", "", "x", "--mode", "wildcard"))
		require.NoError(t, runWordRoot(cfgPath, "add", "チ?ポ", "チンポ", "--mode", "wildcard"))
		require.Error(t, runWordRoot(cfgPath, "add", "bad", "x", "--mode", "regex"))
		out, _ := testutil.CaptureOutput(t, func() { require.NoError(t, runWordRoot(cfgPath, "list")) })
		assert.Contains(t, out, "チ?ポ")
		assert.Contains(t, out, "[wildcard]")
		db, err := database.New(&database.Config{Type: "sqlite", DSN: dbPath})
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		stored, err := database.NewWordReplacementRepository(db).FindByOriginal(context.Background(), "チ?ポ")
		require.True(t, err == nil && stored.MatchMode == "wildcard")
	})
	t.Run("internal_upsert_remove_and_missing", func(t *testing.T) {
		cfgPath, _ := setupWordDB(t)
		assert.ErrorContains(t, runWordImport(&cobra.Command{}, []string{"/nonexistent/file.json"}, cfgPath), "failed to read file")
		require.NoError(t, runWordAdd(&cobra.Command{}, []string{"UpsertWord", "OldReplacement"}, cfgPath))
		importPath := filepath.Join(t.TempDir(), "words.json")
		require.NoError(t, os.WriteFile(importPath, []byte(`[{"original": "UpsertWord", "replacement": "NewReplacement"}]`), 0o644))
		require.NoError(t, runWordRoot(cfgPath, "import", importPath))
		require.NoError(t, runWordAdd(&cobra.Command{}, []string{"CobraRemove", "Replaced"}, cfgPath))
		require.NoError(t, runWordRoot(cfgPath, "remove", "CobraRemove"))
	})
}

func TestReplacementDatabaseRejectionAndImportContinuation(t *testing.T) {
	dir := t.TempDir()
	path, cfg := testutil.CreateTestConfig(t, func(c *config.Config) {
		c.Database.DSN, c.System.TempDir, c.System.VersionCheckEnabled, c.Logging.Output = filepath.Join(dir, "database.sqlite"), filepath.Join(dir, "temp"), false, "stdout"
	})
	t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
	deps, err := commandutil.NewDependencies(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, deps.Close()) })
	repo := database.NewWordReplacementRepository(deps.DB)
	require.NoError(t, repo.Upsert(context.Background(), &models.WordReplacement{Original: "protected-fixture", Replacement: "kept"}))
	require.NoError(t, deps.DB.Exec(`CREATE TRIGGER reject_fixture_insert BEFORE INSERT ON word_replacements WHEN NEW.original = 'rejected-fixture' BEGIN SELECT RAISE(ABORT, 'replacement policy'); END`).Error)
	require.NoError(t, deps.DB.Exec(`CREATE TRIGGER reject_fixture_delete BEFORE DELETE ON word_replacements WHEN OLD.original = 'protected-fixture' BEGIN SELECT RAISE(ABORT, 'replacement policy'); END`).Error)
	cmd := &cobra.Command{}
	require.EqualError(t, runWordAdd(cmd, []string{"rejected-fixture", "not stored"}, path), "failed to add word replacement: create word replacement rejected-fixture: replacement policy")
	require.EqualError(t, runWordRemove(cmd, []string{"protected-fixture"}, path), "failed to remove word replacement: delete word replacement protected-fixture: replacement policy")
	kept, err := repo.FindByOriginal(context.Background(), "protected-fixture")
	require.True(t, err == nil && kept.Replacement == "kept")
	input := filepath.Join(dir, "import.json")
	require.NoError(t, os.WriteFile(input, []byte(`[{"original":"rejected-fixture","replacement":"not stored"},{"original":"accepted-fixture","replacement":"stored"}]`), 0o600))
	var cmdErr error
	output, _ := testutil.CaptureOutput(t, func() { cmdErr = runWordImport(cmd, []string{input}, path) })
	require.True(t, cmdErr == nil && strings.Contains(output, "Imported: 1, Skipped: 0, Errors: 1"))
	_, err = repo.FindByOriginal(context.Background(), "rejected-fixture")
	require.True(t, database.IsNotFound(err))
	accepted, err := repo.FindByOriginal(context.Background(), "accepted-fixture")
	require.True(t, err == nil && accepted.Replacement == "stored")
	err = runWordExport(cmd, []string{dir}, path)
	var pathErr *os.PathError
	require.ErrorAs(t, err, &pathErr)
	require.True(t, pathErr.Path == dir && strings.Contains(err.Error(), "failed to write file:"))
	kept, err = repo.FindByOriginal(context.Background(), "protected-fixture")
	require.True(t, err == nil && kept.Replacement == "kept")
}

type persistedWordRow struct {
	ID                                      uint
	Original, Replacement, MatchMode        string
	CreatedType, CreatedValue, UpdatedValue string
}

func snapshotPersistedWords(t *testing.T, db *database.DB) ([]persistedWordRow, int64) {
	t.Helper()
	var rows []persistedWordRow
	require.NoError(t, db.Raw(`SELECT id, original, replacement, match_mode, typeof(created_at) AS created_type, quote(created_at) AS created_value, quote(updated_at) AS updated_value FROM word_replacements WHERE original LIKE 'catalog-fixture-%' ORDER BY id`).Scan(&rows).Error)
	var count int64
	require.NoError(t, db.Table("word_replacements").Count(&count).Error)
	return rows, count
}

func TestWordCLIContainsDamagedPersistedCatalog(t *testing.T) {
	for _, tc := range []struct {
		name, op, storageType, storageValue string
		damaged                             any
		jsonFailure                         bool
	}{
		{"list_unreadable_timestamp", "list", "blob", "X'FF'", []byte{0xff}, false},
		{"export_unreadable_timestamp", "export", "blob", "X'FF'", []byte{0xff}, false},
		{"export_non_json_timestamp", "export", "integer", "253402300800", int64(253402300800), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			for _, k := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "JAVINIZER_HOME"} {
				t.Setenv(k, filepath.Join(dir, k))
			}
			for _, k := range []string{"LOG_LEVEL", "UMASK", "JAVINIZER_TEMP_DIR", "JAVINIZER_DB", "JAVINIZER_LOG_DIR", "JAVINIZER_R18DEV_DUMP_PATH", "JAVINIZER_E2E_SCRAPERS"} {
				t.Setenv(k, "")
			}
			cfg := config.DefaultConfig(nil, nil)
			cfg.Database.DSN, cfg.System.TempDir, cfg.System.VersionCheckEnabled, cfg.Logging.Output = filepath.Join(dir, "catalog.sqlite"), filepath.Join(dir, "temp"), false, "stdout"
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
			require.NoError(t, repo.Create(t.Context(), &healthy))
			require.NoError(t, repo.Create(t.Context(), &damaged))
			require.EqualValues(t, 1, deps.DB.Exec("UPDATE word_replacements SET created_at = ? WHERE id = ?", tc.damaged, damaged.ID).RowsAffected)
			before, countBefore := snapshotPersistedWords(t, deps.DB)
			require.True(t, len(before) == 2 && before[1].ID == damaged.ID && before[1].CreatedType == tc.storageType && before[1].CreatedValue == tc.storageValue)
			if tc.jsonFailure {
				readable, err := repo.FindByID(t.Context(), damaged.ID)
				require.True(t, err == nil && readable.CreatedAt.Year() == 10000)
			}
			exportPath, sentinel := filepath.Join(dir, "backup.json"), []byte("existing backup must survive a failed export\n")
			require.NoError(t, os.WriteFile(exportPath, sentinel, 0o600))
			attempts := [][]string{{tc.op}}
			if tc.op == "export" {
				attempts = [][]string{{"export", exportPath}, {"export"}}
			}
			for _, args := range attempts {
				console, output, err := executePersistedWordCLI(t, configPath, args...)
				if tc.jsonFailure {
					var me *json.MarshalerError
					require.ErrorContains(t, err, "failed to marshal JSON:")
					require.ErrorAs(t, err, &me)
					require.True(t, me.Type == reflect.TypeOf(&time.Time{}) && strings.Contains(me.Err.Error(), "year outside of range"))
				} else {
					for _, w := range []string{"failed to list word replacements:", "Scan error", "created_at"} {
						require.ErrorContains(t, err, w)
					}
				}
				require.True(t, !strings.Contains(err.Error(), "failed to initialize dependencies") && output == "")
				for _, s := range []string{`"original":`, `"replacement":`, healthy.Original, damaged.Original, "Exported ", "=== Word Replacements ===", "Total:", "No word replacements configured"} {
					require.NotContains(t, console, s)
				}
				got, err := os.ReadFile(exportPath)
				require.True(t, err == nil && bytes.Equal(sentinel, got))
				after, countAfter := snapshotPersistedWords(t, deps.DB)
				require.True(t, reflect.DeepEqual(before, after) && countBefore == countAfter)
				got, err = os.ReadFile(configPath)
				require.True(t, err == nil && bytes.Equal(configBefore, got))
			}
			require.EqualValues(t, 1, deps.DB.Exec("UPDATE word_replacements SET created_at = ? WHERE id = ?", ts, damaged.ID).RowsAffected)
			console, output, err := executePersistedWordCLI(t, configPath, "list")
			require.True(t, err == nil && output == "")
			for _, s := range []string{"=== Word Replacements ===", healthy.Original, healthy.Replacement, damaged.Original, damaged.Replacement} {
				require.Contains(t, console, s)
			}
			console, output, err = executePersistedWordCLI(t, configPath, "export", exportPath)
			require.True(t, err == nil && output == "" && strings.Contains(console, "Exported "))
			data, err := os.ReadFile(exportPath)
			require.NoError(t, err)
			var exported, custom []models.WordReplacement
			require.NoError(t, json.Unmarshal(data, &exported))
			require.Len(t, exported, int(countBefore))
			for _, m := range exported {
				if strings.HasPrefix(m.Original, "catalog-fixture-") {
					custom = append(custom, m)
				}
			}
			require.ElementsMatch(t, []models.WordReplacement{healthy, damaged}, custom)
			got, err := os.ReadFile(configPath)
			require.True(t, err == nil && bytes.Equal(configBefore, got))
		})
	}
}
