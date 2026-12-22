package mediainfo

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/require"
)

var errParserSeek = errors.New("injected parser seek failure")

func analyzeMKV(f FileReader) (*VideoInfo, error) {
	return analyzeMKVWithContext(context.Background(), f)
}

func writeTempFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(p, data, 0o644))
	return p
}

func openTempFile(t *testing.T, name string, data []byte) *os.File {
	t.Helper()
	f, err := os.Open(writeTempFile(t, name, data))
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func writeBytes(t *testing.T, f *os.File, data []byte) {
	t.Helper()
	_, err := f.Write(data)
	require.NoError(t, err)
}

func writeLE[T any](t *testing.T, f *os.File, v T) {
	t.Helper()
	require.NoError(t, binary.Write(f, binary.LittleEndian, v))
}

func writeAVIRIFFHeader(t *testing.T, f *os.File, fileSize uint32) {
	writeBytes(t, f, []byte("RIFF"))
	writeLE(t, f, fileSize)
	writeBytes(t, f, []byte("AVI "))
}

func writeAVILISTHeader(t *testing.T, f *os.File, listType string, listSize uint32) {
	writeBytes(t, f, []byte("LIST"))
	writeLE(t, f, listSize)
	writeBytes(t, f, []byte(listType))
}

func writeAVIHdrChunk(t *testing.T, f *os.File, microSecPerFrame, maxBytesPerSec, totalFrames, streams, width, height uint32) {
	writeBytes(t, f, []byte("avih"))
	writeLE(t, f, uint32(56))
	for _, v := range []uint32{microSecPerFrame, maxBytesPerSec, 0, 0, totalFrames, 0, streams, 0, width, height, 0, 0, 0, 0} {
		writeLE(t, f, v)
	}
}

func writeAVIStrhChunk(t *testing.T, f *os.File, streamType string, handler []byte, scale, rate, length uint32, width, height uint16) {
	writeBytes(t, f, []byte("strh"))
	writeLE(t, f, uint32(48))
	writeBytes(t, f, []byte(streamType))
	writeBytes(t, f, handler)
	writeLE(t, f, uint32(0))
	writeLE(t, f, uint16(0))
	writeLE(t, f, uint16(0))
	writeLE(t, f, uint32(0))
	writeLE(t, f, scale)
	writeLE(t, f, rate)
	writeLE(t, f, uint32(0))
	writeLE(t, f, length)
	writeLE(t, f, uint32(0))
	writeLE(t, f, uint32(0))
	writeLE(t, f, uint32(0))
	writeLE(t, f, uint16(0))
	writeLE(t, f, uint16(0))
	writeLE(t, f, width)
	writeLE(t, f, height)
}

func writeAVIVideoStream(t *testing.T, f *os.File, handler, compression string, scale, rate, length uint32, width, height int32) {
	absH := height
	if absH < 0 {
		absH = -absH
	}
	writeAVIStrhChunk(t, f, "vids", []byte(handler), scale, rate, length, uint16(width), uint16(absH))
	writeBytes(t, f, []byte("strf"))
	writeLE(t, f, uint32(40))
	writeLE(t, f, uint32(40))
	writeLE(t, f, width)
	writeLE(t, f, height)
	writeLE(t, f, uint16(1))
	writeLE(t, f, uint16(24))
	writeBytes(t, f, []byte(compression))
	for range 5 {
		writeLE(t, f, uint32(0))
	}
}

func writeAVIAudioStream(t *testing.T, f *os.File, scale, rate, length uint32, formatTag, channels uint16, sampleRate, avgBytesPerSec uint32, blockAlign, bitsPerSample uint16) {
	writeAVIStrhChunk(t, f, "auds", []byte{0, 0, 0, 0}, scale, rate, length, 0, 0)
	writeBytes(t, f, []byte("strf"))
	writeLE(t, f, uint32(18))
	writeLE(t, f, formatTag)
	writeLE(t, f, channels)
	writeLE(t, f, sampleRate)
	writeLE(t, f, avgBytesPerSec)
	writeLE(t, f, blockAlign)
	writeLE(t, f, bitsPerSample)
	writeLE(t, f, uint16(0))
}

func makeRIFFChunk(fourCC string, size uint32, data []byte) []byte {
	out := make([]byte, 8, 8+len(data))
	copy(out, fourCC)
	binary.LittleEndian.PutUint32(out[4:], size)
	return append(out, data...)
}

func riffDataChunk(fourCC string, data []byte) []byte {
	out := makeRIFFChunk(fourCC, uint32(len(data)), data)
	if len(data)%2 != 0 {
		out = append(out, 0)
	}
	return out
}

func riffListChunk(listType string, content []byte) []byte {
	return makeRIFFChunk("LIST", uint32(len(content)+4), append([]byte(listType), content...))
}

func encodeEBMLUintMin(val uint64) []byte {
	if val == 0 {
		return []byte{0}
	}
	var buf []byte
	for v := val; v > 0; v >>= 8 {
		buf = append([]byte{byte(v)}, buf...)
	}
	return buf
}

func encodeEBMLFloat64(val float64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], math.Float64bits(val))
	return b[:]
}

