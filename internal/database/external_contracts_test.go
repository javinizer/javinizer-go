package database_test

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openExternalCatalogDB(t *testing.T, name string) (*database.DB, *sql.DB, *gorm.DB) {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), name), LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	pool, err := db.DB.DB()
	require.NoError(t, err)
	return db, pool, db.DB
}

func openTranslatedFacade(t *testing.T, db *database.DB, pool *sql.DB, l logger.Interface) *gorm.DB {
	t.Helper()
	if l == nil {
		l = db.Config.Logger
	}
	facade, err := gorm.Open(sqlite.Dialector{Conn: pool}, &gorm.Config{TranslateError: true, Logger: l, NowFunc: db.Config.NowFunc})
	require.NoError(t, err)
	require.NotSame(t, db.Config, facade.Config)
	require.True(t, facade.Config.TranslateError)
	return facade
}

type stubActressAliasRepo struct {
	database.ActressAliasRepositoryInterface
	findByAlias func(context.Context, string) (*models.ActressAlias, error)
	create      func(context.Context, *models.ActressAlias) error
}

func (r *stubActressAliasRepo) FindByAliasName(ctx context.Context, name string) (*models.ActressAlias, error) {
	return r.findByAlias(ctx, name)
}

func (r *stubActressAliasRepo) Create(ctx context.Context, alias *models.ActressAlias) error {
	return r.create(ctx, alias)
}

func TestSeedDefaultActressAliases_ErrorPaths(t *testing.T) {
	var seen []string
	var created int
	repo := &stubActressAliasRepo{
		findByAlias: func(_ context.Context, name string) (*models.ActressAlias, error) {
			seen = append(seen, name)
			switch name {
			case "堤セリナ":
				return nil, errors.New("db down")
			case "与田さくら":
				return nil, database.ErrNotFound
			default:
				return nil, nil
			}
		},
		create: func(_ context.Context, _ *models.ActressAlias) error {
			created++
			return errors.New("create failed")
		},
	}
	database.SeedDefaultActressAliases(context.Background(), repo)
	assert.Equal(t, []string{"青木桃", "朝日芹奈", "堤セリナ", "与田さくら", "広瀬みつき"}, seen)
	assert.Equal(t, 1, created)
}

func TestActressEmbeddedBaseRepositoryOwnsFreshEntityQueries(t *testing.T) {
	db, _, _ := openExternalCatalogDB(t, "base.db")
	repo := database.NewActressRepository(db)
	base := repo.BaseRepository
	count, err := base.Count(t.Context())
	require.NoError(t, err)
	require.Zero(t, count)
	actor := models.Actress{JapaneseName: "基本契約", Verified: true, Origin: database.ActressOriginUser}
	require.NoError(t, repo.Create(t.Context(), &actor))
	before, err := repo.FindByID(t.Context(), actor.ID)
	require.NoError(t, err)
	count, err = base.Count(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = base.Count(cancelled)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, base.Delete(cancelled, actor.ID), context.Canceled)
	require.ErrorIs(t, base.Create(cancelled, &models.Actress{JapaneseName: "Not stored"}), context.Canceled)
	after, err := repo.FindByID(t.Context(), actor.ID)
	require.NoError(t, err)
	require.Equal(t, before, after)
	count, err = base.Count(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	require.NoError(t, repo.Delete(t.Context(), actor.ID))
	count, err = base.Count(t.Context())
	require.NoError(t, err)
	require.Zero(t, count)
	_, err = repo.FindByID(t.Context(), actor.ID)
	require.True(t, database.IsNotFound(err))
}

func TestDBCloseRejectsBorrowedConnectionWithoutDisposingOwner(t *testing.T) {
	db, pool, _ := openExternalCatalogDB(t, "owner.db")
	require.NoError(t, db.Exec("CREATE TABLE connection_probe (id INTEGER PRIMARY KEY, value TEXT NOT NULL)").Error)
	require.NoError(t, db.Connection(func(conn *gorm.DB) error {
		borrowed := &database.DB{DB: conn}
		require.ErrorIs(t, borrowed.Close(), gorm.ErrInvalidDB)
		return borrowed.Exec("INSERT INTO connection_probe VALUES (1, 'still borrowed')").Error
	}))
	require.NoError(t, db.Exec("INSERT INTO connection_probe VALUES (2, 'still owned')").Error)
	var values []string
	require.NoError(t, db.Table("connection_probe").Order("id").Pluck("value", &values).Error)
	require.Equal(t, []string{"still borrowed", "still owned"}, values)
	require.NoError(t, pool.PingContext(t.Context()))
}

func TestFileURIConnectionSettingsAndPersistence(t *testing.T) {
	for _, tc := range []struct {
		name, query, journal string
		busy                 int
	}{
		{"defaults_without_query", "", "wal", 5000},
		{"explicit_settings", "?_journal_mode=DELETE&_busy_timeout=1234", "delete", 1234},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "owned database.sqlite")
			dsn := "file:" + (&url.URL{Path: filepath.ToSlash(path)}).EscapedPath() + tc.query
			open := func() *database.DB {
				db, err := database.New(&database.Config{Type: "sqlite", DSN: dsn})
				require.NoError(t, err)
				sqlDB, err := db.DB.DB()
				require.NoError(t, err)
				sqlDB.SetMaxOpenConns(1)
				sqlDB.SetMaxIdleConns(1)
				t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
				var journal string
				var busy int
				require.NoError(t, db.Raw("PRAGMA journal_mode").Scan(&journal).Error)
				require.NoError(t, db.Raw("PRAGMA busy_timeout").Scan(&busy).Error)
				require.Equal(t, tc.journal, journal)
				require.Equal(t, tc.busy, busy)
				return db
			}
			db := open()
			require.NoError(t, db.Exec("CREATE TABLE uri_contract (id INTEGER PRIMARY KEY, value TEXT NOT NULL)").Error)
			require.NoError(t, db.Exec("INSERT INTO uri_contract (id, value) VALUES (1, 'persisted fixture')").Error)
			require.NoError(t, db.Close())
			info, err := os.Stat(path)
			require.NoError(t, err)
			require.True(t, info.Mode().IsRegular())
			reopened := open()
			var value string
			require.NoError(t, reopened.Raw("SELECT value FROM uri_contract WHERE id = 1").Scan(&value).Error)
			require.Equal(t, "persisted fixture", value)
			require.NoError(t, reopened.Close())
			entries, err := os.ReadDir(filepath.Dir(path))
			require.NoError(t, err)
			require.Len(t, entries, 1)
			require.Equal(t, filepath.Base(path), entries[0].Name())
		})
	}
}

