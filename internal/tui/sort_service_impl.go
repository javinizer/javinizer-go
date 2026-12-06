package tui

import (
	"context"
	"fmt"

	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// NewSortService creates a SortService backed by a processingCoordinator and
// returns the SortEvent channel for the Model to consume.
func NewSortService(
	runner backgroundRunner,
	factory worker.BatchJobFactoryInterface,
	registry scrape.ScraperInstanceResolver,
	processorCfg TUIProcessorConfig,
	destPath string,
	moveFiles bool,
) (SortService, <-chan SortEvent, error) {
	forwardCh := make(chan SortEvent, 64)

	processor, err := NewProcessingCoordinator(
		runner,
		forwardCh,
		factory,
		registry,
		processorCfg,
		destPath,
		moveFiles,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create processing coordinator: %w", err)
	}

	return processor, forwardCh, nil
}

func translateJobEvent(evt worker.JobEvent) SortEvent {
	phase := SortEventPhase(string(evt.Phase))
	step := SortEventStep(string(evt.Step))
	return SortEvent{
		JobID:     string(evt.JobID),
		MovieID:   evt.MovieID,
		Phase:     phase,
		Step:      step,
		Progress:  evt.Progress,
		Message:   evt.Message,
		Timestamp: evt.Timestamp,
		Code:      sortEventCode(phase, step),
		Args:      sortEventArgs(phase, step, evt.MovieID),
	}
}

func sortEventCode(phase SortEventPhase, step SortEventStep) string {
	if step != sortStepComplete {
		return ""
	}
	if phase == SortEventPhaseScrape {
		return "TUIScrapeSucceeded"
	}
	if phase == SortEventPhaseApply {
		return "TUIApplySucceeded"
	}
	return ""
}

func sortEventArgs(phase SortEventPhase, step SortEventStep, movieID string) map[string]any {
	if step != sortStepComplete {
		return nil
	}
	if phase == SortEventPhaseScrape || phase == SortEventPhaseApply {
		return map[string]any{"MovieID": movieID}
	}
	return nil
}

type workflowScanService struct {
	wf workflow.WorkflowInterface
}

// NewWorkflowScanService creates a ScanService backed by a workflow.WorkflowInterface.
func NewWorkflowScanService(wf workflow.WorkflowInterface) ScanService {
	return &workflowScanService{wf: wf}
}

// ScanAndMatch scans a directory for video files and matches JAV IDs.
func (s *workflowScanService) ScanAndMatch(ctx context.Context, directory string, recursive bool) (*ScanResult, error) {
	result, err := s.wf.ScanAndMatch(ctx, workflow.ScanAndMatchCmd{
		Directory: directory,
		Recursive: recursive,
	})
	if err != nil {
		return nil, err
	}
	return &ScanResult{
		Files:   result.Files,
		Skipped: result.Skipped,
	}, nil
}

type channelSortEventSubscriber struct {
	ch   <-chan SortEvent
	done chan struct{}
}

// NewChannelSortEventSubscriber creates a SortEventSubscriber from a receive-only channel.
func NewChannelSortEventSubscriber(ch <-chan SortEvent) SortEventSubscriber {
	return &channelSortEventSubscriber{ch: ch, done: make(chan struct{})}
}

func (s *channelSortEventSubscriber) Events() <-chan SortEvent { return s.ch }
func (s *channelSortEventSubscriber) Close() {
	select {
	case <-s.done:
	default:
		close(s.done)
	}
}
func (s *channelSortEventSubscriber) Done() <-chan struct{} { return s.done }

var _ SortService = (*processingCoordinator)(nil)
var _ ScanService = (*workflowScanService)(nil)
