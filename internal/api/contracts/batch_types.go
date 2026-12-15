package contracts

import (
	"encoding/json"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"

	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/videocollision"
)

// BatchScrapeRequest represents a batch scrape request
type BatchScrapeRequest struct {
	ShowOfflineEvidence bool              `json:"show_offline_evidence,omitempty"`
	Files               []string          `json:"files" binding:"required"`
	Strict              bool              `json:"strict" example:"false"`
	Force               bool              `json:"force" example:"false"`
	Destination         string            `json:"destination,omitempty" example:"/path/to/output"` // Persisted on job for UI retrieval; required for organize mode, optional for in-place modes
	Update              bool              `json:"update" example:"false"`                          // Update mode: only create/update metadata files without moving video files
	SelectedScrapers    []string          `json:"selected_scrapers,omitempty" example:"r18dev,dmm"`
	Preset              string            `json:"preset,omitempty" example:"conservative"`                            // Merge strategy preset: conservative, gap-fill, aggressive (overrides scalar/array strategies)
	ScalarStrategy      string            `json:"scalar_strategy,omitempty" example:"prefer-nfo"`                     // For Update mode: prefer-nfo, prefer-scraper, preserve-existing, fill-missing-only
	ArrayStrategy       string            `json:"array_strategy,omitempty" example:"merge"`                           // For Update mode: merge, replace
	OperationMode       string            `json:"operation_mode,omitempty" example:"organize"`                        // Override config.output.operation_mode: organize, in-place, in-place-norenamefolder, metadata-artwork, preview
	ManualInputs        map[string]string `json:"manual_inputs,omitempty" example:"{\"/path/file.mp4\":\"IPX-123\"}"` // Per-file manual input override keyed by file path; an ID scrapes as that ID (bypasses matcher), a URL scrapes with URL-compatible scrapers
	ApplyPlan           *applyplan.Plan   `json:"apply_plan,omitempty"`
	ProfileID           string            `json:"profile_id,omitempty"`
	present             map[string]bool   `json:"-"`
}

// UnmarshalJSON .
func (r *BatchScrapeRequest) UnmarshalJSON(data []byte) error {
	type alias BatchScrapeRequest
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	raw := presentJSONFields(data)
	*r = BatchScrapeRequest(decoded)
	r.present = raw
	return nil
}

// Has .
func (r BatchScrapeRequest) Has(field string) bool { return r.present[field] }

func presentJSONFields(data []byte) map[string]bool {
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return nil
	}
	present := make(map[string]bool, len(raw))
	for key, value := range raw {
		if string(value) != "null" {
			present[key] = true
		}
	}
	return present
}

// ReviewApplyOverrides .
type ReviewApplyOverrides struct {
	VideoCollisionPolicy    *videocollision.Policy             `json:"video_collision_policy,omitempty"`
	VideoCollisionDecisions map[string]videocollision.Decision `json:"video_collision_decisions,omitempty"`
	OperationMode           *string                            `json:"operation_mode,omitempty"`
	Destination             *string                            `json:"destination,omitempty"`
	SkipNFO                 *bool                              `json:"skip_nfo,omitempty"`
	SkipDownload            *bool                              `json:"skip_download,omitempty"`
	OverwriteExistingMedia  *bool                              `json:"overwrite_existing_media,omitempty"`
	Preset                  *string                            `json:"preset,omitempty"`
	ScalarStrategy          *string                            `json:"scalar_strategy,omitempty"`
	ArrayStrategy           *string                            `json:"array_strategy,omitempty"`
	ForceOverwrite          *bool                              `json:"force_overwrite,omitempty"`
	PreserveNFO             *bool                              `json:"preserve_nfo,omitempty"`
}

// EffectiveApplyPlan .
type EffectiveApplyPlan = applyplan.EffectivePlan

// VideoCollisionReviewResponse reports planned video outcomes and unresolved collisions.
type VideoCollisionReviewResponse struct {
	Items      []videocollision.Collision `json:"items"`
	New        int                        `json:"new"`
	Replaced   int                        `json:"replaced"`
	Skipped    int                        `json:"skipped"`
	Unresolved int                        `json:"unresolved"`
	SameFile   int                        `json:"same_file"`
}

