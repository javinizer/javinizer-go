package mediainfo

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type readerWithoutSeeker struct {
	data   []byte
	offset int
}

func (r *readerWithoutSeeker) Read(p []byte) (int, error) {
	if r.offset >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.offset:])
	r.offset += n
	return n, nil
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

type cancelAfterReadsReader struct {
	*bytes.Reader
	reads, cancelAt int
	cancel          context.CancelFunc
}

func (c *cancelAfterReadsReader) Read(p []byte) (int, error) {
	c.reads++
	if c.reads >= c.cancelAt {
		c.cancel()
	}
	return c.Reader.Read(p)
}

func TestEBMLPrimitives(t *testing.T) {
	t.Run("readElementID", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			in      []byte
			wantID  uint32
			wantLen int
			wantErr bool
		}{
			{"1-byte 0xAE", []byte{0xAE}, 0xAE, 1, false},
			{"1-byte 0x83", []byte{0x83}, 0x83, 1, false},
			{"2-byte Duration", []byte{0x44, 0x89}, 0x4489, 2, false},
			{"2-byte TrackType", []byte{0x83, 0x00}, 0x83, 1, false},
			{"3-byte TimecodeScale", []byte{0x2A, 0xD7, 0xB1}, 0x2AD7B1, 3, false},
			{"4-byte EBML", []byte{0x1A, 0x45, 0xDF, 0xA3}, 0x1A45DFA3, 4, false},
			{"4-byte Segment", []byte{0x18, 0x53, 0x80, 0x67}, 0x18538067, 4, false},
			{"empty", []byte{}, 0, 0, true},
			{"truncated 2", []byte{0x1A}, 0, 0, true},
			{"truncated 4", []byte{0x1A, 0x45, 0xDF}, 0, 0, true},
			{"invalid 0x00", []byte{0x00}, 0, 0, true},
			{"invalid 0x01", []byte{0x01}, 0, 0, true},
		} {
			id, n, err := readElementID(bytes.NewReader(tc.in))
			if tc.wantErr {
				assert.Error(t, err, tc.name)
				continue
			}
			require.NoError(t, err, tc.name)
			assert.Equal(t, tc.wantID, id, tc.name)
			assert.Equal(t, tc.wantLen, n, tc.name)
		}
	})

	t.Run("readVintSize", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			in      []byte
			wantVal int64
			wantLen int
			wantErr bool
		}{
			{"1-byte 1", []byte{0x81}, 1, 1, false},
			{"1-byte max", []byte{0xFE}, 126, 1, false},
			{"2-byte 128", []byte{0x40, 0x80}, 128, 2, false},
			{"2-byte max", []byte{0x7F, 0xFE}, 0x3FFE, 2, false},
			{"3-byte", []byte{0x20, 0x01, 0x00}, 256, 3, false},
			{"4-byte", []byte{0x10, 0x00, 0x01, 0x00}, 256, 4, false},
			{"5-byte", []byte{0x08, 0x00, 0x00, 0x01, 0x00}, 256, 5, false},
			{"6-byte", []byte{0x04, 0x00, 0x00, 0x00, 0x01, 0x00}, 256, 6, false},
			{"7-byte", []byte{0x02, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00}, 256, 7, false},
			{"8-byte", []byte{0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00}, 256, 8, false},
			{"unknown", []byte{0xFF}, -1, 1, false},
			{"empty", []byte{}, 0, 0, true},
			{"truncated 2", []byte{0x40}, 0, 0, true},
			{"invalid 0x00", []byte{0x00}, 0, 0, true},
		} {
			val, n, err := readVintSize(bytes.NewReader(tc.in))
			if tc.wantErr {
				assert.Error(t, err, tc.name)
				continue
			}
			require.NoError(t, err, tc.name)
			assert.Equal(t, tc.wantVal, val, tc.name)
			assert.Equal(t, tc.wantLen, n, tc.name)
		}
	})

	t.Run("parseFloatEBML and parseUint", func(t *testing.T) {
		assert.Equal(t, 0.0, parseFloatEBML(nil))
		assert.Equal(t, 0.0, parseFloatEBML([]byte{1, 2, 3}))
		var f32 [4]byte
		binary.BigEndian.PutUint32(f32[:], math.Float32bits(3.14))
		assert.InDelta(t, 3.14, parseFloatEBML(f32[:]), 0.001)
		assert.InDelta(t, 2.718281828, parseFloatEBML(encodeEBMLFloat64(2.718281828)), 0.0001)
		assert.Equal(t, 0.0, parseFloatEBML(make([]byte, 4)))
		assert.Equal(t, 0.0, parseFloatEBML(make([]byte, 8)))
		assert.Equal(t, uint64(0), parseUint(nil))
		assert.Equal(t, uint64(0), parseUint([]byte{}))
	})

	t.Run("skipBytes and unknown scalar", func(t *testing.T) {
		r := &readerWithoutSeeker{data: []byte{1, 2, 3, 4, 5}}
		require.NoError(t, newEBMLReader(r).skipBytes(3))
		buf := make([]byte, 1)
		_, err := r.Read(buf)
		require.NoError(t, err)
		assert.Equal(t, byte(4), buf[0])
		er := newEBMLReader(bytes.NewReader([]byte{1}))
		require.NoError(t, er.skipBytes(0))
		require.NoError(t, er.skipBytes(-1))

		sr := bytes.NewReader(append([]byte{0x83, 0xff}, make([]byte, 127)...))
		elem, err := newEBMLReader(sr).readElement()
		require.Nil(t, elem)
		require.EqualError(t, err, "unknown size for non-master element 0x83")
		require.Equal(t, 127, sr.Len())
		over := append([]byte{0x83}, encodeEBMLSize(17*1024*1024)...)
		_, err = newEBMLReader(bytes.NewReader(over)).readElement()
		assert.NoError(t, err)
		_, err = newEBMLReader(bytes.NewReader([]byte{0x83, 0x82, 0x01})).readElement()
		assert.Error(t, err)
		_, err = newEBMLReader(&readerWithoutSeeker{data: over}).readElement()
		assert.Error(t, err)
	})
}

