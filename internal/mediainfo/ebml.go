package mediainfo

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
)

type ebmlElement struct {
	id   uint32
	size int64
	data []byte
}

func readLeadingVint(r io.Reader, maxLen int, stripMarker bool, invalidFmt string) (uint64, int, error) {
	var buf [1]byte
	if _, err := io.ReadFull(r, buf[:]); err != nil {
		return 0, 0, err
	}
	b := buf[0]
	length := 0
	var mask byte
	for i := 0; i < maxLen; i++ {
		bit := byte(0x80 >> i)
		if b&bit != 0 {
			length = i + 1
			mask = bit - 1
			break
		}
	}
	if length == 0 {
		return 0, 0, fmt.Errorf(invalidFmt, b)
	}
	val := uint64(b)
	if stripMarker {
		val = uint64(b & mask)
	}
	if length > 1 {
		rest := make([]byte, length-1)
		if _, err := io.ReadFull(r, rest); err != nil {
			return 0, 0, err
		}
		for _, rb := range rest {
			val = (val << 8) | uint64(rb)
		}
	}
	return val, length, nil
}

func readElementID(r io.Reader) (uint32, int, error) {
	val, length, err := readLeadingVint(r, 4, false, "unsupported element ID length (byte: 0x%02x)")
	return uint32(val), length, err
}

func readVintSize(r io.Reader) (int64, int, error) {
	val, length, err := readLeadingVint(r, 8, true, "invalid vint size leading byte: 0x%02x")
	if err != nil {
		return 0, 0, err
	}
	if int64(val) == (int64(1)<<uint(7*length))-1 {
		return -1, length, nil
	}
	return int64(val), length, nil
}

type ebmlReader struct {
	r io.Reader
}

func newEBMLReader(r io.Reader) *ebmlReader {
	return &ebmlReader{r: r}
}

func (er *ebmlReader) readElement() (*ebmlElement, error) {
	id, idLen, err := readElementID(er.r)
	if err != nil {
		return nil, err
	}

	size, sizeLen, err := readVintSize(er.r)
	if err != nil {
		return nil, err
	}

	_ = idLen
	_ = sizeLen

	elem := &ebmlElement{
		id:   id,
		size: size,
	}

	knownMaster := isKnownMasterElement(id)
	if knownMaster && size != 0 {
		elem.data = nil
		return elem, nil
	}

	if size < 0 {
		return nil, fmt.Errorf("unknown size for non-master element 0x%X", id)
	}

	const maxElementSize = 16 * 1024 * 1024
	if size > maxElementSize {
		if err := er.skipBytes(size); err != nil {
			return nil, fmt.Errorf("failed to skip oversized element 0x%X (%d bytes): %w", id, size, err)
		}
		elem.size = size
		elem.data = nil
		return elem, nil
	}

	if size > 0 {
		data := make([]byte, size)
		if _, err := io.ReadFull(er.r, data); err != nil {
			return nil, err
		}
		elem.data = data
	}

	return elem, nil
}

func isKnownMasterElement(id uint32) bool {
	switch id {
	case 0x1A45DFA3, 0x18538067, 0x1549A966, 0x1654AE6B,
		0xAE, 0xE0, 0xE1, 0x1C53BB6B, 0x1F43B675:
		return true
	}
	return false
}

type limitedSeekReader struct {
	r   io.ReadSeeker
	rem int64
}

func (l *limitedSeekReader) Read(p []byte) (int, error) {
	if l.rem <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > l.rem {
		p = p[:l.rem]
	}
	n, err := l.r.Read(p)
	l.rem -= int64(n)
	return n, err
}

func (l *limitedSeekReader) Seek(offset int64, whence int) (int64, error) {
	if offset > l.rem {
		return 0, io.EOF
	}
	pos, err := l.r.Seek(offset, whence)
	if err != nil {
		return pos, err
	}
	l.rem -= offset
	return pos, nil
}

func (er *ebmlReader) subReader(size int64) *ebmlReader {
	if size <= 0 {
		return newEBMLReader(er.r)
	}
	if rs, ok := er.r.(io.ReadSeeker); ok {
		return newEBMLReader(&limitedSeekReader{r: rs, rem: size})
	}
	return newEBMLReader(io.LimitReader(er.r, size))
}

func (er *ebmlReader) skipBytes(n int64) error {
	if n <= 0 {
		return nil
	}
	if seeker, ok := er.r.(io.Seeker); ok {
		_, err := seeker.Seek(n, io.SeekCurrent)
		return err
	}
	_, err := io.CopyN(io.Discard, er.r, n)
	return err
}

func parseUint(data []byte) uint64 {
	if len(data) == 0 {
		return 0
	}
	val := uint64(0)
	for _, b := range data {
		val = (val << 8) | uint64(b)
	}
	return val
}

func parseFloatEBML(data []byte) float64 {
	if len(data) == 0 {
		return 0
	}
	switch len(data) {
	case 4:
		bits := binary.BigEndian.Uint32(data)
		return float64(math.Float32frombits(bits))
	case 8:
		bits := binary.BigEndian.Uint64(data)
		return math.Float64frombits(bits)
	default:
		return 0
	}
}

func parseString(data []byte) string {
	return string(data)
}
