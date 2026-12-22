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
	"sync"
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
	if _, err := gw.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// runInDir runs fn with the working directory set to dir, restoring the
// original directory afterwards.
func runInDir(t *testing.T, dir string, fn func()) {
	t.Helper()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(orig)
	fn()
}

// runCobra executes the dump command tree with the given args, capturing
// stdout/stderr, and asserts the output contains wantSubstr. It registers a
// local --config persistent flag (normally provided by the root command) so
// the tree is drivable in isolation. This covers the cobra constructors and
// RunE closures that the direct run* tests bypass.
func runCobra(t *testing.T, args []string, wantSubstr string) {
	t.Helper()
	cmd := NewCommand()
	cmd.PersistentFlags().StringP("config", "c", "", "config file")
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	// Inject --config (relative to the temp CWD) after the subcommand name so
	// LoadOrCreate receives a real path instead of "".
	fullArgs := append([]string{args[0], "--config", "config.yaml"}, args[1:]...)
	cmd.SetArgs(fullArgs)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute %v: %v\noutput: %s", args, err, buf.String())
	}
	if wantSubstr != "" && !strings.Contains(buf.String(), wantSubstr) {
		t.Errorf("Execute %v: output %q missing %q", args, buf.String(), wantSubstr)
	}
}

func newDumpHTTPServer(t *testing.T) *httptest.Server {
	dumpBody := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\nh_086mesu00103\tMESU-103\n\\.\n"
	gz := gzipBytes(t, dumpBody)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(gz)
	}))
}

// TestCobraWiring drives the full command tree through cobra, covering the
// NewCommand/new*Cmd constructors and RunE closures that the direct run*
// tests bypass, and validating flag parsing and arg handling end-to-end.
func TestCobraWiring(t *testing.T) {
	srv := newDumpHTTPServer(t)
	defer srv.Close()
	origURL := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL
	defer func() { r18devdump.LatestDumpURL = origURL }()

	tmp := t.TempDir()
	runInDir(t, tmp, func() {
		runCobra(t, []string{"status"}, "No local dump found")
		runCobra(t, []string{"download"}, "Dump ready")
		runCobra(t, []string{"status"}, "Rows:        2")
		runCobra(t, []string{"search", "IPX-535"}, "118ipx00535")
		runCobra(t, []string{"search", "118ipx00535"}, "IPX-535")
	})
}

func TestSearch_NoDump(t *testing.T) {
	tmp := t.TempDir()
	runInDir(t, tmp, func() {
		var buf bytes.Buffer
		err := runSearch(&buf, "config.yaml", "IPX-535")
		if err == nil {
			t.Fatal("expected error when no dump present")
		}
	})
}

func TestUpdate_UnchangedSkips(t *testing.T) {
	srv := newDumpHTTPServer(t)
	defer srv.Close()
	origURL := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL
	defer func() { r18devdump.LatestDumpURL = origURL }()

	tmp := t.TempDir()
	runInDir(t, tmp, func() {
		var buf bytes.Buffer
		if err := runDownload(context.Background(), &buf, "config.yaml", false); err != nil {
			t.Fatalf("first download: %v", err)
		}
		// Second download as "update" should detect the same source URL and skip.
		buf.Reset()
		if err := runDownload(context.Background(), &buf, "config.yaml", true); err != nil {
			t.Fatalf("update: %v", err)
		}
		if !strings.Contains(buf.String(), "unchanged") && !strings.Contains(buf.String(), "Unchanged") {
			t.Errorf("update did not skip unchanged dump: %s", buf.String())
		}
		if strings.Contains(buf.String(), "Importing dump") {
			t.Errorf("unchanged update should not print 'Importing dump': %s", buf.String())
		}
	})
}

// TestResolveDumpPath_DefaultAndExplicit covers both branches of resolveDumpPath.
func TestResolveDumpPath_DefaultAndExplicit(t *testing.T) {
	cfg := &config.Config{}
	if got := resolveDumpPath(cfg); got != commandutil.DefaultR18DevDumpPath {
		t.Errorf("empty path: got %q, want default %q", got, commandutil.DefaultR18DevDumpPath)
	}
	cfg.Metadata.R18DevDump.Path = "/custom/path.db"
	if got := resolveDumpPath(cfg); got != "/custom/path.db" {
		t.Errorf("explicit path: got %q, want /custom/path.db", got)
	}
}

