package batch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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

func TestIssue277HTTPReviewApplyAndPersistence(t *testing.T) {
	for _, policy := range []videocollision.Policy{videocollision.Fail, videocollision.Skip, videocollision.Replace} {
		for _, copyOnly := range []bool{true, false} {
			t.Run(string(policy)+map[bool]string{true: "/copy", false: "/move"}[copyOnly], func(t *testing.T) {
				cfg := config.DefaultConfig(nil, nil)
				root := t.TempDir()
				input := filepath.Join(root, "input")
				output := filepath.Join(root, "output")
				require.NoError(t, os.MkdirAll(input, 0755))
				require.NoError(t, os.MkdirAll(output, 0755))
				cfg.API.Security.AllowedDirectories = []string{root}
				cfg.Output.Template.FolderFormat = "<ID>"
				cfg.Output.Template.FileFormat = "<ID>"
				cfg.Output.Template.SubfolderFormat = nil
				cfg.Output.Operation.RenameFile = true
				cfg.Output.Operation.AllowRevert = false
				deps := createTestDeps(t, cfg, "")
				rt := testkit.GetTestRuntime(deps)
				movie := models.Movie{ID: "IPX-277", ContentID: "ipx00277", Title: "Synthetic"}
				_, err := deps.Repos.MovieRepo.Upsert(t.Context(), &movie)
				require.NoError(t, err)
				stored, err := deps.Repos.MovieRepo.FindByContentID(t.Context(), movie.ContentID)
				require.NoError(t, err)
				source := filepath.Join(input, "IPX-277-original.mp4")
				require.NoError(t, os.WriteFile(source, []byte("incoming video"), 0644))
				job := deps.JobStore.CreateJobBatch([]string{source})
				setJobResult(job, source, &resultstore.MovieResult{ResultID: "review277", Status: models.JobStatusCompleted, Movie: stored, PersistedMovie: true, FileMatchInfo: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4", MovieID: movie.ID}})
				setJobStatus(job, models.JobStatusCompleted)
				router := gin.New()
				router.POST("/batch/:id/video-collisions", videoCollisionReview(rt))
				router.POST("/batch/:id/organize", organizeJob(rt))
				base := "/batch/" + job.GetID()
				req := contracts.OrganizeRequest{Destination: output, CopyOnly: copyOnly, SkipNFO: true, SkipDownload: true}
				response := doJSON(t, router, http.MethodPost, base+"/video-collisions", req)
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
				var review videoCollisionReport
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &review))
				require.Len(t, review.Items, 1)
				target := review.Items[0].Destination
				require.NoError(t, os.MkdirAll(filepath.Dir(target), 0755))
				require.NoError(t, os.WriteFile(target, []byte("foreign video"), 0644))
				response = doJSON(t, router, http.MethodPost, base+"/video-collisions", req)
				require.Equal(t, 200, response.Code, response.Body.String())
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &review))
				require.Equal(t, 1, review.Unresolved)
				item := review.Items[0]
				require.Equal(t, source, item.Source)
				require.Equal(t, "file", item.Kind)
				require.NotEmpty(t, item.ReviewToken)
				if policy == videocollision.Replace {
					forged := videocollision.Decision{Source: source, Destination: target, Policy: policy, ReviewToken: item.ReviewToken + "x"}
					req.VideoCollisionDecisions = map[string]videocollision.Decision{source: forged}
					response = doJSON(t, router, http.MethodPost, base+"/organize", req)
					require.Equal(t, 409, response.Code, response.Body.String())
					forged.ReviewToken = item.ReviewToken
					req.VideoCollisionDecisions[source] = forged
					require.NoError(t, os.WriteFile(target, []byte("changed reviewed target"), 0644))
					response = doJSON(t, router, http.MethodPost, base+"/organize", req)
					require.Equal(t, 409, response.Code, response.Body.String())
					var stale contracts.ErrorResponse
					require.NoError(t, json.Unmarshal(response.Body.Bytes(), &stale))
					require.Equal(t, "VIDEO_COLLISION_STALE", stale.Code)
					require.NotNil(t, stale.VideoCollisionReview)
					forged.ReviewToken = stale.VideoCollisionReview.Items[0].ReviewToken
					require.NotEqual(t, item.ReviewToken, forged.ReviewToken)
					req.VideoCollisionDecisions[source] = forged
				} else {
					req.VideoCollisionPolicy = policy
				}
				response = doJSON(t, router, http.MethodPost, base+"/organize", req)
				if policy == videocollision.Fail {
					require.Equal(t, 409, response.Code, response.Body.String())
					return
				}
				require.Equal(t, 200, response.Code, response.Body.String())
				require.NoError(t, job.Controller().Wait())
				status := job.GetStatus()
				require.Equal(t, 0, status.Failed, "%+v", status.Results[source])
				require.Equal(t, models.JobStatusOrganized, status.Status)
				want := "foreign video"
				outcome := "skipped"
				if policy == videocollision.Replace {
					want = "incoming video"
					outcome = "replaced"
				}
				body, err := os.ReadFile(target)
				require.NoError(t, err)
				require.Equal(t, want, string(body))
				require.Equal(t, outcome, status.Results[source].VideoOutcome)
				if policy == videocollision.Skip || copyOnly {
					require.FileExists(t, source)
				} else {
					require.NoFileExists(t, source)
				}
				require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
				row, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
				require.NoError(t, err)
				decoded, errs := jobpersist.Decode(row)
				require.Empty(t, errs)
				require.Equal(t, outcome, decoded.Results[source].VideoOutcome)
			})
		}
	}
}

