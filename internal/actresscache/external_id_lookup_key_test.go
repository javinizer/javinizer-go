package actresscache_test

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"github.com/stretchr/testify/require"
)

func TestExternalIDLookupKeyPreservesExactLookup(t *testing.T) {
	s := build(t, evidence())
	require.Equal(t, actresscache.UniqueLookupResult{}, s.LookupUniqueKey(actresscache.ExternalIDLookupKey{}))

	for _, ref := range []struct {
		ref     actresscache.ExternalID
		wantErr bool
		ambig   bool
		found   bool
	}{
		{ref: actresscache.ExternalID{Namespace: "dmm", Value: "7"}, ambig: true},
		{ref: actresscache.ExternalID{Namespace: "dmm", Value: "07"}},
		{ref: actresscache.ExternalID{Namespace: "other", Value: "01"}, found: true},
		{ref: actresscache.ExternalID{Namespace: "DMM", Value: "7"}, wantErr: true},
	} {
		t.Run(ref.ref.Namespace+"/"+ref.ref.Value, func(t *testing.T) {
			key, err := actresscache.NewExternalIDLookupKey(ref.ref.Namespace, ref.ref.Value)
			if ref.wantErr {
				require.Error(t, err)
				require.Equal(t, actresscache.UniqueLookupResult{}, s.LookupUniqueKey(key))
				return
			}
			require.NoError(t, err)
			got := s.LookupUniqueKey(key)
			require.Equal(t, ref.ambig, got.Ambiguous)
			require.Equal(t, ref.found, got.Candidate != nil)
			if ref.found {
				got.Candidate.Metadata.Aliases[0] = "changed"
				got.Candidate.ExternalIDs[0].Value = "changed"
				again := s.LookupUniqueKey(key)
				require.NotEqual(t, got.Candidate, again.Candidate)
			}
		})
	}
}
