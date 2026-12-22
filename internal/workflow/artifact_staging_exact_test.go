package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

type pr260ClosureFS struct {
	afero.Fs
	op, path string
	enabled  bool
}

func (f *pr260ClosureFS) MkdirAll(p string, m os.FileMode) error {
	if f.enabled && f.op == "mkdir" && p == f.path {
		return errors.New("mkdir denied")
	}
	return f.Fs.MkdirAll(p, m)
}
func (f *pr260ClosureFS) Mkdir(p string, m os.FileMode) error {
	if f.enabled && f.op == "temp" && filepath.Dir(p) == f.path {
		return errors.New("temp denied")
	}
	return f.Fs.Mkdir(p, m)
}
func (f *pr260ClosureFS) Stat(p string) (os.FileInfo, error) {
	if f.enabled && f.op == "stat" && p == f.path {
		return nil, errors.New("stat denied")
	}
	return f.Fs.Stat(p)
}

// The sibling admission lookup is no-follow: the stat fault must wedge
// LstatIfPossible as well, or the embedded Lstater answers around it.
func (f *pr260ClosureFS) LstatIfPossible(p string) (os.FileInfo, bool, error) {
	if f.enabled && f.op == "stat" && p == f.path {
		return nil, false, errors.New("stat denied")
	}
	if lst, ok := f.Fs.(afero.Lstater); ok {
		return lst.LstatIfPossible(p)
	}
	info, err := f.Fs.Stat(p)
	return info, false, err
}
func (f *pr260ClosureFS) Open(p string) (afero.File, error) {
	if f.enabled && f.op == "open" && p == f.path {
		return nil, errors.New("walk denied")
	}
	return f.Fs.Open(p)
}

func TestPR260ClosurePrepareFenceAndStageParent(t *testing.T) {
	for _, tc := range []struct{ name, op, want string }{{"parent", "mkdir", "create artifact staging parent"}, {"temp", "temp", "create artifact staging area"}} {
		t.Run(tc.name, func(t *testing.T) {
			base, root, source, sub, part, other, match := pr260FencedFiles(t, "closure-"+tc.name)
			dest := filepath.Join(root, "published")
			fs := &pr260ClosureFS{Fs: base, op: tc.op, path: root, enabled: true}
			cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "closure-" + tc.name}, match, dest)
			stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
			require.ErrorContains(t, err, tc.want)
			require.Nil(t, stage)
			pr260AssertNoFinals(t, base, dest)
			pr260AssertRetained(t, base, source, sub, part, other)
			pr260AssertStageGone(t, base, root)
		})
	}
	base, root, source, sub, part, other, match := pr260FencedFiles(t, "closure-no-fence")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "closure"}, match, filepath.Join(root, "published"))
	cmd.PublicationFence = nil
	stage, same, err := (&applyOrchImpl{fs: base}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	require.Nil(t, stage)
	require.Equal(t, cmd.DestPath, same.DestPath)
	cmd.PublicationFence = pr260FailureArtifactFencer{}
	cmd.Movie = nil
	stage, _, err = (&applyOrchImpl{fs: base}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	require.Nil(t, stage)
	cmd.Movie = &models.Movie{ContentID: "  "}
	stage, _, err = (&applyOrchImpl{fs: base}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	require.Nil(t, stage)
	pr260AssertRetained(t, base, source, sub, part, other)
	pr260AssertStageGone(t, base, root)
	pr260AssertNoFinals(t, base, cmd.DestPath)
}

func TestPR260ClosureMappingAndInstallGuard(t *testing.T) {
	base, root, source, sub, part, other, match := pr260FencedFiles(t, "closure-map")
	dest := filepath.Join(root, "published")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "closure-map"}, match, dest)
	stage, _, err := (&applyOrchImpl{fs: base}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	require.Equal(t, dest, func() string { p, e := stage.finalPath(stage.root); require.NoError(t, e); return p }())
	stage.inPlace = true
	outside := filepath.Join(filepath.Dir(root), "outside.nfo")
	_, err = stage.finalPath(outside)
	require.ErrorContains(t, err, "escapes staging area")
	sibling := filepath.Join(filepath.Dir(dest), "other.nfo")
	mapped, err := stage.finalPath(sibling)
	require.NoError(t, err)
	require.Equal(t, sibling, mapped)
	stage.cleanup()
	stage.cleanup()
	var empty *artifactStage
	empty.cleanup()
	pr260AssertStageGone(t, base, root)
	stage, _, err = (&applyOrchImpl{fs: base}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	stage.inPlace = true
	stage.cleanup()
	preserved, err := stage.installTree("", "", nil, "", "", nil)
	require.NoError(t, err)
	require.False(t, preserved)
	pr260AssertRetained(t, base, source, sub, part, other)
	pr260AssertNoFinals(t, base, dest)
}

func TestPR260ClosurePublicationValidationAndPathMapping(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*artifactStage, *applyPipelineState, string)
		want   string
	}{
		{"movie missing", func(s *artifactStage, _ *applyPipelineState, _ string) { s.original.Movie = nil }, "requires movie content id"},
		{"download escapes", func(_ *artifactStage, state *applyPipelineState, root string) {
			state.downloadPaths = []string{filepath.Join(root, "outside.jpg")}
		}, "escapes staging area"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, root, source, sub, part, other, match := pr260FencedFiles(t, "closure-"+tc.name)
			dest := filepath.Join(root, "published")
			cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "closure-" + tc.name}, match, dest)
			stage, _, err := (&applyOrchImpl{fs: base}).prepareArtifact(context.Background(), cmd)
			require.NoError(t, err)
			state := &applyPipelineState{}
			tc.mutate(stage, state, root)
			err = stage.publish(context.Background(), &applyOrchImpl{fs: base}, state, nil)
			require.ErrorContains(t, err, tc.want)
			stage.cleanup()
			pr260AssertRetained(t, base, source, sub, part, other)
			pr260AssertStageGone(t, base, root)
		})
	}
}

