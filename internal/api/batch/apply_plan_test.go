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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/spf13/afero"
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
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/websocket"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

type errorReader struct{}

func (e *errorReader) Read([]byte) (int, error) { return 0, fmt.Errorf("read error") }
func (e *errorReader) Close() error             { return nil }

func TestNormalizeScrapePlanAndMirrors(t *testing.T) {
	assert.Equal(t, string(applyplan.ArrayMerge), arrayName(true))
	assert.Equal(t, string(applyplan.ArrayReplace), arrayName(false))
	assert.Empty(t, legacyMergeOptions(nil))
	assert.Empty(t, legacyMergeOptions(applyplan.Default(applyplan.VideoOperationRenameFile, "")))

	leave := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
	got, proj, err := normalizeScrapePlan(StartScrapeInput{ApplyPlan: leave})
	require.NoError(t, err)
	assert.Equal(t, leave, got)
	assert.True(t, proj.Update)

	preferScraper := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
	preferScraper.Merge.ScalarStrategy, preferScraper.Merge.ArrayStrategy = applyplan.ScalarPreferScraper, applyplan.ArrayReplace
	presetPlan := applyplan.Clone(preferScraper)
	presetPlan.Merge.SourcePreset = applyplan.PresetAggressive

	cases := []struct {
		name    string
		in      StartScrapeInput
		wantErr string
	}{
		{"update contradicts", StartScrapeInput{ApplyPlan: leave, Update: boolPtr(false), MirrorPresence: planMirrors{updatePresent: true}}, "update contradicts"},
		{"scalar matches", StartScrapeInput{ApplyPlan: preferScraper, ScalarStrategy: "prefer-scraper", MirrorPresence: planMirrors{scalarPresent: true}}, ""},
		{"array matches", StartScrapeInput{ApplyPlan: preferScraper, ArrayStrategy: "replace", MirrorPresence: planMirrors{arrayPresent: true}}, ""},
		{"scalar contradicts", StartScrapeInput{ApplyPlan: preferScraper, ScalarStrategy: "prefer-nfo", MirrorPresence: planMirrors{scalarPresent: true}}, "scalar_strategy contradicts"},
		{"preset overrides strategies", StartScrapeInput{ApplyPlan: presetPlan, Preset: "aggressive", ScalarStrategy: "prefer-nfo", ArrayStrategy: "merge", MirrorPresence: planMirrors{presetPresent: true, scalarPresent: true, arrayPresent: true}}, ""},
		{"mode contradicts", StartScrapeInput{ApplyPlan: applyplan.Default(applyplan.VideoOperationRenameFile, ""), OperationMode: "in-place", MirrorPresence: planMirrors{operationPresent: true}}, "operation_mode contradicts"},
		{"invalid version", StartScrapeInput{ApplyPlan: &applyplan.Plan{Version: 2}}, "version"},
		{"dest contradicts", StartScrapeInput{ApplyPlan: applyplan.Default(applyplan.VideoOperationOrganize, "/dest"), Destination: "/other", MirrorPresence: planMirrors{destinationPresent: true}}, "destination contradicts"},
		{"bad operation", StartScrapeInput{ApplyPlan: leave, OperationMode: "bad", MirrorPresence: planMirrors{operationPresent: true}}, "operation"},
		{"bad preset", StartScrapeInput{ApplyPlan: leave, Preset: "bad", MirrorPresence: planMirrors{presetPresent: true}}, "preset"},
		{"preset mismatch", StartScrapeInput{ApplyPlan: leave, Preset: "aggressive", MirrorPresence: planMirrors{presetPresent: true}}, "contradicts"},
		{"bad scalar", StartScrapeInput{ApplyPlan: leave, ScalarStrategy: "bad", MirrorPresence: planMirrors{scalarPresent: true}}, "scalar"},
		{"bad array", StartScrapeInput{ApplyPlan: leave, ArrayStrategy: "bad", MirrorPresence: planMirrors{arrayPresent: true}}, "array"},
		{"array mismatch", StartScrapeInput{ApplyPlan: leave, ArrayStrategy: "replace", MirrorPresence: planMirrors{arrayPresent: true}}, "contradicts"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := normalizeScrapePlan(tc.in)
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tc.wantErr)
			}
		})
	}
}

