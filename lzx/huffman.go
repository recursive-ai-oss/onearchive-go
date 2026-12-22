package lzx

// primaryBits is the width of a tree's lookup table; longer codes are rare and
// are found by walking the canonical code.
const (
	primaryBits = 10
	maxCodeBits = 16
)

// tree decodes a canonical Huffman code given by its code lengths ([MS-PATCH]
// 2.4). Incomplete codes are accepted; a bit pattern that no symbol owns fails
// when it is read. The largest alphabet is the main tree of a 2 MiB window.
type tree struct {
	table  [1 << primaryBits]uint16 // symbol<<5 | length; 0 if longer or unassigned
	count  [maxCodeBits + 1]uint16  // codes of each length
	sorted [maxMainSymbols]uint16   // symbols in code order
}

// build prepares the tree for lengths, each at most maxCodeBits. It reports
// false for lengths that oversubscribe the code space.
func (t *tree) build(lengths []uint8) bool {
	clear(t.count[:])
	for _, l := range lengths {
		t.count[l]++
	}
	var next [maxCodeBits + 1]uint16 // index in sorted of the next code of a length
	left, index := 1, uint16(0)
	for l := 1; l <= maxCodeBits; l++ {
		left = left<<1 - int(t.count[l])
		if left < 0 {
			return false
		}
		next[l] = index
		index += t.count[l]
	}
	for s, l := range lengths {
		if l != 0 {
			t.sorted[next[l]] = uint16(s)
			next[l]++
		}
	}
	code, index := 0, uint16(0)
	for l := 1; l <= primaryBits; l++ {
		for range t.count[l] {
			e := t.sorted[index]<<5 | uint16(l)
			span := 1 << (primaryBits - l)
			for i := range t.table[code : code+span] {
				t.table[code+i] = e
			}
			code += span
			index++
		}
	}
	clear(t.table[code:])
	return true
}

// decode reads one symbol, or returns -1 if the next bits are no symbol's code.
func (t *tree) decode(b *bitReader) int {
	if b.n < maxCodeBits {
		b.fill()
	}
	if e := t.table[b.acc>>(64-primaryBits)]; e != 0 {
		b.take(uint(e & 31))
		return int(e >> 5)
	}
	peek := int(b.acc >> (64 - maxCodeBits))
	first, index := 0, 0
	for l := 1; l <= maxCodeBits; l++ {
		n := int(t.count[l])
		if d := peek>>(maxCodeBits-l) - first; l > primaryBits && d >= 0 && d < n {
			b.take(uint(l))
			return int(t.sorted[index+d])
		}
		first = (first + n) << 1
		index += n
	}
	return -1
}
