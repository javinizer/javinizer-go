//go:build e2e

package cli_e2e

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var binaryPath string

func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "javinizer-e2e-bin-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e: mkdir temp: %v\n", err)
		os.Exit(1)
	}
	defer os.RemoveAll(tmp)
	if binaryPath = os.Getenv("JAVINIZER_E2E_BIN"); binaryPath == "" {
		binaryPath = filepath.Join(tmp, "javinizer")
		cmd := exec.Command("go", "build", "-o", binaryPath, "./cmd/javinizer")
		cmd.Dir = repoRoot()
		if out, err := cmd.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "e2e: go build failed: %v\n%s\n", err, out)
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}

func repoRoot() string {
	src, err := filepath.Abs(".")
	if err != nil {
		panic(err)
	}
	return filepath.Join(src, "..", "..", "..")
}

type cfgOpts struct {
	regex, extraFan, allowRev   bool
	fileFmt, nfoTmpl, extraRoot string
}

func writeConfig(t *testing.T, dir string, opts ...func(*cfgOpts)) string {
	t.Helper()
	o := cfgOpts{regex: true, extraFan: true, fileFmt: "<ID><IF:MULTIPART>-<PART></IF>", nfoTmpl: "<ID>.nfo"}
	for _, fn := range opts {
		fn(&o)
	}
	rx := "regex_enabled: false"
	if o.regex {
		rx = `regex_enabled: true, regex_pattern: '([A-Z]{2,10}-\d{2,5}[A-Z]?)(?:-pt(\d{1,2}))?'`
	}
	cfg := fmt.Sprintf("config_version: 3\nfile_matching: {extensions: [.mp4, .mkv], %s}\n"+
		"output: {folder_format: \"<ID>\", subfolder_format: [], file_format: %q, rename_file: true, allow_revert: %t, download_cover: false, download_poster: false, download_extrafanart: %t, download_trailer: false, download_actress: false, download_timeout: 5}\n"+
		"metadata: {nfo: {feature: {enabled: true}, format: {filename_template: %s}}}\n"+
		"database: {type: sqlite, dsn: %q, log_level: silent}\nlogging: {level: error}\n%s",
		rx, o.fileFmt, o.allowRev, o.extraFan, o.nfoTmpl, filepath.Join(dir, "javinizer.db"), o.extraRoot)
	p := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(p, []byte(cfg), 0o600))
	return p
}

func partSuffixOpts(o *cfgOpts) {
	o.regex, o.extraFan, o.allowRev, o.fileFmt, o.nfoTmpl = false, false, true, "<ID><PARTSUFFIX>", "<ID><PARTSUFFIX>.nfo"
}

func writeFiles(t *testing.T, base string, names ...string) {
	t.Helper()
	for _, name := range names {
		p := filepath.Join(base, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, nil, 0o600))
	}
}

func setupCase(t *testing.T, files []string, opts ...func(*cfgOpts)) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	writeFiles(t, src, files...)
	return dir, src, writeConfig(t, dir, opts...)
}

func run(t *testing.T, configPath string, args ...string) (string, int) {
	t.Helper()
	return runWithEnv(t, append(os.Environ(), "JAVINIZER_E2E_SCRAPERS=true", "JAVINIZER_CONFIG="+configPath), args...)
}

func runWithEnv(t *testing.T, env []string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(binaryPath, args...)
	cmd.Env = env
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		return buf.String(), ee.ExitCode()
	}
	if err != nil {
		return buf.String(), 127
	}
	return buf.String(), 0
}

func assertNFOContains(t *testing.T, path, want string) {
	t.Helper()
	nfo, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(nfo), want)
}

func assertPartsExist(t *testing.T, dir, id string) {
	t.Helper()
	for _, p := range []string{"cd1", "cd2", "cd3"} {
		assert.FileExists(t, filepath.Join(dir, id+"-"+p+".mp4"))
	}
}

func TestCLI_VersionAndHelp(t *testing.T) {
	out, code := run(t, "", "--version")
	assert.Equal(t, 0, code, out)
	assert.Contains(t, out, "javinizer")
	out, code = run(t, "", "--help")
	assert.Equal(t, 0, code, out)
	for _, want := range []string{"sort", "scrape", "version", "upgrade"} {
		assert.Contains(t, out, want, out)
	}
}

