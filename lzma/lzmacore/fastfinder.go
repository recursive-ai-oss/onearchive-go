package lzmacore

import "encoding/binary"

// The fast parser with a hash chain of at most rowWidth candidates keeps the
// positions of a bucket side by side, newest first, and not as links: one visit
// to memory finds them all. It looks for no match of two bytes, which this
// parser gains next to nothing from, and of a long match it inserts only the
// first positions.
const (
	rowWidth = 4
	// rowHash3Bits is enough for the dictionaries such an encoder is used with,
	// and keeps the table of 3 bytes in the cache.
	rowHash3Bits = 16
	// rowSkip is how many positions of a match are inserted: the rest of a
	// long one is found again through its beginning.
	rowSkip = 16
)

// useRows switches a finder that has just been reset to findRow and skipRows.
// It has half as many buckets as the chains would have, of rowWidth positions
// each, and uses the start of the table of 3 bytes.
func (f *finder) useRows() {
	f.shift++
	n := rowWidth << (32 - f.shift)
	switch {
	case len(f.rows) != n:
		f.rows = make([]uint32, n)
	case f.off == 1: // the positions start over, so none may be left
		clear(f.rows)
	}
}

// findRow is find for rows.
func (f *finder) findRow(buf []byte, pos, avail int, m []Match) []Match {
	if avail < 4 {
		return m
	}
	cur := f.off + uint32(pos)
	b := buf[pos:][:avail]
	v := binary.LittleEndian.Uint32(b)
	h3 := (v & 0xFFFFFF) * hashFactor >> (32 - rowHash3Bits)
	p3 := f.head3[h3&(1<<rowHash3Bits-1)]
	f.head3[h3&(1<<rowHash3Bits-1)] = cur
	row := (*[rowWidth]uint32)(f.rows[int(v*hashFactor>>f.shift)*rowWidth:])
	old := *row
	row[0], row[1], row[2], row[3] = cur, old[0], old[1], old[2]

	// back is the farthest a position may be: what is older is empty.
	back := min(f.dict, cur-f.off)
	best := 2
	if d := cur - p3; d <= back {
		if w := binary.LittleEndian.Uint32(buf[pos-int(d):]) ^ v; w&0xFFFFFF == 0 {
			best = 3
			if w == 0 {
				best = matchLen(buf, pos-int(d), pos, 4, avail)
			}
			m = append(m, Match{best, d})
		}
	}
	limit := min(avail, f.nice)
	for _, p := range old[:f.depth] {
		d := cur - p
		if best >= limit || d > back {
			break
		}
		i := pos - int(d)
		if buf[i+best] == b[best] && binary.LittleEndian.Uint32(buf[i:]) == v {
			if n := matchLen(buf, i, pos, 4, limit); n > best {
				best = n
				m = append(m, Match{n, d})
			}
		}
	}
	// A match that reached the nice length may be longer still.
	if len(m) > 0 {
		if last := &m[len(m)-1]; last.Length >= limit && last.Length < avail {
			last.Length = matchLen(buf, pos-int(last.Distance), pos, last.Length, avail)
		}
	}
	return m
}

// skipRows inserts the n positions from pos, or the first of them.
func (f *finder) skipRows(buf []byte, pos, n int) {
	for end := min(pos+min(n, rowSkip), len(buf)-3); pos < end; pos++ {
		cur := f.off + uint32(pos)
		v := binary.LittleEndian.Uint32(buf[pos:])
		h3 := (v & 0xFFFFFF) * hashFactor >> (32 - rowHash3Bits)
		f.head3[h3&(1<<rowHash3Bits-1)] = cur
		row := (*[rowWidth]uint32)(f.rows[int(v*hashFactor>>f.shift)*rowWidth:])
		row[0], row[1], row[2], row[3] = cur, row[0], row[1], row[2]
	}
}
