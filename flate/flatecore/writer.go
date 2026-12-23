package flatecore

import (
	"encoding/binary"
	"errors"
	"math"
	"slices"

	fb "recursiveai.org/go/onearchive/internal/flatebits"
)

// BlockKind is the form a block is written in (RFC 1951 3.2.3).
type BlockKind uint8

// The kinds. Auto and FixedOrStored choose whichever allowed form is smallest.
const (
	Auto          BlockKind = iota // stored, fixed or dynamic
	Stored                         // the data itself
	Fixed                          // the codes of RFC 1951 3.2.6
	Dynamic                        // codes made for the block, given in its header
	FixedOrStored                  // no codes of its own
)

// BlockWriter writes Deflate blocks, and whatever else a stream needs, to a
// buffer. The zero value is ready. Take the whole bytes written with Bytes and
// Discard; a byte that is not yet full stays behind until more bits or Align
// complete it.
type BlockWriter struct {
	bits      bitWriter
	off       int   // bytes of bits.out already discarded
	gone      int64 // bytes written and no longer in bits.out[off:]
	h         huffman
	rle       []uint16 // code length symbol, its extra bits from bit 8
	clLens    [NumCodeLength]uint8
	clCodes   [NumCodeLength]uint32
	litLens   [NumLiteralLength]uint8
	distLens  [NumDistance]uint8
	litCodes  [NumLiteralLength]uint32
	distCodes [NumDistance]uint32
}

// Reset drops what has been written and makes the writer append to dst, which
// may already hold a header of the caller's; those bytes count as waiting in
// Bytes but not in BitLen. Reset(nil) is a fresh start; Reset(w.Bytes()[:0])
// one that keeps the memory.
func (w *BlockWriter) Reset(dst []byte) {
	w.bits = bitWriter{out: dst}
	w.off, w.gone = 0, -int64(len(dst))
}

// Bytes returns the whole bytes written and not yet discarded. The slice is
// valid until the next call that writes, discards or resets.
func (w *BlockWriter) Bytes() []byte { return w.bits.out[w.off:] }

// Discard drops the first n bytes of Bytes, after the caller has used them.
// n is bounded to what is there.
func (w *BlockWriter) Discard(n int) {
	n = max(0, min(n, len(w.bits.out)-w.off))
	w.off += n
	w.gone += int64(n)
	switch {
	case w.off == len(w.bits.out):
		w.bits.out, w.off = w.bits.out[:0], 0
	case w.off > len(w.bits.out)/2:
		w.bits.out, w.off = w.bits.out[:copy(w.bits.out, w.bits.out[w.off:])], 0
	}
}

// BitLen is the number of bits written since the last Reset, discarded ones
// included.
func (w *BlockWriter) BitLen() int64 {
	return 8*(w.gone+int64(len(w.bits.out)-w.off)) + int64(w.bits.n)
}

// WriteBits writes the low n bits of v, the least significant first; n is from
// 0 to 32.
func (w *BlockWriter) WriteBits(v uint32, n int) error {
	if n < 0 || n > 32 {
		return errors.New("flatecore: a write of more than 32 bits, or less than none")
	}
	w.bits.add(uint32(uint64(v)&(1<<n-1)), uint32(n))
	return nil
}

// Align pads with zero bits to a byte boundary.
func (w *BlockWriter) Align() { w.bits.align() }

// Write aligns and then appends p as it is, such as the header or trailer of a
// wrapper. It never fails.
func (w *BlockWriter) Write(p []byte) (int, error) {
	w.bits.align()
	w.bits.out = append(w.bits.out, p...)
	return len(p), nil
}

// WriteStored writes data as stored blocks, as many as its length needs, the
// last of them final if asked. Without data it writes one empty block, which
// ends at a byte boundary: with final false that is a sync point.
func (w *BlockWriter) WriteStored(data []byte, final bool) {
	w.bits.out = slices.Grow(w.bits.out, len(data)+5*(len(data)/0xFFFF+1)+8)
	w.bits.stored(data, final)
}

