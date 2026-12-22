package mediainfo

import (
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadElementID(t *testing.T) {
	tests := []struct {
		name    string
		input   []byte
		wantID  uint32
		wantLen int
		wantErr bool
	}{
		{"1-byte ID 0xAE", []byte{0xAE}, 0xAE, 1, false},
		{"1-byte ID 0x83", []byte{0x83}, 0x83, 1, false},
		{"2-byte ID Duration", []byte{0x44, 0x89}, 0x4489, 2, false},
		{"2-byte ID TrackType", []byte{0x83, 0x00}, 0x83, 1, false},
		{"3-byte ID TimecodeScale", []byte{0x2A, 0xD7, 0xB1}, 0x2AD7B1, 3, false},
		{"4-byte ID EBML header", []byte{0x1A, 0x45, 0xDF, 0xA3}, 0x1A45DFA3, 4, false},
		{"4-byte ID Segment", []byte{0x18, 0x53, 0x80, 0x67}, 0x18538067, 4, false},
		{"empty reader", []byte{}, 0, 0, true},
		{"truncated 2-byte", []byte{0x1A}, 0, 0, true},
		{"truncated 4-byte", []byte{0x1A, 0x45, 0xDF}, 0, 0, true},
		{"invalid leading byte 0x00", []byte{0x00}, 0, 0, true},
		{"invalid leading byte 0x01", []byte{0x01}, 0, 0, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, n, err := readElementID(bytes.NewReader(tt.input))
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantID, id)
			assert.Equal(t, tt.wantLen, n)
		})
	}
}

func TestReadVintSize(t *testing.T) {
	tests := []struct {
		name    string
		input   []byte
		wantVal int64
		wantLen int
		wantErr bool
	}{
		{"1-byte size 1", []byte{0x81}, 1, 1, false},
		{"1-byte maximum finite size", []byte{0xFE}, 126, 1, false},
		{"2-byte size 128", []byte{0x40, 0x80}, 128, 2, false},
		{"2-byte maximum finite size", []byte{0x7F, 0xFE}, 0x3FFE, 2, false},
		{"3-byte size", []byte{0x20, 0x01, 0x00}, 256, 3, false},
		{"4-byte size", []byte{0x10, 0x00, 0x01, 0x00}, 256, 4, false},
		{"5-byte size", []byte{0x08, 0x00, 0x00, 0x01, 0x00}, 256, 5, false},
		{"6-byte size", []byte{0x04, 0x00, 0x00, 0x00, 0x01, 0x00}, 256, 6, false},
		{"7-byte size", []byte{0x02, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00}, 256, 7, false},
		{"8-byte size", []byte{0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00}, 256, 8, false},
		{"unknown size 1-byte", []byte{0xFF}, -1, 1, false},
		{"empty reader", []byte{}, 0, 0, true},
		{"truncated 2-byte", []byte{0x40}, 0, 0, true},
		{"invalid leading byte 0x00", []byte{0x00}, 0, 0, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			val, n, err := readVintSize(bytes.NewReader(tt.input))
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantVal, val)
			assert.Equal(t, tt.wantLen, n)
		})
	}
}

func TestParseFloatEBML(t *testing.T) {
	t.Run("empty data", func(t *testing.T) {
		assert.Equal(t, 0.0, parseFloatEBML([]byte{}))
	})

	t.Run("invalid length", func(t *testing.T) {
		assert.Equal(t, 0.0, parseFloatEBML([]byte{0x01, 0x02, 0x03}))
	})

	t.Run("float32", func(t *testing.T) {
		var buf [4]byte
		binary.BigEndian.PutUint32(buf[:], math.Float32bits(3.14))
		result := parseFloatEBML(buf[:])
		assert.InDelta(t, 3.14, result, 0.001)
	})

	t.Run("float64", func(t *testing.T) {
		var buf [8]byte
		binary.BigEndian.PutUint64(buf[:], math.Float64bits(2.718281828))
		result := parseFloatEBML(buf[:])
		assert.InDelta(t, 2.718281828, result, 0.0001)
	})

	t.Run("float32 zero", func(t *testing.T) {
		assert.Equal(t, 0.0, parseFloatEBML([]byte{0, 0, 0, 0}))
	})

	t.Run("float64 zero", func(t *testing.T) {
		assert.Equal(t, 0.0, parseFloatEBML([]byte{0, 0, 0, 0, 0, 0, 0, 0}))
	})
}

func TestSkipBytes_NonSeeker(t *testing.T) {
	data := []byte{0x01, 0x02, 0x03, 0x04, 0x05}
	r := &readerWithoutSeeker{data: data}

	er := newEBMLReader(r)
	require.NoError(t, er.skipBytes(3))

	buf := make([]byte, 1)
	_, err := r.Read(buf)
	require.NoError(t, err)
	assert.Equal(t, byte(0x04), buf[0])
}

func TestSkipBytes_Zero(t *testing.T) {
	data := []byte{0x01}
	r := bytes.NewReader(data)
	er := newEBMLReader(r)
	require.NoError(t, er.skipBytes(0))
	require.NoError(t, er.skipBytes(-1))
}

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

func TestMKVUnknownSegmentDoesNotTruncateAt127Bytes(t *testing.T) {
	// A streaming Segment has a one-byte unknown-size marker. The valid Void
	// payload puts Info after byte 127, where the old finite-size interpretation
	// incorrectly stopped parsing the Segment.
	payload := mkvTestEBMLElement(0xec, make([]byte, 128))
	info := append(mkvTestEBMLElement(elemTimecodeScale, uintData(1000000)), mkvTestEBMLElement(elemDuration, floatData(2000))...)
	payload = append(payload, mkvTestEBMLElement(elemInfo, info)...)
	data := append([]byte{0x18, 0x53, 0x80, 0x67, 0xff}, payload...)
	result, err := analyzeMKV(bytes.NewReader(data))
	require.NoError(t, err)
	require.Equal(t, &VideoInfo{Container: "mkv", Duration: 2}, result)
}

func TestEBMLRejectsUnknownScalarBeforeConsumingPayload(t *testing.T) {
	// The old parser accepted this invalid scalar as a finite 127-byte value.
	r := bytes.NewReader(append([]byte{0x83, 0xff}, make([]byte, 127)...))
	elem, err := newEBMLReader(r).readElement()
	require.Nil(t, elem)
	require.EqualError(t, err, "unknown size for non-master element 0x83")
	require.Equal(t, 127, r.Len())
}
