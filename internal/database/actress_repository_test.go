package database

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestActressRepository(t *testing.T) {
	ctx := context.TODO()
	db := openTestDB(t)
	repo := NewActressRepository(db)
	a := &models.Actress{DMMID: 12345, FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣", ThumbURL: "http://example.com/thumb.jpg"}
	require.NoError(t, repo.Create(ctx, a))
	assert.NotZero(t, a.ID)
	a.FirstName, a.LastName = "Updated", "Updated Name"
	require.NoError(t, repo.Update(ctx, a))
	found, err := repo.FindByJapaneseName(ctx, "波多野結衣")
	require.NoError(t, err)
	assert.Equal(t, "Updated", found.FirstName)
	_, err = repo.FindByJapaneseName(ctx, "存在しない女優")
	assert.Error(t, err)
	dup := &models.Actress{JapaneseName: "波多野結衣", FirstName: "Different", LastName: "Name"}
	require.NoError(t, repo.FindOrCreate(ctx, dup))
	assert.Equal(t, a.ID, dup.ID)
	fresh := &models.Actress{DMMID: 77777, JapaneseName: "新しい女優", FirstName: "New", LastName: "Actress"}
	require.NoError(t, repo.FindOrCreate(ctx, fresh))
	assert.NotZero(t, fresh.ID)
	for _, s := range []*models.Actress{
		{DMMID: 20001, JapaneseName: "山田花子", FirstName: "Hanako", LastName: "Yamada"},
		{DMMID: 20002, JapaneseName: "佐藤美咲", FirstName: "Misaki", LastName: "Sato"},
		{DMMID: 20003, JapaneseName: "田中優子", FirstName: "Yuko", LastName: "Tanaka"},
		{DMMID: 31001, JapaneseName: "小川あい", FirstName: "Ai", LastName: "Ogawa"},
		{DMMID: 31002, JapaneseName: "小川みゆ", FirstName: "Miyu", LastName: "Ogawa"},
	} {
		require.NoError(t, repo.Create(ctx, s))
	}
	page, err := repo.List(ctx, 3, 0)
	require.NoError(t, err)
	assert.Len(t, page, 3)
	_, err = repo.List(ctx, 3, 3)
	require.NoError(t, err)
	for _, q := range []string{"Hanako", "Sato", "田中", ""} {
		res, err := repo.Search(ctx, q)
		require.NoError(t, err)
		assert.NotEmpty(t, res)
	}
	noRes, err := repo.Search(ctx, "NonExistentActress12345")
	require.NoError(t, err)
	assert.Empty(t, noRes)
	p1, err := repo.ListCatalog(ctx, ActressCatalogQuery{Query: "小川", Limit: 1, Offset: 0})
	require.NoError(t, err)
	p2, err := repo.ListCatalog(ctx, ActressCatalogQuery{Query: "小川", Limit: 1, Offset: 1})
	require.NoError(t, err)
	require.Len(t, p1, 1)
	require.Len(t, p2, 1)
	assert.NotEqual(t, p1[0].ID, p2[0].ID)
	byDMM, err := repo.FindByDMMID(ctx, 12345)
	require.NoError(t, err)
	assert.Equal(t, "波多野結衣", byDMM.JapaneseName)
	_, err = repo.FindByDMMID(ctx, 0)
	assert.True(t, IsNotFound(err))
	_, err = repo.FindByDMMID(ctx, -1)
	assert.ErrorIs(t, err, ErrInvalidLookup)
	byName, err := repo.FindByFirstNameLastName(ctx, "Hanako", "Yamada")
	require.NoError(t, err)
	assert.Equal(t, "山田花子", byName.JapaneseName)
	_, err = repo.FindByFirstNameLastName(ctx, "Nonexistent", "Person")
	assert.True(t, IsNotFound(err))
}

func TestActressRepository_Merge_UpsertsSourceAliasEvenWhenAlreadyOnTarget(t *testing.T) {
	ctx := context.TODO()
	db := openTestDB(t)
	repo := NewActressRepository(db)
	target := &models.Actress{DMMID: 91001, FirstName: "Target", LastName: "Actress", JapaneseName: "ターゲット", Aliases: "SourceAlias"}
	source := &models.Actress{DMMID: 91002, FirstName: "Source", LastName: "Actress", JapaneseName: "ソース", Aliases: "SourceAlias"}
	require.NoError(t, repo.Create(ctx, target))
	require.NoError(t, repo.Create(ctx, source))
	mustCreate(t, db, &models.ActressAlias{AliasName: "SourceAlias", CanonicalName: "Old Canonical"})
	_, err := repo.Merge(ctx, target.ID, source.ID, map[string]string{"dmm_id": "target"})
	require.ErrorIs(t, err, ErrActressAliasOwnershipConflict)
	var alias models.ActressAlias
	require.NoError(t, db.DB.First(&alias, "alias_name = ?", "SourceAlias").Error)
	assert.Equal(t, "Old Canonical", alias.CanonicalName)
	require.NoError(t, db.DB.First(&models.Actress{}, source.ID).Error)
}

func TestNormalizeMergeResolutions(t *testing.T) {
	input := map[string]string{
		"invalid_field": "source",
	}
	_, err := normalizeMergeResolutions(input)
	assert.Error(t, err)
}

func TestSourceAliasesForUpsert(t *testing.T) {
	result := sourceAliasesForUpsert(
		[]string{"Canonical", "Alias1", "Alias1", "Alias2"},
		"Canonical",
	)
	assert.Contains(t, result, "Alias1")
	assert.Contains(t, result, "Alias2")
	assert.NotContains(t, result, "Canonical")
	count := 0
	for _, a := range result {
		if a == "Alias1" {
			count++
		}
	}
	assert.Equal(t, 1, count)
}

func TestActressCatalogErrors(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	require.NoError(t, db.Close())
	_, err := repo.Count(t.Context())
	require.Error(t, err)
	_, err = repo.ListAll(t.Context())
	require.Error(t, err)
	_, err = repo.List(t.Context(), 0, 0)
	require.Error(t, err)
}

func TestActressCatalogExcludesCandidates(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	verified := models.Actress{FirstName: "Catalog", LastName: "Identity"}
	candidate := models.Actress{FirstName: "Hidden", LastName: "Candidate", Origin: "scrape"}
	require.NoError(t, repo.Create(t.Context(), &verified))
	require.NoError(t, repo.Create(t.Context(), &candidate))
	require.True(t, verified.Verified)
	require.Equal(t, ActressOriginUser, verified.Origin)
	require.False(t, candidate.Verified)
	count, err := repo.Count(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	count, err = repo.CountCatalog(t.Context(), ActressCatalogQuery{Query: "Candidate"})
	require.NoError(t, err)
	require.Zero(t, count)
	lists := []func() ([]models.Actress, error){
		func() ([]models.Actress, error) { return repo.ListAll(t.Context()) },
		func() ([]models.Actress, error) { return repo.List(t.Context(), 10, 0) },
		func() ([]models.Actress, error) {
			return repo.ListCatalog(t.Context(), ActressCatalogQuery{Limit: 10, SortBy: "name", SortOrder: "asc"})
		},
		func() ([]models.Actress, error) { return repo.Search(t.Context(), "") },
		func() ([]models.Actress, error) { return repo.Search(t.Context(), "Catalog") },
	}
	for _, list := range lists {
		items, err := list()
		require.NoError(t, err)
		require.Len(t, items, 1)
		require.Equal(t, verified.ID, items[0].ID)
	}
	items, err := repo.ListCatalog(t.Context(), ActressCatalogQuery{Query: "Hidden", Limit: 10, SortBy: "name", SortOrder: "asc"})
	require.NoError(t, err)
	require.Empty(t, items)
}
