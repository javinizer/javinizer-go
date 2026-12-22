package database

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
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

func newDatabaseTestDB(t *testing.T) *DB {
	t.Helper()
	return openTestDB(t)
}

func newCreditTestDB(t *testing.T) *DB {
	t.Helper()
	return openTestDB(t)
}

func setupBaseRepoTestDB(t *testing.T) *DB {
	t.Helper()
	return openTestDB(t)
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

func failTrigger(t *testing.T, db *DB, name, event, table string, msg ...string) {
	t.Helper()
	reason := "injected database error"
	if len(msg) > 0 && msg[0] != "" {
		reason = msg[0]
	}
	mustExec(t, db, fmt.Sprintf("CREATE TRIGGER %s %s ON %s BEGIN SELECT RAISE(ABORT, '%s'); END", name, event, table, reason))
	t.Cleanup(func() { _ = db.DB.Exec("DROP TRIGGER IF EXISTS " + name).Error })
}

func injectTableErrorOnce(t *testing.T, db *DB, operation, table string, err error) {
	t.Helper()
	fired := false
	registerTableCallback(t, db, operation, table, func(tx *gorm.DB) {
		if !fired {
			fired = true
			_ = tx.AddError(err)
		}
	})
}

func registerTableCallback(t *testing.T, db *DB, operation, table string, fn func(*gorm.DB)) {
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
	switch operation {
	case "query":
		require.NoError(t, db.DB.Callback().Query().Before("gorm:query").Register(name, cb))
		t.Cleanup(func() { _ = db.DB.Callback().Query().Remove(name) })
	case "create":
		require.NoError(t, db.DB.Callback().Create().Before("gorm:create").Register(name, cb))
		t.Cleanup(func() { _ = db.DB.Callback().Create().Remove(name) })
	case "update":
		require.NoError(t, db.DB.Callback().Update().Before("gorm:update").Register(name, cb))
		t.Cleanup(func() { _ = db.DB.Callback().Update().Remove(name) })
	case "delete":
		require.NoError(t, db.DB.Callback().Delete().Before("gorm:delete").Register(name, cb))
		t.Cleanup(func() { _ = db.DB.Callback().Delete().Remove(name) })
	case "raw":
		require.NoError(t, db.DB.Callback().Raw().Before("gorm:raw").Register(name, cb))
		t.Cleanup(func() { _ = db.DB.Callback().Raw().Remove(name) })
	case "row":
		require.NoError(t, db.DB.Callback().Row().Before("gorm:row").Register(name, cb))
		t.Cleanup(func() { _ = db.DB.Callback().Row().Remove(name) })
	default:
		t.Fatalf("unsupported callback operation %q", operation)
	}
}

func injectTableError(t *testing.T, db *DB, operation, table string, err error) {
	t.Helper()
	registerTableCallback(t, db, operation, table, func(tx *gorm.DB) {
		_ = tx.AddError(err)
	})
}

func injectDatabaseCallbackError(t *testing.T, db *DB, operation, table string, occurrence int) {
	t.Helper()
	seen := 0
	registerTableCallback(t, db, operation, table, func(tx *gorm.DB) {
		seen++
		if seen == occurrence {
			_ = tx.AddError(errors.New("injected database error"))
		}
	})
}

func TestUpsertMovieCore(t *testing.T) {
	db := openTestDB(t)
	repo := NewMovieRepository(db)
	m1 := createTestMovie("IPX-GOUT-001")
	m1.Genres = []models.Genre{{Name: "Action"}}
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		if err := repo.upserter.ensureGenresExistTx(tx, m1.Genres); err != nil {
			return err
		}
		return upsertMovieCore(tx, db, m1, nil, []models.GenreTranslationData{{GenreIndex: 5, Language: "en", Name: "Out of Range", SourceName: "test"}}, nil)
	}))
	m2 := createTestMovie("IPX-AOUT-001")
	m2.Actresses = []models.Actress{{DMMID: 77010, JapaneseName: "Solo"}}
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		if err := repo.upserter.ensureActressesExistTx(tx, m2.Actresses); err != nil {
			return err
		}
		return upsertMovieCore(tx, db, m2, nil, nil, []models.ActressTranslationData{{ActressIndex: -1, Language: "en", DisplayName: "Negative Index", SourceName: "test"}})
	}))
	m3 := createTestMovie("IPX-ACOMPOSITE-001")
	m3.Actresses = []models.Actress{{FirstName: "Jane", LastName: "Doe", JapaneseName: "ジェーン"}}
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		if err := repo.upserter.ensureActressesExistTx(tx, m3.Actresses); err != nil {
			return err
		}
		return upsertMovieCore(tx, db, m3, nil, nil, []models.ActressTranslationData{{ActressIndex: 0, Language: "en", DisplayName: "Jane Doe (EN)", SourceName: "test"}})
	}))
	found, err := repo.FindByID(context.TODO(), "IPX-ACOMPOSITE-001")
	require.NoError(t, err)
	require.Len(t, found.Actresses, 1)
	assert.NotZero(t, found.Actresses[0].ID)
	trans, err := newActressTranslationRepository(db).FindAllByActress(context.TODO(), found.Actresses[0].ID)
	require.NoError(t, err)
	require.Len(t, trans, 1)
	assert.Equal(t, "Jane Doe (EN)", trans[0].DisplayName)
}
