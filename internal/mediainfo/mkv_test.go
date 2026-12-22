package mediainfo

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMKVProber_Probe_SmallFile tests that small file is handled gracefully
func TestMKVProber_Probe_SmallFile(t *testing.T) {
	tmpDir := t.TempDir()
	smallPath := filepath.Join(tmpDir, "small.mkv")

	// Create file with MKV magic but too small for valid EBML structure
	// This will fail during EBML parsing
	err := os.WriteFile(smallPath, []byte{0x1A, 0x45, 0xDF, 0xA3}, 0644)
	require.NoError(t, err)

	f, err := os.Open(smallPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	prober := newMKVProber()
	_, err = prober.Probe(context.Background(), f)

	// Small files with valid MKV magic may still fail during parsing
	// This is acceptable behavior
	assert.Error(t, err)
}

// TestMapMKVVideoCodec_Extended tests extended codec mappings
func TestMapMKVVideoCodec_Extended(t *testing.T) {
	tests := []struct {
		name     string
		codecID  string
		expected string
	}{
		{"H.264 uppercase", "V_MPEG4/ISO/AVC", "h264"},
		{"H.264 mixed case", "V_Mpeg4/iso/avc", "h264"},
		{"H.264 lowercase with slashes", "v_mpeg4/iso/avc", "h264"},
		{"H.265 uppercase", "V_MPEGH/ISO/HEVC", "hevc"},
		{"VP9 codec", "V_VP9", "vp9"},
		{"VP8 codec", "V_VP8", "vp8"},
		{"AV1 codec", "V_AV1", "av1"},
		{"MPEG4 codec", "V_MPEG4/ISO/ASP", "mpeg4"},
		{"Theora codec", "V_THEORA", "theora"},
		{"Unrecognized with V prefix", "V_CUSTOM", "CUSTOM"},
		{"Unrecognized without V prefix", "CUSTOM", "CUSTOM"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := mapMKVVideoCodec(tt.codecID)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestMapMKVAudioCodec_Extended tests extended codec mappings
func TestMapMKVAudioCodec_Extended(t *testing.T) {
	tests := []struct {
		name     string
		codecID  string
		expected string
	}{
		{"AAC codec", "A_AAC", "aac"},
		{"MP3 codec", "A_MPEG/L3", "mp3"},
		{"AC3 codec", "A_AC3", "ac3"},
		{"E-AC-3 codec", "A_E-AC-3", "eac3"},
		{"DTS codec", "A_DTS", "dts"},
		{"Opus codec", "A_OPUS", "opus"},
		{"Vorbis codec", "A_VORBIS", "vorbis"},
		{"FLAC codec", "A_FLAC", "flac"},
		{"PCM codec", "A_PCM/INT/LIT", "pcm"},
		{"Unrecognized with A prefix", "A_CUSTOM", "CUSTOM"},
		{"Unrecognized without A prefix", "CUSTOM", "CUSTOM"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := mapMKVAudioCodec(tt.codecID)
			assert.Equal(t, tt.expected, result)
		})
	}
}

type mkvWriter struct {
	buf []byte
}

type mkvSegmentWriter struct {
	parent *mkvWriter
}

type mkvTracksWriter struct {
	parent *mkvSegmentWriter
}

func (w *mkvWriter) writeEBMLHeader() {
	// EBML header element ID: 0x1A45DFA3
	// Minimal EBML header with EBMLVersion=1 and EBMLReadVersion=1
	headerData := []byte{}
	headerData = append(headerData, mkvTestEBMLElement(0x4286, uintData(1))...) // EBMLVersion
	headerData = append(headerData, mkvTestEBMLElement(0x42F7, uintData(1))...) // EBMLReadVersion
	w.buf = append(w.buf, mkvTestEBMLElement(0x1A45DFA3, headerData)...)
}

func (w *mkvWriter) writeSegment(build func(seg *mkvSegmentWriter)) {
	// We don't know the segment size upfront, so we build it first then wrap
	seg := &mkvSegmentWriter{parent: w}
	// Build segment content into a temp buffer
	oldBuf := w.buf
	w.buf = nil
	build(seg)
	segContent := w.buf
	w.buf = oldBuf
	w.buf = append(w.buf, mkvTestEBMLElement(0x18538067, segContent)...)
}

func (seg *mkvSegmentWriter) writeInfo(timecodeScale uint64, duration float64) {
	infoData := []byte{}
	infoData = append(infoData, mkvTestEBMLElement(0x2AD7B1, uintData(timecodeScale))...) // TimecodeScale
	infoData = append(infoData, mkvTestEBMLElement(0x4489, floatData(duration))...)       // Duration
	seg.parent.buf = append(seg.parent.buf, mkvTestEBMLElement(0x1549A966, infoData)...)
}

func (seg *mkvSegmentWriter) writeTracks(build func(tr *mkvTracksWriter)) {
	tr := &mkvTracksWriter{parent: seg}
	oldBuf := seg.parent.buf
	seg.parent.buf = nil
	build(tr)
	tracksContent := seg.parent.buf
	seg.parent.buf = oldBuf
	seg.parent.buf = append(seg.parent.buf, mkvTestEBMLElement(0x1654AE6B, tracksContent)...)
}

func (tr *mkvTracksWriter) writeVideoTrack(trackNum uint64, codecID string, width, height uint64) {
	videoData := []byte{}
	videoData = append(videoData, mkvTestEBMLElement(0xB0, uintData(width))...)  // PixelWidth
	videoData = append(videoData, mkvTestEBMLElement(0xBA, uintData(height))...) // PixelHeight

	entryData := []byte{}
	entryData = append(entryData, mkvTestEBMLElement(0xD7, uintData(trackNum))...)  // TrackNumber
	entryData = append(entryData, mkvTestEBMLElement(0x83, uintData(1))...)         // TrackType = Video
	entryData = append(entryData, mkvTestEBMLElement(0x86, stringData(codecID))...) // CodecID
	entryData = append(entryData, mkvTestEBMLElement(0xE0, videoData)...)           // Video

	tr.parent.parent.buf = append(tr.parent.parent.buf, mkvTestEBMLElement(0xAE, entryData)...)
}

func (tr *mkvTracksWriter) writeAudioTrack(trackNum uint64, codecID string, samplingFreq float64, channels uint64) {
	audioData := []byte{}
	audioData = append(audioData, mkvTestEBMLElement(0xB5, floatData(samplingFreq))...) // SamplingFrequency
	audioData = append(audioData, mkvTestEBMLElement(0x9F, uintData(channels))...)      // Channels

	entryData := []byte{}
	entryData = append(entryData, mkvTestEBMLElement(0xD7, uintData(trackNum))...)  // TrackNumber
	entryData = append(entryData, mkvTestEBMLElement(0x83, uintData(2))...)         // TrackType = Audio
	entryData = append(entryData, mkvTestEBMLElement(0x86, stringData(codecID))...) // CodecID
	entryData = append(entryData, mkvTestEBMLElement(0xE1, audioData)...)           // Audio

	tr.parent.parent.buf = append(tr.parent.parent.buf, mkvTestEBMLElement(0xAE, entryData)...)
}

func (seg *mkvSegmentWriter) writeCluster(timestamp uint64) {
	clusterData := mkvTestEBMLElement(0xE7, uintData(timestamp)) // Timecode
	seg.parent.buf = append(seg.parent.buf, mkvTestEBMLElement(0x1F43B675, clusterData)...)
}

func (seg *mkvSegmentWriter) writeCues() {
	seg.parent.buf = append(seg.parent.buf, mkvTestEBMLElement(0x1C53BB6B, []byte{})...)
}

func (seg *mkvSegmentWriter) writeUnknownElement(id uint32, data []byte) {
	seg.parent.buf = append(seg.parent.buf, mkvTestEBMLElement(id, data)...)
}

// ebmlElement creates an EBML element with ID, size, and data
func mkvTestEBMLElement(id uint32, data []byte) []byte {
	buf := writeEBMLID(id)
	buf = append(buf, writeEBMLSize(uint64(len(data)))...)
	buf = append(buf, data...)
	return buf
}

func writeEBMLID(id uint32) []byte {
	if id < 0x100 {
		return []byte{byte(id)}
	} else if id < 0x10000 {
		return []byte{byte(id >> 8), byte(id)}
	} else if id < 0x1000000 {
		return []byte{byte(id >> 16), byte(id >> 8), byte(id)}
	}
	return []byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id)}
}

func writeEBMLSize(size uint64) []byte {
	if size < 0x7F {
		return []byte{byte(size) | 0x80}
	} else if size < 0x3FFF {
		return []byte{byte(size>>8) | 0x40, byte(size)}
	} else if size < 0x1FFFFF {
		return []byte{byte(size>>16) | 0x20, byte(size >> 8), byte(size)}
	} else if size < 0x0FFFFFFF {
		return []byte{byte(size>>24) | 0x10, byte(size >> 16), byte(size >> 8), byte(size)}
	}
	// 8-byte size
	return []byte{0x01, byte(size >> 56), byte(size >> 48), byte(size >> 40), byte(size >> 32),
		byte(size >> 24), byte(size >> 16), byte(size >> 8), byte(size)}
}

func uintData(v uint64) []byte {
	return encodeEBMLUintMin(v)
}

func floatData(v float64) []byte {
	return encodeEBMLFloat64(v)
}

func stringData(s string) []byte {
	return []byte(s)
}

func TestParseUint_EmptyData(t *testing.T) {
	assert.Equal(t, uint64(0), parseUint(nil))
	assert.Equal(t, uint64(0), parseUint([]byte{}))
}

func writeEBMLUint(id uint32, val uint64) []byte {
	return writeEBMLElement(id, encodeEBMLUint(val))
}

func writeEBMLFloat(id uint32, val float64) []byte {
	return writeEBMLElement(id, encodeEBMLFloat64(val))
}

func writeEBMLString(id uint32, val string) []byte {
	return writeEBMLElement(id, []byte(val))
}

func writeEBMLElement(id uint32, data []byte) []byte {
	var buf bytes.Buffer
	buf.Write(encodeEBMLID(id))
	buf.Write(encodeEBMLSize(uint64(len(data))))
	buf.Write(data)
	return buf.Bytes()
}

func encodeEBMLID(id uint32) []byte {
	switch {
	case id>>24 != 0:
		return []byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id)}
	case id>>16 != 0:
		leading := byte(id >> 16)
		if leading&0x20 != 0 {
			return []byte{leading, byte(id >> 8), byte(id)}
		}
		panic(fmt.Sprintf("invalid 3-byte EBML element ID: 0x%X", id))
	case id>>8 != 0:
		leading := byte(id >> 8)
		if leading&0x40 != 0 {
			return []byte{leading, byte(id)}
		}
		panic(fmt.Sprintf("invalid 2-byte EBML element ID: 0x%X", id))
	default:
		leading := byte(id)
		if leading&0x80 != 0 {
			return []byte{leading}
		}
		panic(fmt.Sprintf("invalid 1-byte EBML element ID: 0x%X", id))
	}
}

