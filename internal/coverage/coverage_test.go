package coverage

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testModPrefix = "github.com/javinizer/javinizer-go/"

func makeProfile(entries ...string) string {
	var b strings.Builder
	b.WriteString("mode: count\n")
	for _, e := range entries {
		b.WriteString(testModPrefix)
		b.WriteString(e)
		b.WriteByte('\n')
	}
	return b.String()
}

func TestAnalyzePatch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                             string
		profile                          string
		opts                             PatchOptions
		wantTot, wantHit, wantMiss, part int
		wantPct                          float64
		wantFiles                        []string
		wantErr                          bool
	}{
		{
			name: "hit miss partial",
			profile: makeProfile(
				"internal/desktop/paths.go:20.1,22.1 2 1", "internal/desktop/paths.go:23.1,25.1 2 0",
				"internal/desktop/paths.go:26.1,28.1 2 1", "internal/desktop/paths.go:27.1,29.1 1 0",
				"internal/desktop/paths.go:30.1,32.1 2 0", "internal/desktop/server.go:10.1,12.1 1 1",
			),
			opts: PatchOptions{
				PatchLines: PatchLineSet{
					"internal/desktop/paths.go":  {20: true, 21: true, 23: true, 24: true, 26: true, 27: true, 30: true, 31: true},
					"internal/desktop/server.go": {10: true, 11: true},
				},
				ModulePrefix: testModPrefix,
			},
			wantTot: 10, wantHit: 5, wantMiss: 4, part: 1, wantPct: 50,
		},
		{
			name: "non-entry lines excluded", profile: makeProfile("internal/desktop/paths.go:20.1,21.1 1 1"),
			opts:    PatchOptions{PatchLines: PatchLineSet{"internal/desktop/paths.go": {18: true, 19: true, 20: true, 21: true}}, ModulePrefix: testModPrefix},
			wantTot: 2, wantHit: 2, wantPct: 100,
		},
		{
			name: "added lines partial", profile: makeProfile("pkg/file.go:10.1,20.1 5 1", "pkg/file.go:15.1,17.1 1 0"),
			opts:    PatchOptions{PatchLines: PatchLineSet{"pkg/file.go": {15: true, 16: true}}, ModulePrefix: testModPrefix},
			wantTot: 2, part: 2, wantPct: 0,
		},
		{
			name: "outside patch ignored", profile: makeProfile("pkg/changed.go:5.1,7.1 1 0", "pkg/unchanged.go:5.1,7.1 1 0"),
			opts:    PatchOptions{PatchLines: PatchLineSet{"pkg/changed.go": {5: true, 6: true}}, ModulePrefix: testModPrefix},
			wantTot: 2, wantMiss: 2, wantFiles: []string{"pkg/changed.go"},
		},
		{
			name: "ignore globs",
			profile: makeProfile(
				"test/e2e/cli/run.go:5.1,7.1 1 0", "internal/desktop/app.go:5.1,7.1 1 0",
				"internal/desktop/paths.go:5.1,7.1 1 1", "web/dist/index.html:5.1,7.1 1 0",
				"vendor/node_modules/pkg/lib.go:5.1,7.1 1 0",
			),
			opts: PatchOptions{
				PatchLines: PatchLineSet{
					"test/e2e/cli/run.go": {5: true, 6: true}, "internal/desktop/app.go": {5: true, 6: true},
					"internal/desktop/paths.go": {5: true, 6: true}, "web/dist/index.html": {5: true, 6: true},
					"vendor/node_modules/pkg/lib.go": {5: true, 6: true},
				},
				IgnoreGlobs:  []string{"test/e2e/**", "internal/desktop/app.go", "docs/swagger/**", "web/**", "**/node_modules/**"},
				ModulePrefix: testModPrefix,
			},
			wantTot: 2, wantHit: 2, wantPct: 100,
		},
		{
			name: "empty patch", profile: makeProfile("pkg/file.go:5.1,7.1 1 1"),
			opts: PatchOptions{PatchLines: PatchLineSet{}, ModulePrefix: testModPrefix}, wantPct: 100,
		},
		{
			name: "untested file seeded as miss", profile: makeProfile("pkg/covered.go:5.1,7.1 1 1"),
			opts: PatchOptions{
				PatchLines:   PatchLineSet{"pkg/covered.go": {5: true, 6: true}, "pkg/untested.go": {10: true, 11: true}},
				ModulePrefix: testModPrefix,
			},
			wantTot: 4, wantHit: 2, wantMiss: 2, wantPct: 50,
		},
		{name: "invalid header", profile: "not a profile\n", opts: PatchOptions{ModulePrefix: testModPrefix}, wantErr: true},
		{name: "empty profile", profile: "", opts: PatchOptions{ModulePrefix: testModPrefix}, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := analyzePatch(strings.NewReader(tc.profile), tc.opts)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantTot, got.Total)
			assert.Equal(t, tc.wantHit, got.Hit)
			assert.Equal(t, tc.wantMiss, got.Miss)
			assert.Equal(t, tc.part, got.Partial)
			assert.InDelta(t, tc.wantPct, got.Percent, 0.1)
			if tc.wantFiles != nil {
				assert.Equal(t, tc.wantFiles, got.Files)
			}
		})
	}
}

