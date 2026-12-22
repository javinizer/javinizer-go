package batch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/websocket"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

type errorReader struct{}

func (e *errorReader) Read([]byte) (int, error) { return 0, fmt.Errorf("read error") }
func (e *errorReader) Close() error             { return nil }

func parityUpdateRequest(ov *contracts.ReviewApplyOverrides) contracts.UpdateRequest {
	return contracts.UpdateRequest{
		Overrides: ov, ForceOverwrite: deref(ov.ForceOverwrite), OverwriteExistingMedia: deref(ov.OverwriteExistingMedia),
		PreserveNFO: deref(ov.PreserveNFO), Preset: deref(ov.Preset), ScalarStrategy: deref(ov.ScalarStrategy),
		ArrayStrategy: deref(ov.ArrayStrategy), SkipNFO: deref(ov.SkipNFO), SkipDownload: deref(ov.SkipDownload),
	}
}

func parityOrganizeRequest(dest string, ov *contracts.ReviewApplyOverrides) contracts.OrganizeRequest {
	if ov.Destination != nil {
		dest = *ov.Destination
	}
	return contracts.OrganizeRequest{Destination: dest, Overrides: ov, OperationMode: deref(ov.OperationMode), SkipNFO: deref(ov.SkipNFO), SkipDownload: deref(ov.SkipDownload)}
}