func TestPR260ClosureHelperStemAndMode(t *testing.T) {
	require.Equal(t, "abc", stagedArtifactMultipartRoot("ABC-disc2"))
	require.Empty(t, stagedArtifactMultipartRoot("ABC-discX"))
	base, root, source, sub, part, other, match := pr260FencedFiles(t, "closure-mode")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "closure-mode"}, match, "")
	cmd.OperationMode = operationmode.OperationModeMetadataArtwork
	cmd.Organize.Skip = true
	cmd.GenerateNFO = true
	stage, _, err := (&applyOrchImpl{fs: base}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	require.Equal(t, filepath.Dir(source), stage.finalRoot)
	stage.cleanup()
	pr260AssertRetained(t, base, source, sub, part, other)
	pr260AssertStageGone(t, base, root)
}

func TestPR260ExactOrganizerSeamsAndResultFallback(t *testing.T) {
	for _, tc := range []struct {
		name, want  string
		claim, skip bool
	}{{"claim missing planner", "planned execution seam", true, false}, {"publish missing planner", "planned execution seam", false, false}, {"duplicate skipped", "", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			base, root, source, sub, part, other, match := pr260FencedFiles(t, "exact-"+tc.name)
			dest := filepath.Join(root, "published")
			cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "exact-" + tc.name}, match, dest)
			cmd.Organize.Skip = false
			if tc.claim {
				cmd.Organize.DuplicateTracker = organizer.NewDuplicateTracker(false)
			}
			orch := &applyOrchImpl{fs: base}
			stage, _, err := orch.prepareArtifact(context.Background(), cmd)
			if tc.claim {
				require.Nil(t, stage)
				require.ErrorContains(t, err, tc.want)
			} else {
				require.NoError(t, err)
				state := &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: "", DuplicateSkipped: tc.skip}}
				err = stage.publish(context.Background(), orch, state, nil)
				if tc.skip {
					require.NoError(t, err)
				} else {
					require.ErrorContains(t, err, tc.want)
				}
				stage.cleanup()
			}
			pr260AssertRetained(t, base, source, sub, part, other)
			pr260AssertNoFinals(t, base, dest)
			pr260AssertStageGone(t, base, root)
		})
	}
}
func TestPR260ExactPreservedPosterInvalidatesVerification(t *testing.T) {
	base, root, source, sub, part, other, match := pr260FencedFiles(t, "exact-poster")
	dest := filepath.Join(root, "published")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "exact-poster"}, match, dest)
	stage, _, err := (&applyOrchImpl{fs: base}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	staged := filepath.Join(stage.root, "poster.jpg")
	target := filepath.Join(dest, "poster.jpg")
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))
	require.NoError(t, base.MkdirAll(dest, 0o755))
	require.NoError(t, afero.WriteFile(base, target, []byte("current"), 0o644))
	state := &applyPipelineState{downloadPaths: []string{staged}}
	steps := &stepCompletion{PosterVerified: true}
	err = stage.publish(context.Background(), &applyOrchImpl{fs: base}, state, steps)
	require.NoError(t, err)
	require.False(t, steps.PosterVerified)
	b, e := afero.ReadFile(base, target)
	require.NoError(t, e)
	require.Equal(t, "current", string(b))
	require.Empty(t, state.downloadPaths, "preserved artwork is not owned by this apply")
	stage.cleanup()
	pr260AssertRetained(t, base, source, sub, part, other)
	pr260AssertStageGone(t, base, root)
}

