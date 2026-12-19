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
	"github.com/javinizer/javinizer-go/internal/panicutil"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// RescrapePhase handles single-file rescrape operations.
// Rescrape owns the full rescrape sequence (scrape + poster gen +
// commit + cleanup). ScrapeSingle and CompleteRescrape remain for backward compat.
type RescrapePhase interface {
	ScrapeSingle(ctx context.Context, inputs rescrapePhaseInputs, filePath string, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error)
	CompleteRescrape(inputs rescrapePhaseInputs, filePath string, result *resultstore.MovieResult, capturedRevision uint64, movieID string, oldMovieID string, prov *resultstore.ProvenanceData) (*RescrapeResult, error)
	// Rescrape performs the full rescrape lifecycle: file lookup, scrape, poster generation,
	// result commit, and cleanup.
	Rescrape(ctx context.Context, inputs rescrapePhaseInputs, cmd RescrapeCmd) (*RescrapeResult, error)
}

type rescrapePhase struct{}

// NewRescrapePhase returns the default RescrapePhase implementation.
func NewRescrapePhase() RescrapePhase {
	return &rescrapePhase{}
}

func (p *rescrapePhase) ScrapeSingle(ctx context.Context, inputs rescrapePhaseInputs, filePath string, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	wf := inputs.WF

	if wf == nil {
		return nil, nil, fmt.Errorf("job %s: cannot scrape — workflow not configured", inputs.JobID.String())
	}

	// direct scrape call with panic recovery, replacing the
	// errgroup+callback+mutex pattern. Same recovery semantics as scrape phase.
	workerTimeout := inputs.Concurrency.WorkerTimeout
	taskCtx := ctx
	if workerTimeout > 0 {
		var taskCancel context.CancelFunc
		taskCtx, taskCancel = context.WithTimeout(ctx, workerTimeout)
		defer taskCancel()
	}

	result, meta, scrapeErr := func() (r *scrape.ScrapeResult, m *workflow.OrchestrationMeta, err error) {
		defer func() {
			if rec := recover(); rec != nil {
				panicErr := panicutil.FormatRecover(rec)
				logging.Errorf("ScrapeSingle %s %v", filePath, panicErr)
				err = panicErr
			}
		}()
		result, meta, err := wf.Scrape(taskCtx, cmd)
		if taskCtx.Err() != nil && err == nil {
			if result == nil {
				result = &scrape.ScrapeResult{Status: scrape.StatusFailed, Message: scrapeTimeoutMessage}
			} else {
				result.Status = scrape.StatusFailed
				result.Message = scrapeTimeoutMessage
			}
			err = taskCtx.Err()
		}
		return result, meta, err
	}()

	return result, meta, scrapeErr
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

	// Read current movie ID before the commit (via the accessor)
	currentMovieIDBeforeUpdate := inputs.ResultMap.GetCurrentMovieID(filePath)

	// Apply multipart metadata from models.FileMatchInfo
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

	// Only the ID read immediately before the commit can become orphaned.
	// The caller's old ID may be stale; if it agrees with that snapshot, it
	// names the same candidate rather than an additional orphan.
	var orphanedIDs []string
	if currentMovieIDBeforeUpdate != "" && currentMovieIDBeforeUpdate != movieID &&
		!inputs.ResultMap.OtherResultUsesMovieID(filePath, currentMovieIDBeforeUpdate) {
		orphanedIDs = append(orphanedIDs, currentMovieIDBeforeUpdate)
	}

	rescrapeResult := &RescrapeResult{OrphanedMovieIDs: orphanedIDs, Revisions: revisions, Status: models.RescrapeStatusSuccess}
	// audit F-R15-1: carry the COMMITTED revision — the commit's update phase
	// mutated result.Revision in the keyed section, so this echo reflects OUR
	// landing, never whatever a racer did next.
	rv := result.Revision
	rescrapeResult.Revision = &rv
	auditRescrapeSuccess(inputs, movieID, filePath)
	return rescrapeResult, nil
}

