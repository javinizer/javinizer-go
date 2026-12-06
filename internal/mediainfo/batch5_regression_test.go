package mediainfo

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func analyzeMKV(f FileReader) (*VideoInfo, error) {
	return analyzeMKVWithContext(context.Background(), f)
}

func parseSegment(er *ebmlReader, size int64, info *VideoInfo) {
	_, _ = parseSegmentWithContext(context.Background(), er, size, info)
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

func TestAVI_ParseHdrlListMultiStreamVideoAndAudio(t *testing.T) {
	writeChunk := func(buf *bytes.Buffer, fourCC string, payload []byte) {
		buf.WriteString(fourCC)
		_ = binary.Write(buf, binary.LittleEndian, uint32(len(payload)))
		buf.Write(payload)
		if len(payload)%2 != 0 {
			buf.WriteByte(0)
		}
	}

	var avih bytes.Buffer
	_ = binary.Write(&avih, binary.LittleEndian, aviMainHeader{
		MicroSecPerFrame: 33333,
		TotalFrames:      300,
		Streams:          2,
		Width:            1920,
		Height:           1080,
	})
	avih.Write([]byte{0, 0, 0, 0})

	var vidStrh bytes.Buffer
	_ = binary.Write(&vidStrh, binary.LittleEndian, aviStreamHeader{
		Type:    [4]byte{'v', 'i', 'd', 's'},
		Handler: [4]byte{'H', '2', '6', '4'},
		Scale:   1,
		Rate:    30,
	})
	vidStrh.Write([]byte{0, 0, 0, 0, 0, 0, 0, 0})

	var vidStrf bytes.Buffer
	_ = binary.Write(&vidStrf, binary.LittleEndian, uint32(40))
	_ = binary.Write(&vidStrf, binary.LittleEndian, int32(1920))
	_ = binary.Write(&vidStrf, binary.LittleEndian, int32(1080))
	_ = binary.Write(&vidStrf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&vidStrf, binary.LittleEndian, uint16(24))
	vidStrf.WriteString("H264")
	vidStrf.Write(make([]byte, 20))

	var vidStrl bytes.Buffer
	vidStrl.WriteString("strl")
	writeChunk(&vidStrl, "strh", vidStrh.Bytes())
	writeChunk(&vidStrl, "strf", vidStrf.Bytes())

	var audStrh bytes.Buffer
	_ = binary.Write(&audStrh, binary.LittleEndian, aviStreamHeader{
		Type: [4]byte{'a', 'u', 'd', 's'},
	})

	var audStrf bytes.Buffer
	_ = binary.Write(&audStrf, binary.LittleEndian, uint16(0x0055))
	_ = binary.Write(&audStrf, binary.LittleEndian, uint16(2))
	_ = binary.Write(&audStrf, binary.LittleEndian, uint32(48000))
	_ = binary.Write(&audStrf, binary.LittleEndian, uint32(24000))
	_ = binary.Write(&audStrf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&audStrf, binary.LittleEndian, uint16(16))

	var audStrl bytes.Buffer
	audStrl.WriteString("strl")
	writeChunk(&audStrl, "strh", audStrh.Bytes())
	writeChunk(&audStrl, "strf", audStrf.Bytes())

	var hdrl bytes.Buffer
	hdrl.WriteString("hdrl")
	writeChunk(&hdrl, "avih", avih.Bytes())
	writeChunk(&hdrl, "LIST", vidStrl.Bytes())
	writeChunk(&hdrl, "LIST", audStrl.Bytes())

	var riff bytes.Buffer
	riff.WriteString("RIFF")
	_ = binary.Write(&riff, binary.LittleEndian, uint32(4+8+hdrl.Len()))
	riff.WriteString("AVI ")
	writeChunk(&riff, "LIST", hdrl.Bytes())

	info, err := analyzeAVI(bytes.NewReader(riff.Bytes()))
	require.NoError(t, err)
	assert.Equal(t, codecH264, info.VideoCodec)
	assert.Equal(t, 1920, info.Width)
	assert.Equal(t, 1080, info.Height)
	assert.Equal(t, codecMP3, info.AudioCodec)
	assert.Equal(t, 2, info.AudioChannels)
	assert.Equal(t, 48000, info.SampleRate)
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

func TestChunkReader_RejectsOversizedChunk(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	buf.WriteString("AVI ")
	buf.WriteString("JUNK")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0xFFFFFFFF))

	cr := NewChunkReader(bytes.NewReader(buf.Bytes()))
	_, _, err := cr.ReadChunks()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exceeds maximum")
}
