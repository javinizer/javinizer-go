package models

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOperationTypeEnum_String(t *testing.T) {
	t.Parallel()
	tests := []struct {
		e    OperationTypeEnum
		want string
	}{
		{OperationTypeMove, "move"},
		{OperationTypeCopy, "copy"},
		{OperationTypeHardlink, "hardlink"},
		{OperationTypeSymlink, "symlink"},
		{OperationTypeUpdate, "update"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, tt.e.String())
	}
}

func TestOperationTypeEnum_MarshalJSON(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal(OperationTypeMove)
	require.NoError(t, err)
	assert.Equal(t, `"move"`, string(data))
}

func TestOperationTypeEnum_UnmarshalJSON(t *testing.T) {
	t.Parallel()
	var e OperationTypeEnum
	require.NoError(t, json.Unmarshal([]byte(`"copy"`), &e))
	assert.Equal(t, OperationTypeCopy, e)
}

func TestRevertStatusEnum_String(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "applied", RevertStatusApplied.String())
	assert.Equal(t, "reverted", RevertStatusReverted.String())
	assert.Equal(t, "failed", RevertStatusFailed.String())
}

func TestRevertOutcomeEnum_String(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "reverted", RevertOutcomeReverted.String())
	assert.Equal(t, "skipped", RevertOutcomeSkipped.String())
	assert.Equal(t, "failed", RevertOutcomeFailed.String())
}

func TestRevertReasonEnum_String(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "anchor_missing", RevertReasonAnchorMissing.String())
	assert.Equal(t, "destination_conflict", RevertReasonDestinationConflict.String())
	assert.Equal(t, "access_denied", RevertReasonAccessDenied.String())
	assert.Equal(t, "unexpected_path_state", RevertReasonUnexpectedPathState.String())
	assert.Equal(t, "nfo_restore_failed", RevertReasonNFORestoreFailed.String())
	assert.Equal(t, "generated_cleanup_failed", RevertReasonGeneratedCleanupFailed.String())
}

func TestRevertReasonEnum_MarshalJSON(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal(RevertReasonAnchorMissing)
	require.NoError(t, err)
	assert.Equal(t, `"anchor_missing"`, string(data))
}

func TestRevertReasonEnum_UnmarshalJSON(t *testing.T) {
	t.Parallel()
	var e RevertReasonEnum
	require.NoError(t, json.Unmarshal([]byte(`"access_denied"`), &e))
	assert.Equal(t, RevertReasonAccessDenied, e)
}

func TestBatchFileOperation_TableName(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "batch_file_operations", BatchFileOperation{}.TableName())
}

func TestRevertStatusEnum_JSONRoundTrip(t *testing.T) {
	t.Parallel()
	statuses := []RevertStatusEnum{RevertStatusApplied, RevertStatusReverted, RevertStatusFailed}
	for _, s := range statuses {
		data, err := json.Marshal(s)
		require.NoError(t, err)
		var got RevertStatusEnum
		require.NoError(t, json.Unmarshal(data, &got))
		assert.Equal(t, s, got)
	}
}

func TestRevertOutcomeEnum_JSONRoundTrip(t *testing.T) {
	t.Parallel()
	outcomes := []RevertOutcomeEnum{RevertOutcomeReverted, RevertOutcomeSkipped, RevertOutcomeFailed}
	for _, o := range outcomes {
		data, err := json.Marshal(o)
		require.NoError(t, err)
		var got RevertOutcomeEnum
		require.NoError(t, json.Unmarshal(data, &got))
		assert.Equal(t, o, got)
	}
}

func TestOperationTypeEnum_ScanRoundTrip(t *testing.T) {
	t.Parallel()
	for _, op := range []OperationTypeEnum{OperationTypeMove, OperationTypeCopy, OperationTypeUpdate} {
		v, err := op.Value()
		require.NoError(t, err)
		var got OperationTypeEnum
		require.NoError(t, got.Scan(v))
		assert.Equal(t, op, got)
	}
}

func TestRevertStatusEnum_ScanRoundTrip(t *testing.T) {
	t.Parallel()
	for _, s := range []RevertStatusEnum{RevertStatusApplied, RevertStatusReverted, RevertStatusFailed} {
		v, err := s.Value()
		require.NoError(t, err)
		var got RevertStatusEnum
		require.NoError(t, got.Scan(v))
		assert.Equal(t, s, got)
	}
}