// singleScrapeWork was removed. ScrapeSingle now calls
// wf.Scrape directly with panic recovery, eliminating the callback pattern.

// rescrapeLifecycle holds the cleanup context for a rescrape operation,
// enabling automatic rollback on failure via withRescrapeStatus.
type rescrapeLifecycle struct {
	inputs rescrapePhaseInputs
	lookup *resultstore.FileLookupResult
}

// rescrapeGenScope carries generation facts OUT of the scrape closure so the
// closeout can tell "bytes this op created" from "pre-existing/winner bytes"
// (audit R1: cleanup may only delete the former).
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

// replaceRescrapeResult attaches provenance metadata, the translation warning
// fields, and file path to the rescrape outcome. Separated from the
// status-transition logic so that withRescrapeStatus stays focused on
// cleanup/rollback.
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

// Rescrape performs the full rescrape lifecycle: file lookup, scrape,
// poster generation, result commit, and cleanup.
func (p *rescrapePhase) Rescrape(ctx context.Context, inputs rescrapePhaseInputs, cmd RescrapeCmd) (*RescrapeResult, error) {
	var queryOverride string
	var rawInput string

	if cmd.ManualSearchInput != "" {
		rawInput = cmd.ManualSearchInput
		if strings.HasPrefix(strings.ToLower(cmd.ManualSearchInput), "http://") ||
			strings.HasPrefix(strings.ToLower(cmd.ManualSearchInput), "https://") {
			queryOverride = cmd.ManualSearchInput
		} else {
			queryOverride = strings.TrimSpace(cmd.ManualSearchInput)
		}
	} else {
		queryOverride = cmd.MovieID
	}

	var selectedScrapers []string
	if len(cmd.SelectedScrapers) > 0 {
		selectedScrapers = cmd.SelectedScrapers
	}

	scrapeCmd := scrape.ScrapeCmd{
		MovieID:          queryOverride,
		RawInput:         rawInput,
		ForceRefresh:     cmd.Force,
		SelectedScrapers: selectedScrapers,
	}

	// File lookup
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
		// Scrape
		scrapeResult, meta, scrapeErr := p.ScrapeSingle(ctx, inputs, lookup.FilePath, scrapeCmd)
		if scrapeErr != nil {
			return nil, nil, scrapeErr
		}
		if scrapeResult == nil {
			return &RescrapeResult{Status: models.RescrapeStatusFailed, Error: "scrape produced no result"}, nil, nil
		}
		if scrapeResult.Status == scrape.StatusFailed {
			// The scrape package populates scrapeResult.Message with a verbose,
			// per-scraper failure summary via buildNoResultsError (e.g.
			// "No results from any scraper: fc2: movie PPV-2856053 not found on FC2").
			// Surface it verbatim so callers see why the rescrape failed;
			// fall back to the generic label only when the scrape returned
			// no payload. Mirrors the fix applied to ScrapePhase's no-result
			// branch (commit 42d89e65).
			errMsg := fmt.Sprintf("scrape failed for %s", queryOverride)
			if strings.TrimSpace(scrapeResult.Message) != "" {
				errMsg = scrapeResult.Message
			}
			return &RescrapeResult{
				Status: models.RescrapeStatusFailed,
				Error:  errMsg,
			}, nil, nil
		}

		// Construct the post-rescrape MovieResult. The authoritative FileMatchInfo
		// is the tracker's stored entry (the scanner output), which
		// CompleteRescrape.CommitResult restores onto this result.
		// Build a fallback here that carries Name + Extension so a tracker map-miss
		// (nil map or path-normalization mismatch) doesn't leak a MovieResult
		// with empty Extension — which would make the organize preview render the
		// video row without `.mp4`. Mirrors scrape_phase.go's backfill.
		fallbackFMI := models.FileMatchInfo{
			Path:      lookup.FilePath,
			Name:      filepath.Base(lookup.FilePath),
			Extension: filepath.Ext(lookup.FilePath),
		}
		movieResult, prov = scrapeResultToMovieResult(fallbackFMI, scrapeResult, meta, false)

		// Honor cancellation before any poster generation/commit work: ScrapeSingle
		// checks ctx, but once it returns this path would otherwise still generate
		// posters and CommitResult even if cancellation fired mid-scrape.
		if err := ctx.Err(); err != nil {
			return nil, movieResult, err
		}

		tx.Stage(ctx, movieResult.Movie)
		if heldErr := tx.ApplyLocked(ctx, movieResult); heldErr != nil {
			return nil, movieResult, heldErr
		}

		// Re-check after poster generation before committing.
		if err := ctx.Err(); err != nil {
			return nil, movieResult, err
		}

		newMovieID := movieResult.FileMatchInfo.MovieID
		if movieResult.Movie != nil && movieResult.Movie.ID != "" {
			newMovieID = movieResult.Movie.ID
		}

		// Honor the caller's merge policy (preset/scalar_strategy/array_strategy).
		// When MergeEnabled is set and an existing result is present, merge the
		// freshly scraped Movie into the existing one via the same NFO merge
		// engine the apply path uses, instead of wholesale-replacing it. This
		// closes the gap where the API accepted + validated merge options but
		// RescrapeCmd silently dropped them. When MergeEnabled is false (the
		// default for callers that supply no merge options), behavior is
		// unchanged: the scraped Movie replaces the existing one on commit.
		// Merge the scraped Movie into the existing one when requested AND an
		// existing result is present. MergeEnabled gates whether
		// merging is applied at all; when false (the default for callers that
		// supply no merge options), behavior is unchanged: the scraped Movie
		// replaces the existing one on commit. The image-URL reconciliation and
		// scraped-baseline establishment happen in mergeRescrapeMovie (merge path
		// with existing) or in the unified establishScrapedBaseline call below
		// (non-merge, or merge-enabled with no prior result).
		baselineFromScraped := true
		var scrapedActresses []models.Actress
		var scrapedCredits []models.MovieCredit
		if cmd.MergeEnabled && movieResult.Movie != nil && inputs.ResultMap != nil {
			if existing, getErr := inputs.ResultMap.GetMovieResult(lookup.FilePath); getErr == nil && existing != nil && existing.Movie != nil {
				scrapedActresses = append([]models.Actress(nil), movieResult.Movie.Actresses...)
				scrapedCredits = append([]models.MovieCredit(nil), movieResult.Movie.Credits...)
				movieResult.Movie = mergeRescrapeMovie(existing.Movie, movieResult.Movie, cmd.Merge, lookup.FilePath)
				baselineFromScraped = false // mergeRescrapeMovie already established it
			}
		}
		if baselineFromScraped && movieResult.Movie != nil {
			// Non-merge (wholesale-replace) path, or merge-enabled with no prior
			// result: the scraped movie carries no Original* (scrapers don't
			// populate them), so establish the revert baseline from its own poster
			// fields. Without this, Reset would have no target until the first
			// manual edit snapshotted it lazily.
			establishScrapedBaseline(movieResult.Movie, movieResult.Movie)
		}

		// A rescrape refreshes the poster source: any manual crop geometry
		// measured against the previous source is stale. Clear it explicitly
		// (including same-URL refreshes) rather than relying on the merge
		// engine incidentally dropping the runtime-only field.
		clearPosterCropGeometry(movieResult.Movie)

		var persistMerged func()
		if !baselineFromScraped && inputs.MovieRepo != nil && movieResult.Movie != nil && strings.TrimSpace(movieResult.Movie.ContentID) != "" {
			persistMerged = func() {
				persistMergedRescrapeMovie(ctx, inputs.MovieRepo, movieResult.Movie, scrapedActresses, scrapedCredits)
			}
		}

		// Commit result (provenance rides the same keyed section via prov).
		outcome, commitErr := p.completeRescrapeWithHook(inputs, lookup.FilePath, movieResult, lookup.CapturedRevision, siblings, newMovieID, lookup.OldMovieID, prov, persistMerged)
		if commitErr != nil {
			return nil, movieResult, commitErr
		}

		return outcome, movieResult, nil
	})

	if err != nil {
		return nil, err
	}

	// Attach provenance and file path on success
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

