package brotli

import (
	"math"
	"math/bits"
	"recursiveai.org/go/onearchive/internal/brotlibits"
)

// command is one insert-and-copy command: insert literals, then copy bytes
// from dist back, or a dictionary word. The last command of a meta-block may
// have literals only, with copy and dist zero.
type command struct {
	insert uint32
	copy   uint32 // bytes produced by the copy
	length uint32 // the copy length coded, which for a word is the word's
	dist   uint32
}

// distanceRing holds the last four distances, the latest first.
type distanceRing [4]uint32

var initialRing = distanceRing{4, 11, 15, 16}

// shortCode returns the distance symbol below 16 that stands for dist, or -1
// (RFC 7932 4).
func (r *distanceRing) shortCode(dist uint32) int {
	for i, d := range r {
		if d == dist {
			return i
		}
	}
	// 4 to 9 are the last distance -1, +1, -2, +2, -3, +3; 10 to 15 the
	// same around the one before.
	for i := range 2 {
		if off := int(dist) - int(r[i]); off >= -3 && off <= 3 {
			k := 2*(off-1) + 1
			if off < 0 {
				k = 2 * (-off - 1)
			}
			return 4 + 6*i + k
		}
	}
	return -1
}

func (r *distanceRing) push(dist uint32) { r[3], r[2], r[1], r[0] = r[2], r[1], r[0], dist }

// distanceSymbol codes a distance that has no short code (RFC 7932 4).
func distanceSymbol(dist uint32, npostfix uint, ndirect uint32) (symbol int, nbits uint, extra uint32) {
	if dist <= ndirect {
		return 15 + int(dist), 0, 0
	}
	d := dist - ndirect - 1
	low := d & (1<<npostfix - 1)
	v := d>>npostfix + 4
	nbits = uint(bits.Len32(v) - 2)
	high := 2*uint32(nbits-1) + v>>nbits&1
	return int(16 + ndirect + (high<<npostfix | low)), nbits, v & (1<<nbits - 1)
}

func insertCode(n uint32) int {
	switch {
	case n < 6:
		return int(n)
	case n < 130:
		b := bits.Len32(n-2) - 2
		return b<<1 + int((n-2)>>b) + 2
	case n < 2114:
		return bits.Len32(n-66) - 1 + 10
	case n < 6210:
		return 21
	case n < 22594:
		return 22
	}
	return 23
}

func copyCode(n uint32) int {
	switch {
	case n < 10:
		return int(n) - 2
	case n < 134:
		b := bits.Len32(n-6) - 2
		return b<<1 + int((n-6)>>b) + 4
	case n < 2118:
		return bits.Len32(n-70) - 1 + 12
	}
	return 23
}

// The first symbol of each group of insert-and-copy symbols, by the groups of
// eight of the two length codes (RFC 7932 5).
var explicitCell = [3][3]int{{128, 192, 384}, {256, 320, 512}, {448, 576, 640}}

// commandSymbol returns the insert-and-copy symbol. implicit asks for one that
// repeats the last distance, which exists for the shorter lengths only.
func commandSymbol(ic, cc int, implicit bool) int {
	low := (ic&7)<<3 | cc&7
	if implicit && ic < 8 && cc < 16 {
		return cc>>3<<6 | low
	}
	return explicitCell[ic>>3][cc>>3] | low
}

func blockLengthCode(n int) int {
	c := 0
	for c < numLengthCodes-1 && n >= int(blockBase[c+1]) {
		c++
	}
	return c
}

// writeCount writes NBLTYPES or NTREES, 1 to 256 (RFC 7932 9.2).
func writeCount(w *brotlibits.Writer, n int) {
	if n == 1 {
		w.Put(1, 0)
		return
	}
	w.Put(1, 1)
	b := uint(bits.Len32(uint32(n-1)) - 1)
	w.Put(3, uint32(b))
	w.Put(b, uint32(n-1)-1<<b)
}

// writeLengthHeader writes ISLAST and MLEN (RFC 7932 9.2).
func writeLengthHeader(w *brotlibits.Writer, mlen int, last bool) {
	if last {
		w.Put(2, 1) // ISLAST, not ISLASTEMPTY
	} else {
		w.Put(1, 0)
	}
	nibbles := max(4, (bits.Len32(uint32(mlen-1))+3)/4)
	w.Put(2, uint32(nibbles-4))
	w.Put(uint(4*nibbles), uint32(mlen-1))
}

func writeUncompressed(w *brotlibits.Writer, data []byte, last bool) {
	if len(data) > 0 {
		writeLengthHeader(w, len(data), false)
		w.Put(1, 1)
		w.Align()
		w.Append(data)
	}
	if last {
		// An uncompressed meta-block cannot be the last one.
		writeEmptyLast(w)
	}
}

