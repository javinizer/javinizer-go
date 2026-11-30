package models

import "time"

// Profile represents a persisted configuration profile record.
type Profile struct {
	ID               string    `json:"id" gorm:"primaryKey"`
	Slug             string    `json:"slug" gorm:"uniqueIndex;not null"`
	Name             string    `json:"name" gorm:"not null"`
	Description      string    `json:"description" gorm:"type:text;default:''"`
	SourceDir        string    `json:"source_dir" gorm:"type:text;default:''"`
	DestinationDir   string    `json:"destination_dir" gorm:"type:text;default:''"`
	DefaultApplyPlan *string   `json:"default_apply_plan,omitempty" gorm:"type:text"`
	SelectedScrapers string    `json:"selected_scrapers" gorm:"type:text;default:''"`
	Overrides        string    `json:"overrides" gorm:"type:text;not null;default:'{}'"`
	Version          uint64    `json:"version" gorm:"not null;default:1"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// TableName returns the database table name for Profile.
func (Profile) TableName() string {
	return "profiles"
}
