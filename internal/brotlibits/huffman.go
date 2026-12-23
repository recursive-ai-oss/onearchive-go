package brotlibits

import (
	"math/bits"
	"slices"
)

// Code is a prefix code to write symbols with.
type Code struct {
	Depth []uint8  // code length of each symbol
	Bits  []uint16 // the code, bit-reversed for the writer
}

// Put writes symbol s.
func (e *Code) Put(w *Writer, s int) { w.Put(uint(e.Depth[s]), uint32(e.Bits[s])) }

// Builder holds the scratch space of code construction.
type Builder struct {
	leaves []uint64 // count<<16 | symbol, sorted
	weight [2 * MaxAlphabet]uint64
	parent [2 * MaxAlphabet]int32
}

// Optimal is Lengths, except that where the limit binds it finds the cheapest
// code within it, by package-merge (Larmore and Hirschberg, "A fast algorithm
// for optimal length-limited Huffman codes", 1990). Lengths repairs such a code
// by a quicker rule, which the encoder's output depends on. The symbols that
// occur must number at most 1<<limit.
func (b *Builder) Optimal(h []uint32, depth []uint8, limit int) {
	b.Lengths(h, depth, MaxAlphabet) // no limit: plain Huffman
	if len(depth) == 0 || int(slices.Max(depth)) <= limit {
		return
	}
	leaves := b.leaves // sorted by count, then symbol
	n := len(leaves)
	// Each level merges the leaves with pairs of the level below; isLeaf
	// remembers which is which.
	isLeaf := make([][]bool, limit)
	var below, list []uint64
	for level := range isLeaf {
		list = list[:0]
		for i, j := 0, 0; i < n || j+1 < len(below); {
			leaf := j+1 >= len(below) || i < n && leaves[i]>>16 <= below[j]+below[j+1]
			if leaf {
				list = append(list, leaves[i]>>16)
				i++
			} else {
				list = append(list, below[j]+below[j+1])
				j += 2
			}
			isLeaf[level] = append(isLeaf[level], leaf)
		}
		below, list = list, below
	}
	// The cheapest 2n-2 items of the last level make the code: each time a leaf
	// is among those taken its length grows by one.
	clear(depth)
	for level, take := limit-1, 2*n-2; level >= 0; level-- {
		k := 0
		for _, leaf := range isLeaf[level][:take] {
			if leaf {
				depth[leaves[k]&0xffff]++
				k++
			}
		}
		take = 2 * (take - k)
	}
}

