package jobpersist

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

// ApplyRetryFailure records a receipt-publication failure independently of the protected domain row.
type ApplyRetryFailure struct {
	ResultID string `json:"result_id"`
	Revision uint64 `json:"revision"`
	Error    string `json:"error"`
}

// JobResultsEnvelope wraps domain results and provenance data for persistence.
type JobResultsEnvelope struct {
	ApplyRetryFailures map[string]ApplyRetryFailure           `json:"apply_retry_failures,omitempty"`
	Domain             map[string]*resultstore.MovieResult    `json:"domain"`
	Provenance         map[string]*resultstore.ProvenanceData `json:"provenance,omitempty"`
	CurrentPhase       string                                 `json:"current_phase,omitempty"`
	ApplyGeneration    uint64                                 `json:"apply_generation,omitempty"`
}

// Snapshot holds only fields representable in models.Job (the DB row).
type Snapshot struct {
	ApplyRetryFailures    map[string]ApplyRetryFailure
	ID                    string
	PruneVersion          uint64
	EnvelopeGeneration    uint64
	Status                models.JobStatus
	TotalFiles            int
	Completed             int
	Failed                int
	Progress              float64
	Files                 []string
	Results               map[string]*resultstore.MovieResult
	Provenance            map[string]*resultstore.ProvenanceData
	Excluded              map[string]bool
	FileMatchInfo         map[string]models.FileMatchInfo
	Destination           string
	TempDir               string
	ProfileID             string
	OperationModeOverride operationmode.OperationMode
	ApplyPlan             *applyplan.Plan
	StartedAt             time.Time
	CompletedAt           *time.Time
	OrganizedAt           *time.Time
	RevertedAt            *time.Time
	Update                bool
	CurrentPhase          string
	ApplyGeneration       uint64
}

// MarshalFn is swappable for testing.
var MarshalFn = json.Marshal

func marshalJobColumn(v any, label, jobID string) (string, error) {
	b, err := MarshalFn(v)
	if err != nil {
		return "", fmt.Errorf("failed to marshal %s for job %s: %w", label, jobID, err)
	}
	return string(b), nil
}

func unmarshalJobColumn[T any](raw, label, jobID string, dst *T, errs *[]error) {
	if raw == "" {
		return
	}
	var v T
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		*errs = append(*errs, fmt.Errorf("failed to parse %s for job %s: %w", label, jobID, err))
		return
	}
	*dst = v
}

// Encode takes an immutable Snapshot value and produces a *models.Job with all JSON text columns (Files, Results, Excluded, FileMatchInfo) filled by marshaling the corresponding snapshot fields.
func Encode(snapshot Snapshot) (*models.Job, error) {
	filesJSON, err := marshalJobColumn(snapshot.Files, "files", snapshot.ID)
	if err != nil {
		return nil, err
	}
	envelope := JobResultsEnvelope{
		ApplyRetryFailures: snapshot.ApplyRetryFailures,
		Domain:             snapshot.Results,
		Provenance:         snapshot.Provenance,
		CurrentPhase:       snapshot.CurrentPhase,
		ApplyGeneration:    snapshot.ApplyGeneration,
	}
	resultsJSON, err := marshalJobColumn(envelope, "results", snapshot.ID)
	if err != nil {
		return nil, err
	}
	excludedJSON, err := marshalJobColumn(snapshot.Excluded, "excluded", snapshot.ID)
	if err != nil {
		return nil, err
	}
	fileMatchInfoJSON, err := marshalJobColumn(snapshot.FileMatchInfo, "file match info", snapshot.ID)
	if err != nil {
		return nil, err
	}

	var applyPlanJSON *string
	if snapshot.ApplyPlan != nil {
		normalized, normalizeErr := applyplan.Normalize(snapshot.ApplyPlan)
		if normalizeErr != nil {
			return nil, fmt.Errorf("invalid apply plan for job %s: %w", snapshot.ID, normalizeErr)
		}
		encoded, marshalErr := marshalJobColumn(normalized, "apply plan", snapshot.ID)
		if marshalErr != nil {
			return nil, marshalErr
		}
		applyPlanJSON = &encoded
	}

	return &models.Job{
		ID:                    snapshot.ID,
		PruneVersion:          snapshot.PruneVersion,
		EnvelopeGeneration:    snapshot.EnvelopeGeneration,
		Status:                snapshot.Status,
		TotalFiles:            snapshot.TotalFiles,
		Completed:             snapshot.Completed,
		Failed:                snapshot.Failed,
		Progress:              snapshot.Progress,
		Destination:           snapshot.Destination,
		TempDir:               snapshot.TempDir,
		ProfileID:             snapshot.ProfileID,
		OperationModeOverride: snapshot.OperationModeOverride,
		ApplyPlan:             applyPlanJSON,
		Files:                 filesJSON,
		Results:               resultsJSON,
		Excluded:              excludedJSON,
		FileMatchInfo:         fileMatchInfoJSON,
		StartedAt:             snapshot.StartedAt,
		CompletedAt:           snapshot.CompletedAt,
		OrganizedAt:           snapshot.OrganizedAt,
		RevertedAt:            snapshot.RevertedAt,
		Update:                snapshot.Update,
	}, nil
}

