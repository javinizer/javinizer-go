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

func writeAVIRIFFHeader(t *testing.T, f *os.File, size uint32) {
	writeBytes(t, f, []byte("RIFF"))
	writeLE(t, f, size)
	writeBytes(t, f, []byte("AVI "))
}

func writeAVILISTHeader(t *testing.T, f *os.File, kind string, size uint32) {
	writeBytes(t, f, []byte("LIST"))
	writeLE(t, f, size)
	writeBytes(t, f, []byte(kind))
}

func writeAVIHdrChunk(t *testing.T, f *os.File, usPerFrame, maxBPS, frames, streams, w, h uint32) {
	writeBytes(t, f, []byte("avih"))
	writeLE(t, f, uint32(56))
	writeLE(t, f, [14]uint32{usPerFrame, maxBPS, 0, 0, frames, 0, streams, 0, w, h})
}

func writeAVIStrhChunk(t *testing.T, f *os.File, kind string, handler []byte, scale, rate, length uint32, w, h uint16) {
	writeBytes(t, f, []byte("strh"))
	writeLE(t, f, uint32(48))
	writeBytes(t, f, []byte(kind))
	writeBytes(t, f, handler)
	writeLE(t, f, struct {
		Flags              uint32
		Priority, Language uint16
		InitFrames         uint32
		Scale, Rate, Start uint32
		Length, SugBuf     uint32
		Quality, SampleSz  uint32
		L, T, R, B         uint16
	}{Scale: scale, Rate: rate, Length: length, R: w, B: h})
}

func writeAVIVideoStream(t *testing.T, f *os.File, handler, comp string, scale, rate, length uint32, w, h int32) {
	absH := h
	if absH < 0 {
		absH = -absH
	}
	writeAVIStrhChunk(t, f, "vids", []byte(handler), scale, rate, length, uint16(w), uint16(absH))
	writeBytes(t, f, []byte("strf"))
	writeLE(t, f, struct {
		Chunk, Size uint32
		W, H        int32
		Planes, Bit uint16
	}{40, 40, w, h, 1, 24})
	writeBytes(t, f, []byte(comp))
	writeLE(t, f, [5]uint32{})
}

func writeAVIAudioStream(t *testing.T, f *os.File, scale, rate, length uint32, tag, ch uint16, sr, bps uint32, align, bits uint16) {
	writeAVIStrhChunk(t, f, "auds", []byte{0, 0, 0, 0}, scale, rate, length, 0, 0)
	writeBytes(t, f, []byte("strf"))
	writeLE(t, f, struct {
		Chunk       uint32
		Tag, Ch     uint16
		SR, BPS     uint32
		Align, Bits uint16
		Extra       uint16
	}{18, tag, ch, sr, bps, align, bits, 0})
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

func riffListChunk(kind string, content []byte) []byte {
	return makeRIFFChunk("LIST", uint32(len(content)+4), append([]byte(kind), content...))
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
	return append(append(encodeEBMLID(id), encodeEBMLSize(uint64(len(data)))...), data...)
}
func ebmlUint(id uint32, v uint64) []byte   { return ebmlElem(id, encodeEBMLUintMin(v)) }
func ebmlFloat(id uint32, v float64) []byte { return ebmlElem(id, encodeEBMLFloat64(v)) }
func ebmlStr(id uint32, s string) []byte    { return ebmlElem(id, []byte(s)) }

func buildBox(typ string, data []byte) []byte {
	out := make([]byte, 8, 8+len(data))
	binary.BigEndian.PutUint32(out[0:4], uint32(8+len(data)))
	copy(out[4:8], typ)
	return append(out, data...)
}

func ftypBox() []byte {
	b := make([]byte, 20)
	binary.BigEndian.PutUint32(b[0:4], 20)
	copy(b[4:12], "ftypisom")
	return b
}

func mvhdBox(ts, dur uint32) []byte {
	d := make([]byte, 100)
	binary.BigEndian.PutUint32(d[12:16], ts)
	binary.BigEndian.PutUint32(d[16:20], dur)
	return buildBox("mvhd", d)
}

func mdhdBox(ts, dur uint32) []byte {
	d := make([]byte, 24)
	binary.BigEndian.PutUint32(d[12:16], ts)
	binary.BigEndian.PutUint32(d[16:20], dur)
	return buildBox("mdhd", d)
}

func hdlrBox(handler string) []byte {
	d := make([]byte, 24)
	copy(d[8:12], handler)
	return buildBox("hdlr", d)
}

func createMinimalTrak(t *testing.T, handlerType string, withStsd, withEntry bool) *mp4.TrakBox {
	t.Helper()
	trak, mdia, minf, stbl := mp4.NewTrakBox(), mp4.NewMdiaBox(), mp4.NewMinfBox(), mp4.NewStblBox()
	hdlr, err := mp4.CreateHdlr(handlerType)
	require.NoError(t, err)
	mdia.Hdlr = hdlr
	mdia.AddChild(hdlr)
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

func (r *parserSeekFailure) Seek(o int64, w int) (int64, error) {
	if r.fail(o, w) {
		return 0, errParserSeek
	}
	return r.Reader.Seek(o, w)
}

type seekFailFileReader struct {
	*bytes.Reader
	failSeekAfter, seekCount int
}

func (s *seekFailFileReader) Seek(o int64, w int) (int64, error) {
	if s.seekCount++; s.seekCount > s.failSeekAfter {
		return 0, errors.New("seek error")
	}
	return s.Reader.Seek(o, w)
}

type seekErrorReader struct{}

func (*seekErrorReader) Read([]byte) (int, error)          { return 0, os.ErrInvalid }
func (*seekErrorReader) ReadAt([]byte, int64) (int, error) { return 0, os.ErrInvalid }
func (*seekErrorReader) Seek(int64, int) (int64, error)    { return 0, os.ErrInvalid }

type namelessFileReader struct{}

func (*namelessFileReader) Read([]byte) (int, error)          { return 0, io.EOF }
func (*namelessFileReader) ReadAt([]byte, int64) (int, error) { return 0, io.EOF }
func (*namelessFileReader) Seek(int64, int) (int64, error)    { return 0, nil }
