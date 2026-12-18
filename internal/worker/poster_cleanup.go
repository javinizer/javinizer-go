package worker

import (
	"path/filepath"
	"strings"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/worker/fscase"
)

// CleanupPosterPaths removes each existing file in paths (defaults to the OS filesystem when fs is nil).
func CleanupPosterPaths(fs afero.Fs, paths []string) {
	if fs == nil {
		fs = afero.NewOsFs()
	}
	for _, posterPath := range paths {
		if _, err := fs.Stat(posterPath); err == nil {
			if err := fs.Remove(posterPath); err != nil {
				logging.Warnf("[Rescrape] Failed to remove old temp poster %s: %v", posterPath, err)
			} else {
				logging.Infof("[Rescrape] Removed old temp poster %s", posterPath)
			}
		}
	}
}

// CleanupMoviePosters removes poster files for movie inside the job's temp directory.
func CleanupMoviePosters(fs afero.Fs, tempDir string, jobID models.JobID, movie *models.Movie) {
	if movie != nil && movie.ID != "" {
		CleanupPosterPaths(fs, []string{
			filepath.Join(tempDir, "posters", jobID.String(), movie.ID+jpgExtension),
			filepath.Join(tempDir, "posters", jobID.String(), movie.ID+fullImageSuffix),
		})
	}
}

// OrphanedPosterPaths builds temp poster paths for movie IDs orphaned by a rescrape.
func OrphanedPosterPaths(orphanedIDs []string, newMovieID string, tempDir string, jobID models.JobID, cache *fscase.FSCaseCache) []string {
	var paths []string
	for _, id := range orphanedIDs {
		if !poster.IsSafePosterFileID(id) {
			logging.Warnf("[Rescrape] orphan sweep skipped unsafe poster ID %q", id)
			continue
		}
		if strings.EqualFold(id, newMovieID) {
			posterDir := filepath.Join(tempDir, "posters", jobID.String())
			if cache == nil || cache.IsCaseInsensitive(posterDir) {
				logging.Infof("[Rescrape] Case change detected (%s → %s), skipping poster cleanup (case-insensitive filesystem)", id, newMovieID)
				continue
			}
			logging.Infof("[Rescrape] Case change detected (%s → %s) on case-sensitive filesystem, cleaning up poster", id, newMovieID)
		}
		paths = append(paths,
			filepath.Join(tempDir, "posters", jobID.String(), id+jpgExtension),
			filepath.Join(tempDir, "posters", jobID.String(), id+fullImageSuffix),
		)
	}
	return paths
}
