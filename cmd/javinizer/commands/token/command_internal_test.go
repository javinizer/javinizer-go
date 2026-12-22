package token

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/mattn/go-sqlite3"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMiss2_RunRevoke_PrefixNotFound(t *testing.T) {
	configPath := setupMissTestDB(t)
	result, err := RunRevoke(&cobra.Command{}, []string{"jv_zzzzzzzz"}, configPath)
	assert.Error(t, err)
	assert.Nil(t, result)
}

func TestMiss2_RunCreate_InvalidConfig(t *testing.T) {
	cmd := newCreateCommand()
	configPath := testutil.UnreachableConfigPath(t)
	err := runCreate(cmd, configPath)
	assert.Error(t, err)
}

// setupMissTestDB creates a config + migrated DB for miss-coverage tests.
func setupMissTestDB(t *testing.T) string {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "data", "test.db")
	require.NoError(t, os.MkdirAll(filepath.Dir(dbPath), 0755))

	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = dbPath
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, config.Save(cfg, configPath))

	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	require.NoError(t, db.Close())
	return configPath
}

// --- RunCreate error paths (lines 84-100) ---

// --- runCreate text output branches (lines 113, 128-154) ---

// --- RunRevoke error paths (lines 163-175) ---

// --- runRevoke text output (lines 228-242) ---

// --- RunList error paths (lines 249-270) ---

// --- runList empty list + tabwriter path (lines 288-329) ---

func TestPrintJSON_MarshalError(t *testing.T) {
	cmd := &cobra.Command{}
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)

	// Create a value that cannot be marshaled to JSON
	err := printJSON(cmd, unmarshallable{})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to marshal JSON")
}

// unmarshallable is a type that cannot be marshaled to JSON
type unmarshallable struct {
	Ch chan int
}

// --- RunRevoke by ID with FindByID fallback (line 237-242) ---

// --- RunRevoke with prefix resolution (line 168-175) ---

// --- JSON output via cobra command execution (lines 128-130 runCreate JSON) ---

// --- RunRevoke JSON output via cobra (lines 231-236 runRevoke JSON) ---

// --- RunList JSON output via cobra (lines 268-270) ---

// --- RunRevoke with nonexistent UUID (line 173-175) ---

type errorWriter struct{}

func (errorWriter) Write(p []byte) (n int, err error) {
	return 0, errors.New("write error")
}

// --- runCreate with error writer (lines 128-154) ---

func TestRunCreate_TextOutputWriteError(t *testing.T) {
	configPath := setupMissTestDB(t)

	cmd := newCreateCommand()
	cmd.SetOut(errorWriter{})

	err := runCreate(cmd, configPath)
	assert.Error(t, err)
}

// --- runRevoke with error writer (lines 228-242) ---

func TestRunRevoke_TextOutputWriteError(t *testing.T) {
	configPath := setupMissTestDB(t)

	// Create a token first
	createCmd := newCreateCommand()
	createResult, err := RunCreate(createCmd, nil, configPath)
	require.NoError(t, err)

	revokeCmd := newRevokeCommand()
	revokeCmd.SetOut(errorWriter{})

	err = runRevoke(revokeCmd, configPath, createResult.ID)
	assert.Error(t, err)
}

// --- Compile-time check that errors package is used ---

var _ = errors.New("placeholder")

// TestRunRevoke_PrefixTooShort tests error when prefix is too short.
func TestRunRevoke_PrefixTooShort(t *testing.T) {
	configPath := setupMissTestDB(t)
	result, err := RunRevoke(&cobra.Command{}, []string{"jv_abc"}, configPath)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "prefix too short")
}

// TestRunList_Empty tests that list returns empty when no tokens exist.
func TestRunList_Empty(t *testing.T) {
	configPath := setupMissTestDB(t)
	result, err := RunList(&cobra.Command{}, nil, configPath)
	require.NoError(t, err)
	assert.Empty(t, result)
}

