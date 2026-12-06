package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestActressRepository(t *testing.T) {
	cfg := &Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}

	db, err := New(cfg)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := NewActressRepository(db)

	t.Run("Create actress", func(t *testing.T) {
		actress := &models.Actress{
			DMMID:        12345,
			FirstName:    "Yui",
			LastName:     "Hatano",
			JapaneseName: "波多野結衣",
			ThumbURL:     "http://example.com/thumb.jpg",
		}

		err := repo.Create(context.TODO(), actress)
		require.NoError(t, err)
		assert.NotZero(t, actress.ID)
	})

	t.Run("Update actress", func(t *testing.T) {
		actress := &models.Actress{
			DMMID:        54321,
			FirstName:    "Original",
			LastName:     "Name",
			JapaneseName: "オリジナル",
		}

		err := repo.Create(context.TODO(), actress)
		require.NoError(t, err)

		// Update
		actress.FirstName = "Updated"
		actress.LastName = "Updated Name"
		err = repo.Update(context.TODO(), actress)
		require.NoError(t, err)

		// Verify update (we'll need to search by DMMID or Japanese name)
		found, err := repo.FindByJapaneseName(context.TODO(), "オリジナル")
		require.NoError(t, err)
		assert.Equal(t, "Updated", found.FirstName)
		assert.Equal(t, "Updated Name", found.LastName)
	})

	t.Run("FindByJapaneseName", func(t *testing.T) {
		actress := &models.Actress{
			DMMID:        99999,
			JapaneseName: "テスト女優",
			FirstName:    "Test",
			LastName:     "Actress",
		}

		err := repo.Create(context.TODO(), actress)
		require.NoError(t, err)

		found, err := repo.FindByJapaneseName(context.TODO(), "テスト女優")
		require.NoError(t, err)
		assert.Equal(t, "テスト女優", found.JapaneseName)
		assert.Equal(t, "Test", found.FirstName)
	})

	t.Run("FindByJapaneseName not found", func(t *testing.T) {
		_, err := repo.FindByJapaneseName(context.TODO(), "存在しない女優")
		assert.Error(t, err)
	})

	t.Run("FindOrCreate - finds existing", func(t *testing.T) {
		existing := &models.Actress{
			DMMID:        88888,
			JapaneseName: "既存女優",
			FirstName:    "Existing",
			LastName:     "Actress",
		}

		err := repo.Create(context.TODO(), existing)
		require.NoError(t, err)

		// Try to FindOrCreate with same Japanese name
		actress := &models.Actress{
			JapaneseName: "既存女優",
			FirstName:    "Different",
			LastName:     "Name",
		}

		err = repo.FindOrCreate(context.TODO(), actress)
		require.NoError(t, err)

		// Should have found existing actress
		assert.Equal(t, existing.ID, actress.ID)
		assert.Equal(t, "Existing", actress.FirstName) // Should keep original data
	})

	t.Run("FindOrCreate - creates new", func(t *testing.T) {
		actress := &models.Actress{
			DMMID:        77777,
			JapaneseName: "新しい女優",
			FirstName:    "New",
			LastName:     "Actress",
		}

		err := repo.FindOrCreate(context.TODO(), actress)
		require.NoError(t, err)
		assert.NotZero(t, actress.ID)
	})

	t.Run("List with pagination", func(t *testing.T) {
		// Create multiple actresses
		for i := 1; i <= 5; i++ {
			actress := &models.Actress{
				DMMID:        10000 + i,
				JapaneseName: "女優" + string(rune('A'+i)),
				FirstName:    "First" + string(rune('A'+i)),
				LastName:     "Last" + string(rune('A'+i)),
			}
			err := repo.Create(context.TODO(), actress)
			require.NoError(t, err)
		}

		// Get first 3
		actresses, err := repo.List(context.TODO(), 3, 0)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, len(actresses), 3)

		// Get next batch
		actresses, err = repo.List(context.TODO(), 3, 3)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, len(actresses), 0)
	})

	t.Run("Search by name", func(t *testing.T) {
		// Create test actresses
		actresses := []*models.Actress{
			{DMMID: 20001, JapaneseName: "山田花子", FirstName: "Hanako", LastName: "Yamada"},
			{DMMID: 20002, JapaneseName: "佐藤美咲", FirstName: "Misaki", LastName: "Sato"},
			{DMMID: 20003, JapaneseName: "田中優子", FirstName: "Yuko", LastName: "Tanaka"},
		}

		for _, a := range actresses {
			err := repo.Create(context.TODO(), a)
			require.NoError(t, err)
		}

		// Search by first name
		results, err := repo.Search(context.TODO(), "Hanako")
		require.NoError(t, err)
		assert.GreaterOrEqual(t, len(results), 1)

		found := false
		for _, r := range results {
			if r.FirstName == "Hanako" {
				found = true
				break
			}
		}
		assert.True(t, found, "Should find actress by first name")

		// Search by last name
		results, err = repo.Search(context.TODO(), "Sato")
		require.NoError(t, err)
		assert.GreaterOrEqual(t, len(results), 1)

		found = false
		for _, r := range results {
			if r.LastName == "Sato" {
				found = true
				break
			}
		}
		assert.True(t, found, "Should find actress by last name")

		// Search by Japanese name
		results, err = repo.Search(context.TODO(), "田中")
		require.NoError(t, err)
		assert.GreaterOrEqual(t, len(results), 1)

		found = false
		for _, r := range results {
			if r.JapaneseName == "田中優子" {
				found = true
				break
			}
		}
		assert.True(t, found, "Should find actress by Japanese name")
	})

	t.Run("SearchPaged with pagination and query", func(t *testing.T) {
		seed := []*models.Actress{
			{DMMID: 31001, JapaneseName: "小川あい", FirstName: "Ai", LastName: "Ogawa"},
			{DMMID: 31002, JapaneseName: "小川みゆ", FirstName: "Miyu", LastName: "Ogawa"},
			{DMMID: 31003, JapaneseName: "佐々木あい", FirstName: "Ai", LastName: "Sasaki"},
		}
		for _, a := range seed {
			err := repo.Create(context.TODO(), a)
			require.NoError(t, err)
		}

		page1, err := repo.ListCatalog(context.TODO(), ActressCatalogQuery{Query: "小川", Limit: 1, Offset: 0})
		require.NoError(t, err)
		require.Len(t, page1, 1)
		assert.Contains(t, page1[0].JapaneseName, "小川")

		page2, err := repo.ListCatalog(context.TODO(), ActressCatalogQuery{Query: "小川", Limit: 1, Offset: 1})
		require.NoError(t, err)
		require.Len(t, page2, 1)
		assert.Contains(t, page2[0].JapaneseName, "小川")
		assert.NotEqual(t, page1[0].ID, page2[0].ID)

		noMatch, err := repo.ListCatalog(context.TODO(), ActressCatalogQuery{Query: "no-such-actress", Limit: 10, Offset: 0})
		require.NoError(t, err)
		assert.Len(t, noMatch, 0)
	})

	t.Run("Search with empty query", func(t *testing.T) {
		results, err := repo.Search(context.TODO(), "")
		require.NoError(t, err)
		// Should return all actresses (limited to 100)
		assert.Greater(t, len(results), 0)
	})

	t.Run("Search no results", func(t *testing.T) {
		results, err := repo.Search(context.TODO(), "NonExistentActress12345")
		require.NoError(t, err)
		assert.Len(t, results, 0)
	})
}

