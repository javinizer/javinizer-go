package organizer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type organizeFixture struct {
	fs       afero.Fs
	cfg      *Config
	linker   *mockLinker
	strategy *organizeStrategy
}

func newOrganizeFixture(t *testing.T, opts ...func(*organizeFixture)) *organizeFixture {
	t.Helper()
	f := &organizeFixture{fs: afero.NewMemMapFs(), cfg: stdCfg(operationmode.OperationModeOrganize), linker: &mockLinker{}}
	for _, opt := range opts {
		opt(f)
	}
	f.strategy = newOrganizeStrategy(f.fs, f.cfg, nil, f.linker)
	return f
}

func stdCfg(mode operationmode.OperationMode) *Config {
	return &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: mode}
}

func newOrg(fs afero.Fs, mode operationmode.OperationMode, m matcher.MatcherInterface) *Organizer {
	return NewOrganizer(fs, stdCfg(mode), nil, m)
}

func newMatch(movieID, path string) models.FileMatchInfo {
	return models.FileMatchInfo{MovieID: movieID, Path: path, Name: filepath.Base(path), Extension: filepath.Ext(path)}
}

func newCmd(movieID, src, dest string, move bool) OrganizeCmd {
	return OrganizeCmd{Match: newMatch(movieID, src), Movie: &models.Movie{ID: movieID}, DestDir: dest, MoveFiles: move, LinkMode: LinkModeNone}
}

func defaultOrganizePlan(linkMode LinkMode, moveFiles bool) *OrganizePlan {
	return &OrganizePlan{SourcePath: "/source/ABC-123.mp4", TargetDir: "/dest/ABC-123", TargetPath: "/dest/ABC-123/ABC-123.mp4", TargetFile: "ABC-123.mp4", WillMove: true, moveFiles: moveFiles, LinkMode: linkMode, Conflicts: []PlanConflict{}}
}

func mkOrgPlan(movieID, src, dst string, mode LinkMode, move, auth bool) *OrganizePlan {
	return &OrganizePlan{Match: newMatch(movieID, src), SourcePath: src, TargetDir: filepath.Dir(dst), TargetPath: dst, TargetFile: filepath.Base(dst), WillMove: true, moveFiles: move, LinkMode: mode, overwriteAuthorized: auth, Conflicts: []PlanConflict{}}
}

func mkInPlacePlan(oldDir, targetDir string) *OrganizePlan {
	return &OrganizePlan{SourcePath: oldDir + "/v.mp4", TargetDir: targetDir, TargetFile: "v.mp4", TargetPath: targetDir + "/v.mp4", WillMove: true, InPlace: true, OldDir: oldDir, Match: newMatch("", oldDir+"/v.mp4")}
}

func seedMem(t *testing.T, fs afero.Fs, files map[string]string) {
	t.Helper()
	for p, body := range files {
		require.NoError(t, fs.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, afero.WriteFile(fs, p, []byte(body), 0o644))
	}
}

func seedOS(t *testing.T, files map[string]string) {
	t.Helper()
	seedMem(t, afero.NewOsFs(), files)
}

func seedSymlinkPair(t *testing.T) (afero.Fs, string, string, string) {
	t.Helper()
	dir := t.TempDir()
	src, foreign, dst := filepath.Join(dir, "in", "V.mp4"), filepath.Join(dir, "foreign.mp4"), filepath.Join(dir, "out", "V.mp4")
	seedOS(t, map[string]string{src: "v", foreign: "foreign"})
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, os.Symlink(foreign, dst))
	return afero.NewOsFs(), src, dst, foreign
}

func assertFileContent(t *testing.T, fs afero.Fs, path, want string) {
	t.Helper()
	got, err := afero.ReadFile(fs, filepath.FromSlash(path))
	require.NoError(t, err)
	assert.Equal(t, want, string(got))
}

func assertExists(t *testing.T, fs afero.Fs, path string, want bool) {
	t.Helper()
	ok, err := afero.Exists(fs, filepath.FromSlash(path))
	require.NoError(t, err)
	assert.Equal(t, want, ok, "exists(%s)", path)
}

func assertSymlink(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeSymlink, "expected symlink at %s", path)
}

func mustMatcher(t *testing.T) matcher.MatcherInterface {
	t.Helper()
	m, err := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, err)
	return m
}

func ipfMatcher(t *testing.T) matcher.MatcherInterface {
	t.Helper()
	m, err := matcher.NewMatcher(&matcher.Config{RegexEnabled: false})
	require.NoError(t, err)
	return m
}

func forceCasePosture(t *testing.T, sensitive bool) {
	t.Helper()
	prev := fsutil.CaseSensitiveProbe
	fsutil.CaseSensitiveProbe = func(string) (bool, error) { return sensitive, nil }
	fsutil.ResetCaseSensitivityCache()
	t.Cleanup(func() {
		fsutil.CaseSensitiveProbe = prev
		fsutil.ResetCaseSensitivityCache()
	})
}

type applyOutcome struct {
	res *OrganizeResult
	err error
}

type observeOutcome struct {
	src   string
	prior duplicateClaim
	dup   bool
}

type mockLinker struct {
	hardlinkErr, symlinkErr, copyErr          error
	hardlinkCalled, symlinkCalled, copyCalled bool
	copyReplaced                              bool
}

func (m *mockLinker) symlink(_, _ string) error  { m.symlinkCalled = true; return m.symlinkErr }
func (m *mockLinker) hardlink(_, _ string) error { m.hardlinkCalled = true; return m.hardlinkErr }
func (m *mockLinker) copyFile(_ afero.Fs, _, _ string) (bool, error) {
	m.copyCalled = true
	return m.copyReplaced, m.copyErr
}

type hookEngine struct {
	execFn         func(tmpl string, ctx *template.Context) (string, error)
	execMaxBytesFn func(tmpl string, ctx *template.Context, maxBytes int) (string, error)
}

func (e *hookEngine) Execute(tmpl string, ctx *template.Context) (string, error) {
	if e.execFn != nil {
		return e.execFn(tmpl, ctx)
	}
	return template.NewEngine().Execute(tmpl, ctx)
}
func (e *hookEngine) ExecuteWithContext(_ context.Context, tmpl string, ctx *template.Context) (string, error) {
	return e.Execute(tmpl, ctx)
}
func (e *hookEngine) ExecuteWithMaxBytes(tmpl string, ctx *template.Context, maxBytes int) (string, error) {
	if e.execMaxBytesFn != nil {
		return e.execMaxBytesFn(tmpl, ctx, maxBytes)
	}
	return template.NewEngine().ExecuteWithMaxBytes(tmpl, ctx, maxBytes)
}
func (e *hookEngine) TruncateTitle(title string, _ int) string      { return title }
func (e *hookEngine) TruncateTitleBytes(title string, _ int) string { return title }
func (e *hookEngine) ValidatePathLength(_ string, _ int) error      { return nil }
func (e *hookEngine) ValidateTags(_ string) error                   { return nil }

func newErrEngine(msg string) *hookEngine {
	err := errors.New(msg)
	return &hookEngine{
		execFn:         func(string, *template.Context) (string, error) { return "", err },
		execMaxBytesFn: func(string, *template.Context, int) (string, error) { return "", err },
	}
}

func waitUntil(t *testing.T, msg string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal(msg)
		}
		time.Sleep(time.Millisecond)
	}
}

func normKey(p string) string { return filepath.ToSlash(filepath.Clean(p)) }
