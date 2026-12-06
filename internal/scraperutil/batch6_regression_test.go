package scraperutil

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBatch6_ResolveURLRootRelativeQueryAndFragment(t *testing.T) {
	assert.Equal(t,
		"https://www.aventertainments.com/ppv/detail?id=123&lang=1#top",
		ResolveURL("https://www.aventertainments.com/ppv/search", "/ppv/detail?id=123&lang=1#top"),
	)
}

func TestBatch6_ParseDateSingleDigitUSFormat(t *testing.T) {
	got := ParseDate("3-5-2024")
	require.NotNil(t, got)
	assert.Equal(t, time.Date(2024, 3, 5, 0, 0, 0, 0, time.UTC), *got)
}
