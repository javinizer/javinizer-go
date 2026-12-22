package mediainfo

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCLIProber_Name(t *testing.T) {
	prober := newCLIProber(nil)
	assert.Equal(t, "mediainfo-cli", prober.Name())
}

func TestCLIProber_CanProbe(t *testing.T) {
	tests := []struct {
		name     string
		enabled  bool
		header   []byte
		expected bool
	}{
		{
			name:     "Enabled - any header",
			enabled:  true,
			header:   []byte{0x00, 0x01, 0x02},
			expected: true,
		},
		{
			name:     "Disabled - any header",
			enabled:  false,
			header:   []byte{0x00, 0x01, 0x02},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &mediaInfoConfig{
				CLIEnabled: tt.enabled,
				CLIPath:    "mediainfo",
				CLITimeout: 30,
			}
			prober := newCLIProber(cfg)
			result := prober.canProbe(tt.header)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestCLIProber_Probe_Disabled(t *testing.T) {
	cfg := &mediaInfoConfig{
		CLIEnabled: false,
		CLIPath:    "mediainfo",
		CLITimeout: 30,
	}
	prober := newCLIProber(cfg)

	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "test.mp4")
	err := os.WriteFile(tmpFile, []byte("dummy"), 0644)
	require.NoError(t, err)

	f, err := os.Open(tmpFile)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	_, err = prober.Probe(context.Background(), f)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

func TestParseMediaInfoJSON_ValidVideo(t *testing.T) {
	jsonData := `{
		"media": {
			"track": [
				{
					"@type": "General",
					"Format": "MPEG-4",
					"Duration": "120000.000",
					"OverallBitRate": "5000000"
				},
				{
					"@type": "Video",
					"Format": "AVC",
					"Width": "1920",
					"Height": "1080",
					"FrameRate": "29.970",
					"Format_Profile": "High"
				},
				{
					"@type": "Audio",
					"Format": "AAC",
					"Channels": "2",
					"SamplingRate": "48000"
				}
			]
		}
	}`

	info, err := parseMediaInfoJSON([]byte(jsonData))

	require.NoError(t, err)
	assert.Equal(t, "mpeg-4", info.Container)
	assert.InDelta(t, 120.0, info.Duration, 0.1)
	assert.Equal(t, 5000, info.Bitrate) // 5Mbps -> 5000 kbps
	assert.Equal(t, "h264", info.VideoCodec)
	assert.Equal(t, 1920, info.Width)
	assert.Equal(t, 1080, info.Height)
	assert.InDelta(t, 29.970, info.FrameRate, 0.001)
	assert.Equal(t, "aac", info.AudioCodec)
	assert.Equal(t, 2, info.AudioChannels)
	assert.Equal(t, 48000, info.SampleRate)
}

func TestParseInt(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		expected    int
		expectError bool
	}{
		{"Simple integer", "1920", 1920, false},
		{"Integer with spaces", "1 920", 1920, false},
		{"Integer with pixels suffix", "1920 pixels", 1920, false},
		{"Integer with Hz suffix", "48000 Hz", 48000, false},
		{"Decimal notation", "1920.000", 1920, false},
		{"Float with spaces", "48 000.500", 48000, false},
		{"Negative number", "-10", -10, false},
		{"Invalid string", "invalid", 0, true},
		{"Empty string", "", 0, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := parseInt(tt.input)
			if tt.expectError {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.expected, result)
			}
		})
	}
}

func TestNormalizeCodecName(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"AVC to h264", "AVC", "h264"},
		{"avc lowercase", "avc", "h264"},
		{"AVC with profile", "AVC_High", "h264"},
		{"HEVC to h265", "HEVC", "h265"},
		{"hevc lowercase", "hevc", "h265"},
		{"HEVC with profile", "HEVC_Main", "h265"},
		{"MPEG-4 Visual", "MPEG-4 Visual", "mpeg4"},
		{"MPEG Video", "MPEG Video", "mpeg"},
		{"Spaces to underscores", "Screen Video 2", "screen_video_2"},
		{"Slashes to underscores", "MPEG-4/ISO", "mpeg-4_iso"},
		{"Already normalized", "vp9", "vp9"},
		{"Mixed case", "VP9", "vp9"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := normalizeCodecName(tt.input)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestCLIProber_Probe_Timeout tests the CLI prober timeout behavior
func TestCLIProber_Probe_Timeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Shell scripts cannot be executed directly on Windows")
	}

	// Use a script that sleeps longer than the timeout
	tmpDir := t.TempDir()
	scriptPath := filepath.Join(tmpDir, "slow_script.sh")
	err := os.WriteFile(scriptPath, []byte("#!/bin/sh\nexec sleep 10"), 0755)
	require.NoError(t, err)

	cfg := &mediaInfoConfig{
		CLIEnabled: true,
		CLIPath:    scriptPath,
		CLITimeout: 1, // 1 second timeout
	}
	prober := newCLIProber(cfg)

	tmpFile := filepath.Join(tmpDir, "test.mp4")
	err = os.WriteFile(tmpFile, []byte("dummy"), 0644)
	require.NoError(t, err)

	f, err := os.Open(tmpFile)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	_, err = prober.Probe(context.Background(), f)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "timed out")
}

// TestCLIProber_Probe_InvalidFilePath tests handling of invalid file content
func TestCLIProber_Probe_InvalidFilePath(t *testing.T) {
	cfg := &mediaInfoConfig{
		CLIEnabled: true,
		CLIPath:    "echo", // Use echo as a simple command
		CLITimeout: 30,
	}
	prober := newCLIProber(cfg)

	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "test.mp4")
	err := os.WriteFile(tmpFile, []byte("dummy content"), 0644)
	require.NoError(t, err)

	f, err := os.Open(tmpFile)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	// This should fail because mediainfo can't parse the content
	_, err = prober.Probe(context.Background(), f)
	// Expected to fail - we're testing error handling
	assert.Error(t, err)
}
