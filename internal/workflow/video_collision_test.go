package workflow

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/javinizer/javinizer-go/internal/videocollision"
)

func issue277Command(t *testing.T, env *copyIntentE2EEnv, move bool) (ApplyCmd, *organizer.OrganizePlan) {
	t.Helper()
	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, move, organizer.LinkModeNone, false, false)
	cmd.Organize.ForceUpdate = false
	cmd.Organize.VideoCollisionPolicy = videocollision.Fail
	cmd.Organize.VideoCollisionScope = env.jobID
	plan, err := env.org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest, MoveFiles: move, OperationMode: operationmode.OperationModeOrganize})
	require.NoError(t, err)
	return cmd, plan
}

func issue277Decision(t *testing.T, env *copyIntentE2EEnv, cmd ApplyCmd, plan *organizer.OrganizePlan) videocollision.Decision {
	t.Helper()
	collision, err := inspectVideoCollision(t.Context(), env.fs, env.source, plan.TargetPath, videoReviewScope(env.jobID, env.movie.RenderGeneration, cmd.Organize.VideoCollisionGeneration, plan))
	require.NoError(t, err)
	require.NotNil(t, collision)
	return videocollision.Decision{Source: env.source, Destination: plan.TargetPath, Policy: videocollision.Replace, ReviewToken: collision.ReviewToken}
}

func TestIssue277ReviewedVideoLifecycle(t *testing.T) {
	for _, move := range []bool{false, true} {
		for _, body := range []string{"foreign video", "video"} {
			for _, policy := range []videocollision.Policy{videocollision.Fail, videocollision.Skip, videocollision.Replace} {
				t.Run(string(policy)+"/"+body+map[bool]string{true: "/move", false: "/copy"}[move], func(t *testing.T) {
					env := setupCopyIntentE2E(t, "issue277")
					cmd, plan := issue277Command(t, env, move)
					require.NoError(t, os.MkdirAll(filepath.Dir(plan.TargetPath), 0755))
					require.NoError(t, os.WriteFile(plan.TargetPath, []byte(body), 0644))
					before, err := os.Stat(plan.TargetPath)
					require.NoError(t, err)
					cmd.Organize.VideoCollisionPolicy = policy
					if policy == videocollision.Replace {
						cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: issue277Decision(t, env, cmd, plan)}
					}
					result, err := env.orch.Execute(t.Context(), cmd)
					if policy == videocollision.Fail {
						require.Error(t, err)
						require.True(t, result.PrePublication)
					} else {
						require.NoError(t, err)
					}
					if policy != videocollision.Replace {
						after, err := os.Stat(plan.TargetPath)
						require.NoError(t, err)
						require.True(t, os.SameFile(before, after))
						got, err := os.ReadFile(plan.TargetPath)
						require.NoError(t, err)
						require.Equal(t, body, string(got))
						require.FileExists(t, env.source)
						if policy == videocollision.Skip {
							require.Equal(t, "skipped", result.VideoOutcome)
							require.Empty(t, result.OperationID)
							require.Empty(t, result.DownloadPaths)
							require.Empty(t, result.NFOPath)
						}
						return
					}
					got, err := os.ReadFile(plan.TargetPath)
					require.NoError(t, err)
					require.Equal(t, "video", string(got))
					if move {
						require.NoFileExists(t, env.source)
					} else {
						require.FileExists(t, env.source)
					}
					ledger := p3Ledger(t, env.repo, result.OperationID)
					require.NotEmpty(t, ledger.Replacements)
					reverted, err := history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
					require.NoError(t, err)
					require.Equal(t, 1, reverted.Succeeded)
					got, err = os.ReadFile(plan.TargetPath)
					require.NoError(t, err)
					require.Equal(t, body, string(got))
					got, err = os.ReadFile(env.source)
					require.NoError(t, err)
					require.Equal(t, "video", string(got))
				})
			}
		}
	}
}

func TestIssue277ReviewRefusesDriftAndUnsafeTargets(t *testing.T) {
	for _, change := range []string{"forged", "target-swap", "same-inode-rewrite", "source-rewrite", "vanished", "late-swap", "no-recorder", "directory", "symlink", "multipart", "cancel"} {
		t.Run(change, func(t *testing.T) {
			env := setupCopyIntentE2E(t, "issue277-drift")
			cmd, plan := issue277Command(t, env, true)
			require.NoError(t, os.MkdirAll(filepath.Dir(plan.TargetPath), 0755))
			require.NoError(t, os.WriteFile(plan.TargetPath, []byte("foreign video"), 0644))
			decision := issue277Decision(t, env, cmd, plan)
			cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: decision}
			ctx := t.Context()
			switch change {
			case "forged":
				decision.ReviewToken += "x"
				cmd.Organize.VideoCollisionDecisions[env.source] = decision
			case "target-swap":
				require.NoError(t, os.Rename(plan.TargetPath, plan.TargetPath+".old"))
				require.NoError(t, os.WriteFile(plan.TargetPath, []byte("foreign video"), 0644))
			case "same-inode-rewrite":
				info, err := os.Stat(plan.TargetPath)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(plan.TargetPath, []byte("changed video"), 0644))
				require.NoError(t, os.Chtimes(plan.TargetPath, info.ModTime(), info.ModTime()))
			case "source-rewrite":
				require.NoError(t, os.WriteFile(env.source, []byte("other"), 0644))
			case "vanished":
				require.NoError(t, os.Remove(plan.TargetPath))
			case "late-swap":
				env.orch.artifactPrepared = func() {
					require.NoError(t, os.Rename(plan.TargetPath, plan.TargetPath+".old"))
					require.NoError(t, os.WriteFile(plan.TargetPath, []byte("late claimant"), 0644))
				}
			case "no-recorder":
				env.orch.revertLog = nil
			case "directory":
				require.NoError(t, os.Remove(plan.TargetPath))
				require.NoError(t, os.Mkdir(plan.TargetPath, 0755))
			case "symlink":
				require.NoError(t, os.Remove(plan.TargetPath))
				if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), plan.TargetPath); err != nil {
					t.Skipf("symlink creation unavailable: %v", err)
				}
			case "multipart":
				target := filepath.Join(filepath.Dir(plan.TargetPath), stagedArtifactSiblingName(filepath.Base(env.source), filepath.Base(plan.TargetPath), filepath.Base(env.multipart)))
				require.NoError(t, os.WriteFile(target, []byte("foreign part"), 0644))
			case "cancel":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				env.orch.artifactPrepared = cancel
			}
			_, err := env.orch.Execute(ctx, cmd)
			require.Error(t, err)
			require.FileExists(t, env.source)
			if change == "late-swap" {
				got, err := os.ReadFile(plan.TargetPath)
				require.NoError(t, err)
				require.Equal(t, "late claimant", string(got))
			}
		})
	}
}