func TestPR260ExactSiblingCopyAndMissingMetadataSource(t *testing.T) {
	base, root, source, sub, part, other, match := pr260FencedFiles(t, "exact-sidecopy")
	fs := &pr260FiniteCopyFS{Fs: base, op: "staged create", source: sub}
	dest := filepath.Join(root, "published")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "exact-sidecopy"}, match, dest)
	cmd.Organize.Skip = false
	stage, _, err := (&applyOrchImpl{fs: fs, organizer: subtitleStagingOrganizer(fs)}).prepareArtifact(context.Background(), cmd)
	require.Nil(t, stage)
	require.ErrorContains(t, err, "create staged source")
	pr260AssertRetained(t, base, source, sub, part, other)
	pr260AssertStageGone(t, base, root)
	pr260AssertNoFinals(t, base, dest)
	cmd.Organize.Skip = true
	cmd.GenerateNFO = true
	cmd.OperationMode = operationmode.OperationModeMetadataArtwork
	cmd.DestPath = ""
	cmd.Match.Path = ""
	stage, _, err = (&applyOrchImpl{fs: base}).prepareArtifact(context.Background(), cmd)
	require.Nil(t, stage)
	require.ErrorContains(t, err, "requires a source path")
	pr260AssertRetained(t, base, source, sub, part, other)
	pr260AssertStageGone(t, base, root)
}
func TestPR260ExactGuardedDirtyAndInvalidRel(t *testing.T) {
	markArtifactDirty(ApplyCmd{})
	markArtifactDirty(ApplyCmd{Movie: &models.Movie{ContentID: " ", RenderGeneration: 2}, PublicationFence: pr260FailureArtifactFencer{}})
	base, root, source, sub, part, other, match := pr260FencedFiles(t, "exact-rel")
	dest := filepath.Join(root, "published")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "exact-rel"}, match, dest)
	stage, _, err := (&applyOrchImpl{fs: base}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	_, err = stage.finalPath("relative-path.nfo")
	require.ErrorContains(t, err, "escapes staging area")
	stage.cleanup()
	pr260AssertRetained(t, base, source, sub, part, other)
	pr260AssertStageGone(t, base, root)
	pr260AssertNoFinals(t, base, dest)
}

func TestPR260ExactSuccessfulClaimSettlement(t *testing.T) {
	base, root, source, sub, part, other, match := pr260FencedFiles(t, "exact-settle")
	dest := filepath.Join(root, "published")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "exact-settle"}, match, dest)
	stage, _, err := (&applyOrchImpl{fs: base}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	tracker := organizer.NewDuplicateTracker(false)
	winner := filepath.Join(root, "incoming", "winner.mp4")
	target := filepath.Join(dest, "winner.mp4")
	_, duplicate := tracker.ObserveClaim(context.Background(), winner, target, true)
	require.False(t, duplicate)
	stage.original.Organize.DuplicateTracker = tracker
	stage.duplicatePlan = &organizer.OrganizePlan{SourcePath: winner, TargetPath: target}
	stage.finishDuplicateClaim(nil)
	require.Nil(t, stage.duplicatePlan)
	_, duplicate = tracker.ObserveClaim(context.Background(), source, target, true)
	require.True(t, duplicate, "successful claim remains settled")
	stage.cleanup()
	pr260AssertRetained(t, base, source, sub, part, other)
	pr260AssertStageGone(t, base, root)
	pr260AssertNoFinals(t, base, dest)
}

func TestPR260ClosureStageSiblingAndWalkFaults(t *testing.T) {
	for _, tc := range []struct{ name, op, want string }{{"sibling stat", "stat", "artifact staging sibling"}, {"walk root", "open", "walk staged artifacts"}} {
		t.Run(tc.name, func(t *testing.T) {
			base, root, source, sub, part, other, match := pr260FencedFiles(t, "closure-"+tc.name)
			dest := filepath.Join(root, "published")
			fs := &pr260ClosureFS{Fs: base}
			cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "closure-" + tc.name}, match, dest)
			if tc.op == "stat" {
				cmd.Organize.Skip = false
				fs.op = "stat"
				fs.path = part
				fs.enabled = true
				stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
				require.Nil(t, stage)
				require.ErrorContains(t, err, tc.want)
			} else {
				stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
				require.NoError(t, err)
				fs.op = "open"
				fs.path = stage.root
				fs.enabled = true
				_, err = stage.installTree("", "", nil, "", "", nil)
				require.ErrorContains(t, err, tc.want)
				fs.enabled = false
				stage.cleanup()
			}
			pr260AssertRetained(t, base, source, sub, part, other)
			pr260AssertNoFinals(t, base, dest)
			pr260AssertStageGone(t, base, root)
		})
	}
}

func TestPR260ExactNonregularMatchingSidecarSkipped(t *testing.T) {
	base, root, source, sub, part, other, match := pr260FencedFiles(t, "exact-symlink")
	link := filepath.Join(filepath.Dir(source), "PR260-EXACT-SYMLINK.fr.srt")
	outsideDir := filepath.Join(root, "link-target")
	require.NoError(t, os.Mkdir(outsideDir, 0o755))
	require.NoError(t, os.Symlink(outsideDir, link))
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "exact-symlink"}, match, filepath.Join(root, "published"))
	cmd.Organize.Skip = false
	stage, _, err := (&applyOrchImpl{fs: base}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	for _, s := range stage.siblings {
		require.NotEqual(t, link, s.sourcePath)
	}
	info, e := os.Lstat(link)
	require.NoError(t, e)
	require.True(t, info.Mode()&os.ModeSymlink != 0)
	stage.cleanup()
	pr260AssertRetained(t, base, source, sub, part, other)
	pr260AssertStageGone(t, base, root)
	pr260AssertNoFinals(t, base, cmd.DestPath)
}

