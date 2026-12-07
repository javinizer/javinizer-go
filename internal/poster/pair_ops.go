package poster

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/logging"
)

// Sentinel errors returned when a guarded witness write is fenced by an unresolved witness.
var (
	ErrPromoteWitnessPending = errors.New("promote witness outstanding")
	ErrCropWitnessPending    = errors.New("crop witness outstanding")
)

const cropPromoteMaxAttempts = 3

var posterStageSeq atomic.Int64

// NextStageID builds a unique staged poster identifier for an out-of-key poster operation.
func NextStageID(posterID, kind string) string {
	return posterID + "." + kind + "-" + fmt.Sprintf("%x.%x", time.Now().UnixNano(), posterStageSeq.Add(1))
}

func defaultFS(fs afero.Fs) afero.Fs {
	if fs == nil {
		return afero.NewOsFs()
	}
	return fs
}

// PairBackup snapshots the canonical full and cropped temp poster bytes for rollback.
type PairBackup struct {
	fs                afero.Fs
	dir               string
	fullPath          string
	croppedPath       string
	fullBytes         []byte
	croppedBytes      []byte
	fullExisted       bool
	croppedExists     bool
	fullUnreadable    bool
	croppedUnreadable bool
}

// BackupPair captures the current full and cropped temp poster bytes for posterID.
func BackupPair(fs afero.Fs, tempDir, jobID, posterID string) *PairBackup {
	fs = defaultFS(fs)
	dir := TempPosterDir(tempDir, jobID)
	b := &PairBackup{
		fs:          fs,
		dir:         dir,
		fullPath:    filepath.Join(dir, posterID+fullPosterSuffix),
		croppedPath: filepath.Join(dir, posterID+croppedPosterSuffix),
	}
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

// Unreadable reports whether either leg existed in an unreadable state at backup time.
func (b *PairBackup) Unreadable() (bool, bool) {
	if b == nil {
		return false, false
	}
	return b.fullUnreadable, b.croppedUnreadable
}

// Hashes returns SHA-256 digests of the captured full and cropped legs.
func (b *PairBackup) Hashes() map[string]string {
	m := map[string]string{}
	if b == nil {
		return m
	}
	if b.fullExisted {
		m["full"] = SHA256Hex(b.fullBytes)
	}
	if b.croppedExists {
		m["crop"] = SHA256Hex(b.croppedBytes)
	}
	return m
}

// Restore rewinds both poster legs to their snapshotted state and reports whether all legs succeeded.
func (b *PairBackup) Restore() bool {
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
		complete = false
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

// StagePairForCrop copies existing canonical poster legs to stageID before running a staged crop.
func StagePairForCrop(fs afero.Fs, tempDir, jobID, posterID, stageID string) error {
	fs = defaultFS(fs)
	dir := TempPosterDir(tempDir, jobID)
	for _, leg := range [][2]string{
		{posterID + fullPosterSuffix, stageID + fullPosterSuffix},
		{posterID + croppedPosterSuffix, stageID + croppedPosterSuffix},
	} {
		data, rerr := afero.ReadFile(fs, filepath.Join(dir, leg[0]))
		if rerr != nil {
			if !os.IsNotExist(rerr) {
				CleanupStagedPair(fs, tempDir, jobID, stageID)
				return fmt.Errorf("poster crop staging source %s: %w", leg[0], rerr)
			}
			continue
		}
		if werr := afero.WriteFile(fs, filepath.Join(dir, leg[1]), data, 0o644); werr != nil {
			CleanupStagedPair(fs, tempDir, jobID, stageID)
			return fmt.Errorf("poster crop staging %s: %w", leg[1], werr)
		}
	}
	return nil
}

// PromoteStagedPair parks canonical poster legs as .bak and promotes staged legs into place.
func PromoteStagedPair(fs afero.Fs, tempDir, jobID, stageID, posterID string) (finalize func(), err error) {
	fs = defaultFS(fs)
	dir := TempPosterDir(tempDir, jobID)
	srcs := []struct{ src, dst string }{
		{filepath.Join(dir, stageID+fullPosterSuffix), filepath.Join(dir, posterID+fullPosterSuffix)},
		{filepath.Join(dir, stageID+croppedPosterSuffix), filepath.Join(dir, posterID+croppedPosterSuffix)},
	}
	var parked []string
	var promoted []string
	rollbackPromote := func() {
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
				continue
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

// PromoteCroppedLegWithRetry promotes a staged cropped poster leg with bounded retries.
func PromoteCroppedLegWithRetry(fs afero.Fs, tempDir, jobID, stageID, posterID string) error {
	err := PromoteCroppedLeg(fs, tempDir, jobID, stageID, posterID)
	for attempt := 1; err != nil && attempt < cropPromoteMaxAttempts; attempt++ {
		err = PromoteCroppedLeg(fs, tempDir, jobID, stageID, posterID)
	}
	return err
}

// PromoteCroppedLeg renames the staged cropped poster leg over its canonical name.
func PromoteCroppedLeg(fs afero.Fs, tempDir, jobID, stageID, posterID string) error {
	fs = defaultFS(fs)
	dir := TempPosterDir(tempDir, jobID)
	src := filepath.Join(dir, stageID+croppedPosterSuffix)
	dst := filepath.Join(dir, posterID+croppedPosterSuffix)
	if _, err := fs.Stat(src); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("crop promote source %s missing after commit: %w", src, err)
		}
		return fmt.Errorf("crop promote source stat %s: %w", src, err)
	}
	if err := fs.Rename(src, dst); err != nil {
		return fmt.Errorf("crop promote %s→%s: %w", src, dst, err)
	}
	return nil
}

// CleanupStagedPair removes leftover staged full and cropped poster files for stageID.
func CleanupStagedPair(fs afero.Fs, tempDir, jobID, stageID string) {
	fs = defaultFS(fs)
	dir := TempPosterDir(tempDir, jobID)
	for _, name := range []string{stageID + fullPosterSuffix, stageID + croppedPosterSuffix} {
		if err := fs.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			logging.Warnf("staged poster cleanup %s: %v", name, err)
		}
	}
}

// WritePromoteWitnessGuarded checks all conflict fences and atomically writes a promote witness.
func WritePromoteWitnessGuarded(fs afero.Fs, tempDir, jobID, posterID, srcURL, resultID string, prevRevision uint64, backup *PairBackup) (string, error) {
	fs = defaultFS(fs)
	if fullUnreadable, cropUnreadable := backup.Unreadable(); fullUnreadable || cropUnreadable {
		return "", fmt.Errorf("poster pair unreadable at backup (full=%v crop=%v) — refusing to witness an unrecoverable promote; retry when the files are readable", fullUnreadable, cropUnreadable)
	}
	dir := TempPosterDir(tempDir, jobID)
	conflict, err := CheckWitnessConflict(fs, dir, posterID, true)
	if err != nil {
		return "", err
	}
	if conflict != nil {
		switch conflict.Kind {
		case ConflictPromote:
			return "", fmt.Errorf("%w for %s — restart to reconcile before retrying", ErrPromoteWitnessPending, posterID)
		case ConflictRekey:
			return "", fmt.Errorf("%w for %s (rekey witness) — restart to reconcile before retrying", ErrPromoteWitnessPending, posterID)
		case ConflictCrop:
			return "", fmt.Errorf("%w for %s (crop witness %s) — restart to reconcile before retrying", ErrPromoteWitnessPending, posterID, conflict.Detail)
		case ConflictEvict:
			return "", fmt.Errorf("%w for %s (eviction witness) — restart to reconcile before retrying", ErrPromoteWitnessPending, posterID)
		case ConflictParkedRescrape:
			return "", fmt.Errorf("%w for %s (in-flight rescrape) — retry after it completes", ErrPromoteWitnessPending, posterID)
		}
	}
	return WritePromoteWitness(fs, tempDir, jobID, posterID, srcURL, resultID, prevRevision, backup)
}

// WritePromoteWitness atomically installs a promote witness for posterID.
func WritePromoteWitness(fs afero.Fs, tempDir, jobID, posterID, srcURL, resultID string, prevRevision uint64, backup *PairBackup) (string, error) {
	fs = defaultFS(fs)
	p := filepath.Join(TempPosterDir(tempDir, jobID), PromoteWitnessName(posterID))
	if err := WriteWitnessAtomic(fs, p, "promote witness", PromoteWitness{
		PosterID:     posterID,
		URL:          srcURL,
		ResultID:     resultID,
		PrevRevision: prevRevision,
		OldSHA:       backup.Hashes(),
	}); err != nil {
		return "", err
	}
	return p, nil
}

// RemovePromoteWitness removes a promote witness best-effort with retry logging.
func RemovePromoteWitness(fs afero.Fs, p string) {
	fs = defaultFS(fs)
	if err := RemoveWitnessWithRetry(fs, p); err != nil {
		logging.Warnf("promote witness sweep %s: %v", p, err)
	}
}

// WriteCropWitnessGuarded checks all conflict fences and atomically writes a crop witness.
func WriteCropWitnessGuarded(fs afero.Fs, tempDir, jobID string, w CropWitness) (string, error) {
	fs = defaultFS(fs)
	dir := TempPosterDir(tempDir, jobID)
	conflict, err := CheckWitnessConflict(fs, dir, w.PosterID, true)
	if err != nil {
		return "", fmt.Errorf("crop witness scan: %w", err)
	}
	if conflict != nil {
		switch conflict.Kind {
		case ConflictPromote:
			return "", fmt.Errorf("%w for %s (fence: promote witness) — restart to reconcile before retrying", ErrCropWitnessPending, w.PosterID)
		case ConflictRekey:
			return "", fmt.Errorf("%w for %s (fence: rekey witness) — restart to reconcile before retrying", ErrCropWitnessPending, w.PosterID)
		case ConflictEvict:
			return "", fmt.Errorf("%w for %s (fence: eviction witness) — restart to reconcile before retrying", ErrCropWitnessPending, w.PosterID)
		case ConflictParkedRescrape:
			return "", fmt.Errorf("%w for %s (fence: in-flight rescrape) — retry after it completes", ErrCropWitnessPending, w.PosterID)
		case ConflictCrop:
			return "", fmt.Errorf("%w for %s — restart to reconcile before retrying", ErrCropWitnessPending, w.PosterID)
		}
	}
	return WriteCropWitness(fs, tempDir, jobID, w)
}

// WriteCropWitness atomically installs a crop witness for w.StageID.
func WriteCropWitness(fs afero.Fs, tempDir, jobID string, w CropWitness) (string, error) {
	fs = defaultFS(fs)
	p := filepath.Join(TempPosterDir(tempDir, jobID), CropWitnessName(w.StageID))
	if err := WriteWitnessAtomic(fs, p, "crop witness", w); err != nil {
		return "", err
	}
	return p, nil
}

// RemoveCropWitness removes a crop witness best-effort with retry logging.
func RemoveCropWitness(fs afero.Fs, p string) {
	fs = defaultFS(fs)
	if err := RemoveWitnessWithRetry(fs, p); err != nil {
		logging.Warnf("crop witness sweep %s: %v", p, err)
	}
}