// TestFileSize_Errors covers the filepath.Abs and os.Stat error branches.
func TestFileSize_Errors(t *testing.T) {
	// os.Stat on a non-existent file.
	if _, err := fileSize(filepath.Join(t.TempDir(), "nope.db")); err == nil {
		t.Error("expected error for non-existent file")
	}
}

// TestNewUpdateCmd_RunE covers the update command's RunE closure (which calls
// runDownload with updateOnly=true via cobra context).
func TestNewUpdateCmd_RunE(t *testing.T) {
	srv := newDumpHTTPServer(t)
	defer srv.Close()
	origURL := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL
	defer func() { r18devdump.LatestDumpURL = origURL }()

	tmp := t.TempDir()
	runInDir(t, tmp, func() {
		cmd := newUpdateCmd()
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetContext(context.Background())
		cmd.Flags().String("config", "config.yaml", "")
		// First call seeds the dump (update path with no existing dump).
		if err := cmd.RunE(cmd, nil); err != nil {
			t.Fatalf("update RunE: %v", err)
		}
	})
}

// invalidConfigFile writes a YAML file with invalid content and returns its
// path. config.LoadOrCreate treats a missing file as "create defaults" (no
// error), so to exercise the parse-error branch we need a file that exists
// but contains malformed YAML.
func invalidConfigFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(path, []byte(": not valid: yaml: [unclosed"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestRunDownload_ConfigLoadError covers the config-load error branch.
func TestRunDownload_ConfigLoadError(t *testing.T) {
	err := runDownload(context.Background(), &bytes.Buffer{}, invalidConfigFile(t), false)
	if err == nil || !strings.Contains(err.Error(), "failed to load config") {
		t.Fatalf("expected config-load error, got: %v", err)
	}
}

// TestRunStatus_ConfigLoadError covers the runStatus config-load error branch.
func TestRunStatus_ConfigLoadError(t *testing.T) {
	err := runStatus(&bytes.Buffer{}, invalidConfigFile(t))
	if err == nil || !strings.Contains(err.Error(), "failed to load config") {
		t.Fatalf("expected config-load error, got: %v", err)
	}
}

// TestRunSearch_ConfigLoadError covers the runSearch config-load error branch.
func TestRunSearch_ConfigLoadError(t *testing.T) {
	err := runSearch(&bytes.Buffer{}, invalidConfigFile(t), "IPX-535")
	if err == nil || !strings.Contains(err.Error(), "failed to load config") {
		t.Fatalf("expected config-load error, got: %v", err)
	}
}

// TestRunStatus_StatsError covers the runStatus stats-error branch: the dump
// DB exists but its videos/dump_meta tables are missing, so Stats fails.
func TestRunStatus_StatsError(t *testing.T) {
	srv := newDumpHTTPServer(t)
	defer srv.Close()
	origURL := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL
	defer func() { r18devdump.LatestDumpURL = origURL }()

	tmp := t.TempDir()
	runInDir(t, tmp, func() {
		var buf bytes.Buffer
		if err := runDownload(context.Background(), &buf, "config.yaml", false); err != nil {
			t.Fatalf("runDownload: %v", err)
		}
		// Corrupt: drop the videos table so Stats fails.
		dbPath := filepath.Join("data", "r18dev", "r18dev_dump.db")
		c, err := sql.Open("sqlite3", dbPath)
		if err != nil {
			t.Fatalf("open corruptor: %v", err)
		}
		if _, err := c.Exec("DROP TABLE videos"); err != nil {
			c.Close()
			t.Fatalf("drop videos: %v", err)
		}
		c.Close()
		buf.Reset()
		err = runStatus(&buf, "config.yaml")
		if err == nil || !strings.Contains(err.Error(), "failed to read dump stats") {
			t.Fatalf("expected stats error, got: %v", err)
		}
	})
}

// TestRunSearch_ContentIDLookupError covers the content_id lookup error branch
// (CR2): LookupByDVDID misses (ErrDumpMiss) but LookupByContentID returns a
// real error. We recreate the videos table without the dvd_id column so the
// content_id query fails.
func TestRunSearch_ContentIDLookupError(t *testing.T) {
	srv := newDumpHTTPServer(t)
	defer srv.Close()
	origURL := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL
	defer func() { r18devdump.LatestDumpURL = origURL }()

	tmp := t.TempDir()
	runInDir(t, tmp, func() {
		var buf bytes.Buffer
		if err := runDownload(context.Background(), &buf, "config.yaml", false); err != nil {
			t.Fatalf("runDownload: %v", err)
		}
		// Recreate videos with only content_id + dvd_id_norm (no dvd_id
		// column): every lookup query fails with a real schema error (not
		// ErrDumpMiss), which runSearch must propagate instead of masking.
		dbPath := filepath.Join("data", "r18dev", "r18dev_dump.db")
		c, err := sql.Open("sqlite3", dbPath)
		if err != nil {
			t.Fatalf("open corruptor: %v", err)
		}
		if _, err := c.Exec("DROP TABLE videos; CREATE TABLE videos (content_id TEXT, dvd_id_norm TEXT)"); err != nil {
			c.Close()
			t.Fatalf("recreate videos: %v", err)
		}
		c.Close()
		buf.Reset()
		err = runSearch(&buf, "config.yaml", "NOPE-999")
		if err == nil || !strings.Contains(err.Error(), "lookup failed") {
			t.Fatalf("expected propagated lookup error, got: %v", err)
		}
	})
}

// TestRunStatus_SourceDateOutput covers the SourceDate output branch: when
// the dump has a source_date, status output includes it.
func TestRunStatus_SourceDateOutput(t *testing.T) {
	tmp := t.TempDir()
	runInDir(t, tmp, func() {
		// Seed a dump directly with a source date (no HTTP needed).
		dbPath := filepath.Join("data", "r18dev", "r18dev_dump.db")
		dump := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n"
		_, err := r18devdump.Import(context.Background(), strings.NewReader(dump), dbPath, r18devdump.ImportOptions{
			SourceDate: "2026-04-28",
		})
		if err != nil {
			t.Fatalf("Import: %v", err)
		}
		var buf bytes.Buffer
		if err := runStatus(&buf, "config.yaml"); err != nil {
			t.Fatalf("runStatus: %v", err)
		}
		if !strings.Contains(buf.String(), "Source date: 2026-04-28") {
			t.Errorf("status output missing source date: %s", buf.String())
		}
	})
}

// TestRunDownload_ImportError covers the import-error branch (line 145): the
// download succeeds but Import fails because the dump path's parent is a file
// (not a directory), so MkdirAll fails.
func TestRunDownload_ImportError(t *testing.T) {
	srv := newDumpHTTPServer(t)
	defer srv.Close()
	origURL := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL
	defer func() { r18devdump.LatestDumpURL = origURL }()

	tmp := t.TempDir()
	runInDir(t, tmp, func() {
		// Create "data" as a regular file so Import's MkdirAll("data/r18dev")
		// fails with "not a directory".
		require.NoError(t, os.WriteFile("data", []byte("x"), 0o600))
		err := runDownload(context.Background(), &bytes.Buffer{}, "config.yaml", false)
		require.Error(t, err, "import should fail when dump dir cannot be created")
		assert.Contains(t, err.Error(), "create dump dir")
	})
}

// TestRunDownload_ProgressOutput verifies that the progress callback fires
// during import (bar is set) and that "Importing dump" appears before
// "Imported". Uses a large dump body so data is read in multiple chunks
// during Import, triggering the progress callback after bar is created.
func TestRunDownload_ProgressOutput(t *testing.T) {
	var rows strings.Builder
	rows.WriteString("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n")
	for i := 0; i < 5000; i++ {
		fmt.Fprintf(&rows, "118ipx%05d\tIPX-%d\n", i, i)
	}
	rows.WriteString("\\.\n")
	// Production-scale video sets must carry a trailer block (Import's
	// truncation invariant); production dumps always end with it populated.
	rows.WriteString("COPY public.derived_actress (id, name_romaji) FROM stdin;\njanedoe	Jane Doe\n\\.\n")
	rows.WriteString("COPY public.derived_maker (id, name_en) FROM stdin;\nm1	Maker\n\\.\n")
	rows.WriteString("COPY public.derived_label (id, name_en) FROM stdin;\nl1	Label\n\\.\n")
	rows.WriteString("COPY public.derived_series (id, name_en) FROM stdin;\ns1	Series\n\\.\n")
	rows.WriteString("COPY public.derived_director (id, name_romaji) FROM stdin;\nd1	Dir\n\\.\n")
	rows.WriteString("COPY public.derived_category (id, name_en) FROM stdin;\nc1	Cat\n\\.\n")
	rows.WriteString("COPY public.derived_video_actress (content_id, actress_id) FROM stdin;\n118ipx00000	janedoe\n\\.\n")
	rows.WriteString("COPY public.derived_video_category (content_id, category_id) FROM stdin;\n118ipx00000	c1\n\\.\n")
	rows.WriteString("COPY public.derived_video_director (content_id, director_id) FROM stdin;\n118ipx00000	d1\n\\.\n")
	rows.WriteString("COPY public.source_dmm_trailer (content_id, url) FROM stdin;\n118ipx00000\thttps://example/trailer.mp4\n\\.\n")
	gz := gzipBytes(t, rows.String())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(gz)
	}))
	defer srv.Close()
	origURL := r18devdump.LatestDumpURL
	r18devdump.LatestDumpURL = srv.URL
	defer func() { r18devdump.LatestDumpURL = origURL }()

	tmp := t.TempDir()
	runInDir(t, tmp, func() {
		var buf bytes.Buffer
		err := runDownload(context.Background(), &buf, "config.yaml", false)
		require.NoError(t, err)
		out := buf.String()
		// "Importing dump" must appear before "Imported" result.
		idxImporting := strings.Index(out, "Importing dump")
		require.GreaterOrEqual(t, idxImporting, 0, "output should contain 'Importing dump'")
		idxImported := strings.Index(out, "Imported")
		require.Greater(t, idxImported, idxImporting, "'Imported' should come after 'Importing dump'")
	})
}

