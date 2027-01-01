package r18devdump

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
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

func requireInvalidSidecar(t *testing.T, path string, wants ...string) error {
	t.Helper()
	store, err := ValidateSidecar(context.Background(), path)
	if store != nil {
		require.NoError(t, store.Close())
	}
	require.ErrorIs(t, err, ErrDumpInvalid)
	for _, w := range wants {
		assert.ErrorContains(t, err, w)
	}
	return err
}

func TestValidateSidecar_Rejections(t *testing.T) {
	const looseVideosCols = "content_id TEXT PRIMARY KEY, dvd_id TEXT, dvd_id_norm TEXT, title_en TEXT, title_ja TEXT, comment_en TEXT, comment_ja TEXT, runtime_mins INTEGER, release_date TEXT, sample_url TEXT, maker_id TEXT, label_id TEXT, series_id TEXT, jacket_full_url TEXT, jacket_thumb_url TEXT, gallery_full_first TEXT, gallery_full_last TEXT, gallery_thumb_first TEXT, gallery_thumb_last TEXT, site_id TEXT, service_code TEXT"
	for _, tc := range []struct {
		name         string
		stmts, wants []string
	}{
		{"missing column", []string{"DROP INDEX idx_videos_dvd_id_norm", "ALTER TABLE videos DROP COLUMN dvd_id_norm"}, []string{"videos.dvd_id_norm"}},
		{"missing index", []string{"DROP INDEX idx_videos_dvd_id_norm"}, []string{"idx_videos_dvd_id_norm"}},
		{"empty provenance", []string{"DELETE FROM dump_meta"}, []string{"provenance"}},
		{"zero videos", []string{"DELETE FROM videos"}, []string{"zero videos"}},
		{"wrong meta cols", []string{"CREATE TABLE dump_meta_new (k TEXT PRIMARY KEY, v TEXT)", "INSERT INTO dump_meta_new VALUES ('source_url', 'https://example/x')", "DROP TABLE dump_meta", "ALTER TABLE dump_meta_new RENAME TO dump_meta"}, []string{"dump_meta.key"}},
		{"index squatting", []string{"DROP INDEX idx_videos_dvd_id_norm", "CREATE INDEX idx_videos_dvd_id_norm ON videos(title_en)"}, []string{"idx_videos_dvd_id_norm", "title_en"}},
		{"index wrong table", []string{"DROP INDEX idx_videos_dvd_id_norm", "CREATE INDEX idx_videos_dvd_id_norm ON video_actresses(content_id)"}, []string{"wrong table"}},
		{"partial index", []string{"DROP INDEX idx_videos_dvd_id_norm", "CREATE INDEX idx_videos_dvd_id_norm ON videos(dvd_id_norm) WHERE dvd_id_norm IS NOT NULL"}, []string{"partial"}},
		{"collation index", []string{"DROP INDEX idx_videos_dvd_id_norm", "CREATE INDEX idx_videos_dvd_id_norm ON videos(dvd_id_norm COLLATE NOCASE)"}, []string{"collations"}},
		{"text runtime_mins", []string{"CREATE TABLE videos_loose (" + looseVideosCols + ")", "INSERT INTO videos_loose (content_id, runtime_mins) VALUES ('118ipx00535', 'unknown')", "DROP TABLE videos", "ALTER TABLE videos_loose RENAME TO videos", "CREATE INDEX idx_videos_dvd_id_norm ON videos(dvd_id_norm)"}, []string{"runtime_mins"}},
		{"empty norm on real id", []string{"INSERT INTO videos (content_id, dvd_id, dvd_id_norm) VALUES ('118xyz00099', 'XYZ-99', '')"}, []string{dvdIDNormColumn}},
		{"null meta value", []string{"INSERT OR REPLACE INTO dump_meta (key, value) VALUES ('source_url', NULL)"}, []string{"NULL keys or values"}},
		{"duplicate meta keys", []string{"DROP TABLE dump_meta", "CREATE TABLE dump_meta (key TEXT, value TEXT)", "INSERT INTO dump_meta VALUES ('source_url', 'https://a/x.sql.gz'), ('source_url', 'https://b/x.sql.gz'), ('source_date', '2026-09-20'), ('imported_at', '2026-09-27T00:00:00Z')"}, []string{"duplicate keys"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := importFixture(t)
			alterFixture(t, path, tc.stmts...)
			requireInvalidSidecar(t, path, tc.wants...)
		})
	}
	t.Run("not a database", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "junk.db")
		require.NoError(t, os.WriteFile(dst, []byte("SQLite format 3\x00 but then garbage"), 0o600))
		requireInvalidSidecar(t, dst)
	})
}

