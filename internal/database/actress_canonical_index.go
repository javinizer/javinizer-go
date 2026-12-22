package database

import (
	"sort"

	"github.com/javinizer/javinizer-go/internal/models"
	"gorm.io/gorm"
)

func syncActressCanonicalKeysTx(tx *gorm.DB) error {
	tx = tx.Session(&gorm.Session{})
	for {
		var ids []uint
		if err := tx.Table("actress_canonical_keys_dirty").Order("actress_id").Limit(256).Pluck("actress_id", &ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		var actresses []models.Actress
		if err := tx.Where("id IN ?", ids).Find(&actresses).Error; err != nil {
			return err
		}
		if err := tx.Exec("DELETE FROM actress_canonical_keys WHERE actress_id IN ?", ids).Error; err != nil {
			return err
		}
		for i := range actresses {
			keys := sortedCanonicalActressKeys(&actresses[i])
			for _, key := range keys {
				if err := tx.Exec("INSERT INTO actress_canonical_keys (name_key, actress_id) VALUES (?, ?)", key, actresses[i].ID).Error; err != nil {
					return err
				}
			}
		}
		if err := tx.Exec("DELETE FROM actress_canonical_keys_dirty WHERE actress_id IN ?", ids).Error; err != nil {
			return err
		}
	}
}

func sortedCanonicalActressKeys(actress *models.Actress) []string {
	set := canonicalActressRepresentationKeys(actress)
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func canonicalActressesByKeysTx(tx *gorm.DB, keys []string, predicate string, args ...any) ([]models.Actress, error) {
	tx = tx.Session(&gorm.Session{})
	if err := syncActressCanonicalKeysTx(tx); err != nil {
		return nil, err
	}
	var matches []models.Actress
	seen := make(map[uint]bool)
	if err := forEachChunk(keys, 256, func(chunk []string) error {
		query := tx.Where("id IN (SELECT actress_id FROM actress_canonical_keys WHERE name_key IN ?)", chunk)
		if predicate != "" {
			query = query.Where(predicate, args...)
		}
		var batch []models.Actress
		if err := query.Find(&batch).Error; err != nil {
			return err
		}
		for _, actress := range batch {
			if !seen[actress.ID] {
				matches = append(matches, actress)
				seen[actress.ID] = true
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return matches, nil
}
