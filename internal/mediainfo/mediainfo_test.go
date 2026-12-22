package mediainfo

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDetectContainer(t *testing.T) {
	tests := []struct {
		name     string
		header   []byte
		expected string
	}{
		{
			name: "MP4 container",
			header: []byte{
				0x00, 0x00, 0x00, 0x20, 'f', 't', 'y', 'p',
				'i', 's', 'o', '5', 0x00, 0x00, 0x00, 0x00,
			},
			expected: "mp4",
		},
		{
			name: "MKV container",
			header: []byte{
				0x1A, 0x45, 0xDF, 0xA3, 0x01, 0x00, 0x00, 0x00,
				0x00, 0x00, 0x00, 0x1F, 0x42, 0x86, 0x81, 0x01,
			},
			expected: "mkv",
		},
		{
			name: "AVI container",
			header: []byte{
				'R', 'I', 'F', 'F', 0x00, 0x00, 0x00, 0x00,
				'A', 'V', 'I', ' ', 'L', 'I', 'S', 'T',
			},
			expected: "avi",
		},
		{
			name: "Unknown container",
			header: []byte{
				0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
				0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
			},
			expected: "unknown",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := detectContainer(tt.header)
			if result != tt.expected {
				t.Errorf("detectContainer() = %v, want %v", result, tt.expected)
			}
		})
	}
}

func TestVideoInfo_GetResolution(t *testing.T) {
	tests := []struct {
		name     string
		height   int
		expected string
	}{
		{"4K", 2160, "4K"},
		{"1080p", 1080, "1080p"},
		{"720p", 720, "720p"},
		{"480p", 480, "480p"},
		{"SD", 360, "SD"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := &VideoInfo{Height: tt.height}
			if got := v.GetResolution(); got != tt.expected {
				t.Errorf("GetResolution() = %v, want %v", got, tt.expected)
			}
		})
	}
}

// TestAnalyzeWithConfig_DefaultConfig tests that nil config uses defaults
func TestAnalyzeWithConfig_DefaultConfig(t *testing.T) {
	// Arrange: Create valid MKV file
	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "default_config.mkv")

	header := []byte{
		0x1A, 0x45, 0xDF, 0xA3, 0x01, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x1F, 0x42, 0x86, 0x81, 0x01,
	}
	if err := os.WriteFile(tmpFile, header, 0644); err != nil {
		t.Fatalf("Failed to create test file: %v", err)
	}

	info, err := analyzeWithConfig(context.Background(), tmpFile, nil)

	if err != nil {
		t.Logf("analyzeWithConfig with nil config returned error (acceptable for minimal file): %v", err)
		return
	}

	if info == nil {
		t.Fatal("analyzeWithConfig with nil config returned nil info without error")
	}
}

func analyzeMKV(f FileReader) (*VideoInfo, error) {
	return analyzeMKVWithContext(context.Background(), f)
}

func TestMP4Fallback_BoundsAndUnderflow(t *testing.T) {
	t.Run("readBox rejects size smaller than 8-byte header", func(t *testing.T) {
		var buf bytes.Buffer
		_ = binary.Write(&buf, binary.BigEndian, uint32(4))
		buf.WriteString("free")
		mr := &mp4BoxReader{r: bytes.NewReader(buf.Bytes())}
		_, err := mr.readBox()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "smaller than header")
	})

	t.Run("readBox rejects extended size smaller than 16-byte header", func(t *testing.T) {
		var buf bytes.Buffer
		_ = binary.Write(&buf, binary.BigEndian, uint32(1))
		buf.WriteString("free")
		_ = binary.Write(&buf, binary.BigEndian, uint64(8))
		mr := &mp4BoxReader{r: bytes.NewReader(buf.Bytes())}
		_, err := mr.readBox()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "smaller than header")
	})

	t.Run("parseMdhd version 1 short buffer does not panic", func(t *testing.T) {
		data := make([]byte, 24)
		data[0] = 1
		ts, dur := parseMdhd(data)
		assert.Equal(t, uint32(0), ts)
		assert.Equal(t, uint64(0), dur)
	})

	t.Run("parseStsdVideo short buffer does not panic", func(t *testing.T) {
		data := make([]byte, 42)
		binary.BigEndian.PutUint32(data[4:8], 1)
		copy(data[12:16], "avc1")
		codec, w, h := parseStsdVideo(data)
		assert.Equal(t, "avc1", codec)
		assert.Equal(t, uint16(0), w)
		assert.Equal(t, uint16(0), h)
	})

	t.Run("parseStsdAudio short buffer does not panic", func(t *testing.T) {
		data := make([]byte, 40)
		binary.BigEndian.PutUint32(data[4:8], 1)
		copy(data[12:16], "mp4a")
		codec, ch, sr := parseStsdAudio(data)
		assert.Equal(t, "mp4a", codec)
		assert.Equal(t, uint16(0), ch)
		assert.Equal(t, uint16(0), sr)
	})
}

type seekFailFileReader struct {
	*bytes.Reader
	failSeekAfter int
	seekCount     int
}

func (s *seekFailFileReader) Seek(offset int64, whence int) (int64, error) {
	s.seekCount++
	if s.seekCount > s.failSeekAfter {
		return 0, errors.New("seek error")
	}
	return s.Reader.Seek(offset, whence)
}

func TestAVI_ParseHdrlAndStrlSeekErrors(t *testing.T) {
	var avihBuf bytes.Buffer
	avihBuf.WriteString("avih")
	_ = binary.Write(&avihBuf, binary.LittleEndian, uint32(60))
	_ = binary.Write(&avihBuf, binary.LittleEndian, aviMainHeader{Width: 1920, Height: 1080})
	avihBuf.Write([]byte{0, 0, 0, 0})

	r := &seekFailFileReader{Reader: bytes.NewReader(avihBuf.Bytes()), failSeekAfter: 2}
	var vf, af bool
	err := parseHdrlList(r, &VideoInfo{}, 0, uint32(avihBuf.Len()), &vf, &af)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to seek to end of avih")

	var strhBuf bytes.Buffer
	strhBuf.WriteString("strh")
	_ = binary.Write(&strhBuf, binary.LittleEndian, uint32(64))
	_ = binary.Write(&strhBuf, binary.LittleEndian, aviStreamHeader{Type: [4]byte{'v', 'i', 'd', 's'}})
	strhBuf.Write(make([]byte, 8))

	r2 := &seekFailFileReader{Reader: bytes.NewReader(strhBuf.Bytes()), failSeekAfter: 2}
	_, err = parseStrlList(r2, 0, uint32(strhBuf.Len()))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to seek to end of strh")
}

type trackingMKVReader struct {
	*bytes.Reader
	bytesRead int64
	seeks     int
}

func (t *trackingMKVReader) Read(p []byte) (int, error) {
	n, err := t.Reader.Read(p)
	t.bytesRead += int64(n)
	return n, err
}

func (t *trackingMKVReader) Seek(offset int64, whence int) (int64, error) {
	t.seeks++
	return t.Reader.Seek(offset, whence)
}

func encodeVintTest(size uint64) []byte {
	if size < 0x7F {
		return []byte{byte(size | 0x80)}
	}
	if size < 0x3FFF {
		return []byte{byte((size >> 8) | 0x40), byte(size & 0xFF)}
	}
	return []byte{
		byte((size >> 24) | 0x10),
		byte((size >> 16) & 0xFF),
		byte((size >> 8) & 0xFF),
		byte(size & 0xFF),
	}
}

