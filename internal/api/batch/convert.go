package batch

import (
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

type batchJobBaseResponse struct {
	ID                    string
	Status                models.JobStatus
	TotalFiles            int
	Completed             int
	Failed                int
	Excluded              map[string]bool
	Progress              float64
	Destination           string
	BrowseSourcePath      string
	StartedAt             string
	CompletedAt           *string
	OperationModeOverride operationmode.OperationMode
	ApplyGeneration       uint64
	Update                bool
	PersistError          string
	ApplyPlan             *applyplan.Plan
	ProfileID             string
}

func toBaseResponse(job *worker.BatchJobStatus) batchJobBaseResponse {
	return batchJobBaseResponse{
		ID:                    job.ID.String(),
		Status:                job.Status,
		TotalFiles:            job.TotalFiles,
		Completed:             job.Completed,
		Failed:                job.Failed,
		Excluded:              job.Excluded,
		Progress:              job.Progress,
		Destination:           job.Destination,
		BrowseSourcePath:      batchBrowseSourcePath(job.Files, job.TotalFiles),
		StartedAt:             contracts.FormatTime(job.StartedAt),
		CompletedAt:           contracts.FormatTimePtr(job.CompletedAt),
		OperationModeOverride: job.OperationModeOverride,
		ApplyGeneration:       job.ApplyGeneration,
		Update:                job.Update,
		PersistError:          job.PersistError,
		ApplyPlan:             applyplan.Clone(job.ApplyPlan),
		ProfileID:             job.ProfileID,
	}
}

func cloneStringSlice(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	return append([]string(nil), values...)
}

func movieResultToResponse(mr *resultstore.MovieResult, prov *resultstore.ProvenanceData) *contracts.BatchFileResult {
	if mr == nil {
		return nil
	}
	result := &contracts.BatchFileResult{
		ResultID:               mr.ResultID,
		FilePath:               mr.FileMatchInfo.Path,
		MovieID:                mr.FileMatchInfo.MovieID,
		IsMultiPart:            mr.FileMatchInfo.IsMultiPart,
		PartNumber:             mr.FileMatchInfo.PartNumber,
		PartSuffix:             mr.FileMatchInfo.PartSuffix,
		Status:                 mr.Status,
		Error:                  mr.Error,
		VideoCollision:         mr.VideoCollision,
		VideoOutcome:           mr.VideoOutcome,
		RecoveryWarning:        mr.RecoveryWarning,
		ErrorCode:              mr.ErrorCode,
		ErrorScrapers:          cloneStringSlice(mr.ErrorScrapers),
		TranslationWarningCode: mr.TranslationWarningCode,
		Movie:                  contracts.MovieViewFromModel(mr.Movie),
		StartedAt:              contracts.FormatTime(mr.StartedAt),
		EndedAt:                contracts.FormatTimePtr(mr.EndedAt),
		Revision:               mr.Revision,
	}
	if mr.TranslationWarning != nil {
		result.TranslationWarning = *mr.TranslationWarning
	}
	if prov != nil {
		result.FieldSources = prov.FieldSources
		result.ActressSources = prov.ActressSources
		result.OfflineEvidence = prov.OfflineEvidence.Clone()
	}
	return result
}

func movieResultToSlimResponse(mr *resultstore.MovieResult, prov *resultstore.ProvenanceData) *contracts.BatchFileResultSlim {
	if mr == nil {
		return nil
	}
	result := &contracts.BatchFileResultSlim{
		ResultID:               mr.ResultID,
		FilePath:               mr.FileMatchInfo.Path,
		MovieID:                mr.FileMatchInfo.MovieID,
		IsMultiPart:            mr.FileMatchInfo.IsMultiPart,
		PartNumber:             mr.FileMatchInfo.PartNumber,
		PartSuffix:             mr.FileMatchInfo.PartSuffix,
		Status:                 mr.Status,
		Error:                  mr.Error,
		VideoCollision:         mr.VideoCollision,
		VideoOutcome:           mr.VideoOutcome,
		RecoveryWarning:        mr.RecoveryWarning,
		ErrorCode:              mr.ErrorCode,
		ErrorScrapers:          cloneStringSlice(mr.ErrorScrapers),
		TranslationWarningCode: mr.TranslationWarningCode,
		StartedAt:              contracts.FormatTime(mr.StartedAt),
		EndedAt:                contracts.FormatTimePtr(mr.EndedAt),
	}
	if prov != nil {
		result.FieldSources = prov.FieldSources
		result.ActressSources = prov.ActressSources
		result.OfflineEvidence = prov.OfflineEvidence.Clone()
	}
	return result
}

func convertJobResults[T any](job *worker.BatchJobStatus, convert func(*resultstore.MovieResult, *resultstore.ProvenanceData) *T) map[string]*T {
	results := make(map[string]*T, len(job.Results))
	for filePath, fileResult := range job.Results {
		var prov *resultstore.ProvenanceData
		if job.Provenance != nil {
			prov = job.Provenance[filePath]
		}
		results[filePath] = convert(fileResult, prov)
	}
	return results
}

func buildBatchJobResponse(job *worker.BatchJobStatus) *contracts.BatchJobResponse {
	results := convertJobResults(job, movieResultToResponse)

	base := toBaseResponse(job)

	return &contracts.BatchJobResponse{
		ID:                    base.ID,
		Status:                base.Status,
		TotalFiles:            base.TotalFiles,
		Completed:             base.Completed,
		Failed:                base.Failed,
		Excluded:              base.Excluded,
		Progress:              base.Progress,
		Destination:           base.Destination,
		BrowseSourcePath:      base.BrowseSourcePath,
		Files:                 job.Files,
		Results:               results,
		StartedAt:             base.StartedAt,
		CompletedAt:           base.CompletedAt,
		ApplyGeneration:       base.ApplyGeneration,
		OperationModeOverride: base.OperationModeOverride,
		Update:                base.Update,
		PersistError:          base.PersistError,
		ApplyPlan:             applyplan.Clone(base.ApplyPlan),
		ProfileID:             base.ProfileID,
	}
}

func buildBatchJobSlimResponse(job *worker.BatchJobStatus) *contracts.BatchJobResponseSlim {
	results := convertJobResults(job, movieResultToSlimResponse)

	base := toBaseResponse(job)

	return &contracts.BatchJobResponseSlim{
		ID:                    base.ID,
		Status:                base.Status,
		TotalFiles:            base.TotalFiles,
		Completed:             base.Completed,
		Failed:                base.Failed,
		Excluded:              base.Excluded,
		Progress:              base.Progress,
		Destination:           base.Destination,
		BrowseSourcePath:      base.BrowseSourcePath,
		Results:               results,
		StartedAt:             base.StartedAt,
		CompletedAt:           base.CompletedAt,
		ApplyGeneration:       base.ApplyGeneration,
		OperationModeOverride: base.OperationModeOverride,
		Update:                base.Update,
		PersistError:          base.PersistError,
		ApplyPlan:             applyplan.Clone(base.ApplyPlan),
		ProfileID:             base.ProfileID,
	}
}
