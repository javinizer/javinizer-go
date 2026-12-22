package jobpersist

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

// ParsedJobResults holds the parsed results and provenance from a job's persisted Results JSON column.
type ParsedJobResults struct {
	ApplyRetryFailures map[string]ApplyRetryFailure
	Results            map[string]*resultstore.MovieResult
	Provenance         map[string]*resultstore.ProvenanceData
	CurrentPhase       string
	ApplyGeneration    uint64
}

// ParseResultsJSON parses the Results JSON column from the database, handling all three persistence formats.
func ParseResultsJSON(raw []byte) (*ParsedJobResults, error) {
	if len(raw) == 0 {
		return &ParsedJobResults{
			Results:    make(map[string]*resultstore.MovieResult),
			Provenance: make(map[string]*resultstore.ProvenanceData),
		}, nil
	}

	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err == nil {
		if _, ok := probe["domain"]; ok {
			return parseEnvelopeFormat(raw)
		}
		hasLegacyDataType := false
		for _, v := range probe {
			var valueProbe map[string]json.RawMessage
			if json.Unmarshal(v, &valueProbe) == nil {
				if _, ok := valueProbe["data_type"]; ok {
					hasLegacyDataType = true
					break
				}
			}
		}
		if hasLegacyDataType {
			return parseLegacyFileResultFormat(raw)
		}
	}

	return parseOldMovieResultFormat(raw)
}

func parseEnvelopeFormat(raw []byte) (*ParsedJobResults, error) {
	var envelope JobResultsEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("envelope format: %w", err)
	}
	if envelope.Domain == nil {
		envelope.Domain = make(map[string]*resultstore.MovieResult)
	}
	if envelope.Provenance == nil {
		envelope.Provenance = make(map[string]*resultstore.ProvenanceData)
	}
	return &ParsedJobResults{ApplyRetryFailures: envelope.ApplyRetryFailures, Results: envelope.Domain, Provenance: envelope.Provenance, CurrentPhase: envelope.CurrentPhase, ApplyGeneration: envelope.ApplyGeneration}, nil
}

func parseMappedResults[T any](
	raw []byte,
	label string,
	convert func(*T) (*resultstore.MovieResult, map[string]string, map[string]string),
) (*ParsedJobResults, error) {
	var rawMap map[string]*T
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	results := make(map[string]*resultstore.MovieResult, len(rawMap))
	provenance := make(map[string]*resultstore.ProvenanceData, len(rawMap))
	for k, v := range rawMap {
		if v == nil {
			continue
		}
		mr, fieldSources, actressSources := convert(v)
		results[k] = mr
		if fieldSources != nil || actressSources != nil {
			provenance[k] = &resultstore.ProvenanceData{
				FieldSources:   fieldSources,
				ActressSources: actressSources,
			}
		}
	}
	return &ParsedJobResults{Results: results, Provenance: provenance}, nil
}

func parseLegacyFileResultFormat(raw []byte) (*ParsedJobResults, error) {
	type legacyFileResult struct {
		FilePath           string            `json:"file_path"`
		MovieID            string            `json:"movie_id"`
		Revision           uint64            `json:"revision"`
		Status             models.JobStatus  `json:"status"`
		Error              string            `json:"error,omitempty"`
		PosterError        *string           `json:"poster_error,omitempty"`
		TranslationWarning *string           `json:"translation_warning,omitempty"`
		FieldSources       map[string]string `json:"field_sources,omitempty"`
		ActressSources     map[string]string `json:"actress_sources,omitempty"`
		ResultID           string            `json:"result_id"`
		Data               json.RawMessage   `json:"data,omitempty"`
		StartedAt          time.Time         `json:"started_at"`
		EndedAt            *time.Time        `json:"ended_at,omitempty"`
		IsMultiPart        bool              `json:"is_multi_part,omitempty"`
		PartNumber         int               `json:"part_number,omitempty"`
		PartSuffix         string            `json:"part_suffix,omitempty"`
	}
	return parseMappedResults(raw, "legacy format", func(lfr *legacyFileResult) (*resultstore.MovieResult, map[string]string, map[string]string) {
		mr := &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{
				Path:        lfr.FilePath,
				MovieID:     lfr.MovieID,
				IsMultiPart: lfr.IsMultiPart,
				PartNumber:  lfr.PartNumber,
				PartSuffix:  lfr.PartSuffix,
			},
			ResultID:  lfr.ResultID,
			Revision:  lfr.Revision,
			Status:    lfr.Status,
			Error:     lfr.Error,
			StartedAt: lfr.StartedAt,
			EndedAt:   lfr.EndedAt,
			OrchestrationState: models.OrchestrationState{
				PosterError:        lfr.PosterError,
				TranslationWarning: lfr.TranslationWarning,
			},
		}
		if lfr.Data != nil {
			var m models.Movie
			if err := json.Unmarshal(lfr.Data, &m); err == nil {
				mr.Movie = &m
			}
		}
		return mr, lfr.FieldSources, lfr.ActressSources
	})
}

func parseOldMovieResultFormat(raw []byte) (*ParsedJobResults, error) {
	type oldMovieResult struct {
		FileMatchInfo       models.FileMatchInfo `json:"file_match_info"`
		Movie               *models.Movie        `json:"movie,omitempty"`
		Revision            uint64               `json:"revision"`
		Status              models.JobStatus     `json:"status"`
		Error               string               `json:"error,omitempty"`
		FieldSources        map[string]string    `json:"field_sources,omitempty"`
		ActressSources      map[string]string    `json:"actress_sources,omitempty"`
		ResultID            string               `json:"result_id"`
		StartedAt           time.Time            `json:"started_at"`
		EndedAt             *time.Time           `json:"ended_at,omitempty"`
		DisplayTitleApplied bool                 `json:"display_title_applied,omitempty"`
		PosterGenerated     bool                 `json:"poster_generated,omitempty"`
		Persisted           bool                 `json:"persisted,omitempty"`
		PosterError         *string              `json:"poster_error,omitempty"`
		TranslationWarning  *string              `json:"translation_warning,omitempty"`
	}
	return parseMappedResults(raw, "old movie result format", func(v *oldMovieResult) (*resultstore.MovieResult, map[string]string, map[string]string) {
		return &resultstore.MovieResult{
			ResultID:      v.ResultID,
			FileMatchInfo: v.FileMatchInfo,
			Movie:         v.Movie,
			Revision:      v.Revision,
			Status:        v.Status,
			Error:         v.Error,
			StartedAt:     v.StartedAt,
			EndedAt:       v.EndedAt,
			OrchestrationState: models.OrchestrationState{
				DisplayTitleApplied: v.DisplayTitleApplied,
				PosterGenerated:     v.PosterGenerated,
				Persisted:           v.Persisted,
				PosterError:         v.PosterError,
				TranslationWarning:  v.TranslationWarning,
			},
		}, v.FieldSources, v.ActressSources
	})
}
