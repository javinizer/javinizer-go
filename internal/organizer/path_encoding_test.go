package organizer

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPathEncodingHelpers(t *testing.T) {
	for _, tc := range []struct {
		src, dst string
		want     PathEncoding
	}{
		{"", "", PathEncodingPOSIX},
		{`\\server\share\file.mp4`, `\\dest\share`, PathEncodingUNC},
		{`C:\Users\test\file.mp4`, "", PathEncodingWindows},
		{"/home/user/file.mp4", "", PathEncodingPOSIX},
	} {
		info := DetectPathEncodingInfo(tc.src, tc.dst)
		assert.Equal(t, tc.want, info.Encoding)
		if tc.want == PathEncodingUNC {
			assert.True(t, info.OriginalSource == tc.src && info.Destination == tc.dst)
		}
	}

	assert.Equal(t, "//server/share/file.mp4", PathEncodingInfo{Encoding: PathEncodingUNC}.PrepareMatchPath(`\\server\share\file.mp4`))
	assert.Equal(t, "/home/user/file.mp4", PathEncodingInfo{Encoding: PathEncodingPOSIX}.PrepareMatchPath("/home/user/file.mp4"))
	assert.Equal(t, "//server/share/dest", PathEncodingInfo{Encoding: PathEncodingUNC}.PrepareDestination(`\\server\share\dest`))
	assert.Equal(t, "/home/user/dest", PathEncodingInfo{Encoding: PathEncodingPOSIX}.PrepareDestination("/home/user/dest"))
	assert.Equal(t, "/home/user/file.mp4", toPosixPath("/home/user/file.mp4"))
	assert.Equal(t, filepath.Join("/base", "sub", "file.mp4"), JoinPath("/base", "sub", "file.mp4"))
	assert.Equal(t, filepath.Join("sub", "file.mp4"), JoinPath("", "sub", "file.mp4"))
	assert.Equal(t, `C:\base\sub`, joinPathUNC(`C:\base`, "", "sub"))
	assert.Equal(t, `\\server`, uncShareRoot(`\\server`))
	assert.Equal(t, "", uncShareRoot("/home/user"))

	for _, tc := range []struct{ in, want string }{
		{"file.mp4", "."}, {"", "."}, {"/file.mp4", "/"}, {`C:\file.mp4`, `C:\`}, {`\\server\share`, `\\server\share`},
	} {
		assert.Equal(t, tc.want, pathDir(tc.in), tc.in)
	}

	for _, tc := range []struct {
		name, src, dst, want string
		plan                 *OrganizePlan
		substr               []string
	}{
		{"rename in-place", `\\server\share\OldFolder\file.mp4`, `\\server\output`, `\\server\share\NewFolder`, &OrganizePlan{RenameFolder: true, InPlace: true, FolderName: "NewFolder"}, nil},
		{"rename in-place empty", `\\server\share\OldFolder\file.mp4`, `\\server\output`, `\\server\share\OldFolder`, &OrganizePlan{RenameFolder: true, InPlace: true}, nil},
		{"empty dest", `\\server\share\original.mp4`, "", "", &OrganizePlan{FolderName: "ABC-123"}, []string{`\\server\share`, "ABC-123"}},
		{"no folder name", `\\server\share\original.mp4`, `\\server\output`, `\\server\output`, &OrganizePlan{}, nil},
	} {
		got := rebuildUNCTargetDir(tc.plan, tc.src, tc.dst)
		if tc.want != "" {
			assert.Equal(t, tc.want, got, tc.name)
		}
		for _, s := range tc.substr {
			assert.Contains(t, got, s, tc.name)
		}
	}

	posix := (&OrganizePlan{TargetPath: "/dest/ABC-123/ABC-123.mp4", TargetDir: "/dest/ABC-123", SourcePath: "/source/ABC-123.mp4", SubfolderPath: "subfolder"}).EncodePaths(PathEncodingInfo{Encoding: PathEncodingPOSIX})
	assert.True(t, posix.TargetPath == "/dest/ABC-123/ABC-123.mp4" && posix.TargetDir == "/dest/ABC-123" && posix.SourcePath == "/source/ABC-123.mp4" && posix.SubfolderPath == "subfolder")

	win := (&OrganizePlan{TargetPath: "/dest/ABC-123/ABC-123.mp4", TargetDir: "/dest/ABC-123", SourcePath: "/source/ABC-123.mp4", SubfolderPath: "sub/folder"}).EncodePaths(PathEncodingInfo{Encoding: PathEncodingWindows})
	assert.True(t, win.TargetPath == `\dest\ABC-123\ABC-123.mp4` && win.TargetDir == `\dest\ABC-123` && win.SourcePath == `\source\ABC-123.mp4` && win.SubfolderPath == `sub\folder`)

	unc := (&OrganizePlan{TargetPath: "/share/ABC-123/ABC-123.mp4", TargetDir: "/share/ABC-123", TargetFile: "ABC-123.mp4", SourcePath: "/share/original.mp4", SubfolderPath: "sub/folder", FolderName: "ABC-123"}).EncodePaths(PathEncodingInfo{Encoding: PathEncodingUNC, OriginalSource: `\\server\share\original.mp4`, Destination: `\\server\output`})
	assert.True(t, unc.SourcePath == `\\server\share\original.mp4` && unc.SubfolderPath == `sub\folder` && strings.Contains(unc.TargetPath, `\\server`))

	uncPref := (&OrganizePlan{SourcePath: `//server/share/dir2/IPX-123-pt2.mp4`, TargetFile: "IPX-123-pt2.mp4", PreserveSourcePath: true}).EncodePaths(PathEncodingInfo{Encoding: PathEncodingUNC, OriginalSource: `\\server\share\dir1\IPX-123-pt1.mp4`})
	assert.True(t, uncPref.SourcePath == `\\server\share\dir2\IPX-123-pt2.mp4` && uncPref.TargetDir == `\\server\share\dir2` && uncPref.TargetPath == `\\server\share\dir2\IPX-123-pt2.mp4`)
}

type folderBudgetRecordingEngine struct {
	template.EngineInterface
	calls      []string
	budgets    []int
	initialErr error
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
	return e.EngineInterface.ExecuteWithMaxBytes(format, ctx, budget)
}

func TestPathLengthRegression_SharedFolderBudgetStrategyBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		inplace, dedicated, organizeMode bool
		limit                            int
	}{
		{"organize nested UTF8", false, false, false, 90},
		{"organize unlimited", false, false, false, 0},
		{"organize negative", false, false, false, -1},
		{"dedicated source parent", true, true, false, 90},
		{"mixed untouched", true, false, false, 90},
		{"mixed organize destination", true, false, true, 90},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs, source := afero.NewMemMapFs(), "/source/old/ABC-001.mp4"
			seedMem(t, fs, map[string]string{source: "video"})
			if !tc.dedicated {
				seedMem(t, fs, map[string]string{"/source/old/XYZ-002.mp4": "video"})
			}
			cfg := &Config{FolderFormat: "<TITLE>", MaxPathLength: tc.limit, OperationMode: operationmode.OperationModeOrganize, SubfolderFormat: []string{"映", "画", "***"}}
			engine := &folderBudgetRecordingEngine{EngineInterface: template.NewEngine()}
			var strategy OperationStrategy = newOrganizeStrategy(fs, cfg, engine, nil)
			base := filepath.Join("/dest", "映/画")
			if tc.inplace {
				cfg.OperationMode = operationmode.OperationModeInPlace
				if tc.organizeMode {
					cfg.OperationMode = operationmode.OperationModeOrganize
				}
				strategy, base = newInPlaceStrategy(fs, cfg, mustMatcher(t), engine), "/source"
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
				require.True(t, len(plan.TargetPath) <= tc.limit && utf8.ValidString(plan.FolderName) && filepath.Dir(plan.TargetDir) == filepath.Clean(base))
			}
		})
	}
}

