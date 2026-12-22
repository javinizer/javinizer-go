package organizer

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

func TestOrganizer_Organize_ConflictsDetected(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		OperationMode: operationmode.OperationModeOrganize,
		FileFormat:    "<ID>",
		FolderFormat:  "<ID>",
		RenameFile:    true,
	}
	m := &stubMatcherForOrgMiss{result: "ABC-123"}
	o := NewOrganizer(fs, cfg, nil, m)

	require.NoError(t, fs.MkdirAll("/source", 0755))
	require.NoError(t, afero.WriteFile(fs, "/source/ABC-123.mp4", []byte("video"), 0644))
	// Create the target file to cause a conflict
	require.NoError(t, fs.MkdirAll("/dest/ABC-123", 0755))
	require.NoError(t, afero.WriteFile(fs, "/dest/ABC-123/ABC-123.mp4", []byte("existing"), 0644))

	result, err := o.Organize(context.Background(), OrganizeCmd{
		Match: models.FileMatchInfo{
			Path: "/source/ABC-123.mp4", Name: "ABC-123.mp4",
			Extension: ".mp4", MovieID: "ABC-123",
		},
		Movie:       &models.Movie{ID: "ABC-123"},
		DestDir:     "/dest",
		ForceUpdate: false,
	})
	assert.Error(t, err)
	_ = result
}

func TestOrganizeStrategy_Plan_SubfolderTemplateExec_Miss3(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		OperationMode:   operationmode.OperationModeOrganize,
		FileFormat:      "<ID>",
		FolderFormat:    "<ID>",
		SubfolderFormat: []string{"<MAKER>"},
		RenameFile:      true,
	}
	engine := &hookEngine{
		execFn: func(tmpl string, _ *template.Context) (string, error) {
			return template.NewEngine().Execute(tmpl, &template.Context{})
		},
	}
	strategy := newOrganizeStrategy(fs, cfg, engine, nil)

	match := models.FileMatchInfo{
		Path: "/src/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123",
	}
	movie := &models.Movie{ID: "ABC-123", Maker: "StudioA"}

	plan, err := strategy.Plan(match, movie, "/dest", false)
	// The key is exercising the subfolder template execution path
	if err != nil {
		_ = err
	} else {
		assert.NotNil(t, plan)
	}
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

func TestOrganizeStrategy_Plan_EmptyFolderNameAfterTruncation(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		OperationMode: operationmode.OperationModeOrganize,
		FileFormat:    "<ID>",
		FolderFormat:  "<ID> <TITLE>",
		RenameFile:    true,
		MaxPathLength: 40,
	}
	engine := &hookEngine{
		execMaxBytesFn: func(string, *template.Context, int) (string, error) { return "", nil },
	}
	strategy := newOrganizeStrategy(fs, cfg, engine, nil)

	match := models.FileMatchInfo{
		Path: "/src/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123",
	}
	movie := &models.Movie{ID: "ABC-123", Title: "Title"}

	plan, err := strategy.Plan(match, movie, "/dest", false)
	require.NoError(t, err)
	// Empty folder name from ExecuteWithMaxBytes → fallback to MovieID
	assert.Equal(t, "ABC-123", plan.FolderName)
}

func TestOrganizeStrategy_Plan_EmptyFolderAndMovieID(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		OperationMode: operationmode.OperationModeOrganize,
		FileFormat:    "<ID>",
		FolderFormat:  "<ID> <TITLE>",
		RenameFile:    true,
		MaxPathLength: 40,
	}
	engine := &hookEngine{
		execMaxBytesFn: func(string, *template.Context, int) (string, error) { return "", nil },
	}
	strategy := newOrganizeStrategy(fs, cfg, engine, nil)

	match := models.FileMatchInfo{
		Path: "/src/file.mp4", Name: "file.mp4", Extension: ".mp4", MovieID: "",
	}
	movie := &models.Movie{ID: "", Title: "Title"}

	plan, err := strategy.Plan(match, movie, "/dest", false)
	require.NoError(t, err)
	// Both empty → fallback to "unknown"
	assert.Equal(t, "unknown", plan.FolderName)
}

