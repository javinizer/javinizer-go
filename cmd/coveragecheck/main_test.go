package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/coverage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func stubSummary() coverage.Summary {
	return coverage.Summary{
		Line:      coverage.LineSummary{Total: 100, Hit: 80, Partial: 10, Miss: 10, Percent: 80.0},
		Statement: coverage.StatementSummary{Total: 200, Covered: 170, Percent: 85.0},
	}
}

func setupCoverageDir(t *testing.T, profile, goMod, codecovYml string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	profilePath := filepath.Join(dir, "coverage.out")
	require.NoError(t, os.WriteFile(profilePath, []byte(profile), 0o644))
	if goMod != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644))
	}
	if codecovYml != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "codecov.yml"), []byte(codecovYml), 0o644))
	}
	return dir, profilePath
}

func stubPatchHooks(t *testing.T, dir string, diffFn func(string) ([]byte, error), modFn func(string) (string, error)) {
	t.Helper()
	origDiff, origMod, origGetwd := gitDiff, modulePrefix, osGetwd
	t.Cleanup(func() { gitDiff, modulePrefix, osGetwd = origDiff, origMod, origGetwd })
	if diffFn != nil {
		gitDiff = diffFn
	}
	if modFn != nil {
		modulePrefix = modFn
	}
	osGetwd = func() (string, error) { return dir, nil }
}

func TestRunWithAnalyzeAndSelectMetric(t *testing.T) {
	for _, tc := range []struct {
		name, wantOut, wantErr string
		args                   []string
		analyze                func(string, coverage.ReportOptions) (coverage.Summary, error)
		wantCode               int
	}{
		{"line passes", "Coverage check PASSED", "", []string{"--profile", "coverage.out", "--metric", "line", "--min", "79.9"}, func(path string, _ coverage.ReportOptions) (coverage.Summary, error) {
			assert.Equal(t, "coverage.out", path)
			return stubSummary(), nil
		}, 0},
		{"statement fails", "Coverage check FAILED", "", []string{"--metric", "statement", "--min", "90"}, func(string, coverage.ReportOptions) (coverage.Summary, error) { return stubSummary(), nil }, 1},
		{"analyze error", "", "Error: boom", nil, func(string, coverage.ReportOptions) (coverage.Summary, error) {
			return coverage.Summary{}, errors.New("boom")
		}, 2},
		{"unsupported metric", "", `unsupported metric "bogus"`, []string{"--metric", "bogus"}, func(string, coverage.ReportOptions) (coverage.Summary, error) { return stubSummary(), nil }, 2},
		{"flag parse error", "", "not defined", []string{"--not-a-flag"}, func(string, coverage.ReportOptions) (coverage.Summary, error) {
			t.Fatal("unexpected")
			return coverage.Summary{}, nil
		}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			assert.Equal(t, tc.wantCode, runWithAnalyze(tc.args, &stdout, &stderr, tc.analyze))
			assert.Contains(t, stdout.String(), tc.wantOut)
			assert.Contains(t, stderr.String(), tc.wantErr)
			if tc.wantOut == "" {
				assert.Empty(t, stdout.String())
			}
			if tc.wantErr == "" {
				assert.Empty(t, stderr.String())
			}
		})
	}
	s := stubSummary()
	for _, tc := range []struct {
		metric, label, detail string
		pct                   float64
		wantErr               bool
	}{
		{"line", "Codecov line coverage", "fully covered lines", 80.0, false},
		{"statement", "Go statement coverage", "go tool cover", 85.0, false},
		{"invalid", "", "", 0, true},
	} {
		pct, label, detail, err := selectMetric(tc.metric, s)
		if tc.wantErr {
			require.ErrorContains(t, err, `unsupported metric "invalid"`)
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, tc.pct, pct)
		assert.Equal(t, tc.label, label)
		assert.Contains(t, detail, tc.detail)
	}
}