func TestIssue277HardlinkIsResidentNotCollision(t *testing.T) {
	env := setupCopyIntentE2E(t, "issue277-hardlink")
	cmd, plan := issue277Command(t, env, true)
	require.NoError(t, os.MkdirAll(filepath.Dir(plan.TargetPath), 0755))
	if err := os.Link(env.source, plan.TargetPath); err != nil {
		t.Skipf("hardlink unavailable: %v", err)
	}
	result, err := env.orch.Execute(t.Context(), cmd)
	require.NoError(t, err)
	require.True(t, result.OrganizeResult.PrimaryResident)
	require.FileExists(t, env.source)
}

func newCountingLstatFS(base afero.Fs) (afero.Fs, *atomic.Int64, *atomic.Int64) {
	var opens atomic.Int64
	var reads atomic.Int64
	return &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			onOpen: func(name string) (afero.File, error) {
				opens.Add(1)
				f, err := base.Open(name)
				if err != nil {
					return nil, err
				}
				return &hookFile{
					File: f,
					onRead: func(p []byte) (int, error) {
						reads.Add(1)
						return f.Read(p)
					},
				}, nil
			},
		},
	}, &opens, &reads
}

func TestCaptureVideoReviewFileCached_HitsAndInvalidates(t *testing.T) {
	origMin := previewVideoDigestCacheMinSize
	previewVideoDigestCacheMinSize = 1
	previewVideoDigestCacheMu.Lock()
	clear(previewVideoDigestCache)
	previewVideoDigestCacheMu.Unlock()
	t.Cleanup(func() {
		previewVideoDigestCacheMinSize = origMin
		previewVideoDigestCacheMu.Lock()
		clear(previewVideoDigestCache)
		previewVideoDigestCacheMu.Unlock()
	})

	dir := t.TempDir()
	path := filepath.Join(dir, "video.mkv")
	require.NoError(t, os.WriteFile(path, []byte("initial-video-bytes"), 0o600))

	fs, opens, _ := newCountingLstatFS(afero.NewOsFs())

	first, err := captureVideoReviewFileCached(context.Background(), fs, path)
	require.NoError(t, err)
	require.NotEmpty(t, first.Digest)
	assert.Equal(t, int64(1), opens.Load())

	second, err := captureVideoReviewFileCached(context.Background(), fs, path)
	require.NoError(t, err)
	assert.Equal(t, first, second)
	assert.Equal(t, int64(1), opens.Load())

	require.NoError(t, os.WriteFile(path, []byte("updated-video-bytes-longer"), 0o600))
	later := time.Now().Add(2 * time.Second)
	require.NoError(t, os.Chtimes(path, later, later))

	third, err := captureVideoReviewFileCached(context.Background(), fs, path)
	require.NoError(t, err)
	assert.NotEqual(t, first.Digest, third.Digest)
	assert.Equal(t, int64(2), opens.Load())

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	other := filepath.Join(dir, "canceled.mkv")
	require.NoError(t, os.WriteFile(other, []byte("bytes"), 0o600))
	_, err = captureVideoReviewFileCached(canceledCtx, fs, other)
	require.ErrorIs(t, err, context.Canceled)

	previewVideoDigestCacheMu.Lock()
	for i := 0; i < previewVideoDigestCacheMaxEntries; i++ {
		previewVideoDigestCache[videoReviewDigestKey{path: path, size: int64(i + 1000)}] = "stub"
	}
	previewVideoDigestCacheMu.Unlock()
	evictPath := filepath.Join(dir, "evict.mkv")
	require.NoError(t, os.WriteFile(evictPath, []byte("evict-bytes"), 0o600))
	fourth, err := captureVideoReviewFileCached(context.Background(), fs, evictPath)
	require.NoError(t, err)
	assert.NotEmpty(t, fourth.Digest)
	previewVideoDigestCacheMu.Lock()
	assert.Equal(t, 1, len(previewVideoDigestCache))
	previewVideoDigestCacheMu.Unlock()
}

func TestInspectVideoCollisionWithoutTokenSkipsHashing(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mkv")
	dst := filepath.Join(dir, "dst.mkv")
	require.NoError(t, os.WriteFile(src, []byte("source-bytes"), 0o600))
	require.NoError(t, os.WriteFile(dst, []byte("dest-bytes"), 0o600))

	fs, _, reads := newCountingLstatFS(afero.NewOsFs())
	collision, err := inspectVideoCollisionWithToken(context.Background(), fs, src, dst, "scope", false)
	require.NoError(t, err)
	require.NotNil(t, collision)
	assert.Equal(t, videoCollisionKindFile, collision.Kind)
	assert.Empty(t, collision.ReviewToken)
	assert.Equal(t, int64(0), reads.Load())
}

type issue277OpaqueFs struct{ afero.Fs }

func TestIssue277UnprovenNoFollowCapabilityRefusesReplacement(t *testing.T) {
	env := setupCopyIntentE2E(t, "issue277-opaque")
	cmd, plan := issue277Command(t, env, true)
	require.NoError(t, os.MkdirAll(filepath.Dir(plan.TargetPath), 0755))
	require.NoError(t, os.WriteFile(plan.TargetPath, []byte("foreign"), 0644))
	cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: issue277Decision(t, env, cmd, plan)}
	env.orch.fs = &issue277OpaqueFs{Fs: env.fs}
	collision, err := inspectVideoCollision(t.Context(), env.orch.fs, env.source, plan.TargetPath, "opaque-review")
	require.NoError(t, err)
	require.NotNil(t, collision)
	require.Equal(t, "unknown", collision.Kind)
	require.Empty(t, collision.ReviewToken)
	_, err = env.orch.Execute(t.Context(), cmd)
	require.Error(t, err)
	require.FileExists(t, env.source)
	body, err := os.ReadFile(plan.TargetPath)
	require.NoError(t, err)
	require.Equal(t, "foreign", string(body))
}

func TestIssue277CancellationDuringSnapshotRemainsCancellation(t *testing.T) {
	env := setupCopyIntentE2E(t, "issue277-cancel-read")
	cmd, plan := issue277Command(t, env, true)
	require.NoError(t, os.MkdirAll(filepath.Dir(plan.TargetPath), 0755))
	require.NoError(t, os.WriteFile(plan.TargetPath, []byte("foreign"), 0644))
	cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: issue277Decision(t, env, cmd, plan)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	env.orch.fs = &hookLstaterFS{
		hookFS: hookFS{
			Fs: env.fs,
			onOpen: func(path string) (afero.File, error) {
				file, err := env.fs.Open(path)
				if err != nil {
					return nil, err
				}
				return &hookFile{
					File: file,
					onRead: func(data []byte) (int, error) {
						n, err := file.Read(data)
						cancel()
						return n, err
					},
				}, nil
			},
		},
	}
	_, err := env.orch.Execute(ctx, cmd)
	require.ErrorIs(t, err, context.Canceled)
	require.FileExists(t, env.source)
	body, err := os.ReadFile(plan.TargetPath)
	require.NoError(t, err)
	require.Equal(t, "foreign", string(body))
}