func TestMapMKVCodecs(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"V_MPEG4/ISO/AVC", "h264"}, {"V_Mpeg4/iso/avc", "h264"}, {"v_mpeg4/iso/avc", "h264"},
		{"V_MPEGH/ISO/HEVC", "hevc"}, {"V_VP9", "vp9"}, {"V_VP8", "vp8"}, {"V_AV1", "av1"},
		{"V_MPEG4/ISO/ASP", "mpeg4"}, {"V_THEORA", "theora"}, {"V_CUSTOM", "CUSTOM"}, {"CUSTOM", "CUSTOM"},
	} {
		assert.Equal(t, tc.want, mapMKVVideoCodec(tc.in), tc.in)
	}
	for _, tc := range []struct{ in, want string }{
		{"A_AAC", "aac"}, {"A_MPEG/L3", "mp3"}, {"A_AC3", "ac3"}, {"A_E-AC-3", "eac3"},
		{"A_DTS", "dts"}, {"A_OPUS", "opus"}, {"A_VORBIS", "vorbis"}, {"A_FLAC", "flac"},
		{"A_PCM/INT/LIT", "pcm"}, {"A_MS/ACM", "wma"}, {"A_WMA", "wma"}, {"A_CUSTOM", "CUSTOM"}, {"CUSTOM", "CUSTOM"},
	} {
		assert.Equal(t, tc.want, mapMKVAudioCodec(tc.in), tc.in)
	}
}

