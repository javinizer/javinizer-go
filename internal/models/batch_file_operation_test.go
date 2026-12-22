package models

import (
	"database/sql/driver"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func assertEnumRoundTrip[T interface {
	~string
	String() string
	Value() (driver.Value, error)
}, PT interface {
	*T
	Scan(any) error
}](t *testing.T, vals []T) {
	t.Helper()
	for _, v := range vals {
		assert.Equal(t, string(v), v.String())
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		assert.Equal(t, `"`+string(v)+`"`, string(raw))
		var gotJSON T
		require.NoError(t, json.Unmarshal(raw, &gotJSON))
		assert.Equal(t, v, gotJSON)
		dv, err := v.Value()
		require.NoError(t, err)
		var gotScan T
		require.NoError(t, PT(&gotScan).Scan(dv))
		assert.Equal(t, v, gotScan)
	}
}

func TestEnumsAndTableNames(t *testing.T) {
	t.Parallel()
	assertEnumRoundTrip(t, []OperationTypeEnum{OperationTypeMove, OperationTypeCopy, OperationTypeHardlink, OperationTypeSymlink, OperationTypeUpdate})
	assertEnumRoundTrip(t, []RevertStatusEnum{RevertStatusApplied, RevertStatusReverted, RevertStatusFailed})
	assertEnumRoundTrip(t, []RevertOutcomeEnum{RevertOutcomeReverted, RevertOutcomeSkipped, RevertOutcomeFailed})
	assertEnumRoundTrip(t, []RevertReasonEnum{
		RevertReasonAnchorMissing, RevertReasonDestinationConflict, RevertReasonAccessDenied,
		RevertReasonUnexpectedPathState, RevertReasonNFORestoreFailed, RevertReasonGeneratedCleanupFailed,
	})
	assertEnumRoundTrip(t, []EventCategory{EventCategoryScraper, EventCategoryOrganize, EventCategorySystem})
	assertEnumRoundTrip(t, []EventSeverity{SeverityDebug, SeverityInfo, SeverityWarn, SeverityError})
	assertEnumRoundTrip(t, []JobStatus{JobStatusPending, JobStatusRunning, JobStatusCompleted, JobStatusFailed, JobStatusCancelled, JobStatusOrganized, JobStatusReverted})
	assertEnumRoundTrip(t, []RescrapeStatus{RescrapeStatusSuccess, RescrapeStatus("completed"), RescrapeStatus("pending")})

	var rs RescrapeStatus
	require.NoError(t, rs.Scan([]byte(`"needed"`)))
	assert.Error(t, rs.Scan(123))

	for _, op := range []HistoryOperation{HistoryOpScrape, HistoryOpOrganize, HistoryOpDownload, HistoryOpNFO} {
		assert.Equal(t, string(op), op.String())
	}
	v, err := HistoryOpScrape.Value()
	require.NoError(t, err)
	assert.Equal(t, "scrape", v)
	var hop HistoryOperation
	hop.Scan(123)
	assert.Equal(t, HistoryOperation(""), hop)

	for _, st := range []HistoryStatus{HistoryStatusSuccess, HistoryStatusFailed, HistoryStatusReverted} {
		assert.Equal(t, string(st), st.String())
	}
	v, err = HistoryStatusSuccess.Value()
	require.NoError(t, err)
	assert.Equal(t, "success", v)
	var hst HistoryStatus
	hst.Scan(42)
	assert.Equal(t, HistoryStatus(""), hst)

	for _, tc := range []struct {
		m    interface{ TableName() string }
		want string
	}{
		{BatchFileOperation{}, "batch_file_operations"},
		{Event{}, "events"},
		{Job{}, "jobs"},
		{Movie{}, "movies"},
		{MovieTranslation{}, "movie_translations"},
		{Actress{}, "actresses"},
		{ActressTranslation{}, "actress_translations"},
		{Genre{}, "genres"},
		{GenreTranslation{}, "genre_translations"},
		{MovieTag{}, "movie_tags"},
		{History{}, "history"},
		{Profile{}, "profiles"},
		{ApiToken{}, "api_tokens"},
		{MovieCredit{}, "movie_credits"},
		{MovieCreditReassignment{}, "movie_credit_reassignments"},
		{CreditCollision{}, "credit_collisions"},
	} {
		assert.Equal(t, tc.want, tc.m.TableName())
	}
}

func TestDeleteEntry_HasIdentityPin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		entry DeleteEntry
		want  bool
	}{
		{"explicit zero tuple", DeleteEntry{Path: "/lib/m.mkv", IdentityPinned: true}, true},
		{"explicit strong tuple", DeleteEntry{Path: "/lib/m.mkv", IdentityPinned: true, IdentityStrong: true, IdentityDev: 7, IdentityIno: 9, IdentitySize: 42}, true},
		{"legacy mtime only", DeleteEntry{Path: "/lib/m.mkv", IdentitySize: 42, IdentityModUnix: 1700000000}, true},
		{"legacy strong", DeleteEntry{Path: "/lib/m.mkv", IdentityStrong: true, IdentityDev: 7, IdentityIno: 9, IdentitySize: 42}, true},
		{"legacy weak epoch", DeleteEntry{Path: "/lib/m.mkv", IdentitySize: 42}, false},
		{"zero value", DeleteEntry{}, false},
		{"sha pin", DeleteEntry{Path: "/lib/m.mkv", SHA256: "aa11"}, false},
		{"symlink pin", DeleteEntry{Path: "/lib/m.mkv", LinkTarget: "/in/m.mkv"}, false},
		{"copy partial pin", DeleteEntry{Path: "/lib/m.mkv", CopySize: 42, CopyPartialSHA256: "bb22"}, false},
	} {
		assert.Equal(t, tc.want, tc.entry.HasIdentityPin(), tc.name)
	}
}

