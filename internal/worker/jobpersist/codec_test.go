package jobpersist

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/videocollision"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func TestApplyPlanDecodeAndEncodeErrors(t *testing.T) {
	dbJob, err := Encode(Snapshot{ID: "legacy"})
	require.NoError(t, err)
	decoded, errs := Decode(dbJob)
	assert.True(t, dbJob.ApplyPlan == nil && len(errs) == 0 && decoded.ApplyPlan == nil)

	for _, raw := range []string{`{`, `{"version":2,"video_operation":"leave-in-place","nfo_output":"write","media_policy":"missing","merge":{"scalar_strategy":"prefer-nfo","array_strategy":"merge"}}`, `{"version":1,"video_operation":"bad","nfo_output":"write","media_policy":"missing"}`} {
		r := raw
		d, es := Decode(&models.Job{ID: "x", ApplyPlan: &r})
		assert.True(t, len(es) == 1 && d.ApplyPlan == nil)
	}

	snap, es := Decode(&models.Job{ID: "bad", Files: "x", Results: "x", Excluded: "x", FileMatchInfo: "x"})
	assert.True(t, snap.ID == "bad" && len(es) > 0 && snap.Files != nil && snap.Results != nil && snap.Provenance != nil && snap.Excluded != nil && snap.FileMatchInfo != nil)

	p0, err := ParseResultsJSON(nil)
	require.NoError(t, err)
	assert.Empty(t, p0.Results)

	pOld, err := ParseResultsJSON([]byte(`{"/v/N.mp4":null,"f.mp4":{"file_match_info":{"path":"f.mp4","movie_id":"A-1"},"movie":{"id":"A-1"},"revision":1,"status":"completed","result_id":"r1","field_sources":{"title":"dmm"},"actress_sources":{"A":"dmm"}}}`))
	require.NoError(t, err)
	assert.True(t, pOld.Results["/v/N.mp4"] == nil && pOld.Results["f.mp4"].Movie.ID == "A-1" && pOld.Provenance["f.mp4"].FieldSources["title"] == "dmm" && pOld.Provenance["f.mp4"].ActressSources["A"] == "dmm")

	pLeg, err := ParseResultsJSON([]byte(`{"/v/N.mp4":null,"f.mp4":{"file_path":"f.mp4","movie_id":"P-1","status":"completed","data_type":"movie","data":{"id":"P-1"},"field_sources":{"title":"r18dev"},"actress_sources":{"a0":"javdb"},"started_at":"2026-01-01T00:00:00Z"}}`))
	require.NoError(t, err)
	assert.True(t, pLeg.Results["/v/N.mp4"] == nil && pLeg.Results["f.mp4"].FileMatchInfo.MovieID == "P-1" && pLeg.Provenance["f.mp4"].FieldSources["title"] == "r18dev" && pLeg.Provenance["f.mp4"].ActressSources["a0"] == "javdb")

	for _, raw := range []string{`{"f1":{"data_type":"movie"},"f2":123}`, `{"domain":"bad"}`} {
		_, err := ParseResultsJSON([]byte(raw))
		assert.Error(t, err)
	}

	_, err = Encode(Snapshot{ID: "inv", ApplyPlan: &applyplan.Plan{Version: 2}})
	assert.ErrorContains(t, err, "invalid apply plan")
	for _, tc := range []struct {
		failOn int
		want   string
		snap   Snapshot
	}{
		{1, "failed to marshal files", Snapshot{ID: "t"}},
		{2, "failed to marshal results", Snapshot{ID: "t", Results: map[string]*resultstore.MovieResult{}}},
		{3, "failed to marshal excluded", Snapshot{ID: "t", Excluded: map[string]bool{}}},
		{4, "failed to marshal file match info", Snapshot{ID: "t", FileMatchInfo: map[string]models.FileMatchInfo{}}},
		{5, "failed to marshal apply plan", Snapshot{ID: "t", ApplyPlan: applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")}},
	} {
		orig, calls := MarshalFn, 0
		MarshalFn = func(v any) ([]byte, error) {
			calls++
			if calls == tc.failOn {
				return nil, fmt.Errorf("err")
			}
			return json.Marshal(v)
		}
		_, err := Encode(tc.snap)
		MarshalFn = orig
		assert.ErrorContains(t, err, tc.want)
	}
}

func TestApplyRetryFailureProjectionGuardsAndRoundTrip(t *testing.T) {
	for _, v := range []string{"matching", "already-failed", "blank-id", "missing-row", "new-revision", "new-identity", "other-path", "excluded", "no-movie", "running"} {
		row := &resultstore.MovieResult{ResultID: "r1", Revision: 7, RecoveryWarning: "prev", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ABC-123"}}
		failures, excluded := map[string]ApplyRetryFailure{"a": {ResultID: "r1", Revision: 7, Error: "fenced"}}, map[string]bool{}
		switch v {
		case "already-failed":
			row.Status = models.JobStatusFailed
		case "blank-id":
			failures["a"] = ApplyRetryFailure{Revision: 7}
		case "missing-row":
			row = nil
		case "new-revision":
			row.Revision++
		case "new-identity":
			row.ResultID = "r2"
		case "other-path":
			failures["b"] = failures["a"]
			delete(failures, "a")
		case "excluded":
			excluded["a"] = true
		case "no-movie":
			row.Movie = nil
		case "running":
			row.Status = models.JobStatusRunning
		}
		raw, err := Encode(Snapshot{ID: "rl", Results: map[string]*resultstore.MovieResult{"a": row}, ApplyRetryFailures: failures, Excluded: excluded})
		require.NoError(t, err)
		restored, errs := Decode(raw)
		require.Empty(t, errs)
		require.Equal(t, failures, restored.ApplyRetryFailures)
		before := restored.Results["a"].Clone()
		delta := ProjectApplyRetryFailures(restored.Results, restored.Excluded, restored.ApplyRetryFailures)
		if v == "matching" || v == "already-failed" {
			wantD := 0
			if v == "matching" {
				wantD = 1
			}
			require.True(t, delta == wantD && restored.Results["a"].RecoveryWarning == "" && restored.Results["a"].Status == models.JobStatusFailed && restored.Results["a"].Revision == 7)
		} else {
			require.True(t, delta == 0)
			require.Equal(t, before, restored.Results["a"])
		}
	}
}

func TestIssue277CollisionAndSkipReceiptsRoundTrip(t *testing.T) {
	plan := applyplan.Default(applyplan.VideoOperationOrganize, "/library")
	plan.VideoCollisionPolicy = videocollision.Skip
	conflict := &videocollision.ConflictError{Code: "VIDEO_COLLISION_STALE", Collision: videocollision.Collision{Source: "/in/a.mp4", Destination: "/lib/a.mp4", Kind: "file", SourceSize: 7, DestinationSize: 9, ReviewToken: "tok"}}
	row, err := Encode(Snapshot{ID: "issue277", ApplyPlan: plan, ApplyGeneration: 3, Results: map[string]*resultstore.MovieResult{"a": {Status: models.JobStatusFailed, VideoCollision: conflict}, "b": {Status: models.JobStatusCompleted, VideoOutcome: "skipped"}}})
	require.NoError(t, err)
	loaded, errs := Decode(row)
	require.Empty(t, errs)
	require.True(t, loaded.ApplyPlan.VideoCollisionPolicy == videocollision.Skip && loaded.ApplyGeneration == 3 && loaded.Results["b"].VideoOutcome == "skipped")
	require.Equal(t, conflict, loaded.Results["a"].VideoCollision)
	clone := loaded.Results["a"].Clone()
	clone.VideoCollision.Collision.Destination = "changed"
	require.Equal(t, "/lib/a.mp4", loaded.Results["a"].VideoCollision.Collision.Destination)
}
