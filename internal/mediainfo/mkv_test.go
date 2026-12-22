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
func (t *trackingMKVReader) Seek(o int64, w int) (int64, error) {
	t.seeks++
	return t.Reader.Seek(o, w)
}

type cancelAfterReadsReader struct {
	*bytes.Reader
	reads, cancelAt int
	cancel          context.CancelFunc
}

func (c *cancelAfterReadsReader) Read(p []byte) (int, error) {
	if c.reads++; c.reads >= c.cancelAt {
		c.cancel()
	}
	return c.Reader.Read(p)
}

func TestEBMLPrimitives(t *testing.T) {
	for _, tc := range []struct {
		in      []byte
		id      uint32
		n       int
		wantErr bool
	}{
		{[]byte{0xAE}, 0xAE, 1, false}, {[]byte{0x83}, 0x83, 1, false}, {[]byte{0x44, 0x89}, 0x4489, 2, false},
		{[]byte{0x83, 0x00}, 0x83, 1, false}, {[]byte{0x2A, 0xD7, 0xB1}, 0x2AD7B1, 3, false},
		{[]byte{0x1A, 0x45, 0xDF, 0xA3}, 0x1A45DFA3, 4, false}, {[]byte{0x18, 0x53, 0x80, 0x67}, 0x18538067, 4, false},
		{[]byte{}, 0, 0, true}, {[]byte{0x1A}, 0, 0, true}, {[]byte{0x1A, 0x45, 0xDF}, 0, 0, true},
		{[]byte{0x00}, 0, 0, true}, {[]byte{0x01}, 0, 0, true},
	} {
		id, n, err := readElementID(bytes.NewReader(tc.in))
		assert.Equal(t, tc.wantErr, err != nil)
		if !tc.wantErr {
			assert.Equal(t, []any{tc.id, tc.n}, []any{id, n})
		}
	}
	for _, tc := range []struct {
		in      []byte
		val     int64
		n       int
		wantErr bool
	}{
		{[]byte{0x81}, 1, 1, false}, {[]byte{0xFE}, 126, 1, false}, {[]byte{0x40, 0x80}, 128, 2, false},
		{[]byte{0x7F, 0xFE}, 0x3FFE, 2, false}, {[]byte{0x20, 0x01, 0x00}, 256, 3, false},
		{[]byte{0x10, 0x00, 0x01, 0x00}, 256, 4, false}, {[]byte{0x08, 0x00, 0x00, 0x01, 0x00}, 256, 5, false},
		{[]byte{0x04, 0x00, 0x00, 0x00, 0x01, 0x00}, 256, 6, false}, {[]byte{0x02, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00}, 256, 7, false},
		{[]byte{0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00}, 256, 8, false}, {[]byte{0xFF}, -1, 1, false},
		{[]byte{}, 0, 0, true}, {[]byte{0x40}, 0, 0, true}, {[]byte{0x00}, 0, 0, true},
	} {
		val, n, err := readVintSize(bytes.NewReader(tc.in))
		assert.Equal(t, tc.wantErr, err != nil)
		if !tc.wantErr {
			assert.Equal(t, []any{tc.val, tc.n}, []any{val, n})
		}
	}
	var f32 [4]byte
	binary.BigEndian.PutUint32(f32[:], math.Float32bits(3.14))
	assert.InDelta(t, 3.14, parseFloatEBML(f32[:]), 0.001)
	assert.InDelta(t, 2.718281828, parseFloatEBML(encodeEBMLFloat64(2.718281828)), 0.0001)
	assert.Equal(t, []float64{0, 0, 0, 0}, []float64{parseFloatEBML(nil), parseFloatEBML([]byte{1, 2, 3}), parseFloatEBML(make([]byte, 4)), parseFloatEBML(make([]byte, 8))})
	assert.Equal(t, []uint64{0, 0}, []uint64{parseUint(nil), parseUint([]byte{})})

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
}

func TestMapMKVCodecs(t *testing.T) {
	for _, tc := range [][2]string{
		{"V_MPEG4/ISO/AVC", "h264"}, {"V_Mpeg4/iso/avc", "h264"}, {"v_mpeg4/iso/avc", "h264"},
		{"V_MPEGH/ISO/HEVC", "hevc"}, {"V_VP9", "vp9"}, {"V_VP8", "vp8"}, {"V_AV1", "av1"},
		{"V_MPEG4/ISO/ASP", "mpeg4"}, {"V_THEORA", "theora"}, {"V_CUSTOM", "CUSTOM"}, {"CUSTOM", "CUSTOM"},
	} {
		assert.Equal(t, tc[1], mapMKVVideoCodec(tc[0]), tc[0])
	}
	for _, tc := range [][2]string{
		{"A_AAC", "aac"}, {"A_MPEG/L3", "mp3"}, {"A_AC3", "ac3"}, {"A_E-AC-3", "eac3"},
		{"A_DTS", "dts"}, {"A_OPUS", "opus"}, {"A_VORBIS", "vorbis"}, {"A_FLAC", "flac"},
		{"A_PCM/INT/LIT", "pcm"}, {"A_MS/ACM", "wma"}, {"A_WMA", "wma"}, {"A_CUSTOM", "CUSTOM"}, {"CUSTOM", "CUSTOM"},
	} {
		assert.Equal(t, tc[1], mapMKVAudioCodec(tc[0]), tc[0])
	}
}

