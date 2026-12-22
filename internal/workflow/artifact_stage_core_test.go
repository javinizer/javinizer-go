package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

type g3PlacementFS struct {
	afero.Fs
	mkdirErrors, tempErrors, statErrors map[string]error
	mountRoot                           string
	crossDeviceAttempts                 int
}

func (f *g3PlacementFS) MkdirAll(p string, m os.FileMode) error {
	if err := f.mkdirErrors[filepath.Clean(p)]; err != nil {
		return err
	}
	return f.Fs.MkdirAll(p, m)
}
func (f *g3PlacementFS) Mkdir(p string, m os.FileMode) error {
	if strings.HasPrefix(filepath.Base(p), artifactStageDirPrefix) && f.tempErrors[filepath.Dir(p)] != nil {
		return f.tempErrors[filepath.Dir(p)]
	}
	return f.Fs.Mkdir(p, m)
}
func (f *g3PlacementFS) Stat(p string) (os.FileInfo, error) {
	if err := f.statErrors[p]; err != nil {
		return nil, err
	}
	return f.Fs.Stat(p)
}
func (f *g3PlacementFS) Rename(src, dst string) error {
	in := func(p string) bool {
		r, err := filepath.Rel(f.mountRoot, p)
		return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
	}
	if f.mountRoot != "" && strings.Contains(src, artifactStageDirPrefix) && !in(src) && in(dst) {
		f.crossDeviceAttempts++
		return &os.LinkError{Op: "rename", Old: src, New: dst, Err: syscall.EXDEV}
	}
	return f.Fs.Rename(src, dst)
}
func (f *g3PlacementFS) LstatIfPossible(p string) (os.FileInfo, bool, error) {
	if ls, ok := f.Fs.(afero.Lstater); ok {
		return ls.LstatIfPossible(p)
	}
	info, err := f.Fs.Stat(p)
	return info, false, err
}

type directoryFaultFS struct {
	afero.Fs
	mkdirErr, openErr, statErr, closeErr error
	probe                                func(string) error
	beforeRename, afterRename            func(string, string) error
}

func (f *directoryFaultFS) LstatIfPossible(p string) (os.FileInfo, bool, error) {
	if f.probe != nil {
		if err := f.probe(p); err != nil {
			return nil, true, err
		}
	}
	return f.Fs.(afero.Lstater).LstatIfPossible(p)
}
func (f *directoryFaultFS) MkdirAll(p string, m os.FileMode) error {
	if f.mkdirErr != nil {
		return f.mkdirErr
	}
	return f.Fs.MkdirAll(p, m)
}
func (f *directoryFaultFS) OpenFile(p string, fl int, m os.FileMode) (afero.File, error) {
	if strings.Contains(filepath.Base(p), ".javinizer-directory-") && !strings.Contains(p, ".vac.") {
		if f.openErr != nil {
			return nil, f.openErr
		}
		file, err := f.Fs.OpenFile(p, fl, m)
		if err != nil {
			return nil, err
		}
		return &hookFile{
			File: file,
			onStat: func() (os.FileInfo, error) {
				if f.statErr != nil {
					return nil, f.statErr
				}
				return file.Stat()
			},
			onClose: func() error { return errors.Join(file.Close(), f.closeErr) },
		}, nil
	}
	return f.Fs.OpenFile(p, fl, m)
}
func (f *directoryFaultFS) Rename(src, dst string) error {
	if f.beforeRename != nil {
		if err := f.beforeRename(src, dst); err != nil {
			return err
		}
	}
	if err := f.Fs.Rename(src, dst); err != nil {
		return err
	}
	if f.afterRename != nil {
		return f.afterRename(src, dst)
	}
	return nil
}

type directoryFaultLog struct {
	noOpRevertLog
	intentCalls, completeCalls, intentFailAt, completeFailAt int
	failure                                                  error
}

func (l *directoryFaultLog) RecordMoveIntent(context.Context, OperationID, string, string) error {
	if l.intentCalls++; l.intentCalls == l.intentFailAt {
		return l.failure
	}
	return nil
}
func (l *directoryFaultLog) Complete(context.Context, OperationID, *ApplyResult) error {
	if l.completeCalls++; l.completeCalls == l.completeFailAt {
		return l.failure
	}
	return nil
}

func directoryMoveFixture(t *testing.T) (*artifactStage, *applyOrchImpl, *applyPipelineState, string, string) {
	t.Helper()
	fs, srcDir := afero.NewOsFs(), filepath.Join(t.TempDir(), "incoming")
	src := filepath.Join(srcDir, "IPX-123-original.mkv")
	wfWrite(t, fs, src, "owned media")
	movie := models.Movie{ID: "IPX-123", ContentID: "directory-fault", RenderGeneration: 1}
	orch := &applyOrchImpl{fs: fs, organizer: g3NewOrg(t, fs, "renamed", "<ID>", operationmode.OperationModeInPlace, false, true)}
	stage, _, err := orch.prepareArtifact(context.Background(), ApplyCmd{Movie: &movie, Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), MovieID: movie.ID, Extension: ".mkv"}, DestPath: srcDir, OperationMode: operationmode.OperationModeInPlace, Organize: OrganizeOptions{MoveFiles: true}, PublicationFence: g3Fence(&movie, nil)})
	require.NoError(t, err)
	t.Cleanup(stage.cleanup)
	target := filepath.Join(filepath.Dir(srcDir), "renamed")
	stage.directoryMove = &artifactInPlaceDirectoryMove{oldDir: srcDir, newDir: target, currentDir: srcDir, identity: stage.sourceDirIdentity}
	return stage, orch, &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: stage.stagedSource}, operationID: "op"}, srcDir, target
}

func g3SymOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
}

func g3Fence(movie *models.Movie, err error) postPublishFence {
	return postPublishFence{movie: movie, err: err}
}

func TestArtifactStagePlannedDestinationBoundaries(t *testing.T) {
	unexp, planFail, childFail := errors.New("io"), errors.New("plan"), errors.New("child")
	for _, tc := range []struct {
		rE, pE, cE, sE error
		path           string
		noP, nilP, mf  bool
		wantP          string
	}{
		{nil, nil, nil, nil, "child", false, false, false, "child"},
		{os.ErrPermission, nil, nil, nil, "child", false, false, false, "child"},
		{syscall.EROFS, nil, nil, nil, "child", false, false, false, "child"},
		{unexp, nil, nil, nil, "child", false, false, false, "child"},
		{os.ErrPermission, nil, nil, nil, "", true, false, false, ""},
		{nil, planFail, nil, nil, "", false, false, false, ""},
		{nil, nil, nil, nil, "", false, true, false, ""},
		{nil, nil, nil, nil, "", false, false, false, ""},
		{nil, nil, nil, nil, ".", false, false, false, "."},
		{os.ErrPermission, nil, nil, nil, ".", false, false, false, ""},
		{nil, nil, nil, nil, "../outside", false, false, false, ""},
		{nil, nil, nil, nil, "missing", false, false, false, "."},
		{nil, nil, nil, nil, "child/missing/movie", false, false, false, "child"},
		{nil, nil, nil, nil, "child", false, false, true, ""},
		{nil, nil, nil, os.ErrPermission, "child", false, false, false, ""},
		{nil, nil, childFail, nil, "child", false, false, false, ""},
	} {
		base, lib := afero.NewMemMapFs(), filepath.Join(string(filepath.Separator), "library")
		child := filepath.Join(lib, "child")
		require.NoError(t, base.MkdirAll(lib, 0o755))
		if tc.mf {
			wfWrite(t, base, child, "foreign")
		} else {
			require.NoError(t, base.Mkdir(child, 0o755))
		}
		fs := &g3PlacementFS{Fs: base, tempErrors: map[string]error{lib: tc.rE, child: tc.cE}, statErrors: map[string]error{child: tc.sE}}
		var plan *organizer.OrganizePlan
		if !tc.nilP {
			plan = &organizer.OrganizePlan{}
			if tc.path != "" {
				plan.TargetDir = filepath.Join(lib, tc.path)
			}
		}
		orch := &applyOrchImpl{fs: fs}
		if !tc.noP {
			orch.organizer = &pr260PublicationFaultOrganizer{planOverride: plan, planErr: tc.pE}
		}
		root, err := orch.allocateArtifactStageForApply(context.Background(), lib, ApplyCmd{OperationMode: operationmode.OperationModeOrganize}, nil)
		require.Equal(t, tc.wantP == "", err != nil)
		if tc.wantP != "" {
			require.Equal(t, filepath.Join(lib, tc.wantP), filepath.Dir(root))
		}
	}
}

func TestArtifactStageReadonlyCrossDeviceDestination(t *testing.T) {
	fs, root := afero.NewOsFs(), t.TempDir()
	lib := filepath.Join(root, "library")
	g3SymOrSkip(t, nativeCrossDeviceDestination(t, root), lib)
	require.NoError(t, fs.Mkdir(filepath.Join(lib, "movie"), 0o755))
	wrapped := &g3PlacementFS{Fs: fs, tempErrors: map[string]error{lib: syscall.EROFS}}
	src := filepath.Join(root, "ABC-123.mkv")
	wfWrite(t, fs, src, "video")
	mv := models.Movie{ID: "ABC-123", ContentID: "ro-xdev", RenderGeneration: 1}
	orch := pr260RealApply(wrapped, &mv, organizer.MediaFormatConfig{}, nil, true)
	orch.organizer = g3VerifiedOrg(wrapped, false)
	res, err := orch.Execute(context.Background(), ApplyCmd{Movie: &mv, PublicationFence: g3Fence(&mv, nil), Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv"}, DestPath: lib, Organize: OrganizeOptions{MoveFiles: true}, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize})
	require.NoError(t, err)
	g3Here(t, wrapped, res.OrganizeResult.NewPath, res.NFOPath)
	wfNoExist(t, wrapped, src)
}

func TestArtifactStageReadonlyLongFolder(t *testing.T) {
	base, root := afero.NewOsFs(), t.TempDir()
	lib := filepath.Join(root, "library")
	require.NoError(t, base.Mkdir(lib, 0o755))
	fs, src := &g3PlacementFS{Fs: base, tempErrors: map[string]error{lib: os.ErrPermission}}, filepath.Join(root, "ABC-123.mkv")
	wfWrite(t, fs, src, "video")
	mv, folder := models.Movie{ID: "ABC-123", ContentID: "long-folder", RenderGeneration: 1}, strings.Repeat("m", 140)
	expPath := filepath.Join(lib, folder, "movie.mkv")
	org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: folder, FileFormat: "movie", RenameFile: true, MaxPathLength: len(expPath) + 8, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	match := models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv", MovieID: mv.ID}
	plan, _ := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: &mv, DestDir: lib, MoveFiles: true, OperationMode: operationmode.OperationModeOrganize})
	require.NoError(t, fs.MkdirAll(plan.TargetDir, 0o755))
	orch := pr260RealApply(fs, &mv, organizer.MediaFormatConfig{}, nil, true)
	orch.organizer = org
	res, err := orch.Execute(context.Background(), ApplyCmd{Movie: &mv, PublicationFence: g3Fence(&mv, nil), Match: match, DestPath: lib, Organize: OrganizeOptions{MoveFiles: true}, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize})
	require.True(t, err == nil && res.OrganizeResult.NewPath == plan.TargetPath && filepath.Dir(res.NFOPath) == plan.TargetDir)
}

