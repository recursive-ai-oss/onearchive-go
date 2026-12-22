package deflate

import (
	"encoding/binary"
	"math/bits"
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

func (w *bitWriter) bits(v uint32, n uint32) {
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
		w.bits(f, 3)
		w.align()
		w.out = append(w.out, byte(n), byte(n>>8), byte(^n), byte(^n>>8))
		w.out = append(w.out, p[:n]...)
		if p = p[n:]; len(p) == 0 {
			return
		}
	}
}

// huffman builds the codes of one block.
type huffman struct {
	sorted [numLit]uint64
	weight [2 * numLit]uint32
	parent [2 * numLit]uint16
	depth  [2 * numLit]uint16
}

// lengths gives each symbol with a frequency a code length of at most limit, and
// the others none. At least two symbols are coded, so that the code is
// complete.
func (h *huffman) lengths(freq []uint32, limit int, lens []uint8) {
	n := 0
	for s, f := range freq {
		lens[s] = 0
		if f > 0 {
			h.sorted[n] = uint64(f)<<16 | uint64(s)
			n++
		}
	}
	if n < 2 {
		s := 0
		if n == 1 {
			s = int(h.sorted[0] & 0xFFFF)
		}
		lens[s] = 1
		if s == 0 {
			lens[1] = 1
		} else {
			lens[0] = 1
		}
		return
	}
	slices.Sort(h.sorted[:n])
	// Leaves 0..n-1 in order of weight; merged nodes follow, also in order.
	for i := range n {
		h.weight[i] = uint32(h.sorted[i] >> 16)
	}
	leaf, node := 0, n
	for k := n; k < 2*n-1; k++ {
		var sum uint32
		for range 2 {
			m := node
			if leaf < n && (node >= k || h.weight[leaf] <= h.weight[node]) {
				m = leaf
				leaf++
			} else {
				node++
			}
			sum += h.weight[m]
			h.parent[m] = uint16(k)
		}
		h.weight[k] = sum
	}
	var count [maxBits + 1]int
	h.depth[2*n-2] = 0
	for k := 2*n - 3; k >= 0; k-- {
		h.depth[k] = h.depth[h.parent[k]] + 1
		if k < n {
			count[min(int(h.depth[k]), limit)]++
		}
	}
	// Clamping may have over-subscribed the code. Each step moves one code of
	// the longest length under a shorter one, which frees one slot.
	total := 0
	for l := 1; l <= limit; l++ {
		total += count[l] << (limit - l)
	}
	for ; total > 1<<limit; total-- {
		count[limit]--
		for l := limit - 1; l > 0; l-- {
			if count[l] > 0 {
				count[l]--
				count[l+1] += 2
				break
			}
		}
	}
	// The rarest symbols get the longest codes.
	i := 0
	for l := limit; l > 0; l-- {
		for range count[l] {
			lens[h.sorted[i]&0xFFFF] = uint8(l)
			i++
		}
	}
}

// codes assigns the canonical codes of RFC 1951 3.2.2, bit-reversed for
// writing. Each entry is the code, with its length from bit 16.
func codes(lens []uint8, out []uint32) {
	var count, next [maxBits + 1]uint32
	for _, l := range lens {
		count[l&maxBits]++
	}
	count[0] = 0
	c := uint32(0)
	for l := 1; l <= maxBits; l++ {
		c = (c + count[l-1]) << 1
		next[l] = c
	}
	for s, l := range lens {
		if l == 0 {
			out[s] = 0
			continue
		}
		out[s] = uint32(bits.Reverse16(uint16(next[l&maxBits]))>>(16-l)) | uint32(l)<<16
		next[l&maxBits]++
	}
}

// lengthSym is the length code, less 257, of a match length less 3.
var lengthSym = func() (t [256]uint8) {
	for c := range lenBase {
		for l := int(lenBase[c]); l < int(lenBase[c])+1<<lenExtra[c] && l <= maxMatch; l++ {
			t[l-3] = uint8(c)
		}
	}
	return t
}()

// distSym is the distance code of a distance from 1 to 32768.
func distSym(dist int) int {
	d := uint32(dist - 1)
	if d < 4 {
		return int(d)
	}
	b := bits.Len32(d) - 2
	return 2*b + int(d>>(b&31))
}

// fixed codes (RFC 1951 3.2.6).
var fixedLitLens, fixedDistLens = func() (l [numLit]uint8, d [32]uint8) {
	for i := range l {
		switch {
		case i < 144:
			l[i] = 8
		case i < 256:
			l[i] = 9
		case i < 280:
			l[i] = 7
		default:
			l[i] = 8
		}
	}
	for i := range d {
		d[i] = 5
	}
	return l, d
}()

var fixedLitCodes, fixedDistCodes = func() (l [numLit]uint32, d [32]uint32) {
	codes(fixedLitLens[:], l[:])
	codes(fixedDistLens[:], d[:])
	return l, d
}()

