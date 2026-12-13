package resultstore

import "fmt"

// ScrapeReplacementProvenance retains legacy attribution when a successful
// scrape has none, while replacing evidence as a whole (nil clears opt-out).
// The returned data is owned and safe to publish under the result store lock.
func ScrapeReplacementProvenance(current, incoming *ProvenanceData) *ProvenanceData {
	if incoming != nil && (incoming.FieldSources != nil || incoming.ActressSources != nil || incoming.ScraperResults != nil) {
		return incoming.Clone()
	}
	out := current.Clone()
	if incoming != nil && incoming.OfflineEvidence != nil {
		if out == nil {
			out = &ProvenanceData{}
		}
		out.OfflineEvidence = incoming.OfflineEvidence.Clone()
	} else if out != nil {
		out.OfflineEvidence = nil
	}
	return out
}

// CommitResultAndProvenance atomically writes a result and its provenance under
// one store lock with optimistic revision checking.
func (rt *ResultTracker) CommitResultAndProvenance(filePath string, result *MovieResult, expectedRevision uint64, prov *ProvenanceData) error {
	return rt.CommitFamilyAndProvenance(filePath, result, expectedRevision, nil, prov, nil)
}

// CommitFamilyAndProvenance publishes all parts and their provenance atomically.
// The optional beforeCommit hook runs outside the store lock. A revision conflict
// before or after the hook prevents publication but does not undo hook effects.
func (rt *ResultTracker) CommitFamilyAndProvenance(filePath string, result *MovieResult, expectedRevision uint64, siblings map[string]uint64, prov *ProvenanceData, beforeCommit func()) error {
	if result == nil {
		return fmt.Errorf("cannot commit nil result")
	}
	validateLocked := func() error {
		var revision uint64
		if current := rt.Results[filePath]; current != nil {
			revision = current.Revision
		}
		if revision != expectedRevision {
			return fmt.Errorf("conflict: expected revision %d, got %d", expectedRevision, revision)
		}
		for path, want := range siblings {
			current := rt.Results[path]
			if path == filePath || current == nil || current.Revision != want {
				return fmt.Errorf("conflict: expected sibling %s at revision %d", path, want)
			}
		}
		return nil
	}
	if beforeCommit != nil {
		rt.mu.RLock()
		err := validateLocked()
		rt.mu.RUnlock()
		if err != nil {
			return err
		}
		beforeCommit()
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if err := validateLocked(); err != nil {
		return err
	}
	owned := rt.publishScrapeLocked(filePath, result, expectedRevision, prov, false)
	for path, revision := range siblings {
		rt.publishScrapeLocked(path, result, revision, prov, true)
	}
	rt.recalculateProgressLocked()
	result.Revision, result.ResultID, result.FileMatchInfo = owned.Revision, owned.ResultID, owned.FileMatchInfo
	return nil
}

func (rt *ResultTracker) publishScrapeLocked(filePath string, result *MovieResult, expectedRevision uint64, prov *ProvenanceData, sibling bool) *MovieResult {
	current := rt.Results[filePath]
	owned := result.Clone()
	if info, ok := rt.FileMatchInfo[filePath]; ok {
		owned.FileMatchInfo = info
	} else if sibling {
		owned.FileMatchInfo = current.FileMatchInfo
	}
	if sibling && owned.Movie != nil && owned.FileMatchInfo.Name != "" {
		owned.Movie.OriginalFileName = owned.FileMatchInfo.Name
	}
	owned.Revision = expectedRevision + 1
	if current != nil && (sibling || current.ResultID != "") {
		owned.ResultID = current.ResultID
	}
	ownedProv := ScrapeReplacementProvenance(rt.Provenance[filePath], prov)
	rt.reindexFilePathLocked(filePath, current, owned)
	rt.Results[filePath] = owned
	if ownedProv != nil {
		if rt.Provenance == nil {
			rt.Provenance = make(map[string]*ProvenanceData)
		}
		rt.Provenance[filePath] = ownedProv
	}
	return owned
}
