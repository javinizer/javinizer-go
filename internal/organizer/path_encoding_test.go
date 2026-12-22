package organizer

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDetectPathEncodingInfo_EmptySource(t *testing.T) {
	info := DetectPathEncodingInfo("", "")
	assert.Equal(t, PathEncodingPOSIX, info.Encoding)
}

func TestDetectPathEncodingInfo_UNCPath(t *testing.T) {
	info := DetectPathEncodingInfo(`\\server\share\file.mp4`, `\\dest\share`)
	assert.Equal(t, PathEncodingUNC, info.Encoding)
	assert.Equal(t, `\\server\share\file.mp4`, info.OriginalSource)
	assert.Equal(t, `\\dest\share`, info.Destination)
}

func TestDetectPathEncodingInfo_WindowsLocalPath(t *testing.T) {
	info := DetectPathEncodingInfo(`C:\Users\test\file.mp4`, "")
	assert.Equal(t, PathEncodingWindows, info.Encoding)
}

func TestDetectPathEncodingInfo_POSIXPath(t *testing.T) {
	info := DetectPathEncodingInfo("/home/user/file.mp4", "")
	assert.Equal(t, PathEncodingPOSIX, info.Encoding)
}

func TestPrepareMatchPath_UNC(t *testing.T) {
	info := PathEncodingInfo{Encoding: PathEncodingUNC}
	result := info.PrepareMatchPath(`\\server\share\file.mp4`)
	assert.Equal(t, "//server/share/file.mp4", result)
}

func TestPrepareMatchPath_POSIX(t *testing.T) {
	info := PathEncodingInfo{Encoding: PathEncodingPOSIX}
	result := info.PrepareMatchPath("/home/user/file.mp4")
	assert.Equal(t, "/home/user/file.mp4", result)
}

func TestPrepareDestination_UNC(t *testing.T) {
	info := PathEncodingInfo{Encoding: PathEncodingUNC}
	result := info.PrepareDestination(`\\server\share\dest`)
	assert.Equal(t, "//server/share/dest", result)
}

func TestPrepareDestination_POSIX(t *testing.T) {
	info := PathEncodingInfo{Encoding: PathEncodingPOSIX}
	result := info.PrepareDestination("/home/user/dest")
	assert.Equal(t, "/home/user/dest", result)
}

func TestEncodePaths_POSIX(t *testing.T) {
	plan := &OrganizePlan{
		TargetPath:    "/dest/ABC-123/ABC-123.mp4",
		TargetDir:     "/dest/ABC-123",
		SourcePath:    "/source/ABC-123.mp4",
		SubfolderPath: "subfolder",
	}
	info := PathEncodingInfo{Encoding: PathEncodingPOSIX}
	encoded := plan.EncodePaths(info)
	assert.Equal(t, "/dest/ABC-123/ABC-123.mp4", encoded.TargetPath)
	assert.Equal(t, "/dest/ABC-123", encoded.TargetDir)
	assert.Equal(t, "/source/ABC-123.mp4", encoded.SourcePath)
	assert.Equal(t, "subfolder", encoded.SubfolderPath)
}

func TestEncodePaths_Windows(t *testing.T) {
	plan := &OrganizePlan{
		TargetPath:    "/dest/ABC-123/ABC-123.mp4",
		TargetDir:     "/dest/ABC-123",
		SourcePath:    "/source/ABC-123.mp4",
		SubfolderPath: "sub/folder",
	}
	info := PathEncodingInfo{Encoding: PathEncodingWindows}
	encoded := plan.EncodePaths(info)
	assert.Equal(t, `\dest\ABC-123\ABC-123.mp4`, encoded.TargetPath)
	assert.Equal(t, `\dest\ABC-123`, encoded.TargetDir)
	assert.Equal(t, `\source\ABC-123.mp4`, encoded.SourcePath)
	assert.Equal(t, `sub\folder`, encoded.SubfolderPath)
}

func TestEncodePaths_UNC(t *testing.T) {
	plan := &OrganizePlan{
		TargetPath:    "/share/ABC-123/ABC-123.mp4",
		TargetDir:     "/share/ABC-123",
		TargetFile:    "ABC-123.mp4",
		SourcePath:    "/share/original.mp4",
		SubfolderPath: "sub/folder",
		FolderName:    "ABC-123",
	}
	info := PathEncodingInfo{
		Encoding:       PathEncodingUNC,
		OriginalSource: `\\server\share\original.mp4`,
		Destination:    `\\server\output`,
	}
	encoded := plan.EncodePaths(info)
	assert.Equal(t, `\\server\share\original.mp4`, encoded.SourcePath)
	assert.Equal(t, `sub\folder`, encoded.SubfolderPath)
	assert.Contains(t, encoded.TargetPath, `\\server`)
}

