package jobs

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
)

func TestBuildRevertResponse(t *testing.T) {
	tests := []struct {
		name         string
		jobID        string
		status       models.JobStatus
		result       *history.RevertBatchResult
		wantErrCount int
		assertExtra  func(*testing.T, *contracts.RevertResultResponse)
	}{
		{
			name:   "all reverted",
			jobID:  "job-1",
			status: models.JobStatusReverted,
			result: &history.RevertBatchResult{
				Total:     3,
				Succeeded: 3,
				Skipped:   0,
				Failed:    0,
				Outcomes: []history.RevertFileResult{
					{OperationID: 1, MovieID: "M1", Outcome: models.RevertOutcomeReverted},
					{OperationID: 2, MovieID: "M2", Outcome: models.RevertOutcomeReverted},
					{OperationID: 3, MovieID: "M3", Outcome: models.RevertOutcomeReverted},
				},
			},
			wantErrCount: 0,
			assertExtra: func(t *testing.T, resp *contracts.RevertResultResponse) {
				assert.Equal(t, "job-1", resp.JobID)
				assert.Equal(t, models.JobStatusReverted, resp.Status)
				assert.Equal(t, 3, resp.Total)
				assert.Equal(t, 3, resp.Succeeded)
				assert.Equal(t, 0, resp.Skipped)
				assert.Equal(t, 0, resp.Failed)
			},
		},
		{
			name:   "with failures",
			jobID:  "job-2",
			status: models.JobStatusOrganized,
			result: &history.RevertBatchResult{
				Total:     3,
				Succeeded: 1,
				Skipped:   1,
				Failed:    1,
				Outcomes: []history.RevertFileResult{
					{OperationID: 1, MovieID: "M1", Outcome: models.RevertOutcomeReverted},
					{OperationID: 2, MovieID: "M2", Outcome: models.RevertOutcomeSkipped, Reason: "already reverted"},
					{OperationID: 3, MovieID: "M3", Outcome: models.RevertOutcomeFailed, Error: "file not found"},
				},
			},
			wantErrCount: 2,
			assertExtra: func(t *testing.T, resp *contracts.RevertResultResponse) {
				assert.Equal(t, uint(2), resp.Errors[0].OperationID)
				assert.Equal(t, uint(3), resp.Errors[1].OperationID)
				assert.Equal(t, "file not found", resp.Errors[1].Error)
			},
		},
		{
			name:   "empty outcomes",
			jobID:  "job-empty",
			status: models.JobStatusOrganized,
			result: &history.RevertBatchResult{},
		},
		{
			name:   "partial failure",
			jobID:  "job-partial",
			status: models.JobStatusOrganized,
			result: &history.RevertBatchResult{
				Total:     2,
				Succeeded: 1,
				Skipped:   0,
				Failed:    1,
				Outcomes: []history.RevertFileResult{
					{OperationID: 1, MovieID: "M1", Outcome: models.RevertOutcomeReverted},
					{OperationID: 2, MovieID: "M2", Outcome: models.RevertOutcomeFailed, Error: "permission denied"},
				},
			},
			wantErrCount: 1,
			assertExtra: func(t *testing.T, resp *contracts.RevertResultResponse) {
				assert.Equal(t, uint(2), resp.Errors[0].OperationID)
				assert.Equal(t, "permission denied", resp.Errors[0].Error)
				assert.Equal(t, models.RevertOutcomeFailed, resp.Errors[0].Outcome)
			},
		},
		{
			name:   "mixed outcomes",
			jobID:  "job-mixed",
			status: models.JobStatusOrganized,
			result: &history.RevertBatchResult{
				Total:     4,
				Succeeded: 1,
				Skipped:   2,
				Failed:    1,
				Outcomes: []history.RevertFileResult{
					{OperationID: 1, MovieID: "M1", Outcome: models.RevertOutcomeReverted},
					{OperationID: 2, MovieID: "M2", Outcome: models.RevertOutcomeSkipped, Reason: "already reverted"},
					{OperationID: 3, MovieID: "M3", Outcome: models.RevertOutcomeSkipped, Reason: "source missing"},
					{OperationID: 4, MovieID: "M4", Outcome: models.RevertOutcomeFailed, Error: "permission denied"},
				},
			},
			wantErrCount: 3,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := buildRevertResponse(tc.jobID, tc.status, tc.result)
			assert.Len(t, resp.Errors, tc.wantErrCount)
			if tc.assertExtra != nil {
				tc.assertExtra(t, &resp)
			}
		})
	}
}

func TestEmitRevertEvent_NilEmitter(t *testing.T) {
	tests := []struct {
		name   string
		result *history.RevertBatchResult
	}{
		{"single success", &history.RevertBatchResult{Total: 1, Succeeded: 1}},
		{"warn severity", &history.RevertBatchResult{Total: 2, Succeeded: 1, Failed: 1}},
		{"error severity", &history.RevertBatchResult{Total: 1, Failed: 1}},
		{"skipped only info", &history.RevertBatchResult{Total: 2, Skipped: 2}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.NotPanics(t, func() {
				emitRevertEvent(context.Background(), nil, "test message", "job-1", tc.result, nil)
			})
		})
	}
}

func TestEmitRevertEvent_Severity(t *testing.T) {
	tests := []struct {
		name   string
		msg    string
		result *history.RevertBatchResult
		want   models.EventSeverity
	}{
		{"all success", "revert completed", &history.RevertBatchResult{Total: 2, Succeeded: 2}, models.SeverityInfo},
		{"partial failure", "revert partial", &history.RevertBatchResult{Total: 2, Succeeded: 1, Failed: 1}, models.SeverityWarn},
		{"all failed", "revert failed", &history.RevertBatchResult{Total: 2, Failed: 2}, models.SeverityError},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			emitter := &captureEventEmitter{}
			emitRevertEvent(context.Background(), emitter, tc.msg, "job-1", tc.result, nil)
			assert.Equal(t, tc.want, emitter.severity)
		})
	}
}

func TestEmitRevertEvent_ExtraFields(t *testing.T) {
	emitter := &captureEventEmitter{}
	result := &history.RevertBatchResult{Total: 1, Succeeded: 1}

	emitRevertEvent(context.Background(), emitter, "test", "job-1", result, map[string]any{"movie_id": "M1"})
	assert.NotNil(t, emitter.fields)
	assert.Equal(t, "M1", emitter.fields["movie_id"])
	assert.Equal(t, "job-1", emitter.fields["job_id"])
}

type captureEventEmitter struct {
	severity models.EventSeverity
	fields   map[string]any
}

func (e *captureEventEmitter) EmitScraperEvent(context.Context, string, string, models.EventSeverity, map[string]any) error {
	return nil
}

func (e *captureEventEmitter) EmitOrganizeEvent(_ context.Context, _, _ string, severity models.EventSeverity, fields map[string]any) error {
	e.severity = severity
	e.fields = fields
	return nil
}

func (e *captureEventEmitter) EmitSystemEvent(context.Context, string, string, models.EventSeverity, map[string]any) error {
	return nil
}

func (e *captureEventEmitter) Stats() (int64, int64) {
	return 0, 0
}
