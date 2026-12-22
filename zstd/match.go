package zstd

import (
	"encoding/binary"
	"math/bits"
)

const (
	hashPrime = 0x9E3779B185EBCA87

	// treeDepth bounds how far the binary tree compares two positions.
	treeDepth = 1024

	// maxDistance is the farthest back a match is ever looked for.
	maxDistance = 1 << 30
)

// matcher finds the matches of one block after another. A window holds the
// history of the block before the block itself, and matches end with the
// window. Table entries are positions in the window plus one, 0 being empty, so
// that the history can move towards the front (see slide).
type matcher struct {
	p       params
	hash    []uint32 // the newest position of each hash
	chain   []uint32 // hash chains, tree links, or the short table of dfast
	maxDist int
	next    int // the first position not yet in the chains or the tree
	found   []candidate
	opt     *optimal
}

type candidate struct{ n, off int }

// reset prepares m for a frame.
func (m *matcher) reset(p params, maxDist int) {
	m.p, m.maxDist, m.next = p, min(maxDist, maxDistance), 0
	m.hash = table32(m.hash, 1<<p.hashLog)
	switch p.strategy {
	case stFast:
		m.chain = m.chain[:0]
	default:
		m.chain = table32(m.chain, 1<<p.chainLog)
	}
	if p.strategy >= stBTOpt {
		if m.opt == nil {
			m.opt = new(optimal)
		}
		m.opt.reset()
	}
}

func table32(t []uint32, n int) []uint32 {
	if cap(t) < n {
		return make([]uint32, n)
	}
	t = t[:n]
	clear(t)
	return t
}

// slide moves every position delta towards the front, dropping those that fall
// off. delta is a multiple of the window size, so the slots of chains and trees,
// which are positions modulo a smaller power of two, stay where they are.
func (m *matcher) slide(delta int) {
	d := uint32(delta)
	for _, t := range [][]uint32{m.hash, m.chain} {
		for i, v := range t {
			t[i] = max(v, d) - d
		}
	}
	m.next = max(m.next-delta, 0)
}

// primeFrom enters the positions of win from from to before end, so that later
// blocks can match them: a dictionary, or the history a job starts with.
func (m *matcher) primeFrom(win []byte, from, end int) {
	m.next = max(m.next, from)
	end = min(end, len(win)-7)
	win = win[:len(win):len(win)]
	switch {
	case m.p.strategy == stFast:
		shift := (64 - uint(m.p.hashLog)) & 63
		up := (64 - 8*uint(m.p.minMatch)) & 63
		for i := from; i < end; i++ {
			m.hash[(binary.LittleEndian.Uint64(win[i:])<<up*hashPrime)>>shift] = uint32(i + 1)
		}
	case m.p.strategy == stDoubleFast:
		shift := (64 - uint(m.p.hashLog)) & 63
		short := (64 - uint(m.p.chainLog)) & 63
		up := (64 - 8*uint(m.p.minMatch)) & 63
		for i := from; i < end; i++ {
			v := binary.LittleEndian.Uint64(win[i:])
			m.hash[(v*hashPrime)>>shift] = uint32(i + 1)
			m.chain[(v<<up*hashPrime)>>short] = uint32(i + 1)
		}
	case m.p.strategy < stBTLazy2:
		m.insertChain(win, max(end, 0))
	default:
		for ; m.next < end; m.next++ {
			m.tree(win, m.next, treeDepth)
		}
	}
}

// find appends the sequences and literals of win[start:] to s. rep holds the
// repeat offsets in force at start. long holds matches already chosen, which
// the matcher parses around.
func (m *matcher) find(win []byte, start int, rep repeats, long []longMatch, s *sequenceStore) {
	win = win[:len(win):len(win)]
	at := start
	for _, l := range long {
		p, n := start+int(l.pos), int(l.n)
		anchor := at
		// A stretch too short to hold a match is all literals.
		if p-at > 8 {
			from := len(s.seqs)
			anchor = m.parseStretch(win[:p:p], at, rep, s)
			for _, q := range s.seqs[from:] {
				rep.code(q.off, q.lit)
			}
		}
		s.add(win[anchor:p], int(l.off), n)
		rep.code(l.off, uint32(p-anchor))
		at = p + n
		m.skip(win, at)
	}
	anchor := m.parseStretch(win, at, rep, s)
	s.lits = append(s.lits, win[anchor:]...)
}