func TestRevertOutcomeEnum_ScanRoundTrip(t *testing.T) {
	t.Parallel()
	for _, o := range []RevertOutcomeEnum{RevertOutcomeReverted, RevertOutcomeSkipped, RevertOutcomeFailed} {
		v, err := o.Value()
		require.NoError(t, err)
		var got RevertOutcomeEnum
		require.NoError(t, got.Scan(v))
		assert.Equal(t, o, got)
	}
}

func TestRevertReasonEnum_ScanRoundTrip(t *testing.T) {
	t.Parallel()
	for _, r := range []RevertReasonEnum{RevertReasonAnchorMissing, RevertReasonAccessDenied} {
		v, err := r.Value()
		require.NoError(t, err)
		var got RevertReasonEnum
		require.NoError(t, got.Scan(v))
		assert.Equal(t, r, got)
	}
}

// HasIdentityPin is the single presence classification for the hard-link
// pin: the explicit identity_pinned marker for new blobs, then the pre-marker
// evidence in precedence order (the ModUnix sentinel, then the strong bool).
// Every other pin shape, and every legacy row carrying NO identity evidence,
// must classify exactly as it always did (codex P2, PRRT_kwDORn9KaM6nHyl5).
func TestDeleteEntry_HasIdentityPin(t *testing.T) {
	testCases := []struct {
		name  string
		entry DeleteEntry
		want  bool
	}{
		{"explicit marker with an all-zero tuple", DeleteEntry{Path: "/lib/m.mkv", IdentityPinned: true}, true},
		{"explicit marker with a full epoch strong tuple", DeleteEntry{Path: "/lib/m.mkv", IdentityPinned: true, IdentityStrong: true, IdentityDev: 7, IdentityIno: 9, IdentitySize: 42}, true},
		{"legacy sentinel mtime only", DeleteEntry{Path: "/lib/m.mkv", IdentitySize: 42, IdentityModUnix: 1700000000}, true},
		{"legacy strong evidence overrides the zeroed sentinel", DeleteEntry{Path: "/lib/m.mkv", IdentityStrong: true, IdentityDev: 7, IdentityIno: 9, IdentitySize: 42}, true},
		{"legacy weak epoch row keeps its old reading", DeleteEntry{Path: "/lib/m.mkv", IdentitySize: 42}, false},
		{"zero value", DeleteEntry{}, false},
		{"sha pin", DeleteEntry{Path: "/lib/m.mkv", SHA256: "aa11"}, false},
		{"symlink pin", DeleteEntry{Path: "/lib/m.mkv", LinkTarget: "/in/m.mkv"}, false},
		{"copy partial pin", DeleteEntry{Path: "/lib/m.mkv", CopySize: 42, CopyPartialSHA256: "bb22"}, false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.entry.HasIdentityPin())
		})
	}
}

func TestEventCategory_String(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "scraper", EventCategoryScraper.String())
	assert.Equal(t, "organize", EventCategoryOrganize.String())
	assert.Equal(t, "system", EventCategorySystem.String())
}

func TestEventCategory_JSONRoundTrip(t *testing.T) {
	t.Parallel()
	for _, cat := range []EventCategory{EventCategoryScraper, EventCategoryOrganize, EventCategorySystem} {
		data, err := json.Marshal(cat)
		require.NoError(t, err)
		var got EventCategory
		require.NoError(t, json.Unmarshal(data, &got))
		assert.Equal(t, cat, got)
	}
}

func TestEventCategory_ScanRoundTrip(t *testing.T) {
	t.Parallel()
	for _, cat := range []EventCategory{EventCategoryScraper, EventCategoryOrganize, EventCategorySystem} {
		v, err := cat.Value()
		require.NoError(t, err)
		var got EventCategory
		require.NoError(t, got.Scan(v))
		assert.Equal(t, cat, got)
	}
}

func TestEventSeverity_String(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "debug", SeverityDebug.String())
	assert.Equal(t, "info", SeverityInfo.String())
	assert.Equal(t, "warn", SeverityWarn.String())
	assert.Equal(t, "error", SeverityError.String())
}

