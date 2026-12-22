package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/javinizer/javinizer-go/internal/videocollision"
)

type cleanupRevalidationFS struct {
	afero.Fs
	root          string
	deny          bool
	denyIdentity  bool
	matchMetadata bool
	swapAt        string
	fired         bool
	swapErr       error
	aside         string
}

type unavailableStageNativeInfo struct {
	os.FileInfo
}

func (unavailableStageNativeInfo) Sys() any {
	return struct{}{}
}

func (f *cleanupRevalidationFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	if f.deny && filepath.Clean(path) == filepath.Clean(f.root) {
		return nil, false, errors.New("directory identity unavailable")
	}
	var info os.FileInfo
	var err error
	var lstat bool
	if fs, ok := f.Fs.(afero.Lstater); ok {
		info, lstat, err = fs.LstatIfPossible(path)
	} else {
		info, err = f.Fs.Stat(path)
	}
	if err == nil && f.denyIdentity && filepath.Clean(path) == filepath.Clean(f.root) {
		info = unavailableStageNativeInfo{FileInfo: info}
	}
	return info, lstat, err
}

func (f *cleanupRevalidationFS) plant(path string) error {
	info, err := f.Fs.Stat(path)
	if err != nil {
		return err
	}
	f.fired = true
	f.aside = path + ".retained"
	if err := f.Fs.Rename(path, f.aside); err != nil {
		f.swapErr = err
		return err
	}
	if err := f.Fs.MkdirAll(path, 0o755); err != nil {
		return err
	}
	if err := afero.WriteFile(f.Fs, filepath.Join(path, "foreign.bin"), []byte("foreign"), 0o600); err != nil {
		return err
	}
	stamp := info.ModTime().Add(time.Second)
	if f.matchMetadata {
		stamp = info.ModTime()
	}
	return f.Fs.Chtimes(path, stamp, stamp)
}

func (f *cleanupRevalidationFS) Open(path string) (afero.File, error) {
	file, err := f.Fs.Open(path)
	if err == nil && (!f.fired || f.swapErr != nil) && f.swapAt == "retry" && strings.Contains(path, artifactStageQuarantineMark) {
		if info, statErr := file.Stat(); statErr == nil && info.IsDir() {
			if err := f.plant(path); err != nil {
				_ = file.Close()
				return nil, err
			}
		}
	}
	return file, err
}

func (f *cleanupRevalidationFS) OpenFile(path string, flag int, mode os.FileMode) (afero.File, error) {
	if !f.fired && f.swapAt == "completion stamp" && strings.HasPrefix(path, filepath.Join(f.root, artifactStageManifestName)+".jv-stage.") {
		if err := f.plant(f.root); err != nil {
			return nil, err
		}
	}
	if !f.fired && f.swapAt == "proof write" && strings.HasPrefix(path, artifactStageProofPath(f.root)+".jv-stage.") {
		if err := f.plant(f.root); err != nil {
			return nil, err
		}
	}
	return f.Fs.OpenFile(path, flag, mode)
}

func (f *cleanupRevalidationFS) Rename(old, next string) error {
	if !f.fired && f.swapAt == "quarantine rename" && old == f.root {
		if err := f.plant(f.root); err != nil {
			return err
		}
	}
	if !f.fired && f.swapAt == "proof carry" && old == artifactStageProofPath(f.root) {
		if err := f.plant(strings.TrimSuffix(next, artifactStageProofSuffix)); err != nil {
			return err
		}
	}
	err := f.Fs.Rename(old, next)
	if err == nil && !f.fired && f.swapAt == "proof publication" && next == artifactStageProofPath(f.root) {
		return f.plant(f.root)
	}
	return err
}

func (f *cleanupRevalidationFS) RemoveAll(path string) error {
	if !f.fired && f.swapAt == "retry" {
		if err := f.plant(path); err != nil {
			return err
		}
		return errors.New("sharing violation after root replacement")
	}
	return f.Fs.RemoveAll(path)
}

func TestCleanupRetainsRootWhenIdentityIsUnavailable(t *testing.T) {
	for _, unavailable := range []string{"lookup error", "kernel identity unavailable"} {
		t.Run(unavailable, func(t *testing.T) {
			base := afero.NewMemMapFs()
			require.NoError(t, base.MkdirAll("/library", 0o755))
			root := seedStagingRoot(t, base, "/library", nil)
			fs := &cleanupRevalidationFS{Fs: base, root: root, deny: unavailable == "lookup error", denyIdentity: unavailable == "kernel identity unavailable"}
			stage := &artifactStage{fs: fs, root: root}
			stage.cleanup()
			body, err := afero.ReadFile(base, filepath.Join(root, ".source", "MIRD-281.mp4"))
			require.NoError(t, err)
			assert.Equal(t, "payload", string(body))
			assert.Equal(t, root, stage.root)
			proofExists, err := afero.Exists(base, artifactStageProofPath(root))
			require.NoError(t, err)
			assert.False(t, proofExists)
			_, reclaimable := artifactStageReclaimableIdentity(fs, root)
			assert.False(t, reclaimable)
		})
	}
}

func TestCleanupRetainsNativeForeignRootWithMatchingTimestamp(t *testing.T) {
	for _, seam := range []string{"completion stamp", "proof write", "proof publication", "quarantine rename", "proof carry", "retry"} {
		t.Run(seam, func(t *testing.T) {
			base := afero.NewOsFs()
			parent := t.TempDir()
			root := seedStagingRoot(t, base, parent, nil)
			info, err := base.Stat(root)
			require.NoError(t, err)
			require.True(t, captureArtifactStageDirIdentity(base, root, info).hasDevIno)
			fs := &cleanupRevalidationFS{Fs: base, root: root, swapAt: seam, matchMetadata: true}
			stage := &artifactStage{fs: fs, root: root}
			stage.cleanup()
			require.True(t, fs.fired)
			if runtime.GOOS == "windows" && seam == "retry" && fs.swapErr != nil {
				require.ErrorIs(t, fs.swapErr, syscall.Errno(32))
				owned, readErr := afero.ReadFile(base, filepath.Join(stage.root, ".source", "MIRD-281.mp4"))
				require.NoError(t, readErr)
				assert.Equal(t, "payload", string(owned))
				return
			}
			foreign, err := afero.ReadFile(base, filepath.Join(stage.root, "foreign.bin"))
			require.NoError(t, err)
			assert.Equal(t, "foreign", string(foreign))
			original, err := afero.ReadFile(base, filepath.Join(fs.aside, ".source", "MIRD-281.mp4"))
			require.NoError(t, err)
			assert.Equal(t, "payload", string(original))
			ownedInfo, err := base.Stat(fs.aside)
			require.NoError(t, err)
			foreignInfo, err := base.Stat(stage.root)
			require.NoError(t, err)
			if seam != "completion stamp" {
				assert.Equal(t, ownedInfo.ModTime(), foreignInfo.ModTime())
			}
			sweepArtifactStaging(base, parent)
			foreign, err = afero.ReadFile(base, filepath.Join(stage.root, "foreign.bin"))
			require.NoError(t, err)
			assert.Equal(t, "foreign", string(foreign))
		})
	}
}

type deferredSiblingLateFailureFS struct {
	afero.Fs
	kind      string
	suffix    string
	target    string
	inspects  int
	published bool
	fired     bool
}

func (f *deferredSiblingLateFailureFS) Rename(old, next string) error {
	if f.kind == "compensation refusal" && f.fired && filepath.Clean(old) == filepath.Clean(f.target) {
		return errors.New("compensation move refused")
	}
	if strings.HasSuffix(next, f.suffix) && strings.Contains(next, string(filepath.Separator)+"library"+string(filepath.Separator)) {
		f.target = next
		if f.kind == "source cleanup" && !f.published && strings.Contains(old, ".vac.") && !strings.Contains(old, ".nrstg.") {
			return fmt.Errorf("cross-device multipart move: %w", syscall.EXDEV)
		}
		if err := f.Fs.Rename(old, next); err != nil {
			return err
		}
		f.published = true
		return nil
	}
	return f.Fs.Rename(old, next)
}

func (f *deferredSiblingLateFailureFS) OpenFile(path string, flag int, mode os.FileMode) (afero.File, error) {
	if f.kind == "busy refusal" && strings.HasSuffix(path, f.suffix+fsutil.ReplacementBusySuffix) {
		f.fired = true
		return nil, errors.New("busy marker cannot be acquired")
	}
	if f.kind == "source cleanup" && f.published && !f.fired && strings.Count(path, ".vac.") >= 2 && strings.Contains(path, f.suffix+".vac.") {
		f.fired = true
		return nil, errors.New("claimed-source cleanup denied")
	}
	return f.Fs.OpenFile(path, flag, mode)
}

func (f *deferredSiblingLateFailureFS) Stat(path string) (os.FileInfo, error) {
	if f.published && filepath.Clean(path) == filepath.Clean(f.target) {
		f.inspects++
		failArm := (f.kind == "rollback arm" || f.kind == "compensation refusal") && f.inspects == 1
		failConfirm := f.kind == "confirmation" && f.inspects == 2
		if !f.fired && (failArm || failConfirm) {
			f.fired = true
			return nil, errors.New("bound observation temporarily unavailable")
		}
	}
	return f.Fs.Stat(path)
}

func TestDeferredMultipartLateFailureRestoresConsumedSources(t *testing.T) {
	for _, kind := range []string{"source cleanup", "rollback arm", "confirmation"} {
		t.Run(kind, func(t *testing.T) {
			var fs *deferredSiblingLateFailureFS
			env := buildDeferredArmEnv(t, "multipart-late-failure", func(base afero.Fs) afero.Fs {
				fs = &deferredSiblingLateFailureFS{Fs: base, kind: kind, suffix: "-cd2.mp4"}
				return fs
			}, nil)
			multipart := strings.TrimSuffix(env.source, filepath.Ext(env.source)) + "-cd2.mp4"
			cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false)
			_, err := env.orch.Execute(t.Context(), cmd)
			require.Error(t, err)
			require.True(t, fs.published)
			require.True(t, fs.fired)
			body, readErr := afero.ReadFile(fs.Fs, multipart)
			require.NoError(t, readErr)
			assert.Equal(t, "part two", string(body))
			body, readErr = afero.ReadFile(fs.Fs, env.source)
			require.NoError(t, readErr)
			assert.Equal(t, "video", string(body))
			_, statErr := fs.Fs.Stat(fs.target)
			assert.True(t, os.IsNotExist(statErr), "failed apply must compensate its multipart install")
		})
	}
}

func TestDeferredMultipartRetainsInstallWhenCompensationAlsoRefuses(t *testing.T) {
	var fs *deferredSiblingLateFailureFS
	env := buildDeferredArmEnv(t, "multipart-compensation-refusal", func(base afero.Fs) afero.Fs {
		fs = &deferredSiblingLateFailureFS{Fs: base, kind: "compensation refusal", suffix: "-cd2.mp4"}
		return fs
	}, nil)
	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false)
	_, err := env.orch.Execute(t.Context(), cmd)
	require.ErrorContains(t, err, "restore deferred sibling after rollback arm refusal")
	require.True(t, fs.fired)
	body, readErr := afero.ReadFile(fs.Fs, fs.target)
	require.NoError(t, readErr)
	assert.Equal(t, "part two", string(body), "failed compensation must leave the installed payload recoverable")
	body, readErr = afero.ReadFile(fs.Fs, env.source)
	require.NoError(t, readErr)
	assert.Equal(t, "video", string(body))
}

func TestDeferredMultipartAdmissionAndOccupiedDestination(t *testing.T) {
	for _, tc := range []struct {
		name     string
		policy   videocollision.Policy
		decision bool
	}{
		{name: "occupied"},
		{name: "occupied typed policy", policy: videocollision.Fail},
		{name: "occupied typed decision", decision: true},
		{name: "busy refusal"},
		{name: "source drift"},
		{name: "unknown admission"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind := tc.name
			occupied := strings.HasPrefix(kind, "occupied")
			var fs *deferredSiblingLateFailureFS
			env := buildDeferredArmEnv(t, "multipart-admission", func(base afero.Fs) afero.Fs {
				fs = &deferredSiblingLateFailureFS{Fs: base, kind: kind, suffix: "-cd2.mp4"}
				return fs
			}, nil)
			multipart := strings.TrimSuffix(env.source, filepath.Ext(env.source)) + "-cd2.mp4"
			sourceBefore, err := fs.Fs.Stat(multipart)
			require.NoError(t, err)
			cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false)
			cmd.Organize.VideoCollisionPolicy = tc.policy
			plan, err := env.orch.organizer.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest, MoveFiles: true})
			require.NoError(t, err)
			target := filepath.Join(plan.TargetDir, stagedArtifactSiblingName(filepath.Base(env.source), filepath.Base(plan.TargetPath), filepath.Base(multipart)))
			if tc.decision {
				cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: {Source: env.source, Destination: plan.TargetPath, Policy: videocollision.Fail}}
			}
			var targetBefore os.FileInfo
			if kind == "unknown admission" {
				stage, stagedCmd, prepareErr := env.orch.prepareArtifact(t.Context(), cmd)
				require.NoError(t, prepareErr)
				defer stage.cleanup()
				for i := range stage.siblings {
					if stage.siblings[i].deferred {
						stage.siblings[i].identity.known = false
					}
				}
				state := &applyPipelineState{movie: &env.movie, artifact: stage}
				require.NoError(t, env.orch.stepOrganize(t.Context(), stagedCmd, state, &stepCompletion{}))
				err = stage.publish(t.Context(), env.orch, state, nil)
				require.ErrorContains(t, err, "admission identity unavailable")
			} else {
				if occupied || kind == "source drift" {
					env.orch.organizer = armAfterExecOrganizer{deferredOrganizerBase{env.orch.organizer}, func() {
						if occupied {
							require.NoError(t, afero.WriteFile(fs.Fs, target, []byte("foreign"), 0o600))
							var statErr error
							targetBefore, statErr = fs.Fs.Stat(target)
							require.NoError(t, statErr)
						} else {
							require.NoError(t, afero.WriteFile(fs.Fs, multipart, []byte("changed source"), 0o600))
						}
					}}
				}
				_, err = env.orch.Execute(t.Context(), cmd)
				if occupied {
					if tc.policy != "" || tc.decision {
						var conflict *videocollision.ConflictError
						require.ErrorAs(t, err, &conflict)
						assert.Equal(t, "VIDEO_COLLISION_REFRESHED", conflict.Code)
						assert.Equal(t, multipart, conflict.Collision.Source)
						assert.Equal(t, target, conflict.Collision.Destination)
						assert.Equal(t, "multipart", conflict.Collision.Kind)
					} else {
						require.NoError(t, err)
					}
					body, readErr := afero.ReadFile(fs.Fs, target)
					require.NoError(t, readErr)
					assert.Equal(t, "foreign", string(body))
					targetAfter, statErr := fs.Fs.Stat(target)
					require.NoError(t, statErr)
					assert.True(t, os.SameFile(targetBefore, targetAfter))
				} else {
					require.Error(t, err)
				}
			}
			body, readErr := afero.ReadFile(fs.Fs, multipart)
			require.NoError(t, readErr)
			if kind == "source drift" {
				assert.Equal(t, "changed source", string(body))
			} else {
				assert.Equal(t, "part two", string(body))
				sourceAfter, statErr := fs.Fs.Stat(multipart)
				require.NoError(t, statErr)
				assert.True(t, os.SameFile(sourceBefore, sourceAfter))
			}
		})
	}
}

func TestRemoveArtifactTreeWithRetryMissingAndRemovedNames(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/stage", 0o755))
	info, err := base.Stat("/stage")
	require.NoError(t, err)
	identity := captureArtifactStageDirIdentity(base, "/stage", info)
	fs := &hookFS{
		Fs:          base,
		onRemoveAll: func(string) error { return os.ErrNotExist },
	}
	require.NoError(t, removeArtifactTreeWithRetry(fs, "/stage", identity))
	require.NoError(t, base.RemoveAll("/stage"))
	require.NoError(t, removeArtifactTreeWithRetry(base, "/stage", identity))
}

const copiedSuccessorPayload = "foreign successor — external writer's subtitle bytes, never adopted"

// The external replacement lands in the exact lock-release→observation
// window: afterExecute runs after handleSubtitles copied and released its
// destination lock, before the workflow's observation loop. One copied
// endpoint is swapped for a foreign object (same name, different inode and
// bytes); the other is left as this batch's genuine install to witness
// rollback unwinding ours while retaining the successor. The video
// destination is removed too, giving the pre-fix lane a later failing leg so
// its poisoned rollback actually runs (the finding's exploit shape).
func TestDeferredCopiedSidecarPostUnlockSuccessorRetainedNotAdopted(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "copied-sidecar-successor")
	engSubtitle := filepath.Join(root, "incoming", "PR260-COPIED-SIDECAR-SUCCESSOR.eng.srt")
	require.NoError(t, afero.WriteFile(base, engSubtitle, []byte("subtitle-eng"), 0o644))
	dest := filepath.Join(root, "library")
	real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	videoDst := ""
	var swappedTarget, keptTarget string
	fault := &pr260PublicationFaultOrganizer{Organizer: real,
		preExecute: func(plan *organizer.OrganizePlan) {
			if filepath.Clean(plan.SourcePath) == filepath.Clean(source) {
				videoDst = plan.TargetPath
			}
		},
		afterExecute: func(plan *organizer.OrganizePlan, result *organizer.OrganizeResult) {
			var copied []string
			for _, sr := range result.Subtitles {
				if sr.Copied && sr.NewPath != "" {
					copied = append(copied, sr.NewPath)
				}
			}
			require.Len(t, copied, 2, "both subtitle seats copied — one to swap, one to keep as rollback witness")
			sort.Strings(copied)
			keptTarget, swappedTarget = copied[0], copied[1]
			require.NoError(t, base.Remove(swappedTarget))
			require.NoError(t, afero.WriteFile(base, swappedTarget, []byte(copiedSuccessorPayload), 0o644))
			// The late failing leg is injected through the delete-reconcile fault
			// below instead of by removing the video destination: under the
			// fail-closed observation (codex P1, PRRT_kwDORn9KaM6qJY2i) a removed
			// destination is refused at the observation itself, which would abort
			// before the sidecar decisions this case pins.
		},
	}
	orch := &applyOrchImpl{fs: base, organizer: fault, revertLog: &completeCallFaultLog{deleteReconcileErr: errors.New("injected delete reconcile failure")}}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "copied-sidecar-successor"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Organize.LinkMode = organizer.LinkModeNone
	cmd.Download = false

	stage, _, publishErr := verifiedStagePublish(t, orch, real, base, root, source, dest, match, cmd)
	defer stage.cleanup()

	require.NotEmpty(t, swappedTarget, "the copied sidecar install ran and the external swap landed in the observation window")
	require.Error(t, publishErr, "the late leg (the removed video destination) still fails the apply")
	require.ErrorContains(t, publishErr, "reconcile copy-installed delete intents", "the injected late leg fails the apply after the sidecar observations and confirmations")
	require.NotEmpty(t, videoDst, "the primary copy install ran")
	_, videoErr := base.Stat(videoDst)
	assert.True(t, os.IsNotExist(videoErr), "rollback unwound this batch's own identity-matched primary copy as well")
	require.NotErrorIs(t, publishErr, fsutil.ErrPublishSuccessorUnproven, "adoption-skip is nonfatal for the sidecar: the successor never becomes a batch leg")
	got, readErr := afero.ReadFile(base, swappedTarget)
	require.NoError(t, readErr, "rollback must never UnlinkVerified the successor: the leg was never installed against its identity")
	assert.Equal(t, copiedSuccessorPayload, string(got), "the successor is retained byte-intact")
	_, keptErr := base.Stat(keptTarget)
	assert.True(t, os.IsNotExist(keptErr), "rollback unwound this batch's own verified install (identity-matched), proving the compensation ran")
	got, readErr = afero.ReadFile(base, source)
	require.NoError(t, readErr)
	assert.Equal(t, "video", string(got), "the copy lane never consumes the admitted source")
	got, readErr = afero.ReadFile(base, subtitle)
	require.NoError(t, readErr)
	assert.Equal(t, "subtitle", string(got))
	got, readErr = afero.ReadFile(base, engSubtitle)
	require.NoError(t, readErr)
	assert.Equal(t, "subtitle-eng", string(got))
	assertNoVacResidue(t, base, filepath.Dir(swappedTarget))
	for _, kept := range []string{multipart, unrelated} {
		exists, serr := afero.Exists(base, kept)
		require.NoError(t, serr)
		assert.True(t, exists, kept)
	}
}