func TestToPosixPath_POSIXPath(t *testing.T) {
	result := toPosixPath("/home/user/file.mp4")
	assert.Equal(t, "/home/user/file.mp4", result)
}

func TestJoinPath_POSIXBase(t *testing.T) {
	result := JoinPath("/base", "sub", "file.mp4")
	assert.Equal(t, filepath.Join("/base", "sub", "file.mp4"), result)
}

func TestJoinPath_EmptyBase(t *testing.T) {
	result := JoinPath("", "sub", "file.mp4")
	assert.Equal(t, filepath.Join("sub", "file.mp4"), result)
}

func TestPathDir_SingleComponent(t *testing.T) {
	assert.Equal(t, ".", pathDir("file.mp4"))
}

func TestPathDir_Empty(t *testing.T) {
	assert.Equal(t, ".", pathDir(""))
}

func TestPathDir_RootSlash(t *testing.T) {
	assert.Equal(t, "/", pathDir("/file.mp4"))
}

func TestPathDir_WindowsDriveRoot(t *testing.T) {
	assert.Equal(t, `C:\`, pathDir(`C:\file.mp4`))
}

func TestUncShareRoot_UNCPathServerOnly(t *testing.T) {
	result := uncShareRoot(`\\server`)
	assert.Equal(t, `\\server`, result)
}

func TestUncShareRoot_NonUNC(t *testing.T) {
	result := uncShareRoot(`/home/user`)
	assert.Equal(t, "", result)
}

func TestRebuildUNCTargetDir_RenameFolderInPlace(t *testing.T) {
	plan := &OrganizePlan{
		PreserveSourcePath: false,
		RenameFolder:       true,
		InPlace:            true,
		FolderName:         "NewFolder",
	}
	result := rebuildUNCTargetDir(plan, `\\server\share\OldFolder\file.mp4`, `\\server\output`)
	assert.Equal(t, `\\server\share\NewFolder`, result)
}

func TestRebuildUNCTargetDir_RenameFolderInPlaceEmptyFolderName(t *testing.T) {
	plan := &OrganizePlan{
		PreserveSourcePath: false,
		RenameFolder:       true,
		InPlace:            true,
		FolderName:         "",
	}
	result := rebuildUNCTargetDir(plan, `\\server\share\OldFolder\file.mp4`, `\\server\output`)
	assert.Equal(t, `\\server\share\OldFolder`, result)
}

func TestRebuildUNCTargetDir_EmptyDestination(t *testing.T) {
	plan := &OrganizePlan{
		PreserveSourcePath: false,
		RenameFolder:       false,
		FolderName:         "ABC-123",
	}
	result := rebuildUNCTargetDir(plan, `\\server\share\original.mp4`, "")
	assert.Contains(t, result, `\\server\share`)
	assert.Contains(t, result, "ABC-123")
}

func TestRebuildUNCTargetDir_NoFolderName(t *testing.T) {
	plan := &OrganizePlan{
		PreserveSourcePath: false,
		RenameFolder:       false,
		FolderName:         "",
	}
	result := rebuildUNCTargetDir(plan, `\\server\share\original.mp4`, `\\server\output`)
	assert.Equal(t, `\\server\output`, result)
}

func TestEncodePaths_UNCPrefersPlanSourcePathOverSharedOriginalSource(t *testing.T) {
	sharedInfo := PathEncodingInfo{
		Encoding:       PathEncodingUNC,
		OriginalSource: `\\server\share\dir1\IPX-123-pt1.mp4`,
		Destination:    "",
	}
	plan2 := &OrganizePlan{
		SourcePath:         `//server/share/dir2/IPX-123-pt2.mp4`,
		TargetFile:         "IPX-123-pt2.mp4",
		PreserveSourcePath: true,
	}

	encoded := plan2.EncodePaths(sharedInfo)
	assert.Equal(t, `\\server\share\dir2\IPX-123-pt2.mp4`, encoded.SourcePath)
	assert.Equal(t, `\\server\share\dir2`, encoded.TargetDir)
	assert.Equal(t, `\\server\share\dir2\IPX-123-pt2.mp4`, encoded.TargetPath)
}