// BatchScrapeResponse represents batch scrape response
type BatchScrapeResponse struct {
	JobID string `json:"job_id" example:"550e8400-e29b-41d4-a716-446655440000"`
}

// BatchFileResult represents a per-file result in a batch job response.
// Flattened from FileMatchInfo to match the frontend FileResult contract.
type BatchFileResult struct {
	OfflineEvidence *scrapeevidence.Report        `json:"offline_evidence,omitempty"`
	VideoCollision  *videocollision.ConflictError `json:"video_collision,omitempty"`
	RecoveryWarning string                        `json:"recovery_warning,omitempty"`
	VideoOutcome    string                        `json:"video_outcome,omitempty"`
	ResultID        string                        `json:"result_id"` // Stable UUID — survives movie_id changes
	FilePath        string                        `json:"file_path"`
	MovieID         string                        `json:"movie_id"`
	IsMultiPart     bool                          `json:"is_multi_part"`
	PartNumber      int                           `json:"part_number"`
	PartSuffix      string                        `json:"part_suffix"`
	Status          models.JobStatus              `json:"status"`
	Error           string                        `json:"error,omitempty"`
	ErrorCode       string                        `json:"error_code,omitempty"`
	ErrorScrapers   []string                      `json:"error_scrapers,omitempty"`
	// TranslationWarning is populated when metadata translation partially failed
	// or degraded; empty when translation fully succeeded.
	TranslationWarning string `json:"translation_warning,omitempty"`
	// TranslationWarningCode is the machine-readable classification of
	// TranslationWarning (rate_limited, unavailable, degraded, ...).
	TranslationWarningCode string            `json:"translation_warning_code,omitempty"`
	FieldSources           map[string]string `json:"field_sources,omitempty"`
	ActressSources         map[string]string `json:"actress_sources,omitempty"`
	Movie                  *MovieView        `json:"movie,omitempty"`
	StartedAt              string            `json:"started_at"`
	EndedAt                *string           `json:"ended_at,omitempty"`
	// Revision: server-managed update counter used as the CAS baseline for
	// PATCH expected_result_revision (POSTER-WRITE-HARDENING D12).
	Revision uint64 `json:"revision"`
}

// BatchFileResultSlim is a lightweight per-file result without movie data.
type BatchFileResultSlim struct {
	OfflineEvidence *scrapeevidence.Report        `json:"offline_evidence,omitempty"`
	VideoCollision  *videocollision.ConflictError `json:"video_collision,omitempty"`
	RecoveryWarning string                        `json:"recovery_warning,omitempty"`
	VideoOutcome    string                        `json:"video_outcome,omitempty"`
	ResultID        string                        `json:"result_id"` // Stable UUID — survives movie_id changes
	FilePath        string                        `json:"file_path"`
	MovieID         string                        `json:"movie_id"`
	IsMultiPart     bool                          `json:"is_multi_part"`
	PartNumber      int                           `json:"part_number"`
	PartSuffix      string                        `json:"part_suffix"`
	Status          models.JobStatus              `json:"status"`
	Error           string                        `json:"error,omitempty"`
	ErrorCode       string                        `json:"error_code,omitempty"`
	ErrorScrapers   []string                      `json:"error_scrapers,omitempty"`
	// TranslationWarningCode is exposed on the slim payload (without the raw
	// warning string) so the UI can badge mid-run with localized copy; the full
	// BatchFileResult carries both fields.
	TranslationWarningCode string            `json:"translation_warning_code,omitempty"`
	FieldSources           map[string]string `json:"field_sources,omitempty"`
	ActressSources         map[string]string `json:"actress_sources,omitempty"`
	StartedAt              string            `json:"started_at"`
	EndedAt                *string           `json:"ended_at,omitempty"`
}

