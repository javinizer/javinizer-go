package batch

import (
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/websocket"
	"github.com/javinizer/javinizer-go/internal/worker"
)

func makeOrganizeFileRecoveryWarningBroadcaster(job worker.BatchJobInterface, isUpdate bool, sink progressSink, generationRef *uint64) func(string, string) {
	return func(filePath, warning string) {
		status := websocket.ProgressStatus("organized")
		if isUpdate {
			status = websocket.ProgressStatus("updated")
		}
		sink(stampJobCountsForApply(&websocket.ProgressMessage{
			JobID: job.GetID(), FilePath: filePath, Status: status, Progress: 100,
			RecoveryWarning: warning,
		}, job, generationRef))
	}
}

type progressSink func(m *websocket.ProgressMessage)

func broadcastProgress(runtime *core.RuntimeState, msg *websocket.ProgressMessage) {
	if runtime == nil || runtime.WebSocketHub() == nil {
		return
	}
	if err := runtime.WebSocketHub().BroadcastProgress(msg); err != nil {
		logging.Warnf("Failed to broadcast progress update for job %s: %v", msg.JobID, err)
	}
}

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
	if msg != nil && len(generationRef) > 0 {
		msg.ApplyGeneration = loadApplyGeneration(generationRef[0])
	}
	return msg
}

func stampJobCounts(msg *websocket.ProgressMessage, job worker.BatchJobInterface) *websocket.ProgressMessage {
	if msg == nil || job == nil {
		return msg
	}
	counts := job.GetProgressCounts()
	msg.TotalFiles, msg.Completed, msg.Failed, msg.ApplyGeneration =
		counts.TotalFiles, counts.Completed, counts.Failed, counts.ApplyGeneration
	return msg
}

func applyActionWord(isUpdate bool, organizeWord, updateWord string) string {
	if isUpdate {
		return updateWord
	}
	return organizeWord
}

func makeOrganizeCompleteBroadcaster(job worker.BatchJobInterface, isUpdate bool, sink progressSink, generationRef ...*uint64) func(organized, failed int) {
	status := websocket.ProgressStatusOrganizeCompleted
	if isUpdate {
		status = websocket.ProgressStatusUpdateCompleted
	}
	action := applyActionWord(isUpdate, "Organized", "Updated")
	return func(organized, failed int) {
		sink(stampJobCountsForApply(&websocket.ProgressMessage{
			JobID: job.GetID(), Status: status, Progress: 100,
			Message:     fmt.Sprintf("%s %d files, %d failed", action, organized, failed),
			MessageCode: "BATCH_COMPLETED", MessageArgs: map[string]any{"count": organized, "failed": failed},
		}, job, generationRef...))
	}
}

func makeOrganizeFileOrganizedBroadcaster(job worker.BatchJobInterface, isUpdate bool, sink progressSink, generationRef ...*uint64) func(filePath string) {
	status := websocket.ProgressStatus(applyActionWord(isUpdate, "organized", "updated"))
	return func(filePath string) {
		fileStatus, recoveryWarning := status, ""
		if result, err := job.GetMovieResult(filePath); err == nil && result != nil {
			recoveryWarning = result.RecoveryWarning
			if result.VideoOutcome == "replaced" {
				fileStatus = websocket.ProgressStatus("replaced")
			}
		}
		sink(stampJobCountsForApply(&websocket.ProgressMessage{
			JobID: job.GetID(), FilePath: filePath, Status: fileStatus, RecoveryWarning: recoveryWarning, Progress: 100,
		}, job, generationRef...))
	}
}

func makeOrganizeFileStartBroadcaster(job worker.BatchJobInterface, isUpdate bool, sink progressSink, generationRef ...*uint64) func(filePath string) {
	action := applyActionWord(isUpdate, "Organizing", "Updating")
	return func(filePath string) {
		sink(stampJobCountsForApply(&websocket.ProgressMessage{
			JobID: job.GetID(), FilePath: filePath, Status: websocket.ProgressStatusPending, Progress: 0,
			Message: fmt.Sprintf("%s %s", action, filepath.Base(filePath)),
		}, job, generationRef...))
	}
}

