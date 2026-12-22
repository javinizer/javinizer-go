package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
)

// ReconcileRekeyWitnesses repairs relocation witnesses left behind by a crash (or a partially-failed rollback).
func (c *TempDirCleaner) ReconcileRekeyWitnesses(ctx context.Context) (int, error) {
	if c.fs == nil || c.jobRepo == nil {
		return 0, nil
	}
	postersDir := filepath.Join(c.tempDir, "posters")
	jobDirs, err := afero.ReadDir(c.fs, postersDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("read posters dir for rekey reconcile: %w", err)
	}
	reversed := 0
	for _, je := range jobDirs {
		if !je.IsDir() {
			continue
		}
		jobID := je.Name()
		dir := filepath.Join(postersDir, jobID)
		entries, rerr := afero.ReadDir(c.fs, dir)
		if rerr != nil {
			continue
		}
		for _, e := range entries {
			wpath := filepath.Join(dir, e.Name())
			switch classifyWitnessFile(e.Name()) {
			case witnessKindPromote:
				reversed += c.reconcilePromoteWitness(ctx, dir, jobID, wpath)
			case witnessKindCrop:
				reversed += c.reconcileCropWitness(ctx, dir, jobID, wpath)
			case witnessKindEvict:
				reversed += c.reconcileEvictWitness(ctx, dir, jobID, wpath)
			case witnessKindRekey:
				reversed += c.reconcileRekeyWitness(ctx, dir, jobID, wpath)
			}
		}
		reversed += c.reconcileParkedPosterBackups(ctx, je.Name(), dir)
	}
	return reversed, nil
}

func (c *TempDirCleaner) reconcileParkedPosterBackups(ctx context.Context, jobID, dir string) int {
	entries, err := afero.ReadDir(c.fs, dir)
	if err != nil {
		return 0
	}
	witnessed := collectWitnessedPosterIDs(c.fs, dir, entries)
	healed := 0
	strandedMeta := map[string]inFlightMeta{}
	var pendingRsbak []pendingPark
	var strandedMarkers []strandedMarker
	var commitTokens []commitToken
	for _, e := range entries {
		name := e.Name()
		var canon string
		var rsbakNonce string
		if markerAnchored(name) && !isParkedBackupName(name) {
			sm := strandedMarker{name: name, nonce: extractTailNonce(name)}
			if data, rdErr := afero.ReadFile(c.fs, filepath.Join(dir, name)); rdErr == nil {
				var meta inFlightMeta
				if json.Unmarshal(data, &meta) == nil && meta.PosterID != "" {
					strandedMeta[sm.nonce] = meta
					sm.hasProvenance = true
				}
			} else {
				sm.readFailed = true
			}
			strandedMarkers = append(strandedMarkers, sm)
			continue
		}
		if commitAnchored(name) {
			if data, rdErr := afero.ReadFile(c.fs, filepath.Join(dir, name)); rdErr == nil {
				var cm commitMeta
				if json.Unmarshal(data, &cm) == nil && cm.PosterID != "" {
					if nonce := extractTailNonce(name); nonce != "" {
						commitTokens = append(commitTokens, commitToken{name: name, base: strings.TrimSpace(cm.PosterID), nonce: nonce, meta: cm})
					}
				}
			}
			continue
		}
		switch {
		case isWitnessFilename(name):
			continue
		case strings.HasSuffix(name, ".dlbak"):
			var ok bool
			canon, ok = parseDLBakCanonical(name)
			if !ok {
				continue
			}
		default:
			if !isParkedBackupName(name) {
				continue
			}
			idx := strings.LastIndex(name, ".rsbak.")
			canon = name[:idx]
			rsbakNonce = name[idx+len(".rsbak."):]
		}
		if _, fenced := witnessed[strings.ToLower(strings.TrimSpace(stripPosterSuffix(canon)))]; fenced {
			continue
		}
		if rsbakNonce != "" {
			pendingRsbak = append(pendingRsbak, pendingPark{name: name, canon: canon, nonce: rsbakNonce})
			continue
		}
		parked := filepath.Join(dir, name)
		canonPath := filepath.Join(dir, canon)
		if _, statErr := c.fs.Stat(canonPath); statErr == nil {
			if removeParkedFile(c.fs, parked) {
				healed++
			}
			continue
		} else if !errors.Is(statErr, afero.ErrFileNotFound) {
			logging.Warnf("parked backup sweep %s: canonical indeterminate (%v) — kept both", parked, statErr)
			continue
		}
		if restoreParkedFile(c.fs, parked, canonPath) {
			healed++
		}
	}
	if len(pendingRsbak) > 0 {
		healed += c.arbitrateParkedRescrapeBackups(ctx, jobID, dir, pendingRsbak, strandedMeta, commitTokens)
	}

	if len(strandedMarkers) > 0 || len(commitTokens) > 0 {
		remaining := map[string]bool{}
		pendingBases := map[string]bool{}
		entries2, rdErr := afero.ReadDir(c.fs, dir)
		if rdErr != nil {
			logging.Warnf("recovery finalize: rescan %s undecidable (%v) — markers and tokens kept for the next startup", dir, rdErr)
			return healed
		}
		for _, e2 := range entries2 {
			n2 := e2.Name()
			idx := strings.LastIndex(n2, ".rsbak.")
			if idx < 0 || !poster.IsBackupNonce(n2[idx+len(".rsbak."):]) {
				continue
			}
			remaining[n2[idx+len(".rsbak."):]] = true
			pendingBases[strings.ToLower(strings.TrimSpace(stripPosterSuffix(n2[:idx])))] = true
		}
		sweep := func(name, label string) {
			if rmErr := c.fs.Remove(filepath.Join(dir, name)); rmErr != nil {
				logging.Warnf("%s sweep %s: %v", label, name, rmErr)
				return
			}
			healed++
		}
		for _, m := range strandedMarkers {
			if !remaining[m.nonce] || (!m.hasProvenance && !m.readFailed) {
				sweep(m.name, "in-flight marker")
			}
		}
		for _, tok := range commitTokens {
			if !pendingBases[strings.ToLower(strings.TrimSpace(tok.base))] {
				sweep(tok.name, "commit token")
			}
		}
	}
	return healed
}

