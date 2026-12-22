package flatecore

import (
	"encoding/binary"
	"slices"
)

// bitWriter appends bits, least significant first. The space for a block is
// reserved from its exact size before it is written, so writing needs no checks
// for growth.
type bitWriter struct {
	out []byte
	acc uint64
	n   uint32 // bits held in acc, below 8 between calls
}

// reserve makes room for nbits more bits.
func (w *bitWriter) reserve(nbits int) {
	w.out = slices.Grow(w.out, (nbits+int(w.n))/8+16)
}

// put adds at most 56-w.n bits without emitting them.
func (w *bitWriter) put(v uint64, n uint32) {
	w.acc |= v << (w.n & 63)
	w.n += n
}

// emit moves whole bytes from the accumulator to the output.
func (w *bitWriter) emit() {
	k := len(w.out)
	binary.LittleEndian.PutUint64(w.out[k:k+8], w.acc)
	w.out = w.out[:k+int(w.n>>3)]
	w.acc >>= (w.n &^ 7) & 63
	w.n &= 7
}

func (w *bitWriter) add(v uint32, n uint32) {
	w.put(uint64(v), n)
	for w.n >= 8 {
		w.out = append(w.out, byte(w.acc))
		w.acc >>= 8
		w.n -= 8
	}
}

// align pads with zero bits to a byte boundary.
func (w *bitWriter) align() {
	if w.n > 0 {
		w.out = append(w.out, byte(w.acc))
		w.acc, w.n = 0, 0
	}
}

// stored writes p as stored blocks (RFC 1951 3.2.4).
func (w *bitWriter) stored(p []byte, final bool) {
	for {
		n := min(len(p), 0xFFFF)
		var f uint32
		if final && n == len(p) {
			f = 1
		}
		w.add(f, 3)
		w.align()
		w.out = append(w.out, byte(n), byte(n>>8), byte(^n), byte(^n>>8))
		w.out = append(w.out, p[:n]...)
		if p = p[n:]; len(p) == 0 {
			return
		}
	}
}
