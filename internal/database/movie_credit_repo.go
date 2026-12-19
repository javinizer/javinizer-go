package database

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/models"
)

// MovieCreditRepository persists and queries per-movie credit records.
type MovieCreditRepository struct {
	*BaseRepository[models.MovieCredit, uint]
}

func movieCreditLabel(c models.MovieCredit) string {
	return fmt.Sprintf("%s/%d", c.MovieContentID, c.ActressID)
}

// NewMovieCreditRepository constructs a MovieCreditRepository backed by the given DB.
func NewMovieCreditRepository(db *DB) *MovieCreditRepository {
	return &MovieCreditRepository{
		BaseRepository: NewBaseRepository[models.MovieCredit, uint](
			db, "movie credit",
			movieCreditLabel,
			WithNewEntity[models.MovieCredit, uint](func() models.MovieCredit { return models.MovieCredit{} }),
		),
	}
}

// ListByMovie returns ordered credits (with nested identity) for a movie.
func (r *MovieCreditRepository) ListByMovie(ctx context.Context, movieContentID string) ([]models.MovieCredit, error) {
	var credits []models.MovieCredit
	err := r.GetDB().WithContext(ctx).
		Preload("Actress").
		Where("movie_content_id = ?", movieContentID).
		Order("order_index ASC, id ASC").
		Find(&credits).Error
	if err != nil {
		return nil, wrapDBErr("list", fmt.Sprintf("credits for movie %s", movieContentID), err)
	}
	return credits, nil
}

// ListByMovieTx is the transaction-scoped form of ListByMovie.
func (r *MovieCreditRepository) ListByMovieTx(tx *gorm.DB, movieContentID string) ([]models.MovieCredit, error) {
	var credits []models.MovieCredit
	err := tx.Preload("Actress").
		Where("movie_content_id = ?", movieContentID).
		Order("order_index ASC, id ASC").
		Find(&credits).Error
	if err != nil {
		return nil, wrapDBErr("list", fmt.Sprintf("credits for movie %s", movieContentID), err)
	}
	return credits, nil
}

// FindByCreditID loads a single credit by its primary key with the nested identity.
func (r *MovieCreditRepository) FindByCreditID(ctx context.Context, creditID uint) (*models.MovieCredit, error) {
	var credit models.MovieCredit
	err := r.GetDB().WithContext(ctx).Preload("Actress").First(&credit, creditID).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("find movie credit %d: %w", creditID, ErrNotFound)
		}
		return nil, wrapDBErr("find", fmt.Sprintf("movie credit %d", creditID), err)
	}
	return &credit, nil
}

// upsertDeferredTx mutates a credit without maintaining candidate quarantine.
// Its outer transaction owner must finalize the projection once before commit.
func (r *MovieCreditRepository) upsertDeferredTx(tx *gorm.DB, credit *models.MovieCredit) error {
	var existing models.MovieCredit
	err := tx.First(&existing, "movie_content_id = ? AND actress_id = ?", credit.MovieContentID, credit.ActressID).Error
	if err == nil {
		credit.ID = existing.ID
		credit.CreatedAt = existing.CreatedAt
		credit.ManualOrder = existing.ManualOrder
		updateCols := []string{"credited_name", "credited_japanese_name", "reported_thumb_url", colSource, colUpdatedAt}
		if existing.Suppressed {
			credit.Suppressed = true
		} else if existing.Origin != string(models.CreditOriginUser) {
			updateCols = append(updateCols, "origin")
		}
		if !existing.OrderPinned {
			updateCols = append(updateCols, "order_index")
		}
		if err := tx.Model(&existing).Select(updateCols).Updates(credit).Error; err != nil {
			return wrapDBErr("update", fmt.Sprintf("movie credit %s/%d", credit.MovieContentID, credit.ActressID), err)
		}
		credit.ID = existing.ID
		return nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return wrapDBErr("find", fmt.Sprintf("movie credit %s/%d", credit.MovieContentID, credit.ActressID), err)
	}
	return raceRetryCreate(tx, credit, func(tx *gorm.DB) error {
		var found models.MovieCredit
		if ferr := tx.First(&found, "movie_content_id = ? AND actress_id = ?", credit.MovieContentID, credit.ActressID).Error; ferr != nil {
			return ferr
		}
		credit.ID = found.ID
		credit.CreatedAt = found.CreatedAt
		return nil
	})
}