func TestHistoryJSONMarshal(t *testing.T) {
	t.Parallel()
	ts := time.Date(2023, 5, 15, 10, 30, 0, 0, time.UTC)
	for _, h := range []*History{
		{ID: 1, MovieID: "IPX-123", Operation: HistoryOpScrape, OriginalPath: "/a.mp4", NewPath: "/b.mp4", Status: HistoryStatusSuccess, Metadata: `{"scraper":"r18dev"}`, CreatedAt: ts},
		{ID: 2, MovieID: "IPX-456", Operation: HistoryOpOrganize, OriginalPath: "/c.mp4", NewPath: "/d.mp4", Status: HistoryStatusSuccess, CreatedAt: ts},
		{ID: 3, MovieID: "IPX-789", Operation: HistoryOpDownload, NewPath: "/cover.jpg", Status: HistoryStatusSuccess, Metadata: `{"urls":{"cover":"https://example.com/c.jpg"}}`, CreatedAt: ts},
	} {
		data, err := json.Marshal(h)
		require.NoError(t, err)
		var got History
		require.NoError(t, json.Unmarshal(data, &got))
		assert.Equal(t, h.ID, got.ID)
		assert.Equal(t, h.MovieID, got.MovieID)
		assert.Equal(t, h.Operation, got.Operation)
		assert.Equal(t, h.Metadata, got.Metadata)
		assert.Equal(t, h.Status, got.Status)
	}
}