type folderBudgetRecordingEngine struct {
	template.EngineInterface
	calls                 []string
	budgets               []int
	initialErr, budgetErr error
	budgetResult          *string
}

func (e *folderBudgetRecordingEngine) Execute(format string, ctx *template.Context) (string, error) {
	e.calls = append(e.calls, "execute:"+format)
	if e.initialErr != nil {
		return "", e.initialErr
	}
	return e.EngineInterface.Execute(format, ctx)
}
func (e *folderBudgetRecordingEngine) ExecuteWithMaxBytes(format string, ctx *template.Context, budget int) (string, error) {
	e.calls = append(e.calls, "budget:"+format)
	e.budgets = append(e.budgets, budget)
	if e.budgetErr != nil {
		return "", e.budgetErr
	}
	if e.budgetResult != nil {
		return *e.budgetResult, nil
	}
	return e.EngineInterface.ExecuteWithMaxBytes(format, ctx, budget)
}

func TestPathLengthRegression_SharedFolderBudgetStrategyBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		inplace, dedicated, organizeMode bool
		limit                            int
	}{
		{name: "organize nested UTF8", limit: 90},
		{name: "organize unlimited", limit: 0},
		{name: "organize negative", limit: -1},
		{name: "dedicated source parent", inplace: true, dedicated: true, limit: 90},
		{name: "mixed untouched", inplace: true, limit: 90},
		{name: "mixed organize destination", inplace: true, organizeMode: true, limit: 90},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			source := "/source/old/ABC-001.mp4"
			require.NoError(t, fs.MkdirAll(filepath.Dir(source), 0755))
			require.NoError(t, afero.WriteFile(fs, source, []byte("video"), 0644))
			if !tc.dedicated {
				require.NoError(t, afero.WriteFile(fs, "/source/old/XYZ-002.mp4", []byte("video"), 0644))
			}
			m, err := matcher.NewMatcher(&matcher.Config{})
			require.NoError(t, err)
			cfg := &Config{FolderFormat: "<TITLE>", MaxPathLength: tc.limit, OperationMode: operationmode.OperationModeOrganize, SubfolderFormat: []string{"映", "画", "***"}}
			engine := &folderBudgetRecordingEngine{EngineInterface: template.NewEngine()}
			var strategy OperationStrategy = newOrganizeStrategy(fs, cfg, engine, nil)
			base := filepath.Join("/dest", "映/画")
			if tc.inplace {
				cfg.OperationMode = operationmode.OperationModeInPlace
				if tc.organizeMode {
					cfg.OperationMode = operationmode.OperationModeOrganize
				}
				strategy = newInPlaceStrategy(fs, cfg, m, engine)
				base = "/source"
				if tc.organizeMode && !tc.dedicated {
					base = "/dest"
				}
			}
			plan, err := strategy.Plan(models.FileMatchInfo{Path: source, Name: "ABC-001.mp4", MovieID: "ABC-001"}, &models.Movie{ID: "ABC-001", Title: strings.Repeat("日本語", 40)}, "/dest", false)
			require.NoError(t, err)
			require.Equal(t, "execute:<TITLE>", engine.calls[0])
			if tc.limit <= 0 || (tc.inplace && !tc.dedicated && !tc.organizeMode) {
				require.Empty(t, engine.budgets)
				if tc.inplace {
					require.Equal(t, filepath.Clean(source), plan.TargetPath)
				}
			} else {
				require.Equal(t, []int{tc.limit - (len(filepath.Join(base, "X", "ABC-001.mp4")) - 1)}, engine.budgets)
				require.LessOrEqual(t, len(plan.TargetPath), tc.limit)
				require.True(t, utf8.ValidString(plan.FolderName))
				require.Equal(t, filepath.Clean(base), filepath.Dir(plan.TargetDir))
			}
		})
	}
}

