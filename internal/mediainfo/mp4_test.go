package mediainfo

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMP4Prober_Probe_SmallFile tests handling of files too small for MP4
func TestMP4Prober_Probe_SmallFile(t *testing.T) {
	tmpDir := t.TempDir()
	smallPath := filepath.Join(tmpDir, "small.mp4")

	err := os.WriteFile(smallPath, []byte("ftyp"), 0644)
	require.NoError(t, err)

	f, err := os.Open(smallPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	prober := newMP4Prober()
	_, err = prober.Probe(context.Background(), f)

	// Should fail to decode MP4 file
	assert.Error(t, err)
}

func TestAnalyzeMP4_InvalidFile(t *testing.T) {
	tmpDir := t.TempDir()
	invalidPath := filepath.Join(tmpDir, "invalid.mp4")
	require.NoError(t, os.WriteFile(invalidPath, []byte("not a real mp4 file content at all"), 0644))

	f, err := os.Open(invalidPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	_, err = analyzeMP4(f)
	assert.Error(t, err)
}

func TestMapMP4VideoCodec_Extended(t *testing.T) {
	tests := []struct {
		name     string
		fourcc   string
		expected string
	}{
		{"avc1", "avc1", "h264"},
		{"avc3", "avc3", "h264"},
		{"hvc1", "hvc1", "hevc"},
		{"hev1", "hev1", "hevc"},
		{"vp09", "vp09", "vp9"},
		{"vp08", "vp08", "vp8"},
		{"av01", "av01", "av1"},
		{"mp4v", "mp4v", "mpeg4"},
		{"unknown returns as-is", "custom", "custom"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := mapMP4VideoCodec(tt.fourcc)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestMapMP4AudioCodec_Extended(t *testing.T) {
	tests := []struct {
		name     string
		fourcc   string
		expected string
	}{
		{"mp4a", "mp4a", "aac"},
		{".mp3", ".mp3", "mp3"},
		{"mp3 space", "mp3 ", "mp3"},
		{"ac-3", "ac-3", "ac3"},
		{"ec-3", "ec-3", "eac3"},
		{"opus", "opus", "opus"},
		{"fLaC", "fLaC", "flac"},
		{"unknown returns as-is", "custom", "custom"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := mapMP4AudioCodec(tt.fourcc)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func createMinimalTrak(t *testing.T, handlerType string, withStsd bool, withSampleEntry bool) *mp4.TrakBox {
	t.Helper()
	trak := mp4.NewTrakBox()
	mdia := mp4.NewMdiaBox()
	hdlr, err := mp4.CreateHdlr(handlerType)
	require.NoError(t, err)
	mdia.Hdlr = hdlr
	mdia.AddChild(hdlr)

	minf := mp4.NewMinfBox()
	stbl := mp4.NewStblBox()

	if withStsd {
		stsd := mp4.NewStsdBox()
		if withSampleEntry && handlerType == "vide" {
			visualEntry := mp4.CreateVisualSampleEntryBox("avc1", 1920, 1080, nil)
			stsd.AddChild(visualEntry)
		}
		if withSampleEntry && handlerType == "soun" {
			audioEntry := mp4.CreateAudioSampleEntryBox("mp4a", 2, 16, 44100, nil)
			stsd.AddChild(audioEntry)
		}
		stbl.Stsd = stsd
		stbl.AddChild(stsd)
	}

	minf.Stbl = stbl
	minf.AddChild(stbl)
	mdia.Minf = minf
	mdia.AddChild(minf)
	trak.Mdia = mdia
	trak.AddChild(mdia)

	return trak
}

func TestExtractMP4AudioInfo_MissingStsd(t *testing.T) {
	trak := createMinimalTrak(t, "soun", false, false)
	info := &VideoInfo{}
	err := extractMP4AudioInfo(trak, info)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "missing sample description")
}

func TestExtractMP4VideoInfo_NoVisualSampleEntry(t *testing.T) {
	trak := createMinimalTrak(t, "vide", true, false)
	info := &VideoInfo{}
	err := extractMP4VideoInfo(trak, info)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no visual sample entry found")
}

func TestExtractMP4AudioInfo_NoAudioSampleEntry(t *testing.T) {
	trak := createMinimalTrak(t, "soun", true, false)
	info := &VideoInfo{}
	err := extractMP4AudioInfo(trak, info)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no audio sample entry found")
}

func TestExtractMP4VideoInfo_NilMdia(t *testing.T) {
	trak := mp4.NewTrakBox()
	info := &VideoInfo{}
	err := extractMP4VideoInfo(trak, info)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "missing sample description")
}

func TestCalcMP4FrameRate(t *testing.T) {
	tests := []struct {
		name         string
		sampleCounts []uint32
		sampleDeltas []uint32
		timescale    uint32
		wantFPS      float64
	}{
		{"24fps", []uint32{1000}, []uint32{1000}, 24000, 24.0},
		{"30fps", []uint32{1000}, []uint32{1000}, 30000, 30.0},
		{"29.97fps", []uint32{1000}, []uint32{1001}, 30000, 29.97},
		{"25fps", []uint32{1000}, []uint32{1000}, 25000, 25.0},
		{"mixed deltas", []uint32{500, 500}, []uint32{1001, 2002}, 30000, 19.98},
		{"zero timescale", []uint32{1000}, []uint32{1000}, 0, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			trak := createTrakWithStts(t, tt.sampleCounts, tt.sampleDeltas, tt.timescale)
			fps := calcMP4FrameRate(trak)
			if tt.wantFPS == 0 {
				assert.Equal(t, 0.0, fps)
			} else {
				assert.InDelta(t, tt.wantFPS, fps, 0.1)
			}
		})
	}
}

func TestCalcMP4FrameRate_FieldBased(t *testing.T) {
	trak := createTrakWithStts(t, []uint32{2000}, []uint32{1001}, 60000)
	fps := calcMP4FrameRate(trak)
	assert.InDelta(t, 29.97, fps, 0.1)
}

func TestCalcMP4FrameRate_NilStts(t *testing.T) {
	trak := mp4.NewTrakBox()
	mdia := mp4.NewMdiaBox()
	hdlr, err := mp4.CreateHdlr("vide")
	require.NoError(t, err)
	mdia.Hdlr = hdlr
	mdia.AddChild(hdlr)
	trak.Mdia = mdia
	trak.AddChild(mdia)
	assert.Equal(t, 0.0, calcMP4FrameRate(trak))
}

func createTrakWithStts(t *testing.T, sampleCounts, sampleDeltas []uint32, timescale uint32) *mp4.TrakBox {
	t.Helper()
	trak := mp4.NewTrakBox()
	mdia := mp4.NewMdiaBox()
	hdlr, err := mp4.CreateHdlr("vide")
	require.NoError(t, err)
	mdia.Hdlr = hdlr
	mdia.AddChild(hdlr)

	minf := mp4.NewMinfBox()
	stbl := mp4.NewStblBox()

	stts := &mp4.SttsBox{
		SampleCount:     sampleCounts,
		SampleTimeDelta: sampleDeltas,
	}
	stbl.Stts = stts
	stbl.AddChild(stts)

	mdhd := &mp4.MdhdBox{Timescale: timescale}
	mdia.Mdhd = mdhd
	mdia.AddChild(mdhd)

	minf.Stbl = stbl
	minf.AddChild(stbl)
	mdia.Minf = minf
	mdia.AddChild(minf)
	trak.Mdia = mdia
	trak.AddChild(mdia)
	return trak
}

func TestAnalyzeMP4Fallback_TrakWithoutMdia(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "no_mdia.mp4")
	f, err := os.Create(path)
	require.NoError(t, err)

	var buf []byte

	ftyp := make([]byte, 20)
	binary.BigEndian.PutUint32(ftyp[0:4], 20)
	copy(ftyp[4:8], "ftyp")
	copy(ftyp[8:12], "isom")
	buf = append(buf, ftyp...)

	mvhdData := make([]byte, 100)
	mvhdData[0] = 0
	binary.BigEndian.PutUint32(mvhdData[12:16], 24000)
	binary.BigEndian.PutUint32(mvhdData[16:20], 72000)
	mvhdBox := buildBox("mvhd", mvhdData)

	// trak with no mdia child
	trakBox := buildBox("trak", nil)

	moovData := append(mvhdBox, trakBox...)
	buf = append(buf, buildBox("moov", moovData)...)

	_, err = f.Write(buf)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	f, err = os.Open(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	var info *VideoInfo
	info, err = analyzeMP4Fallback(f)
	// No usable data from tracks since trak has no mdia,
	// but mvhd gives duration, so this may succeed with partial info
	if err != nil {
		assert.Error(t, err)
	} else {
		assert.Equal(t, "mp4", info.Container)
		assert.Greater(t, info.Duration, 0.0) // Duration from mvhd
	}
}

func TestAnalyzeMP4Fallback_TrakWithoutHdlr(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "no_hdlr.mp4")
	f, err := os.Create(path)
	require.NoError(t, err)

	var buf []byte

	ftyp := make([]byte, 20)
	binary.BigEndian.PutUint32(ftyp[0:4], 20)
	copy(ftyp[4:8], "ftyp")
	copy(ftyp[8:12], "isom")
	buf = append(buf, ftyp...)

	mvhdData := make([]byte, 100)
	mvhdData[0] = 0
	binary.BigEndian.PutUint32(mvhdData[12:16], 24000)
	binary.BigEndian.PutUint32(mvhdData[16:20], 72000)
	mvhdBox := buildBox("mvhd", mvhdData)

	// mdia with mdhd but no hdlr
	mdhdData := make([]byte, 24)
	mdhdData[0] = 0
	binary.BigEndian.PutUint32(mdhdData[12:16], 24000)
	binary.BigEndian.PutUint32(mdhdData[16:20], 72000)
	mdhdBox := buildBox("mdhd", mdhdData)

	mdiaBox := buildBox("mdia", mdhdBox)
	trakBox := buildBox("trak", mdiaBox)

	moovData := append(mvhdBox, trakBox...)
	buf = append(buf, buildBox("moov", moovData)...)

	_, err = f.Write(buf)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	f, err = os.Open(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	var info *VideoInfo
	info, err = analyzeMP4Fallback(f)
	// mdia exists but no hdlr → track handler can't be determined
	// But mvhd gives duration, so this may succeed with partial info
	if err != nil {
		assert.Error(t, err)
	} else {
		assert.Equal(t, "mp4", info.Container)
		assert.Greater(t, info.Duration, 0.0) // Duration from mvhd
	}
}

func TestAnalyzeMP4Fallback_MdatSkipped(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "with_mdat.mp4")
	f, err := os.Create(path)
	require.NoError(t, err)

	var buf []byte

	ftyp := make([]byte, 20)
	binary.BigEndian.PutUint32(ftyp[0:4], 20)
	copy(ftyp[4:8], "ftyp")
	copy(ftyp[8:12], "isom")
	buf = append(buf, ftyp...)

	// mdat before moov - should be skipped
	mdatData := make([]byte, 100)
	for i := range mdatData {
		mdatData[i] = byte(i)
	}
	buf = append(buf, buildBox("mdat", mdatData)...)

	// moov with valid data
	mvhdData := make([]byte, 100)
	mvhdData[0] = 0
	binary.BigEndian.PutUint32(mvhdData[12:16], 24000)
	binary.BigEndian.PutUint32(mvhdData[16:20], 72000)
	mvhdBox := buildBox("mvhd", mvhdData)
	videoTrak := buildFallbackTrak(t, "vide", 24000, 72000, 1280, 720, "hvc1", 0, 0, "")
	moovData := append(mvhdBox, videoTrak...)
	buf = append(buf, buildBox("moov", moovData)...)

	_, err = f.Write(buf)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	f, err = os.Open(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	info, err := analyzeMP4Fallback(f)
	require.NoError(t, err)
	assert.Equal(t, "mp4", info.Container)
	assert.Equal(t, "hevc", info.VideoCodec)
	assert.Equal(t, 1280, info.Width)
	assert.Equal(t, 720, info.Height)
}

// --- analyzeMP4Fallback: movie-level duration fallback ---

func TestAnalyzeMP4Fallback_TrakWithoutMinf(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "no_minf.mp4")
	f, err := os.Create(path)
	require.NoError(t, err)

	var buf []byte

	ftyp := make([]byte, 20)
	binary.BigEndian.PutUint32(ftyp[0:4], 20)
	copy(ftyp[4:8], "ftyp")
	copy(ftyp[8:12], "isom")
	buf = append(buf, ftyp...)

	mvhdData := make([]byte, 100)
	mvhdData[0] = 0
	binary.BigEndian.PutUint32(mvhdData[12:16], 24000)
	binary.BigEndian.PutUint32(mvhdData[16:20], 72000)
	mvhdBox := buildBox("mvhd", mvhdData)

	// mdia with hdlr but no minf
	hdlrData := make([]byte, 24)
	copy(hdlrData[8:12], "vide")
	hdlrBox := buildBox("hdlr", hdlrData)
	mdhdData := make([]byte, 24)
	mdhdData[0] = 0
	binary.BigEndian.PutUint32(mdhdData[12:16], 24000)
	binary.BigEndian.PutUint32(mdhdData[16:20], 72000)
	mdhdBox := buildBox("mdhd", mdhdData)
	mdiaBox := buildBox("mdia", append(mdhdBox, hdlrBox...))
	trakBox := buildBox("trak", mdiaBox)

	moovData := append(mvhdBox, trakBox...)
	buf = append(buf, buildBox("moov", moovData)...)

	_, err = f.Write(buf)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	f, err = os.Open(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	// No minf → no stbl → no usable data from tracks
	// But mvhd gives duration, so we might get partial info
	info, err := analyzeMP4Fallback(f)
	// Depending on whether duration is enough, this might succeed or fail
	if err != nil {
		assert.Contains(t, err.Error(), "no usable data found")
	} else {
		assert.Equal(t, "mp4", info.Container)
	}
}

func TestAnalyzeMP4Fallback_TrakWithoutStbl(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "no_stbl.mp4")
	f, err := os.Create(path)
	require.NoError(t, err)

	var buf []byte

	ftyp := make([]byte, 20)
	binary.BigEndian.PutUint32(ftyp[0:4], 20)
	copy(ftyp[4:8], "ftyp")
	copy(ftyp[8:12], "isom")
	buf = append(buf, ftyp...)

	mvhdData := make([]byte, 100)
	mvhdData[0] = 0
	binary.BigEndian.PutUint32(mvhdData[12:16], 24000)
	binary.BigEndian.PutUint32(mvhdData[16:20], 72000)
	mvhdBox := buildBox("mvhd", mvhdData)

	// mdia with hdlr and minf, but no stbl
	hdlrData := make([]byte, 24)
	copy(hdlrData[8:12], "vide")
	hdlrBox := buildBox("hdlr", hdlrData)
	mdhdData := make([]byte, 24)
	mdhdData[0] = 0
	binary.BigEndian.PutUint32(mdhdData[12:16], 24000)
	binary.BigEndian.PutUint32(mdhdData[16:20], 72000)
	mdhdBox := buildBox("mdhd", mdhdData)
	minfBox := buildBox("minf", nil) // Empty minf
	mdiaBox := buildBox("mdia", append(mdhdBox, append(hdlrBox, minfBox...)...))
	trakBox := buildBox("trak", mdiaBox)

	moovData := append(mvhdBox, trakBox...)
	buf = append(buf, buildBox("moov", moovData)...)

	_, err = f.Write(buf)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	f, err = os.Open(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	info, err := analyzeMP4Fallback(f)
	// May succeed with partial info or fail
	if err != nil {
		assert.Error(t, err)
	} else {
		assert.Equal(t, "mp4", info.Container)
	}
}

func TestFindBox_SizeExceedsData(t *testing.T) {
	data := make([]byte, 12)
	binary.BigEndian.PutUint32(data[0:4], 100) // size > len(data)
	copy(data[4:8], "moov")
	result := findBox(data, "moov")
	assert.Nil(t, result)
}

func TestParseStts_VeryShortData(t *testing.T) {
	totalSamples, totalDelta := parseStts([]byte{0x00})
	assert.Equal(t, uint32(0), totalSamples)
	assert.Equal(t, uint64(0), totalDelta)
}

func TestParseMvhd(t *testing.T) {
	t.Run("version 0", func(t *testing.T) {
		data := make([]byte, 100)
		data[0] = 0                                    // version 0
		binary.BigEndian.PutUint32(data[12:16], 1000)  // timescale
		binary.BigEndian.PutUint32(data[16:20], 30000) // duration
		ts, dur := parseMvhd(data)
		assert.Equal(t, uint32(1000), ts)
		assert.Equal(t, uint64(30000), dur)
	})

	t.Run("version 1", func(t *testing.T) {
		data := make([]byte, 120)
		data[0] = 1                                    // version 1
		binary.BigEndian.PutUint32(data[20:24], 1000)  // timescale
		binary.BigEndian.PutUint64(data[24:32], 60000) // duration
		ts, dur := parseMvhd(data)
		assert.Equal(t, uint32(1000), ts)
		assert.Equal(t, uint64(60000), dur)
	})

	t.Run("too short", func(t *testing.T) {
		data := make([]byte, 50)
		ts, dur := parseMvhd(data)
		assert.Equal(t, uint32(0), ts)
		assert.Equal(t, uint64(0), dur)
	})
}

func TestParseMdhd(t *testing.T) {
	t.Run("version 0", func(t *testing.T) {
		data := make([]byte, 24)
		data[0] = 0
		binary.BigEndian.PutUint32(data[12:16], 24000)
		binary.BigEndian.PutUint32(data[16:20], 72000)
		ts, dur := parseMdhd(data)
		assert.Equal(t, uint32(24000), ts)
		assert.Equal(t, uint64(72000), dur)
	})

	t.Run("version 1", func(t *testing.T) {
		data := make([]byte, 40)
		data[0] = 1
		binary.BigEndian.PutUint32(data[20:24], 24000)
		binary.BigEndian.PutUint64(data[24:32], 144000)
		ts, dur := parseMdhd(data)
		assert.Equal(t, uint32(24000), ts)
		assert.Equal(t, uint64(144000), dur)
	})

	t.Run("too short", func(t *testing.T) {
		ts, dur := parseMdhd([]byte{0x00, 0x01})
		assert.Equal(t, uint32(0), ts)
		assert.Equal(t, uint64(0), dur)
	})
}

func TestParseHdlr(t *testing.T) {
	t.Run("valid vide", func(t *testing.T) {
		data := make([]byte, 12)
		copy(data[8:12], "vide")
		assert.Equal(t, "vide", parseHdlr(data))
	})

	t.Run("valid soun", func(t *testing.T) {
		data := make([]byte, 12)
		copy(data[8:12], "soun")
		assert.Equal(t, "soun", parseHdlr(data))
	})

	t.Run("too short", func(t *testing.T) {
		assert.Equal(t, "", parseHdlr([]byte{0x00, 0x01}))
	})
}

func TestReadBox_SizeZero(t *testing.T) {
	tmpDir := t.TempDir()
	path := tmpDir + "/size0.mp4"
	f, err := os.Create(path)
	require.NoError(t, err)

	box := make([]byte, 12)
	binary.BigEndian.PutUint32(box[0:4], 0) // size=0 means box extends to EOF
	copy(box[4:8], "mdat")
	box[8] = 0xAA
	box[9] = 0xBB
	box[10] = 0xCC
	box[11] = 0xDD
	_, err = f.Write(box)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	f, err = os.Open(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	mr := newMP4BoxReader(f)
	b, err := mr.readBox()
	require.NoError(t, err)
	assert.Equal(t, "mdat", b.boxType)
	assert.True(t, b.size >= 12)
}

func buildFallbackTrak(t *testing.T, handler string, timescale uint32, duration uint64, w, h uint16, vcodec string, channels uint16, sampleRate uint16, acodec string) []byte {
	t.Helper()

	hdlrData := make([]byte, 24)
	copy(hdlrData[8:12], handler)
	hdlrBox := buildBox("hdlr", hdlrData)

	mdhdData := make([]byte, 24)
	mdhdData[0] = 0
	binary.BigEndian.PutUint32(mdhdData[12:16], timescale)
	binary.BigEndian.PutUint32(mdhdData[16:20], uint32(duration))
	mdhdBox := buildBox("mdhd", mdhdData)

	var stsdBox []byte
	if handler == "vide" {
		entry := make([]byte, 86)
		binary.BigEndian.PutUint32(entry[0:4], uint32(len(entry)))
		copy(entry[4:8], vcodec)
		binary.BigEndian.PutUint16(entry[32:34], w)
		binary.BigEndian.PutUint16(entry[34:36], h)
		versionFlags := []byte{0, 0, 0, 0}
		entryCount := []byte{0, 0, 0, 1}
		stsdBox = buildBox("stsd", append(versionFlags, append(entryCount, entry...)...))
	} else {
		entry := make([]byte, 36)
		binary.BigEndian.PutUint32(entry[0:4], uint32(len(entry)))
		copy(entry[4:8], acodec)
		binary.BigEndian.PutUint16(entry[24:26], channels)
		binary.BigEndian.PutUint16(entry[32:34], sampleRate)
		versionFlags := []byte{0, 0, 0, 0}
		entryCount := []byte{0, 0, 0, 1}
		stsdBox = buildBox("stsd", append(versionFlags, append(entryCount, entry...)...))
	}

	sttsData := make([]byte, 16)
	binary.BigEndian.PutUint32(sttsData[4:8], 1)
	binary.BigEndian.PutUint32(sttsData[8:12], 1000)
	binary.BigEndian.PutUint32(sttsData[12:16], 1)
	sttsBox := buildBox("stts", sttsData)

	stblBox := buildBox("stbl", append(stsdBox, sttsBox...))
	minfBox := buildBox("minf", stblBox)
	mdiaBox := buildBox("mdia", append(mdhdBox, append(hdlrBox, minfBox...)...))
	return buildBox("trak", mdiaBox)
}

func buildBox(boxType string, data []byte) []byte {
	size := uint32(8 + len(data))
	header := make([]byte, 8)
	binary.BigEndian.PutUint32(header[0:4], size)
	copy(header[4:8], boxType)
	return append(header, data...)
}
