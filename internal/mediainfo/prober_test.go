package mediainfo

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProberRegistry_AndDetection(t *testing.T) {
	registry := newProberRegistry(defaultMediaInfoConfig())
	for _, tc := range []struct {
		name   string
		header []byte
		want   string
	}{
		{"MP4", []byte{0, 0, 0, 0x20, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0, 0, 0, 0}, "mp4"},
		{"MKV", []byte{0x1A, 0x45, 0xDF, 0xA3, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, "mkv"},
		{"MOV", []byte{0, 0, 0, 0x20, 'f', 't', 'y', 'p', 'q', 't', ' ', ' ', 0, 0, 0, 0}, "mov"},
		{"AVI", []byte{'R', 'I', 'F', 'F', 0, 0, 0, 0, 'A', 'V', 'I', ' ', 0, 0, 0, 0}, "avi"},
		{"Unknown", make([]byte, 16), ""},
	} {
		p := registry.findProber(tc.header)
		if tc.want == "" {
			assert.Nil(t, p, tc.name)
		} else {
			require.NotNil(t, p, tc.name)
			assert.Equal(t, tc.want, p.Name(), tc.name)
		}
		wantDet := tc.want
		if wantDet == "" {
			wantDet = "unknown"
		} else if wantDet == "mov" {
			wantDet = "mp4"
		}
		assert.Equal(t, wantDet, detectContainer(tc.header), tc.name)
	}

	mp4p := newMP4Prober()
	assert.True(t, mp4p.canProbe([]byte{0, 0, 0, 0x20, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}))
	assert.True(t, mp4p.canProbe([]byte{0, 0, 0, 0x20, 'f', 't', 'y', 'p'}))
	assert.False(t, mp4p.canProbe([]byte{0, 0, 0, 0x20, 'f', 't', 'y'}))
	assert.False(t, mp4p.canProbe([]byte{0, 0, 0, 0x20, 'x', 'x', 'x', 'x'}))

	movp := newMOVProber()
	for _, brand := range []string{"qt  ", "M4V ", "M4A ", "M4B ", "F4V "} {
		assert.True(t, movp.canProbe(append([]byte{0, 0, 0, 0x20, 'f', 't', 'y', 'p'}, brand...)), brand)
	}
	assert.False(t, movp.canProbe([]byte{0, 0, 0, 0x20, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}))
	assert.False(t, movp.canProbe([]byte{0, 0, 0, 0x20, 'x', 'x', 'x', 'x', 'q', 't', ' ', ' '}))
	assert.False(t, movp.canProbe([]byte{0, 0, 0, 0x20, 'f', 't', 'y', 'p', 'q', 't'}))

	for _, tc := range []struct {
		h    int
		want string
	}{{2160, "4K"}, {1080, "1080p"}, {720, "720p"}, {480, "480p"}, {360, "SD"}} {
		assert.Equal(t, tc.want, (&VideoInfo{Height: tc.h}).GetResolution())
	}

	_, err := registry.probeWithFallback(context.Background(), openTempFile(t, "unknown.bin", []byte("UNKNOWN_FORMAT_HEADER_DATA")))
	assert.ErrorContains(t, err, "unsupported container format")

	r := &parserSeekFailure{bytes.NewReader(make([]byte, 16)), func(int64, int) bool { return true }}
	info, err := newProberRegistry(&mediaInfoConfig{}).probeWithFallback(context.Background(), r)
	require.Nil(t, info)
	require.ErrorIs(t, err, errParserSeek)
	require.EqualError(t, err, "failed to reset file pointer: injected parser seek failure")
}

func TestAnalyze_GuardsAndConfig(t *testing.T) {
	info, err := Analyze(nil, "nonexistent.mp4") //nolint:staticcheck
	require.Nil(t, info)
	require.EqualError(t, err, "context cannot be nil")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	info, err = Analyze(ctx, "nonexistent.mp4")
	require.Nil(t, info)
	require.ErrorIs(t, err, context.Canceled)
	require.EqualError(t, err, "media analysis canceled before opening file: context canceled")

	_, err = analyzeWithConfig(context.Background(), "/nonexistent/file.mp4", defaultMediaInfoConfig())
	assert.Error(t, err)
	_, err = analyzeWithConfig(context.Background(), writeTempFile(t, "tiny.mp4", []byte("tiny")), defaultMediaInfoConfig())
	assert.Error(t, err)
	_, _ = analyzeWithConfig(context.Background(), writeTempFile(t, "d.mkv", []byte{0x1A, 0x45, 0xDF, 0xA3, 1, 0, 0, 0, 0, 0, 0, 0x1F, 0x42, 0x86, 0x81, 1}), nil)
	_, err = analyzeWithConfig(context.Background(), writeTempFile(t, "u.bin", bytes.Repeat([]byte{0xDE}, 32)), &mediaInfoConfig{CLIEnabled: true, CLIPath: "/nonexistent/mediainfo_binary", CLITimeout: 5})
	assert.Error(t, err)
}

func TestCLIProber_AndHelpers(t *testing.T) {
	assert.Equal(t, "mediainfo-cli", newCLIProber(nil).Name())
	assert.True(t, newCLIProber(&mediaInfoConfig{CLIEnabled: true}).canProbe([]byte{0, 1, 2}))
	assert.False(t, newCLIProber(&mediaInfoConfig{CLIEnabled: false}).canProbe([]byte{0, 1, 2}))

	_, err := newCLIProber(&mediaInfoConfig{CLIEnabled: false, CLIPath: "mediainfo", CLITimeout: 30}).Probe(context.Background(), openTempFile(t, "test.mp4", []byte("dummy")))
	assert.ErrorContains(t, err, "disabled")
	_, err = newCLIProber(&mediaInfoConfig{CLIEnabled: true, CLIPath: "mediainfo", CLITimeout: 5}).Probe(context.Background(), &namelessFileReader{})
	assert.ErrorContains(t, err, "does not expose Name")
	_, err = newCLIProber(&mediaInfoConfig{CLIEnabled: true, CLIPath: "echo", CLITimeout: 30}).Probe(context.Background(), openTempFile(t, "t2.mp4", []byte("dummy content")))
	assert.Error(t, err)

	if runtime.GOOS != "windows" {
		script := filepath.Join(t.TempDir(), "slow.sh")
		require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\nexec sleep 10"), 0o755))
		_, err = newCLIProber(&mediaInfoConfig{CLIEnabled: true, CLIPath: script, CLITimeout: 1}).Probe(context.Background(), openTempFile(t, "t3.mp4", []byte("dummy")))
		assert.ErrorContains(t, err, "timed out")
	}

	jsonData := `{"media":{"track":[
		{"@type":"General","Format":"MPEG-4","Duration":"120000.000","OverallBitRate":"5000000"},
		{"@type":"Video","Format":"AVC","Width":"1920","Height":"1080","FrameRate":"29.970","Format_Profile":"High"},
		{"@type":"Audio","Format":"AAC","Channels":"2","SamplingRate":"48000"}
	]}}`
	info, err := parseMediaInfoJSON([]byte(jsonData))
	require.NoError(t, err)
	assert.Equal(t, "mpeg-4", info.Container)
	assert.InDelta(t, 120.0, info.Duration, 0.1)
	assert.Equal(t, 5000, info.Bitrate)
	assert.Equal(t, "h264", info.VideoCodec)
	assert.Equal(t, 1920, info.Width)
	assert.Equal(t, 1080, info.Height)
	assert.InDelta(t, 29.970, info.FrameRate, 0.001)
	assert.Equal(t, "aac", info.AudioCodec)
	assert.Equal(t, 2, info.AudioChannels)
	assert.Equal(t, 48000, info.SampleRate)

	for _, tc := range []struct {
		in      string
		want    int
		wantErr bool
	}{
		{"1920", 1920, false}, {"1 920", 1920, false}, {"1920 pixels", 1920, false},
		{"48000 Hz", 48000, false}, {"1920.000", 1920, false}, {"48 000.500", 48000, false},
		{"-10", -10, false}, {"invalid", 0, true}, {"", 0, true},
	} {
		got, err := parseInt(tc.in)
		if tc.wantErr {
			assert.Error(t, err, tc.in)
		} else {
			require.NoError(t, err, tc.in)
			assert.Equal(t, tc.want, got, tc.in)
		}
	}

	for _, tc := range []struct{ in, want string }{
		{"AVC", "h264"}, {"avc", "h264"}, {"AVC_High", "h264"}, {"HEVC", "h265"}, {"hevc", "h265"},
		{"HEVC_Main", "h265"}, {"MPEG-4 Visual", "mpeg4"}, {"MPEG Video", "mpeg"},
		{"Screen Video 2", "screen_video_2"}, {"MPEG-4/ISO", "mpeg-4_iso"}, {"vp9", "vp9"}, {"VP9", "vp9"},
	} {
		assert.Equal(t, tc.want, normalizeCodecName(tc.in), tc.in)
	}

	mock := &mockExecRunner{outputFn: func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("command not found") }}
	_, err = mock.output(context.Background(), "nonexistent")
	assert.EqualError(t, err, "command not found")
}
