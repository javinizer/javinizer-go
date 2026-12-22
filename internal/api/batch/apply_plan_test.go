package batch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/config"
	workermocks "github.com/javinizer/javinizer-go/internal/mocks/worker"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/websocket"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func stringPtr(value string) *string { return &value }

func boolPtr(value bool) *bool { return &value }

func statusWithPlan(t *testing.T, plan *applyplan.Plan) *worker.BatchJobStatus {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"apply_plan": plan})
	require.NoError(t, err)
	var status worker.BatchJobStatus
	require.NoError(t, json.Unmarshal(payload, &status))
	return &status
}

func TestNormalizeScrapePlanMirrors(t *testing.T) {
	plan := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
	update := false
	_, _, err := normalizeScrapePlan(StartScrapeInput{
		ApplyPlan:      plan,
		Update:         &update,
		MirrorPresence: planMirrors{updatePresent: true},
	})
	assert.ErrorContains(t, err, "update contradicts")

	plan.Merge.ScalarStrategy = applyplan.ScalarPreferScraper
	plan.Merge.ArrayStrategy = applyplan.ArrayReplace
	_, _, err = normalizeScrapePlan(StartScrapeInput{
		ApplyPlan:      plan,
		ScalarStrategy: "prefer-scraper",
		MirrorPresence: planMirrors{scalarPresent: true},
	})
	require.NoError(t, err)
}

func TestReviewLegacyFieldsMergeByPresence(t *testing.T) {
	var req contracts.UpdateRequest
	require.NoError(t, json.Unmarshal([]byte(`{"skip_download":false,"overwrite_existing_media":false,"preset":""}`), &req))
	overrides, err := reviewOverridesForUpdate(req)
	require.NoError(t, err)
	require.NotNil(t, overrides.SkipDownload)
	assert.False(t, *overrides.SkipDownload)
	require.NotNil(t, overrides.Preset)

	base := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
	base.MediaPolicy = applyplan.MediaPolicyReplace
	base.Merge.ScalarStrategy = applyplan.ScalarPreferScraper
	base.Merge.ArrayStrategy = applyplan.ArrayReplace
	effective, err := effectiveFromOverrides(base, overrides)
	require.NoError(t, err)
	assert.Equal(t, applyplan.MediaPolicyMissing, effective.Plan.MediaPolicy)
	assert.Equal(t, applyplan.ScalarPreferNFO, effective.Plan.Merge.ScalarStrategy)
	assert.Equal(t, applyplan.ArrayMerge, effective.Plan.Merge.ArrayStrategy)
	assert.Empty(t, effective.Plan.Merge.SourcePreset)
}

func TestEffectiveMergeOverridePrecedence(t *testing.T) {
	base := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
	effective, err := effectiveFromOverrides(base, &contracts.ReviewApplyOverrides{ForceOverwrite: boolPtr(true)})
	require.NoError(t, err)
	assert.Equal(t, applyplan.MergeOverrideForceOverwrite, effective.MergeOverride)

	_, err = effectiveFromOverrides(base, &contracts.ReviewApplyOverrides{ForceOverwrite: boolPtr(true), PreserveNFO: boolPtr(true)})
	assert.Error(t, err)
}

func TestResolveUpdateApplyConfig_LegacyJobUsesNestedReviewOverrides(t *testing.T) {
	cfg, err := resolveUpdateApplyConfig(
		core.NewSnapshotForTesting(core.NewAPIRuntime(nil), core.APIConfig{}),
		&stubControlledJob{},
		contracts.UpdateRequest{Overrides: &contracts.ReviewApplyOverrides{
			SkipNFO: boolPtr(true), SkipDownload: boolPtr(true),
			OverwriteExistingMedia: boolPtr(false),
			ScalarStrategy:         stringPtr("prefer-scraper"), ArrayStrategy: stringPtr("replace"),
			ForceOverwrite: boolPtr(false), PreserveNFO: boolPtr(false),
		}},
	)
	require.NoError(t, err)
	assert.False(t, cfg.GenerateNFO)
	assert.False(t, cfg.Download)
	assert.False(t, cfg.OverwriteExistingMedia)
	assert.Equal(t, "prefer-scraper", string(cfg.MergeOptions.ScalarStrategy))
	assert.False(t, cfg.MergeOptions.ArrayStrategy)
}

func TestNormalizeScrapePlanErrorBranches(t *testing.T) {
	assert.Equal(t, string(applyplan.ArrayMerge), arrayName(true))
	assert.Equal(t, string(applyplan.ArrayReplace), arrayName(false))
	assert.Empty(t, legacyMergeOptions(nil))
	assert.Empty(t, legacyMergeOptions(applyplan.Default(applyplan.VideoOperationRenameFile, "")))

	_, _, err := normalizeScrapePlan(StartScrapeInput{ApplyPlan: &applyplan.Plan{Version: 2}})
	assert.Error(t, err)

	organize := applyplan.Default(applyplan.VideoOperationOrganize, "/dest")
	_, _, err = normalizeScrapePlan(StartScrapeInput{
		ApplyPlan: organize, Destination: "/other",
		MirrorPresence: planMirrors{destinationPresent: true},
	})
	assert.ErrorContains(t, err, "destination contradicts")

	leave := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
	cases := []struct {
		name  string
		input StartScrapeInput
	}{
		{"operation", StartScrapeInput{ApplyPlan: leave, OperationMode: "bad", MirrorPresence: planMirrors{operationPresent: true}}},
		{"preset", StartScrapeInput{ApplyPlan: leave, Preset: "bad", MirrorPresence: planMirrors{presetPresent: true}}},
		{"preset mismatch", StartScrapeInput{ApplyPlan: leave, Preset: "aggressive", MirrorPresence: planMirrors{presetPresent: true}}},
		{"scalar", StartScrapeInput{ApplyPlan: leave, ScalarStrategy: "bad", MirrorPresence: planMirrors{scalarPresent: true}}},
		{"array", StartScrapeInput{ApplyPlan: leave, ArrayStrategy: "bad", MirrorPresence: planMirrors{arrayPresent: true}}},
		{"array mismatch", StartScrapeInput{ApplyPlan: leave, ArrayStrategy: "replace", MirrorPresence: planMirrors{arrayPresent: true}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := normalizeScrapePlan(tc.input)
			assert.Error(t, err)
		})
	}
}

