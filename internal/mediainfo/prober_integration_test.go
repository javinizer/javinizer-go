package mediainfo

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProberRegistry_ProbeWithFallback_UnsupportedFormat(t *testing.T) {
	tmpDir := t.TempDir()
	unknownPath := filepath.Join(tmpDir, "unknown.bin")

	err := os.WriteFile(unknownPath, []byte("UNKNOWN_FORMAT_HEADER_DATA"), 0644)
	require.NoError(t, err)

	f, err := os.Open(unknownPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	cfg := defaultMediaInfoConfig()
	registry := newProberRegistry(cfg)

	_, err = registry.probeWithFallback(context.Background(), f)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported container format")
}

func TestAnalyzeWithConfig_InvalidFile(t *testing.T) {
	cfg := defaultMediaInfoConfig()
	_, err := analyzeWithConfig(context.Background(), "/nonexistent/file.mp4", cfg)
	assert.Error(t, err)
}

func TestAnalyzeWithConfig_TooSmallFile(t *testing.T) {
	tmpDir := t.TempDir()
	smallPath := filepath.Join(tmpDir, "tiny.mp4")

	err := os.WriteFile(smallPath, []byte("tiny"), 0644)
	require.NoError(t, err)

	cfg := defaultMediaInfoConfig()
	_, err = analyzeWithConfig(context.Background(), smallPath, cfg)
	assert.Error(t, err)
}