func TestTokenCreationPolicyPreservesExistingTokens(t *testing.T) {
	path := setupMissTestDB(t)
	cfg, err := config.Load(path)
	require.NoError(t, err)
	t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	repo := database.NewApiTokenRepository(db)
	ctx := context.Background()
	require.NoError(t, repo.Create(ctx, &models.ApiToken{ID: "kept", Name: "existing fixture", TokenHash: "1111111111111111111111111111111111111111111111111111111111111111", TokenPrefix: "11111111"}))
	before, err := repo.FindByID(ctx, "kept")
	require.NoError(t, err)
	require.NoError(t, db.Exec(`CREATE TRIGGER reject_named_token BEFORE INSERT ON api_tokens WHEN NEW.name = 'rejected fixture' BEGIN SELECT RAISE(ABORT, 'token creation policy'); END`).Error)
	cmd := newCreateCommand()
	require.NoError(t, cmd.Flags().Set("name", "rejected fixture"))
	result, err := RunCreate(cmd, nil, path)
	require.Nil(t, result)
	require.Error(t, err)
	// UUIDs are generated by the real service; assert the complete stable error
	// format and the precise underlying SQLite constraint, not a fixed random ID.
	require.Regexp(t, `^failed to create token: create api token [0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}: token creation policy$`, err.Error())
	var sqliteErr sqlite3.Error
	require.ErrorAs(t, err, &sqliteErr)
	require.Equal(t, sqlite3.ErrConstraintTrigger, sqliteErr.ExtendedCode)
	active, err := repo.ListActive(ctx)
	require.NoError(t, err)
	require.Equal(t, []models.ApiToken{*before}, active)
}

// Suppress unused imports
var _ = context.Background
var _ = os.ReadFile

// --- RunCreate: Prepare config error (line 84-85) ---

// --- RunRevoke: Prepare config error (line 168-169) ---

// --- RunList: Prepare config error (line 254-255) ---

// --- runCreate: fmt.Fprintf error paths in text output (lines 131-154) ---
// These are the `if _, err := fmt.Fprintf(...)` error branches.
// Each one returns immediately, so we need a writer that succeeds N times then fails.

// failAfterNWriter succeeds for the first n writes then fails.
type failAfterNWriter struct {
	buf    bytes.Buffer
	remain int
}

func (w *failAfterNWriter) Write(p []byte) (n int, err error) {
	if w.remain <= 0 {
		return 0, fmt.Errorf("write error after %d writes", w.remain)
	}
	w.remain--
	return w.buf.Write(p)
}

func TestMiss4_RunCreate_TextOutputWriteError2(t *testing.T) {
	configPath := setupMissTestDB(t)

	cmd := &cobra.Command{Use: "test"}
	cmd.PersistentFlags().String("config", configPath, "")
	cmd.Flags().String("name", "miss4-write2", "")
	cmd.Flags().Bool("json", false, "")
	cmd.SetOut(&failAfterNWriter{remain: 1})

	err := runCreate(cmd, configPath)
	assert.Error(t, err)
}

func TestMiss4_RunCreate_TextOutputWriteError3(t *testing.T) {
	configPath := setupMissTestDB(t)

	cmd := &cobra.Command{Use: "test"}
	cmd.PersistentFlags().String("config", configPath, "")
	cmd.Flags().String("name", "miss4-write3", "")
	cmd.Flags().Bool("json", false, "")
	cmd.SetOut(&failAfterNWriter{remain: 2})

	err := runCreate(cmd, configPath)
	assert.Error(t, err)
}

func TestMiss4_RunCreate_TextOutputWriteError4(t *testing.T) {
	configPath := setupMissTestDB(t)

	cmd := &cobra.Command{Use: "test"}
	cmd.PersistentFlags().String("config", configPath, "")
	cmd.Flags().String("name", "miss4-write4", "")
	cmd.Flags().Bool("json", false, "")
	cmd.SetOut(&failAfterNWriter{remain: 3})

	err := runCreate(cmd, configPath)
	assert.Error(t, err)
}

func TestMiss4_RunCreate_TextOutputWriteError5(t *testing.T) {
	configPath := setupMissTestDB(t)

	cmd := &cobra.Command{Use: "test"}
	cmd.PersistentFlags().String("config", configPath, "")
	cmd.Flags().String("name", "miss4-write5", "")
	cmd.Flags().Bool("json", false, "")
	cmd.SetOut(&failAfterNWriter{remain: 4})

	err := runCreate(cmd, configPath)
	assert.Error(t, err)
}

