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
	_, ok := dedup.Load(ownerClaimKey("movie-1"))
	assert.True(t, ok)
	ReleaseDownloadOwnerClaim(&dedup, "movie-1", "owner-a")
	_, ok = dedup.Load(ownerClaimKey("movie-1"))
	assert.False(t, ok)
	finishDownloadReservation(&dedup, "unused", nil, false)
}
