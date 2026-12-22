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
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/javinizer/javinizer-go/internal/videocollision"
)

func g4Issue277Cmd(t *testing.T, env *copyIntentE2EEnv, move bool) (ApplyCmd, *organizer.OrganizePlan) {
	t.Helper()
	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, move, organizer.LinkModeNone, false, false)
	cmd.Organize.ForceUpdate, cmd.Organize.VideoCollisionPolicy, cmd.Organize.VideoCollisionScope = false, videocollision.Fail, env.jobID
	plan := g4Ok(env.org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest, MoveFiles: move, OperationMode: operationmode.OperationModeOrganize}))
	return cmd, plan
}

func g4Issue277Dec(t *testing.T, env *copyIntentE2EEnv, cmd ApplyCmd, plan *organizer.OrganizePlan) videocollision.Decision {
	t.Helper()
	col := g4Ok(inspectVideoCollision(t.Context(), env.fs, env.source, plan.TargetPath, videoReviewScope(env.jobID, env.movie.RenderGeneration, cmd.Organize.VideoCollisionGeneration, plan)))
	return videocollision.Decision{Source: env.source, Destination: plan.TargetPath, Policy: videocollision.Replace, ReviewToken: col.ReviewToken}
}

func g4Setup277Reviewed(t *testing.T, tag string, move bool, body string) (*copyIntentE2EEnv, ApplyCmd, *organizer.OrganizePlan, videocollision.Decision) {
	t.Helper()
	env := setupCopyIntentE2E(t, tag)
	cmd, plan := g4Issue277Cmd(t, env, move)
	wfOSWrite(t, plan.TargetPath, body)
	dec := g4Issue277Dec(t, env, cmd, plan)
	cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: dec}
	return env, cmd, plan, dec
}

func g4ColFixture(t *testing.T) (afero.Fs, string, string) {
	t.Helper()
	fs, dir := afero.NewOsFs(), t.TempDir()
	src, tgt := filepath.Join(dir, "ABC-123.mp4"), filepath.Join(dir, "target.mp4")
	g4WriteAll(t, fs, map[string]string{src: "source video", tgt: "foreign video"})
	return fs, src, tgt
}

func g4ColFS(base afero.Fs, onOpen func(string) (afero.File, error), onLstat func(string) (os.FileInfo, bool, error)) *hookLstaterFS {
	return &hookLstaterFS{hookFS: hookFS{Fs: base, onOpen: onOpen}, onLstat: onLstat}
}
func g4FailOpen(base afero.Fs, target string, err error) *hookLstaterFS {
	return g4ColFS(base, func(p string) (afero.File, error) {
		if target == "" || p == target {
			return nil, err
		}
		return base.Open(p)
	}, nil)
}
func g4FailLstat(base afero.Fs, target string, err error) *hookLstaterFS {
	return g4ColFS(base, nil, func(p string) (os.FileInfo, bool, error) {
		if p == target {
			return nil, true, err
		}
		return base.(afero.Lstater).LstatIfPossible(p)
	})
}

func g4ReviewedStage(t *testing.T) (*artifactStage, afero.Fs, string, string) {
	t.Helper()
	fs, src, tgt := g4ColFixture(t)
	col := g4Ok(inspectVideoCollision(t.Context(), fs, src, tgt, "scope"))
	require.NotEmpty(t, col.ReviewToken)
	st := &artifactStage{fs: fs, sourcePath: src}
	st.original.Organize.videoReviewTarget, st.original.Organize.videoReviewScope = tgt, "scope"
	st.original.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{src: {Source: src, Destination: tgt, Policy: videocollision.Replace, ReviewToken: col.ReviewToken}}
	return st, fs, src, tgt
}

type g4OpaqueFs struct{ afero.Fs }
type g4PlanOrg struct {
	*organizer.Organizer
	plan *organizer.OrganizePlan
	err  error
}

func (o *g4PlanOrg) PlanOrganize(context.Context, organizer.OrganizeCmd) (*organizer.OrganizePlan, error) {
	return o.plan, o.err
}

func TestIssue277ReviewedVideoLifecycle(t *testing.T) {
	for _, move := range []bool{false, true} {
		for _, body := range []string{"foreign video", "video"} {
			for _, policy := range []videocollision.Policy{videocollision.Fail, videocollision.Skip, videocollision.Replace} {
				env := setupCopyIntentE2E(t, "issue277")
				cmd, plan := g4Issue277Cmd(t, env, move)
				wfOSWrite(t, plan.TargetPath, body)
				before := g4OSStat(t, plan.TargetPath)
				cmd.Organize.VideoCollisionPolicy = policy
				if policy == videocollision.Replace {
					cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: g4Issue277Dec(t, env, cmd, plan)}
				}
				res, err := env.orch.Execute(t.Context(), cmd)
				require.True(t, (policy == videocollision.Fail && err != nil && res.PrePublication) || (policy != videocollision.Fail && err == nil))
				if policy != videocollision.Replace {
					require.True(t, os.SameFile(before, g4OSStat(t, plan.TargetPath)) && wfOSRead(t, plan.TargetPath) == body && (policy != videocollision.Skip || (res.VideoOutcome == "skipped" && res.OperationID == "" && len(res.DownloadPaths) == 0 && res.NFOPath == "")))
					require.FileExists(t, env.source)
					continue
				}
				_, srcErr := os.Stat(env.source)
				require.True(t, wfOSRead(t, plan.TargetPath) == "video" && len(p3Ledger(t, env.repo, res.OperationID).Replacements) > 0 && (move == os.IsNotExist(srcErr)) && g4Revert(t, env.fs, env.repo, env.jobID).Succeeded == 1 && wfOSRead(t, plan.TargetPath) == body && wfOSRead(t, env.source) == "video")
			}
		}
	}
}

