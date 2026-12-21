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

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

// ReconcileRekeyWitnesses repairs relocation witnesses left behind by a crash
// (or a partially-failed rollback). For each witness the DURABLE job row is
// the arbiter: when the committed results already reference the new ID the
// commit landed and only the leftover witness is swept; otherwise the pair
// files still at the NEW name are renamed back to the OLD identity so the
// stored poster URLs resolve again.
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
		// Run parked-backup re-homing after witness arbitration so sweeps never
		// remove files a pending witness still owns.
		reversed += c.reconcileParkedPosterBackups(ctx, je.Name(), dir)
	}
	return reversed, nil
}

// reconcileParkedPosterBackups re-homes stranded .rsbak.*/.dlbak backups after
// witness arbitration, skipping posters with unresolved witnesses.
// Marker matching is anchored so dotted poster IDs are never misclassified.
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
		// Only jpg-adjacent ".rsbak." marks a parked leg; deeper occurrences belong to the poster ID.
		if markerAnchored(name) && !isParkedBackupName(name) {
			// Harvest provenance before deleting markers at finalization (after parked legs settle).
			sm := strandedMarker{name: name}
			if i1 := strings.LastIndexByte(name, '.'); i1 >= 0 {
				if i0 := strings.LastIndexByte(name[:i1], '.'); i0 >= 0 {
					sm.nonce = name[i0+1:]
				}
			}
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
			// Harvest commit tokens before classification so backups can identify the winning op.
			if data, rdErr := afero.ReadFile(c.fs, filepath.Join(dir, name)); rdErr == nil {
				var cm commitMeta
				if json.Unmarshal(data, &cm) == nil && cm.PosterID != "" {
					if i1 := strings.LastIndexByte(name, '.'); i1 >= 0 {
						if i0 := strings.LastIndexByte(name[:i1], '.'); i0 >= 0 {
							commitTokens = append(commitTokens, commitToken{name: name, base: strings.TrimSpace(cm.PosterID), nonce: name[i0+1:], meta: cm})
						}
					}
				}
			}
			continue // tokens sweep at finalization once no base-parking legs pend
		}
		switch {
		case isWitnessFilename(name):
			continue // witness files are never parked backups (F-R5-3 belt)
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
		base := canon
		switch {
		case strings.HasSuffix(base, fullImageSuffix):
			base = strings.TrimSuffix(base, fullImageSuffix)
		default:
			base = strings.TrimSuffix(base, jpgExtension)
		}
		if _, fenced := witnessed[strings.ToLower(strings.TrimSpace(base))]; fenced {
			continue // witness arbitrators own this poster
		}
		if rsbakNonce != "" {
			pendingRsbak = append(pendingRsbak, pendingPark{name: name, canon: canon, nonce: rsbakNonce})
			continue
		}
		parked := filepath.Join(dir, name)
		canonPath := filepath.Join(dir, canon)
		if _, statErr := c.fs.Stat(canonPath); statErr == nil {
			if rmErr := c.fs.Remove(parked); rmErr != nil {
				logging.Warnf("parked backup sweep %s: %v", parked, rmErr)
				continue
			}
			healed++
			continue
		} else if !errors.Is(statErr, afero.ErrFileNotFound) {
			// Do not rename over an indeterminate canonical path.
			logging.Warnf("parked backup sweep %s: canonical indeterminate (%v) — kept both", parked, statErr)
			continue
		}
		if rnErr := c.fs.Rename(parked, canonPath); rnErr != nil {
			logging.Warnf("parked backup restore %s→%s: %v", parked, canonPath, rnErr)
			continue
		}
		healed++
	}
	if len(pendingRsbak) > 0 {
		healed += c.arbitrateParkedRescrapeBackups(ctx, jobID, dir, pendingRsbak, strandedMeta, commitTokens)
	}

	// Skip finalization if rescan fails so needed provenance records are never dropped.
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
			cb := n2[:idx]
			if strings.HasSuffix(cb, fullImageSuffix) {
				cb = strings.TrimSuffix(cb, fullImageSuffix)
			} else {
				cb = strings.TrimSuffix(cb, jpgExtension)
			}
			pendingBases[strings.ToLower(strings.TrimSpace(cb))] = true // case-fold for matching
		}
		for _, m := range strandedMarkers {
			if remaining[m.nonce] && (m.hasProvenance || m.readFailed) {
				continue // marker retained: legs unresolved — provenance must persist
			}
			if rmErr := c.fs.Remove(filepath.Join(dir, m.name)); rmErr != nil {
				logging.Warnf("in-flight marker sweep %s: %v", m.name, rmErr)
				continue
			}
			healed++
		}
		// Sweep commit tokens once no parked leg remains for that base.
		for _, tok := range commitTokens {
			if pendingBases[strings.ToLower(strings.TrimSpace(tok.base))] {
				continue
			}
			if rmErr := c.fs.Remove(filepath.Join(dir, tok.name)); rmErr != nil {
				logging.Warnf("commit token sweep %s: %v", tok.name, rmErr)
				continue
			}
			healed++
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

// arbitrateParkedRescrapeBackups settles .rsbak backups newest-first against
// stranded markers, commit tokens, and the durable job row; any ambiguity keeps both files.
func (c *TempDirCleaner) arbitrateParkedRescrapeBackups(ctx context.Context, jobID, dir string, pending []pendingPark, stranded map[string]inFlightMeta, tokens []commitToken) int {
	byCanon := map[string][]pendingPark{}
	for _, p := range pending {
		// Group case-insensitively so casing variants unwind in true newest-first order.
		byCanon[strings.ToLower(p.canon)] = append(byCanon[strings.ToLower(p.canon)], p)
	}
	nonceTime, nonceSeq := func(n string) uint64 {
		p := strings.Split(n, ".")
		v, _ := strconv.ParseUint(p[0], 16, 64)
		return v
	}, func(n string) uint64 {
		p := strings.Split(n, ".")
		v, _ := strconv.ParseUint(p[1], 16, 64)
		return v
	}
	healed := 0
	for _, list := range byCanon {
		// newest-op FIRST: chained crashed ops form a stack — unwinding oldest
		// first would re-restore older backup bytes over the newer op's rewind.
		sort.Slice(list, func(i, j int) bool {
			hi, hj := nonceTime(list[i].nonce), nonceTime(list[j].nonce)
			if hi != hj {
				return hi > hj
			}
			return nonceSeq(list[i].nonce) > nonceSeq(list[j].nonce)
		})
		for _, p := range list {
			parked := filepath.Join(dir, p.name)
			// Keep original casing for fs ops on case-sensitive filesystems.
			canonPath := filepath.Join(dir, p.canon)
			if _, statErr := c.fs.Stat(canonPath); statErr != nil {
				if !os.IsNotExist(statErr) {
					logging.Warnf("parked backup sweep %s: canonical indeterminate (%v) — kept both", parked, statErr)
					continue
				}
				if rnErr := c.fs.Rename(parked, canonPath); rnErr != nil {
					logging.Warnf("parked backup restore %s→%s: %v", parked, canonPath, rnErr)
					continue
				}
				healed++
				continue
			}
			meta, ok := stranded[p.nonce]
			if !ok {
				logging.Warnf("parked backup sweep %s: no op provenance — kept both", parked)
				continue
			}
			base := p.canon
			if strings.HasSuffix(base, fullImageSuffix) {
				base = strings.TrimSuffix(base, fullImageSuffix)
			} else {
				base = strings.TrimSuffix(base, jpgExtension)
			}
			if !strings.EqualFold(strings.TrimSpace(meta.PosterID), base) {
				logging.Warnf("parked backup sweep %s: provenance id %q mismatches owner %q — kept both", parked, meta.PosterID, base)
				continue
			}
			// Attribute by commit token first rather than bare family revision advance.
			if tok := tokenForNonce(tokens, p.nonce); tok != nil {
				// Token proves in-memory commit only; require durable revision advance to drop backup.
				rev, decidable := c.posterDurableRevision(ctx, jobID, meta.PosterID)
				if !decidable {
					logging.Warnf("parked backup sweep %s: durable revision undecidable — kept both", parked)
					continue
				}
				if rev > meta.PrevRevision {
					if rmErr := c.fs.Remove(parked); rmErr != nil {
						logging.Warnf("parked backup sweep %s: %v", parked, rmErr)
						continue
					}
					healed++
					continue
				}
				if rnErr := c.fs.Rename(parked, canonPath); rnErr != nil {
					logging.Warnf("parked backup restore %s→%s: %v", parked, canonPath, rnErr)
					continue
				}
				healed++
				continue
			}
			if fToks := foreignTokensForBase(tokens, base, p.nonce); len(fToks) > 0 {
				// Trust only foreign tokens whose winning op provably committed durably.
				trusted := make([]commitToken, 0, len(fToks))
				for _, t := range fToks {
					wm, wok := stranded[t.nonce]
					if !wok {
						continue // token without its Sentinel context stays untrusted
					}
					rev, okRev := c.posterDurableRevision(ctx, jobID, wm.PosterID)
					if okRev && rev > wm.PrevRevision {
						trusted = append(trusted, t)
					}
				}
				if len(trusted) == 0 {
					logging.Warnf("parked backup sweep %s: commit tokens present but none provably durabled — kept both", parked)
					continue
				}
				bakData, bErr := afero.ReadFile(c.fs, parked)
				canonData, cErr := afero.ReadFile(c.fs, canonPath)
				matchedCanon := false
				matchedBak := false
				if bErr == nil && cErr == nil {
					for _, t := range trusted {
						wantSHA := tokenLegSHA(t.meta, p.canon)
						if wantSHA == "" {
							continue
						}
						switch poster.SHA256Hex(canonData) == wantSHA {
						case true:
							matchedCanon = true
						}
						if poster.SHA256Hex(bakData) == wantSHA {
							matchedBak = true
						}
					}
				}
				switch {
				case matchedCanon:
					if rmErr := c.fs.Remove(parked); rmErr != nil {
						logging.Warnf("parked backup sweep %s: %v", parked, rmErr)
						continue
					}
					healed++
					continue
				case matchedBak:
					if rnErr := c.fs.Rename(parked, canonPath); rnErr != nil {
						logging.Warnf("parked backup restore %s→%s: %v", parked, canonPath, rnErr)
						continue
					}
					healed++
					continue
				default:
					logging.Warnf("parked backup sweep %s: commit present but content ambiguous — kept both", parked)
				}
				continue
			}
			rev, decidable := c.posterDurableRevision(ctx, jobID, meta.PosterID)
			if !decidable {
				logging.Warnf("parked backup sweep %s: durable revision undecidable — kept both", parked)
				continue
			}
			if rev > meta.PrevRevision {
				// Without a commit token, revision advance cannot be attributed to this op.
				logging.Warnf("parked backup sweep %s: revision advanced without op-attributed commit token — kept both", parked)
				continue
			}
			// the commit never landed: canonical holds stranded generation —
			// restore the committed backup over it.
			if rnErr := c.fs.Rename(parked, canonPath); rnErr != nil {
				logging.Warnf("parked backup restore %s→%s: %v", parked, canonPath, rnErr)
				continue
			}
			healed++
		}
	}
	return healed
}

// isParkedBackupName requires ".rsbak." immediately after the jpg suffix.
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

// commitAnchored mirrors markerAnchored for the ".commit-" lane: prefix plus
// the hex.hex nonce tail — never a parked-leg interpretation.
func commitAnchored(name string) bool {
	return strings.HasPrefix(name, commitWitnessPrefix) && poster.HexLowerHexTail(name)
}

// tokenForNonce finds the commit token produced by the SAME op (nonce pair).
func tokenForNonce(tokens []commitToken, nonce string) *commitToken {
	for i := range tokens {
		if tokens[i].nonce == nonce {
			return &tokens[i]
		}
	}
	return nil
}

// foreignTokensForBase lists every other op's commit token for base.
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

// posterDurableRevision returns the highest durable revision for posterID, or (_, false) if undecidable.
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
		// nil rows cannot exist here: jobpersist.Decode drops null entries.
		id := ""
		if r.Movie != nil {
			id = strings.TrimSpace(r.Movie.ID)
		}
		if id == "" {
			id = strings.TrimSpace(r.FileMatchInfo.MovieID)
		}
		if !strings.EqualFold(id, want) {
			continue
		}
		if !found || r.Revision > best {
			best, found = r.Revision, true
		}
	}
	return best, found
}

