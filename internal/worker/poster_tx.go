package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

type posterTx struct {
	inputs         rescrapePhaseInputs
	lookup         *resultstore.FileLookupResult
	staged         *poster.StagedPoster
	stageErr       error
	preExistedPair bool
	parked         *rescrapePosterBackup
	genSHA         map[string]string
}

func newPosterTx(inputs rescrapePhaseInputs, lookup *resultstore.FileLookupResult) *posterTx {
	return &posterTx{
		inputs: inputs,
		lookup: lookup,
	}
}

func (tx *posterTx) Stage(ctx context.Context, movie *models.Movie) {
	if movie == nil || tx.inputs.PosterGen == nil {
		return
	}
	if sgen, ok := tx.inputs.PosterGen.(poster.StagingPosterGenerator); ok {
		tx.staged, tx.stageErr = sgen.StagePoster(ctx, tx.inputs.JobID.String(), movie)
	}
}

func (tx *posterTx) ApplyLocked(ctx context.Context, movieResult *resultstore.MovieResult) error {
	var lockIDs []string
	if tx.lookup != nil && tx.lookup.OldMovieID != "" {
		lockIDs = []string{tx.lookup.OldMovieID}
	}
	heldErr := tx.inputs.family().WithIDs(lockIDs, movieResult.Movie, movieResult.Movie != nil, func() error {
		if movieResult.Movie != nil && tx.inputs.Fs != nil && tx.inputs.TempDir != "" {
			pdir := filepath.Join(tx.inputs.TempDir, "posters", tx.inputs.JobID.String())
			fullPath := filepath.Join(pdir, movieResult.Movie.ID+fullImageSuffix)
			cropPath := filepath.Join(pdir, movieResult.Movie.ID+jpgExtension)
			_, fe := tx.inputs.Fs.Stat(fullPath)
			_, ce := tx.inputs.Fs.Stat(cropPath)
			if fe == nil || ce == nil ||
				(fe != nil && !os.IsNotExist(fe)) || (ce != nil && !os.IsNotExist(ce)) {
				tx.preExistedPair = true
			}
			var prevRev uint64
			if tx.lookup != nil {
				prevRev = tx.lookup.CapturedRevision
				if tx.inputs.ResultMap != nil {
					if row, ok := tx.inputs.ResultMap.SnapshotData().Results[tx.lookup.FilePath]; ok && row != nil {
						prevRev = row.Revision
					}
				}
			}
			tx.parked = parkCanonicalPosterPair(tx.inputs.Fs, pdir, movieResult.Movie.ID, prevRev)
			if tx.parked.parkErr != nil {
				return fmt.Errorf("poster backup park: %w", tx.parked.parkErr)
			}
		}

		if tx.inputs.PosterGen != nil && movieResult.Movie != nil {
			sgen, canStage := tx.inputs.PosterGen.(poster.StagingPosterGenerator)
			switch {
			case !canStage:
				if posterErr := tx.inputs.PosterGen.GeneratePoster(ctx, tx.inputs.JobID.String(), movieResult.Movie); posterErr != nil {
					s := posterErr.Error()
					movieResult.PosterError = &s
				}
				movieResult.PosterGenerated = true
			case tx.stageErr != nil:
				s := tx.stageErr.Error()
				movieResult.PosterError = &s
				movieResult.PosterGenerated = true
			case tx.staged == nil:
			default:
				if posterErr := sgen.CommitStagedPoster(movieResult.Movie, tx.staged); posterErr != nil {
					sgen.DiscardStaged(tx.staged)
					s := posterErr.Error()
					movieResult.PosterError = &s
				}
				movieResult.PosterGenerated = true
			}
		}

		if movieResult.PosterGenerated && movieResult.Movie != nil && tx.inputs.Fs != nil && tx.inputs.TempDir != "" {
			pdir := filepath.Join(tx.inputs.TempDir, "posters", tx.inputs.JobID.String())
			tx.genSHA = map[string]string{}
			for _, lp := range []string{filepath.Join(pdir, movieResult.Movie.ID+fullImageSuffix), filepath.Join(pdir, movieResult.Movie.ID+jpgExtension)} {
				if data, rerr := afero.ReadFile(tx.inputs.Fs, lp); rerr == nil {
					tx.genSHA[filepath.Base(lp)] = poster.SHA256Hex(data)
					continue
				} else if !os.IsNotExist(rerr) {
					tx.parked.restore(nil)
					return fmt.Errorf("poster fingerprint capture %s: %w", lp, rerr)
				}
			}
		}
		return nil
	})
	if heldErr != nil {
		if tx.staged != nil {
			if sgen, ok := tx.inputs.PosterGen.(poster.StagingPosterGenerator); ok {
				sgen.DiscardStaged(tx.staged)
			}
		}
		return heldErr
	}
	return nil
}