func encodeEBMLID(id uint32) []byte {
	switch {
	case id>>24 != 0:
		return []byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id)}
	case id>>16 != 0:
		return []byte{byte(id >> 16), byte(id >> 8), byte(id)}
	case id>>8 != 0:
		return []byte{byte(id >> 8), byte(id)}
	default:
		return []byte{byte(id)}
	}
}

func encodeEBMLSize(size uint64) []byte {
	switch {
	case size < 0x7F:
		return []byte{byte(size) | 0x80}
	case size < 0x3FFF:
		return []byte{byte(size>>8) | 0x40, byte(size)}
	case size < 0x1FFFFF:
		return []byte{byte(size>>16) | 0x20, byte(size >> 8), byte(size)}
	case size < 0x0FFFFFFF:
		return []byte{byte(size>>24) | 0x10, byte(size >> 16), byte(size >> 8), byte(size)}
	default:
		b := make([]byte, 8)
		binary.BigEndian.PutUint64(b, size)
		b[0] = 0x01
		return b
	}
}

func ebmlElem(id uint32, data []byte) []byte {
	var buf bytes.Buffer
	buf.Write(encodeEBMLID(id))
	buf.Write(encodeEBMLSize(uint64(len(data))))
	buf.Write(data)
	return buf.Bytes()
}

func ebmlUint(id uint32, v uint64) []byte   { return ebmlElem(id, encodeEBMLUintMin(v)) }
func ebmlFloat(id uint32, v float64) []byte { return ebmlElem(id, encodeEBMLFloat64(v)) }
func ebmlStr(id uint32, s string) []byte    { return ebmlElem(id, []byte(s)) }

func buildBox(boxType string, data []byte) []byte {
	out := make([]byte, 8, 8+len(data))
	binary.BigEndian.PutUint32(out[0:4], uint32(8+len(data)))
	copy(out[4:8], boxType)
	return append(out, data...)
}

func ftypBox() []byte {
	b := make([]byte, 20)
	binary.BigEndian.PutUint32(b[0:4], 20)
	copy(b[4:8], "ftyp")
	copy(b[8:12], "isom")
	return b
}

func mvhdBox(timescale, duration uint32) []byte {
	d := make([]byte, 100)
	binary.BigEndian.PutUint32(d[12:16], timescale)
	binary.BigEndian.PutUint32(d[16:20], duration)
	return buildBox("mvhd", d)
}

func mdhdBox(timescale, duration uint32) []byte {
	d := make([]byte, 24)
	binary.BigEndian.PutUint32(d[12:16], timescale)
	binary.BigEndian.PutUint32(d[16:20], duration)
	return buildBox("mdhd", d)
}

func hdlrBox(handler string) []byte {
	d := make([]byte, 24)
	copy(d[8:12], handler)
	return buildBox("hdlr", d)
}

func createMinimalTrak(t *testing.T, handlerType string, withStsd, withEntry bool) *mp4.TrakBox {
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
		if withEntry && handlerType == "vide" {
			stsd.AddChild(mp4.CreateVisualSampleEntryBox("avc1", 1920, 1080, nil))
		}
		if withEntry && handlerType == "soun" {
			stsd.AddChild(mp4.CreateAudioSampleEntryBox("mp4a", 2, 16, 44100, nil))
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

type seekErrorReader struct{}

func (*seekErrorReader) Read([]byte) (int, error)          { return 0, os.ErrInvalid }
func (*seekErrorReader) ReadAt([]byte, int64) (int, error) { return 0, os.ErrInvalid }
func (*seekErrorReader) Seek(int64, int) (int64, error)    { return 0, os.ErrInvalid }

type namelessFileReader struct{}

func (*namelessFileReader) Read([]byte) (int, error)          { return 0, io.EOF }
func (*namelessFileReader) ReadAt([]byte, int64) (int, error) { return 0, io.EOF }
func (*namelessFileReader) Seek(int64, int) (int64, error)    { return 0, nil }
