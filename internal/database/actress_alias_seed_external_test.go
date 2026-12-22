package database_test

import (
	"context"
	"errors"
	"testing"

	"github.com/javinizer/javinizer-go/internal/database"
	mocks "github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/stretchr/testify/mock"
)

func TestSeedDefaultActressAliases_ErrorPaths(t *testing.T) {
	repo := mocks.NewMockActressAliasRepositoryInterface(t)
	repo.EXPECT().FindByAliasName(mock.Anything, "青木桃").Return(nil, nil)
	repo.EXPECT().FindByAliasName(mock.Anything, "朝日芹奈").Return(nil, nil)
	repo.EXPECT().FindByAliasName(mock.Anything, "堤セリナ").Return(nil, errors.New("db down"))
	repo.EXPECT().FindByAliasName(mock.Anything, "与田さくら").Return(nil, database.ErrNotFound)
	repo.EXPECT().Create(mock.Anything, mock.Anything).Return(errors.New("create failed"))
	repo.EXPECT().FindByAliasName(mock.Anything, "広瀬みつき").Return(nil, nil)
	database.SeedDefaultActressAliases(context.Background(), repo)
}
