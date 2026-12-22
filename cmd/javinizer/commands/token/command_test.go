package token_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/token"
	tokenservice "github.com/javinizer/javinizer-go/internal/api/token"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupTokenTestDB(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "data", "test.db")
	require.NoError(t, os.MkdirAll(filepath.Dir(dbPath), 0o755))
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = dbPath
	cfgPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, config.Save(cfg, cfgPath))
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: dbPath, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	require.NoError(t, db.Close())
	return cfgPath
}

func runTokenCmd(t *testing.T, configPath string, args ...string) (string, error) {
	t.Helper()
	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().String("config", configPath, "config file")
	root.AddCommand(token.NewCommand())
	root.SetArgs(append([]string{"token"}, args...))
	var err error
	out, _ := testutil.CaptureOutput(t, func() { err = root.Execute() })
	return out, err
}

func TestTokenCommands_BasicFlows(t *testing.T) {
	t.Run("revoke by prefix", func(t *testing.T) {
		cfgPath := setupTokenTestDB(t)
		out, err := runTokenCmd(t, cfgPath, "create", "--name", "prefix-test", "--json")
		require.NoError(t, err)
		var cr map[string]any
		require.NoError(t, json.Unmarshal([]byte(out), &cr))
		out, err = runTokenCmd(t, cfgPath, "revoke", "jv_"+cr["token_prefix"].(string))
		require.NoError(t, err)
		assert.Contains(t, out, "Token revoked successfully!")
	})

	t.Run("revoke errors", func(t *testing.T) {
		cfgPath := setupTokenTestDB(t)
		_, err := runTokenCmd(t, cfgPath, "revoke", "jv_abc")
		assert.ErrorContains(t, err, "prefix too short")
		_, err = runTokenCmd(t, cfgPath, "revoke", "nonexistent-id")
		assert.Error(t, err)
	})

	t.Run("revoke json output", func(t *testing.T) {
		cfgPath := setupTokenTestDB(t)
		out, err := runTokenCmd(t, cfgPath, "create", "--name", "revoke-json", "--json")
		require.NoError(t, err)
		var cr map[string]any
		require.NoError(t, json.Unmarshal([]byte(out), &cr))
		out, err = runTokenCmd(t, cfgPath, "revoke", cr["id"].(string), "--json")
		require.NoError(t, err)
		var rr map[string]any
		require.NoError(t, json.Unmarshal([]byte(out), &rr))
		assert.True(t, rr["revoked"] == true && rr["id"] != "")
	})

	t.Run("list empty and long name truncated", func(t *testing.T) {
		cfgPath := setupTokenTestDB(t)
		out, err := runTokenCmd(t, cfgPath, "list")
		require.NoError(t, err)
		assert.Contains(t, out, "No active tokens found.")
		_, err = runTokenCmd(t, cfgPath, "create", "--name", "this-is-a-very-long-token-name-that-exceeds-thirty-characters")
		require.NoError(t, err)
		out, err = runTokenCmd(t, cfgPath, "list")
		require.NoError(t, err)
		assert.Contains(t, out, "this-is-a-very-long-token-n...")
	})
}

func executePersistedCatalogCLI(t *testing.T, configPath string, args ...string) (string, string, error) {
	t.Helper()
	root := &cobra.Command{Use: "test", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", "", "config file")
	root.AddCommand(token.NewCommand())
	var output, diagnostics bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&diagnostics)
	root.SetArgs(append([]string{"--config", configPath, "token"}, args...))
	capturePath := filepath.Join(t.TempDir(), "console.txt")
	capture, err := os.Create(capturePath)
	require.NoError(t, err)
	var cmdErr, closeErr error
	func() {
		oldOut, oldErr := os.Stdout, os.Stderr
		os.Stdout, os.Stderr = capture, capture
		defer func() { os.Stdout, os.Stderr = oldOut, oldErr; closeErr = capture.Close() }()
		defer logging.SetOutput(capture)()
		cmdErr = root.Execute()
	}()
	require.NoError(t, closeErr)
	console, err := os.ReadFile(capturePath)
	require.NoError(t, err)
	return string(console) + diagnostics.String(), output.String(), cmdErr
}

type persistedTokenRow struct {
	ID, Name, TokenHash, TokenPrefix                       string
	CreatedType, CreatedValue, LastUsedValue, RevokedValue string
}

func snapshotPersistedTokens(t *testing.T, db *database.DB) []persistedTokenRow {
	t.Helper()
	var rows []persistedTokenRow
	require.NoError(t, db.Raw(`SELECT id, name, token_hash, token_prefix, typeof(created_at) AS created_type, quote(created_at) AS created_value, quote(last_used_at) AS last_used_value, quote(revoked_at) AS revoked_value FROM api_tokens ORDER BY id`).Scan(&rows).Error)
	return rows
}

