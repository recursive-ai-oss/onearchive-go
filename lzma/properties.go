package lzma

import (
	"encoding/binary"
	"fmt"
	"math"

	"recursiveai.org/go/onearchive/internal/core"
)

// DefaultMaxDictionarySize is the largest dictionary a decoder accepts unless
// Limits.MaxWindowSize says otherwise: 128 MiB.
const DefaultMaxDictionarySize = 128 << 20

// PropertiesSize is the length of the encoded form of Properties.
const PropertiesSize = 5

// Properties are what a decoder needs to know about a bare LZMA stream.
// Formats that embed LZMA, such as 7z and zip, store them in five bytes.
type Properties struct {
	LC             int    // literal context bits, 0 to 8
	LP             int    // literal position bits, 0 to 4
	PB             int    // position bits, 0 to 4
	DictionarySize uint32 // a decoder raises a smaller value to 4096
}

func (p Properties) check() error {
	if p.LC < 0 || p.LC > 8 || p.LP < 0 || p.LP > 4 || p.PB < 0 || p.PB > 4 {
		return core.Invalid(fmt.Errorf("lzma: properties out of range: lc %d (0 to 8), lp %d (0 to 4), pb %d (0 to 4)", p.LC, p.LP, p.PB))
	}
	return nil
}

// Append appends the five-byte form of p: the byte (PB*5+LP)*9+LC and the
// dictionary size, little endian. It fails if LC, LP or PB is out of range.
func (p Properties) Append(dst []byte) ([]byte, error) {
	if err := p.check(); err != nil {
		return dst, err
	}
	dst = append(dst, byte((p.PB*5+p.LP)*9+p.LC))
	return binary.LittleEndian.AppendUint32(dst, p.DictionarySize), nil
}

// ParseProperties reads the five-byte form. b must be exactly that long. The
// error matches ErrFormat.
func ParseProperties(b []byte) (Properties, error) {
	if len(b) != PropertiesSize {
		return Properties{}, &FormatError{Format: "lzma", Offset: -1, Expected: "5 bytes of properties"}
	}
	d := int(b[0])
	if d >= 9*5*5 {
		return Properties{}, &FormatError{Format: "lzma", Offset: 0, Expected: "a properties byte below 225"}
	}
	return Properties{LC: d % 9, LP: d / 9 % 5, PB: d / 45, DictionarySize: binary.LittleEndian.Uint32(b[1:])}, nil
}

// DictionarySize returns the dictionary size that an LZMA2 property byte stands
// for. The bytes above 40 stand for none, and give an error matching
// ErrFormat.
func DictionarySize(property byte) (uint32, error) {
	switch {
	case property > 40:
		return 0, &FormatError{Format: "lzma2", Offset: -1, Expected: "a dictionary property of at most 40"}
	case property == 40:
		return math.MaxUint32, nil
	}
	return (2 | uint32(property&1)) << (property/2 + 11), nil
}

// DictionaryProperty returns the smallest LZMA2 property byte whose dictionary
// holds size bytes.
func DictionaryProperty(size uint32) byte {
	for p := byte(0); p < 40; p++ {
		if n, _ := DictionarySize(p); n >= size {
			return p
		}
	}
	return 40
}
