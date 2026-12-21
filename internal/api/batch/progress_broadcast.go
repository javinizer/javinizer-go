package batch

import (
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/websocket"
	"github.com/javinizer/javinizer-go/internal/worker"
)

func broadcastProgress(runtime *core.RuntimeState, msg *websocket.ProgressMessage) {
	if runtime == nil {
		return
	}
	if runtime.WebSocketHub() == nil {
		return
	}
	if err := runtime.WebSocketHub().BroadcastProgress(msg); err != nil {
		logging.Warnf("Failed to broadcast progress update for job %s: %v", msg.JobID, err)
	}
}

// wireApplyProgressCallbacks gives each config its own generation reference and
// shares it with every progress callback.
func wireApplyProgressCallbacks(applyOpts *worker.ApplyPhaseConfig, job worker.BatchJobInterface, isUpdate bool, sink progressSink) *uint64 {
	generationRef := new(uint64)
	applyOpts.ApplyGenerationRef = generationRef
	applyOpts.OnPhaseComplete = makeOrganizeCompleteBroadcaster(job, isUpdate, sink, generationRef)
	applyOpts.OnFileProgress = makeOrganizeProgressBroadcaster(job, isUpdate, sink, generationRef)
	applyOpts.OnFileOrganizeStart = makeOrganizeFileStartBroadcaster(job, isUpdate, sink, generationRef)
	applyOpts.OnFileOrganized = makeOrganizeFileOrganizedBroadcaster(job, isUpdate, sink, generationRef)
	applyOpts.OnFileRecoveryWarning = makeOrganizeFileRecoveryWarningBroadcaster(job, isUpdate, sink, generationRef)
	applyOpts.OnFileFailed = makeOrganizeFileFailedBroadcaster(job, isUpdate, sink, generationRef)
	return generationRef
}

func loadApplyGeneration(generationRef *uint64) uint64 {
	if generationRef == nil {
		return 0
	}
	return atomic.LoadUint64(generationRef)
}

func stampJobCountsForApply(msg *websocket.ProgressMessage, job worker.BatchJobInterface, generationRef ...*uint64) *websocket.ProgressMessage {
	msg = stampJobCounts(msg, job)
	if msg == nil {
		return nil
	}
	if len(generationRef) > 0 {
		msg.ApplyGeneration = loadApplyGeneration(generationRef[0])
	}
	return msg
}

// stampJobCounts copies authoritative job-level counts onto msg (nil-safe).
func stampJobCounts(msg *websocket.ProgressMessage, job worker.BatchJobInterface) *websocket.ProgressMessage {
	if msg == nil || job == nil {
		return msg
	}
	counts := job.GetProgressCounts()
	msg.TotalFiles = counts.TotalFiles
	msg.Completed = counts.Completed
	msg.Failed = counts.Failed
	msg.ApplyGeneration = counts.ApplyGeneration
	return msg
}

// makeOrganizeCompleteBroadcaster returns an OnPhaseComplete hook emitting the
// terminal organization_completed or update_completed message.
func makeOrganizeCompleteBroadcaster(job worker.BatchJobInterface, isUpdate bool, sink progressSink, generationRef ...*uint64) func(organized, failed int) {
	return func(organized, failed int) {
		status := websocket.ProgressStatusOrganizeCompleted
		action := "Organized"
		if isUpdate {
			status = websocket.ProgressStatusUpdateCompleted
			action = "Updated"
		}
		sink(stampJobCountsForApply(&websocket.ProgressMessage{
			JobID:       job.GetID(),
			Status:      status,
			Progress:    100,
			Message:     fmt.Sprintf("%s %d files, %d failed", action, organized, failed),
			MessageCode: "BATCH_COMPLETED",
			MessageArgs: map[string]any{"count": organized, "failed": failed},
		}, job, generationRef...))
	}
}

// makeOrganizeFileOrganizedBroadcaster returns an OnFileOrganized hook emitting
// per-file organized, updated, or replaced status.
func makeOrganizeFileOrganizedBroadcaster(job worker.BatchJobInterface, isUpdate bool, sink progressSink, generationRef ...*uint64) func(filePath string) {
	status := websocket.ProgressStatus("organized")
	if isUpdate {
		status = websocket.ProgressStatus("updated")
	}
	return func(filePath string) {
		fileStatus := status
		recoveryWarning := ""
		if result, err := job.GetMovieResult(filePath); err == nil && result != nil {
			recoveryWarning = result.RecoveryWarning
			if result.VideoOutcome == "replaced" {
				fileStatus = websocket.ProgressStatus("replaced")
			}
		}
		sink(stampJobCountsForApply(&websocket.ProgressMessage{
			JobID:           job.GetID(),
			FilePath:        filePath,
			Status:          fileStatus,
			RecoveryWarning: recoveryWarning,
			Progress:        100,
		}, job, generationRef...))
	}
}

// makeOrganizeFileStartBroadcaster returns an OnFileOrganizeStart hook emitting
// a non-terminal pending message (Progress must stay 0, never 100, until terminal overwrite).
func makeOrganizeFileStartBroadcaster(job worker.BatchJobInterface, isUpdate bool, sink progressSink, generationRef ...*uint64) func(filePath string) {
	action := "Organizing"
	if isUpdate {
		action = "Updating"
	}
	return func(filePath string) {
		sink(stampJobCountsForApply(&websocket.ProgressMessage{
			JobID:    job.GetID(),
			FilePath: filePath,
			Status:   websocket.ProgressStatusPending,
			Progress: 0,
			Message:  fmt.Sprintf("%s %s", action, filepath.Base(filePath)),
		}, job, generationRef...))
	}
}

