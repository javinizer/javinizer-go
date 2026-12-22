package database

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"database/sql"
	dbmigrations "github.com/javinizer/javinizer-go/internal/database/migrations"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

var testCallbackSeq atomic.Int64

func openTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := New(&Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}

func openFileDB(t *testing.T, name string, dsnQuery ...string) (*DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	dsn := path
	if len(dsnQuery) > 0 {
		dsn += dsnQuery[0]
	}
	db, err := New(&Config{Type: "sqlite", DSN: dsn, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	return db, path
}

func openSingleConnDB(t *testing.T, dsn string) *DB {
	t.Helper()
	db, err := New(&Config{Type: "sqlite", DSN: dsn, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	pool, err := db.DB.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	return db
}

func openRollbackDB(t *testing.T) *DB {
	t.Helper()
	return openSingleConnDB(t, ":memory:")
}

func canceledCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

func mustExec(t *testing.T, db *DB, query string, args ...any) {
	t.Helper()
	require.NoError(t, db.DB.Exec(query, args...).Error)
}

func mustCreate(t *testing.T, db *DB, values ...any) {
	t.Helper()
	for _, v := range values {
		require.NoError(t, db.DB.Create(v).Error)
	}
}

func dropTable(t *testing.T, db *DB, table string) {
	t.Helper()
	mustExec(t, db, "DROP TABLE "+table)
}

func mustCount(t *testing.T, db *DB, model any, query ...any) int64 {
	t.Helper()
	var n int64
	q := db.DB.Model(model)
	if len(query) > 0 {
		q = q.Where(query[0], query[1:]...)
	}
	require.NoError(t, q.Count(&n).Error)
	return n
}

func mustTableCount(t *testing.T, db *DB, table string, query ...any) int64 {
	t.Helper()
	var n int64
	q := db.DB.Table(table)
	if len(query) > 0 {
		q = q.Where(query[0], query[1:]...)
	}
	require.NoError(t, q.Count(&n).Error)
	return n
}

func failTrigger(t *testing.T, db *DB, name, event, table string, msg ...string) {
	t.Helper()
	reason := "injected database error"
	if len(msg) > 0 && msg[0] != "" {
		reason = msg[0]
	}
	mustExec(t, db, fmt.Sprintf("CREATE TRIGGER %s %s ON %s BEGIN SELECT RAISE(ABORT, '%s'); END", name, event, table, reason))
	t.Cleanup(func() { _ = db.DB.Exec("DROP TRIGGER IF EXISTS " + name).Error })
}

func ignoreTrigger(t *testing.T, db *DB, name, event, table string) {
	t.Helper()
	mustExec(t, db, fmt.Sprintf("CREATE TRIGGER %s %s ON %s BEGIN SELECT RAISE(IGNORE); END", name, event, table))
	t.Cleanup(func() { _ = db.DB.Exec("DROP TRIGGER IF EXISTS " + name).Error })
}

func registerTableCallback(t *testing.T, db *DB, operation, table string, fn func(*gorm.DB)) func() {
	t.Helper()
	return registerTableCallbackAt(t, db, operation, table, false, fn)
}

func registerTableCallbackAt(t *testing.T, db *DB, operation, table string, after bool, fn func(*gorm.DB)) func() {
	t.Helper()
	name := fmt.Sprintf("test:%s:%s:%d", operation, table, testCallbackSeq.Add(1))
	cb := func(tx *gorm.DB) {
		if tx.Statement == nil {
			return
		}
		if table == "" || tx.Statement.Table == table || (tx.Statement.Schema != nil && tx.Statement.Schema.Table == table) {
			fn(tx)
		}
	}
	var proc interface {
		Register(string, func(*gorm.DB)) error
		Remove(string) error
	}
	switch operation {
	case "query":
		if after {
			proc = db.DB.Callback().Query().After("gorm:query")
		} else {
			proc = db.DB.Callback().Query().Before("gorm:query")
		}
	case "create":
		if after {
			proc = db.DB.Callback().Create().After("gorm:create")
		} else {
			proc = db.DB.Callback().Create().Before("gorm:create")
		}
	case "update":
		if after {
			proc = db.DB.Callback().Update().After("gorm:update")
		} else {
			proc = db.DB.Callback().Update().Before("gorm:update")
		}
	case "delete":
		if after {
			proc = db.DB.Callback().Delete().After("gorm:delete")
		} else {
			proc = db.DB.Callback().Delete().Before("gorm:delete")
		}
	case "raw":
		if after {
			proc = db.DB.Callback().Raw().After("gorm:raw")
		} else {
			proc = db.DB.Callback().Raw().Before("gorm:raw")
		}
	case "row":
		if after {
			proc = db.DB.Callback().Row().After("gorm:row")
		} else {
			proc = db.DB.Callback().Row().Before("gorm:row")
		}
	default:
		t.Fatalf("unsupported callback operation %q", operation)
	}
	require.NoError(t, proc.Register(name, cb))
	remove := func() { _ = proc.Remove(name) }
	t.Cleanup(remove)
	return remove
}

func injectTableError(t *testing.T, db *DB, operation, table string, err error) func() {
	t.Helper()
	return registerTableCallback(t, db, operation, table, func(tx *gorm.DB) { _ = tx.AddError(err) })
}

func injectTableErrorOnce(t *testing.T, db *DB, operation, table string, err error) func() {
	t.Helper()
	fired := false
	return registerTableCallback(t, db, operation, table, func(tx *gorm.DB) {
		if !fired {
			fired = true
			_ = tx.AddError(err)
		}
	})
}

func injectDBError(t *testing.T, db *DB, operation, table string, occurrence int) func() {
	t.Helper()
	seen := 0
	return registerTableCallback(t, db, operation, table, func(tx *gorm.DB) {
		seen++
		if seen == occurrence {
			_ = tx.AddError(fmt.Errorf("injected database error"))
		}
	})
}

func injectRawErr(t *testing.T, db *DB, fragment string) func() {
	t.Helper()
	seen := 0
	return registerTableCallback(t, db, "raw", "", func(tx *gorm.DB) {
		if strings.Contains(tx.Statement.SQL.String(), fragment) {
			seen++
			if seen == 1 {
				_ = tx.AddError(fmt.Errorf("injected raw statement error"))
			}
		}
	})
}

func requireTriggerErr(t *testing.T, err error, message string) {
	t.Helper()
	var sqliteErr sqlite3.Error
	require.ErrorAs(t, err, &sqliteErr)
	require.Equal(t, sqlite3.ErrConstraintTrigger, sqliteErr.ExtendedCode)
	require.EqualError(t, sqliteErr, message)
}

func dbSnapshot(t *testing.T, db *DB) map[string][]map[string]any {
	t.Helper()
	var names []string
	require.NoError(t, db.Raw("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name").Scan(&names).Error)
	out := make(map[string][]map[string]any, len(names))
	for _, name := range names {
		var rows []map[string]any
		require.NoError(t, db.Table(name).Order("rowid").Find(&rows).Error)
		out[name] = rows
	}
	return out
}

func omitSnapshotRow(state map[string][]map[string]any, table string, id uint) {
	rows := state[table]
	filtered := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if fmt.Sprint(row["id"]) != fmt.Sprint(id) {
			filtered = append(filtered, row)
		}
	}
	state[table] = filtered
}

func createTestMovie(id string) *models.Movie {
	releaseDate := time.Date(2023, 5, 15, 0, 0, 0, 0, time.UTC)
	return &models.Movie{
		ContentID: strings.ToLower(strings.ReplaceAll(id, "-", "")), ID: id,
		DisplayTitle: "Test Movie " + id, Title: "Test Title " + id,
		OriginalTitle: "テストタイトル" + id, Description: "Test description for movie " + id,
		ReleaseDate: &releaseDate, ReleaseYear: 2023, Runtime: 120,
		Director: "Test Director", Maker: "Test Studio", Label: "Test Label", Series: "Test Series",
		RatingScore: 4.5, RatingVotes: 100,
		Poster:     models.PosterState{PosterURL: "http://example.com/poster.jpg", CoverURL: "http://example.com/cover.jpg"},
		TrailerURL: "http://example.com/trailer.mp4", SourceName: "test", SourceURL: "http://example.com/movie/" + id,
	}
}

func creditMovie(id string, credits []models.MovieCredit) *models.Movie {
	m := &models.Movie{ContentID: id, ID: id, Title: "Test " + id, Credits: credits}
	for i := range m.Credits {
		m.Credits[i].MovieContentID = id
		m.Credits[i].Origin = string(models.CreditOriginScrape)
	}
	return m
}

func creditUpserter(db *DB) *MovieUpserter {
	return NewMovieUpserter(db.Repositories().MovieRepo.(*MovieRepository))
}

func seedArtifactMovie(t *testing.T, db *DB, contentID string, gen int64, dirty bool) {
	t.Helper()
	mustCreate(t, db, &models.Movie{ContentID: contentID, ID: contentID, Title: "Artifact fence movie", RenderGeneration: gen, RenderDirty: dirty})
}

func loadArtifactMovie(t *testing.T, db *DB, contentID string) models.Movie {
	t.Helper()
	var m models.Movie
	require.NoError(t, db.First(&m, "content_id = ?", contentID).Error)
	return m
}

func collisionFixture(t *testing.T) (*DB, *CollisionService, models.MovieCredit, models.CreditCollision) {
	t.Helper()
	db := openTestDB(t)
	actress := models.Actress{FirstName: "Truth", LastName: "Original", Verified: true, Origin: "user"}
	movie := models.Movie{ContentID: "collision-movie", ID: "collision-movie", Title: "Collision"}
	mustCreate(t, db, &actress, &movie)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: actress.ID, CreditedName: "Reported Person", ReportedThumbURL: "https://example.com/new.jpg", Origin: "scrape"}
	mustCreate(t, db, &credit)
	collision := models.CreditCollision{CreditID: credit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldCreditedName, ReportedValue: "Reported Person", CanonicalValue: "Original Truth", Status: models.CollisionStatusOpen, Occurrences: 1, SourcesSeen: "dmm"}
	mustCreate(t, db, &collision)
	return db, NewCollisionService(db), credit, collision
}

func newMigrationProvider(t *testing.T, sqlDB *sql.DB) *goose.Provider {
	t.Helper()
	p, err := goose.NewProvider(
		goose.DialectSQLite3, sqlDB, dbmigrations.Filesystem(),
		goose.WithTableName(schemaMigrationsTable),
		goose.WithGoMigrations(dbmigrations.GoMigrations()...),
		goose.WithDisableGlobalRegistry(true),
	)
	require.NoError(t, err)
	return p
}

func newCreditTestDB(t *testing.T) *DB     { t.Helper(); return openTestDB(t) }
func newDatabaseTestDB(t *testing.T) *DB   { t.Helper(); return openTestDB(t) }
func setupBaseRepoTestDB(t *testing.T) *DB { t.Helper(); return openTestDB(t) }
func injectDatabaseCallbackError(t *testing.T, db *DB, op, table string, occ int) {
	t.Helper()
	injectDBError(t, db, op, table, occ)
}
func previewDatabaseState(t *testing.T, db *DB) map[string][]map[string]any {
	t.Helper()
	return dbSnapshot(t, db)
}
func seedArtifactPublicationMovie(t *testing.T, db *DB, id string, gen int64, dirty bool) {
	t.Helper()
	seedArtifactMovie(t, db, id, gen, dirty)
}
func loadArtifactPublicationMovie(t *testing.T, db *DB, id string) models.Movie {
	t.Helper()
	return loadArtifactMovie(t, db, id)
}
func creditCoverageUpserter(db *DB) *MovieUpserter { return creditUpserter(db) }
func requireTriggerFailure(t *testing.T, err error, msg string) {
	t.Helper()
	requireTriggerErr(t, err, msg)
}