func writeEmptyLast(w *brotlibits.Writer) {
	w.Put(2, 3)
	w.Align()
}

// writeSync writes an empty metadata meta-block, which ends on a byte
// boundary.
func writeSync(w *brotlibits.Writer) {
	w.Put(1, 0) // not last
	w.Put(2, 3) // metadata
	w.Put(3, 0) // reserved, MSKIPBYTES 0
	w.Align()
}

// writeContextMap writes NTREES and, if above 1, the map (RFC 7932 7.3).
func writeContextMap(w *brotlibits.Writer, hb *brotlibits.Builder, m []uint8, ntrees int) {
	writeCount(w, ntrees)
	if ntrees < 2 {
		return
	}
	// Move-to-front turns repeats into zeros, which are run-length coded.
	var mtf [256]uint8
	for i := range mtf {
		mtf[i] = uint8(i)
	}
	moved := make([]uint8, len(m))
	for i, v := range m {
		j := 0
		for mtf[j] != v {
			j++
		}
		moved[i] = uint8(j)
		copy(mtf[1:j+1], mtf[:j])
		mtf[0] = v
	}
	longest, run := 0, 0
	for _, v := range moved {
		if v == 0 {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	rlemax := 0
	if longest > 1 {
		rlemax = min(bits.Len32(uint32(longest))-1, 16)
	}
	type token struct {
		symbol, extra int
	}
	var tokens []token
	for i := 0; i < len(moved); {
		if moved[i] != 0 {
			tokens = append(tokens, token{int(moved[i]) + rlemax, 0})
			i++
			continue
		}
		n := 1
		for i+n < len(moved) && moved[i+n] == 0 {
			n++
		}
		i += n
		for n > 1 && rlemax > 0 {
			s := min(bits.Len32(uint32(n))-1, rlemax)
			used := min(n, 2<<s-1)
			tokens = append(tokens, token{s, used - 1<<s})
			n -= used
		}
		for range n {
			tokens = append(tokens, token{})
		}
	}
	h := make([]uint32, ntrees+rlemax)
	for _, t := range tokens {
		h[t.symbol]++
	}
	if rlemax > 0 {
		w.Put(1, 1)
		w.Put(4, uint32(rlemax-1))
	} else {
		w.Put(1, 0)
	}
	var code brotlibits.Code
	hb.WriteCode(w, h, &code)
	for _, t := range tokens {
		code.Put(w, t.symbol)
		if t.symbol > 0 && t.symbol <= rlemax {
			w.Put(uint(t.symbol), uint32(t.extra))
		}
	}
	w.Put(1, 1) // undo the move-to-front
}

// blockState follows the blocks of one category while its symbols are written.
type blockState struct {
	split     blockSplit
	typeCode  brotlibits.Code
	countCode brotlibits.Code
	index     int
	left      int
	btype     int
	previous  int
}

func (b *blockState) typeSymbol(next, current, previous int) int {
	switch next {
	case previous:
		return 0
	case (current + 1) % b.split.n:
		return 1
	}
	return next + 2
}

func writeBlockLength(w *brotlibits.Writer, code *brotlibits.Code, n int) {
	c := blockLengthCode(n)
	code.Put(w, c)
	w.Put(uint(blockExtra[c]), uint32(n)-blockBase[c])
}

// writeHeader writes the block type header of the category (RFC 7932 9.2).
func (b *blockState) writeHeader(w *brotlibits.Writer, hb *brotlibits.Builder, split blockSplit) {
	b.split = split
	b.index, b.btype, b.previous, b.left = 0, 0, 1, split.lengths[0]
	writeCount(w, split.n)
	if split.n < 2 {
		b.left = math.MaxInt32 // never runs out
		return
	}
	types := make([]uint32, split.n+2)
	counts := make([]uint32, numLengthCodes)
	current, previous := 0, 1
	for i, t := range split.types {
		if i > 0 {
			types[b.typeSymbol(int(t), current, previous)]++
			previous, current = current, int(t)
		}
		counts[blockLengthCode(split.lengths[i])]++
	}
	hb.WriteCode(w, types, &b.typeCode)
	hb.WriteCode(w, counts, &b.countCode)
	writeBlockLength(w, &b.countCode, split.lengths[0])
}

// next returns the block type of the next symbol, writing a block switch first
// if a block has ended.
func (b *blockState) next(w *brotlibits.Writer) int {
	if b.left == 0 {
		b.index++
		t := int(b.split.types[b.index])
		b.typeCode.Put(w, b.typeSymbol(t, b.btype, b.previous))
		writeBlockLength(w, &b.countCode, b.split.lengths[b.index])
		b.previous, b.btype, b.left = b.btype, t, b.split.lengths[b.index]
	}
	b.left--
	return b.btype
}