func TestArtifactStagePlansFinalRelativeLayout(t *testing.T) {
	for _, target := range []string{"/library", "/library/movie/nested", "/outside", "relative"} {
		plan := &organizer.OrganizePlan{TargetDir: target, TargetPath: filepath.Join(target, "movie.mkv")}
		stage := &artifactStage{root: "/stage", finalRoot: "/library", sourcePath: "/incoming/video.mkv", videoDeferred: true}
		state, steps := &applyPipelineState{artifact: stage, movie: &models.Movie{ID: "ABC-123"}}, &stepCompletion{}
		err := (&applyOrchImpl{organizer: &pr260PublicationFaultOrganizer{planOverride: plan}}).stepOrganize(context.Background(), ApplyCmd{OperationMode: operationmode.OperationModeOrganize}, state, steps)
		if target == "/outside" || target == "relative" {
			require.ErrorContains(t, err, "escapes destination")
			continue
		}
		merged, mErr := stage.mergeMatch(state, models.FileMatchInfo{})
		require.True(t, err == nil && mErr == nil && merged.Path == plan.TargetPath)
	}
}

func TestArtifactStageDirectoryProofLegs(t *testing.T) {
	fs := wfMemFS(t, map[string]string{"/file": "x"})
	require.NoError(t, fs.MkdirAll("/stage", 0o700))
	id := artifactStageDirectoryIdentity(fs, "/stage")
	proof := artifactStageDirectoryProofFromIdentity(id)
	require.True(t, proof != nil && proof.matchesPath(fs, "/stage") && proof.matchesIdentity(proof.identity()))
	assert.Nil(t, artifactStageDirectoryProofFromIdentity(artifactStageDirIdentity{}))
	var absent *artifactStageDirectoryProof
	assert.False(t, absent.matchesIdentity(id) || absent.identity().known || proof.matchesIdentity(artifactStageDirIdentity{}) || proof.matchesIdentity(artifactStageDirIdentity{known: true, hasDevIno: true}) || artifactStageDirectoryIdentity(fs, "/missing").known || artifactStageDirectoryIdentity(fs, "/file").known)
	c := *proof
	c.Size++
	assert.False(t, c.matchesIdentity(id))
	c = *proof
	c.ModTimeUnixNano++
	assert.False(t, c.matchesIdentity(id))
	native := artifactStageDirectoryIdentity(afero.NewOsFs(), t.TempDir())
	strong := artifactStageDirectoryProofFromIdentity(native)
	require.True(t, native.hasDevIno && strong.Native && strong.matchesIdentity(strong.identity()))
	c = *strong
	c.Inode++
	assert.False(t, c.matchesIdentity(native))
	c = *strong
	c.Device++
	assert.False(t, c.matchesIdentity(native) || proof.matchesIdentity(native))
}

func TestArtifactStageMarkerSymlinkTargetsRemainUntouched(t *testing.T) {
	for _, kind := range []string{"manifest", "proof"} {
		fs, parent := afero.NewOsFs(), t.TempDir()
		root := seedStagingRoot(t, fs, parent, func(m *artifactStageManifest) { m.CompletedUnixNano = 1 })
		victim, marker := filepath.Join(parent, "foreign.bin"), filepath.Join(root, artifactStageManifestName)
		wfWrite(t, fs, victim, "foreign")
		if kind == "proof" {
			marker = artifactStageProofPath(root)
		} else {
			require.NoError(t, fs.Remove(marker))
		}
		g3SymOrSkip(t, victim, marker)
		if kind == "proof" {
			writeArtifactStageProof(fs, root)
			assert.True(t, readArtifactStageProof(fs, root))
		} else {
			writeArtifactStageManifest(fs, root)
			_, ok := readArtifactStageAuthenticatedManifest(fs, root)
			require.True(t, ok)
		}
		g3Eq(t, fs, victim, "foreign")
	}
}

func TestArtifactStageInPlacePlannedMount(t *testing.T) {
	for _, native := range []bool{false, true} {
		for _, layout := range []string{"mixed unchanged", "no matcher", "dedicated same name", "missing sibling", "no folder rename"} {
			for _, rb := range []bool{false, true} {
				base, root := afero.NewOsFs(), t.TempDir()
				inc := filepath.Join(root, "incoming")
				if native {
					g3SymOrSkip(t, nativeCrossDeviceDestination(t, root), inc)
				} else {
					require.NoError(t, base.Mkdir(inc, 0755))
				}
				fs, src := &g3PlacementFS{Fs: base, mountRoot: inc}, filepath.Join(inc, "ABC-123 original.mkv")
				sources := map[string]string{src: "video", filepath.Join(inc, "ABC-123 original.en.srt"): "subtitle", filepath.Join(inc, "ABC-123 original-cd2.mkv"): "part two"}
				folder, finalDir, mode := "renamed", filepath.Join(root, "renamed"), operationmode.OperationModeInPlace
				var matchEng matcher.MatcherInterface = g3MustMatcher(t)
				switch layout {
				case "mixed unchanged":
					sources[filepath.Join(inc, "XYZ-999.mkv")], finalDir = "other", inc
				case "no matcher":
					matchEng, finalDir = nil, inc
				case "dedicated same name":
					folder, finalDir = "incoming", inc
				case "no folder rename":
					mode, finalDir = operationmode.OperationModeInPlaceNoRenameFolder, inc
				}
				for p, b := range sources {
					wfWrite(t, fs, p, b)
				}
				mv := models.Movie{ID: "ABC-123", ContentID: "ip-mount", Title: "Mounted", RenderGeneration: 1}
				orch := pr260RealApply(fs, &mv, organizer.MediaFormatConfig{}, nil, true)
				orch.organizer = organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: folder, FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: mode}, template.NewEngine(), matchEng)
				res, err := orch.Execute(t.Context(), ApplyCmd{Movie: &mv, PublicationFence: g3Fence(&mv, map[bool]error{true: errors.New("rej")}[rb]), Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv", MovieID: mv.ID}, DestPath: inc, GenerateNFO: true, OperationMode: mode})
				require.True(t, (err != nil) == rb && fs.crossDeviceAttempts == 0)
				if !rb {
					require.Equal(t, filepath.Join(finalDir, "ABC-123.mkv"), res.OrganizeResult.NewPath)
				}
				g3Body(t, fs, sources)
			}
		}
	}
}

func TestArtifactStageReadonlyInPlaceStationaryBoundary(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, tc := range []struct {
			sidecar                                                 string
			disabled, download, nfo, rename, wantE, caseOnly, alias bool
		}{
			{"", false, false, false, false, false, false, false},
			{"ABC-123.en.srt", true, false, false, false, false, false, false},
			{"ABC-123.srt", false, false, false, false, false, false, false},
			{"ABC-123.en.srt", false, false, false, false, true, false, false},
			{"ABC-123.en.custom", false, false, false, false, true, false, false},
			{"ABC-123-cd2.mkv", false, false, false, false, false, false, false},
			{"abc-123-cd2.mkv", false, false, false, false, false, true, false},
			{"ABC-123 original-cd2.mkv", false, false, false, false, true, false, true},
			{"", false, false, true, false, true, false, false},
			{"", false, true, false, false, true, false, false},
			{"", false, false, false, true, true, false, false},
		} {
			base, parent := afero.NewOsFs(), t.TempDir()
			folder := filepath.Join(parent, "movie")
			src := filepath.Join(folder, map[bool]string{false: "ABC-123.mkv", true: "ABC-123 original.mkv"}[tc.alias])
			wfWrite(t, base, src, "video")
			ids := map[string]artifactSourceIdentity{src: g3Pin(t, base, src)}
			if tc.sidecar != "" {
				p := filepath.Join(folder, tc.sidecar)
				wfWrite(t, base, p, "sidecar")
				ids[p] = g3Pin(t, base, p)
			}
			if tc.alias {
				pt := filepath.Join(folder, "ABC-123.mkv")
				require.NoError(t, os.Link(src, pt))
				ids[pt] = ids[src]
			}
			wantE := tc.wantE
			if tc.caseOnly {
				if _, err := os.Lstat(filepath.Join(folder, "ABC-123-cd2.mkv")); os.IsNotExist(err) {
					wantE = true
				}
			}
			fs, mv := &g3PlacementFS{Fs: base, tempErrors: map[string]error{folder: os.ErrPermission}}, models.Movie{ID: "ABC-123", ContentID: "ro-res", RenderGeneration: 1}
			orch := pr260RealApply(fs, &mv, organizer.MediaFormatConfig{}, nil, false)
			orch.organizer = organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "movie", FileFormat: map[bool]string{false: "<ID>", true: "renamed"}[tc.rename], RenameFile: true, MoveSubtitles: !tc.disabled, SubtitleExtensions: []string{".srt", ".custom"}, OperationMode: mode}, template.NewEngine(), g3MustMatcher(t))
			_, err := orch.Execute(t.Context(), ApplyCmd{Movie: &mv, PublicationFence: g3Fence(&mv, nil), Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv", MovieID: mv.ID}, DestPath: folder, OperationMode: mode, Download: tc.download, GenerateNFO: tc.nfo})
			require.Equal(t, wantE, errors.Is(err, os.ErrPermission))
			g3MatchPins(t, base, ids)
		}
	}
}

func TestArtifactStageBoundMarkerFailureRetainsOriginal(t *testing.T) {
	for _, failure := range []string{"unknown identity", "write error", "short write", "close error", "root replaced after write"} {
		root, p := "/stage", filepath.Join("/stage", artifactStageManifestName)
		base := wfMemFS(t, map[string]string{p: "orig"})
		id := artifactStageDirectoryIdentity(base, root)
		if failure == "unknown identity" {
			id = artifactStageDirIdentity{}
		}
		fs := &hookFS{Fs: base, onOpenFile: func(name string, fl int, perm os.FileMode) (afero.File, error) {
			f, err := base.OpenFile(name, fl, perm)
			if err != nil || !strings.Contains(name, ".jv-stage.artifact-marker.") {
				return f, err
			}
			return &hookFile{
				File: f,
				onWrite: func(body []byte) (int, error) {
					if failure == "write error" {
						return 0, errors.New("denied")
					}
					if failure == "short write" {
						return f.Write(body[:len(body)-1])
					}
					return f.Write(body)
				},
				onClose: func() error {
					_ = f.Close()
					if failure == "close error" {
						return errors.New("denied")
					}
					if failure == "root replaced after write" {
						info, _ := base.Stat(root)
						_ = base.Rename(root, root+".retained")
						_ = base.MkdirAll(root, 0o700)
						s := info.ModTime().Add(time.Second)
						return base.Chtimes(root, s, s)
					}
					return nil
				},
			}, nil
		}}
		require.Error(t, writeArtifactStageBoundMarker(fs, root, p, []byte("repl"), id))
		if failure == "root replaced after write" {
			p = filepath.Join(root+".retained", artifactStageManifestName)
		}
		g3Eq(t, base, p, "orig")
	}
}