func TestEffectiveFromOverridesAdditionalBranches(t *testing.T) {
	effective, err := effectiveFromOverrides(nil, nil)
	require.NoError(t, err)
	assert.Nil(t, effective)

	base := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
	effective, err = effectiveFromOverrides(base, nil)
	require.NoError(t, err)
	assert.Equal(t, base, effective.Plan)

	rename := applyplan.Default(applyplan.VideoOperationRenameFile, "")
	effective, err = effectiveFromOverrides(rename, &contracts.ReviewApplyOverrides{Destination: stringPtr("/ignored")})
	require.NoError(t, err)
	assert.Empty(t, effective.Plan.Destination)

	_, err = effectiveFromOverrides(base, &contracts.ReviewApplyOverrides{OperationMode: stringPtr("bad")})
	assert.Error(t, err)

	effective, err = effectiveFromOverrides(base, &contracts.ReviewApplyOverrides{SkipDownload: boolPtr(true)})
	require.NoError(t, err)
	assert.Equal(t, applyplan.MediaPolicySkip, effective.Plan.MediaPolicy)

	effective, err = effectiveFromOverrides(base, &contracts.ReviewApplyOverrides{OverwriteExistingMedia: boolPtr(true)})
	require.NoError(t, err)
	assert.Equal(t, applyplan.MediaPolicyReplace, effective.Plan.MediaPolicy)

	_, err = effectiveFromOverrides(base, &contracts.ReviewApplyOverrides{Preset: stringPtr("bad")})
	assert.Error(t, err)

	effective, err = effectiveFromOverrides(base, &contracts.ReviewApplyOverrides{Preset: stringPtr("aggressive")})
	require.NoError(t, err)
	assert.Equal(t, applyplan.ScalarPreferScraper, effective.Plan.Merge.ScalarStrategy)
	assert.Equal(t, applyplan.ArrayReplace, effective.Plan.Merge.ArrayStrategy)

	effective, err = effectiveFromOverrides(base, &contracts.ReviewApplyOverrides{ScalarStrategy: stringPtr("prefer-scraper"), ArrayStrategy: stringPtr("replace")})
	require.NoError(t, err)
	assert.Equal(t, applyplan.ScalarPreferScraper, effective.Plan.Merge.ScalarStrategy)
	assert.Equal(t, applyplan.ArrayReplace, effective.Plan.Merge.ArrayStrategy)

	_, err = effectiveFromOverrides(&applyplan.Plan{Version: 2}, &contracts.ReviewApplyOverrides{})
	assert.Error(t, err)
}

func TestResolveApplyConfigPlanAwareErrors(t *testing.T) {
	snapshot := core.NewSnapshotForTesting(core.NewAPIRuntime(nil), core.APIConfig{})

	var organizeConflict contracts.OrganizeRequest
	require.NoError(t, json.Unmarshal([]byte(`{"destination":"/top","overrides":{"destination":"/nested"}}`), &organizeConflict))
	_, err := resolveOrganizeApplyConfig(snapshot, &stubControlledJob{status: statusWithPlan(t, applyplan.Default(applyplan.VideoOperationOrganize, "/dest"))}, organizeConflict)
	assert.Error(t, err)

	_, err = resolveOrganizeApplyConfig(snapshot, &stubControlledJob{status: &worker.BatchJobStatus{}}, contracts.OrganizeRequest{OperationMode: "organize"})
	assert.ErrorContains(t, err, "destination is required")

	_, err = resolveOrganizeApplyConfig(snapshot, &stubControlledJob{status: statusWithPlan(t, &applyplan.Plan{Version: 2, VideoOperation: applyplan.VideoOperationOrganize, Destination: "/dest"})}, contracts.OrganizeRequest{})
	assert.Error(t, err)

	_, err = resolveOrganizeApplyConfig(snapshot, &stubControlledJob{status: statusWithPlan(t, applyplan.Default(applyplan.VideoOperationRenameFile, ""))}, contracts.OrganizeRequest{Overrides: &contracts.ReviewApplyOverrides{ForceOverwrite: boolPtr(true)}})
	assert.Error(t, err)

	var updateConflict contracts.UpdateRequest
	require.NoError(t, json.Unmarshal([]byte(`{"preset":"aggressive","overrides":{"preset":"gap-fill"}}`), &updateConflict))
	_, err = resolveUpdateApplyConfig(snapshot, &stubControlledJob{status: &worker.BatchJobStatus{}}, updateConflict)
	assert.Error(t, err)
	_, err = resolveUpdateApplyConfig(snapshot, &stubControlledJob{status: statusWithPlan(t, applyplan.Default(applyplan.VideoOperationLeaveInPlace, ""))}, updateConflict)
	assert.Error(t, err)

	_, err = resolveUpdateApplyConfig(snapshot, &stubControlledJob{status: statusWithPlan(t, &applyplan.Plan{Version: 2, VideoOperation: applyplan.VideoOperationLeaveInPlace})}, contracts.UpdateRequest{})
	assert.Error(t, err)

	_, err = resolveUpdateApplyConfig(snapshot, &stubControlledJob{status: &worker.BatchJobStatus{}}, contracts.UpdateRequest{Overrides: &contracts.ReviewApplyOverrides{ScalarStrategy: stringPtr("bad")}})
	assert.Error(t, err)

	_, err = resolveUpdateApplyConfig(snapshot, &stubControlledJob{status: &worker.BatchJobStatus{}}, contracts.UpdateRequest{Overrides: &contracts.ReviewApplyOverrides{ForceOverwrite: boolPtr(true), PreserveNFO: boolPtr(true)}})
	assert.Error(t, err)

	_, err = resolveUpdateApplyConfig(snapshot, &stubControlledJob{status: &worker.BatchJobStatus{}}, contracts.UpdateRequest{Overrides: &contracts.ReviewApplyOverrides{SkipDownload: boolPtr(true), OverwriteExistingMedia: boolPtr(true)}})
	assert.Error(t, err)
}

