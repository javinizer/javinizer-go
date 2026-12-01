package database

import (
	"context"

	"github.com/javinizer/javinizer-go/internal/models"
)

// actressDMMIDLookup adapts an actress repository to models.ActressDMMIDLookup.
type actressDMMIDLookup struct {
	repo interface {
		FindByDMMID(ctx context.Context, dmmID int) (*models.Actress, error)
	}
}

// NewActressDMMIDLookup returns a lookup that reports an unknown DMM ID as
// (nil, nil), so callers can tell "no such actress" from a failed query.
func NewActressDMMIDLookup(repo interface {
	FindByDMMID(ctx context.Context, dmmID int) (*models.Actress, error)
}) models.ActressDMMIDLookup {
	return actressDMMIDLookup{repo: repo}
}

func (l actressDMMIDLookup) FindByDMMID(ctx context.Context, dmmID int) (*models.Actress, error) {
	actress, err := l.repo.FindByDMMID(ctx, dmmID)
	if IsNotFound(err) {
		return nil, nil
	}
	return actress, err
}
