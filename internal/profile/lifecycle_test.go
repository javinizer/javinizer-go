package profile

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

type stubProfileRepo struct {
	database.ProfileRepositoryInterface
	findBySlugFn func(context.Context, string) (*models.Profile, error)
	createFn     func(context.Context, *models.Profile) error
	updateFn     func(context.Context, *models.Profile) error
}

func (s *stubProfileRepo) FindBySlug(ctx context.Context, slug string) (*models.Profile, error) {
	if s.findBySlugFn != nil {
		return s.findBySlugFn(ctx, slug)
	}
	return nil, database.ErrNotFound
}

func (s *stubProfileRepo) Create(ctx context.Context, p *models.Profile) error {
	if s.createFn != nil {
		return s.createFn(ctx, p)
	}
	return nil
}

func (s *stubProfileRepo) Update(ctx context.Context, p *models.Profile) error {
	if s.updateFn != nil {
		return s.updateFn(ctx, p)
	}
	return nil
}

func TestLifecycleErrorTypes(t *testing.T) {
	inner := errors.New("bad value")
	valErr := &ValidationError{Err: inner}
	assert.Equal(t, "bad value", valErr.Error())
	assert.ErrorIs(t, valErr, inner)

	slugErr := &SlugConflictError{Slug: "anime-4k"}
	assert.Equal(t, `profile slug "anime-4k" already exists`, slugErr.Error())
	assert.ErrorIs(t, slugErr, ErrSlugConflict)
	assert.NotErrorIs(t, slugErr, inner)
}

func TestProfileIdentityDefaultsAndPrepareNew(t *testing.T) {
	src := &Profile{
		Description:      "4K library",
		SourceDir:        "/in",
		DestinationDir:   "/out",
		DefaultApplyPlan: &applyplan.Plan{Version: 1, VideoOperation: applyplan.VideoOperationOrganize},
		SelectedScrapers: []string{"r18dev", "dmm"},
	}

	p := &Profile{Name: "  Anime 4K  "}
	p.CopyDefaultsFrom(nil)
	p.CopyDefaultsFrom(src)
	PrepareNew(p)

	assert.NotEmpty(t, p.ID)
	assert.Equal(t, uint64(1), p.Version)
	assert.Equal(t, "Anime 4K", p.Name)
	assert.Equal(t, "anime-4k", p.Slug)
	assert.Equal(t, "4K library", p.Description)
	assert.Equal(t, "/in", p.SourceDir)
	assert.Equal(t, "/out", p.DestinationDir)
	assert.Equal(t, []string{"r18dev", "dmm"}, p.SelectedScrapers)
	require.NotNil(t, p.DefaultApplyPlan)
	assert.NotSame(t, src.DefaultApplyPlan, p.DefaultApplyPlan)

	p.SelectedScrapers[0] = "changed"
	assert.Equal(t, "r18dev", src.SelectedScrapers[0])
}

func TestPrepareForSave(t *testing.T) {
	t.Run("validation failure", func(t *testing.T) {
		_, err := PrepareForSave(&Profile{}, nil)
		var valErr *ValidationError
		require.ErrorAs(t, err, &valErr)
	})

	t.Run("normalizes default apply plan and calls validateEffective", func(t *testing.T) {
		p := &Profile{
			ID:               "p1",
			Name:             "Alpha",
			Slug:             "alpha",
			DefaultApplyPlan: &applyplan.Plan{Version: 1, VideoOperation: applyplan.VideoOperationOrganize, Destination: "/movies"},
		}
		called := false
		model, err := PrepareForSave(p, func(got *Profile) error {
			called = true
			assert.Equal(t, applyplan.MediaPolicyMissing, got.DefaultApplyPlan.MediaPolicy)
			return nil
		})
		require.NoError(t, err)
		assert.True(t, called)
		require.NotNil(t, model)
		assert.Equal(t, "alpha", model.Slug)
	})

	t.Run("validateEffective failure", func(t *testing.T) {
		p := &Profile{ID: "p1", Name: "Alpha", Slug: "alpha"}
		effectiveErr := errors.New("effective config invalid")
		_, err := PrepareForSave(p, func(*Profile) error { return effectiveErr })
		var valErr *ValidationError
		require.ErrorAs(t, err, &valErr)
		assert.ErrorIs(t, err, effectiveErr)
	})

	t.Run("encode failure", func(t *testing.T) {
		p := &Profile{
			ID:   "p1",
			Name: "Alpha",
			Slug: "alpha",
			Overrides: ProfileOverrides{
				Scrapers: &ScrapersOverride{
					Overrides: map[string]*ScraperSettingsOverride{
						"dmm": {Extra: map[string]any{"bad": func() {}}},
					},
				},
			},
		}
		_, err := PrepareForSave(p, nil)
		var valErr *ValidationError
		require.ErrorAs(t, err, &valErr)
		assert.Contains(t, err.Error(), "marshal profile overrides")
	})
}

