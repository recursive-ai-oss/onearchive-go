package brotlicore

import (
	"errors"

	"recursiveai.org/go/onearchive/internal/brotlibits"
)

// BitWriter writes a stream of bits, the least significant bit of each byte
// first (RFC 7932 1.5.1), to a buffer. The zero value is ready. Take the whole
// bytes written with Bytes and Discard; a byte that is not yet full stays behind
// until more bits or Align complete it.
type BitWriter struct {
	bits    brotlibits.Writer
	off     int   // bytes of bits.Out already discarded
	gone    int64 // bytes written and no longer in bits.Out[off:]
	builder *brotlibits.Builder
}

// Reset drops what has been written and makes the writer append to dst; the
// bytes dst already holds count as waiting in Bytes but not in BitLen.
// Reset(nil) is a fresh start; Reset(w.Bytes()[:0]) one that keeps the memory.
// Marks taken before are no longer of use.
func (w *BitWriter) Reset(dst []byte) {
	w.bits = brotlibits.Writer{Out: dst}
	w.off, w.gone = 0, -int64(len(dst))
}

// Bytes returns the whole bytes written and not yet discarded. The slice is
// valid until the next call that writes, discards, rewinds or resets.
func (w *BitWriter) Bytes() []byte {
	w.bits.Flush()
	return w.bits.Out[w.off:]
}

// Discard drops the first n bytes of Bytes, after the caller has used them.
// n is bounded to what is there.
func (w *BitWriter) Discard(n int) {
	w.bits.Flush()
	n = max(0, min(n, len(w.bits.Out)-w.off))
	w.off += n
	w.gone += int64(n)
	switch {
	case w.off == len(w.bits.Out):
		w.bits.Out, w.off = w.bits.Out[:0], 0
	case w.off > len(w.bits.Out)/2:
		w.bits.Out, w.off = w.bits.Out[:copy(w.bits.Out, w.bits.Out[w.off:])], 0
	}
}

// whole is the number of bytes moved to the buffer since the last Reset.
func (w *BitWriter) whole() int64 { return w.gone + int64(len(w.bits.Out)-w.off) }

// BitLen is the number of bits written since the last Reset, discarded ones
// included.
func (w *BitWriter) BitLen() int64 { return 8*w.whole() + int64(w.bits.State().N) }

// WriteBits writes the low n bits of v, the least significant first; n is from
// 0 to 32.
func (w *BitWriter) WriteBits(v uint32, n int) error {
	if n < 0 || n > 32 {
		return errors.New("brotlicore: a write of more than 32 bits, or less than none")
	}
	w.bits.Put(uint(n), uint32(uint64(v)&(1<<n-1)))
	return nil
}

// Align pads with zero bits to a byte boundary.
func (w *BitWriter) Align() { w.bits.Align() }

// Write appends whole bytes as they are, as an uncompressed meta-block holds
// them. The writer must be at a byte boundary, which the format reaches with
// zero bits: otherwise it returns an error and writes nothing.
func (w *BitWriter) Write(p []byte) (int, error) {
	if w.bits.State().N%8 != 0 {
		return 0, errors.New("brotlicore: Write between byte boundaries; call Align first")
	}
	w.bits.Align()
	w.bits.Append(p)
	return len(p), nil
}

// BitMark is a place in the output of a BitWriter.
type BitMark struct {
	whole int64
	state brotlibits.State
}

// Mark returns the current place, for Rewind: an encoder can try a way of
// coding a block and take it back.
func (w *BitWriter) Mark() BitMark { return BitMark{w.whole(), w.bits.State()} }

// Rewind drops everything written after m was taken. It returns an error, and
// changes nothing, if m lies ahead of the writer or if bytes written after m
// have been discarded. A mark stays usable until the writer is rewound to
// before it or reset.
func (w *BitWriter) Rewind(m BitMark) error {
	if 8*m.whole+int64(m.state.N) > w.BitLen() {
		return errors.New("brotlicore: Rewind to a mark ahead of the writer")
	}
	if lost := w.gone - m.whole; lost > 0 {
		// Bytes the mark still held back may have gone to the caller since.
		if 8*lost > int64(m.state.N) {
			return errors.New("brotlicore: Rewind past bytes already discarded")
		}
		m.state.Drop(int(lost))
		m.whole = w.gone
	}
	m.state.Len = w.off + int(m.whole-w.gone)
	w.bits.Rewind(m.state)
	return nil
}

// WriteCode writes the description of a prefix code (RFC 7932 3.4 and 3.5):
// len(lengths) is the size of the alphabet, at most MaxAlphabet, and lengths[i]
// the length of the code of symbol i, 0 for a symbol that has none. The lengths
// must be a complete code, or name a single symbol. A single symbol takes no
// bits: whatever its length here, write nothing for it. CanonicalCodes gives
// the codes of the other symbols. For lengths that are none of this it returns
// an error and writes nothing.
func (w *BitWriter) WriteCode(lengths []uint8) error {
	used, space, err := measure(lengths)
	if len(lengths) > MaxAlphabet || err != nil || used == 0 || used > 1 && space != 1<<MaxCodeLength {
		return errors.New("brotlicore: an alphabet of at most 704 symbols, with a complete code of lengths up to 15 or one symbol")
	}
	if w.builder == nil {
		w.builder = new(brotlibits.Builder)
	}
	w.builder.Describe(&w.bits, lengths)
	return nil
}
