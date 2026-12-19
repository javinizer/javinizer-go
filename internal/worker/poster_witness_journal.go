package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

const witnessJSONExt = ".json"

type witnessKind uint8

const (
	witnessKindNone witnessKind = iota
	witnessKindRekey
	witnessKindPromote
	witnessKindCrop
	witnessKindEvict
)

func classifyWitnessFile(name string) witnessKind {
	if !strings.HasSuffix(name, witnessJSONExt) {
		return witnessKindNone
	}
	switch {
	case strings.HasPrefix(name, poster.RekeyWitnessPrefix):
		return witnessKindRekey
	case strings.HasPrefix(name, poster.PromoteWitnessPrefix):
		return witnessKindPromote
	case strings.HasPrefix(name, poster.CropWitnessPrefix):
		return witnessKindCrop
	case strings.HasPrefix(name, poster.EvictWitnessPrefix):
		return witnessKindEvict
	default:
		return witnessKindNone
	}
}

func isWitnessFilename(name string) bool {
	return strings.HasPrefix(name, poster.PromoteWitnessPrefix) ||
		strings.HasPrefix(name, poster.RekeyWitnessPrefix) ||
		strings.HasPrefix(name, poster.CropWitnessPrefix) ||
		strings.HasPrefix(name, poster.EvictWitnessPrefix)
}

func markerAnchored(name string) bool {
	return strings.HasPrefix(name, ".inflight-") && poster.HexLowerHexTail(name)
}

func posterWitnessFence(env *posterEditEnv, posterID string) error {
	if env == nil {
		return nil
	}
	return posterWitnessConflict(env.fs, env.tempDir, env.jobID, posterID)
}

func posterWitnessConflict(fs afero.Fs, tempDir, jobID, posterID string) error {
	return checkPosterWitnessConflict(fs, tempDir, jobID, posterID, true)
}

func posterWitnessConflictCore(fs afero.Fs, tempDir, jobID, posterID string) error {
	return checkPosterWitnessConflict(fs, tempDir, jobID, posterID, false)
}

func checkPosterWitnessConflict(fs afero.Fs, tempDir, jobID, posterID string, includeParkedRescrape bool) error {
	if fs == nil || tempDir == "" || jobID == "" || posterID == "" {
		return nil
	}
	dir := poster.TempPosterDir(tempDir, jobID)
	conflict, err := poster.CheckWitnessConflict(fs, dir, posterID, includeParkedRescrape)
	if err != nil {
		return fmt.Errorf("poster %w", err)
	}
	if conflict == nil {
		return nil
	}
	return formatPosterWitnessConflict(posterID, conflict.Kind)
}

func formatPosterWitnessConflict(posterID string, kind poster.WitnessConflictKind) error {
	switch kind {
	case poster.ConflictPromote:
		return &EditAdmissionConflictError{Message: fmt.Sprintf("poster %s promote witness unresolved: restart to reconcile", posterID)}
	case poster.ConflictRekey:
		return &EditAdmissionConflictError{Message: fmt.Sprintf("poster rekey witness unresolved for %s: the previous rekey left stranded moves — restart to reconcile before rekeying again", posterID)}
	case poster.ConflictCrop:
		return &EditAdmissionConflictError{Message: fmt.Sprintf("poster %s crop witness unresolved: restart to reconcile", posterID)}
	case poster.ConflictEvict:
		return &EditAdmissionConflictError{Message: fmt.Sprintf("poster %s has unresolved eviction — restart to reconcile", posterID)}
	case poster.ConflictParkedRescrape:
		return &EditAdmissionConflictError{Message: fmt.Sprintf("poster %s has an in-flight rescrape — retry after it completes", posterID)}
	default:
		return &EditAdmissionConflictError{Message: fmt.Sprintf("poster %s witness unresolved: restart to reconcile", posterID)}
	}
}

func sweepEvictionWitness(fs afero.Fs, wpath string) {
	if err := poster.RemoveWitnessWithRetry(fs, wpath); err != nil {
		logging.Warnf("eviction witness sweep %s: %v", wpath, err)
	}
}

func writeEvictWitness(fs afero.Fs, dir, posterID, newSourceURL, forFilePath string) (string, error) {
	wpath := filepath.Join(dir, poster.EvictWitnessPrefix+url.PathEscape(posterID)+witnessJSONExt)
	if mErr := fs.MkdirAll(dir, 0o755); mErr != nil {
		return "", fmt.Errorf("evict witness dir %s: %w", dir, mErr)
	}
	if err := poster.WriteWitnessAtomic(fs, wpath, "evict witness", poster.EvictWitness{OldID: posterID, NewSourceURL: newSourceURL, FilePath: forFilePath}); err != nil {
		return "", err
	}
	return wpath, nil
}

func arbitrateResults(job *models.Job) (map[string]*resultstore.MovieResult, bool) {
	snap, errs := jobpersist.Decode(job)
	if len(errs) > 0 {
		logging.Warnf("witness arbitration skipped for job %s: results decode failed: %v", job.ID, errs)
		return nil, false
	}
	return snap.Results, true
}