// WriteBlock writes the literals and matches of b, followed by the end of
// block, in the form kind allows; b itself is left as it is. data is the
// b.Size() bytes the block stands for. It is what a stored block holds, so it
// is needed for Stored, considered by Auto and FixedOrStored only if given, and
// not read by Fixed and Dynamic, which may be given nil. The caller sees to it
// that data and the matches agree. An empty block is written with the fixed
// codes unless Stored or Dynamic is asked for.
//
// It returns an error, having written nothing, for an unknown kind, data of
// another length, or Stored without the data.
func (w *BlockWriter) WriteBlock(kind BlockKind, b *Block, data []byte, final bool) error {
	switch {
	case kind > FixedOrStored:
		return errors.New("flatecore: unknown block kind")
	case data != nil && len(data) != b.t.Size:
		return errors.New("flatecore: the data is not the size of the block")
	case kind == Stored && data == nil && b.t.Size > 0:
		return errors.New("flatecore: a stored block needs the data")
	}
	if kind == Stored {
		w.WriteStored(data, final)
		return nil
	}
	if b.t.Size == 0 && kind != Dynamic {
		kind = Fixed
	}
	var f uint32
	if final {
		f = 1
	}

	b.tally()
	b.t.LitFreq[EndOfBlock] = 1
	defer func() { b.t.LitFreq[EndOfBlock] = 0 }()
	extra := 0
	for c, x := range fb.LenExtra {
		extra += int(b.t.LitFreq[257+c]) * int(x)
	}
	for c, x := range fb.DstExtra {
		extra += int(b.t.DistFreq[c]) * int(x)
	}
	if b.Deflate64 {
		extra += 16 * int(b.t.LitFreq[285])
	}
	fixed := 3 + extra + cost(b.t.LitFreq[:], fb.FixedLitLens[:]) + cost(b.t.DistFreq[:], fb.FixedDistLens[:])
	stored := math.MaxInt
	if (kind == Auto || kind == FixedOrStored) && data != nil {
		stored = ((len(data)+0xFFFE)/0xFFFF)*40 + len(data)*8
	}

	dynamic, hlit, hdist, hclen := math.MaxInt, 0, 0, 0
	if kind == Auto || kind == Dynamic {
		w.h.lengths(b.t.LitFreq[:286], fb.MaxBits, w.litLens[:286])
		w.h.lengths(b.t.DistFreq[:], fb.MaxBits, w.distLens[:])
		hlit, hdist = 286, 32
		for hlit > 257 && w.litLens[hlit-1] == 0 {
			hlit--
		}
		for hdist > 1 && w.distLens[hdist-1] == 0 {
			hdist--
		}
		var clFreq [fb.NumCL]uint32
		w.runLengths(hlit, hdist, &clFreq)
		w.h.lengths(clFreq[:], 7, w.clLens[:])
		hclen = fb.NumCL
		for hclen > 4 && w.clLens[fb.CLOrder[hclen-1]] == 0 {
			hclen--
		}
		dynamic = 3 + 14 + 3*hclen + extra + cost(clFreq[:], w.clLens[:]) +
			int(clFreq[16])*2 + int(clFreq[17])*3 + int(clFreq[18])*7 +
			cost(b.t.LitFreq[:286], w.litLens[:]) + cost(b.t.DistFreq[:], w.distLens[:])
	}

	switch {
	case stored < fixed && stored < dynamic:
		w.bits.reserve(stored + 8)
		w.bits.stored(data, final)
	case kind != Dynamic && fixed <= dynamic:
		w.bits.reserve(fixed)
		w.bits.add(f|1<<1, 3)
		w.body(b, &fixedLitCodes, &fixedDistCodes)
	default:
		w.bits.reserve(dynamic)
		w.bits.add(f|2<<1, 3)
		w.bits.add(uint32(hlit-257), 5)
		w.bits.add(uint32(hdist-1), 5)
		w.bits.add(uint32(hclen-4), 4)
		for _, s := range fb.CLOrder[:hclen] {
			w.bits.add(uint32(w.clLens[s]), 3)
		}
		pack(w.clLens[:], w.clCodes[:])
		for _, r := range w.rle {
			c := w.clCodes[r&0xFF]
			w.bits.add(c&0xFFFF, c>>16)
			switch r & 0xFF {
			case 16:
				w.bits.add(uint32(r>>8), 2)
			case 17:
				w.bits.add(uint32(r>>8), 3)
			case 18:
				w.bits.add(uint32(r>>8), 7)
			}
		}
		pack(w.litLens[:286], w.litCodes[:286])
		pack(w.distLens[:], w.distCodes[:])
		w.body(b, &w.litCodes, &w.distCodes)
	}
	return nil
}

var fixedLitCodes, fixedDistCodes = func() (l [NumLiteralLength]uint32, d [NumDistance]uint32) {
	pack(fb.FixedLitLens[:], l[:])
	pack(fb.FixedDistLens[:], d[:])
	return l, d
}()

// cost is the number of bits of the codes, without extra bits.
func cost(freq []uint32, lens []uint8) int {
	n := 0
	for s, f := range freq {
		n += int(f) * int(lens[s])
	}
	return n
}

