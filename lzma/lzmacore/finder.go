package lzmacore

import (
	"encoding/binary"
	"math/bits"
)

// MatchFinder names the structure an Encoder finds earlier occurrences with: a
// hash chain or a binary tree per bucket of its main hash, which covers the
// given number of bytes. See HashChain and BinaryTree.
type MatchFinder uint8

// The match finders of an Encoder.
const (
	HC3 MatchFinder = iota + 1
	HC4
	BT2
	BT3
	BT4
)

// minNice is the shortest nice length of a match finder: the bytes it hashes.
func (m MatchFinder) minNice() int {
	switch m {
	case HC3, BT3:
		return 3
	case BT2:
		return 2
	}
	return 4
}

func (m MatchFinder) tree() bool { return m >= BT2 }

const (
	hash2Size  = 1 << 16
	hash3Bits  = 18
	hashFactor = 2654435761
	// minCyclic is the first size of the links, which grow with the data.
	minCyclic = 1 << 12
)

// Match is an earlier repeat of the bytes at a position: Length bytes of it,
// found Distance bytes back, 1 or more.
type Match struct {
	Length   int
	Distance uint32
}

// finder holds positions as off plus the window index, so that everything
// below off is empty: moving the window down and starting over need no pass
// over the tables, only a larger off.
type finder struct {
	kind   MatchFinder
	dict   uint32
	nice   int
	depth  int
	off    uint32
	shift  uint32 // 32 less the bits of the main hash
	head   []uint32
	head2  []uint32
	head3  []uint32
	son    []uint32 // one link per position for a chain, two for a tree
	hbits  int      // bits of the main hash
	rows   []uint32 // the buckets of findRow, if it is in use
	cyclic int      // positions the links remember at most
	next   int      // slot of the next position
}

func mainHashBits(kind MatchFinder, dict uint32) int {
	if kind == BT2 {
		return 16
	}
	return min(max(bits.Len32(dict-1)-1, 16), 22)
}

func sized(s []uint32, n int) []uint32 {
	if len(s) != n {
		return make([]uint32, n)
	}
	return s
}

// reset empties the finder. used is the length of the window it was last used
// with, and hashDict the dictionary size the main hash table is sized for.
func (f *finder) reset(kind MatchFinder, dict, hashDict uint32, nice, depth, used int) {
	hb := mainHashBits(kind, hashDict)
	same := f.kind == kind && f.dict == dict && len(f.head) == 1<<hb
	if same && uint64(f.off)+uint64(used) < 1<<31 {
		f.off += uint32(used) + 1
	} else {
		f.off = 1
		if !same {
			f.son = nil
		}
		f.head = sized(f.head, 1<<hb)
		clear(f.head)
		f.head2, f.head3 = f.head2[:0], f.head3[:0]
		if kind != BT2 {
			f.head2 = sized(f.head2[:cap(f.head2)], hash2Size)
			clear(f.head2)
		}
		if kind == HC4 || kind == BT4 {
			f.head3 = sized(f.head3[:cap(f.head3)], 1<<hash3Bits)
			clear(f.head3)
		}
		clear(f.son)
	}
	f.kind, f.dict, f.nice, f.depth, f.hbits = kind, dict, nice, depth, hb
	f.shift = uint32(32 - hb)
	f.cyclic = int(dict) + 1
	f.next = 0
}

// slide follows the window moving down by n bytes.
func (f *finder) slide(n int) {
	if uint64(f.off)+uint64(n) < 1<<31 {
		f.off += uint32(n)
		return
	}
	// The positions are about to overflow: rebase them all.
	sub := f.off + uint32(n) - 1
	for _, t := range [...][]uint32{f.head, f.head2, f.head3, f.son, f.rows} {
		for i, v := range t {
			t[i] = v - min(v, sub)
		}
	}
	f.off = 1
}

func (f *finder) grow() {
	links := 1
	if f.kind.tree() {
		links = 2
	}
	n := min(max(2*len(f.son)/links, minCyclic), f.cyclic)
	s := make([]uint32, n*links)
	copy(s, f.son)
	f.son = s
}

// matchLen extends a common prefix of length n of buf[a:] and buf[b:], up to
// limit. a is before b and b+limit is within buf.
func matchLen(buf []byte, a, b, n, limit int) int {
	x, y := buf[a:][:limit], buf[b:][:limit]
	for n+8 <= len(x) {
		if d := binary.LittleEndian.Uint64(x[n:]) ^ binary.LittleEndian.Uint64(y[n:]); d != 0 {
			return n + bits.TrailingZeros64(d)>>3
		}
		n += 8
	}
	for n < len(x) && x[n] == y[n] {
		n++
	}
	return n
}

// find inserts the position pos and appends to m the matches there, each longer
// than the one before and each the nearest of its length. avail is the number
// of bytes from pos on, at most 273.
func (f *finder) find(buf []byte, pos, avail int, m []Match) []Match {
	return f.advance(buf, pos, avail, m, true)
}

// skip inserts the position pos.
func (f *finder) skip(buf []byte, pos, avail int) {
	f.advance(buf, pos, avail, nil, false)
}

