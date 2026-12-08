package tui

import (
	"context"
	"errors"
	"testing"

	"github.com/javinizer/javinizer-go/internal/commandutil"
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
			var gotFiles []string
			var gotSpec commandutil.BatchJobSpec
			pc := &processingCoordinator{
				runner: &mockRunner{},
				newJob: func(files []string, spec commandutil.BatchJobSpec) (worker.StandaloneJob, error) {
					gotFiles, gotSpec = files, spec
					return job, nil
				},
				registry: scraperutil.NewScraperRegistry(),
			}
			pc.opts.Store(tc.opts)

			err := pc.runBatchJob(context.Background(), []string{"/in/IPX-123.mp4"}, nil, pc.loadOptions())
			require.NoError(t, err)
			assert.Equal(t, tc.wantDryRun, job.applyCfg.DryRun)
			assert.Equal(t, tc.wantSkipOrg, job.applyCfg.OrganizeOptions.Skip)

			assert.Equal(t, []string{"/in/IPX-123.mp4"}, gotFiles)
			assert.Equal(t, commandutil.BatchJobSpec{Destination: "/dest", SkipOrganize: tc.wantSkipOrg, DryRun: tc.wantDryRun}, gotSpec)
		})
	}
}

func TestRunBatchJob_BuilderFailureAbortsRun(t *testing.T) {
	t.Parallel()

	buildErr := errors.New("persist jobs row failed")
	pc := &processingCoordinator{
		runner:   &mockRunner{},
		newJob:   func([]string, commandutil.BatchJobSpec) (worker.StandaloneJob, error) { return nil, buildErr },
		registry: scraperutil.NewScraperRegistry(),
	}
	pc.opts.Store(ProcessorOptions{DestPath: "/dest", OrganizeEnabled: true})

	err := pc.runBatchJob(context.Background(), []string{"/in/IPX-123.mp4"}, nil, pc.loadOptions())
	require.ErrorIs(t, err, buildErr)
}