func (tx *posterTx) ownsPosterLegs(mr *resultstore.MovieResult, movieID string) bool {
	if mr == nil || movieID == "" || !mr.PosterGenerated || mr.PosterError != nil || tx == nil || tx.preExistedPair {
		return false
	}
	if tx.inputs.ResultMap != nil && anyResultUsesMovieID(tx.inputs.ResultMap, movieID) {
		return false
	}
	return true
}

func (tx *posterTx) Closeout(mr *resultstore.MovieResult, mv *models.Movie) {
	if tx == nil || mv == nil || mv.ID == "" {
		return
	}
	_ = tx.inputs.family().WithIDs([]string{mv.ID}, nil, false, func() error {
		verify := func(legPath string) (bool, bool) {
			sha, ok := tx.genSHA[filepath.Base(legPath)]
			data, rerr := afero.ReadFile(tx.inputs.Fs, legPath)
			if rerr != nil {
				if errors.Is(rerr, os.ErrNotExist) {
					return true, false
				}
				logging.Warnf("rescrape restore verify %s: %v — skipping rewind (undecidable)", legPath, rerr)
				return false, true
			}
			if !ok {
				return false, false
			}
			return poster.SHA256Hex(data) == sha, false
		}
		tx.parked.restore(verify)
		if tx.ownsPosterLegs(mr, mv.ID) {
			if len(tx.genSHA) > 0 {
				pdir := filepath.Join(tx.inputs.TempDir, "posters", tx.inputs.JobID.String())
				for _, sfx := range []string{fullImageSuffix, jpgExtension} {
					base := mv.ID + sfx
					want, ok := tx.genSHA[base]
					if !ok {
						continue
					}
					lp := filepath.Join(pdir, base)
					data, rdErr := afero.ReadFile(tx.inputs.Fs, lp)
					if rdErr != nil {
						continue
					}
					if poster.SHA256Hex(data) != want {
						continue
					}
					if rmErr := tx.inputs.Fs.Remove(lp); rmErr != nil && !os.IsNotExist(rmErr) {
						logging.Warnf("rescrape own-leg delete %s: %v", lp, rmErr)
					}
				}
			} else {
				CleanupMoviePosters(tx.inputs.Fs, tx.inputs.TempDir, tx.inputs.JobID, mv)
			}
		}
		return nil
	})
}

func (tx *posterTx) Discard() {
	if tx == nil {
		return
	}
	tx.parked.discard()
}

func (tx *posterTx) RestoreBlind() {
	if tx == nil {
		return
	}
	tx.parked.restore(nil)
}