func TestIssue277ReviewRefusesDriftAndUnsafeTargets(t *testing.T) {
	for _, change := range []string{"forged", "target-swap", "same-inode-rewrite", "source-rewrite", "vanished", "late-swap", "no-recorder", "directory", "symlink", "multipart", "cancel"} {
		env, cmd, plan, dec := g4Setup277Reviewed(t, "issue277-drift", true, "foreign video")
		ctx := t.Context()
		switch change {
		case "forged":
			dec.ReviewToken += "x"
			cmd.Organize.VideoCollisionDecisions[env.source] = dec
		case "target-swap":
			require.NoError(t, os.Rename(plan.TargetPath, plan.TargetPath+".old"))
			wfOSWrite(t, plan.TargetPath, "foreign video")
		case "same-inode-rewrite":
			mt := g4OSStat(t, plan.TargetPath).ModTime()
			wfOSWrite(t, plan.TargetPath, "changed video")
			require.NoError(t, os.Chtimes(plan.TargetPath, mt, mt))
		case "source-rewrite":
			wfOSWrite(t, env.source, "other")
		case "vanished":
			require.NoError(t, os.Remove(plan.TargetPath))
		case "late-swap":
			env.orch.artifactPrepared = func() {
				require.NoError(t, os.Rename(plan.TargetPath, plan.TargetPath+".old"))
				wfOSWrite(t, plan.TargetPath, "late claimant")
			}
		case "no-recorder":
			env.orch.revertLog = nil
		case "directory":
			g4NoErr(t, os.Remove(plan.TargetPath), os.Mkdir(plan.TargetPath, 0o755))
		case "symlink":
			require.NoError(t, os.Remove(plan.TargetPath))
			if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), plan.TargetPath); err != nil {
				continue
			}
		case "multipart":
			wfOSWrite(t, filepath.Join(filepath.Dir(plan.TargetPath), stagedArtifactSiblingName(filepath.Base(env.source), filepath.Base(plan.TargetPath), filepath.Base(env.multipart))), "foreign part")
		case "cancel":
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			env.orch.artifactPrepared = cancel
		}
		_, err := env.orch.Execute(ctx, cmd)
		require.True(t, err != nil && (change != "late-swap" || wfOSRead(t, plan.TargetPath) == "late claimant"))
		require.FileExists(t, env.source)
	}
}

func TestIssue277HardlinkIsResidentNotCollision(t *testing.T) {
	env := setupCopyIntentE2E(t, "issue277-hardlink")
	cmd, plan := g4Issue277Cmd(t, env, true)
	require.NoError(t, os.MkdirAll(filepath.Dir(plan.TargetPath), 0o755))
	if err := os.Link(env.source, plan.TargetPath); err != nil {
		t.Skip(err)
	}
	require.True(t, g4Ok(env.orch.Execute(t.Context(), cmd)).OrganizeResult.PrimaryResident)
	require.FileExists(t, env.source)
}

func TestIssue277UnprovenNoFollowCapabilityRefusesReplacement(t *testing.T) {
	env, cmd, plan, _ := g4Setup277Reviewed(t, "issue277-opaque", true, "foreign")
	env.orch.fs = &g4OpaqueFs{Fs: env.fs}
	col := g4Ok(inspectVideoCollision(t.Context(), env.orch.fs, env.source, plan.TargetPath, "opaque"))
	_, err := env.orch.Execute(t.Context(), cmd)
	require.True(t, col.Kind == "unknown" && col.ReviewToken == "" && err != nil && wfOSRead(t, plan.TargetPath) == "foreign")
	require.FileExists(t, env.source)
}

func TestIssue277CancellationDuringSnapshotRemainsCancellation(t *testing.T) {
	env, cmd, plan, _ := g4Setup277Reviewed(t, "issue277-cancel-read", true, "foreign")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	env.orch.fs = g4ColFS(env.fs, func(p string) (afero.File, error) {
		f, err := env.fs.Open(p)
		if err != nil {
			return nil, err
		}
		return &hookFile{File: f, onRead: func(d []byte) (int, error) { n, e := f.Read(d); cancel(); return n, e }}, nil
	}, nil)
	_, err := env.orch.Execute(ctx, cmd)
	require.True(t, errors.Is(err, context.Canceled) && wfOSRead(t, plan.TargetPath) == "foreign")
	require.FileExists(t, env.source)
}

func TestIssue277SourceRewriteAtConsumption(t *testing.T) {
	for _, move := range []bool{false, true} {
		env, cmd, plan, _ := g4Setup277Reviewed(t, "issue277-consume", move, "reviewed video")
		env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: env.org, preExecute: func(*organizer.OrganizePlan) {
			mt := g4OSStat(t, env.source).ModTime()
			wfOSWrite(t, env.source, "other")
			require.NoError(t, os.Chtimes(env.source, mt, mt))
		}}
		_, err := env.orch.Execute(t.Context(), cmd)
		var c *videocollision.ConflictError
		require.True(t, errors.As(err, &c) && c.Code == "VIDEO_COLLISION_STALE" && wfOSRead(t, plan.TargetPath) == "reviewed video" && wfOSRead(t, env.source) == "other")
	}
}

