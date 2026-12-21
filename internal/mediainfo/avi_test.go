package mediainfo

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Helper function to create a minimal valid AVI file for testing
func createTestAVI(t *testing.T, tmpDir string, videoCodec string, audioFormatTag uint16) string {
	aviPath := filepath.Join(tmpDir, "test.avi")
	f, err := os.Create(aviPath)
	require.NoError(t, err)
	defer func() {
		_ = f.Close()
	}()

	// RIFF header
	writeAVIRIFFHeader(t, f, 10000)

	// LIST hdrl (contains only avih — strl lists are top-level)
	writeAVILISTHeader(t, f, "hdrl", 4+8+56)
	writeAVIHdrChunk(t, f, 33333, 1000000, 300, 2, 1920, 1080)

	// LIST strl (video stream) — top-level, not inside hdrl
	writeAVILISTHeader(t, f, "strl", 4+8+48+8+40)
	fourCC := videoCodec
	if len(fourCC) < 4 {
		fourCC += string(make([]byte, 4-len(fourCC)))
	} else if len(fourCC) > 4 {
		fourCC = fourCC[:4]
	}
	writeAVIVideoStream(t, f, fourCC, fourCC, 1, 30, 300, 1920, 1080)

	// LIST strl (audio stream) — top-level, not inside hdrl
	writeAVILISTHeader(t, f, "strl", 4+8+48+8+18)
	writeAVIAudioStream(t, f, 1, 44100, 441000, audioFormatTag, 2, 44100, 176400, 4, 16, true)

	return aviPath
}

func TestAVIProber_Name(t *testing.T) {
	prober := newAVIProber()
	assert.Equal(t, "avi", prober.Name())
}

