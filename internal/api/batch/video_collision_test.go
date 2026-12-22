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
	"time"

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
	m := models.Movie{ID: id, ContentID: contentID, Title: "Synthetic"}
	_, err := deps.Repos.MovieRepo.Upsert(t.Context(), &m)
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

func TestIssue277HTTPReviewApplyAndPersistence(t *testing.T) {
	for _, policy := range []videocollision.Policy{videocollision.Fail, videocollision.Skip, videocollision.Replace} {
		for _, copyOnly := range []bool{true, false} {
			t.Run(string(policy)+map[bool]string{true: "/copy", false: "/move"}[copyOnly], func(t *testing.T) {
				root, out, deps, r := newCollisionEnv(t, "<ID>")
				stored := seedCollisionMovie(t, deps, "IPX-277", "ipx00277")
				src := filepath.Join(root, "input", "IPX-277-original.mp4")
				require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
				require.NoError(t, os.WriteFile(src, []byte("incoming video"), 0o644))
				job := deps.JobStore.CreateJobBatch([]string{src})
				setJobResult(job, src, &resultstore.MovieResult{ResultID: "review277", Status: models.JobStatusCompleted, Movie: stored, PersistedMovie: true, FileMatchInfo: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: stored.ID}})
				setJobStatus(job, models.JobStatusCompleted)
				base := "/batch/" + job.GetID()
				req := contracts.OrganizeRequest{Destination: out, CopyOnly: copyOnly, SkipNFO: true, SkipDownload: true}
				w := doJSON(t, r, http.MethodPost, base+"/video-collisions", req)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				review := mustUnmarshal[videoCollisionReport](t, w)
				require.Len(t, review.Items, 1)
				target := review.Items[0].Destination
				require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o755))
				require.NoError(t, os.WriteFile(target, []byte("foreign video"), 0o644))
				w = doJSON(t, r, http.MethodPost, base+"/video-collisions", req)
				require.Equal(t, 200, w.Code, w.Body.String())
				review = mustUnmarshal[videoCollisionReport](t, w)
				item := review.Items[0]
				require.Equal(t, 1, review.Unresolved)
				require.Equal(t, src, item.Source)
				require.Equal(t, "file", item.Kind)
				require.NotEmpty(t, item.ReviewToken)
				if policy == videocollision.Replace {
					forged := videocollision.Decision{Source: src, Destination: target, Policy: policy, ReviewToken: item.ReviewToken + "x"}
					req.VideoCollisionDecisions = map[string]videocollision.Decision{src: forged}
					require.Equal(t, 409, doJSON(t, r, http.MethodPost, base+"/organize", req).Code)
					forged.ReviewToken = item.ReviewToken
					req.VideoCollisionDecisions[src] = forged
					require.NoError(t, os.WriteFile(target, []byte("changed reviewed target"), 0o644))
					sw := doJSON(t, r, http.MethodPost, base+"/organize", req)
					require.Equal(t, 409, sw.Code, sw.Body.String())
					stale := mustUnmarshal[contracts.ErrorResponse](t, sw)
					require.Equal(t, "VIDEO_COLLISION_STALE", stale.Code)
					require.NotNil(t, stale.VideoCollisionReview)
					forged.ReviewToken = stale.VideoCollisionReview.Items[0].ReviewToken
					require.NotEqual(t, item.ReviewToken, forged.ReviewToken)
					req.VideoCollisionDecisions[src] = forged
				} else {
					req.VideoCollisionPolicy = policy
				}
				w = doJSON(t, r, http.MethodPost, base+"/organize", req)
				if policy == videocollision.Fail {
					require.Equal(t, 409, w.Code, w.Body.String())
					return
				}
				require.Equal(t, 200, w.Code, w.Body.String())
				require.NoError(t, job.Controller().Wait())
				status := job.GetStatus()
				require.Zero(t, status.Failed, "%+v", status.Results[src])
				require.Equal(t, models.JobStatusOrganized, status.Status)
				want, outcome := "foreign video", "skipped"
				if policy == videocollision.Replace {
					want, outcome = "incoming video", "replaced"
				}
				body, err := os.ReadFile(target)
				require.NoError(t, err)
				require.Equal(t, want, string(body))
				require.Equal(t, outcome, status.Results[src].VideoOutcome)
				if policy == videocollision.Skip || copyOnly {
					require.FileExists(t, src)
				} else {
					require.NoFileExists(t, src)
				}
				require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
				row, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
				require.NoError(t, err)
				decoded, errs := jobpersist.Decode(row)
				require.Empty(t, errs)
				require.Equal(t, outcome, decoded.Results[src].VideoOutcome)
			})
		}
	}
}

