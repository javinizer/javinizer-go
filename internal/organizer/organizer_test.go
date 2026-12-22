package organizer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseLinkMode(t *testing.T) {
	mode, err := ParseLinkMode("hard")
	if err != nil {
		t.Fatalf("ParseLinkMode hard returned error: %v", err)
	}
	if mode != LinkModeHard {
		t.Fatalf("Expected hard, got %q", mode)
	}

	mode, err = ParseLinkMode(" SOFT ")
	if err != nil {
		t.Fatalf("ParseLinkMode soft returned error: %v", err)
	}
	if mode != LinkModeSoft {
		t.Fatalf("Expected soft, got %q", mode)
	}

	mode, err = ParseLinkMode("")
	if err != nil {
		t.Fatalf("ParseLinkMode empty returned error: %v", err)
	}
	if mode != LinkModeNone {
		t.Fatalf("Expected none, got %q", mode)
	}

	if _, err := ParseLinkMode("invalid"); err == nil {
		t.Fatal("Expected invalid link mode to return error")
	}
}

func TestLidPin_AuthorizedMeCopyOntoSymlinkRefused(t *testing.T) {
	dir := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(dir, "in", "V.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, os.WriteFile(src, []byte("v"), 0o644))
	foreign := filepath.Join(dir, "foreign.mp4")
	require.NoError(t, os.WriteFile(foreign, []byte("foreign"), 0o644))
	dst := filepath.Join(dir, "out", "V.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, os.Symlink(foreign, dst))

	strategy := newOrganizeStrategy(plainStatFs{Fs: fs}, &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, &MemLinker{})
	plan := &OrganizePlan{
		Match:               models.FileMatchInfo{Path: src, Name: "V.mp4", Extension: ".mp4", MovieID: "V"},
		SourcePath:          src,
		TargetDir:           filepath.Dir(dst),
		TargetFile:          "V.mp4",
		TargetPath:          dst,
		WillMove:            true,
		moveFiles:           false,
		Conflicts:           []PlanConflict{},
		overwriteAuthorized: true,
	}
	_, err := strategy.Execute(plan)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "regular file")
	info, lerr := os.Lstat(dst)
	require.NoError(t, lerr)
	assert.NotZero(t, info.Mode()&os.ModeSymlink)
}

func TestCodexR5_ClassifyLiveSymlinkViaFallback(t *testing.T) {
	dir := t.TempDir()
	fsOf := afero.NewOsFs()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "src"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "src", "V.mp4"), []byte("v"), 0o644))
	foreign := filepath.Join(dir, "foreign.mp4")
	require.NoError(t, os.WriteFile(foreign, []byte("foreign"), 0o644))
	dst := filepath.Join(dir, "out", "V.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, os.Symlink(foreign, dst))

	wrapped := plainStatFs{Fs: fsOf}
	conflicts := checkTargetConflict(wrapped, filepath.Join(dir, "src", "V.mp4"), dst, false, true)
	require.Len(t, conflicts, 1)
	assert.Equal(t, ConflictSymlink, conflicts[0].Kind)
}

func TestCodexR5_AuthorizedCopyOntoSymlinkRefused(t *testing.T) {
	dir := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(dir, "in", "V.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, os.WriteFile(src, []byte("v"), 0o644))
	dst := filepath.Join(dir, "out", "V.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	foreign := filepath.Join(dir, "foreign.mp4")
	require.NoError(t, os.WriteFile(foreign, []byte("foreign"), 0o644))
	require.NoError(t, os.Symlink(foreign, dst))

	strategy := newOrganizeStrategy(fs, &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, &MemLinker{})
	plan := &OrganizePlan{
		Match:      models.FileMatchInfo{Path: src, Name: "V.mp4", Extension: ".mp4", MovieID: "V"},
		SourcePath: src,
		TargetDir:  filepath.Dir(dst),
		TargetFile: "V.mp4",
		TargetPath: dst,
		WillMove:   true,
		moveFiles:  false,
		Conflicts:  []PlanConflict{{Path: dst, Kind: ConflictSymlink}},
	}
	_, err := strategy.Execute(plan)
	require.Error(t, err, "symlink dest refuses on the copy lane")
	assert.Contains(t, err.Error(), "conflicts detected")
	sl := filepath.ToSlash
	assert.Contains(t, sl(err.Error()), sl(dst))
	info, lerr := os.Lstat(dst)
	require.NoError(t, lerr)
	assert.NotZero(t, info.Mode()&os.ModeSymlink, "the symlink object must not be rehearsed or removed")
}

func TestCodexR5_InPlaceDetectsSymlinkTargetDir(t *testing.T) {
	dir := t.TempDir()
	fs := afero.NewOsFs()
	oldDir := filepath.Join(dir, "mixed")
	require.NoError(t, os.MkdirAll(oldDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(oldDir, "ABC.mp4"), []byte("v"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(dir, "whatever.mp4"), filepath.Join(dir, "ABC")))

	cfg := &Config{FileFormat: "<ID>", FolderFormat: "<ID>", RenameFile: true}
	stMatcher, mErr := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, mErr)
	strategy := newInPlaceStrategy(fs, cfg, stMatcher, nil)
	match := models.FileMatchInfo{Path: filepath.Join(oldDir, "ABC.mp4"), Name: "ABC.mp4", Extension: ".mp4", MovieID: "ABC"}
	movie := &models.Movie{ID: "ABC"}
	plan, err := strategy.Plan(match, movie, "", false)
	require.NoError(t, err)
	require.Len(t, plan.Conflicts, 1)
	assert.Equal(t, ConflictSymlink, plan.Conflicts[0].Kind)
}

func TestCodexR5_ClassifyLiveThroughPlainStatLane(t *testing.T) {
	dir := t.TempDir()
	fs := afero.NewOsFs()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "src"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "src", "V.mp4"), []byte("v"), 0o644))
	foreign := filepath.Join(dir, "foreign.mp4")
	require.NoError(t, os.WriteFile(foreign, []byte("foreign"), 0o644))
	dst := filepath.Join(dir, "out", "V.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, os.Symlink(foreign, dst))

	wrapped := plainStatFs{Fs: fs}
	c := classifyExistingDestination(wrapped, filepath.Join(dir, "src", "V.mp4"), dst)
	require.NotNil(t, c.Conflict)
	assert.Equal(t, ConflictSymlink, c.Conflict.Kind)
}

