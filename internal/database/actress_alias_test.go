package database

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSeedDefaultActressAliases(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewActressAliasRepository(db)
	SeedDefaultActressAliases(context.TODO(), repo)
	m, err := repo.GetAliasMap(context.TODO())
	require.NoError(t, err)
	assert.NotEmpty(t, m)
	assert.Equal(t, "新セリナ", m["青木桃"])
	assert.Equal(t, "新セリナ", m["朝日芹奈"])
	assert.Equal(t, "新セリナ", m["堤セリナ"])
	assert.Equal(t, "尾崎えりか", m["与田さくら"])
	assert.Equal(t, "日向ゆら", m["広瀬みつき"])
}

func TestSeedDefaultActressAliases_Idempotent(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewActressAliasRepository(db)
	SeedDefaultActressAliases(context.TODO(), repo)
	list1, err := repo.List(context.TODO())
	require.NoError(t, err)
	SeedDefaultActressAliases(context.TODO(), repo)
	list2, err := repo.List(context.TODO())
	require.NoError(t, err)
	assert.Equal(t, len(list1), len(list2), "seeding twice should not duplicate entries")
}

func TestGetAliasGroup(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewActressAliasRepository(db)
	seed := []models.ActressAlias{
		{AliasName: "青木桃", CanonicalName: "新セリナ"},
		{AliasName: "朝日芹奈", CanonicalName: "新セリナ"},
		{AliasName: "堤セリナ", CanonicalName: "新セリナ"},
		{AliasName: "与田さくら", CanonicalName: "尾崎えりか"},
	}
	for _, a := range seed {
		require.NoError(t, repo.Create(context.TODO(), &a))
	}
	t.Run("unknown name returns empty group", func(t *testing.T) {
		g, err := repo.GetAliasGroup(context.TODO(), "弥生みづき")
		require.NoError(t, err)
		assert.Empty(t, g.Canonical)
		assert.Empty(t, g.Names)
	})
	t.Run("empty name returns empty group", func(t *testing.T) {
		g, err := repo.GetAliasGroup(context.TODO(), "   ")
		require.NoError(t, err)
		assert.Empty(t, g.Canonical)
		assert.Empty(t, g.Names)
	})
	t.Run("alias equal to canonical is deduplicated", func(t *testing.T) {
		require.NoError(t, repo.Create(context.TODO(), &models.ActressAlias{
			AliasName: "新セリナ", CanonicalName: "新セリナ",
		}))
		g, err := repo.GetAliasGroup(context.TODO(), "新セリナ")
		require.NoError(t, err)
		assert.Equal(t, "新セリナ", g.Canonical)
		count := 0
		for _, n := range g.Names {
			if n == "新セリナ" {
				count++
			}
		}
		assert.Equal(t, 1, count, "canonical must not be duplicated when it also appears as an alias")
	})
	t.Run("empty alias name is skipped", func(t *testing.T) {
		require.NoError(t, repo.Create(context.TODO(), &models.ActressAlias{
			AliasName: "", CanonicalName: "尾崎えりか",
		}))
		g, err := repo.GetAliasGroup(context.TODO(), "尾崎えりか")
		require.NoError(t, err)
		assert.Equal(t, "尾崎えりか", g.Canonical)
		assert.NotContains(t, g.Names, "", "empty alias names must not appear in the group")
	})
}
