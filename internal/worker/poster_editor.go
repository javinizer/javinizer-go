package worker

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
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
// Family-mutating operations serialize on a per-(job,movie) keyed lock via
// WithMovieEditLock; LockedMovieOps exposes only lock-free cores to prevent
// nested acquisitions. When an EditCommitter is attached, DB writes and
// envelope persistence commit atomically before in-memory publication.
type PosterEditor struct {
	store resultstore.Store

	mu        sync.RWMutex
	movieRepo database.MovieRepositoryInterface
	env       *posterEditEnv
	locks     *keyedMutexRegistry
}

// posterEditEnv bundles the JobStore-provided edit environment.
type posterEditEnv struct {
	committer *EditCommitter // nil ⇒ legacy publish-then-persist path
	// generationCommitted updates the owning BatchJob after successful publication.
	generationCommitted func(uint64)
	envelope            func(overrides map[string]*resultstore.MovieResult, provOverrides map[string]*resultstore.ProvenanceData, excluded map[string]bool) (*models.Job, error)
	persistFn           func() error
	lifecycle           *JobLifecycle
	actressRepo         database.ActressRepositoryInterface // legacy rename leg (fallback path)
	// Per-job fs used to relocate on-disk poster pairs during family rekeys.
	fs      afero.Fs
	tempDir string
	jobID   string
	// Test seam overriding fscase case-insensitivity probing when non-nil.
	ciProbe func(dir string) bool
}

// NewPosterEditor creates a PosterEditor backed by a result store.
func NewPosterEditor(store resultstore.Store, movieRepo database.MovieRepositoryInterface) *PosterEditor {
	return &PosterEditor{store: store, movieRepo: movieRepo, locks: newKeyedMutexRegistry()}
}

// attachEnv wires the store-provided edit environment. Idempotent.
func (pe *PosterEditor) attachEnv(env *posterEditEnv) {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	pe.env = env
}

// setMovieRepo swaps the legacy movie repo without replacing the lock registry or env.
func (pe *PosterEditor) setMovieRepo(repo database.MovieRepositoryInterface) {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	pe.movieRepo = repo
}

// setLockRegistry shares the store-wide keyed registry across jobs so
// concurrent edits on the same movie contend on one lock.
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
// Cores re-resolve the family under the held key so stale pre-lock reads cannot
// miss concurrent rekeys or crops.
type LockedMovieOps struct {
	pe            *PosterEditor
	movieID       string
	resolveRecrop bool
}

// MovieID returns the family key these ops are locked on.
func (m *LockedMovieOps) MovieID() string { return m.movieID }

// familyFilePaths re-resolves the family under the held edit lock.
func (m *LockedMovieOps) familyFilePaths() ([]string, error) {
	filePaths := m.pe.store.FindFilePathsForMovieID(m.movieID)
	if len(filePaths) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrMovieFamilyEmpty, m.movieID)
	}
	return filePaths, nil
}

// mutateCandidates clones each family file's result and applies mutator.
func (m *LockedMovieOps) mutateCandidates(filePaths []string, mutator func(movie *models.Movie)) map[string]*resultstore.MovieResult {
	candidates := make(map[string]*resultstore.MovieResult, len(filePaths))
	for _, fp := range filePaths {
		current, err := m.pe.store.GetMovieResult(fp)
		if err != nil || current == nil || current.Movie == nil {
			continue
		}
		cand := current.Clone()
		mutator(cand.Movie)
		// Match post-publication revision so the committed envelope and live state agree.
		cand.Revision = current.Revision + 1
		candidates[fp] = cand
	}
	return candidates
}

// publishCandidates commits candidates to in-memory state and updates the live
// FileMatchInfo map when a candidate rekeys its movie ID.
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

