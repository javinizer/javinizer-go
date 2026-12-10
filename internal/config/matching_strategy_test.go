package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateConfig_MatchingStrategy(t *testing.T) {
	cases := []struct {
		name      string
		strategy  string
		modelPath string
		wantErr   string
	}{
		{name: "empty defaults to regex semantics", strategy: "", wantErr: ""},
		{name: "explicit regex", strategy: "regex", wantErr: ""},
		{name: "canine requires model path", strategy: "canine", modelPath: "", wantErr: "canine_model_path"},
		{name: "canine with model path", strategy: "canine", modelPath: "/models/canine.bin", wantErr: ""},
		{name: "unknown strategy rejected", strategy: "byt5", wantErr: "file_matching.strategy"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig(nil, nil)
			cfg.Matching.Strategy = tc.strategy
			cfg.Matching.CanineModelPath = tc.modelPath

			err := ValidateConfig(cfg)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}
