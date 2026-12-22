package worker

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/worker/fscase"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

// PosterEditor handles poster-related mutations on job results.
type PosterEditor struct {
	store resultstore.Store

	mu        sync.RWMutex
	movieRepo database.MovieRepositoryInterface
	env       *posterEditEnv
	locks     *keyedMutexRegistry
}

type posterEditEnv struct {
	committer           *EditCommitter
	generationCommitted func(uint64)
	envelope            func(overrides map[string]*resultstore.MovieResult, provOverrides map[string]*resultstore.ProvenanceData, excluded map[string]bool) (*models.Job, error)
	persistFn           func() error
	lifecycle           *JobLifecycle
	actressRepo         database.ActressRepositoryInterface
	fs                  afero.Fs
	tempDir             string
	jobID               string
	ciProbe             func(dir string) bool
}

// NewPosterEditor creates a PosterEditor backed by a result store.
func NewPosterEditor(store resultstore.Store, movieRepo database.MovieRepositoryInterface) *PosterEditor {
	return &PosterEditor{store: store, movieRepo: movieRepo, locks: newKeyedMutexRegistry()}
}

func (pe *PosterEditor) attachEnv(env *posterEditEnv) {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	pe.env = env
}

func (pe *PosterEditor) setMovieRepo(repo database.MovieRepositoryInterface) {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	pe.movieRepo = repo
}

func (pe *PosterEditor) setLockRegistry(reg *keyedMutexRegistry) {
	if reg == nil {
		return
	}
	pe.mu.Lock()
	pe.locks = reg
	pe.mu.Unlock()
}

func (pe *PosterEditor) currentEnv() *posterEditEnv {
	pe.mu.RLock()
	defer pe.mu.RUnlock()
	return pe.env
}

func (pe *PosterEditor) currentMovieRepo() database.MovieRepositoryInterface {
	pe.mu.RLock()
	defer pe.mu.RUnlock()
	return pe.movieRepo
}

func (pe *PosterEditor) lockRegistry() *keyedMutexRegistry {
	pe.mu.RLock()
	reg := pe.locks
	pe.mu.RUnlock()
	if reg == nil {
		pe.mu.Lock()
		if pe.locks == nil {
			pe.locks = newKeyedMutexRegistry()
		}
		reg = pe.locks
		pe.mu.Unlock()
	}
	return reg
}

func (pe *PosterEditor) family() *movieFamily {
	env := pe.currentEnv()
	var fs afero.Fs
	var tempDir, jobID string
	if env != nil {
		fs = env.fs
		tempDir = env.tempDir
		jobID = env.jobID
	}
	return newMovieFamily(pe.store, pe.lockRegistry(), fs, tempDir, jobID)
}

// WithMovieEditLock acquires the family's canonical lock keys and runs fn.
func (pe *PosterEditor) WithMovieEditLock(movieID string, fn func(m *LockedMovieOps) error) error {
	return pe.family().WithFamily(movieID, nil, func() error {
		return fn(&LockedMovieOps{pe: pe, movieID: movieID})
	})
}

// LockedMovieOps exposes lock-free mutation cores for a locked movie family.
type LockedMovieOps struct {
	pe            *PosterEditor
	movieID       string
	resolveRecrop bool
}

// MovieID returns the family key these ops are locked on.
func (m *LockedMovieOps) MovieID() string { return m.movieID }

func (m *LockedMovieOps) familyFilePaths() ([]string, error) {
	filePaths := m.pe.store.FindFilePathsForMovieID(m.movieID)
	if len(filePaths) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrMovieFamilyEmpty, m.movieID)
	}
	return filePaths, nil
}

func (m *LockedMovieOps) mutateCandidates(filePaths []string, mutator func(movie *models.Movie)) map[string]*resultstore.MovieResult {
	candidates := make(map[string]*resultstore.MovieResult, len(filePaths))
	for _, fp := range filePaths {
		current, err := m.pe.store.GetMovieResult(fp)
		if err != nil || current == nil || current.Movie == nil {
			continue
		}
		cand := current.Clone()
		mutator(cand.Movie)
		cand.Revision = current.Revision + 1
		candidates[fp] = cand
	}
	return candidates
}

func (m *LockedMovieOps) publishCandidates(candidates map[string]*resultstore.MovieResult) error {
	for fp, cand := range candidates {
		if err := m.pe.store.AtomicUpdateFileResult(fp, func(_ *resultstore.MovieResult) (*resultstore.MovieResult, error) {
			return cand.Clone(), nil
		}); err != nil {
			return fmt.Errorf("publish %s: %w", fp, err)
		}
		if cand.FileMatchInfo.MovieID != "" {
			if cur, ok := m.pe.store.GetFileMatchInfo(fp); ok && cur.MovieID != cand.FileMatchInfo.MovieID {
				fm := cur
				fm.MovieID = cand.FileMatchInfo.MovieID
				m.pe.store.SetFileMatchInfo(fp, fm)
			}
		}
	}
	return nil
}

func (m *LockedMovieOps) commitCandidate(ctx context.Context, candidates map[string]*resultstore.MovieResult, provOverrides map[string]*resultstore.ProvenanceData, legs func(plan *EditCommitPlan)) error {
	env := m.pe.currentEnv()
	publish := func() error { return m.publishCandidates(candidates) }
	if env != nil && env.committer != nil && env.envelope != nil {
		plan := &EditCommitPlan{
			EnvelopeGenerationCommitted: env.generationCommitted,
			EnvelopeFn: func() (*models.Job, error) {
				return env.envelope(candidates, provOverrides, nil)
			},
			Publish: func() error {
				if err := publish(); err != nil {
					return err
				}
				m.publishProvenance(provOverrides)
				return nil
			},
		}
		if legs != nil {
			legs(plan)
		}
		if err := env.committer.Commit(ctx, plan); err != nil {
			return err
		}
		return nil
	}

	plan := &EditCommitPlan{}
	if legs != nil {
		legs(plan)
	}
	if err := m.legacyDBLegs(ctx, plan); err != nil {
		return err
	}
	if err := publish(); err != nil {
		return err
	}
	m.publishProvenance(provOverrides)
	if env != nil && env.persistFn != nil {
		if err := env.persistFn(); err != nil {
			logging.Warnf("envelope persist failed after edit on %s: %v (state remains committed in memory)", m.movieID, err)
		}
	}
	return nil
}