func TestNormalizeScrapePlanAndReviewOverrides(t *testing.T) {
	assert.True(t, arrayName(true) == string(applyplan.ArrayMerge) && arrayName(false) == string(applyplan.ArrayReplace))
	assert.Empty(t, legacyMergeOptions(nil))
	assert.Empty(t, legacyMergeOptions(applyplan.Default(applyplan.VideoOperationRenameFile, "")))

	leave := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
	got, proj, err := normalizeScrapePlan(StartScrapeInput{ApplyPlan: leave})
	require.True(t, err == nil && proj.Update)
	assert.Equal(t, leave, got)

	ps := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
	ps.Merge.ScalarStrategy, ps.Merge.ArrayStrategy = applyplan.ScalarPreferScraper, applyplan.ArrayReplace
	presetPlan := applyplan.Clone(ps)
	presetPlan.Merge.SourcePreset = applyplan.PresetAggressive

	for _, tc := range []struct {
		name, wantErr string
		in            StartScrapeInput
	}{
		{"update contradicts", "update contradicts", StartScrapeInput{ApplyPlan: leave, Update: boolPtr(false), MirrorPresence: planMirrors{updatePresent: true}}},
		{"scalar matches", "", StartScrapeInput{ApplyPlan: ps, ScalarStrategy: "prefer-scraper", MirrorPresence: planMirrors{scalarPresent: true}}},
		{"array matches", "", StartScrapeInput{ApplyPlan: ps, ArrayStrategy: "replace", MirrorPresence: planMirrors{arrayPresent: true}}},
		{"scalar contradicts", "scalar_strategy contradicts", StartScrapeInput{ApplyPlan: ps, ScalarStrategy: "prefer-nfo", MirrorPresence: planMirrors{scalarPresent: true}}},
		{"preset overrides", "", StartScrapeInput{ApplyPlan: presetPlan, Preset: "aggressive", ScalarStrategy: "prefer-nfo", ArrayStrategy: "merge", MirrorPresence: planMirrors{presetPresent: true, scalarPresent: true, arrayPresent: true}}},
		{"mode contradicts", "operation_mode contradicts", StartScrapeInput{ApplyPlan: applyplan.Default(applyplan.VideoOperationRenameFile, ""), OperationMode: "in-place", MirrorPresence: planMirrors{operationPresent: true}}},
		{"invalid version", "version", StartScrapeInput{ApplyPlan: &applyplan.Plan{Version: 2}}},
		{"dest contradicts", "destination contradicts", StartScrapeInput{ApplyPlan: applyplan.Default(applyplan.VideoOperationOrganize, "/dest"), Destination: "/other", MirrorPresence: planMirrors{destinationPresent: true}}},
		{"bad operation", "operation", StartScrapeInput{ApplyPlan: leave, OperationMode: "bad", MirrorPresence: planMirrors{operationPresent: true}}},
		{"bad preset", "preset", StartScrapeInput{ApplyPlan: leave, Preset: "bad", MirrorPresence: planMirrors{presetPresent: true}}},
		{"preset mismatch", "contradicts", StartScrapeInput{ApplyPlan: leave, Preset: "aggressive", MirrorPresence: planMirrors{presetPresent: true}}},
		{"bad scalar", "scalar", StartScrapeInput{ApplyPlan: leave, ScalarStrategy: "bad", MirrorPresence: planMirrors{scalarPresent: true}}},
		{"bad array", "array", StartScrapeInput{ApplyPlan: leave, ArrayStrategy: "bad", MirrorPresence: planMirrors{arrayPresent: true}}},
		{"array mismatch", "contradicts", StartScrapeInput{ApplyPlan: leave, ArrayStrategy: "replace", MirrorPresence: planMirrors{arrayPresent: true}}},
	} {
		_, _, err := normalizeScrapePlan(tc.in)
		if tc.wantErr == "" {
			require.NoError(t, err, tc.name)
		} else {
			assert.ErrorContains(t, err, tc.wantErr, tc.name)
		}
	}

	var omitted, nullVal, empty contracts.OrganizeRequest
	require.NoError(t, json.Unmarshal([]byte(`{}`), &omitted))
	require.NoError(t, json.Unmarshal([]byte(`{"destination":null,"operation_mode":null}`), &nullVal))
	require.NoError(t, json.Unmarshal([]byte(`{"destination":"","operation_mode":""}`), &empty))
	assert.True(t, !omitted.Has("destination") && !nullVal.Has("destination") && !nullVal.Has("operation_mode") && empty.Has("destination") && empty.Has("operation_mode"))

	var req contracts.UpdateRequest
	require.NoError(t, json.Unmarshal([]byte(`{"skip_download":false,"overwrite_existing_media":false,"preset":""}`), &req))
	ov, err := reviewOverridesForUpdate(req)
	require.True(t, err == nil && ov.SkipDownload != nil && !*ov.SkipDownload && ov.Preset != nil)

	replaced := applyplan.Clone(leave)
	replaced.MediaPolicy, replaced.Merge.ScalarStrategy, replaced.Merge.ArrayStrategy = applyplan.MediaPolicyReplace, applyplan.ScalarPreferScraper, applyplan.ArrayReplace
	restore := applyplan.Clone(leave)
	restore.NFOOutput, restore.MediaPolicy = applyplan.NFOOutputSkip, applyplan.MediaPolicyReplace

	for _, tc := range []struct {
		name, want string
		plan       *applyplan.Plan
		ov         *contracts.ReviewApplyOverrides
		chk        func(*testing.T, *applyplan.Projection)
	}{
		{"nil plan", "", nil, nil, func(t *testing.T, e *applyplan.Projection) { assert.Nil(t, e) }},
		{"nil ov", "", leave, nil, func(t *testing.T, e *applyplan.Projection) { assert.Equal(t, leave, e.Plan) }},
		{"clear", "", replaced, ov, func(t *testing.T, e *applyplan.Projection) {
			assert.True(t, e.Plan.MediaPolicy == applyplan.MediaPolicyMissing && e.Plan.Merge.ScalarStrategy == applyplan.ScalarPreferNFO && e.Plan.Merge.ArrayStrategy == applyplan.ArrayMerge && e.Plan.Merge.SourcePreset == "")
		}},
		{"force", "", leave, &contracts.ReviewApplyOverrides{ForceOverwrite: boolPtr(true)}, func(t *testing.T, e *applyplan.Projection) {
			assert.Equal(t, applyplan.MergeOverrideForceOverwrite, e.MergeOverride)
		}},
		{"rename ignores dest", "", applyplan.Default(applyplan.VideoOperationRenameFile, ""), &contracts.ReviewApplyOverrides{Destination: strPtr("/ignored")}, func(t *testing.T, e *applyplan.Projection) { assert.Empty(t, e.Plan.Destination) }},
		{"skip download", "", leave, &contracts.ReviewApplyOverrides{SkipDownload: boolPtr(true)}, func(t *testing.T, e *applyplan.Projection) {
			assert.Equal(t, applyplan.MediaPolicySkip, e.Plan.MediaPolicy)
		}},
		{"replace media", "", leave, &contracts.ReviewApplyOverrides{OverwriteExistingMedia: boolPtr(true)}, func(t *testing.T, e *applyplan.Projection) {
			assert.Equal(t, applyplan.MediaPolicyReplace, e.Plan.MediaPolicy)
		}},
		{"preset aggressive", "", leave, &contracts.ReviewApplyOverrides{Preset: strPtr("aggressive")}, func(t *testing.T, e *applyplan.Projection) {
			assert.True(t, e.Plan.Merge.ScalarStrategy == applyplan.ScalarPreferScraper && e.Plan.Merge.ArrayStrategy == applyplan.ArrayReplace)
		}},
		{"explicit strategies", "", leave, &contracts.ReviewApplyOverrides{ScalarStrategy: strPtr("prefer-scraper"), ArrayStrategy: strPtr("replace")}, func(t *testing.T, e *applyplan.Projection) {
			assert.True(t, e.Plan.Merge.ScalarStrategy == applyplan.ScalarPreferScraper && e.Plan.Merge.ArrayStrategy == applyplan.ArrayReplace)
		}},
		{"restore", "", restore, &contracts.ReviewApplyOverrides{SkipNFO: boolPtr(false), SkipDownload: boolPtr(false), OverwriteExistingMedia: boolPtr(false)}, func(t *testing.T, e *applyplan.Projection) {
			assert.True(t, e.Plan.NFOOutput == applyplan.NFOOutputWrite && e.Plan.MediaPolicy == applyplan.MediaPolicyMissing)
		}},
		{"bad mode", "invalid", leave, &contracts.ReviewApplyOverrides{OperationMode: strPtr("bad")}, nil},
		{"bad preset", "preset", leave, &contracts.ReviewApplyOverrides{Preset: strPtr("bad")}, nil},
		{"bad version", "version", &applyplan.Plan{Version: 2}, &contracts.ReviewApplyOverrides{}, nil},
		{"media conflict", "cannot both be true", leave, &contracts.ReviewApplyOverrides{SkipDownload: boolPtr(true), OverwriteExistingMedia: boolPtr(true)}, nil},
		{"force/preserve", "cannot both be true", leave, &contracts.ReviewApplyOverrides{ForceOverwrite: boolPtr(true), PreserveNFO: boolPtr(true)}, nil},
		{"preset/scalar", "preset contradicts scalar_strategy", leave, &contracts.ReviewApplyOverrides{Preset: strPtr("aggressive"), ScalarStrategy: strPtr("prefer-nfo")}, nil},
		{"preset/array", "preset contradicts", leave, &contracts.ReviewApplyOverrides{Preset: strPtr("aggressive"), ArrayStrategy: strPtr("merge")}, nil},
		{"op conflict", "contradicts", leave, &contracts.ReviewApplyOverrides{OperationMode: strPtr("organize")}, nil},
		{"no output", "no output", leave, &contracts.ReviewApplyOverrides{SkipNFO: boolPtr(true), SkipDownload: boolPtr(true)}, nil},
	} {
		eff, err := effectiveFromOverrides(tc.plan, tc.ov)
		if tc.want != "" {
			assert.ErrorContains(t, err, tc.want, tc.name)
		} else {
			require.NoError(t, err, tc.name)
			tc.chk(t, eff)
		}
	}
}