func TestPathLengthRegression_ErrorsAndLongPaths(t *testing.T) {
	for _, inplace := range []bool{false, true} {
		t.Run("shared/"+fmt.Sprint(inplace), func(t *testing.T) {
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

	fs := afero.NewMemMapFs()
	src := "/very/long/source/directory/path/that/exceeds/the/max/path/length/limit/by/itself/when/combined/with/overhead/and/makes/the/total/exceed/two/hundred/and/forty/bytes/easily/so/that/folderMaxBytes/is/zero/and/then/some/more/path/components/just/to/be/sure/ABC-001.mp4"
	seedMem(t, fs, map[string]string{src: "test"})
	cfg := &Config{FolderFormat: "<ID> - <TITLE>", FileFormat: "<ID>.mp4", MaxTitleLength: 100, MaxPathLength: 240, OperationMode: operationmode.OperationModeInPlace, RenameFile: true}
	_, err := newInPlaceStrategy(fs, cfg, nil, template.NewEngine()).Plan(newMatch("ABC-001", src), &models.Movie{ID: "ABC-001", Title: "Test Movie Title"}, "/dest", false)
	require.ErrorContains(t, err, "path validation failed")

	src2 := "/source/ABC-001-very-long-filename-that-exceeds-the-limit.mp4"
	seedMem(t, fs, map[string]string{src2: "test"})
	cfg2 := &Config{FolderFormat: "<ID> - <TITLE>", FileFormat: "<ID>.mp4", MaxTitleLength: 100, MaxPathLength: 10, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder, RenameFile: true}
	plan, err := newInPlaceNoRenameFolderStrategy(fs, cfg2, nil, template.NewEngine()).Plan(models.FileMatchInfo{Path: src2, MovieID: "ABC-001", Name: filepath.Base(src2)}, &models.Movie{ID: "ABC-001", Title: "Test Movie Title"}, "/dest", false)
	if err != nil {
		assert.Contains(t, err.Error(), "path validation failed")
	} else {
		assert.LessOrEqual(t, len(plan.TargetPath), 10)
	}
}

func TestStagingPathBudgetIsLocalAndSigned(t *testing.T) {
	for _, tc := range []struct {
		name, staged, final string
		max, want           int
		mode                operationmode.OperationMode
		nilConfig           bool
	}{
		{"longer stage", "long-private-stage", "out", 100, 115, operationmode.OperationModeInPlaceNoRenameFolder, false},
		{"shorter stage", "tmp", "long-final-folder", 100, 86, operationmode.OperationModeInPlaceNoRenameFolder, false},
		{"nonpositive guard", "a", "very-long-final-folder", 1, 1, operationmode.OperationModeInPlaceNoRenameFolder, false},
		{"ordinary command", "stage", "", 100, 100, operationmode.OperationModeInPlaceNoRenameFolder, false},
		{"disabled limit", "stage", "out", 0, 0, operationmode.OperationModeInPlaceNoRenameFolder, false},
		{"other strategy", "stage", "out", 100, 100, operationmode.OperationModeOrganize, false},
		{"nil config", "stage", "out", 0, 0, operationmode.OperationModeInPlaceNoRenameFolder, true},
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
			require.Equal(t, tc.max, cfg.MaxPathLength)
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
	movie := &models.Movie{ID: "MOVIE-123", Title: "ABCDEFGHIJKLM", OriginalTitle: "NOPQRSTUVWXYZ", OriginalFileName: "source.mkv", Translations: []models.MovieTranslation{{Language: "en", Title: "abcdefghijklm", OriginalTitle: "nopqrstuvwxyz"}}}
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
		require.True(t, ctx.Title == "ABCDE..." && ctx.OriginalTitle == "NOPQR..." && ctx.Translations["en"].Title == "abcde..." && ctx.Translations["en"].OriginalTitle == "nopqr..." && ctx.OriginalFilename == "source.mkv" && ctx.VideoFilePath == "")
	}
	require.True(t, pc.Ctx.PartNumber == 2 && pc.Ctx.PartSuffix == "-pt2" && pc.Ctx.IsMultiPart)
	require.True(t, baseCtx.PartNumber == 0 && baseCtx.PartSuffix == "" && !baseCtx.IsMultiPart)
	require.True(t, pc.FileName == "ABCDE...-pt2.mkv" && base == "ABCDE")
	require.Equal(t, before, movie)
}