func (m *LockedMovieOps) publishProvenance(provOverrides map[string]*resultstore.ProvenanceData) {
	for fp, prov := range provOverrides {
		m.pe.store.SetProvenance(fp, prov)
	}
}

func (m *LockedMovieOps) legacyDBLegs(ctx context.Context, plan *EditCommitPlan) error {
	repo := m.pe.currentMovieRepo()
	if plan.UpsertMovie != nil && repo == nil {
		plan.Renames = nil
		if plan.RenderDisplayTitle != nil {
			plan.UpsertMovie.DisplayTitle = plan.RenderDisplayTitle(ctx, plan.UpsertMovie)
		}
	}
	if plan.UpsertMovie != nil && repo != nil {
		if err := m.legacyRenames(ctx, plan); err != nil {
			return err
		}
		if _, err := upsertPlanMovie(ctx, repo, plan); err != nil {
			return err
		}
	}
	if plan.MutateMovie != nil && plan.MutateMovieID != "" && repo != nil {
		existing, err := repo.FindByID(ctx, plan.MutateMovieID)
		switch {
		case err != nil && !database.IsNotFound(err):
			logging.Warnf("Failed to find movie %s for poster update: %v", plan.MutateMovieID, err)
		case err == nil && existing != nil:
			plan.MutateMovie(existing)
			if _, err := repo.Upsert(ctx, existing); err != nil {
				logging.Warnf("Failed to update movie poster in database: %v", err)
			}
		default:
			logging.Warnf("movie %s not found for mutation; skipping DB leg", plan.MutateMovieID)
		}
	}
	return nil
}

func (m *LockedMovieOps) legacyRenames(ctx context.Context, plan *EditCommitPlan) error {
	if len(plan.Renames) == 0 {
		return nil
	}
	var actressRepo database.ActressRepositoryInterface
	if env := m.pe.currentEnv(); env != nil {
		actressRepo = env.actressRepo
	}
	if actressRepo == nil {
		return nil
	}
	return applyActressRenames(ctx, actressRepo, plan.Renames, false)
}

func actressThumbEdited(a models.Actress) bool {
	return a.ThumbEdited
}

func fileFirstMovieResult(m *LockedMovieOps, filePaths []string) *resultstore.MovieResult {
	for _, fp := range filePaths {
		if r, err := m.pe.store.GetMovieResult(fp); err == nil && r != nil && r.Movie != nil {
			return r
		}
	}
	return nil
}

func (m *LockedMovieOps) evictStalePosterPair(posterID, wpath string) {
	if !poster.IsSafePosterFileID(posterID) {
		logging.Warnf("stale poster evict skipped: unsafe poster ID %q", posterID)
		return
	}
	env := m.pe.currentEnv()
	if env == nil || env.tempDir == "" || env.jobID == "" || env.fs == nil {
		return
	}
	dir := poster.TempPosterDir(env.tempDir, env.jobID)
	failed := false
	for _, name := range posterPairNames(posterID) {
		if err := env.fs.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, afero.ErrFileNotFound) {
			failed = true
			logging.Warnf("stale poster evict %s: %v (witness kept for startup)", name, err)
		}
	}
	if !failed && wpath != "" {
		if err := poster.RemoveWitnessWithRetry(env.fs, wpath); err != nil {
			logging.Warnf("stale poster evict witness sweep %s: %v", wpath, err)
		}
	}
}

func (m *LockedMovieOps) mutateAndCommitPoster(ctx context.Context, mutator func(movie *models.Movie), clearRecrop bool, legs func(plan *EditCommitPlan)) error {
	filePaths, err := m.familyFilePaths()
	if err != nil {
		return err
	}
	candidates := m.mutateCandidates(filePaths, mutator)
	if clearRecrop {
		for _, candidate := range candidates {
			clearPosterRecrop(candidate)
		}
	}
	if len(candidates) == 0 {
		return fmt.Errorf("%w: %s", ErrMovieFamilyEmpty, m.movieID)
	}
	return m.commitCandidate(ctx, candidates, nil, legs)
}

// UpdatePosterCrop updates the cropped poster URL and manual crop geometry for the whole family.
func (m *LockedMovieOps) UpdatePosterCrop(croppedURL string, bounds *models.CropBounds, sourceFull bool) error {
	return m.mutateAndCommitPoster(context.Background(), func(movie *models.Movie) {
		backupPosterOriginals(movie)
		movie.Poster.CroppedPosterURL = croppedURL
		movie.Poster.ShouldCropPoster = false
		movie.Poster.PosterCropBounds = bounds
		movie.Poster.PosterCropSourceFull = sourceFull
	}, resolvesPosterRecrop(croppedURL, bounds, sourceFull), nil)
}

// UpdatePosterFromURL updates the poster URL + cropped URL for the family and persists the poster change to the movie row.
func (m *LockedMovieOps) UpdatePosterFromURL(ctx context.Context, posterURL string, croppedURL string) error {
	posterID := m.movieID
	if mr, _ := m.pe.store.FindMovieResultForMovieID(m.movieID); mr != nil && mr.Movie != nil && mr.Movie.ID != "" {
		posterID = mr.Movie.ID
	}
	return m.mutateAndCommitPoster(ctx, func(movie *models.Movie) {
		backupPosterOriginals(movie)
		movie.Poster.PosterURL = posterURL
		movie.Poster.CroppedPosterURL = croppedURL
		movie.Poster.ShouldCropPoster = false
		clearPosterCropGeometry(movie)
	}, true, func(plan *EditCommitPlan) {
		plan.MutateMovieID = posterID
		plan.MutateMovie = func(mv *models.Movie) {
			mv.Poster.PosterURL = posterURL
			mv.Poster.CroppedPosterURL = croppedURL
			mv.Poster.ShouldCropPoster = false
		}
	})
}

func validateMovieEditInput(movie *models.Movie) error {
	if movie == nil {
		return fmt.Errorf("movie is required")
	}
	if strings.TrimSpace(movie.ID) == "" {
		return &EditAdmissionConflictError{Message: "movie ID must not be empty — identity changes belong to rescrape/clear flows"}
	}
	return nil
}