func TestReviewFieldPresenceAndEffectiveOverrides(t *testing.T) {
	var omitted, nullVal, empty contracts.OrganizeRequest
	require.NoError(t, json.Unmarshal([]byte(`{}`), &omitted))
	require.NoError(t, json.Unmarshal([]byte(`{"destination":null,"operation_mode":null}`), &nullVal))
	require.NoError(t, json.Unmarshal([]byte(`{"destination":"","operation_mode":""}`), &empty))
	assert.False(t, omitted.Has("destination"))
	assert.False(t, nullVal.Has("destination"))
	assert.False(t, nullVal.Has("operation_mode"))
	assert.True(t, empty.Has("destination"))
	assert.True(t, empty.Has("operation_mode"))

	var req contracts.UpdateRequest
	require.NoError(t, json.Unmarshal([]byte(`{"skip_download":false,"overwrite_existing_media":false,"preset":""}`), &req))
	ov, err := reviewOverridesForUpdate(req)
	require.NoError(t, err)
	require.NotNil(t, ov.SkipDownload)
	assert.False(t, *ov.SkipDownload)
	require.NotNil(t, ov.Preset)
	base := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
	base.MediaPolicy, base.Merge.ScalarStrategy, base.Merge.ArrayStrategy = applyplan.MediaPolicyReplace, applyplan.ScalarPreferScraper, applyplan.ArrayReplace
	eff, err := effectiveFromOverrides(base, ov)
	require.NoError(t, err)
	assert.Equal(t, applyplan.MediaPolicyMissing, eff.Plan.MediaPolicy)
	assert.Equal(t, applyplan.ScalarPreferNFO, eff.Plan.Merge.ScalarStrategy)
	assert.Equal(t, applyplan.ArrayMerge, eff.Plan.Merge.ArrayStrategy)
	assert.Empty(t, eff.Plan.Merge.SourcePreset)

	eff, err = effectiveFromOverrides(nil, nil)
	require.NoError(t, err)
	assert.Nil(t, eff)

	leave := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
	eff, err = effectiveFromOverrides(leave, nil)
	require.NoError(t, err)
	assert.Equal(t, leave, eff.Plan)

	eff, err = effectiveFromOverrides(leave, &contracts.ReviewApplyOverrides{ForceOverwrite: boolPtr(true)})
	require.NoError(t, err)
	assert.Equal(t, applyplan.MergeOverrideForceOverwrite, eff.MergeOverride)

	eff, err = effectiveFromOverrides(applyplan.Default(applyplan.VideoOperationRenameFile, ""), &contracts.ReviewApplyOverrides{Destination: strPtr("/ignored")})
	require.NoError(t, err)
	assert.Empty(t, eff.Plan.Destination)

	eff, err = effectiveFromOverrides(leave, &contracts.ReviewApplyOverrides{SkipDownload: boolPtr(true)})
	require.NoError(t, err)
	assert.Equal(t, applyplan.MediaPolicySkip, eff.Plan.MediaPolicy)

	eff, err = effectiveFromOverrides(leave, &contracts.ReviewApplyOverrides{OverwriteExistingMedia: boolPtr(true)})
	require.NoError(t, err)
	assert.Equal(t, applyplan.MediaPolicyReplace, eff.Plan.MediaPolicy)

	eff, err = effectiveFromOverrides(leave, &contracts.ReviewApplyOverrides{Preset: strPtr("aggressive")})
	require.NoError(t, err)
	assert.Equal(t, applyplan.ScalarPreferScraper, eff.Plan.Merge.ScalarStrategy)
	assert.Equal(t, applyplan.ArrayReplace, eff.Plan.Merge.ArrayStrategy)

	eff, err = effectiveFromOverrides(leave, &contracts.ReviewApplyOverrides{ScalarStrategy: strPtr("prefer-scraper"), ArrayStrategy: strPtr("replace")})
	require.NoError(t, err)
	assert.Equal(t, applyplan.ScalarPreferScraper, eff.Plan.Merge.ScalarStrategy)
	assert.Equal(t, applyplan.ArrayReplace, eff.Plan.Merge.ArrayStrategy)

	restore := applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")
	restore.NFOOutput, restore.MediaPolicy = applyplan.NFOOutputSkip, applyplan.MediaPolicyReplace
	eff, err = effectiveFromOverrides(restore, &contracts.ReviewApplyOverrides{SkipNFO: boolPtr(false), SkipDownload: boolPtr(false), OverwriteExistingMedia: boolPtr(false)})
	require.NoError(t, err)
	assert.Equal(t, applyplan.NFOOutputWrite, eff.Plan.NFOOutput)
	assert.Equal(t, applyplan.MediaPolicyMissing, eff.Plan.MediaPolicy)

	for _, tc := range []struct {
		name string
		plan *applyplan.Plan
		ov   *contracts.ReviewApplyOverrides
		want string
	}{
		{"bad mode", leave, &contracts.ReviewApplyOverrides{OperationMode: strPtr("bad")}, "invalid"},
		{"bad preset", leave, &contracts.ReviewApplyOverrides{Preset: strPtr("bad")}, "preset"},
		{"bad version", &applyplan.Plan{Version: 2}, &contracts.ReviewApplyOverrides{}, "version"},
		{"media conflict", leave, &contracts.ReviewApplyOverrides{SkipDownload: boolPtr(true), OverwriteExistingMedia: boolPtr(true)}, "cannot both be true"},
		{"force and preserve", leave, &contracts.ReviewApplyOverrides{ForceOverwrite: boolPtr(true), PreserveNFO: boolPtr(true)}, "cannot both be true"},
		{"preset vs scalar", leave, &contracts.ReviewApplyOverrides{Preset: strPtr("aggressive"), ScalarStrategy: strPtr("prefer-nfo")}, "preset contradicts scalar_strategy"},
		{"preset vs array", leave, &contracts.ReviewApplyOverrides{Preset: strPtr("aggressive"), ArrayStrategy: strPtr("merge")}, "preset contradicts"},
		{"op conflict", leave, &contracts.ReviewApplyOverrides{OperationMode: strPtr("organize")}, "contradicts"},
		{"no output", leave, &contracts.ReviewApplyOverrides{SkipNFO: boolPtr(true), SkipDownload: boolPtr(true)}, "no output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := effectiveFromOverrides(tc.plan, tc.ov)
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

func TestResolveApplyConfig_OverridesAndErrors(t *testing.T) {
	snap := core.NewSnapshotForTesting(core.NewAPIRuntime(nil), core.APIConfig{})
	cfg, err := resolveUpdateApplyConfig(snap, &stubControlledJob{}, contracts.UpdateRequest{Overrides: &contracts.ReviewApplyOverrides{
		SkipNFO: boolPtr(true), SkipDownload: boolPtr(true), OverwriteExistingMedia: boolPtr(false),
		ScalarStrategy: strPtr("prefer-scraper"), ArrayStrategy: strPtr("replace"),
		ForceOverwrite: boolPtr(false), PreserveNFO: boolPtr(false),
	}})
	require.NoError(t, err)
	assert.False(t, cfg.GenerateNFO)
	assert.False(t, cfg.Download)
	assert.False(t, cfg.OverwriteExistingMedia)
	assert.Equal(t, "prefer-scraper", string(cfg.MergeOptions.ScalarStrategy))
	assert.False(t, cfg.MergeOptions.ArrayStrategy)

	var orgConflict contracts.OrganizeRequest
	require.NoError(t, json.Unmarshal([]byte(`{"destination":"/top","overrides":{"destination":"/nested"}}`), &orgConflict))
	var updConflict contracts.UpdateRequest
	require.NoError(t, json.Unmarshal([]byte(`{"preset":"aggressive","overrides":{"preset":"gap-fill"}}`), &updConflict))

	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{"organize conflict", func() error {
			_, err := resolveOrganizeApplyConfig(snap, &stubControlledJob{status: statusWithPlan(t, applyplan.Default(applyplan.VideoOperationOrganize, "/dest"))}, orgConflict)
			return err
		}},
		{"organize missing dest", func() error {
			_, err := resolveOrganizeApplyConfig(snap, &stubControlledJob{status: &worker.BatchJobStatus{}}, contracts.OrganizeRequest{OperationMode: "organize"})
			return err
		}},
		{"organize bad version", func() error {
			_, err := resolveOrganizeApplyConfig(snap, &stubControlledJob{status: statusWithPlan(t, &applyplan.Plan{Version: 2, VideoOperation: applyplan.VideoOperationOrganize, Destination: "/dest"})}, contracts.OrganizeRequest{})
			return err
		}},
		{"organize invalid override", func() error {
			_, err := resolveOrganizeApplyConfig(snap, &stubControlledJob{status: statusWithPlan(t, applyplan.Default(applyplan.VideoOperationRenameFile, ""))}, contracts.OrganizeRequest{Overrides: &contracts.ReviewApplyOverrides{ForceOverwrite: boolPtr(true)}})
			return err
		}},
		{"update legacy conflict", func() error {
			_, err := resolveUpdateApplyConfig(snap, &stubControlledJob{status: &worker.BatchJobStatus{}}, updConflict)
			return err
		}},
		{"update plan conflict", func() error {
			_, err := resolveUpdateApplyConfig(snap, &stubControlledJob{status: statusWithPlan(t, applyplan.Default(applyplan.VideoOperationLeaveInPlace, ""))}, updConflict)
			return err
		}},
		{"update bad version", func() error {
			_, err := resolveUpdateApplyConfig(snap, &stubControlledJob{status: statusWithPlan(t, &applyplan.Plan{Version: 2, VideoOperation: applyplan.VideoOperationLeaveInPlace})}, contracts.UpdateRequest{})
			return err
		}},
		{"update bad scalar", func() error {
			_, err := resolveUpdateApplyConfig(snap, &stubControlledJob{status: &worker.BatchJobStatus{}}, contracts.UpdateRequest{Overrides: &contracts.ReviewApplyOverrides{ScalarStrategy: strPtr("bad")}})
			return err
		}},
		{"update force and preserve", func() error {
			_, err := resolveUpdateApplyConfig(snap, &stubControlledJob{status: &worker.BatchJobStatus{}}, contracts.UpdateRequest{Overrides: &contracts.ReviewApplyOverrides{ForceOverwrite: boolPtr(true), PreserveNFO: boolPtr(true)}})
			return err
		}},
		{"update media conflict", func() error {
			_, err := resolveUpdateApplyConfig(snap, &stubControlledJob{status: &worker.BatchJobStatus{}}, contracts.UpdateRequest{Overrides: &contracts.ReviewApplyOverrides{SkipDownload: boolPtr(true), OverwriteExistingMedia: boolPtr(true)}})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Error(t, tc.run()) })
	}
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
			rt, conns := setupWSHub(t)
			snap := core.NewSnapshotForTesting(rt, core.APIConfig{})
			job := &stubControlledJob{status: &worker.BatchJobStatus{TotalFiles: 5, Completed: 2, Failed: 1, ApplyGeneration: 99}}
			resolve := func() worker.ApplyPhaseConfig {
				var c worker.ApplyPhaseConfig
				var err error
				if tc.update {
					c, err = resolveUpdateApplyConfig(snap, job, contracts.UpdateRequest{})
				} else {
					c, err = resolveOrganizeApplyConfig(snap, job, contracts.OrganizeRequest{OperationMode: string(operationmode.OperationModeInPlace)})
				}
				require.NoError(t, err)
				return c
			}
			first, second := resolve(), resolve()
			require.NotSame(t, first.ApplyGenerationRef, second.ApplyGenerationRef)
			assert.Zero(t, atomic.LoadUint64(first.ApplyGenerationRef))
			atomic.StoreUint64(first.ApplyGenerationRef, 7)
			atomic.StoreUint64(second.ApplyGenerationRef, 11)
			for i, cfg := range []worker.ApplyPhaseConfig{first, second} {
				gen := []uint64{7, 11}[i]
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
					require.NoError(t, conns.clientConn.SetReadDeadline(time.Now().Add(2*time.Second)))
					data, err := readUntilMessage(conns.clientConn, "stub-job")
					require.NoError(t, err)
					var msg websocket.ProgressMessage
					require.NoError(t, json.Unmarshal(data, &msg))
					assert.Equal(t, want.status, msg.Status)
					assert.Equal(t, want.progress, msg.Progress)
					assert.Equal(t, want.file, msg.FilePath)
					assert.Equal(t, want.message, msg.Message)
					assert.Equal(t, want.err, msg.Error)
					assert.Equal(t, gen, msg.ApplyGeneration)
					assert.Equal(t, 5, msg.TotalFiles)
					assert.Equal(t, 2, msg.Completed)
					assert.Equal(t, 1, msg.Failed)
				}
			}
		})
	}
}

