package brotli

import (
	"encoding/binary"
	"math/bits"
)

// longCopy is the copy length from which only the ends of a copy are entered
// into a rowTable.
const longCopy = 96

// parseRows is parse with a rowTable.
func (e *encoder) parseRows(cmds []command, data []byte, start int) []command {
	p := e.params
	m := &e.rows
	// Enter the positions at the end of the block before, which now have the
	// bytes their hash needs.
	for i := max(start-7, m.next); i < start && i+8 <= len(data); i++ {
		m.insert(data, i)
		m.next = i + 1
	}
	ring := e.ring
	n := len(data)
	i, literals := start, start
	for i < n {
		best, score := e.searchRows(data, i, &ring)
		if score <= 0 {
			i += 1 + (i-literals)>>p.skip
			continue
		}
		for wait := 0; wait < p.lazy && best.cover < uint32(p.enough) && i+1 < n; wait++ {
			next, nextScore := e.searchRows(data, i+1, &ring)
			if nextScore <= score+90 {
				break
			}
			i++
			best, score = next, nextScore
		}
		cmds = append(cmds, command{uint32(i - literals), best.cover, best.length, best.dist})
		if int(best.dist) <= min(e.window, m.base+i) && best.dist != ring[0] {
			ring.push(best.dist)
		}
		end := i + int(best.cover)
		j, stop := max(i+1, m.next), min(end, n-7)
		if e.quality < 4 && stop-j > 3 {
			// The fast qualities enter only the ends of a copy.
			m.insert(data, j)
			j = stop - 2
		} else if stop-j > longCopy {
			for k := j; k < j+longCopy/4; k++ {
				m.insert(data, k)
			}
			j = stop - longCopy/4
		}
		for ; j < stop; j++ {
			m.insert(data, j)
		}
		m.next = max(m.next, stop)
		i, literals = end, end
	}
	if literals < n {
		cmds = append(cmds, command{insert: uint32(n - literals)})
	}
	return cmds
}

// searchRows returns the best copy for data[i:] and its score, and enters i.
func (e *encoder) searchRows(data []byte, i int, ring *distanceRing) (best match, score int) {
	p := e.params
	m := &e.rows
	maxDist := min(e.window, m.base+i)
	rest := data[i:]
	if len(rest) < 8 {
		return best, score
	}
	v := binary.LittleEndian.Uint64(rest)
	longest := 3
	for k, d := range ring {
		if int(d) > min(maxDist, i) {
			continue
		}
		// Two bytes make a copy of the last distance, three one of an older.
		x := binary.LittleEndian.Uint32(data[i-int(d):]) ^ uint32(v)
		if x&0xffff != 0 || k > 0 && x&0xff0000 != 0 {
			continue
		}
		l := bits.TrailingZeros32(x) >> 3
		if x == 0 {
			l = matchLength(data[i-int(d):], rest)
		}
		cost := 144
		if k > 0 {
			cost = 200
		}
		if s := matchScore(l, cost); s > score {
			best, score = match{uint32(l), uint32(l), d}, s
			longest = max(longest, l)
		}
	}
	row, tag := m.row(v)
	add := i >= m.next
	if add {
		m.next = i + 1
	}
	if longest >= p.nice || longest >= len(rest) {
		if add {
			row.add(tag, m.off+uint32(i))
		}
		return best, score
	}
	head := row.head
	depth := p.depth
	for mask := row.matching(tag); mask != 0 && depth > 0; mask &= mask - 1 {
		c := int(int32(row.pos[(head+uint32(bits.TrailingZeros16(mask)))&(rowWidth-1)] - m.off))
		if c < 0 || i-c > maxDist {
			break
		}
		if c >= i {
			continue
		}
		depth--
		// Only a longer match than the last is of interest.
		if data[c+longest] != rest[longest] {
			continue
		}
		if l := matchLength(data[c:], rest); l > longest {
			longest = l
			if s := matchScore(l, newDistanceCost(uint32(i-c))); s > score {
				best, score = match{uint32(l), uint32(l), uint32(i - c)}, s
			}
			if l >= p.nice || l >= len(rest) {
				break
			}
		}
	}
	if add {
		row.add(tag, m.off+uint32(i))
	}
	if p.words > 0 && best.cover < 12 {
		if w := findWord(rest, maxDist, p.words > 1); w.cover > best.cover {
			if s := matchScore(int(w.cover), newDistanceCost(w.dist)); s > score {
				best, score = w, s
			}
		}
	}
	return best, score
}
