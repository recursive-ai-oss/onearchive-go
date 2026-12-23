package flatebits

import "math/bits"

// Decoding tables. An entry is a uint32:
//
//	bits 0-5   bits to consume: code length plus extra bits
//	bits 8-11  code length (for a link: index bits of the second level)
//	bit  12    literal
//	bit  13    exceptional: link, end of block, or (neither) not a valid code
//	bit  14    link to a second-level table
//	bit  15    end of block
//	bits 16-31 literal, length or distance base, symbol, or second-level start
const (
	EntLiteral = 1 << 12
	EntExcept  = 1 << 13
	EntLink    = 1 << 14
	EntEnd     = 1 << 15
)

// The index widths of the first level of each table.
const (
	LitBits  = 10
	DistBits = 8
	CLBits   = 7
)

// Alphabet says which symbols a table decodes.
type Alphabet uint8

const (
	AlphaLit Alphabet = iota
	AlphaDist
	AlphaCL
	AlphaLit64  // Deflate64: symbol 285 is 3 and 16 extra bits
	AlphaDist64 // Deflate64: symbols 30 and 31 are distances
)

// symbolEntry returns the entry of a symbol, without the length fields.
func symbolEntry(a Alphabet, sym int) (e, extra uint32) {
	switch {
	case a == AlphaCL:
		return uint32(sym) << 16, 0
	case a == AlphaDist || a == AlphaDist64:
		if sym < 30 || a == AlphaDist64 {
			return uint32(DstBase[sym]) << 16, uint32(DstExtra[sym])
		}
	case sym < 256:
		return uint32(sym)<<16 | EntLiteral, 0
	case sym == 256:
		return EntExcept | EntEnd, 0
	case sym == 285 && a == AlphaLit64:
		return 3 << 16, 16
	case sym-257 < len(LenBase):
		return uint32(LenBase[sym-257]) << 16, uint32(LenExtra[sym-257])
	}
	return EntExcept, 0 // symbols 286, 287, 30 and 31 may be coded but not used
}

// reverse returns the low n bits of code in reverse order, n at most 16.
func reverse(code, n uint32) uint32 {
	return uint32(bits.Reverse16(uint16(code)) >> (16 - n))
}

// BuildTable fills tab from code lengths, each at most 15, reusing its storage.
// The first 1<<pbits entries are indexed by the next pbits of input. It reports
// false for an over-subscribed code, and for an incomplete one unless it is
// empty or a single code of one bit (RFC 1951 3.2.7); the code length code must
// be complete or empty.
func BuildTable(tab []uint32, lens []uint8, pbits uint32, a Alphabet) ([]uint32, bool) {
	var count [MaxBits + 1]int
	for _, l := range lens {
		count[l&MaxBits]++
	}
	used := len(lens) - count[0]
	count[0] = 0
	left := 1
	var next [MaxBits + 1]uint32
	code := uint32(0)
	for l := 1; l <= MaxBits; l++ {
		left = left<<1 - count[l]
		if left < 0 {
			return tab, false
		}
		code = (code + uint32(count[l-1])) << 1
		next[l] = code
	}
	if left > 0 && used > 0 && (a == AlphaCL || used != 1 || count[1] != 1) {
		return tab, false
	}
	size := 1 << pbits
	if cap(tab) < size {
		tab = make([]uint32, size, size+512)
	}
	tab = tab[:size]
	if left > 0 {
		for i := range tab {
			tab[i] = EntExcept
		}
	}
	// The width of each second-level table is that of its longest code. Canonical
	// codes of the same prefix are consecutive, so sizing can walk them once.
	var rev [NumLit]uint16
	var sub [1 << LitBits]uint8
	long := false
	for sym, l := range lens {
		if l == 0 {
			continue
		}
		c := next[l&MaxBits]
		next[l&MaxBits]++
		r := reverse(c, uint32(l))
		rev[sym] = uint16(r)
		if uint32(l) > pbits {
			long = true
			p := r & uint32(size-1)
			sub[p&(1<<LitBits-1)] = max(sub[p&(1<<LitBits-1)], l-uint8(pbits))
		}
	}
	if long {
		for p := range size {
			w := sub[p&(1<<LitBits-1)]
			if w == 0 {
				continue
			}
			start := len(tab)
			for range 1 << w {
				tab = append(tab, EntExcept)
			}
			tab[p] = uint32(start)<<16 | EntExcept | EntLink | uint32(w)<<8 | pbits
		}
	}
	for sym, l := range lens {
		if l == 0 {
			continue
		}
		e, extra := symbolEntry(a, sym)
		r, n := uint32(rev[sym]), uint32(l)
		if n <= pbits {
			e |= n<<8 | (n + extra)
			for i := r; i < uint32(size); i += 1 << n {
				tab[i] = e
			}
			continue
		}
		link := tab[r&uint32(size-1)]
		start, w := link>>16, link>>8&15
		n -= pbits
		e |= n<<8 | (n + extra)
		for i := r >> pbits; i < 1<<w; i += 1 << n {
			tab[start+i] = e
		}
	}
	return tab, true
}

// The tables of the fixed codes, of Deflate and of Deflate64. Do not write to
// them.
var FixedLit, FixedDist = fixedTables(AlphaLit, AlphaDist)
var FixedLit64, FixedDist64 = fixedTables(AlphaLit64, AlphaDist64)

func fixedTables(a, b Alphabet) (lit, dist []uint32) {
	lit, _ = BuildTable(nil, FixedLitLens[:], LitBits, a)
	dist, _ = BuildTable(nil, FixedDistLens[:], DistBits, b)
	return lit, dist
}