func encodeEBMLSize(size uint64) []byte {
	switch {
	case size < 0x80:
		return []byte{byte(size) | 0x80}
	case size < 0x4000:
		return []byte{byte(size>>8) | 0x40, byte(size)}
	case size < 0x200000:
		return []byte{byte(size>>16) | 0x20, byte(size >> 8), byte(size)}
	default:
		return []byte{byte(size>>24) | 0x10, byte(size >> 16), byte(size >> 8), byte(size)}
	}
}

func encodeEBMLUint(val uint64) []byte {
	return encodeEBMLUintMin(val)
}

func TestParseSegmentInfo_Empty(t *testing.T) {
	info := &VideoInfo{}
	er := newEBMLReader(bytes.NewReader(nil))
	parseSegmentInfo(er, 0, info)
	assert.Equal(t, 0.0, info.Duration)
}

func TestParseTracks_Empty(t *testing.T) {
	info := &VideoInfo{}
	er := newEBMLReader(bytes.NewReader(nil))
	parseTracks(er, 0, info)
	assert.Equal(t, "", info.VideoCodec)
	assert.Equal(t, "", info.AudioCodec)
}

func TestParseVideoElement_Empty(t *testing.T) {
	var pw, ph uint64
	er := newEBMLReader(bytes.NewReader(nil))
	parseVideoElement(er, 0, &pw, &ph)
	assert.Equal(t, uint64(0), pw)
	assert.Equal(t, uint64(0), ph)
}

