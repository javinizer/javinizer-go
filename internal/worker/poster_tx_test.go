package worker

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type stubPosterTeardownRescrapePhase struct {
	outcome  *RescrapeResult
	err      error
	teardown func()
}

func (s *stubPosterTeardownRescrapePhase) ScrapeSingle(context.Context, rescrapePhaseInputs, string, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	return nil, nil, nil
}

func (s *stubPosterTeardownRescrapePhase) CompleteRescrape(rescrapePhaseInputs, string, *resultstore.MovieResult, uint64, string, string, *resultstore.ProvenanceData) (*RescrapeResult, error) {
	return nil, nil
}

func (s *stubPosterTeardownRescrapePhase) Rescrape(_ context.Context, inputs rescrapePhaseInputs, _ RescrapeCmd) (*RescrapeResult, error) {
	if inputs.onPosterTeardown != nil {
		inputs.onPosterTeardown(s.teardown)
	}
	return s.outcome, s.err
}

func TestJobControllerRescrapePersistsBeforeTeardown(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.SetWorkflow(&stubWorkflow{})
	var events []string
	job.deps.PersistFn = func() error {
		events = append(events, "persist")
		return nil
	}
	job.rescrapePhase = &stubPosterTeardownRescrapePhase{
		outcome:  &RescrapeResult{Status: models.RescrapeStatusSuccess},
		teardown: func() { events = append(events, "teardown") },
	}
	out, err := job.Rescrape(context.Background(), RescrapeCmd{MovieID: "MV-1"})
	require.NoError(t, err)
	require.Equal(t, models.RescrapeStatusSuccess, out.Status)
	assert.Equal(t, []string{"persist", "teardown"}, events)
}

func TestJobControllerRescrapePersistFailureRetainsTeardown(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.SetWorkflow(&stubWorkflow{})
	boom := errors.New("disk full")
	finalized := false
	job.deps.PersistFn = func() error { return boom }
	job.rescrapePhase = &stubPosterTeardownRescrapePhase{
		outcome:  &RescrapeResult{Status: models.RescrapeStatusSuccess},
		teardown: func() { finalized = true },
	}
	out, err := job.Rescrape(context.Background(), RescrapeCmd{MovieID: "MV-1"})
	require.ErrorIs(t, err, boom)
	assert.ErrorContains(t, err, "rescrape envelope persist failed")
	assert.Nil(t, out)
	assert.False(t, finalized)
}

func TestJobControllerRescrapeDeferredAndFinalize(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.SetWorkflow(&stubWorkflow{})
	persists := 0
	var finalized []string
	job.deps.PersistFn = func() error { persists++; return nil }

	job.rescrapePhase = &stubPosterTeardownRescrapePhase{
		outcome:  &RescrapeResult{Status: models.RescrapeStatusSuccess},
		teardown: func() { finalized = append(finalized, "first") },
	}
	_, err := job.RescrapeDeferred(context.Background(), "batch-a", RescrapeCmd{MovieID: "MV-1"})
	require.NoError(t, err)

	job.rescrapePhase = &stubPosterTeardownRescrapePhase{
		outcome:  &RescrapeResult{Status: models.RescrapeStatusSuccess},
		teardown: func() { finalized = append(finalized, "second") },
	}
	_, err = job.RescrapeDeferred(context.Background(), "batch-a", RescrapeCmd{MovieID: "MV-2"})
	require.NoError(t, err)

	job.rescrapePhase = &stubPosterTeardownRescrapePhase{
		outcome:  &RescrapeResult{Status: models.RescrapeStatusSuccess},
		teardown: func() { finalized = append(finalized, "batch-b") },
	}
	_, err = job.RescrapeDeferred(context.Background(), "batch-b", RescrapeCmd{MovieID: "MV-3"})
	require.NoError(t, err)

	assert.Zero(t, persists)
	assert.Empty(t, finalized)

	job.FinalizeRescrapes("batch-a")
	assert.Equal(t, []string{"first", "second"}, finalized)
	job.FinalizeRescrapes("batch-a")
	assert.Equal(t, []string{"first", "second"}, finalized)
	job.FinalizeRescrapes("batch-b")
	assert.Equal(t, []string{"first", "second", "batch-b"}, finalized)
}

func TestPosterTxNilReceiverNoops(t *testing.T) {
	var tx *posterTx
	tx.Discard()
	tx.RestoreBlind()
	assert.Nil(t, tx.FinalizeSuccess(nil, nil))
}

func TestJobControllerRescrapeDeferredEdgeCases(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.SetWorkflow(nil)
	res, err := job.RescrapeDeferred(context.Background(), "batch-nil", RescrapeCmd{MovieID: "MV-NIL"})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, models.RescrapeStatusFailed, res.Status)

	job.SetWorkflow(&stubWorkflow{})
	job.rescrapePhase = &stubPosterTeardownRescrapePhase{
		outcome:  &RescrapeResult{Status: models.RescrapeStatusSuccess},
		teardown: nil,
	}
	res, err = job.RescrapeDeferred(context.Background(), "batch-notd", RescrapeCmd{MovieID: "MV-NO-TD"})
	require.NoError(t, err)
	assert.Equal(t, models.RescrapeStatusSuccess, res.Status)
	job.FinalizeRescrapes("batch-notd")
	assert.Empty(t, job.pendingPosterTeardowns)
}