func TestApplyProgressHelpers_NilAndGenerationPaths(t *testing.T) {
	assert.Zero(t, loadApplyGeneration(nil))
	assert.Nil(t, stampJobCountsForApply(nil, nil))
	var got *websocket.ProgressMessage
	gen := uint64(13)
	makeOrganizeFileFailedBroadcaster(&stubControlledJob{}, false, func(m *websocket.ProgressMessage) { got = m }, &gen)("/source/movie.mp4", "organize failed")
	require.NotNil(t, got)
	assert.Equal(t, "failed", string(got.Status))
	assert.Equal(t, "organize failed", got.Error)
	assert.Equal(t, uint64(13), got.ApplyGeneration)
}

func TestPreviewHTTPApplyParity(t *testing.T) {
	root := t.TempDir()
	outputDir := filepath.Join(root, "output")
	require.NoError(t, os.MkdirAll(outputDir, 0o755))
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{root}
	cfg.Output.Template.FolderFormat, cfg.Output.Template.FileFormat = "<ID>", "<ID>"
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	r := gin.New()
	r.POST("/batch/:id/results/:resultId/preview", previewOrganize(rt))
	r.POST("/batch/:id/update", updateBatchJob(rt))
	r.POST("/batch/:id/organize", organizeJob(rt))

	tests := []struct {
		name        string
		op          applyplan.VideoOperation
		destination string
		ov          *contracts.ReviewApplyOverrides
	}{
		{"organize", applyplan.VideoOperationOrganize, outputDir, &contracts.ReviewApplyOverrides{Destination: strPtr(outputDir), SkipNFO: boolPtr(true), SkipDownload: boolPtr(true)}},
		{"rename in place", applyplan.VideoOperationRenameInPlace, "", &contracts.ReviewApplyOverrides{SkipNFO: boolPtr(true), SkipDownload: boolPtr(true)}},
		{"rename file", applyplan.VideoOperationRenameFile, "", &contracts.ReviewApplyOverrides{SkipNFO: boolPtr(true), SkipDownload: boolPtr(true)}},
		{"leave in place", applyplan.VideoOperationLeaveInPlace, "", &contracts.ReviewApplyOverrides{SkipNFO: boolPtr(false), SkipDownload: boolPtr(true), PreserveNFO: boolPtr(true)}},
		{"metadata and artwork", applyplan.VideoOperationMetadataArtwork, "", &contracts.ReviewApplyOverrides{SkipNFO: boolPtr(false), SkipDownload: boolPtr(true)}},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			id := fmt.Sprintf("TEST-%03d", i+1)
			inDir := filepath.Join(root, fmt.Sprintf("input-%d", i+1))
			require.NoError(t, os.MkdirAll(inDir, 0o755))
			src := filepath.Join(inDir, "raw.mp4")
			require.NoError(t, os.WriteFile(src, []byte("video"), 0o644))
			plan := applyplan.Default(tc.op, tc.destination)
			job := createJobWithWF(deps, cfg, []string{src}, plan)
			setJobResult(job, src, &resultstore.MovieResult{ResultID: id + "-result", FileMatchInfo: models.FileMatchInfo{Path: src, MovieID: id}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: id, Title: "Test"}, StartedAt: time.Now()})
			ctrl, ok := deps.JobStore.GetBatchJob(job.GetID())
			require.True(t, ok)

			w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/"+id+"-result/preview", contracts.OrganizePreviewRequest{Destination: tc.destination, Overrides: tc.ov, SkipNFO: *tc.ov.SkipNFO, SkipDownload: *tc.ov.SkipDownload})
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			prev := mustUnmarshal[contracts.OrganizePreviewResponse](t, w)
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
				assert.Contains(t, prev.VideoFiles, src)
				ur := parityUpdateRequest(tc.ov)
				ac, err := resolveUpdateApplyConfig(rt.Snapshot(), ctrl, ur)
				require.NoError(t, err)
				assert.True(t, ac.MergeOptions.PreserveNFO && ac.GenerateNFO && ac.ForceNFO && !ac.Download)
				applyPath, applyReq = "/batch/"+job.GetID()+"/update", ur
			} else {
				or := parityOrganizeRequest(tc.destination, tc.ov)
				ac, err := resolveOrganizeApplyConfig(rt.Snapshot(), ctrl, or)
				require.NoError(t, err)
				assert.Equal(t, writeNFO, ac.GenerateNFO)
				assert.Equal(t, writeNFO, ac.ForceNFO)
				assert.True(t, !ac.Download && ac.MergeOptions.ForceOverwrite)
				applyPath, applyReq = "/batch/"+job.GetID()+"/organize", or
			}
			setJobStatus(job, models.JobStatusCompleted)
			applyW := doJSON(t, r, http.MethodPost, applyPath, applyReq)
			require.Equal(t, http.StatusOK, applyW.Code, applyW.Body.String())
			require.NotEmpty(t, prev.VideoFiles)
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
	invCtrl, ok := deps.JobStore.GetBatchJob(invJob.GetID())
	require.True(t, ok)
	for _, ov := range []*contracts.ReviewApplyOverrides{
		{SkipDownload: boolPtr(true), OverwriteExistingMedia: boolPtr(true)},
		{SkipNFO: boolPtr(true), SkipDownload: boolPtr(true)},
		{ForceOverwrite: boolPtr(true), PreserveNFO: boolPtr(true)},
		{OperationMode: strPtr("organize")},
	} {
		w := doJSON(t, r, http.MethodPost, "/batch/"+invJob.GetID()+"/results/invalid-result/preview", contracts.OrganizePreviewRequest{Overrides: ov})
		assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		ur := parityUpdateRequest(ov)
		_, err := resolveUpdateApplyConfig(rt.Snapshot(), invCtrl, ur)
		assert.Error(t, err)
		assert.Equal(t, http.StatusBadRequest, doJSON(t, r, http.MethodPost, "/batch/"+invJob.GetID()+"/update", ur).Code)
	}
}

