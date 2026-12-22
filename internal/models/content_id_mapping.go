package models

import (
	"context"
	"time"
)

// ContentIDMapping stores the mapping between search IDs and actual DMM content IDs
type ContentIDMapping struct {
	ID        uint      `gorm:"primarykey" json:"id"`
	SearchID  string    `gorm:"uniqueIndex;not null" json:"search_id"`
	ContentID string    `gorm:"not null" json:"content_id"`
	Source    string    `gorm:"not null" json:"source"`
	CreatedAt time.Time `json:"created_at"`
}

// ContentIDMappingRepositoryInterface defines the contract for content ID mapping operations.
type ContentIDMappingRepositoryInterface interface {
	FindBySearchID(ctx context.Context, searchID string) (*ContentIDMapping, error)
	Create(ctx context.Context, mapping *ContentIDMapping) error
	Delete(ctx context.Context, searchID string) error
	GetAll(ctx context.Context) ([]ContentIDMapping, error)
}