// Control: the same bound lane without an intruder — the copy-time identity
// matches at observation, the adopt+confirm discipline commits, and both
// sidecars install exactly as before.
func TestDeferredCopiedSidecarBoundObserveInstalls(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "copied-sidecar-bound-install")
	dest := filepath.Join(root, "library")
	real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	videoDst := ""
	var subDst string
	var identities int
	fault := &pr260PublicationFaultOrganizer{Organizer: real,
		preExecute: func(plan *organizer.OrganizePlan) {
			if filepath.Clean(plan.SourcePath) == filepath.Clean(source) {
				videoDst = plan.TargetPath
			}
		},
		afterExecute: func(_ *organizer.OrganizePlan, result *organizer.OrganizeResult) {
			for _, sr := range result.Subtitles {
				if sr.Copied && sr.NewPath != "" {
					subDst = sr.NewPath
				}
				if sr.InstalledIdentity != nil {
					identities++
				}
			}
		},
	}
	orch := &applyOrchImpl{fs: base, organizer: fault}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "copied-sidecar-bound-install"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Organize.LinkMode = organizer.LinkModeNone
	cmd.Download = false

	stage, state, publishErr := verifiedStagePublish(t, orch, real, base, root, source, dest, match, cmd)
	defer stage.cleanup()

	require.NoError(t, publishErr)
	require.NotEmpty(t, subDst)
	assert.Equal(t, 1, identities, "the admission-bound copy produced exactly one publish-proven install identity")
	got, readErr := afero.ReadFile(base, subDst)
	require.NoError(t, readErr)
	assert.Equal(t, "subtitle", string(got), "the bound observation adopted the actual installed object")
	require.NotEmpty(t, videoDst)
	got, readErr = afero.ReadFile(base, videoDst)
	require.NoError(t, readErr)
	assert.Equal(t, "video", string(got), "the primary copy install committed")
	require.NotNil(t, state)
	got, readErr = afero.ReadFile(base, source)
	require.NoError(t, readErr)
	assert.Equal(t, "video", string(got), "copy mode retains the source")
	stage.cleanup()
	for _, kept := range []string{subtitle, multipart, unrelated} {
		exists, serr := afero.Exists(base, kept)
		require.NoError(t, serr)
		assert.True(t, exists, kept)
	}
}

type pr260FiniteCopyFile struct {
	afero.File
	writeErr, closeErr bool
}

func (f *pr260FiniteCopyFile) Write(p []byte) (int, error) {
	if f.writeErr {
		return 0, errors.New("staged write denied")
	}
	return f.File.Write(p)
}
func (f *pr260FiniteCopyFile) Close() error {
	err := f.File.Close()
	if f.closeErr {
		return errors.New("staged close denied")
	}
	return err
}

type pr260FiniteCopyFS struct {
	afero.Fs
	op, sourceDir, source, sidecar string
}

func (f *pr260FiniteCopyFS) MkdirAll(name string, mode os.FileMode) error {
	if f.op == "staged mkdir" && strings.Contains(name, ".javinizer-apply-") && strings.HasSuffix(name, ".source") {
		return errors.New("staged directory denied")
	}
	return f.Fs.MkdirAll(name, mode)
}
func (f *pr260FiniteCopyFS) Open(name string) (afero.File, error) {
	if f.op == "source directory" && name == f.sourceDir {
		return nil, errors.New("source directory denied")
	}
	return f.Fs.Open(name)
}
func (f *pr260FiniteCopyFS) Stat(name string) (os.FileInfo, error) {
	if f.op == "sibling stat" && name == f.sidecar {
		return nil, errors.New("sidecar stat denied")
	}
	return f.Fs.Stat(name)
}

// The sibling admission lookup is no-follow: the "sibling stat" fault must
// wedge LstatIfPossible as well, or the embedded Lstater answers around it.
func (f *pr260FiniteCopyFS) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if f.op == "sibling stat" && name == f.sidecar {
		return nil, false, errors.New("sidecar stat denied")
	}
	if lst, ok := f.Fs.(afero.Lstater); ok {
		return lst.LstatIfPossible(name)
	}
	info, err := f.Fs.Stat(name)
	return info, false, err
}

// The staged create/write/close faults target the SIBLING sidecar copy:
// organize mode defers the video (no staged video copy), so sibling sidecars
// are the staged legs that must stay finite and retain inputs on failure.
func (f *pr260FiniteCopyFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if strings.Contains(name, ".javinizer-apply-") && strings.HasSuffix(name, filepath.Base(f.source)) {
		if f.op == "staged create" {
			return nil, errors.New("staged create denied")
		}
		file, err := f.Fs.OpenFile(name, flag, perm)
		if err != nil {
			return nil, err
		}
		if f.op == "staged write" || f.op == "staged close" {
			return &pr260FiniteCopyFile{File: file, writeErr: f.op == "staged write", closeErr: f.op == "staged close"}, nil
		}
		return file, nil
	}
	return f.Fs.OpenFile(name, flag, perm)
}
func TestPR260FiniteArtifactCopyAndSiblingFailures(t *testing.T) {
	for _, tc := range []struct{ op, want string }{
		{"staged mkdir", "create staged source directory"},
		{"staged create", "create staged source"},
		{"staged write", "stage artifact source"},
		{"staged close", "close staged source"},
		{"source directory", "artifact staging source directory"},
		{"sibling stat", "artifact staging sibling"},
	} {
		t.Run(tc.op, func(t *testing.T) {
			base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "copy-"+tc.op)
			fs := &pr260FiniteCopyFS{Fs: base, op: tc.op, source: subtitle, sourceDir: filepath.Dir(source), sidecar: subtitle}
			dest := filepath.Join(root, "published")
			cmd := ApplyCmd{Movie: &models.Movie{ContentID: "pr260-copy"}, PublicationFence: pr260FailureArtifactFencer{}, Match: match, DestPath: dest, Organize: OrganizeOptions{MoveFiles: true}}
			stage, _, err := (&applyOrchImpl{fs: fs, organizer: subtitleStagingOrganizer(fs)}).prepareArtifact(context.Background(), cmd)
			require.ErrorContains(t, err, tc.want)
			require.Nil(t, stage)
			pr260AssertNoFinals(t, base, dest)
			pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
			pr260AssertStageGone(t, base, root)
		})
	}
}

// Subtitle-lane organizer used by the deferred copy-intent tests.
func copyIntentOrganizer(base afero.Fs) *organizer.Organizer {
	return organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
}

func copyIntentCommand(movie *models.Movie, match models.FileMatchInfo, dest string) ApplyCmd {
	cmd := pr260ArtifactFailureCommand(movie, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Download = false
	return cmd
}

func copyIntentPlans(t *testing.T, real *organizer.Organizer, stage *artifactStage, match models.FileMatchInfo, source, dest string) (staged, final *organizer.OrganizePlan) {
	t.Helper()
	staged, err := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, OperationMode: stage.original.OperationMode})
	require.NoError(t, err)
	final, err = real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: dest, OperationMode: stage.original.OperationMode})
	require.NoError(t, err)
	return staged, final
}

// The deferred primary copy/link leg must journal a delete intent for
// plan.TargetPath BEFORE ExecuteOrganizePlan runs — an exit between the copy
// landing and the final completion otherwise leaves a copy no journal can
// attribute. The pin authenticates the bytes about to land WITHOUT streaming
// the multi-gigabyte source in advance (codex P2, PRRT_kwDORn9KaM6nBUrF):
// the size + bounded head+tail interim shape (fsutil.PartialCopyDigest), and
// it comes after the sidecar pins.
func TestDeferredCopyPrimaryPinPrecedesExecute(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "copy-primary-pin-order")
	dest := filepath.Join(root, "library")
	real := copyIntentOrganizer(base)
	ledger := &completeCallFaultLog{}
	orch := &applyOrchImpl{fs: base, organizer: &pr260PublicationFaultOrganizer{Organizer: real, failExecute: true}, revertLog: ledger}
	cmd := copyIntentCommand(&models.Movie{ContentID: "copy-primary-pin-order"}, match, dest)
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, finalPlan := copyIntentPlans(t, real, stage, match, source, dest)
	subMoves := real.PlanSubtitleMoves(finalPlan)
	require.Len(t, subMoves, 1)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}

	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "final execution denied")

	wantSub, err := artifactDigest(base, subtitle)
	require.NoError(t, err)
	wantInfo, wantVideoPartial, err := fsutil.PartialCopyDigest(base, source)
	require.NoError(t, err)
	require.Equal(t, []models.DeleteEntry{
		{Path: subMoves[0].NewPath, SHA256: wantSub},
		{Path: finalPlan.TargetPath, CopySize: wantInfo.Size(), CopyPartialSHA256: wantVideoPartial},
	}, ledger.deletePaths, "sidecar pin, then the interim partial primary pin — both journaled BEFORE execute can land bytes, and no full pre-read")
	assert.Zero(t, atomic.LoadInt32(&ledger.seals), "no seal before execute ever returned a stream digest")
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
	pr260AssertNoFinals(t, base, dest)
}

// The primary pin digests the real source (the bytes execute will copy): an
// unreadable source must abort the pin leg before any publish.
func TestDeferredCopyPrimaryPinDigestFaultAborts(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "copy-primary-pin-digest")
	dest := filepath.Join(root, "library")
	real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: real, revertLog: &completeCallFaultLog{}}
	cmd := copyIntentCommand(&models.Movie{ContentID: "copy-primary-pin-digest"}, match, dest)
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, _ := copyIntentPlans(t, real, stage, match, source, dest)
	stage.fs = newDenyOpenAfterPrepareFS(base, source)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}

	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "pin deferred primary copy digest")
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
	pr260AssertNoFinals(t, base, dest)
}

// A journal refusal on the primary pin aborts the publish before execute ever
// runs (MoveSubtitles disabled: the primary pin is the first delete intent).
func TestDeferredCopyPrimaryPinJournalFaultAborts(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "copy-primary-pin-journal")
	dest := filepath.Join(root, "library")
	real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	ledger := &completeCallFaultLog{deleteErr: errors.New("ledger down"), deleteFailAt: 1}
	orch := &applyOrchImpl{fs: base, organizer: real, revertLog: ledger}
	cmd := copyIntentCommand(&models.Movie{ContentID: "copy-primary-pin-journal"}, match, dest)
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, _ := copyIntentPlans(t, real, stage, match, source, dest)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}

	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "record deferred primary copy intent")
	require.Equal(t, int32(1), atomic.LoadInt32(&ledger.deletes), "the primary pin is the first delete intent in this shape")
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
	pr260AssertNoFinals(t, base, dest)
}

// Once the confirmed publish graduates the primary into a user-owned install,
// the durable pins settle in one journal transaction: the primary's pin is
// retracted (this row's revert retains installed copy/link primaries) and only
// confirmed-copied sidecars keep theirs.
func TestDeferredCopyReconcilesDeleteIntentsAtGraduation(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "copy-delete-reconcile")
	dest := filepath.Join(root, "library")
	real := copyIntentOrganizer(base)
	ledger := &completeCallFaultLog{}
	orch := &applyOrchImpl{fs: base, organizer: real, revertLog: ledger}
	cmd := copyIntentCommand(&models.Movie{ContentID: "copy-delete-reconcile"}, match, dest)
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, finalPlan := copyIntentPlans(t, real, stage, match, source, dest)
	subMoves := real.PlanSubtitleMoves(finalPlan)
	require.Len(t, subMoves, 1)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}

	require.NoError(t, stage.publish(context.Background(), orch, state, nil))
	assert.Equal(t, int32(1), atomic.LoadInt32(&ledger.deleteReconciles), "one settle transaction after the primary confirm")
	assert.Equal(t, []string{subMoves[0].NewPath}, ledger.deleteKeepCaptured, "only the confirmed-copied sidecar keeps its pin")
	require.FileExists(t, finalPlan.TargetPath)
	require.FileExists(t, subMoves[0].NewPath)
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

// A failed reconcile rolls the whole publication back: installed copies are
// unlinked, sources retained, and the pins stay durable for recovery.
func TestDeferredCopyReconcileDeleteIntentsFaultRollsBack(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "copy-delete-reconcile-fault")
	dest := filepath.Join(root, "library")
	real := copyIntentOrganizer(base)
	orch := &applyOrchImpl{fs: base, organizer: real, revertLog: &completeCallFaultLog{deleteReconcileErr: errors.New("reconcile down")}}
	cmd := copyIntentCommand(&models.Movie{ContentID: "copy-delete-reconcile-fault"}, match, dest)
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, _ := copyIntentPlans(t, real, stage, match, source, dest)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}

	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "reconcile copy-installed delete intents")
	pr260AssertNoFinals(t, base, dest)
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

type copyIntentE2EEnv struct {
	db        *database.DB
	fs        afero.Fs
	repo      *database.BatchFileOperationRepository
	orch      *applyOrchImpl
	org       *organizer.Organizer
	movie     models.Movie
	source    string
	subtitle  string
	multipart string
	unrelated string
	match     models.FileMatchInfo
	dest      string
	jobID     string
}

// Full-pipeline copy-mode apply with a subtitle-enabled organizer and a
// DB-backed revert log: the durable ledger outcome is the assertion target.
func setupCopyIntentE2E(t *testing.T, slug string) *copyIntentE2EEnv {
	t.Helper()
	db, _ := pr260ArtifactDB(t)
	movie := pr260FencedMovie(t, db, slug, "")
	fs, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, slug)
	engine := template.NewEngine()
	org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ACTRESS>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, engine, nil)
	repo := database.NewBatchFileOperationRepository(db)
	log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), slug, fs, nil, nil)
	nameCfg := nfo.NFONameConfig{FilenameTemplate: "<ACTRESS>.nfo", FirstNameOrder: true}
	orch := newApplyOrchestrator(fs, org, nil, nil, ApplyConfig{NFONameCfg: nameCfg}, engine, log, nil, nil)
	return &copyIntentE2EEnv{
		db: db, fs: fs, repo: repo, orch: orch, org: org, movie: movie,
		source: source, subtitle: subtitle, multipart: multipart, unrelated: unrelated,
		match: match, dest: filepath.Join(root, "library"), jobID: slug,
	}
}

// Byte-identical pre-existing artifacts are foreign to this apply: the
// install skips them, so they must never enter the delete-ledger feed
// (state.nfoPath / state.downloadPaths). Only destinations this apply truly
// installed stay ledgered — in every overwrite posture, without registering a
// replacement either.
func TestPublishExcludesByteIdenticalArtifactsFromDeleteLedger(t *testing.T) {
	for _, tc := range []struct {
		name      string
		overwrite bool
	}{
		{name: "default"},
		{name: "overwrite-media", overwrite: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := pr260ArtifactDB(t)
			slug := "identical-ledger-" + tc.name
			movie := pr260FencedMovie(t, db, slug, "")
			base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, slug)
			dest := filepath.Join(root, "library")
			real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "<ACTRESS>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
			repo := database.NewBatchFileOperationRepository(db)
			log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), slug, base, nil, nil)
			orch := &applyOrchImpl{fs: base, organizer: real, revertLog: log}
			cmd := copyIntentCommand(&movie, match, dest)
			cmd.OverwriteExistingMedia = tc.overwrite
			stage, _, err := orch.prepareArtifact(context.Background(), cmd)
			require.NoError(t, err)
			defer stage.cleanup()
			opID, err := log.Begin(context.Background(), ApplyCmd{Movie: &movie, Match: match, DestPath: dest})
			require.NoError(t, err)

			stagedPlan, finalPlan := copyIntentPlans(t, real, stage, match, source, dest)
			stagedNfo := filepath.Join(stagedPlan.TargetDir, "movie.nfo")
			stagedIdenticalPoster := filepath.Join(stagedPlan.TargetDir, "poster.jpg")
			stagedNewPoster := filepath.Join(stagedPlan.TargetDir, "new.jpg")
			require.NoError(t, base.MkdirAll(stagedPlan.TargetDir, 0o755))
			require.NoError(t, afero.WriteFile(base, stagedNfo, []byte("metadata"), 0o644))
			require.NoError(t, afero.WriteFile(base, stagedIdenticalPoster, []byte("poster-bytes"), 0o644))
			require.NoError(t, afero.WriteFile(base, stagedNewPoster, []byte("new-poster"), 0o644))

			finalDir := filepath.Dir(finalPlan.TargetPath)
			finalNfo := filepath.Join(finalDir, "movie.nfo")
			finalIdenticalPoster := filepath.Join(finalDir, "poster.jpg")
			finalNewPoster := filepath.Join(finalDir, "new.jpg")
			require.NoError(t, base.MkdirAll(finalDir, 0o755))
			require.NoError(t, afero.WriteFile(base, finalNfo, []byte("metadata"), 0o644))
			require.NoError(t, afero.WriteFile(base, finalIdenticalPoster, []byte("poster-bytes"), 0o644))

			state := &applyPipelineState{
				operationID:    opID,
				organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir},
				nfoPath:        stagedNfo,
				downloadPaths:  []string{stagedIdenticalPoster, stagedNewPoster},
			}
			require.NoError(t, stage.publish(context.Background(), orch, state, nil))

			assert.Empty(t, state.nfoPath, "byte-identical pre-existing NFO leaves the delete-ledger feed")
			assert.Equal(t, []string{finalNewPoster}, state.downloadPaths, "only the actually-installed download stays ledgered")
			for path, want := range map[string]string{finalNfo: "metadata", finalIdenticalPoster: "poster-bytes", finalNewPoster: "new-poster"} {
				bytes, readErr := afero.ReadFile(base, path)
				require.NoError(t, readErr, path)
				assert.Equal(t, want, string(bytes), path)
			}

			require.NoError(t, log.Complete(context.Background(), opID, &ApplyResult{OrganizeResult: state.organizeResult, NFOPath: state.nfoPath, DownloadPaths: state.downloadPaths, OperationID: opID}))
			ledger := p3Ledger(t, repo, opID)
			assert.NotContains(t, ledger.Delete, finalNfo, "revert must never condemn the pre-existing identical NFO")
			assert.NotContains(t, ledger.Delete, finalIdenticalPoster, "revert must never condemn the pre-existing identical poster")
			assert.Contains(t, ledger.Delete, finalNewPoster)
			for _, pd := range ledger.PlannedDeletes {
				assert.NotEqual(t, finalNfo, pd.Path, "identical NFO was never pin-journaled either")
				assert.NotEqual(t, finalIdenticalPoster, pd.Path, "identical poster was never pin-journaled either")
				assert.NotEqual(t, finalPlan.TargetPath, pd.Path, "the graduated primary pin was consumed")
			}
			for _, rp := range ledger.Replacements {
				assert.NotEqual(t, finalNfo, rp.Destination, "identical bytes never register a replacement")
				assert.NotEqual(t, finalIdenticalPoster, rp.Destination, "identical bytes never register a replacement")
			}
			pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
		})
	}
}

