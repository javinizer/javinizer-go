package r18devdump

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode"

	_ "github.com/mattn/go-sqlite3"
)

// ImportOptions controls row acceptance and carries provenance metadata.
type ImportOptions struct {
	SourceURL  string
	SourceDate string
	BeforeSwap func() error
	AfterSwap  func()

	// RequireAllRows rejects batches that drop rows for duplicate or NULL
	// required keys. It applies only to stored tables; unknown tables remain
	// ignored. Uploads enable this to prevent silent partial replacement.
	// The default preserves download/CLI first-duplicate-wins behavior for an
	// identical logical key. Distinct video services are distinct source rows.
	RequireAllRows bool
}

// ImportResult describes a completed import.
type ImportResult struct {
	Rows int64
	Path string
}

// ErrDumpTypedValue marks a value whose storage class violates the column's
// declared type (e.g. text in an INTEGER column). Import rejects such input
// before swap instead of producing a sidecar whose lookups fail on scan.
var ErrDumpTypedValue = errors.New("invalid typed value in dump")

// ErrDumpNonCanonicalID marks a NULL, blank, padded, or control-containing
// content_id. Source casing is preserved: folded lookup is an alias, not identity.
var ErrDumpNonCanonicalID = errors.New("non-canonical content_id casing")

// ErrDumpSwap marks failures at the commit+swap boundary (checkpoint, close,
// rename onto the destination). Upload handlers map them to the 'staging'
// error kind (filesystem/install failures), not 'import'.
var ErrDumpSwap = errors.New("dump swap failed")

// ErrDumpNoRows marks import input that produced zero recognized dump rows —
// fed garbage (e.g. compressed bytes or an error page) rather than a
// decompressed pg_dump, import must fail instead of installing an empty DB.
var ErrDumpNoRows = errors.New("dump import yielded no recognized rows")

// importBatchSize is the number of rows per multi-row INSERT. The widest table
// (derived_video) has 21 columns, so 40 rows = 840 bound parameters — safely
// under SQLite's default SQLITE_MAX_VARIABLE_NUMBER (999 on older builds; the
// modern default is far higher).
const importBatchSize = 40

// tableSchema maps each dump table to its CREATE TABLE statement + the column
// order its INSERTs use. The importer dispatches incoming DumpRows by table
// name; only tables present here are stored.
var tableSchema = map[string]struct {
	create  string
	columns []string
}{
	derivedVideoTable: {
		// r18.dev's source identity is (content_id, service_code). Keep a NULL
		// service for older/minimal COPY inputs; the partial unique index below
		// prevents SQLite's nullable composite PK from admitting duplicates.
		create: `CREATE TABLE videos (
			content_id        TEXT NOT NULL,
			dvd_id            TEXT,
			dvd_id_norm       TEXT,
			title_en          TEXT,
			title_ja          TEXT,
			comment_en        TEXT,
			comment_ja        TEXT,
			runtime_mins      INTEGER,
			release_date      TEXT,
			sample_url        TEXT,
			maker_id          TEXT,
			label_id          TEXT,
			series_id         TEXT,
			jacket_full_url   TEXT,
			jacket_thumb_url  TEXT,
			gallery_full_first  TEXT,
			gallery_full_last   TEXT,
			gallery_thumb_first TEXT,
			gallery_thumb_last  TEXT,
			site_id           TEXT,
			service_code      TEXT,
			PRIMARY KEY (content_id, service_code)
		)`,
		columns: []string{contentIDColumn, "dvd_id", dvdIDNormColumn, "title_en", "title_ja", "comment_en", "comment_ja", "runtime_mins", "release_date", "sample_url", "maker_id", "label_id", "series_id", "jacket_full_url", "jacket_thumb_url", "gallery_full_first", "gallery_full_last", "gallery_thumb_first", "gallery_thumb_last", "site_id", serviceCodeColumn},
	},
	"derived_actress": {
		create: `CREATE TABLE actresses (
			id           TEXT NOT NULL PRIMARY KEY,
			name_romaji  TEXT,
			image_url    TEXT,
			name_kanji   TEXT,
			name_kana    TEXT
		)`,
		columns: []string{"id", "name_romaji", "image_url", "name_kanji", "name_kana"},
	},
	"derived_maker": {
		create: `CREATE TABLE makers (
			id      TEXT NOT NULL PRIMARY KEY,
			name_en TEXT,
			name_ja TEXT
		)`,
		columns: []string{"id", nameENColumn, nameJAColumn},
	},
	"derived_label": {
		create: `CREATE TABLE labels (
			id      TEXT NOT NULL PRIMARY KEY,
			name_en TEXT,
			name_ja TEXT
		)`,
		columns: []string{"id", nameENColumn, nameJAColumn},
	},
	"derived_series": {
		create: `CREATE TABLE series (
			id      TEXT NOT NULL PRIMARY KEY,
			name_en TEXT,
			name_ja TEXT
		)`,
		columns: []string{"id", nameENColumn, nameJAColumn},
	},
	"derived_director": {
		create: `CREATE TABLE directors (
			id          TEXT NOT NULL PRIMARY KEY,
			name_kanji  TEXT,
			name_kana   TEXT,
			name_romaji TEXT
		)`,
		columns: []string{"id", "name_kanji", "name_kana", "name_romaji"},
	},
	"derived_category": {
		create: `CREATE TABLE categories (
			id      TEXT NOT NULL PRIMARY KEY,
			name_en TEXT,
			name_ja TEXT
		)`,
		columns: []string{"id", nameENColumn, nameJAColumn},
	},
	derivedVideoActressTable: {
		create: `CREATE TABLE video_actresses (
			content_id  TEXT NOT NULL,
			actress_id  TEXT NOT NULL,
			ordinality  INTEGER,
			release_date TEXT,
			PRIMARY KEY (content_id, actress_id)
		)`,
		columns: []string{contentIDColumn, "actress_id", "ordinality", "release_date"},
	},
	derivedVideoCategoryTable: {
		create: `CREATE TABLE video_categories (
			content_id   TEXT NOT NULL,
			category_id  TEXT NOT NULL,
			release_date TEXT,
			PRIMARY KEY (content_id, category_id)
		)`,
		columns: []string{contentIDColumn, "category_id", "release_date"},
	},
	derivedVideoDirectorTable: {
		create: `CREATE TABLE video_directors (
			content_id TEXT NOT NULL,
			director_id TEXT NOT NULL,
			PRIMARY KEY (content_id, director_id)
		)`,
		columns: []string{contentIDColumn, "director_id"},
	},
	"source_dmm_trailer": {
		create: `CREATE TABLE trailers (
			content_id TEXT NOT NULL PRIMARY KEY,
			url        TEXT
		)`,
		columns: []string{contentIDColumn, "url"},
	},
}