func TestJobParseAndIDs(t *testing.T) {
	t.Parallel()
	var s []string
	require.NoError(t, (&Job{}).ParseResults(&s))
	assert.Nil(t, s)
	require.NoError(t, (&Job{Results: `["a","b"]`}).ParseResults(&s))
	assert.Equal(t, []string{"a", "b"}, s)
	assert.ErrorContains(t, (&Job{ID: "j1", Results: `{bad}`}).ParseResults(&s), "failed to parse results for job j1")

	s = nil
	require.NoError(t, (&Job{}).ParseExcluded(&s))
	assert.Nil(t, s)
	require.NoError(t, (&Job{Excluded: `["x","y"]`}).ParseExcluded(&s))
	assert.Equal(t, []string{"x", "y"}, s)
	assert.ErrorContains(t, (&Job{ID: "j1", Excluded: `{bad}`}).ParseExcluded(&s), "failed to parse excluded for job j1")

	emptyJob := Job{ID: "empty-files", Status: JobStatusRunning, Results: `{"retained":true}`}
	beforeEmpty := emptyJob
	keep := []string{"/owned/a.mp4", "/owned/b.mp4"}
	require.NoError(t, emptyJob.ParseFiles(&keep))
	assert.Equal(t, []string{"/owned/a.mp4", "/owned/b.mp4"}, keep)
	assert.Equal(t, beforeEmpty, emptyJob)

	retryJob := Job{ID: "retry-files", Status: JobStatusCompleted, Files: `["/媒体/映画.mp4","C:\\動画\\作品.mp4"]`}
	beforeRetry := retryJob
	var invalidDest *[]string
	err := retryJob.ParseFiles(invalidDest)
	var invalidErr *json.InvalidUnmarshalError
	require.ErrorAs(t, err, &invalidErr)
	assert.Equal(t, reflect.TypeOf(invalidDest), invalidErr.Type)
	assert.EqualError(t, err, "failed to parse files for job retry-files: "+invalidErr.Error())
	var dest []string
	require.NoError(t, retryJob.ParseFiles(&dest))
	assert.Equal(t, []string{"/媒体/映画.mp4", `C:\動画\作品.mp4`}, dest)
	assert.Equal(t, beforeRetry, retryJob)

	for _, tc := range []struct {
		in      string
		wantErr bool
	}{
		{"abc-123", false}, {"550e8400-e29b-41d4-a716-446655440000", false}, {"scrape", false}, {"a", false},
		{"", true}, {".", true}, {"..", true}, {"/", true}, {"\\", true},
		{"foo/bar", true}, {"foo\\bar", true}, {"/etc/passwd", true}, {"C:\\Windows\\System32", true},
	} {
		id, err := ParseJobID(tc.in)
		if tc.wantErr {
			assert.Error(t, err, tc.in)
		} else {
			require.NoError(t, err, tc.in)
			assert.Equal(t, tc.in, string(id))
		}
	}

	assert.Equal(t, JobID("abc-123"), MustJobID("abc-123"))
	assert.Panics(t, func() { MustJobID("") })
	gen := NewJobID()
	assert.False(t, gen.IsZero())
	assert.True(t, gen.Valid())
	sent := SentinelJobID()
	assert.Equal(t, JobID("scrape"), sent)
	assert.True(t, sent.Valid())
}

func TestPrimaryUndoNeedsRetention(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("a", 32)
	j := PrimaryUndo{Token: token, State: "done", Source: "library", Destination: "original", Stage: "original.undo." + token, CleanupFrom: "library", Cleanup: "library.undo-remove." + token, SourceIdentity: PrimaryUndoIdentity{Strong: true}, StageIdentity: PrimaryUndoIdentity{Strong: true}, SHA256: strings.Repeat("b", 64)}
	op := BatchFileOperation{OriginalPath: "original", NewPath: "library", OperationType: OperationTypeMove}
	save := func(j *PrimaryUndo) BatchFileOperation {
		cp := op
		cp.GeneratedFiles = MarshalLedgerJSON(GeneratedFilesJSON{PrimaryUndo: j})
		return cp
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
		cp := j
		cp.State = state
		require.True(t, PrimaryUndoNeedsRetention(save(&cp)), state)
	}
	for _, change := range []func(*PrimaryUndo){
		func(j *PrimaryUndo) { j.Token = "bad" }, func(j *PrimaryUndo) { j.Token = "" },
		func(j *PrimaryUndo) { j.SHA256 = "bad" }, func(j *PrimaryUndo) { j.SHA256 = "" },
		func(j *PrimaryUndo) { j.SourceIdentity.Strong = false }, func(j *PrimaryUndo) { j.StageIdentity.Strong = false },
		func(j *PrimaryUndo) { j.Source = "" }, func(j *PrimaryUndo) { j.Destination = "" },
		func(j *PrimaryUndo) { j.Source = j.Destination }, func(j *PrimaryUndo) { j.Stage = "foreign" },
		func(j *PrimaryUndo) { j.Stage += ".bad" }, func(j *PrimaryUndo) { j.Stage += "." + strings.Repeat("x", 32) },
		func(j *PrimaryUndo) { j.CleanupFrom = "foreign" }, func(j *PrimaryUndo) { j.Cleanup = "foreign" },
		func(j *PrimaryUndo) { j.Cleanup += "bad" }, func(j *PrimaryUndo) { j.SupersededStages = []PrimaryUndoStage{{Path: "pending"}} },
	} {
		cp := j
		change(&cp)
		require.True(t, PrimaryUndoNeedsRetention(save(&cp)))
	}
	for _, change := range []func(*BatchFileOperation){
		func(op *BatchFileOperation) { op.NewPath = "wrong" },
		func(op *BatchFileOperation) { op.OriginalPath = "wrong" },
		func(op *BatchFileOperation) { op.InPlaceRenamed = true },
		func(op *BatchFileOperation) { op.OperationType = OperationTypeCopy },
	} {
		cp := save(&j)
		change(&cp)
		require.True(t, PrimaryUndoNeedsRetention(cp))
	}
}