func TestArtifactSweepSecretSurvivesContainerRecreation(t *testing.T) {
	home, media := t.TempDir(), t.TempDir()
	for _, phase := range []string{"write", "foreign", "sweep"} {
		cache := t.TempDir()
		cmd := exec.Command(os.Args[0], "-test.run=^TestArtifactSweepSecretRecreationHelper$")
		cmd.Env = append(os.Environ(), "JAVINIZER_HOME="+home, "HOME="+cache, "USERPROFILE="+cache, "LOCALAPPDATA="+filepath.Join(cache, "cache"), "XDG_CACHE_HOME="+filepath.Join(cache, ".chromium"), "JAVINIZER_TEST_STAGE_ROOT="+media, "JAVINIZER_TEST_STAGE_PHASE="+phase)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s: %s", phase, out)
		_ = os.RemoveAll(cache)
	}
	kp := filepath.Join(home, "cache", "Javinizer", artifactStageSecretName)
	require.Len(t, wfOSRead(t, kp), artifactStageSecretBytes)
	if runtime.GOOS != "windows" {
		assert.Equal(t, os.FileMode(0o600), mustSweepStat(t, kp).Mode().Perm())
	}
}

func TestArtifactSweepSecretRecreationHelper(t *testing.T) {
	phase := os.Getenv("JAVINIZER_TEST_STAGE_PHASE")
	if phase == "" {
		return
	}
	artifactSweepSecretPath, artifactSweepSecretKey = defaultArtifactSweepSecretPath, defaultArtifactSweepSecretKey
	parent, fs := os.Getenv("JAVINIZER_TEST_STAGE_ROOT"), afero.NewOsFs()
	root := filepath.Join(parent, artifactStageDirPrefix+"recreated")
	if phase == "write" {
		artifactSweepStartTime = func(int) *time.Time { s := time.Unix(1700000000, 0); return &s }
		wfWrite(t, fs, filepath.Join(root, "video.mp4"), "payload")
		writeArtifactStageManifest(fs, root)
		return
	}
	var m artifactStageManifest
	require.NoError(t, json.Unmarshal([]byte(wfRead(t, fs, filepath.Join(root, artifactStageManifestName))), &m))
	artifactSweepLiveness = func(int) fsutil.ProcessLiveness { return fsutil.ProcessAlive }
	artifactSweepStartTime = func(int) *time.Time { s := time.Unix(0, m.ProcessStartUnixNano).Add(time.Second); return &s }
	if phase == "foreign" {
		artifactSweepHostname = func() (string, error) { return m.Hostname + "-foreign", nil }
	}
	sweepArtifactStaging(fs, parent)
	require.Equal(t, phase == "foreign", g3DirExists(t, fs, root))
}

func TestArtifactStagePlannedMountDestination(t *testing.T) {
	for _, native := range []bool{false, true} {
		for _, nested := range []bool{false, true} {
			for _, move := range []bool{false, true} {
				for _, rb := range []bool{false, true} {
					base, root := afero.NewOsFs(), t.TempDir()
					lib := filepath.Join(root, "library")
					require.NoError(t, base.Mkdir(lib, 0755))
					mountRoot, folder, subs := filepath.Join(lib, "movie"), filepath.Join(lib, "movie"), []string(nil)
					if nested {
						mountRoot, folder, subs = filepath.Join(lib, "actor"), filepath.Join(lib, "actor", "new", "movie"), []string{"actor", "new"}
					}
					if native {
						g3SymOrSkip(t, nativeCrossDeviceDestination(t, root), mountRoot)
					} else {
						require.NoError(t, base.Mkdir(mountRoot, 0755))
					}
					fs, src := &g3PlacementFS{Fs: base, mountRoot: mountRoot}, filepath.Join(root, "incoming", "ABC-123.mkv")
					sources := map[string]string{src: "video", filepath.Join(filepath.Dir(src), "ABC-123.srt"): "sub", filepath.Join(filepath.Dir(src), "ABC-123-cd2.mkv"): "part"}
					for p, b := range sources {
						wfWrite(t, fs, p, b)
					}
					mv := models.Movie{ID: "ABC-123", ContentID: "planned-mount", Title: "Nested", RenderGeneration: 1}
					orch := pr260RealApply(fs, &mv, organizer.MediaFormatConfig{}, nil, true)
					orch.organizer = organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "movie", SubfolderFormat: subs, FileFormat: "movie", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
					res, err := orch.Execute(context.Background(), ApplyCmd{Movie: &mv, PublicationFence: g3Fence(&mv, map[bool]error{true: errors.New("rej")}[rb]), Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv", MovieID: mv.ID}, DestPath: lib, Organize: OrganizeOptions{MoveFiles: move}, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize})
					require.True(t, (err != nil) == rb && fs.crossDeviceAttempts == 0)
					if !rb {
						require.Equal(t, filepath.Join(folder, "movie.mkv"), res.OrganizeResult.NewPath)
					}
					pr260AssertStageGone(t, fs, lib)
				}
			}
		}
	}
}

func TestArtifactStageStationarySourceReadFailure(t *testing.T) {
	lib := filepath.Join(string(filepath.Separator), "library")
	src := filepath.Join(lib, "missing", "movie.mkv")
	_, err := (&applyOrchImpl{fs: afero.NewMemMapFs(), organizer: &pr260PublicationFaultOrganizer{planOverride: &organizer.OrganizePlan{SourcePath: src, TargetPath: src, TargetDir: filepath.Dir(src)}}}).allocateArtifactStageForApply(context.Background(), lib, ApplyCmd{}, nil)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestArtifactStageAllocationFailureReleasesDuplicateClaim(t *testing.T) {
	base, root := afero.NewOsFs(), t.TempDir()
	lib, folder, src := filepath.Join(root, "library"), filepath.Join(root, "library", "movie"), filepath.Join(root, "ABC-123.mkv")
	require.NoError(t, base.MkdirAll(folder, 0755))
	wfWrite(t, base, src, "video")
	fs, mv, tr := &g3PlacementFS{Fs: base, tempErrors: map[string]error{folder: os.ErrPermission}}, models.Movie{ID: "ABC-123", ContentID: "alloc-claim", RenderGeneration: 1}, organizer.NewDuplicateTracker(false)
	st, _, err := (&applyOrchImpl{fs: fs, organizer: g3VerifiedOrg(fs, false)}).prepareArtifact(context.Background(), ApplyCmd{Movie: &mv, PublicationFence: g3Fence(&mv, nil), Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv", MovieID: mv.ID}, DestPath: lib, Organize: OrganizeOptions{MoveFiles: true, DuplicateTracker: tr}, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize})
	require.True(t, st == nil && errors.Is(err, os.ErrPermission))
	_, dup := tr.ObserveClaim(t.Context(), filepath.Join(root, "other.mkv"), filepath.Join(folder, "movie.mkv"), true)
	require.False(t, dup)
}

func TestArtifactProofCleanupFailureIsWarned(t *testing.T) {
	for _, lane := range []string{"cleanup", "sweep"} {
		parent, base := t.TempDir(), afero.NewOsFs()
		root, logPath := filepath.Join(parent, artifactStageDirPrefix+"synthetic"), filepath.Join(parent, "cleanup.log")
		require.NoError(t, base.MkdirAll(root, 0755))
		writeArtifactStageManifest(base, root)
		require.NoError(t, logging.InitLogger(&logging.Config{Level: "warn", Format: "json", Output: logPath}))
		denied, attempts := true, 0
		fs := &hookLstaterFS{hookFS: hookFS{Fs: base, onRemove: func(p string) error {
			if denied && strings.HasSuffix(p, artifactStageProofSuffix) && strings.Contains(p, artifactStageQuarantineMark) {
				if _, err := base.Stat(p); err == nil {
					attempts++
					return os.ErrPermission
				}
			}
			return base.Remove(p)
		}}}
		if lane == "cleanup" {
			(&artifactStage{fs: fs, root: root}).cleanup()
		} else {
			markArtifactStageCompleted(base, root)
			sweepArtifactStaging(fs, parent)
		}
		denied = false
		sweepArtifactStaging(fs, parent)
		logging.CloseLogger()
		var raw map[string]string
		require.NoError(t, json.Unmarshal([]byte(wfOSRead(t, logPath)), &raw))
		require.True(t, attempts == 1 && raw["level"] == "warning" && strings.Contains(raw["msg"], "artifact staging proof cleanup retained"))
	}
}

func TestArtifactStageReadonlyResidentAliases(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, kind := range []string{"primary", "primary and multipart", "wrong multipart", "pending multipart", "pending subtitle", "metadata", "artwork", "same bytes foreign", "move request"} {
			base, parent := afero.NewOsFs(), t.TempDir()
			folder := filepath.Join(parent, "movie")
			src, target := filepath.Join(folder, "ABC-123 original.mkv"), filepath.Join(folder, "ABC-123.mkv")
			wfWrite(t, base, src, "video")
			if kind == "same bytes foreign" {
				wfWrite(t, base, target, "video")
			} else {
				require.NoError(t, os.Link(src, target))
			}
			if strings.Contains(kind, "multipart") {
				part := filepath.Join(folder, "ABC-123 original-cd2.mkv")
				wfWrite(t, base, part, "part")
				if kind == "wrong multipart" {
					part = filepath.Join(folder, "ABC-123 original-cd3.mkv")
					wfWrite(t, base, part, "part")
				}
				if kind != "pending multipart" {
					require.NoError(t, os.Link(part, filepath.Join(folder, "ABC-123-cd2.mkv")))
				}
			}
			if kind == "pending subtitle" {
				wfWrite(t, base, filepath.Join(folder, "ABC-123 original.en.srt"), "sub")
			}
			fs, mv := &g3PlacementFS{Fs: base, tempErrors: map[string]error{folder: os.ErrPermission}}, models.Movie{ID: "ABC-123", ContentID: "ro-alias", RenderGeneration: 1}
			org := g3NewOrg(t, fs, "movie", "<ID>", mode, true, false)
			cmd := ApplyCmd{Movie: &mv, Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv", MovieID: mv.ID}, DestPath: folder, OperationMode: mode, GenerateNFO: kind == "metadata", Download: kind == "artwork", Organize: OrganizeOptions{MoveFiles: kind == "move request"}}
			plan, _ := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: cmd.Match, Movie: &mv, DestDir: folder, OperationMode: mode, MoveFiles: cmd.Organize.MoveFiles})
			root, err := (&applyOrchImpl{fs: fs, organizer: org}).allocateArtifactStageForApply(context.Background(), folder, cmd, plan)
			if kind != "primary" && kind != "primary and multipart" {
				require.ErrorIs(t, err, os.ErrPermission)
				continue
			}
			require.True(t, err == nil && filepath.Dir(root) == parent)
			_ = fs.RemoveAll(root)
			for _, rej := range []bool{false, true} {
				apply := pr260RealApply(fs, &mv, organizer.MediaFormatConfig{}, nil, false)
				apply.organizer, cmd.PublicationFence = org, g3Fence(&mv, map[bool]error{true: os.ErrPermission}[rej])
				_, err = apply.Execute(t.Context(), cmd)
				require.Equal(t, rej, errors.Is(err, os.ErrPermission))
			}
		}
	}
}

func TestStageAllocationFallbackDirectoryMoveAndRemoval(t *testing.T) {
	ioErr, fail := errors.New("io"), errors.New("dir-fault")
	parent, dest := filepath.Join(string(filepath.Separator), "library"), filepath.Join(string(filepath.Separator), "library", "movie")
	for _, tc := range []struct {
		pM, pT, dM, dT, want error
		fb                   bool
	}{
		{nil, nil, nil, nil, nil, false}, {nil, syscall.EROFS, nil, nil, nil, true},
		{os.ErrPermission, nil, nil, nil, nil, true}, {ioErr, nil, nil, nil, ioErr, false},
		{nil, os.ErrPermission, ioErr, nil, ioErr, false}, {nil, os.ErrPermission, nil, ioErr, ioErr, false},
	} {
		root, err := allocateArtifactStage(&g3PlacementFS{Fs: afero.NewMemMapFs(), mkdirErrors: map[string]error{parent: tc.pM, dest: tc.dM}, tempErrors: map[string]error{parent: tc.pT, dest: tc.dT}}, dest)
		require.True(t, (tc.want != nil && errors.Is(err, tc.want)) || (tc.want == nil && err == nil && filepath.Dir(root) == map[bool]string{false: parent, true: dest}[tc.fb]))
	}
	_, err := allocateArtifactStage(&g3PlacementFS{Fs: afero.NewMemMapFs(), tempErrors: map[string]error{string(filepath.Separator): os.ErrPermission}}, string(filepath.Separator))
	require.ErrorIs(t, err, os.ErrPermission)
	for _, tc := range []struct {
		name            string
		retained        bool
		iAt, cAt        int
		mE, oE, sE, clE bool
	}{
		{"cancel", false, 0, 0, false, false, false, false}, {"identity", false, 0, 0, false, false, false, false},
		{"occupied", false, 0, 0, false, false, false, false}, {"mkdir", false, 0, 0, true, false, false, false},
		{"open", false, 0, 0, false, true, false, false}, {"stat", false, 0, 0, false, false, true, false},
		{"close", false, 0, 0, false, false, false, true}, {"intent-1", false, 1, 0, false, false, false, false},
		{"complete-1", false, 0, 1, false, false, false, false}, {"take", false, 0, 0, false, false, false, false},
		{"intent-2", false, 2, 0, false, false, false, false}, {"complete-2", false, 0, 2, false, false, false, false},
		{"cp-restore", true, 2, 0, false, false, false, false}, {"publish", false, 0, 0, false, false, false, false},
		{"pub-restore", true, 0, 0, false, false, false, false}, {"post-pub", false, 0, 0, false, false, false, false},
		{"take-restore", true, 0, 0, false, false, false, false},
	} {
		stage, orch, _, src, target := directoryMoveFixture(t)
		fs, log, ctx, id := &directoryFaultFS{Fs: stage.fs}, &directoryFaultLog{failure: fail, intentFailAt: tc.iAt, completeFailAt: tc.cAt}, context.Background(), stage.sourceDirIdentity
		if tc.mE {
			fs.mkdirErr = fail
		}
		if tc.oE {
			fs.openErr = fail
		}
		if tc.sE {
			fs.statErr = fail
		}
		if tc.clE {
			fs.closeErr = fail
		}
		stage.fs, orch.revertLog = fs, log
		switch tc.name {
		case "cancel":
			c, fn := context.WithCancel(ctx)
			fn()
			ctx = c
		case "identity":
			id.known = false
		case "occupied":
			_ = fs.Fs.MkdirAll(target, 0o755)
		case "take":
			fs.beforeRename = func(f, _ string) error { return map[bool]error{true: fail}[f == src] }
		case "cp-restore":
			fs.beforeRename = func(_, to string) error { return map[bool]error{true: fail}[to == src] }
		case "publish":
			fs.beforeRename = func(_, to string) error { return map[bool]error{true: fail}[to == target] }
		case "pub-restore":
			fs.beforeRename = func(_, to string) error { return map[bool]error{true: fail}[to == target || to == src] }
		case "post-pub":
			fs.afterRename = func(_, to string) error {
				if to == target {
					_ = fs.Fs.Rename(target, target+".owned")
					wfWrite(t, fs.Fs, filepath.Join(target, "f.txt"), "f")
				}
				return nil
			}
		case "take-restore":
			fp := ""
			fs.afterRename = func(f, to string) error {
				if f == src {
					fp = to
				}
				return nil
			}
			fs.probe = func(p string) error {
				if p == fp && fp != "" {
					fp = ""
					return fail
				}
				return nil
			}
			fs.beforeRename = func(_, to string) error { return map[bool]error{true: fail}[to == src] }
		}
		_, err := stage.moveInPlaceDirectory(ctx, orch, "op", src, target, id)
		require.True(t, err != nil && (!tc.retained || errors.Is(err, fsutil.ErrTakeAsideRestoreFailed)), tc.name)
	}
	for _, after := range []bool{false, true} {
		stage, orch, state, src, target := directoryMoveFixture(t)
		state.operationID = ""
		if after {
			stage.fencer = g3Fence(stage.original.Movie, errors.New("commit"))
		}
		fs := &directoryFaultFS{Fs: stage.fs, afterRename: func(_, to string) error {
			if to == target {
				wfWrite(t, stage.fs, filepath.Join(src, "f.txt"), "f")
				if !after {
					wfWrite(t, stage.fs, filepath.Join(target, "IPX-123.nfo"), "f")
				}
			}
			return nil
		}}
		stage.fs = fs
		wfWrite(t, fs.Fs, filepath.Join(stage.root, "IPX-123.nfo"), "gen")
		require.ErrorContains(t, stage.publish(context.Background(), orch, state, nil), "rollback in-place directory relocation")
	}
	for _, fault := range []string{"missing", "plan", "child", "move"} {
		stage, orch, state, src, _ := directoryMoveFixture(t)
		p := &pr260PublicationFaultOrganizer{Organizer: orch.organizer.(*organizer.Organizer)}
		switch fault {
		case "missing":
			orch.organizer = nil
		case "plan":
			p.planErr, orch.organizer = fail, p
		case "child":
			p.targetDir, orch.organizer = filepath.Join(src, "child"), p
		case "move":
			stage.fs = &directoryFaultFS{Fs: stage.fs, openErr: fail}
		}
		require.Error(t, stage.relocateInPlaceDirectory(context.Background(), orch, "", state))
	}
	stage, orch, _, src, target := directoryMoveFixture(t)
	origFS := stage.fs
	stage.fs = &directoryFaultFS{Fs: origFS, beforeRename: func(f, _ string) error {
		if f == src {
			_ = origFS.Rename(src, src+".owned")
			wfWrite(t, origFS, filepath.Join(src, "f.txt"), "f")
		}
		return nil
	}}
	_, err = stage.moveInPlaceDirectory(context.Background(), orch, "", src, target, stage.sourceDirIdentity)
	require.ErrorIs(t, err, errArtifactSourceChanged)
	st2, o2, _, s2, _ := directoryMoveFixture(t)
	o2.fs = &directoryFaultFS{Fs: st2.fs, probe: func(p string) error { return map[bool]error{true: fail}[p == s2] }}
	_, _, err = o2.prepareArtifact(context.Background(), st2.original)
	require.ErrorIs(t, err, fail)
	cache, home := t.TempDir(), t.TempDir()
	oldCache := artifactSweepUserCacheDir
	artifactSweepUserCacheDir = func() (string, error) { return cache, nil }
	t.Cleanup(func() { artifactSweepUserCacheDir = oldCache })
	for _, tc := range []struct{ h, w string }{{home, filepath.Join(home, "cache", "Javinizer", artifactStageSecretName)}, {"", filepath.Join(cache, "Javinizer", artifactStageSecretName)}} {
		t.Setenv("JAVINIZER_HOME", tc.h)
		got, e := defaultArtifactSweepSecretPath()
		require.True(t, e == nil && got == tc.w)
	}
	base := afero.NewOsFs()
	root := filepath.Join(t.TempDir(), artifactStageDirPrefix+"owned"+artifactStageQuarantineMark+"test")
	wfWrite(t, base, filepath.Join(root, "owned.bin"), "owned")
	id := artifactStageDirectoryIdentity(base, root)
	swapped := false
	swap := func(p string) error {
		if !swapped && p == root {
			info, _ := base.Stat(p)
			if e := base.Rename(p, p+".retained"); e != nil {
				return e
			}
			wfWrite(t, base, filepath.Join(p, "foreign.bin"), "foreign")
			s := info.ModTime().Add(time.Second)
			swapped = true
			return base.Chtimes(p, s, s)
		}
		return nil
	}
	err = removeArtifactTreeWithRetry(&hookFS{
		Fs: base,
		onOpen: func(p string) (afero.File, error) {
			f, e := base.Open(p)
			if e == nil && p == root && !swapped {
				if se := swap(p); se != nil {
					_ = f.Close()
					return nil, se
				}
			}
			return f, e
		},
		onRemoveAll: func(p string) error { _ = swap(p); return base.RemoveAll(p) },
	}, root, id)
	assert.Error(t, err)
}

var artifactStageTestSecret = []byte("0123456789abcdef-ARTIFACT-SWEEP-KEY")

func TestMain(m *testing.M) {
	old := artifactSweepSecretKey
	artifactSweepSecretKey = func() ([]byte, error) { return artifactStageTestSecret, nil }
	code := m.Run()
	artifactSweepSecretKey = old
	os.Exit(code)
}

func writeSweepKeyFixture(t *testing.T, body []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), artifactStageSecretName)
	require.NoError(t, os.WriteFile(p, body, 0o600))
	return p
}

func mustSweepStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	return info
}

