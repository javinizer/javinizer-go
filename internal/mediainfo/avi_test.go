package mediainfo

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func createTestAVI(t *testing.T, tmpDir, videoCodec string, audioTag uint16) string {
	t.Helper()
	p := filepath.Join(tmpDir, "test.avi")
	f, err := os.Create(p)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	writeAVIRIFFHeader(t, f, 10000)
	writeAVILISTHeader(t, f, "hdrl", 68)
	writeAVIHdrChunk(t, f, 33333, 1000000, 300, 2, 1920, 1080)
	writeAVILISTHeader(t, f, "strl", 108)
	cc := (videoCodec + "\x00\x00\x00\x00")[:4]
	writeAVIVideoStream(t, f, cc, cc, 1, 30, 300, 1920, 1080)
	writeAVILISTHeader(t, f, "strl", 86)
	writeAVIAudioStream(t, f, 1, 44100, 441000, audioTag, 2, 44100, 176400, 4, 16)
	return p
}

func TestAVIProber_ProbeErrors(t *testing.T) {
	prober := newAVIProber()
	assert.False(t, prober.canProbe([]byte{0}))
	for _, tc := range []struct {
		data []byte
		want string
	}{
		{[]byte("XXXX\x00\x00\x00\x00AVI "), "invalid RIFF signature"},
		{[]byte("RIFF\x00\x00\x00\x00WAVE"), "not an AVI file"},
	} {
		_, err := prober.Probe(context.Background(), openTempFile(t, "bad.avi", tc.data))
		require.ErrorContains(t, err, tc.want)
	}
	_, err := analyzeAVI(bytes.NewReader(nil))
	assert.Error(t, err)
	_, err = analyzeAVI(&seekErrorReader{})
	assert.ErrorContains(t, err, "seek failed")
	_, err = analyzeAVI(bytes.NewReader(makeRIFFChunk("RIFF", 100, []byte("AV"))))
	assert.Error(t, err)
}

func TestMapAVICodecs(t *testing.T) {
	for _, tc := range [][2]string{
		{"avc1", "h264"}, {"AVC1", "h264"}, {"H264", "h264"}, {"x264", "h264"}, {"hevc", "h265"}, {"HEVC", "h265"}, {"hvc1", "h265"},
		{"XVID", "xvid"}, {"xvid", "xvid"}, {"DIVX", "divx"}, {"divx", "divx"}, {"DX50", "divx"}, {"MP42", "mpeg4"}, {"mp42", "mpeg4"},
		{"MPG4", "mpeg4"}, {"MP43", "mpeg4_v3"}, {"WMV1", "wmv1"}, {"WMV2", "wmv2"}, {"WMV3", "wmv3"}, {"VP80", "vp8"}, {"VP90", "vp9"},
		{"MJPG", "mjpeg"}, {"JPEG", "mjpeg"}, {"dvsd", "dv"}, {"DVSD", "dv"}, {"FFV1", "ffv1"}, {"", "unknown"}, {"ZZZZ", "ZZZZ"}, {"H264\x00\x00", "h264"},
	} {
		assert.Equal(t, tc[1], mapAVIVideoCodec(tc[0]), tc[0])
	}
	for _, tc := range []struct {
		in   uint16
		want string
	}{
		{0x0001, "pcm"}, {0x0002, "adpcm"}, {0x0003, "pcm_float"}, {0x0050, "mp2"}, {0x0055, "mp3"}, {0x0161, "wmav1"},
		{0x0162, "wmav2"}, {0x0163, "wmav3"}, {0x2000, "ac3"}, {0x2001, "dts"}, {0x00FF, "aac"}, {0xFFFE, "aac"},
		{0x0674, "vorbis"}, {0x6750, "opus"}, {0xF1AC, "flac"}, {0x9999, "unknown"},
	} {
		assert.Equal(t, tc.want, mapAVIAudioCodec(tc.in), "0x%04x", tc.in)
	}
}

