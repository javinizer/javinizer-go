package worker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/poster"
)

func (c *TempDirCleaner) reconcileEvictWitness(ctx context.Context, dir, jobID, wpath string) int {
	data, err := afero.ReadFile(c.fs, wpath)
	var w poster.EvictWitness
	if err != nil || json.Unmarshal(data, &w) != nil || w.OldID == "" {
		logging.Warnf("evict witness %s unreadable/corrupt — left in place", wpath)
		return 0
	}
	if !poster.IsSafePosterFileID(w.OldID) {
		logging.Warnf("evict witness %s carries an unsafe id — left in place", wpath)
		return 0
	}
	if c.jobRepo == nil {
		return 0
	}
	job, jerr := c.jobRepo.FindByID(ctx, jobID)
	if jerr != nil {
		logging.Warnf("evict reconcile: job %s lookup failed: %v — witness retained", jobID, jerr)
		return 0
	}
	res, ok := arbitrateResults(job)
	if !ok {
		return 0
	}
	committed := false
	if w.FilePath != "" {
		if r, ok := res[w.FilePath]; ok && r != nil && r.Movie != nil {
			liveID := strings.TrimSpace(r.Movie.ID)
			if liveID == "" {
				liveID = strings.TrimSpace(r.FileMatchInfo.MovieID)
			}
			if strings.EqualFold(liveID, w.OldID) &&
				effectivePosterSourceOf(r.Movie.Poster.PosterURL, r.Movie.Poster.CoverURL) == w.NewSourceURL {
				committed = true
			}
		}
	} else {
		for _, r := range res {
			if r == nil || r.Movie == nil {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(r.Movie.ID), w.OldID) &&
				effectivePosterSourceOf(r.Movie.Poster.PosterURL, r.Movie.Poster.CoverURL) == w.NewSourceURL {
				committed = true
				break
			}
		}
	}
	failed := false
	if committed {
		for _, name := range []string{w.OldID + fullImageSuffix, w.OldID + jpgExtension} {
			if rmErr := c.fs.Remove(filepath.Join(dir, name)); rmErr != nil && !os.IsNotExist(rmErr) {
				failed = true
				logging.Warnf("evict reconcile removal %s: %v", name, rmErr)
			}
		}
		if failed {
			return 0
		}
	}
	if rmErr := c.fs.Remove(wpath); rmErr != nil && !os.IsNotExist(rmErr) {
		logging.Warnf("evict witness sweep %s: %v", wpath, rmErr)
		return 0
	}
	return 1
}
