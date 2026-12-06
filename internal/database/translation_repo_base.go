package database

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"
)

type translationRepoSpec[T any, K comparable] struct {
	ownerColumn       string
	entityPrefix      string
	batchLabel        string
	pluralForOwner    func(K) string
	ownerIDOf         func(*T) K
	languageOf        func(*T) string
	setLanguage       func(*T, string)
	copyIdentity      func(dst, src *T)
	normalizeLanguage bool
}

type translationRepo[T any, K comparable] struct {
	db   *DB
	spec translationRepoSpec[T, K]
}

func newTranslationRepo[T any, K comparable](db *DB, spec translationRepoSpec[T, K]) translationRepo[T, K] {
	return translationRepo[T, K]{db: db, spec: spec}
}

func normalizeTranslationLanguage(language string) string {
	return strings.ToLower(strings.TrimSpace(language))
}

func (r *translationRepo[T, K]) normLang(language string) string {
	if r.spec.normalizeLanguage {
		return normalizeTranslationLanguage(language)
	}
	return language
}

func (r *translationRepo[T, K]) entityID(ownerID K, language string) string {
	return fmt.Sprintf("%s %v/%s", r.spec.entityPrefix, ownerID, r.normLang(language))
}

func (r *translationRepo[T, K]) ownerLangClause() string {
	return r.spec.ownerColumn + " = ? AND language = ?"
}

func (r *translationRepo[T, K]) upsert(ctx context.Context, record *T) error {
	return r.upsertTx(r.db.WithContext(ctx), record)
}

func (r *translationRepo[T, K]) upsertTx(tx *gorm.DB, record *T) error {
	ownerID := r.spec.ownerIDOf(record)
	rawLang := r.spec.languageOf(record)
	lang := r.normLang(rawLang)
	if r.spec.normalizeLanguage {
		if lang == "" {
			return wrapDBErr("upsert", r.entityID(ownerID, rawLang), ErrInvalidLookup)
		}
		r.spec.setLanguage(record, lang)
	}

	var existing T
	clause := r.ownerLangClause()
	err := tx.First(&existing, clause, ownerID, lang).Error
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return wrapDBErr("find", r.entityID(ownerID, lang), err)
		}
		if err := tx.Create(record).Error; err != nil {
			if errors.Is(err, gorm.ErrDuplicatedKey) {
				loadErr := tx.First(&existing, clause, ownerID, lang).Error
				if loadErr == nil {
					r.spec.copyIdentity(record, &existing)
					if saveErr := tx.Save(record).Error; saveErr != nil {
						return wrapDBErr("update", r.entityID(ownerID, lang), saveErr)
					}
					return nil
				}
				return fmt.Errorf("create duplicate key, then reload also failed: create=%w, reload=%w", err, loadErr)
			}
			return wrapDBErr("create", r.entityID(ownerID, lang), err)
		}
		return nil
	}

	r.spec.copyIdentity(record, &existing)
	if err := tx.Save(record).Error; err != nil {
		return wrapDBErr("update", r.entityID(ownerID, lang), err)
	}
	return nil
}

func (r *translationRepo[T, K]) findByOwnerAndLanguage(ctx context.Context, ownerID K, language string) (*T, error) {
	lang := r.normLang(language)
	var record T
	if err := r.db.WithContext(ctx).First(&record, r.ownerLangClause(), ownerID, lang).Error; err != nil {
		return nil, wrapDBErr("find", r.entityID(ownerID, lang), err)
	}
	if r.spec.normalizeLanguage {
		r.spec.setLanguage(&record, normalizeTranslationLanguage(r.spec.languageOf(&record)))
	}
	return &record, nil
}

func (r *translationRepo[T, K]) findAllByOwner(ctx context.Context, ownerID K) ([]T, error) {
	var records []T
	if err := r.db.WithContext(ctx).Where(r.spec.ownerColumn+" = ?", ownerID).Find(&records).Error; err != nil {
		return nil, wrapDBErr("find", r.spec.pluralForOwner(ownerID), err)
	}
	if r.spec.normalizeLanguage {
		for i := range records {
			r.spec.setLanguage(&records[i], normalizeTranslationLanguage(r.spec.languageOf(&records[i])))
		}
	}
	return records, nil
}

func (r *translationRepo[T, K]) findByOwnerIDsAndLanguage(ctx context.Context, ownerIDs []K, language string) (map[K][]T, error) {
	if len(ownerIDs) == 0 {
		return make(map[K][]T), nil
	}
	lang := r.normLang(language)
	var records []T
	if err := r.db.WithContext(ctx).Where(r.spec.ownerColumn+" IN ? AND language = ?", ownerIDs, lang).Find(&records).Error; err != nil {
		return nil, wrapDBErr("find", r.spec.batchLabel, err)
	}
	result := make(map[K][]T, len(ownerIDs))
	for i := range records {
		rec := records[i]
		if r.spec.normalizeLanguage {
			r.spec.setLanguage(&rec, normalizeTranslationLanguage(r.spec.languageOf(&rec)))
		}
		id := r.spec.ownerIDOf(&rec)
		result[id] = append(result[id], rec)
	}
	return result, nil
}

func (r *translationRepo[T, K]) deleteByOwnerAndLanguage(ctx context.Context, ownerID K, language string) error {
	lang := r.normLang(language)
	var zero T
	if err := r.db.WithContext(ctx).Delete(&zero, r.ownerLangClause(), ownerID, lang).Error; err != nil {
		return wrapDBErr("delete", r.entityID(ownerID, lang), err)
	}
	return nil
}