func TestIssue277HTTPTwoToOneRequiresExplicitSkip(t *testing.T) {
	for _, skipFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(skipFirst), func(t *testing.T) {
			root := t.TempDir()
			output := filepath.Join(root, "output")
			require.NoError(t, os.MkdirAll(output, 0755))
			cfg := config.DefaultConfig(nil, nil)
			cfg.API.Security.AllowedDirectories = []string{root}
			cfg.Output.Template.FolderFormat = "<ID>"
			cfg.Output.Template.FileFormat = "<ID>"
			cfg.Output.Template.SubfolderFormat = nil
			deps := createTestDeps(t, cfg, "")
			rt := testkit.GetTestRuntime(deps)
			movie := models.Movie{ID: "IPX-277", ContentID: "two-to-one-277", Title: "Synthetic"}
			_, err := deps.Repos.MovieRepo.Upsert(t.Context(), &movie)
			require.NoError(t, err)
			stored, err := deps.Repos.MovieRepo.FindByContentID(t.Context(), movie.ContentID)
			require.NoError(t, err)
			sources := []string{filepath.Join(root, "a", "IPX-277.mp4"), filepath.Join(root, "b", "IPX-277.mp4")}
			for i, source := range sources {
				require.NoError(t, os.MkdirAll(filepath.Dir(source), 0755))
				require.NoError(t, os.WriteFile(source, []byte(fmt.Sprintf("video-%d", i)), 0644))
			}
			job := deps.JobStore.CreateJobBatch(sources)
			for i, source := range sources {
				setJobResult(job, source, &resultstore.MovieResult{ResultID: fmt.Sprintf("result%d", i), Status: models.JobStatusCompleted, Movie: stored.Clone(), PersistedMovie: true, FileMatchInfo: models.FileMatchInfo{Path: source, Name: filepath.Base(source), MovieID: movie.ID, Extension: ".mp4"}})
			}
			setJobStatus(job, models.JobStatusCompleted)
			router := gin.New()
			router.POST("/batch/:id/video-collisions", videoCollisionReview(rt))
			router.POST("/batch/:id/organize", organizeJob(rt))
			base := "/batch/" + job.GetID()
			req := contracts.OrganizeRequest{Destination: output, SkipNFO: false, SkipDownload: true}
			response := doJSON(t, router, http.MethodPost, base+"/video-collisions", req)
			require.Equal(t, 200, response.Code, response.Body.String())
			var report videoCollisionReport
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &report))
			require.Equal(t, 1, report.Unresolved)
			require.Equal(t, "duplicate", report.Items[1].Kind)
			response = doJSON(t, router, http.MethodPost, base+"/organize", req)
			require.Equal(t, 409, response.Code, response.Body.String())
			skipIndex := 1
			if skipFirst {
				skipIndex = 0
			}
			selected := report.Items[skipIndex]
			req.VideoCollisionDecisions = map[string]videocollision.Decision{selected.Source: {Source: selected.Source, Destination: selected.Destination, Policy: videocollision.Skip}}
			response = doJSON(t, router, http.MethodPost, base+"/video-collisions", req)
			require.Equal(t, 200, response.Code, response.Body.String())
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &report))
			require.Zero(t, report.Unresolved)
			require.Equal(t, 1, report.New)
			require.Equal(t, 1, report.Skipped)
			response = doJSON(t, router, http.MethodPost, base+"/organize", req)
			require.Equal(t, 200, response.Code, response.Body.String())
			require.NoError(t, job.Controller().Wait())
			status := job.GetStatus()
			require.Zero(t, status.Failed, "%+v", status.Results)
			require.Equal(t, "skipped", status.Results[selected.Source].VideoOutcome)
			require.FileExists(t, selected.Source)
			body, err := os.ReadFile(selected.Destination)
			require.NoError(t, err)
			require.Equal(t, fmt.Sprintf("video-%d", 1-skipIndex), string(body))
			entries, err := os.ReadDir(filepath.Dir(selected.Destination))
			require.NoError(t, err)
			hasNFO := false
			for _, entry := range entries {
				if filepath.Ext(entry.Name()) == ".nfo" {
					hasNFO = true
				}
			}
			require.True(t, hasNFO)
			entries, err = os.ReadDir(filepath.Dir(selected.Source))
			require.NoError(t, err)
			for _, entry := range entries {
				require.NotEqual(t, ".nfo", filepath.Ext(entry.Name()))
			}
		})
	}
}

