package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type allocationFailureFS struct {
	afero.Fs
	parent, dest                                 string
	parentMkdir, parentTemp, destMkdir, destTemp error
}

func (f *allocationFailureFS) MkdirAll(path string, perm os.FileMode) error {
	if filepath.Clean(path) == f.parent && f.parentMkdir != nil {
		return f.parentMkdir
	}
	if filepath.Clean(path) == f.dest && f.destMkdir != nil {
		return f.destMkdir
	}
	return f.Fs.MkdirAll(path, perm)
}

func (f *allocationFailureFS) Mkdir(path string, perm os.FileMode) error {
	if strings.HasPrefix(filepath.Base(path), artifactStageDirPrefix) {
		if filepath.Dir(path) == f.parent && f.parentTemp != nil {
			return f.parentTemp
		}
		if filepath.Dir(path) == f.dest && f.destTemp != nil {
			return f.destTemp
		}
	}
	return f.Fs.Mkdir(path, perm)
}

func TestAllocateArtifactStageFallbackBoundaries(t *testing.T) {
	ioErr := errors.New("unrelated filesystem failure")
	for _, tc := range []struct {
		name                                         string
		parentMkdir, parentTemp, destMkdir, destTemp error
		wantErr                                      error
		fallback                                     bool
	}{
		{name: "writable parent"},
		{name: "read-only filesystem", parentTemp: syscall.EROFS, fallback: true},
		{name: "denied parent mkdir", parentMkdir: os.ErrPermission, fallback: true},
		{name: "parent mkdir unrelated error", parentMkdir: ioErr, wantErr: ioErr},
		{name: "unwritable destination", parentTemp: os.ErrPermission, destMkdir: ioErr, wantErr: ioErr},
		{name: "destination temp failure", parentTemp: os.ErrPermission, destTemp: ioErr, wantErr: ioErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := filepath.Join(string(filepath.Separator), "library")
			dest := filepath.Join(parent, "movie")
			fs := &allocationFailureFS{Fs: afero.NewMemMapFs(), parent: parent, dest: dest, parentMkdir: tc.parentMkdir, parentTemp: tc.parentTemp, destMkdir: tc.destMkdir, destTemp: tc.destTemp}
			root, err := allocateArtifactStage(fs, dest)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				require.Empty(t, root)
				return
			}
			require.NoError(t, err)
			wantParent := parent
			if tc.fallback {
				wantParent = dest
			}
			require.Equal(t, wantParent, filepath.Dir(root))
			require.True(t, strings.HasPrefix(filepath.Base(root), artifactStageDirPrefix))
		})
	}
	fs := &allocationFailureFS{Fs: afero.NewMemMapFs(), parent: string(filepath.Separator), parentTemp: os.ErrPermission}
	root, err := allocateArtifactStage(fs, string(filepath.Separator))
	require.ErrorIs(t, err, os.ErrPermission)
	require.Empty(t, root)
}

type stagingPlacementFS struct {
	afero.Fs
	tempErrors          map[string]error
	statErrors          map[string]error
	mountRoot           string
	crossDeviceAttempts int
}

func (f *stagingPlacementFS) Mkdir(path string, mode os.FileMode) error {
	if strings.HasPrefix(filepath.Base(path), artifactStageDirPrefix) {
		if err := f.tempErrors[filepath.Dir(path)]; err != nil {
			return err
		}
	}
	return f.Fs.Mkdir(path, mode)
}

func (f *stagingPlacementFS) Stat(path string) (os.FileInfo, error) {
	if err := f.statErrors[path]; err != nil {
		return nil, err
	}
	return f.Fs.Stat(path)
}

func (f *stagingPlacementFS) Rename(source, target string) error {
	inside := func(path string) bool {
		rel, err := filepath.Rel(f.mountRoot, path)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	if f.mountRoot != "" && strings.Contains(source, artifactStageDirPrefix) && !inside(source) && inside(target) {
		f.crossDeviceAttempts++
		return &os.LinkError{Op: "rename", Old: source, New: target, Err: syscall.EXDEV}
	}
	return f.Fs.Rename(source, target)
}

func (f *stagingPlacementFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	if fs, ok := f.Fs.(afero.Lstater); ok {
		return fs.LstatIfPossible(path)
	}
	info, err := f.Fs.Stat(path)
	return info, false, err
}

type stagingPlacementPlanner struct {
	*organizer.Organizer
	plan  *organizer.OrganizePlan
	err   error
	calls int
}

func (p *stagingPlacementPlanner) PlanOrganize(context.Context, organizer.OrganizeCmd) (*organizer.OrganizePlan, error) {
	p.calls++
	return p.plan, p.err
}

func TestArtifactStagePlannedDestinationBoundaries(t *testing.T) {
	unexpected := errors.New("staging IO failure")
	planFailure := errors.New("planning failed")
	childFailure := errors.New("child allocation failed")
	for _, tc := range []struct {
		name                                string
		rootErr, planErr, childErr, statErr error
		path                                string
		noPlanner, nilPlan, makeFile        bool
		wantErr                             error
		wantMessage, wantParent             string
	}{
		{name: "writable root and child", path: "child", wantParent: "child"},
		{name: "read-only root", rootErr: os.ErrPermission, path: "child", wantParent: "child"},
		{name: "read-only mount", rootErr: syscall.EROFS, path: "child", wantParent: "child"},
		{name: "unused root allocation failure", rootErr: unexpected, path: "child", wantParent: "child"},
		{name: "missing planner", rootErr: os.ErrPermission, noPlanner: true, wantErr: os.ErrPermission},
		{name: "planning failure", planErr: planFailure, wantErr: planFailure},
		{name: "nil plan", nilPlan: true, wantMessage: "destination is empty"},
		{name: "empty target", wantMessage: "destination is empty"},
		{name: "same root", path: ".", wantParent: "."},
		{name: "same root unwritable", rootErr: os.ErrPermission, path: ".", wantErr: os.ErrPermission},
		{name: "outside root", path: "../outside", wantMessage: "outside library"},
		{name: "missing target", path: "missing", wantParent: "."},
		{name: "missing nested target", path: "child/missing/movie", wantParent: "child"},
		{name: "file target", path: "child", makeFile: true, wantMessage: "not a directory"},
		{name: "child stat failure", path: "child", statErr: os.ErrPermission, wantErr: os.ErrPermission},
		{name: "child allocation failure", path: "child", childErr: childFailure, wantErr: childFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := afero.NewMemMapFs()
			library := filepath.Join(string(filepath.Separator), "library")
			child := filepath.Join(library, "child")
			require.NoError(t, base.MkdirAll(library, 0o755))
			if tc.makeFile {
				require.NoError(t, afero.WriteFile(base, child, []byte("foreign"), 0o644))
			} else {
				require.NoError(t, base.Mkdir(child, 0o755))
			}
			fs := &stagingPlacementFS{Fs: base, tempErrors: map[string]error{library: tc.rootErr, child: tc.childErr}, statErrors: map[string]error{child: tc.statErr}}
			plan := &organizer.OrganizePlan{}
			if tc.path != "" {
				plan.TargetDir = filepath.Join(library, tc.path)
			}
			if tc.nilPlan {
				plan = nil
			}
			planner := &stagingPlacementPlanner{plan: plan, err: tc.planErr}
			orch := &applyOrchImpl{fs: fs}
			if !tc.noPlanner {
				orch.organizer = planner
			}
			root, err := orch.allocateArtifactStageForApply(context.Background(), library, ApplyCmd{OperationMode: operationmode.OperationModeOrganize}, nil)
			if tc.wantParent != "" {
				require.NoError(t, err)
				require.Equal(t, filepath.Join(library, tc.wantParent), filepath.Dir(root))
			} else {
				require.Error(t, err)
				if tc.wantErr != nil {
					require.ErrorIs(t, err, tc.wantErr)
				}
				if tc.wantMessage != "" {
					require.ErrorContains(t, err, tc.wantMessage)
				}
				require.Empty(t, root)
			}
			if strings.Contains(tc.path, "missing") {
				_, statErr := base.Stat(plan.TargetDir)
				require.ErrorIs(t, statErr, os.ErrNotExist, "allocation must not create final directories before publication")
			}
			if tc.noPlanner {
				require.Zero(t, planner.calls)
			} else {
				require.Equal(t, 1, planner.calls)
			}
		})
	}
}