// doctorPublishCompletedSubtitle rewrites every executed subtitle row into the
// finding's exact shape (codex P2, PRRT_kwDORn9KaM6m5-ms): the real copy
// publish DID install the bytes at the destination, but the outcome reports
// Copied=false and carries an ErrPublishCompleted error because the
// post-publish leg refused after the install.
func doctorPublishCompletedSubtitle(result *organizer.OrganizeResult) {
	for i := range result.Subtitles {
		result.Subtitles[i].Copied = false
		result.Subtitles[i].Error = fmt.Errorf("subtitle published but source cleanup refused — both copies retained (%w)", fsutil.ErrPublishCompleted)
	}
}

// A publish-completed subtitle error proves the sidecar WAS installed: its
// target must join the confirmed-copy set, so the armed batch leg confirms
// (never releases), the durable hash pin survives the delete-intent
// reconciliation, and the apply still reports the subtitle error nonfatally.
func TestDeferredCopyPublishCompletedSidecarKeepsPin(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "copy-publish-completed-keep")
	dest := filepath.Join(root, "library")
	real := copyIntentOrganizer(base)
	fault := &pr260PublicationFaultOrganizer{Organizer: real, afterExecute: func(_ *organizer.OrganizePlan, result *organizer.OrganizeResult) {
		doctorPublishCompletedSubtitle(result)
	}}
	ledger := &completeCallFaultLog{}
	orch := &applyOrchImpl{fs: base, organizer: fault, revertLog: ledger}
	cmd := copyIntentCommand(&models.Movie{ContentID: "copy-publish-completed-keep"}, match, dest)
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, finalPlan := copyIntentPlans(t, real, stage, match, source, dest)
	subMoves := real.PlanSubtitleMoves(finalPlan)
	require.Len(t, subMoves, 1)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}

	require.NoError(t, stage.publish(context.Background(), orch, state, nil), "a publish-completed subtitle error stays nonfatal")

	assert.Equal(t, int32(1), atomic.LoadInt32(&ledger.deleteReconciles), "one settle transaction after the primary confirm")
	assert.Equal(t, []string{subMoves[0].NewPath}, ledger.deleteKeepCaptured,
		"the publish-completed sidecar keeps its durable pin — installed bytes stay revert-cleanable")
	require.Len(t, state.organizeResult.Subtitles, 1)
	require.Error(t, state.organizeResult.Subtitles[0].Error, "the apply result still reports the subtitle error")
	assert.True(t, fsutil.PublishCompleted(state.organizeResult.Subtitles[0].Error))
	assert.False(t, state.organizeResult.Subtitles[0].Copied, "the row keeps the organizer's ambiguity shape")
	require.FileExists(t, subMoves[0].NewPath, "the sidecar bytes ARE installed")
	require.FileExists(t, finalPlan.TargetPath)
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

// The disjoint classification side: a Copied=false subtitle whose error is a
// PLAIN failure (nothing provably installed) keeps the unconfirmed treatment —
// only the publish-completed class joins the confirmed-copy set.
func TestDeferredCopyPlainSubtitleErrorStaysUnconfirmed(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "copy-subtitle-plain-error")
	dest := filepath.Join(root, "library")
	real := copyIntentOrganizer(base)
	fault := &pr260PublicationFaultOrganizer{Organizer: real, afterExecute: func(_ *organizer.OrganizePlan, result *organizer.OrganizeResult) {
		for i := range result.Subtitles {
			result.Subtitles[i].Copied = false
			result.Subtitles[i].Error = errors.New("subtitle publish refused pre-install")
		}
	}}
	ledger := &completeCallFaultLog{}
	orch := &applyOrchImpl{fs: base, organizer: fault, revertLog: ledger}
	cmd := copyIntentCommand(&models.Movie{ContentID: "copy-subtitle-plain-error"}, match, dest)
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, _ := copyIntentPlans(t, real, stage, match, source, dest)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}

	require.NoError(t, stage.publish(context.Background(), orch, state, nil), "subtitle errors stay nonfatal")
	assert.Equal(t, int32(1), atomic.LoadInt32(&ledger.deleteReconciles))
	assert.Empty(t, ledger.deleteKeepCaptured, "only the publish-completed class joins the confirmed-copy set")
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

// nativeCrossDeviceDestination finds an actual second filesystem, rather than
// simulating EXDEV in an afero wrapper. CI can supply a mounted writable root
// through JAVINIZER_TEST_CROSS_DEVICE_DIR; otherwise try the checkout and temp
// filesystem. Skip only when none of the available roots supports this test.
func nativeCrossDeviceDestination(t *testing.T, sourceRoot string) string {
	t.Helper()
	cwd, err := os.Getwd()
	require.NoError(t, err)
	probe := filepath.Join(sourceRoot, "cross-device-probe")
	require.NoError(t, os.WriteFile(probe, []byte("probe"), 0o600))
	for _, parent := range []string{os.Getenv("JAVINIZER_TEST_CROSS_DEVICE_DIR"), cwd, os.TempDir()} {
		if parent == "" {
			continue
		}
		dest, mkdirErr := os.MkdirTemp(parent, ".javinizer-crossdev-test-")
		if mkdirErr != nil {
			t.Logf("cannot use cross-device test root %s: %v", parent, mkdirErr)
			continue
		}
		t.Cleanup(func() { _ = os.RemoveAll(dest) })
		probeTarget := filepath.Join(dest, "probe")
		renameErr := os.Rename(probe, probeTarget)
		if nativeArtifactCrossDeviceError(renameErr) {
			t.Logf("native cross-device rename confirmed: source root %s; destination root %s; error %v", sourceRoot, dest, renameErr)
			require.NoError(t, os.Remove(probe))
			return dest
		}
		if renameErr == nil {
			t.Logf("probe roots are rename-compatible: source root %s; candidate root %s", sourceRoot, parent)
			require.NoError(t, os.Rename(probeTarget, probe))
		} else {
			t.Logf("cross-device probe %s: %v", parent, renameErr)
		}
	}
	t.Skip("no writable second filesystem; set JAVINIZER_TEST_CROSS_DEVICE_DIR to a mounted test directory")
	return ""
}

func TestArtifactStageNativeCrossDeviceDestination(t *testing.T) {
	for _, tc := range []struct {
		name     string
		move     bool
		rollback bool
	}{
		{name: "move", move: true},
		{name: "copy"},
		{name: "move rollback", move: true, rollback: true},
		{name: "copy rollback", rollback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			destination := nativeCrossDeviceDestination(t, root)
			library := filepath.Join(root, "library")
			if err := os.Symlink(destination, library); err != nil {
				t.Skipf("directory symlinks unavailable: %v", err)
			}
			fs := afero.NewOsFs()
			source := filepath.Join(root, "incoming", "ABC-123.mkv")
			subtitle := filepath.Join(filepath.Dir(source), "ABC-123.srt")
			multipart := filepath.Join(filepath.Dir(source), "ABC-123-cd2.mkv")
			require.NoError(t, fs.MkdirAll(filepath.Dir(source), 0o755))
			sources := map[string]string{source: "video", subtitle: "subtitle", multipart: "part two"}
			for path, content := range sources {
				require.NoError(t, afero.WriteFile(fs, path, []byte(content), 0o644))
			}
			movie := models.Movie{ID: "ABC-123", ContentID: "cross-device", Title: "Cross-device movie", RenderGeneration: 1}
			orch := pr260RealApply(fs, &movie, organizer.MediaFormatConfig{}, nil, true)
			orch.organizer = organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
			fenceErr := errors.New("publication fence rejected")
			fence := postPublishFence{movie: &movie}
			if tc.rollback {
				fence.err = fenceErr
			}
			cmd := ApplyCmd{
				Movie: &movie, PublicationFence: fence,
				Match:    models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: movie.ID},
				DestPath: library, Organize: OrganizeOptions{MoveFiles: tc.move},
				GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize,
			}
			result, err := orch.Execute(context.Background(), cmd)
			if tc.rollback {
				require.ErrorIs(t, err, fenceErr)
				for path, want := range sources {
					got, readErr := afero.ReadFile(fs, path)
					require.NoError(t, readErr, "rollback retains source %s", path)
					require.Equal(t, want, string(got))
				}
				files := []string{}
				require.NoError(t, afero.Walk(fs, destination, func(path string, info os.FileInfo, walkErr error) error {
					if walkErr != nil {
						return walkErr
					}
					if !info.IsDir() {
						files = append(files, path)
					}
					return nil
				}))
				require.Empty(t, files, "rollback leaves no installed payloads or transaction files")
			} else {
				require.NoError(t, err)
				require.NotNil(t, result.OrganizeResult)
				for name, want := range map[string]string{"movie.mkv": "video", "movie.srt": "subtitle", "movie-cd2.mkv": "part two"} {
					got, readErr := afero.ReadFile(fs, filepath.Join(destination, "movie", name))
					require.NoError(t, readErr)
					require.Equal(t, want, string(got))
				}
				nfoBytes, readErr := afero.ReadFile(fs, result.NFOPath)
				require.NoError(t, readErr)
				require.Contains(t, string(nfoBytes), movie.Title)
				for path, want := range sources {
					got, readErr := afero.ReadFile(fs, path)
					if tc.move {
						require.True(t, os.IsNotExist(readErr), "move consumed %s", path)
					} else {
						require.NoError(t, readErr)
						require.Equal(t, want, string(got))
					}
				}
			}
			pr260AssertStageGone(t, fs, destination)
			pr260AssertStageGone(t, fs, root)
		})
	}
}

func TestArtifactStageInPlaceCopyPreservesSiblingLayout(t *testing.T) {
	for _, crossDevice := range []bool{false, true} {
		name := "same filesystem"
		if crossDevice {
			name = "cross-device source symlink"
		}
		t.Run(name, func(t *testing.T) {
			fs := afero.NewOsFs()
			root := t.TempDir()
			incoming := filepath.Join(root, "incoming")
			if crossDevice {
				target := nativeCrossDeviceDestination(t, root)
				if err := os.Symlink(target, incoming); err != nil {
					t.Skipf("directory symlinks unavailable: %v", err)
				}
			} else {
				require.NoError(t, fs.Mkdir(incoming, 0o755))
			}
			source := filepath.Join(incoming, "ABC-123 original.mkv")
			require.NoError(t, afero.WriteFile(fs, source, []byte("video"), 0o644))
			movie := models.Movie{ID: "ABC-123", ContentID: "inplace-copy-layout", RenderGeneration: 1}
			match, err := matcher.NewMatcher(&matcher.Config{})
			require.NoError(t, err)
			orch := pr260RealApply(fs, &movie, organizer.MediaFormatConfig{}, nil, true)
			orch.organizer = organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "renamed", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlace}, template.NewEngine(), match)
			cmd := ApplyCmd{Movie: &movie, PublicationFence: postPublishFence{movie: &movie}, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: movie.ID}, DestPath: incoming, Organize: OrganizeOptions{MoveFiles: false}, GenerateNFO: true, OperationMode: operationmode.OperationModeInPlace}
			result, err := orch.Execute(context.Background(), cmd)
			require.NoError(t, err)
			require.Equal(t, filepath.Join(root, "renamed", "ABC-123.mkv"), result.OrganizeResult.NewPath)
			require.FileExists(t, result.OrganizeResult.NewPath)
			require.FileExists(t, result.NFOPath)
			got, err := afero.ReadFile(fs, source)
			require.NoError(t, err)
			require.Equal(t, "video", string(got), "in-place copy must retain its source")
			require.NoDirExists(t, filepath.Join(incoming, "renamed"), "copy layout must not become nested inside its source")
			pr260AssertStageGone(t, fs, root)
			pr260AssertStageGone(t, fs, incoming)
		})
	}
}

type pr260FailureArtifactFencer struct{}

func (pr260FailureArtifactFencer) WithApplyPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(&models.Movie{})
}

func (pr260FailureArtifactFencer) WithApplyArtifactPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(&models.Movie{})
}

func pr260ArtifactFailureCommand(movie *models.Movie, match models.FileMatchInfo, dest string) ApplyCmd {
	return ApplyCmd{
		Movie:            movie,
		PublicationFence: pr260FailureArtifactFencer{},
		Match:            match,
		DestPath:         dest,
		Organize:         OrganizeOptions{Skip: true},
		Download:         true,
	}
}

type pr260LegacyPublicationFencer struct{}

func (pr260LegacyPublicationFencer) WithApplyPublicationFence(_ context.Context, _ string, _ int64, _ func(*models.Movie) error) error {
	return nil
}

func TestPR260ArtifactStagingRejectsIncompatiblePublicationCapability(t *testing.T) {
	baseFS, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "legacy-fencer")
	dest := filepath.Join(root, "published")
	cmd := ApplyCmd{
		Movie:            &models.Movie{ContentID: "pr260-legacy-fencer"},
		PublicationFence: pr260LegacyPublicationFencer{},
		Match:            match,
		DestPath:         dest,
		Organize:         OrganizeOptions{Skip: true},
		Download:         true,
	}

	stage, _, err := (&applyOrchImpl{fs: baseFS}).prepareArtifact(context.Background(), cmd)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "lacks artifact capability")
	assert.Nil(t, stage)
	pr260AssertNoFinals(t, baseFS, dest)
	pr260AssertRetained(t, baseFS, source, subtitle, multipart, unrelated)
	pr260AssertStageGone(t, baseFS, root)
}

// The deferred primary pin keys its proof shape on the link mode (codex P2,
// PRRT_kwDORn9KaM6nBUq8 / PRRT_kwDORn9KaM6nBUrF): a soft link pins the exact
// target string the strategy installs, a hard link pins the admitted source
// object's identity tuple, and neither ever pre-streams the payload.

func primaryPinOf(t *testing.T, ledger *completeCallFaultLog, target string) models.DeleteEntry {
	t.Helper()
	for _, entry := range ledger.deletePaths {
		if filepath.Clean(entry.Path) == filepath.Clean(target) {
			return entry
		}
	}
	t.Fatalf("no durable pin captured for %s", target)
	return models.DeleteEntry{}
}

func TestDeferredSoftLinkPrimaryPinCarriesTarget(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "soft-pin-target")
	dest := filepath.Join(root, "library")
	real := copyIntentOrganizer(base)
	ledger := &completeCallFaultLog{}
	orch := &applyOrchImpl{fs: base, organizer: real, revertLog: ledger}
	cmd := copyIntentCommand(&models.Movie{ContentID: "soft-pin-target"}, match, dest)
	cmd.Organize.LinkMode = organizer.LinkModeSoft
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, finalPlan := copyIntentPlans(t, real, stage, match, source, dest)
	subMoves := real.PlanSubtitleMoves(finalPlan)
	require.Len(t, subMoves, 1)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}

	require.NoError(t, stage.publish(context.Background(), orch, state, nil))

	pin := primaryPinOf(t, ledger, finalPlan.TargetPath)
	wantTarget, targetErr := organizer.SymlinkLinkTarget(finalPlan.SourcePath)
	require.NoError(t, targetErr)
	assert.Equal(t, wantTarget, pin.LinkTarget, "the pin carries the exact payload the symlink leg installs (one shared computation route)")
	assert.Empty(t, pin.SHA256, "a link install has no content hash — and must not pre-read one (PRRT_kwDORn9KaM6nBUrF)")
	assert.Empty(t, pin.CopyPartialSHA256)
	assert.Zero(t, pin.IdentityModUnix)

	// The installed destination IS a link carrying that payload — the pin's
	// authentication model matches reality byte for byte.
	got, readErr := os.Readlink(finalPlan.TargetPath)
	require.NoError(t, readErr, "the soft-link publish installed a link object")
	assert.Equal(t, pin.LinkTarget, got)

	assert.Zero(t, atomic.LoadInt32(&ledger.seals), "link lanes carry no content digest — no seal runs")
	assert.Equal(t, []string{subMoves[0].NewPath}, ledger.deleteKeepCaptured,
		"the link primary's pin settles away with the unkept sidecar pins")
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

func TestDeferredHardLinkPrimaryPinCarriesAdmittedIdentity(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "hard-pin-identity")
	dest := filepath.Join(root, "library")
	real := copyIntentOrganizer(base)
	ledger := &completeCallFaultLog{}
	orch := &applyOrchImpl{fs: base, organizer: real, revertLog: ledger}
	cmd := copyIntentCommand(&models.Movie{ContentID: "hard-pin-identity"}, match, dest)
	cmd.Organize.LinkMode = organizer.LinkModeHard
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, finalPlan := copyIntentPlans(t, real, stage, match, source, dest)
	subMoves := real.PlanSubtitleMoves(finalPlan)
	require.Len(t, subMoves, 1)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}

	require.NoError(t, stage.publish(context.Background(), orch, state, nil))

	pin := primaryPinOf(t, ledger, finalPlan.TargetPath)
	srcInfo, statErr := base.Stat(source)
	require.NoError(t, statErr)
	dev, ino, identityOK := fsutil.BoundObjectIdentity(base, source, srcInfo)
	require.True(t, identityOK, "OsFs exposes the kernel identity this pin shape is built on")
	assert.True(t, pin.IdentityStrong, "OsFs identity pins strongly (weak legs only serve identity-free filesystems)")
	assert.Equal(t, dev, pin.IdentityDev)
	assert.Equal(t, ino, pin.IdentityIno)
	assert.Equal(t, srcInfo.Size(), pin.IdentitySize)
	assert.Equal(t, srcInfo.ModTime().Unix(), pin.IdentityModUnix)
	assert.Empty(t, pin.SHA256, "the linked object IS the source's object — no content pass (PRRT_kwDORn9KaM6nBUrF)")

	gotInfo, statErr := base.Stat(finalPlan.TargetPath)
	require.NoError(t, statErr, "the hard-link publish installed")
	assert.True(t, os.SameFile(srcInfo, gotInfo), "the linked destination shares the source's object exactly as the pin assumes")

	assert.Zero(t, atomic.LoadInt32(&ledger.seals), "link lanes carry no content digest — no seal runs")
	assert.Equal(t, []string{subMoves[0].NewPath}, ledger.deleteKeepCaptured)
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