type strandedMarker struct {
	name          string
	nonce         string
	hasProvenance bool
	readFailed    bool
}

type pendingPark struct {
	name, canon, nonce string
}

func (c *TempDirCleaner) arbitrateParkedRescrapeBackups(ctx context.Context, jobID, dir string, pending []pendingPark, stranded map[string]inFlightMeta, tokens []commitToken) int {
	byCanon := map[string][]pendingPark{}
	for _, p := range pending {
		byCanon[strings.ToLower(p.canon)] = append(byCanon[strings.ToLower(p.canon)], p)
	}
	parseNonce := func(n string) (uint64, uint64) {
		p := strings.Split(n, ".")
		hi, _ := strconv.ParseUint(p[0], 16, 64)
		lo, _ := strconv.ParseUint(p[1], 16, 64)
		return hi, lo
	}
	healed := 0
	for _, list := range byCanon {
		sort.Slice(list, func(i, j int) bool {
			hi, li := parseNonce(list[i].nonce)
			hj, lj := parseNonce(list[j].nonce)
			if hi != hj {
				return hi > hj
			}
			return li > lj
		})
		for _, p := range list {
			parked := filepath.Join(dir, p.name)
			canonPath := filepath.Join(dir, p.canon)
			if _, statErr := c.fs.Stat(canonPath); statErr != nil {
				if !os.IsNotExist(statErr) {
					logging.Warnf("parked backup sweep %s: canonical indeterminate (%v) — kept both", parked, statErr)
					continue
				}
				if restoreParkedFile(c.fs, parked, canonPath) {
					healed++
				}
				continue
			}
			meta, ok := stranded[p.nonce]
			if !ok {
				logging.Warnf("parked backup sweep %s: no op provenance — kept both", parked)
				continue
			}
			base := stripPosterSuffix(p.canon)
			if !strings.EqualFold(strings.TrimSpace(meta.PosterID), base) {
				logging.Warnf("parked backup sweep %s: provenance id %q mismatches owner %q — kept both", parked, meta.PosterID, base)
				continue
			}
			tok := tokenForNonce(tokens, p.nonce)
			if tok == nil {
				if fToks := foreignTokensForBase(tokens, base, p.nonce); len(fToks) > 0 {
					trusted := make([]commitToken, 0, len(fToks))
					for _, t := range fToks {
						wm, wok := stranded[t.nonce]
						if !wok {
							continue
						}
						if rev, okRev := c.posterDurableRevision(ctx, jobID, wm.PosterID); okRev && rev > wm.PrevRevision {
							trusted = append(trusted, t)
						}
					}
					if len(trusted) == 0 {
						logging.Warnf("parked backup sweep %s: commit tokens present but none provably durabled — kept both", parked)
						continue
					}
					bakData, bErr := afero.ReadFile(c.fs, parked)
					canonData, cErr := afero.ReadFile(c.fs, canonPath)
					matchedCanon, matchedBak := false, false
					if bErr == nil && cErr == nil {
						canonSHA, bakSHA := poster.SHA256Hex(canonData), poster.SHA256Hex(bakData)
						for _, t := range trusted {
							wantSHA := tokenLegSHA(t.meta, p.canon)
							if wantSHA == "" {
								continue
							}
							matchedCanon = matchedCanon || canonSHA == wantSHA
							matchedBak = matchedBak || bakSHA == wantSHA
						}
					}
					switch {
					case matchedCanon:
						if removeParkedFile(c.fs, parked) {
							healed++
						}
					case matchedBak:
						if restoreParkedFile(c.fs, parked, canonPath) {
							healed++
						}
					default:
						logging.Warnf("parked backup sweep %s: commit present but content ambiguous — kept both", parked)
					}
					continue
				}
			}
			rev, decidable := c.posterDurableRevision(ctx, jobID, meta.PosterID)
			if !decidable {
				logging.Warnf("parked backup sweep %s: durable revision undecidable — kept both", parked)
				continue
			}
			if rev > meta.PrevRevision {
				if tok == nil {
					logging.Warnf("parked backup sweep %s: revision advanced without op-attributed commit token — kept both", parked)
					continue
				}
				if removeParkedFile(c.fs, parked) {
					healed++
				}
				continue
			}
			if restoreParkedFile(c.fs, parked, canonPath) {
				healed++
			}
		}
	}
	return healed
}