func TestArtifactStageReadonlyCrossDeviceDestination(t *testing.T) {
	fs := afero.NewOsFs()
	root := t.TempDir()
	destination := nativeCrossDeviceDestination(t, root)
	library := filepath.Join(root, "library")
	if err := os.Symlink(destination, library); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}
	movieDir := filepath.Join(library, "movie")
	require.NoError(t, fs.Mkdir(movieDir, 0o755))
	wrapped := &stagingPlacementFS{Fs: fs, tempErrors: map[string]error{library: syscall.EROFS}}
	source := filepath.Join(root, "ABC-123.mkv")
	require.NoError(t, afero.WriteFile(fs, source, []byte("video"), 0o644))
	movie := models.Movie{ID: "ABC-123", ContentID: "readonly-cross-device", RenderGeneration: 1}
	orch := pr260RealApply(wrapped, &movie, organizer.MediaFormatConfig{}, nil, true)
	orch.organizer = organizer.NewOrganizer(wrapped, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	cmd := ApplyCmd{Movie: &movie, PublicationFence: postPublishFence{movie: &movie}, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv"}, DestPath: library, Organize: OrganizeOptions{MoveFiles: true}, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize}
	result, err := orch.Execute(context.Background(), cmd)
	require.NoError(t, err)
	require.FileExists(t, result.OrganizeResult.NewPath)
	require.FileExists(t, result.NFOPath)
	require.NoFileExists(t, source)
	pr260AssertStageGone(t, wrapped, root)
	pr260AssertStageGone(t, wrapped, library)
	pr260AssertStageGone(t, wrapped, movieDir)
}

func TestArtifactStageReadonlyLongFolder(t *testing.T) {
	base := afero.NewOsFs()
	root := t.TempDir()
	library := filepath.Join(root, "library")
	require.NoError(t, base.Mkdir(library, 0o755))
	fs := &stagingPlacementFS{Fs: base, tempErrors: map[string]error{library: os.ErrPermission}}
	source := filepath.Join(root, "ABC-123.mkv")
	require.NoError(t, afero.WriteFile(fs, source, []byte("video"), 0o644))
	movie := models.Movie{ID: "ABC-123", ContentID: "long-folder", RenderGeneration: 1}
	folderName := strings.Repeat("m", 140)
	expectedPath := filepath.Join(library, folderName, "movie.mkv")
	// Budget from the actual temp-root length: Windows runners have longer
	// roots, but the final path must be valid on every platform. The small
	// spare budget still cannot accommodate a duplicated folder template.
	maxPathLength := len(expectedPath) + 8
	org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: folderName, FileFormat: "movie", RenameFile: true, MaxPathLength: maxPathLength, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	match := models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: movie.ID}
	plan, err := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: &movie, DestDir: library, MoveFiles: true, OperationMode: operationmode.OperationModeOrganize})
	require.NoError(t, err)
	require.Equal(t, expectedPath, plan.TargetPath)
	require.LessOrEqual(t, len(plan.TargetPath), maxPathLength)
	_, stagedErr := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: &movie, DestDir: filepath.Join(plan.TargetDir, artifactStageDirPrefix+"probe"), MoveFiles: true, OperationMode: operationmode.OperationModeOrganize})
	require.Error(t, stagedErr, "the old temporary-root planning must still exceed this fixture's path budget")
	require.NoError(t, fs.MkdirAll(plan.TargetDir, 0o755))
	orch := pr260RealApply(fs, &movie, organizer.MediaFormatConfig{}, nil, true)
	orch.organizer = org
	cmd := ApplyCmd{Movie: &movie, PublicationFence: postPublishFence{movie: &movie}, Match: match, DestPath: library, Organize: OrganizeOptions{MoveFiles: true}, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize}
	result, err := orch.Execute(context.Background(), cmd)
	require.NoError(t, err)
	require.Equal(t, plan.TargetPath, result.OrganizeResult.NewPath)
	require.FileExists(t, result.OrganizeResult.NewPath)
	require.FileExists(t, result.NFOPath)
	require.Equal(t, plan.TargetDir, filepath.Dir(result.NFOPath))
	pr260AssertStageGone(t, fs, plan.TargetDir)
}

func TestArtifactStagePlansFinalRelativeLayout(t *testing.T) {
	for _, target := range []string{"/library", "/library/movie/nested", "/outside", "relative"} {
		t.Run(target, func(t *testing.T) {
			plan := &organizer.OrganizePlan{TargetDir: target, TargetPath: filepath.Join(target, "movie.mkv")}
			planner := &stagingPlacementPlanner{plan: plan}
			orch := &applyOrchImpl{organizer: planner}
			stage := &artifactStage{root: "/stage", finalRoot: "/library", sourcePath: "/incoming/video.mkv", videoDeferred: true}
			state := &applyPipelineState{artifact: stage, movie: &models.Movie{ID: "ABC-123"}}
			steps := &stepCompletion{}
			err := orch.stepOrganize(context.Background(), ApplyCmd{OperationMode: operationmode.OperationModeOrganize}, state, steps)
			if target == "/outside" || target == "relative" {
				require.ErrorContains(t, err, "planned artifact path escapes destination")
				require.False(t, steps.Organized)
				return
			}
			require.NoError(t, err)
			require.True(t, steps.Organized)
			merged, err := stage.mergeMatch(state, models.FileMatchInfo{})
			require.NoError(t, err)
			require.Equal(t, plan.TargetPath, merged.Path, "NFO merge must use the original final relative layout")
		})
	}
}

func TestArtifactStageDirectoryProofLegs(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/stage", 0o700))
	identity := artifactStageDirectoryIdentity(fs, "/stage")
	proof := artifactStageDirectoryProofFromIdentity(identity)
	require.NotNil(t, proof)
	assert.True(t, proof.matchesPath(fs, "/stage"))
	assert.True(t, proof.matchesIdentity(proof.identity()))
	assert.Nil(t, artifactStageDirectoryProofFromIdentity(artifactStageDirIdentity{}))
	var absent *artifactStageDirectoryProof
	assert.False(t, absent.matchesIdentity(identity))
	assert.False(t, absent.identity().known)
	assert.False(t, proof.matchesIdentity(artifactStageDirIdentity{}))
	assert.False(t, proof.matchesIdentity(artifactStageDirIdentity{known: true, hasDevIno: true}))
	assert.False(t, artifactStageDirectoryIdentity(fs, "/missing").known)
	require.NoError(t, afero.WriteFile(fs, "/file", []byte("x"), 0o600))
	assert.False(t, artifactStageDirectoryIdentity(fs, "/file").known)
	changed := *proof
	changed.Size++
	assert.False(t, changed.matchesIdentity(identity))
	changed = *proof
	changed.ModTimeUnixNano++
	assert.False(t, changed.matchesIdentity(identity))
	osfs := afero.NewOsFs()
	root := t.TempDir()
	native := artifactStageDirectoryIdentity(osfs, root)
	require.True(t, native.hasDevIno)
	strong := artifactStageDirectoryProofFromIdentity(native)
	require.True(t, strong.Native)
	assert.True(t, strong.matchesIdentity(strong.identity()))
	changed = *strong
	changed.Inode++
	assert.False(t, changed.matchesIdentity(native))
	changed = *strong
	changed.Device++
	assert.False(t, changed.matchesIdentity(native))
	assert.False(t, proof.matchesIdentity(native))
}

