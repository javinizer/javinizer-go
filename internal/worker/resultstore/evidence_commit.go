package resultstore

import "fmt"

// AtomicResultCommitter is an optional capability: an evidence-bearing rescrape
// requires one store-lock CAS for both result and provenance. Keeping it optional
// preserves compatibility with legacy stores, which cannot publish evidence.
type AtomicResultCommitter interface {
	CommitResultAndProvenance(string, *MovieResult, uint64, *ProvenanceData) error
}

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
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if result == nil {
		return fmt.Errorf("cannot commit nil result")
	}
	current := rt.Results[filePath]
	var revision uint64
	if current != nil {
		revision = current.Revision
	}
	if revision != expectedRevision {
		return fmt.Errorf("conflict: expected revision %d, got %d", expectedRevision, revision)
	}
	owned := result.Clone()
	if info, ok := rt.FileMatchInfo[filePath]; ok {
		owned.FileMatchInfo = info
	}
	owned.Revision = expectedRevision + 1
	if current != nil && current.ResultID != "" {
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
	rt.recalculateProgressLocked()
	result.Revision, result.ResultID, result.FileMatchInfo = owned.Revision, owned.ResultID, owned.FileMatchInfo
	return nil
}