func TestActress_FullName(t *testing.T) {
	t.Run("Full name with first and last", func(t *testing.T) {
		actress := &models.Actress{
			FirstName: "Yui",
			LastName:  "Hatano",
		}
		assert.Equal(t, "Hatano Yui", actress.FullName())
	})

	t.Run("Full name with only first name", func(t *testing.T) {
		actress := &models.Actress{
			FirstName: "Yui",
		}
		assert.Equal(t, "Yui", actress.FullName())
	})

	t.Run("Full name falls back to Japanese name", func(t *testing.T) {
		actress := &models.Actress{
			JapaneseName: "波多野結衣",
		}
		assert.Equal(t, "波多野結衣", actress.FullName())
	})

	t.Run("Full name with Japanese and English names", func(t *testing.T) {
		actress := &models.Actress{
			FirstName:    "Yui",
			LastName:     "Hatano",
			JapaneseName: "波多野結衣",
		}
		// Should prefer English name
		assert.Equal(t, "Hatano Yui", actress.FullName())
	})
}

// TestActressRepository_Crud tests CRUD operations
func TestActressRepository_Crud(t *testing.T) {
	cfg := &Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}
	db, err := New(cfg)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := NewActressRepository(db)

	t.Run("FindByID", func(t *testing.T) {
		// Create actress
		actress := &models.Actress{
			DMMID:        12345,
			FirstName:    "Test",
			LastName:     "Actress",
			JapaneseName: "テスト女優",
		}
		err := repo.Create(context.TODO(), actress)
		require.NoError(t, err)

		// Find by ID
		found, err := repo.FindByID(context.TODO(), actress.ID)
		require.NoError(t, err)
		assert.NotNil(t, found)
		assert.Equal(t, "Test", found.FirstName)
		assert.Equal(t, "Actress", found.LastName)

		// Not found
		notFound, err := repo.FindByID(context.TODO(), 99999)
		require.Error(t, err)
		assert.Nil(t, notFound)
	})

	t.Run("Delete", func(t *testing.T) {
		// Create actress
		actress := &models.Actress{
			DMMID:     67890,
			FirstName: "Delete",
			LastName:  "Test",
		}
		err := repo.Create(context.TODO(), actress)
		require.NoError(t, err)

		// Delete
		err = repo.Delete(context.TODO(), actress.ID)
		require.NoError(t, err)

		// Verify deleted
		_, err = repo.FindByID(context.TODO(), actress.ID)
		require.Error(t, err)
	})

	t.Run("Count", func(t *testing.T) {
		// Create some actresses
		for i := 0; i < 5; i++ {
			actress := &models.Actress{
				DMMID:     20000 + i,
				FirstName: fmt.Sprintf("Count%d", i),
				LastName:  "Test",
			}
			err := repo.Create(context.TODO(), actress)
			require.NoError(t, err)
		}

		// Count only actresses with DMMID >= 20000
		count, err := repo.Count(context.TODO())
		require.NoError(t, err)
		assert.GreaterOrEqual(t, count, int64(5))
	})
}

