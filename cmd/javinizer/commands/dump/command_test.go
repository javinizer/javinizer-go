package dump

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func gzipBytes(t *testing.T, s string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	_, err := gw.Write([]byte(s))
	require.NoError(t, err)
	require.NoError(t, gw.Close())
	return buf.Bytes()
}

func runInDir(t *testing.T, dir string, fn func()) {
	t.Helper()
	t.Chdir(dir)
	fn()
}

func withDumpServer(t *testing.T, body string) {
	t.Helper()
	if body == "" {
		body = "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\nh_086mesu00103\tMESU-103\n\\.\n"
	}
	gz := gzipBytes(t, body)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(gz)
	}))
	origURL := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL
	t.Cleanup(func() {
		r18devdump.LatestDumpURL = origURL
		srv.Close()
	})
}

func runCobra(t *testing.T, args []string, wantSubstr string) {
	t.Helper()
	cmd := NewCommand()
	cmd.PersistentFlags().StringP("config", "c", "", "config file")
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(append([]string{args[0], "--config", "config.yaml"}, args[1:]...))
	require.NoError(t, cmd.Execute(), "args=%v out=%s", args, buf.String())
	if wantSubstr != "" {
		assert.Contains(t, buf.String(), wantSubstr)
	}
}

func TestCobraWiringAndUpdate(t *testing.T) {
	withDumpServer(t, "")
	runInDir(t, t.TempDir(), func() {
		runCobra(t, []string{"status"}, "No local dump found")
		runCobra(t, []string{"download"}, "Dump ready")
		runCobra(t, []string{"status"}, "Rows:        2")
		runCobra(t, []string{"search", "IPX-535"}, "118ipx00535")
		runCobra(t, []string{"search", "118ipx00535"}, "IPX-535")

		var buf bytes.Buffer
		require.NoError(t, runDownload(context.Background(), &buf, "config.yaml", true))
		assert.True(t, strings.Contains(buf.String(), "unchanged") || strings.Contains(buf.String(), "Unchanged"), buf.String())
		assert.NotContains(t, buf.String(), "Importing dump")
	})
}

func TestNewUpdateCmd_RunE(t *testing.T) {
	withDumpServer(t, "")
	runInDir(t, t.TempDir(), func() {
		cmd, _, err := NewCommand().Find([]string{"update"})
		require.NoError(t, err)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetContext(context.Background())
		cmd.Flags().String("config", "config.yaml", "")
		require.NoError(t, cmd.RunE(cmd, nil))
	})
}

func TestBasicHelpersAndErrors(t *testing.T) {
	cfg := &config.Config{}
	assert.Equal(t, commandutil.DefaultR18DevDumpPath, resolveDumpPath(cfg))
	cfg.Metadata.R18DevDump.Path = "/custom/path.db"
	assert.Equal(t, "/custom/path.db", resolveDumpPath(cfg))

	_, err := fileSize(filepath.Join(t.TempDir(), "nope.db"))
	assert.Error(t, err)

	runInDir(t, t.TempDir(), func() {
		assert.Error(t, runSearch(&bytes.Buffer{}, "config.yaml", "IPX-535"))
	})

	bad := filepath.Join(t.TempDir(), "bad.yaml")
	require.NoError(t, os.WriteFile(bad, []byte(": not valid: yaml: [unclosed"), 0o600))
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"download", runDownload(context.Background(), &bytes.Buffer{}, bad, false)},
		{"status", runStatus(&bytes.Buffer{}, bad)},
		{"search", runSearch(&bytes.Buffer{}, bad, "IPX-535")},
	} {
		t.Run("config_load_"+tc.name, func(t *testing.T) { require.ErrorContains(t, tc.err, "failed to load config") })
	}
}