func TestIssue277HTTPTwoToOneRequiresExplicitSkip(t *testing.T) {
	for _, skipFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(skipFirst), func(t *testing.T) {
			root, out, deps, r := newCollisionEnv(t, "<ID>")
			stored := seedCollisionMovie(t, deps, "IPX-277", "two-to-one-277")
			sources := []string{filepath.Join(root, "a", "IPX-277.mp4"), filepath.Join(root, "b", "IPX-277.mp4")}
			for i, src := range sources {
				require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
				require.NoError(t, os.WriteFile(src, []byte(fmt.Sprintf("video-%d", i)), 0o644))
			}
			job := deps.JobStore.CreateJobBatch(sources)
			for i, src := range sources {
				setJobResult(job, src, &resultstore.MovieResult{ResultID: fmt.Sprintf("result%d", i), Status: models.JobStatusCompleted, Movie: stored.Clone(), PersistedMovie: true, FileMatchInfo: models.FileMatchInfo{Path: src, Name: filepath.Base(src), MovieID: stored.ID, Extension: ".mp4"}})
			}
			setJobStatus(job, models.JobStatusCompleted)
			base := "/batch/" + job.GetID()
			req := contracts.OrganizeRequest{Destination: out, SkipNFO: false, SkipDownload: true}
			w := doJSON(t, r, http.MethodPost, base+"/video-collisions", req)
			require.Equal(t, 200, w.Code, w.Body.String())
			report := mustUnmarshal[videoCollisionReport](t, w)
			require.Equal(t, 1, report.Unresolved)
			require.Equal(t, "duplicate", report.Items[1].Kind)
			require.Equal(t, 409, doJSON(t, r, http.MethodPost, base+"/organize", req).Code)
			idx := 1
			if skipFirst {
				idx = 0
			}
			sel := report.Items[idx]
			req.VideoCollisionDecisions = map[string]videocollision.Decision{sel.Source: {Source: sel.Source, Destination: sel.Destination, Policy: videocollision.Skip}}
			w = doJSON(t, r, http.MethodPost, base+"/video-collisions", req)
			require.Equal(t, 200, w.Code, w.Body.String())
			report = mustUnmarshal[videoCollisionReport](t, w)
			require.Zero(t, report.Unresolved)
			require.Equal(t, 1, report.New)
			require.Equal(t, 1, report.Skipped)
			require.Equal(t, 200, doJSON(t, r, http.MethodPost, base+"/organize", req).Code)
			require.NoError(t, job.Controller().Wait())
			require.Zero(t, job.GetStatus().Failed)
			require.Equal(t, "skipped", job.GetStatus().Results[sel.Source].VideoOutcome)
			require.FileExists(t, sel.Source)
			body, err := os.ReadFile(sel.Destination)
			require.NoError(t, err)
			require.Equal(t, fmt.Sprintf("video-%d", 1-idx), string(body))
			entries, err := os.ReadDir(filepath.Dir(sel.Destination))
			require.NoError(t, err)
			hasNFO := false
			for _, e := range entries {
				hasNFO = hasNFO || filepath.Ext(e.Name()) == ".nfo"
			}
			require.True(t, hasNFO)
			entries, err = os.ReadDir(filepath.Dir(sel.Source))
			require.NoError(t, err)
			for _, e := range entries {
				require.NotEqual(t, ".nfo", filepath.Ext(e.Name()))
			}
		})
	}
}

