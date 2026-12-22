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
	for _, tc := range []struct {
		in      string
		want    LinkMode
		wantErr bool
	}{{"hard", LinkModeHard, false}, {" SOFT ", LinkModeSoft, false}, {"", LinkModeNone, false}, {"invalid", "", true}} {
		got, err := ParseLinkMode(tc.in)
		if tc.wantErr {
			require.Error(t, err, tc.in)
			continue
		}
		require.NoError(t, err, tc.in)
		assert.Equal(t, tc.want, got, tc.in)
	}
}

func TestSymlinkDestinationAndClassification(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wrap      func(afero.Fs) afero.Fs
		auth      bool
		conflicts func(string) []PlanConflict
		wantErr   string
	}{
		{"authorized copy plainStatFs", func(fs afero.Fs) afero.Fs { return plainStatFs{Fs: fs} }, true, func(string) []PlanConflict { return []PlanConflict{} }, "regular file"},
		{"copy with plan conflict", func(fs afero.Fs) afero.Fs { return fs }, false, func(dst string) []PlanConflict { return []PlanConflict{{Path: dst, Kind: ConflictSymlink}} }, "conflicts detected"},
		{"copy forced lstat fallback", func(fs afero.Fs) afero.Fs { return newForceStatFallbackFS(fs) }, false, func(string) []PlanConflict { return []PlanConflict{} }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs, src, dst, _ := seedSymlinkPair(t)
			plan := mkOrgPlan("V", src, dst, LinkModeNone, false, tc.auth)
			plan.Conflicts = tc.conflicts(dst)
			_, err := newOrganizeStrategy(tc.wrap(fs), stdCfg(""), nil, &MemLinker{}).Execute(plan)
			require.Error(t, err)
			if tc.wantErr != "" {
				assert.Contains(t, err.Error(), tc.wantErr)
			}
			assertSymlink(t, dst)
		})
	}

	t.Run("classify live symlink via plainStatFs fallback", func(t *testing.T) {
		fs, src, dst, _ := seedSymlinkPair(t)
		wrapped := plainStatFs{Fs: fs}
		conflicts := checkTargetConflict(wrapped, src, dst, false, true)
		require.Len(t, conflicts, 1)
		assert.Equal(t, ConflictSymlink, conflicts[0].Kind)
		c := classifyExistingDestination(wrapped, src, dst)
		require.NotNil(t, c.Conflict)
		assert.Equal(t, ConflictSymlink, c.Conflict.Kind)
	})

	t.Run("in-place detects symlink target dir", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "mixed", "ABC.mp4")
		seedOS(t, map[string]string{src: "v"})
		require.NoError(t, os.Symlink(filepath.Join(dir, "whatever.mp4"), filepath.Join(dir, "ABC")))
		plan, err := newInPlaceStrategy(afero.NewOsFs(), stdCfg(""), mustMatcher(t), nil).Plan(newMatch("ABC", src), &models.Movie{ID: "ABC"}, "", false)
		require.NoError(t, err)
		require.Len(t, plan.Conflicts, 1)
		assert.Equal(t, ConflictSymlink, plan.Conflicts[0].Kind)
	})
}

func TestConfigFromAppConfig_Organizer(t *testing.T) {
	assert.Nil(t, ConfigFromAppConfig(nil, nfo.NFONameConfig{}))
	cfg := &config.Config{Output: config.OutputConfig{
		Template:  config.OutputTemplateConfig{FolderFormat: "<ID>", FileFormat: "<ID>", ActressDelimiter: " - "},
		Operation: config.OutputOperationConfig{RenameFile: true, AllowRevert: true},
	}}
	res := ConfigFromAppConfig(cfg, nfo.NFONameConfigFromAppConfig(cfg))
	require.NotNil(t, res)
	assert.True(t, res.FolderFormat == "<ID>" && res.FileFormat == "<ID>" && res.RenameFile && res.AllowRevert)
}

