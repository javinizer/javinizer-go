package database

import (
	"context"
	"fmt"

	"gorm.io/gorm/clause"
)

type replacementRepoSpec[T any] struct {
	entityName string
	updateCols []string
	newEntity  func() T
	originalOf func(*T) string
	replOf     func(*T) string
	setUpdated func(*T, *DB)
}

type replacementRepoBase[T any] struct {
	*BaseRepository[T, uint]
	spec replacementRepoSpec[T]
}

func newReplacementRepoBase[T any](db *DB, spec replacementRepoSpec[T]) replacementRepoBase[T] {
	return replacementRepoBase[T]{
		BaseRepository: NewBaseRepository[T, uint](
			db, spec.entityName,
			func(g T) string { return spec.originalOf(&g) },
			WithNewEntity[T, uint](spec.newEntity),
		),
		spec: spec,
	}
}

func (r *replacementRepoBase[T]) create(ctx context.Context, replacement *T) error {
	return WrapDuplicateKey(r.Create(ctx, replacement))
}

func (r *replacementRepoBase[T]) upsert(ctx context.Context, replacement *T) error {
	r.spec.setUpdated(replacement, r.GetDB())
	if err := retryOnLocked(func() error {
		return r.GetDB().WithContext(ctx).Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "original"}},
			DoUpdates: clause.AssignmentColumns(r.spec.updateCols),
		}, clause.Returning{}).Create(replacement).Error
	}); err != nil {
		orig := r.spec.originalOf(replacement)
		op := "create"
		if _, findErr := r.findByOriginal(ctx, orig); findErr == nil {
			op = "update"
		}
		return wrapDBErr(op, fmt.Sprintf("%s %s", r.spec.entityName, orig), err)
	}
	return nil
}

func (r *replacementRepoBase[T]) findByOriginal(ctx context.Context, original string) (*T, error) {
	var replacement T
	if err := r.GetDB().WithContext(ctx).First(&replacement, "original = ?", original).Error; err != nil {
		return nil, wrapDBErr("find", fmt.Sprintf("%s %s", r.spec.entityName, original), err)
	}
	return &replacement, nil
}

func (r *replacementRepoBase[T]) deleteByOriginal(ctx context.Context, original string) error {
	var zero T
	if err := r.GetDB().WithContext(ctx).Delete(&zero, "original = ?", original).Error; err != nil {
		return wrapDBErr("delete", fmt.Sprintf("%s %s", r.spec.entityName, original), err)
	}
	return nil
}

func (r *replacementRepoBase[T]) getReplacementMap(ctx context.Context) (map[string]string, error) {
	replacements, err := r.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	result := make(map[string]string)
	for i := range replacements {
		item := &replacements[i]
		result[r.spec.originalOf(item)] = r.spec.replOf(item)
	}
	return result, nil
}