func (c *TempDirCleaner) reconcileRekeyWitness(ctx context.Context, dir, jobID, wpath string) int {
	data, rdErr := afero.ReadFile(c.fs, wpath)
	var w poster.RekeyWitness
	if rdErr != nil || json.Unmarshal(data, &w) != nil || w.OldID == "" || w.NewID == "" {
		logging.Warnf("rekey witness %s unreadable/corrupt — left in place", wpath)
		return 0
	}
	if !poster.IsSafePosterFileID(w.OldID) || !poster.IsSafePosterFileID(w.NewID) {
		logging.Warnf("rekey witness %s carries unsafe id fields — left in place", wpath)
		return 0
	}
	job, jerr := c.jobRepo.FindByID(ctx, jobID)
	switch {
	case errors.Is(jerr, database.ErrNotFound):
		return 0
	case jerr != nil:
		logging.Warnf("rekey reconcile: job %s lookup failed: %v", jobID, jerr)
		return 0
	}
	oldIDPresent := false
	newIDCommitted := false
	var results map[string]*resultstore.MovieResult
	if job != nil {
		if res, ok := arbitrateResults(job); ok {
			results = res
		} else {
			return 0
		}
		for _, r := range results {
			if r == nil || r.Movie == nil {
				continue
			}
			if w.ResultID != "" && r.ResultID != w.ResultID {
				continue
			}
			if r.Movie.ID == w.OldID {
				oldIDPresent = true
			}
			if r.Movie.ID == w.NewID && r.Revision > w.PrevRevision {
				newIDCommitted = true
			}
		}
	}
	reversed := 0
	committed := !oldIDPresent && newIDCommitted
	if !committed {
		reversalClean := true
		for _, sfx := range []string{fullImageSuffix, jpgExtension} {
			newPath := filepath.Join(dir, w.NewID+sfx)
			oldPath := filepath.Join(dir, w.OldID+sfx)
			if _, err := c.fs.Stat(newPath); err != nil {
				if !os.IsNotExist(err) {
					reversalClean = false
					logging.Warnf("rekey reconcile stat %s: %v", newPath, err)
				}
				continue
			}
			if _, err := c.fs.Stat(oldPath); err == nil {
				continue
			} else if !os.IsNotExist(err) {
				reversalClean = false
				logging.Warnf("rekey reconcile stat %s: %v", oldPath, err)
				continue
			}
			if rnErr := c.fs.Rename(newPath, oldPath); rnErr != nil {
				reversalClean = false
				logging.Warnf("rekey reconcile rename back %s→%s: %v", newPath, oldPath, rnErr)
				continue
			}
			reversed++
		}
		if !reversalClean {
			return reversed
		}
	}
	if rmErr := c.fs.Remove(wpath); rmErr != nil && !os.IsNotExist(rmErr) {
		logging.Warnf("rekey witness sweep %s: %v", wpath, rmErr)
	}
	return reversed
}

func collectWitnessedPosterIDs(fs afero.Fs, dir string, entries []os.FileInfo) map[string]struct{} {
	witnessed := map[string]struct{}{}
	addWitnessed := func(id string) {
		if k := strings.ToLower(strings.TrimSpace(id)); k != "" {
			witnessed[k] = struct{}{}
		}
	}
	for _, e := range entries {
		name := e.Name()
		switch classifyWitnessFile(name) {
		case witnessKindPromote:
			base := strings.TrimSuffix(strings.TrimPrefix(name, poster.PromoteWitnessPrefix), witnessJSONExt)
			if id, uerr := url.PathUnescape(base); uerr == nil {
				addWitnessed(id)
			} else {
				addWitnessed(base)
			}
		case witnessKindRekey:
			rawBase := strings.TrimSuffix(strings.TrimPrefix(name, poster.RekeyWitnessPrefix), witnessJSONExt)
			addWitnessed(rawBase)
			if data, rerr := afero.ReadFile(fs, filepath.Join(dir, name)); rerr == nil {
				var w poster.RekeyWitness
				if json.Unmarshal(data, &w) == nil {
					addWitnessed(w.OldID)
					addWitnessed(w.NewID)
				}
			}
		case witnessKindCrop:
			data, rerr := afero.ReadFile(fs, filepath.Join(dir, name))
			if rerr != nil {
				continue
			}
			var cw poster.CropWitness
			if json.Unmarshal(data, &cw) == nil {
				addWitnessed(cw.PosterID)
			}
		case witnessKindEvict:
			base := strings.TrimSuffix(strings.TrimPrefix(name, poster.EvictWitnessPrefix), witnessJSONExt)
			if id, uerr := url.PathUnescape(base); uerr == nil {
				addWitnessed(id)
			} else {
				addWitnessed(base)
			}
			if data, rerr := afero.ReadFile(fs, filepath.Join(dir, name)); rerr == nil {
				var ew poster.EvictWitness
				if json.Unmarshal(data, &ew) == nil {
					addWitnessed(ew.OldID)
				}
			}
		}
	}
	return witnessed
}
