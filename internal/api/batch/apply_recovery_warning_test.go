package batch

import (
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/websocket"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestRecoveryWarningAPIAndProgress(t *testing.T) {
	const warning = "Output committed; backup cleanup pending. Do not reapply."
	mr := &resultstore.MovieResult{RecoveryWarning: warning, Status: models.JobStatusCompleted}
	require.Equal(t, warning, movieResultToResponse(mr, nil).RecoveryWarning)
	require.Equal(t, warning, movieResultToSlimResponse(mr, nil).RecoveryWarning)
	for _, update := range []bool{false, true} {
		job := &stubControlledJob{status: &worker.BatchJobStatus{Results: map[string]*resultstore.MovieResult{"/f.mp4": mr}}}
		var got *websocket.ProgressMessage
		makeOrganizeFileOrganizedBroadcaster(job, update, func(msg *websocket.ProgressMessage) { got = msg })("/f.mp4")
		require.NotNil(t, got)
		require.Equal(t, warning, got.RecoveryWarning)
		require.NotEqual(t, websocket.ProgressStatus("failed"), got.Status)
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