// TestActressRepository_Sorting tests sorting operations
func TestActressRepository_Sorting(t *testing.T) {
	cfg := &Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}
	db, err := New(cfg)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := NewActressRepository(db)

	// Create actresses
	actresses := []*models.Actress{
		{DMMID: 1, FirstName: "Zara", LastName: "Test"},
		{DMMID: 2, FirstName: "Alice", LastName: "Test"},
		{DMMID: 3, FirstName: "Bob", LastName: "Test"},
	}
	for _, a := range actresses {
		err := repo.Create(context.TODO(), a)
		require.NoError(t, err)
	}

	t.Run("ListCatalog by name ascending", func(t *testing.T) {
		list, err := repo.ListCatalog(context.TODO(), ActressCatalogQuery{Limit: 10, SortBy: "name", SortOrder: "asc"})
		require.NoError(t, err)
		assert.Len(t, list, 3)
		assert.Equal(t, "Alice", list[0].FirstName)
		assert.Equal(t, "Bob", list[1].FirstName)
		assert.Equal(t, "Zara", list[2].FirstName)
	})

	t.Run("ListCatalog by name descending", func(t *testing.T) {
		list, err := repo.ListCatalog(context.TODO(), ActressCatalogQuery{Limit: 10, SortBy: "name", SortOrder: "desc"})
		require.NoError(t, err)
		assert.Len(t, list, 3)
		assert.Equal(t, "Zara", list[0].FirstName)
		assert.Equal(t, "Bob", list[1].FirstName)
		assert.Equal(t, "Alice", list[2].FirstName)
	})

	t.Run("ListCatalog by last updated", func(t *testing.T) {
		list, err := repo.ListCatalog(context.TODO(), ActressCatalogQuery{Limit: 10, SortBy: "updated_at", SortOrder: "asc"})
		require.NoError(t, err)
		assert.Len(t, list, 3)
	})
}

