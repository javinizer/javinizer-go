package core

import (
	"context"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type organizingWorkflow struct {
	workflow.WorkflowInterface
	result *workflow.ApplyResult
}

func (w organizingWorkflow) Apply(context.Context, workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	return w.result, nil
}

// A job the bootstrap JobStore loads from the database after a restart carries
// no JobConfig, so the store's own emitter is the only thing that lets its
// apply write eventlog rows.
func TestBootstrapAPIDeps_ReloadedJobEmitsEventlogRowsOnApply(t *testing.T) {
	const (
		jobID = "reloaded-job"
		file  = "/source/IPX-777.mp4"
		movie = "IPX-777"
	)
	cfg, coreDeps := newCandidateGCCoreDepsPR260(t)
	repos := coreDeps.DB.Repositories()

	row, err := jobpersist.Encode(jobpersist.Snapshot{
		ID:          jobID,
		Status:      models.JobStatusCompleted,
		TotalFiles:  1,
		Completed:   1,
		Progress:    100,
		Files:       []string{file},
		Destination: "/output",
		StartedAt:   time.Now(),
		Results: map[string]*resultstore.MovieResult{file: {
			FileMatchInfo: models.FileMatchInfo{Path: file, MovieID: movie},
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: movie},
		}},
		FileMatchInfo: map[string]models.FileMatchInfo{file: {Path: file, MovieID: movie}},
	})
	require.NoError(t, err)
	require.NoError(t, repos.JobRepo.Create(context.Background(), row))

	deps, rt, err := bootstrapAPIDeps(cfg, "", nil, coreDeps)
	require.NoError(t, err)
	t.Cleanup(rt.Shutdown)

	job, ok := deps.JobStore.GetBatchJob(jobID)
	require.True(t, ok, "bootstrap must load the persisted job")
	job.SetWorkflow(organizingWorkflow{result: &workflow.ApplyResult{
		Movie:          &models.Movie{ID: movie},
		OrganizeResult: &organizer.OrganizeResult{NewPath: "/output/IPX-777/IPX-777.mp4"},
	}})
	require.NoError(t, job.StartApply(context.Background(), worker.ApplyPhaseConfig{
		Destination:     "/output",
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
	}))
	require.NoError(t, job.Wait())

	events, err := repos.EventRepo.FindFiltered(context.Background(), database.EventFilter{EventType: models.EventCategoryOrganize}, 50, 0)
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, "Organized IPX-777", events[0].Message)
	assert.Contains(t, events[0].Context, `"job_id":"`+jobID+`"`)
}