func issue277GenerationFixture(t *testing.T) (*core.APIDeps, *worker.BatchJob, *gin.Engine, contracts.OrganizeRequest, videocollision.Collision) {
	t.Helper()
	root, out, deps, r := newCollisionEnv(t, "<ID>")
	stored := seedCollisionMovie(t, deps, "IPX-277", "generation277")
	src := filepath.Join(root, "IPX-277-original.mp4")
	require.NoError(t, os.WriteFile(src, []byte("incoming"), 0o644))
	job := deps.JobStore.CreateJobBatch([]string{src})
	setJobResult(job, src, &resultstore.MovieResult{ResultID: "generation277", Status: models.JobStatusCompleted, Movie: stored, PersistedMovie: true, FileMatchInfo: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: stored.ID}})
	setJobStatus(job, models.JobStatusCompleted)
	req := contracts.OrganizeRequest{Destination: out, CopyOnly: true, SkipNFO: true, SkipDownload: true}
	w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/video-collisions", req)
	require.Equal(t, 200, w.Code, w.Body.String())
	report := mustUnmarshal[videoCollisionReport](t, w)
	require.Len(t, report.Items, 1)
	target := report.Items[0].Destination
	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o755))
	require.NoError(t, os.WriteFile(target, []byte("foreign"), 0o644))
	w = doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/video-collisions", req)
	require.Equal(t, 200, w.Code, w.Body.String())
	report = mustUnmarshal[videoCollisionReport](t, w)
	require.NotEmpty(t, report.Items[0].ReviewToken)
	return deps, job, r, req, report.Items[0]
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
			require.Equal(t, 200, doJSON(t, r, http.MethodPost, base+"/organize", skipped).Code)
			require.NoError(t, job.Controller().Wait())
			require.Equal(t, "skipped", job.GetStatus().Results[item.Source].VideoOutcome)
			require.Equal(t, gen+1, job.GetStatus().ApplyGeneration)
			setJobStatus(job, models.JobStatusCompleted)
			if expected {
				cur := job.GetStatus().ApplyGeneration
				req.ExpectedApplyGeneration = &cur
			}
			req.VideoCollisionDecisions = map[string]videocollision.Decision{item.Source: {Source: item.Source, Destination: item.Destination, Policy: videocollision.Replace, ReviewToken: item.ReviewToken}}
			w := doJSON(t, r, http.MethodPost, base+"/organize", req)
			require.Equal(t, 409, w.Code, w.Body.String())
			require.Equal(t, "VIDEO_COLLISION_STALE", mustUnmarshal[contracts.ErrorResponse](t, w).Code)
			after, err := os.Stat(item.Destination)
			require.NoError(t, err)
			require.True(t, os.SameFile(before, after))
			body, err := os.ReadFile(item.Destination)
			require.NoError(t, err)
			require.Equal(t, "foreign", string(body))
			w = doJSON(t, r, http.MethodPost, base+"/video-collisions", req)
			require.Equal(t, 200, w.Code, w.Body.String())
			refreshed := mustUnmarshal[videoCollisionReport](t, w)
			require.NotEqual(t, item.ReviewToken, refreshed.Items[0].ReviewToken)
			d := req.VideoCollisionDecisions[item.Source]
			d.ReviewToken = refreshed.Items[0].ReviewToken
			req.VideoCollisionDecisions[item.Source] = d
			require.Equal(t, 200, doJSON(t, r, http.MethodPost, base+"/organize", req).Code)
			require.NoError(t, job.Controller().Wait())
			require.Zero(t, job.GetStatus().Failed)
			require.Equal(t, "replaced", job.GetStatus().Results[item.Source].VideoOutcome)
			require.Equal(t, gen+2, job.GetStatus().ApplyGeneration)
		})
	}
}

type issue277InterveningApplyJob struct {
	worker.BatchJobInterface
	before func(context.Context, worker.ApplyPhaseConfig)
}

func (j issue277InterveningApplyJob) StartApply(ctx context.Context, cfg worker.ApplyPhaseConfig) error {
	j.before(ctx, cfg)
	return j.BatchJobInterface.StartApply(ctx, cfg)
}