// binaryOnce ensures the javinizer binary is built only once per test process.
// `go build` takes ~2s; caching the artifact across subtests keeps the suite fast.
var (
	binaryOnce sync.Once
	binaryPath string
	binaryErr  error
)

func TestProgressBar_KnownTotal_ZeroProgress(t *testing.T) {
	var buf bytes.Buffer
	p := newProgressBar(&buf, 0)
	p.update(0, 100*1024*1024)
	out := buf.String()
	if !strings.Contains(out, "0.0%") {
		t.Errorf("expected 0.0%% in output, got: %q", out)
	}
	filled := strings.Count(out, "█")
	empty := strings.Count(out, "░")
	if filled != 0 {
		t.Errorf("expected 0 filled cells at 0%%, got %d", filled)
	}
	if empty != barWidth {
		t.Errorf("expected %d empty cells at 0%%, got %d", barWidth, empty)
	}
}

func TestProgressBar_PercentageClamping(t *testing.T) {
	var buf bytes.Buffer
	p := newProgressBar(&buf, 0)
	p.update(200, 100)
	out := buf.String()
	if !strings.Contains(out, "100.0%") {
		t.Errorf("expected clamped 100.0%% in output, got: %q", out)
	}
	filled := strings.Count(out, "█")
	if filled != barWidth {
		t.Errorf("expected all %d cells filled when n>total, got %d", barWidth, filled)
	}
}