func issue277GenerationFixture(t *testing.T) (*core.APIDeps, *worker.BatchJob, *gin.Engine, contracts.OrganizeRequest, videocollision.Collision) {
	t.Helper()
	root := t.TempDir()
	output := filepath.Join(root, "output")
	require.NoError(t, os.MkdirAll(output, 0755))
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{root}
	cfg.Output.Template.FolderFormat = "<ID>"
	cfg.Output.Template.FileFormat = "<ID>"
	cfg.Output.Template.SubfolderFormat = nil
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	movie := models.Movie{ID: "IPX-277", ContentID: "generation277", Title: "Synthetic"}
	_, err := deps.Repos.MovieRepo.Upsert(t.Context(), &movie)
	require.NoError(t, err)
	stored, err := deps.Repos.MovieRepo.FindByContentID(t.Context(), movie.ContentID)
	require.NoError(t, err)
	source := filepath.Join(root, "IPX-277-original.mp4")
	require.NoError(t, os.WriteFile(source, []byte("incoming"), 0644))
	job := deps.JobStore.CreateJobBatch([]string{source})
	setJobResult(job, source, &resultstore.MovieResult{ResultID: "generation277", Status: models.JobStatusCompleted, Movie: stored, PersistedMovie: true, FileMatchInfo: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4", MovieID: movie.ID}})
	setJobStatus(job, models.JobStatusCompleted)
	router := gin.New()
	router.POST("/batch/:id/video-collisions", videoCollisionReview(rt))
	router.POST("/batch/:id/organize", organizeJob(rt))
	req := contracts.OrganizeRequest{Destination: output, CopyOnly: true, SkipNFO: true, SkipDownload: true}
	response := doJSON(t, router, http.MethodPost, "/batch/"+job.GetID()+"/video-collisions", req)
	require.Equal(t, 200, response.Code, response.Body.String())
	var report videoCollisionReport
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &report))
	require.Len(t, report.Items, 1)
	target := report.Items[0].Destination
	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0755))
	require.NoError(t, os.WriteFile(target, []byte("foreign"), 0644))
	response = doJSON(t, router, http.MethodPost, "/batch/"+job.GetID()+"/video-collisions", req)
	require.Equal(t, 200, response.Code, response.Body.String())
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &report))
	require.NotEmpty(t, report.Items[0].ReviewToken)
	return deps, job, router, req, report.Items[0]
}

