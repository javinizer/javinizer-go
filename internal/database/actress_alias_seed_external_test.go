package database_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

type stubActressAliasRepo struct {
	database.ActressAliasRepositoryInterface
	findByAlias func(context.Context, string) (*models.ActressAlias, error)
	create      func(context.Context, *models.ActressAlias) error
}

func (r *stubActressAliasRepo) FindByAliasName(ctx context.Context, name string) (*models.ActressAlias, error) {
	return r.findByAlias(ctx, name)
}

func (r *stubActressAliasRepo) Create(ctx context.Context, alias *models.ActressAlias) error {
	return r.create(ctx, alias)
}

func TestSeedDefaultActressAliases_ErrorPaths(t *testing.T) {
	var seen []string
	var created int
	repo := &stubActressAliasRepo{
		findByAlias: func(_ context.Context, name string) (*models.ActressAlias, error) {
			seen = append(seen, name)
			switch name {
			case "堤セリナ":
				return nil, errors.New("db down")
			case "与田さくら":
				return nil, database.ErrNotFound
			default:
				return nil, nil
			}
		},
		create: func(_ context.Context, _ *models.ActressAlias) error {
			created++
			return errors.New("create failed")
		},
	}
	database.SeedDefaultActressAliases(context.Background(), repo)
	assert.Equal(t, []string{"青木桃", "朝日芹奈", "堤セリナ", "与田さくら", "広瀬みつき"}, seen)
	assert.Equal(t, 1, created)
}