// BatchJobResponse represents a batch job status
type BatchJobResponse struct {
	ID             string           `json:"id"`
	Status         models.JobStatus `json:"status"`
	TotalFiles     int              `json:"total_files"`
	Completed      int              `json:"completed"`
	Failed         int              `json:"failed"`
	OperationCount int64            `json:"operation_count"`
	RevertedCount  int64            `json:"reverted_count"`
	// NoopCount: terminal completed-noop rows (authorized duplicate skips —
	// codex P2, PR #241 F2). Non-revertible; revertible = operation_count −
	// reverted_count − noop_count.
	NoopCount             int64                       `json:"noop_count"`
	Excluded              map[string]bool             `json:"excluded"`
	Progress              float64                     `json:"progress"`
	Destination           string                      `json:"destination"`
	BrowseSourcePath      string                      `json:"browse_source_path,omitempty"`
	Files                 []string                    `json:"files,omitempty"`
	Results               map[string]*BatchFileResult `json:"results"`
	StartedAt             string                      `json:"started_at"`
	CompletedAt           *string                     `json:"completed_at,omitempty"`
	ApplyGeneration       uint64                      `json:"apply_generation"`
	OperationModeOverride operationmode.OperationMode `json:"operation_mode_override,omitempty"`
	Update                bool                        `json:"update"`
	PersistError          string                      `json:"persist_error,omitempty"`
	ApplyPlan             *applyplan.Plan             `json:"apply_plan,omitempty"`
	ProfileID             string                      `json:"profile_id,omitempty"`
	ProfileName           string                      `json:"profile_name,omitempty"`
	ActressSortOrder      string                      `json:"actress_sort_order,omitempty"`
	ProfileMissing        bool                        `json:"profile_missing,omitempty"`
}

// BatchJobResponseSlim is a lightweight batch job status response without movie Data.
type BatchJobResponseSlim struct {
	ID                    string                          `json:"id"`
	Status                models.JobStatus                `json:"status"`
	TotalFiles            int                             `json:"total_files"`
	Completed             int                             `json:"completed"`
	Failed                int                             `json:"failed"`
	Excluded              map[string]bool                 `json:"excluded"`
	Progress              float64                         `json:"progress"`
	Destination           string                          `json:"destination"`
	BrowseSourcePath      string                          `json:"browse_source_path,omitempty"`
	Files                 []string                        `json:"files,omitempty"`
	Results               map[string]*BatchFileResultSlim `json:"results"`
	StartedAt             string                          `json:"started_at"`
	CompletedAt           *string                         `json:"completed_at,omitempty"`
	ApplyGeneration       uint64                          `json:"apply_generation"`
	OperationModeOverride operationmode.OperationMode     `json:"operation_mode_override,omitempty"`
	Update                bool                            `json:"update"`
	PersistError          string                          `json:"persist_error,omitempty"`
	ApplyPlan             *applyplan.Plan                 `json:"apply_plan,omitempty"`
	ProfileID             string                          `json:"profile_id,omitempty"`
	ProfileName           string                          `json:"profile_name,omitempty"`
	ProfileMissing        bool                            `json:"profile_missing,omitempty"`
}

// UpdateJobProfileRequest represents a request to change a batch job's profile.
type UpdateJobProfileRequest struct {
	ProfileID string `json:"profile_id"`
}

// UpdateJobProfileResponse represents the response after updating a batch job's profile.
type UpdateJobProfileResponse struct {
	JobID          string `json:"job_id"`
	ProfileID      string `json:"profile_id"`
	ProfileName    string `json:"profile_name"`
	DestinationDir string `json:"destination_dir"`
}

// BatchJobListResponse represents a paginated list of batch jobs.
type BatchJobListResponse struct {
	Jobs  []BatchJobResponse `json:"jobs"`
	Total int                `json:"total"` // Total number of jobs (before pagination), for pagination metadata
}

// RescrapeRequest represents a request to rescrape with specific scrapers
type RescrapeRequest struct {
	ShowOfflineEvidence bool     `json:"show_offline_evidence,omitempty"`
	SelectedScrapers    []string `json:"selected_scrapers" binding:"required" example:"r18dev,dmm"`
	Force               bool     `json:"force" example:"false"`
}

