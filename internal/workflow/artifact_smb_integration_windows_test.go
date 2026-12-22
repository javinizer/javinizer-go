//go:build windows

package workflow

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

func TestSMBRegression(t *testing.T) {
	unc, local := g3SMBRoots(t)
	t.Run("Core", func(t *testing.T) {
		for _, source := range []string{"local_to_unc", "unc_to_unc", "unc_inplace"} {
			for _, move := range []bool{false, true} {
				for _, rb := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s_%t_%t", source, move, rb), func(t *testing.T) { g3SMBApply(t, unc, local, source, move, rb, organizer.LinkModeNone) })
				}
			}
		}
		for _, mode := range []organizer.LinkMode{organizer.LinkModeHard, organizer.LinkModeSoft} {
			t.Run("unc_inplace_ignores_"+string(mode), func(t *testing.T) { g3SMBApply(t, unc, local, "unc_inplace", false, false, mode) })
		}
		for _, occ := range []string{"primary", "subtitle"} {
			for _, same := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s_same=%t", occ, same), func(t *testing.T) { g3SMBForeign(t, unc, local, occ, same) })
			}
		}
	})
	t.Run("OptionalLinks", func(t *testing.T) {
		for _, mode := range []organizer.LinkMode{organizer.LinkModeHard, organizer.LinkModeSoft} {
			t.Run(string(mode), func(t *testing.T) { g3SMBApply(t, unc, local, "unc_to_unc", false, false, mode) })
		}
	})
}

func g3SMBRoots(t *testing.T) (string, string) {
	t.Helper()
	unc, local, tok := os.Getenv("JAVINIZER_TEST_SMB_UNC"), os.Getenv("JAVINIZER_TEST_SMB_LOCAL"), os.Getenv("JAVINIZER_TEST_SMB_TOKEN")
	if unc == "" && local == "" && tok == "" && os.Getenv("JAVINIZER_SMB_TEST_REQUIRED") == "" {
		t.Skip("real SMB integration is opt-in")
	}
	require.Equal(t, "1", os.Getenv("JAVINIZER_SMB_TEST_REQUIRED"))
	require.Regexp(t, regexp.MustCompile(`^[0-9a-f]{32}$`), tok)
	share, tmp := `\\127.0.0.1\javinizer-smb-`+tok, os.Getenv("RUNNER_TEMP")
	require.True(t, unc == share+`\fixtures` && tmp != "" && local == filepath.Join(tmp, "javinizer-smb-"+tok, "local"))
	for _, m := range []string{filepath.Join(share, ".javinizer-smb-marker"), filepath.Join(filepath.Dir(local), ".javinizer-smb-marker")} {
		require.Equal(t, tok, wfOSRead(t, m))
	}
	for _, r := range []string{unc, local} {
		info := g3Lstat(t, r)
		require.True(t, info.IsDir() && info.Mode()&os.ModeSymlink == 0)
	}
	return unc, local
}

type g3SMBFixture struct {
	root, localRoot, source, targetDir string
	bodies                             map[string]string
	pins                               map[string]artifactSourceIdentity
	movie                              models.Movie
	orch                               *applyOrchImpl
	cmd                                ApplyCmd
}