func parityUpdateRequest(ov *contracts.ReviewApplyOverrides) contracts.UpdateRequest {
	if ov == nil {
		return contracts.UpdateRequest{}
	}
	return contracts.UpdateRequest{
		Overrides: ov, ForceOverwrite: deref(ov.ForceOverwrite), OverwriteExistingMedia: deref(ov.OverwriteExistingMedia),
		PreserveNFO: deref(ov.PreserveNFO), Preset: deref(ov.Preset), ScalarStrategy: deref(ov.ScalarStrategy),
		ArrayStrategy: deref(ov.ArrayStrategy), SkipNFO: deref(ov.SkipNFO), SkipDownload: deref(ov.SkipDownload),
	}
}

func parityOrganizeRequest(dest string, ov *contracts.ReviewApplyOverrides) contracts.OrganizeRequest {
	if ov == nil {
		return contracts.OrganizeRequest{Destination: dest}
	}
	if ov.Destination != nil {
		dest = *ov.Destination
	}
	return contracts.OrganizeRequest{Destination: dest, Overrides: ov, OperationMode: deref(ov.OperationMode), SkipNFO: deref(ov.SkipNFO), SkipDownload: deref(ov.SkipDownload)}
}

func TestStartScrapeUseCase_InvalidPlanAndDeniedDestination(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{t.TempDir()}
	rt := testkit.GetTestRuntime(createTestDeps(t, cfg, ""))
	_, err := StartScrapeUseCase(context.Background(), rt, StartScrapeInput{ApplyPlan: &applyplan.Plan{Version: 2}})
	assert.ErrorContains(t, err, "invalid apply plan")
	_, err = StartScrapeUseCase(context.Background(), rt, StartScrapeInput{ApplyPlan: applyplan.Default(applyplan.VideoOperationOrganize, "/outside")})
	assert.ErrorContains(t, err, "access denied")
}

