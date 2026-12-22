package deflate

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
	entLiteral = 1 << 12
	entExcept  = 1 << 13
	entLink    = 1 << 14
	entEnd     = 1 << 15
)

const (
	litBits  = 10
	distBits = 8
	clBits   = 7
	maxBits  = 15

	numLit  = 288
	numDist = 32
	numCL   = 19
)

// RFC 1951 3.2.5. The last two distance codes are those of Deflate64 alone.
var (
	lenBase  = [29]uint16{3, 4, 5, 6, 7, 8, 9, 10, 11, 13, 15, 17, 19, 23, 27, 31, 35, 43, 51, 59, 67, 83, 99, 115, 131, 163, 195, 227, 258}
	lenExtra = [29]uint8{0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3, 4, 4, 4, 4, 5, 5, 5, 5, 0}
	dstBase  = [32]uint16{1, 2, 3, 4, 5, 7, 9, 13, 17, 25, 33, 49, 65, 97, 129, 193, 257, 385, 513, 769, 1025, 1537, 2049, 3073, 4097, 6145, 8193, 12289, 16385, 24577, 32769, 49153}
	dstExtra = [32]uint8{0, 0, 0, 0, 1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 6, 7, 7, 8, 8, 9, 9, 10, 10, 11, 11, 12, 12, 13, 13, 14, 14}
	// RFC 1951 3.2.7: the order of the code length code lengths.
	clOrder = [19]uint8{16, 17, 18, 0, 8, 7, 9, 6, 10, 5, 11, 4, 12, 3, 13, 2, 14, 1, 15}
)

type alphabet uint8

const (
	alphaLit alphabet = iota
	alphaDist
	alphaCL
	alphaLit64  // Deflate64: symbol 285 is 3 and 16 extra bits
	alphaDist64 // Deflate64: symbols 30 and 31 are distances
)

// symbolEntry returns the entry of a symbol, without the length fields.
func symbolEntry(a alphabet, sym int) (e, extra uint32) {
	switch {
	case a == alphaCL:
		return uint32(sym) << 16, 0
	case a == alphaDist || a == alphaDist64:
		if sym < 30 || a == alphaDist64 {
			return uint32(dstBase[sym]) << 16, uint32(dstExtra[sym])
		}
	case sym < 256:
		return uint32(sym)<<16 | entLiteral, 0
	case sym == 256:
		return entExcept | entEnd, 0
	case sym == 285 && a == alphaLit64:
		return 3 << 16, 16
	case sym-257 < len(lenBase):
		return uint32(lenBase[sym-257]) << 16, uint32(lenExtra[sym-257])
	}
	return entExcept, 0 // symbols 286, 287, 30 and 31 may be coded but not used
}

func reverse(code, n uint32) uint32 {
	var r uint32
	for range n {
		r = r<<1 | code&1
		code >>= 1
	}
	return r
}

// buildTable fills tab from code lengths, each at most 15, reusing its storage.
// The first 1<<pbits entries are indexed by the next pbits of input. It reports
// false for an over-subscribed code, and for an incomplete one unless it is
// empty or a single code of one bit (RFC 1951 3.2.7); the code length code must
// be complete or empty.
func buildTable(tab []uint32, lens []uint8, pbits uint32, a alphabet) ([]uint32, bool) {
	var count [maxBits + 1]int
	for _, l := range lens {
		count[l&maxBits]++
	}
	used := len(lens) - count[0]
	count[0] = 0
	left := 1
	var next [maxBits + 1]uint32
	code := uint32(0)
	for l := 1; l <= maxBits; l++ {
		left = left<<1 - count[l]
		if left < 0 {
			return tab, false
		}
		code = (code + uint32(count[l-1])) << 1
		next[l] = code
	}
	if left > 0 && used > 0 && (a == alphaCL || used != 1 || count[1] != 1) {
		return tab, false
	}
	size := 1 << pbits
	if cap(tab) < size {
		tab = make([]uint32, size, size+512)
	}
	tab = tab[:size]
	if left > 0 {
		for i := range tab {
			tab[i] = entExcept
		}
	}
	// The width of each second-level table is that of its longest code. Canonical
	// codes of the same prefix are consecutive, so sizing can walk them once.
	var rev [numLit]uint16
	var sub [1 << litBits]uint8
	long := false
	for sym, l := range lens {
		if l == 0 {
			continue
		}
		c := next[l&maxBits]
		next[l&maxBits]++
		r := reverse(c, uint32(l))
		rev[sym] = uint16(r)
		if uint32(l) > pbits {
			long = true
			p := r & uint32(size-1)
			sub[p&(1<<litBits-1)] = max(sub[p&(1<<litBits-1)], l-uint8(pbits))
		}
	}
	if long {
		for p := range size {
			w := sub[p&(1<<litBits-1)]
			if w == 0 {
				continue
			}
			start := len(tab)
			for range 1 << w {
				tab = append(tab, entExcept)
			}
			tab[p] = uint32(start)<<16 | entExcept | entLink | uint32(w)<<8 | pbits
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

var fixedLit, fixedDist = fixedTables(alphaLit, alphaDist)

var fixedLit64, fixedDist64 = fixedTables(alphaLit64, alphaDist64)

func fixedTables(litAlpha, distAlpha alphabet) (lit, dist []uint32) {
	// RFC 1951 3.2.6.
	var l [numLit]uint8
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
	var d [numDist]uint8
	for i := range d {
		d[i] = 5
	}
	lit, _ = buildTable(nil, l[:], litBits, litAlpha)
	dist, _ = buildTable(nil, d[:], distBits, distAlpha)
	return lit, dist
}
