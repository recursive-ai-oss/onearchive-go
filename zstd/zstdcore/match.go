package zstdcore

import (
	"encoding/binary"
	"errors"
	"math"
	"math/bits"
	"slices"
)

const (
	hashPrime = 0x9E3779B185EBCA87

	// treeDepth bounds how far the binary tree compares two positions.
	treeDepth = 1024

	// MaxDistance is the farthest back a match is ever looked for.
	MaxDistance = 1 << 30
)

// MatchFinder makes a Block of the sequences and literals of one piece of
// input after another, by any of the strategies. The zero MatchFinder is ready
// for Reset.
//
// Positions are offsets into a buffer, the window, that the caller passes to
// every call: it holds the history, then the block. The buffer may grow between
// calls and keeps the bytes already seen; when bytes are dropped from its
// front, call Slide. Positions go forward: a call that starts before the end of
// what was seen forgets everything first. Changing bytes already seen gives
// matches that do not reproduce the input, never a panic.
type MatchFinder struct {
	// Window is the farthest a match may reach back: 0 means 1<<WindowLog.
	// Reset reads it, and refuses a negative value or one above MaxDistance.
	Window int

	// Table entries are positions in the window plus one, 0 being empty.
	p       Parameters
	hash    []uint32 // the newest position of each hash
	chain   []uint32 // hash chains, tree links, or the short table of dfast
	maxDist int
	next    int // the first position not yet in the chains or the tree
	seen    int // the end of what has been seen
	found   []candidate

	// An entry of the tables of Fast and DoubleFast holds its position plus
	// one, modulo 1<<posBits, and above that bits of the hash, so that most
	// candidates that cannot match are passed over without being looked at. It
	// is only a hint: the bytes decide.
	posMask uint32

	heads []uint8 // where the newest entry of each row is
	tags  []uint8 // a byte of the hash of each entry of the rows
	opt   *optimal
}

type candidate struct{ n, off int }

// Reset makes f ready for new input with the parameters p, keeping its memory
// where it can. It returns an error, and leaves f unusable, for a parameter or
// Window out of its range.
func (f *MatchFinder) Reset(p Parameters) error {
	if err := p.valid(); err != nil {
		f.p, f.hash = Parameters{}, f.hash[:0]
		return err
	}
	window := f.Window
	if window < 0 || window > MaxDistance {
		f.p, f.hash = Parameters{}, f.hash[:0]
		return errWindow
	}
	if window == 0 {
		window = 1 << p.WindowLog
	}
	f.p, f.maxDist, f.next, f.seen = p, min(window, MaxDistance), 0, 0
	// At least 8 bits are left for the hash up to a window of 8 MiB.
	f.posMask = uint32(1<<min(max(bits.Len(uint(f.maxDist))+1, 24), 32) - 1)
	f.heads, f.tags = f.heads[:0], f.tags[:0]
	switch {
	case p.Strategy == Fast:
		f.hash = table32(f.hash, 1<<p.HashLog)
		f.chain = f.chain[:0]
	case f.rows():
		// hash is not used, but shows that f has been reset.
		f.hash = table32(f.hash, 1)
		f.chain = table32(f.chain, 1<<p.ChainLog)
		n := 1 << (p.ChainLog - p.SearchLog)
		f.heads = slices.Grow(f.heads, n)[:n]
		clear(f.heads)
		f.tags = slices.Grow(f.tags, 1<<p.ChainLog)[:1<<p.ChainLog]
		clear(f.tags)
	default:
		f.hash = table32(f.hash, 1<<p.HashLog)
		f.chain = table32(f.chain, 1<<p.ChainLog)
	}
	if p.Strategy >= Optimal {
		if f.opt == nil {
			f.opt = new(optimal)
		}
		f.opt.reset()
	}
	return nil
}

func table32(t []uint32, n int) []uint32 {
	if cap(t) < n {
		return make([]uint32, n)
	}
	t = t[:n]
	clear(t)
	return t
}

var errWindow = errors.New("zstdcore: a Window that is negative or above MaxDistance")