func isParkedBackupName(name string) bool {
	i := strings.LastIndex(name, ".rsbak.")
	if i < 0 || !poster.IsBackupNonce(name[i+len(".rsbak."):]) {
		return false
	}
	pre := name[:i]
	return strings.HasSuffix(pre, fullImageSuffix) || strings.HasSuffix(pre, jpgExtension)
}

func parseDLBakCanonical(name string) (string, bool) {
	trimmed := strings.TrimSuffix(name, ".dlbak")
	if idx := strings.LastIndex(trimmed, jpgExtension+"."); idx >= 0 {
		tag := trimmed[idx+len(jpgExtension)+1:]
		if isStagedDLBakTag(tag) {
			return trimmed[:idx+len(jpgExtension)], true
		}
	}
	if strings.HasSuffix(trimmed, jpgExtension) {
		return trimmed, true
	}
	return "", false
}

func isStagedDLBakTag(tag string) bool {
	dash := strings.IndexByte(tag, '-')
	if dash <= 0 || dash >= len(tag)-1 {
		return false
	}
	for i := 0; i < len(tag); i++ {
		if i == dash {
			continue
		}
		if tag[i] < '0' || tag[i] > '9' {
			return false
		}
	}
	return true
}

type commitToken struct {
	name  string
	base  string
	nonce string
	meta  commitMeta
}

const commitWitnessPrefix = ".commit-"

func commitAnchored(name string) bool {
	return strings.HasPrefix(name, commitWitnessPrefix) && poster.HexLowerHexTail(name)
}

func tokenForNonce(tokens []commitToken, nonce string) *commitToken {
	for i := range tokens {
		if tokens[i].nonce == nonce {
			return &tokens[i]
		}
	}
	return nil
}

func foreignTokensForBase(tokens []commitToken, base, nonce string) []commitToken {
	out := []commitToken{}
	for i := range tokens {
		if tokens[i].nonce != nonce && strings.EqualFold(tokens[i].base, base) {
			out = append(out, tokens[i])
		}
	}
	return out
}

func tokenLegSHA(m commitMeta, canon string) string {
	if strings.HasSuffix(canon, fullImageSuffix) {
		return m.FullSHA
	}
	return m.CropSHA
}

func (c *TempDirCleaner) posterDurableRevision(ctx context.Context, jobID, posterID string) (uint64, bool) {
	if c.jobRepo == nil {
		return 0, false
	}
	job, jerr := c.jobRepo.FindByID(ctx, jobID)
	if jerr != nil {
		return 0, false
	}
	res, ok := arbitrateResults(job)
	if !ok {
		return 0, false
	}
	want := strings.TrimSpace(posterID)
	found := false
	var best uint64
	for _, r := range res {
		if !strings.EqualFold(effectiveResultMovieID(r), want) {
			continue
		}
		if !found || r.Revision > best {
			best, found = r.Revision, true
		}
	}
	return best, found
}