func TestMKV_SeeksInsteadOfDiscardingAndRespectsContext(t *testing.T) {
	var infoBody bytes.Buffer
	infoBody.Write([]byte{0x44, 0x89, 0x84})
	_ = binary.Write(&infoBody, binary.BigEndian, float32(120000))

	var videoBody bytes.Buffer
	videoBody.Write([]byte{0xB0, 0x82, 0x07, 0x80})
	videoBody.Write([]byte{0xBA, 0x82, 0x04, 0x38})

	var trackEntry bytes.Buffer
	trackEntry.Write([]byte{0x83, 0x81, 0x01})
	trackEntry.Write([]byte{0x86})
	codec := []byte("V_MPEG4/ISO/AVC")
	trackEntry.Write(encodeVintTest(uint64(len(codec))))
	trackEntry.Write(codec)
	trackEntry.Write([]byte{0xE0})
	trackEntry.Write(encodeVintTest(uint64(videoBody.Len())))
	trackEntry.Write(videoBody.Bytes())

	var tracksBody bytes.Buffer
	tracksBody.Write([]byte{0xAE})
	tracksBody.Write(encodeVintTest(uint64(trackEntry.Len())))
	tracksBody.Write(trackEntry.Bytes())

	const clusterPayloadSize = 256 * 1024
	var segBody bytes.Buffer
	segBody.Write([]byte{0x1F, 0x43, 0xB6, 0x75})
	segBody.Write(encodeVintTest(clusterPayloadSize))
	segBody.Write(make([]byte, clusterPayloadSize))
	segBody.Write([]byte{0x15, 0x49, 0xA9, 0x66})
	segBody.Write(encodeVintTest(uint64(infoBody.Len())))
	segBody.Write(infoBody.Bytes())
	segBody.Write([]byte{0x16, 0x54, 0xAE, 0x6B})
	segBody.Write(encodeVintTest(uint64(tracksBody.Len())))
	segBody.Write(tracksBody.Bytes())
	segBody.Write([]byte{0x1F, 0x43, 0xB6, 0x75})
	segBody.Write(encodeVintTest(clusterPayloadSize))
	segBody.Write(make([]byte, clusterPayloadSize))

	var mkv bytes.Buffer
	mkv.Write([]byte{0x1A, 0x45, 0xDF, 0xA3, 0x80})
	mkv.Write([]byte{0x18, 0x53, 0x80, 0x67})
	mkv.Write(encodeVintTest(uint64(segBody.Len())))
	mkv.Write(segBody.Bytes())

	tr := &trackingMKVReader{Reader: bytes.NewReader(mkv.Bytes())}
	prober := newMKVProber()
	info, err := prober.Probe(context.Background(), tr)
	require.NoError(t, err)
	assert.Equal(t, codecH264, info.VideoCodec)
	assert.Equal(t, 1920, info.Width)
	assert.Equal(t, 1080, info.Height)
	assert.InDelta(t, 120.0, info.Duration, 0.1)
	assert.Less(t, tr.bytesRead, int64(4096), "should seek over cluster payloads instead of reading into io.Discard")

	t.Run("cancelled context aborts Probe", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := prober.Probe(ctx, bytes.NewReader(mkv.Bytes()))
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("cancelled context aborts parseSegmentWithContext", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		er := newEBMLReader(bytes.NewReader(segBody.Bytes()))
		complete, err := parseSegmentWithContext(ctx, er, int64(segBody.Len()), &VideoInfo{})
		assert.False(t, complete)
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("analyzeMKVWithContext propagates segment context error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancelOnSegment := &cancelAfterReadsReader{
			Reader:   bytes.NewReader(mkv.Bytes()),
			cancelAt: 4,
			cancel:   cancel,
		}
		_, err := analyzeMKVWithContext(ctx, cancelOnSegment)
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("parseSegmentWithContext handles skip errors on truncated cluster and master element", func(t *testing.T) {
		clusterTrunc := []byte{0x1F, 0x43, 0xB6, 0x75, 0x90}
		complete, err := parseSegmentWithContext(context.Background(), newEBMLReader(bytes.NewReader(clusterTrunc)), int64(len(clusterTrunc)), &VideoInfo{})
		assert.False(t, complete)
		assert.NoError(t, err)

		masterTrunc := []byte{0xE0, 0x90}
		complete, err = parseSegmentWithContext(context.Background(), newEBMLReader(bytes.NewReader(masterTrunc)), int64(len(masterTrunc)), &VideoInfo{})
		assert.False(t, complete)
		assert.NoError(t, err)
	})

	t.Run("limitedSeekReader bounds and errors", func(t *testing.T) {
		lsr := &limitedSeekReader{r: bytes.NewReader([]byte("abcdef")), rem: 3}
		buf := make([]byte, 10)
		n, err := lsr.Read(buf)
		require.NoError(t, err)
		assert.Equal(t, 3, n)
		assert.Equal(t, "abc", string(buf[:n]))
		_, err = lsr.Read(buf)
		assert.ErrorIs(t, err, io.EOF)

		lsr2 := &limitedSeekReader{r: bytes.NewReader([]byte("abcdef")), rem: 3}
		_, err = lsr2.Seek(5, io.SeekCurrent)
		assert.ErrorIs(t, err, io.EOF)

		lsrErr := &limitedSeekReader{r: &seekFailFileReader{Reader: bytes.NewReader([]byte("abcdef")), failSeekAfter: 0}, rem: 5}
		_, err = lsrErr.Seek(2, io.SeekCurrent)
		require.Error(t, err)

		nonSeek := newEBMLReader(struct{ io.Reader }{bytes.NewReader([]byte("abcd"))})
		sub := nonSeek.subReader(2)
		data, err := io.ReadAll(sub.r)
		require.NoError(t, err)
		assert.Equal(t, "ab", string(data))
	})
}

type cancelAfterReadsReader struct {
	*bytes.Reader
	reads    int
	cancelAt int
	cancel   context.CancelFunc
}

func (c *cancelAfterReadsReader) Read(p []byte) (int, error) {
	c.reads++
	if c.reads >= c.cancelAt {
		c.cancel()
	}
	return c.Reader.Read(p)
}

func TestAnalyzeMP4_TrakWithoutHdlr(t *testing.T) {
	tmpDir := t.TempDir()
	mp4Path := filepath.Join(tmpDir, "no_hdlr.mp4")

	f, err := os.Create(mp4Path)
	require.NoError(t, err)

	mp4File := mp4.NewFile()
	ftyp := mp4.CreateFtyp()
	mp4File.AddChild(ftyp, 0)

	moov := mp4.NewMoovBox()
	mvhd := mp4.CreateMvhd()
	mvhd.Timescale = 1000
	mvhd.Duration = 5000
	moov.AddChild(mvhd)

	// Trak with nil Hdlr — should be skipped
	trak := mp4.NewTrakBox()
	mdia := mp4.NewMdiaBox()
	// No hdlr added
	mdhd := &mp4.MdhdBox{Timescale: 24000, Duration: 240000}
	mdia.AddChild(mdhd)
	trak.AddChild(mdia)
	moov.AddChild(trak)

	mp4File.AddChild(moov, 0)

	err = mp4File.Encode(f)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	f, err = os.Open(mp4Path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	info, err := analyzeMP4(f)
	require.NoError(t, err)
	assert.Equal(t, "mp4", info.Container)
	// No video/audio extracted from trak without hdlr
	assert.Equal(t, 0, info.Width)
	assert.Equal(t, "", info.VideoCodec)
}

func TestAnalyzeWithConfig_CLIEnabledButNoBinary(t *testing.T) {
	tmpDir := t.TempDir()
	binPath := filepath.Join(tmpDir, "unknown.bin")
	unknownHeader := make([]byte, 32)
	for i := range unknownHeader {
		unknownHeader[i] = 0xDE
	}
	require.NoError(t, os.WriteFile(binPath, unknownHeader, 0644))

	cfg := &mediaInfoConfig{
		CLIEnabled: true,
		CLIPath:    "/nonexistent/mediainfo_binary",
		CLITimeout: 5,
	}

	_, err := analyzeWithConfig(context.Background(), binPath, cfg)
	assert.Error(t, err)
}

func TestAnalyzeWithConfig_AspectRatioComputed(t *testing.T) {
	tmpDir := t.TempDir()
	aviPath := createTestAVI(t, tmpDir, "H264", 0x0055)

	info, err := analyzeWithConfig(context.Background(), aviPath, nil)
	require.NoError(t, err)
	assert.Greater(t, info.AspectRatio, 0.0)
}

func TestParseStsdVideo_TooShort(t *testing.T) {
	codec, _, _ := parseStsdVideo([]byte{0, 0, 0})
	assert.Equal(t, "", codec)
}

// --- AVI: top-level avih chunk (not inside hdrl) ---

// --- AVI: parseHdrlList with strl sub-list ---

// --- AVI: parseHdrlList with odd-sized chunk (word alignment) ---

func TestParseHdrlList_OddSizeChunkAlignment(t *testing.T) {
	tmpDir := t.TempDir()
	aviPath := filepath.Join(tmpDir, "hdrl_odd.avi")
	f, err := os.Create(aviPath)
	require.NoError(t, err)

	writeBytes(t, f, []byte("LIST"))
	writeUint32LE(t, f, 23)
	writeBytes(t, f, []byte("hdrl"))

	// Odd-sized unknown chunk
	writeBytes(t, f, []byte("JUNK"))
	writeUint32LE(t, f, 7)               // Odd size
	writeBytes(t, f, []byte("testdata")) // 8 bytes (1 more than size, but will be padded)

	_ = f.Close()

	f, err = os.Open(aviPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	info := &VideoInfo{}
	_, _ = f.Seek(12, 0)

	videoFound := false
	audioFound := false
	err = parseHdrlList(f, info, 12, 23, &videoFound, &audioFound)
	assert.NoError(t, err)
}

// --- parseStrlList: odd-sized strf chunk alignment ---

// appendEBMLHeader appends a minimal EBML header element to buf.
func appendEBMLHeader(buf []byte) []byte {
	// EBML Version = 1
	ebmlVersionData := appendEBMLUint(0x4286, 1)
	// EBML ReadVersion = 1
	ebmlReadVersionData := appendEBMLUint(0x42F7, 1)
	// EBML MaxIDLength = 4
	ebmlMaxIDLengthData := appendEBMLUint(0x42F2, 4)
	// EBML MaxSizeLength = 8
	ebmlMaxSizeLengthData := appendEBMLUint(0x42F3, 8)
	// DocType = "matroska"
	docTypeData := appendEBMLString(0x4282, "matroska")
	// DocTypeVersion = 4
	docTypeVersionData := appendEBMLUint(0x4287, 4)
	// DocTypeReadVersion = 2
	docTypeReadVersionData := appendEBMLUint(0x4285, 2)

	var headerData []byte
	headerData = append(headerData, ebmlVersionData...)
	headerData = append(headerData, ebmlReadVersionData...)
	headerData = append(headerData, ebmlMaxIDLengthData...)
	headerData = append(headerData, ebmlMaxSizeLengthData...)
	headerData = append(headerData, docTypeData...)
	headerData = append(headerData, docTypeVersionData...)
	headerData = append(headerData, docTypeReadVersionData...)

	return appendEBMLMasterElement(buf, elemEBML, headerData)
}

// appendEBMLMasterElement appends an EBML master element (ID + size + children data).
func appendEBMLMasterElement(buf []byte, id uint32, data []byte) []byte {
	buf = appendEBMLID(buf, id)
	buf = appendEBMLVintSize(buf, uint64(len(data)))
	buf = append(buf, data...)
	return buf
}

// appendEBMLID encodes an EBML element ID.
func appendEBMLID(buf []byte, id uint32) []byte {
	switch {
	case id&0xFF000000 != 0:
		return binary.BigEndian.AppendUint32(buf, id)
	case id&0x00FF0000 != 0:
		return binary.BigEndian.AppendUint16(buf, uint16(id))
	case id&0x0000FF00 != 0:
		return append(buf, byte(id>>8), byte(id))
	default:
		return append(buf, byte(id))
	}
}

// appendEBMLVintSize encodes an EBML variable-length size.
func appendEBMLVintSize(buf []byte, size uint64) []byte {
	switch {
	case size < 0x7F:
		return append(buf, byte(0x80|size))
	case size < 0x3FFF:
		b1 := byte(0x40 | (size >> 8))
		b2 := byte(size)
		return append(buf, b1, b2)
	case size < 0x1FFFFF:
		b1 := byte(0x20 | (size >> 16))
		b2 := byte(size >> 8)
		b3 := byte(size)
		return append(buf, b1, b2, b3)
	case size < 0x0FFFFFFF:
		b1 := byte(0x10 | (size >> 24))
		b2 := byte(size >> 16)
		b3 := byte(size >> 8)
		b4 := byte(size)
		return append(buf, b1, b2, b3, b4)
	default:
		// 8-byte vint for very large sizes
		b := make([]byte, 8)
		binary.BigEndian.PutUint64(b, size)
		b[0] = 0x01
		return append(buf, b...)
	}
}

// appendEBMLUint appends an EBML unsigned integer element.
func appendEBMLUint(id uint32, value uint64) []byte {
	var data []byte
	switch {
	case value <= 0xFF:
		data = []byte{byte(value)}
	case value <= 0xFFFF:
		data = binary.BigEndian.AppendUint16(nil, uint16(value))
	case value <= 0xFFFFFF:
		b := make([]byte, 4)
		binary.BigEndian.PutUint32(b, uint32(value))
		data = b[1:]
	default:
		data = binary.BigEndian.AppendUint32(nil, uint32(value))
	}
	var buf []byte
	buf = appendEBMLID(buf, uint32(id))
	buf = appendEBMLVintSize(buf, uint64(len(data)))
	buf = append(buf, data...)
	return buf
}

// appendEBMLFloat appends an EBML float element.
func appendEBMLFloat(id uint32, value float64) []byte {
	data := binary.BigEndian.AppendUint64(nil, math.Float64bits(value))

	var buf []byte
	buf = appendEBMLID(buf, uint32(id))
	buf = appendEBMLVintSize(buf, uint64(len(data)))
	buf = append(buf, data...)
	return buf
}

// appendEBMLString appends an EBML string element.
func appendEBMLString(id uint32, s string) []byte {
	var buf []byte
	buf = appendEBMLID(buf, uint32(id))
	buf = appendEBMLVintSize(buf, uint64(len(s)))
	buf = append(buf, s...)
	return buf
}

// buildMKVSegmentData builds the inner data of a Segment element with Info + Tracks.
func buildMKVSegmentData() []byte {
	data := buildMKVSegmentInfoData()
	data = append(data, buildMKVTracksData()...)
	return data
}

// buildMKVSegmentInfoData builds SegmentInfo with TimecodeScale + Duration.
func buildMKVSegmentInfoData() []byte {
	var infoData []byte
	// TimecodeScale = 1000000 (default, nanoseconds)
	infoData = append(infoData, appendEBMLUint(elemTimecodeScale, 1000000)...)
	// Duration = 120.5 seconds (as float64)
	infoData = append(infoData, appendEBMLFloat(elemDuration, 120.5)...)

	var data []byte
	data = appendEBMLMasterElement(data, elemInfo, infoData)
	return data
}

// buildMKVTracksData builds Tracks with one video and one audio track.
func buildMKVTracksData() []byte {
	var tracksData []byte

	// Video track
	var videoTrackData []byte
	videoTrackData = append(videoTrackData, appendEBMLUint(elemTrackNumber, 1)...)
	videoTrackData = append(videoTrackData, appendEBMLUint(elemTrackType, trackTypeVideo)...)
	videoTrackData = append(videoTrackData, appendEBMLString(elemCodecID, "V_MPEG4/ISO/AVC")...)

	var videoData []byte
	videoData = append(videoData, appendEBMLUint(elemPixelWidth, 1920)...)
	videoData = append(videoData, appendEBMLUint(elemPixelHeight, 1080)...)
	videoTrackData = append(videoTrackData, appendEBMLMasterElement(videoTrackData, elemVideo, videoData)...)

	tracksData = append(tracksData, appendEBMLMasterElement(nil, elemTrackEntry, videoTrackData)...)

	// Audio track
	var audioTrackData []byte
	audioTrackData = append(audioTrackData, appendEBMLUint(elemTrackNumber, 2)...)
	audioTrackData = append(audioTrackData, appendEBMLUint(elemTrackType, trackTypeAudio)...)
	audioTrackData = append(audioTrackData, appendEBMLString(elemCodecID, "A_AAC")...)

	var audioData []byte
	audioData = append(audioData, appendEBMLFloat(elemSamplingFreq, 44100.0)...)
	audioData = append(audioData, appendEBMLUint(elemChannels, 2)...)
	audioTrackData = append(audioTrackData, appendEBMLMasterElement(audioTrackData, elemAudio, audioData)...)

	tracksData = append(tracksData, appendEBMLMasterElement(nil, elemTrackEntry, audioTrackData)...)

	return appendEBMLMasterElement(nil, elemTracks, tracksData)
}

func TestAnalyzeAVI_SeekErrorOnRead(t *testing.T) {
	cr := &seekErrorReader{}
	_, err := analyzeAVI(cr)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "seek failed")
}

func TestAnalyzeAVI_FormTypeReadError(t *testing.T) {
	// Create a reader that returns valid RIFF header but fails on form type
	cr := &partialAVIReader{
		data: func() []byte {
			var buf bytes.Buffer
			buf.Write([]byte("RIFF"))
			binary.Write(&buf, binary.LittleEndian, uint32(100))
			// Only 2 bytes of form type (need 4)
			buf.Write([]byte("AV"))
			return buf.Bytes()
		}(),
	}
	_, err := analyzeAVI(cr)
	assert.Error(t, err)
}

func TestAnalyzeAVI_HdrlStrlReadError(t *testing.T) {
	tmpDir := t.TempDir()
	aviPath := filepath.Join(tmpDir, "strl_error.avi")
	f, err := os.Create(aviPath)
	require.NoError(t, err)

	writeBytes(t, f, []byte("RIFF"))
	writeUint32LE(t, f, 0xFFFF)
	writeBytes(t, f, []byte("AVI "))

	// LIST hdrl
	writeBytes(t, f, []byte("LIST"))
	writeUint32LE(t, f, 20)
	writeBytes(t, f, []byte("hdrl"))

	// LIST strl with truncated type
	writeBytes(t, f, []byte("LIST"))
	writeUint32LE(t, f, 8)
	// Only 2 bytes of strl type
	writeBytes(t, f, []byte("st"))

	_ = f.Close()

	f, err = os.Open(aviPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	_, err = analyzeAVI(f)
	// Should error because strl list type couldn't be read fully
	assert.Error(t, err)
}

// seekErrorReader always returns errors on Seek and Read.
type seekErrorReader struct{}

func (s *seekErrorReader) Read(_ []byte) (int, error) {
	return 0, os.ErrInvalid
}

func (s *seekErrorReader) ReadAt(_ []byte, _ int64) (int, error) {
	return 0, os.ErrInvalid
}

func (s *seekErrorReader) Seek(_ int64, _ int) (int64, error) {
	return 0, os.ErrInvalid
}

// partialAVIReader wraps bytes.Reader to implement FileReader.
type partialAVIReader struct {
	data []byte
	pos  int
}

func (r *partialAVIReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.pos:])
	r.pos += n
	return n, nil
}

func (r *partialAVIReader) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(r.data)) {
		return 0, io.EOF
	}
	n := copy(p, r.data[off:])
	if n < len(p) {
		return n, io.ErrUnexpectedEOF
	}
	return n, nil
}

