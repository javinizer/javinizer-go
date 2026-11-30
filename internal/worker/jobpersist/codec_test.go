package jobpersist

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEncodeDecode_RoundTrip(t *testing.T) {
	completedAt := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	organizedAt := time.Date(2026, 3, 1, 13, 0, 0, 0, time.UTC)

	original := Snapshot{
		ID:                    "round-trip-job",
		PruneVersion:          7,
		Status:                models.JobStatusCompleted,
		TotalFiles:            3,
		Completed:             2,
		Failed:                1,
		Progress:              66.6,
		Files:                 []string{"file1.mp4", "file2.mp4", "file3.mp4"},
		Results:               map[string]*resultstore.MovieResult{"file1.mp4": {Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ABC-001"}}},
		Provenance:            map[string]*resultstore.ProvenanceData{"file1.mp4": {FieldSources: map[string]string{"title": "r18dev"}}},
		Excluded:              map[string]bool{"file3.mp4": true},
		FileMatchInfo:         map[string]models.FileMatchInfo{"file1.mp4": {Path: "file1.mp4", MovieID: "ABC-001"}},
		Destination:           "/output",
		TempDir:               "/tmp/job",
		ProfileID:             "prof-123",
		OperationModeOverride: operationmode.OperationModeOrganize,
		ApplyPlan:             applyplan.Default(applyplan.VideoOperationLeaveInPlace, ""),
		StartedAt:             time.Date(2026, 3, 1, 11, 0, 0, 0, time.UTC),
		CompletedAt:           &completedAt,
		OrganizedAt:           &organizedAt,
		Update:                true,
		ApplyGeneration:       7,
	}

	dbJob, err := Encode(original)
	require.NoError(t, err)
	require.NotNil(t, dbJob)

	decoded, errs := Decode(dbJob)
	assert.Empty(t, errs, "round-trip should produce no decode errors")

	assert.Equal(t, original.ID, decoded.ID)
	assert.Equal(t, original.PruneVersion, decoded.PruneVersion)
	assert.Equal(t, original.Status, decoded.Status)
	assert.Equal(t, original.TotalFiles, decoded.TotalFiles)
	assert.Equal(t, original.Completed, decoded.Completed)
	assert.Equal(t, original.Failed, decoded.Failed)
	assert.InDelta(t, original.Progress, decoded.Progress, 0.001)
	assert.Equal(t, original.Files, decoded.Files)
	assert.Equal(t, original.Destination, decoded.Destination)
	assert.Equal(t, original.TempDir, decoded.TempDir)
	assert.Equal(t, original.ProfileID, decoded.ProfileID)
	assert.Equal(t, original.OperationModeOverride, decoded.OperationModeOverride)
	assert.Equal(t, original.ApplyPlan, decoded.ApplyPlan)
	assert.Equal(t, original.StartedAt, decoded.StartedAt)
	require.NotNil(t, decoded.CompletedAt)
	assert.Equal(t, *original.CompletedAt, *decoded.CompletedAt)
	require.NotNil(t, decoded.OrganizedAt)
	assert.Equal(t, *original.OrganizedAt, *decoded.OrganizedAt)
	assert.Nil(t, decoded.RevertedAt)
	assert.Equal(t, original.Update, decoded.Update)
	assert.Equal(t, original.ApplyGeneration, decoded.ApplyGeneration)
	assert.True(t, decoded.Excluded["file3.mp4"])
	assert.Equal(t, "ABC-001", decoded.Results["file1.mp4"].Movie.ID)
	assert.Equal(t, "r18dev", decoded.Provenance["file1.mp4"].FieldSources["title"])
	assert.Equal(t, "ABC-001", decoded.FileMatchInfo["file1.mp4"].MovieID)
}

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

func TestEncode_ResultsColumnIsEnvelope(t *testing.T) {
	snapshot := Snapshot{
		ID:      "envelope-check",
		Results: map[string]*resultstore.MovieResult{"file1.mp4": {Status: models.JobStatusCompleted}},
	}
	dbJob, err := Encode(snapshot)
	require.NoError(t, err)

	var envelope JobResultsEnvelope
	require.NoError(t, json.Unmarshal([]byte(dbJob.Results), &envelope))
	assert.Contains(t, envelope.Domain, "file1.mp4")
}

func TestDecode_AlwaysReturnsSnapshotWithScalarFields(t *testing.T) {
	dbJob := &models.Job{
		ID:            "scalar-job",
		Status:        models.JobStatusPending,
		TotalFiles:    5,
		Completed:     0,
		Failed:        0,
		Progress:      0,
		Files:         "not valid json",
		Results:       "also not valid json",
		Excluded:      "bad json too",
		FileMatchInfo: "more bad json",
		Destination:   "/dest",
		TempDir:       "/tmp",
	}

	snapshot, errs := Decode(dbJob)
	assert.Len(t, errs, 4, "one error per failed JSON column")
	assert.Equal(t, "scalar-job", snapshot.ID)
	assert.Equal(t, models.JobStatusPending, snapshot.Status)
	assert.Equal(t, 5, snapshot.TotalFiles)
	assert.Equal(t, "/dest", snapshot.Destination)
	assert.Equal(t, "/tmp", snapshot.TempDir)
	assert.NotNil(t, snapshot.Files)
	assert.NotNil(t, snapshot.Results)
	assert.NotNil(t, snapshot.Provenance)
	assert.NotNil(t, snapshot.Excluded)
	assert.NotNil(t, snapshot.FileMatchInfo)
}

func TestDecode_LegacyFormat(t *testing.T) {
	legacy := `{"file1.mp4": {"file_path": "file1.mp4", "movie_id": "LEG-001", "status": "completed", "data_type": "movie", "data": {"id": "LEG-001", "title": "Legacy"}, "started_at": "2026-01-01T00:00:00Z"}}`
	dbJob := &models.Job{ID: "legacy", Results: legacy}

	snapshot, errs := Decode(dbJob)
	assert.Empty(t, errs)
	require.Contains(t, snapshot.Results, "file1.mp4")
	mr := snapshot.Results["file1.mp4"]
	require.NotNil(t, mr.Movie)
	assert.Equal(t, "LEG-001", mr.Movie.ID)
}

func TestDecode_OldMovieResultFormat(t *testing.T) {
	old := `{"file1.mp4": {"file_match_info": {"path": "file1.mp4", "movie_id": "OLD-001"}, "status": "completed", "movie": {"id": "OLD-001"}}}`
	dbJob := &models.Job{ID: "old", Results: old}

	snapshot, errs := Decode(dbJob)
	assert.Empty(t, errs)
	require.Contains(t, snapshot.Results, "file1.mp4")
	assert.Equal(t, "OLD-001", snapshot.Results["file1.mp4"].Movie.ID)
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

func TestDecode_PartialFailure(t *testing.T) {
	// Some columns valid, some invalid
	dbJob := &models.Job{
		ID:            "partial-job",
		Files:         `["file1.mp4"]`,
		Results:       "not json",
		Excluded:      `{"file1.mp4":true}`,
		FileMatchInfo: "not json",
	}
	snapshot, errs := Decode(dbJob)
	assert.Equal(t, "partial-job", snapshot.ID)
	assert.Equal(t, []string{"file1.mp4"}, snapshot.Files)
	assert.True(t, snapshot.Excluded["file1.mp4"])
	assert.NotEmpty(t, errs, "should have errors for Results and FileMatchInfo")
}

func TestDecode_EmptyDBJob(t *testing.T) {
	dbJob := &models.Job{ID: "empty-job"}
	snapshot, errs := Decode(dbJob)
	assert.Equal(t, "empty-job", snapshot.ID)
	assert.Empty(t, errs, "empty columns should produce no errors")
	assert.Empty(t, snapshot.Files)
	assert.Empty(t, snapshot.Results)
}

func TestEncode_ProvenanceOmitEmpty(t *testing.T) {
	snapshot := Snapshot{
		ID:         "omit-test",
		Results:    map[string]*resultstore.MovieResult{},
		Provenance: nil,
	}
	dbJob, err := Encode(snapshot)
	require.NoError(t, err)
	assert.NotContains(t, dbJob.Results, "provenance", "provenance should be omitted when nil")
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
