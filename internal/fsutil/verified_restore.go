package fsutil

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/logging"
)

// StagedStreamErrorLabels defines caller-specific error prefixes and log prefixes for StreamVerifiedStaged.
type StagedStreamErrorLabels struct {
	StageOpen string
	Copy      string
	Identity  string
	Times     string
	Close     string
	Swap      string
	LogPrefix string
}

// StreamVerifiedStagedSpec configures streaming from an already-open reader into an exclusively staged sibling file followed by handle-bound ownership, times, close, and publish.
type StreamVerifiedStagedSpec struct {
	FS                      afero.Fs
	Src                     io.Reader
	Dest                    string
	Suffix                  string
	Mode                    os.FileMode
	NextOrdinal             func() uint64
	BufferSize              int
	ComputeSHA256           bool
	VerifySHA256            func(hexDigest string) error
	ApplyMetadataFrom       os.FileInfo
	RestoreOwnershipFn      func(afero.Fs, afero.File, os.FileInfo)
	Publish                 func(afero.Fs, string, string) error
	NoReplace               bool
	PublishBoundInfoFn      func(StagedPublish) (os.FileInfo, error)
	AcceptCompletedWithInfo bool
	Labels                  StagedStreamErrorLabels
}

// VerifiedBackupCopySpec configures opening a verified regular backup file, optionally checking its stamped facts, and streaming it through StreamVerifiedStaged.
type VerifiedBackupCopySpec struct {
	Open      OpenVerifiedRegularFileSpec
	CheckInfo func(openedInfo os.FileInfo) error
	Stream    StreamVerifiedStagedSpec
}

// OpenAndStreamVerifiedBackup opens spec.Open, runs optional spec.CheckInfo, and streams into spec.Stream.
func OpenAndStreamVerifiedBackup(spec VerifiedBackupCopySpec) (os.FileInfo, os.FileInfo, [32]byte, error) {
	var zero [32]byte
	src, sourceInfo, openedInfo, err := OpenVerifiedRegularFile(spec.Open)
	if err != nil {
		return nil, nil, zero, err
	}
	defer func() { _ = src.Close() }()
	if spec.CheckInfo != nil {
		if err := spec.CheckInfo(openedInfo); err != nil {
			return nil, nil, zero, err
		}
	}
	stream := spec.Stream
	stream.FS = spec.Open.FS
	stream.Src = src
	stream.Mode = openedInfo.Mode().Perm()
	stream.ApplyMetadataFrom = openedInfo
	published, sum, err := StreamVerifiedStaged(stream)
	if err != nil {
		return nil, nil, zero, err
	}
	return sourceInfo, published, sum, nil
}

// StreamVerifiedStaged copies spec.Src into an exclusively staged sibling next to spec.Dest, applies optional SHA-256 verification and metadata preservation through the open handle, and publishes atomically via PublishStagedBoundInfo.
func StreamVerifiedStaged(spec StreamVerifiedStagedSpec) (os.FileInfo, [32]byte, error) {
	var sum [32]byte
	staged, dstFile, err := CreateExclusiveStagingFile(spec.FS, spec.Dest, spec.Suffix, spec.NextOrdinal(), spec.Mode)
	if err != nil {
		return nil, sum, fmt.Errorf("%s: %w", spec.Labels.StageOpen, err)
	}

	reader := spec.Src
	var digestHash = sha256.New()
	if spec.ComputeSHA256 {
		reader = io.TeeReader(spec.Src, digestHash)
	}
	var cerr error
	if spec.BufferSize > 0 {
		buf := make([]byte, spec.BufferSize)
		_, cerr = io.CopyBuffer(dstFile, reader, buf)
	} else {
		_, cerr = io.Copy(dstFile, reader)
	}
	if cerr != nil {
		DiscardFailedExclusiveStaging(spec.FS, staged, dstFile)
		return nil, sum, fmt.Errorf("%s: %w", spec.Labels.Copy, cerr)
	}

	if spec.ComputeSHA256 {
		copy(sum[:], digestHash.Sum(nil))
		if spec.VerifySHA256 != nil {
			if verr := spec.VerifySHA256(hex.EncodeToString(sum[:])); verr != nil {
				DiscardFailedExclusiveStaging(spec.FS, staged, dstFile)
				return nil, sum, verr
			}
		}
	}

	var atime, mtime time.Time
	applyTimes := false
	if spec.ApplyMetadataFrom != nil {
		if spec.RestoreOwnershipFn != nil {
			spec.RestoreOwnershipFn(spec.FS, dstFile, spec.ApplyMetadataFrom)
		}
		atime = spec.ApplyMetadataFrom.ModTime()
		mtime = spec.ApplyMetadataFrom.ModTime()
		applyTimes = true
	}

	publishFn := spec.PublishBoundInfoFn
	if publishFn == nil {
		publishFn = PublishStagedBoundInfo
	}
	published, pubErr := publishFn(StagedPublish{
		FS:          spec.FS,
		Publish:     spec.Publish,
		NoReplace:   spec.NoReplace,
		Staged:      staged,
		Handle:      dstFile,
		Dest:        spec.Dest,
		Atime:       atime,
		Mtime:       mtime,
		ApplyTimes:  applyTimes,
		Suffix:      spec.Suffix,
		NextOrdinal: spec.NextOrdinal,
	})
	if pubErr != nil {
		var timesErr *StagingTimesError
		switch {
		case errors.Is(pubErr, ErrPublishStagedVerify):
			return nil, sum, fmt.Errorf("%s: %w", spec.Labels.Identity, pubErr)
		case errors.As(pubErr, &timesErr):
			logging.Warnf("%sstaged name %s left in place after the times failure (unproven identity) — residue inert", spec.Labels.LogPrefix, staged)
			return nil, sum, fmt.Errorf("%s: %w", spec.Labels.Times, pubErr)
		case errors.Is(pubErr, ErrPublishStagedClose):
			logging.Warnf("%sstaged name %s left in place after the close failure (unproven identity) — residue inert", spec.Labels.LogPrefix, staged)
			return nil, sum, fmt.Errorf("%s: %w", spec.Labels.Close, pubErr)
		default:
			if spec.AcceptCompletedWithInfo && PublishCompleted(pubErr) && published != nil {
				return published, sum, nil
			}
			if PublishCompleted(pubErr) {
				logging.Warnf("%sstaged copy %s left in place — publish completed but the staged name could not be re-proven (possibly foreign); manual cleanup advised: %v", spec.Labels.LogPrefix, staged, pubErr)
			} else {
				_ = spec.FS.Remove(staged)
			}
			return nil, sum, fmt.Errorf("%s: %w", spec.Labels.Swap, pubErr)
		}
	}
	return published, sum, nil
}
