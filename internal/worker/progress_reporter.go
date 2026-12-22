package worker

import (
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/progress"
)

func makeProgressReporter(broadcaster progressBroadcaster, jobID models.JobID, movieID string, phase JobEventPhase) progress.ProgressReporter {
	return progress.ReporterFunc(func(step progress.ProgressStep, pct float64, msg string) {
		sendJobEvent(broadcaster, jobID, movieID, phase, JobEventStep(string(step)), pct, msg, time.Now())
	})
}