func TestAnalyzeAVI_Structures(t *testing.T) {
	p := filepath.Join(t.TempDir(), "neg.avi")
	f, err := os.Create(p)
	require.NoError(t, err)
	writeAVIRIFFHeader(t, f, 10000)
	writeAVILISTHeader(t, f, "hdrl", 68)
	writeAVIHdrChunk(t, f, 33333, 1000000, 100, 1, 640, 480)
	writeAVILISTHeader(t, f, "strl", 100)
	writeAVIVideoStream(t, f, "XVID", "XVID", 1, 30, 100, 640, -480)
	require.NoError(t, f.Close())
	rf, err := os.Open(p)
	require.NoError(t, err)
	defer func() { _ = rf.Close() }()
	info, err := analyzeAVI(rf)
	require.NoError(t, err)
	assert.Equal(t, []any{"avi", 640, 480}, []any{info.Container, info.Width, info.Height})

	avih, vstrh, vstrf, astrh, astrf := make([]byte, 56), make([]byte, 56), make([]byte, 40), make([]byte, 56), make([]byte, 18)
	binary.LittleEndian.PutUint32(avih[0:4], 33333)
	binary.LittleEndian.PutUint32(avih[16:20], 100)
	binary.LittleEndian.PutUint32(avih[24:28], 2)
	binary.LittleEndian.PutUint32(avih[32:36], 1920)
	binary.LittleEndian.PutUint32(avih[36:40], 1080)
	copy(vstrh[0:8], "vidsH264")
	binary.LittleEndian.PutUint32(vstrh[20:24], 1)
	binary.LittleEndian.PutUint32(vstrh[24:28], 30)
	binary.LittleEndian.PutUint32(vstrh[32:36], 100)
	binary.LittleEndian.PutUint32(vstrf[0:4], 40)
	binary.LittleEndian.PutUint32(vstrf[4:8], 1920)
	binary.LittleEndian.PutUint32(vstrf[8:12], 1080)
	binary.LittleEndian.PutUint16(vstrf[12:14], 1)
	binary.LittleEndian.PutUint16(vstrf[14:16], 24)
	copy(vstrf[16:20], "H264")
	copy(astrh[0:4], "auds")
	binary.LittleEndian.PutUint32(astrh[20:24], 1)
	binary.LittleEndian.PutUint32(astrh[24:28], 48000)
	binary.LittleEndian.PutUint16(astrf[0:2], 0x00FF)
	binary.LittleEndian.PutUint16(astrf[2:4], 2)
	binary.LittleEndian.PutUint32(astrf[4:8], 48000)
	binary.LittleEndian.PutUint32(astrf[8:12], 192000)
	binary.LittleEndian.PutUint16(astrf[12:14], 4)
	binary.LittleEndian.PutUint16(astrf[14:16], 16)
	hdrl := append(riffDataChunk("avih", avih), riffListChunk("strl", append(riffDataChunk("strh", vstrh), riffDataChunk("strf", vstrf)...))...)
	hdrl = append(hdrl, riffListChunk("strl", append(riffDataChunk("strh", astrh), riffDataChunk("strf", astrf)...))...)
	list := riffListChunk("hdrl", hdrl)
	info, err = analyzeAVI(bytes.NewReader(append(makeRIFFChunk("RIFF", uint32(4+len(list)), []byte("AVI ")), list...)))
	require.NoError(t, err)
	assert.Equal(t, 1920, info.Width)

	avih2 := make([]byte, 56)
	binary.LittleEndian.PutUint32(avih2[0:4], 40000)
	binary.LittleEndian.PutUint32(avih2[16:20], 100)
	binary.LittleEndian.PutUint32(avih2[32:36], 640)
	binary.LittleEndian.PutUint32(avih2[36:40], 480)
	data := append(append(makeRIFFChunk("RIFF", 0, []byte("AVI ")), makeRIFFChunk("avih", 56, avih2)...), makeRIFFChunk("JUNK", 16, make([]byte, 16))...)
	info, err = analyzeAVI(bytes.NewReader(data))
	require.NoError(t, err)
	assert.Equal(t, 640, info.Width)

	cfgInfo, err := analyzeWithConfig(context.Background(), createTestAVI(t, t.TempDir(), "H264", 0x0055), nil)
	require.NoError(t, err)
	assert.Greater(t, cfgInfo.AspectRatio, 0.0)
}