func TestIssue277HTTPReviewAdmissionRaceWithoutExpectedGeneration(t *testing.T) {
	deps, job, r, req, item := issue277GenerationFixture(t)
	orig, ok := deps.JobStore.GetBatchJob(job.GetID())
	require.True(t, ok)
	deps.JobStore = &excludeEdgeStore{JobStoreInterface: deps.JobStore, job: issue277InterveningApplyJob{BatchJobInterface: orig, before: func(ctx context.Context, cfg worker.ApplyPhaseConfig) {
		require.NotNil(t, cfg.ExpectedApplyGeneration)
		require.Zero(t, *cfg.ExpectedApplyGeneration)
		skipped := cfg
		skipped.OrganizeOptions.VideoCollisionPolicy = videocollision.Skip
		skipped.ExpectedApplyGeneration, skipped.ApplyGenerationRef = nil, new(uint64)
		require.NoError(t, orig.StartApply(ctx, skipped))
		require.NoError(t, orig.Wait())
		require.Equal(t, uint64(1), job.GetStatus().ApplyGeneration)
	}}}
	req.VideoCollisionPolicy = videocollision.Skip
	w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/organize", req)
	require.Equal(t, 409, w.Code, w.Body.String())
	require.Equal(t, "APPLY_GENERATION_MISMATCH", mustUnmarshal[contracts.ErrorResponse](t, w).Code)
	require.Equal(t, uint64(1), job.GetStatus().ApplyGeneration)
	pr378AssertVideos(t, item)
}

func TestIssue277HTTPImplicitMultipartDuplicatePreflight(t *testing.T) {
	root, out, deps, r := newCollisionEnv(t, "shared")
	src, part, comp := filepath.Join(root, "a", "IPX-277.mp4"), filepath.Join(root, "a", "IPX-277-cd2.mp4"), filepath.Join(root, "b", "other.mp4")
	for p, b := range map[string]string{src: "primary", part: "part two", comp: "competitor"} {
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(b), 0o644))
	}
	job := deps.JobStore.CreateJobBatch([]string{src, comp})
	for p, id := range map[string]string{src: "IPX-277", comp: "IPX-277-cd2"} {
		stored := seedCollisionMovie(t, deps, id, id)
		setJobResult(job, p, &resultstore.MovieResult{ResultID: id, Status: models.JobStatusCompleted, Movie: stored, PersistedMovie: true, FileMatchInfo: models.FileMatchInfo{Path: p, Name: filepath.Base(p), MovieID: id, Extension: ".mp4"}})
	}
	setJobStatus(job, models.JobStatusCompleted)
	base := "/batch/" + job.GetID()
	req := contracts.OrganizeRequest{Destination: out, SkipNFO: true, SkipDownload: true}
	w := doJSON(t, r, http.MethodPost, base+"/video-collisions", req)
	require.Equal(t, 200, w.Code, w.Body.String())
	report := mustUnmarshal[videoCollisionReport](t, w)
	require.Equal(t, 1, report.Unresolved)
	var col videocollision.Collision
	for _, it := range report.Items {
		if it.Source == comp {
			col = it
		}
	}
	require.Equal(t, "duplicate", col.Kind)
	require.Equal(t, filepath.Join(out, "shared", "IPX-277-cd2.mp4"), col.Destination)
	require.Equal(t, 409, doJSON(t, r, http.MethodPost, base+"/organize", req).Code)
	req.VideoCollisionDecisions = map[string]videocollision.Decision{comp: {Source: comp, Destination: col.Destination, Policy: videocollision.Skip}}
	w = doJSON(t, r, http.MethodPost, base+"/video-collisions", req)
	require.Equal(t, 200, w.Code, w.Body.String())
	report = mustUnmarshal[videoCollisionReport](t, w)
	require.Zero(t, report.Unresolved)
	require.Equal(t, 2, report.New)
	require.Equal(t, 200, doJSON(t, r, http.MethodPost, base+"/organize", req).Code)
	require.NoError(t, job.Controller().Wait())
	require.Zero(t, job.GetStatus().Failed)
	body, err := os.ReadFile(col.Destination)
	require.NoError(t, err)
	require.Equal(t, "part two", string(body))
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
		t.Run(name, func(t *testing.T) {
			require.Error(t, fn(&contracts.ReviewApplyOverrides{VideoCollisionPolicy: &bad}))
			require.Error(t, fn(&contracts.ReviewApplyOverrides{VideoCollisionDecisions: map[string]videocollision.Decision{"source": {Policy: bad}}}))
		})
	}
}