func TestMiss4_RunCreate_TextOutputWriteError6(t *testing.T) {
	configPath := setupMissTestDB(t)

	cmd := &cobra.Command{Use: "test"}
	cmd.PersistentFlags().String("config", configPath, "")
	cmd.Flags().String("name", "miss4-write6", "")
	cmd.Flags().Bool("json", false, "")
	cmd.SetOut(&failAfterNWriter{remain: 5})

	err := runCreate(cmd, configPath)
	assert.Error(t, err)
}

func TestMiss4_RunCreate_TextOutputWriteError7(t *testing.T) {
	configPath := setupMissTestDB(t)

	cmd := &cobra.Command{Use: "test"}
	cmd.PersistentFlags().String("config", configPath, "")
	cmd.Flags().String("name", "miss4-write7", "")
	cmd.Flags().Bool("json", false, "")
	cmd.SetOut(&failAfterNWriter{remain: 6})

	err := runCreate(cmd, configPath)
	assert.Error(t, err)
}

func TestMiss4_RunCreate_TextOutputWriteError8(t *testing.T) {
	configPath := setupMissTestDB(t)

	cmd := &cobra.Command{Use: "test"}
	cmd.PersistentFlags().String("config", configPath, "")
	cmd.Flags().String("name", "miss4-write8", "")
	cmd.Flags().Bool("json", false, "")
	cmd.SetOut(&failAfterNWriter{remain: 7})

	err := runCreate(cmd, configPath)
	assert.Error(t, err)
}

// --- runRevoke: fmt.Fprintf error paths in text output (lines 231-242) ---

func TestMiss4_RunRevoke_TextOutputWriteError2(t *testing.T) {
	configPath := setupMissTestDB(t)

	createCmd := newCreateCommand()
	require.NoError(t, createCmd.Flags().Set("name", "miss4-revoke-err2"))
	createResult, err := RunCreate(createCmd, nil, configPath)
	require.NoError(t, err)

	cmd := &cobra.Command{Use: "test"}
	cmd.Flags().Bool("json", false, "")
	cmd.SetOut(&failAfterNWriter{remain: 1})

	err = runRevoke(cmd, configPath, createResult.ID)
	assert.Error(t, err)
}

func TestMiss4_RunRevoke_TextOutputWriteError3(t *testing.T) {
	configPath := setupMissTestDB(t)

	createCmd := newCreateCommand()
	require.NoError(t, createCmd.Flags().Set("name", "miss4-revoke-err3"))
	createResult, err := RunCreate(createCmd, nil, configPath)
	require.NoError(t, err)

	cmd := &cobra.Command{Use: "test"}
	cmd.Flags().Bool("json", false, "")
	cmd.SetOut(&failAfterNWriter{remain: 2})

	err = runRevoke(cmd, configPath, createResult.ID)
	assert.Error(t, err)
}

func TestMiss4_RunRevoke_TextOutputWriteError4(t *testing.T) {
	configPath := setupMissTestDB(t)

	createCmd := newCreateCommand()
	require.NoError(t, createCmd.Flags().Set("name", "miss4-revoke-err4"))
	createResult, err := RunCreate(createCmd, nil, configPath)
	require.NoError(t, err)

	cmd := &cobra.Command{Use: "test"}
	cmd.Flags().Bool("json", false, "")
	cmd.SetOut(&failAfterNWriter{remain: 3})

	err = runRevoke(cmd, configPath, createResult.ID)
	assert.Error(t, err)
}

// --- runList: tabwriter fmt.Fprintf error (line 327-328) ---

// --- runList: token with LastUsedAt set (line 309-311) ---

// --- runRevoke: JSON output (line 225-226, printJSON for revoke) ---

// --- runList: JSON output with tokens (line 297-300) ---

// Suppress unused imports
var _ = context.Background
var _ = os.ReadFile