func TestConfigFromAppConfig_Organizer(t *testing.T) {
	t.Run("nil config returns nil", func(t *testing.T) {
		assert.Nil(t, ConfigFromAppConfig(nil, nfo.NFONameConfig{}))
	})

	t.Run("extracts organizer config", func(t *testing.T) {
		cfg := &config.Config{
			Output: config.OutputConfig{
				Template: config.OutputTemplateConfig{
					FolderFormat:     "<ID>",
					FileFormat:       "<ID>",
					ActressDelimiter: " - ",
				},
				Operation: config.OutputOperationConfig{
					RenameFile:  true,
					AllowRevert: true,
				},
			},
		}
		result := ConfigFromAppConfig(cfg, nfo.NFONameConfigFromAppConfig(cfg))
		require.NotNil(t, result)
		assert.Equal(t, "<ID>", result.FolderFormat)
		assert.Equal(t, "<ID>", result.FileFormat)
		assert.True(t, result.RenameFile)
		assert.True(t, result.AllowRevert)
	})
}

func TestMorePin_IsDirAtPlanConflict(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/out", 0755))
	target := "/out/dir-abc.mp4"
	require.NoError(t, fs.MkdirAll(target, 0755))
	conflicts := checkTargetConflict(fs, "/in/x.mp4", target, false, true)
	require.Len(t, conflicts, 1)
	assert.Equal(t, ConflictDirectory, conflicts[0].Kind)
}

func TestTailPin_InPlaceSameInode(t *testing.T) {
	dir := t.TempDir()
	oldDir := filepath.Join(dir, "mixed")
	require.NoError(t, os.MkdirAll(oldDir, 0o755))
	src := filepath.Join(oldDir, "ABC.mp4")
	require.NoError(t, os.WriteFile(src, []byte("v"), 0o644))
	require.NoError(t, os.Link(src, filepath.Join(oldDir, "ABC-n.mp4")))

	fs := afero.NewOsFs()
	cfg := &Config{FileFormat: "<ID>", FolderFormat: "<ID>", RenameFile: true}
	strategy := newInPlaceStrategy(fs, cfg, nil, nil)
	plan := &OrganizePlan{
		Match:               models.FileMatchInfo{Path: src, Name: "ABC.mp4", Extension: ".mp4", MovieID: "ABC"},
		SourcePath:          src,
		OldDir:              oldDir,
		TargetDir:           filepath.Join(dir, "ABC"),
		TargetFile:          "ABC-n.mp4",
		TargetPath:          filepath.Join(dir, "ABC", "ABC-n.mp4"),
		WillMove:            true,
		InPlace:             true,
		IsDedicated:         true,
		Conflicts:           []PlanConflict{},
		overwriteAuthorized: true,
	}
	_, err := strategy.Execute(plan)
	require.NoError(t, err)
}

