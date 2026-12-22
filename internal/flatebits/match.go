package flatebits

import (
	"encoding/binary"
	"math/bits"
)

// HashBits is the width of the four-byte hash.
const HashBits = 15

// Load32 reads b[i:i+4], little endian.
func Load32(b []byte, i int) uint32 { return binary.LittleEndian.Uint32(b[i:]) }

// Hash4 hashes four bytes to HashBits bits.
func Hash4(v uint32) uint32 { return v * 2654435761 >> (32 - HashBits) }

// MatchLen is how many bytes from b[c:] and b[i:] agree, up to limit, where
// c < i and i+limit <= len(b).
func MatchLen(b []byte, c, i, limit int) int {
	x, y := b[c:c+limit], b[i:i+limit]
	n := 0
	for len(x) >= 8 && len(y) >= 8 {
		if d := binary.LittleEndian.Uint64(x) ^ binary.LittleEndian.Uint64(y); d != 0 {
			return n + bits.TrailingZeros64(d)>>3
		}
		x, y, n = x[8:], y[8:], n+8
	}
	y = y[:len(x)]
	for k, v := range x {
		if y[k] != v {
			return n + k
		}
	}
	return limit
}
