package brotli

import (
	"encoding/binary"
	"math/bits"
	"slices"
)

// matchLength returns the length of the common prefix of a and b.
func matchLength(a, b []byte) int {
	n := min(len(a), len(b))
	a, b = a[:n], b[:n]
	i := 0
	for ; len(a)-i >= 8 && len(b)-i >= 8; i += 8 {
		if x := binary.LittleEndian.Uint64(a[i:]) ^ binary.LittleEndian.Uint64(b[i:]); x != 0 {
			return i + bits.TrailingZeros64(x)>>3
		}
	}
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}

// positions keeps the hash tables of a match finder valid while the input
// buffer slides and from one stream to the next. A table holds off+i for the
// byte data[i]; anything that gives a negative i is empty or stale. So a new
// stream need not clear them.
type positions struct {
	off  uint32
	base int // stream position of data[0]
	used int // bytes of data seen
	next int // first byte of data not yet entered
}

// rebaseAt keeps table values far from overflow.
const rebaseAt = 1 << 30

// start prepares for a new stream and reports whether the tables must be
// cleared.
func (p *positions) start() (stale bool) {
	p.off += uint32(p.used) + 1
	p.base, p.used, p.next = 0, 0, 0
	if p.off > rebaseAt {
		p.off = 1
		return true
	}
	return false
}

// slide notes that the first n bytes of data were dropped. It returns how much
// every table value must be lowered by, usually nothing.
func (p *positions) slide(n int) (lower uint32) {
	p.off += uint32(n)
	p.base += n
	p.used -= n
	p.next = max(p.next-n, 0)
	if p.off > rebaseAt {
		lower = p.off - 1
		p.off = 1
	}
	return lower
}

func lower(table []uint32, by uint32) {
	if by == 0 {
		return
	}
	for i, v := range table {
		table[i] = v - min(v, by)
	}
}

const (
	hashMultiplier4 = 0x1E35A7BD
	hashMultiplier8 = 0x9E3779B185EBCA87
)

// hashChain finds matches among the positions that share a hash of the next
// bytes: only the latest, or a chain of them.
type hashChain struct {
	positions
	head  []uint32
	chain []uint32 // by stream position; nil when only the latest is kept
	mask  int      // of chain
	shift uint     // 64 less the hash bits
	drop  uint     // bits of the next 8 bytes left out of the hash
}

func (m *hashChain) init(hashBytes, hashBits, windowBits int, chained bool) {
	m.shift, m.drop = uint(64-hashBits), uint(64-8*hashBytes)
	if len(m.head) != 1<<hashBits {
		m.head = make([]uint32, 1<<hashBits)
	}
	m.mask = 0
	if chained {
		m.mask = 1<<windowBits - 1
	}
}

func (m *hashChain) reset() {
	if m.start() {
		clear(m.head)
		clear(m.chain)
	}
}

func (m *hashChain) slideBy(n int) {
	by := m.slide(n)
	lower(m.head, by)
	lower(m.chain, by)
}

func (m *hashChain) hash(p []byte) uint {
	return uint((binary.LittleEndian.Uint64(p) << (m.drop & 63)) * hashMultiplier8 >> (m.shift & 63))
}

// insert enters data[i], which needs 8 bytes to hash, and returns what the
// latest position with the same hash was.
func (m *hashChain) insert(data []byte, i int) uint32 {
	h := m.hash(data[i:]) % uint(len(m.head))
	previous := m.head[h]
	m.head[h] = m.off + uint32(i)
	if m.mask != 0 {
		at := (m.base + i) & m.mask
		if at >= len(m.chain) {
			m.chain = slices.Grow(m.chain, at+1-len(m.chain))
			m.chain = m.chain[:min(cap(m.chain), m.mask+1)]
		}
		m.chain[at] = previous
	}
	return previous
}

// binaryTree keeps, for each hash of 4 bytes, the positions in a tree ordered
// by the bytes at them, the latest at the root. It finds for every length the
// nearest match.
type binaryTree struct {
	positions
	head  []uint32
	three []uint32 // latest position of each hash of 3 bytes
	nodes []uint32 // two children for each stream position
	mask  int
	nice  int // a match this long ends a search
	depth int
}

const (
	treeHashBits  = 17
	shortHashBits = 15
	// maxTreeBits bounds how far back the tree reaches, and so its memory.
	maxTreeBits = 22
)

