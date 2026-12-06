package database

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/models"
)

func setupProfileTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := New(&Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}

func TestProfileRepository_CRUDAndLookup(t *testing.T) {
	db := setupProfileTestDB(t)
	repos := db.Repositories()
	require.NotNil(t, repos.ProfileRepo)
	repo := repos.ProfileRepo
	ctx := context.Background()

	plan := `{"version":1,"video_operation":"organize","destination":"/movies","nfo_output":"write","media_policy":"missing"}`
	p1 := &models.Profile{
		ID:               "prof-1",
		Slug:             "anime-4k",
		Name:             "Zeta Anime",
		Description:      "4K profile",
		SourceDir:        "/incoming/anime",
		DestinationDir:   "/library/anime",
		DefaultApplyPlan: &plan,
		SelectedScrapers: `["r18dev","dmm"]`,
		Overrides:        `{"output":{"rename_file":false}}`,
	}
	require.NoError(t, repo.Create(ctx, p1))
	assert.Equal(t, uint64(1), p1.Version)
	assert.False(t, p1.CreatedAt.IsZero())
	assert.False(t, p1.UpdatedAt.IsZero())

	p2 := &models.Profile{
		ID:   "prof-2",
		Slug: "vr-set",
		Name: "Alpha VR",
	}
	require.NoError(t, repo.Create(ctx, p2))
	assert.Equal(t, uint64(1), p2.Version)
	assert.Equal(t, "{}", p2.Overrides)

	dupSlug := &models.Profile{
		ID:   "prof-dup",
		Slug: "anime-4k",
		Name: "Other",
	}
	err := repo.Create(ctx, dupSlug)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDuplicateKey)
	assert.True(t, IsDuplicateKey(err))

	gotByID, err := repo.FindByID(ctx, "prof-1")
	require.NoError(t, err)
	assert.Equal(t, "anime-4k", gotByID.Slug)
	require.NotNil(t, gotByID.DefaultApplyPlan)
	assert.Equal(t, plan, *gotByID.DefaultApplyPlan)

	gotBySlug, err := repo.FindBySlug(ctx, "  ANIME-4K ")
	require.NoError(t, err)
	assert.Equal(t, "prof-1", gotBySlug.ID)

	_, err = repo.FindBySlug(ctx, "")
	require.Error(t, err)
	assert.True(t, IsNotFound(err))

	_, err = repo.FindBySlug(ctx, "missing-slug")
	require.Error(t, err)
	assert.True(t, IsNotFound(err))

	_, err = repo.FindByID(ctx, "missing-id")
	require.Error(t, err)
	assert.True(t, IsNotFound(err))

	list, err := repo.List(ctx)
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, "Alpha VR", list[0].Name)
	assert.Equal(t, "Zeta Anime", list[1].Name)

	prevUpdated := gotByID.UpdatedAt
	time.Sleep(5 * time.Millisecond)
	gotByID.Name = "Beta Anime"
	gotByID.Description = "Updated description"
	gotByID.DefaultApplyPlan = nil
	gotByID.Overrides = ""
	require.NoError(t, repo.Update(ctx, gotByID))
	assert.Equal(t, uint64(2), gotByID.Version)
	assert.True(t, gotByID.UpdatedAt.After(prevUpdated))
	assert.Nil(t, gotByID.DefaultApplyPlan)
	assert.Equal(t, "{}", gotByID.Overrides)

	reloaded, err := repo.FindByID(ctx, "prof-1")
	require.NoError(t, err)
	assert.Equal(t, uint64(2), reloaded.Version)
	assert.Equal(t, "Beta Anime", reloaded.Name)
	assert.Nil(t, reloaded.DefaultApplyPlan)

	require.NoError(t, repo.Delete(ctx, "prof-1"))
	_, err = repo.FindByID(ctx, "prof-1")
	assert.True(t, IsNotFound(err))

	require.NoError(t, repo.Delete(ctx, "non-existent"))
}

