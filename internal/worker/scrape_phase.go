package worker

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/panicutil"
	"github.com/javinizer/javinizer-go/internal/progress"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/fanout"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// ScrapePhase runs the batch scrape step across a set of files.
type ScrapePhase struct{}

// NewScrapePhase returns the default ScrapePhase runner.
func NewScrapePhase() *ScrapePhase {
	return &ScrapePhase{}
}

type scrapeFileOutcome struct {
	FilePath      string
	MovieID       string
	Success       bool
	Failed        bool
	Panic         bool
	Cancelled     bool
	WithheldMovie bool
	PanicMsg      string
	ErrorMsg      string
	Result        *scrape.ScrapeResult
	Meta          *workflow.OrchestrationMeta
}

// Run executes the scrape phase: setup errgroup → iterate files → dispatch scrapeFile → collect outcomes → track results → mark lifecycle.
func (p *ScrapePhase) Run(ctx context.Context, inputs scrapePhaseInputs, files []string, cfg ScrapePhaseConfig) {
	defer func() {
		if r := recover(); r != nil {
			panicErr := panicutil.FormatRecover(r)
			logging.Errorf("BatchJob.StartScrape %s %v", inputs.JobID.String(), panicErr)
			inputs.Lifecycle.MarkFailed()
		}
		if !inputs.KeepBroadcasterOpen {
			inputs.Broadcaster.Close()
		}
		if inputs.persister != nil {
			if err := inputs.persister.Persist(); err != nil {
				logging.Warnf("[Scrape] envelope persist failed: %v", err)
			}
		}
	}()

	outcomes := fanout.BoundedFanOut(ctx, inputs.Concurrency.MaxWorkers, files,
		func(egCtx context.Context, filePath string) scrapeFileOutcome {
			fmi := inputs.FileMatchInfo[filePath]
			cmd, origin := buildScrapeCmd(filePath, fmi, inputs, cfg)
			outcome := scrapeFile(egCtx, filePath, fmi, cmd, origin, inputs, cfg)
			if outcome.Success && cfg.OnFileScraped != nil {
				cfg.OnFileScraped(filePath, outcome.MovieID, fmt.Sprintf("Scraped %s successfully", outcome.MovieID))
			} else if outcome.Failed && cfg.OnFileScrapeFailed != nil {
				cfg.OnFileScrapeFailed(filePath, outcome.MovieID, outcome.ErrorMsg)
			}
			return outcome
		},
	)

	if err := ctx.Err(); err != nil {
		skipped := cancelUnpersistedOutcomes(inputs, outcomes, err)
		trackScrapeResults(inputs, outcomes, skipped)
		inputs.Lifecycle.MarkCancelled()
		return
	}

	var recorded map[string]bool
	if inputs.MovieRepo != nil {
		recorded = persistScrapeOutcomePool(ctx, outcomes, inputs, cfg.OnFileScrapeFailed)
	}

	if err := ctx.Err(); err != nil {
		trackScrapeResults(inputs, outcomes, recorded)
		inputs.Lifecycle.MarkCancelled()
		return
	}

	trackScrapeResults(inputs, outcomes, recorded)

	inputs.Lifecycle.MarkCompleted()
}

type scrapeIDOrigin uint8

const (
	scrapeIDExplicit scrapeIDOrigin = iota
	scrapeIDMatched
	scrapeIDFilename
)

var bareScrapeID = regexp.MustCompile(`^[a-zA-Z0-9]+(?:[-_][a-zA-Z0-9]+)*$`)

