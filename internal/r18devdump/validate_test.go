package r18devdump

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const oneRowDump = "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n"

func importFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dump.db")
	_, err := Import(context.Background(), strings.NewReader(oneRowDump), path, ImportOptions{SourceURL: "https://example/dumps/r18dotdev_dump_2026-09-20.sql.gz"})
	require.NoError(t, err)
	return path
}

func alterFixture(t *testing.T, path string, stmts ...string) {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	for _, s := range stmts {
		_, err := db.Exec(s)
		require.NoError(t, err)
	}
}

func TestValidateSidecar_MissingColumnRejected(t *testing.T) {
	path := importFixture(t)
	alterFixture(t, path, "DROP INDEX idx_videos_dvd_id_norm", "ALTER TABLE videos DROP COLUMN dvd_id_norm")
	_, err := ValidateSidecar(context.Background(), path)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrDumpInvalid))
	assert.Contains(t, err.Error(), "videos.dvd_id_norm")
}

func TestValidateSidecar_MissingIndexRejected(t *testing.T) {
	path := importFixture(t)
	alterFixture(t, path, "DROP INDEX idx_videos_dvd_id_norm")
	_, err := ValidateSidecar(context.Background(), path)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrDumpInvalid))
	assert.Contains(t, err.Error(), "idx_videos_dvd_id_norm")
}

func TestValidateSidecar_EmptyProvenanceRejected(t *testing.T) {
	path := importFixture(t)
	alterFixture(t, path, "DELETE FROM dump_meta")
	_, err := ValidateSidecar(context.Background(), path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "provenance")
}

func TestValidateSidecar_ZeroVideosRejected(t *testing.T) {
	path := importFixture(t)
	alterFixture(t, path, "DELETE FROM videos")
	_, err := ValidateSidecar(context.Background(), path)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDumpInvalid)
	assert.Contains(t, err.Error(), "zero videos")
}

func TestValidateSidecar_WrongMetaColumnsRejected(t *testing.T) {
	// Codex: a dump_meta with a row count but no key/value columns passes the
	// old count-only check while breaking every provenance read afterward.
	path := importFixture(t)
	alterFixture(t, path,
		"CREATE TABLE dump_meta_new (k TEXT PRIMARY KEY, v TEXT)",
		"INSERT INTO dump_meta_new VALUES ('source_url', 'https://example/x')",
		"DROP TABLE dump_meta",
		"ALTER TABLE dump_meta_new RENAME TO dump_meta")
	_, err := ValidateSidecar(context.Background(), path)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDumpInvalid)
	assert.Contains(t, err.Error(), "dump_meta.key")
}

func TestValidateSidecar_IndexNameSquattingRejected(t *testing.T) {
	// Codex: an index named like ours but defined on the wrong column passes
	// name-only validation while turning every lookup into a full table scan.
	path := importFixture(t)
	alterFixture(t, path,
		"DROP INDEX idx_videos_dvd_id_norm",
		"CREATE INDEX idx_videos_dvd_id_norm ON videos(title_en)")
	_, err := ValidateSidecar(context.Background(), path)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDumpInvalid)
	assert.Contains(t, err.Error(), "idx_videos_dvd_id_norm")
	assert.Contains(t, err.Error(), "title_en")
}

func TestValidateSidecar_IndexWrongTableRejected(t *testing.T) {
	path := importFixture(t)
	alterFixture(t, path,
		"DROP INDEX idx_videos_dvd_id_norm",
		"CREATE INDEX idx_videos_dvd_id_norm ON video_actresses(content_id)")
	_, err := ValidateSidecar(context.Background(), path)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDumpInvalid)
	assert.Contains(t, err.Error(), "wrong table")
}

func TestValidateSidecar_PartialIndexPredicateRejected(t *testing.T) {
	// Codex: the required name with a WHERE predicate satisfies name/table/
	// column probes but is unusable for unconditional lookups.
	path := importFixture(t)
	alterFixture(t, path,
		"DROP INDEX idx_videos_dvd_id_norm",
		"CREATE INDEX idx_videos_dvd_id_norm ON videos(dvd_id_norm) WHERE dvd_id_norm IS NOT NULL")
	_, err := ValidateSidecar(context.Background(), path)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDumpInvalid)
	assert.Contains(t, err.Error(), "partial")
}

func looseTableFixture(t *testing.T, table, colsDDL, rowsSQL string) string {
	t.Helper()
	path := importFixture(t)
	alterFixture(t, path,
		"CREATE TABLE "+table+"_loose ("+colsDDL+")",
		rowsSQL,
		"DROP TABLE "+table,
		"ALTER TABLE "+table+"_loose RENAME TO "+table)
	return path
}

