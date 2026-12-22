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

func setupTagTestDB(t *testing.T) (configPath string, dbPath string) {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath = filepath.Join(tmpDir, "data", "test.db")

	// Ensure database directory exists
	err := os.MkdirAll(filepath.Dir(dbPath), 0755)
	require.NoError(t, err)

	testCfg := config.DefaultConfig(nil, nil)
	testCfg.Database.DSN = dbPath
	configPath = filepath.Join(tmpDir, "config.yaml")
	err = config.Save(testCfg, configPath)
	require.NoError(t, err)

	// Initialize database with migrations to ensure it exists
	db, err := database.New(&database.Config{Type: testCfg.Database.Type, DSN: testCfg.Database.DSN, LogLevel: testCfg.Database.LogLevel})
	require.NoError(t, err)
	err = db.RunMigrationsOnStartup(context.Background())
	require.NoError(t, err)
	_ = db.Close()

	return configPath, dbPath
}

// Tests

// TestRunTagList_AllMappings verifies listing all tag mappings
func TestRunTagList_AllMappings(t *testing.T) {
	configPath, _ := setupTagTestDB(t)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := tag.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"tag", "add", "IPX-535", "Favorite"})
	testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	rootCmd2 := &cobra.Command{Use: "root"}
	rootCmd2.PersistentFlags().String("config", configPath, "config file")
	cmd2 := tag.NewCommand()
	rootCmd2.AddCommand(cmd2)

	rootCmd2.SetArgs([]string{"tag", "add", "ABC-123", "Collection"})
	testutil.CaptureOutput(t, func() {
		err := rootCmd2.Execute()
		require.NoError(t, err)
	})

	// List all mappings
	rootCmd3 := &cobra.Command{Use: "root"}
	rootCmd3.PersistentFlags().String("config", configPath, "config file")
	cmd3 := tag.NewCommand()
	rootCmd3.AddCommand(cmd3)

	rootCmd3.SetArgs([]string{"tag", "list"})
	stdout, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd3.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "=== Movie Tag Mappings ===")
	assert.Contains(t, stdout, "IPX-535")
	assert.Contains(t, stdout, "ABC-123")
	assert.Contains(t, stdout, "Total: 2 movies tagged")
}

// TestRunTagSearch_Success verifies searching for movies by tag
func TestRunTagSearch_Success(t *testing.T) {
	configPath, _ := setupTagTestDB(t)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := tag.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"tag", "add", "IPX-535", "Favorite"})
	testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	rootCmd2 := &cobra.Command{Use: "root"}
	rootCmd2.PersistentFlags().String("config", configPath, "config file")
	cmd2 := tag.NewCommand()
	rootCmd2.AddCommand(cmd2)

	rootCmd2.SetArgs([]string{"tag", "add", "ABC-123", "Favorite"})
	testutil.CaptureOutput(t, func() {
		err := rootCmd2.Execute()
		require.NoError(t, err)
	})

	// Search for tag
	rootCmd3 := &cobra.Command{Use: "root"}
	rootCmd3.PersistentFlags().String("config", configPath, "config file")
	cmd3 := tag.NewCommand()
	rootCmd3.AddCommand(cmd3)

	rootCmd3.SetArgs([]string{"tag", "search", "Favorite"})
	stdout, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd3.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "=== Movies with tag 'Favorite' ===")
	assert.Contains(t, stdout, "IPX-535")
	assert.Contains(t, stdout, "ABC-123")
	assert.Contains(t, stdout, "Total: 2 movies")
}

// Error path tests

// TestRunTagAdd_DuplicateTags tests scenario where all tags already exist
func TestRunTagAdd_DuplicateTags(t *testing.T) {
	configPath, _ := setupTagTestDB(t)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := tag.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"tag", "add", "IPX-535", "Favorite", "Collection"})
	testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	// Try to add same tags again
	rootCmd2 := &cobra.Command{Use: "root"}
	rootCmd2.PersistentFlags().String("config", configPath, "config file")
	cmd2 := tag.NewCommand()
	rootCmd2.AddCommand(cmd2)

	rootCmd2.SetArgs([]string{"tag", "add", "IPX-535", "Favorite", "Collection"})
	stdout, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd2.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "No new tags added")
	assert.Contains(t, stdout, "all already exist")
}

// TestRunTagList_NoTagsForMovie tests movie with no tags
func TestRunTagList_NoTagsForMovie(t *testing.T) {
	configPath, _ := setupTagTestDB(t)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := tag.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"tag", "list", "NONEXISTENT-999"})
	stdout, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "No tags for NONEXISTENT-999")
}

