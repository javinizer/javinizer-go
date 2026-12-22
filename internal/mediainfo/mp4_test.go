package mediainfo

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func createTrakWithStts(t *testing.T, counts, deltas []uint32, ts uint32) *mp4.TrakBox {
	t.Helper()
	trak := createMinimalTrak(t, "vide", false, false)
	stts, mdhd := &mp4.SttsBox{SampleCount: counts, SampleTimeDelta: deltas}, &mp4.MdhdBox{Timescale: ts}
	trak.Mdia.Minf.Stbl.Stts, trak.Mdia.Mdhd = stts, mdhd
	trak.Mdia.Minf.Stbl.AddChild(stts)
	trak.Mdia.AddChild(mdhd)
	return trak
}

func buildFallbackTrak(handler string, ts, dur uint32, w, h uint16, vcodec string, ch, sr uint16, acodec string) []byte {
	var entry []byte
	if handler == "vide" {
		entry = make([]byte, 86)
		copy(entry[4:8], vcodec)
		binary.BigEndian.PutUint16(entry[32:34], w)
		binary.BigEndian.PutUint16(entry[34:36], h)
	} else {
		entry = make([]byte, 36)
		copy(entry[4:8], acodec)
		binary.BigEndian.PutUint16(entry[24:26], ch)
		binary.BigEndian.PutUint16(entry[32:34], sr)
	}
	binary.BigEndian.PutUint32(entry[0:4], uint32(len(entry)))
	stts := make([]byte, 16)
	binary.BigEndian.PutUint32(stts[4:8], 1)
	binary.BigEndian.PutUint32(stts[8:12], 1000)
	binary.BigEndian.PutUint32(stts[12:16], 1)
	stbl := buildBox("stbl", append(buildBox("stsd", append([]byte{0, 0, 0, 0, 0, 0, 0, 1}, entry...)), buildBox("stts", stts)...))
	return buildBox("trak", buildBox("mdia", append(mdhdBox(ts, dur), append(hdlrBox(handler), buildBox("minf", stbl)...)...)))
}

func TestMP4AndMOVCodecMaps(t *testing.T) {
	for _, grp := range []struct {
		fn    func(string) string
		cases [][2]string
	}{
		{mapMP4VideoCodec, [][2]string{{"avc1", "h264"}, {"avc3", "h264"}, {"hvc1", "hevc"}, {"hev1", "hevc"}, {"vp09", "vp9"}, {"vp08", "vp8"}, {"av01", "av1"}, {"mp4v", "mpeg4"}, {"custom", "custom"}}},
		{mapMP4AudioCodec, [][2]string{{"mp4a", "aac"}, {".mp3", "mp3"}, {"mp3 ", "mp3"}, {"ac-3", "ac3"}, {"ec-3", "eac3"}, {"opus", "opus"}, {"fLaC", "flac"}, {"custom", "custom"}}},
		{mapMOVVideoCodec, [][2]string{{"apch", "prores_422_hq"}, {"apcn", "prores_422"}, {"apcs", "prores_422_lt"}, {"apco", "prores_422_proxy"}, {"ap4h", "prores_4444"}, {"ap4x", "prores_4444_xq"}, {"dvcp", "dvcpro"}, {"dvpp", "dvcpro"}, {"dvc ", "dv"}, {"dvsd", "dv"}, {"dvh5", "dvcpro_hd"}, {"dvh6", "dvcpro_hd"}, {"mjp2", "jpeg2000"}, {"jpeg", "mjpeg"}, {"png ", "png"}, {"rle ", "quicktime_rle"}, {"rpza", "quicktime_rpza"}, {"smc ", "quicktime_smc"}, {"SVQ1", "sorenson_video_1"}, {"SVQ3", "sorenson_video_3"}, {"mp4v", "mpeg4"}, {"unknown", "unknown"}}},
		{mapMOVAudioCodec, [][2]string{{"sowt", "pcm_s16le"}, {"twos", "pcm_s16be"}, {"in24", "pcm_s24le"}, {"in32", "pcm_s32le"}, {"fl32", "pcm_f32le"}, {"fl64", "pcm_f64le"}, {"ulaw", "pcm_mulaw"}, {"alaw", "pcm_alaw"}, {"ima4", "adpcm_ima_qt"}, {"MAC3", "mace3"}, {"MAC6", "mace6"}, {"alac", "alac"}, {"QDMC", "qdmc"}, {"QDM2", "qdm2"}, {"Qclp", "qcelp"}, {"unknown", "unknown"}}},
	} {
		for _, tc := range grp.cases {
			assert.Equal(t, tc[1], grp.fn(tc[0]), tc[0])
		}
	}
}