func g3NewSMBFixture(t *testing.T, unc, local, sourceKind string, move bool, link organizer.LinkMode) g3SMBFixture {
	t.Helper()
	mk := func(parent string) string {
		d, err := os.MkdirTemp(parent, "case-")
		require.NoError(t, err)
		rel, err := filepath.Rel(parent, d)
		require.True(t, err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
		t.Cleanup(func() { require.NoError(t, os.RemoveAll(d)) })
		return d
	}
	f := g3SMBFixture{root: mk(unc), localRoot: mk(local), pins: map[string]artifactSourceIdentity{}}
	input := filepath.Join(map[bool]string{true: f.localRoot, false: f.root}[sourceKind == "local_to_unc"], "incoming")
	require.NoError(t, os.MkdirAll(input, 0o700))
	f.source = filepath.Join(input, "ABC-123 original.mkv")
	f.bodies = map[string]string{
		"ABC-123 original.mkv": "synthetic primary video\x00\x01", "ABC-123 original-cd2.mkv": "synthetic multipart video\x00\x02",
		"ABC-123 original.srt": "1\n00:00:00,000 --> 00:00:01,000\nSynthetic subtitle\n", "ABC-123 original.ass": "excluded",
		"ABC-1234.srt": "unrelated", "keep.txt": "unrelated",
	}
	osfs := afero.NewOsFs()
	for name, body := range f.bodies {
		p := filepath.Join(input, name)
		wfOSWrite(t, p, body)
		f.pins[name] = g3Pin(t, osfs, p)
	}
	mode, dest := operationmode.OperationModeOrganize, filepath.Join(f.root, "library")
	f.targetDir = filepath.Join(f.root, "library", "movie")
	if sourceKind == "unc_inplace" {
		mode, dest, f.targetDir = operationmode.OperationModeInPlaceNoRenameFolder, input, input
	}
	eng := template.NewEngine()
	nameCfg := nfo.NFONameConfig{FilenameTemplate: "movie.nfo"}
	f.orch = newApplyOrchestrator(osfs, g3NewOrg(t, osfs, "movie", "movie", mode, true, false), nil, nfo.NewGenerator(osfs, &nfo.Config{FilenameTemplate: nameCfg.FilenameTemplate, TemplateEngine: eng}), ApplyConfig{NFONameCfg: nameCfg}, eng, noOpRevertLog{}, nil, nil)
	f.movie = models.Movie{ID: "ABC-123", ContentID: "synthetic-smb", Title: "Synthetic SMB regression", RenderGeneration: 1}
	f.cmd = ApplyCmd{Match: models.FileMatchInfo{Path: f.source, Name: filepath.Base(f.source), Extension: ".mkv", MovieID: f.movie.ID}, DestPath: dest, Organize: OrganizeOptions{MoveFiles: move, LinkMode: link}, GenerateNFO: true, OperationMode: mode}
	return f
}

func g3SMBApply(t *testing.T, unc, local, sourceKind string, move, rb bool, link organizer.LinkMode) {
	t.Helper()
	f := g3NewSMBFixture(t, unc, local, sourceKind, move, link)
	f.cmd.Movie = &f.movie
	isLink := link != organizer.LinkModeNone && sourceKind != "unc_inplace"
	if isLink {
		g3SMBProbeLink(t, f.source, filepath.Join(f.root, "link-probe"), link)
	}
	fenceErr, observed := errors.New("synthetic fence rejection"), false
	published := map[string]string{"movie.mkv": "ABC-123 original.mkv", "movie.srt": "ABC-123 original.srt"}
	if !isLink {
		published["movie-cd2.mkv"] = "ABC-123 original-cd2.mkv"
	}
	fence := postPublishFence{movie: &f.movie, err: map[bool]error{true: fenceErr}[rb], after: func() {
		observed = true
		require.FileExists(t, filepath.Join(f.targetDir, "movie.nfo"))
		for name := range published {
			require.FileExists(t, filepath.Join(f.targetDir, name))
		}
	}}
	f.cmd.PublicationFence = fence
	res, err := f.orch.Execute(t.Context(), f.cmd)
	require.True(t, observed)
	if rb {
		require.ErrorIs(t, err, fenceErr)
		for _, n := range []string{"movie.mkv", "movie-cd2.mkv", "movie.srt", "movie.nfo"} {
			require.NoFileExists(t, filepath.Join(f.targetDir, n))
		}
	} else {
		require.NoError(t, err)
		require.Equal(t, filepath.Join(f.targetDir, "movie.mkv"), res.OrganizeResult.NewPath)
		for name, orig := range published {
			p := filepath.Join(f.targetDir, name)
			require.Equal(t, f.bodies[orig], wfOSRead(t, p))
			if !(name == "movie.mkv" && link == organizer.LinkModeSoft && sourceKind != "unc_inplace") {
				require.True(t, g3Lstat(t, p).Mode().IsRegular())
			}
		}
		require.Contains(t, wfOSRead(t, res.NFOPath), f.movie.Title)
		if isLink {
			require.True(t, res.OrganizeResult.Subtitles[0].Copied && !res.OrganizeResult.Subtitles[0].Moved)
			g3SMBAssertLink(t, f.source, res.OrganizeResult.NewPath, link)
		}
	}
	osfs := afero.NewOsFs()
	for name, body := range f.bodies {
		sel, p := strings.HasSuffix(name, ".mkv") || name == "ABC-123 original.srt", filepath.Join(filepath.Dir(f.source), name)
		if move && !rb && !isLink && sel {
			require.NoFileExists(t, p)
		} else {
			require.Equal(t, body, wfOSRead(t, p))
			if !move || !sel {
				g3MatchPin(t, osfs, p, f.pins[name])
			}
		}
	}
	g3SMBNoStage(t, f.root, f.localRoot)
}

func g3SMBForeign(t *testing.T, unc, local, occ string, sameBytes bool) {
	t.Helper()
	f := g3NewSMBFixture(t, unc, local, "unc_to_unc", false, organizer.LinkModeNone)
	f.cmd.Movie, f.cmd.PublicationFence = &f.movie, postPublishFence{movie: &f.movie}
	name, orig := map[bool]string{true: "movie.srt", false: "movie.mkv"}[occ == "subtitle"], map[bool]string{true: "ABC-123 original.srt", false: "ABC-123 original.mkv"}[occ == "subtitle"]
	foreign, body := filepath.Join(f.targetDir, name), map[bool]string{true: f.bodies[orig], false: "foreign bytes must survive"}[sameBytes]
	osfs, fired := afero.NewOsFs(), false
	var foreignID artifactSourceIdentity
	f.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: f.orch.organizer.(*organizer.Organizer), preExecute: func(*organizer.OrganizePlan) {
		fired = true
		wfOSWrite(t, foreign, body)
		foreignID = g3Pin(t, osfs, foreign)
	}}
	res, err := f.orch.Execute(t.Context(), f.cmd)
	require.True(t, fired)
	if !sameBytes && occ == "primary" {
		require.Error(t, err)
	} else if !sameBytes {
		require.True(t, err == nil && res.OrganizeResult.Subtitles[0].Skipped)
	}
	require.Equal(t, body, wfOSRead(t, foreign))
	g3MatchPin(t, osfs, foreign, foreignID)
	for n, b := range f.bodies {
		p := filepath.Join(filepath.Dir(f.source), n)
		require.Equal(t, b, wfOSRead(t, p))
		g3MatchPin(t, osfs, p, f.pins[n])
	}
	g3SMBNoStage(t, f.root, f.localRoot)
}

