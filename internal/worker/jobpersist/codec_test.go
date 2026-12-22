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

func TestApplyPlanCodecCases(t *testing.T) {
	t.Run("nil legacy plan", func(t *testing.T) {
		dbJob, err := Encode(Snapshot{ID: "legacy"})
		require.NoError(t, err)
		assert.Nil(t, dbJob.ApplyPlan)
		decoded, errs := Decode(dbJob)
		assert.Empty(t, errs)
		assert.Nil(t, decoded.ApplyPlan)
	})

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"malformed", `{`},
		{"unknown version", `{"version":2,"video_operation":"leave-in-place","nfo_output":"write","media_policy":"missing","merge":{"scalar_strategy":"prefer-nfo","array_strategy":"merge"}}`},
		{"invalid enum", `{"version":1,"video_operation":"bad","nfo_output":"write","media_policy":"missing"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := tc.raw
			decoded, errs := Decode(&models.Job{ID: tc.name, ApplyPlan: &raw})
			assert.Len(t, errs, 1)
			assert.Nil(t, decoded.ApplyPlan)
			assert.Equal(t, tc.name, decoded.ID)
		})
	}
}

func TestDecode_AllColumnsFail(t *testing.T) {
	// All 4 JSON columns have invalid JSON
	dbJob := &models.Job{
		ID:            "bad-job",
		Files:         "not json",
		Results:       "not json",
		Excluded:      "not json",
		FileMatchInfo: "not json",
	}
	snapshot, errs := Decode(dbJob)
	// Snapshot should still have scalar fields
	assert.Equal(t, "bad-job", snapshot.ID)
	assert.NotEmpty(t, errs, "should have errors for all 4 failed columns")
	// Maps should be empty (initialized, not nil)
	assert.NotNil(t, snapshot.Files)
	assert.NotNil(t, snapshot.Results)
	assert.NotNil(t, snapshot.Provenance)
	assert.NotNil(t, snapshot.Excluded)
	assert.NotNil(t, snapshot.FileMatchInfo)
}

func TestDecode_OldFormatWithProvenance(t *testing.T) {
	// Old MovieResult format with field_sources and actress_sources
	raw := `{"file1.mp4": {"file_match_info": {"path": "file1.mp4", "movie_id": "ABC-001"}, "movie": {"id": "ABC-001"}, "revision": 1, "status": "completed", "result_id": "r1", "field_sources": {"title": "dmm"}, "actress_sources": {"Actress A": "dmm"}}}`
	parsed, err := ParseResultsJSON([]byte(raw))
	require.NoError(t, err)
	require.Len(t, parsed.Results, 1)
	require.Len(t, parsed.Provenance, 1)
	prov := parsed.Provenance["file1.mp4"]
	assert.Equal(t, "dmm", prov.FieldSources["title"])
	assert.Equal(t, "dmm", prov.ActressSources["Actress A"])
}

func TestEncode_MarshalFilesError(t *testing.T) {
	original := MarshalFn
	MarshalFn = func(v any) ([]byte, error) { return nil, fmt.Errorf("marshal error") }
	defer func() { MarshalFn = original }()

	_, err := Encode(Snapshot{ID: "test"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to marshal files")
}

func TestEncode_MarshalResultsError(t *testing.T) {
	original := MarshalFn
	callCount := 0
	MarshalFn = func(v any) ([]byte, error) {
		callCount++
		if callCount == 2 {
			return nil, fmt.Errorf("marshal error")
		}
		return json.Marshal(v)
	}
	defer func() { MarshalFn = original }()

	_, err := Encode(Snapshot{ID: "test", Results: map[string]*resultstore.MovieResult{}})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to marshal results")
}

func TestEncode_MarshalExcludedError(t *testing.T) {
	original := MarshalFn
	callCount := 0
	MarshalFn = func(v any) ([]byte, error) {
		callCount++
		if callCount == 3 {
			return nil, fmt.Errorf("marshal error")
		}
		return json.Marshal(v)
	}
	defer func() { MarshalFn = original }()

	_, err := Encode(Snapshot{ID: "test", Excluded: map[string]bool{}})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to marshal excluded")
}

func TestEncode_MarshalFileMatchInfoError(t *testing.T) {
	original := MarshalFn
	callCount := 0
	MarshalFn = func(v any) ([]byte, error) {
		callCount++
		if callCount == 4 {
			return nil, fmt.Errorf("marshal error")
		}
		return json.Marshal(v)
	}
	defer func() { MarshalFn = original }()

	_, err := Encode(Snapshot{ID: "test", FileMatchInfo: map[string]models.FileMatchInfo{}})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to marshal file match info")
}

func TestEncode_ApplyPlanErrors(t *testing.T) {
	_, err := Encode(Snapshot{
		ID:        "invalid-plan",
		ApplyPlan: &applyplan.Plan{Version: 2},
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid apply plan")

	original := MarshalFn
	callCount := 0
	MarshalFn = func(v any) ([]byte, error) {
		callCount++
		if callCount == 5 {
			return nil, fmt.Errorf("marshal error")
		}
		return json.Marshal(v)
	}
	defer func() { MarshalFn = original }()

	_, err = Encode(Snapshot{ID: "apply-plan-marshal", ApplyPlan: applyplan.Default(applyplan.VideoOperationLeaveInPlace, "")})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to marshal apply plan")
}

func TestApplyRetryFailureProjectionGuardsAndRoundTrip(t *testing.T) {
	for _, variant := range []string{"matching", "already-failed", "blank-id", "missing-row", "new-revision", "new-identity", "other-path", "excluded", "no-movie", "running"} {
		t.Run(variant, func(t *testing.T) {
			row := &resultstore.MovieResult{ResultID: "r1", Revision: 7, RecoveryWarning: "previous apply warning", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ABC-123"}}
			failures := map[string]ApplyRetryFailure{"a": {ResultID: "r1", Revision: 7, Error: "fenced"}}
			excluded := map[string]bool{}
			switch variant {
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
			raw, err := Encode(Snapshot{ID: "retry-ledger", Results: map[string]*resultstore.MovieResult{"a": row}, ApplyRetryFailures: failures, Excluded: excluded})
			require.NoError(t, err)
			restored, errs := Decode(raw)
			require.Empty(t, errs)
			require.Equal(t, failures, restored.ApplyRetryFailures)
			var before *resultstore.MovieResult
			if restored.Results["a"] != nil {
				before = restored.Results["a"].Clone()
			}
			delta := ProjectApplyRetryFailures(restored.Results, restored.Excluded, restored.ApplyRetryFailures)
			if variant == "matching" || variant == "already-failed" {
				if variant == "matching" {
					require.Equal(t, 1, delta)
				} else {
					require.Zero(t, delta)
				}
				require.Empty(t, restored.Results["a"].RecoveryWarning)
				require.Equal(t, models.JobStatusFailed, restored.Results["a"].Status)
				require.Equal(t, uint64(7), restored.Results["a"].Revision)
			} else {
				require.Zero(t, delta)
				require.Equal(t, before, restored.Results["a"])
			}
		})
	}
}

// This test file exists to assert that the jobpersist package can be exercised
// end-to-end (Encode + Decode + ParseResultsJSON) without importing the worker
// package. The import list of codec_test.go and the parse test files in this
// package contains only:
//   - github.com/javinizer/javinizer-go/internal/models
//   - github.com/javinizer/javinizer-go/internal/operationmode
//   - github.com/javinizer/javinizer-go/internal/worker/resultstore
//   - stdlib + testify
//
// If `go list -deps ./internal/worker/jobpersist` ever includes
// `internal/worker`, the codec extraction has regressed. This is verified by
// the CI `go vet`/build step: any import of internal/worker from this package
// would be an import cycle (worker imports jobpersist), which the Go toolchain
// rejects at compile time.

func TestParseResultsJSON_LegacyWithProvenance(t *testing.T) {
	legacyResults := map[string]any{
		"file1.mp4": map[string]any{
			"file_path":       "file1.mp4",
			"movie_id":        "PROV-001",
			"status":          "completed",
			"data_type":       "movie",
			"field_sources":   map[string]string{"title": "r18dev", "maker": "dmm"},
			"actress_sources": map[string]string{"actress_0": "javdb"},
			"started_at":      "2026-01-01T00:00:00Z",
		},
	}
	resultsJSON, _ := json.Marshal(legacyResults)

	parsed, err := ParseResultsJSON(resultsJSON)
	require.NoError(t, err)
	require.Contains(t, parsed.Results, "file1.mp4")
	mr := parsed.Results["file1.mp4"]
	assert.Equal(t, "PROV-001", mr.FileMatchInfo.MovieID)

	require.NotNil(t, parsed.Provenance["file1.mp4"])
	assert.Equal(t, "r18dev", parsed.Provenance["file1.mp4"].FieldSources["title"])
	assert.Equal(t, "javdb", parsed.Provenance["file1.mp4"].ActressSources["actress_0"])
}

func TestParseResultsJSON_Empty(t *testing.T) {
	parsed, err := ParseResultsJSON(nil)
	require.NoError(t, err)
	assert.Empty(t, parsed.Results)
}

// TestParseResultsJSON_LegacyNilEntryNoPanic verifies that nil legacy
// entries don't panic on deref (parseLegacyFileResultFormat guards lfr == nil).
func TestParseResultsJSON_LegacyNilEntryNoPanic(t *testing.T) {
	legacy := `{
		"/v/NULL.mp4": null,
		"/v/OK.mp4": {
			"file_path": "/v/OK.mp4",
			"movie_id": "OK",
			"status": "completed",
			"data_type": "movie",
			"data": {"id": "OK"}
		}
	}`

	assert.NotPanics(t, func() {
		parsed, err := ParseResultsJSON([]byte(legacy))
		require.NoError(t, err)
		_, nullOk := parsed.Results["/v/NULL.mp4"]
		assert.False(t, nullOk, "null entry should be skipped")
	})
}

// TestParseResultsJSON_NullEntryInOldFormat verifies null entries in the
// old resultstore.MovieResult format are also skipped (pre-existing guard).
func TestParseResultsJSON_NullEntryInOldFormat(t *testing.T) {
	old := `{
		"/v/NULL.mp4": null,
		"/v/OK.mp4": {
			"file_match_info": {"path": "/v/OK.mp4", "movie_id": "OK"},
			"status": "completed",
			"movie": {"id": "OK"}
		}
	}`

	parsed, err := ParseResultsJSON([]byte(old))
	require.NoError(t, err)
	_, nullOk := parsed.Results["/v/NULL.mp4"]
	assert.False(t, nullOk, "null entry should be skipped")
	r := parsed.Results["/v/OK.mp4"]
	require.NotNil(t, r)
	assert.Equal(t, "OK", r.Movie.ID)
}

func TestParseResultsJSON_LegacyFormatInvalidJSON(t *testing.T) {
	raw := []byte(`{"file1.mp4": {"data_type": "movie"}, "file2.mp4": 123}`)
	_, err := ParseResultsJSON(raw)
	assert.Error(t, err)
}

func TestParseResultsJSON_EnvelopeFormatInvalidJSON(t *testing.T) {
	raw := []byte(`{"domain": "not a map"}`)
	_, err := ParseResultsJSON(raw)
	assert.Error(t, err)
}

func TestIssue277CollisionAndSkipReceiptsRoundTrip(t *testing.T) {
	plan := applyplan.Default(applyplan.VideoOperationOrganize, "/library")
	plan.VideoCollisionPolicy = videocollision.Skip
	conflict := &videocollision.ConflictError{Code: "VIDEO_COLLISION_STALE", Collision: videocollision.Collision{Source: "/incoming/a.mp4", Destination: "/library/a.mp4", Kind: "file", SourceSize: 7, DestinationSize: 9, ReviewToken: "server-receipt"}}
	snapshot := Snapshot{ID: "issue277", ApplyPlan: plan, ApplyGeneration: 3, Results: map[string]*resultstore.MovieResult{"a": {Status: models.JobStatusFailed, VideoCollision: conflict}, "b": {Status: models.JobStatusCompleted, VideoOutcome: "skipped"}}}
	row, err := Encode(snapshot)
	require.NoError(t, err)
	loaded, errs := Decode(row)
	require.Empty(t, errs)
	require.Equal(t, videocollision.Skip, loaded.ApplyPlan.VideoCollisionPolicy)
	require.Equal(t, uint64(3), loaded.ApplyGeneration)
	require.Equal(t, conflict, loaded.Results["a"].VideoCollision)
	require.Equal(t, "skipped", loaded.Results["b"].VideoOutcome)
	clone := loaded.Results["a"].Clone()
	clone.VideoCollision.Collision.Destination = "changed"
	require.Equal(t, "/library/a.mp4", loaded.Results["a"].VideoCollision.Collision.Destination)
}