func TestTailPin_AuthorizedLinkInspectError(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "in", "fail-me.mp4")
	dst := filepath.Join(dir, "out", "fail-me.mp4")
	fs := afero.NewOsFs()
	require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, os.WriteFile(src, []byte("v"), 0o644))

	wrapped := newStatFailBaseFS(fs, "fail-me.mp4")
	strategy := newOrganizeStrategy(wrapped, &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, &MemLinker{})
	plan := &OrganizePlan{
		Match:      models.FileMatchInfo{Path: src, Name: "fail-me.mp4", Extension: ".mp4", MovieID: "L"},
		SourcePath: src, TargetDir: filepath.Dir(dst), TargetFile: "fail-me.mp4", TargetPath: dst,
		WillMove: true, moveFiles: false, LinkMode: LinkModeHard, overwriteAuthorized: true,
	}
	_, err := strategy.Execute(plan)
	require.Error(t, err)
	require.Contains(t, err.Error(), "inspect")
}

func TestCoverPin_KindNameEveryBranch(t *testing.T) {
	assert.Equal(t, "file", PlanConflict{Kind: ConflictFile}.kindName())
	assert.Equal(t, "directory", PlanConflict{Kind: ConflictDirectory}.kindName())
	assert.Equal(t, "symlink", PlanConflict{Kind: ConflictSymlink}.kindName())
	assert.Equal(t, "unknown", PlanConflict{Kind: ConflictKind(255)}.kindName())
}

func TestCoverPin_RefusalErrPropagation(t *testing.T) {
	fs := afero.NewMemMapFs()
	_ = fs.MkdirAll("/dest", 0o755)
	wrapped := newStatFailBaseFS(fs, "fail-me.mp4")
	_, _, err := classifyAuthorizedDestination(wrapped, "/src/a.mp4", "/dest/fail-me.mp4")
	assert.Error(t, err)
}

func newStatFailBaseFS(base afero.Fs, targetBase string) *hookLstaterFS {
	return newHookLstaterFS(base, &hookLstaterFS{
		hookFS: &hookFS{
			Fs: base,
			stat: func(b afero.Fs, name string) (os.FileInfo, error) {
				if filepath.Base(name) == targetBase {
					return nil, errors.New("simulated stat failure")
				}
				return b.Stat(name)
			},
		},
		lstat: func(b afero.Fs, name string) (os.FileInfo, bool, error) {
			if filepath.Base(name) == targetBase {
				return nil, false, errors.New("simulated lstat failure")
			}
			if lst, ok := b.(afero.Lstater); ok {
				return lst.LstatIfPossible(name)
			}
			info, err := b.Stat(name)
			return info, false, err
		},
	})
}

func TestFallbackProbe_SymlinkKindViaDanglingProbe(t *testing.T) {
	dir := t.TempDir()
	fsOf := afero.NewOsFs()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "in"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "in", "V.mp4"), []byte("v"), 0o644))
	foreign := filepath.Join(dir, "foreign.mp4")
	require.NoError(t, os.WriteFile(foreign, []byte("foreign"), 0o644))
	dst := filepath.Join(dir, "out", "V.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, os.Symlink(foreign, dst))

	wrapped := plainStatFs{Fs: fsOf}
	conflicts := checkTargetConflict(wrapped, filepath.Join(dir, "in", "V.mp4"), dst, false, true)
	require.Len(t, conflicts, 1)
	assert.Equal(t, ConflictSymlink, conflicts[0].Kind)
}