var errNotReset = errors.New("zstdcore: the match finder has not been Reset")

// maxWindowLength keeps positions, plus one, within a table entry.
const maxWindowLength = 1<<32 - 2

// Slide tells f that the first n bytes of the window have been dropped, so that
// position n is now position 0; what is known of the remaining bytes is kept. A
// negative n does nothing.
func (f *MatchFinder) Slide(n int) {
	if n <= 0 {
		return
	}
	if n >= f.seen {
		clear(f.hash)
		clear(f.chain)
		clear(f.heads)
		clear(f.tags)
		f.next, f.seen = 0, 0
		return
	}
	d := uint32(n)
	if f.p.Strategy <= DoubleFast || f.rows() {
		// Positions are kept modulo a power of two: an entry for a byte that
		// was dropped comes to stand for one far back, or for none.
		pm := f.posMask
		for _, t := range [][]uint32{f.hash, f.chain} {
			for i, v := range t {
				t[i] = v&^pm | (v-d)&pm
			}
		}
	} else {
		for _, t := range [][]uint32{f.hash, f.chain} {
			for i, v := range t {
				t[i] = max(v, d) - d
			}
		}
	}
	// The links of chains and trees are found at their position modulo the
	// number of positions they hold, so they move round with the positions. A
	// tree has two links for each.
	switch {
	case f.p.Strategy >= BinaryTreeLazy2:
		rotate(f.chain, 2*(n&(len(f.chain)/2-1)))
	case f.p.Strategy >= Greedy && !f.rows():
		rotate(f.chain, n&(len(f.chain)-1))
	}
	f.next = max(f.next-n, 0)
	f.seen -= n
}

// rotate moves t[k:] to the front.
func rotate(t []uint32, k int) {
	if k == 0 {
		return
	}
	slices.Reverse(t[:k])
	slices.Reverse(t[k:])
	slices.Reverse(t)
}

// advance takes up a call that reads window from at to its end.
func (f *MatchFinder) advance(at, end int) {
	if at < f.seen {
		clear(f.hash)
		clear(f.chain)
		clear(f.heads)
		clear(f.tags)
		f.next = 0
	}
	f.seen = end
}

// Insert enters the positions of window from from to before to, so that later
// blocks can match them: a dictionary's content, or the history a part of the
// input starts with. The last 7 bytes of window are not entered.
func (f *MatchFinder) Insert(window []byte, from, to int) error {
	if len(f.hash) == 0 {
		return errNotReset
	}
	if from < 0 || from > to || to > len(window) || uint64(len(window)) > maxWindowLength {
		return errors.New("zstdcore: positions outside the window")
	}
	f.advance(from, to)
	f.prime(window, from, to)
	return nil
}

// CopyFrom gives f the parameters and entered positions of src, so that a
// dictionary is entered once and reused. f keeps the Window of its own last
// Reset, and takes that of src if it has had none.
func (f *MatchFinder) CopyFrom(src *MatchFinder) {
	if f.maxDist == 0 {
		f.maxDist = src.maxDist
	}
	f.p, f.next, f.seen, f.posMask = src.p, src.next, src.seen, src.posMask
	f.hash = append(f.hash[:0], src.hash...)
	f.chain = append(f.chain[:0], src.chain...)
	f.heads = append(f.heads[:0], src.heads...)
	f.tags = append(f.tags[:0], src.tags...)
	if f.opt != nil {
		f.opt.reset()
	}
}

// Size returns the bytes of the tables f holds on to.
func (f *MatchFinder) Size() int { return 4*(cap(f.hash)+cap(f.chain)) + cap(f.heads) + cap(f.tags) }