// TestRunTagList_EmptyDatabase tests listing all mappings when database is empty
func TestRunTagList_EmptyDatabase(t *testing.T) {
	configPath, _ := setupTagTestDB(t)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := tag.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"tag", "list"})
	stdout, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "No tag mappings configured")
}

// TestRunTagSearch_NoResults tests searching for a tag with no movies
func TestRunTagSearch_NoResults(t *testing.T) {
	configPath, _ := setupTagTestDB(t)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := tag.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"tag", "search", "NonexistentTag"})
	stdout, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "No movies found with tag 'NonexistentTag'")
}

// TestRunTagAllTags_EmptyDatabase tests listing tags when database is empty
func TestRunTagAllTags_EmptyDatabase(t *testing.T) {
	configPath, _ := setupTagTestDB(t)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := tag.NewCommand()
	rootCmd.AddCommand(cmd)

	rootCmd.SetArgs([]string{"tag", "tags"})
	stdout, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "No tags in database")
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

func TestTagCommandDisplayIDCanonicalLifecycle(t *testing.T) {
	configPath, dbPath := setupTagTestDB(t)
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dbPath, LogLevel: "error"})
	require.NoError(t, err)
	movie := models.Movie{ContentID: "opaque-cli-content", ID: "IPX-535"}
	require.NoError(t, db.Create(&movie).Error)
	require.NoError(t, db.Close())

	executeTagCommand(t, configPath, "add", movie.ID, "Favorite", "Collection")
	output := executeTagCommand(t, configPath, "list", movie.ID)
	require.Contains(t, output, "Favorite")
	require.Contains(t, output, "Collection")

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
	repo := database.NewMovieTagRepository(db)
	tags, err := repo.GetTagsForMovie(context.Background(), movie.ContentID)
	require.NoError(t, err)
	require.Empty(t, tags)
	require.NoError(t, db.First(&persisted, "content_id = ?", movie.ContentID).Error)
	require.EqualValues(t, 4, persisted.RenderGeneration)
}

// This deliberately incompatible owned catalog models an interrupted/manual
// schema change. It is not a supported schema: readable names must not make
// failed per-tag counts look like zero, and listing must not repair source data.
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
	movies := database.NewMovieRepository(deps.DB)
	tags := database.NewMovieTagRepository(deps.DB)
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
		columns, err := rows.Columns()
		require.NoError(t, err)
		var out [][]string
		for rows.Next() {
			values := make([]sql.NullString, len(columns))
			dest := make([]any, len(columns))
			for i := range values {
				dest[i] = &values[i]
			}
			require.NoError(t, rows.Scan(dest...))
			line := make([]string, len(values))
			for i, v := range values {
				line[i] = fmt.Sprintf("%t:%s", v.Valid, v.String)
			}
			out = append(out, line)
		}
		require.NoError(t, rows.Err())
		return out
	}
	const schemaQuery = "SELECT type,name,tbl_name,sql FROM sqlite_schema ORDER BY type,name"
	const movieQuery = "SELECT * FROM movies ORDER BY content_id"
	tagQuery := func(column string) string {
		return "SELECT id," + column + ",tag,created_at,updated_at FROM movie_tags ORDER BY id"
	}
	originalSchema := snapshot(schemaQuery)
	// SQLite may quote a restored identifier during ALTER TABLE; compare its
	// semantic spelling while retaining every other schema byte and index.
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
	originalTags := snapshot(tagQuery("movie_id"))
	originalMovies := snapshot(movieQuery)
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
	require.Equal(t, originalTags, snapshot(tagQuery("fixture_legacy_movie_id")), "renaming preserves every source row")
	names, err := tags.GetUniqueTagsList(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{"Alpha", "Beta"}, names)
	_, err = tags.GetMoviesWithTag(t.Context(), "Alpha")
	require.ErrorContains(t, err, "no such column: mt.movie_id")

	logPath := filepath.Join(dir, "count-warning.jsonl")
	require.NoError(t, logging.InitLogger(&logging.Config{Level: "warn", Format: "json", Output: logPath}))
	// This serial package uses the documented default logger after each capture;
	// no API promises arbitrary previous singleton restoration.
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
	require.Equal(t, canonicalSchema(originalSchema), canonicalSchema(snapshot(schemaQuery)), "restore column and index definitions, allowing SQLite identifier quoting")
	require.NoError(t, logging.InitLogger(nil))
	retry := executeTagCommand(t, path, "tags")
	require.NotContains(t, retry, "(error)")
	require.Contains(t, retry, fmt.Sprintf("  - %-30s (2 movies)", "Alpha"))
	require.Contains(t, retry, fmt.Sprintf("  - %-30s (1 movies)", "Beta"))
	require.Equal(t, originalTags, snapshot(tagQuery("movie_id")))
	require.Equal(t, originalMovies, snapshot(movieQuery))
}