func TestApplyPlanTrace_RequestPersistenceAndEffectiveConfig(t *testing.T) {
	for _, tc := range []struct {
		name          string
		op            applyplan.VideoOperation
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			inDir, outDir := filepath.Join(root, "input"), filepath.Join(root, "output")
			require.NoError(t, os.MkdirAll(inDir, 0o755))
			require.NoError(t, os.MkdirAll(outDir, 0o755))
			fp := filepath.Join(inDir, "IPX-123.mp4")
			require.NoError(t, os.WriteFile(fp, []byte("video"), 0o644))
			cfg := config.DefaultConfig(nil, nil)
			cfg.API.Security.AllowedDirectories = []string{root}
			cfg.Output.Download.DownloadCover, cfg.Output.Download.DownloadPoster = false, false
			cfg.Output.Download.DownloadTrailer, cfg.Output.Download.DownloadExtrafanart = false, false
			deps := createTestDeps(t, cfg, "")
			rt := testkit.GetTestRuntime(deps)
			dest := ""
			if tc.op == applyplan.VideoOperationOrganize {
				dest = outDir
			}
			plan := applyplan.Default(tc.op, dest)
			out, err := StartScrapeUseCase(context.Background(), rt, StartScrapeInput{Files: []string{fp}, ApplyPlan: plan})
			require.NoError(t, err)
			require.NotEmpty(t, out.JobID)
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
			assert.Equal(t, plan, persisted.ApplyPlan)
			assert.Equal(t, tc.wantUpdate, persisted.Update)
			assert.Equal(t, tc.wantMode, persisted.OperationModeOverride)
			job := &stubControlledJob{status: statusWithPlan(t, persisted.ApplyPlan)}
			if tc.op == applyplan.VideoOperationLeaveInPlace {
				ac, err := resolveUpdateApplyConfig(rt.Snapshot(), job, contracts.UpdateRequest{})
				require.NoError(t, err)
				assert.True(t, ac.OrganizeOptions.Skip)
				assert.Empty(t, ac.Destination)
				return
			}
			ac, err := resolveOrganizeApplyConfig(rt.Snapshot(), job, contracts.OrganizeRequest{})
			require.NoError(t, err)
			assert.Equal(t, tc.wantApplySkip, ac.OrganizeOptions.Skip)
			assert.Equal(t, tc.wantForceName, ac.OrganizeOptions.ForceRenameFile)
			assert.Equal(t, tc.wantMode, ac.OperationModeOverride)
			assert.Equal(t, dest, ac.Destination)
		})
	}
}

