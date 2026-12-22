package deflate

import (
	"encoding/binary"
	"math/bits"
)

const (
	hashBits  = 15
	hash3Bits = 14
	// lookAhead is the bytes a position needs to be hashed and searched.
	lookAhead = 4
	// tooFar is the distance beyond which a match of three bytes costs more
	// than three literals.
	tooFar = 4096
)

func load32(b []byte, i int) uint32 { return binary.LittleEndian.Uint32(b[i:]) }

func hash4(v uint32) uint32 { return v * 2654435761 >> (32 - hashBits) }

func hash3(v uint32) uint32 { return (v << 8) * 2654435761 >> (32 - hash3Bits) }

// matchLen is how many bytes from b[c:] and b[i:] agree, up to limit, where
// c < i and i+limit <= len(b).
func matchLen(b []byte, c, i, limit int) int {
	x, y := b[c:c+limit], b[i:i+limit]
	n := 0
	for len(x) >= 8 && len(y) >= 8 {
		if d := binary.LittleEndian.Uint64(x) ^ binary.LittleEndian.Uint64(y); d != 0 {
			return n + bits.TrailingZeros64(d)>>3
		}
		x, y, n = x[8:], y[8:], n+8
	}
	y = y[:len(x)]
	for k, v := range x {
		if y[k] != v {
			return n + k
		}
	}
	return limit
}

// params are the limits of a level's search.
type params struct {
	chain  int  // candidates examined per position
	nice   int  // a match this long ends the search
	lazy   int  // shorter matches are compared with the next position's; greedy levels: longest match whose inside is indexed
	good   int  // after a match this long, search a quarter of the chain
	depth  int  // positions looked ahead: 0 is greedy
	hash3  bool // also find matches of three bytes
	passes int  // optimal parsing passes
}

var levels = [13]params{
	{},
	{}, // level 1 has a parser of its own
	{chain: 6, nice: 32, lazy: 24},
	{chain: 14, nice: 48, lazy: 48},
	{chain: 16, nice: 32, lazy: 16, good: 16, depth: 1},
	{chain: 32, nice: 64, lazy: 32, good: 16, depth: 1},
	{chain: 64, nice: 128, lazy: 128, good: 32, depth: 1},
	{chain: 96, nice: 130, lazy: 130, good: 32, depth: 1},
	{chain: 128, nice: 180, lazy: 200, good: 32, depth: 2, hash3: true},
	{chain: 256, nice: 258, lazy: 258, good: 32, depth: 2, hash3: true},
	{chain: 24, nice: 64, passes: 2},
	{chain: 64, nice: 128, passes: 3},
	{chain: 200, nice: 258, passes: 4},
}

// finder holds the index of earlier positions. An entry is base+i+1 for the
// position i of the current buffer, so entries at or below base are stale or
// empty, the buffer can slide by raising base, and a new stream needs no
// clearing.
type finder struct {
	head  []int32 // newest position, or tree root, per hash
	link  []int32 // chain: previous position; tree: two children; by entry
	head3 []int32
	base  int32
	next  int // first position of the buffer not yet in the chain

	mask    int32 // one less than the window, to index link
	window  int   // the farthest a match may reach
	longest int   // the longest a match may be
}

// rebase keeps entries from overflowing without changing what is found.
func (m *finder) rebase() {
	delta := m.base &^ m.mask
	for _, t := range [][]int32{m.head, m.link, m.head3} {
		for i, v := range t {
			t[i] = max(v-delta, 0)
		}
	}
	m.base -= delta
}

// insert adds position i to the hash chains.
func (m *finder) insert(in []byte, i, end int, p *params) {
	if i < m.next || i+lookAhead > end {
		return
	}
	m.next = i + 1
	v := load32(in, i)
	h := hash4(v)
	e := m.base + int32(i) + 1
	m.link[e&m.mask] = m.head[h]
	m.head[h] = e
	if p.hash3 {
		m.head3[hash3(v)] = e
	}
}