func TestIssue277HTTPApplyGenerationInvalidatesReview(t *testing.T) {
	for _, expected := range []bool{false, true} {
		t.Run(map[bool]string{false: "omitted expected generation", true: "current expected generation"}[expected], func(t *testing.T) {
			_, job, router, req, item := issue277GenerationFixture(t)
			base := "/batch/" + job.GetID()
			before, err := os.Stat(item.Destination)
			require.NoError(t, err)
			generation := job.GetStatus().ApplyGeneration
			skipped := req
			skipped.VideoCollisionPolicy = videocollision.Skip
			response := doJSON(t, router, http.MethodPost, base+"/organize", skipped)
			require.Equal(t, 200, response.Code, response.Body.String())
			require.NoError(t, job.Controller().Wait())
			require.Equal(t, "skipped", job.GetStatus().Results[item.Source].VideoOutcome)
			require.Equal(t, generation+1, job.GetStatus().ApplyGeneration)
			setJobStatus(job, models.JobStatusCompleted)
			if expected {
				current := job.GetStatus().ApplyGeneration
				req.ExpectedApplyGeneration = &current
			}
			req.VideoCollisionDecisions = map[string]videocollision.Decision{item.Source: {Source: item.Source, Destination: item.Destination, Policy: videocollision.Replace, ReviewToken: item.ReviewToken}}
			response = doJSON(t, router, http.MethodPost, base+"/organize", req)
			require.Equal(t, 409, response.Code, response.Body.String())
			var stale contracts.ErrorResponse
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &stale))
			require.Equal(t, "VIDEO_COLLISION_STALE", stale.Code)
			after, err := os.Stat(item.Destination)
			require.NoError(t, err)
			require.True(t, os.SameFile(before, after))
			body, err := os.ReadFile(item.Destination)
			require.NoError(t, err)
			require.Equal(t, "foreign", string(body))
			response = doJSON(t, router, http.MethodPost, base+"/video-collisions", req)
			require.Equal(t, 200, response.Code, response.Body.String())
			var refreshed videoCollisionReport
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &refreshed))
			require.NotEqual(t, item.ReviewToken, refreshed.Items[0].ReviewToken)
			decision := req.VideoCollisionDecisions[item.Source]
			decision.ReviewToken = refreshed.Items[0].ReviewToken
			req.VideoCollisionDecisions[item.Source] = decision
			response = doJSON(t, router, http.MethodPost, base+"/organize", req)
			require.Equal(t, 200, response.Code, response.Body.String())
			require.NoError(t, job.Controller().Wait())
			require.Zero(t, job.GetStatus().Failed)
			require.Equal(t, "replaced", job.GetStatus().Results[item.Source].VideoOutcome)
			require.Equal(t, generation+2, job.GetStatus().ApplyGeneration)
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
	deps, job, router, req, item := issue277GenerationFixture(t)
	original, ok := deps.JobStore.GetBatchJob(job.GetID())
	require.True(t, ok)
	deps.JobStore = &excludeEdgeStore{JobStoreInterface: deps.JobStore, job: issue277InterveningApplyJob{BatchJobInterface: original, before: func(ctx context.Context, cfg worker.ApplyPhaseConfig) {
		require.NotNil(t, cfg.ExpectedApplyGeneration)
		require.Equal(t, uint64(0), *cfg.ExpectedApplyGeneration)
		skipped := cfg
		skipped.OrganizeOptions.VideoCollisionPolicy = videocollision.Skip
		skipped.ExpectedApplyGeneration = nil
		skipped.ApplyGenerationRef = new(uint64)
		require.NoError(t, original.StartApply(ctx, skipped))
		require.NoError(t, original.Wait())
		require.Equal(t, uint64(1), job.GetStatus().ApplyGeneration)
	}}}
	req.VideoCollisionPolicy = videocollision.Skip
	response := doJSON(t, router, http.MethodPost, "/batch/"+job.GetID()+"/organize", req)
	require.Equal(t, 409, response.Code, response.Body.String())
	var conflict contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &conflict))
	require.Equal(t, "APPLY_GENERATION_MISMATCH", conflict.Code)
	require.Equal(t, uint64(1), job.GetStatus().ApplyGeneration)
	body, err := os.ReadFile(item.Destination)
	require.NoError(t, err)
	require.Equal(t, "foreign", string(body))
	body, err = os.ReadFile(item.Source)
	require.NoError(t, err)
	require.Equal(t, "incoming", string(body))
}

