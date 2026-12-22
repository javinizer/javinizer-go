package worker

import (
	"fmt"

	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/worker/fscase"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func wireJobDeps(job *BatchJob, movieRepo database.MovieRepositoryInterface, actressRepo database.ActressRepositoryInterface, historyRepo database.HistoryRepositoryInterface, persistFn func() error) {
	job.attachLifecycleCallback()
	if job.editLocks == nil {
		job.editLocks = newKeyedMutexRegistry()
	}
	if job.admission == nil {
		job.admission = newAdmissionBarrier()
	}
	if movieRepo != nil {
		job.deps.MovieRepo = movieRepo
	}
	if actressRepo != nil {
		job.deps.ActressRepo = actressRepo
	}
	if historyRepo != nil {
		job.deps.HistoryRepo = historyRepo
	}
	if persistFn != nil {
		job.deps.PersistFn = persistFn
	}
	job.posterEditor = NewPosterEditor(job.results, movieRepo)
	job.posterEditor.attachEnv(&posterEditEnv{
		lifecycle:   job.lifecycle,
		actressRepo: job.deps.ActressRepo,
	})
	job.controller = newJobController(job)
}

func (s *JobStore) reconstructBatchJob(dbJob *models.Job) *BatchJob {
	snapshot, errs := jobpersist.Decode(dbJob)
	for _, err := range errs {
		logging.Warnf("reconstructBatchJob: %v", err)
		s.deserializeErrors.Add(1)
	}

	jobID, err := models.ParseJobID(snapshot.ID)
	if err != nil {
		logging.Errorf("reconstructBatchJob: invalid job ID %q from DB: %v", snapshot.ID, err)
		jobID = models.MustJobID(fmt.Sprintf("recovered-%s", snapshot.ID))
	}

	tracker := resultstore.NewFromSnapshot(
		snapshot.TotalFiles,
		snapshot.Files,
		snapshot.Results,
		snapshot.Provenance,
		snapshot.FileMatchInfo,
		snapshot.Excluded,
		snapshot.Completed,
		snapshot.Failed,
		snapshot.Progress,
	)

	batchJob := &BatchJob{
		applyRetryFailures: snapshot.ApplyRetryFailures,
		ID:                 jobID,
		pruneVersion:       snapshot.PruneVersion,
		envelopeGeneration: snapshot.EnvelopeGeneration,
		StartedAt:          snapshot.StartedAt,
		persistFlight:      newJobPersistFlight(),
		lifecycle: &JobLifecycle{
			Status:          snapshot.Status,
			applyGeneration: snapshot.ApplyGeneration,
			CompletedAt:     snapshot.CompletedAt,
			OrganizedAt:     snapshot.OrganizedAt,
			RevertedAt:      snapshot.RevertedAt,
			done:            make(chan struct{}),
		},
		results: tracker,
		cfg: jobConfig{
			destination: snapshot.Destination,
			tempDir:     snapshot.TempDir,
			profileID:   snapshot.ProfileID,
			update:      snapshot.Update,
			applyPlan:   applyplan.Clone(snapshot.ApplyPlan),
		},
		fs:                  s.fs,
		batchJobEventSource: newBatchJobEventSource(),
		rescrapePhase:       NewRescrapePhase(),
		scrapePhase:         NewScrapePhase(),
		applyPhase:          NewApplyPhase(),
		fsCaseCache:         fscase.NewFSCaseCache(s.fs),
	}

	wireJobDeps(batchJob, s.movieRepo, s.actressRepo, s.historyRepo, func() error { return s.PersistJob(batchJob) })
	batchJob.lifecycle.currentPhase = snapshot.CurrentPhase
	if snapshot.CurrentPhase != "" {
		switch snapshot.Status {
		case models.JobStatusCompleted, models.JobStatusOrganized, models.JobStatusFailed, models.JobStatusCancelled, models.JobStatusReverted:
			batchJob.lifecycle.currentPhase = ""
			if s.persistence != nil {
				if perr := s.persistence.PersistJob(batchJob); perr != nil {
					logging.Warnf("reconstructBatchJob: clearing stale phase marker for %s failed: %v", jobID, perr)
				}
			}
		}
	}

	batchJob.mu.Lock()
	if s.reconMatcher != nil {
		batchJob.deps.Matcher = s.reconMatcher
	}
	if s.reconPosterGen != nil {
		batchJob.deps.PosterGen = s.reconPosterGen
	}
	if s.reconBatchCfg.MaxWorkers > 0 || s.reconBatchCfg.WorkerTimeout > 0 || len(s.reconBatchCfg.ScraperPriority) > 0 || s.reconBatchCfg.NFOEnabled {
		batchJob.deps.BatchCfg = s.reconBatchCfg
	}
	if s.emitter != nil {
		batchJob.deps.Emitter = s.emitter
	}
	batchJob.mu.Unlock()

	if snapshot.OperationModeOverride != "" && !snapshot.OperationModeOverride.IsValid() {
		logging.Warnf("setOperationModeFromDB: invalid DB mode %q, leaving operationMode empty", snapshot.OperationModeOverride)
	} else {
		mode := snapshot.OperationModeOverride
		if mode == "" {
			mode = operationmode.OperationModeOrganize
		}
		batchJob.mu.Lock()
		batchJob.cfg.operationMode = mode
		batchJob.mu.Unlock()
	}

	ClearMissingTempPosters(s.fs, batchJob.cfg.tempDir, dbJob.ID, batchJob.results.RawResults())

	s.attachEditDeps(batchJob)

	batchJob.lifecycle.closeDoneIfOpen()

	return batchJob
}