func TestCLI_Sort_BasicFlows(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		_, src, cfg := setupCase(t, []string{"GOOD-001.mp4"})
		out, code := run(t, cfg, "sort", src)
		require.Equal(t, 0, code, out)
		assert.Contains(t, out, "Sort complete!")
		assert.FileExists(t, filepath.Join(src, "GOOD-001", "GOOD-001.mp4"))
		assertNFOContains(t, filepath.Join(src, "GOOD-001", "GOOD-001.nfo"), "E2E Movie GOOD-001")
	})
	t.Run("scrape failure", func(t *testing.T) {
		_, src, cfg := setupCase(t, []string{"FAIL-001.mp4"})
		out, code := run(t, cfg, "sort", src)
		assert.Equal(t, 0, code, out)
		assert.Contains(t, out, "Sort complete!")
		assert.NoDirExists(t, filepath.Join(src, "FAIL-001"))
	})
	t.Run("multipart", func(t *testing.T) {
		_, src, cfg := setupCase(t, []string{"MULTI-001-pt1.mp4", "MULTI-001-pt2.mp4"})
		out, code := run(t, cfg, "sort", src)
		require.Equal(t, 0, code, out)
		assert.Contains(t, out, "Sort complete!")
		assert.Contains(t, out, "Scraped MULTI-001 successfully")
		assertNFOContains(t, filepath.Join(src, "MULTI-001", "MULTI-001.nfo"), "E2E Movie MULTI-001")
	})
	t.Run("apply failure is terminal", func(t *testing.T) {
		dir, src, cfg := setupCase(t, []string{"GOOD-702.mp4"})
		dest := filepath.Join(dir, "dest")
		writeFiles(t, dest, filepath.Join("GOOD-702", "GOOD-702.mp4"))
		out, code := run(t, cfg, "sort", "--move", src, "--dest", dest)
		require.NotEqual(t, 0, code, out)
		assert.Contains(t, out, "Apply failed")
		assert.NotContains(t, out, "Sort complete!")
		assert.FileExists(t, filepath.Join(src, "GOOD-702.mp4"))
	})
	t.Run("dry-run", func(t *testing.T) {
		_, src, cfg := setupCase(t, []string{"GOOD-002.mp4"})
		out, code := run(t, cfg, "sort", "--dry-run", src)
		require.Equal(t, 0, code, out)
		assert.FileExists(t, filepath.Join(src, "GOOD-002.mp4"))
		assert.NoDirExists(t, filepath.Join(src, "GOOD-002"))
	})
}

func TestCLI_Sort_Multipart_PartSuffixTargets(t *testing.T) {
	dir, src, cfgPath := setupCase(t, []string{"GOOD-701-cd1.mp4", "GOOD-701-cd2.mp4", "GOOD-701-cd3.mp4"}, partSuffixOpts)
	dest := filepath.Join(dir, "dest")
	require.NoError(t, os.MkdirAll(dest, 0o700))

	t.Run("dry-run plans distinct targets", func(t *testing.T) {
		out, code := run(t, cfgPath, "sort", "--dry-run", "--move", src, "--dest", dest)
		require.Equal(t, 0, code, out)
		assert.NotContains(t, out, "Apply failed")
		assert.Contains(t, out, "Would organize 3 file(s)")
		assertPartsExist(t, src, "GOOD-701")
		entries, err := os.ReadDir(dest)
		require.NoError(t, err)
		assert.Empty(t, entries)
	})
	t.Run("live moves to part-suffixed targets", func(t *testing.T) {
		out, code := run(t, cfgPath, "sort", "--move", src, "--dest", dest)
		require.Equal(t, 0, code, out)
		assert.Contains(t, out, "Sort complete!")
		assert.NotContains(t, out, "Apply failed")
		assert.Contains(t, out, "Organized 3 file(s)")
		assertPartsExist(t, filepath.Join(dest, "GOOD-701"), "GOOD-701")
		entries, err := os.ReadDir(src)
		require.NoError(t, err)
		assert.Empty(t, entries)

		m := regexp.MustCompile(`Batch Job:\s+(\S+)`).FindStringSubmatch(out)
		require.Len(t, m, 2, out)
		db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(dir, "javinizer.db"), LogLevel: "silent"})
		require.NoError(t, err)
		ops, err := database.NewBatchFileOperationRepository(db).FindByBatchJobID(context.Background(), m[1])
		require.NoError(t, err)
		require.NoError(t, db.Close())
		require.Len(t, ops, 3)
		nfoOwners := 0
		for _, op := range ops {
			gen, err := models.ParseGeneratedFiles(op.GeneratedFiles)
			require.NoError(t, err)
			for _, p := range gen.Delete {
				if p == filepath.Join(dest, "GOOD-701", "GOOD-701.nfo") {
					nfoOwners++
				}
			}
		}
		require.Equal(t, 1, nfoOwners)
		revOut, revCode := run(t, cfgPath, "history", "revert", m[1])
		require.Equal(t, 0, revCode, revOut)
		assert.NoFileExists(t, filepath.Join(dest, "GOOD-701", "GOOD-701.nfo"))
		assertPartsExist(t, src, "GOOD-701")
	})
}