// UpdateMovieFamily applies a whole-movie save to every file in the family.
func (m *LockedMovieOps) UpdateMovieFamily(ctx context.Context, movie *models.Movie) error {
	return m.updateMovieFamily(ctx, movie, nil, nil)
}

func capturePosterBaseline(cur, next *models.Movie) (bool, string, string, bool) {
	if cur == nil {
		return false, "", "", false
	}
	backupCoverOriginal(cur, next)
	return true, cur.Poster.PosterURL, cur.Poster.CoverURL, cur.Poster.ShouldCropPoster
}

func (m *LockedMovieOps) updateMovieFamily(ctx context.Context, movie *models.Movie, guard *ActressEditGuard, render database.DisplayTitleRenderer) error {
	if err := validateMovieEditInput(movie); err != nil {
		return err
	}
	filePaths, err := m.familyFilePaths()
	if err != nil {
		return err
	}
	if err := m.rejectIdentityChangeLocked(filePaths, movie); err != nil {
		return err
	}

	renames := actressRenamePlans(movie.Actresses, guard != nil && guard.PreserveCurrent)

	firstRes := fileFirstMovieResult(m, filePaths)
	var have bool
	var curPosterURL, curCoverURL string
	var curShouldCrop bool
	if firstRes != nil {
		if movie.Poster.OriginalPosterURL == "" && movie.Poster.OriginalShouldCropPoster == nil {
			movie.Poster.OriginalPosterURL = firstRes.Movie.Poster.OriginalPosterURL
			movie.Poster.OriginalCroppedPosterURL = firstRes.Movie.Poster.OriginalCroppedPosterURL
			movie.Poster.OriginalShouldCropPoster = firstRes.Movie.Poster.OriginalShouldCropPoster
		}
		if movie.ContentID == "" && firstRes.Movie.ContentID != "" {
			movie.ContentID = firstRes.Movie.ContentID
		}
		have, curPosterURL, curCoverURL, curShouldCrop = capturePosterBaseline(firstRes.Movie, movie)
	}
	if !m.resolveRecrop || movie.Poster.PosterCropBounds == nil {
		sanitizePosterCropGeometry(movie, have, curPosterURL, curCoverURL, curShouldCrop)
	}

	candidates := m.mutateCandidates(filePaths, func(mv *models.Movie) {})
	if len(candidates) == 0 {
		return fmt.Errorf("%w: %s", ErrMovieFamilyEmpty, m.movieID)
	}
	canonicalOldPosterID := m.movieID
	prevRevision := uint64(0)
	ownerResultID := ""
	if firstRes != nil && firstRes.Movie.ID != "" {
		canonicalOldPosterID = firstRes.Movie.ID
		prevRevision = firstRes.Revision
		ownerResultID = firstRes.ResultID
	}
	sourceChanged := have && effectivePosterSourceOf(movie.Poster.PosterURL, movie.Poster.CoverURL) != effectivePosterSourceOf(curPosterURL, curCoverURL)
	newID := strings.TrimSpace(movie.ID)
	if !poster.IsSafePosterFileID(newID) {
		return &EditAdmissionConflictError{Message: fmt.Sprintf("movie ID %q is not a safe file name for rekey relocation", newID)}
	}
	movie.ID = newID
	stalePosterID := ""
	if sourceChanged {
		stalePosterID = m.movieID
		if mr, _ := m.pe.store.FindMovieResultForMovieID(m.movieID); mr != nil && mr.Movie != nil && mr.Movie.ID != "" {
			stalePosterID = mr.Movie.ID
		}
		if movie.Poster.CroppedPosterURL != "" && movie.Poster.PosterCropBounds == nil {
			movie.Poster.CroppedPosterURL = ""
		}
	}

	for _, cand := range candidates {
		if m.resolveRecrop {
			clearPosterRecrop(cand)
		} else if cand.ErrorCode == downloader.PosterRecropRequiredCode {
			movie.Poster.PosterCropBounds = cand.Movie.Poster.Clone().PosterCropBounds
			movie.Poster.PosterCropSourceFull = cand.Movie.Poster.PosterCropSourceFull
		}
		cand.Movie = movie
		retainMovieAlias(cand, movie.ID)
	}
	env := m.pe.currentEnv()
	canonicalPairSafe := poster.IsSafePosterFileID(canonicalOldPosterID)
	if !canonicalPairSafe {
		logging.Warnf("poster rekey relocation skipped: stored canonical ID %q is not a safe file name", canonicalOldPosterID)
	}
	if err := posterWitnessFence(env, canonicalOldPosterID); err != nil {
		return err
	}
	var relocatedPosterPair []struct{ src, dst string }
	relocatedNewID, relocatedJobID, rekeyWitnessPath := "", "", ""
	trOld := strings.TrimSpace(canonicalOldPosterID)
	relocateArmed := func(dir string) bool {
		if strings.EqualFold(newID, trOld) {
			ciProbe := env.ciProbe
			if ciProbe == nil {
				ciProbe = fscase.NewFSCaseCache(env.fs).IsCaseInsensitive
			}
			return !ciProbe(dir)
		}
		return true
	}
	if newID != "" && canonicalPairSafe && newID != trOld {
		if fs, dir, ok := envPosterDir(env); ok && relocateArmed(dir) {
			witnessPath := filepath.Join(dir, poster.RekeyWitnessPrefix+canonicalOldPosterID+witnessJSONExt)
			if hit, derr := poster.HasPendingRekeyWitness(fs, dir, newID); derr != nil {
				return fmt.Errorf("poster rekey destination check: %w", derr)
			} else if hit {
				return &EditAdmissionConflictError{Message: fmt.Sprintf("poster rekey destination %s has an unresolved witness — restart to reconcile", newID)}
			}
			for _, sib := range m.pe.store.SnapshotData().Results {
				if sib == nil || sib.Movie == nil || !strings.EqualFold(strings.TrimSpace(sib.Movie.ID), canonicalOldPosterID) {
					continue
				}
				if famAlias := strings.TrimSpace(sib.FileMatchInfo.MovieID); famAlias != "" && !strings.EqualFold(famAlias, m.movieID) {
					return &EditAdmissionConflictError{Message: fmt.Sprintf("poster pair %s is shared with family %s — rekey refused while a sibling references it", canonicalOldPosterID, famAlias)}
				}
			}
			if inFlight2, bErr2 := poster.HasParkedRescrapeConflict(fs, dir, newID); bErr2 != nil {
				return fmt.Errorf("poster rekey backup-scan %s: %w", dir, bErr2)
			} else if inFlight2 {
				return &EditAdmissionConflictError{Message: fmt.Sprintf("poster rekey target %s has an in-flight rescrape — retry after it completes", newID)}
			}
			if err := fs.MkdirAll(dir, 0o755); err != nil {
				return fmt.Errorf("poster rekey witness dir %s: %w", dir, err)
			}
			if err := poster.WriteWitnessAtomic(fs, witnessPath, "poster rekey witness", poster.RekeyWitness{OldID: canonicalOldPosterID, NewID: newID, PrevRevision: prevRevision, ResultID: ownerResultID}); err != nil {
				return err
			}
			rekeyWitnessPath = witnessPath
			var failedErr error
			for _, suffix := range []string{fullImageSuffix, jpgExtension} {
				src, dst := filepath.Join(dir, canonicalOldPosterID+suffix), filepath.Join(dir, newID+suffix)
				if _, err := fs.Stat(src); err != nil {
					if errors.Is(err, afero.ErrFileNotFound) {
						continue
					}
					failedErr = fmt.Errorf("poster rekey source stat %s: %w", src, err)
					break
				}
				if _, err := fs.Stat(dst); err == nil {
					failedErr = fmt.Errorf("poster target %s already exists", dst)
					break
				} else if !errors.Is(err, afero.ErrFileNotFound) {
					failedErr = fmt.Errorf("poster rekey target stat %s: %w", dst, err)
					break
				}
				if err := fs.Rename(src, dst); err != nil {
					failedErr = fmt.Errorf("poster rekey move %s→%s: %w", src, dst, err)
					break
				}
				relocatedPosterPair = append(relocatedPosterPair, struct{ src, dst string }{src, dst})
			}
			if failedErr != nil {
				rollbackRelocatedPosterPair(env, relocatedPosterPair, witnessPath)
				return failedErr
			}
			if len(relocatedPosterPair) > 0 {
				relocatedNewID, relocatedJobID = newID, env.jobID
			}
		}
	}
	if relocatedNewID != "" {
		movie.Poster.CroppedPosterURL = poster.RewriteTempPosterURL(movie.Poster.CroppedPosterURL, relocatedJobID, canonicalOldPosterID, relocatedNewID)
		movie.Poster.OriginalCroppedPosterURL = poster.RewriteTempPosterURL(movie.Poster.OriginalCroppedPosterURL, relocatedJobID, canonicalOldPosterID, relocatedNewID)
	}

	evictWitnessPath := ""
	evictTarget := stalePosterID
	if len(relocatedPosterPair) > 0 && movie.ID != "" {
		evictTarget = movie.ID
	}
	if stalePosterID != "" {
		if fs, dir, ok := envPosterDir(env); ok {
			evictWitnessPath, err = writeEvictWitness(fs, dir, evictTarget, effectivePosterSourceOf(movie.Poster.PosterURL, movie.Poster.CoverURL), filePaths[0])
			if err != nil {
				rollbackRelocatedPosterPair(env, relocatedPosterPair, rekeyWitnessPath)
				return fmt.Errorf("stale poster eviction witness %s: %w", evictWitnessPath, err)
			}
		}
	}

	err = m.commitCandidate(ctx, candidates, nil, func(plan *EditCommitPlan) {
		plan.UpsertMovie = movie
		plan.RenderDisplayTitle = render
		plan.Renames = renames
		if guard != nil {
			plan.Validate = func(ctx context.Context, u database.EditUnit) error {
				return validateActressEdit(ctx, u, movie, guard)
			}
		}
	})
	if err != nil {
		if evictWitnessPath != "" && env != nil && env.fs != nil {
			sweepEvictionWitness(env.fs, evictWitnessPath)
		}
		if len(relocatedPosterPair) > 0 || rekeyWitnessPath != "" {
			rollbackRelocatedPosterPair(env, relocatedPosterPair, rekeyWitnessPath)
		}
		return err
	}
	if rekeyWitnessPath != "" && env != nil && env.fs != nil {
		sweepRekeyWitness(env.fs, rekeyWitnessPath)
	}
	if stalePosterID != "" {
		m.evictStalePosterPair(evictTarget, evictWitnessPath)
	}
	return nil
}