func TestConflictKindsAndInspectErrors(t *testing.T) {
	assert.Equal(t, "file", PlanConflict{Kind: ConflictFile}.kindName())
	assert.Equal(t, "directory", PlanConflict{Kind: ConflictDirectory}.kindName())
	assert.Equal(t, "symlink", PlanConflict{Kind: ConflictSymlink}.kindName())
	assert.Equal(t, "unknown", PlanConflict{Kind: ConflictKind(255)}.kindName())

	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/out/dir-abc.mp4", 0o755))
	conflicts := checkTargetConflict(fs, "/in/x.mp4", "/out/dir-abc.mp4", false, true)
	require.Len(t, conflicts, 1)
	assert.Equal(t, ConflictDirectory, conflicts[0].Kind)

	require.NoError(t, fs.MkdirAll("/dest", 0o755))
	_, _, err := classifyAuthorizedDestination(newStatFailBaseFS(fs, "fail-me.mp4", errors.New("simulated stat failure")), "/src/a.mp4", "/dest/fail-me.mp4")
	assert.Error(t, err)

	for _, tc := range []struct {
		name string
		mode LinkMode
		err  error
	}{{"link", LinkModeHard, errors.New("simulated stat failure")}, {"copy", LinkModeNone, os.ErrPermission}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src, dst := filepath.Join(dir, "in", "fragile.mp4"), filepath.Join(dir, "out", "fragile.mp4")
			seedOS(t, map[string]string{src: "v", dst: "old"})
			_, err := newOrganizeStrategy(newStatFailBaseFS(afero.NewOsFs(), "fragile.mp4", tc.err), stdCfg(""), nil, &MemLinker{}).Execute(mkOrgPlan("L", src, dst, tc.mode, false, true))
			require.ErrorContains(t, err, "inspect")
		})
	}

	t.Run("authorized copy fifo rejected", func(t *testing.T) {
		dir := t.TempDir()
		src, dst := filepath.Join(dir, "in", "X.mp4"), filepath.Join(dir, "out", "X.mp4")
		seedOS(t, map[string]string{src: "v"})
		require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
		wrapper := &hookLinkReaderFS{
			hookLstaterFS: newHookLstaterFS(afero.NewOsFs(), &hookLstaterFS{lstat: func(b afero.Fs, name string) (os.FileInfo, bool, error) {
				if filepath.Clean(name) == filepath.Clean(dst) {
					return &fifoInfo{name: name}, false, nil
				}
				info, err := b.Stat(name)
				return info, false, err
			}}),
			readlink: func(afero.Fs, string) (string, error) { return "", os.ErrNotExist },
		}
		_, err := newOrganizeStrategy(wrapper, stdCfg(""), nil, &MemLinker{}).Execute(mkOrgPlan("X", src, dst, LinkModeNone, false, true))
		require.ErrorContains(t, err, "regular file")
	})

	t.Run("in-place same inode succeeds", func(t *testing.T) {
		dir := t.TempDir()
		oldDir := filepath.Join(dir, "mixed")
		src := filepath.Join(oldDir, "ABC.mp4")
		seedOS(t, map[string]string{src: "v"})
		require.NoError(t, os.Link(src, filepath.Join(oldDir, "ABC-n.mp4")))
		plan := &OrganizePlan{Match: newMatch("ABC", src), SourcePath: src, OldDir: oldDir, TargetDir: filepath.Join(dir, "ABC"), TargetFile: "ABC-n.mp4", TargetPath: filepath.Join(dir, "ABC", "ABC-n.mp4"), WillMove: true, InPlace: true, IsDedicated: true, Conflicts: []PlanConflict{}, overwriteAuthorized: true}
		_, err := newInPlaceStrategy(afero.NewOsFs(), stdCfg(""), nil, nil).Execute(plan)
		require.NoError(t, err)
	})
}