// seq is a run of literals followed by a match.
type seq struct {
	lits         uint32
	length, dist uint16 // the length less 3
}

const (
	// A block ends after this many literals and matches at the latest, ...
	maxItems = 1 << 15
	// ... and earlier if, after minItems, the symbols change character. That
	// is judged every checkItems.
	minItems   = 4096
	checkItems = 512
)

// blockWriter collects the literals and matches of a block and writes it in the
// smallest of the three forms.
type blockWriter struct {
	bitWriter
	fixedOnly bool
	wide      bool // Deflate64: symbol 285 has 16 extra bits

	seqs       []seq
	run        int // literals after the last match
	items      int
	next       int // item count of the next check
	start, pos int // the input the block covers
	litFreq    [numLit]uint32
	distFreq   [32]uint32
	seen       [11]uint32 // symbol classes at the last check
	seenTotal  uint32

	h         huffman
	litLens   [numLit]uint8
	distLens  [32]uint8
	clLens    [numCL]uint8
	litCodes  [numLit]uint32
	distCodes [32]uint32
	clCodes   [numCL]uint32
	rle       []uint16 // code length symbol, its extra bits from bit 8
}

func (b *blockWriter) begin(pos int) {
	b.seqs, b.run, b.items, b.next = b.seqs[:0], 0, 0, minItems
	b.start, b.pos = pos, pos
	clear(b.litFreq[:])
	clear(b.distFreq[:])
	clear(b.seen[:])
	b.seenTotal = 0
}

// literals adds in[b.pos:end] as literals. end is the end of the input when
// nothing more is to come.
func (b *blockWriter) literals(in []byte, end int) {
	for b.pos < end {
		n := min(end-b.pos, b.next-b.items)
		for _, c := range in[b.pos : b.pos+n] {
			b.litFreq[c]++
		}
		b.run += n
		b.items += n
		b.pos += n
		if b.items >= b.next && b.pos < len(in) {
			b.check(in)
		} else if b.items >= b.next {
			b.next += checkItems
		}
	}
}

// match adds a match at b.pos.
func (b *blockWriter) match(in []byte, length, dist int) {
	b.seqs = append(b.seqs, seq{uint32(b.run), uint16(length - 3), uint16(dist)})
	b.litFreq[257+int(lengthSym[uint8(min(length-3, 255))])]++
	b.distFreq[distSym(dist)]++
	b.run = 0
	b.items++
	b.pos += length
	if b.items >= b.next && b.pos < len(in) {
		b.check(in)
	}
}

// check ends the block if it is full or if the symbols since the last check are
// unlike those before.
func (b *blockWriter) check(in []byte) {
	var now [11]uint32
	for c, f := range b.litFreq[:256] {
		now[c>>5] += f
	}
	for c, f := range b.litFreq[257:286] {
		switch {
		case c < 3:
			now[8] += f
		case c < 7:
			now[9] += f
		default:
			now[10] += f
		}
	}
	var total uint32
	for _, v := range now {
		total += v
	}
	split := b.items >= maxItems
	if old, fresh := uint64(b.seenTotal), uint64(total-b.seenTotal); !split && old > 0 && fresh > 0 {
		// The sum of the differences between the two shares of each class,
		// scaled by old*fresh.
		var diff uint64
		for i, v := range now {
			x, y := uint64(b.seen[i])*fresh, uint64(v-b.seen[i])*old
			if x > y {
				diff += x - y
			} else {
				diff += y - x
			}
		}
		split = diff*1000 > 450*old*fresh
	}
	if split {
		b.write(in, false)
		return
	}
	b.seen, b.seenTotal = now, total
	b.next = min(b.items+checkItems, maxItems)
}

