package nfo

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/mediainfo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnalyzeVideo_WithStubAnalyzer(t *testing.T) {
	gen := NewGenerator(nil, &Config{IncludeStreamDetails: true})
	gen.mediaInfoAnalyze = func(_ context.Context, _ string) (*mediainfo.VideoInfo, error) {
		return &mediainfo.VideoInfo{
			VideoCodec:    "h264",
			Width:         1920,
			Height:        1080,
			AspectRatio:   16.0 / 9.0,
			Duration:      3600,
			AudioCodec:    "aac",
			AudioChannels: 2,
		}, nil
	}

	info, fi := gen.analyzeVideo(context.Background(), "/fake/path.mp4")
	require.NotNil(t, info)
	require.NotNil(t, fi)
	require.NotNil(t, fi.StreamDetails)
	assert.Equal(t, &streamDetails{
		Video: []videoStream{{Codec: "h264", Aspect: 16.0 / 9.0, Width: 1920, Height: 1080, DurationInSeconds: 3600}},
		Audio: []audioStream{{Codec: "aac", Channels: 2}},
	}, fi.StreamDetails)
}

func TestAnalyzeVideo_WithStubAnalyzerError(t *testing.T) {
	gen := NewGenerator(nil, &Config{IncludeStreamDetails: true})
	gen.mediaInfoAnalyze = func(_ context.Context, _ string) (*mediainfo.VideoInfo, error) {
		return nil, assert.AnError
	}

	info, fi := gen.analyzeVideo(context.Background(), "/fake/path.mp4")
	assert.Nil(t, info)
	assert.Nil(t, fi)
}

func TestAnalyzeVideo_WithStubAnalyzerNilOrEmptyDetails(t *testing.T) {
	gen := NewGenerator(nil, &Config{IncludeStreamDetails: true})
	gen.mediaInfoAnalyze = func(_ context.Context, _ string) (*mediainfo.VideoInfo, error) {
		return nil, nil
	}
	info, fi := gen.analyzeVideo(context.Background(), "/fake/path.mp4")
	assert.Nil(t, info)
	assert.Nil(t, fi)

	gen.mediaInfoAnalyze = func(_ context.Context, _ string) (*mediainfo.VideoInfo, error) {
		return &mediainfo.VideoInfo{}, nil
	}
	info, fi = gen.analyzeVideo(context.Background(), "/fake/path.mp4")
	assert.NotNil(t, info)
	assert.Nil(t, fi)
}

func TestNewGenerator_DefaultMediaInfoAnalyze(t *testing.T) {
	gen := NewGenerator(nil, defaultConfig())
	require.NotNil(t, gen)
	assert.NotNil(t, gen.mediaInfoAnalyze)
}

func TestAnalyzeVideo_CancelledContext(t *testing.T) {
	gen := NewGenerator(nil, &Config{IncludeStreamDetails: true})
	gen.mediaInfoAnalyze = func(_ context.Context, _ string) (*mediainfo.VideoInfo, error) {
		t.Fatal("should not invoke analyzer on canceled context")
		return nil, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	info, fi := gen.analyzeVideo(ctx, "/fake/path.mp4")
	assert.Nil(t, info)
	assert.Nil(t, fi)
}