// prime enters the positions of win from from to before end, so that later
// blocks can match them: a dictionary, or the history a job starts with.
func (m *MatchFinder) prime(win []byte, from, end int) {
	m.next = max(m.next, from)
	end = min(end, len(win)-7)
	win = win[:len(win):len(win)]
	switch {
	case m.p.Strategy == Fast:
		shift := (64 - uint(m.p.HashLog)) & 63
		up := (64 - 8*uint(m.p.MinMatch)) & 63
		for i := from; i < end; i++ {
			m.enter(m.hash, (binary.LittleEndian.Uint64(win[i:])<<up)*hashPrime, shift, i)
		}
	case m.p.Strategy == DoubleFast:
		shift := (64 - uint(m.p.HashLog)) & 63
		short := (64 - uint(m.p.ChainLog)) & 63
		up := (64 - 8*uint(m.p.MinMatch)) & 63
		for i := from; i < end; i++ {
			v := binary.LittleEndian.Uint64(win[i:])
			m.enter(m.hash, v*hashPrime, shift, i)
			m.enter(m.chain, (v<<up)*hashPrime, short, i)
		}
	case m.rows():
		// Every position, as far as the rows can hold them.
		if end > m.next {
			m.enterRows(win, m.next, end)
			m.next = end
		}
	case m.p.Strategy < BinaryTreeLazy2:
		m.insertChain(win, max(end, 0))
	default:
		for ; m.next < end; m.next++ {
			m.tree(win, m.next, treeDepth)
		}
	}
}

// Find empties b and fills it with the sequences and literals of
// window[start:], which is at most MaxBlockSize bytes; window[:start] is the
// history they may match. rep holds the repeat offsets in force at start, as
// BlockWriter.Repeats gives them; a zero in it stands for its initial value.
//
// long, which may be nil, holds matches already chosen, such as LongMatcher
// finds, in order, which the finder keeps and parses around. One that overlaps
// the one before or does not lie in the block is left out; that the bytes at
// its distance really repeat is the caller's to know.
//
// It returns an error if f has not been Reset, or for a start or block out of
// range.
func (f *MatchFinder) Find(b *Block, window []byte, start int, rep Repeats, long []LongMatch) error {
	if len(f.hash) == 0 {
		return errNotReset
	}
	if start < 0 || start > len(window) || len(window)-start > MaxBlockSize || uint64(len(window)) > maxWindowLength {
		return errors.New("zstdcore: a block outside the window or longer than MaxBlockSize")
	}
	for i, v := range InitialRepeats() {
		if rep[i] == 0 {
			rep[i] = v
		}
	}
	b.Reset()
	f.advance(start, len(window))
	f.find(window, start, rep, long, b)
	return nil
}

func (m *MatchFinder) find(win []byte, start int, rep Repeats, long []LongMatch, s *Block) {
	win = win[:len(win):len(win)]
	at := start
	for _, l := range long {
		p, n := start+int(l.Position), int(l.Length)
		if p < at || n < 3 || n > len(win)-p || l.Distance == 0 || l.Distance > maxBlockDistance {
			continue
		}
		anchor := at
		// A stretch too short to hold a match is all literals.
		if p-at > 8 {
			from := len(s.seqs)
			anchor = m.parseStretch(win[:p:p], at, rep, s)
			for _, q := range s.seqs[from:] {
				rep.Code(q.Distance, q.Literals)
			}
		}
		s.add(win[anchor:p], int(l.Distance), n)
		rep.Code(l.Distance, uint32(p-anchor))
		at = p + n
		m.skip(win, at)
	}
	anchor := m.parseStretch(win, at, rep, s)
	s.AddLiterals(win[anchor:])
}

// parseStretch appends the sequences of win[start:] to s and returns where the
// literals after the last one begin.
func (m *MatchFinder) parseStretch(win []byte, start int, rep Repeats, s *Block) int {
	switch {
	case m.p.Strategy == Fast:
		if m.p.HashLog == fastLog && m.p.MinMatch == 6 && !m.p.StoreLiterals {
			return m.fast1(win, start, rep, s)
		}
		return m.fast(win, start, rep, s)
	case m.p.Strategy == DoubleFast:
		if m.p.HashLog == dfLongLog && m.p.ChainLog == dfShortLog && m.p.MinMatch == 5 {
			return m.doubleFast3(win, start, rep, s)
		}
		return m.doubleFast(win, start, rep, s)
	case m.p.Strategy < Optimal:
		return m.lazy(win, start, rep, s)
	}
	return m.parse(win, start, rep, s)
}