// A seal-journal refusal aborts the publication laps the SAME rollback
// discipline as a reconcile refusal: the install is batch-armed, so rollback
// vacates it and the durable pins stay for recovery — while every source is
// retained.
func TestDeferredCopySealFaultRollsBack(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "copy-seal-fault")
	dest := filepath.Join(root, "library")
	real := copyIntentOrganizer(base)
	orch := &applyOrchImpl{fs: base, organizer: real, revertLog: &completeCallFaultLog{sealErr: errors.New("seal journal down")}}
	cmd := copyIntentCommand(&models.Movie{ContentID: "copy-seal-fault"}, match, dest)
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, _ := copyIntentPlans(t, real, stage, match, source, dest)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}

	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "seal deferred primary copy pin")
	pr260AssertNoFinals(t, base, dest)
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

// deferredPrimaryDeleteEntry, direct table: the helper's construction legs
// are the pin contract each finding pins on.
func TestDeferredPrimaryDeleteEntry_Shapes(t *testing.T) {
	base, _, source, _, _, _, _ := pr260FencedFiles(t, "pin-entry-shapes")
	srcInfo, statErr := base.Stat(source)
	require.NoError(t, statErr)
	planFor := func(target string) *organizer.OrganizePlan {
		return &organizer.OrganizePlan{SourcePath: source, TargetPath: target}
	}

	t.Run("soft", func(t *testing.T) {
		stage := &artifactStage{fs: base, sourcePath: source}
		stage.original.Organize.LinkMode = organizer.LinkModeSoft
		entry, err := stage.deferredPrimaryDeleteEntry(planFor(filepath.Join(t.TempDir(), "out.mkv")))
		require.NoError(t, err)
		want, wantErr := organizer.SymlinkLinkTarget(source)
		require.NoError(t, wantErr)
		assert.Equal(t, want, entry.LinkTarget)
	})

	t.Run("hard", func(t *testing.T) {
		stage := &artifactStage{fs: base, sourcePath: source}
		stage.original.Organize.LinkMode = organizer.LinkModeHard
		stage.sourceIdentity = captureArtifactSourceIdentity(base, source, srcInfo)
		entry, err := stage.deferredPrimaryDeleteEntry(planFor(filepath.Join(t.TempDir(), "out.mkv")))
		require.NoError(t, err)
		assert.Equal(t, srcInfo.Size(), entry.IdentitySize)
		assert.Equal(t, srcInfo.ModTime().Unix(), entry.IdentityModUnix)
		if stage.sourceIdentity.hasDevIno {
			assert.True(t, entry.IdentityStrong)
			assert.Equal(t, stage.sourceIdentity.dev, entry.IdentityDev)
			assert.Equal(t, stage.sourceIdentity.ino, entry.IdentityIno)
		}

		t.Run("plan naming another object refuses closed", func(t *testing.T) {
			other := planFor(filepath.Join(t.TempDir(), "out.mkv"))
			other.SourcePath = filepath.Join(t.TempDir(), "not-the-admitted.mkv")
			_, err := stage.deferredPrimaryDeleteEntry(other)
			require.ErrorContains(t, err, "not the admitted deferred source")
		})

		t.Run("no admitted identity refuses closed", func(t *testing.T) {
			unpinned := &artifactStage{fs: base, sourcePath: source}
			unpinned.original.Organize.LinkMode = organizer.LinkModeHard
			_, err := unpinned.deferredPrimaryDeleteEntry(planFor(filepath.Join(t.TempDir(), "out.mkv")))
			require.ErrorContains(t, err, "no admitted identity")
		})
	})

	t.Run("copy", func(t *testing.T) {
		stage := &artifactStage{fs: base, sourcePath: source}
		stage.original.Organize.LinkMode = organizer.LinkModeNone
		target := filepath.Join(t.TempDir(), "out.mkv")
		entry, err := stage.deferredPrimaryDeleteEntry(planFor(target))
		require.NoError(t, err)
		assert.Equal(t, target, entry.Path)
		assert.Equal(t, srcInfo.Size(), entry.CopySize)
		assert.NotEmpty(t, entry.CopyPartialSHA256)
		assert.Empty(t, entry.SHA256, "the interim shape never streams the payload (PRRT_kwDORn9KaM6nBUrF)")

		t.Run("unreadable source aborts the pin", func(t *testing.T) {
			faultStage := &artifactStage{fs: newDenyOpenAfterPrepareFS(base, source), sourcePath: source}
			faultStage.original.Organize.LinkMode = organizer.LinkModeNone
			_, err := faultStage.deferredPrimaryDeleteEntry(planFor(target))
			require.ErrorContains(t, err, "pin deferred primary copy digest")
		})
	})
}

// The soft-link pin refuses closed when the shared target computation fails:
// organizer.SymlinkLinkTarget only errors when absolutizing a relative source
// (a cwd failure this package cannot induce deterministically), so the fault
// is replayed through the workflow seam (symlinkLinkTargetFn). The wrapped
// refusal must name the pin/symlink/target semantics and carry the cause,
// and no partial entry may escape.
func TestDeferredPrimaryDeleteEntry_SoftLinkTargetFault(t *testing.T) {
	sentinel := errors.New("synthetic symlink target resolution failure")
	prev := symlinkLinkTargetFn
	symlinkLinkTargetFn = func(string) (string, error) { return "", sentinel }
	t.Cleanup(func() { symlinkLinkTargetFn = prev })

	source := filepath.Join(t.TempDir(), "src.mkv")
	target := filepath.Join(t.TempDir(), "out.mkv")
	stage := &artifactStage{sourcePath: source}
	stage.original.Organize.LinkMode = organizer.LinkModeSoft
	entry, err := stage.deferredPrimaryDeleteEntry(&organizer.OrganizePlan{SourcePath: source, TargetPath: target})
	require.ErrorIs(t, err, sentinel)
	assert.ErrorContains(t, err, "pin deferred primary symlink target")
	assert.ErrorContains(t, err, target, "the refusal names the publication the pin was for")
	assert.Equal(t, models.DeleteEntry{}, entry, "a refused pin carries no partial entry")
}

func TestAdversarialPrimaryModeCrossProduct(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeOrganize, operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, move := range []bool{false, true} {
			for _, link := range []organizer.LinkMode{organizer.LinkModeNone, organizer.LinkModeHard, organizer.LinkModeSoft} {
				for _, resident := range []bool{false, true} {
					for _, outcome := range []string{"success", "pre-reject", "post-reject"} {
						t.Run(fmt.Sprintf("%s/move=%v/link=%s/resident=%v/%s", mode, move, link, resident, outcome), func(t *testing.T) {
							fs := afero.NewOsFs()
							root := t.TempDir()
							incoming := filepath.Join(root, "incoming")
							library := filepath.Join(root, "library")
							dest := library
							folder := "movie"
							leaf := "ABC-123 original.mkv"
							if resident {
								leaf = "ABC-123.mkv"
							}
							if mode == operationmode.OperationModeOrganize {
								if resident {
									incoming = filepath.Join(library, folder)
								}
							} else {
								dest = incoming
								folder = "renamed"
								if resident {
									folder = "incoming"
								}
							}
							require.NoError(t, os.MkdirAll(incoming, 0755))
							source := filepath.Join(incoming, leaf)
							require.NoError(t, os.WriteFile(source, []byte("original primary"), 0644))
							unrelated := filepath.Join(root, "unrelated.txt")
							require.NoError(t, os.WriteFile(unrelated, []byte("foreign"), 0644))
							sourceInfo, e := os.Lstat(source)
							require.NoError(t, e)
							pin := captureArtifactSourceIdentity(fs, source, sourceInfo)
							require.True(t, pin.hasDevIno)
							if mode == operationmode.OperationModeOrganize && !move && link != organizer.LinkModeNone && !resident {
								if !pr260LinkSupported(t, link, source) {
									return
								}
							}
							movie := models.Movie{ID: "ABC-123", ContentID: "mode-cross-product", Title: "Mode matrix", RenderGeneration: 1}
							m, e := matcher.NewMatcher(&matcher.Config{})
							require.NoError(t, e)
							org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: folder, FileFormat: "<ID>", RenameFile: true, OperationMode: mode}, template.NewEngine(), m)
							match := models.FileMatchInfo{Path: source, Name: leaf, Extension: ".mkv", MovieID: movie.ID}
							plan, e := org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: match, Movie: &movie, DestDir: dest, MoveFiles: move, LinkMode: link, OperationMode: mode})
							require.NoError(t, e)
							target := plan.TargetPath
							orch := pr260RealApply(fs, &movie, organizer.MediaFormatConfig{}, nil, !resident)
							orch.organizer = org
							cmd := ApplyCmd{Movie: &movie, PublicationFence: postPublishFence{movie: &movie}, Match: match, DestPath: dest, Organize: OrganizeOptions{MoveFiles: move, LinkMode: link}, GenerateNFO: !resident, OperationMode: mode}
							if outcome == "pre-reject" {
								cmd.PublicationFence = &pr260FiniteAuthorityFence{authoritative: &movie, result: os.ErrPermission}
							}
							if outcome == "post-reject" {
								cmd.PublicationFence = postPublishFence{movie: &movie, err: os.ErrPermission}
							}
							result, err := orch.Execute(t.Context(), cmd)
							if outcome == "success" {
								assert.NoError(t, err)
							} else {
								assert.ErrorIs(t, err, os.ErrPermission)
							}
							preserve := outcome != "success" || !move || resident
							if preserve {
								info, e := os.Lstat(source)
								if assert.NoError(t, e, "original primary survives") {
									assert.True(t, pin.matches(fs, source, info), "original source identity retained")
									b, e := os.ReadFile(source)
									assert.NoError(t, e)
									assert.Equal(t, "original primary", string(b))
								}
							} else {
								assert.NoFileExists(t, source)
							}
							if outcome == "success" && err == nil {
								require.NotNil(t, result.OrganizeResult)
								assert.Equal(t, target, result.OrganizeResult.NewPath)
								b, e := os.ReadFile(target)
								assert.NoError(t, e)
								assert.Equal(t, "original primary", string(b))
								info, e := os.Lstat(target)
								require.NoError(t, e)
								if mode == operationmode.OperationModeOrganize && !move && link == organizer.LinkModeSoft && !resident {
									assert.NotZero(t, info.Mode()&os.ModeSymlink)
								} else {
									assert.True(t, info.Mode().IsRegular())
								}
								if mode == operationmode.OperationModeOrganize && !move && link == organizer.LinkModeHard && !resident {
									assert.True(t, pin.matches(fs, target, info), "hardlink shares admitted object")
								}
								if !resident {
									assert.FileExists(t, result.NFOPath)
								}
							} else if source != target {
								assert.NoFileExists(t, target, "refused apply publishes no primary")
							}
							b, e := os.ReadFile(unrelated)
							assert.NoError(t, e)
							assert.Equal(t, "foreign", string(b))
							require.NoError(t, filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
								if err != nil {
									return err
								}
								assert.False(t, strings.HasPrefix(d.Name(), artifactStageDirPrefix), "stage cleanup: %s", path)
								if outcome != "success" && !d.IsDir() && strings.HasSuffix(path, ".nfo") {
									t.Errorf("refused metadata remains: %s", path)
								}
								return nil
							}))
						})
					}
				}
			}
		}
	}
}

func TestAdversarialSidecarModeCrossProduct(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeOrganize, operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, move := range []bool{false, true} {
			for _, link := range []organizer.LinkMode{organizer.LinkModeNone, organizer.LinkModeHard, organizer.LinkModeSoft} {
				for _, outcome := range []string{"success", "pre-reject", "post-reject"} {
					t.Run(fmt.Sprintf("%s/move=%v/link=%s/%s", mode, move, link, outcome), func(t *testing.T) {
						fs := afero.NewOsFs()
						root := t.TempDir()
						dir := filepath.Join(root, "incoming")
						require.NoError(t, os.Mkdir(dir, 0755))
						source := filepath.Join(dir, "ABC-123 original.mkv")
						sub := filepath.Join(dir, "ABC-123 original.en.srt")
						part := filepath.Join(dir, "ABC-123 original-cd2.mkv")
						before := map[string]string{source: "video", sub: "subtitle", part: "multipart"}
						pins := map[string]artifactSourceIdentity{}
						for p, c := range before {
							require.NoError(t, os.WriteFile(p, []byte(c), 0644))
							info, e := os.Lstat(p)
							require.NoError(t, e)
							pins[p] = captureArtifactSourceIdentity(fs, p, info)
							require.True(t, pins[p].hasDevIno)
						}
						if mode == operationmode.OperationModeOrganize && !move && link != organizer.LinkModeNone {
							if !pr260LinkSupported(t, link, source) {
								return
							}
						}
						movie := models.Movie{ID: "ABC-123", ContentID: "sidecar-mode-matrix", RenderGeneration: 1}
						m, e := matcher.NewMatcher(&matcher.Config{})
						require.NoError(t, e)
						org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "renamed", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: mode}, template.NewEngine(), m)
						orch := &applyOrchImpl{fs: fs, organizer: org}
						dest := dir
						if mode == operationmode.OperationModeOrganize {
							dest = filepath.Join(root, "library")
						}
						match := models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: movie.ID}
						plan, e := org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: match, Movie: &movie, DestDir: dest, MoveFiles: move, LinkMode: link, OperationMode: mode})
						require.NoError(t, e)
						cmd := ApplyCmd{Movie: &movie, PublicationFence: postPublishFence{movie: &movie}, Match: match, DestPath: dest, Organize: OrganizeOptions{MoveFiles: move, LinkMode: link}, OperationMode: mode}
						if outcome == "pre-reject" {
							cmd.PublicationFence = &pr260FiniteAuthorityFence{authoritative: &movie, result: os.ErrPermission}
						}
						if outcome == "post-reject" {
							cmd.PublicationFence = postPublishFence{movie: &movie, err: os.ErrPermission}
						}
						result, e := orch.Execute(t.Context(), cmd)
						if outcome == "success" {
							assert.NoError(t, e)
						} else {
							assert.ErrorIs(t, e, os.ErrPermission)
						}
						for p, c := range before {
							if outcome != "success" || !move {
								info, err := os.Lstat(p)
								if assert.NoError(t, err, "retain source %s", p) {
									assert.True(t, pins[p].matches(fs, p, info))
									body, err := os.ReadFile(p)
									assert.NoError(t, err)
									assert.Equal(t, c, string(body))
								}
							} else {
								assert.NoFileExists(t, p)
							}
						}
						if outcome == "success" && e == nil {
							require.NotNil(t, result.OrganizeResult)
							assert.Equal(t, plan.TargetPath, result.OrganizeResult.NewPath)
							subtitleBody, subtitleErr := os.ReadFile(filepath.Join(plan.TargetDir, "ABC-123.eng.srt"))
							assert.NoError(t, subtitleErr)
							assert.Equal(t, "subtitle", string(subtitleBody))
							if mode != operationmode.OperationModeOrganize || move || link == organizer.LinkModeNone {
								for name, content := range map[string]string{"ABC-123.mkv": "video", "ABC-123.eng.srt": "subtitle", "ABC-123-cd2.mkv": "multipart"} {
									body, e := os.ReadFile(filepath.Join(plan.TargetDir, name))
									assert.NoError(t, e)
									assert.Equal(t, content, string(body))
								}
							}
						} else {
							for _, name := range []string{"ABC-123.mkv", "ABC-123.eng.srt", "ABC-123-cd2.mkv"} {
								assert.NoFileExists(t, filepath.Join(plan.TargetDir, name))
							}
						}
					})
				}
			}
		}
	}
}

func TestAdversarialNonOrganizeModeCrossProduct(t *testing.T) {
	for _, kind := range []string{"metadata", "metadata-noop", "preview"} {
		for _, move := range []bool{false, true} {
			for _, link := range []organizer.LinkMode{organizer.LinkModeNone, organizer.LinkModeHard, organizer.LinkModeSoft} {
				for _, outcome := range []string{"success", "pre-reject", "post-reject"} {
					t.Run(fmt.Sprintf("%s/move=%v/link=%s/%s", kind, move, link, outcome), func(t *testing.T) {
						fs := afero.NewOsFs()
						root := t.TempDir()
						source := filepath.Join(root, "ABC-123 original.mkv")
						require.NoError(t, os.WriteFile(source, []byte("video"), 0644))
						info, e := os.Lstat(source)
						require.NoError(t, e)
						pin := captureArtifactSourceIdentity(fs, source, info)
						require.True(t, pin.hasDevIno)
						movie := models.Movie{ID: "ABC-123", ContentID: "non-organize-matrix", Title: "metadata", RenderGeneration: 1}
						orch := pr260RealApply(fs, &movie, organizer.MediaFormatConfig{}, nil, kind == "metadata")
						cmd := ApplyCmd{Movie: &movie, PublicationFence: postPublishFence{movie: &movie}, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: movie.ID}, DestPath: root, Organize: OrganizeOptions{Skip: true, MoveFiles: move, LinkMode: link}, OperationMode: operationmode.OperationModeMetadataArtwork, GenerateNFO: kind == "metadata"}
						if kind == "preview" {
							cmd.OperationMode = operationmode.OperationModePreview
							cmd.DryRun = true
						}
						if outcome == "pre-reject" {
							cmd.PublicationFence = &pr260FiniteAuthorityFence{authoritative: &movie, result: os.ErrPermission}
						}
						if outcome == "post-reject" {
							cmd.PublicationFence = postPublishFence{movie: &movie, err: os.ErrPermission}
						}
						result, e := orch.Execute(t.Context(), cmd)
						if kind == "metadata" && outcome != "success" {
							assert.ErrorIs(t, e, os.ErrPermission)
						} else {
							assert.NoError(t, e)
						}
						current, e := os.Lstat(source)
						require.NoError(t, e)
						assert.True(t, pin.matches(fs, source, current))
						body, e := os.ReadFile(source)
						assert.NoError(t, e)
						assert.Equal(t, "video", string(body))
						if kind == "metadata" && outcome == "success" {
							assert.FileExists(t, result.NFOPath)
						} else {
							require.NoError(t, filepath.WalkDir(root, func(path string, d os.DirEntry, e error) error {
								if e != nil {
									return e
								}
								if !d.IsDir() {
									assert.Equal(t, source, path)
								}
								return nil
							}))
						}
					})
				}
			}
		}
	}
}

// Move-lane mirror of artifact_staging_copy_publish_completed_test.go (codex
// P1, PRRT_kwDORn9KaM6nfbS3): in deferred move mode a subtitle publication can
// succeed and only the claimed-source cleanup refuse afterwards, surfacing
// ErrPublishCompleted. The destination then holds an INSTALLED output while the
// row reads as not-moved — without compensation the apply commits an untracked
// sidecar and drops the intent that could move it back.

// doctorMovePublishCompletedSubtitle rewrites every executed subtitle row into
// the finding's exact shape: the real move publish DID install the bytes at the
// destination and consumed the source off its path, but the claimed-source
// cleanup refused after the install, so the outcome reports Moved=false and
// carries an ErrPublishCompleted error.
func doctorMovePublishCompletedSubtitle(result *organizer.OrganizeResult) {
	for i := range result.Subtitles {
		result.Subtitles[i].Moved = false
		result.Subtitles[i].Error = fmt.Errorf("subtitle published but source cleanup refused — both copies retained (%w)", fsutil.ErrPublishCompleted)
	}
}

func movePublishCompletedOrganizer(base afero.Fs) *organizer.Organizer {
	return organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
}