func rollbackRelocatedPosterPair(env *posterEditEnv, relocated []struct{ src, dst string }, witnessPath string) {
	if env == nil || env.fs == nil {
		return
	}
	rollbackComplete := true
	for _, mv := range relocated {
		if rbErr := env.fs.Rename(mv.dst, mv.src); rbErr != nil {
			rollbackComplete = false
			logging.Warnf("poster rekey rollback %s→%s failed: %v", mv.dst, mv.src, rbErr)
		}
	}
	if rollbackComplete && witnessPath != "" {
		sweepRekeyWitness(env.fs, witnessPath)
	}
}

// ApplyFieldOverride applies a single-field cherry-pick from a scraper source and re-attributes provenance.
func (m *LockedMovieOps) ApplyFieldOverride(ctx context.Context, resultID, fieldKey, source string) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
	if fieldKey == "content_id" || fieldKey == "id" {
		return nil, nil, &EditAdmissionConflictError{JobID: "", Message: "content-id / id changes must go through rescrape flows"}
	}
	result, filePath, found := m.pe.store.GetFileResultByResultID(resultID)
	if !found || result == nil || result.Movie == nil {
		return nil, nil, fmt.Errorf("%w: %s", ErrMovieFamilyEmpty, resultID)
	}
	if result.FileMatchInfo.MovieID != "" && !strings.EqualFold(result.FileMatchInfo.MovieID, m.movieID) {
		return nil, nil, fmt.Errorf("%w: %s now belongs to %s", ErrFamilyRekeyed, resultID, result.FileMatchInfo.MovieID)
	}
	if err := posterWitnessFence(m.pe.currentEnv(), result.Movie.ID); err != nil {
		return nil, nil, err
	}
	prov := m.pe.store.GetProvenance(filePath)
	if prov == nil {
		prov = &resultstore.ProvenanceData{}
	}
	movie := result.Movie.Clone()
	if err := applyFieldOverride(movie, prov, fieldKey, source); err != nil {
		return nil, nil, err
	}
	sanitizePosterCropGeometry(movie, true, result.Movie.Poster.PosterURL, result.Movie.Poster.CoverURL, result.Movie.Poster.ShouldCropPoster)

	stalePosterID := ""
	evictWitnessPath := ""
	overrideChangedSource := effectivePosterSourceOf(movie.Poster.PosterURL, movie.Poster.CoverURL) != effectivePosterSourceOf(result.Movie.Poster.PosterURL, result.Movie.Poster.CoverURL)
	if overrideChangedSource {
		stalePosterID = strings.TrimSpace(result.Movie.ID)
		if stalePosterID == "" {
			stalePosterID = m.movieID
		}
		if !poster.IsSafePosterFileID(stalePosterID) {
			logging.Warnf("override source-change eviction skipped: unsafe poster ID %q", stalePosterID)
			stalePosterID = ""
		}
		if stalePosterID != "" && m.pe.store != nil {
			oldEffective := effectivePosterSourceOf(result.Movie.Poster.PosterURL, result.Movie.Poster.CoverURL)
			for fp, row := range m.pe.store.SnapshotData().Results {
				if fp == filePath || row == nil || row.Movie == nil {
					continue
				}
				if strings.EqualFold(effectiveResultMovieID(row), stalePosterID) &&
					effectivePosterSourceOf(row.Movie.Poster.PosterURL, row.Movie.Poster.CoverURL) == oldEffective {
					logging.Infof("override source-change eviction skipped for %s: %s still uses the old source", stalePosterID, fp)
					stalePosterID = ""
					break
				}
			}
		}
		if stalePosterID != "" {
			if fs, dir, ok := envPosterDir(m.pe.currentEnv()); ok {
				wp, werr := writeEvictWitness(fs, dir, stalePosterID, effectivePosterSourceOf(movie.Poster.PosterURL, movie.Poster.CoverURL), filePath)
				if werr != nil {
					return nil, nil, fmt.Errorf("stale poster eviction witness %s: %w", wp, werr)
				}
				evictWitnessPath = wp
			}
		}
	}

	cand := result.Clone()
	cand.Movie = movie
	retainMovieAlias(cand, movie.ID)
	overrideChangedIntent := movie.Poster.ShouldCropPoster != result.Movie.Poster.ShouldCropPoster
	if overrideChangedSource || overrideChangedIntent {
		clearPosterRecrop(cand)
	}
	cand.Revision = result.Revision + 1
	candidates := map[string]*resultstore.MovieResult{filePath: cand}

	renames := actressRenamePlans(movie.Actresses, false)
	if err := m.commitCandidate(ctx, candidates, map[string]*resultstore.ProvenanceData{filePath: prov}, func(plan *EditCommitPlan) {
		plan.UpsertMovie = movie
		plan.Renames = renames
	}); err != nil {
		if evictWitnessPath != "" {
			if env := m.pe.currentEnv(); env != nil && env.fs != nil {
				sweepEvictionWitness(env.fs, evictWitnessPath)
			}
		}
		return nil, nil, fmt.Errorf("persist field override: %w", err)
	}
	if evictWitnessPath != "" && stalePosterID != "" {
		m.evictStalePosterPair(stalePosterID, evictWitnessPath)
	}
	updated, _, _ := m.pe.store.GetFileResultByResultID(resultID)
	updatedProv := m.pe.store.GetProvenance(filePath)
	return updated, updatedProv, nil
}

