package database

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestProfileRepository_CRUDAndLookup(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	repo := db.Repositories().ProfileRepo
	require.NotNil(t, repo)
	plan := `{"version":1,"video_operation":"organize","destination":"/movies","nfo_output":"write","media_policy":"missing"}`
	p1 := &models.Profile{ID: "prof-1", Slug: "anime-4k", Name: "Zeta Anime", Description: "4K profile", SourceDir: "/incoming/anime", DestinationDir: "/library/anime", DefaultApplyPlan: &plan, SelectedScrapers: `["r18dev","dmm"]`, Overrides: `{"output":{"rename_file":false}}`}
	require.NoError(t, repo.Create(ctx, p1))
	assert.Equal(t, uint64(1), p1.Version)
	p2 := &models.Profile{ID: "prof-2", Slug: "vr-set", Name: "Alpha VR"}
	require.NoError(t, repo.Create(ctx, p2))
	assert.Equal(t, "{}", p2.Overrides)
	err := repo.Create(ctx, &models.Profile{ID: "prof-dup", Slug: "anime-4k", Name: "Other"})
	require.ErrorIs(t, err, ErrDuplicateKey)
	assert.True(t, IsDuplicateKey(err))
	gotByID, err := repo.FindByID(ctx, "prof-1")
	require.NoError(t, err)
	assert.Equal(t, plan, *gotByID.DefaultApplyPlan)
	gotBySlug, err := repo.FindBySlug(ctx, "  ANIME-4K ")
	require.NoError(t, err)
	assert.Equal(t, "prof-1", gotBySlug.ID)
	for _, lookupErr := range []error{
		func() error { _, e := repo.FindBySlug(ctx, ""); return e }(),
		func() error { _, e := repo.FindBySlug(ctx, "missing-slug"); return e }(),
		func() error { _, e := repo.FindByID(ctx, "missing-id"); return e }(),
	} {
		assert.True(t, IsNotFound(lookupErr))
	}
	list, err := repo.List(ctx)
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, "Alpha VR", list[0].Name)
	prevUpdated := gotByID.UpdatedAt
	time.Sleep(5 * time.Millisecond)
	gotByID.Name, gotByID.Description, gotByID.DefaultApplyPlan, gotByID.Overrides = "Beta Anime", "Updated", nil, ""
	require.NoError(t, repo.Update(ctx, gotByID))
	assert.Equal(t, uint64(2), gotByID.Version)
	assert.True(t, gotByID.UpdatedAt.After(prevUpdated))
	assert.Equal(t, "{}", gotByID.Overrides)
	require.NoError(t, repo.Delete(ctx, "prof-1"))
	_, err = repo.FindByID(ctx, "prof-1")
	assert.True(t, IsNotFound(err))
	require.NoError(t, repo.Delete(ctx, "non-existent"))
}

func TestProfileRepository_FindByIDOrSlugOrNamePrecedenceAndErrors(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	repo := NewProfileRepository(db)
	for _, p := range []*models.Profile{
		{ID: "shared-key", Slug: "id-owner", Name: "ID Owner"},
		{ID: "slug-owner-id", Slug: "match-slug", Name: "Slug Owner"},
		{ID: "name-owner-id", Slug: "name-owner-slug", Name: "Exact Name"},
		{ID: "shadow-id", Slug: "shadow-slug", Name: "shared-key"},
	} {
		require.NoError(t, repo.Create(ctx, p))
	}
	for _, tc := range []struct{ key, want string }{
		{"shared-key", "shared-key"},
		{"MATCH-SLUG", "slug-owner-id"},
		{"exact name", "name-owner-id"},
	} {
		found, err := repo.FindByIDOrSlugOrName(ctx, tc.key)
		require.NoError(t, err)
		assert.Equal(t, tc.want, found.ID)
	}
	for _, missing := range []string{"   ", "does-not-exist"} {
		_, err := repo.FindByIDOrSlugOrName(ctx, missing)
		require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	}
	for _, failAt := range []int{2, 3} {
		db2 := openTestDB(t)
		var queries int
		require.NoError(t, db2.Callback().Query().Before("gorm:query").Register("test:fail_lookup", func(tx *gorm.DB) {
			queries++
			if queries == failAt {
				_ = tx.AddError(errors.New("lookup query failed"))
			}
		}))
		_, err := NewProfileRepository(db2).FindByIDOrSlugOrName(ctx, "missing")
		require.ErrorContains(t, err, "lookup query failed")
	}
}

func TestProfileRepository_UpdateVersionAtomicityAndErrors(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	repo := NewProfileRepository(db)
	require.Error(t, repo.Create(ctx, nil))
	require.Error(t, repo.Update(ctx, nil))
	err := repo.Update(ctx, &models.Profile{ID: "missing", Slug: "missing", Name: "Missing"})
	assert.True(t, IsNotFound(err))
	p := &models.Profile{ID: "concurrent", Slug: "concurrent", Name: "Concurrent"}
	other := &models.Profile{ID: "other", Slug: "other", Name: "Other"}
	require.NoError(t, repo.Create(ctx, p))
	require.NoError(t, repo.Create(ctx, other))
	dupUpdate := *other
	dupUpdate.Slug = p.Slug
	err = repo.Update(ctx, &dupUpdate)
	assert.True(t, IsDuplicateKey(err))
	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cp := *p
			cp.Description = time.Now().Format(time.RFC3339Nano)
			errs <- repo.Update(ctx, &cp)
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		require.NoError(t, e)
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
	ctx := context.Background()
	db := openTestDB(t)
	repo := NewJobRepository(db)
	job := &models.Job{ID: "job-profile-1", Status: models.JobStatusPending, ProfileID: "prof-1", Files: "[]", Results: "{}", Excluded: "{}", FileMatchInfo: "{}", StartedAt: time.Now().UTC()}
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
	raw, err := json.Marshal(loaded3)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"profile_id":"prof-3"`)
}
