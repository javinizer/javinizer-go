package tag_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/tag"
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

func setupTagTestDB(t *testing.T) (string, string) {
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
	_ = db.Close()
	return configPath, dbPath
}

func executeTagCommand(t *testing.T, configPath string, args ...string) string {
	t.Helper()
	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().String("config", configPath, "config file")
	root.AddCommand(tag.NewCommand())
	root.SetArgs(append([]string{"tag"}, args...))
	stdout, _ := testutil.CaptureOutput(t, func() { require.NoError(t, root.Execute()) })
	return stdout
}

func TestTagCommand_BasicOperations(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup [][]string
		args  []string
		want  []string
	}{
		{"list all mappings", [][]string{{"add", "IPX-535", "Favorite"}, {"add", "ABC-123", "Collection"}}, []string{"list"}, []string{"=== Movie Tag Mappings ===", "IPX-535", "ABC-123", "Total: 2 movies tagged"}},
		{"search success", [][]string{{"add", "IPX-535", "Favorite"}, {"add", "ABC-123", "Favorite"}}, []string{"search", "Favorite"}, []string{"=== Movies with tag 'Favorite' ===", "IPX-535", "ABC-123", "Total: 2 movies"}},
		{"add duplicate tags", [][]string{{"add", "IPX-535", "Favorite", "Collection"}}, []string{"add", "IPX-535", "Favorite", "Collection"}, []string{"No new tags added", "all already exist"}},
		{"list movie without tags", nil, []string{"list", "NONEXISTENT-999"}, []string{"No tags for NONEXISTENT-999"}},
		{"list empty db", nil, []string{"list"}, []string{"No tag mappings configured"}},
		{"search no results", nil, []string{"search", "NonexistentTag"}, []string{"No movies found with tag 'NonexistentTag'"}},
		{"all tags empty db", nil, []string{"tags"}, []string{"No tags in database"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configPath, _ := setupTagTestDB(t)
			for _, args := range tc.setup {
				executeTagCommand(t, configPath, args...)
			}
			out := executeTagCommand(t, configPath, tc.args...)
			for _, w := range tc.want {
				assert.Contains(t, out, w)
			}
		})
	}
}

func TestTagCommandDisplayIDCanonicalLifecycle(t *testing.T) {
	configPath, dbPath := setupTagTestDB(t)
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dbPath, LogLevel: "error"})
	require.NoError(t, err)
	movie := models.Movie{ContentID: "opaque-cli-content", ID: "IPX-535"}
	require.NoError(t, db.Create(&movie).Error)
	require.NoError(t, db.Close())

	executeTagCommand(t, configPath, "add", movie.ID, "Favorite", "Collection")
	out := executeTagCommand(t, configPath, "list", movie.ID)
	require.Contains(t, out, "Favorite")
	require.Contains(t, out, "Collection")

	db, err = database.New(&database.Config{Type: "sqlite", DSN: dbPath, LogLevel: "error"})
	require.NoError(t, err)
	var keys []string
	require.NoError(t, db.Model(&models.MovieTag{}).Order("tag").Pluck("movie_id", &keys).Error)
	require.Equal(t, []string{movie.ContentID, movie.ContentID}, keys)
	var persisted models.Movie
	require.NoError(t, db.First(&persisted, "content_id = ?", movie.ContentID).Error)
	require.True(t, persisted.RenderDirty)
	require.EqualValues(t, 2, persisted.RenderGeneration)
	require.NoError(t, db.Close())

	executeTagCommand(t, configPath, "remove", movie.ID, "Favorite")
	executeTagCommand(t, configPath, "remove", movie.ID)
	db, err = database.New(&database.Config{Type: "sqlite", DSN: dbPath, LogLevel: "error"})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	tags, err := database.NewMovieTagRepository(db).GetTagsForMovie(context.Background(), movie.ContentID)
	require.NoError(t, err)
	require.Empty(t, tags)
	require.NoError(t, db.First(&persisted, "content_id = ?", movie.ContentID).Error)
	require.EqualValues(t, 4, persisted.RenderGeneration)
}

