package zstd

import (
	"encoding/binary"
	"math/bits"
)

// backReader reads the bitstreams of RFC 8878 section 4, which are written
// forwards and read from their last bit to their first. n counts the unread
// bits; it goes negative when more were taken than the stream holds, which
// reads as zeros.
type backReader struct {
	in []byte
	n  int
}

// init starts reading in. It reports false if in does not end with the marker
// bit that closes a stream.
func (b *backReader) init(in []byte) bool {
	b.in, b.n = in, 0
	if len(in) == 0 || in[len(in)-1] == 0 {
		return false
	}
	b.n = (len(in)-1)*8 + bits.Len8(in[len(in)-1]) - 1
	return true
}

// load returns the unread bits of in with the next one, bit n-1, at the top. At
// least 57 bits are valid, unless the stream ends sooner; what follows its end
// is zero.
func load(in []byte, n int) uint64 {
	// Bit n-1, the next one, is in byte (n-1)/8: load the eight ending there.
	if i := (n+7)>>3 - 8; i >= 0 && i+8 <= len(in) {
		return binary.LittleEndian.Uint64(in[i:]) << (uint(-n) & 7)
	}
	return loadShort(in, n)
}

// loadShort is load for the first bytes of a stream.
func loadShort(in []byte, n int) uint64 {
	if n <= 0 {
		return 0
	}
	var v uint64
	for k := min(len(in), 8) - 1; k >= 0; k-- {
		v = v<<8 | uint64(in[k])
	}
	return v << (uint(64-n) & 63)
}

// read takes the next k bits, at most 57.
func (b *backReader) read(k uint) uint32 {
	v := uint32(load(b.in, b.n) >> (64 - k))
	b.n -= int(k)
	return v
}
