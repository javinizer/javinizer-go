package mediainfo

import (
	"encoding/binary"
	"math"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func writeBytes(t *testing.T, f *os.File, data []byte) {
	_, err := f.Write(data)
	require.NoError(t, err)
}

func writeByte(t *testing.T, f *os.File, b byte) {
	err := binary.Write(f, binary.LittleEndian, b)
	require.NoError(t, err)
}

func writeUint32LE(t *testing.T, f *os.File, value uint32) {
	err := binary.Write(f, binary.LittleEndian, value)
	require.NoError(t, err)
}

func writeInt32LE(t *testing.T, f *os.File, value int32) {
	err := binary.Write(f, binary.LittleEndian, value)
	require.NoError(t, err)
}

func writeUint16LE(t *testing.T, f *os.File, value uint16) {
	err := binary.Write(f, binary.LittleEndian, value)
	require.NoError(t, err)
}

func writeAVIRIFFHeader(t *testing.T, f *os.File, fileSize uint32) {
	writeBytes(t, f, []byte("RIFF"))
	writeUint32LE(t, f, fileSize)
	writeBytes(t, f, []byte("AVI "))
}

func writeAVILISTHeader(t *testing.T, f *os.File, listType string, listSize uint32) {
	writeBytes(t, f, []byte("LIST"))
	writeUint32LE(t, f, listSize)
	writeBytes(t, f, []byte(listType))
}

func writeAVIHdrChunk(t *testing.T, f *os.File, microSecPerFrame, maxBytesPerSec, totalFrames, streams, width, height uint32) {
	writeBytes(t, f, []byte("avih"))
	writeUint32LE(t, f, 56)
	writeUint32LE(t, f, microSecPerFrame)
	writeUint32LE(t, f, maxBytesPerSec)
	writeUint32LE(t, f, 0)
	writeUint32LE(t, f, 0)
	writeUint32LE(t, f, totalFrames)
	writeUint32LE(t, f, 0)
	writeUint32LE(t, f, streams)
	writeUint32LE(t, f, 0)
	writeUint32LE(t, f, width)
	writeUint32LE(t, f, height)
	for range 4 {
		writeUint32LE(t, f, 0)
	}
}

func writeAVIStrhChunk(t *testing.T, f *os.File, streamType string, handler []byte, scale, rate, length uint32, width, height uint16) {
	writeBytes(t, f, []byte("strh"))
	writeUint32LE(t, f, 48)
	writeBytes(t, f, []byte(streamType))
	writeBytes(t, f, handler)
	writeUint32LE(t, f, 0)
	writeUint16LE(t, f, 0)
	writeUint16LE(t, f, 0)
	writeUint32LE(t, f, 0)
	writeUint32LE(t, f, scale)
	writeUint32LE(t, f, rate)
	writeUint32LE(t, f, 0)
	writeUint32LE(t, f, length)
	writeUint32LE(t, f, 0)
	writeUint32LE(t, f, 0)
	writeUint32LE(t, f, 0)
	writeUint16LE(t, f, 0)
	writeUint16LE(t, f, 0)
	writeUint16LE(t, f, width)
	writeUint16LE(t, f, height)
}

func writeAVIVideoStrfChunk(t *testing.T, f *os.File, width, height int32, compression string) {
	writeBytes(t, f, []byte("strf"))
	writeUint32LE(t, f, 40)
	writeUint32LE(t, f, 40)
	writeInt32LE(t, f, width)
	writeInt32LE(t, f, height)
	writeUint16LE(t, f, 1)
	writeUint16LE(t, f, 24)
	writeBytes(t, f, []byte(compression))
	writeUint32LE(t, f, 0)
	writeInt32LE(t, f, 0)
	writeInt32LE(t, f, 0)
	writeUint32LE(t, f, 0)
	writeUint32LE(t, f, 0)
}

func writeAVIAudioStrfChunk(t *testing.T, f *os.File, formatTag, channels uint16, sampleRate, avgBytesPerSec uint32, blockAlign, bitsPerSample uint16, includeCBSize bool) {
	writeBytes(t, f, []byte("strf"))
	writeUint32LE(t, f, 18)
	writeUint16LE(t, f, formatTag)
	writeUint16LE(t, f, channels)
	writeUint32LE(t, f, sampleRate)
	writeUint32LE(t, f, avgBytesPerSec)
	writeUint16LE(t, f, blockAlign)
	writeUint16LE(t, f, bitsPerSample)
	if includeCBSize {
		writeUint16LE(t, f, 0)
	}
}

func writeAVIVideoStream(t *testing.T, f *os.File, handler, compression string, scale, rate, length uint32, width, height int32) {
	absH := height
	if absH < 0 {
		absH = -absH
	}
	writeAVIStrhChunk(t, f, "vids", []byte(handler), scale, rate, length, uint16(width), uint16(absH))
	writeAVIVideoStrfChunk(t, f, width, height, compression)
}

func writeAVIAudioStream(t *testing.T, f *os.File, scale, rate, length uint32, formatTag, channels uint16, sampleRate, avgBytesPerSec uint32, blockAlign, bitsPerSample uint16, includeCBSize bool) {
	writeAVIStrhChunk(t, f, "auds", []byte{0, 0, 0, 0}, scale, rate, length, 0, 0)
	writeAVIAudioStrfChunk(t, f, formatTag, channels, sampleRate, avgBytesPerSec, blockAlign, bitsPerSample, includeCBSize)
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
