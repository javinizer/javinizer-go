package fsutil

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/afero"
)

// PublishStagedBound keeps the staged file handle open across publish to close
// the verify→publish substitution window:
//
//  1. After a successful publish, verify Dest matches the handle's inode (os.SameFile).
//  2. On mismatch, restage from the open handle into a fresh O_EXCL name and
//     retry up to PublishStagedBoundAttempts.
//  3. For NoReplace publishes, preserve any post-publish mismatch occupant
//     (ErrPublishStagedForeignOccupant) and surface ErrPublishCollision verbatim.
//  4. On exhaustion, indeterminate lookups, or Windows identity breaks, return
//     typed errors so callers retain their backup.

// ErrPublishStagedVerify indicates pre-publish identity verification failed;
// no publish ran and callers must not remove the unproven staged path.
var ErrPublishStagedVerify = errors.New("staged identity proof failed — publish refused untouched")

// ErrPublishStagedClose indicates closing the staged handle failed before
// publish on legs that must close first (virtual filesystems and Windows).
var ErrPublishStagedClose = errors.New("staged handle close failed before publish")

// ErrPublishStagedIdentityBreak indicates post-publish verification did not
// prove Dest names the staged inode. Callers must retain their backup.
var ErrPublishStagedIdentityBreak = errors.New("destination does not provably name the staged inode after publish")

// ErrPublishStagedForeignOccupant indicates a NoReplace post-publish mismatch
// occupant could not be tied to this publish and was preserved byte-intact.
// Always joined with ErrPublishStagedIdentityBreak.
var ErrPublishStagedForeignOccupant = errors.New("destination occupant is neither the recorded window plant nor the staged inode")

// ErrPublishStagedIdentityIndeterminate indicates a post-publish lookup could
// not prove which object Dest names (retained for classifier compatibility;
// always joined with ErrPublishStagedIdentityBreak).
var ErrPublishStagedIdentityIndeterminate = errors.New("post-publish destination identity is indeterminate")

// ErrPublishStagedExhausted indicates staged-name substitution exhausted
// PublishStagedBoundAttempts. Always joined with ErrPublishStagedIdentityBreak.
var ErrPublishStagedExhausted = errors.New("staged-name substitution outlasted the bounded republish budget")

// PublishStagedBoundAttempts bounds the POSIX restage/republish loop.
const PublishStagedBoundAttempts = 3

// publishStagedBoundRestream is a test seam for restaging seek+copy failures.
var publishStagedBoundRestream = func(src afero.File, dst io.Writer) error {
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return err
	}
	_, err := io.Copy(dst, src)
	return err
}

// publishStagedBoundDestLstat is a test seam for os.Lstat because chmod-based
// lookup denial silently succeeds as root in CI.
var publishStagedBoundDestLstat = os.Lstat

// StagedPublish carries parameters for one PublishStagedBound invocation.
type StagedPublish struct {
	// FS is the target filesystem. Identity binding runs only on the real
	// OsFs with a native descriptor; virtual/wrapper filesystems use CloseStaged + Publish.
	FS afero.Fs
	// Publish is the path-based publish function (ReplaceFile or PublishNoReplace).
	Publish func(afero.Fs, string, string) error
	// NoReplace reports that Publish is no-replace and Dest was proven absent.
	// Post-publish mismatch occupants are preserved byte-intact and
	// ErrPublishCollision surfaces verbatim instead of displacing a winner.
	NoReplace bool
	// Staged and Handle are the O_EXCL staging path and open handle; Dest is the target.
	Staged string
	Handle afero.File
	Dest   string
	// Atime, Mtime, and ApplyTimes mirror CloseStaged. On real OsFs they apply
	// through the open handle; ENOSYS platforms skip times and surface
	// ErrPublishCompleted rather than touching Dest by name.
	Atime, Mtime time.Time
	ApplyTimes   bool
	// Suffix and NextOrdinal name fresh O_EXCL files when restaging from Handle.
	Suffix         string
	NextOrdinal    func() uint64
	ModeBestEffort bool
}

// PublishStagedBound runs p's staging tail with identity bound across publish
// and always closes p.Handle. Callers must check errors.Is(err, ErrPublishCompleted)
// before removing p.Staged, and must never remove p.Staged on ErrPublishStagedVerify.
func PublishStagedBound(p StagedPublish) error {
	_, err := PublishStagedBoundInfo(p)
	return err
}

// PublishStagedBoundInfo runs PublishStagedBound and returns the published
// destination's post-publish FileInfo (os.SameFile-bound to the staged inode)
// on POSIX and Windows. It returns nil on virtual filesystems and on ENOSYS
// platforms where times are skipped with ErrPublishCompleted.
func PublishStagedBoundInfo(p StagedPublish) (os.FileInfo, error) {
	if _, ok := osStagingHandle(p.FS, p.Handle); !ok {
		// Virtual/wrapper leg: no handle identity; mem handles re-stamp at Close.
		if err := CloseStaged(p.FS, p.Staged, p.Handle, p.Atime, p.Mtime, p.ApplyTimes); err != nil {
			var timesErr *StagingTimesError
			if errors.As(err, &timesErr) {
				return nil, err
			}
			return nil, fmt.Errorf("%w: %s: %w", ErrPublishStagedClose, p.Staged, err)
		}
		return nil, p.Publish(p.FS, p.Staged, p.Dest)
	}
	return publishStagedBoundOS(p)
}
