package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestPR260ArtifactFenceRefusesInvalidAndMissingMoviesWithoutCallback(t *testing.T) {
	db := setupBaseRepoTestDB(t)
	fencer := artifactPublicationFencer(t, db)
	called := false
	callback := func(*models.Movie) error { called = true; return nil }
	for _, tc := range []struct {
		name, id string
		fn       func(*models.Movie) error
		want     error
	}{
		{"empty id", " ", callback, nil},
		{"nil callback", "missing", nil, nil},
		{"missing movie", "missing", callback, ErrNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := fencer.WithApplyArtifactPublicationFence(context.Background(), tc.id, 1, tc.fn)
			require.Error(t, err)
			if tc.want != nil {
				require.ErrorIs(t, err, tc.want)
			}
			require.False(t, called)
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, fencer.WithApplyArtifactPublicationFence(ctx, "missing", 1, callback), context.Canceled)
	require.False(t, called)
}

func TestPR260ArtifactFenceRejectsCallbackGenerationChangeAndKeepsDirty(t *testing.T) {
	db := setupBaseRepoTestDB(t)
	const id = "artifact-mutated-generation"
	seedArtifactPublicationMovie(t, db, id, 21, false)
	err := artifactPublicationFencer(t, db).WithApplyArtifactPublicationFence(context.Background(), id, 21, func(movie *models.Movie) error {
		movie.RenderGeneration++
		return nil
	})
	require.ErrorIs(t, err, ErrApplyPublicationStale)
	persisted := loadArtifactPublicationMovie(t, db, id)
	require.True(t, persisted.RenderDirty)
	require.Equal(t, int64(21), persisted.RenderGeneration)
}

func seedArtifactPublicationMovie(t *testing.T, db *DB, contentID string, generation int64, dirty bool) {
	t.Helper()
	require.NoError(t, db.Create(&models.Movie{
		ContentID:        contentID,
		ID:               contentID,
		Title:            "Artifact fence movie",
		RenderGeneration: generation,
		RenderDirty:      dirty,
	}).Error)
}

func loadArtifactPublicationMovie(t *testing.T, db *DB, contentID string) models.Movie {
	t.Helper()
	var movie models.Movie
	require.NoError(t, db.First(&movie, "content_id = ?", contentID).Error)
	return movie
}

func artifactPublicationFencer(t *testing.T, db *DB) ApplyArtifactPublicationFencer {
	t.Helper()
	fencer, ok := interface{}(NewMovieRepository(db)).(ApplyArtifactPublicationFencer)
	require.True(t, ok)
	return fencer
}

func TestApplyArtifactPublicationFence_StaleGenerationDoesNotCallback(t *testing.T) {
	db := setupBaseRepoTestDB(t)
	const contentID = "artifact-stale"
	seedArtifactPublicationMovie(t, db, contentID, 8, true)
	called := false
	err := artifactPublicationFencer(t, db).WithApplyArtifactPublicationFence(context.Background(), contentID, 7, func(*models.Movie) error {
		called = true
		return nil
	})
	require.ErrorIs(t, err, ErrApplyPublicationStale)
	assert.False(t, called)
}

func TestApplyArtifactPublicationFence_CleanAdmissionStaysDirtyOnFailure(t *testing.T) {
	db := setupBaseRepoTestDB(t)
	const contentID = "artifact-clean-admission"
	seedArtifactPublicationMovie(t, db, contentID, 10, false)
	callbackErr := errors.New("partial publication")
	err := artifactPublicationFencer(t, db).WithApplyArtifactPublicationFence(context.Background(), contentID, 10, func(*models.Movie) error {
		return callbackErr
	})
	require.ErrorIs(t, err, callbackErr)
	assert.True(t, loadArtifactPublicationMovie(t, db, contentID).RenderDirty)
}

func TestApplyPublicationFence_NeverClearsArtifactDirty(t *testing.T) {
	db := setupBaseRepoTestDB(t)
	const contentID = "result-fence-dirty"
	seedArtifactPublicationMovie(t, db, contentID, 12, true)
	repo := NewMovieRepository(db)
	fencer, ok := interface{}(repo).(ApplyPublicationFencer)
	require.True(t, ok)
	require.NoError(t, fencer.WithApplyPublicationFence(context.Background(), contentID, 12, func(movie *models.Movie) error {
		assert.True(t, movie.RenderDirty)
		return nil
	}))
	persisted := loadArtifactPublicationMovie(t, db, contentID)
	assert.True(t, persisted.RenderDirty)
	assert.Equal(t, int64(12), persisted.RenderGeneration)
}

func TestWithEditTxHandlesNilDB(t *testing.T) {
	var nilDB *DB
	err := nilDB.WithEditTx(context.Background(), func(u EditUnit) error { return nil })
	require.ErrorIs(t, err, gorm.ErrInvalidDB)
}

func TestBatchFileOperationEmbeddedCreateCancellationPreservesState(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewBatchFileOperationRepository(db)
	baseline := models.BatchFileOperation{
		BatchJobID: "cancel-baseline", OriginalPath: "/source/existing.mp4", NewPath: "/destination/existing.mp4",
	}
	require.NoError(t, repo.Create(t.Context(), &baseline))
	snapshot := func() []models.BatchFileOperation {
		t.Helper()
		var rows []models.BatchFileOperation
		require.NoError(t, db.WithContext(t.Context()).Order("id ASC").Find(&rows).Error)
		return rows
	}
	before := snapshot()
	require.Len(t, before, 1)
	proposed := models.BatchFileOperation{
		ID: 930072, BatchJobID: "cancel-proposal", OriginalPath: "/source/proposed.mp4", NewPath: "/destination/proposed.mp4",
	}
	callerBefore := proposed
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := repo.BaseRepository.Create(ctx, &proposed)
	require.ErrorIs(t, err, context.Canceled)
	require.EqualError(t, err, "create batch file operation 930072: context canceled")
	require.Equal(t, callerBefore, proposed)
	require.Equal(t, before, snapshot())
	missing, err := repo.FindByID(t.Context(), proposed.ID)
	require.ErrorIs(t, err, ErrNotFound)
	require.Nil(t, missing)
	recovery := models.BatchFileOperation{
		BatchJobID: "cancel-recovery", OriginalPath: "/source/recovered.mp4", NewPath: "/destination/recovered.mp4",
	}
	require.NoError(t, repo.Create(t.Context(), &recovery))
	require.Equal(t, models.OperationTypeMove, recovery.OperationType)
	require.Equal(t, models.RevertStatusApplied, recovery.RevertStatus)
	loaded, err := repo.FindByID(t.Context(), recovery.ID)
	require.NoError(t, err)
	require.Equal(t, recovery, *loaded)
	require.Equal(t, append(before, recovery), snapshot())
}

type previewOwnedRollbackDriver struct{ state *previewOwnedRollbackState }
type previewOwnedRollbackState struct {
	mu                         sync.Mutex
	transactionContext         context.Context
	entered, release, finished chan struct{}
	releaseOnce                sync.Once
	afterSetup, afterBegin     func()
	begins                     atomic.Int32
}

type previewOwnedRollbackConn struct {
	*sqlite3.SQLiteConn
	state *previewOwnedRollbackState
}

type previewOwnedRollbackTx struct {
	driver.Tx
	state *previewOwnedRollbackState
}

func (d previewOwnedRollbackDriver) Open(name string) (driver.Conn, error) {
	c, err := (&sqlite3.SQLiteDriver{}).Open(name)
	if err != nil {
		return nil, err
	}
	return &previewOwnedRollbackConn{c.(*sqlite3.SQLiteConn), d.state}, nil
}

func (c *previewOwnedRollbackConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.SQLiteConn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	c.state.mu.Lock()
	c.state.transactionContext = ctx
	c.state.mu.Unlock()
	c.state.begins.Add(1)
	if c.state.afterBegin != nil {
		c.state.afterBegin()
	}
	return &previewOwnedRollbackTx{tx, c.state}, nil
}

func (c *previewOwnedRollbackConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	result, err := c.SQLiteConn.ExecContext(ctx, query, args)
	if err == nil && query == "PRAGMA busy_timeout=50" && c.state.afterSetup != nil {
		c.state.afterSetup()
	}
	return result, err
}

func (tx *previewOwnedRollbackTx) Rollback() error {
	close(tx.state.entered)
	<-tx.state.release
	defer close(tx.state.finished)
	return tx.Tx.Rollback()
}

var previewOwnedRollbackSerial atomic.Uint64

func TestPreviewCancellationAtAdmissionBoundariesSkipsCallback(t *testing.T) {
	for _, phase := range []string{"after setup", "after begin"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			state := &previewOwnedRollbackState{entered: make(chan struct{}), release: make(chan struct{}), finished: make(chan struct{})}
			close(state.release)
			if phase == "after setup" {
				state.afterSetup = cancel
			} else {
				state.afterBegin = cancel
			}
			name := fmt.Sprintf("preview-admission-cancel-%d", previewOwnedRollbackSerial.Add(1))
			sql.Register(name, previewOwnedRollbackDriver{state})
			gdb, err := gorm.Open(sqlite.Dialector{DriverName: name, DSN: filepath.Join(t.TempDir(), "boundary.db") + "?_busy_timeout=4321"}, &gorm.Config{})
			require.NoError(t, err)
			db := &DB{DB: gdb}
			t.Cleanup(func() { _ = db.Close() })
			pool, err := gdb.DB()
			require.NoError(t, err)
			pool.SetMaxOpenConns(1)
			require.NoError(t, db.Exec("CREATE TABLE boundary_probe(id INTEGER PRIMARY KEY)").Error)
			err = db.WithPreviewTx(ctx, func(EditUnit) error { t.Error("canceled admission must not run callback"); return nil })
			require.ErrorIs(t, err, context.Canceled)
			if phase == "after setup" {
				require.Zero(t, state.begins.Load(), "do not start a transaction after observed cancellation")
			} else {
				require.Equal(t, int32(1), state.begins.Load())
				select {
				case <-state.finished:
				default:
					t.Fatal("admitted transaction must finish rollback before return")
				}
			}
			var busy int
			require.NoError(t, db.Raw("PRAGMA busy_timeout").Scan(&busy).Error)
			require.Equal(t, 4321, busy)
			require.NoError(t, db.Exec("INSERT INTO boundary_probe VALUES(1)").Error)
			var count int64
			require.NoError(t, db.Table("boundary_probe").Count(&count).Error)
			require.Equal(t, int64(1), count)
		})
	}
}