func TestIssue277SourceRewriteAtConsumption(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(map[bool]string{true: "move", false: "copy"}[move], func(t *testing.T) {
			env := setupCopyIntentE2E(t, "issue277-consume")
			cmd, plan := issue277Command(t, env, move)
			require.NoError(t, os.MkdirAll(filepath.Dir(plan.TargetPath), 0755))
			require.NoError(t, os.WriteFile(plan.TargetPath, []byte("reviewed video"), 0644))
			cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: issue277Decision(t, env, cmd, plan)}
			env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: env.org, preExecute: func(*organizer.OrganizePlan) {
				info, err := os.Stat(env.source)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(env.source, []byte("other"), 0644))
				require.NoError(t, os.Chtimes(env.source, info.ModTime(), info.ModTime()))
			}}
			_, err := env.orch.Execute(t.Context(), cmd)
			require.Error(t, err)
			var conflict *videocollision.ConflictError
			require.True(t, errors.As(err, &conflict), "%v", err)
			require.Equal(t, "VIDEO_COLLISION_STALE", conflict.Code)
			body, err := os.ReadFile(plan.TargetPath)
			require.NoError(t, err)
			require.Equal(t, "reviewed video", string(body))
			body, err = os.ReadFile(env.source)
			require.NoError(t, err)
			require.Equal(t, "other", string(body))
		})
	}
}

func TestIssue277ReviewedTargetCannotBecomeResident(t *testing.T) {
	env := setupCopyIntentE2E(t, "issue277-late-resident")
	cmd, plan := issue277Command(t, env, true)
	require.NoError(t, os.MkdirAll(filepath.Dir(plan.TargetPath), 0755))
	require.NoError(t, os.WriteFile(plan.TargetPath, []byte("reviewed video"), 0644))
	cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: issue277Decision(t, env, cmd, plan)}
	env.orch.artifactPrepared = func() {
		require.NoError(t, os.Rename(plan.TargetPath, plan.TargetPath+".reviewed"))
		require.NoError(t, os.Link(env.source, plan.TargetPath))
	}
	_, err := env.orch.Execute(t.Context(), cmd)
	require.Error(t, err)
	var conflict *videocollision.ConflictError
	require.True(t, errors.As(err, &conflict))
	require.Equal(t, "VIDEO_COLLISION_STALE", conflict.Code)
	require.FileExists(t, env.source)
	body, err := os.ReadFile(plan.TargetPath + ".reviewed")
	require.NoError(t, err)
	require.Equal(t, "reviewed video", string(body))
}

// Current-main integration probes. Never allow legacy force authority to
// expand typed collision decisions or reuse a receipt across jobs/applies.
func TestIssue277CurrentMainAuthorizationBoundaries(t *testing.T) {
	for _, mode := range []string{"cross-job", "apply-generation", "force-with-fail", "force-with-unsigned-replace", "force-with-skip"} {
		t.Run(mode, func(t *testing.T) {
			env := setupCopyIntentE2E(t, "issue277-integration")
			cmd, plan := issue277Command(t, env, true)
			require.NoError(t, os.MkdirAll(filepath.Dir(plan.TargetPath), 0755))
			require.NoError(t, os.WriteFile(plan.TargetPath, []byte("keep destination"), 0600))
			decision := issue277Decision(t, env, cmd, plan)
			switch mode {
			case "cross-job":
				cmd.Organize.VideoCollisionScope += "-other"
			case "apply-generation":
				cmd.Organize.VideoCollisionGeneration++
			case "force-with-fail":
				cmd.Organize.ForceUpdate = true
				decision.Policy = videocollision.Fail
			case "force-with-unsigned-replace":
				cmd.Organize.ForceUpdate = true
				decision.ReviewToken = ""
			case "force-with-skip":
				cmd.Organize.ForceUpdate = true
				decision.Policy = videocollision.Skip
			}
			cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: decision}
			result, err := env.orch.Execute(t.Context(), cmd)
			if mode == "force-with-skip" {
				require.NoError(t, err)
				require.Equal(t, "skipped", result.VideoOutcome)
			} else {
				require.Error(t, err)
			}
			source, err := os.ReadFile(env.source)
			require.NoError(t, err)
			require.Equal(t, "video", string(source))
			destination, err := os.ReadFile(plan.TargetPath)
			require.NoError(t, err)
			require.Equal(t, "keep destination", string(destination))
		})
	}
}

func TestIssue277ReplacementRollback(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(map[bool]string{true: "move", false: "copy"}[move], func(t *testing.T) {
			env := setupCopyIntentE2E(t, "issue277-rollback")
			cmd, plan := issue277Command(t, env, move)
			require.NoError(t, os.MkdirAll(filepath.Dir(plan.TargetPath), 0755))
			require.NoError(t, os.WriteFile(plan.TargetPath, []byte("displaced video"), 0644))
			before, err := os.Stat(plan.TargetPath)
			require.NoError(t, err)
			cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: issue277Decision(t, env, cmd, plan)}
			cmd.PublicationFence = postPublishFence{movie: &env.movie, err: os.ErrPermission}
			_, err = env.orch.Execute(t.Context(), cmd)
			require.ErrorIs(t, err, os.ErrPermission)
			body, err := os.ReadFile(plan.TargetPath)
			require.NoError(t, err)
			require.Equal(t, "displaced video", string(body))
			after, err := os.Stat(plan.TargetPath)
			require.NoError(t, err)
			require.True(t, os.SameFile(before, after))
			body, err = os.ReadFile(env.source)
			require.NoError(t, err)
			require.Equal(t, "video", string(body))
		})
	}
}

func TestIssue277LateArrivalAndAfterArmClaimant(t *testing.T) {
	for _, reviewed := range []bool{false, true} {
		t.Run(map[bool]string{true: "after-arm", false: "late-arrival"}[reviewed], func(t *testing.T) {
			env := setupCopyIntentE2E(t, "issue277-late")
			cmd, plan := issue277Command(t, env, true)
			require.NoError(t, os.MkdirAll(filepath.Dir(plan.TargetPath), 0755))
			plant := func() { require.NoError(t, os.WriteFile(plan.TargetPath, []byte("late claimant"), 0644)) }
			if reviewed {
				require.NoError(t, os.WriteFile(plan.TargetPath, []byte("reviewed video"), 0644))
				cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: issue277Decision(t, env, cmd, plan)}
				env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: env.org, preExecute: func(*organizer.OrganizePlan) { plant() }}
			} else {
				env.orch.artifactPrepared = plant
			}
			result, err := env.orch.Execute(t.Context(), cmd)
			require.Error(t, err)
			var conflict *videocollision.ConflictError
			require.True(t, errors.As(err, &conflict), "%v", err)
			require.Equal(t, map[bool]string{true: "VIDEO_COLLISION_STALE", false: "VIDEO_COLLISION_REFRESHED"}[reviewed], conflict.Code)
			body, err := os.ReadFile(plan.TargetPath)
			require.NoError(t, err)
			require.Equal(t, "late claimant", string(body))
			require.FileExists(t, env.source)
			if reviewed {
				require.NotEmpty(t, p3Ledger(t, env.repo, result.OperationID).Replacements)
			}
		})
	}
}

