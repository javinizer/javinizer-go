package downloader

import (
	"errors"
	"fmt"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/spf13/afero"
)

type promotePosterCandidateOutcome int

const (
	promotePosterCandidateSucceeded promotePosterCandidateOutcome = iota
	promotePosterCandidateCollision
	promotePosterCandidateCompleted
	promotePosterCandidateRetained
	promotePosterCandidateFailed
)

func promotePosterCandidateNoReplace(fs afero.Fs, candidate, destPath string, producer installedDestIdentity) (promotePosterCandidateOutcome, error) {
	prov, provErr := bindCandidateProvenanceFn(fs, candidate, producer)
	if provErr != nil {
		if errors.Is(provErr, errStagedInputSubstituted) {
			logging.Warnf("downloadPoster: promote of %s onto %s refused — candidate name %s no longer names the crop/write-produced object (foreign substitution between the crop/write and the promote-time bind); substitute preserved, destination untouched, manual cleanup advised", candidate, destPath, candidate)
		} else {
			logging.Warnf("downloadPoster: promote of %s onto %s refused — candidate %s could not be proven (path identity capture and no-follow re-open both failed); refusing to publish unauthenticated, destination untouched, candidate preserved for manual cleanup", candidate, destPath, candidate)
		}
		return promotePosterCandidateRetained, provErr
	}
	var rerr error
	if prov.handle == nil {
		rerr = fmt.Errorf("candidate %s could not be bound to a publish handle (no-follow re-open failed) — never publish by mutation of a merely-recorded pathname: %w", candidate, errStagedInputSubstituted)
	}
	if rerr == nil {
		_, pubErr := publishStagedBoundFn(fsutil.StagedPublish{
			FS:          fs,
			Publish:     fsutil.PublishNoReplace,
			NoReplace:   true,
			Staged:      candidate,
			Handle:      prov.handle,
			Dest:        destPath,
			Suffix:      ".dlpub",
			NextOrdinal: nextStagedRepublishOrdinal,
		})
		rerr = stagedPublishVerdict(pubErr)
		if rerr == nil {
			rerr = pubErr
		}
	}
	if rerr == nil {
		fsutil.ClearHiddenForDestination(fs, destPath)
		return promotePosterCandidateSucceeded, nil
	}
	if errors.Is(rerr, errStagedInputSubstituted) {
		logging.Warnf("downloadPoster: promote of %s onto %s refused — candidate name %s no longer names the crop/write-produced object (foreign substitution between crop and promote); substitute preserved, destination untouched, manual cleanup advised", candidate, destPath, candidate)
		return promotePosterCandidateRetained, rerr
	}
	if errors.Is(rerr, fsutil.ErrPublishCollision) {
		logging.Warnf("downloadPoster: promote of %s onto %s refused — a foreign writer claimed the destination inside the download window; keeping the existing artwork (non-overwrite mode), racer's bytes preserved", candidate, destPath)
		return promotePosterCandidateCollision, nil
	}
	if fsutil.PublishCompleted(rerr) {
		logging.Warnf("downloadPoster: promote of %s onto %s completed despite the returned error (%v) — the staged name could not be re-proven (possibly foreign) and is left in place; manual cleanup advised", candidate, destPath, rerr)
		return promotePosterCandidateCompleted, nil
	}
	logging.Warnf("downloadPoster: failed to promote %s: %v", candidate, rerr)
	return promotePosterCandidateFailed, fmt.Errorf("failed to finalize poster: %w", rerr)
}
