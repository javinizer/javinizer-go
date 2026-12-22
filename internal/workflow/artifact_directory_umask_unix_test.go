//go:build unix

package workflow

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

func TestArtifactDirectoryUmask(t *testing.T) {
	if raw := os.Getenv("JAVINIZER_TEST_DIRECTORY_UMASK"); raw != "" {
		mask, err := strconv.ParseUint(raw, 8, 9)
		require.NoError(t, err)
		syscall.Umask(int(mask))
		config.StoreUmask(int(mask))
		g3TestArtifactDirectoryUmask(t, os.FileMode(0777&^mask))
		return
	}
	exe, err := os.Executable()
	require.NoError(t, err)
	for _, mask := range []string{"000", "002", "022", "077"} {
		t.Run(mask, func(t *testing.T) {
			cmd := exec.Command(exe, "-test.run=^TestArtifactDirectoryUmask$", "-test.timeout=60s")
			cmd.Env = append(os.Environ(), "JAVINIZER_TEST_DIRECTORY_UMASK="+mask)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", out)
		})
	}
}

func g3DirMode(t *testing.T, want os.FileMode, paths ...string) {
	t.Helper()
	for _, p := range paths {
		info := g3Stat(t, afero.NewOsFs(), p)
		require.True(t, info.IsDir() && info.Mode().Perm() == want, p)
	}
}

func g3Seed0711(t *testing.T, existing bool, want os.FileMode, leaf string, ps ...string) os.FileMode {
	if !existing {
		return want
	}
	require.NoError(t, os.MkdirAll(leaf, 0700))
	for _, p := range ps {
		require.NoError(t, os.Chmod(p, 0711))
	}
	return 0711
}

func g3TestArtifactDirectoryUmask(t *testing.T, want os.FileMode) {
	fs := afero.NewOsFs()
	newOrg := func() *organizer.Organizer {
		return organizer.NewOrganizer(fs, &organizer.Config{SubfolderFormat: []string{"actress"}, FolderFormat: "movie", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	}
	r0 := t.TempDir()
	s0, d0 := filepath.Join(r0, "ABC-123.mkv"), filepath.Join(r0, "library")
	require.NoError(t, os.WriteFile(s0, []byte("v"), 0600))
	_, err := newOrg().Organize(context.Background(), organizer.OrganizeCmd{Movie: &models.Movie{ID: "ABC-123"}, Match: models.FileMatchInfo{Path: s0, Name: "ABC-123.mkv", Extension: ".mkv"}, DestDir: d0, MoveFiles: true})
	require.NoError(t, err)
	g3DirMode(t, want, d0, filepath.Join(d0, "actress"), filepath.Join(d0, "actress", "movie"))
	for _, existing := range []bool{false, true} {
		root := t.TempDir()
		src, dest := filepath.Join(root, "ABC-123.mkv"), filepath.Join(root, "library")
		actress, folder := filepath.Join(dest, "actress"), filepath.Join(dest, "actress", "movie")
		require.NoError(t, os.WriteFile(src, []byte("v"), 0600))
		exp := g3Seed0711(t, existing, want, folder, dest, actress, folder)
		mv := models.Movie{ID: "ABC-123", ContentID: "directory-umask", RenderGeneration: 1}
		orch := pr260RealApply(fs, &mv, organizer.MediaFormatConfig{}, nil, true)
		orch.organizer = newOrg()
		seen := false
		orch.artifactPrepared = func() {
			_ = filepath.Walk(root, func(p string, info os.FileInfo, e error) error {
				if e == nil && info.IsDir() && strings.HasPrefix(info.Name(), artifactStageDirPrefix) {
					seen = true
					g3DirMode(t, 0700, p)
				}
				return e
			})
		}
		res, err := orch.Execute(context.Background(), ApplyCmd{Movie: &mv, PublicationFence: g3Fence(&mv, nil), Match: models.FileMatchInfo{Path: src, Name: "ABC-123.mkv", Extension: ".mkv"}, DestPath: dest, Organize: OrganizeOptions{MoveFiles: true}, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize})
		require.True(t, err == nil && seen && g3Stat(t, fs, res.OrganizeResult.NewPath).Mode().Perm() == 0600 && g3Stat(t, fs, res.NFOPath).Mode().Perm() == os.FileMode(0666&^config.UmaskValue()))
		g3DirMode(t, exp, dest, actress, folder)
		r2 := t.TempDir()
		stDir, d2 := filepath.Join(r2, "stage"), filepath.Join(r2, "library")
		nested, aSrc := filepath.Join(d2, "artwork"), filepath.Join(stDir, "artwork", "poster.jpg")
		wfWrite(t, fs, aSrc, "art")
		exp2 := g3Seed0711(t, existing, want, nested, d2, nested)
		_, err = (&artifactStage{fs: fs, root: stDir, finalRoot: d2}).installPaths([]string{aSrc}, nil, "", "", nil)
		require.NoError(t, err)
		g3DirMode(t, exp2, d2, nested)
		stage, sOrch, _, _, sSrc, sTgt := stagedSubtitleFixture(t)
		sPar := filepath.Dir(sTgt)
		exp3 := g3Seed0711(t, existing, want, sPar, sPar)
		require.NoError(t, stage.publishStagedSubtitle(context.Background(), sOrch, "1", sSrc, &stage.stagedSubtitleResults[0]))
		g3DirMode(t, exp3, sPar)
		dSt, dOrch, _, dSrc, _ := directoryMoveFixture(t)
		dPar := filepath.Join(filepath.Dir(dSrc), "new-parent")
		dTgt := filepath.Join(dPar, "renamed")
		require.NoError(t, os.Chmod(dSrc, 0711))
		exp4 := g3Seed0711(t, existing, want, dPar, dPar)
		loc, err := dSt.moveInPlaceDirectory(context.Background(), dOrch, "", dSrc, dTgt, dSt.sourceDirIdentity)
		require.True(t, err == nil && loc == dTgt)
		g3DirMode(t, exp4, dPar)
		g3DirMode(t, 0711, dTgt)
		for _, fb := range []bool{false, true} {
			r3 := t.TempDir()
			par, dst := filepath.Join(r3, "new-parent"), filepath.Join(r3, "fallback")
			exp5 := g3Seed0711(t, existing, want, par, par)
			if existing {
				g3Seed0711(t, true, want, dst, dst)
			}
			var used afero.Fs = fs
			created := par
			if fb {
				used, created = &g3PlacementFS{Fs: fs, tempErrors: map[string]error{par: os.ErrPermission}}, dst
			}
			sRoot, err := allocateArtifactStageAt(used, par, dst)
			require.True(t, err == nil && filepath.Dir(sRoot) == created)
			g3DirMode(t, exp5, created)
			g3DirMode(t, 0700, sRoot)
		}
	}
}