func TestResolveApplyConfig_CallbackWiring(t *testing.T) {
	for _, tc := range []struct {
		name, start, done, fileStatus string
		complete                      websocket.ProgressStatus
		update                        bool
	}{
		{"organize", "Organizing", "Organized", "organized", websocket.ProgressStatusOrganizeCompleted, false},
		{"update", "Updating", "Updated", "updated", websocket.ProgressStatusUpdateCompleted, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := core.NewAPIRuntime(&core.APIDeps{})
			rt.Runtime = core.NewRuntimeState()
			hub := rt.Runtime.ResetWebSocketHub()
			connections, err := newTestWSConn()
			require.NoError(t, err)
			t.Cleanup(connections.Close)
			var writePumpDone <-chan struct{}
			t.Cleanup(func() {
				rt.Runtime.Shutdown()
				if writePumpDone != nil {
					select {
					case <-writePumpDone:
					case <-time.After(2 * time.Second):
						t.Error("timeout waiting for websocket WritePump shutdown")
					}
				}
			})
			writePumpDone, err = registerClientOnHub(hub, connections.serverConn, connections.clientConn)
			require.NoError(t, err)
			snapshot := core.NewSnapshotForTesting(rt, core.APIConfig{})
			job := &stubControlledJob{status: &worker.BatchJobStatus{}}
			job.status.TotalFiles = 5
			job.status.Completed = 2
			job.status.Failed = 1
			job.status.ApplyGeneration = 99
			resolve := func() worker.ApplyPhaseConfig {
				var cfg worker.ApplyPhaseConfig
				var err error
				if tc.update {
					cfg, err = resolveUpdateApplyConfig(snapshot, job, contracts.UpdateRequest{})
				} else {
					cfg, err = resolveOrganizeApplyConfig(snapshot, job, contracts.OrganizeRequest{OperationMode: string(operationmode.OperationModeInPlace)})
				}
				require.NoError(t, err)
				return cfg
			}
			first, second := resolve(), resolve()
			require.NotNil(t, first.ApplyGenerationRef)
			require.NotNil(t, second.ApplyGenerationRef)
			require.NotSame(t, first.ApplyGenerationRef, second.ApplyGenerationRef)
			assert.Zero(t, atomic.LoadUint64(first.ApplyGenerationRef))
			assert.Zero(t, atomic.LoadUint64(second.ApplyGenerationRef))
			atomic.StoreUint64(first.ApplyGenerationRef, 7)
			atomic.StoreUint64(second.ApplyGenerationRef, 11)

			for i, cfg := range []worker.ApplyPhaseConfig{first, second} {
				generation := []uint64{7, 11}[i]
				require.NotNil(t, cfg.OnFileOrganizeStart)
				require.NotNil(t, cfg.OnFileProgress)
				require.NotNil(t, cfg.OnFileOrganized)
				require.NotNil(t, cfg.OnFileFailed)
				require.NotNil(t, cfg.OnPhaseComplete)
				cfg.OnFileOrganizeStart("/source/movie.mp4")
				cfg.OnFileProgress(3, 5)
				cfg.OnFileOrganized("/source/movie.mp4")
				cfg.OnFileFailed("/source/bad.mp4", "failed")
				cfg.OnPhaseComplete(2, 1)
				for _, want := range []struct {
					status             websocket.ProgressStatus
					progress           float64
					file, message, err string
				}{
					{websocket.ProgressStatusPending, 0, "/source/movie.mp4", tc.start + " movie.mp4", ""},
					{websocket.ProgressStatusPending, 60, "", tc.done + " 3 of 5 files", ""},
					{websocket.ProgressStatus(tc.fileStatus), 100, "/source/movie.mp4", "", ""},
					{websocket.ProgressStatus("failed"), 100, "/source/bad.mp4", "", "failed"},
					{tc.complete, 100, "", tc.done + " 2 files, 1 failed", ""},
				} {
					require.NoError(t, connections.clientConn.SetReadDeadline(time.Now().Add(2*time.Second)))
					data, err := readUntilMessage(connections.clientConn, "stub-job")
					require.NoError(t, err)
					var msg websocket.ProgressMessage
					require.NoError(t, json.Unmarshal(data, &msg))
					assert.Equal(t, want.status, msg.Status)
					assert.Equal(t, want.progress, msg.Progress)
					assert.Equal(t, want.file, msg.FilePath)
					assert.Equal(t, want.message, msg.Message)
					assert.Equal(t, want.err, msg.Error)
					assert.Equal(t, generation, msg.ApplyGeneration)
					assert.Equal(t, 5, msg.TotalFiles)
					assert.Equal(t, 2, msg.Completed)
					assert.Equal(t, 1, msg.Failed)
				}
			}
		})
	}
}

func TestApplyProgressHelpers_NilAndGenerationPaths(t *testing.T) {
	assert.Equal(t, uint64(0), loadApplyGeneration(nil))
	assert.Nil(t, stampJobCountsForApply(nil, nil))

	var got *websocket.ProgressMessage
	generation := uint64(13)
	bcast := makeOrganizeFileFailedBroadcaster(&stubControlledJob{}, false, func(msg *websocket.ProgressMessage) {
		got = msg
	}, &generation)
	bcast("/source/movie.mp4", "organize failed")

	require.NotNil(t, got)
	assert.Equal(t, "failed", string(got.Status))
	assert.Equal(t, "organize failed", got.Error)
	assert.Equal(t, uint64(13), got.ApplyGeneration)
}

