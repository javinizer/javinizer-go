package tui

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type captureOptionsJob struct {
	worker.StandaloneJob
	scrapeCfg worker.ScrapePhaseConfig
	applyCfg  worker.ApplyPhaseConfig
}

func (j *captureOptionsJob) SetRunOptions(scrapeCfg worker.ScrapePhaseConfig, applyCfg worker.ApplyPhaseConfig) {
	j.scrapeCfg = scrapeCfg
	j.applyCfg = applyCfg
}

func (j *captureOptionsJob) Run(context.Context) error { return nil }

type captureOptionsFactory struct {
	worker.BatchJobFactoryInterface
	job *captureOptionsJob
}

func (f *captureOptionsFactory) CreateStandaloneJob([]string, worker.BatchJobOptions) worker.StandaloneJob {
	return f.job
}

func TestRunBatchJob_PropagatesDryRunAndOrganizeEnabled(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		opts        ProcessorOptions
		wantDryRun  bool
		wantSkipOrg bool
	}{
		{
			name: "dry run propagates to apply config",
			opts: ProcessorOptions{
				DestPath:        "/dest",
				DryRun:          true,
				OrganizeEnabled: true,
			},
			wantDryRun:  true,
			wantSkipOrg: false,
		},
		{
			name: "organize disabled skips organize step",
			opts: ProcessorOptions{
				DestPath:        "/dest",
				DryRun:          false,
				OrganizeEnabled: false,
				UpdateMode:      false,
			},
			wantDryRun:  false,
			wantSkipOrg: true,
		},
		{
			name: "organize enabled runs organize step",
			opts: ProcessorOptions{
				DestPath:        "/dest",
				DryRun:          false,
				OrganizeEnabled: true,
				UpdateMode:      false,
			},
			wantDryRun:  false,
			wantSkipOrg: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			job := &captureOptionsJob{}
			pc := &processingCoordinator{
				runner:   &mockRunner{},
				factory:  &captureOptionsFactory{job: job},
				registry: scraperutil.NewScraperRegistry(),
			}
			pc.opts.Store(tc.opts)

			err := pc.runBatchJob(context.Background(), []string{"/in/IPX-123.mp4"}, nil, pc.loadOptions())
			require.NoError(t, err)
			assert.Equal(t, tc.wantDryRun, job.applyCfg.DryRun)
			assert.Equal(t, tc.wantSkipOrg, job.applyCfg.OrganizeOptions.Skip)
		})
	}
}