func TestIssue277SelectedSiblingNeverInheritsApply(t *testing.T) {
	env := setupCopyIntentE2E(t, "issue277-selected")
	cmd, plan := issue277Command(t, env, true)
	target := filepath.Join(filepath.Dir(plan.TargetPath), stagedArtifactSiblingName(filepath.Base(env.source), filepath.Base(plan.TargetPath), filepath.Base(env.multipart)))
	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0755))
	require.NoError(t, os.WriteFile(target, []byte("unowned part"), 0644))
	cmd.Organize.VideoCollisionSelectedSources = map[string]bool{env.source: true, env.multipart: true}
	cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.multipart: {Source: env.multipart, Destination: target, Policy: videocollision.Skip}}
	_, err := env.orch.Execute(t.Context(), cmd)
	require.NoError(t, err)
	require.FileExists(t, env.multipart)
	body, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "unowned part", string(body))
}

func TestIssue277NamingAndGenerationInvalidateReview(t *testing.T) {
	for _, change := range []string{"naming", "generation", "movie-identity", "destination", "skip-drift", "no-op-recorder"} {
		t.Run(change, func(t *testing.T) {
			env := setupCopyIntentE2E(t, "issue277-context")
			cmd, plan := issue277Command(t, env, false)
			require.NoError(t, os.MkdirAll(filepath.Dir(plan.TargetPath), 0755))
			require.NoError(t, os.WriteFile(plan.TargetPath, []byte("foreign"), 0644))
			decision := issue277Decision(t, env, cmd, plan)
			switch change {
			case "naming":
				env.orch.organizer = organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: "<ACTRESS>", FileFormat: "<ID>", RenameFile: true, MaxTitleLength: 99}, nil, nil)
			case "generation":
				env.movie.RenderGeneration++
			case "movie-identity":
				env.movie.ContentID = "different-content-with-same-generation"
			case "destination":
				cmd.DestPath = filepath.Join(env.dest, "different")
			case "skip-drift":
				decision.Policy = videocollision.Skip
				require.NoError(t, os.WriteFile(plan.TargetPath, []byte("changed"), 0644))
			case "no-op-recorder":
				env.orch.revertLog = noOpRevertLog{}
			}
			cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: decision}
			_, err := env.orch.Execute(t.Context(), cmd)
			require.Error(t, err)
			require.FileExists(t, env.source)
		})
	}
}

type collisionFaultFS struct {
	afero.Fs
	lstat func(string) (os.FileInfo, bool, error)
	open  func(string) (afero.File, error)
}

func (f *collisionFaultFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	if f.lstat != nil {
		return f.lstat(path)
	}
	return f.Fs.(afero.Lstater).LstatIfPossible(path)
}

func (f *collisionFaultFS) Open(path string) (afero.File, error) {
	if f.open != nil {
		return f.open(path)
	}
	return f.Fs.Open(path)
}

type collisionFaultFile struct {
	afero.File
	stat func() (os.FileInfo, error)
	read func([]byte) (int, error)
}

func (f *collisionFaultFile) Stat() (os.FileInfo, error) {
	if f.stat != nil {
		return f.stat()
	}
	return f.File.Stat()
}

func (f *collisionFaultFile) Read(p []byte) (int, error) {
	if f.read != nil {
		return f.read(p)
	}
	return f.File.Read(p)
}

func collisionFixture(t *testing.T) (afero.Fs, string, string) {
	t.Helper()
	fs := afero.NewOsFs()
	dir := t.TempDir()
	source, target := filepath.Join(dir, "ABC-123.mp4"), filepath.Join(dir, "target.mp4")
	require.NoError(t, afero.WriteFile(fs, source, []byte("source video"), 0600))
	require.NoError(t, afero.WriteFile(fs, target, []byte("foreign video"), 0600))
	return fs, source, target
}

func assertCollisionFilesUnchanged(t *testing.T, fs afero.Fs, source, target string) {
	t.Helper()
	for path, want := range map[string]string{source: "source video", target: "foreign video"} {
		body, err := afero.ReadFile(fs, path)
		require.NoError(t, err)
		require.Equal(t, want, string(body))
	}
}

func TestVideoReviewSnapshotFaults(t *testing.T) {
	for _, fault := range []string{"open", "stat", "opened-identity", "read", "final-lstat", "final-identity"} {
		t.Run(fault, func(t *testing.T) {
			base, source, target := collisionFixture(t)
			fs := &collisionFaultFS{Fs: base}
			want := error(os.ErrPermission)
			fs.open = func(path string) (afero.File, error) {
				if fault == "open" {
					return nil, os.ErrPermission
				}
				file, err := base.Open(path)
				if err != nil {
					return nil, err
				}
				wrapped := &collisionFaultFile{File: file}
				switch fault {
				case "stat":
					wrapped.stat = func() (os.FileInfo, error) { return nil, os.ErrPermission }
				case "opened-identity":
					want = errArtifactSourceChanged
					wrapped.stat = func() (os.FileInfo, error) { return base.Stat(target) }
				case "read":
					wrapped.read = func([]byte) (int, error) { return 0, os.ErrPermission }
				}
				return wrapped, nil
			}
			calls := 0
			fs.lstat = func(path string) (os.FileInfo, bool, error) {
				calls++
				if calls == 2 {
					if fault == "final-lstat" {
						return nil, true, os.ErrPermission
					}
					if fault == "final-identity" {
						want = errArtifactSourceChanged
						return base.(afero.Lstater).LstatIfPossible(target)
					}
				}
				return base.(afero.Lstater).LstatIfPossible(path)
			}
			_, err := captureVideoReviewFile(t.Context(), fs, source)
			require.ErrorIs(t, err, want)
			assertCollisionFilesUnchanged(t, base, source, target)
		})
	}
}