// UpsertTx atomically upserts a credit and finalizes candidate quarantine.
func (r *MovieCreditRepository) UpsertTx(tx *gorm.DB, credit *models.MovieCredit) error {
	return runCandidateQuarantineMutationTx(tx, func(scoped *gorm.DB) error {
		return r.upsertDeferredTx(scoped, credit)
	})
}

func (r *MovieCreditRepository) deleteDeferredTx(tx *gorm.DB, movieContentID string, actressID uint) error {
	if err := tx.Where("movie_content_id = ? AND actress_id = ?", movieContentID, actressID).
		Delete(&models.MovieCredit{}).Error; err != nil {
		return wrapDBErr("delete", fmt.Sprintf("movie credit %s/%d", movieContentID, actressID), err)
	}
	return nil
}

// UpdateOverride sets a per-movie display override on a credit and marks it user-owned.
func (r *MovieCreditRepository) mutateCreditRenderInputs(ctx context.Context, creditID uint, mutate func(*gorm.DB) error) error {
	return r.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		contentID, err := movieContentIDForCreditTx(tx, creditID)
		if err != nil {
			return err
		}
		return mutateMovieRenderInputsTx(tx, []string{contentID}, func() error {
			if err := mutate(tx); err != nil {
				return err
			}
			return recomputeActressCandidateQuarantineTx(tx)
		})
	})
}

// UpdateOverride sets the user-owned display override atomically.
func (r *MovieCreditRepository) UpdateOverride(ctx context.Context, creditID uint, overrideName string, userOverride bool) error {
	return r.mutateCreditRenderInputs(ctx, creditID, func(tx *gorm.DB) error {
		return tx.Model(&models.MovieCredit{}).Where("id = ?", creditID).Updates(map[string]interface{}{
			colOverrideName: overrideName, colUserOverride: userOverride, colOrigin: string(models.CreditOriginUser),
		}).Error
	})
}

// UpdateSuppressed sets the user-owned suppression state atomically.
func (r *MovieCreditRepository) UpdateSuppressed(ctx context.Context, creditID uint, suppressed bool) error {
	return r.mutateCreditRenderInputs(ctx, creditID, func(tx *gorm.DB) error {
		return tx.Model(&models.MovieCredit{}).Where("id = ?", creditID).Updates(map[string]interface{}{
			colSuppressed: suppressed, colOrigin: string(models.CreditOriginUser),
		}).Error
	})
}

// UpdateOrderPinned sets the user-owned cast order atomically.
func (r *MovieCreditRepository) UpdateOrderPinned(ctx context.Context, creditID uint, orderIndex int, pinned bool) error {
	return r.mutateCreditRenderInputs(ctx, creditID, func(tx *gorm.DB) error {
		return tx.Model(&models.MovieCredit{}).Where("id = ?", creditID).Updates(map[string]interface{}{
			colOrderIndex: orderIndex, colOrderPinned: pinned, colOrigin: string(models.CreditOriginUser),
		}).Error
	})
}

// SetDisplayForceCanonical sets canonical display selection atomically.
func (r *MovieCreditRepository) SetDisplayForceCanonical(ctx context.Context, creditID uint, forced bool) error {
	return r.mutateCreditRenderInputs(ctx, creditID, func(tx *gorm.DB) error {
		return tx.Model(&models.MovieCredit{}).Where("id = ?", creditID).Update("display_force_canonical", forced).Error
	})
}

// ReassignCredit moves a credit to a different identity within one transaction,
// applying the D12 collision field rules.
func (r *MovieCreditRepository) ReassignCredit(ctx context.Context, credit *models.MovieCredit, targetActressID uint) error {
	return r.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var source models.MovieCredit
		if err := tx.First(&source, credit.ID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("movie credit %d: %w", credit.ID, ErrNotFound)
			}
			return err
		}
		return mutateMovieRenderInputsTx(tx, []string{source.MovieContentID}, func() error { return reassignCreditTx(tx, &source, targetActressID) })
	})
}