func TestIssue277HTTPImplicitMultipartDuplicatePreflight(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	require.NoError(t, os.MkdirAll(output, 0755))
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{root}
	cfg.Output.Template.FolderFormat = "shared"
	cfg.Output.Template.FileFormat = "<ID>"
	cfg.Output.Template.SubfolderFormat = nil
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	source := filepath.Join(root, "a", "IPX-277.mp4")
	part := filepath.Join(root, "a", "IPX-277-cd2.mp4")
	competitor := filepath.Join(root, "b", "other.mp4")
	for path, body := range map[string]string{source: "primary", part: "part two", competitor: "competitor"} {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
		require.NoError(t, os.WriteFile(path, []byte(body), 0644))
	}
	job := deps.JobStore.CreateJobBatch([]string{source, competitor})
	for path, id := range map[string]string{source: "IPX-277", competitor: "IPX-277-cd2"} {
		movie := models.Movie{ID: id, ContentID: id, Title: "Synthetic"}
		_, err := deps.Repos.MovieRepo.Upsert(t.Context(), &movie)
		require.NoError(t, err)
		stored, err := deps.Repos.MovieRepo.FindByContentID(t.Context(), movie.ContentID)
		require.NoError(t, err)
		setJobResult(job, path, &resultstore.MovieResult{ResultID: id, Status: models.JobStatusCompleted, Movie: stored, PersistedMovie: true, FileMatchInfo: models.FileMatchInfo{Path: path, Name: filepath.Base(path), MovieID: id, Extension: ".mp4"}})
	}
	setJobStatus(job, models.JobStatusCompleted)
	router := gin.New()
	router.POST("/batch/:id/video-collisions", videoCollisionReview(rt))
	router.POST("/batch/:id/organize", organizeJob(rt))
	base := "/batch/" + job.GetID()
	req := contracts.OrganizeRequest{Destination: output, SkipNFO: true, SkipDownload: true}
	response := doJSON(t, router, http.MethodPost, base+"/video-collisions", req)
	require.Equal(t, 200, response.Code, response.Body.String())
	var report videoCollisionReport
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &report))
	require.Equal(t, 1, report.Unresolved)
	var collision videocollision.Collision
	for _, item := range report.Items {
		if item.Source == competitor {
			collision = item
		}
	}
	require.Equal(t, "duplicate", collision.Kind)
	require.Equal(t, filepath.Join(output, "shared", "IPX-277-cd2.mp4"), collision.Destination)
	response = doJSON(t, router, http.MethodPost, base+"/organize", req)
	require.Equal(t, 409, response.Code, response.Body.String())
	req.VideoCollisionDecisions = map[string]videocollision.Decision{competitor: {Source: competitor, Destination: collision.Destination, Policy: videocollision.Skip}}
	response = doJSON(t, router, http.MethodPost, base+"/video-collisions", req)
	require.Equal(t, 200, response.Code, response.Body.String())
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &report))
	require.Zero(t, report.Unresolved)
	require.Equal(t, 2, report.New)
	response = doJSON(t, router, http.MethodPost, base+"/organize", req)
	require.Equal(t, 200, response.Code, response.Body.String())
	require.NoError(t, job.Controller().Wait())
	require.Zero(t, job.GetStatus().Failed)
	body, err := os.ReadFile(collision.Destination)
	require.NoError(t, err)
	require.Equal(t, "part two", string(body))
	require.FileExists(t, competitor)
	require.NoFileExists(t, part)
}

func TestIssue277AllReviewContractsRejectInvalidPolicy(t *testing.T) {
	bad := videocollision.Policy("keep-both")
	contractsByName := map[string]func(*contracts.ReviewApplyOverrides) error{
		"organize": func(overrides *contracts.ReviewApplyOverrides) error {
			_, err := reviewOverridesForOrganize(contracts.OrganizeRequest{Overrides: overrides})
			return err
		},
		"preview": func(overrides *contracts.ReviewApplyOverrides) error {
			_, err := reviewOverridesForPreview(contracts.OrganizePreviewRequest{Overrides: overrides})
			return err
		},
		"update": func(overrides *contracts.ReviewApplyOverrides) error {
			_, err := reviewOverridesForUpdate(contracts.UpdateRequest{Overrides: overrides})
			return err
		},
	}
	for name, validate := range contractsByName {
		t.Run(name, func(t *testing.T) {
			require.Error(t, validate(&contracts.ReviewApplyOverrides{VideoCollisionPolicy: &bad}))
			require.Error(t, validate(&contracts.ReviewApplyOverrides{VideoCollisionDecisions: map[string]videocollision.Decision{"source": {Policy: bad}}}))
		})
	}
}

