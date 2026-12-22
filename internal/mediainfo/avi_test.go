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

func createTestAVI(t *testing.T, tmpDir, videoCodec string, audioFormatTag uint16) string {
	t.Helper()
	p := filepath.Join(tmpDir, "test.avi")
	f, err := os.Create(p)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	writeAVIRIFFHeader(t, f, 10000)
	writeAVILISTHeader(t, f, "hdrl", 4+8+56)
	writeAVIHdrChunk(t, f, 33333, 1000000, 300, 2, 1920, 1080)
	writeAVILISTHeader(t, f, "strl", 4+8+48+8+40)
	fourCC := videoCodec
	if len(fourCC) < 4 {
		fourCC += string(make([]byte, 4-len(fourCC)))
	} else if len(fourCC) > 4 {
		fourCC = fourCC[:4]
	}
	writeAVIVideoStream(t, f, fourCC, fourCC, 1, 30, 300, 1920, 1080)
	writeAVILISTHeader(t, f, "strl", 4+8+48+8+18)
	writeAVIAudioStream(t, f, 1, 44100, 441000, audioFormatTag, 2, 44100, 176400, 4, 16)
	return p
}

func TestAVIProber_ProbeErrors(t *testing.T) {
	prober := newAVIProber()
	assert.False(t, prober.canProbe([]byte{0}))
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{"invalid RIFF", []byte("XXXX\x00\x00\x00\x00AVI "), "invalid RIFF signature"},
		{"not AVI", []byte("RIFF\x00\x00\x00\x00WAVE"), "not an AVI file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := prober.Probe(context.Background(), openTempFile(t, "bad.avi", tc.data))
			require.ErrorContains(t, err, tc.want)
		})
	}
	_, err := analyzeAVI(bytes.NewReader(nil))
	assert.Error(t, err)
	_, err = analyzeAVI(&seekErrorReader{})
	assert.ErrorContains(t, err, "seek failed")
	_, err = analyzeAVI(bytes.NewReader(append(makeRIFFChunk("RIFF", 100, []byte("AV")), nil...)))
	assert.Error(t, err)
}

func TestMapAVICodecs(t *testing.T) {
	t.Run("video", func(t *testing.T) {
		for _, tc := range []struct{ in, want string }{
			{"avc1", "h264"}, {"AVC1", "h264"}, {"H264", "h264"}, {"x264", "h264"},
			{"hevc", "h265"}, {"HEVC", "h265"}, {"hvc1", "h265"},
			{"XVID", "xvid"}, {"xvid", "xvid"}, {"DIVX", "divx"}, {"divx", "divx"}, {"DX50", "divx"},
			{"MP42", "mpeg4"}, {"mp42", "mpeg4"}, {"MPG4", "mpeg4"}, {"MP43", "mpeg4_v3"},
			{"WMV1", "wmv1"}, {"WMV2", "wmv2"}, {"WMV3", "wmv3"}, {"VP80", "vp8"}, {"VP90", "vp9"},
			{"MJPG", "mjpeg"}, {"JPEG", "mjpeg"}, {"dvsd", "dv"}, {"DVSD", "dv"}, {"FFV1", "ffv1"},
			{"", "unknown"}, {"ZZZZ", "ZZZZ"}, {"H264\x00\x00", "h264"},
		} {
			assert.Equal(t, tc.want, mapAVIVideoCodec(tc.in), tc.in)
		}
	})
	t.Run("audio", func(t *testing.T) {
		for _, tc := range []struct {
			in   uint16
			want string
		}{
			{0x0001, "pcm"}, {0x0002, "adpcm"}, {0x0003, "pcm_float"}, {0x0050, "mp2"}, {0x0055, "mp3"},
			{0x0161, "wmav1"}, {0x0162, "wmav2"}, {0x0163, "wmav3"}, {0x2000, "ac3"}, {0x2001, "dts"},
			{0x00FF, "aac"}, {0xFFFE, "aac"}, {0x0674, "vorbis"}, {0x6750, "opus"}, {0xF1AC, "flac"}, {0x9999, "unknown"},
		} {
			assert.Equal(t, tc.want, mapAVIAudioCodec(tc.in), "0x%04x", tc.in)
		}
	})
}