func TestTokenStorageBootstrapFailure(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-directory")
	require.NoError(t, os.WriteFile(blocker, []byte("preserved"), 0600))
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = filepath.Join(blocker, "database.sqlite")
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, config.Save(cfg, path))
	t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
	for _, tc := range []struct {
		name string
		run  func(*testing.T) error
	}{
		{"create", func(t *testing.T) error {
			result, err := RunCreate(newCreateCommand(), nil, path)
			require.Nil(t, result)
			return err
		}},
		{"revoke", func(t *testing.T) error {
			result, err := RunRevoke(&cobra.Command{}, []string{"missing"}, path)
			require.Nil(t, result)
			return err
		}},
		{"list", func(t *testing.T) error {
			result, err := RunList(&cobra.Command{}, nil, path)
			require.Nil(t, result)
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
			require.NoError(t, err)
			require.Equal(t, "preserved", string(got))
		})
	}
}

var errFinalTokenWrite = errors.New("final token output rejected")

// Discard successful writes, including ephemeral plaintext token material.
type finalTokenWriteFailure struct{ remaining int }

func (w *finalTokenWriteFailure) Write(p []byte) (int, error) {
	if w.remaining == 0 {
		return 0, errFinalTokenWrite
	}
	w.remaining--
	return len(p), nil
}

func TestTokenFinalOutputFailureDoesNotUndoPersistence(t *testing.T) {
	path := setupMissTestDB(t)
	cfg, err := config.Load(path)
	require.NoError(t, err)
	t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
	cmd := newCreateCommand()
	require.NoError(t, cmd.Flags().Set("name", "output-fixture"))
	writer := &finalTokenWriteFailure{remaining: 8}
	cmd.SetOut(writer)
	require.ErrorIs(t, runCreate(cmd, path), errFinalTokenWrite)
	require.Zero(t, writer.remaining)
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	repo := database.NewApiTokenRepository(db)
	active, err := repo.ListActive(context.Background())
	require.NoError(t, err)
	require.Len(t, active, 1)
	require.Equal(t, "output-fixture", active[0].Name)
	revoke := &cobra.Command{}
	writer = &finalTokenWriteFailure{remaining: 4}
	revoke.SetOut(writer)
	require.ErrorIs(t, runRevoke(revoke, path, active[0].ID), errFinalTokenWrite)
	require.Zero(t, writer.remaining)
	persisted, err := repo.FindByID(context.Background(), active[0].ID)
	require.NoError(t, err)
	require.NotNil(t, persisted.RevokedAt)
	remaining, err := repo.ListActive(context.Background())
	require.NoError(t, err)
	require.Empty(t, remaining)
}

func TestWriteTokenListTableBytes(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, time.January, 2, 3, 4, 0, 0, time.UTC)
	used := created.Add(time.Hour)
	entries := []tokenListEntry{
		{ID: "aaaaaaaa-extra", Name: strings.Repeat("x", 31), TokenPrefix: "alpha", CreatedAt: created, LastUsedAt: &used},
		{ID: "bbb", TokenPrefix: "beta", CreatedAt: created},
	}
	var output bytes.Buffer
	require.NoError(t, writeTokenListTable(&output, entries))
	require.Equal(t,
		"ID        PREFIX    NAME                            CREATED           LAST USED\n"+
			"aaaaaaaa  jv_alpha  xxxxxxxxxxxxxxxxxxxxxxxxxxx...  2026-01-02 03:04  2026-01-02 04:04\n"+
			"bbb       jv_beta   (unnamed)                       2026-01-02 03:04  never\n",
		output.String())
}

func TestWriteTokenListTableClosedOutput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		label string
		name  string
	}{
		{label: "final flush", name: "plain"},
		// A blank line inside the name makes tabwriter flush during the row Write.
		{label: "row write", name: "first\n\nsecond"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			out, err := os.Create(filepath.Join(t.TempDir(), "redirected-output"))
			require.NoError(t, err)
			require.NoError(t, out.Close())
			require.ErrorIs(t, writeTokenListTable(out, []tokenListEntry{{ID: "display-id", Name: tc.name}}), os.ErrClosed)
		})
	}
}