func TestCorruptedDumpAndSourceDate(t *testing.T) {
	withDumpServer(t, "")
	dbPath := filepath.Join("data", "r18dev", "r18dev_dump.db")
	for _, tc := range []struct {
		name, ddl, want string
		run             func(*bytes.Buffer) error
	}{
		{"status_stats_error", "DROP TABLE videos", "failed to read dump stats", func(b *bytes.Buffer) error { return runStatus(b, "config.yaml") }},
		{"search_content_id_error", "DROP TABLE videos; CREATE TABLE videos (content_id TEXT, dvd_id_norm TEXT)", "lookup failed", func(b *bytes.Buffer) error { return runSearch(b, "config.yaml", "NOPE-999") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runInDir(t, t.TempDir(), func() {
				var buf bytes.Buffer
				require.NoError(t, runDownload(context.Background(), &buf, "config.yaml", false))
				c, err := sql.Open("sqlite3", dbPath)
				require.NoError(t, err)
				_, execErr := c.Exec(tc.ddl)
				_ = c.Close()
				require.NoError(t, execErr)
				buf.Reset()
				require.ErrorContains(t, tc.run(&buf), tc.want)
			})
		})
	}

	t.Run("status_source_date", func(t *testing.T) {
		runInDir(t, t.TempDir(), func() {
			dump := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n"
			_, err := r18devdump.Import(context.Background(), strings.NewReader(dump), dbPath, r18devdump.ImportOptions{SourceDate: "2026-04-28"})
			require.NoError(t, err)
			var buf bytes.Buffer
			require.NoError(t, runStatus(&buf, "config.yaml"))
			assert.Contains(t, buf.String(), "Source date: 2026-04-28")
		})
	})

	t.Run("download_import_error", func(t *testing.T) {
		runInDir(t, t.TempDir(), func() {
			require.NoError(t, os.WriteFile("data", []byte("x"), 0o600))
			require.ErrorContains(t, runDownload(context.Background(), &bytes.Buffer{}, "config.yaml", false), "create dump dir")
		})
	})
}

func TestRunDownload_ProgressOutput(t *testing.T) {
	var rows strings.Builder
	rows.WriteString("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n")
	for i := 0; i < 5000; i++ {
		fmt.Fprintf(&rows, "118ipx%05d\tIPX-%d\n", i, i)
	}
	rows.WriteString("\\.\n")
	rows.WriteString("COPY public.derived_actress (id, name_romaji) FROM stdin;\njanedoe\tJane Doe\n\\.\n")
	rows.WriteString("COPY public.derived_maker (id, name_en) FROM stdin;\nm1\tMaker\n\\.\n")
	rows.WriteString("COPY public.derived_label (id, name_en) FROM stdin;\nl1\tLabel\n\\.\n")
	rows.WriteString("COPY public.derived_series (id, name_en) FROM stdin;\ns1\tSeries\n\\.\n")
	rows.WriteString("COPY public.derived_director (id, name_romaji) FROM stdin;\nd1\tDir\n\\.\n")
	rows.WriteString("COPY public.derived_category (id, name_en) FROM stdin;\nc1\tCat\n\\.\n")
	rows.WriteString("COPY public.derived_video_actress (content_id, actress_id) FROM stdin;\n118ipx00000\tjanedoe\n\\.\n")
	rows.WriteString("COPY public.derived_video_category (content_id, category_id) FROM stdin;\n118ipx00000\tc1\n\\.\n")
	rows.WriteString("COPY public.derived_video_director (content_id, director_id) FROM stdin;\n118ipx00000\td1\n\\.\n")
	rows.WriteString("COPY public.source_dmm_trailer (content_id, url) FROM stdin;\n118ipx00000\thttps://example/trailer.mp4\n\\.\n")
	withDumpServer(t, rows.String())
	runInDir(t, t.TempDir(), func() {
		var buf bytes.Buffer
		require.NoError(t, runDownload(context.Background(), &buf, "config.yaml", false))
		out := buf.String()
		idxImporting := strings.Index(out, "Importing dump")
		require.GreaterOrEqual(t, idxImporting, 0)
		require.Greater(t, strings.Index(out, "Imported"), idxImporting)
	})
}