func TestParseGeneratedFilesAndReplacementEntry(t *testing.T) {
	t.Parallel()
	gf, err := ParseGeneratedFiles("")
	require.NoError(t, err)
	assert.Empty(t, gf.Delete)
	assert.Empty(t, gf.Replacements)
	_, err = ParseGeneratedFiles(`{"delete":bogus`)
	assert.Error(t, err)
	gf, err = ParseGeneratedFiles(`{"delete":["/a"],"move_back":[{"original_path":"/b","new_path":"/c"}],"replacements":[{"destination":"/d","backup":"/e","dest_seq":3}]}`)
	require.NoError(t, err)
	assert.Equal(t, int64(3), gf.Replacements[0].DestSeq)
	assert.Len(t, gf.MoveBack, 1)

	for _, tc := range []struct {
		entry ReplacementEntry
		want  string
	}{
		{ReplacementEntry{}, ""},
		{ReplacementEntry{RestorePendingKind: RestorePendingKindRearmRefused}, ""},
		{ReplacementEntry{RestorePending: true}, RestorePendingKindClean},
		{ReplacementEntry{RestorePending: true, RestorePendingKind: RestorePendingKindClean}, RestorePendingKindClean},
		{ReplacementEntry{RestorePending: true, RestorePendingKind: RestorePendingKindRearmRefused}, RestorePendingKindRearmRefused},
		{ReplacementEntry{RestorePending: true, RestorePendingKind: RestorePendingKindPrune}, RestorePendingKindPrune},
		{ReplacementEntry{RestorePending: true, RestorePendingKind: "future-kind"}, RestorePendingKindRearmRefused},
	} {
		assert.Equal(t, tc.want, tc.entry.PendingKind())
	}

	var e ReplacementEntry
	require.True(t, e.SetRestorePending(RestorePendingKindClean))
	assert.True(t, e.RestorePending)
	assert.Equal(t, "", e.RestorePendingKind)
	assert.False(t, e.SetRestorePending(RestorePendingKindClean))
	require.True(t, e.SetRestorePending(RestorePendingKindRearmRefused))
	assert.Equal(t, RestorePendingKindRearmRefused, e.RestorePendingKind)
	assert.False(t, e.SetRestorePending(RestorePendingKindRearmRefused))
	assert.False(t, e.SetRestorePending(RestorePendingKindPrune))
	assert.False(t, e.SetRestorePending(RestorePendingKindClean))

	var p ReplacementEntry
	require.True(t, p.SetRestorePending(RestorePendingKindPrune))
	assert.Equal(t, RestorePendingKindPrune, p.RestorePendingKind)
	assert.False(t, p.SetRestorePending(RestorePendingKindClean))
	clean := ReplacementEntry{RestorePending: true}
	require.True(t, clean.SetRestorePending(RestorePendingKindPrune))
	assert.Equal(t, RestorePendingKindPrune, clean.PendingKind())
}
