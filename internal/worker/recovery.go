package worker

import (
	"fmt"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/panicutil"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

type recoverableOutcome interface {
	setPanic(msg string)
}

type recoveryContext struct {
	filePath   string
	fmi        models.FileMatchInfo
	family     *movieFamily
	movie      *models.Movie
	provenance *resultstore.ProvenanceData
	updater    resultstore.Store
	broadcast  func(panicErr string)
	startTime  time.Time
}

func withFileRecovery(rc recoveryContext, outcome recoverableOutcome) func() {
	return func() {
		if r := recover(); r != nil {
			panicErr := panicutil.FormatRecover(r)
			logging.Errorf("Worker panic %s: %v", rc.filePath, panicErr)
			publishRecoveryFailure(rc, panicErr.Error())
			outcome.setPanic(panicErr.Error())
		}
	}
}

func applyRecoveryContext(inputs applyPhaseInputs, filePath string, fileResult *resultstore.MovieResult, movieID string, start time.Time) recoveryContext {
	return recoveryContext{
		filePath: filePath, fmi: fileResult.FileMatchInfo, movie: fileResult.Movie,
		provenance: inputs.Provenance[filePath], updater: inputs.Updater,
		broadcast: broadcastFailure(inputs.Broadcaster, inputs.JobID, movieID, jobEventPhaseApply, "Apply"),
		startTime: start, family: inputs.family(),
	}
}

func publishRecoveryFailure(rc recoveryContext, msg string) {
	now := time.Now()
	fallback := &resultstore.MovieResult{FileMatchInfo: rc.fmi, Movie: rc.movie, Status: models.JobStatusFailed, Error: msg}
	if !rc.startTime.IsZero() {
		fallback.StartedAt = rc.startTime
		fallback.EndedAt = &now
	}
	wb := fileWriteback{
		path: rc.filePath, movie: rc.movie, fallback: fallback, provenance: rc.provenance,
		inputs: &applyPhaseInputs{Updater: rc.updater, Family: rc.family},
	}
	wb.includeID(rc.fmi.MovieID)
	err := wb.publish(func(current *resultstore.MovieResult, prov *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
		current.FileMatchInfo = applyMatchFollowedByLiveIdentity(rc.fmi, current)
		current.Movie = mergeLiveReviewEdits(rc.movie, rc.movie, current.Movie)
		current.RecoveryWarning = ""
		current.Status = models.JobStatusFailed
		current.Error = msg
		if !rc.startTime.IsZero() {
			current.StartedAt = rc.startTime
			current.EndedAt = &now
		}
		return current, mergeWriteBackProvenance(rc.provenance, prov), nil
	}, nil)
	if err != nil {
		logging.Warnf("[Recovery] skipping write-back for %s: %v", rc.filePath, err)
	}

	if rc.broadcast != nil {
		rc.broadcast(msg)
	}
}

func (o *applyFileOutcome) setPanic(msg string) {
	o.Panic = true
	o.PanicMsg = msg
	o.Failed = true
}

func (o *scrapeFileOutcome) setPanic(msg string) {
	o.Panic = true
	o.PanicMsg = msg
	o.Failed = true
}

func broadcastFailure(broadcaster progressBroadcaster, jobID models.JobID, movieID string, phase JobEventPhase, label string) func(panicErr string) {
	return func(panicErr string) {
		broadcaster.Send(JobEvent{
			JobID:     jobID,
			MovieID:   movieID,
			Phase:     phase,
			Step:      StepFailed,
			Message:   fmt.Sprintf("%s %s", label, panicErr),
			Timestamp: time.Now(),
		})
	}
}