func TestProgressBar(t *testing.T) {
	for _, tc := range []struct {
		name        string
		n, total    int64
		wantPct     string
		wantFill    int
		wantEmpty   int
		checkFinish bool
	}{
		{"zero_progress", 0, 100 * 1024 * 1024, "0.0%", 0, barWidth, false},
		{"clamped_high", 200, 100, "100.0%", barWidth, 0, false},
		{"clamped_negative", -1, 100, "0.0%", 0, barWidth, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			p := newProgressBar(&buf, 0)
			p.update(tc.n, tc.total)
			out := buf.String()
			assert.Contains(t, out, tc.wantPct)
			assert.Equal(t, tc.wantFill, strings.Count(out, "█"))
			assert.Equal(t, tc.wantEmpty, strings.Count(out, "░"))
			if tc.checkFinish {
				p.finish()
			}
		})
	}

	for _, tty := range []bool{false, true} {
		t.Run(fmt.Sprintf("finish_tty=%v", tty), func(t *testing.T) {
			var buf bytes.Buffer
			p := newProgressBar(&buf, 100)
			p.tty = tty
			p.update(50, 100)
			drawLen := buf.Len()
			p.finish()
			out := buf.String()[drawLen:]
			assert.True(t, strings.HasSuffix(out, "\n"))
			assert.Equal(t, 1, strings.Count(out, "\n"))
			lenAfter := buf.Len()
			p.finish()
			assert.Equal(t, lenAfter, buf.Len())
			p.update(100, 100)
			assert.Equal(t, lenAfter, buf.Len())
			assert.Equal(t, int64(50), p.n)
		})
	}

	t.Run("tty_padding", func(t *testing.T) {
		var buf bytes.Buffer
		p := newProgressBar(&buf, 0)
		p.tty = true
		p.update(500*1024, 0)
		longWidth := utf8.RuneCountInString(strings.TrimPrefix(buf.String(), "\r"))
		p.lastDraw = p.lastDraw.Add(-200 * time.Millisecond)
		buf.Reset()
		p.update(10, 0)
		short := strings.TrimPrefix(buf.String(), "\r")
		shortWidth := utf8.RuneCountInString(short)
		assert.Equal(t, longWidth, shortWidth)
		assert.True(t, strings.HasSuffix(short, strings.Repeat(" ", longWidth-utf8.RuneCountInString(strings.TrimRight(short, " ")))))
	})

	t.Run("os_file_writer", func(t *testing.T) {
		f, err := os.CreateTemp(t.TempDir(), "pbar")
		require.NoError(t, err)
		defer func() { _ = f.Close() }()
		p := newProgressBar(f, 0)
		p.update(50, 100)
		p.finish()
		info, err := f.Stat()
		require.NoError(t, err)
		assert.Greater(t, info.Size(), int64(0))
	})
}

func TestRunSearchMarkerIdentityBoundary(t *testing.T) {
	for _, tc := range []struct{ query, cid, dvd, want string }{
		{"T-28123H", "9t28123h", "T28-123-HD", "No match"},
		{"T-28123-HD", "55t28123h", "T28-123-HD", "No match"},
		{"T28-123H", "t28123h", "T-28123-HD", "No match"},
		{"T28-123-HD", "9t2800123h", "T-28123-HD", "No match"},
		{"T28\u00a0123\u00a0HD", "9t28123h", "T28-123-HD", "content_id: 9t28123h"},
		{"T\t28123\tHD", "55t28123h", "T-28123-HD", "content_id: 55t28123h"},
		{"T-28123-Z-HD", "55t28123zh", `\N`, "has no dvd_id"},
		{"55t28123zh", "55t28123zh", `\N`, "has no dvd_id"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			runInDir(t, t.TempDir(), func() {
				dbPath := filepath.Join("data", "r18dev", "r18dev_dump.db")
				input := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n" + tc.cid + "\t" + tc.dvd + "\n\\.\n"
				_, err := r18devdump.Import(context.Background(), strings.NewReader(input), dbPath, r18devdump.ImportOptions{})
				require.NoError(t, err)
				var out bytes.Buffer
				require.NoError(t, runSearch(&out, "config.yaml", tc.query))
				require.Contains(t, out.String(), tc.want)
				if tc.dvd == `\N` {
					require.NotContains(t, out.String(), " -> ")
					require.Contains(t, out.String(), tc.cid)
				}
			})
		})
	}
}