// BatchRescrapeRequest represents a batch rescrape request for manual search/rescraping
type BatchRescrapeRequest struct {
	ShowOfflineEvidence bool     `json:"show_offline_evidence,omitempty"`
	Force               bool     `json:"force" example:"false"`
	SelectedScrapers    []string `json:"selected_scrapers,omitempty" example:"r18dev,dmm"`
	ManualSearchInput   string   `json:"manual_search_input,omitempty" example:"IPX-535"`
	Preset              string   `json:"preset,omitempty" example:"conservative"`        // Merge strategy preset: conservative, gap-fill, aggressive (overrides scalar/array strategies)
	ScalarStrategy      string   `json:"scalar_strategy,omitempty" example:"prefer-nfo"` // For Update mode: prefer-nfo, prefer-scraper, preserve-existing, fill-missing-only
	ArrayStrategy       string   `json:"array_strategy,omitempty" example:"merge"`       // For Update mode: merge, replace
}

// BatchRescrapeResponse represents a batch rescrape response with movie
type BatchRescrapeResponse struct {
	OfflineEvidence *scrapeevidence.Report `json:"offline_evidence,omitempty"`
	Movie           *MovieView             `json:"movie"`
	FieldSources    map[string]string      `json:"field_sources,omitempty"`
	ActressSources  map[string]string      `json:"actress_sources,omitempty"`
	// TranslationWarning is populated when metadata translation partially failed
	// or degraded during this rescrape (kept-original fields); empty when clean.
	TranslationWarning string `json:"translation_warning,omitempty"`
	// TranslationWarningCode is the machine-readable classification of
	// TranslationWarning (rate_limited, unavailable, degraded, ...).
	TranslationWarningCode string `json:"translation_warning_code,omitempty"`
	// Revision is the fresh post-commit revision of the rescraped result
	// (D12) — clients advance their CAS baseline from it.
	Revision  *uint64           `json:"revision,omitempty"`
	Revisions map[string]uint64 `json:"revisions,omitempty"`
}

// BatchExcludeRequest represents a request to exclude multiple movies from a batch job
type BatchExcludeRequest struct {
	ResultIDs []string `json:"result_ids" binding:"required" example:"uuid-1,uuid-2"`
}

// BatchExcludeFailed represents a per-result failure during batch exclude
type BatchExcludeFailed struct {
	ResultID string `json:"result_id" example:"uuid-1"`
	Error    string `json:"error" example:"Result not found in job"`
}

// BatchExcludeResponse represents the result of a batch exclude operation
type BatchExcludeResponse struct {
	Excluded []string             `json:"excluded"`
	Failed   []BatchExcludeFailed `json:"failed"`
	Job      *BatchJobResponse    `json:"job"`
}

// BulkRescrapeRequest represents a request to rescrape multiple movies in a batch job
type BulkRescrapeRequest struct {
	ShowOfflineEvidence bool     `json:"show_offline_evidence,omitempty"`
	MovieIDs            []string `json:"movie_ids" binding:"required" example:"IPX-535,ABC-123"`
	SelectedScrapers    []string `json:"selected_scrapers,omitempty" example:"r18dev,dmm"`
	Force               bool     `json:"force" example:"false"`
	Preset              string   `json:"preset,omitempty" example:"conservative"`
	ScalarStrategy      string   `json:"scalar_strategy,omitempty" example:"prefer-nfo"`
	ArrayStrategy       string   `json:"array_strategy,omitempty" example:"merge"`
}

// BulkRescrapeMovieResult represents the per-movie result of a bulk rescrape operation
type BulkRescrapeMovieResult struct {
	MovieID string                `json:"movie_id" example:"IPX-535"`
	Status  models.RescrapeStatus `json:"status" example:"success"`
	Error   string                `json:"error,omitempty" example:"Movie not found in job"`
	Movie   *MovieView            `json:"movie,omitempty"`
	// TranslationWarningCode is the machine-readable classification when
	// metadata translation partially failed during this movie's rescrape.
	TranslationWarningCode string `json:"translation_warning_code,omitempty"`
}