func movePublishCompletedCommand(movie *models.Movie, match models.FileMatchInfo, dest string) ApplyCmd {
	cmd := pr260ArtifactFailureCommand(movie, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.Download = false
	return cmd
}

func movePublishCompletedProbe(t *testing.T, real *organizer.Organizer, stage *artifactStage, match models.FileMatchInfo, dest string) (*organizer.OrganizePlan, string) {
	t.Helper()
	probePlan, err := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: dest, MoveFiles: true, OperationMode: stage.original.OperationMode})
	require.NoError(t, err)
	subMoves := real.PlanSubtitleMoves(probePlan)
	require.Len(t, subMoves, 1)
	return probePlan, subMoves[0].NewPath
}

func moveIntentRecorded(moves []models.FileMove, originalPath, newPath string) bool {
	for _, mv := range moves {
		if filepath.Clean(mv.OriginalPath) == filepath.Clean(originalPath) && filepath.Clean(mv.NewPath) == filepath.Clean(newPath) {
			return true
		}
	}
	return false
}

// A publish-completed subtitle move error proves the sidecar WAS installed and
// its source consumed off the path: the pre-execution pending intent must
// survive the outcome reconciliation, so a crash or a later revert can still
// compensate the destination instead of committing an untracked file.
func TestDeferredMovePublishCompletedSubtitleKeepsMoveIntent(t *testing.T) {
	base, root, source, subtitle, _, unrelated, match := pr260FencedFiles(t, "move-publish-completed-keep")
	dest := filepath.Join(root, "library")
	real := movePublishCompletedOrganizer(base)
	fault := &pr260PublicationFaultOrganizer{Organizer: real, afterExecute: func(_ *organizer.OrganizePlan, result *organizer.OrganizeResult) {
		doctorMovePublishCompletedSubtitle(result)
	}}
	ledger := &completeCallFaultLog{}
	orch := &applyOrchImpl{fs: base, organizer: fault, revertLog: ledger}
	cmd := movePublishCompletedCommand(&models.Movie{ContentID: "move-publish-completed-keep"}, match, dest)
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	probePlan, subTarget := movePublishCompletedProbe(t, real, stage, match, dest)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: probePlan.TargetPath, FolderPath: probePlan.TargetDir}}

	require.NoError(t, stage.publish(context.Background(), orch, state, nil), "a publish-completed subtitle move error stays nonfatal")

	require.True(t, moveIntentRecorded(ledger.movesCaptured, subtitle, subTarget), "the pending subtitle move intent journaled pre-execution")
	require.Equal(t, int32(1), atomic.LoadInt32(&ledger.reconciles), "one outcome reconciliation after the direct move")
	assert.True(t, moveIntentRecorded(ledger.keepCaptured, subtitle, subTarget),
		"the publish-completed subtitle move keeps its durable intent — an installed output is never reconciled away")
	require.Len(t, state.organizeResult.Subtitles, 1)
	require.Error(t, state.organizeResult.Subtitles[0].Error, "the apply result still reports the subtitle error")
	assert.True(t, fsutil.PublishCompleted(state.organizeResult.Subtitles[0].Error))
	assert.False(t, state.organizeResult.Subtitles[0].Moved, "the row keeps the organizer's ambiguity shape")
	installed, readErr := afero.ReadFile(base, subTarget)
	require.NoError(t, readErr, "the sidecar bytes ARE installed at the destination")
	assert.Equal(t, "subtitle", string(installed))
	require.FileExists(t, probePlan.TargetPath)
	subGone, statErr := afero.Exists(base, subtitle)
	require.NoError(t, statErr)
	assert.False(t, subGone, "the move consumed the subtitle source off its path")
	pr260AssertRemoved(t, base, source)
	unrelatedBytes, readErr := afero.ReadFile(base, unrelated)
	require.NoError(t, readErr)
	assert.Equal(t, "unrelated", string(unrelatedBytes))
}

// The in-process arm side: when a later leg fails after the publish-completed
// subtitle installed, the rollback machinery must move the destination back
// onto its (vacant) source instead of stranding the install untracked.
func TestDeferredMovePublishCompletedSubtitleRollbackRestoresSource(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "move-publish-completed-rollback")
	dest := filepath.Join(root, "library")
	real := movePublishCompletedOrganizer(base)
	fault := &pr260PublicationFaultOrganizer{Organizer: real, afterExecute: func(_ *organizer.OrganizePlan, result *organizer.OrganizeResult) {
		doctorMovePublishCompletedSubtitle(result)
	}}
	ledger := &completeCallFaultLog{reconcileErr: errors.New("reconcile down")}
	orch := &applyOrchImpl{fs: base, organizer: fault, revertLog: ledger}
	cmd := movePublishCompletedCommand(&models.Movie{ContentID: "move-publish-completed-rollback"}, match, dest)
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	probePlan, subTarget := movePublishCompletedProbe(t, real, stage, match, dest)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: probePlan.TargetPath, FolderPath: probePlan.TargetDir}}

	publishErr := stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, publishErr, "reconcile move intents")

	subBack, readErr := afero.ReadFile(base, subtitle)
	require.NoError(t, readErr, "the armed subtitle inverse rolled the installed destination back onto its vacant source")
	assert.Equal(t, "subtitle", string(subBack))
	destGone, statErr := afero.Exists(base, subTarget)
	require.NoError(t, statErr)
	assert.False(t, destGone, "the install is compensated, never stranded untracked at the destination")
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
	pr260AssertNoFinals(t, base, dest)
}

// Round-43 follow-up to the publish-completed compensation (codex P2,
// PRRT_kwDORn9KaM6nqzn8): the movedByOrganizer map gating BOTH the fallback
// sidecar-publish leg and its source-consumption leg must classify a
// publish-completed subtitle exactly like the rollback arm and reconcile
// keep-list do. Language normalization renames the install (.en.srt lands as
// .eng.srt), so the trampoline-derived fallback target keeps the un-normalized
// leaf and is absent: a Moved-only check double-delivers the staged twin there,
// then the removal leg refuses the already-consumed admitted source — erroring
// the apply and rolling back a COMPLETED publication, leaving claim residue.
func TestDeferredMovePublishCompletedNormalizedSubtitleSkipsFallbackTwin(t *testing.T) {
	base, root, source, plainSubtitle, _, unrelated, match := pr260FencedFiles(t, "move-publish-completed-normalized")
	subtitle := filepath.Join(filepath.Dir(plainSubtitle), strings.TrimSuffix(filepath.Base(plainSubtitle), ".srt")+".en.srt")
	require.NoError(t, base.Rename(plainSubtitle, subtitle), "admit the language-tagged subtitle the finding describes")
	dest := filepath.Join(root, "library")
	real := movePublishCompletedOrganizer(base)
	fault := &pr260PublicationFaultOrganizer{Organizer: real, afterExecute: func(_ *organizer.OrganizePlan, result *organizer.OrganizeResult) {
		doctorMovePublishCompletedSubtitle(result)
	}}
	ledger := &completeCallFaultLog{}
	orch := &applyOrchImpl{fs: base, organizer: fault, revertLog: ledger}
	cmd := movePublishCompletedCommand(&models.Movie{ContentID: "move-publish-completed-normalized"}, match, dest)
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	probePlan, subTarget := movePublishCompletedProbe(t, real, stage, match, dest)
	require.True(t, strings.HasSuffix(subTarget, ".eng.srt"), "the organizer normalizes the .en tag to .eng: %s", subTarget)
	twin := filepath.Join(filepath.Dir(probePlan.TargetPath), stagedArtifactSiblingName(filepath.Base(source), filepath.Base(probePlan.TargetPath), filepath.Base(subtitle)))
	require.True(t, strings.HasSuffix(twin, ".en.srt"), "the trampoline-derived fallback leaf keeps the un-normalized tag: %s", twin)
	require.NotEqual(t, filepath.Clean(twin), filepath.Clean(subTarget), "normalization is what makes the fallback target miss the real install")
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: probePlan.TargetPath, FolderPath: probePlan.TargetDir}}

	require.NoError(t, stage.publish(context.Background(), orch, state, nil),
		"the publish-completed seat is excluded from the fallback: no twin copy, no consumed-source revalidation failure, no rollback")

	installed, readErr := afero.ReadFile(base, subTarget)
	require.NoError(t, readErr, "the normalize-named install is retained")
	assert.Equal(t, "subtitle", string(installed))
	twinThere, statErr := afero.Exists(base, twin)
	require.NoError(t, statErr)
	assert.False(t, twinThere, "the staged twin is never double-delivered under the un-normalized name")
	require.Len(t, state.organizeResult.Subtitles, 1)
	assert.True(t, fsutil.PublishCompleted(state.organizeResult.Subtitles[0].Error))
	assert.False(t, state.organizeResult.Subtitles[0].Moved, "the row keeps the organizer's ambiguity shape")
	assert.True(t, moveIntentRecorded(ledger.keepCaptured, subtitle, subTarget),
		"the round-42 durable-intent keep stays intact alongside the fallback exclusion")
	pr260AssertRemoved(t, base, source, subtitle)
	unrelatedBytes, readErr := afero.ReadFile(base, unrelated)
	require.NoError(t, readErr)
	assert.Equal(t, "unrelated", string(unrelatedBytes))
}

func newDeniedStageParentFS(base afero.Fs, parent string, denied error) afero.Fs {
	return &hookFS{
		Fs: base,
		onMkdir: func(path string, perm os.FileMode) error {
			if filepath.Clean(filepath.Dir(path)) == filepath.Clean(parent) && strings.HasPrefix(filepath.Base(path), artifactStageDirPrefix) {
				return fmt.Errorf("staging parent: %w", denied)
			}
			return base.Mkdir(path, perm)
		},
	}
}

func TestArtifactStageParentPermissionFallback(t *testing.T) {
	fs, root, source, _, _, _, match := pr260FencedFiles(t, "permission-fallback")
	wrapped := newDeniedStageParentFS(fs, root, os.ErrPermission)
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "permission-fallback"}, match, filepath.Dir(source))
	cmd.OperationMode = operationmode.OperationModeInPlaceNoRenameFolder
	cmd.Organize.MoveFiles, cmd.Organize.Skip = true, false
	cmd.Download = false
	stage, _, err := (&applyOrchImpl{fs: wrapped}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	require.NotNil(t, stage)
	require.Equal(t, filepath.Dir(source), filepath.Dir(stage.root))
	_, authenticated := readArtifactStageAuthenticatedManifest(wrapped, stage.root)
	require.True(t, authenticated)
	stage.cleanup()
	require.FileExists(t, source)
	pr260AssertStageGone(t, wrapped, filepath.Dir(source))
}

func TestArtifactStageParentNativeReadonlyParent(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires native POSIX permission enforcement")
	}
	fs := afero.NewOsFs()
	parent := t.TempDir()
	folder := filepath.Join(parent, "writable-media")
	require.NoError(t, os.Mkdir(folder, 0o755))
	source := filepath.Join(folder, "MIRD-281.mkv")
	require.NoError(t, os.WriteFile(source, []byte("video"), 0o644))
	require.NoError(t, os.Chmod(parent, 0o555))
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	probeErr := os.WriteFile(filepath.Join(parent, "unwritable-parent-probe"), []byte("x"), 0o600)
	require.ErrorIs(t, probeErr, os.ErrPermission)
	aside := filepath.Join(folder, "renamed-video.mkv")
	require.NoError(t, os.Rename(source, aside))
	require.NoError(t, os.Rename(aside, source))
	movie := models.Movie{ID: "MIRD-281", ContentID: "native-parent-permissions", RenderGeneration: 1}
	cmd := pr260ArtifactFailureCommand(&movie, models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv"}, folder)
	cmd.OperationMode, cmd.Download = operationmode.OperationModeInPlaceNoRenameFolder, false
	cmd.Organize.Skip, cmd.Organize.MoveFiles = false, true
	cmd.PublicationFence = postPublishFence{movie: &movie}
	orch := &applyOrchImpl{fs: fs, organizer: organizer.NewOrganizer(fs, &organizer.Config{FileFormat: "renamed-video", RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)}
	before, err := fs.Stat(source)
	require.NoError(t, err)
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	require.NotNil(t, stage)
	require.Equal(t, folder, filepath.Dir(stage.root))
	_, authenticated := readArtifactStageAuthenticatedManifest(fs, stage.root)
	require.True(t, authenticated)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(stage.root, "renamed-video.nfo"), []byte("metadata"), 0o644))
	state := &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: filepath.Join(stage.root, "renamed-video.mkv"), FolderPath: stage.root}}
	require.NoError(t, stage.publish(context.Background(), orch, state, nil))
	after, err := fs.Stat(aside)
	require.NoError(t, err)
	require.True(t, os.SameFile(before, after))
	require.FileExists(t, filepath.Join(folder, "renamed-video.nfo"))
	stage.cleanup()
	require.NoFileExists(t, source)
	pr260AssertStageGone(t, fs, folder)
}

func TestArtifactStageNativeReadonlyLibraryRoot(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires native POSIX permission enforcement")
	}
	fs := afero.NewOsFs()
	parent := t.TempDir()
	library := filepath.Join(parent, "library")
	movieDir := filepath.Join(library, "movie")
	require.NoError(t, fs.MkdirAll(movieDir, 0o755))
	source := filepath.Join(parent, "ABC-123.mkv")
	require.NoError(t, afero.WriteFile(fs, source, []byte("video"), 0o644))
	require.NoError(t, fs.Chmod(library, 0o555))
	t.Cleanup(func() { _ = fs.Chmod(library, 0o755) })
	require.ErrorIs(t, afero.WriteFile(fs, filepath.Join(library, "probe"), nil, 0o600), os.ErrPermission)

	movie := models.Movie{ID: "ABC-123", ContentID: "readonly-library-root", RenderGeneration: 1}
	orch := pr260RealApply(fs, &movie, organizer.MediaFormatConfig{}, nil, true)
	orch.organizer = organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	cmd := ApplyCmd{Movie: &movie, PublicationFence: postPublishFence{movie: &movie}, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv"}, DestPath: library, Organize: OrganizeOptions{MoveFiles: true}, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize}
	result, err := orch.Execute(context.Background(), cmd)
	require.NoError(t, err)
	require.FileExists(t, result.OrganizeResult.NewPath)
	require.FileExists(t, result.NFOPath)
	require.NoFileExists(t, source)
	pr260AssertStageGone(t, fs, parent)
}

// codex P2 (PRRT_kwDORn9KaM6nBUq8) crash-replay E2E: a LinkModeSoft deferred
// publication that exits between ExecuteOrganizePlan's link creation and
// ReconcileDeleteIntents must recover through the SYMLINK-AWARE pin — the
// superseded content-hash pin provably never fired (the planned-delete leg
// retains every non-regular entry), orphaning the link and blocking the
// retry's no-replace publish. Journaled through the production recorder in
// the production shape, recovered by the production reverter.
func TestPendingSoftLinkPrimaryIntentCrashReplayRemovesInstalledLink(t *testing.T) {
	db, _ := pr260ArtifactDB(t)
	movie := pr260FencedMovie(t, db, "pending-softlink-crash", "")
	fs, root, source, subtitle, _, unrelated, match := pr260FencedFiles(t, "pending-softlink-crash")
	dest := filepath.Join(root, "library")
	repo := database.NewBatchFileOperationRepository(db)
	log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "pending-softlink-crash", fs, nil, nil)
	opID, err := log.Begin(context.Background(), ApplyCmd{Movie: &movie, Match: match, DestPath: dest, Organize: OrganizeOptions{LinkMode: organizer.LinkModeSoft}})
	require.NoError(t, err)

	finalDir := filepath.Join(dest, "movie")
	videoTarget := filepath.Join(finalDir, filepath.Base(source))
	require.NoError(t, fs.MkdirAll(finalDir, 0o755))

	// The production pin shape: the exact payload the symlink leg installs.
	pinTarget, pinErr := organizer.SymlinkLinkTarget(source)
	require.NoError(t, pinErr)
	require.NoError(t, log.RecordDeleteIntent(context.Background(), opID, []models.DeleteEntry{{Path: videoTarget, LinkTarget: pinTarget}}))

	// Execute's link already landed; the exit lands before the reconcile.
	if linkErr := os.Symlink(source, videoTarget); linkErr != nil {
		t.Skipf("symlink creation unsupported here: %v", linkErr)
	}
	require.NoError(t, db.Model(&models.BatchFileOperation{}).Where("id = ?", mustParseOpID(t, opID)).Update("new_path", videoTarget).Error)

	res, revErr := history.NewReverter(fs, repo).RevertBatch(t.Context(), "pending-softlink-crash")
	require.NoError(t, revErr)
	require.Equal(t, 1, res.Succeeded)

	_, statErr := os.Lstat(videoTarget)
	assert.True(t, os.IsNotExist(statErr), "the orphaned install is consumed — a retry's no-replace link publish sees a vacant name (the finding's exact failure)")
	assert.FileExists(t, source, "the link TARGET (the user's source) is never the pin's removal subject")

	persisted, findErr := repo.FindByID(context.Background(), mustParseOpID(t, opID))
	require.NoError(t, findErr)
	assert.Equal(t, models.RevertStatusReverted, persisted.RevertStatus)
	for _, path := range []string{subtitle, unrelated} {
		exists, existsErr := afero.Exists(fs, path)
		require.NoError(t, existsErr)
		require.True(t, exists, path)
	}
}

// The retention side of the same recovery: occupants that are NOT this
// apply's pinned link must survive untouched — a foreign link to elsewhere,
// and a regular file (the m5HF7 partition seen from the link side).
func TestPendingSoftLinkPrimaryIntentCrashReplayRetainsForeignOccupants(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, fs afero.Fs, root, videoTarget, source string)
		check func(t *testing.T, videoTarget string)
	}{
		{
			name: "foreign link to another object",
			plant: func(t *testing.T, fs afero.Fs, root, videoTarget, source string) {
				t.Helper()
				foreign := filepath.Join(root, "foreign-source.mkv")
				require.NoError(t, afero.WriteFile(fs, foreign, []byte("foreign video"), 0o644))
				if err := os.Symlink(foreign, videoTarget); err != nil {
					t.Skipf("symlink creation unsupported here: %v", err)
				}
			},
			check: func(t *testing.T, videoTarget string) {
				got, err := os.Readlink(videoTarget)
				require.NoError(t, err, "a link whose payload differs from the pin is foreign — retained")
				assert.Contains(t, got, "foreign-source.mkv")
			},
		},
		{
			name: "regular file occupant",
			plant: func(t *testing.T, fs afero.Fs, root, videoTarget, source string) {
				t.Helper()
				require.NoError(t, afero.WriteFile(fs, videoTarget, []byte("renamed-in foreign file"), 0o644))
			},
			check: func(t *testing.T, videoTarget string) {
				got, err := afero.ReadFile(afero.NewOsFs(), videoTarget)
				require.NoError(t, err, "a regular occupant is outside the link install shape — retained (m5HF7 partition)")
				assert.Equal(t, "renamed-in foreign file", string(got))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := pr260ArtifactDB(t)
			movie := pr260FencedMovie(t, db, "pending-softlink-foreign", "")
			fs, root, source, _, _, _, match := pr260FencedFiles(t, "pending-softlink-foreign")
			dest := filepath.Join(root, "library")
			repo := database.NewBatchFileOperationRepository(db)
			log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "pending-softlink-foreign", fs, nil, nil)
			opID, err := log.Begin(context.Background(), ApplyCmd{Movie: &movie, Match: match, DestPath: dest, Organize: OrganizeOptions{LinkMode: organizer.LinkModeSoft}})
			require.NoError(t, err)

			finalDir := filepath.Join(dest, "movie")
			videoTarget := filepath.Join(finalDir, filepath.Base(source))
			require.NoError(t, fs.MkdirAll(finalDir, 0o755))
			pinTarget, pinErr := organizer.SymlinkLinkTarget(source)
			require.NoError(t, pinErr)
			require.NoError(t, log.RecordDeleteIntent(context.Background(), opID, []models.DeleteEntry{{Path: videoTarget, LinkTarget: pinTarget}}))

			tc.plant(t, fs, root, videoTarget, source)
			require.NoError(t, db.Model(&models.BatchFileOperation{}).Where("id = ?", mustParseOpID(t, opID)).Update("new_path", videoTarget).Error)

			res, revErr := history.NewReverter(fs, repo).RevertBatch(t.Context(), "pending-softlink-foreign")
			require.NoError(t, revErr)
			require.Equal(t, 1, res.Succeeded)
			tc.check(t, videoTarget)
		})
	}
}