func TestRun_ProjectModeAndMain(t *testing.T) {
	const okProf = "mode: atomic\ngithub.com/javinizer/javinizer-go/internal/x/ok.go:4.1,6.1 2 1\n"
	for _, tc := range []struct {
		name, profile, goMod, yml, min, wantOut, wantErr string
		cwdErr                                           error
	}{
		{"applies ignores", okProf + "github.com/javinizer/javinizer-go/docs/swagger/docs.go:10.1,12.1 2 0\n", "module github.com/javinizer/javinizer-go\n", "coverage:\n  status: {}\nignore:\n  - \"docs/swagger/**\"\n", "100", "docs/swagger/**", "", nil},
		{"warns getwd error", okProf, "", "", "1", "", "Warning: cannot determine repo root", errors.New("cwd unavailable")},
		{"warns malformed codecov.yml", okProf, "module github.com/javinizer/javinizer-go\n", "coverage:\n  status: [unclosed\n", "1", "", "Warning: cannot load codecov ignore rules", nil},
		{"warns missing go.mod", okProf, "", "ignore:\n  - \"docs/**\"\n", "1", "", "Warning: cannot resolve module prefix", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, profilePath := setupCoverageDir(t, tc.profile, tc.goMod, tc.yml)
			orig := osGetwd
			t.Cleanup(func() { osGetwd = orig })
			osGetwd = func() (string, error) {
				if tc.cwdErr != nil {
					return "", tc.cwdErr
				}
				return dir, nil
			}
			var stdout, stderr bytes.Buffer
			require.Equal(t, 0, run([]string{"--profile", profilePath, "--min", tc.min}, &stdout, &stderr), "stderr=%s", stderr.String())
			assert.Contains(t, stdout.String(), tc.wantOut)
			assert.Contains(t, stderr.String(), tc.wantErr)
		})
	}
	var stdout, stderr bytes.Buffer
	assert.Equal(t, 2, run([]string{"--profile", "does-not-exist.out"}, &stdout, &stderr))
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "does-not-exist.out")
	oldArgs, oldExit := os.Args, osExit
	t.Cleanup(func() { os.Args, osExit = oldArgs, oldExit })
	os.Args = []string{"coveragecheck", "--profile", "does-not-exist.out"}
	exitCode := 0
	osExit = func(code int) { exitCode = code }
	main()
	assert.Equal(t, 2, exitCode)
}

func TestParseGitDiffIgnoreAndModulePrefix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		diff string
		want coverage.PatchLineSet
	}{
		{"diff --git a/pkg/file.go b/pkg/file.go\nindex 1..2 100644\n--- a/pkg/file.go\n+++ b/pkg/file.go\n@@ -10,3 +10,5 @@ func foo() {\n \tunchanged1\n+addA\n+addB\n \tunchanged2\n@@ -20,2 +20,3 @@ func bar() {\n-rm\n+addC\n \tunchanged3\n", coverage.PatchLineSet{"pkg/file.go": {11: true, 12: true, 20: true}}},
		{"diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,1 +1,2 @@\n+newA\ndiff --git a/b/c.go b/b/c.go\n--- a/b/c.go\n+++ b/b/c.go\n@@ -5,1 +5,1 @@\n-new\n+newer\n", coverage.PatchLineSet{"a.go": {1: true}, "b/c.go": {5: true}}},
		{"", coverage.PatchLineSet{}},
		{"diff --git a/pkg\\file.go b/pkg\\file.go\r\n--- a/pkg\\file.go\r\n+++ b/pkg\\file.go\r\n@@ -1,1 +1,2 @@\r\n+added\r\n", coverage.PatchLineSet{"pkg/file.go": {1: true}}},
	} {
		assert.Equal(t, tc.want, parseGitDiff([]byte(tc.diff)))
	}
	for _, tc := range []struct {
		line string
		want int
	}{{"@@ -10,3 +12,5 @@ func foo() {}", 12}, {"@@ -10 +12 @@ func foo() {}", 12}, {"@@ -10,3 +1,5 @@", 1}, {"@@ -10,3 +1 @@", 1}, {"no hunk here", 0}, {"@@ -10,3 +abc @@", 0}} {
		assert.Equal(t, tc.want, parseHunkStart(tc.line))
	}
	for _, tc := range []struct {
		yml  string
		want []string
	}{
		{"ignore:\n  - test/e2e/**\n  - web/**\n  - \"**/node_modules/**\"\n", []string{"test/e2e/**", "web/**", "**/node_modules/**"}},
		{"", nil}, {"coverage:\n  status:\n    project:\n      default:\n        target: 80%\n", nil},
	} {
		dir, _ := setupCoverageDir(t, "mode: count\n", "", tc.yml)
		got, err := loadCodecovIgnore(dir)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got)
	}
	dir, profilePath := setupCoverageDir(t, "mode: count\ngithub.com/javinizer/javinizer-go/pkg/a.go:1.1,3.1 1 1\ngithub.com/javinizer/javinizer-go/pkg/b.go:5.1,7.1 1 0\n", "module github.com/javinizer/javinizer-go\n\ngo 1.24\n", "")
	got, err := readModulePrefix(dir)
	require.NoError(t, err)
	assert.Equal(t, "github.com/javinizer/javinizer-go/", got)
	_, err = readModulePrefix(t.TempDir())
	require.Error(t, err)
	badModDir, _ := setupCoverageDir(t, "mode: count\n", "go 1.24\n", "")
	_, err = readModulePrefix(badModDir)
	require.Error(t, err)
	files, err := profileFileSet(profilePath, "github.com/javinizer/javinizer-go/")
	require.NoError(t, err)
	assert.True(t, files["pkg/a.go"] && files["pkg/b.go"] && !files["pkg/c.go"])
}

