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

func TestLifecycleHelpersAndPrepareForSave(t *testing.T) {
	inner := errors.New("bad value")
	valErr := &ValidationError{Err: inner}
	assert.Equal(t, "bad value", valErr.Error())
	assert.ErrorIs(t, valErr, inner)

	slugErr := &SlugConflictError{Slug: "anime-4k"}
	assert.Equal(t, `profile slug "anime-4k" already exists`, slugErr.Error())
	assert.ErrorIs(t, slugErr, ErrSlugConflict)
	assert.NotErrorIs(t, slugErr, inner)

	src := &Profile{
		Description: "4K library", SourceDir: "/in", DestinationDir: "/out",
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
	assert.NotSame(t, src.DefaultApplyPlan, p.DefaultApplyPlan)
	p.SelectedScrapers[0] = "changed"
	assert.Equal(t, "r18dev", src.SelectedScrapers[0])

	var ve *ValidationError
	_, err := PrepareForSave(&Profile{}, nil)
	require.ErrorAs(t, err, &ve)

	called := false
	model, err := PrepareForSave(&Profile{
		ID: "p1", Name: "Alpha", Slug: "alpha",
		DefaultApplyPlan: &applyplan.Plan{Version: 1, VideoOperation: applyplan.VideoOperationOrganize, Destination: "/movies"},
	}, func(got *Profile) error {
		called = true
		assert.Equal(t, applyplan.MediaPolicyMissing, got.DefaultApplyPlan.MediaPolicy)
		return nil
	})
	require.NoError(t, err)
	assert.True(t, called)
	assert.Equal(t, "alpha", model.Slug)

	effErr := errors.New("effective invalid")
	_, err = PrepareForSave(&Profile{ID: "p1", Name: "Alpha", Slug: "alpha"}, func(*Profile) error { return effErr })
	require.ErrorAs(t, err, &ve)
	assert.ErrorIs(t, err, effErr)

	_, err = PrepareForSave(&Profile{
		ID: "p1", Name: "Alpha", Slug: "alpha",
		Overrides: ProfileOverrides{Scrapers: &ScrapersOverride{Overrides: map[string]*ScraperSettingsOverride{"dmm": {Extra: map[string]any{"bad": func() {}}}}}},
	}, nil)
	require.ErrorAs(t, err, &ve)
	assert.Contains(t, err.Error(), "marshal profile overrides")
}

func TestCreateAndUpdateLifecycle(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	created := now.Add(-time.Hour)
	dbErr := errors.New("db failure")
	valid := func() *Profile { return &Profile{ID: "p1", Name: "Alpha", Slug: "alpha"} }

	var ve *ValidationError
	require.ErrorAs(t, Create(ctx, &stubProfileRepo{}, &Profile{}, nil), &ve)
	require.ErrorAs(t, Update(ctx, &stubProfileRepo{}, &Profile{}, nil), &ve)

	for _, tc := range []struct {
		name    string
		repo    *stubProfileRepo
		wantErr error
		wantMsg string
	}{
		{"find err", &stubProfileRepo{findBySlugFn: func(context.Context, string) (*models.Profile, error) { return nil, dbErr }}, dbErr, "failed to check existing profile slug"},
		{"existing conflict", &stubProfileRepo{findBySlugFn: func(context.Context, string) (*models.Profile, error) {
			return &models.Profile{ID: "other", Slug: "alpha"}, nil
		}}, ErrSlugConflict, ""},
		{"dup key race", &stubProfileRepo{createFn: func(context.Context, *models.Profile) error { return database.ErrDuplicateKey }}, ErrSlugConflict, ""},
		{"generic err", &stubProfileRepo{createFn: func(context.Context, *models.Profile) error { return dbErr }}, dbErr, "failed to save profile"},
	} {
		err := Create(ctx, tc.repo, valid(), nil)
		require.ErrorIs(t, err, tc.wantErr, tc.name)
		if tc.wantMsg != "" {
			assert.Contains(t, err.Error(), tc.wantMsg, tc.name)
		}
	}

	p := valid()
	require.NoError(t, Create(ctx, &stubProfileRepo{createFn: func(_ context.Context, m *models.Profile) error {
		m.Version, m.CreatedAt, m.UpdatedAt = 1, now, now
		return nil
	}}, p, nil))
	assert.Equal(t, uint64(1), p.Version)
	assert.Equal(t, now, p.CreatedAt)

	ownSlug := func(context.Context, string) (*models.Profile, error) {
		return &models.Profile{ID: "p1", Slug: "alpha"}, nil
	}
	for _, tc := range []struct {
		name    string
		repo    *stubProfileRepo
		wantErr error
	}{
		{"find err", &stubProfileRepo{findBySlugFn: func(context.Context, string) (*models.Profile, error) { return nil, dbErr }}, dbErr},
		{"other owner", &stubProfileRepo{findBySlugFn: func(context.Context, string) (*models.Profile, error) {
			return &models.Profile{ID: "other", Slug: "alpha"}, nil
		}}, ErrSlugConflict},
		{"dup key race", &stubProfileRepo{findBySlugFn: ownSlug, updateFn: func(context.Context, *models.Profile) error { return database.ErrDuplicateKey }}, ErrSlugConflict},
		{"generic err", &stubProfileRepo{updateFn: func(context.Context, *models.Profile) error { return dbErr }}, dbErr},
	} {
		require.ErrorIs(t, Update(ctx, tc.repo, valid(), nil), tc.wantErr, tc.name)
	}

	p = valid()
	require.NoError(t, Update(ctx, &stubProfileRepo{
		findBySlugFn: ownSlug,
		updateFn: func(_ context.Context, m *models.Profile) error {
			m.Version, m.CreatedAt, m.UpdatedAt = 2, created, now
			return nil
		},
	}, p, nil))
	assert.Equal(t, uint64(2), p.Version)
	assert.Equal(t, created, p.CreatedAt)
	assert.Equal(t, now, p.UpdatedAt)
}