// faultPostLinkSuccessorFS replants the link destination inside the link→lstat
// window: the first lstat the verified composite runs AFTER the hard link
// landed (the install exists at the destination name) evicts it and plants a
// foreign successor — a deterministic stand-in for another writer renaming the
// fresh install aside and replanting the name at exactly the post-link proof
// boundary. Pre-link lookups of the still-absent destination pass through
// untouched (classification, no-clobber classification, busy-marker arming).
func TestDeferredHardLinkPostLinkSuccessorRetainedNotAdopted(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "hardlink-postlink-successor")
	dest := filepath.Join(root, "library")
	payload := []byte("foreign successor — another writer's bytes, retained intact")
	target := ""
	armed := false
	fired := false
	faultFS := &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			if armed && !fired && target != "" && filepath.Clean(name) == filepath.Clean(target) {
				if _, err := base.Stat(name); err == nil {
					fired = true
					if rmErr := base.Remove(name); rmErr == nil {
						_ = afero.WriteFile(base, name, payload, 0o644)
					}
				}
			}
			if lst, ok := base.(afero.Lstater); ok {
				return lst.LstatIfPossible(name)
			}
			info, err := base.Stat(name)
			return info, false, err
		},
	}
	real := organizer.NewOrganizer(faultFS, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	fault := &pr260PublicationFaultOrganizer{Organizer: real, preExecute: func(plan *organizer.OrganizePlan) {
		if filepath.Clean(plan.SourcePath) == filepath.Clean(source) {
			target = plan.TargetPath
			armed = true
		}
	}}
	orch := &applyOrchImpl{fs: faultFS, organizer: fault}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "hardlink-postlink-successor"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Organize.LinkMode = organizer.LinkModeHard
	cmd.Download = false

	stage, _, publishErr := verifiedStagePublish(t, orch, real, faultFS, root, source, dest, match, cmd)
	defer stage.cleanup()

	require.Error(t, publishErr)
	require.ErrorIs(t, publishErr, fsutil.ErrPublishCompleted, "the doubt class stays — this operation's own bytes may still stand under another name")
	require.ErrorIs(t, publishErr, fsutil.ErrTakeAsideForeign, "the typed admission refusal rides the surface error")
	require.ErrorIs(t, publishErr, fsutil.ErrPublishSuccessorUnproven, "the explicitly-unproven successor class distinguishes this from a proven install")
	require.True(t, fired, "the successor genuinely replanted the destination inside the link→lstat window")
	require.NotEmpty(t, target, "the deferred video plan carried a real target")
	got, readErr := afero.ReadFile(base, target)
	require.NoError(t, readErr, "rollback must NOT UnlinkVerified the successor: its identity was never recorded as this batch's installed output")
	assert.Equal(t, "foreign successor — another writer's bytes, retained intact", string(got), "the successor is retained byte-intact")
	assert.False(t, stage.sourceCleanupArmed, "the link lane never arms the rename inverse")
	got, readErr = afero.ReadFile(base, source)
	require.NoError(t, readErr)
	assert.Equal(t, "video", string(got), "the admitted source is never consumed by a link install")
	assertNoVacResidue(t, base, filepath.Dir(source))
	for _, kept := range []string{subtitle, multipart, unrelated} {
		exists, serr := afero.Exists(base, kept)
		require.NoError(t, serr)
		assert.True(t, exists, kept)
	}
}

func TestPR260ArtifactStagingPreconditionsRetainAllInputs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*ApplyCmd, string)
		want   string
	}{
		{"missing destination", func(c *ApplyCmd, _ string) { c.DestPath = "" }, "requires a destination path"},
		{"missing source", func(c *ApplyCmd, _ string) { c.Match.Path = "" }, "requires a source path"},
		{"nonregular source", func(c *ApplyCmd, source string) { c.Match.Path = filepath.Dir(source) }, "non-regular source"},
		{"missing source file", func(c *ApplyCmd, source string) { c.Match.Path = source + ".missing" }, "artifact staging source"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, tc.name)
			dest := filepath.Join(root, "published")
			cmd := ApplyCmd{Movie: &models.Movie{ContentID: "PR260-" + tc.name}, PublicationFence: pr260FailureArtifactFencer{}, Match: match, DestPath: dest, Organize: OrganizeOptions{MoveFiles: true}}
			tc.change(&cmd, source)
			stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
			require.ErrorContains(t, err, tc.want)
			require.Nil(t, stage)
			pr260AssertNoFinals(t, fs, dest)
			pr260AssertRetained(t, fs, source, subtitle, multipart, unrelated)
			pr260AssertStageGone(t, fs, root)
		})
	}
}

func TestPR260ArtifactStageRejectsEscapedResultWithoutPublishing(t *testing.T) {
	fs, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "escaped-result")
	dest := filepath.Join(root, "published")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "PR260-escaped-result"}, match, dest)
	stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	state := &applyPipelineState{organizeResult: nil}
	_, err = stage.finalPath(filepath.Join(root, "outside.nfo"))
	require.ErrorContains(t, err, "escapes staging area")
	state.nfoPath = filepath.Join(root, "outside.nfo")
	err = stage.publish(context.Background(), &applyOrchImpl{fs: fs}, state, nil)
	require.ErrorContains(t, err, "escapes staging area")
	pr260AssertNoFinals(t, fs, dest)
	pr260AssertRetained(t, fs, source, subtitle, multipart, unrelated)
}

const primarySuccessorPayload = "foreign successor — external writer's video bytes, never adopted"

// codex P1 (PR #276, finding PRRT_kwDORn9KaM6p3Dq1) — "bind primary
// observation to the published object". The deferred primary publish hands
// back the object it installed; a foreign writer replacing the video
// destination after execute released its lock must NOT be adopted as this
// batch's install, or a later failing leg's rollback deletes the successor.
func TestDeferredPrimaryCopyPostUnlockSuccessorRetainedNotAdopted(t *testing.T) {
	base, root, source, subtitle, _, _, match := pr260FencedFiles(t, "primary-copy-successor")
	dest := filepath.Join(root, "library")
	real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	videoDst := ""
	fault := &pr260PublicationFaultOrganizer{Organizer: real,
		afterExecute: func(plan *organizer.OrganizePlan, result *organizer.OrganizeResult) {
			if filepath.Clean(plan.SourcePath) != filepath.Clean(source) || result.InstalledIdentity == nil {
				return
			}
			videoDst = plan.TargetPath
			// The intruder: same name, different inode and bytes.
			require.NoError(t, base.Remove(videoDst))
			require.NoError(t, afero.WriteFile(base, videoDst, []byte(primarySuccessorPayload), 0o644))
			// The later failing leg is injected through the delete-reconcile fault
			// below: removing a sidecar destination would now be refused at the
			// fail-closed observation itself (codex P1, PRRT_kwDORn9KaM6qJY2i),
			// aborting before the primary decision this case pins.
		},
	}
	orch := &applyOrchImpl{fs: base, organizer: fault, revertLog: &completeCallFaultLog{deleteReconcileErr: errors.New("injected delete reconcile failure")}}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "primary-copy-successor"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Organize.LinkMode = organizer.LinkModeNone
	cmd.Download = false

	stage, _, publishErr := verifiedStagePublish(t, orch, real, base, root, source, dest, match, cmd)
	defer stage.cleanup()

	require.NotEmpty(t, videoDst, "the primary copy installed and the swap landed in the observation window")
	require.Error(t, publishErr, "the late sidecar leg fails the apply, running compensation")
	require.ErrorContains(t, publishErr, "reconcile copy-installed delete intents", "the injected late leg fails the apply after the primary refusal")
	got, readErr := afero.ReadFile(base, videoDst)
	require.NoError(t, readErr, "rollback must never unlink the successor: the bound observation never adopted it")
	assert.Equal(t, primarySuccessorPayload, string(got), "the successor is retained byte-intact")
	got, readErr = afero.ReadFile(base, source)
	require.NoError(t, readErr)
	assert.Equal(t, "video", string(got), "copy mode never consumes the admitted source")
	got, readErr = afero.ReadFile(base, subtitle)
	require.NoError(t, readErr)
	assert.Equal(t, "subtitle", string(got), "copy mode retains the admitted sidecar source")
}

// Mirror of the copied-sidecar coverage test: when the PRIMARY bound
// observation refuses with something other than the typed successor class,
// the apply propagates it wrapped as "bind deferred primary install" rather
// than swallowing an unexpected failure.
func TestDeferredPrimaryBoundObserveGenericErrorWraps(t *testing.T) {
	base, root, source, _, _, _, match := pr260FencedFiles(t, "primary-bound-observe-wrap")
	dest := filepath.Join(root, "library")
	real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: real}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "primary-bound-observe-wrap"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Download = false

	old := observeBoundPrimaryPublish
	t.Cleanup(func() { observeBoundPrimaryPublish = old })
	observeBoundPrimaryPublish = func(*downloader.ReplacementBatch, string, *fsutil.BoundInstallIdentity) error {
		return errBoundObserveInjected
	}

	stage, _, publishErr := verifiedStagePublish(t, orch, real, base, root, source, dest, match, cmd)
	defer stage.cleanup()

	require.Error(t, publishErr)
	assert.ErrorIs(t, publishErr, errBoundObserveInjected, "the injected refusal unwraps through the wrap")
	assert.Contains(t, publishErr.Error(), "bind deferred primary install")
}

// codex P1 (PR #276, finding PRRT_kwDORn9KaM6p6mdQ) — the refusal must not be
// re-adopted by the unconditional primary confirmation: with no later failing
// leg the apply commits, the successor stays byte-intact, and the leg is left
// UNINSTALLED instead of confirmed against the intruder's name.
func TestDeferredPrimarySuccessorRefusalSkipsConfirmation(t *testing.T) {
	base, root, source, _, _, _, match := pr260FencedFiles(t, "primary-refused-confirm")
	dest := filepath.Join(root, "library")
	real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	videoDst := ""
	fault := &pr260PublicationFaultOrganizer{Organizer: real,
		afterExecute: func(plan *organizer.OrganizePlan, result *organizer.OrganizeResult) {
			if filepath.Clean(plan.SourcePath) != filepath.Clean(source) || result.InstalledIdentity == nil {
				return
			}
			videoDst = plan.TargetPath
			require.NoError(t, base.Remove(videoDst))
			require.NoError(t, afero.WriteFile(base, videoDst, []byte(primarySuccessorPayload), 0o644))
		},
	}
	orch := &applyOrchImpl{fs: base, organizer: fault}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "primary-refused-confirm"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.Organize.LinkMode = organizer.LinkModeNone
	cmd.Download = false

	stage, _, publishErr := verifiedStagePublish(t, orch, real, base, root, source, dest, match, cmd)
	defer stage.cleanup()

	require.NotEmpty(t, videoDst, "the primary install ran and the swap landed in the observation window")
	require.NoError(t, publishErr, "the refusal is nonfatal — the apply commits")
	got, readErr := afero.ReadFile(base, videoDst)
	require.NoError(t, readErr)
	assert.Equal(t, primarySuccessorPayload, string(got), "the occupant is retained and never confirmed as this apply's install")
}

// codex P1 (PR #276, finding PRRT_kwDORn9KaM6p_JGh) — in deferred MOVE mode a
// refused primary must not graduate into the durable move ledger: the pending
// intent is retracted and the row settles WITHOUT the move, so a later revert
// can never relocate the foreign successor onto the now-vacant source path.
func TestDeferredMoveSuccessorRefusalRetractsMoveIntent(t *testing.T) {
	base, root, source, _, _, _, match := pr260FencedFiles(t, "primary-move-refused")
	dest := filepath.Join(root, "library")
	db, _ := pr260ArtifactDB(t)
	movie := pr260FencedMovie(t, db, "primary-move-refused", "")
	org := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
	ledger := &completeCallFaultLog{}
	videoDst := ""
	orch := &applyOrchImpl{fs: base, organizer: &pr260PublicationFaultOrganizer{Organizer: org,
		afterExecute: func(plan *organizer.OrganizePlan, result *organizer.OrganizeResult) {
			if filepath.Clean(plan.SourcePath) != filepath.Clean(source) || result.InstalledIdentity == nil {
				return
			}
			videoDst = plan.TargetPath
			require.NoError(t, base.Remove(videoDst))
			require.NoError(t, afero.WriteFile(base, videoDst, []byte(primarySuccessorPayload), 0o644))
		},
	}, revertLog: ledger}
	cmd := pr260ArtifactFailureCommand(&movie, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.Download = false

	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	stagedPlan, planErr := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, MoveFiles: true, OperationMode: stage.original.OperationMode})
	require.NoError(t, planErr)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stagedPlan.TargetPath, FolderPath: stagedPlan.TargetDir}}

	require.NoError(t, stage.publish(context.Background(), orch, state, nil))

	require.NotEmpty(t, videoDst, "the move ran and the swap landed in the observation window")
	got, readErr := afero.ReadFile(base, videoDst)
	require.NoError(t, readErr)
	assert.Equal(t, primarySuccessorPayload, string(got), "the successor is retained byte-intact")
	for _, mv := range ledger.keepCaptured {
		assert.NotEqual(t, videoDst, mv.NewPath, "the refused primary's move intent was retracted")
	}
	require.NotNil(t, ledger.completed, "the row still settles")
	require.NotNil(t, ledger.completed.OrganizeResult)
	assert.Empty(t, ledger.completed.OrganizeResult.NewPath, "the row records no moved primary for the foreign successor")
	assert.False(t, ledger.completed.OrganizeResult.Moved)
}

type pr260PublicationFaultOrganizer struct {
	*organizer.Organizer
	planCalls       int
	failPlanAt      int
	failExecute     bool
	noResult        bool
	missingSource   bool
	emptyFolder     bool
	changeGuardPath bool
	preExecute      func(*organizer.OrganizePlan)
	afterExecute    func(*organizer.OrganizePlan, *organizer.OrganizeResult)
}

func (o *pr260PublicationFaultOrganizer) PlanOrganize(ctx context.Context, cmd organizer.OrganizeCmd) (*organizer.OrganizePlan, error) {
	o.planCalls++
	if o.planCalls == o.failPlanAt {
		return nil, errors.New("publication plan denied")
	}
	plan, err := o.Organizer.PlanOrganize(ctx, cmd)
	if err == nil && o.changeGuardPath && o.planCalls == 2 {
		plan.TargetPath += ".changed"
	}
	return plan, err
}
func (o *pr260PublicationFaultOrganizer) PlanSourceExists(p *organizer.OrganizePlan) bool {
	if o.missingSource {
		return false
	}
	return o.Organizer.PlanSourceExists(p)
}
func (o *pr260PublicationFaultOrganizer) ExecuteOrganizePlan(p *organizer.OrganizePlan, move bool, link organizer.LinkMode) (*organizer.OrganizeResult, error) {
	if o.failExecute {
		return nil, errors.New("final execution denied")
	}
	if o.noResult {
		return nil, nil
	}
	if o.preExecute != nil {
		o.preExecute(p)
	}
	result, err := o.Organizer.ExecuteOrganizePlan(p, move, link)
	if result != nil && o.afterExecute != nil {
		o.afterExecute(p, result)
	}
	if result != nil && o.emptyFolder {
		result.FolderPath = ""
	}
	return result, err
}

func TestPR260PublicationUsesNewPathWhenFinalFolderIsEmpty(t *testing.T) {
	db, _ := pr260ArtifactDB(t)
	movie := pr260FencedMovie(t, db, "empty-final-folder", "")
	fs, root, source, _, _, _, match := pr260FencedFiles(t, "empty-final-folder")
	dest := filepath.Join(root, "library")
	real := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	fault := &pr260PublicationFaultOrganizer{Organizer: real, emptyFolder: true}
	orch := &applyOrchImpl{fs: fs, organizer: fault}
	cmd := pr260ArtifactFailureCommand(&movie, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.PublicationFence = pr260FencedCounter(t, db)
	stage, staged, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	// Organize mode defers the video: the execute steps plan against the staged
	// (virtual) paths and publication replans against the real source. Mirror
	// the pipeline's plan-only step here.
	plan, planErr := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: staged.Match, Movie: staged.Movie, DestDir: staged.DestPath, MoveFiles: true, OperationMode: staged.OperationMode})
	require.NoError(t, planErr)
	stagedResult := &organizer.OrganizeResult{NewPath: plan.TargetPath, FolderPath: plan.TargetDir}
	nfoPath := filepath.Join(stagedResult.FolderPath, "movie.nfo")
	require.NoError(t, fs.MkdirAll(stagedResult.FolderPath, 0o755))
	require.NoError(t, afero.WriteFile(fs, nfoPath, []byte("metadata"), 0o644))
	state := &applyPipelineState{organizeResult: stagedResult, nfoPath: nfoPath}

	require.NoError(t, stage.publish(context.Background(), orch, state, nil))
	require.Empty(t, state.organizeResult.FolderPath)
	finalDir := filepath.Dir(state.organizeResult.NewPath)
	require.Equal(t, filepath.Join(finalDir, "movie.nfo"), state.nfoPath)
	require.FileExists(t, state.organizeResult.NewPath)
	require.FileExists(t, state.nfoPath)
	_, err = fs.Stat(source)
	require.Error(t, err)
}