// parseStretch appends the sequences of win[start:] to s and returns where the
// literals after the last one begin.
func (m *matcher) parseStretch(win []byte, start int, rep repeats, s *sequenceStore) int {
	switch {
	case m.p.strategy == stFast:
		return m.fast(win, start, rep, s)
	case m.p.strategy == stDoubleFast:
		return m.doubleFast(win, start, rep, s)
	case m.p.strategy < stBTOpt:
		return m.lazy(win, start, rep, s)
	}
	return m.parse(win, start, rep, s)
}

// skip passes over a long match that ends at to, entering only its last bytes,
// so that what follows can refer back into it.
func (m *matcher) skip(win []byte, to int) {
	from := max(to-256, 0)
	switch m.p.strategy {
	case stFast, stDoubleFast:
		m.primeFrom(win, from, to)
	default:
		m.next = max(m.next, from)
	}
}

// matchLen returns how many bytes from a and from b on are equal, with a before
// b and b ending the comparison at end.
func matchLen(win []byte, a, b, end int) int {
	n := 0
	for b+n+8 <= end {
		if x := binary.LittleEndian.Uint64(win[a+n:]) ^ binary.LittleEndian.Uint64(win[b+n:]); x != 0 {
			return n + bits.TrailingZeros64(x)>>3
		}
		n += 8
	}
	for b+n < end && win[a+n] == win[b+n] {
		n++
	}
	return n
}

func load32(b []byte, i int) uint32 { return binary.LittleEndian.Uint32(b[i:]) }

// repeatAt returns the length of the match of at least 4 bytes at distance off
// from i, or 0.
func (m *matcher) repeatAt(win []byte, i int, off uint32) int {
	d := int(off)
	if d > i || d > m.maxDist || i+4 > len(win) || load32(win, i-d) != load32(win, i) {
		return 0
	}
	return 4 + matchLen(win, i+4-d, i+4, len(win))
}

// immediate records the matches at the second repeat offset that follow a match
// ending at ip, and returns where they end.
func (m *matcher) immediate(win []byte, ip int, rep *repeats, s *sequenceStore) int {
	for ip < len(win)-8 {
		off := rep[1]
		n := m.repeatAt(win, ip, off)
		if n == 0 {
			break
		}
		s.add(nil, int(off), n)
		rep.code(off, 0)
		ip += n
	}
	return ip
}

func (m *matcher) fast(win []byte, start int, rep repeats, s *sequenceStore) int {
	table := m.hash
	shift := (64 - uint(m.p.hashLog)) & 63
	up := (64 - 8*uint(m.p.minMatch)) & 63
	step := 1
	if m.p.rawLiterals {
		step = m.p.target // a negative level: the acceleration
	}
	end := len(win)
	anchor := start
	for ip := start; ip < end-8; {
		v := binary.LittleEndian.Uint64(win[ip:])
		h := (v << up * hashPrime) >> shift
		c := int(table[h]) - 1
		table[h] = uint32(ip + 1)
		at, off, n := ip+1, int(rep[0]), 0
		if n = m.repeatAt(win, at, rep[0]); n == 0 {
			if c < 0 || ip-c > m.maxDist || load32(win, c) != uint32(v) {
				ip += step + (ip-anchor)>>7
				continue
			}
			at, off = ip, ip-c
			n = 4 + matchLen(win, c+4, ip+4, end)
			for at > anchor && c > 0 && win[at-1] == win[c-1] {
				at, c, n = at-1, c-1, n+1
			}
		}
		s.add(win[anchor:at], off, n)
		rep.code(uint32(off), uint32(at-anchor))
		next := at + n
		if next < end-8 {
			table[(binary.LittleEndian.Uint64(win[ip+2:])<<up*hashPrime)>>shift] = uint32(ip + 3)
			table[(binary.LittleEndian.Uint64(win[next-2:])<<up*hashPrime)>>shift] = uint32(next - 1)
		}
		ip = m.immediate(win, next, &rep, s)
		anchor = ip
	}
	return anchor
}