func TestRunPatchCheckAndFlag(t *testing.T) {
	modFn := func(string) (string, error) { return "github.com/javinizer/javinizer-go/", nil }
	for _, tc := range []struct {
		name, profile, diff, wantOut, wantErr string
		diffErr                               error
		wantCode                              int
	}{
		{"100% passes", "mode: count\ngithub.com/javinizer/javinizer-go/pkg/file.go:1.1,3.1 1 1\n", "diff --git a/pkg/file.go b/pkg/file.go\n+++ b/pkg/file.go\n@@ -1,1 +1,2 @@\n+added\n", "100.00%", "", nil, 0},
		{"0% fails", "mode: count\ngithub.com/javinizer/javinizer-go/pkg/file.go:1.1,3.1 1 0\n", "diff --git a/pkg/file.go b/pkg/file.go\n+++ b/pkg/file.go\n@@ -1,1 +1,2 @@\n+added\n", "FAILED", "", nil, 1},
		{"no changes", "mode: count\n", "", "nothing to cover", "", nil, 0},
		{"git diff error", "mode: count\n", "", "", "simulated git failure", errors.New("simulated git failure"), 2},
		{"filters excluded", "mode: count\ngithub.com/javinizer/javinizer-go/pkg/covered.go:1.1,3.1 1 1\n", "diff --git a/pkg/covered.go b/pkg/covered.go\n+++ b/pkg/covered.go\n@@ -1,1 +1,2 @@\n+added\ndiff --git a/pkg/excluded.go b/pkg/excluded.go\n+++ b/pkg/excluded.go\n@@ -1,1 +1,2 @@\n+added\n", "100.00%", "", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, profilePath := setupCoverageDir(t, tc.profile, "module github.com/javinizer/javinizer-go\n\ngo 1.24\n", "ignore:\n  - test/e2e/**\n")
			stubPatchHooks(t, dir, func(baseRef string) ([]byte, error) {
				assert.Equal(t, "main", baseRef)
				return []byte(tc.diff), tc.diffErr
			}, modFn)
			var stdout, stderr bytes.Buffer
			assert.Equal(t, tc.wantCode, runPatchCheck(profilePath, "main", 80, &stdout, &stderr))
			assert.Contains(t, stdout.String(), tc.wantOut)
			assert.Contains(t, stderr.String(), tc.wantErr)
		})
	}
	for _, tc := range []struct {
		base  string
		extra []string
	}{{"main", nil}, {"develop", []string{"--base", "develop"}}} {
		dir, profilePath := setupCoverageDir(t, "mode: count\n", "", "")
		var gotBase string
		stubPatchHooks(t, dir, func(baseRef string) ([]byte, error) { gotBase = baseRef; return nil, nil }, nil)
		var stdout, stderr bytes.Buffer
		assert.Equal(t, 0, runWithAnalyze(append([]string{"--patch", "--profile", profilePath}, tc.extra...), &stdout, &stderr, func(string, coverage.ReportOptions) (coverage.Summary, error) {
			t.Fatal("unexpected")
			return coverage.Summary{}, nil
		}))
		assert.Equal(t, tc.base, gotBase)
		assert.Contains(t, stdout.String(), "Patch Coverage Report")
	}
}

func TestRunGitDiff_RealGitRepo(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping git subprocess test in short mode")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	cwd, err := os.Getwd()
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
	}
	for _, args := range [][]string{{"init"}, {"config", "user.email", "test@example.com"}, {"config", "user.name", "Test"}, {"config", "commit.gpgsign", "false"}} {
		runGit(args...)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "file.go"), []byte("package p\n"), 0o644))
	runGit("add", "-A")
	runGit("commit", "-m", "base")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "file.go"), []byte("package p\n\nfunc f() {}\n"), 0o644))
	runGit("add", "-A")
	runGit("commit", "-m", "head")
	require.NoError(t, os.Chdir(dir))
	out, err := runGitDiff("HEAD~1")
	require.NoError(t, err)
	assert.Contains(t, string(out), "func f()")
}
