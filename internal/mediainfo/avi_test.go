package mediainfo

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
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

func buildAVIHdrlContent(t *testing.T) []byte {
	t.Helper()

	// avih chunk
	avihData := makeAVIMainHeader(33333, 0, 100, 1920, 1080)
	result := buildRIFFDataChunk("avih", avihData)

	// strl LIST with video stream
	result = append(result, buildRIFFListChunk("strl", buildVideoStrl(t))...)

	// strl LIST with audio stream
	result = append(result, buildRIFFListChunk("strl", buildAudioStrl(t))...)

	return result
}

func makeAVIMainHeader(microSecPerFrame, flags, totalFrames, width, height uint32) []byte {
	data := make([]byte, 56)
	binary.LittleEndian.PutUint32(data[0:4], microSecPerFrame)
	binary.LittleEndian.PutUint32(data[12:16], flags)
	binary.LittleEndian.PutUint32(data[16:20], totalFrames)
	binary.LittleEndian.PutUint32(data[24:28], 2) // Streams
	binary.LittleEndian.PutUint32(data[32:36], width)
	binary.LittleEndian.PutUint32(data[36:40], height)
	return data
}

func buildVideoStrl(t *testing.T) []byte {
	t.Helper()

	// strh chunk (stream header)
	strhData := make([]byte, 56)
	copy(strhData[0:4], []byte("vids"))
	copy(strhData[4:8], []byte("H264"))
	binary.LittleEndian.PutUint32(strhData[20:24], 1)   // Scale
	binary.LittleEndian.PutUint32(strhData[24:28], 30)  // Rate
	binary.LittleEndian.PutUint32(strhData[32:36], 100) // Length
	result := buildRIFFDataChunk("strh", strhData)

	// strf chunk (BITMAPINFOHEADER)
	strfData := make([]byte, 40)
	binary.LittleEndian.PutUint32(strfData[0:4], 40)
	binary.LittleEndian.PutUint32(strfData[4:8], 1920)
	binary.LittleEndian.PutUint32(strfData[8:12], 1080)
	binary.LittleEndian.PutUint16(strfData[12:14], 1)
	binary.LittleEndian.PutUint16(strfData[14:16], 24)
	copy(strfData[16:20], []byte("H264"))
	result = append(result, buildRIFFDataChunk("strf", strfData)...)

	return result
}

func buildAudioStrl(t *testing.T) []byte {
	t.Helper()

	// strh chunk
	strhData := make([]byte, 56)
	copy(strhData[0:4], []byte("auds"))
	binary.LittleEndian.PutUint32(strhData[20:24], 1)
	binary.LittleEndian.PutUint32(strhData[24:28], 48000)
	result := buildRIFFDataChunk("strh", strhData)

	// strf chunk (WAVEFORMATEX)
	strfData := make([]byte, 18)
	binary.LittleEndian.PutUint16(strfData[0:2], 0x00FF) // AAC
	binary.LittleEndian.PutUint16(strfData[2:4], 2)
	binary.LittleEndian.PutUint32(strfData[4:8], 48000)
	binary.LittleEndian.PutUint32(strfData[8:12], 192000)
	binary.LittleEndian.PutUint16(strfData[12:14], 4)
	binary.LittleEndian.PutUint16(strfData[14:16], 16)
	result = append(result, buildRIFFDataChunk("strf", strfData)...)

	return result
}

func buildRIFFDataChunk(fourCC string, data []byte) []byte {
	var buf []byte
	buf = append(buf, []byte(fourCC)...)
	sizeBytes := make([]byte, 4)
	binary.LittleEndian.PutUint32(sizeBytes, uint32(len(data)))
	buf = append(buf, sizeBytes...)
	buf = append(buf, data...)
	if len(data)%2 != 0 {
		buf = append(buf, 0)
	}
	return buf
}

func buildRIFFListChunk(listType string, content []byte) []byte {
	var buf []byte
	buf = append(buf, []byte("LIST")...)
	sizeBytes := make([]byte, 4)
	binary.LittleEndian.PutUint32(sizeBytes, uint32(len(content)+4))
	buf = append(buf, sizeBytes...)
	buf = append(buf, []byte(listType)...)
	buf = append(buf, content...)
	return buf
}