func isManualURLInput(raw string) bool {
	lower := strings.ToLower(raw)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func buildScrapeCmd(
	filePath string,
	fmi models.FileMatchInfo,
	inputs scrapePhaseInputs,
	cfg ScrapePhaseConfig,
) (scrape.ScrapeCmd, scrapeIDOrigin) {
	var movieID string
	var rawInput string
	var manualURL bool
	origin := scrapeIDExplicit
	if raw, ok := cfg.RawInputOverride[filePath]; ok && strings.TrimSpace(raw) != "" {
		movieID, rawInput, manualURL = resolveManualInput(raw)
	}
	if movieID == "" {
		if override, ok := cfg.MovieIDOverride[filePath]; ok {
			movieID = override
		} else if fmi.MovieID != "" {
			movieID = fmi.MovieID
			origin = scrapeIDMatched
		} else {
			if inputs.Matcher != nil {
				movieID = inputs.Matcher.MatchString(filepath.Base(filePath))
			}
			if movieID == "" {
				origin = scrapeIDFilename
				movieID = filepath.Base(filePath)
				ext := filepath.Ext(movieID)
				if ext != "" {
					movieID = movieID[:len(movieID)-len(ext)]
				}
			} else {
				origin = scrapeIDMatched
			}
		}
	}

	scrapersToUse := resolveScraperSelection(cfg.SelectedScrapers, cfg.PriorityOverride, manualURL)

	return scrape.ScrapeCmd{
		MovieID:          movieID,
		RawInput:         rawInput,
		ForceRefresh:     cfg.Force,
		SelectedScrapers: scrapersToUse,
		PriorityOverride: cfg.PriorityOverride,
		SkipPersist:      inputs.MovieRepo != nil,
	}, origin
}

func interpretScrapeResult(
	filePath string,
	fmi models.FileMatchInfo,
	cmd scrape.ScrapeCmd,
	startTime time.Time,
	taskCtx context.Context,
	inputs scrapePhaseInputs,
	result *scrape.ScrapeResult,
	meta *workflow.OrchestrationMeta,
	err error,
	preserveMovieID bool,
) (outcome scrapeFileOutcome) {
	outcome = scrapeFileOutcome{
		FilePath: filePath,
		MovieID:  cmd.MovieID,
	}

	now := time.Now()

	if err != nil {
		fileStatus := models.JobStatusFailed
		if errors.Is(err, context.Canceled) {
			fileStatus = models.JobStatusCancelled
			outcome.Cancelled = true
		}
		errMsg, errorCode, errorScrapers := classifyFileScrapeError(err)
		inputs.Updater.UpdateFileResult(filePath, &resultstore.MovieResult{
			FileMatchInfo: fmi,
			Status:        fileStatus,
			Error:         errMsg,
			ErrorCode:     errorCode,
			ErrorScrapers: errorScrapers,
			StartedAt:     startTime,
			EndedAt:       &now,
		})
		inputs.Broadcaster.Send(JobEvent{
			JobID:     inputs.JobID,
			MovieID:   cmd.MovieID,
			Phase:     JobEventPhaseScrape,
			Step:      StepFailed,
			Message:   fmt.Sprintf("Scrape failed: %s", errMsg),
			Timestamp: time.Now(),
		})
		outcome.Failed = true
		outcome.ErrorMsg = errMsg
		return
	}
	if result == nil || result.Movie == nil {
		failure := classifyNoResultFailure(result, "no result")
		errorMsg := failure.Message
		errorCode := string(failure.Kind)
		errorScrapers := failure.Scrapers
		inputs.Updater.UpdateFileResult(filePath, &resultstore.MovieResult{
			FileMatchInfo: fmi,
			Status:        models.JobStatusFailed,
			Error:         errorMsg,
			ErrorCode:     errorCode,
			ErrorScrapers: errorScrapers,
			StartedAt:     startTime,
			EndedAt:       &now,
		})
		inputs.Broadcaster.Send(JobEvent{
			JobID:     inputs.JobID,
			MovieID:   cmd.MovieID,
			Phase:     JobEventPhaseScrape,
			Step:      StepFailed,
			Message:   fmt.Sprintf("Scrape produced no result: %s", errorMsg),
			Timestamp: time.Now(),
		})
		outcome.Failed = true
		outcome.ErrorMsg = errorMsg
		return outcome
	}

	fileResult, prov := scrapeResultToMovieResult(fmi, result, meta, preserveMovieID)
	fileResult.StartedAt = startTime

	if inputs.PosterGen != nil && fileResult.Movie != nil {
		posterErr := inputs.PosterGen.GeneratePoster(taskCtx, inputs.JobID.String(), fileResult.Movie)
		if posterErr != nil {
			s := posterErr.Error()
			fileResult.PosterError = &s
		}
		fileResult.PosterGenerated = true
	}

	if prov != nil && prov.OfflineEvidence != nil && taskCtx.Err() != nil {
		return interpretScrapeResult(filePath, fmi, cmd, startTime, taskCtx, inputs, nil, nil, taskCtx.Err(), preserveMovieID)
	}

	if fileResult.Movie != nil {
		establishScrapedBaseline(fileResult.Movie, fileResult.Movie)
	}

	if cmd.SkipPersist && cmd.ForceRefresh {
		fileResult.Movie = nil
		outcome.WithheldMovie = true
	}
	if cmd.SkipPersist && prov != nil && prov.OfflineEvidence != nil {
		prov = prov.Clone()
		prov.OfflineEvidence = nil
	}
	publishInitialScrapeResult(inputs.Updater, filePath, fileResult, prov)

	inputs.Broadcaster.Send(JobEvent{
		JobID:     inputs.JobID,
		MovieID:   result.Movie.ID,
		Phase:     JobEventPhaseScrape,
		Step:      StepComplete,
		Progress:  1.0,
		Message:   fmt.Sprintf("Scraped %s successfully", result.Movie.ID),
		Timestamp: *fileResult.EndedAt,
	})
	outcome.Success = true
	outcome.Result = result
	outcome.Meta = meta
	return outcome
}

func scrapeFile(
	egCtx context.Context,
	filePath string,
	fmi models.FileMatchInfo,
	cmd scrape.ScrapeCmd,
	origin scrapeIDOrigin,
	inputs scrapePhaseInputs,
	cfg ScrapePhaseConfig,
) (outcome scrapeFileOutcome) {
	outcome = scrapeFileOutcome{
		FilePath: filePath,
		MovieID:  cmd.MovieID,
	}

	movieIDFromMatcher := origin == scrapeIDMatched || fmi.MovieID != ""
	if fmi.MovieID == "" && cmd.MovieID != "" {
		fmi.MovieID = cmd.MovieID
	}

	fmi = backfillFileMatchInfo(fmi, filePath)

	taskCtx := egCtx
	if inputs.Concurrency.WorkerTimeout > 0 {
		var taskCancel context.CancelFunc
		taskCtx, taskCancel = context.WithTimeout(egCtx, inputs.Concurrency.WorkerTimeout)
		defer taskCancel()
	}

	startTime := time.Now()

	rc := recoveryContext{
		filePath:  filePath,
		fmi:       fmi,
		updater:   inputs.Updater,
		broadcast: broadcastFailure(inputs.Broadcaster, inputs.JobID, cmd.MovieID, JobEventPhaseScrape, "Scrape"),
		startTime: startTime,
	}
	defer withFileRecovery(rc, &outcome)()

	inputs.Updater.UpdateFileResult(filePath, &resultstore.MovieResult{
		ResultID:      uuid.NewString(),
		FileMatchInfo: fmi,
		Status:        models.JobStatusRunning,
		StartedAt:     startTime,
	})

	if origin == scrapeIDFilename && cmd.MovieID != "" && !bareScrapeID.MatchString(cmd.MovieID) {
		return interpretScrapeResult(filePath, fmi, cmd, startTime, taskCtx, inputs, nil, nil, errors.New("could not identify movie from filename; enter a manual ID or URL"), false)
	}

	reporter := makeProgressReporter(inputs.Broadcaster, inputs.JobID, cmd.MovieID, JobEventPhaseScrape)
	if cfg.OnScrapeStepProgress != nil {
		wsHook := cfg.OnScrapeStepProgress
		base := reporter
		reporter = progress.ReporterFunc(func(step progress.ProgressStep, pct float64, msg string) {
			base.Report(step, pct, msg)
			wsHook(filePath, string(step), pct, msg)
		})
	}
	result, meta, err := executeSingleScrape(taskCtx, inputs.WF, filePath, cmd, inputs.Concurrency.WorkerTimeout, reporter, false)
	return interpretScrapeResult(filePath, fmi, cmd, startTime, taskCtx, inputs, result, meta, err, movieIDFromMatcher)
}

func trackScrapeResults(inputs scrapePhaseInputs, outcomes []scrapeFileOutcome, recordedSuccesses map[string]bool) {
	for _, o := range outcomes {
		if o.Cancelled {
			continue
		}
		if o.Success && !recordedSuccesses[o.FilePath] {
			auditScrapeSuccess(inputs, o)
			continue
		}
		if o.Panic || o.Failed {
			auditScrapeFailure(inputs, o)
		}
	}
}

func persistScrapeOutcomePool(ctx context.Context, outcomes []scrapeFileOutcome, inputs scrapePhaseInputs, onFileFailed func(filePath, movieID, errMsg string)) map[string]bool {
	recorded := make(map[string]bool)
	var recordedMu sync.Mutex
	work := make(chan scrapeFileOutcome, len(outcomes))
	for _, o := range outcomes {
		work <- o
	}
	close(work)

	const persistPoolSize = 2
	var wg sync.WaitGroup
	for i := 0; i < persistPoolSize; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					logging.Errorf("persist worker panic recovered: %v", r)
				}
			}()
			for k, v := range persistScrapeOutcomes(ctx, work, inputs, onFileFailed) {
				recordedMu.Lock()
				recorded[k] = v
				recordedMu.Unlock()
			}
		}()
	}
	wg.Wait()
	return recorded
}

