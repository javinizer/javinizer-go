package batch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/videocollision"
	"github.com/javinizer/javinizer-go/internal/websocket"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func seedCollisionMovie(t *testing.T, deps *core.APIDeps, id, contentID string) *models.Movie {
	t.Helper()
	_, err := deps.Repos.MovieRepo.Upsert(t.Context(), &models.Movie{ID: id, ContentID: contentID, Title: "Synthetic"})
	require.NoError(t, err)
	stored, err := deps.Repos.MovieRepo.FindByContentID(t.Context(), contentID)
	require.NoError(t, err)
	return stored
}

func newCollisionEnv(t *testing.T, folderFmt string) (string, string, *core.APIDeps, *gin.Engine) {
	t.Helper()
	root := t.TempDir()
	out := filepath.Join(root, "output")
	require.NoError(t, os.MkdirAll(out, 0o755))
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{root}
	cfg.Output.Template.FolderFormat, cfg.Output.Template.FileFormat, cfg.Output.Template.SubfolderFormat = folderFmt, "<ID>", nil
	cfg.Output.Operation.RenameFile, cfg.Output.Operation.AllowRevert = true, false
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	r := gin.New()
	r.POST("/batch/:id/video-collisions", videoCollisionReview(rt))
	r.POST("/batch/:id/organize", organizeJob(rt))
	return root, out, deps, r
}

func seedCollisionResult(job *worker.BatchJob, src, rid string, m *models.Movie) {
	setJobResult(job, src, &resultstore.MovieResult{
		ResultID: rid, Status: models.JobStatusCompleted, Movie: m, PersistedMovie: true,
		FileMatchInfo: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: m.ID},
	})
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, want, string(body))
}

func mustPR378Job(t *testing.T, deps *core.APIDeps, id string) worker.BatchJobInterface {
	t.Helper()
	job, ok := deps.GetJobStore().GetBatchJob(id)
	require.True(t, ok)
	return job
}

func pr378AssertVideos(t *testing.T, item videocollision.Collision) {
	t.Helper()
	assertFileContent(t, item.Source, "incoming")
	assertFileContent(t, item.Destination, "foreign")
}

func issue277GenerationFixture(t *testing.T) (*core.APIDeps, *worker.BatchJob, *gin.Engine, contracts.OrganizeRequest, videocollision.Collision) {
	t.Helper()
	root, out, deps, r := newCollisionEnv(t, "<ID>")
	stored := seedCollisionMovie(t, deps, "IPX-277", "generation277")
	src := seedFile(t, filepath.Join(root, "IPX-277-original.mp4"), "incoming")
	job := deps.JobStore.CreateJobBatch([]string{src})
	seedCollisionResult(job, src, "generation277", stored)
	setJobStatus(job, models.JobStatusCompleted)
	req := contracts.OrganizeRequest{Destination: out, CopyOnly: true, SkipNFO: true, SkipDownload: true}
	report := postJSON[videoCollisionReport](t, r, "/batch/"+job.GetID()+"/video-collisions", req)
	require.Len(t, report.Items, 1)
	seedFile(t, report.Items[0].Destination, "foreign")
	report = postJSON[videoCollisionReport](t, r, "/batch/"+job.GetID()+"/video-collisions", req)
	require.NotEmpty(t, report.Items[0].ReviewToken)
	return deps, job, r, req, report.Items[0]
}