type pr260FiniteAuthorityFence struct {
	pr260FailureArtifactFencer
	authoritative *models.Movie
	result        error
	callbacks     int
}

func (f *pr260FiniteAuthorityFence) WithApplyArtifactPublicationFence(_ context.Context, _ string, _ int64, cb func(*models.Movie) error) error {
	if f.result != nil {
		return f.result
	}
	f.callbacks++
	return cb(f.authoritative)
}
func TestPR260FiniteArtifactPublicationAuthorityAndFallback(t *testing.T) {
	for _, tc := range []struct {
		name          string
		authoritative *models.Movie
		fenceErr      error
		persisted     bool
		want          string
		publish       bool
		rejected      bool
		callbacks     int
	}{
		{name: "nil authority", want: "authoritative movie changed", callbacks: 1},
		{name: "generation changed", authoritative: &models.Movie{RenderGeneration: 9}, want: "authoritative movie changed", callbacks: 1},
		{name: "stale rejection", fenceErr: database.ErrApplyPublicationStale, want: database.ErrApplyPublicationStale.Error(), rejected: true},
		{name: "persisted missing", fenceErr: database.ErrNotFound, persisted: true, want: "record not found"},
		{name: "legacy missing", fenceErr: database.ErrNotFound, publish: true},
		{name: "matching authority", authoritative: &models.Movie{RenderGeneration: 3}, publish: true, callbacks: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "authority-"+tc.name)
			dest := filepath.Join(root, "published")
			fencer := &pr260FiniteAuthorityFence{authoritative: tc.authoritative, result: tc.fenceErr}
			cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "pr260-authority", RenderGeneration: 3}, match, dest)
			cmd.PublicationFence = fencer
			cmd.PersistedMovie = tc.persisted
			orch := &applyOrchImpl{fs: base}
			stage, _, err := orch.prepareArtifact(context.Background(), cmd)
			require.NoError(t, err)
			defer stage.cleanup()
			staged := filepath.Join(stage.root, "generated.nfo")
			require.NoError(t, afero.WriteFile(base, staged, []byte("rendered"), 0o644))
			state := &applyPipelineState{nfoPath: staged, downloadPaths: []string{staged}}
			err = stage.publish(context.Background(), orch, state, nil)
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.callbacks, fencer.callbacks)
			require.Equal(t, tc.rejected, stage.rejected)
			if tc.rejected {
				require.Empty(t, state.nfoPath)
				require.Empty(t, state.downloadPaths)
			}
			if tc.publish {
				b, e := afero.ReadFile(base, filepath.Join(dest, "generated.nfo"))
				require.NoError(t, e)
				require.Equal(t, "rendered", string(b))
				require.Equal(t, filepath.Join(dest, "generated.nfo"), state.nfoPath)
			} else {
				pr260AssertNoFinals(t, base, dest)
			}
			pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
		})
	}
}
func TestPR260FiniteArtifactFenceErrorKeepsOwnedStageUntilCleanup(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "authority-error")
	fencer := &pr260FiniteAuthorityFence{result: errors.New("fence transaction denied")}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "pr260-error"}, match, filepath.Join(root, "published"))
	cmd.PublicationFence = fencer
	orch := &applyOrchImpl{fs: base}
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	staged := filepath.Join(stage.root, "generated.nfo")
	require.NoError(t, afero.WriteFile(base, staged, []byte("rendered"), 0o644))
	err = stage.publish(context.Background(), orch, &applyPipelineState{}, nil)
	require.ErrorContains(t, err, "fence transaction denied")
	b, e := afero.ReadFile(base, staged)
	require.NoError(t, e)
	require.Equal(t, "rendered", string(b))
	stage.cleanup()
	pr260AssertStageGone(t, base, root)
	pr260AssertNoFinals(t, base, filepath.Join(root, "published"))
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

// Round-50 coverage for internal/workflow/artifact_staging.go:855 — the
// deferred-copy observe is bound to the install's identity
// (Codex P1 ntCe6, PR #276). When the observe refuses with something OTHER
// than the typed successor-unproven class, the apply must propagate the
// error wrapped as "bind copy-installed sidecar" rather than swallowing it.

var errBoundObserveInjected = errors.New("injected observe failure")

func TestDeferredCopiedSidecarBoundObserveGenericErrorWraps(t *testing.T) {
	base, root, source, _, _, _, match := pr260FencedFiles(t, "bound-observe-wrap")
	dest := root + "/library"
	real := organizer.NewOrganizer(base, &organizer.Config{
		FolderFormat: "movie", FileFormat: "movie", RenameFile: true,
		OperationMode: operationmode.OperationModeOrganize,
		MoveSubtitles: true, SubtitleExtensions: []string{".srt"},
	}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: real}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "bound-observe-wrap"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Download = false

	old := observeBoundSidecarPublish
	t.Cleanup(func() { observeBoundSidecarPublish = old })
	observeBoundSidecarPublish = func(b *downloader.ReplacementBatch, destination string, installed *fsutil.BoundInstallIdentity) error {
		return errBoundObserveInjected
	}

	stage, _, publishErr := verifiedStagePublish(t, orch, real, base, root, source, dest, match, cmd)
	defer stage.cleanup()

	require.Error(t, publishErr)
	require.True(t, errors.Is(publishErr, errBoundObserveInjected), "the injected refusal unwraps through the wrap; got %v", publishErr)
	assert.Contains(t, publishErr.Error(), "bind copy-installed sidecar")
}