func persistScrapeOutcomes(ctx context.Context, ch <-chan scrapeFileOutcome, inputs scrapePhaseInputs, onFileFailed func(filePath, movieID, errMsg string)) map[string]bool {
	recorded := make(map[string]bool)
	for o := range ch {
		if !o.Success || o.Result == nil || o.Result.Movie == nil || inputs.MovieRepo == nil {
			continue
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					logging.Errorf("persistScrapeOutcome panic recovered: %v", r)
					recorded[o.FilePath] = true
					_ = inputs.Updater.AtomicUpdateFileResult(o.FilePath, func(current *resultstore.MovieResult) (*resultstore.MovieResult, error) {
						current.RecoveryWarning = ""
						current.Status = models.JobStatusFailed
						current.Error = fmt.Sprintf("persist panic: %v", r)
						return current, nil
					})
					if onFileFailed != nil {
						onFileFailed(o.FilePath, o.MovieID, fmt.Sprintf("persist panic: %v", r))
					}
					auditCtx, auditCancel := historyAuditContext()
					defer auditCancel()
					recordHistory(auditCtx, inputs.HistoryRepo, models.History{
						MovieID:      o.MovieID,
						BatchJobID:   jobIDPtr(inputs.JobID),
						Operation:    models.HistoryOpScrape,
						OriginalPath: o.FilePath,
						Status:       models.HistoryStatusFailed,
						ErrorMessage: fmt.Sprintf("persist panic: %v", r),
					})
				}
			}()
			if persistScrapeOutcome(ctx, o, inputs, onFileFailed) {
				recorded[o.FilePath] = true
			}
		}()
	}
	return recorded
}

