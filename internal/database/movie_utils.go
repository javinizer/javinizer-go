package database

import (
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
)

func filterIdentifiableActresses(actresses []models.Actress) []models.Actress {
	if len(actresses) == 0 {
		return actresses
	}

	filtered := make([]models.Actress, 0, len(actresses))
	for _, actress := range actresses {
		if actressHasPersistableIdentity(actress) {
			filtered = append(filtered, actress)
		}
	}

	return filtered
}

func actressHasPersistableIdentity(actress models.Actress) bool {
	return actress.DMMID != 0 ||
		strings.TrimSpace(actress.JapaneseName) != "" ||
		strings.TrimSpace(actress.FirstName) != "" ||
		strings.TrimSpace(actress.LastName) != ""
}