// mergeRescrapeMovie merges a freshly scraped Movie into the existing one for
// a rescrape, using the same NFO merge engine as the apply path. The scraped
// movie's ID is preserved (a rescrape may resolve a new/corrected ID); all
// other fields are merged per the resolved scalar/array strategy, with the
// existing movie treated as the "nfo"/preserved side. On merge failure the
// scraped movie is returned unchanged (wholesale-replace fallback) so a bad
// merge never blocks the rescrape; the failure is logged.
func mergeRescrapeMovie(existing, scraped *models.Movie, opts workflow.MergeOptions, filePath string) *models.Movie {
	merged, err := nfo.MergeMovieMetadataWithOptions(scraped, existing, opts.ScalarStrategy, opts.ArrayStrategy)
	if err != nil {
		logging.Errorf("rescrape merge failed for %s, falling back to replace: %v", filePath, err)
		// Establish the scraped baseline on the wholesale-replace fallback so
		// the caller's baselineFromScraped=false expectation still holds; without
		// this the returned movie would carry no Original* and Reset would have
		// no target until the first manual edit snapshotted it lazily.
		establishScrapedBaseline(scraped, scraped)
		return scraped
	}
	// A successful metadata merge always contains a movie; invalid inputs
	// and rejected credit links return an error handled above.
	if merged.Merged.ID != scraped.ID {
		// The rescrape deliberately corrects only the display ID. Rebase a
		// currently valid cast projection before this assignment invalidates
		// its snapshot; subsequent ownership, generation, or cast changes
		// must still invalidate it normally.
		credits, present := merged.Merged.RenderingCredits()
		merged.Merged.ID = scraped.ID
		if present {
			merged.Merged.SetRenderCredits(credits)
		}
	}

	// Image URLs (PosterURL/CoverURL) are content-bound scraped assets, not
	// curated metadata. The generic merge treats them as ordinary string
	// fields, so the default prefer-nfo rescrape preserves the existing
	// movie's images — defeating the rescrape's purpose (a refresh rescrape
	// kept a stale/broken poster) and, when the rescrape resolves a different
	// content-id, leaving images that belong to a different movie on the
	// resolved content. CroppedPosterURL is already special-cased to always
	// use the scraped value in the merge engine; PosterURL/CoverURL are
	// reconciled here, locally to the rescrape path (the shared merge engine
	// is intentionally untouched so the organize/apply path can still
	// preserve a user's on-disk NFO images).
	//
	// Rule:
	//   - content-id change: take the scraper's images, clearing when the
	//     scraper has none (the existing images are for different content).
	//   - same content: take the scraper's images when it provides them
	//     (a rescrape should refresh), otherwise keep the merged value so a
	//     scraper that found no image doesn't wipe a valid existing one.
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
	// When the scraper's poster is authoritative (content-id change, or it
	// provided a fresh image), carry its crop state too — otherwise the merged
	// movie would keep the existing (possibly different) ShouldCropPoster and
	// Reset would not reflect the rescrape's crop intent.
	if takeScraperImages {
		merged.Merged.Poster.ShouldCropPoster = scraped.Poster.ShouldCropPoster
	}

	// The poster-original group (OriginalPosterURL/OriginalCroppedPosterURL/
	// OriginalShouldCropPoster/OriginalCoverURL) is the revert baseline the
	// review UI restores on Reset — it must track the scraper's value, not be
	// preserved across content changes. The generic prefer-nfo merge would
	// carry the existing (possibly previous-content) Original* forward, so a
	// rescrape that resolved a different content-id would leave the revert
	// target pointing at the old content's images. Re-establish the baseline
	// from the freshly scraped movie so Reset always returns to what this
	// rescrape produced. (The frontend already falls back to the current field
	// when Original* is empty, so an empty scraper value is the correct
	// baseline when the scraper found no image.)
	establishScrapedBaseline(merged.Merged, scraped)
	return merged.Merged
}
