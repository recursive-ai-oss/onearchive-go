package flatecore

import (
	"fmt"
	"io/fs"

	fb "recursiveai.org/go/onearchive/internal/flatebits"
)

const (
	hash3Bits = 14
	// lookAhead is the bytes a position needs to be hashed and searched.
	lookAhead = 4
	// tooFar is the distance beyond which a match of three bytes costs more
	// than three literals.
	tooFar = 4096
	// maxPosition keeps entries within an int32.
	maxPosition = 1<<30 - 2
	// maxWindow and maxLong are Deflate64's: the farthest a Match can say, and
	// the longest match.
	maxWindow = 1<<16 - 1
	maxLong   = 65538
)

func hash3(v uint32) uint32 { return (v << 8) * 2654435761 >> (32 - hash3Bits) }

// Match is an earlier repeat of the bytes at a position. As a BinaryTree
// reports it, Length is MinMatch (3) to MaxMatch (258) and Distance 1 to 65535.
type Match struct{ Length, Distance uint16 }

// index holds the positions already seen. An entry is base+i+1 for position i
// of the current buffer, so entries at or below base are stale or empty, the
// buffer can slide by raising base, and a new stream needs no clearing. No
// entry is above base+max(next, seen).
type index struct {
	head  []int32 // newest position, or tree root, per hash
	link  []int32 // chain: previous position; tree: two children; by entry
	head3 []int32
	base  int32
	next  int // first position of the buffer not yet indexed
	// seen is past the last position held back that head3 nevertheless holds.
	seen int

	// The settings last asked for, and what they come to.
	asked                 settings
	window, longest, nice int
	mask                  int32 // indexes link
}

type settings struct{ window, longest, nice int }

// configure takes up new settings and allocates the tables; a change forgets
// the positions seen. most bounds the match length. Settings
// out of range are refused and leave the index as it was.
func (m *index) configure(asked settings, most, perEntry int) error {
	longest := orElse(asked.longest, MaxMatch)
	switch {
	case asked.window < 0 || asked.window > maxWindow:
		return outOfRange("window", asked.window)
	case longest < 0 || longest > most:
		return outOfRange("maximum length", asked.longest)
	case asked.nice < 0 || asked.nice > longest:
		return outOfRange("nice length", asked.nice)
	}
	if m.link != nil && asked != m.asked {
		m.Reset()
	}
	m.asked = asked
	m.window = orElse(asked.window, WindowSize)
	m.longest = longest
	m.nice = orElse(asked.nice, longest)
	ring := WindowSize
	if m.window > WindowSize {
		ring = 2 * WindowSize
	}
	m.mask = int32(ring - 1)
	if len(m.link) != perEntry*ring {
		if m.head == nil {
			m.head = make([]int32, 1<<fb.HashBits)
			m.head3 = make([]int32, 1<<hash3Bits)
		}
		clear(m.head)
		m.link = make([]int32, perEntry*ring)
	}
	return nil
}

// Next is the first position that has not been indexed or skipped.
func (m *index) Next() int { return m.next }

// Skip leaves out the positions from Next up to pos: they will not be indexed,
// and later matches will not be found in them. A pos at or before Next does
// nothing.
func (m *index) Skip(pos int) { m.next = max(m.next, min(pos, maxPosition+1)) }

// Slide tells the finder that the first n bytes of the buffer have been
// dropped, so that position n is now position 0. Matches can still reach the
// bytes that remain. A negative n does nothing.
func (m *index) Slide(n int) {
	switch {
	case n <= 0:
	case n > maxPosition:
		m.Reset()
	default:
		m.base += int32(n)
		m.next = max(m.next-n, 0)
		m.seen = max(m.seen-n, 0)
		m.rebase()
	}
}

// Reset forgets every position seen, keeping the memory. It takes constant
// time.
func (m *index) Reset() {
	m.base += int32(max(m.next, m.seen))
	m.next, m.seen = 0, 0
	m.rebase()
}

