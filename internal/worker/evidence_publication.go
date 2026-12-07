package worker

import (
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func publishInitialScrapeResult(updater resultstore.Store, filePath string, result *resultstore.MovieResult, prov *resultstore.ProvenanceData) {
	if prov != nil && prov.OfflineEvidence != nil {
		err := updater.AtomicUpdateFileResultWithProvenance(filePath, func(current *resultstore.MovieResult, currentProv *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
			owned := result.Clone()
			if current.ResultID != "" {
				owned.ResultID = current.ResultID
			}
			return owned, resultstore.ScrapeReplacementProvenance(currentProv, prov), nil
		})
		if err == nil {
			return
		}
		prov = prov.Clone()
		prov.OfflineEvidence = nil
	}
	updater.UpdateFileResult(filePath, result)
	if prov != nil {
		updater.SetProvenance(filePath, prov)
	}
}

func markUnpersistedEvidenceCancelled(updater resultstore.Store, path string, cause error) {
	_ = updater.AtomicUpdateFileResultWithProvenance(path, func(current *resultstore.MovieResult, prov *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
		if current.Persisted {
			return current, prov, nil
		}
		current.Status = models.JobStatusCancelled
		current.Error = cause.Error()
		if prov != nil {
			prov.OfflineEvidence = nil
		}
		return current, prov, nil
	})
}