func TestArtifactStageMarkerSymlinkTargetsRemainUntouched(t *testing.T) {
	for _, kind := range []string{"manifest", "proof"} {
		t.Run(kind, func(t *testing.T) {
			fs := afero.NewOsFs()
			parent := t.TempDir()
			root := seedStagingRoot(t, fs, parent, func(m *artifactStageManifest) { m.CompletedUnixNano = 1 })
			victim := filepath.Join(parent, "foreign.bin")
			require.NoError(t, afero.WriteFile(fs, victim, []byte("foreign"), 0o600))
			marker := filepath.Join(root, artifactStageManifestName)
			if kind == "proof" {
				marker = artifactStageProofPath(root)
			} else {
				require.NoError(t, fs.Remove(marker))
			}
			if err := os.Symlink(victim, marker); err != nil {
				t.Skipf("symlink creation unavailable: %v", err)
			}
			if kind == "proof" {
				writeArtifactStageProof(fs, root)
				assert.True(t, readArtifactStageProof(fs, root))
			} else {
				writeArtifactStageManifest(fs, root)
				manifest, authenticated := readArtifactStageAuthenticatedManifest(fs, root)
				require.True(t, authenticated)
				assert.True(t, manifest.Directory.matchesPath(fs, root))
			}
			body, err := afero.ReadFile(fs, victim)
			require.NoError(t, err)
			assert.Equal(t, "foreign", string(body))
		})
	}
}

type directoryFaultFS struct {
	afero.Fs
	mkdirErr, openErr, statErr, closeErr error
	probe                                func(string) error
	beforeRename, afterRename            func(string, string) error
}

func (f *directoryFaultFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	if f.probe != nil {
		if err := f.probe(path); err != nil {
			return nil, true, err
		}
	}
	return f.Fs.(afero.Lstater).LstatIfPossible(path)
}

func (f *directoryFaultFS) MkdirAll(path string, mode os.FileMode) error {
	if f.mkdirErr != nil {
		return f.mkdirErr
	}
	return f.Fs.MkdirAll(path, mode)
}

func (f *directoryFaultFS) OpenFile(path string, flags int, mode os.FileMode) (afero.File, error) {
	if strings.Contains(filepath.Base(path), ".javinizer-directory-") && !strings.Contains(path, ".vac.") {
		if f.openErr != nil {
			return nil, f.openErr
		}
		file, err := f.Fs.OpenFile(path, flags, mode)
		if err != nil {
			return nil, err
		}
		return &directoryFaultFile{File: file, statErr: f.statErr, closeErr: f.closeErr}, nil
	}
	return f.Fs.OpenFile(path, flags, mode)
}

func (f *directoryFaultFS) Rename(source, target string) error {
	if f.beforeRename != nil {
		if err := f.beforeRename(source, target); err != nil {
			return err
		}
	}
	if err := f.Fs.Rename(source, target); err != nil {
		return err
	}
	if f.afterRename != nil {
		return f.afterRename(source, target)
	}
	return nil
}

type directoryFaultFile struct {
	afero.File
	statErr, closeErr error
}

func (f *directoryFaultFile) Stat() (os.FileInfo, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	return f.File.Stat()
}
func (f *directoryFaultFile) Close() error { return errors.Join(f.File.Close(), f.closeErr) }

type directoryFaultLog struct {
	noOpRevertLog
	intentCalls, completeCalls, intentFailAt, completeFailAt int
	failure                                                  error
}

func (l *directoryFaultLog) RecordMoveIntent(context.Context, OperationID, string, string) error {
	l.intentCalls++
	if l.intentCalls == l.intentFailAt {
		return l.failure
	}
	return nil
}
func (l *directoryFaultLog) Complete(context.Context, OperationID, *ApplyResult) error {
	l.completeCalls++
	if l.completeCalls == l.completeFailAt {
		return l.failure
	}
	return nil
}

type directoryFaultPlanner struct {
	*organizer.Organizer
	err    error
	target string
}

func (p *directoryFaultPlanner) PlanOrganize(ctx context.Context, cmd organizer.OrganizeCmd) (*organizer.OrganizePlan, error) {
	if p.err != nil {
		return nil, p.err
	}
	plan, err := p.Organizer.PlanOrganize(ctx, cmd)
	if err == nil && p.target != "" {
		plan.TargetDir, plan.TargetPath = p.target, filepath.Join(p.target, filepath.Base(plan.TargetPath))
		plan.RenameFolder = true
	}
	return plan, err
}

func directoryMoveFixture(t *testing.T) (*artifactStage, *applyOrchImpl, *applyPipelineState, string, string) {
	t.Helper()
	fs := afero.NewOsFs()
	sourceDir := filepath.Join(t.TempDir(), "incoming")
	require.NoError(t, fs.MkdirAll(sourceDir, 0o755))
	source := filepath.Join(sourceDir, "IPX-123-original.mkv")
	require.NoError(t, afero.WriteFile(fs, source, []byte("owned media"), 0o644))
	movie := models.Movie{ID: "IPX-123", ContentID: "directory-fault", RenderGeneration: 1}
	m, err := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, err)
	org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "renamed", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlace}, template.NewEngine(), m)
	orch := &applyOrchImpl{fs: fs, organizer: org}
	cmd := ApplyCmd{Movie: &movie, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), MovieID: movie.ID, Extension: ".mkv"}, DestPath: sourceDir, OperationMode: operationmode.OperationModeInPlace, Organize: OrganizeOptions{MoveFiles: true}, PublicationFence: postPublishFence{movie: &movie}}
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	t.Cleanup(stage.cleanup)
	target := filepath.Join(filepath.Dir(sourceDir), "renamed")
	stage.directoryMove = &artifactInPlaceDirectoryMove{oldDir: sourceDir, newDir: target, currentDir: sourceDir, identity: stage.sourceDirIdentity}
	state := &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: stage.stagedSource}, operationID: "op"}
	return stage, orch, state, sourceDir, target
}

func TestInPlaceDirectoryMoveFaults(t *testing.T) {
	for _, fault := range []string{"cancel", "identity", "occupied", "mkdir", "open", "stat", "close", "intent-1", "complete-1", "take", "intent-2", "complete-2", "checkpoint-restore", "publish", "publish-restore", "post-publish", "take-restore"} {
		t.Run(fault, func(t *testing.T) {
			stage, orch, _, source, target := directoryMoveFixture(t)
			failure := errors.New("directory fault")
			fs := &directoryFaultFS{Fs: stage.fs}
			stage.fs = fs
			log := &directoryFaultLog{failure: failure}
			orch.revertLog = log
			ctx := context.Background()
			id := stage.sourceDirIdentity
			retained := false
			foreign := false
			switch fault {
			case "cancel":
				cancelCtx, cancel := context.WithCancel(ctx)
				cancel()
				ctx = cancelCtx
			case "identity":
				id.known = false
			case "occupied":
				require.NoError(t, fs.Fs.MkdirAll(target, 0o755))
			case "mkdir":
				fs.mkdirErr = failure
			case "open":
				fs.openErr = failure
			case "stat":
				fs.statErr = failure
			case "close":
				fs.closeErr = failure
			case "intent-1":
				log.intentFailAt = 1
			case "complete-1":
				log.completeFailAt = 1
			case "take":
				fs.beforeRename = func(from, to string) error {
					if from == source {
						return failure
					}
					return nil
				}
			case "intent-2":
				log.intentFailAt = 2
			case "complete-2":
				log.completeFailAt = 2
			case "checkpoint-restore":
				log.intentFailAt, retained = 2, true
				fs.beforeRename = func(from, to string) error {
					if to == source {
						return failure
					}
					return nil
				}
			case "publish":
				fs.beforeRename = func(from, to string) error {
					if to == target {
						return failure
					}
					return nil
				}
			case "publish-restore":
				retained = true
				fs.beforeRename = func(from, to string) error {
					if to == target || to == source {
						return failure
					}
					return nil
				}
			case "post-publish":
				foreign = true
				fs.afterRename = func(from, to string) error {
					if to != target {
						return nil
					}
					require.NoError(t, fs.Fs.Rename(target, target+".owned"))
					require.NoError(t, fs.Fs.MkdirAll(target, 0o755))
					return afero.WriteFile(fs.Fs, filepath.Join(target, "foreign.txt"), []byte("foreign"), 0o644)
				}
			case "take-restore":
				retained = true
				failProbe := ""
				fs.afterRename = func(from, to string) error {
					if from == source {
						failProbe = to
					}
					return nil
				}
				fs.probe = func(path string) error {
					if path == failProbe && failProbe != "" {
						failProbe = ""
						return failure
					}
					return nil
				}
				fs.beforeRename = func(from, to string) error {
					if to == source {
						return failure
					}
					return nil
				}
			}
			location, err := stage.moveInPlaceDirectory(ctx, orch, "op", source, target, id)
			require.Error(t, err)
			if retained {
				require.ErrorIs(t, err, fsutil.ErrTakeAsideRestoreFailed)
			}
			if fault == "complete-2" {
				require.Equal(t, target, location)
				require.FileExists(t, filepath.Join(target, "IPX-123-original.mkv"))
			} else if foreign {
				require.Equal(t, target, location)
				require.FileExists(t, filepath.Join(target, "foreign.txt"))
				require.FileExists(t, filepath.Join(target+".owned", "IPX-123-original.mkv"))
			} else if retained {
				require.NotEqual(t, source, location)
				require.NoDirExists(t, source)
				require.FileExists(t, filepath.Join(location, "IPX-123-original.mkv"))
			} else {
				require.Equal(t, source, location)
				body, readErr := afero.ReadFile(fs.Fs, filepath.Join(source, "IPX-123-original.mkv"))
				require.NoError(t, readErr)
				require.Equal(t, "owned media", string(body))
			}
		})
	}
}

