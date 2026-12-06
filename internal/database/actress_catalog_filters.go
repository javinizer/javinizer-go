package database

import (
	"context"
	"strings"

	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/models"
)

// actressSearchCondition matches partial names, full names in either order,
// Japanese names and partial decimal DMM identifiers. COALESCE preserves a
// single available name when legacy rows have a NULL in the other name column.
const actressSearchCondition = "(COALESCE(first_name, '') || ' ' || COALESCE(last_name, '')) LIKE ? OR (COALESCE(last_name, '') || ' ' || COALESCE(first_name, '')) LIKE ? OR japanese_name LIKE ? OR CAST(dmm_id AS TEXT) LIKE ?"

const missingActressThumbnailClause = "javinizer_missing_actress_thumbnail(COALESCE(thumb_url,'')) = 1"

// actressFilterClauses contains fixed SQL predicates, never caller-supplied SQL.
var actressFilterClauses = map[string]string{
	"missing_dmm":           "COALESCE(dmm_id, 0) <= 0",
	"has_dmm":               "COALESCE(dmm_id, 0) > 0",
	"missing_thumbnail":     missingActressThumbnailClause,
	"missing_japanese_name": "TRIM(COALESCE(japanese_name,'')) = ''",
	"japanese_name_only":    "TRIM(COALESCE(japanese_name,'')) <> '' AND TRIM(COALESCE(first_name,'')) = '' AND TRIM(COALESCE(last_name,'')) = ''",
	"missing_metadata":      "COALESCE(dmm_id, 0) > 0 AND (" + missingActressThumbnailClause + " OR TRIM(COALESCE(japanese_name,'')) = '' OR (TRIM(COALESCE(first_name,'')) = '' AND TRIM(COALESCE(last_name,'')) = ''))",
}

// ValidActressFilter returns the SQL predicate for a supported catalog filter.
func ValidActressFilter(filter string) (string, bool) {
	clause, ok := actressFilterClauses[strings.TrimSpace(filter)]
	return clause, ok
}

// resolveActressFilter maps a caller filter to its SQL clause. An empty
// filter means no constraint; an unknown non-empty filter is rejected rather
// than silently dropped — an unfiltered page would masquerade as a filtered
// one and mislead API callers.
func resolveActressFilter(filter string) (string, error) {
	if strings.TrimSpace(filter) == "" {
		return "", nil
	}
	clause, ok := ValidActressFilter(filter)
	if !ok {
		return "", wrapDBErr("filter", "actresses", ErrInvalidLookup)
	}
	return clause, nil
}

// ActressCatalogQuery combines optional search, filter, sort, and pagination parameters
// for querying the verified actress catalog.
type ActressCatalogQuery struct {
	Query     string
	Filter    string
	Limit     int
	Offset    int
	SortBy    string
	SortOrder string
}

func (r *ActressRepository) catalogFilteredQuery(ctx context.Context, q ActressCatalogQuery) (*gorm.DB, error) {
	clause, err := resolveActressFilter(q.Filter)
	if err != nil {
		return nil, err
	}
	dbq := r.catalogQuery(ctx)
	if q.Query != "" {
		searchPattern := "%" + q.Query + "%"
		dbq = dbq.Where(actressSearchCondition,
			searchPattern, searchPattern, searchPattern, searchPattern)
	}
	if clause != "" {
		dbq = dbq.Where(clause)
	}
	return dbq, nil
}

// ListCatalog returns a sorted, optionally searched and filtered page of verified actresses.
func (r *ActressRepository) ListCatalog(ctx context.Context, q ActressCatalogQuery) ([]models.Actress, error) {
	sortBy, sortOrder, err := normalizeActressSort(q.SortBy, q.SortOrder)
	if err != nil {
		return nil, err
	}
	dbq, err := r.catalogFilteredQuery(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, orderClause := range actressOrderClauses(sortBy, sortOrder) {
		dbq = dbq.Order(orderClause)
	}
	if q.Limit > 0 {
		dbq = dbq.Limit(q.Limit).Offset(q.Offset)
	}
	var actresses []models.Actress
	if err := dbq.Find(&actresses).Error; err != nil {
		op := "find"
		if q.Query != "" {
			op = "search"
		}
		return nil, wrapDBErr(op, "actresses", err)
	}
	return actresses, nil
}

// CountCatalog counts verified actresses matching optional search and filter predicates.
func (r *ActressRepository) CountCatalog(ctx context.Context, q ActressCatalogQuery) (int64, error) {
	dbq, err := r.catalogFilteredQuery(ctx, q)
	if err != nil {
		return 0, err
	}
	var count int64
	if err := dbq.Model(&models.Actress{}).Count(&count).Error; err != nil {
		entity := "actresses"
		if q.Query != "" {
			entity = "search actresses"
		}
		return 0, wrapDBErr("count", entity, err)
	}
	return count, nil
}