func persistScrapeOutcome(ctx context.Context, o scrapeFileOutcome, inputs scrapePhaseInputs, onFileFailed func(filePath, movieID, errMsg string)) (handled bool) {
	if requiresPersistBeforeExpose(o) && ctx.Err() != nil {
		markUnpersistedEvidenceCancelled(inputs.Updater, o.FilePath, ctx.Err())
		return true
	}
	cloned := o.Result.Movie.Clone()
	var genreTrans []models.GenreTranslationData
	var actressTrans []models.ActressTranslationData
	if o.Result != nil && o.Result.TranslationOutput != nil {
		genreTrans = o.Result.TranslationOutput.GenreTranslations
		actressTrans = o.Result.TranslationOutput.ActressTranslations
	}
	var render database.DisplayTitleRenderer
	if o.Meta != nil {
		render = o.Meta.RenderDisplayTitle
	}
	saved, err := database.UpsertWithDisplayTitle(ctx, inputs.MovieRepo, cloned, genreTrans, actressTrans, render)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			if requiresPersistBeforeExpose(o) {
				markUnpersistedEvidenceCancelled(inputs.Updater, o.FilePath, err)
				return true
			}
			return false
		}
		logging.Warnf("[scrape-phase] Failed to persist %s: %v", o.MovieID, err)
		_ = inputs.Updater.AtomicUpdateFileResult(o.FilePath, func(current *resultstore.MovieResult) (*resultstore.MovieResult, error) {
			current.RecoveryWarning = ""
			current.Status = models.JobStatusFailed
			current.Error = fmt.Sprintf("persist failed: %v", err)
			return current, nil
		})
		inputs.Broadcaster.Send(JobEvent{
			JobID:     inputs.JobID,
			MovieID:   o.MovieID,
			Phase:     JobEventPhaseScrape,
			Step:      StepFailed,
			Message:   fmt.Sprintf("Scrape persist failed: %v", err),
			Timestamp: time.Now(),
		})
		if onFileFailed != nil {
			onFileFailed(o.FilePath, o.MovieID, fmt.Sprintf("persist failed: %v", err))
		}
		recordAuditCtx, recordAuditCancel := historyAuditContext()
		defer recordAuditCancel()
		recordHistory(recordAuditCtx, inputs.HistoryRepo, models.History{
			MovieID:      o.MovieID,
			BatchJobID:   jobIDPtr(inputs.JobID),
			Operation:    models.HistoryOpScrape,
			OriginalPath: o.FilePath,
			Status:       models.HistoryStatusFailed,
			ErrorMessage: fmt.Sprintf("persist failed: %v", err),
		})
		return true
	}
	if o.Result.OfflineEvidence != nil {
		if ctx.Err() != nil {
			markUnpersistedEvidenceCancelled(inputs.Updater, o.FilePath, ctx.Err())
			return true
		}
		err := inputs.Updater.AtomicUpdateFileResultWithProvenance(o.FilePath, func(current *resultstore.MovieResult, prov *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			current.Persisted = true
			if saved != nil {
				current.Movie = saved.Clone()
			}
			if prov == nil {
				prov = &resultstore.ProvenanceData{}
			}
			prov.OfflineEvidence = o.Result.OfflineEvidence.Clone()
			return current, prov, nil
		})
		if ctx.Err() != nil && err != nil {
			markUnpersistedEvidenceCancelled(inputs.Updater, o.FilePath, ctx.Err())
			return true
		}
		if err != nil {
			_ = inputs.Updater.AtomicUpdateFileResult(o.FilePath, func(current *resultstore.MovieResult) (*resultstore.MovieResult, error) {
				current.Persisted = true
				if saved != nil {
					current.Movie = saved.Clone()
				}
				return current, nil
			})
		}
	} else {
		_ = inputs.Updater.AtomicUpdateFileResult(o.FilePath, func(current *resultstore.MovieResult) (*resultstore.MovieResult, error) {
			current.Persisted = true
			if saved != nil {
				current.Movie = saved.Clone()
			}
			return current, nil
		})
	}
	movieID := o.MovieID
	if saved != nil {
		movieID = saved.ID
	}
	recordAuditCtx, recordAuditCancel := historyAuditContext()
	defer recordAuditCancel()
	recordHistory(recordAuditCtx, inputs.HistoryRepo, models.History{
		MovieID:      movieID,
		BatchJobID:   jobIDPtr(inputs.JobID),
		Operation:    models.HistoryOpScrape,
		OriginalPath: o.FilePath,
		Status:       models.HistoryStatusSuccess,
	})
	return true
}