func TestIssue277HTTPReviewApplyAndPersistence(t *testing.T) {
	for _, policy := range []videocollision.Policy{videocollision.Fail, videocollision.Skip, videocollision.Replace} {
		for _, copyOnly := range []bool{true, false} {
			t.Run(string(policy)+map[bool]string{true: "/copy", false: "/move"}[copyOnly], func(t *testing.T) {
				root, out, deps, r := newCollisionEnv(t, "<ID>")
				stored := seedCollisionMovie(t, deps, "IPX-277", "ipx00277")
				src := seedFile(t, filepath.Join(root, "input", "IPX-277-original.mp4"), "incoming video")
				job := deps.JobStore.CreateJobBatch([]string{src})
				seedCollisionResult(job, src, "review277", stored)
				setJobStatus(job, models.JobStatusCompleted)
				base := "/batch/" + job.GetID()
				req := contracts.OrganizeRequest{Destination: out, CopyOnly: copyOnly, SkipNFO: true, SkipDownload: true}
				target := postJSON[videoCollisionReport](t, r, base+"/video-collisions", req).Items[0].Destination
				seedFile(t, target, "foreign video")
				review := postJSON[videoCollisionReport](t, r, base+"/video-collisions", req)
				item := review.Items[0]
				require.True(t, review.Unresolved == 1 && item.Source == src && item.Kind == "file" && item.ReviewToken != "")
				if policy == videocollision.Replace {
					forged := videocollision.Decision{Source: src, Destination: target, Policy: policy, ReviewToken: item.ReviewToken + "x"}
					req.VideoCollisionDecisions = map[string]videocollision.Decision{src: forged}
					require.Equal(t, 409, doJSON(t, r, http.MethodPost, base+"/organize", req).Code)
					forged.ReviewToken = item.ReviewToken
					req.VideoCollisionDecisions[src] = forged
					require.NoError(t, os.WriteFile(target, []byte("changed reviewed target"), 0o644))
					sw := doJSON(t, r, http.MethodPost, base+"/organize", req)
					stale := mustUnmarshal[contracts.ErrorResponse](t, sw)
					require.True(t, sw.Code == 409 && stale.Code == "VIDEO_COLLISION_STALE" && stale.VideoCollisionReview != nil && stale.VideoCollisionReview.Items[0].ReviewToken != item.ReviewToken)
					forged.ReviewToken = stale.VideoCollisionReview.Items[0].ReviewToken
					req.VideoCollisionDecisions[src] = forged
				} else {
					req.VideoCollisionPolicy = policy
				}
				w := doJSON(t, r, http.MethodPost, base+"/organize", req)
				if policy == videocollision.Fail {
					require.Equal(t, 409, w.Code, w.Body.String())
					return
				}
				require.True(t, w.Code == 200 && job.Controller().Wait() == nil && job.GetStatus().Failed == 0 && job.GetStatus().Status == models.JobStatusOrganized)
				want, outcome := "foreign video", "skipped"
				if policy == videocollision.Replace {
					want, outcome = "incoming video", "replaced"
				}
				assertFileContent(t, target, want)
				require.Equal(t, outcome, job.GetStatus().Results[src].VideoOutcome)
				if policy == videocollision.Skip || copyOnly {
					require.FileExists(t, src)
				} else {
					require.NoFileExists(t, src)
				}
				require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
				row, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
				require.NoError(t, err)
				decoded, errs := jobpersist.Decode(row)
				require.True(t, len(errs) == 0 && decoded.Results[src].VideoOutcome == outcome)
			})
		}
	}
}

