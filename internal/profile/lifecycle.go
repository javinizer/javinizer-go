package profile

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

// ErrSlugConflict is returned when a profile slug already exists.
var ErrSlugConflict = errors.New("profile slug already exists")

// ValidationError marks input or effective-config validation failures.
type ValidationError struct {
	Err error
}

// Error returns the underlying validation message.
func (e *ValidationError) Error() string {
	return e.Err.Error()
}

// Unwrap returns the underlying validation error.
func (e *ValidationError) Unwrap() error {
	return e.Err
}

// SlugConflictError reports a duplicate profile slug collision.
type SlugConflictError struct {
	Slug string
}

// Error formats the duplicate slug error message.
func (e *SlugConflictError) Error() string {
	return fmt.Sprintf("profile slug %q already exists", e.Slug)
}

// Is matches ErrSlugConflict.
func (e *SlugConflictError) Is(target error) bool {
	return target == ErrSlugConflict
}

// NormalizeIdentity trims Name and Slug, deriving Slug from Name when empty.
func (p *Profile) NormalizeIdentity() {
	p.Name = strings.TrimSpace(p.Name)
	p.Slug = strings.TrimSpace(p.Slug)
	if p.Slug == "" && p.Name != "" {
		p.Slug = NormalizeSlug(p.Name)
	}
}

// CopyDefaultsFrom copies reusable default fields and overrides from src.
func (p *Profile) CopyDefaultsFrom(src *Profile) {
	if src == nil {
		return
	}
	p.Description = src.Description
	p.SourceDir = src.SourceDir
	p.DestinationDir = src.DestinationDir
	p.DefaultApplyPlan = applyplan.Clone(src.DefaultApplyPlan)
	if len(src.SelectedScrapers) > 0 {
		p.SelectedScrapers = append([]string(nil), src.SelectedScrapers...)
	}
	p.Overrides = cloneProfileOverrides(src.Overrides)
}

// PrepareNew normalizes identity fields and initializes a fresh ID and version.
func PrepareNew(p *Profile) {
	p.NormalizeIdentity()
	p.ID = uuid.New().String()
	p.Version = 1
}

// PrepareForSave validates p, normalizes its default apply plan, runs
// validateEffective when provided, and encodes the persistence model.
func PrepareForSave(p *Profile, validateEffective func(*Profile) error) (*models.Profile, error) {
	if err := Validate(p); err != nil {
		return nil, &ValidationError{Err: err}
	}
	if p.DefaultApplyPlan != nil {
		p.DefaultApplyPlan, _ = applyplan.Normalize(p.DefaultApplyPlan)
	}
	if validateEffective != nil {
		if err := validateEffective(p); err != nil {
			return nil, &ValidationError{Err: err}
		}
	}
	model, err := EncodeModel(p)
	if err != nil {
		return nil, &ValidationError{Err: err}
	}
	return model, nil
}

// Create validates, checks slug uniqueness, and persists a new profile.
func Create(ctx context.Context, repo database.ProfileRepositoryInterface, p *Profile, validateEffective func(*Profile) error) error {
	model, err := PrepareForSave(p, validateEffective)
	if err != nil {
		return err
	}

	dup, dupErr := repo.FindBySlug(ctx, p.Slug)
	if dupErr != nil && !database.IsNotFound(dupErr) {
		return fmt.Errorf("failed to check existing profile slug: %w", dupErr)
	}
	if dup != nil {
		return &SlugConflictError{Slug: p.Slug}
	}

	if err := repo.Create(ctx, model); err != nil {
		if database.IsDuplicateKey(err) {
			return &SlugConflictError{Slug: p.Slug}
		}
		return fmt.Errorf("failed to save profile: %w", err)
	}

	p.Version = model.Version
	p.CreatedAt = model.CreatedAt
	p.UpdatedAt = model.UpdatedAt
	return nil
}

// Update validates, checks slug uniqueness against other profiles, and persists updates.
func Update(ctx context.Context, repo database.ProfileRepositoryInterface, p *Profile, validateEffective func(*Profile) error) error {
	model, err := PrepareForSave(p, validateEffective)
	if err != nil {
		return err
	}

	dup, dupErr := repo.FindBySlug(ctx, p.Slug)
	if dupErr != nil && !database.IsNotFound(dupErr) {
		return fmt.Errorf("failed to check existing profile slug: %w", dupErr)
	}
	if dup != nil && dup.ID != p.ID {
		return &SlugConflictError{Slug: p.Slug}
	}

	if err := repo.Update(ctx, model); err != nil {
		if database.IsDuplicateKey(err) {
			return &SlugConflictError{Slug: p.Slug}
		}
		return err
	}

	p.Version = model.Version
	p.CreatedAt = model.CreatedAt
	p.UpdatedAt = model.UpdatedAt
	return nil
}