func TestInPlaceDirectoryRollbackPreservesReappearedOriginal(t *testing.T) {
	for _, phase := range []string{"during-publish", "after-fence"} {
		t.Run(phase, func(t *testing.T) {
			stage, orch, state, source, target := directoryMoveFixture(t)
			state.operationID = ""
			commitErr := errors.New("commit rejected")
			if phase == "after-fence" {
				stage.fencer = postPublishFence{movie: stage.original.Movie, err: commitErr}
			}
			fs := &directoryFaultFS{Fs: stage.fs}
			stage.fs = fs
			require.NoError(t, afero.WriteFile(fs.Fs, filepath.Join(stage.root, "IPX-123.nfo"), []byte("generated metadata"), 0o644))
			fs.afterRename = func(from, to string) error {
				if to != target {
					return nil
				}
				require.NoError(t, fs.Fs.MkdirAll(source, 0o755))
				require.NoError(t, afero.WriteFile(fs.Fs, filepath.Join(source, "foreign.txt"), []byte("foreign original"), 0o644))
				if phase == "during-publish" {
					return afero.WriteFile(fs.Fs, filepath.Join(target, "IPX-123.nfo"), []byte("foreign metadata"), 0o644)
				}
				return nil
			}
			err := stage.publish(context.Background(), orch, state, nil)
			require.ErrorContains(t, err, "rollback in-place directory relocation")
			if phase == "after-fence" {
				require.ErrorIs(t, err, commitErr)
			}
			require.True(t, stage.sharedPoisoned)
			body, readErr := afero.ReadFile(fs.Fs, filepath.Join(source, "foreign.txt"))
			require.NoError(t, readErr)
			require.Equal(t, "foreign original", string(body))
			body, readErr = afero.ReadFile(fs.Fs, filepath.Join(target, "IPX-123-original.mkv"))
			require.NoError(t, readErr)
			require.Equal(t, "owned media", string(body))
			require.True(t, artifactStageDirMatches(fs, target, stage.sourceDirIdentity))
			if phase == "during-publish" {
				body, readErr = afero.ReadFile(fs.Fs, filepath.Join(target, "IPX-123.nfo"))
				require.NoError(t, readErr)
				require.Equal(t, "foreign metadata", string(body))
			}
		})
	}
}

func TestInPlaceDirectoryPlanningRefusals(t *testing.T) {
	for _, fault := range []string{"missing-executor", "plan-error", "child-target", "move-error"} {
		t.Run(fault, func(t *testing.T) {
			stage, orch, state, source, _ := directoryMoveFixture(t)
			failure := errors.New("planning fault")
			p := &directoryFaultPlanner{Organizer: orch.organizer.(*organizer.Organizer)}
			switch fault {
			case "missing-executor":
				orch.organizer = nil
			case "plan-error":
				p.err = failure
				orch.organizer = p
			case "child-target":
				p.target = filepath.Join(source, "child")
				orch.organizer = p
			case "move-error":
				stage.fs = &directoryFaultFS{Fs: stage.fs, openErr: failure}
			}
			require.Error(t, stage.relocateInPlaceDirectory(context.Background(), orch, "", state))
			require.FileExists(t, filepath.Join(source, "IPX-123-original.mkv"))
		})
	}
}

func TestInPlaceDirectoryRejectsSourceSwap(t *testing.T) {
	stage, orch, _, source, target := directoryMoveFixture(t)
	fs := &directoryFaultFS{Fs: stage.fs}
	stage.fs = fs
	fs.beforeRename = func(from, to string) error {
		if from != source {
			return nil
		}
		require.NoError(t, fs.Fs.Rename(source, source+".owned"))
		require.NoError(t, fs.Fs.MkdirAll(source, 0o755))
		return afero.WriteFile(fs.Fs, filepath.Join(source, "foreign.txt"), []byte("foreign"), 0o644)
	}
	_, err := stage.moveInPlaceDirectory(context.Background(), orch, "", source, target, stage.sourceDirIdentity)
	require.ErrorIs(t, err, errArtifactSourceChanged)
	require.FileExists(t, filepath.Join(source, "foreign.txt"))
	require.FileExists(t, filepath.Join(source+".owned", "IPX-123-original.mkv"))
	require.NoDirExists(t, target)
}

func TestInPlaceDirectoryPrepareDirectoryProbeFailure(t *testing.T) {
	stage, orch, _, source, _ := directoryMoveFixture(t)
	failure := errors.New("directory probe denied")
	orch.fs = &directoryFaultFS{Fs: stage.fs, probe: func(path string) error {
		if path == source {
			return failure
		}
		return nil
	}}
	_, _, err := orch.prepareArtifact(context.Background(), stage.original)
	require.ErrorIs(t, err, failure)
	require.FileExists(t, stage.sourcePath)
}