func TestIssue277HTTPTwoToOneRequiresExplicitSkip(t *testing.T) {
	for _, skipFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(skipFirst), func(t *testing.T) {
			root, out, deps, r := newCollisionEnv(t, "<ID>")
			stored := seedCollisionMovie(t, deps, "IPX-277", "two-to-one-277")
			sources := []string{seedFile(t, filepath.Join(root, "a", "IPX-277.mp4"), "video-0"), seedFile(t, filepath.Join(root, "b", "IPX-277.mp4"), "video-1")}
			job := deps.JobStore.CreateJobBatch(sources)
			for i, src := range sources {
				seedCollisionResult(job, src, fmt.Sprintf("result%d", i), stored.Clone())
			}
			setJobStatus(job, models.JobStatusCompleted)
			base := "/batch/" + job.GetID()
			req := contracts.OrganizeRequest{Destination: out, SkipNFO: false, SkipDownload: true}
			report := postJSON[videoCollisionReport](t, r, base+"/video-collisions", req)
			require.True(t, report.Unresolved == 1 && report.Items[1].Kind == "duplicate" && doJSON(t, r, http.MethodPost, base+"/organize", req).Code == 409)
			idx := 1
			if skipFirst {
				idx = 0
			}
			sel := report.Items[idx]
			req.VideoCollisionDecisions = map[string]videocollision.Decision{sel.Source: {Source: sel.Source, Destination: sel.Destination, Policy: videocollision.Skip}}
			report = postJSON[videoCollisionReport](t, r, base+"/video-collisions", req)
			require.True(t, report.Unresolved == 0 && report.New == 1 && report.Skipped == 1 && doJSON(t, r, http.MethodPost, base+"/organize", req).Code == 200 && job.Controller().Wait() == nil)
			require.True(t, job.GetStatus().Failed == 0 && job.GetStatus().Results[sel.Source].VideoOutcome == "skipped")
			require.FileExists(t, sel.Source)
			assertFileContent(t, sel.Destination, fmt.Sprintf("video-%d", 1-idx))
			nfos, _ := filepath.Glob(filepath.Join(filepath.Dir(sel.Destination), "*.nfo"))
			srcNFOs, _ := filepath.Glob(filepath.Join(filepath.Dir(sel.Source), "*.nfo"))
			require.True(t, len(nfos) > 0 && len(srcNFOs) == 0)
		})
	}
}

func TestIssue277HTTPApplyGenerationInvalidatesReview(t *testing.T) {
	for _, expected := range []bool{false, true} {
		t.Run(map[bool]string{false: "omitted expected generation", true: "current expected generation"}[expected], func(t *testing.T) {
			_, job, r, req, item := issue277GenerationFixture(t)
			base := "/batch/" + job.GetID()
			before, err := os.Stat(item.Destination)
			require.NoError(t, err)
			gen := job.GetStatus().ApplyGeneration
			skipped := req
			skipped.VideoCollisionPolicy = videocollision.Skip
			require.True(t, doJSON(t, r, http.MethodPost, base+"/organize", skipped).Code == 200 && job.Controller().Wait() == nil)
			require.True(t, job.GetStatus().Results[item.Source].VideoOutcome == "skipped" && job.GetStatus().ApplyGeneration == gen+1)
			setJobStatus(job, models.JobStatusCompleted)
			if expected {
				cur := job.GetStatus().ApplyGeneration
				req.ExpectedApplyGeneration = &cur
			}
			req.VideoCollisionDecisions = map[string]videocollision.Decision{item.Source: {Source: item.Source, Destination: item.Destination, Policy: videocollision.Replace, ReviewToken: item.ReviewToken}}
			w := doJSON(t, r, http.MethodPost, base+"/organize", req)
			require.True(t, w.Code == 409 && mustUnmarshal[contracts.ErrorResponse](t, w).Code == "VIDEO_COLLISION_STALE")
			after, err := os.Stat(item.Destination)
			require.NoError(t, err)
			require.True(t, os.SameFile(before, after))
			assertFileContent(t, item.Destination, "foreign")
			refreshed := postJSON[videoCollisionReport](t, r, base+"/video-collisions", req)
			require.NotEqual(t, item.ReviewToken, refreshed.Items[0].ReviewToken)
			d := req.VideoCollisionDecisions[item.Source]
			d.ReviewToken = refreshed.Items[0].ReviewToken
			req.VideoCollisionDecisions[item.Source] = d
			require.True(t, doJSON(t, r, http.MethodPost, base+"/organize", req).Code == 200 && job.Controller().Wait() == nil)
			require.True(t, job.GetStatus().Failed == 0 && job.GetStatus().Results[item.Source].VideoOutcome == "replaced" && job.GetStatus().ApplyGeneration == gen+2)
		})
	}
}

