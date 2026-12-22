package logs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

func logFixture(t *testing.T, events []models.Event) string {
	t.Helper()
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN, cfg.Database.LogLevel = filepath.Join(t.TempDir(), "events.db"), "silent"
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, config.Save(cfg, path))
	deps, err := commandutil.NewDependencies(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, deps.Close()) })
	repo := database.NewEventRepository(deps.DB)
	for i := range events {
		require.NoError(t, repo.Create(context.Background(), &events[i]))
	}
	return path
}

func executeLogs(t *testing.T, ctx context.Context, path string, args ...string) (string, error) {
	t.Helper()
	root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", "", "configuration file")
	root.AddCommand(NewCommand())
	root.SetArgs(append([]string{"--config", path, "logs"}, args...))
	var err error
	out, _ := testutil.CaptureOutput(t, func() { err = root.ExecuteContext(ctx) })
	return out, err
}

func TestLogsListFormattingAndContext(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	longMsg, longErr := strings.Repeat("m", 61), strings.Repeat("e", 81)
	path := logFixture(t, []models.Event{
		{ID: 1, EventType: models.EventCategorySystem, Severity: models.SeverityInfo, Source: "old", Message: "oldest", CreatedAt: at},
		{ID: 2, EventType: models.EventCategoryScraper, Severity: models.SeverityError, Source: "r18dev", Message: longMsg, Context: fmt.Sprintf(`{"job_id":"job-7","movie_id":"ABC-123","error":%q}`, longErr), CreatedAt: at.Add(time.Second)},
		{ID: 3, EventType: models.EventCategoryOrganize, Severity: models.SeverityWarn, Source: "sort", Message: strings.Repeat("b", 60), Context: `{"job_id":null,"movie_id":null,"error":null}`, CreatedAt: at.Add(2 * time.Second)},
		{ID: 4, EventType: models.EventCategorySystem, Severity: models.SeverityDebug, Source: "parser", Message: "malformed context", Context: `{broken`, CreatedAt: at.Add(3 * time.Second)},
		{ID: 5, EventType: models.EventCategorySystem, Severity: models.SeverityInfo, Source: "parser", Message: "short context", Context: `{"job_id":42,"movie_id":"XYZ-9","error":"short error"}`, CreatedAt: at.Add(4 * time.Second)},
		{ID: 6, EventType: models.EventCategorySystem, Severity: models.SeverityInfo, Source: "parser", Message: "missing fields", Context: `{}`, CreatedAt: at.Add(5 * time.Second)},
	})
	out, err := executeLogs(t, context.Background(), path, "list")
	require.NoError(t, err)
	for _, s := range []string{"=== Event Logs ===\n", fmt.Sprintf("%-6s %-10s %-8s %-12s %-20s %s\n", "ID", "Type", "Sev", "Source", "Time", "Message"), strings.Repeat("-", 110), "2026-01-02 03:04:06", strings.Repeat("m", 57) + "...", strings.Repeat("b", 60), "       Job: job-7\n", "       Movie: ABC-123\n", "       Job: 42\n", "       Movie: XYZ-9\n", "\x1b[31mError: " + strings.Repeat("e", 77) + "...\x1b[0m\n", "\x1b[31mError: short error\x1b[0m\n", "\nShowing 6 event(s)\n"} {
		assert.Contains(t, out, s)
	}
	for _, s := range []string{longMsg, longErr, "<nil>", "{broken"} {
		assert.NotContains(t, out, s)
	}
	assert.Equal(t, 2, strings.Count(out, "       Job:"))
	assert.Equal(t, 2, strings.Count(out, "       Movie:"))
	assert.Equal(t, 2, strings.Count(out, "Error:"))
	last := -1
	for _, msg := range []string{"missing fields", "short context", "malformed context", strings.Repeat("b", 60), strings.Repeat("m", 57), "oldest"} {
		idx := strings.Index(out, msg)
		assert.Greater(t, idx, last, "msg=%q", msg)
		last = idx
	}
}