func TestCLI_Sort_Multipart_SharedArtifactSingleWorker(t *testing.T) {
	dir, src, cfgPath := setupCase(t, []string{"GOOD-703-cd1.mp4", "GOOD-703-cd2.mp4", "GOOD-703-cd3.mp4"}, partSuffixOpts, func(o *cfgOpts) {
		o.extraRoot = "performance: {max_workers: 1, worker_timeout: 300, buffer_size: 100, update_interval: 100}\n"
	})
	dest := filepath.Join(dir, "dest")
	require.NoError(t, os.MkdirAll(dest, 0o700))
	out, code := run(t, cfgPath, "sort", "--move", src, "--dest", dest)
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "Organized 3 file(s)")
	assert.NotContains(t, out, "Apply failed")
	assertPartsExist(t, filepath.Join(dest, "GOOD-703"), "GOOD-703")
	assert.FileExists(t, filepath.Join(dest, "GOOD-703", "GOOD-703.nfo"))
}

func TestCLI_NoE2EEnvUsesRealScrapers(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	_, src, cfg := setupCase(t, []string{"GOOD-001.mp4"})
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "JAVINIZER_E2E_SCRAPERS=") && !strings.HasPrefix(kv, "JAVINIZER_CONFIG=") {
			env = append(env, kv)
		}
	}
	out, _ := runWithEnv(t, append(env, "JAVINIZER_CONFIG="+cfg), "sort", src)
	assert.NotContains(t, strings.ToLower(out), "e2emock", out)
}

func TestCLI_SortDuplicateSkip_PersistsHistoryAndLogs(t *testing.T) {
	_, src, cfg := setupCase(t, []string{filepath.Join("a", "GOOD-700.mp4"), filepath.Join("b", "GOOD-700.mp4")})
	out, code := run(t, cfg, "sort", "-f", "--move", src)
	require.Equal(t, 0, code, out)
	for _, want := range []string{"Sort complete!", "duplicate destination within batch", "Skipped (authorized duplicates): 1"} {
		assert.Contains(t, out, want)
	}
	assert.FileExists(t, filepath.Join(src, "GOOD-700", "GOOD-700.mp4"))
	m := regexp.MustCompile(`Batch Job: ([0-9a-f-]{36})`).FindStringSubmatch(out)
	require.Len(t, m, 2, out)
	for _, tc := range []struct{ args, want []string }{
		{[]string{"history", "list", "--batch", m[1]}, []string{"noop", "applied"}},
		{[]string{"history", "movie", "GOOD-700"}, []string{"duplicate destination within batch"}},
		{[]string{"logs", "list", "-t", "organize", "-s", "warn"}, []string{"Organize warning for GOOD-700", "duplicate destination with"}},
	} {
		cmdOut, c := run(t, cfg, tc.args...)
		require.Equal(t, 0, c, cmdOut)
		for _, w := range tc.want {
			assert.Contains(t, cmdOut, w, cmdOut)
		}
	}
}

