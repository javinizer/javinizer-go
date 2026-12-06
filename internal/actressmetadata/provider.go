// Package actressmetadata resolves read-only metadata evidence independently of
// movie scrapers. Results are not identity verification or mutation authority.
package actressmetadata

import (
	"context"
	"fmt"

	"github.com/javinizer/javinizer-go/internal/actresscache"
)

// Reference is an exact source-owned ID, never a name or inferred cross-source ID.
type Reference struct{ Source, ID string }

// Query requires exactly one explicit reference or authoritative external-ID claim.
type Query struct {
	Reference *Reference
	Claim     *actresscache.ExternalID
}

func (q Query) lookupKeys() (reference string, claim actresscache.ExternalIDLookupKey, err error) {
	if (q.Reference == nil) == (q.Claim == nil) {
		err = fmt.Errorf("exactly one reference or claim is required")
	} else if q.Reference != nil {
		reference, err = actresscache.SourceKey(q.Reference.Source, q.Reference.ID)
	} else {
		claim, err = actresscache.NewExternalIDLookupKey(q.Claim.Namespace, q.Claim.Value)
	}
	return reference, claim, err
}

// Outcome describes evidence availability without granting mutation authority.
type Outcome string

// Evidence outcomes distinguish missing snapshots, absence, and ambiguity.
const (
	NoSnapshot Outcome = "no_snapshot"
	Unmatched  Outcome = "unmatched"
	Ambiguous  Outcome = "ambiguous"
	Available  Outcome = "evidence_available"
)

// Result retains provenance and the exact artifact generation used for a read.
type Result struct {
	Outcome        Outcome
	SnapshotDigest string
	Evidence       *actresscache.Evidence
}

// Provider resolves read-only evidence from a pinned artifact.
type Provider interface {
	LookupEvidence(context.Context, Query) (Result, error)
}

// SnapshotProvider pins one immutable generation at construction.
type SnapshotProvider struct {
	snapshot *actresscache.Snapshot
	source   string
}

// NewSnapshotProvider pins a snapshot and validates its source namespace.
func NewSnapshotProvider(snapshot *actresscache.Snapshot, source string) (*SnapshotProvider, error) {
	if _, err := actresscache.SourceKey(source, "validation"); err != nil {
		return nil, err
	}
	return &SnapshotProvider{snapshot: snapshot, source: source}, nil
}

// R18DevSource is the fixed namespace shared by the R18Dev snapshot consumers.
const R18DevSource = "r18dev"

// NewR18DevSnapshotProvider pins a snapshot to the fixed R18Dev source.
func NewR18DevSnapshotProvider(snapshot *actresscache.Snapshot) *SnapshotProvider {
	return &SnapshotProvider{snapshot: snapshot, source: R18DevSource}
}

// LookupEvidence returns owned exact-match evidence from the pinned snapshot.
func (p *SnapshotProvider) LookupEvidence(ctx context.Context, q Query) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	referenceKey, claimKey, err := q.lookupKeys()
	if err != nil {
		return Result{}, err
	}
	if p.snapshot == nil {
		return Result{Outcome: NoSnapshot}, nil
	}
	result := Result{Outcome: Unmatched, SnapshotDigest: p.snapshot.Digest()}
	var candidate *actresscache.Evidence
	if q.Reference != nil {
		if q.Reference.Source != p.source {
			return result, nil
		}
		if record, ok := p.snapshot.Get(referenceKey); ok {
			candidate = &record
		}
	} else {
		match := p.snapshot.LookupUniqueKey(claimKey)
		if match.Ambiguous {
			result.Outcome = Ambiguous
			return result, nil
		}
		if match.Candidate != nil && match.Candidate.Source == p.source {
			candidate = match.Candidate
		}
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if candidate != nil {
		result.Outcome = Available
		result.Evidence = candidate
	}
	return result, nil
}