func TestAnalyzeReportFilesAndGlobs(t *testing.T) {
	t.Parallel()
	profile := "mode: count\nexample.go:1.1,3.10 2 1\nexample.go:2.1,4.10 1 0\nexample.go:5.1,5.8 1 0\nexample.go:5.1,5.8 1 2\nother.go:10.1,10.4 1 0\n"
	summary, err := analyze(strings.NewReader(profile), ReportOptions{})
	require.NoError(t, err)
	assert.Equal(t, LineSummary{Total: 6, Hit: 2, Partial: 2, Miss: 2, Percent: summary.Line.Percent}, summary.Line)
	assert.InDelta(t, 33.33, summary.Line.Percent, 0.1)
	assert.Equal(t, StatementSummary{Total: 5, Covered: 3, Percent: 60}, summary.Statement)

	content := "mode: atomic\n" + testModPrefix + "internal/x/ok.go:4.1,6.1 2 1\n" + testModPrefix + "docs/swagger/docs.go:10.1,12.1 2 0\n"
	plain, err := analyze(strings.NewReader(content), ReportOptions{})
	require.NoError(t, err)
	assert.Less(t, plain.Line.Percent, 100.0)
	filtered, err := analyze(strings.NewReader(content), ReportOptions{IgnoreGlobs: []string{"docs/swagger/**"}, ModulePrefix: testModPrefix})
	require.NoError(t, err)
	assert.Equal(t, 100.0, filtered.Line.Percent)
	assert.Equal(t, 3, filtered.Line.Total)
	assert.Equal(t, 2, filtered.Statement.Total)

	for _, bad := range []string{
		"not-a-profile\n", "mode: count\nexample.go:1.1,1.10 1\n",
		"mode: count\nexample.go:1.1,1.10 x 1\n", "mode: count\nexample.go:1.1-1.10 1 1\n",
		"mode: count\nexample.go:1,1.10 1 1\n",
	} {
		_, err := analyze(strings.NewReader(bad), ReportOptions{})
		require.Error(t, err)
	}

	dir := t.TempDir()
	_, err = AnalyzeProfile(filepath.Join(dir, "missing.out"))
	require.Error(t, err)
	_, err = AnalyzeProfilePatch(filepath.Join(dir, "missing.out"), PatchOptions{})
	require.Error(t, err)

	coverPath := filepath.Join(dir, "cover.out")
	require.NoError(t, os.WriteFile(coverPath, []byte(makeProfile("pkg/file.go:5.1,6.1 1 1", "pkg/file.go:7.1,7.1 1 0")), 0644))
	got, err := AnalyzeProfile(coverPath)
	require.NoError(t, err)
	assert.Equal(t, LineSummary{Total: 3, Hit: 2, Miss: 1, Percent: got.Line.Percent}, got.Line)
	patchGot, err := AnalyzeProfilePatch(coverPath, PatchOptions{PatchLines: PatchLineSet{"pkg/file.go": {5: true, 6: true}}, ModulePrefix: testModPrefix})
	require.NoError(t, err)
	assert.Equal(t, 2, patchGot.Hit)
	assert.Equal(t, 100.0, percentage(0, 0))
	assert.Equal(t, 25.0, percentage(1, 4))

	for _, tc := range []struct {
		pattern, path string
		want          bool
	}{
		{"test/e2e/**", "test/e2e/cli/run.go", true}, {"test/e2e/**", "test/e2e/run.go", true},
		{"test/e2e/**", "test/e2e", false}, {"test/e2e/**", "test/unit/run.go", false},
		{"internal/desktop/app.go", "internal/desktop/app.go", true}, {"internal/desktop/app.go", "internal/desktop/paths.go", false},
		{"web/**", "web/dist/index.html", true}, {"web/**", "webb/index.html", false},
		{"**/node_modules/**", "vendor/node_modules/pkg/lib.go", true}, {"**/node_modules/**", "node_modules/pkg/lib.go", true},
		{"**/node_modules/**", "vendor/other/lib.go", false}, {"pkg/*.go", "pkg/file.go", true},
		{"pkg/*.go", "pkg/sub/file.go", false}, {"pkg/fil?.go", "pkg/file.go", true},
		{"pkg/fil?.go", "pkg/fil/.go", false}, {"./web/**", "web/dist/index.html", true}, {"pkg/file.go", "pkg/fileXgo", false},
	} {
		re, err := compileIgnoreGlob(tc.pattern)
		require.NoError(t, err)
		assert.Equal(t, tc.want, re.MatchString(tc.path), "%s vs %s", tc.pattern, tc.path)
	}
}

func TestReadMergedBlocks_ScannerErrors(t *testing.T) {
	sentinel := errors.New("boom")
	_, err := readMergedBlocks(iotest.ErrReader(sentinel))
	require.ErrorIs(t, err, sentinel)
	_, err = readMergedBlocks(io.MultiReader(strings.NewReader("mode: atomic\n"), iotest.ErrReader(sentinel)))
	require.ErrorIs(t, err, sentinel)
}