type pr260StageFaultFS struct {
	afero.Fs
	operation, path string
	enabled         bool
}

func (f *pr260StageFaultFS) inject(op, name string) error {
	if f.enabled && op == f.operation && filepath.Clean(name) == filepath.Clean(f.path) {
		return errors.New("pr260 finite fault: " + op)
	}
	return nil
}
func (f *pr260StageFaultFS) Stat(name string) (os.FileInfo, error) {
	if err := f.inject("stat", name); err != nil {
		return nil, err
	}
	return f.Fs.Stat(name)
}
func (f *pr260StageFaultFS) MkdirAll(name string, mode os.FileMode) error {
	if err := f.inject("mkdir", name); err != nil {
		return err
	}
	return f.Fs.MkdirAll(name, mode)
}
func (f *pr260StageFaultFS) Remove(name string) error {
	if err := f.inject("remove", name); err != nil {
		return err
	}
	return f.Fs.Remove(name)
}
func (f *pr260StageFaultFS) Rename(old, new string) error {
	if err := f.inject("rename", new); err != nil {
		return err
	}
	return f.Fs.Rename(old, new)
}

func TestPR260FiniteArtifactInstallFailuresAndRetry(t *testing.T) {
	for _, tc := range []struct {
		name, op, where, want string
		existing              bool
	}{
		{"destination mkdir", "mkdir", "parent", "create artifact destination", false},
		{"destination stat", "stat", "target", "inspect artifact destination", false},
		{"existing remove", "remove", "target", "replace artifact destination", true},
		{"rename", "rename", "target", "publish staged artifact", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "install-"+strings.ReplaceAll(tc.name, " ", "-"))
			dest := filepath.Join(root, "published")
			fs := &pr260StageFaultFS{Fs: base}
			cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "pr260-install"}, match, dest)
			stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
			require.NoError(t, err)
			defer stage.cleanup()
			staged := filepath.Join(stage.root, "generated.nfo")
			require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))
			target := filepath.Join(dest, "generated.nfo")
			if tc.existing {
				require.NoError(t, base.MkdirAll(dest, 0o755))
				require.NoError(t, afero.WriteFile(base, target, []byte("current"), 0o644))
			}
			fs.operation = tc.op
			fs.path = target
			if tc.where == "parent" {
				fs.path = dest
			}
			fs.enabled = true
			err = stage.publish(context.Background(), &applyOrchImpl{fs: fs}, &applyPipelineState{}, nil)
			require.ErrorContains(t, err, tc.want)
			if tc.existing {
				b, e := afero.ReadFile(base, target)
				require.NoError(t, e)
				require.Equal(t, "current", string(b))
			} else {
				exists, e := afero.Exists(base, target)
				require.NoError(t, e)
				require.False(t, exists)
			}
			pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
			fs.enabled = false
			_, err = stage.installTree("", "", nil, "", "", nil)
			require.NoError(t, err)
			b, err := afero.ReadFile(base, target)
			require.NoError(t, err)
			require.Equal(t, "new", string(b))
		})
	}
}

func TestPR260FiniteArtifactRehomeFaultsRetainSidecars(t *testing.T) {
	for _, tc := range []struct {
		name, op, where, want string
		existing              bool
	}{
		{"sidecar inspect", "stat", "source", "inspect staged sidecar", false},
		{"sidecar mkdir", "mkdir", "parent", "create staged sidecar directory", false},
		{"target inspect", "stat", "target", "inspect staged sidecar target", false},
		{"target remove", "remove", "target", "replace staged sidecar", true},
		{"sidecar rename", "rename", "target", "stage sidecar", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "rehome-"+strings.ReplaceAll(tc.name, " ", "-"))
			fs := &pr260StageFaultFS{Fs: base}
			dest := filepath.Join(root, "published")
			cmd := ApplyCmd{Movie: &models.Movie{ContentID: "pr260-rehome"}, PublicationFence: pr260FailureArtifactFencer{}, Match: match, DestPath: dest, Organize: OrganizeOptions{MoveFiles: false}}
			stage, _, err := (&applyOrchImpl{fs: fs, organizer: subtitleStagingOrganizer(fs)}).prepareArtifact(context.Background(), cmd)
			require.NoError(t, err)
			defer stage.cleanup()
			require.NotEmpty(t, stage.siblings)
			video := filepath.Join(stage.root, "renamed", "NEW.mp4")
			// Copy-mode multipart video is a real admitted generic sibling;
			// subtitle inputs never enter this rehome lane.
			sibling := ""
			for _, admitted := range stage.siblings {
				if admitted.sourcePath == multipart {
					require.False(t, admitted.subtitle)
					sibling = admitted.stagedPath
				}
			}
			require.NotEmpty(t, sibling)
			target := filepath.Join(filepath.Dir(video), stagedArtifactSiblingName(filepath.Base(stage.stagedSource), filepath.Base(video), filepath.Base(sibling)))
			require.NoError(t, base.MkdirAll(filepath.Dir(target), 0o755))
			if tc.existing {
				require.NoError(t, afero.WriteFile(base, target, []byte("current"), 0o644))
			}
			fs.operation = tc.op
			fs.path = target
			if tc.where == "source" {
				fs.path = sibling
			}
			if tc.where == "parent" {
				fs.path = filepath.Dir(target)
			}
			fs.enabled = true
			err = stage.rehomeRemainingSiblings(video, nil)
			require.ErrorContains(t, err, tc.want)
			if tc.existing {
				b, e := afero.ReadFile(base, target)
				require.NoError(t, e)
				require.Equal(t, "current", string(b))
			}
			pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
			fs.enabled = false
			require.NoError(t, stage.rehomeRemainingSiblings(video, nil))
			b, err := afero.ReadFile(base, target)
			require.NoError(t, err)
			original, readErr := afero.ReadFile(base, multipart)
			require.NoError(t, readErr)
			require.Equal(t, string(original), string(b))
		})
	}
}

