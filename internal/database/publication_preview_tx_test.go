package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

func TestPR260ResultFenceCallbackErrorPreservesDirtyAndRollback(t *testing.T) {
	db := setupBaseRepoTestDB(t)
	const id = "result-callback-rollback"
	seedArtifactPublicationMovie(t, db, id, 23, true)
	repo := NewMovieRepository(db)
	sentinel := errors.New("publication failed")
	err := repo.WithApplyPublicationFence(context.Background(), id, 23, func(movie *models.Movie) error {
		require.Equal(t, int64(23), movie.RenderGeneration)
		movie.Title = "uncommitted"
		return sentinel
	})
	require.ErrorIs(t, err, sentinel)
	persisted := loadArtifactPublicationMovie(t, db, id)
	require.True(t, persisted.RenderDirty)
	require.Equal(t, "Artifact fence movie", persisted.Title)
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

func TestApplyArtifactPublicationFence_OpenCollisionBlocksCallback(t *testing.T) {
	db := setupBaseRepoTestDB(t)
	const contentID = "artifact-collision"
	seedArtifactPublicationMovie(t, db, contentID, 3, true)
	actress := models.Actress{FirstName: "Artifact", Verified: true}
	require.NoError(t, db.Create(&actress).Error)
	credit := models.MovieCredit{MovieContentID: contentID, ActressID: actress.ID}
	require.NoError(t, db.Create(&credit).Error)
	require.NoError(t, db.Create(&models.CreditCollision{
		CreditID:       credit.ID,
		MovieContentID: contentID,
		Field:          models.CreditFieldCreditedName,
		Status:         models.CollisionStatusOpen,
		ReportedValue:  "reported",
		CanonicalValue: "canonical",
	}).Error)
	called := false
	err := artifactPublicationFencer(t, db).WithApplyArtifactPublicationFence(context.Background(), contentID, 3, func(*models.Movie) error {
		called = true
		return nil
	})
	require.ErrorIs(t, err, ErrApplyArtifactPublicationBlocked)
	assert.False(t, called)
}

func TestApplyArtifactPublicationFence_SuccessClearsDirtyRetainsGeneration(t *testing.T) {
	db := setupBaseRepoTestDB(t)
	const contentID = "artifact-success"
	seedArtifactPublicationMovie(t, db, contentID, 11, true)
	called := false
	err := artifactPublicationFencer(t, db).WithApplyArtifactPublicationFence(context.Background(), contentID, 11, func(movie *models.Movie) error {
		called = true
		assert.Equal(t, int64(11), movie.RenderGeneration)
		return nil
	})
	require.NoError(t, err)
	assert.True(t, called)
	persisted := loadArtifactPublicationMovie(t, db, contentID)
	assert.False(t, persisted.RenderDirty)
	assert.Equal(t, int64(11), persisted.RenderGeneration)
}

func TestApplyArtifactPublicationFence_CallbackErrorLeavesDirty(t *testing.T) {
	db := setupBaseRepoTestDB(t)
	const contentID = "artifact-callback-error"
	seedArtifactPublicationMovie(t, db, contentID, 5, true)
	callbackErr := errors.New("publication failed")
	err := artifactPublicationFencer(t, db).WithApplyArtifactPublicationFence(context.Background(), contentID, 5, func(*models.Movie) error {
		return callbackErr
	})
	require.ErrorIs(t, err, callbackErr)
	persisted := loadArtifactPublicationMovie(t, db, contentID)
	assert.True(t, persisted.RenderDirty)
	assert.Equal(t, int64(5), persisted.RenderGeneration)
}

func TestApplyArtifactPublicationFence_CancelledContextReleasesWriter(t *testing.T) {
	db := setupBaseRepoTestDB(t)
	const contentID = "artifact-cancelled"
	seedArtifactPublicationMovie(t, db, contentID, 6, true)
	ctx, cancel := context.WithCancel(context.Background())
	err := artifactPublicationFencer(t, db).WithApplyArtifactPublicationFence(ctx, contentID, 6, func(*models.Movie) error {
		cancel()
		return nil
	})
	require.ErrorIs(t, err, context.Canceled)
	assert.True(t, loadArtifactPublicationMovie(t, db, contentID).RenderDirty)
	require.NoError(t, artifactPublicationFencer(t, db).WithApplyArtifactPublicationFence(context.Background(), contentID, 6, func(*models.Movie) error {
		return nil
	}))
	assert.False(t, loadArtifactPublicationMovie(t, db, contentID).RenderDirty)
}

func TestApplyArtifactPublicationFence_SameGenerationRerenderSucceeds(t *testing.T) {
	db := setupBaseRepoTestDB(t)
	const contentID = "artifact-rerender"
	seedArtifactPublicationMovie(t, db, contentID, 9, true)
	calls := 0
	fencer := artifactPublicationFencer(t, db)
	publish := func(*models.Movie) error {
		calls++
		return nil
	}
	require.NoError(t, fencer.WithApplyArtifactPublicationFence(context.Background(), contentID, 9, publish))
	require.NoError(t, fencer.WithApplyArtifactPublicationFence(context.Background(), contentID, 9, publish))
	assert.Equal(t, 2, calls)
	assert.False(t, loadArtifactPublicationMovie(t, db, contentID).RenderDirty)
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

func TestApplyArtifactPublicationFenceAllowsDurableJournalWrites(t *testing.T) {
	db := setupBaseRepoTestDB(t)
	seedArtifactPublicationMovie(t, db, "journal-fence", 1, true)
	op := models.BatchFileOperation{BatchJobID: "fence-op", MovieID: "journal-fence", OperationType: models.OperationTypeCopy}
	require.NoError(t, db.Create(&op).Error)
	repo := NewBatchFileOperationRepository(db)

	err := artifactPublicationFencer(t, db).WithApplyArtifactPublicationFence(t.Context(), "journal-fence", 1, func(*models.Movie) error {
		return repo.UpdateJournalInTx(t.Context(), op.ID, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
			return models.GeneratedFilesJSON{Delete: []string{"created"}}, true, nil
		})
	})
	require.NoError(t, err)

	var got models.BatchFileOperation
	require.NoError(t, db.First(&got, op.ID).Error)
	ledger, err := models.ParseGeneratedFiles(got.GeneratedFiles)
	require.NoError(t, err)
	require.Equal(t, []string{"created"}, ledger.Delete)
}

func TestWithEditTxHandlesNilDB(t *testing.T) {
	var nilDB *DB
	err := nilDB.WithEditTx(context.Background(), func(u EditUnit) error { return nil })
	require.ErrorIs(t, err, gorm.ErrInvalidDB)
}

// These tests exercise cancellation diagnostics on the exposed embedded API,
// not production delegation. A pre-cancelled context must prevent any write;
// successful writes use concrete repositories and their domain invariants.
func TestActressEmbeddedCreateCancellationPreservesState(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	baseline := models.Actress{FirstName: "Existing", LastName: "Owner"}
	require.NoError(t, repo.Create(t.Context(), &baseline))
	snapshot := func() []models.Actress {
		t.Helper()
		var rows []models.Actress
		require.NoError(t, db.WithContext(t.Context()).Order("id ASC").Find(&rows).Error)
		return rows
	}
	before := snapshot()
	require.Len(t, before, 1)
	proposed := models.Actress{ID: 930071, FirstName: "Cancelled", LastName: "Proposal"}
	callerBefore := proposed
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := repo.BaseRepository.Create(ctx, &proposed)
	require.ErrorIs(t, err, context.Canceled)
	require.EqualError(t, err, "create actress 930071: context canceled")
	require.Equal(t, callerBefore, proposed)
	require.Equal(t, before, snapshot())
	missing, err := repo.FindByID(t.Context(), proposed.ID)
	require.ErrorIs(t, err, ErrNotFound)
	require.Nil(t, missing)

	// Recovery deliberately uses concrete Create, never a generic success path.
	recovery := models.Actress{FirstName: "Recovered", LastName: "Owner"}
	require.NoError(t, repo.Create(t.Context(), &recovery))
	require.True(t, recovery.Verified)
	require.Equal(t, ActressOriginUser, recovery.Origin)
	loaded, err := repo.FindByID(t.Context(), recovery.ID)
	require.NoError(t, err)
	require.Equal(t, recovery, *loaded)
	require.Equal(t, append(before, recovery), snapshot())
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

	// Concrete Create retains the atomic prune fence and default handling.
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

func seedLiveCollisionFenceFixture(t *testing.T, db *DB, contentID string, field string) (models.MovieCredit, models.CreditCollision) {
	t.Helper()
	seedArtifactPublicationMovie(t, db, contentID, 1, true)
	actress := models.Actress{FirstName: "Fence", LastName: "Actress", Verified: true, Origin: "user"}
	require.NoError(t, db.Create(&actress).Error)
	credit := models.MovieCredit{MovieContentID: contentID, ActressID: actress.ID, CreditedName: "Reported Fence", Origin: string(models.CreditOriginScrape)}
	require.NoError(t, db.Create(&credit).Error)
	collision := models.CreditCollision{
		CreditID:       credit.ID,
		MovieContentID: contentID,
		Field:          field,
		ReportedValue:  "Reported Fence",
		CanonicalValue: "Actress Fence",
		Status:         models.CollisionStatusOpen,
		Occurrences:    1,
	}
	require.NoError(t, db.Create(&collision).Error)
	return credit, collision
}

func assertArtifactFenceResult(t *testing.T, db *DB, contentID string, wantBlocked bool) {
	t.Helper()
	var movie models.Movie
	require.NoError(t, db.Select("render_generation").First(&movie, "content_id = ?", contentID).Error)
	called := false
	err := NewMovieRepository(db).WithApplyArtifactPublicationFence(t.Context(), contentID, movie.RenderGeneration, func(*models.Movie) error {
		called = true
		return nil
	})
	if wantBlocked {
		require.ErrorIs(t, err, ErrApplyArtifactPublicationBlocked)
		require.False(t, called)
		return
	}
	require.NoError(t, err)
	require.True(t, called)
}

func TestPR260ArtifactPublicationFenceUsesLiveCollisionAttachment(t *testing.T) {
	t.Run("detached open collision is inert", func(t *testing.T) {
		db := setupBaseRepoTestDB(t)
		seedArtifactPublicationMovie(t, db, "detached", 1, true)
		require.NoError(t, db.Create(&models.CreditCollision{CreditID: 999999, MovieContentID: "detached", Field: models.CreditFieldIdentityLink, Status: models.CollisionStatusOpen}).Error)
		assertArtifactFenceResult(t, db, "detached", false)
	})

	for _, field := range []string{models.CreditFieldIdentityLink, models.CreditFieldCreditedName, models.CreditFieldReportedThumb} {
		t.Run("active attached "+field+" blocks", func(t *testing.T) {
			db := setupBaseRepoTestDB(t)
			seedLiveCollisionFenceFixture(t, db, "active-"+field, field)
			assertArtifactFenceResult(t, db, "active-"+field, true)
		})
	}

	t.Run("repository suppression is reversible without closing evidence", func(t *testing.T) {
		db := setupBaseRepoTestDB(t)
		credit, collision := seedLiveCollisionFenceFixture(t, db, "repository-suppression", models.CreditFieldCreditedName)
		repo := NewMovieCreditRepository(db)
		require.NoError(t, repo.UpdateSuppressed(t.Context(), credit.ID, true))
		assertArtifactFenceResult(t, db, credit.MovieContentID, false)
		require.NoError(t, repo.UpdateSuppressed(t.Context(), credit.ID, false))
		var stored models.CreditCollision
		require.NoError(t, db.First(&stored, collision.ID).Error)
		require.Equal(t, models.CollisionStatusOpen, stored.Status)
		assertArtifactFenceResult(t, db, credit.MovieContentID, true)
	})

	t.Run("moved credit gates only its current movie", func(t *testing.T) {
		db := setupBaseRepoTestDB(t)
		credit, _ := seedLiveCollisionFenceFixture(t, db, "move-old", models.CreditFieldCreditedName)
		seedArtifactPublicationMovie(t, db, "move-current", 1, true)
		require.NoError(t, db.Model(&models.MovieCredit{}).Where("id = ?", credit.ID).Update("movie_content_id", "move-current").Error)
		assertArtifactFenceResult(t, db, "move-old", false)
		assertArtifactFenceResult(t, db, "move-current", true)
	})

	t.Run("resolved suppression evidence is inert", func(t *testing.T) {
		db := setupBaseRepoTestDB(t)
		_, collision := seedLiveCollisionFenceFixture(t, db, "resolved", models.CreditFieldCreditedName)
		require.NoError(t, db.Model(&models.CreditCollision{}).Where("id = ?", collision.ID).Updates(map[string]interface{}{
			"status": models.CollisionStatusResolved, "resolution": models.CollisionResolutionBySuppression,
		}).Error)
		assertArtifactFenceResult(t, db, "resolved", false)
	})

	t.Run("other movie collision is inert", func(t *testing.T) {
		db := setupBaseRepoTestDB(t)
		seedArtifactPublicationMovie(t, db, "unrelated-target", 1, true)
		seedLiveCollisionFenceFixture(t, db, "unrelated-other", models.CreditFieldCreditedName)
		assertArtifactFenceResult(t, db, "unrelated-target", false)
	})
}

func TestPR260ArtifactPublicationFenceCollisionServiceSuppressionLifecycle(t *testing.T) {
	db, service, credit, collision := collisionFixture(t)
	assertArtifactFenceResult(t, db, credit.MovieContentID, true)
	require.NoError(t, service.SetCreditSuppressed(t.Context(), credit.ID, true))
	var stored models.CreditCollision
	require.NoError(t, db.First(&stored, collision.ID).Error)
	require.Equal(t, models.CollisionStatusResolved, stored.Status)
	require.Equal(t, models.CollisionResolutionBySuppression, stored.Resolution)
	assertArtifactFenceResult(t, db, credit.MovieContentID, false)
	require.NoError(t, service.SetCreditSuppressed(t.Context(), credit.ID, false))
	require.NoError(t, db.First(&stored, collision.ID).Error)
	require.Equal(t, models.CollisionStatusOpen, stored.Status)
	assertArtifactFenceResult(t, db, credit.MovieContentID, true)
}

func TestPR260ArtifactPublicationFenceLiveCollisionQueryErrorFailsClosed(t *testing.T) {
	db := setupBaseRepoTestDB(t)
	seedArtifactPublicationMovie(t, db, "live-query-error", 1, true)
	injectDatabaseCallbackError(t, db, "query", "credit_collisions", 1)
	called := false
	err := NewMovieRepository(db).WithApplyArtifactPublicationFence(context.Background(), "live-query-error", 1, func(*models.Movie) error {
		called = true
		return nil
	})
	require.ErrorContains(t, err, "injected database error")
	require.False(t, called)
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

// The wrapper observes a real SQLite transaction and gates its real rollback.
// It does not synthesize SQL outcomes or try to force database/sql's narrow
// concurrent-close panic. The hosted Windows trace supplies that panic evidence.
func TestPreviewCancellationRetainsCleanupOwnershipAndQueryCancellation(t *testing.T) {
	state := &previewOwnedRollbackState{entered: make(chan struct{}), release: make(chan struct{}), finished: make(chan struct{})}
	release := func() { state.releaseOnce.Do(func() { close(state.release) }) }
	name := fmt.Sprintf("preview-owned-rollback-%d", previewOwnedRollbackSerial.Add(1))
	sql.Register(name, previewOwnedRollbackDriver{state})
	gdb, err := gorm.Open(sqlite.Dialector{DriverName: name, DSN: filepath.Join(t.TempDir(), "preview.db") + "?_busy_timeout=4321"}, &gorm.Config{})
	require.NoError(t, err)
	db := &DB{DB: gdb}
	t.Cleanup(func() { _ = db.Close() })
	pool, err := gdb.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	require.NoError(t, db.Exec("CREATE TABLE ownership_probe(id INTEGER PRIMARY KEY, value TEXT)").Error)
	require.NoError(t, db.Exec("INSERT INTO ownership_probe VALUES(1, 'original')").Error)
	ctx, cancel := context.WithCancel(t.Context())
	type observation struct{ insertErr, requestErr, queryErr, lifetimeErr error }
	observed := make(chan observation, 1)
	type outcome struct {
		err        error
		panicValue any
	}
	result := make(chan outcome, 1)
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		release()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("preview worker failed to join")
		}
	})
	go func() {
		var out outcome
		defer func() { out.panicValue = recover(); result <- out; close(done) }()
		out.err = db.WithPreviewTx(ctx, func(u EditUnit) error {
			tx := u.Movies.(*MovieRepository).GetDB()
			insertErr := tx.Exec("INSERT INTO ownership_probe VALUES(2, 'tentative')").Error
			cancel()
			state.mu.Lock()
			lifetimeErr := state.transactionContext.Err()
			state.mu.Unlock()
			queryErr := tx.Exec("INSERT INTO ownership_probe VALUES(3, 'canceled')").Error
			observed <- observation{insertErr, tx.Statement.Context.Err(), queryErr, lifetimeErr}
			return queryErr
		})
	}()
	var got observation
	select {
	case got = <-observed:
	case <-time.After(5 * time.Second):
		t.Fatal("preview callback did not complete")
	}
	require.NoError(t, got.insertErr)
	require.ErrorIs(t, got.requestErr, context.Canceled)
	require.ErrorIs(t, got.queryErr, context.Canceled)
	require.NoError(t, got.lifetimeErr, "request cancellation must not transfer rollback ownership to database/sql")
	select {
	case <-state.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("rollback did not start")
	}
	select {
	case <-done:
		t.Fatal("preview returned before real rollback completed")
	default:
	}
	release()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("preview failed to finish rollback")
	}
	out := <-result
	require.Nil(t, out.panicValue)
	require.ErrorIs(t, out.err, context.Canceled)
	select {
	case <-state.finished:
	default:
		t.Fatal("real rollback did not finish")
	}
	var rows []struct {
		ID    int
		Value string
	}
	require.NoError(t, db.Table("ownership_probe").Order("id").Find(&rows).Error)
	require.Equal(t, []struct {
		ID    int
		Value string
	}{{1, "original"}}, rows)
	var busy int
	require.NoError(t, db.Raw("PRAGMA busy_timeout").Scan(&busy).Error)
	require.Equal(t, 4321, busy)
	require.NoError(t, db.Exec("INSERT INTO ownership_probe VALUES(4, 'later write')").Error)
	var ids []int
	require.NoError(t, db.Table("ownership_probe").Order("id").Pluck("id", &ids).Error)
	require.Equal(t, []int{1, 4}, ids)
}