// Lengths sets depth to the code lengths, at most limit, of a code for the
// counts h. A symbol that is alone gets length 1.
func (b *Builder) Lengths(h []uint32, depth []uint8, limit int) {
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
		var level [2 * MaxAlphabet]uint8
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

// CanonicalCodes sets code to the canonical codes of the lengths, reversed.
// The entries of unused symbols are left as they are.
func CanonicalCodes(depth []uint8, code []uint16) {
	var count, next [MaxCodeLength + 1]uint16
	for _, d := range depth {
		count[d&MaxCodeLength]++
	}
	count[0] = 0
	c := uint16(0)
	for l := 1; l <= MaxCodeLength; l++ {
		c = (c + count[l-1]) << 1
		next[l] = c
	}
	for s, d := range depth {
		if d != 0 {
			code[s] = bits.Reverse16(next[d&MaxCodeLength]) >> (16 - d)
			next[d&MaxCodeLength]++
		}
	}
}

// The fixed code of the code length code lengths (RFC 7932 3.5), as written.
var (
	lengthLengthCode = [6]uint32{0, 7, 3, 2, 1, 15}
	lengthLengthBits = [6]uint{2, 4, 3, 2, 2, 4}
)

// WriteCode builds the prefix code of the counts h, writes its description
// (RFC 7932 3.4 and 3.5) and returns it in e. The alphabet is len(h).
func (b *Builder) WriteCode(w *Writer, h []uint32, e *Code) {
	b.WriteCodeLimit(w, h, e, MaxCodeLength)
}

// WriteCodeLimit is WriteCode with no code longer than limit.
func (b *Builder) WriteCodeLimit(w *Writer, h []uint32, e *Code, limit int) {
	size := len(h)
	e.Depth = slices.Grow(e.Depth[:0], size)[:size]
	e.Bits = slices.Grow(e.Bits[:0], size)[:size]
	clear(e.Bits)
	b.Optimal(h, e.Depth, limit)
	if lone := b.Describe(w, e.Depth); lone >= 0 {
		e.Depth[lone] = 0 // a lone symbol takes no bits
	}
	CanonicalCodes(e.Depth, e.Bits)
}

// Describe writes the description of the code with these lengths (RFC 7932 3.4
// and 3.5), len(depth) being the alphabet: a complete code, or a single used
// symbol, or none, which describes symbol 0. It returns the symbol of a code
// of one, and -1 otherwise.
func (b *Builder) Describe(w *Writer, depth []uint8) (lone int) {
	var few [5]int
	symbols := few[:0]
	for s, d := range depth {
		if d != 0 {
			if symbols = append(symbols, s); len(symbols) > 4 {
				b.writeLengths(w, depth)
				return -1
			}
		}
	}
	if len(symbols) == 0 {
		symbols = append(symbols, 0)
	}
	// A simple code: listed by length, then symbol.
	slices.SortStableFunc(symbols, func(x, y int) int { return int(depth[x]) - int(depth[y]) })
	w.Put(2, 1)
	w.Put(2, uint32(len(symbols)-1))
	abits := uint(bits.Len(uint(len(depth) - 1)))
	for _, s := range symbols {
		w.Put(abits, uint32(s))
	}
	if len(symbols) == 4 {
		if depth[symbols[0]] == 1 {
			w.Put(1, 1)
		} else {
			w.Put(1, 0)
		}
	}
	if len(symbols) == 1 {
		return symbols[0]
	}
	return -1
}

// writeLengths writes the code lengths of a complex prefix code.
func (b *Builder) writeLengths(w *Writer, depth []uint8) {
	last := len(depth)
	for last > 0 && depth[last-1] == 0 {
		last--
	}
	// Run-length code them: symbol 16 repeats the last length, 17 zeros, and
	// consecutive repeat codes multiply (RFC 7932 3.5).
	var codes [MaxAlphabet]uint8
	var extra [MaxAlphabet]uint8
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
	b.Optimal(h[:], lengths[:], 5)
	used := 0
	for _, c := range h {
		if c != 0 {
			used++
		}
	}
	// The lengths come in a fixed order; up to three leading zeros are skipped
	// with HSKIP, and trailing ones are implied once the code space is full.
	skip := 0
	if lengths[CodeLengthOrder[0]] == 0 && lengths[CodeLengthOrder[1]] == 0 {
		skip = 2
		if lengths[CodeLengthOrder[2]] == 0 {
			skip = 3
		}
	}
	end := 18
	if used > 1 {
		for end > 0 && lengths[CodeLengthOrder[end-1]] == 0 {
			end--
		}
	}
	w.Put(2, uint32(skip))
	for _, s := range CodeLengthOrder[skip:end] {
		l := lengths[s]
		w.Put(lengthLengthBits[l], lengthLengthCode[l])
	}
	if used == 1 {
		clear(lengths[:]) // the only symbol takes no bits
	}
	CanonicalCodes(lengths[:], code[:])
	for i, c := range codes[:n] {
		w.Put(uint(lengths[c]), uint32(code[c]))
		switch c {
		case 16:
			w.Put(2, uint32(extra[i]))
		case 17:
			w.Put(3, uint32(extra[i]))
		}
	}
}

// CodeLengthOrder is the order in which the lengths of the code length code
// come (RFC 7932 3.5).
var CodeLengthOrder = [18]uint8{1, 2, 3, 4, 0, 5, 17, 6, 16, 7, 8, 9, 10, 11, 12, 13, 14, 15}
