package token

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tokenservice "github.com/javinizer/javinizer-go/internal/api/token"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/mattn/go-sqlite3"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupTokenDB(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "data", "test.db")
	require.NoError(t, os.MkdirAll(filepath.Dir(dbPath), 0o755))
	cfgPath, cfg := testutil.CreateTestConfig(t, func(c *config.Config) { c.Database.DSN = dbPath })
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
	root.AddCommand(NewCommand())
	root.SetArgs(append([]string{"token"}, args...))
	var err error
	out, _ := testutil.CaptureOutput(t, func() { err = root.Execute() })
	return out, err
}

func executePersistedTokenCLI(t *testing.T, configPath string, args ...string) (string, string, error) {
	t.Helper()
	root := &cobra.Command{Use: "test", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", "", "config file")
	root.AddCommand(NewCommand())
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

type failAfterNWriter struct {
	remain int
	err    error
}

func (w *failAfterNWriter) Write(p []byte) (int, error) {
	if w.remain <= 0 {
		if w.err != nil {
			return 0, w.err
		}
		return 0, fmt.Errorf("write error after %d writes", w.remain)
	}
	w.remain--
	return len(p), nil
}

type unmarshallable struct{ Ch chan int }

func TestTokenCommands_BasicFlows(t *testing.T) {
	createJSON := func(t *testing.T, cfgPath, name string) map[string]any {
		t.Helper()
		out, err := runTokenCmd(t, cfgPath, "create", "--name", name, "--json")
		require.NoError(t, err)
		var cr map[string]any
		require.NoError(t, json.Unmarshal([]byte(out), &cr))
		return cr
	}
	t.Run("revoke by prefix", func(t *testing.T) {
		cfgPath := setupTokenDB(t)
		cr := createJSON(t, cfgPath, "prefix-test")
		out, err := runTokenCmd(t, cfgPath, "revoke", "jv_"+cr["token_prefix"].(string))
		require.NoError(t, err)
		assert.Contains(t, out, "Token revoked successfully!")
	})
	t.Run("revoke errors", func(t *testing.T) {
		cfgPath := setupTokenDB(t)
		_, err := runTokenCmd(t, cfgPath, "revoke", "jv_abc")
		assert.ErrorContains(t, err, "prefix too short")
		_, err = runTokenCmd(t, cfgPath, "revoke", "nonexistent-id")
		assert.Error(t, err)
	})
	t.Run("revoke json output", func(t *testing.T) {
		cfgPath := setupTokenDB(t)
		cr := createJSON(t, cfgPath, "revoke-json")
		out, err := runTokenCmd(t, cfgPath, "revoke", cr["id"].(string), "--json")
		require.NoError(t, err)
		var rr map[string]any
		require.NoError(t, json.Unmarshal([]byte(out), &rr))
		assert.True(t, rr["revoked"] == true && rr["id"] != "")
	})
	t.Run("list empty and long name truncated", func(t *testing.T) {
		cfgPath := setupTokenDB(t)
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

func TestTokenInternalErrorsAndWriteFailures(t *testing.T) {
	configPath := setupTokenDB(t)
	for _, id := range []string{"jv_zzzzzzzz", "jv_abc"} {
		res, err := RunRevoke(&cobra.Command{}, []string{id}, configPath)
		assert.Nil(t, res)
		assert.Error(t, err)
	}
	list, err := RunList(&cobra.Command{}, nil, configPath)
	require.True(t, err == nil && len(list) == 0)
	assert.Error(t, runCreate(newCreateCommand(), testutil.UnreachableConfigPath(t)))
	cmd := &cobra.Command{}
	cmd.SetOut(new(bytes.Buffer))
	assert.ErrorContains(t, printJSON(cmd, unmarshallable{}), "failed to marshal JSON")

	for remain := 0; remain <= 7; remain++ {
		t.Run(fmt.Sprintf("create_fail_after_%d", remain), func(t *testing.T) {
			c := newCreateCommand()
			if remain > 0 {
				require.NoError(t, c.Flags().Set("name", fmt.Sprintf("write-err-%d", remain)))
			}
			c.SetOut(&failAfterNWriter{remain: remain})
			assert.Error(t, runCreate(c, configPath))
		})
	}
	for remain := 0; remain <= 3; remain++ {
		t.Run(fmt.Sprintf("revoke_fail_after_%d", remain), func(t *testing.T) {
			cc := newCreateCommand()
			require.NoError(t, cc.Flags().Set("name", fmt.Sprintf("revoke-err-%d", remain)))
			created, err := RunCreate(cc, nil, configPath)
			require.NoError(t, err)
			rc := newRevokeCommand()
			rc.SetOut(&failAfterNWriter{remain: remain})
			assert.Error(t, runRevoke(rc, configPath, created.ID))
		})
	}
}

func TestTokenCreationPolicyAndFinalOutputFailure(t *testing.T) {
	t.Run("policy_preserves_existing", func(t *testing.T) {
		path := setupTokenDB(t)
		cfg, err := config.Load(path)
		require.NoError(t, err)
		t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
		db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: "silent"})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, db.Close()) })
		repo, ctx := database.NewApiTokenRepository(db), context.Background()
		require.NoError(t, repo.Create(ctx, &models.ApiToken{ID: "kept", Name: "existing fixture", TokenHash: strings.Repeat("1", 64), TokenPrefix: "11111111"}))
		before, err := repo.FindByID(ctx, "kept")
		require.NoError(t, err)
		require.NoError(t, db.Exec(`CREATE TRIGGER reject_named_token BEFORE INSERT ON api_tokens WHEN NEW.name = 'rejected fixture' BEGIN SELECT RAISE(ABORT, 'token creation policy'); END`).Error)
		cmd := newCreateCommand()
		require.NoError(t, cmd.Flags().Set("name", "rejected fixture"))
		result, err := RunCreate(cmd, nil, path)
		require.Nil(t, result)
		require.Error(t, err)
		require.Regexp(t, `^failed to create token: create api token [0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}: token creation policy$`, err.Error())
		var sqliteErr sqlite3.Error
		require.ErrorAs(t, err, &sqliteErr)
		require.Equal(t, sqlite3.ErrConstraintTrigger, sqliteErr.ExtendedCode)
		active, err := repo.ListActive(ctx)
		require.True(t, err == nil && len(active) == 1 && active[0] == *before)
	})
	t.Run("final_output_failure_does_not_undo", func(t *testing.T) {
		path := setupTokenDB(t)
		cfg, err := config.Load(path)
		require.NoError(t, err)
		t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
		sentinel := errors.New("final token output rejected")
		cmd := newCreateCommand()
		require.NoError(t, cmd.Flags().Set("name", "output-fixture"))
		w := &failAfterNWriter{remain: 8, err: sentinel}
		cmd.SetOut(w)
		require.True(t, errors.Is(runCreate(cmd, path), sentinel) && w.remain == 0)
		db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: "error"})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, db.Close()) })
		repo := database.NewApiTokenRepository(db)
		active, err := repo.ListActive(context.Background())
		require.True(t, err == nil && len(active) == 1 && active[0].Name == "output-fixture")
		revoke, w := &cobra.Command{}, &failAfterNWriter{remain: 4, err: sentinel}
		revoke.SetOut(w)
		require.True(t, errors.Is(runRevoke(revoke, path, active[0].ID), sentinel) && w.remain == 0)
		persisted, err := repo.FindByID(context.Background(), active[0].ID)
		require.True(t, err == nil && persisted.RevokedAt != nil)
		remaining, err := repo.ListActive(context.Background())
		require.True(t, err == nil && len(remaining) == 0)
	})
}