func TestPR260FiniteInstallRootInspectAndPreservedMedia(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "install-root")
	dest := filepath.Join(root, "published")
	failRoot := ""
	fail := false
	fs := &hookFS{
		Fs: base,
		onStat: func(name string) (os.FileInfo, error) {
			if fail && name == failRoot {
				return nil, errors.New("root inspect denied")
			}
			return base.Stat(name)
		},
	}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "pr260-install-root"}, match, dest)
	stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stage.inPlace = true
	failRoot = stage.root
	fail = true
	_, err = stage.installTree("", "", nil, "", "", nil)
	require.ErrorContains(t, err, "inspect staged artifact root")
	pr260AssertNoFinals(t, base, dest)
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
	fail = false
	staged := filepath.Join(stage.root, "poster.jpg")
	target := filepath.Join(dest, "poster.jpg")
	require.NoError(t, afero.WriteFile(base, staged, []byte("replacement"), 0o644))
	require.NoError(t, base.MkdirAll(dest, 0o755))
	require.NoError(t, afero.WriteFile(base, target, []byte("current"), 0o644))
	preserved, err := stage.installTree("", "", []string{staged}, "", "", nil)
	require.NoError(t, err)
	require.True(t, preserved)
	b, err := afero.ReadFile(base, target)
	require.NoError(t, err)
	require.Equal(t, "current", string(b))
	exists, err := afero.Exists(base, staged)
	require.NoError(t, err)
	require.True(t, exists)
	stage.original.OverwriteExistingMedia = true
	preserved, err = stage.installTree("", "", []string{staged}, "", "", nil)
	require.NoError(t, err)
	require.False(t, preserved)
	b, err = afero.ReadFile(base, target)
	require.NoError(t, err)
	require.Equal(t, "replacement", string(b))
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}
func TestPR260FiniteInstallDirectoryTargetRetainsStagedPayload(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "install-directory")
	dest := filepath.Join(root, "published")
	stage, _, err := (&applyOrchImpl{fs: base}).prepareArtifact(context.Background(), pr260ArtifactFailureCommand(&models.Movie{ContentID: "pr260-directory"}, match, dest))
	require.NoError(t, err)
	defer stage.cleanup()
	staged := filepath.Join(stage.root, "artwork.jpg")
	target := filepath.Join(dest, "artwork.jpg")
	require.NoError(t, afero.WriteFile(base, staged, []byte("rendered"), 0o644))
	require.NoError(t, base.MkdirAll(target, 0o755))
	_, err = stage.installTree("", "", nil, "", "", nil)
	require.ErrorContains(t, err, "artifact destination is a directory")
	b, e := afero.ReadFile(base, staged)
	require.NoError(t, e)
	require.Equal(t, "rendered", string(b))
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

func TestPR260InstallPathsValidatesBeforePublishing(t *testing.T) {
	fs := afero.NewMemMapFs()
	stageRoot := filepath.Join("stage", "owned")
	finalRoot := filepath.Join("library", "movie")
	outside := filepath.Join("incoming", "outside.jpg")
	unrelated := filepath.Join("incoming", "unrelated.txt")
	require.NoError(t, fs.MkdirAll(filepath.Dir(outside), 0o755))
	require.NoError(t, afero.WriteFile(fs, outside, []byte("outside"), 0o644))
	require.NoError(t, afero.WriteFile(fs, unrelated, []byte("unrelated"), 0o644))
	stage := &artifactStage{fs: fs, root: stageRoot, finalRoot: finalRoot}

	preserved, err := stage.installPaths([]string{outside}, nil, "", "", nil)
	require.ErrorContains(t, err, "staged path escapes staging area")
	require.False(t, preserved)
	outsideBytes, readErr := afero.ReadFile(fs, outside)
	require.NoError(t, readErr)
	require.Equal(t, "outside", string(outsideBytes))
	unrelatedBytes, readErr := afero.ReadFile(fs, unrelated)
	require.NoError(t, readErr)
	require.Equal(t, "unrelated", string(unrelatedBytes))
	exists, statErr := afero.Exists(fs, finalRoot)
	require.NoError(t, statErr)
	require.False(t, exists)
}

