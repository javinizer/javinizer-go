package genre_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/genre"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func executePersistedCatalogCLI(t *testing.T, configPath string, args ...string) (string, string, error) {
	t.Helper()
	root := &cobra.Command{Use: "test", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", "", "config file")
	root.AddCommand(genre.NewCommand())
	var output, diagnostics bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&diagnostics)
	root.SetArgs(append([]string{"--config", configPath, "genre"}, args...))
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
	Original, Replacement                   string
	CreatedType, CreatedValue, UpdatedValue string
}

func snapshotPersistedCatalog(t *testing.T, db *database.DB) ([]persistedCatalogRow, int64) {
	t.Helper()
	var rows []persistedCatalogRow
	require.NoError(t, db.Raw(`SELECT id, original, replacement, typeof(created_at) AS created_type, quote(created_at) AS created_value, quote(updated_at) AS updated_value FROM genre_replacements WHERE original LIKE 'catalog-fixture-%' ORDER BY id`).Scan(&rows).Error)
	var count int64
	require.NoError(t, db.Table("genre_replacements").Count(&count).Error)
	return rows, count
}

func TestGenreCLIContainsDamagedPersistedCatalog(t *testing.T) {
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
			repo := database.NewGenreReplacementRepository(deps.DB)
			ts := time.Date(2024, time.May, 6, 7, 8, 9, 0, time.UTC)
			healthy := models.GenreReplacement{Original: "catalog-fixture-healthy", Replacement: "healthy mapping", CreatedAt: ts, UpdatedAt: ts}
			damaged := models.GenreReplacement{Original: "catalog-fixture-damaged", Replacement: "preserved mapping", CreatedAt: ts, UpdatedAt: ts}
			require.NoError(t, repo.Create(t.Context(), &healthy))
			require.NoError(t, repo.Create(t.Context(), &damaged))

			res := deps.DB.Exec("UPDATE genre_replacements SET created_at = ? WHERE id = ?", tc.damaged, damaged.ID)
			require.True(t, res.Error == nil && res.RowsAffected == 1)
			before, countBefore := snapshotPersistedCatalog(t, deps.DB)
			require.True(t, len(before) == 2 && before[1].ID == damaged.ID && before[1].CreatedType == tc.storageType && before[1].CreatedValue == tc.storageValue)
			if tc.jsonFailure {
				readable, err := repo.FindByID(t.Context(), damaged.ID)
				require.NoError(t, err)
				require.Equal(t, 10000, readable.CreatedAt.Year())
			}

			exportPath, sentinel := filepath.Join(dir, "backup.json"), []byte("existing backup must survive a failed export\n")
			require.NoError(t, os.WriteFile(exportPath, sentinel, 0o600))
			attempts := [][]string{{tc.op}}
			if tc.op == "export" {
				attempts = [][]string{{"export", exportPath}, {"export"}}
			}
			for _, args := range attempts {
				console, output, err := executePersistedCatalogCLI(t, configPath, args...)
				if tc.jsonFailure {
					require.ErrorContains(t, err, "failed to marshal JSON:")
					var me *json.MarshalerError
					require.ErrorAs(t, err, &me)
					require.True(t, me.Type == reflect.TypeOf(&time.Time{}) && strings.Contains(me.Err.Error(), "year outside of range"))
				} else {
					require.ErrorContains(t, err, "failed to list genre replacements:")
					require.ErrorContains(t, err, "Scan error")
					require.ErrorContains(t, err, "created_at")
				}
				require.NotContains(t, err.Error(), "failed to initialize dependencies")
				require.Empty(t, output)
				for _, s := range []string{`"original":`, `"replacement":`, healthy.Original, damaged.Original, "Exported ", "=== Genre Replacements ===", "Total:", "No genre replacements configured"} {
					require.NotContains(t, console, s)
				}
				got, err := os.ReadFile(exportPath)
				require.NoError(t, err)
				require.Equal(t, sentinel, got)
				after, countAfter := snapshotPersistedCatalog(t, deps.DB)
				require.True(t, reflect.DeepEqual(before, after) && countBefore == countAfter)
				got, err = os.ReadFile(configPath)
				require.NoError(t, err)
				require.Equal(t, configBefore, got)
			}

			res = deps.DB.Exec("UPDATE genre_replacements SET created_at = ? WHERE id = ?", ts, damaged.ID)
			require.True(t, res.Error == nil && res.RowsAffected == 1)
			console, output, err := executePersistedCatalogCLI(t, configPath, "list")
			require.True(t, err == nil && output == "")
			for _, s := range []string{"=== Genre Replacements ===", healthy.Original, healthy.Replacement, damaged.Original, damaged.Replacement} {
				require.Contains(t, console, s)
			}
			console, output, err = executePersistedCatalogCLI(t, configPath, "export", exportPath)
			require.True(t, err == nil && output == "" && strings.Contains(console, "Exported "))
			data, err := os.ReadFile(exportPath)
			require.NoError(t, err)
			var exported, custom []models.GenreReplacement
			require.NoError(t, json.Unmarshal(data, &exported))
			require.Len(t, exported, int(countBefore))
			for _, m := range exported {
				if strings.HasPrefix(m.Original, "catalog-fixture-") {
					custom = append(custom, m)
				}
			}
			require.ElementsMatch(t, []models.GenreReplacement{healthy, damaged}, custom)
			got, err := os.ReadFile(configPath)
			require.NoError(t, err)
			require.Equal(t, configBefore, got)
		})
	}
}
