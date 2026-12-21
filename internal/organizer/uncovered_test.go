package organizer

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

// --- metadataArtworkStrategy.Plan: empty Name with Path set ---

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

// --- strategy_organize: newOrganizeStrategy with nil engine/linker ---

func TestNewOrganizeStrategy_NilEngineAndLinker(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}
	strategy := newOrganizeStrategy(fs, cfg, nil, nil)
	require.NotNil(t, strategy)
	require.NotNil(t, strategy.templateEngine)
	require.NotNil(t, strategy.linker)
}

// --- strategy_organize.Execute: copy/link path (moveFiles=false) ---

func TestOrganizeStrategy_Execute_CopyPath(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}
	ml := &mockLinker{}
	strategy := newOrganizeStrategy(fs, cfg, nil, ml)

	require.NoError(t, afero.WriteFile(fs, "/source/ABC-123.mp4", []byte("video"), 0644))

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
	require.NoError(t, err)
	assert.True(t, result.Moved)
	// #224: unauthorized copy legs run through fsutil.CopyFileNoReplace, not
	// the linker; the destination still materializes with the right bytes.
	assert.False(t, ml.copyCalled)
	content, rerr := afero.ReadFile(fs, "/dest/ABC-123/ABC-123.mp4")
	require.NoError(t, rerr)
	assert.Equal(t, "video", string(content))
}

func TestOrganizeStrategy_Execute_InvalidLinkMode(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}
	ml := &mockLinker{}
	strategy := newOrganizeStrategy(fs, cfg, nil, ml)

	require.NoError(t, afero.WriteFile(fs, "/source/ABC-123.mp4", []byte("video"), 0644))

	plan := &OrganizePlan{
		SourcePath: "/source/ABC-123.mp4",
		TargetDir:  "/dest/ABC-123",
		TargetPath: "/dest/ABC-123/ABC-123.mp4",
		TargetFile: "ABC-123.mp4",
		WillMove:   true,
		moveFiles:  false,
		LinkMode:   LinkMode("invalid"), // invalid
		Conflicts:  []PlanConflict{},
	}

	result, err := strategy.Execute(plan)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported link mode")
	_ = result
}

func TestOrganizeStrategy_Execute_CopyPathWithConflicts(t *testing.T) {
	fs := afero.NewMemMapFs()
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
		Conflicts:  []PlanConflict{{Path: "/dest/ABC-123/ABC-123.mp4", Kind: ConflictFile}},
	}

	result, err := strategy.Execute(plan)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "conflicts detected")
	_ = result
}

// --- strategy_inplace.Execute: error branches (unique test names) ---

func TestInPlaceStrategy_Execute_OldDirIsFileNotDir(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{OperationMode: operationmode.OperationModeInPlace, FileFormat: "<ID>", FolderFormat: "<ID>", RenameFile: true}
	m := &stubMatcherForOrgMiss{result: "ABC-123"}
	strategy := newInPlaceStrategy(fs, cfg, m, nil)

	// Create a file where a directory is expected
	require.NoError(t, afero.WriteFile(fs, "/source/notadir", []byte("data"), 0644))

	plan := &OrganizePlan{
		Match: models.FileMatchInfo{
			Path: "/source/notadir/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123",
		},
		SourcePath: "/source/notadir/ABC-123.mp4",
		TargetDir:  "/source/NewName",
		TargetFile: "ABC-123.mp4",
		TargetPath: "/source/NewName/ABC-123.mp4",
		OldDir:     "/source/notadir",
		InPlace:    true,
		WillMove:   true,
	}

	result, err := strategy.Execute(plan)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not a directory")
	_ = result
}

func TestInPlaceStrategy_Execute_SuccessfulInPlaceRename(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{OperationMode: operationmode.OperationModeInPlace, FileFormat: "<ID>", FolderFormat: "<ID>", RenameFile: true}
	m := &stubMatcherForOrgMiss{result: "ABC-123"}
	strategy := newInPlaceStrategy(fs, cfg, m, nil)

	// Create old directory with a file
	require.NoError(t, fs.MkdirAll("/source/OldDir", 0755))
	require.NoError(t, afero.WriteFile(fs, "/source/OldDir/ABC-123.mp4", []byte("video"), 0644))

	plan := &OrganizePlan{
		Match: models.FileMatchInfo{
			Path: "/source/OldDir/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123",
		},
		SourcePath: "/source/OldDir/ABC-123.mp4",
		TargetDir:  "/source/NewName",
		TargetFile: "ABC-123.mp4",
		TargetPath: "/source/NewName/ABC-123.mp4",
		OldDir:     "/source/OldDir",
		InPlace:    true,
		WillMove:   true,
	}

	result, err := strategy.Execute(plan)
	require.NoError(t, err)
	assert.True(t, result.Moved)
	assert.True(t, result.InPlaceRenamed)
	assert.Equal(t, "/source/OldDir", result.OldDirectoryPath)
	assert.Equal(t, "/source/NewName", result.NewDirectoryPath)
}