func setSweepSeams(t *testing.T, liveness fsutil.ProcessLiveness, start *time.Time) {
	t.Helper()
	host, _ := os.Hostname()
	oldHost, oldLive, oldStart, oldSleep := artifactSweepHostname, artifactSweepLiveness, artifactSweepStartTime, artifactSweepSleep
	artifactSweepHostname, artifactSweepLiveness, artifactSweepStartTime, artifactSweepSleep = func() (string, error) { return host, nil }, func(int) fsutil.ProcessLiveness { return liveness }, func(int) *time.Time { return start }, func(time.Duration) {}
	t.Cleanup(func() {
		artifactSweepHostname, artifactSweepLiveness, artifactSweepStartTime, artifactSweepSleep = oldHost, oldLive, oldStart, oldSleep
	})
}

func seedStagingRoot(t *testing.T, fs afero.Fs, parent string, mutate func(*artifactStageManifest)) string {
	t.Helper()
	root, err := afero.TempDir(fs, parent, artifactStageDirPrefix)
	require.NoError(t, err)
	host, _ := os.Hostname()
	m := artifactStageManifest{Version: artifactStageManifestVer, Token: artifactStageManifestToken(root), PID: os.Getpid(), Hostname: host, CreatedAt: time.Now().UTC(), Directory: artifactStageDirectoryProofFromIdentity(artifactStageDirectoryIdentity(fs, root))}
	if mutate != nil {
		mutate(&m)
	}
	require.NoError(t, sealArtifactStageManifest(&m))
	body, _ := json.Marshal(&m)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(root, artifactStageManifestName), body, 0o600))
	wfWrite(t, fs, filepath.Join(root, ".source", "MIRD-281.mp4"), "payload")
	return root
}

func g3DirExists(t *testing.T, fs afero.Fs, p string) bool {
	ok, err := afero.DirExists(fs, p)
	require.NoError(t, err)
	return ok
}

type g3FakeKeyFile struct {
	info                        os.FileInfo
	statErr, writeErr, closeErr error
	writes                      int
	short, closed               bool
}

func (f *g3FakeKeyFile) Stat() (os.FileInfo, error) { return f.info, f.statErr }
func (f *g3FakeKeyFile) Write(p []byte) (int, error) {
	f.writes++
	if f.short {
		return 0, nil
	}
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return len(p), nil
}
func (f *g3FakeKeyFile) Close() error { f.closed = true; return f.closeErr }

