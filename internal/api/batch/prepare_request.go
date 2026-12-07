package batch

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker"
)

var errInvalidRequestBody = errors.New("invalid request body")

func bindSingleJSON(c *gin.Context, dst any) error {
	if c.Request == nil || c.Request.Body == nil {
		return io.EOF
	}
	dec := json.NewDecoder(c.Request.Body)
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errInvalidRequestBody
	}
	return nil
}

func prepareBatchRequest(snap *core.RuntimeSnapshot, c *gin.Context, opts ...prepareOption) (worker.BatchJobInterface, error) {
	cfg := defaultPrepareConfig()
	for _, o := range opts {
		o(&cfg)
	}

	jobID := c.Param("id")

	job, ok := snap.RT().Deps().GetJobStore().GetBatchJob(jobID)
	if !ok {
		c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: jobNotFoundMessage, Code: jobNotFoundCode, Params: map[string]any{jobIDKey: jobID}})
		return nil, fmt.Errorf("job not found: %s", jobID)
	}

	if !cfg.skipRunningCheck && job.GetJobStatus() == models.JobStatusRunning {
		c.JSON(http.StatusConflict, gin.H{errorResponseKey: "job is already running"})
		return nil, fmt.Errorf("job %s is already running", jobID)
	}

	if cfg.requireCompleted {
		status := job.GetStatus()
		if status.Status != models.JobStatusCompleted {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: cfg.completedErrorMessage})
			return nil, fmt.Errorf("job %s not completed", jobID)
		}
	}

	return job, nil
}

type prepareConfig struct {
	requireCompleted      bool
	completedErrorMessage string
	skipRunningCheck      bool
}

func defaultPrepareConfig() prepareConfig {
	return prepareConfig{
		completedErrorMessage: "Job must be completed before this operation",
	}
}

type prepareOption func(*prepareConfig)

func withSkipRunningCheck() prepareOption {
	return func(cfg *prepareConfig) {
		cfg.skipRunningCheck = true
	}
}

func withRequireCompleted(msg ...string) prepareOption {
	return func(cfg *prepareConfig) {
		cfg.requireCompleted = true
		if len(msg) > 0 {
			cfg.completedErrorMessage = msg[0]
		}
	}
}