// skip passes over a long match that ends at to, entering only its last bytes,
// so that what follows can refer back into it.
func (m *MatchFinder) skip(win []byte, to int) {
	from := max(to-256, 0)
	switch m.p.Strategy {
	case Fast, DoubleFast:
		m.prime(win, from, to)
	default:
		m.next = max(m.next, from)
	}
}

// matchLen returns how many bytes from a and from b on are equal, with a before
// b and b ending the comparison at end.
func matchLen(win []byte, a, b, end int) int {
	y := win[b:end]
	x := win[a:]
	x = x[:len(y)]
	n := 0
	for len(y) >= 8 && len(x) >= 8 {
		if d := binary.LittleEndian.Uint64(x) ^ binary.LittleEndian.Uint64(y); d != 0 {
			return n + bits.TrailingZeros64(d)>>3
		}
		x, y = x[8:], y[8:]
		n += 8
	}
	x = x[:len(y)]
	for i, c := range y {
		if x[i] != c {
			return n + i
		}
	}
	return n + len(y)
}

func load32(b []byte, i int) uint32 { return binary.LittleEndian.Uint32(b[i:]) }

// repeatAt returns the length of the match of at least 4 bytes at distance off
// from i, or 0.
func (m *MatchFinder) repeatAt(win []byte, i int, off uint32) int {
	d := int(off)
	if d > i || d > m.maxDist || i+4 > len(win) || load32(win, i-d) != load32(win, i) {
		return 0
	}
	return 4 + matchLen(win, i+4-d, i+4, len(win))
}

// immediate records the matches at the second repeat offset that follow a match
// ending at ip, and returns where they end.
func (m *MatchFinder) immediate(win []byte, ip int, rep *Repeats, s *Block) int {
	for ip < len(win)-8 {
		off := rep[1]
		n := m.repeatAt(win, ip, off)
		if n == 0 {
			break
		}
		s.add(nil, int(off), n)
		rep.Code(off, 0)
		ip += n
	}
	return ip
}

// noRepeat stands for a repeat offset that reaches too far to be used: no
// position is that far into a window.
const noRepeat = math.MaxInt

// repeat returns the repeat offset off, or noRepeat if it is beyond reach.
func (m *MatchFinder) repeat(off uint32) int {
	if int(off) > m.maxDist {
		return noRepeat
	}
	return int(off)
}

// enter records position i under the hash h in a table of Fast or DoubleFast,
// indexed by the top 64-shift bits of h.
func (m *MatchFinder) enter(table []uint32, h uint64, shift uint, i int) {
	table[h>>(shift&63)] = uint32(h>>((shift-32)&63))&^m.posMask | uint32(i+1)&m.posMask
}