func TestCLI_FlagOverrides(t *testing.T) {
	noExtra := func(o *cfgOpts) { o.fileFmt, o.extraFan = "<ID>", false }
	for _, tc := range []struct {
		name                 string
		args                 []string
		useDest              bool
		wantOut              string
		exist, noFile, noDir []string
	}{
		{"extrafanart supersedes config", []string{"--extrafanart"}, false, "Sort complete!", []string{"src/GOOD-001/GOOD-001.nfo"}, nil, nil},
		{"no extrafanart respects config disabled", nil, false, "", []string{"src/GOOD-001/GOOD-001.nfo"}, nil, []string{"src/GOOD-001/extrafanart"}},
		{"nfo=false disables generation", []string{"--nfo=false"}, false, "Sort complete!", []string{"src/GOOD-001/GOOD-001.mp4"}, []string{"src/GOOD-001/GOOD-001.nfo"}, nil},
		{"dry-run supersedes config", []string{"--dry-run"}, false, "", []string{"src/GOOD-001.mp4"}, nil, []string{"src/GOOD-001"}},
		{"move removes source", []string{"--move"}, false, "", []string{"src/GOOD-001/GOOD-001.mp4"}, []string{"src/GOOD-001.mp4"}, nil},
		{"dest redirects output", nil, true, "", []string{"dest/GOOD-001/GOOD-001.mp4"}, nil, []string{"src/GOOD-001"}},
		{"scrapers accepted", []string{"--scrapers", "e2emock"}, false, "Scraped GOOD-001 successfully", []string{"src/GOOD-001/GOOD-001.nfo"}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, src, cfg := setupCase(t, []string{"GOOD-001.mp4"}, noExtra)
			args := append([]string{"sort"}, tc.args...)
			if tc.useDest {
				dest := filepath.Join(dir, "dest")
				require.NoError(t, os.MkdirAll(dest, 0o700))
				args = append(args, "--dest", dest)
			}
			out, code := run(t, cfg, append(args, src)...)
			require.Equal(t, 0, code, out)
			if tc.wantOut != "" {
				assert.Contains(t, out, tc.wantOut)
			}
			for _, p := range tc.exist {
				assert.FileExists(t, filepath.Join(dir, p), out)
			}
			for _, p := range tc.noFile {
				assert.NoFileExists(t, filepath.Join(dir, p), out)
			}
			for _, p := range tc.noDir {
				assert.NoDirExists(t, filepath.Join(dir, p), out)
			}
		})
	}
}

func TestCLI_FlagsCatalog(t *testing.T) {
	commandFlags := map[string][]string{
		"": {"config", "verbose", "version"}, "info": {"profile"}, "profile show": {"effective"},
		"profile export": {"output"}, "web": {"host", "port"}, "config migrate": {"dry-run"},
		"history clean": {"days"}, "history revert": {"scrape-ids"}, "word import": {"include-defaults"},
		"token": {"json"}, "token create": {"name"}, "version": {"short", "check"},
		"upgrade": {"check", "force", "prerelease"}, "history list": {"limit", "operation", "status", "batch"},
		"logs list": {"limit", "type", "severity", "source"}, "actress import": {"overwrite-names", "overwrite-legacy-names"},
		"profile create": {"slug", "description", "source-dir", "dest-dir", "clone-from"},
		"actress merge":  {"target", "source", "non-interactive", "prefer", "policy", "resolve", "dry-run", "yes"},
		"scrape":         {"scrapers", "force", "output", "catalog-names", "scrape-actress", "no-scrape-actress", "browser", "no-browser", "browser-timeout", "actress-db", "no-actress-db", "genre-replacement", "no-genre-replacement", "profile"},
		"sort":           {"dry-run", "recursive", "dest", "move", "link-mode", "nfo", "download", "extrafanart", "scrapers", "force-update", "force-refresh", "profile", "organize-profile"},
		"update":         {"dry-run", "download", "extrafanart", "scrapers", "force-refresh", "force-overwrite", "preserve-nfo", "overwrite-existing-media", "preset", "scalar-strategy", "array-strategy", "profile"},
		"tui":            {"source", "dest", "recursive", "move", "dry-run", "link-mode", "extrafanart", "scrapers", "update-mode", "preset", "scalar-strategy", "array-strategy", "profile"},
	}
	for cmdPath, flags := range commandFlags {
		t.Run(cmdPath, func(t *testing.T) {
			var args []string
			if cmdPath != "" {
				args = strings.Split(cmdPath, " ")
			}
			out, code := run(t, "", append(args, "--help")...)
			require.Equal(t, 0, code, "%s --help exited %d\n%s", cmdPath, code, out)
			documented := map[string]bool{"config": true, "verbose": true, "help": true, "version": true, "json": strings.HasPrefix(cmdPath, "token")}
			for _, f := range flags {
				assert.Contains(t, out, "--"+f, "%s --help missing --%s\n%s", cmdPath, f, out)
				documented[f] = true
			}
			for _, tok := range strings.Fields(out) {
				if name, ok := strings.CutPrefix(tok, "--"); ok {
					name, _, _ = strings.Cut(strings.TrimRight(name, ",.[]=:\""), "=")
					if name != "" && !documented[name] {
						t.Errorf("%s --help documents undocumented flag --%s", cmdPath, name)
					}
				}
			}
		})
	}
}