func TestVideoReviewTokenRejectsMalformedAndUnavailableKey(t *testing.T) {
	for _, token := range []string{strings.Repeat("x", 32769), "missing-separator", "!.signature", base64.RawURLEncoding.EncodeToString([]byte("not json")) + ".signature", base64.RawURLEncoding.EncodeToString([]byte("{}")) + ".forged"} {
		_, err := decodeVideoReview(token)
		require.Error(t, err)
	}
	old := artifactSweepSecretKey
	t.Cleanup(func() { artifactSweepSecretKey = old })
	artifactSweepSecretKey = func() ([]byte, error) { return nil, os.ErrPermission }
	_, err := signVideoReview(videoReviewReceipt{})
	require.ErrorIs(t, err, os.ErrPermission)
	_, err = decodeVideoReview(base64.RawURLEncoding.EncodeToString([]byte("{}")) + ".signature")
	require.ErrorIs(t, err, os.ErrPermission)
}

func TestInspectVideoCollisionFaults(t *testing.T) {
	for _, fault := range []string{"destination-lstat", "source-open", "destination-open", "weak-after-preflight", "key", "nonregular"} {
		t.Run(fault, func(t *testing.T) {
			base, source, target := collisionFixture(t)
			fs := &collisionFaultFS{Fs: base}
			old := artifactSweepSecretKey
			t.Cleanup(func() { artifactSweepSecretKey = old })
			if fault == "key" {
				artifactSweepSecretKey = func() ([]byte, error) { return nil, os.ErrPermission }
			}
			sourceLookups := 0
			fs.lstat = func(path string) (os.FileInfo, bool, error) {
				if path == target && fault == "destination-lstat" {
					return nil, true, os.ErrPermission
				}
				info, follow, err := base.(afero.Lstater).LstatIfPossible(path)
				if path == source {
					sourceLookups++
					if fault == "weak-after-preflight" && sourceLookups >= 4 && info != nil {
						info = weakIdentityInfo{info}
					}
				}
				if fault == "nonregular" && path == target && info != nil {
					info = symlinkModeInfo{info}
				}
				return info, follow, err
			}
			fs.open = func(path string) (afero.File, error) {
				if fault == "source-open" && path == source || fault == "destination-open" && path == target {
					return nil, os.ErrPermission
				}
				file, err := base.Open(path)
				if err != nil {
					return nil, err
				}
				if fault == "weak-after-preflight" && path == source {
					return &collisionFaultFile{File: file, stat: func() (os.FileInfo, error) { info, err := file.Stat(); return weakIdentityInfo{info}, err }}, nil
				}
				return file, nil
			}
			collision, err := inspectVideoCollision(t.Context(), fs, source, target, "scope")
			require.NotNil(t, collision)
			require.Empty(t, collision.ReviewToken)
			if fault == "weak-after-preflight" || fault == "nonregular" {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, os.ErrPermission)
			}
			assertCollisionFilesUnchanged(t, base, source, target)
		})
	}
}

func TestVerifyVideoReviewCancellationAndWeakIdentity(t *testing.T) {
	for _, point := range []string{"before", "source", "destination", "weak"} {
		t.Run(point, func(t *testing.T) {
			base, source, target := collisionFixture(t)
			fs := afero.Fs(base)
			if point == "weak" {
				fs = &weakIdentityProbeFs{Fs: base, path: source}
			}
			src, err := captureVideoReviewFile(t.Context(), fs, source)
			require.NoError(t, err)
			dst, err := captureVideoReviewFile(t.Context(), fs, target)
			require.NoError(t, err)
			token, err := signVideoReview(videoReviewReceipt{Scope: "scope", Source: source, Destination: target, SourceFile: src, DestinationFile: dst})
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if point == "before" {
				cancel()
			}
			faultFS := &collisionFaultFS{Fs: fs}
			faultFS.open = func(path string) (afero.File, error) {
				if point == "source" && path == source || point == "destination" && path == target {
					cancel()
					return nil, context.Canceled
				}
				return fs.Open(path)
			}
			decision := videocollision.Decision{Source: source, Destination: target, ReviewToken: token}
			err = verifyVideoReview(ctx, faultFS, decision, source, target, "scope", target)
			if point == "weak" {
				require.ErrorContains(t, err, "provable filesystem identities")
			} else {
				require.ErrorIs(t, err, context.Canceled)
			}
			assertCollisionFilesUnchanged(t, base, source, target)
		})
	}
}

func reviewedCollisionStage(t *testing.T) (*artifactStage, afero.Fs, string, string) {
	t.Helper()
	fs, source, target := collisionFixture(t)
	collision, err := inspectVideoCollision(t.Context(), fs, source, target, "scope")
	require.NoError(t, err)
	require.NotEmpty(t, collision.ReviewToken)
	stage := &artifactStage{fs: fs, sourcePath: source}
	stage.original.Organize.videoReviewTarget = target
	stage.original.Organize.videoReviewScope = "scope"
	stage.original.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{source: {Source: source, Destination: target, Policy: videocollision.Replace, ReviewToken: collision.ReviewToken}}
	return stage, fs, source, target
}

func TestReviewedPayloadFailsClosed(t *testing.T) {
	for _, fault := range []string{"invalid-token", "missing", "denied", "cancelled", "different-info", "different-bytes", "no-context"} {
		t.Run(fault, func(t *testing.T) {
			stage, base, source, target := reviewedCollisionStage(t)
			info, err := base.Stat(source)
			require.NoError(t, err)
			path := source
			switch fault {
			case "invalid-token":
				decision := stage.original.Organize.VideoCollisionDecisions[source]
				decision.ReviewToken = "invalid"
				stage.original.Organize.VideoCollisionDecisions[source] = decision
			case "missing":
				path += ".missing"
			case "denied":
				stage.fs = &collisionFaultFS{Fs: base, open: func(string) (afero.File, error) { return nil, os.ErrPermission }}
			case "cancelled":
				ctx, cancel := context.WithCancel(t.Context())
				stage.publishCtx = ctx
				stage.fs = &collisionFaultFS{Fs: base, open: func(string) (afero.File, error) { cancel(); return nil, context.Canceled }}
			case "different-info":
				info, err = base.Stat(target)
				require.NoError(t, err)
			case "different-bytes":
				path = target
			case "no-context":
			}
			err = stage.verifyReviewedPayload(path, info)
			if fault == "no-context" {
				require.NoError(t, err)
			} else if fault == "cancelled" {
				require.ErrorIs(t, err, context.Canceled)
			} else {
				var conflict *videocollision.ConflictError
				require.ErrorAs(t, err, &conflict)
				require.Equal(t, videoCollisionStaleCode, conflict.Code)
			}
			assertCollisionFilesUnchanged(t, base, source, target)
		})
	}
}