func TestAnalyzeAVI_Structures(t *testing.T) {
	t.Run("negative height", func(t *testing.T) {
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
		assert.Equal(t, "avi", info.Container)
		assert.Equal(t, 640, info.Width)
		assert.Equal(t, 480, info.Height)
	})

	t.Run("hdrl with nested video and audio strl", func(t *testing.T) {
		avih := make([]byte, 56)
		binary.LittleEndian.PutUint32(avih[0:4], 33333)
		binary.LittleEndian.PutUint32(avih[16:20], 100)
		binary.LittleEndian.PutUint32(avih[24:28], 2)
		binary.LittleEndian.PutUint32(avih[32:36], 1920)
		binary.LittleEndian.PutUint32(avih[36:40], 1080)
		vstrh := make([]byte, 56)
		copy(vstrh[0:4], "vids")
		copy(vstrh[4:8], "H264")
		binary.LittleEndian.PutUint32(vstrh[20:24], 1)
		binary.LittleEndian.PutUint32(vstrh[24:28], 30)
		binary.LittleEndian.PutUint32(vstrh[32:36], 100)
		vstrf := make([]byte, 40)
		binary.LittleEndian.PutUint32(vstrf[0:4], 40)
		binary.LittleEndian.PutUint32(vstrf[4:8], 1920)
		binary.LittleEndian.PutUint32(vstrf[8:12], 1080)
		binary.LittleEndian.PutUint16(vstrf[12:14], 1)
		binary.LittleEndian.PutUint16(vstrf[14:16], 24)
		copy(vstrf[16:20], "H264")
		astrh := make([]byte, 56)
		copy(astrh[0:4], "auds")
		binary.LittleEndian.PutUint32(astrh[20:24], 1)
		binary.LittleEndian.PutUint32(astrh[24:28], 48000)
		astrf := make([]byte, 18)
		binary.LittleEndian.PutUint16(astrf[0:2], 0x00FF)
		binary.LittleEndian.PutUint16(astrf[2:4], 2)
		binary.LittleEndian.PutUint32(astrf[4:8], 48000)
		binary.LittleEndian.PutUint32(astrf[8:12], 192000)
		binary.LittleEndian.PutUint16(astrf[12:14], 4)
		binary.LittleEndian.PutUint16(astrf[14:16], 16)
		hdrl := riffDataChunk("avih", avih)
		hdrl = append(hdrl, riffListChunk("strl", append(riffDataChunk("strh", vstrh), riffDataChunk("strf", vstrf)...))...)
		hdrl = append(hdrl, riffListChunk("strl", append(riffDataChunk("strh", astrh), riffDataChunk("strf", astrf)...))...)
		list := riffListChunk("hdrl", hdrl)
		data := append(makeRIFFChunk("RIFF", uint32(4+len(list)), []byte("AVI ")), list...)
		info, err := analyzeAVI(bytes.NewReader(data))
		require.NoError(t, err)
		assert.Equal(t, 1920, info.Width)
	})

	t.Run("unknown top-level chunk and aspect ratio", func(t *testing.T) {
		avih := make([]byte, 56)
		binary.LittleEndian.PutUint32(avih[0:4], 40000)
		binary.LittleEndian.PutUint32(avih[16:20], 100)
		binary.LittleEndian.PutUint32(avih[32:36], 640)
		binary.LittleEndian.PutUint32(avih[36:40], 480)
		data := append(makeRIFFChunk("RIFF", 0, []byte("AVI ")), makeRIFFChunk("avih", 56, avih)...)
		data = append(data, makeRIFFChunk("JUNK", 16, make([]byte, 16))...)
		info, err := analyzeAVI(bytes.NewReader(data))
		require.NoError(t, err)
		assert.Equal(t, 640, info.Width)

		aviPath := createTestAVI(t, t.TempDir(), "H264", 0x0055)
		cfgInfo, err := analyzeWithConfig(context.Background(), aviPath, nil)
		require.NoError(t, err)
		assert.Greater(t, cfgInfo.AspectRatio, 0.0)
	})
}