// ApplyFieldOverrideWithRevisions performs the same locked override and captures the family revision map before the keyed section is released.
func (m *LockedMovieOps) ApplyFieldOverrideWithRevisions(ctx context.Context, resultID, fieldKey, source string) (*resultstore.MovieResult, *resultstore.ProvenanceData, map[string]uint64, error) {
	result, prov, err := m.ApplyFieldOverride(ctx, resultID, fieldKey, source)
	if err != nil {
		return nil, nil, nil, err
	}
	return result, prov, m.pe.family().Snapshot(m.movieID), nil
}

func allExcludedTerminal(lc *JobLifecycle, excluded map[string]bool, store resultstore.Store) bool {
	if lc == nil || len(excluded) == 0 || store == nil {
		return false
	}
	st := lc.GetJobStatus()
	if st != models.JobStatusPending && st != models.JobStatusRunning {
		return false
	}
	snap := store.SnapshotData()
	if len(snap.Results) == 0 {
		return false
	}
	for fp := range snap.Results {
		if !excluded[fp] {
			return false
		}
	}
	return true
}

func cancelIfAllExcluded(lc *JobLifecycle, store resultstore.Store, includeMarkerFlip bool) bool {
	if lc == nil || !store.IsAllExcluded() {
		return false
	}
	lc.mu.RLock()
	markerFlipped := includeMarkerFlip && lc.Status == models.JobStatusCancelled && !lc.cancelled
	status := lc.Status
	lc.mu.RUnlock()
	if status == models.JobStatusPending || status == models.JobStatusRunning || markerFlipped {
		lc.Cancel()
		return true
	}
	return false
}

// ExcludeFamily marks every file of the family excluded and auto-cancels the job when nothing remains (legacy ExcludeFile semantics, family-scoped).
func (m *LockedMovieOps) ExcludeFamily(ctx context.Context) error {
	filePaths, err := m.familyFilePaths()
	if err != nil {
		return err
	}
	env := m.pe.currentEnv()
	publish := func() {
		for _, fp := range filePaths {
			m.pe.store.MarkExcluded(fp)
		}
	}
	cancelIfAll := func() bool {
		if env == nil {
			return false
		}
		return cancelIfAllExcluded(env.lifecycle, m.pe.store, true)
	}
	if env != nil && env.committer != nil && env.envelope != nil {
		err := env.committer.Commit(ctx, &EditCommitPlan{
			EnvelopeGenerationCommitted: env.generationCommitted,
			EnvelopeFn: func() (*models.Job, error) {
				excludedSnap := m.excludedSnapshot(filePaths)
				terminal := allExcludedTerminal(env.lifecycle, excludedSnap, m.pe.store)
				row, err := env.envelope(nil, nil, excludedSnap)
				if err != nil || row == nil {
					return row, err
				}
				if terminal {
					row.Status = models.JobStatusCancelled
				}
				return row, nil
			},
			Publish: func() error { publish(); return nil },
		})
		if err != nil {
			return err
		}
		cancelledNow := cancelIfAll()
		wasCancelled := env.lifecycle != nil && env.lifecycle.GetJobStatus() == models.JobStatusCancelled
		if (cancelledNow || wasCancelled) && env.persistFn != nil {
			if err := env.persistFn(); err != nil {
				return fmt.Errorf("post-exclusion lifecycle persist: %w", err)
			}
		}
		return nil
	}
	publish()
	cancelled := cancelIfAll()
	if env != nil && env.persistFn != nil {
		if err := env.persistFn(); err != nil {
			_ = cancelled
			return fmt.Errorf("post-exclusion persist: %w", err)
		}
	}
	return nil
}