func snapshotForPersist(job *BatchJob) (*models.Job, error) {
	return s_candidateEnvelope(job, nil, nil, nil)
}

func (s *JobStore) candidateEnvelope(job *BatchJob, overrides map[string]*resultstore.MovieResult, provOverrides map[string]*resultstore.ProvenanceData, excluded map[string]bool) (*models.Job, error) {
	return s_candidateEnvelope(job, overrides, provOverrides, excluded)
}

func s_candidateEnvelope(job *BatchJob, overrides map[string]*resultstore.MovieResult, provOverrides map[string]*resultstore.ProvenanceData, excluded map[string]bool) (*models.Job, error) {
	snapshot := job.snapshotFull()
	if snapshot.IsDeleted {
		logging.Debugf("[Job %s] Skipping persist - job marked as deleted", snapshot.ID)
		return nil, nil
	}

	if len(overrides) > 0 {
		merged := make(map[string]*resultstore.MovieResult, len(snapshot.results))
		for k, v := range snapshot.results {
			if cand, ok := overrides[k]; ok && cand != nil {
				merged[k] = cand
			} else {
				merged[k] = v
			}
		}
		snapshot.results = merged
		for k, cand := range merged {
			if _, was := overrides[k]; !was || cand == nil {
				continue
			}
			if fm, ok := snapshot.FileMatchInfo[k]; ok && fm.MovieID != cand.FileMatchInfo.MovieID {
				fm.MovieID = cand.FileMatchInfo.MovieID
				snapshot.FileMatchInfo[k] = fm
			}
		}
	}
	if len(provOverrides) > 0 {
		mergedProv := make(map[string]*resultstore.ProvenanceData, len(snapshot.provenance))
		for k, v := range snapshot.provenance {
			mergedProv[k] = v
		}
		for k, v := range provOverrides {
			mergedProv[k] = v
		}
		snapshot.provenance = mergedProv
	}
	if excluded != nil {
		snapshot.Excluded = excluded
		completed, failed, excludedCount := 0, 0, 0
		for _, v := range excluded {
			if v {
				excludedCount++
			}
		}
		for k, r := range snapshot.results {
			if excluded[k] && r.Status == models.JobStatusRunning {
				r.Status = models.JobStatusCancelled
			}
			if excluded[k] {
				continue
			}
			switch r.Status {
			case models.JobStatusCompleted:
				completed++
			case models.JobStatusFailed:
				failed++
			}
		}
		snapshot.Completed = completed
		snapshot.Failed = failed
		activeTotal := snapshot.TotalFiles - excludedCount
		if activeTotal <= 0 {
			snapshot.Progress = 100
		} else {
			snapshot.Progress = float64(completed+failed) / float64(activeTotal) * 100
		}
	}

	persistSnapshot := jobpersist.Snapshot{
		ApplyRetryFailures:    snapshot.applyRetryFailures,
		ID:                    snapshot.ID.String(),
		PruneVersion:          snapshot.pruneVersion,
		EnvelopeGeneration:    snapshot.envelopeGeneration,
		Status:                snapshot.Status,
		TotalFiles:            snapshot.TotalFiles,
		Completed:             snapshot.Completed,
		Failed:                snapshot.Failed,
		Progress:              snapshot.Progress,
		Files:                 snapshot.Files,
		Results:               snapshot.results,
		Provenance:            snapshot.provenance,
		Excluded:              snapshot.Excluded,
		FileMatchInfo:         snapshot.FileMatchInfo,
		Destination:           snapshot.Destination,
		TempDir:               snapshot.TempDir,
		ProfileID:             snapshot.ProfileID,
		OperationModeOverride: snapshot.OperationModeOverride,
		ApplyPlan:             applyplan.Clone(snapshot.ApplyPlan),
		StartedAt:             snapshot.StartedAt,
		CompletedAt:           snapshot.CompletedAt,
		OrganizedAt:           snapshot.OrganizedAt,
		RevertedAt:            snapshot.RevertedAt,
		Update:                snapshot.Update,
		ApplyGeneration:       snapshot.ApplyGeneration,
		CurrentPhase:          snapshot.CurrentPhase,
	}

	dbJob, err := jobpersist.Encode(persistSnapshot)
	if err != nil {
		return nil, fmt.Errorf("encode job %s envelope: %w", snapshot.ID.String(), err)
	}
	return dbJob, nil
}