func TestEventSeverity_JSONRoundTrip(t *testing.T) {
	t.Parallel()
	for _, s := range []EventSeverity{SeverityDebug, SeverityInfo, SeverityWarn, SeverityError} {
		data, err := json.Marshal(s)
		require.NoError(t, err)
		var got EventSeverity
		require.NoError(t, json.Unmarshal(data, &got))
		assert.Equal(t, s, got)
	}
}

func TestEventSeverity_ScanRoundTrip(t *testing.T) {
	t.Parallel()
	for _, s := range []EventSeverity{SeverityDebug, SeverityInfo, SeverityWarn, SeverityError} {
		v, err := s.Value()
		require.NoError(t, err)
		var got EventSeverity
		require.NoError(t, got.Scan(v))
		assert.Equal(t, s, got)
	}
}

func TestEvent_TableName(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "events", Event{}.TableName())
}

// TestHistoryJSONMarshal tests JSON marshaling/unmarshaling for Metadata field
// AC-2.6.2: JSON marshaling for Metadata field (JSONB), operation serialization
func TestHistoryJSONMarshal(t *testing.T) {
	tests := []struct {
		name string
		h    *History
	}{
		{
			name: "marshal complete History",
			h: &History{
				ID:           1,
				MovieID:      "IPX-123",
				Operation:    HistoryOpScrape,
				OriginalPath: "/original/path/movie.mp4",
				NewPath:      "/new/path/IPX-123.mp4",
				Status:       HistoryStatusSuccess,
				ErrorMessage: "",
				Metadata:     `{"scraper":"r18dev","duration":120}`,
				DryRun:       false,
				CreatedAt:    time.Date(2023, 5, 15, 10, 30, 0, 0, time.UTC),
			},
		},
		{
			name: "marshal with empty Metadata",
			h: &History{
				ID:           2,
				MovieID:      "IPX-456",
				Operation:    HistoryOpOrganize,
				OriginalPath: "/source/file.mp4",
				NewPath:      "/dest/file.mp4",
				Status:       HistoryStatusSuccess,
				Metadata:     "",
				DryRun:       false,
				CreatedAt:    time.Date(2023, 5, 15, 10, 30, 0, 0, time.UTC),
			},
		},
		{
			name: "marshal with nested JSON Metadata",
			h: &History{
				ID:           3,
				MovieID:      "IPX-789",
				Operation:    HistoryOpDownload,
				OriginalPath: "",
				NewPath:      "/downloads/cover.jpg",
				Status:       HistoryStatusSuccess,
				Metadata:     `{"urls":{"cover":"https://example.com/cover.jpg"},"size":1024000}`,
				DryRun:       false,
				CreatedAt:    time.Date(2023, 5, 15, 10, 30, 0, 0, time.UTC),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// Marshal to JSON
			data, err := json.Marshal(tt.h)
			require.NoError(t, err)
			assert.NotEmpty(t, data)

			// Unmarshal back to struct
			var unmarshaled History
			err = json.Unmarshal(data, &unmarshaled)
			require.NoError(t, err)

			assert.Equal(t, tt.h.ID, unmarshaled.ID)
			assert.Equal(t, tt.h.MovieID, unmarshaled.MovieID)
			assert.Equal(t, tt.h.Operation, unmarshaled.Operation)
			assert.Equal(t, tt.h.Metadata, unmarshaled.Metadata)
			assert.Equal(t, tt.h.Status, unmarshaled.Status)
		})
	}
}

func TestJobStatus_String(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "pending", JobStatusPending.String())
	assert.Equal(t, "running", JobStatusRunning.String())
	assert.Equal(t, "completed", JobStatusCompleted.String())
	assert.Equal(t, "failed", JobStatusFailed.String())
	assert.Equal(t, "cancelled", JobStatusCancelled.String())
	assert.Equal(t, "organized", JobStatusOrganized.String())
	assert.Equal(t, "reverted", JobStatusReverted.String())
}

func TestJobStatus_MarshalJSON(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal(JobStatusRunning)
	require.NoError(t, err)
	assert.Equal(t, `"running"`, string(data))
}