func (m *LockedMovieOps) excludedSnapshot(filePaths []string) map[string]bool {
	snapExcluded := m.pe.store.SnapshotData().Excluded
	excluded := make(map[string]bool, len(snapExcluded)+len(filePaths))
	maps.Copy(excluded, snapExcluded)
	for _, fp := range filePaths {
		excluded[fp] = true
	}
	return excluded
}

func (m *LockedMovieOps) rejectIdentityChangeLocked(filePaths []string, movie *models.Movie) error {
	if movie != nil && movie.ID != "" && !strings.EqualFold(strings.TrimSpace(movie.ID), strings.TrimSpace(m.movieID)) {
		lockedNorm := strings.ToUpper(strings.TrimSpace(m.movieID))
		foreign := false
		for _, fp := range m.pe.store.FindFilePathsForMovieID(movie.ID) {
			o, err := m.pe.store.GetMovieResult(fp)
			if err != nil || o == nil {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(o.FileMatchInfo.MovieID), lockedNorm) {
				foreign = true
				break
			}
		}
		if foreign {
			return &EditAdmissionConflictError{Message: fmt.Sprintf("target movie ID %q already belongs to a different family in this job", movie.ID)}
		}
	}

	for _, fp := range filePaths {
		cur, err := m.pe.store.GetMovieResult(fp)
		if err != nil || cur == nil || cur.Movie == nil {
			continue
		}
		in := strings.TrimSpace(movie.ContentID)
		if in != "" {
			stored := strings.TrimSpace(cur.Movie.ContentID)
			sameRow := stored != "" && in == stored
			echoOnEmptyStored := stored == "" && strings.EqualFold(in, strings.TrimSpace(cur.Movie.ID))
			if !sameRow && !echoOnEmptyStored {
				return &EditAdmissionConflictError{Message: "content_id is the movie primary key; identity changes belong to rescrape flows (HTTP 409)"}
			}
		}
		return nil
	}
	return nil
}

func (m *LockedMovieOps) updateMovieSingleLocked(ctx context.Context, filePath string, movie *models.Movie) error {
	if err := validateMovieEditInput(movie); err != nil {
		return err
	}
	renames := actressRenamePlans(movie.Actresses, false)
	current, err := m.pe.store.GetMovieResult(filePath)
	if err != nil || current == nil {
		return fmt.Errorf("%w: %s", ErrMovieFamilyEmpty, filePath)
	}
	if err := m.rejectIdentityChangeLocked([]string{filePath}, movie); err != nil {
		return err
	}
	if err := posterWitnessFence(m.pe.currentEnv(), movie.ID); err != nil {
		return err
	}
	if current.Movie != nil && !strings.EqualFold(strings.TrimSpace(current.Movie.ID), strings.TrimSpace(movie.ID)) {
		if err := posterWitnessFence(m.pe.currentEnv(), current.Movie.ID); err != nil {
			return err
		}
	}
	have, curPosterURL, curCoverURL, curShouldCrop := capturePosterBaseline(current.Movie, movie)
	sanitizePosterCropGeometry(movie, have, curPosterURL, curCoverURL, curShouldCrop)
	cand := current.Clone()
	cand.Movie = movie
	retainMovieAlias(cand, movie.ID)
	cand.Revision = current.Revision + 1
	return m.commitCandidate(ctx, map[string]*resultstore.MovieResult{filePath: cand}, nil, func(plan *EditCommitPlan) {
		plan.UpsertMovie = movie
		plan.Renames = renames
	})
}

// UpdatePosterCrop updates the cropped poster URL and the manual crop geometry.
func (pe *PosterEditor) UpdatePosterCrop(movieID string, croppedURL string, bounds *models.CropBounds, sourceFull bool) error {
	return pe.WithMovieEditLock(movieID, func(m *LockedMovieOps) error {
		return m.UpdatePosterCrop(croppedURL, bounds, sourceFull)
	})
}

// UpdatePosterFromURL updates the poster/cropped poster URL for the family, persisting the movie row change when a DB seam is wired.
func (pe *PosterEditor) UpdatePosterFromURL(ctx context.Context, movieID string, posterURL string, croppedURL string) error {
	return pe.WithMovieEditLock(movieID, func(m *LockedMovieOps) error {
		return m.UpdatePosterFromURL(ctx, posterURL, croppedURL)
	})
}

// ActressEditGuard requires the persisted cast to match the expected version before an edit.
type ActressEditGuard struct {
	ExpectedCastVersion  string
	ExpectedOrderVersion string
	KnownPersisted       bool
	PreserveCurrent      bool
}

func validateActressEdit(ctx context.Context, u database.EditUnit, movie *models.Movie, guard *ActressEditGuard) error {
	if guard == nil || movie == nil || u.Movies == nil {
		return nil
	}
	contentID := strings.TrimSpace(movie.ContentID)
	if contentID == "" {
		contentID = strings.TrimSpace(movie.ID)
	}
	current, err := u.Movies.FindByContentID(ctx, contentID)
	if err != nil && !database.IsNotFound(err) {
		return err
	}
	if err != nil || current == nil {
		if guard.KnownPersisted {
			return &EditAdmissionConflictError{Message: "persisted movie missing in database; refresh and retry"}
		}
		return nil
	}
	if guard.PreserveCurrent {
		current = current.Clone()
		movie.Actresses = current.Actresses
		movie.Credits = nil
		movie.SkipCreditReconcile = len(current.Credits) > 0
		if movie.SkipCreditReconcile {
			movie.Credits = current.Credits
		}
		return nil
	}
	if strings.TrimSpace(guard.ExpectedCastVersion) == "" || strings.TrimSpace(guard.ExpectedCastVersion) != models.ActressCastVersion(current.Actresses) ||
		(movie.ActressOrder != "" && guard.ExpectedOrderVersion != models.ActressOrderVersion(current.Credits)) {
		return &EditAdmissionConflictError{Message: "movie cast changed in database; refresh and retry"}
	}
	return nil
}

