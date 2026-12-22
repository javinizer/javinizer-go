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
	}{
		{"hard", LinkModeHard, false},
		{" SOFT ", LinkModeSoft, false},
		{"", LinkModeNone, false},
		{"invalid", "", true},
	} {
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
	seedSymlinkCase := func(t *testing.T) (afero.Fs, string, string, string) {
		t.Helper()
		dir := t.TempDir()
		src, foreign, dst := filepath.Join(dir, "in", "V.mp4"), filepath.Join(dir, "foreign.mp4"), filepath.Join(dir, "out", "V.mp4")
		seedOS(t, map[string]string{src: "v", foreign: "foreign"})
		require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
		require.NoError(t, os.Symlink(foreign, dst))
		return afero.NewOsFs(), src, dst, dir
	}

	t.Run("authorized copy onto symlink refused via plainStatFs", func(t *testing.T) {
		fs, src, dst, _ := seedSymlinkCase(t)
		plan := &OrganizePlan{
			Match: newMatch("V", src), SourcePath: src, TargetDir: filepath.Dir(dst),
			TargetFile: "V.mp4", TargetPath: dst, WillMove: true, Conflicts: []PlanConflict{}, overwriteAuthorized: true,
		}
		_, err := newOrganizeStrategy(plainStatFs{Fs: fs}, stdCfg(""), nil, &MemLinker{}).Execute(plan)
		require.ErrorContains(t, err, "regular file")
		assertSymlink(t, dst)
	})

	t.Run("copy onto symlink refused with plan conflict", func(t *testing.T) {
		fs, src, dst, _ := seedSymlinkCase(t)
		plan := &OrganizePlan{
			Match: newMatch("V", src), SourcePath: src, TargetDir: filepath.Dir(dst),
			TargetFile: "V.mp4", TargetPath: dst, WillMove: true, Conflicts: []PlanConflict{{Path: dst, Kind: ConflictSymlink}},
		}
		_, err := newOrganizeStrategy(fs, stdCfg(""), nil, &MemLinker{}).Execute(plan)
		require.ErrorContains(t, err, "conflicts detected")
		assert.Contains(t, filepath.ToSlash(err.Error()), filepath.ToSlash(dst))
		assertSymlink(t, dst)
	})

	t.Run("copy onto symlink refused with forced lstat fallback", func(t *testing.T) {
		fs, src, dst, _ := seedSymlinkCase(t)
		plan := &OrganizePlan{
			Match: newMatch("V", src), SourcePath: src, TargetDir: filepath.Dir(dst),
			TargetFile: "V.mp4", TargetPath: dst, WillMove: true, Conflicts: []PlanConflict{},
		}
		_, err := newOrganizeStrategy(newForceStatFallbackFS(fs), stdCfg(""), nil, &MemLinker{}).Execute(plan)
		require.Error(t, err)
		assertSymlink(t, dst)
	})

	t.Run("classify live symlink via plainStatFs fallback", func(t *testing.T) {
		fs, src, dst, _ := seedSymlinkCase(t)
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
		plan, err := newInPlaceStrategy(afero.NewOsFs(), stdCfg(""), mustMatcher(t), nil).
			Plan(newMatch("ABC", src), &models.Movie{ID: "ABC"}, "", false)
		require.NoError(t, err)
		require.Len(t, plan.Conflicts, 1)
		assert.Equal(t, ConflictSymlink, plan.Conflicts[0].Kind)
	})
}

func TestConfigFromAppConfig_Organizer(t *testing.T) {
	assert.Nil(t, ConfigFromAppConfig(nil, nfo.NFONameConfig{}))
	cfg := &config.Config{
		Output: config.OutputConfig{
			Template:  config.OutputTemplateConfig{FolderFormat: "<ID>", FileFormat: "<ID>", ActressDelimiter: " - "},
			Operation: config.OutputOperationConfig{RenameFile: true, AllowRevert: true},
		},
	}
	res := ConfigFromAppConfig(cfg, nfo.NFONameConfigFromAppConfig(cfg))
	require.NotNil(t, res)
	assert.Equal(t, "<ID>", res.FolderFormat)
	assert.Equal(t, "<ID>", res.FileFormat)
	assert.True(t, res.RenameFile)
	assert.True(t, res.AllowRevert)
}

