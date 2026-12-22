package history_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/history"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupHistoryTestDB(t *testing.T) (string, *database.DB) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "data", "test.db")
	require.NoError(t, os.MkdirAll(filepath.Dir(dbPath), 0o755))
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = dbPath
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, config.Save(cfg, path))
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	t.Cleanup(func() { _ = db.Close() })
	return path, db
}

func execHistory(t *testing.T, configPath string, args ...string) string {
	t.Helper()
	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().String("config", configPath, "config file")
	root.AddCommand(history.NewCommand())
	root.SetArgs(append([]string{"history"}, args...))
	out, _ := testutil.CaptureOutput(t, func() { require.NoError(t, root.Execute()) })
	return out
}

func TestHistoryCommand_Cases(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name string
		rec  *models.History
		args []string
		want []string
	}{
		{"list_dry_run", &models.History{MovieID: "IPX-001", Operation: models.HistoryOpOrganize, OriginalPath: "/src", NewPath: "/dest", Status: models.HistoryStatusSuccess, DryRun: true, CreatedAt: now}, []string{"list"}, []string{"IPX-001", "✓"}},
		{"clean_no_records", nil, []string{"clean"}, []string{"No records older than 30 days found"}},
		{"movie_all_fields", &models.History{MovieID: "IPX-123", Operation: models.HistoryOpOrganize, OriginalPath: "/old/path/file.mp4", NewPath: "/new/path/file.mp4", Status: models.HistoryStatusSuccess, DryRun: true, CreatedAt: now}, []string{"movie", "IPX-123"}, []string{"=== History for IPX-123 ===", "organize", "From: /old/path/file.mp4", "To:   /new/path/file.mp4", "(Dry Run)"}},
		{"movie_failed", &models.History{MovieID: "IPX-123", Operation: models.HistoryOpOrganize, OriginalPath: "/old/path", NewPath: "/new/path", Status: models.HistoryStatusFailed, ErrorMessage: "Test error", CreatedAt: now}, []string{"movie", "IPX-123"}, []string{"❌", "Error: Test error"}},
		{"stats_empty", nil, []string{"stats"}, []string{"Total Operations: 0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, db := setupHistoryTestDB(t)
			if tc.rec != nil {
				require.NoError(t, database.NewHistoryRepository(db).Create(context.Background(), tc.rec))
			}
			out := execHistory(t, path, tc.args...)
			for _, w := range tc.want {
				assert.Contains(t, out, w)
			}
		})
	}
}