func makeOrganizeFileFailedBroadcaster(job worker.BatchJobInterface, _ bool, sink progressSink, generationRef ...*uint64) func(filePath, errMsg string) {
	return func(filePath, errMsg string) {
		sink(stampJobCountsForApply(&websocket.ProgressMessage{
			JobID: job.GetID(), FilePath: filePath, Status: websocket.ProgressStatus("failed"), Progress: 100, Error: errMsg,
		}, job, generationRef...))
	}
}

func makeScrapeFileScrapedBroadcaster(job worker.BatchJobInterface, sink progressSink) func(filePath, movieID, message string) {
	return func(filePath, movieID, message string) {
		code, args := rescrapeProgressCode(&contracts.BulkRescrapeMovieResult{Status: models.RescrapeStatusSuccess}, movieID)
		sink(stampJobCounts(&websocket.ProgressMessage{
			JobID: job.GetID(), FilePath: filePath, Status: websocket.ProgressStatusSuccess, Progress: 100,
			Message: message, MessageCode: code, MessageArgs: args,
		}, job))
	}
}

func makeScrapeFileFailedBroadcaster(job worker.BatchJobInterface, sink progressSink) func(filePath, movieID, errMsg string) {
	return func(filePath, movieID, errMsg string) {
		code, args := rescrapeProgressCode(&contracts.BulkRescrapeMovieResult{Status: models.RescrapeStatusFailed, Error: errMsg}, movieID)
		args[errorResponseKey] = errMsg
		sink(stampJobCounts(&websocket.ProgressMessage{
			JobID: job.GetID(), FilePath: filePath, Status: websocket.ProgressStatusError, Progress: 100,
			Error: errMsg, MessageCode: code, MessageArgs: args,
		}, job))
	}
}

func makeScrapeStepProgressBroadcaster(job worker.BatchJobInterface, sink progressSink) func(filePath, step string, pct float64, msg string) {
	return func(filePath, step string, pct float64, msg string) {
		sink(stampJobCounts(&websocket.ProgressMessage{
			JobID: job.GetID(), FilePath: filePath, Status: websocket.ProgressStatusPending, Progress: pct * 100, Message: msg,
		}, job))
	}
}

func newOrganizeBroadcastSink(rt *core.APIRuntime) progressSink {
	return func(m *websocket.ProgressMessage) { broadcastProgress(rt.GetRuntime(), m) }
}

func makeOrganizeProgressBroadcaster(job worker.BatchJobInterface, isUpdate bool, sink progressSink, generationRef ...*uint64) func(processed, total int) {
	var mu sync.Mutex
	maxSent := 0
	return func(processed, total int) {
		msg, ok := buildOrganizeProgressMessage(job.GetID(), isUpdate, processed, total)
		if !ok {
			return
		}
		mu.Lock()
		if processed > maxSent {
			maxSent = processed
			sink(stampJobCountsForApply(msg, job, generationRef...))
		}
		mu.Unlock()
	}
}

func buildOrganizeProgressMessage(jobID string, isUpdate bool, processed, total int) (*websocket.ProgressMessage, bool) {
	pct := organizeProgressPercent(processed, total)
	if pct < 0 {
		return nil, false
	}
	return &websocket.ProgressMessage{
		JobID: jobID, Status: websocket.ProgressStatusPending, Progress: pct,
		Message: fmt.Sprintf("%s %d of %d files", applyActionWord(isUpdate, "Organized", "Updated"), processed, total),
	}, true
}

func organizeProgressPercent(processed, total int) float64 {
	if total <= 0 {
		return -1
	}
	return max(min(float64(processed)/float64(total)*100, 100), 0)
}