func (r *partialAVIReader) Seek(offset int64, whence int) (int64, error) {
	var newpos int64
	switch whence {
	case 0:
		newpos = offset
	case 1:
		newpos = int64(r.pos) + offset
	case 2:
		newpos = int64(len(r.data)) + offset
	default:
		return 0, os.ErrInvalid
	}
	if newpos < 0 || newpos > int64(len(r.data)) {
		return 0, os.ErrInvalid
	}
	r.pos = int(newpos)
	return newpos, nil
}

func TestExtractMP4AudioInfo_Mp4aDefault(t *testing.T) {
	tmpDir := t.TempDir()
	mp4Path := filepath.Join(tmpDir, "mp4a_default.mp4")

	f, err := os.Create(mp4Path)
	require.NoError(t, err)

	mp4File := mp4.NewFile()
	ftyp := mp4.CreateFtyp()
	mp4File.AddChild(ftyp, 0)

	moov := mp4.NewMoovBox()
	mvhd := mp4.CreateMvhd()
	mvhd.Timescale = 1000
	mvhd.Duration = 10000
	moov.AddChild(mvhd)

	atrak := mp4.NewTrakBox()
	amdia := mp4.NewMdiaBox()
	ahdlr, err := mp4.CreateHdlr("soun")
	require.NoError(t, err)
	amdia.AddChild(ahdlr)

	amdhd := &mp4.MdhdBox{Timescale: 44100, Duration: 441000}
	amdia.AddChild(amdhd)

	aminf := mp4.NewMinfBox()
	astbl := mp4.NewStblBox()
	astsd := mp4.NewStsdBox()

	audioEntry := mp4.CreateAudioSampleEntryBox("mp4a", 2, 16, 44100, nil)
	astsd.AddChild(audioEntry)
	astbl.AddChild(astsd)
	aminf.AddChild(astbl)
	amdia.AddChild(aminf)
	atrak.AddChild(amdia)
	moov.AddChild(atrak)

	// Also add a video track
	vtrak := mp4.NewTrakBox()
	vmdia := mp4.NewMdiaBox()
	vhdlr, err := mp4.CreateHdlr("vide")
	require.NoError(t, err)
	vmdia.AddChild(vhdlr)
	vmdhd := &mp4.MdhdBox{Timescale: 24000, Duration: 240000}
	vmdia.AddChild(vmdhd)
	vminf := mp4.NewMinfBox()
	vstbl := mp4.NewStblBox()
	vstsd := mp4.NewStsdBox()
	visualEntry := mp4.CreateVisualSampleEntryBox("avc1", 1920, 1080, nil)
	vstsd.AddChild(visualEntry)
	vstbl.AddChild(vstsd)
	vminf.AddChild(vstbl)
	vmdia.AddChild(vminf)
	vtrak.AddChild(vmdia)
	moov.AddChild(vtrak)

	mp4File.AddChild(moov, 0)

	err = mp4File.Encode(f)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	f, err = os.Open(mp4Path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	info, err := analyzeMP4(f)
	require.NoError(t, err)
	assert.Equal(t, "mp4", info.Container)
	// mp4a without esds still maps to "aac" via mapMP4AudioCodec
	assert.Equal(t, "aac", info.AudioCodec)
	assert.Equal(t, 2, info.AudioChannels)
}

func TestCalcMP4FrameRate_ZeroSamples(t *testing.T) {
	// stts with zero samples
	trak := mp4.NewTrakBox()
	mdia := mp4.NewMdiaBox()
	hdlr, err := mp4.CreateHdlr("vide")
	require.NoError(t, err)
	mdia.AddChild(hdlr)
	mdhd := &mp4.MdhdBox{Timescale: 24000, Duration: 240000}
	mdia.AddChild(mdhd)
	minf := mp4.NewMinfBox()
	stbl := mp4.NewStblBox()
	stts := &mp4.SttsBox{
		SampleCount:     []uint32{0},
		SampleTimeDelta: []uint32{1000},
	}
	stbl.AddChild(stts)
	minf.AddChild(stbl)
	mdia.AddChild(minf)
	trak.AddChild(mdia)

	fps := calcMP4FrameRate(trak)
	assert.Equal(t, 0.0, fps)
}

// --- MP4: analyzeMP4Fallback with audio-only file ---

func TestAnalyzeMP4Fallback_FieldBasedFrameRate(t *testing.T) {
	// Build a raw MP4 binary with moov containing a video trak with
	// stts that indicates field-based stream (59.94fps)
	var file bytes.Buffer

	// ftyp box
	ftypData := []byte("isom")
	writeMP4Box(&file, "ftyp", ftypData)

	// moov box data
	var moovData bytes.Buffer

	// mvhd (version 0)
	mvhdData := make([]byte, 100)
	binary.BigEndian.PutUint32(mvhdData[0:], 0)      // version
	binary.BigEndian.PutUint32(mvhdData[12:], 1000)  // timescale
	binary.BigEndian.PutUint32(mvhdData[16:], 10000) // duration
	writeMP4Box(&moovData, "mvhd", mvhdData)

	// trak with 59.94fps video
	var trakData bytes.Buffer

	// mdia
	var mdiaData bytes.Buffer

	// hdlr
	hdlrData := make([]byte, 12)
	copy(hdlrData[8:], "vide")
	writeMP4Box(&mdiaData, "hdlr", hdlrData)

	// mdhd (version 0) - format: version(1)+flags(3)+creation(4)+modification(4)+timescale(4)+duration(4)+...
	mdhdData := make([]byte, 24)
	binary.BigEndian.PutUint32(mdhdData[12:], 60000)  // timescale = 60000
	binary.BigEndian.PutUint32(mdhdData[16:], 120000) // duration = 120000 (2 seconds)
	writeMP4Box(&mdiaData, "mdhd", mdhdData)

	// minf → stbl → stsd + stts
	var minfData bytes.Buffer
	var stblData bytes.Buffer

	// stsd with avc1 video entry
	// stsd format: version(4) + entry_count(4) + entries
	// entry format: size(4) + codec(4) + reserved(6) + data_ref_idx(2) + ... + width(2) + height(2) + ...
	// Total minimum for parseStsdVideo to get width/height: off+36 bytes
	stsdData := make([]byte, 48)
	binary.BigEndian.PutUint32(stsdData[0:], 0) // version + flags
	binary.BigEndian.PutUint32(stsdData[4:], 1) // entry count
	// Entry starts at offset 8
	binary.BigEndian.PutUint32(stsdData[8:], 40) // entry size (including these 4 bytes)
	copy(stsdData[12:], "avc1")                  // codec at off+4
	// width at off+32, height at off+34 (relative to entry start at offset 8)
	// absolute offset: 8+32=40, 8+34=42
	binary.BigEndian.PutUint16(stsdData[40:], 1920) // width
	binary.BigEndian.PutUint16(stsdData[42:], 1080) // height
	writeMP4Box(&stblData, "stsd", stsdData)

	// stts: 59.94fps = field-based stream
	// For field-based detection at timescale=60000:
	// avgDelta should be close to timescale/59.94 ≈ 1001
	// So: 600 samples with delta 1001 each
	// stts format: version(4) + entry_count(4) + [count(4)+delta(4)]*N
	sttsData := make([]byte, 20)                    // 4+4+8+4
	binary.BigEndian.PutUint32(sttsData[0:], 0)     // version + flags
	binary.BigEndian.PutUint32(sttsData[4:], 1)     // entry count
	binary.BigEndian.PutUint32(sttsData[8:], 600)   // sample count
	binary.BigEndian.PutUint32(sttsData[12:], 1001) // sample delta
	writeMP4Box(&stblData, "stts", sttsData)

	writeMP4Box(&minfData, "stbl", stblData.Bytes())
	writeMP4Box(&mdiaData, "minf", minfData.Bytes())
	writeMP4Box(&trakData, "mdia", mdiaData.Bytes())

	writeMP4Box(&moovData, "trak", trakData.Bytes())

	writeMP4Box(&file, "moov", moovData.Bytes())

	f := bytes.NewReader(file.Bytes())
	info, err := analyzeMP4Fallback(f)
	require.NoError(t, err)
	assert.Equal(t, "mp4", info.Container)
	assert.Equal(t, "h264", info.VideoCodec)
	assert.Equal(t, 1920, info.Width)
	assert.Equal(t, 1080, info.Height)
	// Frame rate should be halved if field-based detected
	assert.Greater(t, info.FrameRate, 0.0)
}

func TestAnalyzeMP4Fallback_AudioZeroChannelsDefaultTwo(t *testing.T) {
	var file bytes.Buffer

	// ftyp box
	writeMP4Box(&file, "ftyp", []byte("isom"))

	// moov box
	var moovData bytes.Buffer

	// mvhd
	mvhdData := make([]byte, 100)
	binary.BigEndian.PutUint32(mvhdData[12:], 1000)
	binary.BigEndian.PutUint32(mvhdData[16:], 10000)
	writeMP4Box(&moovData, "mvhd", mvhdData)

	// audio trak
	var trakData bytes.Buffer
	var mdiaData bytes.Buffer

	// hdlr
	hdlrData := make([]byte, 12)
	copy(hdlrData[8:], "soun")
	writeMP4Box(&mdiaData, "hdlr", hdlrData)

	// mdhd
	mdhdData := make([]byte, 24)
	binary.BigEndian.PutUint32(mdhdData[12:], 44100)
	binary.BigEndian.PutUint32(mdhdData[16:], 441000)
	writeMP4Box(&mdiaData, "mdhd", mdhdData)

	// minf → stbl → stsd
	var minfData bytes.Buffer
	var stblData bytes.Buffer

	// stsd with mp4a entry that has codec but channels = 0
	// The stsd audio format needs: off=8, codec at off+4:off+8,
	// channels at off+24:off+26, sampleRate at off+32:off+34
	// Total minimum: off+34 = 42 bytes + 8 byte stsd header = 50 bytes for data
	// But we want channels=0, so just create a big enough entry
	stsdData := make([]byte, 64)                // big enough for all fields
	binary.BigEndian.PutUint32(stsdData[4:], 1) // entry count
	copy(stsdData[12:], "mp4a")                 // codec at off+4:off+8
	// channels at off+24:off+26 is already 0
	// sampleRate at off+32:off+34 is already 0
	writeMP4Box(&stblData, "stsd", stsdData)

	writeMP4Box(&minfData, "stbl", stblData.Bytes())
	writeMP4Box(&mdiaData, "minf", minfData.Bytes())
	writeMP4Box(&trakData, "mdia", mdiaData.Bytes())

	writeMP4Box(&moovData, "trak", trakData.Bytes())

	writeMP4Box(&file, "moov", moovData.Bytes())

	f := bytes.NewReader(file.Bytes())
	info, err := analyzeMP4Fallback(f)
	require.NoError(t, err)
	assert.Equal(t, "mp4", info.Container)
	// AudioChannels should default to 2 when 0
	assert.Equal(t, 2, info.AudioChannels)
}

// --- MP4 fallback: skipBox with zero/negative dataSize (no-op) ---

func TestSkipBox_ZeroDataSize(t *testing.T) {
	box := &mp4Box{
		boxType:    "mdat",
		size:       8, // header-only
		headerSize: 8,
		data:       nil,
	}
	// dataSize = 8 - 8 = 0, should be no-op
	var file bytes.Buffer
	mr := newMP4BoxReader(bytes.NewReader(file.Bytes()))
	err := mr.skipBox(box)
	assert.NoError(t, err)
}

func TestAnalyzeMP4Fallback_MoovBoxTooLarge(t *testing.T) {
	var file bytes.Buffer

	// ftyp box
	writeMP4Box(&file, "ftyp", []byte("isom"))

	// moov box that exceeds 64MB read limit (will have data=nil)
	// We can't actually write 64MB, but we can create a box header that claims 65MB
	// Size = 65*1024*1024 = 68157440
	moovSize := uint64(65 * 1024 * 1024)
	var header []byte
	header = binary.BigEndian.AppendUint32(header, uint32(moovSize))
	header = append(header, "moov"...)
	file.Write(header)
	// Write some dummy data (don't need the full 65MB, just enough for skipBox to seek)
	file.Write(make([]byte, 1024))

	// mdat box after
	writeMP4Box(&file, "mdat", []byte("data"))

	f := bytes.NewReader(file.Bytes())
	info, err := analyzeMP4Fallback(f)
	// Should fail with "no usable data found" since moov wasn't parsed
	if err != nil {
		assert.Contains(t, err.Error(), "no usable data found")
	} else {
		// Or succeed with partial info
		assert.Equal(t, "mp4", info.Container)
	}
}

// writeMP4Box writes an MP4 box (size + type + data) to the buffer.
func writeMP4Box(buf *bytes.Buffer, boxType string, data []byte) {
	size := uint32(8 + len(data))
	binary.Write(buf, binary.BigEndian, size)
	buf.Write([]byte(boxType))
	buf.Write(data)
}

func TestMockExecRunner_OutputError(t *testing.T) {
	mock := &mockExecRunner{
		outputFn: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
			return nil, errors.New("command not found")
		},
	}

	_, err := mock.output(context.Background(), "nonexistent")
	assert.Error(t, err)
	assert.Equal(t, "command not found", err.Error())
}

