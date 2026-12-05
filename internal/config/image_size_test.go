package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestImageSizeCapDefaultsAndValidation(t *testing.T) {
	defaults := DefaultConfig(nil, nil).Output.MediaFormat
	assert.Equal(t, 0, defaults.MaxImageWidth, "no limits by default")
	assert.Equal(t, 0, defaults.MaxImageHeight)
	assert.Equal(t, 0, defaults.MaxImageSizeKB)
	assert.Equal(t, 85, defaults.ImageQuality)

	tests := []struct {
		name    string
		maxW    int
		maxH    int
		maxKB   int
		quality int
		wantErr string
	}{
		{name: "resolution limit with valid quality", maxW: 3000, maxH: 3000, quality: 95},
		{name: "negative width", maxW: -1, quality: 85, wantErr: "output.max_image_width"},
		{name: "negative height", maxH: -1, quality: 85, wantErr: "output.max_image_width"},
		{name: "resolution limit with invalid quality", maxW: 3000, quality: 0, wantErr: "output.image_quality"},
		{name: "disabled ignores quality", maxKB: 0, quality: 0},
		{name: "enabled with valid quality", maxKB: 1024, quality: 85},
		{name: "quality upper bound", maxKB: 1024, quality: 100},
		{name: "quality lower bound", maxKB: 1024, quality: 1},
		{name: "negative size", maxKB: -1, quality: 85, wantErr: "max_image_size_kb"},
		{name: "quality too low", maxKB: 1024, quality: 0, wantErr: "output.image_quality"},
		{name: "quality too high", maxKB: 1024, quality: 101, wantErr: "output.image_quality"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig(nil, nil)
			cfg.Output.MediaFormat.MaxImageWidth = tt.maxW
			cfg.Output.MediaFormat.MaxImageHeight = tt.maxH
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
	require.NoError(t, yaml.Unmarshal([]byte("max_image_width: 3000\nmax_image_height: 2000\nmax_image_size_kb: 2048\nimage_quality: 80\n"), &cfg))
	assert.Equal(t, 3000, cfg.MaxImageWidth)
	assert.Equal(t, 2000, cfg.MaxImageHeight)
	assert.Equal(t, 2048, cfg.MaxImageSizeKB)
	assert.Equal(t, 80, cfg.ImageQuality)
}
