package worker

import (
	"time"

	"github.com/google/uuid"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func scrapeResultToMovieResult(fmi models.FileMatchInfo, result *scrape.ScrapeResult, meta *workflow.OrchestrationMeta, preserveMovieID bool) (*resultstore.MovieResult, *resultstore.ProvenanceData) {
	if result == nil {
		return nil, nil
	}
	now := time.Now()
	movieID := ""
	if result.Movie != nil {
		movieID = result.Movie.ID
	}
	if !preserveMovieID || fmi.MovieID == "" {
		fmi.MovieID = movieID
	}
	mr := &resultstore.MovieResult{
		ResultID:      uuid.New().String(),
		FileMatchInfo: fmi,
		Status:        models.JobStatusCompleted,
		Movie:         result.Movie,
		StartedAt:     result.StartedAt,
		EndedAt:       &now,
	}
	if result.Movie != nil && result.Movie.OriginalFileName == "" && fmi.Name != "" {
		result.Movie.OriginalFileName = fmi.Name
	}
	if meta != nil {
		mr.OrchestrationState = meta.OrchestrationState
	}

	var prov *resultstore.ProvenanceData
	if result.FieldSources != nil || result.ActressSources != nil || result.ScraperResults != nil || result.OfflineEvidence != nil {
		prov = &resultstore.ProvenanceData{
			FieldSources:    result.FieldSources,
			ActressSources:  result.ActressSources,
			ScraperResults:  result.ScraperResults,
			OfflineEvidence: result.OfflineEvidence.Clone(),
		}
	}
	return mr, prov.Clone()
}