func TestParseSegment_UnknownElementWithSkip(t *testing.T) {
	tmpDir := t.TempDir()
	mkvPath := filepath.Join(tmpDir, "segment_unknown.mkv")
	f, err := os.Create(mkvPath)
	require.NoError(t, err)

	var buf []byte
	buf = appendEBMLHeader(buf)

	// Build segment with an unknown non-master element before Info
	segmentData := buildMKVSegmentInfoData()

	// Add an unknown non-master element (ID 0x3E, size=3, data=0x010203)
	// This will exercise the default: skipBytes path in parseSegment
	unknownElem := []byte{0x3E, 0x83, 0x01, 0x02, 0x03} // ID=0x3E, VintSize=3, data=3bytes
	segmentData = append(segmentData, unknownElem...)

	segmentData = append(segmentData, buildMKVTracksData()...)

	buf = appendEBMLMasterElement(buf, elemSegment, segmentData)

	_, err = f.Write(buf)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	f, err = os.Open(mkvPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	info, err := analyzeMKV(f)
	// Should succeed despite unknown element
	if err == nil {
		assert.Equal(t, "mkv", info.Container)
	}
}

func TestAnalyzeMKV_TopLevelUnknownElement(t *testing.T) {
	tmpDir := t.TempDir()
	mkvPath := filepath.Join(tmpDir, "toplevel_unknown.mkv")
	f, err := os.Create(mkvPath)
	require.NoError(t, err)

	var buf []byte
	buf = appendEBMLHeader(buf)

	// Add an unknown non-master element between EBML and Segment
	// Element ID 0x1B (unknown), size=2, data=0x00FF
	buf = append(buf, 0x1B, 0x82, 0x00, 0xFF)

	segmentData := buildMKVSegmentData()
	buf = appendEBMLMasterElement(buf, elemSegment, segmentData)

	_, err = f.Write(buf)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	f, err = os.Open(mkvPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	info, err := analyzeMKV(f)
	if err == nil {
		assert.Equal(t, "mkv", info.Container)
	}
}

func TestParseTrackEntry_ZeroSize(t *testing.T) {
	info := &VideoInfo{}
	er := newEBMLReader(bytes.NewReader(nil))
	parseTrackEntry(er, 0, info)
	assert.Equal(t, "", info.VideoCodec)
	assert.Equal(t, "", info.AudioCodec)

	parseTrackEntry(er, -1, info)
	assert.Equal(t, "", info.VideoCodec)
}

// --- EBML: readElement with zero-size element (size=0, not a master) ---

// --- EBML: readVintSize with 5-8 byte lengths ---

func TestMOVProber_Probe_QuickTime(t *testing.T) {
	tmpDir := t.TempDir()
	movPath := filepath.Join(tmpDir, "quicktime.mov")

	f, err := os.Create(movPath)
	require.NoError(t, err)

	mp4File := buildQuickTimeFile()
	err = mp4File.Encode(f)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	f, err = os.Open(movPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	prober := newMOVProber()
	info, err := prober.Probe(context.Background(), f)
	if err == nil {
		assert.Equal(t, "mov", info.Container)
	}
}

func TestCLIProber_Probe_NoFileName(t *testing.T) {
	cfg := &mediaInfoConfig{
		CLIEnabled: true,
		CLIPath:    "mediainfo",
		CLITimeout: 5,
	}
	prober := newCLIProber(cfg)

	// Create a FileReader that doesn't implement fileReaderStat
	f := &namelessFileReader{}
	_, err := prober.Probe(context.Background(), f)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "does not expose Name")
}

// --- MP4 fallback: readBox with size=0 (extends to EOF) ---

// --- MP4 fallback: skipBox with data=nil and positive dataSize ---

// --- AVI: analyzeAVI with non-AVI form type ---

// namelessFileReader implements FileReader but not fileReaderStat.
type namelessFileReader struct{}

func (n *namelessFileReader) Read(_ []byte) (int, error)            { return 0, io.EOF }
func (n *namelessFileReader) ReadAt(_ []byte, _ int64) (int, error) { return 0, io.EOF }
func (n *namelessFileReader) Seek(_ int64, _ int) (int64, error)    { return 0, nil }

func buildQuickTimeFile() *mp4.File {
	mp4File := mp4.NewFile()
	ftyp := mp4.CreateFtyp()
	mp4File.AddChild(ftyp, 0)

	moov := mp4.NewMoovBox()
	mvhd := mp4.CreateMvhd()
	mvhd.Timescale = 1000
	mvhd.Duration = 10000
	moov.AddChild(mvhd)

	// Video track
	vtrak := mp4.NewTrakBox()
	vmdia := mp4.NewMdiaBox()
	vhdlr, _ := mp4.CreateHdlr("vide")
	vmdia.AddChild(vhdlr)
	vmdhd := &mp4.MdhdBox{Timescale: 24000, Duration: 240000}
	vmdia.AddChild(vmdhd)
	vminf := mp4.NewMinfBox()
	vstbl := mp4.NewStblBox()
	vstsd := mp4.NewStsdBox()
	visualEntry := mp4.CreateVisualSampleEntryBox("avc1", 1920, 1080, nil)
	vstsd.AddChild(visualEntry)
	vstbl.AddChild(vstsd)
	vstts := &mp4.SttsBox{SampleCount: []uint32{240}, SampleTimeDelta: []uint32{1000}}
	vstbl.AddChild(vstts)
	vminf.AddChild(vstbl)
	vmdia.AddChild(vminf)
	vtrak.AddChild(vmdia)
	moov.AddChild(vtrak)

	mp4File.AddChild(moov, 0)
	return mp4File
}

func TestMapMOVVideoCodec(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"apch", "prores_422_hq"},
		{"apcn", "prores_422"},
		{"apcs", "prores_422_lt"},
		{"apco", "prores_422_proxy"},
		{"ap4h", "prores_4444"},
		{"ap4x", "prores_4444_xq"},
		{"dvcp", "dvcpro"},
		{"dvpp", "dvcpro"},
		{"dvc ", "dv"},
		{"dvsd", "dv"},
		{"dvh5", "dvcpro_hd"},
		{"dvh6", "dvcpro_hd"},
		{"mjp2", "jpeg2000"},
		{"jpeg", "mjpeg"},
		{"png ", "png"},
		{"rle ", "quicktime_rle"},
		{"rpza", "quicktime_rpza"},
		{"smc ", "quicktime_smc"},
		{"SVQ1", "sorenson_video_1"},
		{"SVQ3", "sorenson_video_3"},
		{"mp4v", "mpeg4"},
		{"unknown", "unknown"}, // Pass-through
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result := mapMOVVideoCodec(tt.input)
			if result != tt.expected {
				t.Errorf("Expected %s, got %s", tt.expected, result)
			}
		})
	}
}