// write emits the block and begins the next one.
func (b *blockWriter) write(in []byte, final bool) {
	var f uint32
	if final {
		f = 1
	}
	raw := in[b.start:b.pos]
	if len(raw) == 0 {
		if final {
			// An empty block with fixed codes: the shortest there is.
			b.reserve(10)
			b.bits(f|1<<1, 3)
			b.bits(0, 7)
		}
		return
	}
	b.litFreq[256] = 1
	extra := 0
	for c, x := range lenExtra {
		extra += int(b.litFreq[257+c]) * int(x)
	}
	for c, x := range dstExtra {
		extra += int(b.distFreq[c]) * int(x)
	}
	if b.wide {
		extra += 16 * int(b.litFreq[285])
	}
	fixed := 3 + extra + cost(b.litFreq[:], fixedLitLens[:]) + cost(b.distFreq[:], fixedDistLens[:])
	stored := ((len(raw)+0xFFFE)/0xFFFF)*40 + len(raw)*8

	dynamic, hlit, hdist, hclen := 1<<62, 0, 0, 0
	if !b.fixedOnly {
		b.h.lengths(b.litFreq[:286], maxBits, b.litLens[:286])
		b.h.lengths(b.distFreq[:], maxBits, b.distLens[:])
		hlit, hdist = 286, 32
		for hlit > 257 && b.litLens[hlit-1] == 0 {
			hlit--
		}
		for hdist > 1 && b.distLens[hdist-1] == 0 {
			hdist--
		}
		var clFreq [numCL]uint32
		b.runLengths(hlit, hdist, &clFreq)
		b.h.lengths(clFreq[:], 7, b.clLens[:])
		hclen = numCL
		for hclen > 4 && b.clLens[clOrder[hclen-1]] == 0 {
			hclen--
		}
		dynamic = 3 + 14 + 3*hclen + extra + cost(clFreq[:], b.clLens[:]) +
			int(clFreq[16])*2 + int(clFreq[17])*3 + int(clFreq[18])*7 +
			cost(b.litFreq[:286], b.litLens[:]) + cost(b.distFreq[:], b.distLens[:])
	}

	switch {
	case stored < fixed && stored < dynamic:
		b.reserve(stored + 8)
		b.stored(raw, final)
	case fixed <= dynamic:
		b.reserve(fixed)
		b.bits(f|1<<1, 3)
		b.body(raw, &fixedLitCodes, &fixedDistCodes)
	default:
		b.reserve(dynamic)
		b.bits(f|2<<1, 3)
		b.bits(uint32(hlit-257), 5)
		b.bits(uint32(hdist-1), 5)
		b.bits(uint32(hclen-4), 4)
		for _, s := range clOrder[:hclen] {
			b.bits(uint32(b.clLens[s]), 3)
		}
		codes(b.clLens[:], b.clCodes[:])
		for _, r := range b.rle {
			c := b.clCodes[r&0xFF]
			b.bits(c&0xFFFF, c>>16)
			switch r & 0xFF {
			case 16:
				b.bits(uint32(r>>8), 2)
			case 17:
				b.bits(uint32(r>>8), 3)
			case 18:
				b.bits(uint32(r>>8), 7)
			}
		}
		codes(b.litLens[:286], b.litCodes[:286])
		codes(b.distLens[:], b.distCodes[:])
		b.body(raw, &b.litCodes, &b.distCodes)
	}
	b.begin(b.pos)
}

// cost is the number of bits of the codes, without extra bits.
func cost(freq []uint32, lens []uint8) int {
	n := 0
	for s, f := range freq {
		n += int(f) * int(lens[s])
	}
	return n
}

// runLengths codes the code lengths with the repeat symbols of RFC 1951 3.2.7.
func (b *blockWriter) runLengths(hlit, hdist int, freq *[numCL]uint32) {
	var all [286 + 32]uint8
	copy(all[:], b.litLens[:hlit])
	copy(all[hlit:], b.distLens[:hdist])
	lens := all[:hlit+hdist]
	b.rle = b.rle[:0]
	put := func(sym, extra int) {
		b.rle = append(b.rle, uint16(sym|extra<<8))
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

// body writes the block's symbols and the end of block.
func (b *blockWriter) body(raw []byte, lit *[numLit]uint32, dist *[32]uint32) {
	w := &b.bitWriter
	p := 0
	literals := func(n int) {
		q := raw[p : p+n]
		p += n
		for len(q) >= 3 {
			c0, c1, c2 := lit[q[0]], lit[q[1]], lit[q[2]]
			w.put(uint64(c0&0xFFFF), c0>>16)
			w.put(uint64(c1&0xFFFF), c1>>16)
			w.put(uint64(c2&0xFFFF), c2>>16)
			w.emit()
			q = q[3:]
		}
		for _, c := range q {
			v := lit[c]
			w.put(uint64(v&0xFFFF), v>>16)
		}
		w.emit()
	}
	for _, s := range b.seqs {
		if s.lits > 0 {
			literals(int(s.lits))
		}
		l, d := int(s.length)+3, int(s.dist)
		ls := int(lengthSym[uint8(min(l-3, 255))])
		c := lit[257+ls]
		w.put(uint64(c&0xFFFF), c>>16)
		if b.wide && ls == 28 {
			// The distance may not fit beside these.
			w.put(uint64(l-3), 16)
			w.emit()
		} else {
			w.put(uint64(l-int(lenBase[ls])), uint32(lenExtra[ls]))
		}
		ds := distSym(d)
		c = dist[ds]
		w.put(uint64(c&0xFFFF), c>>16)
		w.put(uint64(d-int(dstBase[ds])), uint32(dstExtra[ds]))
		w.emit()
		p += l
	}
	literals(b.run)
	c := lit[256]
	w.put(uint64(c&0xFFFF), c>>16)
	w.emit()
}