func TestProgressBar_NegativeN_ClampedToZero(t *testing.T) {
	var buf bytes.Buffer
	p := newProgressBar(&buf, 0)
	p.update(-1, 100)
	out := buf.String()
	if !strings.Contains(out, "0.0%") {
		t.Errorf("expected clamped 0.0%% for negative n, got: %q", out)
	}
	filled := strings.Count(out, "█")
	empty := strings.Count(out, "░")
	if filled != 0 {
		t.Errorf("expected 0 filled cells for negative n, got %d", filled)
	}
	if empty != barWidth {
		t.Errorf("expected %d empty cells for negative n, got %d", barWidth, empty)
	}
	p.finish()
}

func TestProgressBar_FinishAppendsExactlyOneNewline(t *testing.T) {
	for _, tty := range []bool{false, true} {
		t.Run(fmt.Sprintf("tty=%v", tty), func(t *testing.T) {
			var buf bytes.Buffer
			p := newProgressBar(&buf, 100)
			p.tty = tty
			p.update(50, 100)
			drawLen := buf.Len()
			p.finish()
			out := buf.String()[drawLen:]
			if !strings.HasSuffix(out, "\n") {
				t.Errorf("expected finish to append a trailing newline, got: %q", out)
			}
			if strings.Count(out, "\n") != 1 {
				t.Errorf("expected exactly one newline from finish, got %d in: %q", strings.Count(out, "\n"), out)
			}
			// In TTY mode, finish() adds the only newline (draw doesn't).
			// In non-TTY mode, the final draw already added one; finish() must NOT add another.
		})
	}
}