// FamilySaveOptions controls geometry carry and revision guards for a family save.
type FamilySaveOptions struct {
	RenderDisplayTitle      database.DisplayTitleRenderer
	CarryCropGeometry       bool
	PreserveCachedActresses bool
	ActressEditGuard        *ActressEditGuard
	ExpectedResultRevision  *uint64
	ExpectedResultRevisions map[string]uint64
}

// UpdateMovieFamily saves a whole-movie edit for every file in the family.
func (pe *PosterEditor) UpdateMovieFamily(ctx context.Context, movieID, resultID string, movie *models.Movie, opts FamilySaveOptions) error {
	_, _, err := pe.UpdateMovieFamilyWithEcho(ctx, movieID, resultID, movie, opts)
	return err
}

// UpdateMovieFamilyWithEcho performs UpdateMovieFamily and returns the target and family revisions captured inside the same locked section.
func (pe *PosterEditor) UpdateMovieFamilyWithEcho(ctx context.Context, movieID, resultID string, movie *models.Movie, opts FamilySaveOptions) (*uint64, map[string]uint64, error) {
	var echoRev *uint64
	var echoFam map[string]uint64
	err := pe.withKeyedSection(movieID, movie, func(m *LockedMovieOps) error {
		cur, _, curFound := m.pe.store.GetFileResultByResultID(resultID)
		if curFound && cur != nil {
			if curFam := effectiveFamilyMovieID(cur); curFam != "" && !strings.EqualFold(curFam, strings.TrimSpace(movieID)) {
				return &EditAdmissionConflictError{Message: fmt.Sprintf("result %s moved to family %s during save; retry", resultID, curFam)}
			}
		}
		if opts.PreserveCachedActresses {
			opts.ActressEditGuard = &ActressEditGuard{PreserveCurrent: true}
		}
		if opts.ActressEditGuard != nil && curFound && cur != nil {
			opts.ActressEditGuard.KnownPersisted = cur.PersistedMovie
		}
		if opts.ExpectedResultRevision != nil && curFound && cur.Revision != *opts.ExpectedResultRevision {
			return &EditAdmissionConflictError{Message: fmt.Sprintf("result revision stale: expected %d, found %d", *opts.ExpectedResultRevision, cur.Revision)}
		}
		for rid, expected := range opts.ExpectedResultRevisions {
			r, _, ok := m.pe.store.GetFileResultByResultID(rid)
			if !ok || r == nil {
				return &EditAdmissionConflictError{Message: fmt.Sprintf("result %s vanished for CAS check", rid)}
			}
			if r.Revision != expected {
				return &EditAdmissionConflictError{Message: fmt.Sprintf("result %s revision stale: expected %d, found %d", rid, expected, r.Revision)}
			}
		}
		if opts.ExpectedResultRevision != nil || len(opts.ExpectedResultRevisions) > 0 {
			if len(opts.ExpectedResultRevisions) > 0 {
				if _, ok := opts.ExpectedResultRevisions[resultID]; !ok {
					return &EditAdmissionConflictError{Message: "multipart expected_revisions omits the target result — no part goes unverified"}
				}
			}
			guardSet := make(map[string]struct{}, len(opts.ExpectedResultRevisions)+1)
			guardSet[resultID] = struct{}{}
			for rid := range opts.ExpectedResultRevisions {
				guardSet[rid] = struct{}{}
			}
			for _, fp := range m.pe.store.FindFilePathsForMovieID(strings.TrimSpace(movieID)) {
				r, gerr := m.pe.store.GetMovieResult(fp)
				if gerr != nil || r == nil || r.ResultID == "" {
					continue
				}
				if _, ok := guardSet[r.ResultID]; !ok {
					return &EditAdmissionConflictError{Message: fmt.Sprintf("result set of family %s changed during save (unexpected member %s); retry", movieID, r.ResultID)}
				}
			}
		}
		m.resolveRecrop = !opts.CarryCropGeometry && movie != nil && resolvesPosterRecrop("", movie.Poster.PosterCropBounds, movie.Poster.PosterCropSourceFull)
		if opts.CarryCropGeometry && movie != nil && movie.Poster.PosterCropBounds == nil && curFound && cur.Movie != nil {
			if stored := cur.Movie.Poster.PosterCropBounds; stored != nil {
				b := *stored
				movie.Poster.PosterCropBounds = &b
				movie.Poster.PosterCropSourceFull = cur.Movie.Poster.PosterCropSourceFull
			}
		}
		if opts.PreserveCachedActresses {
			var authoritative []models.Actress
			found := false
			if repo := m.pe.currentMovieRepo(); repo != nil {
				contentID := strings.TrimSpace(movie.ContentID)
				if contentID == "" && curFound && cur != nil && cur.Movie != nil {
					contentID = strings.TrimSpace(cur.Movie.ContentID)
				}
				if contentID == "" {
					contentID = strings.TrimSpace(movie.ID)
				}
				current, readErr := repo.FindByContentID(ctx, contentID)
				if readErr == nil && current != nil {
					authoritative = current.Actresses
					found = true
				} else if readErr != nil && !database.IsNotFound(readErr) {
					return readErr
				}
			}
			if !found && curFound && cur != nil && cur.Movie != nil {
				authoritative = cur.Movie.Actresses
				found = true
			}
			if found {
				movie.Actresses = slices.Clone(authoritative)
			}
		}
		if err := m.updateMovieFamily(ctx, movie, opts.ActressEditGuard, opts.RenderDisplayTitle); err != nil {
			return err
		}
		if stored, _, ok := m.pe.store.GetFileResultByResultID(resultID); ok && stored != nil {
			rv := stored.Revision
			echoRev = &rv
			echoFam = m.pe.family().Snapshot(effectiveFamilyMovieID(stored))
		}
		return nil
	})
	return echoRev, echoFam, err
}