func TestApplyPlanAPIMatrix(t *testing.T) {
	t.Run("plan-only leave-in-place", func(t *testing.T) {
		plan := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
		got, projection, err := normalizeScrapePlan(StartScrapeInput{ApplyPlan: plan})
		require.NoError(t, err)
		assert.Equal(t, plan, got)
		assert.True(t, projection.Update)
	})

	t.Run("omitted null and empty review fields", func(t *testing.T) {
		var omitted, nullValue, empty contracts.OrganizeRequest
		require.NoError(t, json.Unmarshal([]byte(`{}`), &omitted))
		require.NoError(t, json.Unmarshal([]byte(`{"destination":null,"operation_mode":null}`), &nullValue))
		require.NoError(t, json.Unmarshal([]byte(`{"destination":"","operation_mode":""}`), &empty))
		assert.False(t, omitted.Has("destination"))
		assert.False(t, nullValue.Has("destination"))
		assert.False(t, nullValue.Has("operation_mode"))
		assert.True(t, empty.Has("destination"))
		assert.True(t, empty.Has("operation_mode"))
	})

	t.Run("dimension-only mirrors", func(t *testing.T) {
		plan := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
		plan.Merge.ScalarStrategy = applyplan.ScalarPreferScraper
		plan.Merge.ArrayStrategy = applyplan.ArrayReplace
		_, _, err := normalizeScrapePlan(StartScrapeInput{
			ApplyPlan: plan, ScalarStrategy: "prefer-scraper",
			MirrorPresence: planMirrors{scalarPresent: true},
		})
		require.NoError(t, err)
		_, _, err = normalizeScrapePlan(StartScrapeInput{
			ApplyPlan: plan, ArrayStrategy: "replace",
			MirrorPresence: planMirrors{arrayPresent: true},
		})
		require.NoError(t, err)
		_, _, err = normalizeScrapePlan(StartScrapeInput{
			ApplyPlan: plan, ScalarStrategy: "prefer-nfo",
			MirrorPresence: planMirrors{scalarPresent: true},
		})
		assert.ErrorContains(t, err, "scalar_strategy contradicts")
	})

	t.Run("preset mirror takes precedence over strategy mirrors", func(t *testing.T) {
		plan := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
		plan.Merge.ScalarStrategy = applyplan.ScalarPreferScraper
		plan.Merge.ArrayStrategy = applyplan.ArrayReplace
		plan.Merge.SourcePreset = applyplan.PresetAggressive
		_, _, err := normalizeScrapePlan(StartScrapeInput{
			ApplyPlan: plan, Preset: "aggressive", ScalarStrategy: "prefer-nfo", ArrayStrategy: "merge",
			MirrorPresence: planMirrors{presetPresent: true, scalarPresent: true, arrayPresent: true},
		})
		require.NoError(t, err)
	})

	t.Run("mode contradiction", func(t *testing.T) {
		plan := applyplan.Default(applyplan.VideoOperationRenameFile, "")
		_, _, err := normalizeScrapePlan(StartScrapeInput{
			ApplyPlan: plan, OperationMode: "in-place",
			MirrorPresence: planMirrors{operationPresent: true},
		})
		assert.ErrorContains(t, err, "operation_mode contradicts")
	})

	t.Run("true policies restore to false", func(t *testing.T) {
		plan := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
		plan.NFOOutput = applyplan.NFOOutputSkip
		plan.MediaPolicy = applyplan.MediaPolicyReplace
		effective, err := effectiveFromOverrides(plan, &contracts.ReviewApplyOverrides{
			SkipNFO: boolPtr(false), SkipDownload: boolPtr(false), OverwriteExistingMedia: boolPtr(false),
		})
		require.NoError(t, err)
		assert.Equal(t, applyplan.NFOOutputWrite, effective.Plan.NFOOutput)
		assert.Equal(t, applyplan.MediaPolicyMissing, effective.Plan.MediaPolicy)
	})

	t.Run("legacy update media contradiction", func(t *testing.T) {
		_, err := resolveUpdateApplyConfig(core.NewSnapshotForTesting(core.NewAPIRuntime(nil), core.APIConfig{}), &stubControlledJob{}, contracts.UpdateRequest{Overrides: &contracts.ReviewApplyOverrides{SkipDownload: boolPtr(true), OverwriteExistingMedia: boolPtr(true)}})
		assert.ErrorContains(t, err, "cannot both be true")
	})

	t.Run("media contradiction", func(t *testing.T) {
		plan := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
		_, err := effectiveFromOverrides(plan, &contracts.ReviewApplyOverrides{
			SkipDownload: boolPtr(true), OverwriteExistingMedia: boolPtr(true),
		})
		assert.ErrorContains(t, err, "cannot both be true")
	})

	t.Run("preset strategy contradiction", func(t *testing.T) {
		plan := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
		_, err := effectiveFromOverrides(plan, &contracts.ReviewApplyOverrides{
			Preset: stringPtr("aggressive"), ScalarStrategy: stringPtr("prefer-nfo"),
		})
		assert.ErrorContains(t, err, "preset contradicts scalar_strategy")
	})

	t.Run("leave-in-place no-op is revalidated", func(t *testing.T) {
		plan := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
		_, err := effectiveFromOverrides(plan, &contracts.ReviewApplyOverrides{
			SkipNFO: boolPtr(true), SkipDownload: boolPtr(true),
		})
		assert.ErrorContains(t, err, "no output")
	})
}