func TestRecoveryWarningProgressSurvivesRefusedPersistence(t *testing.T) {
	const warning = "Files updated; journal finalization is pending. Do not reapply."
	for _, update := range []bool{false, true} {
		job := &stubControlledJob{status: &worker.BatchJobStatus{Results: map[string]*resultstore.MovieResult{"/f.mp4": {Status: models.JobStatusFailed, Error: "old failure"}}}}
		var got *websocket.ProgressMessage
		var cfg worker.ApplyPhaseConfig
		ref := wireApplyProgressCallbacks(&cfg, job, update, func(m *websocket.ProgressMessage) { got = m })
		*ref = 23
		cfg.OnFileRecoveryWarning("/f.mp4", warning)
		require.NotNil(t, got)
		require.Equal(t, warning, got.RecoveryWarning)
		require.Equal(t, uint64(23), got.ApplyGeneration)
		require.Empty(t, got.Error)
		require.NotEqual(t, websocket.ProgressStatus("failed"), got.Status)
	}
}

func TestPosterCropWitnessAndStagingErrors(t *testing.T) {
	t.Run("fenced by crop witness", func(t *testing.T) {
		_, job, r := cropJobFixture(t, "FENCE-001")
		dir := filepath.Join("data/temp/posters", job.GetID())
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".crop-FENCE-001.crop-old.json"), []byte(`{"poster_id":"FENCE-001","result_id":"res","stage_id":"FENCE-001.crop-old","cropped_url":"x","prev_revision":0}`), 0o644))
		w := postCrop(t, r, job, "FENCE-001", contracts.PosterCropRequest{X: 10, Y: 10, Width: 200, Height: 200})
		require.Equal(t, 409, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), "crop witness")
	})
	t.Run("staging source read error", func(t *testing.T) {
		deps, job, r := cropJobFixture(t, "RDERR-1")
		deps.Fs = &brokenFS{Fs: deps.GetFs(), failOpen: func(n string) bool { return filepath.Base(n) == "RDERR-1-full.jpg" }}
		w := postCrop(t, r, job, "RDERR-1", contracts.PosterCropRequest{X: 0, Y: 0, Width: 100, Height: 100})
		require.Equal(t, 409, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), "staging source")
	})
}

func TestApplyStartResponse_WaitsForAdmissionNotCompletion(t *testing.T) {
	rt := testkit.GetTestRuntime(createTestDeps(t, &config.Config{}, ""))
	job := workermocks.NewMockBatchJobInterface(t)
	job.EXPECT().GetID().Return("receipt-timing-job")
	entered, allow, waiting, finish := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var relAllow, relFinish sync.Once
	t.Cleanup(func() { relAllow.Do(func() { close(allow) }); relFinish.Do(func() { close(finish) }) })
	var gen uint64
	c, resp := newGinCtx(t)
	job.EXPECT().StartApply(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, cfg worker.ApplyPhaseConfig) error {
		assert.Same(t, &gen, cfg.ApplyGenerationRef)
		close(entered)
		<-allow
		assert.False(t, c.Writer.Written())
		atomic.StoreUint64(cfg.ApplyGenerationRef, 73)
		return nil
	}).Once()
	job.EXPECT().Wait().RunAndReturn(func() error { close(waiting); <-finish; return nil }).Once()
	done := make(chan struct{})
	go func() {
		defer close(done)
		prepareAndLaunchApply(c, rt, rt.Snapshot(), job, worker.ApplyPhaseConfig{ApplyGenerationRef: &gen}, "started")
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("StartApply did not reach admission")
	}
	select {
	case <-done:
		t.Fatal("HTTP response returned before admission finished")
	default:
	}
	relAllow.Do(func() { close(allow) })
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("HTTP response waited for apply completion")
	}
	require.Equal(t, http.StatusOK, resp.Code)
	assert.JSONEq(t, `{"message":"started","apply_generation":73}`, resp.Body.String())
	select {
	case <-waiting:
	case <-time.After(3 * time.Second):
		t.Fatal("apply phase not joined in background")
	}
	relFinish.Do(func() { close(finish) })
	require.True(t, rt.WaitBackgroundTasks(time.Second))
}