func TestPR378CollisionOverrideResolution(t *testing.T) {
	snap := core.NewSnapshotForTesting(core.NewAPIRuntime(nil), core.APIConfig{})
	dir := t.TempDir()
	decision := videocollision.Decision{Source: filepath.Join(dir, "source.mp4"), Destination: filepath.Join(dir, "target.mp4"), Policy: videocollision.Skip}
	require.Equal(t, filepath.Clean(decision.Source), decision.Source)
	skip := videocollision.Skip
	for _, tc := range []struct {
		name    string
		req     contracts.OrganizeRequest
		wantErr string
	}{
		{"nested policy", contracts.OrganizeRequest{Overrides: &contracts.ReviewApplyOverrides{VideoCollisionPolicy: &skip}}, ""},
		{"matching policies", contracts.OrganizeRequest{VideoCollisionPolicy: skip, Overrides: &contracts.ReviewApplyOverrides{VideoCollisionPolicy: &skip}}, ""},
		{"contradictory policy", contracts.OrganizeRequest{VideoCollisionPolicy: videocollision.Fail, Overrides: &contracts.ReviewApplyOverrides{VideoCollisionPolicy: &skip}}, "contradictory video_collision_policy"},
		{"nested decisions", contracts.OrganizeRequest{Overrides: &contracts.ReviewApplyOverrides{VideoCollisionDecisions: map[string]videocollision.Decision{decision.Source: decision}}}, ""},
		{"duplicate decisions", contracts.OrganizeRequest{VideoCollisionDecisions: map[string]videocollision.Decision{decision.Source: decision}, Overrides: &contracts.ReviewApplyOverrides{VideoCollisionDecisions: map[string]videocollision.Decision{decision.Source: decision}}}, "must be supplied once"},
		{"invalid policy", contracts.OrganizeRequest{VideoCollisionPolicy: "unsafe"}, "invalid video_collision_policy"},
		{"invalid decision policy", contracts.OrganizeRequest{VideoCollisionDecisions: map[string]videocollision.Decision{decision.Source: {Source: decision.Source, Destination: decision.Destination, Policy: "unsafe"}}}, "invalid video_collision_policy"},
		{"mismatched source", contracts.OrganizeRequest{VideoCollisionDecisions: map[string]videocollision.Decision{filepath.Join(dir, "other.mp4"): decision}}, "invalid video collision decision path"},
		{"empty destination", contracts.OrganizeRequest{VideoCollisionDecisions: map[string]videocollision.Decision{decision.Source: {Source: decision.Source, Policy: skip}}}, "invalid video collision decision path"},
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
				require.Equal(t, decision, cfg.OrganizeOptions.VideoCollisionDecisions[decision.Source])
			}
			require.Equal(t, "stub-job", cfg.OrganizeOptions.VideoCollisionScope)
		})
	}
	require.NoError(t, validateVideoCollisionOverrides(nil))
	base := applyplan.Default(applyplan.VideoOperationOrganize, "/destination")
	effective, err := effectiveFromOverrides(base, &contracts.ReviewApplyOverrides{VideoCollisionPolicy: &skip})
	require.NoError(t, err)
	require.Equal(t, skip, effective.Plan.VideoCollisionPolicy)
	require.Equal(t, videocollision.Fail, base.VideoCollisionPolicy)
}

func TestPR378CollisionReviewEndpointErrors(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "unknown.mp4")
	decisions := map[string]videocollision.Decision{source: {Source: source, Destination: filepath.Join(dir, "target.mp4"), Policy: videocollision.Skip}}
	unknownBody, err := json.Marshal(contracts.OrganizeRequest{
		OperationMode:           string(operationmode.OperationModeInPlace),
		VideoCollisionDecisions: decisions,
	})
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
		{"bad config", `{"video_collision_policy":"unsafe"}`, "", "invalid video_collision_policy", false, http.StatusBadRequest},
		{"unknown decision", string(unknownBody), "", "video decision source is not in this job: " + source, false, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig(nil, nil)
			if tc.badFactory {
				cfg = badRegexConfig()
			}
			deps := createTestDeps(t, cfg, "")
			job := deps.JobStore.CreateJobBatch(nil)
			setJobStatus(job, models.JobStatusCompleted)
			router := newTestRouter(http.MethodPost, "/batch/:id/video-collisions", videoCollisionReview(testkit.GetTestRuntime(deps)))
			id := job.GetID()
			if tc.suffix != "" {
				id = tc.suffix
			}
			body := tc.body
			if tc.name == "bad config" {
				body = strings.TrimSuffix(body, "}") + `,"operation_mode":"in-place"}`
			}
			response := performJSONRequest(router, http.MethodPost, "/batch/"+id+"/video-collisions", strings.NewReader(body))
			require.Equal(t, tc.wantStatus, response.Code, response.Body.String())
			var out contracts.ErrorResponse
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &out))
			require.Contains(t, out.Error, tc.wantError)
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

