package tag

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	dbPath := filepath.Join(t.TempDir(), "data", "test.db")
	require.NoError(t, os.MkdirAll(filepath.Dir(dbPath), 0o755))
	configPath, cfg := testutil.CreateTestConfig(t, func(c *config.Config) { c.Database.DSN = dbPath })
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: dbPath, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	_ = db.Close()
	return configPath, dbPath
}

func executeTagCommand(t *testing.T, configPath string, args ...string) string {
	t.Helper()
	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().String("config", configPath, "config file")
	root.AddCommand(NewCommand())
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
	open := func() *database.DB {
		db, err := database.New(&database.Config{Type: "sqlite", DSN: dbPath, LogLevel: "error"})
		require.NoError(t, err)
		return db
	}
	db := open()
	movie := models.Movie{ContentID: "opaque-cli-content", ID: "IPX-535"}
	require.NoError(t, db.Create(&movie).Error)
	require.NoError(t, db.Close())

	executeTagCommand(t, configPath, "add", movie.ID, "Favorite", "Collection")
	out := executeTagCommand(t, configPath, "list", movie.ID)
	require.Contains(t, out, "Favorite")
	require.Contains(t, out, "Collection")

	db = open()
	var keys []string
	var persisted models.Movie
	require.NoError(t, db.Model(&models.MovieTag{}).Order("tag").Pluck("movie_id", &keys).Error)
	require.Equal(t, []string{movie.ContentID, movie.ContentID}, keys)
	require.NoError(t, db.First(&persisted, "content_id = ?", movie.ContentID).Error)
	require.True(t, persisted.RenderDirty && persisted.RenderGeneration == 2)
	require.NoError(t, db.Close())

	executeTagCommand(t, configPath, "remove", movie.ID, "Favorite")
	executeTagCommand(t, configPath, "remove", movie.ID)
	db = open()
	defer func() { _ = db.Close() }()
	tags, err := database.NewMovieTagRepository(db).GetTagsForMovie(context.Background(), movie.ContentID)
	require.True(t, err == nil && len(tags) == 0)
	require.NoError(t, db.First(&persisted, "content_id = ?", movie.ContentID).Error)
	require.EqualValues(t, 4, persisted.RenderGeneration)
}

func TestCanceledTagCommandsPreserveAssociations(t *testing.T) {
	dir := t.TempDir()
	path, cfg := testutil.CreateTestConfig(t, func(c *config.Config) {
		c.Database.DSN, c.System.TempDir, c.System.VersionCheckEnabled, c.Logging.Output = filepath.Join(dir, "database.sqlite"), filepath.Join(dir, "temp"), false, "stdout"
	})
	t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
	deps, err := commandutil.NewDependencies(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, deps.Close()) })
	repo := database.NewMovieTagRepository(deps.DB)
	require.NoError(t, repo.AddTag(context.Background(), "TEST-001", "kept"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name string
		run  func(*cobra.Command, []string, string) error
		args []string
		want string
	}{
		{"add", runAdd, []string{"TEST-001", "new"}, "failed to add tag 'new': context canceled"},
		{"list movie", runList, []string{"TEST-001"}, "failed to get tags: resolve movie tag key TEST-001: context canceled"},
		{"list all", runList, nil, "failed to list tags: find movie tags: context canceled"},
		{"remove one", runRemove, []string{"TEST-001", "kept"}, "failed to remove tag: context canceled"},
		{"remove all", runRemove, []string{"TEST-001"}, "failed to remove tags: context canceled"},
		{"search", runSearch, []string{"kept"}, "failed to search: find movies with tag kept: context canceled"},
		{"tags", runAllTags, nil, "failed to list tags: find unique tags: context canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			cmd.SetContext(ctx)
			err := tc.run(cmd, tc.args, path)
			require.ErrorIs(t, err, context.Canceled)
			require.EqualError(t, err, tc.want)
			tags, err := repo.GetTagsForMovie(context.Background(), "TEST-001")
			require.True(t, err == nil && len(tags) == 1 && tags[0] == "kept")
		})
	}
}

func TestTagNamesRemainVisibleWhenLegacySchemaCannotCountMovies(t *testing.T) {
	dir, err := filepath.Abs(t.TempDir())
	require.NoError(t, err)
	t.Setenv("JAVINIZER_DB", filepath.Join(dir, "catalog.sqlite"))
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN, cfg.Database.LogLevel, cfg.System.TempDir, cfg.System.VersionCheckEnabled = filepath.Join(dir, "catalog.sqlite"), "silent", filepath.Join(dir, "temp"), false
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
	for _, pair := range [][2]string{{"owned-tag-count-a", "Alpha"}, {"owned-tag-count-b", "Alpha"}, {"owned-tag-count-a", "Beta"}} {
		require.NoError(t, tags.AddTag(t.Context(), pair[0], pair[1]))
	}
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
			vals, dest := make([]sql.NullString, len(cols)), make([]any, len(cols))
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
	const schemaQuery, movieQuery = "SELECT type,name,tbl_name,sql FROM sqlite_schema ORDER BY type,name", "SELECT * FROM movies ORDER BY content_id"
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
	require.True(t, err == nil && len(names) == 2 && names[0] == "Alpha" && names[1] == "Beta")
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
			require.True(t, event.Level == "warning" && strings.Contains(event.Message, "no such column: mt.movie_id"))
			warnings = append(warnings, event.Message)
		}
	}
	require.True(t, len(warnings) == 2 && strings.Contains(warnings[0], "tag 'Alpha'") && strings.Contains(warnings[1], "tag 'Beta'"))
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
