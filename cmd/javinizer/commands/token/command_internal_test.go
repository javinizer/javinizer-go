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

func setupMissTestDB(t *testing.T) string {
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
	return configPath
}

type unmarshallable struct{ Ch chan int }

type failAfterNWriter struct {
	buf    bytes.Buffer
	remain int
}

func (w *failAfterNWriter) Write(p []byte) (int, error) {
	if w.remain <= 0 {
		return 0, fmt.Errorf("write error after %d writes", w.remain)
	}
	w.remain--
	return w.buf.Write(p)
}

func TestTokenInternalErrorsAndEmptyList(t *testing.T) {
	configPath := setupMissTestDB(t)

	res, err := RunRevoke(&cobra.Command{}, []string{"jv_zzzzzzzz"}, configPath)
	assert.Error(t, err)
	assert.Nil(t, res)

	res, err = RunRevoke(&cobra.Command{}, []string{"jv_abc"}, configPath)
	assert.ErrorContains(t, err, "prefix too short")
	assert.Nil(t, res)

	list, err := RunList(&cobra.Command{}, nil, configPath)
	require.NoError(t, err)
	assert.Empty(t, list)

	assert.Error(t, runCreate(newCreateCommand(), testutil.UnreachableConfigPath(t)))

	cmd := &cobra.Command{}
	cmd.SetOut(new(bytes.Buffer))
	assert.ErrorContains(t, printJSON(cmd, unmarshallable{}), "failed to marshal JSON")
}

func TestTokenTextOutputWriteErrors(t *testing.T) {
	configPath := setupMissTestDB(t)
	for remain := 0; remain <= 7; remain++ {
		t.Run(fmt.Sprintf("create_fail_after_%d", remain), func(t *testing.T) {
			cmd := newCreateCommand()
			if remain > 0 {
				require.NoError(t, cmd.Flags().Set("name", fmt.Sprintf("write-err-%d", remain)))
			}
			cmd.SetOut(&failAfterNWriter{remain: remain})
			assert.Error(t, runCreate(cmd, configPath))
		})
	}
	for remain := 0; remain <= 3; remain++ {
		t.Run(fmt.Sprintf("revoke_fail_after_%d", remain), func(t *testing.T) {
			createCmd := newCreateCommand()
			require.NoError(t, createCmd.Flags().Set("name", fmt.Sprintf("revoke-err-%d", remain)))
			created, err := RunCreate(createCmd, nil, configPath)
			require.NoError(t, err)
			cmd := newRevokeCommand()
			cmd.SetOut(&failAfterNWriter{remain: remain})
			assert.Error(t, runRevoke(cmd, configPath, created.ID))
		})
	}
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
	require.NoError(t, err)
	require.Equal(t, []models.ApiToken{*before}, active)
}

func TestTokenStorageBootstrapFailure(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-directory")
	require.NoError(t, os.WriteFile(blocker, []byte("preserved"), 0o600))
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
			require.NoError(t, err)
			require.Equal(t, "preserved", string(got))
		})
	}
}

var errFinalTokenWrite = errors.New("final token output rejected")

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
}

func TestWriteTokenListTableClosedOutput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ label, name string }{{"final flush", "plain"}, {"row write", "first\n\nsecond"}} {
		t.Run(tc.label, func(t *testing.T) {
			out, err := os.Create(filepath.Join(t.TempDir(), "redirected-output"))
			require.NoError(t, err)
			require.NoError(t, out.Close())
			require.ErrorIs(t, writeTokenListTable(out, []tokenListEntry{{ID: "display-id", Name: tc.name}}), os.ErrClosed)
		})
	}
}
