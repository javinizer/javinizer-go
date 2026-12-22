package worker

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// RescrapePhase handles single-file rescrape operations.
type RescrapePhase interface {
	CompleteRescrape(inputs rescrapePhaseInputs, filePath string, result *resultstore.MovieResult, capturedRevision uint64, movieID string, oldMovieID string, prov *resultstore.ProvenanceData) (*RescrapeResult, error)
	Rescrape(ctx context.Context, inputs rescrapePhaseInputs, cmd RescrapeCmd) (*RescrapeResult, error)
}

type rescrapePhase struct{}

// NewRescrapePhase returns the default RescrapePhase implementation.
func NewRescrapePhase() RescrapePhase {
	return &rescrapePhase{}
}

func familySiblingRevisions(rm resultstore.Store, filePath, fallbackMovieID string) map[string]uint64 {
	if rm == nil {
		return nil
	}
	familyID := fallbackMovieID
	if cur, err := rm.GetMovieResult(filePath); err == nil && cur != nil && cur.FileMatchInfo.MovieID != "" {
		familyID = cur.FileMatchInfo.MovieID
	}
	if strings.TrimSpace(familyID) == "" {
		return nil
	}
	var siblings map[string]uint64
	for _, fp := range rm.FindFilePathsForMovieID(familyID) {
		if fp == filePath {
			continue
		}
		cur, err := rm.GetMovieResult(fp)
		if err != nil || cur == nil || cur.Movie == nil {
			continue
		}
		if siblings == nil {
			siblings = make(map[string]uint64)
		}
		siblings[fp] = cur.Revision
	}
	return siblings
}

func commitRescrapeFamily(rm resultstore.Store, filePath string, result *resultstore.MovieResult, rev uint64, siblings map[string]uint64, prov *resultstore.ProvenanceData, beforeCommit func()) error {
	if len(siblings) == 0 && beforeCommit == nil {
		return rm.CommitResultAndProvenance(filePath, result, rev, prov)
	}
	return rm.CommitFamilyAndProvenance(filePath, result, rev, siblings, prov, beforeCommit)
}

func (p *rescrapePhase) CompleteRescrape(inputs rescrapePhaseInputs, filePath string, result *resultstore.MovieResult, capturedRevision uint64, movieID string, oldMovieID string, prov *resultstore.ProvenanceData) (*RescrapeResult, error) {
	return p.completeRescrapeWithHook(inputs, filePath, result, capturedRevision, nil, movieID, oldMovieID, prov, nil)
}

func (p *rescrapePhase) completeRescrapeWithHook(inputs rescrapePhaseInputs, filePath string, result *resultstore.MovieResult, capturedRevision uint64, siblings map[string]uint64, movieID string, _ string, prov *resultstore.ProvenanceData, onAuthorizedCommit func()) (*RescrapeResult, error) {
	if inputs.ResultMap.IsGone() {
		return &RescrapeResult{Status: models.RescrapeStatusGone}, nil
	}

	currentMovieIDBeforeUpdate := inputs.ResultMap.GetCurrentMovieID(filePath)

	if info, ok := inputs.ResultMap.GetFileMatchInfo(filePath); ok {
		result.FileMatchInfo = info
	}

	revisions, commitErr := inputs.family().CommitRescrape(filePath, result, capturedRevision, siblings, prov, onAuthorizedCommit)
	if commitErr != nil {
		if strings.HasPrefix(commitErr.Error(), "conflict:") {
			return &RescrapeResult{Status: models.RescrapeStatusConflict}, nil
		}
		return nil, commitErr
	}

	var orphanedIDs []string
	if currentMovieIDBeforeUpdate != "" && currentMovieIDBeforeUpdate != movieID &&
		!inputs.ResultMap.OtherResultUsesMovieID(filePath, currentMovieIDBeforeUpdate) {
		orphanedIDs = append(orphanedIDs, currentMovieIDBeforeUpdate)
	}

	rescrapeResult := &RescrapeResult{OrphanedMovieIDs: orphanedIDs, Revisions: revisions, Status: models.RescrapeStatusSuccess}
	rv := result.Revision
	rescrapeResult.Revision = &rv
	auditRescrapeSuccess(inputs, movieID, filePath)
	return rescrapeResult, nil
}

type rescrapeLifecycle struct {
	inputs rescrapePhaseInputs
	lookup *resultstore.FileLookupResult
}