func TestIssue277ReviewedTargetCannotBecomeResident(t *testing.T) {
	env, cmd, plan, _ := g4Setup277Reviewed(t, "issue277-late-resident", true, "reviewed video")
	env.orch.artifactPrepared = func() {
		g4NoErr(t, os.Rename(plan.TargetPath, plan.TargetPath+".reviewed"), os.Link(env.source, plan.TargetPath))
	}
	_, err := env.orch.Execute(t.Context(), cmd)
	var c *videocollision.ConflictError
	require.True(t, errors.As(err, &c) && c.Code == "VIDEO_COLLISION_STALE" && wfOSRead(t, plan.TargetPath+".reviewed") == "reviewed video")
	require.FileExists(t, env.source)
}

func TestIssue277CurrentMainAuthorizationBoundaries(t *testing.T) {
	for _, mode := range []string{"cross-job", "apply-generation", "force-with-fail", "force-with-unsigned-replace", "force-with-skip"} {
		env, cmd, plan, dec := g4Setup277Reviewed(t, "issue277-int", true, "keep destination")
		switch mode {
		case "cross-job":
			cmd.Organize.VideoCollisionScope += "-other"
		case "apply-generation":
			cmd.Organize.VideoCollisionGeneration++
		case "force-with-fail":
			cmd.Organize.ForceUpdate, dec.Policy = true, videocollision.Fail
		case "force-with-unsigned-replace":
			cmd.Organize.ForceUpdate, dec.ReviewToken = true, ""
		case "force-with-skip":
			cmd.Organize.ForceUpdate, dec.Policy = true, videocollision.Skip
		}
		cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: dec}
		res, err := env.orch.Execute(t.Context(), cmd)
		require.True(t, ((mode == "force-with-skip" && err == nil && res.VideoOutcome == "skipped") || (mode != "force-with-skip" && err != nil)) && wfOSRead(t, env.source) == "video" && wfOSRead(t, plan.TargetPath) == "keep destination")
	}
}

func TestIssue277ReplacementRollback(t *testing.T) {
	for _, move := range []bool{false, true} {
		env, cmd, plan, _ := g4Setup277Reviewed(t, "issue277-rb", move, "displaced video")
		before := g4OSStat(t, plan.TargetPath)
		cmd.PublicationFence = postPublishFence{movie: &env.movie, err: os.ErrPermission}
		_, err := env.orch.Execute(t.Context(), cmd)
		require.True(t, errors.Is(err, os.ErrPermission) && os.SameFile(before, g4OSStat(t, plan.TargetPath)) && wfOSRead(t, plan.TargetPath) == "displaced video" && wfOSRead(t, env.source) == "video")
	}
}

func TestIssue277LateArrivalAndAfterArmClaimant(t *testing.T) {
	for _, reviewed := range []bool{false, true} {
		env := setupCopyIntentE2E(t, "issue277-late")
		cmd, plan := g4Issue277Cmd(t, env, true)
		plant := func() { wfOSWrite(t, plan.TargetPath, "late claimant") }
		if reviewed {
			wfOSWrite(t, plan.TargetPath, "reviewed video")
			cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: g4Issue277Dec(t, env, cmd, plan)}
			env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: env.org, preExecute: func(*organizer.OrganizePlan) { plant() }}
		} else {
			env.orch.artifactPrepared = plant
		}
		res, err := env.orch.Execute(t.Context(), cmd)
		var c *videocollision.ConflictError
		require.True(t, errors.As(err, &c) && c.Code == map[bool]string{true: "VIDEO_COLLISION_STALE", false: "VIDEO_COLLISION_REFRESHED"}[reviewed] && wfOSRead(t, plan.TargetPath) == "late claimant" && (!reviewed || len(p3Ledger(t, env.repo, res.OperationID).Replacements) > 0))
		require.FileExists(t, env.source)
	}
}

func TestIssue277SelectedSiblingNeverInheritsApply(t *testing.T) {
	env := setupCopyIntentE2E(t, "issue277-sel")
	cmd, plan := g4Issue277Cmd(t, env, true)
	tgt := filepath.Join(filepath.Dir(plan.TargetPath), stagedArtifactSiblingName(filepath.Base(env.source), filepath.Base(plan.TargetPath), filepath.Base(env.multipart)))
	wfOSWrite(t, tgt, "unowned part")
	cmd.Organize.VideoCollisionSelectedSources, cmd.Organize.VideoCollisionDecisions = map[string]bool{env.source: true, env.multipart: true}, map[string]videocollision.Decision{env.multipart: {Source: env.multipart, Destination: tgt, Policy: videocollision.Skip}}
	g4Ok(env.orch.Execute(t.Context(), cmd))
	require.Equal(t, "unowned part", wfOSRead(t, tgt))
	require.FileExists(t, env.multipart)
}