func TestAVI_ErrorAndAlignmentBoundaries(t *testing.T) {
	t.Run("odd-size chunk alignment", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "strl_odd.avi")
		f, err := os.Create(p)
		require.NoError(t, err)
		strlSize := uint32(4 + 8 + 48 + 8 + 5)
		writeAVILISTHeader(t, f, "strl", strlSize)
		writeAVIStrhChunk(t, f, "vids", []byte("H264"), 1, 30, 100, 640, 480)
		writeBytes(t, f, []byte("JUNK"))
		writeLE(t, f, uint32(5))
		writeBytes(t, f, []byte("12345\x00"))
		require.NoError(t, f.Close())
		rf, err := os.Open(p)
		require.NoError(t, err)
		defer func() { _ = rf.Close() }()
		_, _ = rf.Seek(12, 0)
		stream, err := parseStrlList(rf, 12, strlSize)
		require.NoError(t, err)
		assert.True(t, stream.isVideo)

		var vf, af bool
		hdrlOdd := riffDataChunk("JUNK", []byte("1234567"))
		require.NoError(t, parseHdrlList(bytes.NewReader(hdrlOdd), &VideoInfo{}, 0, uint32(len(hdrlOdd)), &vf, &af))
	})

	t.Run("truncated headers and strf reads", func(t *testing.T) {
		var vf, af bool
		require.NoError(t, parseHdrlList(bytes.NewReader(nil), &VideoInfo{}, 0, 10, &vf, &af))
		err := parseHdrlList(bytes.NewReader([]byte("avih")), &VideoInfo{}, 0, 16, &vf, &af)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.Contains(t, err.Error(), "failed to read chunk in hdrl")

		_, err = analyzeAVI(bytes.NewReader(append(makeRIFFChunk("RIFF", 1000, []byte("AVI ")), []byte("LI")...)))
		require.Error(t, err)

		badStrl := append(makeRIFFChunk("RIFF", 1000, []byte("AVI ")), makeRIFFChunk("LIST", 8, append([]byte("strl"), makeRIFFChunk("strh", 48, nil)...))...)
		_, err = analyzeAVI(bytes.NewReader(badStrl))
		require.Error(t, err)

		badHdrl := append(makeRIFFChunk("RIFF", 0xFFFF, []byte("AVI ")), makeRIFFChunk("LIST", 20, append([]byte("hdrl"), makeRIFFChunk("LIST", 8, []byte("st"))...))...)
		_, err = analyzeAVI(bytes.NewReader(badHdrl))
		require.Error(t, err)

		var vbuf bytes.Buffer
		vbuf.Write(makeRIFFChunk("strh", 48, append([]byte("vidsH264"), make([]byte, 48)...)))
		vbuf.Write(makeRIFFChunk("strf", 40, make([]byte, 8)))
		_, err = parseStrlList(bytes.NewReader(vbuf.Bytes()), 0, uint32(vbuf.Len()))
		require.ErrorContains(t, err, "BITMAPINFOHEADER")

		var abuf bytes.Buffer
		abuf.Write(makeRIFFChunk("strh", 48, append([]byte("auds\x00\x00\x00\x00"), make([]byte, 48)...)))
		abuf.Write(makeRIFFChunk("strf", 18, make([]byte, 4)))
		_, err = parseStrlList(bytes.NewReader(abuf.Bytes()), 0, uint32(abuf.Len()))
		require.ErrorContains(t, err, "WAVEFORMATEX")
	})

	t.Run("chunk and subparser seek failures", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			chunk  []byte
			offset int64
			whence int
			want   string
		}{
			{"list type truncated", makeRIFFChunk("LIST", 4, nil), -1, 0, "failed to read list type: EOF"},
			{"hdrl end seek", makeRIFFChunk("LIST", 4, []byte("hdrl")), 24, io.SeekStart, "failed to seek to end of hdrl list: injected parser seek failure"},
			{"stream end seek", makeRIFFChunk("LIST", 4, []byte("strl")), 24, io.SeekStart, "failed to seek to end of stream list: injected parser seek failure"},
			{"unknown list seek", makeRIFFChunk("LIST", 4, []byte("movi")), 24, io.SeekStart, "failed to seek over list chunk: injected parser seek failure"},
			{"main header truncated", makeRIFFChunk("avih", 56, nil), -1, 0, "failed to read avih: EOF"},
			{"unknown chunk seek", makeRIFFChunk("JUNK", 2, []byte{0, 0}), 22, io.SeekStart, "failed to seek over unknown chunk: injected parser seek failure"},
			{"alignment seek", makeRIFFChunk("JUNK", 1, []byte{0}), 1, io.SeekCurrent, "failed to align to word boundary: injected parser seek failure"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				data := append(makeRIFFChunk("RIFF", 0, []byte("AVI ")), tc.chunk...)
				r := &parserSeekFailure{bytes.NewReader(data), func(o int64, w int) bool { return o == tc.offset && w == tc.whence }}
				info, err := analyzeAVI(r)
				require.Nil(t, info)
				require.EqualError(t, err, tc.want)
				if tc.offset >= 0 {
					require.ErrorIs(t, err, errParserSeek)
				}
			})
		}

		for _, tc := range []struct {
			name       string
			data       []byte
			failOffset int64
			want       string
		}{
			{"hdrl truncated main header", makeRIFFChunk("avih", 56, nil), -1, "failed to read avih: EOF"},
			{"hdrl truncated stream header", makeRIFFChunk("LIST", 16, append([]byte("strl"), []byte("strh")...)), -1, "failed to read chunk in strl: unexpected EOF"},
			{"hdrl list end seek", makeRIFFChunk("LIST", 4, []byte("movi")), 12, "failed to seek to end of list: injected parser seek failure"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := &parserSeekFailure{bytes.NewReader(tc.data), func(o int64, w int) bool { return o == tc.failOffset && w == io.SeekStart }}
				var vf, af bool
				err := parseHdrlList(r, &VideoInfo{}, 0, 100, &vf, &af)
				require.EqualError(t, err, tc.want)
			})
		}

		var avihBuf bytes.Buffer
		avihBuf.WriteString("avih")
		_ = binary.Write(&avihBuf, binary.LittleEndian, uint32(60))
		_ = binary.Write(&avihBuf, binary.LittleEndian, aviMainHeader{Width: 1920, Height: 1080})
		avihBuf.Write([]byte{0, 0, 0, 0})
		var vf, af bool
		err := parseHdrlList(&seekFailFileReader{Reader: bytes.NewReader(avihBuf.Bytes()), failSeekAfter: 2}, &VideoInfo{}, 0, uint32(avihBuf.Len()), &vf, &af)
		require.ErrorContains(t, err, "failed to seek to end of avih")

		var strhBuf bytes.Buffer
		strhBuf.WriteString("strh")
		_ = binary.Write(&strhBuf, binary.LittleEndian, uint32(64))
		_ = binary.Write(&strhBuf, binary.LittleEndian, aviStreamHeader{Type: [4]byte{'v', 'i', 'd', 's'}})
		strhBuf.Write(make([]byte, 8))
		_, err = parseStrlList(&seekFailFileReader{Reader: bytes.NewReader(strhBuf.Bytes()), failSeekAfter: 2}, 0, uint32(strhBuf.Len()))
		require.ErrorContains(t, err, "failed to seek to end of strh")

		stream, err := parseStrlList(bytes.NewReader(nil), 0, 10)
		require.NoError(t, err)
		require.Equal(t, &streamInfo{}, stream)

		rFmt := &parserSeekFailure{bytes.NewReader(makeRIFFChunk("strf", 0, nil)), func(o int64, w int) bool { return o == 8 && w == io.SeekStart }}
		_, err = parseStrlList(rFmt, 0, 8)
		require.EqualError(t, err, "failed to seek to end of strl chunk: injected parser seek failure")
	})

	t.Run("undersized LIST rejected", func(t *testing.T) {
		for size := uint32(0); size < 4; size++ {
			chunk := makeRIFFChunk("LIST", size, nil)
			_, err := analyzeAVI(bytes.NewReader(append(makeRIFFChunk("RIFF", 0, []byte("AVI ")), chunk...)))
			require.EqualError(t, err, fmt.Sprintf("invalid LIST chunk size %d", size))
			var vf, af bool
			err = parseHdrlList(bytes.NewReader(chunk), &VideoInfo{}, 0, uint32(len(chunk)), &vf, &af)
			require.EqualError(t, err, fmt.Sprintf("invalid LIST chunk size %d", size))
		}
	})
}