type fifoInfo struct{ name string }

func (v *fifoInfo) Name() string       { return v.name }
func (v *fifoInfo) Size() int64        { return 0 }
func (v *fifoInfo) Mode() os.FileMode  { return os.ModeNamedPipe }
func (v *fifoInfo) IsDir() bool        { return false }
func (v *fifoInfo) Sys() any           { return nil }
func (v *fifoInfo) ModTime() time.Time { return time.Unix(0, 0) }

type stubMatcherForOrgMiss struct{ result string }

func (s *stubMatcherForOrgMiss) MatchString(string) string                           { return s.result }
func (s *stubMatcherForOrgMiss) Match([]models.FileMatchInfo) []matcher.MatchResult  { return nil }
func (s *stubMatcherForOrgMiss) MatchFile(models.FileMatchInfo) *matcher.MatchResult { return nil }
func (s *stubMatcherForOrgMiss) ValidateMultipartInDirectory([]matcher.MatchResult) []matcher.MatchResult {
	return nil
}

func TestOrganizerPlanAndExecuteErrors(t *testing.T) {
	_, err := newOrganizeStrategy(afero.NewReadOnlyFs(afero.NewMemMapFs()), stdCfg(""), nil, &mockLinker{}).Execute(defaultOrganizePlan(LinkModeNone, false))
	require.ErrorContains(t, err, "failed to create directory")

	cfgMax := &Config{OperationMode: operationmode.OperationModeInPlaceNoRenameFolder, FileFormat: "<ID> <TITLE>", FolderFormat: "<ID>", RenameFile: true, MaxPathLength: 10}
	_, err = newInPlaceNoRenameFolderStrategy(afero.NewMemMapFs(), cfgMax, &stubMatcherForOrgMiss{result: "ABC-123"}, template.NewEngine()).Plan(newMatch("ABC-123", "/source/dir/ABC-123.mp4"), &models.Movie{ID: "ABC-123", Title: "Some Title"}, "/dest", false)
	require.ErrorContains(t, err, "path validation")

	_, err = newInPlaceNoRenameFolderStrategy(afero.NewMemMapFs(), stdCfg(operationmode.OperationModeInPlaceNoRenameFolder), nil, newErrEngine("template execution failed")).Plan(newMatch("ABC-123", "/src/ABC-123.mp4"), &models.Movie{ID: "ABC-123"}, "/dest", false)
	require.Error(t, err)

	cfgOrg := &Config{OperationMode: operationmode.OperationModeOrganize, FileFormat: "<ID>", FolderFormat: "<ID> <TITLE>", RenameFile: true, MaxPathLength: 40}
	_, err = newOrganizeStrategy(afero.NewMemMapFs(), cfgOrg, &hookEngine{execMaxBytesFn: func(string, *template.Context, int) (string, error) {
		return "", errors.New("ExecuteWithMaxBytes failed")
	}}, nil).Plan(newMatch("ABC-123", "/src/ABC-123.mp4"), &models.Movie{ID: "ABC-123", Title: "Some Title"}, "/dest", false)
	require.ErrorContains(t, err, "failed to generate folder name")

	pc := buildPlanContext(&Config{RenameFile: false, FolderFormat: "<ID>"}, template.NewEngine(), &models.Movie{ID: "ABC-123"}, models.FileMatchInfo{Path: "/source/ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123"})
	require.NoError(t, pc.Err)
	assert.Equal(t, "ABC-123.mp4", pc.FileName)

	fs := afero.NewMemMapFs()
	seedMem(t, fs, map[string]string{"/source/IPX-123.mp4": "source content", "/movies/IPX-123/IPX-123.mp4": "existing content"})
	org := newOrg(fs, operationmode.OperationModeOrganize, nil)
	plan, err := org.plan(newMatch("IPX-123", "/source/IPX-123.mp4"), testutil.NewMovieBuilder().WithID("IPX-123").Build(), "/movies", false, "")
	require.NoError(t, err)
	assert.NotEmpty(t, plan.Conflicts)
	_, err = org.execute(plan)
	require.ErrorContains(t, err, "conflicts detected")
	assertExists(t, fs, "/source/IPX-123.mp4", true)

	seedMem(t, fs, map[string]string{"/source/ABF-345.sd 5 (1).mkv": "content"})
	p1, err := org.plan(newMatch("ABF-345", "/source/ABF-345.sd 5 (1).mkv"), testutil.NewMovieBuilder().WithID("").WithTitle("Test").Build(), "/dest", false, "")
	require.NoError(t, err)
	assert.Equal(t, "ABF-345.mkv", p1.TargetFile)

	org2 := NewOrganizer(fs, &Config{FolderFormat: "<ID>", FileFormat: "<TITLE>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, nil, nil)
	p2, err := org2.plan(models.FileMatchInfo{Path: "/source/   ....mkv", Name: "   ....mkv", Extension: ".mkv"}, testutil.NewMovieBuilder().WithID("").WithTitle("").Build(), "/dest", false, "")
	require.NoError(t, err)
	assert.Equal(t, "file.mkv", p2.TargetFile)
}

func TestValidatePlanAndStrategyResolution(t *testing.T) {
	tmpDir := t.TempDir()
	org := NewOrganizer(afero.NewOsFs(), &Config{}, nil, nil)
	hasIssue := func(issues []string, sub string) bool {
		for _, s := range issues {
			if strings.Contains(s, sub) {
				return true
			}
		}
		return false
	}
	assert.True(t, hasIssue(org.validatePlan(&OrganizePlan{SourcePath: filepath.Join(tmpDir, "test.mp4"), TargetFile: "test.mp4", TargetPath: "/test.mp4"}), "target directory or filename is empty"))
	assert.True(t, hasIssue(org.validatePlan(&OrganizePlan{SourcePath: filepath.Join(tmpDir, "test.mp4"), TargetDir: tmpDir, TargetFile: "test.mp4", TargetPath: tmpDir + "//test.mp4"}), "target path contains double slashes"))

	o := NewOrganizer(afero.NewMemMapFs(), &Config{OperationMode: operationmode.OperationModeMetadataArtwork}, template.NewEngine(), mustMatcher(t))
	assert.NotNil(t, o.resolveStrategy())
	for _, st := range []strategyType{strategyInPlace, strategyInPlaceNoRenameFolder, strategyMetadataArtwork, strategyOrganize} {
		assert.NotNil(t, o.strategyFromType(st))
	}
}

func TestFinalObserveClaimAndExecutePlanGuards(t *testing.T) {
	target := t.TempDir() + "/movie.mp4"
	var absent *DuplicateTracker
	_, dup := absent.ObserveClaim(context.Background(), "source", target, true)
	assert.False(t, dup)
	tracker := NewDuplicateTracker(true)
	for _, pair := range [][2]string{{"", target}, {"  ", target}, {"source", " "}, {"first", target}} {
		owner, dup := tracker.ObserveClaim(context.Background(), pair[0], pair[1], true)
		assert.True(t, owner == "" && !dup)
	}

	org, fs := dupBatchFixture(t)
	res, err := org.ExecuteOrganizePlan(nil, true, LinkModeNone)
	assert.True(t, res == nil && err != nil && err.Error() == "organization plan is nil")

	plan := &OrganizePlan{SourcePath: "/in/B.mkv", TargetDir: "/dest/ABC-123", TargetFile: "ABC-123.mkv", TargetPath: "/dest/ABC-123/ABC-123.mkv", WillMove: true, Conflicts: []PlanConflict{{Path: "/dest/ABC-123/ABC-123.mkv", Kind: ConflictDuplicate}}}
	res, err = org.ExecuteOrganizePlan(plan, false, LinkModeNone)
	assert.Nil(t, res)
	require.ErrorContains(t, err, "organization validation failed")
	assert.Equal(t, LinkModeNone, plan.LinkMode)
	assertExists(t, fs, plan.TargetPath, false)
}

func TestReviewNamingSignatureAcrossExecutionStrategies(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind strategyType
		make func(*Config) OperationStrategy
	}{
		{"organize", strategyOrganize, func(c *Config) OperationStrategy { return &organizeStrategy{config: c} }},
		{"rename-in-place", strategyInPlace, func(c *Config) OperationStrategy { return &inPlaceStrategy{config: c} }},
		{"rename-file", strategyInPlaceNoRenameFolder, func(c *Config) OperationStrategy { return &inPlaceNoRenameFolderStrategy{config: c} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{FolderFormat: "<ID>", FileFormat: "<TITLE>", RenameFile: true}
			plan := &OrganizePlan{strategy: tc.kind, executeStrategy: tc.make(cfg)}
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
	cfg.AllowRevert, cfg.PosterFormat, cfg.MoveSubtitles = true, "different-artwork.jpg", true
	require.Equal(t, before, plan.ReviewNamingSignature())
	cfg.MaxTitleLength = 99
	require.NotEqual(t, before, plan.ReviewNamingSignature())
	cfg.MaxTitleLength, cfg.FileFormat = 0, "<id>"
	require.NotEqual(t, before, plan.ReviewNamingSignature())
}

func TestSubtitleFileInfoAndMetadataArtworkPlan(t *testing.T) {
	o := NewOrganizer(afero.NewMemMapFs(), &Config{OperationMode: operationmode.OperationModeOrganize}, nil, nil)
	for _, tc := range []struct {
		name     string
		plan     *OrganizePlan
		wantPath string
		wantName string
	}{
		{"in-place different filename", &OrganizePlan{Match: models.FileMatchInfo{Path: "/source/old-name.mp4", Name: "old-name.mp4", Extension: ".mp4"}, TargetDir: "/source/NewFolder", TargetFile: "ABC-123.mp4", InPlace: true}, filepath.Join("/source/NewFolder", "old-name.mp4"), ""},
		{"in-place same filename", &OrganizePlan{Match: models.FileMatchInfo{Path: "/source/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4"}, TargetPath: "/source/NewFolder/ABC-123.mp4", TargetDir: "/source/NewFolder", TargetFile: "ABC-123.mp4", InPlace: true}, "/source/NewFolder/ABC-123.mp4", ""},
		{"in-place empty name with path fallback", &OrganizePlan{Match: models.FileMatchInfo{Path: "/source/old-name.mp4", Extension: ".mp4"}, TargetDir: "/source/NewFolder", TargetFile: "ABC-123.mp4", InPlace: true}, filepath.Join("/source/NewFolder", "old-name.mp4"), ""},
		{"not in-place", &OrganizePlan{Match: models.FileMatchInfo{Path: "/source/old-name.mp4", Name: "old-name.mp4", Extension: ".mp4"}, TargetDir: "/dest/ABC-123", TargetFile: "ABC-123.mp4"}, "/source/old-name.mp4", "old-name.mp4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := o.subtitleFileInfo(tc.plan)
			assert.Equal(t, tc.wantPath, info.Path)
			if tc.wantName != "" {
				assert.Equal(t, tc.wantName, info.Name)
			}
		})
	}

	plan, err := newMetadataArtworkStrategy(afero.NewMemMapFs(), &Config{}).Plan(models.FileMatchInfo{MovieID: "ABC-123", Path: "/source/ABC-123.mp4", Extension: ".mp4"}, &models.Movie{ID: "ABC-123"}, "/dest", false)
	require.NoError(t, err)
	assert.True(t, plan.TargetFile == "ABC-123.mp4" && filepath.ToSlash(plan.TargetDir) == "/source")
}
