package lzmacore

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

func (m *index) configure(tree bool, asked settings) {
	if asked == m.asked && m.f.head != nil {
		return
	}
	kind := HC4
	switch {
	case tree && asked.hashBytes == 2:
		kind = BT2
	case tree && asked.hashBytes == 3:
		kind = BT3
	case tree:
		kind = BT4
	case asked.hashBytes == 2 || asked.hashBytes == 3:
		kind = HC3
	}
	window := bounded(asked.window, MaxDictionarySize, defaultWindow)
	hashWindow := bounded(asked.hashWindow, MaxDictionarySize, window)
	nice := max(bounded(asked.nice, MaxMatch, MaxMatch), kind.minNice())
	m.f.reset(kind, uint32(window), uint32(hashWindow), nice, 0, m.next)
	m.asked, m.next = asked, 0
}

func bounded(v, most, zero int) int {
	if v <= 0 {
		return zero
	}
	return min(v, most)
}

// reach indexes the positions before pos and reports whether pos is the next
// one.
func (m *index) reach(data []byte, pos int) bool {
	if pos < m.next || pos >= len(data) || pos > maxPosition {
		return false
	}
	for ; m.next < pos; m.next++ {
		m.f.skip(data, m.next, min(len(data)-m.next, MaxMatch))
	}
	return true
}

func (m *index) insert(data []byte, pos int) {
	if m.reach(data, pos) {
		m.f.skip(data, pos, min(len(data)-pos, MaxMatch))
		m.next++
	}
}

func (m *index) find(data []byte, pos, depth int, dst []Match) []Match {
	if depth <= 0 {
		depth = 1 << 30
	}
	m.f.depth = depth
	if !m.reach(data, pos) {
		return dst
	}
	m.next++
	// The finder is given an empty slice: it revises the last entry it added.
	return append(dst, m.f.find(data, pos, min(len(data)-pos, MaxMatch), dst[len(dst):])...)
}

// Next is the first position that has not been indexed.
func (m *index) Next() int { return m.next }

// Slide tells the finder that the first n bytes of the buffer have been
// dropped, so that position n is now position 0. Matches can still reach the
// bytes that remain. A negative n does nothing.
func (m *index) Slide(n int) {
	switch {
	case n <= 0 || m.f.head == nil:
	case n > maxPosition:
		m.Reset()
	default:
		m.f.slide(n)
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
// calls. Positions are indexed in order, once each: a call for a position past
// Next indexes those in between, and one for a position before Next, past the
// end of data or beyond 1<<30 does nothing. A position with fewer than
// HashBytes bytes after it is passed over for good.
//
// Changing a setting forgets the positions seen.
type HashChain struct {
	// HashBytes is the number of bytes a chain is keyed by, 3 or 4; 0 means 4.
	// Shorter matches are found too, from the newest position only. 2 means 3,
	// and other values mean 4.
	HashBytes int
	// Window is the farthest a match may reach back: 0 means 8 MiB, and at most
	// MaxDictionarySize. It costs 4 bytes per byte indexed, up to 4 per byte of
	// window.
	Window int
	// HashWindow sizes the hash table as for a window of this many bytes, to
	// save memory on short data; 0 means Window.
	HashWindow int
	// NiceLength ends a search: a match this long is good enough. It is still
	// reported at its full length, at most MaxMatch. 0 means MaxMatch.
	NiceLength int

	index
}

func (m *HashChain) ready() {
	hash := m.HashBytes
	if hash == 2 {
		hash = 3
	}
	m.configure(false, settings{hash, m.Window, m.HashWindow, m.NiceLength})
}

// Insert indexes pos without searching.
func (m *HashChain) Insert(data []byte, pos int) {
	m.ready()
	m.insert(data, pos)
}

// Find indexes pos and appends to dst the earlier repeats of the bytes there,
// each longer than the one before and each the nearest found of its length,
// MinMatch to MaxMatch long. depth is the number of earlier positions examined;
// 0 or less means no limit.
func (m *HashChain) Find(data []byte, pos, depth int, dst []Match) []Match {
	m.ready()
	return m.find(data, pos, depth, dst)
}

// BinaryTree finds what HashChain finds, and more of it for the same depth, by
// keeping the positions of each hash in a tree ordered by what follows them.
// The zero value is ready and allocates on first use.
//
// It takes positions as HashChain does, but the tree is ordered by NiceLength
// bytes, so a position with fewer than that before the end of data is held back:
// it is added by a later call that sees more data, and until then Next stays at
// it and Find compares with it directly. Its links cost twice a chain's.
type BinaryTree struct {
	// HashBytes is the number of bytes a tree is keyed by, 2, 3 or 4; other values
	// mean 4.
	HashBytes int
	// Window, HashWindow and NiceLength are as in HashChain.
	Window     int
	HashWindow int
	NiceLength int

	index
}

func (m *BinaryTree) ready() {
	m.configure(true, settings{m.HashBytes, m.Window, m.HashWindow, m.NiceLength})
}

// add indexes the positions before pos, and pos too if with is set, as far as
// each has the bytes the tree is ordered by. Those held back stay at Next.
func (m *BinaryTree) add(data []byte, pos int, with bool) {
	if with {
		pos++
	}
	for ; m.next < pos && len(data)-m.next >= m.f.nice; m.next++ {
		m.f.skip(data, m.next, min(len(data)-m.next, MaxMatch))
	}
}

// Insert indexes pos without reporting matches; depth bounds the positions
// examined to place it.
func (m *BinaryTree) Insert(data []byte, pos, depth int) {
	m.ready()
	if depth <= 0 {
		depth = 1 << 30
	}
	m.f.depth = depth
	if pos >= m.next && pos < len(data) && pos <= maxPosition {
		m.add(data, pos, true)
	}
}

// Find is HashChain's.
func (m *BinaryTree) Find(data []byte, pos, depth int, dst []Match) []Match {
	m.ready()
	if depth <= 0 {
		depth = 1 << 30
	}
	m.f.depth = depth
	if pos < m.next || pos >= len(data) || pos > maxPosition {
		return dst
	}
	m.add(data, pos, false)
	avail := min(len(data)-pos, MaxMatch)
	if m.next == pos && avail >= m.f.nice {
		m.next++
		return append(dst, m.f.find(data, pos, avail, dst[len(dst):])...)
	}
	return m.peek(data, pos, avail, dst)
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
