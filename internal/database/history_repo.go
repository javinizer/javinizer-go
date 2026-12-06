package database

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/models"
)

// HistoryRepository persists and queries operation history records.
type HistoryRepository struct {
	*BaseRepository[models.History, uint]
}

// NewHistoryRepository creates a HistoryRepository backed by the given database.
func NewHistoryRepository(db *DB) *HistoryRepository {
	return &HistoryRepository{
		BaseRepository: NewBaseRepository[models.History, uint](
			db, "history",
			func(h models.History) string { return fmt.Sprintf("%d", h.ID) },
			withDefaultOrder[models.History, uint]("created_at DESC, id DESC"),
			WithNewEntity[models.History, uint](func() models.History { return models.History{} }),
		),
	}
}

// Create inserts a new history record.
func (r *HistoryRepository) Create(ctx context.Context, history *models.History) error {
	return r.BaseRepository.Create(ctx, history)
}

// FindByID returns the history record with the given primary key.
func (r *HistoryRepository) FindByID(ctx context.Context, id uint) (*models.History, error) {
	return r.BaseRepository.FindByID(ctx, id)
}

// HistoryStats holds aggregated history counts by status and operation.
type HistoryStats struct {
	Total    int64 `gorm:"column:total"`
	Success  int64 `gorm:"column:success"`
	Failed   int64 `gorm:"column:failed"`
	Reverted int64 `gorm:"column:reverted"`
	Scrape   int64 `gorm:"column:scrape"`
	Organize int64 `gorm:"column:organize"`
	Download int64 `gorm:"column:download"`
	NFO      int64 `gorm:"column:nfo"`
}

// GetStats returns aggregated history counts by status and operation in a single query.
func (r *HistoryRepository) GetStats(ctx context.Context) (*HistoryStats, error) {
	var stats HistoryStats
	err := r.GetDB().WithContext(ctx).Model(&models.History{}).
		Select(
			`COUNT(*) AS total,
			COALESCE(SUM(CASE WHEN status = ? THEN 1 ELSE 0 END), 0) AS success,
			COALESCE(SUM(CASE WHEN status = ? THEN 1 ELSE 0 END), 0) AS failed,
			COALESCE(SUM(CASE WHEN status = ? THEN 1 ELSE 0 END), 0) AS reverted,
			COALESCE(SUM(CASE WHEN operation = ? THEN 1 ELSE 0 END), 0) AS scrape,
			COALESCE(SUM(CASE WHEN operation = ? THEN 1 ELSE 0 END), 0) AS organize,
			COALESCE(SUM(CASE WHEN operation = ? THEN 1 ELSE 0 END), 0) AS download,
			COALESCE(SUM(CASE WHEN operation = ? THEN 1 ELSE 0 END), 0) AS nfo`,
			models.HistoryStatusSuccess,
			models.HistoryStatusFailed,
			models.HistoryStatusReverted,
			models.HistoryOpScrape,
			models.HistoryOpOrganize,
			models.HistoryOpDownload,
			models.HistoryOpNFO,
		).
		Scan(&stats).Error
	if err != nil {
		return nil, wrapDBErr("stats", "history", err)
	}
	return &stats, nil
}

// Count returns the total number of history records.
func (r *HistoryRepository) Count(ctx context.Context) (int64, error) {
	return r.BaseRepository.Count(ctx)
}

// Delete removes the history record with the given primary key.
func (r *HistoryRepository) Delete(ctx context.Context, id uint) error {
	return r.BaseRepository.Delete(ctx, id)
}

// DeleteByMovieID removes all history records for the given movie ID.
func (r *HistoryRepository) DeleteByMovieID(ctx context.Context, movieID string) error {
	if err := r.GetDB().WithContext(ctx).Where("movie_id = ?", movieID).Delete(&models.History{}).Error; err != nil {
		return wrapDBErr("delete", fmt.Sprintf("history for movie %s", movieID), err)
	}
	return nil
}

// DeleteOlderThan removes history records created before the given date.
func (r *HistoryRepository) DeleteOlderThan(ctx context.Context, date time.Time) error {
	if err := r.GetDB().WithContext(ctx).Where("datetime(created_at) < datetime(?)", date.UTC().Format(sqliteTimeFormat)).Delete(&models.History{}).Error; err != nil {
		return wrapDBErr("delete", "history older than date", err)
	}
	return nil
}

// List returns a paginated slice of history records ordered by created_at descending.
func (r *HistoryRepository) List(ctx context.Context, limit, offset int) ([]models.History, error) {
	return r.BaseRepository.List(ctx, limit, offset)
}

// FindByBatchJobID returns all history records for the given batch job ID, oldest first.
func (r *HistoryRepository) FindByBatchJobID(ctx context.Context, batchJobID string) ([]models.History, error) {
	var history []models.History
	err := r.GetDB().WithContext(ctx).Where("batch_job_id = ?", batchJobID).Order("created_at ASC").Find(&history).Error
	if err != nil {
		return nil, wrapDBErr("find", fmt.Sprintf("history for batch job %s", batchJobID), err)
	}
	return history, nil
}

// HistoryFilter combines optional history predicates. Empty fields are unfiltered.
type HistoryFilter struct {
	MovieID   string
	Operation models.HistoryOperation
	Status    models.HistoryStatus
}

func (r *HistoryRepository) filteredQuery(ctx context.Context, filter HistoryFilter) *gorm.DB {
	query := r.GetDB().WithContext(ctx).Model(&models.History{})
	if filter.MovieID != "" {
		query = query.Where("movie_id = ?", filter.MovieID)
	}
	if filter.Operation != "" {
		query = query.Where("operation = ?", filter.Operation)
	}
	if filter.Status != "" {
		query = query.Where("status = ?", filter.Status)
	}
	return query
}

// CountFiltered counts records matching all supplied predicates, before pagination.
func (r *HistoryRepository) CountFiltered(ctx context.Context, filter HistoryFilter) (int64, error) {
	var count int64
	if err := r.filteredQuery(ctx, filter).Count(&count).Error; err != nil {
		return 0, wrapDBErr("count", "history", err)
	}
	return count, nil
}

// ListFiltered lists records matching all supplied predicates, newest first.
// Nonpositive limits disable pagination, matching List's existing semantics.
func (r *HistoryRepository) ListFiltered(ctx context.Context, filter HistoryFilter, limit, offset int) ([]models.History, error) {
	var history []models.History
	query := r.filteredQuery(ctx, filter).Order("created_at DESC, id DESC")
	if limit > 0 {
		query = query.Limit(limit).Offset(offset)
	}
	if err := query.Find(&history).Error; err != nil {
		return nil, wrapDBErr("find", "history", err)
	}
	return history, nil
}