func TestPR260InstallPathsAllowsInPlaceParentMapping(t *testing.T) {
	fs := afero.NewMemMapFs()
	finalRoot := filepath.Join("incoming", "movie.mp4")
	source := filepath.Join(filepath.Dir(finalRoot), "movie.srt")
	require.NoError(t, fs.MkdirAll(filepath.Dir(source), 0o755))
	require.NoError(t, afero.WriteFile(fs, source, []byte("subtitle"), 0o644))
	stage := &artifactStage{fs: fs, root: filepath.Join("stage", "owned"), finalRoot: finalRoot, inPlace: true}

	preserved, err := stage.installPaths([]string{source}, []string{source}, "", "", nil)
	require.NoError(t, err)
	require.True(t, preserved)
	content, err := afero.ReadFile(fs, source)
	require.NoError(t, err)
	require.Equal(t, "subtitle", string(content))
}

func TestDeferredCopyPlainErrorSidecarRetainsRefusal(t *testing.T) {
	env := setupCopyIntentE2E(t, "copy-plain-error-rehome")
	probePlan, err := env.org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest, ForceUpdate: true, OperationMode: operationmode.OperationModeOrganize})
	require.NoError(t, err)
	subMoves := env.org.PlanSubtitleMoves(probePlan)
	require.Len(t, subMoves, 1)
	subTarget := subMoves[0].NewPath

	flag := &atomic.Bool{}
	denyFS := &hookFS{
		Fs: env.fs,
		onOpen: func(name string) (afero.File, error) {
			if flag.Load() && filepath.Clean(name) == filepath.Clean(env.subtitle) {
				return nil, errors.New("deny-open-read fault")
			}
			return env.fs.Open(name)
		},
	}
	engine := template.NewEngine()
	denyOrg := organizer.NewOrganizer(denyFS, &organizer.Config{FolderFormat: "<ACTRESS>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, engine, nil)
	env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: denyOrg, preExecute: func(*organizer.OrganizePlan) {
		flag.Store(true)
	}}

	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, false, organizer.LinkModeNone, false, false)
	result, err := env.orch.Execute(t.Context(), cmd)
	require.NoError(t, err)
	require.NotNil(t, result.OrganizeResult)
	video := result.OrganizeResult.NewPath
	require.FileExists(t, video)

	reported := false
	for _, sr := range result.OrganizeResult.Subtitles {
		if filepath.Clean(sr.NewPath) == filepath.Clean(subTarget) {
			reported = true
			require.Error(t, sr.Error, "the copy refusal rides the seat")
			assert.False(t, fsutil.PublishCompleted(sr.Error), "pre-install failure proves nothing installed")
			assert.False(t, sr.Copied)
			assert.False(t, sr.Skipped)
		}
	}
	require.True(t, reported)

	require.NoFileExists(t, subTarget, "a failed subtitle must not gain generic fallback publication authority")
	busy, err := afero.Exists(env.fs, subTarget+fsutil.ReplacementBusySuffix)
	require.NoError(t, err)
	assert.False(t, busy, "the failed sidecar released its claim without publishing")
	pr260AssertRetained(t, env.fs, env.source, env.subtitle, env.multipart, env.unrelated)
	pr260AssertStageGone(t, env.fs, filepath.Dir(env.dest))

	ledger := p3Ledger(t, env.repo, result.OperationID)
	pinned := false
	for _, pd := range ledger.PlannedDeletes {
		if pd.Path == subTarget {
			pinned = true
		}
		assert.NotEqual(t, video, pd.Path, "the graduated primary pin was consumed")
	}
	assert.False(t, pinned, "the failed subtitle acquires no fallback ownership pin")
	assert.NotContains(t, ledger.Delete, subTarget)

	res, revErr := history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
	require.NoError(t, revErr)
	require.Equal(t, 1, res.Succeeded)
	gone, err := afero.Exists(env.fs, subTarget)
	require.NoError(t, err)
	assert.False(t, gone, "no refused sidecar is published before or after revert")
	require.FileExists(t, video, "the installed copy primary is retained")
	pr260AssertRetained(t, env.fs, env.source, env.subtitle, env.multipart, env.unrelated)
}

