// Package brotlibits holds the parts of Brotli (RFC 7932) that the codec and
// its public low-level layer are both built on: bit input and output, prefix
// codes, and the static dictionary. It trusts its callers.
package brotlibits

import "encoding/binary"

// Writer appends bits to Out, least significant first (RFC 7932 1.5.1).
type Writer struct {
	Out []byte
	val uint64 // the n bits not yet in Out
	n   uint   // below 32 between calls
}

// Put appends the low n bits of v, n <= 32. The other bits of v must be zero.
func (w *Writer) Put(n uint, v uint32) {
	w.val |= uint64(v) << (w.n & 63)
	w.n += n
	if w.n >= 32 {
		w.Out = binary.LittleEndian.AppendUint32(w.Out, uint32(w.val))
		w.val >>= 32
		w.n -= 32
	}
}

// Align pads with zeros to a byte boundary and moves every bit to Out.
func (w *Writer) Align() {
	for ; w.n >= 8; w.n -= 8 {
		w.Out = append(w.Out, byte(w.val))
		w.val >>= 8
	}
	if w.n > 0 {
		w.Out = append(w.Out, byte(w.val))
		w.val, w.n = 0, 0
	}
}

// Append appends whole bytes; the writer must be aligned.
func (w *Writer) Append(p []byte) { w.Out = append(w.Out, p...) }

// Len returns the number of bits written.
func (w *Writer) Len() int { return 8*len(w.Out) + int(w.n) }

// State is a place to return to.
type State struct {
	Len int // of Out
	val uint64
	N   uint // bits not yet in Out
}

// State returns the current place.
func (w *Writer) State() State { return State{len(w.Out), w.val, w.n} }

// Flush moves the whole bytes held back to Out.
func (w *Writer) Flush() {
	for ; w.n >= 8; w.n -= 8 {
		w.Out = append(w.Out, byte(w.val))
		w.val >>= 8
	}
}

// Drop forgets the first k bytes held back, k at most N/8.
func (s *State) Drop(k int) {
	s.val >>= 8 * uint(k)
	s.N -= 8 * uint(k)
}

// Rewind returns to s.
func (w *Writer) Rewind(s State) { w.Out, w.val, w.n = w.Out[:s.Len], s.val, s.N }

// Take hands the unwritten bits, fewer than 8, to a caller that packs bits
// itself after Out. Give returns them.
func (w *Writer) Take() (bits uint64, n uint) {
	w.Flush()
	return w.val, w.n
}

// Give sets Out and the n < 8 bits that follow it.
func (w *Writer) Give(out []byte, bits uint64, n uint) { w.Out, w.val, w.n = out, bits, n }
