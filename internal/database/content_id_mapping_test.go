package database

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContentIDMappingRepository(t *testing.T) {
	cfg := &Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}
	db, err := New(cfg)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	err = db.RunMigrationsOnStartup(context.Background())
	require.NoError(t, err)
	repo := NewContentIDMappingRepository(db)
	t.Run("Create normalizes search ID to uppercase", func(t *testing.T) {
		mapping := &models.ContentIDMapping{
			SearchID:  "abc-123",
			ContentID: "abc00123",
			Source:    "dmm",
		}
		err := repo.Create(context.TODO(), mapping)
		require.NoError(t, err)
		found, err := repo.FindBySearchID(context.TODO(), "ABC-123")
		require.NoError(t, err)
		assert.Equal(t, "ABC-123", found.SearchID)
	})
	t.Run("FindBySearchID with non-existent ID", func(t *testing.T) {
		_, err := repo.FindBySearchID(context.TODO(), "NONEXISTENT-999")
		assert.Error(t, err, "Should return error for non-existent mapping")
	})
	t.Run("Delete non-existent mapping", func(t *testing.T) {
		err := repo.Delete(context.TODO(), "NONEXISTENT-999")
		assert.NoError(t, err)
	})
	t.Run("GetAll with empty database", func(t *testing.T) {
		db2 := newDatabaseTestDB(t)
		repo2 := NewContentIDMappingRepository(db2)
		all, err := repo2.GetAll(context.TODO())
		require.NoError(t, err)
		assert.Len(t, all, 0)
	})
}