func TestPathLengthRegression_SharedBudgetErrorsKeepStrategyWording(t *testing.T) {
	for _, inplace := range []bool{false, true} {
		t.Run(fmt.Sprint(inplace), func(t *testing.T) {
			fs := afero.NewMemMapFs()
			cfg := &Config{FolderFormat: "<TITLE>", MaxPathLength: 12, OperationMode: operationmode.OperationModeOrganize}
			engine := &folderBudgetRecordingEngine{EngineInterface: template.NewEngine()}
			var strategy OperationStrategy = newOrganizeStrategy(fs, cfg, engine, nil)
			want := "path validation failed: destination directory and filename overhead (12 bytes) already exceeds max_path_length (12); reduce the destination path or increase max_path_length"
			if inplace {
				strategy = newInPlaceStrategy(fs, cfg, nil, engine)
				want = "path validation failed: directory and filename overhead (12 bytes) already exceeds max_path_length (12); reduce the path or increase max_path_length"
			}
			match := models.FileMatchInfo{Path: "/source/a.mp4", Name: "a.mp4"}
			_, err := strategy.Plan(match, &models.Movie{Title: "title"}, "/dest", false)
			require.EqualError(t, err, want)
			require.Equal(t, []string{"execute:<TITLE>"}, engine.calls)
			sentinel := errors.New("initial failure")
			engine.initialErr = sentinel
			_, err = strategy.Plan(match, &models.Movie{}, "/dest", false)
			require.ErrorIs(t, err, sentinel)
			require.EqualError(t, err, "failed to generate folder name: initial failure")
			require.Empty(t, engine.budgets)
		})
	}
}

func TestPathLengthRegression_InplaceStrategy_LongDir(t *testing.T) {
	fs := afero.NewMemMapFs()
	engine := template.NewEngine()
	cfg := &Config{
		FolderFormat:      "<ID> - <TITLE>",
		FileFormat:        "<ID>.mp4",
		MaxTitleLength:    100,
		MaxPathLength:     240,
		OperationMode:     operationmode.OperationModeInPlace,
		RenameFile:        true,
		MediaFormatConfig: MediaFormatConfig{},
	}

	longSourceDir := "/very/long/source/directory/path/that/exceeds/the/max/path/length/limit/by/itself/when/combined/with/overhead/and/makes/the/total/exceed/two/hundred/and/forty/bytes/easily/so/that/folderMaxBytes/is/zero/and/then/some/more/path/components/just/to/be/sure"
	sourceFile := longSourceDir + "/ABC-001.mp4"
	_ = fs.MkdirAll(longSourceDir, 0755)
	_ = afero.WriteFile(fs, sourceFile, []byte("test"), 0644)

	match := models.FileMatchInfo{Path: sourceFile, MovieID: "ABC-001", Name: "ABC-001.mp4"}
	movie := &models.Movie{ID: "ABC-001", Title: "Test Movie Title"}

	strategy := newInPlaceStrategy(fs, cfg, nil, engine)
	_, err := strategy.Plan(match, movie, "/dest", false)

	require.Error(t, err, "should error when path exceeds max_path_length")
	assert.Contains(t, err.Error(), "path validation failed", "error should mention path validation")
}

func TestPathLengthRegression_InplaceNoRenameFolder_LongPath(t *testing.T) {
	fs := afero.NewMemMapFs()
	engine := template.NewEngine()
	cfg := &Config{
		FolderFormat:      "<ID> - <TITLE>",
		FileFormat:        "<ID>.mp4",
		MaxTitleLength:    100,
		MaxPathLength:     10,
		OperationMode:     operationmode.OperationModeInPlaceNoRenameFolder,
		RenameFile:        true,
		MediaFormatConfig: MediaFormatConfig{},
	}

	sourceFile := "/source/ABC-001-very-long-filename-that-exceeds-the-limit.mp4"
	_ = fs.MkdirAll("/source", 0755)
	_ = afero.WriteFile(fs, sourceFile, []byte("test"), 0644)

	match := models.FileMatchInfo{Path: sourceFile, MovieID: "ABC-001", Name: "ABC-001-very-long-filename-that-exceeds-the-limit.mp4"}
	movie := &models.Movie{ID: "ABC-001", Title: "Test Movie Title"}

	strategy := newInPlaceNoRenameFolderStrategy(fs, cfg, nil, engine)
	plan, err := strategy.Plan(match, movie, "/dest", false)
	if err != nil {
		assert.Contains(t, err.Error(), "path validation failed", "error should mention path validation")
	} else {
		assert.LessOrEqual(t, len(plan.TargetPath), 10, "path should be truncated to fit within max_path_length")
	}
}

