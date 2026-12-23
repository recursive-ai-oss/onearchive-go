package lzmacore

import (
	"fmt"
	"io/fs"
)

const (
	defaultWindow = 8 << 20
	// maxPosition is the farthest position of a buffer a finder indexes.
	maxPosition = 1 << 30
)

// index is what the two match finders share.
type index struct {
	f     finder
	asked settings
	next  int // first position of the buffer not yet indexed
}

type settings struct{ hashBytes, window, hashWindow, nice int }

func (m *index) configure(tree bool, asked settings) error {
	if asked == m.asked && m.f.head != nil {
		return nil
	}
	least := 3
	if tree {
		least = 2
	}
	switch {
	case asked.hashBytes != 0 && (asked.hashBytes < least || asked.hashBytes > 4):
		return outOfRange("hash bytes", asked.hashBytes)
	case asked.window < 0 || asked.window > MaxDictionarySize:
		return outOfRange("window", asked.window)
	case asked.hashWindow < 0 || asked.hashWindow > MaxDictionarySize:
		return outOfRange("hash window", asked.hashWindow)
	}
	kind := HC4
	switch {
	case tree && asked.hashBytes == 2:
		kind = BT2
	case tree && asked.hashBytes == 3:
		kind = BT3
	case tree:
		kind = BT4
	case asked.hashBytes == 3:
		kind = HC3
	}
	window := orElse(asked.window, defaultWindow)
	nice := orElse(asked.nice, MaxMatch)
	if nice < kind.minNice() || nice > MaxMatch {
		return outOfRange("nice length", asked.nice)
	}
	// A change forgets the positions seen; before the first use there are none,
	// and Next may have been skipped forward.
	used := m.f.head != nil
	m.f.reset(kind, uint32(window), uint32(orElse(asked.hashWindow, window)), nice, 0, m.next)
	m.asked = asked
	if used {
		m.next = 0
	}
	return nil
}

