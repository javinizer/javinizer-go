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

	RequireAllRows bool
}

// ImportResult describes a completed import.
type ImportResult struct {
	Rows int64
	Path string
}

// ErrDumpTypedValue marks a value whose storage class violates the column's declared type (e.g. text in an INTEGER column).
var ErrDumpTypedValue = errors.New("invalid typed value in dump")

// ErrDumpNonCanonicalID marks a NULL, blank, padded, or control-containing content_id.
var ErrDumpNonCanonicalID = errors.New("non-canonical content_id casing")

// ErrDumpSwap marks failures at the commit+swap boundary (checkpoint, close, rename onto the destination).
var ErrDumpSwap = errors.New("dump swap failed")

// ErrDumpNoRows marks import input that produced zero recognized dump rows — fed garbage (e.g. compressed bytes or an error page) rather than a decompressed pg_dump, import must fail instead of installing an empty DB.
var ErrDumpNoRows = errors.New("dump import yielded no recognized rows")

const importBatchSize = 40

var tableSchema = map[string]struct {
	create  string
	columns []string
}{
	derivedVideoTable: {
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

const (
	videosTable          = "videos"
	dvdIDNormColumn      = "dvd_id_norm"
	serviceCodeColumn    = "service_code"
	videoActressesTable  = "video_actresses"
	videoCategoriesTable = "video_categories"
	videoDirectorsTable  = "video_directors"
)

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

// Import streams a pg_dump from r, builds a fresh sidecar database at path (via a .tmp file + atomic rename), and returns the number of video rows imported.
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

	if err := ctx.Err(); err != nil {
		return ImportResult{}, fmt.Errorf("begin tx: %w", err)
	}
	tx, err := db.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return ImportResult{}, fmt.Errorf("begin tx: %w", err)
	}

	defer func() { _ = tx.Rollback() }()
	if err := ctx.Err(); err != nil {
		return ImportResult{}, fmt.Errorf("begin tx: %w", err)
	}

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
		if err := ctx.Err(); err != nil {
			return err
		}
		schema, ok := tableSchema[row.Table]
		if !ok {
			return nil
		}
		if len(row.Values) != len(row.Columns) {
			return fmt.Errorf("%w: %s COPY row has %d values for %d columns", ErrDumpInvalid, row.Table, len(row.Values), len(row.Columns))
		}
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
	if totalVideos == 0 {
		_ = tx.Rollback()
		return ImportResult{}, fmt.Errorf("%w: no derived_video rows were stored (input missing them or every row was rejected)", ErrDumpNoRows)
	}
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

func mapDumpRow(row DumpRow, storedCols []string) []string {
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
			mapped[i] = colMap[col]
		} else {
			mapped[i] = nullSentinel
		}
	}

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