// SQLite-side table names shared by import and validation.
const (
	videosTable          = "videos"
	dvdIDNormColumn      = "dvd_id_norm"
	serviceCodeColumn    = "service_code"
	videoActressesTable  = "video_actresses"
	videoCategoriesTable = "video_categories"
	videoDirectorsTable  = "video_directors"
)

// sqliteTableName maps a dump table name to its SQLite destination.
func sqliteTableName(dumpName string) string {
	switch dumpName {
	case derivedVideoTable:
		return videosTable
	case "derived_actress":
		return "actresses"
	case "derived_maker":
		return "makers"
	case "derived_label":
		return "labels"
	case "derived_series":
		return "series"
	case "derived_director":
		return "directors"
	case "derived_category":
		return "categories"
	case "derived_video_actress":
		return videoActressesTable
	case "derived_video_category":
		return videoCategoriesTable
	case "derived_video_director":
		return videoDirectorsTable
	case "source_dmm_trailer":
		return "trailers"
	default:
		return dumpName
	}
}

// Import streams a pg_dump from r, builds a fresh sidecar database at path
// (via a .tmp file + atomic rename), and returns the number of video rows
// imported. All dump tables are stored. The database is written under a
// single transaction for speed.
//
// If an error occurs, any partial .tmp file is removed and path is left
// untouched, so a failed import never corrupts a previously good dump.
func Import(ctx context.Context, r io.Reader, path string, opts ImportOptions) (ImportResult, error) {
	return importWithOpenDB(ctx, r, path, opts, sql.Open)
}

