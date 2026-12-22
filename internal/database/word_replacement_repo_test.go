package database

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWordReplacementRepository_Delete(t *testing.T) {
	t.Parallel()
	db := openTestDB(t)
	repo := NewWordReplacementRepository(db)
	require.NoError(t, repo.Create(context.TODO(), &models.WordReplacement{Original: "K**l", Replacement: "Kill"}))
	err := repo.Delete(context.TODO(), "K**l")
	require.NoError(t, err)
	_, err = repo.FindByOriginal(context.TODO(), "K**l")
	assert.Error(t, err)
}

func TestWordReplacementRepository_DeleteByID(t *testing.T) {
	t.Parallel()
	db := openTestDB(t)
	repo := NewWordReplacementRepository(db)
	wr := &models.WordReplacement{Original: "B***d", Replacement: "Blood"}
	require.NoError(t, repo.Create(context.TODO(), wr))
	err := repo.DeleteByID(context.TODO(), wr.ID)
	require.NoError(t, err)
	_, err = repo.FindByID(context.TODO(), wr.ID)
	assert.Error(t, err)
}

func TestWordReplacementRepository_GetReplacementMap(t *testing.T) {
	t.Parallel()
	db := openTestDB(t)
	repo := NewWordReplacementRepository(db)
	require.NoError(t, repo.Create(context.TODO(), &models.WordReplacement{Original: "F***", Replacement: "Fuck"}))
	require.NoError(t, repo.Create(context.TODO(), &models.WordReplacement{Original: "R**e", Replacement: "Rape"}))
	m, err := repo.GetReplacementMap(context.TODO())
	require.NoError(t, err)
	assert.Equal(t, "Fuck", m["F***"])
	assert.Equal(t, "Rape", m["R**e"])
	assert.Len(t, m, 2)
}

func TestIsDefaultWordReplacement(t *testing.T) {
	assert.True(t, IsDefaultWordReplacement("R**e"))
	assert.True(t, IsDefaultWordReplacement("F***"))
	assert.False(t, IsDefaultWordReplacement("nonexistent"))
	assert.False(t, IsDefaultWordReplacement(""))
}

func TestWordReplacement_MatchMode_NormalizationAndValidation(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewWordReplacementRepository(db)
	ctx := context.Background()
	plain := &models.WordReplacement{Original: "norm-cjk", Replacement: "v1"}
	require.NoError(t, repo.Create(ctx, plain))
	stored, err := repo.FindByOriginal(ctx, "norm-cjk")
	require.NoError(t, err)
	assert.Equal(t, models.MatchModeLiteral, stored.MatchMode)
	wild := &models.WordReplacement{Original: "wild-one", Replacement: "v2", MatchMode: models.MatchModeWildcard}
	require.NoError(t, repo.Create(ctx, wild))
	stored, err = repo.FindByOriginal(ctx, "wild-one")
	require.NoError(t, err)
	assert.Equal(t, models.MatchModeWildcard, stored.MatchMode)
	bad := &models.WordReplacement{Original: "bad-one", Replacement: "v3", MatchMode: "regex"}
	require.Error(t, repo.Create(ctx, bad))
	_, err = repo.FindByOriginal(ctx, "bad-one")
	require.True(t, IsNotFound(err))
	flip := &models.WordReplacement{Original: "wild-one", Replacement: "v2"}
	require.NoError(t, repo.Upsert(ctx, flip))
	stored, err = repo.FindByOriginal(ctx, "wild-one")
	require.NoError(t, err)
	assert.Equal(t, models.MatchModeLiteral, stored.MatchMode)
	entries, err := repo.GetReplacementEntries(ctx)
	require.NoError(t, err)
	byOrig := map[string]string{}
	for _, e := range entries {
		byOrig[e.Original] = e.MatchMode
	}
	assert.Equal(t, models.MatchModeLiteral, byOrig["norm-cjk"])
}

func TestWordReplacement_UpsertRejectsUnknownMode(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewWordReplacementRepository(db)
	bad := &models.WordReplacement{Original: "upsert-bad", Replacement: "v", MatchMode: "regex"}
	require.Error(t, repo.Upsert(context.Background(), bad))
	_, err := repo.FindByOriginal(context.Background(), "upsert-bad")
	require.True(t, IsNotFound(err))
}