func TestPreviewHTTPApplyParity(t *testing.T) {
	root := t.TempDir()
	outputDir := filepath.Join(root, "output")
	require.NoError(t, os.MkdirAll(outputDir, 0o755))
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{root}
	cfg.Output.Template.FolderFormat = "<ID>"
	cfg.Output.Template.FileFormat = "<ID>"
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	router := gin.New()
	router.POST("/batch/:id/results/:resultId/preview", previewOrganize(rt))
	router.POST("/batch/:id/update", updateBatchJob(rt))
	router.POST("/batch/:id/organize", organizeJob(rt))

	tests := []struct {
		name        string
		operation   applyplan.VideoOperation
		destination string
		overrides   *contracts.ReviewApplyOverrides
	}{
		{"organize", applyplan.VideoOperationOrganize, outputDir, &contracts.ReviewApplyOverrides{Destination: stringPtr(outputDir), SkipNFO: boolPtr(true), SkipDownload: boolPtr(true)}},
		{"rename in place", applyplan.VideoOperationRenameInPlace, "", &contracts.ReviewApplyOverrides{SkipNFO: boolPtr(true), SkipDownload: boolPtr(true)}},
		{"rename file", applyplan.VideoOperationRenameFile, "", &contracts.ReviewApplyOverrides{SkipNFO: boolPtr(true), SkipDownload: boolPtr(true)}},
		{"leave in place", applyplan.VideoOperationLeaveInPlace, "", &contracts.ReviewApplyOverrides{SkipNFO: boolPtr(false), SkipDownload: boolPtr(true), PreserveNFO: boolPtr(true)}},
		{"metadata and artwork", applyplan.VideoOperationMetadataArtwork, "", &contracts.ReviewApplyOverrides{SkipNFO: boolPtr(false), SkipDownload: boolPtr(true)}},
	}
	for index, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			movieID := fmt.Sprintf("TEST-%03d", index+1)
			inputDir := filepath.Join(root, fmt.Sprintf("input-%d", index+1))
			require.NoError(t, os.MkdirAll(inputDir, 0o755))
			source := filepath.Join(inputDir, "raw.mp4")
			require.NoError(t, os.WriteFile(source, []byte("video"), 0o644))
			plan := applyplan.Default(tc.operation, tc.destination)
			job := createJobWithWF(deps, cfg, []string{source}, plan)
			setJobResult(job, source, &resultstore.MovieResult{ResultID: movieID + "-result", FileMatchInfo: models.FileMatchInfo{Path: source, MovieID: movieID}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: movieID, Title: "Test"}, StartedAt: time.Now()})
			controlled, ok := deps.JobStore.GetBatchJob(job.GetID())
			require.True(t, ok)

			previewRequest := contracts.OrganizePreviewRequest{Destination: tc.destination, Overrides: tc.overrides}
			if tc.overrides.SkipNFO != nil {
				previewRequest.SkipNFO = *tc.overrides.SkipNFO
			}
			if tc.overrides.SkipDownload != nil {
				previewRequest.SkipDownload = *tc.overrides.SkipDownload
			}
			payload, err := json.Marshal(previewRequest)
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/batch/"+job.GetID()+"/results/"+movieID+"-result/preview", bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var preview contracts.OrganizePreviewResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &preview))
			require.NotNil(t, preview.EffectiveApply)

			want := applyplan.Clone(plan)
			want.MediaPolicy = applyplan.MediaPolicySkip
			writeNFO := !*tc.overrides.SkipNFO
			if !writeNFO {
				want.NFOOutput = applyplan.NFOOutputSkip
			}
			assert.Equal(t, want, preview.EffectiveApply.Plan)
			merge := applyplan.MergeOverrideNone
			if tc.operation == applyplan.VideoOperationLeaveInPlace {
				merge = applyplan.MergeOverridePreserveNFO
			}
			assert.Equal(t, merge, preview.EffectiveApply.MergeOverride)
			var applyPath string
			var applyRequest any
			if tc.operation == applyplan.VideoOperationLeaveInPlace {
				assert.Contains(t, preview.VideoFiles, source)
				request := parityUpdateRequest(tc.overrides)
				applyCfg, applyErr := resolveUpdateApplyConfig(rt.Snapshot(), controlled, request)
				require.NoError(t, applyErr)
				assert.True(t, applyCfg.MergeOptions.PreserveNFO)
				assert.True(t, applyCfg.GenerateNFO)
				assert.True(t, applyCfg.ForceNFO)
				assert.False(t, applyCfg.Download)
				applyPath = "/batch/" + job.GetID() + "/update"
				applyRequest = request
			} else {
				request := parityOrganizeRequest(tc.destination, tc.overrides)
				applyCfg, applyErr := resolveOrganizeApplyConfig(rt.Snapshot(), controlled, request)
				require.NoError(t, applyErr)
				assert.Equal(t, writeNFO, applyCfg.GenerateNFO)
				assert.Equal(t, writeNFO, applyCfg.ForceNFO)
				assert.False(t, applyCfg.Download)
				assert.True(t, applyCfg.MergeOptions.ForceOverwrite)
				applyPath = "/batch/" + job.GetID() + "/organize"
				applyRequest = request
			}
			setJobStatus(job, models.JobStatusCompleted)
			applyPayload, err := json.Marshal(applyRequest)
			require.NoError(t, err)
			applyW := performJSONRequest(router, http.MethodPost, applyPath, bytes.NewReader(applyPayload))
			require.Equal(t, http.StatusOK, applyW.Code, applyW.Body.String())
			require.NotEmpty(t, preview.VideoFiles)
			expectedPath := preview.VideoFiles[0]
			if tc.operation == applyplan.VideoOperationLeaveInPlace {
				expectedPath = source
			}
			require.Eventually(t, func() bool {
				if _, statErr := os.Stat(expectedPath); statErr != nil {
					return false
				}
				if !writeNFO {
					return true
				}
				nfos, _ := filepath.Glob(filepath.Join(inputDir, "*.nfo"))
				return len(nfos) > 0
			}, 5*time.Second, 10*time.Millisecond)
			require.Eventually(t, func() bool {
				status := job.GetStatus().Status
				return status == models.JobStatusCompleted || status == models.JobStatusOrganized || status == models.JobStatusFailed
			}, 5*time.Second, 10*time.Millisecond)
			require.NotEqual(t, models.JobStatusFailed, job.GetStatus().Status)
		})
	}

	invalidPlan := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
	invalidPath := filepath.Join(root, "INVALID.mp4")
	invalidJob := createJobWithWF(deps, cfg, []string{invalidPath}, invalidPlan)
	setJobResult(invalidJob, invalidPath, &resultstore.MovieResult{ResultID: "invalid-result", FileMatchInfo: models.FileMatchInfo{Path: invalidPath, MovieID: "INVALID"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "INVALID"}, StartedAt: time.Now()})
	invalidControlled, ok := deps.JobStore.GetBatchJob(invalidJob.GetID())
	require.True(t, ok)
	invalid := []*contracts.ReviewApplyOverrides{
		{SkipDownload: boolPtr(true), OverwriteExistingMedia: boolPtr(true)},
		{SkipNFO: boolPtr(true), SkipDownload: boolPtr(true)},
		{ForceOverwrite: boolPtr(true), PreserveNFO: boolPtr(true)},
		{OperationMode: stringPtr("organize")},
	}
	for _, overrides := range invalid {
		payload, err := json.Marshal(contracts.OrganizePreviewRequest{Overrides: overrides})
		require.NoError(t, err)
		w := performJSONRequest(router, http.MethodPost, "/batch/"+invalidJob.GetID()+"/results/invalid-result/preview", bytes.NewReader(payload))
		assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		updateRequest := parityUpdateRequest(overrides)
		_, applyErr := resolveUpdateApplyConfig(rt.Snapshot(), invalidControlled, updateRequest)
		assert.Error(t, applyErr)
		applyPayload, err := json.Marshal(updateRequest)
		require.NoError(t, err)
		applyW := performJSONRequest(router, http.MethodPost, "/batch/"+invalidJob.GetID()+"/update", bytes.NewReader(applyPayload))
		assert.Equal(t, http.StatusBadRequest, applyW.Code, applyW.Body.String())
	}
}