func TestRefreshedVideoCollisionPreservesPublicationFailure(t *testing.T) {
	for _, fault := range []string{"reviewed-inspect-error", "unreviewed-inspect-error", "unchanged", "unreviewed-new", "reviewed-missing", "unreviewed-missing"} {
		t.Run(fault, func(t *testing.T) {
			stage, base, source, target := reviewedCollisionStage(t)
			publicationErr := errors.New("publication refused")
			if strings.HasPrefix(fault, "unreviewed") {
				stage.original.Organize.VideoCollisionDecisions = nil
			}
			if strings.HasSuffix(fault, "inspect-error") {
				stage.fs = &collisionFaultFS{Fs: base, lstat: func(path string) (os.FileInfo, bool, error) {
					if path == target {
						return nil, true, os.ErrPermission
					}
					return base.(afero.Lstater).LstatIfPossible(path)
				}}
			}
			if strings.HasSuffix(fault, "missing") {
				require.NoError(t, base.Remove(target))
			}
			err := stage.refreshedVideoCollision(t.Context(), publicationErr)
			require.ErrorIs(t, err, publicationErr)
			var conflict *videocollision.ConflictError
			switch fault {
			case "reviewed-inspect-error", "reviewed-missing":
				require.ErrorAs(t, err, &conflict)
				require.Equal(t, videoCollisionStaleCode, conflict.Code)
			case "unreviewed-new":
				require.ErrorAs(t, err, &conflict)
				require.Equal(t, "VIDEO_COLLISION_REFRESHED", conflict.Code)
				require.NotEmpty(t, conflict.Collision.ReviewToken)
			default:
				require.False(t, errors.As(err, &conflict))
			}
			body, readErr := afero.ReadFile(base, source)
			require.NoError(t, readErr)
			require.Equal(t, "source video", string(body))
		})
	}
}

func TestReviewedVideoAtOriginalPathCannotBecomeResident(t *testing.T) {
	stage, base, source, target := reviewedCollisionStage(t)
	info, err := base.Stat(source)
	require.NoError(t, err)
	stage.sourceIdentity = captureArtifactSourceIdentity(base, source, info)
	resident, err := stage.stagedVideoResident(source, source, true)
	require.False(t, resident)
	var conflict *videocollision.ConflictError
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, videoCollisionStaleCode, conflict.Code)
	require.Equal(t, videoCollisionKindSameFile, conflict.Collision.Kind)
	after, err := base.Stat(source)
	require.NoError(t, err)
	require.True(t, os.SameFile(info, after))
	assertCollisionFilesUnchanged(t, base, source, target)
}

func TestVideoCollisionSkipDoesNotPrimeDestinationClaim(t *testing.T) {
	env := setupCopyIntentE2E(t, "issue277-skip-priming")
	cmd, plan := issue277Command(t, env, true)
	cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: {Source: env.source, Destination: plan.TargetPath, Policy: videocollision.Skip}}
	priming, err := env.orch.planDuplicatePriming(t.Context(), cmd)
	require.NoError(t, err)
	require.Empty(t, priming.SourcePath)
	require.Empty(t, priming.TargetPath)
	require.False(t, priming.WillMove)
	require.NoFileExists(t, plan.TargetPath)
	body, err := os.ReadFile(env.source)
	require.NoError(t, err)
	require.Equal(t, "video", string(body))
}

func TestStagedVideoResidentSiblingRequiresOwnAdmission(t *testing.T) {
	base, source, target := collisionFixture(t)
	stage := &artifactStage{fs: base, sourcePath: source}
	resident, err := stage.stagedVideoResident(target, source, false)
	require.NoError(t, err)
	require.False(t, resident)
	assertCollisionFilesUnchanged(t, base, source, target)
}

func TestVideoCollisionCannotReviewDirectoryOrWeakIdentity(t *testing.T) {
	for _, mode := range []string{"directory", "weak-identity"} {
		t.Run(mode, func(t *testing.T) {
			base, source, target := collisionFixture(t)
			fs := afero.Fs(base)
			if mode == "directory" {
				require.NoError(t, base.Remove(target))
				require.NoError(t, base.Mkdir(target, 0700))
			} else {
				fs = &weakIdentityProbeFs{Fs: base, path: source}
			}
			collision, err := inspectVideoCollision(t.Context(), fs, source, target, "scope")
			require.NoError(t, err)
			require.NotNil(t, collision)
			require.Empty(t, collision.ReviewToken)
			if mode == "directory" {
				require.Equal(t, "directory", collision.Kind)
			} else {
				require.Equal(t, videoCollisionKindFile, collision.Kind)
			}
			body, err := afero.ReadFile(base, source)
			require.NoError(t, err)
			require.Equal(t, "source video", string(body))
		})
	}
}

type collisionPlanOrganizer struct {
	*organizer.Organizer
	plan *organizer.OrganizePlan
	err  error
}

func (o *collisionPlanOrganizer) PlanOrganize(context.Context, organizer.OrganizeCmd) (*organizer.OrganizePlan, error) {
	return o.plan, o.err
}

func TestVideoCollisionPreflightRefusalGates(t *testing.T) {
	for _, fault := range []string{"invalid-policy", "no-executor", "plan-error", "invalid-decision", "reviewed-skip", "container-fail", "container-skip", "inspect-error", "multipart-read-error", "multipart-skip"} {
		t.Run(fault, func(t *testing.T) {
			env := setupCopyIntentE2E(t, "issue277-preflight-fault")
			cmd, plan := issue277Command(t, env, true)
			require.NoError(t, os.MkdirAll(filepath.Dir(plan.TargetPath), 0700))
			require.NoError(t, os.WriteFile(plan.TargetPath, []byte("foreign video"), 0600))
			planner := &collisionPlanOrganizer{Organizer: env.org, plan: plan}
			env.orch.organizer = planner
			switch fault {
			case "invalid-policy":
				cmd.Organize.VideoCollisionPolicy = "invalid"
			case "no-executor":
				env.orch.organizer = nil
				cmd.Organize.VideoCollisionPolicy = videocollision.Skip
			case "plan-error":
				planner.err = os.ErrPermission
			case "invalid-decision":
				cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: {Source: env.source, Destination: plan.TargetPath, Policy: "invalid"}}
			case "reviewed-skip":
				decision := issue277Decision(t, env, cmd, plan)
				decision.Policy = videocollision.Skip
				cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: decision}
			case "container-fail", "container-skip":
				plan.Conflicts = []organizer.PlanConflict{{Path: filepath.Dir(plan.TargetPath), Kind: organizer.ConflictDirectory}}
				if fault == "container-skip" {
					cmd.Organize.VideoCollisionPolicy = videocollision.Skip
				}
			case "inspect-error":
				env.orch.fs = &collisionFaultFS{Fs: env.fs, lstat: func(path string) (os.FileInfo, bool, error) {
					if path == plan.TargetPath {
						return nil, true, os.ErrPermission
					}
					return env.fs.(afero.Lstater).LstatIfPossible(path)
				}}
			case "multipart-read-error":
				require.NoError(t, os.Remove(plan.TargetPath))
				env.orch.fs = &collisionFaultFS{Fs: env.fs, open: func(path string) (afero.File, error) {
					if path == filepath.Dir(env.source) {
						return nil, os.ErrPermission
					}
					return env.fs.Open(path)
				}}
			case "multipart-skip":
				require.NoError(t, os.Remove(plan.TargetPath))
				target := filepath.Join(filepath.Dir(plan.TargetPath), stagedArtifactSiblingName(filepath.Base(env.source), filepath.Base(plan.TargetPath), filepath.Base(env.multipart)))
				require.NoError(t, os.WriteFile(target, []byte("unowned sibling"), 0600))
				cmd.Organize.VideoCollisionPolicy = videocollision.Skip
			}
			skipped, err := env.orch.preflightVideoCollision(t.Context(), &cmd)
			if fault == "reviewed-skip" || fault == "container-skip" || fault == "multipart-skip" {
				require.NoError(t, err)
				require.True(t, skipped)
			} else {
				require.Error(t, err)
				require.False(t, skipped)
				if fault == "plan-error" || fault == "inspect-error" || fault == "multipart-read-error" {
					require.ErrorIs(t, err, os.ErrPermission)
				}
			}
			body, readErr := os.ReadFile(env.source)
			require.NoError(t, readErr)
			require.Equal(t, "video", string(body))
			if fault != "multipart-read-error" && fault != "multipart-skip" {
				body, readErr = os.ReadFile(plan.TargetPath)
				require.NoError(t, readErr)
				require.Equal(t, "foreign video", string(body))
			}
		})
	}
}