func TestMKV_AnalyzeAndSubparsers(t *testing.T) {
	assert.False(t, newMKVProber().canProbe([]byte{0x1A, 0x45}))
	_, err := newMKVProber().Probe(context.Background(), openTempFile(t, "small.mkv", []byte{0x1A, 0x45, 0xDF, 0xA3}))
	assert.Error(t, err)

	hdr := append(ebmlUint(0x4286, 1), ebmlUint(0x42F7, 1)...)
	infoElem := append(ebmlUint(0x2AD7B1, 1000000), ebmlFloat(0x4489, 60000.0)...)
	vt := append(append(append(ebmlUint(0xD7, 1), ebmlUint(0x83, 1)...), ebmlStr(0x86, "V_MPEG4/ISO/AVC")...), ebmlElem(0xE0, append(ebmlUint(0xB0, 1920), ebmlUint(0xBA, 1080)...))...)
	at := append(append(append(ebmlUint(0xD7, 2), ebmlUint(0x83, 2)...), ebmlStr(0x86, "A_AAC")...), ebmlElem(0xE1, append(ebmlFloat(0xB5, 48000.0), ebmlUint(0x9F, 2)...))...)
	seg := append(ebmlElem(0x1549A966, infoElem), ebmlElem(0x1654AE6B, append(ebmlElem(0xAE, vt), ebmlElem(0xAE, at)...))...)
	got, err := analyzeMKV(openTempFile(t, "test.mkv", append(ebmlElem(0x1A45DFA3, hdr), ebmlElem(0x18538067, seg)...)))
	require.NoError(t, err)
	assert.Equal(t, []any{"mkv", "h264", 1920, 1080, "aac", 2, 48000}, []any{got.Container, got.VideoCodec, got.Width, got.Height, got.AudioCodec, got.AudioChannels, got.SampleRate})
	assert.InDelta(t, 60.0, got.Duration, 0.01)

	unkPayload := append(ebmlElem(0xec, make([]byte, 128)), ebmlElem(elemInfo, append(ebmlUint(elemTimecodeScale, 1000000), ebmlFloat(elemDuration, 2000)...))...)
	res, err := analyzeMKV(bytes.NewReader(append([]byte{0x18, 0x53, 0x80, 0x67, 0xff}, unkPayload...)))
	require.NoError(t, err)
	require.Equal(t, &VideoInfo{Container: "mkv", Duration: 2}, res)

	hdr2 := ebmlElem(elemEBML, append(ebmlUint(0x4286, 1), ebmlStr(0x4282, "matroska")...))
	seg2 := append(ebmlElem(elemInfo, append(ebmlUint(elemTimecodeScale, 1000000), ebmlFloat(elemDuration, 120.5)...)), ebmlElem(0xEC, []byte{1, 2, 3})...)
	info2, err := analyzeMKV(bytes.NewReader(append(append(hdr2, ebmlElem(0xEC, []byte{0x00, 0xFF})...), ebmlElem(elemSegment, seg2)...)))
	require.NoError(t, err)
	assert.Equal(t, "mkv", info2.Container)
	_, _ = analyzeMKV(bytes.NewReader(append([]byte{0x1A, 0x45, 0xDF, 0xA3, 0xA3}, make([]byte, 35)...)))
	for _, id := range [][]byte{{0x1f, 0x43, 0xb6, 0x75}, {0xe0}} {
		r := &parserSeekFailure{bytes.NewReader(append(append([]byte{}, id...), 0x81)), func(o int64, w int) bool { return w == io.SeekCurrent && o == 1 }}
		vi, err := analyzeMKV(r)
		require.Nil(t, vi)
		require.EqualError(t, err, "failed to extract MKV metadata: no usable data found")
	}

	vi := &VideoInfo{}
	er := newEBMLReader(bytes.NewReader(nil))
	var pw, ph, ch uint64
	var sf float64
	parseSegmentInfo(er, 0, vi)
	parseTracks(er, 0, vi)
	parseTrackEntry(er, 0, vi)
	parseTrackEntry(er, -1, vi)
	parseVideoElement(er, 0, &pw, &ph)
	parseAudioElement(er, 0, &sf, &ch)
	assert.True(t, vi.Duration == 0 && vi.VideoCodec == "" && vi.AudioCodec == "" && pw+ph+ch == 0 && sf == 0)

	te := ebmlElem(0xAE, append(append(append(ebmlUint(0xD7, 2), ebmlUint(0x83, 2)...), ebmlStr(0x86, "A_AAC")...), ebmlElem(0xE1, ebmlFloat(0xB5, 48000.0))...))
	parseTracks(newEBMLReader(bytes.NewReader(te)), int64(len(te)), vi)
	assert.Equal(t, 2, vi.AudioChannels)

	cue := append(encodeEBMLID(elemCues), encodeEBMLSize(64)...)
	cl := int64(len(cue))
	parseSegmentInfo(newEBMLReader(bytes.NewReader(cue)), cl, &VideoInfo{})
	parseTracks(newEBMLReader(bytes.NewReader(cue)), cl, &VideoInfo{})
	parseTrackEntry(newEBMLReader(bytes.NewReader(cue)), cl, &VideoInfo{})
	parseVideoElement(newEBMLReader(bytes.NewReader(cue)), cl, &pw, &ph)
	parseAudioElement(newEBMLReader(bytes.NewReader(cue)), cl, &sf, &ch)
	assert.True(t, pw+ph+ch == 0 && sf == 0)

	var f32 [4]byte
	binary.BigEndian.PutUint32(f32[:], math.Float32bits(120000))
	teV := append(append([]byte{0x83, 0x81, 0x01}, ebmlStr(0x86, "V_MPEG4/ISO/AVC")...), ebmlElem(0xE0, append([]byte{0xB0, 0x82, 0x07, 0x80}, 0xBA, 0x82, 0x04, 0x38))...)
	const clusterSize = 256 * 1024
	segBody := append(append(ebmlElem(0x1F43B675, make([]byte, clusterSize)), ebmlElem(0x1549A966, ebmlElem(0x4489, f32[:]))...), ebmlElem(0x1654AE6B, ebmlElem(0xAE, teV))...)
	segBody = append(segBody, ebmlElem(0x1F43B675, make([]byte, clusterSize))...)
	mkv := append([]byte{0x1A, 0x45, 0xDF, 0xA3, 0x80}, ebmlElem(0x18538067, segBody)...)

	tr := &trackingMKVReader{Reader: bytes.NewReader(mkv)}
	prober := newMKVProber()
	got, err = prober.Probe(context.Background(), tr)
	require.NoError(t, err)
	assert.Equal(t, []any{codecH264, 1920, 1080}, []any{got.VideoCodec, got.Width, got.Height})
	assert.InDelta(t, 120.0, got.Duration, 0.1)
	assert.Less(t, tr.bytesRead, int64(4096))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = prober.Probe(ctx, bytes.NewReader(mkv))
	require.ErrorIs(t, err, context.Canceled)
	done, err := parseSegmentWithContext(ctx, newEBMLReader(bytes.NewReader(segBody)), int64(len(segBody)), &VideoInfo{})
	assert.True(t, !done && err != nil)
	ctx2, cancel2 := context.WithCancel(context.Background())
	_, err = analyzeMKVWithContext(ctx2, &cancelAfterReadsReader{Reader: bytes.NewReader(mkv), cancelAt: 4, cancel: cancel2})
	require.ErrorIs(t, err, context.Canceled)
	for _, trunc := range [][]byte{{0x1F, 0x43, 0xB6, 0x75, 0x90}, {0xE0, 0x90}} {
		done, err = parseSegmentWithContext(context.Background(), newEBMLReader(bytes.NewReader(trunc)), int64(len(trunc)), &VideoInfo{})
		assert.True(t, !done && err == nil)
	}

	lsr, buf := &limitedSeekReader{r: bytes.NewReader([]byte("abcdef")), rem: 3}, make([]byte, 10)
	n, err := lsr.Read(buf)
	require.NoError(t, err)
	assert.Equal(t, "abc", string(buf[:n]))
	_, err = lsr.Read(buf)
	assert.ErrorIs(t, err, io.EOF)
	_, err = (&limitedSeekReader{r: bytes.NewReader([]byte("abcdef")), rem: 3}).Seek(5, io.SeekCurrent)
	assert.ErrorIs(t, err, io.EOF)
	_, err = (&limitedSeekReader{r: &seekFailFileReader{Reader: bytes.NewReader([]byte("abcdef"))}, rem: 5}).Seek(2, io.SeekCurrent)
	require.Error(t, err)
	data, err := io.ReadAll(newEBMLReader(struct{ io.Reader }{bytes.NewReader([]byte("abcd"))}).subReader(2).r)
	require.NoError(t, err)
	assert.Equal(t, "ab", string(data))
}