func parityUpdateRequest(overrides *contracts.ReviewApplyOverrides) contracts.UpdateRequest {
	request := contracts.UpdateRequest{Overrides: overrides}
	if overrides == nil {
		return request
	}
	if overrides.ForceOverwrite != nil {
		request.ForceOverwrite = *overrides.ForceOverwrite
	}
	if overrides.OverwriteExistingMedia != nil {
		request.OverwriteExistingMedia = *overrides.OverwriteExistingMedia
	}
	if overrides.PreserveNFO != nil {
		request.PreserveNFO = *overrides.PreserveNFO
	}
	if overrides.Preset != nil {
		request.Preset = *overrides.Preset
	}
	if overrides.ScalarStrategy != nil {
		request.ScalarStrategy = *overrides.ScalarStrategy
	}
	if overrides.ArrayStrategy != nil {
		request.ArrayStrategy = *overrides.ArrayStrategy
	}
	if overrides.SkipNFO != nil {
		request.SkipNFO = *overrides.SkipNFO
	}
	if overrides.SkipDownload != nil {
		request.SkipDownload = *overrides.SkipDownload
	}
	return request
}

func parityOrganizeRequest(destination string, overrides *contracts.ReviewApplyOverrides) contracts.OrganizeRequest {
	request := contracts.OrganizeRequest{Destination: destination, Overrides: overrides}
	if overrides == nil {
		return request
	}
	if overrides.Destination != nil {
		request.Destination = *overrides.Destination
	}
	if overrides.OperationMode != nil {
		request.OperationMode = *overrides.OperationMode
	}
	if overrides.SkipNFO != nil {
		request.SkipNFO = *overrides.SkipNFO
	}
	if overrides.SkipDownload != nil {
		request.SkipDownload = *overrides.SkipDownload
	}
	return request
}

func TestPreviewApplyParity_InvalidOverrides(t *testing.T) {
	base := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
	tests := []struct {
		name      string
		overrides *contracts.ReviewApplyOverrides
	}{
		{"media contradiction", &contracts.ReviewApplyOverrides{SkipDownload: boolPtr(true), OverwriteExistingMedia: boolPtr(true)}},
		{"advanced override contradiction", &contracts.ReviewApplyOverrides{ForceOverwrite: boolPtr(true), PreserveNFO: boolPtr(true)}},
		{"preset contradiction", &contracts.ReviewApplyOverrides{Preset: stringPtr("aggressive"), ArrayStrategy: stringPtr("merge")}},
		{"operation contradiction", &contracts.ReviewApplyOverrides{OperationMode: stringPtr("organize")}},
		{"no output", &contracts.ReviewApplyOverrides{SkipNFO: boolPtr(true), SkipDownload: boolPtr(true)}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := effectiveFromOverrides(base, tc.overrides)
			assert.Error(t, err)
		})
	}
}

func TestStartScrapeUseCase_InvalidPlanAndDeniedDestination(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	root := t.TempDir()
	cfg.API.Security.AllowedDirectories = []string{root}
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)

	_, err := StartScrapeUseCase(context.Background(), rt, StartScrapeInput{
		ApplyPlan: &applyplan.Plan{Version: 2},
	})
	assert.ErrorContains(t, err, "invalid apply plan")

	_, err = StartScrapeUseCase(context.Background(), rt, StartScrapeInput{
		ApplyPlan: applyplan.Default(applyplan.VideoOperationOrganize, "/outside"),
	})
	assert.ErrorContains(t, err, "access denied")
}