func TestIssue277HTTPReviewAdmissionRaceWithoutExpectedGeneration(t *testing.T) {
	deps, job, r, req, item := issue277GenerationFixture(t)
	orig := mustPR378Job(t, deps, job.GetID())
	deps.JobStore = &stubJobStore{JobStoreInterface: deps.JobStore, job: wrapApplyJob{
		BatchJobInterface: orig,
		startApplyFn: func(ctx context.Context, cfg worker.ApplyPhaseConfig) error {
			require.True(t, cfg.ExpectedApplyGeneration != nil && *cfg.ExpectedApplyGeneration == 0)
			skipped := cfg
			skipped.OrganizeOptions.VideoCollisionPolicy, skipped.ExpectedApplyGeneration, skipped.ApplyGenerationRef = videocollision.Skip, nil, new(uint64)
			require.True(t, orig.StartApply(ctx, skipped) == nil && orig.Wait() == nil && job.GetStatus().ApplyGeneration == 1)
			return orig.StartApply(ctx, cfg)
		},
	}}
	req.VideoCollisionPolicy = videocollision.Skip
	w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/organize", req)
	require.True(t, w.Code == 409 && mustUnmarshal[contracts.ErrorResponse](t, w).Code == "APPLY_GENERATION_MISMATCH" && job.GetStatus().ApplyGeneration == 1)
	pr378AssertVideos(t, item)
}

func TestIssue277HTTPImplicitMultipartDuplicatePreflight(t *testing.T) {
	root, out, deps, r := newCollisionEnv(t, "shared")
	src := seedFile(t, filepath.Join(root, "a", "IPX-277.mp4"), "primary")
	part := seedFile(t, filepath.Join(root, "a", "IPX-277-cd2.mp4"), "part two")
	comp := seedFile(t, filepath.Join(root, "b", "other.mp4"), "competitor")
	job := deps.JobStore.CreateJobBatch([]string{src, comp})
	for p, id := range map[string]string{src: "IPX-277", comp: "IPX-277-cd2"} {
		seedCollisionResult(job, p, id, seedCollisionMovie(t, deps, id, id))
	}
	setJobStatus(job, models.JobStatusCompleted)
	base := "/batch/" + job.GetID()
	req := contracts.OrganizeRequest{Destination: out, SkipNFO: true, SkipDownload: true}
	report := postJSON[videoCollisionReport](t, r, base+"/video-collisions", req)
	require.Equal(t, 1, report.Unresolved)
	var col videocollision.Collision
	for _, it := range report.Items {
		if it.Source == comp {
			col = it
		}
	}
	require.True(t, col.Kind == "duplicate" && col.Destination == filepath.Join(out, "shared", "IPX-277-cd2.mp4") && doJSON(t, r, http.MethodPost, base+"/organize", req).Code == 409)
	req.VideoCollisionDecisions = map[string]videocollision.Decision{comp: {Source: comp, Destination: col.Destination, Policy: videocollision.Skip}}
	report = postJSON[videoCollisionReport](t, r, base+"/video-collisions", req)
	require.True(t, report.Unresolved == 0 && report.New == 2 && doJSON(t, r, http.MethodPost, base+"/organize", req).Code == 200 && job.Controller().Wait() == nil && job.GetStatus().Failed == 0)
	assertFileContent(t, col.Destination, "part two")
	require.FileExists(t, comp)
	require.NoFileExists(t, part)
}