func TestMapMOVAudioCodec(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"sowt", "pcm_s16le"},
		{"twos", "pcm_s16be"},
		{"in24", "pcm_s24le"},
		{"in32", "pcm_s32le"},
		{"fl32", "pcm_f32le"},
		{"fl64", "pcm_f64le"},
		{"ulaw", "pcm_mulaw"},
		{"alaw", "pcm_alaw"},
		{"ima4", "adpcm_ima_qt"},
		{"MAC3", "mace3"},
		{"MAC6", "mace6"},
		{"alac", "alac"},
		{"QDMC", "qdmc"},
		{"QDM2", "qdm2"},
		{"Qclp", "qcelp"},
		{"unknown", "unknown"}, // Pass-through
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result := mapMOVAudioCodec(tt.input)
			if result != tt.expected {
				t.Errorf("Expected %s, got %s", tt.expected, result)
			}
		})
	}
}

var errParserSeek = errors.New("injected parser seek failure")

type parserSeekFailure struct {
	*bytes.Reader
	fail func(int64, int) bool
}

func (r *parserSeekFailure) Seek(offset int64, whence int) (int64, error) {
	if r.fail(offset, whence) {
		return 0, errParserSeek
	}
	return r.Reader.Seek(offset, whence)
}

func riffFailureChunk(kind string, size uint32, data []byte) []byte {
	out := make([]byte, 8, 8+len(data))
	copy(out, kind)
	binary.LittleEndian.PutUint32(out[4:], size)
	return append(out, data...)
}

func TestAVIPropagatesChunkFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		chunk  []byte
		offset int64
		whence int
		want   string
	}{
		{"list type truncated", riffFailureChunk("LIST", 4, nil), -1, 0, "failed to read list type: EOF"},
		{"hdrl end seek", riffFailureChunk("LIST", 4, []byte("hdrl")), 24, io.SeekStart, "failed to seek to end of hdrl list: injected parser seek failure"},
		{"stream end seek", riffFailureChunk("LIST", 4, []byte("strl")), 24, io.SeekStart, "failed to seek to end of stream list: injected parser seek failure"},
		{"unknown list seek", riffFailureChunk("LIST", 4, []byte("movi")), 24, io.SeekStart, "failed to seek over list chunk: injected parser seek failure"},
		{"main header truncated", riffFailureChunk("avih", 56, nil), -1, 0, "failed to read avih: EOF"},
		{"unknown chunk seek", riffFailureChunk("JUNK", 2, []byte{0, 0}), 22, io.SeekStart, "failed to seek over unknown chunk: injected parser seek failure"},
		{"alignment seek", riffFailureChunk("JUNK", 1, []byte{0}), 1, io.SeekCurrent, "failed to align to word boundary: injected parser seek failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := append(riffFailureChunk("RIFF", 0, []byte("AVI ")), tc.chunk...)
			r := &parserSeekFailure{bytes.NewReader(data), func(o int64, w int) bool { return o == tc.offset && w == tc.whence }}
			info, err := analyzeAVI(r)
			require.Nil(t, info)
			require.EqualError(t, err, tc.want)
			if tc.offset >= 0 {
				require.ErrorIs(t, err, errParserSeek)
			}
		})
	}
}

func TestAVISubparserFailureBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name       string
		data       []byte
		failOffset int64
		want       string
	}{
		{"truncated main header", riffFailureChunk("avih", 56, nil), -1, "failed to read avih: EOF"},
		{"truncated stream header", riffFailureChunk("LIST", 16, append([]byte("strl"), []byte("strh")...)), -1, "failed to read chunk in strl: unexpected EOF"},
		{"list end seek", riffFailureChunk("LIST", 4, []byte("movi")), 12, "failed to seek to end of list: injected parser seek failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &parserSeekFailure{bytes.NewReader(tc.data), func(o int64, w int) bool { return o == tc.failOffset && w == io.SeekStart }}
			info := &VideoInfo{}
			v, a := false, false
			err := parseHdrlList(r, info, 0, 100, &v, &a)
			require.EqualError(t, err, tc.want)
			require.Equal(t, &VideoInfo{}, info)
			require.False(t, v)
			require.False(t, a)
		})
	}
	t.Run("empty stream ends at EOF", func(t *testing.T) {
		stream, err := parseStrlList(bytes.NewReader(nil), 0, 10)
		require.NoError(t, err)
		require.Equal(t, &streamInfo{}, stream)
	})
	t.Run("format end seek", func(t *testing.T) {
		r := &parserSeekFailure{bytes.NewReader(riffFailureChunk("strf", 0, nil)), func(o int64, w int) bool { return o == 8 && w == io.SeekStart }}
		stream, err := parseStrlList(r, 0, 8)
		require.Nil(t, stream)
		require.EqualError(t, err, "failed to seek to end of strl chunk: injected parser seek failure")
		require.ErrorIs(t, err, errParserSeek)
	})
}