func TestValidateSidecar_CollationIndexRejected(t *testing.T) {
	path := importFixture(t)
	alterFixture(t, path,
		"DROP INDEX idx_videos_dvd_id_norm",
		"CREATE INDEX idx_videos_dvd_id_norm ON videos(dvd_id_norm COLLATE NOCASE)")
	_, err := ValidateSidecar(context.Background(), path)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDumpInvalid)
	assert.Contains(t, err.Error(), "collations")
}

func TestValidateSidecar_TextRuntimeMinsRejected(t *testing.T) {
	// Codex: SQLite affinity doesn't constrain storage, so a loose rebuild may
	// carry 'unknown' where the reads scan sql.NullInt64.
	path := looseTableFixture(t, "videos",
		"content_id TEXT PRIMARY KEY, dvd_id TEXT, dvd_id_norm TEXT, title_en TEXT, title_ja TEXT, comment_en TEXT, comment_ja TEXT, runtime_mins INTEGER, release_date TEXT, sample_url TEXT, maker_id TEXT, label_id TEXT, series_id TEXT, jacket_full_url TEXT, jacket_thumb_url TEXT, gallery_full_first TEXT, gallery_full_last TEXT, gallery_thumb_first TEXT, gallery_thumb_last TEXT, site_id TEXT, service_code TEXT",
		"INSERT INTO videos_loose (content_id, runtime_mins) VALUES ('118ipx00535', 'unknown')")
	alterFixture(t, path, "CREATE INDEX idx_videos_dvd_id_norm ON videos(dvd_id_norm)")
	_, err := ValidateSidecar(context.Background(), path)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDumpInvalid)
	assert.Contains(t, err.Error(), "runtime_mins")
}

func TestValidateSidecar_EmptyNormOnRealIDRejected(t *testing.T) {
	path := importFixture(t)
	alterFixture(t, path,
		"INSERT INTO videos (content_id, dvd_id, dvd_id_norm) VALUES ('118xyz00099', 'XYZ-99', '')")
	_, err := ValidateSidecar(context.Background(), path)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDumpInvalid)
	assert.Contains(t, err.Error(), dvdIDNormColumn)
}

func TestValidateSidecar_NullMetaValueRejected(t *testing.T) {
	path := importFixture(t)
	alterFixture(t, path,
		"INSERT OR REPLACE INTO dump_meta (key, value) VALUES ('source_url', NULL)")
	_, err := ValidateSidecar(context.Background(), path)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDumpInvalid)
	assert.Contains(t, err.Error(), "NULL keys or values")
}

func TestValidateSidecar_DuplicateMetaKeysRejected(t *testing.T) {
	// Codex: duplicate source_url rows make Update's skip decision
	// nondeterministic (loadMeta overwrites map entries unordered).
	path := importFixture(t)
	alterFixture(t, path,
		"DROP TABLE dump_meta",
		"CREATE TABLE dump_meta (key TEXT, value TEXT)",
		"INSERT INTO dump_meta VALUES ('source_url', 'https://a/x.sql.gz'), ('source_url', 'https://b/x.sql.gz'), ('source_date', '2026-09-20'), ('imported_at', '2026-09-27T00:00:00Z')")
	_, err := ValidateSidecar(context.Background(), path)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDumpInvalid)
	assert.Contains(t, err.Error(), "duplicate keys")
}

func TestValidateSidecar_NotADatabase(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "junk.db")
	require.NoError(t, os.WriteFile(dst, []byte("SQLite format 3\x00 but then garbage"), 0o600))
	_, err := ValidateSidecar(context.Background(), dst)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrDumpInvalid))
}

func TestCollationScopeColumns(t *testing.T) {
	assert.Equal(t, []string{contentIDColumn, dvdIDNormColumn, "service_code"}, collationScopeColumns(videosTable))
	assert.Equal(t, []string{"id"}, collationScopeColumns("actresses"))
	assert.Equal(t, []string{contentIDColumn, "actress_id"}, collationScopeColumns(videoActressesTable))
	assert.Nil(t, collationScopeColumns("must_never_exist"))
}

