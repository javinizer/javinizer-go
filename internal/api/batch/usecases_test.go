package batch

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
)

// newTestAPIDeps builds an *core.APIDeps whose GetJobRepo() / GetBatchFileOpRepo()
// return the supplied mocks. Used to test use cases (e.g. ListJobsUseCase) that
// depend on the persisted-job query ports rather than the in-memory JobStore.
func newTestAPIDeps(t *testing.T, jobRepo *mocks.MockJobRepositoryInterface, opRepo *mocks.MockBatchFileOperationRepositoryInterface) *core.APIDeps {
	t.Helper()
	return &core.APIDeps{
		Repos: database.Repositories{
			JobRepo:         jobRepo,
			BatchFileOpRepo: opRepo,
		},
	}
}

func sampleJob(id string, started time.Time) models.Job {
	return models.Job{
		ID:          id,
		Status:      models.JobStatusCompleted,
		TotalFiles:  3,
		Completed:   3,
		Failed:      0,
		Progress:    1.0,
		Destination: "/dest/" + id,
		StartedAt:   started,
	}
}

func TestListJobsUseCase_MalformedPersistedApplyPlanWarnsAndContinues(t *testing.T) {
	jobRepo := mocks.NewMockJobRepositoryInterface(t)
	opRepo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	deps := newTestAPIDeps(t, jobRepo, opRepo)
	rawPlan := "{"
	jobRepo.On("List", mock.Anything).Return([]models.Job{{ID: "bad-plan", ApplyPlan: &rawPlan}}, nil)
	opRepo.On("CountByBatchJobIDs", mock.Anything, []string{"bad-plan"}).Return(map[string]int64{}, nil)
	opRepo.On("CountRevertedByBatchJobIDs", mock.Anything, []string{"bad-plan"}).Return(map[string]int64{}, nil)
	opRepo.On("CountNoOpByBatchJobIDs", mock.Anything, []string{"bad-plan"}).Return(map[string]int64{}, nil)

	out, err := ListJobsUseCase(context.Background(), deps, ListJobsInput{Limit: 10})
	require.NoError(t, err)
	require.Len(t, out.Jobs, 1)
	assert.Equal(t, "bad-plan", out.Jobs[0].ID)
	assert.Nil(t, out.Jobs[0].ApplyPlan)
}

func TestListJobsUseCase_OperationCountError_Propagates(t *testing.T) {
	jobRepo := mocks.NewMockJobRepositoryInterface(t)
	opRepo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	deps := newTestAPIDeps(t, jobRepo, opRepo)

	jobs := []models.Job{sampleJob("job-1", time.Now())}
	jobRepo.On("List", mock.Anything).Return(jobs, nil)
	opRepo.On("CountByBatchJobIDs", mock.Anything, []string{"job-1"}).
		Return(nil, assert.AnError)

	out, err := ListJobsUseCase(context.Background(), deps, ListJobsInput{Limit: 10})
	require.Error(t, err)
	assert.Nil(t, out)
	assert.Contains(t, err.Error(), "failed to retrieve operation counts")
}

func TestListJobsUseCase_RevertedCountError_Propagates(t *testing.T) {
	jobRepo := mocks.NewMockJobRepositoryInterface(t)
	opRepo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	deps := newTestAPIDeps(t, jobRepo, opRepo)

	jobs := []models.Job{sampleJob("job-1", time.Now())}
	jobRepo.On("List", mock.Anything).Return(jobs, nil)
	opRepo.On("CountByBatchJobIDs", mock.Anything, []string{"job-1"}).
		Return(map[string]int64{"job-1": 2}, nil)
	opRepo.On("CountRevertedByBatchJobIDs", mock.Anything, []string{"job-1"}).
		Return(nil, assert.AnError)

	out, err := ListJobsUseCase(context.Background(), deps, ListJobsInput{Limit: 10})
	require.Error(t, err)
	assert.Nil(t, out)
	assert.Contains(t, err.Error(), "failed to retrieve revert counts")
}

func TestListJobsUseCase_NoopCountError_Propagates(t *testing.T) {
	jobRepo := mocks.NewMockJobRepositoryInterface(t)
	opRepo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	deps := newTestAPIDeps(t, jobRepo, opRepo)

	jobs := []models.Job{sampleJob("job-1", time.Now())}
	jobRepo.On("List", mock.Anything).Return(jobs, nil)
	opRepo.On("CountByBatchJobIDs", mock.Anything, []string{"job-1"}).
		Return(map[string]int64{"job-1": 2}, nil)
	opRepo.On("CountRevertedByBatchJobIDs", mock.Anything, []string{"job-1"}).
		Return(map[string]int64{}, nil)
	opRepo.On("CountNoOpByBatchJobIDs", mock.Anything, []string{"job-1"}).
		Return(nil, assert.AnError)

	out, err := ListJobsUseCase(context.Background(), deps, ListJobsInput{Limit: 10})
	require.Error(t, err)
	assert.Nil(t, out)
	assert.Contains(t, err.Error(), "failed to retrieve noop counts")
}