func TestTokenCLIContainsDamagedPersistedCatalog(t *testing.T) {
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

	repo := database.NewApiTokenRepository(deps.DB)
	svc := tokenservice.NewTokenService(repo)
	var fixtures []*models.ApiToken
	var plaintexts []string
	for _, name := range []string{"catalog-healthy", "catalog-damaged", "catalog-revoked"} {
		rec, pt, err := svc.Create(t.Context(), name)
		require.NoError(t, err)
		fixtures, plaintexts = append(fixtures, rec), append(plaintexts, pt)
	}
	healthy, damaged, revoked := fixtures[0], fixtures[1], fixtures[2]
	require.NoError(t, repo.UpdateLastUsed(t.Context(), healthy.ID))
	require.NoError(t, svc.Revoke(t.Context(), revoked.ID))
	healthy, err = repo.FindByID(t.Context(), healthy.ID)
	require.NoError(t, err)
	revoked, err = repo.FindByID(t.Context(), revoked.ID)
	require.NoError(t, err)
	require.True(t, healthy.LastUsedAt != nil && revoked.RevokedAt != nil && healthy.RevokedAt == nil && damaged.RevokedAt == nil)
	pristine := snapshotPersistedTokens(t, deps.DB)
	require.Len(t, pristine, 3)

	res := deps.DB.Exec("UPDATE api_tokens SET created_at = ? WHERE id = ?", []byte{0xff}, damaged.ID)
	require.True(t, res.Error == nil && res.RowsAffected == 1)
	before := snapshotPersistedTokens(t, deps.DB)
	for _, args := range [][]string{{"list"}, {"list", "--json"}} {
		console, output, err := executePersistedCatalogCLI(t, configPath, args...)
		require.ErrorContains(t, err, "failed to list tokens:")
		require.ErrorContains(t, err, "Scan error")
		require.ErrorContains(t, err, "created_at")
		require.NotContains(t, err.Error(), "failed to initialize dependencies")
		require.Empty(t, output)
		for _, m := range []string{"No active tokens found", "PREFIX", `"token_prefix":`, `"token_hash":`, `"token":`} {
			require.NotContains(t, console, m)
		}
		for i, rec := range fixtures {
			for _, s := range []string{rec.TokenHash, plaintexts[i]} {
				require.False(t, strings.Contains(console+output+err.Error(), s))
			}
			for _, f := range []string{rec.Name, rec.ID, rec.TokenPrefix} {
				require.NotContains(t, console, f)
			}
		}
		require.Equal(t, before, snapshotPersistedTokens(t, deps.DB))
		got, err := os.ReadFile(configPath)
		require.NoError(t, err)
		require.Equal(t, configBefore, got)
	}

	res = deps.DB.Exec("UPDATE api_tokens SET created_at = ? WHERE id = ?", damaged.CreatedAt, damaged.ID)
	require.True(t, res.Error == nil && res.RowsAffected == 1)
	for _, args := range [][]string{{"list"}, {"list", "--json"}} {
		console, output, err := executePersistedCatalogCLI(t, configPath, args...)
		require.NoError(t, err)
		for _, f := range []string{revoked.ID, revoked.TokenPrefix, revoked.Name} {
			require.NotContains(t, output, f)
		}
		for i, rec := range fixtures {
			for _, s := range []string{rec.TokenHash, plaintexts[i]} {
				require.False(t, strings.Contains(console+output, s))
			}
		}
		if len(args) == 2 {
			var entries []map[string]json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(output), &entries))
			require.Len(t, entries, 2)
			for _, e := range entries {
				require.Len(t, e, 5)
				for _, k := range []string{"id", "name", "token_prefix", "created_at", "last_used_at"} {
					require.Contains(t, e, k)
				}
			}
			var listed []struct {
				ID          string     `json:"id"`
				Name        string     `json:"name"`
				TokenPrefix string     `json:"token_prefix"`
				CreatedAt   time.Time  `json:"created_at"`
				LastUsedAt  *time.Time `json:"last_used_at"`
			}
			require.NoError(t, json.Unmarshal([]byte(output), &listed))
			got := map[string]models.ApiToken{}
			for _, e := range listed {
				got[e.ID] = models.ApiToken{ID: e.ID, Name: e.Name, TokenPrefix: e.TokenPrefix, CreatedAt: e.CreatedAt, LastUsedAt: e.LastUsedAt}
			}
			for _, exp := range []*models.ApiToken{healthy, damaged} {
				pub := *exp
				pub.TokenHash = ""
				require.Equal(t, pub, got[exp.ID])
			}
		} else {
			assert.Contains(t, output, "PREFIX")
			assert.Contains(t, output, healthy.Name)
			assert.Contains(t, output, damaged.Name)
		}
		require.Equal(t, pristine, snapshotPersistedTokens(t, deps.DB))
		got, err := os.ReadFile(configPath)
		require.NoError(t, err)
		require.Equal(t, configBefore, got)
	}
}
