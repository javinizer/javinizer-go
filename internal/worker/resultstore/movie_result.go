package resultstore

import (
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
	"github.com/javinizer/javinizer-go/internal/videocollision"
)

// ProvenanceData holds per-file provenance (field and actress source attribution)
// separated from MovieResult. Provenance is an API-presentation concern;
// the apply phase never reads it.
type ProvenanceData struct {
	// OfflineEvidence is read-only, operation-pinned source evidence, never Movie authority.
	OfflineEvidence *scrapeevidence.Report `json:"offline_evidence,omitempty"`
	FieldSources    map[string]string      `json:"field_sources,omitempty"`
	ActressSources  map[string]string      `json:"actress_sources,omitempty"`
	// ScraperResults holds the raw per-scraper results that produced the
	// aggregated Movie, retained so the review page can offer per-field source
	// overrides without a re-scrape. Persisted in the job envelope (unlike the
	// original in-memory-only design) so the multi-scraper source view survives
	// a backend restart — the review window routinely spans restarts. Served
	// via the dedicated /sources endpoint, not the main job response.
	ScraperResults []*models.ScraperResult `json:"scraper_results,omitempty"`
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

// The Clone method lives on models.OrchestrationState and is promoted through
// the embedded field — no local Clone method needed.

// MovieResult represents the result of processing a single file.
// It replaces the legacy FileResult, using a typed *models.Movie field
// instead of the untyped Data any field.
// Provenance (FieldSources/ActressSources) has been moved to ProvenanceData —
// use ResultTracker.Provenance to look up provenance by file path.
type MovieResult struct {
	VideoCollision  *videocollision.ConflictError `json:"video_collision,omitempty"`
	RecoveryWarning string                        `json:"recovery_warning,omitempty"`
	VideoOutcome    string                        `json:"video_outcome,omitempty"`
	ResultID        string                        `json:"result_id"` // Stable UUID — survives movie_id changes from rescrape/edit
	FileMatchInfo   models.FileMatchInfo          `json:"file_match_info"`
	Movie           *models.Movie                 `json:"movie,omitempty"` // typed, replaces Data any
	Revision        uint64                        `json:"revision"`
	PersistedMovie  bool                          `json:"-"` // Successful authoritative repository read, not a client-provided field.
	Status          models.JobStatus              `json:"status"`
	Error           string                        `json:"error,omitempty"`
	ErrorCode       string                        `json:"error_code,omitempty"`
	ErrorScrapers   []string                      `json:"error_scrapers,omitempty"`
	StartedAt       time.Time                     `json:"started_at"`
	EndedAt         *time.Time                    `json:"ended_at,omitempty"`

	// Orchestration metadata propagated from ScrapeResult.
	// Embedded with json:",inline" so the serialized shape is unchanged for
	// backward-compatible job persistence deserialization.
	models.OrchestrationState `json:",inline"`
}

// Clone returns a deep copy of the MovieResult.
// It delegates Movie deep-copying to models.Movie.Clone() and
// OrchestrationState deep-copying to OrchestrationState.Clone().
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
