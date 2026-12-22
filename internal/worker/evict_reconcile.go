package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/poster"
)

func (c *TempDirCleaner) reconcileEvictWitness(ctx context.Context, dir, jobID, wpath string) int {
	w, res, ok := loadWitnessForReconcile(c, ctx, jobID, wpath, "evict",
		func(w *poster.EvictWitness) bool { return w.OldID != "" },
		func(w *poster.EvictWitness) bool { return poster.IsSafePosterFileID(w.OldID) },
		true,
	)
	if !ok {
		return 0
	}
	committed := false
	if w.FilePath != "" {
		if r, ok := res[w.FilePath]; ok && r != nil && r.Movie != nil {
			if strings.EqualFold(effectiveResultMovieID(r), w.OldID) &&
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
	if committed {
		failed := false
		for _, name := range posterPairNames(w.OldID) {
			if rmErr := c.fs.Remove(filepath.Join(dir, name)); rmErr != nil && !os.IsNotExist(rmErr) {
				failed = true
				logging.Warnf("evict reconcile removal %s: %v", name, rmErr)
			}
		}
		if failed {
			return 0
		}
	}
	if !sweepWitnessFile(c.fs, wpath, "evict") {
		return 0
	}
	return 1
}
