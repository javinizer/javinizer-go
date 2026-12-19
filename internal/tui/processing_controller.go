package tui

import (
	"context"
	"fmt"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/panicutil"
)

type processingController struct {
	taskTracker *taskTracker
	sortSvc     SortService
	deps        processingControllerDeps
}

type processingControllerDeps struct {
	addLog       func(level, message string)
	browserState func() browserState
	setStartTime func(time.Time)
	loc          func(id string, template ...map[string]any) string
	plural       func(id string, count interface{}, template ...map[string]any) string
}

func newProcessingController(deps processingControllerDeps) processingController {
	return processingController{
		deps: deps,
	}
}

func (pc *processingController) setTaskTracker(tt *taskTracker) {
	pc.taskTracker = tt
}

func (pc *processingController) setSortService(svc SortService) {
	pc.sortSvc = svc
}

// StartProcessing begins processing selected files.
// The flow is: validate → expand selected files → delegate to sortSvc.ProcessFiles.
// ProcessFiles is non-blocking (it submits work via runner.Go internally),
// so a thin goroutine handles the blocking Wait() call.
func (pc *processingController) StartProcessing(ctx context.Context) error {
	if pc.sortSvc == nil {
		pc.deps.addLog("error", pc.deps.loc("TUISortServiceNotInitialized"))
		return fmt.Errorf("sort service not initialized")
	}

	if pc.taskTracker.isProcessing.Load() {
		pc.deps.addLog("warn", pc.deps.loc("TUILogAlreadyProcessing"))
		return nil
	}

	bs := pc.deps.browserState()
	selectedCount := bs.selectedCount()
	if selectedCount == 0 {
		pc.deps.addLog("warn", pc.deps.loc("TUILogNoFilesSelected"))
		return nil
	}

	pc.taskTracker.startProcessing(selectedCount)
	pc.deps.setStartTime(time.Now())

	// Expand directory selections into their child files (pure transformation)
	selectedItems := expandSelectedFiles(bs.files)

	pc.deps.addLog("info", pc.deps.plural("TUILogStartingProcessingFiles", len(selectedItems)))
	logging.Debugf("Selected %d items (including children of directories) out of %d files", len(selectedItems), len(bs.files))

	// ProcessFiles is non-blocking (submits via runner.Go), so call it directly.
	if err := pc.sortSvc.ProcessFiles(ctx, selectedItems, bs.matchResults, pc.sortSvc.LoadOptions()); err != nil {
		pc.deps.addLog("error", pc.deps.loc("TUILogProcessingError", map[string]any{"Error": err.Error()}))
		pc.taskTracker.finishProcessing()
		return err
	}
	pc.deps.addLog("info", pc.deps.loc("TUIAllTasksSubmitted"))

	// Wait blocks until all runner tasks complete; run in a goroutine
	// so it doesn't freeze the UI. finishProcessing fires when done.
	go func() {
		defer func() {
			if r := recover(); r != nil {
				panicErr := panicutil.FormatRecover(r)
				pc.deps.addLog("error", panicErr.Error())
				logging.Errorf("TUI processing wait %v", panicErr)
			}
			pc.taskTracker.finishProcessing()
		}()

		if err := pc.sortSvc.Wait(); err != nil {
			pc.deps.addLog("error", pc.deps.loc("TUILogSomeTasksFailed", map[string]any{"Error": err.Error()}))
		} else {
			pc.deps.addLog("info", pc.deps.loc("TUIAllTasksCompletedSuccessfully"))
		}
	}()

	return nil
}
