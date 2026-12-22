package tui

import "time"

// SortEventPhase identifies which phase of a sort operation emitted an event.
type SortEventPhase string

// SortEventPhase values are the phases a sort operation reports events for.
const (
	SortEventPhaseScrape SortEventPhase = "scrape"
	SortEventPhaseApply  SortEventPhase = "apply"
)

// SortEventStep identifies which step within a phase emitted an event.
type SortEventStep string

const (
	sortStepQueued   SortEventStep = "queued"
	sortStepScrape   SortEventStep = "scrape"
	sortStepApply    SortEventStep = "apply"
	sortStepComplete SortEventStep = "complete"
	sortStepFailed   SortEventStep = "failed"
)

// SortEvent represents a progress event emitted during a sort operation.
type SortEvent struct {
	JobID     string
	MovieID   string
	Phase     SortEventPhase
	Step      SortEventStep
	Progress  float64
	Message   string
	Code      string
	Args      map[string]any
	Timestamp time.Time
}

// SortEventSubscriber provides access to a stream of SortEvents.
type SortEventSubscriber interface {
	Events() <-chan SortEvent
	Close()
	Done() <-chan struct{}
}
