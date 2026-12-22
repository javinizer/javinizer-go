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

func createTrakWithStts(t *testing.T, counts, deltas []uint32, timescale uint32) *mp4.TrakBox {
	t.Helper()
	trak := createMinimalTrak(t, "vide", false, false)
	stts := &mp4.SttsBox{SampleCount: counts, SampleTimeDelta: deltas}
	trak.Mdia.Minf.Stbl.Stts = stts
	trak.Mdia.Minf.Stbl.AddChild(stts)
	mdhd := &mp4.MdhdBox{Timescale: timescale}
	trak.Mdia.Mdhd = mdhd
	trak.Mdia.AddChild(mdhd)
	return trak
}

func buildFallbackTrak(handler string, timescale, duration uint32, w, h uint16, vcodec string, channels, sampleRate uint16, acodec string) []byte {
	var stsdBox []byte
	if handler == "vide" {
		entry := make([]byte, 86)
		binary.BigEndian.PutUint32(entry[0:4], uint32(len(entry)))
		copy(entry[4:8], vcodec)
		binary.BigEndian.PutUint16(entry[32:34], w)
		binary.BigEndian.PutUint16(entry[34:36], h)
		stsdBox = buildBox("stsd", append([]byte{0, 0, 0, 0, 0, 0, 0, 1}, entry...))
	} else {
		entry := make([]byte, 36)
		binary.BigEndian.PutUint32(entry[0:4], uint32(len(entry)))
		copy(entry[4:8], acodec)
		binary.BigEndian.PutUint16(entry[24:26], channels)
		binary.BigEndian.PutUint16(entry[32:34], sampleRate)
		stsdBox = buildBox("stsd", append([]byte{0, 0, 0, 0, 0, 0, 0, 1}, entry...))
	}
	stts := make([]byte, 16)
	binary.BigEndian.PutUint32(stts[4:8], 1)
	binary.BigEndian.PutUint32(stts[8:12], 1000)
	binary.BigEndian.PutUint32(stts[12:16], 1)
	stbl := buildBox("stbl", append(stsdBox, buildBox("stts", stts)...))
	mdia := buildBox("mdia", append(mdhdBox(timescale, duration), append(hdlrBox(handler), buildBox("minf", stbl)...)...))
	return buildBox("trak", mdia)
}

