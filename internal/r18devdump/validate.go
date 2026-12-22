package r18devdump

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// ErrDumpInvalid marks rejected import rows or a staged sidecar that failed validation (missing/empty/unreadable required content, schema drift, or failed integrity check).
var ErrDumpInvalid = errors.New("invalid dump sidecar")

type indexDef struct{ table, columns string }

var requiredIndexDefs = map[string]indexDef{
	"idx_video_actresses_cid":  {videoActressesTable, contentIDColumn},
	"idx_video_categories_cid": {videoCategoriesTable, contentIDColumn},
	"idx_video_directors_cid":  {videoDirectorsTable, contentIDColumn},
	"idx_videos_dvd_id_norm":   {videosTable, dvdIDNormColumn},
}

// ValidateSidecar opens the staged sidecar at path and verifies it is a complete, uncorrupted, current-schema dump database.
func ValidateSidecar(ctx context.Context, path string) (*Store, error) {
	store, err := OpenContext(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDumpInvalid, err)
	}
	valid := false
	defer func() {
		if !valid {
			_ = store.Close()
		}
	}()

	for _, stage := range []func(context.Context, *sql.DB) error{
		validateProvenance,
		validateStructure,
		validateIndexes,
		validateNonEmpty,
		validateLogicalKeys,
		validateNormConsistency,
		validateColumnTypes,
		validateIntegrity,
	} {
		if err := stage(ctx, store.db); err != nil {
			return nil, err
		}
	}
	valid = true
	return store, nil
}