func importWithOpenDB(ctx context.Context, r io.Reader, path string, opts ImportOptions, openDB func(string, string) (*sql.DB, error)) (ImportResult, error) {
	if path == "" {
		return ImportResult{}, fmt.Errorf("dump db path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return ImportResult{}, fmt.Errorf("create dump dir: %w", err)
	}
	tmpPath := path + ".tmp"
	_ = os.Remove(tmpPath)
	_ = os.Remove(tmpPath + "-wal")
	_ = os.Remove(tmpPath + "-shm")

	db, err := openDB("sqlite3", tmpPath+"?_journal_mode=WAL&_busy_timeout=5000")
	if err != nil {
		return ImportResult{}, fmt.Errorf("open temp dump db: %w", err)
	}
	committed := false
	closed := false
	defer func() {
		if !closed {
			_ = db.Close()
		}
		if !committed {
			_ = os.Remove(tmpPath)
		}
		_ = os.Remove(tmpPath + "-wal")
		_ = os.Remove(tmpPath + "-shm")
	}()

	schema := "CREATE TABLE dump_meta (key TEXT PRIMARY KEY, value TEXT);"
	if testing.Testing() {
		schema = "PRAGMA synchronous = OFF;" + schema
	}
	for _, s := range tableSchema {
		schema += s.create + ";"
	}
	schema += `CREATE INDEX idx_videos_dvd_id_norm ON videos(dvd_id_norm);
		CREATE UNIQUE INDEX idx_videos_missing_service ON videos(content_id) WHERE service_code IS NULL;
		CREATE INDEX idx_videos_content_id_fold ON videos(content_id COLLATE NOCASE);
		CREATE INDEX idx_video_actresses_cid ON video_actresses(content_id);
		CREATE INDEX idx_video_categories_cid ON video_categories(content_id);
		CREATE INDEX idx_video_directors_cid ON video_directors(content_id);`
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return ImportResult{}, fmt.Errorf("create schema: %w", err)
	}

	// Own rollback synchronously. BeginTx(ctx) would let database/sql race us
	// with its asynchronous cancellation rollback: our Rollback could return
	// ErrTxDone while the driver still holds the file open. DB.Close does not
	// wait for that active connection, so Windows cleanup/retry would fail.
	// SQL operations retain ctx below, and cancellation is checked before
	// beginning and committing. This database is private to this import.
	if err := ctx.Err(); err != nil {
		return ImportResult{}, fmt.Errorf("begin tx: %w", err)
	}
	tx, err := db.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return ImportResult{}, fmt.Errorf("begin tx: %w", err)
	}

	// Finish rollback before the database/file cleanup defer.
	defer func() { _ = tx.Rollback() }()
	if err := ctx.Err(); err != nil {
		return ImportResult{}, fmt.Errorf("begin tx: %w", err)
	}

	// Per-table batch accumulators.
	batches := make(map[string][]DumpRow)
	tableCounts := make(map[string]int64)
	var totalVideos int64

	flush := func(table string) error {
		batch := batches[table]
		if len(batch) == 0 {
			return nil
		}
		n, err := insertBatch(ctx, tx, table, batch)
		if err != nil {
			return err
		}
		if opts.RequireAllRows && n != int64(len(batch)) {
			return newImportBatchError(table, batch, n, tableCounts[table]+1)
		}
		tableCounts[table] += n
		if table == derivedVideoTable {
			totalVideos += n
		}
		batches[table] = batch[:0]
		return nil
	}
	flushAll := func() error {
		// Sort table names so the final residual-batch flush is deterministic,
		// aiding reproducible debugging.
		tables := make([]string, 0, len(batches))
		for table := range batches {
			tables = append(tables, table)
		}
		sort.Strings(tables)
		for _, table := range tables {
			if err := flush(table); err != nil {
				return err
			}
		}
		return nil
	}

	// Per emitted row, INTEGER-typed columns prove storage class (else the built
	// sidecar fails NullInt64 scans at lookup time) and every content_id column
	// proves a usable raw key. Casing remains source identity; aliases are resolved
	// unambiguously at lookup time rather than rewriting keys. Indices
	// resolve once per schema, up front.
	type colCheck struct {
		idx  int
		name string
	}
	typedCols := map[string][]colCheck{}
	casingCols := map[string][]colCheck{}
	for table, cols := range map[string][]string{
		derivedVideoTable:        {"runtime_mins"},
		derivedVideoActressTable: {"ordinality"},
	} {
		schema := tableSchema[table]
		for _, col := range cols {
			for i, c := range schema.columns {
				if c == col {
					typedCols[table] = append(typedCols[table], colCheck{i, col})
				}
			}
		}
	}
	for _, table := range []string{derivedVideoTable, trailerTable, derivedVideoActressTable, derivedVideoCategoryTable, derivedVideoDirectorTable} {
		schema := tableSchema[table]
		for i, c := range schema.columns {
			if c == contentIDColumn {
				casingCols[table] = []colCheck{{i, c}}
			}
		}
	}

	emit := func(row DumpRow) error {
		// Honor cancellation between batch flushes so a large network-streamed
		// dump can be aborted without waiting for the next tx.ExecContext.
		if err := ctx.Err(); err != nil {
			return err
		}
		schema, ok := tableSchema[row.Table]
		if !ok {
			return nil // skip tables we don't store
		}
		if len(row.Values) != len(row.Columns) {
			return fmt.Errorf("%w: %s COPY row has %d values for %d columns", ErrDumpInvalid, row.Table, len(row.Values), len(row.Columns))
		}
		// Map dump column positions to our stored column order, then enforce
		// INTEGER storage where scans will demand it.
		mapped := mapDumpRow(row, schema.columns)
		for _, tc := range typedCols[row.Table] {
			if tc.idx < len(mapped) {
				v := mapped[tc.idx]
				if v != nullSentinel && !integerText(v) {
					return fmt.Errorf("%w: %s.%s = %q", ErrDumpTypedValue, sqliteTableName(row.Table), tc.name, v)
				}
			}
		}
		for _, cc := range casingCols[row.Table] {
			if cc.idx < len(mapped) {
				v := mapped[cc.idx]
				// Usable raw identity = non-NULL, nonempty, trimmed, no controls.
				// Reject missing/NULL keys before INSERT OR IGNORE silently
				// drops them, even when other valid videos would allow a swap.
				trimmed := strings.TrimSpace(v)
				if v == nullSentinel || trimmed == "" || trimmed != v || strings.ContainsAny(v, " \t\n\v\f\r") || strings.ContainsFunc(v, unicode.IsControl) {
					return fmt.Errorf("%w: %s.%s = %q", ErrDumpNonCanonicalID, sqliteTableName(row.Table), cc.name, v)
				}
			}
		}
		batches[row.Table] = append(batches[row.Table], DumpRow{Table: row.Table, Values: mapped})
		if len(batches[row.Table]) >= importBatchSize {
			return flush(row.Table)
		}
		return nil
	}

	// At production scale, completeness == every expected COPY block seen
	// (headers included, even zero-row blocks — those are legal). Codex on the
	// upload PR: the trailer-only rule let "videos + trailer" partials through.
	seenBlocks := make(map[string]bool)
	onBlock := func(table string) { seenBlocks[table] = true }
	if err := ParseDumpWithBlocks(r, onBlock, emit); err != nil {
		_ = tx.Rollback()
		return ImportResult{}, fmt.Errorf("parse dump: %w", err)
	}
	if err := flushAll(); err != nil {
		_ = tx.Rollback()
		return ImportResult{}, fmt.Errorf("insert rows: %w", err)
	}
	// Count stored videos after the final flush, not merely recognized rows:
	// empty or non-video-only input must never replace a working sidecar.
	if totalVideos == 0 {
		_ = tx.Rollback()
		return ImportResult{}, fmt.Errorf("%w: no derived_video rows were stored (input missing them or every row was rejected)", ErrDumpNoRows)
	}
	// Production dumps always carry trailer rows last; a production-scale
	// video set with none means the stream was truncated after its final
	// completed COPY block. Tiny dumps are synthetic fixtures/mirrors and
	// allowed (the rule only bites at production scale).
	if totalVideos >= 1000 {
		var missing []string
		for table := range tableSchema {
			if !seenBlocks[table] {
				missing = append(missing, table)
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			_ = tx.Rollback()
			return ImportResult{}, fmt.Errorf("%w: production-scale dump (%d videos) is missing COPY blocks for: %s", ErrTruncatedDump, totalVideos, strings.Join(missing, ", "))
		}
	}

	if err := writeMeta(ctx, tx, opts); err != nil {
		_ = tx.Rollback()
		return ImportResult{}, fmt.Errorf("write dump_meta: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return ImportResult{}, fmt.Errorf("commit: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ImportResult{}, fmt.Errorf("commit: %w", err)
	}

	if _, err := db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return ImportResult{}, fmt.Errorf("wal checkpoint: %w", err)
	}

	// Close the write connection before the rename. On POSIX the open handle
	// would follow the inode across rename, but Windows refuses to rename a
	// file that still has an open handle ("The process cannot access the file
	// because it is being used by another process"). Closing here also
	// ensures the WAL is fully checkpointed and the -wal/-shm sidecars are
	// cleaned up before the rename on every platform.
	if err := db.Close(); err != nil {
		return ImportResult{}, fmt.Errorf("close temp dump db: %w", err)
	}
	closed = true
	if opts.BeforeSwap != nil {
		if err := opts.BeforeSwap(); err != nil {
			return ImportResult{}, fmt.Errorf("prepare dump swap: %w", err)
		}
	}
	if opts.AfterSwap != nil {
		defer opts.AfterSwap()
	}
	if err := ReplaceFile(tmpPath, path); err != nil {
		return ImportResult{}, fmt.Errorf("rename tmp db: %w: %w", ErrDumpSwap, err)
	}
	committed = true
	return ImportResult{Rows: totalVideos, Path: path}, nil
}