func TestDDLQuotedAndCommentDelimiters(t *testing.T) {
	require.Equal(t, `a TEXT DEFAULT 'x,(y)', "b,c" TEXT, PRIMARY KEY (a, "b,c")`,
		ddlBody(`CREATE TABLE "t(" /* ignored ( */ (a TEXT DEFAULT 'x,(y)', "b,c" TEXT, PRIMARY KEY (a, "b,c"))`))
	require.Equal(t, []string{`a TEXT DEFAULT 'x,(y)'`, ` "b,c" TEXT`, ` PRIMARY KEY (a, "b,c")`},
		splitColumnsDDL(`a TEXT DEFAULT 'x,(y)', "b,c" TEXT, PRIMARY KEY (a, "b,c")`))
	for _, ddl := range []string{`"content_id" TEXT COLLATE /* comment */ "NOCASE"`, "`content_id` TEXT COLLATE -- comment\n[NOCASE]"} {
		name, coll, ok := segmentColumnAndCollation(ddl)
		require.Equal(t, "content_id", name)
		require.Equal(t, "NOCASE", coll)
		require.True(t, ok)
	}
	for _, ddl := range []string{`content_id TEXT /* COLLATE NOCASE`, "content_id TEXT -- COLLATE NOCASE", `content_id TEXT DEFAULT 'COLLATE NOCASE'`} {
		_, _, ok := segmentColumnAndCollation(ddl)
		require.False(t, ok)
	}
	for _, ddl := range []string{`"unterminated`, `[]`, `''`, `"a""b"`, "`a``b`"} {
		_, end, _, quoted := ddlToken(ddl, 0)
		require.Equal(t, len(ddl), end)
		require.True(t, quoted)
	}
	require.Equal(t, "x", unquoteIdent("x"))
	require.Empty(t, ddlBody(`CREATE TABLE t (missing`))
	require.Empty(t, ddlBody(`CREATE TABLE t )`))
}

// Direct stage calls with a pre-cancelled context deterministically cover
// every stage's transport-error branch (the first DB touch fails instantly).
func TestValidateStages_CancelledContext(t *testing.T) {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "x.db"))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	stages := []struct {
		name string
		fn   func(context.Context, *sql.DB) error
	}{
		{"provenance", validateProvenance},
		{"noNullMetaKeys", validateNoNullMetaKeys},
		{"logicalKeys", validateLogicalKeys},
		{"normConsistency", validateNormConsistency},
		{"tableDDL", func(ctx context.Context, db *sql.DB) error {
			return checkTableDDL(ctx, db, "videos", tableSchema[derivedVideoTable].columns)
		}},
		{"columnTypes", validateColumnTypes},
		{"structure", validateStructure},
		{"indexes", validateIndexes},
		{"nonEmpty", validateNonEmpty},
		{"integrity", validateIntegrity},
	}
	for _, s := range stages {
		t.Run(s.name, func(t *testing.T) {
			err := s.fn(ctx, db)
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrDumpInvalid)
		})
	}
}

func TestInterpretQuickCheck(t *testing.T) {
	assert.NoError(t, interpretQuickCheck("ok"))
	assert.NoError(t, interpretQuickCheck(" ok \n"))
	err := interpretQuickCheck("page 3 btree corruption")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDumpInvalid)
	assert.Contains(t, err.Error(), "corruption")
}

func TestValidateStructure_MissingTableAndColumnPath(t *testing.T) {
	// Empty database: first required table is simply absent.
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "empty.db"))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	err = validateStructure(context.Background(), db)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDumpInvalid)
	assert.Contains(t, err.Error(), "missing required table")

	// Column probe failure at the column stage (first column query).
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = validateColumns(ctx, db, "videos", []string{"content_id"})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDumpInvalid)
	assert.Contains(t, err.Error(), "column probe")
}

