package batch

import (
	"path/filepath"
	"strings"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func batchBrowseSourcePath(files []string, totalFiles int) string {
	if totalFiles <= 0 || len(files) != totalFiles {
		return ""
	}
	parent := ""
	for _, source := range files {
		if !filepath.IsAbs(source) || filepath.Clean(source) != source || strings.ContainsRune(source, '\x00') {
			return ""
		}
		dir := filepath.Dir(source)
		if filepath.Dir(dir) == dir || (parent != "" && dir != parent) {
			return ""
		}
		parent = dir
	}
	return parent
}

func cloneStringSlice(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	return append([]string(nil), values...)
}

func movieResultToSlimResponse(mr *resultstore.MovieResult, prov *resultstore.ProvenanceData) *contracts.BatchFileResultSlim {
	if mr == nil {
		return nil
	}
	result := &contracts.BatchFileResultSlim{
		ResultID: mr.ResultID, FilePath: mr.FileMatchInfo.Path, MovieID: mr.FileMatchInfo.MovieID,
		IsMultiPart: mr.FileMatchInfo.IsMultiPart, PartNumber: mr.FileMatchInfo.PartNumber, PartSuffix: mr.FileMatchInfo.PartSuffix,
		Status: mr.Status, Error: mr.Error, VideoCollision: mr.VideoCollision, VideoOutcome: mr.VideoOutcome,
		RecoveryWarning: mr.RecoveryWarning, ErrorCode: mr.ErrorCode, ErrorScrapers: cloneStringSlice(mr.ErrorScrapers),
		TranslationWarningCode: mr.TranslationWarningCode,
		StartedAt:              contracts.FormatTime(mr.StartedAt),
		EndedAt:                contracts.FormatTimePtr(mr.EndedAt),
	}
	if prov != nil {
		result.FieldSources, result.ActressSources, result.OfflineEvidence = prov.FieldSources, prov.ActressSources, prov.OfflineEvidence.Clone()
	}
	return result
}

func movieResultToResponse(mr *resultstore.MovieResult, prov *resultstore.ProvenanceData) *contracts.BatchFileResult {
	slim := movieResultToSlimResponse(mr, prov)
	if slim == nil {
		return nil
	}
	result := &contracts.BatchFileResult{
		ResultID: slim.ResultID, FilePath: slim.FilePath, MovieID: slim.MovieID,
		IsMultiPart: slim.IsMultiPart, PartNumber: slim.PartNumber, PartSuffix: slim.PartSuffix,
		Status: slim.Status, Error: slim.Error, VideoCollision: slim.VideoCollision, VideoOutcome: slim.VideoOutcome,
		RecoveryWarning: slim.RecoveryWarning, ErrorCode: slim.ErrorCode, ErrorScrapers: slim.ErrorScrapers,
		TranslationWarningCode: slim.TranslationWarningCode,
		FieldSources:           slim.FieldSources, ActressSources: slim.ActressSources, OfflineEvidence: slim.OfflineEvidence,
		Movie: contracts.MovieViewFromModel(mr.Movie), StartedAt: slim.StartedAt, EndedAt: slim.EndedAt, Revision: mr.Revision,
	}
	if mr.TranslationWarning != nil {
		result.TranslationWarning = *mr.TranslationWarning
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
	return &contracts.BatchJobResponse{
		ID: job.ID.String(), Status: job.Status, TotalFiles: job.TotalFiles, Completed: job.Completed, Failed: job.Failed,
		Excluded: job.Excluded, Progress: job.Progress, Destination: job.Destination,
		BrowseSourcePath: batchBrowseSourcePath(job.Files, job.TotalFiles), Files: job.Files,
		Results:   convertJobResults(job, movieResultToResponse),
		StartedAt: contracts.FormatTime(job.StartedAt), CompletedAt: contracts.FormatTimePtr(job.CompletedAt),
		ApplyGeneration: job.ApplyGeneration, OperationModeOverride: job.OperationModeOverride,
		Update: job.Update, PersistError: job.PersistError, ApplyPlan: applyplan.Clone(job.ApplyPlan), ProfileID: job.ProfileID,
	}
}

func buildBatchJobSlimResponse(job *worker.BatchJobStatus) *contracts.BatchJobResponseSlim {
	return &contracts.BatchJobResponseSlim{
		ID: job.ID.String(), Status: job.Status, TotalFiles: job.TotalFiles, Completed: job.Completed, Failed: job.Failed,
		Excluded: job.Excluded, Progress: job.Progress, Destination: job.Destination,
		BrowseSourcePath: batchBrowseSourcePath(job.Files, job.TotalFiles),
		Results:          convertJobResults(job, movieResultToSlimResponse),
		StartedAt:        contracts.FormatTime(job.StartedAt), CompletedAt: contracts.FormatTimePtr(job.CompletedAt),
		ApplyGeneration: job.ApplyGeneration, OperationModeOverride: job.OperationModeOverride,
		Update: job.Update, PersistError: job.PersistError, ApplyPlan: applyplan.Clone(job.ApplyPlan), ProfileID: job.ProfileID,
	}
}
