package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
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