func TestPR378CollisionOverrideResolution(t *testing.T) {
	snap := core.NewSnapshotForTesting(core.NewAPIRuntime(nil), core.APIConfig{})
	dir := t.TempDir()
	dec := videocollision.Decision{Source: filepath.Join(dir, "source.mp4"), Destination: filepath.Join(dir, "target.mp4"), Policy: videocollision.Skip}
	skip := videocollision.Skip
	for _, tc := range []struct {
		name    string
		req     contracts.OrganizeRequest
		wantErr string
	}{
		{"nested policy", contracts.OrganizeRequest{Overrides: &contracts.ReviewApplyOverrides{VideoCollisionPolicy: &skip}}, ""},
		{"matching policies", contracts.OrganizeRequest{VideoCollisionPolicy: skip, Overrides: &contracts.ReviewApplyOverrides{VideoCollisionPolicy: &skip}}, ""},
		{"contradictory policy", contracts.OrganizeRequest{VideoCollisionPolicy: videocollision.Fail, Overrides: &contracts.ReviewApplyOverrides{VideoCollisionPolicy: &skip}}, "contradictory video_collision_policy"},
		{"nested decisions", contracts.OrganizeRequest{Overrides: &contracts.ReviewApplyOverrides{VideoCollisionDecisions: map[string]videocollision.Decision{dec.Source: dec}}}, ""},
		{"duplicate decisions", contracts.OrganizeRequest{VideoCollisionDecisions: map[string]videocollision.Decision{dec.Source: dec}, Overrides: &contracts.ReviewApplyOverrides{VideoCollisionDecisions: map[string]videocollision.Decision{dec.Source: dec}}}, "must be supplied once"},
		{"invalid policy", contracts.OrganizeRequest{VideoCollisionPolicy: "unsafe"}, "invalid video_collision_policy"},
		{"invalid decision policy", contracts.OrganizeRequest{VideoCollisionDecisions: map[string]videocollision.Decision{dec.Source: {Source: dec.Source, Destination: dec.Destination, Policy: "unsafe"}}}, "invalid video_collision_policy"},
		{"mismatched source", contracts.OrganizeRequest{VideoCollisionDecisions: map[string]videocollision.Decision{filepath.Join(dir, "other.mp4"): dec}}, "invalid video collision decision path"},
		{"empty destination", contracts.OrganizeRequest{VideoCollisionDecisions: map[string]videocollision.Decision{dec.Source: {Source: dec.Source, Policy: skip}}}, "invalid video collision decision path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.req.OperationMode = string(operationmode.OperationModeInPlace)
			cfg, err := resolveOrganizeApplyConfig(snap, &stubControlledJob{}, tc.req)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Nil(t, cfg.OnPhaseComplete)
				return
			}
			require.NoError(t, err)
			if tc.req.Overrides.VideoCollisionPolicy != nil {
				require.Equal(t, skip, cfg.OrganizeOptions.VideoCollisionPolicy)
			} else {
				require.Equal(t, dec, cfg.OrganizeOptions.VideoCollisionDecisions[dec.Source])
			}
			require.Equal(t, "stub-job", cfg.OrganizeOptions.VideoCollisionScope)
		})
	}
	require.NoError(t, validateVideoCollisionOverrides(nil))
	base := applyplan.Default(applyplan.VideoOperationOrganize, "/destination")
	eff, err := effectiveFromOverrides(base, &contracts.ReviewApplyOverrides{VideoCollisionPolicy: &skip})
	require.NoError(t, err)
	require.Equal(t, skip, eff.Plan.VideoCollisionPolicy)
	require.Equal(t, videocollision.Fail, base.VideoCollisionPolicy)
}