func TestFinalPin_AuthorizedLinkLaneRefuseSymlink(t *testing.T) {
	dir := t.TempDir()
	base := afero.NewOsFs()
	src := filepath.Join(dir, "in", "X.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, os.WriteFile(src, []byte("v"), 0o644))
	foreign := filepath.Join(dir, "foreign.mp4")
	require.NoError(t, os.WriteFile(foreign, []byte("foreign"), 0o644))
	dst := filepath.Join(dir, "out", "X.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, os.Symlink(foreign, dst))
	wrapped := &hookLinkReaderFS{
		hookLstaterFS: newHookLstaterFS(base, &hookLstaterFS{
			lstat: func(b afero.Fs, name string) (os.FileInfo, bool, error) {
				info, err := b.Stat(name)
				return info, false, err
			},
		}),
	}
	strategy := newOrganizeStrategy(wrapped, &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, &MemLinker{})
	plan := &OrganizePlan{
		Match:      models.FileMatchInfo{Path: src, Name: "X.mp4", Extension: ".mp4", MovieID: "X"},
		SourcePath: src,
		TargetDir:  filepath.Dir(dst),
		TargetFile: "X.mp4",
		TargetPath: dst,
		WillMove:   true,
		moveFiles:  false,
		Conflicts:  []PlanConflict{},
	}
	plan.LinkMode = LinkModeNone
	_, err := strategy.Execute(plan)
	require.Error(t, err)
	info, lerr := os.Lstat(dst)
	require.NoError(t, lerr)
	require.NotZero(t, info.Mode()&os.ModeSymlink)
	_ = dst
}

func TestInspectionErr_AuthorizedCopyFails(t *testing.T) {
	dir := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(dir, "in", "fragile.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, os.WriteFile(src, []byte("v"), 0o644))
	dst := filepath.Join(dir, "out", "fragile.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, os.WriteFile(dst, []byte("old"), 0o644))

	fs = &hookLstaterFS{
		hookFS: &hookFS{
			Fs: fs,
			stat: func(b afero.Fs, name string) (os.FileInfo, error) {
				if filepath.Base(name) == "fragile.mp4" {
					return nil, os.ErrPermission
				}
				return b.Stat(name)
			},
		},
		lstat: func(b afero.Fs, name string) (os.FileInfo, bool, error) {
			if filepath.Base(name) == "fragile.mp4" {
				return nil, false, os.ErrPermission
			}
			info, err := b.Stat(name)
			return info, false, err
		},
	}
	strategy := newOrganizeStrategy(fs, &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, &MemLinker{})
	plan := &OrganizePlan{
		Match:               models.FileMatchInfo{Path: src, Name: "fragile.mp4", Extension: ".mp4", MovieID: "BOOM"},
		SourcePath:          src,
		TargetDir:           filepath.Dir(dst),
		TargetFile:          "fragile.mp4",
		TargetPath:          dst,
		WillMove:            true,
		moveFiles:           false,
		LinkMode:            LinkModeNone,
		overwriteAuthorized: true,
		Conflicts:           []PlanConflict{},
	}
	_, err := strategy.Execute(plan)
	require.Error(t, err)
	require.Contains(t, err.Error(), "inspect")
}

type verifyInfo struct{ name string }

func (v *verifyInfo) Name() string       { return v.name }
func (v *verifyInfo) Size() int64        { return 0 }
func (v *verifyInfo) Mode() os.FileMode  { return os.ModeNamedPipe }
func (v *verifyInfo) IsDir() bool        { return false }
func (v *verifyInfo) Sys() any           { return nil }
func (v *verifyInfo) ModTime() time.Time { return time.Unix(0, 0) }

func TestLastArm_AuthorizeCopyFifoInspErr(t *testing.T) {
	dir := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(dir, "in", "X.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, os.WriteFile(src, []byte("v"), 0o644))
	dst := filepath.Join(dir, "out", "X.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))

	wrapper := &hookLinkReaderFS{
		hookLstaterFS: newHookLstaterFS(fs, &hookLstaterFS{
			lstat: func(b afero.Fs, name string) (os.FileInfo, bool, error) {
				if filepath.Clean(name) == filepath.Clean(dst) {
					return &verifyInfo{name: name}, false, nil
				}
				info, err := b.Stat(name)
				return info, false, err
			},
		}),
		readlink: func(afero.Fs, string) (string, error) { return "", os.ErrNotExist },
	}
	strategy := newOrganizeStrategy(wrapper, &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, &MemLinker{})
	plan := &OrganizePlan{
		Match:      models.FileMatchInfo{Path: src, Name: "X.mp4", Extension: ".mp4", MovieID: "X"},
		SourcePath: src, TargetDir: filepath.Dir(dst), TargetFile: "X.mp4",
		TargetPath: dst, WillMove: true, moveFiles: false,
		LinkMode:            LinkModeNone,
		overwriteAuthorized: true,
		Conflicts:           []PlanConflict{},
	}
	_, err := strategy.Execute(plan)
	require.Error(t, err)
	require.Contains(t, err.Error(), "regular file")
}

func TestOrganizeStrategy_Execute_CopyPathMkdirFails(t *testing.T) {
	fs := afero.NewReadOnlyFs(afero.NewMemMapFs())
	cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}
	ml := &mockLinker{}
	strategy := newOrganizeStrategy(fs, cfg, nil, ml)

	plan := &OrganizePlan{
		SourcePath: "/source/ABC-123.mp4",
		TargetDir:  "/dest/ABC-123",
		TargetPath: "/dest/ABC-123/ABC-123.mp4",
		TargetFile: "ABC-123.mp4",
		WillMove:   true,
		moveFiles:  false,
		LinkMode:   LinkModeNone,
		Conflicts:  []PlanConflict{},
	}

	result, err := strategy.Execute(plan)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create directory")
	_ = result
}

func TestInPlaceNoRenameFolder_Plan_MaxPathLengthValidationError(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		OperationMode: operationmode.OperationModeInPlaceNoRenameFolder,
		FileFormat:    "<ID> <TITLE>",
		FolderFormat:  "<ID>",
		RenameFile:    true,
		MaxPathLength: 10,
	}
	engine := template.NewEngine()
	m := &stubMatcherForOrgMiss{result: "ABC-123"}
	strategy := newInPlaceNoRenameFolderStrategy(fs, cfg, m, engine)

	match := models.FileMatchInfo{
		Path: "/source/dir/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123",
	}
	movie := &models.Movie{ID: "ABC-123", Title: "Some Title"}

	_, err := strategy.Plan(match, movie, "/dest", false)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "path validation")
}

func TestBuildPlanContext_NoRenameEmptyNameWithPath(t *testing.T) {
	cfg := &Config{RenameFile: false, FolderFormat: "<ID>"}
	engine := template.NewEngine()

	match := models.FileMatchInfo{
		Name:      "",
		Path:      "/source/ABC-123.mp4",
		Extension: ".mp4",
		MovieID:   "ABC-123",
	}
	movie := &models.Movie{ID: "ABC-123"}

	pc := buildPlanContext(cfg, engine, movie, match)
	assert.NoError(t, pc.Err)
	assert.Equal(t, "ABC-123.mp4", pc.FileName)
}

func TestOrganizeStrategy_Plan_MaxPathLengthExecuteWithMaxBytesError(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		OperationMode: operationmode.OperationModeOrganize,
		FileFormat:    "<ID>",
		FolderFormat:  "<ID> <TITLE>",
		RenameFile:    true,
		MaxPathLength: 40,
	}
	engine := &hookEngine{
		execMaxBytesFn: func(string, *template.Context, int) (string, error) {
			return "", errors.New("ExecuteWithMaxBytes failed")
		},
	}
	strategy := newOrganizeStrategy(fs, cfg, engine, nil)

	match := models.FileMatchInfo{
		Path: "/src/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123",
	}
	movie := &models.Movie{ID: "ABC-123", Title: "Some Title"}

	_, err := strategy.Plan(match, movie, "/dest", false)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to generate folder name")
}

func TestInPlaceNoRenameFolder_Plan_BuildPlanContextError(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		OperationMode: operationmode.OperationModeInPlaceNoRenameFolder,
		FileFormat:    "<ID>",
		FolderFormat:  "<ID>",
		RenameFile:    true,
	}
	engine := newErrEngine("template execution failed")
	strategy := newInPlaceNoRenameFolderStrategy(fs, cfg, nil, engine)

	match := models.FileMatchInfo{
		Path: "/src/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123",
	}
	movie := &models.Movie{ID: "ABC-123"}

	_, err := strategy.Plan(match, movie, "/dest", false)
	assert.Error(t, err)
}

type stubMatcherForOrgMiss struct {
	result string
}

func (s *stubMatcherForOrgMiss) MatchString(_ string) string                           { return s.result }
func (s *stubMatcherForOrgMiss) Match(_ []models.FileMatchInfo) []matcher.MatchResult  { return nil }
func (s *stubMatcherForOrgMiss) MatchFile(_ models.FileMatchInfo) *matcher.MatchResult { return nil }
func (s *stubMatcherForOrgMiss) ValidateMultipartInDirectory(_ []matcher.MatchResult) []matcher.MatchResult {
	return nil
}

var _ = os.ReadFile
var _ = filepath.Join

func TestOrganizerWithAfero_MoveCollision(t *testing.T) {
	fs := afero.NewMemMapFs()

	sourcePath := "/source/IPX-123.mp4"
	destDir := "/movies/IPX-123"
	destPath := filepath.Join(destDir, "IPX-123.mp4")

	err := afero.WriteFile(fs, sourcePath, []byte("source content"), 0644)
	require.NoError(t, err)

	err = fs.MkdirAll(destDir, 0755)
	require.NoError(t, err)
	err = afero.WriteFile(fs, destPath, []byte("existing content"), 0644)
	require.NoError(t, err)

	cfg := &Config{
		FolderFormat:  "<ID>",
		FileFormat:    "<ID>",
		RenameFile:    true,
		MoveSubtitles: false,
		OperationMode: operationmode.OperationModeOrganize,
	}
	org := NewOrganizer(fs, cfg, nil, nil)

	movie := testutil.NewMovieBuilder().WithID("IPX-123").Build()
	match := models.FileMatchInfo{
		Path: sourcePath, Name: "IPX-123.mp4", Extension: ".mp4",
		MovieID: "IPX-123",
	}

	plan, err := org.plan(match, movie, "/movies", false, "")
	require.NoError(t, err)

	assert.NotEmpty(t, plan.Conflicts, "Should detect conflict")

	_, err = org.execute(plan)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "conflicts detected")

	exists, _ := afero.Exists(fs, sourcePath)
	assert.True(t, exists, "Source should remain after failed move")
}

