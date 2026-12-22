package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

// TempDirCleaner owns the cleanup of stale temp poster directories.
type TempDirCleaner struct {
	fs             afero.Fs
	tempDir        string
	jobRepo        database.JobRepositoryInterface
	admissionProbe AdmissionProbe
}

// NewTempDirCleaner creates a TempDirCleaner with the minimum required dependencies.
func NewTempDirCleaner(fs afero.Fs, tempDir string, jobRepo database.JobRepositoryInterface, opts ...func(*TempDirCleaner)) *TempDirCleaner {
	c := &TempDirCleaner{
		fs:      fs,
		tempDir: tempDir,
		jobRepo: jobRepo,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// CleanupStaleTempDirs removes temp poster directories for jobs that are either.
func (c *TempDirCleaner) CleanupStaleTempDirs(ctx context.Context) (int, error) {
	if c.fs == nil {
		return 0, nil
	}

	postersDir := filepath.Join(c.tempDir, "posters")

	entries, err := afero.ReadDir(c.fs, postersDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("read temp posters dir: %w", err)
	}
	if len(entries) == 0 {
		return 0, nil
	}

	removed := 0

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		jobID := entry.Name()

		if c.processStaleJobDir(ctx, postersDir, jobID, entry) {
			removed++
		}
	}

	return removed, nil
}

func (c *TempDirCleaner) processStaleJobDir(ctx context.Context, postersDir, jobID string, entry os.FileInfo) bool {
	cutoff := time.Now().Add(-24 * time.Hour)
	if c.admissionProbe != nil {
		release, ok := c.admissionProbe(jobID)
		if !ok {
			return false
		}
		defer release()
	}

	shouldRemove := false

	if c.jobRepo != nil {
		job, err := c.jobRepo.FindByID(ctx, jobID)
		if err != nil {
			if errors.Is(err, database.ErrNotFound) {
				shouldRemove = true
			} else {
				logging.Warnf("CleanupStaleTempDirs: lookup failed for job %s: %v", jobID, err)
				return false
			}
		} else if job == nil {
			shouldRemove = true
		} else if isPastActiveStatus(job.Status) {
			terminalTime := latestInactiveTime(job)
			if terminalTime != nil && terminalTime.Before(cutoff) {
				shouldRemove = true
			}
		}
	} else {
		if entry.ModTime().Before(cutoff) {
			shouldRemove = true
		}
	}

	if shouldRemove {
		dirPath := filepath.Join(postersDir, jobID)
		if err := fsutil.AferoRemoveAll(c.fs, dirPath); err != nil {
			logging.Warnf("CleanupStaleTempDirs: failed to remove %s: %v", dirPath, err)
			return false
		}
		logging.Debugf("CleanupStaleTempDirs: removed stale temp dir for job %s", jobID)
		return true
	}
	return false
}

// CleanJobTempDir removes the temp poster directory for the given job ID.
func (c *TempDirCleaner) CleanJobTempDir(id string) {
	if err := poster.ValidateJobID(id); err != nil {
		logging.Warnf("DeleteJob: refusing to clean temp poster dir with invalid job ID: %v", err)
		return
	}
	if c.fs != nil {
		if err := poster.CleanJobTempDir(c.fs, c.tempDir, id); err != nil {
			logging.Warnf("Failed to clean up temp posters for job %s: %v", id, err)
		} else {
			logging.Debugf("[Job %s] Cleaned up temporary poster directory: %s", id, poster.TempPosterDir(c.tempDir, id))
		}
	}
}

// ClearMissingTempPosters clears CroppedPosterURL on each result movie whose cropped temp poster file no longer exists on disk.
func ClearMissingTempPosters(fs afero.Fs, tempDir, jobID string, results map[string]*resultstore.MovieResult) {
	if tempDir == "" {
		return
	}
	toCheck := make([]*resultstore.MovieResult, 0, len(results))
	for _, result := range results {
		if result != nil && result.Movie != nil && result.Movie.Poster.CroppedPosterURL != "" {
			toCheck = append(toCheck, result)
		}
	}
	if len(toCheck) == 0 {
		return
	}
	if fs == nil {
		fs = afero.NewOsFs()
	}
	posterDir := filepath.Join(tempDir, "posters", jobID)

	entries, err := afero.ReadDir(fs, posterDir)
	if err != nil {
		if os.IsNotExist(err) {
			for _, result := range toCheck {
				result.Movie.Poster.CroppedPosterURL = ""
				logging.Debugf("[Job %s] Cleared missing temp poster URL for %s (no poster dir)", jobID, result.Movie.ID)
			}
		}
		return
	}

	existing := make(map[string]bool, len(entries))
	for _, e := range entries {
		existing[e.Name()] = true
	}
	for _, result := range toCheck {
		if !existing[result.Movie.ID+jpgExtension] {
			result.Movie.Poster.CroppedPosterURL = ""
			logging.Debugf("[Job %s] Cleared missing temp poster URL for %s", jobID, result.Movie.ID)
		}
	}
}

var staleCleanupInterval = 24 * time.Hour

// StartStaleTempCleanup starts a background goroutine that periodically cleans up stale temp poster directories.
func (c *TempDirCleaner) StartStaleTempCleanup() chan struct{} {
	interval := staleCleanupInterval
	stop := make(chan struct{})
	go func() {
		if n, err := c.ReconcileRekeyWitnesses(context.Background()); err != nil {
			logging.Warnf("Rekey witness reconciliation failed on startup: %v", err)
		} else if n > 0 {
			logging.Infof("Reversed %d orphaned poster rekey relocation(s)", n)
		}
		if removed, err := c.CleanupStaleTempDirs(context.Background()); err != nil {
			logging.Warnf("Stale temp cleanup failed on startup: %v", err)
		} else if removed > 0 {
			logging.Infof("Cleaned up %d stale temp poster director(ies) on startup", removed)
		}

		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				if removed, err := c.CleanupStaleTempDirs(context.Background()); err != nil {
					logging.Warnf("Stale temp cleanup failed: %v", err)
				} else if removed > 0 {
					logging.Infof("Cleaned up %d stale temp poster director(ies)", removed)
				}
			case <-stop:
				return
			}
		}
	}()
	return stop
}