func TestOrganizeAndUpdateEndpointPlanConflicts(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{"/output"}
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	orgJob := createJobWithWF(deps, cfg, []string{"/source/organize.mp4"}, applyplan.Default(applyplan.VideoOperationLeaveInPlace, ""))
	setJobStatus(orgJob, models.JobStatusCompleted)
	assert.Equal(t, http.StatusConflict, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(rt)), http.MethodPost, "/batch/"+orgJob.GetID()+"/organize", contracts.OrganizeRequest{Destination: "/output"}).Code)
	updJob := createJobWithWF(deps, cfg, []string{"/source/update.mp4"}, applyplan.Default(applyplan.VideoOperationRenameFile, ""))
	setJobStatus(updJob, models.JobStatusCompleted)
	assert.Equal(t, http.StatusConflict, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(rt)), http.MethodPost, "/batch/"+updJob.GetID()+"/update", `{}`).Code)
}

func TestPreviewOrganizeErrorPaths(t *testing.T) {
	t.Run("destination required", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		cfg.Output.Operation.OperationMode = "preview"
		deps := createTestDeps(t, cfg, "")
		job := deps.JobStore.CreateJobBatch([]string{"/source/preview.mp4"})
		setJobStatus(job, models.JobStatusCompleted)
		w := doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(deps))), http.MethodPost, "/batch/"+job.GetID()+"/results/preview/preview", `{}`)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "destination is required")
	})
	t.Run("workflow creation failure", func(t *testing.T) {
		cfg := badRegexConfig()
		cfg.Output.Operation.OperationMode = "in-place"
		deps := createTestDeps(t, cfg, "")
		job := deps.JobStore.CreateJobBatch([]string{"/source/failure.mp4"})
		setJobResult(job, "/source/failure.mp4", &resultstore.MovieResult{ResultID: "failure", FileMatchInfo: models.FileMatchInfo{Path: "/source/failure.mp4", MovieID: "FAIL-001"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "FAIL-001", Title: "Failure"}, StartedAt: time.Now()})
		w := doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(deps))), http.MethodPost, "/batch/"+job.GetID()+"/results/failure/preview", `{"operation_mode":"in-place"}`)
		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.Contains(t, w.Body.String(), "Failed to create workflow for preview")
	})
	t.Run("preview execution failure", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		cfg.Output.Operation.OperationMode = "in-place"
		deps := createTestDeps(t, cfg, "")
		job := createJobWithWF(deps, cfg, []string{"/source/cancelled.mp4"})
		setJobResult(job, "/source/cancelled.mp4", &resultstore.MovieResult{ResultID: "cancelled", FileMatchInfo: models.FileMatchInfo{Path: "/source/cancelled.mp4", MovieID: "CANCEL-001"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "CANCEL-001", Title: "Cancelled"}, StartedAt: time.Now()})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req := httptest.NewRequest(http.MethodPost, "/batch/"+job.GetID()+"/results/cancelled/preview", bytes.NewBufferString(`{"operation_mode":"in-place"}`)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(deps))).ServeHTTP(w, req)
		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.Contains(t, w.Body.String(), "context canceled")
	})
	t.Run("default template studio year and canceled plan", func(t *testing.T) {
		root := t.TempDir()
		src := filepath.Join(root, "IPX-111.mp4")
		require.NoError(t, os.WriteFile(src, []byte("v"), 0o600))
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories = []string{root}
		cfg.Output.Operation.OperationMode = "organize"
		deps := createTestDeps(t, cfg, "")
		job := createJobWithWF(deps, cfg, []string{src})
		setJobResult(job, src, &resultstore.MovieResult{ResultID: "r1", FileMatchInfo: models.FileMatchInfo{Path: src, Name: "IPX-111.mp4", Extension: ".mp4", MovieID: "IPX-111"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "IPX-111", Title: "T", Maker: "M"}})
		w := doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(deps))), http.MethodPost, "/batch/"+job.GetID()+"/results/r1/preview", contracts.OrganizePreviewRequest{Destination: root})
		assert.Equal(t, http.StatusOK, w.Code, w.Body.String())

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := organizer.NewOrganizer(afero.NewMemMapFs(), &organizer.Config{}, nil, nil).PlanOrganize(ctx, organizer.OrganizeCmd{})
		assert.ErrorIs(t, err, context.Canceled)

		require.NoError(t, deps.Repos.DB.Exec("CREATE TRIGGER fail_revert_begin BEFORE INSERT ON batch_file_operations BEGIN SELECT RAISE(ABORT, 'revert begin unavailable'); END").Error)
		defer func() { _ = deps.Repos.DB.Exec("DROP TRIGGER IF EXISTS fail_revert_begin").Error }()
		setJobStatus(job, models.JobStatusCompleted)
		out := t.TempDir()
		cfg.API.Security.AllowedDirectories = []string{root, out}
		cfg.Output.Operation.AllowRevert = true
		testkit.GetTestRuntime(deps).SetConfig(cfg)
		ow := doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps))), http.MethodPost, "/batch/"+job.GetID()+"/organize", contracts.OrganizeRequest{Destination: out, SkipNFO: true, SkipDownload: true})
		require.Equal(t, http.StatusOK, ow.Code, ow.Body.String())
		_ = job.Wait()
		require.True(t, testkit.GetTestRuntime(deps).WaitBackgroundTasks(5*time.Second))
		assert.Contains(t, job.GetStatus().Results[src].Error, "revert")
	})
}