func TestResolveApplyConfigAndCallbacks(t *testing.T) {
	snap := core.NewSnapshotForTesting(core.NewAPIRuntime(nil), core.APIConfig{})
	cfg, err := resolveUpdateApplyConfig(snap, &stubBatchJob{}, contracts.UpdateRequest{Overrides: &contracts.ReviewApplyOverrides{
		SkipNFO: boolPtr(true), SkipDownload: boolPtr(true), OverwriteExistingMedia: boolPtr(false),
		ScalarStrategy: strPtr("prefer-scraper"), ArrayStrategy: strPtr("replace"), ForceOverwrite: boolPtr(false), PreserveNFO: boolPtr(false),
	}})
	require.True(t, err == nil && !cfg.GenerateNFO && !cfg.Download && !cfg.OverwriteExistingMedia && !cfg.MergeOptions.ArrayStrategy && cfg.MergeOptions.ScalarStrategy == "prefer-scraper")

	var orgConflict contracts.OrganizeRequest
	var updConflict contracts.UpdateRequest
	require.NoError(t, json.Unmarshal([]byte(`{"destination":"/top","overrides":{"destination":"/nested"}}`), &orgConflict))
	require.NoError(t, json.Unmarshal([]byte(`{"preset":"aggressive","overrides":{"preset":"gap-fill"}}`), &updConflict))
	for _, tc := range []struct {
		name   string
		update bool
		plan   *applyplan.Plan
		org    contracts.OrganizeRequest
		upd    contracts.UpdateRequest
	}{
		{"org conflict", false, applyplan.Default(applyplan.VideoOperationOrganize, "/dest"), orgConflict, contracts.UpdateRequest{}},
		{"org no dest", false, nil, contracts.OrganizeRequest{OperationMode: "organize"}, contracts.UpdateRequest{}},
		{"org bad ver", false, &applyplan.Plan{Version: 2, VideoOperation: applyplan.VideoOperationOrganize, Destination: "/dest"}, contracts.OrganizeRequest{}, contracts.UpdateRequest{}},
		{"org bad ov", false, applyplan.Default(applyplan.VideoOperationRenameFile, ""), contracts.OrganizeRequest{Overrides: &contracts.ReviewApplyOverrides{ForceOverwrite: boolPtr(true)}}, contracts.UpdateRequest{}},
		{"upd legacy conflict", true, nil, contracts.OrganizeRequest{}, updConflict},
		{"upd plan conflict", true, applyplan.Default(applyplan.VideoOperationLeaveInPlace, ""), contracts.OrganizeRequest{}, updConflict},
		{"upd bad ver", true, &applyplan.Plan{Version: 2, VideoOperation: applyplan.VideoOperationLeaveInPlace}, contracts.OrganizeRequest{}, contracts.UpdateRequest{}},
		{"upd bad scalar", true, nil, contracts.OrganizeRequest{}, contracts.UpdateRequest{Overrides: &contracts.ReviewApplyOverrides{ScalarStrategy: strPtr("bad")}}},
		{"upd force/preserve", true, nil, contracts.OrganizeRequest{}, contracts.UpdateRequest{Overrides: &contracts.ReviewApplyOverrides{ForceOverwrite: boolPtr(true), PreserveNFO: boolPtr(true)}}},
		{"upd media conflict", true, nil, contracts.OrganizeRequest{}, contracts.UpdateRequest{Overrides: &contracts.ReviewApplyOverrides{SkipDownload: boolPtr(true), OverwriteExistingMedia: boolPtr(true)}}},
	} {
		st := &worker.BatchJobStatus{}
		if tc.plan != nil {
			st = statusWithPlan(t, tc.plan)
		}
		if tc.update {
			_, err = resolveUpdateApplyConfig(snap, &stubBatchJob{status: st}, tc.upd)
		} else {
			_, err = resolveOrganizeApplyConfig(snap, &stubBatchJob{status: st}, tc.org)
		}
		assert.Error(t, err, tc.name)
	}

	assert.True(t, loadApplyGeneration(nil) == 0 && stampJobCountsForApply(nil, nil) == nil)
	var got *websocket.ProgressMessage
	gen := uint64(13)
	makeOrganizeFileFailedBroadcaster(&stubBatchJob{}, false, func(m *websocket.ProgressMessage) { got = m }, &gen)("/source/movie.mp4", "organize failed")
	require.True(t, got != nil && string(got.Status) == "failed" && got.Error == "organize failed" && got.ApplyGeneration == 13)

	const warning = "Files updated; journal finalization is pending. Do not reapply."
	for _, update := range []bool{false, true} {
		job := &stubBatchJob{status: &worker.BatchJobStatus{Results: map[string]*resultstore.MovieResult{"/f.mp4": {Status: models.JobStatusFailed, Error: "old failure"}}}}
		var wm *websocket.ProgressMessage
		var ac worker.ApplyPhaseConfig
		*wireApplyProgressCallbacks(&ac, job, update, func(m *websocket.ProgressMessage) { wm = m }) = 23
		ac.OnFileRecoveryWarning("/f.mp4", warning)
		require.True(t, wm != nil && wm.RecoveryWarning == warning && wm.ApplyGeneration == 23 && wm.Error == "" && wm.Status != "failed")
	}

	for _, tc := range []struct {
		name, start, done, fileStatus string
		complete                      websocket.ProgressStatus
		update                        bool
	}{
		{"organize", "Organizing", "Organized", "organized", websocket.ProgressStatusOrganizeCompleted, false},
		{"update", "Updating", "Updated", "updated", websocket.ProgressStatusUpdateCompleted, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt, conns := setupWSHub(t)
			s := core.NewSnapshotForTesting(rt, core.APIConfig{})
			job := &stubBatchJob{status: &worker.BatchJobStatus{TotalFiles: 5, Completed: 2, Failed: 1, ApplyGeneration: 99}}
			resolve := func() worker.ApplyPhaseConfig {
				var c worker.ApplyPhaseConfig
				if tc.update {
					c, err = resolveUpdateApplyConfig(s, job, contracts.UpdateRequest{})
				} else {
					c, err = resolveOrganizeApplyConfig(s, job, contracts.OrganizeRequest{OperationMode: string(operationmode.OperationModeInPlace)})
				}
				require.NoError(t, err)
				return c
			}
			first, second := resolve(), resolve()
			require.True(t, first.ApplyGenerationRef != second.ApplyGenerationRef && atomic.LoadUint64(first.ApplyGenerationRef) == 0)
			atomic.StoreUint64(first.ApplyGenerationRef, 7)
			atomic.StoreUint64(second.ApplyGenerationRef, 11)
			for i, ac := range []worker.ApplyPhaseConfig{first, second} {
				g := []uint64{7, 11}[i]
				ac.OnFileOrganizeStart("/source/movie.mp4")
				ac.OnFileProgress(3, 5)
				ac.OnFileOrganized("/source/movie.mp4")
				ac.OnFileFailed("/source/bad.mp4", "failed")
				ac.OnPhaseComplete(2, 1)
				for _, want := range []struct {
					status             websocket.ProgressStatus
					progress           float64
					file, message, err string
				}{
					{websocket.ProgressStatusPending, 0, "/source/movie.mp4", tc.start + " movie.mp4", ""},
					{websocket.ProgressStatusPending, 60, "", tc.done + " 3 of 5 files", ""},
					{websocket.ProgressStatus(tc.fileStatus), 100, "/source/movie.mp4", "", ""},
					{"failed", 100, "/source/bad.mp4", "", "failed"},
					{tc.complete, 100, "", tc.done + " 2 files, 1 failed", ""},
				} {
					msg := readWSProgress(t, conns.clientConn, "stub-job")
					assert.Equal(t, want, struct {
						status             websocket.ProgressStatus
						progress           float64
						file, message, err string
					}{msg.Status, msg.Progress, msg.FilePath, msg.Message, msg.Error})
					assert.True(t, msg.ApplyGeneration == g && msg.TotalFiles == 5 && msg.Completed == 2 && msg.Failed == 1)
				}
			}
		})
	}
}