func TestOrganizerWithAfero_EmptyFilenameAfterSanitization(t *testing.T) {
	fs := afero.NewMemMapFs()
	sourcePath := "/source/ABF-345.sd 5 (1).mkv"
	err := afero.WriteFile(fs, sourcePath, []byte("content"), 0644)
	require.NoError(t, err)

	t.Run("empty movie ID falls back to match ID", func(t *testing.T) {
		cfg := &Config{
			FolderFormat:  "<ID> - <TITLE>",
			FileFormat:    "<ID>",
			RenameFile:    true,
			MoveSubtitles: false,
			OperationMode: operationmode.OperationModeOrganize,
		}
		org := NewOrganizer(fs, cfg, nil, nil)

		movie := testutil.NewMovieBuilder().
			WithID("").
			WithTitle("Test").
			Build()

		match := models.FileMatchInfo{
			Path: sourcePath, Name: "ABF-345.sd 5 (1).mkv", Extension: ".mkv",
			MovieID: "ABF-345",
		}

		plan, err := org.plan(match, movie, "/dest", false, "")
		require.NoError(t, err)

		assert.Equal(t, "ABF-345.mkv", plan.TargetFile)
	})

	t.Run("all fallbacks sanitize to empty uses safe default", func(t *testing.T) {
		cfg := &Config{
			FolderFormat:  "<ID>",
			FileFormat:    "<TITLE>",
			RenameFile:    true,
			MoveSubtitles: false,
			OperationMode: operationmode.OperationModeOrganize,
		}
		org := NewOrganizer(fs, cfg, nil, nil)

		movie := testutil.NewMovieBuilder().
			WithID("").
			WithTitle("").
			Build()

		match := models.FileMatchInfo{
			Path: "/source/   ....mkv", Name: "   ....mkv", Extension: ".mkv",
			MovieID: "",
		}

		plan, err := org.plan(match, movie, "/dest", false, "")
		require.NoError(t, err)

		assert.Equal(t, "file.mkv", plan.TargetFile,
			"Should use safe default when all fallbacks sanitize to empty")
	})
}