func (tx *posterTx) FinalizeSuccess(mr *resultstore.MovieResult, mv *models.Movie) func() {
	if tx == nil {
		return nil
	}
	if tx.parked != nil && tx.parked.fs != nil && tx.parked.commitPath != "" &&
		mr != nil && mr.Movie != nil && mr.Movie.ID != "" && tx.inputs.TempDir != "" {
		if wErr := writeCommitToken(tx.parked.fs, tx.parked.commitPath, mr.Movie.ID, tx.genSHA); wErr != nil {
			logging.Warnf("rescrape commit token write failed (backup retained for startup arbitration): %v", wErr)
		}
	}
	lostGeneration := mr != nil && (mr.PosterError != nil || !mr.PosterGenerated)
	if lostGeneration && tx.preExistedPair {
		tx.Closeout(mr, mv)
		return nil
	}
	if tx.parked != nil && tx.parked.fs != nil {
		return tx.parked.discard
	}
	if tx.parked != nil {
		tx.parked.discard()
	}
	return nil
}

type rescrapePosterBackup struct {
	fs         afero.Fs
	full       string
	crop       string
	fullBak    string
	cropBak    string
	hadFull    bool
	hadCrop    bool
	parkErr    error
	markerPath string
	nonce      string
	commitPath string
}

var rescrapeBackupSeq atomic.Int64

type inFlightMeta struct {
	PosterID     string `json:"poster_id"`
	PrevRevision uint64 `json:"prev_revision"`
}

type commitMeta struct {
	PosterID string `json:"poster_id"`
	FullSHA  string `json:"full_sha,omitempty"`
	CropSHA  string `json:"crop_sha,omitempty"`
}

func writeCommitToken(fs afero.Fs, commitPath, id string, genSHA map[string]string) error {
	meta := commitMeta{PosterID: id}
	if sha, ok := genSHA[id+fullImageSuffix]; ok {
		meta.FullSHA = sha
	}
	if sha, ok := genSHA[id+jpgExtension]; ok {
		meta.CropSHA = sha
	}
	return poster.WriteWitnessAtomic(fs, commitPath, "commit token", meta)
}

func parkCanonicalPosterPair(fs afero.Fs, dir, id string, prevRev uint64) *rescrapePosterBackup {
	b := &rescrapePosterBackup{fs: fs}
	if fs == nil || dir == "" || id == "" {
		return b
	}
	if !poster.IsSafePosterFileID(id) {
		logging.Warnf("rescrape pair backup skipped: unsafe poster ID %q", id)
		return b
	}
	b.full = filepath.Join(dir, id+fullImageSuffix)
	b.crop = filepath.Join(dir, id+jpgExtension)
	nonce := fmt.Sprintf("%x.%x", time.Now().UnixNano(), rescrapeBackupSeq.Add(1))
	b.fullBak = b.full + ".rsbak." + nonce
	b.cropBak = b.crop + ".rsbak." + nonce
	if dErr := b.fs.MkdirAll(dir, 0o755); dErr != nil {
		logging.Warnf("in-flight marker dir %s: %v — refusing generation", dir, dErr)
		b.parkErr = fmt.Errorf("poster backup dir %s: %w", dir, dErr)
		return b
	}
	b.nonce = nonce
	b.commitPath = filepath.Join(dir, ".commit-"+url.PathEscape(id)+"."+nonce)
	b.markerPath = filepath.Join(dir, ".inflight-"+url.PathEscape(id)+"."+nonce)
	payload, _ := json.Marshal(inFlightMeta{PosterID: id, PrevRevision: prevRev})
	if mErr := afero.WriteFile(b.fs, b.markerPath, payload, 0o644); mErr != nil {
		markerPath := b.markerPath
		logging.Warnf("in-flight marker write %s: %v — refusing generation", markerPath, mErr)
		b.markerPath = ""
		b.parkErr = fmt.Errorf("in-flight marker write %s: %w", markerPath, mErr)
		return b
	}
	legs := []struct {
		path string
		bak  string
		had  *bool
	}{{b.full, b.fullBak, &b.hadFull}, {b.crop, b.cropBak, &b.hadCrop}}
	for _, leg := range legs {
		if _, err := fs.Stat(leg.path); err != nil {
			if !os.IsNotExist(err) {
				logging.Warnf("rescrape pair backup stat %s: %v — refusing generation", leg.path, err)
				*leg.had = true
				if b.parkErr == nil {
					b.parkErr = fmt.Errorf("poster backup stat %s: %w", leg.path, err)
				}
			}
			continue
		}
		if err := fs.Rename(leg.path, leg.bak); err != nil {
			logging.Warnf("rescrape pair backup park %s: %v — refusing generation", leg.path, err)
			b.parkErr = fmt.Errorf("poster backup park %s: %w", leg.path, err)
			continue
		}
		*leg.had = true
	}
	return b
}