func TestJobStatus_UnmarshalJSON(t *testing.T) {
	t.Parallel()
	var s JobStatus
	require.NoError(t, json.Unmarshal([]byte(`"completed"`), &s))
	assert.Equal(t, JobStatusCompleted, s)
}

func TestJobStatus_ScanRoundTrip(t *testing.T) {
	t.Parallel()
	for _, s := range []JobStatus{JobStatusPending, JobStatusRunning, JobStatusCompleted} {
		v, err := s.Value()
		require.NoError(t, err)
		var got JobStatus
		require.NoError(t, got.Scan(v))
		assert.Equal(t, s, got)
	}
}

func TestJob_TableName(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "jobs", Job{}.TableName())
}

func TestJob_ParseResults_Empty(t *testing.T) {
	t.Parallel()
	j := &Job{Results: ""}
	var v []string
	require.NoError(t, j.ParseResults(&v))
	assert.Nil(t, v)
}

func TestJob_ParseResults_Valid(t *testing.T) {
	t.Parallel()
	j := &Job{Results: `["a","b"]`}
	var v []string
	require.NoError(t, j.ParseResults(&v))
	assert.Equal(t, []string{"a", "b"}, v)
}

func TestJob_ParseResults_Invalid(t *testing.T) {
	t.Parallel()
	j := &Job{ID: "test-job", Results: `{invalid}`}
	var v any
	err := j.ParseResults(&v)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to parse results for job test-job")
}

func TestJob_ParseExcluded_Empty(t *testing.T) {
	t.Parallel()
	j := &Job{Excluded: ""}
	var v []string
	require.NoError(t, j.ParseExcluded(&v))
	assert.Nil(t, v)
}

func TestJob_ParseExcluded_Valid(t *testing.T) {
	t.Parallel()
	j := &Job{Excluded: `["x","y"]`}
	var v []string
	require.NoError(t, j.ParseExcluded(&v))
	assert.Equal(t, []string{"x", "y"}, v)
}

func TestJob_ParseExcluded_Invalid(t *testing.T) {
	t.Parallel()
	j := &Job{ID: "test-job", Excluded: `{bad}`}
	var v any
	err := j.ParseExcluded(&v)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to parse excluded for job test-job")
}

func TestParseJobID(t *testing.T) {
	tests := []struct {
		input   string
		wantErr bool
	}{
		// Valid inputs
		{"abc-123", false},
		{"550e8400-e29b-41d4-a716-446655440000", false},
		{"scrape", false},
		{"a", false},

		// Empty
		{"", true},

		// Path traversal
		{".", true},
		{"..", true},

		// Path separators
		{"/", true},
		{"\\", true},
		{"foo/bar", true},
		{"foo\\bar", true},
		{"/etc/passwd", true},
		{"C:\\Windows\\System32", true},

		// Mixed
		{"a/b", true},
		{"a\\b", true},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			id, err := ParseJobID(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Errorf("ParseJobID(%q) expected error, got nil", tt.input)
				}
			} else {
				if err != nil {
					t.Errorf("ParseJobID(%q) unexpected error: %v", tt.input, err)
				}
				if string(id) != tt.input {
					t.Errorf("ParseJobID(%q) = %q, want %q", tt.input, string(id), tt.input)
				}
			}
		})
	}
}

func TestMustJobID(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		id := MustJobID("abc-123")
		if string(id) != "abc-123" {
			t.Errorf("MustJobID = %q, want %q", string(id), "abc-123")
		}
	})

	t.Run("panics on invalid", func(t *testing.T) {
		defer func() {
			r := recover()
			if r == nil {
				t.Error("MustJobID expected panic for empty string")
			}
		}()
		MustJobID("")
	})
}

func TestNewJobID(t *testing.T) {
	id := NewJobID()
	if id.IsZero() {
		t.Error("NewJobID() returned zero value")
	}
	if !id.Valid() {
		t.Errorf("NewJobID() = %q, not valid", id)
	}
}

func TestSentinelJobID(t *testing.T) {
	id := SentinelJobID()
	if string(id) != "scrape" {
		t.Errorf("SentinelJobID() = %q, want %q", string(id), "scrape")
	}
	if !id.Valid() {
		t.Error("SentinelJobID() should be valid")
	}
}