func queryCount(ctx context.Context, db *sql.DB, query string, args ...any) (int64, error) {
	var n int64
	if err := db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func validateProvenance(ctx context.Context, db *sql.DB) error {
	n, err := queryCount(ctx, db, "SELECT COUNT(*) FROM dump_meta")
	if err != nil {
		return fmt.Errorf("%w: dump_meta unreadable or missing: %v", ErrDumpInvalid, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: dump_meta carries no provenance rows", ErrDumpInvalid)
	}
	if err := validateColumns(ctx, db, "dump_meta", []string{"key", "value"}); err != nil {
		return err
	}
	return validateNoNullMetaKeys(ctx, db)
}

func validateNoNullMetaKeys(ctx context.Context, db *sql.DB) error {
	requiredKeys := []string{"source_url", "source_date", "imported_at"}
	parts := []string{
		"(SELECT COUNT(*) FROM dump_meta WHERE key IS NULL OR value IS NULL)",
		"(SELECT COUNT(*) - COUNT(DISTINCT key) FROM dump_meta)",
	}
	for _, k := range requiredKeys {
		parts = append(parts, "(SELECT COUNT(*) FROM dump_meta WHERE key COLLATE BINARY = '"+k+"')")
	}
	parts = append(parts,
		"(SELECT value FROM dump_meta WHERE key COLLATE BINARY = 'source_url')",
		"(SELECT value FROM dump_meta WHERE key COLLATE BINARY = 'imported_at')",
	)
	var nulls, dups, haveURL, haveDate, haveImportedAt int64
	var sourceURL, importedAt sql.NullString
	err := db.QueryRowContext(ctx,
		"SELECT "+strings.Join(parts, ", ")).Scan(&nulls, &dups, &haveURL, &haveDate, &haveImportedAt, &sourceURL, &importedAt)
	if err != nil {
		return fmt.Errorf("%w: dump_meta key probe: %v", ErrDumpInvalid, err)
	}
	if nulls > 0 {
		return fmt.Errorf("%w: dump_meta contains NULL keys or values", ErrDumpInvalid)
	}
	if dups > 0 {
		return fmt.Errorf("%w: dump_meta contains duplicate keys", ErrDumpInvalid)
	}
	presentKeyCount := haveURL + haveDate + haveImportedAt
	if presentKeyCount < int64(len(requiredKeys)) {
		return fmt.Errorf("%w: dump_meta is missing required provenance keys (has %d of %d)", ErrDumpInvalid, presentKeyCount, len(requiredKeys))
	}
	if strings.TrimSpace(sourceURL.String) == "" || strings.TrimSpace(importedAt.String) == "" {
		return fmt.Errorf("%w: dump_meta requires nonempty source_url and imported_at provenance values", ErrDumpInvalid)
	}
	return nil
}

func validateStructure(ctx context.Context, db *sql.DB) error {
	for dumpTable, schema := range tableSchema {
		table := sqliteTableName(dumpTable)
		n, err := queryCount(ctx, db,
			"SELECT COUNT(*) FROM sqlite_master WHERE type IN ('table','view') AND name=?", table)
		if err != nil {
			return fmt.Errorf("%w: table probe: %v", ErrDumpInvalid, err)
		}
		if n == 0 {
			return fmt.Errorf("%w: missing required table %s", ErrDumpInvalid, table)
		}
		if err := checkTableDDL(ctx, db, table, collationScopeColumns(table)); err != nil {
			return err
		}
		if err := validateColumns(ctx, db, table, schema.columns); err != nil {
			return err
		}
	}
	return nil
}

func checkTableDDL(ctx context.Context, db *sql.DB, table string, required []string) error {
	ddl, err := queryString(ctx, db,
		"SELECT COALESCE((SELECT sql FROM sqlite_master WHERE type='table' AND name=?), '')", table)
	if err != nil {
		return fmt.Errorf("%w: %s DDL probe: %v", ErrDumpInvalid, table, err)
	}
	if !strings.Contains(strings.ToUpper(ddl), "COLLATE") {
		return nil
	}
	for _, seg := range splitColumnsDDL(ddlBody(ddl)) {
		name, coll, hasColl := segmentColumnAndCollation(seg)
		if !hasColl {
			continue
		}
		for _, req := range required {
			if strings.EqualFold(name, req) && !strings.EqualFold(coll, "BINARY") {
				return fmt.Errorf("%w: %s.%s declares COLLATE %s (lookup needs BINARY)", ErrDumpInvalid, table, req, coll)
			}
		}
	}
	return nil
}

func validateColumns(ctx context.Context, db *sql.DB, table string, cols []string) error {
	for _, col := range cols {
		n, err := queryCount(ctx, db,
			"SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?", table, col)
		if err != nil {
			return fmt.Errorf("%w: column probe %s: %v", ErrDumpInvalid, table, err)
		}
		if n == 0 {
			return fmt.Errorf("%w: missing required column %s.%s", ErrDumpInvalid, table, col)
		}
	}
	return nil
}

func queryString(ctx context.Context, db *sql.DB, query string, args ...any) (string, error) {
	var s string
	if err := db.QueryRowContext(ctx, query, args...).Scan(&s); err != nil {
		return "", err
	}
	return s, nil
}

func validateIndexes(ctx context.Context, db *sql.DB) error {
	names := make([]string, 0, len(requiredIndexDefs))
	for name := range requiredIndexDefs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		want := requiredIndexDefs[name]
		combined, err := queryString(ctx, db,
			"SELECT COALESCE((SELECT tbl_name FROM sqlite_master WHERE type='index' AND name=?), '') || ':' || "+
				"COALESCE((SELECT group_concat(name, ',') FROM (SELECT name FROM pragma_index_info(?) ORDER BY seqno)), '') || ':' || "+
				"COALESCE((SELECT CAST(partial AS TEXT) FROM pragma_index_list((SELECT tbl_name FROM sqlite_master WHERE type='index' AND name=?)) WHERE name=?), '0') || ':' || "+
				"COALESCE((SELECT group_concat(coll, ',') FROM (SELECT coll FROM pragma_index_xinfo(?) WHERE key=1 ORDER BY seqno)), '')",
			name, name, name, name, name)
		if err != nil {
			return fmt.Errorf("%w: index probe %s: %v", ErrDumpInvalid, name, err)
		}
		tbl, rest, _ := strings.Cut(combined, ":")
		cols, rest2, _ := strings.Cut(rest, ":")
		partial, colls, _ := strings.Cut(rest2, ":")
		if tbl == "" {
			return fmt.Errorf("%w: missing required index %s", ErrDumpInvalid, name)
		}
		if tbl != want.table {
			return fmt.Errorf("%w: index %s on wrong table %s (want %s)", ErrDumpInvalid, name, tbl, want.table)
		}
		if cols != want.columns {
			return fmt.Errorf("%w: index %s on %s has columns [%s], want [%s]", ErrDumpInvalid, name, tbl, cols, want.columns)
		}
		if partial != "0" {
			return fmt.Errorf("%w: index %s on %s is partial (WHERE predicate) — normal lookups cannot use it", ErrDumpInvalid, name, tbl)
		}
		if colls != "" && !strings.EqualFold(colls, "BINARY") {
			return fmt.Errorf("%w: index %s on %s has collations [%s], want [BINARY]", ErrDumpInvalid, name, tbl, colls)
		}
	}
	return nil
}

func validateNonEmpty(ctx context.Context, db *sql.DB) error {
	n, err := queryCount(ctx, db, "SELECT COUNT(*) FROM videos")
	if err != nil {
		return fmt.Errorf("%w: videos unreadable: %v", ErrDumpInvalid, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: dump contains zero videos", ErrDumpInvalid)
	}
	return nil
}

var logicalKeys = []struct {
	table string
	keys  []string
}{
	{videosTable, []string{contentIDColumn}},
	{"actresses", []string{"id"}},
	{"makers", []string{"id"}},
	{"labels", []string{"id"}},
	{"series", []string{"id"}},
	{"directors", []string{"id"}},
	{"categories", []string{"id"}},
	{"trailers", []string{contentIDColumn}},
	{videoActressesTable, []string{contentIDColumn, "actress_id"}},
	{videoCategoriesTable, []string{contentIDColumn, "category_id"}},
	{videoDirectorsTable, []string{contentIDColumn, "director_id"}},
}

func collationScopeColumns(table string) []string {
	switch table {
	case videosTable:
		return []string{contentIDColumn, dvdIDNormColumn, serviceCodeColumn}
	default:
		for _, lk := range logicalKeys {
			if lk.table == table {
				return lk.keys
			}
		}
	}
	return nil
}

func validateLogicalKeys(ctx context.Context, db *sql.DB) error {
	for _, lk := range logicalKeys {
		if lk.table == videosTable {
			if err := checkVideoLogicalKey(ctx, db); err != nil {
				return err
			}
			continue
		}
		if err := checkLogicalKey(ctx, db, lk.table, lk.keys); err != nil {
			return err
		}
	}
	return nil
}

func checkVideoLogicalKey(ctx context.Context, db *sql.DB) error {
	pk, err := queryString(ctx, db, `SELECT COALESCE((SELECT group_concat(name, ',')
		FROM (SELECT name FROM pragma_table_info('videos') WHERE pk > 0 ORDER BY pk)), '')`)
	if err != nil {
		return fmt.Errorf("%w: videos primary-key probe: %v", ErrDumpInvalid, err)
	}
	if pk == "content_id,service_code" {
		return checkLogicalKeyWithNullable(ctx, db, videosTable, []string{contentIDColumn, serviceCodeColumn}, serviceCodeColumn)
	}
	if err := checkLogicalKey(ctx, db, videosTable, []string{contentIDColumn}); err != nil {
		return err
	}
	bad, err := queryCount(ctx, db, "SELECT COUNT(*) FROM videos WHERE service_code IS NOT NULL AND typeof(service_code) != 'text'")
	if err != nil {
		return fmt.Errorf("%w: videos.service_code type probe: %v", ErrDumpInvalid, err)
	}
	if bad > 0 {
		return fmt.Errorf("%w: dump contains videos rows with non-TEXT service_code", ErrDumpInvalid)
	}
	return nil
}

func checkLogicalKey(ctx context.Context, db *sql.DB, table string, keys []string) error {
	return checkLogicalKeyWithNullable(ctx, db, table, keys, "")
}

func checkLogicalKeyWithNullable(ctx context.Context, db *sql.DB, table string, keys []string, nullableKey string) error {
	keyList := strings.Join(keys, "+")
	requiredKeys := make([]string, 0, len(keys))
	for _, key := range keys {
		if key != nullableKey {
			requiredKeys = append(requiredKeys, key)
		}
	}
	nullPred := strings.Join(nullPredicates(requiredKeys), " OR ")
	notNullPred := strings.Join(notNullPredicates(requiredKeys), " AND ")
	keysList := strings.Join(keys, ", ")
	typePreds := make([]string, 0, len(keys))
	for _, k := range keys {
		if k == nullableKey {
			typePreds = append(typePreds, "("+k+" IS NOT NULL AND typeof("+k+") != 'text')")
		} else {
			typePreds = append(typePreds, "(typeof("+k+") != 'text')")
		}
	}
	idHygiene := ""
	for _, k := range keys {
		if k == contentIDColumn {
			setTrim := "TRIM(" + k + ", ' '||char(9)||char(10)||char(11)||char(12)||char(13))"
			var internalWs []string
			for _, ws := range []string{"' '", "char(9)", "char(10)", "char(11)", "char(12)", "char(13)"} {
				internalWs = append(internalWs, "INSTR("+k+", "+ws+") > 0")
			}
			controls := "INSTR(" + k + ", char(0)) > 0 OR " + k + " GLOB ('*[' || char(1) || '-' || char(31) || char(127) || '-' || char(159) || ']*')"
			idHygiene = " AND (" + setTrim + " = '' OR " + k + " != " + setTrim + " OR (" + strings.Join(internalWs, " OR ") + ") OR (" + controls + "))"
		}
	}
	casingMetric := "0"
	if idHygiene != "" {
		casingMetric = "(SELECT COUNT(*) FROM " + table + " WHERE " + notNullPred + idHygiene + ")"
	}
	q := "SELECT " +
		"(SELECT COUNT(*) FROM " + table + " WHERE " + nullPred + "), " +
		"(SELECT COUNT(*) FROM " + table + " WHERE " + notNullPred + "), " +
		"(SELECT COUNT(*) FROM (SELECT DISTINCT " + keysList + " FROM " + table + " WHERE " + notNullPred + ")), " +
		"(SELECT COUNT(*) FROM pragma_table_info('" + table + "') WHERE " + orderedPkPredicate(keys) + "), " +
		"(SELECT COUNT(*) FROM " + table + " WHERE " + notNullPred + " AND (" + strings.Join(typePreds, " OR ") + ")), " +
		casingMetric + ", " +
		"(SELECT COUNT(*) FROM pragma_index_list('" + table + "') AS idx, pragma_index_xinfo(idx.name) AS x " +
		"WHERE idx.origin = 'pk' AND x.key = 1 AND x.seqno < " + strconv.Itoa(len(keys)) +
		" AND UPPER(COALESCE(x.coll, '')) != 'BINARY')"
	var nulls, total, distinct, pkOrdered, badTypes, badCasing, badPKCollations int64
	if err := db.QueryRowContext(ctx, q).Scan(&nulls, &total, &distinct, &pkOrdered, &badTypes, &badCasing, &badPKCollations); err != nil {
		return fmt.Errorf("%w: %s logical-key probe: %v", ErrDumpInvalid, table, err)
	}
	if nulls > 0 {
		return fmt.Errorf("%w: dump contains %s rows with NULL %s", ErrDumpInvalid, table, strings.Join(requiredKeys, "+"))
	}
	if total > distinct {
		return fmt.Errorf("%w: dump contains %s rows with duplicate %s", ErrDumpInvalid, table, keyList)
	}
	if badTypes > 0 {
		return fmt.Errorf("%w: dump contains %s rows with non-TEXT %s", ErrDumpInvalid, table, keyList)
	}
	if pkOrdered < int64(len(keys)) {
		return fmt.Errorf("%w: table %s' primary key does not start with %s in order — lookups on it would full-scan", ErrDumpInvalid, table, keyList)
	}
	if badPKCollations > 0 {
		return fmt.Errorf("%w: table %s primary key has non-BINARY COLLATE (lookup needs BINARY)", ErrDumpInvalid, table)
	}
	if badCasing > 0 {
		return fmt.Errorf("%w: dump contains %s rows with noncanonical %s", ErrDumpInvalid, table, keyList)
	}
	return nil
}

func orderedPkPredicate(keys []string) string {
	parts := make([]string, 0, len(keys))
	for i, k := range keys {
		parts = append(parts, "(pk = "+strconv.Itoa(i+1)+" AND name = '"+k+"')")
	}
	return strings.Join(parts, " OR ")
}

func nullPredicates(keys []string) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+" IS NULL")
	}
	return out
}

