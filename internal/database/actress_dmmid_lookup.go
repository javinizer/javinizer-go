package database

import (
	"context"
	"reflect"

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
// A nil repo, including a typed nil, yields a nil lookup so callers' nil
// checks skip the lookup instead of panicking.
func NewActressDMMIDLookup(repo interface {
	FindByDMMID(ctx context.Context, dmmID int) (*models.Actress, error)
}) models.ActressDMMIDLookup {
	if repo == nil {
		return nil
	}
	if v := reflect.ValueOf(repo); v.Kind() == reflect.Pointer && v.IsNil() {
		return nil
	}
	return actressDMMIDLookup{repo: repo}
}

func (l actressDMMIDLookup) FindByDMMID(ctx context.Context, dmmID int) (*models.Actress, error) {
	actress, err := l.repo.FindByDMMID(ctx, dmmID)
	if IsNotFound(err) {
		return nil, nil
	}
	return actress, err
}