func TestValidatePlan_EdgeCases(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := &Config{}
	org := NewOrganizer(afero.NewOsFs(), cfg, nil, nil)

	t.Run("Empty target directory", func(t *testing.T) {
		plan := &OrganizePlan{
			SourcePath: filepath.Join(tmpDir, "test.mp4"),
			TargetDir:  "",
			TargetFile: "test.mp4",
			TargetPath: "/test.mp4",
		}

		issues := org.validatePlan(plan)
		assert.NotEmpty(t, issues)
		assert.True(t, containsIssue(issues, "target directory or filename is empty"))
	})

	t.Run("Double slashes in path", func(t *testing.T) {
		plan := &OrganizePlan{
			SourcePath: filepath.Join(tmpDir, "test.mp4"),
			TargetDir:  tmpDir,
			TargetFile: "test.mp4",
			TargetPath: tmpDir + "//test.mp4",
		}

		issues := org.validatePlan(plan)
		assert.NotEmpty(t, issues)
		assert.True(t, containsIssue(issues, "target path contains double slashes"))
	})
}

func containsIssue(issues []string, substring string) bool {
	for _, issue := range issues {
		if strings.Contains(issue, substring) {
			return true
		}
	}
	return false
}

func newMatcherV5(t *testing.T) matcher.MatcherInterface {
	m, err := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, err)
	return m
}

func TestResolveStrategy_V5_MetadataArtworkMode(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{OperationMode: operationmode.OperationModeMetadataArtwork}
	engine := template.NewEngine()
	m := newMatcherV5(t)
	o := NewOrganizer(fs, cfg, engine, m)

	strategy := o.resolveStrategy()
	assert.NotNil(t, strategy)
}

func TestStrategyFromType_V5_AllTypes(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{}
	engine := template.NewEngine()
	m := newMatcherV5(t)
	o := NewOrganizer(fs, cfg, engine, m)

	for _, st := range []strategyType{strategyInPlace, strategyInPlaceNoRenameFolder, strategyMetadataArtwork, strategyOrganize} {
		strategy := o.strategyFromType(st)
		assert.NotNil(t, strategy, "strategyFromType(%v) should not be nil", st)
	}
}

func TestFinalObserveClaimInvalidIdentityDoesNotClaimDestination(t *testing.T) {
	target := t.TempDir() + "/movie.mp4"
	var absent *DuplicateTracker
	if _, dup := absent.ObserveClaim(context.Background(), "source", target, true); dup {
		t.Fatal("nil tracker claimed destination")
	}
	tracker := NewDuplicateTracker(true)
	for _, source := range []string{"", "  "} {
		if owner, dup := tracker.ObserveClaim(context.Background(), source, target, true); owner != "" || dup {
			t.Fatalf("invalid source %q: owner=%q duplicate=%v", source, owner, dup)
		}
	}
	if owner, dup := tracker.ObserveClaim(context.Background(), "source", " ", true); owner != "" || dup {
		t.Fatalf("invalid target: owner=%q duplicate=%v", owner, dup)
	}
	if owner, dup := tracker.ObserveClaim(context.Background(), "first", target, true); owner != "" || dup {
		t.Fatalf("first valid claimant unexpectedly rejected: %q %v", owner, dup)
	}
}