func TestValidateSidecar_UnreadableLogicalKeyPreservesDumpAndRecovers(t *testing.T) {
	path := importFixture(t)
	alterFixture(t, path,
		`INSERT INTO actresses (id, name_romaji) VALUES ('actress-1', 'Example Actress')`,
		`INSERT INTO video_actresses (content_id, actress_id) VALUES ('118ipx00535', 'actress-1')`)

	healthy, err := ValidateSidecar(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, healthy.Close()) })
	wantMovie, err := healthy.LookupMovie(t.Context(), "IPX-535")
	require.NoError(t, err)
	require.NotNil(t, wantMovie)
	require.Len(t, wantMovie.Actresses, 1)
	wantStats, err := healthy.Stats(t.Context())
	require.NoError(t, err)
	require.NoError(t, healthy.Close())

	// The view has every required column and prepares normally. Evaluating
	// its logical key fails in SQLite, so validation must reject it before
	// publishing a Store instead of treating an unreadable key as valid.
	alterFixture(t, path,
		`ALTER TABLE actresses RENAME TO logical_key_fixture_actresses`,
		`CREATE VIEW actresses AS
			SELECT abs(-9223372036854775808) AS id, name_romaji,
				image_url, name_kanji, name_kana FROM logical_key_fixture_actresses`)
	before, err := os.ReadFile(path)
	require.NoError(t, err)

	rejected, err := ValidateSidecar(t.Context(), path)
	if rejected != nil {
		t.Cleanup(func() { require.NoError(t, rejected.Close()) })
	}
	require.ErrorIs(t, err, ErrDumpInvalid)
	require.Nil(t, rejected, "a failed validation must not return a usable Store")
	require.Contains(t, err.Error(), "actresses logical-key probe")
	require.Contains(t, err.Error(), "integer overflow")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after, "validation must leave the rejected sidecar unchanged")

	// Rejected sidecars must be replaceable immediately. In particular,
	// Windows cannot rename the database while SQLite retains its handle.
	moved := path + ".rejected"
	require.NoError(t, os.Rename(path, moved))
	require.NoError(t, os.Rename(moved, path))
	alterFixture(t, path,
		`DROP VIEW actresses`,
		`ALTER TABLE logical_key_fixture_actresses RENAME TO actresses`)

	recovered, err := ValidateSidecar(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, recovered.Close()) })
	gotMovie, err := recovered.LookupMovie(t.Context(), "IPX-535")
	require.NoError(t, err)
	require.Equal(t, wantMovie, gotMovie, "repair must preserve the original movie and actress")
	gotStats, err := recovered.Stats(t.Context())
	require.NoError(t, err)
	require.Equal(t, wantStats, gotStats, "validation must preserve row count and provenance")
}

type normValidationFaultDriver struct{ mode string }
type normValidationFaultConn struct{ mode string }
type normValidationFaultRows struct {
	mode string
	read bool
}

func (d *normValidationFaultDriver) Open(string) (driver.Conn, error) {
	return &normValidationFaultConn{mode: d.mode}, nil
}
func (*normValidationFaultConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unused prepare")
}
func (*normValidationFaultConn) Close() error { return nil }
func (*normValidationFaultConn) Begin() (driver.Tx, error) {
	return nil, errors.New("unused transaction")
}
func (c *normValidationFaultConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	if c.mode == "query" {
		return nil, errors.New("synthetic norm query failure")
	}
	return &normValidationFaultRows{mode: c.mode}, nil
}
func (r *normValidationFaultRows) Columns() []string {
	if r.mode == "scan" {
		return []string{"dvd_id"}
	}
	return []string{"dvd_id", "dvd_id_norm", "norm_type"}
}
func (*normValidationFaultRows) Close() error { return nil }
func (r *normValidationFaultRows) Next(dest []driver.Value) error {
	if !r.read {
		r.read = true
		dest[0] = "AB-01"
		if r.mode != "scan" {
			dest[1] = "AB01"
			dest[2] = "text"
		}
		return nil
	}
	if r.mode == "iterate" {
		return errors.New("synthetic norm iteration failure")
	}
	return io.EOF
}

func TestValidateNormConsistency_Faults(t *testing.T) {
	for _, mode := range []string{"query", "scan", "iterate", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			name := "norm-validation-" + mode
			sql.Register(name, &normValidationFaultDriver{mode: mode})
			db, err := sql.Open(name, "")
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "cancelled" {
				cancel()
			}
			err = validateNormConsistency(ctx, db)
			require.ErrorIs(t, err, ErrDumpInvalid)
			require.Contains(t, err.Error(), "norm consistency probe")
			if mode == "scan" || mode == "iterate" {
				require.Contains(t, err.Error(), mode)
			}
		})
	}
}

func collatedProvenanceFixture(t *testing.T, collation string) string {
	t.Helper()
	path := importFixture(t)
	alterFixture(t, path,
		"CREATE TABLE dump_meta_collated (key TEXT COLLATE "+collation+" PRIMARY KEY, value TEXT)",
		"INSERT INTO dump_meta_collated SELECT key, value FROM dump_meta",
		"DROP TABLE dump_meta",
		"ALTER TABLE dump_meta_collated RENAME TO dump_meta",
		"UPDATE dump_meta SET value = '2026-09-20' WHERE key = 'source_date'",
		"UPDATE dump_meta SET value = '2026-09-27T00:00:00Z' WHERE key = 'imported_at'")
	return path
}

