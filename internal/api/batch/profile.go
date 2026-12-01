package batch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker"
)

type jobProfileReader interface {
	GetID() string
	GetProfileID() string
}

func snapshotForJobWithProfileID(ctx context.Context, rt *core.APIRuntime, job jobProfileReader) (*core.RuntimeSnapshot, string, error) {
	if job == nil {
		return rt.Snapshot(), "", nil
	}
	profileID := job.GetProfileID()
	if strings.TrimSpace(profileID) == "" {
		return rt.Snapshot(), profileID, nil
	}
	snap, err := rt.SnapshotForProfile(ctx, profileID)
	if err != nil {
		if errors.Is(err, core.ErrProfileNotFound) {
			logging.Warnf("Profile %q for job %s not found; falling back to default config", profileID, job.GetID())
			return rt.Snapshot(), profileID, nil
		}
		return nil, "", err
	}
	return snap, profileID, nil
}

func snapshotForJob(ctx context.Context, rt *core.APIRuntime, job jobProfileReader) (*core.RuntimeSnapshot, error) {
	snap, _, err := snapshotForJobWithProfileID(ctx, rt, job)
	return snap, err
}

func snapshotForJobID(ctx context.Context, rt *core.APIRuntime, jobID string) (*core.RuntimeSnapshot, error) {
	deps := rt.Deps()
	if deps == nil || deps.GetJobStore() == nil {
		return rt.Snapshot(), nil
	}
	job, ok := deps.GetJobStore().GetBatchJob(jobID)
	if !ok {
		return rt.Snapshot(), nil
	}
	return snapshotForJob(ctx, rt, job)
}

func resolveJobProfileMeta(ctx context.Context, deps *core.APIDeps, jobID, profileID string) (string, bool) {
	if strings.TrimSpace(profileID) == "" {
		return "", false
	}
	if deps == nil || deps.Repos.ProfileRepo == nil {
		return "", true
	}
	p, err := deps.Repos.ProfileRepo.FindByID(ctx, profileID)
	if err != nil {
		if database.IsNotFound(err) {
			return "", true
		}
		logging.Warnf("Failed to resolve profile %q for job %s: %v", profileID, jobID, err)
		return "", false
	}
	if p == nil {
		return "", true
	}
	return p.Name, false
}

func enrichBatchJobResponse(ctx context.Context, deps *core.APIDeps, resp *contracts.BatchJobResponse) {
	if resp == nil {
		return
	}
	resp.ProfileName, resp.ProfileMissing = resolveJobProfileMeta(ctx, deps, resp.ID, resp.ProfileID)
}

func enrichBatchJobSlimResponse(ctx context.Context, deps *core.APIDeps, resp *contracts.BatchJobResponseSlim) {
	if resp == nil {
		return
	}
	resp.ProfileName, resp.ProfileMissing = resolveJobProfileMeta(ctx, deps, resp.ID, resp.ProfileID)
}

func updateBatchJobProfile(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		deps := rt.Deps()
		jobID := c.Param("id")

		job, ok := deps.GetJobStore().GetBatchJob(jobID)
		if !ok {
			c.JSON(http.StatusNotFound, contracts.ErrorResponse{
				Error:  jobNotFoundMessage,
				Code:   jobNotFoundCode,
				Params: map[string]any{jobIDKey: jobID},
			})
			return
		}

		status := job.GetJobStatus()
		if status == models.JobStatusRunning || status == models.JobStatusOrganized || status == models.JobStatusReverted {
			c.JSON(http.StatusConflict, contracts.ErrorResponse{
				Error: fmt.Sprintf("cannot update profile while job is %s", status),
			})
			return
		}

		var req contracts.UpdateJobProfileRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		target := strings.TrimSpace(req.ProfileID)
		var canonicalProfileID, profileName, destinationDir string
		if target != "" {
			ctx := c.Request.Context()
			snap, err := rt.SnapshotForProfile(ctx, target)
			if err != nil {
				if errors.Is(err, core.ErrProfileNotFound) {
					c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: "profile not found"})
					return
				}
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
				return
			}
			canonicalProfileID = snap.ProfileID()
			profileName = snap.ProfileName()
			destinationDir = snap.ProfileDestinationDir()
		}

		if err := job.SetProfileID(canonicalProfileID); err != nil {
			if errors.Is(err, worker.ErrJobGone) || errors.Is(err, worker.ErrProfileUpdateNotAllowed) {
				c.JSON(http.StatusConflict, contracts.ErrorResponse{Error: err.Error()})
				return
			}
			core.RespondInternalError(c, err)
			return
		}

		c.JSON(http.StatusOK, contracts.UpdateJobProfileResponse{
			JobID:          job.GetID(),
			ProfileID:      canonicalProfileID,
			ProfileName:    profileName,
			DestinationDir: destinationDir,
		})
	}
}
