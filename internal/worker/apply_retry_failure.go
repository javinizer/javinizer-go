package worker

import (
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func (job *BatchJob) recordApplyRetryFailure(path string, admitted *resultstore.MovieResult, message string) {
	if admitted == nil || admitted.ResultID == "" {
		return
	}
	job.mu.Lock()
	defer job.mu.Unlock()
	if job.applyRetryFailures == nil {
		job.applyRetryFailures = make(map[string]jobpersist.ApplyRetryFailure)
	}
	job.applyRetryFailures[path] = jobpersist.ApplyRetryFailure{ResultID: admitted.ResultID, Revision: admitted.Revision, Error: message}
}

func projectApplyRetryFailures(snapshot *batchJobSnapshot) {
	delta := jobpersist.ProjectApplyRetryFailures(snapshot.results, snapshot.Excluded, snapshot.applyRetryFailures)
	snapshot.Completed -= delta
	snapshot.Failed += delta
}

func (job *BatchJob) applyRetryFailurePending(path string, current *resultstore.MovieResult) bool {
	job.mu.RLock()
	defer job.mu.RUnlock()
	failure, ok := job.applyRetryFailures[path]
	return ok && failure.Matches(current)
}