func TestIssue277NamingAndGenerationInvalidateReview(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func(*copyIntentE2EEnv, *ApplyCmd, *organizer.OrganizePlan, *videocollision.Decision)
	}{
		{"naming", func(env *copyIntentE2EEnv, _ *ApplyCmd, _ *organizer.OrganizePlan, _ *videocollision.Decision) {
			env.orch.organizer = organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: "<ACTRESS>", FileFormat: "<ID>", RenameFile: true, MaxTitleLength: 99}, nil, nil)
		}},
		{"generation", func(env *copyIntentE2EEnv, _ *ApplyCmd, _ *organizer.OrganizePlan, _ *videocollision.Decision) {
			env.movie.RenderGeneration++
		}},
		{"movie-identity", func(env *copyIntentE2EEnv, _ *ApplyCmd, _ *organizer.OrganizePlan, _ *videocollision.Decision) {
			env.movie.ContentID = "different-content"
		}},
		{"destination", func(env *copyIntentE2EEnv, cmd *ApplyCmd, _ *organizer.OrganizePlan, _ *videocollision.Decision) {
			cmd.DestPath = filepath.Join(env.dest, "different")
		}},
		{"skip-drift", func(_ *copyIntentE2EEnv, _ *ApplyCmd, plan *organizer.OrganizePlan, dec *videocollision.Decision) {
			dec.Policy = videocollision.Skip
			wfOSWrite(t, plan.TargetPath, "changed")
		}},
		{"no-op-recorder", func(env *copyIntentE2EEnv, _ *ApplyCmd, _ *organizer.OrganizePlan, _ *videocollision.Decision) {
			env.orch.revertLog = noOpRevertLog{}
		}},
	} {
		env, cmd, plan, dec := g4Setup277Reviewed(t, "issue277-ctx", false, "foreign")
		tc.fn(env, &cmd, plan, &dec)
		cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: dec}
		_, err := env.orch.Execute(t.Context(), cmd)
		require.Error(t, err, tc.name)
		require.FileExists(t, env.source)
	}
}

func TestVideoCollisionSkipDoesNotPrimeDestinationClaim(t *testing.T) {
	env := setupCopyIntentE2E(t, "issue277-skip-prim")
	cmd, plan := g4Issue277Cmd(t, env, true)
	cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: {Source: env.source, Destination: plan.TargetPath, Policy: videocollision.Skip}}
	prim := g4Ok(env.orch.planDuplicatePriming(t.Context(), cmd))
	require.True(t, prim == (organizer.DuplicatePriming{}) && wfOSRead(t, env.source) == "video")
	require.NoFileExists(t, plan.TargetPath)
}

func TestStagedVideoResidentSiblingRequiresOwnAdmission(t *testing.T) {
	base, src, tgt := g4ColFixture(t)
	require.True(t, !g4Ok((&artifactStage{fs: base, sourcePath: src}).stagedVideoResident(tgt, src, false)) && wfRead(t, base, src) == "source video" && wfRead(t, base, tgt) == "foreign video")
}

func TestVideoCollisionCannotReviewDirectoryOrWeakIdentity(t *testing.T) {
	for _, dir := range []bool{true, false} {
		base, src, tgt := g4ColFixture(t)
		fs := afero.Fs(base)
		if dir {
			g4NoErr(t, base.Remove(tgt), base.Mkdir(tgt, 0o700))
		} else {
			fs = &weakIdentityProbeFs{Fs: base, path: src}
		}
		col := g4Ok(inspectVideoCollision(t.Context(), fs, src, tgt, "scope"))
		require.True(t, col.ReviewToken == "" && col.Kind == map[bool]string{true: "directory", false: videoCollisionKindFile}[dir])
	}
}

func TestVideoCollisionPreflightRefusalGates(t *testing.T) {
	for _, fault := range []string{"invalid-policy", "no-executor", "plan-error", "invalid-decision", "reviewed-skip", "container-fail", "container-skip", "inspect-error", "multipart-read-error", "multipart-skip"} {
		env := setupCopyIntentE2E(t, "issue277-preflight")
		cmd, plan := g4Issue277Cmd(t, env, true)
		wfOSWrite(t, plan.TargetPath, "foreign video")
		planner := &g4PlanOrg{Organizer: env.org, plan: plan}
		env.orch.organizer = planner
		switch fault {
		case "invalid-policy":
			cmd.Organize.VideoCollisionPolicy = "invalid"
		case "no-executor":
			env.orch.organizer, cmd.Organize.VideoCollisionPolicy = nil, videocollision.Skip
		case "plan-error":
			planner.err = os.ErrPermission
		case "invalid-decision":
			cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: {Source: env.source, Destination: plan.TargetPath, Policy: "invalid"}}
		case "reviewed-skip":
			dec := g4Issue277Dec(t, env, cmd, plan)
			dec.Policy = videocollision.Skip
			cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: dec}
		case "container-fail", "container-skip":
			plan.Conflicts = []organizer.PlanConflict{{Path: filepath.Dir(plan.TargetPath), Kind: organizer.ConflictDirectory}}
			if fault == "container-skip" {
				cmd.Organize.VideoCollisionPolicy = videocollision.Skip
			}
		case "inspect-error":
			env.orch.fs = g4FailLstat(env.fs, plan.TargetPath, os.ErrPermission)
		case "multipart-read-error":
			require.NoError(t, os.Remove(plan.TargetPath))
			env.orch.fs = g4FailOpen(env.fs, filepath.Dir(env.source), os.ErrPermission)
		case "multipart-skip":
			require.NoError(t, os.Remove(plan.TargetPath))
			wfOSWrite(t, filepath.Join(filepath.Dir(plan.TargetPath), stagedArtifactSiblingName(filepath.Base(env.source), filepath.Base(plan.TargetPath), filepath.Base(env.multipart))), "unowned sibling")
			cmd.Organize.VideoCollisionPolicy = videocollision.Skip
		}
		skipped, err := env.orch.preflightVideoCollision(t.Context(), &cmd)
		wantSkip := fault == "reviewed-skip" || fault == "container-skip" || fault == "multipart-skip"
		require.True(t, skipped == wantSkip && (err == nil) == wantSkip && wfOSRead(t, env.source) == "video")
	}
}