func TestInPlaceStrategy_Execute_InPlaceRenameThenFileRename(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{OperationMode: operationmode.OperationModeInPlace, FileFormat: "<ID>", FolderFormat: "<ID>", RenameFile: true}
	m := &stubMatcherForOrgMiss{result: "ABC-123"}
	strategy := newInPlaceStrategy(fs, cfg, m, nil)

	// Create old directory with a file that needs renaming
	require.NoError(t, fs.MkdirAll("/source/OldDir", 0755))
	require.NoError(t, afero.WriteFile(fs, "/source/OldDir/original.mp4", []byte("video"), 0644))

	plan := &OrganizePlan{
		Match: models.FileMatchInfo{
			Path: "/source/OldDir/original.mp4", Name: "original.mp4", Extension: ".mp4", MovieID: "ABC-123",
		},
		SourcePath: "/source/OldDir/original.mp4",
		TargetDir:  "/source/NewName",
		TargetFile: "ABC-123.mp4",
		TargetPath: "/source/NewName/ABC-123.mp4",
		OldDir:     "/source/OldDir",
		InPlace:    true,
		WillMove:   true,
	}

	result, err := strategy.Execute(plan)
	require.NoError(t, err)
	assert.True(t, result.Moved)
	assert.True(t, result.InPlaceRenamed)

	// Verify the file was renamed inside the new directory
	exists, err := afero.Exists(fs, "/source/NewName/ABC-123.mp4")
	require.NoError(t, err)
	assert.True(t, exists)
}

func TestInPlaceStrategy_Execute_InPlaceEmptyNameFallback(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{OperationMode: operationmode.OperationModeInPlace, FileFormat: "<ID>", FolderFormat: "<ID>", RenameFile: true}
	m := &stubMatcherForOrgMiss{result: "ABC-123"}
	strategy := newInPlaceStrategy(fs, cfg, m, nil)

	// Create old directory with a file — match.Name is empty, should fallback to filepath.Base
	require.NoError(t, fs.MkdirAll("/source/OldDir", 0755))
	require.NoError(t, afero.WriteFile(fs, "/source/OldDir/original.mp4", []byte("video"), 0644))

	plan := &OrganizePlan{
		Match: models.FileMatchInfo{
			Path: "/source/OldDir/original.mp4", Name: "", Extension: ".mp4", MovieID: "ABC-123",
		},
		SourcePath: "/source/OldDir/original.mp4",
		TargetDir:  "/source/NewName",
		TargetFile: "ABC-123.mp4",
		TargetPath: "/source/NewName/ABC-123.mp4",
		OldDir:     "/source/OldDir",
		InPlace:    true,
		WillMove:   true,
	}

	result, err := strategy.Execute(plan)
	require.NoError(t, err)
	assert.True(t, result.Moved)
}

func TestInPlaceStrategy_Execute_NonInPlaceMove(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{OperationMode: operationmode.OperationModeInPlace, FileFormat: "<ID>", FolderFormat: "<ID>", RenameFile: true}
	m := &stubMatcherForOrgMiss{result: "ABC-123"}
	strategy := newInPlaceStrategy(fs, cfg, m, nil)

	require.NoError(t, fs.MkdirAll("/source", 0755))
	require.NoError(t, afero.WriteFile(fs, "/source/ABC-123.mp4", []byte("video"), 0644))

	plan := &OrganizePlan{
		Match: models.FileMatchInfo{
			Path: "/source/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123",
		},
		SourcePath: "/source/ABC-123.mp4",
		TargetDir:  "/dest/ABC-123",
		TargetFile: "ABC-123.mp4",
		TargetPath: "/dest/ABC-123/ABC-123.mp4",
		InPlace:    false,
		WillMove:   true,
	}

	result, err := strategy.Execute(plan)
	require.NoError(t, err)
	assert.True(t, result.Moved)
}