type g3SizedInfo struct {
	os.FileInfo
	size int64
}

func (i g3SizedInfo) Size() int64 { return i.size }

func TestArtifactSweepSecretLoader(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX")
	}
	kp, old := filepath.Join(t.TempDir(), "Javinizer", artifactStageSecretName), artifactSweepSecretPath
	artifactSweepSecretPath = func() (string, error) { return kp, nil }
	t.Cleanup(func() { artifactSweepSecretPath = old })
	first, err := defaultArtifactSweepSecretKey()
	second, err2 := defaultArtifactSweepSecretKey()
	require.True(t, err == nil && err2 == nil && len(first) == artifactStageSecretBytes && string(first) == string(second) && mustSweepStat(t, kp).Mode().Perm() == 0o600)
	_ = os.WriteFile(kp, []byte("short"), 0o600)
	_, err = defaultArtifactSweepSecretKey()
	require.Error(t, err)
}

func TestArtifactSweepSecretLoader_PathFailure(t *testing.T) {
	old := artifactSweepSecretPath
	artifactSweepSecretPath = func() (string, error) { return "", errors.New("no cache") }
	t.Cleanup(func() { artifactSweepSecretPath = old })
	_, err := defaultArtifactSweepSecretKey()
	require.Error(t, err)
}

func TestArtifactSweepSecretLoader_FailureLegs(t *testing.T) {
	dir := t.TempDir()
	oldPath, oldMkdir, oldRand, oldCreate := artifactSweepSecretPath, artifactSweepMkdirAll, artifactSweepRand, artifactSweepCreateKey
	t.Cleanup(func() {
		artifactSweepSecretPath, artifactSweepMkdirAll, artifactSweepRand, artifactSweepCreateKey = oldPath, oldMkdir, oldRand, oldCreate
	})
	artifactSweepSecretPath = func() (string, error) { return filepath.Join(dir, "Javinizer", artifactStageSecretName), nil }
	artifactSweepMkdirAll = func(string, os.FileMode) error { return errors.New("mkdir") }
	_, err := defaultArtifactSweepSecretKey()
	require.ErrorContains(t, err, "create artifact sweep key dir")
	artifactSweepMkdirAll, artifactSweepRand = oldMkdir, func([]byte) (int, error) { return 0, errors.New("rand") }
	_, err = defaultArtifactSweepSecretKey()
	require.ErrorContains(t, err, "draw artifact sweep key")
	artifactSweepRand, artifactSweepCreateKey = oldRand, func(string) (artifactSweepKeyFile, error) { return nil, errors.New("create") }
	_, err = defaultArtifactSweepSecretKey()
	require.ErrorContains(t, err, "create artifact sweep key")
	info := mustSweepStat(t, writeSweepKeyFixture(t, []byte("fixture")))
	for _, tc := range []struct {
		file *g3FakeKeyFile
		want string
	}{
		{&g3FakeKeyFile{info: info, writeErr: errors.New("w")}, "write artifact sweep key"},
		{&g3FakeKeyFile{info: info, closeErr: errors.New("c")}, "close artifact sweep key"},
		{&g3FakeKeyFile{statErr: errors.New("s")}, "stat artifact sweep key"},
		{&g3FakeKeyFile{info: mustSweepStat(t, dir)}, "not a regular file"},
		{&g3FakeKeyFile{info: info, short: true}, "short write"},
	} {
		artifactSweepCreateKey = func(string) (artifactSweepKeyFile, error) { return tc.file, nil }
		_, err = defaultArtifactSweepSecretKey()
		require.True(t, err != nil && strings.Contains(err.Error(), tc.want) && tc.file.closed)
	}
}

func TestArtifactSweepSecretLoader_ConcurrentCreateWonKey(t *testing.T) {
	target := filepath.Join(t.TempDir(), "race", artifactStageSecretName)
	oldPath, oldPub := artifactSweepSecretPath, artifactSweepPublishKey
	t.Cleanup(func() { artifactSweepSecretPath, artifactSweepPublishKey = oldPath, oldPub })
	artifactSweepSecretPath = func() (string, error) { return target, nil }
	artifactSweepPublishKey = func(src, dst string) error {
		_ = os.WriteFile(dst, []byte("0123456789abcdef0123456789abcdef"), 0o600)
		return oldPub(src, dst)
	}
	got, err := defaultArtifactSweepSecretKey()
	require.True(t, err == nil && len(got) == artifactStageSecretBytes)
}

func TestArtifactStageSealed_NegativeLegs(t *testing.T) {
	m := &artifactStageManifest{Seal: strings.Repeat("ab", 32)}
	oldKey, oldMarshal := artifactSweepSecretKey, artifactSweepMarshal
	t.Cleanup(func() { artifactSweepSecretKey, artifactSweepMarshal = oldKey, oldMarshal })
	artifactSweepSecretKey = func() ([]byte, error) { return nil, errors.New("denied") }
	assert.False(t, artifactStageSealed(m))
	artifactSweepSecretKey = oldKey
	require.NoError(t, sealArtifactStageManifest(m))
	artifactSweepMarshal = func(any) ([]byte, error) { return nil, errors.New("encode") }
	assert.False(t, artifactStageSealed(m))
}

func TestArtifactStageReclaimable_MalformedManifestRetained(t *testing.T) {
	assert.False(t, artifactStageReclaimable(wfMemFS(t, map[string]string{"/stage/" + artifactStageManifestName: "{bad"}), "/stage"))
}

func TestArtifactStageQuarantineName_RandFallback(t *testing.T) {
	old := artifactSweepRand
	artifactSweepRand = func([]byte) (int, error) { return 0, errors.New("rand") }
	t.Cleanup(func() { artifactSweepRand = old })
	assert.Equal(t, "/lib/x"+artifactStageQuarantineMark+"0", artifactStageQuarantineName("/lib/x"))
}

func TestArtifactCleanup_RestatedSidecarPreservesSweepAssociation(t *testing.T) {
	base := afero.NewMemMapFs()
	setSweepSeams(t, fsutil.ProcessDead, nil)
	root := seedStagingRoot(t, base, "/lib", nil)
	attempts := 0
	fs := &hookFS{
		Fs: base,
		onRename: func(o, n string) error {
			if strings.HasSuffix(o, artifactStageProofSuffix) {
				return errors.New("denied")
			}
			return base.Rename(o, n)
		},
		onRemoveAll: func(p string) error {
			attempts++
			_ = base.Remove(filepath.Join(p, artifactStageManifestName))
			return errors.New("locked")
		},
	}
	(&artifactStage{fs: fs, root: root}).cleanup()
	assert.Equal(t, artifactRemoveAttempts, attempts)
	entries, _ := afero.ReadDir(base, "/lib")
	residue := ""
	for _, e := range entries {
		if e.IsDir() && strings.Contains(e.Name(), artifactStageQuarantineMark) {
			residue = filepath.Join("/lib", e.Name())
		}
	}
	require.True(t, residue != "" && readArtifactStageProof(base, residue))
	sweepArtifactStaging(base, "/lib")
	assert.False(t, g3DirExists(t, base, residue))
}

func TestSweepSecretReadPathAndCreateValidation(t *testing.T) {
	valid := []byte(strings.Repeat("k", artifactStageSecretBytes))
	key, err := readArtifactSweepSecret(writeSweepKeyFixture(t, valid))
	require.True(t, err == nil && string(key) == string(valid))
	_, err = readArtifactSweepSecret(filepath.Join(t.TempDir(), artifactStageSecretName))
	require.True(t, os.IsNotExist(err))
	_, err = readArtifactSweepSecret(writeSweepKeyFixture(t, append(valid, 'x')))
	require.ErrorContains(t, err, "corrupt")
	dirPath := filepath.Join(t.TempDir(), artifactStageSecretName)
	_ = os.Mkdir(dirPath, 0o700)
	_, err = readArtifactSweepSecret(dirPath)
	require.ErrorContains(t, err, "not a regular file")
	oldStat, oldRead, oldSec := artifactSweepStatKey, artifactSweepReadKey, secureArtifactSweepSecret
	t.Cleanup(func() {
		artifactSweepStatKey, artifactSweepReadKey, secureArtifactSweepSecret = oldStat, oldRead, oldSec
	})
	artifactSweepStatKey = func(*os.File) (os.FileInfo, error) { return nil, errors.New("s") }
	_, err = readArtifactSweepSecret(writeSweepKeyFixture(t, valid))
	require.ErrorContains(t, err, "stat artifact sweep key")
	artifactSweepStatKey, artifactSweepReadKey = oldStat, func(io.Reader) ([]byte, error) { return nil, errors.New("r") }
	_, err = readArtifactSweepSecret(writeSweepKeyFixture(t, valid))
	require.ErrorContains(t, err, "read artifact sweep key")
	artifactSweepReadKey, secureArtifactSweepSecret = oldRead, nil
	p := writeSweepKeyFixture(t, []byte("fixture"))
	require.NoError(t, validateArtifactSweepSecret(p, mustSweepStat(t, p)))
	secureArtifactSweepSecret = oldSec
	t.Setenv("JAVINIZER_HOME", "")
	oldCache, oldHome := artifactSweepUserCacheDir, artifactSweepUserHomeDir
	t.Cleanup(func() { artifactSweepUserCacheDir, artifactSweepUserHomeDir = oldCache, oldHome })
	artifactSweepUserHomeDir = func() (string, error) { return "/home", nil }
	for _, c := range []struct {
		v string
		e error
	}{{"/cache", nil}, {"", errors.New("no cache")}, {"", nil}} {
		artifactSweepUserCacheDir = func() (string, error) { return c.v, c.e }
		_, err = defaultArtifactSweepSecretPath()
		require.NoError(t, err)
	}
	artifactSweepUserCacheDir, artifactSweepUserHomeDir = func() (string, error) { return "", errors.New("c") }, func() (string, error) { return "", errors.New("h") }
	_, err = defaultArtifactSweepSecretPath()
	require.Error(t, err)
}

func TestArtifactSweepSecretCreate_RevalidatePublishedKey(t *testing.T) {
	for _, replaced := range []bool{true, false} {
		kp, oldPath, oldPub := filepath.Join(t.TempDir(), artifactStageSecretName), artifactSweepSecretPath, artifactSweepPublishKey
		artifactSweepSecretPath = func() (string, error) { return kp, nil }
		artifactSweepPublishKey = func(src, dst string) error {
			_ = oldPub(src, dst)
			_ = os.Remove(dst)
			if replaced {
				_ = os.WriteFile(dst, make([]byte, artifactStageSecretBytes), 0o600)
			}
			return nil
		}
		_, err := defaultArtifactSweepSecretKey()
		artifactSweepSecretPath, artifactSweepPublishKey = oldPath, oldPub
		require.Error(t, err)
	}
}