func TestLogsListFiltersAndLimit(t *testing.T) {
	at := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	path := logFixture(t, []models.Event{
		{EventType: models.EventCategoryScraper, Severity: models.SeverityError, Source: "r18dev", Message: "first-match", CreatedAt: at},
		{EventType: models.EventCategoryScraper, Severity: models.SeverityError, Source: "r18dev", Message: "latest-match", CreatedAt: at.Add(time.Second)},
		{EventType: models.EventCategoryOrganize, Severity: models.SeverityWarn, Source: "sort", Message: "organize-row", CreatedAt: at.Add(2 * time.Second)},
		{EventType: models.EventCategorySystem, Severity: models.SeverityDebug, Source: "startup", Message: "debug-row", CreatedAt: at.Add(3 * time.Second)},
		{EventType: models.EventCategorySystem, Severity: models.SeverityInfo, Source: "startup", Message: "info-row", CreatedAt: at.Add(4 * time.Second)},
	})
	for _, tt := range []struct {
		name                      string
		flags, included, excluded []string
	}{
		{"combined and short flags", []string{"-t", "scraper", "-s", "error", "--source", "r18dev", "-n", "1"}, []string{"latest-match", "Showing 1 event(s)"}, []string{"first-match", "organize-row", "debug-row", "info-row"}},
		{"organize", []string{"--type", "organize", "--severity", "warn"}, []string{"organize-row", "Showing 1 event(s)"}, []string{"match", "debug-row", "info-row"}},
		{"system debug", []string{"--type", "system", "--severity", "debug"}, []string{"debug-row", "Showing 1 event(s)"}, []string{"match", "organize-row", "info-row"}},
		{"info", []string{"--severity", "info"}, []string{"info-row", "Showing 1 event(s)"}, []string{"match", "organize-row", "debug-row"}},
		{"source only", []string{"--source", "startup"}, []string{"debug-row", "info-row", "Showing 2 event(s)"}, []string{"match", "organize-row"}},
		{"no match", []string{"--source", "absent"}, []string{"No events found\n"}, []string{"=== Event Logs ===", "Showing"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, err := executeLogs(t, context.Background(), path, append([]string{"list"}, tt.flags...)...)
			require.NoError(t, err)
			for _, s := range tt.included {
				assert.Contains(t, out, s)
			}
			for _, s := range tt.excluded {
				assert.NotContains(t, out, s)
			}
		})
	}
	for _, tt := range []struct{ flag, value, want string }{
		{"--type", "invalid", `invalid event type "invalid": must be one of scraper, organize, system`},
		{"--severity", "fatal", `invalid severity "fatal": must be one of debug, info, warn, error`},
	} {
		t.Run(tt.flag, func(t *testing.T) {
			out, err := executeLogs(t, context.Background(), path, "list", tt.flag, tt.value)
			require.EqualError(t, err, tt.want)
			assert.Empty(t, out)
		})
	}
}

func TestLogsStats(t *testing.T) {
	for _, populated := range []bool{false, true} {
		t.Run(fmt.Sprintf("populated=%v", populated), func(t *testing.T) {
			var events []models.Event
			counts := []int{0, 0, 0, 0, 0, 0, 0}
			if populated {
				events = []models.Event{
					{EventType: models.EventCategoryScraper, Severity: models.SeverityError, Source: "r18dev", Message: "one"},
					{EventType: models.EventCategoryScraper, Severity: models.SeverityWarn, Source: "r18dev", Message: "two"},
					{EventType: models.EventCategoryOrganize, Severity: models.SeverityInfo, Source: "sort", Message: "three"},
					{EventType: models.EventCategorySystem, Severity: models.SeverityDebug, Source: "startup", Message: "four"},
				}
				counts = []int{2, 1, 1, 1, 1, 1, 1}
			}
			path := logFixture(t, events)
			out, err := executeLogs(t, context.Background(), path, "stats")
			require.NoError(t, err)
			for _, s := range []string{"=== Event Statistics ===\n", "\nBy Type:\n", "\nBy Severity:\n"} {
				assert.Contains(t, out, s)
			}
			for i, label := range []string{"🌐 Scraper:", "📦 Organize:", "⚙️ System:", "❌ Error:", "⚠️ Warn:", "ℹ️ Info:", "🐛 Debug:"} {
				found := false
				for _, line := range strings.Split(out, "\n") {
					if strings.HasPrefix(strings.TrimSpace(line), label) {
						found = true
						assert.True(t, strings.HasSuffix(line, fmt.Sprintf("%d (%.1f%%)", counts[i], float64(counts[i])*25)), "line=%q", line)
					}
				}
				assert.True(t, found, "missing label %q", label)
			}
			if populated {
				for _, s := range []string{"Total Events: 4", "\nBy Source:\n", fmt.Sprintf("  %-15s 2 (50.0%%)\n", "r18dev:"), fmt.Sprintf("  %-15s 1 (25.0%%)\n", "sort:"), fmt.Sprintf("  %-15s 1 (25.0%%)\n", "startup:")} {
					assert.Contains(t, out, s)
				}
				return
			}
			assert.Contains(t, out, "Total Events: 0")
			assert.NotContains(t, out, "By Source:")
			var directErr error
			direct, _ := testutil.CaptureOutput(t, func() { directErr = runLogsStats(&cobra.Command{}, nil, path) })
			assert.NoError(t, directErr)
			assert.Equal(t, out, direct)
		})
	}
}

func TestLogsErrors(t *testing.T) {
	path := logFixture(t, nil)
	malformed := filepath.Join(t.TempDir(), "malformed.yaml")
	require.NoError(t, os.WriteFile(malformed, []byte("database: ["), 0o600))
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = filepath.Join(blocker, "events.db")
	badDB := filepath.Join(t.TempDir(), "bad-db.yaml")
	require.NoError(t, config.Save(cfg, badDB))
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, cmd := range []string{"list", "stats"} {
		queryPrefix := map[string]string{"list": "failed to retrieve events:", "stats": "failed to count events:"}[cmd]
		for _, tt := range []struct {
			name, path, prefix string
			ctx                context.Context
			cause              error
		}{
			{"config", malformed, "failed to load config:", context.Background(), nil},
			{"dependencies", badDB, "failed to initialize dependencies:", context.Background(), nil},
			{"query", path, queryPrefix, canceled, context.Canceled},
		} {
			t.Run(cmd+"/"+tt.name, func(t *testing.T) {
				out, err := executeLogs(t, tt.ctx, tt.path, cmd)
				require.Error(t, err)
				assert.True(t, strings.HasPrefix(err.Error(), tt.prefix), "err=%v", err)
				if tt.cause != nil {
					assert.True(t, errors.Is(err, tt.cause))
				}
				assert.Empty(t, out)
			})
		}
	}
}
