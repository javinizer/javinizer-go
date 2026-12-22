package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func envPosterDir(env *posterEditEnv) (afero.Fs, string, bool) {
	if env == nil || env.fs == nil || env.tempDir == "" || env.jobID == "" {
		return nil, "", false
	}
	return env.fs, poster.TempPosterDir(env.tempDir, env.jobID), true
}

func sweepRekeyWitness(fs afero.Fs, witnessPath string) {
	if rmErr := poster.RemoveWitnessWithRetry(fs, witnessPath); rmErr != nil && !errors.Is(rmErr, afero.ErrFileNotFound) {
		logging.Warnf("poster rekey witness sweep %s: %v", witnessPath, rmErr)
	}
}

func sendJobEvent(b progressBroadcaster, jobID models.JobID, movieID string, phase JobEventPhase, step JobEventStep, progress float64, msg string, ts time.Time) {
	b.Send(JobEvent{
		JobID:     jobID,
		MovieID:   movieID,
		Phase:     phase,
		Step:      step,
		Progress:  progress,
		Message:   msg,
		Timestamp: ts,
	})
}

func effectiveResultMovieID(r *resultstore.MovieResult) string {
	if r != nil {
		if r.Movie != nil {
			if id := strings.TrimSpace(r.Movie.ID); id != "" {
				return id
			}
		}
		if id := strings.TrimSpace(r.FileMatchInfo.MovieID); id != "" {
			return id
		}
	}
	return ""
}

func effectiveFamilyMovieID(r *resultstore.MovieResult) string {
	if r == nil {
		return ""
	}
	if id := strings.TrimSpace(r.FileMatchInfo.MovieID); id != "" {
		return id
	}
	if r.Movie != nil {
		return strings.TrimSpace(r.Movie.ID)
	}
	return ""
}

func stripPosterSuffix(name string) string {
	if strings.HasSuffix(name, fullImageSuffix) {
		return strings.TrimSuffix(name, fullImageSuffix)
	}
	return strings.TrimSuffix(name, jpgExtension)
}

func posterPairNames(id string) [2]string {
	return [2]string{id + fullImageSuffix, id + jpgExtension}
}

func extractTailNonce(name string) string {
	if i1 := strings.LastIndexByte(name, '.'); i1 >= 0 {
		if i0 := strings.LastIndexByte(name[:i1], '.'); i0 >= 0 {
			return name[i0+1:]
		}
	}
	return ""
}

func removeParkedFile(fs afero.Fs, parked string) bool {
	if err := fs.Remove(parked); err != nil {
		logging.Warnf("parked backup sweep %s: %v", parked, err)
		return false
	}
	return true
}

func restoreParkedFile(fs afero.Fs, parked, canonPath string) bool {
	if err := fs.Rename(parked, canonPath); err != nil {
		logging.Warnf("parked backup restore %s→%s: %v", parked, canonPath, err)
		return false
	}
	return true
}

func removeIgnoreMissing(fs afero.Fs, path, label string) bool {
	if err := fs.Remove(path); err != nil && !os.IsNotExist(err) {
		logging.Warnf("%s %s: %v", label, path, err)
		return false
	}
	return true
}

func sweepWitnessFile(fs afero.Fs, wpath, kind string) bool {
	return removeIgnoreMissing(fs, wpath, kind+" witness sweep")
}

func (c *TempDirCleaner) loadJobResults(ctx context.Context, jobID string, onFindErr func(error)) (map[string]*resultstore.MovieResult, bool) {
	if c.jobRepo == nil {
		return nil, false
	}
	job, jerr := c.jobRepo.FindByID(ctx, jobID)
	if jerr != nil {
		if onFindErr != nil {
			onFindErr(jerr)
		}
		return nil, false
	}
	var results map[string]*resultstore.MovieResult
	if job != nil {
		res, ok := arbitrateResults(job)
		if !ok {
			return nil, false
		}
		results = res
	}
	return results, true
}

func loadWitnessForReconcile[W any](
	c *TempDirCleaner,
	ctx context.Context,
	jobID, wpath, kind string,
	valid func(*W) bool,
	safe func(*W) bool,
	missingJobWarn bool,
) (*W, map[string]*resultstore.MovieResult, bool) {
	data, err := afero.ReadFile(c.fs, wpath)
	var w W
	if err != nil || json.Unmarshal(data, &w) != nil || !valid(&w) {
		logging.Warnf("%s witness %s unreadable/corrupt — left in place", kind, wpath)
		return nil, nil, false
	}
	if !safe(&w) {
		logging.Warnf("%s witness %s carries unsafe id fields — left in place", kind, wpath)
		return nil, nil, false
	}
	results, ok := c.loadJobResults(ctx, jobID, func(jerr error) {
		if missingJobWarn || !errors.Is(jerr, database.ErrNotFound) {
			logging.Warnf("%s reconcile: job %s lookup failed: %v", kind, jobID, jerr)
		}
	})
	if !ok {
		return nil, nil, false
	}
	return &w, results, true
}

func actressRenamePlans(actresses []models.Actress, preserveCurrent bool) []ActressRenamePlan {
	renames := make([]ActressRenamePlan, 0, len(actresses))
	for _, a := range actresses {
		if preserveCurrent || a.ID == 0 {
			continue
		}
		renames = append(renames, ActressRenamePlan{
			ID: a.ID, FirstName: a.FirstName, LastName: a.LastName,
			JapaneseName: a.JapaneseName, ThumbURL: a.ThumbURL, ThumbEdited: a.ThumbEdited,
		})
	}
	return renames
}

func recordHistoryWithCtx(repo database.HistoryRepositoryInterface, ctxFn func() (context.Context, context.CancelFunc), h models.History) {
	if repo == nil {
		return
	}
	ctx, cancel := ctxFn()
	defer cancel()
	recordHistory(ctx, repo, h)
}

func pickEdited[T comparable](dst *T, base, live T) {
	if live != base {
		*dst = live
	}
}

func witnessResultCommitted(results map[string]*resultstore.MovieResult, resultID, posterID string, prevRev uint64, match func(*models.PosterState) bool) bool {
	for _, r := range results {
		if r != nil && r.ResultID == resultID && r.Movie != nil &&
			strings.EqualFold(r.Movie.ID, posterID) && match(&r.Movie.Poster) && r.Revision > prevRev {
			return true
		}
	}
	return false
}