func (m *MatchFinder) fast(win []byte, start int, rep Repeats, s *Block) int {
	table := m.hash
	if len(table) == 0 {
		return start
	}
	shift := (64 - uint(m.p.HashLog)) & 63
	up := (64 - 8*uint(m.p.MinMatch)) & 63
	// A negative level has a step of its own, the acceleration.
	step, accelerated := 1, m.p.StoreLiterals
	if accelerated {
		step = max(m.p.TargetLength, 1)
	}
	maxDist, pm := uint32(m.maxDist), m.posMask
	low := (shift - 32) & 63
	end := len(win)
	limit := end - 8
	anchor := start
	for ip := start; ip < limit; {
		r := m.repeat(rep[0])
		var at, c, off, n int
		for {
			v := binary.LittleEndian.Uint64(win[ip:])
			h := v << up * hashPrime
			i := h >> shift & uint64(len(table)-1)
			tag := uint32(h >> low)
			e := table[i]
			table[i] = tag&^pm | uint32(ip+1)&pm
			// The repeat offset, one byte on.
			if j := ip + 1 - r; j >= 0 && load32(win, j) == uint32(v>>8) {
				at, off = ip+1, r
				n = 4 + matchLen(win, j+4, ip+5, end)
				break
			}
			if d := (uint32(ip+1) - e) & pm; e^tag <= pm && d-1 < maxDist {
				if c = ip - int(d); c >= 0 && load32(win, c) == uint32(v) {
					at, off = ip, int(d)
					n = 4 + matchLen(win, c+4, ip+4, end)
					for at > anchor && c > 0 && win[at-1] == win[c-1] {
						at, c, n = at-1, c-1, n+1
					}
					break
				}
			}
			if accelerated {
				ip += step + (ip-anchor)>>7
			} else {
				// Steps through bytes that do not match are bounded, and vary
				// with the content, so that two copies of the same data fall
				// into step and the later one is found.
				n := min((ip-anchor)>>5, 32)
				ip += 1 + n - int(tag>>8)&min(n, 7)
			}
			if ip >= limit {
				return anchor
			}
		}
		s.add(win[anchor:at], off, n)
		rep.Code(uint32(off), uint32(at-anchor))
		next := at + n
		if next < limit {
			m.enter(table, binary.LittleEndian.Uint64(win[ip+2:])<<up*hashPrime, shift, ip+2)
			m.enter(table, binary.LittleEndian.Uint64(win[next-2:])<<up*hashPrime, shift, next-2)
		}
		// Most matches are not followed by one at the second repeat offset:
		// look before calling.
		ip = next
		if k := next - int(rep[1]); next < limit && k >= 0 && load32(win, k) == load32(win, next) {
			ip = m.immediate(win, next, &rep, s)
		}
		anchor = ip
	}
	return anchor
}

func (m *MatchFinder) doubleFast(win []byte, start int, rep Repeats, s *Block) int {
	long, short := m.hash, m.chain
	if len(long) == 0 || len(short) == 0 {
		return start
	}
	longShift := (64 - uint(m.p.HashLog)) & 63
	shortShift := (64 - uint(m.p.ChainLog)) & 63
	up := (64 - 8*uint(m.p.MinMatch)) & 63
	maxDist, pm := uint32(m.maxDist), m.posMask
	longLow, shortLow := (longShift-32)&63, (shortShift-32)&63
	end := len(win)
	limit := end - 8
	anchor := start
	for ip := start; ip < limit; {
		r := m.repeat(rep[0])
		var at, c, off, n int
		for {
			v := binary.LittleEndian.Uint64(win[ip:])
			hl := v * hashPrime
			hs := v << up * hashPrime
			il := hl >> longShift & uint64(len(long)-1)
			is := hs >> shortShift & uint64(len(short)-1)
			tl, ts := uint32(hl>>longLow), uint32(hs>>shortLow)
			el, es := long[il], short[is]
			pos := uint32(ip+1) & pm
			long[il], short[is] = tl&^pm|pos, ts&^pm|pos
			if j := ip + 1 - r; j >= 0 && load32(win, j) == uint32(v>>8) {
				at, off = ip+1, r
				n = 4 + matchLen(win, j+4, ip+5, end)
				break
			}
			dl, ds := (uint32(ip+1)-el)&pm, (uint32(ip+1)-es)&pm
			if el^tl <= pm && dl-1 < maxDist {
				if c = ip - int(dl); c >= 0 && binary.LittleEndian.Uint64(win[c:]) == v {
					at = ip
					n = 8 + matchLen(win, c+8, at+8, end)
				}
			}
			if n == 0 && es^ts <= pm && ds-1 < maxDist {
				if c = ip - int(ds); c >= 0 && load32(win, c) == uint32(v) {
					at = ip
					n = 4 + matchLen(win, c+4, at+4, end)
					// A long match one byte further on is worth more.
					if ip+1 < limit {
						v1 := binary.LittleEndian.Uint64(win[ip+1:])
						h1 := v1 * hashPrime
						i1 := h1 >> longShift & uint64(len(long)-1)
						t1, e1 := uint32(h1>>longLow), long[i1]
						long[i1] = t1&^pm | uint32(ip+2)&pm
						if d1 := (uint32(ip+2) - e1) & pm; e1^t1 <= pm && d1-1 < maxDist {
							if c1 := ip + 1 - int(d1); c1 >= 0 && binary.LittleEndian.Uint64(win[c1:]) == v1 {
								if n1 := 8 + matchLen(win, c1+8, ip+9, end); n1 > n {
									at, c, n = ip+1, c1, n1
								}
							}
						}
					}
				}
			}
			if n == 0 {
				if ip += 1 + (ip-anchor)>>8; ip >= limit {
					return anchor
				}
				continue
			}
			off = at - c
			for at > anchor && c > 0 && win[at-1] == win[c-1] {
				at, c, n = at-1, c-1, n+1
			}
			break
		}
		from := ip // where the search stood
		s.add(win[anchor:at], off, n)
		rep.Code(uint32(off), uint32(at-anchor))
		next := at + n
		ip = next
		if next < limit {
			// Two positions of the match are entered in both tables.
			i, j := from+2, next-2
			v, w := binary.LittleEndian.Uint64(win[i:]), binary.LittleEndian.Uint64(win[j:])
			vl, wl := v*hashPrime, w*hashPrime
			vs, ws := v<<up*hashPrime, w<<up*hashPrime
			pi, pj := uint32(i+1)&pm, uint32(j+1)&pm
			long[vl>>longShift&uint64(len(long)-1)] = uint32(vl>>longLow)&^pm | pi
			short[vs>>shortShift&uint64(len(short)-1)] = uint32(vs>>shortLow)&^pm | pi
			long[wl>>longShift&uint64(len(long)-1)] = uint32(wl>>longLow)&^pm | pj
			short[ws>>shortShift&uint64(len(short)-1)] = uint32(ws>>shortLow)&^pm | pj
			// Most matches are not followed by one at the second repeat
			// offset: look before calling.
			if k := next - int(rep[1]); k >= 0 && load32(win, k) == load32(win, next) {
				ip = m.immediate(win, next, &rep, s)
			}
		}
		anchor = ip
	}
	return anchor
}