func TestValidateSidecar_ProvenanceKeysRequireExactSpelling(t *testing.T) {
	for _, collation := range []string{"BINARY", "NOCASE", "RTRIM"} {
		for _, key := range []string{"source_url", "source_date", "imported_at"} {
			t.Run(collation+"/"+key, func(t *testing.T) {
				path := collatedProvenanceFixture(t, collation)
				replacement := strings.ToUpper(key)
				if collation == "RTRIM" {
					replacement = key + " "
				}
				alterFixture(t, path, fmt.Sprintf("UPDATE dump_meta SET key = '%s' WHERE key = '%s'", replacement, key))
				store, err := ValidateSidecar(context.Background(), path)
				if store != nil {
					stats, statsErr := store.Stats(context.Background())
					t.Logf("accepted noncanonical %q: stats=%+v, err=%v", replacement, stats, statsErr)
					require.NoError(t, store.Close())
				}
				require.ErrorIs(t, err, ErrDumpInvalid)
				require.Nil(t, store)
				require.Contains(t, err.Error(), "missing required provenance keys")
			})
		}
	}
}

// variantValidationFixture deliberately omits the importer's partial unique
// index. Uploaded sidecars are read-only: validation must prove the stored
// tuples themselves are unique, including tuples whose service is NULL.
func variantValidationFixture(t *testing.T, primaryKey, contentType, serviceType, values string) string {
	t.Helper()
	path := importFixture(t)
	columns := make([]string, 0, len(tableSchema[derivedVideoTable].columns)+2)
	for _, column := range tableSchema[derivedVideoTable].columns {
		typ := "TEXT"
		switch column {
		case contentIDColumn:
			typ = contentType
		case "service_code":
			typ = serviceType
		case "runtime_mins":
			typ = "INTEGER"
		}
		columns = append(columns, column+" "+typ)
	}
	columns = append(columns, "extra_key TEXT")
	if primaryKey != "" {
		columns = append(columns, primaryKey)
	}
	alterFixture(t, path,
		"CREATE TABLE videos_variant ("+strings.Join(columns, ", ")+")",
		"INSERT INTO videos_variant (content_id, service_code, dvd_id_norm, extra_key) VALUES "+values,
		"DROP TABLE videos",
		"ALTER TABLE videos_variant RENAME TO videos",
		"CREATE INDEX idx_videos_dvd_id_norm ON videos(dvd_id_norm)",
	)
	return path
}