func TestOrganizeConsolidated(t *testing.T) {
	t.Run("invalid body", func(t *testing.T) {
		deps := createTestDeps(t, &config.Config{}, "")
		w := doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps))), http.MethodPost, "/batch/some-job/organize", "{bad json")
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
	t.Run("symlink mode", func(t *testing.T) {
		cfg := &config.Config{
			Output: config.OutputConfig{Operation: config.OutputOperationConfig{OperationMode: config.GetOperationMode("organize")}},
			API:    config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{"/output"}}},
		}
		deps := createTestDeps(t, cfg, "")
		job := createJobWithWF(deps, cfg, []string{"/path/to/TEST-001.mp4"})
		addMovieResult(job, "/path/to/TEST-001.mp4", "TEST-001", "Test")
		setJobStatus(job, models.JobStatusCompleted)
		w := doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps))), http.MethodPost, "/batch/"+job.GetID()+"/organize", contracts.OrganizeRequest{Destination: "/output", LinkMode: "soft"})
		require.Equal(t, http.StatusOK, w.Code)
	})
}

func TestUpdateBatchJobConsolidated(t *testing.T) {
	t.Run("with preset", func(t *testing.T) {
		cfg := &config.Config{
			Output:   config.OutputConfig{Operation: config.OutputOperationConfig{OperationMode: config.GetOperationMode("in-place")}},
			Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}},
		}
		rt := testkit.GetTestRuntime(createTestDeps(t, cfg, ""))
		job := rt.Deps().GetJobStore().CreateJobBatch([]string{})
		setJobStatus(job, models.JobStatusCompleted)
		w := doJSON(t, newTestRouter(http.MethodPost, "/api/v1/batch/:id/update", updateBatchJob(rt)), http.MethodPost, "/api/v1/batch/"+job.GetID()+"/update", `{"preset":"conservative","skip_nfo":false}`)
		assert.True(t, w.Code == http.StatusOK || w.Code == http.StatusInternalServerError, "got %d", w.Code)
	})
	cases := []struct {
		name, id, body, contains string
		status                   models.JobStatus
		want                     int
		errReader                bool
	}{
		{"invalid json", "", `{invalid json`, "Invalid request body", models.JobStatusCompleted, http.StatusBadRequest, false},
		{"job not found", "nonexistent-id", "", "Job not found", models.JobStatusCompleted, http.StatusNotFound, false},
		{"read error", "", "", "Failed to read request body", models.JobStatusCompleted, http.StatusBadRequest, true},
		{"mutually exclusive flags", "", `{"force_overwrite":true,"preserve_nfo":true}`, "mutually exclusive", models.JobStatusCompleted, http.StatusBadRequest, false},
		{"running job rejected", "", "", "already running", models.JobStatusRunning, http.StatusConflict, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig(nil, nil)
			deps := createTestDeps(t, cfg, "")
			job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-001.mp4"})
			addMovieResult(job, "/tmp/IPX-001.mp4", "TEST-001", "Test")
			setJobStatus(job, tc.status)
			if tc.status == models.JobStatusRunning {
				defer setJobStatus(job, models.JobStatusCompleted)
			}
			id := job.GetID()
			if tc.id != "" {
				id = tc.id
			}
			r := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))
			var w *httptest.ResponseRecorder
			if tc.errReader {
				req := httptest.NewRequest(http.MethodPost, "/batch/"+id+"/update", &errorReader{})
				req.Header.Set("Content-Type", "application/json")
				req.ContentLength = 100
				w = httptest.NewRecorder()
				r.ServeHTTP(w, req)
			} else if tc.body == "" {
				w = performRequest(r, http.MethodPost, "/batch/"+id+"/update", nil)
			} else {
				w = doJSON(t, r, http.MethodPost, "/batch/"+id+"/update", tc.body)
			}
			assert.Equal(t, tc.want, w.Code)
			assert.Contains(t, w.Body.String(), tc.contains)
		})
	}
}