func TestTagNamesRemainVisibleWhenLegacySchemaCannotCountMovies(t *testing.T) {
	dir, err := filepath.Abs(t.TempDir())
	require.NoError(t, err)
	t.Setenv("JAVINIZER_DB", filepath.Join(dir, "catalog.sqlite"))
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = filepath.Join(dir, "catalog.sqlite")
	cfg.Database.LogLevel = "silent"
	cfg.System.TempDir = filepath.Join(dir, "temp")
	cfg.System.VersionCheckEnabled = false
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, config.Save(cfg, path))
	cfg, err = config.LoadOrCreate(path)
	require.NoError(t, err)
	configBefore, err := os.ReadFile(path)
	require.NoError(t, err)
	deps, err := commandutil.NewDependencies(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, deps.Close()) })
	movies, tags := database.NewMovieRepository(deps.DB), database.NewMovieTagRepository(deps.DB)
	for _, id := range []string{"owned-tag-count-a", "owned-tag-count-b"} {
		require.NoError(t, movies.Create(t.Context(), &models.Movie{ContentID: id, ID: id, Title: id}))
	}
	require.NoError(t, tags.AddTag(t.Context(), "owned-tag-count-a", "Alpha"))
	require.NoError(t, tags.AddTag(t.Context(), "owned-tag-count-b", "Alpha"))
	require.NoError(t, tags.AddTag(t.Context(), "owned-tag-count-a", "Beta"))
	pool, err := deps.DB.DB.DB()
	require.NoError(t, err)
	snapshot := func(query string) [][]string {
		t.Helper()
		rows, err := pool.QueryContext(t.Context(), query)
		require.NoError(t, err)
		defer rows.Close()
		cols, err := rows.Columns()
		require.NoError(t, err)
		var out [][]string
		for rows.Next() {
			vals := make([]sql.NullString, len(cols))
			dest := make([]any, len(cols))
			for i := range vals {
				dest[i] = &vals[i]
			}
			require.NoError(t, rows.Scan(dest...))
			line := make([]string, len(vals))
			for i, v := range vals {
				line[i] = fmt.Sprintf("%t:%s", v.Valid, v.String)
			}
			out = append(out, line)
		}
		require.NoError(t, rows.Err())
		return out
	}
	const schemaQuery = "SELECT type,name,tbl_name,sql FROM sqlite_schema ORDER BY type,name"
	const movieQuery = "SELECT * FROM movies ORDER BY content_id"
	tagQuery := func(col string) string {
		return "SELECT id," + col + ",tag,created_at,updated_at FROM movie_tags ORDER BY id"
	}
	canonicalSchema := func(rows [][]string) [][]string {
		out := make([][]string, len(rows))
		for i, row := range rows {
			out[i] = append([]string(nil), row...)
			for j, v := range out[i] {
				out[i][j] = strings.ReplaceAll(v, `"movie_id"`, "movie_id")
			}
		}
		return out
	}
	originalSchema, originalTags, originalMovies := snapshot(schemaQuery), snapshot(tagQuery("movie_id")), snapshot(movieQuery)
	require.Len(t, originalTags, 3)
	require.NoError(t, deps.DB.Exec("ALTER TABLE movie_tags RENAME COLUMN movie_id TO fixture_legacy_movie_id").Error)
	restored := false
	t.Cleanup(func() {
		if !restored {
			require.NoError(t, deps.DB.Exec("ALTER TABLE movie_tags RENAME COLUMN fixture_legacy_movie_id TO movie_id").Error)
		}
	})
	brokenSchema := snapshot(schemaQuery)
	require.NotEqual(t, originalSchema, brokenSchema)
	require.Equal(t, originalTags, snapshot(tagQuery("fixture_legacy_movie_id")))
	names, err := tags.GetUniqueTagsList(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{"Alpha", "Beta"}, names)
	_, err = tags.GetMoviesWithTag(t.Context(), "Alpha")
	require.ErrorContains(t, err, "no such column: mt.movie_id")

	logPath := filepath.Join(dir, "count-warning.jsonl")
	require.NoError(t, logging.InitLogger(&logging.Config{Level: "warn", Format: "json", Output: logPath}))
	t.Cleanup(func() { logging.CloseLogger(); require.NoError(t, logging.InitLogger(nil)) })
	output := executeTagCommand(t, path, "tags")
	logging.CloseLogger()
	require.Contains(t, output, "=== All Tags ===")
	require.Contains(t, output, "Total: 2 unique tags")
	require.Equal(t, 2, strings.Count(output, "(error)"))
	for _, name := range names {
		require.Contains(t, output, fmt.Sprintf("  - %-30s (error)", name))
	}
	require.NotContains(t, output, "(0 movies)")
	data, err := os.ReadFile(logPath)
	require.NoError(t, err)
	var warnings []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var event struct {
			Level   string `json:"level"`
			Message string `json:"msg"`
		}
		require.NoError(t, json.Unmarshal([]byte(line), &event))
		if strings.HasPrefix(event.Message, "Failed to count movies for tag '") {
			require.Equal(t, "warning", event.Level)
			require.Contains(t, event.Message, "no such column: mt.movie_id")
			warnings = append(warnings, event.Message)
		}
	}
	require.Len(t, warnings, 2)
	for i, name := range names {
		require.Contains(t, warnings[i], "tag '"+name+"'")
	}
	require.Equal(t, brokenSchema, snapshot(schemaQuery))
	require.Equal(t, originalTags, snapshot(tagQuery("fixture_legacy_movie_id")))
	require.Equal(t, originalMovies, snapshot(movieQuery))
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, configBefore, after)

	require.NoError(t, deps.DB.Exec("ALTER TABLE movie_tags RENAME COLUMN fixture_legacy_movie_id TO movie_id").Error)
	restored = true
	require.Equal(t, canonicalSchema(originalSchema), canonicalSchema(snapshot(schemaQuery)))
	require.NoError(t, logging.InitLogger(nil))
	retry := executeTagCommand(t, path, "tags")
	require.NotContains(t, retry, "(error)")
	require.Contains(t, retry, fmt.Sprintf("  - %-30s (2 movies)", "Alpha"))
	require.Contains(t, retry, fmt.Sprintf("  - %-30s (1 movies)", "Beta"))
	require.Equal(t, originalTags, snapshot(tagQuery("movie_id")))
	require.Equal(t, originalMovies, snapshot(movieQuery))
}