func TestFinalExecutePlanRejectsNilPlan(t *testing.T) {
	org, _ := dupBatchFixture(t)
	result, err := org.ExecuteOrganizePlan(nil, true, LinkModeNone)
	if result != nil || err == nil || err.Error() != "organization plan is nil" {
		t.Fatalf("nil plan: result=%#v err=%v", result, err)
	}
}

func TestFinalExecutePlanRejectsUnauthorizedConflictWithoutPublishing(t *testing.T) {
	org, fs := dupBatchFixture(t)
	plan := &OrganizePlan{SourcePath: "/in/B.mkv", TargetDir: "/dest/ABC-123", TargetFile: "ABC-123.mkv", TargetPath: "/dest/ABC-123/ABC-123.mkv", WillMove: true, Conflicts: []PlanConflict{{Path: "/dest/ABC-123/ABC-123.mkv", Kind: ConflictDuplicate}}}
	result, err := org.ExecuteOrganizePlan(plan, false, LinkModeNone)
	if result != nil || err == nil || !strings.Contains(err.Error(), "organization validation failed") {
		t.Fatalf("unauthorized conflict: result=%#v err=%v", result, err)
	}
	if plan.LinkMode != LinkModeNone {
		t.Fatalf("link mode changed: %v", plan.LinkMode)
	}
	if exists, e := afero.Exists(fs, plan.TargetPath); e != nil || exists {
		t.Fatalf("conflicting destination published: exists=%v err=%v", exists, e)
	}
}

func TestReviewNamingSignatureAcrossExecutionStrategies(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind strategyType
	}{
		{"organize", strategyOrganize},
		{"rename-in-place", strategyInPlace},
		{"rename-file", strategyInPlaceNoRenameFolder},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{FolderFormat: "<ID>", FileFormat: "<TITLE>", RenameFile: true}
			plan := &OrganizePlan{strategy: tc.kind}
			switch tc.kind {
			case strategyOrganize:
				plan.executeStrategy = &organizeStrategy{config: cfg}
			case strategyInPlace:
				plan.executeStrategy = &inPlaceStrategy{config: cfg}
			case strategyInPlaceNoRenameFolder:
				plan.executeStrategy = &inPlaceNoRenameFolderStrategy{config: cfg}
			}
			before := plan.ReviewNamingSignature()
			require.Len(t, before, 64)
			require.Equal(t, before, plan.ReviewNamingSignature())
			cfg.FileFormat = "<ID> - <TITLE>"
			require.NotEqual(t, before, plan.ReviewNamingSignature())
		})
	}
	for _, plan := range []*OrganizePlan{{}, {executeStrategy: &organizeStrategy{}}, {executeStrategy: &inPlaceStrategy{}}, {executeStrategy: &inPlaceNoRenameFolderStrategy{}}} {
		require.Empty(t, plan.ReviewNamingSignature())
	}
}

func TestIssue277ReviewNamingSignaturePolicySeparation(t *testing.T) {
	cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}
	plan := &OrganizePlan{strategy: strategyOrganize, executeStrategy: &organizeStrategy{config: cfg}}
	before := plan.ReviewNamingSignature()
	require.NotEmpty(t, before)
	cfg.AllowRevert = true
	cfg.PosterFormat = "different-artwork.jpg"
	cfg.MoveSubtitles = true
	require.Equal(t, before, plan.ReviewNamingSignature())
	cfg.MaxTitleLength = 99
	require.NotEqual(t, before, plan.ReviewNamingSignature())
	cfg.MaxTitleLength = 0
	cfg.FileFormat = "<id>"
	require.NotEqual(t, before, plan.ReviewNamingSignature())
}