// CleanupStaleImageCache removes expired entries from the image cache directory.
func CleanupStaleImageCache(fs afero.Fs, tempDir string, ttl time.Duration) (int, error) {
	if ttl <= 0 || fs == nil {
		return 0, nil
	}
	root := filepath.Join(tempDir, "image-cache")
	entries, err := afero.ReadDir(fs, root)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("read image-cache dir: %w", err)
	}
	retentionCutoff := time.Now().Add(-(ttl + max(ttl, 24*time.Hour)))
	cutoff := time.Now().Add(-ttl)
	removed := 0
	for _, shard := range entries {
		if !shard.IsDir() || shard.Name() == ".tmp" {
			continue
		}
		shardPath := filepath.Join(root, shard.Name())
		files, ferr := afero.ReadDir(fs, shardPath)
		if ferr != nil {
			if os.IsNotExist(ferr) {
				continue
			}
			logging.Warnf("CleanupStaleImageCache: failed to read shard %s: %v", shardPath, ferr)
			continue
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			if f.ModTime().Before(retentionCutoff) {
				fp := filepath.Join(shardPath, f.Name())
				info, statErr := fs.Stat(fp)
				if statErr != nil || !info.ModTime().Before(retentionCutoff) {
					continue
				}
				if rerr := fsutil.AferoRemoveAll(fs, fp); rerr != nil {
					logging.Warnf("CleanupStaleImageCache: failed to remove %s: %v", fp, rerr)
				} else {
					removed++
				}
			}
		}
		remaining, rerr := afero.ReadDir(fs, shardPath)
		if rerr == nil && len(remaining) == 0 {
			_ = fs.Remove(shardPath)
		}
	}
	tmpDir := filepath.Join(root, ".tmp")
	tmpEntries, terr := afero.ReadDir(fs, tmpDir)
	if terr == nil {
		for _, f := range tmpEntries {
			if f.IsDir() || !f.ModTime().Before(cutoff) {
				continue
			}
			fp := filepath.Join(tmpDir, f.Name())
			info, statErr := fs.Stat(fp)
			if statErr != nil || !info.ModTime().Before(cutoff) {
				continue
			}
			if rerr := fsutil.AferoRemoveAll(fs, fp); rerr != nil {
				logging.Warnf("CleanupStaleImageCache: failed to remove temp %s: %v", fp, rerr)
			} else {
				removed++
			}
		}
	}
	return removed, nil
}

// EvictImageCacheToSize removes oldest-first entries from {tempDir}/image-cache/ until the total size of shard entries is within limitBytes.
func EvictImageCacheToSize(fs afero.Fs, tempDir string, limitBytes int64, keep ...string) (int64, int, error) {
	if limitBytes <= 0 || fs == nil {
		return 0, 0, nil
	}
	root := filepath.Join(tempDir, "image-cache")
	entries, err := afero.ReadDir(fs, root)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, 0, nil
		}
		return 0, 0, fmt.Errorf("read image-cache dir: %w", err)
	}
	type artifact struct {
		path  string
		mtime time.Time
		size  int64
	}
	var artifacts []artifact
	var total int64
	for _, shard := range entries {
		if !shard.IsDir() || shard.Name() == ".tmp" {
			continue
		}
		files, ferr := afero.ReadDir(fs, filepath.Join(root, shard.Name()))
		if ferr != nil {
			if os.IsNotExist(ferr) {
				continue
			}
			logging.Warnf("EvictImageCacheToSize: failed to read shard %s: %v", shard.Name(), ferr)
			continue
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			artifacts = append(artifacts, artifact{path: filepath.Join(root, shard.Name(), f.Name()), mtime: f.ModTime(), size: f.Size()})
			total += f.Size()
		}
	}
	if total <= limitBytes {
		return total, 0, nil
	}
	sort.Slice(artifacts, func(i, j int) bool { return artifacts[i].mtime.Before(artifacts[j].mtime) })
	keepSet := make(map[string]struct{}, len(keep))
	for _, k := range keep {
		keepSet[k] = struct{}{}
	}
	over := total - limitBytes
	var freed int64
	removed := 0
	for _, a := range artifacts {
		if freed >= over {
			break
		}
		if _, protected := keepSet[a.path]; protected {
			continue
		}
		if rerr := fsutil.AferoRemoveAll(fs, a.path); rerr != nil {
			logging.Warnf("EvictImageCacheToSize: failed to remove %s: %v", a.path, rerr)
			continue
		}
		freed += a.size
		removed++
	}
	return total, removed, nil
}
