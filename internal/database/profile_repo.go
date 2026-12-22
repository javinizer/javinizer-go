package database

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/models"
)

// ProfileRepository implements ProfileRepositoryInterface using GORM.
type ProfileRepository struct {
	db *DB
}

// NewProfileRepository creates a new ProfileRepository.
func NewProfileRepository(db *DB) *ProfileRepository {
	return &ProfileRepository{db: db}
}

var _ ProfileRepositoryInterface = (*ProfileRepository)(nil)

// Create inserts a new profile record into the database.
func (r *ProfileRepository) Create(ctx context.Context, profile *models.Profile) error {
	if profile == nil {
		return fmt.Errorf("create profile: profile must not be nil")
	}
	if profile.Version == 0 {
		profile.Version = 1
	}
	if profile.Overrides == "" {
		profile.Overrides = "{}"
	}
	if err := r.db.WithContext(ctx).Create(profile).Error; err != nil {
		return wrapDBErr("create", fmt.Sprintf("profile %s", profile.ID), WrapDuplicateKey(err))
	}
	return nil
}

// Update updates an existing profile and increments its version.
func (r *ProfileRepository) Update(ctx context.Context, profile *models.Profile) error {
	if profile == nil {
		return fmt.Errorf("update profile: profile must not be nil")
	}
	overrides := profile.Overrides
	if overrides == "" {
		overrides = "{}"
	}
	now := time.Now().UTC()
	var updated models.Profile
	err := retryOnLocked(func() error {
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			result := tx.Model(&models.Profile{}).Where("id = ?", profile.ID).Updates(map[string]any{
				"slug":               profile.Slug,
				"name":               profile.Name,
				"description":        profile.Description,
				"source_dir":         profile.SourceDir,
				"destination_dir":    profile.DestinationDir,
				"default_apply_plan": profile.DefaultApplyPlan,
				"selected_scrapers":  profile.SelectedScrapers,
				"overrides":          overrides,
				"version":            gorm.Expr("version + 1"),
				"updated_at":         now,
			})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 0 {
				return gorm.ErrRecordNotFound
			}
			return tx.First(&updated, "id = ?", profile.ID).Error
		})
	})
	if err != nil {
		return wrapDBErr("update", fmt.Sprintf("profile %s", profile.ID), WrapDuplicateKey(err))
	}
	*profile = updated
	return nil
}

// Delete removes a profile record by ID.
func (r *ProfileRepository) Delete(ctx context.Context, id string) error {
	if err := r.db.WithContext(ctx).Delete(&models.Profile{}, "id = ?", id).Error; err != nil {
		return wrapDBErr("delete", fmt.Sprintf("profile %s", id), err)
	}
	return nil
}

// FindByID returns a profile matching the given ID.
func (r *ProfileRepository) FindByID(ctx context.Context, id string) (*models.Profile, error) {
	return findFirst[models.Profile](r.db.WithContext(ctx), "find", fmt.Sprintf("profile %s", id), "id = ?", id)
}

// FindBySlug returns a profile matching the given slug.
func (r *ProfileRepository) FindBySlug(ctx context.Context, slug string) (*models.Profile, error) {
	normalized := strings.ToLower(strings.TrimSpace(slug))
	if normalized == "" {
		return nil, wrapDBErr("find", "profile by slug", gorm.ErrRecordNotFound)
	}
	return findFirst[models.Profile](r.db.WithContext(ctx), "find", fmt.Sprintf("profile slug %s", normalized), "slug = ?", normalized)
}

// FindByIDOrSlugOrName looks up a profile by ID, slug, or case-insensitive name.
func (r *ProfileRepository) FindByIDOrSlugOrName(ctx context.Context, key string) (*models.Profile, error) {
	trimmed := strings.TrimSpace(key)
	if trimmed == "" {
		return nil, gorm.ErrRecordNotFound
	}
	db := r.db.WithContext(ctx)
	for _, probe := range []struct {
		query *gorm.DB
		cond  string
		arg   string
	}{
		{db, "id = ?", key},
		{db, "slug = ?", strings.ToLower(trimmed)},
		{db.Order("id ASC"), "LOWER(name) = LOWER(?)", trimmed},
	} {
		profile, found, err := findFirstOptional[models.Profile](probe.query, probe.cond, probe.arg)
		if err != nil {
			return nil, wrapDBErr("find", fmt.Sprintf("profile %s", key), err)
		}
		if found {
			return &profile, nil
		}
	}
	return nil, gorm.ErrRecordNotFound
}

// List returns all profiles ordered by name and ID.
func (r *ProfileRepository) List(ctx context.Context) ([]models.Profile, error) {
	return findAll[models.Profile](r.db.WithContext(ctx).Order("name ASC, id ASC"), "list", "profiles")
}