func TestConflictKindsAndInspectErrors(t *testing.T) {
	t.Run("kindName branches", func(t *testing.T) {
		assert.Equal(t, "file", PlanConflict{Kind: ConflictFile}.kindName())
		assert.Equal(t, "directory", PlanConflict{Kind: ConflictDirectory}.kindName())
		assert.Equal(t, "symlink", PlanConflict{Kind: ConflictSymlink}.kindName())
		assert.Equal(t, "unknown", PlanConflict{Kind: ConflictKind(255)}.kindName())
	})

	t.Run("dir at plan conflict", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, fs.MkdirAll("/out/dir-abc.mp4", 0o755))
		conflicts := checkTargetConflict(fs, "/in/x.mp4", "/out/dir-abc.mp4", false, true)
		require.Len(t, conflicts, 1)
		assert.Equal(t, ConflictDirectory, conflicts[0].Kind)
	})

	t.Run("classifyAuthorizedDestination error propagation", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, fs.MkdirAll("/dest", 0o755))
		_, _, err := classifyAuthorizedDestination(newStatFailBaseFS(fs, "fail-me.mp4", errors.New("simulated stat failure")), "/src/a.mp4", "/dest/fail-me.mp4")
		assert.Error(t, err)
	})

	t.Run("authorized link and copy inspect errors", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			mode LinkMode
			err  error
		}{
			{"link", LinkModeHard, errors.New("simulated stat failure")},
			{"copy", LinkModeNone, os.ErrPermission},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				src, dst := filepath.Join(dir, "in", "fragile.mp4"), filepath.Join(dir, "out", "fragile.mp4")
				seedOS(t, map[string]string{src: "v", dst: "old"})
				plan := &OrganizePlan{
					Match: newMatch("L", src), SourcePath: src, TargetDir: filepath.Dir(dst),
					TargetFile: "fragile.mp4", TargetPath: dst, WillMove: true,
					LinkMode: tc.mode, overwriteAuthorized: true, Conflicts: []PlanConflict{},
				}
				_, err := newOrganizeStrategy(newStatFailBaseFS(afero.NewOsFs(), "fragile.mp4", tc.err), stdCfg(""), nil, &MemLinker{}).Execute(plan)
				require.ErrorContains(t, err, "inspect")
			})
		}
	})

	t.Run("authorized copy fifo rejected", func(t *testing.T) {
		dir := t.TempDir()
		src, dst := filepath.Join(dir, "in", "X.mp4"), filepath.Join(dir, "out", "X.mp4")
		seedOS(t, map[string]string{src: "v"})
		require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
		wrapper := &hookLinkReaderFS{
			hookLstaterFS: newHookLstaterFS(afero.NewOsFs(), &hookLstaterFS{
				lstat: func(b afero.Fs, name string) (os.FileInfo, bool, error) {
					if filepath.Clean(name) == filepath.Clean(dst) {
						return &fifoInfo{name: name}, false, nil
					}
					info, err := b.Stat(name)
					return info, false, err
				},
			}),
			readlink: func(afero.Fs, string) (string, error) { return "", os.ErrNotExist },
		}
		plan := &OrganizePlan{
			Match: newMatch("X", src), SourcePath: src, TargetDir: filepath.Dir(dst),
			TargetFile: "X.mp4", TargetPath: dst, WillMove: true,
			LinkMode: LinkModeNone, overwriteAuthorized: true, Conflicts: []PlanConflict{},
		}
		_, err := newOrganizeStrategy(wrapper, stdCfg(""), nil, &MemLinker{}).Execute(plan)
		require.ErrorContains(t, err, "regular file")
	})

	t.Run("in-place same inode succeeds", func(t *testing.T) {
		dir := t.TempDir()
		oldDir := filepath.Join(dir, "mixed")
		src := filepath.Join(oldDir, "ABC.mp4")
		seedOS(t, map[string]string{src: "v"})
		require.NoError(t, os.Link(src, filepath.Join(oldDir, "ABC-n.mp4")))
		plan := &OrganizePlan{
			Match: newMatch("ABC", src), SourcePath: src, OldDir: oldDir,
			TargetDir: filepath.Join(dir, "ABC"), TargetFile: "ABC-n.mp4", TargetPath: filepath.Join(dir, "ABC", "ABC-n.mp4"),
			WillMove: true, InPlace: true, IsDedicated: true, Conflicts: []PlanConflict{}, overwriteAuthorized: true,
		}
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
	t.Run("copy path mkdir fails", func(t *testing.T) {
		_, err := newOrganizeStrategy(afero.NewReadOnlyFs(afero.NewMemMapFs()), stdCfg(""), nil, &mockLinker{}).
			Execute(defaultOrganizePlan(LinkModeNone, false))
		require.ErrorContains(t, err, "failed to create directory")
	})

	t.Run("in-place no-rename-folder max path length error", func(t *testing.T) {
		cfg := &Config{OperationMode: operationmode.OperationModeInPlaceNoRenameFolder, FileFormat: "<ID> <TITLE>", FolderFormat: "<ID>", RenameFile: true, MaxPathLength: 10}
		_, err := newInPlaceNoRenameFolderStrategy(afero.NewMemMapFs(), cfg, &stubMatcherForOrgMiss{result: "ABC-123"}, template.NewEngine()).
			Plan(newMatch("ABC-123", "/source/dir/ABC-123.mp4"), &models.Movie{ID: "ABC-123", Title: "Some Title"}, "/dest", false)
		require.ErrorContains(t, err, "path validation")
	})

	t.Run("in-place no-rename-folder buildPlanContext error", func(t *testing.T) {
		_, err := newInPlaceNoRenameFolderStrategy(afero.NewMemMapFs(), stdCfg(operationmode.OperationModeInPlaceNoRenameFolder), nil, newErrEngine("template execution failed")).
			Plan(newMatch("ABC-123", "/src/ABC-123.mp4"), &models.Movie{ID: "ABC-123"}, "/dest", false)
		require.Error(t, err)
	})

	t.Run("organize plan ExecuteWithMaxBytes error", func(t *testing.T) {
		cfg := &Config{OperationMode: operationmode.OperationModeOrganize, FileFormat: "<ID>", FolderFormat: "<ID> <TITLE>", RenameFile: true, MaxPathLength: 40}
		engine := &hookEngine{execMaxBytesFn: func(string, *template.Context, int) (string, error) {
			return "", errors.New("ExecuteWithMaxBytes failed")
		}}
		_, err := newOrganizeStrategy(afero.NewMemMapFs(), cfg, engine, nil).
			Plan(newMatch("ABC-123", "/src/ABC-123.mp4"), &models.Movie{ID: "ABC-123", Title: "Some Title"}, "/dest", false)
		require.ErrorContains(t, err, "failed to generate folder name")
	})

	t.Run("buildPlanContext no-rename empty name falls back to path", func(t *testing.T) {
		pc := buildPlanContext(&Config{RenameFile: false, FolderFormat: "<ID>"}, template.NewEngine(), &models.Movie{ID: "ABC-123"},
			models.FileMatchInfo{Path: "/source/ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123"})
		require.NoError(t, pc.Err)
		assert.Equal(t, "ABC-123.mp4", pc.FileName)
	})

	t.Run("move collision preserves source", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		seedMem(t, fs, map[string]string{"/source/IPX-123.mp4": "source content", "/movies/IPX-123/IPX-123.mp4": "existing content"})
		org := newOrg(fs, operationmode.OperationModeOrganize, nil)
		plan, err := org.plan(newMatch("IPX-123", "/source/IPX-123.mp4"), testutil.NewMovieBuilder().WithID("IPX-123").Build(), "/movies", false, "")
		require.NoError(t, err)
		assert.NotEmpty(t, plan.Conflicts)
		_, err = org.execute(plan)
		require.ErrorContains(t, err, "conflicts detected")
		assertExists(t, fs, "/source/IPX-123.mp4", true)
	})

	t.Run("empty filename fallbacks", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		seedMem(t, fs, map[string]string{"/source/ABF-345.sd 5 (1).mkv": "content"})
		org := newOrg(fs, operationmode.OperationModeOrganize, nil)
		p1, err := org.plan(newMatch("ABF-345", "/source/ABF-345.sd 5 (1).mkv"), testutil.NewMovieBuilder().WithID("").WithTitle("Test").Build(), "/dest", false, "")
		require.NoError(t, err)
		assert.Equal(t, "ABF-345.mkv", p1.TargetFile)

		org2 := NewOrganizer(fs, &Config{FolderFormat: "<ID>", FileFormat: "<TITLE>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, nil, nil)
		p2, err := org2.plan(models.FileMatchInfo{Path: "/source/   ....mkv", Name: "   ....mkv", Extension: ".mkv"}, testutil.NewMovieBuilder().WithID("").WithTitle("").Build(), "/dest", false, "")
		require.NoError(t, err)
		assert.Equal(t, "file.mkv", p2.TargetFile)
	})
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

	m := mustMatcher(t)
	o := NewOrganizer(afero.NewMemMapFs(), &Config{OperationMode: operationmode.OperationModeMetadataArtwork}, template.NewEngine(), m)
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
	for _, s := range []string{"", "  "} {
		owner, dup := tracker.ObserveClaim(context.Background(), s, target, true)
		assert.True(t, owner == "" && !dup)
	}
	owner, dup := tracker.ObserveClaim(context.Background(), "source", " ", true)
	assert.True(t, owner == "" && !dup)
	owner, dup = tracker.ObserveClaim(context.Background(), "first", target, true)
	assert.True(t, owner == "" && !dup)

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
	for _, tc := range []struct {
		name   string
		cfg    *Config
		engine template.EngineInterface
		match  models.FileMatchInfo
		movie  *models.Movie
		want   string
	}{
		{"no rename empty name with path fallback", &Config{}, template.NewEngine(), models.FileMatchInfo{Name: ".mp4", Extension: ".mp4", MovieID: "ABC-123", Path: "/input/ABC-123.mp4"}, &models.Movie{ID: "ABC-123"}, "ABC-123"},
		{"no rename empty name no path with movie ID", &Config{}, template.NewEngine(), models.FileMatchInfo{Name: ".mp4", Extension: ".mp4", MovieID: "ABC-123"}, &models.Movie{ID: "ABC-123"}, "ABC-123"},
		{"no rename all empty returns file", &Config{}, template.NewEngine(), models.FileMatchInfo{Name: ".mp4", Extension: ".mp4"}, &models.Movie{}, "file"},
		{"rename template fails fallback to name", &Config{RenameFile: true, FileFormat: "<ID>"}, newErrEngine("template execution failed"), models.FileMatchInfo{Name: "mymovie.mp4", Extension: ".mp4"}, &models.Movie{}, "mymovie"},
		{"rename template fails fallback to path", &Config{RenameFile: true, FileFormat: "<ID>"}, newErrEngine("template execution failed"), models.FileMatchInfo{Name: ".mp4", Extension: ".mp4", Path: "/input/mymovie.mp4"}, &models.Movie{}, "mymovie"},
		{"rename all empty returns file", &Config{RenameFile: true, FileFormat: "<ID>"}, newErrEngine("template execution failed"), models.FileMatchInfo{Name: ".mp4", Extension: ".mp4"}, &models.Movie{}, "file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, resolveBaseFileName(tc.cfg, tc.engine, tc.movie, tc.match))
		})
	}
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

	plan, err := newMetadataArtworkStrategy(afero.NewMemMapFs(), &Config{}).
		Plan(models.FileMatchInfo{MovieID: "ABC-123", Path: "/source/ABC-123.mp4", Extension: ".mp4"}, &models.Movie{ID: "ABC-123"}, "/dest", false)
	require.NoError(t, err)
	assert.Equal(t, "ABC-123.mp4", plan.TargetFile)
	assert.Equal(t, "/source", filepath.ToSlash(plan.TargetDir))
}
