package eventlog

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

// EventEmitter allows any code path to emit typed structured events that are persisted to the events table.
type EventEmitter interface {
	EmitScraperEvent(ctx context.Context, source, message string, severity models.EventSeverity, eventCtx map[string]any) error

	EmitOrganizeEvent(ctx context.Context, source, message string, severity models.EventSeverity, eventCtx map[string]any) error

	EmitSystemEvent(ctx context.Context, source, message string, severity models.EventSeverity, eventCtx map[string]any) error

	Stats() (emitted, failed int64)
}

type eventEmitter struct {
	repo      database.EventRepositoryInterface
	emitCount atomic.Int64
	failCount atomic.Int64
}

// NewEmitter creates a new EventEmitter that persists events through the given repository.
func NewEmitter(repo database.EventRepositoryInterface) EventEmitter {
	return &eventEmitter{repo: repo}
}

func (e *eventEmitter) EmitScraperEvent(ctx context.Context, source, message string, severity models.EventSeverity, eventCtx map[string]any) error {
	return e.emit(ctx, models.EventCategoryScraper, source, message, severity, eventCtx)
}

func (e *eventEmitter) EmitOrganizeEvent(ctx context.Context, source, message string, severity models.EventSeverity, eventCtx map[string]any) error {
	return e.emit(ctx, models.EventCategoryOrganize, source, message, severity, eventCtx)
}

func (e *eventEmitter) EmitSystemEvent(ctx context.Context, source, message string, severity models.EventSeverity, eventCtx map[string]any) error {
	return e.emit(ctx, models.EventCategorySystem, source, message, severity, eventCtx)
}

func (e *eventEmitter) emit(ctx context.Context, eventType models.EventCategory, source, message string, severity models.EventSeverity, eventCtx map[string]any) error {
	if e.repo == nil {
		e.failCount.Add(1)
		return fmt.Errorf("event emitter: repository is nil, cannot persist event")
	}

	if ctx.Err() != nil {
		e.failCount.Add(1)
		return fmt.Errorf("event emitter: caller context cancelled: %w", ctx.Err())
	}

	emitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	contextJSON := ""
	if eventCtx != nil {
		bytes, err := json.Marshal(eventCtx)
		if err != nil {
			e.failCount.Add(1)
			logging.Debugf("[eventlog] Failed to marshal context for %s event: %v", source, err)
			contextJSON = `{"error":"failed to marshal context"}`
		} else {
			contextJSON = string(bytes)
		}
	}

	event := &models.Event{
		EventType: eventType,
		Severity:  severity,
		Message:   message,
		Context:   contextJSON,
		Source:    source,
		CreatedAt: time.Now().UTC(),
	}

	if err := e.repo.Create(emitCtx, event); err != nil {
		e.failCount.Add(1)
		logging.Debugf("[eventlog] Failed to persist %s event from %s: %v", eventType, source, err)
		return err
	}

	e.emitCount.Add(1)
	return nil
}

func (e *eventEmitter) Stats() (emitted, failed int64) {
	return e.emitCount.Load(), e.failCount.Load()
}
