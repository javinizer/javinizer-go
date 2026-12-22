package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/logging"
)

const exclusiveStagingAttempts = 64

var stagedHandleChmod = func(f *os.File, mode os.FileMode) error { return f.Chmod(mode) }

func stagingModeChangeRefused(err error) bool {
	return errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EOPNOTSUPP)
}

func nativeStagingModeMatches(file afero.File, perm os.FileMode) bool {
	native, ok := file.(*os.File)
	if !ok {
		return false
	}
	info, err := native.Stat()
	return err == nil && info.Mode().IsRegular() &&
		info.Mode()&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) == perm
}

func osStagingHandle(fs afero.Fs, fh afero.File) (*os.File, bool) {
	if _, ok := fs.(*afero.OsFs); !ok {
		return nil, false
	}
	of, ok := fh.(*os.File)
	return of, ok
}

func stagedVirtualModePath(staged string) string { return filepath.Clean(staged) }

// CreateExclusiveStagingFile creates a destination-adjacent staging file and returns its chosen path and open handle.
func CreateExclusiveStagingFile(fs afero.Fs, dest, suffix string, start uint64, mode os.FileMode) (string, afero.File, error) {
	return createExclusiveStagingFile(fs, dest, suffix, start, mode, false)
}

// CreateExclusiveStagingFileModeBestEffort is CreateExclusiveStagingFile for staging files on volumes whose permission model may refuse mode changes (ZFS aclmode=restricted, NFS squash/mapall; issue #367): when chmod is refused outright (stagingModeChangeRefused), the file keeps its filesystem-assigned permissions instead of failing the staging.
func CreateExclusiveStagingFileModeBestEffort(fs afero.Fs, dest, suffix string, start uint64, mode os.FileMode) (string, afero.File, error) {
	return createExclusiveStagingFile(fs, dest, suffix, start, mode, true)
}

func createExclusiveStagingFile(fs afero.Fs, dest, suffix string, start uint64, mode os.FileMode, modeBestEffort bool) (string, afero.File, error) {
	for attempt := uint64(0); attempt < exclusiveStagingAttempts; attempt++ {
		ordinal := start + attempt
		staged := dest + suffix + "." + strconv.FormatUint(ordinal, 16)
		file, err := fs.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_RDWR, mode)
		if err == nil {
			cerr := restoreStagingMode(fs, staged, file, mode.Perm())
			if cerr != nil && modeBestEffort && stagingModeChangeRefused(cerr) {
				logging.Debugf("staging mode change refused for %s (%v); keeping filesystem-assigned permissions", staged, cerr)
				cerr = nil
			}
			if cerr != nil {
				DiscardFailedExclusiveStaging(fs, staged, file)
				return "", nil, fmt.Errorf("apply exclusive staging mode for %s: %w", staged, cerr)
			}
			return staged, file, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", nil, err
		}
	}
	return "", nil, fmt.Errorf("exclusive staging names exhausted for %s%s after %d attempts", dest, suffix, exclusiveStagingAttempts)
}

// DiscardFailedExclusiveStaging is the restoreStagingMode failure leg's cleanup (wave-45, codex P2, PR#215 finding F3), shared with every staged copy-failure leg that used to close+Remove the staged NAME unbound: the staged names are ordinal/PID-shaped (`.rstr.<hex>`, `.dlrarm.<hex>`, `.dlrstr.<hex>` — attacker-observable or near-predictable), so a directory writer renaming the just-created staged name away and planting a substitute inside the close→remove window got ITS object unlinked.
func DiscardFailedExclusiveStaging(fs afero.Fs, staged string, fh afero.File) {
	of, ok := osStagingHandle(fs, fh)
	if !ok {
		_ = fh.Close()
		_ = fs.Remove(staged)
		return
	}
	handleInfo, statErr := of.Stat()
	stagedInfo, lstatErr := os.Lstat(staged)
	_ = of.Close()
	if statErr != nil || lstatErr != nil || handleInfo == nil || stagedInfo == nil {
		logging.Warnf("exclusive staging %s could not be re-proven against its handle after a mode failure (%v/%v) — name left in place (possibly foreign); manual cleanup advised", staged, statErr, lstatErr)
		return
	}
	if !os.SameFile(handleInfo, stagedInfo) {
		logging.Warnf("exclusive staging %s no longer names the handle's inode after a mode failure (foreign substitution) — substitute preserved; manual cleanup advised", staged)
		return
	}
	_ = fs.Remove(staged)
}

// StagingTimesError distinguishes CloseStaged's times-application legs from its handle-close failure so callers keep their distinct pre-wave-29 error texts ("stage restore times" vs "stage restore close" and friends).
type StagingTimesError struct {
	Staged string
	Err    error
}

func (e *StagingTimesError) Error() string {
	return fmt.Sprintf("apply staged times for %s: %v", e.Staged, e.Err)
}

func (e *StagingTimesError) Unwrap() error { return e.Err }

// CloseStaged takes an exclusive staging handle through its exact close-time tail on every filesystem flavor (wave-29, codex P1, PR#215).
func CloseStaged(fs afero.Fs, staged string, fh afero.File, atime, mtime time.Time, applyTimes bool) error {
	timesPending := applyTimes
	if applyTimes {
		if of, ok := osStagingHandle(fs, fh); ok {
			err := stagedHandleChtimes(of.Fd(), atime, mtime)
			switch {
			case err == nil:
				timesPending = false
			case errors.Is(err, syscall.ENOSYS):
			default:
				_ = fh.Close()
				return &StagingTimesError{Staged: staged, Err: err}
			}
		}
	}
	if err := fh.Close(); err != nil {
		return err
	}
	if timesPending {
		if err := fs.Chtimes(stagedVirtualModePath(staged), atime, mtime); err != nil {
			return &StagingTimesError{Staged: staged, Err: err}
		}
	}
	return nil
}
