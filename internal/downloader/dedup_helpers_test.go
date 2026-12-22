package downloader

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDedupHelpers_ReleaseDownloadOwnerClaim(t *testing.T) {
	var dedup sync.Map
	PrimeDownloadOwners(&dedup, map[string]string{"movie-1": "owner-a"})

	ReleaseDownloadOwnerClaim(&dedup, "movie-1", "owner-b")
	_, stillPresent := dedup.Load(ownerClaimKey("movie-1"))
	assert.True(t, stillPresent)

	ReleaseDownloadOwnerClaim(&dedup, "movie-1", "owner-a")
	_, afterRelease := dedup.Load(ownerClaimKey("movie-1"))
	assert.False(t, afterRelease)

	finishDownloadReservation(&dedup, "unused", nil, false)
}
