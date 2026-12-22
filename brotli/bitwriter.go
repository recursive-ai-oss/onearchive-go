package brotli

import "encoding/binary"

// bitWriter appends bits to out, least significant first (RFC 7932 1.5.1).
type bitWriter struct {
	out []byte
	val uint64 // the n bits not yet in out
	n   uint   // below 32 between calls
}

// write appends the low n bits of v, n <= 32. The other bits of v must be zero.
func (w *bitWriter) write(n uint, v uint32) {
	w.val |= uint64(v) << (w.n & 63)
	w.n += n
	if w.n >= 32 {
		w.out = binary.LittleEndian.AppendUint32(w.out, uint32(w.val))
		w.val >>= 32
		w.n -= 32
	}
}

// align pads with zeros to a byte boundary and moves every bit to out.
func (w *bitWriter) align() {
	for ; w.n >= 8; w.n -= 8 {
		w.out = append(w.out, byte(w.val))
		w.val >>= 8
	}
	if w.n > 0 {
		w.out = append(w.out, byte(w.val))
		w.val, w.n = 0, 0
	}
}

// bytes appends whole bytes; the writer must be aligned.
func (w *bitWriter) bytes(p []byte) { w.out = append(w.out, p...) }

// length returns the number of bits written.
func (w *bitWriter) length() int { return 8*len(w.out) + int(w.n) }

// bitState is a place to return to.
type bitState struct {
	len int
	val uint64
	n   uint
}

func (w *bitWriter) state() bitState   { return bitState{len(w.out), w.val, w.n} }
func (w *bitWriter) rewind(s bitState) { w.out, w.val, w.n = w.out[:s.len], s.val, s.n }