func TestIssue277ReviewedRenameFileCopyMoveUndo(t *testing.T) {
	for _, move := range []bool{false, true} {
		env := setupCopyIntentE2E(t, "issue277-rename")
		mode := operationmode.OperationModeInPlaceNoRenameFolder
		org := organizer.NewOrganizer(env.fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, OperationMode: mode}, template.NewEngine(), nil)
		env.org, env.orch.organizer = org, org
		cmd := pr260FencedCommand(&env.movie, env.match, filepath.Dir(env.source), pr260FencedCounter(t, env.db), mode, false, move, organizer.LinkModeNone, false, false)
		cmd.Organize.ForceUpdate, cmd.Organize.VideoCollisionPolicy, cmd.Organize.VideoCollisionScope = false, videocollision.Fail, env.jobID
		plan := g4Ok(org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: cmd.DestPath, MoveFiles: move, OperationMode: mode}))
		wfOSWrite(t, plan.TargetPath, "reviewed previous")
		cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{env.source: g4Issue277Dec(t, env, cmd, plan)}
		require.True(t, g4Ok(env.orch.Execute(t.Context(), cmd)).VideoOutcome == "replaced" && wfOSRead(t, plan.TargetPath) == "video")
		g4Revert(t, env.fs, env.repo, env.jobID)
		require.Equal(t, "reviewed previous", wfOSRead(t, plan.TargetPath))
		require.FileExists(t, env.source)
	}
}

func TestIssue277BulkSkipIncludesMultipartAndSkipsAllOutput(t *testing.T) {
	env := setupCopyIntentE2E(t, "issue277-bulk-skip")
	cmd, plan := g4Issue277Cmd(t, env, true)
	cmd.Organize.VideoCollisionPolicy, cmd.Download, cmd.GenerateNFO = videocollision.Skip, true, true
	tgt := filepath.Join(filepath.Dir(plan.TargetPath), stagedArtifactSiblingName(filepath.Base(env.source), filepath.Base(plan.TargetPath), filepath.Base(env.multipart)))
	wfOSWrite(t, tgt, "foreign part")
	res := g4Ok(env.orch.Execute(t.Context(), cmd))
	require.True(t, res.VideoOutcome == "skipped" && res.OperationID == "" && wfOSRead(t, tgt) == "foreign part")
	require.FileExists(t, env.source)
	require.FileExists(t, env.multipart)
	require.NoFileExists(t, plan.TargetPath)
}

func TestIssue277DisabledUndoCleansCommittedReplacement(t *testing.T) {
	for _, move := range []bool{false, true} {
		env, cmd, plan, _ := g4Setup277Reviewed(t, "issue277-no-undo", move, "prior reviewed video")
		env.orch.revertLog.(*dbRevertLog).cfg.AllowRevert = false
		res := g4Ok(env.orch.Execute(t.Context(), cmd))
		l := p3Ledger(t, env.repo, res.OperationID)
		require.True(t, res.VideoOutcome == "replaced" && l.UndoRetention != nil && !*l.UndoRetention && l.ApplyTerminal != nil && l.ApplyTerminal.Outcome == "success" && len(l.Replacements) == 0 && len(g4Ok(filepath.Glob(fsutil.HiddenSiblingPath(plan.TargetPath, ".dlbak.*")))) == 0 && wfOSRead(t, plan.TargetPath) == "video" && (move || wfOSRead(t, env.source) == "video"))
	}
}

func TestIssue277ResidentOutcomeRepeatAndUndo(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeOrganize, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, move := range []bool{false, true} {
			env := setupCopyIntentE2E(t, "issue277-resident")
			if mode == operationmode.OperationModeInPlaceNoRenameFolder {
				res := filepath.Join(filepath.Dir(env.source), env.movie.ID+".mp4")
				require.NoError(t, os.Rename(env.source, res))
				env.source, env.match.Path, env.match.Name, env.dest = res, res, filepath.Base(res), filepath.Dir(res)
				org := organizer.NewOrganizer(env.fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, OperationMode: mode}, template.NewEngine(), nil)
				env.org, env.orch.organizer = org, org
			}
			cmd, _ := g4Issue277Cmd(t, env, move)
			cmd.OperationMode, cmd.Organize.VideoCollisionSelectedSources = mode, map[string]bool{env.multipart: true}
			plan := g4Ok(env.org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest, MoveFiles: move, OperationMode: mode}))
			if mode == operationmode.OperationModeOrganize {
				g4NoErr(t, os.MkdirAll(filepath.Dir(plan.TargetPath), 0o755), os.Link(env.source, plan.TargetPath))
			}
			ident := captureArtifactSourceIdentity(env.fs, env.source, g4OSStat(t, env.source))
			require.True(t, ident.hasDevIno)
			for range 2 {
				res := g4Ok(env.orch.Execute(t.Context(), cmd))
				l := p3Ledger(t, env.repo, res.OperationID)
				require.True(t, res.VideoOutcome == "same-file" && !containsPath(l.Delete, plan.TargetPath))
				for _, e := range l.MoveBack {
					require.NotEqual(t, plan.TargetPath, e.NewPath)
				}
				for _, e := range l.Replacements {
					require.NotEqual(t, plan.TargetPath, e.Destination)
				}
			}
			g4Revert(t, env.fs, env.repo, env.jobID)
			for _, p := range []string{env.source, plan.TargetPath} {
				require.True(t, ident.matches(env.fs, p, g4OSStat(t, p)) && wfOSRead(t, p) == "video")
			}
		}
	}
}