func TestProfileRepository_FindByIDOrSlugOrNamePrecedence(t *testing.T) {
	db := setupProfileTestDB(t)
	repo := NewProfileRepository(db)
	ctx := context.Background()

	idTarget := &models.Profile{ID: "shared-key", Slug: "id-owner", Name: "ID Owner"}
	slugTarget := &models.Profile{ID: "slug-owner-id", Slug: "match-slug", Name: "Slug Owner"}
	nameTarget := &models.Profile{ID: "name-owner-id", Slug: "name-owner-slug", Name: "Exact Name"}
	shadowName := &models.Profile{ID: "shadow-id", Slug: "shadow-slug", Name: "shared-key"}

	require.NoError(t, repo.Create(ctx, idTarget))
	require.NoError(t, repo.Create(ctx, slugTarget))
	require.NoError(t, repo.Create(ctx, nameTarget))
	require.NoError(t, repo.Create(ctx, shadowName))

	found, err := repo.FindByIDOrSlugOrName(ctx, "shared-key")
	require.NoError(t, err)
	assert.Equal(t, "shared-key", found.ID)

	found, err = repo.FindByIDOrSlugOrName(ctx, "MATCH-SLUG")
	require.NoError(t, err)
	assert.Equal(t, "slug-owner-id", found.ID)

	found, err = repo.FindByIDOrSlugOrName(ctx, "exact name")
	require.NoError(t, err)
	assert.Equal(t, "name-owner-id", found.ID)

	_, err = repo.FindByIDOrSlugOrName(ctx, "   ")
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)

	_, err = repo.FindByIDOrSlugOrName(ctx, "does-not-exist")
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func TestProfileRepository_UpdateVersionAtomicityAndErrors(t *testing.T) {
	db := setupProfileTestDB(t)
	repo := NewProfileRepository(db)
	ctx := context.Background()

	require.Error(t, repo.Create(ctx, nil))
	require.Error(t, repo.Update(ctx, nil))

	missing := &models.Profile{ID: "missing", Slug: "missing", Name: "Missing"}
	err := repo.Update(ctx, missing)
	require.Error(t, err)
	assert.True(t, errors.Is(err, gorm.ErrRecordNotFound))
	assert.True(t, IsNotFound(err))

	p := &models.Profile{ID: "concurrent", Slug: "concurrent", Name: "Concurrent"}
	require.NoError(t, repo.Create(ctx, p))

	other := &models.Profile{ID: "other", Slug: "other", Name: "Other"}
	require.NoError(t, repo.Create(ctx, other))
	dupUpdate := *other
	dupUpdate.Slug = p.Slug
	err = repo.Update(ctx, &dupUpdate)
	require.Error(t, err)
	assert.False(t, IsNotFound(err))
	assert.ErrorIs(t, err, ErrDuplicateKey)
	assert.True(t, IsDuplicateKey(err))

	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			copyProfile := *p
			copyProfile.Description = time.Now().Format(time.RFC3339Nano)
			errs <- repo.Update(ctx, &copyProfile)
		}(i)
	}
	wg.Wait()
	close(errs)
	for updateErr := range errs {
		require.NoError(t, updateErr)
	}

	final, err := repo.FindByID(ctx, "concurrent")
	require.NoError(t, err)
	assert.Equal(t, uint64(1+workers), final.Version)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = repo.FindByID(cancelled, "concurrent")
	require.Error(t, err)
	_, err = repo.FindBySlug(cancelled, "concurrent")
	require.Error(t, err)
	_, err = repo.FindByIDOrSlugOrName(cancelled, "concurrent")
	require.Error(t, err)
	_, err = repo.List(cancelled)
	require.Error(t, err)
	require.Error(t, repo.Delete(cancelled, "concurrent"))
}

func TestJobRepository_ProfileIDPersistence(t *testing.T) {
	db := setupProfileTestDB(t)
	repo := NewJobRepository(db)
	ctx := context.Background()

	job := &models.Job{
		ID:            "job-profile-1",
		Status:        models.JobStatusPending,
		ProfileID:     "prof-1",
		Files:         "[]",
		Results:       "{}",
		Excluded:      "{}",
		FileMatchInfo: "{}",
		StartedAt:     time.Now().UTC(),
	}
	require.NoError(t, repo.Create(ctx, job))

	loaded, err := repo.FindByID(ctx, job.ID)
	require.NoError(t, err)
	assert.Equal(t, "prof-1", loaded.ProfileID)

	loaded.ProfileID = "prof-2"
	require.NoError(t, repo.Update(ctx, loaded))

	loaded2, err := repo.FindByID(ctx, job.ID)
	require.NoError(t, err)
	assert.Equal(t, "prof-2", loaded2.ProfileID)

	loaded2.ProfileID = "prof-3"
	gen, err := repo.CommitEnvelope(ctx, loaded2, loaded2.EnvelopeGeneration)
	require.NoError(t, err)
	assert.Greater(t, gen, uint64(0))

	loaded3, err := repo.FindByID(ctx, job.ID)
	require.NoError(t, err)
	assert.Equal(t, "prof-3", loaded3.ProfileID)

	raw, err := json.Marshal(loaded3)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"profile_id":"prof-3"`)
}

func TestProfileMigration_SchemaAndRollback(t *testing.T) {
	db := setupProfileTestDB(t)
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	ctx := context.Background()

	assert.True(t, db.Migrator().HasTable("profiles"))
	assert.Contains(t, jobColumnNames(t, sqlDB), "profile_id")

	provider := newMigrationProvider(t, sqlDB)
	_, err = provider.DownTo(ctx, 28)
	require.NoError(t, err)
	assert.False(t, db.Migrator().HasTable("profiles"))
	assert.NotContains(t, jobColumnNames(t, sqlDB), "profile_id")

	_, err = provider.Up(ctx)
	require.NoError(t, err)
	assert.True(t, db.Migrator().HasTable("profiles"))
	assert.Contains(t, jobColumnNames(t, sqlDB), "profile_id")
}

func TestProfileRepository_FindByIDOrSlugOrNameQueryErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("slug lookup query error", func(t *testing.T) {
		db := setupProfileTestDB(t)
		repo := NewProfileRepository(db)
		var queries int
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:fail_slug", func(tx *gorm.DB) {
			queries++
			if queries == 2 {
				_ = tx.AddError(errors.New("slug query failed"))
			}
		}))
		_, err := repo.FindByIDOrSlugOrName(ctx, "missing")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "slug query failed")
	})

	t.Run("name lookup query error", func(t *testing.T) {
		db := setupProfileTestDB(t)
		repo := NewProfileRepository(db)
		var queries int
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:fail_name", func(tx *gorm.DB) {
			queries++
			if queries == 3 {
				_ = tx.AddError(errors.New("name query failed"))
			}
		}))
		_, err := repo.FindByIDOrSlugOrName(ctx, "missing")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "name query failed")
	})
}
