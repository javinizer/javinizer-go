package worker

import (
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/progress"
)

func makeProgressReporter(broadcaster progressBroadcaster, jobID models.JobID, movieID string, phase JobEventPhase) progress.ProgressReporter {
	return progress.ReporterFunc(func(step progress.ProgressStep, pct float64, msg string) {
		broadcaster.Send(JobEvent{
			JobID:     jobID,
			MovieID:   movieID,
			Phase:     phase,
			Step:      JobEventStep(string(step)),
			Progress:  pct,
			Message:   msg,
			Timestamp: time.Now(),
		})
	})
}