func TestPR378CollisionReviewSelection(t *testing.T) {
	deps, job, _, req, item := issue277GenerationFixture(t)
	rt := testkit.GetTestRuntime(deps)
	snap := rt.Snapshot()
	cfg, err := resolveOrganizeApplyConfig(snap, mustPR378Job(t, deps, job.GetID()), req)
	require.NoError(t, err)
	status := job.GetStatus()
	original := status.Results[item.Source]
	status.Results["/nil"] = nil
	status.Results["/no-movie"] = &resultstore.MovieResult{}
	status.Results["/pending"] = &resultstore.MovieResult{Movie: original.Movie, Status: models.JobStatusPending}
	status.Results["/excluded"] = original
	status.Results["/not-retried"] = original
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

func mustPR378Job(t *testing.T, deps *core.APIDeps, id string) worker.BatchJobInterface {
	t.Helper()
	job, ok := deps.GetJobStore().GetBatchJob(id)
	require.True(t, ok)
	return job
}

func pr378AssertVideos(t *testing.T, item videocollision.Collision) {
	t.Helper()
	for path, want := range map[string]string{item.Source: "incoming", item.Destination: "foreign"} {
		body, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, want, string(body))
	}
}

func TestPR378CollisionReviewStaleDecision(t *testing.T) {
	deps, job, router, req, item := issue277GenerationFixture(t)
	req.VideoCollisionDecisions = map[string]videocollision.Decision{item.Source: {Source: item.Source, Destination: item.Destination + ".old", Policy: videocollision.Skip}}
	response := doJSON(t, router, http.MethodPost, "/batch/"+job.GetID()+"/organize", req)
	require.Equal(t, http.StatusConflict, response.Code, response.Body.String())
	var out contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &out))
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
			deps, job, router, req, item := issue277GenerationFixture(t)
			original := job.GetStatus().Results[item.Source]
			want := ""
			switch mode {
			case "authority":
				status := job.GetStatus()
				status.Results[item.Source].ResultID = "missing-result"
				deps.JobStore = &excludeEdgeStore{JobStoreInterface: deps.JobStore, job: pr378ReviewJob{BatchJobInterface: mustPR378Job(t, deps, job.GetID()), status: status}}
				want = "Result missing-result not found"
			case "preview":
				require.NoError(t, os.Remove(item.Source))
				require.NoError(t, os.Mkdir(item.Source, 0755))
				want = "video review requires a regular file: " + item.Source
			case "empty preview":
				original.FileMatchInfo.Path = ""
				setJobResult(job, item.Source, original)
				req.OperationMode = string(operationmode.OperationModeInPlace)
				want = "cannot resolve planned video destination"
			}
			response := doJSON(t, router, http.MethodPost, "/batch/"+job.GetID()+"/organize", req)
			require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
			var out contracts.ErrorResponse
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &out))
			require.Contains(t, out.Error, want)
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
	controller := mustPR378Job(t, deps, job.GetID())
	cfg, err := resolveOrganizeApplyConfig(snap, controller, req)
	require.NoError(t, err)
	report, err := reviewVideoCollisions(t.Context(), snap, controller, cfg)
	require.NoError(t, err)
	require.Empty(t, report.Items)
	cfg.OrganizeOptions.VideoCollisionPolicy = videocollision.Skip
	report, err = reviewVideoCollisions(t.Context(), snap, controller, cfg)
	require.NoError(t, err)
	require.Equal(t, 1, report.SameFile)
	require.Zero(t, report.Skipped)
	require.Equal(t, videoCollisionKindSameFile, report.Items[0].Kind)
	body, err := os.ReadFile(item.Destination)
	require.NoError(t, err)
	require.Equal(t, "foreign", string(body))
}