// makeOrganizeFileFailedBroadcaster returns an OnFileFailed hook emitting per-file failure status.
func makeOrganizeFileFailedBroadcaster(job worker.BatchJobInterface, _ bool, sink progressSink, generationRef ...*uint64) func(filePath, errMsg string) {
	return func(filePath, errMsg string) {
		sink(stampJobCountsForApply(&websocket.ProgressMessage{
			JobID:    job.GetID(),
			FilePath: filePath,
			Status:   websocket.ProgressStatus("failed"),
			Progress: 100,
			Error:    errMsg,
		}, job, generationRef...))
	}
}

// makeScrapeFileScrapedBroadcaster returns an OnFileScraped hook emitting per-file success.
func makeScrapeFileScrapedBroadcaster(job worker.BatchJobInterface, sink progressSink) func(filePath, movieID, message string) {
	return func(filePath, movieID, message string) {
		args := map[string]any{}
		if movieID != "" {
			args[movieIDKey] = movieID
		}
		sink(stampJobCounts(&websocket.ProgressMessage{
			JobID:       job.GetID(),
			FilePath:    filePath,
			Status:      websocket.ProgressStatusSuccess,
			Progress:    100,
			Message:     message,
			MessageCode: "SCRAPE_SUCCEEDED",
			MessageArgs: args,
		}, job))
	}
}

// makeScrapeFileFailedBroadcaster returns an OnFileScrapeFailed hook emitting per-file errors.
func makeScrapeFileFailedBroadcaster(job worker.BatchJobInterface, sink progressSink) func(filePath, movieID, errMsg string) {
	return func(filePath, movieID, errMsg string) {
		args := map[string]any{errorResponseKey: errMsg}
		if movieID != "" {
			args[movieIDKey] = movieID
		}
		sink(stampJobCounts(&websocket.ProgressMessage{
			JobID:       job.GetID(),
			FilePath:    filePath,
			Status:      websocket.ProgressStatusError,
			Progress:    100,
			Error:       errMsg,
			MessageCode: "SCRAPE_FAILED",
			MessageArgs: args,
		}, job))
	}
}

// makeScrapeStepProgressBroadcaster returns an OnScrapeStepProgress hook,
// scaling the scrape reporter's 0-1 pct to the 0-100 WebSocket scale.
func makeScrapeStepProgressBroadcaster(job worker.BatchJobInterface, sink progressSink) func(filePath, step string, pct float64, msg string) {
	return func(filePath, step string, pct float64, msg string) {
		sink(stampJobCounts(&websocket.ProgressMessage{
			JobID:    job.GetID(),
			FilePath: filePath,
			Status:   websocket.ProgressStatusPending,
			Progress: pct * 100,
			Message:  msg,
		}, job))
	}
}

func newOrganizeBroadcastSink(rt *core.APIRuntime) progressSink {
	return func(m *websocket.ProgressMessage) {
		broadcastProgress(rt.GetRuntime(), m)
	}
}

// progressSink receives emitted WebSocket progress messages. It MUST be
// non-blocking because callers may hold a mutex across the send.
type progressSink func(m *websocket.ProgressMessage)

// makeOrganizeProgressBroadcaster returns an OnFileProgress hook emitting
// strictly increasing ProgressStatusPending updates under a mutex so concurrent
// workers cannot regress the progress bar.
func makeOrganizeProgressBroadcaster(job worker.BatchJobInterface, isUpdate bool, sink progressSink, generationRef ...*uint64) func(processed, total int) {
	var mu sync.Mutex
	maxSent := 0
	return func(processed, total int) {
		msg, ok := buildOrganizeProgressMessage(job.GetID(), isUpdate, processed, total)
		if !ok {
			return
		}
		// Hold mu across the check and send so emits stay strictly monotonic.
		mu.Lock()
		if processed <= maxSent {
			mu.Unlock()
			return
		}
		maxSent = processed
		sink(stampJobCountsForApply(msg, job, generationRef...))
		mu.Unlock()
	}
}

func buildOrganizeProgressMessage(jobID string, isUpdate bool, processed, total int) (*websocket.ProgressMessage, bool) {
	pct := organizeProgressPercent(processed, total)
	if pct < 0 {
		return nil, false
	}
	action := "Organized"
	if isUpdate {
		action = "Updated"
	}
	return &websocket.ProgressMessage{
		JobID:    jobID,
		Status:   websocket.ProgressStatusPending,
		Progress: pct,
		Message:  fmt.Sprintf("%s %d of %d files", action, processed, total),
	}, true
}

// organizeProgressPercent maps processed/total to [0, 100], or -1 when total <= 0.
func organizeProgressPercent(processed, total int) float64 {
	if total <= 0 {
		return -1
	}
	pct := float64(processed) / float64(total) * 100
	if pct > 100 {
		pct = 100
	}
	if pct < 0 {
		pct = 0
	}
	return pct
}
