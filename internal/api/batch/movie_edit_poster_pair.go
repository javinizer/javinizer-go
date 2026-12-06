// movie_edit_poster_pair.go — poster preview-pair lifecycle & identity helpers,
// extracted from movie_edit.go to keep that handler file under the 700-line
// internal/api size guardrail. Concern: full/cropped poster file bytes plus
// result-identity resolution around staged promote/rollback (D4 durable-bytes).
package batch

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

// posterPairBackup snapshots the temp poster pair (<posterID>.jpg and
// <posterID>-full.jpg) so a failed commit can restore the previous bytes
// (POSTER-WRITE-HARDENING D4 applies to served asset bytes too — codex P4-B).
// Plain os ops: the poster manager writes these paths via OsFs in production
// and the crop tests exercise them through the test chdir trick.
type posterPairBackup struct {
	fs            afero.Fs
	dir           string
	fullPath      string
	croppedPath   string
	fullBytes     []byte
	croppedBytes  []byte
	fullExisted   bool
	croppedExists bool

	// unreadable marks files that exist but could not be snapshotted (perm /
	// I/O errors). Restore NEVER deletes them (codex r12): remove-if-absent
	// semantics apply only to files that were genuinely absent pre-op.
	fullUnreadable    bool
	croppedUnreadable bool
}

// fs must be the same afero.Fs the PosterManager writes through (codex
// P9-A: a host-os os.Open reads nothing when an injected fs backs the
// manager); callers pass rt.Deps().GetFs().
func backupPosterPair(fs afero.Fs, tempDir, jobID, posterID string) *posterPairBackup {
	if fs == nil {
		fs = afero.NewOsFs()
	}
	b := &posterPairBackup{
		fs:          fs,
		dir:         filepath.Join(tempDir, "posters", jobID),
		fullPath:    filepath.Join(tempDir, "posters", jobID, fmt.Sprintf("%s-full.jpg", posterID)),
		croppedPath: filepath.Join(tempDir, "posters", jobID, fmt.Sprintf("%s.jpg", posterID)),
	}
	fs = b.fs
	if data, err := afero.ReadFile(fs, b.fullPath); err == nil {
		b.fullBytes = data
		b.fullExisted = true
	} else if !os.IsNotExist(err) {
		b.fullUnreadable = true
		logging.Warnf("poster rollback: %s unreadable (%v) — restore will leave it untouched", b.fullPath, err)
	}
	if data, err := afero.ReadFile(fs, b.croppedPath); err == nil {
		b.croppedBytes = data
		b.croppedExists = true
	} else if !os.IsNotExist(err) {
		b.croppedUnreadable = true
		logging.Warnf("poster rollback: %s unreadable (%v) — restore will leave it untouched", b.croppedPath, err)
	}
	return b
}

// restore rewinds the two poster files to their pre-op bytes: existing files
// are rewritten, previously-absent ones are removed. Reports TRUE only when
// every required leg succeeded (codex r48-followup P2): callers must not
// reap the .bak parking or the recovery witness on a partial restore — the
// startup reconciler retries from those markers.
func (b *posterPairBackup) restore() bool {
	complete := true
	if !b.fullExisted && !b.fullUnreadable {
		if err := b.fs.Remove(b.fullPath); err != nil && !os.IsNotExist(err) {
			complete = false
			logging.Warnf("poster rollback: remove %s: %v", b.fullPath, err)
		}
	} else if b.fullExisted {
		if err := afero.WriteFile(b.fs, b.fullPath, b.fullBytes, 0o644); err != nil {
			complete = false
			logging.Warnf("poster rollback: restore %s: %v", b.fullPath, err)
		}
	} else {
		complete = false // unreadable bytes can never be restored
	}
	if !b.croppedExists && !b.croppedUnreadable {
		if err := b.fs.Remove(b.croppedPath); err != nil && !os.IsNotExist(err) {
			complete = false
			logging.Warnf("poster rollback: remove %s: %v", b.croppedPath, err)
		}
	} else if b.croppedExists {
		if err := afero.WriteFile(b.fs, b.croppedPath, b.croppedBytes, 0o644); err != nil {
			complete = false
			logging.Warnf("poster rollback: restore %s: %v", b.croppedPath, err)
		}
	} else {
		complete = false
	}
	return complete
}