func TestVideoContainerCollisionKindsAndSizes(t *testing.T) {
	for _, tc := range []struct {
		kind organizer.ConflictKind
		want string
	}{
		{organizer.ConflictDirectory, "directory"}, {organizer.ConflictSymlink, "symlink"}, {organizer.ConflictKind(99), "unknown"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			fs, source, target := collisionFixture(t)
			container := filepath.Join(filepath.Dir(target), "container")
			require.NoError(t, afero.WriteFile(fs, container, []byte("blocked container"), 0600))
			plan := &organizer.OrganizePlan{Conflicts: []organizer.PlanConflict{
				{Path: target, Kind: organizer.ConflictDirectory}, {Path: "ignored-file", Kind: organizer.ConflictFile}, {Path: "ignored-duplicate", Kind: organizer.ConflictDuplicate}, {Path: container, Kind: tc.kind},
			}}
			collision := videoContainerCollision(fs, plan, source, target)
			require.NotNil(t, collision)
			require.Equal(t, tc.want, collision.Kind)
			require.Equal(t, source, collision.SelectedSource)
			require.Equal(t, int64(len("source video")), collision.SourceSize)
			require.Equal(t, int64(len("blocked container")), collision.DestinationSize)
			assertCollisionFilesUnchanged(t, fs, source, target)
		})
	}
}

func TestMultipartVideoInspectionRefusesFaults(t *testing.T) {
	for _, fault := range []string{"readdir", "lstat", "nonregular", "collision-read"} {
		t.Run(fault, func(t *testing.T) {
			base, source, target := collisionFixture(t)
			sibling := filepath.Join(filepath.Dir(source), "ABC-123-cd2.mp4")
			destination := filepath.Join(filepath.Dir(target), "target-cd2.mp4")
			require.NoError(t, afero.WriteFile(base, sibling, []byte("part two"), 0600))
			require.NoError(t, afero.WriteFile(base, destination, []byte("foreign part"), 0600))
			fs := &collisionFaultFS{Fs: base}
			fs.open = func(path string) (afero.File, error) {
				if fault == "readdir" && path == filepath.Dir(source) || fault == "collision-read" && path == sibling {
					return nil, os.ErrPermission
				}
				return base.Open(path)
			}
			fs.lstat = func(path string) (os.FileInfo, bool, error) {
				if path == sibling && fault == "lstat" {
					return nil, true, os.ErrPermission
				}
				info, noFollow, err := base.(afero.Lstater).LstatIfPossible(path)
				if path == sibling && fault == "nonregular" && info != nil {
					info = symlinkModeInfo{info}
				}
				return info, noFollow, err
			}
			collisions, err := inspectMultipartVideoCollisions(t.Context(), fs, source, target, "scope", nil)
			if fault == "nonregular" {
				require.NoError(t, err)
				require.Empty(t, collisions)
			} else {
				require.ErrorIs(t, err, os.ErrPermission)
			}
			assertCollisionFilesUnchanged(t, base, source, target)
			for path, want := range map[string]string{sibling: "part two", destination: "foreign part"} {
				body, err := afero.ReadFile(base, path)
				require.NoError(t, err)
				require.Equal(t, want, string(body))
			}
		})
	}
}

func TestPreviewVideoCollisionFaults(t *testing.T) {
	for _, fault := range []string{"plan", "container", "inspect", "multipart"} {
		t.Run(fault, func(t *testing.T) {
			base, source, target := collisionFixture(t)
			fs := &collisionFaultFS{Fs: base}
			strategy := &mockStrategyPlan{plan: &organizer.OrganizePlan{SourcePath: source, TargetPath: target, TargetDir: filepath.Dir(target), BaseFileName: "target"}}
			switch fault {
			case "plan":
				strategy.err = os.ErrPermission
			case "container":
				strategy.plan.Conflicts = []organizer.PlanConflict{{Path: filepath.Dir(target), Kind: organizer.ConflictDirectory}}
			case "inspect":
				fs.open = func(string) (afero.File, error) { return nil, os.ErrPermission }
			case "multipart":
				fs.open = func(path string) (afero.File, error) {
					if path == filepath.Dir(source) {
						return nil, os.ErrPermission
					}
					return base.Open(path)
				}
			}
			preview := newPreviewOrchestrator(fs, nil, PreviewConfig{ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy { return strategy }}, nfo.NFONameConfig{}, nil, nil)
			result, err := preview.Execute(t.Context(), PreviewCmd{Movie: &models.Movie{ID: "ABC-123"}, FileResults: []models.FileMatchInfo{{Path: source, Name: filepath.Base(source), Extension: ".mp4"}}, Destination: filepath.Dir(target), OperationMode: operationmode.OperationModeOrganize, SkipNFO: true, SkipDownload: true})
			if fault == "container" {
				require.NoError(t, err)
				require.Len(t, result.VideoCollisions, 1)
				require.Equal(t, "directory", result.VideoCollisions[0].Kind)
				require.Equal(t, filepath.Dir(target), result.VideoCollisions[0].Destination)
			} else {
				require.ErrorIs(t, err, os.ErrPermission)
				require.Nil(t, result)
			}
			assertCollisionFilesUnchanged(t, base, source, target)
		})
	}
}