// BulkRescrapeResponse represents the result of a bulk rescrape operation
type BulkRescrapeResponse struct {
	Results   []BulkRescrapeMovieResult `json:"results"`
	Succeeded int                       `json:"succeeded"`
	Failed    int                       `json:"failed"`
	Job       *BatchJobResponse         `json:"job"`
}

// ExistingNFOResponse is the lazy-loaded existing-NFO comparison for a single
// batch result. Both fields are omitted when no NFO is found or parsing fails,
// so the review page renders no diff badges (non-blocking).
type ExistingNFOResponse struct {
	ExistingNFO    *MovieView        `json:"existing_nfo,omitempty"`
	NFODifferences []FieldDifference `json:"nfo_differences,omitempty"`
}

// ApplyStartResponse acknowledges an apply launch with its request-owned receipt.
type ApplyStartResponse struct {
	Message         string `json:"message"`
	ApplyGeneration uint64 `json:"apply_generation,omitempty"`
}

// UpdateRequest represents a batch update request.
type UpdateRequest struct {
	ExpectedApplyGeneration *uint64 `json:"expected_apply_generation,omitempty"`

	Overrides              *ReviewApplyOverrides `json:"overrides,omitempty"`
	ForceOverwrite         bool                  `json:"force_overwrite"`
	OverwriteExistingMedia bool                  `json:"overwrite_existing_media" example:"false" default:"false"`
	PreserveNFO            bool                  `json:"preserve_nfo"`
	Preset                 string                `json:"preset,omitempty" binding:"omitempty,oneof=conservative gap-fill aggressive"`
	ScalarStrategy         string                `json:"scalar_strategy,omitempty" binding:"omitempty,oneof=prefer-scraper prefer-nfo preserve-existing fill-missing-only"`
	ArrayStrategy          string                `json:"array_strategy,omitempty" binding:"omitempty,oneof=merge replace"`
	SkipNFO                bool                  `json:"skip_nfo"`
	SkipDownload           bool                  `json:"skip_download"`
	RetryFilePaths         []string              `json:"retry_file_paths,omitempty"`
	present                map[string]bool       `json:"-"`
}

// UnmarshalJSON .
func (r *UpdateRequest) UnmarshalJSON(data []byte) error {
	type alias UpdateRequest
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*r = UpdateRequest(decoded)
	r.present = presentJSONFields(data)
	return nil
}

// Has .
func (r UpdateRequest) Has(field string) bool { return r.present[field] }

// OrganizeRequest represents an organize request
type OrganizeRequest struct {
	VideoCollisionPolicy    videocollision.Policy              `json:"video_collision_policy,omitempty"`
	VideoCollisionDecisions map[string]videocollision.Decision `json:"video_collision_decisions,omitempty"`
	ExpectedApplyGeneration *uint64                            `json:"expected_apply_generation,omitempty"`

	Overrides      *ReviewApplyOverrides `json:"overrides,omitempty"`
	Destination    string                `json:"destination" example:"/path/to/output"` // Required for organize mode; optional for in-place modes
	CopyOnly       bool                  `json:"copy_only" example:"false"`
	LinkMode       string                `json:"link_mode,omitempty" example:"hard"`          // Validated at the API layer (HTTP 400 for invalid)
	OperationMode  string                `json:"operation_mode,omitempty" example:"organize"` // Validated at the API layer (HTTP 400 for invalid)
	SkipNFO        bool                  `json:"skip_nfo"`
	SkipDownload   bool                  `json:"skip_download"`
	RetryFilePaths []string              `json:"retry_file_paths,omitempty"`
	present        map[string]bool       `json:"-"`
}

// UnmarshalJSON .
func (r *OrganizeRequest) UnmarshalJSON(data []byte) error {
	type alias OrganizeRequest
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*r = OrganizeRequest(decoded)
	r.present = presentJSONFields(data)
	return nil
}

// Has .
func (r OrganizeRequest) Has(field string) bool { return r.present[field] }

