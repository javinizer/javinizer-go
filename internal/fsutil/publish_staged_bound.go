package fsutil

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/afero"
)

// ErrPublishStagedVerify indicates pre-publish identity verification failed; no publish ran and callers must not remove the unproven staged path.
var ErrPublishStagedVerify = errors.New("staged identity proof failed — publish refused untouched")

// ErrPublishStagedClose indicates closing the staged handle failed before publish on legs that must close first (virtual filesystems and Windows).
var ErrPublishStagedClose = errors.New("staged handle close failed before publish")

// ErrPublishStagedIdentityBreak indicates post-publish verification did not prove Dest names the staged inode.
var ErrPublishStagedIdentityBreak = errors.New("destination does not provably name the staged inode after publish")

// ErrPublishStagedForeignOccupant indicates a NoReplace post-publish mismatch occupant could not be tied to this publish and was preserved byte-intact.
var ErrPublishStagedForeignOccupant = errors.New("destination occupant is neither the recorded window plant nor the staged inode")

// ErrPublishStagedIdentityIndeterminate indicates a post-publish lookup could not prove which object Dest names (retained for classifier compatibility; always joined with ErrPublishStagedIdentityBreak).
var ErrPublishStagedIdentityIndeterminate = errors.New("post-publish destination identity is indeterminate")

// ErrPublishStagedExhausted indicates staged-name substitution exhausted PublishStagedBoundAttempts.
var ErrPublishStagedExhausted = errors.New("staged-name substitution outlasted the bounded republish budget")

// PublishStagedBoundAttempts bounds the POSIX restage/republish loop.
const PublishStagedBoundAttempts = 3

var publishStagedBoundRestream = func(src afero.File, dst io.Writer) error {
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return err
	}
	_, err := io.Copy(dst, src)
	return err
}

var publishStagedBoundDestLstat = os.Lstat

// StagedPublish carries parameters for one PublishStagedBound invocation.
type StagedPublish struct {
	FS             afero.Fs
	Publish        func(afero.Fs, string, string) error
	NoReplace      bool
	Staged         string
	Handle         afero.File
	Dest           string
	Atime, Mtime   time.Time
	ApplyTimes     bool
	Suffix         string
	NextOrdinal    func() uint64
	ModeBestEffort bool
}

// PublishStagedBound runs p's staging tail with identity bound across publish and always closes p.Handle.
func PublishStagedBound(p StagedPublish) error {
	_, err := PublishStagedBoundInfo(p)
	return err
}

// PublishStagedBoundInfo runs PublishStagedBound and returns the published destination's post-publish FileInfo (os.SameFile-bound to the staged inode) on POSIX and Windows.
func PublishStagedBoundInfo(p StagedPublish) (os.FileInfo, error) {
	if _, ok := osStagingHandle(p.FS, p.Handle); !ok {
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