// find inserts position i and returns the longest earlier match, at least three
// bytes long, or a length of 0.
func (m *finder) find(in []byte, i, end, chain int, p *params) (length, dist int) {
	if i+lookAhead > end {
		return 0, 0
	}
	v := load32(in, i)
	h := hash4(v)
	base := m.base
	cand := m.head[h]
	var cand3 int32
	if p.hash3 {
		h3 := hash3(v)
		cand3 = m.head3[h3]
		if i >= m.next {
			m.head3[h3] = base + int32(i) + 1
		}
	}
	if i >= m.next {
		m.next = i + 1
		e := base + int32(i) + 1
		m.link[e&m.mask] = cand
		m.head[h] = e
	}
	limit := min(m.longest, end-i)
	best := 3
	for ; cand > base && chain > 0; chain-- {
		c := int(cand - base - 1)
		if i-c > m.window || c >= i {
			break
		}
		if best < limit && in[c+best] == in[i+best] {
			if l := matchLen(in, c, i, limit); l > best {
				best, dist = l, i-c
				if l >= p.nice || l == limit {
					break
				}
			}
		}
		cand = m.link[cand&m.mask]
	}
	if dist > 0 {
		return best, dist
	}
	if cand3 > base {
		if c := int(cand3 - base - 1); c < i && i-c <= tooFar && load32(in, c)<<8 == v<<8 {
			return 3, i - c
		}
	}
	return 0, 0
}

// match is a length and distance found by the tree.
type match struct{ length, dist uint16 }

// tree searches the binary tree of position i, appending to out each match
// longer than the one before, and inserts i. A position with fewer than nice
// bytes before end is searched but not inserted: its place in the order is not
// yet known.
func (m *finder) tree(in []byte, i, end int, p *params, out []match) []match {
	if i+lookAhead > end {
		return out
	}
	v := load32(in, i)
	base := m.base
	e := base + int32(i) + 1
	h3 := hash3(v)
	best := 2
	if c3 := m.head3[h3]; c3 > base {
		if c := int(c3 - base - 1); i-c <= tooFar && load32(in, c)<<8 == v<<8 {
			best = 3
			out = append(out, match{3, uint16(i - c)})
		}
	}
	m.head3[h3] = e
	h := hash4(v)
	cur := m.head[h]
	limit := min(p.nice, end-i)
	keep := end-i >= p.nice
	var unused [2]int32
	less, more := &unused[0], &unused[1]
	if keep {
		m.head[h] = e
		less, more = &m.link[2*(e&m.mask)], &m.link[2*(e&m.mask)+1]
	}
	lessLen, moreLen := 0, 0
	for depth := p.chain; ; depth-- {
		c := int(cur - base - 1)
		if cur <= base || i-c > m.window || depth == 0 {
			if keep {
				*less, *more = 0, 0
			}
			return out
		}
		l := min(lessLen, moreLen)
		l += matchLen(in, c+l, i+l, limit-l)
		child := 2 * (cur & m.mask)
		if l > best {
			best = l
			n := l
			if l == limit {
				n += matchLen(in, c+l, i+l, min(maxMatch, end-i)-l)
			}
			out = append(out, match{uint16(n), uint16(i - c)})
		}
		// The slot of a position a whole window back is now i's own, so its
		// children are gone.
		if i-c == int(m.mask)+1 {
			if keep {
				*less, *more = 0, 0
			}
			return out
		}
		if l == limit {
			if keep {
				*less, *more = m.link[child], m.link[child+1]
			}
			return out
		}
		if in[c+l] < in[i+l] {
			if keep {
				*less = cur
				less = &m.link[child+1]
			}
			cur, lessLen = m.link[child+1], l
		} else {
			if keep {
				*more = cur
				more = &m.link[child]
			}
			cur, moreLen = m.link[child], l
		}
	}
}
