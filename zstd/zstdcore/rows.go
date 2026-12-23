package zstdcore

import (
	"encoding/binary"
	"math/bits"
)

// The Greedy, Lazy and Lazy2 strategies with a SearchLog of 4 or 5 keep their
// positions in rows rather than hash chains: the last 1<<SearchLog positions of
// one hash lie side by side, so that the candidates come from one or two cache
// lines and not from a walk through memory. An entry is a position plus one,
// modulo 1<<posBits, and beside it in tags is a byte of its hash: the tags of a
// row are compared eight at a time, and only the entries that agree are looked
// at. Each row is a ring, and heads says where its newest entry is. The table of
// rows is the chain table, of 1<<ChainLog entries.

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
	table, heads, tags := m.chain, m.heads, m.tags
	if len(table) == 0 || len(heads) == 0 || len(tags) != len(table) {
		return
	}
	up := (64 - 8*uint(m.p.MinMatch)) & 63
	rl := uint(m.p.SearchLog) & 7
	shift := (64 - uint(m.p.ChainLog) + rl) & 63
	low := (shift - 8) & 63
	ring := uint32(1)<<rl - 1
	pm := m.posMask
	for i := from; i < to; i++ {
		h := (binary.LittleEndian.Uint64(win[i:]) << up) * hashPrime
		r := h >> shift & uint64(len(heads)-1)
		k := (uint32(heads[r]) - 1) & ring
		heads[r] = uint8(k)
		e := (uint32(r)<<rl | k) & uint32(len(table)-1)
		table[e], tags[e] = uint32(i+1)&pm, uint8(h>>low)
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
	tags := m.tags[r<<rl:][:1<<rl]
	tag := uint64(uint8(h>>((shift-8)&63))) * 0x0101010101010101
	// Bit k of found is set if the entry k places round from the head, the
	// k-th newest, has this tag.
	var found uint32
	if len(tags) == 16 {
		found = uint32(bits.RotateLeft16(uint16(sameBytes(tags, tag)|sameBytes(tags[8:], tag)<<8), -head))
	} else {
		found = bits.RotateLeft32(sameBytes(tags, tag)|sameBytes(tags[8:], tag)<<8|
			sameBytes(tags[16:], tag)<<16|sameBytes(tags[24:], tag)<<24, -head)
	}
	pm := m.posMask
	pos := uint32(ip+1) & pm
	maxDist := uint32(m.maxDist)
	end := len(win)
	best := 3
	// Newest first.
	for ; found != 0; found &= found - 1 {
		e := row[(head+bits.TrailingZeros32(found))&(len(row)-1)]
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

// sameBytes returns a bit for each of the first eight bytes of p that equals
// the byte repeated in tag.
func sameBytes(p []byte, tag uint64) uint32 {
	const low7 = 0x7F7F7F7F7F7F7F7F
	x := binary.LittleEndian.Uint64(p) ^ tag
	// The high bit of each byte that is zero, gathered into one byte.
	z := ^((x&low7 + low7) | x | low7)
	return uint32((z >> 7) * 0x0102040810204080 >> 56)
}