// insertChain enters the positions before to into the hash chains.
func (m *MatchFinder) insertChain(win []byte, to int) {
	to = min(to, len(win)-7)
	shift := (64 - uint(m.p.HashLog)) & 63
	up := (64 - 8*uint(m.p.MinMatch)) & 63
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
func (m *MatchFinder) searchChain(win []byte, ip int) (n, off int) {
	m.insertChain(win, ip)
	shift := (64 - uint(m.p.HashLog)) & 63
	up := (64 - 8*uint(m.p.MinMatch)) & 63
	cur := int(m.hash[(binary.LittleEndian.Uint64(win[ip:])<<up*hashPrime)>>shift])
	mask := len(m.chain) - 1
	end := len(win)
	best := 3
	for tries := 1 << m.p.SearchLog; cur != 0 && tries > 0; tries-- {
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
func (m *MatchFinder) tree(win []byte, ip, best int) {
	shift := (64 - uint(m.p.HashLog)) & 63
	up := (64 - 8*uint(m.p.MinMatch)) & 63
	h := (binary.LittleEndian.Uint64(win[ip:]) << up * hashPrime) >> shift
	cur := int(m.hash[h])
	m.hash[h] = uint32(ip + 1)

	links := m.chain
	mask := len(links)/2 - 1
	smaller := 2 * (ip & mask)
	larger := smaller + 1
	end := min(len(win), ip+treeDepth)
	var below, above int // bytes known equal on either side
	for tries := 1 << m.p.SearchLog; cur != 0 && tries > 0; tries-- {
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
func (m *MatchFinder) search(win []byte, ip, best int) {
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
func (m *MatchFinder) longest(win []byte, ip int) (n, off int) {
	if m.p.Strategy < BinaryTreeLazy2 {
		if m.rows() {
			return m.searchRows(win, ip)
		}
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
func (m *MatchFinder) lazy(win []byte, start int, rep Repeats, s *Block) int {
	depth := 0
	switch m.p.Strategy {
	case Lazy:
		depth = 1
	case Lazy2, BinaryTreeLazy2:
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
		rep.Code(uint32(off), uint32(at-anchor))
		ip = m.immediate(win, at+n, &rep, s)
		anchor = ip
	}
	return anchor
}