func TestProgressBar_FinishIdempotent(t *testing.T) {
	var buf bytes.Buffer
	p := newProgressBar(&buf, 100)
	p.update(50, 100)
	p.finish()
	lenAfterFinish := buf.Len()
	if lenAfterFinish == 0 {
		t.Fatal("expected finish() to produce output after a draw")
	}
	p.finish()
	if buf.Len() != lenAfterFinish {
		t.Errorf("second finish() should not produce extra output: len before=%d, after=%d", lenAfterFinish, buf.Len())
	}
}

func TestProgressBar_UpdateAfterFinishIsNoOp(t *testing.T) {
	var buf bytes.Buffer
	p := newProgressBar(&buf, 100)
	p.update(50, 100)
	p.finish()
	lenAfterFinish := buf.Len()
	p.update(100, 100)
	if buf.Len() != lenAfterFinish {
		t.Errorf("update after finish should not write: len before=%d, after=%d", lenAfterFinish, buf.Len())
	}
	if p.n != 50 {
		t.Errorf("update after finish should not mutate state: n=%d, want 50", p.n)
	}
}

func TestProgressBar_TTYMode_PadsShorterLine(t *testing.T) {
	var buf bytes.Buffer
	p := newProgressBar(&buf, 0)
	p.tty = true
	// Long line first (renders "500.0 KB").
	p.update(500*1024, 0)
	longVisible := strings.TrimPrefix(buf.String(), "\r")
	longWidth := utf8.RuneCountInString(longVisible)
	// Shorter line (renders "10 B") — should be padded with trailing spaces
	// so its visible width matches the first line.
	p.lastDraw = p.lastDraw.Add(-200 * time.Millisecond)
	buf.Reset()
	p.update(10, 0)
	shortVisible := strings.TrimPrefix(buf.String(), "\r")
	shortWidth := utf8.RuneCountInString(shortVisible)
	if shortWidth != longWidth {
		t.Errorf("expected padded short line width %d to equal long line width %d; short=%q long=%q",
			shortWidth, longWidth, shortVisible, longVisible)
	}
	// Verify the padding is trailing spaces (not internal).
	if !strings.HasSuffix(shortVisible, strings.Repeat(" ", longWidth-utf8.RuneCountInString(strings.TrimRight(shortVisible, " ")))) {
		t.Errorf("expected trailing space padding, got: %q", shortVisible)
	}
}

// Ensure isatty detection is exercised for an *os.File (even if not a real
// terminal in CI, this covers the type-assertion branch).
func TestProgressBar_OsFileWriter(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "pbar")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	defer func() { _ = f.Close() }()
	p := newProgressBar(f, 0)
	p.update(50, 100)
	p.finish()
	info, err := f.Stat()
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Size() == 0 {
		t.Error("expected output written to the *os.File writer")
	}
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
				var output bytes.Buffer
				require.NoError(t, runSearch(&output, "config.yaml", tc.query))
				require.Contains(t, output.String(), tc.want)
				if tc.dvd == `\N` {
					require.NotContains(t, output.String(), " -> ")
					require.Contains(t, output.String(), tc.cid)
				}
			})
		})
	}
}