func notNullPredicates(keys []string) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+" IS NOT NULL")
	}
	return out
}

var typedColumns = []struct {
	table string
	col   string
}{
	{videosTable, "runtime_mins"},
	{videoActressesTable, "ordinality"},
}

func validateColumnTypes(ctx context.Context, db *sql.DB) error {
	for _, tc := range typedColumns {
		bad, err := queryCount(ctx, db,
			"SELECT COUNT(*) FROM "+tc.table+" WHERE "+tc.col+" IS NOT NULL AND typeof("+tc.col+") != 'integer'")
		if err != nil {
			return fmt.Errorf("%w: %s.%s type probe: %v", ErrDumpInvalid, tc.table, tc.col, err)
		}
		if bad > 0 {
			return fmt.Errorf("%w: dump contains %s.%s values that are not integers", ErrDumpInvalid, tc.table, tc.col)
		}
	}
	return nil
}

func validateNormConsistency(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "SELECT dvd_id, dvd_id_norm, typeof(dvd_id_norm) FROM videos")
	if err != nil {
		return fmt.Errorf("%w: norm consistency probe: %v", ErrDumpInvalid, err)
	}
	defer func() { _ = rows.Close() }()
	var bad int64
	for rows.Next() {
		var dvdID, norm sql.NullString
		var normType string
		if err := rows.Scan(&dvdID, &norm, &normType); err != nil {
			return fmt.Errorf("%w: norm consistency probe: scan: %v", ErrDumpInvalid, err)
		}
		if (normType != "text" && normType != "null") || norm.String != normalizeDVDID(dvdID.String) {
			bad++
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%w: norm consistency probe: iterate: %v", ErrDumpInvalid, err)
	}
	if bad > 0 {
		return fmt.Errorf("%w: dump contains %d videos whose dvd_id_norm disagrees with its dvd_id", ErrDumpInvalid, bad)
	}
	return nil
}

func validateIntegrity(ctx context.Context, db *sql.DB) error {
	var report string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&report); err != nil {
		return fmt.Errorf("%w: integrity check could not run: %v", ErrDumpInvalid, err)
	}
	return interpretQuickCheck(report)
}

func interpretQuickCheck(report string) error {
	if strings.TrimSpace(report) != "ok" {
		return fmt.Errorf("%w: integrity check: %s", ErrDumpInvalid, report)
	}
	return nil
}