func anyResultUsesMovieID(acc resultstore.Store, movieID string) bool {
	if acc == nil || movieID == "" {
		return false
	}
	for _, r := range acc.SnapshotData().Results {
		if r == nil {
			continue
		}
		if r.Movie != nil && strings.EqualFold(strings.TrimSpace(r.Movie.ID), movieID) {
			return true
		}
		if strings.EqualFold(strings.TrimSpace(r.FileMatchInfo.MovieID), movieID) {
			return true
		}
	}
	return false
}

func withRescrapeStatus(lc rescrapeLifecycle, fn func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error)) (*RescrapeResult, error) {
	tx := newPosterTx(lc.inputs, lc.lookup)
	outcome, movieResult, err := fn(tx)
	cleanupMovie := func() *models.Movie {
		if movieResult != nil {
			return movieResult.Movie
		}
		return nil
	}
	if err != nil {
		var cfe *EditAdmissionConflictError
		if !errors.As(err, &cfe) {
			tx.Closeout(movieResult, cleanupMovie())
		}
		if lc.inputs.HistoryRepo != nil {
			movieID := lc.lookup.OldMovieID
			if movieResult != nil && movieResult.Movie != nil {
				movieID = movieResult.Movie.ID
			}
			auditRescrapeFailure(lc.inputs, movieID, lc.lookup.FilePath, err)
		}
		return nil, err
	}

	if outcome == nil {
		return nil, nil
	}
	switch outcome.Status {
	case models.RescrapeStatusGone, models.RescrapeStatusFailed:
		tx.Discard()
		CleanupMoviePosters(lc.inputs.Fs, lc.inputs.TempDir, lc.inputs.JobID, cleanupMovie())
	case models.RescrapeStatusConflict:
		tx.Closeout(movieResult, cleanupMovie())
		if lc.inputs.HistoryRepo != nil {
			movieID := lc.lookup.OldMovieID
			if movieResult != nil && movieResult.Movie != nil {
				movieID = movieResult.Movie.ID
			}
			errMsg := outcome.Error
			if errMsg == "" {
				errMsg = fmt.Sprintf("rescrape %s", outcome.Status)
			}
			auditRescrapeFailure(lc.inputs, movieID, lc.lookup.FilePath, errors.New(errMsg))
		}
		return outcome, nil
	}

	newMovieID := ""
	if movieResult != nil && movieResult.Movie != nil {
		newMovieID = movieResult.Movie.ID
	}
	if outcome.Status == models.RescrapeStatusSuccess {
		if teardown := tx.FinalizeSuccess(movieResult, cleanupMovie()); teardown != nil && lc.inputs.onPosterTeardown != nil {
			lc.inputs.onPosterTeardown(teardown)
		}
	} else if outcome.Status != models.RescrapeStatusGone && outcome.Status != models.RescrapeStatusFailed && outcome.Status != models.RescrapeStatusConflict {
		tx.RestoreBlind()
	}
	if len(outcome.OrphanedMovieIDs) > 0 {
		_ = lc.inputs.family().WithIDs(outcome.OrphanedMovieIDs, nil, false, func() error {
			stillOrphaned := make([]string, 0, len(outcome.OrphanedMovieIDs))
			var pdir string
			if lc.inputs.Fs != nil && lc.inputs.TempDir != "" {
				pdir = filepath.Join(lc.inputs.TempDir, "posters", lc.inputs.JobID.String())
			}
			for _, id := range outcome.OrphanedMovieIDs {
				if anyResultUsesMovieID(lc.inputs.ResultMap, id) {
					continue
				}
				if pdir != "" {
					if inFlight, perr := poster.HasParkedRescrapeConflict(lc.inputs.Fs, pdir, id); perr != nil {
						logging.Warnf("orphan sweep marker probe for %s failed (%v) — kept (undecidable)", id, perr)
						continue
					} else if inFlight {
						continue
					}
				}
				stillOrphaned = append(stillOrphaned, id)
			}
			CleanupPosterPaths(lc.inputs.Fs, OrphanedPosterPaths(stillOrphaned, newMovieID, lc.inputs.TempDir, lc.inputs.JobID, lc.inputs.FsCaseCache))
			return nil
		})
	}
	return outcome, nil
}

