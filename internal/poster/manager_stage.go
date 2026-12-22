package poster

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
)

var stagedNameCounter atomic.Uint64

func uniqueStagedSibling(destPath, suffix string) string {
	return fmt.Sprintf("%s.%d-%d.%s", destPath, time.Now().UnixNano(), stagedNameCounter.Add(1), suffix)
}

func (pm *PosterManager) installStagedPreview(finalPath, stagedPath string) error {
	backupPath := ""
	if _, err := pm.fs.Stat(finalPath); err == nil {
		backupPath = uniqueStagedSibling(finalPath, "bak")
		if err := fsutil.CopyFileFs(pm.fs, finalPath, backupPath); err != nil {
			return fmt.Errorf("failed to back up previous preview: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("failed to probe preview %s before install: %w", finalPath, err)
	}
	if err := fsutil.ReplaceFile(pm.fs, stagedPath, finalPath); err != nil {
		if backupPath != "" {
			if rmErr := pm.fs.Remove(backupPath); rmErr != nil {
				logging.Warnf("failed install backup sweep %s: %v", backupPath, rmErr)
			}
		}
		return fmt.Errorf("failed to install staged preview: %w", err)
	}
	if backupPath != "" {
		if err := pm.fs.Remove(backupPath); err != nil {
			logging.Warnf("poster preview backup sweep failed for %s: %v", backupPath, err)
		}
	}
	return nil
}

// StagePosterRequest carries one poster download to be staged OUTSIDE the caller's lock window (the network leg must never hold an edit key).
type StagePosterRequest struct {
	JobID     string
	PosterID  string
	URL       string
	UserAgent string
	Referer   string
}

// StagedPoster is the opaque handle StagePosterDownload returns: bytes live under a unique staged identity and only PromoteStagedPoster moves them to the canonical names.
type StagedPoster struct {
	jobID             string
	stagedID          string
	targetID          string
	croppedURLStaged  string
	sourceWidth       int
	sourceHeight      int
	sourceRevision    uint64
	sourceFingerprint string
	fellBackToCover   bool
}

// NewStagedPosterHandleForTest builds a handle directly — usable only from *_test.go callers (other packages, e.g. worker fakes, cannot construct the opaque type otherwise).
func NewStagedPosterHandleForTest(jobID, stagedID, targetID, stagedCropURL string) *StagedPoster {
	return &StagedPoster{jobID: jobID, stagedID: stagedID, targetID: targetID, croppedURLStaged: stagedCropURL}
}

// SourceDimensions returns the measured size of the staged source image.
func (s *StagedPoster) SourceDimensions() (int, int) {
	if s == nil {
		return 0, 0
	}
	return s.sourceWidth, s.sourceHeight
}

// StagePosterDownload downloads the poster to a UNIQUE staged identity (network, unlocked); nothing touches the canonical pair.
func (pm *PosterManager) StagePosterDownload(ctx context.Context, req StagePosterRequest) (*StagedPoster, error) {
	if err := ValidateJobID(req.JobID); err != nil {
		return nil, err
	}
	if err := validatePosterID(req.PosterID); err != nil {
		return nil, err
	}
	stagedID := fmt.Sprintf("%s.stage-%d-%d", req.PosterID, time.Now().UnixNano(), stagedNameCounter.Add(1))
	res, err := pm.DownloadFromURL(ctx, req.JobID, stagedID, req.URL, req.UserAgent, req.Referer)
	if err != nil {
		return nil, err
	}
	return &StagedPoster{
		jobID:             req.JobID,
		stagedID:          stagedID,
		targetID:          req.PosterID,
		croppedURLStaged:  res.CroppedURL,
		sourceWidth:       res.SourceWidth,
		sourceHeight:      res.SourceHeight,
		sourceRevision:    res.SourceRevision,
		sourceFingerprint: res.SourceFingerprint,
	}, nil
}

type promoteLegMove struct{ stagedPath, finalPath, backupPath string }

// PromoteStagedPoster installs the staged pair under the canonical names, PAIR-ATOMIC: the previous canonical legs are moved aside FIRST, staged renames follow, and ANY failure restores the whole previous pair so the two legs never split across generations.
func (pm *PosterManager) PromoteStagedPoster(staged *StagedPoster) (*cropResult, error) {
	if staged == nil {
		return nil, fmt.Errorf("promote staged poster: nil stage")
	}
	tempPosterDir := filepath.Join(pm.tempDir, "posters", staged.jobID)
	var legs []promoteLegMove
	for _, suffix := range []string{"-full.jpg", ".jpg"} {
		l := promoteLegMove{
			stagedPath: filepath.Join(tempPosterDir, staged.stagedID+suffix),
			finalPath:  filepath.Join(tempPosterDir, staged.targetID+suffix),
		}
		if _, err := pm.fs.Stat(l.stagedPath); err != nil {
			if os.IsNotExist(err) {
				return nil, fmt.Errorf("promote staged poster: incomplete stage, staged leg absent: %s", l.stagedPath)
			}
			return nil, fmt.Errorf("promote staging stat %s: %w", l.stagedPath, err)
		}
		legs = append(legs, l)
	}
	for i := range legs {
		if _, err := pm.fs.Stat(legs[i].finalPath); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			pm.sweepPromotedBackups(legs[:i])
			return nil, fmt.Errorf("promote canonical stat %s: %w", legs[i].finalPath, err)
		}
		legs[i].backupPath = uniqueStagedSibling(legs[i].finalPath, "bak")
		if err := fsutil.CopyFileFs(pm.fs, legs[i].finalPath, legs[i].backupPath); err != nil {
			pm.sweepPromotedBackups(legs[:i])
			return nil, fmt.Errorf("promote staged poster: back up %s: %w", legs[i].finalPath, err)
		}
	}
	for i := range legs {
		if err := fsutil.ReplaceFile(pm.fs, legs[i].stagedPath, legs[i].finalPath); err != nil {
			pm.restorePromotedBackups(legs[:i])
			pm.sweepPromotedBackups(legs[i:])
			return nil, fmt.Errorf("promote staged poster: %w", err)
		}
	}
	pm.sweepPromotedBackups(legs)

	res := &cropResult{SourceFull: true}
	for _, l := range legs {
		if strings.HasSuffix(l.finalPath, "-full.jpg") {
			res.FullPath = l.finalPath
			res.SourceWidth = staged.sourceWidth
			res.SourceHeight = staged.sourceHeight
			res.SourceRevision = staged.sourceRevision
			res.SourceFingerprint = staged.sourceFingerprint
		} else {
			res.CroppedPath = l.finalPath
		}
	}
	res.CroppedURL = strings.Replace(staged.croppedURLStaged, url.PathEscape(staged.stagedID)+".jpg", url.PathEscape(staged.targetID)+".jpg", 1)
	return res, nil
}

func (pm *PosterManager) restorePromotedBackups(legs []promoteLegMove) {
	for _, l := range legs {
		if l.backupPath == "" {
			_ = pm.fs.Remove(l.finalPath)
			continue
		}
		_ = pm.fs.Remove(l.finalPath)
		if err := pm.fs.Rename(l.backupPath, l.finalPath); err != nil {
			logging.Warnf("poster promote restore %s failed (%v) — bytes survive at %s", l.finalPath, err, l.backupPath)
		}
	}
}

func (pm *PosterManager) sweepPromotedBackups(legs []promoteLegMove) {
	for _, l := range legs {
		if l.backupPath != "" {
			if err := pm.fs.Remove(l.backupPath); err != nil {
				logging.Warnf("poster promote backup sweep %s: %v", l.backupPath, err)
			}
		}
	}
}

// DiscardStagedPoster removes any staged residue best-effort (e.g. when the fenced commit declines after staging succeeded).
func (pm *PosterManager) DiscardStagedPoster(staged *StagedPoster) {
	if staged == nil {
		return
	}
	tempPosterDir := filepath.Join(pm.tempDir, "posters", staged.jobID)
	for _, suffix := range []string{"-full.jpg", ".jpg"} {
		if err := pm.fs.Remove(filepath.Join(tempPosterDir, staged.stagedID+suffix)); err != nil && !os.IsNotExist(err) {
			logging.Warnf("staged poster discard %s-%s: %v", staged.stagedID, suffix, err)
		}
	}
}
