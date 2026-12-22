package resultstore

import (
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
	"github.com/javinizer/javinizer-go/internal/videocollision"
)

// ProvenanceData holds per-file provenance (field and actress source attribution) separated from MovieResult.
type ProvenanceData struct {
	OfflineEvidence *scrapeevidence.Report  `json:"offline_evidence,omitempty"`
	FieldSources    map[string]string       `json:"field_sources,omitempty"`
	ActressSources  map[string]string       `json:"actress_sources,omitempty"`
	ScraperResults  []*models.ScraperResult `json:"scraper_results,omitempty"`
}

// Clone returns a deep copy of the ProvenanceData.
func (p *ProvenanceData) Clone() *ProvenanceData {
	if p == nil {
		return nil
	}
	copied := *p
	copied.OfflineEvidence = p.OfflineEvidence.Clone()
	if p.FieldSources != nil {
		copied.FieldSources = make(map[string]string, len(p.FieldSources))
		for k, v := range p.FieldSources {
			copied.FieldSources[k] = v
		}
	}
	if p.ActressSources != nil {
		copied.ActressSources = make(map[string]string, len(p.ActressSources))
		for k, v := range p.ActressSources {
			copied.ActressSources[k] = v
		}
	}
	if p.ScraperResults != nil {
		copied.ScraperResults = make([]*models.ScraperResult, len(p.ScraperResults))
		for i, sr := range p.ScraperResults {
			copied.ScraperResults[i] = sr.Clone()
		}
	}
	return &copied
}

// MovieResult represents the result of processing a single file.
type MovieResult struct {
	VideoCollision  *videocollision.ConflictError `json:"video_collision,omitempty"`
	RecoveryWarning string                        `json:"recovery_warning,omitempty"`
	VideoOutcome    string                        `json:"video_outcome,omitempty"`
	ResultID        string                        `json:"result_id"`
	FileMatchInfo   models.FileMatchInfo          `json:"file_match_info"`
	Movie           *models.Movie                 `json:"movie,omitempty"`
	Revision        uint64                        `json:"revision"`
	PersistedMovie  bool                          `json:"-"`
	Status          models.JobStatus              `json:"status"`
	Error           string                        `json:"error,omitempty"`
	ErrorCode       string                        `json:"error_code,omitempty"`
	ErrorScrapers   []string                      `json:"error_scrapers,omitempty"`
	StartedAt       time.Time                     `json:"started_at"`
	EndedAt         *time.Time                    `json:"ended_at,omitempty"`

	models.OrchestrationState `json:",inline"`
}

// Clone returns a deep copy of the MovieResult.
func (mr *MovieResult) Clone() *MovieResult {
	if mr == nil {
		return nil
	}
	dst := *mr
	if mr.VideoCollision != nil {
		conflict := *mr.VideoCollision
		dst.VideoCollision = &conflict
	}
	if mr.EndedAt != nil {
		t := *mr.EndedAt
		dst.EndedAt = &t
	}
	if mr.ErrorScrapers != nil {
		dst.ErrorScrapers = append([]string(nil), mr.ErrorScrapers...)
	}
	dst.OrchestrationState = mr.OrchestrationState.Clone()
	if mr.Movie != nil {
		dst.Movie = mr.Movie.Clone()
	}
	return &dst
}