func TestPrimaryUndoNeedsRetention(t *testing.T) {
	token := strings.Repeat("a", 32)
	j := PrimaryUndo{Token: token, State: "done", Source: "library", Destination: "original", Stage: "original.undo." + token, CleanupFrom: "library", Cleanup: "library.undo-remove." + token, SourceIdentity: PrimaryUndoIdentity{Strong: true}, StageIdentity: PrimaryUndoIdentity{Strong: true}, SHA256: strings.Repeat("b", 64)}
	op := BatchFileOperation{OriginalPath: "original", NewPath: "library", OperationType: OperationTypeMove}
	save := func(j *PrimaryUndo) BatchFileOperation {
		copy := op
		copy.GeneratedFiles = MarshalLedgerJSON(GeneratedFilesJSON{PrimaryUndo: j})
		return copy
	}
	require.False(t, PrimaryUndoNeedsRetention(save(nil)))
	require.False(t, PrimaryUndoNeedsRetention(save(&j)))
	rotated := j
	rotated.Stage += "." + token
	require.False(t, PrimaryUndoNeedsRetention(save(&rotated)))
	bad := op
	bad.GeneratedFiles = `{"primary_undo":`
	require.True(t, PrimaryUndoNeedsRetention(bad))
	for _, state := range []string{"planned", "copying", "sealed", "published", "unlinking", "primary_removed", "unknown", ""} {
		copy := j
		copy.State = state
		require.True(t, PrimaryUndoNeedsRetention(save(&copy)), state)
	}
	for _, change := range []func(*PrimaryUndo){
		func(j *PrimaryUndo) { j.Token = "bad" }, func(j *PrimaryUndo) { j.Token = "" }, func(j *PrimaryUndo) { j.SHA256 = "bad" }, func(j *PrimaryUndo) { j.SHA256 = "" },
		func(j *PrimaryUndo) { j.SourceIdentity.Strong = false }, func(j *PrimaryUndo) { j.StageIdentity.Strong = false }, func(j *PrimaryUndo) { j.Source = "" }, func(j *PrimaryUndo) { j.Destination = "" }, func(j *PrimaryUndo) { j.Source = j.Destination },
		func(j *PrimaryUndo) { j.Stage = "foreign" }, func(j *PrimaryUndo) { j.Stage += ".bad" }, func(j *PrimaryUndo) { j.Stage += "." + strings.Repeat("x", 32) }, func(j *PrimaryUndo) { j.CleanupFrom = "foreign" }, func(j *PrimaryUndo) { j.Cleanup = "foreign" }, func(j *PrimaryUndo) { j.Cleanup += "bad" }, func(j *PrimaryUndo) { j.SupersededStages = []PrimaryUndoStage{{Path: "pending"}} },
	} {
		copy := j
		change(&copy)
		require.True(t, PrimaryUndoNeedsRetention(save(&copy)))
	}
	for _, change := range []func(*BatchFileOperation){func(op *BatchFileOperation) { op.NewPath = "wrong" }, func(op *BatchFileOperation) { op.OriginalPath = "wrong" }, func(op *BatchFileOperation) { op.InPlaceRenamed = true }, func(op *BatchFileOperation) { op.OperationType = OperationTypeCopy }} {
		copy := save(&j)
		change(&copy)
		require.True(t, PrimaryUndoNeedsRetention(copy))
	}
}

func TestParseGeneratedFiles(t *testing.T) {
	gf, err := ParseGeneratedFiles("")
	require.NoError(t, err)
	require.Empty(t, gf.Delete)
	require.Empty(t, gf.Replacements)

	_, err = ParseGeneratedFiles(`{"delete":bogus`)
	require.Error(t, err, "malformed JSON surfaces")

	gf, err = ParseGeneratedFiles(`{"delete":["/a"],"move_back":[{"original_path":"/b","new_path":"/c"}],"replacements":[{"destination":"/d","backup":"/e","dest_seq":3}]}`)
	require.NoError(t, err)
	require.Equal(t, int64(3), gf.Replacements[0].DestSeq)
	require.Len(t, gf.MoveBack, 1)
}