// Copy-only in-place execution stays private until publication. Its real plan
// may keep a mounted source directory or select a new sibling on the parent's
// filesystem; stage placement must follow that decision, not the mode alone.
func TestArtifactStageInPlacePlannedMount(t *testing.T) {
	for _, native := range []bool{false, true} {
		for _, layout := range []string{"mixed unchanged", "no matcher", "dedicated same name", "missing sibling", "no folder rename"} {
			for _, rollback := range []bool{false, true} {
				kind := "simulated bind mount"
				if native {
					kind = "native cross-device"
				}
				suffix := "/publish"
				if rollback {
					suffix = "/rollback"
				}
				t.Run(kind+"/"+layout+suffix, func(t *testing.T) {
					base := afero.NewOsFs()
					root := t.TempDir()
					incoming := filepath.Join(root, "incoming")
					if native {
						mounted := nativeCrossDeviceDestination(t, root)
						if err := os.Symlink(mounted, incoming); err != nil {
							t.Skipf("directory symlinks unavailable: %v", err)
						}
					} else {
						require.NoError(t, base.Mkdir(incoming, 0755))
					}
					fs := &stagingPlacementFS{Fs: base, mountRoot: incoming}
					source := filepath.Join(incoming, "ABC-123 original.mkv")
					subtitle := filepath.Join(incoming, "ABC-123 original.en.srt")
					part := filepath.Join(incoming, "ABC-123 original-cd2.mkv")
					sources := map[string]string{source: "video", subtitle: "subtitle", part: "part two", filepath.Join(incoming, "keep.txt"): "foreign"}
					for path, content := range sources {
						require.NoError(t, afero.WriteFile(fs, path, []byte(content), 0644))
					}
					folder, finalDir := "renamed", filepath.Join(root, "renamed")
					mode := operationmode.OperationModeInPlace
					m, err := matcher.NewMatcher(&matcher.Config{})
					require.NoError(t, err)
					var matchEngine matcher.MatcherInterface = m
					switch layout {
					case "mixed unchanged":
						unrelated := filepath.Join(incoming, "XYZ-999.mkv")
						sources[unrelated] = "unrelated video"
						require.NoError(t, afero.WriteFile(fs, unrelated, []byte(sources[unrelated]), 0644))
						finalDir = incoming
					case "no matcher":
						matchEngine, finalDir = nil, incoming
					case "dedicated same name":
						folder, finalDir = "incoming", incoming
					case "no folder rename":
						mode, finalDir = operationmode.OperationModeInPlaceNoRenameFolder, incoming
					}
					movie := models.Movie{ID: "ABC-123", ContentID: "inplace-planned-mount", Title: "Mounted movie", RenderGeneration: 1}
					org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: folder, FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: mode}, template.NewEngine(), matchEngine)
					match := models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: movie.ID}
					plan, err := org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: match, Movie: &movie, DestDir: incoming, OperationMode: mode})
					require.NoError(t, err)
					require.Equal(t, finalDir, plan.TargetDir)
					orch := pr260RealApply(fs, &movie, organizer.MediaFormatConfig{}, nil, true)
					orch.organizer = org
					fenceErr := errors.New("publication rejected")
					fence := postPublishFence{movie: &movie}
					if rollback {
						fence.err = fenceErr
					}
					result, err := orch.Execute(t.Context(), ApplyCmd{Movie: &movie, PublicationFence: fence, Match: match, DestPath: incoming, Organize: OrganizeOptions{MoveFiles: false}, GenerateNFO: true, OperationMode: mode})
					if rollback {
						require.ErrorIs(t, err, fenceErr)
						for _, leaf := range []string{"ABC-123.mkv", "ABC-123.eng.srt", "ABC-123-cd2.mkv", "ABC-123.nfo"} {
							require.NoFileExists(t, filepath.Join(finalDir, leaf))
						}
					} else {
						require.NoError(t, err)
						require.Equal(t, filepath.Join(finalDir, "ABC-123.mkv"), result.OrganizeResult.NewPath)
						for leaf, content := range map[string]string{"ABC-123.mkv": "video", "ABC-123.eng.srt": "subtitle", "ABC-123-cd2.mkv": "part two"} {
							data, readErr := afero.ReadFile(fs, filepath.Join(finalDir, leaf))
							require.NoError(t, readErr)
							require.Equal(t, content, string(data))
						}
						nfo, readErr := afero.ReadFile(fs, result.NFOPath)
						require.NoError(t, readErr)
						require.Equal(t, finalDir, filepath.Dir(result.NFOPath))
						require.Contains(t, string(nfo), movie.Title)
					}
					for path, content := range sources {
						data, readErr := afero.ReadFile(fs, path)
						require.NoError(t, readErr)
						require.Equal(t, content, string(data))
					}
					require.Zero(t, fs.crossDeviceAttempts)
					pr260AssertStageGone(t, fs, root)
					pr260AssertStageGone(t, fs, incoming)
				})
			}
		}
	}
}

func TestArtifactStageReadonlyInPlaceStationaryBoundary(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, tc := range []struct {
			name, sidecar                            string
			disabled, download, nfo, rename, wantErr bool
			caseOnly, primaryAlias                   bool
		}{
			{name: "no outputs"},
			{name: "disabled subtitle", sidecar: "ABC-123.en.srt", disabled: true},
			{name: "resident canonical subtitle", sidecar: "ABC-123.srt"},
			{name: "pending normalized subtitle", sidecar: "ABC-123.en.srt", wantErr: true},
			{name: "pending custom subtitle", sidecar: "ABC-123.en.custom", wantErr: true},
			{name: "resident multipart", sidecar: "ABC-123-cd2.mkv"},
			{name: "case-only multipart", sidecar: "abc-123-cd2.mkv", caseOnly: true},
			{name: "renamed multipart", sidecar: "ABC-123 original-cd2.mkv", primaryAlias: true, wantErr: true},
			{name: "metadata", nfo: true, wantErr: true},
			{name: "artwork", download: true, wantErr: true},
			{name: "video rename", rename: true, wantErr: true},
		} {
			t.Run(string(mode)+"/"+tc.name, func(t *testing.T) {
				base := afero.NewOsFs()
				parent := t.TempDir()
				folder := filepath.Join(parent, "movie")
				require.NoError(t, base.Mkdir(folder, 0755))
				source := filepath.Join(folder, "ABC-123.mkv")
				if tc.primaryAlias {
					source = filepath.Join(folder, "ABC-123 original.mkv")
				}
				require.NoError(t, afero.WriteFile(base, source, []byte("video"), 0644))
				paths := []string{source}
				if tc.sidecar != "" {
					path := filepath.Join(folder, tc.sidecar)
					require.NoError(t, afero.WriteFile(base, path, []byte("sidecar"), 0644))
					paths = append(paths, path)
				}
				identities := make(map[string]artifactSourceIdentity)
				for _, path := range paths {
					info, err := os.Lstat(path)
					require.NoError(t, err)
					identities[path] = captureArtifactSourceIdentity(base, path, info)
					require.True(t, identities[path].hasDevIno, "native fixture must pin eager object identity")
				}
				multipartTarget := filepath.Join(folder, "ABC-123-cd2.mkv")
				if tc.primaryAlias {
					// The primary is already resident, but this multipart target is
					// genuinely different even on a case-insensitive filesystem.
					primaryTarget := filepath.Join(folder, "ABC-123.mkv")
					require.NoError(t, os.Link(source, primaryTarget))
					identities[primaryTarget] = identities[source]
					require.False(t, strings.EqualFold(tc.sidecar, filepath.Base(multipartTarget)))
					require.NoFileExists(t, multipartTarget)
				}
				wantErr := tc.wantErr
				if tc.caseOnly {
					// Probe actual native semantics, not GOOS: Windows normally
					// aliases this spelling, while a case-sensitive volume does not.
					info, err := os.Lstat(multipartTarget)
					if os.IsNotExist(err) {
						wantErr = true
					} else {
						require.NoError(t, err)
						identity := identities[filepath.Join(folder, tc.sidecar)]
						require.True(t, identity.matches(base, multipartTarget, info))
						identities[multipartTarget] = identity
					}
					t.Logf("native case-only multipart is already resident: %t", !wantErr)
				}
				fs := &stagingPlacementFS{Fs: base, tempErrors: map[string]error{folder: os.ErrPermission}}
				movie := models.Movie{ID: "ABC-123", ContentID: "readonly-resident", RenderGeneration: 1}
				m, err := matcher.NewMatcher(&matcher.Config{})
				require.NoError(t, err)
				fileFormat := "<ID>"
				if tc.rename {
					fileFormat = "renamed"
				}
				org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "movie", FileFormat: fileFormat, RenameFile: true, MoveSubtitles: !tc.disabled, SubtitleExtensions: []string{".srt", ".custom"}, OperationMode: mode}, template.NewEngine(), m)
				orch := pr260RealApply(fs, &movie, organizer.MediaFormatConfig{}, nil, false)
				orch.organizer = org
				cmd := ApplyCmd{Movie: &movie, PublicationFence: postPublishFence{movie: &movie}, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: movie.ID}, DestPath: folder, OperationMode: mode, Download: tc.download, GenerateNFO: tc.nfo}
				result, err := orch.Execute(t.Context(), cmd)
				if wantErr {
					require.ErrorIs(t, err, os.ErrPermission)
				} else {
					require.NoError(t, err)
					require.Equal(t, source, result.OrganizeResult.NewPath)
					for _, sr := range result.OrganizeResult.Subtitles {
						require.False(t, sr.Copied)
						require.False(t, sr.Moved)
					}
				}
				data, err := afero.ReadFile(base, source)
				require.NoError(t, err)
				require.Equal(t, "video", string(data))
				if tc.sidecar != "" {
					data, err = afero.ReadFile(base, filepath.Join(folder, tc.sidecar))
					require.NoError(t, err)
					require.Equal(t, "sidecar", string(data))
				}
				require.NoFileExists(t, filepath.Join(folder, "ABC-123.eng.srt"))
				require.NoFileExists(t, filepath.Join(folder, "ABC-123.eng.custom"))
				require.NoFileExists(t, filepath.Join(folder, "renamed.mkv"))
				if tc.primaryAlias || (tc.caseOnly && wantErr) {
					require.NoFileExists(t, multipartTarget)
				}
				for path, identity := range identities {
					info, err := os.Lstat(path)
					require.NoError(t, err)
					require.True(t, identity.matches(base, path, info), "resident source identity changed: %s", path)
				}
				pr260AssertStageGone(t, fs, parent)
				pr260AssertStageGone(t, fs, folder)
			})
		}
	}
}