func TestValidateSidecar_AcceptsIndexedLinkTablesFromOlderVersions(t *testing.T) {
	path := importFixture(t)
	alterFixture(t, path,
		"DROP TABLE video_categories",
		"CREATE TABLE video_categories (content_id TEXT NOT NULL, category_id TEXT NOT NULL, release_date TEXT, PRIMARY KEY (content_id, category_id))",
		"CREATE INDEX idx_video_categories_cid ON video_categories(content_id)",
		"INSERT INTO video_categories VALUES ('118ipx00535', '102', NULL)",
		"INSERT INTO categories VALUES ('102', 'Drama', NULL)",
	)
	store, err := ValidateSidecar(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	movie, err := store.LookupMovie(t.Context(), "IPX-535")
	require.NoError(t, err)
	require.Len(t, movie.Categories, 1)
	assert.Equal(t, "Drama", movie.Categories[0].NameEn)
}

func TestValidateHelpersAndDDL(t *testing.T) {
	assert.Equal(t, []string{contentIDColumn, dvdIDNormColumn, "service_code"}, collationScopeColumns(videosTable))
	assert.Equal(t, []string{"id"}, collationScopeColumns("actresses"))
	assert.Equal(t, []string{contentIDColumn, "actress_id"}, collationScopeColumns(videoActressesTable))
	assert.Nil(t, collationScopeColumns("must_never_exist"))
	assert.NoError(t, interpretQuickCheck("ok"))
	assert.NoError(t, interpretQuickCheck(" ok \n"))
	err := interpretQuickCheck("page 3 btree corruption")
	require.ErrorIs(t, err, ErrDumpInvalid)
	assert.ErrorContains(t, err, "corruption")

	require.Equal(t, `a TEXT DEFAULT 'x,(y)', "b,c" TEXT, PRIMARY KEY (a, "b,c")`, ddlBody(`CREATE TABLE "t(" /* ignored ( */ (a TEXT DEFAULT 'x,(y)', "b,c" TEXT, PRIMARY KEY (a, "b,c"))`))
	require.Equal(t, []string{`a TEXT DEFAULT 'x,(y)'`, ` "b,c" TEXT`, ` PRIMARY KEY (a, "b,c")`}, splitColumnsDDL(`a TEXT DEFAULT 'x,(y)', "b,c" TEXT, PRIMARY KEY (a, "b,c")`))
	for _, ddl := range []string{`"content_id" TEXT COLLATE /* comment */ "NOCASE"`, "`content_id` TEXT COLLATE -- comment\n[NOCASE]"} {
		name, coll, ok := segmentColumnAndCollation(ddl)
		assert.True(t, ok && name == "content_id" && coll == "NOCASE")
	}
	for _, ddl := range []string{`content_id TEXT /* COLLATE NOCASE`, "content_id TEXT -- COLLATE NOCASE", `content_id TEXT DEFAULT 'COLLATE NOCASE'`} {
		_, _, ok := segmentColumnAndCollation(ddl)
		assert.False(t, ok)
	}
	for _, ddl := range []string{`"unterminated`, `[]`, `''`, `"a""b"`, "`a``b`"} {
		_, end, _, quoted := ddlToken(ddl, 0)
		assert.True(t, end == len(ddl) && quoted)
	}
	assert.Equal(t, "x", unquoteIdent("x"))
	assert.Empty(t, ddlBody(`CREATE TABLE t (missing`))
	assert.Empty(t, ddlBody(`CREATE TABLE t )`))
}

func TestValidateStages_ErrorsAndCancelledContext(t *testing.T) {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "x.db"))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	err = validateStructure(context.Background(), db)
	require.ErrorIs(t, err, ErrDumpInvalid)
	assert.ErrorContains(t, err, "missing required table")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.ErrorContains(t, validateColumns(ctx, db, "videos", []string{"content_id"}), "column probe")
	for _, s := range []struct {
		name string
		fn   func(context.Context, *sql.DB) error
	}{
		{"provenance", validateProvenance}, {"noNullMetaKeys", validateNoNullMetaKeys}, {"logicalKeys", validateLogicalKeys},
		{"normConsistency", validateNormConsistency}, {"columnTypes", validateColumnTypes}, {"structure", validateStructure},
		{"indexes", validateIndexes}, {"nonEmpty", validateNonEmpty}, {"integrity", validateIntegrity},
		{"tableDDL", func(c context.Context, d *sql.DB) error {
			return checkTableDDL(c, d, "videos", tableSchema[derivedVideoTable].columns)
		}},
	} {
		require.ErrorIs(t, s.fn(ctx, db), ErrDumpInvalid, s.name)
	}

	memDB, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	memDB.SetMaxOpenConns(1)
	defer func() { _ = memDB.Close() }()
	_, err = memDB.Exec("CREATE TABLE videos(content_id TEXT PRIMARY KEY)")
	require.NoError(t, err)
	err = checkVideoLogicalKey(context.Background(), memDB)
	require.ErrorIs(t, err, ErrDumpInvalid)
	assert.ErrorContains(t, err, "service_code type probe")
	err = checkVideoLogicalKey(ctx, memDB)
	require.ErrorIs(t, err, ErrDumpInvalid)
	assert.ErrorContains(t, err, "primary-key probe")
}