// reconcilePromoteWitness arbitrates a .promote- witness against the target
// row's durable revision, keeping the witness until reversals and .bak sweeps succeed.
func (c *TempDirCleaner) reconcilePromoteWitness(ctx context.Context, dir, jobID, wpath string) int {
	data, err := afero.ReadFile(c.fs, wpath)
	var w poster.PromoteWitness
	if err != nil || json.Unmarshal(data, &w) != nil || w.PosterID == "" || w.URL == "" {
		logging.Warnf("promote witness %s unreadable/corrupt — left in place", wpath)
		return 0
	}
	if !poster.IsSafePosterFileID(w.PosterID) {
		logging.Warnf("promote witness %s carries an unsafe poster id — left in place", wpath)
		return 0
	}
	job, jerr := c.jobRepo.FindByID(ctx, jobID)
	switch {
	case errors.Is(jerr, database.ErrNotFound):
		return 0 // orphaned dir: the staleness sweep owns removal
	case jerr != nil:
		logging.Warnf("promote reconcile: job %s lookup failed: %v", jobID, jerr)
		return 0
	}
	// Require target ResultID, PosterID, URL, and Revision > PrevRevision.
	committed := false
	var results map[string]*resultstore.MovieResult
	if job != nil {
		if res, ok := arbitrateResults(job); ok {
			results = res
		} else {
			return 0
		}
		for _, r := range results {
			if r != nil && r.ResultID == w.ResultID && r.Movie != nil &&
				strings.EqualFold(r.Movie.ID, w.PosterID) && r.Movie.Poster.PosterURL == w.URL &&
				r.Revision > w.PrevRevision {
				committed = true
				break
			}
		}
	}
	reversed := 0
	if !committed {
		clean := true
		// Compare canonical content hash against OldSHA so already-restored legs survive.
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
			bakExists := bakErr == nil
			canonExists := canonErr == nil
			if bakExists {
				if canonExists {
					data, rdErr := afero.ReadFile(c.fs, canon)
					if rdErr != nil {
						clean = false
						logging.Warnf("promote reconcile: read %s: %v", canon, rdErr)
						continue
					}
					if poster.SHA256Hex(data) != oldSHA {
						if rmErr := c.fs.Remove(canon); rmErr != nil {
							clean = false
							logging.Warnf("promote reconcile: drop uncommitted %s: %v", canon, rmErr)
							continue
						}
					}
				}
				if rnErr := c.fs.Rename(bak, canon); rnErr != nil {
					clean = false
					logging.Warnf("promote reconcile: restore %s→%s: %v", bak, canon, rnErr)
					continue
				}
				reversed++
				continue
			}
			if !canonExists {
				continue // leg settled — nothing on either side
			}
			if oldSHA == "" {
				// No pre-op bytes existed ⇒ canon is uncommitted promoted bytes.
				if rmErr := c.fs.Remove(canon); rmErr != nil {
					clean = false
					logging.Warnf("promote reconcile: drop uncommitted %s: %v", canon, rmErr)
				}
				continue
			}
			data, rdErr := afero.ReadFile(c.fs, canon)
			if rdErr != nil {
				clean = false
				logging.Warnf("promote reconcile: read %s: %v", canon, rdErr)
				continue
			}
			if poster.SHA256Hex(data) != oldSHA {
				if rmErr := c.fs.Remove(canon); rmErr != nil {
					clean = false
					logging.Warnf("promote reconcile: drop uncommitted %s: %v", canon, rmErr)
				}
			}
			// hash-equal ⇒ already restored on an earlier startup — keep.
		}
		if !clean {
			return reversed // witness survives for the next startup retry
		}
	}
	// Sweep .bak files before the witness so failures retain the witness for retry.
	for _, sfx := range []string{fullImageSuffix, jpgExtension} {
		bak := filepath.Join(dir, w.PosterID+sfx+".bak")
		if rmErr := c.fs.Remove(bak); rmErr != nil && !os.IsNotExist(rmErr) {
			logging.Warnf("promote reconcile: bak sweep %s: %v", bak, rmErr)
			return reversed // witness survives for retry
		}
	}
	if rmErr := c.fs.Remove(wpath); rmErr != nil && !os.IsNotExist(rmErr) {
		logging.Warnf("promote witness sweep %s: %v", wpath, rmErr)
	}
	return reversed
}

