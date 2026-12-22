package brotli

import (
	"math/bits"
	"slices"
)

// prefixEncoder is a prefix code to write symbols with.
type prefixEncoder struct {
	depth []uint8  // code length of each symbol
	code  []uint16 // the code, bit-reversed for the writer
}

func (e *prefixEncoder) put(w *bitWriter, s int) { w.write(uint(e.depth[s]), uint32(e.code[s])) }

// huffmanBuilder holds the scratch space of code construction.
type huffmanBuilder struct {
	leaves []uint64 // count<<16 | symbol, sorted
	weight [2 * maxAlphabet]uint64
	parent [2 * maxAlphabet]int32
}

// lengths sets depth to the code lengths, at most limit, of a code for the
// counts h. A symbol that is alone gets length 1.
func (b *huffmanBuilder) lengths(h []uint32, depth []uint8, limit int) {
	clear(depth)
	for floor := uint32(1); ; floor *= 2 {
		leaves := b.leaves[:0]
		for s, c := range h {
			if c != 0 {
				leaves = append(leaves, uint64(max(c, floor))<<16|uint64(s))
			}
		}
		b.leaves = leaves
		n := len(leaves)
		if n < 2 {
			if n == 1 {
				depth[leaves[0]&0xffff] = 1
			}
			return
		}
		slices.Sort(leaves)
		for i, l := range leaves {
			b.weight[i] = l >> 16
		}
		// Two queues: the sorted leaves, and the nodes in the order made.
		leaf, node, next := 0, n, n
		pick := func() int {
			if leaf < n && (node >= next || b.weight[leaf] <= b.weight[node]) {
				leaf++
				return leaf - 1
			}
			node++
			return node - 1
		}
		for ; next < 2*n-1; next++ {
			x := pick()
			y := pick()
			b.weight[next] = b.weight[x] + b.weight[y]
			b.parent[x], b.parent[y] = int32(next), int32(next)
		}
		var level [2 * maxAlphabet]uint8
		deepest := 0
		for i := 2*n - 3; i >= 0; i-- {
			level[i] = level[b.parent[i]] + 1
			if i < n {
				deepest = max(deepest, int(level[i]))
			}
		}
		if deepest <= limit {
			for i, l := range leaves {
				depth[l&0xffff] = level[i]
			}
			return
		}
	}
}

// canonicalCodes sets code to the canonical codes of the lengths, reversed.
func canonicalCodes(depth []uint8, code []uint16) {
	var count, next [maxCodeLength + 1]uint16
	for _, d := range depth {
		count[d&maxCodeLength]++
	}
	count[0] = 0
	c := uint16(0)
	for l := 1; l <= maxCodeLength; l++ {
		c = (c + count[l-1]) << 1
		next[l] = c
	}
	for s, d := range depth {
		if d != 0 {
			code[s] = bits.Reverse16(next[d&maxCodeLength]) >> (16 - d)
			next[d&maxCodeLength]++
		}
	}
}

// The fixed code of the code length code lengths (RFC 7932 3.5), as written.
var (
	lengthLengthCode = [6]uint32{0, 7, 3, 2, 1, 15}
	lengthLengthBits = [6]uint{2, 4, 3, 2, 2, 4}
)

// writeCode builds the prefix code of the counts h, writes its description
// (RFC 7932 3.4 and 3.5) and returns it in e. The alphabet is len(h).
func (b *huffmanBuilder) writeCode(w *bitWriter, h []uint32, e *prefixEncoder) {
	size := len(h)
	e.depth = slices.Grow(e.depth[:0], size)[:size]
	e.code = slices.Grow(e.code[:0], size)[:size]
	clear(e.code)
	var symbols []int
	var few [5]int
	symbols = few[:0]
	for s, c := range h {
		if c != 0 {
			if symbols = append(symbols, s); len(symbols) > 4 {
				break
			}
		}
	}
	if len(symbols) <= 4 {
		if len(symbols) == 0 {
			symbols = append(symbols, 0)
		}
		b.lengths(h, e.depth, maxCodeLength)
		// Listed by length, then symbol.
		slices.SortStableFunc(symbols, func(x, y int) int { return int(e.depth[x]) - int(e.depth[y]) })
		w.write(2, 1)
		w.write(2, uint32(len(symbols)-1))
		abits := uint(bits.Len(uint(size - 1)))
		for _, s := range symbols {
			w.write(abits, uint32(s))
		}
		if len(symbols) == 4 {
			if e.depth[symbols[0]] == 1 {
				w.write(1, 1)
			} else {
				w.write(1, 0)
			}
		}
		if len(symbols) == 1 {
			e.depth[symbols[0]] = 0 // a lone symbol takes no bits
		}
		canonicalCodes(e.depth, e.code)
		return
	}
	b.lengths(h, e.depth, maxCodeLength)
	canonicalCodes(e.depth, e.code)
	b.writeLengths(w, e.depth)
}

// writeLengths writes the code lengths of a complex prefix code.
func (b *huffmanBuilder) writeLengths(w *bitWriter, depth []uint8) {
	last := len(depth)
	for last > 0 && depth[last-1] == 0 {
		last--
	}
	// Run-length code them: symbol 16 repeats the last length, 17 zeros, and
	// consecutive repeat codes multiply (RFC 7932 3.5).
	var codes [maxAlphabet]uint8
	var extra [maxAlphabet]uint8
	n := 0
	emit := func(s, x int) {
		codes[n], extra[n] = uint8(s), uint8(x)
		n++
	}
	repeats := func(symbol, run int, shift uint) {
		first := n
		for v := run - 3; v >= 0; v = v>>shift - 1 {
			emit(symbol, v&(1<<shift-1))
		}
		slices.Reverse(extra[first:n])
	}
	for i := 0; i < last; {
		v := depth[i]
		run := 1
		for i+run < last && depth[i+run] == v {
			run++
		}
		i += run
		if v != 0 {
			emit(int(v), 0)
			run--
		}
		switch {
		case run < 3:
			for range run {
				emit(int(v), 0)
			}
		case v == 0:
			repeats(17, run, 3)
		default:
			repeats(16, run, 2)
		}
	}
	var h [18]uint32
	for _, c := range codes[:n] {
		h[c]++
	}
	var lengths [18]uint8
	var code [18]uint16
	b.lengths(h[:], lengths[:], 5)
	used := 0
	for _, c := range h {
		if c != 0 {
			used++
		}
	}
	// The lengths come in a fixed order; up to three leading zeros are skipped
	// with HSKIP, and trailing ones are implied once the code space is full.
	skip := 0
	if lengths[codeLengthOrder[0]] == 0 && lengths[codeLengthOrder[1]] == 0 {
		skip = 2
		if lengths[codeLengthOrder[2]] == 0 {
			skip = 3
		}
	}
	end := 18
	if used > 1 {
		for end > 0 && lengths[codeLengthOrder[end-1]] == 0 {
			end--
		}
	}
	w.write(2, uint32(skip))
	for _, s := range codeLengthOrder[skip:end] {
		l := lengths[s]
		w.write(lengthLengthBits[l], lengthLengthCode[l])
	}
	if used == 1 {
		clear(lengths[:]) // the only symbol takes no bits
	}
	canonicalCodes(lengths[:], code[:])
	for i, c := range codes[:n] {
		w.write(uint(lengths[c]), uint32(code[c]))
		switch c {
		case 16:
			w.write(2, uint32(extra[i]))
		case 17:
			w.write(3, uint32(extra[i]))
		}
	}
}
