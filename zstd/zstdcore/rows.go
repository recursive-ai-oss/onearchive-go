package zstdcore

import "encoding/binary"

// The Greedy, Lazy and Lazy2 strategies with a SearchLog of 4 or 5 keep their
// positions in rows rather than hash chains: the last 1<<SearchLog positions of
// one hash lie side by side, so that the candidates come from one or two cache
// lines and not from a walk through memory. An entry is as in the tables of
// Fast and DoubleFast: a position plus one, modulo 1<<posBits, and above that
// bits of the hash. Each row is a ring, and heads says where its newest entry
// is. The table of rows is the chain table, of 1<<ChainLog entries.

func (m *MatchFinder) rows() bool {
	return m.p.Strategy >= Greedy && m.p.Strategy < BinaryTreeLazy2 && (m.p.SearchLog == 4 || m.p.SearchLog == 5)
}

// longRun is how many positions may be waiting to be entered before the middle
// of them is left out: they lie inside a long match, which adds little.
const longRun = 384

// insertRows enters the positions before to.
func (m *MatchFinder) insertRows(win []byte, to int) {
	to = min(to, len(win)-7)
	i := m.next
	if i >= to {
		return
	}
	if to-i > longRun {
		m.enterRows(win, i, i+longRun/4)
		i = to - longRun/8
	}
	m.enterRows(win, i, to)
	m.next = to
}

// enterRows enters the positions from from to before to, which have 8 bytes
// after them.
func (m *MatchFinder) enterRows(win []byte, from, to int) {
	table, heads := m.chain, m.heads
	if len(table) == 0 || len(heads) == 0 {
		return
	}
	up := (64 - 8*uint(m.p.MinMatch)) & 63
	rl := uint(m.p.SearchLog) & 7
	shift := (64 - uint(m.p.ChainLog) + rl) & 63
	low := (shift - 32) & 63
	ring := uint32(1)<<rl - 1
	pm := m.posMask
	for i := from; i < to; i++ {
		h := (binary.LittleEndian.Uint64(win[i:]) << up) * hashPrime
		r := h >> shift & uint64(len(heads)-1)
		k := (uint32(heads[r]) - 1) & ring
		heads[r] = uint8(k)
		table[(uint32(r)<<rl|k)&uint32(len(table)-1)] = uint32(h>>low)&^pm | uint32(i+1)&pm
	}
}

// searchRows is searchChain over the rows.
func (m *MatchFinder) searchRows(win []byte, ip int) (n, off int) {
	m.insertRows(win, ip)
	up := (64 - 8*uint(m.p.MinMatch)) & 63
	rl := uint(m.p.SearchLog) & 7
	shift := (64 - uint(m.p.ChainLog) + rl) & 63
	h := (binary.LittleEndian.Uint64(win[ip:]) << up) * hashPrime
	r := int(h >> shift & uint64(len(m.heads)-1))
	row := m.chain[r<<rl:][:1<<rl]
	head := int(m.heads[r])
	pm := m.posMask
	tag := uint32(h>>((shift-32)&63)) &^ pm
	pos := uint32(ip+1) & pm
	maxDist := uint32(m.maxDist)
	end := len(win)
	best := 3
	// Newest first: from the head round the ring.
	for k := range row {
		e := row[(head+k)&(len(row)-1)]
		if e^tag > pm {
			continue
		}
		d := (pos - e) & pm
		c := ip - int(d)
		// What follows is older still.
		if d-1 >= maxDist || c < 0 {
			break
		}
		// Only a candidate that also matches one byte past the best can beat it.
		if load32(win, c+best-3) == load32(win, ip+best-3) {
			if l := matchLen(win, c, ip, end); l > best {
				best, off = l, int(d)
				if ip+l == end {
					break
				}
			}
		}
	}
	if off == 0 {
		return 0, 0
	}
	return best, off
}