func TestIssue277AllReviewContractsRejectInvalidPolicy(t *testing.T) {
	bad := videocollision.Policy("keep-both")
	for name, fn := range map[string]func(*contracts.ReviewApplyOverrides) error{
		"organize": func(ov *contracts.ReviewApplyOverrides) error {
			_, err := reviewOverridesForOrganize(contracts.OrganizeRequest{Overrides: ov})
			return err
		},
		"preview": func(ov *contracts.ReviewApplyOverrides) error {
			_, err := reviewOverridesForPreview(contracts.OrganizePreviewRequest{Overrides: ov})
			return err
		},
		"update": func(ov *contracts.ReviewApplyOverrides) error {
			_, err := reviewOverridesForUpdate(contracts.UpdateRequest{Overrides: ov})
			return err
		},
	} {
		require.Error(t, fn(&contracts.ReviewApplyOverrides{VideoCollisionPolicy: &bad}), name)
		require.Error(t, fn(&contracts.ReviewApplyOverrides{VideoCollisionDecisions: map[string]videocollision.Decision{"source": {Policy: bad}}}), name)
	}
}

func TestPR378CollisionContracts(t *testing.T) {
	t.Run("override resolution", func(t *testing.T) {
		snap := core.NewSnapshotForTesting(core.NewAPIRuntime(nil), core.APIConfig{})
		dir, skip := t.TempDir(), videocollision.Skip
		dec := videocollision.Decision{Source: filepath.Join(dir, "source.mp4"), Destination: filepath.Join(dir, "target.mp4"), Policy: skip}
		for _, tc := range []struct {
			name, wantErr string
			req           contracts.OrganizeRequest
		}{
			{"nested policy", "", contracts.OrganizeRequest{Overrides: &contracts.ReviewApplyOverrides{VideoCollisionPolicy: &skip}}},
			{"matching", "", contracts.OrganizeRequest{VideoCollisionPolicy: skip, Overrides: &contracts.ReviewApplyOverrides{VideoCollisionPolicy: &skip}}},
			{"contradictory", "contradictory video_collision_policy", contracts.OrganizeRequest{VideoCollisionPolicy: videocollision.Fail, Overrides: &contracts.ReviewApplyOverrides{VideoCollisionPolicy: &skip}}},
			{"nested dec", "", contracts.OrganizeRequest{Overrides: &contracts.ReviewApplyOverrides{VideoCollisionDecisions: map[string]videocollision.Decision{dec.Source: dec}}}},
			{"dup dec", "must be supplied once", contracts.OrganizeRequest{VideoCollisionDecisions: map[string]videocollision.Decision{dec.Source: dec}, Overrides: &contracts.ReviewApplyOverrides{VideoCollisionDecisions: map[string]videocollision.Decision{dec.Source: dec}}}},
			{"bad policy", "invalid video_collision_policy", contracts.OrganizeRequest{VideoCollisionPolicy: "unsafe"}},
			{"bad dec policy", "invalid video_collision_policy", contracts.OrganizeRequest{VideoCollisionDecisions: map[string]videocollision.Decision{dec.Source: {Source: dec.Source, Destination: dec.Destination, Policy: "unsafe"}}}},
			{"bad src", "invalid video collision decision path", contracts.OrganizeRequest{VideoCollisionDecisions: map[string]videocollision.Decision{filepath.Join(dir, "other.mp4"): dec}}},
			{"empty dest", "invalid video collision decision path", contracts.OrganizeRequest{VideoCollisionDecisions: map[string]videocollision.Decision{dec.Source: {Source: dec.Source, Policy: skip}}}},
		} {
			tc.req.OperationMode = string(operationmode.OperationModeInPlace)
			cfg, err := resolveOrganizeApplyConfig(snap, &stubBatchJob{}, tc.req)
			if tc.wantErr != "" {
				require.True(t, err != nil && cfg.OnPhaseComplete == nil, tc.name)
				require.ErrorContains(t, err, tc.wantErr)
				continue
			}
			require.NoError(t, err, tc.name)
			if tc.req.Overrides.VideoCollisionPolicy != nil {
				require.Equal(t, skip, cfg.OrganizeOptions.VideoCollisionPolicy)
			} else {
				require.Equal(t, dec, cfg.OrganizeOptions.VideoCollisionDecisions[dec.Source])
			}
			require.Equal(t, "stub-job", cfg.OrganizeOptions.VideoCollisionScope)
		}
		require.NoError(t, validateVideoCollisionOverrides(nil))
		base := applyplan.Default(applyplan.VideoOperationOrganize, "/destination")
		eff, err := effectiveFromOverrides(base, &contracts.ReviewApplyOverrides{VideoCollisionPolicy: &skip})
		require.True(t, err == nil && eff.Plan.VideoCollisionPolicy == skip && base.VideoCollisionPolicy == videocollision.Fail)
	})
	t.Run("endpoint errors", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "unknown.mp4")
		decisions := map[string]videocollision.Decision{src: {Source: src, Destination: filepath.Join(dir, "target.mp4"), Policy: videocollision.Skip}}
		unknownBody, err := json.Marshal(contracts.OrganizeRequest{OperationMode: string(operationmode.OperationModeInPlace), VideoCollisionDecisions: decisions})
		require.NoError(t, err)
		var decoded contracts.OrganizeRequest
		require.NoError(t, json.Unmarshal(unknownBody, &decoded))
		require.Equal(t, decisions, decoded.VideoCollisionDecisions)
		for _, tc := range []struct {
			body, suffix, wantError string
			badFactory              bool
			wantStatus              int
		}{
			{"{", "", "unexpected EOF", false, 400},
			{"{}", "missing", jobNotFoundMessage, false, 404},
			{"{}", "", factoryUnavailableMessage, true, 503},
			{`{"video_collision_policy":"unsafe","operation_mode":"in-place"}`, "", "invalid video_collision_policy", false, 400},
			{string(unknownBody), "", "video decision source is not in this job: " + src, false, 400},
		} {
			cfg := config.DefaultConfig(nil, nil)
			if tc.badFactory {
				cfg = badRegexConfig()
			}
			deps := createTestDeps(t, cfg, "")
			job := deps.JobStore.CreateJobBatch(nil)
			setJobStatus(job, models.JobStatusCompleted)
			id := job.GetID()
			if tc.suffix != "" {
				id = tc.suffix
			}
			w := doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/video-collisions", videoCollisionReview(testkit.GetTestRuntime(deps))), http.MethodPost, "/batch/"+id+"/video-collisions", tc.body)
			require.True(t, w.Code == tc.wantStatus && job.GetStatus().ApplyGeneration == 0 && len(job.GetStatus().Results) == 0)
			require.Contains(t, mustUnmarshal[contracts.ErrorResponse](t, w).Error, tc.wantError)
		}
	})
	t.Run("selection, stale, missing source, skipped callback", func(t *testing.T) {
		deps, job, r, req, item := issue277GenerationFixture(t)
		snap, ctrl := testkit.GetTestRuntime(deps).Snapshot(), mustPR378Job(t, deps, job.GetID())
		cfg, err := resolveOrganizeApplyConfig(snap, ctrl, req)
		require.NoError(t, err)
		status := job.GetStatus()
		orig := status.Results[item.Source]
		status.Results["/nil"], status.Results["/no-movie"], status.Results["/pending"] = nil, &resultstore.MovieResult{}, &resultstore.MovieResult{Movie: orig.Movie, Status: models.JobStatusPending}
		status.Results["/excluded"], status.Results["/not-retried"], status.Excluded = orig, orig, map[string]bool{"/excluded": true}
		cfg.RetryFilePaths = []string{item.Source, "/pending"}
		wrapped := wrapStatusJob{BatchJobInterface: ctrl, status: status}
		report, err := reviewVideoCollisions(t.Context(), snap, wrapped, cfg)
		require.True(t, err == nil && len(report.Items) == 1 && report.Items[0].Source == item.Source && report.Unresolved == 1)
		cfg.OrganizeOptions.Skip = true
		report, err = reviewVideoCollisions(t.Context(), nil, nil, cfg)
		require.True(t, err == nil && len(report.Items) == 0)
		cfg.OrganizeOptions.Skip = false
		report, err = reviewVideoCollisions(t.Context(), testkit.GetTestRuntime(createTestDeps(t, badRegexConfig(), "")).Snapshot(), wrapped, cfg)
		require.True(t, report == nil && err != nil)
		require.ErrorContains(t, err, "workflow factory not available")
		pr378AssertVideos(t, item)

		staleReq := req
		staleReq.VideoCollisionDecisions = map[string]videocollision.Decision{item.Source: {Source: item.Source, Destination: item.Destination + ".old", Policy: videocollision.Skip}}
		w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/organize", staleReq)
		out := mustUnmarshal[contracts.ErrorResponse](t, w)
		require.True(t, w.Code == 409 && out.Code == "VIDEO_COLLISION_STALE" && out.VideoCollisionReview != nil && out.VideoCollisionReview.Unresolved == 1 && out.VideoCollisionReview.Items[0].Kind == videoCollisionKindStale && ctrl.GetStatus().ApplyGeneration == 0)
		pr378AssertVideos(t, item)

		require.NoError(t, os.Remove(item.Source))
		cfg, err = resolveOrganizeApplyConfig(snap, ctrl, req)
		require.NoError(t, err)
		report, err = reviewVideoCollisions(t.Context(), snap, ctrl, cfg)
		require.True(t, err == nil && len(report.Items) == 0)
		cfg.OrganizeOptions.VideoCollisionPolicy = videocollision.Skip
		report, err = reviewVideoCollisions(t.Context(), snap, ctrl, cfg)
		require.True(t, err == nil && report.SameFile == 1 && report.Skipped == 0 && report.Items[0].Kind == videoCollisionKindSameFile)
		assertFileContent(t, item.Destination, "foreign")

		rt, conns := setupWSHub(t)
		sjob := &stubBatchJob{status: &worker.BatchJobStatus{ApplyGeneration: 99, TotalFiles: 3, Completed: 2, Failed: 1}}
		ssnap := core.NewSnapshotForTesting(rt, core.APIConfig{})
		cfgs := make([]worker.ApplyPhaseConfig, 2)
		for i := range cfgs {
			cfgs[i], err = resolveOrganizeApplyConfig(ssnap, sjob, contracts.OrganizeRequest{OperationMode: string(operationmode.OperationModeInPlace)})
			require.NoError(t, err)
			atomic.StoreUint64(cfgs[i].ApplyGenerationRef, uint64(i+7))
		}
		for i, c := range cfgs {
			c.OnFileSkipped("/skipped.mp4")
			c.OnPhaseComplete(2, 1)
			for _, st := range []websocket.ProgressStatus{"skipped", websocket.ProgressStatusOrganizeCompleted} {
				msg := readWSProgress(t, conns.clientConn, "stub-job")
				require.True(t, msg.Status == st && msg.ApplyGeneration == uint64(i+7) && msg.TotalFiles == 3)
				if st == "skipped" {
					require.Equal(t, "/skipped.mp4", msg.FilePath)
				} else {
					require.True(t, msg.MessageCode == "BATCH_COMPLETED_WITH_SKIPS" && msg.Message == "Applied 1 files, 1 skipped, 1 failed" && msg.MessageArgs["skipped"] == float64(1))
				}
			}
		}
	})
	t.Run("authority and preview errors", func(t *testing.T) {
		for _, mode := range []string{"authority", "preview", "empty preview"} {
			deps, job, r, req, item := issue277GenerationFixture(t)
			orig, want := job.GetStatus().Results[item.Source], ""
			switch mode {
			case "authority":
				st := job.GetStatus()
				st.Results[item.Source].ResultID = "missing-result"
				deps.JobStore = &stubJobStore{JobStoreInterface: deps.JobStore, job: wrapStatusJob{BatchJobInterface: mustPR378Job(t, deps, job.GetID()), status: st}}
				want = "Result missing-result not found"
			case "preview":
				require.NoError(t, os.Remove(item.Source))
				require.NoError(t, os.Mkdir(item.Source, 0o755))
				want = "video review requires a regular file: " + item.Source
			case "empty preview":
				orig.FileMatchInfo.Path = ""
				setJobResult(job, item.Source, orig)
				req.OperationMode = string(operationmode.OperationModeInPlace)
				want = "cannot resolve planned video destination"
			}
			w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/organize", req)
			require.True(t, w.Code == 400 && job.GetStatus().ApplyGeneration == 0)
			require.Contains(t, mustUnmarshal[contracts.ErrorResponse](t, w).Error, want)
			assertFileContent(t, item.Destination, "foreign")
		}
	})
	t.Run("multipart collision reports", func(t *testing.T) {
		for _, scenario := range []string{"foreign sibling", "resident siblings", "duplicate siblings"} {
			root, out, deps, r := newCollisionEnv(t, "<ID>")
			movie := seedCollisionMovie(t, deps, "IPX-277", "multipart-pr378")
			srcDir := filepath.Join(root, "a")
			if scenario == "resident siblings" {
				srcDir = filepath.Join(out, movie.ID)
			}
			src, sib := filepath.Join(srcDir, movie.ID+".mp4"), filepath.Join(srcDir, movie.ID+"-cd2.mp4")
			files := map[string]string{src: "primary", sib: "part two"}
			sources := []string{src}
			if scenario == "duplicate siblings" {
				second := filepath.Join(root, "b", movie.ID+".mp4")
				sources = append(sources, second)
				files[second], files[filepath.Join(root, "b", movie.ID+"-cd2.mp4")] = "second primary", "second part"
			} else if scenario == "foreign sibling" {
				files[filepath.Join(out, movie.ID, movie.ID+"-cd2.mp4")] = "foreign part"
			}
			for p, b := range files {
				seedFile(t, p, b)
			}
			job := deps.JobStore.CreateJobBatch(sources)
			for _, p := range sources {
				seedCollisionResult(job, p, p, movie)
			}
			setJobStatus(job, models.JobStatusCompleted)
			req := contracts.OrganizeRequest{Destination: out, SkipNFO: true, SkipDownload: true}
			url := "/batch/" + job.GetID() + "/video-collisions"
			report := postJSON[videoCollisionReport](t, r, url, req)
			switch scenario {
			case "foreign sibling":
				require.True(t, len(report.Items) == 2 && report.New == 1 && report.Unresolved == 1 && report.Items[0].Kind == "multipart" && report.Items[0].SelectedSource == src && report.Items[0].ReviewToken == "")
				req.VideoCollisionPolicy = videocollision.Skip
				skipped := postJSON[videoCollisionReport](t, r, url, req)
				require.True(t, len(skipped.Items) == 1 && skipped.Items[0].Source == src && skipped.Skipped == 1 && skipped.Unresolved == 0)
			case "resident siblings":
				require.True(t, len(report.Items) == 2 && report.SameFile == 2 && report.New == 0 && report.Unresolved == 0)
				for _, it := range report.Items {
					require.True(t, it.Kind == videoCollisionKindSameFile && it.Source == it.Destination)
				}
			case "duplicate siblings":
				require.True(t, len(report.Items) == 4 && report.New == 2 && report.Unresolved == 2 && report.Items[2].Kind == "duplicate" && report.Items[2].SelectedSource == sources[1] && report.Items[3].Kind == "duplicate" && report.Items[3].Source == sources[1])
			}
			for p, want := range files {
				assertFileContent(t, p, want)
			}
			require.True(t, job.GetStatus().ApplyGeneration == 0 && report.Replaced == 0)
		}
	})
}
