package eventlog

import (
	"context"
	"fmt"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

// EventStats holds aggregated counts for events grouped by type, severity, and source.
type EventStats struct {
	Total      int64            `json:"total"`
	ByType     map[string]int64 `json:"by_type"`
	BySeverity map[string]int64 `json:"by_severity"`
	BySource   map[string]int64 `json:"by_source"`
}

// GetStats aggregates event counts from the repository into a single EventStats.
func GetStats(ctx context.Context, repo database.EventRepositoryInterface) (*EventStats, error) {
	total, err := repo.Count(ctx)
	if err != nil {
		return nil, fmt.Errorf("count events: %w", err)
	}

	byType := make(map[string]int64)
	for _, t := range []models.EventCategory{models.EventCategoryScraper, models.EventCategoryOrganize, models.EventCategorySystem} {
		count, err := repo.CountFiltered(ctx, database.EventFilter{EventType: t})
		if err != nil {
			return nil, fmt.Errorf("count events by type %s: %w", t, err)
		}
		byType[string(t)] = count
	}

	bySeverity := make(map[string]int64)
	for _, s := range []models.EventSeverity{models.SeverityDebug, models.SeverityInfo, models.SeverityWarn, models.SeverityError} {
		count, err := repo.CountFiltered(ctx, database.EventFilter{Severity: s})
		if err != nil {
			return nil, fmt.Errorf("count events by severity %s: %w", s, err)
		}
		bySeverity[string(s)] = count
	}

	bySource, err := repo.CountGroupBySource(ctx)
	if err != nil {
		return nil, fmt.Errorf("count events by source: %w", err)
	}

	return &EventStats{
		Total:      total,
		ByType:     byType,
		BySeverity: bySeverity,
		BySource:   bySource,
	}, nil
}