func TestResolveBaseFileName_FallbackBranches(t *testing.T) {
	cases := []struct {
		name   string
		cfg    *Config
		engine template.EngineInterface
		match  models.FileMatchInfo
		movie  *models.Movie
		want   string
	}{
		{
			name:   "no rename empty name with path fallback",
			cfg:    &Config{RenameFile: false},
			engine: template.NewEngine(),
			match:  models.FileMatchInfo{Name: ".mp4", Extension: ".mp4", MovieID: "ABC-123", Path: "/input/ABC-123.mp4"},
			movie:  &models.Movie{ID: "ABC-123"},
			want:   "ABC-123",
		},
		{
			name:   "no rename empty name no path with movie ID",
			cfg:    &Config{RenameFile: false},
			engine: template.NewEngine(),
			match:  models.FileMatchInfo{Name: ".mp4", Extension: ".mp4", MovieID: "ABC-123"},
			movie:  &models.Movie{ID: "ABC-123"},
			want:   "ABC-123",
		},
		{
			name:   "no rename all empty returns file",
			cfg:    &Config{RenameFile: false},
			engine: template.NewEngine(),
			match:  models.FileMatchInfo{Name: ".mp4", Extension: ".mp4"},
			movie:  &models.Movie{},
			want:   "file",
		},
		{
			name:   "rename template fails fallback to name",
			cfg:    &Config{RenameFile: true, FileFormat: "<ID>"},
			engine: newErrEngine("template execution failed"),
			match:  models.FileMatchInfo{Name: "mymovie.mp4", Extension: ".mp4"},
			movie:  &models.Movie{},
			want:   "mymovie",
		},
		{
			name:   "rename template fails fallback to path",
			cfg:    &Config{RenameFile: true, FileFormat: "<ID>"},
			engine: newErrEngine("template execution failed"),
			match:  models.FileMatchInfo{Name: ".mp4", Extension: ".mp4", Path: "/input/mymovie.mp4"},
			movie:  &models.Movie{},
			want:   "mymovie",
		},
		{
			name:   "rename all empty returns file",
			cfg:    &Config{RenameFile: true, FileFormat: "<ID>"},
			engine: newErrEngine("template execution failed"),
			match:  models.FileMatchInfo{Name: ".mp4", Extension: ".mp4"},
			movie:  &models.Movie{},
			want:   "file",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, resolveBaseFileName(tc.cfg, tc.engine, tc.movie, tc.match))
		})
	}
}

func TestSubtitleFileInfo_Branches(t *testing.T) {
	o := NewOrganizer(afero.NewMemMapFs(), &Config{OperationMode: operationmode.OperationModeOrganize}, nil, nil)
	cases := []struct {
		name     string
		plan     *OrganizePlan
		wantPath string
		wantName string
	}{
		{
			name: "in-place different filename",
			plan: &OrganizePlan{
				Match:      models.FileMatchInfo{Path: "/source/old-name.mp4", Name: "old-name.mp4", Extension: ".mp4"},
				TargetDir:  "/source/NewFolder",
				TargetFile: "ABC-123.mp4",
				InPlace:    true,
			},
			wantPath: filepath.Join("/source/NewFolder", "old-name.mp4"),
		},
		{
			name: "in-place same filename",
			plan: &OrganizePlan{
				Match:      models.FileMatchInfo{Path: "/source/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4"},
				TargetPath: "/source/NewFolder/ABC-123.mp4",
				TargetDir:  "/source/NewFolder",
				TargetFile: "ABC-123.mp4",
				InPlace:    true,
			},
			wantPath: "/source/NewFolder/ABC-123.mp4",
		},
		{
			name: "in-place empty name with path fallback",
			plan: &OrganizePlan{
				Match:      models.FileMatchInfo{Path: "/source/old-name.mp4", Extension: ".mp4"},
				TargetDir:  "/source/NewFolder",
				TargetFile: "ABC-123.mp4",
				InPlace:    true,
			},
			wantPath: filepath.Join("/source/NewFolder", "old-name.mp4"),
		},
		{
			name: "not in-place",
			plan: &OrganizePlan{
				Match:      models.FileMatchInfo{Path: "/source/old-name.mp4", Name: "old-name.mp4", Extension: ".mp4"},
				TargetDir:  "/dest/ABC-123",
				TargetFile: "ABC-123.mp4",
				InPlace:    false,
			},
			wantPath: "/source/old-name.mp4",
			wantName: "old-name.mp4",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := o.subtitleFileInfo(tc.plan)
			assert.Equal(t, tc.wantPath, info.Path)
			if tc.wantName != "" {
				assert.Equal(t, tc.wantName, info.Name)
			}
		})
	}
}

func TestMetadataArtworkStrategy_Plan_EmptyNameWithPath(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{RenameFile: false}
	strategy := newMetadataArtworkStrategy(fs, cfg)

	match := models.FileMatchInfo{
		MovieID:   "ABC-123",
		Path:      "/source/ABC-123.mp4",
		Name:      "",
		Extension: ".mp4",
	}
	movie := &models.Movie{ID: "ABC-123"}

	plan, err := strategy.Plan(match, movie, "/dest", false)
	require.NoError(t, err)
	assert.Equal(t, "ABC-123.mp4", plan.TargetFile)
	assert.Equal(t, filepath.ToSlash("/source"), filepath.ToSlash(plan.TargetDir))
}

func TestJoinPathUNC_WindowsEmptyElem(t *testing.T) {
	result := joinPathUNC(`C:\base`, ``, `sub`)
	assert.Equal(t, `C:\base\sub`, result)
}

func TestPathDir_UNCShareRootProtection(t *testing.T) {
	result := pathDir(`\\server\share`)
	assert.Equal(t, `\\server\share`, result)
}