func replaceRescrapeResult(outcome *RescrapeResult, filePath string, movieResult *resultstore.MovieResult, prov *resultstore.ProvenanceData) {
	if prov != nil {
		outcome.Movie = movieResult.Movie
		prov = prov.Clone()
		outcome.OfflineEvidence = prov.OfflineEvidence
		outcome.FieldSources = prov.FieldSources
		outcome.ActressSources = prov.ActressSources
		outcome.ScraperResults = prov.ScraperResults
	} else {
		outcome.Movie = movieResult.Movie
	}
	outcome.FilePath = filePath
	if movieResult.TranslationWarning != nil {
		outcome.TranslationWarning = *movieResult.TranslationWarning
	}
	outcome.TranslationWarningCode = movieResult.TranslationWarningCode
}

func (p *rescrapePhase) Rescrape(ctx context.Context, inputs rescrapePhaseInputs, cmd RescrapeCmd) (*RescrapeResult, error) {
	var queryOverride string
	var rawInput string
	var manualURL bool

	if strings.TrimSpace(cmd.ManualSearchInput) != "" {
		queryOverride, rawInput, manualURL = resolveManualInput(cmd.ManualSearchInput)
	} else {
		queryOverride = cmd.MovieID
	}

	selectedScrapers := resolveScraperSelection(cmd.SelectedScrapers, nil, manualURL)

	scrapeCmd := scrape.ScrapeCmd{
		MovieID:          queryOverride,
		RawInput:         rawInput,
		ForceRefresh:     cmd.Force,
		SelectedScrapers: selectedScrapers,
	}

	var lookup *resultstore.FileLookupResult
	if cmd.FilePath != "" {
		var capturedRevision uint64
		var oldMovieID string
		if inputs.ResultMap != nil {
			capturedRevision = inputs.ResultMap.GetRevision(cmd.FilePath)
			currentMovieID := inputs.ResultMap.GetCurrentMovieID(cmd.FilePath)
			if currentMovieID != "" {
				oldMovieID = currentMovieID
			}
		}
		lookup = &resultstore.FileLookupResult{
			FilePath:         cmd.FilePath,
			OldMovieID:       oldMovieID,
			CapturedRevision: capturedRevision,
		}
	} else {
		var err error
		lookup, err = inputs.ResultMap.FindFileForMovieID(cmd.MovieID)
		if err != nil {
			return nil, err
		}
	}
	siblings := familySiblingRevisions(inputs.ResultMap, lookup.FilePath, lookup.OldMovieID)

	var prov *resultstore.ProvenanceData
	var movieResult *resultstore.MovieResult

	lc := rescrapeLifecycle{inputs: inputs, lookup: lookup}

	outcome, err := withRescrapeStatus(lc, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
		if inputs.WF == nil {
			return nil, nil, fmt.Errorf("job %s: cannot scrape — workflow not configured", inputs.JobID.String())
		}
		scrapeResult, meta, scrapeErr := executeSingleScrape(ctx, inputs.WF, lookup.FilePath, scrapeCmd, inputs.Concurrency.WorkerTimeout, nil, true)
		if scrapeErr != nil {
			return nil, nil, scrapeErr
		}
		if scrapeResult == nil {
			return &RescrapeResult{Status: models.RescrapeStatusFailed, Error: "scrape produced no result"}, nil, nil
		}
		if scrapeResult.Status == scrape.StatusFailed {
			failure := classifyNoResultFailure(scrapeResult, fmt.Sprintf("scrape failed for %s", queryOverride))
			return &RescrapeResult{
				Status: models.RescrapeStatusFailed,
				Error:  failure.Message,
			}, nil, nil
		}

		fallbackFMI := backfillFileMatchInfo(models.FileMatchInfo{}, lookup.FilePath)
		movieResult, prov = scrapeResultToMovieResult(fallbackFMI, scrapeResult, meta, false)

		if err := ctx.Err(); err != nil {
			return nil, movieResult, err
		}

		tx.Stage(ctx, movieResult.Movie)
		if heldErr := tx.ApplyLocked(ctx, movieResult); heldErr != nil {
			return nil, movieResult, heldErr
		}

		if err := ctx.Err(); err != nil {
			return nil, movieResult, err
		}

		newMovieID := movieResult.FileMatchInfo.MovieID
		if movieResult.Movie != nil && movieResult.Movie.ID != "" {
			newMovieID = movieResult.Movie.ID
		}

		baselineFromScraped := true
		var scrapedActresses []models.Actress
		var scrapedCredits []models.MovieCredit
		if cmd.MergeEnabled && movieResult.Movie != nil && inputs.ResultMap != nil {
			if existing, getErr := inputs.ResultMap.GetMovieResult(lookup.FilePath); getErr == nil && existing != nil && existing.Movie != nil {
				scrapedActresses = append([]models.Actress(nil), movieResult.Movie.Actresses...)
				scrapedCredits = append([]models.MovieCredit(nil), movieResult.Movie.Credits...)
				movieResult.Movie = mergeRescrapeMovie(existing.Movie, movieResult.Movie, cmd.Merge, lookup.FilePath)
				baselineFromScraped = false
			}
		}
		if baselineFromScraped && movieResult.Movie != nil {
			establishScrapedBaseline(movieResult.Movie, movieResult.Movie)
		}

		clearPosterCropGeometry(movieResult.Movie)

		var persistMerged func()
		if !baselineFromScraped && inputs.MovieRepo != nil && movieResult.Movie != nil && strings.TrimSpace(movieResult.Movie.ContentID) != "" {
			persistMerged = func() {
				persistMergedRescrapeMovie(ctx, inputs.MovieRepo, movieResult.Movie, scrapedActresses, scrapedCredits)
			}
		}

		outcome, commitErr := p.completeRescrapeWithHook(inputs, lookup.FilePath, movieResult, lookup.CapturedRevision, siblings, newMovieID, lookup.OldMovieID, prov, persistMerged)
		if commitErr != nil {
			return nil, movieResult, commitErr
		}

		return outcome, movieResult, nil
	})

	if err != nil {
		return nil, err
	}

	if outcome.Status == models.RescrapeStatusSuccess {
		replaceRescrapeResult(outcome, lookup.FilePath, movieResult, prov)
	}

	return outcome, nil
}

