package scraperconfig

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestFallbackOnlyAndActressThumbFromDBRoundTrip(t *testing.T) {
	var fromYAML ScraperSettings
	require.NoError(t, yaml.Unmarshal([]byte("enabled: true\nfallback_only: true\nactress_thumb_from_db: true\n"), &fromYAML))
	assert.True(t, fromYAML.FallbackOnly)
	assert.True(t, fromYAML.ActressThumbFromDB)

	out, err := yaml.Marshal(fromYAML)
	require.NoError(t, err)
	assert.Contains(t, string(out), "fallback_only: true")
	assert.Contains(t, string(out), "actress_thumb_from_db: true")

	var fromJSON ScraperSettings
	data, err := json.Marshal(fromYAML)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &fromJSON))
	assert.True(t, fromJSON.FallbackOnly)
	assert.True(t, fromJSON.ActressThumbFromDB)

	off, err := yaml.Marshal(ScraperSettings{Enabled: true})
	require.NoError(t, err)
	assert.NotContains(t, string(off), "fallback_only", "unset flags are omitted")
	assert.NotContains(t, string(off), "actress_thumb_from_db")
}
