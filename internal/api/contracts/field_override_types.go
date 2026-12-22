package contracts

import (
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
)

// FieldOverrideRequest is the body for POST /api/v1/batch/{id}/results/{resultId}/field-override.
type FieldOverrideRequest struct {
	// Field is the canonical field-source key to override (e.g. "maker",
	// "title", "actresses", "genres"). Must be one of the keys surfaced by the
	// source viewer / field_sources map.
	Field string `json:"field" binding:"required" example:"maker"`
	// Source is the scraper source name whose raw value should win the field
	// (e.g. "dmm", "r18dev"). Must be one of the sources that contributed to
	// this movie.
	Source string `json:"source" binding:"required" example:"dmm"`
}

// FieldOverrideResponse is the updated movie + provenance after a field override is applied and persisted.
type FieldOverrideResponse struct {
	Movie          *MovieView        `json:"movie"`
	FieldSources   map[string]string `json:"field_sources,omitempty"`
	ActressSources map[string]string `json:"actress_sources,omitempty"`
	// Revision is the revision AFTER the override commit (D12).
	Revision *uint64 `json:"revision,omitempty"`
	// Revisions carries fresh revisions for every affected family part.
	Revisions map[string]uint64 `json:"revisions,omitempty"`
}

// SourceResultsResponse is the raw per-scraper results for a movie, used by the review-page source viewer to render each source's fields and offer per-field "Use this" overrides.
type SourceResultsResponse struct {
	OfflineEvidence *scrapeevidence.Report  `json:"offline_evidence,omitempty"`
	Results         []*models.ScraperResult `json:"results"`
}