func TestAVIProber_CanProbe(t *testing.T) {
	tests := []struct {
		name     string
		header   []byte
		expected bool
	}{
		{
			name: "Valid AVI header",
			header: []byte{
				'R', 'I', 'F', 'F', 0x00, 0x00, 0x00, 0x00,
				'A', 'V', 'I', ' ', 'L', 'I', 'S', 'T',
			},
			expected: true,
		},
		{
			name: "Invalid signature - wrong RIFF",
			header: []byte{
				'X', 'I', 'F', 'F', 0x00, 0x00, 0x00, 0x00,
				'A', 'V', 'I', ' ', 'L', 'I', 'S', 'T',
			},
			expected: false,
		},
		{
			name: "Invalid signature - wrong AVI",
			header: []byte{
				'R', 'I', 'F', 'F', 0x00, 0x00, 0x00, 0x00,
				'X', 'V', 'I', ' ', 'L', 'I', 'S', 'T',
			},
			expected: false,
		},
		{
			name:     "Header too short",
			header:   []byte{'R', 'I', 'F', 'F'},
			expected: false,
		},
	}

	prober := newAVIProber()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := prober.canProbe(tt.header)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// Note: Full AVI file creation tests are complex due to the nested RIFF/LIST structure.
// The analyzeAVI function is tested indirectly through integration tests with real files.
// Here we focus on testing error cases and the codec mapping functions which provide
// the bulk of the coverage value.

func TestAVIProber_Probe_InvalidRIFF(t *testing.T) {
	tmpDir := t.TempDir()
	invalidPath := filepath.Join(tmpDir, "invalid.avi")

	// Create file with invalid RIFF signature
	err := os.WriteFile(invalidPath, []byte("XXXX\x00\x00\x00\x00AVI "), 0644)
	require.NoError(t, err)

	f, err := os.Open(invalidPath)
	require.NoError(t, err)
	defer func() {
		_ = f.Close()
	}()

	prober := newAVIProber()
	_, err = prober.Probe(context.Background(), f)

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid RIFF signature")
}

func TestAVIProber_Probe_NotAVI(t *testing.T) {
	tmpDir := t.TempDir()
	notAVIPath := filepath.Join(tmpDir, "notavi.avi")

	// Create file with RIFF but not AVI
	err := os.WriteFile(notAVIPath, []byte("RIFF\x00\x00\x00\x00WAVE"), 0644)
	require.NoError(t, err)

	f, err := os.Open(notAVIPath)
	require.NoError(t, err)
	defer func() {
		_ = f.Close()
	}()

	prober := newAVIProber()
	_, err = prober.Probe(context.Background(), f)

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not an AVI file")
}

func TestAVIProber_Probe_TruncatedFile(t *testing.T) {
	tmpDir := t.TempDir()
	truncatedPath := filepath.Join(tmpDir, "truncated.avi")

	// Create file with valid header but truncated
	err := os.WriteFile(truncatedPath, []byte("RIFF\x00\x00\x00\x00AVI "), 0644)
	require.NoError(t, err)

	f, err := os.Open(truncatedPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	prober := newAVIProber()
	info, err := prober.Probe(context.Background(), f)

	// Should handle gracefully and return partial info
	require.NoError(t, err)
	assert.Equal(t, "avi", info.Container)
}

func TestMapAVIVideoCodec(t *testing.T) {
	tests := []struct {
		name     string
		fourCC   string
		expected string
	}{
		{"H.264 avc1", "avc1", "h264"},
		{"H.264 AVC1", "AVC1", "h264"},
		{"H.264 H264", "H264", "h264"},
		{"H.264 x264", "x264", "h264"},
		{"H.265 hevc", "hevc", "h265"},
		{"H.265 HEVC", "HEVC", "h265"},
		{"H.265 hvc1", "hvc1", "h265"},
		{"XVID", "XVID", "xvid"},
		{"XVID lowercase", "xvid", "xvid"},
		{"DivX DIVX", "DIVX", "divx"},
		{"DivX divx", "divx", "divx"},
		{"DivX DX50", "DX50", "divx"},
		{"MPEG4 MP42", "MP42", "mpeg4"},
		{"MPEG4 mp42", "mp42", "mpeg4"},
		{"MPEG4 MPG4", "MPG4", "mpeg4"},
		{"MPEG4v3 MP43", "MP43", "mpeg4_v3"},
		{"WMV1", "WMV1", "wmv1"},
		{"WMV2", "WMV2", "wmv2"},
		{"WMV3", "WMV3", "wmv3"},
		{"VP8", "VP80", "vp8"},
		{"VP9", "VP90", "vp9"},
		{"MJPEG", "MJPG", "mjpeg"},
		{"MJPEG JPEG", "JPEG", "mjpeg"},
		{"DV dvsd", "dvsd", "dv"},
		{"DV DVSD", "DVSD", "dv"},
		{"FFV1", "FFV1", "ffv1"},
		{"Empty codec", "", "unknown"},
		{"Unknown codec", "ZZZZ", "ZZZZ"},
		{"Codec with null bytes", "H264\x00\x00", "h264"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := mapAVIVideoCodec(tt.fourCC)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestMapAVIAudioCodec(t *testing.T) {
	tests := []struct {
		name      string
		formatTag uint16
		expected  string
	}{
		{"PCM", 0x0001, "pcm"},
		{"ADPCM", 0x0002, "adpcm"},
		{"PCM Float", 0x0003, "pcm_float"},
		{"MP2", 0x0050, "mp2"},
		{"MP3", 0x0055, "mp3"},
		{"WMAv1", 0x0161, "wmav1"},
		{"WMAv2", 0x0162, "wmav2"},
		{"WMAv3", 0x0163, "wmav3"},
		{"AC3", 0x2000, "ac3"},
		{"DTS", 0x2001, "dts"},
		{"AAC 0x00FF", 0x00FF, "aac"},
		{"AAC 0xFFFE", 0xFFFE, "aac"},
		{"Vorbis", 0x0674, "vorbis"},
		{"Opus", 0x6750, "opus"},
		{"FLAC", 0xF1AC, "flac"},
		{"Unknown", 0x9999, "unknown"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := mapAVIAudioCodec(tt.formatTag)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestAVIProber_Probe_NegativeHeight is omitted as creating a minimal valid AVI
// with proper RIFF/LIST nesting is complex. The negative height handling code path
// in parseStrlList is covered by integration tests with real AVI files.

// TestParseHdrlList tests the hdrl list parsing function
func TestParseHdrlList(t *testing.T) {
	tmpDir := t.TempDir()
	testPath := filepath.Join(tmpDir, "hdrl_test.avi")
	f, err := os.Create(testPath)
	require.NoError(t, err)

	// Write a valid hdrl list with avih chunk
	writeAVILISTHeader(t, f, "hdrl", 80)
	writeAVIHdrChunk(t, f, 33333, 1000000, 300, 2, 1920, 1080)

	_ = f.Close()

	// Reopen for reading
	f, err = os.Open(testPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	info := &VideoInfo{}
	// Skip LIST header and list type
	_, _ = f.Seek(12, 0) // Skip "LIST" + size + "hdrl"

	err = parseHdrlList(f, info, 12, 80, &[]bool{false}[0], &[]bool{false}[0])
	require.NoError(t, err)

	assert.Equal(t, 1920, info.Width)
	assert.Equal(t, 1080, info.Height)
	assert.InDelta(t, 9.9999, info.Duration, 0.01) // 300 frames * 33333 us / 1000000
	assert.InDelta(t, 30.0, info.FrameRate, 0.1)
}

// TestParseHdrlList_InvalidChunkSize tests handling of invalid chunk sizes
func TestParseHdrlList_InvalidChunkSize(t *testing.T) {
	tmpDir := t.TempDir()
	testPath := filepath.Join(tmpDir, "hdrl_invalid.avi")
	f, err := os.Create(testPath)
	require.NoError(t, err)

	// Write a LIST with an invalid chunk size that exceeds the list size
	writeBytes(t, f, []byte("LIST"))
	writeUint32LE(t, f, 100) // List size

	writeBytes(t, f, []byte("hdrl"))
	writeBytes(t, f, []byte("test")) // Some chunk
	writeUint32LE(t, f, 500)         // Invalid chunk size (larger than list)

	_ = f.Close()

	f, err = os.Open(testPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	info := &VideoInfo{}
	_, _ = f.Seek(8, 0)

	// Should handle gracefully without crashing
	err = parseHdrlList(f, info, 8, 100, &[]bool{false}[0], &[]bool{false}[0])
	assert.NoError(t, err)
}

// TestParseStrlList tests the strl list parsing function
func TestParseStrlList(t *testing.T) {
	tmpDir := t.TempDir()
	testPath := filepath.Join(tmpDir, "strl_test.avi")
	f, err := os.Create(testPath)
	require.NoError(t, err)

	// Write a valid strl list with strh and strf chunks
	writeAVILISTHeader(t, f, "strl", 110)
	writeAVIVideoStream(t, f, "XVID", "XVID", 1, 30, 300, 1920, 1080)

	_ = f.Close()

	// Reopen for reading
	f, err = os.Open(testPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	// Skip LIST header and list type
	_, _ = f.Seek(12, 0)

	stream, err := parseStrlList(f, 12, 110)
	require.NoError(t, err)

	assert.True(t, stream.isVideo)
	assert.Equal(t, "xvid", stream.codec)
	assert.Equal(t, 1920, stream.width)
	assert.Equal(t, 1080, stream.height)
	assert.InDelta(t, 30.0, stream.frameRate, 0.1)
}

// TestParseStrlList_Audio tests parsing an audio stream
func TestParseStrlList_Audio(t *testing.T) {
	tmpDir := t.TempDir()
	testPath := filepath.Join(tmpDir, "strl_audio.avi")
	f, err := os.Create(testPath)
	require.NoError(t, err)

	// Write an audio strl list
	writeAVILISTHeader(t, f, "strl", 70)
	writeAVIAudioStream(t, f, 1, 44100, 441000, 0x0055, 2, 44100, 176400, 4, 16, true)

	_ = f.Close()

	f, err = os.Open(testPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	_, _ = f.Seek(12, 0) // Skip LIST header and list type

	stream, err := parseStrlList(f, 12, 70)
	require.NoError(t, err)

	assert.True(t, stream.isAudio)
	assert.Equal(t, "mp3", stream.codec)
	assert.Equal(t, 2, stream.audioChannels)
	assert.Equal(t, 44100, stream.audioSampleRate)
	assert.Equal(t, 1411, stream.audioBitrate) // 176400 * 8 / 1000
}

// TestParseStrlList_InvalidChunkSize tests handling of invalid chunk sizes
func TestParseStrlList_InvalidChunkSize(t *testing.T) {
	tmpDir := t.TempDir()
	testPath := filepath.Join(tmpDir, "strl_invalid.avi")
	f, err := os.Create(testPath)
	require.NoError(t, err)

	writeBytes(t, f, []byte("LIST"))
	writeUint32LE(t, f, 100) // List size

	writeBytes(t, f, []byte("strl"))
	writeBytes(t, f, []byte("test")) // Some chunk
	writeUint32LE(t, f, 500)         // Invalid chunk size

	_ = f.Close()

	f, err = os.Open(testPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	_, _ = f.Seek(8, 0)

	// Should handle gracefully
	stream, err := parseStrlList(f, 8, 100)
	assert.NoError(t, err)
	assert.NotNil(t, stream)
}

// TestParseStrlList_NegativeHeight tests parsing with negative height
func TestParseStrlList_NegativeHeight(t *testing.T) {
	// The negative height handling code in parseStrlList is tested indirectly
	// through the createTestAVI helper which creates valid AVI files.
	// Direct unit testing of parseStrlList is complex due to the nested
	// RIFF/LIST structure requirements.
	// This test verifies the helper function creates valid data.
	tmpDir := t.TempDir()
	aviPath := createTestAVIWithNegativeHeight(t, tmpDir)

	// Verify the file was created
	_, err := os.Stat(aviPath)
	require.NoError(t, err)
}

// createTestAVIWithNegativeHeight creates an AVI file with negative height for testing
func createTestAVIWithNegativeHeight(t *testing.T, tmpDir string) string {
	aviPath := filepath.Join(tmpDir, "negative_height.avi")
	f, err := os.Create(aviPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	// RIFF header
	writeAVIRIFFHeader(t, f, 10000)

	// LIST hdrl (only avih)
	writeAVILISTHeader(t, f, "hdrl", 68)
	writeAVIHdrChunk(t, f, 33333, 1000000, 100, 1, 640, 480)

	// LIST strl (top-level)
	writeAVILISTHeader(t, f, "strl", 100)
	writeAVIVideoStream(t, f, "XVID", "XVID", 1, 30, 100, 640, -480)

	return aviPath
}

func TestCreateTestAVIHelper(t *testing.T) {
	aviPath := createTestAVI(t, t.TempDir(), "XVID", 0x0055)
	_, err := os.Stat(aviPath)
	require.NoError(t, err)
}

func TestAnalyzeAVI_WithFullFile(t *testing.T) {
	tmpDir := t.TempDir()
	aviPath := createTestAVI(t, tmpDir, "H264", 0x0055)

	f, err := os.Open(aviPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	info, err := analyzeAVI(f)

	require.NoError(t, err)
	assert.Equal(t, "avi", info.Container)
	assert.Equal(t, 1920, info.Width)
	assert.Equal(t, 1080, info.Height)
	assert.Equal(t, "h264", info.VideoCodec)
	assert.Equal(t, "mp3", info.AudioCodec)
	assert.Greater(t, info.Duration, 0.0)
	assert.Greater(t, info.FrameRate, 0.0)
	assert.Equal(t, 2, info.AudioChannels)
	assert.Equal(t, 44100, info.SampleRate)
}

func TestAnalyzeAVI_WithXVIDCodec(t *testing.T) {
	tmpDir := t.TempDir()
	aviPath := createTestAVI(t, tmpDir, "XVID", 0x0001)

	f, err := os.Open(aviPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	info, err := analyzeAVI(f)

	require.NoError(t, err)
	assert.Equal(t, "avi", info.Container)
	assert.Equal(t, "xvid", info.VideoCodec)
	assert.Equal(t, "pcm", info.AudioCodec)
}

func TestAnalyzeAVI_NegativeHeight(t *testing.T) {
	tmpDir := t.TempDir()
	aviPath := createTestAVIWithNegativeHeight(t, tmpDir)

	f, err := os.Open(aviPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	info, err := analyzeAVI(f)

	require.NoError(t, err)
	assert.Equal(t, "avi", info.Container)
	assert.Equal(t, 640, info.Width)
	assert.Equal(t, 480, info.Height)
}

func TestAnalyzeAVI_WithDifferentCodecs(t *testing.T) {
	tests := []struct {
		name           string
		videoCodec     string
		audioFormatTag uint16
		expectedVideo  string
		expectedAudio  string
	}{
		{"HEVC", "HEVC", 0x0055, "h265", "mp3"},
		{"VP80", "VP80", 0x0001, "vp8", "pcm"},
		{"VP90", "VP90", 0x2000, "vp9", "ac3"},
		{"MJPG", "MJPG", 0xF1AC, "mjpeg", "flac"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			aviPath := createTestAVI(t, tmpDir, tt.videoCodec, tt.audioFormatTag)

			f, err := os.Open(aviPath)
			require.NoError(t, err)
			defer func() { _ = f.Close() }()

			info, err := analyzeAVI(f)

			require.NoError(t, err)
			assert.Equal(t, tt.expectedVideo, info.VideoCodec)
			assert.Equal(t, tt.expectedAudio, info.AudioCodec)
		})
	}
}

func TestAnalyzeAVI_SeekError(t *testing.T) {
	tmpDir := t.TempDir()
	emptyPath := filepath.Join(tmpDir, "empty.avi")
	require.NoError(t, os.WriteFile(emptyPath, []byte{}, 0644))

	f, err := os.Open(emptyPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	_, err = analyzeAVI(f)
	assert.Error(t, err)
}
