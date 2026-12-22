package batch

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/worker"
)

func mapBatchEditError(c *gin.Context, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, worker.ErrJobGone):
		c.JSON(http.StatusGone, contracts.ErrorResponse{Error: err.Error()})
	case errors.Is(err, worker.ErrJobNotFound):
		c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: jobNotFoundMessage})
	case errors.Is(err, worker.ErrMovieFamilyEmpty):
		c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: err.Error()})
	case errors.Is(err, worker.ErrEditNotAdmitted),
		errors.Is(err, worker.ErrFamilyRekeyed):
		c.JSON(http.StatusConflict, contracts.ErrorResponse{Error: err.Error()})
	default:
		var conflict *worker.EditAdmissionConflictError
		if errors.As(err, &conflict) {
			c.JSON(http.StatusConflict, contracts.ErrorResponse{Error: err.Error()})
			return true
		}
		var invalid *worker.InvalidActressRenameError
		if errors.As(err, &invalid) || errors.Is(err, database.ErrInvalidActressOrder) {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return true
		}
		return false
	}
	return true
}

func admitOrWriteError(c *gin.Context, acquire func(string) (worker.BatchJobInterface, func(), error)) (worker.BatchJobInterface, func(), bool) {
	jobID := c.Param("id")
	job, release, err := acquire(jobID)
	if err != nil {
		if !mapBatchEditError(c, err) {
			c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: err.Error()})
		}
		return nil, nil, false
	}
	return job, release, true
}

func currentResultRevision(job worker.BatchJobInterface, resultID string) *uint64 {
	res, _, ok := job.GetFileResultByResultID(resultID)
	if !ok || res == nil {
		return nil
	}
	rv := res.Revision
	return &rv
}

func familyRevisions(job worker.BatchJobInterface, resultID string) map[string]uint64 {
	_, filePaths, found := lookupResultByResultID(job, resultID)
	if !found {
		return nil
	}
	revs := make(map[string]uint64, len(filePaths))
	for _, fp := range filePaths {
		res, err := job.GetMovieResult(fp)
		if err != nil || res == nil {
			continue
		}
		if res.ResultID != "" {
			revs[res.ResultID] = res.Revision
		}
	}
	return revs
}

func writeEditOpError(c *gin.Context, err error) {
	if mapBatchEditError(c, err) {
		return
	}
	if strings.Contains(err.Error(), "SSRF") || strings.Contains(err.Error(), "invalid URL") {
		c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
		return
	}
	if strings.Contains(err.Error(), "download") || strings.Contains(err.Error(), "status") {
		c.JSON(http.StatusBadGateway, contracts.ErrorResponse{Error: err.Error()})
		return
	}
	c.JSON(http.StatusInternalServerError, contracts.ErrorResponse{Error: err.Error()})
}