func (c *TempDirCleaner) reconcilePromoteWitness(ctx context.Context, dir, jobID, wpath string) int {
	w, results, ok := loadWitnessForReconcile(c, ctx, jobID, wpath, "promote",
		func(w *poster.PromoteWitness) bool { return w.PosterID != "" && w.URL != "" },
		func(w *poster.PromoteWitness) bool { return poster.IsSafePosterFileID(w.PosterID) },
		false,
	)
	if !ok {
		return 0
	}
	committed := witnessResultCommitted(results, w.ResultID, w.PosterID, w.PrevRevision, func(p *models.PosterState) bool { return p.PosterURL == w.URL })
	reversed := 0
	if !committed {
		clean := true
		for _, leg := range []struct{ key, sfx string }{{"full", fullImageSuffix}, {"crop", jpgExtension}} {
			canon := filepath.Join(dir, w.PosterID+leg.sfx)
			bak := canon + ".bak"
			oldSHA := w.OldSHA[leg.key]
			_, canonErr := c.fs.Stat(canon)
			_, bakErr := c.fs.Stat(bak)
			switch {
			case canonErr != nil && !os.IsNotExist(canonErr):
				clean = false
				logging.Warnf("promote reconcile: stat %s: %v", canon, canonErr)
				continue
			case bakErr != nil && !os.IsNotExist(bakErr):
				clean = false
				logging.Warnf("promote reconcile: read %s: %v", bak, bakErr)
				continue
			}
			dropCanonIfChanged := func() bool {
				data, rdErr := afero.ReadFile(c.fs, canon)
				if rdErr != nil {
					clean = false
					logging.Warnf("promote reconcile: read %s: %v", canon, rdErr)
					return false
				}
				if poster.SHA256Hex(data) != oldSHA {
					if rmErr := c.fs.Remove(canon); rmErr != nil {
						clean = false
						logging.Warnf("promote reconcile: drop uncommitted %s: %v", canon, rmErr)
						return false
					}
				}
				return true
			}
			if bakErr == nil {
				if canonErr == nil && !dropCanonIfChanged() {
					continue
				}
				if rnErr := c.fs.Rename(bak, canon); rnErr != nil {
					clean = false
					logging.Warnf("promote reconcile: restore %s→%s: %v", bak, canon, rnErr)
					continue
				}
				reversed++
				continue
			}
			if canonErr != nil {
				continue
			}
			if oldSHA == "" {
				if rmErr := c.fs.Remove(canon); rmErr != nil {
					clean = false
					logging.Warnf("promote reconcile: drop uncommitted %s: %v", canon, rmErr)
				}
				continue
			}
			dropCanonIfChanged()
		}
		if !clean {
			return reversed
		}
	}
	for _, sfx := range []string{fullImageSuffix, jpgExtension} {
		bak := filepath.Join(dir, w.PosterID+sfx+".bak")
		if rmErr := c.fs.Remove(bak); rmErr != nil && !os.IsNotExist(rmErr) {
			logging.Warnf("promote reconcile: bak sweep %s: %v", bak, rmErr)
			return reversed
		}
	}
	sweepWitnessFile(c.fs, wpath, "promote")
	return reversed
}

func (c *TempDirCleaner) reconcileCropWitness(ctx context.Context, dir, jobID, wpath string) int {
	w, results, ok := loadWitnessForReconcile(c, ctx, jobID, wpath, "crop",
		func(w *poster.CropWitness) bool {
			return w.PosterID != "" && w.ResultID != "" && w.StageID != "" && w.CroppedURL != ""
		},
		func(w *poster.CropWitness) bool {
			return poster.IsSafePosterFileID(w.PosterID) && poster.IsSafePosterFileID(w.StageID)
		},
		false,
	)
	if !ok {
		return 0
	}
	committed := witnessResultCommitted(results, w.ResultID, w.PosterID, w.PrevRevision, func(p *models.PosterState) bool { return p.CroppedPosterURL == w.CroppedURL })
	staged := filepath.Join(dir, w.StageID+jpgExtension)
	canon := filepath.Join(dir, w.PosterID+jpgExtension)
	promoted := 0
	if committed {
		if _, err := c.fs.Stat(staged); err == nil {
			if rnErr := c.fs.Rename(staged, canon); rnErr != nil {
				logging.Warnf("crop reconcile: complete promote %s→%s: %v — witness kept for retry", staged, canon, rnErr)
				return 0
			}
			promoted++
		} else if !os.IsNotExist(err) {
			logging.Warnf("crop reconcile: stat %s: %v — witness kept", staged, err)
			return 0
		}
	} else {
		if rmErr := c.fs.Remove(staged); rmErr != nil && !os.IsNotExist(rmErr) {
			logging.Warnf("crop reconcile: drop staged %s: %v", staged, rmErr)
			return 0
		}
	}
	if rmErr := c.fs.Remove(filepath.Join(dir, w.StageID+fullImageSuffix)); rmErr != nil && !os.IsNotExist(rmErr) {
		logging.Warnf("crop reconcile: drop staged full %s: %v", w.StageID+fullImageSuffix, rmErr)
	}
	sweepWitnessFile(c.fs, wpath, "crop")
	return promoted
}