func TestMKV_AnalyzeAndSubparsers(t *testing.T) {
	assert.False(t, newMKVProber().canProbe([]byte{0x1A, 0x45}))
	_, err := newMKVProber().Probe(context.Background(), openTempFile(t, "small.mkv", []byte{0x1A, 0x45, 0xDF, 0xA3}))
	assert.Error(t, err)

	t.Run("synthetic full MKV", func(t *testing.T) {
		hdr := append(ebmlUint(0x4286, 1), ebmlUint(0x42F7, 1)...)
		info := append(ebmlUint(0x2AD7B1, 1000000), ebmlFloat(0x4489, 60000.0)...)
		vt := append(ebmlUint(0xD7, 1), ebmlUint(0x83, 1)...)
		vt = append(vt, ebmlStr(0x86, "V_MPEG4/ISO/AVC")...)
		vt = append(vt, ebmlElem(0xE0, append(ebmlUint(0xB0, 1920), ebmlUint(0xBA, 1080)...))...)
		at := append(ebmlUint(0xD7, 2), ebmlUint(0x83, 2)...)
		at = append(at, ebmlStr(0x86, "A_AAC")...)
		at = append(at, ebmlElem(0xE1, append(ebmlFloat(0xB5, 48000.0), ebmlUint(0x9F, 2)...))...)
		tracks := append(ebmlElem(0xAE, vt), ebmlElem(0xAE, at)...)
		seg := append(ebmlElem(0x1549A966, info), ebmlElem(0x1654AE6B, tracks)...)
		data := append(ebmlElem(0x1A45DFA3, hdr), ebmlElem(0x18538067, seg)...)
		got, err := analyzeMKV(openTempFile(t, "test.mkv", data))
		require.NoError(t, err)
		assert.Equal(t, "mkv", got.Container)
		assert.Equal(t, "h264", got.VideoCodec)
		assert.Equal(t, 1920, got.Width)
		assert.Equal(t, 1080, got.Height)
		assert.InDelta(t, 60.0, got.Duration, 0.01)
		assert.Equal(t, "aac", got.AudioCodec)
		assert.Equal(t, 2, got.AudioChannels)
		assert.Equal(t, 48000, got.SampleRate)
	})

	t.Run("unknown segment size does not truncate at 127 bytes", func(t *testing.T) {
		payload := ebmlElem(0xec, make([]byte, 128))
		payload = append(payload, ebmlElem(elemInfo, append(ebmlUint(elemTimecodeScale, 1000000), ebmlFloat(elemDuration, 2000)...))...)
		data := append([]byte{0x18, 0x53, 0x80, 0x67, 0xff}, payload...)
		result, err := analyzeMKV(bytes.NewReader(data))
		require.NoError(t, err)
		require.Equal(t, &VideoInfo{Container: "mkv", Duration: 2}, result)
	})

	t.Run("unknown top-level and segment elements", func(t *testing.T) {
		hdr := ebmlElem(elemEBML, append(ebmlUint(0x4286, 1), ebmlStr(0x4282, "matroska")...))
		seg := append(ebmlElem(elemInfo, append(ebmlUint(elemTimecodeScale, 1000000), ebmlFloat(elemDuration, 120.5)...)), ebmlElem(0xEC, []byte{1, 2, 3})...)
		data := append(append(hdr, ebmlElem(0xEC, []byte{0x00, 0xFF})...), ebmlElem(elemSegment, seg)...)
		info, err := analyzeMKV(bytes.NewReader(data))
		require.NoError(t, err)
		assert.Equal(t, "mkv", info.Container)

		_, _ = analyzeMKV(bytes.NewReader(append([]byte{0x1A, 0x45, 0xDF, 0xA3, 0xA3}, make([]byte, 35)...)))
		for _, id := range [][]byte{{0x1f, 0x43, 0xb6, 0x75}, {0xe0}} {
			r := &parserSeekFailure{bytes.NewReader(append(append([]byte{}, id...), 0x81)), func(o int64, w int) bool { return w == io.SeekCurrent && o == 1 }}
			info, err := analyzeMKV(r)
			require.Nil(t, info)
			require.EqualError(t, err, "failed to extract MKV metadata: no usable data found")
		}
	})

	t.Run("empty subparsers and default audio channels", func(t *testing.T) {
		info := &VideoInfo{}
		er := newEBMLReader(bytes.NewReader(nil))
		parseSegmentInfo(er, 0, info)
		parseTracks(er, 0, info)
		parseTrackEntry(er, 0, info)
		parseTrackEntry(er, -1, info)
		var pw, ph, ch uint64
		var sf float64
		parseVideoElement(er, 0, &pw, &ph)
		parseAudioElement(er, 0, &sf, &ch)
		assert.Zero(t, info.Duration)
		assert.Empty(t, info.VideoCodec+info.AudioCodec)
		assert.Zero(t, pw+ph+ch)
		assert.Zero(t, sf)

		te := append(ebmlUint(0xD7, 2), ebmlUint(0x83, 2)...)
		te = append(te, ebmlStr(0x86, "A_AAC")...)
		te = append(te, ebmlElem(0xE1, ebmlFloat(0xB5, 48000.0))...)
		tracks := ebmlElem(0xAE, te)
		parseTracks(newEBMLReader(bytes.NewReader(tracks)), int64(len(tracks)), info)
		assert.Equal(t, 2, info.AudioChannels)
	})

	t.Run("skip unknown master element overflow", func(t *testing.T) {
		payload := append(encodeEBMLID(elemCues), encodeEBMLSize(64)...)
		parseSegmentInfo(newEBMLReader(bytes.NewReader(payload)), int64(len(payload)), &VideoInfo{})
		parseTracks(newEBMLReader(bytes.NewReader(payload)), int64(len(payload)), &VideoInfo{})
		parseTrackEntry(newEBMLReader(bytes.NewReader(payload)), int64(len(payload)), &VideoInfo{})
		var w, h, ch uint64
		var freq float64
		parseVideoElement(newEBMLReader(bytes.NewReader(payload)), int64(len(payload)), &w, &h)
		parseAudioElement(newEBMLReader(bytes.NewReader(payload)), int64(len(payload)), &freq, &ch)
		assert.Zero(t, w+h+ch)
		assert.Zero(t, freq)
	})

	t.Run("seeks over clusters and respects context", func(t *testing.T) {
		var f32 [4]byte
		binary.BigEndian.PutUint32(f32[:], math.Float32bits(120000))
		infoBody := ebmlElem(0x4489, f32[:])
		videoBody := append([]byte{0xB0, 0x82, 0x07, 0x80}, 0xBA, 0x82, 0x04, 0x38)
		te := append(append([]byte{0x83, 0x81, 0x01}, ebmlStr(0x86, "V_MPEG4/ISO/AVC")...), ebmlElem(0xE0, videoBody)...)
		const clusterSize = 256 * 1024
		segBody := append(ebmlElem(0x1F43B675, make([]byte, clusterSize)), ebmlElem(0x1549A966, infoBody)...)
		segBody = append(segBody, ebmlElem(0x1654AE6B, ebmlElem(0xAE, te))...)
		segBody = append(segBody, ebmlElem(0x1F43B675, make([]byte, clusterSize))...)
		mkv := append([]byte{0x1A, 0x45, 0xDF, 0xA3, 0x80}, ebmlElem(0x18538067, segBody)...)

		tr := &trackingMKVReader{Reader: bytes.NewReader(mkv)}
		prober := newMKVProber()
		info, err := prober.Probe(context.Background(), tr)
		require.NoError(t, err)
		assert.Equal(t, codecH264, info.VideoCodec)
		assert.Equal(t, 1920, info.Width)
		assert.Equal(t, 1080, info.Height)
		assert.InDelta(t, 120.0, info.Duration, 0.1)
		assert.Less(t, tr.bytesRead, int64(4096))

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = prober.Probe(ctx, bytes.NewReader(mkv))
		require.ErrorIs(t, err, context.Canceled)
		done, err := parseSegmentWithContext(ctx, newEBMLReader(bytes.NewReader(segBody)), int64(len(segBody)), &VideoInfo{})
		assert.False(t, done)
		require.ErrorIs(t, err, context.Canceled)

		ctx2, cancel2 := context.WithCancel(context.Background())
		_, err = analyzeMKVWithContext(ctx2, &cancelAfterReadsReader{Reader: bytes.NewReader(mkv), cancelAt: 4, cancel: cancel2})
		require.ErrorIs(t, err, context.Canceled)

		for _, trunc := range [][]byte{{0x1F, 0x43, 0xB6, 0x75, 0x90}, {0xE0, 0x90}} {
			done, err = parseSegmentWithContext(context.Background(), newEBMLReader(bytes.NewReader(trunc)), int64(len(trunc)), &VideoInfo{})
			assert.False(t, done)
			assert.NoError(t, err)
		}

		lsr := &limitedSeekReader{r: bytes.NewReader([]byte("abcdef")), rem: 3}
		buf := make([]byte, 10)
		n, err := lsr.Read(buf)
		require.NoError(t, err)
		assert.Equal(t, "abc", string(buf[:n]))
		_, err = lsr.Read(buf)
		assert.ErrorIs(t, err, io.EOF)
		_, err = (&limitedSeekReader{r: bytes.NewReader([]byte("abcdef")), rem: 3}).Seek(5, io.SeekCurrent)
		assert.ErrorIs(t, err, io.EOF)
		_, err = (&limitedSeekReader{r: &seekFailFileReader{Reader: bytes.NewReader([]byte("abcdef"))}, rem: 5}).Seek(2, io.SeekCurrent)
		require.Error(t, err)
		sub := newEBMLReader(struct{ io.Reader }{bytes.NewReader([]byte("abcd"))}).subReader(2)
		data, err := io.ReadAll(sub.r)
		require.NoError(t, err)
		assert.Equal(t, "ab", string(data))
	})
}