// rebase keeps entries from overflowing without changing what is found.
func (m *index) rebase() {
	if m.base <= 1<<30 {
		return
	}
	delta := m.base &^ (2*WindowSize - 1)
	for _, t := range [][]int32{m.head, m.link, m.head3} {
		for i, v := range t {
			t[i] = max(v-delta, 0)
		}
	}
	m.base -= delta
}

// orElse is v, or def for the zero that asks for the default.
func orElse(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

func outOfRange(what string, v int) error {
	return fmt.Errorf("flatecore: %s %d out of range: %w", what, v, fs.ErrInvalid)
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

// HashChain finds the longest earlier repeat of the bytes at a position, by
// walking the earlier positions that begin with the same four bytes, newest
// first. The zero value is ready and allocates on first use.
//
// Positions are offsets into a buffer, data, that the caller passes to every
// call and that must keep the bytes of the positions already indexed; when the
// buffer drops bytes from its front, call Slide. len(data) may grow between
// calls. Positions are indexed in order, once each, and none is left out
// unasked: a call for a position past Next first indexes those in between, and
// one for a position before Next, past the end of data or beyond 1<<30 does
// nothing. Skip leaves positions out. A position with fewer than four bytes
// from it to the end of data is held back: Next stays at it, and a later call
// that sees more data adds it.
//
// Changing Window, MaxLength or NiceLength forgets the positions seen, and Next
// is 0 again. A setting outside its range makes Insert and FindLongest do
// nothing and return an error that matches fs.ErrInvalid.
type HashChain struct {
	// Window is the farthest a match may reach back, 1 to 65535 (beyond
	// WindowSize is for Deflate64); 0 means WindowSize.
	Window int
	// MaxLength is the longest match to report, 1 to 65538 (beyond MaxMatch is
	// for Deflate64); 0 means MaxMatch.
	MaxLength int
	// NiceLength ends a search: a match this long is good enough. It is at most
	// the longest match reported; 0 means that length.
	NiceLength int
	// ShortMatches also reports matches of three bytes, from a second index of
	// the newest position only, no farther than 4096 back.
	ShortMatches bool

	index
}

// stale reports that the settings changed since the last call. It is small
// enough to be inlined: the calls around it are made at every position.
func (m *HashChain) stale() bool {
	return m.Window != m.asked.window || m.MaxLength != m.asked.longest || m.NiceLength != m.asked.nice || m.link == nil
}

func (m *HashChain) ready() error {
	return m.configure(settings{m.Window, m.MaxLength, m.NiceLength}, maxLong, 1)
}

// Insert indexes pos without searching.
func (m *HashChain) Insert(data []byte, pos int) error {
	if m.stale() {
		if err := m.ready(); err != nil {
			return err
		}
	}
	// One test for the position that is next, as almost all are.
	if pos != m.next || pos > maxPosition || pos > len(data)-lookAhead {
		if m.catchUp(data, pos) {
			m.add(data, pos)
		}
		return nil
	}
	mask := m.mask
	m.next = pos + 1
	v := fb.Load32(data, pos)
	h := fb.Hash4(v)
	e := m.base + int32(pos) + 1
	m.link[e&mask] = m.head[h]
	m.head[h] = e
	if m.ShortMatches {
		m.head3[hash3(v)] = e
	}
	return nil
}

// catchUp indexes the positions passed over on the way to pos, and reports
// whether pos can now be indexed.
func (m *HashChain) catchUp(data []byte, pos int) bool {
	if pos < m.next || pos >= len(data) || pos > maxPosition {
		return false
	}
	for i, end := m.next, min(pos, len(data)-lookAhead+1); i < end; i++ {
		m.add(data, i)
	}
	return pos == m.next && pos <= len(data)-lookAhead
}

func (m *HashChain) add(data []byte, pos int) {
	m.next = pos + 1
	v := fb.Load32(data, pos)
	h := fb.Hash4(v)
	e := m.base + int32(pos) + 1
	m.link[e&m.mask] = m.head[h]
	m.head[h] = e
	if m.ShortMatches {
		m.head3[hash3(v)] = e
	}
}

// FindLongest indexes pos and returns the longest earlier match, at least
// MinMatch long, or 0, 0. depth is the number of earlier positions examined, 1
// or more; a negative depth, such as -1, means no limit, and 0 is refused with
// an error that matches fs.ErrInvalid.
func (m *HashChain) FindLongest(data []byte, pos, depth int) (length, distance int, err error) {
	if m.stale() {
		if err := m.ready(); err != nil {
			return 0, 0, err
		}
	}
	// searchDepth, written out to keep this path short.
	if depth <= 0 {
		if depth == 0 {
			return 0, 0, outOfRange("depth", depth)
		}
		depth = 1 << 30
	}
	if (pos != m.next || pos > maxPosition || pos > len(data)-lookAhead) && !m.catchUp(data, pos) {
		return 0, 0, nil
	}
	window, longest, nice, mask := m.window, m.longest, m.nice, m.mask
	v := fb.Load32(data, pos)
	h := fb.Hash4(v)
	base := m.base
	cand := m.head[h]
	var cand3 int32
	if m.ShortMatches {
		h3 := hash3(v)
		cand3 = m.head3[h3]
		m.head3[h3] = base + int32(pos) + 1
	}
	m.next = pos + 1
	e := base + int32(pos) + 1
	m.link[e&mask] = cand
	m.head[h] = e
	limit := min(longest, len(data)-pos)
	best := 3
	for ; cand > base && depth > 0; depth-- {
		c := int(cand - base - 1)
		if pos-c > window || c >= pos {
			break
		}
		if best < limit && data[c+best] == data[pos+best] {
			if l := fb.MatchLen(data, c, pos, limit); l > best {
				best, distance = l, pos-c
				if l >= nice || l == limit {
					break
				}
			}
		}
		// A chain only goes back; a slot taken over by a newer position ends
		// it.
		older := m.link[cand&mask]
		if older >= cand {
			break
		}
		cand = older
	}
	if distance > 0 {
		return best, distance, nil
	}
	if cand3 > base && limit >= MinMatch {
		if c := int(cand3 - base - 1); c < pos && pos-c <= min(tooFar, window) && fb.Load32(data, c)<<8 == v<<8 {
			return 3, pos - c, nil
		}
	}
	return 0, 0, nil
}

// BinaryTree finds, at a position, every earlier repeat worth considering: for
// each length the nearest one, as an optimal parser needs them. It keeps the
// earlier positions in a binary tree ordered by the bytes that follow. The zero
// value is ready and allocates on first use.
//
// Positions, data, depth and the settings are as for HashChain, with two
// differences. The tree relies on indexed bytes not changing: if they do, the
// matches reported are not to be trusted. And the tree is ordered by NiceLength
// bytes, so unless Final is set, a position with fewer than that from it to the
// end of data (or fewer than four) is held back: Next stays at it, and a later
// call that sees more data adds it. Find searches the tree for such a position,
// but does not compare it with the others held back, except for ShortMatches.
type BinaryTree struct {
	// Window is as in HashChain.
	Window int
	// MaxLength is the longest match to report, 1 to MaxMatch; 0 means
	// MaxMatch.
	MaxLength int
	// NiceLength ends a search, and bounds the comparisons that order the tree.
	// A position with fewer bytes from it to the end of data is close to that
	// end. It is at most the longest match reported; 0 means that length.
	NiceLength int
	// Final says that nothing will be appended to data, so that positions close
	// to its end are indexed like any other. Appending after that spoils the
	// tree until Reset.
	Final bool
	// ShortMatches also reports matches of three bytes, as in HashChain.
	ShortMatches bool

	index
	scratch []Match
}

// Insert indexes pos without reporting matches; depth bounds the positions
// examined to place it, as for Find.
func (m *BinaryTree) Insert(data []byte, pos, depth int) (err error) {
	m.scratch, err = m.Find(data, pos, depth, m.scratch[:0])
	return err
}

// Find indexes pos and appends to dst the earlier matches at it, each longer
// and farther back than the one before. depth is the number of earlier
// positions examined, 1 or more; a negative depth, such as -1, means no limit,
// and 0 is refused. It also applies to the positions indexed on the way to pos.
// With an error, which matches fs.ErrInvalid, dst is returned as it was.
func (m *BinaryTree) Find(data []byte, pos, depth int, dst []Match) ([]Match, error) {
	if s := (settings{m.Window, m.MaxLength, m.NiceLength}); s != m.asked || m.link == nil {
		if err := m.configure(s, MaxMatch, 2); err != nil {
			return dst, err
		}
	}
	depth, err := searchDepth(depth)
	if err != nil {
		return dst, err
	}
	if pos < m.next || pos >= len(data) || pos > maxPosition {
		return dst, nil
	}
	// The positions passed over come first, as far as they can be placed.
	for m.next < pos && m.placeable(data, m.next) {
		m.scratch = m.search(data, m.next, depth, m.scratch[:0])
	}
	if pos > len(data)-lookAhead {
		return dst, nil
	}
	return m.search(data, pos, depth, dst), nil
}

// placeable reports whether pos has the bytes to take its place in the tree.
func (m *BinaryTree) placeable(data []byte, pos int) bool {
	n := len(data) - pos
	return n >= lookAhead && (m.Final || n >= m.nice)
}

// search appends the matches at pos, and adds it to the tree if it is the next
// position and placeable.
func (m *BinaryTree) search(data []byte, pos, depth int, dst []Match) []Match {
	window, longest, nice, mask := m.window, m.longest, m.nice, m.mask
	keep := pos == m.next && m.placeable(data, pos)
	first := len(dst)
	v := fb.Load32(data, pos)
	base := m.base
	e := base + int32(pos) + 1
	best := 2
	if m.ShortMatches {
		h3 := hash3(v)
		if c3 := m.head3[h3]; c3 > base && len(data)-pos >= MinMatch && longest >= MinMatch {
			if c := int(c3 - base - 1); c < pos && pos-c <= min(tooFar, window) && fb.Load32(data, c)<<8 == v<<8 {
				best = 3
				dst = append(dst, Match{3, uint16(pos - c)})
			}
		}
		m.head3[h3] = e
		if !keep {
			m.seen = max(m.seen, pos+1)
		}
	}
	h := fb.Hash4(v)
	cur := m.head[h]
	limit := min(nice, len(data)-pos)
	var unused [2]int32
	less, more := &unused[0], &unused[1]
	if keep {
		m.next = pos + 1
		m.head[h] = e
		less, more = &m.link[2*(e&mask)], &m.link[2*(e&mask)+1]
	}
	lessLen, moreLen := 0, 0
	for ; ; depth-- {
		c := int(cur - base - 1)
		if cur <= base || pos-c > window || c >= pos || depth == 0 {
			if keep {
				*less, *more = 0, 0
			}
			return dst
		}
		l := min(lessLen, moreLen)
		l += fb.MatchLen(data, c+l, pos+l, limit-l)
		child := 2 * (cur & mask)
		if l > best {
			best = l
			n := l
			if l == limit {
				n += fb.MatchLen(data, c+l, pos+l, min(longest, len(data)-pos)-l)
			}
			found := Match{uint16(n), uint16(pos - c)}
			// A longer match no farther back replaces the one before.
			if k := len(dst); k > first && dst[k-1].Distance >= found.Distance {
				dst[k-1] = found
			} else {
				dst = append(dst, found)
			}
		}
		// The slot of a position a whole ring back is now pos's own, so its
		// children are gone.
		if pos-c == int(mask)+1 {
			if keep {
				*less, *more = 0, 0
			}
			return dst
		}
		if l == limit {
			if keep {
				*less, *more = m.link[child], m.link[child+1]
			}
			return dst
		}
		if data[c+l] < data[pos+l] {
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