func TestVideoReviewInternalsCacheAndFaults(t *testing.T) {
	origMin := previewVideoDigestCacheMinSize
	clearCache := func(m int64) {
		previewVideoDigestCacheMinSize = m
		previewVideoDigestCacheMu.Lock()
		clear(previewVideoDigestCache)
		previewVideoDigestCacheMu.Unlock()
	}
	clearCache(1)
	t.Cleanup(func() { clearCache(origMin) })
	dir, base := t.TempDir(), afero.NewOsFs()
	var opens, reads atomic.Int64
	cfs := g4ColFS(base, func(n string) (afero.File, error) {
		opens.Add(1)
		f, err := base.Open(n)
		if err != nil {
			return nil, err
		}
		return &hookFile{File: f, onRead: func(p []byte) (int, error) { reads.Add(1); return f.Read(p) }}, nil
	}, nil)
	vp := filepath.Join(dir, "v.mkv")
	wfOSWrite(t, vp, "initial-video-bytes")
	first := g4Ok(captureVideoReviewFileCached(context.Background(), cfs, vp))
	require.True(t, first == g4Ok(captureVideoReviewFileCached(context.Background(), cfs, vp)) && opens.Load() == 1)
	wfOSWrite(t, vp, "updated-video-bytes-longer")
	later := time.Now().Add(2 * time.Second)
	require.NoError(t, os.Chtimes(vp, later, later))
	require.True(t, g4Ok(captureVideoReviewFileCached(context.Background(), cfs, vp)).Digest != first.Digest && opens.Load() == 2)
	cCtx, cancel := context.WithCancel(context.Background())
	cancel()
	wfOSWrite(t, filepath.Join(dir, "c.mkv"), "b")
	_, err := captureVideoReviewFileCached(cCtx, cfs, filepath.Join(dir, "c.mkv"))
	require.ErrorIs(t, err, context.Canceled)
	previewVideoDigestCacheMu.Lock()
	for i := range previewVideoDigestCacheMaxEntries {
		previewVideoDigestCache[videoReviewDigestKey{path: vp, size: int64(i + 1000)}] = "stub"
	}
	previewVideoDigestCacheMu.Unlock()
	wfOSWrite(t, filepath.Join(dir, "e.mkv"), "evict")
	require.NotEmpty(t, g4Ok(captureVideoReviewFileCached(context.Background(), cfs, filepath.Join(dir, "e.mkv"))).Digest)
	previewVideoDigestCacheMu.Lock()
	assert.Len(t, previewVideoDigestCache, 1)
	previewVideoDigestCacheMu.Unlock()
	g4WriteAll(t, base, map[string]string{filepath.Join(dir, "s.mkv"): "s", filepath.Join(dir, "d.mkv"): "d"})
	reads.Store(0)
	col := g4Ok(inspectVideoCollisionWithToken(context.Background(), cfs, filepath.Join(dir, "s.mkv"), filepath.Join(dir, "d.mkv"), "scope", false))
	require.True(t, col.Kind == videoCollisionKindFile && col.ReviewToken == "" && reads.Load() == 0)

	for _, fault := range []string{"open", "stat", "opened-identity", "read", "final-lstat", "final-identity"} {
		b, src, tgt := g4ColFixture(t)
		want, calls := error(os.ErrPermission), 0
		_, err := captureVideoReviewFile(t.Context(), g4ColFS(b, func(p string) (afero.File, error) {
			if fault == "open" {
				return nil, os.ErrPermission
			}
			f, e := b.Open(p)
			if e != nil {
				return nil, e
			}
			hf := &hookFile{File: f}
			switch fault {
			case "stat":
				hf.onStat = func() (os.FileInfo, error) { return nil, os.ErrPermission }
			case "opened-identity":
				want, hf.onStat = errArtifactSourceChanged, func() (os.FileInfo, error) { return b.Stat(tgt) }
			case "read":
				hf.onRead = func([]byte) (int, error) { return 0, os.ErrPermission }
			}
			return hf, nil
		}, func(p string) (os.FileInfo, bool, error) {
			calls++
			if calls == 2 && fault == "final-lstat" {
				return nil, true, os.ErrPermission
			}
			if calls == 2 && fault == "final-identity" {
				want = errArtifactSourceChanged
				return b.(afero.Lstater).LstatIfPossible(tgt)
			}
			return b.(afero.Lstater).LstatIfPossible(p)
		}), src)
		require.ErrorIs(t, err, want, fault)
	}

	for _, tok := range []string{strings.Repeat("x", 32769), "no-sep", "!.sig", base64.RawURLEncoding.EncodeToString([]byte("bad")) + ".sig", base64.RawURLEncoding.EncodeToString([]byte("{}")) + ".forged"} {
		_, err := decodeVideoReview(tok)
		require.Error(t, err)
	}
	oldKey := artifactSweepSecretKey
	t.Cleanup(func() { artifactSweepSecretKey = oldKey })
	artifactSweepSecretKey = func() ([]byte, error) { return nil, os.ErrPermission }
	_, err = signVideoReview(videoReviewReceipt{})
	require.ErrorIs(t, err, os.ErrPermission)
	_, err = decodeVideoReview(base64.RawURLEncoding.EncodeToString([]byte("{}")) + ".sig")
	require.ErrorIs(t, err, os.ErrPermission)

	for _, fault := range []string{"destination-lstat", "source-open", "destination-open", "weak-after-preflight", "key", "nonregular"} {
		b, src, tgt := g4ColFixture(t)
		artifactSweepSecretKey = oldKey
		if fault == "key" {
			artifactSweepSecretKey = func() ([]byte, error) { return nil, os.ErrPermission }
		}
		lookups := 0
		col, err := inspectVideoCollision(t.Context(), g4ColFS(b, func(p string) (afero.File, error) {
			if fault == "source-open" && p == src || fault == "destination-open" && p == tgt {
				return nil, os.ErrPermission
			}
			f, e := b.Open(p)
			if e == nil && fault == "weak-after-preflight" && p == src {
				return &hookFile{File: f, onStat: func() (os.FileInfo, error) { i, er := f.Stat(); return weakIdentityInfo{i}, er }}, nil
			}
			return f, e
		}, func(p string) (os.FileInfo, bool, error) {
			if p == tgt && fault == "destination-lstat" {
				return nil, true, os.ErrPermission
			}
			info, f, e := b.(afero.Lstater).LstatIfPossible(p)
			if p == src {
				lookups++
				if fault == "weak-after-preflight" && lookups >= 4 && info != nil {
					info = weakIdentityInfo{info}
				}
			}
			if fault == "nonregular" && p == tgt && info != nil {
				info = symlinkModeInfo{info}
			}
			return info, f, e
		}), src, tgt, "scope")
		require.True(t, col != nil && col.ReviewToken == "" && ((fault == "weak-after-preflight" || fault == "nonregular") == (err == nil)))
	}
	artifactSweepSecretKey = oldKey

	for _, pt := range []string{"before", "source", "destination", "weak"} {
		b, src, tgt := g4ColFixture(t)
		fs := afero.Fs(b)
		if pt == "weak" {
			fs = &weakIdentityProbeFs{Fs: b, path: src}
		}
		tok := g4Ok(signVideoReview(videoReviewReceipt{Scope: "scope", Source: src, Destination: tgt, SourceFile: g4Ok(captureVideoReviewFile(t.Context(), fs, src)), DestinationFile: g4Ok(captureVideoReviewFile(t.Context(), fs, tgt))}))
		ctx, cancel := context.WithCancel(t.Context())
		if pt == "before" {
			cancel()
		}
		err := verifyVideoReview(ctx, g4ColFS(fs, func(p string) (afero.File, error) {
			if pt == "source" && p == src || pt == "destination" && p == tgt {
				cancel()
				return nil, context.Canceled
			}
			return fs.Open(p)
		}, nil), videocollision.Decision{Source: src, Destination: tgt, ReviewToken: tok}, src, tgt, "scope", tgt)
		cancel()
		require.True(t, (pt == "weak" && strings.Contains(err.Error(), "provable filesystem identities")) || errors.Is(err, context.Canceled))
	}

	for _, fault := range []string{"invalid-token", "missing", "denied", "cancelled", "different-info", "different-bytes", "no-context"} {
		st, b, src, tgt := g4ReviewedStage(t)
		info, p := g4Stat(t, b, src), src
		switch fault {
		case "invalid-token":
			d := st.original.Organize.VideoCollisionDecisions[src]
			d.ReviewToken = "invalid"
			st.original.Organize.VideoCollisionDecisions[src] = d
		case "missing":
			p += ".missing"
		case "denied":
			st.fs = g4FailOpen(b, "", os.ErrPermission)
		case "cancelled":
			ctx, cancel := context.WithCancel(t.Context())
			st.publishCtx, st.fs = ctx, g4ColFS(b, func(string) (afero.File, error) { cancel(); return nil, context.Canceled }, nil)
		case "different-info":
			info = g4Stat(t, b, tgt)
		case "different-bytes":
			p = tgt
		}
		err := st.verifyReviewedPayload(p, info)
		var c *videocollision.ConflictError
		require.True(t, (fault == "no-context" && err == nil) || (fault == "cancelled" && errors.Is(err, context.Canceled)) || (errors.As(err, &c) && c.Code == videoCollisionStaleCode))
	}

	for _, fault := range []string{"reviewed-inspect-error", "unreviewed-inspect-error", "unchanged", "unreviewed-new", "reviewed-missing", "unreviewed-missing"} {
		st, b, _, tgt := g4ReviewedStage(t)
		pubErr := errors.New("pub refused")
		if strings.HasPrefix(fault, "unreviewed") {
			st.original.Organize.VideoCollisionDecisions = nil
		}
		if strings.HasSuffix(fault, "inspect-error") {
			st.fs = g4FailLstat(b, tgt, os.ErrPermission)
		}
		if strings.HasSuffix(fault, "missing") {
			require.NoError(t, b.Remove(tgt))
		}
		err := st.refreshedVideoCollision(t.Context(), pubErr)
		var c *videocollision.ConflictError
		wantCode := map[string]string{"reviewed-inspect-error": videoCollisionStaleCode, "reviewed-missing": videoCollisionStaleCode, "unreviewed-new": "VIDEO_COLLISION_REFRESHED"}[fault]
		require.True(t, errors.Is(err, pubErr) && ((wantCode == "" && !errors.As(err, &c)) || (wantCode != "" && errors.As(err, &c) && c.Code == wantCode && (fault != "unreviewed-new" || c.Collision.ReviewToken != ""))))
	}

	st, b, src, _ := g4ReviewedStage(t)
	_, err = lstatReviewedVideo(g4ColFS(b, nil, func(p string) (os.FileInfo, bool, error) { i, e := b.Stat(p); return i, false, e }), src)
	require.ErrorContains(t, err, "no-follow")
	st.sourceIdentity = captureArtifactSourceIdentity(b, src, g4Stat(t, b, src))
	res, err := st.stagedVideoResident(src, src, true)
	var c *videocollision.ConflictError
	require.True(t, !res && errors.As(err, &c) && c.Code == videoCollisionStaleCode && c.Collision.Kind == videoCollisionKindSameFile)

	for _, tc := range []struct {
		k organizer.ConflictKind
		w string
	}{{organizer.ConflictDirectory, "directory"}, {organizer.ConflictSymlink, "symlink"}, {organizer.ConflictKind(99), "unknown"}} {
		fs, s, tg := g4ColFixture(t)
		ctr := filepath.Join(filepath.Dir(tg), "container")
		wfWrite(t, fs, ctr, "blocked container")
		col := videoContainerCollision(fs, &organizer.OrganizePlan{Conflicts: []organizer.PlanConflict{{Path: tg, Kind: organizer.ConflictDirectory}, {Path: "f", Kind: organizer.ConflictFile}, {Path: "d", Kind: organizer.ConflictDuplicate}, {Path: ctr, Kind: tc.k}}}, s, tg)
		require.True(t, col != nil && col.Kind == tc.w && col.SourceSize == int64(len("source video")) && col.DestinationSize == int64(len("blocked container")))
	}

	for _, fault := range []string{"readdir", "lstat", "nonregular", "collision-read"} {
		b, s, tg := g4ColFixture(t)
		sib, dst := filepath.Join(filepath.Dir(s), "ABC-123-cd2.mp4"), filepath.Join(filepath.Dir(tg), "target-cd2.mp4")
		g4WriteAll(t, b, map[string]string{sib: "part two", dst: "foreign part"})
		cols, err := inspectMultipartVideoCollisions(t.Context(), g4ColFS(b, func(p string) (afero.File, error) {
			if fault == "readdir" && p == filepath.Dir(s) || fault == "collision-read" && p == sib {
				return nil, os.ErrPermission
			}
			return b.Open(p)
		}, func(p string) (os.FileInfo, bool, error) {
			if p == sib && fault == "lstat" {
				return nil, true, os.ErrPermission
			}
			i, nf, e := b.(afero.Lstater).LstatIfPossible(p)
			if p == sib && fault == "nonregular" && i != nil {
				i = symlinkModeInfo{i}
			}
			return i, nf, e
		}), s, tg, "scope", nil)
		require.True(t, (fault == "nonregular" && err == nil && len(cols) == 0) || errors.Is(err, os.ErrPermission))
	}

	for _, fault := range []string{"plan", "container", "inspect", "multipart"} {
		b, s, tg := g4ColFixture(t)
		fs, strat := afero.Fs(b), &mockStrategyPlan{plan: &organizer.OrganizePlan{SourcePath: s, TargetPath: tg, TargetDir: filepath.Dir(tg), BaseFileName: "target"}}
		switch fault {
		case "plan":
			strat.err = os.ErrPermission
		case "container":
			strat.plan.Conflicts = []organizer.PlanConflict{{Path: filepath.Dir(tg), Kind: organizer.ConflictDirectory}}
		case "inspect":
			fs = g4FailOpen(b, "", os.ErrPermission)
		case "multipart":
			fs = g4FailOpen(b, filepath.Dir(s), os.ErrPermission)
		}
		out, err := newPreviewOrchestrator(fs, nil, PreviewConfig{ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy { return strat }}, nfo.NFONameConfig{}, nil, nil).Execute(t.Context(), PreviewCmd{Movie: &models.Movie{ID: "ABC-123"}, FileResults: []models.FileMatchInfo{{Path: s, Name: filepath.Base(s), Extension: ".mp4"}}, Destination: filepath.Dir(tg), OperationMode: operationmode.OperationModeOrganize, SkipNFO: true, SkipDownload: true})
		require.True(t, (fault == "container" && err == nil && len(out.VideoCollisions) == 1 && out.VideoCollisions[0].Kind == "directory") || (fault != "container" && errors.Is(err, os.ErrPermission) && out == nil))
	}
}