func TestSweepArtifactStagingRetentionAndFaults(t *testing.T) {
	setSweepSeams(t, fsutil.ProcessDead, nil)
	for _, seal := range []string{"", strings.Repeat("ab", 32), "abcd", strings.Repeat("zz", 32)} {
		fs := afero.NewMemMapFs()
		root, _ := afero.TempDir(fs, "/lib", artifactStageDirPrefix)
		host, _ := os.Hostname()
		body, _ := json.Marshal(&artifactStageManifest{Version: artifactStageManifestVer, Token: artifactStageManifestToken(root), PID: os.Getpid(), Hostname: host, CreatedAt: time.Now().UTC(), CompletedUnixNano: 1, Seal: seal})
		_ = afero.WriteFile(fs, filepath.Join(root, artifactStageManifestName), body, 0o600)
		sweepArtifactStaging(fs, "/lib")
		assert.True(t, g3DirExists(t, fs, root))
	}
	fs, root := afero.NewMemMapFs(), "/stage/"+artifactStageDirPrefix+"unsealed"
	_ = fs.MkdirAll(root, 0o755)
	oldKey := artifactSweepSecretKey
	artifactSweepSecretKey = func() ([]byte, error) { return nil, errors.New("denied") }
	writeArtifactStageManifest(fs, root)
	artifactSweepSecretKey = oldKey
	assert.False(t, artifactStageManifestReclaimable(fs, root))
	now, past := time.Now(), time.Now().Add(-time.Hour)
	for _, tc := range []struct {
		mut   func(*artifactStageManifest)
		live  fsutil.ProcessLiveness
		probe *time.Time
	}{
		{func(m *artifactStageManifest) { m.ProcessStartUnixNano = past.UnixNano() }, fsutil.ProcessAlive, &past},
		{func(m *artifactStageManifest) { m.ProcessStartUnixNano = past.UnixNano() }, fsutil.ProcessAlive, nil},
		{nil, fsutil.ProcessUnknown, &now},
		{func(m *artifactStageManifest) { m.ProcessStartUnixNano = 0 }, fsutil.ProcessAlive, &now},
		{func(m *artifactStageManifest) { m.Hostname = "other" }, fsutil.ProcessDead, &now},
		{func(m *artifactStageManifest) { m.Version = 99 }, fsutil.ProcessDead, &now},
		{func(m *artifactStageManifest) { m.PID = 0 }, fsutil.ProcessDead, &now},
		{func(m *artifactStageManifest) { m.Token = "diff" }, fsutil.ProcessDead, &now},
	} {
		mfs := afero.NewMemMapFs()
		r := seedStagingRoot(t, mfs, "/lib", tc.mut)
		setSweepSeams(t, tc.live, tc.probe)
		sweepArtifactStaging(mfs, "/lib")
		assert.True(t, g3DirExists(t, mfs, r))
	}
	sweepArtifactStaging(afero.NewMemMapFs(), "/missing")
	sweepArtifactStaging(nil, "/lib")
	sweepArtifactStaging(afero.NewMemMapFs(), " ")
	start := time.Now().Add(-time.Minute)
	oldHost, oldStart, oldMarshal := artifactSweepHostname, artifactSweepStartTime, artifactSweepMarshal
	t.Cleanup(func() {
		artifactSweepHostname, artifactSweepStartTime, artifactSweepMarshal = oldHost, oldStart, oldMarshal
	})
	artifactSweepHostname, artifactSweepStartTime = func() (string, error) { return "test-host", nil }, func(int) *time.Time { return &start }
	wfs, wr := afero.NewMemMapFs(), "/stage/"+artifactStageDirPrefix+"tok9"
	_ = wfs.MkdirAll(wr, 0o755)
	writeArtifactStageManifest(wfs, wr)
	writeArtifactStageProof(wfs, "/lib/absent")
	wfWrite(t, wfs, "/lib/broken/"+artifactStageManifestName, "{no")
	writeArtifactStageProof(wfs, "/lib/broken")
	seeded := seedStagingRoot(t, wfs, "/lib", func(m *artifactStageManifest) { m.CompletedUnixNano = 1 })
	writeArtifactStageProof(wfs, seeded)
	writeArtifactStageProof(&hookFS{Fs: wfs, onOpenFile: func(n string, fl int, perm os.FileMode) (afero.File, error) {
		if fl&(os.O_WRONLY|os.O_CREATE|os.O_APPEND) != 0 {
			return nil, errors.New("denied")
		}
		return wfs.OpenFile(n, fl, perm)
	}}, seeded)
	artifactSweepMarshal = func(any) ([]byte, error) { return nil, errors.New("encode") }
	writeArtifactStageManifest(wfs, "/stage")
	writeArtifactStageProof(wfs, seeded)
	artifactSweepMarshal = oldMarshal
	setSweepSeams(t, fsutil.ProcessDead, nil)
	b1, b2, b3, b4 := afero.NewMemMapFs(), afero.NewMemMapFs(), afero.NewMemMapFs(), afero.NewMemMapFs()
	r1, r2, r3, r4 := seedStagingRoot(t, b1, "/lib", nil), seedStagingRoot(t, b2, "/lib", nil), seedStagingRoot(t, b3, "/library", nil), seedStagingRoot(t, b4, "/lib", nil)
	sweepArtifactStaging(&hookFS{Fs: b1, onRemoveAll: func(string) error { return errors.New("sharing") }}, "/lib")
	sweepArtifactStaging(&hookFS{Fs: b2, onRename: func(string, string) error { return errors.New("denied") }}, "/lib")
	(&artifactStage{fs: &hookFS{Fs: b3, onRename: func(o, n string) error {
		if o == r3 {
			return errors.New("denied")
		}
		return b3.Rename(o, n)
	}}, root: r3}).cleanup()
	sweepArtifactStaging(b3, "/library")
	replanted := false
	sweepArtifactStaging(&hookFS{Fs: b4, onRename: func(o, n string) error {
		if err := b4.Rename(o, n); err != nil {
			return err
		}
		if !replanted && filepath.Clean(o) == filepath.Clean(r4) {
			replanted = true
			wfWrite(t, b4, filepath.Join(o, "foreign.bin"), "f")
		}
		return nil
	}}, "/lib")
	assert.True(t, !g3DirExists(t, b1, r1) && g3DirExists(t, b2, r2) && !g3DirExists(t, b3, r3) && g3DirExists(t, b4, r4))
	for _, tc := range []struct{ fireOn, wantCalls int }{{4, 6}, {7, 7}} {
		bm := afero.NewMemMapFs()
		rm := seedStagingRoot(t, bm, "/lib", nil)
		q := artifactStageQuarantineName(rm)
		_ = bm.Rename(rm, q)
		calls := 0
		sweepArtifactStaging(&hookLstaterFS{hookFS: hookFS{Fs: bm}, onLstat: func(name string) (os.FileInfo, bool, error) {
			info, err := bm.Stat(name)
			if filepath.Clean(name) == filepath.Clean(q) {
				if calls++; err == nil && calls == tc.fireOn {
					info = g3SizedInfo{info, info.Size() + 4096}
				}
				return info, true, err
			}
			return info, false, err
		}}, "/lib")
		assert.True(t, calls == tc.wantCalls && g3DirExists(t, bm, q))
	}
	if runtime.GOOS != "windows" {
		bo, parent := afero.NewOsFs(), t.TempDir()
		seedStagingRoot(t, bo, parent, nil)
		done := false
		swap := func(name string) {
			if done || !strings.HasSuffix(strings.SplitN(name, ".jv-stage.", 2)[0], artifactStageProofSuffix) {
				return
			}
			done = true
			r := strings.TrimSuffix(name, artifactStageProofSuffix)
			near := r + ".swapside"
			_ = bo.MkdirAll(near, 0o755)
			_ = afero.WriteFile(bo, filepath.Join(near, "foreign.bin"), []byte("f"), 0o644)
			_ = bo.RemoveAll(r)
			_ = bo.Rename(near, r)
		}
		sweepArtifactStaging(&hookLstaterFS{
			hookFS: hookFS{Fs: bo, onOpen: func(n string) (afero.File, error) {
				f, e := bo.Open(n)
				if e == nil {
					swap(n)
				}
				return f, e
			}},
			onLstat: func(n string) (os.FileInfo, bool, error) { swap(n); return bo.(afero.Lstater).LstatIfPossible(n) },
		}, parent)
	}
	bf, parent := afero.NewOsFs(), t.TempDir()
	rf := seedStagingRoot(t, bf, parent, nil)
	qf := artifactStageQuarantineName(rf)
	_ = bf.Rename(rf, qf)
	opened, probes, removals := false, 0, 0
	sweepArtifactStaging(&hookLstaterFS{
		hookFS: hookFS{
			Fs: bf,
			onOpen: func(p string) (afero.File, error) {
				opened = opened || p == artifactStageProofPath(qf)
				return bf.Open(p)
			},
			onRemoveAll: func(p string) error { removals++; return bf.RemoveAll(p) },
		},
		onLstat: func(p string) (os.FileInfo, bool, error) {
			if filepath.Clean(p) == filepath.Clean(qf) && opened {
				if probes++; probes == 2 {
					return nil, false, errors.New("unavail")
				}
			}
			return bf.(afero.Lstater).LstatIfPossible(p)
		},
	}, parent)
	assert.True(t, probes == 2 && removals == 0)
	sweepArtifactStaging(bf, parent)
	assert.False(t, g3DirExists(t, bf, qf))
}

type symlinkModeInfo struct{ os.FileInfo }

func (symlinkModeInfo) Mode() os.FileMode { return os.ModeSymlink | 0o777 }

type weakIdentityInfo struct{ os.FileInfo }

func (weakIdentityInfo) Sys() any { return nil }

type weakIdentityProbeFs struct {
	afero.Fs
	path string
}

func (f *weakIdentityProbeFs) weaken(n string, i os.FileInfo) os.FileInfo {
	if filepath.Clean(n) == filepath.Clean(f.path) && i != nil {
		return weakIdentityInfo{i}
	}
	return i
}
func (f *weakIdentityProbeFs) Stat(n string) (os.FileInfo, error) {
	i, e := f.Fs.Stat(n)
	return f.weaken(n, i), e
}
func (f *weakIdentityProbeFs) LstatIfPossible(n string) (os.FileInfo, bool, error) {
	if l, ok := f.Fs.(afero.Lstater); ok {
		i, u, e := l.LstatIfPossible(n)
		return f.weaken(n, i), u, e
	}
	i, e := f.Fs.Stat(n)
	return f.weaken(n, i), false, e
}

func g3SwapReplace(t *testing.T, base afero.Fs, p string, body []byte, orig os.FileInfo) {
	t.Helper()
	aside := p + ".retained"
	require.NoError(t, base.Rename(p, aside))
	t.Cleanup(func() { _ = base.Remove(aside) })
	require.NoError(t, afero.WriteFile(base, p, body, 0o644))
	require.NoError(t, base.Chtimes(p, orig.ModTime(), orig.ModTime()))
}

func g3SymlinkSwapAside(t *testing.T, base afero.Fs, p string) string {
	t.Helper()
	aside := p + ".retained"
	require.NoError(t, base.Rename(p, aside))
	require.NoError(t, os.Symlink(aside, p))
	return aside
}

type g3IDEnv struct {
	base                              afero.Fs
	root, src, sub, part, other, dest string
	org                               *organizer.Organizer
	counting                          *pr260PublicationFaultOrganizer
	ledger                            *completeCallFaultLog
	orch                              *applyOrchImpl
	stage                             *artifactStage
}