func TestMP4AndMOVCodecMaps(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"avc1", "h264"}, {"avc3", "h264"}, {"hvc1", "hevc"}, {"hev1", "hevc"},
		{"vp09", "vp9"}, {"vp08", "vp8"}, {"av01", "av1"}, {"mp4v", "mpeg4"}, {"custom", "custom"},
	} {
		assert.Equal(t, tc.want, mapMP4VideoCodec(tc.in))
	}
	for _, tc := range []struct{ in, want string }{
		{"mp4a", "aac"}, {".mp3", "mp3"}, {"mp3 ", "mp3"}, {"ac-3", "ac3"},
		{"ec-3", "eac3"}, {"opus", "opus"}, {"fLaC", "flac"}, {"custom", "custom"},
	} {
		assert.Equal(t, tc.want, mapMP4AudioCodec(tc.in))
	}
	for _, tc := range []struct{ in, want string }{
		{"apch", "prores_422_hq"}, {"apcn", "prores_422"}, {"apcs", "prores_422_lt"}, {"apco", "prores_422_proxy"},
		{"ap4h", "prores_4444"}, {"ap4x", "prores_4444_xq"}, {"dvcp", "dvcpro"}, {"dvpp", "dvcpro"},
		{"dvc ", "dv"}, {"dvsd", "dv"}, {"dvh5", "dvcpro_hd"}, {"dvh6", "dvcpro_hd"},
		{"mjp2", "jpeg2000"}, {"jpeg", "mjpeg"}, {"png ", "png"}, {"rle ", "quicktime_rle"},
		{"rpza", "quicktime_rpza"}, {"smc ", "quicktime_smc"}, {"SVQ1", "sorenson_video_1"},
		{"SVQ3", "sorenson_video_3"}, {"mp4v", "mpeg4"}, {"unknown", "unknown"},
	} {
		assert.Equal(t, tc.want, mapMOVVideoCodec(tc.in))
	}
	for _, tc := range []struct{ in, want string }{
		{"sowt", "pcm_s16le"}, {"twos", "pcm_s16be"}, {"in24", "pcm_s24le"}, {"in32", "pcm_s32le"},
		{"fl32", "pcm_f32le"}, {"fl64", "pcm_f64le"}, {"ulaw", "pcm_mulaw"}, {"alaw", "pcm_alaw"},
		{"ima4", "adpcm_ima_qt"}, {"MAC3", "mace3"}, {"MAC6", "mace6"}, {"alac", "alac"},
		{"QDMC", "qdmc"}, {"QDM2", "qdm2"}, {"Qclp", "qcelp"}, {"unknown", "unknown"},
	} {
		assert.Equal(t, tc.want, mapMOVAudioCodec(tc.in))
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
		name           string
		counts, deltas []uint32
		ts             uint32
		want           float64
	}{
		{"24fps", []uint32{1000}, []uint32{1000}, 24000, 24.0},
		{"30fps", []uint32{1000}, []uint32{1000}, 30000, 30.0},
		{"29.97fps", []uint32{1000}, []uint32{1001}, 30000, 29.97},
		{"25fps", []uint32{1000}, []uint32{1000}, 25000, 25.0},
		{"mixed", []uint32{500, 500}, []uint32{1001, 2002}, 30000, 19.98},
		{"field-based", []uint32{2000}, []uint32{1001}, 60000, 29.97},
		{"zero timescale", []uint32{1000}, []uint32{1000}, 0, 0},
		{"zero samples", []uint32{0}, []uint32{1000}, 24000, 0},
	} {
		fps := calcMP4FrameRate(createTrakWithStts(t, tc.counts, tc.deltas, tc.ts))
		if tc.want == 0 {
			assert.Equal(t, 0.0, fps, tc.name)
		} else {
			assert.InDelta(t, tc.want, fps, 0.1, tc.name)
		}
	}
	assert.Equal(t, 0.0, calcMP4FrameRate(mp4.NewTrakBox()))
	assert.Equal(t, 0.0, calcMP4FrameRate(createMinimalTrak(t, "vide", false, false)))
	require.False(t, isFieldBasedStream(&mp4.SttsBox{SampleCount: []uint32{0}, SampleTimeDelta: []uint32{1000}}, 30000))

	for _, tc := range []struct{ box, codec string }{{"avcC", "h264"}, {"hvcC", "hevc"}, {"vpcC", "vp9"}} {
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
	}
	aentry := mp4.CreateAudioSampleEntryBox("ac-3", 2, 16, 48000, nil)
	aentry.AddChild(&mp4.EsdsBox{})
	atrak := &mp4.TrakBox{Mdia: &mp4.MdiaBox{Minf: &mp4.MinfBox{Stbl: &mp4.StblBox{Stsd: &mp4.StsdBox{Children: []mp4.Box{aentry}}}}}}
	ainfo := &VideoInfo{}
	require.NoError(t, extractMP4AudioInfo(atrak, ainfo))
	require.Equal(t, &VideoInfo{AudioCodec: "aac", AudioChannels: 2, SampleRate: 48000}, ainfo)

	encodeAndOpen := func(name string, build func(*mp4.MoovBox)) *os.File {
		p := filepath.Join(t.TempDir(), name)
		f, err := os.Create(p)
		require.NoError(t, err)
		mf := mp4.NewFile()
		mf.AddChild(mp4.CreateFtyp(), 0)
		moov := mp4.NewMoovBox()
		mvhd := mp4.CreateMvhd()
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
		trak := mp4.NewTrakBox()
		mdia := mp4.NewMdiaBox()
		mdia.AddChild(&mp4.MdhdBox{Timescale: 24000, Duration: 240000})
		trak.AddChild(mdia)
		moov.AddChild(trak)
	}))
	require.NoError(t, err)
	assert.Equal(t, "mp4", infoNoHdlr.Container)
	assert.Zero(t, infoNoHdlr.Width)

	infoMP4A, err := analyzeMP4(encodeAndOpen("mp4a.mp4", func(moov *mp4.MoovBox) {
		moov.AddChild(createMinimalTrak(t, "soun", true, true))
		moov.AddChild(createMinimalTrak(t, "vide", true, true))
	}))
	require.NoError(t, err)
	assert.Equal(t, "aac", infoMP4A.AudioCodec)
	assert.Equal(t, 2, infoMP4A.AudioChannels)

	movInfo, err := newMOVProber().Probe(context.Background(), encodeAndOpen("qt.mov", func(moov *mp4.MoovBox) {
		vt := createMinimalTrak(t, "vide", true, true)
		vt.Mdia.AddChild(&mp4.MdhdBox{Timescale: 24000, Duration: 240000})
		vt.Mdia.Minf.Stbl.AddChild(&mp4.SttsBox{SampleCount: []uint32{240}, SampleTimeDelta: []uint32{1000}})
		moov.AddChild(vt)
	}))
	if err == nil {
		assert.Equal(t, "mov", movInfo.Container)
	}
}