func TestMP4_ExtractorsAndFrameRate(t *testing.T) {
	_, err := newMP4Prober().Probe(context.Background(), openTempFile(t, "small.mp4", []byte("ftyp")))
	assert.Error(t, err)
	_, err = analyzeMP4(openTempFile(t, "bad.mp4", []byte("not a real mp4 file content at all")))
	assert.Error(t, err)
	_, err = newMOVProber().Probe(context.Background(), bytes.NewReader([]byte{0}))
	require.EqualError(t, err, "failed to extract MP4/MOV metadata: no usable data found")

	assert.ErrorContains(t, extractMP4AudioInfo(createMinimalTrak(t, "soun", false, false), &VideoInfo{}), "missing sample description")
	assert.ErrorContains(t, extractMP4VideoInfo(createMinimalTrak(t, "vide", true, false), &VideoInfo{}), "no visual sample entry found")
	assert.ErrorContains(t, extractMP4AudioInfo(createMinimalTrak(t, "soun", true, false), &VideoInfo{}), "no audio sample entry found")
	assert.ErrorContains(t, extractMP4VideoInfo(mp4.NewTrakBox(), &VideoInfo{}), "missing sample description")

	for _, tc := range []struct {
		c, d []uint32
		ts   uint32
		want float64
	}{
		{[]uint32{1000}, []uint32{1000}, 24000, 24.0}, {[]uint32{1000}, []uint32{1000}, 30000, 30.0},
		{[]uint32{1000}, []uint32{1001}, 30000, 29.97}, {[]uint32{1000}, []uint32{1000}, 25000, 25.0},
		{[]uint32{500, 500}, []uint32{1001, 2002}, 30000, 19.98}, {[]uint32{2000}, []uint32{1001}, 60000, 29.97},
		{[]uint32{1000}, []uint32{1000}, 0, 0}, {[]uint32{0}, []uint32{1000}, 24000, 0},
	} {
		fps := calcMP4FrameRate(createTrakWithStts(t, tc.c, tc.d, tc.ts))
		if tc.want == 0 {
			assert.Zero(t, fps)
		} else {
			assert.InDelta(t, tc.want, fps, 0.1)
		}
	}
	assert.Zero(t, calcMP4FrameRate(mp4.NewTrakBox())+calcMP4FrameRate(createMinimalTrak(t, "vide", false, false)))
	require.False(t, isFieldBasedStream(&mp4.SttsBox{SampleCount: []uint32{0}, SampleTimeDelta: []uint32{1000}}, 30000))

	for _, tc := range []struct {
		child mp4.Box
		codec string
	}{{&mp4.AvcCBox{}, "h264"}, {&mp4.HvcCBox{}, "hevc"}, {&mp4.VppCBox{}, "vp9"}} {
		entry := mp4.CreateVisualSampleEntryBox("mp4v", 1280, 720, nil)
		entry.AddChild(tc.child)
		info := &VideoInfo{}
		require.NoError(t, extractMP4VideoInfo(&mp4.TrakBox{Mdia: &mp4.MdiaBox{Minf: &mp4.MinfBox{Stbl: &mp4.StblBox{Stsd: &mp4.StsdBox{Children: []mp4.Box{entry}}}}}}, info))
		require.Equal(t, &VideoInfo{VideoCodec: tc.codec, Width: 1280, Height: 720}, info)
	}
	aentry := mp4.CreateAudioSampleEntryBox("ac-3", 2, 16, 48000, nil)
	aentry.AddChild(&mp4.EsdsBox{})
	ainfo := &VideoInfo{}
	require.NoError(t, extractMP4AudioInfo(&mp4.TrakBox{Mdia: &mp4.MdiaBox{Minf: &mp4.MinfBox{Stbl: &mp4.StblBox{Stsd: &mp4.StsdBox{Children: []mp4.Box{aentry}}}}}}, ainfo))
	require.Equal(t, &VideoInfo{AudioCodec: "aac", AudioChannels: 2, SampleRate: 48000}, ainfo)

	encodeAndOpen := func(name string, build func(*mp4.MoovBox)) *os.File {
		p := filepath.Join(t.TempDir(), name)
		f, err := os.Create(p)
		require.NoError(t, err)
		mf, moov, mvhd := mp4.NewFile(), mp4.NewMoovBox(), mp4.CreateMvhd()
		mf.AddChild(mp4.CreateFtyp(), 0)
		mvhd.Timescale, mvhd.Duration = 1000, 10000
		moov.AddChild(mvhd)
		build(moov)
		mf.AddChild(moov, 0)
		require.NoError(t, mf.Encode(f))
		require.NoError(t, f.Close())
		rf, err := os.Open(p)
		require.NoError(t, err)
		t.Cleanup(func() { _ = rf.Close() })
		return rf
	}
	infoNoHdlr, err := analyzeMP4(encodeAndOpen("no_hdlr.mp4", func(moov *mp4.MoovBox) {
		trak, mdia := mp4.NewTrakBox(), mp4.NewMdiaBox()
		mdia.AddChild(&mp4.MdhdBox{Timescale: 24000, Duration: 240000})
		trak.AddChild(mdia)
		moov.AddChild(trak)
	}))
	require.NoError(t, err)
	assert.Equal(t, []any{"mp4", 0}, []any{infoNoHdlr.Container, infoNoHdlr.Width})

	infoMP4A, err := analyzeMP4(encodeAndOpen("mp4a.mp4", func(moov *mp4.MoovBox) {
		moov.AddChild(createMinimalTrak(t, "soun", true, true))
		moov.AddChild(createMinimalTrak(t, "vide", true, true))
	}))
	require.NoError(t, err)
	assert.Equal(t, []any{"aac", 2}, []any{infoMP4A.AudioCodec, infoMP4A.AudioChannels})

	if movInfo, err := newMOVProber().Probe(context.Background(), encodeAndOpen("qt.mov", func(moov *mp4.MoovBox) {
		vt := createMinimalTrak(t, "vide", true, true)
		vt.Mdia.AddChild(&mp4.MdhdBox{Timescale: 24000, Duration: 240000})
		vt.Mdia.Minf.Stbl.AddChild(&mp4.SttsBox{SampleCount: []uint32{240}, SampleTimeDelta: []uint32{1000}})
		moov.AddChild(vt)
	})); err == nil {
		assert.Equal(t, "mov", movInfo.Container)
	}
}