func TestMovieGenreCollisionRollsBackWithTranslatedErrors(t *testing.T) {
	db, pool, _ := openExternalCatalogDB(t, "catalog.db")
	originalConfig := db.Config
	require.False(t, originalConfig.TranslateError)
	translated := database.NewMovieRepository(&database.DB{DB: openTranslatedFacade(t, db, pool, nil)})
	ordinary := database.NewMovieRepository(db)
	existing, err := db.Repositories().GenreRepo.FindOrCreate(t.Context(), "Existing owner")
	require.NoError(t, err)
	_, err = ordinary.UpsertWithTranslations(t.Context(), &models.Movie{ContentID: "retained", ID: "RETAINED-001", Title: "Retained", Genres: []models.Genre{*existing}}, nil, nil)
	require.NoError(t, err)
	snapshot := func() map[string][]map[string]any {
		t.Helper()
		out := make(map[string][]map[string]any)
		for _, table := range []string{"movies", "genres", "movie_genres", "actresses", "movie_actresses", "movie_credits", "movie_translations", "genre_translations", "actress_translations"} {
			var rows []map[string]any
			require.NoError(t, db.WithContext(t.Context()).Table(table).Order("rowid").Find(&rows).Error)
			out[table] = rows
		}
		return out
	}
	before := snapshot()
	proposed := &models.Movie{ContentID: "collision", ID: "COLLISION-001", Title: "Proposed", Genres: []models.Genre{{Name: "Created before collision"}, {ID: existing.ID, Name: "Different identity"}}}
	result, err := translated.UpsertWithTranslations(t.Context(), proposed, nil, nil)
	require.Nil(t, result)
	require.ErrorIs(t, err, gorm.ErrDuplicatedKey)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	require.EqualError(t, err, "ensure genres for movie collision: create duplicate key, then reload also failed: create=duplicated key not allowed, reload=record not found")
	require.NotZero(t, proposed.Genres[0].ID)
	require.NotEqual(t, existing.ID, proposed.Genres[0].ID)
	require.Equal(t, before, snapshot())
	require.Same(t, originalConfig, db.Config)
	require.False(t, db.Config.TranslateError)
	retry := &models.Movie{ContentID: "collision", ID: "COLLISION-001", Title: "Proposed", Genres: []models.Genre{{Name: "Created before collision"}, {Name: "Different identity"}}}
	recovered, err := translated.UpsertWithTranslations(t.Context(), retry, nil, nil)
	require.NoError(t, err)
	require.Len(t, recovered.Genres, 2)
	for _, g := range recovered.Genres {
		require.NotEqual(t, existing.ID, g.ID)
	}
	loaded, err := ordinary.FindByContentID(t.Context(), "collision")
	require.NoError(t, err)
	require.ElementsMatch(t, recovered.Genres, loaded.Genres)
	retained, err := ordinary.FindByContentID(t.Context(), "retained")
	require.NoError(t, err)
	require.Equal(t, []models.Genre{*existing}, retained.Genres)
	require.NoError(t, pool.PingContext(t.Context()))
}