func TestApplyPlanTrace_RequestPersistenceAndEffectiveConfig(t *testing.T) {
	tests := []struct {
		name          string
		operation     applyplan.VideoOperation
		wantUpdate    bool
		wantMode      operationmode.OperationMode
		wantApplySkip bool
		wantForceName bool
	}{
		{"organize", applyplan.VideoOperationOrganize, false, operationmode.OperationModeOrganize, false, false},
		{"rename in place", applyplan.VideoOperationRenameInPlace, false, operationmode.OperationModeInPlace, false, false},
		{"rename file", applyplan.VideoOperationRenameFile, false, operationmode.OperationModeInPlaceNoRenameFolder, false, true},
		{"leave in place", applyplan.VideoOperationLeaveInPlace, true, operationmode.OperationModeMetadataArtwork, true, false},
		{"metadata and artwork", applyplan.VideoOperationMetadataArtwork, false, operationmode.OperationModeMetadataArtwork, true, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			inputDir := filepath.Join(root, "input")
			outputDir := filepath.Join(root, "output")
			require.NoError(t, os.MkdirAll(inputDir, 0o755))
			require.NoError(t, os.MkdirAll(outputDir, 0o755))
			filePath := filepath.Join(inputDir, "IPX-123.mp4")
			require.NoError(t, os.WriteFile(filePath, []byte("video"), 0o644))

			cfg := config.DefaultConfig(nil, nil)
			cfg.API.Security.AllowedDirectories = []string{root}
			cfg.Output.Download.DownloadCover = false
			cfg.Output.Download.DownloadPoster = false
			cfg.Output.Download.DownloadTrailer = false
			cfg.Output.Download.DownloadExtrafanart = false
			deps := createTestDeps(t, cfg, "")
			rt := testkit.GetTestRuntime(deps)

			destination := ""
			if tc.operation == applyplan.VideoOperationOrganize {
				destination = outputDir
			}
			plan := applyplan.Default(tc.operation, destination)
			out, err := StartScrapeUseCase(context.Background(), rt, StartScrapeInput{
				Files: []string{filePath}, ApplyPlan: plan,
			})
			require.NoError(t, err)
			require.NotEmpty(t, out.JobID)

			// Wait for the job to reach a terminal status so async worker
			// goroutines finish before t.TempDir cleanup runs (otherwise
			// RemoveAll fails with "directory not empty").
			t.Cleanup(func() {
				for i := 0; i < 100; i++ {
					job, ok := deps.JobStore.GetBatchJob(out.JobID)
					if !ok {
						break
					}
					if s := job.GetStatus().Status; s == models.JobStatusCompleted || s == models.JobStatusOrganized || s == models.JobStatusFailed || s == models.JobStatusCancelled {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				rt.Shutdown()
			})

			row, err := deps.Repos.JobRepo.FindByID(context.Background(), out.JobID)
			require.NoError(t, err)
			persisted, decodeErrs := jobpersist.Decode(row)
			require.Empty(t, decodeErrs)
			require.NotNil(t, persisted.ApplyPlan)
			assert.Equal(t, plan, persisted.ApplyPlan)
			assert.Equal(t, tc.wantUpdate, persisted.Update)
			assert.Equal(t, tc.wantMode, persisted.OperationModeOverride)

			job := &stubControlledJob{status: statusWithPlan(t, persisted.ApplyPlan)}
			if tc.operation == applyplan.VideoOperationLeaveInPlace {
				applyCfg, applyErr := resolveUpdateApplyConfig(rt.Snapshot(), job, contracts.UpdateRequest{})
				require.NoError(t, applyErr)
				assert.True(t, applyCfg.OrganizeOptions.Skip)
				assert.Empty(t, applyCfg.Destination)
				return
			}
			applyCfg, applyErr := resolveOrganizeApplyConfig(rt.Snapshot(), job, contracts.OrganizeRequest{})
			require.NoError(t, applyErr)
			assert.Equal(t, tc.wantApplySkip, applyCfg.OrganizeOptions.Skip)
			assert.Equal(t, tc.wantForceName, applyCfg.OrganizeOptions.ForceRenameFile)
			assert.Equal(t, tc.wantMode, applyCfg.OperationModeOverride)
			assert.Equal(t, destination, applyCfg.Destination)
		})
	}
}

func TestRecoveryWarningProgressSurvivesRefusedPersistence(t *testing.T) {
	const warning = "Files updated; journal finalization is pending. Do not reapply."
	for _, update := range []bool{false, true} {
		job := &stubControlledJob{status: &worker.BatchJobStatus{Results: map[string]*resultstore.MovieResult{"/f.mp4": {Status: models.JobStatusFailed, Error: "old failure"}}}}
		var got *websocket.ProgressMessage
		var cfg worker.ApplyPhaseConfig
		ref := wireApplyProgressCallbacks(&cfg, job, update, func(msg *websocket.ProgressMessage) { got = msg })
		*ref = 23
		require.NotNil(t, cfg.OnFileRecoveryWarning)
		cfg.OnFileRecoveryWarning("/f.mp4", warning)
		require.NotNil(t, got)
		require.Equal(t, warning, got.RecoveryWarning)
		require.Equal(t, uint64(23), got.ApplyGeneration)
		require.Empty(t, got.Error)
		require.NotEqual(t, websocket.ProgressStatus("failed"), got.Status)
	}
}

// Handler level: an outstanding crop witness for the same poster fences the
// crop endpoint with a 409 until the witness is reconciled.
func TestPosterCrop_FencedByOutstandingCropWitness(t *testing.T) {
	_, job, router := cropJobFixture(t, "FENCE-001")
	witnessDir := filepath.Join("data/temp/posters", job.GetID())
	require.NoError(t, os.MkdirAll(witnessDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(witnessDir, ".crop-FENCE-001.crop-old.json"),
		[]byte(`{"poster_id":"FENCE-001","result_id":"res","stage_id":"FENCE-001.crop-old","cropped_url":"x","prev_revision":0}`), 0o644))

	w := postCrop(t, router, job, "FENCE-001", contracts.PosterCropRequest{X: 10, Y: 10, Width: 200, Height: 200})
	require.Equal(t, 409, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "crop witness")
}

// codex P2: a NON-absence read error on the canonical full-size source must
// abort the crop (409) rather than silently falling back to the cropped leg
// while the UI measured coordinates against full size.
func TestPosterCrop_StagingSourceReadError(t *testing.T) {
	deps, job, router := cropJobFixture(t, "RDERR-1")
	deps.Fs = &brokenFS{Fs: deps.GetFs(), failOpen: func(n string) bool {
		return strings.HasSuffix(n, "-full.jpg")
	}}
	w := postCrop(t, router, job, "RDERR-1", contracts.PosterCropRequest{X: 0, Y: 0, Width: 100, Height: 100})
	require.Equal(t, 409, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "staging source")
}

func TestApplyStartResponse_WaitsForAdmissionNotCompletion(t *testing.T) {
	deps := createTestDeps(t, &config.Config{}, "")
	rt := testkit.GetTestRuntime(deps)
	job := workermocks.NewMockBatchJobInterface(t)
	job.EXPECT().GetID().Return("receipt-timing-job")
	admissionEntered := make(chan struct{})
	allowAdmission := make(chan struct{})
	phaseWaiting := make(chan struct{})
	finishPhase := make(chan struct{})
	var releaseAdmission, releasePhase sync.Once
	t.Cleanup(func() {
		releaseAdmission.Do(func() { close(allowAdmission) })
		releasePhase.Do(func() { close(finishPhase) })
	})
	var generation uint64
	c, response := newGinCtx(t)
	job.EXPECT().StartApply(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, cfg worker.ApplyPhaseConfig) error {
		assert.Same(t, &generation, cfg.ApplyGenerationRef)
		close(admissionEntered)
		<-allowAdmission
		assert.False(t, c.Writer.Written(), "no response before admission finishes")
		atomic.StoreUint64(cfg.ApplyGenerationRef, 73)
		return nil
	}).Once()
	job.EXPECT().Wait().RunAndReturn(func() error {
		close(phaseWaiting)
		<-finishPhase
		return nil
	}).Once()
	handlerDone := make(chan struct{})
	go func() {
		defer close(handlerDone)
		prepareAndLaunchApply(c, rt, rt.Snapshot(), job, worker.ApplyPhaseConfig{ApplyGenerationRef: &generation}, "started")
	}()

	select {
	case <-admissionEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("StartApply did not reach admission")
	}
	select {
	case <-handlerDone:
		t.Fatal("HTTP response returned before admission finished")
	default:
	}
	releaseAdmission.Do(func() { close(allowAdmission) })
	select {
	case <-handlerDone:
	case <-time.After(3 * time.Second):
		t.Fatal("HTTP response waited for long-running apply completion")
	}
	require.Equal(t, http.StatusOK, response.Code)
	assert.JSONEq(t, `{"message":"started","apply_generation":73}`, response.Body.String())
	select {
	case <-phaseWaiting:
	case <-time.After(3 * time.Second):
		t.Fatal("apply phase was not joined in the background")
	}
	releasePhase.Do(func() { close(finishPhase) })
	require.True(t, rt.WaitBackgroundTasks(time.Second))
}