func TestMP4Fallback_AndBoxParsers(t *testing.T) {
	for _, trak := range [][]byte{
		buildBox("trak", nil),
		buildBox("trak", buildBox("mdia", mdhdBox(24000, 72000))),
		buildBox("trak", buildBox("mdia", append(mdhdBox(24000, 72000), hdlrBox("vide")...))),
		buildBox("trak", buildBox("mdia", append(mdhdBox(24000, 72000), append(hdlrBox("vide"), buildBox("minf", nil)...)...))),
	} {
		if info, err := analyzeMP4Fallback(openTempFile(t, "with_mdat.mp4", append(ftypBox(), buildBox("moov", append(mvhdBox(24000, 72000), trak...))...))); err == nil {
			assert.Equal(t, "mp4", info.Container)
		}
	}

	buf := append(append(ftypBox(), buildBox("mdat", make([]byte, 100))...), buildBox("moov", append(mvhdBox(24000, 72000), buildFallbackTrak("vide", 24000, 72000, 1280, 720, "hvc1", 0, 0, "")...))...)
	info, err := analyzeMP4Fallback(openTempFile(t, "with_mdat.mp4", buf))
	require.NoError(t, err)
	assert.Equal(t, []any{"hevc", 1280, 720}, []any{info.VideoCodec, info.Width, info.Height})

	stsdV, stts := make([]byte, 48), make([]byte, 20)
	binary.BigEndian.PutUint32(stsdV[4:8], 1)
	binary.BigEndian.PutUint32(stsdV[8:12], 40)
	copy(stsdV[12:], "avc1")
	binary.BigEndian.PutUint16(stsdV[40:], 1920)
	binary.BigEndian.PutUint16(stsdV[42:], 1080)
	binary.BigEndian.PutUint32(stts[4:8], 1)
	binary.BigEndian.PutUint32(stts[8:12], 600)
	binary.BigEndian.PutUint32(stts[12:16], 1001)
	trakV := buildBox("trak", buildBox("mdia", append(hdlrBox("vide"), append(mdhdBox(60000, 120000), buildBox("minf", buildBox("stbl", append(buildBox("stsd", stsdV), buildBox("stts", stts)...)))...)...)))
	fInfo, err := analyzeMP4Fallback(bytes.NewReader(append(ftypBox(), buildBox("moov", append(mvhdBox(1000, 10000), trakV...))...)))
	require.NoError(t, err)
	assert.True(t, fInfo.VideoCodec == "h264" && fInfo.FrameRate > 0)

	stsdA := make([]byte, 64)
	binary.BigEndian.PutUint32(stsdA[4:8], 1)
	copy(stsdA[12:], "mp4a")
	trakA := buildBox("trak", buildBox("mdia", append(hdlrBox("soun"), append(mdhdBox(44100, 441000), buildBox("minf", buildBox("stbl", buildBox("stsd", stsdA)))...)...)))
	aInfo, err := analyzeMP4Fallback(bytes.NewReader(append(ftypBox(), buildBox("moov", append(mvhdBox(1000, 10000), trakA...))...)))
	require.NoError(t, err)
	assert.Equal(t, 2, aInfo.AudioChannels)

	var huge bytes.Buffer
	huge.Write(buildBox("ftyp", []byte("isom")))
	huge.Write(append(binary.BigEndian.AppendUint32(nil, uint32(65*1024*1024)), "moov"...))
	huge.Write(make([]byte, 1024))
	huge.Write(buildBox("mdat", []byte("data")))
	if _, err = analyzeMP4Fallback(bytes.NewReader(huge.Bytes())); err != nil {
		assert.Contains(t, err.Error(), "no usable data found")
	}

	assert.Nil(t, findBox(append(binary.BigEndian.AppendUint32(nil, 100), []byte("moov\x00\x00\x00\x00")...), "moov"))
	assert.Empty(t, findBoxes([]byte{0, 0, 0, 7, 't', 'r', 'a', 'k'}, "trak"))
	ts0, dur0 := parseStts([]byte{0})
	assert.Zero(t, uint64(ts0)+dur0)

	mv0, mv1, md0, md1 := make([]byte, 100), make([]byte, 120), make([]byte, 24), make([]byte, 40)
	binary.BigEndian.PutUint32(mv0[12:16], 1000)
	binary.BigEndian.PutUint32(mv0[16:20], 30000)
	mv1[0] = 1
	binary.BigEndian.PutUint32(mv1[20:24], 1000)
	binary.BigEndian.PutUint64(mv1[24:32], 60000)
	binary.BigEndian.PutUint32(md0[12:16], 24000)
	binary.BigEndian.PutUint32(md0[16:20], 72000)
	md1[0] = 1
	binary.BigEndian.PutUint32(md1[20:24], 24000)
	binary.BigEndian.PutUint64(md1[24:32], 144000)
	for _, tc := range []struct {
		fn   func([]byte) (uint32, uint64)
		in   []byte
		ts   uint32
		want uint64
	}{
		{parseMvhd, mv0, 1000, 30000}, {parseMvhd, mv1, 1000, 60000}, {parseMvhd, make([]byte, 50), 0, 0},
		{parseMdhd, md0, 24000, 72000}, {parseMdhd, md1, 24000, 144000}, {parseMdhd, []byte{0, 1}, 0, 0},
		{parseMdhd, make([]byte, 24), 0, 0}, {parseMdhd, md1[:24], 0, 0},
	} {
		gTS, gDur := tc.fn(tc.in)
		assert.Equal(t, []any{tc.ts, tc.want}, []any{gTS, gDur})
	}
	for _, tc := range []struct {
		in   []byte
		want string
	}{{hdlrBox("vide")[8:], "vide"}, {hdlrBox("soun")[8:], "soun"}, {[]byte{0, 1}, ""}} {
		assert.Equal(t, tc.want, parseHdlr(tc.in))
	}
	sv, sa := make([]byte, 42), make([]byte, 40)
	binary.BigEndian.PutUint32(sv[4:8], 1)
	copy(sv[12:16], "avc1")
	binary.BigEndian.PutUint32(sa[4:8], 1)
	copy(sa[12:16], "mp4a")
	for _, tc := range []struct {
		in   []byte
		want string
	}{{[]byte{0, 0, 0}, ""}, {sv, "avc1"}} {
		c, w, h := parseStsdVideo(tc.in)
		assert.Equal(t, []any{tc.want, uint16(0)}, []any{c, w + h})
	}
	for _, tc := range []struct {
		in   []byte
		want string
	}{{sa, "mp4a"}, {make([]byte, 8), ""}, {[]byte{0, 0, 0, 0, 0, 0, 0, 1}, ""}} {
		ac, ch, sr := parseStsdAudio(tc.in)
		assert.Equal(t, []any{tc.want, uint16(0)}, []any{ac, ch + sr})
	}

	box, err := newMP4BoxReader(bytes.NewReader([]byte{0, 0, 0, 0, 'm', 'd', 'a', 't', 1, 2, 3, 4})).readBox()
	require.NoError(t, err)
	assert.True(t, box.boxType == "mdat" && box.size >= 12)
	assert.NoError(t, newMP4BoxReader(bytes.NewReader(nil)).skipBox(&mp4Box{boxType: "mdat", size: 8, headerSize: 8}))
	for _, hdr := range [][]byte{
		append(binary.BigEndian.AppendUint32(nil, 4), "free"...),
		append(append(binary.BigEndian.AppendUint32(nil, 1), "free"...), binary.BigEndian.AppendUint64(nil, 8)...),
	} {
		_, err = (&mp4BoxReader{r: bytes.NewReader(hdr)}).readBox()
		require.ErrorContains(t, err, "smaller than header")
	}
	for _, tc := range []struct {
		data []byte
		fail bool
		want error
	}{
		{[]byte{0, 0, 0, 1, 'f', 'r', 'e', 'e'}, false, io.EOF},
		{[]byte{0, 0, 0, 10, 'f', 'r', 'e', 'e', 0}, false, io.ErrUnexpectedEOF},
		{[]byte{0, 0, 0, 0, 'f', 'r', 'e', 'e'}, true, errParserSeek},
	} {
		b, err := newMP4BoxReader(&parserSeekFailure{bytes.NewReader(tc.data), func(int64, int) bool { return tc.fail }}).readBox()
		require.Nil(t, b)
		require.ErrorIs(t, err, tc.want)
	}
}
