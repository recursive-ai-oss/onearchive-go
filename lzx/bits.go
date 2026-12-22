package lzx

import "encoding/binary"

// bitReader reads 16-bit little-endian words, most significant bit first
// ([MS-PATCH] 2). Past the end of src it supplies zeros, which overrun reports.
type bitReader struct {
	src []byte
	pos int    // bytes of src taken into acc, counting the zeros past its end
	acc uint64 // the next bit is the top one
	n   uint   // bits in acc
}

// fill makes at least 49 bits available.
func (b *bitReader) fill() {
	for b.n <= 48 {
		var w uint64
		if p := b.pos; p+2 <= len(b.src) {
			w = uint64(binary.LittleEndian.Uint16(b.src[p:]))
		}
		b.pos += 2
		b.acc |= w << (48 - b.n)
		b.n += 16
	}
}

// take consumes k bits, which must be available.
func (b *bitReader) take(k uint) {
	b.acc <<= k
	b.n -= k
}

// read returns the next k bits, at most 32.
func (b *bitReader) read(k uint) uint32 {
	if b.n < k {
		b.fill()
	}
	v := uint32(b.acc >> (64 - k)) // a shift by 64 gives 0, so k may be 0
	b.take(k)
	return v
}

// used is the number of bytes of src up to and including the word that holds
// the last bit consumed.
func (b *bitReader) used() int { return b.pos - int(b.n/16)*2 }

// overrun reports whether bits past the end of src have been consumed.
func (b *bitReader) overrun() bool { return b.used() > len(b.src) }

// align drops the rest of the current word and leaves pos at the next one.
func (b *bitReader) align() {
	b.pos = b.used()
	b.acc, b.n = 0, 0
}