// Decode takes a database row and produces a Snapshot value by unmarshaling the JSON text columns.
func Decode(dbJob *models.Job) (Snapshot, []error) {
	var errs []error

	snapshot := Snapshot{
		ID:                    dbJob.ID,
		PruneVersion:          dbJob.PruneVersion,
		EnvelopeGeneration:    dbJob.EnvelopeGeneration,
		Status:                dbJob.Status,
		TotalFiles:            dbJob.TotalFiles,
		Completed:             dbJob.Completed,
		Failed:                dbJob.Failed,
		Progress:              dbJob.Progress,
		Destination:           dbJob.Destination,
		TempDir:               dbJob.TempDir,
		ProfileID:             dbJob.ProfileID,
		OperationModeOverride: dbJob.OperationModeOverride,
		StartedAt:             dbJob.StartedAt,
		CompletedAt:           dbJob.CompletedAt,
		OrganizedAt:           dbJob.OrganizedAt,
		RevertedAt:            dbJob.RevertedAt,
		Update:                dbJob.Update,
		ApplyPlan:             nil,
		Files:                 []string{},
		Results:               make(map[string]*resultstore.MovieResult),
		Provenance:            make(map[string]*resultstore.ProvenanceData),
		Excluded:              make(map[string]bool),
		FileMatchInfo:         make(map[string]models.FileMatchInfo),
	}

	if dbJob.ApplyPlan != nil && *dbJob.ApplyPlan != "" {
		var plan applyplan.Plan
		if err := json.Unmarshal([]byte(*dbJob.ApplyPlan), &plan); err != nil {
			errs = append(errs, fmt.Errorf("failed to parse apply plan for job %s: %w", dbJob.ID, err))
		} else if normalized, err := applyplan.Normalize(&plan); err != nil {
			errs = append(errs, fmt.Errorf("invalid apply plan for job %s: %w", dbJob.ID, err))
		} else {
			snapshot.ApplyPlan = normalized
		}
	}

	unmarshalJobColumn(dbJob.Files, "files", dbJob.ID, &snapshot.Files, &errs)

	if dbJob.Results != "" {
		parsed, err := ParseResultsJSON([]byte(dbJob.Results))
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse results for job %s: %w", dbJob.ID, err))
		} else {
			snapshot.ApplyRetryFailures = parsed.ApplyRetryFailures
			snapshot.Results = parsed.Results
			snapshot.Provenance = parsed.Provenance
			snapshot.CurrentPhase = parsed.CurrentPhase
			snapshot.ApplyGeneration = parsed.ApplyGeneration
		}
	}

	unmarshalJobColumn(dbJob.Excluded, "excluded", dbJob.ID, &snapshot.Excluded, &errs)
	unmarshalJobColumn(dbJob.FileMatchInfo, "file match info", dbJob.ID, &snapshot.FileMatchInfo, &errs)

	return snapshot, errs
}