func (t *binaryTree) init(windowBits, nice, depth int) {
	if t.head == nil {
		t.head = make([]uint32, 1<<treeHashBits)
		t.three = make([]uint32, 1<<shortHashBits)
	}
	t.mask = 1<<min(windowBits, maxTreeBits) - 1
	t.nice, t.depth = nice, depth
}

func (t *binaryTree) reset() {
	if t.start() {
		clear(t.head)
		clear(t.three)
		clear(t.nodes)
	}
}

func (t *binaryTree) slideBy(n int) {
	by := t.slide(n)
	lower(t.head, by)
	lower(t.three, by)
	lower(t.nodes, by)
}

// match is a candidate copy: cover bytes, coded with the copy length length.
type match struct {
	cover, length, dist uint32
}

// advance enters every position before i that has the bytes after it that the
// tree order depends on; the others wait for more input, so that the output
// does not depend on how the input arrived.
func (t *binaryTree) advance(data []byte, i int) {
	for t.next < i && t.next+t.nice <= len(data) {
		t.walk(data, t.next, t.mask-15, true, nil)
		t.next++
	}
}

// find appends the matches for data[i:], at most maxDist back, each longer and
// farther than the one before, and enters i if it can.
func (t *binaryTree) find(data []byte, i, maxDist int, out []match) []match {
	t.advance(data, i)
	if i+4 > len(data) {
		return out
	}
	maxDist = min(maxDist, t.mask-15)
	best := 2
	h := uint32(binary.LittleEndian.Uint16(data[i:])) | uint32(data[i+2])<<16
	h = h * hashMultiplier4 >> (32 - shortHashBits)
	if c := int(int32(t.three[h] - t.off)); c >= 0 && c < i && i-c <= min(maxDist, 1<<16) {
		if n := matchLength(data[c:], data[i:]); n >= 3 {
			best = n
			out = append(out, match{uint32(n), uint32(n), uint32(i - c)})
		}
	}
	t.three[h] = t.off + uint32(i)
	insert := t.next == i && i+t.nice <= len(data)
	if insert {
		t.next++
	}
	if best >= t.nice {
		if insert {
			t.walk(data, i, maxDist, true, nil)
		}
		return out
	}
	from := len(out)
	out = t.walk(data, i, maxDist, insert, out)
	// Drop what the short match already beats.
	for from < len(out) && int(out[from].cover) <= best {
		out = slices.Delete(out, from, from+1)
	}
	return out
}

// walk descends the tree of data[i:]. With insert it makes i the new root,
// splitting the old tree around it; with out not nil it appends each match
// longer than those before.
func (t *binaryTree) walk(data []byte, i, maxDist int, insert bool, out []match) []match {
	collect := out != nil
	h := binary.LittleEndian.Uint32(data[i:]) * hashMultiplier4 >> (32 - treeHashBits)
	current := t.head[h]
	limit := min(t.nice, len(data)-i)
	var smaller, larger int // the slots waiting for a subtree
	if insert {
		t.head[h] = t.off + uint32(i)
		at := 2 * ((t.base + i) & t.mask)
		if at+2 > len(t.nodes) {
			t.nodes = slices.Grow(t.nodes, at+2-len(t.nodes))
			t.nodes = t.nodes[:min(cap(t.nodes)&^1, 2*(t.mask+1))]
		}
		smaller, larger = at, at+1
	}
	smallerLen, largerLen, best := 0, 0, 3
	for depth := t.depth; depth > 0; depth-- {
		c := int(int32(current - t.off))
		if c < 0 || c >= i || i-c > maxDist {
			break
		}
		n := min(smallerLen, largerLen)
		n += matchLength(data[c+n:], data[i+n:i+limit])
		if collect && n > best {
			best = n
			cover := n
			if n == limit {
				cover += matchLength(data[c+n:], data[i+n:])
			}
			out = append(out, match{uint32(cover), uint32(cover), uint32(i - c)})
		}
		pair := 2 * ((t.base + c) & t.mask)
		if n >= limit {
			if insert {
				t.nodes[smaller], t.nodes[larger] = t.nodes[pair], t.nodes[pair+1]
			}
			return out
		}
		if data[c+n] < data[i+n] {
			if insert {
				t.nodes[smaller] = current
				smaller = pair + 1
			}
			current, smallerLen = t.nodes[pair+1], n
		} else {
			if insert {
				t.nodes[larger] = current
				larger = pair
			}
			current, largerLen = t.nodes[pair], n
		}
	}
	if insert {
		t.nodes[smaller], t.nodes[larger] = 0, 0
	}
	return out
}