func TestValidateSidecar_ServiceVariantMalformedKeys(t *testing.T) {
	for _, tc := range []struct {
		name, key, contentType, serviceType, values, want string
	}{
		{"duplicate_null_service", "PRIMARY KEY(content_id, service_code)", "TEXT", "TEXT", "('raw001', NULL, '', 'a'), ('raw001', NULL, '', 'b')", "duplicate content_id+service_code"},
		{"null_content", "PRIMARY KEY(content_id, service_code)", "TEXT", "TEXT", "(NULL, 'digital', '', 'a')", "NULL content_id"},
		{"null_both", "PRIMARY KEY(content_id, service_code)", "TEXT", "TEXT", "(NULL, NULL, '', 'a')", "NULL content_id"},
		{"blank_content", "PRIMARY KEY(content_id, service_code)", "TEXT", "TEXT", "('', 'digital', '', 'a')", "noncanonical"},
		{"padded_content_null_service", "PRIMARY KEY(content_id, service_code)", "TEXT", "TEXT", "(' raw001', NULL, '', 'a')", "noncanonical"},
		{"control_content_null_service", "PRIMARY KEY(content_id, service_code)", "TEXT", "TEXT", "('raw' || char(0) || '001', NULL, '', 'a')", "noncanonical"},
		{"blob_content", "PRIMARY KEY(content_id, service_code)", "BLOB", "TEXT", "(x'726177303031', 'digital', '', 'a')", "non-TEXT content_id+service_code"},
		{"integer_content", "PRIMARY KEY(content_id, service_code)", "BLOB", "TEXT", "(123, 'digital', '', 'a')", "non-TEXT content_id+service_code"},
		{"blob_service", "PRIMARY KEY(content_id, service_code)", "TEXT", "TEXT", "('raw001', x'6469676974616c', '', 'a')", "non-TEXT content_id+service_code"},
		{"integer_service", "PRIMARY KEY(content_id, service_code)", "TEXT", "BLOB", "('raw001', 123, '', 'a')", "non-TEXT content_id+service_code"},
		{"real_service", "PRIMARY KEY(content_id, service_code)", "TEXT", "BLOB", "('raw001', 1.25, '', 'a')", "non-TEXT content_id+service_code"},
		{"legacy_blob_service", "PRIMARY KEY(content_id)", "TEXT", "TEXT", "('raw001', x'6469676974616c', '', 'a')", "non-TEXT service_code"},
		{"legacy_integer_service", "PRIMARY KEY(content_id)", "TEXT", "BLOB", "('raw001', 123, '', 'a')", "non-TEXT service_code"},
		{"reordered_key", "PRIMARY KEY(service_code, content_id)", "TEXT", "TEXT", "('raw001', 'digital', '', 'a')", "primary key does not start with content_id"},
		{"no_primary_key", "", "TEXT", "TEXT", "('raw001', 'digital', '', 'a')", "primary key does not start with content_id"},
		{"no_key_distinct_services", "", "TEXT", "TEXT", "('raw001', 'digital', '', 'a'), ('raw001', 'rental', '', 'b')", "duplicate content_id"},
		{"extra_key_cannot_hide_duplicate_tuple", "PRIMARY KEY(content_id, service_code, extra_key)", "TEXT", "TEXT", "('raw001', 'digital', '', 'a'), ('raw001', 'digital', '', 'b')", "duplicate content_id"},
		{"service_column_nocase", "PRIMARY KEY(content_id, service_code)", "TEXT", "TEXT COLLATE NOCASE", "('raw001', 'digital', '', 'a')", "service_code declares COLLATE NOCASE"},
		{"service_column_rtrim", "PRIMARY KEY(content_id, service_code)", "TEXT", "TEXT COLLATE RTRIM", "('raw001', 'digital', '', 'a')", "service_code declares COLLATE RTRIM"},
		{"legacy_service_column_nocase", "PRIMARY KEY(content_id)", "TEXT", "TEXT COLLATE NOCASE", "('raw001', NULL, '', 'a')", "service_code declares COLLATE NOCASE"},
		{"service_pk_nocase", "PRIMARY KEY(content_id, service_code COLLATE NOCASE)", "TEXT", "TEXT", "('raw001', 'digital', '', 'a')", "primary key has non-BINARY COLLATE"},
		{"content_pk_rtrim", "PRIMARY KEY(content_id COLLATE RTRIM, service_code)", "TEXT", "TEXT", "('raw001', 'digital', '', 'a')", "primary key has non-BINARY COLLATE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := variantValidationFixture(t, tc.key, tc.contentType, tc.serviceType, tc.values)
			store, err := ValidateSidecar(context.Background(), path)
			if store != nil {
				require.NoError(t, store.Close())
			}
			require.ErrorIs(t, err, ErrDumpInvalid)
			require.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestCheckVideoLogicalKey_QueryFailures(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.Exec("CREATE TABLE videos(content_id TEXT PRIMARY KEY)")
	require.NoError(t, err)
	err = checkVideoLogicalKey(context.Background(), db)
	require.ErrorIs(t, err, ErrDumpInvalid)
	require.Contains(t, err.Error(), "service_code type probe")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = checkVideoLogicalKey(ctx, db)
	require.ErrorIs(t, err, ErrDumpInvalid)
	require.Contains(t, err.Error(), "primary-key probe")
}

func TestValidateSidecar_RejectsBlankRequiredProvenance(t *testing.T) {
	for _, collation := range []string{"BINARY", "NOCASE", "RTRIM"} {
		for _, key := range []string{"source_url", "imported_at"} {
			path := collatedProvenanceFixture(t, collation)
			for _, value := range []struct{ name, sql string }{
				{"empty", "''"},
				{"spaces", "'   '"},
				{"ascii_whitespace", "char(9)||char(10)||char(11)||char(12)||char(13)"},
				{"unicode_whitespace", "char(160)||char(8195)"},
				{"empty_blob", "X''"},
			} {
				t.Run(collation+"/"+key+"/"+value.name, func(t *testing.T) {
					alterFixture(t, path, "PRAGMA synchronous = OFF", fmt.Sprintf("UPDATE dump_meta SET value = %s WHERE key COLLATE BINARY = '%s'", value.sql, key))
					store, err := ValidateSidecar(context.Background(), path)
					if store != nil {
						require.NoError(t, store.Close())
					}
					require.ErrorIs(t, err, ErrDumpInvalid)
					require.Nil(t, store)
					require.Contains(t, err.Error(), "provenance")
				})
			}
		}
	}
}
