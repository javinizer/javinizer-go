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
	t.Run("DetectPathEncodingInfo", func(t *testing.T) {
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
				assert.Equal(t, tc.src, info.OriginalSource)
				assert.Equal(t, tc.dst, info.Destination)
			}
		}
	})

	t.Run("PrepareAndMisc", func(t *testing.T) {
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
	})

	t.Run("pathDir", func(t *testing.T) {
		for _, tc := range []struct{ in, want string }{
			{"file.mp4", "."},
			{"", "."},
			{"/file.mp4", "/"},
			{`C:\file.mp4`, `C:\`},
			{`\\server\share`, `\\server\share`},
		} {
			assert.Equal(t, tc.want, pathDir(tc.in), tc.in)
		}
	})

	t.Run("rebuildUNCTargetDir", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			plan   *OrganizePlan
			src    string
			dst    string
			want   string
			substr []string
		}{
			{"rename in-place", &OrganizePlan{RenameFolder: true, InPlace: true, FolderName: "NewFolder"}, `\\server\share\OldFolder\file.mp4`, `\\server\output`, `\\server\share\NewFolder`, nil},
			{"rename in-place empty", &OrganizePlan{RenameFolder: true, InPlace: true}, `\\server\share\OldFolder\file.mp4`, `\\server\output`, `\\server\share\OldFolder`, nil},
			{"empty dest", &OrganizePlan{FolderName: "ABC-123"}, `\\server\share\original.mp4`, "", "", []string{`\\server\share`, "ABC-123"}},
			{"no folder name", &OrganizePlan{}, `\\server\share\original.mp4`, `\\server\output`, `\\server\output`, nil},
		} {
			got := rebuildUNCTargetDir(tc.plan, tc.src, tc.dst)
			if tc.want != "" {
				assert.Equal(t, tc.want, got, tc.name)
			}
			for _, s := range tc.substr {
				assert.Contains(t, got, s, tc.name)
			}
		}
	})

	t.Run("EncodePaths", func(t *testing.T) {
		posix := (&OrganizePlan{TargetPath: "/dest/ABC-123/ABC-123.mp4", TargetDir: "/dest/ABC-123", SourcePath: "/source/ABC-123.mp4", SubfolderPath: "subfolder"}).
			EncodePaths(PathEncodingInfo{Encoding: PathEncodingPOSIX})
		assert.Equal(t, "/dest/ABC-123/ABC-123.mp4", posix.TargetPath)
		assert.Equal(t, "/dest/ABC-123", posix.TargetDir)
		assert.Equal(t, "/source/ABC-123.mp4", posix.SourcePath)
		assert.Equal(t, "subfolder", posix.SubfolderPath)

		win := (&OrganizePlan{TargetPath: "/dest/ABC-123/ABC-123.mp4", TargetDir: "/dest/ABC-123", SourcePath: "/source/ABC-123.mp4", SubfolderPath: "sub/folder"}).
			EncodePaths(PathEncodingInfo{Encoding: PathEncodingWindows})
		assert.Equal(t, `\dest\ABC-123\ABC-123.mp4`, win.TargetPath)
		assert.Equal(t, `\dest\ABC-123`, win.TargetDir)
		assert.Equal(t, `\source\ABC-123.mp4`, win.SourcePath)
		assert.Equal(t, `sub\folder`, win.SubfolderPath)

		unc := (&OrganizePlan{TargetPath: "/share/ABC-123/ABC-123.mp4", TargetDir: "/share/ABC-123", TargetFile: "ABC-123.mp4", SourcePath: "/share/original.mp4", SubfolderPath: "sub/folder", FolderName: "ABC-123"}).
			EncodePaths(PathEncodingInfo{Encoding: PathEncodingUNC, OriginalSource: `\\server\share\original.mp4`, Destination: `\\server\output`})
		assert.Equal(t, `\\server\share\original.mp4`, unc.SourcePath)
		assert.Equal(t, `sub\folder`, unc.SubfolderPath)
		assert.Contains(t, unc.TargetPath, `\\server`)

		uncPref := (&OrganizePlan{SourcePath: `//server/share/dir2/IPX-123-pt2.mp4`, TargetFile: "IPX-123-pt2.mp4", PreserveSourcePath: true}).
			EncodePaths(PathEncodingInfo{Encoding: PathEncodingUNC, OriginalSource: `\\server\share\dir1\IPX-123-pt1.mp4`})
		assert.Equal(t, `\\server\share\dir2\IPX-123-pt2.mp4`, uncPref.SourcePath)
		assert.Equal(t, `\\server\share\dir2`, uncPref.TargetDir)
		assert.Equal(t, `\\server\share\dir2\IPX-123-pt2.mp4`, uncPref.TargetPath)
	})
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
			fs := afero.NewMemMapFs()
			source := "/source/old/ABC-001.mp4"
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
				strategy = newInPlaceStrategy(fs, cfg, mustMatcher(t), engine)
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

	t.Run("inplace long dir", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		src := "/very/long/source/directory/path/that/exceeds/the/max/path/length/limit/by/itself/when/combined/with/overhead/and/makes/the/total/exceed/two/hundred/and/forty/bytes/easily/so/that/folderMaxBytes/is/zero/and/then/some/more/path/components/just/to/be/sure/ABC-001.mp4"
		seedMem(t, fs, map[string]string{src: "test"})
		cfg := &Config{FolderFormat: "<ID> - <TITLE>", FileFormat: "<ID>.mp4", MaxTitleLength: 100, MaxPathLength: 240, OperationMode: operationmode.OperationModeInPlace, RenameFile: true}
		_, err := newInPlaceStrategy(fs, cfg, nil, template.NewEngine()).Plan(newMatch("ABC-001", src), &models.Movie{ID: "ABC-001", Title: "Test Movie Title"}, "/dest", false)
		require.ErrorContains(t, err, "path validation failed")
	})

	t.Run("inplace no-rename-folder long path", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		src := "/source/ABC-001-very-long-filename-that-exceeds-the-limit.mp4"
		seedMem(t, fs, map[string]string{src: "test"})
		cfg := &Config{FolderFormat: "<ID> - <TITLE>", FileFormat: "<ID>.mp4", MaxTitleLength: 100, MaxPathLength: 10, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder, RenameFile: true}
		match := models.FileMatchInfo{Path: src, MovieID: "ABC-001", Name: filepath.Base(src)}
		plan, err := newInPlaceNoRenameFolderStrategy(fs, cfg, nil, template.NewEngine()).Plan(match, &models.Movie{ID: "ABC-001", Title: "Test Movie Title"}, "/dest", false)
		if err != nil {
			assert.Contains(t, err.Error(), "path validation failed")
		} else {
			assert.LessOrEqual(t, len(plan.TargetPath), 10)
		}
	})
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
	require.Equal(t, "ABCDE", base)
	require.Equal(t, before, movie)
}