// mapDumpRow reorders/transforms a DumpRow's values to match the stored column
// order for its table. For derived_video, it computes dvd_id_norm and converts
// NULLs. For other tables, it maps by column name.
func mapDumpRow(row DumpRow, storedCols []string) []string {
	// Build a column->value map from the dump row, and track which columns are
	// present in the COPY header. A column absent from the header is a genuine
	// NULL (bind \N so nullableValue emits SQL nil); a column present but
	// empty is a real empty string and must stay "" (distinct from NULL).
	colMap := make(map[string]string, len(row.Columns))
	present := make(map[string]bool, len(row.Columns))
	for i, col := range row.Columns {
		if i < len(row.Values) {
			colMap[col] = row.Values[i]
			present[col] = true
		}
	}

	mapped := make([]string, len(storedCols))
	for i, col := range storedCols {
		if present[col] {
			// The dump's NULL marker has already been converted to nullSentinel
			// by ParseDump; carry it through so nullableValue binds SQL nil. A
			// genuine empty string stays "" (distinct from NULL).
			mapped[i] = colMap[col]
		} else {
			// Column absent from this COPY block's header — there is no value
			// to store, so bind NULL (not an empty string).
			mapped[i] = nullSentinel
		}
	}

	// derived_video carries one computed column (dvd_id_norm) that is not
	// present in the dump's COPY block, so it is filled here. The general loop
	// above already NULL-normalizes every real column (\N -> ""), including
	// runtime_mins; do NOT re-read colMap["runtime_mins"] here — colMap holds
	// the RAW value (still \N for NULLs) and would re-inject the literal into
	// an INTEGER column, breaking later NullInt64 scans.
	if row.Table == derivedVideoTable {
		for i, col := range storedCols {
			if col == dvdIDNormColumn {
				did := colMap["dvd_id"]
				if did == nullSentinel || did == "" {
					mapped[i] = ""
				} else {
					mapped[i] = normalizeDVDID(did)
				}
			}
		}
	}
	return mapped
}

