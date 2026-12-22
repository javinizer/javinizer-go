package r18devdump

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseDump_QuotedTablesAndEscapes(t *testing.T) {
	var rows []DumpRow
	collect := func(r DumpRow) error { rows = append(rows, r); return nil }
	require.NoError(t, ParseDump(strings.NewReader("nothing here"), collect))
	assert.Empty(t, rows)

	quoted := "COPY \"public\".\"derived_video\" (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\nCOPY public.\"schema\".\"table\" (col) FROM stdin;\nval1\n\\.\n"
	require.NoError(t, ParseDump(strings.NewReader(quoted), collect))
	require.Len(t, rows, 2)
	assert.Equal(t, []string{derivedVideoTable, "schema"}, []string{rows[0].Table, rows[1].Table})

	rows = nil
	esc := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118esc00001\tESC\\t-1\n118esc00002\tESC\\\\-2\n118esc00003\t\\N\n118esc00004\tESC\\\\N-4\n\\.\n"
	require.NoError(t, ParseDump(strings.NewReader(esc), collect))
	require.Len(t, rows, 4)
	assert.Equal(t, []string{"ESC\t-1", "ESC\\-2", nullSentinel, "ESC\\N-4"}, []string{rows[0].Values[1], rows[1].Values[1], rows[2].Values[1], rows[3].Values[1]})
}

func TestDecodeCopyField_AllEscapes(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"no escapes", "no escapes"}, {"line\\nbreak", "line\nbreak"}, {"tab\\there", "tab\there"},
		{"cr\\rreturn", "cr\rreturn"}, {"bs\\bhere", "bs\bhere"}, {"ff\\fhere", "ff\fhere"},
		{"vt\\vhere", "vt\vhere"}, {"back\\\\slash", "back\\slash"}, {"unknown\\qescape", "unknown\\qescape"}, {"lone\\", "lone\\"},
	} {
		assert.Equal(t, c.want, decodeCopyField(c.in), c.in)
	}
}

func TestParseCopyHeader_QuotedForms(t *testing.T) {
	for _, c := range []struct {
		line, table string
		cols        int
	}{
		{`COPY "public"."derived_video" (content_id, dvd_id) FROM stdin;`, "derived_video", 2},
		{`COPY "public"."video_actresses" FROM stdin;`, "video_actresses", 0},
		{`COPY public."video_categories" (content_id, name) FROM stdin;`, "video_categories", 2},
	} {
		h, ok := parseCopyHeader(c.line)
		require.True(t, ok, c.line)
		assert.Equal(t, c.table, h.table)
		assert.Len(t, h.columns, c.cols)
	}
	_, ok := parseCopyHeader("COPY schema.foo (a) FROM stdin;")
	assert.False(t, ok)
}

func TestParseFilenameSourceDate(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"r18dotdev_dump_2026-09-20.sql.gz", "2026-09-20"}, {"r18dotdev.sql.gz", ""},
		{"r18dotdev_dump_2026-13-99.sql.gz", ""}, {"r18dotdev_DUMP_2026-01-01.sql.gz", ""},
		{"r18dotdev_dump_2026-09-20", "2026-09-20"}, {"r18dotdev_dump_2026-09-20.foo", "2026-09-20"},
		{"r18dotdev_dump_2026-09-20abc", ""}, {"r18dotdev_dump_2026-09-201.sql.gz", ""},
		{"r18dotdev_dump_2026-09-20.sql.gz?x=1", "2026-09-20"}, {"r18dotdev_dump_2026-09-2.sql.gz", ""},
		{"_dump_", ""}, {"_dump_2026-09-20.sql.gz", "2026-09-20"},
		{"r18dotdev_dump_2024-02-29.sql.gz", "2024-02-29"}, {"r18dotdev_dump_2025-02-29.sql.gz", ""},
	} {
		assert.Equal(t, tc.want, ParseFilenameSourceDate(tc.in), tc.in)
	}
}
