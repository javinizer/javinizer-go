package batch

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/worker"
)

func mapBatchEditError(c *gin.Context, err error) bool {
	var conflict *worker.EditAdmissionConflictError
	var invalid *worker.InvalidActressRenameError
	switch {
	case err == nil:
		return false
	case errors.Is(err, worker.ErrJobGone):
		core.WriteError(c, http.StatusGone, err.Error())
	case errors.Is(err, worker.ErrJobNotFound):
		core.WriteError(c, http.StatusNotFound, jobNotFoundMessage)
	case errors.Is(err, worker.ErrMovieFamilyEmpty):
		core.WriteError(c, http.StatusNotFound, err.Error())
	case errors.Is(err, worker.ErrEditNotAdmitted), errors.Is(err, worker.ErrFamilyRekeyed), errors.As(err, &conflict):
		core.WriteError(c, http.StatusConflict, err.Error())
	case errors.As(err, &invalid), errors.Is(err, database.ErrInvalidActressOrder):
		core.WriteError(c, http.StatusBadRequest, err.Error())
	default:
		return false
	}
	return true
}

func admitOrWriteError(c *gin.Context, acquire func(string) (worker.BatchJobInterface, func(), error)) (worker.BatchJobInterface, func(), bool) {
	job, release, err := acquire(c.Param("id"))
	if err != nil {
		if !mapBatchEditError(c, err) {
			core.WriteError(c, http.StatusInternalServerError, err.Error())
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
		if res, err := job.GetMovieResult(fp); err == nil && res != nil && res.ResultID != "" {
			revs[res.ResultID] = res.Revision
		}
	}
	return revs
}

func writeEditOpError(c *gin.Context, err error) {
	if mapBatchEditError(c, err) {
		return
	}
	status := http.StatusInternalServerError
	switch {
	case strings.Contains(err.Error(), "SSRF"), strings.Contains(err.Error(), "invalid URL"):
		status = http.StatusBadRequest
	case strings.Contains(err.Error(), "download"), strings.Contains(err.Error(), "status"):
		status = http.StatusBadGateway
	}
	core.WriteError(c, status, err.Error())
}