func TestPR378CollisionReviewEndpointErrors(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "unknown.mp4")
	decisions := map[string]videocollision.Decision{src: {Source: src, Destination: filepath.Join(dir, "target.mp4"), Policy: videocollision.Skip}}
	unknownBody, err := json.Marshal(contracts.OrganizeRequest{OperationMode: string(operationmode.OperationModeInPlace), VideoCollisionDecisions: decisions})
	require.NoError(t, err)
	var decoded contracts.OrganizeRequest
	require.NoError(t, json.Unmarshal(unknownBody, &decoded))
	require.Equal(t, decisions, decoded.VideoCollisionDecisions)
	for _, tc := range []struct {
		name, body, suffix, wantError string
		badFactory                    bool
		wantStatus                    int
	}{
		{"malformed", "{", "", "unexpected EOF", false, http.StatusBadRequest},
		{"missing job", "{}", "missing", jobNotFoundMessage, false, http.StatusNotFound},
		{"factory unavailable", "{}", "", factoryUnavailableMessage, true, http.StatusServiceUnavailable},
		{"bad config", `{"video_collision_policy":"unsafe","operation_mode":"in-place"}`, "", "invalid video_collision_policy", false, http.StatusBadRequest},
		{"unknown decision", string(unknownBody), "", "video decision source is not in this job: " + src, false, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			require.Equal(t, tc.wantStatus, w.Code, w.Body.String())
			require.Contains(t, mustUnmarshal[contracts.ErrorResponse](t, w).Error, tc.wantError)
			require.Zero(t, job.GetStatus().ApplyGeneration)
			require.Empty(t, job.GetStatus().Results)
		})
	}
}

type pr378ReviewJob struct {
	worker.BatchJobInterface
	status *worker.BatchJobStatus
}

func (j pr378ReviewJob) GetStatus() *worker.BatchJobStatus { return j.status }

func mustPR378Job(t *testing.T, deps *core.APIDeps, id string) worker.BatchJobInterface {
	t.Helper()
	job, ok := deps.GetJobStore().GetBatchJob(id)
	require.True(t, ok)
	return job
}

func pr378AssertVideos(t *testing.T, item videocollision.Collision) {
	t.Helper()
	for p, want := range map[string]string{item.Source: "incoming", item.Destination: "foreign"} {
		body, err := os.ReadFile(p)
		require.NoError(t, err)
		require.Equal(t, want, string(body))
	}
}

func TestPR378CollisionReviewSelection(t *testing.T) {
	deps, job, _, req, item := issue277GenerationFixture(t)
	snap := testkit.GetTestRuntime(deps).Snapshot()
	cfg, err := resolveOrganizeApplyConfig(snap, mustPR378Job(t, deps, job.GetID()), req)
	require.NoError(t, err)
	status := job.GetStatus()
	orig := status.Results[item.Source]
	status.Results["/nil"] = nil
	status.Results["/no-movie"] = &resultstore.MovieResult{}
	status.Results["/pending"] = &resultstore.MovieResult{Movie: orig.Movie, Status: models.JobStatusPending}
	status.Results["/excluded"] = orig
	status.Results["/not-retried"] = orig
	status.Excluded = map[string]bool{"/excluded": true}
	cfg.RetryFilePaths = []string{item.Source, "/pending"}
	wrapped := pr378ReviewJob{BatchJobInterface: mustPR378Job(t, deps, job.GetID()), status: status}
	report, err := reviewVideoCollisions(t.Context(), snap, wrapped, cfg)
	require.NoError(t, err)
	require.Len(t, report.Items, 1)
	require.Equal(t, item.Source, report.Items[0].Source)
	require.Equal(t, 1, report.Unresolved)
	cfg.OrganizeOptions.Skip = true
	report, err = reviewVideoCollisions(t.Context(), nil, nil, cfg)
	require.NoError(t, err)
	require.Empty(t, report.Items)
	cfg.OrganizeOptions.Skip = false
	badDeps := createTestDeps(t, badRegexConfig(), "")
	report, err = reviewVideoCollisions(t.Context(), testkit.GetTestRuntime(badDeps).Snapshot(), wrapped, cfg)
	require.ErrorContains(t, err, "workflow factory not available")
	require.Nil(t, report)
	pr378AssertVideos(t, item)
}