func TestPR260PublicationClaimPlanAndExecutionFaults(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		failPlanAt                           int
		failExecute, noResult, missingSource bool
		want                                 string
		claim                                bool
	}{
		{name: "plan before claim", failPlanAt: 1, want: "plan artifact duplicate claim"},
		{name: "replan after claim", failPlanAt: 2, want: "replan artifact publication", claim: true},
		{name: "missing staged source", missingSource: true, want: "staged source disappeared", claim: true},
		{name: "final execution", failExecute: true, want: "final execution denied", claim: true},
		{name: "nil final result", noResult: true, want: "returned no result", claim: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := pr260ArtifactDB(t)
			movie := pr260FencedMovie(t, db, "claim-"+tc.name, "")
			fs, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "claim-"+tc.name)
			dest := filepath.Join(root, "library")
			real := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "shared", FileFormat: "shared", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
			fault := &pr260PublicationFaultOrganizer{Organizer: real, failPlanAt: tc.failPlanAt, failExecute: tc.failExecute, noResult: tc.noResult, missingSource: tc.missingSource}
			orch := &applyOrchImpl{fs: fs, organizer: fault}
			tracker := organizer.NewDuplicateTracker(false)
			cmd := pr260ArtifactFailureCommand(&movie, match, dest)
			cmd.Download = false
			cmd.Organize.Skip = false
			cmd.Organize.MoveFiles = true
			cmd.Organize.ForceUpdate = true
			cmd.Organize.DuplicateTracker = tracker
			cmd.PublicationFence = pr260FencedCounter(t, db)
			stage, staged, err := orch.prepareArtifact(context.Background(), cmd)
			if !tc.claim {
				require.ErrorContains(t, err, tc.want)
				require.Nil(t, stage)
			} else {
				require.NoError(t, err)
				require.NotNil(t, stage)
				require.Nil(t, staged.Organize.DuplicateTracker, "only original command owns the claim")
				require.NotNil(t, stage.duplicatePlan)
				target := stage.duplicatePlan.TargetPath
				state := &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: stage.stagedSource}}
				err = stage.publish(context.Background(), orch, state, nil)
				require.ErrorContains(t, err, tc.want)
				other := filepath.Join(root, "incoming", "other.mp4")
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				done := make(chan bool, 1)
				go func() { _, duplicate := tracker.ObserveClaim(ctx, other, target, true); done <- duplicate }()
				select {
				case duplicate := <-done:
					require.False(t, duplicate, "failed publication must release claim")
				case <-ctx.Done():
					t.Fatal("claim waiter blocked")
				}
				tracker.ReleaseClaim(other, target)
				exists, e := afero.DirExists(fs, stage.root)
				require.NoError(t, e)
				require.True(t, exists, "fault leaves owned stage for cleanup")
				stage.cleanup()
			}
			pr260AssertRetained(t, fs, source, subtitle, multipart, unrelated)
			pr260AssertNoFinals(t, fs, dest)
			pr260AssertStageGone(t, fs, root)
		})
	}
}

func TestPR260PublicationDuplicateResolvedClaimBranches(t *testing.T) {
	for _, tc := range []struct {
		name  string
		force bool
		want  string
	}{{"force update resolves duplicate", true, ""}, {"without force update conflicts", false, "conflicts detected"}} {
		t.Run(tc.name, func(t *testing.T) {
			base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "duplicate-"+tc.name)
			dest := filepath.Join(root, "library")
			movie := &models.Movie{ContentID: "pr260-duplicate", ID: "PR260-DUPLICATE"}
			orch := pr260RealApply(base, movie, organizer.MediaFormatConfig{}, nil, false)
			plan, err := orch.organizer.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: movie, DestDir: dest, MoveFiles: true, ForceUpdate: tc.force})
			require.NoError(t, err)
			tracker := organizer.NewDuplicateTracker(false)
			winner := filepath.Join(root, "incoming", "winner.mp4")
			_, duplicated := tracker.ObserveClaim(context.Background(), winner, plan.TargetPath, true)
			require.False(t, duplicated)
			tracker.SettleClaim(winner, plan.TargetPath)
			cmd := pr260ArtifactFailureCommand(movie, match, dest)
			cmd.Download = false
			cmd.Organize.Skip = false
			cmd.Organize.MoveFiles = true
			cmd.Organize.ForceUpdate = tc.force
			cmd.Organize.DuplicateTracker = tracker
			stage, _, err := orch.prepareArtifact(context.Background(), cmd)
			require.Nil(t, stage, "duplicate may not allocate a stage")
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
			_, duplicate := tracker.ObserveClaim(context.Background(), source, plan.TargetPath, true)
			require.True(t, duplicate, "resolved winner must retain its completed destination claim")
			pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
			pr260AssertNoFinals(t, base, dest)
			pr260AssertStageGone(t, base, root)
		})
	}
}

type pr260PublishFinalFS struct {
	afero.Fs
	op, path string
}

func (f *pr260PublishFinalFS) Remove(name string) error {
	if f.op == "remove" && name == f.path {
		return errors.New("original cleanup denied")
	}
	return f.Fs.Remove(name)
}
func (f *pr260PublishFinalFS) Stat(name string) (os.FileInfo, error) {
	if f.op == "stat" && name == f.path {
		return nil, errors.New("sidecar inspection denied")
	}
	return f.Fs.Stat(name)
}
func (f *pr260PublishFinalFS) Rename(old, new string) error {
	if f.op == "rename" && old == f.path {
		return errors.New("sidecar rename denied")
	}
	return f.Fs.Rename(old, new)
}

func (f *pr260PublishFinalFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if f.op == "write" && name == f.path && flag&(os.O_WRONLY|os.O_CREATE) != 0 {
		return nil, errors.New("sidecar target write denied")
	}
	return f.Fs.OpenFile(name, flag, perm)
}

func TestFencedPublicationWithBusyMarkerReleaseFailure(t *testing.T) {
	for _, format := range []struct{ file, folder string }{{"movie", "movie"}, {"movie.dlbusy", "movie"}, {"movie", "movie.dlbusy"}, {"movie", "movie.dlbusy.takeover-123-abcd"}, {"MOVIE.DLBUSY", "movie"}} {
		for _, lateFailure := range []bool{false, true} {
			t.Run(format.file+"/"+format.folder+"/"+map[bool]string{false: "publish", true: "compensate"}[lateFailure], func(t *testing.T) {
				ctx := context.Background()
				base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "busy-reservations")
				dest := filepath.Join(root, "library")
				failReads := map[string]int{}
				fs := &hookLstaterFS{
					hookFS: hookFS{
						Fs: base,
						onOpen: func(path string) (afero.File, error) {
							path = filepath.Clean(path)
							if failReads[path] > 0 {
								failReads[path]--
								return nil, os.ErrPermission
							}
							return base.Open(path)
						},
					},
				}
				real := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: format.folder, FileFormat: format.file, RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
				orch := &applyOrchImpl{fs: fs, organizer: real}
				cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "busy-reservations"}, match, dest)
				cmd.Organize.Skip = false
				cmd.Organize.MoveFiles = true
				cmd.Download = false
				if lateFailure {
					cmd.PublicationFence = staleFinalizeFencer{}
				}
				stage, _, err := orch.prepareArtifact(ctx, cmd)
				require.NoError(t, err)
				defer stage.cleanup()
				plan, err := real.PlanOrganize(ctx, organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(source)}, Movie: stage.original.Movie, DestDir: stage.root, MoveFiles: true, OperationMode: stage.original.OperationMode})
				require.NoError(t, err)
				require.NoError(t, base.MkdirAll(plan.TargetDir, 0o700))
				fanart, nfo := filepath.Join(plan.TargetDir, "fanart.jpg"), filepath.Join(plan.TargetDir, format.file+".nfo")
				require.NoError(t, afero.WriteFile(base, fanart, []byte("artwork"), 0o600))
				require.NoError(t, afero.WriteFile(base, nfo, []byte("metadata"), 0o600))
				failReads[fsutil.ReplacementBusyPath(fanart)] = 1
				release, err := fsutil.AcquireReplacementBusy(fs, fanart)
				require.NoError(t, err)
				release()
				finalDir := filepath.Join(dest, format.folder)
				if lateFailure {
					for _, name := range []string{format.file + ".mp4", format.file + ".nfo", "fanart.jpg"} {
						failReads[fsutil.ReplacementBusyPath(filepath.Join(finalDir, name))] = 1
					}
				}
				state := &applyPipelineState{operationID: "busy-operation", organizeResult: &organizer.OrganizeResult{NewPath: plan.TargetPath, FolderPath: plan.TargetDir}, downloadPaths: []string{fanart}, nfoPath: nfo}
				publishErr := stage.publish(ctx, orch, state, nil)
				if lateFailure {
					require.ErrorIs(t, publishErr, database.ErrApplyPublicationStale)
					require.NotErrorIs(t, publishErr, fsutil.ErrReplacementBusy)
					pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
					files, err := afero.ReadDir(base, finalDir)
					require.NoError(t, err)
					require.Empty(t, files)
				} else {
					require.NoError(t, publishErr)
					for name, payload := range map[string]string{format.file + ".mp4": "video", format.file + ".nfo": "metadata", "fanart.jpg": "artwork"} {
						actual, err := afero.ReadFile(base, filepath.Join(finalDir, name))
						require.NoError(t, err)
						require.Equal(t, payload, string(actual))
						_, err = base.Stat(fsutil.ReplacementBusyPath(filepath.Join(finalDir, name)))
						require.True(t, os.IsNotExist(err))
					}
				}
			})
		}
	}
}

func TestResidentPrimaryCaseAliasRepeatAndUndo(t *testing.T) {
	for _, native := range []bool{false, true} {
		for _, move := range []bool{false, true} {
			for _, subtitle := range []bool{false, true} {
				t.Run(fmt.Sprintf("native=%v/move=%v/subtitle=%v", native, move, subtitle), func(t *testing.T) {
					if native && runtime.GOOS != "windows" {
						t.Skip("native case-insensitive Windows filesystem counterpart; portable folding runs everywhere")
					}
					root := t.TempDir()
					var fs afero.Fs = afero.NewOsFs()
					if !native {
						fs = &stagedCaseFoldFS{Fs: fs, root: root}
					}
					library := filepath.Join(root, "library")
					dir := filepath.Join(library, "abc-123")
					source := filepath.Join(dir, "abc-123.mp4")
					sub := filepath.Join(dir, "abc-123.en.srt")
					part := filepath.Join(dir, "abc-123-cd2.mp4")
					target := filepath.Join(library, "ABC-123", "ABC-123.mp4")
					subTarget := filepath.Join(library, "ABC-123", "ABC-123.eng.srt")
					require.NoError(t, fs.MkdirAll(dir, 0755))
					require.NoError(t, afero.WriteFile(fs, source, []byte("resident video"), 0644))
					require.NoError(t, afero.WriteFile(fs, part, []byte("resident multipart"), 0644))
					partInfo, err := fs.Stat(part)
					require.NoError(t, err)
					if subtitle {
						require.NoError(t, afero.WriteFile(fs, sub, []byte("resident subtitle"), 0644))
					}
					original, err := fs.Stat(source)
					require.NoError(t, err)
					targetInfo, err := fs.Stat(target)
					require.NoError(t, err)
					require.True(t, os.SameFile(original, targetInfo), "fixture requires actual native file identity shared by both names")
					db, _ := pr260ArtifactDB(t)
					repo := database.NewBatchFileOperationRepository(db)
					movie := models.Movie{ID: "ABC-123", ContentID: "resident-case-alias"}
					engine := template.NewEngine()
					org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, engine, nil)
					orch := newApplyOrchestrator(fs, org, nil, nil, ApplyConfig{}, engine, NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "resident-alias", fs, nil, nil), nil, nil)
					cmd := ApplyCmd{Movie: &movie, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4", MovieID: movie.ID}, DestPath: library, Organize: OrganizeOptions{MoveFiles: move}, OperationMode: operationmode.OperationModeOrganize, PublicationFence: postPublishFence{movie: &movie}}
					for attempt := 0; attempt < 2; attempt++ {
						result, err := orch.Execute(context.Background(), cmd)
						require.NoError(t, err)
						require.NotNil(t, result.OrganizeResult)
						require.False(t, result.OrganizeResult.Moved, "resident primary must not be claimed as installed")
						info, e := fs.Stat(source)
						require.NoError(t, e)
						require.True(t, os.SameFile(original, info))
						currentPart, partErr := fs.Stat(part)
						require.NoError(t, partErr)
						require.True(t, os.SameFile(partInfo, currentPart))
						got, e := afero.ReadFile(fs, target)
						require.NoError(t, e)
						require.Equal(t, "resident video", string(got))
						ledger := p3Ledger(t, repo, result.OperationID)
						require.True(t, ledger.PrimaryResident)
						require.Empty(t, ledger.Replacements)
						require.Empty(t, ledger.PlannedDeletes)
						for _, p := range ledger.Delete {
							require.NotEqual(t, filepath.Clean(target), filepath.Clean(p), "resident primary cannot be a delete")
						}
						for _, mv := range ledger.MoveBack {
							require.NotEqual(t, filepath.Clean(target), filepath.Clean(mv.NewPath), "resident primary cannot be an inverse move")
						}
						if subtitle {
							body, e := afero.ReadFile(fs, subTarget)
							require.NoError(t, e)
							require.Equal(t, "resident subtitle", string(body))
						}
						entries, e := afero.ReadDir(fs, dir)
						require.NoError(t, e)
						for _, entry := range entries {
							require.False(t, stagedBusyReservation(entry.Name()), "busy marker leaked")
						}
					}
					reverted, err := history.NewReverter(fs, repo).RevertBatch(context.Background(), "resident-alias")
					require.NoError(t, err)
					require.Zero(t, reverted.Failed)
					require.Equal(t, 2, reverted.Succeeded)
					got, err := afero.ReadFile(fs, source)
					require.NoError(t, err)
					require.Equal(t, "resident video", string(got))
					info, err := fs.Stat(source)
					require.NoError(t, err)
					require.True(t, os.SameFile(original, info))
					currentPart, partErr := fs.Stat(part)
					require.NoError(t, partErr)
					require.True(t, os.SameFile(partInfo, currentPart))
					if subtitle {
						got, err := afero.ReadFile(fs, sub)
						require.NoError(t, err)
						require.Equal(t, "resident subtitle", string(got))
					}
				})
			}
		}
	}
}

type residentAliasLateExecutor struct {
	*organizer.Organizer
	before func()
}

func (o *residentAliasLateExecutor) ExecuteOrganizePlan(plan *organizer.OrganizePlan, move bool, link organizer.LinkMode) (*organizer.OrganizeResult, error) {
	if o.before != nil {
		fn := o.before
		o.before = nil
		fn()
	}
	return o.Organizer.ExecuteOrganizePlan(plan, move, link)
}

func TestResidentPrimaryAliasLateTargetSubstitution(t *testing.T) {
	for _, move := range []bool{false, true} {
		for _, kind := range []string{"removed", "foreign", "symlink"} {
			t.Run(fmt.Sprintf("move=%v/%s", move, kind), func(t *testing.T) {
				fs := afero.NewOsFs()
				root := t.TempDir()
				library := filepath.Join(root, "library")
				source := filepath.Join(root, "source.mp4")
				target := filepath.Join(library, "ABC-123", "ABC-123.mp4")
				require.NoError(t, fs.MkdirAll(filepath.Dir(target), 0755))
				require.NoError(t, afero.WriteFile(fs, source, []byte("resident source"), 0644))
				if err := os.Link(source, target); err != nil {
					t.Skipf("hardlink fixture unsupported: %v", err)
				}
				original, err := fs.Stat(source)
				require.NoError(t, err)
				db, _ := pr260ArtifactDB(t)
				repo := database.NewBatchFileOperationRepository(db)
				movie := models.Movie{ID: "ABC-123", ContentID: "resident-late-alias"}
				engine := template.NewEngine()
				org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, engine, nil)
				foreign := filepath.Join(root, "foreign.mp4")
				require.NoError(t, afero.WriteFile(fs, foreign, []byte("foreign bytes"), 0644))
				var substituted os.FileInfo
				if kind == "symlink" {
					probe := filepath.Join(root, "symlink-probe")
					if err := os.Symlink(foreign, probe); err != nil {
						t.Skipf("symlink fixture unsupported: %v", err)
					}
					require.NoError(t, os.Remove(probe))
				}
				late := &residentAliasLateExecutor{Organizer: org, before: func() {
					require.NoError(t, fs.Remove(target))
					switch kind {
					case "foreign":
						require.NoError(t, afero.WriteFile(fs, target, []byte("foreign target"), 0644))
					case "symlink":
						require.NoError(t, os.Symlink(foreign, target))
					}
					substituted, _ = os.Lstat(target)
				}}
				orch := newApplyOrchestrator(fs, late, nil, nil, ApplyConfig{}, engine, NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "resident-late", fs, nil, nil), nil, nil)
				cmd := ApplyCmd{Movie: &movie, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4", MovieID: movie.ID}, DestPath: library, Organize: OrganizeOptions{MoveFiles: move}, OperationMode: operationmode.OperationModeOrganize, PublicationFence: postPublishFence{movie: &movie}}
				result, err := orch.Execute(context.Background(), cmd)
				require.Error(t, err, "a frozen resident may not turn into an unjournaled install")
				require.NotNil(t, result)
				ledger := p3Ledger(t, repo, result.OperationID)
				require.Empty(t, ledger.Replacements)
				require.Empty(t, ledger.MoveBack)
				require.Empty(t, ledger.Delete)
				require.Empty(t, ledger.PlannedDeletes)
				body, e := afero.ReadFile(fs, source)
				require.NoError(t, e)
				require.Equal(t, "resident source", string(body))
				info, e := fs.Stat(source)
				require.NoError(t, e)
				require.True(t, os.SameFile(original, info))
				if kind == "removed" {
					_, e = os.Lstat(target)
					require.True(t, os.IsNotExist(e))
				} else {
					info, e = os.Lstat(target)
					require.NoError(t, e)
					require.True(t, os.SameFile(substituted, info))
					body, e = afero.ReadFile(fs, target)
					require.NoError(t, e)
					want := "foreign target"
					if kind == "symlink" {
						want = "foreign bytes"
					}
					require.Equal(t, want, string(body))
				}
			})
		}
	}
}

// Admission drift between preparation and publication cannot authorize an alias
// even if the target still holds the originally admitted object.
func TestResidentPrimaryAliasAdmissionDrift(t *testing.T) {
	env := setupCopyIntentE2E(t, "resident-drift")
	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, false, organizer.LinkModeNone, false, false)
	plan, err := env.org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest})
	require.NoError(t, err)
	require.NoError(t, env.fs.MkdirAll(filepath.Dir(plan.TargetPath), 0755))
	require.NoError(t, os.Link(env.source, plan.TargetPath))
	stage, _, err := env.orch.prepareArtifact(t.Context(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	require.NoError(t, env.fs.Rename(env.source, env.source+".saved"))
	require.NoError(t, afero.WriteFile(env.fs, env.source, []byte("foreign source"), 0644))
	state := &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: stage.stagedSource, FolderPath: filepath.Dir(stage.stagedSource)}}
	require.ErrorIs(t, stage.publish(t.Context(), env.orch, state, nil), errArtifactSourceChanged)
}

func newResidentConfirmationFaultFS(base afero.Fs) (afero.Fs, *string, *bool) {
	target := ""
	armed := false
	return &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		onLstat: func(path string) (os.FileInfo, bool, error) {
			if armed && path == target {
				armed = false
				return nil, true, os.ErrPermission
			}
			return base.(afero.Lstater).LstatIfPossible(path)
		},
	}, &target, &armed
}