func TestAVI_ErrorAndAlignmentBoundaries(t *testing.T) {
	p := filepath.Join(t.TempDir(), "strl_odd.avi")
	f, err := os.Create(p)
	require.NoError(t, err)
	writeAVILISTHeader(t, f, "strl", 73)
	writeAVIStrhChunk(t, f, "vids", []byte("H264"), 1, 30, 100, 640, 480)
	writeBytes(t, f, []byte("JUNK"))
	writeLE(t, f, uint32(5))
	writeBytes(t, f, []byte("12345\x00"))
	require.NoError(t, f.Close())
	rf, err := os.Open(p)
	require.NoError(t, err)
	defer func() { _ = rf.Close() }()
	_, _ = rf.Seek(12, 0)
	stream, err := parseStrlList(rf, 12, 73)
	require.NoError(t, err)
	assert.True(t, stream.isVideo)

	var vf, af bool
	hdrlOdd := riffDataChunk("JUNK", []byte("1234567"))
	require.NoError(t, parseHdrlList(bytes.NewReader(hdrlOdd), &VideoInfo{}, 0, uint32(len(hdrlOdd)), &vf, &af))
	require.NoError(t, parseHdrlList(bytes.NewReader(nil), &VideoInfo{}, 0, 10, &vf, &af))
	err = parseHdrlList(bytes.NewReader([]byte("avih")), &VideoInfo{}, 0, 16, &vf, &af)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.Contains(t, err.Error(), "failed to read chunk in hdrl")

	for _, b := range [][]byte{
		append(makeRIFFChunk("RIFF", 1000, []byte("AVI ")), []byte("LI")...),
		append(makeRIFFChunk("RIFF", 1000, []byte("AVI ")), makeRIFFChunk("LIST", 8, append([]byte("strl"), makeRIFFChunk("strh", 48, nil)...))...),
		append(makeRIFFChunk("RIFF", 0xFFFF, []byte("AVI ")), makeRIFFChunk("LIST", 20, append([]byte("hdrl"), makeRIFFChunk("LIST", 8, []byte("st"))...))...),
	} {
		_, err = analyzeAVI(bytes.NewReader(b))
		require.Error(t, err)
	}

	vbuf := append(makeRIFFChunk("strh", 48, append([]byte("vidsH264"), make([]byte, 48)...)), makeRIFFChunk("strf", 40, make([]byte, 8))...)
	_, err = parseStrlList(bytes.NewReader(vbuf), 0, uint32(len(vbuf)))
	require.ErrorContains(t, err, "BITMAPINFOHEADER")
	abuf := append(makeRIFFChunk("strh", 48, append([]byte("auds\x00\x00\x00\x00"), make([]byte, 48)...)), makeRIFFChunk("strf", 18, make([]byte, 4))...)
	_, err = parseStrlList(bytes.NewReader(abuf), 0, uint32(len(abuf)))
	require.ErrorContains(t, err, "WAVEFORMATEX")

	for _, tc := range []struct {
		chunk  []byte
		offset int64
		whence int
		want   string
	}{
		{makeRIFFChunk("LIST", 4, nil), -1, 0, "failed to read list type: EOF"},
		{makeRIFFChunk("LIST", 4, []byte("hdrl")), 24, io.SeekStart, "failed to seek to end of hdrl list: injected parser seek failure"},
		{makeRIFFChunk("LIST", 4, []byte("strl")), 24, io.SeekStart, "failed to seek to end of stream list: injected parser seek failure"},
		{makeRIFFChunk("LIST", 4, []byte("movi")), 24, io.SeekStart, "failed to seek over list chunk: injected parser seek failure"},
		{makeRIFFChunk("avih", 56, nil), -1, 0, "failed to read avih: EOF"},
		{makeRIFFChunk("JUNK", 2, []byte{0, 0}), 22, io.SeekStart, "failed to seek over unknown chunk: injected parser seek failure"},
		{makeRIFFChunk("JUNK", 1, []byte{0}), 1, io.SeekCurrent, "failed to align to word boundary: injected parser seek failure"},
	} {
		data := append(makeRIFFChunk("RIFF", 0, []byte("AVI ")), tc.chunk...)
		info, err := analyzeAVI(&parserSeekFailure{bytes.NewReader(data), func(o int64, w int) bool { return o == tc.offset && w == tc.whence }})
		require.Nil(t, info)
		require.EqualError(t, err, tc.want)
		if tc.offset >= 0 {
			require.ErrorIs(t, err, errParserSeek)
		}
	}

	for _, tc := range []struct {
		data       []byte
		failOffset int64
		want       string
	}{
		{makeRIFFChunk("avih", 56, nil), -1, "failed to read avih: EOF"},
		{makeRIFFChunk("LIST", 16, append([]byte("strl"), []byte("strh")...)), -1, "failed to read chunk in strl: unexpected EOF"},
		{makeRIFFChunk("LIST", 4, []byte("movi")), 12, "failed to seek to end of list: injected parser seek failure"},
	} {
		r := &parserSeekFailure{bytes.NewReader(tc.data), func(o int64, w int) bool { return o == tc.failOffset && w == io.SeekStart }}
		require.EqualError(t, parseHdrlList(r, &VideoInfo{}, 0, 100, &vf, &af), tc.want)
	}

	var avihBuf, strhBuf bytes.Buffer
	avihBuf.WriteString("avih")
	_ = binary.Write(&avihBuf, binary.LittleEndian, uint32(60))
	_ = binary.Write(&avihBuf, binary.LittleEndian, aviMainHeader{Width: 1920, Height: 1080})
	avihBuf.Write([]byte{0, 0, 0, 0})
	require.ErrorContains(t, parseHdrlList(&seekFailFileReader{Reader: bytes.NewReader(avihBuf.Bytes()), failSeekAfter: 2}, &VideoInfo{}, 0, uint32(avihBuf.Len()), &vf, &af), "failed to seek to end of avih")
	strhBuf.WriteString("strh")
	_ = binary.Write(&strhBuf, binary.LittleEndian, uint32(64))
	_ = binary.Write(&strhBuf, binary.LittleEndian, aviStreamHeader{Type: [4]byte{'v', 'i', 'd', 's'}})
	strhBuf.Write(make([]byte, 8))
	_, err = parseStrlList(&seekFailFileReader{Reader: bytes.NewReader(strhBuf.Bytes()), failSeekAfter: 2}, 0, uint32(strhBuf.Len()))
	require.ErrorContains(t, err, "failed to seek to end of strh")
	stream, err = parseStrlList(bytes.NewReader(nil), 0, 10)
	require.NoError(t, err)
	require.Equal(t, &streamInfo{}, stream)
	_, err = parseStrlList(&parserSeekFailure{bytes.NewReader(makeRIFFChunk("strf", 0, nil)), func(o int64, w int) bool { return o == 8 && w == io.SeekStart }}, 0, 8)
	require.EqualError(t, err, "failed to seek to end of strl chunk: injected parser seek failure")

	for size := uint32(0); size < 4; size++ {
		chunk := makeRIFFChunk("LIST", size, nil)
		_, err := analyzeAVI(bytes.NewReader(append(makeRIFFChunk("RIFF", 0, []byte("AVI ")), chunk...)))
		require.EqualError(t, err, fmt.Sprintf("invalid LIST chunk size %d", size))
		require.EqualError(t, parseHdrlList(bytes.NewReader(chunk), &VideoInfo{}, 0, uint32(len(chunk)), &vf, &af), fmt.Sprintf("invalid LIST chunk size %d", size))
	}
}
