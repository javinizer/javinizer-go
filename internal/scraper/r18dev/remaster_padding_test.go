package r18dev

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/remasterid"
	"github.com/stretchr/testify/assert"
)

func TestPaddedRemasterDisplayComparison(t *testing.T) {
	assert.Equal(t, remasterid.FoldCompactDisplay("RCT-156-HD"), remasterid.FoldCompactDisplay("RCT-00156-HD"))
	assert.Equal(t, remasterid.FoldCompactDisplay("DV-818-AI"), remasterid.FoldCompactDisplay("DV-00818AI"))
	assert.NotEqual(t, remasterid.FoldCompactDisplay("RCT-00157-HD"), remasterid.FoldCompactDisplay("RCT-156-HD"))
	assert.True(t, markerVariationAccept([]byte(`{"content_id":"1rct00156h","dvd_id":"RCT-156-HD"}`), "RCT-00156-HD", "h", "rct"))
	assert.False(t, markerVariationAccept([]byte(`{"content_id":"1rct00156h","dvd_id":"RCT-157-HD"}`), "RCT-00156-HD", "h", "rct"))
	assert.False(t, markerVariationAccept([]byte(`{"content_id":"2rct00156h","dvd_id":"RCT-156-HD"}`), "1rct00156h", "h", "rct"))
}