func TestPreviewCancellationAtAdmissionBoundariesSkipsCallback(t *testing.T) {
	for _, phase := range []string{"after setup", "after begin"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			state := &previewOwnedRollbackState{entered: make(chan struct{}), release: make(chan struct{}), finished: make(chan struct{})}
			close(state.release) // This test observes completion without delaying rollback.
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

func previewConnectionPreviewDB(t *testing.T) *DB {
	t.Helper()
	db, err := New(&Config{DSN: filepath.Join(t.TempDir(), "preview.db") + "?_busy_timeout=4321", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.Exec("CREATE TABLE previewConnection_probe(id INTEGER PRIMARY KEY,value TEXT)").Error)
	return db
}

func previewConnectionBusy(t *testing.T, conn *sql.Conn) int {
	t.Helper()
	var n int
	require.NoError(t, conn.QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&n))
	return n
}

func TestPreviewRestoresOnlyItsConnection(t *testing.T) {
	db := previewConnectionPreviewDB(t)
	pool, err := db.DB.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(2)
	ordinary, err := pool.Conn(t.Context())
	require.NoError(t, err)
	defer ordinary.Close()
	require.Equal(t, 4321, previewConnectionBusy(t, ordinary))
	require.NoError(t, db.WithPreviewTx(t.Context(), func(u EditUnit) error {
		tx := u.Movies.(*MovieRepository).GetDB()
		var local int
		require.NoError(t, tx.Raw("PRAGMA busy_timeout").Scan(&local).Error)
		require.Equal(t, 50, local)
		require.Equal(t, 4321, previewConnectionBusy(t, ordinary), "another checked-out connection must retain its setting")
		return tx.Exec("INSERT INTO previewConnection_probe VALUES(1,'tentative')").Error
	}))
	restored, err := pool.Conn(t.Context())
	require.NoError(t, err)
	require.Equal(t, 4321, previewConnectionBusy(t, restored))
	require.NoError(t, restored.Close())
	_, err = ordinary.ExecContext(t.Context(), "INSERT INTO previewConnection_probe VALUES(2,'ordinary')")
	require.NoError(t, err)
	var ids []int
	require.NoError(t, db.Table("previewConnection_probe").Pluck("id", &ids).Error)
	require.Equal(t, []int{2}, ids)
}

func TestPreviewRestoreDenialDiscardsConnection(t *testing.T) {
	db := previewConnectionPreviewDB(t)
	pool, err := db.DB.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	conn, err := pool.Conn(t.Context())
	require.NoError(t, err)
	require.NoError(t, conn.Raw(func(raw any) error {
		raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, a, b, _ string) int {
			if op == sqlite3.SQLITE_PRAGMA && a == "busy_timeout" && b == "4321" {
				return sqlite3.SQLITE_DENY
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	}))
	require.NoError(t, conn.Close())
	err = db.WithPreviewTx(t.Context(), func(u EditUnit) error {
		return u.Movies.(*MovieRepository).GetDB().Exec("INSERT INTO previewConnection_probe VALUES(1,'tentative')").Error
	})
	require.ErrorContains(t, err, "restore preview connection")
	require.NoError(t, db.Exec("INSERT INTO previewConnection_probe VALUES(2,'ordinary')").Error)
	fresh, err := pool.Conn(t.Context())
	require.NoError(t, err)
	require.Equal(t, 4321, previewConnectionBusy(t, fresh))
	require.NoError(t, fresh.Close())
	var ids []int
	require.NoError(t, db.Table("previewConnection_probe").Pluck("id", &ids).Error)
	require.Equal(t, []int{2}, ids)
}

func TestCancelledPreviewCannotOutwaitBusyHandlerOrChangeOrdinaryWrite(t *testing.T) {
	db := previewConnectionPreviewDB(t)
	require.NoError(t, db.Exec("INSERT INTO previewConnection_probe VALUES(1,'original')").Error)
	writer := db.Begin()
	require.NoError(t, writer.Error)
	defer writer.Rollback()
	require.NoError(t, writer.Exec("UPDATE previewConnection_probe SET value='ordinary writer' WHERE id=1").Error)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	started := time.Now()
	err := db.WithPreviewTx(ctx, func(u EditUnit) error {
		return u.Movies.(*MovieRepository).GetDB().Exec("UPDATE previewConnection_probe SET value='preview' WHERE id=1").Error
	})
	require.Error(t, err)
	require.Less(t, time.Since(started), 500*time.Millisecond)
	require.NoError(t, writer.Commit().Error)
	var value string
	require.NoError(t, db.Table("previewConnection_probe").Select("value").Where("id=1").Scan(&value).Error)
	require.Equal(t, "ordinary writer", value)
	pool, err := db.DB.DB()
	require.NoError(t, err)
	conn, err := pool.Conn(t.Context())
	require.NoError(t, err)
	require.Equal(t, 4321, previewConnectionBusy(t, conn))
	require.NoError(t, conn.Close())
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

func TestPreviewPostApplySetupFailureDoesNotPoolModifiedPragma(t *testing.T) {
	var armed atomic.Bool
	name := fmt.Sprintf("previewConnection-setup-fault-%d", previewConnectionSetupFaultSerial.Add(1))
	sql.Register(name, previewConnectionSetupFaultDriver{&armed})
	gdb, err := gorm.Open(sqlite.Dialector{DriverName: name, DSN: filepath.Join(t.TempDir(), "setup.db") + "?_busy_timeout=4321"}, &gorm.Config{})
	require.NoError(t, err)
	db := &DB{DB: gdb}
	t.Cleanup(func() { _ = db.Close() })
	pool, err := gdb.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	armed.Store(true)
	err = db.WithPreviewTx(t.Context(), func(EditUnit) error { t.Fatal("callback must not run"); return nil })
	require.ErrorContains(t, err, "injected post-apply setup failure")
	conn, err := pool.Conn(t.Context())
	require.NoError(t, err)
	defer conn.Close()
	require.Equal(t, 4321, previewConnectionBusy(t, conn), "even an ambiguous setup outcome must not leak its changed PRAGMA")
}

func previewDatabaseSnapshot(t *testing.T, db *DB) string {
	t.Helper()
	var tables []string
	require.NoError(t, db.Raw("SELECT name FROM sqlite_master WHERE type='table' ORDER BY name").Scan(&tables).Error)
	out := map[string]any{}
	for _, table := range tables {
		var rows []map[string]interface{}
		require.NoError(t, db.Raw(fmt.Sprintf("SELECT * FROM %q ORDER BY rowid", table)).Find(&rows).Error)
		out[table] = rows
	}
	data, err := json.Marshal(out)
	require.NoError(t, err)
	return string(data)
}

func TestPreviewTxReconciliationLeavesEveryTableUnchanged(t *testing.T) {
	db := newCreditTestDB(t)
	a := models.Actress{FirstName: "Original", Origin: "scraper"}
	b := models.Actress{FirstName: "Edited", Origin: "scraper"}
	require.NoError(t, db.Create(&a).Error)
	require.NoError(t, db.Create(&b).Error)
	movie, err := NewMovieRepository(db).Upsert(t.Context(), &models.Movie{ContentID: "PREVIEW", ID: "PREVIEW", Title: "Title", Actresses: []models.Actress{a}})
	require.NoError(t, err)
	original := movie.Clone()
	before := previewDatabaseSnapshot(t, db)
	candidate := movie.Clone()
	candidate.Actresses[0].FirstName, candidate.Credits = "Edited", nil
	var projection *models.Movie
	err = db.WithPreviewTx(t.Context(), func(u EditUnit) error {
		if err := u.Actresses.RenameNameFields(t.Context(), a.ID, "Edited", "", ""); err != nil {
			return err
		}
		projection, err = u.Movies.Upsert(t.Context(), candidate)
		return err
	})
	require.NoError(t, err)
	require.True(t, projection.Credits[0].Actress.AmbiguityQuarantined)
	require.Equal(t, before, previewDatabaseSnapshot(t, db), "includes identities, aliases, collisions, translations, generations, envelopes and sqlite_sequence")
	require.Equal(t, original, movie)
}

func newPreviewProbeDB(t *testing.T) *DB {
	t.Helper()
	db, err := New(&Config{DSN: filepath.Join(t.TempDir(), "preview.db"), LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.Exec("CREATE TABLE preview_probe (id INTEGER PRIMARY KEY, value TEXT)").Error)
	return db
}

func TestPreviewTxErrorsAndPanicAlwaysRollBack(t *testing.T) {
	for _, mode := range []string{"success", "error", "panic", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			db := newPreviewProbeDB(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			boom := errors.New("preview failed")
			run := func() error {
				return db.WithPreviewTx(ctx, func(u EditUnit) error {
					require.NoError(t, u.Movies.(*MovieRepository).GetDB().Exec("INSERT INTO preview_probe VALUES (1, 'tentative')").Error)
					switch mode {
					case "error":
						return boom
					case "panic":
						panic(boom)
					case "cancel":
						cancel()
					}
					return nil
				})
			}
			if mode == "panic" {
				require.PanicsWithValue(t, boom, func() { _ = run() })
			} else if mode == "error" {
				require.ErrorIs(t, run(), boom)
			} else if mode == "cancel" {
				require.ErrorIs(t, run(), context.Canceled)
			} else {
				require.NoError(t, run())
			}
			var count int64
			require.NoError(t, db.Table("preview_probe").Count(&count).Error)
			require.Zero(t, count)
		})
	}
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

func TestPreviewTxLockHonorsRequestDeadline(t *testing.T) {
	db := newPreviewProbeDB(t)
	require.NoError(t, db.Exec("INSERT INTO preview_probe VALUES (1, 'original')").Error)
	writer := db.Begin()
	require.NoError(t, writer.Error)
	require.NoError(t, writer.Exec("UPDATE preview_probe SET value='writer' WHERE id=1").Error)
	defer writer.Rollback()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	err := db.WithPreviewTx(ctx, func(u EditUnit) error {
		return u.Movies.(*MovieRepository).GetDB().Exec("UPDATE preview_probe SET value='preview' WHERE id=1").Error
	})
	require.Error(t, err)
	require.Less(t, time.Since(started), time.Second, "a preview must not wait for the connection's longer busy timeout")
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
