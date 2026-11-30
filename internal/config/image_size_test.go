package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestImageSizeCapDefaultsAndValidation(t *testing.T) {
	defaults := DefaultConfig(nil, nil).Output.MediaFormat
	assert.Equal(t, 0, defaults.MaxImageSizeKB, "no cap by default")
	assert.Equal(t, 85, defaults.ImageQuality)

	tests := []struct {
		name    string
		maxKB   int
		quality int
		wantErr string
	}{
		{name: "disabled ignores quality", maxKB: 0, quality: 0},
		{name: "enabled with valid quality", maxKB: 1024, quality: 85},
		{name: "quality upper bound", maxKB: 1024, quality: 100},
		{name: "quality lower bound", maxKB: 1024, quality: 1},
		{name: "negative size", maxKB: -1, quality: 85, wantErr: "output.max_image_size_kb"},
		{name: "quality too low", maxKB: 1024, quality: 0, wantErr: "output.image_quality"},
		{name: "quality too high", maxKB: 1024, quality: 101, wantErr: "output.image_quality"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig(nil, nil)
			cfg.Output.MediaFormat.MaxImageSizeKB = tt.maxKB
			cfg.Output.MediaFormat.ImageQuality = tt.quality
			err := cfg.Validate()
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestImageSizeCapYAMLKeys(t *testing.T) {
	var cfg OutputMediaFormatConfig
	require.NoError(t, yaml.Unmarshal([]byte("max_image_size_kb: 2048\nimage_quality: 80\n"), &cfg))
	assert.Equal(t, 2048, cfg.MaxImageSizeKB)
	assert.Equal(t, 80, cfg.ImageQuality)
}