// promoteStagedPosterPair atomically renames the staged poster files into
// the canonical <posterID> names (codex r18): callers run this inside the
// family key; a backupPosterPair taken just before covers commit-failure
// rollback.
// promoteStagedPosterPair relocates the staged poster files into the
// canonical <posterID> names and returns `finalize`; callers MUST run
// finalize only AFTER the state commit lands (codex r22: .bak rotation
// survives until the commit witness, so a crash can be reconciled).
func promoteStagedPosterPair(fs afero.Fs, tempDir, jobID, stageID, posterID string) (finalize func(), err error) {
	if fs == nil {
		fs = afero.NewOsFs()
	}
	dir := filepath.Join(tempDir, "posters", jobID)
	srcs := []struct{ src, dst string }{
		{filepath.Join(dir, stageID+"-full.jpg"), filepath.Join(dir, posterID+"-full.jpg")},
		{filepath.Join(dir, stageID+".jpg"), filepath.Join(dir, posterID+".jpg")},
	}
	// Promote: park canonical → staged-rename; .bak files persist until the
	// caller's finalize runs at the commit witness. Mid-promote failure
	// reverses whatever was moved (unpark + un-promote) so a partial error
	// leaves the canonical pair untouched and no .bak litter (codex r19+r28).
	var parked []string
	var promoted []string
	rollbackPromote := func() {
		// un-promote the already-installed new bytes (they were never committed)
		for i := len(promoted) - 1; i >= 0; i-- {
			if rbErr := fs.Remove(promoted[i]); rbErr != nil && !os.IsNotExist(rbErr) {
				logging.Warnf("poster promote unpromote %s: %v", promoted[i], rbErr)
			}
		}
		for _, bak := range parked {
			orig := strings.TrimSuffix(bak, ".bak")
			if rbErr := fs.Rename(bak, orig); rbErr != nil {
				logging.Warnf("poster promote un->park %s: %v", bak, rbErr)
			}
		}
	}
	for _, mv := range srcs {
		if _, err := fs.Stat(mv.src); err != nil {
			if os.IsNotExist(err) {
				continue // manager may not have produced this leg
			}
			rollbackPromote()
			return nil, err
		}
		bak := mv.dst + ".bak"
		_ = fs.Remove(bak)
		if _, err := fs.Stat(mv.dst); err == nil {
			if err := fs.Rename(mv.dst, bak); err != nil {
				rollbackPromote()
				return nil, fmt.Errorf("park previous poster %s: %w", mv.dst, err)
			}
			parked = append(parked, bak)
		} else if !os.IsNotExist(err) {
			// codex r51 P2: only ABSENCE permits the rename — on overwrite-
			// replacing filesystems a transient stat error otherwise skips the
			// park and the rename destroys the old bytes with no .bak.
			rollbackPromote()
			return nil, fmt.Errorf("promote target stat %s: %w", mv.dst, err)
		}
		if err := fs.Rename(mv.src, mv.dst); err != nil {
			rollbackPromote()
			return nil, fmt.Errorf("promote staged poster %s: %w", mv.src, err)
		}
		promoted = append(promoted, mv.dst)
	}
	return func() {
		for _, bak := range parked {
			if err := fs.Remove(bak); err != nil && !os.IsNotExist(err) {
				logging.Warnf("poster promote finalize %s: %v", bak, err)
			}
		}
	}, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func promoteWitnessHashes(b *posterPairBackup) map[string]string {
	m := map[string]string{}
	if b == nil {
		return m
	}
	if b.fullExisted {
		m["full"] = sha256Hex(b.fullBytes)
	}
	if b.croppedExists {
		m["crop"] = sha256Hex(b.croppedBytes)
	}
	return m
}

var errPromoteWitnessPending = errors.New("promote witness outstanding")

func writePromoteWitnessGuarded(fs afero.Fs, tempDir, jobID, posterID, srcURL, resultID string, prevRevision uint64, backup *posterPairBackup) (string, error) {
	if fs == nil {
		fs = afero.NewOsFs()
	}
	if backup != nil && (backup.fullUnreadable || backup.croppedUnreadable) {
		return "", fmt.Errorf("poster pair unreadable at backup (full=%v crop=%v) — refusing to witness an unrecoverable promote; retry when the files are readable", backup.fullUnreadable, backup.croppedUnreadable)
	}
	dir := filepath.Join(tempDir, "posters", jobID)
	p := filepath.Join(dir, worker.PromoteWitnessName(posterID))
	if hit, pwErr := worker.HasPendingPromoteWitness(fs, dir, posterID); pwErr != nil {
		return "", fmt.Errorf("promote witness check %s: %w", p, pwErr)
	} else if hit {
		return "", fmt.Errorf("%w for %s — restart to reconcile before retrying", errPromoteWitnessPending, posterID)
	}
	if hit, serr := worker.HasPendingRekeyWitness(fs, dir, posterID); serr != nil {
		return "", fmt.Errorf("rekey witness check: %w", serr)
	} else if hit {
		return "", fmt.Errorf("%w for %s (rekey witness) — restart to reconcile before retrying", errPromoteWitnessPending, posterID)
	}
	if parked, perr := worker.HasParkedRescrapeConflict(fs, dir, posterID); perr != nil {
		return "", perr
	} else if parked {
		return "", fmt.Errorf("%w for %s (in-flight rescrape) — retry after it completes", errPromoteWitnessPending, posterID)
	}
	if cropName, cerr := worker.FindPendingCropWitness(fs, dir, posterID); cerr != nil {
		return "", cerr
	} else if cropName != "" {
		return "", fmt.Errorf("%w for %s (crop witness %s) — restart to reconcile before retrying", errPromoteWitnessPending, posterID, cropName)
	}
	if pending, perr := worker.HasPendingEvictWitness(fs, dir, posterID); perr != nil {
		return "", fmt.Errorf("eviction witness check %s: %w", posterID, perr)
	} else if pending {
		return "", fmt.Errorf("%w for %s (eviction witness) — restart to reconcile before retrying", errPromoteWitnessPending, posterID)
	}
	return writePromoteWitness(fs, tempDir, jobID, posterID, srcURL, resultID, prevRevision, backup)
}

func writePromoteWitness(fs afero.Fs, tempDir, jobID, posterID, srcURL, resultID string, prevRevision uint64, backup *posterPairBackup) (string, error) {
	if fs == nil {
		fs = afero.NewOsFs()
	}
	p := filepath.Join(tempDir, "posters", jobID, worker.PromoteWitnessName(posterID))
	if err := worker.WriteWitnessAtomic(fs, p, "promote witness", worker.PromoteWitness{
		PosterID:     posterID,
		URL:          srcURL,
		ResultID:     resultID,
		PrevRevision: prevRevision,
		OldSHA:       promoteWitnessHashes(backup),
	}); err != nil {
		return "", err
	}
	return p, nil
}

func removePromoteWitness(fs afero.Fs, p string) {
	if fs == nil {
		fs = afero.NewOsFs()
	}
	if err := worker.RemoveWitnessWithRetry(fs, p); err != nil {
		logging.Warnf("promote witness sweep %s: %v", p, err)
	}
}

var errCropWitnessPending = errors.New("crop witness outstanding")

func writeCropWitnessGuarded(fs afero.Fs, tempDir, jobID string, w worker.CropWitness) (string, error) {
	if fs == nil {
		fs = afero.NewOsFs()
	}
	dir := filepath.Join(tempDir, "posters", jobID)
	if hit, pwErr := worker.HasPendingPromoteWitness(fs, dir, w.PosterID); pwErr != nil {
		return "", fmt.Errorf("crop witness scan %s: %w", worker.PromoteWitnessName(w.PosterID), pwErr)
	} else if hit {
		return "", fmt.Errorf("%w for %s (fence: promote witness) — restart to reconcile before retrying", errCropWitnessPending, w.PosterID)
	}
	if hit, serr := worker.HasPendingRekeyWitness(fs, dir, w.PosterID); serr != nil {
		return "", fmt.Errorf("crop witness scan: %w", serr)
	} else if hit {
		return "", fmt.Errorf("%w for %s (fence: rekey witness) — restart to reconcile before retrying", errCropWitnessPending, w.PosterID)
	}
	if pending, perr := worker.HasPendingEvictWitness(fs, dir, w.PosterID); perr != nil {
		return "", fmt.Errorf("crop witness scan: eviction probe: %w", perr)
	} else if pending {
		return "", fmt.Errorf("%w for %s (fence: eviction witness) — restart to reconcile before retrying", errCropWitnessPending, w.PosterID)
	}
	if parked, perr := worker.HasParkedRescrapeConflict(fs, dir, w.PosterID); perr != nil {
		return "", perr
	} else if parked {
		return "", fmt.Errorf("%w for %s (fence: in-flight rescrape) — retry after it completes", errCropWitnessPending, w.PosterID)
	}
	conflict, cerr := worker.FindPendingCropWitness(fs, dir, w.PosterID)
	if cerr != nil {
		return "", cerr
	}
	if conflict != "" {
		return "", fmt.Errorf("%w for %s — restart to reconcile before retrying", errCropWitnessPending, w.PosterID)
	}
	return writeCropWitness(fs, tempDir, jobID, w)
}

const cropPromoteMaxAttempts = 3

func promoteCroppedLegWithRetry(fs afero.Fs, tempDir, jobID, stageID, posterID string) error {
	err := promoteCroppedLeg(fs, tempDir, jobID, stageID, posterID)
	for attempt := 1; err != nil && attempt < cropPromoteMaxAttempts; attempt++ {
		err = promoteCroppedLeg(fs, tempDir, jobID, stageID, posterID)
	}
	return err
}

func writeCropWitness(fs afero.Fs, tempDir, jobID string, w worker.CropWitness) (string, error) {
	if fs == nil {
		fs = afero.NewOsFs()
	}
	p := filepath.Join(tempDir, "posters", jobID, worker.CropWitnessName(w.StageID))
	if err := worker.WriteWitnessAtomic(fs, p, "crop witness", w); err != nil {
		return "", err
	}
	return p, nil
}

func removeCropWitness(fs afero.Fs, p string) {
	if fs == nil {
		fs = afero.NewOsFs()
	}
	if err := worker.RemoveWitnessWithRetry(fs, p); err != nil {
		logging.Warnf("crop witness sweep %s: %v", p, err)
	}
}

// promoteCroppedLeg moves the staged cropped poster over the canonical name
// (rename replaces the destination on both OS and in-memory filesystems). It
// runs AFTER the state commit — the byte swap is the observable tail of the
// commit, never its precursor.
func promoteCroppedLeg(fs afero.Fs, tempDir, jobID, stageID, posterID string) error {
	if fs == nil {
		fs = afero.NewOsFs()
	}
	dir := filepath.Join(tempDir, "posters", jobID)
	src := filepath.Join(dir, stageID+".jpg")
	dst := filepath.Join(dir, posterID+".jpg")
	if _, err := fs.Stat(src); err != nil {
		if os.IsNotExist(err) {
			// local codex review P1: the crop manager produced this leg BEFORE the
			// commit, so absence here means the staged bytes vanished — never
			// report success while canonical stays stale behind a committed crop.
			return fmt.Errorf("crop promote source %s missing after commit: %w", src, err)
		}
		return fmt.Errorf("crop promote source stat %s: %w", src, err)
	}
	if err := fs.Rename(src, dst); err != nil {
		return fmt.Errorf("crop promote %s→%s: %w", src, dst, err)
	}
	return nil
}

// cleanupStagedPosterPair removes leftover staged files after a failed
// promote/commit. Callers own the stage namespace (unique per request), so
// no lock is needed.
func cleanupStagedPosterPair(fs afero.Fs, tempDir, jobID, stageID string) {
	if fs == nil {
		fs = afero.NewOsFs()
	}
	dir := filepath.Join(tempDir, "posters", jobID)
	for _, name := range []string{stageID + "-full.jpg", stageID + ".jpg"} {
		if err := fs.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			logging.Warnf("staged poster cleanup %s: %v", name, err)
		}
	}
}