func (pe *PosterEditor) withKeyedSection(movieID string, movie *models.Movie, fn func(m *LockedMovieOps) error) error {
	return pe.family().WithFamily(movieID, movie, func() error {
		return fn(&LockedMovieOps{pe: pe, movieID: movieID})
	})
}

// UpdateMovieSingle saves a whole-movie edit to ONE file, keyed by that file's resolved family (plus the incoming ID's key on a rekey).
func (pe *PosterEditor) UpdateMovieSingle(ctx context.Context, filePath string, movie *models.Movie) error {
	movieID := ""
	if res, err := pe.store.GetMovieResult(filePath); err == nil && res != nil {
		movieID = res.FileMatchInfo.MovieID
	}
	if movieID == "" {
		movieID = filePath
	}
	return pe.withKeyedSection(movieID, movie, func(m *LockedMovieOps) error {
		return m.updateMovieSingleLocked(ctx, filePath, movie)
	})
}

// ExcludeFile marks a file as excluded and cancels the job if all files are excluded while Pending or Running.
func (pe *PosterEditor) ExcludeFile(filePath string) {
	pe.store.MarkExcluded(filePath)
	if env := pe.currentEnv(); env != nil {
		cancelIfAllExcluded(env.lifecycle, pe.store, false)
	}
}

// ExcludeMovieFamily excludes every file of the family as one admitted operation.
func (pe *PosterEditor) ExcludeMovieFamily(ctx context.Context, movieID string) error {
	return pe.WithMovieEditLock(movieID, func(m *LockedMovieOps) error {
		return m.ExcludeFamily(ctx)
	})
}

// ApplyFieldOverride applies a source cherry-pick under the family key, retrying on ErrFamilyRekeyed if a concurrent PATCH moves the result.
func (pe *PosterEditor) ApplyFieldOverride(ctx context.Context, resultID, movieID, fieldKey, source string) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
	out, prov, _, err := pe.ApplyFieldOverrideWithRevisions(ctx, resultID, movieID, fieldKey, source)
	return out, prov, err
}

// ApplyFieldOverrideWithRevisions returns the override result and the family revision snapshot captured while the same keyed section is still held.
func (pe *PosterEditor) ApplyFieldOverrideWithRevisions(ctx context.Context, resultID, movieID, fieldKey, source string) (*resultstore.MovieResult, *resultstore.ProvenanceData, map[string]uint64, error) {
	var out *resultstore.MovieResult
	var prov *resultstore.ProvenanceData
	revisions, err := pe.family().WithOverride(resultID, movieID, func(key string) error {
		var e error
		out, prov, _, e = (&LockedMovieOps{pe: pe, movieID: key}).ApplyFieldOverrideWithRevisions(ctx, resultID, fieldKey, source)
		return e
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return out, prov, revisions, nil
}

// EditAdmissionConflictError marks identity/CAS conflicts (mapped to HTTP 409).
type EditAdmissionConflictError struct {
	JobID   string
	Message string
}

func (e *EditAdmissionConflictError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return "edit conflicts with job state"
}

func clearPosterCropGeometry(m *models.Movie) {
	if m == nil {
		return
	}
	m.Poster.PosterCropBounds = nil
	m.Poster.PosterCropSourceFull = false
}

func sanitizePosterCropGeometry(next *models.Movie, haveCurrent bool, curPosterURL, curCoverURL string, curShouldCrop bool) {
	if next == nil {
		return
	}
	if next.Poster.PosterCropBounds == nil {
		next.Poster.PosterCropSourceFull = false
		return
	}
	if !next.Poster.PosterCropBounds.Valid() {
		clearPosterCropGeometry(next)
		return
	}
	if !haveCurrent {
		return
	}
	if effectivePosterSourceOf(next.Poster.PosterURL, next.Poster.CoverURL) != effectivePosterSourceOf(curPosterURL, curCoverURL) ||
		next.Poster.ShouldCropPoster != curShouldCrop {
		clearPosterCropGeometry(next)
	}
}

func effectivePosterSourceOf(posterURL, coverURL string) string {
	if posterURL != "" {
		return posterURL
	}
	return coverURL
}

func backupPosterOriginals(movie *models.Movie) {
	if movie.Poster.OriginalPosterURL == "" && movie.Poster.OriginalShouldCropPoster == nil {
		shouldCrop := movie.Poster.ShouldCropPoster
		movie.Poster.OriginalPosterURL = movie.Poster.PosterURL
		movie.Poster.OriginalCroppedPosterURL = movie.Poster.CroppedPosterURL
		movie.Poster.OriginalShouldCropPoster = &shouldCrop
	}
}

func backupCoverOriginal(current, next *models.Movie) {
	if current == nil || next == nil {
		return
	}
	if orig := current.Poster.OriginalCoverURL; orig != "" {
		next.Poster.OriginalCoverURL = orig
		return
	}
	if current.Poster.CoverURL != "" && current.Poster.CoverURL != next.Poster.CoverURL {
		next.Poster.OriginalCoverURL = current.Poster.CoverURL
	}
}

func establishScrapedBaseline(target, source *models.Movie) {
	if target == nil || source == nil {
		return
	}
	posterURL := strings.TrimSpace(source.Poster.PosterURL)
	croppedURL := strings.TrimSpace(source.Poster.CroppedPosterURL)
	target.Poster.OriginalPosterURL = posterURL
	target.Poster.OriginalCroppedPosterURL = croppedURL
	if posterURL != "" || croppedURL != "" {
		shouldCrop := source.Poster.ShouldCropPoster
		target.Poster.OriginalShouldCropPoster = &shouldCrop
	} else {
		target.Poster.OriginalShouldCropPoster = nil
	}
	target.Poster.OriginalCoverURL = strings.TrimSpace(source.Poster.CoverURL)
}

func retainMovieAlias(cand *resultstore.MovieResult, movieID string) {
	if strings.TrimSpace(movieID) != "" {
		cand.FileMatchInfo.MovieID = movieID
	}
}