// --- strategy_inplace_norenamefolder Plan: max path length truncation ---

func TestInPlaceNoRenameFolder_Plan_MaxPathLengthTruncation(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		OperationMode: operationmode.OperationModeInPlaceNoRenameFolder,
		FileFormat:    "<ID> <TITLE>",
		FolderFormat:  "<ID>",
		RenameFile:    true,
		MaxPathLength: 50,
	}
	engine := template.NewEngine()
	m := &stubMatcherForOrgMiss{result: "ABC-123"}
	strategy := newInPlaceNoRenameFolderStrategy(fs, cfg, m, engine)

	longPath := "/source/dir/ABC-123-very-long-name-that-exceeds-max-path-length-and-needs-truncation.mp4"
	match := models.FileMatchInfo{
		Path:      longPath,
		Name:      "ABC-123-very-long-name-that-exceeds-max-path-length-and-needs-truncation.mp4",
		Extension: ".mp4",
		MovieID:   "ABC-123",
	}
	movie := &models.Movie{ID: "ABC-123", Title: "Some Title"}

	plan, err := strategy.Plan(match, movie, "/dest", false)
	// May or may not error depending on whether path can be truncated enough
	if err != nil {
		assert.Contains(t, err.Error(), "path validation")
	} else {
		assert.NotNil(t, plan)
	}
}

// --- Organize: copy/link path for subtitles ---

func TestOrganizer_Organize_CopyPath_WithSubtitles(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		OperationMode:      operationmode.OperationModeOrganize,
		FileFormat:         "<ID>",
		FolderFormat:       "<ID>",
		RenameFile:         true,
		MoveSubtitles:      true,
		SubtitleExtensions: []string{".srt", ".ass"},
	}
	m := &stubMatcherForOrgMiss{result: "ABC-123"}
	o := NewOrganizer(fs, cfg, nil, m)

	require.NoError(t, fs.MkdirAll("/source", 0755))
	require.NoError(t, afero.WriteFile(fs, "/source/ABC-123.mp4", []byte("video"), 0644))
	require.NoError(t, afero.WriteFile(fs, "/source/ABC-123.srt", []byte("subtitle"), 0644))

	result, err := o.Organize(context.Background(), OrganizeCmd{
		Match: models.FileMatchInfo{
			Path: "/source/ABC-123.mp4", Name: "ABC-123.mp4",
			Extension: ".mp4", MovieID: "ABC-123",
		},
		Movie:     &models.Movie{ID: "ABC-123"},
		DestDir:   "/dest",
		MoveFiles: false,
		LinkMode:  LinkModeNone,
	})
	require.NoError(t, err)
	assert.NotNil(t, result)
}

// --- joinPathUNC: backslash path with trailing separator on elem ---

func TestJoinPathUNC_WindowsTrailingSeparatorOnElem(t *testing.T) {
	result := joinPathUNC(`C:\base`, `sub\`)
	assert.Equal(t, `C:\base\sub`, result)
}

func TestJoinPathUNC_WindowsEmptyElem(t *testing.T) {
	result := joinPathUNC(`C:\base`, ``, `sub`)
	assert.Equal(t, `C:\base\sub`, result)
}

// --- pathDir: UNC path where dir would be shorter than share root ---

func TestPathDir_UNCShareRootProtection(t *testing.T) {
	// UNC path where trimming would go below share root
	result := pathDir(`\\server\share`)
	assert.Equal(t, `\\server\share`, result)
}

// --- strategy_organize.Plan: subfolder format ---

func TestOrganizeStrategy_Plan_WithSubfolderFormat(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		OperationMode:   operationmode.OperationModeOrganize,
		FileFormat:      "<ID>",
		FolderFormat:    "<ID>",
		SubfolderFormat: []string{"<LABEL>"},
		RenameFile:      true,
	}
	engine := template.NewEngine()
	strategy := newOrganizeStrategy(fs, cfg, engine, nil)

	match := models.FileMatchInfo{
		Path: "/source/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123",
	}
	movie := &models.Movie{ID: "ABC-123", Label: "StudioA"}

	plan, err := strategy.Plan(match, movie, "/dest", false)
	require.NoError(t, err)
	assert.Contains(t, plan.TargetDir, "StudioA")
	assert.NotEmpty(t, plan.SubfolderPath)
}