// runLengths codes the code lengths with the repeat symbols of RFC 1951 3.2.7.
func (w *BlockWriter) runLengths(hlit, hdist int, freq *[fb.NumCL]uint32) {
	var all [286 + 32]uint8
	copy(all[:], w.litLens[:hlit])
	copy(all[hlit:], w.distLens[:hdist])
	lens := all[:hlit+hdist]
	w.rle = w.rle[:0]
	put := func(sym, extra int) {
		w.rle = append(w.rle, uint16(sym|extra<<8))
		freq[sym]++
	}
	for i := 0; i < len(lens); {
		v, j := lens[i], i+1
		for j < len(lens) && lens[j] == v {
			j++
		}
		run := j - i
		i = j
		if v == 0 {
			for run >= 11 {
				c := min(run, 138)
				put(18, c-11)
				run -= c
			}
			if run >= 3 {
				put(17, run-3)
				run = 0
			}
		} else {
			put(int(v), 0)
			for run--; run >= 3; {
				c := min(run, 6)
				put(16, c-3)
				run -= c
			}
		}
		for range run {
			put(int(v), 0)
		}
	}
}

// body writes the block's symbols and the end of block. The space has been
// reserved, and the writer's state is kept in variables while it is written.
func (w *BlockWriter) body(b *Block, lit *[NumLiteralLength]uint32, dist *[NumDistance]uint32) {
	// What a match's length puts in the stream, code and extra bits together,
	// shifted over their number.
	var lengths [256]uint32
	for l := range lengths {
		ls := int(fb.LengthSym[l])
		c := lit[257+ls]
		n := c >> 16
		v := c&0xFFFF | uint32(l+3-int(fb.LenBase[ls]))<<(n&31)
		lengths[l] = v<<8 | (n + uint32(fb.LenExtra[ls]))
	}
	wide := b.Deflate64
	out, at := w.bits.out[:cap(w.bits.out)], len(w.bits.out)
	acc, n := w.bits.acc, uint(w.bits.n)
	lits := b.t.Lits
	for k := 0; k <= len(b.t.Runs); k++ {
		// The literals before the next match, or after the last.
		count := int(b.t.Pending)
		if k < len(b.t.Runs) {
			count = int(b.t.Runs[k].Lits)
		}
		q := lits[:count]
		lits = lits[count:]
		for len(q) >= 3 {
			c0, c1, c2 := lit[q[0]], lit[q[1]], lit[q[2]]
			q = q[3:]
			acc |= uint64(c0&0xFFFF) << (n & 63)
			n += uint(c0 >> 16)
			acc |= uint64(c1&0xFFFF) << (n & 63)
			n += uint(c1 >> 16)
			acc |= uint64(c2&0xFFFF) << (n & 63)
			n += uint(c2 >> 16)
			binary.LittleEndian.PutUint64(out[at:], acc)
			at += int(n >> 3)
			acc >>= (n &^ 7) & 63
			n &= 7
		}
		// The one or two left go out before the match: the three together can
		// be more than the accumulator holds.
		for _, x := range q {
			c := lit[x]
			acc |= uint64(c&0xFFFF) << (n & 63)
			n += uint(c >> 16)
		}
		binary.LittleEndian.PutUint64(out[at:], acc)
		at += int(n >> 3)
		acc >>= (n &^ 7) & 63
		n &= 7
		if k == len(b.t.Runs) {
			break
		}
		s := b.t.Runs[k]
		if wide && s.Length >= 255 {
			// The distance may not fit beside these.
			c := lit[285]
			acc |= (uint64(c&0xFFFF) | uint64(s.Length)<<(c>>16&63)) << (n & 63)
			n += uint(c>>16) + 16
			binary.LittleEndian.PutUint64(out[at:], acc)
			at += int(n >> 3)
			acc >>= (n &^ 7) & 63
			n &= 7
		} else {
			e := lengths[uint8(s.Length)]
			acc |= uint64(e>>8) << (n & 63)
			n += uint(e & 0xFF)
		}
		d := int(s.Dist) + 1
		ds := fb.DistSym(d)
		c := dist[ds]
		acc |= uint64(c&0xFFFF) << (n & 63)
		n += uint(c >> 16)
		acc |= uint64(d-int(fb.DstBase[ds])) << (n & 63)
		n += uint(fb.DstExtra[ds])
		binary.LittleEndian.PutUint64(out[at:], acc)
		at += int(n >> 3)
		acc >>= (n &^ 7) & 63
		n &= 7
	}
	c := lit[EndOfBlock]
	acc |= uint64(c&0xFFFF) << (n & 63)
	n += uint(c >> 16)
	binary.LittleEndian.PutUint64(out[at:], acc)
	at += int(n >> 3)
	w.bits.out = out[:at]
	w.bits.acc, w.bits.n = acc>>((n&^7)&63), uint32(n&7)
}

// String returns the name of the value: "auto", "stored", "fixed", "dynamic" or "fixed or stored",
// or "unknown" for a value that is none of the constants.
func (k BlockKind) String() string {
	names := [...]string{"auto", "stored", "fixed", "dynamic", "fixed or stored"}
	if int(k) < len(names) {
		return names[k]
	}
	return "unknown"
}