func g3SetupIDStage(t *testing.T, slug string, move bool, pre func(afero.Fs, string, string, string)) *g3IDEnv {
	t.Helper()
	db, _ := pr260ArtifactDB(t)
	mv := pr260FencedMovie(t, db, slug, "")
	base, root, src, sub, part, oth, match := pr260FencedFiles(t, slug)
	if pre != nil {
		pre(base, src, sub, part)
	}
	dest, org, ledger := filepath.Join(root, "library"), g3VerifiedOrg(base, true), &completeCallFaultLog{}
	cnt := &pr260PublicationFaultOrganizer{Organizer: org}
	orch := &applyOrchImpl{fs: base, organizer: cnt, revertLog: ledger}
	st, _, err := orch.prepareArtifact(context.Background(), g3VerifiedCmd(mv.ContentID, match, dest, move, organizer.LinkModeNone))
	require.NoError(t, err)
	st.original.Movie = &mv
	t.Cleanup(st.cleanup)
	return &g3IDEnv{base, root, src, sub, part, oth, dest, org, cnt, ledger, orch, st}
}

func TestArtifactSourceIdentityOsFsRenameSwapChangesInode(t *testing.T) {
	base, p := afero.NewOsFs(), filepath.Join(t.TempDir(), "m.mp4")
	wfWrite(t, base, p, "video")
	info := g3Stat(t, base, p)
	id := captureArtifactSourceIdentity(base, p, info)
	if !id.hasDevIno {
		t.Skip("no dev/inode")
	}
	assert.True(t, id.matches(base, p, g3Stat(t, base, p)))
	g3SwapReplace(t, base, p, []byte("VIDEO"), info)
	assert.False(t, id.matches(base, p, g3Stat(t, base, p)))
}

func TestDeferredSourceIdentityReplacementAndUntouched(t *testing.T) {
	for _, tc := range []struct {
		name, target, foreign string
		move, devIno          bool
		mutate                func(*testing.T, *g3IDEnv, string, os.FileInfo)
	}{
		{"move_rename_swap", "src", "VIDEO", true, true, func(t *testing.T, e *g3IDEnv, p string, i os.FileInfo) {
			g3SwapReplace(t, e.base, p, []byte("VIDEO"), i)
		}},
		{"move_size_change", "src", "longer repl", true, false, func(t *testing.T, e *g3IDEnv, p string, _ os.FileInfo) { wfWrite(t, e.base, p, "longer repl") }},
		{"move_mtime_shift", "src", "VIDEO", true, false, func(t *testing.T, e *g3IDEnv, p string, i os.FileInfo) {
			wfWrite(t, e.base, p, "VIDEO")
			s := i.ModTime().Add(2 * time.Hour)
			require.NoError(t, e.base.Chtimes(p, s, s))
		}},
		{"copy_replaced", "src", "repl video", false, false, func(t *testing.T, e *g3IDEnv, p string, _ os.FileInfo) { wfWrite(t, e.base, p, "repl video") }},
		{"subtitle_replaced", "sub", "SUBTITLE", true, true, func(t *testing.T, e *g3IDEnv, p string, i os.FileInfo) {
			g3SwapReplace(t, e.base, p, []byte("SUBTITLE"), i)
		}},
		{"sibling_replaced", "part", "PART-TWO", true, true, func(t *testing.T, e *g3IDEnv, p string, i os.FileInfo) {
			g3SwapReplace(t, e.base, p, []byte("PART-TWO"), i)
		}},
	} {
		e := g3SetupIDStage(t, "id-"+tc.name, tc.move, nil)
		target := map[string]string{"src": e.src, "sub": e.sub, "part": e.part}[tc.target]
		adm := g3Stat(t, e.base, target)
		if tc.devIno && !captureArtifactSourceIdentity(e.base, target, adm).hasDevIno {
			t.Skip("no dev/inode")
		}
		tc.mutate(t, e, target, adm)
		_, err := g3PubStaged(t, e.orch, e.org, e.stage, e.src, tc.move)
		require.ErrorIs(t, err, errArtifactSourceChanged, tc.name)
		require.False(t, e.stage.sourceCleanupArmed || e.stage.directOriginArmed)
		pr260AssertNoFinals(t, e.base, e.dest)
		g3Eq(t, e.base, target, tc.foreign)
	}
	e := g3SetupIDStage(t, "untouched", true, nil)
	require.True(t, e.stage.sourceIdentity.known && len(e.stage.siblings) == 2)
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" || runtime.GOOS == "windows" {
		require.True(t, e.stage.sourceIdentity.hasDevIno)
	}
	_, err := g3PubStaged(t, e.orch, e.org, e.stage, e.src, true)
	require.NoError(t, err)
	g3Gone(t, e.base, e.src, e.sub, e.part)
	wfExist(t, e.base, e.other)
}

func TestDeferredSourceIdentitySymlinkAndProbeGuards(t *testing.T) {
	for _, tc := range []struct {
		name, target string
		wantExec     int32
	}{{"symlink_source", "src", 0}, {"symlink_sibling", "part", 1}, {"probe_fail_source", "src", 0}, {"probe_fail_sibling", "part", 1}} {
		e := g3SetupIDStage(t, "id-"+tc.name, true, nil)
		target := map[string]string{"src": e.src, "part": e.part}[tc.target]
		if strings.HasPrefix(tc.name, "symlink_") {
			if !pr260LinkSupported(t, organizer.LinkModeSoft, target) {
				continue
			}
			g3SymlinkSwapAside(t, e.base, target)
		} else {
			e.stage.fs = &weakIdentityProbeFs{e.base, target}
		}
		_, err := g3PubStaged(t, e.orch, e.org, e.stage, e.src, true)
		require.True(t, errors.Is(err, errArtifactSourceChanged) && atomic.LoadInt32(&e.counting.execCount) == tc.wantExec)
		pr260AssertNoFinals(t, e.base, e.dest)
	}
	for _, sym := range []bool{true, false} {
		slug := map[bool]string{true: "ip-sym", false: "ip-probe"}[sym]
		db, _ := pr260ArtifactDB(t)
		mv := pr260FencedMovie(t, db, slug, "")
		base, root, _, _, _, _, match := pr260FencedFiles(t, slug)
		iso := filepath.Join(root, "only-video")
		sa := filepath.Join(iso, mv.ID+".mp4")
		wfWrite(t, base, sa, "isolated media")
		if sym && !pr260LinkSupported(t, organizer.LinkModeSoft, sa) {
			continue
		}
		match.Path, match.Name, match.MovieID = sa, filepath.Base(sa), mv.ID
		orch := pr260RealApply(base, &mv, organizer.MediaFormatConfig{}, nil, false)
		cnt := &pr260PublicationFaultOrganizer{Organizer: g3NewOrg(t, base, "renamed-folder", "<ID>", operationmode.OperationModeInPlace, false, true)}
		orch.organizer = cnt
		st, _, err := orch.prepareArtifact(context.Background(), pr260FencedCommand(&mv, match, iso, pr260FencedCounter(t, db), operationmode.OperationModeInPlace, false, true, organizer.LinkModeNone, false, false))
		require.NoError(t, err)
		defer st.cleanup()
		if sym {
			g3SymlinkSwapAside(t, base, sa)
		} else {
			st.fs = &weakIdentityProbeFs{base, sa}
		}
		require.ErrorIs(t, st.publish(context.Background(), orch, &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: st.stagedSource, InPlaceRenamed: true}}, nil), errArtifactSourceChanged)
	}
	b, r, s, _, _, _, m := pr260FencedFiles(t, "admit-sym-src")
	if pr260LinkSupported(t, organizer.LinkModeSoft, s) {
		g3SymlinkSwapAside(t, b, s)
		cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "admit-sym-src"}, m, filepath.Join(r, "pub"))
		cmd.Organize.Skip = false
		_, _, err := (&applyOrchImpl{fs: b}).prepareArtifact(context.Background(), cmd)
		require.ErrorContains(t, err, "non-regular source")
		b2, r2, _, sb2, _, _, m2 := pr260FencedFiles(t, "admit-sym-sib")
		g3SymlinkSwapAside(t, b2, sb2)
		cmd2 := pr260ArtifactFailureCommand(&models.Movie{ContentID: "admit-sym-sib"}, m2, filepath.Join(r2, "pub"))
		cmd2.Organize.Skip = false
		st2, _, err := (&applyOrchImpl{fs: b2, organizer: subtitleStagingOrganizer(b2)}).prepareArtifact(context.Background(), cmd2)
		require.True(t, err == nil && len(st2.siblings) == 1 && st2.siblings[0].sourcePath != sb2)
		st2.cleanup()
		e3 := g3SetupIDStage(t, "def-sub-sym", true, func(fs afero.Fs, _, sub, _ string) { g3SymlinkSwapAside(t, fs, sub) })
		_, err = g3PubStaged(t, e3.orch, e3.org, e3.stage, e3.src, true)
		require.NoError(t, err)
		g3Gone(t, e3.base, e3.src, e3.part)
	}
	osfs, p := afero.NewOsFs(), filepath.Join(t.TempDir(), "m.mp4")
	wfWrite(t, osfs, p, "video")
	strong := captureArtifactSourceIdentity(osfs, p, g3Stat(t, osfs, p))
	if strong.hasDevIno {
		require.ErrorIs(t, (&artifactStage{fs: &weakIdentityProbeFs{osfs, p}}).revalidateAdmittedSource(p, strong), errArtifactSourceChanged)
		require.NoError(t, (&artifactStage{fs: &weakIdentityProbeFs{osfs, p + ".other"}}).revalidateAdmittedSource(p, strong))
	}
	mem := wfMemFS(t, map[string]string{"/w.mp4": "video"})
	require.NoError(t, (&artifactStage{fs: &weakIdentityProbeFs{mem, "/w.mp4"}}).revalidateAdmittedSource("/w.mp4", captureArtifactSourceIdentity(mem, "/w.mp4", g3Stat(t, mem, "/w.mp4"))))
	for _, move := range []bool{true, false} {
		e := g3SetupIDStage(t, map[bool]string{true: "pre-m", false: "pre-c"}[move], move, func(fs afero.Fs, _, sub, _ string) { require.NoError(t, fs.Remove(sub)) })
		wfWrite(t, e.base, e.sub, "late subtitle")
		g3SwapReplace(t, e.base, e.sub, []byte("swap payload"), g3Stat(t, e.base, e.sub))
		state, err := g3PubStaged(t, e.orch, e.org, e.stage, e.src, move)
		require.True(t, err == nil && state.organizeResult.Subtitles[0].Skipped)
		g3Eq(t, e.base, e.sub, "swap payload")
	}
}

func verifiedStagePublish(t *testing.T, orch *applyOrchImpl, org organizer.OrganizerInterface, _ afero.Fs, _, source, _ string, _ models.FileMatchInfo, cmd ApplyCmd) (*artifactStage, *applyPipelineState, error) {
	t.Helper()
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	state, err := g3PubStaged(t, orch, org, stage, source, true)
	return stage, state, err
}

func g3VerifiedMemFixture(t *testing.T, slug string) (afero.Fs, string, string, string, string, string, models.FileMatchInfo) {
	t.Helper()
	root := filepath.FromSlash("/" + slug)
	d := filepath.Join(root, "incoming")
	src, sub, part, oth := filepath.Join(d, "movie.mp4"), filepath.Join(d, "movie.srt"), filepath.Join(d, "movie-cd2.mp4"), filepath.Join(d, "do-not-touch.txt")
	return wfMemFS(t, map[string]string{src: "video", sub: "subtitle", part: "part two", oth: "unrelated"}), root, src, sub, part, oth, models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4"}
}