func requiresPersistBeforeExpose(o scrapeFileOutcome) bool {
	return o.WithheldMovie || (o.Result != nil && o.Result.OfflineEvidence != nil)
}

func cancelUnpersistedOutcomes(inputs scrapePhaseInputs, outcomes []scrapeFileOutcome, cause error) map[string]bool {
	var skipped map[string]bool
	for _, o := range outcomes {
		if !o.Success || !requiresPersistBeforeExpose(o) {
			continue
		}
		markUnpersistedEvidenceCancelled(inputs.Updater, o.FilePath, cause)
		if skipped == nil {
			skipped = make(map[string]bool)
		}
		skipped[o.FilePath] = true
	}
	return skipped
}

func classifyFileScrapeError(err error) (errMsg, errorCode string, errorScrapers []string) {
	if err == nil {
		return "", string(models.ScraperErrorKindUnknown), nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return scrapeTimeoutMessage, string(models.ScraperErrorKindUnavailable), nil
	}
	if errors.Is(err, context.Canceled) {
		return "scrape canceled", string(models.ScraperErrorKindUnavailable), nil
	}
	if se, ok := models.AsScraperError(err); ok {
		code := string(se.Kind)
		if code == "" {
			code = string(models.ScraperErrorKindUnknown)
		}
		msg := se.Message
		if strings.TrimSpace(msg) == "" {
			msg = err.Error()
		}
		if name := strings.TrimSpace(se.Scraper); name != "" {
			errorScrapers = []string{name}
		}
		return msg, code, errorScrapers
	}
	return err.Error(), string(models.ScraperErrorKindUnknown), nil
}
