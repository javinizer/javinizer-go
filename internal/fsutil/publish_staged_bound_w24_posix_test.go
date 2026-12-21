//go:build !windows

package fsutil

// POSTER-WRITE-HARDENING codex PR#215 wave-24 (coverage fallout of the
// seam-driven wave-30 hardening): the defensive legs of PublishStagedBound
// that no host setup can fail deterministically are replayed through the
// package seams — the restream seam's own seek failure and the
// virtual/wrapper leg's CloseStaged failures. The ENOSYS-deferred
// destination Chtimes failure moved to wave-60, and r12 retired the
// deferred leg itself (see publish_staged_bound_w60_posix_test.go): the
// ENOSYS leg completes the identity-VERIFIED publish with the times
// SKIPPED, classified ErrPublishCompleted rather than a pre-publish
// staging failure — never a pathname Chtimes on the published name.
// The indeterminate post-publish destination lookup itself moved onto
// publishStagedBoundDestLstat (see the wave-30 POSIX companion): chmod
// -based directory denial does not fail for uid 0 and silently reopened
// those legs on root CI hosts.

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func TestPublishStagedBoundRestreamW24_SeekFailurePropagates(t *testing.T) {
	seekErr := errors.New("w24 restream seek failure")
	err := publishStagedBoundRestream(&hookFile{seek: func(int64, int) (int64, error) { return 0, seekErr }}, nil)
	require.ErrorIs(t, err, seekErr)
}

// The virtual/wrapper leg of PublishStagedBound (mem handles carry no
// fd identity) surfaces a CloseStaged *StagingTimesError verbatim — the
// pre-wave-30 times contract rides through the wrapper leg unchanged.
func TestPublishStagedBoundW24_VirtualLegTimesErrorPassthrough(t *testing.T) {
	fs := afero.NewMemMapFs()
	dest := "/out/w24-virtual-times/poster.jpg"
	staged, fh := w30Stage(t, fs, dest, ".rstr", 0o644)
	// Removing the staged name makes the post-close virtual Chtimes fail,
	// which CloseStaged wraps as *StagingTimesError.
	require.NoError(t, fs.Remove(staged))

	published := 0
	err := PublishStagedBound(StagedPublish{
		FS: fs, NoReplace: true,
		Publish: func(f afero.Fs, src, dst string) error { published++; return PublishNoReplace(f, src, dst) },
		Staged:  staged, Handle: fh, Dest: dest,
		Atime: time.Now(), Mtime: time.Now(), ApplyTimes: true,
		Suffix: ".rstr", NextOrdinal: w30Ordinal(4),
	})
	var timesErr *StagingTimesError
	require.ErrorAs(t, err, &timesErr)
	require.NotErrorIs(t, err, ErrPublishStagedClose,
		"a times failure is NOT reclassified as a close failure")
	require.Equal(t, 0, published, "no publish ran after the failed times leg")
}

func TestPublishStagedBoundW24_VirtualLegCloseErrorWrapsTyped(t *testing.T) {
	closeErr := errors.New("w24 staged close failure")
	inner := afero.NewMemMapFs()
	fs := &hookFS{
		Fs: inner,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			fh, err := inner.OpenFile(name, flag, perm)
			if err != nil || !strings.Contains(name, ".rstr.") {
				return fh, err
			}
			return &hookFile{
				File: fh,
				close: func() error {
					_ = fh.Close()
					return closeErr
				},
			}, nil
		},
	}
	dest := "/out/w24-virtual-close/poster.jpg"
	staged, fh := w30Stage(t, fs, dest, ".rstr", 0o644)

	published := 0
	err := PublishStagedBound(StagedPublish{
		FS: fs, NoReplace: true,
		Publish: func(f afero.Fs, src, dst string) error { published++; return PublishNoReplace(f, src, dst) },
		Staged:  staged, Handle: fh, Dest: dest,
		Suffix: ".rstr", NextOrdinal: w30Ordinal(4),
	})
	require.ErrorIs(t, err, ErrPublishStagedClose)
	require.ErrorIs(t, err, closeErr, "the close failure stays unwrap-reachable")
	require.Equal(t, 0, published, "the publish never runs when close fails")
	_, serr := inner.Stat(staged)
	require.NoError(t, serr, "the staged name survives for the caller's cleanup")
}
