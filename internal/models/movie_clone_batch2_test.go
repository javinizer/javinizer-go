package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMovieClone_DeepCopiesTrustedCollisionSources(t *testing.T) {
	orig := &Movie{
		ContentID:               "ipx00123",
		ID:                      "IPX-123",
		TrustedCollisionSources: []string{"dmm", "r18dev"},
	}
	cloned := orig.Clone()
	require.Equal(t, []string{"dmm", "r18dev"}, cloned.TrustedCollisionSources)

	cloned.TrustedCollisionSources[0] = "mutated"
	assert.Equal(t, []string{"dmm", "r18dev"}, orig.TrustedCollisionSources)

	orig.TrustedCollisionSources = nil
	assert.Nil(t, orig.Clone().TrustedCollisionSources)
}