func newArtifactMarkerFailureFS(base afero.Fs, root, mode string) afero.Fs {
	return &hookFS{
		Fs: base,
		onOpenFile: func(path string, flag int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(path, flag, perm)
			if err != nil || !strings.Contains(path, ".jv-stage.artifact-marker.") {
				return file, err
			}
			return &hookFile{
				File: file,
				onWrite: func(body []byte) (int, error) {
					switch mode {
					case "write error":
						n, _ := file.Write(body[:len(body)/2])
						return n, errors.New("marker write denied")
					case "short write":
						return file.Write(body[:len(body)-1])
					}
					return file.Write(body)
				},
				onClose: func() error {
					if err := file.Close(); err != nil {
						return err
					}
					switch mode {
					case "close error":
						return errors.New("marker close denied")
					case "root replaced after write":
						info, err := base.Stat(root)
						if err != nil {
							return err
						}
						if err := base.Rename(root, root+".retained"); err != nil {
							return err
						}
						if err := base.MkdirAll(root, 0o700); err != nil {
							return err
						}
						stamp := info.ModTime().Add(time.Second)
						return base.Chtimes(root, stamp, stamp)
					}
					return nil
				},
			}, nil
		},
	}
}

func TestArtifactStageBoundMarkerFailureRetainsOriginal(t *testing.T) {
	for _, failure := range []string{"unknown identity", "write error", "short write", "close error", "root replaced after write"} {
		t.Run(failure, func(t *testing.T) {
			base := afero.NewMemMapFs()
			root := "/stage"
			require.NoError(t, base.MkdirAll(root, 0o700))
			path := filepath.Join(root, artifactStageManifestName)
			require.NoError(t, afero.WriteFile(base, path, []byte("original marker"), 0o600))
			identity := artifactStageDirectoryIdentity(base, root)
			if failure == "unknown identity" {
				identity = artifactStageDirIdentity{}
			}
			fs := newArtifactMarkerFailureFS(base, root, failure)
			err := writeArtifactStageBoundMarker(fs, root, path, []byte("replacement marker"), identity)
			require.Error(t, err)
			if failure == "root replaced after write" {
				path = filepath.Join(root+".retained", artifactStageManifestName)
			}
			body, err := afero.ReadFile(base, path)
			require.NoError(t, err)
			assert.Equal(t, "original marker", string(body))
		})
	}
}