// The adjacent nonresident path must retain its fallible confirmation gate.
func TestResidentPrimaryNonresidentConfirmFailure(t *testing.T) {
	env := setupCopyIntentE2E(t, "resident-nonresident-confirm")
	fs, targetPtr, armedPtr := newResidentConfirmationFaultFS(env.fs)
	env.orch.fs = fs
	env.orch.organizer = organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	original := observeBoundPrimaryPublish
	t.Cleanup(func() { observeBoundPrimaryPublish = original })
	observeBoundPrimaryPublish = func(batch *downloader.ReplacementBatch, target string, id *fsutil.BoundInstallIdentity) error {
		err := original(batch, target, id)
		*targetPtr = target
		*armedPtr = true
		return err
	}
	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, false, organizer.LinkModeNone, false, false)
	_, err := env.orch.Execute(t.Context(), cmd)
	require.ErrorContains(t, err, "inspect staged publication result")
	require.False(t, *armedPtr, "confirmation exercised injected refusal")
}

// Simulate losing every completion after the durable pre-execution checkpoint.
type residentCheckpointOnlyLog struct {
	RevertLog
	calls    int
	terminal *ApplyResult
}

func (l *residentCheckpointOnlyLog) Complete(ctx context.Context, id OperationID, result *ApplyResult) error {
	if result != nil && result.PublicationFinalized {
		l.terminal = result
	}
	l.calls++
	if l.calls > 1 || result.OrganizeResult == nil || !result.OrganizeResult.PrimaryResident || result.OrganizeResult.NewPath != "" || len(result.OrganizeResult.Subtitles) != 0 {
		return nil
	}
	return l.RevertLog.Complete(ctx, id, result)
}

func TestPreviewMissingFilesystemReportsConfigurationError(t *testing.T) {
	// The zero-value orchestrator must reject planning rather than panic when
	// neither a filesystem nor a custom strategy resolver was configured.
	orch := &previewOrchImpl{}
	result, err := orch.Execute(t.Context(), PreviewCmd{Movie: &models.Movie{ID: "ABC-001"}})
	require.ErrorContains(t, err, "filesystem not configured")
	require.Nil(t, result)
}

func TestArtifactRehomeLeavesDeferredSiblingUntouched(t *testing.T) {
	fs := afero.NewMemMapFs()
	const source = "/source/movie-pt2.mp4"
	const staged = "/stage/movie-pt2.mp4"
	require.NoError(t, afero.WriteFile(fs, source, []byte("original multipart bytes"), 0o600))
	// Even if a foreign file occupies its staging name, a deferred sibling has
	// no staged payload to rename or publish through the sidecar lane.
	require.NoError(t, afero.WriteFile(fs, staged, []byte("foreign staged occupant"), 0o600))
	stage := &artifactStage{fs: fs, stagedSource: "/stage/movie.mp4", original: ApplyCmd{Organize: OrganizeOptions{LinkMode: organizer.LinkModeNone}}, siblings: []artifactSibling{{sourcePath: source, stagedPath: staged, deferred: true}}}
	require.NoError(t, stage.rehomeRemainingSiblings("/stage/renamed.mp4", nil))
	for path, want := range map[string]string{source: "original multipart bytes", staged: "foreign staged occupant"} {
		got, err := afero.ReadFile(fs, path)
		require.NoError(t, err)
		require.Equal(t, want, string(got))
	}
	exists, err := afero.Exists(fs, "/stage/renamed-pt2.mp4")
	require.NoError(t, err)
	require.False(t, exists)
}

func TestArtifactInstallTreeExcludesExplicitVideoPath(t *testing.T) {
	fs := afero.NewMemMapFs()
	const video = "/stage/movie.mp4"
	require.NoError(t, afero.WriteFile(fs, video, []byte("staged video"), 0o600))
	stage := &artifactStage{fs: fs, root: "/stage", finalRoot: "/published"}
	journalCalls := 0
	preserved, err := stage.installTree(video, "", nil, "", "", func([]models.DeleteEntry) error { journalCalls++; return nil })
	require.NoError(t, err)
	require.False(t, preserved)
	require.Zero(t, journalCalls, "excluded video must not acquire a delete intent")
	got, err := afero.ReadFile(fs, video)
	require.NoError(t, err)
	require.Equal(t, "staged video", string(got))
	exists, err := afero.Exists(fs, "/published/movie.mp4")
	require.NoError(t, err)
	require.False(t, exists)
}

func TestDeferredSoftPrimaryPostUnlockSuccessorRetained(t *testing.T) {
	for _, kind := range []string{"regular", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			base, root, source, subtitle, _, _, match := pr260FencedFiles(t, "soft-primary-"+kind)
			probe := filepath.Join(root, "symlink-probe")
			if err := os.Symlink(source, probe); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			require.NoError(t, base.Remove(probe))
			dest := filepath.Join(root, "library")
			real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), nil)
			foreignTarget := filepath.Join(root, "foreign-target")
			require.NoError(t, afero.WriteFile(base, foreignTarget, []byte(primarySuccessorPayload), 0o600))
			videoDst := ""
			fault := &pr260PublicationFaultOrganizer{Organizer: real, afterExecute: func(plan *organizer.OrganizePlan, result *organizer.OrganizeResult) {
				if filepath.Clean(plan.SourcePath) != filepath.Clean(source) || !result.Moved {
					return
				}
				videoDst = plan.TargetPath
				require.NoError(t, base.Remove(videoDst))
				if kind == "symlink" {
					require.NoError(t, os.Symlink(foreignTarget, videoDst))
				} else {
					require.NoError(t, afero.WriteFile(base, videoDst, []byte(primarySuccessorPayload), 0o600))
				}

			}}
			orch := &applyOrchImpl{fs: base, organizer: fault, revertLog: &completeCallFaultLog{deleteReconcileErr: errors.New("injected delete reconcile failure")}}
			cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "soft-primary-" + kind}, match, dest)
			cmd.Organize.Skip = false
			cmd.Organize.MoveFiles = false
			cmd.Organize.LinkMode = organizer.LinkModeSoft
			cmd.Download = false
			stage, _, publishErr := verifiedStagePublish(t, orch, real, base, root, source, dest, match, cmd)
			defer stage.cleanup()
			require.NotEmpty(t, videoDst)
			require.ErrorContains(t, publishErr, "reconcile copy-installed delete intents")
			payload, err := afero.ReadFile(base, videoDst)
			require.NoError(t, err)
			require.Equal(t, primarySuccessorPayload, string(payload))
			if kind == "symlink" {
				target, err := os.Readlink(videoDst)
				require.NoError(t, err)
				require.Equal(t, foreignTarget, target)
			}
			payload, err = afero.ReadFile(base, source)
			require.NoError(t, err)
			require.Equal(t, "video", string(payload))
			payload, err = afero.ReadFile(base, subtitle)
			require.NoError(t, err)
			require.Equal(t, "subtitle", string(payload))
		})
	}
}

func TestStationaryPrimaryMoveUndo(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeOrganize, operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, secondary := range []bool{false, true} {
			for _, terminal := range []string{"complete", "failed", "checkpoint only"} {
				for _, mutation := range []string{"none", "missing", "foreign", "symlink"} {
					t.Run(fmt.Sprintf("%s/secondary=%v/%s/%s", mode, secondary, terminal, mutation), func(t *testing.T) {
						fs := afero.NewOsFs()
						root := t.TempDir()
						library := filepath.Join(root, "library")
						dir := filepath.Join(library, "ABC-123")
						source := filepath.Join(dir, "ABC-123.mp4")
						require.NoError(t, fs.MkdirAll(dir, 0755))
						require.NoError(t, afero.WriteFile(fs, source, []byte("primary"), 0644))
						before, err := fs.Stat(source)
						require.NoError(t, err)
						sub := filepath.Join(dir, "ABC-123.en.srt")
						part := filepath.Join(dir, "ABC-123-cd2.mp4")
						if secondary {
							require.NoError(t, afero.WriteFile(fs, sub, []byte("subtitle"), 0644))
							require.NoError(t, afero.WriteFile(fs, part, []byte("part"), 0644))
						}
						db, path := pr260ArtifactDB(t)
						repo := database.NewBatchFileOperationRepository(db)
						movie := models.Movie{ID: "ABC-123", ContentID: "stationary"}
						engine := template.NewEngine()
						mt, err := matcher.NewMatcher(&matcher.Config{})
						require.NoError(t, err)
						org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: mode}, engine, mt)
						orch := newApplyOrchestrator(fs, org, nil, nil, ApplyConfig{}, engine, NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "stationary", fs, nil, nil), nil, nil)
						cmd := ApplyCmd{Movie: &movie, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4", MovieID: movie.ID}, DestPath: library, Organize: OrganizeOptions{MoveFiles: true}, OperationMode: mode, PublicationFence: postPublishFence{movie: &movie}}
						var terminalResults []*ApplyResult
						for attempt := 0; attempt < 2; attempt++ {
							if terminal == "checkpoint only" {
								orch.revertLog = &residentCheckpointOnlyLog{RevertLog: NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "stationary", fs, nil, nil)}
							}
							result, err := orch.Execute(context.Background(), cmd)
							require.NoError(t, err)
							require.True(t, result.OrganizeResult.PrimaryResident)
							require.False(t, result.OrganizeResult.Moved)
							if terminal == "failed" {
								seedFailedHistoryStatus(t, repo, result.OperationID)
							}
							ledger := p3Ledger(t, repo, result.OperationID)
							if terminal == "checkpoint only" {
								require.True(t, ledger.PublicationPending)
								captured := orch.revertLog.(*residentCheckpointOnlyLog).terminal
								require.NotNil(t, captured, "capture the successful terminal completion that the fixture withheld")
								require.True(t, captured.PublicationFinalized)
								require.Equal(t, result.OperationID, captured.OperationID)
								require.Empty(t, captured.FailedStep)
								terminalResults = append(terminalResults, captured)
							} else {
								require.False(t, ledger.PublicationPending)
							}
							require.True(t, ledger.PrimaryResident)
							require.Empty(t, ledger.MoveBack)
							require.Empty(t, ledger.Delete)
							require.Empty(t, ledger.PlannedDeletes)
							require.Empty(t, ledger.Replacements)
							if secondary {
								body, e := afero.ReadFile(fs, sub)
								require.NoError(t, e)
								require.Equal(t, "subtitle", string(body))
								_, e = fs.Stat(filepath.Join(dir, "ABC-123.eng.srt"))
								require.True(t, os.IsNotExist(e))
								body, e = afero.ReadFile(fs, part)
								require.NoError(t, e)
								require.Equal(t, "part", string(body))
							}
						}
						switch mutation {
						case "missing":
							require.NoError(t, fs.Remove(source))
						case "foreign":
							require.NoError(t, fs.Rename(source, source+".saved"))
							require.NoError(t, afero.WriteFile(fs, source, []byte("foreign"), 0644))
						case "symlink":
							require.NoError(t, fs.Rename(source, source+".saved"))
							if err := os.Symlink(source+".saved", source); err != nil {
								t.Skipf("symlink unavailable: %v", err)
							}
						}
						// Recovery reads durable SQLite state through a fresh connection.
						recovered, e := database.New(&database.Config{Type: "sqlite", DSN: path, LogLevel: "error"})
						require.NoError(t, e)
						defer recovered.Close()
						recoveredRepo := database.NewBatchFileOperationRepository(recovered)
						if terminal == "checkpoint only" {
							untouched := &publicationNoMutationFS{Fs: fs}
							heldReverter := history.NewReverter(untouched, recoveredRepo)
							for retry := 0; retry < 2; retry++ {
								held, err := heldReverter.RevertBatch(context.Background(), "stationary")
								require.NoError(t, err)
								require.Equal(t, 2, held.Failed)
								require.Zero(t, held.Succeeded)
								require.Zero(t, held.Skipped)
								require.Zero(t, untouched.writes, "checkpoint-only Undo must not touch any endpoint")
								for _, outcome := range held.Outcomes {
									require.Contains(t, outcome.Error, "publication reconciliation is pending")
								}
								rows, err := recoveredRepo.FindByBatchJobID(context.Background(), "stationary")
								require.NoError(t, err)
								require.Len(t, rows, 2)
								for _, row := range rows {
									require.Equal(t, models.RevertStatusApplied, row.RevertStatus, "refusal preserves the held status")
									ledger, err := models.ParseGeneratedFiles(row.GeneratedFiles)
									require.NoError(t, err)
									require.True(t, ledger.PublicationPending)
								}
							}
							// Retry the original successful terminal writes that the fixture
							// withheld. Do not infer ownership from the mutated endpoints or
							// clear the hold directly; Complete commits it with its journal.
							log := NewDBRevertLog(recoveredRepo, NewRevertLogConfig(true, nil), "stationary", fs, nil, nil)
							for _, captured := range terminalResults {
								require.NoError(t, log.Complete(context.Background(), captured.OperationID, captured))
								require.False(t, p3Ledger(t, recoveredRepo, captured.OperationID).PublicationPending)
							}
						}
						reverter := history.NewReverter(fs, recoveredRepo)
						undo, e := reverter.RevertBatch(context.Background(), "stationary")
						require.NoError(t, e)
						require.Zero(t, undo.Failed, "%+v", undo.Outcomes)
						require.Equal(t, 2, undo.Succeeded)
						_, e = reverter.RevertBatch(context.Background(), "stationary")
						require.ErrorContains(t, e, "batch already reverted")
						switch mutation {
						case "missing":
							_, e = fs.Stat(source)
							require.True(t, os.IsNotExist(e))
						case "foreign":
							body, e := afero.ReadFile(fs, source)
							require.NoError(t, e)
							require.Equal(t, "foreign", string(body))
						case "symlink":
							info, e := os.Lstat(source)
							require.NoError(t, e)
							require.NotZero(t, info.Mode()&os.ModeSymlink)
						default:
							info, e := fs.Stat(source)
							require.NoError(t, e)
							require.True(t, os.SameFile(before, info))
						}
						if secondary {
							body, e := afero.ReadFile(fs, sub)
							require.NoError(t, e)
							require.Equal(t, "subtitle", string(body))
							body, e = afero.ReadFile(fs, part)
							require.NoError(t, e)
							require.Equal(t, "part", string(body))
						}
					})
				}
			}
		}
	}
}

func TestStationaryPrimaryOwnershipControls(t *testing.T) {
	for _, kind := range []string{"fresh move", "directory move", "legacy ledger", "late foreign", "late missing", "late symlink", "checkpoint failure", "cancelled"} {
		t.Run(kind, func(t *testing.T) {
			env := setupCopyIntentE2E(t, "stationary-control")
			mode := operationmode.OperationModeOrganize
			if kind == "directory move" {
				require.NoError(t, env.fs.Remove(env.multipart))
				require.NoError(t, env.fs.Remove(env.unrelated))
				mode = operationmode.OperationModeInPlace
			}
			mt, err := matcher.NewMatcher(&matcher.Config{})
			require.NoError(t, err)
			org := organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: mode}, template.NewEngine(), mt)
			cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), mode, false, true, organizer.LinkModeNone, false, false)
			cmd.Organize.ForceUpdate = false
			if kind != "fresh move" {
				// Exact filename; only the directory-move control retains an incoming folder.
				dir := filepath.Join(env.dest, env.movie.ID)
				if kind == "directory move" {
					dir = filepath.Dir(env.source)
				}
				source := filepath.Join(dir, env.movie.ID+".mp4")
				require.NoError(t, env.fs.MkdirAll(dir, 0755))
				require.NoError(t, env.fs.Rename(env.source, source))
				env.source = source
				cmd.Match.Path = source
				cmd.Match.Name = filepath.Base(source)
			}
			env.orch.organizer = org
			if kind == "late foreign" || kind == "late missing" || kind == "late symlink" {
				env.orch.organizer = &residentAliasLateExecutor{Organizer: org, before: func() {
					require.NoError(t, env.fs.Rename(env.source, env.source+".saved"))
					if kind == "late foreign" {
						require.NoError(t, afero.WriteFile(env.fs, env.source, []byte("foreign"), 0644))
					}
					if kind == "late symlink" {
						if e := os.Symlink(env.source+".saved", env.source); e != nil {
							t.Skipf("symlink unavailable: %v", e)
						}
					}
				}}
			}
			ctx := context.Background()
			if kind == "cancelled" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			if kind == "checkpoint failure" {
				env.orch.revertLog = &completeCallFaultLog{RevertLog: env.orch.revertLog, failAt: 1}
			}
			before, err := env.fs.Stat(env.source)
			require.NoError(t, err)
			// Windows path-derived FileInfo loads its file ID lazily in SameFile.
			// Pin the admitted object now, before the late-execute hook vacates or
			// replaces its pathname; comparing that stale FileInfo would reopen
			// the successor instead of identifying the preserved original.
			beforeDev, beforeIno, beforeKnown := fsutil.BoundObjectIdentity(env.fs, env.source, before)
			require.True(t, beforeKnown, "real filesystem fixture requires eager native identity")
			beforeBody, err := afero.ReadFile(env.fs, env.source)
			require.NoError(t, err)
			result, err := env.orch.Execute(ctx, cmd)
			if kind == "cancelled" || kind == "checkpoint failure" {
				require.Error(t, err)
				info, e := env.fs.Stat(env.source)
				require.NoError(t, e)
				require.True(t, os.SameFile(before, info))
				return
			}
			if kind == "late foreign" || kind == "late missing" || kind == "late symlink" {
				require.Error(t, err)
				require.NotNil(t, result)
				saved := env.source + ".saved"
				info, e := env.fs.Stat(saved)
				require.NoError(t, e)
				afterDev, afterIno, afterKnown := fsutil.BoundObjectIdentity(env.fs, saved, info)
				require.True(t, afterKnown, "preserved original requires eager native identity")
				require.Equal(t, beforeDev, afterDev)
				require.Equal(t, beforeIno, afterIno)
				savedBody, e := afero.ReadFile(env.fs, saved)
				require.NoError(t, e)
				require.Equal(t, beforeBody, savedBody)
				ledger := p3Ledger(t, env.repo, result.OperationID)
				require.Empty(t, ledger.MoveBack)
				require.Empty(t, ledger.Delete)
				require.Empty(t, ledger.Replacements)
				if kind == "late foreign" {
					body, e := afero.ReadFile(env.fs, env.source)
					require.NoError(t, e)
					require.Equal(t, "foreign", string(body))
				}
				if kind == "late missing" {
					_, e := env.fs.Stat(env.source)
					require.True(t, os.IsNotExist(e))
				}
				if kind == "late symlink" {
					info, e := os.Lstat(env.source)
					require.NoError(t, e)
					require.NotZero(t, info.Mode()&os.ModeSymlink)
				}
				return
			}
			require.NoError(t, err)
			if kind == "legacy ledger" {
				// No automatic migration can infer ownership for a pre-marker row.
				require.NoError(t, env.db.Model(&models.BatchFileOperation{}).Where("id = ?", result.OperationID).Updates(map[string]interface{}{"generated_files": "", "new_path": env.source}).Error)
			} else {
				require.False(t, result.OrganizeResult.PrimaryResident)
				require.False(t, p3Ledger(t, env.repo, result.OperationID).PrimaryResident)
			}
			undo, e := history.NewReverter(env.fs, env.repo).RevertBatch(context.Background(), "stationary-control")
			require.NoError(t, e)
			if kind == "legacy ledger" {
				require.Equal(t, 1, undo.Failed)
			} else {
				require.Zero(t, undo.Failed, "%+v", undo.Outcomes)
				require.Equal(t, 1, undo.Succeeded)
			}
			info, e := env.fs.Stat(env.source)
			require.NoError(t, e)
			require.True(t, os.SameFile(before, info))
		})
	}
}