func TestValidateSidecar_UnreadableLogicalKeyPreservesDumpAndRecovers(t *testing.T) {
	path := importFixture(t)
	alterFixture(t, path, `INSERT INTO actresses (id, name_romaji) VALUES ('actress-1', 'Example Actress')`, `INSERT INTO video_actresses (content_id, actress_id) VALUES ('118ipx00535', 'actress-1')`)
	healthy, err := ValidateSidecar(t.Context(), path)
	require.NoError(t, err)
	wantMovie, err := healthy.LookupMovie(t.Context(), "IPX-535")
	require.NoError(t, err)
	wantStats, err := healthy.Stats(t.Context())
	require.NoError(t, err)
	require.NoError(t, healthy.Close())

	alterFixture(t, path, `ALTER TABLE actresses RENAME TO logical_key_fixture_actresses`, `CREATE VIEW actresses AS SELECT abs(-9223372036854775808) AS id, name_romaji, image_url, name_kanji, name_kana FROM logical_key_fixture_actresses`)
	before := readFileBytes(t, path)
	requireInvalidSidecar(t, path, "actresses logical-key probe", "integer overflow")
	require.Equal(t, before, readFileBytes(t, path))

	moved := path + ".rejected"
	require.NoError(t, os.Rename(path, moved))
	require.NoError(t, os.Rename(moved, path))
	alterFixture(t, path, `DROP VIEW actresses`, `ALTER TABLE logical_key_fixture_actresses RENAME TO actresses`)
	recovered, err := ValidateSidecar(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, recovered.Close()) })
	gotMovie, err := recovered.LookupMovie(t.Context(), "IPX-535")
	require.NoError(t, err)
	require.Equal(t, wantMovie, gotMovie)
	gotStats, err := recovered.Stats(t.Context())
	require.NoError(t, err)
	require.Equal(t, wantStats, gotStats)
}

func TestValidateNormConsistency_Faults(t *testing.T) {
	for _, mode := range []string{"query", "scan", "iterate", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			db := openStubDB(t, func(context.Context, string) (driver.Rows, error) {
				if mode == "query" {
					return nil, errors.New("synthetic norm query failure")
				}
				if mode == "scan" {
					return &stubSQLRows{cols: []string{"dvd_id"}, rows: [][]driver.Value{{"AB-01"}}}, nil
				}
				var eofErr error
				if mode == "iterate" {
					eofErr = errors.New("synthetic norm iteration failure")
				}
				return &stubSQLRows{cols: []string{"dvd_id", "dvd_id_norm", "norm_type"}, rows: [][]driver.Value{{"AB-01", "AB01", "text"}}, eofErr: eofErr}, nil
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "cancelled" {
				cancel()
			}
			err := validateNormConsistency(ctx, db)
			require.ErrorIs(t, err, ErrDumpInvalid)
			require.ErrorContains(t, err, "norm consistency probe")
			if mode == "scan" || mode == "iterate" {
				require.ErrorContains(t, err, mode)
			}
		})
	}
}