func TestStagingPathBudgetIsLocalAndSigned(t *testing.T) {
	for _, tc := range []struct {
		name, staged, final string
		max, want           int
		mode                operationmode.OperationMode
		nilConfig           bool
	}{
		{name: "longer stage", staged: "long-private-stage", final: "out", max: 100, want: 115, mode: operationmode.OperationModeInPlaceNoRenameFolder},
		{name: "shorter stage", staged: "tmp", final: "long-final-folder", max: 100, want: 86, mode: operationmode.OperationModeInPlaceNoRenameFolder},
		{name: "nonpositive guard", staged: "a", final: "very-long-final-folder", max: 1, want: 1, mode: operationmode.OperationModeInPlaceNoRenameFolder},
		{name: "ordinary command", staged: "stage", max: 100, want: 100, mode: operationmode.OperationModeInPlaceNoRenameFolder},
		{name: "disabled limit", staged: "stage", final: "out", max: 0, want: 0, mode: operationmode.OperationModeInPlaceNoRenameFolder},
		{name: "other strategy", staged: "stage", final: "out", max: 100, want: 100, mode: operationmode.OperationModeOrganize},
		{name: "nil config", staged: "stage", final: "out", nilConfig: true, mode: operationmode.OperationModeInPlaceNoRenameFolder},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{MaxPathLength: tc.max}
			org := &Organizer{config: cfg}
			if tc.nilConfig {
				org.config = nil
			}
			actual := org.withStagingPathBudget(OrganizeCmd{Match: models.FileMatchInfo{Path: filepath.Join(tc.staged, "movie.mkv")}, StagingFinalDir: tc.final, OperationMode: tc.mode})
			if tc.nilConfig {
				require.Same(t, org, actual)
				return
			}
			require.Equal(t, tc.want, actual.config.MaxPathLength)
			require.Equal(t, tc.max, cfg.MaxPathLength, "shared configuration must remain immutable")
		})
	}
}

type renderPolicyRecordingEngine struct {
	template.EngineInterface
	contexts []*template.Context
}

func (e *renderPolicyRecordingEngine) Execute(format string, ctx *template.Context) (string, error) {
	e.contexts = append(e.contexts, ctx.Clone())
	return e.EngineInterface.Execute(format, ctx)
}

func TestOrganizerTemplateRenderPolicyKeepsTruncationAndMultipartLocal(t *testing.T) {
	movie := &models.Movie{
		ID: "MOVIE-123", Title: "ABCDEFGHIJKLM", OriginalTitle: "NOPQRSTUVWXYZ", OriginalFileName: "source.mkv",
		Translations: []models.MovieTranslation{{Language: "en", Title: "abcdefghijklm", OriginalTitle: "nopqrstuvwxyz"}},
	}
	before := movie.Clone()
	cfg := &Config{RenameFile: true, FileFormat: "<TITLE><PARTSUFFIX>", FolderFormat: "<ID>", MaxTitleLength: 8}
	match := models.FileMatchInfo{MovieID: "MATCH-123", Name: "source-pt2.mkv", Extension: ".mkv", PartNumber: 2, PartSuffix: "-pt2", IsMultiPart: true}
	engine := &renderPolicyRecordingEngine{EngineInterface: template.NewEngine()}
	pc := buildPlanContext(cfg, engine, movie, match)
	require.NoError(t, pc.Err)
	base := resolveBaseFileName(cfg, engine, movie, match)
	require.Len(t, engine.contexts, 3)
	baseCtx := engine.contexts[2]
	for _, ctx := range []*template.Context{pc.Ctx, baseCtx} {
		require.Equal(t, "ABCDE...", ctx.Title)
		require.Equal(t, "NOPQR...", ctx.OriginalTitle)
		require.Equal(t, "abcde...", ctx.Translations["en"].Title)
		require.Equal(t, "nopqr...", ctx.Translations["en"].OriginalTitle)
		require.Equal(t, "source.mkv", ctx.OriginalFilename)
		require.Empty(t, ctx.VideoFilePath)
	}
	require.Equal(t, 2, pc.Ctx.PartNumber)
	require.Equal(t, "-pt2", pc.Ctx.PartSuffix)
	require.True(t, pc.Ctx.IsMultiPart)
	require.Zero(t, baseCtx.PartNumber)
	require.Empty(t, baseCtx.PartSuffix)
	require.False(t, baseCtx.IsMultiPart)
	require.Equal(t, "ABCDE...-pt2.mkv", pc.FileName)
	require.Equal(t, "ABCDE", base, "base name omits multipart suffix and retains filename sanitization")
	require.Equal(t, before, movie)
}