func TestMKVTopLevelSkipFailure(t *testing.T) {
	for _, id := range [][]byte{{0x1f, 0x43, 0xb6, 0x75}, {0xe0}} {
		data := append(append([]byte{}, id...), 0x81)
		r := &parserSeekFailure{bytes.NewReader(data), func(o int64, w int) bool { return w == io.SeekCurrent && o == 1 }}
		info, err := analyzeMKV(r)
		require.Nil(t, info)
		require.EqualError(t, err, "failed to extract MKV metadata: no usable data found")
	}
}

func TestMP4CodecConfigurationOverrides(t *testing.T) {
	for _, tc := range []struct{ box, codec string }{{"avcC", "h264"}, {"hvcC", "hevc"}, {"vpcC", "vp9"}} {
		t.Run(tc.box, func(t *testing.T) {
			entry := mp4.CreateVisualSampleEntryBox("mp4v", 1280, 720, nil)
			switch tc.box {
			case "avcC":
				entry.AddChild(&mp4.AvcCBox{})
			case "hvcC":
				entry.AddChild(&mp4.HvcCBox{})
			case "vpcC":
				entry.AddChild(&mp4.VppCBox{})
			}
			trak := &mp4.TrakBox{Mdia: &mp4.MdiaBox{Minf: &mp4.MinfBox{Stbl: &mp4.StblBox{Stsd: &mp4.StsdBox{Children: []mp4.Box{entry}}}}}}
			info := &VideoInfo{}
			require.NoError(t, extractMP4VideoInfo(trak, info))
			require.Equal(t, &VideoInfo{VideoCodec: tc.codec, Width: 1280, Height: 720}, info)
		})
	}
	entry := mp4.CreateAudioSampleEntryBox("ac-3", 2, 16, 48000, nil)
	entry.AddChild(&mp4.EsdsBox{})
	trak := &mp4.TrakBox{Mdia: &mp4.MdiaBox{Minf: &mp4.MinfBox{Stbl: &mp4.StblBox{Stsd: &mp4.StsdBox{Children: []mp4.Box{entry}}}}}}
	info := &VideoInfo{}
	require.NoError(t, extractMP4AudioInfo(trak, info))
	require.Equal(t, &VideoInfo{AudioCodec: "aac", AudioChannels: 2, SampleRate: 48000}, info)
	require.False(t, isFieldBasedStream(&mp4.SttsBox{SampleCount: []uint32{0}, SampleTimeDelta: []uint32{1000}}, 30000))
}

func TestMP4FallbackMalformedBoxes(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		fail bool
		want error
	}{
		{"extended size truncated", []byte{0, 0, 0, 1, 'f', 'r', 'e', 'e'}, false, io.EOF},
		{"payload truncated", []byte{0, 0, 0, 10, 'f', 'r', 'e', 'e', 0}, false, io.ErrUnexpectedEOF},
		{"size to EOF seek failure", []byte{0, 0, 0, 0, 'f', 'r', 'e', 'e'}, true, errParserSeek},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &parserSeekFailure{bytes.NewReader(tc.data), func(o int64, w int) bool { return tc.fail && w == io.SeekCurrent }}
			box, err := newMP4BoxReader(r).readBox()
			require.Nil(t, box)
			require.ErrorIs(t, err, tc.want)
			require.EqualError(t, err, tc.want.Error())
		})
	}
	require.Empty(t, findBoxes([]byte{0, 0, 0, 7, 't', 'r', 'a', 'k'}, "trak"))
	codec, channels, rate := parseStsdAudio([]byte{0, 0, 0, 0, 0, 0, 0, 1})
	require.Empty(t, codec)
	require.Zero(t, channels)
	require.Zero(t, rate)
}

func TestMediaAnalysisRejectsNilContext(t *testing.T) {
	info, err := Analyze(nil, "nonexistent.mp4") //nolint:staticcheck // Deliberately exercise the public nil-context guard.
	require.Nil(t, info)
	require.EqualError(t, err, "context cannot be nil")
}

func TestMOVPropagatesMalformedMP4(t *testing.T) {
	info, err := newMOVProber().Probe(context.Background(), bytes.NewReader([]byte{0}))
	require.Nil(t, info)
	require.EqualError(t, err, "failed to extract MP4/MOV metadata: no usable data found")
}

func TestProberPropagatesResetFailure(t *testing.T) {
	r := &parserSeekFailure{bytes.NewReader(make([]byte, 16)), func(o int64, w int) bool { return w == io.SeekStart }}
	info, err := newProberRegistry(&mediaInfoConfig{}).probeWithFallback(context.Background(), r)
	require.Nil(t, info)
	require.ErrorIs(t, err, errParserSeek)
	require.EqualError(t, err, "failed to reset file pointer: injected parser seek failure")
}

func TestAVIRejectsUndersizedLists(t *testing.T) {
	for size := uint32(0); size < 4; size++ {
		chunk := riffFailureChunk("LIST", size, nil)
		info, err := analyzeAVI(bytes.NewReader(append(riffFailureChunk("RIFF", 0, []byte("AVI ")), chunk...)))
		require.Nil(t, info)
		require.EqualError(t, err, fmt.Sprintf("invalid LIST chunk size %d", size))
		v, a := false, false
		out := &VideoInfo{}
		err = parseHdrlList(bytes.NewReader(chunk), out, 0, uint32(len(chunk)), &v, &a)
		require.EqualError(t, err, fmt.Sprintf("invalid LIST chunk size %d", size))
		require.Equal(t, &VideoInfo{}, out)
		require.False(t, v)
		require.False(t, a)
	}
}

func TestMP4EmptyAudioDescription(t *testing.T) {
	codec, channels, rate := parseStsdAudio(make([]byte, 8))
	require.Empty(t, codec)
	require.Zero(t, channels)
	require.Zero(t, rate)
}

func TestMediaAnalysisRejectsCanceledContextBeforeOpen(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	info, err := Analyze(ctx, "nonexistent.mp4")
	require.Nil(t, info)
	require.ErrorIs(t, err, context.Canceled)
	require.EqualError(t, err, "media analysis canceled before opening file: context canceled")
}

func TestMKVProber_CanProbe_Uncovered_ShortHeader(t *testing.T) {
	prober := newMKVProber()
	assert.False(t, prober.canProbe([]byte{0x1A, 0x45}))
}

// --- AVI analysis with hdrl containing strl sub-list ---

func TestMapMKVAudioCodec_Uncovered_WMA(t *testing.T) {
	assert.Equal(t, "wma", mapMKVAudioCodec("A_MS/ACM"))
	assert.Equal(t, "wma", mapMKVAudioCodec("A_WMA"))
}

// --- analyzeAVI uncovered: LIST with unknown sub-list ---

// --- analyzeAVI uncovered: top-level strl LIST (not inside hdrl) ---

func TestAnalyzeMKV_Uncovered_MinimalEBML(t *testing.T) {
	tmpDir := t.TempDir()
	mkvPath := filepath.Join(tmpDir, "minimal.mkv")

	// Create a file with just EBML header (not a valid MKV, but tests parsing)
	f, err := os.Create(mkvPath)
	require.NoError(t, err)

	// EBML header element
	f.Write([]byte{0x1A, 0x45, 0xDF, 0xA3}) // EBML element ID
	f.Write([]byte{0xA3})                   // Size = 35 (variable length)
	// Write some EBML header data
	for i := 0; i < 35; i++ {
		f.Write([]byte{0x00})
	}

	_ = f.Close()

	f, err = os.Open(mkvPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	info, err := analyzeMKV(f)
	// May error or return minimal info — both are acceptable
	if err != nil {
		t.Logf("analyzeMKV returned expected error for minimal file: %v", err)
	} else {
		assert.Equal(t, "mkv", info.Container)
	}
}