// commitCandidate routes DB legs + envelope + publish through the composite
// transaction when the env is attached; otherwise it publishes and flushes a
// best-effort envelope through the legacy persistFn.
func (m *LockedMovieOps) commitCandidate(ctx context.Context, candidates map[string]*resultstore.MovieResult, provOverrides map[string]*resultstore.ProvenanceData, legs func(plan *EditCommitPlan)) error {
	env := m.pe.currentEnv()
	publish := func() error { return m.publishCandidates(candidates) }
	if env != nil && env.committer != nil && env.envelope != nil {
		plan := &EditCommitPlan{
			EnvelopeGenerationCommitted: env.generationCommitted,
			EnvelopeFn: func() (*models.Job, error) {
				return env.envelope(candidates, provOverrides, nil)
			},
			// Publish provenance while Commit holds the envelope lock so concurrent
			// commits never snapshot an envelope missing this op's provenance.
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

	// Legacy best-effort: DB legs via direct repo calls (movie upsert first).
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

// legacyDBLegs performs the non-transactional fallback DB writes when no
// EditCommitter is wired. Renames run before upsert so fill-merge keeps edited names.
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
		var err error
		if plan.RenderDisplayTitle != nil {
			_, err = database.UpsertWithDisplayTitle(ctx, repo, plan.UpsertMovie, nil, nil, plan.RenderDisplayTitle)
		} else {
			_, err = repo.Upsert(ctx, plan.UpsertMovie)
		}
		if err != nil {
			return fmt.Errorf("persist movie update: %w", err)
		}
	}
	if plan.MutateMovie != nil && plan.MutateMovieID != "" && repo != nil {
		existing, err := repo.FindByID(ctx, plan.MutateMovieID)
		switch {
		case err != nil && !database.IsNotFound(err):
			// Optional movie-row lookup failures stay best-effort on the fallback path.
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

// legacyRenames runs the rename leg for the non-transactional fallback.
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
	for _, rn := range plan.Renames {
		existing, err := actressRepo.FindByID(ctx, rn.ID)
		if err != nil {
			if database.IsNotFound(err) {
				continue
			}
			return fmt.Errorf("load actress for rename: %w", err)
		}
		if existing == nil {
			continue
		}
		namesUnchanged := existing.FirstName == rn.FirstName && existing.LastName == rn.LastName && existing.JapaneseName == rn.JapaneseName
		thumbChanged := rn.ThumbEdited
		if namesUnchanged && !thumbChanged {
			continue
		}
		if thumbChanged {
			if err := actressRepo.RenameIdentityFields(ctx, rn.ID, rn.FirstName, rn.LastName, rn.JapaneseName, rn.ThumbURL); err != nil {
				return fmt.Errorf("persist actress identity edit: %w", err)
			}
			continue
		}
		if err := actressRepo.RenameNameFields(ctx, rn.ID, rn.FirstName, rn.LastName, rn.JapaneseName); err != nil {
			return fmt.Errorf("persist actress name edit: %w", err)
		}
	}
	return nil
}

// actressThumbEdited reports explicit thumbnail edit intent (including clearing
// via thumb_edited=true with an empty URL) rather than inferring from baselines.
func actressThumbEdited(a models.Actress) bool {
	return a.ThumbEdited
}

// fileFirstMovieResult returns the first family file's non-nil result.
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
	for _, name := range []string{posterID + fullImageSuffix, posterID + jpgExtension} {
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

// --- Cores (exported for adapter + handler composition; must ONLY run under the family key) ---

// UpdatePosterCrop updates the cropped poster URL and manual crop geometry
// for the whole family. Called under WithMovieEditLock.
func (m *LockedMovieOps) UpdatePosterCrop(croppedURL string, bounds *models.CropBounds, sourceFull bool) error {
	filePaths, err := m.familyFilePaths()
	if err != nil {
		return err
	}
	candidates := m.mutateCandidates(filePaths, func(movie *models.Movie) {
		backupPosterOriginals(movie)
		movie.Poster.CroppedPosterURL = croppedURL
		movie.Poster.ShouldCropPoster = false
		movie.Poster.PosterCropBounds = bounds
		movie.Poster.PosterCropSourceFull = sourceFull
	})
	if resolvesPosterRecrop(croppedURL, bounds, sourceFull) {
		for _, candidate := range candidates {
			clearPosterRecrop(candidate)
		}
	}
	if len(candidates) == 0 {
		return fmt.Errorf("%w: %s", ErrMovieFamilyEmpty, m.movieID)
	}
	return m.commitCandidate(context.Background(), candidates, nil, nil)
}

// UpdatePosterFromURL updates the poster URL + cropped URL for the family and
// persists the poster change to the movie row. Called under WithMovieEditLock.
func (m *LockedMovieOps) UpdatePosterFromURL(ctx context.Context, posterURL string, croppedURL string) error {
	filePaths, err := m.familyFilePaths()
	if err != nil {
		return err
	}
	candidates := m.mutateCandidates(filePaths, func(movie *models.Movie) {
		backupPosterOriginals(movie)
		movie.Poster.PosterURL = posterURL
		movie.Poster.CroppedPosterURL = croppedURL
		movie.Poster.ShouldCropPoster = false
		clearPosterCropGeometry(movie) // new source: stored geometry is stale
	})
	// Clear pending recrop block when source replacement drops all crop geometry.
	for _, candidate := range candidates {
		clearPosterRecrop(candidate)
	}
	if len(candidates) == 0 {
		return fmt.Errorf("%w: %s", ErrMovieFamilyEmpty, m.movieID)
	}
	posterID := m.movieID
	if mr, _ := m.pe.store.FindMovieResultForMovieID(m.movieID); mr != nil && mr.Movie != nil && mr.Movie.ID != "" {
		posterID = mr.Movie.ID
	}
	return m.commitCandidate(ctx, candidates, nil, func(plan *EditCommitPlan) {
		plan.MutateMovieID = posterID
		plan.MutateMovie = func(mv *models.Movie) {
			mv.Poster.PosterURL = posterURL
			mv.Poster.CroppedPosterURL = croppedURL
			mv.Poster.ShouldCropPoster = false
		}
	})
}

// UpdateMovieFamily applies a whole-movie save to every file in the family.
// Called under WithMovieEditLock; renames snapshot names before upsert.
func (m *LockedMovieOps) UpdateMovieFamily(ctx context.Context, movie *models.Movie) error {
	return m.updateMovieFamily(ctx, movie, nil, nil)
}

func (m *LockedMovieOps) updateMovieFamily(ctx context.Context, movie *models.Movie, guard *ActressEditGuard, render database.DisplayTitleRenderer) error {
	if movie == nil {
		return fmt.Errorf("movie is required")
	}
	// Reject blank IDs before candidate legs break family indexing.
	if strings.TrimSpace(movie.ID) == "" {
		return &EditAdmissionConflictError{Message: "movie ID must not be empty — identity changes belong to rescrape/clear flows"}
	}
	filePaths, err := m.familyFilePaths()
	if err != nil {
		return err
	}
	if err := m.rejectIdentityChangeLocked(filePaths, movie); err != nil {
		return err
	}

	// Capture requested actress fields before Upsert normalizes movie.Actresses in place.
	renames := make([]ActressRenamePlan, 0, len(movie.Actresses))
	for _, a := range movie.Actresses {
		if (guard != nil && guard.PreserveCurrent) || a.ID == 0 {
			continue
		}
		renames = append(renames, ActressRenamePlan{ID: a.ID, FirstName: a.FirstName, LastName: a.LastName, JapaneseName: a.JapaneseName, ThumbURL: a.ThumbURL, ThumbEdited: actressThumbEdited(a)})
	}

	// Sanitize crop geometry against the first family file with a movie.
	var have bool
	var curPosterURL, curCoverURL string
	var curShouldCrop bool
	for _, fp := range filePaths {
		cur, err := m.pe.store.GetMovieResult(fp)
		if err != nil || cur == nil || cur.Movie == nil {
			continue
		}
		// Preserve server-owned Original* reset baselines omitted by clients.
		if movie.Poster.OriginalPosterURL == "" && movie.Poster.OriginalShouldCropPoster == nil {
			movie.Poster.OriginalPosterURL = cur.Movie.Poster.OriginalPosterURL
			movie.Poster.OriginalCroppedPosterURL = cur.Movie.Poster.OriginalCroppedPosterURL
			movie.Poster.OriginalShouldCropPoster = cur.Movie.Poster.OriginalShouldCropPoster
		}
		backupCoverOriginal(cur.Movie, movie)
		// Preserve stored content_id when omitted from the payload.
		if movie.ContentID == "" && cur.Movie.ContentID != "" {
			movie.ContentID = cur.Movie.ContentID
		}
		have = true
		curPosterURL = cur.Movie.Poster.PosterURL
		curCoverURL = cur.Movie.Poster.CoverURL
		curShouldCrop = cur.Movie.Poster.ShouldCropPoster
		break
	}
	if !m.resolveRecrop || movie.Poster.PosterCropBounds == nil {
		sanitizePosterCropGeometry(movie, have, curPosterURL, curCoverURL, curShouldCrop)
	}

	candidates := m.mutateCandidates(filePaths, func(mv *models.Movie) {})
	if len(candidates) == 0 {
		return fmt.Errorf("%w: %s", ErrMovieFamilyEmpty, m.movieID)
	}
	// Capture pre-edit identity before candidates alias the incoming movie pointer.
	canonicalOldPosterID := m.movieID
	prevRevision := uint64(0)
	ownerResultID := ""
	if res := fileFirstMovieResult(m, filePaths); res != nil && res.Movie != nil && res.Movie.ID != "" {
		canonicalOldPosterID = res.Movie.ID
		prevRevision = res.Revision
		// Take pin, identity, and revision from the same result so movie-less siblings cannot skew arbitration.
		ownerResultID = res.ResultID
	}
	sourceChanged := have && effectivePosterSourceOf(movie.Poster.PosterURL, movie.Poster.CoverURL) != effectivePosterSourceOf(curPosterURL, curCoverURL)
	if movie != nil {
		// Validate and trim unconditionally before any DB/envelope or fs relocation.
		newID := strings.TrimSpace(movie.ID)
		if newID != "" && !poster.IsSafePosterFileID(newID) {
			return &EditAdmissionConflictError{Message: fmt.Sprintf("movie ID %q is not a safe file name for rekey relocation", newID)}
		}
		movie.ID = newID
	}
	stalePosterID := ""
	if sourceChanged {
		if mr, _ := m.pe.store.FindMovieResultForMovieID(m.movieID); mr != nil && mr.Movie != nil && mr.Movie.ID != "" {
			stalePosterID = mr.Movie.ID
		} else {
			stalePosterID = m.movieID
		}
		if movie != nil && movie.Poster.CroppedPosterURL != "" && movie.Poster.PosterCropBounds == nil {
			movie.Poster.CroppedPosterURL = ""
		}
	}

	// Alias the live movie pointer so Upsert's in-place actress normalization flows to envelope and publish.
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
	// Relocate poster pair before commit so failed moves leave DB untouched and
	// failed commits roll back via reverse renames. Unsafe legacy IDs skip relocation.
	canonicalPairSafe := poster.IsSafePosterFileID(canonicalOldPosterID)
	if !canonicalPairSafe {
		logging.Warnf("poster rekey relocation skipped: stored canonical ID %q is not a safe file name", canonicalOldPosterID)
	}
	// Block same-family commits while a poster witness is unresolved so revision advances cannot mis-arbitrate it.
	if err := posterWitnessFence(m.pe.currentEnv(), canonicalOldPosterID); err != nil {
		return err
	}
	var relocatedPosterPair []struct{ src, dst string }
	relocatedNewID, relocatedJobID := "", ""
	rekeyWitnessPath := ""
	trOld := strings.TrimSpace(canonicalOldPosterID)
	relocateArmed := func(env *posterEditEnv, dir, newID string) bool {
		// Case-only rekeys still need renaming on case-sensitive filesystems.
		if strings.EqualFold(newID, trOld) {
			ciProbe := env.ciProbe
			if ciProbe == nil {
				ciProbe = fscase.NewFSCaseCache(env.fs).IsCaseInsensitive
			}
			if ciProbe(dir) {
				return false
			}
		}
		return true
	}
	if newID := strings.TrimSpace(movie.ID); newID != "" && canonicalPairSafe && newID != trOld {
		if env := m.pe.currentEnv(); env != nil && env.fs != nil && env.tempDir != "" && env.jobID != "" {
			dir := filepath.Join(env.tempDir, "posters", env.jobID)
			if relocateArmed(env, dir, newID) {
				// Write durable rekey witness before the first rename for crash reconciliation.
				witnessPath := filepath.Join(dir, poster.RekeyWitnessPrefix+canonicalOldPosterID+witnessJSONExt)
				// Reject if newID is referenced by any unresolved rekey witness.
				if hit, derr := poster.HasPendingRekeyWitness(env.fs, dir, newID); derr != nil {
					return fmt.Errorf("poster rekey destination check: %w", derr)
				} else if hit {
					return &EditAdmissionConflictError{Message: fmt.Sprintf("poster rekey destination %s has an unresolved witness — restart to reconcile", newID)}
				}
				// Refuse relocation if another family still shares the old canonical ID.
				for _, sib := range m.pe.store.SnapshotData().Results {
					if sib == nil || sib.Movie == nil || !strings.EqualFold(strings.TrimSpace(sib.Movie.ID), canonicalOldPosterID) {
						continue
					}
					famAlias := strings.TrimSpace(sib.FileMatchInfo.MovieID)
					if famAlias == "" || strings.EqualFold(famAlias, m.movieID) {
						continue
					}
					return &EditAdmissionConflictError{Message: fmt.Sprintf("poster pair %s is shared with family %s — rekey refused while a sibling references it", canonicalOldPosterID, famAlias)}
				}
				// Check destination for in-flight rescrapes (source was covered by posterWitnessFence).
				inFlight2, bErr2 := poster.HasParkedRescrapeConflict(env.fs, dir, newID)
				if bErr2 != nil {
					return fmt.Errorf("poster rekey backup-scan %s: %w", dir, bErr2)
				}
				if inFlight2 {
					return &EditAdmissionConflictError{Message: fmt.Sprintf("poster rekey target %s has an in-flight rescrape — retry after it completes", newID)}
				}
				if err := env.fs.MkdirAll(dir, 0o755); err != nil {
					return fmt.Errorf("poster rekey witness dir %s: %w", dir, err)
				}
				if err := poster.WriteWitnessAtomic(env.fs, witnessPath, "poster rekey witness", poster.RekeyWitness{OldID: canonicalOldPosterID, NewID: newID, PrevRevision: prevRevision, ResultID: ownerResultID}); err != nil {
					return err
				}
				rekeyWitnessPath = witnessPath
				failedErr := error(nil)
				for _, suffix := range []string{fullImageSuffix, jpgExtension} {
					src := filepath.Join(dir, canonicalOldPosterID+suffix)
					dst := filepath.Join(dir, newID+suffix)
					if _, err := env.fs.Stat(src); err != nil {
						if errors.Is(err, afero.ErrFileNotFound) {
							continue
						}
						// Abort on transient source stat errors so partial renames roll back cleanly.
						failedErr = fmt.Errorf("poster rekey source stat %s: %w", src, err)
						break
					}
					if _, err := env.fs.Stat(dst); err == nil {
						failedErr = fmt.Errorf("poster target %s already exists", dst)
						break
					} else if !errors.Is(err, afero.ErrFileNotFound) {
						// Only confirmed absence permits renaming into dst on replace-on-rename filesystems.
						failedErr = fmt.Errorf("poster rekey target stat %s: %w", dst, err)
						break
					}
					if err := env.fs.Rename(src, dst); err != nil {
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
	}
	// Rewrite temp-poster URLs pre-commit so restarted sessions don't point at old-ID paths.
	if relocatedNewID != "" {
		movie.Poster.CroppedPosterURL = poster.RewriteTempPosterURL(movie.Poster.CroppedPosterURL, relocatedJobID, canonicalOldPosterID, relocatedNewID)
		movie.Poster.OriginalCroppedPosterURL = poster.RewriteTempPosterURL(movie.Poster.OriginalCroppedPosterURL, relocatedJobID, canonicalOldPosterID, relocatedNewID)
	}

	// Write eviction witness before commit so crashes never strand the stale pair unrecorded.
	evictWitnessPath := ""
	if stalePosterID != "" {
		if env := m.pe.currentEnv(); env != nil && env.fs != nil && env.tempDir != "" && env.jobID != "" {
			dir := filepath.Join(env.tempDir, "posters", env.jobID)
			// Name the post-relocation identity when a rekey already moved the pair.
			evictID := stalePosterID
			if len(relocatedPosterPair) > 0 && strings.TrimSpace(movie.ID) != "" {
				evictID = strings.TrimSpace(movie.ID)
			}
			evictWitnessPath, err = writeEvictWitness(env.fs, dir, evictID, effectivePosterSourceOf(movie.Poster.PosterURL, movie.Poster.CoverURL), filePaths[0])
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
	if err != nil && evictWitnessPath != "" {
		if env := m.pe.currentEnv(); env != nil && env.fs != nil {
			sweepEvictionWitness(env.fs, evictWitnessPath)
		}
	}
	if err != nil && (len(relocatedPosterPair) > 0 || rekeyWitnessPath != "") {
		rollbackRelocatedPosterPair(m.pe.currentEnv(), relocatedPosterPair, rekeyWitnessPath)
		return err
	}
	if err == nil && rekeyWitnessPath != "" {
		if env := m.pe.currentEnv(); env != nil && env.fs != nil {
			if rmErr := poster.RemoveWitnessWithRetry(env.fs, rekeyWitnessPath); rmErr != nil && !errors.Is(rmErr, afero.ErrFileNotFound) {
				logging.Warnf("poster rekey witness sweep %s: %v", rekeyWitnessPath, rmErr)
			}
		}
	}
	if err == nil && stalePosterID != "" {
		evictTarget := stalePosterID
		if len(relocatedPosterPair) > 0 && strings.TrimSpace(movie.ID) != "" {
			evictTarget = strings.TrimSpace(movie.ID)
		}
		m.evictStalePosterPair(evictTarget, evictWitnessPath)
	}
	return err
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
		if rmErr := poster.RemoveWitnessWithRetry(env.fs, witnessPath); rmErr != nil && !errors.Is(rmErr, afero.ErrFileNotFound) {
			logging.Warnf("poster rekey witness sweep %s: %v", witnessPath, rmErr)
		}
	}
}

// ApplyFieldOverride applies a single-field cherry-pick from a scraper source
// and re-attributes provenance. Identity keys (content_id, id) are rejected.
func (m *LockedMovieOps) ApplyFieldOverride(ctx context.Context, resultID, fieldKey, source string) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
	if fieldKey == "content_id" || fieldKey == "id" {
		return nil, nil, &EditAdmissionConflictError{JobID: "", Message: "content-id / id changes must go through rescrape flows"}
	}
	result, filePath, found := m.pe.store.GetFileResultByResultID(resultID)
	if !found || result == nil || result.Movie == nil {
		return nil, nil, fmt.Errorf("%w: %s", ErrMovieFamilyEmpty, resultID)
	}
	// Revalidate family key under lock in case a concurrent PATCH rekeyed this result.
	if result.FileMatchInfo.MovieID != "" && !strings.EqualFold(result.FileMatchInfo.MovieID, m.movieID) {
		return nil, nil, fmt.Errorf("%w: %s now belongs to %s", ErrFamilyRekeyed, resultID, result.FileMatchInfo.MovieID)
	}
	// Block revision advances while a poster witness for this ID is unresolved.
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

	// Write eviction witness pre-commit when the override changes the effective poster source.
	stalePosterID := ""
	evictWitnessPath := ""
	if effectivePosterSourceOf(movie.Poster.PosterURL, movie.Poster.CoverURL) != effectivePosterSourceOf(result.Movie.Poster.PosterURL, result.Movie.Poster.CoverURL) {
		stalePosterID = strings.TrimSpace(result.Movie.ID)
		if stalePosterID == "" {
			stalePosterID = m.movieID
		}
		if !poster.IsSafePosterFileID(stalePosterID) {
			logging.Warnf("override source-change eviction skipped: unsafe poster ID %q", stalePosterID)
			stalePosterID = ""
		}
		// Keep the pair only while another row with the same identity still uses the old source.
		if stalePosterID != "" && m.pe.store != nil {
			oldEffective := effectivePosterSourceOf(result.Movie.Poster.PosterURL, result.Movie.Poster.CoverURL)
			snap := m.pe.store.SnapshotData()
			bysider := ""
			for fp, row := range snap.Results {
				if fp == filePath || row == nil || row.Movie == nil {
					continue
				}
				// Fall back to matcher alias for legacy rows lacking Movie.ID.
				rowID := strings.TrimSpace(row.Movie.ID)
				if rowID == "" {
					rowID = strings.TrimSpace(row.FileMatchInfo.MovieID)
				}
				if !strings.EqualFold(rowID, stalePosterID) {
					continue
				}
				if effectivePosterSourceOf(row.Movie.Poster.PosterURL, row.Movie.Poster.CoverURL) == oldEffective {
					bysider = fp
					break
				}
			}
			if bysider != "" {
				logging.Infof("override source-change eviction skipped for %s: %s still uses the old source", stalePosterID, bysider)
				stalePosterID = ""
			}
		}
		if stalePosterID != "" {
			if env := m.pe.currentEnv(); env != nil && env.fs != nil && env.tempDir != "" && env.jobID != "" {
				dir := filepath.Join(env.tempDir, "posters", env.jobID)
				wp, werr := writeEvictWitness(env.fs, dir, stalePosterID, effectivePosterSourceOf(movie.Poster.PosterURL, movie.Poster.CoverURL), filePath)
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
	// Source or crop-intent change invalidates any pending recrop marker.
	overrideChangedSource := effectivePosterSourceOf(movie.Poster.PosterURL, movie.Poster.CoverURL) != effectivePosterSourceOf(result.Movie.Poster.PosterURL, result.Movie.Poster.CoverURL)
	overrideChangedIntent := movie.Poster.ShouldCropPoster != result.Movie.Poster.ShouldCropPoster
	if overrideChangedSource || overrideChangedIntent {
		clearPosterRecrop(cand)
	}
	// Match post-publication revision so the committed envelope and live state agree.
	cand.Revision = result.Revision + 1
	candidates := map[string]*resultstore.MovieResult{filePath: cand}

	renames := make([]ActressRenamePlan, 0, len(movie.Actresses))
	for _, a := range movie.Actresses {
		if a.ID == 0 {
			continue
		}
		renames = append(renames, ActressRenamePlan{ID: a.ID, FirstName: a.FirstName, LastName: a.LastName, JapaneseName: a.JapaneseName, ThumbURL: a.ThumbURL, ThumbEdited: actressThumbEdited(a)})
	}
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

// ApplyFieldOverrideWithRevisions performs the same locked override and
// captures the family revision map before the keyed section is released.
func (m *LockedMovieOps) ApplyFieldOverrideWithRevisions(ctx context.Context, resultID, fieldKey, source string) (*resultstore.MovieResult, *resultstore.ProvenanceData, map[string]uint64, error) {
	result, prov, err := m.ApplyFieldOverride(ctx, resultID, fieldKey, source)
	if err != nil {
		return nil, nil, nil, err
	}
	return result, prov, m.pe.family().Snapshot(m.movieID), nil
}

// allExcludedTerminal reports whether excluded covers every known result while
// the job is still cancellable. Terminal status is encoded only in the candidate
// envelope so a failed commit never flips live lifecycle state.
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

// ExcludeFamily marks every file of the family excluded and auto-cancels the
// job when nothing remains (legacy ExcludeFile semantics, family-scoped).
// Called under WithMovieEditLock.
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
		var lc *JobLifecycle
		if env != nil {
			lc = env.lifecycle
		}
		if lc == nil {
			return false
		}
		if m.pe.store.IsAllExcluded() {
			// Finish Cancel() if status was flipped to Cancelled without closing the lifecycle.
			lc.mu.RLock()
			markerFlipped := lc.Status == models.JobStatusCancelled && !lc.cancelled
			lc.mu.RUnlock()
			status := lc.GetJobStatus()
			if status == models.JobStatusPending || status == models.JobStatusRunning || markerFlipped {
				lc.Cancel()
				return true
			}
		}
		return false
	}
	if env != nil && env.committer != nil && env.envelope != nil {
		// Encode Cancelled in the candidate envelope atomically; transition live lifecycle post-commit.
		err := env.committer.Commit(ctx, &EditCommitPlan{
			EnvelopeGenerationCommitted: env.generationCommitted,
			EnvelopeFn: func() (*models.Job, error) {
				// Snapshot exclusions under the envelope lock so concurrent family commits are preserved.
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
		// Re-persist whenever cancelled so retries after a failed persist converge the durable row.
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
		// Surface persist failures so callers retry and harden the cancellation.
		if err := env.persistFn(); err != nil {
			_ = cancelled
			return fmt.Errorf("post-exclusion persist: %w", err)
		}
	}
	return nil
}

// excludedSnapshot clones the live excluded map and marks each family path.
func (m *LockedMovieOps) excludedSnapshot(filePaths []string) map[string]bool {
	excluded := map[string]bool{}
	for k, v := range m.pe.store.SnapshotData().Excluded {
		excluded[k] = v
	}
	for _, fp := range filePaths {
		excluded[fp] = true
	}
	return excluded
}

// rejectIdentityChangeLocked rejects foreign-family rekeys and content_id drift
// under the held family key.
func (m *LockedMovieOps) rejectIdentityChangeLocked(filePaths []string, movie *models.Movie) error {
	// Check foreign-family rekeys before the per-file early return below, verifying
	// each hit belongs to another family (matcher alias may differ from Movie.ID).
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
			// Case-exact compare: ContentID is a case-sensitive TEXT PRIMARY KEY.
			sameRow := stored != "" && in == stored
			echoOnEmptyStored := stored == "" && strings.EqualFold(in, strings.TrimSpace(cur.Movie.ID))
			if !sameRow && !echoOnEmptyStored {
				return &EditAdmissionConflictError{Message: "content_id is the movie primary key; identity changes belong to rescrape flows (HTTP 409)"}
			}
		}
		return nil // first family result is authoritative
	}
	return nil
}

func (m *LockedMovieOps) updateMovieSingleLocked(ctx context.Context, filePath string, movie *models.Movie) error {
	if movie == nil {
		return fmt.Errorf("movie is required")
	}
	if strings.TrimSpace(movie.ID) == "" {
		return &EditAdmissionConflictError{Message: "movie ID must not be empty — identity changes belong to rescrape/clear flows"}
	}
	renames := make([]ActressRenamePlan, 0, len(movie.Actresses))
	for _, a := range movie.Actresses {
		if a.ID == 0 {
			continue
		}
		renames = append(renames, ActressRenamePlan{ID: a.ID, FirstName: a.FirstName, LastName: a.LastName, JapaneseName: a.JapaneseName, ThumbURL: a.ThumbURL, ThumbEdited: actressThumbEdited(a)})
	}
	current, err := m.pe.store.GetMovieResult(filePath)
	if err != nil || current == nil {
		return fmt.Errorf("%w: %s", ErrMovieFamilyEmpty, filePath)
	}
	if err := m.rejectIdentityChangeLocked([]string{filePath}, movie); err != nil {
		return err
	}
	// Fence both incoming and stored IDs against unresolved poster witnesses.
	if err := posterWitnessFence(m.pe.currentEnv(), movie.ID); err != nil {
		return err
	}
	if current.Movie != nil && !strings.EqualFold(strings.TrimSpace(current.Movie.ID), strings.TrimSpace(movie.ID)) {
		if err := posterWitnessFence(m.pe.currentEnv(), current.Movie.ID); err != nil {
			return err
		}
	}
	backupCoverOriginal(current.Movie, movie)
	var have bool
	var curPosterURL, curCoverURL string
	var curShouldCrop bool
	if current.Movie != nil {
		have = true
		curPosterURL = current.Movie.Poster.PosterURL
		curCoverURL = current.Movie.Poster.CoverURL
		curShouldCrop = current.Movie.Poster.ShouldCropPoster
	}
	sanitizePosterCropGeometry(movie, have, curPosterURL, curCoverURL, curShouldCrop)
	cand := current.Clone()
	cand.Movie = movie // alias the live pointer: post-Upsert normalization must flow to envelope + publish
	retainMovieAlias(cand, movie.ID)
	cand.Revision = current.Revision + 1
	return m.commitCandidate(ctx, map[string]*resultstore.MovieResult{filePath: cand}, nil, func(plan *EditCommitPlan) {
		plan.UpsertMovie = movie
		plan.Renames = renames
	})
}

// --- Public wrappers (thin: acquire the family key, delegate to cores) ---

// UpdatePosterCrop updates the cropped poster URL and the manual crop geometry.
func (pe *PosterEditor) UpdatePosterCrop(movieID string, croppedURL string, bounds *models.CropBounds, sourceFull bool) error {
	return pe.WithMovieEditLock(movieID, func(m *LockedMovieOps) error {
		return m.UpdatePosterCrop(croppedURL, bounds, sourceFull)
	})
}

// UpdatePosterFromURL updates the poster/cropped poster URL for the family,
// persisting the movie row change when a DB seam is wired.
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
	// PreserveCurrent identifies an unchanged cast echo, not an explicit edit.
	PreserveCurrent bool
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
	if err != nil {
		if database.IsNotFound(err) {
			if guard.KnownPersisted {
				return &EditAdmissionConflictError{Message: "persisted movie missing in database; refresh and retry"}
			}
			return nil
		}
		return err
	}
	if current == nil {
		if guard.KnownPersisted {
			return &EditAdmissionConflictError{Message: "persisted movie missing in database; refresh and retry"}
		}
		return nil
	}
	if guard.PreserveCurrent {
		// Read under the composite edit transaction: credit APIs do not acquire
		// the job's family key, so a pre-transaction read is not authoritative.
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
	// ExpectedResultRevisions enforces multipart CAS across every listed result.
	ExpectedResultRevisions map[string]uint64
}

// UpdateMovieFamily saves a whole-movie edit for every file in the family.
// When movie.ID changes, both old and new keys are locked in lexical order.
func (pe *PosterEditor) UpdateMovieFamily(ctx context.Context, movieID, resultID string, movie *models.Movie, opts FamilySaveOptions) error {
	_, _, err := pe.UpdateMovieFamilyWithEcho(ctx, movieID, resultID, movie, opts)
	return err
}

// UpdateMovieFamilyWithEcho performs UpdateMovieFamily and returns the target
// and family revisions captured inside the same locked section.
func (pe *PosterEditor) UpdateMovieFamilyWithEcho(ctx context.Context, movieID, resultID string, movie *models.Movie, opts FamilySaveOptions) (*uint64, map[string]uint64, error) {
	var echoRev *uint64
	var echoFam map[string]uint64
	err := pe.withKeyedSection(movieID, movie, func(m *LockedMovieOps) error {
		// Re-check family membership under lock in case a concurrent rescrape rekeyed resultID.
		if cur, _, ok := m.pe.store.GetFileResultByResultID(resultID); ok && cur != nil {
			curFam := strings.TrimSpace(cur.FileMatchInfo.MovieID)
			if curFam == "" && cur.Movie != nil {
				curFam = strings.TrimSpace(cur.Movie.ID)
			}
			if curFam != "" && !strings.EqualFold(curFam, strings.TrimSpace(movieID)) {
				return &EditAdmissionConflictError{Message: fmt.Sprintf("result %s moved to family %s during save; retry", resultID, curFam)}
			}
		}
		if opts.PreserveCachedActresses {
			opts.ActressEditGuard = &ActressEditGuard{PreserveCurrent: true}
		}
		if opts.ActressEditGuard != nil {
			if cur, _, ok := m.pe.store.GetFileResultByResultID(resultID); ok && cur != nil {
				opts.ActressEditGuard.KnownPersisted = cur.PersistedMovie
			}
		}
		if opts.ExpectedResultRevision != nil {
			if cur, _, ok := m.pe.store.GetFileResultByResultID(resultID); ok && cur.Revision != *opts.ExpectedResultRevision {
				return &EditAdmissionConflictError{Message: fmt.Sprintf("result revision stale: expected %d, found %d", *opts.ExpectedResultRevision, cur.Revision)}
			}
		}
		for rid, expected := range opts.ExpectedResultRevisions {
			cur, _, ok := m.pe.store.GetFileResultByResultID(rid)
			if !ok || cur == nil {
				return &EditAdmissionConflictError{Message: fmt.Sprintf("result %s vanished for CAS check", rid)}
			}
			if cur.Revision != expected {
				return &EditAdmissionConflictError{Message: fmt.Sprintf("result %s revision stale: expected %d, found %d", rid, expected, cur.Revision)}
			}
		}
		// Reject membership drift when any CAS revision context is supplied.
		if opts.ExpectedResultRevision != nil || len(opts.ExpectedResultRevisions) > 0 {
			// Ensure multipart expected_revisions includes and verifies the target result.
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
				cur, gerr := m.pe.store.GetMovieResult(fp)
				if gerr != nil || cur == nil || cur.ResultID == "" {
					continue
				}
				if _, ok := guardSet[cur.ResultID]; !ok {
					return &EditAdmissionConflictError{Message: fmt.Sprintf("result set of family %s changed during save (unexpected member %s); retry", movieID, cur.ResultID)}
				}
			}
		}
		// Explicit null clears geometry even if a reset baseline restored cropped URL.
		m.resolveRecrop = !opts.CarryCropGeometry && movie != nil && resolvesPosterRecrop("", movie.Poster.PosterCropBounds, movie.Poster.PosterCropSourceFull)
		if opts.CarryCropGeometry && movie != nil && movie.Poster.PosterCropBounds == nil {
			// Read stored geometry inside the locked section, not from pre-lock state.
			if cur, _, ok := m.pe.store.GetFileResultByResultID(resultID); ok && cur.Movie != nil {
				if stored := cur.Movie.Poster.PosterCropBounds; stored != nil {
					b := *stored
					movie.Poster.PosterCropBounds = &b
					movie.Poster.PosterCropSourceFull = cur.Movie.Poster.PosterCropSourceFull
				}
			}
		}
		if opts.PreserveCachedActresses {
			var authoritative []models.Actress
			found := false
			if repo := m.pe.currentMovieRepo(); repo != nil {
				contentID := strings.TrimSpace(movie.ContentID)
				if contentID == "" {
					if current, _, ok := m.pe.store.GetFileResultByResultID(resultID); ok && current != nil && current.Movie != nil {
						contentID = strings.TrimSpace(current.Movie.ContentID)
					}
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
			if !found {
				if current, _, ok := m.pe.store.GetFileResultByResultID(resultID); ok && current != nil && current.Movie != nil {
					authoritative = current.Movie.Actresses
					found = true
				}
			}
			if found {
				movie.Actresses = make([]models.Actress, len(authoritative))
				copy(movie.Actresses, authoritative)
			}
		}
		if err := m.updateMovieFamily(ctx, movie, opts.ActressEditGuard, opts.RenderDisplayTitle); err != nil {
			return err
		}
		if stored, _, ok := m.pe.store.GetFileResultByResultID(resultID); ok && stored != nil {
			rv := stored.Revision
			echoRev = &rv
			famID := strings.TrimSpace(stored.FileMatchInfo.MovieID)
			if famID == "" && stored.Movie != nil {
				famID = strings.TrimSpace(stored.Movie.ID)
			}
			echoFam = m.pe.family().Snapshot(famID)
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

// UpdateMovieSingle saves a whole-movie edit to ONE file, keyed by that
// file's resolved family (plus the incoming ID's key on a rekey).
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
	env := pe.currentEnv()
	if env == nil || env.lifecycle == nil {
		return
	}
	env.lifecycle.mu.RLock()
	status := env.lifecycle.Status
	env.lifecycle.mu.RUnlock()
	if pe.store.IsAllExcluded() &&
		(status == models.JobStatusPending || status == models.JobStatusRunning) {
		env.lifecycle.Cancel()
	}
}

// ExcludeMovieFamily excludes every file of the family as one admitted operation.
func (pe *PosterEditor) ExcludeMovieFamily(ctx context.Context, movieID string) error {
	return pe.WithMovieEditLock(movieID, func(m *LockedMovieOps) error {
		return m.ExcludeFamily(ctx)
	})
}

// ApplyFieldOverride applies a source cherry-pick under the family key, retrying
// on ErrFamilyRekeyed if a concurrent PATCH moves the result.
func (pe *PosterEditor) ApplyFieldOverride(ctx context.Context, resultID, movieID, fieldKey, source string) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
	out, prov, _, err := pe.ApplyFieldOverrideWithRevisions(ctx, resultID, movieID, fieldKey, source)
	return out, prov, err
}

// ApplyFieldOverrideWithRevisions returns the override result and the family
// revision snapshot captured while the same keyed section is still held.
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

// clearPosterCropGeometry drops persisted manual crop geometry from m.
// Called at every flow that replaces the poster source or crop intent so a
// stale crop can never be applied to a different image.
func clearPosterCropGeometry(m *models.Movie) {
	if m == nil {
		return
	}
	m.Poster.PosterCropBounds = nil
	m.Poster.PosterCropSourceFull = false
}

// sanitizePosterCropGeometry clears manual crop geometry unless it is valid
// and both the effective poster source (poster_url or cover_url fallback) and
// crop intent are unchanged.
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

// effectivePosterSourceOf mirrors the downloader's poster source selection:
// poster_url when present, otherwise cover_url.
func effectivePosterSourceOf(posterURL, coverURL string) string {
	if posterURL != "" {
		return posterURL
	}
	return coverURL
}

// backupPosterOriginals snapshots the original poster fields before they are
// overwritten. Either OriginalPosterURL or OriginalShouldCropPoster marks the
// baseline captured so cover-fallback movies (empty poster URL) are not overwritten.
func backupPosterOriginals(movie *models.Movie) {
	if movie.Poster.OriginalPosterURL == "" && movie.Poster.OriginalShouldCropPoster == nil {
		shouldCrop := movie.Poster.ShouldCropPoster
		movie.Poster.OriginalPosterURL = movie.Poster.PosterURL
		movie.Poster.OriginalCroppedPosterURL = movie.Poster.CroppedPosterURL
		movie.Poster.OriginalShouldCropPoster = &shouldCrop
	}
}

// backupCoverOriginal preserves the original cover URL across restarts.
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

// establishScrapedBaseline eagerly sets trimmed Original* poster baselines from
// source so Reset returns to the scraped values.
func establishScrapedBaseline(target, source *models.Movie) {
	if target == nil || source == nil {
		return
	}
	posterURL := strings.TrimSpace(source.Poster.PosterURL)
	croppedURL := strings.TrimSpace(source.Poster.CroppedPosterURL)
	target.Poster.OriginalPosterURL = posterURL
	target.Poster.OriginalCroppedPosterURL = croppedURL
	// Leave OriginalShouldCropPoster nil when no poster URL exists so Reset stays disabled.
	if posterURL != "" || croppedURL != "" {
		shouldCrop := source.Poster.ShouldCropPoster
		target.Poster.OriginalShouldCropPoster = &shouldCrop
	} else {
		target.Poster.OriginalShouldCropPoster = nil
	}
	target.Poster.OriginalCoverURL = strings.TrimSpace(source.Poster.CoverURL)
}

// retainMovieAlias updates FileMatchInfo.MovieID only when movieID is non-empty
// so eviction-witness recovery keeps a valid matcher alias.
func retainMovieAlias(cand *resultstore.MovieResult, movieID string) {
	if strings.TrimSpace(movieID) != "" {
		cand.FileMatchInfo.MovieID = movieID
	}
}