func g3VerifiedOrg(fs afero.Fs, subs bool) *organizer.Organizer {
	cfg := &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}
	if subs {
		cfg.MoveSubtitles, cfg.SubtitleExtensions = true, []string{".srt"}
	}
	return organizer.NewOrganizer(fs, cfg, template.NewEngine(), nil)
}

func g3VerifiedCmd(id string, match models.FileMatchInfo, dest string, move bool, link organizer.LinkMode) ApplyCmd {
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: id}, match, dest)
	cmd.Organize.Skip, cmd.Organize.MoveFiles, cmd.Organize.LinkMode, cmd.Download = false, move, link, false
	return cmd
}

func TestDeferredVerifiedPrimarySourceGuards(t *testing.T) {
	for _, tc := range []struct {
		name string
		move bool
		link organizer.LinkMode
	}{{"move", true, organizer.LinkModeNone}, {"copy", false, organizer.LinkModeNone}, {"hardlink", false, organizer.LinkModeHard}} {
		base, root, src, _, _, _, match := pr260FencedFiles(t, "v-"+tc.name)
		dest, aside, real := filepath.Join(root, "library"), filepath.Join(root, "incoming", "aside.mp4"), g3VerifiedOrg(base, false)
		flt := &pr260PublicationFaultOrganizer{Organizer: real, preExecute: func(*organizer.OrganizePlan) {
			_ = base.Rename(src, aside)
			_ = afero.WriteFile(base, src, []byte("repl"), 0o644)
		}}
		st, _, err := verifiedStagePublish(t, &applyOrchImpl{fs: base, organizer: flt}, real, base, root, src, dest, match, g3VerifiedCmd("v-"+tc.name, match, dest, tc.move, tc.link))
		defer st.cleanup()
		require.True(t, errors.Is(err, fsutil.ErrTakeAsideForeign) && errors.Is(err, errArtifactSourceChanged))
		g3Body(t, base, map[string]string{aside: "video", src: "repl"})
		pr260AssertNoFinals(t, base, dest)
	}
	for _, move := range []bool{true, false} {
		base, root, src, _, _, _, match := g3VerifiedMemFixture(t, map[bool]string{true: "plant-m", false: "swap-c"}[move])
		dest, fired := filepath.Join(root, "library"), false
		fs := &hookFS{
			Fs: base,
			onRename: func(o, n string) error {
				e := base.Rename(o, n)
				if move && e == nil && !fired && filepath.Clean(o) == filepath.Clean(src) {
					fired = true
					_ = afero.WriteFile(base, src, []byte("planted"), 0o644)
				}
				return e
			},
			onOpenFile: func(n string, fl int, perm os.FileMode) (afero.File, error) {
				if !move && !fired && strings.Contains(n, ".nrstg.") {
					fired = true
					_ = base.Remove(src)
					_ = afero.WriteFile(base, src, []byte("repl-diff-len"), 0o644)
				}
				return base.OpenFile(n, fl, perm)
			},
		}
		org := g3VerifiedOrg(fs, move)
		st, _, err := verifiedStagePublish(t, &applyOrchImpl{fs: fs, organizer: org}, org, fs, root, src, dest, match, g3VerifiedCmd("v-mid", match, dest, move, organizer.LinkModeNone))
		defer st.cleanup()
		require.True(t, err == nil && fired)
		g3Body(t, base, map[string]string{filepath.Join(dest, "movie", "movie.mp4"): "video", src: map[bool]string{true: "planted", false: "repl-diff-len"}[move]})
	}
}

func TestDeferredVerifiedSubtitleGuards(t *testing.T) {
	for _, move := range []bool{true, false} {
		base, root, src, _, _, _, match := g3VerifiedMemFixture(t, map[bool]string{true: "frz-m", false: "frz-c"}[move])
		dest, late, org, ledger := filepath.Join(root, "library"), filepath.Join(filepath.Dir(src), "movie.jpn.srt"), g3VerifiedOrg(base, true), &completeCallFaultLog{}
		calls := 0
		flt := &pr260PublicationFaultOrganizer{Organizer: org, onSubPlan: func(*organizer.OrganizePlan) {
			if calls++; calls == 1 {
				_ = afero.WriteFile(base, late, []byte("late subtitle"), 0o644)
			}
		}}
		st, _, err := verifiedStagePublish(t, &applyOrchImpl{fs: base, organizer: flt, revertLog: ledger}, org, base, root, src, dest, match, g3VerifiedCmd("frz", match, dest, move, organizer.LinkModeNone))
		defer st.cleanup()
		require.NoError(t, err)
		wfNoExist(t, base, filepath.Join(dest, "movie", "movie.jpn.srt"))
		g3Body(t, base, map[string]string{late: "late subtitle", filepath.Join(dest, "movie", "movie.srt"): "subtitle"})
		b2, r2, s2, sb2, _, _, m2 := pr260FencedFiles(t, map[bool]string{true: "sw-m", false: "sw-c"}[move])
		d2, aside, real := filepath.Join(r2, "library"), filepath.Join(r2, "incoming", "aside.srt"), g3VerifiedOrg(b2, true)
		f2 := &pr260PublicationFaultOrganizer{Organizer: real, preExecute: func(*organizer.OrganizePlan) {
			_ = b2.Rename(sb2, aside)
			_ = afero.WriteFile(b2, sb2, []byte("repl sub"), 0o644)
		}}
		st2, stState, err := verifiedStagePublish(t, &applyOrchImpl{fs: b2, organizer: f2}, real, b2, r2, s2, d2, m2, g3VerifiedCmd("sw", m2, d2, move, organizer.LinkModeNone))
		defer st2.cleanup()
		if move {
			require.ErrorIs(t, err, errArtifactSourceChanged)
			pr260AssertNoFinals(t, b2, d2)
		} else {
			require.True(t, err == nil && errors.Is(stState.organizeResult.Subtitles[0].Error, errArtifactSourceChanged))
		}
		g3Body(t, b2, map[string]string{sb2: "repl sub", aside: "subtitle"})
	}
	for _, kind := range []string{"plant", "claim_stat", "open_fault"} {
		base, root, src, sub, _, _, match := g3VerifiedMemFixture(t, "sub-"+kind)
		dest, armed, taken, fired := filepath.Join(root, "library"), false, false, false
		fs := &hookLstaterFS{
			hookFS: hookFS{
				Fs: base,
				onRename: func(o, n string) error {
					e := base.Rename(o, n)
					if e == nil && filepath.Clean(o) == filepath.Clean(sub) {
						taken = true
						if kind == "plant" && !fired {
							fired = true
							_ = afero.WriteFile(base, sub, []byte("planted sub"), 0o644)
						}
					}
					return e
				},
				onOpen: func(n string) (afero.File, error) {
					if kind == "open_fault" && armed && !fired && filepath.Clean(n) == filepath.Clean(sub) {
						fired = true
						return nil, errors.New("source open fault")
					}
					return base.Open(n)
				},
			},
			onLstat: func(n string) (os.FileInfo, bool, error) {
				if kind == "claim_stat" && taken && !fired && strings.HasPrefix(filepath.Clean(n), filepath.Clean(sub)+".vac.") {
					fired = true
					return nil, false, errors.New("claim stat fault")
				}
				i, e := base.Stat(n)
				return i, false, e
			},
		}
		real := g3VerifiedOrg(fs, true)
		var org organizer.OrganizerInterface = real
		if kind == "open_fault" {
			org = &pr260PublicationFaultOrganizer{Organizer: real, preExecute: func(*organizer.OrganizePlan) { armed = true }}
		}
		st, state, err := verifiedStagePublish(t, &applyOrchImpl{fs: fs, organizer: org}, real, fs, root, src, dest, match, g3VerifiedCmd("sub-"+kind, match, dest, kind != "open_fault", organizer.LinkModeNone))
		defer st.cleanup()
		require.True(t, err == nil && fired)
		seat := state.organizeResult.Subtitles[0]
		if kind == "plant" {
			assert.True(t, seat.Moved)
		} else {
			require.ErrorContains(t, seat.Error, map[string]string{"claim_stat": "inspect the taken claim", "open_fault": "open source"}[kind])
		}
	}
}

func TestDeferredCopyPublishesAdmittedSubtitleDespitePostOpenSwap(t *testing.T) {
	base, root, src, sub, _, _, match := pr260FencedFiles(t, "verified-sub-open-swap")
	dest, aside, armed, fired := filepath.Join(root, "library"), filepath.Join(root, "incoming", "swapped-aside.srt"), false, false
	fs := &hookFS{Fs: base, onOpen: func(n string) (afero.File, error) {
		f, e := openSwapPinnedSource(base, n)
		if e == nil && armed && !fired && filepath.Clean(n) == filepath.Clean(sub) {
			fired = true
			_ = base.Rename(sub, aside)
			_ = afero.WriteFile(base, sub, []byte("replacement subtitle"), 0o644)
		}
		return f, e
	}}
	real := g3VerifiedOrg(fs, true)
	st, state, err := verifiedStagePublish(t, &applyOrchImpl{fs: fs, organizer: &pr260PublicationFaultOrganizer{Organizer: real, preExecute: func(*organizer.OrganizePlan) { armed = true }}}, real, fs, root, src, dest, match, g3VerifiedCmd("verified-sub-open-swap", match, dest, false, organizer.LinkModeNone))
	defer st.cleanup()
	require.True(t, err == nil && fired)
	seat, target := state.organizeResult.Subtitles[0], filepath.Join(dest, "movie", "movie.srt")
	if runtime.GOOS == "windows" {
		require.ErrorIs(t, seat.Error, errArtifactSourceChanged)
	} else {
		require.True(t, seat.Copied && wfRead(t, base, target) == "subtitle")
	}
	g3Body(t, base, map[string]string{sub: "replacement subtitle", aside: "subtitle"})
}

func TestDeferredSourceProofUnits(t *testing.T) {
	assert.True(t, (*artifactStage)(nil).siblingSourceProofs() == nil && (&artifactStage{}).siblingSourceProofs() == nil && (*artifactStage)(nil).deferredSourceProof() == nil && (&artifactStage{}).deferredSourceProof() == nil)
	base := wfMemFS(t, map[string]string{"/src/m.srt": "admitted sub", "/src/other.srt": "other sub", "/src/m.mp4": "mm", "/src/other.mp4": "other"})
	sI, sO, mI, mO := g3Stat(t, base, "/src/m.srt"), g3Stat(t, base, "/src/other.srt"), g3Stat(t, base, "/src/m.mp4"), g3Stat(t, base, "/src/other.mp4")
	st := &artifactStage{fs: base, sourcePath: "/src/m.mp4", sourceIdentity: captureArtifactSourceIdentity(base, "/src/m.mp4", mI), siblings: []artifactSibling{{sourcePath: "/src/m.srt", identity: captureArtifactSourceIdentity(base, "/src/m.srt", sI)}, {sourcePath: "/src/unpinned.srt"}}}
	proofs := st.siblingSourceProofs()
	require.Len(t, proofs, 1)
	assert.NoError(t, proofs[filepath.Clean("/src/m.srt")]("/src/m.srt", sI))
	require.ErrorIs(t, proofs[filepath.Clean("/src/m.srt")]("/src/other.srt", sO), errArtifactSourceChanged)
	proof := st.deferredSourceProof()
	assert.NoError(t, proof("/src/m.mp4", mI))
	require.ErrorIs(t, proof("/src/other.mp4", mO), errArtifactSourceChanged)
}