func TestPR378CollisionReviewStaleDecision(t *testing.T) {
	deps, job, r, req, item := issue277GenerationFixture(t)
	req.VideoCollisionDecisions = map[string]videocollision.Decision{item.Source: {Source: item.Source, Destination: item.Destination + ".old", Policy: videocollision.Skip}}
	w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/organize", req)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	out := mustUnmarshal[contracts.ErrorResponse](t, w)
	require.Equal(t, "VIDEO_COLLISION_STALE", out.Code)
	require.NotNil(t, out.VideoCollisionReview)
	require.Equal(t, 1, out.VideoCollisionReview.Unresolved)
	require.Equal(t, videoCollisionKindStale, out.VideoCollisionReview.Items[0].Kind)
	require.Zero(t, mustPR378Job(t, deps, job.GetID()).GetStatus().ApplyGeneration)
	pr378AssertVideos(t, item)
}

func TestPR378CollisionReviewAuthorityAndPreviewErrors(t *testing.T) {
	for _, mode := range []string{"authority", "preview", "empty preview"} {
		t.Run(mode, func(t *testing.T) {
			deps, job, r, req, item := issue277GenerationFixture(t)
			orig := job.GetStatus().Results[item.Source]
			want := ""
			switch mode {
			case "authority":
				st := job.GetStatus()
				st.Results[item.Source].ResultID = "missing-result"
				deps.JobStore = &excludeEdgeStore{JobStoreInterface: deps.JobStore, job: pr378ReviewJob{BatchJobInterface: mustPR378Job(t, deps, job.GetID()), status: st}}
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
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.Contains(t, mustUnmarshal[contracts.ErrorResponse](t, w).Error, want)
			require.Zero(t, job.GetStatus().ApplyGeneration)
			body, err := os.ReadFile(item.Destination)
			require.NoError(t, err)
			require.Equal(t, "foreign", string(body))
		})
	}
}

func TestPR378CollisionReviewMissingSourceRetry(t *testing.T) {
	deps, job, _, req, item := issue277GenerationFixture(t)
	require.NoError(t, os.Remove(item.Source))
	snap := testkit.GetTestRuntime(deps).Snapshot()
	ctrl := mustPR378Job(t, deps, job.GetID())
	cfg, err := resolveOrganizeApplyConfig(snap, ctrl, req)
	require.NoError(t, err)
	report, err := reviewVideoCollisions(t.Context(), snap, ctrl, cfg)
	require.NoError(t, err)
	require.Empty(t, report.Items)
	cfg.OrganizeOptions.VideoCollisionPolicy = videocollision.Skip
	report, err = reviewVideoCollisions(t.Context(), snap, ctrl, cfg)
	require.NoError(t, err)
	require.Equal(t, 1, report.SameFile)
	require.Zero(t, report.Skipped)
	require.Equal(t, videoCollisionKindSameFile, report.Items[0].Kind)
	body, err := os.ReadFile(item.Destination)
	require.NoError(t, err)
	require.Equal(t, "foreign", string(body))
}

func TestPR378SkippedCallbackGenerationOwnership(t *testing.T) {
	rt, conns := setupWSHub(t)
	job := &stubControlledJob{status: &worker.BatchJobStatus{ApplyGeneration: 99, TotalFiles: 3, Completed: 2, Failed: 1}}
	snap := core.NewSnapshotForTesting(rt, core.APIConfig{})
	cfgs := make([]worker.ApplyPhaseConfig, 2)
	for i := range cfgs {
		var err error
		cfgs[i], err = resolveOrganizeApplyConfig(snap, job, contracts.OrganizeRequest{OperationMode: string(operationmode.OperationModeInPlace)})
		require.NoError(t, err)
		atomic.StoreUint64(cfgs[i].ApplyGenerationRef, uint64(i+7))
	}
	for i, cfg := range cfgs {
		cfg.OnFileSkipped("/skipped.mp4")
		cfg.OnPhaseComplete(2, 1)
		for _, status := range []websocket.ProgressStatus{"skipped", websocket.ProgressStatusOrganizeCompleted} {
			require.NoError(t, conns.clientConn.SetReadDeadline(time.Now().Add(2*time.Second)))
			data, err := readUntilMessage(conns.clientConn, "stub-job")
			require.NoError(t, err)
			var msg websocket.ProgressMessage
			require.NoError(t, json.Unmarshal(data, &msg))
			require.Equal(t, status, msg.Status)
			require.Equal(t, uint64(i+7), msg.ApplyGeneration)
			require.Equal(t, 3, msg.TotalFiles)
			if status == "skipped" {
				require.Equal(t, "/skipped.mp4", msg.FilePath)
			} else {
				require.Equal(t, "BATCH_COMPLETED_WITH_SKIPS", msg.MessageCode)
				require.Equal(t, "Applied 1 files, 1 skipped, 1 failed", msg.Message)
				require.Equal(t, float64(1), msg.MessageArgs["skipped"])
			}
		}
	}
}

func TestPR378MultipartCollisionReports(t *testing.T) {
	for _, scenario := range []string{"foreign sibling", "resident siblings", "duplicate siblings"} {
		t.Run(scenario, func(t *testing.T) {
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
				files[second] = "second primary"
				files[filepath.Join(root, "b", movie.ID+"-cd2.mp4")] = "second part"
			}
			if scenario == "foreign sibling" {
				files[filepath.Join(out, movie.ID, movie.ID+"-cd2.mp4")] = "foreign part"
			}
			for p, b := range files {
				require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
				require.NoError(t, os.WriteFile(p, []byte(b), 0o644))
			}
			job := deps.JobStore.CreateJobBatch(sources)
			for _, p := range sources {
				setJobResult(job, p, &resultstore.MovieResult{ResultID: p, Status: models.JobStatusCompleted, Movie: movie, PersistedMovie: true, FileMatchInfo: models.FileMatchInfo{Path: p, Name: filepath.Base(p), Extension: ".mp4", MovieID: movie.ID}})
			}
			setJobStatus(job, models.JobStatusCompleted)
			req := contracts.OrganizeRequest{Destination: out, SkipNFO: true, SkipDownload: true}
			url := "/batch/" + job.GetID() + "/video-collisions"
			w := doJSON(t, r, http.MethodPost, url, req)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			report := mustUnmarshal[videoCollisionReport](t, w)
			switch scenario {
			case "foreign sibling":
				require.Len(t, report.Items, 2)
				require.Equal(t, 1, report.New)
				require.Equal(t, 1, report.Unresolved)
				require.Equal(t, "multipart", report.Items[0].Kind)
				require.Equal(t, src, report.Items[0].SelectedSource)
				require.Empty(t, report.Items[0].ReviewToken)
				req.VideoCollisionPolicy = videocollision.Skip
				sw := doJSON(t, r, http.MethodPost, url, req)
				require.Equal(t, http.StatusOK, sw.Code, sw.Body.String())
				skipped := mustUnmarshal[videoCollisionReport](t, sw)
				require.Len(t, skipped.Items, 1)
				require.Equal(t, src, skipped.Items[0].Source)
				require.Equal(t, 1, skipped.Skipped)
				require.Zero(t, skipped.Unresolved)
			case "resident siblings":
				require.Len(t, report.Items, 2)
				require.Equal(t, 2, report.SameFile)
				require.Zero(t, report.New)
				require.Zero(t, report.Unresolved)
				for _, it := range report.Items {
					require.Equal(t, videoCollisionKindSameFile, it.Kind)
					require.Equal(t, it.Source, it.Destination)
				}
			case "duplicate siblings":
				require.Len(t, report.Items, 4)
				require.Equal(t, 2, report.New)
				require.Equal(t, 2, report.Unresolved)
				require.Equal(t, "duplicate", report.Items[2].Kind)
				require.Equal(t, sources[1], report.Items[2].SelectedSource)
				require.Equal(t, "duplicate", report.Items[3].Kind)
				require.Equal(t, sources[1], report.Items[3].Source)
			}
			for p, want := range files {
				body, err := os.ReadFile(p)
				require.NoError(t, err)
				require.Equal(t, want, string(body))
			}
			require.Zero(t, job.GetStatus().ApplyGeneration)
			require.Zero(t, report.Replaced)
		})
	}
}