func TestMiss2_AnalyzeAVI_HdrlWithStrl(t *testing.T) {
	tmpDir := t.TempDir()
	aviPath := filepath.Join(tmpDir, "hdrl.avi")
	f, err := os.Create(aviPath)
	require.NoError(t, err)

	writeBytes(t, f, []byte("RIFF"))
	sizePos, _ := f.Seek(0, 1)
	writeUint32LE(t, f, 0)
	writeBytes(t, f, []byte("AVI "))

	hdrlContent := buildAVIHdrlContent(t)
	writeBytes(t, f, buildRIFFListChunk("hdrl", hdrlContent))

	totalSize, _ := f.Seek(0, 1)
	f.Seek(sizePos, 0)
	writeUint32LE(t, f, uint32(totalSize-8))
	f.Seek(0, 2)

	require.NoError(t, f.Close())

	f, err = os.Open(aviPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	info, err := analyzeAVI(f)
	require.NoError(t, err)
	assert.Equal(t, 1920, info.Width)
}

func TestMiss3_AnalyzeAVI_UnknownTopLevelChunk(t *testing.T) {
	f, err := os.CreateTemp("", "avi_unknown_chunk_*.avi")
	require.NoError(t, err)
	defer os.Remove(f.Name())
	defer f.Close()

	buf := buildAVIBuffer(t, func(w *aviWriter) {
		w.writeRIFFHeader()
		w.writeAvihChunk(40000, 100, 640, 480)
		w.writeUnknownChunk("JUNK", make([]byte, 16))
	})

	_, err = f.Write(*buf)
	require.NoError(t, err)
	_, err = f.Seek(0, 0)
	require.NoError(t, err)

	info, err := analyzeAVI(f)
	require.NoError(t, err)
	assert.Equal(t, 640, info.Width)
}

// --- analyzeAVI: AVI with odd-size chunk (word alignment) ---

type aviWriter struct {
	buf []byte
}

type aviHdrlWriter struct {
	parent *aviWriter
}

type aviStrlWriter struct {
	buf *[]byte
}

func buildAVIBuffer(t *testing.T, build func(w *aviWriter)) *[]byte {
	t.Helper()
	w := &aviWriter{}
	build(w)
	return &w.buf
}

func (w *aviWriter) writeRIFFHeader() {
	// RIFF header + "AVI " form type
	// Size includes everything after the first 8 bytes
	// We'll compute it later; for now, write a placeholder and fix it
	// Actually, for testing, let's just write the header and form type
	// The size field will be wrong but the parser only needs the signature
	data := make([]byte, 4)
	copy(data, "AVI ")
	w.buf = append(w.buf, aviTestRiffChunk("RIFF", data)...)
}

func (w *aviWriter) writeHdrlList(build func(h *aviHdrlWriter)) {
	h := &aviHdrlWriter{parent: w}
	oldBuf := w.buf
	w.buf = nil
	build(h)
	hdrlContent := w.buf
	w.buf = oldBuf

	// Prepend "hdrl" type to content
	listContent := make([]byte, 4)
	copy(listContent, "hdrl")
	listContent = append(listContent, hdrlContent...)
	w.buf = append(w.buf, aviTestRiffChunk("LIST", listContent)...)
}

func (h *aviHdrlWriter) writeAvih(microSecPerFrame, totalFrames, width, height uint32) {
	data := make([]byte, 56) // aviMainHeader is 56 bytes
	binary.LittleEndian.PutUint32(data[0:4], microSecPerFrame)
	binary.LittleEndian.PutUint32(data[16:20], totalFrames)
	binary.LittleEndian.PutUint32(data[32:36], width)
	binary.LittleEndian.PutUint32(data[36:40], height)
	h.parent.buf = append(h.parent.buf, aviTestRiffChunk("avih", data)...)
}

func (h *aviHdrlWriter) writeStrlList(build func(s *aviStrlWriter)) {
	var strlContent []byte
	s := &aviStrlWriter{buf: &strlContent}
	build(s)

	listContent := make([]byte, 4)
	copy(listContent, "strl")
	listContent = append(listContent, strlContent...)
	h.parent.buf = append(h.parent.buf, aviTestRiffChunk("LIST", listContent)...)
}

func (w *aviWriter) writeStrlListDirect(build func(s *aviStrlWriter)) {
	var strlContent []byte
	s := &aviStrlWriter{buf: &strlContent}
	build(s)

	listContent := make([]byte, 4)
	copy(listContent, "strl")
	listContent = append(listContent, strlContent...)
	w.buf = append(w.buf, aviTestRiffChunk("LIST", listContent)...)
}

func (s *aviStrlWriter) writeStreamHeader(streamType, handler string, rate, scale uint32) {
	data := make([]byte, 56) // aviStreamHeader is 56 bytes
	copy(data[0:4], streamType)
	copy(data[4:8], handler)
	binary.LittleEndian.PutUint32(data[20:24], scale)
	binary.LittleEndian.PutUint32(data[24:28], rate)
	*s.buf = append(*s.buf, aviTestRiffChunk("strh", data)...)
}

func (s *aviStrlWriter) writeVideoFormat(width, height int32, compression string) {
	data := make([]byte, 40)                     // BITMAPINFOHEADER is 40 bytes
	binary.LittleEndian.PutUint32(data[0:4], 40) // Size
	binary.LittleEndian.PutUint32(data[4:8], uint32(width))
	binary.LittleEndian.PutUint32(data[8:12], uint32(height))
	binary.LittleEndian.PutUint16(data[12:14], 1)  // Planes
	binary.LittleEndian.PutUint16(data[14:16], 24) // BitCount
	copy(data[16:20], compression)
	*s.buf = append(*s.buf, aviTestRiffChunk("strf", data)...)
}

func (s *aviStrlWriter) writeVideoFormatNegHeight(width, height int32, compression string) {
	data := make([]byte, 40) // BITMAPINFOHEADER
	binary.LittleEndian.PutUint32(data[0:4], 40)
	binary.LittleEndian.PutUint32(data[4:8], uint32(width))
	binary.LittleEndian.PutUint32(data[8:12], uint32(height)) // Negative height
	binary.LittleEndian.PutUint16(data[12:14], 1)
	binary.LittleEndian.PutUint16(data[14:16], 24)
	copy(data[16:20], compression)
	*s.buf = append(*s.buf, aviTestRiffChunk("strf", data)...)
}

func (s *aviStrlWriter) writeAudioFormat(formatTag uint16, channels uint16, samplesPerSec uint32) {
	data := make([]byte, 18) // WAVEFORMATEX
	binary.LittleEndian.PutUint16(data[0:2], formatTag)
	binary.LittleEndian.PutUint16(data[2:4], channels)
	binary.LittleEndian.PutUint32(data[4:8], samplesPerSec)
	binary.LittleEndian.PutUint32(data[8:12], samplesPerSec*2) // AvgBytesPerSec (approx)
	binary.LittleEndian.PutUint16(data[12:14], 2)              // BlockAlign
	binary.LittleEndian.PutUint16(data[14:16], 16)             // BitsPerSample
	*s.buf = append(*s.buf, aviTestRiffChunk("strf", data)...)
}

func (w *aviWriter) writeAvihChunk(microSecPerFrame, totalFrames, width, height uint32) {
	data := make([]byte, 56)
	binary.LittleEndian.PutUint32(data[0:4], microSecPerFrame)
	binary.LittleEndian.PutUint32(data[16:20], totalFrames)
	binary.LittleEndian.PutUint32(data[32:36], width)
	binary.LittleEndian.PutUint32(data[36:40], height)
	w.buf = append(w.buf, aviTestRiffChunk("avih", data)...)
}

func (w *aviWriter) writeUnknownList(listType string) {
	listContent := make([]byte, 4)
	copy(listContent, listType)
	w.buf = append(w.buf, aviTestRiffChunk("LIST", listContent)...)
}

func (w *aviWriter) writeUnknownChunk(fourCC string, data []byte) {
	w.buf = append(w.buf, aviTestRiffChunk(fourCC, data)...)
}

func aviTestRiffChunk(fourCC string, data []byte) []byte {
	buf := make([]byte, 8)
	copy(buf[0:4], fourCC)
	binary.LittleEndian.PutUint32(buf[4:8], uint32(len(data)))
	buf = append(buf, data...)
	return buf
}

func TestMiss4_ParseStrlList_OddSizeUnknownChunkAlignment(t *testing.T) {
	tmpDir := t.TempDir()
	aviPath := tmpDir + "/strl_odd.avi"
	f, err := os.Create(aviPath)
	require.NoError(t, err)

	// strl with odd-size unknown chunk
	writeBytes(t, f, []byte("LIST"))
	strlSize := uint32(4 + 8 + 48 + 8 + 5)
	writeUint32LE(t, f, strlSize)
	writeBytes(t, f, []byte("strl"))

	// strh video
	writeAVIStrhChunk(t, f, "vids", []byte("H264"), 1, 30, 100, 640, 480)

	// Odd-size unknown chunk
	writeBytes(t, f, []byte("JUNK"))
	writeUint32LE(t, f, 5) // Odd size
	writeBytes(t, f, []byte("12345"))
	// Need padding byte for word alignment
	writeByte(t, f, 0)

	require.NoError(t, f.Close())

	f, err = os.Open(aviPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	_, _ = f.Seek(12, 0)

	stream, err := parseStrlList(f, 12, strlSize)
	require.NoError(t, err)
	assert.True(t, stream.isVideo)
}

// --- parseHdrlList: avih inside hdrl (covers lines 243-253) ---

// --- parseHdrlList: non-strl LIST inside hdrl is skipped ---

// --- parseStrlList: audio with odd-size strf chunk alignment ---

func TestParseHdrlList_TruncatedChunkHeaderReturnsError(t *testing.T) {
	var videoFound, audioFound bool
	err := parseHdrlList(bytes.NewReader([]byte("avih")), &VideoInfo{}, 0, 16, &videoFound, &audioFound)
	require.Error(t, err)
	assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Contains(t, err.Error(), "failed to read chunk in hdrl")
}

func TestMiss_AnalyzeAVI_ChunkReadFailure(t *testing.T) {
	tmpDir := t.TempDir()
	aviPath := filepath.Join(tmpDir, "partial.avi")

	f, err := os.Create(aviPath)
	require.NoError(t, err)
	// Write valid RIFF + AVI header, then truncated data
	writeBytes(t, f, []byte("RIFF"))
	writeUint32LE(t, f, 1000)
	writeBytes(t, f, []byte("AVI "))
	// Write partial chunk header (only 6 bytes instead of 8)
	writeBytes(t, f, []byte("LI"))
	_ = f.Close()

	f, err = os.Open(aviPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	_, err = analyzeAVI(f)
	// Should get either EOF or a read error
	require.Error(t, err)
}

// Lines 140-142: analyzeAVI — hdrl LIST, seek to end failure (hard to trigger)
// Lines 146-148: analyzeAVI — strl LIST, parse error
func TestMiss_AnalyzeAVI_StrlListParseError(t *testing.T) {
	tmpDir := t.TempDir()
	aviPath := filepath.Join(tmpDir, "badstrl.avi")

	f, err := os.Create(aviPath)
	require.NoError(t, err)
	writeBytes(t, f, []byte("RIFF"))
	writeUint32LE(t, f, 1000)
	writeBytes(t, f, []byte("AVI "))
	// LIST strl with truncated data
	writeBytes(t, f, []byte("LIST"))
	writeUint32LE(t, f, 8) // small size
	writeBytes(t, f, []byte("strl"))
	// Truncated strh chunk
	writeBytes(t, f, []byte("strh"))
	writeUint32LE(t, f, 48) // expects 48 bytes but we don't provide them
	_ = f.Close()

	f, err = os.Open(aviPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	_, err = analyzeAVI(f)
	require.Error(t, err)
}

// Lines 270-272: parseHdrlList — seek to end of list failure
// This is hard to trigger because f.Seek doesn't fail on regular files
// when seeking past EOF — it just moves the cursor. Let's test what we can.

func TestMiss_ParseStrlList_StrfVideoReadFailure(t *testing.T) {
	tmpDir := t.TempDir()
	aviPath := filepath.Join(tmpDir, "bad_strf_video.avi")

	f, err := os.Create(aviPath)
	require.NoError(t, err)

	// LIST strl with valid strh (vids) but truncated strf
	writeAVILISTHeader(t, f, "strl", 70)
	writeAVIStrhChunk(t, f, "vids", []byte("H264"), 1, 30, 100, 1920, 1080)

	// strf with truncated data (declares 40 bytes but only provides partial)
	writeBytes(t, f, []byte("strf"))
	writeUint32LE(t, f, 40)
	writeUint32LE(t, f, 40)
	writeInt32LE(t, f, 1920)
	// Not enough data for full BITMAPINFOHEADER

	_ = f.Close()

	f, err = os.Open(aviPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	_, _ = f.Seek(12, 0)

	_, err = parseStrlList(f, 12, 70)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "BITMAPINFOHEADER")
}

func TestMiss_ParseStrlList_StrfAudioReadFailure(t *testing.T) {
	tmpDir := t.TempDir()
	aviPath := filepath.Join(tmpDir, "bad_strf_audio.avi")

	f, err := os.Create(aviPath)
	require.NoError(t, err)

	// LIST strl with valid strh (auds) but truncated strf
	writeBytes(t, f, []byte("LIST"))
	writeUint32LE(t, f, 70)
	writeBytes(t, f, []byte("strl"))

	// strh for audio
	writeAVIStrhChunk(t, f, "auds", []byte{0, 0, 0, 0}, 1, 44100, 44100, 0, 0)

	// strf with truncated WAVEFORMATEX
	writeBytes(t, f, []byte("strf"))
	writeUint32LE(t, f, 18)
	writeUint16LE(t, f, 0x0055) // format tag
	writeUint16LE(t, f, 2)      // channels
	// Not enough data for full WAVEFORMATEX

	_ = f.Close()

	f, err = os.Open(aviPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	_, _ = f.Seek(12, 0)

	_, err = parseStrlList(f, 12, 70)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "WAVEFORMATEX")
}