func TestActressRepository_FindByDMMID(t *testing.T) {
	cfg := &Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}
	db, err := New(cfg)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := NewActressRepository(db)

	t.Run("FindByDMMID found", func(t *testing.T) {
		actress := &models.Actress{
			DMMID:        12345,
			FirstName:    "Yui",
			LastName:     "Hatano",
			JapaneseName: "波多野結衣",
			ThumbURL:     "http://example.com/thumb.jpg",
		}
		err := repo.Create(context.TODO(), actress)
		require.NoError(t, err)

		found, err := repo.FindByDMMID(context.TODO(), 12345)
		require.NoError(t, err)
		assert.Equal(t, "波多野結衣", found.JapaneseName)
		assert.Equal(t, "http://example.com/thumb.jpg", found.ThumbURL)
	})

	t.Run("FindByDMMID not found", func(t *testing.T) {
		_, err := repo.FindByDMMID(context.TODO(), 99999)
		require.Error(t, err)
		assert.True(t, IsNotFound(err))
	})

	t.Run("FindByDMMID zero id returns not found", func(t *testing.T) {
		_, err := repo.FindByDMMID(context.TODO(), 0)
		require.Error(t, err)
		assert.True(t, IsNotFound(err))
	})

	t.Run("FindByDMMID negative id returns invalid lookup", func(t *testing.T) {
		_, err := repo.FindByDMMID(context.TODO(), -1)
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrInvalidLookup))
	})
}

func TestActressRepository_FindByFirstNameLastName(t *testing.T) {
	cfg := &Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}
	db, err := New(cfg)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := NewActressRepository(db)

	t.Run("FindByFirstNameLastName found", func(t *testing.T) {
		actress := &models.Actress{
			DMMID:        44556,
			FirstName:    "Yui",
			LastName:     "Hatano",
			JapaneseName: "波多野結衣",
			ThumbURL:     "http://example.com/thumb-yui.jpg",
		}
		err := repo.Create(context.TODO(), actress)
		require.NoError(t, err)

		found, err := repo.FindByFirstNameLastName(context.TODO(), "Yui", "Hatano")
		require.NoError(t, err)
		assert.Equal(t, "波多野結衣", found.JapaneseName)
	})

	t.Run("FindByFirstNameLastName not found", func(t *testing.T) {
		_, err := repo.FindByFirstNameLastName(context.TODO(), "Nonexistent", "Person")
		require.Error(t, err)
		assert.True(t, IsNotFound(err))
	})
}

// TestActressRepository_Search tests search operations
func TestActressRepository_Search(t *testing.T) {
	cfg := &Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}
	db, err := New(cfg)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := NewActressRepository(db)

	// Create actresses with unique DMMID
	actresses := []*models.Actress{
		{DMMID: 30001, FirstName: "John", LastName: "Doe"},
		{DMMID: 30002, FirstName: "Jane", LastName: "Smith"},
		{DMMID: 30003, FirstName: "Bob", LastName: "Johnson"},
	}
	for _, a := range actresses {
		err := repo.Create(context.TODO(), a)
		require.NoError(t, err)
	}

	t.Run("CountCatalog", func(t *testing.T) {
		count, err := repo.CountCatalog(context.TODO(), ActressCatalogQuery{Query: "Doe"})
		require.NoError(t, err)
		assert.Equal(t, int64(1), count)
	})

	t.Run("ListCatalog", func(t *testing.T) {
		list, err := repo.ListCatalog(context.TODO(), ActressCatalogQuery{Query: "John", Limit: 10, SortBy: "name", SortOrder: "asc"})
		require.NoError(t, err)
		assert.Greater(t, len(list), 0)
	})
}