func TestDefaultArtifactSweepSecretPathApplicationHome(t *testing.T) {
	cache := t.TempDir()
	home := t.TempDir()
	oldCache := artifactSweepUserCacheDir
	artifactSweepUserCacheDir = func() (string, error) { return cache, nil }
	t.Cleanup(func() { artifactSweepUserCacheDir = oldCache })
	for _, tc := range []struct {
		name string
		home string
		want string
	}{
		{"configured state", home, filepath.Join(home, "cache", "Javinizer", artifactStageSecretName)},
		{"trimmed state", " " + home + " ", filepath.Join(home, "cache", "Javinizer", artifactStageSecretName)},
		{"native default", "", filepath.Join(cache, "Javinizer", artifactStageSecretName)},
		{"blank state", "   ", filepath.Join(cache, "Javinizer", artifactStageSecretName)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("JAVINIZER_HOME", tc.home)
			got, err := defaultArtifactSweepSecretPath()
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestArtifactSweepSecretSurvivesContainerRecreation(t *testing.T) {
	home := t.TempDir()
	media := t.TempDir()
	firstCache := t.TempDir()
	secondCache := t.TempDir()
	thirdCache := t.TempDir()
	for _, tc := range []struct {
		phase string
		cache string
	}{
		{"write", firstCache},
		{"foreign", secondCache},
		{"sweep", thirdCache},
	} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestArtifactSweepSecretRecreationHelper$")
		cmd.Env = append(os.Environ(),
			"JAVINIZER_HOME="+home,
			"HOME="+tc.cache,
			"USERPROFILE="+tc.cache,
			"LOCALAPPDATA="+filepath.Join(tc.cache, "cache"),
			"XDG_CACHE_HOME="+filepath.Join(tc.cache, ".chromium"),
			"JAVINIZER_TEST_STAGE_ROOT="+media,
			"JAVINIZER_TEST_STAGE_PHASE="+tc.phase,
		)
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s process: %s", tc.phase, output)
		require.NoError(t, os.RemoveAll(tc.cache))
	}
	keyPath := filepath.Join(home, "cache", "Javinizer", artifactStageSecretName)
	key, err := os.ReadFile(keyPath)
	require.NoError(t, err)
	require.Len(t, key, artifactStageSecretBytes)
	if runtime.GOOS != "windows" {
		info, err := os.Stat(keyPath)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		info, err = os.Stat(filepath.Dir(keyPath))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	}
}

func TestArtifactSweepSecretRecreationHelper(t *testing.T) {
	phase := os.Getenv("JAVINIZER_TEST_STAGE_PHASE")
	if phase == "" {
		return
	}
	artifactSweepSecretPath = defaultArtifactSweepSecretPath
	artifactSweepSecretKey = defaultArtifactSweepSecretKey
	parent := os.Getenv("JAVINIZER_TEST_STAGE_ROOT")
	require.NotEmpty(t, parent)
	root := filepath.Join(parent, artifactStageDirPrefix+"recreated")
	fs := afero.NewOsFs()
	if phase == "write" {
		artifactSweepStartTime = func(int) *time.Time {
			started := time.Unix(1700000000, 0)
			return &started
		}
		require.NoError(t, fs.MkdirAll(root, 0o700))
		require.NoError(t, afero.WriteFile(fs, filepath.Join(root, "video.mp4"), []byte("payload"), 0o600))
		writeArtifactStageManifest(fs, root)
		return
	}
	body, err := afero.ReadFile(fs, filepath.Join(root, artifactStageManifestName))
	require.NoError(t, err)
	var manifest artifactStageManifest
	require.NoError(t, json.Unmarshal(body, &manifest))
	require.True(t, artifactStageSealed(&manifest), "secret must survive replacement of the ephemeral container cache")
	artifactSweepLiveness = func(int) fsutil.ProcessLiveness { return fsutil.ProcessAlive }
	artifactSweepStartTime = func(int) *time.Time {
		started := time.Unix(0, manifest.ProcessStartUnixNano).Add(time.Second)
		return &started
	}
	if phase == "foreign" {
		artifactSweepHostname = func() (string, error) { return manifest.Hostname + "-foreign", nil }
	}
	sweepArtifactStaging(fs, parent)
	exists, err := afero.Exists(fs, root)
	require.NoError(t, err)
	if phase == "foreign" {
		require.True(t, exists, "persisting the key must not weaken foreign-host refusal")
	} else {
		require.Equal(t, "sweep", phase)
		require.False(t, exists, "the same instance can reclaim its authenticated dead-owner root")
	}
}

func TestArtifactStagePlannedMountDestination(t *testing.T) {
	for _, native := range []bool{false, true} {
		for _, nested := range []bool{false, true} {
			for _, move := range []bool{false, true} {
				for _, rollback := range []bool{false, true} {
					name := "same-device bind mount"
					if native {
						name = "native cross-device symlink"
					}
					if nested {
						name += "/missing nested movie"
					} else {
						name += "/existing movie"
					}
					if move {
						name += "/move"
					} else {
						name += "/copy"
					}
					if rollback {
						name += "/rollback"
					}
					t.Run(name, func(t *testing.T) {
						base := afero.NewOsFs()
						root := t.TempDir()
						library := filepath.Join(root, "library")
						require.NoError(t, base.Mkdir(library, 0755))
						mountRoot := filepath.Join(library, "movie")
						folder := mountRoot
						subfolders := []string(nil)
						if nested {
							mountRoot = filepath.Join(library, "actor")
							folder = filepath.Join(mountRoot, "new", "movie")
							subfolders = []string{"actor", "new"}
						}
						destination := mountRoot
						if native {
							destination = nativeCrossDeviceDestination(t, root)
							if err := os.Symlink(destination, mountRoot); err != nil {
								t.Skipf("directory symlinks unavailable: %v", err)
							}
						} else {
							require.NoError(t, base.Mkdir(mountRoot, 0755))
						}
						fs := &stagingPlacementFS{Fs: base, mountRoot: mountRoot}
						sentinel := filepath.Join(mountRoot, "keep.txt")
						require.NoError(t, afero.WriteFile(fs, sentinel, []byte("foreign"), 0644))
						source := filepath.Join(root, "incoming", "ABC-123.mkv")
						require.NoError(t, fs.MkdirAll(filepath.Dir(source), 0755))
						sources := map[string]string{source: "video", filepath.Join(filepath.Dir(source), "ABC-123.srt"): "subtitle", filepath.Join(filepath.Dir(source), "ABC-123-cd2.mkv"): "part two"}
						for path, content := range sources {
							require.NoError(t, afero.WriteFile(fs, path, []byte(content), 0644))
						}
						movie := models.Movie{ID: "ABC-123", ContentID: "planned-mount", Title: "Nested destination", RenderGeneration: 1}
						orch := pr260RealApply(fs, &movie, organizer.MediaFormatConfig{}, nil, true)
						orch.organizer = organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "movie", SubfolderFormat: subfolders, FileFormat: "movie", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
						fenceErr := errors.New("publication rejected")
						fence := postPublishFence{movie: &movie}
						if rollback {
							fence.err = fenceErr
						}
						cmd := ApplyCmd{Movie: &movie, PublicationFence: fence, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: movie.ID}, DestPath: library, Organize: OrganizeOptions{MoveFiles: move}, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize}
						result, err := orch.Execute(context.Background(), cmd)
						if rollback {
							require.ErrorIs(t, err, fenceErr)
						} else {
							require.NoError(t, err)
							require.Equal(t, filepath.Join(folder, "movie.mkv"), result.OrganizeResult.NewPath)
							for file, want := range map[string]string{"movie.mkv": "video", "movie.srt": "subtitle", "movie-cd2.mkv": "part two"} {
								got, readErr := afero.ReadFile(fs, filepath.Join(folder, file))
								require.NoError(t, readErr)
								require.Equal(t, want, string(got))
							}
							nfo, readErr := afero.ReadFile(fs, result.NFOPath)
							require.NoError(t, readErr)
							require.Contains(t, string(nfo), movie.Title)
						}
						for path, want := range sources {
							got, readErr := afero.ReadFile(fs, path)
							if move && !rollback {
								require.ErrorIs(t, readErr, os.ErrNotExist)
							} else {
								require.NoError(t, readErr)
								require.Equal(t, want, string(got))
							}
						}
						got, readErr := afero.ReadFile(fs, sentinel)
						require.NoError(t, readErr)
						require.Equal(t, "foreign", string(got))
						require.Zero(t, fs.crossDeviceAttempts, "stage artifacts must never cross the mount boundary")
						require.NoError(t, afero.Walk(base, destination, func(path string, info os.FileInfo, walkErr error) error {
							require.NoError(t, walkErr)
							require.False(t, strings.HasPrefix(info.Name(), artifactStageDirPrefix), "stage residue: %s", path)
							if rollback && !info.IsDir() {
								require.Equal(t, "keep.txt", info.Name(), "rollback must remove all generated artifacts")
							}
							return nil
						}))
						pr260AssertStageGone(t, fs, root)
						pr260AssertStageGone(t, fs, library)
					})
				}
			}
		}
	}
}

func TestArtifactStageStationarySourceReadFailure(t *testing.T) {
	fs := afero.NewMemMapFs()
	library := filepath.Join(string(filepath.Separator), "library")
	source := filepath.Join(library, "missing", "movie.mkv")
	plan := &organizer.OrganizePlan{SourcePath: source, TargetPath: source, TargetDir: filepath.Dir(source)}
	orch := &applyOrchImpl{fs: fs, organizer: &stagingPlacementPlanner{plan: plan}}
	_, err := orch.allocateArtifactStageForApply(context.Background(), library, ApplyCmd{}, nil)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.ErrorContains(t, err, "stationary artifact source")
}

func TestArtifactStageAllocationFailureReleasesDuplicateClaim(t *testing.T) {
	base := afero.NewOsFs()
	root := t.TempDir()
	library := filepath.Join(root, "library")
	folder := filepath.Join(library, "movie")
	require.NoError(t, base.MkdirAll(folder, 0755))
	source := filepath.Join(root, "ABC-123.mkv")
	require.NoError(t, afero.WriteFile(base, source, []byte("video"), 0644))
	fs := &stagingPlacementFS{Fs: base, tempErrors: map[string]error{folder: os.ErrPermission}}
	movie := models.Movie{ID: "ABC-123", ContentID: "allocation-claim", RenderGeneration: 1}
	org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	tracker := organizer.NewDuplicateTracker(false)
	orch := &applyOrchImpl{fs: fs, organizer: org}
	cmd := ApplyCmd{Movie: &movie, PublicationFence: postPublishFence{movie: &movie}, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: movie.ID}, DestPath: library, Organize: OrganizeOptions{MoveFiles: true, DuplicateTracker: tracker}, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize}
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.ErrorIs(t, err, os.ErrPermission)
	require.Nil(t, stage)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan bool, 1)
	other := filepath.Join(root, "other.mkv")
	target := filepath.Join(folder, "movie.mkv")
	go func() { _, duplicate := tracker.ObserveClaim(ctx, other, target, true); done <- duplicate }()
	select {
	case duplicate := <-done:
		require.False(t, duplicate, "failed allocation must release claim")
	case <-ctx.Done():
		t.Fatal("duplicate claimant blocked after allocation failed")
	}
	tracker.ReleaseClaim(other, target)
	require.FileExists(t, source)
	pr260AssertStageGone(t, fs, library)
}

func TestArtifactProofCleanupFailureIsWarned(t *testing.T) {
	for _, lane := range []string{"cleanup", "sweep"} {
		t.Run(lane, func(t *testing.T) {
			parent := t.TempDir()
			base := afero.NewOsFs()
			root := filepath.Join(parent, artifactStageDirPrefix+"synthetic")
			require.NoError(t, base.MkdirAll(root, 0755))
			writeArtifactStageManifest(base, root)
			logPath := filepath.Join(parent, "cleanup.log")
			require.NoError(t, logging.InitLogger(&logging.Config{Level: "warn", Format: "json", Output: logPath}))
			defer logging.CloseLogger()
			denied := true
			attempts := 0
			fs := &hookLstaterFS{
				hookFS: hookFS{
					Fs: base,
					onRemove: func(path string) error {
						if denied && strings.HasSuffix(path, artifactStageProofSuffix) && strings.Contains(path, artifactStageQuarantineMark) {
							if _, err := base.Stat(path); err == nil {
								attempts++
								return os.ErrPermission
							}
						}
						return base.Remove(path)
					},
				},
			}
			if lane == "cleanup" {
				(&artifactStage{fs: fs, root: root}).cleanup()
			} else {
				markArtifactStageCompleted(base, root)
				sweepArtifactStaging(fs, parent)
			}
			require.Equal(t, 1, attempts)
			entries, err := afero.ReadDir(base, parent)
			require.NoError(t, err)
			var proof string
			for _, entry := range entries {
				require.False(t, entry.IsDir())
				if strings.HasSuffix(entry.Name(), artifactStageProofSuffix) {
					proof = filepath.Join(parent, entry.Name())
				}
			}
			require.NotEmpty(t, proof)
			denied = false
			sweepArtifactStaging(fs, parent)
			require.FileExists(t, proof)
			logging.CloseLogger()
			body, err := os.ReadFile(logPath)
			require.NoError(t, err)
			t.Logf("lane=%s proof_remove_attempts=%d residue=%s logfile=%s", lane, attempts, proof, string(body))
			var entry proofCleanupLogEntry
			require.NoError(t, json.Unmarshal(body, &entry))
			require.Equal(t, "warning", entry.Level)
			require.Equal(t, fmt.Sprintf("artifact staging proof cleanup retained %s (staging tree removed): %v; preserve this sidecar for inspection", proof, os.ErrPermission), entry.Message)
		})
	}
}