func TestIssue277ReviewedRenameFileCopyMoveUndo(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(map[bool]string{true: "move", false: "copy"}[move], func(t *testing.T) {
			env := setupCopyIntentE2E(t, "issue277-rename")
			mode := operationmode.OperationModeInPlaceNoRenameFolder
			org := organizer.NewOrganizer(env.fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, OperationMode: mode}, template.NewEngine(), nil)
			env.org, env.orch.organizer = org, org
			cmd := pr260FencedCommand(&env.movie, env.match, filepath.Dir(env.source), pr260FencedCounter(t, env.db), mode, false, move, organizer.LinkModeNone, false, false)
			cmd.Organize.ForceUpdate = false
			cmd.Organize.VideoCollisionPolicy = videocollision.Fail
			cmd.Organize.VideoCollisionScope = env.jobID
			plan, err := org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: cmd.DestPath, MoveFiles: move, OperationMode: mode})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(plan.TargetPath, []byte("reviewed previous"), 0644))
			cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: issue277Decision(t, env, cmd, plan)}
			result, err := env.orch.Execute(t.Context(), cmd)
			require.NoError(t, err)
			require.Equal(t, "replaced", result.VideoOutcome)
			body, err := os.ReadFile(plan.TargetPath)
			require.NoError(t, err)
			require.Equal(t, "video", string(body))
			_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
			require.NoError(t, err)
			body, err = os.ReadFile(plan.TargetPath)
			require.NoError(t, err)
			require.Equal(t, "reviewed previous", string(body))
			require.FileExists(t, env.source)
		})
	}
}

func TestIssue277BulkSkipIncludesMultipartAndSkipsAllOutput(t *testing.T) {
	env := setupCopyIntentE2E(t, "issue277-bulk-skip")
	cmd, plan := issue277Command(t, env, true)
	cmd.Organize.VideoCollisionPolicy = videocollision.Skip
	cmd.Download, cmd.GenerateNFO = true, true
	target := filepath.Join(filepath.Dir(plan.TargetPath), stagedArtifactSiblingName(filepath.Base(env.source), filepath.Base(plan.TargetPath), filepath.Base(env.multipart)))
	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0755))
	require.NoError(t, os.WriteFile(target, []byte("foreign part"), 0644))
	result, err := env.orch.Execute(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, "skipped", result.VideoOutcome)
	require.Empty(t, result.OperationID)
	require.FileExists(t, env.source)
	require.FileExists(t, env.multipart)
	require.NoFileExists(t, plan.TargetPath)
	body, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "foreign part", string(body))
}

func TestIssue277DisabledUndoCleansCommittedReplacement(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(map[bool]string{false: "copy", true: "move"}[move], func(t *testing.T) {
			env := setupCopyIntentE2E(t, "issue277-no-undo")
			env.orch.revertLog.(*dbRevertLog).cfg.AllowRevert = false
			cmd, plan := issue277Command(t, env, move)
			require.NoError(t, os.MkdirAll(filepath.Dir(plan.TargetPath), 0755))
			require.NoError(t, os.WriteFile(plan.TargetPath, []byte("prior reviewed video"), 0644))
			cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: issue277Decision(t, env, cmd, plan)}
			result, err := env.orch.Execute(t.Context(), cmd)
			require.NoError(t, err)
			require.Equal(t, "replaced", result.VideoOutcome)
			ledger := p3Ledger(t, env.repo, result.OperationID)
			require.NotNil(t, ledger.UndoRetention)
			require.False(t, *ledger.UndoRetention)
			require.NotNil(t, ledger.ApplyTerminal)
			require.Equal(t, "success", ledger.ApplyTerminal.Outcome)
			require.Empty(t, ledger.Replacements, "only committed transaction backups may be discarded")
			backups, err := filepath.Glob(fsutil.HiddenSiblingPath(plan.TargetPath, ".dlbak.*"))
			require.NoError(t, err)
			require.Empty(t, backups)
			body, err := os.ReadFile(plan.TargetPath)
			require.NoError(t, err)
			require.Equal(t, "video", string(body))
			if !move {
				body, err = os.ReadFile(env.source)
				require.NoError(t, err)
				require.Equal(t, "video", string(body))
			}
		})
	}
}

func TestIssue277ResidentOutcomeRepeatAndUndo(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeOrganize, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, move := range []bool{false, true} {
			t.Run(string(mode)+map[bool]string{false: "/copy", true: "/move"}[move], func(t *testing.T) {
				env := setupCopyIntentE2E(t, "issue277-resident")
				if mode == operationmode.OperationModeInPlaceNoRenameFolder {
					resident := filepath.Join(filepath.Dir(env.source), env.movie.ID+".mp4")
					require.NoError(t, os.Rename(env.source, resident))
					env.source = resident
					env.match.Path, env.match.Name = resident, filepath.Base(resident)
					env.dest = filepath.Dir(resident)
					org := organizer.NewOrganizer(env.fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, OperationMode: mode}, template.NewEngine(), nil)
					env.org, env.orch.organizer = org, org
				}
				cmd, _ := issue277Command(t, env, move)
				cmd.OperationMode = mode
				cmd.Organize.VideoCollisionSelectedSources = map[string]bool{env.multipart: true}
				plan, err := env.org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest, MoveFiles: move, OperationMode: mode})
				require.NoError(t, err)
				if mode == operationmode.OperationModeOrganize {
					require.NoError(t, os.MkdirAll(filepath.Dir(plan.TargetPath), 0755))
					require.NoError(t, os.Link(env.source, plan.TargetPath))
				}
				info, err := os.Stat(env.source)
				require.NoError(t, err)
				identity := captureArtifactSourceIdentity(env.fs, env.source, info)
				require.True(t, identity.hasDevIno)
				for range 2 {
					result, err := env.orch.Execute(t.Context(), cmd)
					require.NoError(t, err)
					require.Equal(t, "same-file", result.VideoOutcome)
					ledger := p3Ledger(t, env.repo, result.OperationID)
					require.NotContains(t, ledger.Delete, plan.TargetPath)
					for _, entry := range ledger.MoveBack {
						require.NotEqual(t, plan.TargetPath, entry.NewPath)
					}
					for _, entry := range ledger.Replacements {
						require.NotEqual(t, plan.TargetPath, entry.Destination)
					}
				}
				_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
				require.NoError(t, err)
				for _, path := range []string{env.source, plan.TargetPath} {
					after, err := os.Stat(path)
					require.NoError(t, err)
					require.True(t, identity.matches(env.fs, path, after))
					body, err := os.ReadFile(path)
					require.NoError(t, err)
					require.Equal(t, "video", string(body))
				}
			})
		}
	}
}