func TestPR260FiniteInPlaceMappingRejectsOutsideParent(t *testing.T) {
	fs, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "inplace-mapping")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "pr260-inplace-mapping"}, match, filepath.Join(root, "published"))
	cmd.OperationMode = operationmode.OperationModeInPlace
	cmd.Organize.Skip = false
	stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	parentPath := filepath.Join(filepath.Dir(stage.finalRoot), "existing.nfo")
	mapped, err := stage.finalPath(parentPath)
	require.NoError(t, err)
	require.Equal(t, parentPath, mapped)
	_, err = stage.finalPath(filepath.Join(filepath.Dir(root), "outside.nfo"))
	require.ErrorContains(t, err, "escapes staging area")
	stage.cleanup()
	pr260AssertStageGone(t, fs, root)
	pr260AssertNoFinals(t, fs, cmd.DestPath)
	pr260AssertRetained(t, fs, source, subtitle, multipart, unrelated)
}

func TestPR260FiniteStageSidecarSelectionKeepsUnrelated(t *testing.T) {
	fs, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "sidecar-selection")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "pr260-sidecar-selection"}, match, filepath.Join(root, "published"))
	cmd.Organize.Skip = false
	stage, stagedCmd, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(stage.root, ".source", filepath.Base(source)), stage.stagedSource)
	require.Equal(t, stage.stagedSource, stagedCmd.Match.Path)
	require.Equal(t, stage.root, stagedCmd.DestPath)
	require.NotEmpty(t, stage.siblings)
	for _, sibling := range stage.siblings {
		require.NotEqual(t, unrelated, sibling.sourcePath)
		_, err := afero.ReadFile(fs, sibling.stagedPath)
		require.NoError(t, err)
	}
	stage.cleanup()
	pr260AssertStageGone(t, fs, root)
	pr260AssertNoFinals(t, fs, cmd.DestPath)
	pr260AssertRetained(t, fs, source, subtitle, multipart, unrelated)
}

func TestPR260FiniteSidecarMissingDuringRehomeLeavesOriginal(t *testing.T) {
	fs, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "missing-sidecar")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "pr260-missing-sidecar"}, match, filepath.Join(root, "published"))
	cmd.Organize.Skip = false
	stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	require.NotEmpty(t, stage.siblings)
	absent := stage.siblings[0].stagedPath
	require.NoError(t, fs.Remove(absent))
	stagedVideo := filepath.Join(stage.root, "renamed.mp4")
	err = stage.rehomeRemainingSiblings(stagedVideo, nil)
	require.NoError(t, err)
	exists, err := afero.Exists(fs, absent)
	require.NoError(t, err)
	require.False(t, exists)
	pr260AssertRetained(t, fs, source, subtitle, multipart, unrelated)
	stage.cleanup()
	pr260AssertStageGone(t, fs, root)
	pr260AssertNoFinals(t, fs, cmd.DestPath)
}

func TestPR260FinitePublicationRequiresOrganizeResultRetainsInputs(t *testing.T) {
	fs, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "no-organize-result")
	dest := filepath.Join(root, "published")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "pr260-no-organize-result"}, match, dest)
	cmd.Organize.Skip = false
	stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	err = stage.publish(context.Background(), &applyOrchImpl{fs: fs}, &applyPipelineState{}, nil)
	require.ErrorContains(t, err, "has no organize result")
	pr260AssertNoFinals(t, fs, dest)
	pr260AssertRetained(t, fs, source, subtitle, multipart, unrelated)
	stage.cleanup()
	pr260AssertStageGone(t, fs, root)
}

func TestPR260FiniteStageNoArtifactAndInPlaceDestinationFallback(t *testing.T) {
	fs, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "fallback")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "pr260-fallback"}, match, filepath.Join(root, "published"))
	orch := &applyOrchImpl{fs: fs}
	cmd.DryRun = true
	stage, unchanged, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	require.Nil(t, stage)
	require.Equal(t, cmd.DestPath, unchanged.DestPath)
	cmd.DryRun = false
	cmd.Download = false
	cmd.Organize.Skip = true
	stage, _, err = orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	require.Nil(t, stage)
	cmd.Download = true
	cmd.OperationMode = operationmode.OperationModeInPlaceNoRenameFolder
	cmd.DestPath = ""
	stage, staged, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	require.Equal(t, filepath.Dir(source), stage.finalRoot)
	require.Equal(t, stage.root, staged.DestPath)
	stage.cleanup()
	pr260AssertStageGone(t, fs, root)
	pr260AssertRetained(t, fs, source, subtitle, multipart, unrelated)
}

func TestPR260FinitePublishCanceledBeforeFenceRetainsInputs(t *testing.T) {
	fs, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "publish-canceled")
	dest := filepath.Join(root, "published")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "pr260-publish-canceled"}, match, dest)
	stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	staged := filepath.Join(stage.root, "movie.nfo")
	require.NoError(t, afero.WriteFile(fs, staged, []byte("rendered"), 0o644))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	state := &applyPipelineState{nfoPath: staged}
	err = stage.publish(ctx, &applyOrchImpl{fs: fs}, state, nil)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, staged, state.nfoPath)
	stage.cleanup()
	pr260AssertStageGone(t, fs, root)
	pr260AssertNoFinals(t, fs, dest)
	pr260AssertRetained(t, fs, source, subtitle, multipart, unrelated)
}