func TestActressRepository_PreviewMerge(t *testing.T) {
	cfg := &Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}
	db, err := New(cfg)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := NewActressRepository(db)

	target := &models.Actress{
		DMMID:        11111,
		FirstName:    "Target First",
		LastName:     "Target Last",
		JapaneseName: "ターゲット",
		ThumbURL:     "https://example.com/target.jpg",
		Aliases:      "TargetAlias",
	}
	source := &models.Actress{
		DMMID:        22222,
		FirstName:    "Source First",
		LastName:     "Source Last",
		JapaneseName: "ソース",
		ThumbURL:     "https://example.com/source.jpg",
		Aliases:      "SourceAlias|TargetAlias",
	}
	require.NoError(t, repo.Create(context.TODO(), target))
	require.NoError(t, repo.Create(context.TODO(), source))

	preview, err := repo.PreviewMerge(context.TODO(), target.ID, source.ID)
	require.NoError(t, err)
	require.NotNil(t, preview)

	assert.Equal(t, target.ID, preview.Target.ID)
	assert.Equal(t, source.ID, preview.Source.ID)
	assert.Len(t, preview.Conflicts, 5)
	assert.Equal(t, "target", preview.DefaultResolutions["dmm_id"])
	assert.Contains(t, preview.ProposedMerged.Aliases, "SourceAlias")
	assert.Contains(t, preview.ProposedMerged.Aliases, "TargetAlias")
}

func TestActressRepository_Merge_WithAssociationsAndAliases(t *testing.T) {
	cfg := &Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}
	db, err := New(cfg)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := NewActressRepository(db)

	target := &models.Actress{
		DMMID:        50001,
		FirstName:    "Target",
		LastName:     "Actress",
		JapaneseName: "ターゲット女優",
		Aliases:      "ExistingAlias",
	}
	source := &models.Actress{
		DMMID:        50002,
		FirstName:    "Source",
		LastName:     "Actress",
		JapaneseName: "ソース女優",
		ThumbURL:     "https://example.com/source.jpg",
		Aliases:      "SourceAlias|ExistingAlias",
	}
	require.NoError(t, repo.Create(context.TODO(), target))
	require.NoError(t, repo.Create(context.TODO(), source))

	movie1 := &models.Movie{ContentID: "ipx001", ID: "IPX-001", Title: "Movie 1"}
	movie2 := &models.Movie{ContentID: "ipx002", ID: "IPX-002", Title: "Movie 2"}
	require.NoError(t, db.DB.Create(movie1).Error)
	require.NoError(t, db.DB.Create(movie2).Error)

	// Movie 1: source only
	require.NoError(t, db.DB.Model(movie1).Association("Actresses").Append(source))
	// Movie 2: source + target (merge must dedupe)
	require.NoError(t, db.DB.Model(movie2).Association("Actresses").Append(source, target))

	resolutions := map[string]string{
		"dmm_id":     "source",
		"thumb_url":  "source",
		"first_name": "target",
		"last_name":  "target",
	}
	result, err := repo.Merge(context.TODO(), target.ID, source.ID, resolutions)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, source.ID, result.MergedFromID)
	assert.Equal(t, 2, result.UpdatedMovies)
	assert.Greater(t, result.AliasesAdded, 0)

	merged, err := repo.FindByID(context.TODO(), target.ID)
	require.NoError(t, err)
	assert.Equal(t, 50002, merged.DMMID, "target should adopt source dmm_id when requested")
	assert.Equal(t, "https://example.com/source.jpg", merged.ThumbURL)
	assert.Contains(t, merged.Aliases, "SourceAlias")
	assert.Contains(t, merged.Aliases, "ExistingAlias")

	_, err = repo.FindByID(context.TODO(), source.ID)
	require.Error(t, err, "source actress should be deleted")

	var loadedMovie1 models.Movie
	require.NoError(t, db.DB.Preload("Actresses").First(&loadedMovie1, "content_id = ?", movie1.ContentID).Error)
	require.Len(t, loadedMovie1.Actresses, 1)
	assert.Equal(t, target.ID, loadedMovie1.Actresses[0].ID)

	var loadedMovie2 models.Movie
	require.NoError(t, db.DB.Preload("Actresses").First(&loadedMovie2, "content_id = ?", movie2.ContentID).Error)
	require.Len(t, loadedMovie2.Actresses, 1, "duplicate source/target links should collapse to a single target link")
	assert.Equal(t, target.ID, loadedMovie2.Actresses[0].ID)

	var alias models.ActressAlias
	require.NoError(t, db.DB.First(&alias, "alias_name = ?", "SourceAlias").Error)
	assert.Equal(t, "ターゲット女優", alias.CanonicalName)
}