// OrganizePreviewRequest represents an organize preview request.
type OrganizePreviewRequest struct {
	Overrides     *ReviewApplyOverrides `json:"overrides,omitempty"`
	Destination   string                `json:"destination" example:"/path/to/output"` // Required for organize and preview modes; optional for in-place modes
	CopyOnly      bool                  `json:"copy_only" example:"false"`
	LinkMode      string                `json:"link_mode,omitempty" example:"hard"`          // Validated at the API layer (HTTP 400 for invalid)
	OperationMode string                `json:"operation_mode,omitempty" example:"organize"` // Validated at the API layer (HTTP 400 for invalid)
	SkipNFO       bool                  `json:"skip_nfo"`
	SkipDownload  bool                  `json:"skip_download"`
	Movie         *MovieView            `json:"movie,omitempty"` // Optional movie override for previewing unsaved edits
	present       map[string]bool       `json:"-"`
}

// UnmarshalJSON .
func (r *OrganizePreviewRequest) UnmarshalJSON(data []byte) error {
	type alias OrganizePreviewRequest
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*r = OrganizePreviewRequest(decoded)
	r.present = presentJSONFields(data)
	return nil
}

// Has .
func (r OrganizePreviewRequest) Has(field string) bool { return r.present[field] }

// OrganizePreviewResponse represents the expected output structure
type OrganizePreviewResponse struct {
	VideoCollisions []videocollision.Collision  `json:"video_collisions,omitempty"`
	FolderName      string                      `json:"folder_name" example:"IPX-535 [IdeaPocket] - Beautiful Woman (2021)"`
	FileName        string                      `json:"file_name" example:"IPX-535"`
	SubfolderPath   string                      `json:"subfolder_path,omitempty" example:"IdeaPocket/2025"` // Subfolder hierarchy relative to destination (e.g. "Studio/Year")
	FullPath        string                      `json:"full_path" example:"/path/to/output/IPX-535 [IdeaPocket] - Beautiful Woman (2021)/IPX-535.mp4"`
	VideoFiles      []string                    `json:"video_files,omitempty"`                                                                                  // For multi-part files: all video file paths
	NFOPath         string                      `json:"nfo_path,omitempty" example:"/path/to/output/IPX-535 [IdeaPocket] - Beautiful Woman (2021)/IPX-535.nfo"` // Deprecated: Use NFOPaths instead. Remove in v2.0.
	NFOPaths        []string                    `json:"nfo_paths,omitempty"`                                                                                    // For per_file=true multi-part: all NFO file paths
	PosterPath      string                      `json:"poster_path" example:"/path/to/output/IPX-535 [IdeaPocket] - Beautiful Woman (2021)/IPX-535-poster.jpg"`
	FanartPath      string                      `json:"fanart_path" example:"/path/to/output/IPX-535 [IdeaPocket] - Beautiful Woman (2021)/IPX-535-fanart.jpg"`
	ExtrafanartPath string                      `json:"extrafanart_path" example:"/path/to/output/IPX-535 [IdeaPocket] - Beautiful Woman (2021)/extrafanart"`
	TrailerPath     string                      `json:"trailer_path" example:"/path/to/output/IPX-535 [IdeaPocket] - Beautiful Woman (2021)/IPX-535-trailer.mp4"`
	Screenshots     []string                    `json:"screenshots,omitempty" example:"fanart1.jpg,fanart2.jpg,fanart3.jpg"`
	SourcePath      string                      `json:"source_path,omitempty" example:"/source/folder/ABC-123.mp4"` // Original file path (for in-place modes)
	OperationMode   operationmode.OperationMode `json:"operation_mode,omitempty" example:"organize"`                // Which mode was used for preview
	EffectiveApply  *EffectiveApplyPlan         `json:"effective_apply,omitempty"`
}

// DisplayTitlePreviewRequest carries the edited movie used to render a live
// display_title preview. The movie is rendered as-is by the shared workflow
// template engine; no persisted state is mutated.
type DisplayTitlePreviewRequest struct {
	Movie *MovieView `json:"movie"`
}

// DisplayTitlePreviewResponse is the rendered display_title template output.
type DisplayTitlePreviewResponse struct {
	DisplayTitle string `json:"display_title" example:"[IPX-123] Beautiful Woman"`
}