func (m *matcher) doubleFast(win []byte, start int, rep repeats, s *sequenceStore) int {
	long, short := m.hash, m.chain
	longShift := (64 - uint(m.p.hashLog)) & 63
	shortShift := (64 - uint(m.p.chainLog)) & 63
	up := (64 - 8*uint(m.p.minMatch)) & 63
	end := len(win)
	anchor := start
	for ip := start; ip < end-8; {
		v := binary.LittleEndian.Uint64(win[ip:])
		hl := (v * hashPrime) >> longShift
		hs := (v << up * hashPrime) >> shortShift
		cl, cs := int(long[hl])-1, int(short[hs])-1
		long[hl], short[hs] = uint32(ip+1), uint32(ip+1)
		at, c, off, n := ip+1, 0, int(rep[0]), 0
		if n = m.repeatAt(win, at, rep[0]); n == 0 {
			switch {
			case cl >= 0 && ip-cl <= m.maxDist && binary.LittleEndian.Uint64(win[cl:]) == v:
				at, c = ip, cl
				n = 8 + matchLen(win, c+8, at+8, end)
			case cs >= 0 && ip-cs <= m.maxDist && load32(win, cs) == uint32(v):
				at, c = ip, cs
				n = 4 + matchLen(win, c+4, at+4, end)
				// A long match one byte further on is worth more.
				if ip+1 < end-8 {
					v1 := binary.LittleEndian.Uint64(win[ip+1:])
					h1 := (v1 * hashPrime) >> longShift
					c1 := int(long[h1]) - 1
					long[h1] = uint32(ip + 2)
					if c1 >= 0 && ip+1-c1 <= m.maxDist && binary.LittleEndian.Uint64(win[c1:]) == v1 {
						if n1 := 8 + matchLen(win, c1+8, ip+9, end); n1 > n {
							at, c, n = ip+1, c1, n1
						}
					}
				}
			default:
				ip += 1 + (ip-anchor)>>8
				continue
			}
			off = at - c
			for at > anchor && c > 0 && win[at-1] == win[c-1] {
				at, c, n = at-1, c-1, n+1
			}
		}
		s.add(win[anchor:at], off, n)
		rep.code(uint32(off), uint32(at-anchor))
		next := at + n
		if next < end-8 {
			for _, i := range [2]int{ip + 2, next - 2} {
				v := binary.LittleEndian.Uint64(win[i:])
				long[(v*hashPrime)>>longShift] = uint32(i + 1)
				short[(v<<up*hashPrime)>>shortShift] = uint32(i + 1)
			}
		}
		ip = m.immediate(win, next, &rep, s)
		anchor = ip
	}
	return anchor
}

// insertChain enters the positions before to into the hash chains.
func (m *matcher) insertChain(win []byte, to int) {
	to = min(to, len(win)-7)
	shift := (64 - uint(m.p.hashLog)) & 63
	up := (64 - 8*uint(m.p.minMatch)) & 63
	mask := len(m.chain) - 1
	for i := m.next; i < to; i++ {
		h := (binary.LittleEndian.Uint64(win[i:]) << up * hashPrime) >> shift
		m.chain[i&mask] = m.hash[h]
		m.hash[h] = uint32(i + 1)
	}
	m.next = max(m.next, to)
}

// searchChain returns the longest match of at least 4 bytes at ip, which must
// have 8 bytes after it, nearest first.
func (m *matcher) searchChain(win []byte, ip int) (n, off int) {
	m.insertChain(win, ip)
	shift := (64 - uint(m.p.hashLog)) & 63
	up := (64 - 8*uint(m.p.minMatch)) & 63
	cur := int(m.hash[(binary.LittleEndian.Uint64(win[ip:])<<up*hashPrime)>>shift])
	mask := len(m.chain) - 1
	end := len(win)
	best := 3
	for tries := 1 << m.p.searchLog; cur != 0 && tries > 0; tries-- {
		c := cur - 1
		d := ip - c
		if d > m.maxDist || d <= 0 {
			break
		}
		// Only a candidate that also matches one byte past the best can beat it.
		if load32(win, c+best-3) == load32(win, ip+best-3) {
			if l := matchLen(win, c, ip, end); l > best {
				best, off = l, d
				if ip+l == end {
					break
				}
			}
		}
		if d > mask {
			break // the link of c has been written over
		}
		cur = int(m.chain[c&mask])
		if cur > c {
			break
		}
	}
	if off == 0 {
		return 0, 0
	}
	return best, off
}