func TestPR378SkippedCallbackGenerationOwnership(t *testing.T) {
	rt := core.NewAPIRuntime(&core.APIDeps{})
	rt.Runtime = core.NewRuntimeState()
	hub := rt.Runtime.ResetWebSocketHub()
	connections, err := newTestWSConn()
	require.NoError(t, err)
	t.Cleanup(connections.Close)
	done, err := registerClientOnHub(hub, connections.serverConn, connections.clientConn)
	require.NoError(t, err)
	t.Cleanup(func() {
		rt.Runtime.Shutdown()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("websocket pump did not stop")
		}
	})
	job := &stubControlledJob{status: &worker.BatchJobStatus{ApplyGeneration: 99, TotalFiles: 3, Completed: 2, Failed: 1}}
	snap := core.NewSnapshotForTesting(rt, core.APIConfig{})
	configs := make([]worker.ApplyPhaseConfig, 2)
	for i := range configs {
		configs[i], err = resolveOrganizeApplyConfig(snap, job, contracts.OrganizeRequest{OperationMode: string(operationmode.OperationModeInPlace)})
		require.NoError(t, err)
		atomic.StoreUint64(configs[i].ApplyGenerationRef, uint64(i+7))
	}
	for i, cfg := range configs {
		require.NotNil(t, cfg.OnFileSkipped)
		cfg.OnFileSkipped("/skipped.mp4")
		cfg.OnPhaseComplete(2, 1)
		for _, status := range []websocket.ProgressStatus{"skipped", websocket.ProgressStatusOrganizeCompleted} {
			require.NoError(t, connections.clientConn.SetReadDeadline(time.Now().Add(2*time.Second)))
			data, err := readUntilMessage(connections.clientConn, "stub-job")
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
			root := t.TempDir()
			output := filepath.Join(root, "output")
			cfg := config.DefaultConfig(nil, nil)
			cfg.API.Security.AllowedDirectories = []string{root}
			cfg.Output.Template.FolderFormat = "<ID>"
			cfg.Output.Template.FileFormat = "<ID>"
			cfg.Output.Template.SubfolderFormat = nil
			cfg.Output.Operation.RenameFile = true
			deps := createTestDeps(t, cfg, "")
			rt := testkit.GetTestRuntime(deps)
			movie := &models.Movie{ID: "IPX-277", ContentID: "multipart-pr378", Title: "Synthetic"}
			_, err := deps.Repos.MovieRepo.Upsert(t.Context(), movie)
			require.NoError(t, err)
			movie, err = deps.Repos.MovieRepo.FindByContentID(t.Context(), movie.ContentID)
			require.NoError(t, err)
			sourceDir := filepath.Join(root, "a")
			if scenario == "resident siblings" {
				sourceDir = filepath.Join(output, movie.ID)
			}
			source := filepath.Join(sourceDir, movie.ID+".mp4")
			sibling := filepath.Join(sourceDir, movie.ID+"-cd2.mp4")
			files := map[string]string{source: "primary", sibling: "part two"}
			sources := []string{source}
			if scenario == "duplicate siblings" {
				second := filepath.Join(root, "b", movie.ID+".mp4")
				sources = append(sources, second)
				files[second] = "second primary"
				files[filepath.Join(root, "b", movie.ID+"-cd2.mp4")] = "second part"
			}
			if scenario == "foreign sibling" {
				files[filepath.Join(output, movie.ID, movie.ID+"-cd2.mp4")] = "foreign part"
			}
			for path, body := range files {
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
				require.NoError(t, os.WriteFile(path, []byte(body), 0644))
			}
			require.NoError(t, os.MkdirAll(output, 0755))
			job := deps.JobStore.CreateJobBatch(sources)
			for _, path := range sources {
				setJobResult(job, path, &resultstore.MovieResult{ResultID: path, Status: models.JobStatusCompleted, Movie: movie, PersistedMovie: true, FileMatchInfo: models.FileMatchInfo{Path: path, Name: filepath.Base(path), Extension: ".mp4", MovieID: movie.ID}})
			}
			setJobStatus(job, models.JobStatusCompleted)
			router := newTestRouter(http.MethodPost, "/batch/:id/video-collisions", videoCollisionReview(rt))
			req := contracts.OrganizeRequest{Destination: output, SkipNFO: true, SkipDownload: true}
			url := "/batch/" + job.GetID() + "/video-collisions"
			response := doJSON(t, router, http.MethodPost, url, req)
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			var report videoCollisionReport
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &report))
			switch scenario {
			case "foreign sibling":
				require.Len(t, report.Items, 2)
				require.Equal(t, 1, report.New)
				require.Equal(t, 1, report.Unresolved)
				require.Equal(t, "multipart", report.Items[0].Kind)
				require.Equal(t, source, report.Items[0].SelectedSource)
				require.Empty(t, report.Items[0].ReviewToken)
				req.VideoCollisionPolicy = videocollision.Skip
				response = doJSON(t, router, http.MethodPost, url, req)
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
				var skipped videoCollisionReport
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &skipped))
				require.Len(t, skipped.Items, 1)
				require.Equal(t, source, skipped.Items[0].Source)
				require.Equal(t, 1, skipped.Skipped)
				require.Zero(t, skipped.Unresolved)
			case "resident siblings":
				require.Len(t, report.Items, 2)
				require.Equal(t, 2, report.SameFile)
				require.Zero(t, report.New)
				require.Zero(t, report.Unresolved)
				for _, item := range report.Items {
					require.Equal(t, videoCollisionKindSameFile, item.Kind)
					require.Equal(t, item.Source, item.Destination)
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
			for path, want := range files {
				body, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, want, string(body))
			}
			require.Zero(t, job.GetStatus().ApplyGeneration)
			require.Zero(t, report.Replaced)
		})
	}
}