func TestMovieRepeatedNewGenreResolvesOneDurableIdentity(t *testing.T) {
	db, pool, _ := openExternalCatalogDB(t, "catalog.db")
	originalConfig := db.Config
	require.False(t, originalConfig.TranslateError)
	repo := database.NewMovieRepository(&database.DB{DB: openTranslatedFacade(t, db, pool, nil)})
	ordinary := database.NewMovieRepository(db)
	existing, err := db.Repositories().GenreRepo.FindOrCreate(t.Context(), "Unrelated existing genre")
	require.NoError(t, err)
	names := []string{"New repeated genre", "New repeated genre", "New distinct genre"}
	request := func() *models.Movie {
		m := &models.Movie{ContentID: "same-request-genres", ID: "GENRE-001", Title: "Repeated genres"}
		for _, n := range names {
			m.Genres = append(m.Genres, models.Genre{Name: n})
		}
		return m
	}
	movie := request()
	saved, err := repo.UpsertWithTranslations(t.Context(), movie, nil, nil)
	require.NoError(t, err)
	require.Len(t, movie.Genres, 3)
	require.Equal(t, movie.Genres[0], movie.Genres[1])
	require.NotEqual(t, movie.Genres[0].ID, movie.Genres[2].ID)
	require.NotEqual(t, existing.ID, movie.Genres[0].ID)
	expected := []models.Genre{movie.Genres[0], movie.Genres[2]}
	require.ElementsMatch(t, expected, saved.Genres)
	assertDurable := func() {
		t.Helper()
		loaded, err := ordinary.FindByContentID(t.Context(), movie.ContentID)
		require.NoError(t, err)
		require.ElementsMatch(t, expected, loaded.Genres)
		all, err := db.Repositories().GenreRepo.List(t.Context())
		require.NoError(t, err)
		require.ElementsMatch(t, append([]models.Genre{*existing}, expected...), all)
		require.Same(t, originalConfig, db.Config)
		require.False(t, db.Config.TranslateError)
	}
	assertDurable()
	replay := request()
	again, err := repo.UpsertWithTranslations(t.Context(), replay, nil, nil)
	require.NoError(t, err)
	require.ElementsMatch(t, expected, again.Genres)
	require.Equal(t, movie.Genres, replay.Genres)
	assertDurable()
	require.NoError(t, pool.PingContext(t.Context()))
}

type cancelRejectedMovieInsert struct {
	logger.Interface
	cancel     context.CancelFunc
	duplicates atomic.Int32
}

func (l *cancelRejectedMovieInsert) Trace(ctx context.Context, begin time.Time, query func() (string, int64), err error) {
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		if stmt, _ := query(); strings.HasPrefix(stmt, "INSERT INTO `movies`") {
			l.duplicates.Add(1)
			l.cancel()
		}
	}
	l.Interface.Trace(ctx, begin, query, err)
}

func TestMovieDuplicateRecoveryCancellationPreservesExistingPolicyWinner(t *testing.T) {
	db, pool, _ := openExternalCatalogDB(t, "policy.db")
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	owner := database.NewMovieRepository(db)
	_, err := owner.Upsert(ctx, &models.Movie{ID: "WIN-001", ContentID: "winner001", Title: "Policy-owned title", Genres: []models.Genre{{Name: "Preserved genre"}}})
	require.NoError(t, err)
	before, err := owner.FindByID(ctx, "WIN-001")
	require.NoError(t, err)
	require.NoError(t, db.Exec("CREATE UNIQUE INDEX contract_movie_title_policy ON movies(title)").Error)
	var native sqlite3.Error
	require.ErrorAs(t, db.WithContext(ctx).Create(&models.Movie{ID: "PROBE-001", ContentID: "probe001", Title: before.Title}).Error, &native)
	require.Equal(t, sqlite3.ErrConstraintUnique, native.ExtendedCode)
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	observer := &cancelRejectedMovieInsert{Interface: db.Config.Logger, cancel: cancel}
	pool.SetMaxOpenConns(1)
	caller := database.NewMovieRepository(&database.DB{DB: openTranslatedFacade(t, db, pool, observer)})
	result, err := caller.Upsert(request, &models.Movie{ID: "NEW-001", ContentID: "new001", Title: before.Title, Genres: []models.Genre{{Name: "Rejected genre"}}})
	require.Nil(t, result)
	require.ErrorContains(t, err, "find duplicate")
	require.True(t, errors.Is(err, context.Canceled) || errors.Is(err, sql.ErrTxDone), "unexpected: %v", err)
	require.EqualValues(t, 1, observer.duplicates.Load())
	after, err := owner.FindByID(ctx, "WIN-001")
	require.NoError(t, err)
	require.Equal(t, before, after)
	_, err = owner.FindByID(ctx, "NEW-001")
	require.True(t, database.IsNotFound(err))
	var rejected int64
	require.NoError(t, db.WithContext(ctx).Model(&models.Genre{}).Where("name = ?", "Rejected genre").Count(&rejected).Error)
	require.Zero(t, rejected)
	saved, err := caller.Upsert(ctx, &models.Movie{ID: "NEW-001", ContentID: "new001", Title: "Allowed distinct title", Genres: []models.Genre{{Name: "Recovered genre"}}})
	require.NoError(t, err)
	require.Equal(t, "new001", saved.ContentID)
	require.Len(t, saved.Genres, 1)
	after, err = owner.FindByID(ctx, "WIN-001")
	require.NoError(t, err)
	require.Equal(t, before, after)
}