// orElse is v, or def for the zero that asks for the default.
func orElse(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

func outOfRange(what string, v any) error {
	return fmt.Errorf("lzmacore: %s %v out of range: %w", what, v, fs.ErrInvalid)
}

// fill indexes the positions before pos, as far as each has least bytes from it
// to the end of data. The others are held back: they stay at Next.
func (m *index) fill(data []byte, pos, least int) {
	for ; m.next < pos && len(data)-m.next >= least; m.next++ {
		m.f.skip(data, m.next, min(len(data)-m.next, MaxMatch))
	}
}

// past reports that pos is not one for a finder to work on.
func (m *index) past(data []byte, pos int) bool {
	return pos < m.next || pos >= len(data) || pos > maxPosition
}

// searchDepth is the depth a finder works with: any negative one is no limit.
func searchDepth(depth int) (int, error) {
	switch {
	case depth == 0:
		return 0, outOfRange("depth", depth)
	case depth < 0:
		return 1 << 30, nil
	}
	return depth, nil
}

// Next is the first position that has not been indexed or skipped.
func (m *index) Next() int { return m.next }

// Skip leaves out the positions from Next up to pos: they will not be indexed,
// and later matches will not be found in them. A pos at or before Next does
// nothing.
func (m *index) Skip(pos int) {
	pos = min(pos, maxPosition+1)
	if pos <= m.next {
		return
	}
	// The links are numbered by position, so each one passed takes its number.
	// Past a whole window nothing indexed is in reach, and nothing to number.
	if n := pos - m.next; m.f.head != nil && n <= int(m.f.dict) {
		for range n {
			m.f.skip(nil, 0, 0)
		}
	}
	m.next = pos
}

// Slide tells the finder that the first n bytes of the buffer have been
// dropped, so that position n is now position 0. Matches can still reach the
// bytes that remain. A negative n does nothing.
func (m *index) Slide(n int) {
	switch {
	case n <= 0:
	case n > maxPosition:
		m.Reset()
	default:
		if m.f.head != nil {
			m.f.slide(n)
		}
		m.next = max(m.next-n, 0)
	}
}

// Reset forgets every position seen, keeping the memory.
func (m *index) Reset() {
	if m.f.head != nil {
		m.f.slide(m.next)
	}
	m.next = 0
}

// HashChain finds earlier repeats of the bytes at a position by walking the
// earlier positions that begin with the same bytes, newest first. The zero
// value is ready and allocates on first use.
//
// Positions are offsets into a buffer, data, that the caller passes to every
// call and that must keep the bytes of the positions already indexed; when the
// buffer drops bytes from its front, call Slide. len(data) may grow between
// calls. Positions are indexed in order, once each, and none is left out
// unasked: a call for a position past Next first indexes those in between, and
// one for a position before Next, past the end of data or beyond 1<<30 does
// nothing. Skip leaves positions out. A position with fewer than HashBytes
// bytes from it to the end of data is held back: Next stays at it, and a later
// call that sees more data adds it.
//
// Changing a setting forgets the positions seen, and Next is 0 again. A setting
// outside its range makes Insert and Find do nothing and return an error that
// matches fs.ErrInvalid.
type HashChain struct {
	// HashBytes is the number of bytes a chain is keyed by, 3 or 4; 0 means 4.
	// Shorter matches are found too, from the newest position only.
	HashBytes int
	// Window is the farthest a match may reach back, 1 to MaxDictionarySize; 0
	// means 8 MiB. It costs 4 bytes per byte indexed, up to 4 per byte of
	// window.
	Window int
	// HashWindow sizes the hash table as for a window of this many bytes, to
	// save memory on short data, 1 to MaxDictionarySize; 0 means Window.
	HashWindow int
	// NiceLength ends a search: a match this long is good enough. It is still
	// reported at its full length, at most MaxMatch. It is from the bytes hashed
	// to MaxMatch; 0 means MaxMatch.
	NiceLength int

	index
}

func (m *HashChain) ready() error {
	return m.configure(false, settings{m.HashBytes, m.Window, m.HashWindow, m.NiceLength})
}

// Insert indexes pos without searching.
func (m *HashChain) Insert(data []byte, pos int) error {
	if err := m.ready(); err != nil {
		return err
	}
	if m.past(data, pos) {
		return nil
	}
	m.fill(data, pos+1, m.f.kind.minNice())
	return nil
}

// Find indexes pos and appends to dst the earlier repeats of the bytes there,
// each longer than the one before and each the nearest found of its length,
// MinMatch to MaxMatch long. depth is the number of earlier positions examined,
// 1 or more; a negative depth, such as -1, means no limit, and 0 is refused.
// With an error, dst is returned as it was.
func (m *HashChain) Find(data []byte, pos, depth int, dst []Match) ([]Match, error) {
	if err := m.ready(); err != nil {
		return dst, err
	}
	depth, err := searchDepth(depth)
	if err != nil {
		return dst, err
	}
	m.f.depth = depth
	if m.past(data, pos) {
		return dst, nil
	}
	width := m.f.kind.minNice()
	m.fill(data, pos, width)
	if m.next != pos || len(data)-pos < width {
		return dst, nil
	}
	m.next++
	// The finder is given an empty slice: it revises the last entry it added.
	return append(dst, m.f.find(data, pos, min(len(data)-pos, MaxMatch), dst[len(dst):])...), nil
}

// BinaryTree finds what HashChain finds, and more of it for the same depth, by
// keeping the positions of each hash in a tree ordered by what follows them.
// The zero value is ready and allocates on first use.
//
// Positions, data, depth and the settings are as for HashChain, but the tree is
// ordered by NiceLength bytes, so a position with fewer than that before the end
// of data is held back, and until it is added Find compares with it directly.
// Its links cost twice a chain's.
type BinaryTree struct {
	// HashBytes is the number of bytes a tree is keyed by, 2, 3 or 4; 0 means 4.
	HashBytes int
	// Window, HashWindow and NiceLength are as in HashChain.
	Window     int
	HashWindow int
	NiceLength int

	index
}

func (m *BinaryTree) ready() error {
	return m.configure(true, settings{m.HashBytes, m.Window, m.HashWindow, m.NiceLength})
}

// Insert indexes pos without reporting matches; depth bounds the positions
// examined to place it, as for Find.
func (m *BinaryTree) Insert(data []byte, pos, depth int) error {
	if err := m.ready(); err != nil {
		return err
	}
	depth, err := searchDepth(depth)
	if err != nil {
		return err
	}
	m.f.depth = depth
	if !m.past(data, pos) {
		m.fill(data, pos+1, m.f.nice)
	}
	return nil
}

// Find is HashChain's. Its depth also applies to the positions indexed on the
// way to pos.
func (m *BinaryTree) Find(data []byte, pos, depth int, dst []Match) ([]Match, error) {
	if err := m.ready(); err != nil {
		return dst, err
	}
	depth, err := searchDepth(depth)
	if err != nil {
		return dst, err
	}
	m.f.depth = depth
	if m.past(data, pos) {
		return dst, nil
	}
	m.fill(data, pos, m.f.nice)
	avail := min(len(data)-pos, MaxMatch)
	if m.next == pos && avail >= m.f.nice {
		m.next++
		return append(dst, m.f.find(data, pos, avail, dst[len(dst):])...), nil
	}
	return m.peek(data, pos, avail, dst), nil
}

// peek finds the matches of a position that is not to be added: among those
// held back, which are compared one by one, and then in the tree.
func (m *BinaryTree) peek(data []byte, pos, avail int, dst []Match) []Match {
	best := 1
	for q := pos - 1; q >= m.next && pos-q <= int(m.f.dict) && best < avail; q-- {
		if n := matchLen(data, q, pos, 0, avail); n > best {
			best = n
			dst = append(dst, Match{n, uint32(pos - q)})
		}
	}
	if best == avail || avail < m.f.kind.minNice() {
		return dst
	}
	_, h := m.f.hash(data, pos)
	slot := (m.f.next + pos - m.next) % m.f.cyclic
	found, _ := m.f.walk(data, pos, m.f.head[h], slot, avail, best, dst[len(dst):], true, false)
	return append(dst, found...)
}