func insertBatch(ctx context.Context, tx *sql.Tx, dumpTable string, batch []DumpRow) (int64, error) {
	schema := tableSchema[dumpTable]
	cols := schema.columns
	tableName := sqliteTableName(dumpTable)

	var b []byte
	b = append(b, "INSERT OR IGNORE INTO "...)
	b = append(b, tableName...)
	b = append(b, " ("...)
	for i, c := range cols {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, c...)
	}
	b = append(b, ") VALUES "...)
	args := make([]any, 0, len(batch)*len(cols))
	for i, row := range batch {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, '(')
		for j := range cols {
			if j > 0 {
				b = append(b, ',')
			}
			b = append(b, '?')
		}
		b = append(b, ')')
		for _, v := range row.Values {
			args = append(args, nullableValue(v))
		}
	}

	res, err := tx.ExecContext(ctx, string(b), args...)
	if err != nil {
		return 0, fmt.Errorf("exec batch (%s, %d rows): %w", dumpTable, len(batch), err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count inserted rows (%s): %w", dumpTable, err)
	}
	return n, nil
}

// nullableValue converts a dump value to its SQLite binding. ParseDump has
// already converted the dump's NULL marker to nullSentinel, which binds as SQL
// nil so INTEGER columns (runtime_mins, ordinality) stay clean and TEXT
// columns round-trip as NULL on read (letting lookups scan them with sql.Null*
// without error). A genuine empty string is preserved as "" — it is distinct
// from NULL in the source dump and must not be coerced.
func nullableValue(val string) any {
	if val == nullSentinel {
		return nil
	}
	return val
}

func writeMeta(ctx context.Context, tx *sql.Tx, opts ImportOptions) error {
	pairs := []struct{ k, v string }{
		{"source_url", opts.SourceURL},
		{"source_date", opts.SourceDate},
		{"imported_at", time.Now().UTC().Format(time.RFC3339)},
	}
	for _, p := range pairs {
		if _, err := tx.ExecContext(ctx,
			"INSERT OR REPLACE INTO dump_meta (key, value) VALUES (?, ?)",
			p.k, p.v,
		); err != nil {
			return err
		}
	}
	return nil
}
