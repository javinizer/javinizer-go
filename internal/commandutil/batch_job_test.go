package commandutil

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewPersistentBatchJob_TUIStyleRun_BindsJobIdentity(t *testing.T) {
	configPath, src, dest, dbPath := setupDuplicateBatch(t)

	cfg, err := config.LoadOrCreate(configPath)
	require.NoError(t, err)
	config.ApplyEnvironmentOverrides(cfg)
	_, err = config.Prepare(cfg)
	require.NoError(t, err)

	bs, err := Bootstrap(cfg)
	require.NoError(t, err)
	defer func() { _ = bs.Close() }()

	ctx := context.Background()
	scan, err := bs.Workflow.ScanAndMatch(ctx, workflow.ScanAndMatchCmd{Directory: src, Recursive: true})
	require.NoError(t, err)
	var files []string
	matches := map[string]models.FileMatchInfo{}
	for _, f := range scan.Files {
		if f.MovieID != "" {
			files = append(files, f.Path)
			matches[f.Path] = f
		}
	}
	require.Len(t, files, 2)

	job, err := bs.NewPersistentBatchJob(cfg, BatchJobConfigFromAppConfig(cfg), files, BatchJobSpec{Destination: dest})
	require.NoError(t, err)
	jobID := job.GetID()
	require.NotEmpty(t, jobID, "a TUI run binds a real job ID, never the bootstrap workflow's empty one")

	job.SetRunOptions(
		worker.ScrapePhaseConfig{FileMatchInfo: matches},
		worker.ApplyPhaseConfig{
			OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true, ForceUpdate: true},
			MergeOptions:    workflow.MergeOptions{ForceOverwrite: true},
			Destination:     dest,
			GenerateNFO:     true,
		},
	)
	require.NoError(t, job.Run(ctx))

	db := openAssertionDB(t, dbPath)
	repos := db.Repositories()

	row, err := repos.JobRepo.FindByID(ctx, jobID)
	require.NoError(t, err, "undo from history needs the persisted jobs row")
	assert.Equal(t, models.JobStatusOrganized, row.Status)

	ops, err := repos.BatchFileOpRepo.FindByBatchJobID(ctx, jobID)
	require.NoError(t, err)
	assert.Len(t, ops, 2, "undo entries are recorded under the real job ID, not an empty one")
	orphaned, err := repos.BatchFileOpRepo.FindByBatchJobID(ctx, "")
	require.NoError(t, err)
	assert.Empty(t, orphaned)

	history, err := repos.HistoryRepo.FindByBatchJobID(ctx, jobID)
	require.NoError(t, err)
	assert.NotEmpty(t, history)

	events, err := repos.EventRepo.FindFiltered(ctx, database.EventFilter{EventType: models.EventCategoryOrganize}, 50, 0)
	require.NoError(t, err)
	messages := make([]string, 0, len(events))
	for _, ev := range events {
		messages = append(messages, ev.Message)
		assert.Contains(t, ev.Context, jobID, "every audit row names the run's job ID")
	}
	assert.Contains(t, messages, "Organized GOOD-700", "the worker's Apply Audit writes the TUI's organize rows")
}

func TestNewPersistentBatchJob_DryRunPersistsNoJobsRow(t *testing.T) {
	configPath, _, _, dbPath := setupDuplicateBatch(t)

	cfg, err := config.LoadOrCreate(configPath)
	require.NoError(t, err)
	config.ApplyEnvironmentOverrides(cfg)
	_, err = config.Prepare(cfg)
	require.NoError(t, err)

	bs, err := Bootstrap(cfg)
	require.NoError(t, err)
	defer func() { _ = bs.Close() }()

	job, err := bs.NewPersistentBatchJob(cfg, BatchJobConfigFromAppConfig(cfg), nil, BatchJobSpec{DryRun: true, SkipOrganize: true})
	require.NoError(t, err)
	require.NotEmpty(t, job.GetID())

	jobs, err := openAssertionDB(t, dbPath).Repositories().JobRepo.List(context.Background())
	require.NoError(t, err)
	assert.Empty(t, jobs, "a preview persists no jobs row")
}
