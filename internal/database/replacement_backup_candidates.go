package database

import (
	"context"
	"encoding/hex"
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
)

func replacementBackupNonce(backup string) string {
	lower := strings.ToLower(backup)
	i := strings.LastIndex(lower, ".dlbak.")
	if i < 0 {
		return ""
	}
	suffix := strings.Split(lower[i+len(".dlbak."):], ".")
	if len(suffix) > 2 || len(suffix[0]) != 16 {
		return ""
	}
	if _, err := hex.DecodeString(suffix[0]); err != nil {
		return ""
	}
	if len(suffix) == 2 {
		if suffix[1] == "" {
			return ""
		}
		for _, c := range suffix[1] {
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return ""
			}
		}
	}
	return suffix[0]
}

// FindReplacementBackupCandidates avoids hydrating historical NFO snapshots.
func (r *BatchFileOperationRepository) FindReplacementBackupCandidates(ctx context.Context, backup string) ([]models.BatchFileOperation, error) {
	query := r.GetDB().WithContext(ctx).Select("id", "generated_files").Where("generated_files IS NOT NULL AND generated_files <> ''")
	if nonce := replacementBackupNonce(backup); nonce != "" {
		query = query.Where("instr(lower(generated_files), ?) > 0 OR instr(generated_files, ?) > 0 OR NOT json_valid(generated_files)", nonce, `\u`)
	}
	var rows []models.BatchFileOperation
	if err := query.Order("id ASC").Find(&rows).Error; err != nil {
		return nil, wrapDBErr("find", "replacement backup candidates", err)
	}
	return rows, nil
}