func TestParseAudioElement_DefaultChannels(t *testing.T) {
	var trackEntry bytes.Buffer
	trackEntry.Write(writeEBMLUint(0xD7, 2))
	trackEntry.Write(writeEBMLUint(0x83, 2))
	trackEntry.Write(writeEBMLString(0x86, "A_AAC"))

	var audio bytes.Buffer
	audio.Write(writeEBMLFloat(0xB5, 48000.0))
	trackEntry.Write(writeEBMLElement(0xE1, audio.Bytes()))

	var data bytes.Buffer
	data.Write(writeEBMLElement(0xAE, trackEntry.Bytes()))

	info := &VideoInfo{}
	er := newEBMLReader(bytes.NewReader(data.Bytes()))
	parseTracks(er, int64(data.Len()), info)

	assert.Equal(t, 2, info.AudioChannels) // default
}

func TestParseAudioElement_Empty(t *testing.T) {
	var sf float64
	var ch uint64
	er := newEBMLReader(bytes.NewReader(nil))
	parseAudioElement(er, 0, &sf, &ch)
	assert.Equal(t, 0.0, sf)
	assert.Equal(t, uint64(0), ch)
}

func TestAnalyzeMKV_Synthetic(t *testing.T) {
	var ebmlHeader bytes.Buffer
	ebmlHeader.Write(writeEBMLUint(0x4286, 1)) // EBMLVersion
	ebmlHeader.Write(writeEBMLUint(0x42F7, 1)) // EBMLReadVersion

	var segInfo bytes.Buffer
	segInfo.Write(writeEBMLUint(0x2AD7B1, 1000000))
	segInfo.Write(writeEBMLFloat(0x4489, 60000.0))

	var videoTrack bytes.Buffer
	videoTrack.Write(writeEBMLUint(0xD7, 1))
	videoTrack.Write(writeEBMLUint(0x83, 1))
	videoTrack.Write(writeEBMLString(0x86, "V_MPEG4/ISO/AVC"))
	var video bytes.Buffer
	video.Write(writeEBMLUint(0xB0, 1920))
	video.Write(writeEBMLUint(0xBA, 1080))
	videoTrack.Write(writeEBMLElement(0xE0, video.Bytes()))

	var audioTrack bytes.Buffer
	audioTrack.Write(writeEBMLUint(0xD7, 2))
	audioTrack.Write(writeEBMLUint(0x83, 2))
	audioTrack.Write(writeEBMLString(0x86, "A_AAC"))
	var audio bytes.Buffer
	audio.Write(writeEBMLFloat(0xB5, 48000.0))
	audio.Write(writeEBMLUint(0x9F, 2))
	audioTrack.Write(writeEBMLElement(0xE1, audio.Bytes()))

	var tracks bytes.Buffer
	tracks.Write(writeEBMLElement(0xAE, videoTrack.Bytes()))
	tracks.Write(writeEBMLElement(0xAE, audioTrack.Bytes()))

	var segment bytes.Buffer
	segment.Write(writeEBMLElement(0x1549A966, segInfo.Bytes()))
	segment.Write(writeEBMLElement(0x1654AE6B, tracks.Bytes()))

	var file bytes.Buffer
	file.Write(writeEBMLElement(0x1A45DFA3, ebmlHeader.Bytes()))
	file.Write(writeEBMLElement(0x18538067, segment.Bytes()))

	tmpDir := t.TempDir()
	path := tmpDir + "/test.mkv"
	require.NoError(t, writeTestFile(path, file.Bytes()))

	f, err := openFile(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	info, err := analyzeMKV(f)
	require.NoError(t, err)
	assert.Equal(t, "mkv", info.Container)
	assert.Equal(t, "h264", info.VideoCodec)
	assert.Equal(t, 1920, info.Width)
	assert.Equal(t, 1080, info.Height)
	assert.InDelta(t, 60.0, info.Duration, 0.01)
	assert.Equal(t, "aac", info.AudioCodec)
	assert.Equal(t, 2, info.AudioChannels)
	assert.Equal(t, 48000, info.SampleRate)
}

func writeTestFile(path string, data []byte) error {
	return os.WriteFile(path, data, 0644)
}

func openFile(path string) (*os.File, error) {
	return os.Open(path)
}

func TestMKVSubparsers_SkipUnknownMasterElementOverflow(t *testing.T) {
	var raw bytes.Buffer
	raw.Write(encodeEBMLID(elemCues))
	raw.Write(encodeEBMLSize(64))
	payload := raw.Bytes()

	t.Run("parseSegmentInfo", func(t *testing.T) {
		info := &VideoInfo{}
		parseSegmentInfo(newEBMLReader(bytes.NewReader(payload)), int64(len(payload)), info)
		assert.Equal(t, 0.0, info.Duration)
	})

	t.Run("parseTracks", func(t *testing.T) {
		info := &VideoInfo{}
		parseTracks(newEBMLReader(bytes.NewReader(payload)), int64(len(payload)), info)
		assert.Empty(t, info.VideoCodec)
	})

	t.Run("parseTrackEntry", func(t *testing.T) {
		info := &VideoInfo{}
		parseTrackEntry(newEBMLReader(bytes.NewReader(payload)), int64(len(payload)), info)
		assert.Empty(t, info.VideoCodec)
	})

	t.Run("parseVideoElement", func(t *testing.T) {
		var w, h uint64
		parseVideoElement(newEBMLReader(bytes.NewReader(payload)), int64(len(payload)), &w, &h)
		assert.Zero(t, w)
		assert.Zero(t, h)
	})

	t.Run("parseAudioElement", func(t *testing.T) {
		var freq float64
		var ch uint64
		parseAudioElement(newEBMLReader(bytes.NewReader(payload)), int64(len(payload)), &freq, &ch)
		assert.Zero(t, freq)
		assert.Zero(t, ch)
	})
}