func (b *rescrapePosterBackup) restore(verify func(legPath string) (allowed bool, undecidable bool)) {
	if b == nil || b.fs == nil {
		return
	}
	legs := []struct {
		path string
		bak  string
		had  bool
	}{{b.full, b.fullBak, b.hadFull}, {b.crop, b.cropBak, b.hadCrop}}
	for _, leg := range legs {
		if !leg.had {
			continue
		}
		if _, err := b.fs.Stat(leg.bak); err != nil {
			continue
		}
		if verify != nil {
			allowed, undecidable := verify(leg.path)
			if !allowed && undecidable {
				logging.Warnf("rescrape pair restore %s skipped: canonical undecidable — parked copy kept for arbitration", leg.path)
				continue
			}
			if !allowed {
				if rmErr := b.fs.Remove(leg.bak); rmErr != nil {
					logging.Warnf("rescrape parked dispose %s: %v", leg.bak, rmErr)
				}
				logging.Warnf("rescrape pair restore %s skipped: canonical holds newer committed bytes — parked copy disposed", leg.path)
				continue
			}
		}
		_ = b.fs.Remove(leg.path)
		if err := b.fs.Rename(leg.bak, leg.path); err != nil {
			logging.Warnf("rescrape pair restore %s: %v", leg.path, err)
		}
	}
	if b.markerPath != "" {
		legsRemain := false
		for _, p := range []string{b.fullBak, b.cropBak} {
			if p == "" {
				continue
			}
			if _, errStatus := b.fs.Stat(p); errStatus == nil || !os.IsNotExist(errStatus) {
				legsRemain = true
			}
		}
		if !legsRemain {
			_ = b.fs.Remove(b.markerPath)
		}
	}
}

func (b *rescrapePosterBackup) discard() {
	if b == nil || b.fs == nil {
		return
	}
	ownedClean := true
	for _, p := range []string{b.fullBak, b.cropBak} {
		if p == "" {
			continue
		}
		if rErr := b.fs.Remove(p); rErr != nil && !os.IsNotExist(rErr) {
			ownedClean = false
			logging.Warnf("rescrape backup discard %s: %v", p, rErr)
		}
	}
	if !ownedClean {
		return
	}
	if b.commitPath == "" {
		if b.markerPath != "" {
			_ = b.fs.Remove(b.markerPath)
		}
		return
	}
	dir := filepath.Dir(b.commitPath)
	baseID := strings.TrimSuffix(filepath.Base(b.crop), jpgExtension)
	keep := false
	if entries, rerr := afero.ReadDir(b.fs, dir); rerr != nil {
		logging.Warnf("rival backup scan %s unreadable (%v) — commit token AND marker retained", dir, rerr)
		keep = true
	} else {
		for _, e := range entries {
			name := e.Name()
			if !isParkedBackupName(name) {
				continue
			}
			cb := name[:strings.LastIndex(name, ".rsbak.")]
			bb := strings.TrimSuffix(strings.TrimSuffix(cb, fullImageSuffix), jpgExtension)
			if strings.EqualFold(bb, baseID) && !strings.HasSuffix(name, "."+b.nonce) {
				keep = true
				break
			}
		}
	}
	if !keep {
		if b.markerPath != "" {
			_ = b.fs.Remove(b.markerPath)
		}
		_ = b.fs.Remove(b.commitPath)
	}
}