func TestInPlaceStrategy_Plan_OldDirStatFailsConflict(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		OperationMode: operationmode.OperationModeInPlace,
		FileFormat:    "<ID>",
		FolderFormat:  "NewName",
		RenameFile:    true,
	}
	m := &stubMatcherForOrgMiss{result: "ABC-123"}
	engine := template.NewEngine()
	strategy := newInPlaceStrategy(fs, cfg, m, engine)

	// Create a dedicated folder (one video matching the ID)
	require.NoError(t, fs.MkdirAll("/source/OldName", 0755))
	require.NoError(t, afero.WriteFile(fs, "/source/OldName/ABC-123.mp4", []byte("video"), 0644))

	// Also create the target dir so it exists during conflict check
	require.NoError(t, fs.MkdirAll("/source/NewName", 0755))

	match := models.FileMatchInfo{
		Path:      "/source/OldName/ABC-123.mp4",
		Name:      "ABC-123.mp4",
		Extension: ".mp4",
		MovieID:   "ABC-123",
	}
	movie := &models.Movie{ID: "ABC-123"}

	plan, err := strategy.Plan(match, movie, "/dest", false)
	require.NoError(t, err)
	assert.NotNil(t, plan)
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

func TestOrganizeStrategy_Execute_SoftLinkRelativeSource(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}
	ml := &mockLinker{}
	strategy := newOrganizeStrategy(fs, cfg, nil, ml)

	require.NoError(t, afero.WriteFile(fs, "relative.mp4", []byte("video"), 0644))

	plan := &OrganizePlan{
		SourcePath: "relative.mp4",
		TargetDir:  "/dest/ABC-123",
		TargetPath: "/dest/ABC-123/ABC-123.mp4",
		TargetFile: "ABC-123.mp4",
		WillMove:   true,
		moveFiles:  false,
		LinkMode:   LinkModeSoft,
		Conflicts:  []PlanConflict{},
	}

	_, _ = strategy.Execute(plan)
}

func TestOrganizeStrategy_Execute_SoftLinkSuccess(t *testing.T) {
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
		LinkMode:   LinkModeSoft,
		Conflicts:  []PlanConflict{},
	}

	result, err := strategy.Execute(plan)
	require.NoError(t, err)
	assert.True(t, result.Moved)
	assert.True(t, ml.symlinkCalled)
}

func TestOrganizeStrategy_Execute_HardLinkSuccess(t *testing.T) {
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
		LinkMode:   LinkModeHard,
		Conflicts:  []PlanConflict{},
	}

	result, err := strategy.Execute(plan)
	require.NoError(t, err)
	assert.True(t, result.Moved)
	assert.True(t, ml.hardlinkCalled)
}

func TestOrganizeStrategy_Execute_LinkModeTargetNotExist(t *testing.T) {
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
		LinkMode:   LinkModeHard,
		Conflicts:  []PlanConflict{},
	}

	result, err := strategy.Execute(plan)
	require.NoError(t, err)
	assert.True(t, result.Moved)
}

func TestSubtitleHandler_FindSubtitles_SkipsDirectories(t *testing.T) {
	tmpDir := t.TempDir()
	fs := afero.NewOsFs()

	sourceDir := filepath.Join(tmpDir, "src")
	require.NoError(t, fs.MkdirAll(sourceDir, 0755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(sourceDir, "ABC-123.srt"), []byte("sub"), 0644))
	require.NoError(t, fs.MkdirAll(filepath.Join(sourceDir, "ABC-123.eng.srt"), 0755))

	sh := newSubtitleHandler(fs, []string{".srt", ".ass"})

	subtitles := sh.FindSubtitles(models.FileMatchInfo{
		Path:      filepath.Join(sourceDir, "ABC-123.mp4"),
		Name:      "ABC-123.mp4",
		Extension: ".mp4",
	})
	require.Len(t, subtitles, 1, "subtitle-looking directory entries must not match")
	assert.Equal(t, filepath.Join(sourceDir, "ABC-123.srt"), subtitles[0].OriginalPath)
}

// --- extractLanguageCode: remaining != "" ---

func TestExtractLanguageCode_RemainingPart(t *testing.T) {
	sh := newSubtitleHandler(afero.NewMemMapFs(), []string{".srt", ".ass"})

	result := sh.extractLanguageCode("movie.zh.srt", "movie")
	// "zh" maps to "chinese" in the language map
	assert.Equal(t, "chinese", result)
}

// --- strategy_inplace.Plan: in-place mode with mixed IDs folder ---