func TestCreateLifecycle(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	t.Run("validation error", func(t *testing.T) {
		err := Create(ctx, &stubProfileRepo{}, &Profile{}, nil)
		var valErr *ValidationError
		require.ErrorAs(t, err, &valErr)
	})

	t.Run("find by slug db error", func(t *testing.T) {
		dbErr := errors.New("db down")
		repo := &stubProfileRepo{
			findBySlugFn: func(context.Context, string) (*models.Profile, error) { return nil, dbErr },
		}
		err := Create(ctx, repo, &Profile{ID: "p1", Name: "Alpha", Slug: "alpha"}, nil)
		require.ErrorIs(t, err, dbErr)
		assert.Contains(t, err.Error(), "failed to check existing profile slug")
	})

	t.Run("existing slug conflict", func(t *testing.T) {
		repo := &stubProfileRepo{
			findBySlugFn: func(context.Context, string) (*models.Profile, error) {
				return &models.Profile{ID: "existing", Slug: "alpha"}, nil
			},
		}
		err := Create(ctx, repo, &Profile{ID: "p1", Name: "Alpha", Slug: "alpha"}, nil)
		require.ErrorIs(t, err, ErrSlugConflict)
	})

	t.Run("create duplicate key race", func(t *testing.T) {
		repo := &stubProfileRepo{
			createFn: func(context.Context, *models.Profile) error { return database.ErrDuplicateKey },
		}
		err := Create(ctx, repo, &Profile{ID: "p1", Name: "Alpha", Slug: "alpha"}, nil)
		require.ErrorIs(t, err, ErrSlugConflict)
	})

	t.Run("create generic error", func(t *testing.T) {
		dbErr := errors.New("disk full")
		repo := &stubProfileRepo{
			createFn: func(context.Context, *models.Profile) error { return dbErr },
		}
		err := Create(ctx, repo, &Profile{ID: "p1", Name: "Alpha", Slug: "alpha"}, nil)
		require.ErrorIs(t, err, dbErr)
		assert.Contains(t, err.Error(), "failed to save profile")
	})

	t.Run("success populates metadata", func(t *testing.T) {
		repo := &stubProfileRepo{
			createFn: func(_ context.Context, m *models.Profile) error {
				m.Version = 1
				m.CreatedAt = now
				m.UpdatedAt = now
				return nil
			},
		}
		p := &Profile{ID: "p1", Name: "Alpha", Slug: "alpha"}
		require.NoError(t, Create(ctx, repo, p, nil))
		assert.Equal(t, uint64(1), p.Version)
		assert.Equal(t, now, p.CreatedAt)
		assert.Equal(t, now, p.UpdatedAt)
	})
}

func TestUpdateLifecycle(t *testing.T) {
	ctx := context.Background()
	created := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	updated := time.Now().UTC().Truncate(time.Second)

	t.Run("validation error", func(t *testing.T) {
		err := Update(ctx, &stubProfileRepo{}, &Profile{}, nil)
		var valErr *ValidationError
		require.ErrorAs(t, err, &valErr)
	})

	t.Run("find by slug db error", func(t *testing.T) {
		dbErr := errors.New("db down")
		repo := &stubProfileRepo{
			findBySlugFn: func(context.Context, string) (*models.Profile, error) { return nil, dbErr },
		}
		err := Update(ctx, repo, &Profile{ID: "p1", Name: "Alpha", Slug: "alpha"}, nil)
		require.ErrorIs(t, err, dbErr)
	})

	t.Run("slug owned by another profile", func(t *testing.T) {
		repo := &stubProfileRepo{
			findBySlugFn: func(context.Context, string) (*models.Profile, error) {
				return &models.Profile{ID: "other", Slug: "alpha"}, nil
			},
		}
		err := Update(ctx, repo, &Profile{ID: "p1", Name: "Alpha", Slug: "alpha"}, nil)
		require.ErrorIs(t, err, ErrSlugConflict)
	})

	t.Run("update duplicate key race", func(t *testing.T) {
		repo := &stubProfileRepo{
			findBySlugFn: func(context.Context, string) (*models.Profile, error) {
				return &models.Profile{ID: "p1", Slug: "alpha"}, nil
			},
			updateFn: func(context.Context, *models.Profile) error { return database.ErrDuplicateKey },
		}
		err := Update(ctx, repo, &Profile{ID: "p1", Name: "Alpha", Slug: "alpha"}, nil)
		require.ErrorIs(t, err, ErrSlugConflict)
	})

	t.Run("update generic error", func(t *testing.T) {
		dbErr := errors.New("update failed")
		repo := &stubProfileRepo{
			updateFn: func(context.Context, *models.Profile) error { return dbErr },
		}
		err := Update(ctx, repo, &Profile{ID: "p1", Name: "Alpha", Slug: "alpha"}, nil)
		require.ErrorIs(t, err, dbErr)
	})

	t.Run("success populates version and timestamps", func(t *testing.T) {
		repo := &stubProfileRepo{
			findBySlugFn: func(context.Context, string) (*models.Profile, error) {
				return &models.Profile{ID: "p1", Slug: "alpha"}, nil
			},
			updateFn: func(_ context.Context, m *models.Profile) error {
				m.Version = 2
				m.CreatedAt = created
				m.UpdatedAt = updated
				return nil
			},
		}
		p := &Profile{ID: "p1", Name: "Alpha", Slug: "alpha"}
		require.NoError(t, Update(ctx, repo, p, nil))
		assert.Equal(t, uint64(2), p.Version)
		assert.Equal(t, created, p.CreatedAt)
		assert.Equal(t, updated, p.UpdatedAt)
	})
}
