package config

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestActressSortOrder(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	assert.Equal(t, "original", cfg.Output.Template.ActressSortOrder)
	for _, order := range []string{"", "original", "alphabetical_asc", "alphabetical_desc"} {
		t.Run(order, func(t *testing.T) {
			require.NoError(t, yaml.Unmarshal([]byte("output:\n  actress_sort_order: '"+order+"'\n"), cfg))
			require.NoError(t, cfg.Validate())
			raw, err := json.Marshal(cfg.Output)
			require.NoError(t, err)
			assert.Contains(t, string(raw), `"actress_sort_order":"`+order+`"`)
			var output OutputConfig
			require.NoError(t, json.Unmarshal(raw, &output))
			assert.Equal(t, order, output.Template.ActressSortOrder)
		})
	}
	cfg.Output.Template.ActressSortOrder = "manual"
	require.ErrorContains(t, cfg.Validate(), "output.actress_sort_order")
}