func TestReplacementEntryPendingKindW19_NormalizationTable(t *testing.T) {
	cases := []struct {
		name  string
		entry ReplacementEntry
		want  string
	}{
		{"not pending has no kind", ReplacementEntry{}, ""},
		{"not pending ignores a kind field", ReplacementEntry{RestorePendingKind: RestorePendingKindRearmRefused}, ""},
		{"legacy pending (empty kind) defaults to clean", ReplacementEntry{RestorePending: true}, RestorePendingKindClean},
		{"explicit clean stays clean", ReplacementEntry{RestorePending: true, RestorePendingKind: RestorePendingKindClean}, RestorePendingKindClean},
		{"rearm-refused round-trips", ReplacementEntry{RestorePending: true, RestorePendingKind: RestorePendingKindRearmRefused}, RestorePendingKindRearmRefused},
		{"prune round-trips", ReplacementEntry{RestorePending: true, RestorePendingKind: RestorePendingKindPrune}, RestorePendingKindPrune},
		{
			"unknown kinds conservatively read as rearm-refused",
			ReplacementEntry{RestorePending: true, RestorePendingKind: "future-kind-from-a-newer-build"},
			RestorePendingKindRearmRefused,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, tc.entry.PendingKind())
		})
	}
}

func TestReplacementEntrySetRestorePendingW19_MergeDiscipline(t *testing.T) {
	t.Run("clean mark on a non-pending entry writes no kind field", func(t *testing.T) {
		e := ReplacementEntry{}
		require.True(t, e.SetRestorePending(RestorePendingKindClean))
		require.True(t, e.RestorePending)
		require.Equal(t, "", e.RestorePendingKind, "the clean kind stays unwritten (omitempty) for legacy blob parity")
		require.Equal(t, RestorePendingKindClean, e.PendingKind())
	})

	t.Run("prune mark writes an explicit kind", func(t *testing.T) {
		e := ReplacementEntry{}
		require.True(t, e.SetRestorePending(RestorePendingKindPrune))
		require.Equal(t, RestorePendingKindPrune, e.RestorePendingKind)
		require.False(t, e.SetRestorePending(RestorePendingKindClean), "prune intent must not downgrade to restore-clean")

		clean := ReplacementEntry{RestorePending: true}
		require.True(t, clean.SetRestorePending(RestorePendingKindPrune), "prune cleanup upgrades a legacy clean marker")
		require.Equal(t, RestorePendingKindPrune, clean.PendingKind())

		refused := ReplacementEntry{RestorePending: true, RestorePendingKind: RestorePendingKindRearmRefused}
		require.False(t, refused.SetRestorePending(RestorePendingKindPrune), "prune cannot reclaim a name already proven unowned")
	})

	t.Run("rearm-refused mark on a non-pending entry writes the kind", func(t *testing.T) {
		e := ReplacementEntry{}
		require.True(t, e.SetRestorePending(RestorePendingKindRearmRefused))
		require.True(t, e.RestorePending)
		require.Equal(t, RestorePendingKindRearmRefused, e.RestorePendingKind)
	})

	t.Run("identical re-marks are no-ops", func(t *testing.T) {
		clean := ReplacementEntry{}
		require.True(t, clean.SetRestorePending(RestorePendingKindClean))
		require.False(t, clean.SetRestorePending(RestorePendingKindClean), "clean → clean is a no-change merge")

		refused := ReplacementEntry{}
		require.True(t, refused.SetRestorePending(RestorePendingKindRearmRefused))
		require.False(t, refused.SetRestorePending(RestorePendingKindRearmRefused), "rearm-refused → rearm-refused is a no-change merge")
	})

	t.Run("clean upgrades to rearm-refused, never the reverse", func(t *testing.T) {
		e := ReplacementEntry{}
		require.True(t, e.SetRestorePending(RestorePendingKindClean))
		require.True(t, e.SetRestorePending(RestorePendingKindRearmRefused),
			"a refused re-arm vacated the name: the clean mark MUST upgrade")
		require.Equal(t, RestorePendingKindRearmRefused, e.RestorePendingKind)

		require.False(t, e.SetRestorePending(RestorePendingKindClean),
			"a name once proven unowned never re-enters the removal path")
		require.Equal(t, RestorePendingKindRearmRefused, e.PendingKind(), "no downgrade")
	})
}
