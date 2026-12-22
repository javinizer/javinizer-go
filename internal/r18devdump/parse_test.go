package r18devdump

import (
	"errors"
	"io"
	"strings"
	"testing"
)

// videoRow is the (content_id, dvd_id) pair extracted from a derived_video
// DumpRow, used by the parser tests to assert on parsed content.
type videoRow struct {
	ContentID string
	DVDID     string
}

// indexOf returns the index of s in slice, or -1 if absent.
func indexOf(slice []string, s string) int {
	for i, v := range slice {
		if v == s {
			return i
		}
	}
	return -1
}

// parseVideos extracts (content_id, dvd_id) pairs from the derived_video
// table in a dump. It mirrors the column-name resolution that the import
// pipeline relies on, exercising ParseDump's robustness (column ordering,
// quoted tables, malformed headers, chunked readers, large buffers).
func parseVideos(r io.Reader) ([]videoRow, error) {
	var rows []videoRow
	found := false
	err := ParseDump(r, func(row DumpRow) error {
		if row.Table != derivedVideoTable {
			return nil
		}
		found = true
		cidIdx, didIdx := indexOf(row.Columns, "content_id"), indexOf(row.Columns, "dvd_id")
		if cidIdx < 0 || didIdx < 0 || cidIdx >= len(row.Values) || didIdx >= len(row.Values) {
			return nil
		}
		contentID := row.Values[cidIdx]
		dvdID := row.Values[didIdx]
		if dvdID == nullSentinel {
			dvdID = ""
		}
		if contentID == "" || contentID == nullSentinel {
			return nil
		}
		rows = append(rows, videoRow{ContentID: contentID, DVDID: dvdID})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.New("no public.derived_video COPY block found in dump")
	}
	return rows, nil
}

func TestParseVideos_QuotedTable(t *testing.T) {
	dump := `COPY "public"."derived_video" (content_id, dvd_id) FROM stdin;
118ipx00535	IPX-535
\.
`
	rows, err := parseVideos(strings.NewReader(dump))
	if err != nil {
		t.Fatalf("parseVideos: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("got %d rows", len(rows))
	}
}

func TestParseVideos_NoCopyBlock(t *testing.T) {
	_, err := parseVideos(strings.NewReader("nothing here"))
	if err == nil {
		t.Fatal("expected error for missing COPY block")
	}
}

// TestParseDump_DecodeCopyEscapes verifies that PostgreSQL COPY text-format
// escapes are decoded: \n, \t, \r, \\ become the literal characters. NULL is
// detected on the raw field and carried as nullSentinel; a literal "\N"
// produced by decoding "\\N" stays a real string (NOT NULL), proving the
// NULL/text collision is avoided.
func TestParseDump_DecodeCopyEscapes(t *testing.T) {
	dump := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n" +
		"118esc00001\tESC\\t-1\n" + // dvd_id contains an escaped tab
		"118esc00002\tESC\\\\-2\n" + // dvd_id contains an escaped backslash
		"118esc00003\t\\N\n" + // NULL dvd_id (raw \N -> nullSentinel)
		"118esc00004\tESC\\\\N-4\n" + // escaped backslash + N -> literal "\N" (NOT NULL)
		"\\.\n"
	var got []DumpRow
	if err := ParseDump(strings.NewReader(dump), func(r DumpRow) error {
		got = append(got, r)
		return nil
	}); err != nil {
		t.Fatalf("ParseDump: %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("got %d rows, want 4", len(got))
	}
	// Escaped tab decoded to a literal tab.
	if got[0].Values[1] != "ESC\t-1" {
		t.Errorf("row 0 dvd_id: got %q, want %q (escaped tab decoded)", got[0].Values[1], "ESC\t-1")
	}
	// Escaped backslash decoded to a single backslash.
	if got[1].Values[1] != "ESC\\-2" {
		t.Errorf("row 1 dvd_id: got %q, want %q (escaped backslash decoded)", got[1].Values[1], "ESC\\-2")
	}
	// Raw \N -> NULL sentinel.
	if got[2].Values[1] != nullSentinel {
		t.Errorf("row 2 dvd_id: got %q, want nullSentinel (NULL)", got[2].Values[1])
	}
	// Escaped \\N -> literal "\N" string, NOT the NULL sentinel.
	if got[3].Values[1] != "ESC\\N-4" {
		t.Errorf("row 3 dvd_id: got %q, want %q (escaped \\N decodes to literal backslash-N, not NULL)", got[3].Values[1], "ESC\\N-4")
	}
}

// TestDecodeCopyField_AllEscapes verifies every PostgreSQL COPY text escape
// sequence decodes correctly, including the rarely-hit branches (backspace,
// form feed, vertical tab, a trailing lone backslash, and an unknown escape).
func TestDecodeCopyField_AllEscapes(t *testing.T) {
	cases := []struct{ in, want string }{
		{"no escapes", "no escapes"},             // fast path (no backslash)
		{"line\\nbreak", "line\nbreak"},          // \n
		{"tab\\there", "tab\there"},              // \t
		{"cr\\rreturn", "cr\rreturn"},            // \r
		{"bs\\bhere", "bs\bhere"},                // \b
		{"ff\\fhere", "ff\fhere"},                // \f
		{"vt\\vhere", "vt\vhere"},                // \v
		{"back\\\\slash", "back\\slash"},         // \\
		{"unknown\\qescape", "unknown\\qescape"}, // unknown escape kept verbatim
		{"lone\\", "lone\\"},                     // trailing lone backslash
	}
	for _, c := range cases {
		if got := decodeCopyField(c.in); got != c.want {
			t.Errorf("decodeCopyField(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestParseCopyHeader_QuotedForms covers the quoted public/schema and quoted
// table-name branches of parseCopyHeader that the basic fixtures don't hit.
func TestParseCopyHeader_QuotedForms(t *testing.T) {
	cases := []struct {
		line  string
		table string
		cols  int
	}{
		{`COPY "public"."derived_video" (content_id, dvd_id) FROM stdin;`, "derived_video", 2},
		{`COPY "public"."video_actresses" FROM stdin;`, "video_actresses", 0},
		{`COPY public."video_categories" (content_id, name) FROM stdin;`, "video_categories", 2},
	}
	for _, c := range cases {
		h, ok := parseCopyHeader(c.line)
		if !ok {
			t.Errorf("parseCopyHeader(%q): expected ok", c.line)
			continue
		}
		if h.table != c.table {
			t.Errorf("parseCopyHeader(%q) table = %q, want %q", c.line, h.table, c.table)
		}
		if len(h.columns) != c.cols {
			t.Errorf("parseCopyHeader(%q) cols = %d, want %d", c.line, len(h.columns), c.cols)
		}
	}
	if _, ok := parseCopyHeader("COPY schema.foo (a) FROM stdin;"); ok {
		t.Error("non-public schema should not parse")
	}
}

// TestParseDump_QuotedTableWithSchema covers the '".' branch of the quoted
// table name stripping (line 121): a COPY with a schema-qualified quoted
// table name like public."schema"."table" must extract "schema" as the table.
func TestParseDump_QuotedTableWithSchema(t *testing.T) {
	dump := `COPY public."schema"."table" (col) FROM stdin;
val1
\.
`
	var gotTable string
	err := ParseDump(strings.NewReader(dump), func(row DumpRow) error {
		gotTable = row.Table
		return nil
	})
	if err != nil {
		t.Fatalf("ParseDump: %v", err)
	}
	if gotTable != "schema" {
		t.Errorf("table name: got %q, want %q", gotTable, "schema")
	}
}

func TestParseFilenameSourceDate(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"canonical", "r18dotdev_dump_2026-09-20.sql.gz", "2026-09-20"},
		{"no marker", "r18dotdev.sql.gz", ""},
		{"invalid calendar date", "r18dotdev_dump_2026-13-99.sql.gz", ""},
		{"uppercase marker", "r18dotdev_DUMP_2026-01-01.sql.gz", ""},
		{"end of token", "r18dotdev_dump_2026-09-20", "2026-09-20"},
		{"dot terminator any extension", "r18dotdev_dump_2026-09-20.foo", "2026-09-20"},
		{"letter after date", "r18dotdev_dump_2026-09-20abc", ""},
		{"digit after date", "r18dotdev_dump_2026-09-201.sql.gz", ""},
		{"query after dot", "r18dotdev_dump_2026-09-20.sql.gz?x=1", "2026-09-20"},
		{"short date", "r18dotdev_dump_2026-09-2.sql.gz", ""},
		{"marker only", "_dump_", ""},
		{"marker at start", "_dump_2026-09-20.sql.gz", "2026-09-20"},
		{"feb 29 leap", "r18dotdev_dump_2024-02-29.sql.gz", "2024-02-29"},
		{"feb 29 non-leap", "r18dotdev_dump_2025-02-29.sql.gz", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParseFilenameSourceDate(tc.in); got != tc.want {
				t.Errorf("ParseFilenameSourceDate(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