func TestTokenStorageBootstrapFailure(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-directory")
	require.NoError(t, os.WriteFile(blocker, []byte("preserved"), 0o600))
	path, cfg := testutil.CreateTestConfig(t, func(c *config.Config) { c.Database.DSN = filepath.Join(blocker, "database.sqlite") })
	t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
	for _, tc := range []struct {
		name string
		run  func(*testing.T) error
	}{
		{"create", func(t *testing.T) error {
			r, err := RunCreate(newCreateCommand(), nil, path)
			require.Nil(t, r)
			return err
		}},
		{"revoke", func(t *testing.T) error {
			r, err := RunRevoke(&cobra.Command{}, []string{"missing"}, path)
			require.Nil(t, r)
			return err
		}},
		{"list", func(t *testing.T) error {
			r, err := RunList(&cobra.Command{}, nil, path)
			require.Nil(t, r)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run(t)
			require.ErrorContains(t, err, "failed to initialize dependencies: failed to create database directory:")
			var pathErr *os.PathError
			require.ErrorAs(t, err, &pathErr)
			require.Equal(t, blocker, pathErr.Path)
			got, err := os.ReadFile(blocker)
			require.True(t, err == nil && string(got) == "preserved")
		})
	}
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

	repo, svc := database.NewApiTokenRepository(deps.DB), tokenservice.NewTokenService(database.NewApiTokenRepository(deps.DB))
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
	require.True(t, err == nil && healthy.LastUsedAt != nil && revoked.RevokedAt != nil && healthy.RevokedAt == nil && damaged.RevokedAt == nil)
	pristine := snapshotPersistedTokens(t, deps.DB)
	require.Len(t, pristine, 3)

	require.EqualValues(t, 1, deps.DB.Exec("UPDATE api_tokens SET created_at = ? WHERE id = ?", []byte{0xff}, damaged.ID).RowsAffected)
	before := snapshotPersistedTokens(t, deps.DB)
	for _, args := range [][]string{{"list"}, {"list", "--json"}} {
		console, output, err := executePersistedTokenCLI(t, configPath, args...)
		for _, want := range []string{"failed to list tokens:", "Scan error", "created_at"} {
			require.ErrorContains(t, err, want)
		}
		require.NotContains(t, err.Error(), "failed to initialize dependencies")
		require.Empty(t, output)
		for _, m := range []string{"No active tokens found", "PREFIX", `"token_prefix":`, `"token_hash":`, `"token":`} {
			require.NotContains(t, console, m)
		}
		for i, rec := range fixtures {
			for _, s := range []string{rec.TokenHash, plaintexts[i]} {
				require.NotContains(t, console+output+err.Error(), s)
			}
			for _, f := range []string{rec.Name, rec.ID, rec.TokenPrefix} {
				require.NotContains(t, console, f)
			}
		}
		require.Equal(t, before, snapshotPersistedTokens(t, deps.DB))
		got, err := os.ReadFile(configPath)
		require.True(t, err == nil && bytes.Equal(configBefore, got))
	}

	require.EqualValues(t, 1, deps.DB.Exec("UPDATE api_tokens SET created_at = ? WHERE id = ?", damaged.CreatedAt, damaged.ID).RowsAffected)
	for _, args := range [][]string{{"list"}, {"list", "--json"}} {
		console, output, err := executePersistedTokenCLI(t, configPath, args...)
		require.NoError(t, err)
		for _, f := range []string{revoked.ID, revoked.TokenPrefix, revoked.Name} {
			require.NotContains(t, output, f)
		}
		for i, rec := range fixtures {
			for _, s := range []string{rec.TokenHash, plaintexts[i]} {
				require.NotContains(t, console+output, s)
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
			var listed []tokenListEntry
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
			for _, s := range []string{"PREFIX", healthy.Name, damaged.Name} {
				assert.Contains(t, output, s)
			}
		}
		require.Equal(t, pristine, snapshotPersistedTokens(t, deps.DB))
		got, err := os.ReadFile(configPath)
		require.True(t, err == nil && bytes.Equal(configBefore, got))
	}
}

func TestWriteTokenListTable(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, time.January, 2, 3, 4, 0, 0, time.UTC)
	used := created.Add(time.Hour)
	var output bytes.Buffer
	require.NoError(t, writeTokenListTable(&output, []tokenListEntry{
		{ID: "aaaaaaaa-extra", Name: strings.Repeat("x", 31), TokenPrefix: "alpha", CreatedAt: created, LastUsedAt: &used},
		{ID: "bbb", TokenPrefix: "beta", CreatedAt: created},
	}))
	require.Equal(t,
		"ID        PREFIX    NAME                            CREATED           LAST USED\n"+
			"aaaaaaaa  jv_alpha  xxxxxxxxxxxxxxxxxxxxxxxxxxx...  2026-01-02 03:04  2026-01-02 04:04\n"+
			"bbb       jv_beta   (unnamed)                       2026-01-02 03:04  never\n",
		output.String())
	for _, tc := range []struct{ label, name string }{{"final flush", "plain"}, {"row write", "first\n\nsecond"}} {
		t.Run(tc.label, func(t *testing.T) {
			out, err := os.Create(filepath.Join(t.TempDir(), "redirected-output"))
			require.NoError(t, err)
			require.NoError(t, out.Close())
			require.ErrorIs(t, writeTokenListTable(out, []tokenListEntry{{ID: "display-id", Name: tc.name}}), os.ErrClosed)
		})
	}
}