// resolvePosterID resolves the effective poster identifier for a movie within a
// batch job. It starts with the URL parameter movieID, then looks up the movie
// result to use the canonical Movie.ID if available. Returns an error if the
// resolved ID fails safe-filename validation (path traversal check).
func resolvePosterID(lookup resultstore.MovieLookup, movieID string) (string, error) {
	posterID := movieID
	movieResult, _ := lookup.FindMovieResultForMovieID(movieID)
	if movieResult != nil && movieResult.Movie != nil && movieResult.Movie.ID != "" {
		posterID = movieResult.Movie.ID
	}
	if posterID != filepath.Base(posterID) || posterID == "" || posterID == "." {
		return "", fmt.Errorf("invalid movie ID for poster operation")
	}
	return posterID, nil
}

// posterStageSeq makes same-tick stage IDs unique — a process-wide atomic
// suffix, mirroring the worker's rescrapeBackupSeq (codex cloud P2: same-tick
// twin downloads would otherwise write into each other's staged pair, and the
// first lock winner would promote the OTHER request's bytes).
var posterStageSeq atomic.Int64

// nextPosterStageID builds the staged name for an out-of-key poster
// fetch/crop: <posterID>.<kind>-<unixnano-hex>.<seq-hex>.
func nextPosterStageID(posterID, kind string) string {
	return posterID + "." + kind + "-" + fmt.Sprintf("%x.%x", time.Now().UnixNano(), posterStageSeq.Add(1))
}