func TestPreviewHTTPApplyParityAndTrace(t *testing.T) {
	root := t.TempDir()
	outputDir := filepath.Join(root, "output")
	require.NoError(t, os.MkdirAll(outputDir, 0o755))
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories, cfg.Output.Template.FolderFormat, cfg.Output.Template.FileFormat = []string{root}, "<ID>", "<ID>"
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	r := gin.New()
	r.POST("/batch/:id/results/:resultId/preview", previewOrganize(rt))
	r.POST("/batch/:id/update", updateBatchJob(rt))
	r.POST("/batch/:id/organize", organizeJob(rt))

	for i, tc := range []struct {
		name, dest string
		op         applyplan.VideoOperation
		ov         *contracts.ReviewApplyOverrides
	}{
		{"organize", outputDir, applyplan.VideoOperationOrganize, &contracts.ReviewApplyOverrides{Destination: strPtr(outputDir), SkipNFO: boolPtr(true), SkipDownload: boolPtr(true)}},
		{"rename in place", "", applyplan.VideoOperationRenameInPlace, &contracts.ReviewApplyOverrides{SkipNFO: boolPtr(true), SkipDownload: boolPtr(true)}},
		{"rename file", "", applyplan.VideoOperationRenameFile, &contracts.ReviewApplyOverrides{SkipNFO: boolPtr(true), SkipDownload: boolPtr(true)}},
		{"leave in place", "", applyplan.VideoOperationLeaveInPlace, &contracts.ReviewApplyOverrides{SkipNFO: boolPtr(false), SkipDownload: boolPtr(true), PreserveNFO: boolPtr(true)}},
		{"metadata and artwork", "", applyplan.VideoOperationMetadataArtwork, &contracts.ReviewApplyOverrides{SkipNFO: boolPtr(false), SkipDownload: boolPtr(true)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := fmt.Sprintf("TEST-%03d", i+1)
			inDir := filepath.Join(root, fmt.Sprintf("input-%d", i+1))
			src := seedFile(t, filepath.Join(inDir, "raw.mp4"), "video")
			plan := applyplan.Default(tc.op, tc.dest)
			job := createJobWithWF(deps, cfg, []string{src}, plan)
			setJobResult(job, src, &resultstore.MovieResult{ResultID: id + "-result", FileMatchInfo: models.FileMatchInfo{Path: src, MovieID: id}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: id, Title: "Test"}, StartedAt: time.Now()})
			ctrl, ok := deps.JobStore.GetBatchJob(job.GetID())
			require.True(t, ok)

			prev := postJSON[contracts.OrganizePreviewResponse](t, r, "/batch/"+job.GetID()+"/results/"+id+"-result/preview", contracts.OrganizePreviewRequest{Destination: tc.dest, Overrides: tc.ov, SkipNFO: *tc.ov.SkipNFO, SkipDownload: *tc.ov.SkipDownload})
			require.NotNil(t, prev.EffectiveApply)
			want := applyplan.Clone(plan)
			want.MediaPolicy = applyplan.MediaPolicySkip
			writeNFO := !*tc.ov.SkipNFO
			if !writeNFO {
				want.NFOOutput = applyplan.NFOOutputSkip
			}
			assert.Equal(t, want, prev.EffectiveApply.Plan)
			merge := applyplan.MergeOverrideNone
			if tc.op == applyplan.VideoOperationLeaveInPlace {
				merge = applyplan.MergeOverridePreserveNFO
			}
			assert.Equal(t, merge, prev.EffectiveApply.MergeOverride)

			var applyPath string
			var applyReq any
			if tc.op == applyplan.VideoOperationLeaveInPlace {
				ur := parityUpdateRequest(tc.ov)
				ac, err := resolveUpdateApplyConfig(rt.Snapshot(), ctrl, ur)
				require.True(t, err == nil && ac.MergeOptions.PreserveNFO && ac.GenerateNFO && ac.ForceNFO && !ac.Download)
				applyPath, applyReq = "/batch/"+job.GetID()+"/update", ur
			} else {
				or := parityOrganizeRequest(tc.dest, tc.ov)
				ac, err := resolveOrganizeApplyConfig(rt.Snapshot(), ctrl, or)
				require.True(t, err == nil && ac.GenerateNFO == writeNFO && ac.ForceNFO == writeNFO && !ac.Download && ac.MergeOptions.ForceOverwrite)
				applyPath, applyReq = "/batch/"+job.GetID()+"/organize", or
			}
			setJobStatus(job, models.JobStatusCompleted)
			require.Equal(t, 200, doJSON(t, r, http.MethodPost, applyPath, applyReq).Code)
			wantPath := prev.VideoFiles[0]
			if tc.op == applyplan.VideoOperationLeaveInPlace {
				wantPath = src
			}
			require.Eventually(t, func() bool {
				if _, err := os.Stat(wantPath); err != nil {
					return false
				}
				if !writeNFO {
					return true
				}
				nfos, _ := filepath.Glob(filepath.Join(inDir, "*.nfo"))
				return len(nfos) > 0
			}, 5*time.Second, 10*time.Millisecond)
			require.Eventually(t, func() bool {
				s := job.GetStatus().Status
				return s == models.JobStatusCompleted || s == models.JobStatusOrganized || s == models.JobStatusFailed
			}, 5*time.Second, 10*time.Millisecond)
			require.NotEqual(t, models.JobStatusFailed, job.GetStatus().Status)
		})
	}

	invPath := filepath.Join(root, "INVALID.mp4")
	invJob := createJobWithWF(deps, cfg, []string{invPath}, applyplan.Default(applyplan.VideoOperationLeaveInPlace, ""))
	setJobResult(invJob, invPath, &resultstore.MovieResult{ResultID: "invalid-result", FileMatchInfo: models.FileMatchInfo{Path: invPath, MovieID: "INVALID"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "INVALID"}, StartedAt: time.Now()})
	invCtrl, _ := deps.JobStore.GetBatchJob(invJob.GetID())
	for _, ov := range []*contracts.ReviewApplyOverrides{
		{SkipDownload: boolPtr(true), OverwriteExistingMedia: boolPtr(true)},
		{SkipNFO: boolPtr(true), SkipDownload: boolPtr(true)},
		{ForceOverwrite: boolPtr(true), PreserveNFO: boolPtr(true)},
		{OperationMode: strPtr("organize")},
	} {
		ur := parityUpdateRequest(ov)
		_, err := resolveUpdateApplyConfig(rt.Snapshot(), invCtrl, ur)
		assert.True(t, err != nil && doJSON(t, r, http.MethodPost, "/batch/"+invJob.GetID()+"/results/invalid-result/preview", contracts.OrganizePreviewRequest{Overrides: ov}).Code == 400 && doJSON(t, r, http.MethodPost, "/batch/"+invJob.GetID()+"/update", ur).Code == 400)
	}

	_, err := StartScrapeUseCase(context.Background(), rt, StartScrapeInput{ApplyPlan: &applyplan.Plan{Version: 2}})
	assert.ErrorContains(t, err, "invalid apply plan")
	_, err = StartScrapeUseCase(context.Background(), rt, StartScrapeInput{ApplyPlan: applyplan.Default(applyplan.VideoOperationOrganize, "/outside")})
	assert.ErrorContains(t, err, "access denied")

	for _, tc := range []struct {
		name                         string
		op                           applyplan.VideoOperation
		wantUpdate, wantSkip, wantRF bool
		wantMode                     operationmode.OperationMode
	}{
		{"organize", applyplan.VideoOperationOrganize, false, false, false, operationmode.OperationModeOrganize},
		{"rename in place", applyplan.VideoOperationRenameInPlace, false, false, false, operationmode.OperationModeInPlace},
		{"rename file", applyplan.VideoOperationRenameFile, false, false, true, operationmode.OperationModeInPlaceNoRenameFolder},
		{"leave in place", applyplan.VideoOperationLeaveInPlace, true, true, false, operationmode.OperationModeMetadataArtwork},
		{"metadata and artwork", applyplan.VideoOperationMetadataArtwork, false, true, false, operationmode.OperationModeMetadataArtwork},
	} {
		t.Run("trace/"+tc.name, func(t *testing.T) {
			tr := t.TempDir()
			outDir := filepath.Join(tr, "output")
			require.NoError(t, os.MkdirAll(outDir, 0o755))
			fp := seedFile(t, filepath.Join(tr, "input", "IPX-123.mp4"), "video")
			tcfg := config.DefaultConfig(nil, nil)
			tcfg.API.Security.AllowedDirectories = []string{tr}
			tcfg.Output.Download.DownloadCover, tcfg.Output.Download.DownloadPoster, tcfg.Output.Download.DownloadTrailer, tcfg.Output.Download.DownloadExtrafanart = false, false, false, false
			tdeps := createTestDeps(t, tcfg, "")
			trt := testkit.GetTestRuntime(tdeps)
			dest := ""
			if tc.op == applyplan.VideoOperationOrganize {
				dest = outDir
			}
			plan := applyplan.Default(tc.op, dest)
			out, err := StartScrapeUseCase(context.Background(), trt, StartScrapeInput{Files: []string{fp}, ApplyPlan: plan})
			require.True(t, err == nil && out.JobID != "")
			t.Cleanup(func() {
				for range 100 {
					job, ok := tdeps.JobStore.GetBatchJob(out.JobID)
					if !ok {
						break
					}
					if s := job.GetStatus().Status; s == models.JobStatusCompleted || s == models.JobStatusOrganized || s == models.JobStatusFailed || s == models.JobStatusCancelled {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				trt.Shutdown()
			})
			row, err := tdeps.Repos.JobRepo.FindByID(context.Background(), out.JobID)
			require.NoError(t, err)
			persisted, decodeErrs := jobpersist.Decode(row)
			require.True(t, len(decodeErrs) == 0 && persisted.Update == tc.wantUpdate && persisted.OperationModeOverride == tc.wantMode)
			assert.Equal(t, plan, persisted.ApplyPlan)
			sjob := &stubBatchJob{status: statusWithPlan(t, persisted.ApplyPlan)}
			if tc.op == applyplan.VideoOperationLeaveInPlace {
				ac, err := resolveUpdateApplyConfig(trt.Snapshot(), sjob, contracts.UpdateRequest{})
				require.True(t, err == nil && ac.OrganizeOptions.Skip && ac.Destination == "")
				return
			}
			ac, err := resolveOrganizeApplyConfig(trt.Snapshot(), sjob, contracts.OrganizeRequest{})
			require.True(t, err == nil && ac.OrganizeOptions.Skip == tc.wantSkip && ac.OrganizeOptions.ForceRenameFile == tc.wantRF && ac.OperationModeOverride == tc.wantMode && ac.Destination == dest)
		})
	}
}

func TestApplyAdmissionWitnessAndPreviewAndUpdateErrors(t *testing.T) {
	t.Run("crop witness and staging read error", func(t *testing.T) {
		_, job, r := cropJobFixture(t, "FENCE-001")
		seedFile(t, filepath.Join("data/temp/posters", job.GetID(), ".crop-FENCE-001.crop-old.json"), `{"poster_id":"FENCE-001","result_id":"res","stage_id":"FENCE-001.crop-old","cropped_url":"x","prev_revision":0}`)
		assertStatusContains(t, postCrop(t, r, job, "FENCE-001", contracts.PosterCropRequest{X: 10, Y: 10, Width: 200, Height: 200}), 409, "crop witness")

		deps2, job2, r2 := cropJobFixture(t, "RDERR-1")
		deps2.Fs = &brokenFS{Fs: deps2.GetFs(), failOpen: func(n string) bool { return filepath.Base(n) == "RDERR-1-full.jpg" }}
		assertStatusContains(t, postCrop(t, r2, job2, "RDERR-1", contracts.PosterCropRequest{Width: 100, Height: 100}), 409, "staging source")
	})
	t.Run("apply waits for admission not completion", func(t *testing.T) {
		rt := testkit.GetTestRuntime(createTestDeps(t, &config.Config{}, ""))
		entered, allow, waiting, finish := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
		var relAllow, relFinish sync.Once
		t.Cleanup(func() { relAllow.Do(func() { close(allow) }); relFinish.Do(func() { close(finish) }) })
		var gen uint64
		var startCalls, waitCalls int
		c, resp := newGinCtx(t)
		job := &stubBatchJob{
			id: "receipt-timing-job",
			startApplyFn: func(_ context.Context, cfg worker.ApplyPhaseConfig) error {
				startCalls++
				assert.Same(t, &gen, cfg.ApplyGenerationRef)
				close(entered)
				<-allow
				assert.False(t, c.Writer.Written())
				atomic.StoreUint64(cfg.ApplyGenerationRef, 73)
				return nil
			},
			waitFn: func() error { waitCalls++; close(waiting); <-finish; return errors.New("apply wait failed") },
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			prepareAndLaunchApply(c, rt, rt.Snapshot(), job, worker.ApplyPhaseConfig{ApplyGenerationRef: &gen}, "started")
		}()
		waitSignal(t, entered, "StartApply admission")
		select {
		case <-done:
			t.Fatal("HTTP response returned before admission finished")
		default:
		}
		relAllow.Do(func() { close(allow) })
		waitSignal(t, done, "HTTP response")
		require.Equal(t, 200, resp.Code)
		assert.JSONEq(t, `{"message":"started","apply_generation":73}`, resp.Body.String())
		waitSignal(t, waiting, "background apply wait")
		relFinish.Do(func() { close(finish) })
		require.True(t, rt.WaitBackgroundTasks(time.Second) && startCalls == 1 && waitCalls == 1)
	})
	t.Run("plan conflicts and preview errors and update errors", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories = []string{"/output"}
		deps := createTestDeps(t, cfg, "")
		rt := testkit.GetTestRuntime(deps)
		orgJob := createJobWithWF(deps, cfg, []string{"/source/organize.mp4"}, applyplan.Default(applyplan.VideoOperationLeaveInPlace, ""))
		setJobStatus(orgJob, models.JobStatusCompleted)
		assert.Equal(t, 409, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(rt)), http.MethodPost, "/batch/"+orgJob.GetID()+"/organize", contracts.OrganizeRequest{Destination: "/output"}).Code)
		updJob := createJobWithWF(deps, cfg, []string{"/source/update.mp4"}, applyplan.Default(applyplan.VideoOperationRenameFile, ""))
		setJobStatus(updJob, models.JobStatusCompleted)
		assert.Equal(t, 409, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(rt)), http.MethodPost, "/batch/"+updJob.GetID()+"/update", `{}`).Code)

		pCfg := config.DefaultConfig(nil, nil)
		pCfg.Output.Operation.OperationMode = "preview"
		pDeps := createTestDeps(t, pCfg, "")
		pJob := pDeps.JobStore.CreateJobBatch([]string{"/source/preview.mp4"})
		setJobStatus(pJob, models.JobStatusCompleted)
		assertStatusContains(t, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(pDeps))), http.MethodPost, "/batch/"+pJob.GetID()+"/results/preview/preview", `{}`), 400, "destination is required")

		bCfg := badRegexConfig()
		bCfg.Output.Operation.OperationMode = "in-place"
		bDeps := createTestDeps(t, bCfg, "")
		bJob := bDeps.JobStore.CreateJobBatch([]string{"/source/failure.mp4"})
		setJobResult(bJob, "/source/failure.mp4", &resultstore.MovieResult{ResultID: "failure", FileMatchInfo: models.FileMatchInfo{Path: "/source/failure.mp4", MovieID: "FAIL-001"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "FAIL-001", Title: "Failure"}})
		assertStatusContains(t, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(bDeps))), http.MethodPost, "/batch/"+bJob.GetID()+"/results/failure/preview", `{"operation_mode":"in-place"}`), 500, "Failed to create workflow for preview")

		root := t.TempDir()
		src := seedFile(t, filepath.Join(root, "IPX-111.mp4"), "v")
		rCfg := config.DefaultConfig(nil, nil)
		rCfg.API.Security.AllowedDirectories, rCfg.Output.Operation.OperationMode = []string{root}, "in-place"
		rDeps := createTestDeps(t, rCfg, "")
		rJob := createJobWithWF(rDeps, rCfg, []string{src})
		setJobResult(rJob, src, &resultstore.MovieResult{ResultID: "r1", FileMatchInfo: models.FileMatchInfo{Path: src, Name: "IPX-111.mp4", Extension: ".mp4", MovieID: "IPX-111"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "IPX-111", Title: "T", Maker: "M"}})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		assertStatusContains(t, doJSONCtx(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(rDeps))), ctx, http.MethodPost, "/batch/"+rJob.GetID()+"/results/r1/preview", `{"operation_mode":"in-place"}`), 500, "context canceled")
		assert.Equal(t, 200, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(rDeps))), http.MethodPost, "/batch/"+rJob.GetID()+"/results/r1/preview", contracts.OrganizePreviewRequest{Destination: root}).Code)
		_, err := organizer.NewOrganizer(afero.NewMemMapFs(), &organizer.Config{}, nil, nil).PlanOrganize(ctx, organizer.OrganizeCmd{})
		assert.ErrorIs(t, err, context.Canceled)

		require.NoError(t, rDeps.Repos.DB.Exec("CREATE TRIGGER fail_revert_begin BEFORE INSERT ON batch_file_operations BEGIN SELECT RAISE(ABORT, 'revert begin unavailable'); END").Error)
		defer func() { _ = rDeps.Repos.DB.Exec("DROP TRIGGER IF EXISTS fail_revert_begin").Error }()
		setJobStatus(rJob, models.JobStatusCompleted)
		out := t.TempDir()
		rCfg.API.Security.AllowedDirectories, rCfg.Output.Operation.AllowRevert = []string{root, out}, true
		testkit.GetTestRuntime(rDeps).SetConfig(rCfg)
		require.Equal(t, 200, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(rDeps))), http.MethodPost, "/batch/"+rJob.GetID()+"/organize", contracts.OrganizeRequest{Destination: out, SkipNFO: true, SkipDownload: true}).Code)
		_ = rJob.Wait()
		require.True(t, testkit.GetTestRuntime(rDeps).WaitBackgroundTasks(5*time.Second))
		assert.Contains(t, rJob.GetStatus().Results[src].Error, "revert")

		assert.Equal(t, 400, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(rt)), http.MethodPost, "/batch/some-job/organize", "{bad json").Code)
		sCfg := &config.Config{Output: config.OutputConfig{Operation: config.OutputOperationConfig{OperationMode: config.GetOperationMode("organize")}}, API: config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{"/output"}}}}
		sDeps := createTestDeps(t, sCfg, "")
		sJob := seedCompletedJob(sDeps, sCfg, "/path/to/TEST-001.mp4", "TEST-001", "Test")
		require.Equal(t, 200, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(sDeps))), http.MethodPost, "/batch/"+sJob.GetID()+"/organize", contracts.OrganizeRequest{Destination: "/output", LinkMode: "soft"}).Code)
		_ = sJob.Wait()
		require.True(t, testkit.GetTestRuntime(sDeps).WaitBackgroundTasks(5*time.Second))

		uCfg := &config.Config{Output: config.OutputConfig{Operation: config.OutputOperationConfig{OperationMode: config.GetOperationMode("in-place")}}, Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}}}
		uRT := testkit.GetTestRuntime(createTestDeps(t, uCfg, ""))
		uJob := uRT.Deps().GetJobStore().CreateJobBatch(nil)
		setJobStatus(uJob, models.JobStatusCompleted)
		uw := doJSON(t, newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(uRT)), http.MethodPost, "/api/v1/batch/"+uJob.GetID()+"/update", `{"preset":"conservative","skip_nfo":false}`)
		assert.True(t, uw.Code == 200 || uw.Code == 500, "got %d", uw.Code)

		for _, tc := range []struct {
			name, id, body, contains string
			status                   models.JobStatus
			want                     int
			errReader                bool
		}{
			{"invalid json", "", `{invalid json`, "Invalid request body", models.JobStatusCompleted, 400, false},
			{"job not found", "nonexistent-id", "", "Job not found", models.JobStatusCompleted, 404, false},
			{"read error", "", "", "Failed to read request body", models.JobStatusCompleted, 400, true},
			{"mutually exclusive", "", `{"force_overwrite":true,"preserve_nfo":true}`, "mutually exclusive", models.JobStatusCompleted, 400, false},
			{"running", "", "", "already running", models.JobStatusRunning, 409, false},
		} {
			d := createTestDeps(t, config.DefaultConfig(nil, nil), "")
			j := seedCompletedJob(d, config.DefaultConfig(nil, nil), "/tmp/IPX-001.mp4", "TEST-001", "Test")
			setJobStatus(j, tc.status)
			if tc.status == models.JobStatusRunning {
				defer setJobStatus(j, models.JobStatusCompleted)
			}
			id := j.GetID()
			if tc.id != "" {
				id = tc.id
			}
			rr := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(d)))
			var w *httptest.ResponseRecorder
			if tc.errReader {
				req := httptest.NewRequest(http.MethodPost, "/batch/"+id+"/update", &errorReader{})
				req.Header.Set("Content-Type", "application/json")
				req.ContentLength = 100
				w = httptest.NewRecorder()
				rr.ServeHTTP(w, req)
			} else if tc.body == "" {
				w = performRequest(rr, http.MethodPost, "/batch/"+id+"/update", nil)
			} else {
				w = doJSON(t, rr, http.MethodPost, "/batch/"+id+"/update", tc.body)
			}
			assertStatusContains(t, w, tc.want, tc.contains)
		}
	})
}
