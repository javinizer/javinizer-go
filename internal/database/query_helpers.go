package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"gorm.io/gorm"
)

func findFirst[T any](db *gorm.DB, op, entity string, conds ...any) (*T, error) {
	var row T
	if err := db.First(&row, conds...).Error; err != nil {
		return nil, wrapDBErr(op, entity, err)
	}
	return &row, nil
}

func findFirstNotFound[T any](db *gorm.DB, entity string, conds ...any) (*T, error) {
	var row T
	if err := db.First(&row, conds...).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("find %s: %w", entity, ErrNotFound)
		}
		return nil, wrapDBErr("find", entity, err)
	}
	return &row, nil
}

func findFirstOptional[T any](db *gorm.DB, conds ...any) (T, bool, error) {
	var row T
	if err := db.First(&row, conds...).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return row, false, nil
		}
		return row, false, err
	}
	return row, true, nil
}

func findAll[T any](query *gorm.DB, op, entity string) ([]T, error) {
	var rows []T
	if err := query.Find(&rows).Error; err != nil {
		return nil, wrapDBErr(op, entity, err)
	}
	return rows, nil
}

func countRows(query *gorm.DB, entity string) (int64, error) {
	var count int64
	if err := query.Count(&count).Error; err != nil {
		return 0, wrapDBErr("count", entity, err)
	}
	return count, nil
}

func forEachChunk[T any](items []T, size int, fn func([]T) error) error {
	for start := 0; start < len(items); start += size {
		end := min(start+size, len(items))
		if err := fn(items[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func retryTx(db *DB, ctx context.Context, fn func(*gorm.DB) error) error {
	return retryOnLocked(func() error {
		return db.WithContext(ctx).Transaction(fn)
	})
}

func withImmediateTx(
	ctx context.Context,
	db *DB,
	op, label string,
	prepare func(context.Context, *sql.Conn) (func() error, error),
	fn func(*sql.Conn) error,
) (retErr error) {
	sqlDB, err := db.DB.DB()
	if err != nil {
		return wrapDBErr(op, label, err)
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return wrapDBErr(op, label, err)
	}
	defer func() { _ = conn.Close() }()

	if prepare != nil {
		restore, prepErr := prepare(ctx, conn)
		if restore != nil {
			defer func() { retErr = errors.Join(retErr, restore()) }()
		}
		if prepErr != nil {
			return prepErr
		}
	}

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return wrapDBErr(op, label, err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	if err := fn(conn); err != nil {
		return err
	}
	_, commitErr := conn.ExecContext(ctx, "COMMIT")
	committed = commitErr == nil
	return wrapDBErr(op, label, commitErr)
}

func preloadMovie(db *gorm.DB) *gorm.DB {
	return db.Preload("Actresses").Preload("Genres").Preload("Translations", func(d *gorm.DB) *gorm.DB {
		return d.Order("language ASC")
	})
}

func loadMovieWithCreditsTx(tx *gorm.DB, db *DB, contentID string) (*models.Movie, error) {
	var movie models.Movie
	if err := preloadMovie(tx).First(&movie, "content_id = ?", contentID).Error; err != nil {
		return nil, err
	}
	credits, err := NewMovieCreditRepository(db).ListByMovieTx(tx, movie.ContentID)
	if err != nil {
		return nil, err
	}
	movie.Credits = credits
	return &movie, nil
}

func mutateActressRenderInputsTx(tx *gorm.DB, ids []uint, fn func() error) error {
	contentIDs, err := movieContentIDsForActressesTx(tx, ids...)
	if err != nil {
		return err
	}
	return mutateMovieRenderInputsTx(tx, contentIDs, fn)
}

type actressFinalizeOpts struct {
	refreshSnapshot     bool
	runTransition       bool
	transitionOp        string
	resolveCandidate    bool
	reconcileCollision  bool
	restoreProjection   bool
	recomputeQuarantine bool
}

func finalizeActressIdentityTx(tx *gorm.DB, id uint, previous *models.Actress, firstName, lastName, japaneseName string, opts actressFinalizeOpts) error {
	if actressCanonicalNameChanged(previous, firstName, lastName, japaneseName) {
		if err := deleteActressTranslationsTx(tx, id); err != nil {
			return err
		}
		if opts.refreshSnapshot {
			if err := refreshIdentitySnapshotCreditsTx(tx, id, previous, firstName, lastName, japaneseName); err != nil {
				return err
			}
		}
	}
	if opts.runTransition {
		if err := transitionActressCanonicalNamesTx(tx, id, previous); err != nil {
			if opts.transitionOp != "" {
				return wrapDBErr(opts.transitionOp, fmt.Sprintf("aliases for candidate %d", id), err)
			}
			return err
		}
	}
	if opts.resolveCandidate {
		if err := resolveCandidateIdentityCollisionsTx(tx, id); err != nil {
			return err
		}
	}
	if opts.reconcileCollision {
		if err := reconcileActressCollisionsTx(tx, id); err != nil {
			return err
		}
	}
	if opts.restoreProjection {
		if err := restoreActressProjectionTx(tx, id); err != nil {
			return err
		}
	}
	if opts.recomputeQuarantine {
		return recomputeActressCandidateQuarantineTx(tx)
	}
	return nil
}

func collisionResolutionUpdates(status, resolution string) map[string]any {
	return map[string]any{
		colStatus:     status,
		colResolution: resolution,
		colUpdatedAt:  time.Now().UTC(),
	}
}

func updateActressProjectionTx(tx *gorm.DB, movieContentID string, actressID uint) error {
	return tx.Exec(`
		INSERT OR IGNORE INTO movie_actresses (movie_content_id, actress_id)
		SELECT ?, ?
		WHERE EXISTS (
			SELECT 1 FROM actresses WHERE id = ? AND (verified = ? OR ambiguity_quarantined = ?)
		)
	`, movieContentID, actressID, actressID, true, false).Error
}