func g3SMBNoStage(t *testing.T, roots ...string) {
	t.Helper()
	for _, r := range roots {
		require.NoError(t, filepath.WalkDir(r, func(p string, d fs.DirEntry, err error) error {
			if err == nil && strings.HasPrefix(d.Name(), ".javinizer-") {
				return fmt.Errorf("residue at %s", p)
			}
			return err
		}))
	}
}

func g3SMBProbeLink(t *testing.T, src, probe string, mode organizer.LinkMode) {
	t.Helper()
	err := map[bool]func(string, string) error{true: os.Link, false: os.Symlink}[mode == organizer.LinkModeHard](src, probe)
	if err == nil {
		defer func() { require.NoError(t, os.Remove(probe)) }()
		_, err = os.ReadFile(probe)
	}
	for _, capErr := range []error{windows.ERROR_NOT_SUPPORTED, windows.ERROR_INVALID_FUNCTION, windows.ERROR_PRIVILEGE_NOT_HELD, windows.ERROR_SYMLINK_CLASS_DISABLED} {
		if errors.Is(err, capErr) {
			t.Skipf("SMB %s links unavailable: %v", mode, err)
		}
	}
	require.NoError(t, err)
	g3SMBAssertLink(t, src, probe, mode)
}

func g3SMBAssertLink(t *testing.T, src, target string, mode organizer.LinkMode) {
	t.Helper()
	if mode == organizer.LinkModeSoft {
		got, err := os.Readlink(target)
		want, err2 := organizer.SymlinkLinkTarget(src)
		require.True(t, err == nil && err2 == nil && got == want)
		return
	}
	g3Same(t, afero.NewOsFs(), target, g3Stat(t, afero.NewOsFs(), src))
}