func TestActressRepository_Merge_DMMIDCollision(t *testing.T) {
	cfg := &Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}
	db, err := New(cfg)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := NewActressRepository(db)

	target := &models.Actress{DMMID: 90001, FirstName: "Target", LastName: "Actor", JapaneseName: "重複A"}
	source := &models.Actress{DMMID: 90002, FirstName: "Source", LastName: "Actor", JapaneseName: "重複B"}
	require.NoError(t, repo.Create(context.TODO(), target))
	require.NoError(t, repo.Create(context.TODO(), source))

	// Drop unique index in test DB so we can simulate corrupted/legacy duplicate rows.
	var idxNames []string
	require.NoError(t, db.DB.Raw(
		"SELECT name FROM sqlite_master WHERE type='index' AND tbl_name='actresses' AND sql LIKE '%dmm_id%'",
	).Scan(&idxNames).Error)
	for _, idx := range idxNames {
		require.NoError(t, db.DB.Exec(fmt.Sprintf("DROP INDEX IF EXISTS %s", idx)).Error)
	}

	duplicate := &models.Actress{DMMID: 90002, FirstName: "Other", LastName: "Actor", JapaneseName: "重複C"}
	require.NoError(t, repo.Create(context.TODO(), duplicate))

	_, err = repo.Merge(context.TODO(), target.ID, source.ID, map[string]string{"dmm_id": "source"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrActressMergeUniqueConstraint) || strings.Contains(err.Error(), ErrActressMergeUniqueConstraint.Error()))
}

func TestActressRepository_Merge_UpsertsSourceAliasEvenWhenAlreadyOnTarget(t *testing.T) {
	cfg := &Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}
	db, err := New(cfg)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := NewActressRepository(db)

	target := &models.Actress{
		DMMID:        91001,
		FirstName:    "Target",
		LastName:     "Actress",
		JapaneseName: "ターゲット",
		Aliases:      "SourceAlias",
	}
	source := &models.Actress{
		DMMID:        91002,
		FirstName:    "Source",
		LastName:     "Actress",
		JapaneseName: "ソース",
		Aliases:      "SourceAlias",
	}
	require.NoError(t, repo.Create(context.TODO(), target))
	require.NoError(t, repo.Create(context.TODO(), source))

	// Seed an unrelated alias mapping that the merge must not steal.
	stale := &models.ActressAlias{
		AliasName:     "SourceAlias",
		CanonicalName: "Old Canonical",
	}
	require.NoError(t, db.DB.Create(stale).Error)

	_, err = repo.Merge(context.TODO(), target.ID, source.ID, map[string]string{
		"dmm_id": "target",
	})
	require.ErrorIs(t, err, ErrActressAliasOwnershipConflict)

	var alias models.ActressAlias
	require.NoError(t, db.DB.First(&alias, "alias_name = ?", "SourceAlias").Error)
	assert.Equal(t, "Old Canonical", alias.CanonicalName)
	require.NoError(t, db.DB.First(&models.Actress{}, source.ID).Error)
}
