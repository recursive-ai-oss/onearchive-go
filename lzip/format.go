package lzip

import (
	"fmt"
	"math/bits"

	"recursiveai.org/go/onearchive/internal/core"
)

// The layout is that of "File format" in the lzip manual.

const (
	magic       = "LZIP"
	version     = 1
	headerSize  = 6
	trailerSize = 20

	// The LZMA properties of every member.
	literalContextBits  = 3
	literalPositionBits = 0
	positionBits        = 2
)

// The range of dictionary sizes of the format.
const (
	MinDictionarySize = 1 << 12
	MaxDictionarySize = 1 << 29
)

// DictionarySize returns the dictionary size that the coded byte of a member
// header stands for: a power of two from bits 0 to 4, less as many sixteenths
// of it as bits 5 to 7 say.
func DictionarySize(code byte) (uint32, error) {
	log := int(code & 0x1F)
	if log >= 12 && log <= 29 {
		size := uint32(1)<<log - uint32(code>>5)<<(log-4)
		if size >= MinDictionarySize {
			return size, nil
		}
	}
	return 0, fmt.Errorf("%w: lzip: %#02x codes no dictionary size", ErrFormat, code)
}

// DictionaryByte returns the coded byte of the smallest size the format can
// state that is at least n, which must be from MinDictionarySize to
// MaxDictionarySize.
func DictionaryByte(n uint32) (byte, error) {
	if n < MinDictionarySize || n > MaxDictionarySize {
		return 0, core.Invalid(fmt.Errorf("lzip: dictionary size %d is not between %d and %d", n, MinDictionarySize, MaxDictionarySize))
	}
	log := bits.Len32(n - 1)
	sixteenths := (uint32(1)<<log - n) >> (log - 4)
	return byte(sixteenths<<5 | uint32(log)), nil
}