func TestMP4Fallback_AndBoxParsers(t *testing.T) {
	t.Run("incomplete trak variants", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			trak []byte
		}{
			{"no mdia", buildBox("trak", nil)},
			{"no hdlr", buildBox("trak", buildBox("mdia", mdhdBox(24000, 72000)))},
			{"no minf", buildBox("trak", buildBox("mdia", append(mdhdBox(24000, 72000), hdlrBox("vide")...)))},
			{"no stbl", buildBox("trak", buildBox("mdia", append(mdhdBox(24000, 72000), append(hdlrBox("vide"), buildBox("minf", nil)...)...)))},
		} {
			t.Run(tc.name, func(t *testing.T) {
				buf := append(ftypBox(), buildBox("moov", append(mvhdBox(24000, 72000), tc.trak...))...)
				info, err := analyzeMP4Fallback(openTempFile(t, "with_mdat.mp4", buf))
				if err == nil {
					assert.Equal(t, "mp4", info.Container)
				}
			})
		}
	})

	t.Run("skips mdat and parses video/audio fallbacks", func(t *testing.T) {
		buf := append(ftypBox(), buildBox("mdat", make([]byte, 100))...)
		buf = append(buf, buildBox("moov", append(mvhdBox(24000, 72000), buildFallbackTrak("vide", 24000, 72000, 1280, 720, "hvc1", 0, 0, "")...))...)
		info, err := analyzeMP4Fallback(openTempFile(t, "with_mdat.mp4", buf))
		require.NoError(t, err)
		assert.Equal(t, "hevc", info.VideoCodec)
		assert.Equal(t, 1280, info.Width)
		assert.Equal(t, 720, info.Height)

		stsdV := make([]byte, 48)
		binary.BigEndian.PutUint32(stsdV[4:8], 1)
		binary.BigEndian.PutUint32(stsdV[8:12], 40)
		copy(stsdV[12:], "avc1")
		binary.BigEndian.PutUint16(stsdV[40:], 1920)
		binary.BigEndian.PutUint16(stsdV[42:], 1080)
		stts := make([]byte, 20)
		binary.BigEndian.PutUint32(stts[4:8], 1)
		binary.BigEndian.PutUint32(stts[8:12], 600)
		binary.BigEndian.PutUint32(stts[12:16], 1001)
		stblV := buildBox("stbl", append(buildBox("stsd", stsdV), buildBox("stts", stts)...))
		trakV := buildBox("trak", buildBox("mdia", append(hdlrBox("vide"), append(mdhdBox(60000, 120000), buildBox("minf", stblV)...)...)))
		fInfo, err := analyzeMP4Fallback(bytes.NewReader(append(ftypBox(), buildBox("moov", append(mvhdBox(1000, 10000), trakV...))...)))
		require.NoError(t, err)
		assert.Equal(t, "h264", fInfo.VideoCodec)
		assert.Greater(t, fInfo.FrameRate, 0.0)

		stsdA := make([]byte, 64)
		binary.BigEndian.PutUint32(stsdA[4:8], 1)
		copy(stsdA[12:], "mp4a")
		trakA := buildBox("trak", buildBox("mdia", append(hdlrBox("soun"), append(mdhdBox(44100, 441000), buildBox("minf", buildBox("stbl", buildBox("stsd", stsdA)))...)...)))
		aInfo, err := analyzeMP4Fallback(bytes.NewReader(append(ftypBox(), buildBox("moov", append(mvhdBox(1000, 10000), trakA...))...)))
		require.NoError(t, err)
		assert.Equal(t, 2, aInfo.AudioChannels)

		var huge bytes.Buffer
		huge.Write(buildBox("ftyp", []byte("isom")))
		var hdr []byte
		hdr = binary.BigEndian.AppendUint32(hdr, uint32(65*1024*1024))
		huge.Write(append(hdr, "moov"...))
		huge.Write(make([]byte, 1024))
		huge.Write(buildBox("mdat", []byte("data")))
		if _, err = analyzeMP4Fallback(bytes.NewReader(huge.Bytes())); err != nil {
			assert.Contains(t, err.Error(), "no usable data found")
		}
	})

	t.Run("box and header parsers", func(t *testing.T) {
		assert.Nil(t, findBox(append(binary.BigEndian.AppendUint32(nil, 100), []byte("moov\x00\x00\x00\x00")...), "moov"))
		assert.Empty(t, findBoxes([]byte{0, 0, 0, 7, 't', 'r', 'a', 'k'}, "trak"))
		ts, dur := parseStts([]byte{0})
		assert.Zero(t, uint64(ts)+dur)

		mv0 := make([]byte, 100)
		binary.BigEndian.PutUint32(mv0[12:16], 1000)
		binary.BigEndian.PutUint32(mv0[16:20], 30000)
		t0, d0 := parseMvhd(mv0)
		assert.Equal(t, uint32(1000), t0)
		assert.Equal(t, uint64(30000), d0)
		mv1 := make([]byte, 120)
		mv1[0] = 1
		binary.BigEndian.PutUint32(mv1[20:24], 1000)
		binary.BigEndian.PutUint64(mv1[24:32], 60000)
		t1, d1 := parseMvhd(mv1)
		assert.Equal(t, uint32(1000), t1)
		assert.Equal(t, uint64(60000), d1)
		ts0, du0 := parseMvhd(make([]byte, 50))
		assert.Zero(t, uint64(ts0)+du0)

		md0 := make([]byte, 24)
		binary.BigEndian.PutUint32(md0[12:16], 24000)
		binary.BigEndian.PutUint32(md0[16:20], 72000)
		mt0, mdu0 := parseMdhd(md0)
		assert.Equal(t, uint32(24000), mt0)
		assert.Equal(t, uint64(72000), mdu0)
		md1 := make([]byte, 40)
		md1[0] = 1
		binary.BigEndian.PutUint32(md1[20:24], 24000)
		binary.BigEndian.PutUint64(md1[24:32], 144000)
		mt1, mdu1 := parseMdhd(md1)
		assert.Equal(t, uint32(24000), mt1)
		assert.Equal(t, uint64(144000), mdu1)
		ms, mds := parseMdhd([]byte{0, 1})
		assert.Zero(t, uint64(ms)+mds)
		ms, mds = parseMdhd(make([]byte, 24))
		assert.Zero(t, uint64(ms)+mds)
		md1[0] = 1
		ms2, mds2 := parseMdhd(md1[:24])
		assert.Zero(t, uint64(ms2)+mds2)

		assert.Equal(t, "vide", parseHdlr(hdlrBox("vide")[8:]))
		assert.Equal(t, "soun", parseHdlr(hdlrBox("soun")[8:]))
		assert.Equal(t, "", parseHdlr([]byte{0, 1}))

		c, w, h := parseStsdVideo([]byte{0, 0, 0})
		assert.Equal(t, "", c)
		assert.Zero(t, w+h)
		sv := make([]byte, 42)
		binary.BigEndian.PutUint32(sv[4:8], 1)
		copy(sv[12:16], "avc1")
		c, w, h = parseStsdVideo(sv)
		assert.Equal(t, "avc1", c)
		assert.Zero(t, w+h)
		sa := make([]byte, 40)
		binary.BigEndian.PutUint32(sa[4:8], 1)
		copy(sa[12:16], "mp4a")
		ac, ch, sr := parseStsdAudio(sa)
		assert.Equal(t, "mp4a", ac)
		assert.Zero(t, ch+sr)
		ac, ch, sr = parseStsdAudio(make([]byte, 8))
		assert.Equal(t, "", ac)
		assert.Zero(t, ch+sr)
		ac, ch, sr = parseStsdAudio([]byte{0, 0, 0, 0, 0, 0, 0, 1})
		assert.Equal(t, "", ac)
		assert.Zero(t, ch+sr)
	})

	t.Run("readBox and skipBox boundaries", func(t *testing.T) {
		box, err := newMP4BoxReader(bytes.NewReader([]byte{0, 0, 0, 0, 'm', 'd', 'a', 't', 1, 2, 3, 4})).readBox()
		require.NoError(t, err)
		assert.Equal(t, "mdat", box.boxType)
		assert.GreaterOrEqual(t, box.size, uint64(12))
		assert.NoError(t, newMP4BoxReader(bytes.NewReader(nil)).skipBox(&mp4Box{boxType: "mdat", size: 8, headerSize: 8}))

		var small bytes.Buffer
		_ = binary.Write(&small, binary.BigEndian, uint32(4))
		small.WriteString("free")
		_, err = (&mp4BoxReader{r: bytes.NewReader(small.Bytes())}).readBox()
		require.ErrorContains(t, err, "smaller than header")

		var ext bytes.Buffer
		_ = binary.Write(&ext, binary.BigEndian, uint32(1))
		ext.WriteString("free")
		_ = binary.Write(&ext, binary.BigEndian, uint64(8))
		_, err = (&mp4BoxReader{r: bytes.NewReader(ext.Bytes())}).readBox()
		require.ErrorContains(t, err, "smaller than header")

		for _, tc := range []struct {
			name string
			data []byte
			fail bool
			want error
		}{
			{"ext truncated", []byte{0, 0, 0, 1, 'f', 'r', 'e', 'e'}, false, io.EOF},
			{"payload truncated", []byte{0, 0, 0, 10, 'f', 'r', 'e', 'e', 0}, false, io.ErrUnexpectedEOF},
			{"size0 seek fail", []byte{0, 0, 0, 0, 'f', 'r', 'e', 'e'}, true, errParserSeek},
		} {
			r := &parserSeekFailure{bytes.NewReader(tc.data), func(int64, int) bool { return tc.fail }}
			b, err := newMP4BoxReader(r).readBox()
			require.Nil(t, b, tc.name)
			require.ErrorIs(t, err, tc.want, tc.name)
		}
	})
}
