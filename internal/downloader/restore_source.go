package downloader

import (
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
)

// ErrRestoreSourceRefused identifies a rollback source that is not safe to
// open as a regular, non-symlink file.
var ErrRestoreSourceRefused = fsutil.ErrRestoreSourceRefused

// RestoreSourceRefusedError describes a rollback source refusal without
// losing the errors.Is classification callers use for safe retry posture.
type RestoreSourceRefusedError = fsutil.RestoreSourceRefusedError

func refuseRestoreSource(backup, reason string) error {
	logging.Warnf("downloader rollback restore refused for backup %s: %s; backup and journal retained", backup, reason)
	return &RestoreSourceRefusedError{Backup: backup, Reason: reason}
}
