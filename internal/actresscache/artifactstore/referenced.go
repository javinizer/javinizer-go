package artifactstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"

	"github.com/javinizer/javinizer-go/internal/actresscache"
)

// LoadReferencedSnapshot reads exactly one immutable object referenced by an already admitted durable job.
func (s *Store) LoadReferencedSnapshot(ctx context.Context, digest string) (*actresscache.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validDigest(digest) {
		return nil, fmt.Errorf("invalid referenced artifact digest")
	}
	data, err := s.readRegular(ctx, digest+".ndjson", s.limits.Artifact.MaxBytes)
	if err != nil {
		return nil, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
		return nil, fmt.Errorf("referenced artifact digest mismatch")
	}
	snapshot, err := actresscache.Decode(ctx, bytes.NewReader(data), s.limits.Artifact)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(data, snapshot.Bytes()) {
		return nil, fmt.Errorf("referenced artifact must already be canonical")
	}
	for _, record := range snapshot.Records() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if record.Source != "r18dev" {
			return nil, fmt.Errorf("referenced artifact source must be r18dev")
		}
	}
	return snapshot, nil
}