// reconcileCropWitness promotes a staged crop if its commit landed, otherwise
// drops the staged files, removing the witness only after settlement.
func (c *TempDirCleaner) reconcileCropWitness(ctx context.Context, dir, jobID, wpath string) int {
	data, err := afero.ReadFile(c.fs, wpath)
	var w poster.CropWitness
	if err != nil || json.Unmarshal(data, &w) != nil || w.PosterID == "" || w.ResultID == "" || w.StageID == "" || w.CroppedURL == "" {
		logging.Warnf("crop witness %s unreadable/corrupt — left in place", wpath)
		return 0
	}
	if !poster.IsSafePosterFileID(w.PosterID) || !poster.IsSafePosterFileID(w.StageID) {
		logging.Warnf("crop witness %s carries unsafe id fields — left in place", wpath)
		return 0
	}
	job, jerr := c.jobRepo.FindByID(ctx, jobID)
	switch {
	case errors.Is(jerr, database.ErrNotFound):
		return 0
	case jerr != nil:
		logging.Warnf("crop reconcile: job %s lookup failed: %v", jobID, jerr)
		return 0
	}
	committed := false
	var results map[string]*resultstore.MovieResult
	if job != nil {
		if res, ok := arbitrateResults(job); ok {
			results = res
		} else {
			return 0
		}
		for _, r := range results {
			if r != nil && r.ResultID == w.ResultID && r.Movie != nil &&
				strings.EqualFold(r.Movie.ID, w.PosterID) &&
				r.Movie.Poster.CroppedPosterURL == w.CroppedURL && r.Revision > w.PrevRevision {
				committed = true
				break
			}
		}
	}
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
			// Retain witness on transient stat errors so the next startup retries.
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
	if rmErr := c.fs.Remove(wpath); rmErr != nil && !os.IsNotExist(rmErr) {
		logging.Warnf("crop witness sweep %s: %v", wpath, rmErr)
	}
	return promoted
}

// StartStaleTempCleanup starts a background goroutine that periodically cleans
// up stale temp poster directories. Returns a stop channel that should be closed
// on shutdown to stop the cleanup loop.
