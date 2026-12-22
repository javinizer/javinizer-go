package worker

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/panicutil"
	"github.com/javinizer/javinizer-go/internal/progress"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type scrapeFailureInfo struct {
	Message  string
	Kind     models.ScraperErrorKind
	Scrapers []string
}

func resolveManualInput(raw string) (movieID, rawInput string, isURL bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", false
	}
	lower := strings.ToLower(trimmed)
	return scrape.RedactURLQuery(trimmed), trimmed, strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func resolveScraperSelection(selected, priorityOverride []string, manualURL bool) []string {
	if manualURL {
		return nil
	}
	scrapers := selected
	if len(scrapers) == 0 && len(priorityOverride) > 0 {
		scrapers = priorityOverride
	}
	if len(scrapers) == 0 {
		return nil
	}
	return scrapers
}

func backfillFileMatchInfo(fmi models.FileMatchInfo, filePath string) models.FileMatchInfo {
	if fmi.Path == "" {
		fmi.Path = filePath
	}
	if fmi.Name == "" {
		fmi.Name = filepath.Base(filePath)
	}
	if fmi.Extension == "" {
		fmi.Extension = filepath.Ext(filePath)
	}
	return fmi
}

func classifyNoResultFailure(result *scrape.ScrapeResult, fallbackMsg string) scrapeFailureInfo {
	info := scrapeFailureInfo{
		Message: fallbackMsg,
		Kind:    models.ScraperErrorKindUnknown,
	}
	if result == nil {
		return info
	}
	if strings.TrimSpace(result.Message) != "" {
		info.Message = result.Message
	}
	if result.FailureKind != "" {
		info.Kind = result.FailureKind
	}
	if len(result.FailureScrapers) > 0 {
		info.Scrapers = append([]string(nil), result.FailureScrapers...)
	}
	return info
}

func executeSingleScrape(
	ctx context.Context,
	wf workflow.WorkflowInterface,
	filePath string,
	cmd scrape.ScrapeCmd,
	workerTimeout time.Duration,
	reporter progress.ProgressReporter,
	recoverPanic bool,
) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	taskCtx := ctx
	if workerTimeout > 0 {
		var taskCancel context.CancelFunc
		taskCtx, taskCancel = context.WithTimeout(ctx, workerTimeout)
		defer taskCancel()
	}
	if reporter != nil {
		taskCtx = progress.WithReporter(taskCtx, reporter)
	}

	return func() (r *scrape.ScrapeResult, m *workflow.OrchestrationMeta, err error) {
		if recoverPanic {
			defer func() {
				if rec := recover(); rec != nil {
					panicErr := panicutil.FormatRecover(rec)
					logging.Errorf("ScrapeSingle %s %v", filePath, panicErr)
					err = panicErr
				}
			}()
		}
		result, meta, scrapeErr := wf.Scrape(taskCtx, cmd)
		if taskCtx.Err() != nil && scrapeErr == nil {
			if result == nil {
				result = &scrape.ScrapeResult{Status: scrape.StatusFailed, Message: scrapeTimeoutMessage}
			} else {
				result.Status = scrape.StatusFailed
				result.Message = scrapeTimeoutMessage
			}
			scrapeErr = taskCtx.Err()
		}
		return result, meta, scrapeErr
	}()
}