// Decode the structured message before comparing filesystem paths: log
// formatters escape Windows backslashes in their serialized output.
type proofCleanupLogEntry struct {
	Level   string `json:"level"`
	Message string `json:"msg"`
}

type recursiveRemovalSwapFS struct {
	afero.Fs
	root    string
	aside   string
	swapped bool
}

func (f *recursiveRemovalSwapFS) Open(path string) (afero.File, error) {
	file, err := f.Fs.Open(path)
	if err == nil && path == f.root && !f.swapped {
		if err := f.swap(path); err != nil {
			_ = file.Close()
			return nil, err
		}
	}
	return file, err
}

func (f *recursiveRemovalSwapFS) RemoveAll(path string) error {
	if err := f.swap(path); err != nil {
		return err
	}
	return f.Fs.RemoveAll(path)
}

func (f *recursiveRemovalSwapFS) swap(path string) error {
	if !f.swapped && path == f.root {
		info, err := f.Fs.Stat(path)
		if err != nil {
			return err
		}
		f.aside = path + ".retained"
		if err := f.Fs.Rename(path, f.aside); err != nil {
			return err
		}
		if err := f.Fs.MkdirAll(path, 0o700); err != nil {
			return err
		}
		if err := afero.WriteFile(f.Fs, filepath.Join(path, "foreign.bin"), []byte("foreign"), 0o600); err != nil {
			return err
		}
		stamp := info.ModTime().Add(time.Second)
		if err := f.Fs.Chtimes(path, stamp, stamp); err != nil {
			return err
		}
		f.swapped = true
	}
	return nil
}

func TestRecursiveStagingRemovalPreservesReplacementTree(t *testing.T) {
	base := afero.NewOsFs()
	root := filepath.Join(t.TempDir(), artifactStageDirPrefix+"owned"+artifactStageQuarantineMark+"test")
	require.NoError(t, base.MkdirAll(root, 0o700))
	require.NoError(t, afero.WriteFile(base, filepath.Join(root, "owned.bin"), []byte("owned"), 0o600))
	identity := artifactStageDirectoryIdentity(base, root)
	require.True(t, identity.known)
	fs := &recursiveRemovalSwapFS{Fs: base, root: root}
	err := removeArtifactTreeWithRetry(fs, root, identity)
	assert.Error(t, err)
	if runtime.GOOS == "windows" && !fs.swapped {
		require.ErrorIs(t, err, syscall.Errno(32))
		body, readErr := os.ReadFile(filepath.Join(root, "owned.bin"))
		require.NoError(t, readErr)
		assert.Equal(t, "owned", string(body))
		return
	}
	require.True(t, fs.swapped)
	body, err := os.ReadFile(filepath.Join(root, "foreign.bin"))
	require.NoError(t, err)
	assert.Equal(t, "foreign", string(body))
	_, err = os.Stat(fs.aside)
	require.NoError(t, err)
}

// The writable-parent exception is safe only when every admitted output is
// already resident. Multipart identity belongs to its own source, never to a
// different part that happens to share metadata or an alias at the target.
func TestArtifactStageReadonlyResidentAliases(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, kind := range []string{"primary", "primary and multipart", "wrong multipart", "pending multipart", "pending subtitle", "metadata", "artwork", "same bytes foreign", "move request"} {
			t.Run(string(mode)+"/"+kind, func(t *testing.T) {
				base := afero.NewOsFs()
				parent := t.TempDir()
				folder := filepath.Join(parent, "movie")
				require.NoError(t, base.Mkdir(folder, 0755))
				source, target := filepath.Join(folder, "ABC-123 original.mkv"), filepath.Join(folder, "ABC-123.mkv")
				require.NoError(t, afero.WriteFile(base, source, []byte("video"), 0644))
				if kind == "same bytes foreign" {
					require.NoError(t, afero.WriteFile(base, target, []byte("video"), 0644))
				} else {
					require.NoError(t, os.Link(source, target))
				}
				if kind == "primary and multipart" || kind == "wrong multipart" || kind == "pending multipart" {
					part := filepath.Join(folder, "ABC-123 original-cd2.mkv")
					require.NoError(t, afero.WriteFile(base, part, []byte("part"), 0644))
					if kind == "wrong multipart" {
						part = filepath.Join(folder, "ABC-123 original-cd3.mkv")
						require.NoError(t, afero.WriteFile(base, part, []byte("part"), 0644))
					}
					if kind != "pending multipart" {
						require.NoError(t, os.Link(part, filepath.Join(folder, "ABC-123-cd2.mkv")))
					}
				}
				if kind == "pending subtitle" {
					require.NoError(t, afero.WriteFile(base, filepath.Join(folder, "ABC-123 original.en.srt"), []byte("subtitle"), 0644))
				}
				fs := &stagingPlacementFS{Fs: base, tempErrors: map[string]error{folder: os.ErrPermission}}
				movie := models.Movie{ID: "ABC-123", ContentID: "readonly-alias", RenderGeneration: 1}
				org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "movie", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: mode}, template.NewEngine(), nil)
				cmd := ApplyCmd{Movie: &movie, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: movie.ID}, DestPath: folder, OperationMode: mode, GenerateNFO: kind == "metadata", Download: kind == "artwork", Organize: OrganizeOptions{MoveFiles: kind == "move request"}}
				plan, err := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: cmd.Match, Movie: &movie, DestDir: folder, OperationMode: mode, MoveFiles: cmd.Organize.MoveFiles})
				require.NoError(t, err)
				require.Equal(t, target, plan.TargetPath)
				orch := &applyOrchImpl{fs: fs, organizer: org}
				root, err := orch.allocateArtifactStageForApply(context.Background(), folder, cmd, plan)
				if kind == "primary" || kind == "primary and multipart" {
					require.NoError(t, err)
					require.Equal(t, parent, filepath.Dir(root))
					require.NoError(t, fs.RemoveAll(root))
					identities := make(map[string]artifactSourceIdentity)
					entries, readErr := afero.ReadDir(base, folder)
					require.NoError(t, readErr)
					for _, entry := range entries {
						path := filepath.Join(folder, entry.Name())
						identities[path] = captureArtifactSourceIdentity(base, path, entry)
						require.True(t, identities[path].hasDevIno)
					}
					for _, reject := range []bool{false, true} {
						apply := pr260RealApply(fs, &movie, organizer.MediaFormatConfig{}, nil, false)
						apply.organizer = org
						fence := postPublishFence{movie: &movie}
						if reject {
							fence.err = os.ErrPermission
						}
						cmd.PublicationFence = fence
						result, applyErr := apply.Execute(t.Context(), cmd)
						if reject {
							require.ErrorIs(t, applyErr, os.ErrPermission)
						} else {
							require.NoError(t, applyErr)
							require.Equal(t, target, result.OrganizeResult.NewPath)
						}
						for path, identity := range identities {
							current, statErr := os.Lstat(path)
							require.NoError(t, statErr)
							require.True(t, identity.matches(base, path, current), "resident identity changed: %s", path)
						}
					}
				} else {
					require.ErrorIs(t, err, os.ErrPermission)
				}
				pr260AssertStageGone(t, fs, parent)
			})
		}
	}
}