func persistMergedRescrapeMovie(ctx context.Context, repo database.MovieRepositoryInterface, movie *models.Movie, scrapedActresses []models.Actress, scrapedCredits []models.MovieCredit) {
	renderCredits, hasRenderCredits := movie.RenderingCredits()
	toPersist := movie.Clone()
	toPersist.Actresses = scrapedActresses
	toPersist.Credits = scrapedCredits
	toPersist.SkipCreditReconcile = len(scrapedCredits) > 0
	saved, err := repo.Upsert(ctx, toPersist)
	if err != nil {
		logging.Warnf("[Rescrape] failed to persist merged movie %s: %v", movie.ContentID, err)
		return
	}
	if saved == nil {
		return
	}
	movie.RenderGeneration = saved.RenderGeneration
	movie.Credits = append([]models.MovieCredit(nil), saved.Credits...)
	if hasRenderCredits {
		movie.SetRenderCredits(renderCredits)
	}
}

func mergeRescrapeMovie(existing, scraped *models.Movie, opts workflow.MergeOptions, filePath string) *models.Movie {
	merged, err := nfo.MergeMovieMetadataWithOptions(scraped, existing, opts.ScalarStrategy, opts.ArrayStrategy)
	if err != nil {
		logging.Errorf("rescrape merge failed for %s, falling back to replace: %v", filePath, err)
		establishScrapedBaseline(scraped, scraped)
		return scraped
	}
	if merged.Merged.ID != scraped.ID {
		credits, present := merged.Merged.RenderingCredits()
		merged.Merged.ID = scraped.ID
		if present {
			merged.Merged.SetRenderCredits(credits)
		}
	}

	takeScraperImages := false
	if existing != nil && scraped.ID != "" && scraped.ID != existing.ID {
		merged.Merged.Poster.CoverURL = strings.TrimSpace(scraped.Poster.CoverURL)
		merged.Merged.Poster.PosterURL = strings.TrimSpace(scraped.Poster.PosterURL)
		takeScraperImages = true
	} else {
		if strings.TrimSpace(scraped.Poster.CoverURL) != "" {
			merged.Merged.Poster.CoverURL = strings.TrimSpace(scraped.Poster.CoverURL)
			takeScraperImages = true
		}
		if strings.TrimSpace(scraped.Poster.PosterURL) != "" {
			merged.Merged.Poster.PosterURL = strings.TrimSpace(scraped.Poster.PosterURL)
			takeScraperImages = true
		}
	}
	if takeScraperImages {
		merged.Merged.Poster.ShouldCropPoster = scraped.Poster.ShouldCropPoster
	}

	establishScrapedBaseline(merged.Merged, scraped)
	return merged.Merged
}
