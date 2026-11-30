package batch

import (
	"context"
	"errors"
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

func snapshotForJob(ctx context.Context, rt *core.APIRuntime, job jobProfileReader) (*core.RuntimeSnapshot, error) {
	if job == nil || strings.TrimSpace(job.GetProfileID()) == "" {
		return rt.Snapshot(), nil
	}
	snap, err := rt.SnapshotForProfile(ctx, job.GetProfileID())
	if err != nil {
		if errors.Is(err, core.ErrProfileNotFound) {
			logging.Warnf("Profile %q for job %s not found; falling back to default config", job.GetProfileID(), job.GetID())
			return rt.Snapshot(), nil
		}
		return nil, err
	}
	return snap, nil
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

		if job.GetJobStatus() == models.JobStatusRunning {
			c.JSON(http.StatusConflict, contracts.ErrorResponse{Error: "cannot update profile while job is running"})
			return
		}

		var req contracts.UpdateJobProfileRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		target := strings.TrimSpace(req.ProfileID)
		var canonicalProfileID, profileName, destinationDir string
		var targetSnap *core.RuntimeSnapshot
		if target == "" {
			targetSnap = rt.Snapshot()
		} else {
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
			targetSnap = snap
			canonicalProfileID = snap.ProfileID()
			if deps.Repos.ProfileRepo != nil {
				m, findErr := deps.Repos.ProfileRepo.FindByID(ctx, canonicalProfileID)
				if findErr != nil {
					if database.IsNotFound(findErr) {
						c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: "profile not found"})
						return
					}
					core.RespondInternalError(c, findErr)
					return
				}
				profileName = m.Name
				destinationDir = m.DestinationDir
			}
		}

		if err := job.SetProfileID(canonicalProfileID); err != nil {
			if errors.Is(err, worker.ErrJobGone) || strings.Contains(err.Error(), "is running") {
				c.JSON(http.StatusConflict, contracts.ErrorResponse{Error: err.Error()})
				return
			}
			core.RespondInternalError(c, err)
			return
		}
		job.SetBatchCfg(targetSnap.WorkerBatchConfig())

		c.JSON(http.StatusOK, contracts.UpdateJobProfileResponse{
			JobID:          job.GetID(),
			ProfileID:      canonicalProfileID,
			ProfileName:    profileName,
			DestinationDir: destinationDir,
		})
	}
}
