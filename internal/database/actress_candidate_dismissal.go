package database

import (
	"context"
	"fmt"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"gorm.io/gorm"
)

const candidateDismissalExists = "EXISTS (SELECT 1 FROM actress_candidate_dismissals d WHERE d.actress_id = actresses.id)"

func (r *ActressRepository) candidateQuery(ctx context.Context, dismissed bool) *gorm.DB {
	cond := "NOT " + candidateDismissalExists
	if dismissed {
		cond = candidateDismissalExists
	}
	return r.GetDB().WithContext(ctx).Where("verified = ?", false).Where(cond)
}

func (r *ActressRepository) listCandidates(ctx context.Context, dismissed bool, limit, offset int, entity string) ([]models.Actress, error) {
	if limit <= 0 {
		limit = 50
	}
	return findAll[models.Actress](r.candidateQuery(ctx, dismissed).Order("updated_at DESC, id ASC").Limit(limit).Offset(offset), "list", entity)
}

func (r *ActressRepository) countCandidates(ctx context.Context, dismissed bool, entity string) (int64, error) {
	return countRows(r.candidateQuery(ctx, dismissed).Model(&models.Actress{}), entity)
}

// ListDismissedCandidates lists unverified identities dismissed from review.
func (r *ActressRepository) ListDismissedCandidates(ctx context.Context, limit, offset int) ([]models.Actress, error) {
	return r.listCandidates(ctx, true, limit, offset, "dismissed candidate actresses")
}

// CountDismissedCandidates uses the same disposition filter as its list.
func (r *ActressRepository) CountDismissedCandidates(ctx context.Context) (int64, error) {
	return r.countCandidates(ctx, true, "dismissed candidate actresses")
}

// SetCandidateDismissed changes only the review-queue disposition.
func (r *ActressRepository) SetCandidateDismissed(ctx context.Context, id uint, dismissed bool) error {
	if id == 0 {
		return ErrInvalidLookup
	}
	return retryTx(r.GetDB(), ctx, func(tx *gorm.DB) error {
		var candidate models.Actress
		if err := tx.First(&candidate, id).Error; err != nil {
			return wrapDBErr("find", fmt.Sprintf("candidate %d", id), err)
		}
		if candidate.Verified {
			return ErrCandidateAlreadyVerified
		}
		if dismissed {
			return tx.Exec(`INSERT INTO actress_candidate_dismissals (actress_id, dismissed_at)
VALUES (?, ?) ON CONFLICT(actress_id) DO NOTHING`, id, time.Now().UTC()).Error
		}
		return deleteCandidateDismissalTx(tx, id)
	})
}

func candidateDismissedTx(tx *gorm.DB, id uint) (bool, error) {
	var count int64
	err := tx.Table("actress_candidate_dismissals").Where("actress_id = ?", id).Count(&count).Error
	return count > 0, err
}

func deleteCandidateDismissalTx(tx *gorm.DB, id uint) error {
	return tx.Exec("DELETE FROM actress_candidate_dismissals WHERE actress_id = ?", id).Error
}