func collatedProvenanceFixture(t *testing.T, collation string) string {
	t.Helper()
	path := importFixture(t)
	alterFixture(t, path,
		"CREATE TABLE dump_meta_collated (key TEXT COLLATE "+collation+" PRIMARY KEY, value TEXT)",
		"INSERT INTO dump_meta_collated SELECT key, value FROM dump_meta", "DROP TABLE dump_meta", "ALTER TABLE dump_meta_collated RENAME TO dump_meta",
		"UPDATE dump_meta SET value = '2026-09-20' WHERE key = 'source_date'", "UPDATE dump_meta SET value = '2026-09-27T00:00:00Z' WHERE key = 'imported_at'")
	return path
}

func TestValidateSidecar_ProvenanceSpellingAndBlankValues(t *testing.T) {
	for _, collation := range []string{"BINARY", "NOCASE", "RTRIM"} {
		for _, key := range []string{"source_url", "source_date", "imported_at"} {
			t.Run("spelling/"+collation+"/"+key, func(t *testing.T) {
				path := collatedProvenanceFixture(t, collation)
				rep := strings.ToUpper(key)
				if collation == "RTRIM" {
					rep = key + " "
				}
				alterFixture(t, path, fmt.Sprintf("UPDATE dump_meta SET key = '%s' WHERE key = '%s'", rep, key))
				requireInvalidSidecar(t, path, "missing required provenance keys")
			})
		}
		for _, key := range []string{"source_url", "imported_at"} {
			path := collatedProvenanceFixture(t, collation)
			for _, v := range []struct{ name, sql string }{
				{"empty", "''"}, {"spaces", "'   '"}, {"ascii_ws", "char(9)||char(10)||char(11)||char(12)||char(13)"},
				{"unicode_ws", "char(160)||char(8195)"}, {"empty_blob", "X''"},
			} {
				t.Run("blank/"+collation+"/"+key+"/"+v.name, func(t *testing.T) {
					alterFixture(t, path, "PRAGMA synchronous = OFF", fmt.Sprintf("UPDATE dump_meta SET value = %s WHERE key COLLATE BINARY = '%s'", v.sql, key))
					requireInvalidSidecar(t, path, "provenance")
				})
			}
		}
	}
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
		{"extra_key_dup", "PRIMARY KEY(content_id, service_code, extra_key)", "TEXT", "TEXT", "('raw001', 'digital', '', 'a'), ('raw001', 'digital', '', 'b')", "duplicate content_id"},
		{"service_col_nocase", "PRIMARY KEY(content_id, service_code)", "TEXT", "TEXT COLLATE NOCASE", "('raw001', 'digital', '', 'a')", "service_code declares COLLATE NOCASE"},
		{"service_col_rtrim", "PRIMARY KEY(content_id, service_code)", "TEXT", "TEXT COLLATE RTRIM", "('raw001', 'digital', '', 'a')", "service_code declares COLLATE RTRIM"},
		{"legacy_service_nocase", "PRIMARY KEY(content_id)", "TEXT", "TEXT COLLATE NOCASE", "('raw001', NULL, '', 'a')", "service_code declares COLLATE NOCASE"},
		{"service_pk_nocase", "PRIMARY KEY(content_id, service_code COLLATE NOCASE)", "TEXT", "TEXT", "('raw001', 'digital', '', 'a')", "primary key has non-BINARY COLLATE"},
		{"content_pk_rtrim", "PRIMARY KEY(content_id COLLATE RTRIM, service_code)", "TEXT", "TEXT", "('raw001', 'digital', '', 'a')", "primary key has non-BINARY COLLATE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := importFixture(t)
			cols := make([]string, 0, len(tableSchema[derivedVideoTable].columns)+2)
			for _, col := range tableSchema[derivedVideoTable].columns {
				typ := "TEXT"
				switch col {
				case contentIDColumn:
					typ = tc.contentType
				case "service_code":
					typ = tc.serviceType
				case "runtime_mins":
					typ = "INTEGER"
				}
				cols = append(cols, col+" "+typ)
			}
			cols = append(cols, "extra_key TEXT")
			if tc.key != "" {
				cols = append(cols, tc.key)
			}
			alterFixture(t, path, "CREATE TABLE videos_variant ("+strings.Join(cols, ", ")+")", "INSERT INTO videos_variant (content_id, service_code, dvd_id_norm, extra_key) VALUES "+tc.values, "DROP TABLE videos", "ALTER TABLE videos_variant RENAME TO videos", "CREATE INDEX idx_videos_dvd_id_norm ON videos(dvd_id_norm)")
			requireInvalidSidecar(t, path, tc.want)
		})
	}
}
