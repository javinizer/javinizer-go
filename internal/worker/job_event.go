package worker

import (
	"sync"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
)

// JobEventPhase identifies which phase of a batch job emitted an event.
type JobEventPhase string

// JobEventPhase values naming the phases of batch job execution.
const (
	JobEventPhaseScrape JobEventPhase = "scrape"
	jobEventPhaseApply  JobEventPhase = "apply"
)

// JobEventStep identifies which step within a phase emitted an event.
type JobEventStep string

// JobEventStep values naming the individual steps within a job phase.
const (
	StepQueued   JobEventStep = "queued"
	StepScrape   JobEventStep = "scrape"
	stepOrganize JobEventStep = "organize"
	stepDownload JobEventStep = "download"
	stepNFO      JobEventStep = "nfo"
	StepApply    JobEventStep = "apply"
	StepComplete JobEventStep = "complete"
	StepFailed   JobEventStep = "failed"
)

// JobEvent represents a progress event emitted during batch job execution.
type JobEvent struct {
	JobID     models.JobID  `json:"job_id"`
	MovieID   string        `json:"movie_id"`
	Phase     JobEventPhase `json:"phase"`
	Step      JobEventStep  `json:"step"`
	Progress  float64       `json:"progress"`
	Message   string        `json:"message"`
	Timestamp time.Time     `json:"timestamp"`
}

// JobEventSubscriber provides access to a stream of JobEvents.
type JobEventSubscriber interface {
	Events() <-chan JobEvent
	Close()
}

type jobEventBroadcaster struct {
	mu          sync.Mutex
	subscribers []chan JobEvent
	closed      bool
}

func newJobEventBroadcaster() *jobEventBroadcaster {
	return &jobEventBroadcaster{}
}

func (b *jobEventBroadcaster) Subscribe() JobEventSubscriber {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.closed {
		ch := make(chan JobEvent)
		close(ch)
		return &channelSubscriber{ch: ch, closed: true}
	}

	ch := make(chan JobEvent, 64)
	b.subscribers = append(b.subscribers, ch)
	return &channelSubscriber{ch: ch, broadcaster: b}
}

func (b *jobEventBroadcaster) Send(event JobEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.closed {
		return
	}

	for _, ch := range b.subscribers {
		select {
		case ch <- event:
		default:
			replaceOldestJobEvent(ch, event)
		}
	}
}

func replaceOldestJobEvent(ch chan JobEvent, event JobEvent) {
	select {
	case <-ch:
	default:
	}
	ch <- event
}

func (b *jobEventBroadcaster) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.closed {
		return
	}
	b.closed = true

	for _, ch := range b.subscribers {
		close(ch)
	}
	b.subscribers = nil
}

func (b *jobEventBroadcaster) unsubscribe(ch chan JobEvent) bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.closed {
		return false
	}

	for i, subCh := range b.subscribers {
		if subCh == ch {
			b.subscribers = append(b.subscribers[:i], b.subscribers[i+1:]...)
			return true
		}
	}
	return false
}

type channelSubscriber struct {
	ch          chan JobEvent
	broadcaster *jobEventBroadcaster
	closed      bool
	mu          sync.Mutex
}

func (s *channelSubscriber) Events() <-chan JobEvent {
	return s.ch
}

func (s *channelSubscriber) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	if s.broadcaster != nil {
		if s.broadcaster.unsubscribe(s.ch) {
			close(s.ch)
		}
	}
}