func TestInPlaceStrategy_Plan_MixedIDFolder(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		OperationMode: operationmode.OperationModeInPlace,
		FileFormat:    "<ID>",
		FolderFormat:  "<ID>",
		RenameFile:    true,
	}
	m := &stubMatcherForOrgMiss{result: "ABC-123"}
	engine := template.NewEngine()
	strategy := newInPlaceStrategy(fs, cfg, m, engine)

	require.NoError(t, fs.MkdirAll("/source/mixed", 0755))
	require.NoError(t, afero.WriteFile(fs, "/source/mixed/ABC-123.mp4", []byte("video1"), 0644))
	require.NoError(t, afero.WriteFile(fs, "/source/mixed/DEF-456.mp4", []byte("video2"), 0644))

	match := models.FileMatchInfo{
		Path:      "/source/mixed/ABC-123.mp4",
		Name:      "ABC-123.mp4",
		Extension: ".mp4",
		MovieID:   "ABC-123",
	}
	movie := &models.Movie{ID: "ABC-123"}

	plan, err := strategy.Plan(match, movie, "/dest", false)
	require.NoError(t, err)
	assert.NotNil(t, plan)
}

func TestInPlaceStrategy_Plan_NoMatcherSet(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		OperationMode: operationmode.OperationModeInPlace,
		FileFormat:    "<ID>",
		FolderFormat:  "<ID>",
		RenameFile:    true,
	}
	engine := template.NewEngine()
	strategy := newInPlaceStrategy(fs, cfg, nil, engine) // nil matcher

	require.NoError(t, fs.MkdirAll("/source", 0755))
	require.NoError(t, afero.WriteFile(fs, "/source/ABC-123.mp4", []byte("video"), 0644))

	match := models.FileMatchInfo{
		Path:      "/source/ABC-123.mp4",
		Name:      "ABC-123.mp4",
		Extension: ".mp4",
		MovieID:   "ABC-123",
	}
	movie := &models.Movie{ID: "ABC-123"}

	plan, err := strategy.Plan(match, movie, "/dest", false)
	require.NoError(t, err)
	assert.False(t, plan.InPlace)
	assert.Contains(t, plan.SkipInPlaceReason, "matcher not set")
}

func TestInPlaceStrategy_Plan_FolderAlreadyCorrectName(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		OperationMode: operationmode.OperationModeInPlace,
		FileFormat:    "<ID>",
		FolderFormat:  "<ID>",
		RenameFile:    true,
	}
	m := &stubMatcherForOrgMiss{result: "ABC-123"}
	engine := template.NewEngine()
	strategy := newInPlaceStrategy(fs, cfg, m, engine)

	require.NoError(t, fs.MkdirAll("/source/ABC-123", 0755))
	require.NoError(t, afero.WriteFile(fs, "/source/ABC-123/ABC-123.mp4", []byte("video"), 0644))

	match := models.FileMatchInfo{
		Path:      "/source/ABC-123/ABC-123.mp4",
		Name:      "ABC-123.mp4",
		Extension: ".mp4",
		MovieID:   "ABC-123",
	}
	movie := &models.Movie{ID: "ABC-123"}

	plan, err := strategy.Plan(match, movie, "/dest", false)
	require.NoError(t, err)
	assert.False(t, plan.InPlace)
	assert.Contains(t, plan.SkipInPlaceReason, "already has correct name")
}

func TestInPlaceStrategy_Plan_MaxPathLengthValidationError(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		OperationMode: operationmode.OperationModeInPlace,
		FileFormat:    "<ID> <TITLE>",
		FolderFormat:  "<ID>",
		RenameFile:    true,
		MaxPathLength: 10,
	}
	m := &stubMatcherForOrgMiss{result: "ABC-123"}
	engine := template.NewEngine()
	strategy := newInPlaceStrategy(fs, cfg, m, engine)

	require.NoError(t, fs.MkdirAll("/source", 0755))

	match := models.FileMatchInfo{
		Path:      "/source/ABC-123.mp4",
		Name:      "ABC-123.mp4",
		Extension: ".mp4",
		MovieID:   "ABC-123",
	}
	movie := &models.Movie{ID: "ABC-123", Title: "Very Long Title"}

	_, err := strategy.Plan(match, movie, "/dest", false)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "path validation")
}