func (f *finder) advance(buf []byte, pos, avail int, m []Match, report bool) []Match {
	links := 1
	if f.kind.tree() {
		links = 2
	}
	slot := f.next
	if slot*links >= len(f.son) {
		f.grow()
	}
	if f.next++; f.next == f.cyclic {
		f.next = 0
	}
	width := f.kind.minNice()
	if avail < width {
		f.son[slot*links] = 0
		f.son[slot*links+links-1] = 0
		return m
	}
	cur := f.off + uint32(pos)
	best := 1
	v, h := f.hash(buf, pos)
	if f.kind != BT2 {
		h2 := uint32(binary.LittleEndian.Uint16(buf[pos:]))
		p := f.head2[h2]
		f.head2[h2] = cur
		if p >= f.off && cur-p <= f.dict && report {
			i := int(p - f.off)
			if binary.LittleEndian.Uint16(buf[i:]) == uint16(h2) {
				best = 2
				m = append(m, Match{2, cur - p})
			}
		}
		if len(f.head3) != 0 {
			h3 := (v & 0xFFFFFF) * hashFactor >> (32 - hash3Bits)
			p := f.head3[h3]
			f.head3[h3] = cur
			if p >= f.off && cur-p <= f.dict && report {
				if n := matchLen(buf, int(p-f.off), pos, 0, avail); n > best {
					best = n
					m = append(m, Match{n, cur - p})
				}
			}
		}
	}
	old := f.head[h]
	limit := min(avail, f.nice)
	var found bool
	switch {
	case !f.kind.tree():
		f.head[h] = cur
		f.son[slot] = old
		if report {
			m, found = f.chain(buf, pos, old, slot, limit, best, m)
		}
	case avail >= f.nice:
		f.head[h] = cur
		m, found = f.walk(buf, pos, old, slot, limit, best, m, report, true)
	default:
		// The data ends, for now, inside the nice length: the tree is ordered
		// by that many bytes, so the position is looked up and left out.
		f.son[2*slot], f.son[2*slot+1] = 0, 0
		if report {
			m, found = f.walk(buf, pos, old, slot, limit, best, m, true, false)
		}
	}
	// A match that reached the nice length may be longer still.
	if report && len(m) > 0 {
		last := &m[len(m)-1]
		if (found || last.Length >= limit) && last.Length < avail {
			last.Length = matchLen(buf, pos-int(last.Distance), pos, last.Length, avail)
		}
	}
	return m
}

func (f *finder) chain(buf []byte, pos int, p uint32, slot, limit, best int, m []Match) ([]Match, bool) {
	cur := f.off + uint32(pos)
	for depth := f.depth; depth > 0 && p >= f.off && cur-p <= f.dict && best < limit; depth-- {
		delta := int(cur - p)
		i := pos - delta
		if buf[i+best] == buf[pos+best] {
			if n := matchLen(buf, i, pos, 0, limit); n > best {
				best = n
				m = append(m, Match{n, uint32(delta)})
				if n == limit {
					return m, true
				}
			}
		}
		j := slot - delta
		if j < 0 {
			j += f.cyclic
		}
		p = f.son[j]
	}
	return m, false
}

// walk searches the tree rooted at p for the position pos, and with insert
// makes pos its new root.
func (f *finder) walk(buf []byte, pos int, p uint32, slot, limit, best int, m []Match, report, insert bool) ([]Match, bool) {
	cur := f.off + uint32(pos)
	son := f.son
	// left and right are where the next smaller and the next greater node go.
	left, right := 2*slot, 2*slot+1
	leftLen, rightLen := 0, 0
	for depth := f.depth; depth > 0 && p >= f.off && cur-p <= f.dict; depth-- {
		delta := int(cur - p)
		i := pos - delta
		j := slot - delta
		if j < 0 {
			j += f.cyclic
		}
		j *= 2
		n := matchLen(buf, i, pos, min(leftLen, rightLen), limit)
		if report && n > best {
			best = n
			m = append(m, Match{n, uint32(delta)})
		}
		if n == limit {
			if insert {
				son[left], son[right] = son[j], son[j+1]
			}
			return m, true
		}
		if buf[i+n] < buf[pos+n] {
			if insert {
				son[left] = p
				left = j + 1
			}
			p = son[j+1]
			leftLen = n
		} else {
			if insert {
				son[right] = p
				right = j
			}
			p = son[j]
			rightLen = n
		}
	}
	if insert {
		son[left], son[right] = 0, 0
	}
	return m, false
}

// hash is the main hash of the bytes at pos, and v the bytes it was made of.
func (f *finder) hash(buf []byte, pos int) (v, h uint32) {
	switch f.kind {
	case BT2:
		h = uint32(binary.LittleEndian.Uint16(buf[pos:]))
	case HC3, BT3:
		v = uint32(binary.LittleEndian.Uint16(buf[pos:])) | uint32(buf[pos+2])<<16
		h = v * hashFactor >> f.shift
	default:
		v = binary.LittleEndian.Uint32(buf[pos:])
		h = v * hashFactor >> f.shift
	}
	return v, h
}

// String returns the name of the value: "HC3", "HC4", "BT2", "BT3" or "BT4",
// or "unknown" for a value that is none of the constants.
func (m MatchFinder) String() string {
	names := [...]string{"HC3", "HC4", "BT2", "BT3", "BT4"}
	if m >= 1 && int(m)-1 < len(names) {
		return names[m-1]
	}
	return "unknown"
}