func TestOrganizeAndUpdateEndpointPlanConflicts(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{"/output"}
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)

	organizeBatch := createJobWithWF(deps, cfg, []string{"/source/organize.mp4"}, applyplan.Default(applyplan.VideoOperationLeaveInPlace, ""))
	setJobStatus(organizeBatch, models.JobStatusCompleted)
	organizeRouter := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(rt))
	body, err := json.Marshal(contracts.OrganizeRequest{Destination: "/output"})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/batch/"+organizeBatch.GetID()+"/organize", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	organizeRouter.ServeHTTP(w, req)
	assert.Equal(t, http.StatusConflict, w.Code)

	updateJob := createJobWithWF(deps, cfg, []string{"/source/update.mp4"}, applyplan.Default(applyplan.VideoOperationRenameFile, ""))
	setJobStatus(updateJob, models.JobStatusCompleted)
	updateRouter := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(rt))
	req = httptest.NewRequest(http.MethodPost, "/batch/"+updateJob.GetID()+"/update", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	updateRouter.ServeHTTP(w, req)
	assert.Equal(t, http.StatusConflict, w.Code)
}

func TestPreviewOrganizeErrorPaths(t *testing.T) {
	t.Run("destination required", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		cfg.Output.Operation.OperationMode = "preview"
		deps := createTestDeps(t, cfg, "")
		job := deps.JobStore.CreateJobBatch([]string{"/source/preview.mp4"})
		setJobStatus(job, models.JobStatusCompleted)
		router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(deps)))
		req := httptest.NewRequest(http.MethodPost, "/batch/"+job.GetID()+"/results/preview/preview", bytes.NewBufferString(`{}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "destination is required")
	})

	t.Run("workflow creation failure", func(t *testing.T) {
		cfg := badRegexConfig()
		cfg.Output.Operation.OperationMode = "in-place"
		deps := createTestDeps(t, cfg, "")
		job := deps.JobStore.CreateJobBatch([]string{"/source/failure.mp4"})
		setJobResult(job, "/source/failure.mp4", &resultstore.MovieResult{
			ResultID:      "failure",
			FileMatchInfo: models.FileMatchInfo{Path: "/source/failure.mp4", MovieID: "FAIL-001"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "FAIL-001", Title: "Failure"},
			StartedAt:     time.Now(),
		})
		router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(deps)))
		body := []byte(`{"operation_mode":"in-place"}`)
		req := httptest.NewRequest(http.MethodPost, "/batch/"+job.GetID()+"/results/failure/preview", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.Contains(t, w.Body.String(), "Failed to create workflow for preview")
	})

	t.Run("preview execution failure", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		cfg.Output.Operation.OperationMode = "in-place"
		deps := createTestDeps(t, cfg, "")
		job := createJobWithWF(deps, cfg, []string{"/source/cancelled.mp4"})
		setJobResult(job, "/source/cancelled.mp4", &resultstore.MovieResult{
			ResultID:      "cancelled",
			FileMatchInfo: models.FileMatchInfo{Path: "/source/cancelled.mp4", MovieID: "CANCEL-001"},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "CANCEL-001", Title: "Cancelled"},
			StartedAt:     time.Now(),
		})
		router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(deps)))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req := httptest.NewRequest(http.MethodPost, "/batch/"+job.GetID()+"/results/cancelled/preview", bytes.NewBufferString(`{"operation_mode":"in-place"}`)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.Contains(t, w.Body.String(), "context canceled")
	})
}