type previewConnectionSetupFaultDriver struct{ armed *atomic.Bool }
type previewConnectionSetupFaultConn struct {
	*sqlite3.SQLiteConn
	armed *atomic.Bool
}

func (d previewConnectionSetupFaultDriver) Open(name string) (driver.Conn, error) {
	c, err := (&sqlite3.SQLiteDriver{}).Open(name)
	if err != nil {
		return nil, err
	}
	return &previewConnectionSetupFaultConn{c.(*sqlite3.SQLiteConn), d.armed}, nil
}

func (c *previewConnectionSetupFaultConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	result, err := c.SQLiteConn.ExecContext(ctx, q, args)
	if err == nil && q == "PRAGMA busy_timeout=50" && c.armed.CompareAndSwap(true, false) {
		return nil, errors.New("injected post-apply setup failure")
	}
	return result, err
}

var previewConnectionSetupFaultSerial atomic.Uint64

func newPreviewProbeDB(t *testing.T) *DB {
	t.Helper()
	db, err := New(&Config{DSN: filepath.Join(t.TempDir(), "preview.db"), LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.Exec("CREATE TABLE preview_probe (id INTEGER PRIMARY KEY, value TEXT)").Error)
	return db
}

type previewInvalidPool struct{ gorm.ConnPool }

func TestPreviewTxRejectsUnavailableTransactions(t *testing.T) {
	fn := func(EditUnit) error { t.Fatal("callback must not run"); return nil }
	var absent *DB
	require.ErrorIs(t, absent.WithPreviewTx(t.Context(), fn), gorm.ErrInvalidDB)
	db := newPreviewProbeDB(t)
	broken := db.WithContext(t.Context())
	broken.Statement.ConnPool = previewInvalidPool{}
	require.ErrorIs(t, (&DB{DB: broken}).WithPreviewTx(t.Context(), fn), gorm.ErrInvalidDB)
	tx := db.Begin()
	require.NoError(t, tx.Error)
	require.ErrorIs(t, (&DB{DB: tx}).WithPreviewTx(t.Context(), fn), gorm.ErrInvalidDB)
	require.NoError(t, tx.Rollback().Error)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, db.WithPreviewTx(ctx, fn), context.Canceled)
	pool, err := db.DB.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	conn, err := pool.Conn(t.Context())
	require.NoError(t, err)
	require.NoError(t, conn.Raw(func(c any) error {
		c.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, a, _, _ string) int {
			if op == sqlite3.SQLITE_TRANSACTION && a == "BEGIN" {
				return sqlite3.SQLITE_DENY
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	}))
	require.NoError(t, conn.Close())
	require.Error(t, db.WithPreviewTx(t.Context(), fn))
}

type previewCloseFaultDriver struct{ closes *atomic.Int32 }
type previewCloseFaultConn struct {
	*sqlite3.SQLiteConn
	closes *atomic.Int32
}

func (d previewCloseFaultDriver) Open(name string) (driver.Conn, error) {
	c, err := (&sqlite3.SQLiteDriver{}).Open(name)
	if err != nil {
		return nil, err
	}
	return &previewCloseFaultConn{SQLiteConn: c.(*sqlite3.SQLiteConn), closes: d.closes}, nil
}

func (c *previewCloseFaultConn) Close() error {
	c.closes.Add(1)
	_ = c.SQLiteConn.Close()
	return errors.New("injected close failure after physical close")
}

var previewDriverCounter atomic.Uint64

func TestPreviewTxRollbackFailureDiscardsDirtyConnection(t *testing.T) {
	for _, closeFault := range []bool{false, true} {
		t.Run(fmt.Sprint("close-fault=", closeFault), func(t *testing.T) {
			var closes atomic.Int32
			path := filepath.Join(t.TempDir(), "rollback.db")
			dialector := sqlite.Open(path)
			if closeFault {
				name := fmt.Sprintf("preview-close-fault-%d", previewDriverCounter.Add(1))
				sql.Register(name, previewCloseFaultDriver{closes: &closes})
				dialector = sqlite.Dialector{DriverName: name, DSN: path}
			}
			gdb, err := gorm.Open(dialector, &gorm.Config{})
			require.NoError(t, err)
			db := &DB{DB: gdb}
			t.Cleanup(func() { _ = db.Close() })
			require.NoError(t, db.Exec("CREATE TABLE preview_probe (id INTEGER PRIMARY KEY, value TEXT)").Error)
			pool, err := gdb.DB()
			require.NoError(t, err)
			pool.SetMaxOpenConns(1)
			conn, err := pool.Conn(t.Context())
			require.NoError(t, err)
			require.NoError(t, conn.Raw(func(c any) error {
				var sqliteConn *sqlite3.SQLiteConn
				if closeFault {
					sqliteConn = c.(*previewCloseFaultConn).SQLiteConn
				} else {
					sqliteConn = c.(*sqlite3.SQLiteConn)
				}
				sqliteConn.RegisterAuthorizer(func(op int, a, _, _ string) int {
					if op == sqlite3.SQLITE_TRANSACTION && a == "ROLLBACK" {
						return sqlite3.SQLITE_DENY
					}
					return sqlite3.SQLITE_OK
				})
				return nil
			}))
			require.NoError(t, conn.Close())
			callbackErr := errors.New("preview callback failed")
			err = db.WithPreviewTx(t.Context(), func(u EditUnit) error {
				require.NoError(t, u.Movies.(*MovieRepository).GetDB().Exec("INSERT INTO preview_probe VALUES (1, 'tentative')").Error)
				return callbackErr
			})
			require.ErrorContains(t, err, "rollback movie preview")
			require.ErrorIs(t, err, callbackErr, "cleanup must retain the original callback error")
			require.NotErrorIs(t, err, sql.ErrConnDone, "closing an already discarded connection is expected")
			if closeFault {
				require.Equal(t, int32(1), closes.Load())
			}
			require.NoError(t, db.Exec("INSERT INTO preview_probe VALUES (2, 'later real write')").Error)
			var ids []int
			require.NoError(t, db.Table("preview_probe").Order("id").Pluck("id", &ids).Error)
			require.Equal(t, []int{2}, ids, "later writes must never commit the rejected preview")
		})
	}
}

func TestPreviewTxRestoresOrDiscardsConnectionSettings(t *testing.T) {
	for _, mode := range []string{"success", "read error", "setup error", "restore error"} {
		t.Run(mode, func(t *testing.T) {
			db := newPreviewProbeDB(t)
			pool, err := db.DB.DB()
			require.NoError(t, err)
			pool.SetMaxOpenConns(1)
			conn, err := pool.Conn(t.Context())
			require.NoError(t, err)
			var original int
			require.NoError(t, conn.QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&original))
			var callbackFinished atomic.Bool
			require.NoError(t, conn.Raw(func(c any) error {
				c.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, a, b, _ string) int {
					if op == sqlite3.SQLITE_PRAGMA && a == "busy_timeout" {
						if (mode == "read error" && b == "") || (mode == "setup error" && b == "50") || (mode == "restore error" && callbackFinished.Load()) {
							return sqlite3.SQLITE_DENY
						}
					}
					return sqlite3.SQLITE_OK
				})
				return nil
			}))
			require.NoError(t, conn.Close())
			err = db.WithPreviewTx(t.Context(), func(u EditUnit) error {
				if mode == "read error" || mode == "setup error" {
					t.Fatal("setup failure must not run the callback")
				}
				var timeout int
				require.NoError(t, u.Movies.(*MovieRepository).GetDB().Raw("PRAGMA busy_timeout").Scan(&timeout).Error)
				require.Equal(t, 50, timeout)
				callbackFinished.Store(true)
				return u.Movies.(*MovieRepository).GetDB().Exec("INSERT INTO preview_probe VALUES (1, 'tentative')").Error
			})
			if mode == "success" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			if mode == "read error" {
				conn, err := pool.Conn(t.Context())
				require.NoError(t, err)
				require.NoError(t, conn.Raw(func(c any) error { c.(*sqlite3.SQLiteConn).RegisterAuthorizer(nil); return nil }))
				require.NoError(t, conn.Close())
			}
			var timeout int
			require.NoError(t, db.Raw("PRAGMA busy_timeout").Scan(&timeout).Error)
			require.Equal(t, original, timeout)
			require.NoError(t, db.Exec("INSERT INTO preview_probe VALUES (2, 'real')").Error)
			var ids []int
			require.NoError(t, db.Table("preview_probe").Order("id").Pluck("id", &ids).Error)
			require.Equal(t, []int{2}, ids)
		})
	}
}