// tree enters ip, which must have 8 bytes after it, into the binary tree of its
// hash and appends to m.found the matches longer than best that it meets on the
// way down, each longer than the one before.
//
// The tree orders positions by the bytes that follow them. Positions that agree
// as far as the window goes cannot be ordered, so the walk drops what is below
// them; those that agree for treeDepth bytes replace one another.
func (m *matcher) tree(win []byte, ip, best int) {
	shift := (64 - uint(m.p.hashLog)) & 63
	up := (64 - 8*uint(m.p.minMatch)) & 63
	h := (binary.LittleEndian.Uint64(win[ip:]) << up * hashPrime) >> shift
	cur := int(m.hash[h])
	m.hash[h] = uint32(ip + 1)

	links := m.chain
	mask := len(links)/2 - 1
	smaller := 2 * (ip & mask)
	larger := smaller + 1
	end := min(len(win), ip+treeDepth)
	var below, above int // bytes known equal on either side
	for tries := 1 << m.p.searchLog; cur != 0 && tries > 0; tries-- {
		c := cur - 1
		d := ip - c
		if d > m.maxDist || d > mask || d <= 0 {
			break
		}
		pair := 2 * (c & mask)
		l := min(below, above)
		l += matchLen(win, c+l, ip+l, end)
		if l > best {
			best = l
			m.found = append(m.found, candidate{l, d})
		}
		if ip+l == end {
			if l == treeDepth {
				links[smaller], links[larger] = links[pair], links[pair+1]
				return
			}
			break
		}
		if win[c+l] < win[ip+l] {
			links[smaller] = uint32(cur)
			smaller = pair + 1
			cur = int(links[smaller])
			below = l
		} else {
			links[larger] = uint32(cur)
			larger = pair
			cur = int(links[larger])
			above = l
		}
	}
	links[smaller], links[larger] = 0, 0
}

// search enters the positions before ip into the tree, then ip, and leaves in
// m.found the matches at ip longer than best.
func (m *matcher) search(win []byte, ip, best int) {
	// The inside of a very long match adds nothing a search would use.
	if ip-m.next > treeDepth+treeDepth/2 {
		m.next = ip - treeDepth
	}
	for ; m.next < ip; m.next++ {
		m.tree(win, m.next, treeDepth)
	}
	if ip < m.next {
		return
	}
	m.tree(win, ip, best)
	m.next = ip + 1
}

// longest returns the longest match of at least 4 bytes at ip by the chains or
// the tree.
func (m *matcher) longest(win []byte, ip int) (n, off int) {
	if m.p.strategy < stBTLazy2 {
		return m.searchChain(win, ip)
	}
	m.found = m.found[:0]
	m.search(win, ip, 3)
	if len(m.found) == 0 {
		return 0, 0
	}
	c := m.found[len(m.found)-1]
	if c.n == treeDepth {
		c.n += matchLen(win, ip+c.n-c.off, ip+c.n, len(win))
	}
	return c.n, c.off
}

// lazy is the parse of the greedy, lazy and lazy2 strategies, and of btlazy2:
// take the best match at a position unless one of the next one or two
// positions has a better one.
func (m *matcher) lazy(win []byte, start int, rep repeats, s *sequenceStore) int {
	depth := 0
	switch m.p.strategy {
	case stLazy:
		depth = 1
	case stLazy2, stBTLazy2:
		depth = 2
	}
	end := len(win)
	anchor := start
	for ip := start; ip < end-8; {
		at, off := ip+1, int(rep[0])
		n := m.repeatAt(win, at, rep[0])
		if n == 0 || depth > 0 {
			if l, o := m.longest(win, ip); l > n {
				at, off, n = ip, o, l
			}
		}
		if n < 4 {
			ip += 1 + (ip-anchor)>>8
			continue
		}
		for i, left := ip+1, depth; left > 0 && i < end-8; i, left = i+1, left-1 {
			// A later start has to repay the literal it costs.
			price := int(highBit(uint32(off) + 1))
			if l := m.repeatAt(win, i, rep[0]); l > 0 && 3*l > 3*n-price+1 {
				at, off, n = i, int(rep[0]), l
				price = int(highBit(uint32(off) + 1))
			}
			margin := 4
			if left < depth {
				margin = 7
			}
			if l, o := m.longest(win, i); l >= 4 && 4*l-int(highBit(uint32(o)+1)) > 4*n-price+margin {
				at, off, n = i, o, l
				left = depth + 1
			}
		}
		for at > anchor && at > off && win[at-1] == win[at-off-1] {
			at, n = at-1, n+1
		}
		s.add(win[anchor:at], off, n)
		rep.code(uint32(off), uint32(at-anchor))
		ip = m.immediate(win, at+n, &rep, s)
		anchor = ip
	}
	return anchor
}
