package database

import (
	"context"
	"fmt"
	"strings"

	"gorm.io/gorm/clause"

	"github.com/javinizer/javinizer-go/internal/models"
)

// ContentIDMappingRepository persists and queries content ID mappings.
type ContentIDMappingRepository struct {
	db *DB
}

// NewContentIDMappingRepository returns a ContentIDMappingRepository backed by the given DB.
func NewContentIDMappingRepository(db *DB) *ContentIDMappingRepository {
	return &ContentIDMappingRepository{db: db}
}

// FindBySearchID returns the content ID mapping for the given search ID (case-insensitive).
func (r *ContentIDMappingRepository) FindBySearchID(ctx context.Context, searchID string) (*models.ContentIDMapping, error) {
	var mapping models.ContentIDMapping

	normalizedID := strings.ToUpper(searchID)

	err := r.db.WithContext(ctx).Where("search_id = ?", normalizedID).First(&mapping).Error
	if err != nil {
		return nil, wrapDBErr("find", fmt.Sprintf("content ID mapping %s", normalizedID), err)
	}

	return &mapping, nil
}

// Create upserts a content ID mapping, matching on the uppercased search ID.
func (r *ContentIDMappingRepository) Create(ctx context.Context, mapping *models.ContentIDMapping) error {
	mapping.SearchID = strings.ToUpper(mapping.SearchID)

	if err := retryOnLocked(func() error {
		return r.db.WithContext(ctx).Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "search_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"content_id", "source"}),
		}, clause.Returning{}).Create(mapping).Error
	}); err != nil {
		return wrapDBErr("create", fmt.Sprintf("content ID mapping %s", mapping.SearchID), err)
	}
	return nil
}

// Delete removes the content ID mapping for the given search ID (case-insensitive).
func (r *ContentIDMappingRepository) Delete(ctx context.Context, searchID string) error {
	normalizedID := strings.ToUpper(searchID)
	if err := r.db.WithContext(ctx).Where("search_id = ?", normalizedID).Delete(&models.ContentIDMapping{}).Error; err != nil {
		return wrapDBErr("delete", fmt.Sprintf("content ID mapping %s", normalizedID), err)
	}
	return nil
}

// GetAll loads all content ID mappings from the database ordered by search_id ASC.
func (r *ContentIDMappingRepository) GetAll(ctx context.Context) ([]models.ContentIDMapping, error) {
	var mappings []models.ContentIDMapping
	err := r.db.WithContext(ctx).Order("search_id ASC").Find(&mappings).Error
	if err != nil {
		return nil, wrapDBErr("find", "content ID mappings", err)
	}
	return mappings, nil
}
