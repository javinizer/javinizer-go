package database

import (
	"context"
	"errors"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type dmmIDRepoFunc func(ctx context.Context, dmmID int) (*models.Actress, error)

func (f dmmIDRepoFunc) FindByDMMID(ctx context.Context, dmmID int) (*models.Actress, error) {
	return f(ctx, dmmID)
}

func TestActressDMMIDLookup(t *testing.T) {
	stored := &models.Actress{DMMID: 7, ThumbURL: "https://example.invalid/7.jpg"}
	boom := errors.New("database is locked")
	tests := []struct {
		name    string
		repo    dmmIDRepoFunc
		want    *models.Actress
		wantErr error
	}{
		{name: "found", repo: func(context.Context, int) (*models.Actress, error) { return stored, nil }, want: stored},
		{name: "not found is not an error", repo: func(context.Context, int) (*models.Actress, error) {
			return nil, wrapDBErr("find", "actress", ErrNotFound)
		}},
		{name: "query failure is kept", repo: func(context.Context, int) (*models.Actress, error) { return nil, boom }, wantErr: boom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NewActressDMMIDLookup(tt.repo).FindByDMMID(context.Background(), 7)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestNewActressDMMIDLookupNilRepo(t *testing.T) {
	assert.Nil(t, NewActressDMMIDLookup(nil))
	var repo *ActressRepository
	assert.Nil(t, NewActressDMMIDLookup(repo))
}
